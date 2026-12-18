package tui

import (
	"regexp"
	"strings"
)

// Keep metadata and dynamic values outside the highlighted title.
func viewHeading(line string, color bool) string {
	if !color || line == "" {
		return line
	}
	title, rest, ok := strings.Cut(line, " | ")
	result := panelStyle(title, bold+magenta, true)
	if ok {
		result += gray + " | " + reset + rest
	}
	return result
}

func fieldLabel(line string, color bool) string {
	label, value, ok := strings.Cut(line, ":")
	if !ok || !color {
		return line
	}
	return bold + label + ":" + reset + value
}

func filterRow(query string, width int, color bool) string {
	line := filterLine(query, width)
	if color && query == "" && strings.HasPrefix(line, "Filter: ") {
		return fieldLabel("Filter:", true) + " " + gray + line[len("Filter: "):] + reset
	}
	return fieldLabel(line, color)
}

// Apply only to qcode's own navigation hints, never arbitrary display rows.
// Match combined bindings as one span, including the compact tab switch hint.
var shortcutPattern = regexp.MustCompile(
	`Ctrl\+Pg/Alt\+,/\.|Alt\+,/\.|\^C|↵|⇥|\[(?:Y/n|y/N)\]|` +
		`\b(?:Ctrl\+PgUp/PgDn|Alt\+Left/Right|Esc/Ctrl\+C|(?:Ctrl|Alt)\+[A-Z]|ctrl\+o|` +
		`Up/Down|Left/Right|Home/End|PgUp/(?:PgDn|Dn)|PgDn|Enter|Space|Tab|Esc|Delete|Del)\b|` +
		`/(?:back|next|done|1\.\./[0-9]+)\b|\b[a-z]:|[|·]`)

func shortcutHints(line string, color bool) string {
	if !color {
		return line
	}
	return shortcutPattern.ReplaceAllStringFunc(line, func(s string) string {
		if s == "|" || s == "·" {
			return gray + s + reset
		}
		key := strings.TrimSuffix(s, ":")
		return bold + cyan + key + reset + s[len(key):]
	})
}

func panelHeading(line string, color bool) string {
	title, rest, ok := strings.Cut(line, " ")
	if !ok {
		return viewHeading(title, color)
	}
	return viewHeading(title, color) + " " + shortcutHints(rest, color)
}

func sectionRule(label string, width int, color, unicodeEnabled bool) string {
	rule := interfaceGlyph(unicodeEnabled, "─", "-")
	line := ""
	if label != "" {
		line = rule + rule + " " + label + " "
	}
	line += strings.Repeat(rule, max(0, width-visibleWidth(line)))
	line = truncateDiffLine(line, width, unicodeEnabled)
	if color {
		if label != "" && strings.Contains(line, label) {
			before, after, _ := strings.Cut(line, label)
			return dim + before + reset + viewHeading(label, true) + dim + after + reset
		}
		return dim + line + reset
	}
	return line
}

func confirmationPrompt(question string, color bool) string {
	return panelStyle(question, yellow, color) + " " + panelStyle("[y/N]", bold+yellow, color) + " "
}
