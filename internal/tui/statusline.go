package tui

import (
	"fmt"
	"io"
	"strings"
)

// Status line segments. The model ID controls the combined provider prefix and
// [MODEL name] unit as a single toggle.
const (
	statusSegmentRemote = "remote"
	statusSegmentMode   = "mode"
	statusSegmentModel  = "model"
	statusSegmentThink  = "think"
	statusSegmentWS     = "ws"
	statusSegmentCtx    = "ctx"
	statusSegmentStep   = "step"
	statusSegmentTok    = "tok"
)

// statusDisplayOrder is the left-to-right order. It follows priority:
// remote > mode > model > think > ws > ctx > step > tok.
var statusDisplayOrder = []string{
	statusSegmentRemote,
	statusSegmentMode,
	statusSegmentModel,
	statusSegmentThink,
	statusSegmentWS,
	statusSegmentCtx,
	statusSegmentStep,
	statusSegmentTok,
}

// statusDropOrder lists segments from lowest to highest priority. Narrow
// terminals drop from the front of this list, so token totals go first and
// the remote badge goes last.
var statusDropOrder = []string{
	statusSegmentTok,
	statusSegmentStep,
	statusSegmentCtx,
	statusSegmentWS,
	statusSegmentThink,
	statusSegmentModel,
	statusSegmentMode,
	statusSegmentRemote,
}

// statusPersistOrder is the canonical high-to-low priority order used when
// storing statusline_hidden so the config stays deterministic.
var statusPersistOrder = []string{
	statusSegmentRemote,
	statusSegmentMode,
	statusSegmentModel,
	statusSegmentThink,
	statusSegmentWS,
	statusSegmentCtx,
	statusSegmentStep,
	statusSegmentTok,
}

type statuslineOption struct {
	id          string
	label       string
	description string
}

// statuslineOptions returns the toggle list in display (priority) order.
func statuslineOptions() []statuslineOption {
	return []statuslineOption{
		{id: statusSegmentRemote, label: "remote", description: "REMOTE badge while browser control is running"},
		{id: statusSegmentMode, label: "mode", description: "Operating mode in the prompt border"},
		{id: statusSegmentModel, label: "model", description: "Provider in the status bar and model in the execution row"},
		{id: statusSegmentThink, label: "think", description: "Thinking level in the execution row"},
		{id: statusSegmentWS, label: "ws", description: "Active path and additional working directory count"},
		{id: statusSegmentCtx, label: "ctx", description: "Remaining context, e.g. CTX 73% left"},
		{id: statusSegmentStep, label: "step", description: "Model-turn progress, e.g. STEP 2/32"},
		{id: statusSegmentTok, label: "tok", description: "Session input, output and total tokens"},
	}
}

func isValidStatuslineID(id string) bool {
	clean := strings.ToLower(strings.TrimSpace(id))
	for _, candidate := range statusPersistOrder {
		if clean == candidate {
			return true
		}
	}
	return false
}

// normalizeStatuslineHidden lowercases, trims, de-duplicates, validates, and
// returns hidden IDs in canonical high-to-low priority order.
func normalizeStatuslineHidden(hidden []string) ([]string, error) {
	seen := make(map[string]bool, len(hidden))
	for _, segment := range hidden {
		clean := strings.ToLower(strings.TrimSpace(segment))
		if clean == "" {
			continue
		}
		if !isValidStatuslineID(clean) {
			return nil, fmt.Errorf("unknown statusline segment %q (want one of remote, mode, model, think, ws, ctx, step, tok)", segment)
		}
		seen[clean] = true
	}
	normalized := make([]string, 0, len(seen))
	for _, candidate := range statusPersistOrder {
		if seen[candidate] {
			normalized = append(normalized, candidate)
		}
	}
	return normalized, nil
}

