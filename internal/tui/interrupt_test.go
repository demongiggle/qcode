package tui

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

func TestInterruptReaderKeepsPasteShortcutsLiteral(t *testing.T) {
	for _, split := range []bool{false, true} {
		t.Run(fmt.Sprintf("split=%v", split), func(t *testing.T) {
			reader := newInterruptReader(nil)
			calls := 0
			reader.setCancel(func() { calls++ })
			reader.setPageHandler(func(int) { calls++ })
			reader.setTabHandler(func(int) { calls++ })
			reader.setQueueHandler(func() { calls++ })
			reader.setHistoryBoundaryHandler(func(bool) bool { calls++; return true })
			var payload strings.Builder
			payload.WriteString("first\r\nsecond\t\x03\x15\x1bq")
			payload.WriteString(pageUpSequence + pageDownSequence)
			for _, sequence := range tabKeySequences {
				payload.WriteString(sequence.value)
			}
			for _, sequence := range historyBoundarySequences {
				payload.WriteString(sequence.value)
			}
			input := bracketedPasteStart + payload.String() + bracketedPasteEnd + "\r"
			if split {
				for _, key := range []byte(input) {
					reader.route([]byte{key})
				}
			} else {
				reader.route([]byte(input))
			}
			if calls != 0 {
				t.Fatalf("clipboard triggered %d shortcuts", calls)
			}
			got := make([]byte, len(input))
			if _, err := io.ReadFull(reader, got); err != nil || string(got) != input {
				t.Fatalf("clipboard input=%q, error=%v; want %q", got, err, input)
			}
			reader.route([]byte(pageUpSequence + "\x03"))
			if calls != 2 {
				t.Fatalf("shortcuts after paste triggered %d callbacks, want 2", calls)
			}
		})
	}
}

func TestInterruptReaderCancelsActiveTask(t *testing.T) {
	input, writer := io.Pipe()
	reader := newInterruptReader(input)
	reader.start()
	ctx, cancel := context.WithCancel(context.Background())
	reader.setCancel(cancel)

	if _, err := writer.Write([]byte{ctrlC}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("Ctrl+C did not cancel active task")
	}
	_ = writer.Close()
}

func TestInterruptReaderKeepsApplicationOpenWhenIdle(t *testing.T) {
	input, writer := io.Pipe()
	reader := newInterruptReader(input)
	reader.start()

	if _, err := writer.Write([]byte{ctrlC}); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 2)
	if _, err := io.ReadFull(reader, buffer); err != nil {
		t.Fatal(err)
	}
	if buffer[0] != ctrlU || buffer[1] != '\r' {
		t.Fatalf("idle Ctrl+C routed as %v", buffer)
	}
	_ = writer.Close()
}

// InterruptLine can fire from the agent-event goroutine long after the
// source reached EOF and readLoop closed data; it must not panic.
func TestInterruptReaderInterruptLineAfterEOF(t *testing.T) {
	input, writer := io.Pipe()
	reader := newInterruptReader(input)
	reader.start()
	_ = writer.Close()
	for range reader.data {
	}
	reader.interruptLine()
	reader.interruptLine()
}

func TestInterruptReaderKeepsOtherInputDuringTask(t *testing.T) {
	reader := newInterruptReader(nil)
	reader.setCancel(func() {})
	reader.route([]byte("queued"))
	reader.setCancel(nil)
	reader.route([]byte("kept"))
	buffer := make([]byte, len("queuedkept"))
	if _, err := io.ReadFull(reader, buffer); err != nil {
		t.Fatal(err)
	}
	if string(buffer) != "queuedkept" {
		t.Fatalf("input = %q", buffer)
	}
}

func TestInterruptReaderDefersInjectedInputWhileRawSelectorIsActive(t *testing.T) {
	reader := newInterruptReader(nil)
	reader.setRaw(true)
	reader.inject([]byte("remote prompt\r"))
	reader.data <- 'k'

	buffer := make([]byte, 1)
	if _, err := io.ReadFull(reader, buffer); err != nil || string(buffer) != "k" {
		t.Fatalf("raw selector input = %q, %v", buffer, err)
	}
	reader.wakeRaw()
	if _, err := io.ReadFull(reader, buffer); err != nil || buffer[0] != 0 {
		t.Fatalf("raw selector wake = %q, %v", buffer, err)
	}

	reader.setRaw(false)
	buffer = make([]byte, len("remote prompt\r"))
	if _, err := io.ReadFull(reader, buffer); err != nil || string(buffer) != "remote prompt\r" {
		t.Fatalf("deferred injected input = %q, %v", buffer, err)
	}
}

