package tui

import "strings"

// coffeeURL is where /coffee sends users who want to tip the author.
const coffeeURL = "https://ko-fi.com/gigoliao"

// handleCoffeeCommand prints the thank-you card for bare /coffee and a
// usage line for anything else, mirroring /theme.
func (u *UI) handleCoffeeCommand(fields []string) {
	if len(fields) != 1 {
		u.view.PrintSystemMessage(yellow + "Usage: /coffee" + reset)
		return
	}
	u.view.PrintSystemMessage(coffeeMessage(u.view.unicode, u.view.ColorEnabled()))
}

// coffeeMessage renders the /coffee thank-you card. Colors use the semantic
// ANSI constants (yellow maps to the Warning role, cyan to Prompt) so the
// active /theme palette remaps them; with color disabled the card is plain
// text. The cup glyph is dropped in ASCII mode.
func coffeeMessage(unicodeEnabled, color bool) string {
	cup := ""
	if unicodeEnabled {
		cup = "☕  "
	}
	heading := cup + "Enjoying qcode? Buy me a coffee."
	link := "    " + cup + coffeeURL
	if color {
		heading = bold + yellow + heading + reset
		link = "    " + cup + cyan + bold + underline + coffeeURL + reset
	}
	return strings.Join([]string{
		heading,
		"    qcode is free and open source, made with love and caffeine.",
		"    If it saves you time, a small Ko-fi tip helps fund development",
		"    and keeps the coffee coming. Thank you kindly!",
		"",
		link,
	}, "\n")
}
