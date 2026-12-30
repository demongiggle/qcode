package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

	"qcode/internal/config"
	"qcode/internal/llm"
	"qcode/internal/session"
)

// Run the real CLI in a child so raw mode, signal handling, and provider
// registration are private to this terminal. No provider traffic leaves it.
func TestInteractiveCLIChild(t *testing.T) {
	if os.Getenv("QCODE_TEST_INTERACTIVE_CHILD") != "1" {
		t.Skip("PTY child process")
	}
	llm.Register("ollama", func(llm.Config) (llm.Provider, error) { return terminalProvider{}, nil })
	if err := run(flag.Args(), os.Stdin, os.Stdout, os.Stderr); err != nil {
		t.Fatal(err)
	}
}

type terminalProvider struct{}

func (terminalProvider) Name() string { return "ollama" }
func (terminalProvider) Models(context.Context) ([]string, error) {
	return []string{"first", "second"}, nil
}
func (terminalProvider) Complete(_ context.Context, r llm.Request, stream llm.StreamCallback) (llm.Response, error) {
	for i := len(r.Messages) - 1; i >= 0; i-- {
		if r.Messages[i].Role == "user" {
			if r.Messages[i].Content == "check activity view" {
				stream(llm.StreamEvent{Kind: llm.StreamThinking, Text: "Earlier thinking from the test provider.\n"})
			}
			text := fmt.Sprintf("accepted %q", r.Messages[i].Content)
			stream(llm.StreamEvent{Kind: llm.StreamOutput, Text: text})
			return llm.Response{Message: llm.Message{Role: "assistant", Content: text}}, nil
		}
	}
	return llm.Response{}, fmt.Errorf("missing user prompt")
}

type cliTerminal struct {
	t       *testing.T
	master  *os.File
	cmd     *exec.Cmd
	chunks  chan string
	pending string
	seen    string
}

func startTerminal(t *testing.T, home, root, ready string, args ...string) *cliTerminal {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestInteractiveCLIChild$", "--"}, args...)...)
	cmd.Dir = root
	cmd.Env = []string{
		"HOME=" + home, "XDG_STATE_HOME=" + filepath.Join(home, "state"), "PATH=" + os.Getenv("PATH"),
		"TERM=xterm-256color", "LC_ALL=C.UTF-8", "NO_COLOR=1", "QCODE_TEST_INTERACTIVE_CHILD=1",
	}
	master, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 80, Cols: 150})
	if err != nil {
		t.Fatal(err)
	}
	term := &cliTerminal{t: t, cmd: cmd, master: master, chunks: make(chan string, 32)}
	stop := make(chan struct{})
	go func() {
		defer close(term.chunks)
		buf := make([]byte, 8192)
		for {
			n, err := master.Read(buf)
			if n > 0 {
				select {
				case term.chunks <- string(buf[:n]):
				case <-stop:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		master.Close()
		if cmd.ProcessState == nil {
			cancel()
			cmd.Wait()
		}
	})
	term.expect(ready)
	return term
}

func (c *cliTerminal) send(keys string) {
	c.t.Helper()
	if _, err := c.master.WriteString(keys); err != nil {
		c.t.Fatal(err)
	}
}
func (c *cliTerminal) expect(want string) {
	c.t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		if i := strings.Index(c.pending, want); i >= 0 {
			c.pending = c.pending[i+len(want):]
			return
		}
		select {
		case s, ok := <-c.chunks:
			if ok {
				c.pending += s
				c.seen += s
				continue
			}
		case <-timer.C:
		}
		tail := c.pending[max(0, len(c.pending)-1800):]
		c.t.Fatalf("waiting for %q, terminal ended or timed out; output tail %q", want, tail)
	}
}

func (c *cliTerminal) quit(command string) {
	c.t.Helper()
	c.send(command + "\r")
	c.expect("Session saved!")
	if err := c.cmd.Wait(); err != nil {
		c.t.Fatal(err)
	}
}

func (c *cliTerminal) checkPreferences(runs int) {
	c.t.Helper()
	c.send("/theme\r")
	c.expect("> Dracula")
	c.send("\x03")
	c.expect("Theme selection cancelled.")
	c.send("/autoreview runs\r")
	c.expect(fmt.Sprintf("Autoreview runs: %d (max", runs))
	c.send("q")
	c.expect("Ask anything...")
}

