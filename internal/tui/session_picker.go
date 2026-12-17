package tui

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"qcode/internal/redaction"
	"qcode/internal/session"
)

const (
	maxSessionListRows        = 8
	sessionManagerFolderWidth = 24
	currentSessionMarker      = "<<CURRENT>>"
)

func (o sessionPickerOptions) global() bool { return o.manager || o.deleteSelected != nil }

func (o sessionPickerOptions) folderWidth(width int) int {
	folder := min(sessionManagerFolderWidth, max(5, width/4))
	// Keep at least one cell for the session label after "[ ] " + folder + " | ".
	return min(folder, max(1, width-8))
}

type sessionPickerOptions struct {
	visible, width, height int
	color, unicode         bool
	manager                bool
	policy                 *redaction.Policy
	size                   func() (int, int)
	refresh                func() ([]session.Entry, error)
	rename                 func(string, string) error
	setPinned              func(string, bool) error
	deleteSession          func(string) (bool, error)
	deleteAllSessions      func() (bool, error)
	deleteSelected         func([]string) error
	accept                 func(string) error
}

type sessionPickerMode int

const (
	sessionPickerList sessionPickerMode = iota
	sessionPickerActions
	sessionPickerRename
	sessionPickerDelete
	sessionPickerDeleteAll
	sessionPickerDeleteSelected
)

type sessionPicker struct {
	entries        []session.Entry
	matches        []int
	selected       int
	query, message string
	mode           sessionPickerMode
	action         int
	confirmation   int
	edit           []rune
	cursor         int
	marked         map[string]bool
}

func sessionEntryKey(entry session.Entry) string {
	if entry.WorkspaceKey != "" {
		return entry.WorkspaceKey + "/" + entry.ID
	}
	return entry.ID
}

// sessionPickerWriter paints absolute rows under the same lock as the footer.
// No newline is emitted at the bottom of the scroll region.
type sessionPickerWriter struct{ ui *UI }

func (w sessionPickerWriter) commandView() *TerminalView { return w.ui.termView() }

func (w sessionPickerWriter) firstOutputRow() int { return 2 }
func (w sessionPickerWriter) Write(data []byte) (int, error) {
	w.ui.view.mu.Lock()
	defer w.ui.view.mu.Unlock()
	return w.ui.view.out.Write(data)
}
func (w sessionPickerWriter) paintRow(line string) string {
	w.ui.view.mu.Lock()
	defer w.ui.view.mu.Unlock()
	return (themeWriter{palette: w.ui.view.OutputTheme(), color: ColorEnabled(w.ui.view.out), width: w.ui.view.width}).paintRow(line)
}

func (u *UI) selectSession(entries []session.Entry) (string, bool, error) {
	return u.pickSession(entries, nil)
}

// sessionPickerSize reports the embedded command view size under the view lock.
func (u *UI) sessionPickerSize() func() (int, int) {
	return func() (int, int) {
		u.view.mu.Lock()
		defer u.view.mu.Unlock()
		return u.view.width, u.termView().CommandViewHeightLocked()
	}
}

func (u *UI) pickSession(entries []session.Entry, accept func(string) error) (string, bool, error) {
	size := u.sessionPickerSize()
	width, height := size()
	if width < 1 || height < 2 {
		return "", false, fmt.Errorf("enlarge the terminal to select a session")
	}
	options := sessionPickerOptions{visible: maxSessionListRows, width: width, height: height,
		color: ColorEnabled(u.view.out), unicode: u.view.unicode, policy: u.view.redaction, size: size, accept: accept}
	if p := u.persistence; p != nil {
		options.rename = p.store.Rename
		options.setPinned = p.store.SetPinned
		options.deleteSession = u.deleteSession
		options.deleteAllSessions = u.deleteAllSessions
		options.refresh = p.List
	}
	return runSessionPicker(u.inputController.Reader(), sessionPickerWriter{u}, entries, options)
}

