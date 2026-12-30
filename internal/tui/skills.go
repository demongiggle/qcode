package tui

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"qcode/internal/prompt"
	"qcode/internal/redaction"
	"qcode/internal/session"
)

// Skill selector modes for the three-state Space cycle:
// off -> lazy -> always-load -> off.
const (
	skillOff = iota
	skillLazy
	skillAlways
)

func (u *UI) chooseSkills() {
	target, ok := u.beginActiveSettings()
	if !ok {
		return
	}
	u.view.PrintSystemMessage(u.skillLocationHint(ColorEnabled(u.view.out)))
	if !u.ensureSkillCatalog() {
		return
	}
	runner := u.runner
	if runner == nil || len(u.skills.items) == 0 {
		u.view.PrintSystemMessage(dim + "No workspace skills are available." + reset)
		return
	}
	initial := make(map[int]int)
	if selectedRunner, ok := runner.(selectedSkillsRunner); ok {
		modes := make(map[string]int)
		for _, skill := range selectedRunner.SelectedSkills() {
			if skill.AlwaysLoad {
				modes[skill.Name] = skillAlways
			} else {
				modes[skill.Name] = skillLazy
			}
		}
		for i, skill := range u.skills.items {
			if mode, found := modes[skill.Name]; found {
				initial[i] = mode
			}
		}
	}
	u.view.PrintSystemMessage(formatSkillSelectionModes("Currently enabled", selectedSkillNames(u.skills.items, initial), alwaysSkillNames(u.skills.items, initial), u.view.width, u.view.unicode, ColorEnabled(u.view.out), dim))
	var names, alwaysNames []string
	var summaries []prompt.SkillSummary
	var accepted bool
	var err error
	visible := listWindow(u.view.height, filterHeaderRows+skillFooterLines)
	src := skillContextSourceFromRunner(runner, u.skills.items)
	_ = u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
		names, alwaysNames, summaries, accepted, err = selectSkills(in, u.termView().ThemedSelectorWriter(), redaction.Copy(u.view.redaction, redaction.Terminal, u.skills.items), initial, visible, u.view.width, ColorEnabled(u.view.out), u.view.unicode, src)
		return nil
	})
	if err != nil {
		return
	}
	if !accepted {
		u.view.PrintSystemMessage(dim + "Skill selection cancelled." + reset)
		return
	}
	// Resolve displayed selections against original skill metadata,
	// preserving size/autoload flags and applying the chosen modes.
	byName := make(map[string]prompt.SkillSummary, len(u.skills.items))
	for _, skill := range u.skills.items {
		byName[skill.Name] = skill
	}
	alwaysSet := map[string]bool{}
	for _, name := range alwaysNames {
		alwaysSet[name] = true
	}
	summaries = nil
	for _, name := range names {
		summary, found := byName[name]
		if !found {
			continue
		}
		summary.AlwaysLoad = alwaysSet[name]
		summaries = append(summaries, summary)
	}
	bodies, failedAlways := u.loadAlwaysBodies(alwaysNames)
	if len(failedAlways) > 0 {
		failedSet := make(map[string]bool, len(failedAlways))
		var msgs []string
		for _, fail := range failedAlways {
			failedSet[fail.name] = true
			msgs = append(msgs, fmt.Sprintf("%s (%s)", fail.name, sanitizeDiffLine(fail.err.Error(), "<ESC>")))
		}
		u.view.PrintSystemMessage(yellow + "Cannot load always skills, keeping them lazy: " + strings.Join(msgs, "; ") + reset)
		keptAlways := alwaysNames[:0]
		for _, name := range alwaysNames {
			if !failedSet[name] {
				keptAlways = append(keptAlways, name)
			}
		}
		alwaysNames = keptAlways
		for i := range summaries {
			if failedSet[summaries[i].Name] {
				summaries[i].AlwaysLoad = false
			}
		}
	}
	if !u.applySkillSelection(target, runner, names, alwaysNames, summaries, bodies) {
		return
	}
	u.view.confirmSkillSelection(names, alwaysNames)
}

