package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"qcode/internal/redaction"
	"qcode/internal/session"
)

const (
	fullTabSwitchHint      = "Switch tabs: Ctrl+PgUp/PgDn · Alt+,/."
	asciiFullTabSwitchHint = "Switch tabs: Ctrl+PgUp/PgDn | Alt+,/."
	compactTabSwitchHint   = "Switch: Ctrl+Pg/Alt+,/."
)

func (u *UI) handleAgentCommand(ctx context.Context, fields []string) {
	if u.manager == nil {
		u.view.PrintSystemMessage(yellow + "Agent tabs are unavailable." + reset)
		return
	}
	if len(fields) == 1 || len(fields) == 2 && fields[1] == "new" {
		u.createAgent(ctx)
		return
	}
	if (len(fields) == 3 || len(fields) == 4) && fields[1] == "new" {
		thinking := ""
		if len(fields) == 4 {
			thinking = fields[3]
		}
		u.createAndSelectAgent(ctx, fields[2], thinking)
		return
	}
	switch fields[1] {
	case "list":
		if len(fields) != 2 {
			u.agentUsage()
			return
		}
		u.selectAgentList(ctx)
	case "allow-models":
		u.handleAllowModelsCommand(ctx, fields)
	case "switch":
		if len(fields) != 3 {
			u.agentUsage()
			return
		}
		if err := u.switchAgent(fields[2]); err != nil {
			u.view.PrintSystemMessage(yellow + err.Error() + reset)
		}
	case "rename":
		if len(fields) < 4 {
			u.agentUsage()
			return
		}
		if err := u.manager.Rename(fields[2], strings.Join(fields[3:], " ")); err != nil {
			u.view.PrintSystemMessage(yellow + err.Error() + reset)
			return
		}
		u.termView().DrawTabBar()
	case "cancel":
		if len(fields) != 3 {
			u.agentUsage()
			return
		}
		if err := u.manager.Cancel(fields[2]); err != nil {
			u.view.PrintSystemMessage(yellow + err.Error() + reset)
		}
	case "close":
		if len(fields) == 4 && fields[3] == "--yes" {
			if err := u.manager.Close(fields[2]); err != nil {
				u.view.PrintSystemMessage(yellow + err.Error() + reset)
				return
			}
			return
		}
		if len(fields) != 3 {
			u.agentUsage()
			return
		}
		u.closeAgent(fields[2])
	default:
		u.agentUsage()
	}
}

func (u *UI) selectAgentList(ctx context.Context) {
	list := u.displaySummaries()
	if len(list) == 0 {
		u.view.PrintSystemMessage(dim + "No agents are available." + reset)
		return
	}
	entries := make([]agentSelectorEntry, 0, len(list))
	knowledge, _ := u.manager.(interface{ AgentKnowledge(string) string })
	for _, summary := range list {
		entry := agentSelectorEntry{summary: summary, active: summary.ID == u.activeAgent}
		if knowledge != nil {
			entry.knowledge = u.view.redaction.Text(redaction.Terminal, knowledge.AgentKnowledge(summary.ID))
		}
		entries = append(entries, entry)
	}
	visible := max(1, (u.view.height-6)/(maxAgentKnowledgeLines+1))
	visible = min(len(entries), visible)
	var selected string
	var accepted bool
	var err error
	_ = u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
		selected, accepted, err = selectAgent(in, u.termView().ThemedSelectorWriter(), entries, u.activeAgent, visible, u.view.width, ColorEnabled(u.view.out))
		return nil
	})
	if err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(ctx.Err(), context.Canceled) {
			u.view.PrintSystemMessage(yellow + "Agent selection failed: " + err.Error() + reset)
		}
		return
	}
	if accepted && selected != "" {
		if err := u.switchAgent(selected); err != nil {
			u.view.PrintSystemMessage(yellow + err.Error() + reset)
		}
	}
}

func (u *UI) createAgent(ctx context.Context) {
	runner, ok := u.runner.(modelRunner)
	if !ok {
		u.view.PrintSystemMessage(yellow + "Model selection is unavailable." + reset)
		return
	}
	selected, thinking, accepted, err := u.selectAgentModel(ctx, runner)
	if err != nil {
		u.view.PrintSystemMessage(yellow + "Unable to select model: " + err.Error() + reset)
		return
	}
	if !accepted {
		u.view.PrintSystemMessage(dim + "Agent creation cancelled." + reset)
		return
	}
	u.createAndSelectAgent(ctx, selected, thinking)
}

