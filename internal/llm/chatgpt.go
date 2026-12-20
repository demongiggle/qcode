package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"qcode/internal/chatgptoauth"
)

// chatGPTBaseURL is the Sign in with ChatGPT (token-sharing) Responses
// endpoint. Per https://developers.openai.com/siwc/token-sharing-open-source/models-and-inference
// ChatGPT plan usage must go to https://api.openai.com/v1 (POST /responses,
// GET /models) with the OAuth access token as Bearer auth. Do not point it
// at ChatGPT's backend-api endpoints: backend-api/codex is a private Codex
// route whose access enforcement rejects third-party OAuth clients with
// 401 rejected_by_access_enforcement/no_matching_rule.
// The Responses wire format is shared with a subscription contract:
// leading developer instructions in input, store:false, stream:true,
// no system role in input.
const chatGPTBaseURL = "https://api.openai.com/v1"

// chatGPTClientVersion is kept for custom baseURLs that still target the
// legacy Codex backend (chatgpt.com/backend-api/codex), which gates its
// catalog behind ?client_version=. It is not sent to api.openai.com/v1.
const chatGPTClientVersion = "0.166.0"

// isLegacyChatGPTBaseURL reports whether baseURL targets the deprecated
// chatgpt.com/backend-api Codex route, which needs the ChatGPT-Account-Id
// header and client_version query param. The supported SIWC route
// (api.openai.com/v1) needs neither.
func isLegacyChatGPTBaseURL(baseURL string) bool {
	return strings.Contains(baseURL, "chatgpt.com/backend-api")
}

type chatGPTProvider struct {
	instanceName    string
	baseURL         string
	tokensPath      string
	client          HTTPDoer
	ws              *chatGPTWSTransport
	registerSecrets func(...string)
	thinkingMu      sync.RWMutex
	thinkingModels  map[string]ThinkingCapability
	contextWindows  map[string]int
	configUpdate    configUpdateFallback
	legacyMu        sync.Mutex
	legacySessionID string
	legacyTurnState string
}

var (
	_ ThinkingProvider      = (*chatGPTProvider)(nil)
	_ ConfigUpdateProvider  = (*chatGPTProvider)(nil)
	_ ContextWindowProvider = (*chatGPTProvider)(nil)
	_ io.Closer             = (*chatGPTProvider)(nil)
)

// SupportsConfigUpdate reports whether this provider route/model currently
// accepts inline Responses configuration_update items.
func (p *chatGPTProvider) SupportsConfigUpdate(model string) bool {
	return IsOfficialOpenAIEndpoint(p.baseURL) && SupportsConfigUpdate(model) && !p.configUpdate.isUnsupported(model)
}

// ThinkingCapability uses account catalog metadata when available, then the
// bundled Codex catalog. Unknown models remain usable without invented tiers.
func (p *chatGPTProvider) ThinkingCapability(model string) ThinkingCapability {
	p.thinkingMu.RLock()
	capability, ok := p.thinkingModels[model]
	p.thinkingMu.RUnlock()
	if !ok {
		capability, ok = bundledChatGPTThinking[model]
	}
	if !ok {
		return ThinkingCapability{RequestFormat: ThinkingRequestNone, ReplayFormat: ThinkingReplayNone}
	}
	capability.Levels = append([]string(nil), capability.Levels...)
	return capability
}

