package tui

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"qcode/internal/redaction"
	"qcode/internal/session"
	qtheme "qcode/internal/theme"
	"qcode/internal/transcript"
)

// terminalViewHost is the collaborator contract consumed by TerminalView.
// Methods may be called with TerminalView.mu held and must not re-acquire it.
type terminalViewHost interface {
	Manager() AgentController
	ActiveAgentID() string
	Runner() Runner
	ActiveView() *agentView
	Views() map[string]*agentView
	DisplaySummaries() []session.Summary
	StatusLabels() panelFields
	InputController() *InputController
	RemoteLoginRows(width, height int) []string
	HasRemoteLogin() bool
	RemoteLoginHeading(row string) string
	SignalPresentation()
	RequestSessionSave()
	SaveStatus() (failed, saved bool)
}

// TerminalView owns terminal output I/O, theme palettes, fixed-screen layout
// and row diffing, status bar & task indicator rendering, modal raw-selector
// regions, history viewport/scrollback, and resize handling.
type TerminalView struct {
	hostMu sync.RWMutex
	host   terminalViewHost

	// mu serializes screen geometry, fixed-screen buffers, active viewport,
	// and terminal writes. Lock order: mu -> history / terminal.
	mu sync.Mutex

	out       *os.File
	width     int
	height    int
	unicode   bool
	redaction *redaction.Policy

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
	toastMessage         string
	toastUntil           time.Time
	panel                panelFields
	inputActivityRow     int
	busyTipIndex         int
	busyTipSince         time.Time
	busyTipShown         bool
	busyTipSeeded        bool
	busyTipAdvanced      bool

	display        historyDisplay
	responseWriter *MarkdownWriter
	commandMenu    slashCommandMenu
	viewport       viewport
	rowCache       historyRowCache
	queue          queuePanel
	todo           todoPanel
	todoArchiving  bool

	statusActive               bool
	statusBarText              string
	statuslineHidden           []string
	taskIndicatorText          string
	listActions, listLeaveHint string
	commandViewActive          bool // Guarded by mu; modal command owns the transcript area.

	themeMu      sync.RWMutex
	themePalette qtheme.Palette
}

// NewTerminalView creates a standalone TerminalView bound to host.
func NewTerminalView(out *os.File, width, height int, unicode bool, host terminalViewHost) *TerminalView {
	v := &TerminalView{
		host:         host,
		out:          out,
		width:        width,
		height:       height,
		unicode:      unicode,
		themePalette: qtheme.Default(),
	}
	return v
}

func (v *TerminalView) SetHost(host terminalViewHost) {
	v.hostMu.Lock()
	v.host = host
	v.hostMu.Unlock()
}

func (v *TerminalView) ensureHost(host terminalViewHost) *TerminalView {
	v.hostMu.Lock()
	if v.host == nil {
		v.host = host
	}
	v.hostMu.Unlock()
	return v
}

func (v *TerminalView) currentHost() terminalViewHost {
	v.hostMu.RLock()
	host := v.host
	v.hostMu.RUnlock()
	return host
}

func (v *TerminalView) Lock()   { v.mu.Lock() }
func (v *TerminalView) Unlock() { v.mu.Unlock() }

func (v *TerminalView) Out() *os.File                   { return v.out }
func (v *TerminalView) Width() int                      { return v.width }
func (v *TerminalView) Height() int                     { return v.height }
func (v *TerminalView) Unicode() bool                   { return v.unicode }
func (v *TerminalView) FixedInput() bool                { return v.fixedInput }
func (v *TerminalView) Display() historyDisplay         { return v.display }
func (v *TerminalView) ResponseWriter() *MarkdownWriter { return v.responseWriter }
func (v *TerminalView) Redaction() *redaction.Policy    { return v.redaction }

func (v *TerminalView) ColorEnabled() bool {
	return v.out != nil && ColorEnabled(v.out)
}

func (v *TerminalView) inputCtrl() *InputController {
	if host := v.currentHost(); host != nil {
		return host.InputController()
	}
	return nil
}

func (v *TerminalView) manager() AgentController {
	if host := v.currentHost(); host != nil {
		return host.Manager()
	}
	return nil
}

func (v *TerminalView) activeAgentID() string {
	if host := v.currentHost(); host != nil {
		return host.ActiveAgentID()
	}
	return ""
}

func (v *TerminalView) activeView() *agentView {
	if host := v.currentHost(); host != nil {
		return host.ActiveView()
	}
	return nil
}