func (u *UI) createAndSelectAgent(ctx context.Context, model, thinking string) {
	creationCtx, cancel := context.WithCancel(ctx)
	previous := u.inputController.SwapCancel(cancel)
	summary, err := u.createAgentWithProvider(creationCtx, model, thinking)
	u.inputController.SetCancel(previous)
	cancel()
	if err != nil {
		if errors.Is(err, context.Canceled) {
			u.view.PrintSystemMessage(dim + "Agent creation cancelled." + reset)
		} else {
			u.view.PrintSystemMessage(yellow + err.Error() + reset)
		}
		return
	}
	if err := u.switchAgent(summary.ID); err != nil {
		u.view.PrintSystemMessage(yellow + err.Error() + reset)
		return
	}
	u.view.PrintSystemMessage(green + "Created " + summary.ID + "." + reset)
}

func (u *UI) selectAgentModel(ctx context.Context, runner modelRunner) (string, string, bool, error) {
	fetchCtx, cancel := context.WithCancel(ctx)
	u.inputController.SetCancel(cancel)
	models, err := runner.ListModels(fetchCtx)
	u.inputController.SetCancel(nil)
	cancel()
	if errors.Is(err, context.Canceled) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	if len(models) == 0 {
		return "", "", false, fmt.Errorf("provider returned no models")
	}
	visible := listWindow(u.view.height, filterHeaderRows)
	modelQuery := ""
	for {
		var selected, nextQuery string
		var result selectorResult
		var selectErr error
		_ = u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
			selected, result, nextQuery, selectErr = selectModelWithQuery(in, u.termView().ThemedSelectorWriter(), models, u.currentModel(), modelQuery, visible, u.view.width, ColorEnabled(u.view.out))
			return nil
		})
		modelQuery = nextQuery
		if selectErr != nil || result != selectorAccepted {
			return selected, "", result == selectorAccepted, selectErr
		}
		level, selectedThinking, back, thinkingErr := u.selectThinkingLevelWithBack(ctx, runner, selected, visible)
		if thinkingErr != nil {
			return selected, "", false, thinkingErr
		}
		if back {
			continue
		}
		return selected, level, selectedThinking, nil
	}
}

func (u *UI) closeAgent(id string) {
	if id == "main" {
		u.view.PrintSystemMessage(yellow + "Main agent cannot be closed." + reset)
		return
	}
	answer, err := u.inputCtrl().readLocalPrompt("[c] Close " + sanitizeDiffLine(id, "<ESC>") + "  [l] Keep > ")
	if err != nil {
		return
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "c", "continue", "y", "yes":
	default:
		return
	}
	if err := u.manager.Close(id); err != nil {
		u.view.PrintSystemMessage(yellow + err.Error() + reset)
		return
	}
}

func (u *UI) agentUsage() {
	u.view.PrintSystemMessage(dim + "Usage: /agent [new [model [thinking]]|list|switch <id>|rename <id> <name>|cancel <id>|close <id> [--yes]|allow-models [list [provider]|clear [provider|--all]]]" + reset)
}

func (u *UI) activeAgentConfigurable() bool {
	u.view.mu.Lock()
	manager, id := u.manager, u.activeAgent
	u.view.mu.Unlock()
	return u.agentConfigurable(manager, id)
}

func (u *UI) agentConfigurable(manager AgentController, id string) bool {
	if manager == nil {
		return true
	}
	summary, err := manager.Summary(id)
	if err != nil {
		u.view.PrintSystemMessage(yellow + err.Error() + reset)
		return false
	}
	if summary.Status == session.StatusRunning || summary.Status == session.StatusWaitingForApproval || summary.Status == session.StatusClosing {
		u.view.PrintSystemMessage(yellow + fmt.Sprintf("Agent %s is %s.", summary.ID, summary.Status) + reset)
		return false
	}
	return true
}

type agentSettingsController interface {
	ConfigurationRevision(string) (uint64, error)
	ApplySettings(string, uint64, func(session.AgentSettings) error) error
}

type settingsTarget struct {
	id         string
	manager    AgentController
	configurer agentSettingsController
	revision   uint64
}

func (u *UI) beginActiveSettings() (settingsTarget, bool) {
	u.view.mu.Lock()
	target := settingsTarget{id: u.activeAgent, manager: u.manager}
	u.view.mu.Unlock()
	if target.manager != nil {
		configurer, ok := target.manager.(agentSettingsController)
		if !ok {
			u.view.PrintSystemMessage(yellow + "Agent settings are unavailable." + reset)
			return settingsTarget{}, false
		}
		revision, err := configurer.ConfigurationRevision(target.id)
		if err != nil {
			u.view.PrintSystemMessage(yellow + err.Error() + reset)
			return settingsTarget{}, false
		}
		target.configurer, target.revision = configurer, revision
	}
	return target, u.agentConfigurable(target.manager, target.id)
}

