package tui

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"qcode/internal/memo"
	"qcode/internal/redaction"
)

func memoFixture(t *testing.T, values ...string) (*UI, *memo.FileStore) {
	t.Helper()
	u, _ := panelFixture(t)
	s := memo.New(t.TempDir(), nil)
	u.SetMemoStore(s)
	policy, err := redaction.New(redaction.Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	u.view.redaction = policy
	for _, v := range values {
		if _, _, err := s.Add(context.Background(), v); err != nil {
			t.Fatal(err)
		}
	}
	return u, s
}

func memoSnapshot(t *testing.T, s memoStore) []memo.Memo {
	t.Helper()
	items, err := s.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func runMemoKeys(t *testing.T, u *UI, keys string) string {
	t.Helper()
	s := u.memoStoreOrNil()
	var out strings.Builder
	_, err := showMemoBrowser(context.Background(), u, s, strings.NewReader(keys), &out, memoSnapshot(t, s), 80, 14, false, true)
	if err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestMemoRawEditorIsolatesCancellation(t *testing.T) {
	for _, tc := range []struct{ name, keys, marker string }{{"add", "aabcdef\x1b[D", "New memo"}, {"edit", "e", "Edit memo"}, {"delete", "d", "Delete selected memo?"}, {"enter-put", "\r", "Replace current draft?"}} {
		t.Run(tc.name, func(t *testing.T) {
			u, s := memoFixture(t, "original")
			c := u.inputCtrl()
			c.SetDraft("main", "unfinished draft")
			cancelled := false
			c.SetCancel(func() { cancelled = true })
			done := make(chan struct{})
			go func() { defer close(done); u.handleSubmittedLine(context.Background(), "/memo") }()
			waitCommandView(t, u, "PREVIEW")
			c.input.route([]byte(tc.keys))
			waitCommandView(t, u, tc.marker)
			c.InterruptLine() // An approval wakeup must never submit an edit or confirm a choice.
			c.input.route([]byte{ctrlC})
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("Ctrl+C did not close memo browser")
			}
			if cancelled || c.IsRaw() || c.Draft("main") != "unfinished draft" {
				t.Fatal("chat controls leaked into memo browser")
			}
			if got := memoSnapshot(t, s); len(got) != 1 || got[0].Text != "original" {
				t.Fatalf("unexpected write: %v", got)
			}
		})
	}
}

func TestMemoRedactionOnlyAffectsDisplay(t *testing.T) {
	const raw = "API_KEY=example_secret"
	u, s := memoFixture(t, raw)
	c := u.inputCtrl()
	c.SetDraft("main", "/memo")
	c.input.route([]byte("e\r\r" + arrowDownSequence + "\r"))
	u.handleSubmittedLine(context.Background(), "/memo")
	if items := memoSnapshot(t, s); len(items) != 1 || items[0].Text != raw {
		t.Fatalf("saved %v", items)
	}
	if c.Draft("main") != raw || u.view.inputText != raw || !strings.Contains(u.view.inputDisplay, "[REDACTED]") {
		t.Fatalf("draft, view and display disagree: %q %q %q", c.Draft("main"), u.view.inputText, u.view.inputDisplay)
	}
	data, err := os.ReadFile(u.view.out.Name())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "example_secret") || !strings.Contains(string(data), "[REDACTED]") {
		t.Fatal("terminal received unmasked data or omitted redaction")
	}
	c.input.route([]byte("\r"))
	if got, _, err := c.ReadComposerLine(); err != nil || got != raw {
		t.Fatalf("composer returned %q, %v", got, err)
	}
}

func TestMemoPutPreservesSlashDraft(t *testing.T) {
	for _, value := range []string{"/memory notes", "/memo again", "normal\ntext"} {
		u, s := memoFixture(t, value)
		c := u.inputCtrl()
		c.SetDraft("main", "/memo")
		c.input.route([]byte("\r\r"))
		u.handleSubmittedLine(context.Background(), "/memo")
		if len(memoSnapshot(t, s)) != 0 || c.Draft("main") != value || u.view.inputText != value || u.view.inputDisplay != value {
			t.Fatalf("failed to put %q", value)
		}
	}
	u, _ := memoFixture(t)
	u.inputCtrl().SetDraft("main", "/memory notes")
	u.handleMemoCommand(context.Background(), "/memo quick")
	if u.inputCtrl().Draft("main") != "/memory notes" {
		t.Fatal("prefix match cleared an unrelated draft")
	}
}

func TestMemoMultilinePasteSearchPreview(t *testing.T) {
	u, s := memoFixture(t)
	u.inputCtrl().input.route([]byte("q"))
	u.handleSubmittedLine(context.Background(), "/memo")
	if len(u.view.display.Lines()) != 0 {
		t.Fatal("empty view wrote to transcript")
	}
	payload := "登入\tstep\r\n" + strings.Repeat("x", 120) + "\nthree\nfour"
	out := runMemoKeys(t, u, "a"+bracketedPasteStart+payload+bracketedPasteEnd+"\n完\r"+"aother\r/登錯\x7f入\re!\rq")
	items := memoSnapshot(t, s)
	want := strings.ReplaceAll(payload, "\r\n", "\n") + "\n完!"
	if len(items) != 2 || items[1].Text != want {
		t.Fatalf("unexpected result %v", items)
	}
	for _, part := range []string{"╭─ PREVIEW ─", "╰──", "Filter: 登入", "登入    step", "/ 4096 bytes"} {
		if !strings.Contains(out, part) {
			t.Errorf("missing %q", part)
		}
	}
	if strings.Contains(out, "(hide ") {
		t.Fatal("folded memo")
	}
	runMemoKeys(t, u, "\x1b[3~\r"+"d"+arrowUpSequence+"\rq")
	if items := memoSnapshot(t, s); len(items) != 1 || items[0].Text != want {
		t.Fatalf("wrong deletion %v", items)
	}
}

func TestMemoEditorPreservesLiteralTabsAndRetriesOversize(t *testing.T) {
	u, s := memoFixture(t, "/memo \ttest")
	runMemoKeys(t, u, "e\rq")
	if memoSnapshot(t, s)[0].Text != "/memo \ttest" {
		t.Fatal("tab interpreted as autocomplete")
	}
	payload := strings.Repeat("x", memo.MaxMemoBytes-2)
	out := runMemoKeys(t, u, "a"+bracketedPasteStart+payload+"測"+bracketedPasteEnd+"\r\x7f\rq")
	if !strings.Contains(out, "4097 / 4096 bytes") || !strings.Contains(out, "exceeds 4096") || memoSnapshot(t, s)[0].Text != payload {
		t.Fatal("oversize edit could not be corrected")
	}
}

type retryMemoStore struct {
	memoStore
	failed bool
}

func (s *retryMemoStore) Add(ctx context.Context, text string) (memo.Memo, int, error) {
	if !s.failed {
		s.failed = true
		return memo.Memo{}, 0, io.ErrUnexpectedEOF
	}
	return s.memoStore.Add(ctx, text)
}
func TestMemoInlineStoreFailures(t *testing.T) {
	u, s := memoFixture(t)
	u.SetMemoStore(&retryMemoStore{memoStore: s})
	out := runMemoKeys(t, u, "aretry\r!\rq")
	if !strings.Contains(out, "unexpected EOF") || memoSnapshot(t, s)[0].Text != "retry!" {
		t.Fatal("failed save lost changes")
	}
	stale := memoSnapshot(t, s)
	ctx := context.Background()
	if _, err := s.Delete(ctx, stale[0].ID); err != nil {
		t.Fatal(err)
	}
	u.inputCtrl().SetDraft("main", "keep")
	var screen strings.Builder
	_, err := showMemoBrowser(ctx, u, s, strings.NewReader("\r"+arrowUpSequence+"\r\r\x03"), &screen, stale, 40, 8, false, false)
	if err != nil || !strings.Contains(screen.String(), "unknown memo ID") || u.inputCtrl().Draft("main") != "keep" {
		t.Fatalf("stale put failed: %v %q", err, screen.String())
	}
}

func TestMemoPreviewBorderAcrossHeightsAndASCII(t *testing.T) {
	for _, unicode := range []bool{true, false} {
		for height := 1; height <= 14; height++ {
			b := memoBrowser{}
			b.load([]memo.Memo{{Text: "first line\nsecond line"}}, nil)
			var screen strings.Builder
			b.render(&screen, 40, height, true, unicode, nil)
			plain := stripSessionEscapes(screen.String())
			if height >= 5 {
				wantTop := "╭─ PREVIEW "
				wantBottom := "╰" + strings.Repeat("─", 38) + "╯"
				if !unicode {
					wantTop = "+- PREVIEW "
					wantBottom = "+" + strings.Repeat("-", 38) + "+"
				}
				if !strings.Contains(plain, wantTop) || !strings.Contains(plain, wantBottom) {
					t.Fatalf("height %d unicode=%v missing preview border: %q", height, unicode, plain)
				}
			} else if strings.Contains(plain, "PREVIEW") {
				t.Fatalf("height %d unicode=%v should omit preview box: %q", height, unicode, plain)
			}
		}
	}
}
