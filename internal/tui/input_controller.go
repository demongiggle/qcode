package tui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"qcode/internal/lineedit"
	"qcode/internal/llm"
	"qcode/internal/redaction"
	"qcode/internal/session"
)

// inputHost is the collaborator contract consumed by InputController.
// It decouples line editing, raw selectors, approvals, questionnaires,
// mode decisions, tab switching, and demo scripting from UI internals so
// InputController can be unit-tested independently.
type inputHost interface {
	Manager() AgentController
	ActiveAgentID() string
	Runner() Runner
	WorkingDirectory() string
	Redaction() *redaction.Policy
	ScreenSize() (width, height int)
	ColorEnabled() bool
	UnicodeEnabled() bool
	FixedInput() bool
	CurrentInputPrompt() string
	RestoreInputPrompt()
	ResetPage()
	BeginRawSelector()
	EndRawSelector()
	RenderInput(prompt, line string, pos int)
	PrintSystemMessage(message string)
	SignalUIEvent()
	SignalPresentation()
	UpdateActiveCancellation()
	HandlePendingPanelKey(key rune) bool
	ToggleActivityDetails()
	ShowPage(direction int)
	ShowScroll(direction int) bool
	ShowHistoryBoundary(beginning bool) bool
	ToggleQueuePanel()
	ToggleTodoPanel()
	RequestPlanView() bool
	ExecuteModeDecision(ctx context.Context, kind session.InteractionKind, decision string)
	SwitchRelative(direction int)
	RemoveAgentView(id string)
	SwitchAgent(id string) error
	RepaintActive()
	RequestSessionSave()
	UpdateCommandMenu(line string)
	DismissCommandMenu()
	SavedViewportState() (browsing bool, anchor historyPosition)
	RestoreViewportState(browsing bool, anchor historyPosition)
	HasView(id string) bool
}

// InputController owns terminal input reading, line-editor hooks, interactive
// raw-selector orchestration, per-tab drafts, directory approvals, inline
// questionnaires, mode decisions, tab/closure queues, and demo prompt scripting.
// Its internal mutexes are leaf locks and are never held while calling host methods.
type InputController struct {
	hostMu sync.RWMutex
	host   inputHost

	in       *os.File
	terminal *lineedit.Terminal
	input    *interruptReader

	composerReading      bool
	clearedLine          bool
	observedTaskID       string
	submissionIntent     session.SubmissionIntent
	deferredInteractions map[string]bool

	stateMu             sync.RWMutex
	drafts              map[string]string
	memoDrafts          map[string]bool // Mask drafts placed by /memo until cleared or submitted.
	images              map[string][]llm.Image
	questionnaireActive bool
	panel               *temporaryPanel

	approvalMu sync.Mutex
	approvals  map[string][]*approvalRequest

	questionMu sync.Mutex
	questions  []*questionRequest

	modeDecisionMu sync.Mutex
	modeDecisions  []*modeDecisionRequest

	planViewMu sync.Mutex
	planViews  []string

	tabMu           sync.Mutex
	pendingTab      int
	pendingClosures map[string]bool

	demoPrompts     []string
	demoPromptDelay time.Duration
	demoQueueDelay  time.Duration
}

// NewInputController creates a standalone InputController bound to host.
func NewInputController(in *os.File, reader *interruptReader, terminal *lineedit.Terminal, host inputHost) *InputController {
	return &InputController{
		host:                 host,
		in:                   in,
		terminal:             terminal,
		input:                reader,
		drafts:               make(map[string]string),
		deferredInteractions: make(map[string]bool),
		approvals:            make(map[string][]*approvalRequest),
	}
}

// SetHost binds the collaborator host.
func (c *InputController) SetHost(host inputHost) {
	c.hostMu.Lock()
	c.host = host
	c.hostMu.Unlock()
}

func (c *InputController) ensureHost(host inputHost) *InputController {
	c.hostMu.Lock()
	if c.host == nil {
		c.host = host
	}
	c.hostMu.Unlock()
	return c
}

func (c *InputController) currentHost() inputHost {
	c.hostMu.RLock()
	host := c.host
	c.hostMu.RUnlock()
	return host
}

func (c *InputController) Terminal() *lineedit.Terminal { return c.terminal }
func (c *InputController) Reader() *interruptReader     { return c.input }
func (c *InputController) In() *os.File                 { return c.in }

