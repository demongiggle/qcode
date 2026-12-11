package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestProviderUsage(t *testing.T) {
	for _, name := range []string{"openai", "opencode-go", "ollama"} {
		t.Run(name, func(t *testing.T) {
			client := doerFunc(func(r *http.Request) (*http.Response, error) {
				body := ""
				if name == "ollama" {
					body = `{"message":{"content":"hi"},"done":false}` + "\n" + `{"done":true,"prompt_eval_count":750,"eval_count":50}` + "\n"
				} else {
					var request map[string]any
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
						t.Fatal(err)
					}
					if name == "openai" {
						if stream, ok := request["stream"].(bool); !ok || !stream {
							t.Fatal("missing stream flag")
						}
						body = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n" +
							"data: {\"type\":\"response.completed\",\"response\":{\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"hi\"}]}],\"usage\":{\"input_tokens\":750,\"output_tokens\":50}}}\n\n"
					} else {
						options, ok := request["stream_options"].(map[string]any)
						if !ok || options["include_usage"] != true {
							t.Fatal("missing stream usage request")
						}
						body = "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}],\"usage\":null}\n\n" +
							"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":750,\"completion_tokens\":50}}\n\ndata: [DONE]\n"
					}
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			p, err := New(name, Config{HTTP: legacyCatalogClient(client)})
			if err != nil {
				t.Fatal(err)
			}
			response, err := p.Complete(context.Background(), Request{Model: "test"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if response.Message.Content != "hi" || response.Usage == nil {
				t.Fatalf("response = %+v", response)
			}
			if in, ok := response.Usage.KnownInput(); !ok || in != 750 {
				t.Fatalf("input = %+v", response.Usage)
			}
			if out, ok := response.Usage.KnownOutput(); !ok || out != 50 {
				t.Fatalf("output = %+v", response.Usage)
			}
		})
	}
}

func TestMissingUsage(t *testing.T) {
	r, err := parseOpenAIStream(strings.NewReader("data: {\"choices\":[]}\n\ndata: [DONE]\n"), nil)
	if err != nil || r.Usage != nil {
		t.Fatalf("response=%+v error=%v", r, err)
	}
}

func TestContextWindowDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name, model, base string
		want              int
	}{
		{"openai", "gpt-4o", "", 128000}, {"opencode-go", "glm-5", "", 202752},
		{"openai", "gpt-6-sol", "", 1050000}, {"openai", "gpt-daybreak-red-latest", "", 400000},
		{"opencode-go", "gpt-6-luna", "", 1050000}, {"opencode-go", "grok-4.7", "", 500000},
		{"chatgpt", "gpt-5.6-codex", "", 1050000},
		{"chatgpt", "gpt-6-luna", "", 1050000},
		{"chatgpt", "gpt-6-sol", "", 1050000},
		{"chatgpt", "gpt-5.6-sol", "", 1050000},
		{"chatgpt", "gpt-daybreak-blue-latest", "", 1050000},
		{"chatgpt", "gpt-5.6-codex", "https://chatgpt.com/backend-api/codex", 1050000},
		{"openai", "unknown", "", 0}, {"openai", "gpt-4o", "https://custom.test", 0},
	} {
		p, _ := New(tc.name, Config{BaseURL: tc.base})
		got, err := p.(ContextWindowProvider).ContextWindow(context.Background(), tc.model)
		if err != nil || got != tc.want {
			t.Errorf("%+v: %d, %v", tc, got, err)
		}
	}
	p, _ := newOllama(Config{HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/api/ps" {
			t.Errorf("path=%s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"models":[{"name":"other:latest","context_length":999},{"name":"test:latest","context_length":8192}]}`))}, nil
	})})
	got, err := p.(ContextWindowProvider).ContextWindow(context.Background(), "test")
	if err != nil || got != 8192 {
		t.Fatalf("%d, %v", got, err)
	}
}

func TestOllamaContextWindowFallback(t *testing.T) {
	// /api/ps misses (model not loaded) -> /api/show native maximum wins.
	p, _ := newOllama(Config{HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/ps":
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"models":[]}`))}, nil
		case "/api/show":
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"model_info":{"qwen3.context_length":131072,"qwen3.embedding_length":2560}}`))}, nil
		default:
			t.Errorf("unexpected path=%s", r.URL.Path)
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
	})})
	got, err := p.(ContextWindowProvider).ContextWindow(context.Background(), "qwen3:8b")
	if err != nil || got != 131072 {
		t.Fatalf("show fallback got %d, %v", got, err)
	}

	// /api/ps and /api/show miss -> /api/tags details fallback wins.
	p, _ = newOllama(Config{HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/ps":
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"models":[]}`))}, nil
		case "/api/show":
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		case "/api/tags":
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"models":[{"name":"qwen3:8b","model":"qwen3:8b","details":{"context_length":262144}}]}`))}, nil
		default:
			t.Errorf("unexpected path=%s", r.URL.Path)
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
	})})
	got, err = p.(ContextWindowProvider).ContextWindow(context.Background(), "qwen3:8b")
	if err != nil || got != 262144 {
		t.Fatalf("tags fallback got %d, %v", got, err)
	}

	// All miss -> unknown, not an error.
	p, _ = newOllama(Config{HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/ps":
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"models":[]}`))}, nil
		case "/api/show":
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"model_info":{}}`))}, nil
		case "/api/tags":
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"models":[]}`))}, nil
		default:
			t.Errorf("unexpected path=%s", r.URL.Path)
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}
	})})
	got, err = p.(ContextWindowProvider).ContextWindow(context.Background(), "qwen3:8b")
	if err != nil || got != 0 {
		t.Fatalf("unknown got %d, %v", got, err)
	}
}
