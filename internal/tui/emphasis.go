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

type previewFrame struct {
	top        string
	bottom     string
	side       string
	width      int
	innerWidth int
	unicode    bool
	color      bool
}

// newPreviewFrame builds a rounded (or ASCII) border matching the PROMPT box
// with title "PREVIEW".
func newPreviewFrame(width int, unicode, color bool) previewFrame {
	if width < 1 {
		width = 1
	}
	line := interfaceGlyph(unicode, "─", "-")
	border := func(s string) string { return panelStyle(s, cyan, color) }
	side := border(interfaceGlyph(unicode, "│", "|"))
	var top, bottom string
	switch {
	case width == 1:
		top = border(line)
		bottom = border(line)
	case width < 7:
		top = border(interfaceGlyph(unicode, "╭", "+") + strings.Repeat(line, width-2) + interfaceGlyph(unicode, "╮", "+"))
		bottom = border(interfaceGlyph(unicode, "╰", "+") + strings.Repeat(line, width-2) + interfaceGlyph(unicode, "╯", "+"))
	default:
		title := truncateDiffLine("PREVIEW", width-6, unicode)
		left := border(interfaceGlyph(unicode, "╭─ ", "+- ")) + panelStyle(title, cyan+bold, color) + " "
		right := border(interfaceGlyph(unicode, "─╮", "-+"))
		fill := max(0, width-visibleWidth(left)-2)
		top = left + border(strings.Repeat(line, fill)) + right
		bottom = border(interfaceGlyph(unicode, "╰", "+") + strings.Repeat(line, width-2) + interfaceGlyph(unicode, "╯", "+"))
	}
	innerWidth := 0
	if width >= 5 {
		innerWidth = width - 4
	} else if width >= 3 {
		innerWidth = width - 2
	}
	return previewFrame{
		top:        top,
		bottom:     bottom,
		side:       side,
		width:      width,
		innerWidth: innerWidth,
		unicode:    unicode,
		color:      color,
	}
}

func (f previewFrame) row(content string) string {
	switch {
	case f.width <= 1:
		return f.side
	case f.width == 2:
		return f.side + f.side
	case f.width < 5:
		text := truncateDiffLine(content, f.innerWidth, f.unicode)
		pad := max(0, f.innerWidth-visibleWidth(text))
		if f.color && strings.Contains(text, "\x1b[") {
			text += reset
		}
		return f.side + text + strings.Repeat(" ", pad) + f.side
	default:
		text := truncateDiffLine(content, f.innerWidth, f.unicode)
		pad := max(0, f.innerWidth-visibleWidth(text))
		if f.color && strings.Contains(text, "\x1b[") {
			text += reset
		}
		return f.side + " " + text + strings.Repeat(" ", pad) + " " + f.side
	}
}

func confirmationPrompt(question string, color bool) string {
	return panelStyle(question, yellow, color) + " " + panelStyle("[y/N]", bold+yellow, color) + " "
}
