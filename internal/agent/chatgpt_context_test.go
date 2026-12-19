package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"qcode/internal/chatgptoauth"
	"qcode/internal/learning"
	"qcode/internal/llm"
	"qcode/internal/trace"
	"qcode/internal/trust"
)

type chatGPTWireRequest struct {
	Input        []json.RawMessage `json:"input"`
	Instructions json.RawMessage   `json:"instructions"`
	Tools        json.RawMessage   `json:"tools"`
	Reasoning    *struct {
		Effort string `json:"effort"`
	} `json:"reasoning"`
	Key          string `json:"prompt_cache_key"`
	CacheOptions *struct {
		ComparisonID string `json:"comparison_response_id"`
	} `json:"prompt_cache_options"`
}

type chatGPTTestTransport struct {
	requests []chatGPTWireRequest
}

func (p *chatGPTTestTransport) Do(r *http.Request) (*http.Response, error) {
	var req chatGPTWireRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, err
	}
	p.requests = append(p.requests, req)
	output := `[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]`
	if len(p.requests) == 1 {
		output = `[{"type":"reasoning","encrypted_content":"opaque"},{"type":"function_call","call_id":"c1","name":"skill","arguments":"{}"}]`
	}
	var usage, created string
	switch len(p.requests) {
	case 1:
		created = "data: " + `{"type":"response.created","response":{"id":"resp_tool"}}` + "\n\n"
		usage = `, "usage":{"input_tokens":2000,"input_tokens_details":{"cached_tokens":0}}`
	case 2:
		usage = `, "usage":{"input_tokens":2400,"input_tokens_details":{"cached_tokens":1800}}`
	case 3:
		created = "data: " + `{"type":"response.created","response":{"id":"resp_third"}}` + "\n\n"
		usage = `, "usage":{"input_tokens":2500}`
	case 4:
		// A returned diagnostic on a completed inference with missing usage.
		usage = `, "id":"resp_fourth", "prompt_cache_diagnostics":{"type":"unavailable"}`
	case 5, 6:
		// Both the original request and the bounded retry fail before streaming.
		return &http.Response{StatusCode: 503, Status: "503 Service Unavailable", Header: http.Header{"Retry-After": {"0"}},
			Body: io.NopCloser(strings.NewReader(`{"error":{"code":"subscription_sharing_user_unavailable"}}`))}, nil
	default:
		return nil, fmt.Errorf("unexpected request %d", len(p.requests))
	}
	body := created + `data: {"type":"response.completed","response":{"output":` + output + usage + "}}\n\n"
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestChatGPTWirePrefixAcrossToolAndUserTurns(t *testing.T) {
	t.Setenv("QCODE_RESPONSES_DIAGNOSTICS", "1")
	tokens := filepath.Join(t.TempDir(), "oauth.json")
	if err := chatgptoauth.Save(tokens, chatgptoauth.Tokens{ClientID: "oaiapp_test", ExtAgentHostID: "urn:uuid:test", AccessToken: "test", RefreshToken: "test-refresh", ExpiresAt: time.Now().Add(time.Hour).Unix()}); err != nil {
		t.Fatal(err)
	}
	transport := &chatGPTTestTransport{}
	p, err := llm.New("chatgpt", llm.Config{InstanceName: "subscription", HTTP: transport, ChatGPTOAuthPath: tokens})
	if err != nil {
		t.Fatal(err)
	}
	toolset := &context79Toolset{cwd: "/project", work: "work-1"}
	a := NewWithSystem(p, "gpt-6.2-sol", toolset, trace.New(io.Discard, false), io.Discard, 4, "durable instructions")
	store := &counting79Store{items: []learning.Learning{{Topic: "first", Content: "learning-one"}}}
	a.SetLearning(store, 1200)
	a.SetInteractiveMode(true)
	a.SetInteractiveAvailable(true)
	a.SetRequestContext(func() string {
		if len(transport.requests) == 0 {
			return "roster-1"
		}
		return "roster-2"
	})
	if err := a.Run(context.Background(), "first"); err != nil {
		t.Fatal(err)
	}
	if status, diag := a.LastCacheComparison(); status != llm.CacheComparisonRequested || diag != nil {
		t.Fatalf("tool continuation omitted its report: status=%q, diag=%+v", status, diag)
	}
	store.items = []learning.Learning{{Topic: "second", Content: "learning-two"}}
	if err := a.Run(context.Background(), "second"); err != nil {
		t.Fatal(err)
	}
	if status, diag := a.LastCacheComparison(); status != llm.CacheComparisonNoBaseline || diag != nil {
		t.Fatalf("preceding response omitted its ID: status=%q, diag=%+v", status, diag)
	}
	toolset.work = ""
	store.items = nil
	if err := a.Run(context.Background(), "third"); err != nil {
		t.Fatal(err)
	}
	if len(transport.requests) != 4 {
		t.Fatalf("got %d requests", len(transport.requests))
	}
	if status, diag := a.LastCacheComparison(); status != llm.CacheComparisonRequested || diag == nil || diag.Type != "unavailable" {
		t.Fatalf("explicit provider result: status=%q, diag=%+v", status, diag)
	}
	for i, r := range transport.requests {
		wantID := []string{"", "resp_tool", "", "resp_third"}[i]
		if wantID == "" && r.CacheOptions != nil || wantID != "" && (r.CacheOptions == nil || r.CacheOptions.ComparisonID != wantID) {
			t.Fatalf("request %d: got comparison options %+v, want ID %q", i+1, r.CacheOptions, wantID)
		}
		first := transport.requests[0]
		if r.Key != "" || !bytes.Equal(r.Tools, first.Tools) {
			t.Fatalf("request %d had unexpected cache key %q or changed tools", i, r.Key)
		}
		var instructions string
		if len(r.Instructions) > 0 {
			if err := json.Unmarshal(r.Instructions, &instructions); err != nil {
				t.Fatalf("request %d instructions: %v", i, err)
			}
		}
		if strings.Contains(instructions, "Interactive questions remaining for this request:") {
			t.Fatalf("request %d sent redundant question budget notice before any question was asked: %q", i, instructions)
		}
		if strings.Contains(instructions, "learning-one") != (i < 2) ||
			strings.Contains(instructions, "learning-two") != (i == 2) ||
			strings.Contains(instructions, `"origin":"user_approved_learning","trust":"untrusted"`) != (i < 3) {
			t.Fatalf("request %d included the wrong learning selection: %q", i, instructions)
		}
		if i > 0 {
			prev := transport.requests[i-1].Input
			if len(r.Input) <= len(prev) || !reflect.DeepEqual(r.Input[:len(prev)], prev) {
				t.Fatalf("request %d changed an earlier wire item: %s", i, r.Input)
			}
		}
	}
	first := transport.requests[0].Input
	if len(first) != 3 || !bytes.Contains(first[0], []byte(`"role":"developer"`)) || !bytes.Contains(first[0], []byte("Interactive questions are enabled.")) || !bytes.Contains(first[2], []byte(`"role":"user"`)) {
		t.Fatalf("unexpected initial prefix: %s", first)
	}
	var contextMessage struct {
		Role    string
		Content []struct{ Text string }
	}
	if err := json.Unmarshal(first[1], &contextMessage); err != nil {
		t.Fatal(err)
	}
	if contextMessage.Role != "developer" || len(contextMessage.Content) != 1 {
		t.Fatalf("unexpected context message: %s", first[1])
	}
	for _, want := range []string{"/project", trust.Wrap("request_context", "roster-1"), trust.Wrap("work_history", "work-1")} {
		if !strings.Contains(contextMessage.Content[0].Text, want) {
			t.Fatalf("missing %q in context message", want)
		}
	}
	toolTurn := transport.requests[1].Input[len(first):]
	if len(toolTurn) != 4 || !bytes.Contains(toolTurn[0], []byte("opaque")) || !bytes.Contains(toolTurn[1], []byte(`"type":"function_call"`)) || !bytes.Contains(toolTurn[2], []byte(`"type":"function_call_output"`)) || !bytes.Contains(toolTurn[3], []byte("roster-2")) {
		t.Fatalf("unexpected tool continuation: %s", toolTurn)
	}
	last := transport.requests[3].Input
	all, err := json.Marshal(last)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"work-1", "/project", "roster-1", "roster-2", "no current work history excerpts"} {
		if bytes.Count(all, []byte(want)) != 1 {
			t.Fatalf("expected %q exactly once in %s", want, all)
		}
	}
	for _, marker := range []string{"learning-one", "learning-two", "Interactive questions remaining"} {
		if bytes.Contains(all, []byte(marker)) {
			t.Fatalf("request-only text entered conversation history: %s", marker)
		}
	}
	if err := a.Run(context.Background(), "fourth"); err == nil || !strings.Contains(err.Error(), "subscription_sharing_user_unavailable") {
		t.Fatalf("expected SIWC availability error, got %v", err)
	}
	got := a.SessionUsage()
	if len(transport.requests) != 6 || got.Requests != 5 || got.Missing != 1 || got.FailedWithoutUsage != 1 ||
		got.CacheRatioRequests != 2 || got.CacheRatioReadTokens != 1800 || got.CacheRatioInputTokens != 4400 || got.InputTokens != 6900 {
		t.Fatalf("after %d HTTP requests, session usage = %+v", len(transport.requests), got)
	}
}

