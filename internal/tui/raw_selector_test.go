package tui

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"qcode/internal/lineedit"
	"qcode/internal/session"
)

func TestRawSelectorUsesOnlyOutputViewport(t *testing.T) {
	out, err := os.CreateTemp(t.TempDir(), "screen")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	u := &UI{view: TerminalView{fixedInput: true, out: out, width: 80, height: 24}}
	bottom := u.view.height - 1 - u.termView().StatusLinesLocked()
	u.termView().BeginRawSelector()
	data, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if !strings.Contains(got, fmt.Sprintf("\x1b[2;%dr\x1b[2;1H", bottom)) {
		t.Fatalf("selector region = %q", got)
	}
	if !strings.Contains(got, "Ctrl+C closes view") {
		t.Fatalf("selector did not show its own close instruction: %q", got)
	}
}

func TestCommandViewFooterStaysStableDuringStatusUpdates(t *testing.T) {
	for _, hideMetrics := range []bool{true, false} {
		t.Run(fmt.Sprintf("hide metrics=%t", hideMetrics), func(t *testing.T) {
			u, _ := layoutFixture(t)
			u.view.statusActive = true
			u.provider, u.model, u.root, u.view.width, u.view.unicode = "ollama", "qwen", "/w", 40, true
			if hideMetrics {
				u.SetStatuslineHidden([]string{"ctx", "tok"})
			}
			if got := u.termView().StatusLinesLocked(); got != 1 {
				t.Fatalf("initial status rows = %d, want %d", got, 1)
			}
			u.termView().BeginRawSelector()
			visible := u.termView().CommandViewHeightLocked()
			before := fileSize(t, u.view.out)
			if hideMetrics {
				u.SetStatuslineHidden(nil)
			} else {
				u.SetStatuslineHidden([]string{"ctx", "tok"})
			}
			u.termView().DrawStatusBar()
			data, err := os.ReadFile(u.view.out.Name())
			if err != nil {
				t.Fatal(err)
			}
			update := string(data[before:])
			if strings.Contains(update, "\x1b[2;") || u.termView().CommandViewHeightLocked() != visible {
				t.Fatal("status update moved the command view's cursor or scroll boundary")
			}
			modalRows := 2
			if hideMetrics {
				modalRows = 1
			}
			if statusBarLineCount(u.view.statusBarText) != modalRows || !strings.Contains(update, "Ctrl+C closes view") {
				t.Fatal("status update displaced the command view's footer")
			}
			u.termView().EndRawSelector()
			if got := u.termView().StatusLinesLocked(); got != 1 {
				t.Fatalf("restored status rows = %d, want %d", got, 1)
			}
		})
	}
}

type commandViewManager struct {
	*layoutManager
	records   []session.WorkRecord
	cancelled bool
}

func (m *commandViewManager) WorkRecords() []session.WorkRecord { return m.records }
func (m *commandViewManager) Cancel(string) error {
	m.cancelled = true
	return nil
}

func TestCommandViewsHideConversationControlsAndKeepAgentRunning(t *testing.T) {
	for _, view := range []struct {
		name, marker string
		open         func(*UI) error
	}{
		{"history", "History: main", func(u *UI) error { u.showHistory(context.Background()); return nil }},
		{"plan", "Plan view", func(u *UI) error { return u.showPlanView(context.Background(), "a plan") }},
		{"skill draft", "Skill draft", func(u *UI) error { return u.showSkillPlanView(context.Background(), "a skill draft") }},
		{"remote", "Remote control active", func(u *UI) error {
			return u.showRemoteActive(RemoteStatus{Running: true, Mode: RemoteModeTailscale, URL: "https://example.test"})
		}},
	} {
		t.Run(view.name, func(t *testing.T) {
			u, _ := layoutFixture(t)
			manager := &commandViewManager{layoutManager: u.manager.(*layoutManager), records: []session.WorkRecord{
				historyRecord("request-1", "main", "old prompt", "old response", "completed", false, 1),
			}}
			manager.latest = map[string]string{"main": "current task\nsecond pinned row\nthird pinned row"}
			u.manager = manager
			u.inputController.input = newInterruptReader(nil)
			u.inputController.terminal = lineedit.NewTerminal(readWriter{Reader: u.inputController.input, Writer: u.view.out}, inputPrompt)
			u.inputController.terminal.RenderInput = u.termView().RenderInput
			u.inputController.input.setCancel(func() { _ = manager.Cancel("main") })
			for i := 0; i < 50; i++ {
				u.view.display.AddLine("conversation history")
			}
			u.termView().RenderInput(inputPrompt, "unfinished draft", 4)
			u.termView().ShowPage(1)
			beforeViewport := *u.termView().ActiveViewportLocked()
			before := fileSize(t, u.view.out)
			result := make(chan error, 1)
			finished := make(chan struct{})
			go func() { defer close(finished); result <- view.open(u) }()
			t.Cleanup(func() {
				select {
				case <-finished:
					return
				default:
				}
				u.inputController.input.route([]byte{ctrlC})
				select {
				case <-finished:
				case <-time.After(time.Second):
					t.Error("command view did not close")
				}
			})
			waitCommandView(t, u, view.marker)
			u.termView().DrawTaskIndicator()
			u.termView().DrawStatusBar()
			_, _ = io.WriteString(u.view.display, "background output\n")
			data, err := os.ReadFile(u.view.out.Name())
			if err != nil {
				t.Fatal(err)
			}
			modal := string(data[before:])
			for _, text := range []string{"current task", "+- STEER", "Enter steer", "History paused"} {
				if strings.Contains(modal, text) {
					t.Fatalf("conversation control %q appeared inside command view:\n%s", text, modal)
				}
			}
			for row := 2; row <= u.view.height-u.termView().StatusLinesLocked(); row++ {
				if !strings.Contains(modal, fmt.Sprintf("\x1b[%d;1H\x1b[2K", row)) {
					t.Fatalf("command view did not clear conversation row %d", row)
				}
			}
			if !strings.Contains(modal, "Ctrl+C closes view") {
				t.Fatal("command view did not explain Ctrl+C")
			}
			if view.name == "history" {
				u.inputController.input.route([]byte("\r"))
				waitCommandView(t, u, "History item 1/1")
			}
			u.inputController.input.route([]byte{ctrlC})
			select {
			case err := <-result:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("Ctrl+C did not close the command view")
			}
			if manager.cancelled || manager.states["main"] != session.StatusRunning {
				t.Fatal("closing the command view cancelled the running agent")
			}
			if u.view.inputText != "unfinished draft" || u.view.inputPosition != 4 || u.termView().ActiveViewportLocked().anchor != beforeViewport.anchor || !u.termView().ActiveViewportLocked().browsing {
				t.Fatal("closing the command view lost the draft or history position")
			}
			if !strings.Contains(questionnaireFrame(u), "current task") || !strings.Contains(questionnaireFrame(u), "| > unfinished draft") {
				t.Fatal("closing the command view did not restore conversation controls")
			}
		})
	}
}

func waitCommandView(t *testing.T, u *UI, marker string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		u.view.mu.Lock()
		data, err := os.ReadFile(u.view.out.Name())
		u.view.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), marker) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("command view did not show %q", marker)
		}
		time.Sleep(time.Millisecond)
	}
}
