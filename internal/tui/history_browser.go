package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"qcode/internal/redaction"
	"qcode/internal/session"
)

type workHistoryReader interface {
	WorkRecords() []session.WorkRecord
}

type historyBrowser struct {
	records  []session.WorkRecord
	matches  []int
	query    string
	pending  []byte
	selected int
	start    int
}

func newHistoryBrowser(records []session.WorkRecord) *historyBrowser {
	b := &historyBrowser{records: records}
	b.filter()
	return b
}

func completedAgentHistory(records []session.WorkRecord, agentID string) []session.WorkRecord {
	completed := make([]session.WorkRecord, 0, len(records))
	for i := len(records) - 1; i >= 0; i-- {
		record := records[i]
		if record.AgentID == agentID && record.Status == "completed" && !record.Consultation {
			completed = append(completed, record)
		}
	}
	return completed
}

func (b *historyBrowser) filter() {
	b.matches = b.matches[:0]
	query := strings.ToLower(b.query)
	for i, record := range b.records {
		if query == "" || strings.Contains(strings.ToLower(record.Prompt), query) {
			b.matches = append(b.matches, i)
		}
	}
	b.selected = 0
	b.start = 0
}

func (b *historyBrowser) current() (session.WorkRecord, bool) {
	if len(b.matches) == 0 || b.selected < 0 || b.selected >= len(b.matches) {
		return session.WorkRecord{}, false
	}
	return b.records[b.matches[b.selected]], true
}

func (b *historyBrowser) move(delta, visible int) {
	if len(b.matches) == 0 {
		return
	}
	b.selected = (b.selected + delta + len(b.matches)) % len(b.matches)
	b.start = selectorStart(b.selected, len(b.matches), max(1, visible), b.start)
}

func (b *historyBrowser) page(direction, visible int) {
	if len(b.matches) == 0 {
		return
	}
	b.selected, b.start = selectorPage(b.selected, b.start, len(b.matches), max(1, visible), direction)
}

type historyDetailResult int

const (
	historyDetailBack historyDetailResult = iota
	historyDetailClose
)

func showHistoryBrowser(in io.Reader, out io.Writer, records []session.WorkRecord, agentName string, width, height int, color, unicodeEnabled bool) error {
	if len(records) == 0 {
		return nil
	}
	width, height = max(1, width), max(2, height)
	browser := newHistoryBrowser(records)
	for {
		width, height = commandSize(out, width, height)
		browser.start = selectorStart(browser.selected, len(browser.matches), max(1, height-filterHeaderRows), browser.start)
		renderHistoryList(out, browser, agentName, width, height, color, unicodeEnabled)
		key, err := readSelectorKey(in)
		if err != nil {
			return err
		}
		visible := max(1, height-filterHeaderRows)
		switch key {
		case string([]byte{ctrlC}):
			return nil
		case "\x1b":
			if browser.query != "" || len(browser.pending) > 0 {
				browser.query = ""
				browser.pending = nil
				browser.filter()
				continue
			}
			return nil
		case "\r", "\n":
			record, ok := browser.current()
			if !ok {
				continue
			}
			result, err := showHistoryDetail(in, out, record, browser.selected+1, len(browser.matches), width, height, color, unicodeEnabled)
			if err != nil {
				return err
			}
			if result == historyDetailClose {
				return nil
			}
		case arrowUpSequence:
			browser.move(-1, visible)
		case arrowDownSequence:
			browser.move(1, visible)
		case selectorPageUp:
			browser.page(-1, visible)
		case selectorPageDown:
			browser.page(1, visible)
		case string([]byte{8}), string([]byte{127}):
			if len(browser.pending) > 0 {
				browser.pending = nil
			} else if browser.query != "" {
				_, size := utf8.DecodeLastRuneInString(browser.query)
				browser.query = browser.query[:len(browser.query)-size]
				browser.filter()
			}
		case string([]byte{ctrlU}):
			browser.query = ""
			browser.pending = nil
			browser.filter()
		default:
			browser.addSearchKey(key)
		}
	}
}

