package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"

	"qcode/internal/llm"
)

type pathArgs struct {
	Path string `json:"path"`
}

type readArgs struct {
	Anchors bool            `json:"anchors"`
	Path    string          `json:"path"`
	Offset  flexibleInteger `json:"offset"`
	Line    flexibleInteger `json:"line"` // qcode 0.1 compatibility.
	Limit   flexibleInteger `json:"limit"`
}

type searchArgs struct {
	ContextLines int `json:"context_lines"`
	fileFilters
	Pattern, Path string
	MaxResults    int `json:"max_results"`
	Offset        int `json:"offset"`
}

// PrepareLocalRead is called only by the coordinator. Bind directly to the
// four local handlers, never to MCP or a generic dispatcher. The returned
// function shares the serial I/O code but cannot enter an approval flow.
func (r *Registry) PrepareLocalRead(ctx context.Context, cwd string, call llm.ToolCall) (func(context.Context) (llm.ToolResult, error), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !r.ToolEnabled(call.Name) {
		return nil, fmt.Errorf("tool %q is disabled", call.Name)
	}
	if r.WorkingDirectory() != cwd {
		return nil, errors.New("working directory changed during read preflight")
	}

	var name string
	var run func(context.Context, string, os.FileInfo) (ExecutionResult, error)
	switch call.Name {
	case "read":
		var args readArgs
		if err := decode(call.Arguments, &args); err != nil {
			return nil, err
		}
		name = args.Path
		if name == "" {
			return nil, errors.New("read requires a path")
		}
		run = func(ctx context.Context, path string, expected os.FileInfo) (ExecutionResult, error) {
			out, err := r.readAt(ctx, path, args, expected)
			return ExecutionResult{Output: out}, err
		}
	case "search":
		var args searchArgs
		if err := decode(call.Arguments, &args); err != nil {
			return nil, err
		}
		if args.Offset < 0 {
			return nil, errors.New("offset must be non-negative")
		}
		if args.Pattern == "" {
			return nil, errors.New("search requires a pattern")
		}
		re, err := regexp.Compile(args.Pattern)
		if err != nil {
			return nil, fmt.Errorf("invalid pattern: %w", err)
		}
		name = args.Path
		run = func(ctx context.Context, path string, expected os.FileInfo) (ExecutionResult, error) {
			out, err := r.searchAt(ctx, cwd, path, args, re, expected)
			return ExecutionResult{Output: out}, err
		}
	case "view_image":
		var args pathArgs
		if err := decode(call.Arguments, &args); err != nil {
			return nil, err
		}
		name = args.Path

		if name == "" {
			return nil, errors.New("view_image requires a path")
		}
		run = func(ctx context.Context, path string, expected os.FileInfo) (ExecutionResult, error) {
			return r.viewImageAt(ctx, path, args, expected)
		}
	case "list":
		var args listArgs
		if err := decode(call.Arguments, &args); err != nil {
			return nil, err
		}
		name = args.Path
		run = func(ctx context.Context, path string, expected os.FileInfo) (ExecutionResult, error) {
			out, err := r.listFiles(ctx, path, args, expected)
			return ExecutionResult{Output: out}, err
		}
	default:
		return nil, fmt.Errorf("tool %q is not a local read", call.Name)
	}

	// Multi-directory walks cannot pin just one target. The agent uses
	// the serial handlers for these calls.
	if (call.Name == "search" || call.Name == "list") && len(r.inspectionRoots(name, cwd)) > 1 {
		return nil, errors.New("multiple working directories require a serial walk")
	}

	// Resolve and approve serially. Pin both canonical identity and file info
	// so a change between the last prompt and execution fails closed.
	original := r.resolve(name)
	resolved, err := r.resolveFor(ctx, original)
	if err != nil {
		return nil, err
	}
	canonical, err := canonicalTarget(original)
	if err != nil {
		return nil, err
	}
	if r.sandbox != nil && canonical != resolved {
		return nil, errors.New("read target changed during authorization")
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() && !info.IsDir() {
		return nil, errors.New("not a regular file or directory")
	}
	return func(ctx context.Context) (ExecutionResult, error) {
		if err := ctx.Err(); err != nil {
			return ExecutionResult{}, err
		}
		if !r.ToolEnabled(call.Name) || r.WorkingDirectory() != cwd {
			return ExecutionResult{}, errors.New("tool or working directory changed after authorization")
		}
		now, err := canonicalTarget(original)
		if err != nil || now != canonical || (r.sandbox != nil && !r.isGranted(now)) {
			return ExecutionResult{}, errors.New("read target or authorization changed")
		}
		current, err := os.Stat(resolved)
		if err != nil || !os.SameFile(info, current) {
			return ExecutionResult{}, errors.New("read target replaced after authorization")
		}
		// readAt, listAt, viewImageAt and each file in searchAt still use
		// Registry.openFile (current grants, protected paths, secureOpen).
		return run(ctx, resolved, info)
	}, nil
}

// Check the actual descriptor, not just a stat preceding the open. This pins
// the requested target, not an immutable snapshot of a directory tree.
func (r *Registry) openReadTarget(path string, expected os.FileInfo) (*os.File, error) {
	f, err := r.openFile(path, os.O_RDONLY, 0)
	if err != nil || expected == nil {
		return f, err
	}
	actual, err := f.Stat()
	if err != nil || !os.SameFile(expected, actual) {
		f.Close()
		return nil, errors.New("read target changed at open")
	}
	return f, nil
}