// pickGlobalSession runs the cross-workspace manager picker in the embedded
// command view. The caller supplies the catalog callbacks; this fills in the
// view-derived presentation fields shared with pickSession.
func (u *UI) pickGlobalSession(entries []session.Entry, options sessionPickerOptions) (string, bool, error) {
	size := u.sessionPickerSize()
	width, height := size()
	if width < 1 || height < 2 {
		return "", false, fmt.Errorf("enlarge the terminal to select a session")
	}
	options.visible = maxSessionListRows
	options.width, options.height = width, height
	options.color = ColorEnabled(u.view.out)
	options.unicode = u.view.unicode
	options.policy = u.view.redaction
	options.size = size
	options.manager = true
	return runSessionPicker(u.inputController.Reader(), sessionPickerWriter{u}, entries, options)
}

func runSessionPicker(in io.Reader, out io.Writer, entries []session.Entry, options sessionPickerOptions) (string, bool, error) {
	entries = terminalSessionEntries(entries, options.policy)
	p := sessionPicker{entries: entries, matches: options.matchingIndices(entries, ""), marked: make(map[string]bool)}
	height, width := options.height, options.width
	defer func() {
		if options.size != nil {
			width, height = options.size()
		}
		paintSessionRows(out, make([]string, max(1, height)), width, options.unicode)
	}()
	for {
		if options.size != nil {
			width, height = options.size()
		}
		height = max(1, height)
		frameHeight := height
		if _, embedded := out.(commandViewOutput); embedded {
			frameHeight++ // The shared terminal footer owns the final row.
		}
		lines, visible := p.render(options, width, frameHeight)
		if frameHeight > height {
			actions, leave := p.controls()
			setListFooter(out, actions, leave)
			lines = lines[:height]
		}
		paintSessionRows(out, lines, width, options.unicode)
		key, err := readSelectorKey(in)
		if err != nil {
			return "", false, err
		}
		if key == string([]byte{ctrlC}) {
			return "", false, nil
		}
		if key == "\x1b" {
			if p.mode == sessionPickerList {
				if p.query != "" {
					p.query, p.selected, p.message = "", 0, ""
					p.matches = options.matchingIndices(p.entries, p.query)
					continue
				}
				return "", false, nil
			}
			if p.mode == sessionPickerDelete {
				p.mode = sessionPickerActions
			} else {
				p.mode = sessionPickerList
			}
			p.message = ""
			continue
		}
		switch p.mode {
		case sessionPickerDelete, sessionPickerDeleteAll, sessionPickerDeleteSelected:
			switch key {
			case arrowUpSequence, arrowDownSequence:
				p.confirmation = 1 - p.confirmation
			case "\r", "\n":
				if p.confirmation == 0 {
					if p.mode == sessionPickerDelete {
						p.mode = sessionPickerActions
					} else {
						p.mode = sessionPickerList
					}
					p.message = ""
					continue
				}
				id, closed, err := p.confirmDeletion(options)
				if err == nil && closed {
					return id, true, nil
				}
				row := p.selected
				deletion := p.mode
				p.mode = sessionPickerList
				if err != nil {
					p.refreshAt(options, id, row)
					message := "Cannot delete: " + err.Error()
					if deletion == sessionPickerDeleteAll {
						message = "Cannot delete all: " + err.Error()
					} else if deletion == sessionPickerDeleteSelected {
						message = "Cannot delete selected: " + err.Error()
					}
					if p.message != "" {
						message += "; " + p.message
					}
					p.message = message
				} else {
					if deletion != sessionPickerDelete {
						clear(p.marked)
					}
					p.refreshAt(options, "", row)
				}
			}
		case sessionPickerRename:
			if key == "\r" || key == "\n" {
				entry := p.entries[p.matches[p.selected]]
				if options.rename == nil {
					p.message = "Session editing is unavailable"
				} else if err := options.rename(sessionEntryKey(entry), strings.TrimSpace(string(p.edit))); err != nil {
					p.message = "Cannot rename: " + err.Error()
				} else {
					p.mode = sessionPickerList
					p.refresh(options, sessionEntryKey(entry))
				}
			} else {
				p.editKey(key)
			}
		case sessionPickerActions:
			switch key {
			case arrowUpSequence:
				p.action = (p.action + 2) % 3
			case arrowDownSequence:
				p.action = (p.action + 1) % 3
			case "\r", "\n":
				entry := p.entries[p.matches[p.selected]]
				p.message = ""
				if p.action == 0 {
					p.mode = sessionPickerRename
					p.edit = []rune(entry.Name)
					p.cursor = len(p.edit)
				} else if p.action == 2 {
					p.mode, p.confirmation = sessionPickerDelete, 0
				} else if options.setPinned == nil {
					p.message = "Session editing is unavailable"
				} else if err := options.setPinned(sessionEntryKey(entry), !entry.Pinned); err != nil {
					p.message = "Cannot change pin: " + err.Error()
				} else {
					p.mode = sessionPickerList
					p.refresh(options, sessionEntryKey(entry))
				}
			}
		case sessionPickerList:
			switch key {
			case "\x04": // Ctrl+D opens bulk deletion without changing the filter.
				if len(p.entries) > 0 && options.deleteAllSessions != nil {
					p.mode, p.confirmation, p.message = sessionPickerDeleteAll, 0, ""
				}
			case "\x18": // Ctrl+X marks a session while keeping Space available for search.
				if options.deleteSelected != nil && len(p.matches) > 0 {
					id := sessionEntryKey(p.entries[p.matches[p.selected]])
					if p.marked[id] {
						delete(p.marked, id)
					} else {
						p.marked[id] = true
					}
					p.message = ""
				}
			case "\x1b[3~":
				if len(p.marked) > 0 {
					p.mode, p.confirmation, p.message = sessionPickerDeleteSelected, 0, ""
				}
			case "\t":
				if len(p.matches) > 0 {
					p.mode, p.action, p.message = sessionPickerActions, 0, ""
				}
			case "\r", "\n":
				if len(p.matches) > 0 {
					entry := p.entries[p.matches[p.selected]]
					id := sessionEntryKey(entry)
					if options.accept != nil {
						if err := options.accept(id); err != nil {
							p.message = "Cannot resume: " + err.Error()
							continue
						}
					}
					return id, true, nil
				}
			case arrowUpSequence, arrowDownSequence, selectorPageUp, selectorPageDown:
				if len(p.matches) > 0 {
					switch key {
					case arrowUpSequence:
						p.selected = (p.selected + len(p.matches) - 1) % len(p.matches)
					case arrowDownSequence:
						p.selected = (p.selected + 1) % len(p.matches)
					case selectorPageUp:
						p.selected = max(0, p.selected-visible)
					case selectorPageDown:
						p.selected = min(len(p.matches)-1, p.selected+visible)
					}
					p.message = ""
				}
			default:
				query := p.query
				if key == "\b" || key == "\x7f" {
					_, size := utf8.DecodeLastRuneInString(query)
					query = query[:len(query)-size]
				} else if key == string([]byte{ctrlU}) {
					query = ""
				} else if printableSessionKey(key) {
					query += key
				}
				if query != p.query {
					p.query, p.selected, p.message = query, 0, ""
					p.matches = options.matchingIndices(p.entries, query)
				}
			}
		}
	}
}

