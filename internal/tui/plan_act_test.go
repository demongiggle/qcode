package tui

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"qcode/internal/agent"
	"qcode/internal/control"
	"qcode/internal/llm"
	"qcode/internal/session"
	"qcode/internal/trace"
)

type recordingPlanProvider struct {
	name     string
	models   []string
	levels   []string
	mu       sync.Mutex
	propose  bool
	requests []llm.Request
	done     chan struct{}
}

func (p *recordingPlanProvider) Name() string { return p.name }

func (p *recordingPlanProvider) Models(context.Context) ([]string, error) {
	return append([]string(nil), p.models...), nil
}

func (p *recordingPlanProvider) ThinkingCapability(string) llm.ThinkingCapability {
	return llm.ThinkingCapability{Adjustable: len(p.levels) > 0, Levels: append([]string(nil), p.levels...)}
}

func (*recordingPlanProvider) ContextWindow(context.Context, string) (int, error) { return 16000, nil }

func (p *recordingPlanProvider) Complete(_ context.Context, req llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	p.mu.Lock()
	copied := make([]llm.Message, len(req.Messages))
	copy(copied, req.Messages)
	reqCopy := req
	reqCopy.Messages = copied
	p.requests = append(p.requests, reqCopy)
	propose := p.propose
	done := p.done
	p.mu.Unlock()

	if propose {
		args, _ := json.Marshal(map[string]any{
			"title":      "Plan title",
			"summary":    "Complete self-contained summary with files and decisions.",
			"steps":      []string{"Edit target.go"},
			"validation": []string{"go test ./..."},
		})
		return llm.Response{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "plan-1", Name: "propose_plan", Arguments: args}}}}, nil
	}
	if done != nil {
		select {
		case <-done:
		default:
			close(done)
		}
	}
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "implemented"}}, nil
}

func (p *recordingPlanProvider) lastRequest() (llm.Request, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.requests) == 0 {
		return llm.Request{}, false
	}
	return p.requests[len(p.requests)-1], true
}

func newPlanActTestUI(t *testing.T, initialProvider *recordingPlanProvider) (*UI, *control.Host, *agent.Agent) {
	t.Helper()
	out, err := os.CreateTemp(t.TempDir(), "screen")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { out.Close() })
	u := New(nil, out, nil, initialProvider.Name(), initialProvider.models[0], t.TempDir())
	u.inputController.input = newInterruptReader(strings.NewReader(""))
	h := control.NewHost(context.Background(), 5)
	u.SetAgentManager(h)
	create := func(id, name, model string, main bool, backend session.CreationBackend) (*agent.Agent, error) {
		display, response := u.AddAgentView(id, initialProvider.Name(), model)
		a := agent.New(initialProvider, model, h.WrapToolset(id, &closeUITools{}, main), trace.New(display, false), response, 3)
		a.SetEndpoint(backend.Endpoint)
		return a, nil
	}
	h.SetFactory(func(id, name, model string, main bool) (*agent.Agent, error) {
		return create(id, name, model, main, session.CreationBackend{Provider: initialProvider.Name()})
	})
	h.SetProviderFactory(create)
	if _, err := h.CreateMain(initialProvider.models[0]); err != nil {
		t.Fatal(err)
	}
	a, _ := h.Agent("main")
	u.SetRunner(a)
	t.Cleanup(u.shutdownAgentManager)
	return u, h, a
}

func waitForIdleAgent(t *testing.T, h *control.Host, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		summary, err := h.Summary(id)
		if err != nil {
			t.Fatal(err)
		}
		if summary.Status == session.StatusIdle || summary.Status == session.StatusCompleted || summary.Status == session.StatusFailed {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for agent %s (status=%s)", id, summary.Status)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestPlanActClearsHistoryDiscardsTodoAndKeepsScrollbackAndPlan(t *testing.T) {
	provider := &recordingPlanProvider{name: "ollama", models: []string{"shared"}}
	u, h, a := newPlanActTestUI(t, provider)

	// Run a pre-plan turn and populate scrollback + active todo panel.
	if _, err := h.SubmitAndWait(context.Background(), "main", "earlier unrelated chat"); err != nil {
		t.Fatal(err)
	}
	u.view.PrintSystemMessage("scrollback marker")
	u.views["main"].todo.hasLive = true
	u.views["main"].todo.lastText = "# Todo (0/1 done)"

	// Enter Plan mode and submit a complete plan.
	u.handlePlanCommand(context.Background(), "")
	provider.mu.Lock()
	provider.propose = true
	provider.mu.Unlock()
	if _, err := h.SubmitAndWait(context.Background(), "main", "design the plan"); err != nil {
		t.Fatal(err)
	}
	planText, ok := a.LatestPlanText()
	if !ok {
		t.Fatal("expected submitted plan")
	}

	// Act on the plan.
	done := make(chan struct{})
	provider.mu.Lock()
	provider.propose = false
	provider.done = done
	provider.mu.Unlock()
	uiInputHost{ui: u}.ExecuteModeDecision(context.Background(), session.InteractionPlanDecision, planDecisionImplement)

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for implementation call")
	}
	waitForIdleAgent(t, h, "main")

	req, ok := provider.lastRequest()
	if !ok || len(req.Messages) != 2 {
		t.Fatalf("implementation request messages = %+v, want 2 (system + plan)", req.Messages)
	}
	if !strings.Contains(req.Messages[1].Content, planText) {
		t.Fatalf("implementation prompt missing plan text: %q", req.Messages[1].Content)
	}
	if a.PlanMode() {
		t.Fatal("Plan mode remained active after implementation started")
	}
	if gotPlan, exists := a.LatestPlanText(); !exists || gotPlan != planText {
		t.Fatalf("saved plan was not preserved after approval: exists=%v plan=%q", exists, gotPlan)
	}
	if u.views["main"].todo.hasLive || u.views["main"].todo.lastText != "" {
		t.Fatalf("active todo panel was not discarded: %+v", u.views["main"].todo)
	}
	out := providerOutput(u, "main")
	if !strings.Contains(out, "scrollback marker") {
		t.Fatalf("scrollback was unexpectedly cleared: %q", out)
	}
	if !strings.Contains(out, "previous context cleared") {
		t.Fatalf("missing context-cleared notice: %q", out)
	}
	if strings.Contains(out, "Workspace mutation tools are unavailable.") {
		t.Fatalf("plan entry showed obsolete mutation-tools notice: %q", out)
	}
}

