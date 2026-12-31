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
		prompt                   string
		status                   session.Status
		task, title, hint, state string
	}{
		{inputPrompt, session.StatusIdle, "", "PROMPT", "↵: send", "Ready"},
		{inputPrompt, session.StatusRunning, "task", "STEER", "↵: steer · ⇥: queue", "Working"},
		{inputPrompt, session.StatusRunning, "/compact", "QUEUE", "⇥: queue", "Working"},
		{inputPrompt, session.StatusWaitingForApproval, "task", "STEER", "Esc: review", "Waiting for user input"},
		{inputPrompt, session.StatusFailed, "", "PROMPT", "↵: send", "Error"},
		{inputPrompt, session.StatusCompleted, "", "PROMPT", "↵: send", "Completed"},
		{inputPrompt, session.StatusCancelled, "", "PROMPT", "↵: send", "Cancelled"},
		{planInputPrompt, session.StatusIdle, "", "PROMPT", "↵: send", "Ready"},
		{skillPlanInputPrompt, session.StatusIdle, "", "PROMPT", "↵: send", "Ready"},
		{planInputPrompt, session.StatusRunning, "task", "STEER", "↵: steer · ⇥: queue", "Working"},
		{planInputPrompt, session.StatusRunning, "/compact", "QUEUE", "⇥: queue", "Working"},
		{skillPlanInputPrompt, session.StatusRunning, "task", "STEER", "↵: steer · ⇥: queue", "Working"},
	} {
		s := session.Summary{Status: tc.status, CurrentTask: tc.task}
		f := composerMode(tc.prompt, "", s, true, false)
		if f.title != tc.title || !strings.Contains(f.hints, tc.hint) || f.placeholder == "" {
			t.Errorf("%s: %+v", tc.title, f)
		}
		if got := executionMessage(s, time.Unix(0, 0), true, false, false, "Working"); !strings.HasSuffix(got, tc.state) {
			t.Errorf("%s: %q", tc.status, got)
		}
	}
}

func TestComposerModePlanArtifactHint(t *testing.T) {
	for _, tc := range []struct {
		name       string
		prompt     string
		draft      string
		summary    session.Summary
		hasArt     bool
		wantHint   string
		wantAbsent bool
	}{
		{"plan idle with artifact", planInputPrompt, "", session.Summary{Status: session.StatusIdle}, true, "Alt+P: plan", false},
		{"plan idle without artifact", planInputPrompt, "", session.Summary{Status: session.StatusIdle}, false, "Alt+P", true},
		{"skill idle with artifact", skillPlanInputPrompt, "", session.Summary{Status: session.StatusIdle}, true, "Alt+P: draft", false},
		{"skill busy with artifact", skillPlanInputPrompt, "", session.Summary{Status: session.StatusRunning, CurrentTask: "task"}, true, "Alt+P: draft", false},
		{"plan busy with artifact", planInputPrompt, "", session.Summary{Status: session.StatusRunning, CurrentTask: "task"}, true, "Alt+P: plan", false},
		{"plan waiting with artifact", planInputPrompt, "", session.Summary{Status: session.StatusWaitingForApproval, CurrentTask: "task"}, true, "Alt+P: plan", false},
		{"plan compact busy", planInputPrompt, "", session.Summary{Status: session.StatusRunning, CurrentTask: "/compact"}, true, "Alt+P", true},
		{"normal prompt", inputPrompt, "", session.Summary{Status: session.StatusIdle}, true, "Alt+P", true},
		{"slash draft keeps hint", planInputPrompt, "/help", session.Summary{Status: session.StatusIdle}, true, "Alt+P", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := composerMode(tc.prompt, tc.draft, tc.summary, true, tc.hasArt)
			if tc.wantAbsent {
				if strings.Contains(f.hints, tc.wantHint) {
					t.Fatalf("hints = %q, must not contain %q", f.hints, tc.wantHint)
				}
			} else if !strings.Contains(f.hints, tc.wantHint) {
				t.Fatalf("hints = %q, want %q", f.hints, tc.wantHint)
			}
		})
	}
}

func TestPlanModeBadgeIsSingleLabel(t *testing.T) {
	u, frame := layoutFixture(t)
	host := &panelTestHost{fields: panelFields{mode: "PLAN"}}
	u.view.host = host
	u.view.unicode = true
	u.view.width, u.view.height = 120, 24
	u.manager.(*layoutManager).states["main"] = session.StatusIdle
	render := func(prompt string) string {
		u.termView().RenderInput(prompt, "", 0)
		return plainHistoryText(frame())
	}

	got := render(planInputPrompt)
	if !strings.Contains(got, "╭─ PROMPT") || !strings.Contains(got, "[PLAN]") || strings.Count(got, "PLAN") != 1 {
		t.Fatalf("plan frame: %q", got)
	}

	host.fields.mode = "SKILL PLAN"
	got = render(skillPlanInputPrompt)
	if !strings.Contains(got, "╭─ PROMPT") || !strings.Contains(got, "[SKILL PLAN]") || strings.Count(got, "PLAN") != 1 {
		t.Fatalf("skill plan frame: %q", got)
	}

	host.fields.mode = "PLAN"
	u.SetStatuslineHidden([]string{"mode"})
	got = render(planInputPrompt)
	if !strings.Contains(got, "╭─ PROMPT") || strings.Count(got, "PLAN") != 0 {
		t.Fatalf("plan frame with mode hidden: %q", got)
	}
	u.SetStatuslineHidden(nil)

	host.fields.mode = "INTERACTIVE"
	got = render(inputPrompt)
	if !strings.Contains(got, "╭─ PROMPT") || !strings.Contains(got, "[INTERACTIVE]") {
		t.Fatalf("interactive frame: %q", got)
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
					want := interfaceGlyph(unicode, "▰▰▰▰▰▰▰▰▰▱ ~93%", "#########- ~93%")
					if !strings.Contains(plainHistoryText(row), want) {
						t.Fatalf("context meter: %q", row)
					}
				}
			}
		}
	}
}