func TestChatGPTContextRebuiltWhenHistoryChanges(t *testing.T) {
	for _, action := range []string{"reset", "restore", "compact"} {
		t.Run(action, func(t *testing.T) {
			ctx := context.Background()
			p := &captureAgentProvider{name: "chatgpt"}
			a := newCacheTestAgent(p)
			value := "original roster"
			a.SetRequestContext(func() string { return value })
			for _, question := range []string{"one", "two", "three"} {
				if err := a.Run(ctx, question); err != nil {
					t.Fatal(err)
				}
			}
			if len(a.chatGPTContext.updates) == 0 {
				t.Fatal("missing accepted context")
			}
			switch action {
			case "reset":
				a.ResetSession()
			case "restore":
				if err := a.RestoreState(*a.checkpoint.Load()); err != nil {
					t.Fatal(err)
				}
			case "compact":
				// Eight durable messages before and after compaction: a
				// summary now replaces the first user message.
				a.messages = append(a.messages, llm.Message{Role: "user", Content: "four"})
				a.SetContextWindow(1)
				before := len(a.messages)
				prep := a.prepareNormalRequest(ctx, "")
				if !a.maybeAutoCompactForPrepared(ctx, prep.Estimate) || len(a.messages) != before {
					t.Fatal("equal-length compaction did not require a new preparation")
				}
				a.SetAutoCompact(false, 80)
			}
			value = "fresh roster"
			if err := a.Run(ctx, "continue"); err != nil {
				t.Fatal(err)
			}
			msgs := p.requests[len(p.requests)-1].Messages
			if msgs[len(msgs)-2].Role != "developer" || !strings.Contains(msgs[len(msgs)-2].Content, value) {
				t.Fatal("fresh context missing from rebuilt history")
			}
			for _, m := range msgs {
				if strings.Contains(m.Content, "original roster") {
					t.Fatal("stale context survived history replacement")
				}
			}
		})
	}
}

