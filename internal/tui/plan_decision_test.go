package tui

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"qcode/internal/question"
	"qcode/internal/session"
)

type planDecisionTestRunner struct {
	planMode  bool
	skillMode bool
	plan      string
	draft     string
}

func (*planDecisionTestRunner) Run(context.Context, string) error { return nil }
func (r *planDecisionTestRunner) PlanMode() bool                  { return r.planMode }
func (r *planDecisionTestRunner) SetPlanMode(enabled bool)        { r.planMode = enabled }
func (r *planDecisionTestRunner) LatestPlanText() (string, bool)  { return r.plan, r.plan != "" }
func (*planDecisionTestRunner) ClearLatestPlan()                  {}
func (r *planDecisionTestRunner) SkillPlanMode() bool             { return r.skillMode }
func (r *planDecisionTestRunner) SetSkillPlanMode(enabled bool)   { r.skillMode = enabled }
func (r *planDecisionTestRunner) LatestSkillDraftText() (string, bool) {
	return r.draft, r.draft != ""
}
func (r *planDecisionTestRunner) LatestSkillDraftParts() (string, string, string, bool) {
	return "test-skill", ".qcode/skills", r.draft, r.draft != ""
}
func (*planDecisionTestRunner) ClearLatestSkillDraft() {}

type planDecisionTestManager struct {
	*layoutManager
	runner   any
	waiter   session.InteractionWaiter
	mu       sync.Mutex
	resolved []session.Resolution
}

func (m *planDecisionTestManager) Runner(string) (any, bool) {
	if m.runner == nil {
		return nil, false
	}
	return m.runner, true
}

func (m *planDecisionTestManager) BeginInteraction(session.Interaction) (session.InteractionWaiter, error) {
	return m.waiter, nil
}

func (m *planDecisionTestManager) ResolveInteraction(resolution session.Resolution) error {
	m.mu.Lock()
	m.resolved = append(m.resolved, resolution)
	m.mu.Unlock()
	return nil
}

func (m *planDecisionTestManager) resolvedCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.resolved)
}

type fakePlanWaiter struct {
	info session.Interaction
	ch   chan session.Resolution
}

func (w *fakePlanWaiter) InteractionInfo() session.Interaction { return w.info }

func (w *fakePlanWaiter) Wait(ctx context.Context) (session.Resolution, error) {
	select {
	case resolution := <-w.ch:
		return resolution, nil
	case <-ctx.Done():
		return session.Resolution{}, ctx.Err()
	}
}

func TestDecisionPanelViewArtifactBeforeChoosing(t *testing.T) {
	for _, tc := range []struct {
		name        string
		kind        session.InteractionKind
		artifact    string
		prompt      string
		hint        string
		body        string
		stayKeys    string
		stayMessage string
	}{
		{
			name:        "plan",
			kind:        session.InteractionPlanDecision,
			artifact:    "# My Plan\n\nunique plan body\n\n1. Do the thing",
			prompt:      "Plan ready — My Plan. What would you like to do?",
			hint:        "v View plan",
			body:        "unique plan body",
			stayKeys:    "3",
			stayMessage: "Plan saved; staying in Plan mode. Press Alt+P to review it.",
		},
		{
			name:        "skill draft",
			kind:        session.InteractionSkillPlanDecision,
			artifact:    "# Skill draft: review-migrations\n\nunique draft body",
			prompt:      "Skill draft ready — Skill draft: review-migrations. Create it now, or stay in Skill Plan mode to request refinements?",
			hint:        "v View draft",
			body:        "unique draft body",
			stayKeys:    "2",
			stayMessage: "Skill draft saved; staying in Skill Plan mode. Press Alt+P to review it.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, frames := panelFixture(t)
			runner := &planDecisionTestRunner{
				planMode:  tc.kind == session.InteractionPlanDecision,
				skillMode: tc.kind == session.InteractionSkillPlanDecision,
				plan:      tc.artifact,
				draft:     tc.artifact,
			}
			u.manager = &planDecisionTestManager{layoutManager: u.manager.(*layoutManager), runner: runner}
			c := u.inputCtrl()
			c.modeDecisions = append(c.modeDecisions, &modeDecisionRequest{agentID: "main", artifact: tc.artifact, kind: tc.kind})

			done := make(chan struct{})
			go func() {
				defer close(done)
				c.HandlePendingModeDecision(context.Background())
			}()

			frame := waitQuestionnaireFrame(t, frames, tc.prompt[:min(35, len(tc.prompt))])
			if !strings.Contains(frame, tc.hint) {
				t.Fatalf("decision panel missing %q:\n%s", tc.hint, frame)
			}
			c.input.route([]byte("v"))
			frame = waitQuestionnaireFrame(t, frames, tc.body)
			if strings.Contains(frame, "Question 1/1") {
				t.Fatalf("artifact body shown in question panel, want report panel:\n%s", frame)
			}
			select {
			case <-done:
				t.Fatal("viewing the artifact resolved the decision")
			default:
			}
			c.input.route([]byte("\x1b"))
			waitQuestionnaireFrame(t, frames, tc.prompt[:min(35, len(tc.prompt))])
			// Returning from the artifact reselects the default, so
			// pick Stay explicitly before confirming.
			c.input.route([]byte(tc.stayKeys + "\r"))
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("decision did not complete after viewing and Enter")
			}
			displayed := strings.Join(u.view.display.Lines(), "\n")
			if !strings.Contains(displayed, tc.stayMessage) {
				t.Fatalf("stay message = %q, want %q in %q", displayed, tc.stayMessage, displayed)
			}
		})
	}
}

