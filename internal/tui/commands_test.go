package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	term "qcode/internal/lineedit"

	"qcode/internal/config"
	"qcode/internal/llm"
	"qcode/internal/session"
	qtheme "qcode/internal/theme"
)

type resettableRunner struct {
	reset bool
}

type interactiveTestRunner struct {
	enabled bool
}

func (*interactiveTestRunner) Run(context.Context, string) error { return nil }
func (r *interactiveTestRunner) InteractiveMode() bool           { return r.enabled }
func (*interactiveTestRunner) InteractiveAvailable() bool        { return true }
func (r *interactiveTestRunner) SetInteractiveMode(on bool)      { r.enabled = on }

func TestInteractiveCommandAndStatus(t *testing.T) {
	var output bytes.Buffer
	runner := &interactiveTestRunner{}
	u := &UI{runner: runner, view: TerminalView{display: newHistoryWriter(&output)}}
	u.handleInteractiveCommand([]string{"/interactive", "on"})
	if !runner.enabled || u.modeLabel() != "INTERACTIVE" {
		t.Fatal("interactive toggle did not update active mode")
	}
	if got := compactStatusBar([]string{"unknown", "I:0 O:0", "", u.modeLabel()}, false, false, false); !strings.Contains(got, "[MODE INT]") {
		t.Fatalf("compact status omitted mode: %q", got)
	}
	u.handleInteractiveCommand([]string{"/interactive", "off"})
	if runner.enabled || u.modeLabel() != "" {
		t.Fatal("interactive mode remained enabled")
	}
}

func (*resettableRunner) Run(context.Context, string) error { return nil }
func (r *resettableRunner) ResetSession()                   { r.reset = true }

type configurableMaxStepsRunner struct {
	maxSteps int
}

func (*configurableMaxStepsRunner) Run(context.Context, string) error { return nil }
func (r *configurableMaxStepsRunner) MaxSteps() int                   { return r.maxSteps }
func (r *configurableMaxStepsRunner) SetMaxSteps(maxSteps int)        { r.maxSteps = maxSteps }

type runtimePreferenceRecorder struct {
	provider         string
	providerCalls    int
	model            string
	thinking         string
	maxSteps         int
	hidden           []string
	modelCalls       int
	stepsCalls       int
	statusCalls      int
	theme            string
	themeCalls       int
	modelErr         error
	maxStepsErr      error
	statusErr        error
	themeErr         error
	interactive      bool
	interactiveCalls int
	interactiveErr   error
	autoreview       bool
	autoreviewCalls  int
	autoreviewErr    error
	reviewProvider   string
	reviewModel      string
	reviewCalls      int
	reviewErr        error
	autoreviewRuns   int
	runsCalls        int
	runsErr          error
	selected         []string
	selectedAlways   []string
	skillWorkspace   string
	localSelected    []string
	localAlways      []string
	skillsCalls      int
	skillsErr        error
	allowed          []config.AllowedAgentModel
	allowedCalls     int
	allowedErr       error
}

func (r *runtimePreferenceRecorder) writers() RuntimePreferenceWriters {
	return RuntimePreferenceWriters{
		Model: r, Autoreview: r, Display: r,
		Interactive: r, Skills: r, AllowedModels: r,
	}
}

func (r *runtimePreferenceRecorder) PersistProvider(provider, model, thinking string) error {
	r.providerCalls++
	r.provider, r.model, r.thinking = provider, model, thinking
	return r.modelErr
}

func (r *runtimePreferenceRecorder) PersistModel(provider, model, thinking string) error {
	r.modelCalls++
	r.provider, r.model, r.thinking = provider, model, thinking
	return r.modelErr
}

func (r *runtimePreferenceRecorder) PersistMaxSteps(maxSteps int) error {
	r.stepsCalls++
	r.maxSteps = maxSteps
	return r.maxStepsErr
}

func (r *runtimePreferenceRecorder) PersistStatuslineHidden(hidden []string) error {
	r.statusCalls++
	r.hidden = append([]string(nil), hidden...)
	return r.statusErr
}

func (r *runtimePreferenceRecorder) PersistTheme(id string) error {
	r.themeCalls++
	r.theme = id
	return r.themeErr
}

func (r *runtimePreferenceRecorder) PersistInteractive(enabled bool) error {
	r.interactiveCalls++
	r.interactive = enabled
	return r.interactiveErr
}

func (r *runtimePreferenceRecorder) PersistAutoreview(enabled bool) error {
	r.autoreviewCalls++
	r.autoreview = enabled
	return r.autoreviewErr
}

func (r *runtimePreferenceRecorder) PersistAutoreviewModel(provider, model string) error {
	r.reviewCalls++
	r.reviewProvider, r.reviewModel = provider, model
	return r.reviewErr
}

func (r *runtimePreferenceRecorder) PersistAutoreviewRuns(runs int) error {
	r.runsCalls++
	r.autoreviewRuns = runs
	return r.runsErr
}

func (r *runtimePreferenceRecorder) PersistSelectedSkills(selected, always []string) error {
	r.skillsCalls++
	r.skillWorkspace = ""
	r.selected = append([]string(nil), selected...)
	r.selectedAlways = append([]string(nil), always...)
	r.localSelected = nil
	r.localAlways = nil
	return r.skillsErr
}

func (r *runtimePreferenceRecorder) PersistWorkspaceSelectedSkills(workspace string, selected, always, localSelected, localAlways []string) error {
	r.skillsCalls++
	r.skillWorkspace = workspace
	r.selected = append([]string(nil), selected...)
	r.selectedAlways = append([]string(nil), always...)
	r.localSelected = append([]string(nil), localSelected...)
	r.localAlways = append([]string(nil), localAlways...)
	return r.skillsErr
}

func (r *runtimePreferenceRecorder) PersistAllowedAgentModels(entries []config.AllowedAgentModel) error {
	r.allowedCalls++
	r.allowed = append([]config.AllowedAgentModel(nil), entries...)
	return r.allowedErr
}

type interactiveTestManager struct{ *layoutManager }

func (*interactiveTestManager) ConfigurationRevision(string) (uint64, error) { return 0, nil }

func (*interactiveTestManager) ApplySettings(_ string, _ uint64, update func(session.AgentSettings) error) error {
	return update(nil)
}

func TestInteractiveCommandPersistsFromEveryTab(t *testing.T) {
	for _, id := range []string{"main", "agent-1"} {
		t.Run(id, func(t *testing.T) {
			var output bytes.Buffer
			runner := &interactiveTestRunner{}
			recorder := &runtimePreferenceRecorder{}
			u := &UI{
				runner:      runner,
				manager:     &interactiveTestManager{&layoutManager{states: map[string]session.Status{id: session.StatusIdle}}},
				activeAgent: id, runtimePreferences: RuntimePreferenceWriters{Interactive: recorder},
				view: TerminalView{display: newHistoryWriter(&output)},
			}
			u.handleInteractiveCommand([]string{"/interactive", "on"})
			if !runner.enabled || recorder.interactiveCalls != 1 || !recorder.interactive {
				t.Fatalf("on runtime/persistence = %v, %+v", runner.enabled, recorder)
			}
			u.handleInteractiveCommand([]string{"/interactive", "off"})
			if runner.enabled || recorder.interactiveCalls != 2 || recorder.interactive {
				t.Fatalf("off runtime/persistence = %v, %+v", runner.enabled, recorder)
			}
			u.handleInteractiveCommand([]string{"/interactive"})
			u.handleInteractiveCommand([]string{"/interactive", "invalid"})
			if recorder.interactiveCalls != 2 || runner.enabled {
				t.Fatal("query or invalid command changed the interactive preference")
			}
			u.manager.(*interactiveTestManager).states[id] = session.StatusRunning
			u.handleInteractiveCommand([]string{"/interactive", "on"})
			if recorder.interactiveCalls != 2 || runner.enabled {
				t.Fatal("busy agent changed or persisted the interactive preference")
			}
		})
	}
}

