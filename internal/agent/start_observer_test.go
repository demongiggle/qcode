package agent

import (
	"testing"
	"time"

	"qcode/internal/session"
)

type observedStart struct {
	agentID, requestID, prompt string
}

// The start observer runs inside the request goroutine before the runner, so
// presentation can record a prompt ahead of its output. Queued work must not
// report a start until the agent actually picks it up.
func TestStartObserverFiresWhenRequestBeginsNotWhenQueued(t *testing.T) {
	m, p := steeringFixture(t, 4, &steeringTools{})
	starts := make(chan observedStart, 4)
	m.SetStartObserver(func(agentID, requestID, prompt string) {
		starts <- observedStart{agentID, requestID, prompt}
	})
	first, err := m.SubmitPrompt(session.PromptSubmission{AgentID: "main", Prompt: "first task", Intent: session.IntentQueue})
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.SubmitPrompt(session.PromptSubmission{AgentID: "main", Prompt: "second task", Intent: session.IntentQueue})
	if err != nil {
		t.Fatal(err)
	}
	if second.QueuePosition != 1 {
		t.Fatalf("second queue position = %d, want 1", second.QueuePosition)
	}
	// The first model request proves the first runner started; its observer
	// call necessarily preceded any runner output.
	nextSteeringRequest(t, p)
	select {
	case got := <-starts:
		if got != (observedStart{"main", first.RequestID, "first task"}) {
			t.Fatalf("first start = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("running request did not report its start")
	}
	select {
	case got := <-starts:
		t.Fatalf("queued request reported a start early: %+v", got)
	case <-time.After(50 * time.Millisecond):
	}
	p.replies <- finalSteeringResponse("first done")
	nextSteeringRequest(t, p)
	select {
	case got := <-starts:
		if got != (observedStart{"main", second.RequestID, "second task"}) {
			t.Fatalf("second start = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("dequeued request did not report its start")
	}
	p.replies <- finalSteeringResponse("second done")
	waitSteeringResult(t, m, second.RequestID)
}
