package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const geminiNativeBaseURL = "https://generativelanguage.googleapis.com/v1beta"

// isGeminiOfficialBaseURL reports whether baseURL selects Google's managed
// endpoint (either the OpenAI-compat shim or the native v1beta root).
// Empty means the built-in default, which is official. Custom proxies
// can advertise native models through discovery.
func isGeminiOfficialBaseURL(baseURL string) bool {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if trimmed == "" {
		return true
	}
	return trimmed == geminiBaseURL || trimmed == geminiNativeBaseURL
}

func geminiUseNative(p *openAIProvider) bool {
	return p.name == "gemini" && isGeminiOfficialBaseURL(p.baseURL)
}

func geminiNativeRoot(baseURL string) string {
	if isGeminiOfficialBaseURL(baseURL) {
		return geminiNativeBaseURL
	}
	return strings.TrimRight(baseURL, "/")
}

// geminiNativeThinkingConfig maps qcode thinking levels to the native
// GenerateContent thinkingConfig. Gemini 3/4 use thinkingLevel; Gemini 2.5
// uses a token budget. Returning nil omits generationConfig thinking.
// Docs: https://ai.google.dev/gemini-api/docs/thinking (thinking_level for
// 3-series, thinking_budget for 2.5). 2.5 non-none budgets are best-effort
// mappings; none disables thinking (budget 0).
func geminiNativeThinkingConfig(model, level string) map[string]any {
	level = strings.ToLower(strings.TrimSpace(level))
	if level == "" {
		return nil
	}
	normalized := normalizeGeminiModelID(model)
	if strings.HasPrefix(normalized, "gemini-2.5") {
		switch level {
		case "none":
			return map[string]any{"thinkingBudget": 0}
		case "minimal":
			return map[string]any{"thinkingBudget": 512}
		case "low":
			return map[string]any{"thinkingBudget": 1024}
		case "medium":
			return map[string]any{"thinkingBudget": 2048}
		case "high":
			return map[string]any{"thinkingBudget": 8192}
		default:
			return nil
		}
	}
	upper := strings.ToUpper(level)
	// Native enum is uppercase; the caller already validated the model's levels.
	return map[string]any{"thinkingLevel": upper}
}

func geminiNativeTools(tools []Tool) []any {
	if len(tools) == 0 {
		return nil
	}
	decls := make([]any, 0, len(tools))
	for _, tool := range tools {
		params := geminiToolParameters(tool.Parameters)
		if params == nil {
			params = map[string]any{"type": "object"}
		}
		decls = append(decls, map[string]any{
			"name":        tool.Name,
			"description": tool.Description,
			"parameters":  params,
		})
	}
	return []any{map[string]any{"functionDeclarations": decls}}
}

// Preserve signed part boundaries and order without storing a second copy of
// the prompt history or bypassing edits to tool arguments and visible text.
type geminiReplayPart struct {
	Bytes     int    `json:"bytes,omitempty"`
	Thought   bool   `json:"thought,omitempty"`
	Signature string `json:"signature,omitempty"`
	Call      bool   `json:"call,omitempty"`
	NativeID  bool   `json:"native_id,omitempty"`
}

func geminiModelParts(msg Message) ([]any, map[string]bool) {
	var layout []geminiReplayPart
	if msg.ReplayProtocol == geminiNativeRoute && json.Unmarshal(msg.ReasoningDetails, &layout) == nil {
		if parts, ids := geminiReplay(msg, layout); parts != nil {
			return parts, ids
		}
	}
	// Older checkpoints and messages from other providers have no native IDs.
	var parts []any
	if msg.Content != "" {
		parts = append(parts, map[string]any{"text": msg.Content})
	}
	for _, call := range msg.ToolCalls {
		if call.Name != "" {
			parts = append(parts, geminiCallPart(call, false))
		}
	}
	return parts, nil
}

func geminiCallPart(call ToolCall, nativeID bool) map[string]any {
	args := call.Arguments
	if !json.Valid(args) || string(args) == "null" {
		args = json.RawMessage("{}")
	}
	fc := map[string]any{"name": call.Name, "args": args}
	if nativeID {
		fc["id"] = call.ID
	}
	part := map[string]any{"functionCall": fc}
	if call.ThoughtSignature != "" {
		part["thoughtSignature"] = call.ThoughtSignature
	}
	return part
}

