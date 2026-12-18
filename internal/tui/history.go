package tui

import (
	"io"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

const maxHistoryLines = 5000

type historyCell struct {
	char  rune
	style string
}

// historyWriter records a styled copy of persistent terminal output while
// interpreting cursor rewrites so transient progress animation is excluded.
type historyWriter struct {
	out      io.Writer
	onChange func()

	mu          sync.Mutex
	lines       []string
	archive     []string
	current     []historyCell
	cursor      int
	pending     []byte
	style       string
	baseID      uint64
	marks       map[uint64]actionMark
	currentMark *actionMark
}

func newHistoryWriter(out io.Writer) *historyWriter {
	return &historyWriter{out: out}
}

func (w *historyWriter) Write(data []byte) (int, error) {
	return w.writeMarked(data, nil)
}

func (w *historyWriter) writeMarked(data []byte, mark *actionMark) (int, error) {
	n, err := w.out.Write(data)
	if n > 0 {
		w.mu.Lock()
		w.record(data[:n], mark)
		w.mu.Unlock()
		if w.onChange != nil {
			w.onChange()
		}
	}
	return n, err
}

func (w *historyWriter) AddLine(line string) {
	w.mu.Lock()
	w.record([]byte(line+"\n"), nil)
	w.mu.Unlock()
	if w.onChange != nil {
		w.onChange()
	}
}

func (w *historyWriter) Clear() {
	w.mu.Lock()
	w.baseID += uint64(len(w.lines) + 1)
	w.lines = nil
	w.marks = nil
	w.currentMark = nil
	// Keep the complete session archive so /export still captures content
	// that was intentionally removed from the repaint window by /clear.
	w.current = nil
	w.cursor = 0
	w.pending = nil
	w.style = ""
	w.mu.Unlock()
	if w.onChange != nil {
		w.onChange()
	}
}

type historyLine struct {
	id   uint64
	text string
}

type historySnapshot struct {
	preview bool
	live    bool
	liveID  uint64
	lines   []historyLine
	style   string
	// Byte position in the unstyled unfinished line (carriage returns and
	// progress rewrites may leave the cursor before its end).
	cursor int
}

// historyExportSnapshot contains the complete styled history for export. The
// normal history snapshot remains bounded because it is used on every repaint;
// export takes this larger snapshot only when explicitly requested.
type historyExportSnapshot struct {
	lines   []string
	current string
}

// Snapshot includes the unfinished line without committing it. IDs survive
// retention trimming, so a viewport can keep reading the same logical line.
func (w *historyWriter) Snapshot() historySnapshot {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.snapshotLocked()
}

func (w *historyWriter) snapshotLocked() historySnapshot {
	s := historySnapshot{style: w.style, lines: make([]historyLine, 0, len(w.lines)+1)}
	for _, cell := range w.current[:min(w.cursor, len(w.current))] {
		s.cursor += len(string(cell.char))
	}
	for i, line := range w.lines {
		s.lines = append(s.lines, historyLine{w.baseID + uint64(i), line})
	}
	s.lines = append(s.lines, historyLine{w.baseID + uint64(len(w.lines)), renderHistoryCells(w.current)})
	return s
}

// ExportSnapshot returns every committed line, including lines that have been
// trimmed from the repaint window, plus the currently rendered unfinished
// line. The caller receives independent slices and may render them freely.
func (w *historyWriter) ExportSnapshot() historyExportSnapshot {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := historyExportSnapshot{lines: append([]string(nil), w.archive...)}
	if len(s.lines) == 0 && len(w.lines) > 0 {
		// This fallback keeps manually constructed or restored writers useful
		// when they predate the archive field.
		s.lines = append([]string(nil), w.lines...)
	}
	if limit := min(w.cursor, len(w.current)); limit > 0 {
		s.current = renderHistoryCells(w.current[:limit])
	}
	return s
}

func (w *historyWriter) Lines() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.lines...)
}

