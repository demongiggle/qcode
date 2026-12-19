package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"qcode/internal/llm"
	"qcode/internal/prompt"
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
			name: "shortened at a Markdown rule",
			history: []llm.Message{
				{Role: "system", Content: prompt.AlwaysLoadedBlock(map[string]string{"review": body + "\n\n---\n\nRemoved"}, false)},
			},
			output: body,
			want:   "full",
		},
		{
			name: "always-loaded second envelope",
			history: []llm.Message{
				{Role: "system", Content: prompt.AlwaysLoadedBlock(map[string]string{"deploy": "other", "review": body}, false)},
			},
			output: body,
			want:   "note",
		},
		{
			name: "ambiguous legacy combined envelope",
			history: []llm.Message{
				{Role: "system", Content: "base\n\n" + trust.Wrap("workspace_skill_always", bodyLong+"\n\n---\n\n"+body)},
			},
			output: body,
			want:   "full",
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

func TestDeduplicateSkillResultHandlesMarkdownHorizontalRule(t *testing.T) {
	const bodyWithRule = "Skill context:\nName: review\nSKILL.md path: /tmp/review/SKILL.md\nBase directory: /tmp/review\n\nSection A\n\n---\n\nSection B"
	const otherBody = "Skill context:\nName: deploy\nSKILL.md path: /tmp/deploy/SKILL.md\nBase directory: /tmp/deploy\n\nDeploy steps"
	summaries := []prompt.SkillSummary{
		{Name: "deploy", Description: "Deploy", AlwaysLoad: true},
		{Name: "review", Description: "Review", AlwaysLoad: true},
	}
	system := prompt.SystemWithAlwaysLoaded(summaries, map[string]string{"review": bodyWithRule, "deploy": otherBody})
	var output, events bytes.Buffer
	runner := New(&skillProvider{}, "test", &skillToolset{}, trace.New(&events, false), &output, 2)
	runner.messages = []llm.Message{{Role: "system", Content: system}}
	r := &promptRun{agent: runner}
	call := llm.ToolCall{Name: "skill", ID: "call-hr", Arguments: json.RawMessage(`{"name":"review"}`)}
	got := r.deduplicateSkillResult(call, llm.ToolResult{Output: bodyWithRule})
	if !strings.Contains(got.Output, "already in this conversation") || strings.Contains(got.Output, "Section B") {
		t.Fatalf("always-loaded skill with --- was not deduplicated: %q", got.Output)
	}
}

type capturingSkillProvider struct {
	name     string
	kind     string
	requests []llm.Request
	callNext bool
}

func (p *capturingSkillProvider) Name() string { return p.name }
func (p *capturingSkillProvider) Kind() string { return p.kind }
func (p *capturingSkillProvider) Complete(_ context.Context, req llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	p.requests = append(p.requests, req)
	if p.callNext {
		p.callNext = false
		return llm.Response{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
			ID: "skill-mid", Name: "skill", Arguments: json.RawMessage(`{"name":"always_mid"}`),
		}}}}, nil
	}
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "ok"}}, nil
}

func TestMidConversationSkillChangePreservesSystemPrefixForPromptCache(t *testing.T) {
	const midBody = "Skill context:\nName: always_mid\nSKILL.md path: /tmp/always_mid/SKILL.md\nBase directory: /tmp/always_mid\n\nAlways mid body"
	for _, tc := range []struct {
		name      string
		kind      string
		deltaRole string
	}{
		{"openai", "openai", "developer"},
		{"gemini", "gemini", "user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := &capturingSkillProvider{name: tc.name, kind: tc.kind}
			toolset := &mutableSkillToolset{output: midBody}
			var output, events bytes.Buffer
			a := New(provider, "test-model", toolset, trace.New(&events, false), &output, 3)
			a.setSkillsWithContents([]prompt.SkillSummary{{Name: "initial", Description: "Initial lazy skill"}}, nil)

			if err := a.Run(context.Background(), "turn 1"); err != nil {
				t.Fatal(err)
			}
			turn1System := provider.requests[0].Messages[0].Content
			if !strings.Contains(turn1System, "- initial: Initial lazy skill") {
				t.Fatalf("turn 1 missing initial skill in system prompt: %q", turn1System)
			}

			// Mid-conversation change: keep messages[0] frozen and emit an append-only delta.
			a.setSkillsWithContents(
				[]prompt.SkillSummary{
					{Name: "initial", Description: "Initial lazy skill"},
					{Name: "always_mid", Description: "Added mid-session", AlwaysLoad: true},
				},
				map[string]string{"always_mid": midBody},
			)
			provider.callNext = true
			if err := a.Run(context.Background(), "turn 2"); err != nil {
				t.Fatal(err)
			}
			req2 := provider.requests[1]
			if req2.Messages[0].Content != turn1System {
				t.Fatalf("turn 2 mutated messages[0], breaking prompt cache")
			}
			// Find the skill delta inserted before "turn 2".
			foundDelta := false
			for _, msg := range req2.Messages[1:] {
				if msg.Role == tc.deltaRole && strings.Contains(msg.Content, "Updated workspace skills") && strings.Contains(msg.Content, "Always mid body") {
					foundDelta = true
					break
				}
			}
			if !foundDelta {
				t.Fatalf("turn 2 missing %s skill delta message: %+v", tc.deltaRole, req2.Messages)
			}
			// Calling skill on the mid-conversation always-loaded skill must deduplicate.
			texts := skillToolTexts(a)
			if len(texts) != 1 || !strings.Contains(texts[0], "already in this conversation") {
				t.Fatalf("mid-conversation always skill was not deduplicated: %q", texts)
			}

			// Turn 3 with unchanged skills keeps the turn 2 prefix intact.
			if err := a.Run(context.Background(), "turn 3"); err != nil {
				t.Fatal(err)
			}
			req3 := provider.requests[len(provider.requests)-1]
			if req3.Messages[0].Content != turn1System {
				t.Fatalf("turn 3 mutated messages[0]")
			}
		})
	}
}