func TestInteractiveCommandRetainsToggleWhenPersistenceFails(t *testing.T) {
	var output bytes.Buffer
	runner := &interactiveTestRunner{}
	recorder := &runtimePreferenceRecorder{interactiveErr: errors.New("disk full")}
	u := &UI{runner: runner, runtimePreferences: recorder.writers(), view: TerminalView{display: newHistoryWriter(&output)}}
	u.handleInteractiveCommand([]string{"/interactive", "on"})
	if !runner.enabled || recorder.interactiveCalls != 1 {
		t.Fatal("save failure reverted the interactive toggle")
	}
	if !strings.Contains(output.String(), "Warning: unable to persist interactive preference: disk full") {
		t.Fatalf("save failure was not reported: %q", output.String())
	}
}

type configurableModelRunner struct {
	configurableMaxStepsRunner
	models []string
	model  string
}

func (*configurableModelRunner) Run(context.Context, string) error { return nil }
func (r *configurableModelRunner) ListModels(context.Context) ([]string, error) {
	return append([]string(nil), r.models...), nil
}
func (r *configurableModelRunner) SetModel(model string) { r.model = model }

type preferenceAgentController struct{ AgentController }

func TestMatchingSlashCommands(t *testing.T) {
	tests := []struct {
		line string
		want []string
	}{
		{line: "", want: nil},
		{line: "/", want: []string{"/autoreview", "/agent", "/bash", "/clear", "/coffee", "/compact", "/diff", "/dirs", "/exit", "/export", "/help", "/history", "/interactive", "/maxsteps", "/memo", "/model", "/new", "/parallel", "/paste", "/plan", "/provider", "/resume", "/remote", "/sessions", "/skill", "/skillplan", "/quit", "/statusline", "/theme", "/todo", "/tool", "/usage", "/verbose"}},
		{line: "/d", want: []string{"/diff", "/dirs"}},
		{line: "/h", want: []string{"/help", "/history"}},
		{line: "/m", want: []string{"/maxsteps", "/memo", "/model"}},
		{line: "/me", want: []string{"/memo"}},
		{line: "/max", want: []string{"/maxsteps"}},
		{line: "/n", want: []string{"/new"}},
		{line: "/s", want: []string{"/sessions", "/skill", "/skillplan", "/statusline"}},
		{line: "/ski", want: []string{"/skill", "/skillplan"}},
		{line: "/skillp", want: []string{"/skillplan"}},
		{line: "/st", want: []string{"/statusline"}},
		{line: "/t", want: []string{"/theme", "/todo", "/tool"}},
		{line: "/th", want: []string{"/theme"}},
		{line: "/to", want: []string{"/todo", "/tool"}},
		{line: "/qu", want: []string{"/quit"}},
		{line: "/u", want: []string{"/usage"}},
		{line: "/us", want: []string{"/usage"}},
		{line: "/v", want: []string{"/verbose"}},
		{line: "/unknown", want: nil},
		{line: "/help now", want: nil},
	}
	for _, test := range tests {
		matches := matchingSlashCommands(test.line)
		got := make([]string, len(matches))
		for index, match := range matches {
			got[index] = match.name
		}
		if strings.Join(got, ",") != strings.Join(test.want, ",") {
			t.Errorf("matchingSlashCommands(%q) = %v, want %v", test.line, got, test.want)
		}
	}
}

func TestPrintCommandHelp(t *testing.T) {
	var output bytes.Buffer
	u := &UI{view: TerminalView{display: newHistoryWriter(&output), width: 100}}

	u.printCommandHelp([]string{"model"})
	if got := output.String(); !strings.Contains(got, "/model [<model> [thinking]]") || !strings.Contains(got, "Choose a model and optional thinking level") {
		t.Fatalf("model help = %q", got)
	}

	output.Reset()
	u.printCommandHelp([]string{"/PLAN"})
	if got := output.String(); !strings.Contains(got, "/plan [<request>]") {
		t.Fatalf("plan help = %q", got)
	}

	output.Reset()
	u.printCommandHelp([]string{"missing"})
	if got := output.String(); !strings.Contains(got, "Unknown command: missing") || !strings.Contains(got, "Use /help to list commands") {
		t.Fatalf("unknown command help = %q", got)
	}

	output.Reset()
	u.printCommandHelp([]string{"model", "extra"})
	if got := output.String(); !strings.Contains(got, "Usage: /help [command]") {
		t.Fatalf("help usage = %q", got)
	}
}

func TestUpdateMaxSteps(t *testing.T) {
	var output bytes.Buffer
	runner := &configurableMaxStepsRunner{maxSteps: 32}
	u := &UI{runner: runner, view: TerminalView{display: newHistoryWriter(&output)}}

	u.updateMaxSteps([]string{"/maxsteps"})
	if !strings.Contains(output.String(), "Max steps: 32") {
		t.Fatalf("query output = %q", output.String())
	}
	u.updateMaxSteps([]string{"/maxsteps", "64"})
	if runner.maxSteps != 64 || !strings.Contains(output.String(), "Max steps: 64") {
		t.Fatalf("updated max steps = %d, output = %q", runner.maxSteps, output.String())
	}
	output.Reset()
	u.updateMaxSteps([]string{"/maxsteps", "0"})
	if runner.maxSteps != 64 || !strings.Contains(output.String(), "Usage: /maxsteps <positive integer>") {
		t.Fatalf("invalid update = %d, output = %q", runner.maxSteps, output.String())
	}
}

func TestRuntimePreferencePersistenceFollowsSuccessfulRuntimeChanges(t *testing.T) {
	var output bytes.Buffer
	runner := &configurableModelRunner{
		configurableMaxStepsRunner: configurableMaxStepsRunner{maxSteps: 32},
		models:                     []string{"new-model"},
	}
	recorder := &runtimePreferenceRecorder{}
	u := &UI{
		runner:             runner,
		inputController:    InputController{input: newInterruptReader(strings.NewReader(""))},
		runtimePreferences: recorder.writers(),
		view:               TerminalView{display: newHistoryWriter(&output)},
	}

	u.setModelCommand(context.Background(), []string{"/model", "new-model"})
	if runner.model != "new-model" || recorder.modelCalls != 1 || recorder.model != "new-model" || recorder.thinking != "" {
		t.Fatalf("model runtime/persistence = (%q, %d, %q, %q)", runner.model, recorder.modelCalls, recorder.model, recorder.thinking)
	}
	u.updateMaxSteps([]string{"/maxsteps", "64"})
	if runner.maxSteps != 64 || recorder.stepsCalls != 1 || recorder.maxSteps != 64 {
		t.Fatalf("max steps runtime/persistence = (%d, %d, %d)", runner.maxSteps, recorder.stepsCalls, recorder.maxSteps)
	}

	recorder.modelErr = errors.New("disk full")
	recorder.maxStepsErr = errors.New("read-only")
	u.setModelCommand(context.Background(), []string{"/model", "new-model"})
	u.updateMaxSteps([]string{"/maxsteps", "96"})
	if runner.model != "new-model" || runner.maxSteps != 96 || !strings.Contains(output.String(), "Warning: unable to persist") {
		t.Fatalf("runtime changes were not retained after persistence failures: runner=%+v output=%q", runner, output.String())
	}
}