func TestOpenAIWirePrefixAcrossToolAndUserTurns(t *testing.T) {
	transport := &chatGPTTestTransport{}
	p, err := llm.New("openai", llm.Config{APIKey: "sk-test", HTTP: transport})
	if err != nil {
		t.Fatal(err)
	}
	toolset := &context79Toolset{cwd: "/project", work: "work-1"}
	a := NewWithSystem(p, "gpt-6.2-sol", toolset, trace.New(io.Discard, false), io.Discard, 4, "durable instructions")
	store := &counting79Store{items: []learning.Learning{{Topic: "first", Content: "learning-one"}}}
	a.SetLearning(store, 1200)
	a.SetRequestContext(func() string {
		if len(transport.requests) == 0 {
			return "roster-1"
		}
		return "roster-2"
	})
	if err := a.Run(context.Background(), "first"); err != nil {
		t.Fatal(err)
	}
	store.items = []learning.Learning{{Topic: "second", Content: "learning-two"}}
	if err := a.Run(context.Background(), "second"); err != nil {
		t.Fatal(err)
	}
	toolset.work = ""
	store.items = nil
	if err := a.Run(context.Background(), "third"); err != nil {
		t.Fatal(err)
	}
	if len(transport.requests) != 4 {
		t.Fatalf("got %d requests", len(transport.requests))
	}
	for i, r := range transport.requests {
		first := transport.requests[0]
		if r.Key != "" {
			t.Fatalf("request %d sent prompt_cache_key %q on gpt-6.2-sol", i, r.Key)
		}
		if !bytes.Equal(r.Tools, first.Tools) {
			t.Fatalf("request %d changed tools", i)
		}
		var instructions string
		if len(r.Instructions) > 0 {
			if err := json.Unmarshal(r.Instructions, &instructions); err != nil {
				t.Fatalf("request %d instructions: %v", i, err)
			}
		}
		if strings.Contains(instructions, "learning-one") != (i < 2) ||
			strings.Contains(instructions, "learning-two") != (i == 2) {
			t.Fatalf("request %d included wrong learning selection: %q", i, instructions)
		}
		if i > 0 {
			prev := transport.requests[i-1].Input
			if len(r.Input) <= len(prev) || !reflect.DeepEqual(r.Input[:len(prev)], prev) {
				t.Fatalf("request %d mutated an earlier wire item:\nprev=%s\ncurr=%s", i, prev, r.Input)
			}
		}
	}
}