func (c *InputController) IsRaw() bool {
	if c.input == nil {
		return false
	}
	c.input.mu.Lock()
	raw := c.input.raw
	c.input.mu.Unlock()
	return raw
}

func (c *InputController) StartInput() {
	if c.input != nil {
		c.input.start()
	}
}

// Pause the fixed composer without clearing the draft or moving its cursor.
// A report is also interruptible. Question reads never consume this signal.
func (c *InputController) interruptForQuestion() {
	if host := c.currentHost(); host != nil && host.FixedInput() && c.input != nil {
		select {
		case c.input.pause <- struct{}{}:
		default:
		}
		return
	}
	c.InterruptLine()
}

func (c *InputController) InterruptLine() {
	if c.input != nil {
		c.input.interruptLine()
	}
}

func (c *InputController) Inject(data []byte) {
	if c.input != nil {
		c.input.inject(data)
	}
}

func (c *InputController) InjectDraft(draft string) {
	if c.input != nil {
		c.input.injectDraft(draft)
	}
}

func (c *InputController) SetCancel(fn func()) {
	if c.input != nil {
		c.input.setCancel(fn)
	}
}

func (c *InputController) SwapCancel(fn func()) func() {
	if c.input == nil {
		return nil
	}
	return c.input.swapCancel(fn)
}

func (c *InputController) SetPrompt(label string) {
	if c.terminal != nil {
		c.terminal.SetPrompt(label)
	}
}

func (c *InputController) SetSize(width, height int) {
	if c.terminal != nil {
		c.terminal.SetSize(width, height)
	}
}

func (c *InputController) SetBracketedPasteMode(enabled bool) {
	if c.terminal != nil {
		c.terminal.SetBracketedPasteMode(enabled)
	}
}

func (c *InputController) SetEnhancedKeyboardMode(enabled bool) {
	if c.terminal != nil {
		c.terminal.SetEnhancedKeyboardMode(enabled)
	}
}

func (c *InputController) DisplayInput(line string, pos int) (string, int) {
	if c.terminal == nil {
		return line, pos
	}
	return c.terminal.DisplayInput(line, pos)
}

func (c *InputController) SubmissionKey() rune {
	if c.terminal == nil {
		return 0
	}
	return c.terminal.SubmissionKey
}

func (c *InputController) WriteTerminal(data []byte) (int, error) {
	if c.terminal == nil {
		return len(data), nil
	}
	return c.terminal.Write(data)
}

func (c *InputController) ReadLine() (string, error) {
	return c.terminal.ReadLine()
}

// RunRawSelector switches the interrupt reader into raw selector mode, opens
// the terminal's command view region, invokes fn, and always restores both.
func (c *InputController) RunRawSelector(fn func(in *interruptReader) error) error {
	host := c.currentHost()
	if c.input != nil {
		c.input.setRaw(true)
	}
	if host != nil {
		host.BeginRawSelector()
	}
	defer func() {
		if c.input != nil {
			c.input.setRaw(false)
		}
		if host != nil {
			host.EndRawSelector()
		}
	}()
	return fn(c.input)
}

// InstallHooks wires line-editor callbacks and interrupt-reader key handlers
// to the controller and its host.
func (c *InputController) InstallHooks() {
	host := c.currentHost()
	if c.terminal != nil {
		c.terminal.AutoCompleteCallback = c.CompleteSlashCommand
		c.terminal.SubmitOnTab = func(line string) bool {
			c.ObserveComposerTask()
			line = strings.TrimSpace(line)
			if !c.composerReading || c.observedTaskID == "" || strings.HasPrefix(line, "/") {
				return false
			}
			return line != "" || host != nil && len(c.draftImages(host.ActiveAgentID())) > 0
		}
		c.terminal.SubmitOnEscape = func() bool { return true }
		c.terminal.KeyHandler = func(key rune) bool {
			if host == nil {
				return false
			}
			if c.composerReading {
				// Tab switches, Ctrl+C and interaction wakeups use Ctrl+U then
				// Enter. That synthetic empty line must never submit attachments.
				if key != '\r' {
					c.clearedLine = key == rune(ctrlU)
				}
				if key == '\x16' { // Ctrl+V
					c.attachImage(host, "")
					return true
				}
				if key == 127 && c.terminal.AtStart() && c.removeImage(host.ActiveAgentID()) {
					return true
				}
			}
			if key == '\x0f' { // Ctrl+O
				host.ToggleActivityDetails()
				return true
			}
			c.ObserveComposerTask()
			return host.HandlePendingPanelKey(key)
		}
	}
	if c.input != nil && host != nil {
		c.input.setPageHandler(host.ShowPage)
		c.input.setScrollHandler(host.ShowScroll)
		c.input.setHistoryBoundaryHandler(host.ShowHistoryBoundary)
		c.input.setQueueHandler(host.ToggleQueuePanel)
		c.input.setTodoHandler(host.ToggleTodoPanel)
		c.input.setPlanHandler(host.RequestPlanView)
		c.input.setTabHandler(c.RequestTabSwitch)
	}
}