// ContextWindow prefers live account limits and then bundled ChatGPT limits.
// When neither is available the OpenAI catalog is
// consulted for the same ID and for the base model behind Codex suffixes
// (gpt-5.6-codex -> gpt-5.6), so new Codex slugs inherit the matching API
// window instead of showing CTX unknown. Unlisted Codex slugs fall back to a
// conservative 400k estimate (the Codex product total); unlisted spark
// snapshots fall back to 128k.
func (p *chatGPTProvider) ContextWindow(_ context.Context, model string) (int, error) {
	p.thinkingMu.RLock()
	limit := p.contextWindows[model]
	p.thinkingMu.RUnlock()
	if limit > 0 {
		return limit, nil
	}
	var catalog map[string]map[string]int
	if err := json.Unmarshal(contextCatalog, &catalog); err != nil {
		return 0, err
	}
	if limit := catalog["chatgpt"][model]; limit != 0 {
		return limit, nil
	}
	if limit := catalog["openai"][model]; limit != 0 {
		return limit, nil
	}
	// Spark snapshots are lightweight chat variants (128k), regardless of base.
	if strings.Contains(strings.ToLower(model), "spark") {
		return 128000, nil
	}
	base := model
	for _, suffix := range []string{"-codex-spark", "-codex", "-spark"} {
		if strings.HasSuffix(base, suffix) {
			base = strings.TrimSuffix(base, suffix)
			break
		}
	}
	if base != model {
		if limit := catalog["chatgpt"][base]; limit != 0 {
			return limit, nil
		}
		if limit := catalog["openai"][base]; limit != 0 {
			return limit, nil
		}
	}
	// Future Codex slugs without a catalog entry still report a usable
	// estimate instead of CTX unknown; the override flags remain available.
	if strings.Contains(strings.ToLower(model), "codex") {
		return 400000, nil
	}
	return 0, nil
}

func init() {
	registerProvider(ProviderDescriptor{
		Kind: "chatgpt", DisplayName: "ChatGPT", DefaultEndpoint: chatGPTBaseURL, SetupOrder: 6,
		Auth: ProviderAuthOAuth,
	}, newChatGPT)
}

func newChatGPT(config Config) (Provider, error) {
	baseURL := strings.TrimRight(config.BaseURL, "/")
	if baseURL == "" {
		baseURL = chatGPTBaseURL
	}
	transport := strings.ToLower(strings.TrimSpace(config.ChatGPTTransport))
	switch transport {
	case "", "websocket", "http":
	default:
		return nil, fmt.Errorf("chatgpt transport must be \"websocket\" or \"http\" (got %q)", config.ChatGPTTransport)
	}
	var ws *chatGPTWSTransport
	if transport == "websocket" || (transport == "" && IsOfficialOpenAIEndpoint(baseURL) && config.HTTP == nil) {
		ws = newChatGPTWSTransport(baseURL, config.InsecureSkipVerify, nil)
	}
	legacySessionID, _ := NewCacheSessionID()
	return &chatGPTProvider{
		instanceName:    config.InstanceName,
		baseURL:         baseURL,
		tokensPath:      config.ChatGPTOAuthPath,
		client:          httpClient(config),
		ws:              ws,
		registerSecrets: config.RegisterSecrets,
		legacySessionID: legacySessionID,
	}, nil
}

// Close releases any persistent WebSocket connection held by the provider.
func (p *chatGPTProvider) Close() error {
	if p.ws != nil {
		return p.ws.Close()
	}
	return nil
}

func (p *chatGPTProvider) legacySession(preferred string) string {
	if preferred != "" {
		return preferred
	}
	p.legacyMu.Lock()
	defer p.legacyMu.Unlock()
	if p.legacySessionID == "" {
		p.legacySessionID, _ = NewCacheSessionID()
	}
	return p.legacySessionID
}

func (p *chatGPTProvider) getLegacyTurnState() string {
	p.legacyMu.Lock()
	defer p.legacyMu.Unlock()
	return p.legacyTurnState
}

func (p *chatGPTProvider) setLegacyTurnState(state string) {
	p.legacyMu.Lock()
	p.legacyTurnState = state
	p.legacyMu.Unlock()
}

// Name returns the registry name.
func (p *chatGPTProvider) Name() string {
	if p.instanceName != "" {
		return p.instanceName
	}
	return "chatgpt"
}
func (p *chatGPTProvider) Kind() string { return "chatgpt" }

// ValidateModel accepts any non-empty model; the Codex catalog moves fast.
func (p *chatGPTProvider) ValidateModel(model string) error {
	if strings.TrimSpace(model) == "" {
		return fmt.Errorf("model is required")
	}
	return nil
}

