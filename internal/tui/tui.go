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

	"qcode/internal/config"
	"qcode/internal/prompt"
	"qcode/internal/session"
	"qcode/internal/skills"
	qtheme "qcode/internal/theme"
	"qcode/internal/transcript"
)

const (
	reset  = "\x1b[0m"
	bold   = "\x1b[1m"
	dim    = "\x1b[2m"
	cyan   = "\x1b[36m"
	green  = "\x1b[32m"
	red    = "\x1b[31m"
	yellow = "\x1b[33m"
)

const inputPrompt = cyan + bold + "> " + reset
const planInputPrompt = cyan + bold + "(Plan)> " + reset
const skillPlanInputPrompt = cyan + bold + "(Skill plan)> " + reset

const maxStepsNoticePrefix = "Reached the maximum of "

var qcodeBanner = []string{
	` #####    #####    #####   ######  #######`,
	`##   ##  ##       ##   ##  ##   ## ##     `,
	`##   ##  ##       ##   ##  ##   ## ##     `,
	`## # ##  ##       ##   ##  ##   ## ###### `,
	`##  ###  ##       ##   ##  ##   ## ##     `,
	`##   ##  ##       ##   ##  ##   ## ##     `,
	` ######   #####    #####   ######  #######`,
}

// qcodeBannerFancy is the Unicode banner used when Unicode is enabled
// (QCODE_ASCII=0 or a UTF-8 locale). It uses rounded box-drawing glyphs
// in an ANSI-shadow style plus a gradient-friendly rule so the header
// feels more designed than the plain ASCII fallback above.
var qcodeBannerFancy = []string{
	` ██████╗   ██████╗   ██████╗   ██████╗   ███████╗ `,
	`██╔═══██╗  ██╔════╝  ██╔═══██╗  ██╔══██╗  ██╔════╝`,
	`██║   ██║  ██║       ██║   ██║  ██║  ██║  █████╗  `,
	`██║▄▄ ██║  ██║       ██║   ██║  ██║  ██║  ██╔══╝  `,
	`╚██████╔╝  ╚██████╗  ╚██████╔╝  ██████╔╝  ███████╗`,
	` ╚══▀▀═╝    ╚═════╝   ╚═════╝   ╚═════╝   ╚══════╝`,
	`━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━`,
}

// bannerColor stores the randomly chosen color palette for the banner gradient
var bannerColor = pickBannerColor()

// bannerGradientStart skips the darkest shades so the banner stays readable on
// terminals with dim palettes or low-quality displays.
const bannerGradientStart = 4

// pickBannerColor randomly selects a color palette for the mono gradient
func pickBannerColor() []int {
	// Color palettes: each is a progression from dark to light shades
	palettes := [][]int{
		{23, 24, 25, 26, 31, 37, 43, 49, 50, 51},         // cyan shades
		{17, 18, 19, 20, 21, 56, 57, 93, 129, 201},       // blue/magenta shades
		{22, 28, 34, 40, 46, 83, 120, 157, 194, 231},     // green shades
		{52, 53, 89, 90, 126, 127, 163, 164, 203, 204},   // red/pink shades
		{58, 94, 130, 166, 172, 178, 184, 186, 220, 229}, // yellow/orange shades
		{53, 54, 55, 91, 92, 98, 99, 134, 135, 141},      // purple shades
	}
	// Use a simple hash of current time to pick a palette
	now := time.Now().UnixNano()
	return palettes[int(now)%len(palettes)]
}

type Runner interface {
	Run(context.Context, string) error
}

type verboseRunner interface {
	SetVerbose(bool)
}

type unicodeRunner interface {
	SetUnicode(bool)
}

type modelRunner interface {
	ListModels(context.Context) ([]string, error)
	SetModel(string)
}

type thinkingRunner interface {
	ThinkingCapability() llm.ThinkingCapability
	ThinkingCapabilityFor(string) llm.ThinkingCapability
	SetThinking(string) error
	ThinkingLevel() string
}

type contextRunner interface {
	ContextRemaining() (int, bool, bool)
	RefreshContext(context.Context)
}

type compactionRunner interface {
	Compact(context.Context) (string, error)
}

type sessionRunner interface {
	ResetSession()
}

type maxStepsRunner interface {
	SetMaxSteps(int)
}

type maxStepsReader interface {
	MaxSteps() int
}

// RuntimePreferenceWriter persists preferences changed by the TUI. Provider,
// model, step-limit, statusline, and skills controls save from main; theme and
// interactive preferences can be saved from any tab.
type RuntimePreferenceWriter interface {
	PersistModel(provider, model, thinking string) error
	PersistProvider(provider, model, thinking string) error
	PersistMaxSteps(maxSteps int) error
	PersistInteractive(enabled bool) error
	PersistAutoreview(enabled bool) error
	PersistAutoreviewModel(provider, model string) error
	PersistAutoreviewRuns(runs int) error
	PersistStatuslineHidden(hidden []string) error
	PersistTheme(id string) error
	PersistSelectedSkills(selected, always []string) error
	PersistAllowedAgentModels(entries []config.AllowedAgentModel) error
}

type planController interface {
	PlanMode() bool
	SetPlanMode(bool)
	LatestPlanText() (string, bool)
	ClearLatestPlan()
}

type todoController interface {
	LatestTodoText() (string, bool)
}

type interactiveController interface {
	InteractiveMode() bool
	InteractiveAvailable() bool
	SetInteractiveMode(bool)
}

