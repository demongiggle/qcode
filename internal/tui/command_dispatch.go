package tui

import (
	"context"
	"fmt"
	"strings"
)

type commandResult uint8

const (
	commandUnhandled commandResult = iota
	commandHandled
	commandExit
)

// dispatchCommand handles commands after UI.Run echoes the input and resets the
// page. The caller passes a trimmed line and keeps the original for the runner.
func (u *UI) dispatchCommand(ctx context.Context, line string) commandResult {
	if !strings.HasPrefix(line, "/") {
		return commandUnhandled
	}

	// These forms match the entire line; an argument changes how they are routed.
	switch line {
	case "/quit", "/exit":
		return commandExit
	case "/clear":
		u.termView().ClearVisibleTranscript()
		return commandHandled
	case "/model":
		u.chooseModel(ctx)
		return commandHandled
	case "/skill":
		u.chooseSkills()
		u.termView().DrawStatusBar()
		return commandHandled
	case "/tool":
		u.chooseTools()
		u.termView().DrawStatusBar()
		return commandHandled
	case "/new":
		u.startNewSession()
		return commandHandled
	case "/verbose":
		u.view.mu.Lock()
		u.verbose = !u.verbose
		u.view.mu.Unlock()
		u.applyVerbose()
		state := "off"
		if u.verbose {
			state = "on"
		}
		u.view.PrintSystemMessage(fmt.Sprintf("%sVerbose tracing: %s%s", dim, state, reset))
		return commandHandled
	}

	fields := strings.Fields(line)
	switch fields[0] {
	case "/help":
		u.printCommandHelp(fields[1:])
	case "/bash":
		u.runBashCommand(ctx, strings.TrimSpace(strings.TrimPrefix(line, "/bash")))
	case "/remote":
		u.handleRemoteCommand(ctx, fields)
	case "/provider":
		u.handleProviderCommand(ctx, fields)
	case "/model":
		u.setModelCommand(ctx, fields)
	case "/tool":
		u.setToolCommand(fields)
	case "/skill":
		u.setSkillCommand(fields)
	case "/agent":
		u.handleAgentCommand(ctx, fields)
	case "/learn":
		u.learn(ctx, strings.TrimSpace(strings.TrimPrefix(line, "/learn")))
	case "/diff":
		u.expandDiff(fields)
	case "/export":
		argument := strings.TrimSpace(strings.TrimPrefix(line, "/export"))
		path, exportErr := u.exportSession(argument)
		if exportErr != nil {
			u.view.PrintSystemMessage(yellow + "Export failed: " + sanitizeDiffLine(exportErr.Error(), "<ESC>") + reset)
		} else {
			u.view.PrintSystemMessage(green + "Exported session to " + sanitizeDiffLine(path, "<ESC>") + reset)
		}
	case "/maxsteps":
		u.updateMaxSteps(fields)
		u.termView().DrawStatusBar()
	case "/plan":
		u.handlePlanCommand(ctx, fields)
	case "/todo":
		u.handleTodoCommand(ctx, fields)
	case "/interactive":
		u.handleInteractiveCommand(fields)
	case "/autoreview":
		u.autoreviewCtrl().HandleCommand(ctx, fields)
	case "/skillplan":
		u.handleSkillPlanCommand(ctx, fields)
	case "/statusline":
		u.handleStatuslineCommand(fields)
	case "/theme":
		if len(fields) != 1 {
			u.view.PrintSystemMessage(yellow + "Usage: /theme" + reset)
		} else {
			u.chooseTheme()
		}
	case "/compact":
		if len(fields) == 1 {
			u.compactConversation(ctx)
		} else if len(fields) == 2 && fields[1] == "show" {
			u.showCompactedContext(ctx)
		} else {
			u.view.PrintSystemMessage(yellow + "Usage: /compact [show]" + reset)
		}
	case "/usage":
		u.handleUsageCommand(fields)
	default:
		return commandUnhandled
	}
	return commandHandled
}
