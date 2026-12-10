package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"qcode/internal/chatgptoauth"
)

func TestChatGPTCachePolicyRouting(t *testing.T) {
	// Codex parity: implicit caching only. Pre-GPT-5.6 models carry the stable
	// prompt_cache_key on the official endpoint; GPT-5.6+ models omit
	// prompt_cache_key so OpenAI handles routing automatically and identical
	// prefixes can be reused across sessions. Never sends explicit breakpoints,
	// prompt_cache_options (unless opted in), or top-level instructions.
	for _, tc := range []struct {
		model, base string
		key         bool
	}{
		{"gpt-5.6-codex", "", false},
		{"gpt-6.1-sol", "https://api.openai.com/v1/", false},
		{"gpt-6-astra", "", false},
		{"gpt-6.2-sol", "", false},
		{"gpt-6.3", "", false},
		{"gpt-6.10-test", "", false},
		{"gpt-7", "", false},
		{"gpt-5.6", "", false},
		{"gpt-5.5", "", true},
		{"gpt-5.4-mini", "", true},
		{"gpt-5", "", true},
		{"gpt-4o", "", true},
		{"unknown", "", true},
		{"gpt-5.60", "", false},
		{"gpt-6.1-sol", "https://proxy.example/v1", false},
		{"gpt-5.5", "https://proxy.example/v1", false},
		{"gpt-6.1-sol", "https://chatgpt.com/backend-api/codex", false},
		{"gpt-5.5", "https://chatgpt.com/backend-api/codex", false},
	} {
		t.Run(tc.model+tc.base, func(t *testing.T) {
			var body map[string]any
			p, err := newChatGPT(Config{BaseURL: tc.base, HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
				body = nil
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(responsesStream("ok")))}, nil
			})})
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"session-key", ""} {
				_, err = p.(*chatGPTProvider).doCodex(context.Background(), Request{Model: tc.model, Responses: &ResponsesOptions{
					PromptCacheKey: key,
				}, Messages: []Message{{Role: "system", Content: "durable"}, {Role: "user", Content: "question"}}}, chatgptoauth.Tokens{AccessToken: "test"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				_, hasKey := body["prompt_cache_key"]
				if hasKey != (tc.key && key != "") {
					t.Fatalf("cache key policy: %v", body)
				}
				encoded, _ := json.Marshal(body)
				if strings.Contains(string(encoded), "prompt_cache_breakpoint") {
					t.Fatalf("explicit breakpoints must not be sent (Codex parity): %s", encoded)
				}
				if _, ok := body["prompt_cache_options"]; ok {
					t.Fatalf("prompt_cache_options must not be sent (Codex parity): %v", body)
				}
				if _, ok := body["instructions"]; ok {
					t.Fatalf("top-level instructions must not be sent (leading developer message): %v", body)
				}
				// Durable instructions travel as the leading developer message.
				items, ok := body["input"].([]any)
				if !ok || len(items) < 2 {
					t.Fatalf("input must start with developer instructions: %v", body)
				}
				initial, ok := items[0].(map[string]any)
				if !ok || initial["role"] != "developer" {
					t.Fatalf("first input item must be developer instructions: %v", body)
				}
				if body["store"] != false || body["stream"] != true {
					t.Fatal("SIWC contract changed")
				}
			}
		})
	}
}