func TestInvalidRuntimeCommandsDoNotPersist(t *testing.T) {
	var output bytes.Buffer
	runner := &configurableMaxStepsRunner{maxSteps: 32}
	recorder := &runtimePreferenceRecorder{}
	u := &UI{runner: runner, runtimePreferences: recorder.writers(), view: TerminalView{display: newHistoryWriter(&output)}}

	u.updateMaxSteps([]string{"/maxsteps", "0"})
	u.updateMaxSteps([]string{"/maxsteps", "not-a-number"})
	if recorder.stepsCalls != 0 || runner.maxSteps != 32 {
		t.Fatalf("invalid max-steps command persisted or changed runtime: calls=%d max=%d", recorder.stepsCalls, runner.maxSteps)
	}
}

func TestRuntimePreferencesAreMainTabOnly(t *testing.T) {
	recorder := &runtimePreferenceRecorder{}
	u := &UI{
		manager:            &preferenceAgentController{},
		activeAgent:        "agent-1",
		runtimePreferences: recorder.writers(),
	}

	u.persistModelPreference("ollama", "child-model", "high")
	u.persistMaxStepsPreference(64)
	if recorder.modelCalls != 0 || recorder.stepsCalls != 0 {
		t.Fatalf("child tab persisted runtime preferences: %+v", recorder)
	}

	u.activeAgent = "main"
	u.persistModelPreference("ollama", "main-model", "low")
	u.persistMaxStepsPreference(32)
	if recorder.modelCalls != 1 || recorder.stepsCalls != 1 || recorder.provider != "ollama" || recorder.model != "main-model" || recorder.thinking != "low" || recorder.maxSteps != 32 {
		t.Fatalf("main tab persistence = %+v", recorder)
	}
}

func TestFormatRunDuration(t *testing.T) {
	for _, test := range []struct {
		duration time.Duration
		want     string
	}{
		{duration: 400 * time.Microsecond, want: "<1ms"},
		{duration: 1250 * time.Millisecond, want: "1s"},
		{duration: 42*time.Second + 800*time.Millisecond, want: "43s"},
		{duration: time.Minute + 2345*time.Millisecond, want: "1m2s"},
		{duration: time.Minute + 42*time.Second + 800*time.Millisecond, want: "1m43s"},
	} {
		if got := formatRunDuration(test.duration); got != test.want {
			t.Errorf("formatRunDuration(%s) = %q, want %q", test.duration, got, test.want)
		}
	}
}

func TestFormatCompletedMessage(t *testing.T) {
	completedAt := time.Date(2026, 9, 27, 10, 15, 0, 0, time.UTC)
	for _, test := range []struct {
		duration      time.Duration
		tokens        *int
		modelDuration time.Duration
		want          string
	}{
		{1250 * time.Millisecond, llm.IntPtr(103), 1250 * time.Millisecond, "Completed in 1s (09/27 10:15) · 82 tokens/s"},
		{10 * time.Second, llm.IntPtr(100), 2 * time.Second, "Completed in 10s (09/27 10:15) · 50 tokens/s"},
		{2 * time.Second, llm.IntPtr(7), 2 * time.Second, "Completed in 2s (09/27 10:15) · 3.5 tokens/s"},
		{2 * time.Second, llm.IntPtr(4), 2 * time.Second, "Completed in 2s (09/27 10:15) · 2 tokens/s"},
		{30 * time.Second, llm.IntPtr(1), 30 * time.Second, "Completed in 30s (09/27 10:15) · <0.1 tokens/s"},
		{500 * time.Millisecond, llm.IntPtr(0), 500 * time.Millisecond, "Completed in 500ms (09/27 10:15) · 0 tokens/s"},
		{time.Second, llm.IntPtr(1500), time.Second, "Completed in 1s (09/27 10:15) · 1.5K tokens/s"},
		{time.Second, llm.IntPtr(2_500_000), time.Second, "Completed in 1s (09/27 10:15) · 2.5M tokens/s"},
		{time.Second, nil, time.Second, "Completed in 1s (09/27 10:15)"},
		{time.Second, llm.IntPtr(103), 0, "Completed in 1s (09/27 10:15)"},
		{0, llm.IntPtr(103), 0, "Completed in <1ms (09/27 10:15)"},
	} {
		if got := formatCompletedMessage(test.duration, completedAt, test.tokens, test.modelDuration); got != test.want {
			t.Errorf("completion notice = %q, want %q", got, test.want)
		}
	}
}

func TestPrintSystemMessageHasBlankLinesAroundIt(t *testing.T) {
	var output bytes.Buffer
	u := UI{view: TerminalView{display: newHistoryWriter(&output)}}
	u.view.PrintSystemMessage("Completed in 1.25s")

	if got, want := output.String(), "\nCompleted in 1.25s\n\n"; got != want {
		t.Fatalf("system message output = %q, want %q", got, want)
	}
}

func TestFormatAgentErrorKeepsMaxStepsNoticeCalm(t *testing.T) {
	notice := maxStepsNoticePrefix + "5 model steps."
	if got := formatAgentError(notice); got != notice {
		t.Fatalf("max-steps message = %q, want %q", got, notice)
	}
	if got := formatAgentError("provider unavailable"); got != "error: provider unavailable" {
		t.Fatalf("provider error = %q", got)
	}
}

func TestExitMessageHighlightsResumeCommand(t *testing.T) {
	plain := exitMessage(false)
	if strings.Contains(plain, "\x1b[") || !strings.Contains(plain, "+-----------------------------------------------------------+") || !strings.Contains(plain, "type /resume to resume it") {
		t.Fatalf("plain exit message = %q", plain)
	}
	colored := exitMessage(true)
	if !strings.Contains(colored, cyan+"+") || !strings.Contains(colored, green+"Session saved!"+reset) || !strings.Contains(colored, bold+yellow+"/resume"+reset) {
		t.Fatalf("colored exit message = %q", colored)
	}
}

func TestPrintExitMessageWithoutSaveDoesNotPromiseResume(t *testing.T) {
	out, err := os.CreateTemp(t.TempDir(), "exit-message")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	u := UI{persistence: &sessionPersistence{Service: &session.Service{}}, view: TerminalView{out: out}}
	u.termView().PrintExitMessage()
	if _, err := out.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	message, err := io.ReadAll(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(message), "No new conversation to save.") || strings.Contains(string(message), "/resume") || strings.Contains(string(message), "Session saved!") {
		t.Fatalf("exit message = %q", message)
	}
}

func TestStartNewSessionResetsRunner(t *testing.T) {
	var output bytes.Buffer
	runner := &resettableRunner{}
	u := UI{
		runner: runner,
		view:   TerminalView{display: newHistoryWriter(&output), responseWriter: NewMarkdownWriter(&output, false, 80)},
	}

	u.startNewSession()

	if !runner.reset {
		t.Fatal("runner session was not reset")
	}
	if !strings.Contains(output.String(), "New session started; previous context cleared.") {
		t.Fatalf("output = %q, want reset confirmation", output.String())
	}
}

func widestBannerLine(banner []string) int {
	widest := 0
	for _, line := range banner {
		if width := visibleWidth(line); width > widest {
			widest = width
		}
	}
	return widest
}