func (u *UI) setSkillCommand(fields []string) {
	target, ok := u.beginActiveSettings()
	if !ok {
		return
	}
	if !u.ensureSkillCatalog() {
		return
	}
	runner := u.runner
	if runner == nil {
		u.view.PrintSystemMessage(dim + "Skill selection is unavailable." + reset)
		return
	}
	names, alwaysNames, summaries, err := resolveSkillSelection(u.skills.items, strings.Split(strings.Join(fields[1:], " "), ","))
	if err != nil {
		u.view.PrintSystemMessage(yellow + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
		return
	}
	bodies, failedAlways := u.loadAlwaysBodies(alwaysNames)
	if len(failedAlways) > 0 {
		failedSet := make(map[string]bool, len(failedAlways))
		var msgs []string
		for _, fail := range failedAlways {
			failedSet[fail.name] = true
			msgs = append(msgs, fmt.Sprintf("%s (%s)", fail.name, sanitizeDiffLine(fail.err.Error(), "<ESC>")))
		}
		u.view.PrintSystemMessage(yellow + "Cannot load always skills, keeping them lazy: " + strings.Join(msgs, "; ") + reset)
		keptAlways := alwaysNames[:0]
		for _, name := range alwaysNames {
			if !failedSet[name] {
				keptAlways = append(keptAlways, name)
			}
		}
		alwaysNames = keptAlways
		for i := range summaries {
			if failedSet[summaries[i].Name] {
				summaries[i].AlwaysLoad = false
			}
		}
	}
	if !u.applySkillSelection(target, runner, names, alwaysNames, summaries, bodies) {
		return
	}
	u.termView().DrawStatusBar()
	u.view.confirmSkillSelection(names, alwaysNames)
}

func (v *TerminalView) confirmSkillSelection(names, always []string) {
	message := formatSkillSelectionModes("Skills enabled", names, always, 0, v.unicode, false, green)
	// Keep detailed selections readable when the list would be cut off.
	v.mu.Lock()
	width := v.width
	v.mu.Unlock()
	if len(names) > 1 && visibleWidth(message)+visibleWidth(v.toastPrefix()) > width {
		v.PrintSystemMessage(green + message + reset)
		return
	}
	v.ShowToast(message)
}

func resolveSkillSelection(catalog []prompt.SkillSummary, requested []string) (names, alwaysNames []string, summaries []prompt.SkillSummary, err error) {
	modes := make(map[string]bool, len(requested))
	byName := make(map[string]bool, len(catalog))
	for _, skill := range catalog {
		byName[skill.Name] = true
	}
	for _, raw := range requested {
		name, always := parseSkillToken(raw)
		if name == "" || (name == "none" && len(requested) == 1) {
			continue
		}
		if !byName[name] {
			return nil, nil, nil, fmt.Errorf("Unknown skill: %s", name)
		}
		modes[name] = always
	}
	for _, skill := range catalog {
		if always, selected := modes[skill.Name]; selected {
			skill.AlwaysLoad = always
			names = append(names, skill.Name)
			summaries = append(summaries, skill)
			if always {
				alwaysNames = append(alwaysNames, skill.Name)
			}
		}
	}
	return names, alwaysNames, summaries, nil
}

// parseSkillToken accepts "name" (lazy), "name!" / "name:always" /
// "name:always-load" (always), and "name:lazy" (explicit lazy).
func parseSkillToken(raw string) (string, bool) {
	token := strings.TrimSpace(raw)
	if token == "" {
		return "", false
	}
	if strings.HasSuffix(token, "!") {
		return strings.TrimSpace(strings.TrimSuffix(token, "!")), true
	}
	if name, mode, ok := strings.Cut(token, ":"); ok {
		name = strings.TrimSpace(name)
		switch strings.ToLower(strings.TrimSpace(mode)) {
		case "always", "always-load", "always_load", "on", "eager":
			return name, true
		case "lazy", "off", "":
			return name, false
		default:
			return strings.TrimSpace(token), false
		}
	}
	return token, false
}

type skillBodyFailure struct {
	name string
	err  error
}

// loadAlwaysBodies loads full SKILL.md bodies for always-load skills.
// On a batch failure with multiple skills, it retries individually so only
// the failing skill(s) downgrade to lazy instead of all always-load skills.
func (u *UI) loadAlwaysBodies(alwaysNames []string) (map[string]string, []skillBodyFailure) {
	if len(alwaysNames) == 0 {
		return nil, nil
	}
	u.view.mu.Lock()
	loader := u.skills.bodyLoader
	u.view.mu.Unlock()
	if loader == nil {
		err := fmt.Errorf("skill body loader is unavailable")
		failures := make([]skillBodyFailure, len(alwaysNames))
		for i, name := range alwaysNames {
			failures[i] = skillBodyFailure{name: name, err: err}
		}
		return nil, failures
	}
	bodies, err := loader(alwaysNames)
	if err == nil {
		return bodies, nil
	}
	if len(alwaysNames) == 1 {
		return nil, []skillBodyFailure{{name: alwaysNames[0], err: err}}
	}
	loaded := make(map[string]string, len(alwaysNames))
	var failures []skillBodyFailure
	for _, name := range alwaysNames {
		one, oneErr := loader([]string{name})
		if oneErr != nil {
			failures = append(failures, skillBodyFailure{name: name, err: oneErr})
			continue
		}
		if body, ok := one[name]; ok {
			loaded[name] = body
		} else {
			failures = append(failures, skillBodyFailure{name: name, err: fmt.Errorf("missing skill body")})
		}
	}
	return loaded, failures
}

func (u *UI) applySkillSelection(target settingsTarget, runner Runner, names, always []string, summaries []prompt.SkillSummary, bodies map[string]string) bool {
	u.view.mu.Lock()
	onSkills := u.skills.onSkills
	u.view.mu.Unlock()
	return u.applyActiveSettings(target, func(editor session.AgentSettings) error {
		standalone, ok := runner.(interface{ SetSkills([]prompt.SkillSummary) })
		if editor == nil && !ok {
			return fmt.Errorf("skill selection is unavailable")
		}
		if onSkills != nil {
			onSkills(names, always)
		}
		if editor != nil {
			editor.SetSkills(summaries, bodies)
		} else {
			standalone.SetSkills(summaries)
		}
		return nil
	}, func() { u.persistSkillsPreference(summaries) })
}

func splitSkillSelectionByScope(summaries []prompt.SkillSummary) (globalSelected, globalAlways, localSelected, localAlways []string) {
	for _, summary := range summaries {
		if summary.Local {
			localSelected = append(localSelected, summary.Name)
			if summary.AlwaysLoad {
				localAlways = append(localAlways, summary.Name)
			}
			continue
		}
		globalSelected = append(globalSelected, summary.Name)
		if summary.AlwaysLoad {
			globalAlways = append(globalAlways, summary.Name)
		}
	}
	return globalSelected, globalAlways, localSelected, localAlways
}

func persistSkillsForWorkspace(writer interface {
	PersistSelectedSkills(selected, always []string) error
	PersistWorkspaceSelectedSkills(workspace string, selected, always, localSelected, localAlways []string) error
}, workspace string, summaries []prompt.SkillSummary) error {
	globalSelected, globalAlways, localSelected, localAlways := splitSkillSelectionByScope(summaries)
	if strings.TrimSpace(workspace) != "" {
		return writer.PersistWorkspaceSelectedSkills(workspace, globalSelected, globalAlways, localSelected, localAlways)
	}
	return writer.PersistSelectedSkills(globalSelected, globalAlways)
}

func (u *UI) persistSkillsPreference(summaries []prompt.SkillSummary) {
	preferences, main := u.runtimePreferenceTarget()
	writer := preferences.Skills
	if writer == nil || !main {
		return
	}
	if err := persistSkillsForWorkspace(writer, u.root, summaries); err != nil {
		u.view.PrintSystemMessage(yellow + "Warning: unable to persist skill selection: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
	}
}

func (u *UI) skillLocationHint(color bool) string {
	locations := u.skills.locations
	if len(locations) == 0 {
		return skillLocationHint(u.root, color)
	}
	return formatSkillLocationHint(locations, color)
}

func skillLocationHint(root string, color bool) string {
	workspace := sanitizeDiffLine(displayRoot(root), "<ESC>")
	locations := []string{
		"~/.qcode/skills",
		filepath.Join(workspace, ".agents", "skills"),
		filepath.Join(workspace, ".qcode", "skills"),
	}
	return formatSkillLocationHint(locations, color)
}

func formatSkillLocationHint(locations []string, color bool) string {
	lines := make([]string, 0, len(locations)+1)
	paths := make([]string, len(locations))
	for i, location := range locations {
		paths[i] = filepath.Join(sanitizeDiffLine(location, "<ESC>"), "<name>", "SKILL.md")
	}
	if color {
		lines = append(lines, dim+"Skills are loaded from:"+reset)
		for _, location := range paths {
			lines = append(lines, "  "+cyan+location+reset)
		}
	} else {
		lines = append(lines, "Skills are loaded from:")
		for _, location := range paths {
			lines = append(lines, "  "+location)
		}
	}
	return strings.Join(lines, "\n")
}

func selectedSkillNames(skills []prompt.SkillSummary, selected map[int]int) []string {
	names := make([]string, 0, len(selected))
	for i, skill := range skills {
		if selected[i] != skillOff {
			names = append(names, skill.Name)
		}
	}
	return names
}

func alwaysSkillNames(skills []prompt.SkillSummary, selected map[int]int) []string {
	var names []string
	for i, skill := range skills {
		if selected[i] == skillAlways {
			names = append(names, skill.Name)
		}
	}
	return names
}

func skillSelectionValue(names []string) string {
	clean := make([]string, 0, len(names))
	for _, name := range names {
		clean = append(clean, sanitizeDiffLine(name, "<ESC>"))
	}
	if len(clean) == 0 {
		return "none"
	}
	return strings.Join(clean, ", ")
}

func formatSkillSelection(label string, names []string, width int, unicode, color bool, labelColor string) string {
	value := skillSelectionValue(names)
	plain := label + ": none"
	if len(names) > 0 {
		plain = fmt.Sprintf("%s (%d): %s", label, len(names), value)
	}
	if !color {
		return truncateDiffLine(plain, width, unicode)
	}
	styled := labelColor + label + reset
	if len(names) == 0 {
		styled += ": " + dim + "none" + reset
	} else {
		styled += fmt.Sprintf(" (%d): %s%s%s", len(names), cyan, value, reset)
	}
	return truncateDiffLine(styled, width, unicode)
}

func formatSkillSelectionModes(label string, names, always []string, width int, unicode, color bool, labelColor string) string {
	if len(always) == 0 {
		return formatSkillSelection(label, names, width, unicode, color, labelColor)
	}
	lazyCount := len(names) - len(always)
	plain := fmt.Sprintf("%s (lazy %d, always %d): %s", label, lazyCount, len(always), skillSelectionValue(names))
	if !color {
		return truncateDiffLine(plain, width, unicode)
	}
	styled := labelColor + label + reset + fmt.Sprintf(" (lazy %d, always %d): %s%s%s", lazyCount, len(always), cyan, skillSelectionValue(names), reset)
	return truncateDiffLine(styled, width, unicode)
}

func selectSkills(in io.Reader, out io.Writer, skills []prompt.SkillSummary, initial map[int]int, visible, width int, color, unicode bool, src skillContextSource) ([]string, []string, []prompt.SkillSummary, bool, error) {
	if len(skills) == 0 {
		return nil, nil, nil, false, nil
	}
	visible = selectorVisible(len(skills), visible)
	selected := make(map[int]int, len(initial))
	for index, mode := range initial {
		if mode == skillLazy || mode == skillAlways {
			selected[index] = mode
		}
	}
	current := 0
	start := 0
	query := ""
	matches := matchingSkillIndices(skills, query)
	rows := skillSelectorRows(visible)
	renderSkillSelector(out, skills, matches, selected, current, start, visible, width, query, color, unicode, src)
	for {
		key, err := readSelectorKey(in)
		if err != nil {
			clearSelector(out, rows)
			return nil, nil, nil, false, err
		}
		switch key {
		case selectorResize:
			width, visible = resizeList(out, len(skills), filterHeaderRows+skillFooterLines)
			rows = skillSelectorRows(visible)
			start = selectorStart(current, len(matches), visible, start)
			renderSkillSelector(out, skills, matches, selected, current, start, visible, width, query, color, unicode, src)
			continue
		case string([]byte{ctrlC}):
			clearSelector(out, rows)
			return nil, nil, nil, false, nil
		case "\x1b":
			if query != "" {
				query = ""
				matches = matchingSkillIndices(skills, query)
				current, start = 0, 0
			} else {
				clearSelector(out, rows)
				return nil, nil, nil, false, nil
			}
		case "\r", "\n":
			clearSelector(out, rows)
			names, alwaysNames, summaries := selectedSkillSummaries(skills, selected)
			return names, alwaysNames, summaries, true, nil
		case " ":
			if len(matches) == 0 {
				continue
			}
			index := matches[current]
			// Three-state cycle: off -> lazy -> always -> off.
			switch selected[index] {
			case skillOff:
				selected[index] = skillLazy
			case skillLazy:
				selected[index] = skillAlways
			default:
				delete(selected, index)
			}
			replaceSelectorRow(out, rows, 0, viewHeading(renderSkillHeader(len(skills), len(matches), selected, width), color))
			line := renderSkillLine(skills[index], selected[index], true, width, color, unicode)
			line = renderSkillLineWithScrollbar(line, current-start, start, visible, len(matches), width, unicode)
			replaceSelectorRow(out, rows, filterHeaderRows+current-start, line)
			updateSkillFooter(out, rows, visible, skills, selected, src, width, color, unicode)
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
				renderSkillSelector(out, skills, matches, selected, current, start, visible, width, query, color, unicode, src)
			} else if current != oldCurrent {
				oldIndex, index := matches[oldCurrent], matches[current]
				oldLine := renderSkillLine(skills[oldIndex], selected[oldIndex], false, width, color, unicode)
				oldLine = renderSkillLineWithScrollbar(oldLine, oldCurrent-start, start, visible, len(matches), width, unicode)
				newLine := renderSkillLine(skills[index], selected[index], true, width, color, unicode)
				newLine = renderSkillLineWithScrollbar(newLine, current-start, start, visible, len(matches), width, unicode)
				replaceSelectorRow(out, rows, filterHeaderRows+oldCurrent-start, oldLine)
				replaceSelectorRow(out, rows, filterHeaderRows+current-start, newLine)
			}
			continue
		case string([]byte{8}), string([]byte{127}):
			if query == "" {
				continue
			}
			query = dropLastRune(query)
			matches = matchingSkillIndices(skills, query)
			current, start = 0, 0
		case string([]byte{ctrlU}):
			query = ""
			matches = matchingSkillIndices(skills, query)
			current, start = 0, 0
		default:
			if !printableSelectorKey(key) {
				continue
			}
			query += key
			matches = matchingSkillIndices(skills, query)
			current, start = 0, 0
		}
		clearSelector(out, rows)
		renderSkillSelector(out, skills, matches, selected, current, start, visible, width, query, color, unicode, src)
	}
}

func selectedSkillSummaries(skills []prompt.SkillSummary, selected map[int]int) ([]string, []string, []prompt.SkillSummary) {
	var names []string
	var alwaysNames []string
	var summaries []prompt.SkillSummary
	for i, skill := range skills {
		mode := selected[i]
		if mode == skillOff {
			continue
		}
		copy := skill
		if mode == skillAlways {
			copy.AlwaysLoad = true
			alwaysNames = append(alwaysNames, skill.Name)
		} else {
			copy.AlwaysLoad = false
		}
		names = append(names, skill.Name)
		summaries = append(summaries, copy)
	}
	return names, alwaysNames, summaries
}

func matchingSkillIndices(skills []prompt.SkillSummary, query string) []int {
	query = strings.ToLower(query)
	matches := make([]int, 0, len(skills))
	for i, skill := range skills {
		if strings.Contains(strings.ToLower(skill.Name), query) || strings.Contains(strings.ToLower(skill.Description), query) {
			matches = append(matches, i)
		}
	}
	return matches
}

func renderSkillSelector(out io.Writer, skills []prompt.SkillSummary, matches []int, selected map[int]int, current, start, visible, width int, query string, color, unicode bool, src skillContextSource) {
	setListFooter(out, "Space: change mode | Enter: apply | Up/Down: move", filterLeaveHint(query))
	printSelectorRow(out, viewHeading(renderSkillHeader(len(skills), len(matches), selected, width), color))
	printSelectorRow(out, filterRow(query, width, color))
	for row := 0; row < visible; row++ {
		matchIndex := start + row
		var line string
		if matchIndex >= len(matches) {
			if row == 0 && len(matches) == 0 {
				line = "  No matching skills"
			} else {
				line = ""
			}
		} else {
			i := matches[matchIndex]
			line = renderSkillLine(skills[i], selected[i], matchIndex == current, width, color, unicode)
		}
		line = renderSkillLineWithScrollbar(line, row, start, visible, len(matches), width, unicode)
		printSelectorRow(out, line)
	}
	sep, bar, legend := renderSkillFooter(selectedSummariesForBreakdown(skills, selected), src, width, color, unicode)
	printSelectorRow(out, sep)
	printSelectorRow(out, bar)
	printSelectorRow(out, legend)
}

// skillSelectorRows counts header + list + dedicated footer region.
func skillSelectorRows(visible int) int { return visible + filterHeaderRows + skillFooterLines }

func renderSkillFooterForMap(skills []prompt.SkillSummary, selected map[int]int, src skillContextSource, width int, color, unicode bool) (sep, bar, legend string) {
	return renderSkillFooter(selectedSummariesForBreakdown(skills, selected), src, width, color, unicode)
}

func updateSkillFooter(out io.Writer, rows, visible int, skills []prompt.SkillSummary, selected map[int]int, src skillContextSource, width int, color, unicode bool) {
	sep, bar, legend := renderSkillFooterForMap(skills, selected, src, width, color, unicode)
	replaceSelectorRow(out, rows, filterHeaderRows+visible, sep)
	replaceSelectorRow(out, rows, filterHeaderRows+visible+1, bar)
	replaceSelectorRow(out, rows, filterHeaderRows+visible+2, legend)
}

func renderSkillHeader(total, matched int, selected map[int]int, width int) string {
	lazy, always := 0, 0
	for _, mode := range selected {
		if mode == skillLazy {
			lazy++
		} else if mode == skillAlways {
			always++
		}
	}
	return truncateDiffLine(fmt.Sprintf("%s | Lazy: %d | Always: %d", matchSummary("Skills", matched, total), lazy, always), width, false)
}

// skillContextSource carries the total-context inputs that stay fixed while
// the picker runs: model capacity, current remaining %, conversation/other
// tokens, and base system tokens. Selection-dependent must/lazy tokens are
// recomputed from the picker's selected map on every render.
type skillContextSource struct {
	total        int
	known        bool
	remainingPct int
	other        int
	sys          int
}

// skillContextBreakdown is one footer snapshot: prospective usage composed as
// system + must-load + lazy + other + remaining (free). When total is
// unknown there is no free segment; the bar normalizes to the known sum.
type skillContextBreakdown struct {
	sys, must, lazy, other, free, total, used int
	known                                     bool
	remainingPct                              int
}

func skillTokensForBytes(n int) int {
	if n <= 0 {
		return 0
	}
	return (n + 3) / 4
}

func skillSysTokens() int { return skillTokensForBytes(len(prompt.System)) }

func skillMustTokens(skill prompt.SkillSummary) int {
	n := skill.SizeBytes
	if n <= 0 {
		n = prompt.CatalogCharEstimate(skill)
	}
	return skillTokensForBytes(n)
}

func skillLazyTokens(skill prompt.SkillSummary) int {
	return skillTokensForBytes(prompt.CatalogCharEstimate(skill))
}

func skillSelectionTokens(selectedSummaries []prompt.SkillSummary) (must, lazy int) {
	alwaysBytes, lazyBytes, _ := prompt.ContextEstimates(prompt.System, selectedSummaries)
	return skillTokensForBytes(alwaysBytes), skillTokensForBytes(lazyBytes)
}

// skillContextSourceFromRunner snapshots total-context inputs from the active
// runner. Other (conversation/tools) is derived as used - (sys +
// current must + current lazy) so toggling in the picker moves free, not
// other.
func skillContextSourceFromRunner(runner any, skills []prompt.SkillSummary) skillContextSource {
	sys := skillSysTokens()
	ctxRunner, ok := runner.(interface {
		ContextCapacity() (int, bool)
		ContextRemaining() (int, bool, bool)
	})
	if !ok {
		return skillContextSource{sys: sys}
	}
	total, known := ctxRunner.ContextCapacity()
	remaining, knownRem, _ := ctxRunner.ContextRemaining()
	if !known || !knownRem || total <= 0 {
		return skillContextSource{sys: sys}
	}
	usedCurrent := total * (100 - remaining) / 100
	var mustCurrent, lazyCurrent int
	if selRunner, ok := runner.(selectedSkillsRunner); ok {
		mustCurrent, lazyCurrent = skillSelectionTokens(selRunner.SelectedSkills())
		_ = skills
	}
	other := usedCurrent - sys - mustCurrent - lazyCurrent
	if other < 0 {
		other = 0
	}
	if other > total {
		other = total
	}
	return skillContextSource{total: total, known: true, remainingPct: remaining, other: other, sys: sys}
}

func skillBreakdownForSelected(selectedSummaries []prompt.SkillSummary, src skillContextSource) skillContextBreakdown {
	must, lazy := skillSelectionTokens(selectedSummaries)
	if !src.known {
		sum := src.sys + must + lazy
		return skillContextBreakdown{sys: src.sys, must: must, lazy: lazy, total: sum, used: sum}
	}
	used := src.sys + must + lazy + src.other
	if used < 0 {
		used = 0
	}
	free := src.total - used
	if free < 0 {
		free = 0
	}
	remainingPct := 0
	if src.total > 0 {
		remainingPct = free * 100 / src.total
	}
	return skillContextBreakdown{sys: src.sys, must: must, lazy: lazy, other: src.other, free: free, total: src.total, used: used, known: true, remainingPct: remainingPct}
}

func selectedSummariesForBreakdown(skills []prompt.SkillSummary, selected map[int]int) []prompt.SkillSummary {
	var out []prompt.SkillSummary
	for i, skill := range skills {
		if mode := selected[i]; mode != skillOff {
			copy := skill
			copy.AlwaysLoad = mode == skillAlways
			out = append(out, copy)
		}
	}
	return out
}

// skillFooterLines is the dedicated footer region below the list:
// separator, stacked bar, legend.
const skillFooterLines = 3

func skillSeparatorLine(width int, unicode bool) string {
	if width <= 0 {
		return ""
	}
	if unicode {
		return strings.Repeat("─", width)
	}
	return strings.Repeat("-", width)
}

func skillScrollbarChar(row, start, visible, total int, unicode bool) string {
	if total <= visible || visible <= 0 {
		return ""
	}
	thumbSize := visible * visible / total
	if thumbSize < 1 {
		thumbSize = 1
	}
	if thumbSize > visible {
		thumbSize = visible
	}
	thumbStart := 0
	if total > visible {
		thumbStart = start * (visible - thumbSize) / (total - visible)
	}
	if row >= thumbStart && row < thumbStart+thumbSize {
		if unicode {
			return "┃"
		}
		return "#"
	}
	if unicode {
		return "│"
	}
	return "|"
}

func renderSkillLineWithScrollbar(line string, row, start, visible, total, width int, unicode bool) string {
	bar := skillScrollbarChar(row, start, visible, total, unicode)
	if bar == "" {
		return line
	}
	// Reserve one cell for the scrollbar so list and bar keep own regions.
	trimmed := line
	if width > 1 {
		trimmed = truncateDiffLine(line, width-1, false)
		pad := width - 1 - visibleWidth(trimmed)
		if pad > 0 {
			trimmed += strings.Repeat(" ", pad)
		}
	}
	if !unicode {
		return trimmed + bar
	}
	return trimmed + dim + bar + reset
}

// renderSkillContextBarV2 draws the total-context composition:
// system + must-load + lazy + other + remaining (free). When total is
// unknown the bar normalizes to the known sum with no free segment.
// Unicode uses distinct block elements; ASCII uses distinct letters so the
// legend works without color. Colors distinguish kinds when enabled.
func renderSkillContextBarV2(bd skillContextBreakdown, barWidth int, unicode, color bool) string {
	if barWidth < 4 {
		barWidth = 4
	}
	type seg struct {
		tokens    int
		uch, ach  string
		colorCode string
	}
	segs := []seg{
		{bd.sys, "█", "#", blue},
		{bd.must, "▓", "M", green},
		{bd.lazy, "░", "=", cyan},
	}
	if bd.known {
		segs = append(segs, seg{bd.other, "▒", "~", yellow}, seg{bd.free, "·", "-", dim})
		denom := bd.total
		if denom <= 0 {
			denom = 1
		}
		widths := make([]int, len(segs))
		assigned := 0
		for i, s := range segs {
			if s.tokens <= 0 {
				continue
			}
			w := s.tokens * barWidth / denom
			if w == 0 {
				w = 1
			}
			widths[i] = w
			assigned += w
		}
		for assigned > barWidth {
			reduced := false
			for i := len(widths) - 1; i >= 0 && assigned > barWidth; i-- {
				if widths[i] > 1 {
					widths[i]--
					assigned--
					reduced = true
				}
			}
			if !reduced {
				break
			}
		}
		var b strings.Builder
		b.WriteString("[")
		for i, s := range segs {
			ch := s.uch
			if !unicode {
				ch = s.ach
			}
			part := strings.Repeat(ch, widths[i])
			if color && widths[i] > 0 {
				part = s.colorCode + part + reset
			}
			b.WriteString(part)
		}
		empty := barWidth - assigned
		if empty > 0 {
			if unicode {
				b.WriteString(strings.Repeat(" ", empty))
			} else {
				b.WriteString(strings.Repeat(" ", empty))
			}
		}
		b.WriteString("]")
		usedText := formatSkillTokens(bd.used)
		totalText := formatSkillTokens(bd.total)
		return fmt.Sprintf("%s %s/%s (%d%% left)", b.String(), usedText, totalText, bd.remainingPct)
	}
	sum := bd.sys + bd.must + bd.lazy
	if sum <= 0 {
		sum = 1
	}
	widths := make([]int, len(segs))
	assigned := 0
	for i, s := range segs {
		if s.tokens <= 0 {
			continue
		}
		w := s.tokens * barWidth / sum
		if w == 0 {
			w = 1
		}
		widths[i] = w
		assigned += w
	}
	for assigned > barWidth {
		reduced := false
		for i := len(widths) - 1; i >= 0 && assigned > barWidth; i-- {
			if widths[i] > 1 {
				widths[i]--
				assigned--
				reduced = true
			}
		}
		if !reduced {
			break
		}
	}
	var b strings.Builder
	b.WriteString("[")
	for i, s := range segs {
		ch := s.uch
		if !unicode {
			ch = s.ach
		}
		part := strings.Repeat(ch, widths[i])
		if color && widths[i] > 0 {
			part = s.colorCode + part + reset
		}
		b.WriteString(part)
	}
	empty := barWidth - assigned
	if empty > 0 {
		b.WriteString(strings.Repeat(" ", empty))
	}
	b.WriteString("]")
	return fmt.Sprintf("%s %s (total unknown)", b.String(), formatSkillTokens(sum))
}

func formatSkillTokens(n int) string { return compactSkillCount(n, "tok") }

// renderSkillContextBar keeps the previous two-segment signature for
// existing callers/tests. It renders must+lazy stacked without a total.
func renderSkillContextBar(selected []prompt.SkillSummary, total, barWidth int, unicode bool) string {
	bd := skillBreakdownForSelected(selected, skillContextSource{sys: skillSysTokens()})
	return renderSkillContextBarV2(bd, barWidth, unicode, false)
}

func compactSkillCount(n int, unit string) string {
	if n < 1000 {
		if unit == "" {
			return fmt.Sprintf("%d", n)
		}
		return fmt.Sprintf("%d %s", n, unit)
	}
	if n < 1_000_000 {
		scaled := (n*10 + 500) / 1000
		v := fmt.Sprintf("%d", scaled/10)
		if scaled%10 != 0 {
			v += fmt.Sprintf(".%d", scaled%10)
		}
		if unit == "" {
			return v + "k"
		}
		return v + "k " + unit
	}
	scaled := (n*10 + 500000) / 1000000
	v := fmt.Sprintf("%d", scaled/10)
	if scaled%10 != 0 {
		v += fmt.Sprintf(".%d", scaled%10)
	}
	if unit == "" {
		return v + "M"
	}
	return v + "M " + unit
}

// renderSkillLegend labels every bar color/style so the stacked kinds are
// unambiguous with or without color.
func renderSkillLegend(bd skillContextBreakdown, width int, unicode, color bool) string {
	type item struct {
		label string
		tok   int
		uch   string
		ach   string
		code  string
	}
	items := []item{
		{"sys", bd.sys, "█", "#", blue},
		{"must", bd.must, "▓", "M", green},
		{"lazy", bd.lazy, "░", "=", cyan},
	}
	if bd.known {
		items = append(items, item{"other", bd.other, "▒", "~", yellow}, item{"free", bd.free, "·", "-", dim})
	}
	var b strings.Builder
	for i, it := range items {
		if i > 0 {
			b.WriteString("  ")
		}
		ch := it.uch
		if !unicode {
			ch = it.ach
		}
		sample := ch + ch
		if color {
			sample = it.code + sample + reset
		}
		fmt.Fprintf(&b, "%s %s %s", sample, it.label, formatSkillTokens(it.tok))
	}
	if bd.known {
		fmt.Fprintf(&b, "  total %s", formatSkillTokens(bd.total))
	} else {
		b.WriteString("  total unknown")
	}
	return truncateDiffLine(b.String(), width, unicode)
}

func renderSkillFooter(selected []prompt.SkillSummary, src skillContextSource, width int, color, unicode bool) (sep, bar, legend string) {
	bd := skillBreakdownForSelected(selected, src)
	barWidth := width - 2
	if barWidth < 10 {
		barWidth = 10
	}
	if barWidth > 40 {
		barWidth = 40
	}
	sep = skillSeparatorLine(width, unicode)
	if color && unicode {
		sep = dim + sep + reset
	}
	barLine := renderSkillContextBarV2(bd, barWidth, unicode, color)
	bar = truncateDiffLine(viewHeading("Context ", color)+barLine, width, unicode)
	legend = renderSkillLegend(bd, width, unicode, color)
	return sep, bar, legend
}

func formatSkillBytes(n int) string {
	if n < 1024 {
		return fmt.Sprintf("%dB", n)
	}
	if n < 1024*1024 {
		return fmt.Sprintf("%.1fk", float64(n)/1024)
	}
	return fmt.Sprintf("%.1fM", float64(n)/(1024*1024))
}

func skillModeBox(mode int, unicode bool) string {
	switch mode {
	case skillLazy:
		if unicode {
			return "☑"
		}
		return "[x]"
	case skillAlways:
		if unicode {
			return "★"
		}
		return "[*]"
	default:
		if unicode {
			return "☐"
		}
		return "[ ]"
	}
}

func renderSkillLine(skill prompt.SkillSummary, mode int, current bool, width int, color, unicode bool) string {
	box := skillModeBox(mode, unicode)
	prefix := "  "
	if current {
		prefix = "> "
	}
	name := sanitizeDiffLine(skill.Name, "<ESC>")
	description := sanitizeDiffLine(skill.Description, "<ESC>")
	suffix := ""
	if skill.Autoload {
		if mode == skillAlways {
			suffix += " (auto-always)"
		} else {
			suffix += " (auto)"
		}
	} else if mode == skillAlways {
		suffix += " (always)"
	}
	if skill.SizeBytes > 0 {
		suffix += " " + formatSkillBytes(skill.SizeBytes)
	}
	detail := strings.TrimSpace(description + suffix)
	line := fmt.Sprintf("%s%s %-18s %s", prefix, box, name, detail)
	if width > 0 {
		line = truncateDiffLine(line, width, false)
	}
	if color && current {
		line = cyan + line + reset
	}
	return line
}
