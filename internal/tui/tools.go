package tui

import (
	"fmt"
	"io"
	"strings"

	"qcode/internal/session"
)

// toolStatus describes a single tool's enabled/disabled state for display.
type toolStatus struct {
	name    string
	enabled bool
}

func (u *UI) chooseTools() {
	target, ok := u.beginActiveSettings()
	if !ok {
		return
	}
	runner, ok := u.runner.(toolRunner)
	if !ok {
		u.view.PrintSystemMessage(dim + "Tool selection is unavailable." + reset)
		return
	}
	names := runner.ToolNames()
	if len(names) == 0 {
		u.view.PrintSystemMessage(dim + "No tools are available." + reset)
		return
	}
	visible := listWindow(u.view.height, filterHeaderRows)
	var selection []toolStatus
	var err error
	_ = u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
		selection, err = selectTools(in, u.termView().ThemedSelectorWriter(), names, runner, visible, u.view.width, ColorEnabled(u.view.out))
		return nil
	})
	if err != nil {
		return
	}
	if selection == nil {
		u.view.PrintSystemMessage(dim + "Tool selection cancelled." + reset)
		return
	}
	enabled := 0
	if !u.applyActiveSettings(target, func(session.AgentSettings) error {
		for _, tool := range selection {
			if runner.ToolEnabled(tool.name) != tool.enabled {
				runner.ToggleTool(tool.name, tool.enabled)
			}
			if runner.ToolEnabled(tool.name) {
				enabled++
			}
		}
		return nil
	}, nil) {
		return
	}
	u.view.ShowToast(fmt.Sprintf("Tools enabled: %d of %d", enabled, len(names)))
}

func (u *UI) setToolCommand(fields []string) {
	if len(fields) != 3 || fields[2] != "on" && fields[2] != "off" {
		u.view.PrintSystemMessage(yellow + "Usage: /tool <name> <on|off>" + reset)
		return
	}
	target, ok := u.beginActiveSettings()
	if !ok {
		return
	}
	runner, ok := u.runner.(toolRunner)
	if !ok {
		u.view.PrintSystemMessage(dim + "Tool selection is unavailable." + reset)
		return
	}
	found := false
	for _, name := range runner.ToolNames() {
		if name == fields[1] {
			found = true
			break
		}
	}
	if !found {
		u.view.PrintSystemMessage(yellow + "Unknown tool: " + sanitizeDiffLine(fields[1], "<ESC>") + reset)
		return
	}
	want := fields[2] == "on"
	if !u.applyActiveSettings(target, func(session.AgentSettings) error {
		if runner.ToolEnabled(fields[1]) != want {
			runner.ToggleTool(fields[1], want)
		}
		return nil
	}, nil) {
		return
	}
	u.termView().DrawStatusBar()
	u.view.ShowToast(fmt.Sprintf("Tool %s: %s", sanitizeDiffLine(fields[1], "<ESC>"), fields[2]))
}

