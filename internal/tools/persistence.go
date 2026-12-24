package tools

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

type savedTools struct {
	Cwd         string   `json:"cwd,omitempty"`
	Directories []string `json:"directories"`
	Disabled    map[string]bool
	Grants      []string
	Skills      []string
	Always      []string `json:"always,omitempty"`
}

func (r *Registry) SaveTools() json.RawMessage {
	r.grantMu.RLock()
	grants := append([]string(nil), r.grants...)
	cwd, dirs := r.cwd, slices.Clone(r.directories)
	r.grantMu.RUnlock()
	r.toolMu.RLock()
	disabled := maps.Clone(r.disabled)
	r.toolMu.RUnlock()
	s := savedTools{Disabled: disabled, Grants: grants, Cwd: cwd, Directories: dirs}
	if selection, ok := r.skills.(interface{ Selected() []string }); ok {
		s.Skills = selection.Selected()
	}
	if selection, ok := r.skills.(interface{ Always() []string }); ok {
		s.Always = selection.Always()
	}
	data, _ := json.Marshal(s)
	return data
}

func (r *Registry) RestoreTools(data json.RawMessage) error {
	var s savedTools
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	return r.restoreTools(s)
}

// RestoreToolSelections restores toggles and launch-workspace skills while
// resetting the directory and grants to the launch workspace.
func (r *Registry) RestoreToolSelections(data json.RawMessage) error {
	var s savedTools
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	s.Grants = nil
	s.Cwd = ""
	s.Directories = nil
	return r.restoreTools(s)
}

func (r *Registry) restoreTools(s savedTools) error {
	disabled := make(map[string]bool, len(s.Disabled))
	for name, value := range s.Disabled {
		if _, ok := r.handlers[name]; ok {
			disabled[name] = value
		}
	}
	r.replaceDisabledTools(disabled)
	r.resetDirectories()
	r.restoreWarnings = nil
	for _, path := range s.Grants {
		canonical, err := filepath.EvalSymlinks(path)
		info, statErr := os.Stat(path)
		valid := err == nil && statErr == nil && info.IsDir() && filepath.IsAbs(path) && canonical == path && filepath.Dir(path) != path
		for _, protected := range r.protected {
			if path == protected {
				valid = false
			}
		}
		if !valid {
			r.restoreWarnings = append(r.restoreWarnings, fmt.Sprintf("Saved directory grant discarded because its path is no longer valid: %s", path))
			continue
		}
		r.addGrant(path)
	}
	// Grants must be restored first. Resuming never prompts for or silently
	// grants access to a saved working directory.
	cwd := r.root
	if s.Cwd != "" {
		if r.accessibleDirectory(s.Cwd) {
			cwd = s.Cwd
		} else {
			r.restoreWarnings = append(r.restoreWarnings, fmt.Sprintf("Saved working directory is missing, invalid, or unauthorized; using launch workspace %s: %s", r.root, s.Cwd))
		}
	}
	// Older sessions have only cwd. An explicit empty list, in contrast,
	// means the active directory was temporary and all others were removed.
	dirs := make([]string, 0, len(s.Directories))
	if s.Directories == nil {
		dirs = append(dirs, cwd)
	}
	seen := make(map[string]bool)
	for _, path := range s.Directories {
		if seen[path] {
			continue
		}
		seen[path] = true
		if !r.accessibleDirectory(path) {
			if path != s.Cwd {
				r.restoreWarnings = append(r.restoreWarnings, fmt.Sprintf("Saved working directory is missing, invalid, or unauthorized; skipped: %s", path))
			}
			continue
		}
		dirs = append(dirs, path)
	}
	r.grantMu.Lock()
	r.cwd, r.directories = cwd, dirs
	r.grantMu.Unlock()
	if selection, ok := r.skills.(interface{ Set([]string) }); ok {
		selection.Set(s.Skills)
	}
	if selection, ok := r.skills.(interface{ SetAlways([]string) }); ok {
		selection.SetAlways(s.Always)
	}
	return nil
}

func (r *Registry) RestoreWarnings() []string { return append([]string(nil), r.restoreWarnings...) }
