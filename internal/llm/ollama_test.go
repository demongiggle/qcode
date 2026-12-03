package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestOllamaStreamsTextAndToolCall(t *testing.T) {
	client := doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/api/chat" {
			t.Errorf("path = %q", r.URL.Path)
		}
		body := "{\"message\":{\"role\":\"assistant\",\"thinking\":\"checking \"},\"done\":false}\n" +
			"{\"message\":{\"role\":\"assistant\",\"content\":\"hi\"},\"done\":false}\n" +
			"{\"message\":{\"role\":\"assistant\",\"tool_calls\":[{\"function\":{\"name\":\"list\",\"arguments\":{\"path\":\".\"}}}]},\"done\":true}\n"
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	provider, err := newOllama(Config{BaseURL: "http://ollama.test", HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	var streamed strings.Builder
	response, err := provider.Complete(context.Background(), Request{Model: "test", Messages: []Message{{Role: "user", Content: "hi"}}}, func(event StreamEvent) {
		fmt.Fprintf(&streamed, "%d:%s", event.Kind, event.Text)
	})
	if err != nil {
		t.Fatal(err)
	}
	if streamed.String() != "1:checking 0:hi" || response.Message.Content != "hi" || response.Message.Thinking != "checking " {
		t.Errorf("message = %#v", response.Message)
	}
	if len(response.Message.ToolCalls) != 1 || response.Message.ToolCalls[0].Name != "list" {
		t.Fatalf("calls = %#v", response.Message.ToolCalls)
	}
}

func TestOllamaSendsThinkingLevel(t *testing.T) {
	for _, test := range []struct {
		name     string
		showBody string
		level    string
		want     any
	}{
		{
			name:     "advertised effort level",
			showBody: `{"thinking":{"values":["low","medium","high"],"default":"medium"},"capabilities":["completion","thinking"]}`,
			level:    "high",
			want:     "high",
		},
		{
			name:     "advertised boolean on",
			showBody: `{"thinking":{"values":[false,true],"default":true},"capabilities":["completion","thinking"]}`,
			level:    "on",
			want:     true,
		},
		{
			name:     "advertised boolean off",
			showBody: `{"thinking":{"values":[false,true],"default":true},"capabilities":["completion","thinking"]}`,
			level:    "off",
			want:     false,
		},
		{
			name:     "capability-only fallback on",
			showBody: `{"capabilities":["completion","thinking"]}`,
			level:    "on",
			want:     true,
		},
		{
			name:     "capability-only fallback off",
			showBody: `{"capabilities":["completion","thinking"]}`,
			level:    "off",
			want:     false,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := doerFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/api/show" {
					return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(test.showBody))}, nil
				}
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Fatal(err)
				}
				if got := payload["think"]; got != test.want {
					t.Errorf("think = %#v, want %#v", got, test.want)
				}
				body := `{"message":{"role":"assistant","content":"ok"},"done":true}` + "\n"
				return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			provider, err := newOllama(Config{BaseURL: "http://ollama.test", HTTP: client})
			if err != nil {
				t.Fatal(err)
			}
			provider.(ModelMetadataProvider).RefreshModelMetadata(context.Background(), "ornith-1.5:122b")
			if _, err := provider.Complete(context.Background(), Request{Model: "ornith-1.5:122b", Thinking: test.level}, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOllamaOmitsThinkingByDefault(t *testing.T) {
	client := doerFunc(func(r *http.Request) (*http.Response, error) {
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if _, ok := payload["think"]; ok {
			t.Fatalf("think = %#v, want omitted", payload["think"])
		}
		body := `{"message":{"role":"assistant","content":"ok"},"done":true}` + "\n"
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	provider, err := newOllama(Config{BaseURL: "http://ollama.test", HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Complete(context.Background(), Request{Model: "qwen3:8b"}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestOllamaSendsThinkingAndNamedToolResult(t *testing.T) {
	client := doerFunc(func(r *http.Request) (*http.Response, error) {
		var payload struct {
			Messages []map[string]any `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if len(payload.Messages) != 2 {
			t.Fatalf("messages = %#v", payload.Messages)
		}
		assistant := payload.Messages[0]
		if assistant["role"] != "assistant" || assistant["thinking"] != "checking" || assistant["tool_calls"] == nil {
			t.Errorf("assistant message = %#v", assistant)
		}
		tool := payload.Messages[1]
		if tool["role"] != "tool" || tool["tool_name"] != "list" || tool["content"] != "files" {
			t.Errorf("tool message = %#v", tool)
		}
		body := `{"message":{"role":"assistant","content":"done"},"done":true}` + "\n"
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	provider, err := newOllama(Config{BaseURL: "http://ollama.test", HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	request := Request{Model: "test", Messages: []Message{
		{Role: "assistant", Thinking: "checking", ToolCalls: []ToolCall{{Name: "list", Arguments: json.RawMessage(`{"path":"."}`)}}},
		{Role: "tool", Name: "list", Content: "files"},
	}}
	if _, err := provider.Complete(context.Background(), request, nil); err != nil {
		t.Fatal(err)
	}
}

func TestOllamaSendsImageData(t *testing.T) {
	client := doerFunc(func(r *http.Request) (*http.Response, error) {
		var payload struct {
			Messages []struct {
				Images []string `json:"images"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if len(payload.Messages) != 1 || len(payload.Messages[0].Images) != 1 || payload.Messages[0].Images[0] != "AQID" {
			t.Fatalf("messages = %#v", payload.Messages)
		}
		body := `{"message":{"role":"assistant","content":"seen"},"done":true}` + "\n"
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	provider, err := newOllama(Config{BaseURL: "http://ollama.test", HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	request := Request{Model: "vision", Messages: []Message{{
		Role: "user", Content: "describe", Images: []Image{{MediaType: "image/png", Data: []byte{1, 2, 3}}},
	}}}
	if _, err := provider.Complete(context.Background(), request, nil); err != nil {
		t.Fatal(err)
	}
}

func TestOllamaListsLocalModels(t *testing.T) {
	client := doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/tags" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		body := `{"models":[{"name":"qwen3:8b","capabilities":["completion","thinking"]},{"name":"coder:latest","capabilities":["completion"]}]}`
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	provider, err := newOllama(Config{BaseURL: "http://ollama.test", HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	models, err := provider.(ModelLister).Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(models, ",") != "qwen3:8b,coder:latest" {
		t.Fatalf("models = %v", models)
	}
	capability := provider.(ThinkingProvider).ThinkingCapability("qwen3:8b")
	if !capability.Adjustable || strings.Join(capability.Levels, ",") != "off,on" || capability.Default != "on" {
		t.Fatalf("qwen3 thinking capability = %#v", capability)
	}
	if got := provider.(ThinkingProvider).ThinkingCapability("coder:latest"); got.Supported {
		t.Fatalf("coder thinking capability = %#v", got)
	}
}

func TestOllamaDiscoversThinkingCapabilityFromShow(t *testing.T) {
	client := doerFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/tags":
			body := `{"models":[{"name":"custom-reasoner"}]}`
			return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		case "/api/show":
			body := `{"capabilities":["completion","thinking"]}`
			return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			return &http.Response{StatusCode: 404, Status: "404 Not Found", Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}"))}, nil
		}
	})
	provider, err := newOllama(Config{BaseURL: "http://ollama.test", HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.(ModelLister).Models(context.Background()); err != nil {
		t.Fatal(err)
	}
	capability := provider.(ThinkingProvider).ThinkingCapability("custom-reasoner")
	if !capability.Supported || !capability.Adjustable || strings.Join(capability.Levels, ",") != "off,on" {
		t.Fatalf("custom thinking capability = %#v", capability)
	}
}

func TestOllamaRefreshModelMetadataReadsAdvertisedThinkingValues(t *testing.T) {
	showCalls := 0
	client := doerFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/tags":
			body := `{"models":[
				{"name":"ornith-1.5:122b","capabilities":["tools","thinking","completion"]},
				{"name":"effort-model:120b","capabilities":["completion","tools","thinking"]},
				{"name":"toggle-model:26b","capabilities":["completion","thinking"]}
			]}`
			return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		case "/api/show":
			showCalls++
			var req struct {
				Model string `json:"model"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			var body string
			switch req.Model {
			case "ornith-1.5:122b":
				body = `{"capabilities":["tools","thinking","completion"]}`
			case "effort-model:120b":
				body = `{"thinking":{"values":["low","medium","high"],"default":"medium"},"capabilities":["completion","tools","thinking"]}`
			case "toggle-model:26b":
				body = `{"thinking":{"values":[false,true],"default":true},"capabilities":["completion","thinking"]}`
			default:
				t.Fatalf("unexpected model %q", req.Model)
			}
			return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		default:
			t.Fatalf("unexpected path %q", r.URL.Path)
			return nil, nil
		}
	})
	provider, err := newOllama(Config{BaseURL: "http://ollama.test", HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.(ModelLister).Models(context.Background()); err != nil {
		t.Fatal(err)
	}
	if showCalls != 0 {
		t.Fatalf("Models() made %d /api/show calls when /api/tags had capabilities, want 0", showCalls)
	}

	meta := provider.(ModelMetadataProvider)
	thinking := provider.(ThinkingProvider)

	meta.RefreshModelMetadata(context.Background(), "effort-model:120b")
	effortCap := thinking.ThinkingCapability("effort-model:120b")
	if !effortCap.Adjustable || strings.Join(effortCap.Levels, ",") != "low,medium,high" || effortCap.Default != "medium" {
		t.Fatalf("effort-model capability = %#v", effortCap)
	}

	meta.RefreshModelMetadata(context.Background(), "toggle-model:26b")
	toggleCap := thinking.ThinkingCapability("toggle-model:26b")
	if !toggleCap.Adjustable || strings.Join(toggleCap.Levels, ",") != "off,on" || toggleCap.Default != "on" {
		t.Fatalf("toggle-model capability = %#v", toggleCap)
	}

	meta.RefreshModelMetadata(context.Background(), "ornith-1.5:122b")
	ornithCap := thinking.ThinkingCapability("ornith-1.5:122b")
	if !ornithCap.Adjustable || strings.Join(ornithCap.Levels, ",") != "off,on" || ornithCap.Default != "on" {
		t.Fatalf("ornith capability = %#v", ornithCap)
	}

	// Second refresh is cached and does not re-query /api/show.
	meta.RefreshModelMetadata(context.Background(), "ornith-1.5:122b")
	if showCalls != 3 {
		t.Fatalf("showCalls = %d, want 3", showCalls)
	}
}