func (b *historyBrowser) addSearchKey(key string) {
	if printableSelectorKey(key) {
		b.pending = nil
		b.query += key
		b.filter()
		return
	}
	if len(key) != 1 || key[0] < utf8.RuneSelf {
		return
	}

	b.pending = append(b.pending, key[0])
	if !utf8.FullRune(b.pending) {
		return
	}
	r, size := utf8.DecodeRune(b.pending)
	if r != utf8.RuneError || size > 1 {
		b.query += string(b.pending[:size])
		b.filter()
	}
	b.pending = nil
}

func renderHistoryList(out io.Writer, browser *historyBrowser, agentName string, width, height int, color, unicodeEnabled bool) {
	setListFooter(out, "Enter: view | Up/Down: move | PgUp/PgDn: page", filterLeaveHint(browser.query))
	lines := make([]string, height)
	lines[0] = matchSummary(viewHeading("History", color)+": "+sanitizeDiffLine(agentName, "<ESC>"), len(browser.matches), len(browser.records))
	headers := min(filterHeaderRows, height-1)
	if headers == filterHeaderRows {
		lines[1] = filterRow(browser.query, width, color)
	}
	visible := height - headers
	if len(browser.matches) == 0 {
		lines[headers] = "  No matching prompts"
	} else {
		if browser.start > max(0, len(browser.matches)-visible) {
			browser.start = max(0, len(browser.matches)-visible)
		}
		for row := 0; row < visible && browser.start+row < len(browser.matches); row++ {
			match := browser.start + row
			record := browser.records[browser.matches[match]]
			marker := "  "
			if match == browser.selected {
				marker = "> "
			}
			stamp := record.Finished.Local().Format("2006-01-02 15:04")
			line := marker + stamp + "  " + historyPromptPreview(record.Prompt)
			if color && match == browser.selected {
				line = cyan + bold + line + reset
			}
			lines[row+headers] = line
		}
	}
	renderHistoryRows(out, lines, width, unicodeEnabled)
}

func historyPromptPreview(prompt string) string {
	prompt = sanitizeDiffLine(prompt, "<ESC>")
	prompt = strings.Join(strings.Fields(prompt), " ")
	if prompt == "" {
		return "(empty prompt)"
	}
	return prompt
}

func showHistoryDetail(in io.Reader, out io.Writer, record session.WorkRecord, position, total, width, height int, color, unicodeEnabled bool) (historyDetailResult, error) {
	pager := planPager{lines: historyDetailLines(record, width, color, unicodeEnabled)}
	for {
		w, h := commandSize(out, width, height)
		if width != w {
			pager.lines = historyDetailLines(record, w, color, unicodeEnabled)
		}
		width, height = w, h
		pager.top = min(pager.top, pager.maxTop(historyDetailVisible(height)))
		renderHistoryDetail(out, pager, position, total, width, height, color, unicodeEnabled)
		key, err := readSelectorKey(in)
		if err != nil {
			return historyDetailBack, err
		}
		visible := historyDetailVisible(height)
		switch key {
		case string([]byte{ctrlC}), "q", "Q":
			return historyDetailClose, nil
		case "\x1b", string([]byte{8}), string([]byte{127}):
			return historyDetailBack, nil
		default:
			pager.navigate(key, visible)
		}
	}
}

func historyDetailVisible(height int) int {
	// One row separates the modal from the tab bar and one row contains the
	// navigation header. Everything else belongs to the scrollable item.
	return max(1, height-2)
}

