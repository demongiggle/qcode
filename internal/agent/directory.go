package agent

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"qcode/internal/session"
)

// Directory support is optional so providers and test toolsets need not
// implement filesystem capabilities just to satisfy Toolset.
type directoryTools interface {
	WorkingDirectory() string
	ValidateWorkingDirectory(context.Context, string) (string, error)
	ChangeWorkingDirectory(context.Context, string) (string, error)
}

func (a *Agent) WorkingDirectory() string {
	if tools, ok := a.tools.(interface{ WorkingDirectory() string }); ok {
		return tools.WorkingDirectory()
	}
	return ""
}

func (a *Agent) directorySettings() session.DirectorySettings {
	base := a.tools
	if managed, ok := base.(*managedToolset); ok {
		base = managed.base
	}
	settings, _ := base.(session.DirectorySettings)
	return settings
}

func (a *Agent) WorkingDirectories() (string, []string) {
	if settings := a.directorySettings(); settings != nil {
		return settings.WorkingDirectories()
	}
	if cwd := a.WorkingDirectory(); cwd != "" {
		return cwd, []string{cwd}
	}
	return "", nil
}

func (a *Agent) RegisteredDirectories() []string {
	base := a.tools
	if managed, ok := base.(*managedToolset); ok {
		base = managed.base
	}
	if reg, ok := base.(interface{ RegisteredDirectories() []string }); ok {
		return reg.RegisteredDirectories()
	}
	return nil
}

func (a *Agent) ExpandWorkingDirectories(pattern string) ([]string, error) {
	if settings := a.directorySettings(); settings != nil {
		return settings.ExpandWorkingDirectories(pattern)
	}
	return nil, fmt.Errorf("working directories are unavailable for this toolset")
}

func (a *Agent) PrepareDirectoryAddition(ctx context.Context, paths []string, approve func(context.Context, string, string) (string, bool, error)) (func() error, error) {
	settings := a.directorySettings()
	if settings == nil {
		return nil, fmt.Errorf("working directories are unavailable for this toolset")
	}
	commit, err := settings.PrepareDirectoryAddition(ctx, paths, approve)
	if err != nil {
		return nil, err
	}
	return func() error { return a.updateDirectories(commit) }, nil
}

func (a *Agent) RemoveWorkingDirectories(numbers ...int) error {
	if settings := a.directorySettings(); settings != nil {
		return a.updateDirectories(func() error { return settings.RemoveWorkingDirectories(numbers...) })
	}
	return fmt.Errorf("working directories are unavailable for this toolset")
}

func (a *Agent) ClearWorkingDirectories() error {
	if settings := a.directorySettings(); settings != nil {
		return a.updateDirectories(settings.ClearWorkingDirectories)
	}
	return fmt.Errorf("working directories are unavailable for this toolset")
}

// Collection edits leave cwd unchanged. Publish the checkpoint without
// calling directoryRecorder, which would reenter the manager's settings lock.
func (a *Agent) updateDirectories(change func() error) error {
	if err := change(); err != nil {
		return err
	}
	a.invalidateContextUsage()
	return nil
}

func directoryContext(cwd string, dirs []string, canAdd bool) string {
	if cwd == "" {
		return ""
	}
	registration := "\nTo register a folder, suggest /dirs add <path> in the terminal."
	if canAdd {
		registration = "\nWhen the user asks to include a folder in the working directories, call add_working_directory with its path. The user confirms locally."
	}
	registration += " Focus work on your own working directories. Keep private data and paths out of shared files and replies. To remove a folder, suggest /dirs remove <number>. Never copy, move, create, delete, or symlink files or folders to register or unregister them. change_directory only switches the active folder."
	if len(dirs) < 2 {
		return "\n\nCurrent agent working directory: " + strconv.Quote(cwd) + registration
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n\nWorking directories (%d):", len(dirs))
	for _, path := range dirs {
		b.WriteString("\n- ")
		b.WriteString(strconv.Quote(path))
		if path == cwd {
			b.WriteString(" (active)")
		}
	}
	b.WriteString("\n\nOmit path in search or list to cover all registered directories. Use . for only the active folder. Read, edit and write can target any registered directory directly using the returned paths.\nRelative paths and shell commands use the active directory.\nUse absolute paths or change_directory when appropriate.")
	b.WriteString(registration)
	return b.String()
}

func (a *Agent) directoryChanged() {
	// Invalidating the estimate also publishes the new tool-state checkpoint.
	a.invalidateContextUsage()
	if a.directoryRecorder != nil {
		a.directoryRecorder(a.WorkingDirectory())
	}
}

func (t *managedToolset) WorkingDirectory() string {
	if tools, ok := t.base.(interface{ WorkingDirectory() string }); ok {
		return tools.WorkingDirectory()
	}
	return ""
}

func (t *managedToolset) ValidateWorkingDirectory(ctx context.Context, path string) (string, error) {
	if tools, ok := t.base.(directoryTools); ok {
		return tools.ValidateWorkingDirectory(ctx, path)
	}
	return "", fmt.Errorf("working directories are unavailable for this toolset")
}

func (t *managedToolset) ChangeWorkingDirectory(ctx context.Context, path string) (string, error) {
	if tools, ok := t.base.(directoryTools); ok {
		return tools.ChangeWorkingDirectory(ctx, path)
	}
	return "", fmt.Errorf("working directories are unavailable for this toolset")
}

func (t *modeToolset) WorkingDirectory() string {
	if tools, ok := t.base.(interface{ WorkingDirectory() string }); ok {
		return tools.WorkingDirectory()
	}
	return ""
}

func (t *modeToolset) ValidateWorkingDirectory(ctx context.Context, path string) (string, error) {
	if tools, ok := t.base.(directoryTools); ok {
		return tools.ValidateWorkingDirectory(ctx, path)
	}
	return "", fmt.Errorf("working directories are unavailable for this toolset")
}

func (t *modeToolset) ChangeWorkingDirectory(ctx context.Context, path string) (string, error) {
	if !t.owner.modeAllowedTool("change_directory") {
		return "", fmt.Errorf("change_directory is unavailable in the current mode")
	}
	if tools, ok := t.base.(directoryTools); ok {
		return tools.ChangeWorkingDirectory(ctx, path)
	}
	return "", fmt.Errorf("working directories are unavailable for this toolset")
}

func (m *AgentManager) directoryChanged(id, cwd string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.sessions[id]; s != nil {
		s.summary.Cwd = cwd
		m.emitEventLocked(ManagerEvent{Agent: s.summary, DirectoryChanged: true})
	}
}
