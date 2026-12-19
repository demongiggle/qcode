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

// prepare records a candidate change against the durable transcript.
// The caller commits it only when the model turn succeeds.
func (h skillContextHistory) prepare(messages []llm.Message, currentSection string) skillContextHistory {
	if len(messages) == 0 {
		return h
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
	return h
}