func historyDetailLines(record session.WorkRecord, width int, color, unicodeEnabled bool) []string {
	sectionHeading := func(text, accent string) string {
		if color {
			return bold + accent + text + reset
		}
		return text
	}
	lines := []string{sectionHeading("Prompt", yellow)}
	prompt := strings.ReplaceAll(strings.ReplaceAll(record.Prompt, "\r\n", "\n"), "\r", "\n")
	prompt = sanitizeDiffLine(prompt, "<ESC>")
	for _, line := range strings.Split(prompt, "\n") {
		lines = append(lines, strings.Split(wrapANSI(line, width, ""), "\n")...)
	}
	lines = append(lines, "", sectionHeading("Response", green))
	if record.Response == "" {
		message := "No response text."
		if color {
			message = dim + message + reset
		}
		return append(lines, message)
	}
	var rendered bytes.Buffer
	writer := NewMarkdownWriter(&rendered, color, width)
	writer.SetUnicode(unicodeEnabled)
	writer.BeginResponse()
	_, _ = writer.Write([]byte(record.Response))
	writer.EndResponse()
	response := strings.TrimSuffix(rendered.String(), reset)
	return append(lines, strings.Split(response, "\n")...)
}

func renderHistoryDetail(out io.Writer, pager planPager, position, total, width, height int, color, unicodeEnabled bool) {
	setListFooter(out, "Up/Down: scroll | PgUp/PgDn: page | Home/End", selectorLeaveHint)
	header := fmt.Sprintf("History item %d/%d", position, total)
	visible := historyDetailVisible(height)
	if pager.maxTop(visible) > 0 {
		header += fmt.Sprintf(" | Lines %d-%d/%d", pager.top+1, min(len(pager.lines), pager.top+visible), len(pager.lines))
	}
	if color {
		header = viewHeading(header, color)
	}
	lines := make([]string, height)
	// Row zero intentionally stays blank to separate this modal from the tabs.
	if height > 1 {
		lines[1] = header
	}
	for row := 2; row < height; row++ {
		index := pager.top + row - 2
		if index < len(pager.lines) {
			lines[row] = pager.lines[index]
		}
	}
	renderHistoryRows(out, lines, width, unicodeEnabled)
}

func renderHistoryRows(out io.Writer, lines []string, width int, unicodeEnabled bool) {
	paintSessionRows(out, lines, width, unicodeEnabled)
}

type historyViewWriter struct {
	ui    *UI
	start int
}

func (w historyViewWriter) commandView() *TerminalView { return w.ui.termView() }

func (w historyViewWriter) firstOutputRow() int { return max(2, w.start) }

func (w historyViewWriter) paintRow(line string) string {
	return sessionPickerWriter{w.ui}.paintRow(line)
}
func (w historyViewWriter) Write(data []byte) (int, error) {
	w.ui.view.mu.Lock()
	defer w.ui.view.mu.Unlock()
	return w.ui.view.out.Write(data)
}

func (u *UI) showHistory(ctx context.Context) {
	reader, ok := u.manager.(workHistoryReader)
	if u.manager == nil || !ok {
		u.view.PrintSystemMessage(yellow + "History is unavailable." + reset)
		return
	}
	if u.inputController.Reader() == nil || u.view.out == nil || !u.view.fixedInput {
		u.view.PrintSystemMessage(yellow + "History requires an interactive terminal." + reset)
		return
	}

	u.view.mu.Lock()
	agentID := u.activeAgent
	u.view.mu.Unlock()
	records := completedAgentHistory(redaction.Copy(u.view.redaction, redaction.Terminal, reader.WorkRecords()), agentID)
	if len(records) == 0 {
		u.view.PrintSystemMessage(dim + "No completed prompts for the active agent." + reset)
		return
	}
	agentName := agentID
	if summary, err := u.manager.Summary(agentID); err == nil && summary.Name != "" {
		agentName = u.view.redaction.Text(redaction.Terminal, summary.Name)
	}

	err := u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
		u.view.mu.Lock()
		width, start, visible := u.view.width, u.termView().LatestPromptStartLocked(), u.termView().CommandViewHeightLocked()
		u.view.mu.Unlock()
		return showHistoryBrowser(in, historyViewWriter{ui: u, start: start}, records, agentName, width, max(2, visible), ColorEnabled(u.view.out), u.view.unicode)
	})
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(ctx.Err(), context.Canceled) {
		u.view.PrintSystemMessage(yellow + "Unable to show history: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
	}
}
