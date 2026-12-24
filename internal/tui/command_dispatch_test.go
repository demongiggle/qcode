package tui

import (
	"context"
	"strings"
	"testing"

	"qcode/internal/memo"
)

func TestSlashCommandRegistryKeepsHelpCompletionAndExecutionInSync(t *testing.T) {
	seen := make(map[string]bool)
	for i := range slashCommands {
		command := &slashCommands[i]
		if !strings.HasPrefix(command.name, "/") || command.name == "/" || seen[command.name] {
			t.Fatalf("invalid or duplicate slash command %q", command.name)
		}
		seen[command.name] = true
		usage := strings.Fields(command.usage)
		if len(usage) == 0 || usage[0] != command.name || command.description == "" || len(command.examples) == 0 {
			t.Errorf("incomplete help for %s", command.name)
		}
		for _, argument := range command.arguments {
			if argument.name == "" || argument.description == "" {
				t.Errorf("incomplete argument help for %s", command.name)
			}
		}
		canonical := command
		if command.aliasFor != "" {
			canonical = lookupSlashCommand(command.aliasFor)
			if command.run != nil || canonical == nil || canonical.aliasFor != "" {
				t.Fatalf("%s must share one canonical handler with %s", command.name, command.aliasFor)
			}
		}
		if canonical.run == nil {
			t.Errorf("missing handler for %s", command.name)
		}
		if help, ok := findSlashCommand(strings.ToUpper(command.name)); !ok || help.usage != command.usage {
			t.Errorf("help lookup lost %s", command.name)
		}
		matches := 0
		for _, suggestion := range slashSuggestions(command.name) {
			if !suggestion.subcommand && suggestion.name == command.name && suggestion.description == command.description {
				matches++
			}
		}
		if matches != 1 {
			t.Errorf("completion matches for %s = %d, want 1", command.name, matches)
		}
		for _, line := range append([]string{command.name}, command.examples...) {
			if inv := parseSlashCommand(line); inv.spec != canonical || inv.fields[0] != command.name {
				t.Errorf("%q does not dispatch to %s", line, canonical.name)
			}
		}
	}
}

func TestSlashCommandMatchingPreservesLiteralPrompts(t *testing.T) {
	for _, line := range []string{
		"/QUIT", "/quit extra", "/exit extra", "/clear extra", "/new extra",
		"/verbose extra", "/resume\tsession", "/resume\nsession", "/memo\ntext", "/unknown",
		"/sessions extra", "/SESSIONS",
	} {
		if command := parseSlashCommand(line); command.spec != nil {
			t.Errorf("%q should pass through to the agent", line)
		}
	}
	for line, want := range map[string]string{
		"/memo\ttext  with\nline break":      "text  with\nline break",
		"/bash  printf '[%s]' 'left  right'": "printf '[%s]' 'left  right'",
		"/resume \tsession":                  "session",
		"/history\textra":                    "extra",
	} {
		if command := parseSlashCommand(line); command.spec == nil || command.argument() != want {
			t.Errorf("%q should preserve argument %q, got %+v", line, want, command)
		}
	}
}

func TestSubmittedSlashCommandsPreserveDraftAndSkipTranscriptEcho(t *testing.T) {
	store := memo.New(t.TempDir(), nil)
	for _, test := range []struct {
		line, output string
		keepDraft    bool
		resetsPage   bool
		exit         bool
	}{
		{line: "  /memo\ttwo  spaces  ", output: "Memo saved (1 total).", keepDraft: true},
		{line: "/history\textra", output: "Usage: /history"},
		{line: "/resume one two", output: "Usage: /resume [session-id]"},
		{line: "/sessions", output: "Session management is unavailable."},
		{line: "/help", output: "/help", resetsPage: true},
		{line: "/quit", resetsPage: true, exit: true},
		{line: "/exit", resetsPage: true, exit: true},
	} {
		t.Run(test.line, func(t *testing.T) {
			u, display := newMemoTestUI(store, map[string]string{"main": "existing draft"})
			u.view.viewport.browsing = true
			if got := u.handleSubmittedLine(context.Background(), test.line); got != test.exit {
				t.Errorf("exit = %t, want %t", got, test.exit)
			}
			if draft := u.inputController.Draft("main"); (draft == "existing draft") != test.keepDraft {
				t.Errorf("draft = %q, want preserved = %t", draft, test.keepDraft)
			}
			output := strings.Join(display.Lines(), "\n")
			if !strings.Contains(output, test.output) || strings.Contains(output, "| /") || strings.Contains(output, "│ /") {
				t.Errorf("transcript = %q, want output %q and no slash-command echo", output, test.output)
			}
			if u.view.viewport.browsing == test.resetsPage {
				t.Errorf("browsing = %t after command, want page reset = %t", u.view.viewport.browsing, test.resetsPage)
			}
		})
	}
	memos, err := store.Snapshot(context.Background())
	if err != nil || len(memos) != 1 || memos[0].Text != "two  spaces" {
		t.Fatalf("saved memos = %+v, %v", memos, err)
	}
}

func TestRemoteCommandRestrictionsPreserveExistingForms(t *testing.T) {
	for _, line := range []string{"/exit", "/quit", "/provider", "/provider\topenai", "/remote off", "/remotely", "/sessions"} {
		if !remoteCommandRestricted(line) {
			t.Errorf("%q should be terminal-only", line)
		}
	}
	for _, line := range []string{"/exit extra", "/quit extra", "/PROVIDER", "/clear", "/history", "/resume 123", "/unknown", "literal prompt", "/sessions extra", "/SESSIONS"} {
		if remoteCommandRestricted(line) {
			t.Errorf("%q should be accepted by the browser command endpoint", line)
		}
	}
}

type submittedLineRecorder struct {
	statusRunner
	prompt string
}

func (r *submittedLineRecorder) Run(_ context.Context, prompt string) error {
	r.prompt = prompt
	return nil
}

func TestSubmittedSlashPromptKeepsOriginalText(t *testing.T) {
	runner := &submittedLineRecorder{}
	u := New(nil, nil, runner, "test", "model", ".")
	for _, line := range []string{"  /quit extra  ", "  /resume\tsession  ", " /unknown  two words  "} {
		if u.handleSubmittedLine(context.Background(), line) || runner.prompt != line {
			t.Fatalf("submitted %q, runner received %q", line, runner.prompt)
		}
	}
	// Lines that are not registered commands are literal agent prompts, so
	// they still appear in the transcript exactly as submitted.
	transcriptText := strings.Join(u.view.display.Lines(), "\n")
	for _, want := range []string{"/quit extra", "/unknown  two words"} {
		if !strings.Contains(transcriptText, want) {
			t.Fatalf("literal slash prompt %q missing from transcript %q", want, transcriptText)
		}
	}
}
