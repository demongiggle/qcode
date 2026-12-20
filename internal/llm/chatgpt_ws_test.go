package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"qcode/internal/chatgptoauth"
)

type wsReceivedFrame struct {
	ConnID int
	Auth   string
	Body   map[string]any
}

type scriptedWSServer struct {
	mu          sync.Mutex
	server      *httptest.Server
	connSeq     atomic.Int64
	httpCalls   atomic.Int64
	wsUpgrades  atomic.Int64
	frames      []wsReceivedFrame
	onUpgrade   func(w http.ResponseWriter, r *http.Request) bool // return true if handled (rejected)
	onHTTPPost  func(w http.ResponseWriter, r *http.Request)
	onFrame     func(connID int, conn *websocket.Conn, frame map[string]any) bool // return true to keep reading on same conn
}

func newScriptedWSServer(t *testing.T) *scriptedWSServer {
	t.Helper()
	s := &scriptedWSServer{}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			s.wsUpgrades.Add(1)
			if s.onUpgrade != nil && s.onUpgrade(w, r) {
				return
			}
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			conn.SetReadLimit(chatGPTWSReadLimit)
			connID := int(s.connSeq.Add(1))
			auth := r.Header.Get("Authorization")
			defer conn.Close(websocket.StatusNormalClosure, "server done")
			for {
				_, raw, err := conn.Read(r.Context())
				if err != nil {
					return
				}
				var frame map[string]any
				if err := json.Unmarshal(raw, &frame); err != nil {
					return
				}
				s.mu.Lock()
				s.frames = append(s.frames, wsReceivedFrame{ConnID: connID, Auth: auth, Body: frame})
				s.mu.Unlock()
				if s.onFrame != nil {
					if !s.onFrame(connID, conn, frame) {
						return
					}
				}
			}
		}
		s.httpCalls.Add(1)
		if s.onHTTPPost != nil {
			s.onHTTPPost(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, responsesStream("http-fallback-ok"))
	}))
	t.Cleanup(s.server.Close)
	return s
}

func (s *scriptedWSServer) recordedFrames() []wsReceivedFrame {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]wsReceivedFrame, len(s.frames))
	copy(out, s.frames)
	return out
}

func writeWSJSON(conn *websocket.Conn, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return conn.Write(context.Background(), websocket.MessageText, data)
}

func newTestWSChatGPTProvider(t *testing.T, baseURL string, tokens chatgptoauth.Tokens) *chatGPTProvider {
	t.Helper()
	p, err := newChatGPT(Config{
		BaseURL:          baseURL,
		ChatGPTOAuthPath: writeChatGPTOAuth(t, tokens),
		ChatGPTTransport: "websocket",
	})
	if err != nil {
		t.Fatal(err)
	}
	typed := p.(*chatGPTProvider)
	t.Cleanup(func() { _ = typed.Close() })
	return typed
}

func TestChatGPTTransportSelectionDefaults(t *testing.T) {
	t.Run("official default with nil HTTP enables websocket", func(t *testing.T) {
		p, err := newChatGPT(Config{})
		if err != nil {
			t.Fatal(err)
		}
		defer p.(*chatGPTProvider).Close()
		if p.(*chatGPTProvider).ws == nil {
			t.Fatal("expected websocket transport enabled by default on official endpoint")
		}
	})
	t.Run("official default with injected HTTP keeps HTTP for mock tests", func(t *testing.T) {
		p, err := newChatGPT(Config{HTTP: doerFunc(func(*http.Request) (*http.Response, error) { return nil, nil })})
		if err != nil {
			t.Fatal(err)
		}
		if p.(*chatGPTProvider).ws != nil {
			t.Fatal("expected nil websocket transport when custom HTTP doer is injected without explicit websocket transport")
		}
	})
	t.Run("custom base URL defaults to HTTP", func(t *testing.T) {
		p, err := newChatGPT(Config{BaseURL: "https://proxy.example/v1"})
		if err != nil {
			t.Fatal(err)
		}
		if p.(*chatGPTProvider).ws != nil {
			t.Fatal("expected nil websocket transport on custom endpoint by default")
		}
	})
	t.Run("explicit http disables websocket", func(t *testing.T) {
		p, err := newChatGPT(Config{ChatGPTTransport: "http"})
		if err != nil {
			t.Fatal(err)
		}
		if p.(*chatGPTProvider).ws != nil {
			t.Fatal("expected nil websocket transport when ChatGPTTransport=http")
		}
	})
	t.Run("invalid transport returns error", func(t *testing.T) {
		if _, err := newChatGPT(Config{ChatGPTTransport: "grpc"}); err == nil {
			t.Fatal("expected error for invalid transport")
		}
	})
}

