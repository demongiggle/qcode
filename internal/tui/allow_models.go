package tui

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"qcode/internal/llm"
	"qcode/internal/settings"
)

// Allow-model selector roles for the Space cycle:
// off -> smart -> balanced -> cheap -> off.
const (
	allowRoleOff = iota
	allowRoleSmart
	allowRoleBalanced
	allowRoleCheap
)

func allowRoleName(mode int) string {
	switch mode {
	case allowRoleSmart:
		return "smart"
	case allowRoleBalanced:
		return "balanced"
	case allowRoleCheap:
		return "cheap"
	default:
		return "-"
	}
}

func allowRoleMode(role string) int {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "smart":
		return allowRoleSmart
	case "balanced":
		return allowRoleBalanced
	case "cheap":
		return allowRoleCheap
	default:
		return allowRoleOff
	}
}

func matchingAllowModelIndices(models []string, query string) []int {
	query = strings.ToLower(query)
	matches := make([]int, 0, len(models))
	for i, model := range models {
		if strings.Contains(strings.ToLower(model), query) {
			matches = append(matches, i)
		}
	}
	return matches
}

func allowModelsSelectorRows(visible int) int { return visible + filterHeaderRows }

func renderAllowModelsHeader(total, matched, allowed, width int, provider string) string {
	title := "Allowed models | " + sanitizeDiffLine(provider, "<ESC>")
	return truncateDiffLine(fmt.Sprintf("%s | Selected: %d", matchSummary(title, matched, total), allowed), width, false)
}

func renderAllowModelLine(model string, mode int, current bool, width int, color bool) string {
	marker := "  "
	if current {
		marker = "> "
	}
	role := allowRoleName(mode)
	check := " "
	if mode != allowRoleOff {
		check = "✓"
	}
	name := sanitizeDiffLine(model, "<ESC>")
	// Keep role column stable: "✓ smart    <model>"
	lineBody := fmt.Sprintf("%s %-8s %s", check, role, name)
	if width > 2 {
		lineBody = truncateDiffLine(lineBody, width-2, false)
	}
	line := marker + lineBody
	if color && current {
		line = cyan + bold + line + reset
	}
	return line
}

func renderAllowModelsSelector(out io.Writer, models []string, matches []int, selected map[int]int, current, start, visible, width int, query string, color bool, provider string) {
	allowed := 0
	for _, mode := range selected {
		if mode != allowRoleOff {
			allowed++
		}
	}
	setListFooter(out, "Space: change role | Enter: save | Up/Down: move", filterLeaveHint(query))
	printSelectorRow(out, viewHeading(renderAllowModelsHeader(len(models), len(matches), allowed, width, provider), color))
	printSelectorRow(out, filterRow(query, width, color))
	for row := 0; row < visible; row++ {
		matchIndex := start + row
		var line string
		if matchIndex >= len(matches) {
			if row == 0 && len(matches) == 0 {
				line = "  No matching models"
			} else {
				line = ""
			}
		} else {
			i := matches[matchIndex]
			line = renderAllowModelLine(models[i], selected[i], matchIndex == current, width, color)
		}
		printSelectorRow(out, line)
	}
}

