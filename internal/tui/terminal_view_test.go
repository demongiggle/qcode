package tui

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"qcode/internal/session"
)

type fakeTerminalViewHost struct {
	manager       AgentController
	activeAgent   string
	runner        Runner
	views         map[string]*agentView
	inputCtrl     *InputController
	provider      string
	model         string
	root          string
	remoteRunning bool
	autoreviewOn  bool
	presentations int
	sessionSaves  int
	saveFailed    bool
	saveSaved     bool
}

func (h *fakeTerminalViewHost) Manager() AgentController     { return h.manager }
func (h *fakeTerminalViewHost) ActiveAgentID() string        { return h.activeAgent }
func (h *fakeTerminalViewHost) Runner() Runner               { return h.runner }
func (h *fakeTerminalViewHost) ActiveView() *agentView       { return h.views[h.activeAgent] }
func (h *fakeTerminalViewHost) Views() map[string]*agentView { return h.views }
func (h *fakeTerminalViewHost) DisplaySummaries() []session.Summary {
	if h.manager == nil {
		return nil
	}
	return h.manager.List()
}
func (h *fakeTerminalViewHost) StatusLabels() (string, string, string, string, string, string, string, string) {
	return h.provider, h.model, h.root, "90% left", "100", "", "", ""
}
func (h *fakeTerminalViewHost) RemoteRunning() bool { return h.remoteRunning }
func (h *fakeTerminalViewHost) AutoreviewStatusPrefix(bar string, unicode, color bool) string {
	return autoreviewPrefixFor(bar, h.autoreviewOn, unicode, color)
}
func (h *fakeTerminalViewHost) InputController() *InputController { return h.inputCtrl }
func (h *fakeTerminalViewHost) RemoteLoginRows(int, int) []string { return nil }
func (h *fakeTerminalViewHost) HasRemoteLogin() bool              { return false }
func (h *fakeTerminalViewHost) RemoteLoginHeading(row string) string {
	return row
}
func (h *fakeTerminalViewHost) SignalPresentation()      { h.presentations++ }
func (h *fakeTerminalViewHost) RequestSessionSave()      { h.sessionSaves++ }
func (h *fakeTerminalViewHost) SaveStatus() (bool, bool) { return h.saveFailed, h.saveSaved }

func TestTerminalViewStandaloneRenderThemeAndPaging(t *testing.T) {
	out, err := os.CreateTemp(t.TempDir(), "termview")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()

	inputCtrl := NewInputController(nil, newInterruptReader(nil), nil, nil)
	host := &fakeTerminalViewHost{
		activeAgent:  "main",
		provider:     "openai",
		model:        "gpt-5",
		root:         "/tmp/project",
		autoreviewOn: true,
		inputCtrl:    inputCtrl,
	}
	tv := NewTerminalView(out, 80, 14, false, host)
	tv.fixedInput = true
	tv.inputLabel = inputPrompt
	history := newHistoryWriter(io.Discard)
	for i := 1; i <= 25; i++ {
		history.AddLine(fmt.Sprintf("history line %02d", i))
	}
	tv.display = history

	// Status bar reflects host labels and autoreview prefix without UI.
	bar := tv.StatusBar()
	if !strings.Contains(bar, "[AR]") || !strings.Contains(bar, "gpt-5") {
		t.Fatalf("status bar = %q", bar)
	}

	// Fixed-screen rendering paints transcript, composer, and footer rows.
	tv.RenderInput(inputPrompt, "hello", 5)
	screen := strings.Join(tv.inputScreenRows, "\n")
	if !strings.Contains(screen, "history line 25") || !strings.Contains(screen, "> hello") {
		t.Fatalf("fixed screen missing transcript or prompt:\n%s", screen)
	}
	if got := inputCtrl.Draft("main"); got != "hello" {
		t.Fatalf("draft = %q, want hello", got)
	}

	// Paging pauses viewport and scrolling returns to live tail.
	tv.ShowPage(1)
	if !tv.ActiveViewportLocked().browsing {
		t.Fatal("expected viewport to enter browsing mode on PageUp")
	}
	tv.ResetPage()
	if tv.ActiveViewportLocked().browsing {
		t.Fatal("expected ResetPage to resume live tail")
	}

	// Theme switching updates palette and notifies presentation listeners.
	before := host.presentations
	if err := tv.SetTheme("catppuccin-mocha"); err != nil {
		t.Fatalf("SetTheme failed: %v", err)
	}
	if tv.CurrentTheme().ID != "catppuccin-mocha" || host.presentations <= before {
		t.Fatalf("theme=%q presentations=%d->%d", tv.CurrentTheme().ID, before, host.presentations)
	}

	// Raw selector lifecycle toggles commandViewActive cleanly.
	tv.BeginRawSelector()
	if !tv.commandViewActive {
		t.Fatal("expected commandViewActive during raw selector")
	}
	tv.EndRawSelector()
	if tv.commandViewActive {
		t.Fatal("expected commandViewActive cleared after EndRawSelector")
	}
}