func TestChatGPTWSContinuationMultiTurnAndToolLoop(t *testing.T) {
	srv := newScriptedWSServer(t)
	turn := 0
	srv.onFrame = func(connID int, conn *websocket.Conn, frame map[string]any) bool {
		turn++
		// Emit internal WS metadata events to ensure they are silently ignored.
		_ = writeWSJSON(conn, map[string]any{"type": "codex.response.metadata", "turn_state": "opaque"})
		_ = writeWSJSON(conn, map[string]any{"type": "response.metadata", "moderation": "ok"})
		switch turn {
		case 1:
			// Simulate SIWC emitting items via output_item.done with empty completed output.
			_ = writeWSJSON(conn, map[string]any{
				"type":         "response.output_item.done",
				"output_index": 0,
				"item":         map[string]any{"type": "reasoning", "encrypted_content": "enc_1"},
			})
			_ = writeWSJSON(conn, map[string]any{
				"type":         "response.output_item.done",
				"output_index": 1,
				"item":         map[string]any{"type": "function_call", "id": "fc_1", "call_id": "call_1", "name": "read", "arguments": `{"path":"a.go"}`},
			})
			_ = writeWSJSON(conn, map[string]any{
				"type": "response.completed",
				"response": map[string]any{
					"id":     "resp_1",
					"status": "completed",
					"output": []any{},
					"usage":  map[string]any{"input_tokens": 200, "output_tokens": 20, "input_tokens_details": map[string]any{"cached_tokens": 0}},
				},
			})
		case 2:
			_ = writeWSJSON(conn, map[string]any{"type": "response.output_text.delta", "delta": "done"})
			_ = writeWSJSON(conn, map[string]any{
				"type": "response.completed",
				"response": map[string]any{
					"id":     "resp_2",
					"status": "completed",
					"output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "done"}}}},
					"usage":  map[string]any{"input_tokens": 260, "output_tokens": 10, "input_tokens_details": map[string]any{"cached_tokens": 200}},
				},
			})
		case 3:
			_ = writeWSJSON(conn, map[string]any{"type": "response.output_text.delta", "delta": "acknowledged"})
			_ = writeWSJSON(conn, map[string]any{
				"type": "response.completed",
				"response": map[string]any{
					"id":     "resp_3",
					"status": "completed",
					"output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "acknowledged"}}}},
					"usage":  map[string]any{"input_tokens": 300, "output_tokens": 12, "input_tokens_details": map[string]any{"cached_tokens": 260}},
				},
			})
		}
		return true
	}

	p := newTestWSChatGPTProvider(t, srv.server.URL, chatgptoauth.Tokens{AccessToken: "tok_1", RefreshToken: "ref_1"})
	tools := []Tool{{Name: "read", Description: "read file", Parameters: map[string]any{"type": "object"}}}
	opts := &ResponsesOptions{PromptCacheKey: "chat-lane-1"}

	// Turn 1: initial full context.
	history := []Message{
		{Role: "system", Content: "durable instructions"},
		{Role: "user", Content: "inspect a.go"},
	}
	resp1, err := p.Complete(context.Background(), Request{Model: "gpt-6.2-sol", Messages: history, Tools: tools, Responses: opts}, nil)
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	if resp1.ResponseID != "resp_1" || len(resp1.Message.ToolCalls) != 1 || resp1.Message.ToolCalls[0].ID != "call_1" {
		t.Fatalf("unexpected turn 1 response: %+v", resp1)
	}

	// Turn 2: tool result appended — should send ONLY function_call_output + previous_response_id.
	history = append(history, resp1.Message, Message{Role: "tool", ToolCallID: "call_1", Content: "package main"})
	resp2, err := p.Complete(context.Background(), Request{Model: "gpt-6.2-sol", Messages: history, Tools: tools, Responses: opts}, nil)
	if err != nil {
		t.Fatalf("turn 2: %v", err)
	}
	if resp2.ResponseID != "resp_2" || resp2.Message.Content != "done" {
		t.Fatalf("unexpected turn 2 response: %+v", resp2)
	}
	if cached, ok := resp2.Usage.KnownCacheRead(); !ok || cached != 200 {
		t.Fatalf("turn 2 cached tokens = %d,%v want 200,true", cached, ok)
	}

	// Turn 3: append-only developer context update + user replying with exact same text "done" as assistant.
	history = append(history, resp2.Message, Message{Role: "developer", Content: "cwd /repo"}, Message{Role: "user", Content: "done"})
	resp3, err := p.Complete(context.Background(), Request{Model: "gpt-6.2-sol", Messages: history, Tools: tools, Responses: opts}, nil)
	if err != nil {
		t.Fatalf("turn 3: %v", err)
	}
	if resp3.Message.Content != "acknowledged" {
		t.Fatalf("unexpected turn 3 content: %q", resp3.Message.Content)
	}

	frames := srv.recordedFrames()
	if len(frames) != 3 {
		t.Fatalf("frames = %d, want 3", len(frames))
	}
	if srv.wsUpgrades.Load() != 1 || srv.httpCalls.Load() != 0 {
		t.Fatalf("upgrades=%d http=%d, want 1 and 0", srv.wsUpgrades.Load(), srv.httpCalls.Load())
	}

	// Frame 1: full context, store:false, no stream/stream_id/previous_response_id.
	f1 := frames[0]
	if f1.Auth != "Bearer tok_1" || f1.Body["type"] != "response.create" || f1.Body["store"] != false {
		t.Fatalf("bad frame 1 header/contract: %+v", f1)
	}
	for _, forbidden := range []string{"stream", "stream_options", "stream_id", "previous_response_id"} {
		if _, ok := f1.Body[forbidden]; ok {
			t.Fatalf("frame 1 must omit %q: %v", forbidden, f1.Body)
		}
	}
	if in1 := f1.Body["input"].([]any); len(in1) != 2 {
		t.Fatalf("frame 1 input len = %d, want 2", len(in1))
	}

	// Frame 2: delta continuation on same connection, only tool output.
	f2 := frames[1]
	if f2.ConnID != f1.ConnID || f2.Body["previous_response_id"] != "resp_1" {
		t.Fatalf("frame 2 should continue resp_1 on same conn: %+v", f2)
	}
	in2 := f2.Body["input"].([]any)
	if len(in2) != 1 || in2[0].(map[string]any)["type"] != "function_call_output" {
		t.Fatalf("frame 2 input should only carry tool result: %+v", in2)
	}

	// Frame 3: delta continuation carrying developer cwd update + user "done" (not stripped!).
	f3 := frames[2]
	if f3.ConnID != f1.ConnID || f3.Body["previous_response_id"] != "resp_2" {
		t.Fatalf("frame 3 should continue resp_2 on same conn: %+v", f3)
	}
	in3 := f3.Body["input"].([]any)
	if len(in3) != 2 || in3[0].(map[string]any)["role"] != "developer" || in3[1].(map[string]any)["role"] != "user" {
		t.Fatalf("frame 3 input should carry [developer, user]: %+v", in3)
	}
}