func geminiReplay(msg Message, layout []geminiReplayPart) ([]any, map[string]bool) {
	var parts []any
	ids := make(map[string]bool)
	text, thinking, calls := msg.Content, msg.Thinking, msg.ToolCalls
	for _, item := range layout {
		if item.Call {
			if len(calls) == 0 || calls[0].Name == "" {
				return nil, nil
			}
			if item.NativeID {
				ids[calls[0].ID] = true
			}
			parts = append(parts, geminiCallPart(calls[0], item.NativeID))
			calls = calls[1:]
			continue
		}
		src := &text
		if item.Thought {
			src = &thinking
		}
		if item.Bytes < 0 || item.Bytes > len(*src) {
			return nil, nil
		}
		part := map[string]any{"text": (*src)[:item.Bytes]}
		*src = (*src)[item.Bytes:]
		if item.Thought {
			part["thought"] = true
		}
		if item.Signature != "" {
			part["thoughtSignature"] = item.Signature
		}
		parts = append(parts, part)
	}
	if text != "" || len(calls) > 0 {
		return nil, nil
	}
	return parts, ids
}

// geminiNativeContents converts provider-neutral messages to native
// system_instruction + contents. Consecutive tool messages are merged into
// a single user Content with multiple functionResponse parts, matching the
// official loop (append model reply verbatim, then one user Content with
// all results). See docs/apiyi function-calling guide + official
// ai.google.dev/gemini-api/docs/function-calling.
func geminiNativeContents(messages []Message) (map[string]any, []any) {
	var systemInstruction map[string]any
	start := 0
	if len(messages) > 0 && messages[0].Role == "system" {
		if text := messages[0].Content; text != "" {
			systemInstruction = map[string]any{"parts": []any{map[string]any{"text": text}}}
		}
		start = 1
	}
	contents := []any{}
	var pendingToolParts []any
	var nativeIDs map[string]bool
	flushTools := func() {
		if len(pendingToolParts) > 0 {
			contents = append(contents, map[string]any{"role": "user", "parts": pendingToolParts})
			pendingToolParts = nil
		}
	}
	for _, msg := range messages[start:] {
		switch msg.Role {
		case "system":
			// Should not happen after prefix stabilization (trailing
			// context is role user), but keep it as user data, never as
			// a second instruction.
			flushTools()
			parts := []any{}
			if msg.Content != "" {
				parts = append(parts, map[string]any{"text": msg.Content})
			}
			for _, img := range msg.Images {
				parts = append(parts, map[string]any{"inlineData": map[string]any{
					"mimeType": img.MediaType,
					"data":     base64.StdEncoding.EncodeToString(img.Data),
				}})
			}
			if len(parts) > 0 {
				contents = append(contents, map[string]any{"role": "user", "parts": parts})
			}
		case "user":
			flushTools()
			parts := []any{}
			if msg.Content != "" {
				parts = append(parts, map[string]any{"text": msg.Content})
			}
			for _, img := range msg.Images {
				parts = append(parts, map[string]any{"inlineData": map[string]any{
					"mimeType": img.MediaType,
					"data":     base64.StdEncoding.EncodeToString(img.Data),
				}})
			}
			if len(parts) == 0 {
				continue
			}
			contents = append(contents, map[string]any{"role": "user", "parts": parts})
		case "assistant":
			flushTools()
			parts, ids := geminiModelParts(msg)
			nativeIDs = ids
			if len(parts) == 0 {
				continue
			}
			contents = append(contents, map[string]any{"role": "model", "parts": parts})
		case "tool":
			name := msg.Name
			if name == "" {
				name = msg.ToolCallID
			}
			if name == "" {
				name = "tool"
			}
			result := map[string]any{"name": name, "response": map[string]any{"output": msg.Content}}
			if nativeIDs[msg.ToolCallID] {
				result["id"] = msg.ToolCallID
			}
			pendingToolParts = append(pendingToolParts, map[string]any{"functionResponse": result})
		default:
			flushTools()
			if msg.Content == "" && len(msg.Images) == 0 {
				continue
			}
			parts := []any{}
			if msg.Content != "" {
				parts = append(parts, map[string]any{"text": msg.Content})
			}
			for _, img := range msg.Images {
				parts = append(parts, map[string]any{"inlineData": map[string]any{
					"mimeType": img.MediaType,
					"data":     base64.StdEncoding.EncodeToString(img.Data),
				}})
			}
			contents = append(contents, map[string]any{"role": "user", "parts": parts})
		}
	}
	flushTools()
	if contents == nil {
		contents = []any{}
	}
	return systemInstruction, contents
}