func statusHiddenSet(hidden []string) map[string]bool {
	set := make(map[string]bool, len(hidden))
	for _, segment := range hidden {
		clean := strings.ToLower(strings.TrimSpace(segment))
		if clean != "" {
			set[clean] = true
		}
	}
	return set
}

// SetStatuslineHidden replaces the user-visible status bar denylist. Unknown
// IDs are ignored so older sessions and hand-edited configs degrade to showing
// every known segment rather than failing to render.
func (u *UI) SetStatuslineHidden(hidden []string) {
	normalized, err := normalizeStatuslineHidden(hidden)
	if err != nil {
		normalized = nil
		for _, segment := range hidden {
			clean := strings.ToLower(strings.TrimSpace(segment))
			if clean != "" && isValidStatuslineID(clean) {
				normalized = append(normalized, clean)
			}
		}
	}
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	if len(normalized) == 0 {
		u.view.statuslineHidden = nil
		return
	}
	u.view.statuslineHidden = append([]string(nil), normalized...)
}

// StatuslineHidden returns the current hidden-segment denylist in canonical
// order. The result is a copy.
func (u *UI) StatuslineHidden() []string {
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	return append([]string(nil), u.view.statuslineHidden...)
}

// statuslineHiddenLocked returns the hidden set assuming screenMu is held.
func (u *UI) statuslineHiddenLocked() map[string]bool {
	return statusHiddenSet(u.view.statuslineHidden)
}

// statusSeparator is the divider between status bar segments.
// Unicode terminals use a spaced middle dot for readability; ASCII-only
// terminals fall back to a spaced period so QCODE_ASCII output stays portable.
func statusSeparator(unicodeEnabled bool) string {
	return interfaceGlyph(unicodeEnabled, " · ", " . ")
}

// statusSeparatorColored is the dimmed divider used for colored status bars.
func statusSeparatorColored(unicodeEnabled bool) string {
	return dim + statusSeparator(unicodeEnabled) + reset
}

func shortenModeLabel(mode string, short bool) string {
	if short && mode == "INTERACTIVE" {
		return "INT"
	}
	return mode
}

// renderFilteredStatusBar builds the bar from the active segment set. dropped
// contains width-driven removals in addition to hidden. ws is the workspace
// path to display (already shortened by the caller). shortMode selects the
// compact INT label.
func renderFilteredStatusBar(provider, model, ws string, unicodeEnabled, color, remote bool, modelColor, workspaceColor string, labels []string, hidden, dropped map[string]bool, shortMode bool) string {
	ctx := ""
	if len(labels) > 0 {
		ctx = labels[0]
	}
	tok := ""
	if len(labels) > 1 {
		tok = labels[1]
	}
	step := ""
	if len(labels) > 2 {
		step = labels[2]
	}
	mode := ""
	if len(labels) > 3 {
		mode = shortenModeLabel(labels[3], shortMode)
	}
	think := ""
	if len(labels) > 4 {
		think = labels[4]
	}

	active := func(id, value string, always bool) bool {
		if hidden[id] || dropped[id] {
			return false
		}
		if always {
			return true
		}
		return value != ""
	}
	// CTX and TOK always have a value on the UI path ("unknown" fallback), so
	// they are controlled only by hidden/dropped, never by emptiness.
	showRemote := remote && !hidden[statusSegmentRemote] && !dropped[statusSegmentRemote]
	showModel := !hidden[statusSegmentModel] && !dropped[statusSegmentModel]
	showCtx := !hidden[statusSegmentCtx] && !dropped[statusSegmentCtx] && len(labels) > 0
	showWS := !hidden[statusSegmentWS] && !dropped[statusSegmentWS]
	showTok := !hidden[statusSegmentTok] && !dropped[statusSegmentTok] && len(labels) > 1
	showStep := active(statusSegmentStep, step, false)
	showMode := active(statusSegmentMode, mode, false)
	showThink := active(statusSegmentThink, think, false)
	_ = ctx
	_ = tok

	if !color {
		parts := []string{}
		if showRemote {
			parts = append(parts, remoteStatusBadge(false))
		}
		if showMode {
			parts = append(parts, "[MODE "+mode+"]")
		}
		if showModel {
			parts = append(parts, provider, "[MODEL "+model+"]")
		}
		if showThink {
			parts = append(parts, "[THINK "+think+"]")
		}
		if showWS {
			parts = append(parts, "[WS "+ws+"]")
		}
		if showCtx {
			parts = append(parts, "[CTX "+ctx+"]")
		}
		if showStep {
			parts = append(parts, "[STEP "+step+"]")
		}
		if showTok {
			parts = append(parts, "[TOK "+tok+"]")
		}
		return strings.Join(parts, " ")
	}

	segments := []string{}
	if showRemote {
		segments = append(segments, remoteStatusBadge(true))
	}
	if showMode {
		segments = append(segments, statusSegment("MODE", mode, yellow))
	}
	if showModel {
		segments = append(segments, statusValue(provider, cyan), statusSegment("MODEL", model, modelColor))
	}
	if showThink {
		segments = append(segments, statusSegment("THINK", think, magenta))
	}
	if showWS {
		segments = append(segments, statusSegment("WS", ws, workspaceColor))
	}
	if showCtx {
		segments = append(segments, statusSegment("CTX", ctx, green))
	}
	if showStep {
		segments = append(segments, statusSegment("STEP", step, yellow))
	}
	if showTok {
		segments = append(segments, statusSegment("TOK", tok, cyan))
	}
	separator := statusSeparatorColored(unicodeEnabled)
	return strings.Join(segments, separator)
}

