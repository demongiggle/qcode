package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"

	"qcode/internal/lineedit"
	"qcode/internal/llm"
	"qcode/internal/redaction"

	"qcode/internal/prompt"
	"qcode/internal/question"
	"qcode/internal/session"
	"qcode/internal/settings"
	"qcode/internal/skills"
	qtheme "qcode/internal/theme"
	"qcode/internal/transcript"
)

const (
	reset       = "\x1b[0m"
	bold        = "\x1b[1m"
	dim         = "\x1b[2m"
	cyan        = "\x1b[36m"
	green       = "\x1b[32m"
	red         = "\x1b[31m"
	yellow      = "\x1b[33m"
	brightWhite = "\x1b[97m"
)

const inputPrompt = cyan + bold + "> " + reset
const planInputPrompt = cyan + bold + "(Plan)> " + reset
const skillPlanInputPrompt = cyan + bold + "(Skill plan)> " + reset

const maxStepsNoticePrefix = "Reached the maximum of "

// qcodeBanner is the compact lowercase ASCII banner shown at launch:
// 5 rows (d ascender, 3 x-height rows, q descender) in '#' block letters.
var qcodeBanner = []string{
	`                     ##`,
	` ####  ####  ###   ####  ###`,
	`#  ## #     #   # #  ## #####`,
	` ####  ####  ###   ####  ###`,
	`   ##`,
}

// qcodeBannerFancy is the Unicode banner used when Unicode is enabled
// (QCODE_ASCII=0 or a UTF-8 locale). It mirrors qcodeBanner cell-for-cell
// in the same lowercase 5-row layout, using solid block glyphs (█) for
// the bowls and stems and half-blocks (▀, ▄) for e's top and bottom
// curves so its horizontal bar stays distinct from the curves.
var qcodeBannerFancy = []string{
	`                     ██`,
	` ████  ████  ███   ████  ▀▀▀`,
	`█  ██ █     █   █ █  ██ █████`,
	` ████  ████  ███   ████  ▄▄▄`,
	`   ██`,
}

// bannerColor is the fixed teal palette for the banner gradient, matching
// the teal q in the README logo. It is deliberately not randomised so the
// launch header looks identical on every start. Under a non-default theme
// the visible shades (bannerColor[bannerGradientStart:]) are remapped to
// a gradient in that theme's prompt hue by theme.TransformANSI; keep the
// shade list in internal/theme/theme.go (bannerGradientCodes) in sync.
var bannerColor = []int{23, 24, 25, 26, 31, 37, 43, 49, 50, 51}

// bannerGradientStart skips the darkest shades so the banner stays readable on
// terminals with dim palettes or low-quality displays.
const bannerGradientStart = 4

type Runner interface {
	Run(context.Context, string) error
}

type verboseRunner interface {
	SetVerbose(bool)
}

type modelRunner interface {
	ListModels(context.Context) ([]string, error)
}

type thinkingRunner interface {
	ThinkingCapability() llm.ThinkingCapability
	ThinkingCapabilityFor(string) llm.ThinkingCapability
	ThinkingLevel() string
}

type contextRunner interface {
	ContextRemaining() (int, bool, bool)
	RefreshContext(context.Context)
}

type maxStepsController interface {
	MaxSteps() int
	SetMaxSteps(int)
}

type planController interface {
	PlanMode() bool
	SetPlanMode(bool)
	LatestPlanText() (string, bool)
	ClearLatestPlan()
}

type planExecutionController interface {
	StartPlanImplementation(id string, expectedRevision uint64, prompt string) (session.Submission, error)
}

type interactiveController interface {
	InteractiveMode() bool
	InteractiveAvailable() bool
	SetInteractiveMode(bool)
}

type skillPlanController interface {
	SkillPlanMode() bool
	SetSkillPlanMode(bool)
	LatestSkillDraftParts() (name, location, content string, ok bool)
	LatestSkillDraftText() (string, bool)
	ClearLatestSkillDraft()
}

type stepRunner interface {
	StepProgress() (int, int)
}

type selectedSkillsRunner interface {
	SelectedSkills() []prompt.SkillSummary
}

type skillCatalogLoader func() ([]prompt.SkillSummary, error)

type skillBodyLoader func([]string) (map[string]string, error)

// skillChangeFunc updates both the tool selection (all names) and the
// always-load subset. It replaces the legacy func([]string) handler so
// lazy and always modes stay in sync between tools and the agent.
type skillChangeFunc func(names []string, always []string)

type toolRunner interface {
	ToggleTool(name string, enabled bool)
	ToolEnabled(name string) bool
	ToolNames() []string
}

type readWriter struct {
	io.Reader
	io.Writer
}

type historyDisplay interface {
	io.Writer
	AddLine(string)
	Clear()
	Lines() []string
	Snapshot() historySnapshot
	ExportSnapshot() historyExportSnapshot
}

// AgentController is the agent runtime used by the terminal UI.
type AgentController interface {
	Events() <-chan session.Event
	List() []session.Summary
	Summary(string) (session.Summary, error)
	Runner(string) (any, bool)
	Create(string) (session.Summary, error)
	Start(string, string) error
	Submit(string, string) (session.Submission, error)
	SubmitCompact(string) (session.Submission, error)
	Rename(string, string) error
	Cancel(string) error
	Close(string) error
	Reset(string) error
	SetWaitingForApproval(string, bool)
	Shutdown()
}

type providerCatalog struct {
	names     []string
	kinds     map[string]string
	factory   ProviderFactory
	available ProviderAvailability
	models    map[string]string
	thinking  map[string]string
}

type skillCatalog struct {
	items         []prompt.SkillSummary
	locations     []string
	catalogLoader skillCatalogLoader
	bodyLoader    skillBodyLoader
	onSkills      skillChangeFunc
}

type startupConfig struct {
	mu        sync.Mutex
	notice    string
	warnings  []string
	shown     bool
	choice    bool
	sessionID string
}

type eventCursors struct {
	consultation uint64
	delegation   uint64
	steering     uint64 // Guarded by view.mu; persisted with the transcript.
}

type remoteMirror struct {
	service              RemoteService
	login                *RemoteLogin
	qr                   []string
	qrFile               string
	loginTimer           *time.Timer
	menuMu               sync.Mutex
	menuActive           bool
	menuWake             bool
	presentationMu       sync.Mutex
	presentationSubs     map[uint64]chan struct{}
	nextPresentationSub  uint64
	presentationSequence uint64
}

type UI struct {
	settingsChangeMu   sync.Mutex
	view               TerminalView
	inputController    InputController
	autoreview         AutoreviewController
	providers          providerCatalog
	skills             skillCatalog
	remote             remoteMirror
	startup            startupConfig
	cursors            eventCursors
	runner             Runner
	manager            AgentController
	activeAgent        string
	views              map[string]*agentView
	provider           string
	model              string
	root               string
	verbose            bool
	agentEventsDone    chan struct{}
	uiEvents           chan struct{}
	Parallel           settings.Parallelism
	runtimePreferences RuntimePreferenceWriters
	memoStore          memoStore
	persistence        *sessionPersistence
	sessionCatalog     *session.Catalog
	// sessionSwitch, when set by /sessions, asks the process to rebuild the
	// UI in another workspace instead of exiting.
	sessionSwitch *SavedSessionSelection
}

// SetSkillCatalog configures the optional /skill selector.
func (u *UI) SetSkillCatalog(skills []prompt.SkillSummary, onChange skillChangeFunc) {
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	u.skills.items = append([]prompt.SkillSummary(nil), skills...)
	u.skills.onSkills = onChange
}

// SetSkillLocations configures the directories shown by /skill before its
// selector. Missing directories are intentionally retained in this list.
func (u *UI) SetSkillLocations(locations []string) {
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	u.skills.locations = append([]string(nil), locations...)
}

// SetSkillCatalogLoader defers skill discovery until /skill needs the catalog.
// The loader may refresh the catalog on each command invocation.
func (u *UI) SetSkillCatalogLoader(loader skillCatalogLoader) {
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	u.skills.catalogLoader = loader
}

// SetSkillBodyLoader provides full SKILL.md bodies for always-load skills.
// It is consulted when the user promotes a skill to always-load.
func (u *UI) SetSkillBodyLoader(loader skillBodyLoader) {
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	u.skills.bodyLoader = loader
}

