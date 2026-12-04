package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qcode/internal/llm"
	"qcode/internal/prompt"
	"qcode/internal/trace"
)

type managerProvider struct{}

func (*managerProvider) Name() string { return "manager-test" }
func (*managerProvider) Complete(ctx context.Context, request llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	prompt := request.Messages[len(request.Messages)-1].Content
	switch prompt {
	case "block":
		<-ctx.Done()
		return llm.Response{}, ctx.Err()
	case "fail":
		return llm.Response{}, errors.New("provider failed")
	case "long":
		return llm.Response{Message: llm.Message{Role: "assistant", Content: strings.Repeat("result", 1000)}}, nil
	default:
		return llm.Response{Message: llm.Message{Role: "assistant", Content: "handled " + prompt}}, nil
	}
}

type managerToolset struct{ state string }

func (*managerToolset) Schemas() []llm.Tool        { return nil }
func (*managerToolset) EnabledSchemas() []llm.Tool { return nil }
func (*managerToolset) ExecuteDetailed(context.Context, llm.ToolCall) (llm.ToolResult, error) {
	return llm.ToolResult{}, nil
}
func (t *managerToolset) SaveTools() json.RawMessage {
	if t.state == "" {
		return nil
	}
	data, _ := json.Marshal(t.state)
	return data
}
func (t *managerToolset) RestoreTools(data json.RawMessage) error {
	if len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, &t.state)
}

func newTestManager(t *testing.T, maximum int) *AgentManager {
	t.Helper()
	manager := NewAgentManager(context.Background(), maximum)
	manager.SetFactory(func(id, name, model string, main bool) (*Agent, error) {
		toolset := manager.WrapToolset(id, &managerToolset{}, main)
		return New(&managerProvider{}, model, toolset, trace.New(io.Discard, false), io.Discard, 4), nil
	})
	if _, err := manager.CreateMain("main-model"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Shutdown)
	return manager
}

