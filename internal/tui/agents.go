package tui

import (
	"bytes"
	"context"
	"encoding/json"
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
		u.printSystemMessage(yellow + "Agent tabs are unavailable." + reset)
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
			u.printSystemMessage(yellow + err.Error() + reset)
		}
	case "rename":
		if len(fields) < 4 {
			u.agentUsage()
			return
		}
		if err := u.manager.Rename(fields[2], strings.Join(fields[3:], " ")); err != nil {
			u.printSystemMessage(yellow + err.Error() + reset)
			return
		}
		u.drawTabBar()
	case "cancel":
		if len(fields) != 3 {
			u.agentUsage()
			return
		}
		if err := u.manager.Cancel(fields[2]); err != nil {
			u.printSystemMessage(yellow + err.Error() + reset)
		}
	case "close":
		if len(fields) == 4 && fields[3] == "--yes" {
			if err := u.manager.Close(fields[2]); err != nil {
				u.printSystemMessage(yellow + err.Error() + reset)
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

type agentKnowledgeReader interface {
	AgentKnowledge(string) string
}

func (u *UI) selectAgentList(ctx context.Context) {
	list := u.displaySummaries()
	if len(list) == 0 {
		u.printSystemMessage(dim + "No agents are available." + reset)
		return
	}
	entries := make([]agentSelectorEntry, 0, len(list))
	knowledge, _ := u.manager.(agentKnowledgeReader)
	for _, summary := range list {
		entry := agentSelectorEntry{summary: summary, active: summary.ID == u.activeAgent}
		if knowledge != nil {
			entry.knowledge = u.redaction.Text(redaction.Terminal, knowledge.AgentKnowledge(summary.ID))
		}
		entries = append(entries, entry)
	}
	visible := max(1, (u.height-6)/(maxAgentKnowledgeLines+1))
	visible = min(len(entries), visible)
	u.input.setRaw(true)
	u.beginRawSelector()
	selected, accepted, err := selectAgent(u.input, u.themedSelectorWriter(), entries, u.activeAgent, visible, u.width, ColorEnabled(u.out))
	u.input.setRaw(false)
	u.endRawSelector()
	if err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(ctx.Err(), context.Canceled) {
			u.printSystemMessage(yellow + "Agent selection failed: " + err.Error() + reset)
		}
		return
	}
	if accepted && selected != "" {
		if err := u.switchAgent(selected); err != nil {
			u.printSystemMessage(yellow + err.Error() + reset)
		}
	}
}

func (u *UI) createAgent(ctx context.Context) {
	runner, ok := u.runner.(modelRunner)
	if !ok {
		u.printSystemMessage(yellow + "Model selection is unavailable." + reset)
		return
	}
	selected, thinking, accepted, err := u.selectAgentModel(ctx, runner)
	if err != nil {
		u.printSystemMessage(yellow + "Unable to select model: " + err.Error() + reset)
		return
	}
	if !accepted {
		u.printSystemMessage(dim + "Agent creation cancelled." + reset)
		return
	}
	u.createAndSelectAgent(ctx, selected, thinking)
}

func (u *UI) createAndSelectAgent(ctx context.Context, model, thinking string) {
	creationCtx, cancel := context.WithCancel(ctx)
	previous := u.input.swapCancel(cancel)
	summary, err := u.createAgentWithProvider(creationCtx, model, thinking)
	u.input.setCancel(previous)
	cancel()
	if err != nil {
		if errors.Is(err, context.Canceled) {
			u.printSystemMessage(dim + "Agent creation cancelled." + reset)
		} else {
			u.printSystemMessage(yellow + err.Error() + reset)
		}
		return
	}
	if err := u.switchAgent(summary.ID); err != nil {
		u.printSystemMessage(yellow + err.Error() + reset)
		return
	}
	u.printSystemMessage(green + "Created " + summary.ID + "." + reset)
}

func (u *UI) selectAgentModel(ctx context.Context, runner modelRunner) (string, string, bool, error) {
	fetchCtx, cancel := context.WithCancel(ctx)
	u.input.setCancel(cancel)
	models, err := runner.ListModels(fetchCtx)
	u.input.setCancel(nil)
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
	visible := min(12, max(3, u.height-6))
	modelQuery := ""
	for {
		u.input.setRaw(true)
		u.beginRawSelector()
		selected, result, nextQuery, selectErr := selectModelWithQuery(u.input, u.themedSelectorWriter(), models, u.currentModel(), modelQuery, visible, u.width, ColorEnabled(u.out))
		modelQuery = nextQuery
		u.input.setRaw(false)
		u.endRawSelector()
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
		u.printSystemMessage(yellow + "Main agent cannot be closed." + reset)
		return
	}
	continued, err := u.readChoice("[c] Close " + sanitizeDiffLine(id, "<ESC>") + "  [l] Keep > ")
	if err != nil || !continued {
		return
	}
	if err := u.manager.Close(id); err != nil {
		u.printSystemMessage(yellow + err.Error() + reset)
		return
	}
}

func (u *UI) agentUsage() {
	u.printSystemMessage(dim + "Usage: /agent [new [model [thinking]]|list|switch <id>|rename <id> <name>|cancel <id>|close <id> [--yes]|allow-models [list [provider]|clear [provider|--all]]]" + reset)
}

func (u *UI) activeAgentConfigurable() bool {
	u.screenMu.Lock()
	manager, id := u.manager, u.activeAgent
	u.screenMu.Unlock()
	return u.agentConfigurable(manager, id)
}

func (u *UI) agentConfigurable(manager AgentController, id string) bool {
	if manager == nil {
		return true
	}
	summary, err := manager.Summary(id)
	if err != nil {
		u.printSystemMessage(yellow + err.Error() + reset)
		return false
	}
	if summary.Status == session.StatusRunning || summary.Status == session.StatusWaitingForApproval || summary.Status == session.StatusClosing {
		u.printSystemMessage(yellow + fmt.Sprintf("Agent %s is %s.", summary.ID, summary.Status) + reset)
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
	u.screenMu.Lock()
	target := settingsTarget{id: u.activeAgent, manager: u.manager}
	u.screenMu.Unlock()
	if target.manager != nil {
		configurer, ok := target.manager.(agentSettingsController)
		if !ok {
			u.printSystemMessage(yellow + "Agent settings are unavailable." + reset)
			return settingsTarget{}, false
		}
		revision, err := configurer.ConfigurationRevision(target.id)
		if err != nil {
			u.printSystemMessage(yellow + err.Error() + reset)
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
		u.screenMu.Lock()
		current := u.manager == target.manager && u.activeAgent == target.id
		u.screenMu.Unlock()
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
		u.printSystemMessage(yellow + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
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
	ctx       context.Context
	requested string
	proposed  string
	result    chan approvalResult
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
	d.ui.screenMu.Lock()
	defer d.ui.screenMu.Unlock()
	return d.writeLocked(data)
}

func (d *agentDisplay) writeLocked(data []byte) (int, error) {
	originalLength := len(data)
	data = []byte(d.ui.redaction.Text(redaction.Terminal, string(data)))
	if bytes.ContainsRune(data, '\r') && !bytes.ContainsRune(data, '\n') {
		d.transient = visibleGroupText(data)
	}
	_, err := d.writeFilteredLocked(data)
	return originalLength, err
}

// Encoded JSON has already been filtered for its own sink. Applying terminal
// regexes here would match escaped representations and could corrupt events.
func (d *agentDisplay) WriteJSONEvent(data []byte) (int, error) {
	d.ui.screenMu.Lock()
	defer d.ui.screenMu.Unlock()
	return d.writeFilteredLocked(data)
}
func (d *agentDisplay) writeFilteredLocked(data []byte) (int, error) {
	return d.writeMarkedLocked(data, nil)
}

func (d *agentDisplay) writeMarkedLocked(data []byte, mark *actionMark) (int, error) {
	originalLength := len(data)
	if d.staged || d.ui.todoArchiving {
		// The finished-todo archival below reuses the notice path; it only
		// appends history so the outer write owns the repaint.
		_, _ = d.history.writeMarked(data, mark)
		return originalLength, nil
	}
	_, _ = d.history.writeMarked(data, mark)
	if d.id == d.ui.activeAgent {
		// Every todo mutation lands here as an activity line first, so the
		// completion check sees each transition without extra events.
		d.ui.maybeArchiveTodoLocked(d.id)
	}
	if d.ui.fixedInput {
		if d.ui.activeAgent == d.id {
			d.ui.paintFixedLocked(0)
		}
		return originalLength, nil
	}
	if d.ui.activeAgent == d.id && d.ui.terminal != nil && (!d.ui.statusActive || !d.ui.activeViewportLocked().browsing) {
		_, err := d.ui.terminal.Write([]byte(d.ui.themeOutput(string(data))))
		return originalLength, err
	}
	return originalLength, nil
}

func (d *agentDisplay) AddLine(line string) {
	d.ui.screenMu.Lock()
	defer d.ui.screenMu.Unlock()
	g := &outputGroup{display: d}
	// The line editor already echoed prompts in scrolling terminals.
	_, _ = d.history.Write(g.prepareLocked([]byte(line + "\n")))
}
func (d *agentDisplay) Clear() {
	d.ui.screenMu.Lock()
	defer d.ui.screenMu.Unlock()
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
			u.queueAgentClosures([]string{event.Agent.ID})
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
	u.queueAgentClosures(source.ClosedIDs())
}

func (u *UI) queueAgentClosures(ids []string) {
	u.screenMu.Lock()
	var pending []string
	activeID := u.activeAgent
	for _, id := range ids {
		if u.views[id] != nil {
			pending = append(pending, id)
		}
	}
	u.screenMu.Unlock()
	if len(pending) == 0 {
		return
	}
	u.tabMu.Lock()
	if u.pendingClosures == nil {
		u.pendingClosures = make(map[string]bool)
	}
	added, active := false, false
	for _, id := range pending {
		if u.pendingClosures[id] {
			continue
		}
		u.pendingClosures[id] = true
		added = true
		active = active || activeID == id
	}
	u.tabMu.Unlock()
	if !added {
		return
	}
	u.signalUIEvent()
	u.signalPresentation()
	if active && u.input != nil {
		u.input.interruptLine()
	}
}

// Only the UI goroutine switches the selected runner and line editor.
func (u *UI) handlePendingAgentClosures() {
	u.tabMu.Lock()
	ids := u.pendingClosures
	u.pendingClosures = nil
	u.tabMu.Unlock()
	if len(ids) == 0 {
		return
	}
	u.screenMu.Lock()
	fallback := ids[u.activeAgent]
	u.screenMu.Unlock()
	if fallback {
		_ = u.switchAgent("main")
	}
	for id := range ids {
		delete(u.deferredInteractions, id)
		u.RemoveAgentView(id)
	}
	if fallback && u.input != nil {
		u.screenMu.Lock()
		draft := u.drafts["main"]
		u.screenMu.Unlock()
		if draft != "" {
			u.input.injectDraft(draft)
		}
	}
	u.signalPresentation()
	u.requestSessionSave()
	u.repaintActive()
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
	u.screenMu.Lock()
	cursor := u.consultationCursor
	view := u.views["main"]
	u.screenMu.Unlock()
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
		u.screenMu.Lock()
		view.display.writeEventLocked(message, mark)
		u.consultationCursor = event.Sequence
		u.screenMu.Unlock()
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
	u.screenMu.Lock()
	cursor := u.delegationCursor
	view := u.views["main"]
	u.screenMu.Unlock()
	if view == nil {
		return
	}
	events := source.DelegationEvents(cursor)
	for _, event := range events {
		message := "Sub-agent " + event.AgentID + " (" + event.RequestID + "): " + event.Status
		if event.Elapsed > 0 {
			message += " after " + formatRunDuration(event.Elapsed)
		}
		if event.Error != "" {
			message += ": " + event.Error
		}
		var mark *actionMark
		if event.Error == "" && event.Status == "completed" {
			mark = &actionMark{Operation: "delegation", Label: view.display.actionLabel("Delegation " + event.AgentID + " completed")}
		}
		u.screenMu.Lock()
		view.display.writeEventLocked(message, mark)
		u.delegationCursor = event.Sequence
		u.screenMu.Unlock()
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
		u.queueModeDecision(event.Agent.ID)
	}
	u.screenMu.Lock()
	view := u.views[event.Agent.ID]
	active := u.activeAgent == event.Agent.ID
	if !event.DirectoryChanged && view != nil && !active && event.Agent.Status != session.StatusRunning {
		view.unseen = true
	}
	u.screenMu.Unlock()
	if view == nil {
		return
	}
	if active {
		u.updateActiveCancellation()
		u.repaintActive()
		// Agent.Run publishes its latest context usage before the manager emits
		// the terminal event. Refresh the footer here just as the synchronous
		// single-agent path did after each run.
		u.drawStatusBar()
	}
	u.drawTabBar()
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
	if event.Agent.ID != "main" && event.Agent.Status != session.StatusRunning {
		u.notifyMain(event.Agent)
	}
	u.maybeTriggerAutoreview(event)
}

func (u *UI) notifyMain(summary session.Summary) {
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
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
	u.screenMu.Lock()
	id := u.activeAgent
	u.screenMu.Unlock()
	summary, err := u.manager.Summary(id)
	if err == nil && (summary.Status == session.StatusRunning || summary.Status == session.StatusWaitingForApproval) {
		u.input.setCancel(func() { _ = u.manager.Cancel(id) })
		return
	}
	u.input.setCancel(nil)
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
	u.screenMu.Lock()
	view := u.views[id]
	if view == nil {
		u.screenMu.Unlock()
		return fmt.Errorf("agent %q has no terminal view", id)
	}
	u.activeAgent = id
	view.unseen = false
	u.display = view.display
	u.responseWriter = view.response
	u.provider = view.provider
	u.model = summary.Model
	view.model = summary.Model
	u.runner = runner
	u.onSkills = view.onSkills
	u.screenMu.Unlock()
	u.SetRunner(runner)
	u.signalPresentation()
	u.updateActiveCancellation()
	// A background tab may have finished its checklist while hidden; archive
	// it now that its runner is active so the panel is already gone.
	u.maybeArchiveTodo(id)
	u.repaintActive()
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

// AgentDirectoryApprover suspends background approval requests until their tab
// is active, keeping all terminal reads on the UI goroutine.
func (u *UI) AgentDirectoryApprover(id string) func(context.Context, string, string) (string, bool, error) {
	local := func(ctx context.Context, requested, proposed string) (string, bool, error) {
		request := &approvalRequest{ctx: ctx, requested: requested, proposed: proposed, result: make(chan approvalResult, 1)}
		u.screenMu.Lock()
		active := u.activeAgent == id
		u.screenMu.Unlock()
		u.approvalMu.Lock()
		u.approvals[id] = append(u.approvals[id], request)
		u.approvalMu.Unlock()
		if u.manager != nil {
			u.manager.SetWaitingForApproval(id, true)
		}
		if active {
			u.input.interruptLine()
		}
		select {
		case result := <-request.result:
			return result.selected, result.approved, result.err
		case <-ctx.Done():
			u.removeApprovalRequest(id, request)
			if u.manager != nil {
				u.manager.SetWaitingForApproval(id, false)
			}
			return "", false, ctx.Err()
		}
	}
	brokerOwner, ok := u.manager.(interactionController)
	if !ok {
		return local
	}
	type requestPayload struct {
		Requested string `json:"requested"`
		Proposed  string `json:"proposed"`
	}
	type answerPayload struct {
		Selected string `json:"selected"`
		Approved bool   `json:"approved"`
	}
	return func(ctx context.Context, requested, proposed string) (string, bool, error) {
		payload, _ := json.Marshal(requestPayload{Requested: requested, Proposed: proposed})
		handle, err := brokerOwner.BeginInteraction(session.Interaction{AgentID: id, Kind: session.InteractionDirectoryApproval, Payload: payload})
		if err != nil {
			return "", false, err
		}
		u.signalPresentation()
		localCtx, cancelLocal := context.WithCancel(ctx)
		defer cancelLocal()
		brokerCtx, cancelBroker := context.WithCancel(ctx)
		defer cancelBroker()
		localResult := make(chan approvalResult, 1)
		go func() {
			selected, approved, err := local(localCtx, requested, proposed)
			localResult <- approvalResult{selected: selected, approved: approved, err: err}
		}()
		remoteResult := make(chan struct {
			resolution session.Resolution
			err        error
		}, 1)
		go func() {
			resolution, err := handle.Wait(brokerCtx)
			remoteResult <- struct {
				resolution session.Resolution
				err        error
			}{resolution, err}
		}()
		select {
		case result := <-localResult:
			if result.err != nil {
				return "", false, result.err
			}
			value, _ := json.Marshal(answerPayload{Selected: result.selected, Approved: result.approved})
			_ = brokerOwner.ResolveInteraction(session.Resolution{InteractionID: handle.InteractionInfo().ID, Value: value, ResolvedBy: "local-tui"})
			u.signalPresentation()
			resolved := <-remoteResult
			if resolved.err != nil {
				return "", false, resolved.err
			}
			var answer answerPayload
			if err := json.Unmarshal(resolved.resolution.Value, &answer); err != nil {
				return "", false, err
			}
			return answer.Selected, answer.Approved, nil
		case resolved := <-remoteResult:
			cancelLocal()
			if u.input != nil {
				u.input.interruptLine()
			}
			<-localResult
			if resolved.err != nil {
				return "", false, resolved.err
			}
			var answer answerPayload
			if err := json.Unmarshal(resolved.resolution.Value, &answer); err != nil {
				return "", false, err
			}
			if answer.Approved && strings.TrimSpace(answer.Selected) == "" {
				answer.Selected = proposed
			}
			return answer.Selected, answer.Approved, nil
		}
	}
}

func (u *UI) removeApprovalRequest(id string, target *approvalRequest) {
	u.approvalMu.Lock()
	defer u.approvalMu.Unlock()
	queue := u.approvals[id]
	for i, request := range queue {
		if request == target {
			u.approvals[id] = append(queue[:i], queue[i+1:]...)
			return
		}
	}
}

func (u *UI) handlePendingApproval(ctx context.Context) {
	if u.deferredInteractions[u.activeAgent] {
		return
	}
	if u.manager == nil {
		return
	}
	u.approvalMu.Lock()
	queue := u.approvals[u.activeAgent]
	if len(queue) == 0 {
		u.approvalMu.Unlock()
		return
	}
	request := queue[0]
	u.approvals[u.activeAgent] = queue[1:]
	id := u.activeAgent
	u.approvalMu.Unlock()
	u.input.setCancel(nil)
	selected, approved, err := u.ApproveDirectory(request.ctx, request.requested, request.proposed)
	if errors.Is(err, errQuestionDeferred) {
		u.deferredInteractions[id] = true
		u.approvalMu.Lock()
		u.approvals[id] = append([]*approvalRequest{request}, u.approvals[id]...)
		u.approvalMu.Unlock()
		u.updateActiveCancellation()
		u.screenMu.Lock()
		draft := u.drafts[id]
		u.screenMu.Unlock()
		if draft != "" {
			u.input.injectDraft(draft)
		}
		return
	}
	select {
	case request.result <- approvalResult{selected: selected, approved: approved, err: err}:
	case <-ctx.Done():
	}
	u.manager.SetWaitingForApproval(id, false)
	u.updateActiveCancellation()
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

func (u *UI) requestTabSwitch(direction int) {
	u.tabMu.Lock()
	u.pendingTab = direction
	u.tabMu.Unlock()
	u.signalUIEvent()
	u.input.interruptLine()
}

func (u *UI) handlePendingTabSwitch() {
	u.tabMu.Lock()
	direction := u.pendingTab
	u.pendingTab = 0
	u.tabMu.Unlock()
	if direction == 0 {
		return
	}
	u.switchRelative(direction)
	u.screenMu.Lock()
	draft := u.drafts[u.activeAgent]
	activeID := u.activeAgent
	u.screenMu.Unlock()
	if draft != "" && !u.hasPendingQuestion(activeID) {
		u.input.injectDraft(draft)
	}
}

func (u *UI) repaintActive() {
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	u.repaintActiveLocked(0)
}

func (u *UI) activeViewportLocked() *viewport {
	if view := u.views[u.activeAgent]; view != nil {
		return &view.viewport
	}
	return &u.viewport
}

// Lock order: screenMu -> history / terminal. Markdown locks must be acquired
// outside screenMu. The line editor releases its lock before UI callbacks.
func (u *UI) repaintActiveLocked(direction int) {
	if u.fixedInput {
		u.paintFixedLocked(direction)
		return
	}
	if !u.statusActive || u.terminal == nil {
		return
	}
	snapshot := u.display.Snapshot()
	rows := u.renderHistoryRowsLocked(snapshot)
	v := u.activeViewportLocked()
	statusN := u.statusLinesLocked()
	latest := u.latestPromptRegionRowsLocked(u.height - statusN - 5)
	outputStart := 2 + len(latest)
	page := v.page(rows, max(1, u.height-outputStart-1-statusN), direction)
	u.taskIndicatorText = ""
	var output strings.Builder
	fmt.Fprintf(&output, "\x1b[%d;%dr", outputStart, u.statusScrollBottomLocked())
	output.WriteString("\x1b[0m\x1b[2;1H\x1b[J")
	if len(latest) > 0 {
		for i, row := range latest {
			fmt.Fprintf(&output, "\x1b[%d;1H%s", i+2, u.themeOutput(row))
		}
		fmt.Fprintf(&output, "\x1b[%d;1H", outputStart)
	}
	for i, row := range page {
		if i > 0 {
			output.WriteByte('\n')
		}
		output.WriteString(row.text)
	}
	if v.browsing {
		if len(page) < u.height-outputStart-statusN {
			output.WriteByte('\n')
		}
	} else {
		output.WriteString(u.themeOutput(snapshot.style))
		// Reestablish the unfinished line's cursor as well as its contents, so
		// a carriage-return rewrite continues in the same place after paging.
		last := snapshot.lines[len(snapshot.lines)-1]
		for i := len(page) - 1; i >= 0; i-- {
			row := page[i]
			if row.position.line == last.id && row.position.column <= snapshot.cursor {
				plain := plainHistoryText(last.text)
				column := visibleWidth(plain[row.position.column:min(snapshot.cursor, len(plain))])
				// At the right edge, preserve the terminal's pending wrap.
				if column < u.width {
					fmt.Fprintf(&output, "\x1b[%d;%dH", i+outputStart, column+1)
				}
				break
			}
		}
	}
	_, _ = u.terminal.Write([]byte(output.String()))
	u.drawTabBarLocked()
	u.drawStatusBarLocked()
	u.drawNavigationLocked()
	if !v.browsing && u.out != nil {
		fmt.Fprint(u.out, u.themeOutput(snapshot.style))
	}
}

func (u *UI) drawNavigationLocked() {
	if u.commandViewActive || !u.statusActive || !u.activeViewportLocked().browsing {
		return
	}
	message := truncateDiffLine("History paused | Up/Down PgUp/PgDn | PgDn to bottom resumes", u.width, u.unicode)
	fmt.Fprint(u.out, fmt.Sprintf("\x1b[s\x1b[?7l\x1b[%d;1H\x1b[2K%s\x1b[?7h\x1b[u", u.statusTaskRowLocked(), renderThemeStatusBarLine(dim+message+reset, u.width, u.outputTheme(), true)))
}

func (u *UI) drawTabBar() {
	if u.manager == nil {
		return
	}
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	u.drawTabBarLocked()
}

func (u *UI) drawTabBarLocked() {
	if !u.statusActive || u.manager == nil {
		return
	}
	bar := tabBar(u.displaySummaries(), u.activeAgent, u.views, u.width, u.unicode, ColorEnabled(u.out))
	if u.fixedInput && !u.commandViewActive {
		if u.height <= 3 {
			return
		}
		if u.inputFrame == "" || len(u.inputScreenRows) != u.height+1 {
			u.paintFixedLocked(0)
			return
		}
		rows := append([]string(nil), u.inputScreenRows...)
		rows[1] = bar
		u.writeFixedScreenLocked(rows, u.inputCursorRow, u.inputCursorColumn)
		return
	}
	fmt.Fprint(u.out, fmt.Sprintf("\x1b[s\x1b[?7l\x1b[1;1H\x1b[2K%s\x1b[?7h\x1b[u", renderThemeStatusBarLine(bar, u.width, u.outputTheme(), true)))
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
			hint = dim + hint + reset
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
	if host, ok := u.manager.(promptController); ok {
		intent := u.submissionIntent
		if intent == "" {
			intent = session.IntentQueue
		}
		_, err = host.SubmitPrompt(session.PromptSubmission{AgentID: u.activeAgent, ObservedTaskID: u.observedTaskID, Prompt: line, Intent: intent, Source: "terminal", Actor: "local-tui"})
	} else {
		_, err = u.manager.Submit(u.activeAgent, line)
	}
	if err != nil {
		u.rememberDraft(line)
		if u.input != nil {
			u.input.injectDraft(line)
		}
		return err
	}
	u.recordSessionPrompt()
	if u.deferredInteractions != nil {
		u.deferredInteractions[u.activeAgent] = false
	}
	u.updateActiveCancellation()
	u.drawTaskIndicator()
	return nil
}

var _ io.Writer = (*agentDisplay)(nil)

// promptStartObserver reports a request the moment its agent begins working
// on it, whether it started immediately or after waiting in the queue.
type promptStartObserver interface {
	SetStartObserver(func(agentID, requestID, prompt string))
}

// installStartObserver routes started prompts to their transcript. Prompts
// that steer or wait in the queue are not echoed until this fires.
func (u *UI) installStartObserver(manager AgentController) {
	if source, ok := manager.(promptStartObserver); ok {
		source.SetStartObserver(func(agentID, _, prompt string) { u.echoPrompt(agentID, prompt) })
	}
}

// echoLine records literal user text in an agent's transcript.
func (u *UI) echoLine(agentID, text string) {
	u.screenMu.Lock()
	display := u.display
	if view := u.views[agentID]; view != nil {
		display = view.display
	}
	fixed := u.fixedInput
	u.screenMu.Unlock()
	if display == nil {
		return
	}
	if fixed {
		display.AddLine(reset + "> " + text)
	} else {
		display.AddLine("> " + text)
	}
}

// echoPrompt records a prompt when the agent engages with it. Slash commands
// are echoed by the composer when submitted, so they are not repeated here.
func (u *UI) echoPrompt(agentID, prompt string) {
	if prompt == "" || strings.HasPrefix(prompt, "/") {
		return
	}
	u.echoLine(agentID, prompt)
}

func (u *UI) replaySteeringEvents() {
	source, ok := u.manager.(interface {
		SteeringEvents(uint64) []session.SteeringEvent
	})
	if !ok {
		return
	}
	u.screenMu.Lock()
	cursor := u.steeringCursor
	u.screenMu.Unlock()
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
		u.screenMu.Lock()
		if view := u.views[event.AgentID]; u.verbose && view != nil {
			view.display.writeEventLocked(message, &actionMark{})
		}
		u.steeringCursor = event.Sequence
		u.screenMu.Unlock()
	}
	if len(events) > 0 {
		u.signalPresentation()
		u.requestSessionSave()
	}
}

func (u *UI) displaySummaries() []session.Summary {
	summaries := redaction.Copy(u.redaction, redaction.Terminal, u.manager.List())
	for i := range summaries {
		summaries[i].Name = u.redaction.Text(redaction.Terminal, summaries[i].Name)
	}
	return summaries
}