func TestInterruptReaderRawInputBackpressureDoesNotBlockReads(t *testing.T) {
	reader := newInterruptReader(nil)
	reader.setRaw(true)
	routed := make(chan struct{})
	go func() {
		reader.route(make([]byte, cap(reader.data)+1))
		close(routed)
	}()
	// Wait until the producer fills the buffer and must wait for a reader.
	deadline := time.Now().Add(time.Second)
	for len(reader.data) < cap(reader.data) {
		if time.Now().After(deadline) {
			t.Fatal("raw input did not fill the buffer")
		}
		time.Sleep(time.Millisecond)
	}
	read := make(chan error, 1)
	go func() {
		var key [1]byte
		_, err := reader.Read(key[:])
		read <- err
	}()
	select {
	case err := <-read:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		// Release the blocked producer directly so the failed test leaves no
		// goroutines behind, even if Read is waiting for the producer's mutex.
		<-reader.data
		<-routed
		<-read
		t.Fatal("raw input holds the reader mutex while waiting for buffer space")
	}
	select {
	case <-routed:
	case <-time.After(time.Second):
		t.Fatal("reading did not release raw input backpressure")
	}
}

func TestInterruptReaderRoutesPageKeys(t *testing.T) {
	reader := newInterruptReader(nil)
	var directions []int
	reader.setPageHandler(func(direction int) {
		directions = append(directions, direction)
	})

	reader.route([]byte(pageUpSequence + pageDownSequence))
	if len(directions) != 2 || directions[0] != 1 || directions[1] != -1 {
		t.Fatalf("page directions = %v", directions)
	}
	select {
	case key := <-reader.data:
		t.Fatalf("page key leaked to line editor as %q", key)
	default:
	}
}

func TestInterruptReaderRoutesHistoryBoundariesDuringTask(t *testing.T) {
	for _, sequence := range historyBoundarySequences {
		for _, split := range []bool{false, true} {
			t.Run(fmt.Sprintf("%q/split=%v", sequence.value, split), func(t *testing.T) {
				reader := newInterruptReader(nil)
				calls := 0
				reader.setHistoryBoundaryHandler(func(beginning bool) bool {
					calls++
					if beginning != sequence.beginning {
						t.Fatalf("beginning = %v, want %v", beginning, sequence.beginning)
					}
					return true
				})
				cancelled := false
				reader.setCancel(func() { cancelled = true })
				input := []byte(sequence.value + "draft\x01\x05")
				if split {
					for _, key := range input {
						reader.route([]byte{key})
					}
				} else {
					reader.route(input)
				}
				if calls != 1 || cancelled {
					t.Fatalf("boundary calls = %d, cancelled = %v", calls, cancelled)
				}
				buffer := make([]byte, len("draft\x01\x05"))
				if _, err := io.ReadFull(reader, buffer); err != nil || string(buffer) != "draft\x01\x05" {
					t.Fatalf("editor input = %q, err = %v", buffer, err)
				}
				select {
				case key := <-reader.data:
					t.Fatalf("boundary key leaked to editor as %q", key)
				default:
				}
				reader.route([]byte{ctrlC})
				if !cancelled {
					t.Fatal("history navigation prevented cancellation")
				}
			})
		}
	}
}

func TestInterruptReaderForwardsHistoryBoundariesInRawMode(t *testing.T) {
	reader := newInterruptReader(nil)
	reader.setHistoryBoundaryHandler(func(bool) bool { t.Fatal("raw key navigated transcript"); return true })
	reader.setRaw(true)
	for _, sequence := range historyBoundarySequences {
		reader.route([]byte(sequence.value))
		buffer := make([]byte, len(sequence.value))
		if _, err := io.ReadFull(reader, buffer); err != nil || string(buffer) != sequence.value {
			t.Fatalf("raw input = %q, want %q, err = %v", buffer, sequence.value, err)
		}
	}
}

