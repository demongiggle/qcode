package tui

import (
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"qcode/internal/lineedit"
	"qcode/internal/redaction"
)

type panelMode int

const (
	reportPanel panelMode = iota
	choicePanel
	textPanel
	reviewPanel
)

type reportPage struct {
	title string
	body  string
}

// All fields are guarded by InputController.stateMu. Only logical, display-safe
// content lives here. Raw answers stay in the questionnaire and line editor.
type temporaryPanel struct {
	mode                         panelMode
	title, body, hints, feedback string
	pages                        []reportPage
	pageIndex                    int
	choices, descriptions        []string
	selected, offset, page, last int
	custom, follow, navigable    bool
	canViewArtifact              bool
	viewArtifact                 bool
	prompt, editor               string
	cursor                       int
	done                         <-chan struct{}
	nav                          int
	cancelled                    bool
	localPrompt                  bool
	styled                       bool
}

func (c *InputController) setPanel(p *temporaryPanel) {
	c.stateMu.Lock()
	c.panel = p
	c.stateMu.Unlock()
	if r := c.input; r != nil {
		r.mu.Lock()
		if p == nil {
			r.panelWake, r.panelDone = nil, nil
			r.report = false
		} else {
			if r.panelWake == nil {
				r.panelWake = make(chan struct{}, 1)
			}
			r.panelDone = p.done
			r.report = p.mode == reportPanel || p.localPrompt
		}
		r.mu.Unlock()
	}
}

// redactStyledText runs redaction on plain text so ANSI styles cannot split a
// secret, strips non-SGR escapes, and restores safe SGR colors on unchanged text.
func redactStyledText(text string, policy *redaction.Policy) string {
	history := newHistoryWriter(io.Discard)
	_, _ = history.Write([]byte(sanitizeSessionText(text, true)))
	styled := append(history.archive, renderHistoryCells(history.current))
	plain := make([]string, len(styled))
	for i, line := range styled {
		plain[i] = stripSessionEscapes(line)
	}
	filtered := strings.Split(policy.Text(redaction.Terminal, strings.Join(plain, "\n")), "\n")
	for i, line := range filtered {
		if i < len(styled) {
			filtered[i] = colorSessionPreviewLine(styled[i], plain[i], line)
		}
	}
	return strings.Join(filtered, "\n")
}

func (c *InputController) showReport(title, body string) {
	c.showReportPages([]reportPage{{title: title, body: body}}, 0)
}

func (c *InputController) showReportPages(pages []reportPage, start int) {
	if len(pages) == 0 {
		return
	}
	host := c.currentHost()
	browsing, anchor := host.SavedViewportState()
	policy := host.Redaction()
	redacted := make([]reportPage, len(pages))
	for i, page := range pages {
		redacted[i] = reportPage{
			title: page.title,
			body:  redactStyledText(page.body, policy),
		}
	}
	start = max(0, min(len(redacted)-1, start))
	hints := "Up/Down Scroll   PgUp/PgDn Page   Home/End   Esc Close"
	if len(redacted) > 1 {
		hints = "Left/Right Diff   " + hints
	}
	c.setPanel(&temporaryPanel{
		title:     redacted[start].title,
		body:      redacted[start].body,
		pages:     redacted,
		pageIndex: start,
		navigable: len(redacted) > 1,
		styled:    true,
		hints:     hints,
	})
	defer func() {
		c.setPanel(nil)
		host.RestoreViewportState(browsing, anchor)
		host.RepaintActive()
	}()
	host.RepaintActive()
	_, _ = c.terminal.ReadTransient(c.panelKey)
}

