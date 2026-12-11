package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
)

const geminiNativeRoute = "generate-content"

type modelCatalog struct {
	models  map[string]catalogModel
	expires time.Time
}

type catalogModel struct {
	advertised bool
	route      string
	context    int
	options    ProviderModelOptions
	reasoning  *bool
}

type catalogEntry struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	API         json.RawMessage `json:"api"`
	Recommended string          `json:"recommended_api"`
	Endpoints   []string        `json:"supported_endpoints"`
	Methods     []string        `json:"supportedGenerationMethods"`
	InputLimit  int             `json:"inputTokenLimit"`
	Limit       struct {
		Context int `json:"context"`
	} `json:"limit"`
	Modalities struct {
		Output []string `json:"output"`
	} `json:"modalities"`
	Capabilities json.RawMessage `json:"capabilities"`
}

type catalogCapabilities struct {
	Reasoning struct {
		Supported *bool    `json:"supported"`
		Effort    []string `json:"effort"`
		Toggle    bool     `json:"toggle"`
	} `json:"reasoning"`
}

func (p *openAIProvider) defaultRoute(model string) string {
	switch p.name {
	case "openai":
		return openCodeGoResponsesRoute
	case "opencode-go":
		return legacyOpenCodeRoute(model)
	case "gemini":
		if geminiUseNative(p) {
			return geminiNativeRoute
		}
		return openCodeGoChatRoute
	}
	return ""
}

func normalizeProtocol(value string) string {
	value = strings.TrimPrefix(strings.TrimPrefix(value, "/"), "v1/")
	if value == "chat-completions" {
		return openCodeGoChatRoute
	}
	return value
}

func (p *openAIProvider) advertisedRoute(m catalogEntry, native bool) string {
	if len(m.Modalities.Output) > 0 && !slices.Contains(m.Modalities.Output, "text") {
		return ""
	}
	if native {
		if len(m.Methods) > 0 && !slices.Contains(m.Methods, "generateContent") && !slices.Contains(m.Methods, "streamGenerateContent") {
			return ""
		}
		return geminiNativeRoute
	}
	var api map[string]json.RawMessage
	// Some gateways use "api" for a URL instead of a protocol map.
	_ = json.Unmarshal(m.API, &api)
	protocols := make(map[string]bool)
	for key := range api {
		protocols[normalizeProtocol(key)] = true
	}
	for _, key := range m.Endpoints {
		protocols[normalizeProtocol(key)] = true
	}
	preferred := normalizeProtocol(m.Recommended)
	if len(protocols) == 0 && preferred != "" {
		protocols[preferred] = true
	}
	for _, route := range []string{preferred, openCodeGoResponsesRoute, openCodeGoChatRoute, openCodeGoMessagesRoute, geminiNativeRoute} {
		if !protocols[route] {
			continue
		}
		switch route {
		case openCodeGoResponsesRoute, openCodeGoChatRoute, openCodeGoMessagesRoute:
			return route
		case geminiNativeRoute:
			if p.name == "gemini" {
				return route
			}
		}
	}
	if protocols["embeddings"] || protocols["systemone"] {
		return ""
	}
	if p.name == "opencode-go" && len(protocols) > 0 {
		return openCodeGoChatRoute
	}
	return p.defaultRoute(m.ID)
}

type catalogPage struct {
	Data   []catalogEntry `json:"data"`
	Models []catalogEntry `json:"models"`
	Next   string         `json:"nextPageToken"`
}

func (p *openAIProvider) readModelCatalog(r io.Reader) ([]string, error) {
	var payload catalogPage
	if err := json.NewDecoder(r).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode provider models: %w", err)
	}
	return p.installCatalog(payload)
}