func TestManagerSchemasEncodeParameterlessRequiredAsEmptyArray(t *testing.T) {
	var listAgents llm.Tool
	for _, tool := range managerSchemas() {
		if tool.Name == "list_agents" {
			listAgents = tool
			break
		}
	}
	required, ok := listAgents.Parameters["required"].([]string)
	if !ok || required == nil || len(required) != 0 {
		t.Fatalf("list_agents required = %#v, want empty []string", listAgents.Parameters["required"])
	}
	data, err := json.Marshal(listAgents.Parameters)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"required":null`) {
		t.Fatalf("schema serializes a null required list: %s", data)
	}
}

func waitManagerStatus(t *testing.T, manager *AgentManager, id string, want Status) AgentSummary {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		summary, err := manager.Summary(id)
		if err != nil {
			t.Fatal(err)
		}
		if summary.Status == want {
			return summary
		}
		select {
		case <-manager.Events():
		case <-deadline:
			t.Fatalf("agent %s status = %s, want %s", id, summary.Status, want)
		}
	}
}

func TestAgentManagerLifecycleAndReuse(t *testing.T) {
	manager := newTestManager(t, 2)
	created, err := manager.Create("worker-model")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Create("overflow"); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("limit error = %v", err)
	}

	if err := manager.Start(created.ID, "first"); err != nil {
		t.Fatal(err)
	}
	completed := waitManagerStatus(t, manager, created.ID, StatusCompleted)
	if completed.LastOutcome != "handled first" {
		t.Fatalf("outcome = %q", completed.LastOutcome)
	}
	if err := manager.Start(created.ID, "second"); err != nil {
		t.Fatalf("completed agent was not reusable: %v", err)
	}
	completed = waitManagerStatus(t, manager, created.ID, StatusCompleted)
	if completed.LastOutcome != "handled second" {
		t.Fatalf("second outcome = %q", completed.LastOutcome)
	}
	if err := manager.Close(created.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := manager.Agent(created.ID); ok {
		t.Fatal("closed agent still retained its runner")
	}
}

type promptUsageProvider struct{ release chan struct{} }

func (*promptUsageProvider) Name() string { return "prompt-usage" }

func (p *promptUsageProvider) Complete(ctx context.Context, request llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	last := request.Messages[len(request.Messages)-1]
	response := llm.Response{Message: llm.Message{Role: "assistant", Content: "done"}}
	switch {
	case last.Role == "tool":
		response.Usage = llm.NewUsage(llm.IntPtr(60), llm.IntPtr(20), llm.IntPtr(30), nil, nil, llm.IntPtr(5))
	case last.Content == "use a tool":
		select {
		case <-p.release:
		case <-ctx.Done():
			return llm.Response{}, ctx.Err()
		}
		response.Message = llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "tool-1", Name: "list_agents", Arguments: json.RawMessage(`{}`)}}}
		response.Usage = llm.NewUsage(llm.IntPtr(30), llm.IntPtr(10), nil, nil, nil, nil)
	case last.Content == "partial usage":
		response.Usage = llm.NewUsage(llm.IntPtr(100), nil, nil, nil, nil, nil)
	default:
		response.Usage = llm.NewUsage(llm.IntPtr(20), llm.IntPtr(5), nil, nil, nil, nil)
	}
	return response, nil
}

func TestManagerCompletionUsageIsPerPrompt(t *testing.T) {
	provider := &promptUsageProvider{release: make(chan struct{})}
	manager := NewAgentManager(context.Background(), 1)
	t.Cleanup(manager.Shutdown)
	manager.SetFactory(func(id, name, model string, main bool) (*Agent, error) {
		tools := manager.WrapToolset(id, &managerToolset{}, main)
		return New(provider, model, tools, trace.New(io.Discard, false), io.Discard, 4), nil
	})
	if _, err := manager.CreateMain("test"); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		prompt string
		tokens *int
	}{
		{"use a tool", llm.IntPtr(30)},
		{"partial usage", nil},
		{"next prompt", llm.IntPtr(5)},
	}
	for i, test := range tests {
		submission, err := manager.Submit("main", test.prompt)
		if err != nil || submission.QueuePosition != i {
			t.Fatalf("submit %q: %+v, %v", test.prompt, submission, err)
		}
	}
	close(provider.release)

	deadline := time.After(2 * time.Second)
	for _, test := range tests {
		for {
			select {
			case event := <-manager.Events():
				if event.Agent.Status != StatusCompleted {
					continue
				}
				if event.Agent.CurrentTask != test.prompt || event.Duration <= 0 {
					t.Fatalf("unexpected completion event: %+v", event)
				}
				if test.tokens == nil {
					if event.OutputTokens != nil || event.ModelDuration != 0 {
						t.Fatalf("partial usage reported as output tokens: %+v", event)
					}
				} else if event.OutputTokens == nil || *event.OutputTokens != *test.tokens || event.ModelDuration <= 0 {
					t.Fatalf("completion for %q: want %d output tokens and positive model duration, got %+v", test.prompt, *test.tokens, event)
				}
			case <-deadline:
				t.Fatalf("no completion event for %q", test.prompt)
			}
			break
		}
	}
}

type pausedCompactProvider struct {
	started  chan struct{}
	release  chan struct{}
	requests chan llm.Request
}

func (*pausedCompactProvider) Name() string { return "paused-compact" }
func (p *pausedCompactProvider) Complete(ctx context.Context, request llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	if request.Messages[0].Content == prompt.ConversationCompact {
		close(p.started)
		select {
		case <-p.release:
			return llm.Response{Message: llm.Message{Role: "assistant", Content: "summary of first prompt"}}, nil
		case <-ctx.Done():
			return llm.Response{}, ctx.Err()
		}
	}
	p.requests <- request
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "done"}}, nil
}

func TestManagerCompactKeepsOtherAgentAvailableAndSerializesNextPrompt(t *testing.T) {
	provider := &pausedCompactProvider{started: make(chan struct{}), release: make(chan struct{}), requests: make(chan llm.Request, 3)}
	manager := NewAgentManager(context.Background(), 2)
	manager.SetFactory(func(id, name, model string, main bool) (*Agent, error) {
		return New(provider, model, &managerToolset{}, trace.New(io.Discard, false), io.Discard, 4), nil
	})
	if _, err := manager.CreateMain("test"); err != nil {
		t.Fatal(err)
	}
	worker, err := manager.Create("test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Shutdown)
	if err := manager.Start("main", "first prompt"); err != nil {
		t.Fatal(err)
	}
	waitManagerStatus(t, manager, "main", StatusCompleted)
	<-provider.requests

	submission, err := manager.SubmitCompact("main")
	if err != nil || submission.QueuePosition != 0 {
		t.Fatalf("compact submission = %+v, %v", submission, err)
	}
	select {
	case <-provider.started:
	case <-time.After(2 * time.Second):
		t.Fatal("compaction did not reach provider")
	}
	compacting, _ := manager.Summary("main")
	if compacting.Progress == nil || compacting.Progress.Summary != "Compacting conversation" {
		t.Fatalf("compaction progress = %+v", compacting.Progress)
	}
	if err := manager.Start(worker.ID, "other agent prompt"); err != nil {
		t.Fatal(err)
	}
	waitManagerStatus(t, manager, worker.ID, StatusCompleted)
	<-provider.requests
	queued, err := manager.Submit("main", "after compact")
	if err != nil || queued.QueuePosition != 1 {
		t.Fatalf("prompt behind compaction = %+v, %v", queued, err)
	}
	select {
	case request := <-provider.requests:
		t.Fatalf("queued prompt ran before compaction finished: %+v", request)
	default:
	}
	close(provider.release)
	deadline := time.After(2 * time.Second)
	var next llm.Request
	select {
	case next = <-provider.requests:
	case <-deadline:
		t.Fatal("queued prompt did not start")
	}
	foundSummary := false
	for _, message := range next.Messages {
		if strings.Contains(message.Content, "summary of first prompt") {
			foundSummary = true
		}
	}
	if !foundSummary {
		t.Fatal("next prompt did not receive compacted conversation")
	}
	waitManagerStatus(t, manager, "main", StatusCompleted)
}

func TestDefaultAgentLimitIsTwentyIncludingMain(t *testing.T) {
	if DefaultMaxAgents != 20 {
		t.Fatalf("DefaultMaxAgents = %d, want 20", DefaultMaxAgents)
	}
	manager := newTestManager(t, 0)
	for i := 1; i < DefaultMaxAgents; i++ {
		if _, err := manager.Create("worker-model"); err != nil {
			t.Fatalf("create agent %d: %v", i, err)
		}
	}
	if got := len(manager.List()); got != DefaultMaxAgents {
		t.Fatalf("agent count = %d, want %d", got, DefaultMaxAgents)
	}
	if _, err := manager.Create("overflow"); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("limit error = %v", err)
	}
}

func TestAgentManagerShutdownCancelsAndCleansUp(t *testing.T) {
	manager := newTestManager(t, 2)
	worker, _ := manager.Create("worker-model")
	if err := manager.Start(worker.ID, "block"); err != nil {
		t.Fatal(err)
	}
	waitManagerStatus(t, manager, worker.ID, StatusRunning)
	manager.Shutdown()
	summary, err := manager.Summary(worker.ID)
	if err != nil || summary.Status != StatusCancelled {
		t.Fatalf("shutdown summary = %+v, %v", summary, err)
	}
	if _, open := <-manager.Events(); open {
		for range manager.Events() {
		}
	}
}

func waitManagerFailure(t *testing.T, manager *AgentManager, id string) AgentSummary {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		summary, err := manager.Summary(id)
		if err != nil {
			t.Fatal(err)
		}
		if summary.Status == StatusIdle && strings.Contains(summary.Error, "provider failed") {
			return summary
		}
		select {
		case <-manager.Events():
		case <-deadline:
			t.Fatalf("agent %s did not become reusable after failure: %+v", id, summary)
		}
	}
}

func TestAgentManagerCancellationAndFailureReuse(t *testing.T) {
	manager := newTestManager(t, 2)
	worker, _ := manager.Create("worker-model")
	if err := manager.Start(worker.ID, "block"); err != nil {
		t.Fatal(err)
	}
	waitManagerStatus(t, manager, worker.ID, StatusRunning)
	if err := manager.Cancel(worker.ID); err != nil {
		t.Fatal(err)
	}
	waitManagerStatus(t, manager, worker.ID, StatusCancelled)

	if err := manager.Start(worker.ID, "fail"); err != nil {
		t.Fatal(err)
	}
	failed := waitManagerFailure(t, manager, worker.ID)
	if !strings.Contains(failed.Error, "provider failed") {
		t.Fatalf("failure = %+v", failed)
	}
	if err := manager.Start(worker.ID, "recovered"); err != nil {
		t.Fatalf("failed worker was not reusable: %v", err)
	}
	completed := waitManagerStatus(t, manager, worker.ID, StatusCompleted)
	if completed.LastOutcome != "handled recovered" || completed.Error != "" {
		t.Fatalf("recovered worker = %+v", completed)
	}

	if err := manager.Start("main", "fail"); err != nil {
		t.Fatal(err)
	}
	if failed = waitManagerFailure(t, manager, "main"); !strings.Contains(failed.Error, "provider failed") {
		t.Fatalf("main failure = %+v", failed)
	}
	if err := manager.Start("main", "recovered"); err != nil {
		t.Fatalf("failed main was not reusable: %v", err)
	}
	completed = waitManagerStatus(t, manager, "main", StatusCompleted)
	if completed.LastOutcome != "handled recovered" || completed.Error != "" {
		t.Fatalf("recovered main = %+v", completed)
	}
}

type queueProvider struct {
	started chan string
	release chan struct{}
}

func (*queueProvider) Name() string { return "queue-test" }

func (p *queueProvider) Complete(ctx context.Context, request llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	prompt := request.Messages[len(request.Messages)-1].Content
	select {
	case p.started <- prompt:
	case <-ctx.Done():
		return llm.Response{}, ctx.Err()
	}
	select {
	case <-p.release:
		return llm.Response{Message: llm.Message{Role: "assistant", Content: "handled " + prompt}}, nil
	case <-ctx.Done():
		return llm.Response{}, ctx.Err()
	}
}

func newQueueTestManager(t *testing.T, maximum int, provider *queueProvider) *AgentManager {
	t.Helper()
	manager := NewAgentManager(context.Background(), maximum)
	manager.SetFactory(func(id, name, model string, main bool) (*Agent, error) {
		return New(provider, model, manager.WrapToolset(id, &managerToolset{}, main), trace.New(io.Discard, false), io.Discard, 4), nil
	})
	if _, err := manager.CreateMain("model"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Shutdown)
	return manager
}

func waitPromptResult(t *testing.T, manager *AgentManager, requestID string) (PromptResult, error) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		result, err := manager.GetResult(requestID)
		if !errors.Is(err, ErrRequestPending) {
			return result, err
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("request %s did not complete", requestID)
	return PromptResult{}, nil
}

func TestAgentPromptQueueIsFIFO(t *testing.T) {
	provider := &queueProvider{started: make(chan string, 4), release: make(chan struct{}, 4)}
	manager := newQueueTestManager(t, 1, provider)

	first, err := manager.Submit("main", "first")
	if err != nil || first.QueuePosition != 0 {
		t.Fatalf("first submission = %+v, %v", first, err)
	}
	second, err := manager.Submit("main", "second")
	if err != nil || second.QueuePosition != 1 {
		t.Fatalf("second submission = %+v, %v", second, err)
	}
	if summary, _ := manager.Summary("main"); summary.QueueDepth != 1 {
		t.Fatalf("queue depth = %d, want 1", summary.QueueDepth)
	}
	if got := <-provider.started; got != "first" {
		t.Fatalf("first started prompt = %q", got)
	}
	select {
	case got := <-provider.started:
		t.Fatalf("queued prompt started early: %q", got)
	case <-time.After(20 * time.Millisecond):
	}
	if _, err := manager.GetResult(second.RequestID); !errors.Is(err, ErrRequestPending) {
		t.Fatalf("pending result error = %v", err)
	}

	provider.release <- struct{}{}
	if result, err := waitPromptResult(t, manager, first.RequestID); err != nil || result.Response != "handled first" {
		t.Fatalf("first result = %+v, %v", result, err)
	}
	if got := <-provider.started; got != "second" {
		t.Fatalf("second started prompt = %q", got)
	}
	provider.release <- struct{}{}
	if result, err := waitPromptResult(t, manager, second.RequestID); err != nil || result.Response != "handled second" {
		t.Fatalf("second result = %+v, %v", result, err)
	}
	if summary, _ := manager.Summary("main"); summary.QueueDepth != 0 {
		t.Fatalf("final queue depth = %d", summary.QueueDepth)
	}
}

func TestQueuedPromptsAreIndependentFIFOAndDrain(t *testing.T) {
	provider := &queueProvider{started: make(chan string, 4), release: make(chan struct{}, 4)}
	manager := newQueueTestManager(t, 1, provider)
	defer func() {
		for i := 0; i < 4; i++ {
			provider.release <- struct{}{}
		}
	}()
	first, err := manager.Submit("main", "active")
	if err != nil {
		t.Fatal(err)
	}
	second, err := manager.Submit("main", "  queued one\nline two  ")
	if err != nil {
		t.Fatal(err)
	}
	third, err := manager.Submit("main", "queued two")
	if err != nil {
		t.Fatal(err)
	}
	items := manager.QueuedPrompts("main")
	if len(items) != 2 || items[0].RequestID != second.RequestID || items[0].Prompt != "queued one\nline two" || items[1].RequestID != third.RequestID {
		t.Fatalf("queued prompts = %+v", items)
	}
	items[0].Prompt = "modified snapshot"
	if current := manager.QueuedPrompts("main"); current[0].Prompt != "queued one\nline two" {
		t.Fatalf("snapshot mutated queue: %+v", current)
	}
	provider.release <- struct{}{}
	if _, err := waitPromptResult(t, manager, first.RequestID); err != nil {
		t.Fatal(err)
	}
	items = manager.QueuedPrompts("main")
	if len(items) != 1 || items[0].RequestID != third.RequestID {
		t.Fatalf("queue after first completion = %+v", items)
	}
	provider.release <- struct{}{}
	if _, err := waitPromptResult(t, manager, second.RequestID); err != nil {
		t.Fatal(err)
	}
	provider.release <- struct{}{}
	if _, err := waitPromptResult(t, manager, third.RequestID); err != nil || len(manager.QueuedPrompts("main")) != 0 {
		t.Fatalf("queue did not drain: err=%v", err)
	}
}

func TestAgentPromptQueueContinuesAfterCancellation(t *testing.T) {
	manager := newTestManager(t, 1)
	first, err := manager.Submit("main", "block")
	if err != nil {
		t.Fatal(err)
	}
	second, err := manager.Submit("main", "after-cancel")
	if err != nil || second.QueuePosition != 1 {
		t.Fatalf("queued submission = %+v, %v", second, err)
	}
	if err := manager.Cancel("main"); err != nil {
		t.Fatal(err)
	}
	if _, err := waitPromptResult(t, manager, first.RequestID); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled result error = %v", err)
	}
	result, err := waitPromptResult(t, manager, second.RequestID)
	if err != nil || result.Response != "handled after-cancel" {
		t.Fatalf("next result = %+v, %v", result, err)
	}
}

func TestSubmitAndWaitReturnsCompleteResult(t *testing.T) {
	provider := &queueProvider{started: make(chan string, 1), release: make(chan struct{}, 1)}
	manager := newQueueTestManager(t, 1, provider)
	provider.release <- struct{}{}
	result, err := manager.SubmitAndWait(context.Background(), "main", "sync")
	if err != nil || result.Response != "handled sync" || result.RequestID == "" || result.TargetID != "main" {
		t.Fatalf("sync result = %+v, %v", result, err)
	}
}

func TestAgentPromptQueuesAreIndependent(t *testing.T) {
	provider := &queueProvider{started: make(chan string, 4), release: make(chan struct{}, 4)}
	manager := newQueueTestManager(t, 2, provider)
	worker, err := manager.Create("model")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Submit("main", "main-work"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Submit(worker.ID, "worker-work"); err != nil {
		t.Fatal(err)
	}
	started := map[string]bool{<-provider.started: true, <-provider.started: true}
	if !started["main-work"] || !started["worker-work"] {
		t.Fatalf("started prompts = %v", started)
	}
	provider.release <- struct{}{}
	provider.release <- struct{}{}
}

func TestPromptQueueLimitAndStableTargetErrors(t *testing.T) {
	provider := &queueProvider{started: make(chan string, 4), release: make(chan struct{}, 4)}
	manager := newQueueTestManager(t, 2, provider)
	manager.queueLimit = 1
	if _, err := manager.Submit("missing", "work"); !errors.Is(err, ErrUnknownAgent) {
		t.Fatalf("unknown agent error = %v", err)
	}
	worker, _ := manager.Create("model")
	if err := manager.Close(worker.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Submit(worker.ID, "work"); !errors.Is(err, ErrClosedAgent) {
		t.Fatalf("closed agent error = %v", err)
	}
	if _, err := manager.Submit("main", "first"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Submit("main", "second"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Submit("main", "overflow"); !errors.Is(err, ErrPromptQueueFull) {
		t.Fatalf("queue full error = %v", err)
	}
}

func TestPromptResultsRemainFullAndBounded(t *testing.T) {
	manager := newTestManager(t, 1)
	manager.resultLimit = 1
	first, err := manager.SubmitAndWait(context.Background(), "main", "long")
	if err != nil || len(first.Response) <= maxHandoffBytes {
		t.Fatalf("full result length = %d, err = %v", len(first.Response), err)
	}
	if summary, _ := manager.Summary("main"); len(summary.LastOutcome) > maxHandoffBytes {
		t.Fatalf("handoff length = %d", len(summary.LastOutcome))
	}
	if _, err := manager.SubmitAndWait(context.Background(), "main", "next"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.GetResult(first.RequestID); !errors.Is(err, ErrRequestNotFound) {
		t.Fatalf("evicted result error = %v", err)
	}
}

func TestCancellingOneAgentDoesNotCancelAnother(t *testing.T) {
	manager := newTestManager(t, 3)
	first, _ := manager.Create("worker-model")
	second, _ := manager.Create("worker-model")
	if err := manager.Start(first.ID, "block"); err != nil {
		t.Fatal(err)
	}
	if err := manager.Start(second.ID, "block"); err != nil {
		t.Fatal(err)
	}
	waitManagerStatus(t, manager, first.ID, StatusRunning)
	waitManagerStatus(t, manager, second.ID, StatusRunning)
	if err := manager.Cancel(first.ID); err != nil {
		t.Fatal(err)
	}
	waitManagerStatus(t, manager, first.ID, StatusCancelled)
	if summary, _ := manager.Summary(second.ID); summary.Status != StatusRunning {
		t.Fatalf("second agent status = %s, want running", summary.Status)
	}
	if err := manager.Cancel(second.ID); err != nil {
		t.Fatal(err)
	}
	waitManagerStatus(t, manager, second.ID, StatusCancelled)
}

func TestMainToolsAndBoundedRoster(t *testing.T) {
	manager := newTestManager(t, 4)
	worker, _ := manager.Create("worker-model")
	manager.mu.Lock()
	manager.sessions[worker.ID].summary.CurrentTask = strings.Repeat("task", 100)
	manager.sessions[worker.ID].summary.LastOutcome = strings.Repeat("result", 1000)
	manager.mu.Unlock()

	roster := manager.RosterContext()
	if len(roster) > maxRosterBytes || !strings.Contains(roster, worker.ID) || strings.Contains(roster, strings.Repeat("result", 1000)) {
		t.Fatalf("roster length=%d text=%q", len(roster), roster)
	}
	main, _ := manager.Agent("main")
	workerAgent, _ := manager.Agent(worker.ID)
	if !hasSchema(main.tools.EnabledSchemas(), "create_agent") || !hasSchema(main.tools.EnabledSchemas(), "consult_agents") || hasSchema(main.tools.EnabledSchemas(), "get_agent_result") || hasSchema(workerAgent.tools.EnabledSchemas(), "create_agent") || hasSchema(workerAgent.tools.EnabledSchemas(), "consult_agents") || hasSchema(workerAgent.tools.EnabledSchemas(), "get_agent_result") {
		t.Fatal("manager tools were not restricted to main")
	}
}

func TestMainCanCreateAgentWithDefaultModel(t *testing.T) {
	manager := newTestManager(t, 2)
	main, _ := manager.Agent("main")
	result, err := main.tools.ExecuteDetailed(context.Background(), llm.ToolCall{
		Name: "create_agent", Arguments: []byte(`{}`),
	})
	if err != nil || !strings.Contains(result.Output, "created agent agent-1") {
		t.Fatalf("create result = %+v, %v", result, err)
	}
	created, err := manager.Summary("agent-1")
	if err != nil {
		t.Fatal(err)
	}
	if created.Model != "main-model" || created.Status != StatusIdle {
		t.Fatalf("created agent = %+v, want main-model and idle", created)
	}
	if records := manager.WorkRecords(); len(records) != 0 {
		t.Fatalf("creating an idle agent recorded work without a task: %+v", records)
	}
}

func TestMainCanCreateAgentAndAssignTaskAsynchronously(t *testing.T) {
	manager := newTestManager(t, 2)
	main, _ := manager.Agent("main")
	started := time.Now()
	result, err := main.tools.ExecuteDetailed(context.Background(), llm.ToolCall{
		Name: "create_agent", Arguments: []byte(`{"task":"block"}`),
	})
	if err != nil || !result.EndTurn || !strings.Contains(result.Output, "accepted task asynchronously") || !strings.Contains(result.Output, "request_id=request-1") {
		t.Fatalf("create and assign result = %+v, %v", result, err)
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("create and assign waited for the child: %s", elapsed)
	}
	summary := waitManagerStatus(t, manager, "agent-1", StatusRunning)
	if summary.CurrentTask != "block" {
		t.Fatalf("created agent task = %q, want block", summary.CurrentTask)
	}
}

func TestMainCreatedAgentInheritsCapabilities(t *testing.T) {
	manager := newTestManager(t, 2)
	main, _ := manager.Agent("main")
	main.setSkillsWithContents([]prompt.SkillSummary{{Name: "review", Description: "Review code"}}, nil)
	main.SetInteractiveMode(true)
	main.SetMaxSteps(7)
	mainTools := main.tools.(*managedToolset).base.(*managerToolset)
	mainTools.state = "inherited"

	result, err := main.tools.ExecuteDetailed(context.Background(), llm.ToolCall{
		Name: "create_agent", Arguments: []byte(`{}`),
	})
	if err != nil || !strings.Contains(result.Output, "created agent agent-1") {
		t.Fatalf("create result = %+v, %v", result, err)
	}
	child, _ := manager.Agent("agent-1")
	childTools := child.tools.(*managedToolset).base.(*managerToolset)
	if childTools.state != "inherited" || child.MaxSteps() != 7 {
		t.Fatalf("child capabilities = state %q, max steps %d", childTools.state, child.MaxSteps())
	}
	if skills := child.SelectedSkills(); len(skills) != 1 || skills[0].Name != "review" {
		t.Fatalf("child skills = %+v", skills)
	}
	if !child.InteractiveMode() {
		t.Fatal("child did not inherit interactive setting")
	}
}

func TestMainCanDelegateAndObserveCompletion(t *testing.T) {
	manager := newTestManager(t, 2)
	worker, _ := manager.Create("worker-model")
	main, _ := manager.Agent("main")
	result, err := main.tools.ExecuteDetailed(context.Background(), llm.ToolCall{
		Name: "delegate_task", Arguments: []byte(`{"agent_id":"` + worker.ID + `","prompt":"inspect"}`),
	})
	if err != nil || !result.EndTurn || !strings.Contains(result.Output, "accepted") {
		t.Fatalf("delegate result = %+v, %v", result, err)
	}
	if summary := waitManagerStatus(t, manager, worker.ID, StatusCompleted); !strings.Contains(summary.LastOutcome, "handled inspect") {
		t.Fatalf("completed handoff = %+v", summary)
	}
}

type captureManagerProvider struct{ request llm.Request }

func (*captureManagerProvider) Name() string { return "capture" }
func (p *captureManagerProvider) Complete(_ context.Context, request llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	p.request = request
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "done"}}, nil
}

func TestRequestRosterIsEphemeral(t *testing.T) {
	provider := &captureManagerProvider{}
	runner := New(provider, "model", &managerToolset{}, trace.New(io.Discard, false), io.Discard, 2)
	runner.SetRequestContext(func() string { return "\nTEMPORARY ROSTER" })
	if err := runner.Run(context.Background(), "work"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(provider.request.Messages[0].Content, "TEMPORARY ROSTER") {
		t.Fatal("request did not contain dynamic roster")
	}
	if strings.Contains(runner.messages[0].Content, "TEMPORARY ROSTER") {
		t.Fatal("dynamic roster entered stored history")
	}
}

func hasSchema(schemas []llm.Tool, name string) bool {
	for _, schema := range schemas {
		if schema.Name == name {
			return true
		}
	}
	return false
}

type concurrencyToolset struct {
	active atomic.Int32
	max    atomic.Int32
	gate   chan struct{}
	once   sync.Once
}

func (*concurrencyToolset) Schemas() []llm.Tool        { return nil }
func (*concurrencyToolset) EnabledSchemas() []llm.Tool { return nil }
func (t *concurrencyToolset) ExecuteDetailed(context.Context, llm.ToolCall) (llm.ToolResult, error) {
	active := t.active.Add(1)
	for {
		previous := t.max.Load()
		if active <= previous || t.max.CompareAndSwap(previous, active) {
			break
		}
	}
	t.once.Do(func() { close(t.gate) })
	time.Sleep(20 * time.Millisecond)
	t.active.Add(-1)
	return llm.ToolResult{ChangedFiles: []string{"changed.go"}}, nil
}

func TestWorkspaceMutationsAreSerialized(t *testing.T) {
	manager := NewAgentManager(context.Background(), 2)
	base := &concurrencyToolset{gate: make(chan struct{})}
	first := manager.WrapToolset("first", base, false)
	second := manager.WrapToolset("second", base, false)
	var wg sync.WaitGroup
	for _, toolset := range []Toolset{first, second} {
		wg.Add(1)
		go func(toolset Toolset) {
			defer wg.Done()
			_, _ = toolset.ExecuteDetailed(context.Background(), llm.ToolCall{Name: "write"})
		}(toolset)
	}
	wg.Wait()
	if got := base.max.Load(); got != 1 {
		t.Fatalf("maximum concurrent mutations = %d, want 1", got)
	}
}

func TestChangedStateFiles(t *testing.T) {
	before := map[string]string{"existing.go": " M:10:100:1", "removed.go": " M:4:100:1"}
	after := map[string]string{"existing.go": " M:12:200:1", "added.go": "??:3:200:1"}
	got := changedStateFiles(before, after)
	want := []string{"added.go", "existing.go"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("changed files = %v, want %v", got, want)
	}
	if got := changedStateFiles(nil, after); got != nil {
		t.Fatalf("non-Git state produced files: %v", got)
	}
	// Pure commit (dirty -> clean) leaves working-tree files untouched, so a
	// commit-only shell task must not attribute changes (and must not
	// retrigger autoreview).
	commitBefore := map[string]string{"a.go": "M :10:100:1"}
	commitAfter := map[string]string{}
	if got := changedStateFiles(commitBefore, commitAfter); len(got) != 0 {
		t.Fatalf("commit-only produced files: %v", got)
	}
	// Pure stage (`git add`) flips only the status code with the same
	// working-tree fingerprint; not a content edit.
	stageBefore := map[string]string{"a.go": "??:10:100:1"}
	stageAfter := map[string]string{"a.go": "A :10:100:1"}
	if got := changedStateFiles(stageBefore, stageAfter); len(got) != 0 {
		t.Fatalf("stage-only produced files: %v", got)
	}
	// Deleting a clean tracked file appears as D:missing and is a real edit.
	if got := changedStateFiles(map[string]string{}, map[string]string{"del.go": " D:missing"}); len(got) != 1 || got[0] != "del.go" {
		t.Fatalf("delete produced files: %v", got)
	}
}

func TestMergeDelegationFiles(t *testing.T) {
	if got := mergeDelegationFiles(nil, nil); len(got) != 0 {
		t.Fatalf("empty merge = %v", got)
	}
	got := mergeDelegationFiles([]string{"b.go"}, []string{"a.go", "b.go", " ", ""})
	if strings.Join(got, ",") != "a.go,b.go" {
		t.Fatalf("merge = %v", got)
	}
}
