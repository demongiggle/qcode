package session

import "qcode/internal/prompt"

// AgentSettings edits the settings of the idle agent selected by the runtime.
// It is valid only during the settings callback.
type AgentSettings interface {
	SetModel(model, thinking string, contextCapacity int) error
	SetSkills([]prompt.SkillSummary, map[string]string)
}
