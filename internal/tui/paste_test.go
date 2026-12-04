package tui

import (
	"io"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"qcode/internal/lineedit"
)

func TestComposerPasteKeepsFullDraftAndCompactDisplay(t *testing.T) {
	for _, restore := range []bool{false, true} {
		t.Run(map[bool]string{false: "terminal-paste", true: "restored-draft"}[restore], func(t *testing.T) {
			u, frame := layoutFixture(t)
			input, writer := io.Pipe()
			t.Cleanup(func() { input.Close(); writer.Close() })
			u.inputController.input = newInterruptReader(input)
			u.inputController.input.start()
			u.inputController.terminal = lineedit.NewTerminal(readWriter{Reader: u.inputController.input, Writer: io.Discard}, inputPrompt)
			const payload = "first line\nsecond line\nthird line\n你好🙂\n"
			const prefix = "note "
			const want = prefix + payload
			rendered := make(chan string, 1)
			u.inputController.terminal.RenderInput = func(prompt, line string, pos int) {
				u.termView().RenderInput(prompt, line, pos)
				if line == want {
					u.view.mu.Lock()
					state := frame()
					if u.inputController.drafts["main"] != want || u.view.inputPosition != utf8.RuneCountInString(want) {
						state = "full draft was lost"
					}
					u.view.mu.Unlock()
					rendered <- state
				}
			}
			result := make(chan struct {
				line string
				err  error
			}, 1)
			go func() {
				line, err := u.inputController.ReadLine()
				result <- struct {
					line string
					err  error
				}{line, err}
			}()
			if restore {
				u.inputController.terminal.SetExpandedDraft(prefix)
				u.inputController.input.injectDraft(payload)
			} else if _, err := io.WriteString(writer, prefix+bracketedPasteStart+payload+bracketedPasteEnd); err != nil {
				t.Fatal(err)
			}
			select {
			case state := <-rendered:
				if !strings.Contains(state, "(Steer)> "+prefix) || !strings.Contains(state, "(hide ") || !strings.Contains(state, "first line") || strings.Contains(state, "second line") {
					t.Fatalf("paste frame=%q", state)
				}
			case got := <-result:
				t.Fatalf("paste submitted early: %q, %v", got.line, got.err)
			case <-time.After(time.Second):
				t.Fatal("paste was not rendered")
			}
			if strings.Contains(strings.Join(u.view.display.Lines(), "\n"), "first line") {
				t.Fatal("unsubmitted paste entered conversation history")
			}
			if _, err := io.WriteString(writer, "\r"); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-result:
				if got.err != nil || got.line != want {
					t.Fatalf("submitted paste=%q, %v", got.line, got.err)
				}
			case <-time.After(time.Second):
				t.Fatal("Enter did not submit the full paste")
			}
		})
	}
}

func TestComposerShortPasteStaysInline(t *testing.T) {
	u, frame := layoutFixture(t)
	input, writer := io.Pipe()
	t.Cleanup(func() { input.Close(); writer.Close() })
	u.inputController.input = newInterruptReader(input)
	u.inputController.input.start()
	u.inputController.terminal = lineedit.NewTerminal(readWriter{Reader: u.inputController.input, Writer: io.Discard}, inputPrompt)
	const payload = "alpha\nbeta"
	rendered := make(chan string, 1)
	u.inputController.terminal.RenderInput = func(prompt, line string, pos int) {
		u.termView().RenderInput(prompt, line, pos)
		if line == payload {
			u.view.mu.Lock()
			state := frame()
			u.view.mu.Unlock()
			rendered <- state
		}
	}
	result := make(chan struct {
		line string
		err  error
	}, 1)
	go func() {
		line, err := u.inputController.ReadLine()
		result <- struct {
			line string
			err  error
		}{line, err}
	}()
	if _, err := io.WriteString(writer, bracketedPasteStart+payload+bracketedPasteEnd); err != nil {
		t.Fatal(err)
	}
	select {
	case state := <-rendered:
		if !strings.Contains(state, "(Steer)> alpha") || !strings.Contains(state, "beta") || strings.Contains(state, "[paste") || strings.Contains(state, "(hide ") {
			t.Fatalf("short paste should stay literal, frame=%q", state)
		}
	case got := <-result:
		t.Fatalf("paste submitted early: %q, %v", got.line, got.err)
	case <-time.After(time.Second):
		t.Fatal("paste was not rendered")
	}
	if _, err := io.WriteString(writer, "\r"); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-result:
		if got.err != nil || got.line != payload {
			t.Fatalf("submitted paste=%q, %v", got.line, got.err)
		}
	case <-time.After(time.Second):
		t.Fatal("Enter did not submit the short paste")
	}
}
