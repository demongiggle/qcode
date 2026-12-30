package tui

import (
	"context"
	"fmt"
	"io"
	"qcode/internal/redaction"
	"strings"
)

const planViewHint = "Plan view"
const skillPlanViewHint = "Skill draft"
const todoViewHint = "Todo"

type planPager struct {
	lines   []string
	top     int
	hint    string
	quote   bool
	unicode bool
}

func newPlanPager(plan string, width int) planPager {
	plan = strings.ReplaceAll(plan, "\r\n", "\n")
	plan = strings.ReplaceAll(plan, "\r", "\n")
	wrapped := wrapANSI(plan, max(1, width), "")
	return planPager{lines: strings.Split(wrapped, "\n"), hint: planViewHint}
}

func newTodoPager(todo string, width int) planPager {
	todo = strings.ReplaceAll(todo, "\r\n", "\n")
	todo = strings.ReplaceAll(todo, "\r", "\n")
	wrapped := wrapANSI(todo, max(1, width), "")
	return planPager{lines: strings.Split(wrapped, "\n"), hint: todoViewHint}
}

func newSkillPlanPager(draft string, width int, unicodeEnabled bool) planPager {
	draft = strings.ReplaceAll(draft, "\r\n", "\n")
	draft = strings.ReplaceAll(draft, "\r", "\n")
	quote := "│ "
	if !unicodeEnabled {
		quote = "| "
	}
	contentWidth := max(1, width-visibleWidth(quote))
	var lines []string
	for _, line := range strings.Split(draft, "\n") {
		line = sanitizeDiffLine(line, "<ESC>")
		wrapped := wrapANSI(line, contentWidth, strings.Repeat(" ", visibleWidth(quote)))
		lines = append(lines, strings.Split(wrapped, "\n")...)
	}
	return planPager{lines: lines, hint: skillPlanViewHint, quote: true, unicode: unicodeEnabled}
}

func (p planPager) maxTop(visible int) int {
	return max(0, len(p.lines)-max(1, visible))
}

func (p *planPager) move(delta, visible int) {
	p.top = max(0, min(p.maxTop(visible), p.top+delta))
}

func (p *planPager) page(direction, visible int) {
	p.move(direction*max(1, visible), visible)
}

func (p *planPager) home() {
	p.top = 0
}

func (p *planPager) end(visible int) {
	p.top = p.maxTop(visible)
}

// showPlanPager renders a plan without touching the history writer. The caller
// owns the terminal's raw-mode and screen-region setup.
func showPlanPager(in io.Reader, out io.Writer, plan string, width, height int, color bool) error {
	height = max(1, height)
	return runPlanPager(in, out, func(width int) planPager { return newPlanPager(plan, width) }, width, height, color)
}

// showTodoPager renders a todo checklist without touching the history writer.
// The caller owns the terminal's raw-mode and screen-region setup.
func showTodoPager(in io.Reader, out io.Writer, todo string, width, height int, color bool) error {
	height = max(1, height)
	return runPlanPager(in, out, func(width int) planPager { return newTodoPager(todo, width) }, width, height, color)
}

func showSkillPlanPager(in io.Reader, out io.Writer, draft string, width, height int, color, unicodeEnabled bool) error {
	height = max(1, height)
	return runPlanPager(in, out, func(width int) planPager { return newSkillPlanPager(draft, width, unicodeEnabled) }, width, height, color)
}

func (pager *planPager) navigate(key string, visible int) bool {
	switch key {
	case selectorPageUp:
		pager.page(-1, visible)
	case selectorPageDown:
		pager.page(1, visible)
	case arrowUpSequence:
		pager.move(-1, visible)
	case arrowDownSequence:
		pager.move(1, visible)
	case "\x1b[H", "g", "\x01":
		pager.home()
	case "\x1b[F", "G", "\x05":
		pager.end(visible)
	default:
		return false
	}
	return true
}

