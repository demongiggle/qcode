package tui

import "strings"

// Donation links shown by /coffee: Ko-fi is for supporters outside Taiwan,
// Portaly is for supporters in Taiwan only.
const (
	koFiURL    = "https://ko-fi.com/gigoliao"
	portalyURL = "https://portaly.cc/wowgigo/support"
)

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
	if color {
		heading = bold + yellow + heading + reset
	}
	link := func(url string) string {
		if color {
			return "    " + cup + cyan + bold + underline + url + reset
		}
		return "    " + cup + url
	}
	return strings.Join([]string{
		heading,
		"    qcode is free and open source, made with love and caffeine.",
		"    If it saves you time, a small tip helps fund development",
		"    and keeps the coffee coming. Thank you kindly!",
		"",
		"    Ko-fi is for supporters outside Taiwan:",
		link(koFiURL),
		"    Portaly is for supporters in Taiwan only:",
		link(portalyURL),
	}, "\n")
}
