package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"qcode/internal/session"
)

type persistenceManager struct {
	AgentController
	agents    []session.SavedAgent
	events    chan session.Event
	once      sync.Once
	work      *session.WorkHistory
	submitErr error
}

func (m *persistenceManager) Submit(string, string) (session.Submission, error) {
	return session.Submission{}, m.submitErr
}

func TestSessionCheckpointRequestKeepsTabSwitchResponsive(t *testing.T) {
	u, _ := persistenceUI(t)
	store, err := session.Open(t.TempDir(), u.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := u.EnableSessions(store, SessionBuilders{}); err != nil {
		t.Fatal(err)
	}
	id := u.persistence.Current().ID
	u.inputController.drafts["main"] = "keep this draft"
	u.inputController.pendingTab = 1
	// Simulate an existing checkpoint holding the saver lock. UI work must
	// finish while it is held, and the queued request must capture the new tab.
	u.persistence.Lock()
	stop := u.watchSessions()
	done := make(chan struct{})
	go func() {
		u.inputCtrl().HandlePendingTabSwitch()
		u.requestSessionSave()
		u.requestSessionSave() // Coalesce repeated UI wakeups while saving.
		close(done)
	}()
	select {
	case <-done:
		u.persistence.Unlock()
	case <-time.After(time.Second):
		u.persistence.Unlock()
		stop()
		t.Fatal("tab switch waited for the session saver")
	}
	defer stop()
	deadline := time.Now().Add(3 * time.Second)
	for {
		saved, err := store.Load(id)
		if err == nil {
			var presentation savedPresentation
			if err := json.Unmarshal(saved.Attachment.Data, &presentation); err != nil {
				t.Fatal(err)
			}
			if presentation.Active != "agent-1" || presentation.Drafts["main"] != "keep this draft" {
				t.Fatalf("background checkpoint lost tab or draft: %+v", presentation)
			}
			break
		}
		if !os.IsNotExist(err) || time.Now().After(deadline) {
			t.Fatalf("background checkpoint did not save: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type persistencePromptManager struct{ *persistenceManager }

type pollingPersistenceManager struct {
	*persistenceManager
	captures  int
	onCapture func()
}

func (m *pollingPersistenceManager) SaveAgents() ([]session.SavedAgent, int) {
	m.captures++
	if m.onCapture != nil {
		m.onCapture()
	}
	return m.persistenceManager.SaveAgents()
}

func pollingPersistenceUI(t *testing.T) (*UI, *pollingPersistenceManager) {
	t.Helper()
	u, base := persistenceUI(t)
	manager := &pollingPersistenceManager{persistenceManager: base}
	u.setTestAgentManager(manager)
	store, err := session.Open(t.TempDir(), u.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := u.EnableSessions(store, SessionBuilders{}); err != nil {
		t.Fatal(err)
	}
	return u, manager
}

func TestSessionPollingSkipsUnchangedIdleConversation(t *testing.T) {
	u, manager := pollingPersistenceUI(t)
	if err := u.pollSessionSave(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if err := u.pollSessionSave(); err != nil {
			t.Fatal(err)
		}
	}
	if manager.captures != 1 {
		t.Fatalf("idle polls captured the conversation %d times", manager.captures)
	}
	for _, change := range []func(){
		func() { u.views["main"].display.AddLine("new transcript output") },
		func() { u.termView().RenderInput(inputPrompt, "unfinished draft", 3) },
		func() { u.inputCtrl().RememberDraft("") },
	} {
		before := manager.captures
		change()
		if err := u.pollSessionSave(); err != nil {
			t.Fatal(err)
		}
		if err := u.pollSessionSave(); err != nil {
			t.Fatal(err)
		}
		if manager.captures != before+1 {
			t.Fatalf("change triggered %d captures", manager.captures-before)
		}
	}
	saved, err := u.persistence.store.Load(u.persistence.Current().ID)
	if err != nil {
		t.Fatal(err)
	}
	var presentation savedPresentation
	if err := json.Unmarshal(saved.Attachment.Data, &presentation); err != nil {
		t.Fatal(err)
	}
	if presentation.Drafts["main"] != "" || !strings.Contains(string(saved.Attachment.Data), "new transcript output") {
		t.Fatal("autosave lost draft or transcript changes")
	}
	before := manager.captures
	u.closeSession()
	if manager.captures != before+1 || u.persistence.Current().Left.IsZero() {
		t.Fatal("clean exit did not save the final checkpoint")
	}
}

func TestSessionPollingContinuesForBusyBackgroundAgents(t *testing.T) {
	u, manager := pollingPersistenceUI(t)
	if err := u.pollSessionSave(); err != nil {
		t.Fatal(err)
	}
	for _, status := range []session.Status{session.StatusRunning, session.StatusWaitingForApproval} {
		manager.agents[1].Summary.Status = status
		before := manager.captures
		for i := 0; i < 2; i++ {
			if err := u.pollSessionSave(); err != nil {
				t.Fatal(err)
			}
		}
		if manager.captures != before+2 {
			t.Fatalf("background %s agent did not checkpoint", status)
		}
	}
	manager.agents[1].Summary.Status = session.StatusCompleted
	u.signalPresentation() // Completion notification from the manager.
	if err := u.pollSessionSave(); err != nil {
		t.Fatal(err)
	}
	before := manager.captures
	if err := u.pollSessionSave(); err != nil || manager.captures != before {
		t.Fatal("completed background agent kept checkpointing", err)
	}
}

func TestSessionPollingRetainsChangesDuringSaveAndRetriesErrors(t *testing.T) {
	u, manager := pollingPersistenceUI(t)
	manager.onCapture = u.signalPresentation
	if err := u.pollSessionSave(); err != nil {
		t.Fatal(err)
	}
	manager.onCapture = nil
	if err := u.pollSessionSave(); err != nil || manager.captures != 2 {
		t.Fatal("change during capture was lost", err)
	}
	valid := manager.agents[0].State
	manager.agents[0].State = json.RawMessage(`invalid checkpoint`)
	u.signalPresentation()
	for i := 0; i < 2; i++ {
		if err := u.pollSessionSave(); err == nil {
			t.Fatal("invalid checkpoint did not return an error")
		}
	}
	if manager.captures != 4 {
		t.Fatal("failed checkpoint was not retried")
	}
	manager.agents[0].State = valid
	if err := u.pollSessionSave(); err != nil {
		t.Fatal(err)
	}
	if err := u.pollSessionSave(); err != nil || manager.captures != 5 {
		t.Fatal("successful retry kept checkpointing", err)
	}
}

func (m *persistencePromptManager) SubmitPrompt(input session.PromptSubmission) (session.Submission, error) {
	return m.Submit(input.AgentID, input.Prompt)
}
func (*persistencePromptManager) PendingInputs(string) []session.QueuedPrompt { return nil }
func (*persistencePromptManager) CancelInput(string, string) error            { return nil }

func (m *persistenceManager) SaveWorkHistory() *session.WorkHistory { return m.work }
func (m *persistenceManager) ConsultationEvents(after uint64) []session.ConsultationEvent {
	if m.work == nil || after >= uint64(len(m.work.Events)) {
		return nil
	}
	return append([]session.ConsultationEvent(nil), m.work.Events[after:]...)
}

func (m *persistenceManager) DelegationEvents(after uint64) []session.DelegationEvent {
	if m.work == nil || after >= uint64(len(m.work.Delegations)) {
		return nil
	}
	return append([]session.DelegationEvent(nil), m.work.Delegations[after:]...)
}

func TestConsultationEventsReplayAndPersistWithoutDuplicates(t *testing.T) {
	u, m := persistenceUI(t)
	m.work = &session.WorkHistory{NextRequestID: 1, Events: []session.ConsultationEvent{
		{Sequence: 1, AgentID: "agent-1", RequestID: "request-1", Status: "timed_out", Error: "deadline exceeded"},
		{Sequence: 2, AgentID: "missing", Status: "failed", Error: "unknown agent"},
	}}
	m.events = make(chan session.Event, 32)
	for i := 0; i < cap(m.events); i++ {
		m.events <- session.Event{Consultation: true}
	}
	u.SetAgentManager(m)
	u.shutdownAgentManager()
	lines := strings.Join(u.views["main"].display.Lines(), "\n")
	if strings.Count(lines, "deadline exceeded") != 1 || strings.Count(lines, "unknown agent") != 1 {
		t.Fatalf("missing or duplicated events: %s", lines)
	}
	store, err := session.Open(t.TempDir(), u.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := u.EnableSessions(store, SessionBuilders{}); err != nil {
		t.Fatal(err)
	}
	defer u.closeSession()
	if err := u.saveSession(false); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Load(u.persistence.Current().ID)
	if err != nil || saved.Work == nil || len(saved.Work.Events) != 2 {
		t.Fatalf("missing durable events: %+v %v", saved.Work, err)
	}
	v, n := persistenceUI(t)
	n.work = saved.Work
	if err := v.RestorePresentation(saved.Attachment.Data); err != nil {
		t.Fatal(err)
	}
	v.replayConsultationEvents()
	if got := strings.Join(v.views["main"].display.Lines(), "\n"); got != lines {
		t.Fatal("resume duplicated old events")
	}
}

func (m *persistenceManager) SaveAgents() ([]session.SavedAgent, int) { return m.agents, 2 }
func (m *persistenceManager) List() []session.Summary {
	var result []session.Summary
	for _, a := range m.agents {
		result = append(result, a.Summary)
	}
	return result
}
func (m *persistenceManager) Summary(id string) (session.Summary, error) {
	for _, a := range m.agents {
		if a.Summary.ID == id {
			return a.Summary, nil
		}
	}
	return session.Summary{}, fmt.Errorf("missing")
}
func (m *persistenceManager) Runner(string) (any, bool)    { return statusRunner{}, true }
func (m *persistenceManager) Events() <-chan session.Event { return m.events }
func (m *persistenceManager) Shutdown()                    { m.once.Do(func() { close(m.events) }) }

func persistenceUI(t *testing.T) (*UI, *persistenceManager) {
	t.Helper()
	out, err := os.CreateTemp(t.TempDir(), "terminal")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { out.Close() })
	u := New(out, out, statusRunner{}, "test", "main-model", t.TempDir())
	m := &persistenceManager{events: make(chan session.Event)}
	for _, id := range []string{"main", "agent-1"} {
		model := id + "-model"
		u.AddAgentView(id, "test", model)
		data := json.RawMessage(`{"Messages":[{"Role":"user","Content":"question"},{"Role":"assistant","Content":"latest answer"}]}`)
		m.agents = append(m.agents, session.SavedAgent{Summary: session.Summary{ID: id, Name: id, Model: model, Status: session.StatusCompleted}, State: data})
	}
	u.setTestAgentManager(m)
	return u, m
}

func TestPresentationRoundTripAndConcurrentOutput(t *testing.T) {
	u, _ := persistenceUI(t)
	u.activeAgent = "agent-1"
	u.verbose = true
	u.inputController.drafts["main"] = "unfinished prompt"
	for _, v := range u.views {
		fmt.Fprint(v.display, "\x1b[31merror: example\x1b[0m\nReading file\npartial\rX")
		v.response.diffList = []string{"--- a/file\n+++ b/file\n-old\n+new"}
		v.viewport = viewport{browsing: true, anchor: historyPosition{line: 1, column: 2}}
		v.unseen = true
	}
	snap := u.snapshotPresentation()
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	v, _ := persistenceUI(t)
	if err := v.RestorePresentation(data); err != nil {
		t.Fatal(err)
	}
	if v.activeAgent != u.activeAgent || !reflect.DeepEqual(v.inputController.drafts, u.inputController.drafts) || !v.verbose {
		t.Fatal("lost UI state")
	}
	for id, original := range u.views {
		restored := v.views[id]
		if !reflect.DeepEqual(original.display.Snapshot(), restored.display.Snapshot()) || !reflect.DeepEqual(original.display.ExportSnapshot(), restored.display.ExportSnapshot()) || !reflect.DeepEqual(original.response.diffList, restored.response.diffList) || original.viewport != restored.viewport || original.unseen != restored.unseen {
			t.Fatalf("lost view %s", id)
		}
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			fmt.Fprintln(u.views["main"].response, "streaming line")
		}
	}()
	for i := 0; i < 100; i++ {
		u.snapshotPresentation()
	}
	wg.Wait()
}

func TestResumeSwapsSavedTabsAndPreservesCurrentSession(t *testing.T) {
	u, _ := persistenceUI(t)
	store, err := session.Open(t.TempDir(), u.root)
	if err != nil {
		t.Fatal(err)
	}
	target, _ := persistenceUI(t)
	target.activeAgent = "agent-1"
	target.cursors.steering = 2
	u.cursors.steering = 9
	target.views["main"].display.AddLine("saved event and error")
	snap, err := store.New()
	if err != nil {
		t.Fatal(err)
	}
	snap.Agents, _ = target.manager.(savedAgentController).SaveAgents()
	snap.Attachment = testPresentationAttachment(t, target.snapshotPresentation())
	snap.Saved = time.Now().Add(-time.Hour)
	snap.Left = snap.Saved.Add(time.Minute)
	snap.Preview = "saved preview"
	if err := store.Save(snap); err != nil {
		t.Fatal(err)
	}

	if err := u.EnableSessions(store, SessionBuilders{Restore: restoredPersistenceManager}); err != nil {
		t.Fatal(err)
	}
	oldID := u.persistence.Current().ID
	u.inputController.input.data <- '\r'
	u.resumeSession()
	defer func() { u.shutdownAgentManager(); u.closeSession() }()
	if u.persistence.Current().ID != snap.ID || u.activeAgent != "agent-1" {
		t.Fatal("session was not switched")
	}
	if !u.persistence.Current().Recency.Equal(snap.Left) {
		t.Fatalf("resume recency = %v, want legacy departure %v", u.persistence.Current().Recency, snap.Left)
	}
	if err := u.saveSession(false); err != nil {
		t.Fatal(err)
	}
	if saved, err := store.Load(snap.ID); err != nil || !saved.Recency.Equal(snap.Left) {
		t.Fatalf("resume checkpoint changed legacy recency: %+v, %v", saved, err)
	}
	if u.cursors.steering != target.cursors.steering {
		t.Fatalf("steering cursor = %d, want restored cursor %d", u.cursors.steering, target.cursors.steering)
	}
	if !strings.Contains(strings.Join(u.views["main"].display.Lines(), "\n"), "saved event and error") {
		t.Fatal("lost transcript")
	}
	if saved, err := store.Load(oldID); err != nil || saved.Left.IsZero() {
		t.Fatalf("previous session not archived: %v", err)
	}
	assertSessions := func(currentID string) {
		t.Helper()
		entries, err := u.persistence.List()
		if err != nil || len(entries) != 2 || entries[0].ID != oldID || entries[1].ID != snap.ID {
			t.Fatalf("session switch changed list: %+v, %v", entries, err)
		}
		for _, entry := range entries {
			if entry.Current != (entry.ID == currentID) {
				t.Fatalf("incorrect current session marker: %+v", entry)
			}
		}
	}
	assertSessions(snap.ID)
	u.resumeSessionID(oldID)
	assertSessions(oldID)
	manager := u.manager
	u.resumeSessionID(oldID)
	u.inputController.input.data <- '\r'
	u.resumeSession()
	if u.manager != manager {
		t.Fatal("selecting the current session reloaded it")
	}
	assertSessions(oldID)
}

func TestSessionOrderChangesOnlyAfterAcceptedUserPrompt(t *testing.T) {
	for _, source := range []string{"terminal", "terminal-fallback", "browser"} {
		for _, intent := range []session.SubmissionIntent{session.IntentAutomatic, session.IntentQueue, session.IntentSteer} {
			if source == "terminal-fallback" && intent != session.IntentAutomatic {
				continue
			}
			for _, rejected := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/rejected=%v", source, intent, rejected), func(t *testing.T) {
					u, m := persistenceUI(t)
					if source != "terminal-fallback" {
						u.setTestAgentManager(&persistencePromptManager{m})
					}
					store, err := session.Open(t.TempDir(), u.root)
					if err != nil {
						t.Fatal(err)
					}
					current, err := store.New()
					if err != nil {
						t.Fatal(err)
					}
					legacyTime := time.Now().UTC().Add(-2 * time.Hour)
					current.Saved = legacyTime
					u.installSessionService(store, current, SessionBuilders{})
					defer u.closeSession()
					currentID := current.ID
					newer, err := store.New()
					if err != nil {
						t.Fatal(err)
					}

					newer.Saved = legacyTime.Add(time.Hour)
					if err := store.Save(newer); err != nil {
						t.Fatal(err)
					}
					assertOrder := func(first, second string) {
						t.Helper()
						entries, err := store.List()
						if err != nil || len(entries) != 2 {
							t.Fatalf("list = %+v, %v", entries, err)
						}
						if entries[0].ID != first || entries[1].ID != second {
							t.Fatalf("order = [%s, %s], want [%s, %s]", entries[0].ID, entries[1].ID, first, second)
						}
					}
					if err := u.saveSession(false); err != nil {
						t.Fatal(err)
					}
					assertOrder(newer.ID, currentID)
					// Drafts, output, settings, and departure still checkpoint without
					// moving the session ahead of more recently prompted sessions.
					u.inputController.drafts["main"] = "unfinished draft"
					u.views["main"].display.AddLine("passive output")
					u.verbose = true
					m.work = &session.WorkHistory{Records: []session.WorkRecord{{
						AgentID: "agent-1", Source: "delegation", Created: time.Now().UTC(),
					}}}
					if err := u.saveSession(true); err != nil {
						t.Fatal(err)
					}
					assertOrder(newer.ID, currentID)
					if rejected {
						m.submitErr = errors.New("prompt rejected")
					}
					if intent == session.IntentQueue {
						u.activeAgent = "agent-1"
					}
					if source == "browser" {
						_, err = u.SubmitRemotePrompt("test-browser", session.PromptSubmission{AgentID: u.activeAgent, Prompt: "continue the task", Intent: intent})
					} else {
						u.inputController.submissionIntent = intent
						err = u.runActiveTask(context.Background(), "continue the task")
					}
					if !errors.Is(err, m.submitErr) {
						t.Fatalf("submission error = %v, want %v", err, m.submitErr)
					}
					if err := u.saveSession(false); err != nil {
						t.Fatal(err)
					}
					if rejected {
						assertOrder(newer.ID, currentID)
					} else {
						assertOrder(currentID, newer.ID)
					}
				})
			}
		}
	}
}

func TestSessionPickerRetriesUnavailableEntries(t *testing.T) {
	for _, entry := range []session.Entry{
		{Snapshot: session.Snapshot{ID: strings.Repeat("a", 32), Preview: "preview", Saved: time.Now()}},
		{Snapshot: session.Snapshot{ID: strings.Repeat("b", 32)}, Problem: "unreadable snapshot"},
	} {
		u, _ := persistenceUI(t)
		u.inputController.input.data <- '\r'
		u.inputController.input.data <- ctrlC
		id, accepted, err := u.selectSession([]session.Entry{entry})
		if err != nil || !accepted || id != entry.ID {
			t.Fatalf("Enter did not request a fresh restore attempt: id=%q accepted=%v err=%v", id, accepted, err)
		}
	}
}

func TestResumeBuildFailureKeepsPickerAndCurrentSession(t *testing.T) {
	u, _ := persistenceUI(t)
	store, err := session.Open(t.TempDir(), u.root)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := store.New()
	if err != nil {
		t.Fatal(err)
	}
	snap.Preview = "another process may use this session"
	if err := store.Save(snap); err != nil {
		t.Fatal(err)
	}
	if err := u.EnableSessions(store, SessionBuilders{Restore: func(AgentViewTarget, session.Snapshot) (AgentController, error) {
		return nil, fmt.Errorf("invalid restored state")
	}}); err != nil {
		t.Fatal(err)
	}
	defer u.closeSession()
	currentID := u.persistence.Current().ID
	u.inputController.input.data <- '\r'
	u.inputController.input.data <- ctrlC
	u.resumeSession()
	if u.persistence.Current().ID != currentID {
		t.Fatal("failed restore replaced current session")
	}
	output, _ := os.ReadFile(u.view.out.Name())
	if !strings.Contains(string(output), "invalid restored state") {
		t.Fatal("restore error not shown inside picker")
	}
}

func TestResumeExplicitIDDoesNotInspectOtherSessions(t *testing.T) {
	u, _ := persistenceUI(t)
	store, err := session.Open(t.TempDir(), u.root)
	if err != nil {
		t.Fatal(err)
	}
	target, _ := persistenceUI(t)
	snap, _ := store.New()
	snap.Agents, _ = target.manager.(savedAgentController).SaveAgents()
	snap.Attachment = testPresentationAttachment(t, target.snapshotPresentation())
	if err := store.Save(snap); err != nil {
		t.Fatal(err)
	}
	broken, _ := store.New()
	broken.Attachment = &session.Attachment{Kind: presentationKind, Version: presentationVersion, Data: json.RawMessage(`{"Views":"wrong type"}`)}
	if err := store.Save(broken); err != nil {
		t.Fatal(err)
	}
	store.SetSnapshotFilter(func(s session.Snapshot) (session.Snapshot, error) {
		if s.ID == broken.ID {
			t.Error("explicit resume inspected an unrelated session")
		}
		return FilterSnapshot(u.view.redaction, s)
	})
	if err := u.EnableSessions(store, SessionBuilders{Restore: restoredPersistenceManager}); err != nil {
		t.Fatal(err)
	}
	defer u.shutdownAgentManager()
	u.resumeSessionID(snap.ID)
	if u.persistence.Current().ID != snap.ID {
		t.Fatal("healthy explicit session did not resume")
	}
}

func TestExitMessageReflectsFinalSave(t *testing.T) {
	for _, scenario := range []string{"saved", "empty", "failed", "failed after checkpoint"} {
		t.Run(scenario, func(t *testing.T) {
			u, manager := persistenceUI(t)
			store, err := session.Open(t.TempDir(), u.root)
			if err != nil {
				t.Fatal(err)
			}
			if err := u.EnableSessions(store, SessionBuilders{}); err != nil {
				t.Fatal(err)
			}
			if scenario == "empty" {
				for i := range manager.agents {
					manager.agents[i].State = json.RawMessage(`{"Messages":[{"Role":"system","Content":"system"}]}`)
				}
			}
			if scenario == "failed after checkpoint" {
				if err := u.saveSession(false); err != nil {
					t.Fatal(err)
				}
			}
			if strings.HasPrefix(scenario, "failed") {
				store.SetSnapshotFilter(func(session.Snapshot) (session.Snapshot, error) {
					return session.Snapshot{}, errors.New("simulated save failure")
				})
			}
			u.closeSession()
			u.termView().PrintExitMessage()
			output, err := os.ReadFile(u.view.out.Name())
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(output), "Session saved!"); got != (scenario == "saved") {
				t.Fatalf("incorrect save confirmation: %s", output)
			}
			_, err = store.Load(u.persistence.Current().ID)
			if scenario == "saved" || scenario == "failed after checkpoint" {
				if err != nil {
					t.Fatal("saved snapshot missing", err)
				}
			} else if !os.IsNotExist(err) {
				t.Fatalf("unexpected saved snapshot: %v", err)
			}
		})
	}
}

func TestMatchingSessionIndicesFiltersUsefulSessionDetails(t *testing.T) {
	entries := []session.Entry{
		{Snapshot: session.Snapshot{ID: "a1b2c3d4", Preview: "Review the deployment plan"}},
		{Snapshot: session.Snapshot{ID: "e5f6g7h8", Preview: "Investigate a test failure"}},
	}
	if got := (sessionPickerOptions{}).matchingIndices(entries, "deployment"); !reflect.DeepEqual(got, []int{0}) {
		t.Fatalf("preview matches = %v", got)
	}
	if got := (sessionPickerOptions{}).matchingIndices(entries, "g7h8"); len(got) != 0 {
		t.Fatalf("opaque ID matched = %v", got)
	}
}

func TestSessionSelectorLineUsesTimeAgentsAndPreviewWithoutID(t *testing.T) {
	entry := session.Entry{Snapshot: session.Snapshot{
		ID:      "fead69f5000000000000000000000000",
		Saved:   time.Now(),
		Recency: time.Date(2026, time.September, 9, 14, 32, 0, 0, time.Local),
		Preview: "Fix terminal input flicker",
		Agents:  []session.SavedAgent{{}, {}},
	}, Current: true}
	line := (sessionPickerOptions{}).renderEntry(entry, true, 120)
	for _, want := range []string{"> ", "<<CURRENT>>", "Sep 09 14:32", "2 agents", "Fix terminal input flicker"} {
		if !strings.Contains(line, want) {
			t.Fatalf("session line missing %q: %q", want, line)
		}
	}
	if strings.Contains(line, "fead69f5") {
		t.Fatalf("session ID leaked into selector: %q", line)
	}
}

func TestSessionSelectorHeaderShowsCtrlCLeaveHint(t *testing.T) {
	entries := []session.Entry{{Snapshot: session.Snapshot{ID: strings.Repeat("a", 32), Preview: "Saved work"}}}
	var output strings.Builder
	_, _, err := runSessionPicker(strings.NewReader("\x03"), &output, entries, sessionPickerOptions{visible: 1, width: 80, height: 9})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), selectorLeaveHint) {
		t.Fatalf("selector header = %q", output.String())
	}
}

