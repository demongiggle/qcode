package agent

import (
	"context"
	"errors"
	"testing"

	"qcode/internal/session"
)

func TestRegistryDistinguishesClosedAndUnknownAgents(t *testing.T) {
	r := agentRegistry{sessions: make(map[string]*managedSession), closed: make(map[string]struct{}), max: 1}
	s := &managedSession{summary: AgentSummary{ID: "agent-1"}}
	if err := r.register(s); err != nil {
		t.Fatal(err)
	}
	if err := r.register(&managedSession{summary: AgentSummary{ID: "agent-2"}}); err == nil {
		t.Fatal("registered beyond capacity")
	}
	s.summary.Status = StatusClosing
	if _, err := r.availableSession("agent-1"); !errors.Is(err, ErrClosedAgent) {
		t.Fatalf("closing lookup: %v", err)
	}
	r.unregister("agent-1")
	if _, err := r.availableSession("agent-1"); !errors.Is(err, ErrClosedAgent) {
		t.Fatalf("closed lookup: %v", err)
	}
	if _, err := r.availableSession("agent-2"); !errors.Is(err, ErrUnknownAgent) {
		t.Fatalf("unknown lookup: %v", err)
	}
}

func TestPromptSchedulerCancelsOnlyTheObservedRun(t *testing.T) {
	var scheduler promptScheduler
	first := &promptRequest{id: "first", prompt: "initial task"}
	second := &promptRequest{id: "second", prompt: "next task"}
	ctx, cancel := scheduler.begin(context.Background(), first)
	defer cancel()
	scheduler.enqueue(second)
	scheduler.enqueue(&promptRequest{id: "third"})
	if scheduler.removeQueued("third") == nil || scheduler.pending("third") {
		t.Fatal("cancelled request stayed queued")
	}
	if err := scheduler.cancelTask(second.id); !errors.Is(err, ErrStaleTask) || ctx.Err() != nil {
		t.Fatalf("stale cancellation touched active run: %v", err)
	}
	if err := scheduler.cancelTask(first.id); err != nil || ctx.Err() != context.Canceled {
		t.Fatalf("active cancellation: %v", err)
	}
	scheduler.finishRun()
	if scheduler.pending(first.id) || scheduler.latestPrompt != first.prompt || scheduler.dequeue() != second {
		t.Fatal("completion disturbed FIFO or latest prompt")
	}
}

func TestResultEvictionPreservesJournalHistory(t *testing.T) {
	var journal workJournal
	cache := resultCache{results: make(map[string]*promptRequest), resultLimit: 1}
	for _, text := range []string{"first", "second"} {
		id, ok := journal.allocateRequestID()
		if !ok {
			t.Fatal("no request ID")
		}
		req := &promptRequest{id: id, targetID: "main", prompt: text}
		index := journal.recordQueued(req, AgentSummary{Name: "Main"})
		record := journal.recordFinished(index, text, nil, []string{"a.go"})
		cache.storeResultLocked(req, PromptResult{RequestID: id, Response: record.Response}, nil)
	}
	records := journal.snapshot()
	if len(records) != 2 || records[0].Response != "first" || cache.results[records[0].RequestID] != nil || cache.results[records[1].RequestID] == nil {
		t.Fatal("journal lifetime and result eviction diverged from expected retention")
	}
	records[0].ChangedFiles[0] = "modified"
	if journal.snapshot()[0].ChangedFiles[0] != "a.go" {
		t.Fatal("work snapshot shares changed files")
	}
}

func TestEventHubKeepsReplayWhenWakeupsAreDropped(t *testing.T) {
	h := eventHub{events: make(chan ManagerEvent, 1)}
	s := AgentSummary{ChangedFiles: []string{"original"}}
	h.emitLocked(s, 0)
	s.ChangedFiles[0] = "updated"
	h.recordConsultationEventLocked(session.ConsultationEvent{RequestID: "one"})
	h.recordConsultationEventLocked(session.ConsultationEvent{RequestID: "two"})
	if got := (<-h.events).Agent.ChangedFiles[0]; got != "original" {
		t.Fatalf("buffered summary changed: %q", got)
	}
	if replay := eventsAfter(h.consultationEvents, 1); len(replay) != 1 || replay[0].Sequence != 2 || replay[0].RequestID != "two" {
		t.Fatalf("incomplete replay: %+v", replay)
	}
}
