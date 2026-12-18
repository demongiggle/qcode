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
