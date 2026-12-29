package tui

import (
	"bytes"
	"strings"
	"testing"
)

func TestStartupJokesAreVeryShortSingleLines(t *testing.T) {
	if len(jokeTexts) == 0 {
		t.Fatal("jokeTexts is empty")
	}
	for _, joke := range jokeTexts {
		if joke == "" || strings.Contains(joke, "\n") {
			t.Fatalf("joke = %q, want one non-empty line", joke)
		}
		if got := formatStartupJoke(joke, 80, false); got == "" {
			t.Fatalf("joke does not fit 80 columns: %q", joke)
		}
		if width := visibleWidth(joke); width > 79 {
			t.Fatalf("joke is %d cells, want very short (<=79 with indent at 80 columns): %q", width, joke)
		}
	}
}

func TestFormatStartupJokeSkipsWhenTooNarrow(t *testing.T) {
	// " short joke" is 11 cells: it fits exactly at 11 and is skipped,
	// never wrapped or truncated, one column narrower.
	if got := formatStartupJoke("short joke", 11, false); got != " short joke" {
		t.Fatalf("exact fit = %q, want %q", got, " short joke")
	}
	// Unknown width (0) also skips the joke.
	for _, width := range []int{0, -1, 1, 10} {
		if got := formatStartupJoke("short joke", width, false); got != "" {
			t.Fatalf("width %d = %q, want skipped", width, got)
		}
	}
}

func TestFormatStartupJokeColorRespectsFlag(t *testing.T) {
	colored := formatStartupJoke("short joke", 80, true)
	if colored != " "+gray+"short joke"+reset {
		t.Fatalf("colored joke = %q", colored)
	}
	plain := formatStartupJoke("short joke", 80, false)
	if strings.Contains(plain, "\x1b") {
		t.Fatalf("plain joke should not contain ANSI codes: %q", plain)
	}
}

func TestStartupJokeIsFixedForProcess(t *testing.T) {
	previous := initialJokeIndex
	initialJokeIndex = 0
	t.Cleanup(func() { initialJokeIndex = previous })
	if got := startupJoke(); got != jokeTexts[0] {
		t.Fatalf("startupJoke = %q, want first joke %q", got, jokeTexts[0])
	}
	if got := startupJoke(); got != jokeTexts[0] {
		t.Fatalf("second startupJoke = %q, want the same joke %q", got, jokeTexts[0])
	}
}

func TestPrintHeaderShowsJokeBelowBannerBottomLine(t *testing.T) {
	previous := initialJokeIndex
	initialJokeIndex = 0
	t.Cleanup(func() { initialJokeIndex = previous })

	var out bytes.Buffer
	u := &UI{runner: statusRunner{}, view: TerminalView{display: newHistoryWriter(&out), width: 80, statusActive: true}}
	u.termView().PrintHeader()
	got := out.String()

	jokeLine := " " + jokeTexts[0]
	bottomLine := "\r\n" + qcodeBanner[len(qcodeBanner)-1] + "\r\n"
	if at := strings.Index(got, bottomLine); at < 0 {
		t.Fatalf("header missing banner bottom line %q: %q", bottomLine, got)
	} else if want := jokeLine + "\r\n"; !strings.HasPrefix(got[at+len(bottomLine):], want) {
		t.Fatalf("joke is not immediately below the banner bottom line: %q", got)
	}
}

func TestPrintHeaderSkipsJokeWhenTooNarrow(t *testing.T) {
	previous := initialJokeIndex
	initialJokeIndex = 0
	t.Cleanup(func() { initialJokeIndex = previous })

	var out bytes.Buffer
	u := &UI{runner: statusRunner{}, view: TerminalView{display: newHistoryWriter(&out), width: 20, statusActive: true}}
	u.termView().PrintHeader()
	got := out.String()
	if strings.Contains(got, jokeTexts[0]) {
		t.Fatalf("narrow header should skip the joke: %q", got)
	}
	// The banner itself still falls back to the single qcode line.
	if !strings.Contains(got, "qcode") {
		t.Fatalf("narrow header should keep the qcode fallback: %q", got)
	}
}
