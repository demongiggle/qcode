package tui

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"qcode/internal/lineedit"
	"qcode/internal/llm"
	"qcode/internal/question"
	"qcode/internal/redaction"
	"qcode/internal/session"
	"qcode/internal/tools"
)

func panelFixture(t *testing.T) (*UI, <-chan string) {
	u, _ := layoutFixture(t)
	c := u.inputCtrl()
	c.input = newInterruptReader(nil)
	c.terminal = lineedit.NewTerminal(readWriter{Reader: c.input, Writer: io.Discard}, inputPrompt)
	c.InstallHooks()
	frames := make(chan string, 32)
	c.terminal.RenderInput = func(prompt, line string, pos int) {
		u.termView().RenderInput(prompt, line, pos)
		frames <- questionnaireFrame(u)
	}
	return u, frames
}

func TestLocalReports(t *testing.T) {
	registry, err := tools.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		cmd, match string
		runner     Runner
	}{
		{"/help", "/agent", nil}, {"/help model", "/model", nil},
		{"/usage", "Input tokens", tokenRunner{}}, {"/dirs", "Working directories", &directoryInputRunner{Registry: registry}},
		{"/statusline show", "Statusline hidden", nil},
		{"/interactive", "Interactive questions: off", &interactiveTestRunner{}},
		{"/maxsteps", "Max steps:", &configurableMaxStepsRunner{}},
		{"/parallel", "Parallel calls", nil},
		{"/autoreview runs", "Autoreview runs:", nil},
		{"/agent allow-models list", "No allowed models", nil},
		{"/coffee", "Enjoying qcode", nil},
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			u, frames := panelFixture(t)
			u.runner = tc.runner
			c := u.inputCtrl()
			c.images = map[string][]llm.Image{"main": {{}}}
			u.termView().RenderInput(inputPrompt, "draft", 2)
			row, col := u.view.inputCursorRow, u.view.inputCursorColumn
			cancelled := false
			c.SetCancel(func() { cancelled = true })
			done := make(chan struct{})
			go func() { defer close(done); u.handleSubmittedLine(context.Background(), tc.cmd) }()
			waitQuestionnaireFrame(t, frames, tc.match)
			c.input.route([]byte(pageDownSequence + "\x1b[F"))
			if tc.cmd == "/help" {
				waitQuestionnaireFrame(t, frames, "/usage")
				c.input.route([]byte("\x1b[H"))
				waitQuestionnaireFrame(t, frames, "/agent")
			}
			c.input.route([]byte{ctrlC})
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("report stayed open")
			}
			if cancelled || len(u.view.display.Lines()) != 0 || c.Draft("main") != "draft" || len(c.draftImages("main")) != 1 || row != u.view.inputCursorRow || col != u.view.inputCursorColumn {
				t.Fatalf("report altered composer, history or task: %q", questionnaireFrame(u))
			}
		})
	}
}

func TestChoiceKeysAndDecisionDefaults(t *testing.T) {
	for _, test := range []struct {
		options    []string
		keys, want string
		kind       session.InteractionKind
	}{
		{[]string{"one", "two"}, "\r", "one", ""},
		{[]string{"one", "two"}, arrowDownSequence + "\r", "two", ""},
		{[]string{"one", "two"}, "3custom\r", "custom", ""},
		{[]string{"one", "two"}, arrowDownSequence + arrowDownSequence + "\rtyped\r", "typed", ""},
		{planDecisionOptions, "\r", planDecisionOptions[0], session.InteractionPlanDecision},
		{planDecisionOptions, "3\r", planDecisionOptions[2], session.InteractionPlanDecision},
		{skillPlanDecisionOptions, "\r", skillPlanDecisionOptions[1], session.InteractionSkillPlanDecision},
		{skillPlanDecisionOptions, "1\r", skillPlanDecisionOptions[0], session.InteractionSkillPlanDecision},
	} {
		u, _ := panelFixture(t)
		c := u.inputCtrl()
		c.input.route([]byte(test.keys))
		answers, _, err := c.runQuestions(context.Background(), []question.Question{{Text: "Pick", Options: test.options, AllowCustom: test.kind == ""}}, 0, nil, "", false, test.kind, nil)
		if err != nil || len(answers) != 1 || answers[0] != test.want {
			t.Fatalf("%q returned %v, %v", test.keys, answers, err)
		}
	}
}