func (p *sessionPicker) confirmDeletion(options sessionPickerOptions) (string, bool, error) {
	switch p.mode {
	case sessionPickerDeleteAll:
		closed, err := options.deleteAllSessions()
		return "", closed, err
	case sessionPickerDeleteSelected:
		keys := make([]string, 0, len(p.marked))
		for _, entry := range p.entries {
			key := sessionEntryKey(entry)
			if p.marked[key] {
				keys = append(keys, key)
			}
		}
		return "", false, options.deleteSelected(keys)
	}
	id := sessionEntryKey(p.entries[p.matches[p.selected]])
	if options.deleteSession == nil {
		return id, false, fmt.Errorf("session deletion is unavailable")
	}
	closed, err := options.deleteSession(id)
	return id, closed, err
}

func (p *sessionPicker) refresh(options sessionPickerOptions, selectedID string) {
	p.refreshAt(options, selectedID, 0)
}

func (p *sessionPicker) refreshAt(options sessionPickerOptions, selectedID string, fallback int) {
	p.message = ""
	if options.refresh == nil {
		p.message = "Cannot refresh sessions"
		return
	}
	entries, err := options.refresh()
	if err != nil {
		p.message = "Cannot refresh sessions: " + err.Error()
		return
	}
	entries = terminalSessionEntries(entries, options.policy)
	p.entries = entries
	p.matches = options.matchingIndices(entries, p.query)
	p.selected = max(0, min(fallback, len(p.matches)-1))
	if len(p.marked) > 0 {
		remaining := make(map[string]bool, len(p.marked))
		for _, entry := range entries {
			if id := sessionEntryKey(entry); p.marked[id] {
				remaining[id] = true
			}
		}
		p.marked = remaining
	}
	for i, index := range p.matches {
		if sessionEntryKey(entries[index]) == selectedID {
			p.selected = i
			break
		}
	}
}

