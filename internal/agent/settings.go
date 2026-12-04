package agent

import (
	"fmt"
	"io"
	"strings"

	"qcode/internal/llm"
	"qcode/internal/prompt"
	"qcode/internal/trace"
)

type InitialSettings struct {
	Thinking       string
	Skills         []prompt.SkillSummary
	AlwaysContents map[string]string
}

// NewConfigured initializes the model's thinking level and skill selection
// before the agent is registered with a manager.
func NewConfigured(provider llm.Provider, model string, toolset Toolset, logger *trace.Logger, out io.Writer, maxSteps int, system string, initial InitialSettings) (*Agent, error) {
	a := NewWithSystem(provider, model, toolset, logger, out, maxSteps, system)
	if len(initial.Skills) > 0 {
		a.setSkillsWithContents(initial.Skills, initial.AlwaysContents)
	}
	if initial.Thinking != "" {
		if err := a.setThinking(initial.Thinking); err != nil {
			return nil, err
		}
	}
	return a, nil
}

type settingsEditor struct{ agent *Agent }

func (s settingsEditor) SetModel(model, thinking string, contextCapacity int) error {
	a := s.agent
	if strings.TrimSpace(model) == "" || contextCapacity < 0 {
		return fmt.Errorf("invalid model settings")
	}
	thinking = strings.ToLower(strings.TrimSpace(thinking))
	capability := thinkingCapability(a.provider, model)
	if thinking != "" && (!capability.Adjustable || !thinkingLevelAllowed(capability, thinking)) {
		return fmt.Errorf("thinking level %q is not supported by model %q", thinking, model)
	}
	if a.model != model {
		a.contextWindow = 0
		a.contextOverride = 0
		a.contextUsage = nil
	}
	a.model, a.thinking = model, thinking
	if contextCapacity > 0 && a.contextOverride == 0 {
		a.contextWindow = contextCapacity
	}
	a.invalidatePreparedCache()
	a.publishContext()
	return nil
}

func (s settingsEditor) SetSkills(skills []prompt.SkillSummary, bodies map[string]string) {
	s.agent.setSkillsWithContents(skills, bodies)
}