func TestPanelHintSpacing(t *testing.T) {
	c := new(InputController)
	for _, mode := range []panelMode{reportPanel, choicePanel, textPanel, reviewPanel} {
		c.setPanel(&temporaryPanel{mode: mode, body: "Content", prompt: "> ", hints: "Enter"})
		for _, unicode := range []bool{false, true} {
			rows, _, _ := c.panelRows(80, 24, unicode, false)
			hint := len(rows) - 2
			if !strings.Contains(rows[hint], "Enter") || strings.Trim(rows[hint-1], " |│") != "" || strings.Trim(rows[hint-2], " |│") == "" {
				t.Fatalf("expected one blank row above hints in mode %d: %q", mode, rows)
			}
		}
	}
}

func TestPanelBounds(t *testing.T) {
	c := new(InputController)
	c.setPanel(&temporaryPanel{title: "Usage", body: strings.Repeat("中文 test\n", 45), offset: 999, hints: "Esc Close"})
	if rows, _, _ := c.panelRows(80, 24, true, false); len(rows) != 9 {
		t.Fatalf("expected 9 panel rows on a 24-row terminal, got %d", len(rows))
	}
	for _, unicode := range []bool{false, true} {
		for width := 1; width <= 48; width += 3 {
			for height := 2; height < 36; height++ {
				rows, y, x := c.panelRows(width, height, unicode, false)
				if len(rows) > height/2 || y >= len(rows) || x >= width {
					t.Fatalf("size %dx%d, cursor %d,%d in %q", width, height, x, y, rows)
				}
				for _, row := range rows {
					if visibleWidth(row) > width || strings.Contains(row, "\x1b") {
						t.Fatalf("width %d: %q", width, row)
					}
				}
			}
		}
	}
}

func TestBrowserCommandWaitsForComposer(t *testing.T) {
	u, _ := layoutFixture(t)
	u.views["main"] = &agentView{display: u.view.display.(*agentDisplay)}
	u.view.display.AddLine("persistent text")
	result, frames := startQuestionnaire(t, u, []question.Question{{Text: "Private question"}})
	waitQuestionnaireFrame(t, frames, "Private question")
	if err := u.SubmitRemote("browser", "/help model"); err != nil {
		t.Fatal(err)
	}
	doc, err := u.GenerateExport("raw")
	if err != nil || strings.Contains(string(doc.Data), "Private question") || !strings.Contains(string(doc.Data), "persistent text") {
		t.Fatalf("raw export leaked panel or lost history: %v", err)
	}
	u.inputController.input.route([]byte("local\r"))
	got := <-result
	if got.err != nil || got.answers[0] != "local" {
		t.Fatalf("answer: %+v", got)
	}
	c := u.inputCtrl()
	_, _, err = c.ReadComposerLine()
	command, ok := err.(remoteCommand)
	if !ok || command != "/help model" {
		t.Fatalf("missing browser command: %v", err)
	}
	u.dispatchLine(context.Background(), string(command), true)
	if !strings.Contains(strings.Join(u.view.display.Lines(), "\n"), "/model") {
		t.Fatal("browser report missing from transcript")
	}
}