// renderStatusBarWithPriority fits enabled segments to width using the
// approved priority: remote > mode > model > think > ws > ctx > step > tok.
// Display order follows the same priority. When enabled segments cannot fit
// on one line they wrap to a second left-aligned line; only when two lines
// still overflow are low-priority segments dropped, with ellipsis truncation
// as the final fallback.
func renderStatusBarWithPriority(provider, model, root, suffix string, width int, unicodeEnabled, color, remote bool, hidden map[string]bool, modelColor, workspaceColor string, labels []string) string {
	if hidden == nil {
		hidden = map[string]bool{}
	}

	enabled := func(dropped map[string]bool) []string {
		out := []string{}
		for _, id := range statusDisplayOrder {
			if hidden[id] || dropped[id] {
				continue
			}
			switch id {
			case statusSegmentRemote:
				if !remote {
					continue
				}
			case statusSegmentStep:
				if len(labels) <= 2 || labels[2] == "" {
					continue
				}
			case statusSegmentMode:
				if len(labels) <= 3 || labels[3] == "" {
					continue
				}
			case statusSegmentThink:
				if len(labels) <= 4 || labels[4] == "" {
					continue
				}
			case statusSegmentCtx:
				if len(labels) == 0 {
					continue
				}
			case statusSegmentTok:
				if len(labels) <= 1 {
					continue
				}
			}
			out = append(out, id)
		}
		return out
	}

	containsWS := func(set []string) bool {
		for _, id := range set {
			if id == statusSegmentWS {
				return true
			}
		}
		return false
	}

	// Try the total in the actual layout before falling back to input/output only.
	fullLabels := labels
	compactLabels := append([]string(nil), labels...)
	if len(compactLabels) > 1 {
		for _, marker := range []string{" Σ:", " T:"} {
			if i := strings.Index(compactLabels[1], marker); i >= 0 {
				compactLabels[1] = compactLabels[1][:i]
				break
			}
		}
	}
	compactTokens := false

	// renderSet renders exactly the toggles in set (in display order) as one
	// line. Toggles outside set are treated as dropped for this line only.
	renderSet := func(set []string, wsPath string, shortMode bool, dropped map[string]bool) string {
		extra := map[string]bool{}
		for k, v := range dropped {
			extra[k] = v
		}
		inSet := map[string]bool{}
		for _, id := range set {
			inSet[id] = true
		}
		for _, id := range statusDisplayOrder {
			if !inSet[id] {
				extra[id] = true
			}
		}
		combined := map[string]bool{}
		for k, v := range hidden {
			if v {
				combined[k] = true
			}
		}
		for k, v := range extra {
			if v {
				combined[k] = true
			}
		}
		// renderFilteredStatusBar treats combined as hidden; dropped is empty
		// here because it is already folded in.
		// Include the count even when measuring with an empty path.
		return renderFilteredStatusBar(provider, model, wsPath+suffix, unicodeEnabled, color, remote, modelColor, workspaceColor, labels, combined, map[string]bool{}, shortMode)
	}

	// Reserve the final two folders and root/home prefix whenever WS can show
	// them on a row of its own. Shorten to that tail once the row reaches 80%
	// of width to preserve right-side margin; only clip further on overflow.
	minRoot := workspaceMinimumPath(root, unicodeEnabled)
	minimumWS := visibleWidth(minRoot)
	workspaceRowBudget := width - visibleWidth(renderSet([]string{statusSegmentWS}, "", false, nil))
	marginLimit := statusBarWorkspaceMarginLimit(width)
	fitWS := func(set []string, shortMode bool, dropped map[string]bool) string {
		if width <= 0 || !containsWS(set) {
			return root
		}
		otherWidth := visibleWidth(renderSet(set, "", shortMode, dropped))
		if otherWidth+visibleWidth(root) <= marginLimit {
			return root
		}
		if otherWidth+minimumWS <= width {
			return minRoot
		}
		available := width - otherWidth
		if minimumWS <= workspaceRowBudget {
			available = max(available, minimumWS)
		}
		if available > 0 {
			return shortenWorkspacePath(minRoot, available, unicodeEnabled)
		}
		return minRoot
	}

	fits := func(line string) bool {
		return width <= 0 || visibleWidth(line) <= width
	}
	finishSingle := func(line string) string {
		if color {
			return line + reset
		}
		return line
	}
	finishDouble := func(first, second string) string {
		if color {
			return first + reset + "\n" + second + reset
		}
		return first + "\n" + second
	}

	dropped := map[string]bool{}
	shortMode := false
	hasInteractive := func() bool {
		return len(labels) > 3 && labels[3] == "INTERACTIVE" && !hidden[statusSegmentMode] && !dropped[statusSegmentMode]
	}

	for {
		set := enabled(dropped)
		if len(set) == 0 {
			return finishSingle("")
		}
		// Single line attempt.
		wsPath := fitWS(set, shortMode, dropped)
		if single := renderSet(set, wsPath, shortMode, dropped); fits(single) {
			return finishSingle(single)
		}
		// Two-line attempt: keep high-priority toggles on the first
		// left-aligned line, overflow on the second left-aligned line.
		// Prefer the fullest fitting first line.
		found := false
		var first, second string
		for k := len(set) - 1; k >= 1; k-- {
			line1, line2 := set[:k], set[k:]
			r1 := renderSet(line1, fitWS(line1, shortMode, dropped), shortMode, dropped)
			r2 := renderSet(line2, fitWS(line2, shortMode, dropped), shortMode, dropped)
			if fits(r1) && fits(r2) {
				first, second, found = r1, r2, true
				break
			}
		}
		if found {
			return finishDouble(first, second)
		}
		if !compactTokens && len(labels) > 1 && compactLabels[1] != fullLabels[1] {
			labels = compactLabels
			compactTokens = true
			continue
		}
		// Squeeze INTERACTIVE to INT before dropping whole segments.
		if !shortMode && hasInteractive() {
			shortMode = true
			labels, compactTokens = fullLabels, false
			continue
		}
		// Drop the lowest-priority remaining toggle and retry. Two lines
		// are preferred over dropping, so this only runs when even two
		// lines overflow.
		next := ""
		for _, id := range statusDropOrder {
			if hidden[id] || dropped[id] {
				continue
			}
			for _, candidate := range set {
				if candidate == id {
					next = id
					break
				}
			}
			if next != "" {
				break
			}
		}
		if next == "" {
			break
		}
		// Keep at least one toggle so the bar never renders empty when the
		// width allows a single ellipsis.
		if len(set) <= 1 {
			break
		}
		dropped[next] = true
		labels, compactTokens = fullLabels, false
	}

	// Final fallback: even two lines overflow. Truncate each line so both
	// stay within width with aligned left edges.
	set := enabled(dropped)
	if len(set) == 0 {
		return finishSingle("")
	}
	if len(set) == 1 {
		wsPath := fitWS(set, shortMode, dropped)
		bar := renderSet(set, wsPath, shortMode, dropped)
		if !color {
			return truncateDiffLine(bar, width, unicodeEnabled)
		}
		return truncateDiffLine(bar, width, unicodeEnabled) + reset
	}
	mid := (len(set) + 1) / 2
	line1, line2 := set[:mid], set[mid:]
	r1 := renderSet(line1, fitWS(line1, shortMode, dropped), shortMode, dropped)
	r2 := renderSet(line2, fitWS(line2, shortMode, dropped), shortMode, dropped)
	if !color {
		return truncateDiffLine(r1, width, unicodeEnabled) + "\n" + truncateDiffLine(r2, width, unicodeEnabled)
	}
	return truncateDiffLine(r1, width, unicodeEnabled) + reset + "\n" + truncateDiffLine(r2, width, unicodeEnabled) + reset
}

