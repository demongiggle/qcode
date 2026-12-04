package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"qcode/internal/llm"
	"qcode/internal/prompt"
	"qcode/internal/redaction"
	"qcode/internal/session"
	"qcode/internal/trace"
	"qcode/internal/trust"
)

type toolTurn struct {
	endTurn         bool
	endTurnResponse string
	userAnswer      string
	nextSteer       *session.SteeringInput
}

func (r *promptRun) executeTools(ctx context.Context, msg llm.Message) (toolTurn, error) {
	a := r.agent
	var turn toolTurn
	a.pendingImages = nil
	// In planning flows a clarification answer and its re-ask must use
	// separate turns. If the model returns both visible text and a
	// questionnaire in one turn after a reply, the questionnaire would
	// pop up immediately (e.g. a "let me answer, then re-confirm" teaser
	// followed at once by the unanswered question) before the user has
	// read the real answer. Defer the questionnaire so the text is shown
	// first and the re-ask happens on the next turn.
	deferPlanningAsk := r.planningQuestionsActive && (a.PlanMode() || a.SkillPlanMode()) && strings.TrimSpace(msg.Content) != ""
	for _, call := range msg.ToolCalls {
		if turn.nextSteer == nil {
			turn.nextSteer = r.input.take(false)
		}
		if turn.nextSteer != nil {
			a.messages = append(a.messages, llm.Message{Role: "tool", Content: "Skipped: user steering arrived before this action started.", Name: call.Name, ToolCallID: call.ID})
			continue
		}
		if err := ctx.Err(); err != nil {
			return turn, err
		}
		if deferPlanningAsk && call.Name == "ask_questions" {
			if err := r.deferQuestionnaire(ctx, call); err != nil {
				return turn, err
			}
			continue
		}
		if err := r.executeTool(ctx, call, &turn); err != nil {
			return turn, err
		}
	}
	if a.appendPendingImages() {
		a.publishContext()
	}
	if turn.userAnswer != "" {
		a.messages = append(a.messages, llm.Message{Role: "user", Content: turn.userAnswer})
		// A new reply changes the context even if the model needs to ask
		// the same question again after explaining its choices.
		r.identicalToolCalls = map[string]int{}
		if a.PlanMode() || a.SkillPlanMode() {
			r.planningQuestionsActive = true
		}
		a.publishContext()
	}
	if turn.nextSteer == nil {
		turn.nextSteer = r.input.take(false)
	}
	return turn, nil
}

func (r *promptRun) deferQuestionnaire(ctx context.Context, call llm.ToolCall) error {
	a := r.agent
	activityDetails, activity, toolSpan := a.startToolActivity(call)
	toolErr := errors.New("Questionnaire deferred: explanation text was returned in the same turn. The visible text is shown first; re-ask any unresolved decision on the next turn with ask_questions and no accompanying text")
	toolSpan.End(toolErr)
	activity.EndWithOutput(toolErr, "")
	a.recordActivity(session.WorkActivity{Action: activityDetails.Action, Summary: activityDetails.Completed, Success: false})
	if err := ctx.Err(); err != nil {
		return err
	}
	a.messages = append(a.messages, llm.Message{Role: "tool", Content: "ERROR: " + toolErr.Error(), Name: call.Name, ToolCallID: call.ID})
	a.publishContext()
	r.input.setToolCall("")
	r.recoveryInstruction = prompt.PlanningQuestionContinuation + "\n\nReturn the full answer as text-only first; call ask_questions again only on the next turn."
	return nil
}

