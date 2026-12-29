package tui

import "time"

// jokeTexts holds the very short jokes shown below the launch banner.
// Every entry is a single line that fits an 80-column terminal (see
// jokes_test.go); formatStartupJoke skips a joke that does not fit the
// actual terminal width instead of wrapping or truncating it.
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

// formatStartupJoke renders one joke on a single line below the banner,
// indented one cell to align with the banner's left edge. It returns ""
// when the line does not fit width (or width is unknown), so the caller
// skips the joke entirely rather than wrapping or truncating it. With
// color, the joke is grey, which the theme transforms to its Muted color.
func formatStartupJoke(text string, width int, color bool) string {
	line := " " + text
	if width <= 0 || visibleWidth(line) > width {
		return ""
	}
	if !color {
		return line
	}
	return " " + gray + text + reset
}