func runPlanPager(in io.Reader, out io.Writer, reflow func(int) planPager, width, height int, color bool) error {
	var pager planPager
	for {
		w, h := commandSize(out, width, height)
		if width != w || pager.lines == nil {
			top := pager.top
			pager = reflow(w)
			pager.top = top
		}
		width, height = w, h
		pager.top = min(pager.top, pager.maxTop(height-1))
		renderPlanPager(out, pager, width, height, color)
		key, err := readSelectorKey(in)
		if err != nil {
			return err
		}
		switch key {
		case string(ctrlC), "q", "Q", "\x1b", "\b", "\x7f":
			return nil
		default:
			pager.navigate(key, height-1)
		}
	}
}

func renderPlanPager(out io.Writer, pager planPager, width, height int, color bool) {
	if width < 1 {
		width = 1
	}
	setListFooter(out, "Up/Down: scroll | PgUp/PgDn: page | Home/End", selectorLeaveHint)
	header := pager.hint
	if pager.maxTop(height-1) > 0 {
		first := pager.top + 1
		last := min(len(pager.lines), pager.top+max(1, height-1))
		header = fmt.Sprintf("%s | %d-%d/%d", header, first, last, len(pager.lines))
	}
	header = viewHeading(header, color)
	var output strings.Builder
	for row := 0; row < height; row++ {
		line := ""
		if row == 0 {
			line = header
		} else {
			index := pager.top + row - 1
			if index < len(pager.lines) {
				line = pager.lines[index]
			}
		}
		if row > 0 && pager.quote {
			marker := "│ "
			if !pager.unicode {
				marker = "| "
			}
			if color {
				line = cyan + marker + reset + line
			} else {
				line = marker + line
			}
		}
		fmt.Fprintf(&output, "\x1b[%d;1H\x1b[2K%s\x1b[0m", row+selectorFirstOutputRow(out), paintSelectorRow(out, truncateDiffLine(line, width, false)))
	}
	_, _ = io.WriteString(out, output.String())
}

type planViewWriter struct {
	ui    *UI
	start int
}

func (w planViewWriter) commandView() *TerminalView { return w.ui.termView() }

func (w planViewWriter) firstOutputRow() int { return max(2, w.start) }

func (w planViewWriter) paintRow(line string) string {
	return sessionPickerWriter{w.ui}.paintRow(line)
}

func (w planViewWriter) Write(data []byte) (int, error) {
	w.ui.view.mu.Lock()
	defer w.ui.view.mu.Unlock()
	return w.ui.view.out.Write(data)
}

func (u *UI) showPlanView(ctx context.Context, plan string) error {
	return u.showPlanViewWith(ctx, plan, false)
}

func (u *UI) showSkillPlanView(ctx context.Context, draft string) error {
	return u.showPlanViewWith(ctx, draft, true)
}

func (u *UI) showTodoView(ctx context.Context, todo string) error {
	todo = u.view.redaction.Text(redaction.Terminal, todo)
	if u.inputController.Reader() == nil || u.view.out == nil || !u.view.fixedInput {
		return fmt.Errorf("todo view requires an interactive terminal")
	}
	return u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
		u.view.mu.Lock()
		width := u.view.width
		start := u.termView().LatestPromptStartLocked()
		visible := u.termView().CommandViewHeightLocked()
		u.view.mu.Unlock()
		writer := planViewWriter{ui: u, start: start}
		return showTodoPager(in, writer, todo, width, visible, ColorEnabled(u.view.out))
	})
}

func (u *UI) showPlanViewWith(ctx context.Context, plan string, skillDraft bool) error {
	plan = u.view.redaction.Text(redaction.Terminal, plan)
	if u.inputController.Reader() == nil || u.view.out == nil || !u.view.fixedInput {
		return fmt.Errorf("plan view requires an interactive terminal")
	}
	return u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
		u.view.mu.Lock()
		width := u.view.width
		start := u.termView().LatestPromptStartLocked()
		visible := u.termView().CommandViewHeightLocked()
		u.view.mu.Unlock()
		writer := planViewWriter{ui: u, start: start}
		if skillDraft {
			return showSkillPlanPager(in, writer, plan, width, visible, ColorEnabled(u.view.out), u.view.unicode)
		}
		return showPlanPager(in, writer, plan, width, visible, ColorEnabled(u.view.out))
	})
}
