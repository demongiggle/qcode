package agent

import (
	"context"
	"io"
	"strings"
	"testing"

	"qcode/internal/llm"
	"qcode/internal/prompt"
	"qcode/internal/tools"
	"qcode/internal/trace"
)

func TestPreparedRequestPrefixAndModeToolSchemas(t *testing.T) {
	root := t.TempDir()
	registry, err := tools.New(root)
	if err != nil {
		t.Fatal(err)
	}
	manager := NewAgentManager(context.Background(), 2)
	t.Cleanup(manager.Shutdown)
	wrapped := manager.WrapToolset("main", registry, true)

	a := New(&fakeProvider{}, "gpt-5.6-luna", wrapped, trace.New(io.Discard, false), io.Discard, 8)
	a.SetInteractiveAvailable(true)

	// 1. ModeAct: write/edit/shell/todo/manager tools present; prefix hash stable across repeated preparations.
	p1 := a.prepareNormalRequest(context.Background(), "")
	p2 := a.prepareNormalRequest(context.Background(), "")
	if p1.PrefixHash != p2.PrefixHash || p1.ToolsHash != p2.ToolsHash {
		t.Fatalf("identical ModeAct preparations produced unstable hashes: (%s,%s) vs (%s,%s)", p1.PrefixHash, p1.ToolsHash, p2.PrefixHash, p2.ToolsHash)
	}
	if !strings.HasPrefix(p1.Request.Messages[0].Content, prompt.System) {
		t.Fatal("ModeAct system message does not start with prompt.System")
	}
	for _, mustHave := range []string{"read", "write", "edit", "shell", "todo_add", "create_agent"} {
		if !hasTool(p1.Request.Tools, mustHave) {
			t.Fatalf("ModeAct request missing tool %q", mustHave)
		}
	}
	for _, mustOmit := range []string{"propose_plan", "propose_skill"} {
		if hasTool(p1.Request.Tools, mustOmit) {
			t.Fatalf("ModeAct request leaked planning tool %q", mustOmit)
		}
	}

	// Toggling a tool must change ToolsHash and PrefixHash.
	a.ToggleTool("web_fetch", false)
	pToggled := a.prepareNormalRequest(context.Background(), "")
	if pToggled.ToolsHash == p1.ToolsHash || pToggled.PrefixHash == p1.PrefixHash {
		t.Fatal("toggling web_fetch did not update ToolsHash/PrefixHash")
	}
	a.ToggleTool("web_fetch", true)

	// 2. ModePlan: strictly read-only, includes ask_questions + propose_plan, includes PlanModeSuffix.
	a.SetPlanMode(true)
	pPlan := a.prepareNormalRequest(context.Background(), "")
	if !strings.Contains(pPlan.Request.Messages[0].Content, prompt.PlanModeSuffix) {
		t.Fatal("ModePlan system prompt missing PlanModeSuffix")
	}
	if strings.Contains(pPlan.Request.Messages[0].Content, prompt.SkillPlanModeSuffix) {
		t.Fatal("ModePlan system prompt leaked SkillPlanModeSuffix")
	}
	for _, forbidden := range []string{"write", "edit", "shell", "todo_add", "create_agent", "delegate_task", "propose_skill"} {
		if hasTool(pPlan.Request.Tools, forbidden) {
			t.Fatalf("ModePlan leaked forbidden tool %q", forbidden)
		}
	}
	for _, required := range []string{"read", "list", "search", "ask_questions", "propose_plan"} {
		if !hasTool(pPlan.Request.Tools, required) {
			t.Fatalf("ModePlan missing required tool %q", required)
		}
	}

	// 3. ModeSkillPlan: strictly read-only, includes ask_questions + propose_skill, includes SkillPlanModeSuffix.
	a.SetSkillPlanMode(true)
	pSkillPlan := a.prepareNormalRequest(context.Background(), "")
	if !strings.Contains(pSkillPlan.Request.Messages[0].Content, prompt.SkillPlanModeSuffix) {
		t.Fatal("ModeSkillPlan system prompt missing SkillPlanModeSuffix")
	}
	if strings.Contains(pSkillPlan.Request.Messages[0].Content, prompt.PlanModeSuffix) {
		t.Fatal("ModeSkillPlan system prompt leaked PlanModeSuffix")
	}
	for _, forbidden := range []string{"write", "edit", "shell", "todo_add", "create_agent", "propose_plan"} {
		if hasTool(pSkillPlan.Request.Tools, forbidden) {
			t.Fatalf("ModeSkillPlan leaked forbidden tool %q", forbidden)
		}
	}
	for _, required := range []string{"read", "ask_questions", "propose_skill"} {
		if !hasTool(pSkillPlan.Request.Tools, required) {
			t.Fatalf("ModeSkillPlan missing required tool %q", required)
		}
	}

	// 4. Mid-conversation skill change freezes messages[0] (prompt-cache prefix stability).
	a.SetSkillPlanMode(false)
	initialSys := a.prepareNormalRequest(context.Background(), "").Request.Messages[0].Content
	a.messages = append(a.messages,
		llm.Message{Role: "user", Content: "first turn"},
		llm.Message{Role: "assistant", Content: "first reply"},
	)
	a.setSkillsWithContents(
		[]prompt.SkillSummary{{Name: "mid-skill", Description: "Mid-run skill", AlwaysLoad: true}},
		map[string]string{"mid-skill": "Follow mid-run rule."},
	)
	afterSkill := a.prepareNormalRequest(context.Background(), "")
	if afterSkill.Request.Messages[0].Content != initialSys {
		t.Fatal("mid-conversation skill change mutated messages[0] and busted the prompt cache prefix")
	}
	var sawSkillDelta bool
	for _, msg := range afterSkill.Request.Messages[1:] {
		if strings.Contains(msg.Content, "Follow mid-run rule.") {
			sawSkillDelta = true
		}
	}
	if !sawSkillDelta {
		t.Fatal("mid-conversation always-load skill body was not appended as a request delta")
	}
}