func terminalSessionEntries(entries []session.Entry, policy *redaction.Policy) []session.Entry {
	entries = append([]session.Entry(nil), entries...)
	for i := range entries {
		e := &entries[i]
		e.Preview = policy.Text(redaction.Terminal, stripSessionEscapes(e.Preview))
		e.Problem = policy.Text(redaction.Terminal, singleSessionLine(e.Problem))
		e.MetadataProblem = policy.Text(redaction.Terminal, singleSessionLine(e.MetadataProblem))
	}
	return entries
}

func printableSessionKey(key string) bool {
	r, size := utf8.DecodeRuneInString(key)
	return key != "" && size == len(key) && utf8.ValidString(key) && unicode.IsPrint(r)
}

func (p *sessionPicker) editKey(key string) {
	switch key {
	case "\x1b[D":
		p.cursor = max(0, p.cursor-1)
	case "\x1b[C":
		p.cursor = min(len(p.edit), p.cursor+1)
	case "\x01", "\x1b[H", "\x1b[1~", "\x1b[7~":
		p.cursor = 0
	case "\x05", "\x1b[F", "\x1b[4~", "\x1b[8~":
		p.cursor = len(p.edit)
	case "\b", "\x7f":
		if p.cursor > 0 {
			p.edit = append(p.edit[:p.cursor-1], p.edit[p.cursor:]...)
			p.cursor--
		}
	case "\x1b[3~":
		if p.cursor < len(p.edit) {
			p.edit = append(p.edit[:p.cursor], p.edit[p.cursor+1:]...)
		}
	case "\x15":
		p.edit, p.cursor = nil, 0
	case "\x0b":
		p.edit = p.edit[:p.cursor]
	default:
		if printableSessionKey(key) {
			r, _ := utf8.DecodeRuneInString(key)
			p.edit = append(p.edit, 0)
			copy(p.edit[p.cursor+1:], p.edit[p.cursor:])
			p.edit[p.cursor] = r
			p.cursor++
		}
	}
}