func assertLowercaseBannerShape(t *testing.T, lines []string) {
	t.Helper()
	if len(lines) != 5 {
		t.Fatalf("banner lines = %d, want 5 (ascender, 3 x-height rows, descender)", len(lines))
	}
	// The banner is indented by one column from the left edge.
	minLeadingSpaces := -1
	for index, line := range lines {
		leading := len(line) - len(strings.TrimLeft(line, " "))
		if minLeadingSpaces < 0 || leading < minLeadingSpaces {
			minLeadingSpaces = leading
		}
		if leading < 1 {
			t.Fatalf("banner row %d = %q, want at least 1 leading space", index, line)
		}
	}
	if minLeadingSpaces != 1 {
		t.Fatalf("banner left indent = %d, want 1 column", minLeadingSpaces)
	}
	// The first row carries only d's ascending stem and the last row only
	// q's descending tail, so both are non-empty but mostly spaces.
	for _, index := range []int{0, len(lines) - 1} {
		line := lines[index]
		nonSpace := 0
		for _, character := range line {
			if character != ' ' {
				nonSpace++
			}
		}
		if nonSpace == 0 || nonSpace*2 >= len([]rune(line)) {
			t.Fatalf("banner row %d = %q, want non-empty but mostly spaces", index, line)
		}
	}
}

func TestHeaderLogoUsesASCIIBannerWithNarrowFallback(t *testing.T) {
	width := widestBannerLine(qcodeBanner)
	lines := headerLogo(width, false)
	if len(lines) != len(qcodeBanner) || len(lines) != 5 {
		t.Fatalf("ASCII logo lines = %d, want %d", len(lines), len(qcodeBanner))
	}
	assertLowercaseBannerShape(t, lines)
	wide := strings.Join(lines, "\n")
	if !strings.Contains(wide, "#") {
		t.Fatalf("wide logo = %q, want '#' block letters", wide)
	}
	for _, character := range wide {
		if character > 0x7f {
			t.Fatalf("banner contains non-ASCII character %q", character)
		}
	}
	if got := headerLogo(width-1, false); len(got) != 1 || got[0] != " qcode" {
		t.Fatalf("narrow logo = %v, want [ qcode] fallback", got)
	}
	if got := headerLogo(len("qcode"), false); len(got) != 1 || got[0] != "qcode" {
		t.Fatalf("ultra-narrow logo = %v, want [qcode] fallback", got)
	}
}

func TestHeaderLogoUsesFancyBannerWhenUnicodeEnabled(t *testing.T) {
	width := widestBannerLine(qcodeBannerFancy)
	lines := headerLogo(width, true)
	if len(lines) != len(qcodeBannerFancy) || len(lines) != 5 {
		t.Fatalf("fancy logo lines = %d, want %d", len(lines), len(qcodeBannerFancy))
	}
	assertLowercaseBannerShape(t, lines)
	// The fancy banner mirrors the ASCII layout cell-for-cell.
	for index, line := range lines {
		fancyCells := []rune(line)
		asciiCells := []rune(qcodeBanner[index])
		if len(fancyCells) != len(asciiCells) {
			t.Fatalf("fancy row %d has %d cells, ASCII row has %d", index, len(fancyCells), len(asciiCells))
		}
		for cell, character := range fancyCells {
			if (character == ' ') != (asciiCells[cell] == ' ') {
				t.Fatalf("fancy row %d cell %d = %q, ASCII row = %q: layouts must align", index, cell, character, asciiCells[cell])
			}
		}
	}
	wide := strings.Join(lines, "\n")
	if strings.Contains(wide, "#") {
		t.Fatalf("fancy logo should not use ASCII #: %q", wide)
	}
	hasNonASCII := false
	for _, character := range wide {
		if character > 0x7f {
			hasNonASCII = true
			break
		}
	}
	if !hasNonASCII {
		t.Fatalf("fancy logo should contain Unicode glyphs: %q", wide)
	}
	for _, line := range lines {
		if visibleWidth(line) > width {
			t.Fatalf("fancy line exceeds width: %q", line)
		}
	}
	if got := headerLogo(width-1, true); len(got) != 1 || got[0] != " qcode" {
		t.Fatalf("narrow fancy logo = %v, want fallback", got)
	}
	if got := headerLogo(width, true); len(got) != len(qcodeBannerFancy) {
		t.Fatalf("width %d should fit fancy logo, got %v", width, got)
	}
}

func TestGradientLineSkipsDarkestPaletteShades(t *testing.T) {
	previous := bannerColor
	bannerColor = []int{10, 20, 30, 40, 50, 60}
	t.Cleanup(func() { bannerColor = previous })

	got := gradientLine("##")
	if !strings.Contains(got, "\x1b[38;5;50m#") || !strings.Contains(got, "\x1b[38;5;60m#") {
		t.Fatalf("gradient = %q, want the two lightest shades", got)
	}
}

func TestBannerGradientAdaptsToTheme(t *testing.T) {
	palette, ok := qtheme.Lookup("dracula")
	if !ok {
		t.Fatal("dracula theme not found")
	}
	// A banner x-height row through the theme transform keeps a multi-step
	// gradient (now in the theme's prompt hue) instead of flattening.
	themed := qtheme.TransformANSI(gradientLine(qcodeBannerFancy[1]), palette)
	if strings.Contains(themed, "38;5;") || !strings.Contains(themed, "38;2;") {
		t.Fatalf("themed banner gradient = %q, want truecolor shades", themed)
	}
	distinct := map[string]bool{}
	for _, part := range strings.Split(themed, "38;2;")[1:] {
		if end := strings.IndexByte(part, 'm'); end > 0 {
			distinct[part[:end]] = true
		}
	}
	if len(distinct) < 2 {
		t.Fatalf("themed banner gradient flattened to %d distinct shades: %q", len(distinct), themed)
	}
	// The default theme leaves the teal 256-color gradient untouched.
	if got := qtheme.TransformANSI(gradientLine(qcodeBannerFancy[1]), qtheme.Default()); !strings.Contains(got, "38;5;31m") {
		t.Fatalf("default banner gradient = %q, want teal 256-color shades", got)
	}
}

func TestStatusBarPlainFallback(t *testing.T) {
	got := statusBar("ollama", "qwen", "~/code", 80, true, false)
	want := "Ollama [MODEL qwen] [WS ~/code]"
	if got != want {
		t.Fatalf("status bar = %q, want %q", got, want)
	}
}

func TestStatusBarSegmentOrder(t *testing.T) {
	got := statusBar("ollama", "qwen", "~/code", 120, true, false, "73% left", "I:1.2K O:340")
	want := "Ollama [MODEL qwen] [WS ~/code] [CTX 73% left] [TOK I:1.2K O:340]"
	if got != want {
		t.Fatalf("status bar = %q, want %q", got, want)
	}
}

func TestStatusBarShowsStepProgress(t *testing.T) {
	got := statusBar("ollama", "qwen", "~/code", 120, true, false, "73% left", "I:1.2K O:340", "2/32")
	want := "Ollama [MODEL qwen] [WS ~/code] [CTX 73% left] [STEP 2/32] [TOK I:1.2K O:340]"
	if got != want {
		t.Fatalf("status bar = %q, want %q", got, want)
	}
}

