package tui

import (
	"strconv"
	"strings"

	"qcode/internal/redaction"
	"qcode/internal/session"
)

// panelFields holds display values allowed by /statusline. The same model
// toggle has always controlled both the model name and its provider.
type panelFields struct {
	workspaceSuffix                                                    string
	provider, model, workspace, context, tokens, steps, mode, thinking string
	remote, autoreview                                                 bool
}

func (v *TerminalView) panelFields() panelFields {
	host := v.currentHost()
	if host == nil {
		return panelFields{}
	}
	p := host.StatusLabels()
	for _, id := range v.statuslineHidden {
		switch id {
		case statusSegmentRemote:
			p.remote = false
		case statusSegmentMode:
			p.mode = ""
		case statusSegmentModel:
			p.provider, p.model = "", ""
		case statusSegmentThink:
			p.thinking = ""
		case statusSegmentWS:
			p.workspace = ""
		case statusSegmentCtx:
			p.context = ""
		case statusSegmentStep:
			p.steps = ""
		case statusSegmentTok:
			p.tokens = ""
		}
	}
	p.provider = sanitizeDiffLine(providerDisplayName(p.provider), "<ESC>")
	p.model = sanitizeDiffLine(p.model, "<ESC>")
	p.workspace = sanitizeDiffLine(v.redaction.Text(redaction.Terminal, displayRoot(p.workspace)), "<ESC>")
	return p
}

func (p panelFields) hasMetrics() bool {
	return p.provider != "" || p.workspace != "" || p.steps != "" || p.context != "" || p.tokens != ""
}

func panelStyle(value, style string, color bool) string {
	if value == "" || style == "" || !color {
		return value
	}
	return style + value + reset
}

func joinFields(separator string, fields ...string) string {
	visible := fields[:0]
	for _, field := range fields {
		if field != "" {
			visible = append(visible, field)
		}
	}
	return strings.Join(visible, separator)
}

func contextMeter(label string, unicode, color bool) (full, short string) {
	if label == "" {
		return "", ""
	}
	value := strings.TrimSuffix(label, " left")
	pct, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(value, "~"), "%"))
	style, bar := "", ""
	if err == nil && strings.HasSuffix(value, "%") {
		style = green
		switch {
		case pct < 20:
			style = red
		case pct <= 50:
			style = yellow
		}
		n := (min(100, max(0, pct)) + 5) / 10
		bar = strings.Repeat(interfaceGlyph(unicode, "▰", "#"), n) + strings.Repeat(interfaceGlyph(unicode, "▱", "-"), 10-n) + " "
	}
	label = panelStyle("CTX ", gray, color)
	return label + panelStyle(bar+value, style, color), label + panelStyle(value, style, color)
}

var tokenArrows = strings.NewReplacer("I:", "↑", "O:", "↓", "Σ:", "Σ")

func (p panelFields) statusRow(width int, unicode, color bool) string {
	provider, ws := p.provider, p.workspace
	ctx, shortCtx := contextMeter(p.context, unicode, color)
	tokens := p.tokens
	if unicode {
		tokens = tokenArrows.Replace(tokens)
	}
	if tokens == "unknown" {
		tokens = "TOK unknown"
	}
	steps := p.steps
	if steps != "" {
		steps = panelStyle("STEP ", gray, color) + steps
	}
	icon := ""
	if unicode && provider != "" {
		icon = panelStyle("◆ ", cyan, color)
	}
	divider := interfaceGlyph(unicode, "│", "|")
	sep := panelStyle(" "+divider+" ", gray, color)
	render := func() string {
		label := ws
		if ws != "" {
			label += p.workspaceSuffix
		}
		return joinFields(sep, icon+provider, label, ctx, steps, tokens)
	}
	row := render()
	if width <= 0 {
		return row
	}
	if ws != "" && visibleWidth(row) > statusBarWorkspaceMarginLimit(width) {
		ws = workspaceMinimumPath(ws, unicode)
		row = render()
	}
	if visibleWidth(row) <= width {
		return row
	}
	icon = ""
	if row = render(); visibleWidth(row) <= width {
		return row
	}
	sep = panelStyle(divider, gray, color)
	if row = render(); visibleWidth(row) <= width {
		return row
	}
	ctx = shortCtx
	if row = render(); visibleWidth(row) <= width {
		return row
	}
	if i := strings.LastIndexByte(tokens, ' '); i >= 0 {
		total := tokens[i+1:]
		if strings.HasPrefix(total, "Σ") || strings.HasPrefix(total, "T:") {
			if strings.Contains(tokens[:i], "?") {
				total += "?"
			}
			tokens = total
		}
	}
	if row = render(); visibleWidth(row) <= width {
		return row
	}
	if ws != "" {
		budget := width - visibleWidth(row) + visibleWidth(ws)
		prefix, _ := workspacePathParts(ws)
		minBudget := visibleWidth(prefix) + visibleWidth(workspacePathMarker(unicode)) + 3
		if budget >= minBudget {
			ws = shortenWorkspacePath(ws, budget, unicode)
			if row = render(); visibleWidth(row) <= width {
				return row
			}
		}
	}
	for _, field := range []*string{&ws, &tokens, &steps} {
		*field = ""
		if row = render(); visibleWidth(row) <= width {
			return row
		}
	}
	if ctx != "" && provider != "" {
		budget := width - visibleWidth(ctx) - 1
		if budget > 2 {
			provider = truncateDiffLine(provider, budget, unicode)
		} else {
			provider = ""
		}
	}
	return truncateDiffLine(render(), width, unicode)
}

type promptFrame struct {
	title, placeholder, style, hints string
	header                           []string
	bottom                           string
	side                             string
}