func (w *historyWriter) record(data []byte, mark *actionMark) {
	data = append(w.pending, data...)
	w.pending = nil
	for len(data) > 0 {
		if data[0] == '\x1b' {
			length, complete := ansiSequenceLength(data)
			if !complete {
				w.pending = append(w.pending, data...)
				return
			}
			sequence := string(data[:length])
			if length > 0 && data[length-1] == 'K' && string(data[2:length-1]) == "2" {
				w.current = nil
				w.currentMark = nil
				w.cursor = 0
			} else if length > 0 && data[length-1] == 'm' {
				parameters := string(data[2 : length-1])
				if parameters == "" || parameters == "0" {
					w.style = ""
				} else if hasANSIReset(parameters) {
					w.style = sequence
				} else {
					w.style = appendHistoryStyle(w.style, sequence)
				}
			}
			data = data[length:]
			continue
		}
		switch data[0] {
		case '\r':
			w.cursor = 0
			data = data[1:]
			continue
		case '\n':
			if len(w.current) == 0 {
				w.currentMark = mark
			}
			w.commit(w.current)
			w.currentMark = nil
			w.current = nil
			w.cursor = 0
			data = data[1:]
			continue
		}
		if !utf8.FullRune(data) {
			w.pending = append(w.pending, data...)
			return
		}
		r, size := utf8.DecodeRune(data)
		data = data[size:]
		if r < ' ' && r != '\t' {
			continue
		}
		w.currentMark = mark
		if w.cursor < len(w.current) {
			w.current[w.cursor] = historyCell{char: r, style: w.style}
		} else {
			w.current = append(w.current, historyCell{char: r, style: w.style})
		}
		w.cursor++
	}
}

// Replacing a foreground color must not retain every previous color. Gradient
// banners otherwise expand quadratically when history is repainted per frame.
func appendHistoryStyle(style, sequence string) string {
	foreground := func(s string) bool {
		if !strings.HasPrefix(s, "\x1b[") || !strings.HasSuffix(s, "m") {
			return false
		}
		p := s[2 : len(s)-1]
		if strings.HasPrefix(p, "38;") {
			return true
		}
		n, err := strconv.Atoi(p)
		return err == nil && (n >= 30 && n <= 39 || n >= 90 && n <= 97)
	}
	var b strings.Builder
	for len(style) > 0 {
		n, ok := ansiSequenceLength([]byte(style))
		if !ok || n == 0 {
			break
		}
		old := style[:n]
		if old != sequence && !(foreground(sequence) && foreground(old)) {
			b.WriteString(old)
		}
		style = style[n:]
	}
	b.WriteString(sequence)
	return b.String()
}

func hasANSIReset(parameters string) bool {
	for _, parameter := range strings.Split(parameters, ";") {
		if parameter == "0" {
			return true
		}
	}
	return false
}

func ansiSequenceLength(data []byte) (int, bool) {
	if len(data) < 2 {
		return 0, false
	}
	if data[1] != '[' {
		return 2, true
	}
	for index := 2; index < len(data); index++ {
		if data[index] >= 0x40 && data[index] <= 0x7e {
			return index + 1, true
		}
	}
	return 0, false
}

func (w *historyWriter) commit(line []historyCell) {
	rendered := renderHistoryCells(line)
	if w.currentMark != nil {
		if w.marks == nil {
			w.marks = make(map[uint64]actionMark)
		}
		mark := *w.currentMark
		if rendered == "" {
			mark = actionMark{}
		}
		w.marks[w.baseID+uint64(len(w.lines))] = mark
	}
	w.archive = append(w.archive, rendered)
	w.lines = append(w.lines, rendered)
	if len(w.lines) > maxHistoryLines {
		drop := maxHistoryLines / 5
		w.lines = append([]string(nil), w.lines[drop:]...)
		for i := 0; i < drop; i++ {
			delete(w.marks, w.baseID+uint64(i))
		}
		w.baseID += uint64(drop)
	}
}

func renderHistoryCells(line []historyCell) string {
	var rendered strings.Builder
	active := ""
	for _, cell := range line {
		if cell.style != active {
			if active != "" {
				rendered.WriteString(reset)
			}
			rendered.WriteString(cell.style)
			active = cell.style
		}
		rendered.WriteRune(cell.char)
	}
	if active != "" {
		rendered.WriteString(reset)
	}
	return rendered.String()
}
