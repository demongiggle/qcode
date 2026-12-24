package agent

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"qcode/internal/llm"
	"qcode/internal/session"
	"qcode/internal/tools"
	"qcode/internal/trace"
)

type directoryCacheProvider struct{ capture79Provider }

func (*directoryCacheProvider) Kind() string { return "openai" }

func TestAgentAddsWorkingDirectoryDuringTask(t *testing.T) {
	root, extra := t.TempDir(), t.TempDir()
	r, err := tools.New(root)
	if err != nil {
		t.Fatal(err)
	}
	var confirmations int
	r.RegisterDirectoryAdditionTool(func(_ context.Context, path string) (bool, error) {
		confirmations++
		return path == extra, nil
	})
	args, _ := json.Marshal(map[string]string{"path": extra})
	call := llm.ToolCall{Name: "add_working_directory", Arguments: args}
	provider := &scriptedProvider{sequence: []llm.ToolCall{call}}
	a := New(provider, "model", r, trace.New(io.Discard, false), io.Discard, 4)
	if err := a.Run(t.Context(), "Include the other project in this session's working folders"); err != nil {
		t.Fatal(err)
	}
	if confirmations != 1 || len(provider.requests) != 2 {
		t.Fatal(confirmations, len(provider.requests))
	}
	first, next := provider.requests[0], provider.requests[1]
	if !hasSchema(first.Tools, call.Name) || !strings.Contains(first.Messages[0].Content, call.Name) {
		t.Fatal("missing directory registration instructions or tool")
	}
	if cwd, paths := a.WorkingDirectories(); cwd != root || !slices.Equal(paths, []string{root, extra}) ||
		!strings.Contains(next.Messages[0].Content, "Working directories (2)") || !strings.Contains(next.Messages[0].Content, extra) {
		t.Fatal("stale working directories after tool call", cwd, paths)
	}
	checkUnavailable := func() {
		t.Helper()
		req := a.prepareNormalRequest(t.Context(), "").Request
		if hasSchema(req.Tools, call.Name) || strings.Contains(req.Messages[0].Content, call.Name) {
			t.Fatal("unavailable registration tool advertised")
		}
		if _, err := a.executeDetailed(t.Context(), call); err == nil {
			t.Fatal("unavailable registration tool executed")
		}
	}
	a.SetPlanMode(true)
	checkUnavailable()
	a.SetSkillPlanMode(true)
	checkUnavailable()
	a.SetSkillPlanMode(false)
	a.ToggleTool(call.Name, false)
	checkUnavailable()
}