func TestEmptyLaunchNotSaved(t *testing.T) {
	u, m := persistenceUI(t)
	m.agents = m.agents[:1]
	delete(u.views, "agent-1")
	for i := range m.agents {
		m.agents[i].State = json.RawMessage(`{"Messages":[{"Role":"system","Content":"system"}]}`)
	}
	store, _ := session.Open(t.TempDir(), u.root)
	if err := u.EnableSessions(store, SessionBuilders{}); err != nil {
		t.Fatal(err)
	}
	defer u.closeSession()
	if err := u.saveSession(false); err != nil {
		t.Fatal(err)
	}
	entries, err := store.List()
	if err != nil || len(entries) != 0 {
		t.Fatalf("saved empty launch: %v %v", entries, err)
	}
}

func TestSessionWithoutUserPromptNotSaved(t *testing.T) {
	for _, scenario := range []struct {
		name  string
		setup func(*UI, *persistenceManager)
	}{
		{"slash commands", func(u *UI, _ *persistenceManager) {
			u.views["main"].display.AddLine("> /help")
			u.views["main"].display.AddLine("> /model other-model")
			u.views["main"].display.AddLine("> /resume")
		}},
		{"unsent draft", func(u *UI, _ *persistenceManager) {
			u.inputController.drafts["main"] = "unfinished prompt"
		}},
		{"idle agent tabs", func(_ *UI, _ *persistenceManager) {}},
		{"settings", func(u *UI, _ *persistenceManager) {
			u.verbose = true
		}},
		{"rejected prompt", func(u *UI, m *persistenceManager) {
			m.submitErr = errors.New("prompt rejected")
			u.views["main"].display.AddLine("> rejected prompt")
			if err := u.runActiveTask(context.Background(), "rejected prompt"); !errors.Is(err, m.submitErr) {
				t.Fatal(err)
			}
		}},
		{"empty user message", func(_ *UI, m *persistenceManager) {
			m.agents[0].State = json.RawMessage(`{"Messages":[{"Role":"user","Content":"  "}]}`)
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			u, m := persistenceUI(t)
			for i := range m.agents {
				m.agents[i].State = json.RawMessage(`{"Messages":[{"Role":"system","Content":"system"}]}`)
			}
			store, err := session.Open(t.TempDir(), u.root)
			if err != nil {
				t.Fatal(err)
			}
			if err := u.EnableSessions(store, SessionBuilders{}); err != nil {
				t.Fatal(err)
			}
			scenario.setup(u, m)
			if err := u.saveSession(false); err != nil {
				t.Fatal(err)
			}
			u.closeSession()
			entries, err := store.List()
			if err != nil || len(entries) != 0 {
				t.Fatalf("saved session without user prompt: %+v, %v", entries, err)
			}
		})
	}
}

