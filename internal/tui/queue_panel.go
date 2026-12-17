package tui

import (
	"fmt"
	"strings"

	"qcode/internal/lineedit"
	"qcode/internal/redaction"
	"qcode/internal/session"
)

// queuePanel belongs to screenMu, alongside the active tab's history viewport.
type queuePanel struct {
	selectedID string
	expanded   bool
	anchorID   string
	anchorRow  int
}

type queuedDisplayRow struct {
	id      string
	row     int
	text    string
	heading bool
}

func (v *TerminalView) QueuedPromptsLocked() []session.QueuedPrompt {
	manager := v.manager()
	active := v.activeAgentID()
	if source, ok := manager.(promptController); ok {
		return redaction.Copy(v.redaction, redaction.Terminal, source.PendingInputs(active))
	}
	if source, ok := manager.(interface {
		QueuedPrompts(string) []session.QueuedPrompt
	}); ok {
		return redaction.Copy(v.redaction, redaction.Terminal, source.QueuedPrompts(active))
	}
	return nil
}

func (v *TerminalView) ActiveQueueLocked() *queuePanel {
	if view := v.activeView(); view != nil {
		return &view.queue
	}
	return &v.queue
}

func (v *TerminalView) ToggleQueuePanel() {
	if ctrl := v.inputCtrl(); ctrl != nil && ctrl.QuestionnaireActive() {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.QueuedPromptsLocked()) == 0 {
		return
	}
	panel := v.ActiveQueueLocked()
	panel.expanded = !panel.expanded
	if panel.expanded {
		panel.anchorID, panel.anchorRow = "", 0
	}
	v.RepaintActiveLocked(0)
}

func queuePreviewLimit(items []session.QueuedPrompt) int {
	steer, queued := false, false
	for _, item := range items {
		if item.Intent == session.IntentSteer {
			steer = true
		} else {
			queued = true
		}
	}
	if steer && queued {
		return 6
	}
	return 4
}

func queueDisplayRows(items []session.QueuedPrompt, width int, unicodeEnabled bool) []queuedDisplayRow {
	var steers, queued []session.QueuedPrompt
	for _, item := range items {
		if item.Intent == session.IntentSteer {
			steers = append(steers, item)
		} else {
			queued = append(queued, item)
		}
	}
	var rows []queuedDisplayRow
	for _, group := range []struct {
		title string
		items []session.QueuedPrompt
	}{{"Steer", steers}, {"Queued", queued}} {
		if len(group.items) == 0 {
			continue
		}
		// Anchor section headings to their first item without making them
		// selectable prompt rows.
		firstID := group.items[0].RequestID
		if len(rows) > 0 {
			rows = append(rows, queuedDisplayRow{id: firstID, row: -2, heading: true})
		}
		rows = append(rows, queuedDisplayRow{id: firstID, row: -1, text: group.title, heading: true})
		for index, item := range group.items {
			connector := " " + interfaceGlyph(unicodeEnabled, "│", "|") + "  "
			continuation := connector
			if index == len(group.items)-1 {
				connector = " " + interfaceGlyph(unicodeEnabled, "╰─", "+-") + " "
				continuation = "    "
			}
			number := ""
			if group.title == "Queued" {
				number = fmt.Sprintf("%d. ", index+1)
				continuation += strings.Repeat(" ", len(number))
			}
			rowNumber := 0
			for lineIndex, line := range strings.Split(item.Prompt, "\n") {
				prefix := continuation
				if lineIndex == 0 {
					prefix = connector + number
				}
				plain := sanitizeDiffLine(strings.ReplaceAll(line, "\t", " "), "<ESC>")
				for _, wrapped := range strings.Split(wrapANSI(prefix+plain, max(1, width), continuation), "\n") {
					rows = append(rows, queuedDisplayRow{id: item.RequestID, row: rowNumber, text: wrapped})
					rowNumber++
				}
			}
		}
	}
	return rows
}

func queueHeading(title string, width int) string {
	if width < 30 {
		if title == "Queued" {
			title = "Q"
		}
		return title + " Alt+Q"
	}
	return title + " | Alt+Q: expand"
}

func (p *queuePanel) page(rows []queuedDisplayRow, size, direction int) []queuedDisplayRow {
	if len(rows) == 0 || size <= 0 {
		return nil
	}
	start := 0
	if p.anchorID != "" {
		for i, row := range rows {
			if row.id == p.anchorID && row.row <= p.anchorRow {
				start = i
			}
		}
	}
	start = max(0, min(start-direction*size, max(0, len(rows)-size)))
	p.anchorID, p.anchorRow = rows[start].id, rows[start].row
	return rows[start:min(len(rows), start+size)]
}

func (v *TerminalView) HandlePendingPanelKey(key rune) bool {
	if ctrl := v.inputCtrl(); ctrl != nil && ctrl.QuestionnaireActive() {
		return ctrl.QuestionNavKey(key)
	}
	v.mu.Lock()
	panel := v.ActiveQueueLocked()
	if !panel.expanded {
		v.mu.Unlock()
		return v.HandleTodoPanelKey(key)
	}
	items := v.QueuedPromptsLocked()
	if len(items) == 0 {
		panel.expanded = false
		v.mu.Unlock()
		return false
	}
	selected := 0
	for i, item := range items {
		if item.RequestID == panel.selectedID {
			selected = i
			break
		}
	}
	switch key {
	case lineedit.KeyEscape:
		panel.expanded = false
	case lineedit.KeyUp:
		selected = max(0, selected-1)
	case lineedit.KeyDown:
		selected = min(len(items)-1, selected+1)
	case lineedit.KeyDelete:
		id := items[selected].RequestID
		agentID := v.activeAgentID()
		manager := v.manager()
		v.mu.Unlock()
		if host, ok := manager.(promptController); ok {
			if err := host.CancelInput(agentID, id); err != nil {
				v.PrintSystemMessage("Unable to remove pending input: " + err.Error())
			}
		}
		v.RepaintActive()
		return true
	default:
		v.mu.Unlock()
		return false
	}
	panel.selectedID = items[selected].RequestID
	panel.anchorID = panel.selectedID
	panel.anchorRow = 0
	v.RepaintActiveLocked(0)
	v.mu.Unlock()
	return true
}
