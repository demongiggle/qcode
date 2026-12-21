package tui

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"qcode/internal/session"
)

type countedHistory struct {
	historyDisplay
	snapshots int
}

func (h *countedHistory) Snapshot() historySnapshot {
	h.snapshots++
	return h.historyDisplay.Snapshot()
}

func TestFixedTaskIndicatorDoesNotRebuildIdleHistory(t *testing.T) {
	for _, status := range []session.Status{session.StatusIdle, session.StatusCompleted, session.StatusCancelled, session.StatusWaitingForApproval} {
		t.Run(string(status), func(t *testing.T) {
			u, _ := layoutFixture(t)
			u.manager.(*layoutManager).states["main"] = status
			history := &countedHistory{historyDisplay: u.view.display}
			u.view.display = history
			u.termView().RenderInput(inputPrompt, "draft", 3)
			initial, _ := u.view.out.Stat()
			history.snapshots = 0
			for i := 0; i < 10; i++ {
				u.termView().DrawTaskIndicator()
				u.termView().RefreshStatusBar()
			}
			if history.snapshots != 0 {
				t.Fatalf("idle ticks rebuilt history %d times", history.snapshots)
			}
			final, _ := u.view.out.Stat()
			if final.Size() != initial.Size() {
				t.Fatal("idle ticks wrote unchanged screen rows")
			}
		})
	}
}

type indicatorManager struct {
	*layoutManager
	progress *session.Progress
}

func TestFixedTaskIndicatorRestoresInvalidFrameOnce(t *testing.T) {
	for _, height := range []int{3, 24} {
		t.Run(fmt.Sprintf("height=%d", height), func(t *testing.T) {
			u, _ := layoutFixture(t)
			u.manager.(*layoutManager).states["main"] = session.StatusCompleted
			history := &countedHistory{historyDisplay: u.view.display}
			u.view.display = history
			u.termView().RenderInput(inputPrompt, "draft", 3)
			u.view.height = height
			u.view.inputFrame = ""
			u.termView().DrawTaskIndicator()
			if u.view.inputFrame == "" || len(u.view.inputScreenRows) != height+1 {
				t.Fatal("invalid screen frame was not restored")
			}
			history.snapshots = 0
			initial, _ := u.view.out.Stat()
			u.termView().DrawTaskIndicator()
			final, _ := u.view.out.Stat()
			if history.snapshots != 0 || initial.Size() != final.Size() {
				t.Fatal("restored idle screen kept repainting")
			}
		})
	}
}

func (m *indicatorManager) Summary(id string) (session.Summary, error) {
	summary, err := m.layoutManager.Summary(id)
	summary.Progress = m.progress
	return summary, err
}

func TestFixedTaskIndicatorAnimatesOnlyItsRow(t *testing.T) {
	u, _ := layoutFixture(t)
	now := time.UnixMilli(0)
	u.manager = &indicatorManager{layoutManager: u.manager.(*layoutManager),
		progress: &session.Progress{Summary: "Waiting for model response", StartedAt: now}}
	history := &countedHistory{historyDisplay: u.view.display}
	u.view.display = history
	u.termView().RenderInput(inputPrompt, "unfinished draft", 5)
	u.termView().DrawFixedTaskIndicatorLocked(now)
	previous := append([]string(nil), u.view.inputScreenRows...)
	row, column := u.view.inputCursorRow, u.view.inputCursorColumn
	before, _ := u.view.out.Stat()
	history.snapshots = 0
	u.termView().DrawFixedTaskIndicatorLocked(now.Add(1100 * time.Millisecond))
	data, err := os.ReadFile(u.view.out.Name())
	if err != nil {
		t.Fatal(err)
	}
	update := string(data[before.Size():])
	for _, unwanted := range []string{"\x1b[2K", "\x1b[?25l", "\x1b[?25h", "Waiting", "Ctrl+C"} {
		if strings.Contains(update, unwanted) {
			t.Fatalf("spinner tick disturbed unchanged content with %q: %q", unwanted, update)
		}
	}
	if history.snapshots != 0 {
		t.Fatal("spinner animation rebuilt history")
	}
	if !strings.Contains(u.view.inputScreenRows[u.view.inputTaskRow], "1s") || previous[u.view.inputTaskRow] == u.view.inputScreenRows[u.view.inputTaskRow] {
		t.Fatal("indicator did not advance")
	}
	for i := range previous {
		if i != u.view.inputTaskRow && previous[i] != u.view.inputScreenRows[i] {
			t.Fatalf("indicator changed screen row %d", i)
		}
	}
	if u.view.inputCursorRow != row || u.view.inputCursorColumn != column {
		t.Fatal("indicator moved the input cursor")
	}
	for _, mode := range []string{"history", "raw"} {
		t.Run(mode, func(t *testing.T) {
			u.termView().ActiveViewportLocked().browsing = mode == "history"
			if mode == "raw" {
				u.view.commandViewActive = true
			}
			u.termView().DrawFixedTaskIndicatorLocked(now)
			initial, _ := u.view.out.Stat()
			u.termView().DrawFixedTaskIndicatorLocked(now.Add(time.Second))
			final, _ := u.view.out.Stat()
			if final.Size() != initial.Size() || history.snapshots != 0 {
				t.Fatal("animation repainted a paused or modal view")
			}
		})
	}
}