func (r *promptRun) executeTool(ctx context.Context, call llm.ToolCall, turn *toolTurn) error {
	a := r.agent
	task := a.progressTask
	r.input.setToolCall(call.ID)
	fingerprint := a.WorkingDirectory() + "\x00" + toolFingerprint(call)
	r.identicalToolCalls[fingerprint]++
	if r.identicalToolCalls[fingerprint] >= maxIdenticalToolCalls {
		return fmt.Errorf("agent stopped after tool %q was requested unchanged %d times; arguments=%s", call.Name, r.identicalToolCalls[fingerprint], compactJSON(a.redaction.JSON(redaction.Terminal, call.Arguments)))
	}
	if r.identicalToolCalls[fingerprint] == maxIdenticalToolCalls-1 {
		r.recoveryInstruction = fmt.Sprintf(repeatedToolRecoveryTemplate, call.Name, r.identicalToolCalls[fingerprint])
	}
	activityDetails, activity, toolSpan := a.startToolActivity(call)
	execution, toolErr := r.invokeTool(ctx, call, fingerprint, turn)
	toolSpan.End(toolErr)
	if trust.Suspicious(execution.Output) {
		activity.EndWithUntrustedOutput(toolErr, execution.Output)
	} else {
		activity.EndWithOutput(toolErr, execution.Output)
	}
	a.recordActivity(session.WorkActivity{Action: activityDetails.Action, Summary: activityDetails.Completed, Success: toolErr == nil})
	if err := ctx.Err(); err != nil {
		return err
	}
	if errors.Is(toolErr, context.Canceled) {
		return toolErr
	}
	if toolErr == nil && toolMayChangeWorkspace(call.Name) {
		currentCount := r.identicalToolCalls[fingerprint]
		r.identicalToolCalls = map[string]int{fingerprint: currentCount}
	}
	if renderer, ok := a.out.(diffWriter); ok && renderer.DiffEnabled() && execution.Diff != "" {
		task.Suspend()
		renderer.WriteDiff(a.redaction.Text(redaction.Terminal, execution.Diff))
	}
	r.recordToolResult(call, execution, toolErr, turn)
	return nil
}

func (r *promptRun) invokeTool(ctx context.Context, call llm.ToolCall, fingerprint string, turn *toolTurn) (llm.ToolResult, error) {
	a := r.agent
	if turn.userAnswer != "" {
		return llm.ToolResult{}, errors.New("tool deferred until after the user answer is processed")
	}
	if r.injectionSeen && !r.injectionApprovedForRun && requiresInjectionApproval(call.Name) {
		if r.deniedCalls[fingerprint] || a.deniedFingerprint(fingerprint) {
			return llm.ToolResult{}, errors.New("action remains denied after a prompt-injection warning")
		}
		approved, err := a.approveInjectionAction(ctx, call)
		if err != nil {
			if !errors.Is(err, session.ErrInteractionWithdrawn) {
				r.deniedCalls[fingerprint] = true
				a.denyFingerprint(fingerprint)
			}
			return llm.ToolResult{}, err
		}
		r.injectionApprovedForRun = approved
	}
	if turn.nextSteer = r.input.take(false); turn.nextSteer != nil {
		return llm.ToolResult{}, errors.New("Skipped: user steering arrived before this action started")
	}
	return a.executeDetailed(ctx, call)
}

func (a *Agent) startToolActivity(call llm.ToolCall) (trace.Activity, *trace.ActivitySpan, *trace.Span) {
	displayCall := call
	displayCall.Arguments = a.trace.RedactArguments(call.Arguments)
	activityDetails := toolActivity(displayCall)
	a.progressTask.Suspend()
	activity := a.trace.StartActivity(activityDetails)
	toolSpan := a.trace.Start("tool", call.Name, map[string]any{"arguments": compactJSON(displayCall.Arguments)})
	return activityDetails, activity, toolSpan
}

func (r *promptRun) recordToolResult(call llm.ToolCall, execution llm.ToolResult, toolErr error, turn *toolTurn) {
	a := r.agent
	result := execution.Output
	if toolErr != nil {
		if result != "" {
			result += "\n"
		}
		if errors.Is(toolErr, session.ErrInteractionWithdrawn) {
			result += "Skipped: unanswered interaction withdrawn by user steering."
		} else {
			result += "ERROR: " + toolErr.Error()
		}
	}
	if trust.Suspicious(result) {
		r.warnInjection("tool:"+call.Name, result)
	}
	a.messages = append(a.messages, llm.Message{Role: "tool", Content: trust.Wrap(call.Name, result), Origin: call.Name, Untrusted: true, Name: call.Name, ToolCallID: call.ID})
	if toolErr == nil && execution.UserAnswer != "" {
		turn.userAnswer = execution.UserAnswer
	}
	if toolErr == nil && execution.EndTurn {
		turn.endTurn = true
		turn.endTurnResponse = execution.Output
	}
	if len(execution.Images) > 0 {
		a.pendingImages = append(a.pendingImages, execution.Images...)
	}
	a.publishContext()
	r.input.setToolCall("")
}