// ObserveComposerTask refreshes the composer's observed busy task identity.
// It retains a previously observed task ID if another task replaces it, so a
// submission cannot silently steer the next queued task.
func (c *InputController) ObserveComposerTask() {
	host := c.currentHost()
	if !c.composerReading || host == nil {
		return
	}
	manager := host.Manager()
	if manager == nil {
		return
	}
	if summary, err := manager.Summary(host.ActiveAgentID()); err == nil {
		if summary.ActiveTaskID == "" || c.observedTaskID == "" {
			c.observedTaskID = summary.ActiveTaskID
		}
	}
}

// ReadComposerLine reads one line from the interactive composer, updating
// observed task tracking, Esc deferral, submission intent, and command menu.
func (c *InputController) ReadComposerLine() (line string, escaped bool, err error) {
	host := c.currentHost()
	c.observedTaskID = ""
	if host != nil {
		if manager := host.Manager(); manager != nil {
			if summary, sumErr := manager.Summary(host.ActiveAgentID()); sumErr == nil {
				c.observedTaskID = summary.ActiveTaskID
			}
		}
	}
	c.composerReading = true
	c.clearedLine = false
	if c.input != nil {
		c.input.mu.Lock()
		c.input.composer = true
		c.input.mu.Unlock()
	}
	line, err = c.ReadLine()
	if c.input != nil {
		c.input.mu.Lock()
		c.input.composer = false
		c.input.mu.Unlock()
	}
	c.composerReading = false
	if err == errComposerPaused {
		return "", true, nil
	}
	if _, remote := err.(remoteCommand); remote {
		c.terminal.SetExpandedDraft("")
		if host != nil {
			host.DismissCommandMenu()
		}
		return "", false, err
	}
	if err == nil && c.SubmissionKey() == 27 {
		if host != nil {
			c.SetInteractionDeferred(host.ActiveAgentID(), false)
		}
		c.RememberDraft(line)
		return line, true, nil
	}
	c.submissionIntent = session.IntentAutomatic
	if c.SubmissionKey() == '\t' {
		c.submissionIntent = session.IntentQueue
	}
	if host != nil {
		host.DismissCommandMenu()
	}
	return line, c.clearedLine && line == "" && err == nil, err
}

func (c *InputController) SubmissionContext() (string, session.SubmissionIntent) {
	return c.observedTaskID, c.submissionIntent
}

func (c *InputController) IsInteractionDeferred(agentID string) bool {
	return c.deferredInteractions != nil && c.deferredInteractions[agentID]
}

func (c *InputController) SetInteractionDeferred(agentID string, deferred bool) {
	if c.deferredInteractions == nil {
		c.deferredInteractions = make(map[string]bool)
	}
	c.deferredInteractions[agentID] = deferred
}

func (c *InputController) DeleteDeferredInteraction(agentID string) {
	delete(c.deferredInteractions, agentID)
}

func (c *InputController) ResetInteractions() {
	c.deferredInteractions = make(map[string]bool)
	c.observedTaskID = ""
	c.tabMu.Lock()
	c.pendingTab = 0
	c.tabMu.Unlock()
}

func (c *InputController) Draft(id string) string {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	if c.drafts == nil {
		return ""
	}
	return c.drafts[id]
}

func (c *InputController) SetDraft(id, text string) bool {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if c.drafts == nil {
		c.drafts = make(map[string]string)
	}
	if text == "" {
		delete(c.memoDrafts, id)
	}
	if c.drafts[id] == text {
		return false
	}
	c.drafts[id] = text
	return true
}

