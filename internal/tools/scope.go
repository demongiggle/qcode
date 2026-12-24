package tools

import (
	"path/filepath"
	"slices"
)

func (r *Registry) RegisteredDirectories() []string {
	r.grantMu.RLock()
	defer r.grantMu.RUnlock()
	return slices.Clone(r.directories)
}

// Changed-file records are relative to the launch directory, even after cd.
func (r *Registry) IncludesChangedFile(path string) bool {
	if !filepath.IsAbs(path) {
		path = filepath.Join(r.root, path)
	}
	r.grantMu.RLock()
	defer r.grantMu.RUnlock()
	return slices.ContainsFunc(r.directories, func(root string) bool { return pathContains(root, path) })
}

// Explicit paths (including ".") always select one location. Preserve the
// historical cwd default when there is only one registered directory.
func (r *Registry) inspectionRoots(name, path string) []string {
	r.grantMu.RLock()
	defer r.grantMu.RUnlock()
	if name != "" || len(r.directories) < 2 {
		return []string{path}
	}
	return slices.Clone(r.directories)
}

func resultPath(cwd, path string) string {
	rel, err := filepath.Rel(cwd, path)
	if err != nil {
		return path
	}
	return rel
}

// In a normal single-root session, cd retains its historical effect of
// narrowing writes. Multiple registrations explicitly expand the scope.
func (r *Registry) writableDirectory(path string) bool {
	r.grantMu.RLock()
	defer r.grantMu.RUnlock()
	if pathContains(r.cwd, path) {
		return true
	}
	if len(r.directories) < 2 {
		return false
	}
	return slices.ContainsFunc(r.directories, func(root string) bool { return pathContains(root, path) })
}
