package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"qcode/internal/llm"
)

type writeTarget struct {
	path string
	info os.FileInfo
}

// Restrict workers to regular files or new files under writable directories.
// Leave symlinks (including dangling links) and grant requests to serial execution.
func (r *Registry) localWriteTarget(cwd, name string) (writeTarget, bool) {
	path := r.resolve(name)
	if cwd == "" || r.WorkingDirectory() != cwd || path == cwd || !r.writableDirectory(path) {
		return writeTarget{}, false
	}
	if r.sandbox != nil && (!r.isGranted(path) || slices.Contains(r.protected, path)) {
		return writeTarget{}, false
	}
	target := writeTarget{path: path}
	for p := path; ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err == nil {
			if p == path {
				if !info.Mode().IsRegular() {
					return writeTarget{}, false
				}
				target.info = info
			} else if !info.IsDir() {
				return writeTarget{}, false
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return writeTarget{}, false
		}
		if p == filepath.Dir(p) {
			break
		}
	}
	return target, true
}

func (t writeTarget) conflicts(other writeTarget) bool {
	a, b := strings.ToLower(t.path), strings.ToLower(other.path)
	return pathContains(a, b) || pathContains(b, a) || (t.info != nil && other.info != nil && os.SameFile(t.info, other.info))
}

// PrepareLocalWrites binds only built-in handlers. A failed preflight has no
// side effects, so the caller can replay the entire turn through normal policy.
func (r *Registry) PrepareLocalWrites(cwd string, calls []llm.ToolCall) ([]func(context.Context) (llm.ToolResult, error), bool) {
	var targets []writeTarget
	var jobs []func(context.Context) (llm.ToolResult, error)
	for _, call := range calls {
		if !r.ToolEnabled(call.Name) {
			return nil, false
		}
		var name string
		var run func(context.Context, string) (ExecutionResult, error)
		switch call.Name {
		case "write":
			var args writeArgs
			if decode(call.Arguments, &args) != nil {
				return nil, false
			}
			name = args.Path
			run = func(ctx context.Context, path string) (ExecutionResult, error) { return r.writeAt(ctx, path, args) }
		case "edit":
			var args editArgs
			if decode(call.Arguments, &args) != nil || args.validate() != nil {
				return nil, false
			}
			name = args.Path
			run = func(ctx context.Context, path string) (ExecutionResult, error) { return r.editAt(ctx, path, args) }
		default:
			return nil, false
		}
		target, ok := r.localWriteTarget(cwd, name)
		if !ok || slices.ContainsFunc(targets, target.conflicts) {
			return nil, false
		}
		targets = append(targets, target)
		jobs = append(jobs, func(ctx context.Context) (llm.ToolResult, error) {
			if err := ctx.Err(); err != nil {
				return ExecutionResult{}, err
			}
			now, ok := r.localWriteTarget(cwd, name)
			if !ok || !r.ToolEnabled(call.Name) || now.path != target.path || (now.info == nil) != (target.info == nil) || (now.info != nil && !os.SameFile(now.info, target.info)) {
				return ExecutionResult{}, errors.New("write target or permissions changed after preflight")
			}
			return run(ctx, target.path)
		})
	}
	return jobs, true
}
