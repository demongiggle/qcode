package tui

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"qcode/internal/redaction"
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
	if strings.Contains(got, "tip: ") {
		t.Fatalf("header should omit the busy tip: %q", got)
	}
	if got := u.contextLabel(); got != "~73% left" {
		t.Fatal(got)
	}
}

func TestStartupWarningsRenderInHeader(t *testing.T) {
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
	if strings.Contains(got, "tip: ") {
		t.Fatalf("startup output should omit the busy tip: %q", got)
	}
}

func TestPrintWarningQueuesBeforeStartupSanitizesAndPrintsLiveAfter(t *testing.T) {
	var out bytes.Buffer
	policy, err := redaction.New(redaction.Config{}, []string{"top-secret-token"})
	if err != nil {
		t.Fatal(err)
	}
	u := &UI{runner: statusRunner{}, view: TerminalView{display: newHistoryWriter(&out), width: 80, statusActive: true, redaction: policy}}
	u.PrintWarning("WARNING: pre-start top-secret-token \x1b[31mboom\x1b[0m")
	if out.Len() != 0 {
		t.Fatalf("warning printed before startup header: %q", out.String())
	}
	if _, err := u.runStartupSequence(); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if strings.Contains(got, "top-secret-token") {
		t.Fatalf("startup warning leaked secret: %q", got)
	}
	wantQueued := yellow + "WARNING: pre-start " + redaction.Marker + " <ESC>[31mboom<ESC>[0m" + reset
	if !strings.Contains(got, wantQueued) {
		t.Fatalf("startup output missing sanitized warning %q: %q", wantQueued, got)
	}
	if unshown := u.DrainUnshownStartupWarnings(); len(unshown) != 0 {
		t.Fatalf("expected no unshown warnings after startup, got %v", unshown)
	}
	beforeLive := out.Len()
	u.PrintWarning("WARNING: live refresh top-secret-token")
	live := out.String()[beforeLive:]
	wantLive := yellow + "WARNING: live refresh " + redaction.Marker + reset
	if !strings.Contains(live, wantLive) {
		t.Fatalf("live warning missing %q: %q", wantLive, live)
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
