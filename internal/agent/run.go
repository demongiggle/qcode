package agent

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"qcode/internal/llm"
	"qcode/internal/prompt"
	"qcode/internal/transcript"
	"qcode/internal/trust"
)

// promptRun holds state shared by model turns for one user request.
type promptRun struct {
	agent                   *Agent
	input                   *taskInput
	identicalToolCalls      map[string]int
	deniedCalls             map[string]bool
	injectionSeen           bool
	injectionApprovedForRun bool
	recoveryInstruction     string
	planningQuestionsActive bool
	clarificationPending    bool
	retriedProseQuestion    bool
	replanning              []*steerMessage
}

func (a *Agent) runWithInput(ctx context.Context, userText string, input *taskInput) error {
	a.applyRequestedAutoreview()
	stopProgress := a.trackProgress("")
	defer stopProgress()
	var images []llm.Image
	if input != nil && input.request != nil {
		images = input.request.images
		input.request.images = nil
	}
	if validator, ok := a.provider.(llm.ModelValidator); ok {
		if err := validator.ValidateModel(a.model); err != nil {
			return err
		}
	}
	a.beginPrompt(userText, images)
	defer func() { a.taskContext = "" }()
	defer func() {
		a.currentStep.Store(0)
		a.publishContext()
	}()
	r := promptRun{
		agent:              a,
		input:              input,
		identicalToolCalls: make(map[string]int),
		deniedCalls:        make(map[string]bool),
	}
	r.scanPrompt()
	return r.runTurns(ctx)
}

func (a *Agent) beginPrompt(userText string, images []llm.Image) {
	if contextual, ok := a.tools.(interface{ TaskContext(string) string }); ok {
		nextContext := contextual.TaskContext(userText)
		if nextContext != a.taskContext {
			a.contextUsage = nil // Previous provider usage excludes the new history excerpts.
			a.invalidatePreparedCache()
		}
		a.taskContext = nextContext
	}

	a.currentStep.Store(0)
	a.resetQuestions()
	if a.repairInterruptedCalls() && len(a.skillContext.updates) > 0 {
		a.system = a.modeSystem()
		if len(a.messages) > 0 && a.messages[0].Role == "system" {
			a.messages[0].Content = a.system
		}
		a.skillContext.reset(a.activeSkillPromptSection())
	}
	// Per-prompt todo lifecycle: a finished checklist from the previous
	// request is cleared here so the new request starts fresh and may reuse
	// item ids. Incomplete lists are kept for continuation.
	a.clearCompletedTodo()
	a.setLastResponse("")

	// Pre-send prepared-estimate compaction (below) covers the pre-request
	// threshold check, including the new user text and ephemeral context.
	a.messages = append(a.messages, llm.Message{Role: "user", Content: userText, Images: images})
	a.publishContext()
}

func (r *promptRun) warnInjection(source, content string) {
	a := r.agent
	if !a.noteSuspicious(source, content) {
		return
	}
	if r.injectionSeen {
		return
	}
	r.injectionSeen = true
	message := fmt.Sprintf("[!] POSSIBLE PROMPT INJECTION in %s: Untrusted content contains an instruction-like request. qcode is treating it as data. Further tool actions that can access data or cause side effects require your approval.", source)
	if transcript.Grouped(a.out) {
		transcript.PrintNotice(a.out, message)
	} else {
		fmt.Fprint(a.out, "\n"+message+"\n\n")
	}
}

func historySource(message llm.Message) string {
	if message.Origin != "" {
		return "history " + message.Origin
	}
	if message.Name != "" {
		return "history tool:" + message.Name
	}
	if message.Role != "" {
		return "history " + message.Role
	}
	return "history"
}

func (r *promptRun) scanPrompt() {
	a := r.agent
	for _, message := range a.messages[1 : len(a.messages)-1] {
		if message.Untrusted && trust.Suspicious(message.Content) {
			r.warnInjection(historySource(message), message.Content)
		}
	}
	if trust.Suspicious(a.taskContext) {
		r.warnInjection("task context", a.taskContext)
	}
	sel := a.skillSelection()
	for _, skill := range sel.summaries {
		if trust.Suspicious(skill.Name + " " + skill.Description) {
			r.warnInjection("skill:"+skill.Name, skill.Name+" "+skill.Description)
		}
		if skill.AlwaysLoad {
			if body := sel.bodies[skill.Name]; body != "" && trust.Suspicious(body) {
				r.warnInjection("skill:"+skill.Name, body)
			}
		}
	}
}

func (r *promptRun) applySteer(item *steerMessage) {
	a := r.agent
	a.messages = append(a.messages, llm.Message{Role: "user", Content: item.Text, Images: item.Images})
	a.clearSteeredArtifacts()
	a.resetQuestions()
	r.identicalToolCalls = map[string]int{}
	r.recoveryInstruction = ""
	r.planningQuestionsActive = false
	r.clarificationPending = false
	r.retriedProseQuestion = false
	if contextual, ok := a.tools.(interface{ TaskContext(string) string }); ok {
		a.taskContext = contextual.TaskContext(item.Text)
	}
	a.contextUsage = nil
	a.invalidatePreparedCache()
	r.replanning = append(r.replanning, item)
	a.publishContext()
}

