package agent

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"qcode/internal/llm"
	"qcode/internal/session"
	"qcode/internal/trace"
)

func waitDelegationCallback(t *testing.T, manager *AgentManager, timeout time.Duration) session.WorkRecord {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, record := range manager.WorkRecords() {
			if record.Source == delegationCallbackSource && record.AgentID == "main" {
				return record
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("delegation callback was not queued for main")
	return session.WorkRecord{}
}

func TestDelegationCallbackDeliveredOnSuccess(t *testing.T) {
	manager := newTestManager(t, 3)
	worker, err := manager.Create("worker-model")
	if err != nil {
		t.Fatal(err)
	}
	main, _ := manager.Agent("main")
	result, err := main.tools.ExecuteDetailed(context.Background(), llm.ToolCall{Name: "delegate_task", Arguments: json.RawMessage(`{"agent_id":"` + worker.ID + `","prompt":"success task"}`)})
	if err != nil || !result.EndTurn {
		t.Fatalf("delegate = %+v, %v", result, err)
	}
	callback := waitDelegationCallback(t, manager, 3*time.Second)
	if callback.Actor != worker.ID {
		t.Fatalf("callback actor = %q, want %q", callback.Actor, worker.ID)
	}
	if !strings.Contains(callback.Prompt, "Sub-agent callback") || !strings.Contains(callback.Prompt, worker.ID) || !strings.Contains(callback.Prompt, "completed") {
		t.Fatalf("callback prompt missing framing: %q", callback.Prompt)
	}
	if _, err := waitOrchestrationResult(t, manager, callback.RequestID); err != nil {
		t.Fatal(err)
	}
	events := manager.DelegationEvents(0)
	if len(events) != 1 || events[0].Status != "completed" || events[0].AgentID != worker.ID {
		t.Fatalf("delegation events = %+v", events)
	}
}

func TestDelegationCallbackDeliveredOnFailure(t *testing.T) {
	manager := newTestManager(t, 3)
	worker, err := manager.Create("worker-model")
	if err != nil {
		t.Fatal(err)
	}
	// "fail" makes the test provider return an error.
	submission, err := manager.SubmitPrompt(session.PromptSubmission{AgentID: worker.ID, Prompt: "fail", Intent: session.IntentQueue, Source: delegationSource, Actor: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := waitOrchestrationResult(t, manager, submission.RequestID); err == nil {
		t.Fatal("expected delegated failure")
	}
	callback := waitDelegationCallback(t, manager, 3*time.Second)
	if !strings.Contains(callback.Prompt, "failed") {
		t.Fatalf("failure callback missing status: %q", callback.Prompt)
	}
	if _, err := waitOrchestrationResult(t, manager, callback.RequestID); err != nil {
		t.Fatal(err)
	}
	events := manager.DelegationEvents(0)
	if len(events) != 1 || events[0].Status != "failed" {
		t.Fatalf("delegation failure event = %+v", events)
	}
}

func TestDelegationCallbackQueuedWhileMainBusyAndCoalesced(t *testing.T) {
	manager := newTestManager(t, 4)
	// Occupy main with a blocking task so callbacks queue behind it.
	blocking, err := manager.Submit("main", "block")
	if err != nil {
		t.Fatal(err)
	}
	// Hold each worker inside Complete until its changes have been recorded.
	provider := &steeringProvider{requests: make(chan llm.Request, 1), replies: make(chan llm.Response, 1)}
	manager.SetFactory(func(id, name, model string, main bool) (*Agent, error) {
		return New(provider, model, &managerToolset{}, trace.New(io.Discard, false), io.Discard, 4), nil
	})
	var workerIDs []string
	for _, path := range []string{"first.go", "second.go"} {
		worker, err := manager.Create("worker-model")
		if err != nil {
			t.Fatal(err)
		}
		workerIDs = append(workerIDs, worker.ID)
		sub, err := manager.SubmitPrompt(session.PromptSubmission{AgentID: worker.ID, Prompt: "edit " + path, Intent: session.IntentQueue, Source: delegationSource, Actor: "main"})
		if err != nil {
			t.Fatal(err)
		}
		nextSteeringRequest(t, provider)
		manager.AddChangedFiles(worker.ID, path, "shared.go")
		provider.replies <- finalSteeringResponse(strings.Repeat(path, 1200))
		if _, err := waitOrchestrationResult(t, manager, sub.RequestID); err != nil {
			t.Fatal(err)
		}
	}
	queued := manager.QueuedPrompts("main")
	callbacks := 0
	records := manager.WorkRecords()
	for _, record := range records {
		if record.Source == delegationCallbackSource {
			callbacks++
			if record.Status != "queued" && record.Status != "running" {
				t.Fatalf("busy-main callback should stay queued/running, got %+v", record)
			}
		}
	}
	if callbacks != 1 {
		t.Fatalf("burst completions should coalesce into one pending callback, got %d: %+v", callbacks, records)
	}
	if len(queued) != 1 || queued[0].Prompt != "Sub-agent callback" {
		t.Fatalf("expected one compact callback preview behind blocking main task")
	}
	// Unblock main and ensure the coalesced callback runs.
	if err := manager.Cancel("main"); err != nil {
		t.Fatal(err)
	}
	if _, err := waitOrchestrationResult(t, manager, blocking.RequestID); err == nil {
		t.Fatal("expected blocking task to cancel")
	}
	callback := waitDelegationCallback(t, manager, 3*time.Second)
	if !strings.Contains(callback.Prompt, workerIDs[0]) || !strings.Contains(callback.Prompt, workerIDs[1]) {
		t.Fatalf("coalesced callback should mention both sub-agents: %q", callback.Prompt)
	}
	events := manager.DelegationEvents(0)
	if len(events) != 2 || events[1].CallbackBytes != len(callback.Prompt) || events[1].TotalCallbackBytes != int64(len(callback.Prompt)) {
		t.Fatalf("incorrect merged callback sizes: %+v", events)
	}
	result, err := waitOrchestrationResult(t, manager, callback.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	if manager.LatestPrompt("main") != "block" {
		t.Fatal("internal callback replaced the latest user prompt")
	}
	for _, path := range []string{"first.go", "second.go"} {
		if !strings.Contains(result.Response, strings.Repeat(path, 1200)) {
			t.Fatalf("main provider did not receive the full outcome for %s", path)
		}
	}
	callback = waitDelegationCallback(t, manager, 3*time.Second)
	if !slices.Equal(callback.ChangedFiles, []string{"first.go", "second.go", "shared.go"}) {
		t.Fatalf("completed callback changed files = %v", callback.ChangedFiles)
	}
}

func TestDelegationCallbackFullResponseAndPersistence(t *testing.T) {
	manager := newTestManager(t, 2)
	worker, err := manager.Create("worker-model")
	if err != nil {
		t.Fatal(err)
	}
	submission, err := manager.SubmitPrompt(session.PromptSubmission{AgentID: worker.ID, Prompt: "long", Intent: session.IntentQueue, Source: delegationSource, Actor: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := waitOrchestrationResult(t, manager, submission.RequestID); err != nil {
		t.Fatal(err)
	}
	callback := waitDelegationCallback(t, manager, 3*time.Second)
	if !strings.HasSuffix(callback.Prompt, "Outcome: "+strings.Repeat("result", 1000)) {
		t.Fatal("callback lost part of the response")
	}
	if _, err := waitOrchestrationResult(t, manager, callback.RequestID); err != nil {
		t.Fatal(err)
	}
	saved := manager.SaveWorkHistory()
	if len(saved.Delegations) != 1 || saved.Delegations[0].CallbackBytes != len(callback.Prompt) {
		t.Fatalf("delegations not persisted: %+v", saved.Delegations)
	}
	restored := restoreHistoryManager(t, manager)
	if got := restored.SaveWorkHistory().Delegations; len(got) != 1 || got[0] != saved.Delegations[0] {
		t.Fatalf("delegation event lost on resume: %+v", got)
	}
	next, err := restored.SubmitPrompt(session.PromptSubmission{AgentID: worker.ID, Prompt: "再試一次", Intent: session.IntentQueue, Source: delegationSource, Actor: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := waitOrchestrationResult(t, restored, next.RequestID); err != nil {
		t.Fatal(err)
	}
	events := restored.DelegationEvents(1)
	if len(events) != 1 || events[0].CallbackBytes == 0 || events[0].TotalCallbackBytes != int64(len(callback.Prompt)+events[0].CallbackBytes) {
		t.Fatalf("callback total did not continue after resume: %+v", events)
	}
}

func TestDelegationCallbackPreservesLongFields(t *testing.T) {
	task := strings.Repeat("任務", 200)
	failure := strings.Repeat("failure ", 2000)
	files := []string{strings.Repeat("dir/", 100) + "file.go", "last.go"}
	got := formatDelegationCallback("worker", "req", "failed", task, "", failure, files)
	want := "\nTask: " + task + "\nError: " + failure + "\nFiles: " + strings.Join(files, ",")
	if !strings.HasSuffix(got, want) {
		t.Fatal("callback lost task, error, or file data")
	}
}
