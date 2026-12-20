package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
)

type responsesPartialCall struct {
	index            int
	itemID, id, name string
	streamed, final  string
	replayed         bool
}

// Some gateways omit output_index on deltas or renumber the final output.
// Prefer stable identities and only fall back to a compatible slot.
type responsesCalls []*responsesPartialCall

func (calls *responsesCalls) resolve(index int, itemID, callID string) *responsesPartialCall {
	var match *responsesPartialCall
	for _, part := range *calls {
		if (itemID != "" && part.itemID == itemID) || (callID != "" && part.id == callID) {
			match = part
			break
		}
		// A gateway can omit both identifiers on a delta for a lone call.
		sameSlot := part.index == index || (len(*calls) == 1 && (index < 0 || part.index < 0))
		if sameSlot && (itemID == "" || part.itemID == "") && (callID == "" || part.id == "") {
			match = part
		}
	}
	if match == nil {
		match = &responsesPartialCall{index: index}
		*calls = append(*calls, match)
	}
	if match.index < 0 && index >= 0 {
		match.index = index
	}
	if itemID != "" {
		match.itemID = itemID
	}
	if callID != "" {
		match.id = callID
	}
	return match
}

func emptyResponsesArgs(args string) bool {
	args = strings.TrimSpace(args)
	return len(args) >= 2 && args[0] == '{' && args[len(args)-1] == '}' && strings.TrimSpace(args[1:len(args)-1]) == ""
}

// A valid completed snapshot supersedes deltas. Gateways sometimes send an
// empty object as a placeholder, including on the last event.
func (p *responsesPartialCall) snapshot(args string) {
	if strings.TrimSpace(args) == "" {
		return
	}
	// Keep an invalid snapshot only when it is the sole evidence, so
	// finalization reports the malformed call instead of executing {}.
	if (!json.Valid([]byte(args)) || emptyResponsesArgs(args)) && (p.final != "" || p.streamed != "") {
		return
	}
	p.final = args
}

func (p *responsesPartialCall) arguments() string {
	if p.final != "" {
		return p.final
	}
	if strings.TrimSpace(p.streamed) == "" {
		return "{}"
	}
	return p.streamed
}

type responsesContentIndex struct{ output, content int }

// completeResponses adapts qcode's normalized turn representation to the
// OpenAI Responses protocol used by the OpenCode Go Muse, Luna, and Grok
// routes. It intentionally lives beside, rather than inside, the older Chat
// Completions adapter: the two APIs have different continuation semantics.
// Thinking levels are sent as the Responses reasoning object when the model
// advertises them.
// Cache policy (#81): this route never emits prompt_cache_key, even when
// Request carries a key. Only the official OpenAI Responses route (the
// openai provider) may transmit that field.
func (p *openAIProvider) completeResponses(ctx context.Context, input Request, onText StreamCallback) (Response, error) {
	options := input.ResponsesOptions()
	if options.PreviousResponseID != "" && options.ConversationID != "" {
		return Response{}, errors.New("Responses: use either PreviousResponseID or ConversationID")
	}
	inputItems := responsesInput(input.Messages)
	capability := p.thinkingCapabilityForRoute(input.Model, openCodeGoResponsesRoute)
	payload, err := json.Marshal(buildResponsesBody(input.Model, capability, input, inputItems, "", false))
	if err != nil {
		return Response{}, err
	}
	resp, err := p.postResponses(ctx, payload, onText)
	resp.ComparisonStatus = input.comparisonStatus()
	var status *responsesStatusError
	if options.ComparisonResponseID == "" || !errors.As(err, &status) ||
		(status.statusCode != http.StatusBadRequest && status.statusCode != http.StatusNotFound) {
		return resp, err
	}
	lower := strings.ToLower(status.body)
	if !strings.Contains(lower, "prompt_cache_options") && !strings.Contains(lower, "comparison_response") {
		return resp, err
	}

	// Only diagnostics can be removed safely. A continuation payload may
	// contain just the new items, so retrying it needs history from the caller.
	options.ComparisonResponseID = ""
	input.Responses = &options
	payload, err = json.Marshal(buildResponsesBody(input.Model, capability, input, inputItems, "", false))
	if err != nil {
		return resp, err
	}
	retry, err := p.postResponses(ctx, payload, onText)
	retry.ComparisonStatus = CacheComparisonRetriedWithoutID
	return retry, err
}