func (v *TerminalView) views() map[string]*agentView {
	if host := v.currentHost(); host != nil {
		return host.Views()
	}
	return nil
}

func (v *TerminalView) signalPresentation() {
	if host := v.currentHost(); host != nil {
		host.SignalPresentation()
	}
}

func (v *TerminalView) requestSessionSave() {
	if host := v.currentHost(); host != nil {
		host.RequestSessionSave()
	}
}

// SetTheme selects a terminal palette without persisting it.
func (v *TerminalView) SetTheme(id string) error {
	palette, ok := qtheme.Lookup(id)
	if !ok {
		return fmt.Errorf("unknown theme %q", id)
	}
	v.SetThemePalette(palette)
	return nil
}

func (v *TerminalView) SetThemePalette(palette qtheme.Palette) {
	v.themeMu.Lock()
	v.themePalette = palette
	v.themeMu.Unlock()
	v.mu.Lock()
	v.statusBarText = ""
	v.inputFrame = ""
	if v.fixedInput {
		v.PaintFixedLocked(0)
	} else if v.statusActive {
		v.RepaintActiveLocked(0)
		v.DrawStatusBarLocked()
	}
	v.mu.Unlock()
	v.signalPresentation()
}

func (v *TerminalView) CurrentTheme() qtheme.Palette {
	v.themeMu.RLock()
	defer v.themeMu.RUnlock()
	if v.themePalette.ID == "" {
		return qtheme.Default()
	}
	return v.themePalette
}

func (v *TerminalView) OutputTheme() qtheme.Palette {
	if !v.ColorEnabled() {
		return qtheme.Default()
	}
	return v.CurrentTheme()
}

func (v *TerminalView) ThemeOutput(text string) string {
	if !v.ColorEnabled() {
		return text
	}
	return qtheme.TransformANSI(text, v.CurrentTheme())
}

func (v *TerminalView) ThemedSelectorWriter() io.Writer {
	var out io.Writer
	if ctrl := v.inputCtrl(); ctrl != nil {
		out = ctrl.Terminal()
	}
	return selectorWriter{themeWriter{out: out, palette: v.CurrentTheme(), color: v.ColorEnabled(), width: v.width}, v}
}

func (v *TerminalView) SetRedaction(p *redaction.Policy) {
	v.redaction = p
	if v.responseWriter != nil {
		v.responseWriter.SetRedaction(p)
	}
	for _, view := range v.views() {
		view.response.SetRedaction(p)
	}
}

func (v *TerminalView) SetInputPromptLabel(label string) {
	if ctrl := v.inputCtrl(); ctrl != nil {
		ctrl.SetPrompt(label)
	}
	v.mu.Lock()
	v.inputLabel = label
	v.PaintFixedLocked(0)
	v.mu.Unlock()
}

// ShowTransientStatus writes a carriage-return-anchored line that history
// treats as unfinished output, so it never becomes committed transcript.
func (v *TerminalView) ShowTransientStatus(message string) {
	if v.display == nil {
		return
	}
	_, _ = io.WriteString(v.display, "\r"+message)
}

func (v *TerminalView) ClearTransientStatus() {
	if v.display == nil {
		return
	}
	_, _ = io.WriteString(v.display, "\r\x1b[2K")
}

