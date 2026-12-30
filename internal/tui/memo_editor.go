package tui

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"qcode/internal/memo"
	"qcode/internal/redaction"
)

// Editing owns a separate buffer. No text or key passes through chat history,
// tab switching, slash completion, or the active agent's cancellation hook.
type memoEditor struct {
	id     string
	text   []rune
	cursor int
}

func newMemoEditor(m memo.Memo) memoEditor {
	text := []rune(m.Text)
	return memoEditor{id: m.ID, text: text, cursor: len(text)}
}

func (e *memoEditor) insert(value string) {
	chars := []rune(value)
	e.text = slices.Insert(e.text, e.cursor, chars...)
	e.cursor += len(chars)
}

func (e *memoEditor) key(key string) {
	start, end := e.cursor, e.cursor
	for start > 0 && e.text[start-1] != '\n' {
		start--
	}
	for end < len(e.text) && e.text[end] != '\n' {
		end++
	}
	switch key {
	case "\x1b[D", "\x02":
		e.cursor = max(0, e.cursor-1)
	case "\x1b[C", "\x06":
		e.cursor = min(len(e.text), e.cursor+1)
	case "\x1b[H", "\x01":
		e.cursor = start
	case "\x1b[F", "\x05":
		e.cursor = end
	case arrowUpSequence:
		if start > 0 {
			prev := start - 1
			for prev > 0 && e.text[prev-1] != '\n' {
				prev--
			}
			e.cursor = min(start-1, prev+e.cursor-start)
		}
	case arrowDownSequence:
		if end < len(e.text) {
			next := end + 1
			for next < len(e.text) && e.text[next] != '\n' {
				next++
			}
			e.cursor = min(next, end+1+e.cursor-start)
		}
	case "\b", "\x7f":
		if e.cursor > 0 {
			e.text = slices.Delete(e.text, e.cursor-1, e.cursor)
			e.cursor--
		}
	case "\x1b[3~", "\x04":
		if e.cursor < len(e.text) {
			e.text = slices.Delete(e.text, e.cursor, e.cursor+1)
		}
	case "\x15":
		e.text = slices.Delete(e.text, start, e.cursor)
		e.cursor = start
	case "\x0b":
		e.text = slices.Delete(e.text, e.cursor, end)
	case "\n", "\t":
		e.insert(key)
	default:
		if printableSelectorKey(key) {
			e.insert(key)
		}
	}
}

func (e *memoEditor) save(ctx context.Context, store memoStore) (memo.Memo, error) {
	value := strings.TrimSpace(string(e.text))
	if value == "" {
		return memo.Memo{}, fmt.Errorf("Enter some text or press Esc to cancel")
	}
	if len(value) > memo.MaxMemoBytes {
		return memo.Memo{}, fmt.Errorf("Memo exceeds %d bytes", memo.MaxMemoBytes)
	}
	if e.id != "" {
		return store.Update(ctx, e.id, value)
	}
	m, _, err := store.Add(ctx, value)
	return m, err
}

// Read through the closing marker even when rejecting a paste, so trailing
// bytes cannot turn into commands. Only newlines and tabs are valid controls.
func readMemoPaste(in io.Reader) (string, error) {
	var buf []byte
	var one [1]byte
	for {
		if _, err := io.ReadFull(in, one[:]); err != nil {
			return "", err
		}
		buf = append(buf, one[0])
		if one[0] == '~' && len(buf) >= len(bracketedPasteEnd) && string(buf[len(buf)-len(bracketedPasteEnd):]) == bracketedPasteEnd {
			break
		}
	}
	s := strings.TrimSuffix(string(buf), bracketedPasteEnd)
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s), nil
}

func (e *memoEditor) render(out io.Writer, lines []string, width, height int, color, unicodeEnabled bool, policy *redaction.Policy) int {
	title := "New memo"
	if e.id != "" {
		title = "Edit memo"
	}
	text := string(e.text)
	count := len(strings.TrimSpace(text))
	setListFooter(out, "Enter: save | Ctrl+J: newline | Tab: indent", selectorLeaveHint)
	first := min(1, height-1)
	lines[0] = viewHeading(fmt.Sprintf("%s | %d / %d bytes", title, count, memo.MaxMemoBytes), color)
	safe, pos := memoInputDisplay(policy, text, e.cursor)
	rows, y, x := inputRows(safe, pos, width, 0)
	visible := height - first
	offset := max(0, y-visible+1)
	copy(lines[first:height], rows[offset:])
	paintSessionRows(out, lines, width, unicodeEnabled)
	fmt.Fprintf(out, "\x1b[%d;%dH", selectorFirstOutputRow(out)+first+y-offset, x+1)
	return visible
}

func memoInputDisplay(policy *redaction.Policy, text string, pos int) (string, int) {
	safe, pos := maskedInput(policy, text, pos)
	if strings.Contains(safe, "\t") {
		before := string([]rune(safe)[:pos])
		pos += 3 * strings.Count(before, "\t")
		safe = strings.ReplaceAll(safe, "\t", "    ")
	}
	return safe, pos
}

// Mask the full text before wrapping. Keep the cursor in the common prefix
// or suffix when a replacement changes the number of displayed runes.
func maskedInput(policy *redaction.Policy, text string, pos int) (string, int) {
	pos = max(0, min(pos, utf8.RuneCountInString(text)))
	safe := policy.Text(redaction.Terminal, text)
	if safe == text {
		return text, pos
	}
	a, b := []rune(text), []rune(safe)
	prefix := 0
	for prefix < min(len(a), len(b)) && a[prefix] == b[prefix] {
		prefix++
	}
	if pos <= prefix {
		return safe, pos
	}
	suffix := 0
	for suffix < min(len(a), len(b))-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	return safe, len(b) - min(suffix, len(a)-pos)
}