// applyActiveSettings commits to the agent and session observed before discovery
// or an interactive selector. A standalone runner has no managed prompt queue.
func (u *UI) applyActiveSettings(target settingsTarget, update func(session.AgentSettings) error, after func()) bool {
	err := func() error {
		u.settingsChangeMu.Lock()
		defer u.settingsChangeMu.Unlock()
		if p := u.persistence; p != nil {
			p.Lock()
			defer p.Unlock()
		}
		u.view.mu.Lock()
		current := u.manager == target.manager && u.activeAgent == target.id
		u.view.mu.Unlock()
		if !current {
			return ErrRemoteSessionChanged
		}
		if target.configurer != nil {
			if err := target.configurer.ApplySettings(target.id, target.revision, update); err != nil {
				return err
			}
		} else if err := update(nil); err != nil {
			return err
		}
		if after != nil {
			after()
		}
		return nil
	}()
	if err != nil {
		u.view.PrintSystemMessage(yellow + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
		return false
	}
	u.requestSessionSave()
	return true
}

// configureTarget also advances the captured revision for a guarded rollback.
func (u *UI) configureTarget(target *settingsTarget, update func() error) bool {
	if !u.applyActiveSettings(*target, func(session.AgentSettings) error { return update() }, nil) {
		return false
	}
	target.revision++
	return true
}

func (u *UI) configureActive(update func() error) bool {
	target, ok := u.beginActiveSettings()
	return ok && u.configureTarget(&target, update)
}

type agentView struct {
	id       string
	provider string
	model    string
	display  *agentDisplay
	response *MarkdownWriter
	viewport viewport
	rowCache historyRowCache
	queue    queuePanel
	todo     todoPanel
	unseen   bool
	onSkills skillChangeFunc
}

type approvalResult struct {
	selected string
	approved bool
	err      error
}

type approvalRequest struct {
	prompt func() (string, bool, error)
	result chan approvalResult
}

type agentDisplay struct {
	ui        *UI
	id        string
	history   *historyWriter
	group     *outputGroup // Guarded by ui.screenMu; never persisted.
	staged    bool
	transient bool
	details   bool
	live      *outputGroup
	preview   *outputGroup
}

func (d *agentDisplay) Write(data []byte) (int, error) {
	d.ui.view.Lock()
	defer d.ui.view.Unlock()
	return d.writeLocked(data)
}

func (d *agentDisplay) writeLocked(data []byte) (int, error) {
	originalLength := len(data)
	data = []byte(d.ui.view.redaction.Text(redaction.Terminal, string(data)))
	if bytes.ContainsRune(data, '\r') && !bytes.ContainsRune(data, '\n') {
		d.transient = visibleGroupText(data)
	}
	_, err := d.writeFilteredLocked(data)
	return originalLength, err
}

// Encoded JSON has already been filtered for its own sink. Applying terminal
// regexes here would match escaped representations and could corrupt events.
func (d *agentDisplay) WriteJSONEvent(data []byte) (int, error) {
	d.ui.view.Lock()
	defer d.ui.view.Unlock()
	return d.writeFilteredLocked(data)
}
func (d *agentDisplay) writeFilteredLocked(data []byte) (int, error) {
	return d.writeMarkedLocked(data, nil)
}

func (d *agentDisplay) writeMarkedLocked(data []byte, mark *actionMark) (int, error) {
	originalLength := len(data)
	if d.staged || d.ui.view.todoArchiving {
		// The finished-todo archival below reuses the notice path; it only
		// appends history so the outer write owns the repaint.
		_, _ = d.history.writeMarked(data, mark)
		return originalLength, nil
	}
	_, _ = d.history.writeMarked(data, mark)
	if d.id == d.ui.activeAgent {
		// Every todo mutation lands here as an activity line first, so the
		// completion check sees each transition without extra events.
		d.ui.termView().MaybeArchiveTodoLocked(d.id)
	}
	if d.ui.view.fixedInput {
		if d.ui.activeAgent == d.id {
			d.ui.termView().PaintFixedLocked(0)
		}
		return originalLength, nil
	}
	if d.ui.activeAgent == d.id && d.ui.inputController.Terminal() != nil && (!d.ui.view.statusActive || !d.ui.termView().ActiveViewportLocked().browsing) {
		_, err := d.ui.inputController.WriteTerminal([]byte(d.ui.view.ThemeOutput(string(data))))
		return originalLength, err
	}
	return originalLength, nil
}

func (d *agentDisplay) AddLine(line string) {
	d.ui.view.Lock()
	defer d.ui.view.Unlock()
	g := &outputGroup{display: d}
	// The line editor already echoed prompts in scrolling terminals.
	_, _ = d.history.Write(g.prepareLocked([]byte(line + "\n")))
}
func (d *agentDisplay) Clear() {
	d.ui.view.Lock()
	defer d.ui.view.Unlock()
	d.group = nil
	d.live = nil
	d.preview = nil
	d.transient = false
	d.history.Clear()
}
func (d *agentDisplay) Lines() []string           { return d.history.Lines() }
func (d *agentDisplay) Snapshot() historySnapshot { return d.history.Snapshot() }
func (d *agentDisplay) ExportSnapshot() historyExportSnapshot {
	return d.history.ExportSnapshot()
}

func (u *UI) watchAgentEvents(events <-chan session.Event) {
	defer close(u.agentEventsDone)
	u.reconcileClosedAgents()
	u.replayConsultationEvents()
	u.replayDelegationEvents()
	u.replaySteeringEvents()
	for event := range events {
		u.reconcileClosedAgents()
		if event.Closed {
			u.inputCtrl().QueueAgentClosures([]string{event.Agent.ID})
		}
		u.replayConsultationEvents()
		u.replayDelegationEvents()
		u.replaySteeringEvents()
		if event.Barrier != nil {
			close(event.Barrier)
			continue
		}
		if event.Closed || event.Consultation || event.Delegation {
			continue
		}
		u.handleAgentEvent(event)
	}
	u.reconcileClosedAgents()
	u.replayConsultationEvents()
	u.replayDelegationEvents()
	u.replaySteeringEvents()
}

// Every event, including barriers, reconciles durable removal state. A full
// notification buffer can lose a close event, but cannot leave a stale tab.
func (u *UI) reconcileClosedAgents() {
	source, ok := u.manager.(interface{ ClosedIDs() []string })
	if !ok {
		return
	}
	u.inputCtrl().QueueAgentClosures(source.ClosedIDs())
}

// Consultation events are replayed from the journal rather than relying on a
// potentially saturated notification channel. The cursor follows the saved UI.
func (u *UI) replayConsultationEvents() {
	source, ok := u.manager.(interface {
		ConsultationEvents(uint64) []session.ConsultationEvent
	})
	if !ok {
		return
	}
	u.view.mu.Lock()
	cursor := u.cursors.consultation
	view := u.views["main"]
	u.view.mu.Unlock()
	if view == nil {
		return
	}
	events := source.ConsultationEvents(cursor)
	for _, event := range events {
		message := fmt.Sprintf("Consultation %s (%s): %s", event.AgentID, event.RequestID, event.Status)
		if event.Elapsed > 0 {
			message += " after " + formatRunDuration(event.Elapsed)
		}
		if event.Error != "" {
			message += ": " + event.Error
		}
		var mark *actionMark
		if event.Error == "" && event.Status == "completed" {
			mark = &actionMark{Operation: "consultation", Label: view.display.actionLabel("Consultation " + event.AgentID + " completed")}
		}
		u.view.mu.Lock()
		view.display.writeEventLocked(message, mark)
		u.cursors.consultation = event.Sequence
		u.view.mu.Unlock()
	}
	if len(events) > 0 {
		u.requestSessionSave()
	}
}

// Delegation callbacks are replayed from the journal rather than relying on a
// potentially saturated notification channel. The cursor follows the saved UI.
func (u *UI) replayDelegationEvents() {
	source, ok := u.manager.(interface {
		DelegationEvents(uint64) []session.DelegationEvent
	})
	if !ok {
		return
	}
	u.view.mu.Lock()
	cursor := u.cursors.delegation
	view := u.views["main"]
	u.view.mu.Unlock()
	if view == nil {
		return
	}
	events := source.DelegationEvents(cursor)
	for _, event := range events {
		message := event.AgentID + " " + event.Status
		if event.Elapsed > 0 {
			message += " in " + formatRunDuration(event.Elapsed)
		}
		if event.CallbackBytes > 0 {
			message += fmt.Sprintf(" · callback %d bytes · session total %d bytes", event.CallbackBytes, event.TotalCallbackBytes)
		}
		var mark *actionMark
		if event.Status == "completed" {
			mark = &actionMark{Operation: "delegation", Label: view.display.actionLabel(message)}
		}
		u.view.mu.Lock()
		view.display.writeEventLocked(message, mark)
		u.cursors.delegation = event.Sequence
		u.view.mu.Unlock()
	}
	if len(events) > 0 {
		u.requestSessionSave()
	}
}

func (u *UI) handleAgentEvent(event session.Event) {
	defer u.requestSessionSave()
	u.signalUIEvent()
	u.signalPresentation()
	if !event.DirectoryChanged && event.Agent.Status == session.StatusCompleted && event.Agent.CurrentTask != "/compact" {
		u.inputCtrl().QueueModeDecision(event.Agent.ID)
	}
	u.view.mu.Lock()
	view := u.views[event.Agent.ID]
	active := u.activeAgent == event.Agent.ID
	if !event.DirectoryChanged && view != nil && !active && event.Agent.Status != session.StatusRunning {
		view.unseen = true
	}
	u.view.mu.Unlock()
	if view == nil {
		return
	}
	if active {
		u.updateActiveCancellation()
		u.termView().RepaintActive()
		// Agent.Run publishes its latest context usage before the manager emits
		// the terminal event. Refresh the footer here just as the synchronous
		// single-agent path did after each run.
		u.termView().DrawStatusBar()
	}
	u.termView().DrawTabBar()
	if event.DirectoryChanged {
		return
	}
	if event.Agent.Status == session.StatusClosing {
		return
	}
	if event.Agent.Status != session.StatusRunning && event.Agent.Status != session.StatusWaitingForApproval {
		message := string(event.Agent.Status)
		switch {
		case event.Agent.Error != "":
			if event.Agent.CurrentTask == "/compact" {
				message = "Conversation compaction failed: " + event.Agent.Error
			} else {
				message = formatAgentError(event.Agent.Error)
			}
		case event.Agent.Status == session.StatusCompleted && event.Agent.CurrentTask == "/compact":
			message = event.Agent.LastOutcome + compactHint
		case event.Agent.Status == session.StatusCompleted:
			message = formatCompletedMessage(event.Duration, time.Now(), event.OutputTokens, event.ModelDuration)
		case event.Agent.Status == session.StatusCancelled:
			message = "Cancelled"
		}
		view.display.WriteNotice(message)
	}
	if !event.Delegated && event.Agent.ID != "main" && event.Agent.Status != session.StatusRunning {
		u.notifyMain(event.Agent)
	}
	u.autoreviewCtrl().MaybeTrigger(event)
}

func (u *UI) notifyMain(summary session.Summary) {
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	view := u.views["main"]
	if view == nil {
		return
	}
	message := fmt.Sprintf("Agent %s %s", sanitizeDiffLine(summary.Name, "<ESC>"), summary.Status)
	if summary.Error != "" {
		errorMessage := sanitizeDiffLine(summary.Error, "<ESC>")
		if strings.HasPrefix(errorMessage, maxStepsNoticePrefix) {
			message = fmt.Sprintf("Agent %s: %s", sanitizeDiffLine(summary.Name, "<ESC>"), errorMessage)
		} else {
			message = fmt.Sprintf("Agent %s error: %s", sanitizeDiffLine(summary.Name, "<ESC>"), errorMessage)
		}
	}
	var mark *actionMark
	if summary.Error == "" && summary.Status == session.StatusCompleted {
		mark = &actionMark{Operation: "agent", Label: view.display.actionLabel("Agent " + summary.Name + " completed")}
	}
	view.display.writeEventLocked(message, mark)
}

func (u *UI) updateActiveCancellation() {
	if u.manager == nil {
		return
	}
	u.view.mu.Lock()
	id := u.activeAgent
	u.view.mu.Unlock()
	summary, err := u.manager.Summary(id)
	if err == nil && (summary.Status == session.StatusRunning || summary.Status == session.StatusWaitingForApproval) {
		u.inputController.SetCancel(func() { _ = u.manager.Cancel(id) })
		return
	}
	u.inputController.SetCancel(nil)
}

func (u *UI) switchAgent(id string) error {
	if u.manager == nil {
		return fmt.Errorf("agent tabs are unavailable")
	}
	summary, err := u.manager.Summary(id)
	if err != nil {
		return err
	}
	value, ok := u.manager.Runner(id)
	if !ok {
		return fmt.Errorf("unknown agent %q", id)
	}
	runner, ok := value.(Runner)
	if !ok {
		return fmt.Errorf("agent %q cannot run in the terminal", id)
	}
	u.view.mu.Lock()
	view := u.views[id]
	if view == nil {
		u.view.mu.Unlock()
		return fmt.Errorf("agent %q has no terminal view", id)
	}
	if u.activeAgent != id {
		u.view.clearToastLocked()
	}
	u.activeAgent = id
	view.unseen = false
	u.view.display = view.display
	u.view.responseWriter = view.response
	u.provider = view.provider
	u.model = summary.Model
	view.model = summary.Model
	u.runner = runner
	u.skills.onSkills = view.onSkills
	u.view.mu.Unlock()
	u.SetRunner(runner)
	u.signalPresentation()
	u.updateActiveCancellation()
	// A background tab may have finished its checklist while hidden; archive
	// it now that its runner is active so the panel is already gone.
	u.termView().MaybeArchiveTodo(id)
	u.termView().RepaintActive()
	return nil
}

func (u *UI) thinkingLabel() string {
	return thinkingLabelFor(u.runner)
}

func thinkingLabelFor(value Runner) string {
	runner, ok := value.(thinkingRunner)
	if !ok {
		return ""
	}
	if level := runner.ThinkingLevel(); level != "" {
		return level
	}
	capability := runner.ThinkingCapability()
	if capability.AlwaysOn {
		return "on"
	}
	if capability.Default != "" {
		return capability.Default
	}
	return ""
}

func (u *UI) switchRelative(direction int) {
	if u.manager == nil {
		return
	}
	list := u.displaySummaries()
	if len(list) < 2 {
		return
	}
	index := 0
	for i, item := range list {
		if item.ID == u.activeAgent {
			index = i
			break
		}
	}
	index = (index + direction + len(list)) % len(list)
	_ = u.switchAgent(list[index].ID)
}

func tabBar(summaries []session.Summary, active string, views map[string]*agentView, width int, unicodeEnabled, color bool) string {
	bar := renderTabs(summaries, active, views, unicodeEnabled, color, false)
	if width <= 0 || visibleWidth(bar) <= width {
		return withTabSwitchHint(bar, width, unicodeEnabled, color)
	}
	bar = windowedTabs(summaries, active, views, width, unicodeEnabled, color)
	if visibleWidth(bar) <= width {
		return withTabSwitchHint(bar, width, unicodeEnabled, color)
	}
	if active != "main" {
		var essential []session.Summary
		for _, summary := range summaries {
			if summary.ID == "main" || summary.ID == active {
				copy := summary
				if copy.ID == "main" {
					copy.Name = "m"
				} else {
					copy.Name = truncateDiffLine(copy.Name, max(1, width-10), unicodeEnabled)
				}
				essential = append(essential, copy)
			}
		}
		bar = renderTabs(essential, active, views, unicodeEnabled, color, false)
	}
	return withTabSwitchHint(truncateDiffLine(bar, width, unicodeEnabled), width, unicodeEnabled, color)
}

// windowedTabs keeps main pinned and fills the remaining row with a contiguous
// window around the active worker. Overflow counters make the hidden tabs and
// the direction to reach them explicit while relative switching moves the
// window along with the active agent.
func windowedTabs(summaries []session.Summary, active string, views map[string]*agentView, width int, unicodeEnabled, color bool) string {
	var main *session.Summary
	workers := make([]session.Summary, 0, len(summaries))
	activeIndex := -1
	for _, summary := range summaries {
		if summary.ID == "main" {
			copy := summary
			main = &copy
			continue
		}
		if summary.ID == active {
			activeIndex = len(workers)
		}
		workers = append(workers, summary)
	}

	start, end := 0, 0
	if activeIndex >= 0 {
		start, end = activeIndex, activeIndex+1
	}
	render := func(first, last int) string {
		return renderTabWindow(main, workers, first, last, active, views, unicodeEnabled, color)
	}
	bar := render(start, end)
	if visibleWidth(bar) > width {
		return bar
	}

	for start > 0 || end < len(workers) {
		tryLeftFirst := activeIndex >= 0 && activeIndex-start <= end-activeIndex-1
		choices := []int{1, -1}
		if tryLeftFirst {
			choices = []int{-1, 1}
		}
		expanded := false
		for _, direction := range choices {
			candidateStart, candidateEnd := start, end
			if direction < 0 {
				if start == 0 {
					continue
				}
				candidateStart--
			} else {
				if end == len(workers) {
					continue
				}
				candidateEnd++
			}
			candidate := render(candidateStart, candidateEnd)
			if visibleWidth(candidate) <= width {
				start, end, bar = candidateStart, candidateEnd, candidate
				expanded = true
				break
			}
		}
		if !expanded {
			break
		}
	}
	return bar
}

func renderTabWindow(main *session.Summary, workers []session.Summary, start, end int, active string, views map[string]*agentView, unicodeEnabled, color bool) string {
	parts := make([]string, 0, end-start+3)
	if main != nil {
		parts = append(parts, renderTabs([]session.Summary{*main}, active, views, unicodeEnabled, color, false))
	}
	if start > 0 {
		parts = append(parts, tabOverflow(start, true, unicodeEnabled, color))
	}
	if start < end {
		parts = append(parts, renderTabs(workers[start:end], active, views, unicodeEnabled, color, false))
	}
	if end < len(workers) {
		parts = append(parts, tabOverflow(len(workers)-end, false, unicodeEnabled, color))
	}
	return strings.Join(parts, " ")
}

func tabOverflow(count int, left, unicodeEnabled, color bool) string {
	marker := fmt.Sprintf("%d>", count)
	if left {
		marker = fmt.Sprintf("<%d", count)
	}
	if unicodeEnabled {
		marker = fmt.Sprintf("%d›", count)
		if left {
			marker = fmt.Sprintf("‹%d", count)
		}
	}
	if color {
		return dim + marker + reset
	}
	return marker
}

func withTabSwitchHint(bar string, width int, unicodeEnabled, color bool) string {
	if width <= 0 {
		return bar
	}
	hints := []string{compactTabSwitchHint}
	if unicodeEnabled {
		hints = append([]string{fullTabSwitchHint}, hints...)
	} else {
		hints = append([]string{asciiFullTabSwitchHint}, hints...)
	}
	for _, plainHint := range hints {
		gap := width - visibleWidth(bar) - visibleWidth(plainHint)
		if gap < 2 {
			continue
		}
		hint := plainHint
		if color {
			hint = shortcutHints(hint, color)
		}
		return bar + strings.Repeat(" ", gap) + hint
	}
	return bar
}

func renderTabs(summaries []session.Summary, active string, views map[string]*agentView, unicodeEnabled, color, compact bool) string {
	parts := make([]string, 0, len(summaries))
	for _, summary := range summaries {
		indicator := statusIndicator(summary.Status, unicodeEnabled)
		unseen := views[summary.ID] != nil && views[summary.ID].unseen
		name := sanitizeDiffLine(summary.Name, "<ESC>")
		if compact && summary.ID != "main" && summary.ID != active {
			name = ""
		} else if visibleWidth(name) > 18 {
			name = truncateDiffLine(name, 18, unicodeEnabled)
		}
		label := "[" + indicator + "]"
		if name != "" {
			label = fmt.Sprintf("[%s %s]", name, indicator)
		}
		if summary.QueueDepth > 0 {
			label = strings.TrimSuffix(label, "]") + fmt.Sprintf(" +%d]", summary.QueueDepth)
		}
		if color {
			if summary.ID == active {
				label = cyan + bold + label + reset
			} else if unseen {
				label = yellow + bold + label + reset
			} else {
				label = dim + label + reset
			}
		} else if summary.ID == active || unseen {
			marker := "*"
			if unseen {
				marker = "!"
			}
			label = marker + label
		}
		parts = append(parts, label)
	}
	return strings.Join(parts, " ")
}

func statusIndicator(status session.Status, unicodeEnabled bool) string {
	if status == session.StatusClosing {
		return "closing"
	}
	if !unicodeEnabled {
		switch status {
		case session.StatusRunning:
			return ">"
		case session.StatusWaitingForApproval:
			return "?"
		case session.StatusCompleted:
			return "+"
		case session.StatusFailed:
			return "!"
		case session.StatusCancelled:
			return "x"
		default:
			return "-"
		}
	}
	switch status {
	case session.StatusRunning:
		return "●"
	case session.StatusWaitingForApproval:
		return "?"
	case session.StatusCompleted:
		return "✓"
	case session.StatusFailed:
		return "!"
	case session.StatusCancelled:
		return "×"
	default:
		return "○"
	}
}

func (u *UI) runActiveTask(ctx context.Context, line string) error {
	if u.manager == nil {
		return u.runner.Run(ctx, line)
	}
	var err error
	images := u.inputController.draftImages(u.activeAgent)
	if host, ok := u.manager.(promptController); ok {
		observedTaskID, intent := u.inputController.SubmissionContext()
		if intent == "" {
			intent = session.IntentQueue
		}
		_, err = host.SubmitPrompt(session.PromptSubmission{AgentID: u.activeAgent, ObservedTaskID: observedTaskID, Prompt: line, Images: images, Intent: intent, Source: "terminal", Actor: "local-tui"})
	} else if len(images) > 0 {
		err = errors.New("this runner does not support image attachments")
	} else {
		_, err = u.manager.Submit(u.activeAgent, line)
	}
	if err != nil {
		u.inputCtrl().RememberDraft(line)
		u.inputController.InjectDraft(line)
		return err
	}
	if len(images) > 0 {
		u.inputController.clearImages(u.activeAgent)
		u.termView().RepaintActive()
	}
	u.recordSessionPrompt()
	u.inputController.SetInteractionDeferred(u.activeAgent, false)
	u.updateActiveCancellation()
	u.termView().DrawTaskIndicator()
	return nil
}

var _ io.Writer = (*agentDisplay)(nil)

// installStartObserver routes started prompts to their transcript. Prompts
// that steer or wait in the queue are not echoed until this fires.
func (u *UI) installStartObserver(manager AgentController) {
	if source, ok := manager.(interface {
		SetStartObserver(func(agentID, requestID, prompt string))
	}); ok {
		source.SetStartObserver(func(agentID, _, prompt string) {
			// A background tab may never have displayed the previous list.
			if runner, ok := manager.Runner(agentID); ok {
				if source, ok := runner.(todoSnapshotController); ok {
					u.termView().archivePreviousTodo(agentID, source)
				}
			}
			u.echoPrompt(agentID, prompt)
		})
	}
}

// echoLine records literal user text in an agent's transcript.
func (u *UI) echoLine(agentID, text string) {
	u.addEchoLine(agentID, text)
}

// userPromptTextStyle makes submitted prompts read as more prominent than
// assistant text without introducing a new hue. Bright white is the semantic
// code the theme transform maps to the palette's Text role, so contrast
// follows the active palette on light and dark themes alike; bold carries the
// extra prominence where the Text role matches ordinary body text.
const userPromptTextStyle = bold + brightWhite

// formatUserPromptLines marks every line of a submitted prompt with a thin
// vertical bar and one space of padding. The bar uses the semantic magenta
// code, which the theme transform maps to the palette's Accent role, so no
// color values are hardcoded here and theme switches recolor stored lines.
// With color disabled the same bar is emitted as plain text.
func formatUserPromptLines(text string, color, unicodeEnabled bool) string {
	bar := interfaceGlyph(unicodeEnabled, "│", "|")
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	// A trailing newline terminates the last line; it is not an extra line
	// of the message.
	normalized = strings.TrimSuffix(normalized, "\n")
	lines := strings.Split(normalized, "\n")
	for i, line := range lines {
		if color {
			lines[i] = reset + magenta + bold + bar + " " + reset + userPromptTextStyle + line + reset
		} else {
			lines[i] = bar + " " + line
		}
	}
	return strings.Join(lines, "\n")
}

// addEchoLine records a submitted prompt in an agent's transcript as its own
// output group, which keeps one blank line before the prompt. The following
// group supplies the blank line after it.
func (u *UI) addEchoLine(agentID, text string) {
	u.view.mu.Lock()
	display := u.view.display
	if view := u.views[agentID]; view != nil {
		display = view.display
	}
	u.view.mu.Unlock()
	if display == nil {
		return
	}
	display.AddLine(formatUserPromptLines(text, u.view.ColorEnabled(), u.view.unicode))
}

// echoPrompt records a prompt when the agent engages with it. Recognized
// slash commands are never echoed, and slash-prefixed literal prompts are
// echoed by the composer when submitted, so neither is repeated here.
// When color is enabled inline `code` spans are styled like a response while
// all other text stays verbatim; otherwise the whole prompt stays verbatim.
func (u *UI) echoPrompt(agentID, prompt string) {
	if prompt == "" || strings.HasPrefix(prompt, "/") {
		return
	}
	if !u.view.ColorEnabled() {
		u.echoLine(agentID, prompt)
		return
	}
	// Redact the raw prompt before inserting ANSI, so a secret spanning
	// markup delimiters cannot leak or break matching.
	redacted := u.view.redaction.Text(redaction.Terminal, prompt)
	rendered := renderPromptInline(redacted, true, u.view.unicode, userPromptTextStyle)
	u.addEchoLine(agentID, rendered)
}

func (u *UI) replaySteeringEvents() {
	source, ok := u.manager.(interface {
		SteeringEvents(uint64) []session.SteeringEvent
	})
	if !ok {
		return
	}
	u.view.mu.Lock()
	cursor := u.cursors.steering
	u.view.mu.Unlock()
	events := source.SteeringEvents(cursor)
	for _, event := range events {
		item := event.Input
		// Pending steering stays in the pending panel only; the transcript
		// shows it once the model has received it.
		if item.State == session.InputDelivered {
			u.echoPrompt(event.AgentID, item.Text)
		}
		message := fmt.Sprintf("Steer %s (%s/%s): %s", item.ID, item.Source, item.Actor, item.State)
		if item.ReplacedBy != "" {
			message += " by " + item.ReplacedBy
		}
		u.view.mu.Lock()
		if view := u.views[event.AgentID]; u.verbose && view != nil {
			view.display.writeEventLocked(message, &actionMark{})
		}
		u.cursors.steering = event.Sequence
		u.view.mu.Unlock()
	}
	if len(events) > 0 {
		u.signalPresentation()
		u.requestSessionSave()
	}
}

func (u *UI) displaySummaries() []session.Summary {
	summaries := redaction.Copy(u.view.redaction, redaction.Terminal, u.manager.List())
	for i := range summaries {
		summaries[i].Name = u.view.redaction.Text(redaction.Terminal, summaries[i].Name)
	}
	return summaries
}