func selectAllowModels(in io.Reader, out io.Writer, models []string, initial map[int]int, visible, width int, color bool, provider string) (map[int]int, bool, error) {
	if len(models) == 0 {
		return nil, false, nil
	}
	visible = selectorVisible(len(models), visible)
	selected := make(map[int]int, len(initial))
	for index, mode := range initial {
		if mode == allowRoleSmart || mode == allowRoleBalanced || mode == allowRoleCheap {
			selected[index] = mode
		}
	}
	current := 0
	start := 0
	query := ""
	matches := matchingAllowModelIndices(models, query)
	rows := allowModelsSelectorRows(visible)
	renderAllowModelsSelector(out, models, matches, selected, current, start, visible, width, query, color, provider)
	for {
		key, err := readSelectorKey(in)
		if err != nil {
			clearSelector(out, rows)
			return nil, false, err
		}
		switch key {
		case selectorResize:
			width, visible = resizeList(out, len(models), filterHeaderRows)
			rows = allowModelsSelectorRows(visible)
			start = selectorStart(current, len(matches), visible, start)
			renderAllowModelsSelector(out, models, matches, selected, current, start, visible, width, query, color, provider)
			continue
		case string([]byte{ctrlC}):
			clearSelector(out, rows)
			return nil, false, nil
		case "\x1b":
			if query != "" {
				query = ""
				matches = matchingAllowModelIndices(models, query)
				current, start = 0, 0
			} else {
				clearSelector(out, rows)
				return nil, false, nil
			}
		case "\r", "\n":
			clearSelector(out, rows)
			return selected, true, nil
		case " ":
			if len(matches) == 0 {
				continue
			}
			index := matches[current]
			switch selected[index] {
			case allowRoleOff:
				selected[index] = allowRoleSmart
			case allowRoleSmart:
				selected[index] = allowRoleBalanced
			case allowRoleBalanced:
				selected[index] = allowRoleCheap
			default:
				delete(selected, index)
			}
			replaceSelectorRow(out, rows, 0, viewHeading(renderAllowModelsHeader(len(models), len(matches), countAllowSelected(selected), width, provider), color))
			line := renderAllowModelLine(models[index], selected[index], true, width, color)
			replaceSelectorRow(out, rows, filterHeaderRows+current-start, line)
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
				renderAllowModelsSelector(out, models, matches, selected, current, start, visible, width, query, color, provider)
			} else if current != oldCurrent {
				oldIndex, index := matches[oldCurrent], matches[current]
				oldLine := renderAllowModelLine(models[oldIndex], selected[oldIndex], false, width, color)
				newLine := renderAllowModelLine(models[index], selected[index], true, width, color)
				replaceSelectorRow(out, rows, filterHeaderRows+oldCurrent-start, oldLine)
				replaceSelectorRow(out, rows, filterHeaderRows+current-start, newLine)
			}
			continue
		case string([]byte{8}), string([]byte{127}):
			if query == "" {
				continue
			}
			query = dropLastRune(query)
			matches = matchingAllowModelIndices(models, query)
			current, start = 0, 0
		case string([]byte{ctrlU}):
			query = ""
			matches = matchingAllowModelIndices(models, query)
			current, start = 0, 0
		default:
			if !printableSelectorKey(key) {
				continue
			}
			query += key
			matches = matchingAllowModelIndices(models, query)
			current, start = 0, 0
		}
		clearSelector(out, rows)
		renderAllowModelsSelector(out, models, matches, selected, current, start, visible, width, query, color, provider)
	}
}

func countAllowSelected(selected map[int]int) int {
	n := 0
	for _, mode := range selected {
		if mode != allowRoleOff {
			n++
		}
	}
	return n
}

// allowedModelsController is the optional manager capability for reading and
// updating the sub-agent allowed-models roster.
type allowedModelsController interface {
	AllowedAgentModels() []settings.AllowedAgentModel
	SetAllowedAgentModels([]settings.AllowedAgentModel)
}

func (u *UI) handleAllowModelsCommand(ctx context.Context, fields []string) {
	if len(fields) == 2 {
		u.chooseAllowProvider(ctx)
		return
	}
	if len(fields) < 3 || len(fields) > 4 {
		u.agentUsage()
		return
	}
	provider := ""
	if len(fields) == 4 {
		if fields[3] == "--all" && fields[2] == "clear" {
			provider = "*"
		} else {
			var ok bool
			provider, ok = u.resolveProviderID(fields[3], u.availableProviderNames())
			if !ok {
				u.agentUsage()
				return
			}
		}
	}
	switch fields[2] {
	case "list":
		u.listAllowModels(provider)
	case "clear":
		if provider == "" {
			provider = u.currentAllowProvider()
		}
		u.clearAllowModels(provider)
	default:
		u.agentUsage()
	}
}

func (u *UI) chooseAllowProvider(ctx context.Context) {
	if !u.activeAgentConfigurable() {
		return
	}
	for {
		names := u.availableProviderNames()
		current := u.currentAllowProvider()
		isAvailable := func(name string) bool { return u.isProviderSelectable(name, current) }
		labels := make([]string, len(names))
		disabled := make(map[string]bool, len(names))
		for i, name := range names {
			labels[i] = fmt.Sprintf("%s · %d selected", u.providerLabel(name), len(u.currentAllowedForProvider(name)))
			if !isAvailable(name) {
				labels[i] += providerNeedsSetupSuffix
				disabled[labels[i]] = true
			}
		}
		var label string
		var accepted bool
		var err error
		_ = u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
			label, accepted, err = selectOptionWithDisabled(in, u.termView().ThemedSelectorWriter(), labels, disabled, "", listWindow(u.view.height, filterHeaderRows), u.view.width, ColorEnabled(u.view.out), "provider for sub-agent models", true)
			return nil
		})
		if err != nil || !accepted {
			return
		}
		for i, candidate := range labels {
			if candidate == label {
				u.chooseAllowModels(ctx, names[i])
				break
			}
		}
		if ctx.Err() != nil {
			return
		}
	}
}