type autoreviewController interface {
	AutoreviewEnabled() bool
	SetAutoreviewEnabled(bool)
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

type skillRunner interface{ SetSkills([]prompt.SkillSummary) }

type skillAlwaysRunner interface {
	SetSkillsWithContents([]prompt.SkillSummary, map[string]string)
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
	UpdateModel(string, string) error
	SetWaitingForApproval(string, bool)
	Shutdown()
}

type UI struct {
	modelChangeMu        sync.Mutex
	redaction            *redaction.Policy
	observedTaskID       string
	composerReading      bool
	deferredInteractions map[string]bool
	submissionIntent     session.SubmissionIntent
	fixedInput           bool
	inputText            string
	inputLabel           string
	inputPosition        int
	inputDisplay         string
	inputDisplayPosition int
	inputFrame           string
	inputScreenRows      []string
	inputCursorRow       int
	inputCursorColumn    int
	inputTaskRow         int
	inputActivityRow     int
	terminal             *lineedit.Terminal
	display              historyDisplay
	responseWriter       *MarkdownWriter
	commandMenu          slashCommandMenu
	input                *interruptReader
	in                   *os.File
	out                  *os.File
	runner               Runner
	providerNames        []string
	providerKinds        map[string]string
	providerFactory      ProviderFactory
	providerAvailable    ProviderAvailability
	provider             string
	model                string
	providerModels       map[string]string
	providerThinking     map[string]string
	root                 string
	verbose              bool
	width                int
	height               int
	unicode              bool
	viewport             viewport
	rowCache             historyRowCache
	queue                queuePanel
	todo                 todoPanel
	todoArchiving        bool
	statusActive         bool
	statusBarText        string
	startupNotice        string
	startupChoice        bool
	startupSessionID     string
	skills               []prompt.SkillSummary
	skillLocations       []string
	skillCatalogLoader   skillCatalogLoader
	skillBodyLoader      skillBodyLoader
	onSkills             skillChangeFunc
	consultationCursor   uint64
	delegationCursor     uint64
	steeringCursor       uint64 // Guarded by screenMu; persisted with the transcript.
	manager              AgentController
	activeAgent          string
	views                map[string]*agentView
	screenMu             sync.Mutex
	drafts               map[string]string
	approvalMu           sync.Mutex
	approvals            map[string][]*approvalRequest
	questionMu           sync.Mutex
	questions            []*questionRequest
	questionnaireActive  bool           // Guarded by screenMu; blocks queue while answering inline.
	questionPanel        *questionPanel // Guarded by screenMu; sticky multi-question status.
	questionNav          int            // Guarded by screenMu; pending Alt+Left/Right direction.
	modeDecisionMu       sync.Mutex
	modeDecisions        []*modeDecisionRequest
	tabMu                sync.Mutex
	pendingTab           int
	pendingClosures      map[string]bool // Guarded by tabMu; applied by the UI goroutine.
	agentEventsDone      chan struct{}
	uiEvents             chan struct{}
	presentationMu       sync.Mutex
	presentationSubs     map[uint64]chan struct{}
	nextPresentationSub  uint64
	presentationSequence uint64
	taskIndicatorText    string
	demoPrompts          []string
	demoPromptDelay      time.Duration
	demoQueueDelay       time.Duration
	runtimePreferences   RuntimePreferenceWriter
	memoStore            memoStore
	persistence          *sessionPersistence
	statuslineHidden     []string
	autoreviewEnabled    bool   // Guarded by screenMu; AR badge when true.
	autoreviewProvider   string // Guarded by screenMu; reviewer backend.
	autoreviewModel      string // Guarded by screenMu; reviewer model.
	autoreviewReviewerID string // Guarded by screenMu; reusable reviewer tab.
	autoreviewRuns       int    // Guarded by screenMu; max reviewer passes per change. Zero means use the default.
	autoreviewRound      int    // Guarded by screenMu; 0 idle, N means reviewer pass N is in flight.
	themeMu              sync.RWMutex
	themePalette         qtheme.Palette
	remoteService        RemoteService
	remoteLogin          *RemoteLogin
	remoteQR             []string
	remoteQRFile         string
	remoteLoginTimer     *time.Timer
	remoteMenuMu         sync.Mutex
	remoteMenuActive     bool
	remoteMenuWake       bool

	commandViewActive     bool // Guarded by screenMu; modal command owns the transcript area.
	commandViewStatusRows int  // Keep the modal footer stable while agent status changes.
}

// SetSkillCatalog configures the optional /skill selector.
func (u *UI) SetSkillCatalog(skills []prompt.SkillSummary, onChange skillChangeFunc) {
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	u.skills = append([]prompt.SkillSummary(nil), skills...)
	u.onSkills = onChange
}

// SetSkillLocations configures the directories shown by /skill before its
// selector. Missing directories are intentionally retained in this list.
func (u *UI) SetSkillLocations(locations []string) {
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	u.skillLocations = append([]string(nil), locations...)
}

// SetSkillCatalogLoader defers skill discovery until /skill needs the catalog.
// The loader may refresh the catalog on each command invocation.
func (u *UI) SetSkillCatalogLoader(loader skillCatalogLoader) {
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	u.skillCatalogLoader = loader
}

// SetSkillBodyLoader provides full SKILL.md bodies for always-load skills.
// It is consulted when the user promotes a skill to always-load.
func (u *UI) SetSkillBodyLoader(loader skillBodyLoader) {
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	u.skillBodyLoader = loader
}

func (u *UI) ensureSkillCatalog() bool {
	u.screenMu.Lock()
	loader := u.skillCatalogLoader
	onSkills := u.onSkills
	u.screenMu.Unlock()
	if loader == nil {
		return true
	}
	summaries, err := loader()
	if err != nil {
		u.printSystemMessage(yellow + "Cannot discover skills: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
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
		terminal:         t,
		display:          display,
		responseWriter:   responseWriter,
		commandMenu:      slashCommandMenu{out: t, color: ColorEnabled(out), width: width},
		input:            input,
		in:               in,
		out:              out,
		runner:           runner,
		provider:         provider,
		model:            model,
		providerModels:   map[string]string{provider: model},
		providerThinking: make(map[string]string),
		root:             root,
		width:            width,
		height:           height,
		unicode:          unicodeEnabled,
		themePalette:     qtheme.Default(),
		views:            make(map[string]*agentView),
		drafts:           make(map[string]string),
		approvals:        make(map[string][]*approvalRequest),
		uiEvents:         make(chan struct{}, 1),
		presentationSubs: make(map[uint64]chan struct{}),
	}
	display.history.onChange = u.signalPresentation
	display.ui = u
	t.AutoCompleteCallback = u.completeSlashCommand
	input.setPageHandler(u.showPage)
	input.setScrollHandler(u.showScroll)
	input.setHistoryBoundaryHandler(u.showHistoryBoundary)
	u.terminal.SubmitOnTab = func(line string) bool {
		u.observeComposerTask()
		return u.composerReading && u.observedTaskID != "" && strings.TrimSpace(line) != "" && !strings.HasPrefix(strings.TrimSpace(line), "/")
	}
	u.deferredInteractions = make(map[string]bool)
	u.terminal.SubmitOnEscape = func() bool { return true }
	u.terminal.KeyHandler = func(key rune) bool {
		if key == '\x0f' { // Ctrl+O
			u.toggleActivityDetails()
			return true
		}
		u.observeComposerTask()
		return u.handlePendingPanelKey(key)
	}
	input.setQueueHandler(u.toggleQueuePanel)
	input.setTodoHandler(u.toggleTodoPanel)
	input.setTabHandler(u.requestTabSwitch)
	u.SetRunner(runner)
	return u
}

func (u *UI) Writer() io.Writer { return u.display }

func (u *UI) ResponseWriter() io.Writer { return u.responseWriter }

func (u *UI) readLine() (string, error) {
	return u.terminal.ReadLine()
}

func (u *UI) printExitMessage() {
	p := u.persistence
	if p == nil {
		return
	}
	failed, saved := p.SaveStatus()
	if failed {
		fmt.Fprint(u.out, "\r\nSession save failed. See the error above.\r\n")
		return
	}
	if !saved {
		fmt.Fprint(u.out, "\r\nNo new conversation to save.\r\n")
		return
	}
	fmt.Fprint(u.out, u.themeOutput(exitMessage(ColorEnabled(u.out))))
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
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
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
	response := NewMarkdownWriter(display, ColorEnabled(u.out), u.width)
	response.SetRedaction(u.redaction)
	response.SetUnicode(u.unicode)
	response.EnableDiffs()
	return &agentView{id: id, provider: provider, model: model, display: display, response: response}
}

func (u *UI) SetAgentSkillHandler(id string, onChange func(names, always []string)) {
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	if view := u.views[id]; view != nil {
		view.onSkills = onChange
		if id == u.activeAgent {
			u.onSkills = onChange
		}
	}
}

func (u *UI) RemoveAgentView(id string) {
	u.screenMu.Lock()
	delete(u.views, id)
	delete(u.drafts, id)
	u.screenMu.Unlock()
	u.approvalMu.Lock()
	for _, request := range u.approvals[id] {
		select {
		case request.result <- approvalResult{err: context.Canceled}:
		default:
		}
	}
	delete(u.approvals, id)
	u.approvalMu.Unlock()
	u.questionMu.Lock()
	keptQuestions := u.questions[:0]
	for _, request := range u.questions {
		if request.agentID == id {
			select {
			case request.result <- questionResult{err: context.Canceled}:
			default:
			}
		} else {
			keptQuestions = append(keptQuestions, request)
		}
	}
	u.questions = keptQuestions
	u.questionMu.Unlock()
	u.modeDecisionMu.Lock()
	keptDecisions := u.modeDecisions[:0]
	for _, request := range u.modeDecisions {
		if request.agentID != id {
			keptDecisions = append(keptDecisions, request)
		}
	}
	u.modeDecisions = keptDecisions
	u.modeDecisionMu.Unlock()
}

func (u *UI) SetAgentManager(manager AgentController) {
	u.screenMu.Lock()
	u.manager = manager
	u.screenMu.Unlock()
	u.startAgentEvents(manager)
}

func (u *UI) startAgentEvents(manager AgentController) {
	u.tabMu.Lock()
	u.pendingClosures = nil
	u.tabMu.Unlock()
	if manager == nil {
		return
	}
	u.agentEventsDone = make(chan struct{})
	u.installStartObserver(manager)
	go u.watchAgentEvents(manager.Events())
}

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
	u.screenMu.Lock()
	label := u.setRunnerLocked(runner)
	u.screenMu.Unlock()
	u.applyRunnerPresentation(runner, label)
}

func (u *UI) setRunnerLocked(runner Runner) string {
	u.runner = runner
	if controller, ok := runner.(skillPlanController); ok && controller.SkillPlanMode() {
		u.inputLabel = skillPlanInputPrompt
	} else if controller, ok := runner.(planController); ok && controller.PlanMode() {
		u.inputLabel = planInputPrompt
	} else {
		u.inputLabel = inputPrompt
	}
	return u.inputLabel
}

func (u *UI) applyRunnerPresentation(runner Runner, label string) {
	if u.terminal != nil {
		u.terminal.SetPrompt(label)
	}
	u.screenMu.Lock()
	verbose, unicode := u.verbose, u.unicode
	u.screenMu.Unlock()
	if configurable, ok := runner.(verboseRunner); ok {
		configurable.SetVerbose(verbose)
	}
	if configurable, ok := runner.(unicodeRunner); ok {
		configurable.SetUnicode(unicode)
	}
}

// VerboseEnabled reports whether detailed action traces are enabled. Agent
// factories use it so agents created after startup mirror the current setting.
func (u *UI) VerboseEnabled() bool {
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	return u.verbose
}

// applyVerbose propagates the current verbose setting to every live agent.
// Without this, background agents keep the trace logger's verbose default and
// print raw start/finish spans even when /verbose is off.
func (u *UI) applyVerbose() {
	u.screenMu.Lock()
	verbose := u.verbose
	manager := u.manager
	runner := u.runner
	u.screenMu.Unlock()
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
	u.startupNotice = message
	u.startupChoice = requireChoice
}

// SetRuntimePreferenceWriter enables persistence for interactive preferences.
func (u *UI) SetRuntimePreferenceWriter(writer RuntimePreferenceWriter) {
	u.screenMu.Lock()
	u.runtimePreferences = writer
	u.screenMu.Unlock()
}

// SetTheme selects a terminal palette without persisting it. Startup uses the
// configured value; the /theme command applies and saves interactive choices.
func (u *UI) SetTheme(id string) error {
	palette, ok := qtheme.Lookup(id)
	if !ok {
		return fmt.Errorf("unknown theme %q", id)
	}
	u.setThemePalette(palette)
	return nil
}

func (u *UI) setThemePalette(palette qtheme.Palette) {
	u.themeMu.Lock()
	u.themePalette = palette
	u.themeMu.Unlock()
	u.screenMu.Lock()
	u.statusBarText = ""
	u.inputFrame = ""
	if u.fixedInput {
		u.paintFixedLocked(0)
	} else if u.statusActive {
		u.repaintActiveLocked(0)
		u.drawStatusBarLocked()
	}
	u.screenMu.Unlock()
	u.signalPresentation()
}

func (u *UI) currentTheme() qtheme.Palette {
	u.themeMu.RLock()
	defer u.themeMu.RUnlock()
	if u.themePalette.ID == "" {
		return qtheme.Default()
	}
	return u.themePalette
}

func (u *UI) outputTheme() qtheme.Palette {
	if u.out == nil || !ColorEnabled(u.out) {
		return qtheme.Default()
	}
	return u.currentTheme()
}

func (u *UI) themeOutput(text string) string {
	if u.out == nil || !ColorEnabled(u.out) {
		return text
	}
	return qtheme.TransformANSI(text, u.currentTheme())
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

func (u *UI) themedSelectorWriter() io.Writer {
	return themeWriter{out: u.terminal, palette: u.currentTheme(), color: u.out != nil && ColorEnabled(u.out), width: u.width}
}

// SetDemoPromptScript configures prompts that are injected into the line
// editor after the interactive UI starts. It is used only by --demo to make
// the asynchronous prompt queue visible in a deterministic recording.
func (u *UI) SetDemoPromptScript(prompts []string, firstDelay, queueDelay time.Duration) {
	u.demoPrompts = append([]string(nil), prompts...)
	u.demoPromptDelay = firstDelay
	u.demoQueueDelay = queueDelay
}

func (u *UI) Run(ctx context.Context) error {
	defer u.clearRemoteLogin()
	if u.runner == nil {
		return fmt.Errorf("terminal UI has no agent runner")
	}
	if !term.IsTerminal(int(u.in.Fd())) || !term.IsTerminal(int(u.out.Fd())) {
		u.shutdownAgentManager()
		return fmt.Errorf("interactive mode requires a terminal. Use `qcode prompt` for one-shot mode")
	}
	if runner, ok := u.runner.(contextRunner); ok {
		runner.RefreshContext(ctx)
	}
	state, err := term.MakeRaw(int(u.in.Fd()))
	if err != nil {
		u.shutdownAgentManager()
		return fmt.Errorf("enable terminal mode: %w", err)
	}
	defer func() {
		u.terminal.SetBracketedPasteMode(false)
		u.teardownStatusBar()
		_ = term.Restore(int(u.in.Fd()), state)
		u.printExitMessage()
	}()
	u.terminal.SetBracketedPasteMode(true)
	if u.manager != nil {
		defer func() { u.shutdownAgentManager(); u.closeSession() }()
	}
	u.input.start()
	u.fixedInput = true
	u.inputLabel = u.currentInputPrompt()
	u.terminal.SetPrompt(u.inputLabel)
	u.terminal.RenderInput = u.renderInput
	u.setupStatusBar()
	stopResize := u.watchResize()
	defer stopResize()
	stopTaskIndicator := u.watchTaskIndicator()
	defer stopTaskIndicator()
	stopSessions := u.watchSessions()
	defer stopSessions()

	u.printHeader()
	if u.startupNotice != "" {
		u.printSystemMessage(yellow + u.startupNotice + reset)
	}
	if u.startupChoice {
		continued, choiceErr := u.readChoice("[c] Continue without sandbox  [l] Leave > ")
		if choiceErr != nil {
			if choiceErr == io.EOF {
				return nil
			}
			return choiceErr
		}
		if !continued {
			return nil
		}
	}
	if id := u.startupSessionID; id != "" {
		if err := u.restoreSession(id); err != nil {
			return fmt.Errorf("cannot resume saved session: %w", err)
		}
		u.activateRestoredTab()
		if _, err := u.persistence.store.LoadMetadata(id); err != nil {
			u.printSystemMessage("Session metadata: " + err.Error())
		}
	}
	stopDemoScript := u.startDemoPromptScript(ctx)
	defer stopDemoScript()
	for {
		u.handlePendingAgentClosures()
		u.handlePendingTabSwitch()
		// Checkpoint on the existing saver; input and tab changes must not
		// wait for serialization or a synchronous disk flush.
		u.requestSessionSave()
		u.handlePendingApproval(ctx)
		if u.handlePendingQuestions(ctx) {
			continue
		}
		u.handlePendingModeDecision(ctx)
		u.observedTaskID = ""
		if u.manager != nil {
			if summary, err := u.manager.Summary(u.activeAgent); err == nil {
				u.observedTaskID = summary.ActiveTaskID
			}
		}
		u.composerReading = true
		line, err := u.readLine()
		u.composerReading = false
		if u.terminal.SubmissionKey == 27 {
			u.deferredInteractions[u.activeAgent] = false
			u.rememberDraft(line)
			continue
		}
		u.submissionIntent = session.IntentAutomatic
		if u.terminal.SubmissionKey == '\t' {
			u.submissionIntent = session.IntentQueue
		}
		u.commandMenu.dismiss(u.out)
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		u.tabMu.Lock()
		tabPending := u.pendingTab != 0
		u.tabMu.Unlock()
		trimmedMemo := strings.TrimSpace(line)
		if trimmedMemo == "/memo" || strings.HasPrefix(trimmedMemo, "/memo ") || strings.HasPrefix(trimmedMemo, "/memo\t") {
			u.handleMemoCommand(ctx, trimmedMemo)
			continue
		}
		if !tabPending {
			u.screenMu.Lock()
			u.drafts[u.activeAgent] = ""
			u.screenMu.Unlock()
		}
		fullLine := line
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		u.clearRemoteLogin()
		if line == "/resume" || strings.HasPrefix(line, "/resume ") {
			fields := strings.Fields(line)
			if len(fields) > 2 {
				u.printSystemMessage(yellow + "Usage: /resume [session-id]" + reset)
			} else if len(fields) == 2 {
				u.resumeSessionID(fields[1])
			} else {
				u.resumeSession()
			}
			continue
		}
		historyFields := strings.Fields(line)
		if len(historyFields) > 0 && historyFields[0] == "/history" {
			fields := historyFields
			if len(fields) != 1 {
				u.printSystemMessage(yellow + "Usage: /history" + reset)
			} else {
				u.showHistory(ctx)
			}
			continue
		}
		// Slash commands and the synchronous runner echo here. Manager
		// prompts are echoed when the agent starts engaging with them, so
		// steered and queued text stays out of the transcript while pending.
		if u.manager == nil || strings.HasPrefix(line, "/") {
			u.echoLine(u.activeAgent, fullLine)
		}
		u.resetPage()
		switch u.dispatchCommand(ctx, line) {
		case commandHandled:
			continue
		case commandExit:
			return nil
		}
		u.responseWriter.ResetDiffs()
		started := time.Now()
		if u.manager != nil {
			err = u.runActiveTask(ctx, fullLine)
			if err != nil {
				transcript.PrintNotice(u.display, formatAgentError(err.Error()))
			}
			continue
		}
		taskCtx, cancel := context.WithCancel(ctx)
		u.input.setCancel(cancel)
		var outputTokens *int
		var modelDuration time.Duration
		if runner, ok := u.runner.(interface {
			RunWithUsage(context.Context, string) (*int, time.Duration, error)
		}); ok {
			outputTokens, modelDuration, err = runner.RunWithUsage(taskCtx, fullLine)
		} else {
			err = u.runActiveTask(taskCtx, fullLine)
		}
		u.input.setCancel(nil)
		cancel()
		u.drawStatusBar()
		if errors.Is(err, context.Canceled) {
			transcript.PrintNotice(u.display, "Cancelled")
		} else if err != nil {
			transcript.PrintNotice(u.display, formatAgentError(err.Error()))
		} else {
			completedAt := time.Now()
			transcript.PrintNotice(u.display, formatCompletedMessage(completedAt.Sub(started), completedAt, outputTokens, modelDuration))
		}
	}
}

func formatAgentError(message string) string {
	if strings.HasPrefix(message, maxStepsNoticePrefix) {
		return message
	}
	return "error: " + message
}

func (u *UI) startDemoPromptScript(ctx context.Context) func() {
	if len(u.demoPrompts) == 0 || u.input == nil {
		return func() {}
	}
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for index, prompt := range u.demoPrompts {
			delay := u.demoQueueDelay
			if index == 0 {
				delay = u.demoPromptDelay
			}
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return
			case <-done:
				timer.Stop()
				return
			}
			key := "\r"
			if index > 0 {
				key = "\t"
			}
			u.input.inject([]byte(strings.TrimSpace(prompt) + key))
		}
	}()
	return func() {
		close(done)
		<-stopped
	}
}