func selectTools(in io.Reader, out io.Writer, names []string, runner toolRunner, visible, width int, color bool) ([]toolStatus, error) {
	if len(names) == 0 {
		return nil, nil
	}
	visible = selectorVisible(len(names), visible)
	current := 0
	start := 0
	statuses := make([]toolStatus, len(names))
	for i, name := range names {
		statuses[i] = toolStatus{name: name, enabled: runner.ToolEnabled(name)}
	}
	query := ""
	matches := matchingToolIndices(statuses, query)
	rows := visible + filterHeaderRows
	renderToolSelector(out, statuses, matches, current, start, visible, width, query, color)
	for {
		key, err := readSelectorKey(in)
		if err != nil {
			clearSelector(out, rows)
			return nil, err
		}
		switch key {
		case selectorResize:
			width, visible = resizeList(out, len(names), filterHeaderRows)
			rows = visible + filterHeaderRows
			start = selectorStart(current, len(matches), visible, start)
			renderToolSelector(out, statuses, matches, current, start, visible, width, query, color)
			continue
		case string([]byte{ctrlC}):
			clearSelector(out, rows)
			return nil, nil
		case "\x1b":
			if query != "" {
				query = ""
				matches = matchingToolIndices(statuses, query)
				current, start = 0, 0
			} else {
				clearSelector(out, rows)
				return nil, nil
			}
		case "\r", "\n":
			clearSelector(out, rows)
			return statuses, nil
		case " ":
			if len(matches) == 0 {
				continue
			}
			index := matches[current]
			statuses[index].enabled = !statuses[index].enabled
			replaceSelectorRow(out, rows, filterHeaderRows+current-start, renderToolLine(statuses[index], true, width, color))
			continue
		case arrowUpSequence, arrowDownSequence, selectorPageUp, selectorPageDown:
			if len(matches) == 0 {
				continue
			}
			oldCurrent, oldStart := current, start
			switch key {
			case arrowUpSequence:
				current = (current - 1 + len(matches)) % len(matches)
				start = selectorStart(current, len(matches), visible, start)
			case arrowDownSequence:
				current = (current + 1) % len(matches)
				start = selectorStart(current, len(matches), visible, start)
			case selectorPageUp:
				current, start = selectorPage(current, start, len(matches), visible, -1)
			case selectorPageDown:
				current, start = selectorPage(current, start, len(matches), visible, 1)
			}
			if start != oldStart {
				clearSelector(out, rows)
				renderToolSelector(out, statuses, matches, current, start, visible, width, query, color)
			} else if current != oldCurrent {
				oldIndex, index := matches[oldCurrent], matches[current]
				replaceSelectorRow(out, rows, filterHeaderRows+oldCurrent-start, renderToolLine(statuses[oldIndex], false, width, color))
				replaceSelectorRow(out, rows, filterHeaderRows+current-start, renderToolLine(statuses[index], true, width, color))
			}
			continue
		case string([]byte{8}), string([]byte{127}):
			if query == "" {
				continue
			}
			query = dropLastRune(query)
			matches = matchingToolIndices(statuses, query)
			current, start = 0, 0
		case string([]byte{ctrlU}):
			query = ""
			matches = matchingToolIndices(statuses, query)
			current, start = 0, 0
		default:
			if !printableSelectorKey(key) {
				continue
			}
			query += key
			matches = matchingToolIndices(statuses, query)
			current, start = 0, 0
		}
		clearSelector(out, rows)
		renderToolSelector(out, statuses, matches, current, start, visible, width, query, color)
	}
}

func matchingToolIndices(statuses []toolStatus, query string) []int {
	query = strings.ToLower(query)
	matches := make([]int, 0, len(statuses))
	for i, tool := range statuses {
		if strings.Contains(strings.ToLower(tool.name), query) {
			matches = append(matches, i)
		}
	}
	return matches
}

func renderToolSelector(out io.Writer, statuses []toolStatus, matches []int, current, start, visible, width int, query string, color bool) {
	setListFooter(out, "Space: toggle | Enter: apply | Up/Down: move", filterLeaveHint(query))
	printSelectorRow(out, viewHeading(truncateDiffLine(matchSummary("Tools", len(matches), len(statuses)), width, false), color))
	printSelectorRow(out, filterRow(query, width, color))
	for row := 0; row < visible; row++ {
		matchIndex := start + row
		if matchIndex >= len(matches) {
			if row == 0 && len(matches) == 0 {
				printSelectorRow(out, "  No matching tools")
			} else {
				printSelectorRow(out, "")
			}
			continue
		}
		i := matches[matchIndex]
		printSelectorRow(out, renderToolLine(statuses[i], matchIndex == current, width, color))
	}
}

func renderToolLine(tool toolStatus, current bool, width int, color bool) string {
	box := "[x]"
	if !tool.enabled {
		box = "[ ]"
	}
	prefix := "  "
	if current {
		prefix = "> "
	}
	line := fmt.Sprintf("%s%s %s", prefix, box, sanitizeDiffLine(tool.name, "<ESC>"))
	if width > 0 {
		line = truncateDiffLine(line, width, false)
	}
	if color && current {
		line = cyan + line + reset
	}
	return line
}
