package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"qcode/internal/llm"
	"qcode/internal/trace"
	"qcode/internal/trust"
)

// skillSequenceProvider calls the skill tool on the first model turn of
// every run and finishes on the second turn.
type skillSequenceProvider struct{ calls int }

func (p *skillSequenceProvider) Name() string { return "skill-sequence" }

func (p *skillSequenceProvider) Complete(_ context.Context, _ llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	p.calls++
	if p.calls%2 == 1 {
		return llm.Response{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
			ID: fmt.Sprintf("skill-%d", p.calls), Name: "skill", Arguments: json.RawMessage(`{"name":"review"}`),
		}}}}, nil
	}
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "done"}}, nil
}

type mutableSkillToolset struct{ output string }

func (*mutableSkillToolset) Schemas() []llm.Tool        { return []llm.Tool{{Name: "skill"}} }
func (*mutableSkillToolset) EnabledSchemas() []llm.Tool { return []llm.Tool{{Name: "skill"}} }
func (t *mutableSkillToolset) ExecuteDetailed(_ context.Context, _ llm.ToolCall) (llm.ToolResult, error) {
	return llm.ToolResult{Output: t.output}, nil
}

// skillToolTexts unwraps the trust envelope of each retained skill tool
// result in the agent history.
func skillToolTexts(runner *Agent) []string {
	var texts []string
	for _, message := range runner.ContextSnapshot() {
		if message.Role != "tool" || message.Name != "skill" {
			continue
		}
		var wrapped struct {
			Content string `json:"content"`
		}
		if json.Unmarshal([]byte(message.Content), &wrapped) == nil {
			texts = append(texts, wrapped.Content)
		} else {
			texts = append(texts, message.Content)
		}
	}
	return texts
}

func TestAgentDoesNotDuplicateSkillAcrossRuns(t *testing.T) {
	const bodyV1 = "Skill context:\nName: review\nSKILL.md path: /tmp/review/SKILL.md\nBase directory: /tmp/review\n\nversion one marker"
	const bodyV2 = "Skill context:\nName: review\nSKILL.md path: /tmp/review/SKILL.md\nBase directory: /tmp/review\n\nversion two marker"
	provider := &skillSequenceProvider{}
	toolset := &mutableSkillToolset{output: bodyV1}
	var output, events bytes.Buffer
	runner := New(provider, "test", toolset, trace.New(&events, false), &output, 2)

	if err := runner.Run(context.Background(), "first"); err != nil {
		t.Fatal(err)
	}
	if err := runner.Run(context.Background(), "second"); err != nil {
		t.Fatal(err)
	}
	texts := skillToolTexts(runner)
	if len(texts) != 2 {
		t.Fatalf("skill tool results = %d, want 2 (one per run): %q", len(texts), texts)
	}
	if texts[0] != bodyV1 {
		t.Fatalf("first skill result = %q, want the full first load", texts[0])
	}
	if !strings.Contains(texts[1], "already in this conversation") || strings.Contains(texts[1], "version one marker") {
		t.Fatalf("second skill result = %q, want a short already-loaded note without a second copy", texts[1])
	}

	// A changed skill file must load in full again.
	toolset.output = bodyV2
	if err := runner.Run(context.Background(), "third"); err != nil {
		t.Fatal(err)
	}
	texts = skillToolTexts(runner)
	if len(texts) != 3 || texts[2] != bodyV2 {
		t.Fatalf("skill tool results after an edit = %q, want the full new text third", texts)
	}
}

func TestDeduplicateSkillResultMatchesRetainedCopies(t *testing.T) {
	const body = "Skill context:\nName: review\nSKILL.md path: /tmp/review/SKILL.md\nBase directory: /tmp/review\n\nbody marker"
	const bodyLong = body + "\ndeleted trailing line"
	const bodySpecial = body + " <tag> & \"quoted\" marker"
	var output, events bytes.Buffer
	runner := New(&skillProvider{}, "test", &skillToolset{}, trace.New(&events, false), &output, 2)
	r := &promptRun{agent: runner}
	call := llm.ToolCall{Name: "skill", ID: "call-1", Arguments: json.RawMessage(`{"name":"review"}`)}

	tests := []struct {
		name    string
		history []llm.Message
		output  string
		want    string // "note" or "full"
	}{
		{
			name: "earlier lazy load",
			history: []llm.Message{
				{Role: "system", Content: "base"},
				toolResultMessage(call, body),
			},
			output: body,
			want:   "note",
		},
		{
			name: "always-loaded system block",
			history: []llm.Message{
				{Role: "system", Content: "base\n\n" + trust.Wrap("workspace_skill_always", body)},
			},
			output: body,
			want:   "note",
		},
		{
			name: "compacted away",
			history: []llm.Message{
				{Role: "system", Content: "base"},
				{Role: "user", Content: "Conversation summary from earlier turns: the review skill was used."},
			},
			output: body,
			want:   "full",
		},
		{
			name: "changed file",
			history: []llm.Message{
				{Role: "system", Content: "base"},
				toolResultMessage(call, body),
			},
			output: body + "\nedited line",
			want:   "full",
		},
		{
			name: "shortened file vs earlier lazy load",
			history: []llm.Message{
				{Role: "system", Content: "base"},
				toolResultMessage(call, bodyLong),
			},
			output: body,
			want:   "full",
		},
		{
			name: "shortened file vs always-loaded block",
			history: []llm.Message{
				{Role: "system", Content: "base\n\n" + trust.Wrap("workspace_skill_always", bodyLong)},
			},
			output: body,
			want:   "full",
		},
		{
			name: "always-loaded second segment",
			history: []llm.Message{
				{Role: "system", Content: "base\n\n" + trust.Wrap("workspace_skill_always", bodyLong+"\n\n---\n\n"+body)},
			},
			output: body,
			want:   "note",
		},
		{
			name: "special characters vs earlier lazy load",
			history: []llm.Message{
				{Role: "system", Content: "base"},
				toolResultMessage(call, bodySpecial),
			},
			output: bodySpecial,
			want:   "note",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner.messages = test.history
			got := r.deduplicateSkillResult(call, llm.ToolResult{Output: test.output})
			if test.want == "note" {
				if !strings.Contains(got.Output, "already in this conversation") || strings.Contains(got.Output, "body marker") {
					t.Fatalf("deduplicated output = %q, want a short note without the body", got.Output)
				}
			} else if got.Output != test.output {
				t.Fatalf("output = %q, want the full load unchanged", got.Output)
			}
		})
	}
}
