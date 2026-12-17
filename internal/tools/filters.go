package tools

import (
	"errors"
	"path"
	"slices"
	"strings"
)

type fileFilters struct {
	Include     string   `json:"include"`
	ExcludeDirs []string `json:"exclude_dirs"`
}

func (f fileFilters) validate() error {
	if _, err := path.Match(f.Include, ""); err != nil || strings.ContainsAny(f.Include, `/\`) {
		return errors.New("include must be a valid filename glob")
	}
	if len(f.ExcludeDirs) > 32 {
		return errors.New("exclude_dirs accepts at most 32 names")
	}
	for _, d := range f.ExcludeDirs {
		if d == "" || d == "." || d == ".." || strings.ContainsAny(d, `/\`) {
			return errors.New("exclude_dirs requires directory basenames")
		}
	}
	return nil
}
func (f fileFilters) skipDir(name string) bool {
	return name == ".git" || name == "node_modules" || name == "vendor" || slices.Contains(f.ExcludeDirs, name)
}
func (f fileFilters) matches(name string) bool {
	if f.Include == "" {
		return true
	}
	ok, _ := path.Match(f.Include, name)
	return ok
}
func filterProperties() map[string]any {
	return map[string]any{
		"include":      stringProperty("Case-sensitive filename glob, e.g. *.go"),
		"exclude_dirs": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Skip up to 32 literal subdirectory names"},
	}
}