func (p *sessionPicker) render(options sessionPickerOptions, width, height int) ([]string, int) {
	lines := make([]string, height)
	global := options.global()
	legend := interfaceGlyph(options.unicode, "● current | ◆ pinned", "* current | ^ pinned")
	lines[0] = matchSummary("Resume", len(p.matches), len(p.entries)) + " | " + legend
	if global {
		lines[0] = fmt.Sprintf("%s | Marked: %d", matchSummary("Sessions", len(p.matches), len(p.entries)), len(p.marked))
	}
	actions, leave := p.controls()
	footer := listFooter(actions, leave, width)
	message := p.message
	var entry session.Entry
	if len(p.matches) > 0 {
		entry = p.entries[p.matches[p.selected]]
		entry.Name = options.policy.Text(redaction.Terminal, stripSessionEscapes(entry.Name))
		if message == "" && (!global || p.mode == sessionPickerList) {
			message = entry.MetadataProblem
			if entry.Problem != "" {
				message = entry.Problem
			}
		}
	}
	errorLine := ""
	if message != "" {
		errorLine = "Error: " + singleSessionLine(options.policy.Text(redaction.Terminal, message))
		if global && options.color {
			errorLine = red + errorLine + reset
		}
	}
	if height == 1 {
		lines[0] = footer
		if p.mode == sessionPickerActions {
			lines[0] = "> " + sessionActions(entry)[p.action]
		} else if p.mode == sessionPickerDeleteAll {
			lines[0] = "> " + []string{"Cancel", "Delete all"}[p.confirmation] + fmt.Sprintf(" | Delete all %d saved sessions?", len(p.entries))
		} else if p.mode == sessionPickerDeleteSelected {
			lines[0] = "> " + []string{"Cancel", "Delete marked"}[p.confirmation] + fmt.Sprintf(" | Delete %d marked sessions?", len(p.marked))
		} else if p.mode == sessionPickerDelete {
			lines[0] = "> " + []string{"Cancel", "Delete"}[p.confirmation] + " | Delete " + sessionConfirmationName(entry) + "?"
		}
		if errorLine != "" {
			lines[0] = errorLine
		}
		return lines, 1
	}
	footerRows, errorRows := 0, 0
	if height >= 3 {
		footerRows = 1
	}
	showManagerNavigation := global && p.mode == sessionPickerList && height >= 5
	if showManagerNavigation {
		footerRows++
		lines[height-2] = "Ctrl+X: mark | Del: delete marked"
	}
	if errorLine != "" && height >= 3 {
		errorRows = 1
		if height == 3 {
			footerRows = 0
		}
		lines[height-1-footerRows] = errorLine
	}
	headers := 1
	if p.mode == sessionPickerList && height-footerRows-errorRows >= filterHeaderRows+1 {
		headers = filterHeaderRows
		lines[1] = filterLine(options.policy.Text(redaction.Terminal, p.query), width)
	}
	available := height - headers - footerRows - errorRows
	visible := min(max(1, options.visible), maxSessionListRows, max(1, len(p.matches)), available)
	if p.mode == sessionPickerList {
		showWorkspace := global && len(p.matches) > 0 && available > 1
		if showWorkspace {
			visible = min(visible, available-1)
		}
		start := selectorStart(p.selected, len(p.matches), visible, 0)
		folderWidth := options.folderWidth(width)
		for row := 0; row < visible; row++ {
			index := start + row
			if index < len(p.matches) {
				listed := p.entries[p.matches[index]]
				listed.Name = options.policy.Text(redaction.Terminal, stripSessionEscapes(listed.Name))
				prefix := ""
				if global {
					mark := "[ ] "
					if p.marked[sessionEntryKey(listed)] {
						mark = "[x] "
					}
					folder := sessionWorkspaceLabel(options.policy, listed)
					if listed.Workspace != "" {
						folder = filepath.Base(folder)
					}
					folder = truncateDiffLine(folder, folderWidth, options.unicode)
					prefix = mark + folder + strings.Repeat(" ", folderWidth-visibleWidth(folder)) + " | "
				}
				lines[headers+row] = prefix + options.renderEntry(listed, index == p.selected, max(1, width-visibleWidth(prefix)))
			} else if row == 0 {
				lines[headers] = "  No matching sessions"
			}
		}
		// Reserve the heading and its gap, then a bottom rule and a blank row
		// separating the preview from errors and keyboard hints.
		bodyRows := visible
		if showWorkspace {
			bodyRows++
			lines[headers+bodyRows-1] = "Workspace: " + sessionWorkspaceLabel(options.policy, entry)
		}
		previewRows := max(0, available-bodyRows-4)
		if previewRows > 0 && len(p.matches) > 0 {
			lines[headers+1+bodyRows] = sessionPreviewRule("Preview", width, options.color, options.unicode)
			preview := sessionPreview(entry.Snapshot, options.policy, width, options.unicode, options.color)
			preview = preview[max(0, len(preview)-previewRows):]
			previewEnd := headers + 2 + bodyRows + previewRows
			copy(lines[headers+2+bodyRows:previewEnd], preview)
			lines[previewEnd] = sessionPreviewRule("", width, options.color, options.unicode)
		}
	} else if p.mode == sessionPickerActions {
		lines[0] = "Session actions | " + sessionName(entry)
		renderSessionChoices(lines, 1, available, sessionActions(entry), p.action, options.color)
	} else if p.mode == sessionPickerDelete || p.mode == sessionPickerDeleteAll || p.mode == sessionPickerDeleteSelected {
		lines[0] = "Delete session | " + sessionConfirmationName(entry)
		warnings := []string{"Delete this saved snapshot, custom name, and pin?"}
		choices := []string{"Cancel", "Delete"}
		if entry.Current {
			warnings[0] = "All tabs, drafts, and conversation history will be cleared."
		}
		if p.mode == sessionPickerDeleteAll {
			scope := "in this workspace"
			if global {
				scope = "across all workspaces"
			}
			lines[0] = fmt.Sprintf("Delete all sessions | %d saved sessions %s", len(p.entries), scope)
			warnings = []string{"Every saved snapshot, custom name, and pin will be deleted, including sessions hidden by the filter."}
			choices[1] = "Delete all"
			for _, listed := range p.entries {
				if listed.Current {
					warnings = append(warnings, "All tabs, drafts, and conversation history will be cleared.")
					break
				}
			}
		}
		if p.mode == sessionPickerDeleteSelected {
			lines[0] = fmt.Sprintf("Delete %d marked sessions?", len(p.marked))
			warnings = []string{"Marked snapshots, custom names, and pins will be deleted, including marked sessions hidden by the filter."}
			choices[1] = "Delete marked"
		}
		choiceRow := 1
		for _, warning := range warnings {
			if available-choiceRow+1 >= 3 {
				lines[choiceRow] = warning
				choiceRow++
			} else {
				lines[0] += " | " + warning
			}
		}
		renderSessionChoices(lines, choiceRow, available-choiceRow+1, choices, p.confirmation, options.color)
	} else {
		lines[0] = "Rename session | Empty name restores automatic label"
		// Keep the insertion point visible even when editing a long UTF-8 name.
		safe := []rune(strings.ReplaceAll(options.policy.Text(redaction.Terminal, stripSessionEscapes(string(p.edit))), "\n", " "))
		prefix := strings.ReplaceAll(options.policy.Text(redaction.Terminal, stripSessionEscapes(string(p.edit[:p.cursor]))), "\n", " ")
		cursor := min(len(safe), utf8.RuneCountInString(prefix))
		before, after := string(safe[:cursor]), string(safe[cursor:])
		for visibleWidth(before) > max(0, width-8) && before != "" {
			_, size := utf8.DecodeRuneInString(before)
			before = before[size:]
		}
		lines[1] = "Name: " + before + "|" + after
	}
	if footerRows > 0 {
		lines[height-1] = footer
	}
	if errorLine != "" && height == 2 {
		lines[0] = errorLine
	}
	return lines, max(1, visible)
}