func (u *UI) readChoice(prompt string) (bool, error) {
	u.terminal.SetPrompt(yellow + prompt + reset)
	defer u.terminal.SetPrompt(inputPrompt)
	for {
		line, err := u.readLine()
		if err != nil {
			return false, err
		}
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "c", "continue", "y", "yes":
			return true, nil
		case "l", "leave", "n", "no", "":
			return false, nil
		default:
			u.printSystemMessage(yellow + "Enter c to continue or l to leave." + reset)
		}
	}
}

// ApproveDirectory implements the interactive callback used by sandboxed file
// tools and request_directory_access.
func (u *UI) ApproveDirectory(ctx context.Context, requested, proposed string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	u.resetPage()
	u.printSystemMessage(yellow + "Additional directory access requested: " + sanitizeDiffLine(requested, "<ESC>") + reset)
	u.terminal.SetPrompt(yellow + "Directory to grant (Enter for " + sanitizeDiffLine(u.redaction.Text(redaction.Terminal, proposed), "<ESC>") + "): " + reset)
	line, err := u.readLine()
	u.terminal.SetPrompt(inputPrompt)
	if u.terminal.SubmissionKey == 27 {
		return "", false, errQuestionDeferred
	}
	if err != nil {
		return "", false, err
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	selected := strings.TrimSpace(line)
	if selected == "" {
		selected = proposed
	}
	if !filepath.IsAbs(selected) {
		u.screenMu.Lock()
		cwd := u.workingDirectory()
		u.screenMu.Unlock()
		selected = filepath.Join(cwd, selected)
	}
	sensitive := false
	if home, homeErr := os.UserHomeDir(); homeErr == nil && pathContainsForUI(selected, home) {
		sensitive = true
		u.printSystemMessage(yellow + bold + "Warning: this grant exposes your home directory or an ancestor containing it." + reset)
	}
	u.terminal.SetPrompt(yellow + "Grant read/write access to " + sanitizeDiffLine(selected, "<ESC>") + " for this session? [y/N] " + reset)
	answer, err := u.readLine()
	u.terminal.SetPrompt(inputPrompt)
	if u.terminal.SubmissionKey == 27 {
		return "", false, errQuestionDeferred
	}
	if err != nil {
		return "", false, err
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	approved := strings.EqualFold(strings.TrimSpace(answer), "y") || strings.EqualFold(strings.TrimSpace(answer), "yes")
	if approved && sensitive {
		u.terminal.SetPrompt(yellow + bold + "Confirm broad home access by typing YES: " + reset)
		confirmation, confirmErr := u.readLine()
		u.terminal.SetPrompt(inputPrompt)
		if u.terminal.SubmissionKey == 27 {
			return "", false, errQuestionDeferred
		}
		if confirmErr != nil {
			return "", false, confirmErr
		}
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		approved = strings.TrimSpace(confirmation) == "YES"
	}
	return selected, approved, nil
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
			u.printSystemMessage(yellow + err.Error() + reset)
			return
		}
		u.discardActiveTodo()
		u.setInputModePrompt(false)
		u.drawTabBar()
		u.drawStatusBar()
		u.responseWriter.ResetDiffs()
		u.printSystemMessage(green + "New session started; previous context cleared." + reset)
		return
	}
	resetter, ok := u.runner.(sessionRunner)
	if !ok {
		u.printSystemMessage(yellow + "Starting a new session is unavailable." + reset)
		return
	}
	resetter.ResetSession()
	u.discardActiveTodo()
	u.setInputModePrompt(false)
	u.drawStatusBar()
	u.responseWriter.ResetDiffs()
	u.printSystemMessage(green + "New session started; previous context cleared." + reset)
}

