package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestCatalogRoutesNewModels(t *testing.T) {
	for _, tc := range []struct{ kind, catalog, path, field, stream string }{
		{"openai", `{"data":[{"id":"new","supported_endpoints":["/v1/chat/completions"]}]}`, "/chat/completions", "messages", "data: [DONE]\n\n"},
		{"gemini", `{"models":[{"name":"models/new","supportedGenerationMethods":["generateContent"]}]}`, "/models/new:streamGenerateContent", "contents", "data: {\"candidates\":[]}\n\n"},
		{"opencode-go", `{"data":[{"id":"new","recommended_api":"messages","api":{"messages":{},"chat-completions":{}}}]}`, "/messages", "messages", "data: {\"type\":\"message_stop\"}\n\n"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			gets, posts := 0, 0
			client := doerFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == "GET" && r.URL.Path == "/v1/models" {
					gets++
					return okResponse(tc.catalog), nil
				}
				posts++
				if r.URL.Path != "/v1"+tc.path {
					t.Fatalf("unexpected URL %s", r.URL)
				}
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body[tc.field] == nil {
					t.Fatalf("missing %s: %v", tc.field, err)
				}
				if tc.kind == "openai" && !strings.Contains(string(body["messages"]), "runtime guidance") {
					t.Fatal("lost request instructions")
				}
				return okResponse(tc.stream), nil
			})
			provider, err := New(tc.kind, Config{BaseURL: "https://proxy.test/v1", HTTP: client})
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				_, err = provider.Complete(context.Background(), Request{Model: "new", Messages: []Message{{Role: "user", Content: "hello"}}, Responses: &ResponsesOptions{RequestOnlyInstructions: "runtime guidance"}}, nil)
				if err != nil {
					t.Fatal(err)
				}
			}
			if gets != 1 || posts != 2 {
				t.Fatalf("GET %d POST %d", gets, posts)
			}
		})
	}
}

func TestOpenAIProxyMissingResponses(t *testing.T) {
	for _, tc := range []struct {
		body     string
		fallback bool
	}{
		{"404 page not found", true},
		{`{"error":{"code":"model_not_found"}}`, false},
	} {
		t.Run(tc.body, func(t *testing.T) {
			responses, chat := 0, 0
			client := doerFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/models":
					return okResponse(`{"data":[{"id":"new"}]}`), nil
				case "/responses":
					responses++
					return response(http.StatusNotFound, tc.body), nil
				case "/chat/completions":
					chat++
					return okResponse("data: [DONE]\n\n"), nil
				default:
					t.Fatalf("unexpected URL %s", r.URL)
					return nil, nil
				}
			})
			p, err := newOpenAI(Config{BaseURL: "https://proxy.test", HTTP: client})
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				_, err = p.Complete(context.Background(), Request{Model: "new"}, nil)
				if (err == nil) != tc.fallback {
					t.Fatalf("completion error = %v", err)
				}
			}
			if tc.fallback && (responses != 1 || chat != 2) || !tc.fallback && (responses != 2 || chat != 0) {
				t.Fatalf("responses=%d chat=%d", responses, chat)
			}
		})
	}
}

func TestNewModelLiveOptions(t *testing.T) {
	client := doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" {
			return okResponse(`{"data":[{"id":"new","api":{"responses":{}},"capabilities":{"reasoning":{"supported":true,"effort":["low","high"]}},"limit":{"context":123456}}]}`), nil
		}
		var body struct{ Reasoning struct{ Effort string } }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Reasoning.Effort != "high" || !strings.HasSuffix(r.URL.Path, "/responses") {
			t.Fatalf("unexpected request %s %+v %v", r.URL, body, err)
		}
		return okResponse(responsesCompletedStream), nil
	})
	p, err := newOpenCodeGo(Config{HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Complete(context.Background(), Request{Model: "new", Thinking: "high"}, nil); err != nil {
		t.Fatal(err)
	}
	if limit, err := p.(ContextWindowProvider).ContextWindow(context.Background(), "new"); err != nil || limit != 123456 {
		t.Fatalf("window %d %v", limit, err)
	}
}

func TestGeminiModelPages(t *testing.T) {
	p, err := newGemini(Config{HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("pageToken") == "a+b" {
			return okResponse(`{"models":[{"name":"models/new","inputTokenLimit":87654,"supportedGenerationMethods":["generateContent"]}]}`), nil
		}
		return okResponse(`{"models":[{"name":"models/other","supportedGenerationMethods":["embedContent"]}],"nextPageToken":"a+b"}`), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	ids, err := p.(ModelLister).Models(context.Background())
	if err != nil || strings.Join(ids, ",") != "new" {
		t.Fatalf("models %v err %v", ids, err)
	}
	if limit, _ := p.(ContextWindowProvider).ContextWindow(context.Background(), "new"); limit != 87654 {
		t.Fatalf("window %d", limit)
	}
}
