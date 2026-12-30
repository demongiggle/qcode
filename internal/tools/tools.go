package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"qcode/internal/llm"
	"qcode/internal/mcpclient"
	"qcode/internal/prompt"
)

const maxOutput = 64 * 1024

type Handler func(context.Context, json.RawMessage) (string, error)

type ExecutionResult = llm.ToolResult

type Registry struct {
	mcp                   *mcpclient.Manager
	web                   *webTools
	root                  string
	cwd                   string   // guarded by grantMu; root is the immutable launch workspace
	directories           []string // ordered registrations, guarded by grantMu
	schemas               []llm.Tool
	handlers              map[string]Handler
	sandbox               *sandboxState
	insecureSkipTLSVerify bool
	grantMu               sync.RWMutex
	grants                []string
	approver              DirectoryApprover
	protected             []string
	skills                SkillLoader
	toolMu                sync.RWMutex // protects disabled and sandbox.allowNetwork
	disabled              map[string]bool
	restoreWarnings       []string
}

// DirectoryApprover asks the interactive host to approve an additional
// writable directory. selected is ignored when approved is false.
type DirectoryApprover = func(ctx context.Context, requested, proposed string) (selected string, approved bool, err error)

func New(root string) (*Registry, error) {
	return NewWithOptions(root, Options{})
}

func NewWithOptions(root string, options Options) (*Registry, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if canonical, evalErr := filepath.EvalSymlinks(abs); evalErr == nil {
		abs = canonical
	}
	r := &Registry{root: abs, handlers: map[string]Handler{}, grants: []string{abs}, skills: options.Skills, insecureSkipTLSVerify: options.InsecureSkipTLSVerify}
	if !options.Sandbox {
		r.mcp = options.MCP
	}
	if options.Sandbox {
		bwrap := options.BubblewrapPath
		if bwrap == "" {
			bwrap, err = exec.LookPath("bwrap")
			if err != nil {
				return nil, fmt.Errorf("locate bubblewrap: %w", err)
			}
		}
		home, _ := os.UserHomeDir()
		if canonical, evalErr := filepath.EvalSymlinks(home); evalErr == nil {
			home = canonical
		}
		for _, protected := range options.ProtectedPaths {
			if canonical, protectErr := filepath.EvalSymlinks(protected); protectErr == nil {
				r.protected = append(r.protected, canonical)
			} else if absProt, absErr := filepath.Abs(protected); absErr == nil {
				r.protected = append(r.protected, filepath.Clean(absProt))
			}
		}
		resolvedCommands, _ := ResolveSandboxCommandPaths(options.SandboxCommandPaths, r.protected)
		r.sandbox = &sandboxState{bwrap: bwrap, home: home, allowNetwork: options.AllowNetwork, configuredAllowNetwork: options.AllowNetwork, insecureSkipTLSVerify: options.InsecureSkipTLSVerify, protected: r.protected, commandPaths: resolvedCommands}
	}
	r.web, err = newWebTools(options.SearchBackend, options.InsecureSkipTLSVerify)
	if err != nil {
		return nil, err
	}
	r.add(llm.Tool{Name: "web_fetch", Description: prompt.WebFetchTool, Parameters: objectSchema(map[string]any{
		"url": stringProperty(prompt.WebURLParameter),
	}, "url")}, r.webFetch)
	r.add(llm.Tool{Name: "web_search", Description: prompt.WebSearchTool, Parameters: objectSchema(map[string]any{
		"query":       stringProperty(prompt.WebQueryParameter),
		"max_results": integerProperty(prompt.WebResultsParameter),
	}, "query")}, r.webSearch)
	r.add(llm.Tool{Name: "read", Description: prompt.ReadTool, Parameters: objectSchema(map[string]any{
		"path":    stringProperty(prompt.PathParameter),
		"anchors": booleanProperty("Prefix lines with references for anchored edits"),
		"offset":  integerProperty(prompt.OffsetParameter),
		"limit":   integerProperty(prompt.LimitParameter),
	}, "path")}, r.read)
	r.add(llm.Tool{Name: "write", Description: prompt.WriteTool, Parameters: objectSchema(map[string]any{
		"path": stringProperty(prompt.PathParameter), "content": stringProperty(prompt.ContentParameter),
	}, "path", "content")}, r.write)
	r.add(llm.Tool{Name: "edit", Description: prompt.EditTool, Parameters: objectSchema(map[string]any{
		"path": stringProperty(prompt.PathParameter), "old_text": stringProperty(prompt.OldTextParameter), "new_text": stringProperty(prompt.NewTextParameter),
		"anchors":          booleanProperty("Use read references in every old_text: one ref or first..last inclusive. Replaces whole lines. Empty new_text deletes. No replace_all."),
		"additional_edits": map[string]any{"type": "array", "maxItems": 15, "items": objectSchema(map[string]any{"old_text": stringProperty("Unique original text"), "new_text": stringProperty("Replacement")}, "old_text", "new_text")},
		"replace_all":      booleanProperty(prompt.ReplaceAllParameter),
	}, "path", "old_text", "new_text")}, r.edit)
	r.add(llm.Tool{Name: "list", Description: prompt.ListTool, Parameters: objectSchema(listProperties())}, r.list)
	r.add(llm.Tool{Name: "change_directory", Description: prompt.ChangeDirectoryTool, Parameters: objectSchema(map[string]any{
		"path": stringProperty(prompt.WorkingDirectoryParameter),
	}, "path")}, r.changeDirectory)
	r.add(llm.Tool{Name: "search", Description: prompt.SearchTool, Parameters: objectSchema(map[string]any{
		"pattern": stringProperty(prompt.PatternParameter), "path": stringProperty(prompt.SearchPathParameter), "max_results": integerProperty(prompt.MaxResultsParameter),
		"offset":        integerProperty(prompt.SearchOffsetParameter),
		"context_lines": integerProperty("0-10 lines on each side. > marks hits. Keep options when paging."),
		"include":       filterProperties()["include"], "exclude_dirs": filterProperties()["exclude_dirs"],
	}, "pattern")}, r.search)
	r.add(llm.Tool{Name: "shell", Description: prompt.ShellTool, Parameters: objectSchema(map[string]any{
		"command": stringProperty(prompt.CommandParameter), "timeout_ms": integerProperty(prompt.TimeoutParameter),
		"output_mode":      stringProperty("head (default), tail for final diagnostics, or head_tail for both"),
		"max_output_bytes": integerProperty("Combined stdout/stderr budget, 1024-65536 bytes"),
	}, "command")}, r.shell)
	r.add(llm.Tool{Name: "view_image", Description: prompt.ImageTool, Parameters: objectSchema(map[string]any{
		"path": stringProperty(prompt.PathParameter),
	}, "path")}, r.viewImage)
	if r.skills != nil {
		r.add(llm.Tool{Name: "skill", Description: prompt.SkillTool, Parameters: objectSchema(map[string]any{
			"name": stringProperty(prompt.SkillNameParameter),
		}, "name")}, r.loadSkill)
	}
	if r.sandbox != nil {
		r.add(llm.Tool{Name: "request_directory_access", Description: prompt.DirectoryAccessTool, Parameters: objectSchema(map[string]any{
			"path": stringProperty(prompt.AccessPathParameter),
		}, "path")}, r.requestDirectoryAccess)
	}
	r.ResetSession()
	return r, nil
}

