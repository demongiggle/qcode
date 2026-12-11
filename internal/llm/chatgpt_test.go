package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"qcode/internal/chatgptoauth"
)

func writeChatGPTOAuth(t *testing.T, tok chatgptoauth.Tokens) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "chatgpt-oauth.json")
	if tok.ClientID == "" {
		tok.ClientID = "oaiapp_test123"
	}
	if tok.ExtAgentHostID == "" {
		tok.ExtAgentHostID = "urn:uuid:host-test"
	}
	if tok.ExpiresAt == 0 && tok.ExpiresIn == 0 && tok.SavedAt == "" {
		tok.ExpiresAt = time.Now().Add(time.Hour).Unix()
	}
	if err := chatgptoauth.Save(path, tok); err != nil {
		t.Fatal(err)
	}
	return path
}

func responsesStream(text string) string {
	return strings.Join([]string{
		`data: {"type":"response.output_text.delta","delta":"` + text + `"}`,
		`data: {"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"` + text + `"}]}]}}`,
	}, "\n") + "\n\n"
}

func TestChatGPTCompleteSendsCodexContract(t *testing.T) {
	path := writeChatGPTOAuth(t, chatgptoauth.Tokens{AccessToken: "test-access", RefreshToken: "test-refresh", AccountID: "acct-1"})
	var gotAuth, gotAccount, gotSessionID, gotTurnState, gotURL string
	var body map[string]any
	client := doerFunc(func(r *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(r.URL.Path, "/responses") {
			t.Errorf("path = %q", r.URL.Path)
		}
		gotAuth = r.Header.Get("Authorization")
		gotAccount = r.Header.Get("ChatGPT-Account-Id")
		gotSessionID = r.Header.Get("session-id")
		gotTurnState = r.Header.Get("x-codex-turn-state")
		gotURL = r.URL.String()
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(responsesStream("hi")))}, nil
	})
	provider, err := newChatGPT(Config{HTTP: client, ChatGPTOAuthPath: path})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := provider.Complete(context.Background(), Request{
		Model:    "gpt-5.6-codex",
		Messages: []Message{{Role: "system", Content: "be brief"}, {Role: "user", Content: "hello"}},
	}, func(StreamEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer test-access" {
		t.Fatalf("auth header = %q, want Bearer test-access", gotAuth)
	}
	// SIWC route (api.openai.com/v1) must not send legacy Codex headers.
	if gotAccount != "" || gotSessionID != "" || gotTurnState != "" {
		t.Fatalf("legacy headers must be empty on SIWC route: account=%q session-id=%q turn-state=%q", gotAccount, gotSessionID, gotTurnState)
	}
	if !strings.HasPrefix(gotURL, "https://api.openai.com/v1/responses") {
		t.Fatalf("url = %q, want SIWC https://api.openai.com/v1/responses", gotURL)
	}
	if body["store"] != false || body["stream"] != true {
		t.Fatalf("codex contract body = %v", body)
	}
	items := body["input"].([]any)
	initial := items[0].(map[string]any)
	if initial["role"] != "developer" || initial["content"].([]any)[0].(map[string]any)["text"] != "be brief" {
		t.Fatalf("missing durable instructions: %v", initial)
	}
	input, _ := json.Marshal(body["input"])
	if strings.Contains(string(input), `"system"`) {
		t.Fatalf("system role leaked into input: %s", input)
	}
	if resp.Message.Content != "hi" {
		t.Fatalf("content = %q", resp.Message.Content)
	}
}

