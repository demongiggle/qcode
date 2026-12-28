package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestGeminiNativeRootAndOfficialDetection(t *testing.T) {
	if !isGeminiOfficialBaseURL("") {
		t.Fatal("empty baseURL must be official")
	}
	if !isGeminiOfficialBaseURL(geminiBaseURL) {
		t.Fatal("compat default must be official")
	}
	if !isGeminiOfficialBaseURL(geminiNativeBaseURL) {
		t.Fatal("native root must be official")
	}
	if !isGeminiOfficialBaseURL(geminiNativeBaseURL + "/") {
		t.Fatal("native root with slash must be official")
	}
	if isGeminiOfficialBaseURL("https://proxy.example/v1") {
		t.Fatal("proxy must not be official")
	}
	if got := geminiNativeRoot(geminiBaseURL); got != geminiNativeBaseURL {
		t.Fatalf("compat root = %q, want %q", got, geminiNativeBaseURL)
	}
	if got := geminiNativeRoot(""); got != geminiNativeBaseURL {
		t.Fatalf("empty root = %q", got)
	}
	p, _ := newGemini(Config{})
	if !geminiUseNative(p.(*openAIProvider)) {
		t.Fatal("default Gemini provider must use native")
	}
	proxy, _ := newGemini(Config{BaseURL: "https://proxy.example/v1"})
	if geminiUseNative(proxy.(*openAIProvider)) {
		t.Fatal("proxy Gemini must keep compat wire")
	}
}

func TestGeminiNativeThinkingConfigMapping(t *testing.T) {
	if got := geminiNativeThinkingConfig("gemini-3-pro-preview", ""); got != nil {
		t.Fatalf("empty level must omit config, got %v", got)
	}
	if got := geminiNativeThinkingConfig("gemini-3-pro-preview", "high"); got["thinkingLevel"] != "HIGH" {
		t.Fatalf("3-series high = %v", got)
	}
	if got := geminiNativeThinkingConfig("gemini-4-hydrogen", "xhigh"); got["thinkingLevel"] != "XHIGH" {
		t.Fatalf("hydrogen xhigh = %v", got)
	}
	if got := geminiNativeThinkingConfig("gemini-2.5-pro", "none"); got["thinkingBudget"] != 0 {
		t.Fatalf("2.5 none = %v, want budget 0", got)
	}
	if got := geminiNativeThinkingConfig("gemini-2.5-flash", "high"); got["thinkingBudget"] != 8192 {
		t.Fatalf("2.5 high budget = %v", got)
	}
	if got := geminiNativeThinkingConfig("gemini-2.5-flash", "minimal"); got["thinkingBudget"] != 512 {
		t.Fatalf("2.5 minimal budget = %v", got)
	}
}