func TestInteractiveDispatchAndSessionPreferences(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	dir := filepath.Join(home, ".local", "etc", "qcode")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(configPath, []byte("provider = \"ollama\"\nautoreview_runs = 4\ntheme = \"dracula\"\n[providers.ollama]\nmodel = \"first\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	first := startTerminal(t, home, root, "Ask anything...")
	first.send("check activity view\r")
	first.expect("Completed in")
	first.send("pending draft\x0f")
	first.expect("Earlier thinking from the test provider.")
	first.send("\x0f\r")
	first.expect(`accepted "pending draft"`)
	first.expect("Completed in")
	first.checkPreferences(4)
	first.send("/bash printf '[%s]' 'left  right'\r")
	first.expect("[left  right]")
	first.send("/model\r")
	first.expect("Select model")
	first.send("\r")
	first.expect("✓ Model: first")
	first.send("/model second\r")
	// The row diff preserves the unchanged checkmark and Model prefix.
	first.expect("Waiting for models...")
	first.expect("second")
	first.expect("● Completed")
	first.send("/quit extra\r")
	first.expect(`accepted "/quit extra"`)
	first.expect("Completed in")
	first.send(" /unknown   literal  \r")
	first.expect(`accepted " /unknown   literal  "`)
	first.send("/memo saved once\r")
	first.expect("Memo saved (1 total).")
	first.send("/history extra\r")
	first.expect("Usage: /history")
	first.send("/resume too many\r")
	first.expect("resume [session-id]")
	// Persist a different limit. The restored transcript cannot satisfy a query
	// for the new value by replaying the first session's status message.
	first.send("/autoreview runs 7\r")
	first.expect("at most 7 review(s)")
	first.quit("/quit")

	store, err := session.Open(filepath.Join(home, "state", "qcode", "sessions"), root)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := store.List()
	if err != nil || len(entries) != 1 {
		t.Fatalf("saved sessions = %v, %v", entries, err)
	}
	snap, err := store.Load(entries[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var display struct {
		Views []struct {
			History struct{ Lines, Archive []string }
		}
	}
	if err := json.Unmarshal(snap.Attachment.Data, &display); err != nil {
		t.Fatal(err)
	}
	if len(display.Views) != 1 {
		t.Fatalf("saved %d views", len(display.Views))
	}
	history := strings.Join(append(display.Views[0].History.Archive, display.Views[0].History.Lines...), "\n")
	for _, literal := range []string{"Autoreview runs: 4", "Model: first", "Model: second", "at most 7 review(s)", "/memo saved once", "/history extra", "/resume too many"} {
		if strings.Contains(history, literal) {
			t.Errorf("unexpected %q was written to conversation history", literal)
		}
	}
	if !strings.Contains(history, "Memo saved (1 total).") {
		t.Fatal("saved transcript missing memo confirmation")
	}
	// Exercise the legacy file format through the real terminal resume path.
	legacy := struct {
		session.Snapshot
		Presentation json.RawMessage
	}{Snapshot: snap, Presentation: snap.Attachment.Data}
	legacy.Attachment = nil
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(home, "state", "qcode", "sessions", "*", snap.ID+".json"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("find saved session: %v, %v", paths, err)
	}
	if err := os.WriteFile(paths[0], data, 0600); err != nil {
		t.Fatal(err)
	}
	resumed := startTerminal(t, home, root, "Ask anything...")
	resumed.send("/resume " + entries[0].ID + "\r")
	resumed.expect(`accepted "/quit extra"`)
	resumed.checkPreferences(7)
	resumed.send("/resume\r")
	resumed.expect("Ctrl+D: delete all")
	resumed.send("\x04")
	resumed.expect("Delete all sessions")
	resumed.send("\x1b[B\r")
	resumed.send("fresh conversation\r")
	resumed.expect(`accepted "fresh conversation"`)
	resumed.checkPreferences(7)
	resumed.quit("/exit")
	entries, err = store.List()
	if err != nil || len(entries) != 1 || entries[0].ID == snap.ID {
		t.Fatalf("expected a replacement session after confirmed deletion, got %v, %v", entries, err)
	}

	// Launch the global picker outside the saved workspace to exercise its
	// separate UI constructor and terminal reader handoff. Use a limit that
	// the picker preview and restored transcript cannot have echoed.
	if err := config.NewRuntimePreferenceWriterForPath(configPath).PersistAutoreviewRuns(5); err != nil {
		t.Fatal(err)
	}
	selected := startTerminal(t, home, t.TempDir(), "Enter: resume", "sessions")
	selected.send("\r")
	selected.expect(`accepted "fresh conversation"`)
	selected.checkPreferences(5)
	selected.quit("/quit")

	// Exercise the in-app /sessions cross-workspace switch: seed a saved
	// session in workspace B, then switch to it from workspace A without
	// leaving the process. The switch must save A, rebuild the UI in B,
	// and suppress the exit banner until the final quit.
	rootB := filepath.Join(t.TempDir(), "workspace-b-proj")
	if err := os.MkdirAll(rootB, 0755); err != nil {
		t.Fatal(err)
	}
	rootA := t.TempDir()
	seeded := startTerminal(t, home, rootB, "Ask anything...")
	seeded.send("prompt from workspace b\r")
	seeded.expect(`accepted "prompt from workspace b"`)
	seeded.expect("Completed in")
	seeded.quit("/quit")

	started := startTerminal(t, home, rootA, "Ask anything...")
	started.send("prompt from workspace a\r")
	started.expect(`accepted "prompt from workspace a"`)
	started.expect("Completed in")
	started.send("/sessions\r")
	started.expect("Marked:")
	switchMarker := len(started.seen)
	started.send("workspace-b-proj\r")
	started.expect(`accepted "prompt from workspace b"`)
	if strings.Contains(started.seen[switchMarker:], "Session saved!") {
		t.Fatalf("exit banner printed before the cross-workspace switch completed")
	}
	started.send("/bash pwd\r")
	started.expect("workspace-b-proj")
	started.send("another prompt in b\r")
	started.expect(`accepted "another prompt in b"`)
	started.expect("Completed in")
	started.quit("/quit")

	storeA, err := session.Open(filepath.Join(home, "state", "qcode", "sessions"), rootA)
	if err != nil {
		t.Fatal(err)
	}
	entriesA, err := storeA.List()
	if err != nil {
		t.Fatal(err)
	}
	foundA := false
	for _, entry := range entriesA {
		if strings.Contains(entry.Preview, "prompt from workspace a") {
			foundA = true
		}
	}
	if !foundA {
		t.Fatalf("workspace A session was not saved across the switch: %+v", entriesA)
	}
}

func TestInteractiveStartupWarningsRenderAfterRedraw(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	dir := filepath.Join(home, ".local", "etc", "qcode")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := "provider = \"ollama\"\n[providers.ollama]\nmodel = \"first\"\n[skills]\nselected = [\"missing-skill\"]\n[mcp_servers.broken]\ncommand = \"/nonexistent-qcode-mcp-server\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	term := startTerminal(t, home, root, "note: --verbose only affects one-shot mode; the interactive UI ignores it", "--verbose")
	clearIdx := strings.Index(term.seen, "\x1b[2J\x1b[H")
	if clearIdx < 0 {
		t.Fatalf("expected initial TUI screen clear in output: %q", term.seen)
	}
	beforeClear := term.seen[:clearIdx]
	afterClear := term.seen[clearIdx:]
	for _, want := range []string{
		"WARNING: configured skill selection not found, skipping: missing-skill",
		`WARNING: MCP server "broken":`,
		"note: --verbose only affects one-shot mode; the interactive UI ignores it",
	} {
		if strings.Contains(beforeClear, want) {
			t.Fatalf("warning %q was printed before TUI screen clear where redraw would erase it", want)
		}
		if !strings.Contains(afterClear, want) {
			t.Fatalf("warning %q missing inside TUI after screen clear; afterClear=%q", want, afterClear)
		}
	}
	term.send("/quit\r")
	term.expect("No new conversation to save.")
	if err := term.cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestInteractiveMemoBrowser(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	dir := filepath.Join(home, ".local", "etc", "qcode")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("provider = \"ollama\"\n[providers.ollama]\nmodel = \"first\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	term := startTerminal(t, home, root, "Ask anything...")
	term.send("/memo\r")
	term.expect("No memos yet")
	term.send("a")
	term.expect("New memo")
	term.send("\x1b[200~登入\tfirst\r\nsecond\x1b[201~")
	term.expect("登入    first")
	if err := pty.Setsize(term.master, &pty.Winsize{Rows: 18, Cols: 48}); err != nil {
		t.Fatal(err)
	}
	term.expect("\x1b[2;17r")
	term.expect("New memo")
	term.send("\r")
	term.expect("Preview")
	term.send("ve")
	term.expect("Edit memo")
	term.send("!\r")
	term.expect("second!")
	term.send("p")
	term.expect("Put and retain")
	term.send("\r")
	term.expect("Memo put to prompt and removed.")
	term.send("\r")
	term.expect(`accepted "登入\tfirst\nsecond!"`)
	term.expect("Completed in")
	term.quit("/quit")
}