func TestPanelRestoresMidLineDraft(t *testing.T) {
	u, frames := panelFixture(t)
	c := u.inputCtrl()
	c.terminal.SetExpandedDraft("abcd")
	c.input.route([]byte("\x1b[D\x1b[D"))
	paused := make(chan bool, 1)
	go func() { _, skip, err := c.ReadComposerLine(); paused <- skip && err == nil }()
	waitQuestionnaireFrame(t, frames, "abcd")
	waitQuestionnaireFrame(t, frames, "abcd")
	c.interruptForQuestion()
	if !<-paused {
		t.Fatal("composer did not pause")
	}
	c.input.route([]byte("reply\r"))
	got, err := c.RunQuestionnaire(context.Background(), []question.Question{{Text: "Question text"}})
	if err != nil || got[0] != "reply" || c.Draft("main") != "abcd" {
		t.Fatal("draft was changed by questionnaire")
	}
	c.input.route([]byte("X\r"))
	line, _, err := c.ReadComposerLine()
	if err != nil || line != "abXcd" {
		t.Fatalf("resumed draft %q, %v", line, err)
	}
}

func TestReportYieldsToQuestion(t *testing.T) {
	u, frames := panelFixture(t)
	c := u.inputCtrl()
	done := make(chan struct{})
	go func() { defer close(done); u.handleSubmittedLine(context.Background(), "/help") }()
	waitQuestionnaireFrame(t, frames, "/agent")
	_, _ = u.view.display.Write([]byte("continued streaming\n"))
	if frame := questionnaireFrame(u); !strings.Contains(frame, "continued streaming") || !strings.Contains(frame, "/agent") {
		t.Fatalf("lost report or stream: %q", frame)
	}
	c.interruptForQuestion()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("report blocked question")
	}
}

func TestCtrlDAfterReportEscape(t *testing.T) {
	u, _ := panelFixture(t)
	c := u.inputCtrl()
	c.input.route([]byte{29}) // Decoded standalone Escape.
	u.handleSubmittedLine(context.Background(), "/help")

	c.input.route([]byte{4}) // Ctrl+D at the empty composer.
	_, escaped, err := c.ReadComposerLine()
	if escaped || err != io.EOF || c.SubmissionKey() != 0 {
		t.Fatalf("Ctrl+D after Esc: escaped=%v, err=%v, key=%d", escaped, err, c.SubmissionKey())
	}
}

func TestReportCloseKeys(t *testing.T) {
	for _, key := range []string{"q", "\r", "\x1b", string(ctrlC)} {
		u, frames := panelFixture(t)
		done := make(chan struct{})
		go func() { defer close(done); u.handleSubmittedLine(context.Background(), "/help") }()
		waitQuestionnaireFrame(t, frames, "/agent")
		u.inputController.input.route([]byte(key))
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatalf("key %q did not close report", key)
		}
	}
}

func TestQuestionSelectionStaysVisibleWhilePaging(t *testing.T) {
	u, frames := panelFixture(t)
	u.view.unicode = true
	c := u.inputCtrl()
	done := make(chan questionResult, 1)
	go func() {
		answers, err := c.RunQuestionnaire(context.Background(), []question.Question{{Text: "Select", Options: []string{"SQLite", "Postgres"}, OptionDescriptions: []string{strings.Repeat("Long description ", 80)}}})
		done <- questionResult{answers, err}
	}()
	waitQuestionnaireFrame(t, frames, "❯ 1) SQLite")
	c.input.route([]byte(pageDownSequence))
	waitQuestionnaireFrame(t, frames, "SQLite | Question")
	c.input.route([]byte(arrowDownSequence))
	waitQuestionnaireFrame(t, frames, "❯ 2) Postgres")
	c.input.route([]byte("\r"))
	if got := <-done; got.err != nil || got.answers[0] != "Postgres" {
		t.Fatalf("selected answer: %+v", got)
	}
}