func newOfficialTestWSChatGPTProvider(t *testing.T, srv *scriptedWSServer, tokens chatgptoauth.Tokens, httpClient HTTPDoer) *chatGPTProvider {
	t.Helper()
	p, err := newChatGPT(Config{
		ChatGPTOAuthPath: writeChatGPTOAuth(t, tokens),
		ChatGPTTransport: "websocket",
		HTTP:             httpClient,
	})
	if err != nil {
		t.Fatal(err)
	}
	typed := p.(*chatGPTProvider)
	wsURL, _ := chatGPTWSURL(srv.server.URL)
	typed.ws.dial = func(ctx context.Context, _ string, headers http.Header) (*websocket.Conn, *http.Response, error) {
		return websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: headers})
	}
	t.Cleanup(func() { _ = typed.Close() })
	return typed
}

func TestChatGPTWSContinuationFallbacksAndRotation(t *testing.T) {
	srv := newScriptedWSServer(t)
	var seq atomic.Int64
	srv.onFrame = func(connID int, conn *websocket.Conn, frame map[string]any) bool {
		id := fmt.Sprintf("resp_%d", seq.Add(1))
		_ = writeWSJSON(conn, map[string]any{
			"type": "response.completed",
			"response": map[string]any{
				"id":     id,
				"status": "completed",
				"output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "reply-" + id}}}},
			},
		})
		return true
	}

	p := newOfficialTestWSChatGPTProvider(t, srv, chatgptoauth.Tokens{AccessToken: "tok_a", RefreshToken: "ref"}, nil)
	now := time.Now()
	p.ws.now = func() time.Time { return now }
	p.ws.laneIdleTTL = 10 * time.Minute
	p.ws.maxAge = 30 * time.Minute

	send := func(req Request) Response {
		t.Helper()
		resp, err := p.Complete(context.Background(), req, nil)
		if err != nil {
			t.Fatalf("Complete failed: %v", err)
		}
		return resp
	}

	baseTools := []Tool{{Name: "read"}}
	history := []Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "u1"}}
	r1 := send(Request{Model: "gpt-6.2-sol", Messages: history, Tools: baseTools, Responses: &ResponsesOptions{PromptCacheKey: "lane"}})

	// Diagnostics comparison_response_id changing must NOT break continuation.
	history = append(history, r1.Message, Message{Role: "user", Content: "u2"})
	r2 := send(Request{Model: "gpt-6.2-sol", Messages: history, Tools: baseTools, Responses: &ResponsesOptions{PromptCacheKey: "lane", ComparisonResponseID: r1.ResponseID}})

	// Top-level RequestOnlyInstructions on GPT-6.2+ forces full context.
	history = append(history, r2.Message, Message{Role: "user", Content: "u3"})
	r3 := send(Request{Model: "gpt-6.2-sol", Messages: history, Tools: baseTools, Responses: &ResponsesOptions{PromptCacheKey: "lane", RequestOnlyInstructions: "ephemeral notice"}})

	// Model change forces full context.
	history = append(history, r3.Message, Message{Role: "user", Content: "u4"})
	r4 := send(Request{Model: "gpt-6.3-sol", Messages: history, Tools: baseTools, Responses: &ResponsesOptions{PromptCacheKey: "lane"}})

	// Tools change forces full context.
	history = append(history, r4.Message, Message{Role: "user", Content: "u5"})
	r5 := send(Request{Model: "gpt-6.3-sol", Messages: history, Tools: []Tool{{Name: "read"}, {Name: "write"}}, Responses: &ResponsesOptions{PromptCacheKey: "lane"}})

	// Idle TTL exceeded forces full context.
	now = now.Add(11 * time.Minute)
	history = append(history, r5.Message, Message{Role: "user", Content: "u6"})
	r6 := send(Request{Model: "gpt-6.3-sol", Messages: history, Tools: []Tool{{Name: "read"}, {Name: "write"}}, Responses: &ResponsesOptions{PromptCacheKey: "lane"}})

	// Max connection age exceeded rotates to a fresh socket and sends full context.
	now = now.Add(25 * time.Minute)
	history = append(history, r6.Message, Message{Role: "user", Content: "u7"})
	r7 := send(Request{Model: "gpt-6.3-sol", Messages: history, Tools: []Tool{{Name: "read"}, {Name: "write"}}, Responses: &ResponsesOptions{PromptCacheKey: "lane"}})

	// Turn right after rotation resumes delta continuation on the new socket.
	history = append(history, r7.Message, Message{Role: "user", Content: "u8"})
	_ = send(Request{Model: "gpt-6.3-sol", Messages: history, Tools: []Tool{{Name: "read"}, {Name: "write"}}, Responses: &ResponsesOptions{PromptCacheKey: "lane"}})

	frames := srv.recordedFrames()
	if len(frames) != 8 {
		t.Fatalf("frames = %d, want 8", len(frames))
	}
	if frames[1].Body["previous_response_id"] != "resp_1" {
		t.Fatalf("frame 2 (with comparison_response_id) should continue resp_1: %v", frames[1].Body)
	}
	for _, idx := range []int{2, 3, 4, 5, 6} {
		if _, ok := frames[idx].Body["previous_response_id"]; ok {
			t.Fatalf("frame %d should have sent full context without previous_response_id: %v", idx+1, frames[idx].Body)
		}
	}
	if frames[6].ConnID == frames[0].ConnID {
		t.Fatalf("expected connection rotation after max age: conn1=%d conn7=%d", frames[0].ConnID, frames[6].ConnID)
	}
	if frames[7].ConnID != frames[6].ConnID || frames[7].Body["previous_response_id"] != "resp_7" {
		t.Fatalf("frame 8 should resume continuation on rotated conn: %+v", frames[7])
	}
}