func BenchmarkFixedIdleRefresh(b *testing.B) {
	for _, lines := range []int{10, 5000} {
		b.Run(fmt.Sprintf("lines=%d", lines), func(b *testing.B) {
			out, err := os.CreateTemp(b.TempDir(), "screen")
			if err != nil {
				b.Fatal(err)
			}
			defer out.Close()
			history := newHistoryWriter(io.Discard)
			for i := 0; i < lines; i++ {
				history.AddLine(fmt.Sprintf("\x1b[36mConversation line %d: \x1b[0m%s", i, strings.Repeat("context ", 20)))
			}
			u := &UI{
				manager: &layoutManager{states: map[string]session.Status{"main": session.StatusCompleted}}, activeAgent: "main",
				view: TerminalView{fixedInput: true, out: out, width: 100, height: 30, inputLabel: inputPrompt, display: history},
			}
			u.termView().PaintFixedLocked(0)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				u.termView().DrawTaskIndicator()
				u.termView().RefreshStatusBar()
			}
		})
	}
}

func TestTaskIndicatorMessageUsesSharedRunningState(t *testing.T) {
	now := time.UnixMilli(0)
	if got := taskIndicatorMessage(session.Summary{Status: session.StatusIdle}, true, now, false); got != "" {
		t.Fatalf("idle indicator = %q", got)
	}
	progress := &session.Progress{Summary: "Waiting for model response", StartedAt: now}
	if got := taskIndicatorMessage(session.Summary{Status: session.StatusRunning, QueueDepth: 2, Progress: progress}, true, now, false); !strings.Contains(got, "Waiting (⠋)") || !strings.Contains(got, "2 queued") || !strings.Contains(got, "Ctrl+C: cancel") {
		t.Fatalf("unicode indicator = %q", got)
	}
	if got := taskIndicatorMessage(session.Summary{Status: session.StatusRunning, Progress: progress}, false, now, false); !strings.Contains(got, "Waiting (|)") || strings.Contains(got, "⠋") {
		t.Fatalf("ASCII indicator = %q", got)
	}
	if got := taskIndicatorMessage(session.Summary{Status: session.StatusRunning, QueueDepth: 2}, true, now, false); strings.Contains(got, "Waiting") || !strings.Contains(got, "2 queued") || !strings.Contains(got, "Ctrl+C: cancel") {
		t.Fatalf("tool indicator = %q", got)
	}
}

func TestTaskIndicatorExplainsOperationAndElapsedTime(t *testing.T) {
	now := time.UnixMilli(0)
	summary := session.Summary{
		Status: session.StatusRunning, QueueDepth: 1,
		Progress: &session.Progress{Summary: "Waiting for model response", StartedAt: now.Add(-65 * time.Second)},
	}
	for _, unicodeEnabled := range []bool{true, false} {
		got := taskIndicatorMessage(summary, unicodeEnabled, now, false)
		for _, want := range []string{summary.Progress.Summary, "1m5s", "1 queued", "Ctrl+C: cancel"} {
			if !strings.Contains(got, want) {
				t.Errorf("indicator missing %q: %q", want, got)
			}
		}
	}
	summary.Status = session.StatusWaitingForApproval
	got := taskIndicatorMessage(summary, true, now, false)
	if !strings.Contains(got, "Waiting for input") || strings.Contains(got, "model response") {
		t.Fatalf("approval indicator = %q", got)
	}
	summary.Status = session.StatusCompleted
	if got := taskIndicatorMessage(summary, true, now, false); got != "" {
		t.Fatalf("completed indicator = %q", got)
	}
}

func TestFixedTaskIndicatorKeepsWaitingAndTogglesModelDetails(t *testing.T) {
	u, _ := layoutFixture(t)
	u.view.unicode = true
	d := u.view.display.(*agentDisplay)
	now := time.UnixMilli(5000)
	started := now.Add(-3 * time.Second)

	for _, tc := range []struct {
		phase, compactLabel string
		live                bool
	}{
		{phase: "Waiting for model response", compactLabel: "Waiting for model"},
		{phase: "Receiving model thinking", compactLabel: "Thinking", live: true},
		{phase: "Receiving model response", compactLabel: "Generating response"},
	} {
		t.Run(tc.phase, func(t *testing.T) {
			d.details = false
			if tc.live {
				d.live = &outputGroup{display: d, operation: "thinking", label: "Thinking"}
			} else {
				d.live = nil
			}
			summary := session.Summary{
				Status:   session.StatusRunning,
				Progress: &session.Progress{Summary: tc.phase, StartedAt: started},
			}
			compact := plainHistoryText(u.termView().FixedTaskIndicatorMessageLocked(summary, now))
			if !strings.Contains(compact, tc.compactLabel) {
				t.Fatalf("compact indicator missing Waiting: %q", compact)
			}
			if strings.Contains(compact, tc.phase) || strings.Contains(compact, "3s") {
				t.Fatalf("compact indicator leaked model detail: %q", compact)
			}
			d.details = true
			expanded := plainHistoryText(u.termView().FixedTaskIndicatorMessageLocked(summary, now))
			if !strings.Contains(expanded, "3s") || !strings.Contains(expanded, tc.phase) {
				t.Fatalf("expanded indicator missing Waiting or detail: %q", expanded)
			}
		})
	}

	d.details = false
	d.live = nil
	compacting := plainHistoryText(u.termView().FixedTaskIndicatorMessageLocked(session.Summary{
		Status:   session.StatusRunning,
		Progress: &session.Progress{Summary: "Compacting conversation...", StartedAt: started},
	}, now))
	if !strings.Contains(compacting, "Compacting conversation...") {
		t.Fatalf("compaction progress hidden in compact view: %q", compacting)
	}
}

