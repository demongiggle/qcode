package tui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"qcode/internal/redaction"
	"qcode/internal/session"
)

var (
	showDirectoriesRequest   = regexp.MustCompile(`(?i)^(?:please\s+)?(?:show(?:\s+me)?|list|what\s+are)\s+(?:(?:my|the|all|current)\s+)*working\s+(?:dirs|directories|folders)[?.]?$`)
	addDirectoryRequest      = regexp.MustCompile(`(?i)^(?:please\s+)?add\s+(?:(?:this|these|the)\s+)?(?:working\s+)?(paths?|folders?|dirs?|directory|directories)(\s*:\s*|\s+)(.+)$`)
	addToWorkingDirectory    = regexp.MustCompile(`(?i)^(?:(?:can|could|would)\s+you\s+)?(?:please\s+)?add\s+(.+?)\s+(?:to|into|as)\s+(?:(?:the|my|our|a|another|current)\s+)*working\s+(dirs?|directory|directories|folders?)(?:\s+list)?[.?!]?$`)
	labeledDirectoryPath     = regexp.MustCompile(`(?i)^(?:this|these|the)\s+(.+?)\s+(paths?|folders?|dirs?|directory|directories)$`)
	removeDirectoriesRequest = regexp.MustCompile(`(?i)^(?:please\s+)?remove\s+(?:the\s+)?working\s+(?:dirs?|directory|directories|folders?)\s*:?\s+([0-9]+(?:(?:\s*,\s*|\s+and\s+|\s+)[0-9]+)*)\.?$`)
	directorySeparator       = regexp.MustCompile(`(?i)\s*,\s*|\s+and\s+`)
)

func (u *UI) directoryLabel(path string) string {
	return sanitizeDiffLine(u.view.redaction.Text(redaction.Terminal, displayRoot(path)), "<ESC>")
}

// AgentDirectoryAdditionApprover keeps registration local even when the
// task originated in the browser. Any sandbox grant is a separate decision.
func (u *UI) AgentDirectoryAdditionApprover(id string) func(context.Context, string) (bool, error) {
	c := u.inputCtrl()
	return func(ctx context.Context, path string) (bool, error) {
		_, approved, err := c.requestLocalApproval(ctx, id, func() (string, bool, error) {
			if err := ctx.Err(); err != nil {
				return "", false, err
			}
			u.termView().ResetPage()
			u.view.PrintSystemMessage("Proposed working directory " + u.directoryLabel(path))
			line, err := c.readLocalPrompt(confirmationPrompt("Add this folder to the working directory list?", u.view.ColorEnabled()))
			if err != nil || c.SubmissionKey() == 27 {
				return "", false, err
			}
			answer := strings.TrimSpace(line)
			return "", strings.EqualFold(answer, "y") || strings.EqualFold(answer, "yes"), ctx.Err()
		})
		return approved, err
	}
}

