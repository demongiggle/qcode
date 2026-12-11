package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestOpenCodeGoResponsesUsesDedicatedRouteAndStreamsToolCall(t *testing.T) {
	client := doerFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path != "/v1/responses" {
			t.Errorf("path = %q", request.URL.Path)
		}
		if request.Header.Get("Authorization") != "Bearer go-secret" || request.Header.Get("x-opencode-session") == "" {
			t.Errorf("headers = %#v", request.Header)
		}
		var body struct {
			Model string            `json:"model"`
			Input []json.RawMessage `json:"input"`
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body.Model != "muse-spark-1.3-contributor" || len(body.Input) != 2 || len(body.Tools) != 1 || body.Tools[0].Name != "read" {
			t.Fatalf("body = %#v", body)
		}
		stream := strings.Join([]string{
			`data: {"type":"response.output_text.delta","delta":"Checking"}`,
			`data: {"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","call_id":"call_1","name":"read","arguments":""}}`,
			`data: {"type":"response.function_call_arguments.delta","output_index":1,"delta":"{\"path\":\"README.md\"}"}`,
			`data: {"type":"response.completed","response":{"usage":{"input_tokens":10,"output_tokens":4},"output":[{"type":"message","content":[{"type":"output_text","text":"Checking"}]},{"type":"function_call","call_id":"call_1","name":"read","arguments":"{\"path\":\"README.md\"}"}]}}`,
		}, "\n") + "\n\n"
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(stream))}, nil
	})
	provider, err := newOpenCodeGoWireFixture(Config{BaseURL: "http://go.test/v1", APIKey: "go-secret", HTTP: client})
	if err != nil {
		t.Fatal(err)
	}
	var streamed string
	response, err := provider.Complete(context.Background(), Request{Model: "muse-spark-1.3-contributor", Messages: []Message{{Role: "system", Content: "be helpful"}, {Role: "user", Content: "inspect"}}, Tools: []Tool{{Name: "read", Parameters: map[string]any{"type": "object"}}}}, func(event StreamEvent) { streamed += event.Text })
	if err != nil {
		t.Fatal(err)
	}
	if response.Message.Content != "Checking" || streamed != "Checking" || response.Usage == nil || len(response.Message.ToolCalls) != 1 {
		t.Fatalf("response = %#v, streamed = %q", response, streamed)
	}
	if in, ok := response.Usage.KnownInput(); !ok || in != 10 {
		t.Fatalf("response = %#v, streamed = %q", response, streamed)
	}
	call := response.Message.ToolCalls[0]
	if call.ID != "call_1" || call.Name != "read" || string(call.Arguments) != `{"path":"README.md"}` || !json.Valid(response.Message.ReasoningDetails) {
		t.Fatalf("call = %#v, details = %s", call, response.Message.ReasoningDetails)
	}
}

