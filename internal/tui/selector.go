package tui

import (
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"qcode/internal/lineedit"
)

const (
	selectorResize    = "<resize>"
	selectorPageUp    = "\x1b[5~"
	selectorPageDown  = "\x1b[6~"
	selectorLeaveHint = "Esc: back | Ctrl+C: close"
)

type selectorResult int

const (
	selectorCancelled selectorResult = iota
	selectorAccepted
	selectorBack
)

func readSelectorKey(in io.Reader) (string, error) {
	for {
		key, err := readRawSelectorKey(in)
		if err != nil {
			return "", err
		}
		if len(key) >= 3 && key[0] == 27 && key[1] == '[' {
			if decoded, ok := lineedit.ParseEnhancedKey([]byte(key)); ok {
				switch decoded.Kind {
				case lineedit.EnhancedIgnore:
					continue
				case lineedit.EnhancedEscape:
					return "\x1b", nil
				case lineedit.EnhancedBytes:
					key = string(decoded.Bytes)
				}
			}
		}
		switch key {
		case "\x1bOH", "\x1b[1~", "\x1b[7~":
			return "\x1b[H", nil
		case "\x1bOF", "\x1b[4~", "\x1b[8~":
			return "\x1b[F", nil
		}
		return key, nil
	}
}

func readRawSelectorKey(in io.Reader) (string, error) {
	var first [1]byte
	if r, ok := in.(*interruptReader); ok {
		n, err := r.read(first[:], r.resize)
		if err != nil {
			return "", err
		}
		if n == 0 {
			return selectorResize, nil
		}
	} else if _, err := io.ReadFull(in, first[:]); err != nil {
		return "", err
	}
	if first[0] != 27 {
		if first[0] >= utf8.RuneSelf {
			key := first[:]
			for !utf8.FullRune(key) && len(key) < utf8.UTFMax {
				var next [1]byte
				if _, err := io.ReadFull(in, next[:]); err != nil {
					return "", err
				}
				key = append(key, next[0])
			}
			return string(key), nil
		}
		return string(first[:]), nil
	}
	// A terminal does not delimit a standalone Escape key. Interactive input
	// therefore waits briefly for a possible CSI tail, while finite readers
	// used by tests can continue relying on EOF as the delimiter.
	if reader, ok := in.(interface{ readSelectorEscapeTail() []byte }); ok {
		return string(append(first[:], reader.readSelectorEscapeTail()...)), nil
	}
	var tail [2]byte
	if _, err := io.ReadFull(in, tail[:]); err != nil {
		return string(first[:]), nil
	}
	key := string(append(first[:], tail[:]...))
	if tail[0] != '[' || (tail[1] >= 0x40 && tail[1] <= 0x7e) {
		return key, nil
	}
	for len(key) < 32 {
		var next [1]byte
		if _, err := io.ReadFull(in, next[:]); err != nil {
			break
		}
		key += string(next[:])
		if next[0] >= 0x40 && next[0] <= 0x7e {
			break
		}
	}
	return key, nil
}

func selectorVisible(total, requested int) int {
	if requested < 1 || requested > total {
		return total
	}
	return requested
}

func selectorInitialStart(selected, total, visible int) int {
	return selectorStart(selected, total, visible, 0)
}

func selectorStart(selected, total, visible, _ int) int {
	if total == 0 || visible == 0 {
		return 0
	}
	return selected / visible * visible
}

func selectorPage(selected, _ int, total, visible, direction int) (int, int) {
	selected = min(total-1, max(0, selected+direction*visible))
	return selected, selectorStart(selected, total, visible, 0)
}

const filterHeaderRows = 2

// Leave the tabs, the fixed footer and one cursor row outside a streaming list.
func listWindow(height, headerRows int) int {
	return min(12, max(1, height-3-headerRows))
}

func matchSummary(title string, matched, total int) string {
	return fmt.Sprintf("%s | Matches: %d/%d", title, matched, total)
}