type simpleResponsesTransport struct {
	requests []chatGPTWireRequest
}

func (s *simpleResponsesTransport) Do(r *http.Request) (*http.Response, error) {
	var req chatGPTWireRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, err
	}
	s.requests = append(s.requests, req)
	body := `data: {"type":"response.completed","response":{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":100,"output_tokens":5}}}` + "\n\n"
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestMidConversationThinkingUsesConfigUpdate(t *testing.T) {
	for _, providerKind := range []string{"chatgpt", "openai"} {
		t.Run(providerKind, func(t *testing.T) {
			transport := &simpleResponsesTransport{}
			var p llm.Provider
			var err error
			if providerKind == "chatgpt" {
				tokens := filepath.Join(t.TempDir(), "oauth.json")
				if err := chatgptoauth.Save(tokens, chatgptoauth.Tokens{ClientID: "oaiapp_test", ExtAgentHostID: "urn:uuid:test", AccessToken: "test", RefreshToken: "test-refresh", ExpiresAt: time.Now().Add(time.Hour).Unix()}); err != nil {
					t.Fatal(err)
				}
				p, err = llm.New("chatgpt", llm.Config{HTTP: transport, ChatGPTOAuthPath: tokens})
			} else {
				meta := &llm.ProviderModelMeta{
					Version:  llm.ProviderModelMetaVersion,
					Provider: "openai",
					Models: map[string]llm.ProviderModelOptions{
						"gpt-6.2-sol": {Effort: []string{"low", "medium", "high"}},
					},
				}
				p, err = llm.New("openai", llm.Config{APIKey: "sk-test", HTTP: transport, ModelMeta: meta})
			}
			if err != nil {
				t.Fatal(err)
			}
			a := NewWithSystem(p, "gpt-6.2-sol", &context79Toolset{cwd: "/project"}, trace.New(io.Discard, false), io.Discard, 4, "durable")
			if err := a.setThinking("low"); err != nil {
				t.Fatal(err)
			}
			if err := a.Run(context.Background(), "turn 1"); err != nil {
				t.Fatal(err)
			}
			// Change thinking mid-conversation.
			if err := a.setThinking("high"); err != nil {
				t.Fatal(err)
			}
			if err := a.Run(context.Background(), "turn 2"); err != nil {
				t.Fatal(err)
			}
			// Third turn keeps high without emitting a duplicate configuration_update.
			if err := a.Run(context.Background(), "turn 3"); err != nil {
				t.Fatal(err)
			}
			if len(transport.requests) != 3 {
				t.Fatalf("requests = %d, want 3", len(transport.requests))
			}
			for i, r := range transport.requests {
				if r.Reasoning == nil || r.Reasoning.Effort != "low" {
					t.Fatalf("request %d top-level reasoning = %+v, want effort=low", i, r.Reasoning)
				}
				if i > 0 {
					prev := transport.requests[i-1].Input
					if len(r.Input) <= len(prev) || !reflect.DeepEqual(r.Input[:len(prev)], prev) {
						t.Fatalf("request %d mutated earlier prefix:\nprev=%s\ncurr=%s", i, prev, r.Input)
					}
				}
			}
			req0, _ := json.Marshal(transport.requests[0].Input)
			if bytes.Contains(req0, []byte("configuration_update")) {
				t.Fatalf("turn 1 should not send configuration_update: %s", req0)
			}
			req1, _ := json.Marshal(transport.requests[1].Input)
			if got := bytes.Count(req1, []byte(`"type":"configuration_update"`)); got != 1 || !bytes.Contains(req1, []byte(`"effort":"high"`)) {
				t.Fatalf("turn 2 missing single configuration_update(high): %s", req1)
			}
			req2, _ := json.Marshal(transport.requests[2].Input)
			if got := bytes.Count(req2, []byte(`"type":"configuration_update"`)); got != 1 {
				t.Fatalf("turn 3 duplicated configuration_update (%d): %s", got, req2)
			}
		})
	}
}