func statusBarWithStatuslineHidden(provider, model, root string, width int, unicodeEnabled, color, remote bool, hidden []string, modelColor, workspaceColor string, contextLabel ...string) string {
	return statusBarWithDirectories(provider, model, root, "", width, unicodeEnabled, color, remote, hidden, modelColor, workspaceColor, contextLabel...)
}

func statusBarWithDirectories(provider, model, root, suffix string, width int, unicodeEnabled, color, remote bool, hidden []string, modelColor, workspaceColor string, contextLabel ...string) string {
	provider = providerDisplayName(provider)
	provider = sanitizeDiffLine(provider, "<ESC>")
	model = sanitizeDiffLine(model, "<ESC>")
	root = sanitizeDiffLine(root, "<ESC>")
	return renderStatusBarWithPriority(provider, model, root, suffix, width, unicodeEnabled, color, remote, statusHiddenSet(hidden), modelColor, workspaceColor, contextLabel)
}

// statuslineSelectionText summarizes hidden segments for confirmations.
func statuslineSelectionText(hidden []string) string {
	if len(hidden) == 0 {
		return "none"
	}
	clean := make([]string, 0, len(hidden))
	for _, segment := range hidden {
		clean = append(clean, sanitizeDiffLine(segment, "<ESC>"))
	}
	return strings.Join(clean, ", ")
}

