package control

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"qcode/internal/agent"
	"qcode/internal/llm"
	"qcode/internal/prompt"
	"qcode/internal/session"
	"qcode/internal/tools"
	"qcode/internal/trace"
)

type recordingHostProvider struct {
	mu       sync.Mutex
	requests []llm.Request
	nextPlan json.RawMessage
}

func (p *recordingHostProvider) Name() string { return "recording-provider" }

func (p *recordingHostProvider) Models(context.Context) ([]string, error) {
	return []string{"model-a", "model-b"}, nil
}

func (p *recordingHostProvider) ThinkingCapability(string) llm.ThinkingCapability {
	return llm.ThinkingCapability{
		Supported:     true,
		Adjustable:    true,
		Levels:        []string{"low", "high"},
		Default:       "low",
		RequestFormat: llm.ThinkingRequestReasoningEffort,
	}
}

func (p *recordingHostProvider) Complete(_ context.Context, req llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	p.mu.Lock()
	p.requests = append(p.requests, req)
	n := len(p.requests)
	planArgs := p.nextPlan
	p.nextPlan = nil
	p.mu.Unlock()
	if len(planArgs) > 0 {
		return llm.Response{
			Message: llm.Message{
				Role:      "assistant",
				ToolCalls: []llm.ToolCall{{ID: "call-plan", Name: "propose_plan", Arguments: planArgs}},
			},
			Usage: &llm.Usage{InputTokens: &n, OutputTokens: &n},
		}, nil
	}
	return llm.Response{
		Message: llm.Message{Role: "assistant", Content: "reply"},
		Usage:   &llm.Usage{InputTokens: &n, OutputTokens: &n},
	}, nil
}

