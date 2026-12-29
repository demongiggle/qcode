package tui

import (
	"context"
	"encoding/json"
	"errors"

	"qcode/internal/question"
	"qcode/internal/session"
)

type modeDecisionRequest struct {
	version   uint64
	versioned bool
	agentID   string
	artifact  string
	kind      session.InteractionKind
	waiter    session.InteractionWaiter
}

var planDecisionOptions = []string{
	"Start implementation (same as /plan act)",
	"Select provider/model/thinking and start implementation",
	"Stay in Plan mode",
}

const (
	planDecisionImplement          = "implement"
	planDecisionImplementWithModel = "implement_with_model"
	planDecisionStay               = "stay"
)

// planDecisionFromAnswer maps a questionnaire answer to its stable decision
// value. The first option starts implementation with the current backend, the
// second switches provider/model/thinking first, and anything else stays.
func planDecisionFromAnswer(answer string, options []string) string {
	if len(options) >= 3 {
		switch answer {
		case options[0]:
			return planDecisionImplement
		case options[1]:
			return planDecisionImplementWithModel
		default:
			return planDecisionStay
		}
	}
	if len(options) > 0 && answer == options[0] {
		return planDecisionImplement
	}
	return planDecisionStay
}

var skillPlanDecisionOptions = []string{
	"Create skill (same as /skillplan create)",
	"Stay in Skill Plan mode",
}

// QueueModeDecision records a completed plan or skill draft for the UI
// goroutine to present. The event watcher must not read from the terminal.
func (c *InputController) QueueModeDecision(id string) {
	host := c.currentHost()
	if host == nil {
		return
	}
	manager := host.Manager()
	if manager == nil {
		return
	}
	value, ok := manager.Runner(id)
	if !ok {
		return
	}

	var request *modeDecisionRequest
	if controller, ok := value.(planController); ok && controller.PlanMode() {
		reader, ok := value.(interface{ TakePlanDecision() (string, bool) })
		if !ok {
			return
		}
		var plan string
		var ready bool
		var version uint64
		versionedReader, versioned := value.(modeDecisionVersionReader)
		if versioned {
			plan, version, ready = versionedReader.TakeModeDecision(session.InteractionPlanDecision)
		} else {
			plan, ready = reader.TakePlanDecision()
		}
		if !ready {
			return
		}
		request = &modeDecisionRequest{version: version, versioned: versioned, agentID: id, artifact: plan, kind: session.InteractionPlanDecision}
	} else if controller, ok := value.(skillPlanController); ok && controller.SkillPlanMode() {
		reader, ok := value.(interface{ TakeSkillPlanDecision() (string, bool) })
		if !ok {
			return
		}
		var draft string
		var ready bool
		var version uint64
		versionedReader, versioned := value.(modeDecisionVersionReader)
		if versioned {
			draft, version, ready = versionedReader.TakeModeDecision(session.InteractionSkillPlanDecision)
		} else {
			draft, ready = reader.TakeSkillPlanDecision()
		}
		if !ready {
			return
		}
		request = &modeDecisionRequest{version: version, versioned: versioned, agentID: id, artifact: draft, kind: session.InteractionSkillPlanDecision}
	}
	if request == nil {
		return
	}

	if broker, ok := manager.(interactionController); ok {
		payloadKey := "plan"
		if request.kind == session.InteractionSkillPlanDecision {
			payloadKey = "draft"
		}
		payload, _ := json.Marshal(map[string]string{payloadKey: request.artifact})
		waiter, err := broker.BeginInteraction(session.Interaction{AgentID: id, Kind: request.kind, Payload: payload})
		if err != nil {
			return
		}
		request.waiter = waiter
		host.SignalPresentation()
	}
	c.modeDecisionMu.Lock()
	c.modeDecisions = append(c.modeDecisions, request)
	c.modeDecisionMu.Unlock()
	host.SignalUIEvent()
	if host.ActiveAgentID() == id {
		c.interruptForQuestion()
	}
}