func (r *Registry) loadSkill(_ context.Context, arguments json.RawMessage) (string, error) {
	var args struct {
		Name string `json:"name"`
	}
	if err := decode(arguments, &args); err != nil {
		return "", err
	}
	if args.Name == "" {
		return "", fmt.Errorf("skill name must not be empty")
	}
	loaded, err := r.skills.Load(args.Name)
	if err != nil {
		return "", err
	}
	return loaded, nil
}

func (r *Registry) SetDirectoryApprover(approver DirectoryApprover) { r.approver = approver }

// ResetSession resets the directory to launch, removes session grants, and
// restores tool defaults. Web tools start enabled unless a sandbox is active.
func (r *Registry) ResetSession() {
	r.resetDirectories()
	disabled := map[string]bool{}
	if r.sandbox != nil {
		disabled["web_fetch"] = true
		disabled["web_search"] = true
	}
	r.replaceDisabledTools(disabled)
	r.restoreWarnings = nil
}

func (r *Registry) replaceDisabledTools(disabled map[string]bool) {
	r.toolMu.Lock()
	defer r.toolMu.Unlock()
	r.disabled = disabled
	r.updateSandboxNetworkAccessLocked()
}

// updateSandboxNetworkAccessLocked keeps sandbox networking aligned with the
// session's web-tool settings. An explicit network allowance remains in force;
// otherwise networking is allowed while either web tool is enabled.
func (r *Registry) updateSandboxNetworkAccessLocked() {
	if r.sandbox == nil {
		return
	}
	r.sandbox.allowNetwork = r.sandbox.configuredAllowNetwork || !r.disabled["web_fetch"] || !r.disabled["web_search"]
}

func (r *Registry) add(schema llm.Tool, handler Handler) {
	r.schemas = append(r.schemas, schema)
	r.handlers[schema.Name] = handler
}

func (r *Registry) Schemas() []llm.Tool {
	result := append([]llm.Tool(nil), r.schemas...)
	if r.mcp != nil {
		result = append(result, r.mcp.Schemas()...)
	}
	return result
}

// ToolDisplayName returns a human-readable display name for dynamic tools
// such as MCP tools whose registered names are hashed.
func (r *Registry) ToolDisplayName(name string) string {
	if r.mcp != nil {
		return r.mcp.DisplayName(name)
	}
	return ""
}

