package tui

import (
	"context"
	"errors"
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
	altQueuePanelUpper   = "\x1bQ"
	altTodoPanel         = "\x1bt"
	altTodoPanelUpper    = "\x1bT"
	altPlanPanel         = "\x1bp"
	altPlanPanelUpper    = "\x1bP"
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
	resize   chan struct{}
	once     sync.Once

	mu          sync.Mutex
	sendMu      sync.Mutex // serializes interruptLine sends with closeData
	dataClosed  bool
	injectMu    sync.Mutex
	cancel      context.CancelFunc
	page        func(int)
	scroll      func(int) bool
	boundary    func(bool) bool
	tab         func(int)
	queue       func()
	todo        func()
	plan        func() bool
	err         error
	escapeTimer *time.Timer
	pending     []byte
	raw         bool
	panelWake   chan struct{}
	panelDone   <-chan struct{}
	report      bool
	composer    bool
	remote      chan string
	pause       chan struct{}
	pasteActive bool
}

func newInterruptReader(source io.Reader) *interruptReader {
	return &interruptReader{source: source, pause: make(chan struct{}, 1), remote: make(chan string, 64), data: make(chan byte, 256), injected: make(chan byte, 256), rawWake: make(chan byte, 1), resize: make(chan struct{}, 1)}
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

// The handler returns true when it consumes Alt+P (an eligible plan/skill
// draft view was queued). Otherwise the sequence is forwarded unchanged.
func (r *interruptReader) setPlanHandler(plan func() bool) {
	r.mu.Lock()
	r.plan = plan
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
			case <-r.resize:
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
	if first == 'O' {
		if next, ok := read(); ok {
			tail = append(tail, next)
		}
		return tail
	}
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

// sendData queues one byte unless readLoop has already closed data (source
// EOF). interruptLine runs on the agent-event goroutine, which can fire long
// after EOF; sending on the closed channel would panic.
func (r *interruptReader) sendData(key byte) {
	r.sendMu.Lock()
	defer r.sendMu.Unlock()
	if r.dataClosed {
		return
	}
	r.data <- key
}

func (r *interruptReader) closeData() {
	r.sendMu.Lock()
	defer r.sendMu.Unlock()
	if r.dataClosed {
		return
	}
	r.dataClosed = true
	close(r.data)
}

func (r *interruptReader) interruptLine() {
	// A synthetic Enter must never confirm a selected action.
	r.mu.Lock()
	wake, raw := r.panelWake, r.raw
	r.mu.Unlock()
	// Background interactions are processed when the selector returns. Never
	// synthesize an Enter in a modal editor or confirmation.
	if raw {
		return
	}
	if wake != nil {
		select {
		case wake <- struct{}{}:
		default:
		}
		return
	}
	r.sendData(ctrlU)
	r.sendData('\r')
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
	if strings.ContainsAny(draft, "\r\n\t") || lineedit.ShouldCollapsePaste([]rune(draft)) {
		r.inject([]byte(bracketedPasteStart + draft + bracketedPasteEnd))
		return
	}
	r.inject([]byte(draft))
}

func (r *interruptReader) Read(buffer []byte) (int, error) {
	return r.read(buffer, nil)
}

// Wake only between keys. A resize must never split a UTF-8 character,
// an escape sequence or a bracketed paste.
func (r *interruptReader) read(buffer []byte, resize <-chan struct{}) (int, error) {
	if len(buffer) == 0 {
		return 0, nil
	}
	r.mu.Lock()
	var commands <-chan string
	var pause <-chan struct{}
	var injected <-chan byte = r.injected
	if r.raw {
		injected = r.rawWake
	}
	wake, done := r.panelWake, r.panelDone
	if wake != nil {
		injected = nil
	}
	if r.composer {
		commands = r.remote
		pause = r.pause
	}
	if r.report {
		pause = r.pause
	}
	r.mu.Unlock()
	var first byte
	var ok bool
	source := (<-chan byte)(r.data)
	select {
	case <-resize:
		return 0, nil
	case <-wake:
		return 0, errComposerPaused
	case <-done:
		return 0, context.Canceled
	case <-pause:
		return 0, errComposerPaused
	case line := <-commands:
		return 0, remoteCommand(line)
	case first, ok = <-r.data:
	case first, ok = <-injected:
		source = injected
	}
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

// Composer events are delivered out of band so neither a browser command
// nor an interaction wakeup can be interpreted as a local answer.
type remoteCommand string

func (remoteCommand) Error() string { return "browser command pending" }

var errComposerPaused = errors.New("composer paused")

func (r *interruptReader) readLoop() {
	defer func() {
		r.mu.Lock()
		if r.escapeTimer != nil {
			r.escapeTimer.Stop()
		}
		r.pending = nil
		r.mu.Unlock()
		r.closeData()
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
	plan := r.plan
	panel := r.panelWake != nil
	if panel {
		scroll = nil
		boundary = nil
		queue = nil
		todo = nil
		plan = nil
		if r.report {
			tab = nil
		}
	}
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
		if decoded, ok := lineedit.ParseEnhancedKey(input); ok {
			switch decoded.Kind {
			case lineedit.EnhancedIgnore:
				input = input[decoded.Consumed:]
				continue
			case lineedit.EnhancedEscape:
				r.data <- 29
				input = input[decoded.Consumed:]
				continue
			case lineedit.EnhancedBytes:
				// Replace the enhanced sequence with its canonical legacy bytes
				// so all downstream handlers (Ctrl+C, Alt+Q/T, tabs, paging,
				// line editing) treat both encodings identically.
				input = append(append([]byte(nil), decoded.Bytes...), input[decoded.Consumed:]...)
				continue
			}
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
		if len(input) >= len(altQueuePanel) && (string(input[:len(altQueuePanel)]) == altQueuePanel || string(input[:len(altQueuePanelUpper)]) == altQueuePanelUpper) {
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
		if plan != nil && len(input) >= len(altPlanPanel) && (string(input[:len(altPlanPanel)]) == altPlanPanel || string(input[:len(altPlanPanelUpper)]) == altPlanPanelUpper) && plan() {
			input = input[len(altPlanPanel):]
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
			if panel {
				for _, b := range []byte(pageUpSequence) {
					r.data <- b
				}
			} else if page != nil {
				page(1)
			}
			input = input[len(pageUpSequence):]
			continue
		}
		if len(input) >= len(pageDownSequence) && string(input[:len(pageDownSequence)]) == pageDownSequence {
			if panel {
				for _, b := range []byte(pageDownSequence) {
					r.data <- b
				}
			} else if page != nil {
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
		if csiLen := lineedit.CompleteCSILength(input); csiLen > 0 {
			for _, key := range input[:csiLen] {
				r.data <- key
			}
			input = input[csiLen:]
			continue
		}
		key := input[0]
		input = input[1:]
		if panel && key == ctrlC {
			r.data <- key
			continue
		}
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
	if len(prefix) < len(altPlanPanel) && altPlanPanel[:len(prefix)] == prefix {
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
	// Buffer any incomplete CSI sequence (including Kitty CSI-u, xterm
	// modifyOtherKeys CSI-27, and modified functional keys) so split reads
	// stay atomic until the terminating final byte arrives.
	if lineedit.IsIncompleteCSI(input) {
		return true
	}
	return false
}
