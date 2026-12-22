package tui

import (
	"fmt"
	"sort"
	"strings"

	"qcode/internal/lineedit"
	"qcode/internal/redaction"
)

// todoPreviewRows caps the collapsed todo panel so the fixed window keeps
// room for the transcript, steer/queue section, and composer. The collapsed
// preview shows up to this many items, preferring unfinished ones.
const todoPreviewRows = 3

// todoPanel belongs to screenMu, alongside the active tab's history viewport
// and queue panel. Each agent tab owns one; hasLive/lastText track the latest
// observed live list so a cleared list can still be archived to the
// transcript exactly once.
type todoPanel struct {
	expanded    bool
	anchor      int
	hasLive     bool
	completed   bool
	lastText    string
	lastVersion uint64
}

type todoItem struct {
	id     string
	title  string
	status string
}

// todoSnapshotController exposes the agent's execution checklist without
// coupling terminal code to the agent package. Agent implements it.
type todoSnapshotController interface {
	TodoSnapshot() (ids, titles, statuses []string, version uint64, ok bool)
	LatestTodoText() (string, bool)
}

func todoAllDone(items []todoItem) bool {
	if len(items) == 0 {
		return false
	}
	for _, item := range items {
		if item.status != "done" {
			return false
		}
	}
	return true
}

func (v *TerminalView) ActiveTodoLocked() *todoPanel {
	if view := v.activeView(); view != nil {
		return &view.todo
	}
	return &v.todo
}

// TodoSnapshotLocked reads the active agent's checklist. Callers must hold
// TerminalView.mu. It returns the redacted items, the done count, the mutation
// version, and whether a list exists.
func (v *TerminalView) TodoSnapshotLocked() (items []todoItem, done int, version uint64, ok bool) {
	host := v.currentHost()
	if host == nil {
		return nil, 0, 0, false
	}
	source, ok := host.Runner().(todoSnapshotController)
	if !ok || source == nil {
		return nil, 0, 0, false
	}
	ids, titles, statuses, version, ok := source.TodoSnapshot()
	if !ok || len(ids) == 0 {
		return nil, 0, version, false
	}
	items = make([]todoItem, len(ids))
	for i := range ids {
		status := ""
		if i < len(statuses) {
			status = statuses[i]
		}
		title := ""
		if i < len(titles) {
			title = v.redaction.Text(redaction.Terminal, titles[i])
		}
		items[i] = todoItem{id: ids[i], title: title, status: status}
		if status == "done" {
			done++
		}
	}
	return items, done, version, true
}

// TodoTextLocked returns the redacted rendered checklist for archival and
// /todo show. Callers must hold TerminalView.mu.
func (v *TerminalView) TodoTextLocked() (string, bool) {
	host := v.currentHost()
	if host == nil {
		return "", false
	}
	source, ok := host.Runner().(todoSnapshotController)
	if !ok || source == nil {
		return "", false
	}
	text, ok := source.LatestTodoText()
	if !ok {
		return "", false
	}
	return v.redaction.Text(redaction.Terminal, text), true
}

type todoDisplayRow struct {
	text   string
	done   bool
	status string
}

func todoStatusMarker(status string, unicodeEnabled bool) string {
	switch status {
	case "doing":
		return interfaceGlyph(unicodeEnabled, "◐ ", "[-] ")
	case "done":
		return "[x] "
	default:
		return "[ ] "
	}
}

// todoPreviewItems picks the items shown by the collapsed panel. Unfinished
// items win their creation-order slots up to limit; when fewer than limit
// unfinished items remain (typically near the tail of the list), the most
// recently finished items backfill the remaining slots so the preview keeps
// up to limit rows, and they render with their [x] marker. The result keeps
// creation order. The expanded panel ignores this selection and shows every
// item.
func todoPreviewItems(items []todoItem, limit int) []todoItem {
	if limit <= 0 || len(items) == 0 {
		return nil
	}
	selected := make([]int, 0, limit)
	doneIdx := make([]int, 0, len(items))
	for i, item := range items {
		if item.status == "done" {
			doneIdx = append(doneIdx, i)
			continue
		}
		if len(selected) < limit {
			selected = append(selected, i)
		}
	}
	if need := limit - len(selected); need > 0 && len(doneIdx) > 0 {
		tail := doneIdx
		if len(tail) > need {
			tail = tail[len(tail)-need:]
		}
		selected = append(selected, tail...)
	}
	sort.Ints(selected)
	preview := make([]todoItem, 0, len(selected))
	for _, i := range selected {
		preview = append(preview, items[i])
	}
	return preview
}