func TestSessionConversationAndWorkSaved(t *testing.T) {
	for _, scenario := range []struct {
		name  string
		setup func(*UI, *persistenceManager)
	}{
		{"main prompt", func(_ *UI, m *persistenceManager) {
			m.agents[0].State = json.RawMessage(`{"Messages":[{"Role":"user","Content":"question"}]}`)
		}},
		{"other tab prompt", func(_ *UI, m *persistenceManager) {
			m.agents[1].State = json.RawMessage(`{"Messages":[{"Role":"user","Content":"question"}]}`)
		}},
		{"image prompt", func(_ *UI, m *persistenceManager) {
			m.agents[0].State = json.RawMessage(`{"Messages":[{"Role":"user","Images":[{"MIMEType":"image/png","Data":"image"}]}]}`)
		}},
		{"queued prompt", func(_ *UI, m *persistenceManager) {
			m.work = &session.WorkHistory{Records: []session.WorkRecord{{Prompt: "queued question", Status: "queued"}}}
		}},
		{"work after reset", func(_ *UI, m *persistenceManager) {
			m.work = &session.WorkHistory{Records: []session.WorkRecord{{Prompt: "question", Status: "completed"}}}
		}},
		{"steering history", func(_ *UI, m *persistenceManager) {
			m.work = &session.WorkHistory{SteeringEvents: []session.SteeringEvent{{Input: session.SteeringInput{Text: "follow-up"}}}}
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			u, m := persistenceUI(t)
			for i := range m.agents {
				m.agents[i].State = json.RawMessage(`{"Messages":[{"Role":"system","Content":"system"}]}`)
			}
			store, err := session.Open(t.TempDir(), u.root)
			if err != nil {
				t.Fatal(err)
			}
			if err := u.EnableSessions(store, SessionBuilders{}); err != nil {
				t.Fatal(err)
			}
			scenario.setup(u, m)
			u.inputController.drafts["main"] = "next draft"
			if err := u.saveSession(false); err != nil {
				t.Fatal(err)
			}
			u.closeSession()
			entries, err := store.List()
			if err != nil || len(entries) != 1 || entries[0].Left.IsZero() {
				t.Fatalf("conversation or work not saved: %+v, %v", entries, err)
			}
			// Listing is metadata-only; the conversation payload is read back
			// through Load, which is what resume uses.
			saved, err := store.Load(entries[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			var presentation savedPresentation
			if err := json.Unmarshal(saved.Attachment.Data, &presentation); err != nil {
				t.Fatal(err)
			}
			if presentation.Drafts["main"] != "next draft" || len(saved.Agents) != 2 {
				t.Fatal("started conversation lost draft or tabs")
			}
		})
	}
}

func TestEmptySessionDoesNotSaveAfterPreviousSnapshot(t *testing.T) {
	u, m := persistenceUI(t)
	m.agents = m.agents[:1]
	delete(u.views, "agent-1")
	m.agents[0].State = json.RawMessage(`{"Messages":[{"Role":"system","Content":"system"}]}`)
	store, _ := session.Open(t.TempDir(), u.root)
	current, err := store.New()
	if err != nil {
		t.Fatal(err)
	}
	// A prior save must not make a later empty session eligible for saving.
	current.Saved = time.Now().UTC()
	u.installSessionService(store, current, SessionBuilders{})
	defer u.closeSession()
	if err := u.saveSession(false); err != nil {
		t.Fatal(err)
	}
	entries, err := store.List()
	if err != nil || len(entries) != 0 {
		t.Fatalf("saved empty session after previous snapshot: %v %v", entries, err)
	}
}

func (u *UI) setTestAgentManager(manager AgentController) { u.manager = manager }

func (u *UI) RestorePresentation(data json.RawMessage) error {
	var presentation savedPresentation
	if err := json.Unmarshal(data, &presentation); err != nil {
		return err
	}
	if err := presentation.hydrate(u.views, u.manager); err != nil {
		return err
	}
	u.applySessionPresentationLocked(presentation)
	return nil
}

func testPresentationAttachment(t *testing.T, presentation savedPresentation) *session.Attachment {
	t.Helper()
	data, err := json.Marshal(presentation)
	if err != nil {
		t.Fatal(err)
	}
	return &session.Attachment{Kind: presentationKind, Version: presentationVersion, Data: data}
}

func restoredPersistenceManager(views AgentViewTarget, snap session.Snapshot) (AgentController, error) {
	for _, item := range snap.Agents {
		summary := item.Summary
		views.AddAgentView(summary.ID, summary.Provider, summary.Model)
	}
	return &persistenceManager{agents: snap.Agents, events: make(chan session.Event)}, nil
}

func TestResumeSaveFailureDiscardsStagedViewsAndManager(t *testing.T) {
	u, original := persistenceUI(t)
	defer original.Shutdown()
	store, err := session.Open(t.TempDir(), u.root)
	if err != nil {
		t.Fatal(err)
	}
	target, err := store.New()
	if err != nil {
		t.Fatal(err)
	}
	target.Agents, target.NextID = original.SaveAgents()
	if err := store.Save(target); err != nil {
		t.Fatal(err)
	}
	var staged AgentController
	builder := func(views AgentViewTarget, snap session.Snapshot) (AgentController, error) {
		manager, err := restoredPersistenceManager(views, snap)
		staged = manager
		display, _ := views.AddAgentView("main", "test", "replacement")
		fmt.Fprintln(display, "staged output")
		return manager, err
	}
	if err := u.EnableSessions(store, SessionBuilders{Restore: builder}); err != nil {
		t.Fatal(err)
	}
	current := u.persistence.Current().ID
	oldView := u.views["main"]
	u.inputController.drafts["main"] = "current draft"
	store.SetSnapshotFilter(func(s session.Snapshot) (session.Snapshot, error) {
		if s.ID == current {
			return session.Snapshot{}, errors.New("checkpoint blocked")
		}
		return s, nil
	})
	err = u.restoreSession(target.ID)
	if err == nil || !strings.Contains(err.Error(), "cannot save current session: checkpoint blocked") {
		t.Fatalf("resume error = %v", err)
	}
	if u.persistence.Current().ID != current || u.manager != original || u.views["main"] != oldView || u.inputController.drafts["main"] != "current draft" {
		t.Fatal("failed resume changed the current session")
	}
	select {
	case <-staged.Events():
	default:
		t.Fatal("staged manager did not shut down")
	}
	output, err := os.ReadFile(u.view.out.Name())
	if err != nil || strings.Contains(string(output), "staged output") {
		t.Fatalf("staged output reached the terminal: %q, %v", output, err)
	}
}

func TestDelegationCallbackSizesReplayOnce(t *testing.T) {
	u, m := persistenceUI(t)
	m.work = &session.WorkHistory{Delegations: []session.DelegationEvent{
		{Sequence: 1, AgentID: "agent-1", Status: "completed"},
		{Sequence: 2, AgentID: "agent-2", Status: "completed", CallbackBytes: 9523, TotalCallbackBytes: 14000},
	}}
	u.SetAgentManager(m)
	u.shutdownAgentManager()
	u.replayDelegationEvents()
	lines := strings.Join(u.views["main"].display.Lines(), "\n")
	if strings.Count(lines, "callback 9523 bytes") != 1 || !strings.Contains(lines, "session total 14000 bytes") || strings.Contains(lines, "callback 0 bytes") {
		t.Fatalf("unexpected callback notices: %s", lines)
	}
}

func TestDelegatedTaskShowsOneNoticeWithoutEchoingCallback(t *testing.T) {
	provider := &recordingPlanProvider{name: "ollama", models: []string{"shared"}}
	u, host, _ := newPlanActTestUI(t, provider)
	worker, err := host.Create("shared")
	if err != nil {
		t.Fatal(err)
	}
	task := strings.Repeat("worker-only details\n", 100) + "end"
	_, err = host.SubmitPrompt(session.PromptSubmission{AgentID: worker.ID, Prompt: task, Intent: session.IntentQueue, Source: "delegation", Actor: "main"})
	if err != nil {
		t.Fatal(err)
	}
	waitForIdleAgent(t, host, worker.ID)
	waitForIdleAgent(t, host, "main")
	host.FlushEvents()
	req, ok := provider.lastRequest()
	if !ok || len(req.Messages) == 0 || !strings.Contains(req.Messages[len(req.Messages)-1].Content, task+"\nOutcome: implemented") {
		t.Fatal("main did not receive the complete delegated task and reply")
	}
	lines := strings.Join(u.views["main"].display.Lines(), "\n")
	if strings.Contains(lines, "worker-only details") || strings.Contains(lines, "Sub-agent callback") ||
		strings.Count(lines, "completed") != 1 || !strings.Contains(lines, "session total") {
		t.Fatalf("expected a single callback notice in main, got %q", lines)
	}
}