func TestToastReplacesAndExpiresInPlace(t *testing.T) {
	u, frame := layoutFixture(t)
	u.manager.(*layoutManager).states["main"] = session.StatusIdle
	v := u.termView()
	v.unicode = true
	v.RenderInput(inputPrompt, "draft", 3)
	before := frame()
	now := time.Now()
	v.showToastLocked("First", now)
	if !strings.Contains(frame(), "✓ First") {
		t.Fatal(frame())
	}
	v.showToastLocked("Second", now.Add(time.Second))
	v.DrawFixedTaskIndicatorLocked(now.Add(3*time.Second - time.Nanosecond))
	if !strings.Contains(frame(), "✓ Second") || strings.Contains(frame(), "First") {
		t.Fatal(frame())
	}
	v.DrawFixedTaskIndicatorLocked(now.Add(3 * time.Second))
	if frame() != before {
		t.Fatalf("did not restore initial screen: %s", frame())
	}
}

func TestToastTypingResizeAndPriority(t *testing.T) {
	u, frame := layoutFixture(t)
	u.manager.(*layoutManager).states["main"] = session.StatusIdle
	v := u.termView()
	v.RenderInput(inputPrompt, "", 0)
	v.ShowToast("Model: something long")
	v.RenderInput(inputPrompt, "draft", 5)
	if !strings.Contains(frame(), "draft") || !strings.Contains(frame(), "[OK] Model: something long") {
		t.Fatal(frame())
	}
	v.width = 14
	v.height = 12
	v.RenderInput(inputPrompt, "draft", 5)
	if got := v.inputScreenRows[v.inputTaskRow]; got != "[OK] Model:..." {
		t.Fatalf("ascii row %q", got)
	}
	v.unicode = true
	v.RenderInput(inputPrompt, "draft", 5)
	if got := v.inputScreenRows[v.inputTaskRow]; got != "✓ Model: some…" {
		t.Fatalf("unicode row %q", got)
	}
	v.width = 80
	for _, status := range []session.Status{session.StatusRunning, session.StatusWaitingForApproval, session.StatusFailed, session.StatusClosing} {
		if got := v.FixedTaskIndicatorMessageLocked(session.Summary{Status: status}, time.Now()); strings.Contains(got, "something long") {
			t.Errorf("toast covered %s", status)
		}
	}
	v.ActiveViewportLocked().browsing = true
	if got := v.FixedTaskIndicatorMessageLocked(session.Summary{}, time.Now()); !strings.Contains(got, "History paused") {
		t.Fatal(got)
	}
}

func TestSwitchAgentClearsToast(t *testing.T) {
	out, err := os.CreateTemp(t.TempDir(), "terminal")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	u := New(nil, out, statusRunner{}, "test", "model", t.TempDir())
	m := &persistenceManager{}
	for _, id := range []string{"main", "agent-1"} {
		u.AddAgentView(id, "test", "model")
		m.agents = append(m.agents, session.SavedAgent{Summary: session.Summary{ID: id, Name: id, Status: session.StatusIdle}})
	}
	u.setTestAgentManager(m)
	u.view.fixedInput = true
	u.view.width, u.view.height = 80, 24
	u.view.ShowToast("main only")
	if err := u.switchAgent("agent-1"); err != nil {
		t.Fatal(err)
	}
	if u.view.toastMessage != "" {
		t.Fatal("toast survived tab switch")
	}
}

func TestSkillConfirmationKeepsDetailedLists(t *testing.T) {
	u, _ := layoutFixture(t)
	u.manager.(*layoutManager).states["main"] = session.StatusIdle
	v := u.termView()
	v.width = 32
	v.confirmSkillSelection([]string{"short"}, nil)
	if !strings.Contains(v.toastMessage, "short") {
		t.Fatal("missing skill toast")
	}
	v.confirmSkillSelection([]string{"first-long-name", "second-long-name"}, nil)
	history := strings.Join(v.display.Lines(), "\n")
	if strings.Contains(history, "short") || !strings.Contains(history, "second-long-name") {
		t.Fatalf("unexpected history %q", history)
	}
}