// geminiNativeUsageWire mirrors GenerateContent usageMetadata (camelCase).
// All fields are pointers: nil means unreported, pointer-to-zero is an
// explicit reported zero.
type geminiNativeUsageWire struct {
	PromptTokenCount        *int `json:"promptTokenCount"`
	CandidatesTokenCount    *int `json:"candidatesTokenCount"`
	ThoughtsTokenCount      *int `json:"thoughtsTokenCount"`
	CachedContentTokenCount *int `json:"cachedContentTokenCount"`
	ToolUsePromptTokenCount *int `json:"toolUsePromptTokenCount"`
	TotalTokenCount         *int `json:"totalTokenCount"`
}

func (w *geminiNativeUsageWire) mergeInto(acc *Usage) {
	if w == nil || acc == nil {
		return
	}
	if w.PromptTokenCount != nil {
		acc.InputTokens = w.PromptTokenCount
	}
	// Output already includes reasoning per llm.Usage contract: candidates
	// plus thoughts when both are reported. thoughtsTokenCount is also
	// surfaced separately as ReasoningTokens (subset, never added).
	if w.CandidatesTokenCount != nil || w.ThoughtsTokenCount != nil {
		sum := 0
		has := false
		if w.CandidatesTokenCount != nil && *w.CandidatesTokenCount >= 0 {
			sum += *w.CandidatesTokenCount
			has = true
		}
		if w.ThoughtsTokenCount != nil && *w.ThoughtsTokenCount >= 0 {
			sum += *w.ThoughtsTokenCount
			has = true
		}
		if has {
			v := sum
			acc.OutputTokens = &v
		}
	}
	if w.ThoughtsTokenCount != nil {
		acc.ReasoningTokens = w.ThoughtsTokenCount
	}
	if w.CachedContentTokenCount != nil {
		acc.CacheReadTokens = w.CachedContentTokenCount
	}
	// No write field on this route: never infer writes from misses.
}