func TestChatGPTCompleteLegacyBaseURLKeepsAccountAndSessionHeaders(t *testing.T) {
	path := writeChatGPTOAuth(t, chatgptoauth.Tokens{AccessToken: "test-access", RefreshToken: "test-refresh", AccountID: "acct-1"})
	var gotHeaders []http.Header
	client := doerFunc(func(r *http.Request) (*http.Response, error) {
		gotHeaders = append(gotHeaders, r.Header.Clone())
		respHeader := make(http.Header)
		if len(gotHeaders) == 1 {
			respHeader.Set("x-codex-turn-state", "turn-state-1")
		}
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: respHeader, Body: io.NopCloser(strings.NewReader(responsesStream("hi")))}, nil
	})
	provider, err := newChatGPT(Config{HTTP: client, ChatGPTOAuthPath: path, BaseURL: "https://chatgpt.com/backend-api/codex"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := provider.Complete(context.Background(), Request{
			Model:    "gpt-5.6-codex",
			Messages: []Message{{Role: "user", Content: "hello"}},
		}, func(StreamEvent) {}); err != nil {
			t.Fatal(err)
		}
	}
	if len(gotHeaders) != 2 {
		t.Fatalf("requests = %d, want 2", len(gotHeaders))
	}
	if gotHeaders[0].Get("ChatGPT-Account-Id") != "acct-1" {
		t.Fatalf("legacy account header = %q, want acct-1", gotHeaders[0].Get("ChatGPT-Account-Id"))
	}
	firstSession := gotHeaders[0].Get("session-id")
	secondSession := gotHeaders[1].Get("session-id")
	if !IsValidCacheSessionID(firstSession) || firstSession != secondSession {
		t.Fatalf("legacy session-id must be a stable UUID across turns: %q vs %q", firstSession, secondSession)
	}
	if gotHeaders[0].Get("x-codex-turn-state") != "" {
		t.Fatalf("first legacy request should not have turn state: %q", gotHeaders[0].Get("x-codex-turn-state"))
	}
	if gotHeaders[1].Get("x-codex-turn-state") != "turn-state-1" {
		t.Fatalf("second legacy request turn state = %q, want turn-state-1", gotHeaders[1].Get("x-codex-turn-state"))
	}
	// When PromptCacheKey is supplied on the legacy route, it is forwarded as session-id.
	if _, err := provider.Complete(context.Background(), Request{
		Model:     "gpt-5.6-codex",
		Messages:  []Message{{Role: "user", Content: "hello"}},
		Responses: &ResponsesOptions{PromptCacheKey: "explicit-session-key"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if got := gotHeaders[2].Get("session-id"); got != "explicit-session-key" {
		t.Fatalf("legacy explicit session-id = %q, want explicit-session-key", got)
	}
}

func TestChatGPTCompleteRefreshesOnceOn401(t *testing.T) {
	path := writeChatGPTOAuth(t, chatgptoauth.Tokens{AccessToken: "old-access", RefreshToken: "shared-refresh", AccountID: "acct-1"})
	var auths []string
	client := doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "auth.openai.com" {
			return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header),
				Body: io.NopCloser(strings.NewReader(`{"access_token":"new-access","refresh_token":"new-refresh","expires_in":3600,"account_id":"acct-1"}`))}, nil
		}
		auths = append(auths, r.Header.Get("Authorization"))
		if len(auths) == 1 {
			return &http.Response{StatusCode: 401, Status: "401 Unauthorized", Header: make(http.Header),
				Body: io.NopCloser(strings.NewReader("unauthorized"))}, nil
		}
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(responsesStream("ok")))}, nil
	})
	provider, err := newChatGPT(Config{HTTP: client, ChatGPTOAuthPath: path})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := provider.Complete(context.Background(), Request{Model: "gpt-5.6-codex", Messages: []Message{{Role: "user", Content: "hi"}}}, func(StreamEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Message.Content != "ok" {
		t.Fatalf("content = %q", resp.Message.Content)
	}
	if len(auths) != 2 || auths[0] != "Bearer old-access" || auths[1] != "Bearer new-access" {
		t.Fatalf("auth sequence = %v", auths)
	}
}

func TestChatGPTTemporaryFailureRetriesSameRequest(t *testing.T) {
	path := writeChatGPTOAuth(t, chatgptoauth.Tokens{AccessToken: "test-access", RefreshToken: "test-refresh"})
	var bodies []string
	client := doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != chatGPTBaseURL+"/responses" || r.Header.Get("Authorization") != "Bearer test-access" {
			t.Fatal("availability retry changed the route or credentials")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		bodies = append(bodies, string(body))
		if len(bodies) == 1 {
			return &http.Response{StatusCode: 503, Header: http.Header{"Retry-After": {"0"}},
				Body: io.NopCloser(strings.NewReader(`{"error":{"code":"subscription_sharing_usage_unavailable"}}`))}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(responsesStream("ok")))}, nil
	})
	p, err := newChatGPT(Config{ChatGPTOAuthPath: path, HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := p.Complete(context.Background(), Request{Model: "gpt-6.2-sol", Responses: &ResponsesOptions{
		PromptCacheKey: "stable",
	}, Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil || resp.Message.Content != "ok" || len(bodies) != 2 || bodies[0] != bodies[1] {
		t.Fatalf("unexpected retry: calls=%d, response=%q, err=%v", len(bodies), resp.Message.Content, err)
	}
}

func TestChatGPTModelsDecodesCodexCatalog(t *testing.T) {
	path := writeChatGPTOAuth(t, chatgptoauth.Tokens{AccessToken: "a", RefreshToken: "r", AccountID: "acct-1"})
	client := doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer a" {
			t.Errorf("auth header = %q", r.Header.Get("Authorization"))
		}
		if got := r.Header.Get("ChatGPT-Account-Id"); got != "" {
			t.Errorf("ChatGPT-Account-Id must be empty on SIWC route, got %q", got)
		}
		if got := r.URL.Query().Get("client_version"); got != "" {
			t.Errorf("client_version must be empty on SIWC route, got %q in %q", got, r.URL.String())
		}
		if !strings.HasPrefix(r.URL.String(), "https://api.openai.com/v1/models") {
			t.Errorf("url = %q, want SIWC https://api.openai.com/v1/models", r.URL.String())
		}
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(`{"models":[{"slug":"gpt-5.6-codex","context_window":123456,"visibility":"list"},{"slug":"gpt-5.5-codex","visibility":"list"}]}`))}, nil
	})
	provider, err := newChatGPT(Config{HTTP: client, ChatGPTOAuthPath: path})
	if err != nil {
		t.Fatal(err)
	}
	lister, ok := provider.(ModelLister)
	if !ok {
		t.Fatal("chatgpt provider should list models")
	}
	models, err := lister.Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if limit, err := provider.(ContextWindowProvider).ContextWindow(context.Background(), "gpt-5.6-codex"); err != nil || limit != 123456 {
		t.Fatalf("catalog window = %d, %v", limit, err)
	}
	if len(models) != 2 || models[0] != "gpt-5.6-codex" || models[1] != "gpt-5.5-codex" {
		t.Fatalf("models = %v", models)
	}
}

