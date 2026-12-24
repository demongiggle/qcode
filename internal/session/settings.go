package session

import (
	"context"

	"qcode/internal/prompt"
)

// AgentSettings edits the settings of the idle agent selected by the runtime.
// It is valid only during the settings callback.
type AgentSettings interface {
	SetModel(model, thinking string, contextCapacity int) error
	SetSkills([]prompt.SkillSummary, map[string]string)
}

// DirectorySettings is optional. Discovery and approval happen before taking
// the idle-agent settings lock. Run the returned commit, remove and clear
// operations inside ApplySettings.
type DirectorySettings interface {
	WorkingDirectories() (active string, paths []string)
	ExpandWorkingDirectories(pattern string) ([]string, error)
	PrepareDirectoryAddition(context.Context, []string, func(context.Context, string, string) (string, bool, error)) (func() error, error)
	RemoveWorkingDirectories(numbers ...int) error
	ClearWorkingDirectories() error
}