func TestPlanActWithModelSelectionClearsHistoryWithoutHistoryKeptWarning(t *testing.T) {
	initial := &recordingPlanProvider{name: "ollama", models: []string{"shared"}}
	target := &recordingPlanProvider{name: "openai", models: []string{"gpt-impl"}, done: make(chan struct{})}
	// Down arrow selects "openai" (second provider), Enter accepts provider,
	// Enter accepts model ("gpt-impl"; no thinking levels so no third prompt).
	keys := "\x1b[B\r\r"
	u, h, a := newPlanActTestUI(t, initial)
	u.providers.names = []string{"ollama", "openai"}
	u.SetProviderFactory(func(_ context.Context, name string) (llm.Provider, string, error) {
		if name == "openai" {
			return target, "https://openai.test/v1", nil
		}
		return initial, "", nil
	})

	// Seed history and create a submitted plan on the initial provider.
	if _, err := h.SubmitAndWait(context.Background(), "main", "pre-plan turn on ollama"); err != nil {
		t.Fatal(err)
	}
	u.handlePlanCommand(context.Background(), "")
	initial.mu.Lock()
	initial.propose = true
	initial.mu.Unlock()
	if _, err := h.SubmitAndWait(context.Background(), "main", "plan on ollama"); err != nil {
		t.Fatal(err)
	}

	// Drain any line-interrupt byte queued by QueueModeDecision before injecting
	// selector keys, then run the provider/model/thinking picker + act flow.
	// Keys stay buffered for the selector to consume; data is intentionally
	// not closed, since the event watcher may still call InterruptLine.
	h.FlushEvents()
	u.inputController.input = newInterruptReader(strings.NewReader(""))
	for _, key := range []byte(keys) {
		u.inputController.input.data <- key
	}

	u.handlePlanActWithModelSelection(context.Background())

	select {
	case <-target.done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for implementation on switched provider")
	}
	waitForIdleAgent(t, h, "main")

	req, ok := target.lastRequest()
	if !ok || len(req.Messages) != 2 {
		t.Fatalf("switched provider received %d messages, want 2 (system + plan): %+v", len(req.Messages), req.Messages)
	}
	if strings.Contains(req.Messages[1].Content, "pre-plan turn on ollama") {
		t.Fatalf("old history leaked into switched provider: %+v", req.Messages)
	}
	if a.PlanMode() {
		t.Fatal("Plan mode remained active after provider switch + act")
	}
	out := providerOutput(u, "main")
	if strings.Contains(out, "History kept.") {
		t.Fatalf("plan-to-act provider switch emitted obsolete 'History kept.' warning: %q", out)
	}
}

func TestInlinePlanningRequests(t *testing.T) {
	for _, tc := range []struct{ command, request string }{
		{"/plan", "xxxx"},
		{"/plan", "act"}, {"/plan", "show"}, {"/plan", "off"},
		{"/skillplan", "create"}, {"/skillplan", "show"}, {"/skillplan", "off"},
		{"/plan", "show me how to add  offline search\nKeep the API stable."},
		{"/plan", "act on the feedback"},
		{"/skillplan", "review migrations"},
		{"/skillplan", "create a skill to check  SQL\nInclude examples."},
		{"/skillplan", "show me a release workflow"},
	} {
		t.Run(tc.command+" "+tc.request, func(t *testing.T) {
			provider := &recordingPlanProvider{name: "ollama", models: []string{"shared"}}
			u, h, a := newPlanActTestUI(t, provider)
			u.handleSubmittedLine(context.Background(), tc.command+"   "+tc.request)
			waitForIdleAgent(t, h, "main")
			skill := tc.command == "/skillplan"
			if a.SkillPlanMode() != skill || a.PlanMode() == skill {
				t.Fatal("wrong planning mode")
			}
			req, ok := provider.lastRequest()
			if !ok || len(req.Messages) < 2 || req.Messages[1].Role != "user" || req.Messages[1].Content != tc.request {
				t.Fatalf("expected request %q, got %+v", tc.request, req.Messages)
			}
		})
	}
}