// LoadSkill loads a selected skill body from the configured skill loader.
// Used during session resume to refresh always-loaded skill bodies from disk.
func (r *Registry) LoadSkill(name string) (string, error) {
	if r.skills == nil {
		return "", fmt.Errorf("no skills are available")
	}
	return r.skills.Load(name)
}

// AddRestoreWarning records an additional non-fatal restore warning.
func (r *Registry) AddRestoreWarning(warning string) {
	if strings.TrimSpace(warning) == "" {
		return
	}
	r.restoreWarnings = append(r.restoreWarnings, warning)
}

func (r *Registry) hasSelectedSkills() bool {
	if r.skills == nil {
		return false
	}
	if selector, ok := r.skills.(interface{ Selected() []string }); ok {
		return len(selector.Selected()) > 0
	}
	return true
}

// EnabledSchemas returns only the tool schemas that are not disabled.
// The skill tool is omitted when a selection-backed skill loader has no
// selected skills, avoiding ~130 tokens/turn of unused schema overhead.
func (r *Registry) EnabledSchemas() []llm.Tool {
	result := make([]llm.Tool, 0, len(r.schemas))
	schemas := r.Schemas()
	r.toolMu.RLock()
	defer r.toolMu.RUnlock()
	for _, tool := range schemas {
		if r.disabled[tool.Name] {
			continue
		}
		if tool.Name == "skill" && !r.hasSelectedSkills() {
			continue
		}
		result = append(result, tool)
	}
	return result
}

// ToggleTool changes whether a registered tool is advertised and executable.
func (r *Registry) ToggleTool(name string, enabled bool) {
	r.toolMu.Lock()
	defer r.toolMu.Unlock()
	if enabled {
		delete(r.disabled, name)
	} else {
		if r.disabled == nil {
			r.disabled = make(map[string]bool)
		}
		r.disabled[name] = true
	}
	r.updateSandboxNetworkAccessLocked()
}

// ToolEnabled reports whether the tool has been left enabled.
func (r *Registry) ToolEnabled(name string) bool {
	r.toolMu.RLock()
	defer r.toolMu.RUnlock()
	return !r.disabled[name]
}

// EnableTool re-enables a previously disabled tool.
func (r *Registry) EnableTool(name string) { r.ToggleTool(name, true) }

// DisableTool prevents a tool from being advertised or executed.
func (r *Registry) DisableTool(name string) { r.ToggleTool(name, false) }

// IsToolEnabled reports whether a tool is currently enabled.
func (r *Registry) IsToolEnabled(name string) bool { return r.ToolEnabled(name) }

// ToolNames returns the names of all registered tools in registration order.
func (r *Registry) ToolNames() []string {
	schemas := r.Schemas()
	names := make([]string, len(schemas))
	for i, tool := range schemas {
		names[i] = tool.Name
	}
	return names
}

func (r *Registry) Execute(ctx context.Context, call llm.ToolCall) (string, error) {
	result, err := r.ExecuteDetailed(ctx, call)
	return result.Output, err
}

func (r *Registry) ExecuteDetailed(ctx context.Context, call llm.ToolCall) (ExecutionResult, error) {
	if err := ctx.Err(); err != nil {
		return ExecutionResult{}, err
	}
	if !r.ToolEnabled(call.Name) {
		return ExecutionResult{}, fmt.Errorf("tool %q is disabled; the user must enable it through /tool for this session", call.Name)
	}
	if r.mcp != nil {
		if result, ok, err := r.mcp.Execute(ctx, call.Name, call.Arguments); ok {
			return result, err
		}
	}
	switch call.Name {
	case "write":
		return r.writeDetailed(ctx, call.Arguments)
	case "edit":
		return r.editDetailed(ctx, call.Arguments)
	case "view_image":
		return r.viewImageDetailed(ctx, call.Arguments)
	}
	handler, ok := r.handlers[call.Name]
	if !ok {
		return ExecutionResult{}, fmt.Errorf("unknown tool %q", call.Name)
	}
	output, err := handler(ctx, call.Arguments)
	return ExecutionResult{Output: output}, err
}

func (r *Registry) viewImage(ctx context.Context, arguments json.RawMessage) (string, error) {
	result, err := r.viewImageDetailed(ctx, arguments)
	return result.Output, err
}

func (r *Registry) viewImageDetailed(ctx context.Context, arguments json.RawMessage) (ExecutionResult, error) {
	var args pathArgs
	if err := decode(arguments, &args); err != nil {
		return ExecutionResult{}, err
	}
	path, err := r.resolveFor(ctx, args.Path)
	if err != nil {
		return ExecutionResult{}, err
	}
	return r.viewImageAt(ctx, path, args, nil)
}

