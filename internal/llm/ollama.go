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
	"strings"
	"sync"
	"time"
)

const ollamaBaseURL = "http://127.0.0.1:11434"

const ollamaThinkingCapability = "thinking"

type ollamaModelMetadata struct {
	thinking  ollamaCloudThinking
	showTried bool
}

type ollamaProvider struct {
	instanceName string
	baseURL      string
	client       HTTPDoer
	capabilityMu sync.RWMutex
	models       map[string]ollamaModelMetadata
}

func init() {
	registerProvider(ProviderDescriptor{
		Kind: "ollama", DisplayName: "Ollama", DefaultEndpoint: ollamaBaseURL, SetupOrder: 1,
	}, newOllama)
}

func newOllama(config Config) (Provider, error) {
	baseURL := strings.TrimRight(config.BaseURL, "/")
	if baseURL == "" {
		baseURL = ollamaBaseURL
	}
	return &ollamaProvider{instanceName: config.InstanceName, baseURL: baseURL, client: httpClient(config), models: make(map[string]ollamaModelMetadata)}, nil
}

func (p *ollamaProvider) Name() string {
	if p.instanceName != "" {
		return p.instanceName
	}
	return "ollama"
}
func (p *ollamaProvider) Kind() string { return "ollama" }

func (p *ollamaProvider) metadata(model string) ollamaModelMetadata {
	p.capabilityMu.RLock()
	meta := p.models[model]
	p.capabilityMu.RUnlock()
	return meta
}

func (p *ollamaProvider) ThinkingCapability(model string) ThinkingCapability {
	capability := p.metadata(model).thinking.capability
	if capability.RequestFormat == "" {
		capability.RequestFormat = ThinkingRequestNone
	}
	if capability.ReplayFormat == "" {
		capability.ReplayFormat = ThinkingReplayNone
	}
	capability.Levels = append([]string(nil), capability.Levels...)
	return capability
}

func (p *ollamaProvider) RefreshModelMetadata(ctx context.Context, model string) {
	if model == "" || ctx.Err() != nil {
		return
	}
	if p.metadata(model).showTried {
		return
	}
	showCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	shown, ok := p.showModelMetadata(showCtx, model)
	if ctx.Err() != nil {
		return
	}
	p.capabilityMu.Lock()
	defer p.capabilityMu.Unlock()
	meta := p.models[model]
	if ok {
		meta.thinking = shown
	}
	meta.showTried = true
	p.models[model] = meta
}

func (p *ollamaProvider) Models(ctx context.Context) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.baseURL+"/api/tags", nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, fmt.Errorf("provider returned %s: %s", resp.Status, strings.TrimSpace(string(data)))
	}
	var payload struct {
		Models []struct {
			Name         string          `json:"name"`
			Capabilities *[]string       `json:"capabilities"`
			Thinking     json.RawMessage `json:"thinking"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode ollama models: %w", err)
	}
	models := make([]string, 0, len(payload.Models))
	for _, model := range payload.Models {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if model.Name == "" {
			continue
		}
		models = append(models, model.Name)
		existing := p.metadata(model.Name)
		if existing.showTried {
			continue
		}
		if model.Capabilities == nil && len(model.Thinking) == 0 {
			// Older Ollama versions omit capabilities from /api/tags.
			// Enrich from /api/show when available.
			if shown, ok := p.showModelMetadata(ctx, model.Name); ok {
				p.capabilityMu.Lock()
				p.models[model.Name] = ollamaModelMetadata{thinking: shown, showTried: true}
				p.capabilityMu.Unlock()
			}
			continue
		}
		parsed := parseOllamaThinking(model.Thinking, model.Capabilities)
		p.capabilityMu.Lock()
		p.models[model.Name] = ollamaModelMetadata{
			thinking:  parsed,
			showTried: len(model.Thinking) > 0 || !parsed.capability.Supported,
		}
		p.capabilityMu.Unlock()
	}
	return models, nil
}

func (p *ollamaProvider) showModelMetadata(ctx context.Context, model string) (ollamaCloudThinking, bool) {
	if err := ctx.Err(); err != nil {
		return ollamaCloudThinking{}, false
	}
	payload, err := json.Marshal(map[string]string{"model": model})
	if err != nil {
		return ollamaCloudThinking{}, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/api/show", bytes.NewReader(payload))
	if err != nil {
		return ollamaCloudThinking{}, false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return ollamaCloudThinking{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ollamaCloudThinking{}, false
	}
	var result struct {
		Capabilities *[]string       `json:"capabilities"`
		Thinking     json.RawMessage `json:"thinking"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return ollamaCloudThinking{}, false
	}
	return parseOllamaThinking(result.Thinking, result.Capabilities), true
}

