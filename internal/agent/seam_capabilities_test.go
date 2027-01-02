package agent

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"qcode/internal/llm"
	"qcode/internal/session"
	"qcode/internal/tools"
	"qcode/internal/trace"
)

type stubWorkspaceSkillLoader struct {
	bodies     map[string]string
	toolNames  map[string]string
	wsState    map[string]string
	taskCtxOut string
}

func (s *stubWorkspaceSkillLoader) Load(name string) (string, error) {
	if body, ok := s.bodies[name]; ok {
		return body, nil
	}
	return "", os.ErrNotExist
}

type stubExtendedToolset struct {
	*tools.Registry
	displayNames map[string]string
	wsState      map[string]string
	taskCtx      string
}

func (s *stubExtendedToolset) ToolDisplayName(name string) string {
	if d, ok := s.displayNames[name]; ok {
		return d
	}
	return s.Registry.ToolDisplayName(name)
}

func (s *stubExtendedToolset) WorkspaceState(ctx context.Context) map[string]string {
	if s.wsState != nil {
		return s.wsState
	}
	return s.Registry.WorkspaceState(ctx)
}

func (s *stubExtendedToolset) TaskContext(text string) string {
	return s.taskCtx + ":" + text
}

func TestWrapperChainForwardsCapabilitiesEndToEnd(t *testing.T) {
	root := t.TempDir()
	if canonical, err := filepath.EvalSymlinks(root); err == nil {
		root = canonical
	}
	subDir := filepath.Join(root, "subpkg")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}

	skills := &stubWorkspaceSkillLoader{bodies: map[string]string{"demo-skill": "# Demo Skill Body"}}
	registry, err := tools.NewWithOptions(root, tools.Options{Skills: skills})
	if err != nil {
		t.Fatal(err)
	}
	extBase := &stubExtendedToolset{
		Registry:     registry,
		displayNames: map[string]string{"mcp__hash": "greeter.hello"},
		wsState:      map[string]string{"a.go": " M:10:100:0644"},
		taskCtx:      "base-ctx",
	}

	manager := NewAgentManager(context.Background(), 4)
	t.Cleanup(manager.Shutdown)

	managed := manager.WrapToolset("main", extBase, true).(*managedToolset)
	a := New(&fakeProvider{}, "test-model", managed, trace.New(io.Discard, false), io.Discard, 5)
	mode := &modeToolset{base: managed, owner: a}

	// 1. Display name & skill loading on managedToolset
	if got := managed.ToolDisplayName("mcp__hash"); got != "greeter.hello" {
		t.Fatalf("ToolDisplayName = %q, want greeter.hello", got)
	}
	if body, err := managed.LoadSkill("demo-skill"); err != nil || body != "# Demo Skill Body" {
		t.Fatalf("LoadSkill = (%q, %v)", body, err)
	}

	// 2. Schemas & EnabledSchemas across Act, Plan, and SkillPlan modes
	actSchemas := mode.Schemas()
	if !hasTool(actSchemas, "write") || !hasTool(actSchemas, "create_agent") {
		t.Fatalf("ModeAct schemas missing write or create_agent")
	}

	a.SetPlanMode(true)
	planSchemas := mode.Schemas()
	planEnabled := mode.EnabledSchemas()
	if hasTool(planSchemas, "write") || hasTool(planEnabled, "shell") || !hasTool(planSchemas, "propose_plan") || !hasTool(planEnabled, "ask_questions") {
		t.Fatalf("ModePlan schema filtering broken: schemas=%d enabled=%d", len(planSchemas), len(planEnabled))
	}
	if names := mode.ToolNames(); slices.Contains(names, "write") || !slices.Contains(names, "propose_plan") || !slices.Contains(names, "read") {
		t.Fatalf("ModePlan ToolNames = %v", names)
	}
	// Disabling a write tool in Plan mode must be ignored by modeToolset, whereas disabling read forwards.
	mode.ToggleTool("write", false)
	if !registry.ToolEnabled("write") {
		t.Fatal("Plan mode modeToolset.ToggleTool mutated forbidden write tool")
	}
	if mode.ToolEnabled("write") || !mode.ToolEnabled("propose_plan") || !mode.ToolEnabled("ask_questions") {
		t.Fatal("Plan mode modeToolset.ToolEnabled mismatch")
	}
	mode.ToggleTool("read", false)
	if mode.ToolEnabled("read") || registry.ToolEnabled("read") || hasTool(mode.EnabledSchemas(), "read") {
		t.Fatal("modeToolset.ToggleTool(read, false) did not forward through managedToolset to Registry")
	}
	mode.ToggleTool("read", true)

	a.SetSkillPlanMode(true)
	if !hasTool(mode.EnabledSchemas(), "propose_skill") || hasTool(mode.EnabledSchemas(), "propose_plan") || !mode.ToolEnabled("propose_skill") {
		t.Fatal("ModeSkillPlan schemas/ToolEnabled mismatch")
	}
	if names := mode.ToolNames(); !slices.Contains(names, "propose_skill") || slices.Contains(names, "propose_plan") {
		t.Fatalf("ModeSkillPlan ToolNames = %v", names)
	}
	a.SetSkillPlanMode(false)

	// 3. Working directory validation, change, persistence, warnings, and reset through full chain
	if got := mode.WorkingDirectory(); got != root {
		t.Fatalf("initial WorkingDirectory = %q, want %q", got, root)
	}
	validated, err := mode.ValidateWorkingDirectory(context.Background(), "subpkg")
	if err != nil || validated != subDir {
		t.Fatalf("ValidateWorkingDirectory = (%q, %v), want %q", validated, err, subDir)
	}
	changed, err := mode.ChangeWorkingDirectory(context.Background(), subDir)
	if err != nil || changed != subDir || mode.WorkingDirectory() != subDir {
		t.Fatalf("ChangeWorkingDirectory = (%q, %v), wd=%q", changed, err, mode.WorkingDirectory())
	}

	mode.ToggleTool("web_fetch", false)
	savedTools := mode.SaveTools()
	if len(savedTools) == 0 {
		t.Fatal("modeToolset.SaveTools returned empty payload")
	}

	// ResetSession through modeToolset -> managedToolset -> Registry restores root cwd & default tool toggles.
	mode.ResetSession()
	if got := mode.WorkingDirectory(); got != root {
		t.Fatalf("WorkingDirectory after ResetSession = %q, want %q", got, root)
	}
	if !mode.ToolEnabled("web_fetch") {
		t.Fatal("web_fetch remained disabled after ResetSession")
	}

	// RestoreTools & RestoreWarnings through modeToolset -> managedToolset -> Registry
	if err := mode.RestoreTools(savedTools); err != nil {
		t.Fatalf("RestoreTools error = %v", err)
	}
	if mode.WorkingDirectory() != subDir || mode.ToolEnabled("web_fetch") {
		t.Fatalf("RestoreTools did not restore cwd=%q or disabled web_fetch", mode.WorkingDirectory())
	}
	managed.AddRestoreWarning("custom restore warning")
	if warnings := mode.RestoreWarnings(); !slices.Contains(warnings, "custom restore warning") {
		t.Fatalf("RestoreWarnings = %v, missing custom warning", warnings)
	}
	// Also exercise RestoreToolSelections on managedToolset directly
	mode.ToggleTool("web_fetch", true)
	if err := managed.RestoreToolSelections(savedTools); err != nil {
		t.Fatalf("RestoreToolSelections error = %v", err)
	}
	if mode.ToolEnabled("web_fetch") {
		t.Fatal("RestoreToolSelections did not restore tool toggle")
	}

	// 4. TaskContext & WorkspaceState forwarding via public RestoreWorkHistory
	manager.SetFactory(func(id, name, model string, main bool) (*Agent, error) {
		return New(&fakeProvider{}, model, extBase, trace.New(io.Discard, false), io.Discard, 2), nil
	})
	worker, err := manager.Create("test-model")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.RestoreWorkHistory(&session.WorkHistory{
		NextRequestID: 1,
		Records: []session.WorkRecord{{
			RequestID:    "request-1",
			AgentID:      worker.ID,
			AgentName:    "worker",
			Model:        "model",
			Source:       "user",
			Prompt:       "investigate auth token refresh",
			Status:       string(StatusCompleted),
			Response:     "refreshed token cleanly",
			ChangedFiles: []string{"auth.go"},
		}},
	}); err != nil {
		t.Fatalf("RestoreWorkHistory error = %v", err)
	}
	if ctxText := mode.TaskContext("auth token"); !strings.Contains(ctxText, "auth.go") {
		t.Fatalf("modeToolset.TaskContext did not forward to managedToolset work journal: %q", ctxText)
	}
	// Direct modeToolset over extBase also forwards WorkspaceState and TaskContext.
	directMode := &modeToolset{base: extBase, owner: a}
	if ws := directMode.WorkspaceState(context.Background()); ws["a.go"] != " M:10:100:0644" {
		t.Fatalf("modeToolset.WorkspaceState = %v", ws)
	}
	if tc := directMode.TaskContext("query"); tc != "base-ctx:query" {
		t.Fatalf("direct modeToolset.TaskContext = %q", tc)
	}
}

