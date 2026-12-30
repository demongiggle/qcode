package tui

import (
	"fmt"
	"io"
	"strings"

	"qcode/internal/session"
)

const maxAgentKnowledgeLines = 5

type agentSelectorEntry struct {
	summary   session.Summary
	knowledge string
	active    bool
}

func selectAgent(in io.Reader, out io.Writer, entries []agentSelectorEntry, current string, visible, width int, color bool) (string, bool, error) {
	if len(entries) == 0 {
		return "", false, nil
	}
	selected := 0
	for index, entry := range entries {
		if entry.summary.ID == current {
			selected = index
			break
		}
	}
	all := entries
	query := ""
	visible = selectorVisible(len(all), visible)
	for {
		start := selectorStart(selected, len(entries), visible, 0)
		rows := renderAgentSelector(out, entries, selected, start, visible, width, color, query)
		key, err := readSelectorKey(in)
		if err != nil {
			return "", false, err
		}
		if key == selectorResize {
			w, h := resetSelector(out)
			width, visible = w, max(1, (h-4)/(maxAgentKnowledgeLines+1))
			continue
		}
		clearSelector(out, rows)
		switch key {
		case "\r", "\n":
			if len(entries) > 0 {
				return entries[selected].summary.ID, true, nil
			}
		case string(ctrlC):
			return "", false, nil
		case "\x1b":
			if query == "" {
				return "", false, nil
			}
			query = ""
		case arrowUpSequence, arrowDownSequence, selectorPageUp, selectorPageDown:
			if len(entries) == 0 {
				continue
			}
			switch key {
			case arrowUpSequence:
				selected = (selected + len(entries) - 1) % len(entries)
			case arrowDownSequence:
				selected = (selected + 1) % len(entries)
			case selectorPageUp:
				selected = max(0, selected-visible)
			case selectorPageDown:
				selected = min(len(entries)-1, selected+visible)
			}
			continue
		case "\b", "\x7f":
			query = dropLastRune(query)
		case string(ctrlU):
			query = ""
		default:
			if !printableSelectorKey(key) {
				continue
			}
			query += key
		}
		entries = nil
		needle := strings.ToLower(query)
		for _, entry := range all {
			a := entry.summary
			if strings.Contains(strings.ToLower(a.ID+" "+a.Name+" "+a.Provider+"/"+a.Model+" "+entry.knowledge), needle) {
				entries = append(entries, entry)
			}
		}
		selected = 0
	}
}

func renderAgentSelector(out io.Writer, entries []agentSelectorEntry, selected, start, visible, width int, color bool, query string) int {
	setListFooter(out, "Enter: switch | Up/Down: move | PgUp/PgDn: page", filterLeaveHint(query))
	printSelectorRow(out, viewHeading(truncateDiffLine(fmt.Sprintf("Agents | Position: %d/%d", min(selected+1, len(entries)), len(entries)), width, false), color))
	printSelectorRow(out, viewHeading(truncateDiffLine(fmt.Sprintf("  %-9s %-18s %-20s %s", "ID", "Name", "Provider/model", "Status"), width, false), color))
	printSelectorRow(out, filterLine(query, width))
	rows := 3
	if len(entries) == 0 {
		printSelectorRow(out, truncateDiffLine("No matching agents", width, false))
		return rows + 1
	}
	end := min(len(entries), start+visible)
	for index := start; index < end; index++ {
		block := renderAgentEntry(entries[index], index == selected, width, color)
		for _, line := range block {
			printSelectorRow(out, line)
			rows++
		}
	}
	return rows
}

func renderAgentEntry(entry agentSelectorEntry, selected bool, width int, color bool) []string {
	marker := "  "
	if entry.active {
		marker = "* "
	}
	if selected {
		marker = "> "
	}
	status := string(entry.summary.Status)
	if entry.summary.QueueDepth > 0 {
		status += fmt.Sprintf(" (%d queued)", entry.summary.QueueDepth)
	}
	line := fmt.Sprintf("%s%-9s %-18s %-20s %s", marker,
		sanitizeDiffLine(entry.summary.ID, "<ESC>"), sanitizeDiffLine(entry.summary.Name, "<ESC>"),
		sanitizeDiffLine(entry.summary.Provider+"/"+entry.summary.Model, "<ESC>"), sanitizeDiffLine(status, "<ESC>"))
	if width > 0 {
		line = truncateDiffLine(line, width, false)
	}
	if color && selected {
		line = cyan + bold + line + reset
	}
	lines := []string{line}
	knowledge := agentKnowledgeLines(entry.knowledge, width)
	for index, value := range knowledge {
		prefix := "    "
		if index == 0 {
			prefix = "    knowledge: "
		}
		line := prefix + value
		if width > 0 {
			line = truncateDiffLine(line, width, false)
		}
		lines = append(lines, line)
	}
	return lines
}

func agentKnowledgeLines(knowledge string, width int) []string {
	knowledge = strings.ReplaceAll(knowledge, "\r\n", "\n")
	knowledge = strings.ReplaceAll(knowledge, "\r", "\n")
	parts := strings.Split(knowledge, "\n")
	if strings.TrimSpace(knowledge) == "" {
		parts = []string{"none recorded"}
	}
	if len(parts) > maxAgentKnowledgeLines {
		parts = parts[:maxAgentKnowledgeLines]
		parts[maxAgentKnowledgeLines-1] = "..."
	}
	for index, part := range parts {
		part = strings.TrimSpace(sanitizeDiffLine(part, "<ESC>"))
		if part == "" {
			part = " "
		}
		prefixWidth := len("    knowledge: ")
		if index > 0 {
			prefixWidth = len("    ")
		}
		if width > prefixWidth {
			part = truncateDiffLine(part, width-prefixWidth, false)
		}
		parts[index] = part
	}
	return parts
}
