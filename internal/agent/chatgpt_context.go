package agent

import (
	"slices"

	"qcode/internal/llm"
)

// Context updates are interleaved with the request's copy of the conversation.
// They live only on the running agent. Resume and compaction start from the
// currently available context because they rebuild the underlying history.
type chatGPTContextFields struct {
	cwd, dynamic, work string
}

type contextInsertion struct {
	before          int // index in durable history, or its length for a tool continuation
	text            string
	reasoningEffort string
}

type chatGPTContextHistory struct {
	last                chatGPTContextFields
	hasThinkingBaseline bool
	baseThinking        string
	lastThinking        string
	updates             []contextInsertion
}

func changedContext(previous, current, cleared string) string {
	if previous == current {
		return ""
	}
	if current == "" {
		return "\n\n" + cleared
	}
	return current
}

// prepare returns a candidate history. The caller commits it only when it
// accepts the assistant response, so failed requests and pre-compaction
// estimates never introduce context that the assistant didn't see.
//
// Insertions are strictly append-only: before never moves earlier than a
// previously committed insertion, so earlier turns remain byte-identical for
// prompt caching. When trackThinking is true (GPT-6+ Responses models), a
// mid-conversation thinking change appends a RoleConfigurationUpdate item
// instead of mutating top-level reasoning.effort.
func (h chatGPTContextHistory) prepare(messages []llm.Message, fields chatGPTContextFields, trackThinking bool, currentThinking, defaultThinking string) (chatGPTContextHistory, bool) {
	if len(messages) == 0 {
		return h, false
	}
	before := len(messages)
	last := messages[before-1]
	if last.Role == "user" && !last.Untrusted {
		before-- // Include context within the new user's cacheable prefix.
	}
	if n := len(h.updates); n > 0 && before < h.updates[n-1].before {
		before = h.updates[n-1].before
	}
	delta := changedContext(h.last.cwd, fields.cwd, "The working directory is no longer available.") +
		changedContext(h.last.dynamic, fields.dynamic, "There is no current additional context.") +
		changedContext(h.last.work, fields.work, "There are no current work history excerpts.")
	if delta != "" {
		h.updates = append(slices.Clip(h.updates), contextInsertion{before: before, text: delta})
		h.last = fields
	}

	useBaselineThinking := false
	if trackThinking {
		if !h.hasThinkingBaseline {
			h.hasThinkingBaseline = true
			h.baseThinking = currentThinking
			h.lastThinking = currentThinking
		} else if currentThinking != h.lastThinking {
			targetEffort := currentThinking
			if targetEffort == "" {
				targetEffort = defaultThinking
			}
			if targetEffort != "" {
				h.updates = append(slices.Clip(h.updates), contextInsertion{before: before, reasoningEffort: targetEffort})
				h.lastThinking = currentThinking
				useBaselineThinking = true
			} else {
				// Cannot express clearing back to an unknown server default via
				// configuration_update; fall back to sending Request.Thinking
				// top-level and re-baseline from this turn.
				kept := make([]contextInsertion, 0, len(h.updates))
				for _, u := range h.updates {
					if u.reasoningEffort == "" {
						kept = append(kept, u)
					}
				}
				h.updates = kept
				h.baseThinking = currentThinking
				h.lastThinking = currentThinking
			}
		} else {
			for _, u := range h.updates {
				if u.reasoningEffort != "" {
					useBaselineThinking = true
					break
				}
			}
		}
	} else if h.hasThinkingBaseline {
		// configuration_update is disabled or unsupported for this route: drop
		// any recorded reasoningEffort items so later turns do not re-emit
		// RoleConfigurationUpdate or retain stale baseline thinking state.
		kept := make([]contextInsertion, 0, len(h.updates))
		for _, u := range h.updates {
			if u.reasoningEffort == "" {
				kept = append(kept, u)
			}
		}
		h.updates = kept
		h.hasThinkingBaseline = false
		h.baseThinking = ""
		h.lastThinking = ""
	}

	return h, useBaselineThinking
}

// Both histories use durable indices. Merge only after preparation so
// rebuilding either history cannot shift the other one's insertions.
func interleaveContext(messages []llm.Message, skills []skillContextInsertion, skillRole string, updates []contextInsertion) []llm.Message {
	if len(skills)+len(updates) == 0 {
		return messages
	}
	withContext := make([]llm.Message, 0, len(messages)+len(skills)+len(updates))
	for i := 0; i <= len(messages); i++ {
		for len(skills) > 0 && skills[0].before == i {
			withContext = append(withContext, llm.Message{Role: skillRole, Content: skills[0].text})
			skills = skills[1:]
		}
		for len(updates) > 0 && updates[0].before == i {
			u := updates[0]
			updates = updates[1:]
			if u.reasoningEffort != "" {
				withContext = append(withContext, llm.Message{Role: llm.RoleConfigurationUpdate, Content: u.reasoningEffort})
			} else {
				withContext = append(withContext, llm.Message{Role: "developer", Content: u.text})
			}
		}
		if i < len(messages) {
			withContext = append(withContext, messages[i])
		}
	}
	return withContext
}
