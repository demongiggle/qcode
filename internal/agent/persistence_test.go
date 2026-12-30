package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"qcode/internal/llm"
	"qcode/internal/prompt"
	"qcode/internal/trace"
)

type resumeProvider struct{ request llm.Request }

func (*resumeProvider) Name() string { return "resume-test" }
func (p *resumeProvider) Complete(_ context.Context, r llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	p.request = r
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "continued"}, Usage: &llm.Usage{InputTokens: llm.IntPtr(10), OutputTokens: llm.IntPtr(2)}}, nil
}

func TestAgentRestorePreservesImagesContextAndContinuation(t *testing.T) {
	provider := &resumeProvider{}
	a := New(provider, "saved-model", &managerToolset{}, trace.New(io.Discard, false), io.Discard, 9)
	a.SetInteractiveAvailable(true)
	a.SetInteractiveMode(true)
	a.messages = append(a.messages, llm.Message{Role: "user", Content: "inspect", Images: []llm.Image{{MediaType: "image/png", Data: []byte{1, 2, 3}}}}, llm.Message{Role: "assistant", Content: "answer", Thinking: "reasoning"})
	a.contextWindow = 10000
	a.contextUsage = &llm.Usage{InputTokens: llm.IntPtr(300), OutputTokens: llm.IntPtr(50)}
	a.contextMessages = len(a.messages)
	a.sessionUsage = llm.SessionUsage{InputTokens: 500, OutputTokens: 80, TotalTokens: 580, Missing: 1, Requests: 2, InputReported: 1, OutputReported: 1}
	a.SetMaxSteps(12)
	a.publishContext()
	data := *a.checkpoint.Load()
	b := New(provider, "saved-model", &managerToolset{}, trace.New(io.Discard, false), io.Discard, 1)
	b.SetInteractiveAvailable(true)
	if err := b.RestoreState(data); err != nil {
		t.Fatal(err)
	}
	wantMessages := append([]llm.Message(nil), a.messages...)
	wantMessages[1].Origin, wantMessages[1].Untrusted = "restored_user", true
	wantMessages[2].Origin, wantMessages[2].Untrusted = "restored_assistant", true
	if !reflect.DeepEqual(wantMessages, b.messages) || a.SessionUsage() != b.SessionUsage() {
		t.Fatal("conversation or usage changed")
	}
	if !b.InteractiveMode() {
		t.Fatal("interactive mode was not restored")
	}
	if b.MaxSteps() != 12 {
		t.Fatalf("max steps = %d, want 12", b.MaxSteps())
	}
	ar, ak, ae := a.ContextRemaining()
	br, bk, be := b.ContextRemaining()
	if ar != br || ak != bk || ae != be {
		t.Fatal("context display changed")
	}
	if err := b.Run(context.Background(), "continue"); err != nil {
		t.Fatal(err)
	}
	if provider.request.Model != "saved-model" || len(provider.request.Messages) != 4 || len(provider.request.Messages[1].Images) != 1 {
		t.Fatalf("wrong continuation: %+v", provider.request)
	}
	if b.SessionUsage().TotalTokens != 592 {
		t.Fatal(b.SessionUsage())
	}
}

func TestManagerRestoresAllTabsAndInterruptsUnfinishedWork(t *testing.T) {
	m := newTestManager(t, 4)
	sub, err := m.Create("other-model")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Start(sub.ID, "block"); err != nil {
		t.Fatal(err)
	}
	saved, next := m.SaveAgents()
	restored := NewAgentManager(context.Background(), 4)
	defer restored.Shutdown()
	restored.SetFactory(func(id, name, model string, main bool) (*Agent, error) {
		return New(&managerProvider{}, model, restored.WrapToolset(id, &managerToolset{}, main), trace.New(io.Discard, false), io.Discard, 4), nil
	})
	if err := restored.RestoreAgents(saved, next); err != nil {
		t.Fatal(err)
	}
	summary, _ := restored.Summary(sub.ID)
	if summary.Status != StatusCancelled || summary.Model != "other-model" || summary.Error == "" || summary.Progress != nil {
		t.Fatal(summary)
	}
	created, err := restored.Create("third-model")
	if err != nil || created.ID == sub.ID {
		t.Fatalf("ID collision: %v %v", created, err)
	}
}