func (u *UI) handleStatuslineCommand(fields []string) {
	if len(fields) == 1 {
		u.chooseStatusline()
		return
	}
	rest := strings.Join(fields[1:], " ")
	lower := strings.ToLower(strings.TrimSpace(rest))
	switch lower {
	case "show", "list", "status":
		u.printStatuslineSummary()
		return
	case "reset", "all", "default", "clear", "none":
		u.applyStatuslineHidden(nil)
		return
	}
	// Forms: `/statusline <name> on|off`, `/statusline hide a,b`,
	// `/statusline show a,b`, `/statusline tok off`, `/statusline reset`.
	args := strings.Fields(rest)
	if len(args) >= 1 && (strings.EqualFold(args[0], "hide") || strings.EqualFold(args[0], "show")) {
		verb := strings.ToLower(args[0])
		names := strings.Split(strings.Join(args[1:], " "), ",")
		u.applyStatuslineVerb(verb, names)
		return
	}
	if len(args) == 2 && (strings.EqualFold(args[1], "on") || strings.EqualFold(args[1], "off")) {
		if !isValidStatuslineID(args[0]) {
			u.view.PrintSystemMessage(yellow + "Unknown statusline segment: " + sanitizeDiffLine(args[0], "<ESC>") + ". Use /statusline to list segments." + reset)
			return
		}
		current := append([]string(nil), u.StatuslineHidden()...)
		set := statusHiddenSet(current)
		id := strings.ToLower(strings.TrimSpace(args[0]))
		if strings.EqualFold(args[1], "off") {
			set[id] = true
		} else {
			delete(set, id)
		}
		next := make([]string, 0, len(set))
		for id := range set {
			next = append(next, id)
		}
		u.applyStatuslineHidden(next)
		return
	}
	if len(args) == 1 && isValidStatuslineID(args[0]) {
		// Toggle a single segment for scripts: `/statusline tok`.
		current := statusHiddenSet(u.StatuslineHidden())
		id := strings.ToLower(strings.TrimSpace(args[0]))
		next := []string{}
		for existing := range current {
			if existing != id {
				next = append(next, existing)
			}
		}
		if !current[id] {
			next = append(next, id)
		}
		u.applyStatuslineHidden(next)
		return
	}
	u.view.PrintSystemMessage(yellow + "Usage: /statusline [<name> on|off] [hide|show a,b] [show|reset]" + reset)
}