type toggleableSkillToolset struct {
	disabled map[string]bool
}

func (t *toggleableSkillToolset) Schemas() []llm.Tool {
	return []llm.Tool{{Name: "read"}, {Name: "skill"}}
}
func (t *toggleableSkillToolset) EnabledSchemas() []llm.Tool {
	var out []llm.Tool
	for _, s := range t.Schemas() {
		if !t.disabled[s.Name] {
			out = append(out, s)
		}
	}
	return out
}
func (t *toggleableSkillToolset) ExecuteDetailed(_ context.Context, _ llm.ToolCall) (llm.ToolResult, error) {
	return llm.ToolResult{}, nil
}
func (t *toggleableSkillToolset) ToolNames() []string { return []string{"read", "skill"} }
func (t *toggleableSkillToolset) ToggleTool(name string, enabled bool) {
	if t.disabled == nil {
		t.disabled = map[string]bool{}
	}
	if enabled {
		delete(t.disabled, name)
	} else {
		t.disabled[name] = true
	}
}
func (t *toggleableSkillToolset) ToolEnabled(name string) bool { return !t.disabled[name] }

func TestDisablingSkillToolOmitsLazyCatalogButKeepsAlwaysLoaded(t *testing.T) {
	toolset := &toggleableSkillToolset{}
	var output, events bytes.Buffer
	a := New(&skillProvider{}, "test", toolset, trace.New(&events, false), &output, 2)
	const alwaysBody = "Skill context:\nName: pinned\n\nAlways instructions"
	a.setSkillsWithContents(
		[]prompt.SkillSummary{
			{Name: "lazy-one", Description: "Lazy desc"},
			{Name: "pinned", Description: "Pinned desc", AlwaysLoad: true},
		},
		map[string]string{"pinned": alwaysBody},
	)
	if !strings.Contains(a.messages[0].Content, "lazy-one") || !strings.Contains(a.messages[0].Content, "Always instructions") {
		t.Fatalf("initial system prompt missing lazy or always skill: %q", a.messages[0].Content)
	}
	a.ToggleTool("skill", false)
	if strings.Contains(a.messages[0].Content, "lazy-one") || strings.Contains(a.messages[0].Content, "workspace_skill_catalog") {
		t.Fatalf("disabling skill tool should omit lazy catalog: %q", a.messages[0].Content)
	}
	if !strings.Contains(a.messages[0].Content, "Always instructions") {
		t.Fatalf("disabling skill tool should retain always-loaded skills: %q", a.messages[0].Content)
	}
	a.ToggleTool("skill", true)
	if !strings.Contains(a.messages[0].Content, "lazy-one") {
		t.Fatalf("re-enabling skill tool should restore lazy catalog: %q", a.messages[0].Content)
	}
}

func TestModeChangeKeepsContextBeforeOriginalTurn(t *testing.T) {
	provider := &capturingSkillProvider{name: "openai", kind: "openai"}
	var output, events bytes.Buffer
	a := New(provider, "test", &mutableSkillToolset{}, trace.New(&events, false), &output, 3)
	run := func(input string) {
		t.Helper()
		if err := a.Run(context.Background(), input); err != nil {
			t.Fatal(err)
		}
	}
	run("one")
	a.setSkillsWithContents([]prompt.SkillSummary{{Name: "review"}}, nil)
	a.requestContext = func() string { return "second-turn-marker" }
	run("two")
	// Rebuilding the system prompt removes skill deltas from the transcript.
	a.SetInteractiveMode(!a.InteractiveMode())
	run("three")
	for _, req := range provider.requests[1:] {
		marker, turn := -1, -1
		for i, msg := range req.Messages {
			if msg.Role == "developer" && strings.Contains(msg.Content, "second-turn-marker") {
				marker = i
			}
			if msg.Role == "user" && msg.Content == "two" {
				turn = i
			}
		}
		if marker < 0 || marker+1 != turn {
			t.Fatalf("context at %d should immediately precede turn two at %d", marker, turn)
		}
	}
}