func TestInterruptedCallsAreNotExecutedAgain(t *testing.T) {
	a := New(&resumeProvider{}, "model", &managerToolset{}, trace.New(io.Discard, false), io.Discard, 4)
	a.messages = append(a.messages, llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "done", Name: "read"}, {ID: "unknown", Name: "shell"}}}, llm.Message{Role: "tool", ToolCallID: "done", Content: "existing result"})
	a.repairInterruptedCalls()
	if len(a.messages) != 4 || a.messages[2].Content != "existing result" || a.messages[3].ToolCallID != "unknown" {
		t.Fatal(a.messages)
	}
	before, _ := json.Marshal(a.messages)
	a.repairInterruptedCalls()
	after, _ := json.Marshal(a.messages)
	if string(before) != string(after) {
		t.Fatal("repair is not idempotent")
	}
}

func TestCheckpointPreservesMalformedToolArgumentsAndPendingImages(t *testing.T) {
	a := New(&resumeProvider{}, "model", &managerToolset{}, trace.New(io.Discard, false), io.Discard, 4)
	a.messages = append(a.messages, llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "broken", Name: "read", Arguments: json.RawMessage(`{"unfinished":`)}}})
	a.pendingImages = []llm.Image{{MediaType: "image/png", Data: []byte{1, 2, 3}}}
	a.publishContext()
	b := New(&resumeProvider{}, "model", &managerToolset{}, trace.New(io.Discard, false), io.Discard, 4)
	if err := b.RestoreState(*a.checkpoint.Load()); err != nil {
		t.Fatal(err)
	}
	wantMessages := append([]llm.Message(nil), a.messages...)
	wantMessages[1].Origin, wantMessages[1].Untrusted = "restored_assistant", true
	// Restoring recomposes the system prompt for the current mode, which in
	// normal mode carries the execution-checklist guidance.
	wantMessages[0].Content = prompt.System + prompt.TodoSuffix
	if !reflect.DeepEqual(wantMessages, b.messages) || !reflect.DeepEqual(a.pendingImages, b.pendingImages) {
		t.Fatal("lost malformed call or loaded images")
	}
	b.repairInterruptedCalls()
	if len(b.messages[len(b.messages)-1].Images) != 1 || b.pendingImages != nil {
		t.Fatal("pending images unavailable to next request")
	}
}

func TestCloudRestoreUsesResolvedEndpointAndDropsUnsupportedThinking(t *testing.T) {
	p, err := llm.New(llm.OllamaCloudKind, llm.Config{APIKey: "test-restore-credential"})
	if err != nil {
		t.Fatal(err)
	}
	a := New(p, "cloud-model", &managerToolset{}, trace.New(io.Discard, false), io.Discard, 3)
	a.SetEndpoint("https://configured.test")
	var saved SavedState
	if err := json.Unmarshal(*a.checkpoint.Load(), &saved); err != nil {
		t.Fatal(err)
	}
	saved.Endpoint, saved.Thinking = "https://checkpoint-only.test", "stale-level"
	data, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	for _, restore := range []func(json.RawMessage) error{a.RestoreState, a.RestoreFreshState} {
		if err := restore(data); err != nil {
			t.Fatal(err)
		}
		if a.endpoint != "https://configured.test" || a.ThinkingLevel() != "" {
			t.Fatal("cloud restore reused a checkpoint endpoint or unsupported thinking")
		}
		if bytes.Contains(*a.checkpoint.Load(), []byte("test-restore-credential")) {
			t.Fatal("credential saved into checkpoint")
		}
	}
}

type refreshableSkillToolset struct {
	managerToolset
	bodies   map[string]string
	warnings []string
}

func (t *refreshableSkillToolset) SaveTools() json.RawMessage {
	return json.RawMessage(`{"skills":["live","deleted"],"always":["live","deleted"]}`)
}
func (t *refreshableSkillToolset) RestoreTools(json.RawMessage) error { return nil }
func (t *refreshableSkillToolset) LoadSkill(name string) (string, error) {
	if body, ok := t.bodies[name]; ok {
		return body, nil
	}
	return "", errors.New("not found on disk")
}
func (t *refreshableSkillToolset) AddRestoreWarning(w string) { t.warnings = append(t.warnings, w) }
func (t *refreshableSkillToolset) RestoreWarnings() []string  { return t.warnings }