func TestHostControlPlaneForwardingEndToEnd(t *testing.T) {
	ctx := context.Background()
	host := NewHost(ctx, 4)
	defer host.Shutdown()

	if err := host.SetConsultationTimeout(5 * time.Second); err != nil {
		t.Fatalf("SetConsultationTimeout error = %v", err)
	}

	provider := &recordingHostProvider{}
	root := t.TempDir()
	host.SetFactory(func(id, name, model string, main bool) (*agent.Agent, error) {
		reg, err := tools.New(root)
		if err != nil {
			return nil, err
		}
		wrapped := host.WrapToolset(id, reg, main)
		return agent.New(provider, model, wrapped, trace.New(io.Discard, false), io.Discard, 6), nil
	})

	if _, err := host.CreateMain("model-a"); err != nil {
		t.Fatal(err)
	}

	// Runner & Agent lookup
	rawRunner, ok := host.Runner("main")
	if !ok || rawRunner == nil {
		t.Fatal("Host.Runner(main) returned nil/false")
	}
	mainAgent, ok := host.Agent("main")
	if !ok || mainAgent == nil || rawRunner != any(mainAgent) {
		t.Fatal("Host.Agent(main) mismatch with Host.Runner(main)")
	}

	// AllowedAgentModels round-trip
	allowed := []agent.AllowedAgentModel{{Provider: "recording-provider", Model: "model-b", Role: "smart"}}
	host.SetAllowedAgentModels(allowed)
	if got := host.AllowedAgentModels(); len(got) != 1 || got[0].Model != "model-b" || got[0].Role != "smart" {
		t.Fatalf("AllowedAgentModels = %+v", got)
	}

	// SubmitAndWait, GetResult, LatestPrompt, ClearLatestPrompt, AgentKnowledge
	res, err := host.SubmitAndWait(ctx, "main", "initial task")
	if err != nil || res.Response != "reply" {
		t.Fatalf("SubmitAndWait = (%+v, %v)", res, err)
	}
	if fetched, err := host.GetResult(res.RequestID); err != nil || fetched.Response != "reply" {
		t.Fatalf("GetResult = (%+v, %v)", fetched, err)
	}
	if got := host.LatestPrompt("main"); got != "initial task" {
		t.Fatalf("LatestPrompt = %q, want 'initial task'", got)
	}
	host.ClearLatestPrompt("main")
	if got := host.LatestPrompt("main"); got != "" {
		t.Fatalf("LatestPrompt after ClearLatestPrompt = %q, want empty", got)
	}
	if knowledge := host.AgentKnowledge("main"); !strings.Contains(knowledge, "reply") {
		t.Fatalf("AgentKnowledge missing completed response: %q", knowledge)
	}

	// ConfigurationRevision & ApplySettings (including stale-revision rejection)
	rev, err := host.ConfigurationRevision("main")
	if err != nil {
		t.Fatalf("ConfigurationRevision error = %v", err)
	}
	err = host.ApplySettings("main", rev, func(s session.AgentSettings) error {
		if err := s.SetModel("model-b", "high", 128000); err != nil {
			return err
		}
		s.SetSkills(
			[]prompt.SkillSummary{{Name: "arch-guide", Description: "Architecture rules", AlwaysLoad: true}},
			map[string]string{"arch-guide": "Always preserve boundaries."},
		)
		return nil
	})
	if err != nil {
		t.Fatalf("ApplySettings error = %v", err)
	}
	if err := host.ApplySettings("main", rev, func(session.AgentSettings) error { return nil }); err == nil {
		t.Fatal("expected ApplySettings with stale revision to fail")
	}
	if summary, err := host.Summary("main"); err != nil || summary.Model != "model-b" {
		t.Fatalf("Summary after ApplySettings = (%+v, %v)", summary, err)
	}

	// SetWaitingForApproval is a no-op when idle/completed and transitions while running.
	host.SetWaitingForApproval("main", true)
	if summary, _ := host.Summary("main"); summary.Status != session.StatusCompleted {
		t.Fatalf("Status after SetWaitingForApproval(true) while completed = %s, want completed", summary.Status)
	}
	host.SetWaitingForApproval("main", false)

	worker, err := host.Create("model-a")
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Rename(worker.ID, "reviewer"); err != nil {
		t.Fatalf("Rename error = %v", err)
	}
	if s, err := host.Summary(worker.ID); err != nil || s.Name != "reviewer" {
		t.Fatalf("worker Summary after Rename = (%+v, %v)", s, err)
	}

	// StartPlanImplementation requires a submitted plan, exits Plan mode, and runs implementation.
	mainAgent.SetPlanMode(true)
	provider.mu.Lock()
	provider.nextPlan, _ = json.Marshal(agent.Plan{
		Title:      "Host Plan",
		Summary:    "Verify Host StartPlanImplementation forwarding",
		Steps:      []string{"Step 1"},
		Validation: []string{"go test ./internal/control"},
	})
	provider.mu.Unlock()
	if _, err := host.SubmitAndWait(ctx, "main", "draft a plan"); err != nil {
		t.Fatalf("Plan mode SubmitAndWait error = %v", err)
	}
	planRev, err := host.ConfigurationRevision("main")
	if err != nil {
		t.Fatal(err)
	}
	sub, err := host.StartPlanImplementation("main", planRev, "Execute approved plan step 1")
	if err != nil {
		t.Fatalf("StartPlanImplementation error = %v", err)
	}
	checkResult := func(requestID, want string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for {
			result, err := host.GetResult(requestID)
			if errors.Is(err, agent.ErrRequestPending) {
				if time.Now().After(deadline) {
					t.Fatalf("request %q still pending after 2s", requestID)
				}
				time.Sleep(10 * time.Millisecond)
				continue
			}
			if err != nil {
				t.Fatalf("GetResult(%q): %v", requestID, err)
			}
			if result.RequestID != requestID || result.Response != want {
				t.Fatalf("GetResult(%q) = %+v, want response %q", requestID, result, want)
			}
			return
		}
	}
	checkResult(sub.RequestID, "reply")
	if mainAgent.PlanMode() {
		t.Fatal("expected StartPlanImplementation to exit PlanMode")
	}

	// SubmitCompact
	compactSub, err := host.SubmitCompact("main")
	if err != nil {
		t.Fatalf("SubmitCompact error = %v", err)
	}
	checkResult(compactSub.RequestID, "Conversation compacted.")

	// Drain host.Events() asynchronously so FlushEvents() barrier can complete.
	go func() {
		for ev := range host.Events() {
			if ev.Barrier != nil {
				close(ev.Barrier)
			}
		}
	}()
	host.FlushEvents()
	savedAgents, nextID, workHistory := host.SaveSessionState()
	if len(savedAgents) != 2 || nextID < 1 || workHistory == nil || len(workHistory.Records) == 0 {
		t.Fatalf("SaveSessionState = (%d agents, nextID=%d, history=%+v)", len(savedAgents), nextID, workHistory)
	}
	onlyAgents, _ := host.SaveAgents()
	if len(onlyAgents) != 2 {
		t.Fatalf("SaveAgents len = %d, want 2", len(onlyAgents))
	}
	if wh := host.SaveWorkHistory(); wh == nil || len(wh.Records) == 0 {
		t.Fatalf("SaveWorkHistory empty")
	}
	if traceData, err := json.Marshal(host.DebugTrace()); err != nil || len(traceData) == 0 {
		t.Fatalf("DebugTrace marshal = (%d bytes, %v)", len(traceData), err)
	}
	if err := host.Reset("main"); err != nil {
		t.Fatalf("Reset(main) error = %v", err)
	}
}