func sessionWorkspaceLabel(policy *redaction.Policy, entry session.Entry) string {
	if entry.Workspace == "" {
		return "Unknown workspace " + entry.WorkspaceKey[:min(12, len(entry.WorkspaceKey))]
	}
	return singleSessionLine(policy.Text(redaction.Terminal, displayRoot(entry.Workspace)))
}

func (p *sessionPicker) controls() (actions, leave string) {
	switch p.mode {
	case sessionPickerList:
		return "Enter: resume | Tab: actions | Ctrl+D: delete all | Up/Down: move", filterLeaveHint(p.query)
	case sessionPickerRename:
		return "Enter: save | Left/Right: move | Home/End: start/end", selectorLeaveHint
	case sessionPickerDelete:
		return "Enter: apply | Up/Down: move", "Esc: actions | Ctrl+C: close"
	default:
		return "Enter: apply | Up/Down: move", selectorLeaveHint
	}
}

func sessionActions(entry session.Entry) []string {
	pin := "Pin"
	if entry.Pinned {
		pin = "Unpin"
	}
	return []string{"Rename", pin, "Delete"}
}

func sessionConfirmationName(entry session.Entry) string {
	if name := singleSessionLine(entry.Name); name != "" {
		return name
	}
	return sessionName(entry)
}

func renderSessionChoices(lines []string, row, available int, choices []string, selected int, color bool) {
	visible := min(available, len(choices))
	start := min(selectorStart(selected, len(choices), visible, 0), len(choices)-visible)
	for i := 0; i < visible; i++ {
		index := start + i
		line := "  " + choices[index]
		if index == selected {
			line = "> " + choices[index]
			if color {
				line = cyan + bold + line + reset
			}
		}
		lines[row+i] = line
	}
}

func sessionPreviewRule(label string, width int, color, unicodeEnabled bool) string {
	rule := interfaceGlyph(unicodeEnabled, "─", "-")
	line := ""
	if label != "" {
		line = rule + rule + " " + label + " "
	}
	line += strings.Repeat(rule, max(0, width-visibleWidth(line)))
	line = truncateDiffLine(line, width, unicodeEnabled)
	if color {
		return dim + line + reset
	}
	return line
}