func TestRestoreStateRefreshesAlwaysLoadedSkillFromDiskAndWarnsOnMissing(t *testing.T) {
	p := &skillProvider{}
	src := New(p, "test", &refreshableSkillToolset{}, trace.New(io.Discard, false), io.Discard, 3)
	src.setSkillsWithContents(
		[]prompt.SkillSummary{
			{Name: "live", Description: "Live skill", AlwaysLoad: true},
			{Name: "deleted", Description: "Deleted skill", AlwaysLoad: true},
		},
		map[string]string{
			"live":    "Skill context:\nName: live\n\nv1 saved",
			"deleted": "Skill context:\nName: deleted\n\nsaved fallback",
		},
	)
	data := *src.checkpoint.Load()

	dstTools := &refreshableSkillToolset{bodies: map[string]string{"live": "Skill context:\nName: live\n\nv2 fresh from disk"}}
	dst := New(p, "test", dstTools, trace.New(io.Discard, false), io.Discard, 3)
	if err := dst.RestoreState(data); err != nil {
		t.Fatal(err)
	}
	bodies := dst.AlwaysContents()
	if bodies["live"] != "Skill context:\nName: live\n\nv2 fresh from disk" {
		t.Fatalf("live always skill not refreshed from disk: %q", bodies["live"])
	}
	if bodies["deleted"] != "Skill context:\nName: deleted\n\nsaved fallback" {
		t.Fatalf("deleted always skill did not fall back to saved copy: %q", bodies["deleted"])
	}
	if len(dst.RestoreWarnings()) != 1 || !strings.Contains(dst.RestoreWarnings()[0], "deleted") {
		t.Fatalf("restore warnings = %v, want warning for deleted skill", dst.RestoreWarnings())
	}
}

func TestGeminiReplaySurvivesCheckpointAndCompaction(t *testing.T) {
	newAgent := func() *Agent {
		return New(&resumeProvider{}, "gemini-4-neon", &managerToolset{}, trace.New(io.Discard, false), io.Discard, 4)
	}
	a := newAgent()
	msg := llm.Message{Role: "assistant", ReplayProtocol: "generate-content", ReasoningDetails: json.RawMessage(`[{"call":true,"native_id":true}]`),
		ToolCalls: []llm.ToolCall{{ID: "native", Name: "read", Arguments: json.RawMessage(`{}`), ThoughtSignature: "signature"}}}
	a.messages = append(a.messages, msg)
	a.publishContext()
	b := newAgent()
	if err := b.RestoreState(*a.checkpoint.Load()); err != nil {
		t.Fatal(err)
	}
	got := sanitizeForCompact(b.messages)[1]
	if !reflect.DeepEqual(got.ToolCalls, msg.ToolCalls) || got.ReplayProtocol != msg.ReplayProtocol || !bytes.Equal(got.ReasoningDetails, msg.ReasoningDetails) {
		t.Fatalf("lost Gemini replay data: %+v", got)
	}
}

func TestRestoreStatePreservesContextUsage(t *testing.T) {
	newAgent := func() *Agent {
		return New(&resumeProvider{}, "test-model", &managerToolset{}, trace.New(io.Discard, false), io.Discard, 4)
	}
	src := newAgent()
	src.SetContextWindow(128000)
	src.contextUsage = &llm.Usage{InputTokens: llm.IntPtr(24000), OutputTokens: llm.IntPtr(1600)}
	src.contextMessages = len(src.messages)
	src.publishContext()

	// Round-trip checkpoint with ContextUsed persisted.
	dst := newAgent()
	if err := dst.RestoreState(*src.checkpoint.Load()); err != nil {
		t.Fatal(err)
	}
	used, capacity, known, estimated := dst.ContextUsage()
	if !known || !estimated || capacity != 128000 || used != 25600 {
		t.Fatalf("restored ContextUsage = (%d, %d, %v, %v), want (25600, 128000, true, true)", used, capacity, known, estimated)
	}

	// Older checkpoint without ContextUsed still reconstructs from ContextUsage + ContextWindow.
	var legacy SavedState
	if err := json.Unmarshal(*src.checkpoint.Load(), &legacy); err != nil {
		t.Fatal(err)
	}
	legacy.ContextUsed = 0
	legacyJSON, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	dstLegacy := newAgent()
	if err := dstLegacy.RestoreState(legacyJSON); err != nil {
		t.Fatal(err)
	}
	used, capacity, known, _ = dstLegacy.ContextUsage()
	if !known || capacity != 128000 || used != 25600 {
		t.Fatalf("legacy ContextUsage = (%d, %d, %v), want (25600, 128000, true)", used, capacity, known)
	}

	// Older checkpoint without ContextUsed or ContextUsage derives used from Remaining + ContextWindow.
	legacy.ContextUsage = nil
	legacy.Remaining = 75
	legacyNoUsageJSON, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	dstFallback := newAgent()
	if err := dstFallback.RestoreState(legacyNoUsageJSON); err != nil {
		t.Fatal(err)
	}
	used, capacity, known, _ = dstFallback.ContextUsage()
	if !known || capacity != 128000 || used != 32000 {
		t.Fatalf("fallback ContextUsage = (%d, %d, %v), want (32000, 128000, true)", used, capacity, known)
	}
}