func TestResponsesInputReplaysOutputAndToolResult(t *testing.T) {
	raw := json.RawMessage(`[{"type":"reasoning","encrypted_content":"opaque"},{"type":"function_call","call_id":"call_1","name":"read","arguments":"{}"}]`)
	items := responsesInput([]Message{{Role: "assistant", ReasoningDetails: raw}, {Role: "tool", ToolCallID: "call_1", Content: "file contents"}})
	encoded, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"encrypted_content":"opaque"`) || !strings.Contains(string(encoded), `"type":"function_call_output"`) || !strings.Contains(string(encoded), `"call_id":"call_1"`) {
		t.Fatalf("input = %s", encoded)
	}
}

func TestResponsesInputAssistantUsesOutputText(t *testing.T) {
	// Regression: assistant history without ReasoningDetails (e.g. the turn
	// after todo tools when details are missing) must use output_text.
	// input_text is rejected with:
	// "Invalid value: 'input_text'. Supported values are: 'output_text' and 'refusal'."
	items := responsesInput([]Message{
		{Role: "user", Content: "color the todo panel"},
		{Role: "assistant", Content: "working on it", ToolCalls: []ToolCall{{ID: "call_1", Name: "todo_add", Arguments: json.RawMessage(`{"id":"a","title":"Task"}`)}}},
		{Role: "tool", ToolCallID: "call_1", Content: "ok"},
	})
	encoded, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	s := string(encoded)
	if strings.Contains(s, `"text":"working on it"`) && strings.Contains(s, `"type":"input_text"`) {
		// Ensure the assistant turn itself does not use input_text. The user
		// turn legitimately uses input_text, so check the assistant slice.
		assistantItems := responsesInput([]Message{{Role: "assistant", Content: "working on it"}})
		assistantEncoded, _ := json.Marshal(assistantItems)
		if strings.Contains(string(assistantEncoded), "input_text") {
			t.Fatalf("assistant text used input_text, want output_text: %s", assistantEncoded)
		}
	}
	assistantOnly := responsesInput([]Message{{Role: "assistant", Content: "working on it"}})
	assistantOnlyEncoded, _ := json.Marshal(assistantOnly)
	if !strings.Contains(string(assistantOnlyEncoded), "output_text") || !strings.Contains(string(assistantOnlyEncoded), "working on it") {
		t.Fatalf("assistant text missing output_text encoding: %s", assistantOnlyEncoded)
	}
	// Empty assistant text with tool calls emits only the function_call.
	empty := responsesInput([]Message{{Role: "assistant", ToolCalls: []ToolCall{{ID: "call_2", Name: "read", Arguments: json.RawMessage(`{}`)}}}})
	encEmpty, _ := json.Marshal(empty)
	if strings.Contains(string(encEmpty), "output_text") {
		t.Fatalf("empty assistant text should not emit output_text: %s", encEmpty)
	}
	if !strings.Contains(string(encEmpty), `"type":"function_call"`) {
		t.Fatalf("empty assistant tool calls missing: %s", encEmpty)
	}
}

func TestOpenCodeGoResponsesSendsModelValidReasoningEffort(t *testing.T) {
	tests := []struct {
		name, model, level, effort string
	}{
		{"luna selects max", "gpt-5.6-luna", "max", "max"},
		{"luna disables reasoning", "gpt-5.6-luna", "none", "none"},
		{"grok selects xhigh", "grok-4.6", "xhigh", "xhigh"},
		{"muse accepts minimal", "muse-spark-1.2-contributor", "minimal", "minimal"},
		{"model-invalid level omits object", "grok-4.6", "max", ""},
		{"empty level omits object", "muse-spark-1.3-contributor", "", ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := doerFunc(func(request *http.Request) (*http.Response, error) {
				if !strings.HasSuffix(request.URL.Path, "/responses") {
					t.Errorf("path = %q", request.URL.Path)
				}
				var body map[string]json.RawMessage
				if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				var reasoning struct {
					Effort  string `json:"effort"`
					Summary string `json:"summary"`
				}
				_ = json.Unmarshal(body["reasoning"], &reasoning)
				if reasoning.Effort != test.effort {
					t.Errorf("reasoning.effort = %q, want %q", reasoning.Effort, test.effort)
				}
				wantSummary := ""
				if test.effort != "" && test.effort != "none" {
					wantSummary = "auto"
				}
				if reasoning.Summary != wantSummary {
					t.Errorf("reasoning.summary = %q, want %q", reasoning.Summary, wantSummary)
				}
				if test.effort == "" && body["reasoning"] != nil {
					t.Errorf("reasoning = %s, want the field omitted", body["reasoning"])
				}
				if _, ok := body["thinking"]; ok {
					t.Errorf("Responses request contains the Chat Completions thinking field")
				}
				if _, ok := body["reasoning_effort"]; ok {
					t.Errorf("Responses request contains the Chat Completions reasoning_effort field")
				}
				if _, ok := body["temperature"]; ok {
					t.Errorf("Responses request contains temperature")
				}
				return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header), Body: io.NopCloser(strings.NewReader(responsesStream("ok")))}, nil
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

func TestResponsesStreamCapturesReasoningSummary(t *testing.T) {
	stream := strings.Join([]string{
		`data: {"type":"response.reasoning_summary_text.delta","delta":"weigh "}`,
		`data: {"type":"response.reasoning_summary_text.delta","delta":"options"}`,
		`data: {"type":"response.output_text.delta","delta":"done"}`,
		`data: {"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"done"}]}]}}`,
	}, "\n") + "\n\n"
	var thinking, output strings.Builder
	response, err := parseResponsesStream(strings.NewReader(stream), func(event StreamEvent) {
		switch event.Kind {
		case StreamThinking:
			thinking.WriteString(event.Text)
		case StreamOutput:
			output.WriteString(event.Text)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Message.Thinking != "weigh options" || thinking.String() != "weigh options" {
		t.Fatalf("thinking = %q, streamed = %q", response.Message.Thinking, thinking.String())
	}
	if response.Message.Content != "done" || output.String() != "done" {
		t.Fatalf("content = %q, streamed = %q", response.Message.Content, output.String())
	}
}

func TestResponsesStreamReturnsErrors(t *testing.T) {
	tests := []struct {
		name, stream, want string
	}{
		{
			name:   "top-level error event",
			stream: `data: {"type":"error","message":"provider failed"}` + "\n\n",
			want:   "provider failed",
		},
		{
			name:   "failed response event",
			stream: `data: {"type":"response.failed","response":{"error":{"message":"model failed"}}}` + "\n\n",
			want:   "model failed",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := parseResponsesStream(strings.NewReader(test.stream), nil)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want it to contain %q", err, test.want)
			}
		})
	}
}

