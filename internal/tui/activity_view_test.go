package tui

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"qcode/internal/redaction"
	"qcode/internal/session"
	"qcode/internal/trace"
	"qcode/internal/transcript"
)

func activityText(u *UI) string {
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	var lines []string
	for _, line := range u.termView().DisplaySnapshotLocked(false).lines {
		if text := plainHistoryText(line.text); text != "" {
			lines = append(lines, text)
		}
	}
	return strings.Join(lines, "\n")
}

func TestParallelActivityViews(t *testing.T) {
	u, _ := persistenceUI(t)
	u.view.fixedInput = true
	logger := trace.NewAnimated(u.views["main"].display, false)
	logger.SetVerbose(true)
	for _, item := range []struct{ action, label string }{
		{"list", "Parallel List src/"},
		{"read", "Parallel Read a.go"},
		{"read", "Parallel Read b.go"},
		{"read", "Read c.go"},
	} {
		span := logger.StartActivity(trace.Activity{Action: item.action, Start: item.label, Completed: item.label})
		span.EndWithOutput(nil, "sample output")
	}
	if got := activityText(u); got != "  ▸ Parallel List src/\n  ▸ Parallel Read a.go, b.go\n  ▸ Read c.go" {
		t.Fatalf("simple view: %q", got)
	}
	u.termView().ToggleActivityDetails()
	got := activityText(u)
	if !strings.Contains(got, "Parallel List src/") || !strings.Contains(got, "Parallel Read a.go") ||
		!strings.Contains(got, "Parallel Read b.go") || strings.Count(got, "sample output") != 4 {
		t.Fatalf("detail view: %q", got)
	}
}

func TestCompactParallelTargets(t *testing.T) {
	u, _ := persistenceUI(t)
	u.view.fixedInput = true
	u.view.width = 80
	logger := trace.NewAnimated(u.views["main"].display, false)
	for _, item := range []struct{ action, prefix string }{
		{"read", "Parallel Read "},
		{"list", "Parallel List "},
		{"search", "Parallel Search workspace for "},
		{"view_image", "Parallel View Image "},
	} {
		for _, target := range []string{"one", "two", "two", "three", "four", "five"} {
			label := item.prefix + target
			logger.StartActivity(trace.Activity{Action: item.action, Start: label, Completed: label}).End(nil)
		}
		if got := activityText(u); !strings.HasSuffix(got, item.prefix+"one, two, three, four, …") {
			t.Fatalf("%s grouping: %q", item.action, got)
		}
	}
	u.view.width = 34
	if got := activityText(u); !strings.HasPrefix(got, "  ▸ Parallel Read one, two, …\n") {
		t.Fatalf("narrow view: %q", got)
	}
}

func TestParallelActivityWidth(t *testing.T) {
	targets := []string{"config.go", "foo.go", "very-long-filename.go"}
	if got := parallelActivityLabel("Parallel Read ", targets, 35, false); got != "Parallel Read config.go, ..." {
		t.Fatalf("narrow ASCII row: %q", got)
	}
	if got := parallelActivityLabel("Parallel Read ", targets, 36, false); got != "Parallel Read config.go, foo.go, ..." {
		t.Fatalf("ASCII row: %q", got)
	}
	if got := parallelActivityLabel("Parallel Read ", []string{"中文檔案.go"}, 19, true); got != "Parallel Read 中文…" {
		t.Fatalf("wide characters: %q", got)
	}
}