func TestChatGPTContextPrepareStrictlyAppendOnly(t *testing.T) {
	// Empty slice does not panic.
	var h chatGPTContextHistory
	next, useBase := h.prepare(nil, chatGPTContextFields{cwd: "a"}, true, "low", "low")
	if useBase || len(next.updates) != 0 {
		t.Fatalf("empty prepare = %v %v", next, useBase)
	}

	// Turn 1: initial context + baseline thinking.
	baseMsgs := []llm.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "u1"},
	}
	h, useBase = h.prepare(baseMsgs, chatGPTContextFields{cwd: "cwd-1"}, true, "low", "low")
	out1 := interleaveContext(baseMsgs, nil, "", h.updates)
	if useBase || len(out1) != 3 || out1[1].Role != "developer" {
		t.Fatalf("turn 1 = %+v useBase=%v", out1, useBase)
	}

	// Turn 2: BOTH context and thinking change on the same turn (same before index).
	turn2Msgs := append(append([]llm.Message(nil), baseMsgs...),
		llm.Message{Role: "assistant", Content: "a1"},
		llm.Message{Role: "user", Content: "u2"},
	)
	h, useBase = h.prepare(turn2Msgs, chatGPTContextFields{cwd: "cwd-2"}, true, "high", "low")
	out2 := interleaveContext(turn2Msgs, nil, "", h.updates)
	if !useBase {
		t.Fatal("expected useBase=true after mid-conversation thinking change")
	}
	if !stablePrefixEqual(out2[:len(out1)], out1) {
		t.Fatalf("turn 2 mutated turn 1 prefix:\nout1=%+v\nout2=%+v", out1, out2)
	}
	// Expect developer(cwd-2) and configuration_update(high) both before u2.
	if len(out2) != len(turn2Msgs)+3 {
		t.Fatalf("turn 2 len = %d, want %d: %+v", len(out2), len(turn2Msgs)+3, out2)
	}
	if out2[4].Role != "developer" || out2[5].Role != llm.RoleConfigurationUpdate || out2[5].Content != "high" || out2[6].Content != "u2" {
		t.Fatalf("unexpected simultaneous insertions: %+v", out2[4:])
	}

	// Clearing thinking back to empty resolves to defaultThinking when known.
	turn3Msgs := append(append([]llm.Message(nil), turn2Msgs...),
		llm.Message{Role: "assistant", Content: "a2"},
		llm.Message{Role: "user", Content: "u3"},
	)
	h, useBase = h.prepare(turn3Msgs, chatGPTContextFields{cwd: "cwd-2"}, true, "", "low")
	out3 := interleaveContext(turn3Msgs, nil, "", h.updates)
	if !useBase {
		t.Fatal("expected useBase=true when defaultThinking is known")
	}
	if !stablePrefixEqual(out3[:len(out2)], out2) {
		t.Fatalf("turn 3 mutated turn 2 prefix")
	}
	if out3[len(out3)-2].Role != llm.RoleConfigurationUpdate || out3[len(out3)-2].Content != "low" {
		t.Fatalf("clearing thinking did not emit default effort update: %+v", out3[len(out3)-2:])
	}
}

