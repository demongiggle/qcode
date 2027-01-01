package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"qcode/internal/question"
	"qcode/internal/redaction"
	"qcode/internal/session"
)

type questionRequest struct {
	agentID   string
	questions []question.Question
	answers   []string
	next      int
	draft     string
	ctx       context.Context
	result    chan questionResult
}

var errQuestionDeferred = errors.New("question deferred for tab switch")

type questionResult struct {
	answers []string
	err     error
}

// AgentQuestioner returns the UI bridge for agent questions. Questions from
// inactive agents wait until that tab is selected.
func (c *InputController) AgentQuestioner(id string) question.Questioner {
	local := func(ctx context.Context, questions []question.Question) ([]string, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		host := c.currentHost()
		request := &questionRequest{
			agentID:   id,
			questions: cloneQuestions(questions),
			draft:     c.Draft(id),
			ctx:       ctx,
			result:    make(chan questionResult, 1),
		}
		active := host != nil && host.ActiveAgentID() == id
		var manager AgentController
		if host != nil {
			manager = host.Manager()
		}
		c.questionMu.Lock()
		c.questions = append(c.questions, request)
		c.questionMu.Unlock()
		if manager != nil {
			manager.SetWaitingForApproval(id, true)
		}
		if host != nil {
			host.SignalUIEvent()
		}
		if active {
			c.interruptForQuestion()
		}

		select {
		case result := <-request.result:
			return result.answers, result.err
		case <-ctx.Done():
			if c.removeQuestionRequest(request) {
				c.restoreQuestionDraft(request)
			}
			if manager != nil {
				manager.SetWaitingForApproval(id, false)
			}
			return nil, ctx.Err()
		}
	}
	host := c.currentHost()
	var manager AgentController
	if host != nil {
		manager = host.Manager()
	}
	brokerOwner, ok := manager.(interactionController)
	if !ok {
		return local
	}
	return func(ctx context.Context, questions []question.Question) ([]string, error) {
		payload, err := json.Marshal(questions)
		if err != nil {
			return nil, err
		}
		handle, err := brokerOwner.BeginInteraction(session.Interaction{AgentID: id, Kind: session.InteractionQuestions, Payload: payload})
		if err != nil {
			return nil, err
		}
		host.SignalPresentation()
		localCtx, cancelLocal := context.WithCancel(ctx)
		defer cancelLocal()
		brokerCtx, cancelBroker := context.WithCancel(ctx)
		defer cancelBroker()
		localResult := make(chan questionResult, 1)
		go func() {
			answers, err := local(localCtx, questions)
			localResult <- questionResult{answers: answers, err: err}
		}()
		remoteResult := make(chan struct {
			resolution session.Resolution
			err        error
		}, 1)
		go func() {
			resolution, err := handle.Wait(brokerCtx)
			remoteResult <- struct {
				resolution session.Resolution
				err        error
			}{resolution, err}
		}()
		select {
		case result := <-localResult:
			if result.err != nil {
				return nil, result.err
			}
			value, _ := json.Marshal(result.answers)
			_ = brokerOwner.ResolveInteraction(session.Resolution{InteractionID: handle.InteractionInfo().ID, Value: value, ResolvedBy: "local-tui"})
			host.SignalPresentation()
			resolved := <-remoteResult
			if resolved.err != nil {
				return nil, resolved.err
			}
			var answers []string
			if err := json.Unmarshal(resolved.resolution.Value, &answers); err != nil {
				return nil, err
			}
			return answers, nil
		case resolved := <-remoteResult:
			cancelLocal()
			<-localResult
			if resolved.err != nil {
				return nil, resolved.err
			}
			var answers []string
			if err := json.Unmarshal(resolved.resolution.Value, &answers); err != nil {
				return nil, err
			}
			if len(answers) != len(questions) {
				return nil, fmt.Errorf("remote answer count does not match questions")
			}
			return answers, nil
		}
	}
}