func TestDecisionPanelRemoteResolutionNotConsumedByViewing(t *testing.T) {
	u, frames := panelFixture(t)
	artifact := "# Broker Plan\n\nbroker body marker"
	runner := &planDecisionTestRunner{planMode: true, plan: artifact}
	waiter := &fakePlanWaiter{
		info: session.Interaction{ID: "interaction-1", AgentID: "main", Kind: session.InteractionPlanDecision},
		ch:   make(chan session.Resolution, 1),
	}
	manager := &planDecisionTestManager{layoutManager: u.manager.(*layoutManager), runner: runner, waiter: waiter}
	u.manager = manager
	c := u.inputCtrl()
	c.modeDecisions = append(c.modeDecisions, &modeDecisionRequest{
		agentID: "main", artifact: artifact, kind: session.InteractionPlanDecision, waiter: waiter,
	})

	done := make(chan struct{})
	go func() {
		defer close(done)
		c.HandlePendingModeDecision(context.Background())
	}()

	waitQuestionnaireFrame(t, frames, "Plan ready — Broker Plan")
	c.input.route([]byte("v"))
	waitQuestionnaireFrame(t, frames, "broker body marker")

	value, err := json.Marshal("stay")
	if err != nil {
		t.Fatal(err)
	}
	waiter.ch <- session.Resolution{InteractionID: "interaction-1", Value: value, ResolvedBy: "browser"}
	select {
	case <-done:
		t.Fatal("decision completed while the local user was still reading the report")
	case <-time.After(150 * time.Millisecond):
	}
	if manager.resolvedCount() != 0 {
		t.Fatal("viewing resolved the broker interaction")
	}
	c.input.route([]byte("\x1b"))
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("remote resolution did not unwind after closing the report")
	}
	if manager.resolvedCount() != 0 {
		t.Fatal("remote resolution consumed as a local resolution")
	}
	displayed := strings.Join(u.view.display.Lines(), "\n")
	if !strings.Contains(displayed, "Press Alt+P to review it.") {
		t.Fatalf("expected stay outcome after remote resolution, display = %q", displayed)
	}
}

func TestDecisionPanelNonFixedTypedVPrintsArtifactAndReasks(t *testing.T) {
	u, _ := panelFixture(t)
	u.view.fixedInput = false
	c := u.inputCtrl()
	artifact := &decisionArtifact{title: "Plan", text: "# My Plan\n\nunique plan body"}
	c.input.route([]byte("v\r3\r"))
	answers, _, err := c.runQuestions(context.Background(), []question.Question{{
		Text:    "Plan ready — My Plan. What would you like to do?",
		Options: planDecisionOptions,
	}}, 0, nil, "Ctrl+C keeps the current mode active.", false, session.InteractionPlanDecision, artifact)
	if err != nil || len(answers) != 1 || answers[0] != planDecisionOptions[2] {
		t.Fatalf("answers = %v, err = %v", answers, err)
	}
	displayed := strings.Join(u.view.display.Lines(), "\n")
	if !strings.Contains(displayed, "unique plan body") {
		t.Fatalf("typed v did not print artifact:\n%s", displayed)
	}
	if !strings.Contains(strings.Join(strings.Fields(displayed), " "), "Type v to view") {
		t.Fatalf("non-fixed prompt missing view note:\n%s", displayed)
	}
}

