package tui

import "qcode/internal/settings"

type providerPreferenceWriter interface {
	PersistProvider(provider, model, thinking string) error
}

// RuntimePreferenceWriters supplies independent writers for terminal settings.
// A nil writer leaves that preference available for the current process.
type RuntimePreferenceWriters struct {
	Parallel interface{ PersistParallel(int) error }
	Model    interface {
		providerPreferenceWriter
		PersistModel(provider, model, thinking string) error
		PersistMaxSteps(maxSteps int) error
	}
	Autoreview interface {
		PersistAutoreview(enabled bool) error
		PersistAutoreviewModel(provider, model string) error
		PersistAutoreviewRuns(runs int) error
	}
	Display interface {
		PersistStatuslineHidden(hidden []string) error
		PersistTheme(id string) error
	}
	Interactive interface {
		PersistInteractive(enabled bool) error
	}
	Skills interface {
		PersistSelectedSkills(selected, always []string) error
		PersistWorkspaceSelectedSkills(workspace string, selected, always, localSelected, localAlways []string) error
	}
	AllowedModels interface {
		PersistAllowedAgentModels(entries []settings.AllowedAgentModel) error
	}
}

// SetRuntimePreferenceWriters enables persistence for interactive preferences.
func (u *UI) SetRuntimePreferenceWriters(writers RuntimePreferenceWriters) {
	u.view.mu.Lock()
	u.runtimePreferences = writers
	u.view.mu.Unlock()
}

func (u *UI) runtimePreferenceTarget() (RuntimePreferenceWriters, bool) {
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	// A UI without an agent manager is the legacy single/main-agent mode.
	main := u.manager == nil || u.activeAgent == "main"
	return u.runtimePreferences, main
}