func cloneQuestions(questions []question.Question) []question.Question {
	cloned := make([]question.Question, len(questions))
	for i, item := range questions {
		cloned[i] = question.Question{Text: item.Text, Options: append([]string(nil), item.Options...), OptionDescriptions: append([]string(nil), item.OptionDescriptions...), AllowCustom: item.AllowCustom}
	}
	return cloned
}

func (c *InputController) removeQuestionRequest(target *questionRequest) bool {
	c.questionMu.Lock()
	defer c.questionMu.Unlock()
	for i, request := range c.questions {
		if request != target {
			continue
		}
		c.questions = append(c.questions[:i], c.questions[i+1:]...)
		return true
	}
	return false
}

func (c *InputController) restoreQuestionDraft(request *questionRequest) {
	host := c.currentHost()
	var manager AgentController
	var activeID string
	if host != nil {
		manager = host.Manager()
		activeID = host.ActiveAgentID()
	}
	if source, ok := manager.(interface{ ClosedIDs() []string }); ok {
		for _, id := range source.ClosedIDs() {
			if id == request.agentID {
				return
			}
		}
		if summary, err := manager.Summary(request.agentID); err == nil && summary.Status == session.StatusClosing {
			return
		}
	}
	if request.draft == "" {
		return
	}
	draft := request.draft
	c.SetDraft(request.agentID, draft)
	if activeID == request.agentID {
		if host.FixedInput() && c.terminal != nil {
			c.terminal.RestoreDraft(draft)
		} else {
			c.InjectDraft(draft)
		}
	}
}

func (c *InputController) HasPendingQuestion(id string) bool {
	c.questionMu.Lock()
	defer c.questionMu.Unlock()
	for _, request := range c.questions {
		if request.agentID == id {
			return true
		}
	}
	return false
}

// HandlePendingQuestions is called only by the UI goroutine, so all terminal
// reads remain serialized with the line editor.
func (c *InputController) HandlePendingQuestions(ctx context.Context) bool {
	host := c.currentHost()
	if host == nil {
		return false
	}
	activeID := host.ActiveAgentID()
	if c.IsInteractionDeferred(activeID) {
		return false
	}
	manager := host.Manager()
	c.questionMu.Lock()
	var request *questionRequest
	for i, candidate := range c.questions {
		if candidate.agentID == activeID {
			request = candidate
			c.questions = append(c.questions[:i], c.questions[i+1:]...)
			break
		}
	}
	c.questionMu.Unlock()
	if request == nil {
		return false
	}
	if request.draft == "" {
		request.draft = c.Draft(activeID)
	}
	c.SetDraft(activeID, request.draft)

	var answers []string
	var err error
	if request.ctx.Err() != nil {
		err = request.ctx.Err()
	} else if ctx.Err() != nil {
		err = ctx.Err()
	} else {
		answers, request.next, err = c.RunQuestionnaireProgress(request.ctx, request.questions, request.next, request.answers, "Ctrl+C cancels this request.", true)
	}
	if errors.Is(err, errQuestionDeferred) {
		request.answers = answers
		if c.SubmissionKey() == 27 {
			c.SetInteractionDeferred(activeID, true)
		}
		c.questionMu.Lock()
		c.questions = append([]*questionRequest{request}, c.questions...)
		c.questionMu.Unlock()
		if c.IsInteractionDeferred(activeID) {
			c.restoreQuestionDraft(request)
			request.draft = ""
			return false
		}
		return true
	}
	request.result <- questionResult{answers: answers, err: err}
	c.restoreQuestionDraft(request)
	if manager != nil {
		if errors.Is(err, context.Canceled) && request.ctx.Err() == nil {
			_ = manager.Cancel(activeID)
		}
		manager.SetWaitingForApproval(activeID, false)
	}
	host.UpdateActiveCancellation()
	return false
}

func (c *InputController) RunQuestionnaire(ctx context.Context, questions []question.Question) ([]string, error) {
	return c.RunQuestionnaireWithFooter(ctx, questions, "Ctrl+C cancels planning.")
}

func (c *InputController) RunQuestionnaireWithFooter(ctx context.Context, questions []question.Question, footer string) ([]string, error) {
	answers, _, err := c.RunQuestionnaireProgress(ctx, questions, 0, nil, footer, false)
	return answers, err
}