// panelKey is called synchronously in editor order, including typeahead.
func (c *InputController) panelKey(key rune, empty bool) rune {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	p := c.panel
	if p == nil {
		return key
	}
	switch key {
	case rune(ctrlC):
		if p.mode != reportPanel {
			p.cancelled = true
		}
		return '\r'
	case '\r':
		if empty && p.mode == choicePanel && p.custom && p.selected == len(p.choices)-1 {
			p.mode = textPanel
			return 0
		}
		return key
	case lineedit.KeyEscape:
		return key
	case lineedit.KeyPageUp, lineedit.KeyPageDown:
		p.follow = false
		if key == lineedit.KeyPageUp {
			p.offset -= p.page
		} else {
			p.offset += p.page
		}
	case lineedit.KeyHome, lineedit.KeyEnd:
		if p.mode != reportPanel && !empty {
			return key
		}
		p.follow = false
		p.offset = 0
		if key == lineedit.KeyEnd {
			p.offset = p.last
		}
	case lineedit.KeyUp, lineedit.KeyDown:
		step := 1
		if key == lineedit.KeyUp {
			step = -1
		}
		if len(p.choices) > 0 && empty {
			p.selected = max(0, min(len(p.choices)-1, p.selected+step))
			p.mode = choicePanel
			p.follow = true
		} else {
			p.follow = false
			p.offset += step
		}
	case lineedit.KeyLeft, lineedit.KeyRight, lineedit.KeyAltLeft, lineedit.KeyAltRight:
		if p.mode == reportPanel && len(p.pages) > 1 {
			step := 1
			if key == lineedit.KeyLeft || key == lineedit.KeyAltLeft {
				step = -1
			}
			next := max(0, min(len(p.pages)-1, p.pageIndex+step))
			if next != p.pageIndex {
				p.pageIndex = next
				p.title = p.pages[next].title
				p.body = p.pages[next].body
				p.offset = 0
				p.follow = false
			}
			return 0
		}
		if key == lineedit.KeyAltLeft || key == lineedit.KeyAltRight {
			if p.navigable {
				p.nav = 1
				if key == lineedit.KeyAltLeft {
					p.nav = -1
				}
				return '\r'
			}
			if p.mode != reportPanel {
				return key
			}
			return 0
		}
		if p.mode != reportPanel {
			return key
		}
		return 0
	default:
		if p.mode == reportPanel {
			if key == 'q' {
				return '\r'
			}
			return 0
		}
		if p.mode == choicePanel && empty && p.canViewArtifact && (key == 'v' || key == 'V') {
			p.viewArtifact = true
			return '\r'
		}
		if key == 4 || key == '\t' {
			return 0
		}
		if p.mode == choicePanel && empty && key >= '1' && int(key-'1') < len(p.choices) && key <= '9' {
			p.selected = int(key - '1')
			p.follow = true
			if p.custom && p.selected == len(p.choices)-1 {
				p.mode = textPanel
			}
			return 0
		}
		p.follow = true
		return key
	}
	p.offset = max(0, min(p.offset, p.last))
	return 0
}

func (c *InputController) panelEditor(line string, pos int, policy *redaction.Policy) bool {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	p := c.panel
	if p == nil {
		return false
	}
	if p.mode != reportPanel {
		safe := policy.Text(redaction.Terminal, line)
		if safe != line {
			pos = utf8.RuneCountInString(safe)
		}
		p.editor, p.cursor = strings.Map(func(r rune) rune {
			if r < 32 && r != '\n' {
				return ' '
			}
			return r
		}, safe), pos
	}
	return true
}

func panelLines(text string, width int) []string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = sanitizeDiffLine(line, "<ESC>")
	}
	return strings.Split(wrapANSI(strings.Join(lines, "\n"), width, ""), "\n")
}

func styledPanelLines(text string, width int, color bool) []string {
	if !color {
		return panelLines(stripSessionEscapes(text), width)
	}
	return strings.Split(wrapANSI(sanitizeSessionText(text, true), width, ""), "\n")
}

