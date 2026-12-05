package tui

import (
	"context"
	"io"
	"strings"
	"sync"
	"time"

	"qcode/internal/lineedit"
)

const (
	ctrlC = byte(3)
	ctrlU = byte(21)

	pageUpSequence       = "\x1b[5~"
	pageDownSequence     = "\x1b[6~"
	ctrlPageUpSequence   = "\x1b[5;5~"
	ctrlPageDownSequence = "\x1b[6;5~"
	rxvtCtrlPageUp       = "\x1b[5^"
	rxvtCtrlPageDown     = "\x1b[6^"
	altPreviousTab       = "\x1b,"
	altNextTab           = "\x1b."
	altQueuePanel        = "\x1bq"
	altTodoPanel         = "\x1bt"
	altTodoPanelUpper    = "\x1bT"
	bracketedPasteStart  = "\x1b[200~"
	bracketedPasteEnd    = "\x1b[201~"
)

type tabKeySequence struct {
	value     string
	direction int
}

var tabKeySequences = []tabKeySequence{
	{value: ctrlPageUpSequence, direction: -1},
	{value: ctrlPageDownSequence, direction: 1},
	{value: rxvtCtrlPageUp, direction: -1},
	{value: rxvtCtrlPageDown, direction: 1},
	{value: altPreviousTab, direction: -1},
	{value: altNextTab, direction: 1},
}

type historyBoundarySequence struct {
	value     string
	beginning bool
}

var historyBoundarySequences = []historyBoundarySequence{
	{value: "\x1b[H", beginning: true},
	{value: "\x1b[F"},
	{value: "\x1bOH", beginning: true},
	{value: "\x1bOF"},
	{value: "\x1b[1~", beginning: true},
	{value: "\x1b[4~"},
	{value: "\x1b[7~", beginning: true},
	{value: "\x1b[8~"},
}

// interruptReader owns terminal input so Ctrl+C can cancel an active agent
// task while ordinary input remains available for queued prompts.
type interruptReader struct {
	source   io.Reader
	data     chan byte
	injected chan byte
	rawWake  chan byte
	once     sync.Once

	mu          sync.Mutex
	injectMu    sync.Mutex
	cancel      context.CancelFunc
	page        func(int)
	scroll      func(int) bool
	boundary    func(bool) bool
	tab         func(int)
	queue       func()
	todo        func()
	err         error
	escapeTimer *time.Timer
	pending     []byte
	raw         bool
	pasteActive bool
}

func newInterruptReader(source io.Reader) *interruptReader {
	return &interruptReader{source: source, data: make(chan byte, 256), injected: make(chan byte, 256), rawWake: make(chan byte, 1)}
}

func (r *interruptReader) start() {
	r.once.Do(func() { go r.readLoop() })
}

func (r *interruptReader) swapCancel(cancel context.CancelFunc) context.CancelFunc {
	r.mu.Lock()
	defer r.mu.Unlock()
	previous := r.cancel
	r.cancel = cancel
	return previous
}

func (r *interruptReader) setCancel(cancel context.CancelFunc) {
	r.mu.Lock()
	r.cancel = cancel
	r.mu.Unlock()
}

func (r *interruptReader) setPageHandler(page func(int)) {
	r.mu.Lock()
	r.page = page
	r.mu.Unlock()
}

// The scroll handler returns true when history browsing consumes an arrow
// key for single-line scrolling. Otherwise the complete terminal sequence is
// forwarded to the prompt editor so Up/Down keep their prompt behavior.
func (r *interruptReader) setScrollHandler(scroll func(int) bool) {
	r.mu.Lock()
	r.scroll = scroll
	r.mu.Unlock()
}

// The handler returns true when history browsing consumes the key. Otherwise
// the complete terminal sequence is forwarded to the prompt editor.
func (r *interruptReader) setHistoryBoundaryHandler(boundary func(bool) bool) {
	r.mu.Lock()
	r.boundary = boundary
	r.mu.Unlock()
}

func (r *interruptReader) setTabHandler(tab func(int)) {
	r.mu.Lock()
	r.tab = tab
	r.mu.Unlock()
}

func (r *interruptReader) setQueueHandler(toggle func()) {
	r.mu.Lock()
	r.queue = toggle
	r.mu.Unlock()
}

func (r *interruptReader) setTodoHandler(toggle func()) {
	r.mu.Lock()
	r.todo = toggle
	r.mu.Unlock()
}