// Models lists models from the SIWC catalog (models[].slug), preserving
// server order. Entries with visibility set to anything other than "list"
// are hidden (per the SIWC models-and-inference example). A legacy platform
// shape (data[].id) is accepted as a fallback for custom baseURLs. Auth
// failures (401/403) are retried once after a serialized refresh before
// giving up.
func (p *chatGPTProvider) Models(ctx context.Context) ([]string, error) {
	creds, err := chatgptoauth.GetValidTokensWithSecrets(ctx, p.client, p.tokensPath, p.registerSecrets)
	if err != nil {
		return nil, err
	}
	models, err := p.fetchModels(ctx, creds)
	if err == nil {
		return models, nil
	}
	if !isChatGPTUnauthorized(err) {
		return nil, err
	}
	fresh, err := chatgptoauth.RefreshAndSaveWithStaleWithSecrets(ctx, p.client, p.tokensPath, creds.AccessToken, p.registerSecrets)
	if err != nil {
		return nil, err
	}
	models, err = p.fetchModels(ctx, fresh)
	if err != nil {
		return nil, annotateChatGPTAuthError(err)
	}
	return models, nil
}

func (p *chatGPTProvider) fetchModels(ctx context.Context, creds chatgptoauth.Tokens) ([]string, error) {
	modelsURL := p.baseURL + "/models"
	if isLegacyChatGPTBaseURL(p.baseURL) {
		sep := "?"
		if strings.Contains(modelsURL, "?") {
			sep = "&"
		}
		modelsURL += sep + "client_version=" + chatGPTClientVersion
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+creds.AccessToken)
	if isLegacyChatGPTBaseURL(p.baseURL) && creds.AccountID != "" {
		req.Header.Set("ChatGPT-Account-Id", creds.AccountID)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, &chatGPTStatusError{statusCode: resp.StatusCode, status: resp.Status, body: strings.TrimSpace(string(data))}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	windows := make(map[string]int)
	models, err := decodeChatGPTCatalog(data, windows)
	if err != nil {
		return nil, err
	}
	metadata, err := decodeChatGPTThinking(data)
	if err != nil {
		return nil, err
	}
	p.thinkingMu.Lock()
	p.thinkingModels = metadata
	p.contextWindows = windows
	p.thinkingMu.Unlock()
	return models, nil
}

func decodeChatGPTModels(data []byte) ([]string, error) {
	return decodeChatGPTCatalog(data, nil)
}
func decodeChatGPTCatalog(data []byte, windows map[string]int) ([]string, error) {
	var codex struct {
		Models []struct {
			Slug          string `json:"slug"`
			ID            string `json:"id"`
			Visibility    string `json:"visibility"`
			ContextWindow int    `json:"context_window"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &codex); err == nil && len(codex.Models) > 0 {
		models := make([]string, 0, len(codex.Models))
		for _, m := range codex.Models {
			// Per SIWC models-and-inference, only visibility=="list" models
			// are display candidates. Entries without a visibility field
			// (legacy Codex catalog) are kept.
			if m.Visibility != "" && m.Visibility != "list" {
				continue
			}
			id := m.Slug
			if id == "" {
				id = m.ID
			}
			if id != "" {
				if windows != nil && m.ContextWindow > 0 {
					windows[id] = m.ContextWindow
				}
				models = append(models, id)
			}
		}
		if len(models) > 0 {
			return models, nil
		}
	}
	var legacy struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &legacy); err != nil {
		return nil, fmt.Errorf("decode models: %w", err)
	}
	models := make([]string, 0, len(legacy.Data))
	for _, m := range legacy.Data {
		if m.ID != "" {
			models = append(models, m.ID)
		}
	}
	return models, nil
}

// splitChatGPTMessages lifts system messages into durable instructions text,
// sent as the leading developer message in input. The SIWC Responses route
// rejects system roles inside input, so they must not be sent there.
func splitChatGPTMessages(messages []Message) (string, []Message) {
	var systems []string
	rest := make([]Message, 0, len(messages))
	for _, m := range messages {
		if m.Role == "system" {
			if strings.TrimSpace(m.Content) != "" {
				systems = append(systems, m.Content)
			}
			continue
		}
		rest = append(rest, m)
	}
	return strings.Join(systems, "\n\n"), rest
}

// Complete sends a SIWC Responses request with the OAuth access token,
// refreshing once on 401 before giving up. An explicit thinking level is sent
// as the Responses reasoning object; empty preserves the provider default.
func (p *chatGPTProvider) Complete(ctx context.Context, input Request, onText StreamCallback) (Response, error) {
	options := input.ResponsesOptions()
	if options.StoreResponses || options.PreviousResponseID != "" || options.ConversationID != "" {
		return Response{}, fmt.Errorf("Sign in with ChatGPT over HTTP requires full conversation history and store:false")
	}
	level := strings.ToLower(strings.TrimSpace(input.Thinking))
	if level != "" && !validThinkingLevel(p.ThinkingCapability(input.Model), level) {
		return Response{}, fmt.Errorf("thinking level %q is not supported by model %q", input.Thinking, input.Model)
	}
	creds, err := chatgptoauth.GetValidTokensWithSecrets(ctx, p.client, p.tokensPath, p.registerSecrets)
	if err != nil {
		return Response{}, err
	}
	refreshed, retriedAvailability := false, false
	for {
		resp, err := p.doCodex(ctx, input, creds, onText)
		var status *chatGPTStatusError
		if !errors.As(err, &status) {
			return resp, err
		}
		delay, retryAvailability := status.availabilityRetryDelay()
		switch {
		case status.statusCode == http.StatusUnauthorized && !refreshed:
			creds, err = chatgptoauth.RefreshAndSaveWithStaleWithSecrets(ctx, p.client, p.tokensPath, creds.AccessToken, p.registerSecrets)
			if err != nil {
				return resp, err
			}
			refreshed = true
		case retryAvailability && !retriedAvailability && IsOfficialOpenAIEndpoint(p.baseURL):
			retriedAvailability = true
			select {
			case <-ctx.Done():
				return resp, ctx.Err()
			case <-time.After(delay):
			}
		default:
			return resp, annotateChatGPTAuthError(err)
		}
	}
}

func (p *chatGPTProvider) buildCodexBody(input Request, instructions string, rest []Message, useCache bool) map[string]any {
	options := input.ResponsesOptions()
	official := IsOfficialOpenAIEndpoint(p.baseURL)
	useConfigUpdate := p.SupportsConfigUpdate(input.Model) && options.UseBaselineThinking
	// Durable instructions lead the replayable history for implicit caching.
	items := chatGPTCacheInputWithConfig(instructions, rest, useConfigUpdate)
	topLevelInstructions := ""
	if options.RequestOnlyInstructions != "" {
		if official && chatGPTInstructionsAfterInput(input.Model) {
			topLevelInstructions = options.RequestOnlyInstructions
		} else {
			items = append(items, responsesMessage("developer", options.RequestOnlyInstructions, nil))
		}
	}
	cacheKey := ""
	if useCache && official && !usesAutomaticCacheRouting(input.Model) {
		cacheKey = options.PromptCacheKey
	}
	if !useCache || !official || !usesAutomaticCacheRouting(input.Model) {
		options.PromptCacheTTL = ""
	}
	// The Sign in with ChatGPT HTTP route only supports web search among
	// the hosted tools. Availability still depends on the model and account.
	var hostedTools []map[string]any
	for _, tool := range options.BuiltinTools {
		switch tool["type"] {
		case "web_search", "web_search_preview":
			hostedTools = append(hostedTools, tool)
		}
	}
	options.BuiltinTools = hostedTools
	options.Background = nil
	options.MaxOutputTokens = nil
	options.Metadata = nil
	options.Truncation = ""

	activeThinking := strings.ToLower(strings.TrimSpace(input.Thinking))
	if useConfigUpdate {
		input.Thinking = options.BaselineThinking
	}
	topLevelThinking := strings.ToLower(strings.TrimSpace(input.Thinking))
	capability := p.ThinkingCapability(input.Model)
	if capability.Supported && (activeThinking != "none" || topLevelThinking != "none") {
		options.Include = appendUnique(append([]string(nil), options.Include...), "reasoning.encrypted_content")
	}
	input.Responses = &options
	body := buildResponsesBody(input.Model, capability, input, items, cacheKey, useCache && official)
	body["store"] = false
	delete(body, "previous_response_id")
	delete(body, "conversation")
	if topLevelInstructions != "" {
		body["instructions"] = topLevelInstructions
	}
	return body
}

// gptModelAtLeast reports whether model is a versioned GPT slug at or above
// wantMajor.wantMinor (for example gpt-5.6, gpt-6-astra, gpt-6.2-sol).
func gptModelAtLeast(model string, wantMajor, wantMinor uint64) bool {
	version, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(model)), "gpt-")
	if !ok {
		return false
	}
	version, _, _ = strings.Cut(version, "-")
	majorText, minorText, hasMinor := strings.Cut(version, ".")
	major, err := strconv.ParseUint(majorText, 10, 32)
	if err != nil {
		return false
	}
	minor := uint64(0)
	if hasMinor {
		minor, err = strconv.ParseUint(minorText, 10, 32)
		if err != nil {
			return false
		}
	}
	return major > wantMajor || (major == wantMajor && minor >= wantMinor)
}

// Starting with GPT-6.2, OpenAI renders top-level instructions after input,
// beyond eligible cache breakpoints. Preserve the trailing position for
// other models by encoding the guidance as the last input item.
func chatGPTInstructionsAfterInput(model string) bool {
	return gptModelAtLeast(model, 6, 2)
}

// usesAutomaticCacheRouting reports whether model is GPT-5.6 or later. On
// GPT-5.6+, OpenAI handles cache routing automatically and recommends omitting
// prompt_cache_key unless separate per-customer accounting is needed; rotating
// a per-session key across sessions prevents cross-session prefix reuse.
func usesAutomaticCacheRouting(model string) bool {
	return gptModelAtLeast(model, 5, 6)
}

// SupportsConfigUpdate reports whether model is GPT-6 or later, which supports
// inline configuration_update input items to change reasoning.effort
// mid-conversation without mutating top-level reasoning.effort.
func SupportsConfigUpdate(model string) bool {
	return gptModelAtLeast(model, 6, 0)
}

// SupportsConfigUpdateFor reports whether provider/model currently accepts
// inline Responses configuration_update items. Providers implementing
// ConfigUpdateProvider can disable it dynamically after a 400 fallback.
func SupportsConfigUpdateFor(provider Provider, model string) bool {
	if typed, ok := provider.(ConfigUpdateProvider); ok {
		return typed.SupportsConfigUpdate(model)
	}
	return SupportsConfigUpdate(model)
}

type configUpdateFallback struct {
	mu          sync.RWMutex
	unsupported map[string]bool
}

func normalizeConfigUpdateModel(model string) string {
	return strings.ToLower(strings.TrimSpace(model))
}

func (c *configUpdateFallback) isUnsupported(model string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.unsupported[normalizeConfigUpdateModel(model)]
}

func (c *configUpdateFallback) markUnsupported(model string) {
	key := normalizeConfigUpdateModel(model)
	if key == "" {
		return
	}
	c.mu.Lock()
	if c.unsupported == nil {
		c.unsupported = map[string]bool{}
	}
	c.unsupported[key] = true
	c.mu.Unlock()
}

func isResponsesConfigUpdateRejection(statusCode int, body string) bool {
	return statusCode == http.StatusBadRequest && strings.Contains(strings.ToLower(body), "configuration_update")
}

func hasConfigUpdateMessage(messages []Message) bool {
	for _, m := range messages {
		if m.Role == RoleConfigurationUpdate && strings.TrimSpace(m.Content) != "" {
			return true
		}
	}
	return false
}

// isResponsesCacheFieldRejection reports whether a non-2xx Responses body is a
// cache-control rejection (for example, "prompt_cache_key is not supported
// on this model"). A 400 means the request was rejected before execution,
// so retrying once without any prompt_cache_* fields is safe and cannot
// double-bill.
func isResponsesCacheFieldRejection(statusCode int, body string) bool {
	if statusCode != http.StatusBadRequest {
		return false
	}
	lower := strings.ToLower(body)
	if strings.Contains(lower, "prompt_cache") || strings.Contains(lower, "comparison_response") {
		return true
	}
	// Generic historical shape used in fixtures (no param name).
	if strings.Contains(lower, "cache") && (strings.Contains(lower, "unsupported") || strings.Contains(lower, "not supported") || strings.Contains(lower, "invalid_parameter")) {
		return true
	}
	return false
}

// chatGPTStatusError preserves the HTTP status for retry decisions while
// keeping the user-facing "provider returned ..." message unchanged.
type chatGPTStatusError struct {
	statusCode int
	status     string
	body       string
	retryAfter string
}

func (e *chatGPTStatusError) Error() string {
	return fmt.Sprintf("provider returned %s: %s", e.status, e.body)
}

// SIWC documents these pre-stream errors as temporary. Respect Retry-After
// and surface the error when the requested wait exceeds the interactive budget.
func (e *chatGPTStatusError) availabilityRetryDelay() (time.Duration, bool) {
	if e.statusCode != http.StatusServiceUnavailable {
		return 0, false
	}
	var envelope struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(e.body), &envelope) != nil {
		return 0, false
	}
	switch envelope.Error.Code {
	case "subscription_sharing_user_unavailable", "subscription_sharing_usage_unavailable":
	default:
		return 0, false
	}
	const maxWait = 5 * time.Second
	if e.retryAfter == "" {
		return time.Second, true
	}
	if seconds, err := strconv.ParseUint(e.retryAfter, 10, 32); err == nil {
		delay := time.Duration(seconds) * time.Second
		return delay, delay <= maxWait
	}
	when, err := http.ParseTime(e.retryAfter)
	if err != nil {
		return 0, false
	}
	delay := max(0, time.Until(when))
	return delay, delay <= maxWait
}

func (p *chatGPTProvider) postCodexRaw(ctx context.Context, creds chatgptoauth.Tokens, payload []byte, legacySessionKey string, onText StreamCallback) (Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/responses", bytes.NewReader(payload))
	if err != nil {
		return Response{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+creds.AccessToken)
	legacy := isLegacyChatGPTBaseURL(p.baseURL)
	if legacy {
		if creds.AccountID != "" {
			req.Header.Set("ChatGPT-Account-Id", creds.AccountID)
		}
		if sessionID := p.legacySession(legacySessionKey); sessionID != "" {
			req.Header.Set("session-id", sessionID)
		}
		if turnState := p.getLegacyTurnState(); turnState != "" {
			req.Header.Set("x-codex-turn-state", turnState)
		}
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		body := strings.TrimSpace(string(data))
		return Response{}, &chatGPTStatusError{statusCode: resp.StatusCode, status: resp.Status, body: body, retryAfter: resp.Header.Get("Retry-After")}
	}
	if legacy {
		if turnState := strings.TrimSpace(resp.Header.Get("x-codex-turn-state")); turnState != "" {
			p.setLegacyTurnState(turnState)
		}
	}
	return parseResponsesStream(resp.Body, onText)
}

func (p *chatGPTProvider) sendCodex(ctx context.Context, creds chatgptoauth.Tokens, body map[string]any, laneKey string, onText StreamCallback) (Response, error) {
	if p.ws != nil {
		resp, err := p.ws.complete(ctx, creds, body, laneKey, onText)
		if !errors.Is(err, errWSUnavailable) {
			return resp, err
		}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return Response{}, err
	}
	return p.postCodexRaw(ctx, creds, payload, laneKey, onText)
}

func (p *chatGPTProvider) doCodex(ctx context.Context, input Request, creds chatgptoauth.Tokens, onText StreamCallback) (Response, error) {
	instructions, rest := splitChatGPTMessages(input.Messages)
	options := input.ResponsesOptions()
	body := p.buildCodexBody(input, instructions, rest, true)
	_, usedCache := body["prompt_cache_key"]
	cacheOpts, _ := body["prompt_cache_options"].(map[string]any)
	_, usedComparison := cacheOpts["comparison_response_id"]
	_, usedTTL := cacheOpts["ttl"]
	usedConfigUpdate := p.SupportsConfigUpdate(input.Model) && options.UseBaselineThinking && hasConfigUpdateMessage(rest)
	resp, err := p.sendCodex(ctx, creds, body, options.PromptCacheKey, onText)
	resp.ComparisonStatus = input.comparisonStatus()
	if err == nil {
		return resp, nil
	}
	var status *chatGPTStatusError
	if !errors.As(err, &status) {
		return resp, err
	}
	// Fall back once without the rejected prompt_cache_* field. A key
	// rejection strips all cache fields; a comparison/ttl-only rejection keeps
	// the stable key so accounting separation survives. Stripping cannot
	// double-bill (a 400 rejects before execution) and keeps the reusable
	// prefix byte-identical.
	if (usedCache || usedComparison || usedTTL) && isResponsesCacheFieldRejection(status.statusCode, status.body) {
		lower := strings.ToLower(status.body)
		mentionsKey := strings.Contains(lower, "prompt_cache_key")
		mentionsComparison := strings.Contains(lower, "comparison_response")
		mentionsTTL := strings.Contains(lower, "ttl")
		mentionsOptions := strings.Contains(lower, "prompt_cache_options")
		cleanInput := input
		cleanOpts := input.ResponsesOptions()
		useCache := true
		strippedComparison := false
		if mentionsKey || (!mentionsComparison && !mentionsTTL && !mentionsOptions) {
			// Key rejection, or generic cache rejection without a field
			// name: strip all cache fields to avoid looping into the same
			// 400 (previously the keyless fallback always ran).
			useCache = false
			strippedComparison = usedComparison
			cleanOpts.ComparisonResponseID = ""
			cleanOpts.PromptCacheTTL = ""
		} else {
			if mentionsComparison || mentionsOptions || (usedComparison && !mentionsTTL) {
				strippedComparison = usedComparison
				cleanOpts.ComparisonResponseID = ""
			}
			if mentionsTTL || mentionsOptions || (usedTTL && !mentionsComparison) {
				cleanOpts.PromptCacheTTL = ""
			}
		}
		cleanInput.Responses = &cleanOpts
		clean := p.buildCodexBody(cleanInput, instructions, rest, useCache)
		retry, err := p.sendCodex(ctx, creds, clean, options.PromptCacheKey, onText)
		retry.ComparisonStatus = resp.ComparisonStatus
		if strippedComparison {
			retry.ComparisonStatus = CacheComparisonRetriedWithoutID
		}
		return retry, err
	}
	if usedConfigUpdate && isResponsesConfigUpdateRejection(status.statusCode, status.body) {
		p.configUpdate.markUnsupported(input.Model)
		cleanInput := input
		cleanOpts := input.ResponsesOptions()
		cleanOpts.UseBaselineThinking = false
		cleanInput.Responses = &cleanOpts
		clean := p.buildCodexBody(cleanInput, instructions, rest, true)
		retry, err := p.sendCodex(ctx, creds, clean, options.PromptCacheKey, onText)
		retry.ComparisonStatus = resp.ComparisonStatus
		return retry, err
	}
	return resp, err
}

func isChatGPTUnauthorized(err error) bool {
	var status *chatGPTStatusError
	return errors.As(err, &status) && status.statusCode == http.StatusUnauthorized
}

// annotateChatGPTAuthError adds recovery guidance to a final 401/403 after
// the refresh retry. The legacy chatgpt.com/backend-api/codex route rejects
// third-party OAuth clients with
// rejected_by_access_enforcement/no_matching_rule; the supported SIWC route
// is https://api.openai.com/v1.
func annotateChatGPTAuthError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if strings.Contains(msg, "rejected_by_access_enforcement") || strings.Contains(msg, "no_matching_rule") {
		return fmt.Errorf("%w; ChatGPT plan request rejected (no_matching_rule): use the default SIWC endpoint https://api.openai.com/v1 (remove any chatgpt base_url override pointing at chatgpt.com/backend-api) and re-authenticate with ChatGPT in `qcode setup`", err)
	}
	if isChatGPTUnauthorized(err) {
		return fmt.Errorf("%w; re-authenticate with ChatGPT in `qcode setup` and confirm ChatGPT plan access", err)
	}
	return err
}
