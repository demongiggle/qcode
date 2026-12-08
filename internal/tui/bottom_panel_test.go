package tui

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"qcode/internal/session"
)

type panelTestHost struct {
	fakeTerminalViewHost
	fields panelFields
}

func (h *panelTestHost) StatusLabels() panelFields { return h.fields }

func TestBottomPanelVisibilityAndResize(t *testing.T) {
	u, frame := layoutFixture(t)
	host := &panelTestHost{fields: panelFields{
		provider: "Cloud", model: "モデル-long", workspace: "~/workspace/專案", context: "~93% left",
		tokens: "I:1.5M O:11K Σ:1.5M", steps: "7/99999", mode: "INTERACTIVE", thinking: "max",
		remote: true, autoreview: true,
	}}
	u.view.host = host
	u.view.unicode = true
	v := &u.view
	fields := []struct{ id, text string }{
		{"remote", "[REMOTE]"}, {"mode", "[INTERACTIVE]"}, {"model", "モデル-long"}, {"think", "max"},
		{"ws", "~/workspace/專案"}, {"ctx", "CTX"}, {"step", "STEP"}, {"tok", "↑1.5M ↓11K Σ1.5M"},
	}
	for mask := 0; mask < 1<<len(fields); mask++ {
		var hidden []string
		for i, f := range fields {
			if mask&(1<<i) != 0 {
				hidden = append(hidden, f.id)
			}
		}
		u.SetStatuslineHidden(hidden)
		v.width = 120
		v.RenderInput(inputPrompt, "", 0)
		wide := frame()
		for i, f := range fields {
			want := mask&(1<<i) == 0
			if strings.Contains(wide, f.text) != want {
				t.Fatalf("mask %08b, field %s: %q", mask, f.id, wide)
			}
		}
		if strings.Count(wide, "[AR]") != 1 || strings.Contains(wide, "Cloud") != strings.Contains(wide, "モデル-long") {
			t.Fatalf("mask %08b: %q", mask, wide)
		}
		bar := v.statusBarText
		if strings.Trim(bar, " │") != bar || strings.Contains(bar, "│  │") {
			t.Fatalf("empty segment: %q", bar)
		}
		v.width = 24
		v.RenderInput(inputPrompt, "", 0)
		narrow := frame()
		for i, label := range []string{"[RMT]", "[INT]", "モデル", "max", "專案", "CTX", "STEP", "Σ"} {
			if mask&(1<<i) != 0 && strings.Contains(narrow, label) {
				t.Fatalf("mask %08b revealed %s: %q", mask, label, narrow)
			}
		}
		if !strings.Contains(narrow, "[AR]") {
			t.Fatal("missing narrow AR badge")
		}
		for _, row := range v.inputScreenRows {
			if visibleWidth(row) > v.width {
				t.Fatalf("mask %08b overflow: %q", mask, row)
			}
		}
		v.width = 120
		v.RenderInput(inputPrompt, "", 0)
		if frame() != wide {
			t.Fatalf("resize failed to restore fields for mask %08b", mask)
		}
	}
	// Disabling a capability must update the header even if the metrics stay identical.
	u.SetStatuslineHidden(nil)
	v.DrawStatusBar()
	host.fields.remote = false
	v.RefreshStatusBar()
	if strings.Contains(frame(), "[REMOTE]") || !strings.Contains(frame(), "[INTERACTIVE]") || !strings.Contains(frame(), "Ready") {
		t.Fatal(frame())
	}
}

func TestPanelModesAndExecution(t *testing.T) {
	for _, tc := range []struct {
		status                   session.Status
		task, title, hint, state string
	}{
		{session.StatusIdle, "", "PROMPT", "↵ send", "Ready"},
		{session.StatusRunning, "task", "STEER", "↵ steer · ⇥ queue", "Working"},
		{session.StatusRunning, "/compact", "QUEUE", "⇥ queue", "Working"},
		{session.StatusWaitingForApproval, "task", "STEER", "Esc review", "Waiting for user input"},
		{session.StatusFailed, "", "PROMPT", "↵ send", "Error"},
		{session.StatusCompleted, "", "PROMPT", "↵ send", "Completed"},
		{session.StatusCancelled, "", "PROMPT", "↵ send", "Cancelled"},
	} {
		s := session.Summary{Status: tc.status, CurrentTask: tc.task}
		f := composerMode(inputPrompt, "", s, true)
		if f.title != tc.title || !strings.Contains(f.hints, tc.hint) || f.placeholder == "" {
			t.Errorf("%s: %+v", tc.title, f)
		}
		if got := executionMessage(s, time.Unix(0, 0), true, false, false, "Working"); !strings.HasSuffix(got, tc.state) {
			t.Errorf("%s: %q", tc.status, got)
		}
	}
}

func TestPanelMetricsAtEveryWidth(t *testing.T) {
	p := panelFields{provider: "Ollama Cloud", workspace: "~/long/資料夾/qcode", steps: "128/99999", tokens: "I:1.5M O:11K Σ:1.5M", context: "~93% left"}
	for _, unicode := range []bool{true, false} {
		if !unicode {
			p.tokens = "I:1.5M O:11K T:1.5M"
		}
		for _, color := range []bool{true, false} {
			for width := 1; width <= 140; width++ {
				row := p.statusRow(width, unicode, color)
				if visibleWidth(row) > width || !utf8.ValidString(row) || strings.Contains(row, "\n") {
					t.Fatalf("width %d: %q", width, row)
				}
				if width == 140 {
					want := interfaceGlyph(unicode && visibleWidth("▓░") == 2, "▓▓▓▓▓▓▓▓▓░ ~93%", "#########- ~93%")
					if !strings.Contains(plainHistoryText(row), want) {
						t.Fatalf("context meter: %q", row)
					}
				}
			}
		}
	}
}

func TestContextMeterAt79Percent(t *testing.T) {
	full, short := contextMeter("~79% left", true, true)
	wantBar := interfaceGlyph(visibleWidth("▓░") == 2, "▓▓▓▓▓▓▓▓░░", "########--")
	if got := plainHistoryText(full); got != "CTX "+wantBar+" ~79%" || visibleWidth(full) != len("CTX ")+10+len(" ~79%") {
		t.Errorf("full context meter = %q", got)
	}
	if got := plainHistoryText(short); got != "CTX ~79%" {
		t.Errorf("compact context meter = %q", got)
	}
}
