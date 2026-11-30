package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"qcode/internal/llm"
	"qcode/internal/prompt"
	"qcode/internal/session"
)

func (m *AgentManager) WrapToolset(id string, base Toolset, main bool) Toolset {
	return &managedToolset{manager: m, id: id, base: base, main: main}
}

type managedToolset struct {
	manager *AgentManager
	id      string
	base    Toolset
	main    bool
}

func (t *managedToolset) ResetSession() {
	if resetter, ok := t.base.(interface{ ResetSession() }); ok {
		resetter.ResetSession()
	}
}

func (t *managedToolset) ToolNames() []string {
	if configurable, ok := t.base.(interface{ ToolNames() []string }); ok {
		return configurable.ToolNames()
	}
	tools := t.base.Schemas()
	names := make([]string, len(tools))
	for i, tool := range tools {
		names[i] = tool.Name
	}
	return names
}

func (t *managedToolset) ToggleTool(name string, enabled bool) {
	if configurable, ok := t.base.(interface {
		EnableTool(string)
		DisableTool(string)
	}); ok {
		if enabled {
			configurable.EnableTool(name)
		} else {
			configurable.DisableTool(name)
		}
	}
}

func (t *managedToolset) ToolEnabled(name string) bool {
	if configurable, ok := t.base.(interface{ IsToolEnabled(string) bool }); ok {
		return configurable.IsToolEnabled(name)
	}
	for _, tool := range t.base.EnabledSchemas() {
		if tool.Name == name {
			return true
		}
	}
	return false
}

func (t *managedToolset) Schemas() []llm.Tool {
	tools := t.base.Schemas()
	if t.main {
		tools = append(tools, managerSchemas()...)
	}
	return tools
}

func (t *managedToolset) EnabledSchemas() []llm.Tool {
	tools := t.base.EnabledSchemas()
	if t.main {
		tools = append(tools, managerSchemas()...)
	}
	return tools
}

func (t *managedToolset) ExecuteDetailed(ctx context.Context, call llm.ToolCall) (llm.ToolResult, error) {
	if t.main {
		switch call.Name {
		case "list_agents":
			return t.listAgents()
		case "list_allow_agent_models":
			return t.listAllowedAgentModels(ctx, call.Arguments)
		case "create_agent":
			return t.createAgent(ctx, call.Arguments)
		case "delegate_task":
			return t.delegate(ctx, call.Arguments)
		case "close_agent":
			return t.closeAgent(ctx, call.Arguments)
		case "search_agent_work":
			return t.searchWork(call.Arguments)
		case "consult_agents":
			return t.consult(ctx, call.Arguments)
		}
	}
	mutating := call.Name == "write" || call.Name == "edit" || call.Name == "shell"
	if mutating {
		t.manager.workspace.Lock()
		defer t.manager.workspace.Unlock()
	}
	var before map[string]string
	tracker, tracksWorkspace := t.base.(interface {
		WorkspaceState(context.Context) map[string]string
	})
	if call.Name == "shell" && tracksWorkspace {
		before = tracker.WorkspaceState(ctx)
	}
	result, err := t.base.ExecuteDetailed(ctx, call)
	if call.Name == "shell" && tracksWorkspace {
		// A cancelled command can already have changed files. Attribution must
		// outlive caller cancellation, while remaining bounded before run exit.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		result.ChangedFiles = append(result.ChangedFiles, changedStateFiles(before, tracker.WorkspaceState(cleanupCtx))...)
		cancel()
	}
	if len(result.ChangedFiles) > 0 {
		t.manager.AddChangedFiles(t.id, result.ChangedFiles...)
	}
	return result, err
}

func changedStateFiles(before, after map[string]string) []string {
	if before == nil || after == nil {
		return nil
	}
	// Values are a 2-char git status code plus a working-tree fingerprint
	// (":size:mtime:mode" or ":missing"). Only the fingerprint reflects
	// actual content edits: a pure `git add` flips only the status code,
	// and a pure `git commit`/`stash`/`reset` makes entries disappear while
	// leaving working-tree files untouched. Neither is a content edit worth
	// attributing (and the latter falsely retriggered autoreview on
	// commit-only tasks), so both are skipped.
	changed := make([]string, 0)
	for path, afterVal := range after {
		beforeVal, ok := before[path]
		if !ok {
			// Newly dirty (edited, created, or deleted on disk).
			changed = append(changed, path)
			continue
		}
		if workspaceFingerprint(beforeVal) != workspaceFingerprint(afterVal) {
			changed = append(changed, path)
		}
	}
	sort.Strings(changed)
	return changed
}

