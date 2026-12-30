package tui

import (
	"bytes"
	"strings"
	"testing"
)

const robotJoke = "Why did the robot go on vacation? To recharge its batteries."

func TestStartupJokesAreVeryShortSingleLines(t *testing.T) {
	if len(jokeTexts) == 0 {
		t.Fatal("jokeTexts is empty")
	}
	for _, joke := range jokeTexts {
		if joke == "" || strings.Contains(joke, "\n") {
			t.Fatalf("joke = %q, want one non-empty line", joke)
		}
		if width := visibleWidth(joke); width > 79 {
			t.Fatalf("joke is %d cells, want very short (<=79): %q", width, joke)
		}
		// Beside the 30-cell indented banner at 80 columns the joke column is
		// 46 cells; every joke must wrap inside it, and inside the
		// narrowest column actually shown.
		for _, column := range []int{80 - widestBannerLine(qcodeBanner) - jokeGutterCells, minJokeColumnWidth} {
			lines := wrapStartupJoke(joke, column)
			if len(lines) == 0 {
				t.Fatalf("joke does not wrap at column %d: %q", column, joke)
			}
			for _, line := range lines {
				if visibleWidth(line) > column {
					t.Fatalf("wrapped line exceeds column %d: %q", column, line)
				}
			}
		}
	}
}

func TestWrapStartupJokeSplitsSetupAndPunchline(t *testing.T) {
	// Wide column: setup and punchline each on their own line, as in
	// the reference layout.
	got := wrapStartupJoke(robotJoke, 47)
	want := []string{"Why did the robot go on vacation?", "To recharge its batteries."}
	if len(got) != len(want) {
		t.Fatalf("wrapped joke = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("wrapped joke = %q, want %q", got, want)
		}
	}
	// Narrow column: each part word-wraps, punchline starts on a new
	// line after the setup finishes.
	got = wrapStartupJoke(robotJoke, minJokeColumnWidth)
	for _, line := range got {
		if visibleWidth(line) > minJokeColumnWidth {
			t.Fatalf("wrapped line exceeds minimum column: %q", line)
		}
	}
	got = wrapStartupJoke(robotJoke, minJokeColumnWidth)
	for _, line := range got {
		if visibleWidth(line) > minJokeColumnWidth {
			t.Fatalf("wrapped line exceeds minimum column: %q", line)
		}
	}
	if strings.Join(got, " ") != robotJoke {
		t.Fatalf("wrapped joke loses words: %q", got)
	}
	// No question to split at: ". " separates the pair instead.
	if got := wrapStartupJoke("My code breaks, and I don't know why. It works, and I don't know why.", 47); len(got) != 2 ||
		got[0] != "My code breaks, and I don't know why." || got[1] != "It works, and I don't know why." {
		t.Fatalf("sentence split = %q", got)
	}
}

func TestWrapStartupJokeSkipsTooNarrowColumns(t *testing.T) {
	for _, column := range []int{-1, 0, 1, minJokeColumnWidth - 1} {
		if got := wrapStartupJoke(robotJoke, column); got != nil {
			t.Fatalf("column %d = %q, want skipped (nil)", column, got)
		}
	}
	if got := wrapStartupJoke("", 80); got != nil {
		t.Fatalf("empty joke = %q, want nil", got)
	}
}

func TestBannerWithJokeRowsPlacesJokeRightOfBanner(t *testing.T) {
	rows := bannerWithJokeRows(qcodeBanner, robotJoke, 80, false, false)
	if len(rows) != len(qcodeBanner) {
		t.Fatalf("rows = %d, want banner height %d: %q", len(rows), len(qcodeBanner), rows)
	}
	for i, row := range rows {
		if width := visibleWidth(row); width > 80 {
			t.Fatalf("row %d = %d cells, want <=80: %q", i, width, row)
		}
		if !strings.HasPrefix(row, qcodeBanner[i]) {
			t.Fatalf("row %d lost its banner line: %q", i, row)
		}
		// The separator is a full-height bar in every row.
		if !strings.Contains(row, "|") {
			t.Fatalf("row %d missing separator: %q", i, row)
		}
	}
	// Two joke lines centred against five banner rows: rows 1 and 2.
	if !strings.HasSuffix(rows[1], "| Why did the robot go on vacation?") {
		t.Fatalf("row 1 = %q, want setup right of separator", rows[1])
	}
	if !strings.HasSuffix(rows[2], "| To recharge its batteries.") {
		t.Fatalf("row 2 = %q, want punchline right of separator", rows[2])
	}
	for _, i := range []int{0, 3, 4} {
		if strings.Contains(rows[i], "robot") || strings.Contains(rows[i], "batteries") {
			t.Fatalf("row %d should carry the separator only: %q", i, rows[i])
		}
	}
}