const compactHint = "\nType /compact show to inspect the compacted context."

func (u *UI) compactConversation(ctx context.Context) {
	if u.manager != nil {
		submission, err := u.manager.SubmitCompact(u.activeAgent)
		if err != nil {
			transcript.PrintNotice(u.display, "Conversation compaction failed: "+err.Error())
			return
		}
		if submission.QueuePosition == 0 {
			transcript.PrintNotice(u.display, "Compacting conversation...")
		}
		u.updateActiveCancellation()
		u.drawTaskIndicator()
		return
	}
	runner, ok := u.runner.(compactionRunner)
	if !ok {
		transcript.PrintNotice(u.display, "Conversation compaction is unavailable.")
		return
	}
	transcript.PrintNotice(u.display, "Compacting conversation...")
	result, err := runner.Compact(ctx)
	u.drawStatusBar()
	if err != nil {
		transcript.PrintNotice(u.display, "Conversation compaction failed: "+err.Error())
		return
	}
	transcript.PrintNotice(u.display, result+compactHint)
}

// openCodeGoBackendChanged reports whether switching models crosses an
// OpenCode Go wire protocol (chat/completions vs messages vs responses).
// Other providers use one protocol, so model switches there never warn.
func openCodeGoBackendChanged(provider, oldModel, newModel string) bool {
	if provider != "opencode-go" {
		return false
	}
	if oldModel == "" || oldModel == newModel {
		return false
	}
	return llm.OpenCodeGoRoute(oldModel) != llm.OpenCodeGoRoute(newModel)
}

func (u *UI) currentModel() string {
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	return u.model
}

