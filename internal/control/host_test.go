package control

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"qcode/internal/agent"
	"qcode/internal/llm"
	"qcode/internal/session"
	"qcode/internal/trace"
)

type hostProvider struct{}

func (*hostProvider) Name() string { return "host-test" }
func (*hostProvider) Complete(context.Context, llm.Request, llm.StreamCallback) (llm.Response, error) {
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "done"}}, nil
}

type hostBlockingProvider struct {
	started chan<- struct{}
	release <-chan struct{}
}

func (p *hostBlockingProvider) Name() string { return "host-blocking-test" }
func (p *hostBlockingProvider) Complete(ctx context.Context, _ llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	p.started <- struct{}{}
	select {
	case <-p.release:
		return llm.Response{Message: llm.Message{Role: "assistant", Content: "done"}}, nil
	case <-ctx.Done():
		return llm.Response{}, ctx.Err()
	}
}

type hostTools struct{}

func (*hostTools) Schemas() []llm.Tool        { return nil }
func (*hostTools) EnabledSchemas() []llm.Tool { return nil }
func (*hostTools) ExecuteDetailed(context.Context, llm.ToolCall) (llm.ToolResult, error) {
	return llm.ToolResult{}, nil
}

func TestHostTracksCompletionWorkRecordsAndLatestPrompt(t *testing.T) {
	host := NewHost(context.Background(), 2)
	defer host.Shutdown()
	host.SetFactory(func(id, name, model string, main bool) (*agent.Agent, error) {
		tools := host.WrapToolset(id, &hostTools{}, main)
		return agent.New(&hostProvider{}, model, tools, trace.New(io.Discard, false), io.Discard, 2), nil
	})
	if _, err := host.CreateMain("test-model"); err != nil {
		t.Fatal(err)
	}

	if _, err := host.Submit("main", "work"); err != nil {
		t.Fatal(err)
	}

	deadline := time.After(time.Second)
	completed := false
	for !completed {
		select {
		case event := <-host.Events():
			completed = event.Agent.ID == "main" && event.Agent.Status == agent.StatusCompleted
		case <-deadline:
			t.Fatal("host did not forward completion event")
		}
	}

	agents := host.List()
	if len(agents) != 1 || agents[0].Status != agent.StatusCompleted {
		t.Fatalf("agents = %+v", agents)
	}
	records := host.WorkRecords()
	if len(records) != 1 || records[0].AgentID != "main" || records[0].Prompt != "work" || records[0].Response != "done" {
		t.Fatalf("work records = %+v", records)
	}
	if host.LatestPrompt("main") != "work" {
		t.Fatal("host lost the latest completed prompt")
	}
}

func TestHostExposesQueuedPromptsToPresentation(t *testing.T) {
	host := NewHost(context.Background(), 1)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	defer func() {
		close(release)
		host.Shutdown()
	}()
	host.SetFactory(func(id, name, model string, main bool) (*agent.Agent, error) {
		tools := host.WrapToolset(id, &hostTools{}, main)
		provider := &hostBlockingProvider{started: started, release: release}
		return agent.New(provider, model, tools, trace.New(io.Discard, false), io.Discard, 2), nil
	})
	if _, err := host.CreateMain("test-model"); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Submit("main", "active prompt"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("active prompt did not start")
	}
	if _, err := host.Submit("main", "queued prompt"); err != nil {
		t.Fatal(err)
	}
	queued := host.QueuedPrompts("main")
	if host.LatestPrompt("main") != "active prompt" {
		t.Fatal("host exposed queued work as the latest received prompt")
	}
	if len(queued) != 1 || queued[0].Prompt != "queued prompt" {
		t.Fatalf("queued prompts = %+v", queued)
	}
}

func TestHostArbitratesInteractionLifecycle(t *testing.T) {
	host := NewHost(context.Background(), 1)
	defer host.Shutdown()
	host.SetFactory(func(id, name, model string, main bool) (*agent.Agent, error) {
		return agent.New(&hostProvider{}, model, &hostTools{}, trace.New(io.Discard, false), io.Discard, 2), nil
	})
	if _, err := host.CreateMain("test-model"); err != nil {
		t.Fatal(err)
	}

	request, err := host.BeginInteraction(session.Interaction{
		AgentID: "main", Kind: InteractionDirectoryApproval,
	})
	if err != nil {
		t.Fatal(err)
	}
	pending := host.PendingInteractions()
	if len(pending) != 1 || pending[0].ID != request.InteractionInfo().ID {
		t.Fatalf("pending interactions = %+v", pending)
	}
	resolution := Resolution{InteractionID: request.InteractionInfo().ID, ResolvedBy: "local-tui"}
	if err := host.ResolveInteraction(resolution); err != nil {
		t.Fatal(err)
	}
	got, err := request.Wait(context.Background())
	if err != nil || got.ResolvedBy != "local-tui" {
		t.Fatalf("wait result = %+v, err = %v", got, err)
	}
	if pending := host.PendingInteractions(); len(pending) != 0 {
		t.Fatalf("pending after resolution = %+v", pending)
	}
}

