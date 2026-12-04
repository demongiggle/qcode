package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"qcode/internal/llm"
	"qcode/internal/prompt"
	"qcode/internal/tools"
	"qcode/internal/trace"
	"qcode/internal/tui"
)

type fakeProvider struct{ calls int }

type lifecycleWriter struct {
	bytes.Buffer
	begins         int
	ends           int
	thinkingBegins int
	thinkingEnds   int
}

type groupedLifecycleWriter struct{ lifecycleWriter }

func (*groupedLifecycleWriter) OutputGroupsEnabled() bool { return true }

type diffLifecycleWriter struct {
	lifecycleWriter
	diffs []string
}

func (w *diffLifecycleWriter) DiffEnabled() bool { return true }
func (w *diffLifecycleWriter) WriteDiff(diff string) {
	w.diffs = append(w.diffs, diff)
}

func (w *lifecycleWriter) BeginResponse() { w.begins++ }
func (w *lifecycleWriter) EndResponse()   { w.ends++ }
func (w *lifecycleWriter) BeginThinking() { w.thinkingBegins++ }
func (w *lifecycleWriter) EndThinking() {
	w.thinkingEnds++
	w.WriteByte('\n')
}

type responseProvider struct{}

type thinkingProvider struct{}

type repeatingProvider struct{ calls int }

type scriptedProvider struct {
	calls    int
	sequence []llm.ToolCall
	requests []llm.Request
}

type observingStreamProvider struct {
	terminal     *bytes.Buffer
	afterToken   string
	afterNewline string
}

type cancelBeforeToolProvider struct {
	calls  int
	cancel context.CancelFunc
}

type cancelWithFinalResponseProvider struct {
	cancel context.CancelFunc
}

type modelProvider struct {
	requestedModel string
}

type imageProvider struct {
	requests []llm.Request
}

type skillProvider struct{ calls int }

type whitespaceToolProvider struct{ calls int }

type dynamicMaxStepsProvider struct {
	calls   int
	started chan struct{}
	release chan struct{}
}

type skillToolset struct{}

type endTurnProvider struct{ calls int }

type endTurnToolset struct{}

func (p *endTurnProvider) Name() string { return "end-turn" }
func (p *endTurnProvider) Complete(_ context.Context, _ llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	p.calls++
	if p.calls > 1 {
		panic("agent requested another model turn after end-turn tool")
	}
	return llm.Response{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{Name: "background"}}}}, nil
}

func (*endTurnToolset) Schemas() []llm.Tool {
	return []llm.Tool{{Name: "background"}}
}

func (*endTurnToolset) EnabledSchemas() []llm.Tool {
	return []llm.Tool{{Name: "background"}}
}

func (*endTurnToolset) ExecuteDetailed(context.Context, llm.ToolCall) (llm.ToolResult, error) {
	return llm.ToolResult{Output: "background accepted", EndTurn: true}, nil
}

func (*skillToolset) Schemas() []llm.Tool {
	return []llm.Tool{{Name: "skill"}}
}

func (*skillToolset) EnabledSchemas() []llm.Tool {
	return []llm.Tool{{Name: "skill"}}
}

func (*skillToolset) ExecuteDetailed(_ context.Context, _ llm.ToolCall) (llm.ToolResult, error) {
	return llm.ToolResult{Output: "skill instructions"}, nil
}

func (p *dynamicMaxStepsProvider) Name() string { return "dynamic-max-steps" }
func (p *dynamicMaxStepsProvider) Complete(ctx context.Context, _ llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	p.calls++
	if p.calls == 1 {
		close(p.started)
		select {
		case <-p.release:
		case <-ctx.Done():
			return llm.Response{}, ctx.Err()
		}
		return llm.Response{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "step-one", Name: "skill"}}}}, nil
	}
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "done"}}, nil
}

func (p *responseProvider) Name() string { return "response" }
func (p *responseProvider) Complete(_ context.Context, _ llm.Request, onText llm.StreamCallback) (llm.Response, error) {
	onText(llm.StreamEvent{Kind: llm.StreamOutput, Text: "first"})
	onText(llm.StreamEvent{Kind: llm.StreamOutput, Text: " "})
	onText(llm.StreamEvent{Kind: llm.StreamOutput, Text: "answer"})
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "first answer"}}, nil
}