func (u *UI) chooseModel(ctx context.Context) {
	if !u.activeAgentConfigurable() {
		return
	}
	runner, ok := u.runner.(modelRunner)
	if !ok {
		u.printSystemMessage(yellow + "Model selection is unavailable." + reset)
		return
	}
	fetchCtx, cancel := context.WithCancel(ctx)
	u.input.setCancel(cancel)
	u.showTransientStatus(dim + "Waiting for models...  Ctrl+C to cancel" + reset)
	models, err := runner.ListModels(fetchCtx)
	u.input.setCancel(nil)
	cancel()
	u.clearTransientStatus()
	if errors.Is(err, context.Canceled) {
		u.printSystemMessage(yellow + "Model selection cancelled." + reset)
		return
	}
	if err != nil {
		u.printSystemMessage(yellow + "Unable to list models: " + err.Error() + reset)
		return
	}
	if len(models) == 0 {
		u.printSystemMessage(dim + "The provider returned no models." + reset)
		return
	}
	visible := u.height - 6
	if visible > 12 {
		visible = 12
	}
	if visible < 3 {
		visible = 3
	}
	var selected, level, modelQuery string
	for {
		u.input.setRaw(true)
		u.beginRawSelector()
		var result selectorResult
		var selectErr error
		selected, result, modelQuery, selectErr = selectModelWithQuery(u.input, u.themedSelectorWriter(), models, u.currentModel(), modelQuery, visible, u.width, ColorEnabled(u.out))
		u.input.setRaw(false)
		u.endRawSelector()
		if selectErr != nil {
			u.printSystemMessage(yellow + "Unable to select model: " + selectErr.Error() + reset)
			return
		}
		if result != selectorAccepted {
			return
		}
		var selectedThinking, back bool
		level, selectedThinking, back, err = u.selectThinkingLevelWithBack(ctx, runner, selected, visible)
		if err != nil {
			u.printSystemMessage(yellow + "Unable to select thinking level: " + err.Error() + reset)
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
	u.modelChangeMu.Lock()
	defer u.modelChangeMu.Unlock()
	if !u.configureActive(func() error {
		runner.SetModel(selected)
		if thinking, ok := runner.(thinkingRunner); ok {
			return thinking.SetThinking(level)
		}
		return nil
	}) {
		return
	}
	if u.manager != nil {
		if err := u.manager.UpdateModel(u.activeAgent, selected); err != nil {
			u.printSystemMessage(yellow + err.Error() + reset)
			return
		}
		u.screenMu.Lock()
		if view := u.views[u.activeAgent]; view != nil {
			view.model = selected
		}
		u.screenMu.Unlock()
	}
	if tracker, ok := u.runner.(contextRunner); ok {
		if !u.configureActive(func() error { tracker.RefreshContext(ctx); return nil }) {
			return
		}
	}
	oldModel, provider := u.model, u.provider
	u.screenMu.Lock()
	u.model = selected
	u.screenMu.Unlock()
	u.persistModelPreference(provider, selected, level)
	u.drawStatusBar()
	message := fmt.Sprintf("%sModel: %s", green, selected)
	if level != "" {
		message += interfaceGlyph(u.unicode, " · thinking: ", " | thinking: ") + level
	}
	u.printSystemMessage(message + reset)
	if openCodeGoBackendChanged(u.providerKind(provider), oldModel, selected) {
		u.printSystemMessage(yellow + "History kept. This model uses a different backend than the previous one, so the next request may fail — if it does, run /new to start fresh." + reset)
	}
}

func (u *UI) setModelCommand(ctx context.Context, fields []string) {
	if len(fields) < 2 || len(fields) > 3 {
		u.printSystemMessage(yellow + "Usage: /model <model> [thinking]" + reset)
		return
	}
	if !u.activeAgentConfigurable() {
		return
	}
	runner, ok := u.runner.(modelRunner)
	if !ok {
		u.printSystemMessage(yellow + "Model selection is unavailable." + reset)
		return
	}
	fetchCtx, cancel := context.WithCancel(ctx)
	u.input.setCancel(cancel)
	defer u.input.setCancel(nil)
	defer cancel()
	u.showTransientStatus(dim + "Waiting for models...  Ctrl+C to cancel" + reset)
	models, err := runner.ListModels(fetchCtx)
	u.clearTransientStatus()
	if errors.Is(err, context.Canceled) {
		u.printSystemMessage(yellow + "Model selection cancelled." + reset)
		return
	}
	if err != nil {
		u.printSystemMessage(yellow + "Unable to list models: " + err.Error() + reset)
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
		u.printSystemMessage(yellow + "Unknown model: " + sanitizeDiffLine(fields[1], "<ESC>") + reset)
		return
	}
	level := ""
	if len(fields) == 3 {
		thinking, ok := runner.(thinkingRunner)
		if !ok {
			u.printSystemMessage(yellow + "Thinking configuration is unavailable." + reset)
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
			u.printSystemMessage(yellow + "Unsupported thinking level: " + sanitizeDiffLine(fields[2], "<ESC>") + reset)
			return
		}
	}
	u.modelChangeMu.Lock()
	defer u.modelChangeMu.Unlock()
	if !u.configureActive(func() error {
		runner.SetModel(fields[1])
		if thinking, ok := runner.(thinkingRunner); ok {
			return thinking.SetThinking(level)
		}
		return nil
	}) {
		return
	}
	if u.manager != nil {
		if err := u.manager.UpdateModel(u.activeAgent, fields[1]); err != nil {
			u.printSystemMessage(yellow + err.Error() + reset)
			return
		}
	}
	oldModel, provider := u.model, u.provider
	u.screenMu.Lock()
	u.model = fields[1]
	if view := u.views[u.activeAgent]; view != nil {
		view.model = fields[1]
	}
	u.screenMu.Unlock()
	u.persistModelPreference(provider, fields[1], level)
	if tracker, ok := u.runner.(contextRunner); ok {
		if !u.configureActive(func() error { tracker.RefreshContext(ctx); return nil }) {
			return
		}
	}
	u.drawStatusBar()
	u.printSystemMessage(green + "Model: " + sanitizeDiffLine(fields[1], "<ESC>") + reset)
	if openCodeGoBackendChanged(u.providerKind(provider), oldModel, fields[1]) {
		u.printSystemMessage(yellow + "History kept. This model uses a different backend than the previous one, so the next request may fail — if it does, run /new to start fresh." + reset)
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
	if u.input != nil {
		previous := u.input.swapCancel(cancel)
		defer u.input.setCancel(previous)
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
	u.input.setRaw(true)
	u.beginRawSelector()
	levels := capability.Levels
	if withDefault {
		levels = append([]string{ModelDefaultThinking}, levels...)
		if current == "" {
			current = ModelDefaultThinking
		}
	}
	selected, accepted, back, err := selectThinkingWithBack(u.input, u.themedSelectorWriter(), levels, current, visible, u.width, ColorEnabled(u.out))
	if selected == ModelDefaultThinking {
		selected = ""
	}
	u.input.setRaw(false)
	u.endRawSelector()
	if err != nil || !accepted {
		return "", false, back, err
	}
	return selected, true, false, nil
}

func (u *UI) expandDiff(fields []string) {
	if len(fields) > 2 {
		u.printSystemMessage(yellow + "Usage: /diff [number]" + reset)
		return
	}
	number := 0
	if len(fields) == 2 {
		parsed, err := strconv.Atoi(fields[1])
		if err != nil || parsed < 1 {
			u.printSystemMessage(yellow + "Usage: /diff [number]" + reset)
			return
		}
		number = parsed
	}
	requested, total, ok := u.responseWriter.WriteStoredDiff(number)
	if ok {
		return
	}
	if total == 0 {
		u.printSystemMessage(dim + "No diffs are available from the latest run." + reset)
		return
	}
	u.printSystemMessage(fmt.Sprintf("%sDiff %d not found; available diffs: 1-%d.%s", yellow, requested, total, reset))
}

func (u *UI) updateMaxSteps(fields []string) {
	if u.manager != nil {
		if summary, err := u.manager.Summary(u.activeAgent); err == nil && summary.Status == session.StatusClosing {
			u.printSystemMessage(yellow + "Agent is closing." + reset)
			return
		}
	}
	if len(fields) == 1 {
		if reader, ok := u.runner.(maxStepsReader); ok {
			u.printSystemMessage(fmt.Sprintf("%sMax steps: %d%s", green, reader.MaxSteps(), reset))
			return
		}
		u.printSystemMessage(yellow + "Maximum model steps are unavailable." + reset)
		return
	}
	if len(fields) != 2 {
		u.printSystemMessage(yellow + "Usage: /maxsteps <positive integer>" + reset)
		return
	}
	maxSteps, err := strconv.Atoi(fields[1])
	if err != nil || maxSteps <= 0 {
		u.printSystemMessage(yellow + "Usage: /maxsteps <positive integer>" + reset)
		return
	}
	runner, ok := u.runner.(maxStepsRunner)
	if !ok {
		u.printSystemMessage(yellow + "Maximum model steps are unavailable." + reset)
		return
	}
	if !u.configureActive(func() error { runner.SetMaxSteps(maxSteps); return nil }) {
		return
	}
	u.persistMaxStepsPreference(maxSteps)
	u.printSystemMessage(fmt.Sprintf("%sMax steps: %d%s", green, maxSteps, reset))
}

func (u *UI) persistModelPreference(provider, model, thinking string) {
	u.rememberProviderModel(provider, model, thinking)
	writer, main := u.runtimePreferenceTarget()
	if writer == nil || !main {
		return
	}
	if err := writer.PersistModel(provider, model, thinking); err != nil {
		u.printSystemMessage(yellow + "Warning: unable to persist model preference: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
	}
}

// RememberProviderModel records the last-used model/thinking for a provider.
// It is used to restore the association when switching providers.
func (u *UI) RememberProviderModel(provider, model, thinking string) {
	if provider == "" || model == "" {
		return
	}
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	if u.providerModels == nil {
		u.providerModels = make(map[string]string)
	}
	if u.providerThinking == nil {
		u.providerThinking = make(map[string]string)
	}
	u.providerModels[provider] = model
	if thinking == "" {
		delete(u.providerThinking, provider)
	} else {
		u.providerThinking[provider] = thinking
	}
}

func (u *UI) rememberProviderModel(provider, model, thinking string) {
	u.RememberProviderModel(provider, model, thinking)
}

func (u *UI) rememberedProviderModel(provider string) (string, string, bool) {
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	if u.providerModels == nil {
		return "", "", false
	}
	model, ok := u.providerModels[provider]
	if !ok || model == "" {
		return "", "", false
	}
	thinking := ""
	if u.providerThinking != nil {
		thinking = u.providerThinking[provider]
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
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	if u.providerModels == nil {
		u.providerModels = make(map[string]string)
	}
	if u.providerThinking == nil {
		u.providerThinking = make(map[string]string)
	}
	activeProvider, activeModel := u.provider, u.model
	for provider, model := range models {
		if provider == "" || model == "" {
			continue
		}
		if provider == activeProvider {
			continue
		}
		u.providerModels[provider] = model
	}
	for provider, level := range thinking {
		if provider == "" {
			continue
		}
		if provider == activeProvider {
			continue
		}
		if level == "" {
			delete(u.providerThinking, provider)
		} else {
			u.providerThinking[provider] = level
		}
	}
	if activeProvider != "" && activeModel != "" {
		if _, ok := u.providerModels[activeProvider]; !ok {
			u.providerModels[activeProvider] = activeModel
		}
	}
}

func (u *UI) persistMaxStepsPreference(maxSteps int) {
	writer, main := u.runtimePreferenceTarget()
	if writer == nil || !main {
		return
	}
	if err := writer.PersistMaxSteps(maxSteps); err != nil {
		u.printSystemMessage(yellow + "Warning: unable to persist max steps preference: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
	}
}

func (u *UI) persistInteractivePreference(enabled bool) {
	writer, _ := u.runtimePreferenceTarget()
	if writer == nil {
		return
	}
	if err := writer.PersistInteractive(enabled); err != nil {
		u.printSystemMessage(yellow + "Warning: unable to persist interactive preference: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
	}
}

func (u *UI) runtimePreferenceTarget() (RuntimePreferenceWriter, bool) {
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	// A UI without an agent manager is the legacy single/main-agent mode.
	main := u.manager == nil || u.activeAgent == "main"
	return u.runtimePreferences, main
}

func (u *UI) handlePlanCommand(ctx context.Context, fields []string) {
	if len(fields) > 2 {
		u.printSystemMessage(yellow + "Usage: /plan [off|show|act]" + reset)
		return
	}
	controller, ok := u.runner.(planController)
	if !ok {
		u.printSystemMessage(yellow + "Plan mode is unavailable." + reset)
		return
	}
	if len(fields) == 2 && fields[1] == "show" {
		plan, exists := controller.LatestPlanText()
		if !exists {
			u.printSystemMessage(yellow + "No complete plan is available. Ask qcode to submit a plan first." + reset)
			return
		}
		if err := u.showPlanView(ctx, plan); err != nil && !errors.Is(err, context.Canceled) {
			u.printSystemMessage(yellow + "Unable to show plan: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
		}
		return
	}
	if !u.activeAgentConfigurable() {
		return
	}
	setPrompt := func(plan bool) {
		u.setInputModePrompt(plan)
		u.drawStatusBar()
	}
	switch {
	case len(fields) == 1:
		if !controller.PlanMode() {
			if !u.configureActive(func() error { controller.ClearLatestPlan(); return nil }) {
				return
			}
		}
		if !u.configureActive(func() error { controller.SetPlanMode(true); return nil }) {
			return
		}
		setPrompt(true)
		u.printSystemMessage(green + "Plan mode enabled; workspace mutation tools are unavailable." + reset)
	case fields[1] == "off":
		if !u.configureActive(func() error { controller.SetPlanMode(false); return nil }) {
			return
		}
		setPrompt(false)
		u.printSystemMessage(green + "Plan mode disabled." + reset)
	case fields[1] == "act":
		plan, exists := controller.LatestPlanText()
		if !exists {
			u.printSystemMessage(yellow + "No complete plan is available. Ask qcode to submit a plan first." + reset)
			return
		}
		if u.manager == nil {
			u.printSystemMessage(yellow + "Plan execution requires the interactive agent manager." + reset)
			return
		}
		if !u.configureActive(func() error { controller.SetPlanMode(false); return nil }) {
			return
		}
		setPrompt(false)
		implementation := "Implement the approved plan below. Do not re-plan. If a required assumption is invalid, stop and explain before changing files.\n\n" + plan
		if _, err := u.manager.Submit(u.activeAgent, implementation); err != nil {
			if !u.configureActive(func() error { controller.SetPlanMode(true); return nil }) {
				return
			}
			setPrompt(true)
			u.printSystemMessage(yellow + "Unable to start plan implementation: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
			return
		}
		u.printSystemMessage(green + "Plan approved; implementation started." + reset)
	default:
		u.printSystemMessage(yellow + "Usage: /plan [off|show|act]" + reset)
	}
}

func (u *UI) handleTodoCommand(ctx context.Context, fields []string) {
	if len(fields) != 2 || fields[1] != "show" {
		u.printSystemMessage(yellow + "Usage: /todo show" + reset)
		return
	}
	controller, ok := u.runner.(todoController)
	if !ok {
		u.printSystemMessage(yellow + "Todo is unavailable." + reset)
		return
	}
	todo, exists := controller.LatestTodoText()
	if !exists {
		u.printSystemMessage(yellow + "No todo list yet. Ask qcode to track multi-step work with its todo tools first." + reset)
		return
	}
	if err := u.showTodoView(ctx, todo); err != nil && !errors.Is(err, context.Canceled) {
		u.printSystemMessage(yellow + "Unable to show todo: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
	}
}

func (u *UI) handleInteractiveCommand(fields []string) {
	controller, ok := u.runner.(interactiveController)
	if !ok {
		u.printSystemMessage(yellow + "Interactive questions are unavailable." + reset)
		return
	}
	if len(fields) == 1 {
		state := "off"
		if controller.InteractiveMode() {
			state = "on"
			if !controller.InteractiveAvailable() {
				state += " (unavailable in this run)"
			}
		}
		u.printSystemMessage("Interactive questions: " + state)
		return
	}
	if len(fields) != 2 || fields[1] != "on" && fields[1] != "off" {
		u.printSystemMessage(yellow + "Usage: /interactive [on|off]" + reset)
		return
	}
	if !u.activeAgentConfigurable() {
		return
	}
	enabled := fields[1] == "on"
	if !u.configureActive(func() error { controller.SetInteractiveMode(enabled); return nil }) {
		return
	}
	u.persistInteractivePreference(enabled)
	u.drawStatusBar()
	message := "Interactive questions " + fields[1] + "."
	if fields[1] == "on" && !controller.InteractiveAvailable() {
		message += " Questions are unavailable in this run."
	}
	u.printSystemMessage(green + message + reset)
}

func (u *UI) handleSkillPlanCommand(ctx context.Context, fields []string) {
	controller, ok := u.runner.(skillPlanController)
	if !ok {
		u.printSystemMessage(yellow + "Skill Plan mode is unavailable." + reset)
		return
	}
	if len(fields) == 2 && fields[1] == "show" {
		draft, exists := controller.LatestSkillDraftText()
		if !exists {
			u.printSystemMessage(yellow + "No complete skill draft is available. Describe the skill and let qcode prepare one first." + reset)
			return
		}
		if err := u.showSkillPlanView(ctx, draft); err != nil && !errors.Is(err, context.Canceled) {
			u.printSystemMessage(yellow + "Unable to show skill draft: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
		}
		return
	}
	if !u.activeAgentConfigurable() {
		return
	}
	setPrompt := func(enabled bool) {
		u.setSkillPlanInputPrompt(enabled)
		u.drawStatusBar()
	}
	switch {
	case len(fields) == 1:
		if !controller.SkillPlanMode() {
			if !u.configureActive(func() error { controller.ClearLatestSkillDraft(); return nil }) {
				return
			}
		}
		if !u.configureActive(func() error { controller.SetSkillPlanMode(true); return nil }) {
			return
		}
		setPrompt(true)
		u.printSystemMessage(green + "Skill Plan mode enabled; describe your rough idea. Files cannot be changed until you approve a draft with /skillplan create." + reset)
	case len(fields) == 2 && fields[1] == "off":
		if !u.configureActive(func() error { controller.SetSkillPlanMode(false); return nil }) {
			return
		}
		setPrompt(false)
		u.printSystemMessage(green + "Skill Plan mode disabled." + reset)
	case len(fields) == 2 && fields[1] == "create":
		name, location, content, exists := controller.LatestSkillDraftParts()
		if !exists {
			u.printSystemMessage(yellow + "No complete skill draft is available. Describe the skill and let qcode prepare one first." + reset)
			return
		}
		path, err := skills.Create(u.root, location, name, content)
		if err != nil {
			u.printSystemMessage(yellow + "Unable to create skill: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
			return
		}
		if !u.configureActive(func() error { controller.SetSkillPlanMode(false); return nil }) {
			return
		}
		setPrompt(false)
		u.skills = nil
		u.printSystemMessage(green + "Skill created at " + sanitizeDiffLine(path, "<ESC>") + ". Use /skill to refresh and enable it." + reset)
	case len(fields) >= 2 && fields[1] != "off" && fields[1] != "show" && fields[1] != "create":
		if u.manager == nil {
			u.printSystemMessage(yellow + "Starting a guided skill draft requires the interactive agent manager." + reset)
			return
		}
		if !u.configureActive(func() error { controller.ClearLatestSkillDraft(); return nil }) {
			return
		}
		if !u.configureActive(func() error { controller.SetSkillPlanMode(true); return nil }) {
			return
		}
		setPrompt(true)
		intention := strings.Join(fields[1:], " ")
		if _, err := u.manager.Submit(u.activeAgent, intention); err != nil {
			if !u.configureActive(func() error { controller.SetSkillPlanMode(false); return nil }) {
				return
			}
			setPrompt(false)
			u.printSystemMessage(yellow + "Unable to start skill planning: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
			return
		}
		u.printSystemMessage(green + "Skill Plan mode enabled; guided skill design started." + reset)
	default:
		u.printSystemMessage(yellow + "Usage: /skillplan [off|show|create|<rough intention>]" + reset)
	}
}

func (u *UI) setInputModePrompt(plan bool) {
	label := inputPrompt
	if plan {
		label = planInputPrompt
	}
	if u.terminal != nil {
		u.terminal.SetPrompt(label)
	}
	u.screenMu.Lock()
	u.inputLabel = label
	u.paintFixedLocked(0)
	u.screenMu.Unlock()
}

func (u *UI) setSkillPlanInputPrompt(enabled bool) {
	label := inputPrompt
	if enabled {
		label = skillPlanInputPrompt
	}
	if u.terminal != nil {
		u.terminal.SetPrompt(label)
	}
	u.screenMu.Lock()
	u.inputLabel = label
	u.paintFixedLocked(0)
	u.screenMu.Unlock()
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

// showTransientStatus writes a carriage-return-anchored line that history
// treats as unfinished output, so it never becomes committed transcript.
// It keeps fetch feedback visible without leaking into the output window.
// Callers must clear it with clearTransientStatus before opening a raw
// selector (which bypasses display history) or when no further display
// write would clear it.
func (u *UI) showTransientStatus(message string) {
	if u.display == nil {
		return
	}
	_, _ = io.WriteString(u.display, "\r"+message)
}

func (u *UI) clearTransientStatus() {
	if u.display == nil {
		return
	}
	_, _ = io.WriteString(u.display, "\r\x1b[2K")
}

// printSystemMessage separates status and command feedback from surrounding
// conversation so it remains easy to scan in both the terminal and history.
func (u *UI) printSystemMessage(message string) {
	u.printMessage(transcript.NewGroup(u.display), message)
}

func (u *UI) printMessage(out io.Writer, message string) {
	if !transcript.Grouped(u.display) {
		fmt.Fprintf(out, "\n%s\n\n", message)
		return
	}
	if !strings.HasSuffix(message, "\n") {
		message += "\n"
	}
	fmt.Fprint(out, message)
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

func (u *UI) completeSlashCommand(line string, pos int, key rune) (string, int, bool) {
	if u.fixedInput {
		if key == '\t' {
			if completed, completedPos, ok := completeSlashSubcommand(line, pos); ok {
				u.rememberDraft(completed)
				return completed, completedPos, true
			}
			matches := matchingSlashCommands(line)
			if len(matches) > 0 {
				return matches[0].name, len(matches[0].name), true
			}
		}
		return line, pos, false
	}
	if key == '\t' {
		if completed, completedPos, ok := completeSlashSubcommand(line, pos); ok {
			u.commandMenu.updateForLine(completed)
			u.rememberDraft(completed)
			return completed, completedPos, true
		}
		matches := matchingSlashCommands(line)
		if len(matches) == 0 {
			u.commandMenu.updateForLine(line)
			return line, pos, false
		}
		completed := matches[0].name
		u.commandMenu.updateForLine(completed)
		u.rememberDraft(completed)
		return completed, len(completed), true
	}
	if key < 32 || key >= 0xd800 || pos < 0 || pos > len(line) {
		return line, pos, false
	}
	inserted := string(key)
	newLine := line[:pos] + inserted + line[pos:]
	u.commandMenu.updateForLine(newLine)
	u.rememberDraft(newLine)
	return newLine, pos + len(inserted), true
}

func (u *UI) rememberDraft(line string) {
	if u.manager == nil {
		return
	}
	u.screenMu.Lock()
	if u.drafts[u.activeAgent] != line {
		u.drafts[u.activeAgent] = line
		u.signalPresentation()
	}
	u.screenMu.Unlock()
}

func (u *UI) printCommandHelp(arguments []string) {
	color := u.out != nil && ColorEnabled(u.out)
	if len(arguments) == 0 {
		out := transcript.NewGroup(u.display)
		for _, command := range slashCommands {
			line := fmt.Sprintf("%-8s %s", command.name, command.description)
			if color {
				line = fmt.Sprintf("%s%-8s%s %s%s%s", cyan, command.name, reset, dim, command.description, reset)
			}
			fmt.Fprintln(out, wrapANSI(line, u.width, "         "))
		}
		return
	}
	if len(arguments) != 1 {
		u.printSystemMessage(yellow + "Usage: /help [command]" + reset)
		return
	}
	command, ok := findSlashCommand(arguments[0])
	if !ok {
		u.printSystemMessage(yellow + "Unknown command: " + sanitizeDiffLine(arguments[0], "<ESC>") + ". Use /help to list commands." + reset)
		return
	}

	style := func(code, text string) string {
		if !color {
			return text
		}
		return code + text + reset
	}
	lines := []string{
		style(bold+cyan, command.usage),
		style(dim, command.description),
	}
	if len(command.arguments) > 0 {
		lines = append(lines, "", style(bold+yellow, "Arguments"))
		argumentWidth := 0
		for _, argument := range command.arguments {
			argumentWidth = max(argumentWidth, visibleWidth(argument.name))
		}
		for _, argument := range command.arguments {
			label := fmt.Sprintf("%-*s", argumentWidth+2, argument.name)
			lines = append(lines, "  "+style(cyan, label)+style(dim, argument.description))
		}
	}
	if len(command.examples) > 0 {
		lines = append(lines, "", style(bold+yellow, "Examples"))
		for _, example := range command.examples {
			lines = append(lines, "  "+style(green, example))
		}
	}
	wrapped := make([]string, 0, len(lines))
	for _, line := range lines {
		wrapped = append(wrapped, wrapANSI(line, u.width, "  "))
	}
	u.printSystemMessage(strings.Join(wrapped, "\n"))
}

func (u *UI) printHeader() {
	fmt.Fprint(u.display, "\r\n")
	colorEnabled := ColorEnabled(u.out)
	for _, line := range headerLogo(u.width, u.unicode) {
		if colorEnabled {
			fmt.Fprintf(u.display, "%s%s%s\r\n", bold, gradientLine(line), reset)
		} else {
			fmt.Fprintf(u.display, "%s\r\n", line)
		}
	}
	fmt.Fprintf(u.display, "\r\n")
	u.printTip()
	if !u.statusActive {
		fmt.Fprintf(u.display, "%s\r\n", u.statusBar())
	}
}

func displayRoot(root string) string {
	if home, err := os.UserHomeDir(); err == nil {
		if rel, relErr := filepath.Rel(home, root); relErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.Join("~", rel)
		}
	}
	return root
}

func (u *UI) setupStatusBar() {
	if u.height < 4 {
		return
	}
	u.statusActive = true
	// Start the full-screen layout from a clean viewport. CSI 2J clears the
	// visible screen without erasing the terminal's scrollback history.
	fmt.Fprint(u.out, "\x1b[2J\x1b[H")
	u.resetStatusLayout()
}

func (u *UI) resetStatusLayout() {
	if !u.statusActive {
		return
	}
	// Reserve tabs and the latest prompt above the scrolling output.
	u.screenMu.Lock()
	start := u.latestPromptStartLocked()
	fmt.Fprintf(u.out, "\x1b[%d;%dr\x1b[%d;1H", start, u.statusScrollBottomLocked(), start)
	u.screenMu.Unlock()
	u.drawTabBar()
	u.drawStatusBar()
}

// clearVisibleTranscript clears the visible conversation and redraws the
// header. The fixed renderer diffs against inputScreenRows, so the cached
// frame must be invalidated; otherwise a raw 2J leaves unchanged rows blank
// because later paints skip them. It also exits history browsing so a stale
// anchor cannot leave the fresh view paused, and clears the pinned prompt for
// the active agent.
func (u *UI) clearVisibleTranscript() {
	if u.display != nil {
		u.display.Clear()
	}
	if u.responseWriter != nil {
		u.responseWriter.ResetDiffs()
	}
	u.screenMu.Lock()
	activeID := u.activeAgent
	u.inputFrame = ""
	if v := u.activeViewportLocked(); v != nil {
		v.browsing = false
		v.anchor = historyPosition{}
	}
	u.screenMu.Unlock()
	if clearer, ok := u.manager.(latestPromptClearer); ok && activeID != "" {
		clearer.ClearLatestPrompt(activeID)
		u.signalPresentation()
		u.requestSessionSave()
	}
	if !u.fixedInput && u.terminal != nil {
		fmt.Fprint(u.terminal, "\x1b[2J\x1b[H")
	}
	u.resetStatusLayout()
	u.printHeader()
}

func (u *UI) drawStatusBar() {
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	u.drawStatusBarLocked()
}

func (u *UI) drawStatusBarLocked() {
	u.renderStatusBarLocked(true)
}

func (u *UI) refreshStatusBar() {
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	u.renderStatusBarLocked(false)
}

func (u *UI) renderStatusBarLocked(force bool) {
	if !u.statusActive && !u.commandViewActive && !u.fixedInput {
		return
	}
	bar := u.statusBar()
	if u.height < 5 {
		// Tiny terminals keep a single status line to preserve a valid
		// scroll region; the overflow line is dropped.
		bar = strings.Split(bar, "\n")[0]
	}
	if u.commandViewActive {
		// Selectors retain cursor-relative rows. Keep their scroll boundary
		// fixed when background work changes status-line wrapping.
		lines := strings.Split(bar, "\n")
		count := u.statusLinesLocked()
		lines = lines[:min(count, len(lines))]
		for len(lines) < count {
			lines = append(lines, "")
		}
		bar = strings.Join(lines, "\n")
	}
	if !force && bar == u.statusBarText {
		return
	}
	oldCount := statusBarLineCount(u.statusBarText)
	newCount := statusBarLineCount(bar)
	if u.fixedInput && !u.commandViewActive {
		if u.input != nil {
			u.input.mu.Lock()
			raw := u.input.raw
			u.input.mu.Unlock()
			if raw {
				return
			}
		}
		if u.inputFrame == "" || len(u.inputScreenRows) != u.height+1 || newCount != oldCount || u.height < 3 {
			u.paintFixedLocked(0)
			return
		}
		rows := append([]string(nil), u.inputScreenRows...)
		for i, line := range strings.Split(bar, "\n") {
			rows[u.height-newCount+1+i] = line
		}
		u.writeFixedScreenLocked(rows, u.inputCursorRow, u.inputCursorColumn)
		u.statusBarText = bar
		return
	}
	if u.statusBarText != "" && newCount != oldCount {
		// The footer grew or shrank: move the scroll region so history
		// never scrolls under the status lines.
		bottom := u.height - 1 - newCount
		if bottom < 2 {
			bottom = 2
		}
		start := u.latestPromptStartLocked()
		fmt.Fprintf(u.out, "\x1b[%d;%dr\x1b[%d;1H", start, bottom, start)
	}
	u.statusBarText = bar
	lines := strings.Split(bar, "\n")
	start := u.height - len(lines) + 1
	palette := u.currentTheme()
	color := ColorEnabled(u.out)
	fmt.Fprint(u.out, "\x1b[s\x1b[?7l")
	for i, line := range lines {
		line = renderThemeStatusBarLine(line, u.width, palette, color)
		fmt.Fprintf(u.out, "\x1b[%d;1H\x1b[2K%s", start+i, line)
	}
	// Clear a freed row when shrinking from two lines to one so the old
	// second line does not linger above the new single line.
	if oldCount > len(lines) {
		for row := start - (oldCount - len(lines)); row < start; row++ {
			fmt.Fprintf(u.out, "\x1b[%d;1H\x1b[2K", row)
		}
	}
	fmt.Fprint(u.out, "\x1b[?7h\x1b[u")
	if u.commandViewActive {
		u.drawCommandViewHintLocked()
	}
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

// statusLinesLocked reports how many footer rows status occupies. Heights
// below 5 force a single line to preserve a valid scroll region.
func (u *UI) statusLinesLocked() int {
	if u.height < 5 {
		return 1
	}
	if u.commandViewActive {
		return max(1, u.commandViewStatusRows)
	}
	return statusBarLineCount(u.statusBar())
}

// statusScrollBottomLocked returns the bottom row of the scrolling region.
func (u *UI) statusScrollBottomLocked() int {
	bottom := u.height - 1 - u.statusLinesLocked()
	if bottom < 2 {
		bottom = 2
	}
	return bottom
}

// statusTaskRowLocked returns the row directly above status for the task
// indicator and navigation messages.
func (u *UI) statusTaskRowLocked() int {
	return u.height - u.statusLinesLocked()
}

// statusScrollBottom is the locking version for callers without screenMu.
func (u *UI) statusScrollBottom() int {
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	bottom := u.height - 1 - u.statusLinesLocked()
	if bottom < 2 {
		bottom = 2
	}
	return bottom
}

func (u *UI) statusBar() string {
	remote := false
	if u.remoteService != nil {
		remote = u.remoteService.Status().Running
	}
	bar := statusBarWithStatuslineHidden(u.provider, u.model, u.redaction.Text(redaction.Terminal, displayRoot(u.workingDirectory())), u.width, u.unicode, ColorEnabled(u.out), remote, u.statuslineHidden, magenta, blue, u.contextLabel(), u.usageLabel(), u.stepsLabel(), u.modeLabel(), u.thinkingLabel())
	return u.withAutoreviewPrefix(bar)
}

// Called with screenMu held, just like the status bar's other runner accessors.
func (u *UI) workingDirectory() string {
	if runner, ok := u.runner.(interface{ WorkingDirectory() string }); ok {
		if cwd := runner.WorkingDirectory(); cwd != "" {
			return cwd
		}
	}
	return u.root
}

func (u *UI) teardownStatusBar() {
	if !u.statusActive {
		return
	}
	u.statusActive = false
	// Restore full-screen scrolling and clear the reserved footer rows before
	// returning control to the invoking shell.
	start := u.height - statusBarLineCount(u.statusBarText)
	if start < 1 {
		start = 1
	}
	fmt.Fprintf(u.out, "\x1b[r\x1b[%d;1H\x1b[J", start)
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

// workspaceMinimumPath keeps the last two complete folders and explicitly
// marks any omitted leading folders.
func workspaceMinimumPath(path string, unicodeEnabled bool) string {
	prefix, parts := workspacePathParts(path)
	if len(parts) <= 2 {
		return filepath.Clean(path)
	}
	separator := string(filepath.Separator)
	return prefix + workspacePathMarker(unicodeEnabled) + separator + strings.Join(parts[len(parts)-2:], separator)
}

func workspacePathParts(path string) (string, []string) {
	separator := string(filepath.Separator)
	clean := filepath.Clean(path)
	prefix := ""
	if strings.HasPrefix(clean, "~"+separator) {
		prefix = "~" + separator
		clean = strings.TrimPrefix(clean, prefix)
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

func (u *UI) resetPage() {
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	v := u.activeViewportLocked()
	if v.browsing {
		v.browsing = false
		u.repaintActiveLocked(0)
		u.signalPresentation()
	}
}

func (u *UI) showPage(direction int) {
	u.commandMenu.reset()
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	if u.fixedInput && u.activeQueueLocked().expanded && len(u.queuedPromptsLocked()) > 0 {
		u.paintFixedLocked(direction)
		return
	}
	if u.fixedInput && u.activeTodoLocked().expanded {
		if items, _, _, ok := u.todoSnapshotLocked(); ok && len(items) > 0 && !todoAllDone(items) {
			u.paintFixedLocked(direction)
			return
		}
	}
	previous := *u.activeViewportLocked()
	u.repaintActiveLocked(direction)
	if *u.activeViewportLocked() != previous {
		u.signalPresentation()
	}
}

// showScroll moves the output buffer by a single row while history browsing
// is active. Direction follows showPage: positive scrolls toward older
// output, negative toward newer output. It returns true when the arrow key is
// consumed for scrolling. When the view is live, or when a modal panel owns
// Up/Down, it returns false so the key keeps operating on the prompt area.
func (u *UI) showScroll(direction int) bool {
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	if u.commandViewActive {
		return false
	}
	if u.fixedInput {
		if queue := u.activeQueueLocked(); queue.expanded && len(u.queuedPromptsLocked()) > 0 {
			return false
		}
	} else if !u.statusActive || u.terminal == nil {
		return false
	}
	if u.display == nil {
		return false
	}
	v := u.activeViewportLocked()
	if !v.browsing {
		return false
	}
	rows := u.renderHistoryRowsLocked(u.displaySnapshotLocked(false))
	if len(rows) == 0 {
		return false
	}
	size := v.visibleRows
	if size <= 0 {
		size = max(1, u.height-6)
	}
	previous := *v
	v.scroll(rows, size, direction)
	if *v == previous {
		// Already at the oldest row: stay paused and keep the key from
		// reaching prompt history or the cursor.
		return true
	}
	u.commandMenu.reset()
	u.repaintActiveLocked(0)
	u.signalPresentation()
	return true
}

func (u *UI) showHistoryBoundary(beginning bool) bool {
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	v := u.activeViewportLocked()
	if u.display == nil {
		return false
	}
	rows := u.renderHistoryRowsLocked(u.displaySnapshotLocked(false))
	if v.atBottom(rows) {
		if v.browsing {
			v.browsing = false
			u.repaintActiveLocked(0)
			u.signalPresentation()
		}
		return false
	}
	u.commandMenu.reset()
	v.browsing = beginning
	if beginning {
		v.anchor = rows[0].position
	}
	u.repaintActiveLocked(0)
	u.signalPresentation()
	return true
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

// Refresh the composer when its task finishes or starts from idle. Retain an
// observed busy task's identity if another task replaces it, so a submission
// cannot silently steer the next queued task.
func (u *UI) observeComposerTask() {
	if !u.composerReading || u.manager == nil {
		return
	}
	if summary, err := u.manager.Summary(u.activeAgent); err == nil {
		if summary.ActiveTaskID == "" || u.observedTaskID == "" {
			u.observedTaskID = summary.ActiveTaskID
		}
	}
}

// SetRedaction is called during startup before views start writing.
func (u *UI) SetRedaction(p *redaction.Policy) {
	u.redaction = p
	if u.responseWriter != nil {
		u.responseWriter.SetRedaction(p)
	}
	for _, v := range u.views {
		v.response.SetRedaction(p)
	}
}
func (u *UI) RedactRemote(text string) string { return u.redaction.Text(redaction.Remote, text) }