// workspaceFingerprint strips the 2-char git status code, leaving the
// working-tree fingerprint used to detect real content edits.
func workspaceFingerprint(state string) string {
	if len(state) >= 2 {
		return state[2:]
	}
	return state
}

func (t *managedToolset) listAgents() (llm.ToolResult, error) {
	list := t.manager.List()
	for i := range list {
		list[i].LastOutcome = ""
		list[i].ChangedFiles = nil
		list[i].Error = truncateUTF8(list[i].Error, 160)
	}
	data, _ := json.Marshal(list)
	return llm.ToolResult{Output: string(data)}, nil
}

func (t *managedToolset) listAllowedAgentModels(ctx context.Context, arguments json.RawMessage) (llm.ToolResult, error) {
	var args struct {
		Role string `json:"role"`
	}
	if len(arguments) != 0 {
		if err := json.Unmarshal(arguments, &args); err != nil {
			return llm.ToolResult{}, fmt.Errorf("invalid list_allow_agent_models arguments: %w", err)
		}
	}
	roleFilter := strings.ToLower(strings.TrimSpace(args.Role))
	if roleFilter != "" && roleFilter != "smart" && roleFilter != "balanced" && roleFilter != "cheap" {
		return llm.ToolResult{}, fmt.Errorf("invalid list_allow_agent_models.role %q (want smart, balanced, or cheap)", args.Role)
	}
	parent, ok := t.manager.Agent(t.id)
	if !ok {
		return llm.ToolResult{}, fmt.Errorf("unknown agent %q", t.id)
	}
	entries := t.manager.AllowedAgentModels()
	views := make([]AllowedAgentView, 0, len(entries))
	type resolved struct {
		p   llm.Provider
		err error
	}
	backends := map[string]resolved{}
	for _, entry := range entries {
		if roleFilter != "" && entry.Role != roleFilter {
			continue
		}
		r, exists := backends[entry.Provider]
		if !exists {
			if entry.Provider == parent.provider.Name() {
				r.p = parent.provider
			} else {
				t.manager.mu.RLock()
				resolver := t.manager.providerResolver
				t.manager.mu.RUnlock()
				if resolver == nil {
					r.err = fmt.Errorf("provider preparation unavailable")
				} else {
					lookup, cancel := context.WithTimeout(ctx, 30*time.Second)
					r.p, _, r.err = resolver(lookup, entry.Provider, nil)
					cancel()
				}
			}
			if r.err == nil && r.p != nil {
				if lister, ok := r.p.(llm.ModelLister); ok {
					lookup, cancel := context.WithTimeout(ctx, 30*time.Second)
					_, r.err = lister.Models(lookup)
					cancel()
				}
			}
			backends[entry.Provider] = r
		}
		view := AllowedAgentView{Provider: entry.Provider, Model: entry.Model, Role: entry.Role, ThinkingLevels: []string{}, Available: r.err == nil && r.p != nil}
		if view.Available {
			c := thinkingCapability(r.p, entry.Model)
			view.ThinkingLevels = append(view.ThinkingLevels, c.Levels...)
			view.ThinkingDefault = c.Default
		} else if r.err != nil {
			view.UnavailableReason = r.err.Error()
		}
		views = append(views, view)
	}
	if views == nil {
		views = []AllowedAgentView{}
	}
	data, _ := json.Marshal(views)
	return llm.ToolResult{Output: string(data)}, nil
}