func (u *UI) directoryError(err error) {
	if errors.Is(err, errQuestionDeferred) {
		u.view.PrintSystemMessage("Directory addition cancelled.")
		return
	}
	u.view.PrintSystemMessage(yellow + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
}

func (u *UI) handleDirsCommand(ctx context.Context, cmd commandInvocation) {
	settings, ok := u.runner.(session.DirectorySettings)
	if !ok {
		u.view.PrintSystemMessage("Working directories are unavailable.")
		return
	}
	if len(cmd.fields) == 1 {
		u.listDirectories(settings)
		return
	}
	switch cmd.fields[1] {
	case "add":
		if len(cmd.fields) >= 3 {
			pattern := inputPath(strings.TrimSpace(strings.TrimPrefix(cmd.argument(), "add")))
			u.addDirectories(ctx, settings, []string{pattern}, true, true)
			return
		}
	case "remove":
		if len(cmd.fields) >= 3 {
			u.removeDirectories(settings, strings.TrimSpace(strings.TrimPrefix(cmd.argument(), "remove")))
			return
		}
	case "clear":
		if len(cmd.fields) == 2 {
			u.changeDirectories(settings, settings.ClearWorkingDirectories)
			return
		}
	}
	u.view.PrintSystemMessage(yellow + "Usage: " + cmd.spec.usage + reset)
}

func (u *UI) removeDirectories(settings session.DirectorySettings, text string) {
	var numbers []int
	for _, arg := range strings.Fields(directorySeparator.ReplaceAllString(text, " ")) {
		n, err := strconv.Atoi(arg)
		if err != nil {
			u.view.PrintSystemMessage(yellow + "Usage: /dirs remove <number> [number...]" + reset)
			return
		}
		numbers = append(numbers, n)
	}
	if len(numbers) > 0 {
		u.changeDirectories(settings, func() error { return settings.RemoveWorkingDirectories(numbers...) })
	}
}

func (u *UI) changeDirectories(settings session.DirectorySettings, change func() error) {
	if u.configureActive(change) {
		u.listDirectories(settings)
		u.refreshDirectories()
	}
}

func (u *UI) listDirectories(settings session.DirectorySettings) {
	u.view.PrintSystemMessage(u.directoryReport(settings))
}
func (u *UI) directoryReport(settings session.DirectorySettings) string {
	cwd, dirs := settings.WorkingDirectories()
	var b strings.Builder
	fmt.Fprintf(&b, "Working directories (%d)\n", len(dirs))
	for i, path := range dirs {
		fmt.Fprintf(&b, "\n  %d  %s", i+1, u.directoryLabel(path))
		if path == cwd {
			b.WriteString(interfaceGlyph(u.view.unicode, "  ← active", "  <- active"))
		}
	}
	return b.String()
}

func (u *UI) refreshDirectories() {
	u.termView().DrawStatusBar()
	u.signalPresentation()
}

// Bare text is a local request only if the entire line identifies a
// directory or a directory pattern. Keep normal prose and files as prompts.
func (u *UI) handleDirectoryInput(ctx context.Context, line string) bool {
	settings, ok := u.runner.(session.DirectorySettings)
	if !ok || line == "" || strings.ContainsAny(line, "\r\n\x00") {
		return false
	}
	if showDirectoriesRequest.MatchString(line) {
		u.termView().ResetPage()
		u.listDirectories(settings)
		return true
	}
	if match := removeDirectoriesRequest.FindStringSubmatch(line); match != nil {
		u.termView().ResetPage()
		u.removeDirectories(settings, match[1])
		return true
	}
	if paths, explicit := requestedDirectoryPaths(line); len(paths) > 0 {
		return u.addDirectories(ctx, settings, paths, true, explicit)
	}
	path := inputPath(line)
	if strings.HasSuffix(path, "?") && strings.ContainsAny(path, " \t") && !directoryPathPrefix(path) {
		return false
	}
	return u.addDirectories(ctx, settings, []string{path}, false, false)
}

// Strip the destination before parsing an optional "this path:" prefix.
// For ambiguous prose like "add logging to the working directory", only
// handle it locally if the entire argument resolves to a directory.
func requestedDirectoryPaths(line string) ([]string, bool) {
	var argument, noun string
	explicit := false
	if match := addToWorkingDirectory.FindStringSubmatch(line); match != nil {
		argument, noun = match[1], match[2]
		line = "add " + argument
	}
	if match := addDirectoryRequest.FindStringSubmatch(line); match != nil {
		argument, noun = match[3], match[1]
		explicit = strings.Contains(match[2], ":")
	} else if labeled := labeledDirectoryPath.FindStringSubmatch(argument); labeled != nil {
		// "this ../foo folder" puts the label after the path.
		argument, noun = labeled[1], labeled[2]
	}
	if argument == "" {
		return nil, false
	}
	paths := []string{argument}
	if strings.HasSuffix(strings.ToLower(noun), "s") {
		paths = directorySeparator.Split(argument, -1)
	}
	for i := range paths {
		paths[i] = inputPath(paths[i])
	}
	return paths, explicit || directoryPathPrefix(paths[0])
}

func directoryPathPrefix(path string) bool {
	slash := filepath.ToSlash(path)
	return filepath.IsAbs(path) || strings.HasPrefix(slash, "~/") || strings.HasPrefix(slash, "./") || strings.HasPrefix(slash, "../")
}

func (u *UI) addDirectories(ctx context.Context, settings session.DirectorySettings, patterns []string, requested, reportMissing bool) bool {
	var paths []string
	seen := make(map[string]bool)
	preview := !requested || len(patterns) > 1
	for _, pattern := range patterns {
		preview = preview || strings.ContainsAny(pattern, "*?[")
		matches, err := settings.ExpandWorkingDirectories(pattern)
		if err != nil {
			if !reportMissing {
				return false
			}
			u.directoryError(err)
			return true
		}
		for _, path := range matches {
			if !seen[path] {
				seen[path] = true
				paths = append(paths, path)
			}
		}
	}
	u.termView().ResetPage()
	if len(paths) == 0 {
		u.view.PrintSystemMessage("Already registered.")
		return true
	}
	target, ok := u.beginActiveSettings()
	if !ok {
		return true
	}
	if preview && !u.confirmDirectories(paths) {
		u.view.PrintSystemMessage("Directory addition cancelled.")
		return true
	}
	commit, err := settings.PrepareDirectoryAddition(ctx, paths, func(ctx context.Context, requested, proposed string) (string, bool, error) {
		defer u.inputCtrl().SetPrompt(u.currentInputPrompt())
		return u.ApproveDirectory(ctx, requested, proposed)
	})
	if err != nil {
		u.directoryError(err)
		return true
	}
	if u.applyActiveSettings(target, func(session.AgentSettings) error { return commit() }, nil) {
		_, dirs := settings.WorkingDirectories()
		var b strings.Builder
		for _, path := range paths {
			fmt.Fprintf(&b, "Added %s\n", u.directoryLabel(path))
		}
		b.WriteString(directoryCount(len(dirs)))
		u.view.PrintSystemMessage(b.String())
		u.refreshDirectories()
	}
	return true
}

func directoryCount(n int) string {
	if n == 1 {
		return "1 working directory"
	}
	return fmt.Sprintf("%d working directories", n)
}

func (u *UI) confirmDirectories(paths []string) bool {
	accepted := false
	_ = u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
		out := sessionPickerWriter{u}
		unicode := u.view.unicode
		title := "Add " + directoryCount(len(paths)) + "?"
		hint := interfaceGlyph(unicode, "Enter to add · Esc to cancel", "Enter to add | Esc to cancel")
		start := 0
		for {
			width, height := u.commandViewSize()
			var rows []string
			for _, path := range paths {
				rows = append(rows, strings.Split(wrapANSIWithPrefix("  ", u.directoryLabel(path), width), "\n")...)
			}
			// On short screens the command footer can carry the controls.
			headers := []string{title, ""}
			if height < 4 {
				headers = headers[:max(0, height-2)]
			}
			visible := min(len(rows), max(1, height-len(headers)-1))
			scroll := ""
			if visible < len(rows) {
				scroll = "PgUp/PgDn: scroll"
			}
			setListFooter(out, scroll, "Enter: add | Esc: cancel")
			start = min(start, len(rows)-visible)
			lines := append(headers, rows[start:start+visible]...)
			if len(lines) < height {
				lines = append(lines, hint)
			}
			paintSessionRows(out, append(lines, make([]string, max(0, height-len(lines)))...), width, unicode)
			key, err := readSelectorKey(in)
			if err != nil {
				return err
			}
			switch key {
			case "\r", "\n":
				accepted = true
				return nil
			case "\x1b", string(ctrlC):
				return nil
			case selectorPageUp, arrowUpSequence:
				start = max(0, start-visible)
			case selectorPageDown, arrowDownSequence:
				start = min(len(rows)-visible, start+visible)
			}
		}
	})
	return accepted
}
