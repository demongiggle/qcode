package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"qcode/internal/prompt"
	"slices"
	"sort"
	"strings"
)

type listArgs struct {
	fileFilters
	Path       string
	Recursive  bool
	MaxResults int `json:"max_results"`
	Offset     int
}

func listProperties() map[string]any {
	p := filterProperties()
	p["path"] = stringProperty(prompt.DirectoryParameter)
	p["recursive"] = booleanProperty("Find regular files recursively")
	p["offset"] = integerProperty("Files to skip")
	p["max_results"] = integerProperty("Page size (default 100, maximum 1000)")
	return p
}
func (r *Registry) listFiles(ctx context.Context, path string, a listArgs, expected os.FileInfo) (string, error) {
	roots := r.inspectionRoots(a.Path, path)
	cwd := r.WorkingDirectory()
	if !a.Recursive {
		if a.Include != "" || len(a.ExcludeDirs) > 0 || a.Offset != 0 || a.MaxResults != 0 {
			return "", errors.New("filters and paging require recursive=true")
		}
		prefix := ""
		if len(roots) > 1 {
			prefix = cwd
		}
		var out strings.Builder
		for _, root := range roots {
			items, err := r.listAt(ctx, root, prefix, expected)
			if err != nil {
				return "", err
			}
			if len(items) == 0 {
				continue
			}
			if out.Len() > 0 {
				out.WriteByte('\n')
			}
			out.WriteString(items)
			if out.Len() >= maxOutput {
				break
			}
		}
		return truncate(out.String()), nil
	}
	if err := a.validate(); err != nil {
		return "", err
	}
	if a.Offset < 0 || a.MaxResults < 0 || a.MaxResults > 1000 {
		return "", errors.New("invalid recursive list offset or max_results")
	}
	if a.MaxResults == 0 {
		a.MaxResults = 100
	}
	var out strings.Builder
	seen, skipped := 0, 0
	more := false
	var visit func(string, os.FileInfo) error
	visit = func(rel string, info os.FileInfo) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		f, err := r.openReadTarget(filepath.Join(path, rel), info)
		if err != nil {
			return err
		}
		entries, err := f.ReadDir(-1)
		f.Close()
		if err != nil {
			return err
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := e.Name()
			if e.Type()&os.ModeSymlink != 0 {
				continue
			}
			if e.IsDir() {
				if a.skipDir(name) || slices.Contains(roots, filepath.Join(path, rel, name)) {
					continue
				}
				child, err := e.Info()
				if err != nil || !child.IsDir() || visit(filepath.Join(rel, name), child) != nil {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					skipped++
				}
				if more {
					return nil
				}
				continue
			}
			if !e.Type().IsRegular() || !a.matches(name) {
				continue
			}
			seen++
			if seen <= a.Offset {
				continue
			}
			line := filepath.Join(rel, name)
			if len(roots) > 1 {
				line = resultPath(cwd, filepath.Join(path, line))
			}
			line = filepath.ToSlash(line)
			if len(line) > maxOutput-512 {
				line = "[path too long]"
				skipped++
			}
			if seen-a.Offset > a.MaxResults || out.Len()+len(line)+1 > maxOutput-256 {
				more = true
				return nil
			}
			out.WriteString(line + "\n")
		}
		return nil
	}
	for _, root := range roots {
		path = root
		if err := visit("", expected); err != nil {
			return "", err
		}
		if more {
			break
		}
	}
	if out.Len() == 0 {
		out.WriteString("no files\n")
	}
	if more {
		fmt.Fprintf(&out, "[more files: repeat with offset=%d]\n", seen-1)
	}
	if skipped > 0 {
		fmt.Fprintf(&out, "[incomplete listing: %d paths skipped]\n", skipped)
	}
	return strings.TrimSuffix(out.String(), "\n"), nil
}
