package tui

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"qcode/internal/session"
	"qcode/internal/termtext"
	qtheme "qcode/internal/theme"
)

// RenderInput receives committed editor state after every edit, including
// deletion, paste and history navigation. The editor lock is released first.
func (v *TerminalView) RenderInput(prompt, line string, pos int) {
	display, displayPos := line, pos
	if ctrl := v.inputCtrl(); ctrl != nil {
		display, displayPos = ctrl.DisplayInput(line, pos)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if ctrl := v.inputCtrl(); ctrl != nil && ctrl.panelEditor(display, displayPos, v.redaction) {
		v.PaintFixedLocked(0)
		return
	}
	v.inputLabel, v.inputText, v.inputPosition = prompt, line, pos
	if ctrl := v.inputCtrl(); ctrl != nil && ctrl.isMemoDraft(v.activeAgentID()) {
		display, displayPos = memoInputDisplay(v.redaction, line, pos)
	}
	v.inputDisplay, v.inputDisplayPosition = display, displayPos
	ctrl := v.inputCtrl()
	pending := ctrl != nil && ctrl.HasPendingTab()
	if !pending && ctrl != nil && (prompt == inputPrompt || prompt == planInputPrompt || prompt == skillPlanInputPrompt) {
		if ctrl.SetDraft(v.activeAgentID(), line) {
			v.signalPresentation()
		}
	}
	v.PaintFixedLocked(0)
}

// inputUnit is one display unit of the composer draft: the cells it paints
// plus the rune range it covers in the source text. raw may differ from the
// source when a cluster is wider than the row it lands on.
type inputUnit struct {
	raw   string
	width int
	start int
	end   int
	space bool
}

// inputRow is one rendered composer row. start and end delimit the source
// rune range the row covers, including break and newline characters that are
// never painted, so a logical cursor index maps back to exactly one row.
type inputRow struct {
	units []inputUnit
	start int
	end   int
	width int
}

// inputRows word-wraps the composer draft by display cells. Row 0 carries the
// prompt label and spans the full width; every later row starts with an
// indent gutter aligned under the label, so a wrapped draft reads as one
// block beneath the prompt. A soft break happens after the last space so
// whole words move to the next row together; only a word wider than the
// gutter hard-splits, and no unit is ever dropped: concatenating the rows
// without the indent gutter reproduces text exactly (newlines included). The
// cursor is a rune index into text and maps to the row covering that index
// plus its screen column; a cursor that reaches a full row's last cell moves
// to column 0 of the next row instead of the right margin.
func inputRows(text string, cursor, width, indent int) ([]string, int, int) {
	width = max(1, width)
	indent = max(0, min(indent, width-1))
	gutter := width - indent // content cells on continuation rows
	rows := []inputRow{{start: 0}}
	capacity := func() int {
		if len(rows) == 1 {
			return width
		}
		return gutter
	}
	i := 0
	for _, unit := range termtext.Units(text) {
		w, raw := unit.Width, unit.Text
		count := utf8.RuneCountInString(raw)
		start := i
		i += count
		if strings.ContainsAny(raw, "\r\n") {
			// A hard break ends the current row, unless wrapping already
			// left us at the start of an empty row. The break character is
			// not painted but stays inside the row it terminates so the
			// cursor keeps its logical position.
			if last := len(rows) - 1; len(rows[last].units) > 0 || rows[last].width > 0 {
				rows[last].end = i
				rows = append(rows, inputRow{start: i, end: i})
			} else {
				rows[last].end = i
			}
			continue
		}
		row := &rows[len(rows)-1]
		// A cluster wider than an empty row (possible only on very narrow
		// gutters) paints as "?" instead of overflowing its cells.
		if row.width == 0 && w > capacity() {
			raw, w = "?", 1
		}
		if row.width+w > capacity() {
			// Break after the last space when the word tail fits a fresh
			// continuation row; otherwise split in place so text is kept
			// whole instead of leaving a hole or losing characters.
			split, moved := -1, 0
			if s := lastInputBreak(row.units); s >= 0 {
				for _, u := range row.units[s+1:] {
					moved += u.width
				}
				if moved+w <= gutter {
					split = s
				}
			}
			if split >= 0 {
				tail := append([]inputUnit(nil), row.units[split+1:]...)
				boundary := start
				if len(tail) > 0 {
					boundary = tail[0].start
				}
				row.units = row.units[:split+1]
				row.width -= moved
				row.end = boundary
				rows = append(rows, inputRow{start: boundary, end: i, units: tail, width: moved})
			} else {
				row.end = start
				rows = append(rows, inputRow{start: start, end: i})
			}
			row = &rows[len(rows)-1]
			if row.width == 0 && w > capacity() {
				raw, w = "?", 1
			}
		}
		row.units = append(row.units, inputUnit{raw: raw, width: w, start: start, end: i, space: raw == " "})
		row.width += w
		rows[len(rows)-1].end = i
	}

	// Map the logical cursor to the row covering its rune index and to a
	// screen column that includes the indent gutter of continuation rows.
	total := utf8.RuneCountInString(text)
	rowIndex, col := 0, 0
	switch {
	case cursor <= 0:
	case cursor >= total:
		rowIndex = len(rows) - 1
		col = rows[rowIndex].width
	default:
		for rowIndex < len(rows)-1 && cursor >= rows[rowIndex].end {
			rowIndex++
		}
		for _, u := range rows[rowIndex].units {
			if u.end <= cursor {
				col += u.width
			}
		}
	}
	rowWidth := width
	if rowIndex > 0 {
		rowWidth = gutter
	}
	if col >= rowWidth {
		rowIndex++
		col = 0
		if rowIndex == len(rows) {
			rows = append(rows, inputRow{start: total, end: total})
		}
	}

	out := make([]string, len(rows))
	for index, r := range rows {
		var b strings.Builder
		if index > 0 {
			b.WriteString(strings.Repeat(" ", indent))
		}
		for _, u := range r.units {
			b.WriteString(u.raw)
		}
		out[index] = b.String()
	}
	if rowIndex > 0 {
		col += indent
	}
	return out, rowIndex, col
}

// lastInputBreak finds the last space with visible content before it: the
// point where a soft break keeps whole words on the row they started on.
func lastInputBreak(units []inputUnit) int {
	for i := len(units) - 1; i >= 0; i-- {
		if !units[i].space {
			continue
		}
		before := 0
		for _, u := range units[:i] {
			before += u.width
		}
		if before > 0 {
			return i
		}
	}
	return -1
}

// PaintFixedLocked owns the entire screen, including the cursor. No editor
// escape sequences or candidate text are passed through conversation history.
func (v *TerminalView) PaintFixedLocked(direction int) {
	if v.commandViewActive {
		return
	}
	ctrl := v.inputCtrl()
	if ctrl != nil && ctrl.IsRaw() {
		v.inputFrame = ""
		return
	}
	if v.out == nil || v.height < 1 || v.width < 1 {
		return
	}
	label := plainHistoryText(v.inputLabel)
	var summary session.Summary
	manager := v.manager()
	activeAgent := v.activeAgentID()
	if manager != nil {
		summary, _ = manager.Summary(activeAgent)
	}
	v.panel = v.panelFields()
	color := v.ColorEnabled()
	hasArtifact := false
	if manager != nil && (v.inputLabel == planInputPrompt || v.inputLabel == skillPlanInputPrompt) {
		if value, ok := manager.Runner(activeAgent); ok {
			_, hasArtifact = decisionArtifactForRunner(value)
		}
	}
	frame := composerMode(v.inputLabel, v.inputText, summary, v.unicode, hasArtifact)
	standard := v.inputLabel == inputPrompt || v.inputLabel == planInputPrompt || v.inputLabel == skillPlanInputPrompt
	boxed := v.height >= 10 && v.width >= 10
	inputWidth := v.width
	top, below := 0, 0
	if boxed {
		frame.layout(v.panel, v.width, v.unicode, color, !v.ActiveQueueLocked().expanded && !v.ActiveTodoLocked().expanded)
		top, below = len(frame.header), 1
		if frame.hints != "" && v.height >= 13 {
			below++
		}
		inputWidth -= 4
	}
	if standard {
		label = interfaceGlyph(v.unicode, "❯ ", "> ")
		if !boxed && v.width >= 12 {
			prefix := frame.title
			if prefix == "PROMPT" && (v.panel.mode == "PLAN" || v.panel.mode == "SKILL PLAN") {
				prefix = v.panel.mode
			}
			label = prefix + " " + label
		}
	}
	display, pos := v.inputDisplay, v.inputDisplayPosition
	if standard && ctrl != nil {
		if images := ctrl.draftImages(activeAgent); len(images) > 0 {
			prefix := session.ImageLabels(len(images)) + " "
			display = prefix + display
			pos += len(prefix)
		}
	}
	rows, cy, cx := inputRows(label+display, utf8.RuneCountInString(label)+pos, inputWidth, termtext.Width(label))
	queued := v.QueuedPromptsLocked()
	panelActive := false
	if ctrl != nil {
		panelRows, cyPanel, cxPanel := ctrl.panelRows(v.width, v.height, v.unicode, color)
		if len(panelRows) > 0 {
			panelActive = true
			rows, cy, cx = panelRows, cyPanel, cxPanel
			boxed = false
			top, below = 0, 0
			standard = false
		}
	}

	if panelActive {
		queued = nil
	}
	queue := v.ActiveQueueLocked()
	previewLimit := queuePreviewLimit(queued)
	var queueRows []queuedDisplayRow
	if len(queued) > 0 {
		queueWidth := v.width
		if queue.expanded {
			queueWidth = max(1, queueWidth-2)
		}
		queueRows = queueDisplayRows(queued, queueWidth, v.unicode)
	}
	todo := v.ActiveTodoLocked()
	var todoItems []todoItem
	todoDoneCount := 0
	todoLive := false
	if !panelActive {
		if items, done, _, ok := v.TodoSnapshotLocked(); ok && len(items) > 0 && !todoAllDone(items) {
			todoItems, todoDoneCount, todoLive = items, done, true
		}
	}
	if !todoLive && !panelActive {
		todo.expanded, todo.anchor = false, 0
	}
	var todoRows []todoDisplayRow
	var todoPreview []todoDisplayRow
	if todoLive {
		todoRows = todoDisplayRows(todoItems, v.width, v.unicode)
		todoPreview = todoDisplayRows(todoPreviewItems(todoItems, todoPreviewRows), v.width, v.unicode)
	}
	bar := v.panel.statusRow(v.width, v.unicode, color)
	statusN := 0
	if bar != "" {
		statusN = 1
	}
	footer := min(1+statusN, max(0, v.height-2))
	available := max(0, v.height-footer-top-below-5)
	if panelActive {
		available = max(0, available-len(rows))
	}
	latest := v.LatestPromptRowsLocked(min(3, available))

	inputLimit := v.height - top - below - 5 - statusN - len(latest)
	if len(queued) > 0 {
		reserve := min(previewLimit, len(queueRows), max(1, v.height-footer-5-len(latest)))
		inputLimit = min(inputLimit, v.height-footer-top-below-4-len(latest)-reserve)
	}
	if panelActive {
		inputLimit = len(rows)
	}
	inputHeight := min(len(rows), max(1, inputLimit))
	start := max(0, cy-inputHeight+1)
	rows = rows[start:min(len(rows), start+inputHeight)]
	cy -= start
	promptRow := v.height - footer - below - len(rows) + 1
	panelEnd := max(1, promptRow-top-1)
	if len(queued) == 0 && !panelActive {
		queue.expanded, queue.anchorID, queue.anchorRow = false, "", 0
	}
	historyDirection := direction
	if queue.expanded && len(queued) > 0 {
		historyDirection = 0
	}
	if todo.expanded && todoLive {
		historyDirection = 0
	}
	suggestions := slashSuggestions(v.inputText)
	if panelActive || v.inputLabel != inputPrompt && v.inputLabel != planInputPrompt && v.inputLabel != skillPlanInputPrompt {
		suggestions = nil
	}
	baseOutputStart := 2 + len(latest)
	sepL := 0
	if len(latest) > 0 && panelEnd > baseOutputStart {
		sepL = 1
	}
	outputStart := baseOutputStart + sepL
	total := panelEnd - outputStart
	minOutput := 2
	if len(queued) > 0 && total < 3 {
		minOutput = 1
	}
	extras := max(0, total-minOutput)
	hasQueue := len(queueRows) > 0
	hasSugg := len(suggestions) > 0
	sepsNeeded := 0
	if hasQueue && hasSugg {
		sepsNeeded = 2
	} else if hasQueue || hasSugg {
		sepsNeeded = 1
	}
	queueHeight := 0
	count := 0
	outputHeight := 0
	sepO, sepS := 0, 0
	if extras >= sepsNeeded {
		extrasForPanels := extras - sepsNeeded
		if hasQueue && extrasForPanels > 0 {
			queueHeight = min(previewLimit, len(queueRows), extrasForPanels)
		}
		if hasSugg {
			count = min(len(suggestions), max(0, extrasForPanels-queueHeight))
		}
		if queue.expanded && queueHeight > 0 {
			room := max(0, extrasForPanels-count)
			queueHeight = min(1+len(queueRows), room, max(queueHeight, 2*room/3))
		}
		if (hasQueue && queueHeight == 0) || (hasSugg && count == 0) {
			sepL = 0
			outputStart = baseOutputStart
			total = panelEnd - outputStart
			minOutput = 2
			if len(queued) > 0 && total < 3 {
				minOutput = 1
			}
			extras = max(0, total-minOutput)
			queueHeight = 0
			if len(queued) > 0 && extras > 0 {
				queueHeight = min(previewLimit, len(queueRows), extras)
			}
			count = min(len(suggestions), extras-queueHeight)
			if queue.expanded && queueHeight > 0 {
				room := extras - count
				queueHeight = min(1+len(queueRows), room, max(queueHeight, 2*room/3))
			}
			outputHeight = max(0, panelEnd-count-queueHeight-outputStart)
			sepO, sepS = 0, 0
		} else {
			if queueHeight > 0 || count > 0 {
				sepO = 1
			}
			if queueHeight > 0 && count > 0 {
				sepS = 1
			}
			actualSeps := sepO + sepS
			outputHeight = max(0, total-count-queueHeight-actualSeps)
			if outputHeight < minOutput && (count > 0 || queueHeight > 0 || len(latest) > 0) {
				withoutTotal := panelEnd - baseOutputStart
				withoutMin := 2
				if len(queued) > 0 && withoutTotal < 3 {
					withoutMin = 1
				}
				withoutExtras := max(0, withoutTotal-withoutMin)
				withoutQueue := 0
				if len(queued) > 0 && withoutExtras > 0 {
					withoutQueue = min(previewLimit, len(queueRows), withoutExtras)
				}
				withoutCount := min(len(suggestions), withoutExtras-withoutQueue)
				withoutOutput := max(0, withoutTotal-withoutCount-withoutQueue)
				if withoutOutput >= withoutMin && withoutOutput > outputHeight {
					sepL = 0
					outputStart = baseOutputStart
					total = withoutTotal
					minOutput = withoutMin
					extras = withoutExtras
					queueHeight = withoutQueue
					count = withoutCount
					if queue.expanded && queueHeight > 0 {
						room := extras - count
						queueHeight = min(1+len(queueRows), room, max(queueHeight, 2*room/3))
						count = min(len(suggestions), extras-queueHeight)
						withoutOutput = max(0, panelEnd-count-queueHeight-outputStart)
					}
					outputHeight = withoutOutput
					sepO, sepS = 0, 0
				}
			}
			if outputHeight == 0 && count == 0 && queueHeight == 0 {
				sepL = 0
				outputStart = baseOutputStart
				total = panelEnd - outputStart
				sepO, sepS = 0, 0
			}
		}
	} else {
		sepL = 0
		outputStart = baseOutputStart
		total = panelEnd - outputStart
		minOutput = 2
		if len(queued) > 0 && total < 3 {
			minOutput = 1
		}
		extras = max(0, total-minOutput)
		if len(queued) > 0 && extras > 0 {
			queueHeight = min(previewLimit, len(queueRows), extras)
		}
		count = min(len(suggestions), extras-queueHeight)
		if queue.expanded && queueHeight > 0 {
			room := extras - count
			queueHeight = min(1+len(queueRows), room, max(queueHeight, 2*room/3))
		}
		outputHeight = max(0, panelEnd-count-queueHeight-outputStart)
		sepO, sepS = 0, 0
	}
	todoHeight := 0
	sepT := 0
	sepTodoFollowup := 0
	todoDesired := 0
	if todoLive {
		if todo.expanded {
			todoDesired = 1 + len(todoRows)
		} else {
			todoDesired = 1 + min(todoPreviewRows, len(todoPreview))
		}
	}
	if todoDesired > 0 && outputHeight > minOutput {
		room := outputHeight - minOutput
		if room > todoDesired {
			todoHeight, sepT = todoDesired, 1
			if count > 0 || queueHeight > 0 {
				if sepO > 0 {
					sepT = 0
				}
				sepTodoFollowup = min(1, room-todoDesired-sepT)
			}
		} else {
			todoHeight = room
		}
	}
	outputHeight -= todoHeight + sepT + sepTodoFollowup
	if historyDirection == 0 && direction != 0 && outputHeight > 0 {
		queueCanScroll := false
		if queue.expanded && len(queued) > 0 && len(queueRows) > 0 && queueHeight > 1 {
			size := queueHeight - 1
			start := 0
			if queue.anchorID != "" {
				for i, row := range queueRows {
					if row.id == queue.anchorID && row.row <= queue.anchorRow {
						start = i
					}
				}
			}
			maxStart := max(0, len(queueRows)-size)
			clamped := max(0, min(start, maxStart))
			newStart := max(0, min(start-direction*size, maxStart))
			queueCanScroll = newStart != clamped
		}
		todoCanScroll := false
		if todo.expanded && todoLive && len(todoRows) > 0 && todoHeight > 1 {
			size := max(0, todoHeight-1)
			maxAnchor := max(0, len(todoRows)-size)
			clamped := max(0, min(todo.anchor, maxAnchor))
			newAnchor := max(0, min(maxAnchor, todo.anchor-direction*size))
			todoCanScroll = newAnchor != clamped
		}
		if !queueCanScroll && !todoCanScroll {
			historyDirection = direction
		}
	}
	v.ActiveViewportLocked().visibleRows = outputHeight
	screenRows := make([]string, v.height+1)
	if manager != nil && v.height > 3 {
		screenRows[1] = tabBar(manager.List(), activeAgent, v.views(), v.width, v.unicode, color)
	}
	for i, row := range latest {
		screenRows[i+2] = row
	}
	host := v.currentHost()
	hasRemoteLogin := host != nil && host.HasRemoteLogin()
	v.inputActivityRow = 0
	if outputHeight > 0 && v.display != nil {
		running := summary.Status == session.StatusRunning
		snapshot := v.DisplaySnapshotLocked(running, running && outputHeight >= busyTipMinOutputRows)
		page := v.ActiveViewportLocked().page(v.RenderHistoryRowsLocked(snapshot), outputHeight, historyDirection)
		for i, row := range page {
			screenRows[i+outputStart] = row.text
			if snapshot.live && row.position.line == snapshot.liveID && !hasRemoteLogin {
				v.inputActivityRow = i + outputStart
				screenRows[v.inputActivityRow] = v.ActivityRowLocked(time.Now(), summary.Status)
			}
		}
	}
	if hasRemoteLogin && outputHeight > 0 {
		for i := 0; i < outputHeight; i++ {
			screenRows[i+outputStart] = ""
		}
		for i, row := range host.RemoteLoginRows(v.width, outputHeight) {
			if i == 0 {
				row = host.RemoteLoginHeading(row)
			}
			screenRows[i+outputStart] = row
		}
	}
	for i := 0; i < count; i++ {
		text := fmt.Sprintf("  %-8s %s", suggestions[i].name, suggestions[i].description)
		if suggestions[i].subcommand {
			text = fmt.Sprintf("    %s %s", suggestions[i].name, suggestions[i].description)
		}
		if color {
			if suggestions[i].subcommand {
				text = fmt.Sprintf("    %s%s%s %s%s%s", green, suggestions[i].name, reset, dim, suggestions[i].description, reset)
			} else {
				text = fmt.Sprintf("  %s%-8s%s %s%s%s", bold+cyan, suggestions[i].name, reset, dim, suggestions[i].description, reset)
			}
		}
		if i == count-1 && len(suggestions) > count {
			text += " (type to filter)"
		}
		screenRows[panelEnd-queueHeight-sepS-count+i] = truncateDiffLine(text, v.width, v.unicode)
	}
	if todoHeight > 0 {
		todoStart := panelEnd - queueHeight - sepS - count - todoHeight - sepTodoFollowup
		header := todoHeader(todoDoneCount, len(todoItems), v.width, todo.expanded)
		if color {
			header = panelHeading(header, color)
		}
		screenRows[todoStart] = truncateDiffLine(header, v.width, v.unicode)
		visible := todoRows
		if todo.expanded {
			size := max(0, todoHeight-1)
			if direction != 0 {
				todo.anchor = max(0, min(max(0, len(todoRows)-size), todo.anchor-direction*size))
			}
			start := max(0, min(todo.anchor, max(0, len(todoRows)-size)))
			todo.anchor = start
			visible = nil
			if start < len(todoRows) {
				visible = todoRows[start:min(len(todoRows), start+size)]
			}
		} else {
			visible = todoPreview
			if len(visible) > max(0, todoHeight-1) {
				visible = visible[:max(0, todoHeight-1)]
			}
		}
		for i, row := range visible {
			text := row.text
			if color {
				switch row.status {
				case "done":
					text = dim + green + text + reset
				case "doing":
					text = bold + yellow + text + reset
				default:
					if row.done {
						text = dim + green + text + reset
					}
				}
			}
			screenRows[todoStart+1+i] = truncateDiffLine(text, v.width, v.unicode)
		}
	}
	if queueHeight > 0 {
		queueStart := panelEnd - queueHeight
		visible := queueRows[:min(len(queueRows), queueHeight)]
		if queue.expanded {
			header := "Alt+Q: close | Up/Down: select | Delete: remove | Esc: back"
			if v.width < 30 {
				header = "Alt+Q PgUp/Dn"
			}
			if color {
				header = shortcutHints(header, color)
			}
			screenRows[queueStart] = truncateDiffLine(header, v.width, v.unicode)
			queueStart++
			visible = queue.page(queueRows, queueHeight-1, direction)
		}
		hasQueueHeading := false
		for _, item := range visible {
			if item.heading && item.text == "Queued" {
				hasQueueHeading = true
			}
		}
		for i, item := range visible {
			text := item.text
			if item.heading && text != "" {
				if !queue.expanded && (text == "Queued" || !hasQueueHeading) {
					text = queueHeading(text, v.width)
				}
				if color {
					text = panelHeading(text, color)
				}
			} else if !item.heading && queue.expanded && item.id == queue.selectedID {
				text = "> " + text
			}
			screenRows[queueStart+i] = truncateDiffLine(text, v.width, v.unicode)
		}
	}
	promptStyle := ""

	if boxed {
		copy(screenRows[promptRow-top:promptRow], frame.header)
		screenRows[promptRow+len(rows)+below-1] = frame.bottom
		if below == 2 {
			hint := frame.hintLine(inputWidth, v.unicode)
			content := strings.Repeat(" ", inputWidth-visibleWidth(hint)) + shortcutHints(hint, color)
			screenRows[promptRow+len(rows)] = frame.body(content, v.width)
		}
		if standard && color {
			promptStyle = cyan + bold
		}
		cx += 2
	}
	for i, row := range rows {
		if i == 0 && start == 0 && promptStyle != "" && strings.HasPrefix(row, label) {
			row = promptStyle + label + reset + row[len(label):]
		}
		if boxed {
			if standard && display == "" && i == 0 && inputWidth > visibleWidth(row) {
				row += panelStyle(truncateDiffLine(frame.placeholder, inputWidth-visibleWidth(row), v.unicode), gray, color)
			}
			row = frame.body(row, v.width)
		}
		screenRows[promptRow+i] = row
	}
	taskRow := v.height - statusN
	v.inputTaskRow = 0
	if footer == 1+statusN {
		v.inputTaskRow = taskRow
		screenRows[taskRow] = v.FixedTaskIndicatorMessageLocked(summary, time.Now())
	}
	if footer > 0 && statusN > 0 {
		screenRows[v.height] = bar
	}
	v.statusBarText = bar
	v.WriteFixedScreenLocked(screenRows, promptRow+cy, cx+1)
}

// WriteFixedScreenLocked diffs rows, then overwrites only their changed spans.
// Spinner ticks and typing leave unchanged text and cursor visibility alone.
func (v *TerminalView) WriteFixedScreenLocked(screenRows []string, cursorRow, cursorColumn int) {
	full := v.inputFrame == "" || len(v.inputScreenRows) != len(screenRows)
	changed := full || cursorRow != v.inputCursorRow || cursorColumn != v.inputCursorColumn
	if !changed {
		for row := 1; row < len(screenRows); row++ {
			if screenRows[row] != v.inputScreenRows[row] {
				changed = true
				break
			}
		}
	}
	if !changed {
		return
	}

	var rows strings.Builder
	for row := 1; row < len(screenRows); row++ {
		if !full && screenRows[row] == v.inputScreenRows[row] {
			continue
		}
		previous, painted := "", screenRows[row]
		if !full {
			previous = v.inputScreenRows[row]
		}
		if v.ColorEnabled() {
			palette := v.CurrentTheme()
			if row == v.height && v.height >= 3 && v.panel.hasMetrics() && palette.Background != "" {
				palette.Background = qtheme.PinnedPromptBackground(palette)
			}
			painted = qtheme.PaintRow(painted, v.width, palette)
			if !full {
				previous = qtheme.PaintRow(previous, v.width, palette)
			}
		}
		if column, text := fixedRowDiff(previous, painted, v.width, full); text != "" {
			fmt.Fprintf(&rows, "\x1b[%d;%dH%s", row, column, text)
		}
	}
	keepCursor := !full && cursorRow == v.inputCursorRow && cursorColumn == v.inputCursorColumn
	if rows.Len() == 0 && keepCursor {
		v.inputScreenRows = screenRows
		return
	}
	var output strings.Builder
	if full {
		output.WriteString("\x1b[?25l")
	} else if keepCursor {
		output.WriteString("\x1b[s")
	}
	output.WriteString("\x1b[?7l")
	if full {
		output.WriteString("\x1b[0m\x1b[r")
	}
	output.WriteString(rows.String())
	output.WriteString("\x1b[?7h")
	if keepCursor {
		output.WriteString("\x1b[u")
	} else {
		fmt.Fprintf(&output, "\x1b[%d;%dH", cursorRow, cursorColumn)
	}
	if full {
		output.WriteString("\x1b[?25h")
	}
	if _, err := v.out.WriteString(output.String()); err != nil {
		return
	}
	v.inputFrame = "painted"
	v.inputScreenRows = screenRows
	v.inputCursorRow = cursorRow
	v.inputCursorColumn = cursorColumn
}