func TestChatGPTCacheBoundariesSurviveContinuation(t *testing.T) {
	replay := json.RawMessage(`[{"type":"reasoning","encrypted_content":"opaque"},{"type":"function_call","call_id":"c1","name":"read","arguments":"{}"}]`)
	history := []Message{
		{Role: "user", Content: "inspect", Images: []Image{{MediaType: "image/png", Data: []byte{1, 2}}}},
		{Role: "assistant", ReasoningDetails: replay},
		{Role: "tool", ToolCallID: "c1", Content: "file contents"},
	}
	before, _ := json.Marshal(history)
	first := chatGPTCacheInput("stable instructions", append(append([]Message(nil), history...), Message{Role: "developer", Content: "cwd /one"}))
	nextHistory := append(append([]Message(nil), history...), Message{Role: "assistant", Content: "done"}, Message{Role: "user", Content: "continue"}, Message{Role: "developer", Content: "cwd /two"})
	second := chatGPTCacheInput("stable instructions", nextHistory)
	// Codex parity: stable instructions, image, opaque reasoning/call, and
	// tool result retain identical wire prefixes despite a changed tail.
	// No explicit breakpoints are emitted; the server selects implicit
	// boundaries.
	if !reflect.DeepEqual(first[:5], second[:5]) {
		t.Fatal("continuation changed reusable prefix")
	}
	for _, index := range []int{0, 1, 4} {
		encoded, _ := json.Marshal(first[index])
		if strings.Contains(string(encoded), "prompt_cache_breakpoint") {
			t.Fatalf("explicit breakpoints must not be sent: %s", encoded)
		}
	}
	imageContent := first[1].(map[string]any)["content"].([]map[string]any)
	if len(imageContent) != 2 || imageContent[1]["type"] != "input_image" {
		t.Fatalf("image content must be preserved without breakpoint markers: %v", imageContent)
	}
	// Leading developer instructions stay stable; the ephemeral tail is a
	// plain developer message appended after history.
	initial, _ := json.Marshal(first[0])
	if !strings.Contains(string(initial), "stable instructions") {
		t.Fatalf("leading developer instructions missing: %s", initial)
	}
	tail, _ := json.Marshal(first[len(first)-1])
	if strings.Contains(string(tail), "prompt_cache_breakpoint") {
		t.Fatal("ephemeral developer tail must not get a breakpoint")
	}
	if string(first[2].(json.RawMessage)) != `{"type":"reasoning","encrypted_content":"opaque"}` {
		t.Fatal("opaque reasoning changed")
	}
	after, _ := json.Marshal(history)
	if string(before) != string(after) {
		t.Fatal("durable history mutated")
	}
	// Shared Responses serialization used by OpenCode receives no annotations.
	shared, _ := json.Marshal(responsesInput(history))
	if strings.Contains(string(shared), "prompt_cache_breakpoint") {
		t.Fatal("cache controls leaked to shared adapter")
	}
}

func TestChatGPTCacheRejectionRetriesWithoutCache(t *testing.T) {
	calls := 0
	var bodies []map[string]any
	p, err := newChatGPT(Config{ChatGPTOAuthPath: writeChatGPTOAuth(t, chatgptoauth.Tokens{AccessToken: "test", RefreshToken: "refresh"}), HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, body)
		if calls == 1 {
			return &http.Response{StatusCode: 400, Status: "400 Bad Request", Body: io.NopCloser(strings.NewReader(`{"error":{"message":"prompt_cache_key is not supported on this model","type":"invalid_request_error","param":"prompt_cache_key","code":"invalid_parameter"}}`))}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(responsesStream("ok")))}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	opts := &ResponsesOptions{PromptCacheKey: "session-key"}
	resp, err := p.Complete(context.Background(), Request{
		Model:     "gpt-5.5",
		Messages:  []Message{{Role: "system", Content: "durable"}, {Role: "user", Content: "hi"}},
		Responses: opts,
	}, nil)
	if opts.PromptCacheKey != "session-key" || len(opts.Include) != 0 {
		t.Fatal("cache fallback or defaults mutated the caller's Responses options")
	}
	if err != nil || calls != 2 {
		t.Fatalf("err=%v requests=%d", err, calls)
	}
	if resp.Message.Content != "ok" {
		t.Fatalf("text=%q", resp.Message.Content)
	}
	first, _ := json.Marshal(bodies[0])
	if !strings.Contains(string(first), "prompt_cache_key") {
		t.Fatalf("first attempt must carry the stable key: %s", first)
	}
	if strings.Contains(string(first), "prompt_cache_options") || strings.Contains(string(first), "prompt_cache_breakpoint") {
		t.Fatalf("Codex parity sends key only, no explicit cache fields: %s", first)
	}
	second, _ := json.Marshal(bodies[1])
	if strings.Contains(string(second), "prompt_cache") {
		t.Fatalf("fallback must strip all cache fields: %s", second)
	}
	// Codex parity keeps the leading developer message on fallback; only the
	// key is stripped so the reusable prefix stays byte-identical.
	input, _ := json.Marshal(bodies[1]["input"])
	if !strings.Contains(string(input), "durable") {
		t.Fatalf("fallback must keep developer instructions in input: %s", second)
	}
	if _, ok := bodies[1]["instructions"]; ok {
		t.Fatalf("fallback must not restore top-level instructions: %s", second)
	}
}