func TestInterruptReaderTogglesQueuePanelWithoutEatingTyping(t *testing.T) {
	reader := newInterruptReader(nil)
	called := 0
	reader.setQueueHandler(func() { called++ })
	for _, key := range []byte(altQueuePanel + "draft") {
		reader.route([]byte{key})
	}
	if called != 1 {
		t.Fatalf("queue toggled %d times", called)
	}
	buffer := make([]byte, len("draft"))
	if _, err := io.ReadFull(reader, buffer); err != nil || string(buffer) != "draft" {
		t.Fatalf("editor input = %q, %v", buffer, err)
	}
	reader.setRaw(true)
	reader.route([]byte(altQueuePanel))
	buffer = make([]byte, len(altQueuePanel))
	if _, err := io.ReadFull(reader, buffer); err != nil || string(buffer) != altQueuePanel || called != 1 {
		t.Fatalf("raw input = %q, toggles = %d, err = %v", buffer, called, err)
	}
}

func TestInterruptReaderTogglesTodoPanelWithoutEatingTyping(t *testing.T) {
	reader := newInterruptReader(nil)
	called := 0
	reader.setTodoHandler(func() { called++ })
	for _, key := range []byte(altTodoPanel + altTodoPanelUpper + "draft") {
		reader.route([]byte{key})
	}
	if called != 2 {
		t.Fatalf("todo toggled %d times, want 2", called)
	}
	buffer := make([]byte, len("draft"))
	if _, err := io.ReadFull(reader, buffer); err != nil || string(buffer) != "draft" {
		t.Fatalf("editor input = %q, %v", buffer, err)
	}
	reader.setRaw(true)
	reader.route([]byte(altTodoPanel))
	buffer = make([]byte, len(altTodoPanel))
	if _, err := io.ReadFull(reader, buffer); err != nil || string(buffer) != altTodoPanel || called != 2 {
		t.Fatalf("raw input = %q, toggles = %d, err = %v", buffer, called, err)
	}
}

func TestInterruptReaderPlanPanelConsumesAltP(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		split bool
	}{
		{"legacy-lower", altPlanPanel, false},
		{"legacy-upper", altPlanPanelUpper, false},
		{"legacy-lower-split", altPlanPanel, true},
		{"kitty-alt-p", "\x1b[112;3u", false},
		{"kitty-alt-shift-p", "\x1b[112;4u", false},
		{"kitty-alt-p-split", "\x1b[112;3u", true},
		{"xterm-alt-p", "\x1b[27;3;112~", false},
		{"xterm-alt-shift-p", "\x1b[27;4;80~", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := newInterruptReader(nil)
			called := 0
			reader.setPlanHandler(func() bool { called++; return true })
			input := tc.input + "draft"
			if tc.split {
				for _, key := range []byte(input) {
					reader.route([]byte{key})
				}
			} else {
				reader.route([]byte(input))
			}
			if called != 1 {
				t.Fatalf("plan handler called %d times, want 1", called)
			}
			buffer := make([]byte, len("draft"))
			if _, err := io.ReadFull(reader, buffer); err != nil || string(buffer) != "draft" {
				t.Fatalf("editor input = %q, %v; want draft only", buffer, err)
			}
			select {
			case key := <-reader.data:
				t.Fatalf("Alt+P leaked to editor as %q", key)
			default:
			}
		})
	}
}

func TestInterruptReaderPlanPanelForwardsWhenHandlerDeclines(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler func() bool
	}{
		{"handler-false", func() bool { return false }},
		{"handler-nil", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := newInterruptReader(nil)
			if tc.handler != nil {
				reader.setPlanHandler(tc.handler)
			}
			reader.route([]byte(altPlanPanel + altPlanPanelUpper + "draft"))
			want := altPlanPanel + altPlanPanelUpper + "draft"
			buffer := make([]byte, len(want))
			if _, err := io.ReadFull(reader, buffer); err != nil || string(buffer) != want {
				t.Fatalf("forwarded input = %q, want %q, err = %v", buffer, want, err)
			}
		})
	}
}