func TestPanelStatusRowShortensWorkspaceAtEightyPercentWidth(t *testing.T) {
	base := panelFields{
		provider: "Ollama",
		context:  "~93% left",
		steps:    "7/32",
		tokens:   "I:1.5M O:11K Σ:1.5M",
	}

	t.Run("non-home path threshold", func(t *testing.T) {
		p := base
		p.workspace = "/usr/local/xxx/yyy/zzz/uuu/vvv"
		full := p.statusRow(0, true, false)
		if !strings.Contains(full, p.workspace) {
			t.Fatalf("width=0 should keep full path: %q", full)
		}
		// Full row width is 94: within 80% at width=118 (limit 94), exceeds 80% at width=117 (limit 93).
		under := p.statusRow(118, true, false)
		if !strings.Contains(under, p.workspace) || !strings.Contains(under, "◆ Ollama │ ") {
			t.Fatalf("within 80%% should keep full path and styling: %q", under)
		}
		at := p.statusRow(117, true, false)
		if !strings.Contains(at, "/…/uuu/vvv") || strings.Contains(at, p.workspace) {
			t.Fatalf("over 80%% should shorten to last two folders: %q", at)
		}
		if !strings.Contains(at, "◆ Ollama │ ") || !strings.Contains(at, "▰▰▰▰▰▰▰▰▰▱") || !strings.Contains(at, "↑1.5M ↓11K Σ1.5M") {
			t.Fatalf("shortening ws at 80%% should preserve icon, spacing, ctx bar, and tokens: %q", at)
		}
		ascii := p
		ascii.tokens = "I:1.5M O:11K T:1.5M"
		asciiAt := ascii.statusRow(110, false, false)
		if !strings.Contains(asciiAt, "/.../uuu/vvv") || !strings.Contains(asciiAt, " | ") {
			t.Fatalf("ascii over 80%% should use /.../ and keep spacing: %q", asciiAt)
		}
	})

	t.Run("home path threshold", func(t *testing.T) {
		p := base
		p.workspace = "~/workspace/company/projects/qcode"
		// Full row width is 98: within 80% at width=123 (limit 98), exceeds 80% at width=122 (limit 97).
		under := p.statusRow(123, true, false)
		if !strings.Contains(under, p.workspace) {
			t.Fatalf("within 80%% should keep full home path: %q", under)
		}
		at := p.statusRow(122, true, false)
		if !strings.Contains(at, "~/…/projects/qcode") || !strings.Contains(at, "◆ Ollama │ ") {
			t.Fatalf("at 80%% should shorten home path before stripping styling: %q", at)
		}
		ascii := p
		ascii.tokens = "I:1.5M O:11K T:1.5M"
		asciiAt := ascii.statusRow(120, false, false)
		if !strings.Contains(asciiAt, "~/.../projects/qcode") {
			t.Fatalf("ascii home path at 80%% = %q", asciiAt)
		}
	})

	t.Run("shallow path stays intact between 80 and 100 percent", func(t *testing.T) {
		p := base
		p.workspace = "~/workspace/qcode"
		// Full row width is 81: at width=90 (limit 72, <= 90), nothing to elide.
		got := p.statusRow(90, true, false)
		if !strings.Contains(got, "~/workspace/qcode") || !strings.Contains(got, "◆ Ollama │ ") {
			t.Fatalf("shallow path should stay intact: %q", got)
		}
	})

	t.Run("narrow overflow clips long tail before dropping workspace", func(t *testing.T) {
		p := base
		p.workspace = "/usr/local/very-long-parent-folder/very-long-project-name"
		// Compact fields without ws: Ollama(6)│CTX ~93%(8)│STEP 7/32(9)│Σ1.5M(5) + 4 sep(4) = 32.
		// At width=50, ws has 18 cols of budget -> should clip instead of dropping ws.
		got := p.statusRow(50, true, false)
		if visibleWidth(got) > 50 {
			t.Fatalf("row exceeded width 50: %q", got)
		}
		if !strings.Contains(got, "/…/") {
			t.Fatalf("expected clipped workspace instead of dropping ws: %q", got)
		}
	})
}