func (u *UI) applyStatuslineVerb(verb string, names []string) {
	cleaned := []string{}
	for _, raw := range names {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "" {
			continue
		}
		if !isValidStatuslineID(name) {
			u.view.PrintSystemMessage(yellow + "Unknown statusline segment: " + sanitizeDiffLine(raw, "<ESC>") + ". Use /statusline to list segments." + reset)
			return
		}
		cleaned = append(cleaned, name)
	}
	if len(cleaned) == 0 {
		u.view.PrintSystemMessage(yellow + "Usage: /statusline " + verb + " <name[,name...]>" + reset)
		return
	}
	current := statusHiddenSet(u.StatuslineHidden())
	if verb == "hide" {
		for _, id := range cleaned {
			current[id] = true
		}
	} else {
		for _, id := range cleaned {
			delete(current, id)
		}
	}
	next := make([]string, 0, len(current))
	for id := range current {
		next = append(next, id)
	}
	u.applyStatuslineHidden(next)
}

func (u *UI) printStatuslineSummary() { u.termView().PrintSystemMessage(u.statuslineReport()) }
func (u *UI) statuslineReport() string {
	hidden := u.StatuslineHidden()
	visible := []string{}
	hiddenSet := statusHiddenSet(hidden)
	for _, option := range statuslineOptions() {
		if !hiddenSet[option.id] {
			visible = append(visible, option.id)
		}
	}
	color := u.view.out != nil && ColorEnabled(u.view.out)
	hiddenText := statuslineSelectionText(hidden)
	visibleText := statuslineSelectionText(visible)
	summary := fmt.Sprintf("Statusline hidden: %s; visible: %s", hiddenText, visibleText)
	if color {
		summary = fmt.Sprintf("%sStatusline hidden:%s %s%s%s; %svisible:%s %s%s%s", bold+cyan, reset, dim, hiddenText, reset, bold+cyan, reset, green, visibleText, reset)
	}
	v := u.termView()
	v.mu.Lock()
	p := v.panelFields()
	unicode := v.unicode
	v.mu.Unlock()
	details := joinFields("\n", strings.Join(p.badges(0, color), " "), p.modelInfo(unicode, color), p.statusRow(0, unicode, color))
	return joinFields("\n", summary, details)
}