func (u *UI) ensureSkillCatalog() bool {
	u.view.mu.Lock()
	loader := u.skills.catalogLoader
	onSkills := u.skills.onSkills
	u.view.mu.Unlock()
	if loader == nil {
		return true
	}
	summaries, err := loader()
	if err != nil {
		u.view.PrintSystemMessage(yellow + "Cannot discover skills: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
		return false
	}
	u.SetSkillCatalog(summaries, onSkills)
	return true
}

func New(in, out *os.File, runner Runner, provider, model, root string) *UI {
	return newUI(in, out, newInterruptReader(in), runner, provider, model, root)
}

func newUI(in, out *os.File, input *interruptReader, runner Runner, provider, model, root string) *UI {
	rw := readWriter{Reader: input, Writer: out}
	t := lineedit.NewTerminal(rw, inputPrompt)
	width, height := terminalSize(out)
	unicodeEnabled := UnicodeEnabled()
	t.SetSize(width, height)
	display := &agentDisplay{history: newHistoryWriter(io.Discard)}
	responseWriter := NewMarkdownWriter(display, ColorEnabled(out), width)
	responseWriter.SetUnicode(unicodeEnabled)
	responseWriter.EnableDiffs()
	u := &UI{
		view: TerminalView{
			out:            out,
			width:          width,
			height:         height,
			unicode:        unicodeEnabled,
			display:        display,
			responseWriter: responseWriter,
			commandMenu:    slashCommandMenu{out: t, color: ColorEnabled(out), width: width},
			themePalette:   qtheme.Default(),
		},
		inputController: InputController{
			in:                   in,
			terminal:             t,
			input:                input,
			drafts:               make(map[string]string),
			deferredInteractions: make(map[string]bool),
			approvals:            make(map[string][]*approvalRequest),
		},
		providers: providerCatalog{
			models:   map[string]string{provider: model},
			thinking: make(map[string]string),
		},
		remote: remoteMirror{
			presentationSubs: make(map[uint64]chan struct{}),
		},
		runner:   runner,
		provider: provider,
		model:    model,
		root:     root,
		views:    make(map[string]*agentView),
		uiEvents: make(chan struct{}, 1),
	}
	u.view.SetHost(uiTerminalViewHost{u})
	u.autoreview.SetHost(uiAutoreviewHost{u})
	u.inputController.SetHost(uiInputHost{u})
	display.history.onChange = u.signalPresentation
	display.ui = u
	u.inputController.InstallHooks()
	u.SetRunner(runner)
	return u
}

func (u *UI) Writer() io.Writer { return u.view.Display() }

func (u *UI) ResponseWriter() io.Writer { return u.view.ResponseWriter() }

// ApproveDirectory implements the interactive callback used by sandboxed file
// tools and request_directory_access.
func (u *UI) ApproveDirectory(ctx context.Context, requested, proposed string) (string, bool, error) {
	return u.inputCtrl().ApproveDirectory(ctx, requested, proposed)
}

// AgentDirectoryApprover suspends background approval requests until their tab
// is active, keeping all terminal reads on the UI goroutine.
func (u *UI) AgentDirectoryApprover(id string) func(context.Context, string, string) (string, bool, error) {
	return u.inputCtrl().AgentDirectoryApprover(id)
}

// AgentQuestioner returns the UI bridge for agent questions.
func (u *UI) AgentQuestioner(id string) question.Questioner {
	return u.inputCtrl().AgentQuestioner(id)
}

func exitMessage(color bool) string {
	const width = 57
	const title = "Session saved!"
	const hint = "Next time in this folder, type /resume to resume it."
	border := "+" + strings.Repeat("-", width+2) + "+\r\n"
	if !color {
		return "\r\n" + border + fmt.Sprintf("| %-*s |\r\n| %-*s |\r\n", width, title, width, hint) + border
	}
	coloredBorder := cyan + border + reset
	coloredTitle := bold + green + title + reset
	coloredHint := "Next time in this folder, type " + bold + yellow + "/resume" + reset + " to resume it."
	return "\r\n" + coloredBorder + cyan + "|" + reset + " " + coloredTitle + strings.Repeat(" ", width-len(title)) + " " + cyan + "|" + reset + "\r\n" + cyan + "|" + reset + " " + coloredHint + strings.Repeat(" ", width-len(hint)) + " " + cyan + "|" + reset + "\r\n" + coloredBorder
}

// AgentViewTarget is the part of the terminal frontend used by agent factories.
type AgentViewTarget interface {
	AddAgentView(id, provider, model string) (io.Writer, io.Writer)
	SetAgentSkillHandler(id string, onChange func(names, always []string))
	RemoveAgentView(id string)
}

// AddAgentView creates an isolated output/history buffer for an agent.
func (u *UI) AddAgentView(id, provider, model string) (io.Writer, io.Writer) {
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	view := u.newAgentViewLocked(id, provider, model, false)
	u.views[id] = view
	if u.activeAgent == "" || id == "main" {
		u.activeAgent = id
		u.selectAgentViewLocked()
	}
	return view.display, view.response
}

func (u *UI) newAgentViewLocked(id, provider, model string, staged bool) *agentView {
	history := newHistoryWriter(io.Discard)
	if !staged {
		history.onChange = u.signalPresentation
	}
	display := &agentDisplay{ui: u, id: id, history: history, staged: staged}
	response := NewMarkdownWriter(display, u.view.ColorEnabled(), u.view.width)
	response.SetRedaction(u.view.redaction)
	response.SetUnicode(u.view.unicode)
	response.EnableDiffs()
	return &agentView{id: id, provider: provider, model: model, display: display, response: response}
}

func (u *UI) SetAgentSkillHandler(id string, onChange func(names, always []string)) {
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	if view := u.views[id]; view != nil {
		view.onSkills = onChange
		if id == u.activeAgent {
			u.skills.onSkills = onChange
		}
	}
}

func (u *UI) RemoveAgentView(id string) {
	u.view.mu.Lock()
	delete(u.views, id)
	u.view.mu.Unlock()
	u.inputCtrl().ClearAgentState(id)
}

func (u *UI) SetAgentManager(manager AgentController) {
	u.view.mu.Lock()
	u.manager = manager
	u.view.mu.Unlock()
	u.startAgentEvents(manager)
}

func (u *UI) startAgentEvents(manager AgentController) {
	u.inputController.ClearPendingClosures()
	if manager == nil {
		return
	}
	u.agentEventsDone = make(chan struct{})
	u.installStartObserver(manager)
	go u.watchAgentEvents(manager.Events())
}

// ShutdownAgentManager stops the runtime and waits for terminal event rendering
// to finish before the caller closes the terminal output.
func (u *UI) ShutdownAgentManager() { u.shutdownAgentManager() }

func (u *UI) shutdownAgentManager() {
	if u.manager == nil {
		return
	}
	u.manager.Shutdown()
	if u.agentEventsDone != nil {
		<-u.agentEventsDone
	}
}

func (u *UI) SetRunner(runner Runner) {
	u.view.mu.Lock()
	label := u.setRunnerLocked(runner)
	u.view.mu.Unlock()
	u.applyRunnerPresentation(runner, label)
}

func (u *UI) setRunnerLocked(runner Runner) string {
	u.runner = runner
	if controller, ok := runner.(skillPlanController); ok && controller.SkillPlanMode() {
		u.view.inputLabel = skillPlanInputPrompt
	} else if controller, ok := runner.(planController); ok && controller.PlanMode() {
		u.view.inputLabel = planInputPrompt
	} else {
		u.view.inputLabel = inputPrompt
	}
	return u.view.inputLabel
}

func (u *UI) applyRunnerPresentation(runner Runner, label string) {
	u.inputController.SetPrompt(label)
	u.view.Lock()
	verbose, unicode := u.verbose, u.view.unicode
	u.view.Unlock()
	if configurable, ok := runner.(verboseRunner); ok {
		configurable.SetVerbose(verbose)
	}
	if configurable, ok := runner.(interface{ SetUnicode(bool) }); ok {
		configurable.SetUnicode(unicode)
	}
}

// VerboseEnabled reports whether detailed action traces are enabled. Agent
// factories use it so agents created after startup mirror the current setting.
func (u *UI) VerboseEnabled() bool {
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	return u.verbose
}

// applyVerbose propagates the current verbose setting to every live agent.
// Without this, background agents keep the trace logger's verbose default and
// print raw start/finish spans even when /verbose is off.
func (u *UI) applyVerbose() {
	u.view.mu.Lock()
	verbose := u.verbose
	manager := u.manager
	runner := u.runner
	u.view.mu.Unlock()
	if manager != nil {
		for _, summary := range manager.List() {
			configurable, ok := manager.Runner(summary.ID)
			if !ok {
				continue
			}
			if setter, ok := configurable.(verboseRunner); ok {
				setter.SetVerbose(verbose)
			}
		}
	}
	if setter, ok := runner.(verboseRunner); ok {
		setter.SetVerbose(verbose)
	}
}

// SetStartupNotice displays sandbox status between the banner and first user
// prompt. requireChoice offers Continue or Leave before the session starts.
func (u *UI) SetStartupNotice(message string, requireChoice bool) {
	u.startup.notice = message
	u.startup.choice = requireChoice
}

// SetStartupWarnings displays non-fatal startup warnings below the header logo.
func (u *UI) SetStartupWarnings(warnings []string) {
	u.startup.mu.Lock()
	defer u.startup.mu.Unlock()
	u.startup.warnings = append([]string(nil), warnings...)
}

// PrintWarning displays a non-fatal warning inside the terminal UI. Warnings
// arriving before startup rendering completes are queued with the startup
// warnings so they appear below the header logo without being overwritten.
func (u *UI) PrintWarning(warning string) {
	if strings.TrimSpace(warning) == "" {
		return
	}
	u.startup.mu.Lock()
	if !u.startup.shown {
		u.startup.warnings = append(u.startup.warnings, warning)
		u.startup.mu.Unlock()
		return
	}
	u.startup.mu.Unlock()
	if formatted := u.formatWarning(warning); formatted != "" {
		u.view.PrintSystemMessage(formatted)
	}
}

// DrainUnshownStartupWarnings returns and clears any startup warnings that
// were never rendered to the terminal UI (for example, if terminal setup
// failed before startup output began).
func (u *UI) DrainUnshownStartupWarnings() []string {
	u.startup.mu.Lock()
	defer u.startup.mu.Unlock()
	if u.startup.shown || len(u.startup.warnings) == 0 {
		return nil
	}
	out := append([]string(nil), u.startup.warnings...)
	u.startup.warnings = nil
	return out
}

func (u *UI) formatWarning(warning string) string {
	warning = strings.TrimSpace(warning)
	if warning == "" {
		return ""
	}
	if u.view.redaction != nil {
		warning = u.view.redaction.Text(redaction.Terminal, warning)
	}
	lines := strings.Split(strings.ReplaceAll(warning, "\r\n", "\n"), "\n")
	for i, line := range lines {
		lines[i] = sanitizeDiffLine(line, "<ESC>")
	}
	return yellow + strings.Join(lines, "\n") + reset
}

func (u *UI) printStartupWarnings() {
	u.startup.mu.Lock()
	warnings := u.startup.warnings
	u.startup.warnings = nil
	u.startup.shown = true
	u.startup.mu.Unlock()
	for _, warning := range warnings {
		if formatted := u.formatWarning(warning); formatted != "" {
			u.view.PrintSystemMessage(formatted)
		}
	}
}

// SetTheme selects a terminal palette without persisting it. Startup uses the
// configured value; the /theme command applies and saves interactive choices.
func (u *UI) SetTheme(id string) error {
	return u.termView().SetTheme(id)
}

type themeWriter struct {
	out     io.Writer
	palette qtheme.Palette
	color   bool
	width   int
}

func (w themeWriter) Write(data []byte) (int, error) {
	originalLength := len(data)
	n, err := w.out.Write(data)
	if err != nil {
		return 0, err
	}
	if n != len(data) {
		return 0, io.ErrShortWrite
	}
	return originalLength, nil
}

func (w themeWriter) paintRow(line string) string {
	if !w.color || w.palette.ID == "" || w.palette.ID == "default" {
		return line
	}
	// Keep QR modules black on white instead of mapping them to theme roles.
	line = strings.ReplaceAll(line, "\x1b[30;47m", "\x1b[38;2;0;0;0;48;2;255;255;255m")
	return qtheme.PaintRow(line, w.width, w.palette)
}

// SetDemoPromptScript configures prompts that are injected into the line
// editor after the interactive UI starts. It is used only by --demo to make
// the asynchronous prompt queue visible in a deterministic recording.
func (u *UI) SetDemoPromptScript(prompts []string, firstDelay, queueDelay time.Duration) {
	u.inputController.SetDemoPromptScript(prompts, firstDelay, queueDelay)
}

func (u *UI) Run(ctx context.Context) error {
	defer u.clearRemoteLogin()
	teardown, err := u.beginTerminalSession(ctx)
	if err != nil {
		return err
	}
	defer teardown()
	if cont, err := u.runStartupSequence(); err != nil || !cont {
		return err
	}
	stopDemoScript := u.inputCtrl().StartDemoPromptScript(ctx)
	defer stopDemoScript()
	for {
		if u.processPendingInteractions(ctx) {
			continue
		}
		line, escaped, err := u.inputCtrl().ReadComposerLine()
		if remote, ok := err.(remoteCommand); ok {
			if u.dispatchLine(ctx, string(remote), true) {
				return nil
			}
			continue
		}
		if escaped {
			continue
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		if u.handleSubmittedLine(ctx, line) {
			return nil
		}
	}
}

func (u *UI) beginTerminalSession(ctx context.Context) (func(), error) {
	if u.runner == nil {
		return nil, fmt.Errorf("terminal UI has no agent runner")
	}
	if !term.IsTerminal(int(u.inputController.In().Fd())) || !term.IsTerminal(int(u.view.out.Fd())) {
		u.shutdownAgentManager()
		return nil, fmt.Errorf("interactive mode requires a terminal. Use `qcode prompt` for one-shot mode")
	}
	if runner, ok := u.runner.(contextRunner); ok {
		runner.RefreshContext(ctx)
	}
	state, err := term.MakeRaw(int(u.inputController.In().Fd()))
	if err != nil {
		u.shutdownAgentManager()
		return nil, fmt.Errorf("enable terminal mode: %w", err)
	}
	u.inputController.SetBracketedPasteMode(true)
	u.inputController.SetEnhancedKeyboardMode(true)
	u.inputController.StartInput()
	u.view.fixedInput = true
	u.view.inputLabel = u.currentInputPrompt()
	u.inputController.SetPrompt(u.view.inputLabel)
	u.inputController.Terminal().RenderInput = u.termView().RenderInput
	u.termView().SetupStatusBar()
	stopResize := u.termView().WatchResize()
	stopTaskIndicator := u.termView().WatchTaskIndicator()
	stopSessions := u.watchSessions()
	teardown := func() {
		stopSessions()
		stopTaskIndicator()
		stopResize()
		if u.manager != nil {
			u.shutdownAgentManager()
			u.closeSession()
		}
		u.inputController.SetEnhancedKeyboardMode(false)
		u.inputController.SetBracketedPasteMode(false)
		u.termView().TeardownStatusBar()
		_ = term.Restore(int(u.inputController.In().Fd()), state)
		// A cross-workspace switch rebuilds the UI immediately; only a
		// failed departing save still needs its banner line.
		if u.sessionSwitch == nil || u.SessionSaveFailed() {
			u.termView().PrintExitMessage()
		}
	}
	return teardown, nil
}

func (u *UI) runStartupSequence() (bool, error) {
	if id := u.startup.sessionID; id != "" {
		if u.startup.choice {
			u.termView().PrintHeader()
			if u.startup.notice != "" {
				u.view.PrintSystemMessage(yellow + u.startup.notice + reset)
			}
			continued, err := u.inputCtrl().ReadChoice("[c] Continue without sandbox  [l] Leave > ")
			if err != nil {
				if err == io.EOF {
					return false, nil
				}
				return false, err
			}
			if !continued {
				return false, nil
			}
		}
		if err := u.restoreSession(id); err != nil {
			return false, fmt.Errorf("cannot resume saved session: %w", err)
		}
		u.activateRestoredTab()
		u.printStartupWarnings()
		if !u.startup.choice && u.startup.notice != "" {
			u.view.PrintSystemMessage(yellow + u.startup.notice + reset)
		}
		if _, err := u.persistence.store.LoadMetadata(id); err != nil {
			u.view.PrintSystemMessage("Session metadata: " + err.Error())
		}
		return true, nil
	}
	u.termView().PrintHeader()
	u.printStartupWarnings()
	if u.startup.notice != "" {
		u.view.PrintSystemMessage(yellow + u.startup.notice + reset)
	}
	if u.startup.choice {
		continued, err := u.inputCtrl().ReadChoice("[c] Continue without sandbox  [l] Leave > ")
		if err != nil {
			if err == io.EOF {
				return false, nil
			}
			return false, err
		}
		if !continued {
			return false, nil
		}
	}
	return true, nil
}

func (u *UI) processPendingInteractions(ctx context.Context) bool {
	u.inputCtrl().HandlePendingAgentClosures()
	u.inputCtrl().HandlePendingTabSwitch()
	// Checkpoint on the existing saver; input and tab changes must not
	// wait for serialization or a synchronous disk flush.
	u.requestSessionSave()
	u.inputCtrl().HandlePendingApproval(ctx)
	if u.inputCtrl().HandlePendingQuestions(ctx) {
		return true
	}
	u.inputCtrl().HandlePendingModeDecision(ctx)
	return false
}

func (u *UI) handleSubmittedLine(ctx context.Context, line string) bool {
	return u.dispatchLine(ctx, line, false)
}

func (u *UI) dispatchLine(ctx context.Context, line string, remote bool) bool {
	fullLine := line
	line = strings.TrimSpace(line)
	command := parseSlashCommand(line)
	if command.spec == nil && droppedImagePath(line, u.workingDirectory()) {
		ctrl := u.inputCtrl()
		ctrl.ClearDraft(u.activeAgent)
		ctrl.attachImage(ctrl.currentHost(), inputPath(line))
		return false
	}
	if !remote && u.view.fixedInput && command.spec != nil && u.inputController.terminal != nil {
		if title, body := u.commandReport(command); title != "" {
			u.inputCtrl().showReport(title, body)
			return false
		}
	}
	presentation := command.presentation()
	if presentation != commandPreserveDraft {
		if !u.inputController.HasPendingTab() {
			u.inputController.ClearDraft(u.activeAgent)
		}
		if line == "" && len(u.inputController.draftImages(u.activeAgent)) == 0 {
			return false
		}
		u.clearRemoteLogin()
	}
	if command.spec == nil && len(u.inputController.draftImages(u.activeAgent)) == 0 && u.handleDirectoryInput(ctx, line) {
		return false
	}
	if presentation == commandEcho {
		// Recognized slash commands are not echoed: their output stands
		// alone in the transcript. A slash-prefixed line that is not a
		// registered command is a literal prompt for the agent, so it
		// echoes verbatim here. The synchronous runner also echoes here,
		// while manager prompts echo when the agent starts engaging, so
		// pending input stays out of the transcript.
		if command.spec == nil {
			if strings.HasPrefix(line, "/") {
				u.echoLine(u.activeAgent, fullLine)
			} else if u.manager == nil {
				u.echoPrompt(u.activeAgent, fullLine)
			}
		}
		u.termView().ResetPage()
	}
	if command.spec != nil {
		return command.spec.run(u, ctx, command) == commandExit
	}
	u.view.responseWriter.ResetDiffs()
	if u.manager != nil {
		if err := u.runActiveTask(ctx, fullLine); err != nil {
			transcript.PrintNotice(u.view.display, formatAgentError(err.Error()))
		}
		return false
	}
	u.runSyncTask(ctx, fullLine)
	return false
}

func (u *UI) runSyncTask(ctx context.Context, fullLine string) {
	started := time.Now()
	taskCtx, cancel := context.WithCancel(ctx)
	u.inputController.SetCancel(cancel)
	var outputTokens *int
	var modelDuration time.Duration
	var err error
	if runner, ok := u.runner.(interface {
		RunWithUsage(context.Context, string) (*int, time.Duration, error)
	}); ok {
		outputTokens, modelDuration, err = runner.RunWithUsage(taskCtx, fullLine)
	} else {
		err = u.runActiveTask(taskCtx, fullLine)
	}
	u.inputController.SetCancel(nil)
	cancel()
	u.termView().DrawStatusBar()
	if errors.Is(err, context.Canceled) {
		transcript.PrintNotice(u.view.display, "Cancelled")
	} else if err != nil {
		transcript.PrintNotice(u.view.display, formatAgentError(err.Error()))
	} else {
		completedAt := time.Now()
		transcript.PrintNotice(u.view.display, formatCompletedMessage(completedAt.Sub(started), completedAt, outputTokens, modelDuration))
	}
}

func formatAgentError(message string) string {
	if strings.HasPrefix(message, maxStepsNoticePrefix) {
		return message
	}
	return "error: " + message
}

func pathContainsForUI(parent, child string) bool {
	parent, err := filepath.Abs(parent)
	if err != nil {
		return false
	}
	child, err = filepath.Abs(child)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (u *UI) startNewSession() {
	if u.manager != nil {
		if err := u.manager.Reset(u.activeAgent); err != nil {
			u.view.PrintSystemMessage(yellow + err.Error() + reset)
			return
		}
		u.termView().DiscardActiveTodo()
		u.setInputModePrompt(false)
		u.termView().DrawTabBar()
		u.termView().DrawStatusBar()
		u.view.responseWriter.ResetDiffs()
		u.view.PrintSystemMessage(green + "New session started; previous context cleared." + reset)
		return
	}
	resetter, ok := u.runner.(interface{ ResetSession() })
	if !ok {
		u.view.PrintSystemMessage(yellow + "Starting a new session is unavailable." + reset)
		return
	}
	resetter.ResetSession()
	u.termView().DiscardActiveTodo()
	u.setInputModePrompt(false)
	u.termView().DrawStatusBar()
	u.view.responseWriter.ResetDiffs()
	u.view.PrintSystemMessage(green + "New session started; previous context cleared." + reset)
}

const compactHint = "\nType /compact show to inspect the compacted context."

func (u *UI) compactConversation(ctx context.Context) {
	if u.manager != nil {
		submission, err := u.manager.SubmitCompact(u.activeAgent)
		if err != nil {
			transcript.PrintNotice(u.view.display, "Conversation compaction failed: "+err.Error())
			return
		}
		if submission.QueuePosition == 0 {
			transcript.PrintNotice(u.view.display, "Compacting conversation...")
		}
		u.updateActiveCancellation()
		u.termView().DrawTaskIndicator()
		return
	}
	runner, ok := u.runner.(interface {
		Compact(context.Context) (string, error)
	})
	if !ok {
		transcript.PrintNotice(u.view.display, "Conversation compaction is unavailable.")
		return
	}
	transcript.PrintNotice(u.view.display, "Compacting conversation...")
	result, err := runner.Compact(ctx)
	u.termView().DrawStatusBar()
	if err != nil {
		transcript.PrintNotice(u.view.display, "Conversation compaction failed: "+err.Error())
		return
	}
	transcript.PrintNotice(u.view.display, result+compactHint)
}

func (u *UI) currentModel() string {
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	return u.model
}

func (u *UI) chooseModel(ctx context.Context) {
	target, ok := u.beginActiveSettings()
	if !ok {
		return
	}
	runner, ok := u.runner.(modelRunner)
	if !ok {
		u.view.PrintSystemMessage(yellow + "Model selection is unavailable." + reset)
		return
	}
	fetchCtx, cancel := context.WithCancel(ctx)
	u.inputController.SetCancel(cancel)
	u.view.ShowTransientStatus(shortcutHints("Waiting for models...  Ctrl+C to cancel", u.view.ColorEnabled()))
	models, err := runner.ListModels(fetchCtx)
	u.inputController.SetCancel(nil)
	cancel()
	u.view.ClearTransientStatus()
	if errors.Is(err, context.Canceled) {
		u.view.PrintSystemMessage(yellow + "Model selection cancelled." + reset)
		return
	}
	if err != nil {
		u.view.PrintSystemMessage(yellow + "Unable to list models: " + err.Error() + reset)
		return
	}
	if len(models) == 0 {
		u.view.PrintSystemMessage(dim + "The provider returned no models." + reset)
		return
	}
	visible := listWindow(u.view.height, filterHeaderRows)
	var selected, level, modelQuery string
	for {
		var result selectorResult
		var selectErr error
		_ = u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
			selected, result, modelQuery, selectErr = selectModelWithQuery(in, u.termView().ThemedSelectorWriter(), models, u.currentModel(), modelQuery, visible, u.view.width, ColorEnabled(u.view.out))
			return nil
		})
		if selectErr != nil {
			u.view.PrintSystemMessage(yellow + "Unable to select model: " + selectErr.Error() + reset)
			return
		}
		if result != selectorAccepted {
			return
		}
		var selectedThinking, back bool
		level, selectedThinking, back, err = u.selectThinkingLevelWithBack(ctx, runner, selected, visible)
		if err != nil {
			u.view.PrintSystemMessage(yellow + "Unable to select thinking level: " + err.Error() + reset)
			return
		}
		if back {
			continue
		}
		if !selectedThinking {
			return
		}
		break
	}
	oldModel, applied := u.commitModelSelection(ctx, target, runner, selected, level)
	if !applied {
		return
	}
	message := "Model: " + sanitizeDiffLine(selected, "<ESC>")
	if level != "" {
		message += interfaceGlyph(u.view.unicode, " · thinking: ", " | thinking: ") + level
	}
	u.view.ShowToast(message)
	if llm.ProviderRouteChanged(runner, oldModel, selected) {
		u.view.PrintSystemMessage(yellow + "History kept. This model uses a different backend than the previous one, so the next request may fail — if it does, run /new to start fresh." + reset)
	}
}

func (u *UI) setModelCommand(ctx context.Context, fields []string) {
	if len(fields) < 2 || len(fields) > 3 {
		u.view.PrintSystemMessage(yellow + "Usage: /model <model> [thinking]" + reset)
		return
	}
	target, ok := u.beginActiveSettings()
	if !ok {
		return
	}
	runner, ok := u.runner.(modelRunner)
	if !ok {
		u.view.PrintSystemMessage(yellow + "Model selection is unavailable." + reset)
		return
	}
	fetchCtx, cancel := context.WithCancel(ctx)
	u.inputController.SetCancel(cancel)
	defer u.inputController.SetCancel(nil)
	defer cancel()
	u.view.ShowTransientStatus(shortcutHints("Waiting for models...  Ctrl+C to cancel", u.view.ColorEnabled()))
	models, err := runner.ListModels(fetchCtx)
	u.view.ClearTransientStatus()
	if errors.Is(err, context.Canceled) {
		u.view.PrintSystemMessage(yellow + "Model selection cancelled." + reset)
		return
	}
	if err != nil {
		u.view.PrintSystemMessage(yellow + "Unable to list models: " + err.Error() + reset)
		return
	}
	found := false
	for _, model := range models {
		if model == fields[1] {
			found = true
			break
		}
	}
	if !found {
		u.view.PrintSystemMessage(yellow + "Unknown model: " + sanitizeDiffLine(fields[1], "<ESC>") + reset)
		return
	}
	level := ""
	if len(fields) == 3 {
		thinking, ok := runner.(thinkingRunner)
		if !ok {
			u.view.PrintSystemMessage(yellow + "Thinking configuration is unavailable." + reset)
			return
		}
		if _, cancelled := u.refreshModelMetadata(fetchCtx, runner, fields[1]); cancelled {
			return
		}
		capability := thinking.ThinkingCapabilityFor(fields[1])
		for _, candidate := range capability.Levels {
			if candidate == fields[2] {
				level = candidate
				break
			}
		}
		if level == "" {
			u.view.PrintSystemMessage(yellow + "Unsupported thinking level: " + sanitizeDiffLine(fields[2], "<ESC>") + reset)
			return
		}
	}
	oldModel, applied := u.commitModelSelection(fetchCtx, target, runner, fields[1], level)
	if !applied {
		return
	}
	u.view.ShowToast("Model: " + sanitizeDiffLine(fields[1], "<ESC>"))
	if llm.ProviderRouteChanged(runner, oldModel, fields[1]) {
		u.view.PrintSystemMessage(yellow + "History kept. This model uses a different backend than the previous one, so the next request may fail — if it does, run /new to start fresh." + reset)
	}
}

const ModelDefaultThinking = "Model default"

func modelMetadata(runner any) llm.ModelMetadataProvider {
	if lookup, ok := runner.(interface {
		ModelMetadata() llm.ModelMetadataProvider
	}); ok {
		return lookup.ModelMetadata()
	}
	return nil
}

// refreshModelMetadata reports whether the runner supports selected-model
// lookup and whether the user cancelled it. Optional lookup failures do not
// prevent model selection.
func (u *UI) refreshModelMetadata(ctx context.Context, runner any, model string) (bool, bool) {
	metadata := modelMetadata(runner)
	if metadata == nil {
		return false, false
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if u.inputController.Reader() != nil {
		previous := u.inputController.SwapCancel(cancel)
		defer u.inputController.SetCancel(previous)
	}
	metadata.RefreshModelMetadata(ctx, model)
	return true, ctx.Err() != nil
}

// selectThinkingLevelWithBack is a second, model-aware selector. It never
// presents a selector for unknown or fixed models, and an empty result means
// the model default (no optional request field) rather than an invented effort
// level.
func (u *UI) selectThinkingLevelWithBack(ctx context.Context, runner modelRunner, model string, visible int) (string, bool, bool, error) {
	thinking, ok := runner.(thinkingRunner)
	if !ok {
		return "", true, false, nil
	}
	withDefault, cancelled := u.refreshModelMetadata(ctx, runner, model)
	if cancelled {
		return "", false, false, nil
	}
	capability := thinking.ThinkingCapabilityFor(model)
	if !capability.Adjustable || len(capability.Levels) == 0 {
		return "", true, false, nil
	}
	current := ""
	if model == u.currentModel() {
		current = thinking.ThinkingLevel()
	}
	levels := capability.Levels
	if withDefault {
		levels = append([]string{ModelDefaultThinking}, levels...)
		if current == "" {
			current = ModelDefaultThinking
		}
	}
	var selected string
	var accepted, back bool
	var err error
	_ = u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
		selected, accepted, back, err = selectThinkingWithBack(in, u.termView().ThemedSelectorWriter(), levels, current, visible, u.view.width, ColorEnabled(u.view.out))
		return nil
	})
	if selected == ModelDefaultThinking {
		selected = ""
	}
	if err != nil || !accepted {
		return "", false, back, err
	}
	return selected, true, false, nil
}