func (r *interruptReader) setRaw(raw bool) {
	r.mu.Lock()
	r.raw = raw
	r.pending = nil
	r.pasteActive = false
	r.mu.Unlock()
	if !raw {
		for {
			select {
			case <-r.rawWake:
			default:
				return
			}
		}
	}
}

const selectorEscapeWait = 30 * time.Millisecond

// readSelectorEscapeTail disambiguates a standalone Escape key from terminal
// escape sequences. Sequence bytes are normally already buffered together;
// the short wait matters only when Escape has no tail.
func (r *interruptReader) readSelectorEscapeTail() []byte {
	read := func() (byte, bool) {
		timer := time.NewTimer(selectorEscapeWait)
		defer timer.Stop()
		r.mu.Lock()
		raw := r.raw
		r.mu.Unlock()
		if raw {
			select {
			case value, open := <-r.data:
				return value, open
			case value := <-r.rawWake:
				return value, true
			case <-timer.C:
				return 0, false
			}
		}
		select {
		case value, open := <-r.data:
			return value, open
		case value := <-r.injected:
			return value, true
		case <-timer.C:
			return 0, false
		}
	}

	first, ok := read()
	if !ok {
		return nil
	}
	tail := []byte{first}
	if first != '[' {
		return tail
	}
	for len(tail) < 31 {
		next, ok := read()
		if !ok {
			break
		}
		tail = append(tail, next)
		if next >= 0x40 && next <= 0x7e {
			break
		}
	}
	return tail
}

// wakeRaw dismisses a raw selector without placing a synthetic key into the
// normal line editor. Browser prompts use it to close the /remote panel.
func (r *interruptReader) wakeRaw() {
	r.mu.Lock()
	raw := r.raw
	r.mu.Unlock()
	if !raw {
		return
	}
	select {
	case r.rawWake <- 0:
	default:
	}
}

func (r *interruptReader) interruptLine() {
	r.data <- ctrlU
	r.data <- '\r'
}

func (r *interruptReader) inject(data []byte) {
	go func() {
		r.injectMu.Lock()
		defer r.injectMu.Unlock()
		for _, key := range data {
			r.injected <- key
		}
	}()
}

// Restored drafts must enter the editor as data when they contain newlines,
// so their newlines cannot submit prompts or disappear during reinjection.
// Long single-line drafts use the same bracketed path to stay collapsed;
// short multiline drafts stay literal but keep their line breaks.
func (r *interruptReader) injectDraft(draft string) {
	if strings.ContainsAny(draft, "\r\n") || lineedit.ShouldCollapsePaste([]rune(draft)) {
		r.inject([]byte(bracketedPasteStart + draft + bracketedPasteEnd))
		return
	}
	r.inject([]byte(draft))
}

func (r *interruptReader) Read(buffer []byte) (int, error) {
	if len(buffer) == 0 {
		return 0, nil
	}
	first, source, ok := r.nextByte()
	if !ok {
		r.mu.Lock()
		err := r.err
		r.mu.Unlock()
		if err == nil {
			err = io.EOF
		}
		return 0, err
	}
	buffer[0] = first
	count := 1
	for count < len(buffer) {
		select {
		case next, open := <-source:
			if !open {
				return count, nil
			}
			buffer[count] = next
			count++
		default:
			return count, nil
		}
	}
	return count, nil
}

// nextByte keeps programmatic input separate from terminal keystrokes while a
// raw selector is active. Browser prompts injected during a selector wait for
// the normal line editor instead of becoming selector navigation keys.
func (r *interruptReader) nextByte() (byte, <-chan byte, bool) {
	r.mu.Lock()
	raw := r.raw
	r.mu.Unlock()
	if raw {
		select {
		case key, ok := <-r.data:
			return key, r.data, ok
		case key := <-r.rawWake:
			return key, r.rawWake, true
		}
	}
	select {
	case key, ok := <-r.data:
		return key, r.data, ok
	case key := <-r.injected:
		return key, r.injected, true
	}
}

func (r *interruptReader) readLoop() {
	defer func() {
		r.mu.Lock()
		if r.escapeTimer != nil {
			r.escapeTimer.Stop()
		}
		r.pending = nil
		close(r.data)
		r.mu.Unlock()
	}()
	buffer := make([]byte, 256)
	for {
		count, err := r.source.Read(buffer)
		if count > 0 {
			r.route(buffer[:count])
		}
		if err != nil {
			r.mu.Lock()
			r.err = err
			r.mu.Unlock()
			return
		}
	}
}