func (u *UI) applyStatuslineHidden(hidden []string) {
	normalized, err := normalizeStatuslineHidden(hidden)
	if err != nil {
		u.view.PrintSystemMessage(yellow + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
		return
	}
	u.view.mu.Lock()
	u.view.statuslineHidden = append([]string(nil), normalized...)
	u.view.mu.Unlock()
	u.persistStatuslinePreference(normalized)
	u.termView().DrawStatusBar()
	if len(normalized) == 0 {
		u.view.ShowToast("Statusline: showing all segments.")
		return
	}
	u.view.ShowToast(fmt.Sprintf("Statusline hidden: %s", statuslineSelectionText(normalized)))
}

func (u *UI) persistStatuslinePreference(hidden []string) {
	preferences, main := u.runtimePreferenceTarget()
	writer := preferences.Display
	if writer == nil || !main {
		return
	}
	if err := writer.PersistStatuslineHidden(hidden); err != nil {
		u.view.PrintSystemMessage(yellow + "Warning: unable to persist statusline preference: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
	}
}

func (u *UI) chooseStatusline() {
	options := statuslineOptions()
	hidden := statusHiddenSet(u.StatuslineHidden())
	initial := make([]bool, len(options))
	for i, option := range options {
		initial[i] = !hidden[option.id]
	}
	if u.inputController.Reader() == nil || u.inputController.Terminal() == nil {
		u.view.PrintSystemMessage(dim + "Statusline selection is unavailable." + reset)
		return
	}
	visible := listWindow(u.view.height, filterHeaderRows)
	var enabled []bool
	var accepted bool
	var err error
	_ = u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
		enabled, accepted, err = selectStatusline(in, u.termView().ThemedSelectorWriter(), options, initial, visible, u.view.width, ColorEnabled(u.view.out))
		return nil
	})
	if err != nil {
		return
	}
	if !accepted {
		u.view.PrintSystemMessage(dim + "Statusline selection cancelled." + reset)
		return
	}
	hiddenNext := []string{}
	for i, option := range options {
		if i < len(enabled) && !enabled[i] {
			hiddenNext = append(hiddenNext, option.id)
		}
	}
	u.applyStatuslineHidden(hiddenNext)
}

type statuslineStatus struct {
	id      string
	label   string
	enabled bool
}