func (r *promptRun) runTurns(ctx context.Context) error {
	a := r.agent
	for step := 0; step < a.MaxSteps(); step++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		a.currentStep.Store(int64(step + 1))
		// Inter-turn threshold checks run against the prepared estimate
		// below (which includes tool results and ephemeral context), so no
		// separate stale-meter compaction runs here.
		if item := r.input.take(false); item != nil {
			r.applySteer(item)
			step = 0
			a.currentStep.Store(1)
		}
		msg, err := r.modelTurn(ctx, step)
		if err != nil {
			return err
		}
		var final string
		if len(msg.ToolCalls) == 0 {
			if a.PlanMode() || a.SkillPlanMode() {
				r.clarificationPending = false
				if endsInPlanningQuestion(msg.Content) && a.planningQuestionRounds < maxPlanningQuestionRounds {
					if r.retriedProseQuestion {
						return fmt.Errorf("the model repeated a planning question without opening the questionnaire")
					}
					r.retriedProseQuestion = true
					r.recoveryInstruction = prompt.PlanningQuestionRetry
					continue
				}
				if r.planningQuestionsActive {
					r.recoveryInstruction = prompt.PlanningQuestionContinuation
					continue
				}
			}
			final = msg.Content
		} else {
			r.retriedProseQuestion = false
			turn, err := r.executeTools(ctx, msg)
			if err != nil {
				return err
			}
			if turn.nextSteer != nil {
				r.applySteer(turn.nextSteer)
				step = -1
				continue
			}
			if !turn.endTurn {
				continue
			}
			final = strings.TrimSpace(turn.endTurnResponse)
		}
		a.setLastResponse(final)
		a.autoCompactIfNeeded(ctx)
		if item := r.input.take(true); item != nil {
			r.applySteer(item)
			step = -1
			continue
		}
		return nil
	}
	return fmt.Errorf("Reached the maximum of %d model steps. You can say \"continue\" to keep working, or use /maxsteps <NUM> to increase the limit.", a.MaxSteps())
}

var planningChoiceLine = regexp.MustCompile(`^(?:[-*+] |(?:[0-9]+|[A-Za-z])[.)] )`)

// Check the closing question, including one followed by a list of choices.
// Questions quoted earlier in an informational answer should not reopen it.
func endsInPlanningQuestion(text string) bool {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimRight(strings.TrimSpace(lines[i]), "*_")
		if strings.HasSuffix(line, "?") || strings.HasSuffix(line, "？") || strings.HasSuffix(line, "؟") {
			return true
		}
		if line != "" && !planningChoiceLine.MatchString(line) {
			break
		}
	}
	return false
}

func (r *promptRun) prepareTurn(ctx context.Context) preparedRequest {
	a := r.agent
	// Prepared-request path (#79): resolve learning/requestContext once,
	// apply every request-only addition in order, capture tools once,
	// and estimate the exact Messages+Tools Complete will receive.
	// The recovery notice stays ephemeral: it helps the next model
	// turn without becoming durable history or disturbing
	// provider-specific assistant/tool pairing.
	pendingRecovery := r.recoveryInstruction
	prep := a.prepareNormalRequest(ctx, pendingRecovery)
	if trust.Suspicious(a.learningContext) {
		r.warnInjection("learning context", a.learningContext)
	}
	if trust.Suspicious(a.dynamicContext) {
		r.warnInjection("additional context", a.dynamicContext)
	}
	// Validate auto-compaction against the prepared estimate before
	// sending. Rebuild once when compaction rewrites history so the
	// request matches the compacted conversation; never loop and
	// never drop the pending one-shot recovery notice.
	if a.maybeAutoCompactForPrepared(ctx, prep.Estimate) {
		prep = a.prepareNormalRequest(ctx, pendingRecovery)
	}
	r.recoveryInstruction = ""
	a.publishContext()
	return prep
}

func (r *promptRun) modelTurn(ctx context.Context, step int) (llm.Message, error) {
	a := r.agent
	task := a.progressTask
	prep := r.prepareTurn(ctx)
	span := a.trace.Start("llm", a.provider.Name(), map[string]any{"model": a.model, "step": step + 1})
	if lifecycle, ok := a.out.(responseLifecycle); ok {
		lifecycle.BeginResponse()
	}
	for _, item := range r.replanning {
		r.input.delivered(item.ID)
	}
	r.replanning = nil
	output := a.newStreamOutput(ctx, task, span)
	a.reportProgress("Waiting for model response")
	task.Resume()
	response, err := a.completeWithRunUsage(ctx, prep.Request, output.handleEvent)
	output.finish()
	if err == nil {
		a.recordResponsesResult(response)
	} else {
		// Partial accounting survives, but a truncated/failed id must
		// never become the diagnostics/continuation baseline: the doc
		// requires a recent completed response.
		a.recordUsageDetail(response.Usage, err, response.ComparisonStatus, response.CacheDiagnostics)
	}
	span.End(err)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return llm.Message{}, ctxErr
	}
	if err != nil {
		return llm.Message{}, err
	}
	for index := range response.Message.ToolCalls {
		if response.Message.ToolCalls[index].ID == "" {
			response.Message.ToolCalls[index].ID = fmt.Sprintf("call_%d_%d", step+1, index+1)
		}
	}
	a.chatGPTContext = prep.chatGPTContext
	a.skillContext = prep.skillContext
	a.messages = append(a.messages, response.Message)
	a.contextUsage = response.Usage
	a.contextMessages = len(a.messages)
	a.updateCalibration(prep, response.Usage)
	a.RefreshContext(ctx)
	return response.Message, nil
}
