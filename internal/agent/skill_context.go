package agent

import (
	"slices"

	"qcode/internal/llm"
)

// skillContextInsertion records an append-only mid-conversation skill change
// inserted before a durable message index so messages[0] stays byte-identical
// for prompt caching across all providers.
type skillContextInsertion struct {
	before int
	text   string
}

type skillContextHistory struct {
	lastSection string
	updates     []skillContextInsertion
}

func (h *skillContextHistory) reset(section string) {
	h.lastSection = section
	h.updates = nil
}

// prepare returns a candidate message slice with any mid-conversation skill
// updates interleaved at strictly append-only indices. The caller commits
// the returned history only when the model turn succeeds.
func (h skillContextHistory) prepare(messages []llm.Message, currentSection, role string) ([]llm.Message, skillContextHistory) {
	if len(messages) == 0 {
		return messages, h
	}
	if currentSection != h.lastSection {
		before := len(messages)
		last := messages[before-1]
		if last.Role == "user" && !last.Untrusted {
			before-- // Include skill update inside the new user turn's cacheable prefix.
		}
		if n := len(h.updates); n > 0 && before < h.updates[n-1].before {
			before = h.updates[n-1].before
		}
		var delta string
		if currentSection == "" {
			delta = "Updated workspace skills for subsequent turns: all previously selected skills have been disabled. Do not call the skill tool or follow earlier skill instructions unless the user re-enables them."
		} else {
			delta = "Updated workspace skills for subsequent turns (replaces any earlier skill selection):" + currentSection
		}
		h.updates = append(slices.Clip(h.updates), skillContextInsertion{before: before, text: delta})
		h.lastSection = currentSection
	}
	if len(h.updates) == 0 {
		return messages, h
	}
	out := make([]llm.Message, 0, len(messages)+len(h.updates))
	u := 0
	for i := 0; i <= len(messages); i++ {
		for u < len(h.updates) && h.updates[u].before == i {
			out = append(out, llm.Message{Role: role, Content: h.updates[u].text})
			u++
		}
		if i < len(messages) {
			out = append(out, messages[i])
		}
	}
	return out, h
}