func selectStatusline(in io.Reader, out io.Writer, options []statuslineOption, initial []bool, visible, width int, color bool) ([]bool, bool, error) {
	if len(options) == 0 {
		return nil, false, nil
	}
	visible = selectorVisible(len(options), visible)
	statuses := make([]statuslineStatus, len(options))
	for i, option := range options {
		enabled := i < len(initial) && initial[i]
		statuses[i] = statuslineStatus{id: option.id, label: option.id + interfaceGlyph(UnicodeEnabled(), " — ", " - ") + option.description, enabled: enabled}
	}
	current := 0
	start := 0
	query := ""
	matches := matchingStatuslineIndices(statuses, query)
	rows := visible + filterHeaderRows
	renderStatuslineSelector(out, statuses, matches, current, start, visible, width, query, color)
	for {
		key, err := readSelectorKey(in)
		if err != nil {
			clearSelector(out, rows)
			return nil, false, err
		}
		switch key {
		case selectorResize:
			width, visible = resizeList(out, len(options), filterHeaderRows)
			rows = visible + filterHeaderRows
			start = selectorStart(current, len(matches), visible, start)
			renderStatuslineSelector(out, statuses, matches, current, start, visible, width, query, color)
			continue
		case string([]byte{ctrlC}):
			clearSelector(out, rows)
			return nil, false, nil
		case "\x1b":
			if query != "" {
				query = ""
				matches = matchingStatuslineIndices(statuses, query)
				current, start = 0, 0
			} else {
				clearSelector(out, rows)
				return nil, false, nil
			}
		case "\r", "\n":
			clearSelector(out, rows)
			enabled := make([]bool, len(statuses))
			for i, status := range statuses {
				enabled[i] = status.enabled
			}
			return enabled, true, nil
		case " ":
			if len(matches) == 0 {
				continue
			}
			index := matches[current]
			statuses[index].enabled = !statuses[index].enabled
			replaceSelectorRow(out, rows, filterHeaderRows+current-start, renderStatuslineLine(statuses[index], true, width, color))
			continue
		case arrowUpSequence, arrowDownSequence, selectorPageUp, selectorPageDown:
			if len(matches) == 0 {
				continue
			}
			oldCurrent, oldStart := current, start
			switch key {
			case arrowUpSequence:
				current = (current - 1 + len(matches)) % len(matches)
				start = selectorStart(current, len(matches), visible, start)
			case arrowDownSequence:
				current = (current + 1) % len(matches)
				start = selectorStart(current, len(matches), visible, start)
			case selectorPageUp:
				current, start = selectorPage(current, start, len(matches), visible, -1)
			case selectorPageDown:
				current, start = selectorPage(current, start, len(matches), visible, 1)
			}
			if start != oldStart {
				clearSelector(out, rows)
				renderStatuslineSelector(out, statuses, matches, current, start, visible, width, query, color)
			} else if current != oldCurrent {
				oldIndex, index := matches[oldCurrent], matches[current]
				replaceSelectorRow(out, rows, filterHeaderRows+oldCurrent-start, renderStatuslineLine(statuses[oldIndex], false, width, color))
				replaceSelectorRow(out, rows, filterHeaderRows+current-start, renderStatuslineLine(statuses[index], true, width, color))
			}
			continue
		case string([]byte{8}), string([]byte{127}):
			if query == "" {
				continue
			}
			query = dropLastRune(query)
			matches = matchingStatuslineIndices(statuses, query)
			current, start = 0, 0
		case string([]byte{ctrlU}):
			query = ""
			matches = matchingStatuslineIndices(statuses, query)
			current, start = 0, 0
		default:
			if !printableSelectorKey(key) {
				continue
			}
			query += key
			matches = matchingStatuslineIndices(statuses, query)
			current, start = 0, 0
		}
		clearSelector(out, rows)
		renderStatuslineSelector(out, statuses, matches, current, start, visible, width, query, color)
	}
}

func matchingStatuslineIndices(statuses []statuslineStatus, query string) []int {
	query = strings.ToLower(query)
	matches := make([]int, 0, len(statuses))
	for i, status := range statuses {
		if strings.Contains(strings.ToLower(status.id+" "+status.label), query) {
			matches = append(matches, i)
		}
	}
	return matches
}

func renderStatuslineSelector(out io.Writer, statuses []statuslineStatus, matches []int, current, start, visible, width int, query string, color bool) {
	setListFooter(out, "Space: toggle | Enter: apply | Up/Down: move", filterLeaveHint(query))
	printSelectorRow(out, viewHeading(truncateDiffLine(matchSummary("Statusline segments", len(matches), len(statuses)), width, false), color))
	printSelectorRow(out, filterRow(query, width, color))
	for row := 0; row < visible; row++ {
		matchIndex := start + row
		if matchIndex >= len(matches) {
			if row == 0 && len(matches) == 0 {
				printSelectorRow(out, "  No matching segments")
			} else {
				printSelectorRow(out, "")
			}
			continue
		}
		i := matches[matchIndex]
		printSelectorRow(out, renderStatuslineLine(statuses[i], matchIndex == current, width, color))
	}
}

func renderStatuslineLine(status statuslineStatus, current bool, width int, color bool) string {
	box := "[x]"
	if !status.enabled {
		box = "[ ]"
	}
	prefix := "  "
	if current {
		prefix = "> "
	}
	line := fmt.Sprintf("%s%s %s", prefix, box, sanitizeDiffLine(status.label, "<ESC>"))
	if width > 0 {
		line = truncateDiffLine(line, width, false)
	}
	if color && current {
		line = cyan + line + reset
	}
	return line
}
