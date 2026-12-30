package tui

import (
	"io"
	"slices"
	"strings"
	"time"

	"qcode/internal/redaction"
)

// Marks are attached to retained logical lines before wrapping. An empty
// mark hides a detail line. Unmarked lines remain ordinary transcript text.
type actionMark struct {
	Operation string `json:"operation,omitempty"`
	Label     string `json:"label,omitempty"`
	SubAction bool   `json:"sub_action,omitempty"`
}

func (d *agentDisplay) NewDetailGroup(inline bool) io.Writer {
	return &outputGroup{display: d, mark: &actionMark{}, inline: inline}
}

func (d *agentDisplay) NewSubActionGroup() io.Writer {
	return &outputGroup{display: d, inline: true, subAction: true}
}

func (g *outputGroup) StartAction(operation, label, summary string, lastSubAction bool) {
	d := g.display
	d.ui.view.Lock()
	defer d.ui.view.Unlock()
	g.operation = operation
	g.lastSubAction = lastSubAction && g.subAction
	if operation == "thinking" {
		g.started = time.Now()
		d.history.mu.Lock()
		g.firstLine = d.history.baseID + uint64(len(d.history.lines))
		d.history.mu.Unlock()
	}
	g.label = d.actionLabel(label)
	g.mark = &actionMark{Operation: operation, Label: d.actionLabel(summary), SubAction: g.subAction}
	d.live = g
	d.activityChangedLocked()
}

func (g *outputGroup) EndAction(completed string) {
	d := g.display
	d.ui.view.Lock()
	defer d.ui.view.Unlock()
	g.clearPreviewLocked()
	if g.operation == "thinking" && !g.started.IsZero() {
		duration := time.Since(g.started)
		elapsed := "<1s"
		if duration >= time.Second {
			elapsed = duration.Round(time.Second).String()
		}
		completed = "Thought for " + elapsed
		// Thinking text is committed as it streams, before its duration is known.
		h := d.history
		h.mu.Lock()
		for id := max(g.firstLine, h.baseID); id < h.baseID+uint64(len(h.lines)); id++ {
			if m := h.marks[id]; m.Operation == "thinking" && m.Label != "" {
				m.Label = completed
				h.marks[id] = m
			}
		}
		if h.currentMark == g.mark {
			h.currentMark = &actionMark{Operation: g.operation, Label: completed}
		}
		h.mu.Unlock()
	}
	if d.live == g {
		d.live = nil
	}
	g.mark = nil
	if completed != "" {
		g.mark = &actionMark{Operation: g.operation, Label: d.actionLabel(completed), SubAction: g.subAction}
	}
	d.activityChangedLocked()
}

// SetPreview publishes a partial, already filtered Markdown line or a verbose
// tool header. It is replaced by the normal formatted write at the boundary.
func (g *outputGroup) SetPreview(text string, partial bool) {
	d := g.display
	d.ui.view.Lock()
	defer d.ui.view.Unlock()
	if text == g.preview {
		return
	}
	g.clearPreviewLocked()
	if text != "" {
		g.partial = partial
		g.preview = sanitizeDiffLine(d.ui.view.redaction.Text(redaction.Terminal, text), "<ESC>")
		d.preview = g
	}
	d.activityChangedLocked()
}

func (g *outputGroup) clearPreviewLocked() {
	if g.display.preview == g {
		g.display.preview = nil
	}
	g.preview = ""
}

func (d *agentDisplay) actionLabel(text string) string {
	return strings.Join(strings.Fields(sanitizeDiffLine(d.ui.view.redaction.Text(redaction.Terminal, text), "<ESC>")), " ")
}

func (d *agentDisplay) activityChangedLocked() {
	if d.staged {
		return
	}
	d.ui.signalPresentation()
	if d.ui.view.fixedInput && d.ui.activeAgent == d.id {
		d.ui.termView().PaintFixedLocked(0)
	}
}

func (v *TerminalView) ToggleActivityDetails() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if d, ok := v.display.(*agentDisplay); ok {
		d.details = !d.details
		v.RepaintActiveLocked(0)
	}
}