func paintSessionRows(out io.Writer, lines []string, width int, unicodeEnabled bool) {
	var output strings.Builder
	for row, line := range lines {
		line = truncateDiffLine(line, width, unicodeEnabled)
		fmt.Fprintf(&output, "\x1b[%d;1H\x1b[2K%s\x1b[0m", row+selectorFirstOutputRow(out), paintSelectorRow(out, line))
	}
	_, _ = io.WriteString(out, output.String())
}

func (o sessionPickerOptions) matchingIndices(entries []session.Entry, query string) []int {
	query = strings.ToLower(query)
	matches := make([]int, 0, len(entries))
	for i, entry := range entries {
		when := session.ResumeTime(entry.Snapshot).In(time.Local)
		text := o.entryLabel(entry) + " " + when.Format("Jan 02 15:04") + " " + when.Format("2006/01/02") + " " + singleSessionLine(entry.Preview)
		if entry.WorkspaceKey != "" {
			text += " " + entry.Workspace
		}
		if strings.Contains(strings.ToLower(text), query) {
			matches = append(matches, i)
		}
	}
	return matches
}

func renderSessionLine(entry session.Entry, selected bool, width int, color bool) string {
	return (sessionPickerOptions{color: color, unicode: UnicodeEnabled()}).renderEntry(entry, selected, width)
}

func renderSessionLineWithUnicode(entry session.Entry, selected bool, width int, color, unicodeEnabled bool) string {
	return (sessionPickerOptions{color: color, unicode: unicodeEnabled}).renderEntry(entry, selected, width)
}

func (o sessionPickerOptions) renderEntry(entry session.Entry, selected bool, width int) string {
	marker, current, pin := "  ", "", "  "
	if selected {
		marker = "> "
	}
	if entry.Current {
		current = currentSessionMarker + " "
	}
	if entry.Pinned {
		pin = interfaceGlyph(o.unicode, "◆ ", "^ ")
	}
	line := truncateDiffLine(marker+current+pin+o.entryLabel(entry), width, o.unicode)
	if o.color {
		problem := entry.Problem != "" || entry.MetadataProblem != ""
		if o.global() && problem {
			if selected {
				return red + bold + line + reset
			}
			return red + line + reset
		}
		if selected {
			return cyan + bold + line + reset
		}
		if problem {
			return yellow + line + reset
		}
	}
	return line
}

func (o sessionPickerOptions) entryLabel(entry session.Entry) string {
	layout := "Jan 02 15:04"
	if o.global() {
		layout = "2006/01/02"
	}
	when := session.ResumeTime(entry.Snapshot).In(time.Local).Format(layout)
	agents := "1 agent"
	if len(entry.Agents) != 1 {
		agents = fmt.Sprintf("%d agents", len(entry.Agents))
	}
	label := when + " | " + agents
	if !entry.Current || singleSessionLine(entry.Name) != "" || singleSessionLine(entry.Preview) != "" || entry.Problem != "" {
		label += " | " + sessionName(entry)
	}
	return label
}

func sessionName(entry session.Entry) string {
	label := singleSessionLine(entry.Name)
	if label == "" {
		label = singleSessionLine(entry.Preview)
	}
	if label == "" {
		label = "Untitled session"
		if entry.Current {
			label = currentSessionMarker
		}
	}
	if entry.Problem != "" {
		label = "Unavailable: " + singleSessionLine(entry.Problem)
	}
	return label
}

func singleSessionLine(text string) string {
	return strings.Join(strings.Fields(stripSessionEscapes(text)), " ")
}