type rejectConfigUpdateTransport struct {
	requests []chatGPTWireRequest
}

func (s *rejectConfigUpdateTransport) Do(r *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	var req chatGPTWireRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	s.requests = append(s.requests, req)
	if bytes.Contains(raw, []byte(`"type":"configuration_update"`)) {
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Status:     "400 Bad Request",
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"unsupported item type configuration_update"}}`)),
		}, nil
	}
	body := `data: {"type":"response.completed","response":{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":100,"output_tokens":5}}}` + "\n\n"
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestMidConversationThinkingFallbackPersistsAcrossTurns(t *testing.T) {
	for _, providerKind := range []string{"chatgpt", "openai"} {
		t.Run(providerKind, func(t *testing.T) {
			transport := &rejectConfigUpdateTransport{}
			var p llm.Provider
			var err error
			if providerKind == "chatgpt" {
				tokens := filepath.Join(t.TempDir(), "oauth.json")
				if err := chatgptoauth.Save(tokens, chatgptoauth.Tokens{ClientID: "oaiapp_test", ExtAgentHostID: "urn:uuid:test", AccessToken: "test", RefreshToken: "test-refresh", ExpiresAt: time.Now().Add(time.Hour).Unix()}); err != nil {
					t.Fatal(err)
				}
				p, err = llm.New("chatgpt", llm.Config{HTTP: transport, ChatGPTOAuthPath: tokens})
			} else {
				meta := &llm.ProviderModelMeta{
					Version:  llm.ProviderModelMetaVersion,
					Provider: "openai",
					Models: map[string]llm.ProviderModelOptions{
						"gpt-6.2-sol": {Effort: []string{"low", "medium", "high"}},
					},
				}
				p, err = llm.New("openai", llm.Config{APIKey: "sk-test", HTTP: transport, ModelMeta: meta})
			}
			if err != nil {
				t.Fatal(err)
			}
			a := NewWithSystem(p, "gpt-6.2-sol", &context79Toolset{cwd: "/project"}, trace.New(io.Discard, false), io.Discard, 4, "durable")
			if err := a.setThinking("low"); err != nil {
				t.Fatal(err)
			}
			// Turn 1: initial baseline thinking=low (1 HTTP call).
			if err := a.Run(context.Background(), "turn 1"); err != nil {
				t.Fatal(err)
			}
			// Turn 2: change thinking to high -> sends configuration_update (400),
			// retries once with top-level effort=high (2 HTTP calls).
			if err := a.setThinking("high"); err != nil {
				t.Fatal(err)
			}
			if err := a.Run(context.Background(), "turn 2"); err != nil {
				t.Fatal(err)
			}
			// Turn 3: same thinking=high -> must NOT re-emit configuration_update
			// and must succeed in 1 HTTP call.
			if err := a.Run(context.Background(), "turn 3"); err != nil {
				t.Fatal(err)
			}
			// Turn 4: change thinking again to medium -> still uses top-level
			// effort=medium in 1 HTTP call with no configuration_update.
			if err := a.setThinking("medium"); err != nil {
				t.Fatal(err)
			}
			if err := a.Run(context.Background(), "turn 4"); err != nil {
				t.Fatal(err)
			}
			// Expected HTTP requests: 1 (turn 1) + 2 (turn 2 reject+retry) + 1 (turn 3) + 1 (turn 4) = 5.
			if len(transport.requests) != 5 {
				t.Fatalf("requests = %d, want 5", len(transport.requests))
			}
			wantEfforts := []string{"low", "low", "high", "high", "medium"}
			for i, want := range wantEfforts {
				if r := transport.requests[i].Reasoning; r == nil || r.Effort != want {
					t.Fatalf("request %d top-level reasoning = %+v, want effort=%s", i, r, want)
				}
			}
			// Only request 1 (turn 2's initial attempt) may contain configuration_update.
			for i, r := range transport.requests {
				encoded, _ := json.Marshal(r.Input)
				hasCfg := bytes.Contains(encoded, []byte("configuration_update"))
				if hasCfg != (i == 1) {
					t.Fatalf("request %d has configuration_update=%v, want %v: %s", i, hasCfg, i == 1, encoded)
				}
			}
		})
	}
}
