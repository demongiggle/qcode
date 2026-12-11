package llm

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestNonResponsesRoutesIgnoreResponsesOptions(t *testing.T) {
	const chat = "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"
	const messages = "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	const ollama = "{\"message\":{\"role\":\"assistant\",\"content\":\"ok\"},\"done\":true}\n"
	const gemini = "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}]}\n\n"
	off, limit := false, 512
	options := &ResponsesOptions{
		RequestOnlyInstructions: "only for Responses",
		PromptCacheKey:          "test-cache-key",
		PreviousResponseID:      "resp_test",
		StoreResponses:          true,
		ComparisonResponseID:    "resp_baseline",
		ReportCacheComparison:   true,
		ConversationID:          "conv_test",
		ResponseFormat:          &ResponsesTextFormat{Type: "json_object"},
		ToolChoice:              "required",
		ParallelToolCalls:       &off,
		MaxOutputTokens:         &limit,
		ServiceTier:             "flex",
		Metadata:                map[string]any{"test": "metadata"},
		Background:              &off,
		Truncation:              "auto",
		Include:                 []string{"reasoning.encrypted_content"},
		ReasoningSummary:        "concise",
		Verbosity:               "low",
		BuiltinTools:            []map[string]any{{"type": "web_search"}},
	}
	for _, test := range []struct {
		name, kind, model, endpoint, path, stream string
	}{
		{name: "Ollama", kind: "ollama", model: "gemma3", path: "/api/chat", stream: ollama},
		{name: "Ollama Cloud", kind: OllamaCloudKind, model: "gemma3", path: "/api/chat", stream: ollama},
		{name: "Gemini native", kind: "gemini", model: "gemini-4-hydrogen", path: ":streamGenerateContent", stream: gemini},
		{name: "Gemini proxy", kind: "gemini", model: "gemini-4-hydrogen", endpoint: "http://proxy.test/v1", path: "/chat/completions", stream: chat},
		{name: "OpenCode Go Chat", kind: "opencode-go", model: "deepseek-v4-flash", path: "/chat/completions", stream: chat},
		{name: "OpenCode Go Messages", kind: "opencode-go", model: "qwen3.8-max", path: "/messages", stream: messages},
	} {
		t.Run(test.name, func(t *testing.T) {
			var payloads [][]byte
			client := doerFunc(func(request *http.Request) (*http.Response, error) {
				if !strings.HasSuffix(request.URL.Path, test.path) {
					t.Errorf("path = %q, want suffix %q", request.URL.Path, test.path)
				}
				data, err := io.ReadAll(request.Body)
				if err != nil {
					t.Fatal(err)
				}
				payloads = append(payloads, data)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(test.stream))}, nil
			})
			var httpClient HTTPDoer = client
			if test.kind == "opencode-go" || test.kind == "gemini" {
				httpClient = legacyCatalogClient(client)
			}
			provider, err := New(test.kind, Config{BaseURL: test.endpoint, APIKey: "test-key", HTTP: httpClient})
			if err != nil {
				t.Fatal(err)
			}
			req := Request{Model: test.model, Messages: []Message{{Role: "user", Content: "hi"}}}
			first, err := provider.Complete(context.Background(), req, nil)
			if err != nil || first.Message.Content != "ok" {
				t.Fatalf("default completion = %+v, %v", first, err)
			}
			req.Responses = options
			second, err := provider.Complete(context.Background(), req, nil)
			if err != nil || !reflect.DeepEqual(first, second) {
				t.Fatalf("completion with options = %+v, %v; want %+v", second, err, first)
			}
			if len(payloads) != 2 || !bytes.Equal(payloads[0], payloads[1]) {
				t.Fatalf("Responses options changed wire payloads: %q", payloads)
			}
		})
	}
}