func (r *Registry) viewImageAt(ctx context.Context, path string, args pathArgs, expected os.FileInfo) (ExecutionResult, error) {
	file, err := r.openReadTarget(path, expected)
	if err != nil {
		return ExecutionResult{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return ExecutionResult{}, err
	}
	if !info.Mode().IsRegular() {
		return ExecutionResult{}, fmt.Errorf("image path %q is not a regular file", args.Path)
	}
	if info.Size() > llm.MaxImageSize {
		return ExecutionResult{}, fmt.Errorf("image %q is larger than the %d MiB limit", args.Path, llm.MaxImageSize/(1024*1024))
	}
	image, err := llm.ReadImage(file)
	if err != nil {
		return ExecutionResult{}, fmt.Errorf("image %q: %w", args.Path, err)
	}
	if err := ctx.Err(); err != nil {
		return ExecutionResult{}, err
	}
	return ExecutionResult{
		Output: fmt.Sprintf("Loaded image %q (%s, %d bytes).", args.Path, image.MediaType, len(image.Data)),
		Images: []llm.Image{image},
	}, nil
}

func objectSchema(properties map[string]any, required ...string) map[string]any {
	result := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		result["required"] = required
	}
	return result
}
func stringProperty(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}
func integerProperty(description string) map[string]any {
	return map[string]any{"type": "integer", "description": description}
}

func booleanProperty(description string) map[string]any {
	return map[string]any{"type": "boolean", "description": description}
}

func decode(arguments json.RawMessage, target any) error {
	if len(arguments) == 0 {
		arguments = json.RawMessage(`{}`)
	}
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("invalid arguments: expected one JSON object")
	}
	return nil
}

// flexibleInteger tolerates integral JSON numbers encoded as numbers, decimal
// numbers, or strings. Some local models emit schema integers as "200.0".
type flexibleInteger int

func (value *flexibleInteger) UnmarshalJSON(data []byte) error {
	text := strings.TrimSpace(string(data))
	if len(text) > 0 && text[0] == '"' {
		if err := json.Unmarshal(data, &text); err != nil {
			return fmt.Errorf("must be an integer: %w", err)
		}
	}
	number, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsInf(number, 0) || math.IsNaN(number) || math.Trunc(number) != number {
		return fmt.Errorf("must be an integer, got %q", text)
	}
	maxInt := int64(^uint(0) >> 1)
	minInt := -maxInt - 1
	if number < float64(minInt) || number > float64(maxInt) {
		return fmt.Errorf("integer %q is out of range", text)
	}
	*value = flexibleInteger(int(number))
	return nil
}

func (r *Registry) resolve(name string) string {
	if name == "" {
		name = "."
	}
	path := name
	if !filepath.IsAbs(path) {
		path = filepath.Join(r.WorkingDirectory(), path)
	}
	return filepath.Clean(path)
}

func (r *Registry) resolveFor(ctx context.Context, name string) (string, error) {
	path := r.resolve(name)
	if r.sandbox == nil {
		return path, nil
	}
	return r.authorizePath(ctx, path)
}

func (r *Registry) resolveForWrite(ctx context.Context, name string) (string, error) {
	path, err := r.resolveFor(ctx, name)
	if err != nil || r.sandbox != nil || r.writableDirectory(path) || (name == path && directTempPath(path)) {
		return path, err
	}
	return "", fmt.Errorf("path %q is outside workspace %q", name, r.WorkingDirectory())
}

func (r *Registry) authorizePath(ctx context.Context, path string) (string, error) {
	canonical, err := canonicalTarget(path)
	if err != nil {
		return "", err
	}
	for _, protected := range r.protected {
		if canonical == protected {
			return "", fmt.Errorf("path %q contains qcode configuration secrets and is not available to model tools", path)
		}
	}
	if r.isGranted(canonical) {
		return canonical, nil
	}
	proposed := nearestExistingDirectory(canonical)
	if r.approver == nil {
		return "", fmt.Errorf("path %q is outside approved directories; call request_directory_access first", path)
	}
	selected, approved, err := r.approver(ctx, canonical, proposed)
	if err != nil {
		return "", err
	}
	if !approved {
		return "", fmt.Errorf("directory access denied for %q", path)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	grant := selected
	if !filepath.IsAbs(grant) {
		grant = filepath.Join(r.WorkingDirectory(), grant)
	}
	grant, err = filepath.Abs(grant)
	if err != nil {
		return "", err
	}
	grant, err = filepath.EvalSymlinks(grant)
	if err != nil {
		return "", fmt.Errorf("resolve granted directory: %w", err)
	}
	info, err := os.Stat(grant)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("granted path %q is not an existing directory", grant)
	}
	if filepath.Clean(grant) == string(filepath.Separator) {
		return "", errors.New("granting the filesystem root is not allowed")
	}
	if !pathContains(grant, canonical) {
		return "", fmt.Errorf("granted directory %q does not contain requested path %q", grant, canonical)
	}
	r.addGrant(grant)
	return canonical, nil
}