// HandlePendingModeDecision is called only by the UI goroutine, so all
// terminal reads remain serialized with the line editor.
func (c *InputController) HandlePendingModeDecision(ctx context.Context) {
	host := c.currentHost()
	if host == nil {
		return
	}
	activeID := host.ActiveAgentID()
	manager := host.Manager()
	if manager == nil {
		return
	}
	c.modeDecisionMu.Lock()
	var request *modeDecisionRequest
	for i, candidate := range c.modeDecisions {
		if candidate.agentID != activeID {
			continue
		}
		request = candidate
		c.modeDecisions = append(c.modeDecisions[:i], c.modeDecisions[i+1:]...)
		break
	}
	c.modeDecisionMu.Unlock()
	if request == nil {
		return
	}

	value, ok := manager.Runner(activeID)
	if !ok {
		return
	}
	if !modeDecisionCurrent(value, request) {
		return
	}
	var options []string
	var promptText, cancelMessage, action string
	switch request.kind {
	case session.InteractionPlanDecision:
		controller, ok := value.(planController)
		if !ok || !controller.PlanMode() {
			return
		}
		if artifact, exists := controller.LatestPlanText(); !exists || artifact != request.artifact {
			return
		}
		options = planDecisionOptions
		promptText = "The plan is ready. What would you like to do? Use /plan show after staying in Plan mode if you want to review it first."
		cancelMessage = "Plan decision cancelled; staying in Plan mode."
		action = "implement"
	case session.InteractionSkillPlanDecision:
		controller, ok := value.(skillPlanController)
		if !ok || !controller.SkillPlanMode() {
			return
		}
		if artifact, exists := controller.LatestSkillDraftText(); !exists || artifact != request.artifact {
			return
		}
		options = skillPlanDecisionOptions
		promptText = "The skill draft is ready. Create it now, or stay in Skill Plan mode to review it with /skillplan show or request refinements?"
		cancelMessage = "Skill draft decision cancelled; staying in Skill Plan mode."
		action = "create"
	default:
		return
	}

	questions := []question.Question{{Text: promptText, Options: options}}
	var decision string
	var err error
	if request.waiter == nil {
		var answers []string
		answers, _, err = c.runQuestions(ctx, questions, 0, nil, "Ctrl+C keeps the current mode active.", false, true)
		if len(answers) > 0 {
			if request.kind == session.InteractionPlanDecision {
				decision = planDecisionFromAnswer(answers[0], options)
			} else {
				decision = "stay"
				if answers[0] == options[0] {
					decision = action
				}
			}
		}
	} else {
		localCtx, cancelLocal := context.WithCancel(ctx)
		defer cancelLocal()
		brokerCtx, cancelBroker := context.WithCancel(ctx)
		defer cancelBroker()
		type localAnswer struct {
			answers []string
			err     error
		}
		localResult := make(chan localAnswer, 1)
		go func() {
			answers, _, err := c.runQuestions(localCtx, questions, 0, nil, "Ctrl+C keeps the current mode active.", false, true)
			localResult <- localAnswer{answers, err}
		}()
		type remoteAnswer struct {
			resolution session.Resolution
			err        error
		}
		remoteResult := make(chan remoteAnswer, 1)
		go func() {
			resolution, err := request.waiter.Wait(brokerCtx)
			remoteResult <- remoteAnswer{resolution, err}
		}()
		select {
		case local := <-localResult:
			err = local.err
			if len(local.answers) > 0 {
				if request.kind == session.InteractionPlanDecision {
					decision = planDecisionFromAnswer(local.answers[0], options)
				} else {
					decision = "stay"
					if local.answers[0] == options[0] {
						decision = action
					}
				}
				value, _ := json.Marshal(decision)
				if broker, ok := manager.(interactionController); ok {
					_ = broker.ResolveInteraction(session.Resolution{InteractionID: request.waiter.InteractionInfo().ID, Value: value, ResolvedBy: "local-tui"})
					host.SignalPresentation()
				}
				resolved := <-remoteResult
				err = resolved.err
				if resolved.err == nil {
					_ = json.Unmarshal(resolved.resolution.Value, &decision)
				}
			}
		case remote := <-remoteResult:
			cancelLocal()
			<-localResult
			err = remote.err
			if err == nil {
				err = json.Unmarshal(remote.resolution.Value, &decision)
			}
		}
	}
	if err != nil {
		if errors.Is(err, context.Canceled) && ctx.Err() == nil {
			host.PrintSystemMessage(dim + cancelMessage + reset)
		}
		return
	}
	if !modeDecisionCurrent(value, request) {
		return
	}
	if decision == "" {
		return
	}
	host.ExecuteModeDecision(ctx, request.kind, decision)
}

type modeDecisionVersionReader interface {
	TakeModeDecision(session.InteractionKind) (string, uint64, bool)
	ArtifactVersion() uint64
}

func modeDecisionCurrent(value any, request *modeDecisionRequest) bool {
	if !request.versioned {
		return true
	}
	reader, ok := value.(modeDecisionVersionReader)
	return ok && reader.ArtifactVersion() == request.version
}