func (u *UI) expandDiff(fields []string) {
	if len(fields) > 2 {
		u.view.PrintSystemMessage(yellow + "Usage: /diff [number]" + reset)
		return
	}
	number := 0
	if len(fields) == 2 {
		parsed, err := strconv.Atoi(fields[1])
		if err != nil || parsed < 1 {
			u.view.PrintSystemMessage(yellow + "Usage: /diff [number]" + reset)
			return
		}
		number = parsed
	}
	requested, total, ok := u.view.responseWriter.WriteStoredDiff(number)
	if ok {
		return
	}
	if total == 0 {
		u.view.PrintSystemMessage(dim + "No diffs are available from the latest run." + reset)
		return
	}
	u.view.PrintSystemMessage(fmt.Sprintf("%sDiff %d not found; available diffs: 1-%d.%s", yellow, requested, total, reset))
}

func (u *UI) updateParallel(fields []string) {
	if len(fields) > 1 {
		count, err := strconv.Atoi(fields[1])
		if len(fields) != 2 || err != nil || count < 1 {
			u.view.PrintSystemMessage(yellow + "Usage: /parallel <positive integer>" + reset)
			return
		}
		u.Parallel.Set(count)
		preferences, _ := u.runtimePreferenceTarget()
		if writer := preferences.Parallel; writer != nil {
			if err := writer.PersistParallel(count); err != nil {
				u.view.PrintSystemMessage(yellow + "Warning: unable to persist parallel limit: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
			}
		}
	}
	message := fmt.Sprintf("Parallel calls per local batch: %d", u.Parallel.Limit())
	if len(fields) == 1 {
		u.view.PrintSystemMessage(green + message + reset)
		return
	}
	u.view.ShowToast(message)
}

func (u *UI) updateMaxSteps(fields []string) {
	if u.manager != nil {
		if summary, err := u.manager.Summary(u.activeAgent); err == nil && summary.Status == session.StatusClosing {
			u.view.PrintSystemMessage(yellow + "Agent is closing." + reset)
			return
		}
	}
	if len(fields) == 1 {
		if reader, ok := u.runner.(maxStepsController); ok {
			u.view.PrintSystemMessage(fmt.Sprintf("%sMax steps: %d%s", green, reader.MaxSteps(), reset))
			return
		}
		u.view.PrintSystemMessage(yellow + "Maximum model steps are unavailable." + reset)
		return
	}
	if len(fields) != 2 {
		u.view.PrintSystemMessage(yellow + "Usage: /maxsteps <positive integer>" + reset)
		return
	}
	maxSteps, err := strconv.Atoi(fields[1])
	if err != nil || maxSteps <= 0 {
		u.view.PrintSystemMessage(yellow + "Usage: /maxsteps <positive integer>" + reset)
		return
	}
	runner, ok := u.runner.(maxStepsController)
	if !ok {
		u.view.PrintSystemMessage(yellow + "Maximum model steps are unavailable." + reset)
		return
	}
	if !u.configureActive(func() error { runner.SetMaxSteps(maxSteps); return nil }) {
		return
	}
	u.persistMaxStepsPreference(maxSteps)
	u.view.ShowToast(fmt.Sprintf("Max steps: %d", maxSteps))
}

func (u *UI) persistModelPreference(provider, model, thinking string) {
	u.rememberProviderModel(provider, model, thinking)
	preferences, main := u.runtimePreferenceTarget()
	writer := preferences.Model
	if writer == nil || !main {
		return
	}
	if err := writer.PersistModel(provider, model, thinking); err != nil {
		u.view.PrintSystemMessage(yellow + "Warning: unable to persist model preference: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
	}
}

// RememberProviderModel records the last-used model/thinking for a provider.
// It is used to restore the association when switching providers.
func (u *UI) RememberProviderModel(provider, model, thinking string) {
	if provider == "" || model == "" {
		return
	}
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	if u.providers.models == nil {
		u.providers.models = make(map[string]string)
	}
	if u.providers.thinking == nil {
		u.providers.thinking = make(map[string]string)
	}
	u.providers.models[provider] = model
	if thinking == "" {
		delete(u.providers.thinking, provider)
	} else {
		u.providers.thinking[provider] = thinking
	}
}

func (u *UI) rememberProviderModel(provider, model, thinking string) {
	u.RememberProviderModel(provider, model, thinking)
}

func (u *UI) rememberedProviderModel(provider string) (string, string, bool) {
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	if u.providers.models == nil {
		return "", "", false
	}
	model, ok := u.providers.models[provider]
	if !ok || model == "" {
		return "", "", false
	}
	thinking := ""
	if u.providers.thinking != nil {
		thinking = u.providers.thinking[provider]
	}
	return model, thinking, true
}

// SetRememberedProviderModels seeds per-provider last-used models, typically
// from the merged configuration at startup. Empty maps are ignored. The
// caller's live selection wins for the active provider; call
// RememberProviderModel afterwards to record an explicit startup override.
func (u *UI) SetRememberedProviderModels(models map[string]string, thinking map[string]string) {
	if len(models) == 0 && len(thinking) == 0 {
		return
	}
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	if u.providers.models == nil {
		u.providers.models = make(map[string]string)
	}
	if u.providers.thinking == nil {
		u.providers.thinking = make(map[string]string)
	}
	activeProvider, activeModel := u.provider, u.model
	for provider, model := range models {
		if provider == "" || model == "" {
			continue
		}
		if provider == activeProvider {
			continue
		}
		u.providers.models[provider] = model
	}
	for provider, level := range thinking {
		if provider == "" {
			continue
		}
		if provider == activeProvider {
			continue
		}
		if level == "" {
			delete(u.providers.thinking, provider)
		} else {
			u.providers.thinking[provider] = level
		}
	}
	if activeProvider != "" && activeModel != "" {
		if _, ok := u.providers.models[activeProvider]; !ok {
			u.providers.models[activeProvider] = activeModel
		}
	}
}

func (u *UI) persistMaxStepsPreference(maxSteps int) {
	preferences, main := u.runtimePreferenceTarget()
	writer := preferences.Model
	if writer == nil || !main {
		return
	}
	if err := writer.PersistMaxSteps(maxSteps); err != nil {
		u.view.PrintSystemMessage(yellow + "Warning: unable to persist max steps preference: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
	}
}

func (u *UI) persistInteractivePreference(enabled bool) {
	preferences, _ := u.runtimePreferenceTarget()
	writer := preferences.Interactive
	if writer == nil {
		return
	}
	if err := writer.PersistInteractive(enabled); err != nil {
		u.view.PrintSystemMessage(yellow + "Warning: unable to persist interactive preference: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
	}
}

func (u *UI) handlePlanCommand(ctx context.Context, fields []string) {
	if len(fields) > 2 {
		u.view.PrintSystemMessage(yellow + "Usage: /plan [off|show|act]" + reset)
		return
	}
	controller, ok := u.runner.(planController)
	if !ok {
		u.view.PrintSystemMessage(yellow + "Plan mode is unavailable." + reset)
		return
	}
	if len(fields) == 2 && fields[1] == "show" {
		plan, exists := controller.LatestPlanText()
		if !exists {
			u.view.PrintSystemMessage(yellow + "No complete plan is available. Ask qcode to submit a plan first." + reset)
			return
		}
		if err := u.showPlanView(ctx, plan); err != nil && !errors.Is(err, context.Canceled) {
			u.view.PrintSystemMessage(yellow + "Unable to show plan: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
		}
		return
	}
	target, ok := u.beginActiveSettings()
	if !ok {
		return
	}
	setPrompt := func(plan bool) {
		u.setInputModePrompt(plan)
		u.termView().DrawStatusBar()
	}
	switch {
	case len(fields) == 1:
		if !u.configureTarget(&target, func() error {
			if !controller.PlanMode() {
				controller.ClearLatestPlan()
			}
			controller.SetPlanMode(true)
			return nil
		}) {
			return
		}
		setPrompt(true)
		u.view.ShowToast("Plan mode enabled.")
		u.view.PrintSystemMessage(dim + "Workspace mutation tools are unavailable." + reset)
	case fields[1] == "off":
		if !u.configureTarget(&target, func() error { controller.SetPlanMode(false); return nil }) {
			return
		}
		setPrompt(false)
		u.view.ShowToast("Plan mode disabled.")
	case fields[1] == "act":
		plan, exists := controller.LatestPlanText()
		if !exists {
			u.view.PrintSystemMessage(yellow + "No complete plan is available. Ask qcode to submit a plan first." + reset)
			return
		}
		if u.manager == nil {
			u.view.PrintSystemMessage(yellow + "Plan execution requires the interactive agent manager." + reset)
			return
		}
		implementation := "Implement the approved plan below. Do not re-plan. If a required assumption is invalid, stop and explain before changing files.\n\n" + plan
		if executor, ok := target.manager.(planExecutionController); ok {
			err := func() error {
				u.settingsChangeMu.Lock()
				defer u.settingsChangeMu.Unlock()
				if p := u.persistence; p != nil {
					p.Lock()
					defer p.Unlock()
				}
				u.view.mu.Lock()
				current := u.manager == target.manager && u.activeAgent == target.id
				u.view.mu.Unlock()
				if !current {
					return ErrRemoteSessionChanged
				}
				_, err := executor.StartPlanImplementation(target.id, target.revision, implementation)
				return err
			}()
			if err != nil {
				u.view.PrintSystemMessage(yellow + "Unable to start plan implementation: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
				return
			}
			u.termView().DiscardActiveTodo()
			setPrompt(false)
			u.requestSessionSave()
			u.view.PrintSystemMessage(green + "Plan approved; previous context cleared and implementation started." + reset)
			return
		}
		if !u.configureTarget(&target, func() error {
			if resetter, ok := u.runner.(interface{ ResetForPlanExecution() }); ok {
				resetter.ResetForPlanExecution()
			} else {
				controller.SetPlanMode(false)
			}
			return nil
		}) {
			return
		}
		setPrompt(false)
		if _, err := target.manager.Submit(target.id, implementation); err != nil {
			if !u.configureTarget(&target, func() error { controller.SetPlanMode(true); return nil }) {
				return
			}
			setPrompt(true)
			u.view.PrintSystemMessage(yellow + "Unable to start plan implementation: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
			return
		}
		u.termView().DiscardActiveTodo()
		u.view.PrintSystemMessage(green + "Plan approved; previous context cleared and implementation started." + reset)
	default:
		u.view.PrintSystemMessage(yellow + "Usage: /plan [off|show|act]" + reset)
	}
}

func (u *UI) handleTodoCommand(ctx context.Context, fields []string) {
	if len(fields) != 2 || fields[1] != "show" {
		u.view.PrintSystemMessage(yellow + "Usage: /todo show" + reset)
		return
	}
	controller, ok := u.runner.(interface{ LatestTodoText() (string, bool) })
	if !ok {
		u.view.PrintSystemMessage(yellow + "Todo is unavailable." + reset)
		return
	}
	todo, exists := controller.LatestTodoText()
	if !exists {
		u.view.PrintSystemMessage(yellow + "No todo list yet. Ask qcode to track multi-step work with its todo tools first." + reset)
		return
	}
	if err := u.showTodoView(ctx, todo); err != nil && !errors.Is(err, context.Canceled) {
		u.view.PrintSystemMessage(yellow + "Unable to show todo: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
	}
}

func interactiveReport(controller interactiveController) string {
	state := "off"
	if controller.InteractiveMode() {
		state = "on"
		if !controller.InteractiveAvailable() {
			state += " (unavailable in this run)"
		}
	}
	return "Interactive questions: " + state
}

func (u *UI) handleInteractiveCommand(fields []string) {
	controller, ok := u.runner.(interactiveController)
	if !ok {
		u.view.PrintSystemMessage(yellow + "Interactive questions are unavailable." + reset)
		return
	}
	if len(fields) == 1 {
		u.view.PrintSystemMessage(interactiveReport(controller))
		return
	}
	if len(fields) != 2 || fields[1] != "on" && fields[1] != "off" {
		u.view.PrintSystemMessage(yellow + "Usage: /interactive [on|off]" + reset)
		return
	}
	enabled := fields[1] == "on"
	if !u.configureActive(func() error { controller.SetInteractiveMode(enabled); return nil }) {
		return
	}
	u.persistInteractivePreference(enabled)
	u.termView().DrawStatusBar()
	message := "Interactive questions " + fields[1] + "."
	if fields[1] == "on" && !controller.InteractiveAvailable() {
		u.view.PrintSystemMessage(green + message + " Questions are unavailable in this run." + reset)
		return
	}
	u.view.ShowToast(message)
}

func (u *UI) handleSkillPlanCommand(ctx context.Context, fields []string) {
	controller, ok := u.runner.(skillPlanController)
	if !ok {
		u.view.PrintSystemMessage(yellow + "Skill Plan mode is unavailable." + reset)
		return
	}
	if len(fields) == 2 && fields[1] == "show" {
		draft, exists := controller.LatestSkillDraftText()
		if !exists {
			u.view.PrintSystemMessage(yellow + "No complete skill draft is available. Describe the skill and let qcode prepare one first." + reset)
			return
		}
		if err := u.showSkillPlanView(ctx, draft); err != nil && !errors.Is(err, context.Canceled) {
			u.view.PrintSystemMessage(yellow + "Unable to show skill draft: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
		}
		return
	}
	target, ok := u.beginActiveSettings()
	if !ok {
		return
	}
	setPrompt := func(enabled bool) {
		u.setSkillPlanInputPrompt(enabled)
		u.termView().DrawStatusBar()
	}
	switch {
	case len(fields) == 1:
		if !u.configureTarget(&target, func() error {
			if !controller.SkillPlanMode() {
				controller.ClearLatestSkillDraft()
			}
			controller.SetSkillPlanMode(true)
			return nil
		}) {
			return
		}
		setPrompt(true)
		u.view.ShowToast("Skill Plan mode enabled.")
		u.view.PrintSystemMessage(dim + "Describe your rough idea. Files cannot be changed until you approve a draft with /skillplan create." + reset)
	case len(fields) == 2 && fields[1] == "off":
		if !u.configureTarget(&target, func() error { controller.SetSkillPlanMode(false); return nil }) {
			return
		}
		setPrompt(false)
		u.view.ShowToast("Skill Plan mode disabled.")
	case len(fields) == 2 && fields[1] == "create":
		name, location, content, exists := controller.LatestSkillDraftParts()
		if !exists {
			u.view.PrintSystemMessage(yellow + "No complete skill draft is available. Describe the skill and let qcode prepare one first." + reset)
			return
		}
		var path string
		if !u.configureTarget(&target, func() error {
			var err error
			path, err = skills.Create(u.root, location, name, content)
			if err != nil {
				return fmt.Errorf("Unable to create skill: %w", err)
			}
			controller.SetSkillPlanMode(false)
			return nil
		}) {
			return
		}
		setPrompt(false)
		u.view.mu.Lock()
		u.skills.items = nil
		u.view.mu.Unlock()
		u.view.PrintSystemMessage(green + "Skill created at " + sanitizeDiffLine(path, "<ESC>") + ". Use /skill to refresh and enable it." + reset)
	case len(fields) >= 2 && fields[1] != "off" && fields[1] != "show" && fields[1] != "create":
		if u.manager == nil {
			u.view.PrintSystemMessage(yellow + "Starting a guided skill draft requires the interactive agent manager." + reset)
			return
		}
		if !u.configureTarget(&target, func() error {
			controller.ClearLatestSkillDraft()
			controller.SetSkillPlanMode(true)
			return nil
		}) {
			return
		}
		setPrompt(true)
		intention := strings.Join(fields[1:], " ")
		if _, err := target.manager.Submit(target.id, intention); err != nil {
			if !u.configureTarget(&target, func() error { controller.SetSkillPlanMode(false); return nil }) {
				return
			}
			setPrompt(false)
			u.view.PrintSystemMessage(yellow + "Unable to start skill planning: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
			return
		}
		u.view.ShowToast("Skill Plan mode enabled; guided skill design started.")
	default:
		u.view.PrintSystemMessage(yellow + "Usage: /skillplan [off|show|create|<rough intention>]" + reset)
	}
}

func (u *UI) setInputModePrompt(plan bool) {
	label := inputPrompt
	if plan {
		label = planInputPrompt
	}
	u.termView().SetInputPromptLabel(label)
}

func (u *UI) setSkillPlanInputPrompt(enabled bool) {
	label := inputPrompt
	if enabled {
		label = skillPlanInputPrompt
	}
	u.termView().SetInputPromptLabel(label)
}

func (u *UI) restorePlanPrompt() {
	u.termView().SetInputPromptLabel(u.currentInputPrompt())
}

func (u *UI) currentInputPrompt() string {
	if controller, ok := u.runner.(skillPlanController); ok && controller.SkillPlanMode() {
		return skillPlanInputPrompt
	}
	if controller, ok := u.runner.(planController); ok && controller.PlanMode() {
		return planInputPrompt
	}
	return inputPrompt
}

func formatRunDuration(duration time.Duration) string {
	if duration < time.Millisecond {
		return "<1ms"
	}
	if duration >= time.Second {
		return duration.Round(time.Second).String()
	}
	return duration.Round(time.Millisecond).String()
}

func formatTokenRate(rate float64) string {
	if rate <= 0 {
		return "0"
	}
	if rate < 10 {
		rounded := math.Round(rate*10) / 10
		if rounded >= 10 {
			return "10"
		}
		if rounded == 0 {
			return "<0.1"
		}
		if rounded == math.Trunc(rounded) {
			return fmt.Sprintf("%.0f", rounded)
		}
		return fmt.Sprintf("%.1f", rounded)
	}
	return compactTokenCount(int(math.Round(rate)))
}

func formatCompletedMessage(duration time.Duration, completedAt time.Time, outputTokens *int, modelDuration time.Duration) string {
	message := "Completed in " + formatRunDuration(duration) + " (" + completedAt.Format("01/02 15:04") + ")"
	if outputTokens != nil && modelDuration > 0 {
		rate := float64(*outputTokens) / modelDuration.Seconds()
		message += " · " + formatTokenRate(rate) + " tokens/s"
	}
	return message
}

func commandList(color bool) []string {
	var lines []string
	for _, command := range slashCommands {
		line := fmt.Sprintf("%-8s %s", command.name, command.description)
		if color {
			line = fmt.Sprintf("%s%-8s%s %s%s%s", bold+cyan, command.name, reset, dim, command.description, reset)
		}
		lines = append(lines, line)
	}
	return lines
}

func commandDetails(command slashCommand, color bool) []string {
	style := func(code, text string) string {
		if !color {
			return text
		}
		return code + text + reset
	}
	lines := []string{
		viewHeading(command.usage, color),
		style(dim, command.description),
	}
	if len(command.arguments) > 0 {
		lines = append(lines, "", viewHeading("Arguments", color))
		argumentWidth := 0
		for _, argument := range command.arguments {
			argumentWidth = max(argumentWidth, visibleWidth(argument.name))
		}
		for _, argument := range command.arguments {
			label := fmt.Sprintf("%-*s", argumentWidth+2, argument.name)
			lines = append(lines, "  "+style(cyan, label)+shortcutHints(argument.description, color))
		}
	}
	if len(command.examples) > 0 {
		lines = append(lines, "", viewHeading("Examples", color))
		for _, example := range command.examples {
			lines = append(lines, "  "+style(green, example))
		}
	}
	return lines
}

func (u *UI) printCommandHelp(arguments []string) {
	color := u.view.ColorEnabled()
	if len(arguments) == 0 {
		out := transcript.NewGroup(u.view.display)
		for _, line := range commandList(color) {
			fmt.Fprintln(out, wrapANSI(line, u.view.width, "         "))
		}
		return
	}
	if len(arguments) != 1 {
		u.view.PrintSystemMessage(yellow + "Usage: /help [command]" + reset)
		return
	}
	command, ok := findSlashCommand(arguments[0])
	if !ok {
		u.view.PrintSystemMessage(yellow + "Unknown command: " + sanitizeDiffLine(arguments[0], "<ESC>") + ". Use /help to list commands." + reset)
		return
	}

	lines := commandDetails(command, color)
	wrapped := make([]string, 0, len(lines))
	for _, line := range lines {
		wrapped = append(wrapped, wrapANSI(line, u.view.width, "  "))
	}
	u.view.PrintSystemMessage(strings.Join(wrapped, "\n"))
}

func displayRoot(root string) string {
	if home, err := os.UserHomeDir(); err == nil {
		if rel, relErr := filepath.Rel(home, root); relErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.Join("~", rel)
		}
	}
	return root
}

// statusBarLineCount returns 1 or 2 for a rendered status bar.
func statusBarLineCount(bar string) int {
	if bar == "" {
		return 1
	}
	n := strings.Count(bar, "\n") + 1
	if n < 1 {
		return 1
	}
	if n > 2 {
		return 2
	}
	return n
}

// Called with view.mu held, just like the status bar's other runner accessors.
func (u *UI) workingDirectory() string {
	if runner, ok := u.runner.(interface{ WorkingDirectory() string }); ok {
		if cwd := runner.WorkingDirectory(); cwd != "" {
			return cwd
		}
	}
	return u.root
}

func statusWorkspace(runner Runner, fallback string) (string, string) {
	if source, ok := runner.(interface{ WorkingDirectories() (string, []string) }); ok {
		cwd, dirs := source.WorkingDirectories()
		if len(dirs) > 1 {
			return cwd, fmt.Sprintf(" +%d", len(dirs)-1)
		}
		if cwd != "" {
			return cwd, ""
		}
	} else if source, ok := runner.(interface{ WorkingDirectory() string }); ok {
		if cwd := source.WorkingDirectory(); cwd != "" {
			return cwd, ""
		}
	}
	return fallback, ""
}

func statusBar(provider, model, root string, width int, unicodeEnabled, color bool, contextLabel ...string) string {
	return statusBarWithRemote(provider, model, root, width, unicodeEnabled, color, false, contextLabel...)
}

func statusBarWithRemote(provider, model, root string, width int, unicodeEnabled, color, remote bool, contextLabel ...string) string {
	return statusBarWithRemoteColors(provider, model, root, width, unicodeEnabled, color, remote, magenta, blue, contextLabel...)
}

func statusBarWithRemoteColors(provider, model, root string, width int, unicodeEnabled, color, remote bool, modelColor, workspaceColor string, contextLabel ...string) string {
	return statusBarWithStatuslineHidden(provider, model, root, width, unicodeEnabled, color, remote, nil, modelColor, workspaceColor, contextLabel...)
}

func buildStatusBar(provider, model, root string, unicodeEnabled, color, remote bool, modelColor, workspaceColor string, contextLabel ...string) string {
	// Legacy full-bar builder retained for reference. Production rendering
	// uses renderFilteredStatusBar via renderStatusBarWithPriority so hidden
	// segments and narrow-width priority dropping apply. Order follows
	// priority: remote > mode > model > think > ws > ctx > step > tok.
	if !color {
		parts := []string{}
		if remote {
			parts = append(parts, remoteStatusBadge(false))
		}
		if len(contextLabel) > 3 && contextLabel[3] != "" {
			parts = append(parts, "[MODE "+contextLabel[3]+"]")
		}
		parts = append(parts, provider, "[MODEL "+model+"]")
		if len(contextLabel) > 4 && contextLabel[4] != "" {
			parts = append(parts, "[THINK "+contextLabel[4]+"]")
		}
		parts = append(parts, "[WS "+root+"]")
		if len(contextLabel) > 0 {
			parts = append(parts, "[CTX "+contextLabel[0]+"]")
		}
		if len(contextLabel) > 2 && contextLabel[2] != "" {
			parts = append(parts, "[STEP "+contextLabel[2]+"]")
		}
		if len(contextLabel) > 1 {
			parts = append(parts, "[TOK "+contextLabel[1]+"]")
		}
		return strings.Join(parts, " ")
	}

	segments := []string{}
	if remote {
		segments = append(segments, remoteStatusBadge(true))
	}
	if len(contextLabel) > 3 && contextLabel[3] != "" {
		segments = append(segments, statusSegment("MODE", contextLabel[3], yellow))
	}
	segments = append(segments, statusValue(provider, cyan), statusSegment("MODEL", model, modelColor))
	if len(contextLabel) > 4 && contextLabel[4] != "" {
		segments = append(segments, statusSegment("THINK", contextLabel[4], magenta))
	}
	segments = append(segments, statusSegment("WS", root, workspaceColor))
	if len(contextLabel) > 0 {
		segments = append(segments, statusSegment("CTX", contextLabel[0], green))
	}
	if len(contextLabel) > 2 && contextLabel[2] != "" {
		segments = append(segments, statusSegment("STEP", contextLabel[2], yellow))
	}
	if len(contextLabel) > 1 {
		segments = append(segments, statusSegment("TOK", contextLabel[1], cyan))
	}
	separator := statusSeparatorColored(unicodeEnabled)
	return strings.Join(segments, separator)
}

func statusBarWorkspaceMarginLimit(width int) int {
	if width <= 0 {
		return 0
	}
	return width * 4 / 5
}

// workspaceMinimumPath keeps the last two complete folders and explicitly
// marks any omitted leading folders.
func workspaceMinimumPath(path string, unicodeEnabled bool) string {
	if path == "" {
		return ""
	}
	prefix, parts := workspacePathParts(path)
	if len(parts) <= 2 {
		return filepath.Clean(path)
	}
	separator := string(filepath.Separator)
	return prefix + workspacePathMarker(unicodeEnabled) + separator + strings.Join(parts[len(parts)-2:], separator)
}

func workspacePathParts(path string) (string, []string) {
	if path == "" {
		return "", nil
	}
	separator := string(filepath.Separator)
	clean := filepath.Clean(path)
	prefix := ""
	switch {
	case strings.HasPrefix(clean, "~"+separator):
		prefix = "~" + separator
		clean = strings.TrimPrefix(clean, prefix)
	case filepath.VolumeName(clean) != "":
		vol := filepath.VolumeName(clean)
		clean = strings.TrimPrefix(clean, vol)
		if strings.HasPrefix(clean, separator) {
			prefix = vol + separator
			clean = strings.TrimPrefix(clean, separator)
		} else {
			prefix = vol
		}
	case strings.HasPrefix(clean, separator):
		prefix = separator
		clean = strings.TrimPrefix(clean, separator)
	}
	return prefix, strings.FieldsFunc(clean, func(r rune) bool { return r == filepath.Separator })
}

func workspacePathMarker(unicodeEnabled bool) string {
	if unicodeEnabled {
		return "…"
	}
	return "..."
}

// shortenWorkspacePath distinguishes omitted folders from clipped names.
// Prefer complete trailing folders, then keep the parent and clip the final
// name. Every removed ancestor is represented by an ellipsis directory.
func shortenWorkspacePath(path string, width int, unicodeEnabled bool) string {
	if width <= 0 || visibleWidth(path) <= width {
		return path
	}
	separator := string(filepath.Separator)
	prefix, parts := workspacePathParts(path)
	if len(parts) == 0 {
		return truncateDiffLine(path, width, unicodeEnabled)
	}
	marker := workspacePathMarker(unicodeEnabled)
	decoration := func(index int) string {
		if index > 0 {
			return prefix + marker + separator
		}
		// Preserve the original root for paths whose ancestors are intact.
		return strings.TrimSuffix(filepath.Clean(path), strings.Join(parts, separator))
	}
	for index := 0; index <= len(parts)-2; index++ {
		candidate := decoration(index) + strings.Join(parts[index:], separator)
		if visibleWidth(candidate) <= width {
			return candidate
		}
	}
	base := parts[len(parts)-1]
	if len(parts) >= 2 {
		parent := len(parts) - 2
		start := decoration(parent) + parts[parent] + separator
		available := width - visibleWidth(start)
		// Keep enough room for a visible part of the name and its marker.
		if available >= visibleWidth(marker)+visibleWidth(string([]rune(base)[0])) {
			return start + truncateDiffLine(base, available, unicodeEnabled)
		}
	}
	start := decoration(len(parts) - 1)
	available := width - visibleWidth(start)
	if available > 0 {
		return start + truncateDiffLine(base, available, unicodeEnabled)
	}
	return truncateDiffLine(start, width, unicodeEnabled)
}

func compactStatusBar(labels []string, color, unicodeEnabled, remote bool) string {
	if len(labels) == 0 && !remote {
		return ""
	}
	separator := statusSeparator(unicodeEnabled)
	segments := []string{}
	if remote {
		segments = append(segments, remoteStatusBadge(color))
	}
	mode := ""
	if len(labels) > 3 && labels[3] != "" {
		mode = labels[3]
		if mode == "INTERACTIVE" {
			mode = "INT"
		}
		segments = append(segments, statusSegment("MODE", mode, yellow))
	}
	if len(labels) > 0 {
		segments = append(segments, statusSegment("CTX", labels[0], green))
	}
	if len(labels) > 2 && labels[2] != "" {
		// Keep step progress visible on narrow terminals; token totals are less
		// actionable while a request is running.
		segments = append(segments, statusSegment("STEP", labels[2], yellow))
	} else if len(labels) > 1 {
		segments = append(segments, statusSegment("TOK", labels[1], cyan))
	}
	if !color {
		parts := []string{}
		if remote {
			parts = append(parts, remoteStatusBadge(false))
		}
		if mode != "" {
			parts = append(parts, "[MODE "+mode+"]")
		}
		if len(labels) > 0 {
			parts = append(parts, "[CTX "+labels[0]+"]")
		}
		if len(labels) > 2 && labels[2] != "" {
			parts = append(parts, "[STEP "+labels[2]+"]")
		} else if len(labels) > 1 {
			parts = append(parts, "[TOK "+labels[1]+"]")
		}
		return strings.Join(parts, " ")
	}
	return strings.Join(segments, separator)
}

func remoteStatusBadge(color bool) string {
	if !color {
		return "[REMOTE]"
	}
	return "\x1b[1;30;42m REMOTE " + reset
}

func statusSegment(label, value, color string) string {
	return color + bold + label + reset + " " + color + value + reset
}

func statusValue(value, color string) string {
	return color + bold + value + reset
}

func headerLogo(width int, unicodeEnabled bool) []string {
	banner := qcodeBanner
	if unicodeEnabled {
		banner = qcodeBannerFancy
	}
	for _, line := range banner {
		if width > 0 && visibleWidth(line) > width {
			return []string{"qcode"}
		}
	}
	return banner
}

// gradientLine applies a mono gradient using shades from the banner color palette
func gradientLine(line string) string {
	var result strings.Builder
	visibleChars := 0
	// Count visible characters first
	for _, ch := range line {
		if ch != ' ' {
			visibleChars++
		}
	}

	if visibleChars == 0 {
		return line
	}

	// Apply mono gradient using palette shades
	coloredIndex := 0
	for _, ch := range line {
		if ch == ' ' {
			result.WriteRune(ch)
		} else {
			// Map progress across the lighter portion of the palette.
			progress := float64(coloredIndex) / float64(visibleChars-1)
			start := min(bannerGradientStart, len(bannerColor)-1)
			paletteIndex := start + int(progress*float64(len(bannerColor)-start-1))
			colorCode := bannerColor[paletteIndex]

			result.WriteString(fmt.Sprintf("\x1b[38;5;%dm%c", colorCode, ch))
			coloredIndex++
		}
	}
	return result.String()
}

func terminalSize(out *os.File) (int, int) {
	width, height, err := term.GetSize(int(out.Fd()))
	if err != nil || width <= 0 || height <= 0 {
		return 80, 24
	}
	return width, height
}

func ColorEnabled(out *os.File) bool {
	return os.Getenv("NO_COLOR") == "" && term.IsTerminal(int(out.Fd()))
}

func OutputWidth(out *os.File) int {
	if !term.IsTerminal(int(out.Fd())) {
		return 0
	}
	width, _, err := term.GetSize(int(out.Fd()))
	if err != nil || width <= 0 {
		return 80
	}
	return width
}

func (u *UI) contextLabel() string {
	return contextLabelFor(u.runner)
}

func contextLabelFor(value Runner) string {
	if runner, ok := value.(contextRunner); ok {
		remaining, known, estimated := runner.ContextRemaining()
		if known {
			prefix := ""
			if estimated {
				prefix = "~"
			}
			return fmt.Sprintf("%s%d%% left", prefix, remaining)
		}
	}
	return "unknown"
}

func (u *UI) modeLabel() string {
	return modeLabelFor(u.runner)
}

func modeLabelFor(value Runner) string {
	if controller, ok := value.(skillPlanController); ok && controller.SkillPlanMode() {
		return "SKILL PLAN"
	}
	if controller, ok := value.(planController); ok && controller.PlanMode() {
		return "PLAN"
	}
	if controller, ok := value.(interactiveController); ok && controller.InteractiveMode() && controller.InteractiveAvailable() {
		return "INTERACTIVE"
	}
	return ""
}

// SetRedaction is called during startup before views start writing.
func (u *UI) SetRedaction(p *redaction.Policy) {
	u.termView().SetRedaction(p)
}
func (u *UI) RedactRemote(text string) string { return u.view.redaction.Text(redaction.Remote, text) }
