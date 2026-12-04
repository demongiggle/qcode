package agent

import (
	"context"
	"io"
	"testing"

	"qcode/internal/llm"
	"qcode/internal/prompt"
	"qcode/internal/session"
	"qcode/internal/trace"
)

func TestBudgetCompactionUsesCurrentCapacityAndCalibration(t *testing.T) {
	b := contextBudget{contextWindow: 2000, contextOverride: 1000, autoCompact: true, autoCompactThreshold: 80}
	messages := []llm.Message{{Role: "system"}, {Role: "user"}}
	if b.shouldCompact(messages, 790) || !b.shouldCompact(messages, 800) {
		t.Fatal("threshold did not use the overridden window")
	}
	b.prepared = preparedSnapshot{valid: true}
	b.calibration = requestCalibration{valid: true, inputTokens: 600, durableCount: len(messages)}
	if b.shouldCompact(messages, 900) {
		t.Fatal("matching calibration should take precedence over local estimate")
	}
	b.invalidatePreparedCache()
	if !b.shouldCompact(messages, 900) || b.shouldCompact(messages[:1], 900) {
		t.Fatal("invalidated calibration should fall back to the estimate for nonempty history")
	}
}

func TestModeStateWithdrawsOldDecisions(t *testing.T) {
	var modes modeState
	modes.setPlanMode(true)
	modes.replacePlan(&Plan{Title: "First"})
	modes.setSkillPlanMode(true)
	if _, _, ok := modes.TakeModeDecision(session.InteractionPlanDecision); ok || modes.PlanMode() {
		t.Fatal("switch to skill planning kept the old plan decision active")
	}
	modes.replaceSkillDraft(&SkillDraft{Name: "second"})
	before := modes.ArtifactVersion()
	modes.clearSteeredArtifacts()
	if _, version, ok := modes.TakeModeDecision(session.InteractionSkillPlanDecision); ok || version != before+1 {
		t.Fatalf("after steering got version %d, pending %t", version, ok)
	}
}

func TestSettingsPublishIndependentSkillSelections(t *testing.T) {
	var settings agentSettings
	skills := []prompt.SkillSummary{{Name: "first"}}
	bodies := map[string]string{"first": "original"}
	settings.storeSkillSelection(skills, bodies)
	old := settings.skillSelection()
	skills[0].Name, bodies["first"] = "second", "changed"
	settings.storeSkillSelection(skills, bodies)
	settings.SelectedSkills()[0].Name = "caller"
	settings.AlwaysContents()["first"] = "caller"
	if old.summaries[0].Name != "first" || old.bodies["first"] != "original" || settings.SelectedSkills()[0].Name != "second" || settings.AlwaysContents()["first"] != "changed" {
		t.Fatal("skill selections share mutable state with a caller or an earlier snapshot")
	}
}

func TestUsageTrackerSeparatesTotalsAndResponseBaseline(t *testing.T) {
	var usage usageTracker
	usage.setDiagnostics(llm.Response{ResponseID: "completed", CacheDiagnostics: &llm.ResponsesCacheDiagnostics{Type: "cache_hit"}})
	total := usage.addUsage(&llm.Usage{OutputTokens: llm.IntPtr(7)}, context.Canceled)
	if usage.LastResponseID() != "completed" || total.OutputTokens != 7 {
		t.Fatalf("partial accounting changed baseline or lost usage: %q, %+v", usage.LastResponseID(), total)
	}
	usage.resetUsage(total)
	if usage.LastResponseID() != "" || usage.LastDiagnostics() != nil || usage.SessionUsage() != total {
		t.Fatalf("restored totals or diagnostics incorrect: %+v", usage.SessionUsage())
	}
}

func TestPromptRunSteeringResetsRetriesAndRetainsDenials(t *testing.T) {
	a := New(&responseProvider{}, "test", &skillToolset{}, trace.New(io.Discard, false), io.Discard, 2)
	r := promptRun{agent: a, identicalToolCalls: map[string]int{"call": 2}, deniedCalls: map[string]bool{"call": true}, injectionSeen: true, recoveryInstruction: "retry", planningQuestionsActive: true}
	item := &session.SteeringInput{ID: "steer", Text: "use a different approach"}
	r.applySteer(item)
	if len(r.identicalToolCalls) != 0 || r.recoveryInstruction != "" || r.planningQuestionsActive {
		t.Fatal("steering kept recovery state from the previous turn")
	}
	if !r.injectionSeen || !r.deniedCalls["call"] {
		t.Fatal("steering discarded a trust decision")
	}
	if len(r.replanning) != 1 || r.replanning[0] != item || a.messages[len(a.messages)-1].Content != item.Text {
		t.Fatal("steering was not queued for delivery with its history entry")
	}
}