func TestHostSteeringWithdrawsOnlyOwningTaskAndRejectsLateAnswers(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	host := NewHost(context.Background(), 2)
	defer host.Shutdown()
	host.SetFactory(func(id, name, model string, main bool) (*agent.Agent, error) {
		return agent.New(&hostBlockingProvider{started: started, release: release}, model, &hostTools{}, trace.New(io.Discard, false), io.Discard, 2), nil
	})
	_, _ = host.CreateMain("test")
	sub, err := host.Submit("main", "task")
	if err != nil {
		t.Fatal(err)
	}
	<-started
	request, err := host.BeginInteraction(session.Interaction{AgentID: "main", Kind: session.InteractionQuestions})
	if err != nil {
		t.Fatal(err)
	}
	if request.InteractionInfo().TaskID != sub.RequestID {
		t.Fatal("interaction lacks owning task")
	}
	other, _ := host.Interactions().Begin(session.Interaction{AgentID: "main", TaskID: "another-task", Kind: session.InteractionQuestions})
	steer, err := host.SubmitPrompt(session.PromptSubmission{AgentID: "main", ObservedTaskID: sub.RequestID, Prompt: "new direction", Intent: session.IntentSteer})
	if err != nil {
		t.Fatal(err)
	}
	result, err := request.Wait(context.Background())
	if !errors.Is(err, ErrInteractionWithdrawn) || !result.Withdrawn {
		t.Fatalf("withdrawal=%+v %v", result, err)
	}
	if err := host.ResolveInteraction(session.Resolution{InteractionID: request.InteractionInfo().ID}); !errors.Is(err, ErrInteractionResolved) {
		t.Fatal("late answer accepted")
	}
	if _, err := host.BeginInteraction(session.Interaction{AgentID: "main", Kind: session.InteractionDirectoryApproval}); err == nil {
		t.Fatal("obsolete interaction opened after steering")
	}
	pendingInputs := host.PendingInputs("main")
	steeringEvents := host.SteeringEvents(0)
	if len(pendingInputs) != 1 || pendingInputs[0].RequestID != steer.RequestID || len(steeringEvents) != 1 {
		t.Fatalf("pendingInputs=%+v steeringEvents=%+v", pendingInputs, steeringEvents)
	}
	interactions := host.PendingInteractions()
	if len(interactions) != 1 || interactions[0].ID != other.Interaction.ID {
		t.Fatal("withdrawal crossed task boundary")
	}
	_ = host.Cancel("main")
}

func TestHostEventsForwardLifecycleCloseBarrierAndShutdown(t *testing.T) {
	host := NewHost(context.Background(), 3)
	host.SetFactory(func(id, name, model string, main bool) (*agent.Agent, error) {
		tools := host.WrapToolset(id, &hostTools{}, main)
		return agent.New(&hostProvider{}, model, tools, trace.New(io.Discard, false), io.Discard, 2), nil
	})
	if _, err := host.CreateMain("test-model"); err != nil {
		t.Fatal(err)
	}
	worker, err := host.Create("test-model")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.Submit("main", "work"); err != nil {
		t.Fatal(err)
	}

	completed := false
	closedWorker := false
	eventsDone := make(chan struct{})
	go func() {
		defer close(eventsDone)
		for event := range host.Events() {
			if event.Barrier != nil {
				close(event.Barrier)
				continue
			}
			if event.Agent.ID == "main" && event.Agent.Status == agent.StatusCompleted {
				completed = true
			}
			if event.Closed && event.Agent.ID == worker.ID {
				closedWorker = true
			}
		}
	}()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		summary, err := host.Summary("main")
		if err == nil && summary.Status == agent.StatusCompleted {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := host.Close(worker.ID); err != nil {
		t.Fatal(err)
	}
	host.FlushEvents()
	host.Shutdown()
	host.Shutdown() // Shutdown must be idempotent.

	select {
	case <-eventsDone:
	case <-time.After(time.Second):
		t.Fatal("Host.Events() channel did not close on Shutdown")
	}
	if !completed {
		t.Fatal("Host.Events() did not forward main completion")
	}
	if !closedWorker {
		t.Fatal("Host.Events() did not forward worker close event")
	}
	if ids := host.ClosedIDs(); len(ids) != 1 || ids[0] != worker.ID {
		t.Fatalf("ClosedIDs = %v, want [%s]", ids, worker.ID)
	}
}
