package tui

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"qcode/internal/memo"
	"qcode/internal/session"
	qtheme "qcode/internal/theme"
)

func TestOnlyLiteralSubcommandsComplete(t *testing.T) {
	for _, cmd := range strings.Fields("/memo /bash /diff /help /maxsteps /model /parallel /provider /resume /skill /tool") {
		line := cmd + " "
		if suggestions := slashSuggestions(line); len(suggestions) > 0 {
			t.Errorf("%s: %+v", cmd, suggestions)
		}
		if got, _, ok := completeSlashSubcommand(line, len(line)); ok {
			t.Errorf("unexpected completion %q", got)
		}
	}
	for typed, want := range map[string]string{"/agent n": "/agent new ", "/compact s": "/compact show ", "/statusline h": "/statusline hide ", "/statusline n": "/statusline n", "/tool o": "/tool o"} {
		got, _, _ := completeSlashSubcommand(typed, len(typed))
		if got != want {
			t.Errorf("%s completed to %q", typed, got)
		}
	}
}

func TestRemoteCannotStartTerminalPickers(t *testing.T) {
	u, _ := panelFixture(t)
	for _, line := range []string{"/memo", "/memo secret", "/theme", "/compact show", "/todo show", "/model", "/tool", "/skill", "/agent", "/agent list", "/agent new", "/agent allow-models", "/agent close worker", "/statusline", "/autoreview", "/resume"} {
		if err := u.SubmitRemote("browser", line); err == nil || !strings.Contains(err.Error(), "local terminal") {
			t.Errorf("remote %q: %v", line, err)
		}
	}
	if len(u.inputCtrl().input.remote) != 0 {
		t.Fatal("queued interactive operation")
	}
	for _, line := range []string{"/model foo", "/tool foo on", "/skill hello", "/agent new foo", "/agent close worker --yes", "/resume id", "/compact", "/statusline show", "/autoreview off", "/autoreview runs 2"} {
		if err := u.SubmitRemote("browser", line); err != nil {
			t.Errorf("remote %q: %v", line, err)
		}
	}
}

func TestUnicodeSelectorKeys(t *testing.T) {
	keys := "測試\x7f\r"
	selected, _, filter, err := selectModelWithQuery(strings.NewReader(keys), io.Discard, []string{"one", "測量"}, "", "", 2, 80, false)
	if err != nil || selected != "測量" || filter != "測" {
		t.Fatalf("selected %q filter %q err %v", selected, filter, err)
	}
	agents := []agentSelectorEntry{{summary: session.Summary{ID: "one"}}, {summary: session.Summary{ID: "two", Name: "測量"}}}
	if id, ok, err := selectAgent(strings.NewReader(keys), io.Discard, agents, "one", 2, 80, false); err != nil || !ok || id != "two" {
		t.Fatalf("agent %q %v %v", id, ok, err)
	}
	records := []session.WorkRecord{{Prompt: "one"}, {Prompt: "測量"}}
	var screen strings.Builder
	if err := showHistoryBrowser(strings.NewReader(keys+"q"), &screen, records, "main", 80, 10, false, true); err != nil || !strings.Contains(screen.String(), "History item 1/1") {
		t.Fatalf("history search failed: %v %q", err, screen.String())
	}
}

func TestCommandPagerKeyVariants(t *testing.T) {
	for _, seq := range []string{"\x1b[H", "\x1b[1~", "\x1b[7~", "\x1bOH", "\x1b[F", "\x1b[4~", "\x1b[8~", "\x1bOF"} {
		key, err := readSelectorKey(strings.NewReader(seq))
		p := planPager{lines: make([]string, 12), top: 4}
		if err != nil || !p.navigate(key, 3) {
			t.Fatalf("unhandled %q", seq)
		}
		want := 0
		if strings.ContainsAny(seq, "48F") {
			want = 9
		}
		if p.top != want {
			t.Fatalf("%q moved to %d", seq, p.top)
		}
	}
}

func TestCommandRowsPaintActiveBackground(t *testing.T) {
	palette, _ := qtheme.Lookup("dracula")
	var screen strings.Builder
	w := themeWriter{out: &screen, palette: palette, color: true, width: 40}
	b := memoBrowser{}
	b.load([]memo.Memo{{Text: "example"}}, nil)
	b.render(w, 40, 5, true, true, nil)
	renderHistoryRows(w, []string{"title", ""}, 40, true)
	renderCompactDetail(w, planPager{lines: []string{"detail"}}, 40, 4, true, true)
	if got := strings.Count(screen.String(), rgbSGR(48, palette.Background)); got < 11 {
		t.Fatalf("only %d themed rows", got)
	}
}

func TestMemoResizeWithoutKey(t *testing.T) {
	u, _ := memoFixture(t, "the memo")
	c := u.inputCtrl()
	done := make(chan struct{})
	go func() { defer close(done); u.showMemoView(context.Background()) }()
	waitCommandView(t, u, "PREVIEW")
	u.view.mu.Lock()
	u.view.width, u.view.height = 18, 10
	u.view.mu.Unlock()
	c.input.resize <- struct{}{}
	waitCommandView(t, u, "> the memo")
	c.input.route([]byte("q"))
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("resize left browser open")
	}
}

func TestLocalDecisionDoesNotCancelChat(t *testing.T) {
	for _, mode := range []string{"agent", "directory"} {
		t.Run(mode, func(t *testing.T) {
			u, frames := panelFixture(t)
			c := u.inputCtrl()
			c.terminal.SetExpandedDraft("draft")
			u.termView().RenderInput(inputPrompt, "draft", 3)
			cancelled := false
			c.SetCancel(func() { cancelled = true })
			done := make(chan struct{})
			go func() {
				defer close(done)
				if mode == "agent" {
					u.closeAgent("worker")
				} else {
					_, _, _ = u.ApproveDirectory(context.Background(), "/tmp", "/tmp")
				}
			}()
			waitQuestionnaireFrame(t, frames, "Confirmation")
			c.input.route([]byte{ctrlC})
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("prompt stayed open")
			}
			if cancelled || c.Draft("main") != "draft" || u.view.inputText != "draft" {
				t.Fatal("prompt disturbed chat")
			}
		})
	}
}