func TestCompactGroupsAcrossDiffsAndRestore(t *testing.T) {
	u, _ := persistenceUI(t)
	u.view.fixedInput = true
	d := u.views["main"].display
	w := u.views["main"].response
	logger := trace.NewAnimated(d, false)
	logger.SetVerbose(true)
	for _, path := range []string{"a.go", "b.go"} {
		edit := logger.StartActivity(trace.Activity{Action: "edit", Start: "Editing " + path, Completed: "Edited " + path})
		span := logger.Start("tool", "edit", map[string]any{"path": path})
		if got := activityText(u); got != "  ▸ Editing "+path {
			t.Fatalf("live edit %q: %q", path, got)
		}
		span.End(nil)
		edit.EndWithOutput(nil, "edit result")
		w.WriteDiff("--- a/" + path + "\n+++ b/" + path + "\n-old\n+new")
	}
	read := logger.StartActivity(trace.Activity{Action: "read", Start: "Reading c.go", Completed: "Read c.go"})
	if got := activityText(u); got != "  ▸ Edited b.go\n  ▸ Reading c.go" {
		t.Fatalf("clean view: %q", got)
	}
	// Keyboard shortcut works mid-task and remains local to this tab.
	if !u.inputController.terminal.KeyHandler('\x0f') {
		t.Fatal("Ctrl+O was not handled")
	}
	if u.views["agent-1"].display.details {
		t.Fatal("other tab expanded")
	}
	if got := activityText(u); !strings.Contains(got, "Edited a.go") || !strings.Contains(got, "edit result") || !strings.Contains(got, "+new") {
		t.Fatalf("expanded view: %q", got)
	}
	if remote := u.RemotePresentation(); remote.Views[0].CompactRows == nil && remote.Views[1].CompactRows == nil {
		t.Fatal("terminal toggle disabled remote clean view")
	}
	u.inputController.terminal.KeyHandler('\x0f')
	read.End(errors.New("file missing"))
	fmt.Fprintln(transcript.NewGroup(d), "assistant answer")
	if got := activityText(u); !strings.Contains(got, "file missing") || !strings.Contains(got, "assistant answer") {
		t.Fatalf("missing failure or answer: %q", got)
	}
	data, err := json.Marshal(u.snapshotPresentation())
	if err != nil {
		t.Fatal(err)
	}
	restored, _ := persistenceUI(t)
	if err := restored.RestorePresentation(data); err != nil {
		t.Fatal(err)
	}
	restored.view.fixedInput = true
	if got, want := activityText(restored), activityText(u); got != want {
		t.Fatalf("restored %q, want %q", got, want)
	}
	if _, _, ok := w.WriteStoredDiff(1); !ok || !strings.Contains(activityText(u), "+new") {
		t.Fatal("explicit /diff hidden in clean mode")
	}
	raw := renderExportTranscript(d.ExportSnapshot())
	if !strings.Contains(raw, "Edited a.go") || !strings.Contains(raw, "edit result") || strings.Contains(raw, "Ctrl+O") {
		t.Fatal("raw export lost details or included interface controls")
	}
}