func (p *thinkingProvider) Name() string { return "thinking" }
func (p *thinkingProvider) Complete(_ context.Context, _ llm.Request, onText llm.StreamCallback) (llm.Response, error) {
	onText(llm.StreamEvent{Kind: llm.StreamThinking, Text: "considering"})
	onText(llm.StreamEvent{Kind: llm.StreamOutput, Text: "finished"})
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "finished"}}, nil
}

func (p *repeatingProvider) Name() string { return "repeating" }
func (p *repeatingProvider) Complete(_ context.Context, _ llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	p.calls++
	return llm.Response{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
		ID: "repeat", Name: "read", Arguments: json.RawMessage(`{"path":"same.txt"}`),
	}}}}, nil
}

func (p *scriptedProvider) Name() string { return "scripted" }
func (p *scriptedProvider) Complete(_ context.Context, request llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	p.calls++
	p.requests = append(p.requests, request)
	if p.calls > len(p.sequence) {
		return llm.Response{Message: llm.Message{Role: "assistant", Content: "done"}}, nil
	}
	call := p.sequence[p.calls-1]
	call.ID = fmt.Sprintf("call-%d", p.calls)
	return llm.Response{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{call}}}, nil
}

func (p *observingStreamProvider) Name() string { return "observing" }
func (p *observingStreamProvider) Complete(_ context.Context, _ llm.Request, onText llm.StreamCallback) (llm.Response, error) {
	onText(llm.StreamEvent{Kind: llm.StreamThinking, Text: "thought"})
	p.afterToken = p.terminal.String()
	onText(llm.StreamEvent{Kind: llm.StreamOutput, Text: "answer\nnext"})
	p.afterNewline = p.terminal.String()
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "answer\nnext", Thinking: "thought"}}, nil
}

func (p *fakeProvider) Name() string { return "fake" }
func (p *fakeProvider) Complete(_ context.Context, request llm.Request, onText llm.StreamCallback) (llm.Response, error) {
	p.calls++
	if p.calls == 1 {
		return llm.Response{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "one", Name: "write", Arguments: json.RawMessage(`{"path":"result.txt","content":"done"}`)}}}}, nil
	}
	last := request.Messages[len(request.Messages)-1]
	if last.Role != "tool" {
		panic("missing tool result")
	}
	onText(llm.StreamEvent{Kind: llm.StreamOutput, Text: "finished"})
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "finished"}}, nil
}

func (p *cancelBeforeToolProvider) Name() string { return "cancel-before-tool" }
func (p *cancelBeforeToolProvider) Complete(_ context.Context, _ llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	p.calls++
	if p.calls > 1 {
		panic("agent requested another model turn after cancellation")
	}
	p.cancel()
	return llm.Response{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
		ID: "cancelled", Name: "write", Arguments: json.RawMessage(`{"path":"result.txt","content":"nope"}`),
	}}}}, nil
}

func (p *cancelWithFinalResponseProvider) Name() string { return "cancel-with-final-response" }
func (p *cancelWithFinalResponseProvider) Complete(_ context.Context, _ llm.Request, onText llm.StreamCallback) (llm.Response, error) {
	onText(llm.StreamEvent{Kind: llm.StreamOutput, Text: "partial answer"})
	p.cancel()
	onText(llm.StreamEvent{Kind: llm.StreamOutput, Text: "stale output"})
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "stale output"}}, nil
}

func (p *modelProvider) Name() string { return "models" }
func (p *modelProvider) Models(context.Context) ([]string, error) {
	return []string{"zeta", "alpha"}, nil
}
func (p *modelProvider) Complete(_ context.Context, request llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	p.requestedModel = request.Model
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "done"}}, nil
}

func (*imageProvider) Name() string { return "image" }
func (p *imageProvider) Complete(_ context.Context, request llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	request.Messages = append([]llm.Message(nil), request.Messages...)
	p.requests = append(p.requests, request)
	if len(p.requests) == 1 {
		return llm.Response{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{
			{ID: "image-1", Name: "view_image", Arguments: json.RawMessage(`{"path":"screen.png"}`)},
			{ID: "list-1", Name: "list", Arguments: json.RawMessage(`{"path":"."}`)},
		}}}, nil
	}
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "seen"}}, nil
}

func (p *skillProvider) Name() string { return "skill" }
func (p *skillProvider) Complete(_ context.Context, _ llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	p.calls++
	if p.calls == 1 {
		return llm.Response{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
			Name: "skill", Arguments: json.RawMessage(`{"name":"review"}`),
		}}}}, nil
	}
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "done"}}, nil
}