func nearestExistingDirectory(path string) string {
	for {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			return path
		}
		parent := filepath.Dir(path)
		if parent == path {
			return path
		}
		path = parent
	}
}

func canonicalTarget(path string) (string, error) {
	path = filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	var tail []string
	parent := path
	for {
		if resolved, resolveErr := filepath.EvalSymlinks(parent); resolveErr == nil {
			for index := len(tail) - 1; index >= 0; index-- {
				resolved = filepath.Join(resolved, tail[index])
			}
			return resolved, nil
		} else if !errors.Is(resolveErr, os.ErrNotExist) {
			return "", resolveErr
		}
		next := filepath.Dir(parent)
		if next == parent {
			return "", os.ErrNotExist
		}
		tail = append(tail, filepath.Base(parent))
		parent = next
	}
}

func (r *Registry) isGranted(path string) bool {
	r.grantMu.RLock()
	defer r.grantMu.RUnlock()
	for _, grant := range r.grants {
		if pathContains(grant, path) {
			return true
		}
	}
	return false
}

func (r *Registry) addGrant(path string) {
	r.grantMu.Lock()
	defer r.grantMu.Unlock()
	for _, grant := range r.grants {
		if pathContains(grant, path) {
			return
		}
	}
	kept := r.grants[:0]
	for _, grant := range r.grants {
		if !pathContains(path, grant) {
			kept = append(kept, grant)
		}
	}
	r.grants = append(kept, path)
}

func (r *Registry) grantPaths() []string {
	r.grantMu.RLock()
	defer r.grantMu.RUnlock()
	return append([]string(nil), r.grants...)
}

func (r *Registry) matchingGrant(path string) string {
	r.grantMu.RLock()
	defer r.grantMu.RUnlock()
	best := ""
	for _, grant := range r.grants {
		if pathContains(grant, path) && len(grant) > len(best) {
			best = grant
		}
	}
	return best
}

func (r *Registry) openFile(path string, flags int, perm os.FileMode) (*os.File, error) {
	if r.sandbox == nil {
		return os.OpenFile(path, flags, perm)
	}
	for _, protected := range r.protected {
		if path == protected {
			return nil, fmt.Errorf("path %q contains qcode configuration secrets and is not available to model tools", path)
		}
	}
	grant := r.matchingGrant(path)
	if grant == "" {
		return nil, os.ErrPermission
	}
	return secureOpen(grant, path, flags, perm)
}

func (r *Registry) mkdirAll(path string, perm os.FileMode) error {
	if r.sandbox == nil {
		return os.MkdirAll(path, perm)
	}
	grant := r.matchingGrant(path)
	if grant == "" {
		return os.ErrPermission
	}
	return secureMkdirAll(grant, path, perm)
}

// Both the before-image and the write must enforce shared-directory checks.
func (r *Registry) openMutationTarget(path string, write bool, perm os.FileMode) (*os.File, error) {
	if r.sandbox == nil && directTempPath(path) {
		return openTempTarget(path, write)
	}
	if write {
		return r.openFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	}
	return r.openFile(path, os.O_RDONLY, 0)
}

