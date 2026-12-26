package tui

import (
	"bytes"
	"strings"
	"testing"

	qtheme "qcode/internal/theme"
)

func TestCoffeeMessage(t *testing.T) {
	// Pin the destinations literally: asserting against the constants
	// themselves cannot catch them drifting away from the author's
	// published links.
	if koFiURL != "https://ko-fi.com/gigoliao" {
		t.Fatalf("koFiURL = %q, want https://ko-fi.com/gigoliao", koFiURL)
	}
	if portalyURL != "https://portaly.cc/wowgigo/support" {
		t.Fatalf("portalyURL = %q, want https://portaly.cc/wowgigo/support", portalyURL)
	}
	colored := coffeeMessage(true, true)
	if want := bold + yellow + "☕  Enjoying qcode? Buy me a coffee." + reset; !strings.Contains(colored, want) {
		t.Fatalf("colored heading missing %q in %q", want, colored)
	}
	for _, url := range []string{koFiURL, portalyURL} {
		if want := cyan + bold + underline + url + reset; !strings.Contains(colored, want) {
			t.Fatalf("colored link missing %q in %q", want, colored)
		}
	}
	// Each link must be labelled with its audience: Ko-fi is for
	// supporters outside Taiwan, Portaly for supporters in Taiwan only.
	if !strings.Contains(colored, "Ko-fi is for supporters outside Taiwan:") ||
		!strings.Contains(colored, "Portaly is for supporters in Taiwan only:") {
		t.Fatalf("colored card missing donation audience labels: %q", colored)
	}
	if !strings.Contains(colored, "Thank you kindly!") {
		t.Fatalf("colored card missing thank-you text: %q", colored)
	}

	// The semantic codes must stay theme-governed: under Catppuccin Mocha the
	// yellow heading takes the Warning role and the cyan link the Prompt role.
	mocha, ok := qtheme.Lookup("catppuccin-mocha")
	if !ok {
		t.Fatal("catppuccin-mocha palette missing")
	}
	themed := qtheme.TransformANSI(colored, mocha)
	if !strings.Contains(themed, "38;2;249;226;175") {
		t.Fatalf("themed heading %q does not use the Warning role", themed)
	}
	if !strings.Contains(themed, "38;2;137;180;250") {
		t.Fatalf("themed link %q does not use the Prompt role", themed)
	}

	plain := coffeeMessage(false, false)
	if strings.Contains(plain, "\x1b[") || strings.Contains(plain, "☕") {
		t.Fatalf("plain/ascii card = %q, want no ANSI codes or cup glyph", plain)
	}
	if !strings.Contains(plain, "Enjoying qcode? Buy me a coffee.") ||
		!strings.Contains(plain, "    "+koFiURL) || !strings.Contains(plain, "    "+portalyURL) {
		t.Fatalf("plain/ascii card missing heading or indented links: %q", plain)
	}
}

func TestCoffeeCommandPrintsCardAndUsage(t *testing.T) {
	var output bytes.Buffer
	u := &UI{view: TerminalView{display: newHistoryWriter(&output), width: 100}}

	// No output file means color is disabled, so the card prints as plain text.
	u.handleCoffeeCommand([]string{"/coffee"})
	if got := output.String(); !strings.Contains(got, "Buy me a coffee") ||
		!strings.Contains(got, koFiURL) || !strings.Contains(got, portalyURL) {
		t.Fatalf("/coffee output = %q, want thank-you card with %s and %s", got, koFiURL, portalyURL)
	}

	output.Reset()
	u.handleCoffeeCommand([]string{"/coffee", "extra"})
	if got := output.String(); !strings.Contains(got, "Usage: /coffee") ||
		strings.Contains(got, koFiURL) || strings.Contains(got, portalyURL) {
		t.Fatalf("/coffee extra output = %q, want usage line only", got)
	}

	output.Reset()
	u.printCommandHelp([]string{"coffee"})
	if got := output.String(); !strings.Contains(got, "/coffee") ||
		!strings.Contains(got, "Buy the author a coffee on Ko-fi (outside Taiwan) or Portaly (Taiwan only)") {
		t.Fatalf("/help coffee output = %q", got)
	}
}