func TestNarrowStatusBarKeepsStepProgress(t *testing.T) {
	// When one line overflows, segments wrap to a second left-aligned line
	// instead of dropping: high priority first, overflow second.
	got := statusBar("ollama", "qwen", "/w", 60, true, false, "73% left", "I:1 O:2", "2/32")
	lines := strings.Split(got, "\n")
	if len(lines) != 2 {
		t.Fatalf("narrow status bar = %q, want two lines", got)
	}
	for _, line := range lines {
		if visibleWidth(line) > 60 {
			t.Fatalf("narrow status line = %q, width = %d", line, visibleWidth(line))
		}
		if strings.HasPrefix(line, " ") {
			t.Fatalf("narrow status line not left-aligned: %q", line)
		}
	}
	if !strings.Contains(lines[0], "[STEP 2/32]") || !strings.Contains(lines[1], "[TOK I:1 O:2]") {
		t.Fatalf("priority order wrong: %q", got)
	}
	// Extremely narrow with a long model name keeps the higher-priority
	// provider/model unit (truncated) and drops the lowest-priority totals.
	narrow := statusBar("openai", "a-very-long-model-name", "/workspace", 32, true, false, "73% left", "I:1.2K O:340", "2/32")
	if !strings.Contains(narrow, "OpenAI") || strings.Contains(narrow, "[TOK ") || visibleWidth(narrow) > 32 {
		t.Fatalf("narrow status bar = %q, width = %d", narrow, visibleWidth(narrow))
	}
}

func TestStatusBarUsesColoredSegments(t *testing.T) {
	got := statusBar("ollama", "qwen", "~/code", 80, true, true)
	for _, sequence := range []string{cyan, magenta, blue} {
		if !strings.Contains(got, sequence) {
			t.Fatalf("status bar %q does not contain color %q", got, sequence)
		}
	}
	if !strings.Contains(got, cyan+bold+"Ollama"+reset) {
		t.Fatalf("provider is not bold in status bar: %q", got)
	}
	for _, background := range []string{"\x1b[40m", "\x1b[41m", "\x1b[42m", "\x1b[43m", "\x1b[44m", "\x1b[45m", "\x1b[46m", "\x1b[47m"} {
		if strings.Contains(got, background) {
			t.Fatalf("status bar contains background color %q: %q", background, got)
		}
	}
	if !strings.HasSuffix(got, reset) {
		t.Fatalf("status bar does not restore terminal styling: %q", got)
	}
}

func TestWebStatusBarUsesReadableModelAndWorkspaceColors(t *testing.T) {
	got := statusBarWithRemoteColors("ollama", "qwen", "~/code", 80, true, true, false, webStatusModelColor, webStatusWorkspaceColor)
	for _, color := range []string{webStatusModelColor, webStatusWorkspaceColor} {
		if !strings.Contains(got, color) {
			t.Fatalf("web status bar %q does not contain color %q", got, color)
		}
	}
	if strings.Contains(got, magenta) || strings.Contains(got, blue) {
		t.Fatalf("web status bar still contains dark ANSI model/workspace colors: %q", got)
	}
}

func TestStatusBarShowsRemoteBadgeAtBeginning(t *testing.T) {
	plain := statusBarWithRemote("ollama", "qwen", "~/code", 80, true, false, true)
	if !strings.HasPrefix(plain, "[REMOTE] ") {
		t.Fatalf("plain remote status bar = %q", plain)
	}

	colored := statusBarWithRemote("ollama", "qwen", "~/code", 80, true, true, true)
	if !strings.HasPrefix(colored, "\x1b[1;30;42m REMOTE "+reset) {
		t.Fatalf("colored remote status bar = %q", colored)
	}
	if visibleWidth(colored) > 80 {
		t.Fatalf("colored remote status bar width = %d", visibleWidth(colored))
	}
}

func TestStatusBarFitsTerminalWidth(t *testing.T) {
	got := statusBar("openai", "a-very-long-model-name", "~/a/very/long/workspace/path", 24, true, true)
	if visibleWidth(got) > 24 {
		t.Fatalf("status bar width = %d, want at most 24: %q", visibleWidth(got), got)
	}
	if !strings.Contains(got, "…") {
		t.Fatalf("truncated status bar has no ellipsis: %q", got)
	}
}

func TestStatusBarPreservesWorkspaceAndTotalsAcrossRows(t *testing.T) {
	got := statusBar("ollama", "qwen", "~/src/company/projects/qcode", 72, true, false, "73% left", "I:1.2K O:340")
	for _, line := range strings.Split(got, "\n") {
		if visibleWidth(line) > 72 {
			t.Fatalf("status row exceeds 72 columns: %q", line)
		}
	}
	if !strings.Contains(got, "projects/qcode]") {
		t.Fatalf("status bar must retain both trailing folders: %q", got)
	}
	if !strings.Contains(got, "[TOK I:1.2K O:340]") {
		t.Fatalf("status bar = %q, workspace shortening displaced token totals", got)
	}
}

func TestStatusBarShowsFullWorkspacePathOnWideTerminals(t *testing.T) {
	got := statusBar("ollama", "qwen", "/home/user/src/company/projects/qcode", 120, true, false, "73% left", "I:1.2K O:340")
	if visibleWidth(got) > 120 {
		t.Fatalf("status bar width = %d, want at most 120: %q", visibleWidth(got), got)
	}
	if !strings.Contains(got, "[WS /home/user/src/company/projects/qcode]") {
		t.Fatalf("status bar = %q, want the full workspace path", got)
	}
}

func TestShortenWorkspacePathKeepsTrailingComponents(t *testing.T) {
	tests := []struct {
		path    string
		width   int
		unicode bool
		want    string
	}{
		{path: "~/src/company/projects/qcode", width: 18, unicode: true, want: "~/…/projects/qcode"},
		{path: "~/src/company/projects/qcode", width: 16, unicode: true, want: "~/…/projects/qc…"},
		{path: "~/src/company/projects/qcode", width: 14, unicode: true, want: "~/…/qcode"},
		{path: "/home/user/projects/qcode/", width: 17, unicode: true, want: "/…/projects/qcode"},
		{path: "/home/user/projects/qcode/", width: 16, unicode: true, want: "/…/projects/qco…"},
		{path: "/home/user/工作/專案", width: 12, unicode: true, want: "/…/工作/專案"},
		{path: "/home/user/projects/qcode", width: 19, unicode: false, want: "/.../projects/qcode"},
		{path: "a/b/projects/qcode", width: 16, unicode: true, want: "…/projects/qcode"},
		{path: "/qcode", width: 20, unicode: true, want: "/qcode"},
		{path: "/", width: 1, unicode: true, want: "/"},
		{path: "/parent/an-extremely-long-folder-name", width: 9, unicode: true, want: "/…/an-ex…"},
		{path: "/home/user/src/company/projects/qcode", width: 14, unicode: true, want: "/…/projects/q…"},
		{path: "/home/user/src/company/projects/qcode", width: 16, unicode: false, want: "/.../qcode"},
	}
	for _, test := range tests {
		if got := shortenWorkspacePath(test.path, test.width, test.unicode); got != test.want {
			t.Errorf("shortenWorkspacePath(%q, %d, %t) = %q, want %q", test.path, test.width, test.unicode, got, test.want)
		}
	}
}