func (r *Registry) readFile(path string) ([]byte, error) {
	file, err := r.openMutationTarget(path, false, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(file)
}

func (r *Registry) writeFile(path string, data []byte, perm os.FileMode) error {
	file, err := r.openMutationTarget(path, true, perm)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func (r *Registry) requestDirectoryAccess(ctx context.Context, arguments json.RawMessage) (string, error) {
	var args struct {
		Path string `json:"path"`
	}
	if err := decode(arguments, &args); err != nil {
		return "", err
	}
	path := r.resolve(args.Path)
	canonical, err := canonicalTarget(path)
	if err != nil {
		return "", err
	}
	if r.isGranted(canonical) {
		return fmt.Sprintf("%s is already approved", args.Path), nil
	}
	if _, err := r.authorizePath(ctx, path); err != nil {
		return "", err
	}
	return fmt.Sprintf("granted read/write access to %s for this session", args.Path), nil
}

func (r *Registry) read(ctx context.Context, arguments json.RawMessage) (string, error) {
	var args readArgs
	if err := decode(arguments, &args); err != nil {
		return "", err
	}
	path, err := r.resolveFor(ctx, args.Path)
	if err != nil {
		return "", err
	}
	return r.readAt(ctx, path, args, nil)
}

func (r *Registry) readAt(ctx context.Context, path string, args readArgs, expected os.FileInfo) (string, error) {
	file, err := r.openReadTarget(path, expected)
	if err != nil {
		return "", err
	}
	defer file.Close()
	offset := int(args.Offset)
	if offset < 1 {
		offset = int(args.Line)
	}
	if offset < 1 {
		offset = 1
	}
	limit := int(args.Limit)
	if limit <= 0 {
		limit = 200
	}
	if limit > 2000 {
		limit = 2000
	}
	var out strings.Builder
	scanner := textScanner(file)
	var h hash.Hash
	if args.Anchors {
		h = anchorHash(path)
		scanner.Split(rawLine)
	}
	number, emitted := 0, 0
	for scanner.Scan() {
		number++
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if strings.IndexByte(scanner.Text(), 0) >= 0 {
			return "", errors.New("file appears to be binary; use view_image for supported image files")
		}
		if h != nil {
			h.Write(scanner.Bytes())
		}
		if number < offset {
			continue
		}
		var line string
		if h != nil {
			body, _ := splitLineEOL(scanner.Text())
			line = lineRef(h, number) + "\t" + body + "\n"
		} else {
			line = fmt.Sprintf("%6d\t%s\n", number, scanner.Text())
		}
		if emitted >= limit || out.Len()+len(line) > maxOutput-512 && emitted > 0 {
			fmt.Fprintf(&out, "[use offset=%d to continue]\n", number)
			return out.String(), nil
		}
		if len(line) > maxOutput-512 {
			return "", fmt.Errorf("line %d exceeds the output budget; use shell to extract a bounded portion of this line", number)
		}
		out.WriteString(line)
		emitted++
	}
	if err := scanner.Err(); err != nil {
		return out.String(), fmt.Errorf("read incomplete near line %d (maximum line size 1 MiB): %w", number+1, err)
	}
	if number < offset && !(number == 0 && offset == 1) {
		return "", fmt.Errorf("offset %d is beyond end of file (%d lines total)", offset, number)
	}
	return out.String(), nil
}

// Bound memory by line size rather than file size. Oversized lines produce an
// explicit incomplete-result error instead of silently excluding large files.
func textScanner(r io.Reader) *bufio.Scanner {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 64*1024), 1024*1024)
	return s
}

func (r *Registry) write(ctx context.Context, arguments json.RawMessage) (string, error) {
	result, err := r.writeDetailed(ctx, arguments)
	return result.Output, err
}

type writeArgs struct{ Path, Content string }

func (r *Registry) writeDetailed(ctx context.Context, arguments json.RawMessage) (ExecutionResult, error) {
	var args writeArgs
	if err := decode(arguments, &args); err != nil {
		return ExecutionResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return ExecutionResult{}, err
	}
	path, err := r.resolveForWrite(ctx, args.Path)
	if err != nil {
		return ExecutionResult{}, err
	}
	return r.writeAt(ctx, path, args)
}

func (r *Registry) writeAt(ctx context.Context, path string, args writeArgs) (ExecutionResult, error) {
	before, readErr := r.readFile(path)
	existed := readErr == nil
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return ExecutionResult{}, readErr
	}
	if err := r.mkdirAll(filepath.Dir(path), 0o755); err != nil {
		return ExecutionResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return ExecutionResult{}, err
	}
	if err := r.writeFile(path, []byte(args.Content), 0o644); err != nil {
		return ExecutionResult{}, err
	}
	return ExecutionResult{
		Output:       fmt.Sprintf("wrote %d bytes to %s", len(args.Content), args.Path),
		Diff:         unifiedDiff(args.Path, before, []byte(args.Content), existed),
		ChangedFiles: []string{r.changedFilePath(path)},
	}, nil
}

func (r *Registry) list(ctx context.Context, arguments json.RawMessage) (string, error) {
	var args listArgs
	if err := decode(arguments, &args); err != nil {
		return "", err
	}
	path, err := r.resolveFor(ctx, args.Path)
	if err != nil {
		return "", err
	}
	return r.listFiles(ctx, path, args, nil)
}

func (r *Registry) listAt(ctx context.Context, path, relativeTo string, expected os.FileInfo) (string, error) {
	directory, err := r.openReadTarget(path, expected)
	if err != nil {
		return "", err
	}
	defer directory.Close()
	entries, err := directory.ReadDir(-1)
	if err != nil {
		return "", err
	}
	items := make([]string, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		name := entry.Name()
		if relativeTo != "" {
			name = filepath.ToSlash(resultPath(relativeTo, filepath.Join(path, name)))
		}
		if entry.IsDir() {
			name += "/"
		}
		items = append(items, name)
	}
	sort.Strings(items)
	return truncate(strings.Join(items, "\n")), nil
}

func (r *Registry) search(ctx context.Context, arguments json.RawMessage) (string, error) {
	cwd := r.WorkingDirectory()
	var args searchArgs
	if err := decode(arguments, &args); err != nil {
		return "", err
	}
	re, err := regexp.Compile(args.Pattern)
	if err != nil {
		return "", fmt.Errorf("invalid pattern: %w", err)
	}
	path, err := r.resolveFor(ctx, args.Path)
	if err != nil {
		return "", err
	}
	return r.searchAt(ctx, cwd, path, args, re, nil)
}