func TestGeminiNativeContentsMapping(t *testing.T) {
	msgs := []Message{
		{Role: "system", Content: "you are a coder"},
		{Role: "user", Content: "hi", Images: []Image{{MediaType: "image/png", Data: []byte{1, 2, 3}}}},
		{Role: "assistant", Content: "checking", ToolCalls: []ToolCall{
			{ID: "call-1", Name: "lookup", Arguments: json.RawMessage(`{"q":"one"}`), ThoughtSignature: "sig-one"},
			{ID: "call-2", Name: "inspect", Arguments: json.RawMessage(`{"q":"two"}`)},
		}},
		{Role: "tool", ToolCallID: "call-1", Name: "lookup", Content: "r1"},
		{Role: "tool", ToolCallID: "call-2", Name: "inspect", Content: "r2"},
	}
	sys, contents := geminiNativeContents(msgs)
	if sys["parts"].([]any)[0].(map[string]any)["text"] != "you are a coder" {
		t.Fatalf("system_instruction = %v", sys)
	}
	if len(contents) != 3 {
		t.Fatalf("contents len = %d, want 3 (user, model, merged tools)", len(contents))
	}
	user := contents[0].(map[string]any)
	if user["role"] != "user" {
		t.Fatalf("first role = %v", user["role"])
	}
	userParts := user["parts"].([]any)
	if len(userParts) != 2 {
		t.Fatalf("user parts = %d, want text+image", len(userParts))
	}
	imgPart := userParts[1].(map[string]any)["inlineData"].(map[string]any)
	if imgPart["mimeType"] != "image/png" {
		t.Fatalf("image mime = %v", imgPart)
	}
	model := contents[1].(map[string]any)
	if model["role"] != "model" {
		t.Fatalf("second role = %v", model["role"])
	}
	modelParts := model["parts"].([]any)
	if len(modelParts) != 3 {
		t.Fatalf("model parts = %d, want text+2 calls", len(modelParts))
	}
	fc := modelParts[1].(map[string]any)["functionCall"].(map[string]any)
	if fc["name"] != "lookup" {
		t.Fatalf("first call = %v", fc)
	}
	if modelParts[1].(map[string]any)["thoughtSignature"] != "sig-one" {
		t.Fatalf("signature not preserved: %v", modelParts[1])
	}
	tools := contents[2].(map[string]any)
	if tools["role"] != "user" {
		t.Fatalf("tool role = %v", tools["role"])
	}
	toolParts := tools["parts"].([]any)
	if len(toolParts) != 2 {
		t.Fatalf("tool parts = %d, want merged 2", len(toolParts))
	}
	fr := toolParts[0].(map[string]any)["functionResponse"].(map[string]any)
	if fr["name"] != "lookup" {
		t.Fatalf("tool name = %v", fr)
	}
	if fr["response"].(map[string]any)["output"] != "r1" {
		t.Fatalf("tool output = %v", fr["response"])
	}
}

func TestGeminiNativeToolsStripAdditionalProperties(t *testing.T) {
	tools := geminiNativeTools([]Tool{{
		Name: "consult", Description: "d",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"x": map[string]any{"type": "string", "additionalProperties": false},
			},
			"additionalProperties": false,
		},
	}})
	encoded, _ := json.Marshal(tools)
	if strings.Contains(string(encoded), "additionalProperties") {
		t.Fatalf("native tools retain additionalProperties: %s", encoded)
	}
	if !strings.Contains(string(encoded), "functionDeclarations") {
		t.Fatalf("native tools must use functionDeclarations: %s", encoded)
	}
}

func TestGeminiNativeUsageWireMapping(t *testing.T) {
	wire := &geminiNativeUsageWire{
		PromptTokenCount:        IntPtr(100),
		CandidatesTokenCount:    IntPtr(20),
		ThoughtsTokenCount:      IntPtr(5),
		CachedContentTokenCount: IntPtr(10),
	}
	acc := &Usage{}
	wire.mergeInto(acc)
	if v, ok := acc.KnownInput(); !ok || v != 100 {
		t.Fatalf("input = %v", acc.InputTokens)
	}
	if v, ok := acc.KnownOutput(); !ok || v != 25 {
		t.Fatalf("output must be 20+5=25, got %v", acc.OutputTokens)
	}
	if v, ok := acc.KnownReasoning(); !ok || v != 5 {
		t.Fatalf("reasoning = %v", acc.ReasoningTokens)
	}
	if v, ok := acc.KnownCacheRead(); !ok || v != 10 {
		t.Fatalf("cache = %v", acc.CacheReadTokens)
	}
	// Negative values become unknown via NormalizeUsage.
	bad := &Usage{InputTokens: IntPtr(10), OutputTokens: IntPtr(5), CacheReadTokens: IntPtr(-1)}
	norm := NormalizeUsage(bad)
	if _, ok := norm.KnownCacheRead(); ok {
		t.Fatal("negative cache read must become unknown")
	}
	// Cache exceeding input is discarded, totals retained.
	over := &Usage{InputTokens: IntPtr(10), CacheReadTokens: IntPtr(99)}
	norm = NormalizeUsage(over)
	if _, ok := norm.KnownCacheRead(); ok {
		t.Fatal("oversized cache must be discarded")
	}
	if v, ok := norm.KnownInput(); !ok || v != 10 {
		t.Fatalf("input retained = %v", norm.InputTokens)
	}
}