func (p *openAIProvider) completeGeminiNative(ctx context.Context, input Request, onText StreamCallback) (Response, error) {
	systemInstruction, contents := geminiNativeContents(input.Messages)
	body := map[string]any{
		"contents": contents,
	}
	if systemInstruction != nil {
		body["systemInstruction"] = systemInstruction
	}
	if tools := geminiNativeTools(input.Tools); tools != nil {
		body["tools"] = tools
	}
	if cfg := geminiNativeThinkingConfig(input.Model, input.Thinking); cfg != nil {
		body["generationConfig"] = map[string]any{"thinkingConfig": cfg}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return Response{}, err
	}
	model := normalizeGeminiModelID(input.Model)
	if model == "" {
		model = strings.TrimSpace(input.Model)
	}
	root := geminiNativeRoot(p.baseURL)
	endpoint := root + "/models/" + url.PathEscape(model) + ":streamGenerateContent?alt=sse"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return Response{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if p.userAgent != "" {
		req.Header.Set("User-Agent", p.userAgent)
	}
	if p.apiKey != "" {
		req.Header.Set("x-goog-api-key", p.apiKey)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return Response{}, fmt.Errorf("provider returned %s: %s", resp.Status, strings.TrimSpace(string(data)))
	}
	return parseGeminiNativeStream(resp.Body, onText)
}

type geminiNativePart struct {
	Text             string `json:"text"`
	Thought          bool   `json:"thought"`
	ThoughtSignature string `json:"thoughtSignature"`
	FunctionCall     *struct {
		ID   string          `json:"id"`
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	} `json:"functionCall"`
	FunctionResponse *struct {
		Name string `json:"name"`
	} `json:"functionResponse"`
	InlineData *struct {
		MimeType string `json:"mimeType"`
		Data     string `json:"data"`
	} `json:"inlineData"`
}

func parseGeminiNativeStream(reader io.Reader, onText StreamCallback) (Response, error) {
	result := Message{Role: "assistant"}
	var usage geminiNativeUsageWire
	var layout []geminiReplayPart
	hasSignature := false
	ids := make(map[string]int)
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var event struct {
			Candidates []struct {
				Content *struct {
					Role  string             `json:"role"`
					Parts []geminiNativePart `json:"parts"`
				} `json:"content"`
				FinishReason string `json:"finishReason"`
			} `json:"candidates"`
			UsageMetadata geminiNativeUsageWire `json:"usageMetadata"`
		}
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			// Malformed chunks must not break text generation; usage
			// handling below is lenient per-chunk.
			continue
		}
		// Cumulative counters can arrive in separate SSE events.
		w := event.UsageMetadata
		if w.PromptTokenCount != nil {
			usage.PromptTokenCount = w.PromptTokenCount
		}
		if w.CachedContentTokenCount != nil {
			usage.CachedContentTokenCount = w.CachedContentTokenCount
		}
		if w.CandidatesTokenCount != nil {
			usage.CandidatesTokenCount = w.CandidatesTokenCount
		}
		if w.ThoughtsTokenCount != nil {
			usage.ThoughtsTokenCount = w.ThoughtsTokenCount
		}
		for _, cand := range event.Candidates {
			if cand.Content == nil {
				continue
			}
			for _, part := range cand.Content.Parts {
				if fc := part.FunctionCall; fc != nil && fc.Name != "" {
					// Equal arguments are legitimate parallel calls. Only a
					// repeated provider ID identifies the same invocation.
					if fc.ID != "" {
						if i, ok := ids[fc.ID]; ok {
							call := &result.ToolCalls[i]
							if call.ThoughtSignature == "" {
								call.ThoughtSignature = part.ThoughtSignature
							}
							continue
						}
						ids[fc.ID] = len(result.ToolCalls)
					}
					args := fc.Args
					if len(args) == 0 || string(args) == "null" {
						args = json.RawMessage("{}")
					}
					result.ToolCalls = append(result.ToolCalls, ToolCall{ID: fc.ID, Name: fc.Name, Arguments: args, ThoughtSignature: part.ThoughtSignature})
					layout = append(layout, geminiReplayPart{Call: true, NativeID: fc.ID != ""})
					continue
				}
				if part.FunctionResponse != nil || part.InlineData != nil {
					continue
				}
				// A trailing empty text part may carry the only signature.
				if part.Text != "" || part.ThoughtSignature != "" {
					// Coalesce only adjacent unsigned text to keep long streams compact.
					n := len(layout)
					if part.ThoughtSignature == "" && n > 0 && !layout[n-1].Call && layout[n-1].Signature == "" && layout[n-1].Thought == part.Thought {
						layout[n-1].Bytes += len(part.Text)
					} else {
						hasSignature = hasSignature || part.ThoughtSignature != ""
						layout = append(layout, geminiReplayPart{Bytes: len(part.Text), Thought: part.Thought, Signature: part.ThoughtSignature})
					}
				}
				if part.Text == "" {
					continue
				}
				if part.Thought {
					result.Thinking += part.Text
					if onText != nil {
						onText(StreamEvent{Kind: StreamThinking, Text: part.Text})
					}
					continue
				}
				result.Content += part.Text
				if onText != nil {
					onText(StreamEvent{Kind: StreamOutput, Text: part.Text})
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return Response{}, err
	}
	// Allocate local handles only after seeing every provider ID.
	for i := range result.ToolCalls {
		if result.ToolCalls[i].ID == "" {
			id := fmt.Sprintf("call-%d", i+1)
			for {
				if _, exists := ids[id]; !exists {
					break
				}
				id += "-local"
			}
			result.ToolCalls[i].ID = id
		}
	}
	if hasSignature || len(result.ToolCalls) > 0 {
		result.ReplayProtocol = geminiNativeRoute
		result.ReasoningDetails, _ = json.Marshal(layout)
	}
	accumulated := &Usage{}
	usage.mergeInto(accumulated)
	return Response{Message: result, Usage: NormalizeUsage(accumulated)}, nil
}

func (p *openAIProvider) geminiNativeModels(ctx context.Context) ([]string, error) {
	var all catalogPage
	seen := map[string]bool{}
	for token := ""; ; {
		if seen[token] {
			return nil, fmt.Errorf("repeated Gemini model page token")
		}
		seen[token] = true
		page, err := p.geminiModelPage(ctx, token)
		if err != nil {
			return nil, err
		}
		all.Models = append(all.Models, page.Models...)
		all.Data = append(all.Data, page.Data...)
		if page.Next == "" {
			break
		}
		token = page.Next
	}
	if all.Models == nil {
		all.Models = []catalogEntry{}
	}
	return p.installCatalog(all)
}

func (p *openAIProvider) geminiModelPage(ctx context.Context, token string) (catalogPage, error) {
	var page catalogPage
	endpoint := geminiNativeRoot(p.baseURL) + "/models?pageSize=100"
	if token != "" {
		endpoint += "&pageToken=" + url.QueryEscape(token)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return page, err
	}
	if p.userAgent != "" {
		req.Header.Set("User-Agent", p.userAgent)
	}
	if p.apiKey != "" {
		req.Header.Set("x-goog-api-key", p.apiKey)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return page, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return page, fmt.Errorf("provider returned %s: %s", resp.Status, strings.TrimSpace(string(data)))
	}
	err = json.NewDecoder(resp.Body).Decode(&page)
	return page, err
}
