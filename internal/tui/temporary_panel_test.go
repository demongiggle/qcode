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
		decision   bool
	}{
		{[]string{"one", "two"}, "\r", "one", false},
		{[]string{"one", "two"}, arrowDownSequence + "\r", "two", false},
		{[]string{"one", "two"}, "3custom\r", "custom", false},
		{[]string{"one", "two"}, arrowDownSequence + arrowDownSequence + "\rtyped\r", "typed", false},
		{planDecisionOptions, "\r", planDecisionOptions[2], true},
		{skillPlanDecisionOptions, "\r", skillPlanDecisionOptions[1], true},
		{skillPlanDecisionOptions, "1\r", skillPlanDecisionOptions[0], true},
	} {
		u, _ := panelFixture(t)
		c := u.inputCtrl()
		c.input.route([]byte(test.keys))
		answers, _, err := c.runQuestions(context.Background(), []question.Question{{Text: "Pick", Options: test.options, AllowCustom: !test.decision}}, 0, nil, "", false, test.decision)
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