func (v *TerminalView) DisplaySnapshotLocked(processing, showTip bool) historySnapshot {
	if d, ok := v.display.(*agentDisplay); ok && v.fixedInput {
		d.history.mu.Lock()
		defer d.history.mu.Unlock()
		return d.projectLocked(d.rawViewLocked(true), d.details, v.width, processing, showTip)
	}
	return v.display.Snapshot()
}

// The final logical line can still be in the Markdown renderer. Overlay its
// safe preview for display without committing a second copy to history.
func (d *agentDisplay) rawViewLocked(allowPartial bool) historySnapshot {
	raw := d.history.snapshotLocked()
	if p := d.preview; p != nil && (allowPartial || !p.partial) {
		last := &raw.lines[len(raw.lines)-1]
		if last.text == "" {
			last.text = p.preview
		} else {
			raw.lines = append(raw.lines, historyLine{last.id + 1, p.preview})
		}
		raw.preview = true
	}
	return raw
}

// The projection reuses detailed line IDs so a paused viewport can find its
// position in either view. Spinner frames never enter the archived transcript.
func (d *agentDisplay) projectLocked(raw historySnapshot, details bool, width int, processing, showTip bool) historySnapshot {
	tipWanted := showTip && !details
	if d.live == nil && d.preview == nil && !tipWanted && (details || len(d.history.marks) == 0 && d.history.currentMark == nil) {
		return raw
	}
	result := historySnapshot{style: raw.style, cursor: raw.cursor, lines: make([]historyLine, 0, len(raw.lines)+1)}
	type subActionGroup struct {
		resultIndex int
		operation   string
		prefix      string
		label       string
		targets     []string
	}
	lastAction, lastPrefix := "", ""
	actionIndex := -1
	parallelIndex := -1
	var commands, targets []string
	var subGroups []subActionGroup
	color := width > 0 && d.ui.view.ColorEnabled()
	lastActionRow := func() int {
		if len(subGroups) > 0 {
			return subGroups[len(subGroups)-1].resultIndex
		}
		if parallelIndex >= 0 {
			return parallelIndex
		}
		return actionIndex
	}
	// markLast=false finishes a group segment that a plain failed/untrusted
	// sub-action interrupts: earlier groups are never the tree's last row.
	finishAction := func(hint string, markLast bool) {
		if actionIndex >= 0 && (width > 0 || len(targets) > 0) {
			line := &result.lines[actionIndex]
			line.text = formatActivityRow(lastAction, line.text, "", hint, width, d.ui.view.unicode, color, false, false, targets...)
		}
		if parallelIndex >= 0 && width > 0 {
			headerHint := ""
			if len(subGroups) == 0 {
				headerHint = hint
			}
			line := &result.lines[parallelIndex]
			line.text = formatActivityRow("parallel", line.text, "", headerHint, width, d.ui.view.unicode, color, false, false)
		}
		for i, g := range subGroups {
			rowHint := ""
			if markLast && i == len(subGroups)-1 {
				rowHint = hint
			}
			if width > 0 || len(g.targets) > 0 {
				line := &result.lines[g.resultIndex]
				text := g.label
				if len(g.targets) > 0 {
					text = g.prefix
				}
				line.text = formatActivityRow(g.operation, text, "", rowHint, width, d.ui.view.unicode, color, true, markLast && i == len(subGroups)-1, g.targets...)
			}
		}
		actionIndex = -1
		parallelIndex = -1
		targets = nil
		subGroups = nil
	}
	addAction := func(id uint64, operation, label string, subAction, live bool) {
		if subAction {
			if actionIndex >= 0 {
				result.lines = result.lines[:actionIndex+1]
				finishAction("", true)
			} else if last := lastActionRow(); last >= 0 {
				result.lines = result.lines[:last+1]
			}
			prefix, target := parallelSubActionTarget(operation, label)
			for i := range subGroups {
				g := &subGroups[i]
				if prefix != "" && g.operation == operation && g.prefix == prefix {
					// Retain one extra target to signal overflow, even for remote views.
					if len(g.targets) <= maxParallelTargets && !slices.Contains(g.targets, target) {
						g.targets = append(g.targets, target)
					}
					lastAction, lastPrefix = "", ""
					return
				}
				if prefix == "" && g.operation == operation && g.prefix == "" && g.label == label {
					lastAction, lastPrefix = "", ""
					return
				}
			}
			result.lines = append(result.lines, historyLine{id, label})
			g := subActionGroup{resultIndex: len(result.lines) - 1, operation: operation, prefix: prefix, label: label}
			if prefix != "" {
				g.targets = []string{target}
			}
			subGroups = append(subGroups, g)
			lastAction, lastPrefix = "", ""
			return
		}
		if operation == "parallel" {
			if last := lastActionRow(); last >= 0 {
				result.lines = result.lines[:last+1]
				finishAction("", true)
			}
			result.lines = append(result.lines, historyLine{id, label})
			parallelIndex = len(result.lines) - 1
			lastAction, lastPrefix = "", ""
			return
		}
		if parallelIndex >= 0 || len(subGroups) > 0 {
			result.lines = result.lines[:lastActionRow()+1]
			finishAction("", true)
		}
		if operation == "shell" && !live {
			if actionIndex < 0 || lastAction != "shell" {
				commands = nil
			}
			if list, ok := strings.CutPrefix(label, "Shell · "); ok {
				cmdList, meta, hasMeta := strings.Cut(list, " · ")
				hadCommands := len(commands)
				for _, name := range strings.Split(cmdList, ", ") {
					if name != "" && !slices.Contains(commands, name) && len(commands) < 5 {
						commands = append(commands, name)
					}
				}
				if len(commands) == 5 {
					commands[4] = "…"
				}
				if len(commands) > 0 {
					label = "Shell · " + strings.Join(commands, ", ")
					if hasMeta && meta != "" && hadCommands == 0 {
						label += " · " + meta
					}
				}
			} else if len(commands) > 0 {
				label = "Shell · " + strings.Join(commands, ", ")
			}
		}
		prefix, target := parallelActivityTarget(operation, label)
		line := historyLine{id, label}
		// A sequential call must not replace the preceding legacy parallel group.
		if actionIndex >= 0 && lastAction == operation && lastPrefix == prefix {
			result.lines = result.lines[:actionIndex+1]
			result.lines[actionIndex] = line
		} else {
			if actionIndex >= 0 {
				result.lines = result.lines[:actionIndex+1]
			}
			finishAction("", true)
			actionIndex = len(result.lines)
			result.lines = append(result.lines, line)
		}
		if prefix != "" {
			result.lines[actionIndex].text = prefix
			// Retain one extra target to signal overflow, even for remote views.
			if len(targets) <= maxParallelTargets && !slices.Contains(targets, target) {
				targets = append(targets, target)
			}
		}
		lastAction, lastPrefix = operation, prefix
	}
	for i, line := range raw.lines {
		mark, marked := d.history.marks[line.id]
		if line.id == d.history.baseID+uint64(len(d.history.lines)) && d.history.currentMark != nil {
			mark, marked = *d.history.currentMark, true
		}
		if raw.preview && i == len(raw.lines)-1 {
			marked = d.preview.mark != nil
			if marked {
				mark = *d.preview.mark
			}
		}
		if !details && marked {
			if isTodoActivityOperation(mark.Operation) {
				continue
			}
			if mark.Label != "" {
				addAction(line.id, mark.Operation, mark.Label, mark.SubAction, false)
			}
			continue
		}
		subChild := false
		if line.text != "" {
			if last := lastActionRow(); last >= 0 {
				// Keep one blank line between activity and the next answer.
				if len(result.lines) > last+2 {
					result.lines = result.lines[:last+2]
				}
				// A failed/untrusted sub-action is retained as an unmarked
				// trace row. It is still a child of the parallel group, so
				// groups before it must not take the tree's └─ connector.
				subChild = !details && plainSubActionLine(plainHistoryText(line.text))
				finishAction("", !subChild)
			}
		}
		if subChild && width > 0 && strings.HasPrefix(line.text, "  ") {
			// Align the retained trace row (2-space indent) with compact
			// tree rows (3 spaces). Width 0 (remote) keeps the raw line
			// unlabelled so the browser renders it verbatim.
			line.text = " " + line.text
		}
		result.lines = append(result.lines, line)
	}
	nextID := raw.lines[len(raw.lines)-1].id + 1
	liveAdded := false
	if live := d.live; live != nil && live.label != "" && !isTodoActivityOperation(live.operation) {
		if len(result.lines) > 0 && result.lines[len(result.lines)-1].text == "" {
			result.lines = result.lines[:len(result.lines)-1]
		}
		addAction(nextID, live.operation, live.label, live.subAction, true)
		result.live = true
		result.liveID = nextID
		liveAdded = true
	}
	hint := ""
	if processing && !result.live && !details {
		hint = "ctrl+o details"
	}
	finishAction(hint, true)
	if tipWanted && processing && width > 0 && len(result.lines) > 0 {
		if tip := d.ui.view.busyTipLocked(true, time.Now()); tip != "" {
			tipID := nextID
			if liveAdded {
				tipID++
			}
			// One blank line separates the tip from the last line; an
			// existing trailing blank already serves as the separator.
			if strings.TrimSpace(plainHistoryText(result.lines[len(result.lines)-1].text)) != "" {
				result.lines = append(result.lines, historyLine{tipID, ""})
				tipID++
			}
			indentCells := 4
			if liveAdded && d.live.subAction {
				indentCells = 6
			}
			for _, line := range formatBusyTip(tip, width, d.ui.view.unicode, color, indentCells) {
				result.lines = append(result.lines, historyLine{tipID, line})
				tipID++
			}
		}
	}
	return result
}