// todoDisplayRows wraps checklist items into terminal rows, remembering
// each row's status so the renderer can apply theme-governed coloring
// (done/success, doing/warning) instead of plain dimming.
func todoDisplayRows(items []todoItem, width int, unicodeEnabled bool) []todoDisplayRow {
	rows := make([]todoDisplayRow, 0, len(items))
	for _, item := range items {
		plain := sanitizeDiffLine(strings.ReplaceAll(item.title, "\t", " "), "<ESC>")
		plain = strings.ReplaceAll(plain, "\r", " ")
		plain = strings.ReplaceAll(plain, "\n", " ")
		marker := todoStatusMarker(item.status, unicodeEnabled)
		for _, wrapped := range strings.Split(wrapANSI(marker+plain, max(1, width), "    "), "\n") {
			rows = append(rows, todoDisplayRow{text: wrapped, done: item.status == "done", status: item.status})
		}
	}
	return rows
}

func todoHeader(done, total, width int, expanded bool) string {
	action := "expand"
	if expanded {
		action = "close"
	}
	if width < 30 {
		return fmt.Sprintf("Todo %d/%d Alt+T", done, total)
	}
	return fmt.Sprintf("Todo %d/%d | Alt+T: %s", done, total, action)
}

func (v *TerminalView) ToggleTodoPanel() {
	if ctrl := v.inputCtrl(); ctrl != nil && ctrl.QuestionnaireActive() {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	items, _, _, ok := v.TodoSnapshotLocked()
	if !ok || len(items) == 0 || todoAllDone(items) {
		return
	}
	panel := v.ActiveTodoLocked()
	panel.expanded = !panel.expanded
	if !panel.expanded {
		panel.anchor = 0
	}
	v.RepaintActiveLocked(0)
}

func (v *TerminalView) HandleTodoPanelKey(key rune) bool {
	if ctrl := v.inputCtrl(); ctrl != nil && ctrl.QuestionnaireActive() {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	panel := v.ActiveTodoLocked()
	if !panel.expanded {
		return false
	}
	if key != lineedit.KeyEscape {
		return false
	}
	panel.expanded = false
	panel.anchor = 0
	v.RepaintActiveLocked(0)
	return true
}

// archivePreviousTodo runs before the next prompt is echoed and before
// beginPrompt clears the runner's list. Steering bypasses this hook.
func (v *TerminalView) archivePreviousTodo(viewID string, source todoSnapshotController) {
	v.mu.Lock()
	defer v.mu.Unlock()
	view := v.views()[viewID]
	if view == nil {
		return
	}
	if !view.todo.completed {
		if text, ok := source.LatestTodoText(); ok {
			v.archiveTodoLocked(view, text)
		}
	}
	view.todo = todoPanel{}
}

func (v *TerminalView) MaybeArchiveTodo(viewID string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.MaybeArchiveTodoLocked(viewID)
}

func (v *TerminalView) DiscardActiveTodo() {
	v.mu.Lock()
	defer v.mu.Unlock()
	panel := v.ActiveTodoLocked()
	panel.hasLive = false
	panel.completed = false
	panel.expanded = false
	panel.anchor = 0
	panel.lastText = ""
	panel.lastVersion = 0
}

func (v *TerminalView) MaybeArchiveTodoLocked(viewID string) {
	if v.todoArchiving {
		return
	}
	view := v.views()[viewID]
	if view == nil || view.display == nil {
		return
	}
	if viewID != v.activeAgentID() {
		return
	}
	panel := &view.todo
	items, _, version, ok := v.TodoSnapshotLocked()
	if ok && len(items) > 0 {
		if todoAllDone(items) {
			if !panel.completed {
				panel.completed = true
				panel.expanded = false
				panel.anchor = 0
				panel.hasLive = false
				panel.lastText = ""
				if text, ok := v.TodoTextLocked(); ok && strings.TrimSpace(text) != "" {
					v.archiveTodoLocked(view, text)
				}
			}
			return
		}
		panel.completed = false
		if !panel.hasLive || panel.lastVersion != version {
			panel.hasLive = true
			panel.lastVersion = version
			if text, ok := v.TodoTextLocked(); ok {
				panel.lastText = text
			}
		}
		return
	}
	panel.completed = false
	if panel.hasLive {
		panel.hasLive = false
		panel.expanded = false
		panel.anchor = 0
		last := panel.lastText
		panel.lastText = ""
		if strings.TrimSpace(last) != "" {
			v.archiveTodoLocked(view, last)
		}
	}
}

func (v *TerminalView) archiveTodoLocked(view *agentView, text string) {
	if view == nil || view.display == nil || strings.TrimSpace(text) == "" {
		return
	}
	v.todoArchiving = true
	defer func() { v.todoArchiving = false }()
	heading, items, _ := strings.Cut(text, "\n")
	message := strings.TrimPrefix(heading, "# ")
	if items = strings.TrimPrefix(items, "\n"); items != "" {
		rows := strings.Split(items, "\n")
		for i, row := range rows {
			rows[i] = strings.TrimPrefix(row, "- ")
		}
		message += "\n" + strings.Join(rows, "\n")
	}
	view.display.writeEventLocked(message, nil)
}