func TestWorkspaceMinimumPath(t *testing.T) {
	tests := []struct {
		path    string
		unicode bool
		want    string
	}{
		{path: "~/workspace/company/projects/qcode", unicode: true, want: "~/…/projects/qcode"},
		{path: "~/workspace/company/projects/qcode", unicode: false, want: "~/.../projects/qcode"},
		{path: "/usr/local/xxx/yyy/zzz/uuu/vvv", unicode: true, want: "/…/uuu/vvv"},
		{path: "/usr/local/xxx/yyy/zzz/uuu/vvv", unicode: false, want: "/.../uuu/vvv"},
		{path: "/usr/local/xxx/yyy/", unicode: true, want: "/…/xxx/yyy"},
		{path: "a/b/c/d", unicode: true, want: "…/c/d"},
		{path: "a/b/c/d", unicode: false, want: ".../c/d"},
		{path: "~/code", unicode: true, want: "~/code"},
		{path: "~/workspace/qcode", unicode: true, want: "~/workspace/qcode"},
		{path: "/tmp", unicode: true, want: "/tmp"},
		{path: "/usr/local", unicode: true, want: "/usr/local"},
		{path: "/", unicode: true, want: "/"},
		{path: "~", unicode: true, want: "~"},
		{path: "", unicode: true, want: ""},
	}
	for _, test := range tests {
		got := workspaceMinimumPath(test.path, test.unicode)
		if got != test.want {
			t.Errorf("workspaceMinimumPath(%q, %t) = %q, want %q", test.path, test.unicode, got, test.want)
		}
		if again := workspaceMinimumPath(got, test.unicode); again != got {
			t.Errorf("workspaceMinimumPath not idempotent for %q: %q -> %q", test.path, got, again)
		}
	}
}

func TestTabBarShowsActiveAgentAndStatuses(t *testing.T) {
	summaries := []session.Summary{
		{ID: "main", Name: "main", Status: session.StatusIdle},
		{ID: "agent-1", Name: "review", Status: session.StatusRunning, QueueDepth: 2},
		{ID: "agent-2", Name: "tests", Status: session.StatusCompleted},
	}
	got := tabBar(summaries, "agent-1", nil, 80, false, false)
	if !strings.Contains(got, "[main -]") || !strings.Contains(got, "*[review > +2]") || !strings.Contains(got, "[tests +]") {
		t.Fatalf("tab bar = %q", got)
	}
	if visibleWidth(got) > 80 {
		t.Fatalf("tab bar width = %d", visibleWidth(got))
	}
	if !strings.HasSuffix(got, asciiFullTabSwitchHint) {
		t.Fatalf("tab bar hint = %q", got)
	}
}

func TestTabBarUsesCompactSwitchHintWhenNeeded(t *testing.T) {
	summaries := []session.Summary{
		{ID: "main", Name: "main", Status: session.StatusIdle},
		{ID: "agent-1", Name: "review", Status: session.StatusRunning},
		{ID: "agent-2", Name: "tests", Status: session.StatusCompleted},
	}
	got := tabBar(summaries, "agent-1", nil, 60, true, false)
	if !strings.HasSuffix(got, compactTabSwitchHint) {
		t.Fatalf("compact tab hint = %q", got)
	}
	if visibleWidth(got) != 60 {
		t.Fatalf("compact tab bar width = %d", visibleWidth(got))
	}
}

func TestTabBarKeepsActiveAgentOnNarrowScreen(t *testing.T) {
	summaries := []session.Summary{
		{ID: "main", Name: "main", Status: session.StatusIdle},
		{ID: "agent-1", Name: "first-long-agent", Status: session.StatusCompleted},
		{ID: "agent-2", Name: "active", Status: session.StatusRunning},
		{ID: "agent-3", Name: "third-long-agent", Status: session.StatusFailed},
	}
	got := tabBar(summaries, "agent-2", nil, 24, false, false)
	if !strings.Contains(got, "m") || !strings.Contains(got, "active") || !strings.Contains(got, ">") || visibleWidth(got) > 24 {
		t.Fatalf("narrow tab bar = %q (width %d)", got, visibleWidth(got))
	}
	if strings.Contains(got, "Switch") {
		t.Fatalf("narrow tab bar unexpectedly contains hint = %q", got)
	}
}

func TestTabBarWindowsManyAgentsAroundActive(t *testing.T) {
	summaries := []session.Summary{{ID: "main", Name: "main", Status: session.StatusIdle}}
	for i := 1; i < 20; i++ {
		summaries = append(summaries, session.Summary{
			ID: fmt.Sprintf("agent-%d", i), Name: fmt.Sprintf("worker-%02d", i), Status: session.StatusIdle,
		})
	}

	got := tabBar(summaries, "agent-10", nil, 72, false, false)
	for _, want := range []string{"[main -]", "*[worker-10 -]", "<", ">"} {
		if !strings.Contains(got, want) {
			t.Fatalf("windowed tab bar lacks %q: %q", want, got)
		}
	}
	if strings.Contains(got, "[worker-01") || strings.Contains(got, "[worker-19") {
		t.Fatalf("windowed tab bar included distant agents: %q", got)
	}
	if visibleWidth(got) > 72 {
		t.Fatalf("windowed tab bar width = %d: %q", visibleWidth(got), got)
	}

	late := tabBar(summaries, "agent-19", nil, 72, true, false)
	if !strings.Contains(late, "*[worker-19 ○]") || !strings.Contains(late, "‹") || strings.Contains(late, "›") {
		t.Fatalf("late tab window did not follow active agent: %q", late)
	}
}

func TestAgentDisplayIsolatesBackgroundOutput(t *testing.T) {
	var terminalOutput bytes.Buffer
	terminal := term.NewTerminal(readWriter{Reader: strings.NewReader(""), Writer: &terminalOutput}, "> ")
	u := &UI{inputController: InputController{terminal: terminal}, activeAgent: "main"}
	mainHistory := newHistoryWriter(io.Discard)
	workerHistory := newHistoryWriter(io.Discard)
	mainDisplay := &agentDisplay{ui: u, id: "main", history: mainHistory}
	workerDisplay := &agentDisplay{ui: u, id: "agent-1", history: workerHistory}
	_, _ = workerDisplay.Write([]byte("background\n"))
	_, _ = mainDisplay.Write([]byte("foreground\n"))
	if strings.Contains(terminalOutput.String(), "background") || !strings.Contains(terminalOutput.String(), "foreground") {
		t.Fatalf("terminal output = %q", terminalOutput.String())
	}
	if got := strings.Join(workerHistory.Lines(), "\n"); !strings.Contains(got, "background") {
		t.Fatalf("worker history = %q", got)
	}
}

type queuedSubmissionManager struct {
	AgentController
	prompt string
}

func (m *queuedSubmissionManager) Submit(_ string, prompt string) (session.Submission, error) {
	m.prompt = prompt
	return session.Submission{RequestID: "request-2", TargetID: "main", QueuePosition: 2}, nil
}

func (*queuedSubmissionManager) Summary(string) (session.Summary, error) {
	return session.Summary{ID: "main", Status: session.StatusRunning, QueueDepth: 2}, nil
}

func TestRunActiveTaskDoesNotPrintQueuedPosition(t *testing.T) {
	manager := &queuedSubmissionManager{}
	history := newHistoryWriter(io.Discard)
	u := &UI{
		manager: manager, activeAgent: "main",
		inputController: InputController{input: newInterruptReader(nil)},
		view:            TerminalView{display: history},
	}
	if err := u.runActiveTask(context.Background(), "second prompt"); err != nil {
		t.Fatal(err)
	}
	if manager.prompt != "second prompt" || strings.Contains(strings.Join(history.Lines(), "\n"), "Queued #") {
		t.Fatalf("prompt = %q, history = %q", manager.prompt, history.Lines())
	}
}

func TestSlashCommandMenuReplacesPreviousRows(t *testing.T) {
	var output bytes.Buffer
	menu := slashCommandMenu{out: &output}
	menu.update(matchingSlashCommands("/"))
	output.Reset()
	menu.update(matchingSlashCommands("/h"))

	got := output.String()
	if strings.Count(got, "\x1b[1A\r\x1b[2K") != len(slashCommands) {
		t.Fatalf("menu did not clear all previous rows: %q", got)
	}
	if !strings.Contains(got, "/help    List commands or explain one command") || strings.Contains(got, "/clear") {
		t.Fatalf("menu did not render filtered command: %q", got)
	}
}

