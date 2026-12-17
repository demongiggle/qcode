package tui

import (
	"fmt"
	"strings"

	"qcode/internal/lineedit"
	"qcode/internal/question"
	"qcode/internal/redaction"
)

// questionPanel is the sticky status area for a multi-question questionnaire.
// It stays above the transcript while the user moves between questions, so
// paging through earlier output never hides the current question, the answer
// count, or the navigation hints. All fields belong to InputController.stateMu.
// An index of len(questions) is the review step, where answers can still be revised.
type questionPanel struct {
	questions []question.Question // redacted for display
	answers   []string            // redacted for display; "" means unanswered
	index     int
}

func (p *questionPanel) reviewing() bool {
	return p != nil && p.index >= len(p.questions)
}

// QuestionnaireActive reports whether an inline questionnaire currently owns
// the composer.
func (c *InputController) QuestionnaireActive() bool {
	c.stateMu.RLock()
	active := c.questionnaireActive
	c.stateMu.RUnlock()
	return active
}

// QuestionPromptStyle returns the ANSI style prefix for the composer prompt
// during questionnaire confirmation stages.
func (c *InputController) QuestionPromptStyle(color bool) string {
	c.stateMu.RLock()
	active := c.questionnaireActive && c.questionPanel.reviewing()
	c.stateMu.RUnlock()
	if !active || !color {
		return ""
	}
	return green + bold
}

// QuestionPanelRows renders up to limit rows of the sticky questionnaire area.
// One-question questionnaires have no panel: their inline question and prompt
// keep the compact original layout.
func (c *InputController) QuestionPanelRows(width, limit int, unicode, color bool) []string {
	c.stateMu.RLock()
	panel := c.questionPanel
	c.stateMu.RUnlock()
	if panel == nil || limit <= 0 {
		return nil
	}
	width = max(1, width)
	total := len(panel.questions)
	answered := 0
	for _, answer := range panel.answers {
		if answer != "" {
			answered++
		}
	}
	reviewing := panel.reviewing()
	header := ""
	if reviewing {
		header = fmt.Sprintf("Review %d/%d | Submit: [Y/n] | Revise: /1../%d or /back | Ctrl+C: cancel", total, total, total)
	} else {
		header = fmt.Sprintf("Question %d/%d | %d/%d answered | /back /next /1../%d | /done: submit | Ctrl+C: cancel",
			panel.index+1, total, answered, total, total)
	}
	header = truncateDiffLine(header, width, unicode)
	accent := cyan
	if reviewing {
		accent = green
	}
	if color {
		header = accent + bold + header + reset
	}
	rows := []string{header}
	if limit < 2 {
		return rows
	}
	// Keep the question itself pinned as well: paging through older output must
	// not hide what is being answered.
	questionRow := "Final step: confirm [Y/n] to submit all answers, or revise a question."
	if !reviewing {
		text := strings.Join(strings.Fields(panel.questions[panel.index].Text), " ")
		questionRow = fmt.Sprintf("Q%d: %s", panel.index+1, sanitizeDiffLine(text, "<ESC>"))
		if limit < 3 && panel.index < len(panel.answers) && panel.answers[panel.index] != "" {
			questionRow += " | Answer: " + panel.answers[panel.index] + " (Enter keeps)"
		}
	}
	questionRow = truncateDiffLine(questionRow, width, unicode)
	if color {
		questionRow = accent + questionRow + reset
	}
	rows = append(rows, questionRow)
	if limit < 3 {
		return rows
	}

	var progress strings.Builder
	for i := range panel.questions {
		if i > 0 {
			progress.WriteByte(' ')
		}
		marker := interfaceGlyph(unicode, "○", "o")
		if i < len(panel.answers) && panel.answers[i] != "" {
			marker = interfaceGlyph(unicode, "✓", "+")
		}
		if i == panel.index {
			marker = interfaceGlyph(unicode, "●", "*")
		}
		fmt.Fprintf(&progress, "%d%s", i+1, marker)
	}
	detail := ""
	switch {
	case reviewing:
		detail = " | " + interfaceGlyph(unicode, "●", "*") + " current, " +
			interfaceGlyph(unicode, "✓", "+") + " answered, " +
			interfaceGlyph(unicode, "○", "o") + " unanswered"
	case panel.index < len(panel.answers) && panel.answers[panel.index] != "":
		detail = " | Answer: " + panel.answers[panel.index] + " (Enter keeps it)"
	default:
		detail = " | No answer yet"
	}
	row := truncateDiffLine("Answers "+progress.String()+detail, width, unicode)
	if color {
		row = dim + row + reset
	}
	return append(rows, row)
}

// SetQuestionPanel publishes questionnaire state for the sticky area.
func (c *InputController) SetQuestionPanel(index int, questions []question.Question, answers []string) {
	c.stateMu.Lock()
	c.questionPanel = &questionPanel{questions: questions, answers: answers, index: index}
	c.stateMu.Unlock()
}

// displayQuestionAnswers keeps secrets and control characters out of the
// sticky area and the review summary without changing the raw answers sent
// back to the agent.
func (c *InputController) displayQuestionAnswers(answers []string) []string {
	displayed := make([]string, len(answers))
	for i, answer := range answers {
		displayed[i] = c.displayQuestionAnswer(answer)
	}
	return displayed
}

func (c *InputController) displayQuestionAnswer(answer string) string {
	var policy *redaction.Policy
	if host := c.currentHost(); host != nil {
		policy = host.Redaction()
	}
	text := sanitizeDiffLine(policy.Text(redaction.Terminal, answer), "<ESC>")
	return strings.Join(strings.Fields(text), " ")
}

// QuestionNavKey turns Alt+Left/Right into questionnaire navigation.
// It submits the uncommitted answer line so the questionnaire loop can move to
// the previous or next question; the submitted text is discarded before answer
// handling. Injection is asynchronous, so a full input buffer cannot block
// the line editor that called this key handler.
func (c *InputController) QuestionNavKey(key rune) bool {
	if c.input == nil {
		return false
	}
	c.stateMu.Lock()
	if !c.questionnaireActive || c.questionPanel == nil {
		c.stateMu.Unlock()
		return false
	}
	switch key {
	case lineedit.KeyAltLeft:
		c.questionNav = -1
	case lineedit.KeyAltRight:
		c.questionNav = 1
	default:
		c.stateMu.Unlock()
		return false
	}
	c.stateMu.Unlock()
	c.input.inject([]byte("\r"))
	return true
}

// TakeQuestionNav consumes a pending Alt+Left/Right navigation request.
func (c *InputController) TakeQuestionNav() int {
	c.stateMu.Lock()
	direction := c.questionNav
	c.questionNav = 0
	c.stateMu.Unlock()
	return direction
}
