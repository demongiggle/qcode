package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"qcode/internal/control"
	"qcode/internal/lineedit"
	"qcode/internal/question"
	"qcode/internal/redaction"
	"qcode/internal/session"
)

func TestAgentQuestionerUsesUIAndInteractionBroker(t *testing.T) {
	for _, surface := range []string{"terminal", "browser"} {
		t.Run(surface, func(t *testing.T) {
			host := control.NewHost(context.Background(), 1)
			defer host.Shutdown()
			live := New(nil, nil, nil, "test", "model", ".")
			live.inputController.terminal = lineedit.NewTerminal(readWriter{Reader: live.inputController.input, Writer: io.Discard}, inputPrompt)
			live.activeAgent = "main"
			live.setTestAgentManager(host)
			questioner := live.AgentQuestioner("main")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan questionResult, 1)
			go func() {
				answers, err := questioner(ctx, []question.Question{{Text: "Database?", Options: []string{"SQLite", "Postgres"}}})
				result <- questionResult{answers: answers, err: err}
			}()
			deadline := time.Now().Add(time.Second)
			for !live.inputController.HasPendingQuestion("main") || len(host.PendingInteractions()) == 0 {
				if time.Now().After(deadline) {
					t.Fatal("restored question did not reach the live UI and broker")
				}
				time.Sleep(time.Millisecond)
			}
			want := "SQLite"
			if surface == "terminal" {
				var wake [2]byte
				if _, err := io.ReadFull(live.inputController.input, wake[:]); err != nil {
					t.Fatal(err)
				}
				live.inputController.input.route([]byte("1\r"))
				live.inputCtrl().HandlePendingQuestions(ctx)
			} else {
				want = "Postgres"
				interaction := host.PendingInteractions()[0]
				if err := live.ResolveRemoteInteraction("browser", interaction.ID, []byte(`["Postgres"]`)); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case got := <-result:
				if got.err != nil || len(got.answers) != 1 || got.answers[0] != want {
					t.Fatalf("restored question result = %+v, want %s", got, want)
				}
			case <-time.After(time.Second):
				t.Fatal("restored questioner did not receive the answer")
			}
		})
	}
}