func TestStyledReportPreservesColorsAndRedactsSecrets(t *testing.T) {
	policy, err := redaction.New(redaction.Config{}, []string{"super-secret-token"})
	if err != nil {
		t.Fatal(err)
	}
	styledInput := bold + magenta + "Usage" + reset + "\n" + green + "ok super-secret-token" + reset + "\x1b[2J"
	redacted := redactStyledText(styledInput, policy)
	if strings.Contains(redacted, "super-secret-token") || strings.Contains(redacted, "\x1b[2J") {
		t.Fatalf("redacted report leaked secret or unsafe escape: %q", redacted)
	}
	if !strings.Contains(redacted, "[REDACTED]") || !strings.Contains(redacted, magenta) || !strings.Contains(redacted, green) {
		t.Fatalf("redacted report lost redaction or safe colors: %q", redacted)
	}
	c := new(InputController)
	c.setPanel(&temporaryPanel{mode: reportPanel, title: "Usage", body: redacted, styled: true, hints: "Esc Close"})
	coloredRows, _, _ := c.panelRows(80, 24, true, true)
	plainRows, _, _ := c.panelRows(80, 24, true, false)
	if len(coloredRows) != len(plainRows) {
		t.Fatalf("row count mismatch: %d vs %d", len(coloredRows), len(plainRows))
	}
	hasColor := false
	for i := range coloredRows {
		if strings.Contains(plainRows[i], "\x1b") {
			t.Fatalf("plain report row %d contained escape: %q", i, plainRows[i])
		}
		if stripSessionEscapes(coloredRows[i]) != plainRows[i] {
			t.Fatalf("row %d text mismatch: %q vs %q", i, stripSessionEscapes(coloredRows[i]), plainRows[i])
		}
		if strings.Contains(coloredRows[i], green) {
			hasColor = true
		}
	}
	if !hasColor {
		t.Fatalf("colored report panel dropped SGR colors: %q", coloredRows)
	}
}