func (r *interruptReader) route(input []byte) {
	r.mu.Lock()
	if r.raw {
		r.pending = nil
		r.mu.Unlock()
		// A selector needs mu to read. Release it before a full input buffer
		// makes the producer wait for that same reader to drain it.
		for _, key := range input {
			r.data <- key
		}
		return
	}
	cancel := r.cancel
	page := r.page
	scroll := r.scroll
	boundary := r.boundary
	tab := r.tab
	queue := r.queue
	todo := r.todo
	pasteActive := r.pasteActive
	pending := append([]byte(nil), r.pending...)
	r.pending = nil
	if r.escapeTimer != nil {
		r.escapeTimer.Stop()
		r.escapeTimer = nil
	}
	r.mu.Unlock()

	input = append(pending, input...)
	for len(input) > 0 {
		marker := bracketedPasteStart
		if pasteActive {
			marker = bracketedPasteEnd
		}
		if strings.HasPrefix(string(input), marker) {
			pasteActive = !pasteActive
			r.mu.Lock()
			r.pasteActive = pasteActive
			r.mu.Unlock()
			for _, key := range input[:len(marker)] {
				r.data <- key
			}
			input = input[len(marker):]
			continue
		}
		if pasteActive {
			if strings.HasPrefix(marker, string(input)) {
				r.mu.Lock()
				r.pending = append(r.pending, input...)
				r.mu.Unlock()
				return
			}
			// Clipboard control bytes and shortcuts are literal input.
			r.data <- input[0]
			input = input[1:]
			continue
		}
		if beginning, length, ok := matchHistoryBoundarySequence(input); ok && boundary != nil {
			if !boundary(beginning) {
				for _, key := range input[:length] {
					r.data <- key
				}
			}
			input = input[length:]
			continue
		}
		if len(input) >= len(altQueuePanel) && string(input[:len(altQueuePanel)]) == altQueuePanel {
			if queue != nil {
				queue()
			}
			input = input[len(altQueuePanel):]
			continue
		}
		if len(input) >= len(altTodoPanel) && (string(input[:len(altTodoPanel)]) == altTodoPanel || string(input[:len(altTodoPanelUpper)]) == altTodoPanelUpper) {
			if todo != nil {
				todo()
			}
			input = input[len(altTodoPanel):]
			continue
		}
		if direction, length, ok := matchTabKeySequence(input); ok {
			if tab != nil {
				tab(direction)
			}
			input = input[length:]
			continue
		}
		if len(input) >= len(pageUpSequence) && string(input[:len(pageUpSequence)]) == pageUpSequence {
			if page != nil {
				page(1)
			}
			input = input[len(pageUpSequence):]
			continue
		}
		if len(input) >= len(pageDownSequence) && string(input[:len(pageDownSequence)]) == pageDownSequence {
			if page != nil {
				page(-1)
			}
			input = input[len(pageDownSequence):]
			continue
		}
		if len(input) >= len(arrowUpSequence) && string(input[:len(arrowUpSequence)]) == arrowUpSequence {
			consumed := false
			if scroll != nil {
				consumed = scroll(1)
			}
			if !consumed {
				for _, key := range input[:len(arrowUpSequence)] {
					r.data <- key
				}
			}
			input = input[len(arrowUpSequence):]
			continue
		}
		if len(input) >= len(arrowDownSequence) && string(input[:len(arrowDownSequence)]) == arrowDownSequence {
			consumed := false
			if scroll != nil {
				consumed = scroll(-1)
			}
			if !consumed {
				for _, key := range input[:len(arrowDownSequence)] {
					r.data <- key
				}
			}
			input = input[len(arrowDownSequence):]
			continue
		}
		if isKnownSequencePrefix(input) {
			r.mu.Lock()
			r.pending = append(r.pending, input...)
			if len(r.pending) == 1 && r.pending[0] == 27 {
				r.escapeTimer = time.AfterFunc(35*time.Millisecond, func() {
					r.mu.Lock()
					if len(r.pending) == 1 && r.pending[0] == 27 {
						r.pending = nil
						r.data <- 29
						r.mu.Unlock()
						return
					}
					r.mu.Unlock()
				})
			}
			r.mu.Unlock()
			return
		}
		key := input[0]
		input = input[1:]
		if cancel != nil {
			if key == ctrlC {
				cancel()
				return
			}
		}
		if key == ctrlC {
			// Clear the current input and submit an empty line. x/term treats a
			// raw Ctrl+C as EOF, which would otherwise exit the application.
			r.data <- ctrlU
			r.data <- '\r'
			continue
		}
		r.data <- key
	}
}