func isTodoActivityOperation(operation string) bool {
	switch operation {
	case "todo_add", "todo_update", "todo_done":
		return true
	default:
		return false
	}
}

func activityTone(operation string) string {
	switch operation {
	case "thinking":
		return "thinking"
	case "shell":
		return "shell"
	case "edit", "write":
		return "edit"
	default:
		return "tool"
	}
}

const maxParallelTargets = 4

// plainSubActionLine reports whether a plain (unmarked) retained line is the
// trace row of a failed or untrusted parallel sub-action: a tree connector,
// an optional failure status, a parallel verb, and the duration suffix the
// trace writer appends. Successful sub-actions carry marks instead and
// never reach this check.
func plainSubActionLine(plain string) bool {
	rest := plain
	for _, prefix := range []string{"  ├─ ", "  └─ ", "  +- ", `  \- `} {
		if strings.HasPrefix(rest, prefix) {
			rest = strings.TrimPrefix(rest, prefix)
			break
		}
	}
	if rest == plain {
		return false
	}
	rest = strings.TrimPrefix(rest, "✗ ")
	rest = strings.TrimPrefix(rest, "! ")
	labelled := false
	for _, verb := range []string{"Read ", "List ", "Search ", "View Image ", "Write ", "Edit "} {
		if strings.HasPrefix(rest, verb) {
			labelled = true
			break
		}
	}
	trimmed := strings.TrimSpace(plain)
	return labelled && strings.HasSuffix(trimmed, ")") && strings.Contains(trimmed, " (")
}

