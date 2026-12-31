package tui

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"qcode/internal/lineedit"
	"qcode/internal/question"
	"qcode/internal/redaction"
	"qcode/internal/session"
)

type fakeInputHost struct {
	mu                sync.Mutex
	manager           AgentController
	activeAgent       string
	runner            Runner
	workdir           string
	width             int
	height            int
	fixedInput        bool
	rawBeginCount     int
	rawEndCount       int
	systemMessages    []string
	uiEvents          int
	presentations     int
	removedViews      []string
	switchedTo        []string
	repaints          int
	sessionSaves      int
	views             map[string]bool
	browsing          bool
	anchor            historyPosition
	restoredPrompts   int
	menuDismissed     int
	menuUpdated       []string
	relativeSwitches  []int
	executedDecisions []string
}

func (h *fakeInputHost) Manager() AgentController     { return h.manager }
func (h *fakeInputHost) ActiveAgentID() string        { return h.activeAgent }
func (h *fakeInputHost) Runner() Runner               { return h.runner }
func (h *fakeInputHost) WorkingDirectory() string     { return h.workdir }
func (h *fakeInputHost) Redaction() *redaction.Policy { return nil }
func (h *fakeInputHost) ScreenSize() (int, int)       { return h.width, h.height }
func (h *fakeInputHost) ColorEnabled() bool           { return false }
func (h *fakeInputHost) UnicodeEnabled() bool         { return false }
func (h *fakeInputHost) FixedInput() bool             { return h.fixedInput }
func (h *fakeInputHost) CurrentInputPrompt() string   { return inputPrompt }
func (h *fakeInputHost) RestoreInputPrompt() {
	h.mu.Lock()
	h.restoredPrompts++
	h.mu.Unlock()
}
func (h *fakeInputHost) ResetPage() {}
func (h *fakeInputHost) BeginRawSelector() {
	h.mu.Lock()
	h.rawBeginCount++
	h.mu.Unlock()
}
func (h *fakeInputHost) EndRawSelector() {
	h.mu.Lock()
	h.rawEndCount++
	h.mu.Unlock()
}
func (h *fakeInputHost) RenderInput(string, string, int) {}
func (h *fakeInputHost) PrintSystemMessage(m string) {
	h.mu.Lock()
	h.systemMessages = append(h.systemMessages, m)
	h.mu.Unlock()
}
func (h *fakeInputHost) SignalUIEvent() {
	h.mu.Lock()
	h.uiEvents++
	h.mu.Unlock()
}
func (h *fakeInputHost) SignalPresentation() {
	h.mu.Lock()
	h.presentations++
	h.mu.Unlock()
}
func (h *fakeInputHost) UpdateActiveCancellation()       {}
func (h *fakeInputHost) HandlePendingPanelKey(rune) bool { return false }
func (h *fakeInputHost) ToggleActivityDetails()          {}
func (h *fakeInputHost) ShowPage(int)                    {}
func (h *fakeInputHost) ShowScroll(int) bool             { return false }
func (h *fakeInputHost) ShowHistoryBoundary(bool) bool   { return false }
func (h *fakeInputHost) ToggleQueuePanel()               {}
func (h *fakeInputHost) ToggleTodoPanel()                {}
func (h *fakeInputHost) RequestPlanView() bool           { return false }
func (h *fakeInputHost) ExecuteModeDecision(_ context.Context, kind session.InteractionKind, decision string) {
	h.mu.Lock()
	h.executedDecisions = append(h.executedDecisions, string(kind)+":"+decision)
	h.mu.Unlock()
}
func (h *fakeInputHost) SwitchRelative(direction int) {
	h.mu.Lock()
	h.relativeSwitches = append(h.relativeSwitches, direction)
	h.mu.Unlock()
}
func (h *fakeInputHost) RemoveAgentView(id string) {
	h.mu.Lock()
	h.removedViews = append(h.removedViews, id)
	delete(h.views, id)
	h.mu.Unlock()
}
func (h *fakeInputHost) SwitchAgent(id string) error {
	h.mu.Lock()
	h.switchedTo = append(h.switchedTo, id)
	h.activeAgent = id
	h.mu.Unlock()
	return nil
}
func (h *fakeInputHost) RepaintActive() {
	h.mu.Lock()
	h.repaints++
	h.mu.Unlock()
}
func (h *fakeInputHost) RequestSessionSave() {
	h.mu.Lock()
	h.sessionSaves++
	h.mu.Unlock()
}
func (h *fakeInputHost) UpdateCommandMenu(line string) {
	h.mu.Lock()
	h.menuUpdated = append(h.menuUpdated, line)
	h.mu.Unlock()
}
func (h *fakeInputHost) DismissCommandMenu() {
	h.mu.Lock()
	h.menuDismissed++
	h.mu.Unlock()
}
func (h *fakeInputHost) SavedViewportState() (bool, historyPosition) {
	return h.browsing, h.anchor
}
func (h *fakeInputHost) RestoreViewportState(browsing bool, anchor historyPosition) {
	h.browsing, h.anchor = browsing, anchor
}
func (h *fakeInputHost) HasView(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.views[id]
}

