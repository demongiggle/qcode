package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"qcode/internal/llm"
	"qcode/internal/prompt"
)

func (r *Registry) resetDirectories() {
	r.grantMu.Lock()
	defer r.grantMu.Unlock()
	r.grants = []string{r.root}
	r.cwd = r.root
	r.directories = []string{r.root}
}

// WorkingDirectories returns the active directory and a numbered snapshot.
// Visiting an unregistered directory adds a temporary final row only.
func (r *Registry) WorkingDirectories() (string, []string) {
	r.grantMu.RLock()
	defer r.grantMu.RUnlock()
	dirs := slices.Clone(r.directories)
	if !slices.Contains(dirs, r.cwd) {
		dirs = append(dirs, r.cwd)
	}
	return r.cwd, dirs
}

func (r *Registry) RemoveWorkingDirectories(numbers ...int) error {
	r.grantMu.Lock()
	defer r.grantMu.Unlock()
	active := slices.Index(r.directories, r.cwd)
	if active == -1 {
		active = len(r.directories)
	}
	// Validate the entire selection against one numbering before editing.
	remove := make(map[int]bool, len(numbers))
	for _, number := range numbers {
		if number == active+1 {
			return fmt.Errorf("cannot remove the active directory")
		}
		if number < 1 || number > len(r.directories) {
			return fmt.Errorf("no working directory numbered %d", number)
		}
		remove[number] = true
	}
	kept := r.directories[:0]
	for i, path := range r.directories {
		if !remove[i+1] {
			kept = append(kept, path)
		}
	}
	clear(r.directories[len(kept):])
	r.directories = kept
	return nil
}

func (r *Registry) ClearWorkingDirectories() error {
	r.grantMu.Lock()
	defer r.grantMu.Unlock()
	r.directories = []string{r.cwd}
	return nil
}

// ExpandWorkingDirectories resolves a local user's input for preview. It
// never asks for access or changes grants. Only new registrations are shown.
func (r *Registry) ExpandWorkingDirectories(pattern string) ([]string, error) {
	return r.expandWorkingDirectories(pattern, strings.ContainsAny(pattern, "*?["))
}

func (r *Registry) expandWorkingDirectories(pattern string, glob bool) ([]string, error) {
	if pattern == "" {
		return nil, fmt.Errorf("directory path must not be empty")
	}
	base := r.WorkingDirectory()

	switch {
	case pattern == "~" || strings.HasPrefix(filepath.ToSlash(pattern), "~/"):
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		base, pattern = home, pattern[1:]
	case filepath.IsAbs(pattern):
		base = ""
	}
	if glob {
		// The user's pattern may be relative to a literal folder like repo[1].
		base = strings.NewReplacer("[", "[[]", "*", "[*]", "?", "[?]").Replace(base)
	}
	path := filepath.Join(base, pattern)
	matches := []string{path}
	if glob {
		var err error
		matches, err = filepath.Glob(path)
		if err != nil {
			return nil, fmt.Errorf("invalid directory pattern %q: %w", pattern, err)
		}
	}
	seen := make(map[string]bool, len(matches))
	for _, match := range matches {
		canonical, err := filepath.EvalSymlinks(match)
		if err != nil {
			if glob && os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		info, err := os.Stat(canonical)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			if glob {
				continue
			}
			return nil, fmt.Errorf("path %q is not a directory", match)
		}
		seen[canonical] = true
	}
	if len(seen) == 0 {
		return nil, fmt.Errorf("no directories match %q", path)
	}
	r.grantMu.RLock()
	for _, path := range r.directories {
		delete(seen, path)
	}
	r.grantMu.RUnlock()
	return slices.Sorted(maps.Keys(seen)), nil
}

// RegisterDirectoryAdditionTool is called during interactive setup, before
// the agent starts. Model requests always need local confirmation, even
// for folders the sandbox already grants access to.
func (r *Registry) RegisterDirectoryAdditionTool(confirm func(context.Context, string) (bool, error)) {
	if confirm == nil || r.handlers["add_working_directory"] != nil {
		return
	}
	r.add(llm.Tool{Name: "add_working_directory", Description: prompt.AddWorkingDirectoryTool, Parameters: objectSchema(map[string]any{
		"path": stringProperty("One existing directory, absolute, relative to the active directory, or starting with ~/. Use a literal path without wildcards."),
	}, "path")}, func(ctx context.Context, arguments json.RawMessage) (string, error) {
		var args pathArgs
		if err := decode(arguments, &args); err != nil {
			return "", err
		}
		// Only the local user can expand globs. Do not let a model request
		// enumerate matches beyond the sandbox's existing grants.
		paths, err := r.expandWorkingDirectories(args.Path, false)
		if err != nil {
			return "", err
		}
		if len(paths) == 0 {
			return "Working directory already registered.", nil
		}
		ok, err := confirm(ctx, paths[0])
		if err != nil {
			return "", err
		}
		if !ok {
			return "", fmt.Errorf("user declined working directory registration")
		}
		commit, err := r.PrepareDirectoryAddition(ctx, paths, r.approver)
		if err != nil {
			return "", err
		}
		if err := commit(); err != nil {
			return "", err
		}
		return fmt.Sprintf("Registered working directory %q. The active directory is unchanged.", paths[0]), nil
	})
}

// PrepareDirectoryAddition asks for sandbox access on the input goroutine,
// before the idle-agent settings lock is acquired. Stage the grants privately
// so cancelling, denying any match or losing the revision discards them all.
func (r *Registry) PrepareDirectoryAddition(ctx context.Context, paths []string, approve DirectoryApprover) (func() error, error) {
	r.grantMu.RLock()
	cwd, grants, dirs := r.cwd, slices.Clone(r.grants), slices.Clone(r.directories)
	r.grantMu.RUnlock()
	staged := &Registry{cwd: cwd, sandbox: r.sandbox, protected: r.protected, grants: slices.Clone(grants), approver: approve}
	seen := make(map[string]bool, len(dirs)+len(paths))
	for _, path := range dirs {
		seen[path] = true
	}
	var additions []string
	for _, path := range paths {
		if seen[path] {
			continue
		}
		seen[path] = true
		additions = append(additions, path)
		canonical, err := staged.ValidateWorkingDirectory(ctx, path)
		if err != nil {
			return nil, err
		}
		if path != canonical {
			return nil, fmt.Errorf("working directory changed: %q", path)
		}
	}
	staged.approver = nil
	return func() error {
		// A path or an approved parent may have changed during a prompt.
		for _, grant := range staged.grants {
			if slices.Contains(grants, grant) {
				continue
			}
			if canonical, err := filepath.EvalSymlinks(grant); err != nil || canonical != grant {
				return fmt.Errorf("directory grant changed: %q", grant)
			}
		}
		for _, path := range additions {
			if !staged.accessibleDirectory(path) {
				return fmt.Errorf("working directory changed or unavailable: %q", path)
			}
		}
		r.grantMu.Lock()
		defer r.grantMu.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		if cwd != r.cwd || !slices.Equal(grants, r.grants) || !slices.Equal(dirs, r.directories) {
			return fmt.Errorf("working directories changed, please retry")
		}
		r.grants = slices.Clone(staged.grants)
		r.directories = append(r.directories, additions...)
		return nil
	}, nil
}