func TestChatGPTModelsFiltersVisibility(t *testing.T) {
	models, err := decodeChatGPTModels([]byte(`{"models":[{"slug":"gpt-5.6-codex","visibility":"list"},{"slug":"hidden","visibility":"internal"},{"slug":"legacy-no-visibility"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0] != "gpt-5.6-codex" || models[1] != "legacy-no-visibility" {
		t.Fatalf("models = %v", models)
	}
}

func TestChatGPTModelsLegacyBaseURLKeepsClientVersion(t *testing.T) {
	path := writeChatGPTOAuth(t, chatgptoauth.Tokens{AccessToken: "a", RefreshToken: "r", AccountID: "acct-1"})
	client := doerFunc(func(r *http.Request) (*http.Response, error) {
		if got := r.URL.Query().Get("client_version"); got == "" {
			t.Errorf("client_version query missing in %q", r.URL.String())
		}
		if got := r.Header.Get("ChatGPT-Account-Id"); got != "acct-1" {
			t.Errorf("legacy account header = %q", got)
		}
		return &http.Response{StatusCode: 200, Status: "200 OK", Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(`{"models":[{"slug":"gpt-5.6-codex"}]}`))}, nil
	})
	provider, err := newChatGPT(Config{HTTP: client, ChatGPTOAuthPath: path, BaseURL: "https://chatgpt.com/backend-api/codex"})
	if err != nil {
		t.Fatal(err)
	}
	models, err := provider.(ModelLister).Models(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0] != "gpt-5.6-codex" {
		t.Fatalf("models = %v", models)
	}
}

func TestChatGPTAnnotatesAccessEnforcement(t *testing.T) {
	err := annotateChatGPTAuthError(fmt.Errorf(`provider returned 401 Unauthorized: {"error": {"message": "Unauthorized", "type": "rejected_by_access_enforcement", "code": "no_matching_rule"}}`))
	if err == nil || !strings.Contains(err.Error(), "no_matching_rule") || !strings.Contains(err.Error(), "api.openai.com/v1") {
		t.Fatalf("err = %v", err)
	}
}

func TestChatGPTDecodeLegacyFallback(t *testing.T) {
	models, err := decodeChatGPTModels([]byte(`{"data":[{"id":"gpt-5.6-codex"}]}`))
	if err != nil || len(models) != 1 || models[0] != "gpt-5.6-codex" {
		t.Fatalf("models = %v err = %v", models, err)
	}
}

func TestChatGPTRequiresLogin(t *testing.T) {
	provider, err := newChatGPT(Config{HTTP: doerFunc(func(r *http.Request) (*http.Response, error) {
		t.Error("no HTTP expected without credentials")
		return nil, nil
	}), ChatGPTOAuthPath: filepath.Join(t.TempDir(), "missing.json")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Complete(context.Background(), Request{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}, func(StreamEvent) {}); err == nil {
		t.Fatal("expected login error")
	} else if !strings.Contains(err.Error(), "qcode setup") {
		t.Fatalf("err = %v", err)
	}
}