func TestThinkingToggleWhileStreaming(t *testing.T) {
	u, d, _ := groupedTestUI()
	u.view.fixedInput = true
	disabled := false
	policy, err := redaction.New(redaction.Config{Terminal: &disabled}, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := u.view.responseWriter
	w.SetRedaction(policy)
	u.view.redaction = policy
	w.BeginResponse()
	w.BeginThinking()
	fmt.Fprint(w, "first thought\nsecond partial")
	if got := activityText(u); got != "  ▸ Thinking" {
		t.Fatalf("clean thinking: %q", got)
	}
	u.termView().ToggleActivityDetails()
	if got := activityText(u); !strings.Contains(got, "first thought") || !strings.Contains(got, "second partial") {
		t.Fatalf("expanded thinking: %q", got)
	}
	if got := renderExportTranscript(d.ExportSnapshot()); strings.Contains(got, "second partial") {
		t.Fatalf("uncommitted preview archived: %s", got)
	}
	u.termView().ToggleActivityDetails()
	d.live.started = time.Now().Add(-3 * time.Second)
	w.EndThinking()
	fmt.Fprint(w, "visible reply")
	if got := activityText(u); got != "  ▸ Thought for 3s\nvisible reply" {
		t.Fatalf("response transition: %q", got)
	}
	w.EndResponse()
	if d.live != nil || d.preview != nil {
		t.Fatal("stream left transient output")
	}
}

func TestLiveActionAnimationAndWarnings(t *testing.T) {
	u, frame := layoutFixture(t)
	u.view.unicode = false
	u.termView().RenderInput(inputPrompt, "draft", 2)
	d := u.view.display.(*agentDisplay)
	logger := trace.NewAnimated(d, false)
	logger.SetVerbose(false)
	span := logger.StartActivity(trace.Activity{Action: "read", Start: "Reading a-long-filename.go", Completed: "Read a-long-filename.go"})
	u.view.width = 14
	u.termView().PaintFixedLocked(0)
	u.termView().DrawFixedTaskIndicatorLocked(time.UnixMilli(0))
	row := u.view.inputActivityRow
	if row <= 0 || !strings.HasSuffix(plainHistoryText(u.view.inputScreenRows[row]), "(|)") || visibleWidth(u.view.inputScreenRows[row]) > u.view.width {
		t.Fatalf("narrow ASCII action row: %q", frame())
	}
	u.termView().DrawFixedTaskIndicatorLocked(time.UnixMilli(100))
	if !strings.HasSuffix(plainHistoryText(u.view.inputScreenRows[row]), "(/)") {
		t.Fatal("spinner did not advance")
	}
	span.EndWithUntrustedOutput(nil, "untrusted tool output")
	if u.view.inputActivityRow != 0 {
		t.Fatal("spinner survived completion")
	}
	clean := activityText(u)
	if !strings.Contains(clean, "possible prompt-injection") || strings.Contains(clean, "untrusted tool output") {
		t.Fatalf("clean warning: %q", clean)
	}
	u.termView().ToggleActivityDetails()
	if !strings.Contains(activityText(u), "untrusted tool output") {
		t.Fatal("warning details unavailable")
	}
}

func TestShellGroupAndInlineHint(t *testing.T) {
	u, frame := layoutFixture(t)
	u.view.unicode = true
	u.termView().RenderInput(inputPrompt, "draft", 3)
	d := u.view.display.(*agentDisplay)
	logger := trace.NewAnimated(d, false)
	logger.SetVerbose(false)
	for _, name := range []string{"git status", "git diff", "git diff"} {
		span := logger.StartActivity(trace.Activity{Action: "shell", Start: "Running shell command: " + name + " x.go", Completed: "Ran shell command: " + name + " x.go", CompactCompleted: "Shell · " + name})
		row := plainHistoryText(u.view.inputScreenRows[u.view.inputActivityRow])
		if !strings.Contains(row, "▸ Shell (") || !strings.HasSuffix(row, "  ctrl+o details") || strings.Contains(row, "x.go") {
			t.Fatalf("live row: %q", row)
		}
		span.End(nil)
	}
	if got := activityText(u); got != "  ▸ Shell · git status, git diff" {
		t.Fatalf("shell list: %q", got)
	}
	if !strings.Contains(plainHistoryText(frame()), "Shell · git status, git diff  ctrl+o details") {
		t.Fatal("missing inline shortcut after shell completion")
	}
	fmt.Fprintln(transcript.NewGroup(d), "A real reply")
	if strings.Contains(frame(), "ctrl+o") {
		t.Fatal("shortcut spilled onto assistant output")
	}
	u.manager.(*layoutManager).states["main"] = session.StatusCompleted
	u.termView().PaintFixedLocked(0)
	if strings.Contains(frame(), "ctrl+o") {
		t.Fatal("idle shortcut")
	}
}

func TestCoordinationNoticesCollapseToOneRow(t *testing.T) {
	u, _ := persistenceUI(t)
	u.view.fixedInput = true
	u.notifyMain(session.Summary{ID: "agent-1", Name: "agent-1", Status: session.StatusCompleted})
	text := activityText(u)
	if !strings.Contains(text, "Agent agent-1 completed") {
		t.Fatalf("clean view hides successful completion notice: %q", text)
	}
	// The collapsed row is one line; the full notice is revealed by Ctrl+O.
	if lines := strings.Count(text, "Agent agent-1 completed"); lines != 1 {
		t.Fatalf("expected exactly one visible completion line, got %d in %q", lines, text)
	}
	// Failures stay fully visible without toggling details.
	u.notifyMain(session.Summary{ID: "agent-2", Name: "agent-2", Status: session.StatusFailed, Error: "lost token budget"})
	if text := activityText(u); !strings.Contains(text, "Agent agent-2 error: lost token budget") {
		t.Fatalf("failure notice missing from clean view: %q", text)
	}
}

func TestFailedShellStaysCompact(t *testing.T) {
	u, d, _ := groupedTestUI()
	u.view.fixedInput = true
	logger := trace.NewAnimated(d, false)
	logger.SetWidth(u.view.width)
	command := "echo 'interface.md mentions'\ngrep pattern docs/interface.md | sort -u"
	shell := trace.Activity{
		Action: "shell", Start: "Running shell command: " + strings.ReplaceAll(command, "\n", "?"),
		CompactCompleted: transcript.ShellSummary(command),
	}
	failure := errors.New("command failed: exit status 2")
	logger.StartActivity(shell).EndWithOutput(failure, "partial output")
	logger.StartActivity(shell).EndWithUntrustedOutput(failure, "suspicious output")
	logger.StartActivity(trace.Activity{Action: "shell", CompactCompleted: "Shell · pwd"}).End(nil)

	lines := strings.Split(activityText(u), "\n")
	if len(lines) != 4 || lines[0] != "✗ Shell failed: exit status 2 · echo, grep, sort" ||
		lines[1] != lines[0] || !strings.Contains(lines[2], "possible prompt-injection") || lines[3] != "  ▸ Shell · pwd" {
		t.Fatalf("compact transcript: %q", lines)
	}
	u.termView().ToggleActivityDetails()
	details := activityText(u)
	for _, want := range []string{"interface.md mentions", "docs/interface.md", "partial output", "suspicious output"} {
		if !strings.Contains(details, want) {
			t.Errorf("expanded transcript missing %q: %q", want, details)
		}
	}
}