func parallelSubActionTarget(operation, label string) (string, string) {
	switch operation {
	case "write", "edit":
		prefix := "Write "
		if operation == "edit" {
			prefix = "Edit "
		}
		if target, ok := strings.CutPrefix(label, prefix); ok && target != "" {
			return prefix, target
		}
	case "read":
		if target, ok := strings.CutPrefix(label, "Read "); ok && target != "" {
			return "Read ", target
		}
	case "list":
		if target, ok := strings.CutPrefix(label, "List "); ok && target != "" {
			return "List ", target
		}
	case "search":
		if target, ok := strings.CutPrefix(label, "Search workspace for "); ok && target != "" {
			return "Search workspace for ", target
		}
		if target, ok := strings.CutPrefix(label, "Search "); ok && target != "" {
			return "Search ", target
		}
	case "view_image":
		if target, ok := strings.CutPrefix(label, "View Image "); ok && target != "" {
			return "View Image ", target
		}
	}
	return "", ""
}

func parallelActivityTarget(operation, label string) (string, string) {
	var prefix string
	switch operation {
	case "read":
		prefix = "Parallel Read "
	case "list":
		prefix = "Parallel List "
	case "search":
		prefix = "Parallel Search workspace for "
	case "view_image":
		prefix = "Parallel View Image "
	default:
		return "", ""
	}
	if target, ok := strings.CutPrefix(label, prefix); ok && target != "" {
		return prefix, target
	}
	return "", ""
}

