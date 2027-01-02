package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type seamHTTPFunc func(*http.Request) (*http.Response, error)

func (f seamHTTPFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

func sseHTTPResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func jsonHTTPResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestProtocolWireGoldenMatrix(t *testing.T) {
	t.Run("gemini openai-compat headers, recursive schema strip, and thought_signature replay", func(t *testing.T) {
		var gotHeaders http.Header
		var gotBody map[string]any
		var gotPaths []string

		client := seamHTTPFunc(func(req *http.Request) (*http.Response, error) {
			gotPaths = append(gotPaths, req.URL.Path)
			if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/models") {
				if req.Header.Get("x-goog-api-key") != "sk-gem-secret" {
					t.Errorf("GET /models missing x-goog-api-key: %q", req.Header.Get("x-goog-api-key"))
				}
				return jsonHTTPResponse(http.StatusOK, `{"data":[{"id":"gemini-2.5-flash"}]}`), nil
			}
			gotHeaders = req.Header.Clone()
			if req.Body != nil {
				raw, _ := io.ReadAll(req.Body)
				_ = json.Unmarshal(raw, &gotBody)
			}
			return sseHTTPResponse(http.StatusOK,
				"data: {\"choices\":[{\"delta\":{\"content\":\"gemini-ok\"}}]}\n\n"+
					"data: [DONE]\n\n",
			), nil
		})

		provider, err := New("gemini", Config{
			BaseURL: "https://proxy.example.test/v1beta/openai",
			APIKey:  "sk-gem-secret",
			HTTP:    client,
		})
		if err != nil {
			t.Fatal(err)
		}

		req := Request{
			Model: "gemini-2.5-flash",
			Tools: []Tool{{
				Name:        "nested_tool",
				Description: "test schema stripping",
				Parameters: map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"properties": map[string]any{
						"items": map[string]any{
							"type": "array",
							"items": map[string]any{
								"type":                 "object",
								"additionalProperties": false,
								"properties":           map[string]any{"x": map[string]any{"type": "string"}},
							},
						},
					},
				},
			}},
			Messages: []Message{
				{Role: "system", Content: "sys"},
				{Role: "user", Content: "hi"},
				{
					Role: "assistant",
					ToolCalls: []ToolCall{{
						ID:               "call-1",
						Name:             "nested_tool",
						Arguments:        json.RawMessage(`{"items":[]}`),
						ThoughtSignature: "sig-gemini-abc123",
					}},
				},
				{Role: "tool", ToolCallID: "call-1", Content: "ok"},
			},
		}

		resp, err := provider.Complete(context.Background(), req, nil)
		if err != nil {
			t.Fatalf("gemini Complete error = %v", err)
		}
		if resp.Message.Content != "gemini-ok" {
			t.Fatalf("content = %q, want gemini-ok", resp.Message.Content)
		}
		if gotHeaders.Get("Authorization") != "Bearer sk-gem-secret" {
			t.Fatalf("Authorization header = %q", gotHeaders.Get("Authorization"))
		}
		if len(gotPaths) < 2 || !strings.HasSuffix(gotPaths[0], "/models") || !strings.HasSuffix(gotPaths[1], "/chat/completions") {
			t.Fatalf("unexpected gemini request path sequence: %v", gotPaths)
		}
		encoded, _ := json.Marshal(gotBody["tools"])
		if strings.Contains(string(encoded), "additionalProperties") {
			t.Fatalf("gemini route leaked additionalProperties in nested tool schema: %s", encoded)
		}
		msgsJSON, _ := json.Marshal(gotBody["messages"])
		if !strings.Contains(string(msgsJSON), `"thought_signature":"sig-gemini-abc123"`) {
			t.Fatalf("gemini route dropped ThoughtSignature on replay: %s", msgsJSON)
		}
	})

	t.Run("opencode-go anthropic messages headers, image+tool_result coalescing, and stream parse", func(t *testing.T) {
		var gotPath string
		var gotHeaders http.Header
		var gotBody map[string]any

		client := seamHTTPFunc(func(req *http.Request) (*http.Response, error) {
			if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/models") {
				return jsonHTTPResponse(http.StatusOK, `{"data":[{"id":"qwen3.5-plus"}]}`), nil
			}
			gotPath = req.URL.Path
			gotHeaders = req.Header.Clone()
			if req.Body != nil {
				raw, _ := io.ReadAll(req.Body)
				_ = json.Unmarshal(raw, &gotBody)
			}
			sse := strings.Join([]string{
				`event: message_start`,
				`data: {"type":"message_start","message":{"usage":{"input_tokens":12,"cache_read_input_tokens":8,"cache_creation_input_tokens":4}}}`,
				`event: content_block_start`,
				`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				`event: content_block_delta`,
				`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"anthropic-ok"}}`,
				`event: content_block_start`,
				`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"read","input":{}}}`,
				`event: content_block_delta`,
				`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"a.go\"}"}}`,
				`event: message_delta`,
				`data: {"type":"message_delta","usage":{"output_tokens":9}}`,
				`event: message_stop`,
				`data: {"type":"message_stop"}`,
				``,
			}, "\n")
			return sseHTTPResponse(http.StatusOK, sse), nil
		})

		provider, err := New("opencode-go", Config{
			APIKey: "sk-ocg",
			HTTP:   client,
		})
		if err != nil {
			t.Fatal(err)
		}

		req := Request{
			Model: "qwen3.5-plus", // legacyOpenCodeModelRoutes -> messages
			Tools: []Tool{{
				Name:        "read",
				Description: "read file",
				Parameters:  map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}},
			}},
			Responses: &ResponsesOptions{PromptCacheKey: "should-not-be-sent"},
			Messages: []Message{
				{Role: "system", Content: "system-a"},
				{Role: "system", Content: "system-b"},
				{
					Role:    "user",
					Content: "inspect this screenshot",
					Images:  []Image{{MediaType: "image/png", Data: []byte{0x89, 'P', 'N', 'G'}}},
				},
				{
					Role:    "assistant",
					Content: "checking",
					ToolCalls: []ToolCall{
						{ID: "tc-1", Name: "read", Arguments: json.RawMessage(`{"path":"a.go"}`)},
						{ID: "tc-2", Name: "read", Arguments: json.RawMessage(`{"path":"b.go"}`)},
					},
				},
				{Role: "tool", ToolCallID: "tc-1", Content: "content-a"},
				{Role: "tool", ToolCallID: "tc-2", Content: "content-b"},
			},
		}

		resp, err := provider.Complete(context.Background(), req, nil)
		if err != nil {
			t.Fatalf("opencode-go anthropic Complete error = %v", err)
		}
		if !strings.HasSuffix(gotPath, "/messages") {
			t.Fatalf("path = %q, want suffix /messages", gotPath)
		}
		if gotHeaders.Get("anthropic-version") != anthropicVersion || gotHeaders.Get("x-api-key") != "sk-ocg" || gotHeaders.Get("User-Agent") != "qcode" {
			t.Fatalf("unexpected anthropic headers: %+v", gotHeaders)
		}
		if gotHeaders.Get("x-opencode-session") == "" {
			t.Fatal("missing x-opencode-session header on opencode-go anthropic route")
		}
		if _, leaked := gotBody["prompt_cache_key"]; leaked {
			t.Fatal("anthropic route must never emit prompt_cache_key")
		}
		if gotBody["system"] != "system-a\n\nsystem-b" {
			t.Fatalf("anthropic system = %#v", gotBody["system"])
		}
		// Two consecutive tool messages must coalesce into one user message with 2 tool_result blocks.
		msgs, _ := gotBody["messages"].([]any)
		if len(msgs) != 3 {
			t.Fatalf("anthropic messages len = %d, want 3 (user+img, assistant, coalesced tool_results)", len(msgs))
		}
		firstUser, _ := msgs[0].(map[string]any)
		firstParts, _ := firstUser["content"].([]any)
		if len(firstParts) != 2 {
			t.Fatalf("first user content parts = %d, want 2 (text + base64 image)", len(firstParts))
		}
		lastUser, _ := msgs[2].(map[string]any)
		toolResults, _ := lastUser["content"].([]any)
		if lastUser["role"] != "user" || len(toolResults) != 2 {
			t.Fatalf("coalesced tool_results = %#v", lastUser)
		}
		if resp.Message.Content != "anthropic-ok" || len(resp.Message.ToolCalls) != 1 || resp.Message.ToolCalls[0].ID != "toolu_1" {
			t.Fatalf("parsed anthropic response = %+v", resp.Message)
		}
		if resp.Usage == nil || resp.Usage.InputTokens == nil || *resp.Usage.InputTokens != 24 || resp.Usage.OutputTokens == nil || *resp.Usage.OutputTokens != 9 {
			t.Fatalf("parsed anthropic usage = %+v", resp.Usage)
		}
	})

	t.Run("openai responses fallback to chat completions on 404 and remembers route", func(t *testing.T) {
		var paths []string
		client := seamHTTPFunc(func(req *http.Request) (*http.Response, error) {
			if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/models") {
				return jsonHTTPResponse(http.StatusOK, `{"data":[{"id":"gpt-5.6-luna"}]}`), nil
			}
			paths = append(paths, req.URL.Path)
			if strings.HasSuffix(req.URL.Path, "/responses") {
				return jsonHTTPResponse(http.StatusMethodNotAllowed, `{"error":{"message":"method not allowed"}}`), nil
			}
			var body bytes.Buffer
			body.WriteString("data: {\"choices\":[{\"delta\":{\"content\":\"chat-fallback\"}}]}\n\n")
			body.WriteString("data: [DONE]\n\n")
			return sseHTTPResponse(http.StatusOK, body.String()), nil
		})

		provider, err := New("openai", Config{
			BaseURL: "https://custom-gateway.example.test/v1",
			APIKey:  "sk-openai",
			HTTP:    client,
		})
		if err != nil {
			t.Fatal(err)
		}
		req := Request{
			Model:    "gpt-5.6-luna",
			Messages: []Message{{Role: "user", Content: "hello"}},
		}
		resp, err := provider.Complete(context.Background(), req, nil)
		if err != nil || resp.Message.Content != "chat-fallback" {
			t.Fatalf("first Complete = (%+v, %v)", resp, err)
		}
		// Second call should go directly to /chat/completions via remembered route.
		resp2, err := provider.Complete(context.Background(), req, nil)
		if err != nil || resp2.Message.Content != "chat-fallback" {
			t.Fatalf("second Complete = (%+v, %v)", resp2, err)
		}
		if len(paths) != 3 || !strings.HasSuffix(paths[0], "/responses") || !strings.HasSuffix(paths[1], "/chat/completions") || !strings.HasSuffix(paths[2], "/chat/completions") {
			t.Fatalf("unexpected fallback paths sequence: %v", paths)
		}
	})
}
