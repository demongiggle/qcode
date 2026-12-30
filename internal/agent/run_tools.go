package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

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
	nextSteer       *steerMessage
}

func (r *promptRun) executeTools(ctx context.Context, msg llm.Message) (toolTurn, error) {
	a := r.agent
	var turn toolTurn
	a.pendingImages = nil
	if batch, ok := r.localReadBatch(msg.ToolCalls); ok {
		return r.executeReadBatch(ctx, batch)
	}
	if result, ok := r.tryWriteBatch(ctx, msg.ToolCalls); ok {
		return result, ctx.Err()
	}
	planning := a.PlanMode() || a.SkillPlanMode()
	// A custom reply may need a separate explanation before a re-ask.
	deferPlanningAsk := r.clarificationPending && planning && strings.TrimSpace(msg.Content) != ""
	asked := false
	for _, call := range msg.ToolCalls {
		if turn.nextSteer == nil {
			turn.nextSteer = r.input.take(false)
		}
		if turn.nextSteer != nil {
			a.skipTool(call, "Skipped: user steering arrived before this action started.")
			continue
		}
		if err := ctx.Err(); err != nil {
			return turn, err
		}
		if asked {
			a.skipTool(call, "Action deferred until the questionnaire result has been processed.")
			a.publishContext()
			continue
		}
		if call.Name == "ask_questions" && (planning || a.InteractiveMode()) {
			asked = true
			if deferPlanningAsk {
				r.deferQuestionnaire(call)
				continue
			}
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

func (r *promptRun) deferQuestionnaire(call llm.ToolCall) {
	// Defer at most once per custom reply, even if the provider always includes
	// a preamble. Pair the skipped call in history without printing model instructions.
	r.clarificationPending = false
	r.agent.skipTool(call, "Questionnaire deferred. Answer the user's clarification before asking again.")
	r.agent.publishContext()
	r.recoveryInstruction = prompt.PlanningQuestionContinuation
}

func (r *promptRun) executeTool(ctx context.Context, call llm.ToolCall, turn *toolTurn) error {
	a := r.agent
	r.input.setToolCall(call.ID)
	fingerprint := a.WorkingDirectory() + "\x00" + toolFingerprint(call)
	r.identicalToolCalls[fingerprint]++
	if r.identicalToolCalls[fingerprint] >= maxIdenticalToolCalls {
		return fmt.Errorf("agent stopped after tool %q was requested unchanged %d times; arguments=%s", call.Name, r.identicalToolCalls[fingerprint], compactJSON(a.redaction.JSON(redaction.Terminal, call.Arguments)))
	}
	if r.identicalToolCalls[fingerprint] == maxIdenticalToolCalls-1 {
		r.recoveryInstruction = fmt.Sprintf(repeatedToolRecoveryTemplate, call.Name, r.identicalToolCalls[fingerprint])
	}
	activityDetails, activity, toolSpan := a.startToolActivity(call, false, false, 0)
	started := time.Now()
	execution, toolErr := r.invokeTool(ctx, call, fingerprint, turn)
	elapsed := time.Since(started)
	// Missing options have their own bounded retry budget. An identical
	// third attempt must reach the free-text fallback.
	if errors.Is(toolErr, errQuestionOptions) {
		delete(r.identicalToolCalls, fingerprint)
	}
	a.debug.tool(call, execution, toolErr)
	if toolErr == nil {
		execution = r.deduplicateSkillResult(call, execution)
	}
	a.endToolActivity(call, activityDetails, activity, toolSpan, execution, toolErr, elapsed)
	if err := ctx.Err(); err != nil {
		return err
	}
	if errors.Is(toolErr, context.Canceled) {
		return toolErr
	}
	r.finishTool(call, fingerprint, execution, toolErr, turn)
	return nil
}

func (r *promptRun) finishTool(call llm.ToolCall, fingerprint string, execution llm.ToolResult, toolErr error, turn *toolTurn) {
	a := r.agent
	if toolErr == nil && toolMayChangeWorkspace(call.Name) {
		currentCount := r.identicalToolCalls[fingerprint]
		r.identicalToolCalls = map[string]int{fingerprint: currentCount}
	}
	if renderer, ok := a.out.(diffWriter); ok && renderer.DiffEnabled() && execution.Diff != "" {
		a.progressTask.Suspend()
		renderer.WriteDiff(a.redaction.Text(redaction.Terminal, execution.Diff))
	}
	r.recordToolResult(call, execution, toolErr, turn)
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

// deduplicateSkillResult replaces a repeated skill load with a short note
// when the identical complete text already exists in the retained history
// (an earlier skill result, or the always-loaded system block). The check
// runs against the live message list, so compaction, restore, and file
// edits need no separate bookkeeping: a vanished or changed text simply
// fails the equality match and loads in full.
func (r *promptRun) deduplicateSkillResult(call llm.ToolCall, execution llm.ToolResult) llm.ToolResult {
	if call.Name != "skill" || execution.Output == "" {
		return execution
	}
	if !r.agent.skillTextInHistory(execution.Output) {
		return execution
	}
	name := "skill"
	var args struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(call.Arguments, &args) == nil && args.Name != "" {
		name = args.Name
	}
	execution.Output = fmt.Sprintf("Note: skill %q is already in this conversation with identical content. The full text above remains available. Qcode did not add another copy.", name)
	return execution
}

// skillTextInHistory reports whether text already exists verbatim in a
// retained system message, committed mid-conversation skill update, or skill
// tool result. Tool results and always-loaded blocks are stored trust-wrapped
// as JSON, so each entry is unwrapped and compared for equality. Equality is
// required: a substring match would fire when a shortened file is a prefix of
// the stored copy.
func (a *Agent) skillTextInHistory(text string) bool {
	for _, message := range a.messages {
		switch {
		case message.Role == "tool" && message.Name == "skill":
			if content, ok := unwrapTrustContent(message.Content); ok {
				if content == text {
					return true
				}
			} else if message.Content == text {
				return true
			}
		case message.Role == "system":
			if alwaysBlockContains(message.Content, text) {
				return true
			}
		}
	}
	for _, update := range a.skillContext.updates {
		if alwaysBlockContains(update.text, text) {
			return true
		}
	}
	return false
}

func alwaysBlockContains(container, text string) bool {
	envelopes := trustEnvelopeContents(container, "workspace_skill_always")
	if len(envelopes) == 0 {
		return container == text
	}
	// Older envelopes may contain several bodies, but their separator
	// is valid Markdown. Reload when a complete match cannot be proved.
	for _, content := range envelopes {
		if content == text {
			return true
		}
	}
	return false
}

// unwrapTrustContent returns the content field of a trust-wrapped tool
// result. It reports false for content without a wrapped content field.
func unwrapTrustContent(content string) (string, bool) {
	var wrapped struct {
		Content *string `json:"content"`
	}
	if json.Unmarshal([]byte(content), &wrapped) != nil || wrapped.Content == nil {
		return "", false
	}
	return *wrapped.Content, true
}

// trustEnvelopeContents returns the content fields of all trust envelopes with
// the given origin in content. System messages and skill-update deltas may
// carry explanatory text before/between envelopes.
func trustEnvelopeContents(content, origin string) []string {
	prefix := `{"origin":"` + origin + `"`
	var results []string
	rest := content
	for {
		idx := strings.Index(rest, prefix)
		if idx < 0 {
			return results
		}
		rest = rest[idx:]
		dec := json.NewDecoder(strings.NewReader(rest))
		var wrapped struct {
			Origin  string  `json:"origin"`
			Content *string `json:"content"`
		}
		if dec.Decode(&wrapped) == nil && wrapped.Origin == origin && wrapped.Content != nil {
			results = append(results, *wrapped.Content)
			offset := int(dec.InputOffset())
			if offset > 0 && offset <= len(rest) {
				rest = rest[offset:]
				continue
			}
		}
		rest = rest[len(prefix):]
	}
}

func (a *Agent) startToolActivity(call llm.ToolCall, parallel, lastSubAction bool, duration time.Duration) (trace.Activity, *trace.ActivitySpan, *trace.Span) {
	displayCall := call
	displayCall.Arguments = a.trace.RedactArguments(call.Arguments)
	activityDetails := toolActivityWithContext(displayCall, parallel, a.toolDisplayName(call.Name), a.activityScope())
	activityDetails.LastSubAction = lastSubAction
	activityDetails.Duration = duration
	a.progressTask.Suspend()
	activity := a.trace.StartActivity(activityDetails)
	toolSpan := a.trace.Start("tool", call.Name, map[string]any{"arguments": compactJSON(displayCall.Arguments)})
	return activityDetails, activity, toolSpan
}

func toolResultText(execution llm.ToolResult, toolErr error) string {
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
	return result
}

func toolResultMessage(call llm.ToolCall, result string) llm.Message {
	return llm.Message{Role: "tool", Content: trust.Wrap(call.Name, result), Origin: call.Name, Untrusted: true, Name: call.Name, ToolCallID: call.ID}
}

func (r *promptRun) recordToolResult(call llm.ToolCall, execution llm.ToolResult, toolErr error, turn *toolTurn) {
	a := r.agent
	result := toolResultText(execution, toolErr)
	if trust.Suspicious(result) {
		r.warnInjection("tool:"+call.Name, result)
	}
	a.messages = append(a.messages, toolResultMessage(call, result))
	if toolErr == nil && execution.UserAnswer != "" {
		turn.userAnswer = execution.UserAnswer
		r.clarificationPending = execution.CustomUserAnswer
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

func (a *Agent) endToolActivity(call llm.ToolCall, activityDetails trace.Activity, activity *trace.ActivitySpan, toolSpan *trace.Span, execution llm.ToolResult, toolErr error, duration time.Duration) {
	toolSpan.End(toolErr)
	displayCall := call
	displayCall.Arguments = a.trace.RedactArguments(call.Arguments)
	if compact := completeToolActivity(activityDetails, displayCall, execution, toolErr, duration); compact != "" {
		activity.SetCompactCompleted(compact)
	}
	if trust.Suspicious(execution.Output) {
		activity.EndWithUntrustedOutput(toolErr, execution.Output)
	} else {
		activity.EndWithOutput(toolErr, execution.Output)
	}
	summary := activityDetails.Completed
	if activityDetails.Action == "ask_questions" && toolErr != nil {
		summary = "Questionnaire not completed"
	}
	a.recordActivity(session.WorkActivity{Action: activityDetails.Action, Summary: summary, Success: toolErr == nil})
}

func (a *Agent) skipTool(call llm.ToolCall, reason string) {
	a.debug.record("tool_skipped", map[string]any{"call": debugCall(call), "reason": reason}, nil)
	a.messages = append(a.messages, llm.Message{Role: "tool", Name: call.Name, ToolCallID: call.ID, Content: reason})
}