// ShowToast replaces the execution row briefly without writing to history.
func (v *TerminalView) ShowToast(message string) {
	if !v.fixedInput {
		v.PrintSystemMessage(green + message + reset)
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.showToastLocked(message, time.Now())
}

func (v *TerminalView) showToastLocked(message string, now time.Time) {
	v.toastMessage = sanitizeDiffLine(strings.ReplaceAll(v.redaction.Text(redaction.Terminal, message), "\t", " "), "<ESC>")
	v.toastUntil = now.Add(2 * time.Second)
	v.DrawFixedTaskIndicatorLocked(now)
}

func (v *TerminalView) toastPrefix() string { return interfaceGlyph(v.unicode, "✓ ", "[OK] ") }

func (v *TerminalView) clearToastLocked() {
	v.toastMessage = ""
	v.toastUntil = time.Time{}
}

// PrintSystemMessage separates status and command feedback from surrounding
// conversation so it remains easy to scan in both the terminal and history.
func (v *TerminalView) PrintSystemMessage(message string) {
	v.mu.Lock()
	display := v.display
	v.mu.Unlock()
	if display == nil {
		return
	}
	v.PrintMessage(transcript.NewGroup(display), message)
}

func (v *TerminalView) PrintMessage(out io.Writer, message string) {
	v.mu.Lock()
	display := v.display
	v.mu.Unlock()
	if !transcript.Grouped(display) {
		fmt.Fprintf(out, "\n%s\n\n", message)
		return
	}
	if !strings.HasSuffix(message, "\n") {
		message += "\n"
	}
	fmt.Fprint(out, message)
}

func (v *TerminalView) PrintHeader() {
	fmt.Fprint(v.display, "\r\n")
	colorEnabled := v.ColorEnabled()
	for _, line := range headerLogo(v.width, v.unicode) {
		if colorEnabled {
			fmt.Fprintf(v.display, "%s%s%s\r\n", bold, gradientLine(line), reset)
		} else {
			fmt.Fprintf(v.display, "%s\r\n", line)
		}
	}
	// One short joke below the banner's bottom line; skipped entirely
	// when it does not fit the terminal width.
	if joke := formatStartupJoke(startupJoke(), v.width, colorEnabled); joke != "" {
		fmt.Fprintf(v.display, "%s\r\n", joke)
	}
	fmt.Fprintf(v.display, "\r\n")
	if !v.statusActive {
		fmt.Fprintf(v.display, "%s\r\n", v.StatusBar())
	}
}

func (v *TerminalView) PrintExitMessage() {
	host := v.currentHost()
	if host == nil {
		return
	}
	failed, saved := host.SaveStatus()
	if failed {
		fmt.Fprint(v.out, "\r\nSession save failed. See the error above.\r\n")
		return
	}
	if !saved {
		fmt.Fprint(v.out, "\r\nNo new conversation to save.\r\n")
		return
	}
	fmt.Fprint(v.out, v.ThemeOutput(exitMessage(v.ColorEnabled())))
}

func (v *TerminalView) SetupStatusBar() {
	if v.height < 4 {
		return
	}
	v.statusActive = true
	// Start the full-screen layout from a clean viewport. CSI 2J clears the
	// visible screen without erasing the terminal's scrollback history.
	fmt.Fprint(v.out, "\x1b[2J\x1b[H")
	v.ResetStatusLayout()
}

func (v *TerminalView) ResetStatusLayout() {
	if !v.statusActive {
		return
	}
	// Reserve tabs and the latest prompt above the scrolling output.
	v.mu.Lock()
	start := v.LatestPromptStartLocked()
	fmt.Fprintf(v.out, "\x1b[%d;%dr\x1b[%d;1H", start, v.StatusScrollBottomLocked(), start)
	v.mu.Unlock()
	v.DrawTabBar()
	v.DrawStatusBar()
}

func (v *TerminalView) TeardownStatusBar() {
	if !v.statusActive {
		return
	}
	v.statusActive = false
	// Restore full-screen scrolling and clear the reserved footer rows before
	// returning control to the invoking shell.
	start := v.height - statusBarLineCount(v.statusBarText)
	if start < 1 {
		start = 1
	}
	fmt.Fprintf(v.out, "\x1b[r\x1b[%d;1H\x1b[J", start)
}

// ClearVisibleTranscript clears the visible conversation and redraws the header.
func (v *TerminalView) ClearVisibleTranscript() {
	if v.display != nil {
		v.display.Clear()
	}
	if v.responseWriter != nil {
		v.responseWriter.ResetDiffs()
	}
	v.mu.Lock()
	activeID := v.activeAgentID()
	v.inputFrame = ""
	if vp := v.ActiveViewportLocked(); vp != nil {
		vp.browsing = false
		vp.anchor = historyPosition{}
	}
	v.mu.Unlock()
	if clearer, ok := v.manager().(latestPromptController); ok && activeID != "" {
		clearer.ClearLatestPrompt(activeID)
		v.signalPresentation()
		v.requestSessionSave()
	}
	if !v.fixedInput {
		if ctrl := v.inputCtrl(); ctrl != nil && ctrl.Terminal() != nil {
			fmt.Fprint(ctrl.Terminal(), "\x1b[2J\x1b[H")
		}
	}
	v.ResetStatusLayout()
	v.PrintHeader()
}

func (v *TerminalView) DrawStatusBar() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.DrawStatusBarLocked()
}

func (v *TerminalView) DrawStatusBarLocked() {
	v.RenderStatusBarLocked(true)
}

func (v *TerminalView) RefreshStatusBar() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.RenderStatusBarLocked(false)
}