func (p *whitespaceToolProvider) Name() string { return "whitespace-tool" }
func (p *whitespaceToolProvider) Complete(_ context.Context, _ llm.Request, onText llm.StreamCallback) (llm.Response, error) {
	p.calls++
	if p.calls == 1 {
		onText(llm.StreamEvent{Kind: llm.StreamOutput, Text: "\n\n"})
		return llm.Response{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
			Name: "skill", Arguments: json.RawMessage(`{"name":"review"}`),
		}}}}, nil
	}
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "done"}}, nil
}

func TestAgentEmitsActivityWhenSkillIsLoaded(t *testing.T) {
	provider := &skillProvider{}
	var output, events bytes.Buffer
	runner := New(provider, "test", &skillToolset{}, trace.New(&events, false), &output, 2)
	if err := runner.Run(context.Background(), "review this"); err != nil {
		t.Fatal(err)
	}
	if got := output.String(); got != "" {
		t.Fatalf("assistant output = %q", got)
	}
	if !strings.Contains(events.String(), "Loaded skill review") {
		t.Fatalf("activity = %q", events.String())
	}
	if !strings.Contains(events.String(), "skill instructions") {
		t.Fatalf("tool output preview = %q", events.String())
	}
}

func TestAgentDropsWhitespaceOnlyProviderPaddingBeforeToolActivity(t *testing.T) {
	provider := &whitespaceToolProvider{}
	var output, events bytes.Buffer
	runner := New(provider, "test", &skillToolset{}, trace.New(&events, false), &output, 2)
	if err := runner.Run(context.Background(), "review this"); err != nil {
		t.Fatal(err)
	}
	if got := output.String(); got != "" {
		t.Fatalf("visible response = %q; want no visible provider padding", got)
	}
	if strings.Contains(events.String(), "\n\n") {
		t.Fatalf("provider padding created a blank activity row: %q", events.String())
	}
}

func TestAgentMarksResponseBoundaries(t *testing.T) {
	registry, err := tools.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	provider := &responseProvider{}
	var output lifecycleWriter
	var events bytes.Buffer
	runner := New(provider, "test", registry, trace.New(&events, false), &output, 1)
	if err := runner.Run(context.Background(), "respond"); err != nil {
		t.Fatal(err)
	}
	if output.begins != 1 || output.ends != 1 {
		t.Fatalf("boundaries = %d/%d", output.begins, output.ends)
	}
	if output.String() != "first answer\n" {
		t.Fatalf("output = %q", output.String())
	}
}

