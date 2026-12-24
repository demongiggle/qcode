package tui

import "strings"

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
	return invocation.spec != nil && invocation.spec.localOnly
}