func (c *InputController) panelRows(width, height int, unicode, color bool) (rows []string, cy, cx int) {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	p := c.panel
	if p == nil {
		return
	}
	limit := max(1, height/2)
	boxed := limit >= 5 && width >= 10
	inner := width
	margin := 0
	if boxed {
		inner -= 4
		margin = 2
	}
	var content []string
	if p.styled {
		content = styledPanelLines(p.body, inner, color)
	} else {
		content = panelLines(p.body, inner)
	}
	focus := -1
	for i, label := range p.choices {
		marker := "  "
		selected := i == p.selected
		if selected {
			marker = interfaceGlyph(unicode, "❯ ", "> ")
			focus = len(content)
		}
		prefix := fmt.Sprintf("%s%d) ", marker, i+1)
		choice := wrapANSIWithPrefix(prefix, sanitizeDiffLine(label, "<ESC>"), inner)
		for _, row := range strings.Split(choice, "\n") {
			row = truncateDiffLine(row, inner, unicode)
			if selected {
				row = panelStyle(row, bold+cyan, color)
			}
			content = append(content, row)
		}
		if i < len(p.descriptions) && p.descriptions[i] != "" {
			indent := strings.Repeat(" ", min(5, inner/3))
			for _, row := range panelLines(p.descriptions[i], inner-len(indent)) {
				content = append(content, panelStyle(indent+row, dim, color))
			}
		}
	}
	title := p.title
	hints := p.hints
	if p.mode == reportPanel && unicode {
		hints = strings.Replace(hints, "Left/Right", "←→", 1)
		hints = strings.Replace(hints, "Up/Down", "↑↓", 1)
	}
	if p.mode == choicePanel && p.editor == "" {
		hints = interfaceGlyph(unicode, "↑↓", "Up/Down") + " Select   " + hints
	}
	editing := p.mode == textPanel || p.mode == reviewPanel || p.editor != ""
	var editor string
	if editing {
		label := p.prompt
		if visibleWidth(label) >= inner/2 {
			label = "> "
		}
		if inner < 4 {
			label = ""
		}
		lines, y, x := inputRows(label+p.editor, utf8.RuneCountInString(label)+p.cursor, inner, visibleWidth(label))
		editor = lines[y]
		cx = x + margin
	}
	overhead := 0
	if boxed {
		overhead = 2
	}
	if editing && limit > overhead {
		overhead++
	} else {
		editing = false
	}
	feedback := p.feedback != "" && limit > overhead
	if feedback {
		overhead++
	}
	// Reserve a blank row and the hints together, leaving room for content.
	showHints := limit >= overhead+3
	if showHints {
		overhead += 2
	}
	target := min(limit, max(height/3, overhead+min(3, len(content)))+1)
	p.page = min(len(content), max(0, target-overhead))
	p.last = len(content) - p.page
	if p.follow && focus >= 0 {
		if focus < p.offset || focus >= p.offset+p.page {
			p.offset = focus
		}
	}
	p.offset = max(0, min(p.last, p.offset))
	// Keep a reference to the selection when paging through a long
	// description, without taking a row away from the scrollable text.
	if focus >= 0 && (focus < p.offset || focus >= p.offset+p.page) {
		selection := plainHistoryText(content[focus])
		if boxed {
			title = selection + " | " + title
		} else if showHints {
			hints = selection + " | " + hints
		}
	}
	edge := panelStyle(interfaceGlyph(unicode, "│", "|"), cyan, color)
	add := func(text string) {
		text = truncateDiffLine(text, inner, unicode)
		if color && strings.Contains(text, "\x1b[") {
			text += reset
		}
		if boxed {
			text = edge + " " + text + strings.Repeat(" ", max(0, inner-visibleWidth(text))) + " " + edge
		}
		rows = append(rows, text)
	}
	rule := interfaceGlyph(unicode, "─", "-")
	if boxed {
		header := truncateDiffLine(title, width-5, unicode)
		rows = append(rows, panelStyle(interfaceGlyph(unicode, "╭", "+")+rule+" "+header+" "+strings.Repeat(rule, max(0, width-5-visibleWidth(header)))+interfaceGlyph(unicode, "╮", "+"), cyan, color))
	}
	cy = len(rows)
	if !editing {
		cx = margin
	}
	for _, row := range content[p.offset : p.offset+p.page] {
		add(row)
	}
	if feedback {
		add(panelStyle(p.feedback, yellow, color))
	}
	if editing {
		cy = len(rows)
		add(editor)
	}
	if showHints {
		add("")
		add(panelStyle(truncateDiffLine(hints, inner, unicode), dim, color))
	}
	if boxed {
		rows = append(rows, panelStyle(interfaceGlyph(unicode, "╰", "+")+strings.Repeat(rule, width-2)+interfaceGlyph(unicode, "╯", "+"), cyan, color))
	}
	return
}

// readLocalPrompt isolates a local decision from composer history, bindings,
// draft and cancellation. Keep the plain prompt in non-fixed terminals.
func (c *InputController) readLocalPrompt(prompt string) (string, error) {
	host := c.currentHost()
	if host == nil || !host.FixedInput() {
		c.SetPrompt(prompt)
		if host != nil {
			defer c.SetPrompt(host.CurrentInputPrompt())
		}
		return c.ReadLine()
	}
	p := &temporaryPanel{mode: textPanel, localPrompt: true, title: "Confirmation", body: host.Redaction().Text(redaction.Terminal, plainHistoryText(prompt)), prompt: "> ", hints: "Enter Submit   Esc Cancel"}
	c.setPanel(p)
	defer func() { c.setPanel(nil); host.RepaintActive() }()
	line, err := c.terminal.ReadTransient(c.panelKey)
	if err == errComposerPaused || p.cancelled || c.SubmissionKey() == 27 {
		return "", errQuestionDeferred
	}
	return line, err
}