// sessionPreview filters the entire transcript before the caller selects its
// tail to fit the available viewport. Styles cannot hide secrets from matching.
func sessionPreview(snap session.Snapshot, policy *redaction.Policy, width int, unicodeEnabled, color bool) []string {
	var presentation savedPresentation
	var text string
	data, err := presentationData(snap.Attachment)
	if err == nil && json.Unmarshal(data, &presentation) == nil {
		var active, main *savedView
		for i := range presentation.Views {
			v := &presentation.Views[i]
			if v.ID == presentation.Active {
				active = v
			}
			if v.ID == "main" {
				main = v
			}
		}
		if active == nil {
			active = main
		}
		if active != nil {
			h := active.History
			source := h.Archive
			if len(source) == 0 {
				source = h.Lines
			}
			var current []historyCell
			for _, cell := range h.Current {
				current = append(current, historyCell{char: cell.Char, style: cell.Style})
			}
			text = strings.Join(source, "\n") + "\n" + renderHistoryCells(current)
		}
	}
	if strings.TrimSpace(stripSessionEscapes(text)) == "" {
		text = snap.Preview
	}
	// Reconstruct complete rows using only safe styling, including colors that
	// span newlines. Redaction sees plain text so styles cannot split a secret.
	history := newHistoryWriter(io.Discard)
	_, _ = history.Write([]byte(sanitizeSessionText(text, color)))
	styled := append(history.archive, renderHistoryCells(history.current))
	plain := make([]string, len(styled))
	for i, line := range styled {
		plain[i] = stripSessionEscapes(line)
	}
	filtered := strings.Split(policy.Text(redaction.Terminal, strings.Join(plain, "\n")), "\n")
	var lines []string
	for i, line := range filtered {
		if i < len(styled) && color {
			line = colorSessionPreviewLine(styled[i], plain[i], line)
		}
		lines = append(lines, truncateDiffLine(line, width, unicodeEnabled))
	}
	// Match the resumed session's fixed composer, which omits trailing blank
	// display rows while keeping every interior blank line.
	for len(lines) > 0 && strings.TrimSpace(stripSessionEscapes(lines[len(lines)-1])) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// Keep unchanged text's styles around a redacted span, and give replacement
// text the span's original style. Only filtered characters reach the output.
func colorSessionPreviewLine(styled, original, filtered string) string {
	if original == filtered {
		return styled
	}
	history := newHistoryWriter(io.Discard)
	_, _ = history.Write([]byte(styled))
	source := history.current
	safe := []rune(filtered)
	prefix, suffix := 0, 0
	for prefix < min(len(source), len(safe)) && source[prefix].char == safe[prefix] {
		prefix++
	}
	for suffix < min(len(source), len(safe))-prefix && source[len(source)-1-suffix].char == safe[len(safe)-1-suffix] {
		suffix++
	}
	style := ""
	if prefix < len(source) {
		style = source[prefix].style
	}
	cells := append([]historyCell(nil), source[:prefix]...)
	for _, char := range safe[prefix : len(safe)-suffix] {
		cells = append(cells, historyCell{char: char, style: style})
	}
	cells = append(cells, source[len(source)-suffix:]...)
	return renderHistoryCells(cells)
}

// Strip CSI, OSC, DCS and other terminal controls, including C1 forms. Preserve
// newlines and indentation; no saved content can reposition the picker.
func stripSessionEscapes(text string) string {
	return sanitizeSessionText(text, false)
}

// When color is enabled, allow numeric SGR styling only. All other terminal
// controls are stripped before reconstructing history or applying redaction.
func sanitizeSessionText(text string, color bool) string {
	runes := []rune(text)
	var output strings.Builder
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == '\x1b' {
			i++
			if i >= len(runes) {
				break
			}
			r = runes[i]
			if r == '[' {
				r = '\u009b'
			} else if strings.ContainsRune("]P^_X", r) {
				r = '\u009d'
			} else {
				for r >= 0x20 && r <= 0x2f && i+1 < len(runes) {
					i++
					r = runes[i]
				}
				continue
			}
		}
		if r == '\u009b' {
			start := i + 1
			for i++; i < len(runes); i++ {
				if runes[i] >= 0x40 && runes[i] <= 0x7e {
					break
				}
			}
			if color && i < len(runes) && runes[i] == 'm' {
				parameters := string(runes[start:i])
				if strings.Trim(parameters, "0123456789;:") == "" {
					output.WriteString("\x1b[" + parameters + "m")
				}
			}
			continue
		}
		if r == '\u009d' || r == '\u0090' || r == '\u009e' || r == '\u009f' || r == '\u0098' {
			for i++; i < len(runes); i++ {
				if runes[i] == '\a' || runes[i] == '\u009c' {
					break
				}
				if runes[i] == '\x1b' && i+1 < len(runes) && runes[i+1] == '\\' {
					i++
					break
				}
			}
			continue
		}
		if r == '\t' {
			output.WriteString("    ")
		} else if r == '\n' || r >= 32 && (r < 127 || r > 159) {
			output.WriteRune(r)
		}
	}
	return output.String()
}