func TestBannerWithJokeRowsUsesUnicodeSeparator(t *testing.T) {
	rows := bannerWithJokeRows(qcodeBannerFancy, robotJoke, 100, true, false)
	if !strings.Contains(rows[1], "│ Why did the robot go on vacation?") {
		t.Fatalf("rows = %q, want Unicode separator", rows)
	}
	for i, row := range rows {
		if width := visibleWidth(row); width > 100 {
			t.Fatalf("row %d = %d cells, want <=100: %q", i, width, row)
		}
	}
}

func TestBannerWithJokeRowsSkipsJokeWhenTooNarrow(t *testing.T) {
	leftWidth := widestBannerLine(qcodeBanner)
	// One column short of the minimum joke column next to the banner.
	narrow := leftWidth + jokeGutterCells + minJokeColumnWidth - 1
	rows := bannerWithJokeRows(qcodeBanner, robotJoke, narrow, false, false)
	if len(rows) != len(qcodeBanner) || strings.Join(rows, "\n") != strings.Join(qcodeBanner, "\n") {
		t.Fatalf("narrow rows = %q, want banner alone %q", rows, qcodeBanner)
	}
	// Unknown width and the single-line fallback banner also skip it.
	if rows := bannerWithJokeRows([]string{"qcode"}, robotJoke, 0, false, false); len(rows) != 1 || rows[0] != "qcode" {
		t.Fatalf("unknown-width rows = %q, want [qcode]", rows)
	}
	if rows := bannerWithJokeRows([]string{"qcode"}, robotJoke, 20, false, false); len(rows) != 1 || rows[0] != "qcode" {
		t.Fatalf("fallback rows = %q, want [qcode]", rows)
	}
}

func TestBannerWithJokeRowsColorRespectsFlag(t *testing.T) {
	colored := bannerWithJokeRows(qcodeBanner, robotJoke, 80, false, true)
	joined := strings.Join(colored, "\n")
	if !strings.Contains(joined, gray+"| "+reset) && !strings.Contains(joined, gray+"|"+reset) {
		t.Fatalf("colored rows missing grey separator: %q", joined)
	}
	if !strings.Contains(joined, gray+"Why did the robot go on vacation?"+reset) {
		t.Fatalf("colored rows missing grey joke: %q", joined)
	}
	for i, row := range colored {
		if width := visibleWidth(row); width > 80 {
			t.Fatalf("colored row %d = %d cells, want <=80: %q", i, width, row)
		}
	}
	plain := bannerWithJokeRows(qcodeBanner, robotJoke, 80, false, false)
	if strings.Contains(strings.Join(plain, "\n"), "\x1b") {
		t.Fatalf("plain rows should not contain ANSI codes: %q", plain)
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

func TestPrintHeaderShowsJokeRightOfBanner(t *testing.T) {
	previous := initialJokeIndex
	initialJokeIndex = 0
	t.Cleanup(func() { initialJokeIndex = previous })

	var out bytes.Buffer
	u := &UI{runner: statusRunner{}, view: TerminalView{display: newHistoryWriter(&out), width: 80, statusActive: true}}
	u.termView().PrintHeader()
	got := out.String()

	// jokeTexts[0] split at its "?": setup and punchline sit right of
	// the separator, on banner rows, not below the banner.
	for _, want := range []string{
		"| Why do programmers prefer dark mode?",
		"| Light attracts bugs.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("header missing %q right of the banner: %q", want, got)
		}
	}
	for _, line := range strings.Split(strings.Trim(got, "\r\n"), "\r\n") {
		if !strings.HasPrefix(line, " ") {
			t.Fatalf("header row = %q, want 1-column left indent", line)
		}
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