func (p *openAIProvider) installCatalog(payload catalogPage) ([]string, error) {
	if payload.Data == nil && (p.name != "gemini" || payload.Models == nil) {
		return nil, fmt.Errorf("provider catalog is missing data")
	}
	table := &modelCatalog{models: make(map[string]catalogModel), expires: time.Now().Add(time.Hour)}
	var ids []string
	add := func(m catalogEntry, native bool) {
		if native {
			m.ID = m.Name
		}
		if p.name == "gemini" {
			m.ID = normalizeGeminiModelID(m.ID)
			if isKnownGeminiEmbeddingModel(m.ID) {
				return
			}
		}
		if _, ok := table.models[m.ID]; ok || m.ID == "" {
			return
		}
		route := p.advertisedRoute(m, native)
		// Extensions vary across gateways. A different capabilities schema
		// must not invalidate the model list or its protocol information.
		var caps catalogCapabilities
		_ = json.Unmarshal(m.Capabilities, &caps)
		reasoning := caps.Reasoning
		options := ProviderModelOptions{Toggle: reasoning.Toggle}
		for _, v := range reasoning.Effort {
			if value, ok := normalizeThinkingChoice(v); ok {
				options.Effort = appendUnique(options.Effort, value)
			}
		}
		limit := m.Limit.Context
		if native {
			limit = m.InputLimit
		}
		table.models[m.ID] = catalogModel{
			advertised: len(m.Endpoints) > 0 || m.Recommended != "" || len(m.API) > 0,
			route:      route, context: limit, options: options, reasoning: reasoning.Supported,
		}
		if route != "" {
			ids = append(ids, m.ID)
		}
	}
	if p.name == "gemini" {
		for _, m := range payload.Models {
			add(m, true)
		}
	}
	for _, m := range payload.Data {
		add(m, false)
	}
	p.routes.Store(table)
	return ids, nil
}

func (p *openAIProvider) catalogInfo(model string) (catalogModel, bool) {
	if p.name == "gemini" {
		model = normalizeGeminiModelID(model)
	}
	if table := p.routes.Load(); table != nil {
		m, ok := table.models[model]
		return m, ok
	}
	return catalogModel{}, false
}

func (p *openAIProvider) ModelRoute(model string) string {
	if m, ok := p.catalogInfo(model); ok {
		return m.route
	}
	return p.defaultRoute(model)
}

func (p *openAIProvider) needsDiscovery() bool {
	switch p.name {
	case "opencode-go":
		return true
	case "openai":
		return !IsOfficialOpenAIEndpoint(p.baseURL)
	case "gemini":
		return !geminiUseNative(p)
	default:
		return false
	}
}

// DiscoverModel loads protocol metadata before validating a CLI thinking level.
func (p *openAIProvider) DiscoverModel(ctx context.Context, model string) error {
	if !p.needsDiscovery() || p.routes.Load().fresh() {
		return nil
	}
	p.routeRefresh.Lock()
	defer p.routeRefresh.Unlock()
	table := p.routes.Load()
	if table.fresh() {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := p.fetchModels(lookup); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Older proxies may serve inference without a model listing.
		if _, known := p.catalogInfo(model); !known && p.name == "opencode-go" && IsOfficialOpenCodeGoEndpoint(p.baseURL) {
			return fmt.Errorf("discover OpenCode Go model protocol: %w", err)
		}
		retry := &modelCatalog{expires: time.Now().Add(time.Minute)}
		if table != nil {
			retry.models = table.models
		}
		p.routes.Store(retry)
	}
	return nil
}

func (p *openAIProvider) resolveModelRoute(ctx context.Context, model string) (string, error) {
	if err := p.DiscoverModel(ctx, model); err != nil {
		return "", err
	}
	route := p.ModelRoute(model)
	if route == "" {
		return "", fmt.Errorf("model %q does not support text generation", model)
	}
	return route, nil
}

func (t *modelCatalog) fresh() bool { return t != nil && time.Now().Before(t.expires) }

// A missing endpoint is safe to retry before any stream starts. A model
// lookup error, rate limit or rejected payload must reach the caller.
func (p *openAIProvider) canTryChat(input Request, err error) bool {
	var status *responsesStatusError
	if !errors.As(err, &status) || IsOfficialOpenAIEndpoint(p.baseURL) {
		return false
	}
	info, _ := p.catalogInfo(input.Model)
	opts := input.ResponsesOptions()
	if info.advertised || opts.StoreResponses || opts.PreviousResponseID != "" || opts.ConversationID != "" {
		return false
	}
	if status.statusCode == http.StatusMethodNotAllowed {
		return true
	}
	if status.statusCode != http.StatusNotFound {
		return false
	}
	body := strings.ToLower(strings.TrimSpace(status.body))
	switch body {
	case "", "not found", "404 page not found", `{"detail":"not found"}`:
		return true
	}
	return strings.Contains(body, "cannot post ") && strings.Contains(body, "/responses")
}

func (p *openAIProvider) rememberChatRoute(model string) {
	p.routeRefresh.Lock()
	defer p.routeRefresh.Unlock()
	current := p.routes.Load()
	if current == nil || current.models[model].advertised {
		return
	}
	next := *current
	next.models = maps.Clone(current.models)
	if next.models == nil {
		next.models = make(map[string]catalogModel)
	}
	info := next.models[model]
	info.route = openCodeGoChatRoute
	next.models[model] = info
	p.routes.Store(&next)
}