func formatQuestionNavHint(total int) string {
	return fmt.Sprintf("Use /back, /next (Alt+Left/Right), or /1../%d to revisit; /done submits.", total)
}

type questionCommand int

const (
	questionCmdNone questionCommand = iota
	questionCmdBack
	questionCmdNext
	questionCmdDone
	questionCmdJump
)

type reviewAction int

const (
	reviewActionInvalid reviewAction = iota
	reviewActionSubmit
	reviewActionRevise
)

// parseReviewAction interprets confirmation input on the final review step
// using the [Y/n] convention: empty Enter or y/yes submits, n/no revises.
func parseReviewAction(answer string) reviewAction {
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "", "y", "yes":
		return reviewActionSubmit
	case "n", "no":
		return reviewActionRevise
	default:
		return reviewActionInvalid
	}
}

// parseQuestionCommand recognizes navigation typed at an answer prompt. These
// words are reserved only while a multi-question questionnaire is open; typed
// answers still accept any other text, including paths starting with a slash.
func parseQuestionCommand(answer string, total int) (questionCommand, int) {
	switch strings.ToLower(answer) {
	case "/back", "/prev":
		return questionCmdBack, 0
	case "/next":
		return questionCmdNext, 0
	case "/done", "/submit":
		return questionCmdDone, 0
	}
	if strings.HasPrefix(answer, "/") {
		if number, err := strconv.Atoi(answer[1:]); err == nil && number >= 1 && number <= total {
			return questionCmdJump, number - 1
		}
	}
	return questionCmdNone, 0
}

func firstUnanswered(answers []string) int {
	for i, answer := range answers {
		if answer == "" {
			return i
		}
	}
	return -1
}

// nextQuestionIndex moves to the closest unanswered question, wrapping around.
// When every answer is present it returns total, the review step.
func nextQuestionIndex(answers []string, from int) int {
	total := len(answers)
	for step := 1; step <= total; step++ {
		index := (from + step) % total
		if answers[index] == "" {
			return index
		}
	}
	return total
}

// RunQuestionnaireProgress answers every question before returning. With more
// than one question the user can revisit and re-answer earlier questions, then
// review the whole set before submitting it to the agent. `previous` holds the
// answers collected so far ("" means unanswered) and `start` is the question
// being shown, or len(questions) for the review step. Both are returned on
// Esc/tab deferral so the same state can be restored later.
func (c *InputController) RunQuestionnaireProgress(ctx context.Context, questions []question.Question, start int, previous []string, footer string, allowTabSwitch bool) ([]string, int, error) {
	return c.runQuestions(ctx, questions, start, previous, footer, allowTabSwitch, "", nil)
}