func TestQuestionnaireDefersForTabSwitch(t *testing.T) {
	input := newInterruptReader(nil)
	u := &UI{inputController: InputController{input: input, drafts: map[string]string{"main": "unfinished prompt"}}, activeAgent: "main", view: TerminalView{display: newHistoryWriter(io.Discard), width: 80}}
	u.inputController.terminal = lineedit.NewTerminal(readWriter{Reader: input, Writer: io.Discard}, "> ")
	input.setTabHandler(u.inputCtrl().RequestTabSwitch)
	result := make(chan error, 1)
	go func() {
		_, _, err := u.inputCtrl().RunQuestionnaireProgress(context.Background(), []question.Question{{Text: "Which flow?", AllowCustom: true}}, 0, nil, "Cancel", true)
		result <- err
	}()
	input.route([]byte(ctrlPageDownSequence))
	select {
	case err := <-result:
		if !errors.Is(err, errQuestionDeferred) {
			t.Fatalf("question was not deferred: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("tab switch did not release questionnaire")
	}
	if u.inputController.pendingTab != 1 || u.inputController.drafts["main"] != "unfinished prompt" {
		t.Fatalf("pending tab or draft lost: tab=%d drafts=%v", u.inputController.pendingTab, u.inputController.drafts)
	}
}

func TestQuestionnaireRestoresInterruptedDraft(t *testing.T) {
	input := newInterruptReader(nil)
	u := &UI{inputController: InputController{input: input, drafts: map[string]string{}}, activeAgent: "main", view: TerminalView{display: newHistoryWriter(io.Discard), width: 80}}
	u.inputController.terminal = lineedit.NewTerminal(readWriter{Reader: input, Writer: io.Discard}, "> ")
	request := &questionRequest{agentID: "main", questions: []question.Question{{Text: "Which flow?", AllowCustom: true}}, draft: "unfinished prompt", ctx: context.Background(), result: make(chan questionResult, 1)}
	u.inputController.questions = []*questionRequest{request}
	done := make(chan struct{})
	go func() {
		u.inputCtrl().HandlePendingQuestions(context.Background())
		close(done)
	}()
	input.route([]byte("OAuth\r"))
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("question was not answered")
	}
	result := <-request.result
	if result.err != nil || len(result.answers) != 1 || result.answers[0] != "OAuth" {
		t.Fatalf("answer = %+v", result)
	}
	if u.inputController.drafts["main"] != "unfinished prompt" {
		t.Fatalf("draft = %q", u.inputController.drafts["main"])
	}
	restored := make([]byte, len(request.draft))
	if _, err := io.ReadFull(input, restored); err != nil || string(restored) != request.draft {
		t.Fatalf("restored input = %q, %v", restored, err)
	}
}

func TestNormalizeQuestionAnswer(t *testing.T) {
	options := []string{"SQLite", "Postgres"}
	for _, test := range []struct {
		answer string
		want   string
		valid  bool
	}{
		{answer: "1", want: "SQLite", valid: true},
		{answer: "postgres", want: "Postgres", valid: true},
		{answer: "Something else", want: "Something else", valid: true},
	} {
		got, valid := normalizeQuestionAnswer(test.answer, options)
		if got != test.want || valid != test.valid {
			t.Errorf("normalizeQuestionAnswer(%q) = %q, %v; want %q, %v", test.answer, got, valid, test.want, test.valid)
		}
	}
}

func TestNormalizeQuestionAnswerCanRequireOption(t *testing.T) {
	if got, valid := normalizeQuestionAnswerWithCustom("Something else", []string{"SQLite", "Postgres"}, false); valid || got != "" {
		t.Fatalf("strict answer = %q, %v; want empty, false", got, valid)
	}
}

func TestFormatQuestion(t *testing.T) {
	got := formatQuestion(question.Question{Text: "Which store?", Options: []string{"SQLite", "Postgres"}, AllowCustom: true}, 0, 2, 80)
	for _, want := range []string{"Question 1/2", "Which store?", "1) SQLite", "2) Postgres", "type your own answer", "Ctrl+C cancels these questions"} {
		if !strings.Contains(got, want) {
			t.Fatalf("questionnaire %q does not contain %q", got, want)
		}
	}
}

func TestFormatQuestionPreservesNewlinesAndEscapesControls(t *testing.T) {
	item := question.Question{Text: "Approve this exact list call?\n{\"path\":\"internal/trust\"}\x1b\r!", Options: []string{"Deny", "Approve once"}}
	got := formatQuestion(item, 0, 1, 80)
	if !strings.Contains(got, "Approve this exact list call?\n{\"path\":\"internal/trust\"}<ESC><0x0D>!") || strings.Contains(got, "<0x0A>") || strings.ContainsRune(got, '\x1b') {
		t.Fatalf("unexpected question rendering: %q", got)
	}
}

func TestInlineQuestionKeepsChineseOptionsOnTheirOwnLines(t *testing.T) {
	item := question.Question{
		Text: "三種陀螺外觀差異要到什麼程度？",
		Options: []string{
			"維持現有識別（紅/綠/紫 + 尖刺/圓盾/雙環），只做質感升級",
			"每種全新造型（烈焰鋸齒+火焰紋、磐石鉚釘+石紋、旋風流線+風紋）",
		},
		AllowCustom: true,
	}
	formatted := formatQuestionWithFooter(item, 0, 1, 80, "Ctrl+C cancels this request.")
	rows := strings.Split(formatted, "\n")
	for _, want := range []string{item.Text, "   1) " + item.Options[0], "   2) " + item.Options[1]} {
		found := false
		for _, row := range rows {
			if row == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing intact question row %q:\n%s", want, strings.Join(rows, "\n"))
		}
	}
}

func TestFormatQuestionWrapsOptionTextWithinNumberedIndent(t *testing.T) {
	for _, label := range []string{strings.Repeat("全新陀螺造型", 4), strings.Repeat("x", 60)} {
		item := question.Question{Text: "選擇造型？", Options: []string{label}}
		formatted := formatQuestion(item, 0, 1, 20)
		var recovered strings.Builder
		inOption := false
		for _, row := range strings.Split(formatted, "\n") {
			if strings.HasPrefix(row, "   1) ") {
				inOption = true
				row = strings.TrimPrefix(row, "   1) ")
				if row == "" {
					t.Fatal("numbered option has no text on its first row")
				}
			} else if inOption && strings.HasPrefix(row, "      ") {
				row = strings.TrimPrefix(row, "      ")
			} else {
				inOption = false
				continue
			}
			if visibleWidth(row)+6 > 20 {
				t.Errorf("numbered option row exceeds terminal width: %q", row)
			}
			recovered.WriteString(row)
		}
		if got := recovered.String(); got != label {
			t.Errorf("wrapping changed option: %q, want %q", got, label)
		}
	}
}

func TestFormatQuestionWithOptionDescription(t *testing.T) {
	t.Setenv("QCODE_ASCII", "0")
	item := question.Question{Text: "What fails?", Options: []string{"Colored lines are missed", "Cursor codes appear"}, OptionDescriptions: []string{"The gag count stays zero", ""}, AllowCustom: true}
	got := formatQuestion(item, 0, 1, 80)
	if !strings.Contains(got, "Colored lines are missed — The gag count stays zero") {
		t.Fatalf("option description missing: %q", got)
	}
	if answer, valid := normalizeQuestionAnswer("1", item.Options); !valid || answer != "Colored lines are missed" {
		t.Fatalf("selected answer = %q, %v", answer, valid)
	}
}

func TestQuestionnaireHistoryReflowsNumberedChoices(t *testing.T) {
	u, _ := layoutFixture(t)
	u.view.width = 40
	item := question.Question{
		Text: "Should the skill instruct qcode to search the docs directory first, or does it know specific file paths/structure to navigate directly?",
		Options: []string{
			"Search/grep the docs directory for relevant content",
			"Navigate a known directory structure (I'll describe it)",
			"Both: try known structure first, fall back to search",
			strings.Repeat("docs/", 10),
		},
		AllowCustom: true,
	}
	result, frames := startQuestionnaire(t, u, []question.Question{item})
	waitQuestionnaireFrame(t, frames, "Answer 1/1>")
	u.inputController.input.route([]byte("2\r"))
	select {
	case got := <-result:
		if got.err != nil || len(got.answers) != 1 || got.answers[0] != item.Options[1] {
			t.Fatalf("answer = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("questionnaire did not accept answer")
	}
	for _, width := range []int{20, 60, 96} {
		var rows []string
		for _, row := range historyRows(u.view.display.Snapshot(), width) {
			rows = append(rows, plainHistoryText(row.text))
		}
		transcript := strings.Join(rows, "\n")
		for index, option := range item.Options {
			prefix := fmt.Sprintf("   %d) ", index+1)
			wrapped := wrapANSI(option, width-visibleWidth(prefix), "")
			want := prefix + strings.ReplaceAll(wrapped, "\n", "\n      ")
			if !strings.Contains(transcript, want+"\n") {
				t.Errorf("width %d lost option alignment or retained old line breaks; want %q:\n%s", width, want, transcript)
			}
		}
	}
}

func TestInlineQuestionWrapsDocumentationChoices(t *testing.T) {
	item := question.Question{
		Text: "Should the skill instruct qcode to search the docs directory first, or does it know specific file paths/structure to navigate directly?",
		Options: []string{
			"Search/grep the docs directory for relevant content",
			"Navigate a known directory structure (I'll describe it)",
			"Both: try known structure first, fall back to search",
		},
		AllowCustom: true,
	}
	const want = `Question 2/4:
Should the skill instruct qcode to search the docs directory
   first, or does it know specific file paths/structure to
   navigate directly?
   1) Search/grep the docs directory for relevant content
   2) Navigate a known directory structure (I'll describe
      it)
   3) Both: try known structure first, fall back to search

Choose an option or type your own answer. Ctrl+C cancels
these questions.`
	if got := formatQuestionWithFooter(item, 1, 4, 60, "Ctrl+C cancels these questions."); got != want {
		t.Fatalf("documentation question layout:\n%s\nwant:\n%s", got, want)
	}
}

func TestEscapeDefersQuestionWithoutAnswering(t *testing.T) {
	input := newInterruptReader(nil)
	u := &UI{inputController: InputController{input: input, drafts: map[string]string{"main": "unfinished draft"}, deferredInteractions: make(map[string]bool)}, activeAgent: "main", view: TerminalView{display: newHistoryWriter(io.Discard), width: 80}}
	u.inputController.terminal = lineedit.NewTerminal(readWriter{Reader: input, Writer: io.Discard}, "> ")
	u.inputController.terminal.SubmitOnEscape = func() bool { return true }
	request := &questionRequest{agentID: "main", questions: []question.Question{{Text: "Which flow?", AllowCustom: true}}, draft: "unfinished draft", ctx: context.Background(), result: make(chan questionResult, 1)}
	u.inputController.questions = []*questionRequest{request}
	done := make(chan bool, 1)
	go func() { done <- u.inputCtrl().HandlePendingQuestions(context.Background()) }()
	input.route([]byte{29}) // interruptReader's decoded standalone Escape.
	select {
	case handled := <-done:
		if handled {
			t.Fatal("deferred question blocked composer")
		}
	case <-time.After(time.Second):
		t.Fatal("Escape did not open composer")
	}
	if !u.inputController.deferredInteractions["main"] || len(u.inputController.questions) != 1 || u.inputController.drafts["main"] != "unfinished draft" {
		t.Fatal("deferred interaction/draft lost")
	}
	select {
	case <-request.result:
		t.Fatal("Escape answered question")
	default:
	}
}

func startQuestionnaire(t *testing.T, u *UI, questions []question.Question) (<-chan questionResult, <-chan string) {
	t.Helper()
	u.inputController.input = newInterruptReader(nil)
	u.inputController.input.setPageHandler(u.termView().ShowPage)
	u.inputController.input.setScrollHandler(u.termView().ShowScroll)
	u.inputController.input.setHistoryBoundaryHandler(u.termView().ShowHistoryBoundary)
	u.inputController.input.setTabHandler(u.inputCtrl().RequestTabSwitch)
	u.inputController.terminal = lineedit.NewTerminal(readWriter{Reader: u.inputController.input, Writer: io.Discard}, inputPrompt)
	u.inputController.terminal.SubmitOnEscape = func() bool { return true }
	u.inputController.terminal.KeyHandler = u.termView().HandlePendingPanelKey
	frames := make(chan string, 16)
	u.inputController.terminal.RenderInput = func(prompt, line string, pos int) {
		u.termView().RenderInput(prompt, line, pos)
		plainPrompt := plainHistoryText(prompt)
		if strings.HasPrefix(plainPrompt, "Answer ") || strings.HasPrefix(plainPrompt, "Submit ") {
			select {
			case frames <- questionnaireFrame(u):
			default:
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan questionResult, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		answers, _, err := u.inputCtrl().RunQuestionnaireProgress(ctx, questions, 0, nil, "Ctrl+C cancels this request.", true)
		result <- questionResult{answers: answers, err: err}
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(time.Second):
			t.Error("questionnaire did not stop")
		}
	})
	return result, frames
}

func questionnaireFrame(u *UI) string {
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	return strings.Join(u.view.inputScreenRows, "\n")
}

func waitQuestionnaireFrame(t *testing.T, frames <-chan string, text string) string {
	t.Helper()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for {
		select {
		case frame := <-frames:
			if strings.Contains(frame, text) {
				return frame
			}
		case <-timer.C:
			t.Fatalf("questionnaire did not show %q", text)
		}
	}
}

func TestInlineQuestionVisibleWhileHistoryPaused(t *testing.T) {
	u, _ := layoutFixture(t)
	manager := u.manager.(*layoutManager)
	manager.states["main"] = session.StatusWaitingForApproval
	manager.latest = map[string]string{"main": strings.Repeat("a long submitted prompt ", 20)}
	manager.queued = map[string][]session.QueuedPrompt{"main": {{RequestID: "queued", Prompt: "queued task"}}}
	for i := 0; i < 60; i++ {
		u.view.display.AddLine("earlier conversation")
	}
	u.termView().RenderInput(inputPrompt, "", 0)
	u.termView().ShowPage(1)
	u.termView().ToggleQueuePanel()
	before := *u.termView().ActiveViewportLocked()
	result, frames := startQuestionnaire(t, u, []question.Question{{Text: "Which database?", Options: []string{"SQLite", "Postgres"}, AllowCustom: true}})
	frame := waitQuestionnaireFrame(t, frames, "Answer 1/1>")
	for _, text := range []string{"Question 1/1", "Which database?", "1) SQLite", "2) Postgres"} {
		if !strings.Contains(frame, text) {
			t.Fatalf("missing %q while history is paused:\n%s", text, frame)
		}
	}
	_, _ = u.view.display.Write([]byte("\rAsking the user (|)"))
	u.termView().DrawTaskIndicator()
	if !strings.Contains(questionnaireFrame(u), "Which database?") {
		t.Fatal("activity repaint hid the question")
	}
	u.inputController.input.route([]byte("2\r"))
	select {
	case got := <-result:
		if got.err != nil || len(got.answers) != 1 || got.answers[0] != "Postgres" {
			t.Fatalf("answer = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("questionnaire did not accept answer")
	}
	if got := *u.termView().ActiveViewportLocked(); got.browsing != before.browsing || got.anchor != before.anchor {
		t.Fatalf("question changed history position: %+v, want %+v", got, before)
	}
	if strings.Contains(questionnaireFrame(u), "Answer 1/1>") {
		t.Fatal("answer prompt was not cleared")
	}
	if !strings.Contains(strings.Join(u.view.display.Lines(), "\n"), "Which database?") {
		t.Fatal("question was not recorded in history")
	}
}

func TestInlineQuestionShowsLongChoicesOnShortTerminal(t *testing.T) {
	u, _ := layoutFixture(t)
	u.view.height, u.view.width = 12, 40
	item := question.Question{Text: "Which database?", Options: []string{"SQLite", "Postgres", "MySQL", "MongoDB", "Redis", "DynamoDB"}, AllowCustom: true}
	for range item.Options {
		item.OptionDescriptions = append(item.OptionDescriptions, strings.Repeat("A longer description of this database. ", 3))
	}
	result, frames := startQuestionnaire(t, u, []question.Question{item})
	waitQuestionnaireFrame(t, frames, "Answer 1/1>")
	// Inline questions live in the transcript: the full text must be recorded
	// even when the short screen only shows its tail.
	transcript := strings.Join(u.view.display.Lines(), "\n")
	for _, want := range append([]string{"Which database?"}, item.Options...) {
		if !strings.Contains(transcript, want) {
			t.Fatalf("short terminal did not record %q in output:\n%s", want, transcript)
		}
	}
	u.inputController.input.route([]byte("6"))
	waitQuestionnaireFrame(t, frames, "Answer 1/1> 6")
	// History paging must keep the answer draft while reviewing the output.
	for i := 0; i < 5; i++ {
		u.inputController.input.route([]byte(pageUpSequence))
	}
	if !strings.Contains(questionnaireFrame(u), "Answer 1/1> 6") {
		t.Fatalf("paging lost the answer draft:\n%s", questionnaireFrame(u))
	}
	for i := 0; i < 5; i++ {
		u.inputController.input.route([]byte(pageDownSequence))
	}
	u.view.mu.Lock()
	u.view.width, u.view.height = 20, 18
	u.termView().PaintFixedLocked(0)
	for _, row := range u.view.inputScreenRows {
		if visibleWidth(row) > u.view.width {
			t.Errorf("resized row is too wide: %q", row)
		}
	}
	u.view.mu.Unlock()
	u.inputController.input.route([]byte("\r"))
	select {
	case got := <-result:
		if got.err != nil || len(got.answers) != 1 || got.answers[0] != "DynamoDB" {
			t.Fatalf("answer = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("paging prevented answering")
	}
}

func TestInlineQuestionShowsValidationFeedback(t *testing.T) {
	u, _ := layoutFixture(t)
	result, frames := startQuestionnaire(t, u, []question.Question{{Text: "Which database?", Options: []string{"SQLite", "Postgres"}}})
	waitQuestionnaireFrame(t, frames, "Answer 1/1>")
	for _, attempt := range []struct{ input, feedback string }{
		{"\r", "Please enter an answer"},
		{"unlisted\r", "Choose one of the listed options"},
	} {
		u.inputController.input.route([]byte(attempt.input))
		frame := waitQuestionnaireFrame(t, frames, attempt.feedback)
		if !strings.Contains(frame, "Which database?") {
			t.Fatal("validation feedback replaced the question")
		}
	}
	u.inputController.input.route([]byte("2\r"))
	select {
	case got := <-result:
		if got.err != nil || len(got.answers) != 1 || got.answers[0] != "Postgres" {
			t.Fatalf("answer = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("questionnaire did not accept valid answer")
	}
}

func TestInlineQuestionClearsOnCancelAndDeferral(t *testing.T) {
	for _, action := range []struct {
		name, input string
		want        error
	}{
		{"cancel", string(ctrlC), context.Canceled},
		{"escape", string(byte(29)), errQuestionDeferred},
		{"tab", ctrlPageDownSequence, errQuestionDeferred},
	} {
		t.Run(action.name, func(t *testing.T) {
			u, _ := layoutFixture(t)
			u.manager.(*layoutManager).queued = map[string][]session.QueuedPrompt{"main": {{RequestID: "queued", Prompt: "queued task"}}}
			u.view.queue.expanded = true
			result, frames := startQuestionnaire(t, u, []question.Question{{Text: "Which database?", AllowCustom: true}})
			waitQuestionnaireFrame(t, frames, "Answer 1/1>")
			u.inputController.input.route([]byte(action.input))
			select {
			case got := <-result:
				if !errors.Is(got.err, action.want) {
					t.Fatalf("result = %+v, want %v", got, action.want)
				}
			case <-time.After(time.Second):
				t.Fatal("questionnaire did not release the input")
			}
			if strings.Contains(questionnaireFrame(u), "Answer 1/1>") || !u.view.queue.expanded {
				t.Fatal("question panel or prompt remained, or previous queue state was lost")
			}
		})
	}
}

func TestInlineQuestionRedactsBeforeWrappingAndKeepsOriginalAnswer(t *testing.T) {
	u, _ := layoutFixture(t)
	u.view.width = 30
	policy, err := redaction.New(redaction.Config{}, []string{tuiTestSecret})
	if err != nil {
		t.Fatal(err)
	}
	u.view.redaction = policy
	item := question.Question{Text: "Choose " + tuiTestSecret, Options: []string{tuiTestSecret, "safe"}, OptionDescriptions: []string{"Description " + tuiTestSecret}}
	result, frames := startQuestionnaire(t, u, []question.Question{item})
	frame := waitQuestionnaireFrame(t, frames, "Answer 1/1>")
	if strings.Contains(frame, tuiTestSecret) || !strings.Contains(frame, redaction.Marker) {
		t.Fatalf("question panel did not redact sensitive text:\n%s", frame)
	}
	u.inputController.input.route([]byte("1\r"))
	select {
	case got := <-result:
		if got.err != nil || len(got.answers) != 1 || got.answers[0] != tuiTestSecret {
			t.Fatal("display filtering changed the selected answer")
		}
	case <-time.After(time.Second):
		t.Fatal("questionnaire did not accept answer")
	}
}

func navigationQuestions() []question.Question {
	return []question.Question{
		{Text: "Which database?", Options: []string{"SQLite", "Postgres"}, AllowCustom: true},
		{Text: "Why that one?", AllowCustom: true},
		{Text: "Which cache?", Options: []string{"None", "Redis"}, AllowCustom: true},
	}
}

func TestQuestionnaireRevisitsAndReanswersPreviousQuestion(t *testing.T) {
	u, _ := layoutFixture(t)
	questions := navigationQuestions()
	result, frames := startQuestionnaire(t, u, questions)
	waitQuestionnaireFrame(t, frames, "Answer 1/3>")
	u.inputController.input.route([]byte("1\r"))
	waitQuestionnaireFrame(t, frames, "Answer 2/3>")
	u.inputController.input.route([]byte("small footprint\r"))
	waitQuestionnaireFrame(t, frames, "Answer 3/3>")
	u.inputController.input.route([]byte("2\r"))
	waitQuestionnaireFrame(t, frames, "Submit 3/3? [Y/n]")

	// Jump back to the first question, see the old answer, and replace it.
	u.inputController.input.route([]byte("/1\r"))
	frame := waitQuestionnaireFrame(t, frames, "Answer 1/3>")
	if !strings.Contains(frame, "Current answer: SQLite") {
		t.Fatalf("previous answer not shown when revisiting:\n%s", frame)
	}
	u.inputController.input.route([]byte("2\r"))
	waitQuestionnaireFrame(t, frames, "Submit 3/3? [Y/n]")
	u.inputController.input.route([]byte("\r"))
	select {
	case got := <-result:
		want := []string{"Postgres", "small footprint", "Redis"}
		if got.err != nil || !reflect.DeepEqual(got.answers, want) {
			t.Fatalf("answers = %+v, want %+v", got, want)
		}
	case <-time.After(time.Second):
		t.Fatal("re-answered questionnaire did not submit")
	}
}

func TestQuestionnaireStickyPanelStaysVisibleWhilePaging(t *testing.T) {
	u, _ := layoutFixture(t)
	for i := 0; i < 60; i++ {
		u.view.display.AddLine("earlier conversation")
	}
	result, frames := startQuestionnaire(t, u, navigationQuestions())
	waitQuestionnaireFrame(t, frames, "Answer 1/3>")
	u.inputController.input.route([]byte("1\r"))
	waitQuestionnaireFrame(t, frames, "Answer 2/3>")
	for i := 0; i < 4; i++ {
		u.inputController.input.route([]byte(pageUpSequence))
	}
	frame := questionnaireFrame(u)
	for _, want := range []string{"Question 2/3 | 1/3 answered", "Answers 1+ 2* 3o", "/back /next"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("sticky area missing %q while history is paged:\n%s", want, frame)
		}
	}
	u.inputController.input.route([]byte("fast\r"))
	waitQuestionnaireFrame(t, frames, "Answer 3/3>")
	u.inputController.input.route([]byte("1\r"))
	waitQuestionnaireFrame(t, frames, "Submit 3/3? [Y/n]")
	u.inputController.input.route([]byte("\r"))
	select {
	case got := <-result:
		if got.err != nil || len(got.answers) != 3 {
			t.Fatalf("answers = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("paging prevented submitting the questionnaire")
	}
}

func TestQuestionnaireDoneRequiresEveryAnswer(t *testing.T) {
	u, _ := layoutFixture(t)
	result, frames := startQuestionnaire(t, u, navigationQuestions())
	waitQuestionnaireFrame(t, frames, "Answer 1/3>")
	u.inputController.input.route([]byte("1\r"))
	waitQuestionnaireFrame(t, frames, "Answer 2/3>")
	u.inputController.input.route([]byte("/done\r"))
	waitQuestionnaireFrame(t, frames, "Question 2 still needs an answer")
	u.inputController.input.route([]byte("fast\r"))
	waitQuestionnaireFrame(t, frames, "Answer 3/3>")
	u.inputController.input.route([]byte("1\r"))
	waitQuestionnaireFrame(t, frames, "Submit 3/3? [Y/n]")
	u.inputController.input.route([]byte("\r"))
	select {
	case got := <-result:
		if got.err != nil || len(got.answers) != 3 || got.answers[1] != "fast" {
			t.Fatalf("answers = %+v, want the answer typed after /done", got)
		}
	case <-time.After(time.Second):
		t.Fatal("questionnaire did not submit")
	}
}

func TestQuestionnaireAltArrowsMoveBetweenQuestions(t *testing.T) {
	u, _ := layoutFixture(t)
	result, frames := startQuestionnaire(t, u, navigationQuestions())
	waitQuestionnaireFrame(t, frames, "Answer 1/3>")
	u.inputController.input.route([]byte("1\r"))
	waitQuestionnaireFrame(t, frames, "Answer 2/3>")
	u.inputController.input.route([]byte("\x1bb")) // Alt+Left: back to question 1.
	waitQuestionnaireFrame(t, frames, "Answer 1/3>")
	u.inputController.input.route([]byte("fast\r"))
	waitQuestionnaireFrame(t, frames, "Answer 2/3>")
	u.inputController.input.route([]byte("\x1bf")) // Alt+Right: forward to question 3.
	waitQuestionnaireFrame(t, frames, "Answer 3/3>")
	u.inputController.input.route([]byte("1\r"))
	waitQuestionnaireFrame(t, frames, "Answer 2/3>")
	u.inputController.input.route([]byte("reliable\r"))
	waitQuestionnaireFrame(t, frames, "Submit 3/3? [Y/n]")
	u.inputController.input.route([]byte("\r"))
	select {
	case got := <-result:
		if got.err != nil || len(got.answers) != 3 || got.answers[0] != "fast" || got.answers[1] == "" {
			t.Fatalf("answers = %+v, want revised first answer", got)
		}
	case <-time.After(time.Second):
		t.Fatal("keyboard navigation did not finish the questionnaire")
	}
}

func TestQuestionnaireDeferralKeepsRevisitableAnswers(t *testing.T) {
	u, _ := layoutFixture(t)
	questions := navigationQuestions()
	result, frames := startQuestionnaire(t, u, questions)
	waitQuestionnaireFrame(t, frames, "Answer 1/3>")
	u.inputController.input.route([]byte("1\r"))
	waitQuestionnaireFrame(t, frames, "Answer 2/3>")
	u.inputController.input.route([]byte("fast\r"))
	waitQuestionnaireFrame(t, frames, "Answer 3/3>")
	u.inputController.input.route([]byte{29}) // Esc defers the question.
	var deferred questionResult
	select {
	case deferred = <-result:
	case <-time.After(time.Second):
		t.Fatal("questionnaire did not defer")
	}
	if !errors.Is(deferred.err, errQuestionDeferred) {
		t.Fatalf("deferral = %v", deferred.err)
	}
	if len(deferred.answers) != 3 || deferred.answers[0] != "SQLite" || deferred.answers[1] != "fast" || deferred.answers[2] != "" {
		t.Fatalf("deferred answers = %+v", deferred)
	}

	resumed := make(chan questionResult, 1)
	go func() {
		answers, _, err := u.inputCtrl().RunQuestionnaireProgress(context.Background(), questions, 2, deferred.answers, "Ctrl+C cancels this request.", true)
		resumed <- questionResult{answers: answers, err: err}
	}()
	waitQuestionnaireFrame(t, frames, "Answer 3/3>")
	u.inputController.input.route([]byte("1\r"))
	waitQuestionnaireFrame(t, frames, "Submit 3/3? [Y/n]")
	u.inputController.input.route([]byte("/1\r"))
	waitQuestionnaireFrame(t, frames, "Answer 1/3>")
	u.inputController.input.route([]byte("2\r"))
	waitQuestionnaireFrame(t, frames, "Submit 3/3? [Y/n]")
	u.inputController.input.route([]byte("\r"))
	select {
	case got := <-resumed:
		want := []string{"Postgres", "fast", "None"}
		if got.err != nil || !reflect.DeepEqual(got.answers, want) {
			t.Fatalf("resumed answers = %+v, want %+v", got, want)
		}
	case <-time.After(time.Second):
		t.Fatal("resumed questionnaire did not submit")
	}
}

func TestQuestionnaireNavigationRedactsDisplayedAnswers(t *testing.T) {
	u, _ := layoutFixture(t)
	policy, err := redaction.New(redaction.Config{}, []string{tuiTestSecret})
	if err != nil {
		t.Fatal(err)
	}
	u.view.redaction = policy
	questions := []question.Question{
		{Text: "Which store?", AllowCustom: true},
		{Text: "Which cache?", AllowCustom: true},
	}
	result, frames := startQuestionnaire(t, u, questions)
	waitQuestionnaireFrame(t, frames, "Answer 1/2>")
	u.inputController.input.route([]byte(tuiTestSecret + "\r"))
	waitQuestionnaireFrame(t, frames, "Answer 2/2>")
	u.inputController.input.route([]byte("/1\r"))
	frame := waitQuestionnaireFrame(t, frames, "Answers 1* 2o")
	if strings.Contains(frame, tuiTestSecret) || !strings.Contains(frame, redaction.Marker) {
		t.Fatalf("sticky area leaked a secret:\n%s", frame)
	}
	u.inputController.input.route([]byte("\r"))
	waitQuestionnaireFrame(t, frames, "Answer 2/2>")
	u.inputController.input.route([]byte("safe\r"))
	frame = waitQuestionnaireFrame(t, frames, "Review your answers")
	if strings.Contains(frame, tuiTestSecret) {
		t.Fatalf("review summary leaked a secret:\n%s", frame)
	}
	u.inputController.input.route([]byte("\r"))
	select {
	case got := <-result:
		if got.err != nil || len(got.answers) != 2 || got.answers[0] != tuiTestSecret || got.answers[1] != "safe" {
			t.Fatalf("display filtering changed answers: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("questionnaire did not submit")
	}
}

func TestQuestionnaireReviewConfirmAndReviseInputs(t *testing.T) {
	u, _ := layoutFixture(t)
	result, frames := startQuestionnaire(t, u, navigationQuestions())
	waitQuestionnaireFrame(t, frames, "Answer 1/3>")
	u.inputController.input.route([]byte("1\r"))
	waitQuestionnaireFrame(t, frames, "Answer 2/3>")
	u.inputController.input.route([]byte("small\r"))
	waitQuestionnaireFrame(t, frames, "Answer 3/3>")
	u.inputController.input.route([]byte("1\r"))
	frame := waitQuestionnaireFrame(t, frames, "Submit 3/3? [Y/n]")
	for _, want := range []string{"Final confirmation:", "[Y/n]", "/1../3"} {
		if !strings.Contains(frame, want) {
			t.Fatalf("review frame missing %q:\n%s", want, frame)
		}
	}

	// Unrecognized text stays on the review step with guidance.
	u.inputController.input.route([]byte("maybe\r"))
	waitQuestionnaireFrame(t, frames, "Press Enter or type y to submit")

	// Typing n returns to the last question so it can be revised.
	u.inputController.input.route([]byte("n\r"))
	waitQuestionnaireFrame(t, frames, "Answer 3/3>")
	u.inputController.input.route([]byte("2\r"))
	waitQuestionnaireFrame(t, frames, "Submit 3/3? [Y/n]")

	// Typing y submits the revised answers.
	u.inputController.input.route([]byte("y\r"))
	select {
	case got := <-result:
		want := []string{"SQLite", "small", "Redis"}
		if got.err != nil || !reflect.DeepEqual(got.answers, want) {
			t.Fatalf("answers = %+v, want %+v", got, want)
		}
	case <-time.After(time.Second):
		t.Fatal("questionnaire did not submit after y confirmation")
	}
}

func TestFreeTextQuestionHint(t *testing.T) {
	text := formatQuestion(question.Question{Text: "Which directory?", AllowCustom: true}, 0, 1, 100)
	if !strings.Contains(text, "Type your answer.") || strings.Contains(text, "option") {
		t.Fatalf("free-text prompt = %q", text)
	}
}