func TestInterruptReaderPlanPanelSkippedWhilePanelActive(t *testing.T) {
	reader := newInterruptReader(nil)
	called := 0
	reader.setPlanHandler(func() bool { called++; return true })
	reader.panelWake = make(chan struct{}, 1)
	reader.route([]byte(altPlanPanel + "x"))
	if called != 0 {
		t.Fatalf("plan handler called %d times while panel active, want 0", called)
	}
	want := altPlanPanel + "x"
	buffer := make([]byte, len(want))
	if _, err := io.ReadFull(reader, buffer); err != nil || string(buffer) != want {
		t.Fatalf("panel input = %q, want %q, err = %v", buffer, want, err)
	}
	reader.panelWake = nil
	reader.setRaw(true)
	reader.route([]byte(altPlanPanel))
	buffer = make([]byte, len(altPlanPanel))
	if _, err := io.ReadFull(reader, buffer); err != nil || string(buffer) != altPlanPanel || called != 0 {
		t.Fatalf("raw input = %q, calls = %d, err = %v", buffer, called, err)
	}
}

func TestInterruptReaderRoutesTabKeysAndTypingDuringTask(t *testing.T) {
	reader := newInterruptReader(nil)
	var directions []int
	reader.setTabHandler(func(direction int) { directions = append(directions, direction) })
	cancelled := false
	reader.setCancel(func() { cancelled = true })

	reader.route([]byte(ctrlPageUpSequence + ctrlPageDownSequence + rxvtCtrlPageUp + rxvtCtrlPageDown + altPreviousTab + altNextTab + "queued"))
	want := []int{-1, 1, -1, 1, -1, 1}
	if len(directions) != len(want) {
		t.Fatalf("tab directions = %v", directions)
	}
	for index := range want {
		if directions[index] != want[index] {
			t.Fatalf("tab directions = %v", directions)
		}
	}
	if cancelled {
		t.Fatal("tab navigation cancelled the task")
	}
	buffer := make([]byte, len("queued"))
	if _, err := io.ReadFull(reader, buffer); err != nil || string(buffer) != "queued" {
		t.Fatalf("queued input = %q, %v", buffer, err)
	}
}

func TestInterruptReaderPagesDuringTaskAndKeepsTyping(t *testing.T) {
	reader := newInterruptReader(nil)
	var directions []int
	reader.setPageHandler(func(d int) { directions = append(directions, d) })
	cancelled := false
	reader.setCancel(func() { cancelled = true })
	for _, key := range []byte(pageUpSequence + pageDownSequence + "queued") {
		reader.route([]byte{key})
	}
	if len(directions) != 2 || directions[0] != 1 || directions[1] != -1 || cancelled {
		t.Fatalf("directions=%v cancelled=%v", directions, cancelled)
	}
	buffer := make([]byte, len("queued"))
	if _, err := io.ReadFull(reader, buffer); err != nil || string(buffer) != "queued" {
		t.Fatalf("queued input = %q, %v", buffer, err)
	}
	reader.route([]byte{ctrlC})
	if !cancelled {
		t.Fatal("paging prevented cancellation")
	}
}

func TestInterruptReaderRecognizesSplitTabSequences(t *testing.T) {
	for _, sequence := range tabKeySequences {
		t.Run(sequence.value, func(t *testing.T) {
			reader := newInterruptReader(nil)
			var direction int
			reader.setTabHandler(func(value int) { direction = value })

			for index := range sequence.value {
				reader.route([]byte(sequence.value[index : index+1]))
			}
			if direction != sequence.direction {
				t.Fatalf("direction = %d, want %d", direction, sequence.direction)
			}
		})
	}
}

func TestInterruptReaderRecognizesSplitPageSequence(t *testing.T) {
	reader := newInterruptReader(nil)
	called := 0
	reader.setPageHandler(func(direction int) {
		if direction != 1 {
			t.Fatalf("direction = %d", direction)
		}
		called++
	})

	reader.route([]byte("\x1b["))
	reader.route([]byte("5~"))
	if called != 1 {
		t.Fatalf("page handler called %d times", called)
	}
}