func (c *InputController) runQuestions(ctx context.Context, questions []question.Question, start int, previous []string, footer string, allowTabSwitch bool, decisionKind session.InteractionKind, artifact *decisionArtifact) ([]string, int, error) {
	if len(questions) == 0 {
		return nil, start, fmt.Errorf("questionnaire has no questions")
	}
	host := c.currentHost()
	fixed := host != nil && host.FixedInput()
	questionCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if c.input != nil && !fixed {
		var wakeOnce sync.Once
		wakeInput := func() {
			wakeOnce.Do(func() { c.input.interruptLine() })
		}
		watchDone := make(chan struct{})
		go func() {
			select {
			case <-questionCtx.Done():
				select {
				case <-watchDone:
					return
				default:
				}
				wakeInput()
			case <-watchDone:
			}
		}()
		defer close(watchDone)
		c.input.setCancel(func() {
			cancel()
			wakeInput()
		})
		defer c.input.setCancel(nil)
	}
	var savedBrowsing bool
	var savedAnchor historyPosition
	if host != nil {
		savedBrowsing, savedAnchor = host.SavedViewportState()
	}
	c.stateMu.Lock()
	c.questionnaireActive = true
	c.stateMu.Unlock()
	defer func() {
		c.stateMu.Lock()
		c.questionnaireActive = false
		c.stateMu.Unlock()
		if fixed {
			c.setPanel(nil)
		}
		if host != nil {
			host.RestoreViewportState(savedBrowsing, savedAnchor)
			host.RestoreInputPrompt()
		}
	}()

	total := len(questions)
	navigable := total > 1
	answers := make([]string, total)
	copy(answers, previous)
	index := max(0, min(start, total))
	var policy *redaction.Policy
	color := false
	width := 0
	if host != nil {
		policy = host.Redaction()
		color = host.ColorEnabled()
		width, _ = host.ScreenSize()
	}
	displayed := make([]question.Question, total)
	for i, item := range questions {
		displayed[i] = redaction.Copy(policy, redaction.Terminal, item)
	}
	questionFooter := footer
	if navigable {
		questionFooter += " " + formatQuestionNavHint(total)
	}
	if artifact != nil {
		questionFooter += " Type v to view."
	}
	feedback := ""
	printMsg := func(msg string) {
		if fixed {
			feedback = plainHistoryText(msg)
			return
		}
		if host != nil {
			host.PrintSystemMessage(msg)
		}
	}
	printedIndex := -1
	for {
		if err := questionCtx.Err(); err != nil {
			return nil, index, err
		}
		if !navigable && index >= total {
			return answers, total, nil
		}
		if !fixed && index != printedIndex {
			if index == total {
				printMsg(formatQuestionReviewStyled(displayed, c.displayQuestionAnswers(answers), width, footer, color))
			} else {
				printMsg(formatQuestionWithAnswer(displayed[index], index, total, width, questionFooter, c.displayQuestionAnswer(answers[index]), color))
			}
			printedIndex = index
		}
		prompt := fmt.Sprintf("Answer %d/%d> ", index+1, total)
		if index == total {
			prompt = fmt.Sprintf("Submit %d/%d? [Y/n] ", total, total)
			if color {
				prompt = green + bold + prompt + reset
			}
		}
		if fixed {
			// Match raw labels before redaction can make two choices identical.
			previousChoice := -1
			if index < total {
				previousChoice = slices.Index(questions[index].Options, answers[index])
			}
			p := newQuestionPanel(displayed, c.displayQuestionAnswers(answers), index, previousChoice, plainHistoryText(prompt), feedback, allowTabSwitch, decisionKind, artifact.viewHint())
			p.done = questionCtx.Done()
			feedback = ""
			c.setPanel(p)
		}
		c.SetPrompt(prompt)
		if host != nil {
			host.RenderInput(prompt, "", 0)
		}
		var answer string
		var err error
		if fixed {
			answer, err = c.terminal.ReadTransient(c.panelKey)
		} else {
			answer, err = c.ReadLine()
		}
		if ctxErr := questionCtx.Err(); ctxErr != nil {
			return nil, index, ctxErr
		}
		if fixed && decisionKind != "" && (c.SubmissionKey() == 27 || err == errComposerPaused) {
			return []string{questions[0].Options[len(questions[0].Options)-1]}, total, nil
		}
		if (c.SubmissionKey() == 27 || c.HasPendingTab()) && allowTabSwitch {
			return answers, index, errQuestionDeferred
		}
		if err == errComposerPaused {
			continue
		}
		if err != nil {
			return nil, index, err
		}
		direction := 0
		if fixed {
			c.stateMu.RLock()
			viewArtifact := false
			if c.panel != nil {
				direction = c.panel.nav
				viewArtifact = c.panel.viewArtifact
			}
			cancelled := c.panel != nil && c.panel.cancelled
			c.stateMu.RUnlock()
			if cancelled {
				return nil, index, context.Canceled
			}
			if viewArtifact && artifact != nil {
				c.showReport(artifact.title, artifact.text)
				continue
			}
		}
		if direction != 0 && navigable {
			switch {
			case direction < 0 && index > 0:
				index--
			case direction > 0 && index < total:
				index++
			case direction < 0:
				printMsg(yellow + "Already at the first question." + reset)
			default:
				printMsg(yellow + "Already at the review step; press Enter or type y to submit." + reset)
			}
			continue
		}
		answer = strings.TrimSpace(answer)
		if !fixed && decisionKind != "" && artifact != nil && index < total && (answer == "v" || answer == "V") {
			printMsg(artifact.text)
			printedIndex = -1
			continue
		}
		if fixed && index < total && answer == "" {
			c.stateMu.Lock()
			p := c.panel
			if p.mode == choicePanel && p.selected < len(questions[index].Options) {
				answer = strconv.Itoa(p.selected + 1)
			}
			c.stateMu.Unlock()
		}
		if navigable {
			command, target := parseQuestionCommand(answer, total)
			switch command {
			case questionCmdBack:
				if index == 0 {
					printMsg(yellow + "Already at the first question." + reset)
				} else {
					index--
				}
				continue
			case questionCmdNext:
				if index < total {
					index++
				} else {
					printMsg(yellow + "Already at the review step; press Enter or type y to submit." + reset)
				}
				continue
			case questionCmdJump:
				index = target
				continue
			case questionCmdDone:
				if missing := firstUnanswered(answers); missing >= 0 {
					printMsg(yellow + fmt.Sprintf("Question %d still needs an answer.", missing+1) + reset)
					index = missing
				} else {
					return answers, total, nil
				}
				continue
			}
		}
		if index == total {
			switch parseReviewAction(answer) {
			case reviewActionSubmit:
				if missing := firstUnanswered(answers); missing >= 0 {
					printMsg(yellow + fmt.Sprintf("Question %d still needs an answer.", missing+1) + reset)
					index = missing
					continue
				}
				return answers, total, nil
			case reviewActionRevise:
				index = total - 1
				continue
			default:
				printMsg(yellow + fmt.Sprintf("Press Enter or type y to submit, n or /back (or /1../%d) to revise, or Ctrl+C to cancel.", total) + reset)
				continue
			}
		}
		if answer == "" {
			if answers[index] != "" {
				index = nextQuestionIndex(answers, index)
				continue
			}
			feedback := "Please enter an answer, or press Ctrl+C to cancel."
			if navigable {
				feedback = "Please enter an answer, use /next to skip, or press Ctrl+C to cancel."
			}
			printMsg(yellow + feedback + reset)
			continue
		}
		answer, valid := normalizeQuestionAnswerWithCustom(answer, questions[index].Options, questions[index].AllowCustom)
		if !valid {
			printMsg(yellow + "Choose one of the listed options." + reset)
			continue
		}
		answers[index] = answer
		if !navigable {
			return answers, total, nil
		}
		index = nextQuestionIndex(answers, index)
	}
}