func TestChatGPTCacheRejectionGivesUpAfterFallback(t *testing.T) {
	calls := 0
	p, err := newChatGPT(Config{ChatGPTOAuthPath: writeChatGPTOAuth(t, chatgptoauth.Tokens{AccessToken: "test", RefreshToken: "refresh"}), HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 400, Status: "400 Bad Request", Body: io.NopCloser(strings.NewReader(`{"error":"unsupported cache field"}`))}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	// A key must be present (pre-GPT-5.6) to enter the cache-fallback path;
	// without a key there is nothing to strip and no retry occurs.
	_, err = p.Complete(context.Background(), Request{Model: "gpt-5.5", Responses: &ResponsesOptions{
		PromptCacheKey: "session-key",
	}, Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err == nil || calls != 2 {
		t.Fatalf("err=%v requests=%d", err, calls)
	}
}

func TestChatGPTPromptCacheTTLOptInAndFallback(t *testing.T) {
	t.Run("official gpt-5.6+ forwards valid ttl and retries without on 400", func(t *testing.T) {
		calls := 0
		var bodies []map[string]any
		p, err := newChatGPT(Config{ChatGPTOAuthPath: writeChatGPTOAuth(t, chatgptoauth.Tokens{AccessToken: "test", RefreshToken: "refresh"}), HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			bodies = append(bodies, body)
			if calls == 1 {
				return &http.Response{StatusCode: 400, Status: "400 Bad Request", Body: io.NopCloser(strings.NewReader(`{"error":{"message":"prompt_cache_options.ttl is not supported","param":"prompt_cache_options"}}`))}, nil
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(responsesStream("ok")))}, nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := p.Complete(context.Background(), Request{
			Model:    "gpt-6.2-sol",
			Messages: []Message{{Role: "user", Content: "hi"}},
			Responses: &ResponsesOptions{
				PromptCacheTTL: "12h",
			},
		}, nil)
		if err != nil || calls != 2 || resp.Message.Content != "ok" {
			t.Fatalf("err=%v calls=%d content=%q", err, calls, resp.Message.Content)
		}
		opts, _ := bodies[0]["prompt_cache_options"].(map[string]any)
		if opts["ttl"] != "12h" {
			t.Fatalf("first attempt missing ttl=12h: %v", bodies[0])
		}
		if _, ok := bodies[1]["prompt_cache_options"]; ok {
			t.Fatalf("retry must strip prompt_cache_options: %v", bodies[1])
		}
	})

	t.Run("omitted on pre-5.6, custom endpoint, or invalid ttl", func(t *testing.T) {
		for _, tc := range []struct {
			model, base, ttl string
		}{
			{"gpt-5.5", "", "30m"},
			{"gpt-6.2-sol", "https://proxy.example/v1", "30m"},
			{"gpt-6.2-sol", "", "24h"},
		} {
			p := &chatGPTProvider{baseURL: tc.base}
			body := p.buildCodexBody(Request{
				Model:     tc.model,
				Responses: &ResponsesOptions{PromptCacheTTL: tc.ttl},
			}, "durable", []Message{{Role: "user", Content: "hi"}}, true)
			if _, ok := body["prompt_cache_options"]; ok {
				t.Fatalf("case %+v should omit prompt_cache_options: %v", tc, body)
			}
		}
	})
}

func TestChatGPTConfigUpdatePreservesTopLevelReasoningAndFallback(t *testing.T) {
	t.Run("gpt-6+ official emits configuration_update and keeps top-level baseline", func(t *testing.T) {
		p := &chatGPTProvider{baseURL: ""}
		body := p.buildCodexBody(Request{
			Model:    "gpt-6.2-sol",
			Thinking: "high",
			Responses: &ResponsesOptions{
				BaselineThinking:    "low",
				UseBaselineThinking: true,
			},
		}, "durable", []Message{
			{Role: "user", Content: "turn 1"},
			{Role: "assistant", Content: "ok"},
			{Role: RoleConfigurationUpdate, Content: "high"},
			{Role: "user", Content: "turn 2"},
		}, true)
		reasoning, _ := body["reasoning"].(map[string]any)
		if reasoning["effort"] != "low" {
			t.Fatalf("top-level reasoning.effort = %v, want low", reasoning)
		}
		items := body["input"].([]any)
		cfg, ok := items[3].(map[string]any)
		if !ok || cfg["type"] != "configuration_update" {
			t.Fatalf("missing configuration_update item at index 3: %#v", items)
		}
		if r, _ := cfg["reasoning"].(map[string]any); r["effort"] != "high" {
			t.Fatalf("configuration_update reasoning = %v, want effort=high", cfg)
		}
	})

	t.Run("custom endpoint and pre-gpt-6 strip configuration_update and use top-level effort", func(t *testing.T) {
		for _, tc := range []struct{ model, base string }{
			{"gpt-6.2-sol", "https://proxy.example/v1"},
			{"gpt-5.6-sol", ""},
		} {
			p := &chatGPTProvider{baseURL: tc.base}
			body := p.buildCodexBody(Request{
				Model:    tc.model,
				Thinking: "high",
				Responses: &ResponsesOptions{
					BaselineThinking:    "low",
					UseBaselineThinking: true,
				},
			}, "durable", []Message{
				{Role: "user", Content: "turn 1"},
				{Role: RoleConfigurationUpdate, Content: "high"},
				{Role: "user", Content: "turn 2"},
			}, true)
			reasoning, _ := body["reasoning"].(map[string]any)
			if reasoning["effort"] != "high" {
				t.Fatalf("%+v top-level reasoning = %v, want high", tc, reasoning)
			}
			encoded, _ := json.Marshal(body["input"])
			if strings.Contains(string(encoded), "configuration_update") {
				t.Fatalf("%+v leaked configuration_update into input: %s", tc, encoded)
			}
		}
	})

	t.Run("400 rejecting configuration_update retries once with top-level effort", func(t *testing.T) {
		calls := 0
		var bodies []map[string]any
		p, err := newChatGPT(Config{ChatGPTOAuthPath: writeChatGPTOAuth(t, chatgptoauth.Tokens{AccessToken: "test", RefreshToken: "refresh"}), HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			bodies = append(bodies, body)
			if calls == 1 {
				return &http.Response{StatusCode: 400, Status: "400 Bad Request", Body: io.NopCloser(strings.NewReader(`{"error":{"message":"unsupported item type configuration_update"}}`))}, nil
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(responsesStream("ok")))}, nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := p.Complete(context.Background(), Request{
			Model:    "gpt-6.2-sol",
			Thinking: "high",
			Messages: []Message{
				{Role: "user", Content: "turn 1"},
				{Role: RoleConfigurationUpdate, Content: "high"},
				{Role: "user", Content: "turn 2"},
			},
			Responses: &ResponsesOptions{
				BaselineThinking:    "low",
				UseBaselineThinking: true,
			},
		}, nil)
		if err != nil || calls != 2 || resp.Message.Content != "ok" {
			t.Fatalf("err=%v calls=%d content=%q", err, calls, resp.Message.Content)
		}
		if r, _ := bodies[0]["reasoning"].(map[string]any); r["effort"] != "low" {
			t.Fatalf("first attempt top-level effort = %v, want low", r)
		}
		if r, _ := bodies[1]["reasoning"].(map[string]any); r["effort"] != "high" {
			t.Fatalf("retry top-level effort = %v, want high", r)
		}
		secondInput, _ := json.Marshal(bodies[1]["input"])
		if strings.Contains(string(secondInput), "configuration_update") {
			t.Fatalf("retry leaked configuration_update: %s", secondInput)
		}
		if SupportsConfigUpdateFor(p, "gpt-6.2-sol") {
			t.Fatal("expected provider to remember configuration_update unsupported for gpt-6.2-sol")
		}
		if !SupportsConfigUpdateFor(p, "gpt-6.3-sol") {
			t.Fatal("expected other GPT-6+ models to keep configuration_update support")
		}
		// A later turn on the same provider/model must skip configuration_update
		// immediately without hitting another 400 fallback.
		resp2, err := p.Complete(context.Background(), Request{
			Model:    "gpt-6.2-sol",
			Thinking: "high",
			Messages: []Message{
				{Role: "user", Content: "turn 1"},
				{Role: RoleConfigurationUpdate, Content: "high"},
				{Role: "user", Content: "turn 2"},
				{Role: "assistant", Content: "ok"},
				{Role: "user", Content: "turn 3"},
			},
			Responses: &ResponsesOptions{
				BaselineThinking:    "low",
				UseBaselineThinking: true,
			},
		}, nil)
		if err != nil || calls != 3 || resp2.Message.Content != "ok" {
			t.Fatalf("later turn err=%v calls=%d content=%q", err, calls, resp2.Message.Content)
		}
		if r, _ := bodies[2]["reasoning"].(map[string]any); r["effort"] != "high" {
			t.Fatalf("later turn top-level effort = %v, want high", r)
		}
		thirdInput, _ := json.Marshal(bodies[2]["input"])
		if strings.Contains(string(thirdInput), "configuration_update") {
			t.Fatalf("later turn re-emitted configuration_update: %s", thirdInput)
		}
	})
}

func TestChatGPTNonCache400DoesNotRetry(t *testing.T) {
	calls := 0
	p, err := newChatGPT(Config{ChatGPTOAuthPath: writeChatGPTOAuth(t, chatgptoauth.Tokens{AccessToken: "test", RefreshToken: "refresh"}), HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 400, Status: "400 Bad Request", Body: io.NopCloser(strings.NewReader(`{"error":{"message":"invalid model","param":"model","code":"invalid_parameter"}}`))}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Complete(context.Background(), Request{Model: "gpt-6.1-sol", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err == nil || calls != 1 {
		t.Fatalf("err=%v requests=%d", err, calls)
	}
}
