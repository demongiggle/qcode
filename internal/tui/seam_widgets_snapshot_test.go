package tui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"qcode/internal/trace"
	"qcode/internal/transcript"
)

func TestSetupUISelectorsAndPromptsWithoutMocks(t *testing.T) {
	t.Run("SelectOptionNav accept, skip disabled, back, cancel", func(t *testing.T) {
		var out bytes.Buffer
		// Down arrow moves from "a" past disabled "b" to "c", then Enter accepts.
		ui := NewSetupUI(strings.NewReader("\x1b[B\r"), &out)
		got, res, err := ui.SelectOptionNav("provider", []string{"a", "b", "c"}, map[string]bool{"b": true}, "a", false)
		if err != nil || res != SetupAccepted || got != "c" {
			t.Fatalf("SelectOptionNav accept = (%q, %v, %v), want (c, SetupAccepted, nil)", got, res, err)
		}

		// Plain SelectOption wrapper returns accepted=true.
		out.Reset()
		ui = NewSetupUI(strings.NewReader("\r"), &out)
		got, ok, err := ui.SelectOption("provider", []string{"alpha", "beta"}, nil, "beta", false)
		if err != nil || !ok || got != "beta" {
			t.Fatalf("SelectOption = (%q, %t, %v), want (beta, true, nil)", got, ok, err)
		}

		// Esc returns SetupBack.
		out.Reset()
		ui = NewSetupUI(strings.NewReader("\x1b"), &out)
		_, res, err = ui.SelectOptionNav("provider", []string{"a", "b"}, nil, "a", false)
		if err != nil || res != SetupBack {
			t.Fatalf("SelectOptionNav Esc = (%v, %v), want SetupBack", res, err)
		}

		// Ctrl+C returns SetupCancelled.
		out.Reset()
		ui = NewSetupUI(strings.NewReader("\x03"), &out)
		_, res, err = ui.SelectOptionNav("provider", []string{"a", "b"}, nil, "a", false)
		if err != nil || res != SetupCancelled {
			t.Fatalf("SelectOptionNav Ctrl+C = (%v, %v), want SetupCancelled", res, err)
		}
	})

	t.Run("SelectModelNav filter and back", func(t *testing.T) {
		var out bytes.Buffer
		ui := NewSetupUI(strings.NewReader("pro\r"), &out)
		got, res, err := ui.SelectModelNav([]string{"flash-lite", "gemini-2.5-pro", "mini"}, "")
		if err != nil || res != SetupAccepted || got != "gemini-2.5-pro" {
			t.Fatalf("SelectModelNav filter = (%q, %v, %v)", got, res, err)
		}

		out.Reset()
		ui = NewSetupUI(strings.NewReader("\x1b"), &out)
		_, res, err = ui.SelectModelNav([]string{"m1", "m2"}, "m1")
		if err != nil || res != SetupBack {
			t.Fatalf("SelectModelNav Esc = (%v, %v), want SetupBack", res, err)
		}
	})

	t.Run("SelectThinkingNav and SelectThemeNav", func(t *testing.T) {
		var out bytes.Buffer
		ui := NewSetupUI(strings.NewReader("\x1b[B\r"), &out)
		got, res, err := ui.SelectThinkingNav([]string{"low", "medium", "high"}, "low")
		if err != nil || res != SetupAccepted || got != "medium" {
			t.Fatalf("SelectThinkingNav = (%q, %v, %v)", got, res, err)
		}

		out.Reset()
		ui = NewSetupUI(strings.NewReader("\r"), &out)
		themeID, res, err := ui.SelectThemeNav("default")
		if err != nil || res != SetupAccepted || themeID != "default" {
			t.Fatalf("SelectThemeNav accept = (%q, %v, %v)", themeID, res, err)
		}

		out.Reset()
		ui = NewSetupUI(strings.NewReader("\x1b"), &out)
		_, res, err = ui.SelectThemeNav("default")
		if err != nil || res != SetupBack {
			t.Fatalf("SelectThemeNav Esc = (%v, %v), want SetupBack", res, err)
		}
	})

	t.Run("PromptLineNav value, default fallback, and EOF cancel", func(t *testing.T) {
		var out bytes.Buffer
		ui := NewSetupUI(strings.NewReader("https://api.example.com/v1\n"), &out)
		val, res, err := ui.PromptLineNav("Base URL", "https://default", false)
		if err != nil || res != SetupAccepted || val != "https://api.example.com/v1" {
			t.Fatalf("PromptLineNav value = (%q, %v, %v)", val, res, err)
		}
		if !strings.Contains(out.String(), "[https://default]") {
			t.Fatalf("PromptLineNav output missing default hint: %q", out.String())
		}

		out.Reset()
		ui = NewSetupUI(strings.NewReader("\n"), &out)
		val, ok, err := ui.PromptLine("Base URL", "https://default", false)
		if err != nil || !ok || val != "https://default" {
			t.Fatalf("PromptLine default = (%q, %t, %v)", val, ok, err)
		}

		// Secret prompt must not print the default value in the label.
		out.Reset()
		ui = NewSetupUI(strings.NewReader("sk-secret\n"), &out)
		val, res, err = ui.PromptLineNav("API key", "old-secret", true)
		if err != nil || res != SetupAccepted || val != "sk-secret" {
			t.Fatalf("PromptLineNav secret = (%q, %v, %v)", val, res, err)
		}
		if strings.Contains(out.String(), "old-secret") {
			t.Fatalf("PromptLineNav leaked secret default in prompt output: %q", out.String())
		}

		// Empty EOF returns SetupCancelled.
		out.Reset()
		ui = NewSetupUI(strings.NewReader(""), &out)
		_, res, err = ui.PromptLineNav("API key", "", false)
		if err != nil || res != SetupCancelled {
			t.Fatalf("PromptLineNav EOF = (%v, %v), want SetupCancelled", res, err)
		}
	})
}

