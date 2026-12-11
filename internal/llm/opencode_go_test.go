package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

var uuidV4Pattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// Wire-format tests supply an ID-only catalog, as a legacy proxy would.
// Catalog discovery and refresh are covered separately with full API metadata.
func legacyCatalogClient(client HTTPDoer) HTTPDoer {
	return doerFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/models") {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"data":[]}`))}, nil
		}
		return client.Do(req)
	})
}

func newOpenCodeGoWireFixture(cfg Config) (Provider, error) {
	cfg.HTTP = legacyCatalogClient(cfg.HTTP)
	return newOpenCodeGo(cfg)
}

func TestOpenCodeGoUsesDedicatedEndpointAndIdentity(t *testing.T) {
	client := doerFunc(func(request *http.Request) (*http.Response, error) {
		if got := request.URL.String(); got != openCodeGoBaseURL+"/chat/completions" {
			t.Errorf("URL = %q", got)
		}
		if got := request.Header.Get("Authorization"); got != "Bearer go-secret" {
			t.Errorf("authorization = %q", got)
		}
		if got := request.Header.Get("User-Agent"); got != "qcode" {
			t.Errorf("user agent = %q", got)
		}
		if got := request.Header.Get("x-opencode-session"); !uuidV4Pattern.MatchString(got) {
			t.Errorf("x-opencode-session = %q, want UUIDv4", got)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("data: [DONE]\n\n")),
		}, nil
	})
	provider, err := newOpenCodeGoWireFixture(Config{APIKey: "go-secret", HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	if provider.Name() != "opencode-go" {
		t.Fatalf("name = %q", provider.Name())
	}
	if _, err := provider.Complete(context.Background(), Request{Model: "kimi-k3"}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestOpenCodeGoThinkingUsesOnlyModelValidEncoding(t *testing.T) {
	tests := []struct {
		name, model, level, effort, thinking string
	}{
		{"deepseek effort", "deepseek-v4-flash", "max", "max", ""},
		{"deepseek v4.1 effort", "deepseek-v4.1-flash", "low", "low", ""},
		{"hy no-think", "hy4-preview", "none", "none", ""},
		{"deepseek off", "deepseek-v4-flash", "off", "", "disabled"},
		{"glm toggle", "glm-5", "on", "", "enabled"},
		{"always-on kimi effort", "kimi-k3", "max", "max", ""},
		{"unknown omits", "future-model", "max", "", ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := doerFunc(func(request *http.Request) (*http.Response, error) {
				var body map[string]json.RawMessage
				if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				var effort string
				_ = json.Unmarshal(body["reasoning_effort"], &effort)
				if effort != test.effort {
					t.Errorf("reasoning_effort = %q, want %q", effort, test.effort)
				}
				var thinking struct {
					Type string `json:"type"`
				}
				_ = json.Unmarshal(body["thinking"], &thinking)
				if thinking.Type != test.thinking {
					t.Errorf("thinking.type = %q, want %q", thinking.Type, test.thinking)
				}
				if test.effort != "" && test.thinking != "" {
					t.Fatal("test setup permits mutually exclusive fields")
				}
				return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader("data: [DONE]\n\n"))}, nil
			})
			provider, err := newOpenCodeGoWireFixture(Config{HTTP: client})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := provider.Complete(context.Background(), Request{Model: test.model, Thinking: test.level}, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOpenCodeGoReplaysReasoningContentOnToolContinuation(t *testing.T) {
	requests := 0
	client := doerFunc(func(request *http.Request) (*http.Response, error) {
		requests++
		if requests == 1 {
			var body map[string]json.RawMessage
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			var effort string
			_ = json.Unmarshal(body["reasoning_effort"], &effort)
			if effort != "high" {
				t.Errorf("reasoning_effort = %q, want high", effort)
			}
		}
		if requests == 2 {
			var body struct {
				Messages []struct {
					Role             string          `json:"role"`
					Content          json.RawMessage `json:"content"`
					ReasoningContent *string         `json:"reasoning_content"`
					ToolCalls        []any           `json:"tool_calls"`
				} `json:"messages"`
			}
			if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if len(body.Messages) != 1 || body.Messages[0].Role != "assistant" || body.Messages[0].ReasoningContent == nil || *body.Messages[0].ReasoningContent != "check first" {
				t.Fatalf("replayed messages = %#v", body.Messages)
			}
			if string(body.Messages[0].Content) != `""` {
				t.Fatalf("replayed empty content = %s, want an explicit empty string", body.Messages[0].Content)
			}
		}
		stream := "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"check first\"}}]}\n\ndata: [DONE]\n\n"
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(stream))}, nil
	})
	provider, err := newOpenCodeGoWireFixture(Config{
		HTTP: client,
		ModelMeta: &ProviderModelMeta{
			Version:  ProviderModelMetaVersion,
			Provider: "opencode-go",
			Models:   map[string]ProviderModelOptions{"deepseek-v4-flash": {Effort: []string{"low", "high"}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := provider.Complete(context.Background(), Request{Model: "deepseek-v4-flash", Thinking: "high"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.Message.Thinking != "check first" {
		t.Fatalf("thinking = %q", first.Message.Thinking)
	}
	if _, err := provider.Complete(context.Background(), Request{Model: "deepseek-v4-flash", Thinking: "high", Messages: []Message{first.Message}}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestOpenCodeGoReusesSessionIDForAllRequests(t *testing.T) {
	var sessionID string
	client := doerFunc(func(request *http.Request) (*http.Response, error) {
		got := request.Header.Get("x-opencode-session")
		if !uuidV4Pattern.MatchString(got) {
			t.Errorf("x-opencode-session = %q, want UUIDv4", got)
		}
		if sessionID == "" {
			sessionID = got
		} else if got != sessionID {
			t.Errorf("x-opencode-session = %q, want %q", got, sessionID)
		}
		body := "data: [DONE]\n\n"
		if strings.HasSuffix(request.URL.Path, "/models") {
			body = `{"data":[{"id":"kimi-k3"}]}`
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})
	provider, err := newOpenCodeGo(Config{HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Complete(context.Background(), Request{Model: "kimi-k3"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.(ModelLister).Models(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestOpenCodeGoRestoresSessionIdentity(t *testing.T) {
	first, err := newOpenCodeGo(Config{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := newOpenCodeGo(Config{})
	if err != nil {
		t.Fatal(err)
	}
	a, b := first.(*openAIProvider), second.(*openAIProvider)
	if err := b.RestoreSessionIdentity(a.SessionIdentity()); err != nil {
		t.Fatal(err)
	}
	if b.SessionIdentity() != a.SessionIdentity() {
		t.Fatal("routing identity changed")
	}
	if err := b.RestoreSessionIdentity("invalid\r\nheader"); err == nil {
		t.Fatal("invalid identity accepted")
	}
}

func TestOpenCodeGoAllowsBaseURLOverride(t *testing.T) {
	provider, err := newOpenCodeGo(Config{BaseURL: "http://go.test/custom/"})
	if err != nil {
		t.Fatal(err)
	}
	got := provider.(*openAIProvider).baseURL
	if got != "http://go.test/custom" {
		t.Fatalf("base URL = %q", got)
	}
}

func TestOpenCodeGoListsAndAcceptsResponsesModels(t *testing.T) {
	client := doerFunc(func(request *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"glm-5.2"},{"id":"gpt-5.6-luna"},{"id":"qwen3.8-max"}]}`)),
		}, nil
	})
	provider, err := newOpenCodeGo(Config{HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	models, err := provider.(ModelLister).Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(models, ",") != "glm-5.2,gpt-5.6-luna,qwen3.8-max" {
		t.Fatalf("models = %v", models)
	}
	for _, model := range []string{"gpt-5.6-luna", "grok-4.6", "muse-spark-1.2-contributor", "muse-spark-1.3-contributor"} {
		if legacyOpenCodeModelRoutes[model] != openCodeGoResponsesRoute {
			t.Errorf("route for %q = %q", model, legacyOpenCodeModelRoutes[model])
		}
		if err := provider.(ModelValidator).ValidateModel(model); err != nil {
			t.Errorf("%s validation error = %v", model, err)
		}
	}
	if err := provider.(ModelValidator).ValidateModel("glm-5.2"); err != nil {
		t.Fatalf("chat model validation error = %v", err)
	}
}

func TestOpenCodeGoUsesAnthropicMessagesForQwen(t *testing.T) {
	client := doerFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path != "/v1/messages" {
			t.Errorf("path = %q", request.URL.Path)
		}
		if request.Header.Get("x-api-key") != "go-secret" || request.Header.Get("anthropic-version") != anthropicVersion {
			t.Errorf("headers = %#v", request.Header)
		}
		var body struct {
			Model     string `json:"model"`
			MaxTokens int    `json:"max_tokens"`
			System    string `json:"system"`
			Messages  []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
			Tools []struct {
				Name        string         `json:"name"`
				InputSchema map[string]any `json:"input_schema"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body.Model != "qwen3.8-flash" || body.MaxTokens != 8192 || body.System != "system" || len(body.Messages) != 1 || body.Messages[0].Role != "user" || len(body.Tools) != 1 || body.Tools[0].Name != "read" {
			t.Fatalf("body = %#v", body)
		}
		stream := strings.Join([]string{
			`event: message_start`,
			`data: {"type":"message_start","message":{"usage":{"input_tokens":11}}}`,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tool_1","name":"read","input":{}}}`,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"."}}`,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"}"}}`,
			`event: message_delta`,
			`data: {"type":"message_delta","usage":{"output_tokens":7}}`,
		}, "\n") + "\n\n"
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(stream))}, nil
	})
	provider, err := newOpenCodeGoWireFixture(Config{BaseURL: "http://go.test/v1", APIKey: "go-secret", HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	response, err := provider.Complete(context.Background(), Request{Model: "qwen3.8-flash", Messages: []Message{{Role: "system", Content: "system"}, {Role: "user", Content: "inspect"}}, Tools: []Tool{{Name: "read", Parameters: map[string]any{"type": "object"}}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if response.Usage == nil || len(response.Message.ToolCalls) != 1 {
		t.Fatalf("response = %#v", response)
	}
	// Issue #75: a legacy input-only payload preserves uncached input while
	// complete input stays unknown (no route-specific zero guarantee).
	if uncached, ok := response.Usage.KnownUncached(); !ok || uncached != 11 {
		t.Fatalf("response = %#v", response)
	}
	if in, ok := response.Usage.KnownInput(); ok {
		t.Fatalf("complete input = %d, want unknown for input-only payload (%#v)", in, response)
	}
	if out, ok := response.Usage.KnownOutput(); !ok || out != 7 {
		t.Fatalf("response = %#v", response)
	}
	call := response.Message.ToolCalls[0]
	if call.ID != "tool_1" || call.Name != "read" || string(call.Arguments) != `{"path":"."}` {
		t.Fatalf("tool call = %#v", call)
	}
}

func TestOpenCodeGoResponsesThinkingCatalog(t *testing.T) {
	provider, err := newOpenCodeGo(Config{})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		model  string
		levels []string
	}{
		{"gpt-6.1-sol", []string{"low", "medium", "high", "xhigh", "max", "ultra"}},
		{"gpt-5.6-luna", []string{"none", "low", "medium", "high", "xhigh", "max"}},
		{"grok-4.6", []string{"minimal", "low", "medium", "high", "xhigh"}},
		{"muse-spark-1.2-contributor", []string{"minimal", "low", "medium", "high", "xhigh"}},
		{"muse-spark-1.3-contributor", []string{"minimal", "low", "medium", "high", "xhigh"}},
	}
	for _, test := range tests {
		capability := provider.(ThinkingProvider).ThinkingCapability(test.model)
		if !capability.Supported || !capability.Adjustable || capability.AlwaysOn {
			t.Errorf("%s capability = %#v", test.model, capability)
		}
		if capability.RequestFormat != ThinkingRequestResponsesReasoning || capability.ReplayFormat != ThinkingReplayReasoningDetails {
			t.Errorf("%s formats = %q/%q", test.model, capability.RequestFormat, capability.ReplayFormat)
		}
		if strings.Join(capability.Levels, ",") != strings.Join(test.levels, ",") {
			t.Errorf("%s levels = %v, want %v", test.model, capability.Levels, test.levels)
		}
	}
}

func TestOpenCodeGoRouteMatchesCompleteRouting(t *testing.T) {
	if legacyOpenCodeRoute("minimax-m3") != openCodeGoMessagesRoute {
		t.Errorf("minimax-m3 route = %q", legacyOpenCodeRoute("minimax-m3"))
	}
	if legacyOpenCodeRoute("muse-spark-1.3-contributor") != openCodeGoResponsesRoute {
		t.Errorf("muse route = %q", legacyOpenCodeRoute("muse-spark-1.3-contributor"))
	}
	if legacyOpenCodeRoute("unknown-future-model") != openCodeGoChatRoute {
		t.Errorf("unknown route = %q", legacyOpenCodeRoute("unknown-future-model"))
	}
}

func TestOpenCodeGoMissingMetadataKeepsKnownModelChoices(t *testing.T) {
	p := &openAIProvider{name: "opencode-go", baseURL: openCodeGoBaseURL, modelMeta: &ProviderModelMeta{Provider: "opencode-go", Models: map[string]ProviderModelOptions{}}}
	capability := p.ThinkingCapability("gpt-6.1-sol")
	if !containsChoice(capability.Levels, "xhigh") {
		t.Fatalf("missing xhigh: %+v", capability)
	}
}

func TestOpenCodeGoDiscoversCompletionProtocol(t *testing.T) {
	const catalog = `{"data":[
		{"id":"muse-ember-1.1-free","api":{"responses":{"base_url":"https://unused.example"}}},
		{"id":"muse-spark-1.3-contributor","api":{"chat-completions":{}}},
		{"id":"new-messages","api":{"messages":{}}},
		{"id":"multi","api":{"messages":{},"responses":{},"chat-completions":{}}},
		{"id":"translate","api":{"generate-content":{}},"modalities":{"output":["text"]}},
		{"id":"old-proxy-model"},
		{"id":"vectors","api":{"embeddings":{}},"modalities":{"output":["embedding"]}}
	]}`
	var gets int
	var path string
	client := doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "go.test" || !uuidV4Pattern.MatchString(r.Header.Get("x-opencode-session")) {
			t.Fatalf("unexpected endpoint or session on %s", r.URL)
		}
		body := ""
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			gets++
			body = catalog
		case r.Method == http.MethodPost && r.URL.Path == "/v1/"+path:
			switch path {
			case "responses":
				body = "data: {\"type\":\"response.completed\",\"response\":{\"output\":[]}}\n\n"
			case "messages":
				body = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
			default:
				body = "data: [DONE]\n\n"
			}
		default:
			t.Fatalf("unexpected request %s %s (expected protocol %q)", r.Method, r.URL, path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	p, err := newOpenCodeGo(Config{InstanceName: "work", BaseURL: "https://go.test/v1", HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ model, protocol string }{
		{"muse-ember-1.1-free", "responses"},
		{"muse-ember-1.1-free", "responses"},
		{"muse-spark-1.3-contributor", "chat/completions"},
		{"new-messages", "messages"},
		{"multi", "responses"},
		{"translate", "chat/completions"},
		{"old-proxy-model", "chat/completions"},
	} {
		path = test.protocol
		if _, err := p.Complete(context.Background(), Request{Model: test.model}, nil); err != nil {
			t.Fatal(err)
		}
		if got := ModelRouteFor(p, test.model); got != path {
			t.Errorf("route for %s = %q, want %q", test.model, got, path)
		}
	}
	if _, err := p.Complete(context.Background(), Request{Model: "vectors"}, nil); err == nil {
		t.Fatal("embedding-only model accepted")
	}
	if gets != 1 {
		t.Fatalf("catalog fetched %d times", gets)
	}
	models, err := p.(ModelLister).Models(context.Background())
	if err != nil || len(models) != 6 || gets != 2 {
		t.Fatalf("list = %v, err = %v, catalog requests = %d", models, err, gets)
	}
}

func TestOpenCodeGoCatalogRefresh(t *testing.T) {
	catalog := `{"data":[{"id":"new-model","api":{"responses":{}}}]}`
	p, err := newOpenCodeGo(Config{HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/zen/go/v1/models" {
			t.Fatalf("unexpected request %s", r.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(catalog))}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	provider := p.(*openAIProvider)
	ctx := context.Background()
	if route, err := provider.resolveOpenCodeRoute(ctx, "new-model"); route != "responses" || err != nil {
		t.Fatalf("first lookup = %q, %v", route, err)
	}
	catalog = `{"data":[{"id":"new-model","api":{"messages":{}}}]}`
	if _, err := provider.Models(ctx); err != nil || provider.ModelRoute("new-model") != "messages" {
		t.Fatalf("refreshed route = %q, %v", provider.ModelRoute("new-model"), err)
	}
	catalog = "unavailable"
	provider.routes.Store(&openCodeRoutes{models: provider.routes.Load().models})
	if route, err := provider.resolveOpenCodeRoute(ctx, "new-model"); route != "messages" || err != nil {
		t.Fatalf("lookup during outage = %q, %v", route, err)
	}
}

func TestOpenCodeGoDiscoveryFailure(t *testing.T) {
	for _, baseURL := range []string{openCodeGoBaseURL, "https://proxy.test/v1"} {
		t.Run(baseURL, func(t *testing.T) {
			attempts := 0
			p, err := newOpenCodeGo(Config{BaseURL: baseURL, HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
				attempts++
				return &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found", Body: http.NoBody}, nil
			})})
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				route, err := p.(*openAIProvider).resolveOpenCodeRoute(context.Background(), "muse-spark-1.3-contributor")
				if baseURL == openCodeGoBaseURL {
					if err == nil || !strings.Contains(err.Error(), "404 Not Found") || route != "" {
						t.Fatalf("official route = %q, err = %v", route, err)
					}
				} else if err != nil || route != "responses" || attempts != 1 {
					t.Fatalf("legacy proxy route = %q, err = %v, attempts = %d", route, err, attempts)
				}
			}
		})
	}
}