func (t *managedToolset) createAgent(ctx context.Context, arguments json.RawMessage) (llm.ToolResult, error) {
	var args struct {
		Provider      string  `json:"provider"`
		Model         string  `json:"model"`
		Task          string  `json:"task"`
		Cwd           *string `json:"cwd"`
		ThinkingLevel string  `json:"thinking_level"`
	}
	if err := json.Unmarshal(arguments, &args); err != nil {
		return llm.ToolResult{}, fmt.Errorf("invalid create_agent arguments: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return llm.ToolResult{}, err
	}
	parent, ok := t.manager.Agent(t.id)
	if !ok {
		return llm.ToolResult{}, fmt.Errorf("unknown agent %q", t.id)
	}
	backend, err := t.manager.Backend(t.id)
	if err != nil {
		return llm.ToolResult{}, err
	}
	provider := strings.TrimSpace(args.Provider)
	if provider == "" {
		provider = backend.Provider
	}
	model := strings.TrimSpace(args.Model)
	roster := t.manager.AllowedAgentModels()
	if len(roster) == 0 {
		if model == "" {
			model = parent.model
		}
		if provider != backend.Provider || model != parent.model {
			return llm.ToolResult{}, fmt.Errorf("empty curated roster: use main's current provider and model")
		}
	} else {
		allowed := false
		for _, row := range roster {
			if row.Provider == provider && row.Model == model {
				allowed = true
				break
			}
		}
		if !allowed {
			return llm.ToolResult{}, fmt.Errorf("choose an explicit provider/model pair from list_allow_agent_models")
		}
	}
	if provider != backend.Provider {
		backend = CreationBackend{Provider: provider, ResolveProfile: true}
	}
	backend.Context = ctx
	cwd := ""
	if args.Cwd != nil {
		cwd = *args.Cwd
		if cwd == "" {
			return llm.ToolResult{}, fmt.Errorf("create_agent.cwd must name an existing directory")
		}
	}
	thinking := strings.ToLower(strings.TrimSpace(args.ThinkingLevel))
	t.manager.mu.RLock()
	hasFactory := t.manager.providerFactory != nil
	t.manager.mu.RUnlock()
	var selected []CreationBackend
	if hasFactory {
		selected = []CreationBackend{backend}
	} else if provider != parent.provider.Name() {
		return llm.ToolResult{}, fmt.Errorf("provider-aware agent factory is not configured")
	}
	summary, err := t.manager.CreateInheritedWithThinking(ctx, t.id, model, thinking, cwd, selected...)
	if err != nil {
		return llm.ToolResult{}, err
	}
	task := strings.TrimSpace(args.Task)
	if task == "" {
		if thinking != "" {
			return llm.ToolResult{Output: fmt.Sprintf("created agent %s using model %q with thinking_level %q; no task assigned", summary.ID, summary.Provider+"/"+summary.Model, thinking)}, nil
		}
		return llm.ToolResult{Output: fmt.Sprintf("created agent %s using model %q; no task assigned", summary.ID, summary.Provider+"/"+summary.Model)}, nil
	}
	submission, err := t.manager.SubmitPrompt(session.PromptSubmission{AgentID: summary.ID, Prompt: task, Intent: session.IntentQueue, Source: "delegation", Actor: t.id})
	if err != nil {
		return llm.ToolResult{
			Output: fmt.Sprintf("created agent %s using model %q, but task assignment failed; the agent remains idle and can be retried with delegate_task", summary.ID, summary.Provider+"/"+summary.Model),
		}, fmt.Errorf("assign task to newly created agent %s: %w", summary.ID, err)
	}
	if thinking != "" {
		return llm.ToolResult{Output: fmt.Sprintf("created agent %s using model %q with thinking_level %q and accepted task asynchronously; request_id=%s; queue_position=%d", summary.ID, summary.Provider+"/"+summary.Model, thinking, submission.RequestID, submission.QueuePosition), EndTurn: true}, nil
	}
	return llm.ToolResult{Output: fmt.Sprintf("created agent %s using model %q and accepted task asynchronously; request_id=%s; queue_position=%d", summary.ID, summary.Provider+"/"+summary.Model, submission.RequestID, submission.QueuePosition), EndTurn: true}, nil
}

func (t *managedToolset) delegate(ctx context.Context, arguments json.RawMessage) (llm.ToolResult, error) {
	var args struct {
		AgentID string `json:"agent_id"`
		Prompt  string `json:"prompt"`
	}
	if err := json.Unmarshal(arguments, &args); err != nil {
		return llm.ToolResult{}, fmt.Errorf("invalid delegate_task arguments: %w", err)
	}
	if args.AgentID == "main" {
		return llm.ToolResult{}, fmt.Errorf("main agent cannot delegate to itself")
	}
	if err := ctx.Err(); err != nil {
		return llm.ToolResult{}, err
	}
	submission, err := t.manager.SubmitPrompt(session.PromptSubmission{AgentID: args.AgentID, Prompt: args.Prompt, Intent: session.IntentQueue, Source: "delegation", Actor: t.id})
	if err != nil {
		return llm.ToolResult{}, err
	}
	return llm.ToolResult{Output: fmt.Sprintf("task accepted by %s; request_id=%s; queue_position=%d", args.AgentID, submission.RequestID, submission.QueuePosition), EndTurn: true}, nil
}

func (t *managedToolset) closeAgent(ctx context.Context, arguments json.RawMessage) (llm.ToolResult, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(arguments, &fields); err != nil {
		return llm.ToolResult{}, fmt.Errorf("invalid close_agent arguments: %w", err)
	}
	if len(fields) != 1 || fields["agent_id"] == nil {
		return llm.ToolResult{}, fmt.Errorf("close_agent requires only agent_id")
	}
	var agentID string
	if err := json.Unmarshal(fields["agent_id"], &agentID); err != nil {
		return llm.ToolResult{}, fmt.Errorf("invalid close_agent.agent_id: %w", err)
	}
	if strings.TrimSpace(agentID) == "" {
		return llm.ToolResult{}, fmt.Errorf("close_agent.agent_id must be a nonempty string")
	}
	if err := ctx.Err(); err != nil {
		return llm.ToolResult{}, err
	}
	id := strings.TrimSpace(agentID)
	if err := t.manager.close(ctx, id); err != nil {
		return llm.ToolResult{}, err
	}
	if summary, err := t.manager.Summary(id); err == nil && summary.Status == StatusClosing {
		return llm.ToolResult{Output: fmt.Sprintf("agent %s closure accepted; cancellation pending", id)}, nil
	}
	return llm.ToolResult{Output: fmt.Sprintf("agent %s closed", id)}, nil
}

func managerSchemas() []llm.Tool {
	stringField := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	object := func(properties map[string]any, required ...string) map[string]any {
		if properties == nil {
			properties = map[string]any{}
		}
		// DeepSeek V4.1 validates function schemas strictly: `required: null`
		// is invalid even for a parameterless tool such as list_agents.
		if required == nil {
			required = []string{}
		}
		return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
	}
	return []llm.Tool{
		{Name: "search_agent_work", Description: prompt.SearchAgentWorkTool, Parameters: object(map[string]any{"query": stringField(prompt.AgentWorkQueryParameter), "agent_id": stringField(prompt.AgentIDParameter), "offset": map[string]any{"type": "integer", "minimum": 0}}, "query")},
		{Name: "consult_agents", Description: prompt.ConsultAgentsTool, Parameters: object(map[string]any{"requests": map[string]any{"type": "array", "minItems": 1, "maxItems": DefaultMaxAgents - 1, "items": object(map[string]any{"agent_id": stringField(prompt.AgentIDParameter), "prompt": stringField(prompt.AgentPromptParameter)}, "agent_id", "prompt")}}, "requests")},
		{Name: "list_agents", Description: prompt.ListAgentsTool, Parameters: object(nil)},
		{Name: "list_allow_agent_models", Description: prompt.ListAllowedAgentModelsTool, Parameters: object(map[string]any{"role": stringField(prompt.AgentRoleParameter)})},
		{Name: "create_agent", Description: prompt.CreateAgentTool, Parameters: object(map[string]any{"provider": stringField("Provider ID from list_allow_agent_models; omitted uses main provider"), "model": stringField(prompt.AgentModelParameter), "task": stringField(prompt.AgentPromptParameter), "cwd": stringField(prompt.WorkingDirectoryParameter), "thinking_level": stringField(prompt.AgentThinkingParameter)})},
		{Name: "delegate_task", Description: prompt.DelegateTaskTool, Parameters: object(map[string]any{"agent_id": stringField(prompt.AgentIDParameter), "prompt": stringField(prompt.AgentPromptParameter)}, "agent_id", "prompt")},
		{Name: "close_agent", Description: prompt.CloseAgentTool, Parameters: object(map[string]any{"agent_id": stringField(prompt.AgentIDParameter)}, "agent_id")},
	}
}
