package agent

import "strings"

type directorySelection interface {
	RegisteredDirectories() []string
	IncludesChangedFile(string) bool
}

// Only deliberate registrations affect sharing. Visiting another cwd does
// not change what other agents see. Caller holds the manager lock.
func (m *AgentManager) helperOnlyDirsLocked(id string) []string {
	main, helper := m.sessions["main"], m.sessions[id]
	if id == "main" || main == nil || helper == nil {
		return nil
	}
	parent, ok := main.runner.directorySettings().(directorySelection)
	other, hasDirs := helper.runner.directorySettings().(directorySelection)
	if !ok || !hasDirs {
		return nil
	}
	var extra []string
	for _, dir := range other.RegisteredDirectories() {
		if !parent.IncludesChangedFile(dir) {
			extra = append(extra, dir)
		}
	}
	return extra
}

// Keep full summaries in the UI. Only send coordination metadata for
// helpers whose work includes folders outside main's selection.
func (m *AgentManager) modelRoster() []AgentSummary {
	m.mu.RLock()
	defer m.mu.RUnlock()
	list := m.summaries()
	for i, s := range list {
		if len(m.helperOnlyDirsLocked(s.ID)) != 0 {
			list[i] = AgentSummary{ID: s.ID, Name: s.Name, Provider: s.Provider, Model: s.Model, Status: s.Status, QueueDepth: s.QueueDepth}
		}
	}
	return list
}

func sharedReply(response string, extra []string) string {
	for _, dir := range extra {
		response = strings.ReplaceAll(response, dir, "[private directory]")
	}
	return response
}