func (v *TerminalView) RenderStatusBarLocked(force bool) {
	if v.commandViewActive || (!v.statusActive && !v.fixedInput) {
		return
	}
	if v.fixedInput {
		if ctrl := v.inputCtrl(); ctrl != nil && ctrl.IsRaw() {
			return
		}
		fields := v.panelFields()
		badgesChanged := fields.remote != v.panel.remote || fields.mode != v.panel.mode || fields.autoreview != v.panel.autoreview
		modelChanged := fields.model != v.panel.model || fields.thinking != v.panel.thinking
		if v.inputFrame == "" || len(v.inputScreenRows) != v.height+1 || badgesChanged || modelChanged || fields.hasMetrics() != v.panel.hasMetrics() {
			v.PaintFixedLocked(0)
			return
		}
		if fields == v.panel && !force {
			return
		}
		v.panel = fields
		if v.height >= 3 && fields.hasMetrics() {
			bar := fields.statusRow(v.width, v.unicode, v.ColorEnabled())
			rows := append([]string(nil), v.inputScreenRows...)
			rows[v.height] = bar
			v.WriteFixedScreenLocked(rows, v.inputCursorRow, v.inputCursorColumn)
			v.statusBarText = bar
		}
		return
	}
	bar := v.StatusBar()
	if v.height < 5 {
		bar = strings.Split(bar, "\n")[0]
	}
	if !force && bar == v.statusBarText {
		return
	}
	oldCount := statusBarLineCount(v.statusBarText)
	newCount := statusBarLineCount(bar)
	if v.statusBarText != "" && newCount != oldCount {
		bottom := v.height - 1 - newCount
		if bottom < 2 {
			bottom = 2
		}
		start := v.LatestPromptStartLocked()
		fmt.Fprintf(v.out, "\x1b[%d;%dr\x1b[%d;1H", start, bottom, start)
	}
	v.statusBarText = bar
	lines := strings.Split(bar, "\n")
	start := v.height - len(lines) + 1
	palette := v.CurrentTheme()
	color := v.ColorEnabled()
	fmt.Fprint(v.out, "\x1b[s\x1b[?7l")
	for i, line := range lines {
		line = renderThemeStatusBarLine(line, v.width, palette, color)
		fmt.Fprintf(v.out, "\x1b[%d;1H\x1b[2K%s", start+i, line)
	}
	if oldCount > len(lines) {
		for row := start - (oldCount - len(lines)); row < start; row++ {
			fmt.Fprintf(v.out, "\x1b[%d;1H\x1b[2K", row)
		}
	}
	fmt.Fprint(v.out, "\x1b[?7h\x1b[u")
}

func (v *TerminalView) StatusLinesLocked() int {
	if v.commandViewActive {
		return 0
	}
	if v.height < 5 {
		return 1
	}
	if v.fixedInput {
		if v.panelFields().hasMetrics() {
			return 1
		}
		return 0
	}
	return statusBarLineCount(v.StatusBar())
}

func (v *TerminalView) StatusScrollBottomLocked() int {
	bottom := v.height - 1 - v.StatusLinesLocked()
	if bottom < 2 {
		bottom = 2
	}
	return bottom
}

func (v *TerminalView) StatusTaskRowLocked() int {
	return v.height - v.StatusLinesLocked()
}

func (v *TerminalView) StatusScrollBottom() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.StatusScrollBottomLocked()
}

func (v *TerminalView) StatusBar() string {
	if v.commandViewActive {
		return ""
	}
	if v.fixedInput {
		return v.panelFields().statusRow(v.width, v.unicode, v.ColorEnabled())
	}
	var p panelFields
	if host := v.currentHost(); host != nil {
		p = host.StatusLabels()
	}
	bar := statusBarWithDirectories(p.provider, p.model, v.redaction.Text(redaction.Terminal, displayRoot(p.workspace)), p.workspaceSuffix,
		v.width, v.unicode, v.ColorEnabled(), p.remote, v.statuslineHidden, magenta, blue, p.context, p.tokens, p.steps, p.mode, p.thinking)
	return autoreviewPrefixFor(bar, p.autoreview, v.unicode, v.ColorEnabled())
}

func (v *TerminalView) ResetPage() {
	v.mu.Lock()
	defer v.mu.Unlock()
	vp := v.ActiveViewportLocked()
	if vp.browsing {
		vp.browsing = false
		v.RepaintActiveLocked(0)
		v.signalPresentation()
	}
}