func TestInputControllerStandaloneLifecycle(t *testing.T) {
	reader := newInterruptReader(strings.NewReader(""))
	term := lineedit.NewTerminal(readWriter{Reader: reader, Writer: io.Discard}, inputPrompt)
	host := &fakeInputHost{
		activeAgent: "agent-1",
		width:       80,
		height:      24,
		fixedInput:  true,
		views:       map[string]bool{"main": true, "agent-1": true},
	}
	ctrl := NewInputController(nil, reader, term, host)
	ctrl.InstallHooks()

	// Raw selector balances begin/end and raw reader mode.
	var sawRaw bool
	if err := ctrl.RunRawSelector(func(*interruptReader) error {
		sawRaw = ctrl.IsRaw()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !sawRaw || ctrl.IsRaw() || host.rawBeginCount != 1 || host.rawEndCount != 1 {
		t.Fatalf("raw selector state: sawRaw=%v raw=%v begin=%d end=%d", sawRaw, ctrl.IsRaw(), host.rawBeginCount, host.rawEndCount)
	}

	// Drafts + closure cleanup cancel pending requests and fall back to main.
	ctrl.SetDraft("main", "keep main")
	ctrl.SetDraft("agent-1", "discard worker")
	req := &questionRequest{agentID: "agent-1", result: make(chan questionResult, 1)}
	ctrl.questions = []*questionRequest{req}
	ctrl.QueueAgentClosures([]string{"agent-1"})
	ctrl.HandlePendingAgentClosures()
	if host.activeAgent != "main" {
		t.Fatalf("activeAgent = %q, want main", host.activeAgent)
	}
	if ctrl.Draft("agent-1") != "" || ctrl.Draft("main") != "keep main" {
		t.Fatalf("drafts after closure: main=%q worker=%q", ctrl.Draft("main"), ctrl.Draft("agent-1"))
	}
	select {
	case res := <-req.result:
		if res.err != context.Canceled {
			t.Fatalf("question cancel err = %v, want context.Canceled", res.err)
		}
	case <-time.After(time.Second):
		t.Fatal("pending question was not cancelled on agent closure")
	}

	// Standalone questionnaire answers without constructing UI.
	qReader := newInterruptReader(nil)
	qTerm := lineedit.NewTerminal(readWriter{Reader: qReader, Writer: io.Discard}, inputPrompt)
	qCtrl := NewInputController(nil, qReader, qTerm, host)
	done := make(chan []string, 1)
	go func() {
		answers, err := qCtrl.RunQuestionnaire(context.Background(), []question.Question{
			{Text: "Pick option", Options: []string{"Alpha", "Beta"}},
		})
		if err != nil {
			t.Errorf("questionnaire error: %v", err)
		}
		done <- answers
	}()
	qReader.route([]byte("2\r"))
	select {
	case answers := <-done:
		if len(answers) != 1 || answers[0] != "Beta" {
			t.Fatalf("answers = %v, want [Beta]", answers)
		}
	case <-time.After(time.Second):
		t.Fatal("standalone questionnaire timed out")
	}
}