func TestInterruptReaderForwardsOtherEscapeSequences(t *testing.T) {
	reader := newInterruptReader(nil)
	reader.route([]byte("\x1b[A"))
	buffer := make([]byte, 3)
	if _, err := io.ReadFull(reader, buffer); err != nil {
		t.Fatal(err)
	}
	if string(buffer) != "\x1b[A" {
		t.Fatalf("input = %q", buffer)
	}
}

func TestInterruptReaderRawModeForwardsControlAndPageKeys(t *testing.T) {
	reader := newInterruptReader(nil)
	called := false
	reader.setPageHandler(func(int) { called = true })
	reader.setTabHandler(func(int) { called = true })
	reader.setRaw(true)
	reader.route([]byte{ctrlC})
	reader.route([]byte(pageUpSequence))
	reader.route([]byte(altNextTab))

	buffer := make([]byte, 1+len(pageUpSequence)+len(altNextTab))
	if _, err := io.ReadFull(reader, buffer); err != nil {
		t.Fatal(err)
	}
	if buffer[0] != ctrlC || string(buffer[1:]) != pageUpSequence+altNextTab || called {
		t.Fatalf("raw input = %q, page called = %v", buffer, called)
	}
}

func TestSelectorKeyRecognizesStandaloneEscapeFromInterruptReader(t *testing.T) {
	reader := newInterruptReader(nil)
	reader.setRaw(true)
	reader.route([]byte{27})
	started := time.Now()

	key, err := readSelectorKey(reader)
	if err != nil || key != "\x1b" {
		t.Fatalf("key = %q, err = %v", key, err)
	}
	if elapsed := time.Since(started); elapsed > 250*time.Millisecond {
		t.Fatalf("standalone Escape took %s", elapsed)
	}
}

func TestSelectorKeyKeepsTerminalEscapeSequencesTogether(t *testing.T) {
	for _, want := range []string{arrowDownSequence, selectorPageDown} {
		reader := newInterruptReader(nil)
		reader.setRaw(true)
		reader.route([]byte(want))
		key, err := readSelectorKey(reader)
		if err != nil || key != want {
			t.Fatalf("key = %q, want %q, err = %v", key, want, err)
		}
	}
}

func TestInterruptReaderForwardsHistoryBoundariesWhileEditing(t *testing.T) {
	for _, sequence := range historyBoundarySequences {
		for _, split := range []bool{false, true} {
			t.Run(fmt.Sprintf("%q/split=%v", sequence.value, split), func(t *testing.T) {
				reader := newInterruptReader(nil)
				calls := 0
				reader.setHistoryBoundaryHandler(func(bool) bool { calls++; return false })
				input := []byte(sequence.value + "draft")
				if split {
					for _, key := range input {
						reader.route([]byte{key})
					}
				} else {
					reader.route(input)
				}
				buffer := make([]byte, len(input))
				if _, err := io.ReadFull(reader, buffer); err != nil || string(buffer) != string(input) || calls != 1 {
					t.Fatalf("editor input = %q, calls = %d, err = %v", buffer, calls, err)
				}
			})
		}
	}
}

func TestInterruptReaderHandlesEnhancedCtrlC(t *testing.T) {
	sequences := []struct {
		name string
		seq  string
	}{
		{name: "kitty-csi-u", seq: "\x1b[99;5u"},
		{name: "kitty-numlock", seq: "\x1b[99;133u"},
		{name: "kitty-capslock", seq: "\x1b[99;69u"},
		{name: "kitty-event-press", seq: "\x1b[99;5:1u"},
		{name: "kitty-base-layout", seq: "\x1b[1089::99;5u"},
		{name: "xterm-modify-other-keys", seq: "\x1b[27;5;99~"},
		{name: "xterm-capslock-upper", seq: "\x1b[27;5;67~"},
	}
	for _, tc := range sequences {
		for _, split := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/split=%v", tc.name, split), func(t *testing.T) {
				// Active task: cancels without forwarding bytes.
				reader := newInterruptReader(nil)
				cancelled := false
				reader.setCancel(func() { cancelled = true })
				if split {
					for _, b := range []byte(tc.seq) {
						reader.route([]byte{b})
					}
				} else {
					reader.route([]byte(tc.seq))
				}
				if !cancelled {
					t.Fatalf("%s did not cancel active task", tc.name)
				}
				select {
				case leaked := <-reader.data:
					t.Fatalf("%s leaked byte %q to editor", tc.name, leaked)
				default:
				}

				// Idle: clears draft (Ctrl+U + CR) without exiting.
				idle := newInterruptReader(nil)
				if split {
					for _, b := range []byte(tc.seq) {
						idle.route([]byte{b})
					}
				} else {
					idle.route([]byte(tc.seq))
				}
				got := make([]byte, 2)
				if _, err := io.ReadFull(idle, got); err != nil {
					t.Fatal(err)
				}
				if got[0] != ctrlU || got[1] != '\r' {
					t.Fatalf("idle %s routed as %v, want [%d %d]", tc.name, got, ctrlU, '\r')
				}
			})
		}
	}

	// Key release must never trigger cancel or clear.
	reader := newInterruptReader(nil)
	cancelled := false
	reader.setCancel(func() { cancelled = true })
	reader.route([]byte("\x1b[99;5:3u"))
	if cancelled {
		t.Fatal("Ctrl+C key release cancelled active task")
	}
	select {
	case leaked := <-reader.data:
		t.Fatalf("release event leaked %q", leaked)
	default:
	}
}