func formatQuestion(item question.Question, index, total, width int) string {
	return formatQuestionWithFooter(item, index, total, width, "Ctrl+C cancels these questions.")
}

func formatQuestionWithFooter(item question.Question, index, total, width int, footer string) string {
	return formatQuestionWithAnswer(item, index, total, width, footer, "", false)
}

// formatQuestionWithAnswer keeps the original inline question layout. When a
// previously answered question is revisited, `current` shows the answer that
// Enter will keep, so it can be replaced without retyping the whole choice.
func formatQuestionWithAnswer(item question.Question, index, total, width int, footer, current string, color bool) string {
	var output strings.Builder
	fmt.Fprintln(&output, viewHeading(fmt.Sprintf("Question %d/%d:", index+1, total), color))
	lines := strings.Split(strings.TrimSpace(item.Text), "\n")
	for i, line := range lines {
		lines[i] = sanitizeDiffLine(line, "<ESC>")
	}
	text := strings.Join(lines, "\n")
	fmt.Fprintf(&output, "%s\n", wrapANSI(text, width, "   "))
	for optionIndex, option := range item.Options {
		option = sanitizeDiffLine(strings.TrimSpace(option), "<ESC>")
		if optionIndex < len(item.OptionDescriptions) {
			if description := sanitizeDiffLine(strings.TrimSpace(item.OptionDescriptions[optionIndex]), "<ESC>"); description != "" {
				option += interfaceGlyph(UnicodeEnabled(), " — ", " - ") + description
			}
		}
		prefix := fmt.Sprintf("   %d) ", optionIndex+1)
		fmt.Fprintln(&output, wrapANSIWithPrefix(prefix, option, width))
	}
	if current != "" {
		fmt.Fprintln(&output, wrapANSI("Current answer: "+sanitizeDiffLine(current, "<ESC>"), width, "   "))
	}
	var hint string
	if len(item.Options) == 0 {
		hint = "Type your answer. "
	} else if item.AllowCustom {
		hint = "Choose an option or type your own answer. "
	} else {
		hint = "Choose one of the listed options. "
	}
	output.WriteByte('\n')
	output.WriteString(wrapANSI(hint+shortcutHints(footer, color), width, ""))
	return output.String()
}

