package prompt

import (
	"strings"
	"testing"
)

func TestSystemWithSkillsRequiresPerRequestCatalogCheck(t *testing.T) {
	system := SystemWithSkills([]SkillSummary{{Name: "review", Description: "Review changes."}})
	for _, want := range []string{
		"Check the catalog on every request before the first tool call or the final answer.",
		"When a skill applies, call the skill tool with its exact name before doing that work.",
		"Do not call the skill tool again if the complete skill text already appears earlier in this conversation.",
		"- review: Review changes.",
	} {
		if !strings.Contains(system, want) {
			t.Fatalf("system prompt missing %q:\n%s", want, system)
		}
	}
}

func TestSystemWithAlwaysLoadedOnlyIncludesCompanionGuidanceAndSeparateEnvelopes(t *testing.T) {
	skills := []SkillSummary{
		{Name: "alpha", Description: "Alpha", AlwaysLoad: true},
		{Name: "beta", Description: "Beta", AlwaysLoad: true},
	}
	always := map[string]string{
		"alpha": "Skill context:\nName: alpha\n\nSection 1\n\n---\n\nSection 2",
		"beta":  "Skill context:\nName: beta\n\nBeta body",
	}
	system := SystemWithAlwaysLoaded(skills, always)
	if !strings.Contains(system, "Resolve references to bundled files relative to that base directory") {
		t.Fatalf("always-only system prompt missing companion-file guidance:\n%s", system)
	}
	if count := strings.Count(system, `"origin":"workspace_skill_always"`); count != 2 {
		t.Fatalf("workspace_skill_always envelope count = %d, want 2:\n%s", count, system)
	}
}

func TestContextEstimatesIncludeOverhead(t *testing.T) {
	always0, lazy0, total0 := ContextEstimates(System, nil)
	if always0 != 0 || lazy0 != 0 || total0 != len(System) {
		t.Fatalf("empty estimates = (%d, %d, %d), want (0, 0, %d)", always0, lazy0, total0, len(System))
	}
	oneLazy := []SkillSummary{{Name: "review", Description: "Review changes."}}
	_, lazy1, _ := ContextEstimates(System, oneLazy)
	if lazy1 <= CatalogCharEstimate(oneLazy[0]) {
		t.Fatalf("lazy estimate %d should include catalog boilerplate + trust envelope overhead", lazy1)
	}
	oneAlways := []SkillSummary{{Name: "review", Description: "Review changes.", AlwaysLoad: true, SizeBytes: 1000}}
	always1, lazyA, _ := ContextEstimates(System, oneAlways)
	if lazyA != 0 || always1 <= 1000 {
		t.Fatalf("always-only estimate = (always=%d, lazy=%d), want always > 1000 and lazy == 0", always1, lazyA)
	}
}
