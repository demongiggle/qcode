package tui

import (
	"strings"
	"testing"

	qtheme "qcode/internal/theme"
)

func TestShortcutHints(t *testing.T) {
	for _, key := range []string{"Enter", "Ctrl+D", "Up/Down", "Esc/Ctrl+C", "PgUp/PgDn", "q", "↵", "⇥", "^C", "Ctrl+PgUp/PgDn", "Alt+,/.", "/done", "[Y/n]"} {
		line := key + ": action | Esc: back"
		got := shortcutHints(line, true)
		if !strings.HasPrefix(got, bold+cyan+key+reset+": action ") || stripSessionEscapes(got) != line || shortcutHints(line, false) != line {
			t.Errorf("binding %q rendered as %q", key, got)
		}
	}
}

func TestSessionEmphasis(t *testing.T) {
	_, entries, options := sessionPickerFixture(t)
	options.manager = true
	p := sessionPicker{entries: entries, matches: []int{0, 1}, query: "Enter: 檔案 | Ctrl+C"}
	for _, width := range []int{12, 40, 80, 120} {
		options.color = false
		plain, _ := p.render(options, width, 18)
		options.color = true
		styled, _ := p.render(options, width, 18)
		for i, row := range styled {
			if stripSessionEscapes(row) != plain[i] || visibleWidth(row) != visibleWidth(plain[i]) {
				t.Fatalf("width %d row %d: %q vs %q", width, i, row, plain[i])
			}
		}
		if width == 120 {
			if !strings.HasPrefix(styled[0], bold+magenta+"Sessions"+reset) || styled[1] != bold+"Filter:"+reset+" "+p.query || !strings.Contains(styled[16], bold+cyan+"Ctrl+X"+reset) || !strings.Contains(styled[17], bold+cyan+"Ctrl+D"+reset) {
				t.Fatalf("unexpected emphasis: %q", styled)
			}
		}
	}
}

func TestEmphasisPalette(t *testing.T) {
	for _, palette := range qtheme.All() {
		line := viewHeading("Sessions | Matches: 2/3", true) + " " + shortcutHints("Enter: resume", true)
		row := qtheme.PaintRow(line, 80, palette)
		if palette.ID != "default" && (!strings.Contains(row, rgbSGR(38, palette.Accent)) || !strings.Contains(row, rgbSGR(38, palette.Prompt))) {
			t.Errorf("missing theme roles for %s: %q", palette.ID, row)
		}
		if strings.TrimSpace(stripSessionEscapes(row)) != "Sessions | Matches: 2/3 Enter: resume" {
			t.Errorf("unexpected text: %q", row)
		}
	}
}

func TestConfirmationPromptEmphasis(t *testing.T) {
	const question = "Allow access to /tmp/Enter?"
	if got := confirmationPrompt(question, false); got != question+" [y/N] " {
		t.Fatalf("plain prompt: %q", got)
	}
	if got := confirmationPrompt(question, true); got != yellow+question+reset+" "+bold+yellow+"[y/N]"+reset+" " {
		t.Fatalf("styled prompt: %q", got)
	}
}