func TestAgentMaxStepsCanChangeWhileRunning(t *testing.T) {
	provider := &dynamicMaxStepsProvider{started: make(chan struct{}), release: make(chan struct{})}
	runner := New(provider, "test", &skillToolset{}, trace.New(io.Discard, false), io.Discard, 1)
	if current, maximum := runner.StepProgress(); current != 0 || maximum != 1 {
		t.Fatalf("initial step progress = %d/%d, want 0/1", current, maximum)
	}
	done := make(chan error, 1)
	go func() { done <- runner.Run(context.Background(), "continue") }()

	<-provider.started
	if current, maximum := runner.StepProgress(); current != 1 || maximum != 1 {
		t.Fatalf("running step progress = %d/%d, want 1/1", current, maximum)
	}
	runner.SetMaxSteps(2)
	close(provider.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if provider.calls != 2 || runner.MaxSteps() != 2 {
		t.Fatalf("provider calls = %d, max steps = %d; want 2 and 2", provider.calls, runner.MaxSteps())
	}
	if current, maximum := runner.StepProgress(); current != 0 || maximum != 2 {
		t.Fatalf("final step progress = %d/%d, want 0/2", current, maximum)
	}
}

func TestAgentReportsActionableMaxStepsMessage(t *testing.T) {
	provider := &repeatingProvider{}
	runner := New(provider, "test", &skillToolset{}, trace.New(io.Discard, false), io.Discard, 2)

	err := runner.Run(context.Background(), "keep going")
	want := `Reached the maximum of 2 model steps. You can say "continue" to keep working, or use /maxsteps <NUM> to increase the limit.`
	if err == nil || err.Error() != want {
		t.Fatalf("max-steps error = %v, want %q", err, want)
	}
}

func TestAgentResetSessionDiscardsConversationHistory(t *testing.T) {
	for _, sandbox := range []bool{false, true} {
		name := "outside sandbox"
		if sandbox {
			name = "inside sandbox"
		}
		t.Run(name, func(t *testing.T) {
			registry, err := tools.NewWithOptions(t.TempDir(), tools.Options{Sandbox: sandbox, BubblewrapPath: "/unused/bwrap"})
			if err != nil {
				t.Fatal(err)
			}
			provider := &responseProvider{}
			var output, events bytes.Buffer
			runner := New(provider, "test", registry, trace.New(&events, false), &output, 1)
			if err := runner.Run(context.Background(), "remember this"); err != nil {
				t.Fatal(err)
			}
			if len(runner.messages) != 3 {
				t.Fatalf("message count before reset = %d, want 3", len(runner.messages))
			}

			runner.ToggleTool("web_fetch", sandbox)
			runner.ToggleTool("web_search", sandbox)
			runner.ResetSession()
			for _, name := range []string{"web_fetch", "web_search"} {
				if runner.ToolEnabled(name) == sandbox {
					t.Fatalf("%s enabled after a new session = %v, want %v", name, runner.ToolEnabled(name), !sandbox)
				}
			}

			if len(runner.messages) != 1 || runner.messages[0].Role != "system" || runner.messages[0].Content != prompt.System+prompt.TodoSuffix {
				t.Fatalf("messages after reset = %#v, want only the system prompt", runner.messages)
			}
		})
	}
}

func TestAgentAddsLoadedImageAsUserInput(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "screen.png"), []byte("\x89PNG\r\n\x1a\nimage-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	registry, err := tools.New(root)
	if err != nil {
		t.Fatal(err)
	}
	provider := &imageProvider{}
	var output, events bytes.Buffer
	runner := New(provider, "vision", registry, trace.New(&events, false), &output, 2)

	if err := runner.Run(context.Background(), "describe screen.png"); err != nil {
		t.Fatal(err)
	}

	if len(provider.requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(provider.requests))
	}
	messages := provider.requests[1].Messages
	if len(messages) != 6 || messages[3].Role != "tool" || messages[4].Role != "tool" || messages[5].Role != "user" || len(messages[5].Images) != 1 {
		t.Fatalf("second request messages = %#v", messages)
	}
	if messages[5].Images[0].MediaType != "image/png" {
		t.Fatalf("image = %#v", messages[5].Images[0])
	}
	for _, message := range messages {
		if strings.Contains(message.Content, "Viewed screen.png") || strings.Contains(message.Content, "Listed .") {
			t.Fatalf("activity leaked into model context: %#v", messages)
		}
	}
}

func TestAgentListsAndChangesProviderModel(t *testing.T) {
	registry, err := tools.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	provider := &modelProvider{}
	var output, events bytes.Buffer
	runner := New(provider, "old", registry, trace.New(&events, false), &output, 1)
	models, err := runner.ListModels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(models, ",") != "alpha,zeta" {
		t.Fatalf("models = %v", models)
	}
	if err := (settingsEditor{runner}).SetModel("alpha", "", 0); err != nil {
		t.Fatal(err)
	}
	if err := runner.Run(context.Background(), "use it"); err != nil {
		t.Fatal(err)
	}
	if provider.requestedModel != "alpha" {
		t.Fatalf("requested model = %q", provider.requestedModel)
	}
}

func TestAgentMarksThinkingBoundaries(t *testing.T) {
	registry, err := tools.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var output lifecycleWriter
	var events bytes.Buffer
	runner := New(&thinkingProvider{}, "test", registry, trace.New(&events, false), &output, 1)
	if err := runner.Run(context.Background(), "respond"); err != nil {
		t.Fatal(err)
	}
	if output.thinkingBegins != 1 || output.thinkingEnds != 1 {
		t.Fatalf("thinking boundaries = %d/%d", output.thinkingBegins, output.thinkingEnds)
	}
	if output.String() != "considering\nfinished\n" {
		t.Fatalf("output = %q", output.String())
	}
}