func TestSlashCommandMenuDismissesSubmittedMenu(t *testing.T) {
	var menuOutput, terminalOutput bytes.Buffer
	menu := slashCommandMenu{out: &menuOutput, visible: 2}
	menu.dismiss(&terminalOutput)
	if got := terminalOutput.String(); got != "\x1b[3A\r\x1b[2M\x1b[1B\r" {
		t.Fatalf("dismiss output = %q", got)
	}
	if menu.visible != 0 {
		t.Fatalf("visible = %d", menu.visible)
	}
}

func TestSlashCommandCompletion(t *testing.T) {
	var output bytes.Buffer
	u := UI{view: TerminalView{commandMenu: slashCommandMenu{out: &output}}}

	line, pos, ok := u.inputCtrl().CompleteSlashCommand("/", 1, 'h')
	if !ok || line != "/h" || pos != 2 {
		t.Fatalf("typed completion = %q, %d, %v", line, pos, ok)
	}
	line, pos, ok = u.inputCtrl().CompleteSlashCommand(line, pos, '\t')
	if !ok || line != "/help" || pos != len("/help") {
		t.Fatalf("tab completion = %q, %d, %v", line, pos, ok)
	}
}

func TestMatchingSlashSubcommands(t *testing.T) {
	hintNames := func(hints []slashSubcommandHint) []string {
		got := make([]string, len(hints))
		for i, hint := range hints {
			got[i] = hint.name
		}
		return got
	}
	join := func(names []string) string { return strings.Join(names, ",") }

	hints, parent, ok := matchingSlashSubcommands("/agent")
	if !ok || parent.name != "/agent" {
		t.Fatalf("/agent parent = %q, ok=%v", parent.name, ok)
	}
	if got, want := join(hintNames(hints)), "new,list,switch,rename,cancel,close,allow-models"; got != want {
		t.Fatalf("/agent hints = %q, want %q", got, want)
	}

	hints, parent, ok = matchingSlashSubcommands("/agent ")
	if !ok || parent.name != "/agent" || len(hints) != 7 {
		t.Fatalf("/agent blank hints = %v, parent=%q, ok=%v", hintNames(hints), parent.name, ok)
	}

	hints, _, ok = matchingSlashSubcommands("/agent n")
	if !ok || join(hintNames(hints)) != "new" {
		t.Fatalf("/agent n hints = %v, ok=%v", hintNames(hints), ok)
	}

	hints, _, ok = matchingSlashSubcommands("/agent N")
	if !ok || join(hintNames(hints)) != "new" {
		t.Fatalf("/agent N hints = %v, ok=%v", hintNames(hints), ok)
	}

	for _, line := range []string{"/plan ", "/plan s", "/skillplan ", "/skillplan c"} {
		if hints, _, ok := matchingSlashSubcommands(line); ok || len(hints) > 0 {
			t.Fatalf("%q offered subcommands: %v", line, hints)
		}
	}

	hints, _, ok = matchingSlashSubcommands("/compact")
	if !ok || join(hintNames(hints)) != "show" {
		t.Fatalf("/compact hints = %v, ok=%v", hintNames(hints), ok)
	}

	hints, _, ok = matchingSlashSubcommands("/export ")
	if !ok || join(hintNames(hints)) != "pretty,raw,debug" {
		t.Fatalf("/export hints = %v, ok=%v", hintNames(hints), ok)
	}

	hints, _, ok = matchingSlashSubcommands("/interactive o")
	if !ok || join(hintNames(hints)) != "on,off" {
		t.Fatalf("/interactive o = %v, ok=%v", hintNames(hints), ok)
	}

	hints, _, ok = matchingSlashSubcommands("/interactive of")
	if !ok || join(hintNames(hints)) != "off" {
		t.Fatalf("/interactive of = %v, ok=%v", hintNames(hints), ok)
	}

	if _, _, ok = matchingSlashSubcommands("/agent new foo"); ok {
		t.Fatalf("/agent new foo should passthrough deeper args")
	}
	if _, _, ok = matchingSlashSubcommands("/agent new "); ok {
		t.Fatalf("/agent new with trailing space should passthrough")
	}
	if _, _, ok = matchingSlashSubcommands("/clear"); ok {
		t.Fatalf("/clear has no arguments and should not match subcommands")
	}
	if _, _, ok = matchingSlashSubcommands("/"); ok {
		t.Fatalf("/ alone should not match subcommands")
	}
	if _, _, ok = matchingSlashSubcommands("/unknown"); ok {
		t.Fatalf("/unknown should not match subcommands")
	}
	if _, _, ok = matchingSlashSubcommands("/s"); ok {
		t.Fatalf("/s matches multiple commands and should not match subcommands")
	}
	if _, _, ok = matchingSlashSubcommands("/a"); ok {
		t.Fatalf("/a matches /agent and /autoreview and should not match subcommands")
	}
	hints, parent, ok = matchingSlashSubcommands("/ag")
	if !ok || parent.name != "/agent" || len(hints) != 7 {
		t.Fatalf("/ag prefix-unique = %v, parent=%q, ok=%v", hintNames(hints), parent.name, ok)
	}
	hints, parent, ok = matchingSlashSubcommands("/autoreview")
	if !ok || parent.name != "/autoreview" || join(hintNames(hints)) != "on,off,runs" {
		t.Fatalf("/autoreview hints = %v, parent=%q, ok=%v", hintNames(hints), parent.name, ok)
	}
	hints, _, ok = matchingSlashSubcommands("/autoreview o")
	if !ok || join(hintNames(hints)) != "on,off" {
		t.Fatalf("/autoreview o = %v, ok=%v", hintNames(hints), ok)
	}
}

func TestSlashSubcommandMenuRendering(t *testing.T) {
	var output bytes.Buffer
	menu := slashCommandMenu{out: &output}
	hints, parent, ok := matchingSlashSubcommands("/agent n")
	if !ok {
		t.Fatal("matchingSlashSubcommands(/agent n) failed")
	}
	menu.updateSubcommands(parent, hints)
	got := output.String()
	if !strings.Contains(got, "/agent") || !strings.Contains(got, "new") {
		t.Fatalf("subcommand menu = %q, want parent and hint", got)
	}
	if !strings.Contains(got, "    new") {
		t.Fatalf("subcommand row lacks distinct indent: %q", got)
	}
	if menu.visible != 2 {
		t.Fatalf("visible = %d, want parent plus one hint", menu.visible)
	}

	output.Reset()
	parentAgent, _ := findSlashCommand("/agent")
	allHints := slashSubcommandHints(parentAgent)
	menu.updateSubcommands(parentAgent, allHints)
	got = output.String()
	for _, want := range []string{"new", "list", "switch", "rename", "cancel", "close", "allow-models"} {
		if !strings.Contains(got, want) {
			t.Fatalf("full agent menu lacks %q: %q", want, got)
		}
	}

	var lineOutput bytes.Buffer
	lineMenu := slashCommandMenu{out: &lineOutput}
	lineMenu.updateForLine("/compact s")
	if got := lineOutput.String(); !strings.Contains(got, "/compact") || !strings.Contains(got, "show") || strings.Contains(got, "off") {
		t.Fatalf("updateForLine(/compact s) = %q, want parent plus filtered show", got)
	}
}