func TestInterruptReaderHandlesEnhancedShortcutsAndEscape(t *testing.T) {
	for _, split := range []bool{false, true} {
		t.Run(fmt.Sprintf("split=%v", split), func(t *testing.T) {
			reader := newInterruptReader(nil)
			var queueCalls, todoCalls int
			var tabDirs, pageDirs, scrollDirs []int
			var boundaryArgs []bool
			reader.setQueueHandler(func() { queueCalls++ })
			reader.setTodoHandler(func() { todoCalls++ })
			reader.setTabHandler(func(d int) { tabDirs = append(tabDirs, d) })
			reader.setPageHandler(func(d int) { pageDirs = append(pageDirs, d) })
			reader.setScrollHandler(func(d int) bool { scrollDirs = append(scrollDirs, d); return true })
			reader.setHistoryBoundaryHandler(func(b bool) bool { boundaryArgs = append(boundaryArgs, b); return true })

			stream := strings.Join([]string{
				"\x1b[113;3u",    // Kitty Alt+q
				"\x1b[113;4u",    // Kitty Alt+Shift+Q
				"\x1b[27;3;113~", // xterm Alt+q
				"\x1b[116;3u",    // Kitty Alt+t
				"\x1b[27;4;84~",  // xterm Alt+T
				"\x1b[44;3u",     // Kitty Alt+,
				"\x1b[46;3u",     // Kitty Alt+.
				"\x1b[27;3;44~",  // xterm Alt+,
				"\x1b[27;3;46~",  // xterm Alt+.
				"\x1b[5;133~",    // Kitty Ctrl+PgUp with NumLock
				"\x1b[6;133~",    // Kitty Ctrl+PgDn with NumLock
				"\x1b[5;129~",    // Kitty PgUp with NumLock
				"\x1b[6;129~",    // Kitty PgDn with NumLock
				"\x1b[1;129A",    // Kitty Up with NumLock
				"\x1b[1;129B",    // Kitty Down with NumLock
				"\x1b[1;129H",    // Kitty Home with NumLock
				"\x1b[1;129F",    // Kitty End with NumLock
				"\x1b[27u",       // Kitty Esc -> 29 immediately
				"\x1b[111;5u",    // Kitty Ctrl+O -> \x0f
				"\x1b[27;5;111~", // xterm Ctrl+O -> \x0f
				"\x1b[13;2u",     // Kitty Shift+Enter -> \n
				"\x1b[27;5;13~",  // xterm Ctrl+Enter -> \n
				"\x1b[13;129u",   // Kitty plain Enter with NumLock -> \r
			}, "")
			if split {
				for _, b := range []byte(stream) {
					reader.route([]byte{b})
				}
			} else {
				reader.route([]byte(stream))
			}

			if queueCalls != 3 {
				t.Fatalf("queueCalls = %d, want 3", queueCalls)
			}
			if todoCalls != 2 {
				t.Fatalf("todoCalls = %d, want 2", todoCalls)
			}
			if fmt.Sprint(tabDirs) != "[-1 1 -1 1 -1 1]" {
				t.Fatalf("tabDirs = %v, want [-1 1 -1 1 -1 1]", tabDirs)
			}
			if fmt.Sprint(pageDirs) != "[1 -1]" {
				t.Fatalf("pageDirs = %v, want [1 -1]", pageDirs)
			}
			if fmt.Sprint(scrollDirs) != "[1 -1]" {
				t.Fatalf("scrollDirs = %v, want [1 -1]", scrollDirs)
			}
			if fmt.Sprint(boundaryArgs) != "[true false]" {
				t.Fatalf("boundaryArgs = %v, want [true false]", boundaryArgs)
			}
			wantEditor := []byte{29, 0x0f, 0x0f, '\n', '\n', '\r'}
			got := make([]byte, len(wantEditor))
			if _, err := io.ReadFull(reader, got); err != nil {
				t.Fatal(err)
			}
			if string(got) != string(wantEditor) {
				t.Fatalf("editor bytes = %q, want %q", got, wantEditor)
			}
		})
	}
}