func TestAgentKeepsWaitingUntilBufferedOutputIsVisible(t *testing.T) {
	registry, err := tools.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var terminal bytes.Buffer
	provider := &observingStreamProvider{terminal: &terminal}
	logger := trace.NewAnimated(&terminal, false)
	logger.SetVerbose(false)
	output := tui.NewMarkdownWriter(&terminal, false, 80)
	runner := New(provider, "test", registry, logger, output, 1)
	if err := runner.Run(context.Background(), "respond"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(provider.afterToken, "Waiting (") || strings.Contains(provider.afterToken, "thought") {
		t.Fatalf("after partial token = %q", provider.afterToken)
	}
	first := strings.LastIndex(provider.afterNewline, "answer\n")
	waiting := strings.LastIndex(provider.afterNewline, "Waiting (")
	if first < 0 || waiting < first {
		t.Fatalf("waiting was not repainted below streamed line: %q", provider.afterNewline)
	}
	if got := terminal.String(); !strings.Contains(got, "thought\n") || !strings.Contains(got, "answer\n") || !strings.Contains(got, "next\n") {
		t.Fatalf("final output = %q", got)
	}
}

func TestAgentRunsToolsUntilFinalResponse(t *testing.T) {
	registry, err := tools.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	provider := &fakeProvider{}
	var output, events bytes.Buffer
	runner := New(provider, "test", registry, trace.New(&events, false), &output, 4)
	if err := runner.Run(context.Background(), "create it"); err != nil {
		t.Fatal(err)
	}
	if provider.calls != 2 {
		t.Fatalf("provider calls = %d", provider.calls)
	}
	if output.String() != "finished\n" {
		t.Fatalf("output = %q", output.String())
	}
	for _, expected := range []string{"start llm fake", "start tool write"} {
		if !bytes.Contains(events.Bytes(), []byte(expected)) {
			t.Errorf("events missing %q:\n%s", expected, events.String())
		}
	}
	if bytes.Contains(events.Bytes(), []byte("end llm")) || bytes.Contains(events.Bytes(), []byte("end tool")) {
		t.Errorf("events contain separate end entries:\n%s", events.String())
	}
}

func TestAgentEndsTurnAfterBackgroundTool(t *testing.T) {
	provider := &endTurnProvider{}
	var events bytes.Buffer
	runner := New(provider, "test", &endTurnToolset{}, trace.New(&events, false), io.Discard, 4)
	if err := runner.Run(context.Background(), "start background work"); err != nil {
		t.Fatal(err)
	}
	if provider.calls != 1 {
		t.Fatalf("provider calls = %d, want one", provider.calls)
	}
	if runner.LastResponse() != "background accepted" {
		t.Fatalf("last response = %q", runner.LastResponse())
	}
	if !strings.Contains(events.String(), "background accepted") {
		t.Fatalf("activity = %q", events.String())
	}
}

func TestAgentStopsAfterCancelledTool(t *testing.T) {
	root := t.TempDir()
	registry, err := tools.New(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	provider := &cancelBeforeToolProvider{cancel: cancel}
	var output, events bytes.Buffer
	runner := New(provider, "test", registry, trace.New(&events, false), &output, 4)
	err = runner.Run(ctx, "cancel it")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("run error = %v, want context cancellation", err)
	}
	if provider.calls != 1 {
		t.Fatalf("provider calls = %d, want 1", provider.calls)
	}
	if _, statErr := os.Stat(filepath.Join(root, "result.txt")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("cancelled tool created a file: %v", statErr)
	}
}

func TestAgentTreatsCancelledProviderResponseAsCancellation(t *testing.T) {
	registry, err := tools.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	provider := &cancelWithFinalResponseProvider{cancel: cancel}
	var output groupedLifecycleWriter
	var events bytes.Buffer
	runner := New(provider, "test", registry, trace.New(&events, false), &output, 1)
	err = runner.Run(ctx, "cancel it")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("run error = %v, want context cancellation", err)
	}
	// Flush the partial line and suppress the stale chunk. The grouped writer
	// owns transcript spacing, including at the end of a cancelled response.
	if got := output.String(); got != "partial answer" || output.ends != 1 {
		t.Fatalf("output = %q, EndResponse calls = %d", got, output.ends)
	}
}

func TestAgentRendersInteractiveFileDiff(t *testing.T) {
	registry, err := tools.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	provider := &fakeProvider{}
	var output diffLifecycleWriter
	var events bytes.Buffer
	runner := New(provider, "test", registry, trace.New(&events, false), &output, 4)
	if err := runner.Run(context.Background(), "create it"); err != nil {
		t.Fatal(err)
	}
	if len(output.diffs) != 1 || !strings.Contains(output.diffs[0], "+done") {
		t.Fatalf("diffs = %#v", output.diffs)
	}
	if output.String() != "finished\n" {
		t.Fatalf("response output = %q", output.String())
	}
}