func (p *openAIProvider) postResponses(ctx context.Context, payload []byte, onText StreamCallback) (Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/responses", bytes.NewReader(payload))
	if err != nil {
		return Response{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if p.userAgent != "" {
		req.Header.Set("User-Agent", p.userAgent)
	}
	if p.sessionID != "" {
		req.Header.Set("x-opencode-session", p.sessionID)
	}
	if p.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return Response{}, &responsesStatusError{statusCode: resp.StatusCode, status: resp.Status, body: strings.TrimSpace(string(data))}
	}
	return parseResponsesStream(resp.Body, onText)
}

// completeOpenAIResponses speaks the OpenAI Responses API with API-key auth —
// the only wire protocol the openai provider speaks. It shares the wire
// builder, stream parser and cache-field fallbacks with the ChatGPT (SIWC)
// and OpenCode Go routes, but keeps the official OpenAI contract:
// prompt_cache_key only against the official endpoint on pre-GPT-5.6 models
// (GPT-5.6+ routes automatically and omits the key for cross-session prefix
// reuse), and store:false unless the caller opts into stored state or
// continuation, because qcode resends the full history every turn.
func (p *openAIProvider) completeOpenAIResponses(ctx context.Context, input Request, onText StreamCallback) (Response, error) {
	options := input.ResponsesOptions()
	if options.PreviousResponseID != "" && options.ConversationID != "" {
		return Response{}, errors.New("Responses: use either PreviousResponseID or ConversationID")
	}
	capability := p.ThinkingCapability(input.Model)
	official := IsOfficialOpenAIEndpoint(p.baseURL)
	// Durable system content leads the input as a developer message, matching
	// the cache policy shared with the ChatGPT route. Request-only guidance is
	// either top-level instructions (GPT-6.2+ official endpoint, billed
	// uncached) or a trailing developer message everywhere else.
	instructions, rest := splitChatGPTMessages(input.Messages)
	afterInput := official && options.RequestOnlyInstructions != "" && chatGPTInstructionsAfterInput(input.Model)
	cacheKey := ""
	if official && !usesAutomaticCacheRouting(input.Model) {
		cacheKey = options.PromptCacheKey
	}
	build := func(in Request, key string, allowCacheOptions bool) map[string]any {
		opts := in.ResponsesOptions()
		useConfigUpdate := p.SupportsConfigUpdate(in.Model) && opts.UseBaselineThinking
		items := chatGPTCacheInputWithConfig(instructions, rest, useConfigUpdate)
		if opts.RequestOnlyInstructions != "" && !afterInput {
			items = append(items, responsesMessage("developer", opts.RequestOnlyInstructions, nil))
		}
		if !allowCacheOptions || !official || !usesAutomaticCacheRouting(in.Model) {
			opts.PromptCacheTTL = ""
		}
		activeThinking := strings.ToLower(strings.TrimSpace(in.Thinking))
		if useConfigUpdate {
			in.Thinking = opts.BaselineThinking
		}
		topLevelThinking := strings.ToLower(strings.TrimSpace(in.Thinking))
		if capability.Supported && !opts.StoreResponses && opts.PreviousResponseID == "" && opts.ConversationID == "" && (activeThinking != "none" || topLevelThinking != "none") {
			opts.Include = appendUnique(append([]string(nil), opts.Include...), "reasoning.encrypted_content")
		}
		in.Responses = &opts
		body := buildResponsesBody(in.Model, capability, in, items, key, official && allowCacheOptions)
		if !opts.StoreResponses && opts.PreviousResponseID == "" && opts.ConversationID == "" {
			body["store"] = false
		}
		// Reasoning models reject temperature, mirroring the Chat path.
		if in.Temperature != nil && !capability.Supported {
			body["temperature"] = *in.Temperature
		}
		if afterInput {
			body["instructions"] = opts.RequestOnlyInstructions
		}
		return body
	}
	firstBody := build(input, cacheKey, true)
	_, usedCache := firstBody["prompt_cache_key"]
	cacheOpts, _ := firstBody["prompt_cache_options"].(map[string]any)
	_, usedComparison := cacheOpts["comparison_response_id"]
	_, usedTTL := cacheOpts["ttl"]
	usedConfigUpdate := p.SupportsConfigUpdate(input.Model) && options.UseBaselineThinking && hasConfigUpdateMessage(rest)
	payload, err := json.Marshal(firstBody)
	if err != nil {
		return Response{}, err
	}
	resp, err := p.postResponses(ctx, payload, onText)
	resp.ComparisonStatus = input.comparisonStatus()
	if err == nil {
		return resp, nil
	}
	var status *responsesStatusError
	if !errors.As(err, &status) {
		return resp, err
	}
	// Only a cache-field or configuration_update rejection is safe to retry:
	// the request was rejected before execution, so no completion is replayed.
	// Nothing to strip means no retry — sending the identical payload again
	// cannot help. Any other failure is returned unchanged.
	if (usedCache || usedComparison || usedTTL) && isResponsesCacheFieldRejection(status.statusCode, status.body) {
		// A key rejection strips all cache fields; a comparison/ttl-only
		// rejection keeps the stable key so accounting separation survives.
		lower := strings.ToLower(status.body)
		mentionsKey := strings.Contains(lower, "prompt_cache_key")
		mentionsComparison := strings.Contains(lower, "comparison_response")
		mentionsTTL := strings.Contains(lower, "ttl")
		mentionsOptions := strings.Contains(lower, "prompt_cache_options")
		cleanInput := input
		cleanOpts := input.ResponsesOptions()
		cleanKey := cacheKey
		allowCacheOptions := true
		strippedComparison := false
		if mentionsKey || (!mentionsComparison && !mentionsTTL && !mentionsOptions) {
			cleanKey = ""
			allowCacheOptions = false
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
		cleanPayload, err := json.Marshal(build(cleanInput, cleanKey, allowCacheOptions))
		if err != nil {
			return resp, err
		}
		retry, retryErr := p.postResponses(ctx, cleanPayload, onText)
		retry.ComparisonStatus = resp.ComparisonStatus
		if strippedComparison {
			retry.ComparisonStatus = CacheComparisonRetriedWithoutID
		}
		return retry, retryErr
	}
	if usedConfigUpdate && isResponsesConfigUpdateRejection(status.statusCode, status.body) {
		p.configUpdate.markUnsupported(input.Model)
		cleanInput := input
		cleanOpts := input.ResponsesOptions()
		cleanOpts.UseBaselineThinking = false
		cleanInput.Responses = &cleanOpts
		cleanPayload, err := json.Marshal(build(cleanInput, cacheKey, true))
		if err != nil {
			return resp, err
		}
		retry, retryErr := p.postResponses(ctx, cleanPayload, onText)
		retry.ComparisonStatus = resp.ComparisonStatus
		return retry, retryErr
	}
	return resp, err
}

// responsesStatusError preserves the HTTP status for retry decisions while
// keeping the user-facing "provider returned ..." message unchanged.
type responsesStatusError struct {
	statusCode int
	status     string
	body       string
}

func (e *responsesStatusError) Error() string {
	return fmt.Sprintf("provider returned %s: %s", e.status, e.body)
}

// allowedResponsesBuiltins is the closed set of server-side tool types qcode
// forwards. Unknown types are dropped so a typo cannot silently change the
// cached tool prefix.
var allowedResponsesBuiltins = map[string]bool{
	"web_search":           true,
	"web_search_preview":   true,
	"file_search":          true,
	"code_interpreter":     true,
	"computer":             true,
	"computer_use_preview": true,
	"image_generation":     true,
	"mcp":                  true,
}

// responsesBuiltinTools filters passthrough built-in tools to the known set.
func responsesBuiltinTools(extra []map[string]any) []map[string]any {
	var out []map[string]any
	for _, tool := range extra {
		if tool == nil {
			continue
		}
		typ, _ := tool["type"].(string)
		if !allowedResponsesBuiltins[typ] {
			continue
		}
		out = append(out, tool)
	}
	return out
}

// buildResponsesBody is the shared Responses request builder used by the
// openai/opencode-go and chatgpt providers (issues #115/#116). Zero-value
// opt-ins are omitted so the default wire stays stateless +
// implicit-cache-only: store:false, full history resend, function tools only,
// no comparison, no structured-output overrides.
//
// inputItems is the already-encoded input array (chatgpt prepends durable
// instructions; other routes pass responsesInput directly). cacheKey is the
// session-stable prompt_cache_key; it is only emitted when official==true and
// non-empty, preserving the #81/Codex-parity policy.
func buildResponsesBody(model string, capability ThinkingCapability, input Request, inputItems []any, cacheKey string, official bool) map[string]any {
	options := input.ResponsesOptions()
	body := map[string]any{
		"model":  model,
		"input":  inputItems,
		"stream": true,
	}
	// Stateful continuation is opt-in. A previous_response_id chain requires
	// server-side storage, so requesting a continuation implies store:true
	// even when the caller only set PreviousResponseID. Otherwise store is
	// omitted so the opencode-go Responses route keeps its previous wire
	// (no store key, server default); the chatgpt wrapper re-adds
	// store:false to preserve the SIWC stateless contract.
	if options.StoreResponses || options.PreviousResponseID != "" || options.ConversationID != "" {
		body["store"] = true
	}
	if options.PreviousResponseID != "" {
		body["previous_response_id"] = options.PreviousResponseID
	}
	if options.ConversationID != "" {
		body["conversation"] = options.ConversationID
	}
	fields := thinkingFields(capability, input.Thinking)
	if options.ReasoningSummary != "" {
		// Override the summary detail while keeping the effort from
		// thinkingFields. When no effort is set, synthesize the minimal
		// reasoning object so the summary override still has an effect.
		var reasoning map[string]any
		if raw, ok := fields["reasoning"].(map[string]any); ok {
			reasoning = raw
		} else {
			reasoning = map[string]any{}
			fields = map[string]any{"reasoning": reasoning}
		}
		reasoning["summary"] = options.ReasoningSummary
	}
	for field, value := range fields {
		// Skip empty reasoning objects (no effort and no summary override).
		if field == "reasoning" {
			if m, ok := value.(map[string]any); ok && len(m) == 0 {
				continue
			}
		}
		body[field] = value
	}
	if official && cacheKey != "" {
		body["prompt_cache_key"] = cacheKey
	}
	var cacheOptions map[string]any
	if options.ComparisonResponseID != "" {
		cacheOptions = map[string]any{"comparison_response_id": options.ComparisonResponseID}
	}
	if official && (options.PromptCacheTTL == "30m" || options.PromptCacheTTL == "12h") {
		if cacheOptions == nil {
			cacheOptions = map[string]any{}
		}
		cacheOptions["ttl"] = options.PromptCacheTTL
	}
	if len(cacheOptions) > 0 {
		body["prompt_cache_options"] = cacheOptions
	}
	tools := make([]map[string]any, 0, len(input.Tools)+len(options.BuiltinTools))
	for _, tool := range input.Tools {
		item := map[string]any{"type": "function", "name": tool.Name}
		if tool.Description != "" {
			item["description"] = tool.Description
		}
		if tool.Parameters != nil {
			item["parameters"] = tool.Parameters
		}
		tools = append(tools, item)
	}
	tools = append(tools, responsesBuiltinTools(options.BuiltinTools)...)
	if len(tools) > 0 {
		body["tools"] = tools
	}
	if options.ToolChoice != nil {
		body["tool_choice"] = options.ToolChoice
	}
	if options.ParallelToolCalls != nil {
		body["parallel_tool_calls"] = *options.ParallelToolCalls
	}
	if options.ResponseFormat != nil {
		format := map[string]any{"type": options.ResponseFormat.Type}
		if options.ResponseFormat.Name != "" {
			format["name"] = options.ResponseFormat.Name
		}
		if options.ResponseFormat.Schema != nil {
			format["schema"] = options.ResponseFormat.Schema
		}
		if options.ResponseFormat.Strict != nil {
			format["strict"] = *options.ResponseFormat.Strict
		}
		text := map[string]any{"format": format}
		if options.Verbosity != "" {
			text["verbosity"] = options.Verbosity
		}
		body["text"] = text
	} else if options.Verbosity != "" {
		body["text"] = map[string]any{"verbosity": options.Verbosity}
	}
	if options.MaxOutputTokens != nil {
		body["max_output_tokens"] = *options.MaxOutputTokens
	}
	if options.ServiceTier != "" {
		body["service_tier"] = options.ServiceTier
	}
	if options.Metadata != nil {
		body["metadata"] = options.Metadata
	}
	if options.Background != nil {
		body["background"] = *options.Background
	}
	if options.Truncation != "" {
		body["truncation"] = options.Truncation
	}
	if len(options.Include) > 0 {
		body["include"] = options.Include
	}
	return body
}

func responsesInput(messages []Message) []any {
	return responsesInputWithConfig(messages, false)
}

// Untagged sessions can contain either native Responses items or a Chat
// Completions reasoning_details array (e.g. type "reasoning.encrypted").
// Only native output can stand in for the assistant message and its calls.
func responsesReplayItems(message Message) []json.RawMessage {
	if len(message.ReasoningDetails) == 0 || message.ReplayProtocol != "" && message.ReplayProtocol != openCodeGoResponsesRoute {
		return nil
	}
	var items []json.RawMessage
	if json.Unmarshal(message.ReasoningDetails, &items) != nil {
		return nil
	}
	if message.ReplayProtocol == "" {
		for _, raw := range items {
			var item struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(raw, &item) != nil {
				return nil
			}
			if item.Type != "message" && item.Type != "reasoning" && !strings.HasSuffix(item.Type, "_call") {
				return nil
			}
		}
	}
	return items
}

func responsesInputWithConfig(messages []Message, allowConfigUpdate bool) []any {
	items := make([]any, 0, len(messages))
	for _, message := range messages {
		switch message.Role {
		case RoleConfigurationUpdate:
			effort := strings.ToLower(strings.TrimSpace(message.Content))
			if allowConfigUpdate && effort != "" {
				items = append(items, map[string]any{
					"type":      "configuration_update",
					"reasoning": map[string]any{"effort": effort},
				})
			}
		case "tool":
			items = append(items, map[string]any{"type": "function_call_output", "call_id": message.ToolCallID, "output": message.Content})
		case "assistant":
			// A completed Responses turn can contain encrypted reasoning and
			// function-call items needed by a later tool continuation. Replaying
			// the original output items is more reliable than reconstructing them.
			if saved := responsesReplayItems(message); len(saved) > 0 {
				for _, item := range saved {
					items = append(items, item)
				}
				continue
			}
			// Skip empty assistant text when tool calls follow: the
			// function_call items already carry the turn. Emitting an empty
			// output_text alongside them is redundant.
			if strings.TrimSpace(message.Content) != "" || len(message.ToolCalls) == 0 {
				items = append(items, responsesMessage("assistant", message.Content, nil))
			}
			for _, call := range message.ToolCalls {
				items = append(items, map[string]any{"type": "function_call", "call_id": call.ID, "name": call.Name, "arguments": string(call.Arguments)})
			}
		default:
			items = append(items, responsesMessage(message.Role, message.Content, message.Images))
		}
	}
	return items
}

func responsesMessage(role, text string, images []Image) map[string]any {
	contentType := "input_text"
	if role == "assistant" {
		// The Responses API validates assistant message content strictly:
		// only output_text (and refusal) are accepted. Sending input_text
		// here fails the second turn (after tool calls) with
		// "Invalid value: 'input_text' ... param: input[1].content[0]".
		contentType = "output_text"
	}
	content := make([]map[string]any, 0, len(images)+1)
	if text != "" || len(images) == 0 {
		content = append(content, map[string]any{"type": contentType, "text": text})
	}
	for _, image := range images {
		content = append(content, map[string]any{"type": "input_image", "image_url": "data:" + image.MediaType + ";base64," + base64.StdEncoding.EncodeToString(image.Data)})
	}
	return map[string]any{"role": role, "content": content}
}

// responsesUsageWire is the private Responses usage shape shared by the
// ChatGPT and OpenCode Go Responses routes. Pointer fields preserve
// presence: nil means unreported, a pointer to zero is an explicitly
// reported zero. Only documented detail paths are mapped:
// input_tokens_details.cached_tokens,
// input_tokens_details.cache_write_tokens (falling back to summing documented
// cache_write_tokens_details TTL buckets when cache_write_tokens is omitted),
// and output_tokens_details.reasoning_tokens. No other write path is mapped;
// writes are never inferred from cache misses.
type responsesUsageWire struct {
	InputTokens        *int `json:"input_tokens"`
	OutputTokens       *int `json:"output_tokens"`
	InputTokensDetails *struct {
		CachedTokens            *int `json:"cached_tokens"`
		CacheWriteTokens        *int `json:"cache_write_tokens"`
		CacheWriteTokensDetails *struct {
			TTL30mTokens *int `json:"ttl_30m_tokens"`
			TTL12hTokens *int `json:"ttl_12h_tokens"`
		} `json:"cache_write_tokens_details"`
	} `json:"input_tokens_details"`
	OutputTokensDetails *struct {
		ReasoningTokens *int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

// mergeInto folds one usage snapshot into the accumulator by presence: only
// explicitly present fields replace earlier values. Missing or null fields
// leave earlier values intact, while an explicit zero replaces a previous
// value. UncachedInputTokens is never derived here; no exact subtraction is
// permitted without documented component semantics.
func (w *responsesUsageWire) mergeInto(acc *Usage) {
	if w == nil || acc == nil {
		return
	}
	if w.InputTokens != nil {
		acc.InputTokens = w.InputTokens
	}
	if w.OutputTokens != nil {
		acc.OutputTokens = w.OutputTokens
	}
	if w.InputTokensDetails != nil {
		if w.InputTokensDetails.CachedTokens != nil {
			acc.CacheReadTokens = w.InputTokensDetails.CachedTokens
		}
		if w.InputTokensDetails.CacheWriteTokens != nil {
			acc.CacheWriteTokens = w.InputTokensDetails.CacheWriteTokens
		} else if details := w.InputTokensDetails.CacheWriteTokensDetails; details != nil {
			sum := 0
			present := false
			valid := true
			for _, bucket := range []*int{details.TTL30mTokens, details.TTL12hTokens} {
				if bucket == nil {
					continue
				}
				if *bucket < 0 {
					valid = false
					break
				}
				sum += *bucket
				present = true
			}
			if present && valid {
				acc.CacheWriteTokens = IntPtr(sum)
			}
		}
	}
	if w.OutputTokensDetails != nil && w.OutputTokensDetails.ReasoningTokens != nil {
		acc.ReasoningTokens = w.OutputTokensDetails.ReasoningTokens
	}
}

// responsesDiagnosticsWire is the private prompt_cache_diagnostics shape.
// Pointer counts preserve presence; type/reason are plain strings.
type responsesDiagnosticsWire struct {
	Type                     string `json:"type"`
	Reason                   string `json:"reason"`
	ComparisonReusableTokens *int   `json:"comparison_reusable_tokens"`
	CacheMissedTokens        *int   `json:"cache_missed_tokens"`
}

func (w *responsesDiagnosticsWire) toPublic() *ResponsesCacheDiagnostics {
	if w == nil || w.Type == "" {
		return nil
	}
	return &ResponsesCacheDiagnostics{
		Type:                     w.Type,
		Reason:                   w.Reason,
		ComparisonReusableTokens: w.ComparisonReusableTokens,
		CacheMissedTokens:        w.CacheMissedTokens,
	}
}

// ResponsesIncompleteError reports a terminal incomplete response while
// preserving the partial completion for accounting. Reason is the server's
// incomplete_details.reason (for example max_output_tokens, content_filter).
type ResponsesIncompleteError struct {
	Reason   string
	Response Response
}

func (e *ResponsesIncompleteError) Error() string {
	if e == nil || e.Reason == "" {
		return "Responses: response incomplete"
	}
	return "Responses: response incomplete (" + e.Reason + ")"
}

// ResponsesFailedError reports a terminal failed response while preserving
// the partial completion for accounting.
type ResponsesFailedError struct {
	Message  string
	Response Response
}

func (e *ResponsesFailedError) Error() string {
	if e == nil || e.Message == "" {
		return "Responses: response failed"
	}
	return "Responses: " + e.Message
}

type responsesEventParser struct {
	onText          StreamCallback
	result          Message
	accumulated     *Usage
	completedOutput []json.RawMessage
	doneItems       []json.RawMessage
	responseID      string
	createdID       string
	diagnostics     *ResponsesCacheDiagnostics
	completed       bool
	partials        responsesCalls
	argumentsErr    error
	refusalBytes    map[responsesContentIndex]int
}

func newResponsesEventParser(onText StreamCallback) *responsesEventParser {
	return &responsesEventParser{
		onText:       onText,
		result:       Message{Role: "assistant"},
		accumulated:  &Usage{},
		refusalBytes: map[responsesContentIndex]int{},
	}
}

func (p *responsesEventParser) effectiveOutput() []json.RawMessage {
	if len(p.completedOutput) > 0 {
		return p.completedOutput
	}
	return p.doneItems
}

func (p *responsesEventParser) finalize() Response {
	output := p.effectiveOutput()
	if len(output) > 0 {
		streamed := len(p.result.Content)
		responsesCompletedOutput(&p.result, output, &p.partials, p.refusalBytes)
		if p.onText != nil && len(p.result.Content) > streamed {
			p.onText(StreamEvent{Kind: StreamOutput, Text: p.result.Content[streamed:]})
		}
	}
	sort.SliceStable(p.partials, func(i, j int) bool { return p.partials[i].index < p.partials[j].index })
	for _, part := range p.partials {
		if part.name == "" {
			continue
		}
		arguments := json.RawMessage(part.arguments())
		if !json.Valid(arguments) {
			p.argumentsErr = fmt.Errorf("Responses: invalid arguments for tool %q", part.name)
			continue
		}
		p.result.ToolCalls = append(p.result.ToolCalls, ToolCall{ID: part.id, Name: part.name, Arguments: arguments})
		if len(output) > 0 && !part.replayed {
			// A sparse completed snapshot can omit a streamed call. Keep it
			// paired with its tool result when replaying the raw output.
			item := map[string]string{"type": "function_call", "call_id": part.id, "name": part.name, "arguments": string(arguments)}
			if part.itemID != "" {
				item["id"] = part.itemID
			}
			raw, _ := json.Marshal(item)
			output = append(output, raw)
		}
	}
	if len(output) > 0 {
		p.result.ReasoningDetails, _ = json.Marshal(output)
		p.result.ReplayProtocol = openCodeGoResponsesRoute
	}
	return Response{Message: p.result, Usage: NormalizeUsage(p.accumulated), ResponseID: p.responseID, CacheDiagnostics: p.diagnostics}
}

// feed processes one Responses JSON event payload (from SSE data: or a
// WebSocket text frame). It returns terminal=true once a terminal event or
// error ends the response.
func (p *responsesEventParser) feed(data []byte) (terminal bool, err error) {
	var event struct {
		Type         string          `json:"type"`
		Delta        string          `json:"delta"`
		Text         string          `json:"text"`
		Refusal      string          `json:"refusal"`
		Arguments    string          `json:"arguments"`
		ItemID       string          `json:"item_id"`
		CallID       string          `json:"call_id"`
		OutputIndex  *int            `json:"output_index"`
		ContentIndex int             `json:"content_index"`
		RawItem      json.RawMessage `json:"item"`
		Response     struct {
			ID     string            `json:"id"`
			Output []json.RawMessage `json:"output"`
			// Captured raw so malformed usage metadata cannot break
			// text generation; it is decoded leniently per snapshot.
			// responsesUsageWire stays private: wire JSON is never
			// decoded directly into the normalized Usage contract.
			Usage             json.RawMessage `json:"usage"`
			Diagnostics       json.RawMessage `json:"prompt_cache_diagnostics"`
			Status            string          `json:"status"`
			IncompleteDetails *struct {
				Reason string `json:"reason"`
			} `json:"incomplete_details"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		} `json:"response"`
		IncompleteDetails *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Message string `json:"message"`
		Error   *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &event); err != nil {
		return true, fmt.Errorf("decode Responses stream: %w", err)
	}
	if event.Error != nil {
		return true, fmt.Errorf("Responses: %s", event.Error.Message)
	}
	if event.Type == "error" {
		if event.Message == "" {
			return true, fmt.Errorf("Responses: stream error")
		}
		return true, fmt.Errorf("Responses: %s", event.Message)
	}
	if event.Type == "response.failed" || event.Type == "response.incomplete" || event.Type == "response.cancelled" {
		// Bare terminal events carry id/output/usage/diagnostics on the
		// event itself (unlike response.completed). Merge them before
		// finalizing so the partial preserves billed usage and any
		// output the server attached to the terminal event.
		if event.Response.ID != "" {
			p.responseID = event.Response.ID
		}
		if len(event.Response.Usage) != 0 {
			var wire responsesUsageWire
			if err := json.Unmarshal(event.Response.Usage, &wire); err == nil {
				wire.mergeInto(p.accumulated)
			}
		}
		if len(event.Response.Diagnostics) != 0 && string(event.Response.Diagnostics) != "null" {
			var wire responsesDiagnosticsWire
			if err := json.Unmarshal(event.Response.Diagnostics, &wire); err == nil {
				if diag := wire.toPublic(); diag != nil {
					p.diagnostics = diag
				}
			}
		}
		if len(event.Response.Output) > 0 {
			p.completedOutput = event.Response.Output
		}
	}
	if event.Type == "response.failed" {
		msg := ""
		if event.Response.Error != nil {
			msg = event.Response.Error.Message
		}
		partial := p.finalize()
		return true, &ResponsesFailedError{Message: msg, Response: partial}
	}
	if event.Type == "response.cancelled" {
		partial := p.finalize()
		return true, &ResponsesFailedError{Message: "response cancelled", Response: partial}
	}
	if event.Type == "response.incomplete" {
		reason := ""
		if event.Response.IncompleteDetails != nil {
			reason = event.Response.IncompleteDetails.Reason
		}
		if reason == "" && event.IncompleteDetails != nil {
			reason = event.IncompleteDetails.Reason
		}
		partial := p.finalize()
		return true, &ResponsesIncompleteError{Reason: reason, Response: partial}
	}
	// An absent output index does not identify slot zero.
	outputIndex := -1
	if event.OutputIndex != nil {
		outputIndex = *event.OutputIndex
	}
	switch event.Type {
	case "response.created":
		// Some streams identify the response only when it opens. The
		// completed event must arrive before it can become a baseline.
		p.createdID = event.Response.ID
	case "response.output_text.delta":
		p.result.Content += event.Delta
		if p.onText != nil {
			p.onText(StreamEvent{Kind: StreamOutput, Text: event.Delta})
		}
	case "response.output_text.done":
		if event.Text != "" && !strings.Contains(p.result.Content, event.Text) {
			// Done carries the full text; delta already streamed it, so
			// only fill when delta path produced nothing (defensive).
			if p.result.Content == "" {
				p.result.Content = event.Text
			}
		}
	case "response.refusal.delta", "response.refusal.done":
		index := responsesContentIndex{max(outputIndex, 0), event.ContentIndex}
		text := event.Delta
		if event.Type == "response.refusal.done" && len(event.Refusal) > p.refusalBytes[index] {
			text = event.Refusal[p.refusalBytes[index]:]
		}
		if text != "" {
			p.refusalBytes[index] += len(text)
			p.result.Content += text
			if p.onText != nil {
				p.onText(StreamEvent{Kind: StreamOutput, Text: text})
			}
		}
	case "response.reasoning_summary_text.delta":
		p.result.Thinking += event.Delta
		if p.onText != nil {
			p.onText(StreamEvent{Kind: StreamThinking, Text: event.Delta})
		}
	case "response.reasoning_summary_text.done":
		if event.Text != "" && p.result.Thinking == "" {
			p.result.Thinking = event.Text
		}
	case "response.output_item.added", "response.output_item.done":
		if len(event.RawItem) > 0 && string(event.RawItem) != "null" {
			var item struct {
				ID        string `json:"id"`
				Type      string `json:"type"`
				CallID    string `json:"call_id"`
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			}
			if json.Unmarshal(event.RawItem, &item) == nil {
				if event.Type == "response.output_item.done" {
					p.doneItems = append(p.doneItems, append(json.RawMessage(nil), event.RawItem...))
				}
				if item.Type == "function_call" {
					part := p.partials.resolve(outputIndex, item.ID, item.CallID)
					if item.Name != "" {
						part.name = item.Name
					}
					if event.Type == "response.output_item.done" {
						part.snapshot(item.Arguments)
					} else if part.streamed == "" && !emptyResponsesArgs(item.Arguments) {
						part.streamed = item.Arguments
					}
				}
			}
		}
	case "response.function_call_arguments.delta":
		part := p.partials.resolve(outputIndex, event.ItemID, event.CallID)
		part.streamed += event.Delta
	case "response.function_call_arguments.done":
		args := event.Arguments
		if args == "" {
			args = event.Text
		}
		p.partials.resolve(outputIndex, event.ItemID, event.CallID).snapshot(args)
	case "response.completed":
		p.completed = true
		p.completedOutput = event.Response.Output
		if event.Response.ID != "" {
			p.responseID = event.Response.ID
		} else if p.responseID == "" {
			p.responseID = p.createdID
		}
		if len(event.Response.Usage) != 0 {
			var wire responsesUsageWire
			if err := json.Unmarshal(event.Response.Usage, &wire); err == nil {
				wire.mergeInto(p.accumulated)
			}
		}
		if len(event.Response.Diagnostics) != 0 && string(event.Response.Diagnostics) != "null" {
			var wire responsesDiagnosticsWire
			if err := json.Unmarshal(event.Response.Diagnostics, &wire); err == nil {
				if diag := wire.toPublic(); diag != nil {
					p.diagnostics = diag
				}
			}
		}
		if event.Response.Status == "incomplete" {
			reason := ""
			if event.Response.IncompleteDetails != nil {
				reason = event.Response.IncompleteDetails.Reason
			}
			partial := p.finalize()
			return true, &ResponsesIncompleteError{Reason: reason, Response: partial}
		}
		if event.Response.Status == "failed" {
			msg := ""
			if event.Response.Error != nil {
				msg = event.Response.Error.Message
			}
			partial := p.finalize()
			return true, &ResponsesFailedError{Message: msg, Response: partial}
		}
		return true, nil
	}
	return false, nil
}

func (p *responsesEventParser) finish() (Response, error) {
	if !p.completed {
		return p.finalize(), fmt.Errorf("Responses stream ended before completion: %w", io.ErrUnexpectedEOF)
	}
	resp := p.finalize()
	return resp, p.argumentsErr
}

func parseResponsesStream(reader io.Reader, onText StreamCallback) (Response, error) {
	parser := newResponsesEventParser(onText)
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			break
		}
		if _, err := parser.feed([]byte(data)); err != nil {
			var failed *ResponsesFailedError
			var incomplete *ResponsesIncompleteError
			if errors.As(err, &failed) {
				return failed.Response, err
			}
			if errors.As(err, &incomplete) {
				return incomplete.Response, err
			}
			return parser.finalize(), err
		}
	}
	if err := scanner.Err(); err != nil {
		return parser.finalize(), err
	}
	return parser.finish()
}

func responsesCompletedOutput(result *Message, output []json.RawMessage, partials *responsesCalls, refusalBytes map[responsesContentIndex]int) {
	fillText := result.Content == ""
	for index, raw := range output {
		var item struct {
			ID        string `json:"id"`
			Type      string `json:"type"`
			CallID    string `json:"call_id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
			Content   []struct {
				Type    string `json:"type"`
				Text    string `json:"text"`
				Refusal string `json:"refusal"`
			} `json:"content"`
		}
		if json.Unmarshal(raw, &item) != nil {
			continue
		}
		if item.Type == "function_call" {
			part := partials.resolve(index, item.ID, item.CallID)
			if item.Name != "" {
				part.name = item.Name
			}
			part.snapshot(item.Arguments)
			part.replayed = true
			if args := part.arguments(); args != item.Arguments || item.CallID != part.id || item.Name != part.name {
				// Preserve provider-specific fields (including the item id) while
				// ensuring the replay describes the call actually executed.
				var fields map[string]json.RawMessage
				if json.Unmarshal(raw, &fields) == nil {
					fields["arguments"], _ = json.Marshal(args)
					fields["call_id"], _ = json.Marshal(part.id)
					fields["name"], _ = json.Marshal(part.name)
					output[index], _ = json.Marshal(fields)
				}
			}
			continue
		}
		if item.Type != "message" {
			continue
		}
		for contentIndex, block := range item.Content {
			switch block.Type {
			case "output_text":
				if fillText {
					result.Content += block.Text
				}
			case "refusal":
				streamed := refusalBytes[responsesContentIndex{index, contentIndex}]
				if len(block.Refusal) > streamed {
					result.Content += block.Refusal[streamed:]
				}
			}
		}
	}
}
