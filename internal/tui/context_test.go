package tui

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

type statusRunner struct{}

func (statusRunner) Run(context.Context, string) error   { return nil }
func (statusRunner) ToolNames() []string                 { return []string{"write", "read", "shell"} }
func (statusRunner) ToggleTool(string, bool)             {}
func (statusRunner) ToolEnabled(name string) bool        { return name != "shell" }
func (statusRunner) ContextRemaining() (int, bool, bool) { return 73, true, true }
func (statusRunner) RefreshContext(context.Context)      {}

func TestStartupHeaderOmitsToolSummary(t *testing.T) {
	var out bytes.Buffer
	u := &UI{runner: statusRunner{}, view: TerminalView{display: newHistoryWriter(&out), width: 80, statusActive: true}}
	u.termView().PrintHeader()
	got := out.String()
	if strings.Contains(got, "Tools enabled:") || strings.Contains(got, "Tools disabled:") {
		t.Fatal(got)
	}
	if !strings.Contains(got, "Tip: ") {
		t.Fatalf("header missing tip: %q", got)
	}
	if got := u.contextLabel(); got != "~73% left" {
		t.Fatal(got)
	}
}

func TestStartupWarningsRenderBelowTip(t *testing.T) {
	var out bytes.Buffer
	u := &UI{runner: statusRunner{}, view: TerminalView{display: newHistoryWriter(&out), width: 80, statusActive: true}}
	warning := "WARNING: saved Ollama thinking level is unavailable; using the model default"
	u.SetStartupWarnings([]string{warning})
	if _, err := u.runStartupSequence(); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, yellow+warning+reset) {
		t.Fatalf("startup output missing styled warning: %q", got)
	}
	if tip, notice := strings.Index(got, "Tip: "), strings.Index(got, warning); tip < 0 || notice < tip {
		t.Fatalf("warning should render below tip: %q", got)
	}
}

func TestContextStatusRemainsVisibleOnNarrowTerminals(t *testing.T) {
	for _, color := range []bool{false, true} {
		for _, unicode := range []bool{false, true} {
			// Narrow widths wrap to two left-aligned lines instead of
			// dropping CTX.
			bar := statusBar("ollama", "qwen", "/w", 50, unicode, color, "73% left", "I:1 O:2", "2/32")
			lines := strings.Split(bar, "\n")
			if len(lines) != 2 {
				t.Fatalf("bar=%q want two lines", bar)
			}
			for _, line := range lines {
				if visibleWidth(line) > 50 {
					t.Fatalf("bar=%q width=%d", bar, visibleWidth(line))
				}
				if strings.HasPrefix(line, " ") {
					t.Fatalf("bar line not left-aligned: %q", line)
				}
			}
			if !strings.Contains(bar, "73% left") {
				t.Fatalf("bar=%q missing ctx", bar)
			}
		}
	}
	// Extremely narrow with a long model name keeps the higher-priority
	// provider/model unit over CTX.
	narrow := statusBar("opencode-go", "a-very-long-model", "/workspace", 32, true, false, "73% left")
	if !strings.Contains(narrow, "OpenCode Go") || visibleWidth(narrow) > 32 {
		t.Fatalf("bar=%q width=%d", narrow, visibleWidth(narrow))
	}
}