func TestInterruptReaderKeepsEnhancedSequencesLiteralInsidePaste(t *testing.T) {
	reader := newInterruptReader(nil)
	cancelled := false
	reader.setCancel(func() { cancelled = true })
	input := bracketedPasteStart + "\x1b[99;5u\x1b[27;5;99~" + bracketedPasteEnd
	for _, b := range []byte(input) {
		reader.route([]byte{b})
	}
	if cancelled {
		t.Fatal("enhanced Ctrl+C inside bracketed paste triggered cancel")
	}
	got := make([]byte, len(input))
	if _, err := io.ReadFull(reader, got); err != nil || string(got) != input {
		t.Fatalf("paste = %q, err = %v; want %q", got, err, input)
	}
}

func TestSelectorKeyDecodesEnhancedKeyboardSequences(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "kitty-ctrl-c", raw: "\x1b[99;5u", want: "\x03"},
		{name: "kitty-ctrl-c-numlock", raw: "\x1b[99;133u", want: "\x03"},
		{name: "xterm-ctrl-c", raw: "\x1b[27;5;99~", want: "\x03"},
		{name: "kitty-escape", raw: "\x1b[27u", want: "\x1b"},
		{name: "kitty-escape-numlock", raw: "\x1b[27;129u", want: "\x1b"},
		{name: "xterm-escape", raw: "\x1b[27;1;27~", want: "\x1b"},
		{name: "kitty-ctrl-u", raw: "\x1b[117;5u", want: "\x15"},
		{name: "xterm-ctrl-u", raw: "\x1b[27;5;117~", want: "\x15"},
		{name: "kitty-ctrl-d", raw: "\x1b[100;5u", want: "\x04"},
		{name: "kitty-ctrl-x", raw: "\x1b[120;5u", want: "\x18"},
		{name: "kitty-shift-space", raw: "\x1b[32;2u", want: " "},
		{name: "xterm-shift-backspace", raw: "\x1b[27;2;127~", want: "\x7f"},
		{name: "kitty-kp-enter", raw: "\x1b[57414u", want: "\r"},
		{name: "kitty-arrow-numlock", raw: "\x1b[1;129B", want: "\x1b[B"},
		{name: "kitty-pgdn-numlock", raw: "\x1b[6;129~", want: "\x1b[6~"},
		{name: "skip-release-then-escape", raw: "\x1b[99;5:3u\x1b[27u", want: "\x1b"},
	}

	for _, tc := range cases {
		t.Run("interruptReader/"+tc.name, func(t *testing.T) {
			reader := newInterruptReader(nil)
			reader.setRaw(true)
			reader.route([]byte(tc.raw))
			got, err := readSelectorKey(reader)
			if err != nil || got != tc.want {
				t.Fatalf("readSelectorKey(%q) = %q, %v; want %q", tc.raw, got, err, tc.want)
			}
		})
		t.Run("plainReader/"+tc.name, func(t *testing.T) {
			got, err := readSelectorKey(strings.NewReader(tc.raw))
			if err != nil || got != tc.want {
				t.Fatalf("readSelectorKey(%q) = %q, %v; want %q", tc.raw, got, err, tc.want)
			}
		})
	}
}