func parseOllamaThinking(raw json.RawMessage, capabilities *[]string) ollamaCloudThinking {
	var controls struct {
		Values  []any `json:"values"`
		Default any   `json:"default"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &controls) == nil && len(controls.Values) > 0 {
		thinking := ollamaCloudThinking{values: make(map[string]any)}
		for _, value := range controls.Values {
			label := ollamaCloudThinkingLabel(value)
			if _, exists := thinking.values[label]; label == "" || exists {
				continue
			}
			thinking.capability.Levels = append(thinking.capability.Levels, label)
			thinking.values[label] = value
			if value != false {
				thinking.capability.Supported = true
			}
		}
		if def := ollamaCloudThinkingLabel(controls.Default); def != "" {
			if _, ok := thinking.values[def]; ok {
				thinking.capability.Default = def
			}
		}
		thinking.capability.Adjustable = thinking.capability.Supported
		thinking.capability.RequestFormat = ThinkingRequestOllamaThink
		thinking.capability.ReplayFormat = ThinkingReplayNone
		if len(thinking.values) > 0 {
			return thinking
		}
	}
	if capabilities != nil {
		for _, capability := range *capabilities {
			if strings.EqualFold(capability, ollamaThinkingCapability) {
				return ollamaCloudThinking{
					capability: ThinkingCapability{
						Supported:     true,
						Adjustable:    true,
						Levels:        []string{"off", "on"},
						Default:       "on",
						RequestFormat: ThinkingRequestOllamaThink,
						ReplayFormat:  ThinkingReplayNone,
					},
					values: map[string]any{"off": false, "on": true},
				}
			}
		}
	}
	return ollamaCloudThinking{
		capability: ThinkingCapability{
			RequestFormat: ThinkingRequestNone,
			ReplayFormat:  ThinkingReplayNone,
		},
	}
}

type ollamaToolCall struct {
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type ollamaMessage struct {
	Role      string           `json:"role"`
	Content   string           `json:"content,omitempty"`
	Thinking  string           `json:"thinking,omitempty"`
	ToolCalls []ollamaToolCall `json:"tool_calls,omitempty"`
}

// ollamaUsageWire is the private Ollama /api/chat NDJSON usage shape.
// Pointer fields preserve presence: nil means unreported, a pointer to zero
// is an explicitly reported zero. Per the documented Ollama contract,
// prompt_eval_count maps to normalized InputTokens and eval_count maps to
// normalized OutputTokens. Local Ollama continues to report these totals
// only. The Cloud adapter additionally recognizes an explicit cache-read
// count; neither adapter infers cache usage from timings or token totals.
type ollamaUsageWire struct {
	PromptEvalCount *int `json:"prompt_eval_count"`
	EvalCount       *int `json:"eval_count"`
}

// mergeInto folds one usage snapshot into the accumulator by presence: only
// explicitly present fields replace earlier values. Missing or null fields
// leave earlier values intact, while an explicit zero replaces a previous
// value. Snapshots are cumulative latest-values, never summed.
func (w *ollamaUsageWire) mergeInto(acc *Usage) {
	if w == nil || acc == nil {
		return
	}
	if w.PromptEvalCount != nil {
		acc.InputTokens = w.PromptEvalCount
	}
	if w.EvalCount != nil {
		acc.OutputTokens = w.EvalCount
	}
}

func (p *ollamaProvider) Complete(ctx context.Context, input Request, onText StreamCallback) (Response, error) {
	var thinking map[string]any
	meta := p.metadata(input.Model)
	if level := strings.ToLower(strings.TrimSpace(input.Thinking)); level != "" && meta.thinking.capability.Adjustable {
		if value, ok := meta.thinking.values[level]; ok {
			thinking = map[string]any{"think": value}
		} else {
			thinking = thinkingFields(meta.thinking.capability, input.Thinking)
		}
	}
	return completeOllama(ctx, input, onText, p.baseURL, p.client, thinking, "")
}

func completeOllama(ctx context.Context, input Request, onText StreamCallback, baseURL string, client HTTPDoer, thinking map[string]any, cloudKey string) (Response, error) {
	// Cache policy (#81): the Ollama route never emits prompt_cache_key or
	// other cache fields, even when Request carries a key.
	messages := make([]map[string]any, 0, len(input.Messages))
	for _, message := range input.Messages {
		item := map[string]any{"role": message.Role, "content": message.Content}
		if message.Role == "tool" {
			if message.Name != "" {
				item["tool_name"] = message.Name
			}
		}
		if message.Thinking != "" {
			item["thinking"] = message.Thinking
		}
		if len(message.ToolCalls) > 0 {
			calls := make([]map[string]any, 0, len(message.ToolCalls))
			for _, call := range message.ToolCalls {
				var arguments any = map[string]any{}
				_ = json.Unmarshal(call.Arguments, &arguments)
				calls = append(calls, map[string]any{"function": map[string]any{"name": call.Name, "arguments": arguments}})
			}
			item["tool_calls"] = calls
		}
		if len(message.Images) > 0 {
			images := make([]string, 0, len(message.Images))
			for _, image := range message.Images {
				images = append(images, base64.StdEncoding.EncodeToString(image.Data))
			}
			item["images"] = images
		}
		messages = append(messages, item)
	}
	tools := make([]map[string]any, 0, len(input.Tools))
	for _, tool := range input.Tools {
		tools = append(tools, map[string]any{"type": "function", "function": tool})
	}
	body := map[string]any{"model": input.Model, "messages": messages, "stream": true}
	if input.Temperature != nil {
		body["options"] = map[string]any{"temperature": *input.Temperature}
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	for field, value := range thinking {
		body[field] = value
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return Response{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/chat", bytes.NewReader(payload))
	if err != nil {
		return Response{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if cloudKey != "" {
		req.Header.Set("Authorization", "Bearer "+cloudKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if cloudKey != "" {
			return Response{}, ollamaCloudHTTPError(resp)
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return Response{}, fmt.Errorf("provider returned %s: %s", resp.Status, strings.TrimSpace(string(data)))
	}
	result := Message{Role: "assistant"}
	// Usage snapshots are cumulative: the final NDJSON line carries the
	// latest totals for the fields it reports. Merge by presence and
	// validate once at the end so a later snapshot missing a field never
	// erases earlier values. Output-only reports are retained; later
	// values replace earlier ones and are never summed.
	accumulated := &Usage{}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		var event struct {
			Message ollamaMessage `json:"message"`
			Error   string        `json:"error"`
			Done    bool          `json:"done"`
		}
		if err := json.Unmarshal(line, &event); err != nil {
			return Response{}, fmt.Errorf("decode provider stream: %w", err)
		}
		// ollamaUsageWire stays private to the adapter: wire JSON is never
		// decoded directly into the normalized Usage contract. Usage is
		// decoded leniently per snapshot so malformed usage metadata
		// cannot break text generation; it is ignored while message,
		// thinking, tool, and error handling continue unchanged.
		var wire ollamaUsageWire
		if err := json.Unmarshal(line, &wire); err == nil {
			wire.mergeInto(accumulated)
		}
		if cloudKey != "" {
			var cache struct {
				Read *int `json:"prompt_eval_cached_count"`
			}
			if json.Unmarshal(line, &cache) == nil && cache.Read != nil {
				accumulated.CacheReadTokens = cache.Read
			}
		}
		if event.Error != "" {
			return Response{}, fmt.Errorf("ollama: %s", event.Error)
		}
		if event.Message.Thinking != "" {
			result.Thinking += event.Message.Thinking
			if onText != nil {
				onText(StreamEvent{Kind: StreamThinking, Text: event.Message.Thinking})
			}
		}
		if event.Message.Content != "" {
			result.Content += event.Message.Content
			if onText != nil {
				onText(StreamEvent{Kind: StreamOutput, Text: event.Message.Content})
			}
		}
		for _, call := range event.Message.ToolCalls {
			result.ToolCalls = append(result.ToolCalls, ToolCall{Name: call.Function.Name, Arguments: call.Function.Arguments})
		}
		if event.Done {
			return Response{Message: result, Usage: NormalizeUsage(accumulated)}, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return Response{}, err
	}
	return Response{}, fmt.Errorf("Ollama chat stream ended before completion: %w", io.ErrUnexpectedEOF)
}