func TestResponsesQuestionArgumentsMatchReplay(t *testing.T) {
	const full = `{"questions":[{"question":"Which store?","options":["SQLite","Postgres"]}]}`
	const partial = `{"questions":[{"question":"Which store?"}]}`
	for _, test := range []struct {
		name, added, delta, argsDone, itemDone, completed, want string
	}{
		{"completed corrects valid delta", "", partial, partial, partial, full, full},
		{"argument done repairs truncation", "", `{"questions":[`, full, "", "", full},
		{"item done repairs truncation", "", `{"questions":[`, "", full, "", full},
		{"opening placeholder before delta", "{}", full, "", "", "", full},
		{"terminal placeholders preserve choices", "", full, "{}", "{ }", "{}", full},
		{"invalid terminal snapshot preserves delta", "", full, "", "", "{", full},
		{"completed only", "", "", "", "", full, full},
		{"no argument tool", "", "", "", "", "{}", "{}"},
		{"irreparable delta", "", `{"questions":[`, "", "", "", ""},
		{"irreparable completed", "", "", "", "", "{", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			item := func(args string) map[string]string {
				return map[string]string{"type": "function_call", "id": "item1", "call_id": "call1", "name": "ask_questions", "arguments": args, "status": "completed"}
			}
			var stream strings.Builder
			emit := func(event map[string]any) {
				b, err := json.Marshal(event)
				if err != nil {
					t.Fatal(err)
				}
				stream.WriteString("data: " + string(b) + "\n\n")
			}
			emit(map[string]any{"type": "response.output_item.added", "item": item(test.added)})
			emit(map[string]any{"type": "response.function_call_arguments.delta", "delta": test.delta})
			emit(map[string]any{"type": "response.function_call_arguments.done", "arguments": test.argsDone})
			emit(map[string]any{"type": "response.output_item.done", "item": item(test.itemDone)})
			emit(map[string]any{"type": "response.completed", "response": map[string]any{"output": []any{item(test.completed)}}})
			response, err := parseResponsesStream(strings.NewReader(stream.String()), nil)
			if test.want == "" {
				if err == nil || len(response.Message.ToolCalls) != 0 {
					t.Fatalf("malformed call: %+v, %v", response, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			calls := response.Message.ToolCalls
			if len(calls) != 1 || string(calls[0].Arguments) != test.want {
				t.Fatalf("executed calls = %+v, want %s", calls, test.want)
			}
			replay := responsesInput([]Message{response.Message})
			var replayed map[string]string
			if len(replay) != 1 {
				t.Fatalf("replay = %+v", replay)
			}
			if err := json.Unmarshal(replay[0].(json.RawMessage), &replayed); err != nil {
				t.Fatal(err)
			}
			if replayed["arguments"] != test.want || replayed["call_id"] != calls[0].ID || replayed["id"] != "item1" || replayed["status"] != "completed" {
				t.Fatalf("replayed call = %+v, want arguments %s", replayed, test.want)
			}
		})
	}
}

func TestResponsesParallelCallsWithSparseCompletedOutput(t *testing.T) {
	stream := chatStream(
		`data: {"type":"response.output_item.added","output_index":2,"item":{"type":"function_call","id":"itemA","call_id":"a","name":"read"}}`,
		`data: {"type":"response.output_item.added","output_index":2,"item":{"type":"function_call","id":"itemB","call_id":"b","name":"read"}}`,
		`data: {"type":"response.function_call_arguments.delta","item_id":"itemB","delta":"{\"path\":\"B\"}"}`,
		`data: {"type":"response.function_call_arguments.delta","item_id":"itemA","delta":"{\"path\":\"A\"}"}`,
		`data: {"type":"response.completed","response":{"output":[{"type":"reasoning","encrypted_content":"opaque"},{"type":"function_call","call_id":"a","name":"read","arguments":"{}"}]}}`,
	)
	res, err := parseResponsesStream(strings.NewReader(stream), nil)
	if err != nil {
		t.Fatal(err)
	}
	calls := res.Message.ToolCalls
	if len(calls) != 2 || calls[0].ID != "a" || string(calls[0].Arguments) != `{"path":"A"}` || calls[1].ID != "b" || string(calls[1].Arguments) != `{"path":"B"}` {
		t.Fatalf("calls = %+v", calls)
	}
	var replay []map[string]string
	if err := json.Unmarshal(res.Message.ReasoningDetails, &replay); err != nil {
		t.Fatal(err)
	}
	if len(replay) != 3 || replay[0]["encrypted_content"] != "opaque" || replay[2]["id"] != "itemB" {
		t.Fatalf("replay = %+v", replay)
	}
	for i, call := range calls {
		if replay[i+1]["arguments"] != string(call.Arguments) || replay[i+1]["call_id"] != call.ID {
			t.Fatalf("replay = %+v", replay)
		}
	}
}

func TestResponsesInputReconstructsChatToolHistory(t *testing.T) {
	for _, test := range []struct{ name, protocol, details string }{
		{"legacy Ember chat reasoning", "", `[{"type":"reasoning.encrypted","format":"openai-responses-v1","data":"opaque"}]`},
		{"tagged chat reasoning", openCodeGoChatRoute, `[{"type":"reasoning","id":"chat-provider-id"}]`},
		{"empty legacy details", "", `[]`},
	} {
		t.Run(test.name, func(t *testing.T) {
			messages := []Message{
				{Role: "system", Content: "Assist"},
				{Role: "user", Content: "Inspect"},
				{Role: "assistant", Content: "Checking", ReplayProtocol: test.protocol, ReasoningDetails: json.RawMessage(test.details),
					ToolCalls: []ToolCall{{ID: "call-1", Name: "list", Arguments: json.RawMessage(`{"path":"."}`)}}},
				{Role: "tool", ToolCallID: "call-1", Content: "README.md"},
			}
			wire, err := json.Marshal(responsesInput(messages))
			if err != nil {
				t.Fatal(err)
			}
			var items []struct {
				Role, Type, Name, Arguments, Output string
				CallID                              string `json:"call_id"`
				Content                             []struct{ Type, Text string }
			}
			if err := json.Unmarshal(wire, &items); err != nil {
				t.Fatal(err)
			}
			if len(items) != 5 || items[2].Role != "assistant" || len(items[2].Content) != 1 ||
				items[2].Content[0].Type != "output_text" || items[2].Content[0].Text != "Checking" ||
				items[3].Type != "function_call" || items[3].Name != "list" || items[3].Arguments != `{"path":"."}` ||
				items[4].Type != "function_call_output" || items[4].Output != "README.md" ||
				items[3].CallID != "call-1" || items[4].CallID != items[3].CallID {
				t.Fatalf("incorrect tool history: %s", wire)
			}
		})
	}
}
