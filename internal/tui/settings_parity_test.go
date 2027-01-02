package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"qcode/internal/config"
	"qcode/internal/llm"
	"qcode/internal/prompt"
	"qcode/internal/session"
)

type parityAgentRunner struct {
	model     string
	thinking  string
	capacity  int
	tools     map[string]bool
	skills    []prompt.SkillSummary
	bodies    map[string]string
	models    []string
	levels    []string
	systemMsg string
}

func (r *parityAgentRunner) Run(context.Context, string) error { return nil }
func (r *parityAgentRunner) ListModels(context.Context) ([]string, error) {
	return append([]string(nil), r.models...), nil
}
func (r *parityAgentRunner) ThinkingCapability() llm.ThinkingCapability {
	return llm.ThinkingCapability{Supported: true, Adjustable: true, Levels: append([]string(nil), r.levels...), Default: "low"}
}
func (r *parityAgentRunner) ThinkingCapabilityFor(string) llm.ThinkingCapability {
	return r.ThinkingCapability()
}
func (r *parityAgentRunner) ThinkingLevel() string               { return r.thinking }
func (r *parityAgentRunner) SelectedSkills() []prompt.SkillSummary { return append([]prompt.SkillSummary(nil), r.skills...) }
func (r *parityAgentRunner) ToolNames() []string {
	names := make([]string, 0, len(r.tools))
	for k := range r.tools {
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}
func (r *parityAgentRunner) ToolEnabled(name string) bool { return r.tools[name] }
func (r *parityAgentRunner) ToggleTool(name string, enabled bool) {
	r.tools[name] = enabled
}
func (r *parityAgentRunner) ContextCapacity() (int, bool) { return r.capacity, r.capacity > 0 }
func (r *parityAgentRunner) ContextRemaining() (int, bool, bool) {
	return 80, r.capacity > 0, false
}
func (r *parityAgentRunner) RefreshContext(context.Context) {}

type paritySettingsEditor struct {
	runner *parityAgentRunner
}

func (e paritySettingsEditor) SetModel(model, thinking string, capacity int) error {
	e.runner.model = model
	e.runner.thinking = thinking
	if capacity > 0 {
		e.runner.capacity = capacity
	}
	return nil
}

func (e paritySettingsEditor) SetSkills(skills []prompt.SkillSummary, bodies map[string]string) {
	e.runner.skills = append([]prompt.SkillSummary(nil), skills...)
	e.runner.bodies = bodies
}

type parityManager struct {
	runner   *parityAgentRunner
	revision uint64
	events   chan session.Event
}

func newParityManager(r *parityAgentRunner) *parityManager {
	return &parityManager{runner: r, revision: 1, events: make(chan session.Event)}
}
func (m *parityManager) Events() <-chan session.Event { return m.events }
func (m *parityManager) List() []session.Summary {
	return []session.Summary{{ID: "main", Name: "main", Provider: "openai", Model: m.runner.model, Status: session.StatusIdle}}
}
func (m *parityManager) Summary(id string) (session.Summary, error) {
	if id != "main" {
		return session.Summary{}, session.ErrUnknownAgent
	}
	return session.Summary{ID: "main", Name: "main", Provider: "openai", Model: m.runner.model, Status: session.StatusIdle}, nil
}
func (m *parityManager) Runner(id string) (any, bool) {
	if id != "main" {
		return nil, false
	}
	return m.runner, true
}
func (m *parityManager) Create(string) (session.Summary, error)                  { return session.Summary{}, nil }
func (m *parityManager) Start(string, string) error                              { return nil }
func (m *parityManager) Submit(string, string) (session.Submission, error)       { return session.Submission{}, nil }
func (m *parityManager) SubmitCompact(string) (session.Submission, error)        { return session.Submission{}, nil }
func (m *parityManager) Rename(string, string) error                             { return nil }
func (m *parityManager) Cancel(string) error                                     { return nil }
func (m *parityManager) Close(string) error                                      { return nil }
func (m *parityManager) Reset(string) error                                      { return nil }
func (m *parityManager) SetWaitingForApproval(string, bool)                      {}
func (m *parityManager) Shutdown()                                               { close(m.events) }
func (m *parityManager) ConfigurationRevision(string) (uint64, error)            { return m.revision, nil }
func (m *parityManager) ApplySettings(id string, rev uint64, fn func(session.AgentSettings) error) error {
	if id != "main" {
		return session.ErrUnknownAgent
	}
	if rev != m.revision {
		return errors.New("stale revision")
	}
	if err := fn(paritySettingsEditor{runner: m.runner}); err != nil {
		return err
	}
	m.revision++
	return nil
}

func TestTUICommandAndRemoteSettingsParity(t *testing.T) {
	workspace := t.TempDir()
	catalog := []prompt.SkillSummary{
		{Name: "global-doc", Description: "Global skill", Local: false},
		{Name: "local-arch", Description: "Workspace skill", Local: true},
	}
	skillBodies := map[string]string{
		"local-arch": "# Local Architecture Rules",
	}

	setupSurface := func(t *testing.T) (*UI, *parityAgentRunner, string, *[]string, *[]string) {
		t.Helper()
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		writer := config.NewRuntimePreferenceWriterForPath(cfgPath)

		runner := &parityAgentRunner{
			model:     "model-a",
			thinking:  "low",
			capacity:  128000,
			tools:     map[string]bool{"read": true, "web_fetch": true},
			models:    []string{"model-a", "model-b"},
			levels:    []string{"low", "high"},
			systemMsg: "FROZEN-SYSTEM-PREFIX",
		}
		mgr := newParityManager(runner)
		u := newTestUIWithRoot(t, workspace, "openai", "model-a")
		u.SetAgentManager(mgr)
		u.AddAgentView("main", "openai", "model-a")
		u.SetRunner(runner)
		u.SetRuntimePreferenceWriters(RuntimePreferenceWriters{
			Model:  writer,
			Skills: writer,
		})
		var lastNames, lastAlways []string
		u.SetSkillCatalog(catalog, nil)
		u.SetSkillBodyLoader(func(names []string) (map[string]string, error) {
			out := make(map[string]string, len(names))
			for _, n := range names {
				if body, ok := skillBodies[n]; ok {
					out[n] = body
				}
			}
			return out, nil
		})
		u.SetAgentSkillHandler("main", func(names, always []string) {
			lastNames = append([]string(nil), names...)
			lastAlways = append([]string(nil), always...)
		})
		t.Cleanup(u.ShutdownAgentManager)
		return u, runner, cfgPath, &lastNames, &lastAlways
	}

	tuiUI, tuiRunner, tuiCfgPath, tuiSkillNames, tuiSkillAlways := setupSurface(t)
	remUI, remRunner, remCfgPath, remSkillNames, remSkillAlways := setupSurface(t)
	ctx := context.Background()

	// 1. Model + thinking change
	tuiUI.setModelCommand(ctx, []string{"/model", "model-b", "high"})
	if err := remUI.ConfigureRemoteAgent(ctx, "main", RemoteAgentSettings{Model: "model-b", Thinking: "high"}); err != nil {
		t.Fatalf("ConfigureRemoteAgent(model) error = %v", err)
	}
	if tuiRunner.model != "model-b" || remRunner.model != "model-b" || tuiRunner.thinking != "high" || remRunner.thinking != "high" {
		t.Fatalf("model/thinking parity mismatch: tui=(%q,%q) remote=(%q,%q)", tuiRunner.model, tuiRunner.thinking, remRunner.model, remRunner.thinking)
	}

	// 2. Tool toggle
	tuiUI.setToolCommand([]string{"/tool", "web_fetch", "off"})
	if err := remUI.ConfigureRemoteAgent(ctx, "main", RemoteAgentSettings{Tools: map[string]bool{"web_fetch": false}}); err != nil {
		t.Fatalf("ConfigureRemoteAgent(tools) error = %v", err)
	}
	if tuiRunner.ToolEnabled("web_fetch") || remRunner.ToolEnabled("web_fetch") {
		t.Fatalf("tool toggle parity mismatch: tui=%t remote=%t", tuiRunner.ToolEnabled("web_fetch"), remRunner.ToolEnabled("web_fetch"))
	}

	// 3. Global lazy + workspace-local always-load skill selection
	tuiUI.setSkillCommand([]string{"/skill", "global-doc,", "local-arch!"})
	if err := remUI.ConfigureRemoteAgent(ctx, "main", RemoteAgentSettings{Skills: []string{"global-doc", "local-arch!"}}); err != nil {
		t.Fatalf("ConfigureRemoteAgent(skills) error = %v", err)
	}
	if !slices.Equal(*tuiSkillNames, *remSkillNames) || !slices.Equal(*tuiSkillAlways, *remSkillAlways) {
		t.Fatalf("onSkills parity mismatch: tui=(%v,%v) remote=(%v,%v)", *tuiSkillNames, *tuiSkillAlways, *remSkillNames, *remSkillAlways)
	}
	if !slices.Equal(tuiRunner.skills, remRunner.skills) {
		t.Fatalf("SelectedSkills parity mismatch: tui=%+v remote=%+v", tuiRunner.skills, remRunner.skills)
	}
	if tuiRunner.bodies["local-arch"] != remRunner.bodies["local-arch"] || tuiRunner.bodies["local-arch"] == "" {
		t.Fatalf("always-load skill bodies mismatch: tui=%+v remote=%+v", tuiRunner.bodies, remRunner.bodies)
	}

	// 4. Persisted config.toml bytes must be byte-identical across both surfaces!
	tuiBytes, err := os.ReadFile(tuiCfgPath)
	if err != nil {
		t.Fatalf("read tui config.toml: %v", err)
	}
	remBytes, err := os.ReadFile(remCfgPath)
	if err != nil {
		t.Fatalf("read remote config.toml: %v", err)
	}
	if string(tuiBytes) != string(remBytes) {
		t.Fatalf("persisted config.toml diverged between TUI and Remote:\n--- TUI ---\n%s\n--- Remote ---\n%s", tuiBytes, remBytes)
	}
}

func newTestUIWithRoot(t *testing.T, root, provider, model string) *UI {
	t.Helper()
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inR.Close(); _ = inW.Close() })
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = outR.Close(); _ = outW.Close() })
	return New(inR, outW, nil, provider, model, root)
}