func (u *UI) currentAllowProvider() string {
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	return strings.TrimSpace(u.provider)
}

func (u *UI) currentAllowedForProvider(provider string) []settings.AllowedAgentModel {
	if u.manager == nil {
		return nil
	}
	reader, ok := u.manager.(allowedModelsController)
	if !ok {
		return nil
	}
	var out []settings.AllowedAgentModel
	for _, entry := range reader.AllowedAgentModels() {
		if entry.Provider == provider {
			out = append(out, entry)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Model != out[j].Model {
			return out[i].Model < out[j].Model
		}
		return out[i].Role < out[j].Role
	})
	return out
}

func (u *UI) listAllowModels(provider string) { u.view.PrintSystemMessage(u.allowedReport(provider)) }
func (u *UI) allowedReport(provider string) string {
	var entries []settings.AllowedAgentModel
	if provider != "" {
		entries = u.currentAllowedForProvider(provider)
	} else if reader, ok := u.manager.(allowedModelsController); ok {
		entries = reader.AllowedAgentModels()
	}
	label := u.providerLabel(provider)
	if label == "" {
		label = "all providers"
	}
	if len(entries) == 0 {
		return dim + "No allowed models for " + sanitizeDiffLine(label, "<ESC>") + ". When the complete roster is empty, sub-agents use main’s current provider and model." + reset
	}
	var lines []string
	for _, entry := range entries {
		lines = append(lines, fmt.Sprintf("  %s  %s", roleBadge(entry.Role), sanitizeDiffLine(entry.Provider+"/"+entry.Model, "<ESC>")))
	}
	return dim + "Allowed models for " + sanitizeDiffLine(label, "<ESC>") + " (" + fmt.Sprint(len(entries)) + "):" + reset + "\n" + strings.Join(lines, "\n")
}

func roleBadge(role string) string {
	switch role {
	case "smart":
		return "✓ smart   "
	case "balanced":
		return "✓ balanced"
	case "cheap":
		return "✓ cheap   "
	default:
		return "  -       "
	}
}

func (u *UI) clearAllowModels(provider string) {
	if provider == "" {
		u.view.PrintSystemMessage(yellow + "Provider is unknown." + reset)
		return
	}
	if u.manager == nil {
		u.view.PrintSystemMessage(yellow + "Agent tabs are unavailable." + reset)
		return
	}
	ctrl, ok := u.manager.(allowedModelsController)
	if !ok {
		u.view.PrintSystemMessage(yellow + "Allowed models are unavailable in this mode." + reset)
		return
	}
	reader, writer := ctrl, ctrl
	var kept []settings.AllowedAgentModel
	for _, entry := range reader.AllowedAgentModels() {
		if provider != "*" && entry.Provider != provider {
			kept = append(kept, entry)
		}
	}
	if kept == nil {
		kept = []settings.AllowedAgentModel{}
	}
	writer.SetAllowedAgentModels(kept)
	u.persistAllowModelsPreference(kept)
	u.view.PrintSystemMessage(green + "Cleared allowed models for " + sanitizeDiffLine(u.providerLabel(provider), "<ESC>") + ". When the complete roster is empty, sub-agents use main’s current provider and model." + reset)
}

