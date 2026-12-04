package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"qcode/internal/prompt"
	"qcode/internal/question"
	"qcode/internal/redaction"
	"qcode/internal/session"
	qtheme "qcode/internal/theme"
)

const (
	webStatusModelColor     = "\x1b[38;2;224;156;255m"
	webStatusWorkspaceColor = "\x1b[38;2;128;184;255m"
)

// RemoteCompactRow references the corresponding detailed line. Label replaces
// the line for a collapsed action and otherwise the browser reuses its text.
type RemoteCompactRow struct {
	Index int    `json:"index"`
	Label string `json:"label,omitempty"`
	Tone  string `json:"tone,omitempty"`
}

// RemoteAgentView is a transport-safe snapshot of one agent tab.
type RemoteAgentView struct {
	Cwd           string                 `json:"cwd,omitempty"`
	StatusBar     string                 `json:"status_bar,omitempty"`
	ID            string                 `json:"id"`
	Name          string                 `json:"name"`
	Provider      string                 `json:"provider,omitempty"`
	Model         string                 `json:"model,omitempty"`
	Status        string                 `json:"status"`
	Lines         []string               `json:"lines"`
	BaseID        uint64                 `json:"base_id,omitempty"`
	CompactRows   *[]RemoteCompactRow    `json:"compact_rows,omitempty"`
	LiveAction    string                 `json:"live_action,omitempty"`
	LiveTone      string                 `json:"live_tone,omitempty"`
	QueuedPrompts []session.QueuedPrompt `json:"queued_prompts,omitempty"`
	LatestPrompt  string                 `json:"latest_prompt,omitempty"`
}

type RemotePresentation struct {
	PendingInputs    map[string][]session.QueuedPrompt `json:"pending_inputs,omitempty"`
	SteeringEvents   []session.SteeringEvent           `json:"steering_events,omitempty"`
	Sequence         uint64                            `json:"sequence"`
	Active           string                            `json:"active"`
	StatusBar        string                            `json:"status_bar"`
	PromptColor      string                            `json:"prompt_color,omitempty"`
	PromptMarker     string                            `json:"prompt_marker,omitempty"`
	PromptBackground string                            `json:"prompt_background,omitempty"`
	Views            []RemoteAgentView                 `json:"views"`
	Agents           []session.Summary                 `json:"agents"`
	Interactions     []session.Interaction             `json:"interactions,omitempty"`
}

// RemoteCatalog contains the read-only selector data needed by the browser UI.
// It deliberately mirrors existing TUI runtime state without changing it.
type RemoteCatalog struct {
	DeferredThinking bool                           `json:"deferred_thinking,omitempty"`
	Models           []string                       `json:"models"`
	Thinking         map[string]RemoteThinkingState `json:"thinking"`
	Tools            []RemoteToolState              `json:"tools"`
	Skills           []RemoteSkillState             `json:"skills"`
	Sessions         []RemoteSessionState           `json:"sessions"`
}

type RemoteToolState struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

// RemoteThinkingState contains the selectable thinking levels for one model.
// Models without an adjustable thinking capability are omitted.
type RemoteThinkingState struct {
	Levels  []string `json:"levels"`
	Current string   `json:"current,omitempty"`
}

type RemoteSkillState struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Selected    bool   `json:"selected"`
	Always      bool   `json:"always,omitempty"`
	Autoload    bool   `json:"autoload,omitempty"`
	SizeBytes   int    `json:"size_bytes,omitempty"`
}

// RemoteSessionState exposes every saved session in the same order as the TUI.
type RemoteSessionState struct {
	ID         string    `json:"id"`
	Preview    string    `json:"preview"`
	Created    time.Time `json:"created,omitempty"`
	Saved      time.Time `json:"saved,omitempty"`
	Left       time.Time `json:"left,omitempty"`
	Recency    time.Time `json:"recency,omitempty"`
	Current    bool      `json:"current,omitempty"`
	Busy       bool      `json:"busy,omitempty"`
	Problem    string    `json:"problem,omitempty"`
	AgentCount int       `json:"agent_count"`
}

