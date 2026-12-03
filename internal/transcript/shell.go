package transcript

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// ShellSummary identifies commands in the submitted script, including pipes
// and command chains. Arguments and dynamic command names stay in details.
func ShellSummary(command string) string {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return "Shell"
	}
	var names []string
	syntax.Walk(file, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if len(names) >= 5 {
			return false
		}
		if !ok || len(call.Args) == 0 {
			return true
		}
		name := path.Base(call.Args[0].Lit())
		if !commandName.MatchString(name) {
			return true
		}
		if len(call.Args) > 1 && slices.Contains(subcommands[name], call.Args[1].Lit()) {
			name += " " + call.Args[1].Lit()
		}
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
		return len(names) < 5
	})
	if len(names) == 0 {
		return "Shell"
	}
	if len(names) == 5 {
		names[4] = "…"
	}
	return "Shell · " + strings.Join(names, ", ")
}

var commandName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.+-]{0,47}$`)

// Only known subcommands become part of a label. Positional arguments
// can be paths, patterns or arbitrary user data.
var subcommands = map[string][]string{
	"git":   {"status", "diff", "log", "show", "add", "commit", "checkout", "switch", "branch", "restore", "fetch", "pull", "push", "grep", "ls-files", "rev-parse", "worktree", "merge", "rebase", "blame"},
	"go":    {"test", "build", "run", "vet", "fmt", "list", "mod", "generate", "version"},
	"cargo": {"test", "build", "check", "run", "fmt", "clippy"},
	"npm":   {"test", "run", "install", "exec"},
}
