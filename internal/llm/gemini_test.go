package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestGeminiProviderDefaultsModelsAndThinking(t *testing.T) {
	var seenURL, auth, googKey string
	p, err := newGemini(Config{APIKey: "key", HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		seenURL, auth, googKey = r.URL.String(), r.Header.Get("Authorization"), r.Header.Get("x-goog-api-key")
		return response(http.StatusOK, `{"models":[{"name":"models/gemini-3-flash-preview"},{"name":"models/gemini-embedding-001"},{"name":"models/gemini-embedding-2"},{"name":"models/embedding-001"},{"name":"models/text-embedding-004"},{"name":"models/gemini-embedding-2"},{"name":"models/gemini-experimental-unknown"}]}`), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	if p.Name() != "gemini" {
		t.Fatalf("name = %q", p.Name())
	}
	models, err := p.(ModelLister).Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(models, []string{"gemini-3-flash-preview", "gemini-experimental-unknown"}) {
		t.Fatalf("Gemini chat picker models = %v", models)
	}
	if seenURL != geminiNativeBaseURL+"/models?pageSize=100" || googKey == "" || auth != "" {
		t.Fatalf("request = %s auth=%q goog=%q", seenURL, auth, googKey)
	}
	thinking := p.(ThinkingProvider)
	// Models with "models/" prefix resolve thinking and context properly.
	if got := thinking.ThinkingCapability("models/gemini-4-hydrogen").Default; got != "high" {
		t.Fatalf("Gemini 4 prefixed default = %q, want high", got)
	}
	if got, err := p.(ContextWindowProvider).ContextWindow(context.Background(), "models/gemini-3-flash-preview"); err != nil || got != 1048576 {
		t.Fatalf("prefixed context window = %d, err = %v", got, err)
	}
	// Gemini default thinking levels are documented and visible.
	if got := thinking.ThinkingCapability("gemini-3-flash-preview").Default; got != "high" {
		t.Fatalf("Gemini 3 Flash default = %q, want high", got)
	}
	if got := thinking.ThinkingCapability("gemini-2.5-flash").Default; got != "medium" {
		t.Fatalf("Gemini 2.5 Flash default = %q, want medium", got)
	}
	if got := thinking.ThinkingCapability("gemini-2.5-flash-lite").Default; got != "none" {
		t.Fatalf("Gemini 2.5 Flash Lite default = %q, want none", got)
	}
	if !reflect.DeepEqual(thinking.ThinkingCapability("gemini-4-hydrogen").Levels, []string{"low", "medium", "high", "xhigh"}) {
		t.Fatalf("Gemini 4 capability = %+v", thinking.ThinkingCapability("gemini-4-hydrogen"))
	}
	if got := thinking.ThinkingCapability("gemini-4-hydrogen").Default; got != "high" {
		t.Fatalf("Gemini 4 default = %q, want high", got)
	}
	if containsChoice(thinking.ThinkingCapability("gemini-4-hydrogen").Levels, "minimal") {
		t.Fatal("Gemini 4 must not expose minimal thinking (API rejects it with 400)")
	}
	if !reflect.DeepEqual(thinking.ThinkingCapability("gemini-4-carbon").Levels, []string{"low", "medium", "high"}) {
		t.Fatalf("Gemini 4 Carbon capability = %+v", thinking.ThinkingCapability("gemini-4-carbon"))
	}
	if !reflect.DeepEqual(thinking.ThinkingCapability("gemini-4-argon").Levels, []string{"low", "medium", "high"}) {
		t.Fatalf("Gemini 4 Argon capability = %+v", thinking.ThinkingCapability("gemini-4-argon"))
	}
	if containsChoice(thinking.ThinkingCapability("gemini-3-pro-preview").Levels, "none") {
		t.Fatal("Gemini 3 must not expose disabled thinking")
	}
	if len(thinking.ThinkingCapability("unrecognized-model").Levels) != 0 {
		t.Fatal("unknown model got fabricated thinking choices")
	}
	if got, err := p.(ContextWindowProvider).ContextWindow(context.Background(), "gemini-3-flash-preview"); err != nil || got != 1048576 {
		t.Fatalf("context window = %d, err = %v", got, err)
	}
}

func TestGeminiMetadataConstrainsThinkingChoices(t *testing.T) {
	meta := EmptyProviderModelMeta("gemini")
	meta.Models["gemini-4-hydrogen"] = ProviderModelOptions{Effort: []string{"low", "high"}}
	meta.Models["gemini-2.5-pro"] = ProviderModelOptions{Effort: []string{"high"}}
	meta.Models["gemini-3-pro-preview"] = ProviderModelOptions{Effort: []string{"xhigh", "high"}}
	meta.Models["unrecognized-model"] = ProviderModelOptions{Effort: []string{"xhigh", "max"}}
	var body map[string]any
	p, err := newGemini(Config{ModelMeta: meta, HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return response(http.StatusOK, "data: [DONE]\n\n"), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	capability := p.(ThinkingProvider).ThinkingCapability("gemini-4-hydrogen")
	if !reflect.DeepEqual(capability.Levels, []string{"low", "high"}) {
		t.Fatalf("metadata-constrained levels = %v", capability.Levels)
	}
	if _, err := p.Complete(context.Background(), Request{Model: "gemini-4-hydrogen", Thinking: "xhigh"}, nil); err == nil {
		t.Fatal("metadata-excluded effort was accepted")
	}
	gemini3 := p.(ThinkingProvider).ThinkingCapability("gemini-3-pro-preview")
	if !reflect.DeepEqual(gemini3.Levels, []string{"high"}) {
		t.Fatalf("model metadata expanded documented levels: %+v", gemini3)
	}
	if _, err := p.Complete(context.Background(), Request{Model: "gemini-3-pro-preview", Thinking: "xhigh"}, nil); err == nil {
		t.Fatal("undocumented Gemini 3 effort was accepted")
	}
	if got := p.(ThinkingProvider).ThinkingCapability("unrecognized-model"); !got.Supported || !reflect.DeepEqual(got.Levels, []string{"xhigh", "max"}) {
		t.Fatalf("missing advertised choices for a new model: %+v", got)
	}
	one := p.(ThinkingProvider).ThinkingCapability("gemini-2.5-pro")
	if !one.AlwaysOn || one.Adjustable || !reflect.DeepEqual(one.Levels, []string{"high"}) {
		t.Fatalf("single-choice capability = %+v", one)
	}
	if _, err := p.Complete(context.Background(), Request{Model: "gemini-2.5-pro", Thinking: "high"}, nil); err != nil {
		t.Fatal(err)
	}
	genCfg, _ := body["generationConfig"].(map[string]any)
	thinkCfg, _ := genCfg["thinkingConfig"].(map[string]any)
	if thinkCfg["thinkingBudget"] != float64(8192) {
		t.Fatalf("single-choice native thinkingBudget = %#v; body=%v", thinkCfg["thinkingBudget"], body)
	}
}

func TestGeminiThinkingFallsBackToDocumentedCatalogWhenMetadataUnavailable(t *testing.T) {
	meta, err := LoadProviderModelMeta(context.Background(), filepath.Join(t.TempDir(), "gemini-meta.json"), "gemini", doerFunc(func(*http.Request) (*http.Response, error) {
		return nil, io.ErrUnexpectedEOF
	}))
	if err == nil {
		t.Fatal("expected metadata fetch error")
	}
	p, err := newGemini(Config{ModelMeta: meta})
	if err != nil {
		t.Fatal(err)
	}
	capability := p.(ThinkingProvider).ThinkingCapability("gemini-3-pro-preview")
	if !reflect.DeepEqual(capability.Levels, []string{"minimal", "low", "medium", "high"}) {
		t.Fatalf("metadata-failure fallback = %+v", capability)
	}
	if unknown := p.(ThinkingProvider).ThinkingCapability("gemini-future-preview"); unknown.Supported || len(unknown.Levels) != 0 {
		t.Fatalf("fallback fabricated unknown model choices: %+v", unknown)
	}
}

func TestGeminiThinkingValidationAndEffortRequest(t *testing.T) {
	calls := 0
	var body map[string]any
	var seenURL string
	p, err := newGemini(Config{HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		seenURL = r.URL.String()
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(seenURL, ":streamGenerateContent") {
			t.Errorf("Gemini native request must target streamGenerateContent, got %s", seenURL)
		}
		if _, ok := body["stream_options"]; ok {
			t.Errorf("native request must not send stream_options, got %v", body["stream_options"])
		}
		return response(http.StatusOK, "data: [DONE]\n\n"), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Complete(context.Background(), Request{Model: "gemini-3-pro-preview", Thinking: "none"}, nil); err == nil {
		t.Fatal("unsupported none level accepted")
	}
	if calls != 0 {
		t.Fatalf("invalid request sent; calls=%d", calls)
	}
	if _, err := p.Complete(context.Background(), Request{Model: "gemini-3-pro-preview"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["generationConfig"]; ok {
		t.Fatalf("default request unexpectedly set generationConfig: %v", body)
	}
	if _, err := p.Complete(context.Background(), Request{Model: "gemini-3-pro-preview", Thinking: "high"}, nil); err != nil {
		t.Fatal(err)
	}
	genCfg, _ := body["generationConfig"].(map[string]any)
	thinkCfg, _ := genCfg["thinkingConfig"].(map[string]any)
	if thinkCfg["thinkingLevel"] != "HIGH" {
		t.Fatalf("thinkingLevel = %#v, want HIGH; body=%v", thinkCfg["thinkingLevel"], body)
	}
}

func TestGemini4HydrogenRejectsMinimal(t *testing.T) {
	calls := 0
	p, err := newGemini(Config{HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return response(http.StatusOK, "data: [DONE]\n\n"), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	// MINIMAL is not supported on any Gemini 4 model; the API rejects it with
	// 400 INVALID_ARGUMENT. Fail fast before the request instead.
	if _, err := p.Complete(context.Background(), Request{Model: "gemini-4-hydrogen", Thinking: "minimal"}, nil); err == nil {
		t.Fatal("minimal effort was accepted for gemini-4-hydrogen")
	}
	if calls != 0 {
		t.Fatalf("invalid request sent; calls=%d", calls)
	}
	for _, level := range []string{"low", "medium", "high", "xhigh"} {
		if _, err := p.Complete(context.Background(), Request{Model: "gemini-4-hydrogen", Thinking: level}, nil); err != nil {
			t.Fatalf("level %q rejected: %v", level, err)
		}
	}
	if calls != 4 {
		t.Fatalf("calls = %d, want 4", calls)
	}
}

func TestGeminiThoughtSignatureStreamAndReplay(t *testing.T) {
	var requests int
	var replay map[string]any
	stream := `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"checking"}]},"finishReason":""}]}` + "\n" +
		`data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{"q":"one"}},"thoughtSignature":"sig-one"}]}},{"content":{"role":"model","parts":[{"functionCall":{"name":"inspect","args":{"q":"two"}},"thoughtSignature":"sig-two"}]}}]}` + "\n" +
		`data: {"candidates":[{"content":{"role":"model","parts":[{"thoughtSignature":"only-sig"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":20,"thoughtsTokenCount":5,"cachedContentTokenCount":10,"totalTokenCount":125}}` + "\n"
	p, err := newGemini(Config{HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		if requests == 1 {
			if got := r.URL.String(); !strings.Contains(got, ":streamGenerateContent") {
				t.Errorf("native URL = %s, want streamGenerateContent", got)
			}
			if got := r.Header.Get("x-goog-api-key"); got != "" {
				// No key in this fixture; header must simply not be Bearer.
				_ = got
			}
			if auth := r.Header.Get("Authorization"); auth != "" {
				t.Errorf("native request must not use Authorization Bearer, got %q", auth)
			}
			return response(http.StatusOK, stream), nil
		}
		if err := json.NewDecoder(r.Body).Decode(&replay); err != nil {
			t.Fatal(err)
		}
		return response(http.StatusOK, "data: [DONE]\n\n"), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Complete(context.Background(), Request{Model: "gemini-3-pro-preview", Messages: []Message{{Role: "user", Content: "find"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Message.Content != "checking" || len(got.Message.ToolCalls) != 2 {
		t.Fatalf("response = %+v", got.Message)
	}
	wantCalls := []ToolCall{
		{ID: "call-1", Name: "lookup", Arguments: json.RawMessage(`{"q":"one"}`), ThoughtSignature: "sig-one"},
		{ID: "call-2", Name: "inspect", Arguments: json.RawMessage(`{"q":"two"}`), ThoughtSignature: "sig-two"},
	}
	if !reflect.DeepEqual(got.Message.ToolCalls, wantCalls) {
		t.Fatalf("parsed tool calls = %#v, want %#v", got.Message.ToolCalls, wantCalls)
	}
	if v, ok := got.Usage.KnownInput(); !ok || v != 100 {
		t.Fatalf("native input = %v, want 100", got.Usage)
	}
	if v, ok := got.Usage.KnownOutput(); !ok || v != 25 {
		t.Fatalf("native output = candidates+thoughts = 25, got %v", got.Usage)
	}
	if v, ok := got.Usage.KnownCacheRead(); !ok || v != 10 {
		t.Fatalf("native cache_read = %v, want 10", got.Usage)
	}
	if v, ok := got.Usage.KnownReasoning(); !ok || v != 5 {
		t.Fatalf("native reasoning = %v, want 5", got.Usage)
	}
	toolResults := []Message{
		{Role: "tool", ToolCallID: "call-1", Name: "lookup", Content: "result-one"},
		{Role: "tool", ToolCallID: "call-2", Name: "inspect", Content: "result-two"},
	}
	conversation := []Message{{Role: "assistant", ToolCalls: got.Message.ToolCalls}, toolResults[0], toolResults[1]}
	if _, err := p.Complete(context.Background(), Request{Model: "gemini-3-pro-preview", Messages: conversation}, nil); err != nil {
		t.Fatal(err)
	}
	contents, ok := replay["contents"].([]any)
	if !ok || len(contents) != 2 {
		t.Fatalf("replayed contents = %#v, want model + user", replay["contents"])
	}
	modelContent := contents[0].(map[string]any)
	if modelContent["role"] != "model" {
		t.Fatalf("first content role = %v, want model", modelContent["role"])
	}
	parts := modelContent["parts"].([]any)
	if len(parts) != 2 {
		t.Fatalf("replayed parts = %#v, want 2 functionCalls", parts)
	}
	for index, want := range []string{"sig-one", "sig-two"} {
		part := parts[index].(map[string]any)
		if part["thoughtSignature"] != want {
			t.Errorf("call %d signature = %v, want %q", index, part["thoughtSignature"], want)
		}
		fc := part["functionCall"].(map[string]any)
		if fc["name"] != wantCalls[index].Name {
			t.Errorf("call %d name = %v", index, fc["name"])
		}
	}
	userContent := contents[1].(map[string]any)
	if userContent["role"] != "user" {
		t.Fatalf("second content role = %v, want user", userContent["role"])
	}
	resultParts := userContent["parts"].([]any)
	if len(resultParts) != 2 {
		t.Fatalf("tool result parts = %#v, want 2 functionResponses", resultParts)
	}
	for i, want := range toolResults {
		fr := resultParts[i].(map[string]any)["functionResponse"].(map[string]any)
		if fr["name"] != want.Name {
			t.Errorf("tool result %d name = %v, want %v", i, fr["name"], want.Name)
		}
		resp := fr["response"].(map[string]any)
		if resp["output"] != want.Content {
			t.Errorf("tool result %d output = %#v, want %+v", i, resp["output"], want.Content)
		}
	}
	if requests != 2 {
		t.Fatalf("requests = %d", requests)
	}
}

func TestGeminiBaseURLOverride(t *testing.T) {
	var got string
	p, err := newGemini(Config{BaseURL: "https://proxy.example/v1/", HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		got = r.URL.String()
		return response(http.StatusOK, "data: [DONE]\n\n"), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Complete(context.Background(), Request{Model: "unknown"}, nil); err != nil {
		t.Fatal(err)
	}
	if got != "https://proxy.example/v1/chat/completions" {
		t.Fatalf("URL = %q", got)
	}
}

func TestGeminiStripsAdditionalPropertiesFromToolSchemas(t *testing.T) {
	var body map[string]any
	p, err := newGemini(Config{HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return response(http.StatusOK, "data: [DONE]\n\n"), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	original := map[string]any{
		"type":                 "object",
		"properties":           map[string]any{"requests": map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "object", "properties": map[string]any{"agent_id": map[string]any{"type": "string"}}, "required": []string{"agent_id"}, "additionalProperties": false}}},
		"required":             []string{"requests"},
		"additionalProperties": false,
	}
	_, err = p.Complete(context.Background(), Request{
		Model:    "gemini-4-hydrogen",
		Messages: []Message{{Role: "user", Content: "hi"}},
		Tools:    []Tool{{Name: "consult_agents", Description: "consult", Parameters: original}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tools, ok := body["tools"].([]any)
	if !ok || len(tools) != 1 {
		t.Fatalf("tools = %#v", body["tools"])
	}
	encoded, err := json.Marshal(tools[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "additionalProperties") {
		t.Fatalf("Gemini request retains additionalProperties: %s", encoded)
	}
	// Other JSON Schema keywords must survive sanitization.
	for _, keyword := range []string{`"minItems":1`, `"required":["requests"]`, `"agent_id"`} {
		if !strings.Contains(string(encoded), keyword) {
			t.Fatalf("Gemini request lost %s: %s", keyword, encoded)
		}
	}
	if _, ok := original["additionalProperties"]; !ok {
		t.Fatal("sanitization mutated the shared tool schema")
	}
}

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

var _ = json.RawMessage(nil)

func TestGeminiNativeUsageMapsCachedContentAndThoughts(t *testing.T) {
	var body map[string]any
	var seenURL string
	stream := "data: " + `{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]}}],"usageMetadata":{"promptTokenCount":1200,"candidatesTokenCount":320,"thoughtsTokenCount":20,"cachedContentTokenCount":800,"totalTokenCount":2040}}` + "\n\n"
	p, err := newGemini(Config{HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		seenURL = r.URL.String()
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return response(http.StatusOK, stream), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Complete(context.Background(), Request{Model: "gemini-3-flash-preview", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(seenURL, ":streamGenerateContent") {
		t.Fatalf("native URL = %s, want streamGenerateContent", seenURL)
	}
	if _, ok := body["stream_options"]; ok {
		t.Fatalf("native request must not send stream_options, got %v", body["stream_options"])
	}
	if got.Usage == nil {
		t.Fatal("usage is nil, want prompt/completion/cache/reasoning")
	}
	if v, ok := got.Usage.KnownInput(); !ok || v != 1200 {
		t.Fatalf("input = %v, want 1200", got.Usage.InputTokens)
	}
	// Output includes reasoning per contract: candidates 320 + thoughts 20.
	if v, ok := got.Usage.KnownOutput(); !ok || v != 340 {
		t.Fatalf("output = %v, want 340 (320+20)", got.Usage.OutputTokens)
	}
	if v, ok := got.Usage.KnownCacheRead(); !ok || v != 800 {
		t.Fatalf("cache_read = %v, want 800", got.Usage.CacheReadTokens)
	}
	if v, ok := got.Usage.KnownReasoning(); !ok || v != 20 {
		t.Fatalf("reasoning = %v, want 20", got.Usage.ReasoningTokens)
	}
	// Session aggregation must surface the paired ratio for /usage.
	s := SessionUsage{}
	s.Add(NormalizeUsage(got.Usage))
	if s.InputReported != 1 || s.CacheReadReported != 1 {
		t.Fatalf("coverage = %+v, want input/cache each reported once", s)
	}
	if s.CacheRatioRequests != 1 || s.CacheRatioInputTokens != 1200 || s.CacheRatioReadTokens != 800 {
		t.Fatalf("ratio sums = %+v, want 800/1200 over 1 request", s)
	}
}

func TestGeminiCompatProxyKeepsOpenAIWire(t *testing.T) {
	var body map[string]any
	var seenURL string
	stream := "data: " + `{"choices":[{"delta":{"content":"hi"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}` + "\n\n" + "data: [DONE]\n\n"
	p, err := newGemini(Config{BaseURL: "https://proxy.example/v1", HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return response(http.StatusOK, `{"data":[]}`), nil
		}
		seenURL = r.URL.String()
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return response(http.StatusOK, stream), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Complete(context.Background(), Request{Model: "gemini-3-flash-preview", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if seenURL != "https://proxy.example/v1/chat/completions" {
		t.Fatalf("proxy URL = %s, want chat/completions", seenURL)
	}
	if _, ok := body["stream_options"]; !ok {
		t.Fatalf("compat proxy must still send stream_options, got %v", body)
	}
	if got.Message.Content != "hi" {
		t.Fatalf("content = %q", got.Message.Content)
	}
}