func (c *InputController) setMemoDraft(id, text string) {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if c.memoDrafts == nil {
		c.memoDrafts = make(map[string]bool)
	}
	if c.drafts == nil {
		c.drafts = make(map[string]string)
	}
	c.memoDrafts[id] = true
	c.drafts[id] = text
}

func (c *InputController) isMemoDraft(id string) bool {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.memoDrafts[id]
}

func (c *InputController) ClearDraft(id string) {
	c.SetDraft(id, "")
}

func (c *InputController) DeleteDraft(id string) {
	c.stateMu.Lock()
	delete(c.drafts, id)
	delete(c.memoDrafts, id)
	delete(c.images, id)
	c.stateMu.Unlock()
}

func (c *InputController) DraftsSnapshot() map[string]string {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	out := make(map[string]string, len(c.drafts))
	for id, draft := range c.drafts {
		out[id] = draft
	}
	return out
}

func (c *InputController) ReplaceDrafts(drafts map[string]string) {
	c.stateMu.Lock()
	c.images = nil
	c.memoDrafts = nil
	if drafts == nil {
		c.drafts = make(map[string]string)
	} else {
		c.drafts = drafts
	}
	c.stateMu.Unlock()
}

func (c *InputController) RememberDraft(line string) {
	host := c.currentHost()
	if host == nil || host.Manager() == nil {
		return
	}
	if c.SetDraft(host.ActiveAgentID(), line) {
		host.SignalPresentation()
	}
}

func (c *InputController) CompleteSlashCommand(line string, pos int, key rune) (string, int, bool) {
	host := c.currentHost()
	fixed := host != nil && host.FixedInput()
	if fixed {
		if key == '\t' {
			if completed, completedPos, ok := completeSlashSubcommand(line, pos); ok {
				c.RememberDraft(completed)
				return completed, completedPos, true
			}
			matches := matchingSlashCommands(line)
			if len(matches) > 0 {
				return matches[0].name, len(matches[0].name), true
			}
		}
		return line, pos, false
	}
	if key == '\t' {
		if completed, completedPos, ok := completeSlashSubcommand(line, pos); ok {
			if host != nil {
				host.UpdateCommandMenu(completed)
			}
			c.RememberDraft(completed)
			return completed, completedPos, true
		}
		matches := matchingSlashCommands(line)
		if len(matches) == 0 {
			if host != nil {
				host.UpdateCommandMenu(line)
			}
			return line, pos, false
		}
		completed := matches[0].name
		if host != nil {
			host.UpdateCommandMenu(completed)
		}
		c.RememberDraft(completed)
		return completed, len(completed), true
	}
	if key == '\n' {
		// Shift+Enter / Ctrl+Enter inserts a line break instead of
		// submitting. Update the slash menu (a newline hides it) and keep
		// the draft so the multiline prompt survives repaints.
		// Enforce the same length cap as the line editor so autocomplete
		// cannot bypass it; the editor also checks before invoking us.
		if pos < 0 || pos > len(line) {
			return line, pos, false
		}
		if len([]rune(line)) >= lineedit.MaxLineLength {
			if host != nil {
				host.UpdateCommandMenu(line)
			}
			return line, pos, false
		}
		newLine := line[:pos] + "\n" + line[pos:]
		if host != nil {
			host.UpdateCommandMenu(newLine)
		}
		c.RememberDraft(newLine)
		return newLine, pos + 1, true
	}
	if key < 32 || key >= 0xd800 || pos < 0 || pos > len(line) {
		return line, pos, false
	}
	inserted := string(key)
	newLine := line[:pos] + inserted + line[pos:]
	if host != nil {
		host.UpdateCommandMenu(newLine)
	}
	c.RememberDraft(newLine)
	return newLine, pos + len(inserted), true
}

func (c *InputController) ReadChoice(prompt string) (bool, error) {
	host := c.currentHost()
	color := host != nil && host.ColorEnabled()
	if color {
		prompt = strings.NewReplacer("[c]", bold+"[c]"+reset+yellow, "[l]", bold+"[l]"+reset+yellow).Replace(prompt)
	}
	c.SetPrompt(panelStyle(prompt, yellow, color))
	defer c.SetPrompt(inputPrompt)
	for {
		line, err := c.ReadLine()
		if err != nil {
			return false, err
		}
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "c", "continue", "y", "yes":
			return true, nil
		case "l", "leave", "n", "no", "":
			return false, nil
		default:
			if host != nil {
				host.PrintSystemMessage(panelStyle("Enter c to continue or l to leave.", yellow, color))
			}
		}
	}
}