func TestTypingVInCustomPanelStillEntersText(t *testing.T) {
	u, _ := panelFixture(t)
	c := u.inputCtrl()
	c.input.route([]byte("v\r"))
	answers, _, err := c.runQuestions(context.Background(), []question.Question{{
		Text: "Pick", Options: []string{"one", "two"}, AllowCustom: true,
	}}, 0, nil, "", false, "", nil)
	if err != nil || len(answers) != 1 || answers[0] != "v" {
		t.Fatalf("answers = %v, err = %v; want custom answer v", answers, err)
	}
}

func TestRequestPlanViewEligibility(t *testing.T) {
	for _, tc := range []struct {
		name   string
		runner *planDecisionTestRunner
		fixed  bool
		want   bool
	}{
		{"plan mode with plan", &planDecisionTestRunner{planMode: true, plan: "# P\n\nbody"}, true, true},
		{"skill mode with draft", &planDecisionTestRunner{skillMode: true, draft: "# Skill draft: x\n\nbody"}, true, true},
		{"normal mode", &planDecisionTestRunner{plan: "# P\n\nbody"}, true, false},
		{"plan mode without plan", &planDecisionTestRunner{planMode: true}, true, false},
		{"after implementation starts", &planDecisionTestRunner{planMode: false, plan: "# P\n\nbody"}, true, false},
		{"non-fixed input", &planDecisionTestRunner{planMode: true, plan: "# P\n\nbody"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, _ := panelFixture(t)
			u.manager = &planDecisionTestManager{layoutManager: u.manager.(*layoutManager), runner: tc.runner}
			u.view.fixedInput = tc.fixed
			c := u.inputCtrl()
			if got := c.RequestPlanView(); got != tc.want {
				t.Fatalf("RequestPlanView = %v, want %v", got, tc.want)
			}
			c.planViewMu.Lock()
			queued := append([]string(nil), c.planViews...)
			c.planViewMu.Unlock()
			if tc.want && (len(queued) != 1 || queued[0] != "main") {
				t.Fatalf("queued plan views = %v, want [main]", queued)
			}
			if !tc.want && len(queued) != 0 {
				t.Fatalf("queued plan views = %v, want none", queued)
			}
		})
	}
}

func TestHandlePendingPlanViewDropsIneligibleRequests(t *testing.T) {
	for _, tc := range []struct {
		name   string
		queued string
		runner *planDecisionTestRunner
	}{
		{"non-active tab", "agent-1", &planDecisionTestRunner{planMode: true, plan: "# P\n\nbody"}},
		{"no longer eligible", "main", &planDecisionTestRunner{planMode: false, plan: "# P\n\nbody"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, _ := panelFixture(t)
			u.manager = &planDecisionTestManager{layoutManager: u.manager.(*layoutManager), runner: tc.runner}
			c := u.inputCtrl()
			c.planViews = []string{tc.queued}
			c.HandlePendingPlanView()
			c.planViewMu.Lock()
			remaining := len(c.planViews)
			c.planViewMu.Unlock()
			if remaining != 0 {
				t.Fatalf("plan views remaining = %d, want dropped", remaining)
			}
		})
	}
}

func TestAltPComposerFlowRestoresMidLineDraft(t *testing.T) {
	u, frames := panelFixture(t)
	runner := &planDecisionTestRunner{planMode: true, plan: "# My Plan\n\noriginal plan body"}
	u.manager = &planDecisionTestManager{layoutManager: u.manager.(*layoutManager), runner: runner}
	c := u.inputCtrl()
	c.terminal.SetExpandedDraft("abcd")
	c.input.route([]byte("\x1b[D\x1b[D"))
	paused := make(chan bool, 1)
	go func() { _, skip, err := c.ReadComposerLine(); paused <- skip && err == nil }()
	waitQuestionnaireFrame(t, frames, "abcd")
	waitQuestionnaireFrame(t, frames, "abcd")
	c.input.route([]byte(altPlanPanel))
	if !<-paused {
		t.Fatal("composer did not pause for Alt+P plan view")
	}
	runner.plan = "# My Plan\n\nupdated plan body"
	done := make(chan struct{})
	go func() { defer close(done); c.HandlePendingPlanView() }()
	frame := waitQuestionnaireFrame(t, frames, "updated plan body")
	if strings.Contains(frame, "original plan body") {
		t.Fatalf("plan view showed stale artifact:\n%s", frame)
	}
	c.input.route([]byte("\x1b"))
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("plan view did not close")
	}
	c.input.route([]byte("X\r"))
	line, _, err := c.ReadComposerLine()
	if err != nil || line != "abXcd" {
		t.Fatalf("resumed draft %q, %v; want abXcd", line, err)
	}
}