func (u *UI) chooseAllowModels(ctx context.Context, provider string) {
	if !u.activeAgentConfigurable() {
		return
	}
	u.view.mu.Lock()
	runner := u.runner
	u.view.mu.Unlock()
	if provider == "" {
		u.view.PrintSystemMessage(yellow + "Provider is unknown." + reset)
		return
	}
	var models []string
	var err error
	fetchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	u.inputController.SetCancel(cancel)
	if available, hint := u.providerSetupStatus(provider); !available {
		err = fmt.Errorf("%s", hint)
	} else if provider == u.currentAllowProvider() {
		if r, ok := runner.(modelRunner); ok {
			models, err = r.ListModels(fetchCtx)
		} else {
			err = fmt.Errorf("model discovery unavailable")
		}
	} else if u.providers.factory != nil {
		var prepared llm.Provider
		prepared, _, err = u.providers.factory(fetchCtx, provider)
		if err == nil {
			if lister, ok := prepared.(llm.ModelLister); ok {
				models, err = lister.Models(fetchCtx)
			} else {
				err = fmt.Errorf("model discovery unavailable")
			}
		}
	} else {
		err = fmt.Errorf("provider preparation unavailable")
	}
	u.inputController.SetCancel(nil)
	cancel()
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		u.view.PrintSystemMessage(yellow + "Unable to discover models: " + sanitizeDiffLine(err.Error(), "<ESC>") + ". Saved selections are preserved." + reset)
	}
	missing := map[string]bool{}
	for _, entry := range u.currentAllowedForProvider(provider) {
		if !containsOption(models, entry.Model) {
			missing[entry.Model] = true
			models = append(models, entry.Model)
		}
	}
	if len(models) == 0 {
		u.view.PrintSystemMessage(dim + "No models available for " + u.providerLabel(provider) + reset)
		return
	}
	sorted := append([]string(nil), models...)
	sort.Strings(sorted)
	// Build initial selection from current roster for this provider.
	initial := make(map[int]int)
	if reader, ok := u.manager.(allowedModelsController); ok {
		byModel := map[string]string{}
		for _, entry := range reader.AllowedAgentModels() {
			if entry.Provider == provider {
				byModel[entry.Model] = entry.Role
			}
		}
		for i, name := range sorted {
			if role, exists := byModel[name]; exists {
				initial[i] = allowRoleMode(role)
			}
		}
	}
	visible := listWindow(u.view.height, filterHeaderRows)
	displayModels := append([]string(nil), sorted...)
	for i, name := range sorted {
		if missing[name] {
			displayModels[i] += " (not listed)"
		}
	}
	var selected map[int]int
	var accepted bool
	var selErr error
	_ = u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
		selected, accepted, selErr = selectAllowModels(in, u.termView().ThemedSelectorWriter(), displayModels, initial, visible, u.view.width, ColorEnabled(u.view.out), provider)
		return nil
	})
	if selErr != nil {
		if ctx.Err() == nil {
			u.view.PrintSystemMessage(yellow + "Allowed model selection failed: " + sanitizeDiffLine(selErr.Error(), "<ESC>") + reset)
		}
		return
	}
	if !accepted {
		u.view.PrintSystemMessage(dim + "Allowed model selection cancelled." + reset)
		return
	}
	var chosen []settings.AllowedAgentModel
	for index, mode := range selected {
		if mode == allowRoleOff {
			continue
		}
		if index < 0 || index >= len(sorted) {
			continue
		}
		chosen = append(chosen, settings.AllowedAgentModel{
			Provider: provider,
			Model:    sorted[index],
			Role:     allowRoleName(mode),
		})
	}
	// Merge with other providers' entries so saving for one provider keeps the rest.
	var merged []settings.AllowedAgentModel
	if reader, ok := u.manager.(allowedModelsController); ok {
		for _, entry := range reader.AllowedAgentModels() {
			if provider != "*" && entry.Provider != provider {
				merged = append(merged, entry)
			}
		}
	}
	merged = append(merged, chosen...)
	if merged == nil {
		merged = []settings.AllowedAgentModel{}
	}
	if writer, ok := u.manager.(allowedModelsController); ok {
		writer.SetAllowedAgentModels(merged)
	}
	u.persistAllowModelsPreference(merged)
	if len(chosen) == 0 {
		u.view.PrintSystemMessage(green + "Allowed models for " + sanitizeDiffLine(u.providerLabel(provider), "<ESC>") + " cleared. When the complete roster is empty, sub-agents use main’s current provider and model." + reset)
		return
	}
	sort.Slice(chosen, func(i, j int) bool { return chosen[i].Model < chosen[j].Model })
	parts := make([]string, 0, len(chosen))
	for _, entry := range chosen {
		parts = append(parts, entry.Model+"("+entry.Role+")")
	}
	u.view.PrintSystemMessage(green + "Allowed models for " + sanitizeDiffLine(u.providerLabel(provider), "<ESC>") + ": " + sanitizeDiffLine(strings.Join(parts, ", "), "<ESC>") + reset)
	u.view.PrintSystemMessage(dim + "main will call list_allow_agent_models to pick by hardness: hard->smart, routine->balanced, trivial->cheap" + reset)
}

func (u *UI) persistAllowModelsPreference(entries []settings.AllowedAgentModel) {
	preferences, main := u.runtimePreferenceTarget()
	writer := preferences.AllowedModels
	if writer == nil || !main {
		return
	}
	if err := writer.PersistAllowedAgentModels(entries); err != nil {
		u.view.PrintSystemMessage(yellow + "Changes apply to this session only; unable to persist allowed models: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
	}
}