func TestConcurrentStreamingAndViewSnapshotsNoRace(t *testing.T) {
	u, _ := persistenceUI(t)
	u.view.fixedInput = true
	u.view.unicode = true
	d := u.views["main"].display
	w := u.views["main"].response
	w.SetUnicode(true)
	logger := trace.NewAnimated(d, false)
	logger.SetUnicode(true)

	done := make(chan struct{})
	var wg sync.WaitGroup

	// Concurrent snapshotPresentation() + JSON serialization reader.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
				snap := u.snapshotPresentation()
				if _, err := json.Marshal(snap); err != nil {
					t.Errorf("snapshotPresentation marshal failed: %v", err)
					return
				}
			}
		}
	}()

	// Concurrent RemotePresentation() reader.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
				pres := u.RemotePresentation()
				if pres.Active == "" || len(pres.Views) == 0 {
					t.Errorf("RemotePresentation returned empty view: %+v", pres)
					return
				}
			}
		}
	}()

	// Writer goroutine streaming activities, diffs, thinking, tables, and code fences.
	for i := 0; i < 12; i++ {
		act := logger.StartActivity(trace.Activity{
			Action:    "edit",
			Start:     fmt.Sprintf("Editing file%d.go", i),
			Completed: fmt.Sprintf("Edited file%d.go", i),
		})
		act.EndWithOutput(nil, "ok")
		w.WriteDiff(fmt.Sprintf("--- a/file%d.go\n+++ b/file%d.go\n-old%d\n+new%d", i, i, i, i))

		w.BeginResponse()
		w.BeginThinking()
		fmt.Fprintf(w, "thinking step %d\n", i)
		w.EndThinking()
		fmt.Fprintf(w, "Heading %d\n\n| ColA | ColB |\n| --- | --- |\n| val%d | ok |\n\n```go\nfmt.Println(%d)\n```\n", i, i, i)
		w.EndResponse()
		fmt.Fprintf(transcript.NewGroup(d), "summary line %d\n", i)
	}

	close(done)
	wg.Wait()

	// Final snapshot must preserve diffs, table-rendered transcript, and restore cleanly.
	finalSnap := u.snapshotPresentation()
	data, err := json.Marshal(finalSnap)
	if err != nil {
		t.Fatalf("final snapshotPresentation marshal: %v", err)
	}
	if len(w.StoredDiffs()) != 12 {
		t.Fatalf("stored diffs = %d, want 12", len(w.StoredDiffs()))
	}
	restored, _ := persistenceUI(t)
	restored.view.unicode = true
	restored.view.fixedInput = true
	if err := restored.RestorePresentation(data); err != nil {
		t.Fatalf("RestorePresentation failed: %v", err)
	}
	if got := len(restored.views["main"].response.StoredDiffs()); got != 12 {
		t.Fatalf("restored diffs = %d, want 12", got)
	}
	if got := renderExportTranscript(restored.views["main"].display.ExportSnapshot()); !strings.Contains(got, "summary line 11") {
		t.Fatalf("restored transcript missing final summary line: %q", got)
	}
}