func TestAgentRunShellAndResetForPlanExecution(t *testing.T) {
	root := t.TempDir()
	if gitPath, err := exec.LookPath("git"); err == nil {
		cmd := exec.Command(gitPath, "init", root)
		_ = cmd.Run()
	}
	registry, err := tools.New(root)
	if err != nil {
		t.Fatal(err)
	}
	a := New(&fakeProvider{}, "model-v1", registry, trace.New(io.Discard, false), io.Discard, 6)
	a.SetUnicode(false)
	a.SetTaskIndicator(false)

	// 1. RunShell executes in Act mode, respects PlanMode read-only gate, and respects disabled shell tool.
	out, err := a.RunShell(context.Background(), "printf 'shell-ok'")
	if err != nil || !strings.Contains(out, "shell-ok") {
		t.Fatalf("RunShell output = %q, err = %v", out, err)
	}

	a.SetPlanMode(true)
	if _, err := a.RunShell(context.Background(), "printf 'blocked'"); err == nil || !strings.Contains(err.Error(), "Plan mode") {
		t.Fatalf("expected Plan mode to block RunShell, got err = %v", err)
	}
	a.SetPlanMode(false)

	a.ToggleTool("shell", false)
	if _, err := a.RunShell(context.Background(), "printf 'disabled'"); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("expected disabled shell tool to block RunShell, got err = %v", err)
	}
	a.ToggleTool("shell", true)

	// 2. SkillDraft save + ClearLatestSkillDraft
	a.SetSkillPlanMode(true)
	if !a.InteractiveAvailable() {
		a.SetInteractiveAvailable(true)
	}
	if !a.InteractiveAvailable() {
		t.Fatal("InteractiveAvailable should report true")
	}
	draftJSON, _ := json.Marshal(SkillDraft{
		Name:     "my-skill",
		Location: ".qcode/skills",
		Content:  "---\ndescription: test\n---\nBody",
	})
	if _, err := a.executeDetailed(context.Background(), llm.ToolCall{Name: "propose_skill", Arguments: draftJSON}); err != nil {
		t.Fatalf("propose_skill error = %v", err)
	}
	if _, ok := a.LatestSkillDraftText(); !ok {
		t.Fatal("expected saved skill draft before ClearLatestSkillDraft")
	}
	a.ClearLatestSkillDraft()
	if _, ok := a.LatestSkillDraftText(); ok {
		t.Fatal("expected ClearLatestSkillDraft to clear latestSkillDraft")
	}

	// 3. ResetForPlanExecution preserves approved plan, tool toggles, and cumulative usage while clearing history & exiting Plan mode.
	one := 10
	planJSON, _ := json.Marshal(Plan{
		Title:      "Refactor Plan",
		Summary:    "Isolate modules safely",
		Steps:      []string{"Add seam tests", "Extract package"},
		Validation: []string{"go test ./..."},
	})
	planProv := &seamScriptedProvider{
		responses: []llm.Response{
			{
				Message: llm.Message{
					Role:      "assistant",
					ToolCalls: []llm.ToolCall{{ID: "call-plan-1", Name: "propose_plan", Arguments: planJSON}},
				},
				Usage: &llm.Usage{InputTokens: &one, OutputTokens: &one},
			},
			{
				Message: llm.Message{Role: "assistant", Content: "implemented cleanly"},
				Usage:   &llm.Usage{InputTokens: &one, OutputTokens: &one},
			},
		},
	}
	planAgent := New(planProv, "model-v1", registry, trace.New(io.Discard, false), io.Discard, 6)
	planAgent.SetPlanMode(true)
	planAgent.ToggleTool("web_fetch", false)
	if err := planAgent.Run(context.Background(), "design this refactor"); err != nil {
		t.Fatalf("PlanMode Run error = %v", err)
	}

	planAgent.ResetForPlanExecution()

	if planAgent.PlanMode() || planAgent.SkillPlanMode() {
		t.Fatal("ResetForPlanExecution must exit Plan and SkillPlan modes")
	}
	if planText, ok := planAgent.LatestPlanText(); !ok || !strings.Contains(planText, "Refactor Plan") {
		t.Fatalf("ResetForPlanExecution lost latestPlan: %q (ok=%t)", planText, ok)
	}
	if planAgent.ToolEnabled("web_fetch") {
		t.Fatal("ResetForPlanExecution lost disabled tool state")
	}
	if text, _, ok := planAgent.TakeModeDecision(session.InteractionPlanDecision); ok || text != "" {
		t.Fatal("ResetForPlanExecution must clear pending planDecisionPending flag")
	}
	if err := planAgent.Run(context.Background(), "execute approved plan"); err != nil {
		t.Fatalf("post-reset Run error = %v", err)
	}
	if len(planProv.requests) != 2 {
		t.Fatalf("captured requests = %d, want 2", len(planProv.requests))
	}
	planReq, actReq := planProv.requests[0], planProv.requests[1]
	if len(actReq.Messages) < 2 || actReq.Messages[0].Role != "system" || strings.Contains(actReq.Messages[0].Content, "You are in Plan mode.") {
		t.Fatalf("post-reset request did not use fresh Act system prompt: len=%d", len(actReq.Messages))
	}
	var sawExecutePrompt bool
	for _, msg := range actReq.Messages {
		if strings.Contains(msg.Content, "design this refactor") {
			t.Fatal("post-reset request leaked prior planning prompt")
		}
		if msg.Role == "user" && strings.Contains(msg.Content, "execute approved plan") {
			sawExecutePrompt = true
		}
	}
	if !sawExecutePrompt {
		t.Fatalf("post-reset request missing execution user prompt: %+v", actReq.Messages)
	}
	if planReq.ResponsesOptions().PromptCacheKey == "" || actReq.ResponsesOptions().PromptCacheKey == planReq.ResponsesOptions().PromptCacheKey {
		t.Fatalf("ResetForPlanExecution did not rotate PromptCacheKey: %q vs %q", planReq.ResponsesOptions().PromptCacheKey, actReq.ResponsesOptions().PromptCacheKey)
	}
	if !hasTool(actReq.Tools, "write") || hasTool(actReq.Tools, "web_fetch") {
		t.Fatal("post-reset request tools must re-enable write while preserving disabled web_fetch")
	}
	if usage := planAgent.SessionUsage(); usage.Requests != 2 || usage.InputTokens != 20 {
		t.Fatalf("ResetForPlanExecution lost cumulative session usage: %+v", usage)
	}
}

type seamScriptedProvider struct {
	requests  []llm.Request
	responses []llm.Response
}

func (p *seamScriptedProvider) Name() string { return "openai" }

func (p *seamScriptedProvider) Complete(_ context.Context, req llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	idx := len(p.requests)
	p.requests = append(p.requests, req)
	if idx < len(p.responses) {
		return p.responses[idx], nil
	}
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "ok"}}, nil
}