// formatQuestionReview lists every question with its collected answer before
// the questionnaire is submitted, making a revisiting round easy to verify.
func formatQuestionReview(items []question.Question, answers []string, width int, footer string) string {
	return formatQuestionReviewStyled(items, answers, width, footer, false)
}

func formatReviewCancelDetail(footer string) string {
	detail := strings.TrimSpace(footer)
	if trimmed, ok := strings.CutPrefix(detail, "Ctrl+C "); ok {
		detail = strings.TrimSpace(trimmed)
	}
	if detail == "" {
		return "Cancel this request."
	}
	return detail
}

// formatQuestionReviewStyled renders the final review summary and structured
// confirmation actions, applying theme-compatible ANSI styles when color is true.
func formatQuestionReviewStyled(items []question.Question, answers []string, width int, footer string, color bool) string {
	style := func(code, text string) string {
		if !color {
			return text
		}
		return code + text + reset
	}

	var output strings.Builder
	heading := fmt.Sprintf("Review your answers (%d/%d):", len(items), len(items))
	fmt.Fprintln(&output, style(bold+green, heading))
	for i, item := range items {
		questionText := strings.Join(strings.Fields(strings.TrimSpace(item.Text)), " ")
		answered := i < len(answers) && answers[i] != ""
		answer := "(unanswered)"
		if answered {
			answer = answers[i]
		}
		fmt.Fprintln(&output, wrapANSIWithPrefix(fmt.Sprintf("  %d) ", i+1), sanitizeDiffLine(questionText, "<ESC>"), width))
		answerText := sanitizeDiffLine(answer, "<ESC>")
		if answered {
			answerText = style(cyan, answerText)
		} else {
			answerText = style(yellow, answerText)
		}
		fmt.Fprintln(&output, wrapANSIWithPrefix("     ", "Answer: "+answerText, width))
	}
	output.WriteByte('\n')
	fmt.Fprintln(&output, style(bold+green, "Final confirmation:"))
	reviseCmd := fmt.Sprintf("/1../%d", len(items))
	submitPrefix := "  " + style(bold+green, fmt.Sprintf("%-8s", "[Y/n]")) + "  "
	revisePrefix := "  " + style(bold+yellow, fmt.Sprintf("%-8s", reviseCmd)) + "  "
	cancelPrefix := "  " + style(bold+red, fmt.Sprintf("%-8s", "Ctrl+C")) + "  "
	fmt.Fprintln(&output, wrapANSIWithPrefix(submitPrefix, "Submit all answers (Enter or y submits; n revises)", width))
	fmt.Fprintln(&output, wrapANSIWithPrefix(revisePrefix, "Revise a specific question (or "+style(bold+yellow, "/back")+" for previous)", width))
	output.WriteString(wrapANSIWithPrefix(cancelPrefix, style(dim, formatReviewCancelDetail(footer)), width))
	return output.String()
}

func normalizeQuestionAnswer(answer string, options []string) (string, bool) {
	return normalizeQuestionAnswerWithCustom(answer, options, true)
}

func normalizeQuestionAnswerWithCustom(answer string, options []string, allowCustom bool) (string, bool) {
	if len(options) == 0 {
		return answer, true
	}
	if index, err := strconv.Atoi(answer); err == nil && index >= 1 && index <= len(options) {
		return options[index-1], true
	}
	for _, option := range options {
		if strings.EqualFold(answer, option) {
			return option, true
		}
	}
	if allowCustom {
		return answer, true
	}
	return "", false
}