func TestDiffReportPanel(t *testing.T) {
	u, frames := panelFixture(t)
	u.view.unicode = true
	w := NewMarkdownWriter(io.Discard, true, 80)
	w.EnableDiffs()
	var lines strings.Builder
	lines.WriteString("--- a/one.go\n+++ b/one.go\n@@ -1,20 +1,20 @@\n")
	for i := 0; i < 20; i++ {
		lines.WriteString("-old line\n+new line\n")
	}
	w.WriteDiff(lines.String())
	w.WriteDiff("--- a/two.go\n+++ b/two.go\n@@ -1 +1 @@\n-before\n+after\n")
	u.view.responseWriter = w

	c := u.inputCtrl()
	c.images = map[string][]llm.Image{"main": {{}}}
	u.termView().RenderInput(inputPrompt, "draft", 2)
	row, col := u.view.inputCursorRow, u.view.inputCursorColumn
	cancelled := false
	c.SetCancel(func() { cancelled = true })

	// /diff selects the latest diff and supports Left/Right and Alt+Left/Alt+Right navigation.
	done := make(chan struct{})
	go func() { defer close(done); u.handleSubmittedLine(context.Background(), "/diff") }()
	frame := waitQuestionnaireFrame(t, frames, "Diff 2/2")
	if !strings.Contains(frame, "+after") || !strings.Contains(frame, "←→ Diff") {
		t.Fatalf("unexpected latest diff panel frame:\n%s", frame)
	}
	// Right at the last diff stays on Diff 2/2; Left moves back to Diff 1/2.
	c.input.route([]byte("\x1b[C\x1b[D"))
	waitQuestionnaireFrame(t, frames, "Diff 1/2")
	// Scroll down on Diff 1/2, then navigate with Alt+Right and verify offset resets with Alt+Left.
	c.input.route([]byte(pageDownSequence + "\x1b[F"))
	waitQuestionnaireFrame(t, frames, "+new line")
	c.input.route([]byte("\x1b[1;3C"))
	waitQuestionnaireFrame(t, frames, "Diff 2/2")
	c.input.route([]byte("\x1b[1;3D"))
	frame = waitQuestionnaireFrame(t, frames, "Edited one.go")
	if !strings.Contains(frame, "Diff 1/2") {
		t.Fatalf("expected Alt+Left to reset to top of Diff 1/2:\n%s", frame)
	}
	c.input.route([]byte("q"))
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("/diff report stayed open")
	}

	// /diff 1 opens diff 1 directly, scrolls, and can step forward to diff 2.
	done = make(chan struct{})
	go func() { defer close(done); u.handleSubmittedLine(context.Background(), "/diff 1") }()
	frame = waitQuestionnaireFrame(t, frames, "Diff 1/2")
	if !strings.Contains(frame, "Edited one.go") || !strings.Contains(frame, "diff 1") || strings.Contains(frame, "│ │") {
		t.Fatalf("unexpected diff panel frame:\n%s", frame)
	}
	c.input.route([]byte("\x1b[C"))
	waitQuestionnaireFrame(t, frames, "Diff 2/2")
	c.input.route([]byte("\x1b[D" + pageDownSequence + "\x1b[F"))
	waitQuestionnaireFrame(t, frames, "+new line")
	c.input.route([]byte{ctrlC})
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("/diff 1 report stayed open")
	}
	if cancelled || len(u.view.display.Lines()) != 0 || c.Draft("main") != "draft" || len(c.draftImages("main")) != 1 || row != u.view.inputCursorRow || col != u.view.inputCursorColumn {
		t.Fatalf("/diff report altered composer, history or task: %q", questionnaireFrame(u))
	}

	// Single saved diff omits the Left/Right Diff hint.
	w.ResetDiffs()
	w.WriteDiff("--- a/solo.go\n+++ b/solo.go\n@@ -1 +1 @@\n-a\n+b\n")
	done = make(chan struct{})
	go func() { defer close(done); u.handleSubmittedLine(context.Background(), "/diff") }()
	frame = waitQuestionnaireFrame(t, frames, "Diff 1/1")
	if strings.Contains(frame, "Diff   ↑↓") || strings.Contains(frame, "Left/Right") {
		t.Fatalf("single diff panel should omit navigation hint:\n%s", frame)
	}
	c.input.route([]byte("q"))
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("single /diff report stayed open")
	}

	// Restore two diffs for fallback checks below.
	w.ResetDiffs()
	w.WriteDiff(lines.String())
	w.WriteDiff("--- a/two.go\n+++ b/two.go\n@@ -1 +1 @@\n-before\n+after\n")

	// Colors are emitted when enabled and omitted when disabled.
	colored := renderDiffReport("--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n", 1, true, true)
	plain := renderDiffReport("--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n", 1, false, false)
	for _, code := range []string{cyan, red, green} {
		if !strings.Contains(colored, code) {
			t.Fatalf("colored diff report missing escape %q: %q", code, colored)
		}
	}
	if strings.Contains(plain, "\x1b") || !strings.Contains(plain, "* Edited a.go (+1 -1) - diff 1") {
		t.Fatalf("unexpected plain ASCII diff report: %q", plain)
	}

	// Malformed and out-of-range invocations fall through to transcript messages.
	for _, bad := range []string{"/diff abc", "/diff 0", "/diff 1 2", "/diff 9"} {
		u.handleSubmittedLine(context.Background(), bad)
	}
	transcript := strings.Join(u.view.display.Lines(), "\n")
	if !strings.Contains(transcript, "Usage: /diff [number]") || !strings.Contains(transcript, "Diff 9 not found; available diffs: 1-2.") {
		t.Fatalf("expected fallback messages in transcript: %q", transcript)
	}

	// Remote /diff still expands into the transcript.
	w.out = u.view.display
	u.dispatchLine(context.Background(), "/diff 2", true)
	if !strings.Contains(strings.Join(u.view.display.Lines(), "\n"), "+after") {
		t.Fatal("remote /diff did not expand into transcript")
	}

	// Empty diff list falls through to the transcript notice.
	w.ResetDiffs()
	u.handleSubmittedLine(context.Background(), "/diff")
	if !strings.Contains(strings.Join(u.view.display.Lines(), "\n"), "No diffs are available") {
		t.Fatal("missing empty diff notice")
	}
}
