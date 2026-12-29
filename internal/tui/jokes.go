package tui

import (
	"strings"
	"time"
)

// jokeTexts holds the very short jokes shown to the right of the launch
// banner, behind a vertical separator (see bannerWithJokeRows). Every
// entry is a single logical line of at most 79 cells; wrapStartupJoke
// wraps it into the column beside the banner and skips it entirely when
// that column is too narrow.
var jokeTexts = []string{
	"Why do programmers prefer dark mode? Light attracts bugs.",
	"Why did the code break up? Too many unresolved promises.",
	"I would tell a UDP joke, but you might not get it.",
	"There are 10 types of people: those who get binary, and those who don't.",
	"Why do Java developers wear glasses? They don't C#.",
	"Why did the developer go broke? He used up all his cache.",
	"To understand recursion, first understand recursion.",
	"Why did the computer catch a cold? It left its Windows open.",
	"There's no place like 127.0.0.1.",
	"Why did the programmer quit? He didn't get arrays.",
	"What is a programmer's favorite hangout? The Foo Bar.",
	"Why did the SQL query go to the party? To join tables.",
	"Why do programmers confuse Halloween with Christmas? OCT 31 == DEC 25.",
	"Debugging: being a detective in a crime where you're the murderer.",
	"Why did the function leave early? Commitment issues.",
	"Why did the Git repo go to therapy? Too many unresolved conflicts.",
	"Why are assembly programmers always wet? They work below C-level.",
	"How many programmers change a light bulb? None. Hardware problem.",
	"Why did the robot go on vacation? To recharge its batteries.",
	"My code breaks, and I don't know why. It works, and I don't know why.",
	"Why did the byte visit a doctor? It felt a bit off.",
	"What do you call a snake that measures things? A pi-thon.",
	"Two hard things: cache invalidation, naming things, and off-by-one errors.",
	"Why don't programmers like nature? Too many bugs.",
	"I would tell you an infinite-loop joke, but it never ends.",
	"What did the terminal say to the user? Prompt-ly at your service.",
}

// initialJokeIndex seeds the startup joke so it varies between launches
// while staying fixed for the life of one process: every header redraw
// (launch, /clear) shows the same joke, like the real banner above it.
var initialJokeIndex = pickInitialJokeIndex()

func pickInitialJokeIndex() int {
	if len(jokeTexts) == 0 {
		return 0
	}
	return int(time.Now().UnixNano()%int64(len(jokeTexts))) % len(jokeTexts)
}

// startupJoke returns this process's joke.
func startupJoke() string {
	if len(jokeTexts) == 0 {
		return ""
	}
	return jokeTexts[initialJokeIndex%len(jokeTexts)]
}

// minJokeColumnWidth is the narrowest joke column worth showing beside
// the banner. Below it the joke is skipped entirely rather than squeezed
// or hard-wrapped into a sliver.
const minJokeColumnWidth = 20

// jokeGutterCells is the space around the vertical separator between the
// banner and the joke column: two cells, the separator, one cell.
const jokeGutterCells = 4

// wrapStartupJoke wraps one joke to columnWidth for display beside the
// banner. A setup/punchline pair (split at the first "? ", or at the
// first ". " when there is no question) is kept on separate lines like
// the reference layout, with each part word-wrapped to the column. It
// returns nil when the column is narrower than minJokeColumnWidth (or
// unknown), so the caller skips the joke.
func wrapStartupJoke(text string, columnWidth int) []string {
	if text == "" || columnWidth < minJokeColumnWidth {
		return nil
	}
	var lines []string
	for _, segment := range jokeSegments(text) {
		lines = append(lines, strings.Split(wrapANSI(segment, columnWidth, ""), "\n")...)
	}
	return lines
}

func jokeSegments(text string) []string {
	for _, separator := range []string{"? ", ". "} {
		if at := strings.Index(text, separator); at >= 0 {
			return []string{text[:at+1], strings.TrimSpace(text[at+len(separator):])}
		}
	}
	return []string{text}
}

// bannerWithJokeRows lays the banner out as a left block with the joke
// wrapped in a column to its right, separated by a vertical bar that
// spans the whole block:

//	<banner>  │ <setup>
//	<banner>  │ <punchline>
//
// The joke lines are vertically centred against the banner rows. With
// color, the banner keeps its gradient and the separator and joke are
// grey, which the theme transforms to its Muted color. When the joke
// column beside the banner is too narrow (or width is unknown), only
// the banner rows are returned.
func bannerWithJokeRows(banner []string, joke string, width int, unicodeEnabled, color bool) []string {
	renderBannerLine := func(line string) string {
		if !color || line == "" {
			return line
		}
		return bold + gradientLine(line) + reset
	}
	leftWidth := 0
	for _, line := range banner {
		leftWidth = max(leftWidth, visibleWidth(line))
	}
	jokeLines := wrapStartupJoke(joke, width-leftWidth-jokeGutterCells)
	if len(jokeLines) == 0 {
		rows := make([]string, len(banner))
		for i, line := range banner {
			rows[i] = renderBannerLine(line)
		}
		return rows
	}

	start := 0
	if len(banner) > len(jokeLines) {
		start = (len(banner) - len(jokeLines)) / 2
	}
	separator := interfaceGlyph(unicodeEnabled, "│", "|")
	rows := make([]string, max(len(banner), start+len(jokeLines)))
	for i := range rows {
		left := ""
		if i < len(banner) {
			left = banner[i]
		}
		row := renderBannerLine(left) + strings.Repeat(" ", leftWidth-visibleWidth(left)) + "  "
		if color {
			row += gray + separator + reset
		} else {
			row += separator
		}
		if at := i - start; at >= 0 && at < len(jokeLines) {
			row += " "
			if color {
				row += gray + jokeLines[at] + reset
			} else {
				row += jokeLines[at]
			}
		}
		rows[i] = row
	}
	return rows
}