func TestGeminiNativeParseThoughtAndMalformed(t *testing.T) {
	stream := "data: " + `{"candidates":[{"content":{"role":"model","parts":[{"text":"thinking now","thought":true}]}}],"usageMetadata":{"promptTokenCount":50}}` + "\n" +
		"not a data line\n" +
		"data: {malformed json\n" +
		"data: " + `{"candidates":[{"content":{"role":"model","parts":[{"text":"answer"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":50,"candidatesTokenCount":7,"cachedContentTokenCount":12}}` + "\n"
	var thinking, output strings.Builder
	got, err := parseGeminiNativeStream(strings.NewReader(stream), func(e StreamEvent) {
		if e.Kind == StreamThinking {
			thinking.WriteString(e.Text)
		} else {
			output.WriteString(e.Text)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if thinking.String() != "thinking now" {
		t.Fatalf("thinking = %q", thinking.String())
	}
	if output.String() != "answer" || got.Message.Content != "answer" {
		t.Fatalf("output = %q / %q", output.String(), got.Message.Content)
	}
	if got.Message.Thinking != "thinking now" {
		t.Fatalf("message thinking = %q", got.Message.Thinking)
	}
	if v, ok := got.Usage.KnownCacheRead(); !ok || v != 12 {
		t.Fatalf("cache = %v", got.Usage)
	}
}

func TestGeminiNativeCompleteSendsNativeWire(t *testing.T) {
	var body map[string]any
	var seenURL, googKey, bearer string
	p, err := newGemini(Config{HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		seenURL, googKey, bearer = r.URL.String(), r.Header.Get("x-goog-api-key"), r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		stream := "data: " + `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2}}` + "\n"
		return response(http.StatusOK, stream), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	// Use a test key via provider internals: set apiKey through Config is
	// redacted in display but preserved on the wire; here Config has no key
	// so headers stay empty, URL/body still assert native shape.
	_ = googKey
	_ = bearer
	got, err := p.Complete(context.Background(), Request{
		Model:    "models/gemini-3-flash-preview",
		Messages: []Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "hi"}},
		Tools:    []Tool{{Name: "lookup", Description: "d", Parameters: map[string]any{"type": "object"}}},
		Thinking: "low",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(seenURL, "/v1beta/models/gemini-3-flash-preview:streamGenerateContent") {
		t.Fatalf("URL = %s, want normalized native endpoint without models/ prefix duplication", seenURL)
	}
	if _, ok := body["systemInstruction"]; !ok {
		t.Fatalf("native body must carry systemInstruction: %v", body)
	}
	contents, _ := body["contents"].([]any)
	if len(contents) != 1 {
		t.Fatalf("system lifted, contents = %v", body["contents"])
	}
	tools, _ := body["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %v", body["tools"])
	}
	genCfg, _ := body["generationConfig"].(map[string]any)
	thinkCfg, _ := genCfg["thinkingConfig"].(map[string]any)
	if thinkCfg["thinkingLevel"] != "LOW" {
		t.Fatalf("thinking = %v", body["generationConfig"])
	}
	if got.Message.Content != "ok" {
		t.Fatalf("content = %q", got.Message.Content)
	}
	if !reflect.DeepEqual(p.(ThinkingProvider).ThinkingCapability("models/gemini-3-flash-preview").Levels, []string{"minimal", "low", "medium", "high"}) {
		t.Fatal("prefixed model must resolve thinking")
	}
}

func TestGeminiNeonDiscoveryAndThinking(t *testing.T) {
	var sent []map[string]any
	p, err := newGemini(Config{HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return response(200, `{"models":[{"name":"models/gemini-4-neon","supportedGenerationMethods":["generateContent"]},{"name":"models/gemini-helium","supportedGenerationMethods":["streamGenerateContent"]}]}`), nil
		}
		if r.URL.Path != "/v1beta/models/gemini-4-neon:streamGenerateContent" || r.URL.Query().Get("alt") != "sse" {
			t.Fatal(r.URL)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		sent = append(sent, body)
		return response(200, `data: {"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	models, err := p.(ModelLister).Models(ctx)
	if err != nil || !reflect.DeepEqual(models, []string{"gemini-4-neon", "gemini-helium"}) {
		t.Fatalf("catalog %v: %v", models, err)
	}
	levels := []string{"low", "medium", "high", "xhigh"}
	for _, model := range models {
		want := levels
		if model == "gemini-helium" {
			want = append([]string{"minimal"}, levels...)
		}
		cap := p.(ThinkingProvider).ThinkingCapability("models/" + model)
		if !reflect.DeepEqual(cap.Levels, want) || cap.Default != "high" {
			t.Fatalf("%s: %+v", model, cap)
		}
		if n, err := p.(ContextWindowProvider).ContextWindow(ctx, "models/"+model); err != nil || n != 1048576 {
			t.Fatalf("%s context %d: %v", model, n, err)
		}
	}
	req := Request{Model: "models/gemini-4-neon", Messages: []Message{{Role: "user", Content: "hello"}}}
	for _, level := range append([]string{""}, levels...) {
		req.Thinking = level
		if _, err := p.Complete(ctx, req, nil); err != nil {
			t.Fatal(err)
		}
		body := sent[len(sent)-1]
		if _, ok := body["cachedContent"]; ok {
			t.Fatal("unexpected explicit cache")
		}
		cfg, ok := body["generationConfig"]
		if level == "" {
			if ok {
				t.Fatalf("overrode defaults: %v", cfg)
			}
		} else if !reflect.DeepEqual(cfg, map[string]any{"thinkingConfig": map[string]any{"thinkingLevel": strings.ToUpper(level)}}) {
			t.Fatalf("%s: %v", level, cfg)
		}
	}
	for _, level := range []string{"minimal", "none", "unknown"} {
		req.Thinking = level
		if _, err := p.Complete(ctx, req, nil); err == nil || !strings.Contains(err.Error(), level) {
			t.Fatalf("invalid %q: %v", level, err)
		}
	}
	if len(sent) != 5 {
		t.Fatalf("unexpected HTTP requests: %d", len(sent))
	}
}

func TestGeminiNeonStreamToolLoop(t *testing.T) {
	streams := []string{
		`data: {"candidates":[{"content":{"parts":[{"text":"Checking"},{"functionCall":{"id":"a","name":"read","args":{"path":"x"}},"thoughtSignature":"first"}]}}]}
data: {"candidates":[{"content":{"parts":[{"functionCall":{"id":"b","name":"read","args":{"path":"x"}}},{"functionCall":{"id":"c","name":"read","args":{"path":"x"}}}]}}]}`,
		`data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"read","args":{"path":"y"}},"thoughtSignature":"second"}]}}]}`,
		`data: {"candidates":[{"content":{"parts":[{"text":"All "}]}}],"usageMetadata":{"promptTokenCount":5200,"cachedContentTokenCount":4096,"candidatesTokenCount":1}}
data: {"candidates":[{"content":{"parts":[{"text":"done"}]},"finishReason":"STOP"}],"usageMetadata":{"candidatesTokenCount":4}}
data: {"candidates":[{"content":{"parts":[{"text":"","thoughtSignature":"last"}]}}],"usageMetadata":{"thoughtsTokenCount":6,"totalTokenCount":5210}}`,
		`data: {"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`,
	}
	var history []struct {
		Parts []struct {
			Text             string
			ThoughtSignature string
			FunctionCall     struct{ ID, Name string }
			FunctionResponse struct {
				ID       string
				Response struct{ Output string }
			}
		}
	}
	p, err := newGemini(Config{HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		var body struct{ Contents json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		history = nil
		if err := json.Unmarshal(body.Contents, &history); err != nil {
			t.Fatal(err)
		}
		s := streams[0]
		streams = streams[1:]
		return response(200, s), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	req := Request{Model: "gemini-4-neon", Messages: []Message{{Role: "user", Content: "check"}}, Tools: []Tool{{Name: "read"}}}
	var output strings.Builder
	for turn := 0; turn < 4; turn++ {
		got, err := p.Complete(context.Background(), req, func(e StreamEvent) { output.WriteString(e.Text) })
		if err != nil {
			t.Fatal(err)
		}
		req.Messages = append(req.Messages, got.Message)
		switch turn {
		case 0, 1:
			want := [][]string{{"a", "b", "c"}, {"call-1"}}[turn]
			if len(got.Message.ToolCalls) != len(want) {
				t.Fatal(got.Message.ToolCalls)
			}
			for i, c := range got.Message.ToolCalls {
				if c.ID != want[i] {
					t.Fatal(c.ID)
				}
				req.Messages = append(req.Messages, Message{Role: "tool", Name: c.Name, ToolCallID: c.ID, Content: "result-" + c.ID})
			}
		case 2:
			u := got.Usage
			input, _ := u.KnownInput()
			outputTokens, _ := u.KnownOutput()
			reasoning, _ := u.KnownReasoning()
			cached, _ := u.KnownCacheRead()
			if output.String() != "CheckingAll done" || input != 5200 || outputTokens != 10 || reasoning != 6 || cached != 4096 || u.CacheWriteTokens != nil {
				t.Fatalf("stream %q, usage %+v", output.String(), u)
			}
			req.Messages = append(req.Messages, Message{Role: "user", Content: "again"})
		}
	}
	if len(history) != 7 || len(history[1].Parts) != 4 || len(history[2].Parts) != 3 {
		t.Fatalf("history: %+v", history)
	}
	for i, id := range []string{"a", "b", "c"} {
		call, result := history[1].Parts[i+1], history[2].Parts[i].FunctionResponse
		if call.FunctionCall.ID != id || result.ID != id || result.Response.Output != "result-"+id {
			t.Fatalf("pair %s: %+v %+v", id, call, result)
		}
	}
	if history[1].Parts[1].ThoughtSignature != "first" || history[1].Parts[2].ThoughtSignature != "" || history[3].Parts[0].ThoughtSignature != "second" || history[3].Parts[0].FunctionCall.ID != "" || history[4].Parts[0].FunctionResponse.ID != "" {
		t.Fatalf("call replay: %+v", history)
	}
	if parts := history[5].Parts; len(parts) != 2 || parts[0].Text != "All done" || parts[1].Text != "" || parts[1].ThoughtSignature != "last" {
		t.Fatalf("signed text: %+v", parts)
	}
}

func TestGeminiNativeCallIdentityAndSignedText(t *testing.T) {
	// A native ID can look like a generated local handle. Only the repeated
	// native ID is a duplicate, even though every invocation has the same args.
	stream := `data: {"candidates":[{"content":{"parts":[{"text":"α","thoughtSignature":"text-sig"},{"text":"β"},{"functionCall":{"name":"read"}},{"functionCall":{"name":"read"}},{"functionCall":{"id":"call-1","name":"read"}}]}}]}
data: {"candidates":[{"content":{"parts":[{"functionCall":{"id":"call-1","name":"read"},"thoughtSignature":"late"}]}}]}`
	got, err := parseGeminiNativeStream(strings.NewReader(stream), nil)
	if err != nil {
		t.Fatal(err)
	}
	calls := got.Message.ToolCalls
	if len(calls) != 3 || calls[0].ID == calls[1].ID || calls[0].ID == "call-1" || calls[2].ID != "call-1" || calls[2].ThoughtSignature != "late" {
		t.Fatalf("calls: %+v", calls)
	}
	parts, ids := geminiModelParts(got.Message)
	if !reflect.DeepEqual(ids, map[string]bool{"call-1": true}) || len(parts) != 5 || !reflect.DeepEqual(parts[0], map[string]any{"text": "α", "thoughtSignature": "text-sig"}) || !reflect.DeepEqual(parts[1], map[string]any{"text": "β"}) {
		t.Fatalf("replay: %v %v", parts, ids)
	}
}