func filterLine(query string, width int) string {
	if query == "" {
		query = "type to filter"
	}
	return truncateDiffLine("Filter: "+sanitizeDiffLine(query, "<ESC>"), width, false)
}

type commandViewOutput interface {
	commandView() *TerminalView
}

type selectorWriter struct {
	themeWriter
	view *TerminalView
}

func (w selectorWriter) commandView() *TerminalView { return w.view }

// The command view owns the bottom row, independently of the list's cursor.
func setListFooter(out io.Writer, actions, leave string) {
	if w, ok := out.(commandViewOutput); ok {
		v := w.commandView()
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.commandViewActive && (v.listActions != actions || v.listLeaveHint != leave) {
			v.listActions, v.listLeaveHint = actions, leave
			v.DrawCommandViewHintLocked()
		}
	}
}

func filterLeaveHint(query string) string {
	if query != "" {
		return "Esc: clear filter | Ctrl+C: close"
	}
	return selectorLeaveHint
}

// Drop whole lower-priority actions before shortening the exit instructions.
func listFooter(actions, leave string, width int) string {
	for actions != "" {
		line := actions + " | " + leave
		if visibleWidth(line) <= width {
			return line
		}
		end := strings.LastIndex(actions, " | ")
		if end < 0 {
			break
		}
		actions = actions[:end]
	}
	return truncateDiffLine(leave, width, false)
}

// paintSelectorRow lets every selector share the active palette while keeping
// standalone renderers usable with ordinary writers.
func paintSelectorRow(out io.Writer, line string) string {
	if painter, ok := out.(interface{ paintRow(string) string }); ok {
		return painter.paintRow(line)
	}
	return line
}

func printSelectorRow(out io.Writer, line string) {
	fmt.Fprintln(out, paintSelectorRow(out, line))
}

// replaceSelectorRow changes one row while preserving the cursor immediately
// below the selector. row is zero-based from the top of the rendered block.
func replaceSelectorRow(out io.Writer, rows, row int, line string) {
	fmt.Fprintf(out, "\x1b[s\x1b[%dA\r\x1b[2K%s\x1b[u", rows-row, paintSelectorRow(out, line))
}

func clearSelector(out io.Writer, rows int) {
	for range rows {
		fmt.Fprint(out, "\x1b[1A\r\x1b[2K")
	}
}

func printableSelectorKey(key string) bool {
	r, size := utf8.DecodeRuneInString(key)
	return key != "" && size == len(key) && utf8.ValidString(key) && unicode.IsPrint(r)
}

func dropLastRune(s string) string {
	_, size := utf8.DecodeLastRuneInString(s)
	return s[:len(s)-size]
}

func commandSize(out io.Writer, width, height int) (int, int) {
	if w, ok := out.(commandViewOutput); ok {
		v := w.commandView()
		v.mu.Lock()
		width, height = v.width, v.CommandViewHeightLocked()
		v.mu.Unlock()
	}
	return max(1, width), max(1, height)
}

// Relative selectors leave the cursor just below the last row. Re-anchor
// after terminal reflow instead of moving up by the previous frame height.
func resetSelector(out io.Writer) (int, int) {
	width, height := commandSize(out, 80, 24)
	for i := 0; i < height; i++ {
		fmt.Fprintf(out, "\x1b[%d;1H\x1b[2K", i+2)
	}
	fmt.Fprint(out, "\x1b[2;1H")
	return width, height
}

func resizeList(out io.Writer, total, headers int) (width, visible int) {
	width, height := resetSelector(out)
	return width, min(total, min(12, max(1, height-headers-1)))
}

func (w selectorWriter) paintRow(line string) string {
	if w.view != nil {
		w.view.mu.Lock()
		w.width = w.view.width
		w.view.mu.Unlock()
	}
	return w.themeWriter.paintRow(line)
}