func TestSlashSuggestionsPanel(t *testing.T) {
	suggestions := slashSuggestions("/agent n")
	if len(suggestions) != 2 || suggestions[0].name != "/agent" || suggestions[0].subcommand {
		t.Fatalf("/agent n suggestions = %+v", suggestions)
	}
	if suggestions[1].name != "new" || !suggestions[1].subcommand {
		t.Fatalf("/agent n hint row = %+v", suggestions)
	}

	suggestions = slashSuggestions("/s")
	if len(suggestions) != 4 {
		t.Fatalf("/s suggestions = %+v, want 4 command rows", suggestions)
	}
	for _, suggestion := range suggestions {
		if suggestion.subcommand {
			t.Fatalf("/s should not include subcommands: %+v", suggestions)
		}
	}

	suggestions = slashSuggestions("/agent new foo")
	if len(suggestions) != 0 {
		t.Fatalf("deeper args should hide suggestions: %+v", suggestions)
	}

	suggestions = slashSuggestions("/plan ")
	if len(suggestions) != 0 {
		t.Fatalf("/plan blank suggestions = %+v", suggestions)
	}
}

func TestSlashTabCompletionSubcommand(t *testing.T) {
	var output bytes.Buffer
	u := UI{view: TerminalView{commandMenu: slashCommandMenu{out: &output}}}

	line, pos, ok := u.inputCtrl().CompleteSlashCommand("/agent n", len("/agent n"), '\t')
	if !ok || line != "/agent new " || pos != len("/agent new ") {
		t.Fatalf("/agent n tab = %q, %d, %v", line, pos, ok)
	}

	output.Reset()
	u = UI{view: TerminalView{commandMenu: slashCommandMenu{out: &output}}}
	line, pos, ok = u.inputCtrl().CompleteSlashCommand("/compact s", len("/compact s"), '\t')
	if !ok || line != "/compact show " || pos != len("/compact show ") {
		t.Fatalf("/compact s tab = %q, %d, %v", line, pos, ok)
	}

	output.Reset()
	u = UI{view: TerminalView{commandMenu: slashCommandMenu{out: &output}}}
	line, pos, ok = u.inputCtrl().CompleteSlashCommand("/agent", len("/agent"), '\t')
	if !ok || line != "/agent " {
		t.Fatalf("/agent tab = %q, %d, %v", line, pos, ok)
	}
	if got := output.String(); !strings.Contains(got, "/agent") || !strings.Contains(got, "new") {
		t.Fatalf("/agent tab menu = %q, want subcommands", got)
	}

	output.Reset()
	u = UI{view: TerminalView{commandMenu: slashCommandMenu{out: &output}}}
	line, pos, ok = u.inputCtrl().CompleteSlashCommand("/agent ", len("/agent "), '\t')
	if !ok || line != "/agent new " {
		t.Fatalf("/agent blank tab = %q, %d, %v", line, pos, ok)
	}

	output.Reset()
	u = UI{view: TerminalView{commandMenu: slashCommandMenu{out: &output}}}
	line, pos, ok = u.inputCtrl().CompleteSlashCommand("/s", len("/s"), '\t')
	if !ok || line != "/sessions" {
		t.Fatalf("/s tab should complete first command = %q, %d, %v", line, pos, ok)
	}

	output.Reset()
	u = UI{view: TerminalView{commandMenu: slashCommandMenu{out: &output}}}
	typed, typedPos, ok := u.inputCtrl().CompleteSlashCommand("/agent", len("/agent"), ' ')
	if !ok || typed != "/agent " {
		t.Fatalf("typing space = %q, %d, %v", typed, typedPos, ok)
	}
	if got := output.String(); !strings.Contains(got, "new") {
		t.Fatalf("typing space menu = %q, want subcommands", got)
	}

	output.Reset()
	u = UI{view: TerminalView{commandMenu: slashCommandMenu{out: &output}}}
	_, _, ok = u.inputCtrl().CompleteSlashCommand("/agent new foo", len("/agent new foo"), '\t')
	if ok {
		t.Fatalf("deeper args tab should not complete")
	}
}

func TestSlashCommandMenuCountsWrappedRows(t *testing.T) {
	var output bytes.Buffer
	menu := slashCommandMenu{out: &output, width: 24}
	menu.update([]slashCommand{{name: "/verbose", description: "Toggle detailed action traces"}})
	if menu.visible != 4 {
		t.Fatalf("visible rows = %d; output = %q", menu.visible, output.String())
	}
	for _, line := range strings.Split(strings.TrimSuffix(output.String(), "\n"), "\n") {
		if visibleWidth(line) > menu.width {
			t.Fatalf("line width = %d: %q", visibleWidth(line), line)
		}
	}
}

func TestShortenWorkspacePathPreservesStructureWhenClippingName(t *testing.T) {
	const path = "~/workspace/this-folder-is-very-very-long"
	for _, test := range []struct {
		path    string
		width   int
		unicode bool
		want    string
	}{
		{path, 25, true, "~/workspace/this-folder-…"},
		{path, 18, true, "~/workspace/this-…"},
		{path, 13, true, "~/…/this-fol…"},
		{path, 16, false, "~/workspace/t..."},
		{path, 15, false, "~/.../this-f..."},
		{"~/company/source/workspace/this-folder-is-very-very-long", 27, true, "~/…/workspace/this-folder-…"},
		{"~/工作/這個資料夾名稱非常長", 15, true, "~/工作/這個資…"},
		{"~/directly-under-home-with-a-long-name", 15, true, "~/directly-und…"},
	} {
		got := shortenWorkspacePath(test.path, test.width, test.unicode)
		if got != test.want || visibleWidth(got) > test.width {
			t.Errorf("shortenWorkspacePath(%q, %d, %t) = %q, want %q", test.path, test.width, test.unicode, got, test.want)
		}
	}
	for _, unicode := range []bool{true, false} {
		for width := 1; width <= 50; width++ {
			got := shortenWorkspacePath(path, width, unicode)
			if visibleWidth(got) > width || strings.HasPrefix(got, "~/this-folder") {
				t.Fatalf("misleading or oversized workspace at width %d: %q", width, got)
			}
		}
	}
}

type parallelRecorder struct{ saved []int }

func (r *parallelRecorder) PersistParallel(n int) error {
	r.saved = append(r.saved, n)
	return nil
}

func TestParallelCommand(t *testing.T) {
	var output bytes.Buffer
	u := &UI{view: TerminalView{display: newHistoryWriter(&output)}}
	writer := &parallelRecorder{}
	u.SetRuntimePreferenceWriters(RuntimePreferenceWriters{Parallel: writer})
	cmd, ok := findSlashCommand("/parallel")
	if !ok {
		t.Fatal("missing /parallel")
	}
	for _, tc := range []struct{ line, want string }{
		{"/parallel", "batch: 4"}, {"/parallel 8", "batch: 8"}, {"/parallel 0", "Usage:"},
		{"/parallel -1", "Usage:"}, {"/parallel abc", "Usage:"}, {"/parallel 3 4", "Usage:"}, {"/parallel", "batch: 8"},
	} {
		output.Reset()
		cmd.run(u, context.Background(), commandInvocation{fields: strings.Fields(tc.line)})
		if !strings.Contains(output.String(), tc.want) {
			t.Fatalf("%s: got %q, want %q", tc.line, output.String(), tc.want)
		}
	}
	if len(writer.saved) != 1 || writer.saved[0] != 8 {
		t.Fatalf("saved %v", writer.saved)
	}
}