type RemoteLogin struct {
	URL        string
	ExpiresAt  time.Time
	OpenAccess bool
}

// RemoteMode selects how the browser-facing listener is exposed.
type RemoteMode string

const (
	RemoteModePureWeb     RemoteMode = "pure-web"
	RemoteModePureWebOpen RemoteMode = "pure-web-open"
	RemoteModeTailscale   RemoteMode = "tailscale"
)

// RemoteStatus is the current browser remote-control lifecycle state.
type RemoteStatus struct {
	Running     bool
	Mode        RemoteMode
	URL         string
	Connections int
}

// RemoteNetwork is a LAN IPv4 address available for a Pure Web listener.
type RemoteNetwork struct {
	Name    string
	Address string
	Subnet  string
}

type RemoteService interface {
	Networks() ([]RemoteNetwork, error)
	Start(context.Context, RemoteMode, string) (RemoteStatus, error)
	IssueLogin(context.Context) (RemoteLogin, error)
	LoginState() string
	Stop() error
	Status() RemoteStatus
}

type interactionController interface {
	BeginInteraction(session.Interaction) (session.InteractionWaiter, error)
	ResolveInteraction(session.Resolution) error
}

func (u *UI) SetRemoteService(service RemoteService) { u.remote.service = service }

func (u *UI) handleRemoteCommand(ctx context.Context, fields []string) {
	if u.remote.service == nil {
		u.view.PrintSystemMessage(yellow + "Remote control is unavailable." + reset)
		return
	}
	if len(fields) != 1 {
		u.view.PrintSystemMessage(yellow + "Usage: /remote" + reset)
		return
	}
	status := u.remote.service.Status()
	if !status.Running {
		var mode RemoteMode
		var address string
		var err error
		for {
			var accepted bool
			mode, accepted, err = u.selectRemoteMode(mode)
			if err != nil {
				u.view.PrintSystemMessage(yellow + "Unable to choose remote mode: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
				return
			}
			if !accepted {
				return
			}
			address = ""
			if mode != RemoteModeTailscale {
				networks, networkErr := u.remote.service.Networks()
				if networkErr != nil {
					u.view.PrintSystemMessage(yellow + "Unable to list LAN interfaces: " + sanitizeDiffLine(networkErr.Error(), "<ESC>") + reset)
					return
				}
				if len(networks) == 0 {
					u.view.PrintSystemMessage(yellow + "Pure Web needs an active LAN IPv4 address." + reset)
					return
				}
				if len(networks) == 1 {
					address = networks[0].Address
				} else {
					selected, selectedNetwork, back, selectErr := u.selectRemoteNetwork(networks)
					if selectErr != nil {
						u.view.PrintSystemMessage(yellow + "Unable to choose LAN interface: " + sanitizeDiffLine(selectErr.Error(), "<ESC>") + reset)
						return
					}
					if back {
						continue
					}
					if !selected {
						return
					}
					address = selectedNetwork.Address
				}
			}
			break
		}
		status, err = u.remote.service.Start(ctx, mode, address)
		if err != nil {
			u.view.PrintSystemMessage(yellow + "Unable to start remote control: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
			return
		}
		u.termView().DrawStatusBar()
	}
	login, err := u.remote.service.IssueLogin(ctx)
	if err != nil {
		u.view.PrintSystemMessage(yellow + "Unable to issue remote login link." + reset)
		return
	}
	u.showRemoteLogin(login)
	if err := u.showRemoteActive(status); err != nil {
		u.view.PrintSystemMessage(yellow + "Remote control screen failed: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
	}
}

func (u *UI) RemotePresentation() RemotePresentation {
	u.remote.presentationMu.Lock()
	sequence := u.remote.presentationSequence
	u.remote.presentationMu.Unlock()
	u.view.mu.Lock()
	manager := u.manager
	active := u.activeAgent
	promptMarker := latestPromptMarker(u.view.unicode)
	type viewSnapshot struct {
		id, provider, model string
		display             *agentDisplay
	}
	views := make([]viewSnapshot, 0, len(u.views))
	for _, view := range u.views {
		views = append(views, viewSnapshot{id: view.id, provider: view.provider, model: view.model, display: view.display})
	}
	u.view.mu.Unlock()
	summaries := map[string]session.Summary{}
	var agents []session.Summary
	if manager != nil {
		agents = manager.List()
		for _, item := range agents {
			summaries[item.ID] = item
		}
	}
	sort.Slice(views, func(i, j int) bool { return views[i].id < views[j].id })
	result := RemotePresentation{PendingInputs: make(map[string][]session.QueuedPrompt), Sequence: sequence, Active: active, StatusBar: u.remoteStatusBar(), Agents: agents}
	result.PromptMarker = promptMarker
	palette := u.view.CurrentTheme()
	result.PromptBackground = qtheme.PinnedPromptBackground(palette)
	result.PromptColor = palette.Accent
	if result.PromptColor == "" {
		result.PromptColor = "#d58cff"
	}
	if source, ok := manager.(interface{ PendingInteractions() []session.Interaction }); ok {
		result.Interactions = source.PendingInteractions()
	}
	if source, ok := manager.(interface {
		SteeringEvents(uint64) []session.SteeringEvent
	}); ok {
		result.SteeringEvents = source.SteeringEvents(0)
	}
	for _, view := range views {
		summary, live := summaries[view.id]
		if manager != nil && !live {
			continue
		}
		name := summary.Name
		if name == "" {
			name = view.id
		}
		d := view.display
		u.view.mu.Lock()
		d.history.mu.Lock()
		snapshot := d.rawViewLocked(!u.view.redaction.Enabled(redaction.Remote))
		baseID := d.history.baseID
		var compactRows *[]RemoteCompactRow
		var liveAction, liveTone string
		if d.live != nil && !isTodoActivityOperation(d.live.operation) {
			liveAction = d.live.label
			liveTone = activityTone(d.live.operation)
		}
		if d.live != nil || snapshot.preview || len(d.history.marks) > 0 || d.history.currentMark != nil {
			clean := d.projectLocked(snapshot, false, 0, false)
			if clean.live {
				clean.lines = clean.lines[:len(clean.lines)-1]
			}
			rows := make([]RemoteCompactRow, 0, len(clean.lines))
			for _, line := range clean.lines {
				index := int(line.id - baseID)
				row := RemoteCompactRow{Index: index}
				if line.text != snapshot.lines[index].text {
					row.Label = line.text
					mark := d.history.marks[line.id]
					if line.id == baseID+uint64(len(d.history.lines)) && d.history.currentMark != nil {
						mark = *d.history.currentMark
					}
					row.Tone = activityTone(mark.Operation)
				}
				rows = append(rows, row)
			}
			compactRows = &rows
		}
		d.history.mu.Unlock()
		u.view.mu.Unlock()
		lines := make([]string, 0, len(snapshot.lines))
		for _, line := range snapshot.lines {
			lines = append(lines, line.text)
		}
		var queued []session.QueuedPrompt
		if source, ok := manager.(interface {
			QueuedPrompts(string) []session.QueuedPrompt
		}); ok {
			queued = source.QueuedPrompts(view.id)
			if host, ok := manager.(promptController); ok {
				queued = host.PendingInputs(view.id)
			}
		}
		result.PendingInputs[view.id] = queued
		var latestPrompt string
		if source, ok := manager.(latestPromptController); ok {
			latestPrompt = source.LatestPrompt(view.id)
		}
		result.Views = append(result.Views, RemoteAgentView{
			ID: view.id, Name: name, Provider: view.provider, Model: view.model,
			Cwd: summary.Cwd, StatusBar: u.remoteAgentStatusBar(view.id, view.provider, summary.Model, summary.Cwd),
			BaseID: baseID, CompactRows: compactRows, LiveAction: liveAction, LiveTone: liveTone,
			Status: string(summary.Status), Lines: lines, QueuedPrompts: queued, LatestPrompt: latestPrompt,
		})
	}
	if manager != nil {
		if _, live := summaries[result.Active]; !live {
			result.Active = "main"
		}
	}
	result = redaction.Copy(u.view.redaction, redaction.Remote, result)
	for i := range result.Agents {
		result.Agents[i].Name = u.view.redaction.Text(redaction.Remote, result.Agents[i].Name)
	}
	for i := range result.Views {
		result.Views[i].Name = u.view.redaction.Text(redaction.Remote, result.Views[i].Name)
		result.Views[i].Lines = filterLines(u.view.redaction, redaction.Remote, result.Views[i].Lines)
	}
	return result
}

func (u *UI) RemoteCatalog(ctx context.Context) RemoteCatalog {
	catalog, _ := u.RemoteAgentCatalog(ctx, "")
	return catalog
}

func (u *UI) RemoteAgentCatalog(ctx context.Context, id string) (RemoteCatalog, error) {
	return u.RemoteAgentCatalogForModel(ctx, id, "")
}

func (u *UI) RemoteAgentCatalogForModel(ctx context.Context, id, selectedModel string) (RemoteCatalog, error) {
	result := RemoteCatalog{
		Models:   make([]string, 0),
		Thinking: make(map[string]RemoteThinkingState),
		Tools:    make([]RemoteToolState, 0),
		Skills:   make([]RemoteSkillState, 0),
		Sessions: make([]RemoteSessionState, 0),
	}
	u.view.mu.Lock()
	runner := u.runner
	catalogLoader := u.skills.catalogLoader
	skillSummaries := append([]prompt.SkillSummary(nil), u.skills.items...)
	currentModel := u.model
	manager := u.manager
	u.view.mu.Unlock()
	if id != "" {
		summary, err := remoteAgentSummary(manager, id)
		if err != nil {
			return result, err
		}
		runner, err = remoteAgentRunner(manager, id)
		if err != nil {
			return result, err
		}
		currentModel = summary.Model
	}
	if catalogLoader != nil {
		if loaded, err := catalogLoader(); err == nil {
			skillSummaries = loaded
		}
	}
	selectedSkills := map[string]prompt.SkillSummary{}
	if selectedRunner, ok := runner.(selectedSkillsRunner); ok {
		for _, skill := range selectedRunner.SelectedSkills() {
			selectedSkills[skill.Name] = skill
		}
	}
	for _, skill := range skillSummaries {
		selected, always := false, false
		if current, ok := selectedSkills[skill.Name]; ok {
			selected = true
			always = current.AlwaysLoad
		}
		result.Skills = append(result.Skills, RemoteSkillState{
			Name: skill.Name, Description: skill.Description, Selected: selected,
			Always: always, Autoload: skill.Autoload, SizeBytes: skill.SizeBytes,
		})
	}
	if modelRunner, ok := runner.(modelRunner); ok {
		metadata := modelMetadata(runner)
		result.DeferredThinking = metadata != nil
		if models, err := modelRunner.ListModels(ctx); err == nil {
			if metadata != nil && slices.Contains(models, selectedModel) {
				metadata.RefreshModelMetadata(ctx, selectedModel)
			}
			result.Models = append(result.Models, models...)
			if thinkingRunner, ok := runner.(thinkingRunner); ok {
				for _, model := range models {
					capability := thinkingRunner.ThinkingCapabilityFor(model)
					if !capability.Adjustable || len(capability.Levels) == 0 {
						continue
					}
					state := RemoteThinkingState{Levels: append([]string(nil), capability.Levels...)}
					if model == currentModel {
						state.Current = thinkingRunner.ThinkingLevel()
					}
					result.Thinking[model] = state
				}
			}
		}
	}
	if runner, ok := runner.(toolRunner); ok {
		for _, name := range runner.ToolNames() {
			result.Tools = append(result.Tools, RemoteToolState{Name: name, Enabled: runner.ToolEnabled(name)})
		}
	}
	result.Sessions = u.remoteSessions()
	return redaction.Copy(u.view.redaction, redaction.Remote, result), nil
}

func remoteAgentSummary(manager AgentController, id string) (session.Summary, error) {
	if manager == nil {
		return session.Summary{}, fmt.Errorf("%w %q", session.ErrUnknownAgent, id)
	}
	summary, err := manager.Summary(id)
	if err == nil && summary.Status == session.StatusClosing {
		err = fmt.Errorf("%w %q", session.ErrClosedAgent, id)
	}
	return summary, err
}

func remoteAgentRunner(manager AgentController, id string) (Runner, error) {
	value, found := manager.Runner(id)
	runner, ok := value.(Runner)
	if !found || !ok {
		return nil, fmt.Errorf("%w %q", session.ErrUnknownAgent, id)
	}
	return runner, nil
}

func (u *UI) remoteSessions() []RemoteSessionState {
	p := u.persistence
	if p == nil {
		return []RemoteSessionState{}
	}
	entries, err := p.List()
	if err != nil {
		return []RemoteSessionState{}
	}
	result := make([]RemoteSessionState, 0, len(entries))
	for _, entry := range entries {
		preview := remoteSessionPreview(u.view.redaction.Text(redaction.Remote, entry.Preview))
		if entry.Current && singleSessionLine(entry.Preview) == "" {
			preview = currentSessionMarker
		}
		result = append(result, RemoteSessionState{
			ID: entry.ID, Preview: preview,
			Created: entry.Created, Saved: entry.Saved, Left: entry.Left,
			Recency: session.ResumeTime(entry.Snapshot), Current: entry.Current,
			Busy: false, Problem: entry.Problem,
			AgentCount: len(entry.Agents),
		})
	}
	return result
}

func remoteSessionPreview(preview string) string {
	preview = strings.Join(strings.Fields(plainHistoryText(preview)), " ")
	if preview == "" {
		return "Untitled session"
	}
	runes := []rune(preview)
	if len(runes) <= 256 {
		return preview
	}
	return string(runes[:253]) + "..."
}

// remoteStatusBar uses the same formatter as the terminal footer, but always
// includes ANSI styling so the browser can faithfully render TUI categories.
func (u *UI) remoteStatusBar() string {
	remote := false
	if u.remote.service != nil {
		remote = u.remote.service.Status().Running
	}
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	hidden := append([]string(nil), u.view.statuslineHidden...)
	bar := statusBarWithStatuslineHidden(u.provider, u.model, u.view.redaction.Text(redaction.Remote, displayRoot(u.workingDirectory())), u.view.width, u.view.unicode, true, remote, hidden, webStatusModelColor, webStatusWorkspaceColor, u.contextLabel(), u.usageLabel(), u.stepsLabel(), u.modeLabel(), u.thinkingLabel())
	return u.autoreview.StatusPrefix(bar, u.view.unicode, true)
}

func (u *UI) remoteAgentStatusBar(id, provider, model, cwd string) string {
	u.view.mu.Lock()
	manager := u.manager
	u.view.mu.Unlock()
	if manager == nil {
		return u.remoteStatusBar()
	}
	runner, err := remoteAgentRunner(manager, id)
	if err != nil {
		return "Agent unavailable"
	}
	if cwd == "" {
		return u.remoteStatusBar()
	}
	remote := false
	if u.remote.service != nil {
		remote = u.remote.service.Status().Running
	}
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	bar := statusBarWithStatuslineHidden(provider, model, u.view.redaction.Text(redaction.Remote, displayRoot(cwd)), u.view.width, u.view.unicode, true, remote, u.view.statuslineHidden, webStatusModelColor, webStatusWorkspaceColor, contextLabelFor(runner), usageLabelFor(runner, u.view.unicode), stepsLabelFor(runner), modeLabelFor(runner), thinkingLabelFor(runner))
	return u.autoreview.StatusPrefix(bar, u.view.unicode, true)
}

func (u *UI) SubscribePresentation(ctx context.Context) <-chan struct{} {
	ch := make(chan struct{}, 1)
	u.remote.presentationMu.Lock()
	u.remote.nextPresentationSub++
	id := u.remote.nextPresentationSub
	u.remote.presentationSubs[id] = ch
	u.remote.presentationMu.Unlock()
	go func() {
		<-ctx.Done()
		u.remote.presentationMu.Lock()
		if current, ok := u.remote.presentationSubs[id]; ok {
			delete(u.remote.presentationSubs, id)
			close(current)
		}
		u.remote.presentationMu.Unlock()
	}()
	return ch
}

func (u *UI) signalPresentation() {
	u.remote.presentationMu.Lock()
	defer u.remote.presentationMu.Unlock()
	u.remote.presentationSequence++
	for _, ch := range u.remote.presentationSubs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (u *UI) ResolveRemoteInteraction(actor, id string, value []byte) error {
	controller, ok := u.manager.(interactionController)
	if !ok {
		return fmt.Errorf("shared interactions are unavailable")
	}
	var target *session.Interaction
	if source, ok := u.manager.(interface{ PendingInteractions() []session.Interaction }); ok {
		for _, item := range source.PendingInteractions() {
			if item.ID == id {
				copy := item
				target = &copy
				break
			}
		}
	}
	if target == nil {
		return fmt.Errorf("interaction not found")
	}
	switch target.Kind {
	case session.InteractionQuestions:
		var questions []question.Question
		var answers []string
		if json.Unmarshal(target.Payload, &questions) != nil || json.Unmarshal(value, &answers) != nil || len(questions) != len(answers) {
			return fmt.Errorf("remote answer count does not match questions")
		}
		for i, item := range questions {
			answer := strings.TrimSpace(answers[i])
			normalized, valid := normalizeQuestionAnswerWithCustom(answer, item.Options, item.AllowCustom)
			if answer == "" || !valid {
				return fmt.Errorf("invalid answer for question %d", i+1)
			}
			answers[i] = normalized
		}
		value, _ = json.Marshal(answers)
	case session.InteractionDirectoryApproval:
		var request struct {
			Requested string `json:"requested"`
			Proposed  string `json:"proposed"`
		}
		var answer struct {
			Selected string `json:"selected"`
			Approved bool   `json:"approved"`
		}
		if json.Unmarshal(target.Payload, &request) != nil || json.Unmarshal(value, &answer) != nil {
			return fmt.Errorf("invalid directory approval")
		}
		if answer.Approved {
			if strings.TrimSpace(answer.Selected) == "" {
				answer.Selected = request.Proposed
			}
			selected := filepath.Clean(answer.Selected)
			if selected != filepath.Clean(request.Proposed) && selected != filepath.Clean(request.Requested) {
				return fmt.Errorf("remote approval must use the requested or proposed path")
			}
			answer.Selected = selected
		}
		value, _ = json.Marshal(answer)
	case session.InteractionPlanDecision:
		var decision string
		if json.Unmarshal(value, &decision) != nil || decision != "implement" && decision != "implement_with_model" && decision != "stay" {
			return fmt.Errorf("invalid plan decision")
		}
	case session.InteractionSkillPlanDecision:
		var decision string
		if json.Unmarshal(value, &decision) != nil || decision != "create" && decision != "stay" {
			return fmt.Errorf("invalid skill plan decision")
		}
	case session.InteractionLearningApproval:
		var approved bool
		if json.Unmarshal(value, &approved) != nil {
			return fmt.Errorf("invalid learning approval")
		}
	default:
		return fmt.Errorf("unsupported interaction kind %q", target.Kind)
	}
	err := controller.ResolveInteraction(session.Resolution{InteractionID: id, Value: value, ResolvedBy: actor})
	if err == nil {
		u.signalPresentation()
	}
	return err
}

var remoteLineBreak = regexp.MustCompile(`[\r\n]`)

// SubmitRemote sends browser input through the existing command loop, so the
// local terminal observes and executes the same operation.
func (u *UI) SubmitRemote(actor, line string) error {
	line = strings.TrimSpace(remoteLineBreak.ReplaceAllString(line, " "))
	if line == "" {
		return fmt.Errorf("command must not be empty")
	}
	if line == "/exit" || line == "/quit" || strings.HasPrefix(line, "/remote") || strings.Fields(line)[0] == "/provider" {
		return fmt.Errorf("that command is restricted to the local terminal")
	}
	u.view.PrintSystemMessage(dim + "Remote " + sanitizeDiffLine(actor, "<ESC>") + ": " + sanitizeDiffLine(line, "<ESC>") + reset)
	u.dismissRemoteMenuForInput()
	// Clear any partially typed local draft before injecting one complete remote
	// command. interruptReader serializes injected batches from concurrent clients.
	u.inputController.Inject(append([]byte{ctrlU}, []byte(line+"\r")...))
	return nil
}

// RemoteConnection records browser connection lifecycle events only when
// verbose tracing is enabled. The event is written through the active display
// so it remains visible in the terminal and in the remote presentation.
func (u *UI) RemoteConnection(actor string, connected bool) {
	u.view.mu.Lock()
	verbose := u.verbose
	u.view.mu.Unlock()
	if !verbose {
		return
	}
	event := "disconnect"
	if connected {
		event = "connect"
	}
	u.view.PrintSystemMessage(dim + "Remote " + event + ": " + sanitizeDiffLine(actor, "<ESC>") + reset)
}

// RemoteRequestRejected records a remote request that failed before reaching a
// route. It is useful for diagnosing missing Tailscale identity headers and
// cross-origin browser configuration while verbose tracing is enabled.
func (u *UI) RemoteRequestRejected(method, path, reason string) {
	u.view.mu.Lock()
	verbose := u.verbose
	u.view.mu.Unlock()
	if !verbose {
		return
	}
	u.view.PrintSystemMessage(dim + "Remote reject: " + sanitizeDiffLine(reason, "<ESC>") + " (" + sanitizeDiffLine(method, "<ESC>") + " " + sanitizeDiffLine(path, "<ESC>") + ")" + reset)
}

type promptController interface {
	SubmitPrompt(session.PromptSubmission) (session.Submission, error)
	PendingInputs(string) []session.QueuedPrompt
	CancelInput(string, string) error
}

func (u *UI) SubmitRemotePrompt(actor string, input session.PromptSubmission) (session.Submission, error) {
	// A prompt cannot start on a manager being replaced by resume or deletion.
	// Keep its recency update in the same persistence transaction.
	p := u.persistence
	if p != nil {
		p.Lock()
		defer p.Unlock()
	}
	u.view.mu.Lock()
	manager := u.manager
	u.view.mu.Unlock()
	host, ok := manager.(promptController)
	if !ok {
		return session.Submission{}, fmt.Errorf("structured prompts unavailable")
	}
	if strings.HasPrefix(strings.TrimSpace(input.Prompt), "/") {
		return session.Submission{}, fmt.Errorf("use the command endpoint for slash commands")
	}
	input.Source = "browser"
	input.Actor = actor
	sub, err := host.SubmitPrompt(input)
	if err == nil && p != nil {
		p.RecordPromptLocked()
		u.requestSessionSave()
	}
	u.signalPresentation()
	return sub, err
}
func (u *UI) CancelRemoteInput(agentID, promptID string) error {
	host, ok := u.manager.(promptController)
	if !ok {
		return fmt.Errorf("pending input cancellation unavailable")
	}
	err := host.CancelInput(agentID, promptID)
	u.signalPresentation()
	return err
}

func (u *UI) CancelRemoteActive(agentID, observedID string) error {
	host, ok := u.manager.(interface{ CancelTask(string, string) error })
	if !ok {
		return fmt.Errorf("active cancellation unavailable")
	}
	err := host.CancelTask(agentID, observedID)
	u.signalPresentation()
	return err
}