func TestDirectoryContextUpdatesPreserveCachedPrefix(t *testing.T) {
	root, extra := t.TempDir(), t.TempDir()
	r, _ := tools.New(root)
	a := New(&directoryCacheProvider{}, "model", r, trace.New(io.Discard, false), io.Discard, 4)
	prepare := func() preparedRequest { return a.prepareNormalRequest(t.Context(), "") }
	first := prepare()
	if !strings.Contains(first.chatGPTContext.last.cwd, "/dirs add <path>") {
		t.Fatal("single-directory context omitted the local registration command")
	}
	a.chatGPTContext = first.chatGPTContext
	a.updateCalibration(first, &llm.Usage{InputTokens: llm.IntPtr(123)})
	commit, err := a.PrepareDirectoryAddition(t.Context(), []string{extra}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := commit(); err != nil || a.prepared.valid || a.calibration.valid {
		t.Fatal("stale estimate after registration", err)
	}
	second := prepare()
	n := len(first.Request.Messages)
	if first.PrefixHash == second.PrefixHash || first.Request.Responses.PromptCacheKey != second.Request.Responses.PromptCacheKey ||
		len(second.Request.Messages) != n+1 || !stablePrefixEqual(first.Request.Messages, second.Request.Messages[:n]) {
		t.Fatal("expected only an append-only directory update")
	}
	delta := second.Request.Messages[n]
	for _, want := range []string{"Working directories (2)", root + `" (active)`, extra, "Relative paths and shell commands", "/dirs add <path>"} {
		if delta.Role != "developer" || !strings.Contains(delta.Content, want) {
			t.Fatal(delta)
		}
	}
	a.chatGPTContext = second.chatGPTContext
	if next := prepare(); !stablePrefixEqual(second.Request.Messages, next.Request.Messages) {
		t.Fatal("unchanged collection repeated the update")
	}
	directoryCall(t, a, extra)
	third := prepare()
	if !strings.Contains(third.Request.Messages[n+1].Content, extra+`" (active)`) {
		t.Fatal("active marker not refreshed")
	}
	if err := a.RemoveWorkingDirectories(1); err != nil || a.prepared.valid {
		t.Fatal(err)
	}
	if strings.Contains(a.messages[0].Content, root) || strings.Contains(a.messages[0].Content, extra) {
		t.Fatal("directory context persisted into durable history")
	}
}

func TestDirectoryCollectionInheritanceAndIdleSettings(t *testing.T) {
	root, api, temporary := t.TempDir(), t.TempDir(), t.TempDir()
	m, _ := newDirectoryManager(t, root, tools.Options{})
	main, _ := m.Agent("main")
	commit, err := main.PrepareDirectoryAddition(t.Context(), []string{api}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rev, _ := m.ConfigurationRevision("main")
	if err := m.ApplySettings("main", rev, func(session.AgentSettings) error { return commit() }); err != nil {
		t.Fatal(err)
	}
	if err := m.ApplySettings("main", rev, func(session.AgentSettings) error { return main.ClearWorkingDirectories() }); err == nil {
		t.Fatal("accepted stale settings")
	}
	child, err := m.CreateInheritedAt(t.Context(), "main", "", temporary)
	if err != nil {
		t.Fatal(err)
	}
	worker, _ := m.Agent(child.ID)
	if active, paths := worker.WorkingDirectories(); active != temporary || !slices.Equal(paths, []string{root, api, temporary}) {
		t.Fatal(active, paths)
	}
	if err := worker.ClearWorkingDirectories(); err != nil {
		t.Fatal(err)
	}
	if _, paths := main.WorkingDirectories(); !slices.Equal(paths, []string{root, api}) {
		t.Fatal("shared directory state", paths)
	}
	saved, _ := m.SaveAgents()
	restored, _ := tools.New(root)
	resumed := New(&resumeProvider{}, "model", restored, trace.New(io.Discard, false), io.Discard, 4)
	if err := resumed.RestoreState(saved[0].State); err != nil {
		t.Fatal(err)
	}
	if _, paths := resumed.WorkingDirectories(); !slices.Equal(paths, []string{root, api}) {
		t.Fatal("checkpoint lost registration", paths)
	}
	if err := m.Reset("main"); err != nil {
		t.Fatal(err)
	}
	if _, paths := main.WorkingDirectories(); !slices.Equal(paths, []string{root}) {
		t.Fatal("/new retained directories", paths)
	}
}

func TestAgentDirectorySharing(t *testing.T) {
	foo, bar := t.TempDir(), t.TempDir()
	m, registries := newDirectoryManager(t, foo, tools.Options{})
	child, err := m.CreateInherited("main", "")
	if err != nil {
		t.Fatal(err)
	}
	main, _ := m.Agent("main")
	helper, _ := m.Agent(child.ID)
	if _, err := m.SubmitAndWait(t.Context(), child.ID, "shared skeleton"); err != nil {
		t.Fatal(err)
	}
	commit, err := helper.PrepareDirectoryAddition(t.Context(), []string{bar}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := commit(); err != nil {
		t.Fatal(err)
	}
	directoryCall(t, helper, bar)
	if _, err := m.SubmitAndWait(t.Context(), child.ID, "confidential"); err != nil {
		t.Fatal(err)
	}
	if history := m.SaveWorkHistory(); len(history.Records) != 2 || history.Records[0].HelperOnly || !history.Records[1].HelperOnly {
		t.Fatal("incorrect history visibility", history)
	}
	if _, dirs := main.WorkingDirectories(); !slices.Equal(dirs, []string{foo}) {
		t.Fatal("main gained private root")
	}
	m.mu.Lock()
	worker := m.sessions[child.ID]
	worker.summary.CurrentTask = "confidential"
	worker.summary.LastOutcome = "confidential"
	worker.summary.Error = "confidential"
	worker.summary.ChangedFiles = []string{bar}
	worker.summary.Progress = &session.Progress{Summary: "confidential"}
	m.mu.Unlock()
	toolset := main.tools.(*managedToolset)
	if toolset.TaskContext("confidential") != "" || !hasSchema(main.enabledSchemas(), "search_agent_work") {
		t.Fatal("private history exposed")
	}
	if result, err := main.executeDetailed(t.Context(), llm.ToolCall{Name: "search_agent_work", Arguments: json.RawMessage(`{}`)}); err != nil || !strings.Contains(result.Output, "shared skeleton") || strings.Contains(result.Output, "confidential") {
		t.Fatal("unexpected work search", result, err)
	}
	list, err := toolset.listAgents()
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{m.RosterContext(), list.Output} {
		if strings.Contains(text, bar) || strings.Contains(text, "confidential") || !strings.Contains(text, child.ID) {
			t.Fatal(text)
		}
	}
	m.mu.Lock()
	// Keep main busy so we can inspect exactly what will enter model context.
	parent := m.sessions["main"]
	parent.active = &promptRequest{}
	m.enqueueDelegationCallbackLocked(&promptRequest{source: delegationSource, targetID: child.ID, id: "delegated"}, "completed", "Implemented using "+bar, "", []string{"shared.go", filepath.Join(bar, "private.txt")}, 0)
	parent.active = nil
	pending := parent.queue
	parent.queue = nil
	m.mu.Unlock()
	if len(pending) != 1 {
		t.Fatal("missing callback")
	}
	reply, files := pending[0].prompt, pending[0].files
	if !slices.Equal(files, []string{"shared.go"}) || strings.Contains(reply, bar) || !strings.Contains(reply, "Implemented") {
		t.Fatal(files, reply)
	}
	if _, err := registries[child.ID].Execute(t.Context(), llm.ToolCall{Name: "write", Arguments: json.RawMessage(`{"path":"not-shared","content":"private"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := main.executeDetailed(t.Context(), llm.ToolCall{Name: "read", Arguments: json.RawMessage(`{"path":"not-shared"}`)}); err == nil {
		t.Fatal("main saw private file")
	}
}
