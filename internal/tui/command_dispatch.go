package tui

import (
	"fmt"
	"strings"

	"qcode/internal/session"
)

type commandResult uint8

const (
	commandHandled commandResult = iota
	commandExit
)

type commandPresentation uint8

const (
	commandEcho          commandPresentation = iota // Reset to the live tail; literal/sync prompts echo here, recognized commands never do.
	commandQuiet                                    // Keep the viewport position.
	commandPreserveDraft                            // Also keep the draft and remote login panel.
)

type commandMatch uint8

const (
	commandFields commandMatch = iota // A complete command token followed by whitespace or end of line.
	commandExact
	commandSpace
	commandSpaceOrTab
)

type commandInvocation struct {
	spec   *slashCommand
	line   string
	fields []string
}

func (c commandInvocation) argument() string {
	return strings.TrimSpace(c.line[len(c.fields[0]):])
}

func lookupSlashCommand(name string) *slashCommand {
	for i := range slashCommands {
		if slashCommands[i].name == name {
			return &slashCommands[i]
		}
	}
	return nil
}

// parseSlashCommand matches executable forms on a trimmed line. Help can
// accept case-insensitive names, whereas execution keeps prompts literal.
func parseSlashCommand(line string) commandInvocation {
	if !strings.HasPrefix(line, "/") {
		return commandInvocation{}
	}
	fields := strings.Fields(line)
	name := fields[0]
	spec := lookupSlashCommand(name)
	if spec == nil {
		return commandInvocation{}
	}
	if spec.aliasFor != "" {
		spec = lookupSlashCommand(spec.aliasFor)
	}
	if line != name {
		switch spec.match {
		case commandExact:
			return commandInvocation{}
		case commandSpace:
			if line[len(name)] != ' ' {
				return commandInvocation{}
			}
		case commandSpaceOrTab:
			if line[len(name)] != ' ' && line[len(name)] != '\t' {
				return commandInvocation{}
			}
		}
	}
	return commandInvocation{spec: spec, line: line, fields: fields}
}

func (c commandInvocation) presentation() commandPresentation {
	if c.spec == nil {
		return commandEcho
	}
	return c.spec.presentation
}

func remoteCommandRestricted(line string) bool {
	// Keep the legacy prefix guard, including unrecognized /remote-prefixed
	// inputs. Registered local-only commands use their exact terminal match.
	if strings.HasPrefix(line, "/remote") {
		return true
	}
	invocation := parseSlashCommand(line)
	if invocation.spec == nil {
		return false
	}
	if invocation.spec.localOnly {
		return true
	}
	// Only restrict forms that open a terminal selector. Browser settings
	// and explicit model, agent and session selections remain available.
	args := invocation.fields[1:]
	switch invocation.spec.name {
	case "/compact", "/todo":
		return len(args) == 1 && args[0] == "show"
	case "/model", "/skill", "/tool", "/statusline", "/autoreview", "/resume":
		return len(args) == 0
	case "/agent":
		switch len(args) {
		case 0:
			return true
		case 1:
			return args[0] == "new" || args[0] == "list" || args[0] == "allow-models"
		case 2:
			return args[0] == "close"
		}
	}
	return false
}

// commandReportPages builds multi-page read-only local reports (such as /diff).
func (u *UI) commandReportPages(cmd commandInvocation) ([]reportPage, int) {
	if cmd.spec.name != "/diff" {
		return nil, 0
	}
	number, ok := parseDiffArgs(cmd.fields)
	if !ok {
		return nil, 0
	}
	diffs := u.view.responseWriter.StoredDiffs()
	total := len(diffs)
	if total == 0 {
		return nil, 0
	}
	if number == 0 {
		number = total
	}
	if number < 1 || number > total {
		return nil, 0
	}
	u.view.mu.Lock()
	unicode := u.view.unicode
	u.view.mu.Unlock()
	color := u.view.ColorEnabled()
	pages := make([]reportPage, total)
	for i, diff := range diffs {
		pages[i] = reportPage{
			title: fmt.Sprintf("Diff %d/%d", i+1, total),
			body:  renderDiffReport(diff, i+1, unicode, color),
		}
	}
	return pages, number - 1
}

// commandReport handles successful read-only local queries only. Leave
// malformed or unavailable requests to their regular command handlers.
func (u *UI) commandReport(cmd commandInvocation) (string, string) {
	args := cmd.fields[1:]
	switch cmd.spec.name {
	case "/help":
		if len(args) == 0 {
			return "Help", strings.Join(commandList(u.view.ColorEnabled()), "\n")
		}
		if len(args) == 1 {
			if spec, ok := findSlashCommand(args[0]); ok {
				return "Help", strings.Join(commandDetails(spec, u.view.ColorEnabled()), "\n")
			}
		}
	case "/usage":
		if len(args) == 0 {
			if report := u.usageReport(); report != "" {
				return "Usage", report
			}
		}
	case "/coffee":
		if len(args) == 0 {
			return "Coffee", coffeeMessage(u.view.unicode, false)
		}
	case "/dirs":
		if settings, ok := u.runner.(session.DirectorySettings); ok && len(args) == 0 {
			return "Working directories", u.directoryReport(settings)
		}
	case "/interactive":
		if ctrl, ok := u.runner.(interactiveController); ok && len(args) == 0 {
			return "Interactive", interactiveReport(ctrl)
		}
	case "/statusline":
		if len(args) == 1 && strings.EqualFold(args[0], "show") {
			return "Statusline", u.statuslineReport()
		}
	case "/maxsteps":
		if ctrl, ok := u.runner.(maxStepsController); ok && len(args) == 0 {
			if u.manager != nil {
				if s, err := u.manager.Summary(u.activeAgent); err == nil && s.Status == session.StatusClosing {
					return "", ""
				}
			}
			return "Step limit", fmt.Sprintf("Max steps: %d", ctrl.MaxSteps())
		}
	case "/parallel":
		if len(args) == 0 {
			return "Parallelism", fmt.Sprintf("Parallel calls per local batch: %d", u.Parallel.Limit())
		}
	case "/autoreview":
		if len(args) == 1 && args[0] == "runs" && (u.manager == nil || u.activeAgent == "" || u.activeAgent == "main") {
			return "Autoreview", u.autoreviewCtrl().runsReport()
		}
	case "/agent":
		if u.manager != nil && (len(args) == 2 || len(args) == 3) && args[0] == "allow-models" && args[1] == "list" {
			provider := ""
			if len(args) == 3 {
				var ok bool
				provider, ok = u.resolveProviderID(args[2], u.availableProviderNames())
				if !ok {
					return "", ""
				}
			}
			return "Allowed models", u.allowedReport(provider)
		}
	}
	return "", ""
}