func TestChatGPTWSConfigUpdateContinuesDelta(t *testing.T) {
	srv := newScriptedWSServer(t)
	var seq atomic.Int64
	srv.onFrame = func(connID int, conn *websocket.Conn, frame map[string]any) bool {
		id := fmt.Sprintf("resp_%d", seq.Add(1))
		_ = writeWSJSON(conn, map[string]any{
			"type": "response.completed",
			"response": map[string]any{
				"id":     id,
				"status": "completed",
				"output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "ok"}}}},
			},
		})
		return true
	}

	p := newTestWSChatGPTProvider(t, srv.server.URL, chatgptoauth.Tokens{AccessToken: "tok", RefreshToken: "ref"})
	// Allow SupportsConfigUpdate to return true against the local test URL by
	// testing buildChatGPTWSFrame + planChatGPTContinuation directly via official
	// endpoint behavior with a custom dialer.
	official, err := newChatGPT(Config{
		ChatGPTOAuthPath: writeChatGPTOAuth(t, chatgptoauth.Tokens{AccessToken: "tok", RefreshToken: "ref"}),
		ChatGPTTransport: "websocket",
	})
	if err != nil {
		t.Fatal(err)
	}
	op := official.(*chatGPTProvider)
	t.Cleanup(func() { _ = op.Close() })
	wsURL, _ := chatGPTWSURL(srv.server.URL)
	op.ws.dial = func(ctx context.Context, _ string, headers http.Header) (*websocket.Conn, *http.Response, error) {
		return websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: headers})
	}
	_ = p

	history := []Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "first"}}
	r1, err := op.Complete(context.Background(), Request{
		Model: "gpt-6.2-sol", Thinking: "medium", Messages: history,
		Responses: &ResponsesOptions{PromptCacheKey: "lane"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	history = append(history, r1.Message, Message{Role: RoleConfigurationUpdate, Content: "high"}, Message{Role: "user", Content: "second"})
	_, err = op.Complete(context.Background(), Request{
		Model: "gpt-6.2-sol", Thinking: "high", Messages: history,
		Responses: &ResponsesOptions{PromptCacheKey: "lane", BaselineThinking: "medium", UseBaselineThinking: true},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	frames := srv.recordedFrames()
	if len(frames) != 2 {
		t.Fatalf("frames = %d, want 2", len(frames))
	}
	if frames[1].Body["previous_response_id"] != "resp_1" {
		t.Fatalf("configuration_update turn should continue resp_1: %v", frames[1].Body)
	}
	in2 := frames[1].Body["input"].([]any)
	if len(in2) != 2 || in2[0].(map[string]any)["type"] != "configuration_update" || in2[1].(map[string]any)["role"] != "user" {
		t.Fatalf("delta input = %+v, want [configuration_update, user]", in2)
	}
}

func TestChatGPTWSPreviousResponseNotFoundRetriesFull(t *testing.T) {
	srv := newScriptedWSServer(t)
	var calls atomic.Int64
	srv.onFrame = func(connID int, conn *websocket.Conn, frame map[string]any) bool {
		n := calls.Add(1)
		if n == 2 {
			_ = writeWSJSON(conn, map[string]any{
				"type":   "error",
				"status": 400,
				"error": map[string]any{
					"type":    "invalid_request_error",
					"code":    "previous_response_not_found",
					"param":   "previous_response_id",
					"message": "previous_response_id not found",
				},
			})
			return true
		}
		id := fmt.Sprintf("resp_%d", n)
		_ = writeWSJSON(conn, map[string]any{
			"type": "response.completed",
			"response": map[string]any{
				"id":     id,
				"status": "completed",
				"output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "ok-" + id}}}},
			},
		})
		return true
	}

	p := newTestWSChatGPTProvider(t, srv.server.URL, chatgptoauth.Tokens{AccessToken: "tok", RefreshToken: "ref"})
	history := []Message{{Role: "user", Content: "one"}}
	r1, err := p.Complete(context.Background(), Request{Model: "gpt-6.2-sol", Messages: history, Responses: &ResponsesOptions{PromptCacheKey: "lane"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	history = append(history, r1.Message, Message{Role: "user", Content: "two"})
	r2, err := p.Complete(context.Background(), Request{Model: "gpt-6.2-sol", Messages: history, Responses: &ResponsesOptions{PromptCacheKey: "lane"}}, nil)
	if err != nil {
		t.Fatalf("expected full-context retry to succeed, got: %v", err)
	}
	if r2.Message.Content != "ok-resp_3" {
		t.Fatalf("content = %q, want ok-resp_3", r2.Message.Content)
	}
	frames := srv.recordedFrames()
	if len(frames) != 3 {
		t.Fatalf("frames = %d, want 3", len(frames))
	}
	if frames[1].Body["previous_response_id"] != "resp_1" {
		t.Fatalf("attempt 1 should have tried continuation: %v", frames[1].Body)
	}
	if _, ok := frames[2].Body["previous_response_id"]; ok {
		t.Fatalf("retry should have omitted previous_response_id: %v", frames[2].Body)
	}
	if len(frames[2].Body["input"].([]any)) != 3 {
		t.Fatalf("retry should have resent full input (3 items): %v", frames[2].Body["input"])
	}
}

func TestChatGPTWSConnectionLimitReconnectsAndRetriesFull(t *testing.T) {
	srv := newScriptedWSServer(t)
	var calls atomic.Int64
	srv.onFrame = func(connID int, conn *websocket.Conn, frame map[string]any) bool {
		if calls.Add(1) == 1 {
			_ = writeWSJSON(conn, map[string]any{
				"type":   "error",
				"status": 400,
				"error": map[string]any{
					"type":    "invalid_request_error",
					"code":    "websocket_connection_limit_reached",
					"message": "connection limit reached",
				},
			})
			return false
		}
		_ = writeWSJSON(conn, map[string]any{
			"type": "response.completed",
			"response": map[string]any{
				"id":     "resp_reconnected",
				"status": "completed",
				"output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "recovered"}}}},
			},
		})
		return true
	}

	p := newTestWSChatGPTProvider(t, srv.server.URL, chatgptoauth.Tokens{AccessToken: "tok", RefreshToken: "ref"})
	resp, err := p.Complete(context.Background(), Request{Model: "gpt-6.2-sol", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("expected reconnect retry to succeed: %v", err)
	}
	if resp.Message.Content != "recovered" {
		t.Fatalf("content = %q, want recovered", resp.Message.Content)
	}
	if srv.wsUpgrades.Load() != 2 {
		t.Fatalf("wsUpgrades = %d, want 2", srv.wsUpgrades.Load())
	}
}

func TestChatGPTWSFallbackToHTTPOnDialFailureAndCooldown(t *testing.T) {
	srv := newScriptedWSServer(t)
	srv.onUpgrade = func(w http.ResponseWriter, r *http.Request) bool {
		http.Error(w, "ws unavailable", http.StatusServiceUnavailable)
		return true
	}

	p := newTestWSChatGPTProvider(t, srv.server.URL, chatgptoauth.Tokens{AccessToken: "tok", RefreshToken: "ref"})
	p.ws.cooldown = 5 * time.Minute

	for i := range 2 {
		resp, err := p.Complete(context.Background(), Request{Model: "gpt-6.2-sol", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
		if err != nil {
			t.Fatalf("call %d failed: %v", i+1, err)
		}
		if resp.Message.Content != "http-fallback-ok" {
			t.Fatalf("call %d content = %q, want http-fallback-ok", i+1, resp.Message.Content)
		}
	}
	if srv.wsUpgrades.Load() != 1 {
		t.Fatalf("wsUpgrades = %d, want 1 (second call should respect cooldown)", srv.wsUpgrades.Load())
	}
	if srv.httpCalls.Load() != 2 {
		t.Fatalf("httpCalls = %d, want 2", srv.httpCalls.Load())
	}
}

func TestChatGPTWSFallbackToHTTPOnPreStreamDrop(t *testing.T) {
	srv := newScriptedWSServer(t)
	srv.onFrame = func(connID int, conn *websocket.Conn, frame map[string]any) bool {
		// Drop socket immediately before sending any event.
		return false
	}

	p := newTestWSChatGPTProvider(t, srv.server.URL, chatgptoauth.Tokens{AccessToken: "tok", RefreshToken: "ref"})
	resp, err := p.Complete(context.Background(), Request{Model: "gpt-6.2-sol", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("expected HTTP fallback after pre-stream drops: %v", err)
	}
	if resp.Message.Content != "http-fallback-ok" {
		t.Fatalf("content = %q, want http-fallback-ok", resp.Message.Content)
	}
	if srv.wsUpgrades.Load() != 2 || srv.httpCalls.Load() != 1 {
		t.Fatalf("upgrades=%d http=%d, want 2 and 1", srv.wsUpgrades.Load(), srv.httpCalls.Load())
	}
}

func TestChatGPTWSMidStreamDropDoesNotRetryOrFallback(t *testing.T) {
	srv := newScriptedWSServer(t)
	srv.onFrame = func(connID int, conn *websocket.Conn, frame map[string]any) bool {
		_ = writeWSJSON(conn, map[string]any{"type": "response.output_text.delta", "delta": "partial"})
		return false
	}

	p := newTestWSChatGPTProvider(t, srv.server.URL, chatgptoauth.Tokens{AccessToken: "tok", RefreshToken: "ref"})
	var streamed strings.Builder
	resp, err := p.Complete(context.Background(), Request{Model: "gpt-6.2-sol", Messages: []Message{{Role: "user", Content: "hi"}}}, func(ev StreamEvent) {
		streamed.WriteString(ev.Text)
	})
	if err == nil {
		t.Fatal("expected error on mid-stream disconnect")
	}
	if streamed.String() != "partial" || resp.Message.Content != "partial" {
		t.Fatalf("streamed=%q content=%q, want partial", streamed.String(), resp.Message.Content)
	}
	if srv.httpCalls.Load() != 0 || srv.wsUpgrades.Load() != 1 {
		t.Fatalf("mid-stream failure must not fallback or reconnect: upgrades=%d http=%d", srv.wsUpgrades.Load(), srv.httpCalls.Load())
	}
}

func TestChatGPTWS400CacheFieldFallbackOverWS(t *testing.T) {
	srv := newScriptedWSServer(t)
	var calls atomic.Int64
	srv.onFrame = func(connID int, conn *websocket.Conn, frame map[string]any) bool {
		if calls.Add(1) == 1 {
			_ = writeWSJSON(conn, map[string]any{
				"type":   "error",
				"status": 400,
				"error": map[string]any{
					"type":    "invalid_request_error",
					"param":   "prompt_cache_options",
					"message": "prompt_cache_options.ttl is not supported",
				},
			})
			return true
		}
		_ = writeWSJSON(conn, map[string]any{
			"type": "response.completed",
			"response": map[string]any{
				"id":     "resp_clean",
				"status": "completed",
				"output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "clean-ok"}}}},
			},
		})
		return true
	}

	// Use official endpoint with injected dialer pointing at local test server so
	// PromptCacheTTL is emitted on attempt 1.
	p, err := newChatGPT(Config{
		ChatGPTOAuthPath: writeChatGPTOAuth(t, chatgptoauth.Tokens{AccessToken: "tok", RefreshToken: "ref"}),
		ChatGPTTransport: "websocket",
	})
	if err != nil {
		t.Fatal(err)
	}
	cp := p.(*chatGPTProvider)
	t.Cleanup(func() { _ = cp.Close() })
	wsURL, _ := chatGPTWSURL(srv.server.URL)
	cp.ws.dial = func(ctx context.Context, _ string, headers http.Header) (*websocket.Conn, *http.Response, error) {
		return websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: headers})
	}

	resp, err := cp.Complete(context.Background(), Request{
		Model:     "gpt-6.2-sol",
		Messages:  []Message{{Role: "user", Content: "hi"}},
		Responses: &ResponsesOptions{PromptCacheTTL: "12h"},
	}, nil)
	if err != nil {
		t.Fatalf("expected 400 cache-field retry to succeed: %v", err)
	}
	if resp.Message.Content != "clean-ok" {
		t.Fatalf("content = %q, want clean-ok", resp.Message.Content)
	}
	frames := srv.recordedFrames()
	if len(frames) != 2 {
		t.Fatalf("frames = %d, want 2", len(frames))
	}
	if _, ok := frames[0].Body["prompt_cache_options"]; !ok {
		t.Fatalf("attempt 1 should include prompt_cache_options: %v", frames[0].Body)
	}
	if _, ok := frames[1].Body["prompt_cache_options"]; ok {
		t.Fatalf("attempt 2 should strip prompt_cache_options: %v", frames[1].Body)
	}
}

func TestChatGPTWSSeparateLanesAndBusyLockFallback(t *testing.T) {
	srv := newScriptedWSServer(t)
	releaseChat := make(chan struct{})
	chatInFlight := make(chan struct{})
	var seq atomic.Int64
	srv.onFrame = func(connID int, conn *websocket.Conn, frame map[string]any) bool {
		n := seq.Add(1)
		if n == 1 {
			close(chatInFlight)
			<-releaseChat
		}
		id := fmt.Sprintf("resp_%d", n)
		_ = writeWSJSON(conn, map[string]any{
			"type": "response.completed",
			"response": map[string]any{
				"id":     id,
				"status": "completed",
				"output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "ws-" + id}}}},
			},
		})
		return true
	}

	p := newTestWSChatGPTProvider(t, srv.server.URL, chatgptoauth.Tokens{AccessToken: "tok", RefreshToken: "ref"})
	p.ws.lockTimeout = 40 * time.Millisecond

	chatHistory := []Message{{Role: "user", Content: "chat-1"}}
	var chatResp1 Response
	var chatErr1 error
	done := make(chan struct{})
	go func() {
		defer close(done)
		chatResp1, chatErr1 = p.Complete(context.Background(), Request{
			Model:     "gpt-6.2-sol",
			Messages:  chatHistory,
			Responses: &ResponsesOptions{PromptCacheKey: "chat-lane"},
		}, nil)
	}()

	<-chatInFlight
	// Concurrent learning call while chat holds WS lock falls back to HTTP/SSE cleanly.
	learnResp, err := p.Complete(context.Background(), Request{
		Model:     "gpt-6.2-sol",
		Messages:  []Message{{Role: "user", Content: "extract learnings"}},
		Responses: &ResponsesOptions{PromptCacheKey: "learn-lane"},
	}, nil)
	if err != nil {
		t.Fatalf("concurrent learning call failed: %v", err)
	}
	if learnResp.Message.Content != "http-fallback-ok" {
		t.Fatalf("expected busy WS lock to fall back to HTTP, got %q", learnResp.Message.Content)
	}

	close(releaseChat)
	<-done
	if chatErr1 != nil {
		t.Fatalf("chat turn 1 failed: %v", chatErr1)
	}

	// Sequential learning call on its own lane must NOT clobber chat-lane!
	if _, err := p.Complete(context.Background(), Request{
		Model:     "gpt-6.2-sol",
		Messages:  []Message{{Role: "user", Content: "sequential learn"}},
		Responses: &ResponsesOptions{PromptCacheKey: "learn-lane"},
	}, nil); err != nil {
		t.Fatalf("sequential learn failed: %v", err)
	}

	// Chat turn 2 still continues resp_1 on chat-lane!
	chatHistory = append(chatHistory, chatResp1.Message, Message{Role: "user", Content: "chat-2"})
	if _, err := p.Complete(context.Background(), Request{
		Model:     "gpt-6.2-sol",
		Messages:  chatHistory,
		Responses: &ResponsesOptions{PromptCacheKey: "chat-lane"},
	}, nil); err != nil {
		t.Fatalf("chat turn 2 failed: %v", err)
	}

	frames := srv.recordedFrames()
	if len(frames) != 3 {
		t.Fatalf("frames = %d, want 3", len(frames))
	}
	if frames[2].Body["previous_response_id"] != "resp_1" {
		t.Fatalf("chat turn 2 should still continue resp_1 despite learn-lane call: %v", frames[2].Body)
	}
}

func TestChatGPTWSContextCancelClosesSocket(t *testing.T) {
	srv := newScriptedWSServer(t)
	var seq atomic.Int64
	srv.onFrame = func(connID int, conn *websocket.Conn, frame map[string]any) bool {
		if seq.Add(1) == 1 {
			_ = writeWSJSON(conn, map[string]any{"type": "response.output_text.delta", "delta": "slow"})
			time.Sleep(5 * time.Second)
			return false
		}
		_ = writeWSJSON(conn, map[string]any{
			"type": "response.completed",
			"response": map[string]any{
				"id":     "resp_after_cancel",
				"status": "completed",
				"output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "fresh"}}}},
			},
		})
		return true
	}

	p := newTestWSChatGPTProvider(t, srv.server.URL, chatgptoauth.Tokens{AccessToken: "tok", RefreshToken: "ref"})
	ctx, cancel := context.WithCancel(context.Background())
	_, err := p.Complete(ctx, Request{Model: "gpt-6.2-sol", Messages: []Message{{Role: "user", Content: "first"}}}, func(StreamEvent) {
		cancel()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}

	resp, err := p.Complete(context.Background(), Request{Model: "gpt-6.2-sol", Messages: []Message{{Role: "user", Content: "second"}}}, nil)
	if err != nil {
		t.Fatalf("post-cancel turn failed: %v", err)
	}
	if resp.Message.Content != "fresh" {
		t.Fatalf("content = %q, want fresh", resp.Message.Content)
	}
	if srv.wsUpgrades.Load() != 2 {
		t.Fatalf("expected fresh websocket connection after cancel, upgrades=%d", srv.wsUpgrades.Load())
	}
}

func TestChatGPTWS401HandshakeRefreshesOAuth(t *testing.T) {
	srv := newScriptedWSServer(t)
	var auths []string
	var mu sync.Mutex
	srv.onUpgrade = func(w http.ResponseWriter, r *http.Request) bool {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		n := len(auths)
		mu.Unlock()
		if n == 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return true
		}
		return false
	}
	srv.onFrame = func(connID int, conn *websocket.Conn, frame map[string]any) bool {
		_ = writeWSJSON(conn, map[string]any{
			"type": "response.completed",
			"response": map[string]any{
				"id":     "resp_refreshed",
				"status": "completed",
				"output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "refreshed-ok"}}}},
			},
		})
		return true
	}

	httpRefresh := doerFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "auth.openai.com" {
			return &http.Response{
				StatusCode: 200,
				Status:     "200 OK",
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"access_token":"fresh-access","refresh_token":"fresh-refresh","expires_in":3600}`)),
			}, nil
		}
		t.Fatalf("unexpected HTTP request %s (should have retried over WS)", r.URL.String())
		return nil, nil
	})

	p := newOfficialTestWSChatGPTProvider(t, srv, chatgptoauth.Tokens{AccessToken: "stale-access", RefreshToken: "old-refresh"}, httpRefresh)
	resp, err := p.Complete(context.Background(), Request{Model: "gpt-6.2-sol", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("expected refresh + WS retry to succeed: %v", err)
	}
	if resp.Message.Content != "refreshed-ok" {
		t.Fatalf("content = %q, want refreshed-ok", resp.Message.Content)
	}
	if len(auths) != 2 || auths[0] != "Bearer stale-access" || auths[1] != "Bearer fresh-access" {
		t.Fatalf("ws auth sequence = %v", auths)
	}
}