func (r *Registry) searchAt(ctx context.Context, cwd, path string, args searchArgs, re *regexp.Regexp, expected os.FileInfo) (string, error) {
	if err := args.fileFilters.validate(); err != nil {
		return "", err
	}
	if args.MaxResults <= 0 {
		args.MaxResults = 100
	}
	if args.MaxResults > 1000 {
		args.MaxResults = 1000
	}
	if args.Offset < 0 {
		return "", errors.New("offset must be non-negative")
	}
	if args.ContextLines < 0 || args.ContextLines > 10 {
		return "", errors.New("context_lines must be 0-10")
	}
	var page contextPage
	var matches []string
	seen, size, skipped := 0, 0, 0
	more := false
	roots := r.inspectionRoots(args.Path, path)
	for _, path := range roots {
		err := filepath.WalkDir(path, func(file string, entry fs.DirEntry, walkErr error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if file == path && expected != nil {
				if walkErr != nil {
					return walkErr
				}
				info, err := entry.Info()
				if err != nil || !os.SameFile(expected, info) {
					return errors.New("search target changed after authorization")
				}
			}
			if walkErr != nil {
				skipped++
				return nil
			}
			if entry.IsDir() {
				if file != path && (args.skipDir(entry.Name()) || slices.Contains(roots, file)) {
					return filepath.SkipDir
				}
				return nil
			}
			if !args.matches(entry.Name()) {
				return nil
			}
			info, infoErr := entry.Info()
			if infoErr != nil || !info.Mode().IsRegular() {
				skipped++
				return nil
			}
			var target os.FileInfo
			if file == path {
				target = expected
			}
			input, readErr := r.openReadTarget(file, target)
			if readErr != nil {
				if target != nil {
					return readErr
				}
				skipped++
				return nil
			}
			defer input.Close()
			scanner := textScanner(input)
			number := 0
			var window searchWindow
			rel := resultPath(cwd, file)
			for scanner.Scan() {
				number++
				if err := ctx.Err(); err != nil {
					return err
				}
				line := scanner.Text()
				if strings.IndexByte(line, 0) >= 0 {
					skipped++
					return nil
				}
				hit := re.MatchString(line)
				if args.ContextLines > 0 {
					if hit {
						seen++
					}
					if !page.add(&window, args, rel, number, line, hit && seen > args.Offset) {
						return fs.SkipAll
					}
					continue
				}
				if hit {
					seen++
					if seen <= args.Offset {
						continue
					}

					if len(line) > 2048 {
						line = "[matching line text omitted: exceeds 2048 bytes; use read or shell for a bounded excerpt]"
					}
					match := rel + ":" + strconv.Itoa(number) + ":" + line
					if len(matches) >= args.MaxResults || size+len(match)+1 > maxOutput-512 {
						more = true
						return fs.SkipAll
					}
					matches = append(matches, match)
					size += len(match) + 1
				}
			}
			if page.more {
				return fs.SkipAll
			}
			if scanner.Err() != nil {
				skipped++
			}
			return nil
		})
		if err != nil {
			return "", err
		}
		if more || page.more {
			break
		}
	}
	count := len(matches)
	if args.ContextLines > 0 {
		matches = page.lines
		count = page.hits
		more = page.more
	}
	result := strings.Join(matches, "\n")
	if page.trimmed {
		result += "\n[context trimmed to fit output limit]"
	}
	if result == "" {
		result = "no matches"
	}
	if more {
		result += fmt.Sprintf("\n[more matches: repeat search with the same path and pattern and offset=%d; offsets count matching lines, not file lines]", args.Offset+count)
	}
	if skipped > 0 {
		result += fmt.Sprintf("\n[incomplete search: %d files or paths skipped or partially scanned (binary, non-regular, unreadable, or line exceeds 1 MiB); use shell for further inspection]", skipped)
	}
	return result, nil
}