func composerMode(prompt, draft string, s session.Summary, unicode bool, hasArtifact bool) promptFrame {
	enter, tab := interfaceGlyph(unicode, "↵", "Enter"), interfaceGlyph(unicode, "⇥", "Tab")
	sep := interfaceGlyph(unicode, " · ", " | ")
	f := promptFrame{title: "PROMPT", placeholder: "Ask anything...", style: cyan, hints: enter + ": send"}
	if prompt != inputPrompt && prompt != planInputPrompt && prompt != skillPlanInputPrompt {
		return promptFrame{title: "INPUT", style: cyan}
	}
	artifactHint := ""
	switch {
	case hasArtifact && prompt == planInputPrompt:
		artifactHint = "Alt+P: plan"
	case hasArtifact && prompt == skillPlanInputPrompt:
		artifactHint = "Alt+P: draft"
	}
	if artifactHint != "" && !(s.Status == session.StatusRunning || s.Status == session.StatusWaitingForApproval) {
		f.hints += sep + artifactHint
	}
	busy := s.Status == session.StatusRunning || s.Status == session.StatusWaitingForApproval
	switch {
	case busy && s.CurrentTask == "/compact":
		f = promptFrame{title: "QUEUE", placeholder: "Add another task...", style: magenta, hints: tab + ": queue" + sep + "^C: cancel"}
	case busy:
		f = promptFrame{title: "STEER", placeholder: "Guide the current task...", style: yellow, hints: enter + ": steer" + sep + tab + ": queue" + sep + "^C: cancel"}
		if artifactHint != "" {
			f.hints += sep + artifactHint
		}
		if s.Status == session.StatusWaitingForApproval {
			f.hints += sep + "Esc: review"
		}
	}
	if line := strings.TrimSpace(draft); strings.HasPrefix(line, "/") {
		action := "send"
		if busy {
			action = "steer"
		}
		if parseSlashCommand(line).spec != nil {
			action = "command"
		}
		f.hints = enter + ": " + action
		if len(slashSuggestions(draft)) > 0 {
			f.hints += sep + tab + ": complete"
		}
		if busy {
			f.hints += sep + "^C: cancel"
		}
	}
	return f
}

// Fit whole key bindings, keeping their original order.
func (f promptFrame) hintLine(width int, unicode bool) string {
	sep := interfaceGlyph(unicode, " · ", " | ")
	line := ""
	for _, hint := range strings.Split(f.hints, sep) {
		next := joinFields(sep, line, hint)
		if visibleWidth(next) <= width {
			line = next
		}
	}
	return line
}

func (p panelFields) badges(short int, color bool) []string {
	var badges []string
	if p.autoreview {
		badges = append(badges, autoreviewBadge(color))
	}
	if p.remote {
		name := "REMOTE"
		if short >= 2 {
			name = "RMT"
		}
		badges = append(badges, panelStyle("["+name+"]", cyan+bold, color))
	}
	if p.mode != "" {
		badges = append(badges, panelStyle("["+shortenModeLabel(p.mode, short >= 1)+"]", magenta+bold, color))
	}
	return badges
}

func (f *promptFrame) layout(p panelFields, width int, unicode, color, focused bool) {
	line := interfaceGlyph(unicode, "─", "-")
	borderStyle := gray
	if focused {
		borderStyle = cyan
	}
	border := func(s string) string { return panelStyle(s, borderStyle, color) }
	left := border(interfaceGlyph(unicode, "╭─ ", "+- ")) + panelStyle(f.title, f.style+bold, color) + " "
	right := border(interfaceGlyph(unicode, "─╮", "-+"))
	var badges []string
	for level := 0; level <= 2; level++ {
		badges = p.badges(level, color)
		tags := strings.Join(badges, " ")
		if tags != "" {
			tags = " " + tags + " "
		}
		n := width - visibleWidth(left+tags+right)
		if n >= 0 {
			f.header = []string{left + border(strings.Repeat(line, n)) + tags + right}
			break
		}
	}
	if len(f.header) == 0 {
		f.header = []string{truncateDiffLine(left, width-2, unicode) + border(strings.Repeat(line, max(0, width-visibleWidth(left)-2))) + right}
		row := ""
		for _, badge := range badges {
			next := joinFields(" ", row, badge)
			if row != "" && visibleWidth(next) > width {
				f.header = append(f.header, row)
				row = badge
			} else {
				row = next
			}
		}
		if row != "" {
			f.header = append(f.header, truncateDiffLine(row, width, unicode))
		}
	}
	f.side = border(interfaceGlyph(unicode, "│", "|"))
	f.bottom = border(interfaceGlyph(unicode, "╰", "+") + strings.Repeat(line, width-2) + interfaceGlyph(unicode, "╯", "+"))
}

func (f promptFrame) body(content string, width int) string {
	return f.side + " " + content + strings.Repeat(" ", max(0, width-3-visibleWidth(content))) + f.side
}

func (p panelFields) modelInfo(unicode, color bool) string {
	return joinFields(panelStyle(statusSeparator(unicode), gray, color), p.model, panelStyle(p.thinking, magenta, color))
}

func (p panelFields) executionRow(message string, width int, unicode, color bool) string {
	info := p.modelInfo(unicode, color)
	space := width - visibleWidth(message)
	if info == "" || space < 5 {
		return truncateDiffLine(message, width, unicode)
	}
	budget := space - 2
	if visibleWidth(info) > budget && p.model != "" {
		room := budget - visibleWidth(p.thinking) - visibleWidth(statusSeparator(unicode))
		if p.thinking != "" && room >= 3 {
			p.model = truncateDiffLine(p.model, room, unicode)
			info = p.modelInfo(unicode, color)
		} else {
			info = p.model
		}
	}
	info = truncateDiffLine(info, budget, unicode)
	return message + strings.Repeat(" ", space-visibleWidth(info)) + info
}
