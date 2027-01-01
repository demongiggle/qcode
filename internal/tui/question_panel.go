package tui

import (
	"fmt"
	"strings"

	"qcode/internal/question"
	"qcode/internal/redaction"
	"qcode/internal/session"
)

// QuestionnaireActive reports whether an inline questionnaire currently owns
// the composer.
func (c *InputController) QuestionnaireActive() bool {
	c.stateMu.RLock()
	active := c.questionnaireActive
	c.stateMu.RUnlock()
	return active
}

// displayQuestionAnswers keeps secrets and control characters out of the
// panel and the review summary without changing the raw answers sent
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

func newQuestionPanel(items []question.Question, answers []string, index, previousChoice int, prompt, feedback string, deferable bool, decisionKind session.InteractionKind, viewHint string) *temporaryPanel {
	total := len(items)
	answered := 0
	for _, a := range answers {
		if a != "" {
			answered++
		}
	}
	p := &temporaryPanel{mode: textPanel, prompt: prompt, feedback: feedback, follow: true, navigable: total > 1}
	p.title = fmt.Sprintf("Question %d/%d | %d/%d answered", index+1, total, answered, total)
	p.hints = "Enter Confirm"
	if total > 1 {
		p.hints += "   Alt+Left/Right   /back /next /done"
	}
	if index == total {
		p.mode = reviewPanel
		p.title = fmt.Sprintf("Review your answers | %d/%d answered", answered, total)
		p.hints = fmt.Sprintf("Enter Submit   n Revise   /1../%d Jump   /back", total)
		var b strings.Builder
		for i, item := range items {
			a := answers[i]
			if a == "" {
				a = "(unanswered)"
			}
			fmt.Fprintf(&b, "%d) %s: %s\n", i+1, strings.Join(strings.Fields(item.Text), " "), a)
		}
		p.body = strings.TrimSuffix(b.String(), "\n")
	} else {
		item := items[index]
		p.body = item.Text
		if answers[index] != "" {
			p.body += "\nCurrent answer: " + answers[index]
		}
		if len(item.Options) > 0 {
			p.mode = choicePanel
			p.choices = item.Options
			p.descriptions = item.OptionDescriptions
			p.custom = item.AllowCustom
			if p.custom {
				p.choices = append(append([]string(nil), item.Options...), "Other - type your own answer")
			}
			// The plan decision defaults to its first option, Start
			// implementation, so Enter starts work. The skill draft
			// decision keeps the safe Stay default instead. Generic
			// questions also start at the first option.
			if decisionKind == session.InteractionSkillPlanDecision {
				p.selected = len(item.Options) - 1
			}
			if answers[index] != "" {
				p.selected = len(p.choices) - 1
				if p.custom {
					p.mode = textPanel
				}
				if previousChoice >= 0 {
					p.selected = previousChoice
					p.mode = choicePanel
				}
			}
		}
	}
	if viewHint != "" {
		p.canViewArtifact = true
		p.hints += "   v " + viewHint
	}
	if deferable {
		p.hints += "   Esc Defer"
	}
	p.hints += "   Ctrl+C Cancel"
	return p
}