// ApproveDirectory implements the interactive callback used by sandboxed file
// tools and request_directory_access.
func (c *InputController) ApproveDirectory(ctx context.Context, requested, proposed string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	host := c.currentHost()
	var policy *redaction.Policy
	if host != nil {
		policy = host.Redaction()
		host.ResetPage()
		host.PrintSystemMessage(yellow + "Additional directory access requested: " + sanitizeDiffLine(requested, "<ESC>") + reset)
	}
	color := host != nil && host.ColorEnabled()
	directory := sanitizeDiffLine(policy.Text(redaction.Terminal, proposed), "<ESC>")
	line, err := c.readLocalPrompt(panelStyle("Directory to grant (", yellow, color) + panelStyle("Enter", bold+cyan, color) + panelStyle(" for "+directory+"): ", yellow, color))
	if c.SubmissionKey() == 27 {
		return "", false, errQuestionDeferred
	}
	if err != nil {
		return "", false, err
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	selected := strings.TrimSpace(line)
	if selected == "" {
		selected = proposed
	}
	if !filepath.IsAbs(selected) && host != nil {
		selected = filepath.Join(host.WorkingDirectory(), selected)
	}
	sensitive := false
	if home, homeErr := os.UserHomeDir(); homeErr == nil && pathContainsForUI(selected, home) {
		sensitive = true
		if host != nil {
			host.PrintSystemMessage(yellow + bold + "Warning: this grant exposes your home directory or an ancestor containing it." + reset)
		}
	}
	answer, err := c.readLocalPrompt(confirmationPrompt("Grant read/write access to "+sanitizeDiffLine(selected, "<ESC>")+" for this session?", color))
	if c.SubmissionKey() == 27 {
		return "", false, errQuestionDeferred
	}
	if err != nil {
		return "", false, err
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	approved := strings.EqualFold(strings.TrimSpace(answer), "y") || strings.EqualFold(strings.TrimSpace(answer), "yes")
	if approved && sensitive {
		confirmation, confirmErr := c.readLocalPrompt(panelStyle("Confirm broad home access by typing YES: ", yellow+bold, color))
		if c.SubmissionKey() == 27 {
			return "", false, errQuestionDeferred
		}
		if confirmErr != nil {
			return "", false, confirmErr
		}
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		approved = strings.TrimSpace(confirmation) == "YES"
	}
	return selected, approved, nil
}

// Queue the prompt for the UI goroutine, where it runs only while the
// requesting agent's tab is active.
func (c *InputController) requestLocalApproval(ctx context.Context, id string, prompt func() (string, bool, error)) (string, bool, error) {
	host := c.currentHost()
	request := &approvalRequest{prompt: prompt, result: make(chan approvalResult, 1)}
	active := host != nil && host.ActiveAgentID() == id
	var manager AgentController
	if host != nil {
		manager = host.Manager()
	}
	c.approvalMu.Lock()
	if c.approvals == nil {
		c.approvals = make(map[string][]*approvalRequest)
	}
	c.approvals[id] = append(c.approvals[id], request)
	c.approvalMu.Unlock()
	if manager != nil {
		manager.SetWaitingForApproval(id, true)
	}
	if active {
		c.InterruptLine()
	}
	select {
	case result := <-request.result:
		return result.selected, result.approved, result.err
	case <-ctx.Done():
		c.removeApprovalRequest(id, request)
		if manager != nil {
			manager.SetWaitingForApproval(id, false)
		}
		return "", false, ctx.Err()
	}
}

// AgentDirectoryApprover permits either the local terminal or the interaction
// broker to answer sandbox access requests.
func (c *InputController) AgentDirectoryApprover(id string) func(context.Context, string, string) (string, bool, error) {
	local := func(ctx context.Context, requested, proposed string) (string, bool, error) {
		return c.requestLocalApproval(ctx, id, func() (string, bool, error) {
			return c.ApproveDirectory(ctx, requested, proposed)
		})
	}
	host := c.currentHost()
	var manager AgentController
	if host != nil {
		manager = host.Manager()
	}
	brokerOwner, ok := manager.(interactionController)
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
		host.SignalPresentation()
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
			host.SignalPresentation()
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
			c.InterruptLine()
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

func (c *InputController) removeApprovalRequest(id string, target *approvalRequest) {
	c.approvalMu.Lock()
	defer c.approvalMu.Unlock()
	queue := c.approvals[id]
	for i, request := range queue {
		if request == target {
			c.approvals[id] = append(queue[:i], queue[i+1:]...)
			return
		}
	}
}

func (c *InputController) HandlePendingApproval(ctx context.Context) {
	host := c.currentHost()
	if host == nil {
		return
	}
	activeID := host.ActiveAgentID()
	if c.IsInteractionDeferred(activeID) {
		return
	}
	manager := host.Manager()
	if manager == nil {
		return
	}
	c.approvalMu.Lock()
	queue := c.approvals[activeID]
	if len(queue) == 0 {
		c.approvalMu.Unlock()
		return
	}
	request := queue[0]
	c.approvals[activeID] = queue[1:]
	c.approvalMu.Unlock()
	c.SetCancel(nil)
	selected, approved, err := request.prompt()
	if errors.Is(err, errQuestionDeferred) {
		c.SetInteractionDeferred(activeID, true)
		c.approvalMu.Lock()
		c.approvals[activeID] = append([]*approvalRequest{request}, c.approvals[activeID]...)
		c.approvalMu.Unlock()
		host.UpdateActiveCancellation()
		if draft := c.Draft(activeID); draft != "" {
			c.InjectDraft(draft)
		}
		return
	}
	select {
	case request.result <- approvalResult{selected: selected, approved: approved, err: err}:
	case <-ctx.Done():
	}
	manager.SetWaitingForApproval(activeID, false)
	host.UpdateActiveCancellation()
}

func (c *InputController) RequestTabSwitch(direction int) {
	c.tabMu.Lock()
	c.pendingTab = direction
	c.tabMu.Unlock()
	if host := c.currentHost(); host != nil {
		host.SignalUIEvent()
	}
	c.InterruptLine()
}

func (c *InputController) HasPendingTab() bool {
	c.tabMu.Lock()
	pending := c.pendingTab != 0
	c.tabMu.Unlock()
	return pending
}

func (c *InputController) HandlePendingTabSwitch() {
	c.tabMu.Lock()
	direction := c.pendingTab
	c.pendingTab = 0
	c.tabMu.Unlock()
	if direction == 0 {
		return
	}
	host := c.currentHost()
	if host == nil {
		return
	}
	if c.terminal != nil && host.FixedInput() {
		c.terminal.SetExpandedDraft("")
	}
	host.SwitchRelative(direction)
	activeID := host.ActiveAgentID()
	if draft := c.Draft(activeID); draft != "" && !c.HasPendingQuestion(activeID) {
		if c.terminal != nil && c.isMemoDraft(activeID) {
			c.terminal.SetExpandedDraft(draft)
		} else {
			c.InjectDraft(draft)
		}
	}
}

func (c *InputController) ClearPendingClosures() {
	c.tabMu.Lock()
	c.pendingClosures = nil
	c.tabMu.Unlock()
}

func (c *InputController) QueueAgentClosures(ids []string) {
	host := c.currentHost()
	if host == nil {
		return
	}
	var pending []string
	activeID := host.ActiveAgentID()
	for _, id := range ids {
		if host.HasView(id) {
			pending = append(pending, id)
		}
	}
	if len(pending) == 0 {
		return
	}
	c.tabMu.Lock()
	if c.pendingClosures == nil {
		c.pendingClosures = make(map[string]bool)
	}
	added, active := false, false
	for _, id := range pending {
		if c.pendingClosures[id] {
			continue
		}
		c.pendingClosures[id] = true
		added = true
		active = active || activeID == id
	}
	c.tabMu.Unlock()
	if !added {
		return
	}
	host.SignalUIEvent()
	host.SignalPresentation()
	if active {
		c.InterruptLine()
	}
}

// HandlePendingAgentClosures applies queued agent tab closures on the UI
// goroutine so runner and line-editor switches stay serialized.
func (c *InputController) HandlePendingAgentClosures() {
	c.tabMu.Lock()
	ids := c.pendingClosures
	c.pendingClosures = nil
	c.tabMu.Unlock()
	if len(ids) == 0 {
		return
	}
	host := c.currentHost()
	if host == nil {
		return
	}
	fallback := ids[host.ActiveAgentID()]
	if fallback {
		_ = host.SwitchAgent("main")
	}
	for id := range ids {
		c.DeleteDeferredInteraction(id)
		c.ClearAgentState(id)
		host.RemoveAgentView(id)
	}
	if fallback {
		if draft := c.Draft("main"); draft != "" {
			c.InjectDraft(draft)
		}
	}
	host.SignalPresentation()
	host.RequestSessionSave()
	host.RepaintActive()
}

// ClearAgentState drops per-agent drafts and cancels any pending approvals,
// questions, or mode decisions belonging to id.
func (c *InputController) ClearAgentState(id string) {
	c.DeleteDraft(id)
	c.approvalMu.Lock()
	for _, request := range c.approvals[id] {
		select {
		case request.result <- approvalResult{err: context.Canceled}:
		default:
		}
	}
	delete(c.approvals, id)
	c.approvalMu.Unlock()

	c.questionMu.Lock()
	keptQuestions := c.questions[:0]
	for _, request := range c.questions {
		if request.agentID == id {
			select {
			case request.result <- questionResult{err: context.Canceled}:
			default:
			}
		} else {
			keptQuestions = append(keptQuestions, request)
		}
	}
	c.questions = keptQuestions
	c.questionMu.Unlock()

	c.modeDecisionMu.Lock()
	keptDecisions := c.modeDecisions[:0]
	for _, request := range c.modeDecisions {
		if request.agentID != id {
			keptDecisions = append(keptDecisions, request)
		}
	}
	c.modeDecisions = keptDecisions
	c.modeDecisionMu.Unlock()
}

// SetDemoPromptScript configures prompts injected into the line editor after
// the interactive UI starts (--demo recording mode).
func (c *InputController) SetDemoPromptScript(prompts []string, firstDelay, queueDelay time.Duration) {
	c.demoPrompts = append([]string(nil), prompts...)
	c.demoPromptDelay = firstDelay
	c.demoQueueDelay = queueDelay
}

func (c *InputController) StartDemoPromptScript(ctx context.Context) func() {
	if len(c.demoPrompts) == 0 || c.input == nil {
		return func() {}
	}
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for index, prompt := range c.demoPrompts {
			delay := c.demoQueueDelay
			if index == 0 {
				delay = c.demoPromptDelay
			}
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return
			case <-done:
				timer.Stop()
				return
			}
			key := "\r"
			if index > 0 {
				key = "\t"
			}
			c.input.inject([]byte(strings.TrimSpace(prompt) + key))
		}
	}()
	return func() {
		close(done)
		<-stopped
	}
}

// uiInputHost adapts *UI to inputHost.
type uiInputHost struct {
	ui *UI
}

func (h uiInputHost) Manager() AgentController {
	h.ui.view.Lock()
	defer h.ui.view.Unlock()
	return h.ui.manager
}

func (h uiInputHost) ActiveAgentID() string {
	h.ui.view.Lock()
	defer h.ui.view.Unlock()
	return h.ui.activeAgent
}

func (h uiInputHost) Runner() Runner {
	h.ui.view.Lock()
	defer h.ui.view.Unlock()
	return h.ui.runner
}

func (h uiInputHost) WorkingDirectory() string {
	h.ui.view.Lock()
	defer h.ui.view.Unlock()
	return h.ui.workingDirectory()
}

func (h uiInputHost) Redaction() *redaction.Policy { return h.ui.view.redaction }

func (h uiInputHost) ScreenSize() (int, int) {
	h.ui.view.Lock()
	defer h.ui.view.Unlock()
	return h.ui.view.width, h.ui.view.height
}

func (h uiInputHost) ColorEnabled() bool {
	return h.ui.view.ColorEnabled()
}

func (h uiInputHost) UnicodeEnabled() bool {
	h.ui.view.Lock()
	defer h.ui.view.Unlock()
	return h.ui.view.unicode
}

func (h uiInputHost) FixedInput() bool { return h.ui.view.fixedInput }

func (h uiInputHost) CurrentInputPrompt() string { return h.ui.currentInputPrompt() }
func (h uiInputHost) RestoreInputPrompt()        { h.ui.restorePlanPrompt() }
func (h uiInputHost) ResetPage()                 { h.ui.termView().ResetPage() }
func (h uiInputHost) BeginRawSelector()          { h.ui.termView().BeginRawSelector() }
func (h uiInputHost) EndRawSelector()            { h.ui.termView().EndRawSelector() }
func (h uiInputHost) RenderInput(p, l string, pos int) {
	h.ui.termView().RenderInput(p, l, pos)
}
func (h uiInputHost) PrintSystemMessage(m string) { h.ui.view.PrintSystemMessage(m) }
func (h uiInputHost) SignalUIEvent()              { h.ui.signalUIEvent() }
func (h uiInputHost) SignalPresentation()         { h.ui.signalPresentation() }
func (h uiInputHost) UpdateActiveCancellation()   { h.ui.updateActiveCancellation() }
func (h uiInputHost) HandlePendingPanelKey(k rune) bool {
	return h.ui.termView().HandlePendingPanelKey(k)
}
func (h uiInputHost) ToggleActivityDetails()          { h.ui.termView().ToggleActivityDetails() }
func (h uiInputHost) ShowPage(d int)                  { h.ui.termView().ShowPage(d) }
func (h uiInputHost) ShowScroll(d int) bool           { return h.ui.termView().ShowScroll(d) }
func (h uiInputHost) ShowHistoryBoundary(b bool) bool { return h.ui.termView().ShowHistoryBoundary(b) }
func (h uiInputHost) ToggleQueuePanel()               { h.ui.termView().ToggleQueuePanel() }
func (h uiInputHost) ToggleTodoPanel()                { h.ui.termView().ToggleTodoPanel() }
func (h uiInputHost) RequestPlanView() bool           { return h.ui.inputCtrl().RequestPlanView() }
func (h uiInputHost) SwitchRelative(d int)            { h.ui.switchRelative(d) }
func (h uiInputHost) RemoveAgentView(id string)       { h.ui.RemoveAgentView(id) }
func (h uiInputHost) SwitchAgent(id string) error     { return h.ui.switchAgent(id) }
func (h uiInputHost) RepaintActive()                  { h.ui.termView().RepaintActive() }
func (h uiInputHost) RequestSessionSave()             { h.ui.requestSessionSave() }
func (h uiInputHost) UpdateCommandMenu(line string)   { h.ui.view.commandMenu.updateForLine(line) }
func (h uiInputHost) DismissCommandMenu()             { h.ui.view.commandMenu.dismiss(h.ui.view.out) }

func (h uiInputHost) ExecuteModeDecision(ctx context.Context, kind session.InteractionKind, decision string) {
	switch kind {
	case session.InteractionPlanDecision:
		switch decision {
		case planDecisionImplement, planDecisionOptions[0]:
			h.ui.implementApprovedPlan()
		case planDecisionImplementWithModel, planDecisionOptions[1]:
			h.ui.handlePlanActWithModelSelection(ctx)
		case planDecisionStay, planDecisionOptions[2]:
			h.ui.view.PrintSystemMessage(green + "Plan saved; staying in Plan mode. Press Alt+P to review it." + reset)
		}
	case session.InteractionSkillPlanDecision:
		switch decision {
		case "create", skillPlanDecisionOptions[0]:
			h.ui.createApprovedSkill()
		case "stay", skillPlanDecisionOptions[1]:
			h.ui.view.PrintSystemMessage(green + "Skill draft saved; staying in Skill Plan mode. Press Alt+P to review it." + reset)
		}
	}
}

func (h uiInputHost) SavedViewportState() (bool, historyPosition) {
	h.ui.view.Lock()
	defer h.ui.view.Unlock()
	v := h.ui.termView().ActiveViewportLocked()
	browsing, anchor := v.browsing, v.anchor
	return browsing, anchor
}

func (h uiInputHost) RestoreViewportState(browsing bool, anchor historyPosition) {
	h.ui.view.Lock()
	v := h.ui.termView().ActiveViewportLocked()
	v.browsing = browsing
	v.anchor = anchor
	h.ui.view.Unlock()
}

func (h uiInputHost) HasView(id string) bool {
	h.ui.view.Lock()
	defer h.ui.view.Unlock()
	return h.ui.views[id] != nil
}

func (u *UI) inputCtrl() *InputController {
	return u.inputController.ensureHost(uiInputHost{u})
}

// Unused import guard for io in case helper signatures evolve.
var _ = io.EOF