func TestAgentStopsRepeatedIdenticalToolCallsEarly(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "same.txt"), []byte("same"), 0o644); err != nil {
		t.Fatal(err)
	}
	registry, err := tools.New(root)
	if err != nil {
		t.Fatal(err)
	}
	provider := &repeatingProvider{}
	var output, events bytes.Buffer
	runner := New(provider, "test", registry, trace.New(&events, false), &output, 32)
	err = runner.Run(context.Background(), "repeat forever")
	if err == nil || !strings.Contains(err.Error(), `tool "read" was requested unchanged 3 times`) {
		t.Fatalf("error = %v", err)
	}
	if provider.calls != 3 {
		t.Fatalf("provider calls = %d", provider.calls)
	}
	if bytes.Count(events.Bytes(), []byte("start tool read")) != 2 {
		t.Fatalf("tool events:\n%s", events.String())
	}
}

func TestAgentAddsOneShotRecoveryInstructionAfterRepeatedToolCall(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "same.txt"), []byte("same"), 0o644); err != nil {
		t.Fatal(err)
	}
	registry, err := tools.New(root)
	if err != nil {
		t.Fatal(err)
	}
	read := llm.ToolCall{Name: "read", Arguments: json.RawMessage(`{"path":"same.txt"}`)}
	list := llm.ToolCall{Name: "list", Arguments: json.RawMessage(`{"path":"."}`)}
	provider := &scriptedProvider{sequence: []llm.ToolCall{read, read, list}}
	var output, events bytes.Buffer
	runner := New(provider, "test", registry, trace.New(&events, false), &output, 8)
	if err := runner.Run(context.Background(), "inspect the workspace"); err != nil {
		t.Fatal(err)
	}
	if len(provider.requests) != 4 {
		t.Fatalf("provider requests = %d, want 4", len(provider.requests))
	}
	if strings.Contains(provider.requests[0].Messages[0].Content, "Recovery notice:") || strings.Contains(provider.requests[1].Messages[0].Content, "Recovery notice:") {
		t.Fatal("recovery instruction was sent before the repeated call")
	}
	if !strings.Contains(provider.requests[2].Messages[0].Content, "Recovery notice: the tool \"read\" has been requested with unchanged arguments 2 times") {
		t.Fatalf("recovery instruction = %q", provider.requests[2].Messages[0].Content)
	}
	if strings.Contains(provider.requests[3].Messages[0].Content, "Recovery notice:") {
		t.Fatal("recovery instruction was not one-shot")
	}
}

func TestAgentDetectsIdenticalCallsAcrossReadOnlyInterleaving(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "same.txt"), []byte("same"), 0o644); err != nil {
		t.Fatal(err)
	}
	registry, err := tools.New(root)
	if err != nil {
		t.Fatal(err)
	}
	read := llm.ToolCall{Name: "read", Arguments: json.RawMessage(`{"path":"same.txt"}`)}
	list := llm.ToolCall{Name: "list", Arguments: json.RawMessage(`{"path":"."}`)}
	provider := &scriptedProvider{sequence: []llm.ToolCall{read, list, read, list, read}}
	var output, events bytes.Buffer
	runner := New(provider, "test", registry, trace.New(&events, false), &output, 16)
	err = runner.Run(context.Background(), "loop")
	if err == nil || !strings.Contains(err.Error(), `tool "read" was requested unchanged 3 times`) {
		t.Fatalf("error = %v", err)
	}
	if bytes.Count(events.Bytes(), []byte("start tool read")) != 2 || bytes.Count(events.Bytes(), []byte("start tool list")) != 2 {
		t.Fatalf("tool events:\n%s", events.String())
	}
}

func TestAgentAllowsRepeatedReadAfterWorkspaceChange(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "same.txt"), []byte("same"), 0o644); err != nil {
		t.Fatal(err)
	}
	registry, err := tools.New(root)
	if err != nil {
		t.Fatal(err)
	}
	read := llm.ToolCall{Name: "read", Arguments: json.RawMessage(`{"path":"same.txt"}`)}
	write := llm.ToolCall{Name: "write", Arguments: json.RawMessage(`{"path":"same.txt","content":"changed"}`)}
	provider := &scriptedProvider{sequence: []llm.ToolCall{read, read, write, read, read}}
	var output, events bytes.Buffer
	runner := New(provider, "test", registry, trace.New(&events, false), &output, 16)
	if err := runner.Run(context.Background(), "inspect, change, inspect"); err != nil {
		t.Fatal(err)
	}
	if provider.calls != 6 {
		t.Fatalf("provider calls = %d", provider.calls)
	}
}