// Prefer complete targets. Only clip a target if even the first one cannot fit.
func parallelActivityLabel(prefix string, targets []string, width int, unicode bool) string {
	ellipsis := interfaceGlyph(unicode, "…", "...")
	display := targets
	if len(targets) > 1 {
		display = make([]string, 0, len(targets))
		for _, target := range targets {
			name := stripTargetMetadata(target)
			if !slices.Contains(display, name) {
				display = append(display, name)
			}
		}
	}
	for n := min(len(display), maxParallelTargets); n > 0; n-- {
		label := prefix + strings.Join(display[:n], ", ")
		if n < len(display) {
			label += ", " + ellipsis
		}
		if width <= 0 || visibleWidth(label) <= width {
			return label
		}
	}
	return truncateDiffLine(prefix+display[0]+ellipsis, width, unicode)
}

func stripTargetMetadata(target string) string {
	if head, _, ok := strings.Cut(target, " · "); ok {
		target = head
	}
	if idx := strings.Index(target, " (+"); idx > 0 && strings.HasSuffix(target, ")") {
		target = target[:idx]
	}
	if strings.HasSuffix(target, " [anchors]") {
		target = strings.TrimSuffix(target, " [anchors]")
	}
	return target
}

// Keep the marker distinct from the assistant's filled Markdown bullet.
// The hint yields to the action and spinner on narrow terminals.
func formatActivityRow(operation, label, spinner, hint string, width int, unicode, color, subAction, lastSubAction bool, targets ...string) string {
	if width == 0 && len(targets) > 0 {
		return parallelActivityLabel(label, targets, 0, true)
	}
	prefix := interfaceGlyph(unicode, "  ▸ ", "  > ")
	if subAction {
		if lastSubAction {
			prefix = interfaceGlyph(unicode, "   └─ ", `   \- `)
		} else {
			prefix = interfaceGlyph(unicode, "   ├─ ", "   +- ")
		}
	}
	if !unicode {
		ascii := strings.NewReplacer(" · ", " - ", "…", "...")
		label = ascii.Replace(label)
		for i, target := range targets {
			targets[i] = ascii.Replace(target)
		}
	}
	if spinner != "" {
		spinner = " (" + spinner + ")"
	}
	if width <= visibleWidth(prefix)+visibleWidth(spinner) {
		if spinner != "" {
			return truncateDiffLine(strings.TrimSpace(spinner), width, unicode)
		}
		if len(targets) > 0 {
			label = parallelActivityLabel(label, targets, 0, unicode)
		}
		return truncateDiffLine(strings.TrimSpace(prefix)+" "+label, width, unicode)
	}
	if hint != "" && width >= visibleWidth(prefix)+visibleWidth(spinner)+len(hint)+16 {
		hint = "  " + hint
	} else {
		hint = ""
	}
	available := width - visibleWidth(prefix) - visibleWidth(spinner) - len(hint)
	if len(targets) > 0 {
		label = parallelActivityLabel(label, targets, available, unicode)
	} else {
		label = truncateDiffLine(label, available, unicode)
	}
	if !color {
		return prefix + label + spinner + hint
	}
	accent := cyan
	switch activityTone(operation) {
	case "thinking":
		accent = magenta
	case "shell":
		accent = blue
	case "edit":
		accent = green
	}
	verb, target, _ := strings.Cut(label, " ")
	body := accent + prefix + verb + reset
	if target != "" {
		body += " " + target
	}
	if spinner != "" {
		body += accent + spinner + reset
	}
	// Keep the ctrl+o hint muted. The activity label is the primary text.
	if hint != "" {
		body += gray + hint + reset
	}
	return body
}