func (v *TerminalView) ShowPage(direction int) {
	v.commandMenu.reset()
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.fixedInput && v.ActiveQueueLocked().expanded && len(v.QueuedPromptsLocked()) > 0 {
		v.PaintFixedLocked(direction)
		return
	}
	if v.fixedInput && v.ActiveTodoLocked().expanded {
		if items, _, _, ok := v.TodoSnapshotLocked(); ok && len(items) > 0 && !todoAllDone(items) {
			v.PaintFixedLocked(direction)
			return
		}
	}
	previous := *v.ActiveViewportLocked()
	v.RepaintActiveLocked(direction)
	if *v.ActiveViewportLocked() != previous {
		v.signalPresentation()
	}
}

func (v *TerminalView) ShowScroll(direction int) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.commandViewActive {
		return false
	}
	if v.fixedInput {
		if queue := v.ActiveQueueLocked(); queue.expanded && len(v.QueuedPromptsLocked()) > 0 {
			return false
		}
	} else {
		ctrl := v.inputCtrl()
		if !v.statusActive || ctrl == nil || ctrl.Terminal() == nil {
			return false
		}
	}
	if v.display == nil {
		return false
	}
	vp := v.ActiveViewportLocked()
	if !vp.browsing {
		return false
	}
	rows := v.RenderHistoryRowsLocked(v.DisplaySnapshotLocked(false, false))
	if len(rows) == 0 {
		return false
	}
	size := vp.visibleRows
	if size <= 0 {
		size = max(1, v.height-6)
	}
	previous := *vp
	vp.scroll(rows, size, direction)
	if *vp == previous {
		return true
	}
	v.commandMenu.reset()
	v.RepaintActiveLocked(0)
	v.signalPresentation()
	return true
}

func (v *TerminalView) ShowHistoryBoundary(beginning bool) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	vp := v.ActiveViewportLocked()
	if v.display == nil {
		return false
	}
	rows := v.RenderHistoryRowsLocked(v.DisplaySnapshotLocked(false, false))
	if vp.atBottom(rows) {
		if vp.browsing {
			vp.browsing = false
			v.RepaintActiveLocked(0)
			v.signalPresentation()
		}
		return false
	}
	v.commandMenu.reset()
	vp.browsing = beginning
	if beginning {
		vp.anchor = rows[0].position
	}
	v.RepaintActiveLocked(0)
	v.signalPresentation()
	return true
}

func (v *TerminalView) RepaintActive() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.RepaintActiveLocked(0)
}

func (v *TerminalView) ActiveViewportLocked() *viewport {
	if view := v.activeView(); view != nil {
		return &view.viewport
	}
	return &v.viewport
}

// RepaintActiveLocked redraws the active transcript, tab bar, and footer.
// Lock order: v.mu -> history / terminal.
func (v *TerminalView) RepaintActiveLocked(direction int) {
	if v.fixedInput {
		v.PaintFixedLocked(direction)
		return
	}
	ctrl := v.inputCtrl()
	if !v.statusActive || ctrl == nil || ctrl.Terminal() == nil {
		return
	}
	snapshot := v.display.Snapshot()
	rows := v.RenderHistoryRowsLocked(snapshot)
	vp := v.ActiveViewportLocked()
	statusN := v.StatusLinesLocked()
	latest := v.LatestPromptRegionRowsLocked(v.height - statusN - 5)
	outputStart := 2 + len(latest)
	page := vp.page(rows, max(1, v.height-outputStart-1-statusN), direction)
	v.taskIndicatorText = ""
	var output strings.Builder
	fmt.Fprintf(&output, "\x1b[%d;%dr", outputStart, v.StatusScrollBottomLocked())
	output.WriteString("\x1b[0m\x1b[2;1H\x1b[J")
	if len(latest) > 0 {
		for i, row := range latest {
			fmt.Fprintf(&output, "\x1b[%d;1H%s", i+2, v.ThemeOutput(row))
		}
		fmt.Fprintf(&output, "\x1b[%d;1H", outputStart)
	}
	for i, row := range page {
		if i > 0 {
			output.WriteByte('\n')
		}
		output.WriteString(row.text)
	}
	if vp.browsing {
		if len(page) < v.height-outputStart-statusN {
			output.WriteByte('\n')
		}
	} else {
		output.WriteString(v.ThemeOutput(snapshot.style))
		last := snapshot.lines[len(snapshot.lines)-1]
		for i := len(page) - 1; i >= 0; i-- {
			row := page[i]
			if row.position.line == last.id && row.position.column <= snapshot.cursor {
				plain := plainHistoryText(last.text)
				column := visibleWidth(plain[row.position.column:min(snapshot.cursor, len(plain))])
				if column < v.width {
					fmt.Fprintf(&output, "\x1b[%d;%dH", i+outputStart, column+1)
				}
				break
			}
		}
	}
	_, _ = ctrl.WriteTerminal([]byte(output.String()))
	v.DrawTabBarLocked()
	v.DrawStatusBarLocked()
	v.DrawNavigationLocked()
	if !vp.browsing && v.out != nil {
		fmt.Fprint(v.out, v.ThemeOutput(snapshot.style))
	}
}