func (r *Registry) shell(ctx context.Context, arguments json.RawMessage) (string, error) {
	var args struct {
		Command        string `json:"command"`
		TimeoutMS      int    `json:"timeout_ms"`
		OutputMode     string `json:"output_mode"`
		MaxOutputBytes *int   `json:"max_output_bytes"`
	}
	if err := decode(arguments, &args); err != nil {
		return "", err
	}
	output, err := newCapture(args.OutputMode, args.MaxOutputBytes)
	if err != nil {
		return "", err
	}
	if args.TimeoutMS <= 0 {
		args.TimeoutMS = 120000
	}
	if args.TimeoutMS > 600000 {
		args.TimeoutMS = 600000
	}
	commandCtx, cancel := context.WithTimeout(ctx, time.Duration(args.TimeoutMS)*time.Millisecond)
	defer cancel()
	var cmd *exec.Cmd
	cwd := r.WorkingDirectory()
	if r.sandbox != nil {
		r.toolMu.RLock()
		sandbox := *r.sandbox
		r.toolMu.RUnlock()
		cmd = sandbox.command(commandCtx, cwd, r.grantPaths(), args.Command)
	} else if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(commandCtx, "cmd.exe", "/d", "/s", "/c", args.Command)
	} else {
		cmd = exec.CommandContext(commandCtx, "/bin/sh", "-c", trackedShellCommand(args.Command))
	}
	// --new-session conflicts with placing bubblewrap itself in a process
	// group. --die-with-parent handles sandbox child cleanup instead.
	if r.sandbox == nil {
		configureShellCancellation(cmd)
	}
	if r.insecureSkipTLSVerify {
		cmd.Env = shellEnvironment()
	}
	cmd.Dir = cwd
	cmd.Stdout = output
	cmd.Stderr = output
	err = cmd.Run()
	text := output.String()
	if commandCtx.Err() == context.DeadlineExceeded {
		return text, fmt.Errorf("command timed out after %dms", args.TimeoutMS)
	}
	if err := ctx.Err(); err != nil {
		return text, err
	}
	if err != nil {
		if r.sandbox != nil {
			return text, fmt.Errorf("command failed: %w; if it needs a path outside approved directories, call request_directory_access and retry", err)
		}
		return text, fmt.Errorf("command failed: %w", err)
	}
	if text == "" {
		text = "command completed with no output"
	}
	return text, nil
}

func shellEnvironment() []string {
	values := os.Environ()
	configured := make(map[string]bool, len(insecureTLSEnvironment))
	for _, variable := range insecureTLSEnvironment {
		configured[variable.name] = true
	}
	result := make([]string, 0, len(values)+len(insecureTLSEnvironment))
	for _, value := range values {
		name, _, _ := strings.Cut(value, "=")
		if !configured[name] {
			result = append(result, value)
		}
	}
	for _, variable := range insecureTLSEnvironment {
		result = append(result, variable.name+"="+variable.value)
	}
	return result
}

// WorkspaceState captures only paths Git already considers changed. This
// keeps shell attribution cheap even in large repositories while detecting
// edits to files that were dirty before the command through size and mtime.
func (r *Registry) WorkspaceState(ctx context.Context) map[string]string {
	cwd := r.WorkingDirectory()
	rootCmd := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel")
	rootCmd.Dir = cwd
	rootData, err := rootCmd.Output()
	if err != nil {
		return nil
	}
	repoRoot := strings.TrimSuffix(strings.TrimSuffix(string(rootData), "\n"), "\r")
	cmd := exec.CommandContext(ctx, "git", "status", "--porcelain=v1", "-z", "--untracked-files=all")
	cmd.Dir = cwd
	data, err := cmd.Output()
	if err != nil {
		return nil
	}
	state := make(map[string]string)
	records := bytes.Split(data, []byte{0})
	for index := 0; index < len(records); index++ {
		record := records[index]
		if len(record) < 4 {
			continue
		}
		code := string(record[:2])
		path := string(record[3:])
		absolute := filepath.Join(repoRoot, filepath.FromSlash(path))
		state[r.changedFilePath(absolute)] = code + fileState(absolute)
		if (record[0] == 'R' || record[0] == 'C' || record[1] == 'R' || record[1] == 'C') && index+1 < len(records) {
			index++
			oldPath := string(records[index])
			if oldPath != "" {
				absolute := filepath.Join(repoRoot, filepath.FromSlash(oldPath))
				state[r.changedFilePath(absolute)] = code + fileState(absolute)
			}
		}
	}
	return state
}

func fileState(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		return ":missing"
	}
	return fmt.Sprintf(":%d:%d:%d", info.Size(), info.ModTime().UnixNano(), info.Mode())
}

type limitedBuffer struct {
	data    []byte
	omitted int
}

func (b *limitedBuffer) Write(data []byte) (int, error) {
	n := len(data)
	remaining := maxOutput - len(b.data)
	if remaining > 0 {
		if remaining > n {
			remaining = n
		}
		b.data = append(b.data, data[:remaining]...)
	}
	b.omitted += n - remaining
	return n, nil
}
func (b *limitedBuffer) String() string {
	result := string(b.data)
	if b.omitted > 0 {
		result += fmt.Sprintf("\n[truncated: %d bytes omitted]", b.omitted)
	}
	return result
}
func truncate(value string) string {
	if len(value) <= maxOutput {
		return value
	}
	return value[:maxOutput] + fmt.Sprintf("\n[truncated: %d bytes omitted]", len(value)-maxOutput)
}