func matchTabKeySequence(input []byte) (direction, length int, ok bool) {
	for _, sequence := range tabKeySequences {
		if len(input) >= len(sequence.value) && string(input[:len(sequence.value)]) == sequence.value {
			return sequence.direction, len(sequence.value), true
		}
	}
	return 0, 0, false
}

func matchHistoryBoundarySequence(input []byte) (beginning bool, length int, ok bool) {
	for _, sequence := range historyBoundarySequences {
		if len(input) >= len(sequence.value) && string(input[:len(sequence.value)]) == sequence.value {
			return sequence.beginning, len(sequence.value), true
		}
	}
	return false, 0, false
}

func isKnownSequencePrefix(input []byte) bool {
	prefix := string(input)
	if len(prefix) < len(altQueuePanel) && altQueuePanel[:len(prefix)] == prefix {
		return true
	}
	for _, sequence := range []string{pageUpSequence, pageDownSequence, arrowUpSequence, arrowDownSequence, bracketedPasteStart} {
		if len(prefix) < len(sequence) && sequence[:len(prefix)] == prefix {
			return true
		}
	}
	for _, sequence := range tabKeySequences {
		if len(prefix) < len(sequence.value) && sequence.value[:len(prefix)] == prefix {
			return true
		}
	}
	for _, sequence := range historyBoundarySequences {
		if len(prefix) < len(sequence.value) && sequence.value[:len(prefix)] == prefix {
			return true
		}
	}
	// Buffer only strict prefixes of the supported Shift+Enter / Ctrl+Enter
	// encodings (CSI 13;mod u/~ and CSI 27;mod;13~/u) so those bytes stay
	// atomic until the terminator arrives. Other incomplete numeric CSIs
	// (e.g. Delete) keep the legacy behavior of forwarding byte-by-byte;
	// the line editor reassembles them via its remainder buffer.
	if isModifiedEnterPrefix(input) {
		return true
	}
	return false
}

// isModifiedEnterPrefix reports whether input is a strict prefix of a
// supported modified-Enter sequence. Modifiers are digits (2-8 in practice
// for Shift/Ctrl/Alt combos, multi-digit when Meta/Super are involved), so
// any digit run buffers here; the line editor reassembles the rest via its
// remainder buffer.
func isModifiedEnterPrefix(input []byte) bool {
	s := string(input)
	// Complete sequences handled by parseModifiedEnter in lineedit:
	//   ESC[13u, ESC[13;{m}u, ESC[13;{m}~, ESC[27;{m};13~, ESC[27;{m};13u
	// where {m} is one or more digits. Only strict prefixes buffer; lone
	// ESC / ESC[ are already covered above by existing prefix checks.
	if len(s) < 3 {
		return false
	}
	// CSI 13 ... : ESC [ 1 3 [; digits]
	if len(s) >= 3 && s[0] == 0x1b && s[1] == '[' && s[2] == '1' {
		if s == "\x1b[1" {
			return true
		}
		if len(s) >= 4 && s[3] == '3' {
			if s == "\x1b[13" {
				return true
			}
			if len(s) >= 5 && s[4] == ';' {
				if s == "\x1b[13;" {
					return true
				}
				// "\x1b[13;" + digits (strict prefix, terminator u/~ not yet seen)
				digits := s[5:]
				if len(digits) > 0 && allDigits(digits) {
					return true
				}
			} else if len(s) == 4 {
				// Already handled "\x1b[13" above; "\x1b[1X" with X != '3'
				// is not a modified-Enter start.
				return false
			}
		}
	}
	// CSI 27 ... : ESC [ 2 7 ; digits [; digits [; 1 3]]
	if len(s) >= 4 && s[0] == 0x1b && s[1] == '[' && s[2] == '2' && s[3] == '7' {
		if s == "\x1b[27" {
			return true
		}
		if len(s) >= 5 && s[4] == ';' {
			rest := s[5:]
			if rest == "" {
				return true
			}
			// Split modifier digits, then optional ";", ";1", ";13".
			i := 0
			for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
				i++
			}
			if i == 0 {
				return false
			}
			tail := rest[i:]
			if tail == "" {
				// "\x1b[27;{m}" — modifier complete, ";13~/u" still missing.
				return true
			}
			if tail == ";" || tail == ";1" || tail == ";13" {
				return true
			}
		}
	}
	return false
}

func allDigits(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