func (v *TerminalView) DrawNavigationLocked() {
	if v.commandViewActive || !v.statusActive || !v.ActiveViewportLocked().browsing {
		return
	}
	message := truncateDiffLine("History paused | Up/Down, PgUp/PgDn: scroll | PgDn: resume", v.width, v.unicode)
	fmt.Fprint(v.out, fmt.Sprintf("\x1b[s\x1b[?7l\x1b[%d;1H\x1b[2K%s\x1b[?7h\x1b[u", v.StatusTaskRowLocked(), renderThemeStatusBarLine(shortcutHints(message, v.ColorEnabled()), v.width, v.OutputTheme(), true)))
}

func (v *TerminalView) DrawTabBar() {
	if v.manager() == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.DrawTabBarLocked()
}

func (v *TerminalView) DrawTabBarLocked() {
	host := v.currentHost()
	if !v.statusActive || host == nil || host.Manager() == nil {
		return
	}
	bar := tabBar(host.DisplaySummaries(), host.ActiveAgentID(), host.Views(), v.width, v.unicode, v.ColorEnabled())
	if v.fixedInput && !v.commandViewActive {
		if v.height <= 3 {
			return
		}
		if v.inputFrame == "" || len(v.inputScreenRows) != v.height+1 {
			v.PaintFixedLocked(0)
			return
		}
		rows := append([]string(nil), v.inputScreenRows...)
		rows[1] = bar
		v.WriteFixedScreenLocked(rows, v.inputCursorRow, v.inputCursorColumn)
		return
	}
	fmt.Fprint(v.out, fmt.Sprintf("\x1b[s\x1b[?7l\x1b[1;1H\x1b[2K%s\x1b[?7h\x1b[u", renderThemeStatusBarLine(bar, v.width, v.OutputTheme(), true)))
}

// uiTerminalViewHost adapts *UI to terminalViewHost.
type uiTerminalViewHost struct {
	ui *UI
}

func (h uiTerminalViewHost) Manager() AgentController     { return h.ui.manager }
func (h uiTerminalViewHost) ActiveAgentID() string        { return h.ui.activeAgent }
func (h uiTerminalViewHost) Runner() Runner               { return h.ui.runner }
func (h uiTerminalViewHost) ActiveView() *agentView       { return h.ui.views[h.ui.activeAgent] }
func (h uiTerminalViewHost) Views() map[string]*agentView { return h.ui.views }
func (h uiTerminalViewHost) DisplaySummaries() []session.Summary {
	return h.ui.displaySummaries()
}

func (h uiTerminalViewHost) StatusLabels() panelFields {
	u := h.ui
	cwd, suffix := statusWorkspace(u.runner, u.root)
	return panelFields{provider: u.provider, model: u.model, workspace: cwd, workspaceSuffix: suffix,
		context: u.contextLabel(), tokens: u.usageLabel(), steps: u.stepsLabel(), mode: u.modeLabel(), thinking: u.thinkingLabel(),
		remote: u.remote.service != nil && u.remote.service.Status().Running, autoreview: u.autoreview.Enabled()}
}

func (h uiTerminalViewHost) InputController() *InputController {
	return &h.ui.inputController
}

func (h uiTerminalViewHost) RemoteLoginRows(width, height int) []string {
	return h.ui.remoteLoginRows(width, height)
}

func (h uiTerminalViewHost) HasRemoteLogin() bool {
	return h.ui.remote.login != nil
}

func (h uiTerminalViewHost) RemoteLoginHeading(row string) string {
	return h.ui.remoteLoginHeading(row)
}

func (h uiTerminalViewHost) SignalPresentation() { h.ui.signalPresentation() }
func (h uiTerminalViewHost) RequestSessionSave() { h.ui.requestSessionSave() }

func (h uiTerminalViewHost) SaveStatus() (bool, bool) {
	if h.ui.persistence == nil {
		return false, false
	}
	return h.ui.persistence.SaveStatus()
}

func (u *UI) termView() *TerminalView {
	return u.view.ensureHost(uiTerminalViewHost{u})
}
