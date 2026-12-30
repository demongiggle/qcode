package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"qcode/internal/config"
	"qcode/internal/session"
	"qcode/internal/transcript"
)

// Autoreview state machine rounds.
// 0 idle, N means reviewer pass N is in flight.
const (
	autoreviewRoundIdle  = 0
	autoreviewRoundFirst = 1
)

// normalizeAutoreviewRuns keeps persisted or UI values inside the supported
// range. Zero (unset) falls back to the default.
func normalizeAutoreviewRuns(runs int) int {
	if runs <= 0 {
		return config.DefaultAutoReviewRuns
	}
	if runs > config.MaxAutoReviewRuns {
		return config.MaxAutoReviewRuns
	}
	return runs
}

// autoreviewDelegationSource mirrors agent delegationSource ("delegation").
// Reviewer tasks submitted with this source cause the manager to queue an
// automatic delegation callback to main when the reviewer finishes.
const autoreviewDelegationSource = "delegation"

// autoreviewHost is the collaborator contract consumed by AutoreviewController.
// It isolates the autoreview loop and /autoreview command from UI internals so
// AutoreviewController can be tested independently.
type autoreviewHost interface {
	Manager() AgentController
	ActiveAgentID() string
	Display() historyDisplay
	WorkingDirectory() string
	PickReviewer(ctx context.Context, currentProvider, currentModel string) (provider, model string, ok bool)
	PersistAutoreviewPreference(enabled bool)
	PersistAutoreviewModel(provider, model string)
	PersistAutoreviewRuns(runs int)
	DrawStatusBar()
	ShowToast(message string)
	PrintSystemMessage(message string)
}

// AutoreviewController owns automatic review configuration, reviewer tab
// lifecycle, and the bounded review-loop state machine. Its mutex is a leaf
// lock and is never held while invoking host callbacks or manager methods.
type AutoreviewController struct {
	mu         sync.RWMutex
	host       autoreviewHost
	enabled    bool
	provider   string
	model      string
	reviewerID string
	runs       int
	round      int
}

// NewAutoreviewController creates a standalone AutoreviewController bound to host.
func NewAutoreviewController(host autoreviewHost) *AutoreviewController {
	return &AutoreviewController{host: host}
}

// SetHost binds the collaborator host if not already configured.
func (c *AutoreviewController) SetHost(host autoreviewHost) {
	c.mu.Lock()
	c.host = host
	c.mu.Unlock()
}

func (c *AutoreviewController) ensureHost(host autoreviewHost) *AutoreviewController {
	c.mu.Lock()
	if c.host == nil {
		c.host = host
	}
	c.mu.Unlock()
	return c
}

func (c *AutoreviewController) currentHost() autoreviewHost {
	c.mu.RLock()
	host := c.host
	c.mu.RUnlock()
	return host
}

// autoreviewBadge returns the AR status badge. It is always rendered first
// when autoreview is enabled and is never hidden by /statusline. It uses the
// same foreground-only segment style as the rest of the status bar (no
// background fill): the semantic yellow maps to the theme's Warning role via
// TransformANSI, so contrast follows the active palette like MODE and STEP.
// A filled badge cannot work here: under dark themes the Text foreground and
// the Warning background both resolve to near-white, yielding ~1.1:1 contrast.
func autoreviewBadge(color bool) string {
	if !color {
		return "[AR]"
	}
	return yellow + bold + "[AR]" + reset
}

// Enabled reports whether automatic review is on.
func (c *AutoreviewController) Enabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.enabled
}

// Reviewer returns the configured reviewer provider/model.
func (c *AutoreviewController) Reviewer() (provider, model string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.provider, c.model
}

// Runs returns the configured maximum number of reviewer passes.
func (c *AutoreviewController) Runs() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return normalizeAutoreviewRuns(c.runs)
}

// Round returns the current in-flight reviewer pass (0 when idle).
func (c *AutoreviewController) Round() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.round
}

// ReviewerID returns the active reusable reviewer agent ID, if any.
func (c *AutoreviewController) ReviewerID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.reviewerID
}

// Status reports enabled/provider/model atomically.
func (c *AutoreviewController) Status() (bool, string, string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.enabled, c.provider, c.model
}

// Configure installs persisted autoreview state at startup. Empty
// provider/model clears the reviewer; runs <= 0 uses the default limit.
func (c *AutoreviewController) Configure(enabled bool, provider, model string, runs int) {
	c.mu.Lock()
	c.enabled = enabled
	c.provider = strings.TrimSpace(provider)
	c.model = strings.TrimSpace(model)
	c.runs = normalizeAutoreviewRuns(runs)
	if !enabled {
		c.round = autoreviewRoundIdle
	}
	c.mu.Unlock()
	c.SyncToMain()
}

// SyncToMain schedules the prompt change for main's next run.
// Main may not exist yet at startup or during restore.
func (c *AutoreviewController) SyncToMain() {
	host := c.currentHost()
	if host == nil {
		return
	}
	manager := host.Manager()
	if manager == nil {
		return
	}
	enabled := c.Enabled()
	value, ok := manager.Runner("main")
	if !ok {
		return
	}
	if controller, ok := value.(interface{ SetAutoreviewEnabled(bool) }); ok {
		controller.SetAutoreviewEnabled(enabled)
	}
}

// StatusPrefix prepends the AR badge first when enabled.
func (c *AutoreviewController) StatusPrefix(bar string, unicode, color bool) string {
	return autoreviewPrefixFor(bar, c.Enabled(), unicode, color)
}

func autoreviewPrefixFor(bar string, enabled, unicode, color bool) string {
	if !enabled {
		return bar
	}
	badge := autoreviewBadge(color)
	if bar == "" {
		return badge
	}
	if !color {
		return badge + " " + bar
	}
	sep := statusSeparatorColored(unicode)
	return badge + sep + bar
}

// HandleCommand implements /autoreview [on|off|runs [n]]. Bare /autoreview
// opens the reviewer provider/model picker. It is main-tab only but
// intentionally works while main is busy: the toggle applies immediately and
// the next idle transition picks it up.
func (c *AutoreviewController) HandleCommand(ctx context.Context, fields []string) {
	host := c.currentHost()
	if host == nil {
		return
	}
	if host.Manager() != nil {
		if active := host.ActiveAgentID(); active != "" && active != "main" {
			host.PrintSystemMessage(yellow + "Autoreview is configured from the main tab." + reset)
			return
		}
	}
	if len(fields) >= 2 && fields[1] == "runs" {
		c.HandleRunsCommand(fields[2:])
		return
	}
	if len(fields) == 2 && (fields[1] == "on" || fields[1] == "off") {
		enabled := fields[1] == "on"
		provider, model := c.Reviewer()
		hasReviewer := strings.TrimSpace(provider) != "" && strings.TrimSpace(model) != ""
		if enabled && !hasReviewer {
			if !c.pickReviewer(ctx, host) {
				host.PrintSystemMessage(yellow + "Autoreview needs a reviewer model; pick one with /autoreview." + reset)
				return
			}
			provider, model = c.Reviewer()
			if strings.TrimSpace(provider) == "" || strings.TrimSpace(model) == "" {
				return
			}
			enabled = true
		}
		c.mu.Lock()
		c.enabled = enabled
		if !enabled {
			c.round = autoreviewRoundIdle
		}
		provider, model = c.provider, c.model
		c.mu.Unlock()
		c.SyncToMain()
		host.PersistAutoreviewPreference(enabled)
		host.DrawStatusBar()
		if enabled {
			msg := "Autoreview on."
			if provider != "" && model != "" {
				msg += " Reviewer: " + provider + "/" + model + "."
			}
			msg += fmt.Sprintf(" Max reviews: %d.", c.Runs())
			host.ShowToast(msg)
		} else {
			host.ShowToast("Autoreview off.")
		}
		return
	}
	if len(fields) == 1 {
		if !c.pickReviewer(ctx, host) {
			enabled, provider, model := c.Status()
			state := "off"
			if enabled {
				state = "on"
			}
			reviewer := "none"
			if strings.TrimSpace(provider) != "" && strings.TrimSpace(model) != "" {
				reviewer = provider + "/" + model
			}
			host.PrintSystemMessage("Autoreview: " + state + "; reviewer: " + reviewer + fmt.Sprintf("; runs: %d", c.Runs()))
			return
		}
		// Picker sets the reviewer and enables autoreview.
		enabled, provider, model := c.Status()
		host.DrawStatusBar()
		if enabled && provider != "" && model != "" {
			host.ShowToast("Autoreview on. Reviewer: " + provider + "/" + model + ".")
		}
		return
	}
	host.PrintSystemMessage(yellow + "Usage: /autoreview [on|off|runs [n]]" + reset)
}

func (c *AutoreviewController) runsReport() string {
	return fmt.Sprintf("Autoreview runs: %d (max %d).", c.Runs(), config.MaxAutoReviewRuns)
}

// HandleRunsCommand shows or sets the maximum number of reviewer passes per
// change. Values are validated and persisted to config.toml from main so the
// limit survives restarts.
func (c *AutoreviewController) HandleRunsCommand(args []string) {
	host := c.currentHost()
	if host == nil {
		return
	}
	if len(args) == 0 {
		host.PrintSystemMessage(c.runsReport())
		return
	}
	if len(args) != 1 {
		host.PrintSystemMessage(yellow + fmt.Sprintf("Usage: /autoreview runs [1-%d]", config.MaxAutoReviewRuns) + reset)
		return
	}
	runs, err := strconv.Atoi(args[0])
	if err != nil || runs < 1 || runs > config.MaxAutoReviewRuns {
		host.PrintSystemMessage(yellow + fmt.Sprintf("Autoreview runs must be between 1 and %d.", config.MaxAutoReviewRuns) + reset)
		return
	}
	c.mu.Lock()
	c.runs = runs
	c.mu.Unlock()
	host.PersistAutoreviewRuns(runs)
	host.ShowToast(fmt.Sprintf("Autoreview will run at most %d review(s) per change.", runs))
}

func (c *AutoreviewController) pickReviewer(ctx context.Context, host autoreviewHost) bool {
	currentProvider, currentModel := c.Reviewer()
	provider, model, ok := host.PickReviewer(ctx, currentProvider, currentModel)
	if !ok || strings.TrimSpace(provider) == "" || strings.TrimSpace(model) == "" {
		return false
	}
	provider = strings.TrimSpace(provider)
	model = strings.TrimSpace(model)
	c.mu.Lock()
	c.provider = provider
	c.model = model
	c.enabled = true
	c.mu.Unlock()
	c.SyncToMain()
	host.PersistAutoreviewModel(provider, model)
	host.PersistAutoreviewPreference(true)
	host.DrawStatusBar()
	return true
}

// buildAutoreviewPrompt composes the reviewer task. attempt is the 1-based
// reviewer pass and total is the configured maximum. When the workspace has
// version control the reviewer self-serves the diff; otherwise main sends its
// summary plus changed files and the reviewer reads those files.
func buildAutoreviewPrompt(summary session.Summary, hasGit bool, attempt, total int) string {
	if total < 1 {
		total = 1
	}
	if attempt < 1 {
		attempt = 1
	}
	followUp := attempt > 1
	final := total > 1 && attempt >= total
	var b strings.Builder
	if followUp {
		b.WriteString("You are a code reviewer doing a follow-up review after a fix. You cannot edit files (write/edit are disabled). Use shell only for searching and diffs (git diff, git log, grep); use read/list/search to inspect code.\n")
	} else {
		b.WriteString("You are a code reviewer. You cannot edit files (write/edit are disabled). Use shell only for searching and diffs (git diff, git log, grep); use read/list/search to inspect code.\n")
	}
	task := strings.TrimSpace(summary.CurrentTask)
	outcome := strings.TrimSpace(summary.LastOutcome)
	if task != "" {
		b.WriteString("Main task: " + truncateAutoreview(task, 1500) + "\n")
	}
	if outcome != "" && outcome != task {
		b.WriteString("Main summary of work done: " + truncateAutoreview(outcome, 2000) + "\n")
	}
	if len(summary.ChangedFiles) > 0 {
		joined := truncateAutoreview(strings.Join(summary.ChangedFiles, ","), 800)
		b.WriteString("Changed files: " + joined + "\n")
	}
	if hasGit {
		b.WriteString("The repository has version control. Run git status, git diff, and git log yourself to review the actual changes.\n")
	} else {
		b.WriteString("No version control was detected. Review the changed files listed above (read them directly) along with main's summary; main cannot provide a git diff.\n")
	}
	if followUp {
		b.WriteString(fmt.Sprintf("This is reviewer pass %d of %d after a fix. Focus on whether previously reported issues were addressed and whether the fix introduced new problems.\n", attempt, total))
	}
	if final {
		b.WriteString("This is the final review; no further reviewer pass will run after this one. Report remaining issues clearly.\n")
	}
	b.WriteString("Return a free-form verdict with findings (what is good, what must be fixed, file/line references). Main will judge your intent and apply a fix if you report issues, then may request another review within the configured limit. Be concise and specific.")
	return b.String()
}

func truncateAutoreview(s string, max int) string {
	s = strings.TrimSpace(s)
	if max <= 0 || len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

func (c *AutoreviewController) hasGit(host autoreviewHost) bool {
	cwd := strings.TrimSpace(host.WorkingDirectory())
	if cwd == "" {
		return false
	}
	st, err := os.Stat(filepath.Join(cwd, ".git"))
	return err == nil && st != nil
}

// MaybeTrigger starts a review when main becomes fully idle with an empty
// queue, a finished todo checklist, and no delegated workers still running.
// It is called from handleAgentEvent. Normal user tasks and delegated-work
// callbacks start the first review (round 0->1) only when the agent actually
// changed files, including delegated edits now attributed to main's callback
// summary; read-only answers and tasks where the agent explicitly opts out
// never trigger a review. Reviewer callbacks advance the bounded loop until
// runs passes have run.
func (c *AutoreviewController) MaybeTrigger(event session.Event) {
	host := c.currentHost()
	if host == nil {
		return
	}
	manager := host.Manager()
	if manager == nil {
		return
	}
	if event.Agent.ID != "main" {
		return
	}
	if event.Agent.Status != session.StatusCompleted {
		return
	}
	if strings.TrimSpace(event.Agent.CurrentTask) == "/compact" {
		return
	}
	c.mu.RLock()
	enabled := c.enabled
	provider := strings.TrimSpace(c.provider)
	model := strings.TrimSpace(c.model)
	runs := normalizeAutoreviewRuns(c.runs)
	round := c.round
	reviewerID := strings.TrimSpace(c.reviewerID)
	c.mu.RUnlock()
	if !enabled || provider == "" || model == "" {
		return
	}
	summary, err := manager.Summary("main")
	if err != nil {
		return
	}
	if summary.QueueDepth != 0 || summary.ActiveTaskID != "" {
		return
	}
	if summary.Status == session.StatusRunning || summary.Status == session.StatusWaitingForApproval || summary.Status == session.StatusClosing {
		return
	}
	display := host.Display()
	isReviewer := autoreviewIsReviewerCallback(event.Agent.CurrentTask, reviewerID, round)
	if isReviewer {
		// Reviewer callbacks advance the bounded loop without eligibility
		// checks: the review was already deemed necessary when it started,
		// and the reviewer itself is read-only.
		switch {
		case round > 0 && round < runs:
			c.startReview(host, manager, summary, round+1)
		case round > 0:
			c.mu.Lock()
			c.round = autoreviewRoundIdle
			c.mu.Unlock()
			transcript.PrintNotice(display, fmt.Sprintf("Autoreview finished after %d review(s).", round))
			host.DrawStatusBar()
		default:
			// Unexpected reviewer callback while idle; ignore.
		}
		return
	}
	if reason, skip := autoreviewSkipReason(summary); skip {
		// Read-only or explicitly-skipped work cancels any in-flight chain
		// so a stale reviewer verdict cannot restart the loop. Clean skips
		// stay silent to keep read-only answers quiet; explicit agent
		// skips print so the decision is visible.
		if round != autoreviewRoundIdle {
			c.mu.Lock()
			c.round = autoreviewRoundIdle
			c.mu.Unlock()
		}
		if reason == autoreviewSkipAgent {
			transcript.PrintNotice(display, "Autoreview skipped (agent requested no review).")
			host.DrawStatusBar()
		}
		return
	}
	// Defer new reviews while main's todo checklist is still unfinished or a
	// delegated worker is still running.
	if autoreviewTodoIncomplete(manager) || autoreviewHasBusyWorkers(manager, reviewerID) {
		return
	}
	switch {
	case round == autoreviewRoundIdle:
		c.startReview(host, manager, summary, autoreviewRoundFirst)
	case round != autoreviewRoundIdle:
		// New work (user task or delegated completion) landed while a
		// review chain was in flight; restart the chain for the latest
		// task so every change gets reviewed once.
		c.mu.Lock()
		c.round = autoreviewRoundIdle
		c.mu.Unlock()
		c.startReview(host, manager, summary, autoreviewRoundFirst)
	default:
		// Unreachable; kept to avoid review storms on future rounds.
	}
}

func autoreviewTodoIncomplete(manager AgentController) bool {
	if manager == nil {
		return false
	}
	value, ok := manager.Runner("main")
	if !ok || value == nil {
		return false
	}
	snapshotter, ok := value.(todoSnapshotController)
	if !ok || snapshotter == nil {
		return false
	}
	_, _, statuses, _, ok := snapshotter.TodoSnapshot()
	if !ok || len(statuses) == 0 {
		return false
	}
	for _, status := range statuses {
		if status != "done" {
			return true
		}
	}
	return false
}

func autoreviewHasBusyWorkers(manager AgentController, reviewerID string) bool {
	if manager == nil {
		return false
	}
	for _, summary := range manager.List() {
		if summary.ID == "" || summary.ID == "main" {
			continue
		}
		if reviewerID != "" && summary.ID == reviewerID {
			continue
		}
		switch summary.Status {
		case session.StatusRunning, session.StatusWaitingForApproval, session.StatusClosing:
			return true
		}
	}
	return false
}

// autoreviewIsReviewerCallback reports whether a main completion is the
// automatic callback from the reusable reviewer tab.
func autoreviewIsReviewerCallback(currentTask, reviewerID string, round int) bool {
	if !strings.Contains(currentTask, "Sub-agent callback") {
		return false
	}
	if strings.TrimSpace(reviewerID) != "" {
		return strings.Contains(currentTask, strings.TrimSpace(reviewerID))
	}
	// Fallback for tests and pre-ID state: treat in-flight callbacks as
	// reviewer callbacks to preserve the bounded loop.
	return round > autoreviewRoundIdle
}

// autoreview skip reasons for MaybeTrigger.
const (
	autoreviewSkipNone  = ""
	autoreviewSkipClean = "no file changes"
	autoreviewSkipAgent = "agent requested no review"
)

// autoreviewSkipReason reports whether the just-finished main task should not
// trigger a review.
func autoreviewSkipReason(summary session.Summary) (string, bool) {
	if !autoreviewHasChanges(summary) {
		return autoreviewSkipClean, true
	}
	if autoreviewAgentSkipped(summary.LastOutcome) {
		return autoreviewSkipAgent, true
	}
	return autoreviewSkipNone, false
}

func autoreviewHasChanges(summary session.Summary) bool {
	for _, path := range summary.ChangedFiles {
		if strings.TrimSpace(path) != "" {
			return true
		}
	}
	return false
}

func autoreviewAgentSkipped(outcome string) bool {
	lowered := strings.ToLower(outcome)
	for _, marker := range []string{
		"[skip review]",
		"[no review]",
		"no review needed",
		"no review required",
		"no code review needed",
	} {
		if strings.Contains(lowered, marker) {
			return true
		}
	}
	return false
}

func (c *AutoreviewController) startReview(host autoreviewHost, manager AgentController, mainSummary session.Summary, attempt int) {
	total := c.Runs()
	if attempt < 1 {
		attempt = 1
	}
	if attempt > total {
		attempt = total
	}
	display := host.Display()
	reviewerID, ok := c.ensureReviewer(manager, display)
	if !ok {
		return
	}
	prompt := buildAutoreviewPrompt(mainSummary, c.hasGit(host), attempt, total)
	submitted := false
	if prompter, ok := manager.(interface {
		SubmitPrompt(session.PromptSubmission) (session.Submission, error)
	}); ok {
		_, err := prompter.SubmitPrompt(session.PromptSubmission{
			AgentID: reviewerID,
			Prompt:  prompt,
			Intent:  session.IntentQueue,
			Source:  autoreviewDelegationSource,
			Actor:   "main",
		})
		if err == nil {
			submitted = true
		} else {
			transcript.PrintNotice(display, "Autoreview could not start review: "+err.Error())
			return
		}
	}
	if !submitted {
		if _, err := manager.Submit(reviewerID, prompt); err != nil {
			transcript.PrintNotice(display, "Autoreview could not start review: "+err.Error())
			return
		}
	}
	c.mu.Lock()
	c.round = attempt
	c.reviewerID = reviewerID
	c.mu.Unlock()
	label := fmt.Sprintf("Autoreview review %d/%d started", attempt, total)
	if attempt >= total && total > 1 {
		label = fmt.Sprintf("Autoreview final review %d/%d started", attempt, total)
	}
	transcript.PrintNotice(display, label+" with "+reviewerID+".")
	host.DrawStatusBar()
}

func (c *AutoreviewController) ensureReviewer(manager AgentController, display historyDisplay) (string, bool) {
	c.mu.RLock()
	provider := strings.TrimSpace(c.provider)
	model := strings.TrimSpace(c.model)
	existing := strings.TrimSpace(c.reviewerID)
	c.mu.RUnlock()
	if provider == "" || model == "" {
		transcript.PrintNotice(display, "Autoreview needs a reviewer model; pick one with /autoreview.")
		return "", false
	}
	if existing != "" {
		if summary, err := manager.Summary(existing); err == nil {
			if summary.Status != session.StatusClosing && summary.Status != session.StatusClosed {
				if summary.Model == model {
					restrictReviewerTools(manager, existing)
					return existing, true
				}
				// Reviewer model changed; close the stale tab when idle.
				if summary.Status != session.StatusRunning && summary.Status != session.StatusWaitingForApproval {
					_ = manager.Close(existing)
				} else {
					restrictReviewerTools(manager, existing)
					return existing, true
				}
			}
		}
	}
	// Reuse any live tab already named review to avoid tab spam.
	for _, summary := range manager.List() {
		if strings.EqualFold(strings.TrimSpace(summary.Name), "review") && summary.Status != session.StatusClosing && summary.Status != session.StatusClosed {
			if summary.Model == model {
				c.mu.Lock()
				c.reviewerID = summary.ID
				c.mu.Unlock()
				restrictReviewerTools(manager, summary.ID)
				return summary.ID, true
			}
		}
	}
	created, err := createAutoreviewReviewer(manager, provider, model)
	if err != nil {
		transcript.PrintNotice(display, "Autoreview could not create reviewer: "+err.Error())
		return "", false
	}
	c.mu.Lock()
	c.reviewerID = created.ID
	c.mu.Unlock()
	restrictReviewerTools(manager, created.ID)
	return created.ID, true
}

func createAutoreviewReviewer(manager AgentController, provider, model string) (session.Summary, error) {
	if creator, ok := manager.(interface {
		CreateWithProvider(string, session.CreationBackend) (session.Summary, error)
	}); ok {
		backend := session.CreationBackend{Provider: provider, ResolveProfile: true}
		summary, err := creator.CreateWithProvider(model, backend)
		if err == nil {
			_ = manager.Rename(summary.ID, "review")
			return summary, nil
		}
		// Fall through to plain creation when the backend path fails.
		_ = err
	}
	summary, err := manager.Create(model)
	if err != nil {
		return session.Summary{}, err
	}
	_ = manager.Rename(summary.ID, "review")
	return summary, nil
}

func restrictReviewerTools(manager AgentController, id string) {
	value, ok := manager.Runner(id)
	if !ok {
		return
	}
	runner, ok := value.(toolRunner)
	if !ok {
		return
	}
	for _, name := range []string{"write", "edit"} {
		func() {
			defer func() { _ = recover() }()
			runner.ToggleTool(name, false)
		}()
	}
}

// uiAutoreviewHost adapts *UI to autoreviewHost.
type uiAutoreviewHost struct {
	ui *UI
}

func (h uiAutoreviewHost) Manager() AgentController {
	h.ui.view.Lock()
	defer h.ui.view.Unlock()
	return h.ui.manager
}

func (h uiAutoreviewHost) ActiveAgentID() string {
	h.ui.view.Lock()
	defer h.ui.view.Unlock()
	return h.ui.activeAgent
}

func (h uiAutoreviewHost) Display() historyDisplay {
	h.ui.view.Lock()
	defer h.ui.view.Unlock()
	return h.ui.view.display
}

func (h uiAutoreviewHost) WorkingDirectory() string {
	h.ui.view.Lock()
	cwd := h.ui.workingDirectory()
	h.ui.view.Unlock()
	return strings.TrimSpace(cwd)
}

func (h uiAutoreviewHost) PickReviewer(ctx context.Context, currentProvider, currentModel string) (string, string, bool) {
	u := h.ui
	if u.providers.factory == nil {
		u.view.PrintSystemMessage(yellow + "Reviewer selection is unavailable in this mode." + reset)
		return "", "", false
	}
	names := u.availableProviderNames()
	if len(names) == 0 {
		u.view.PrintSystemMessage(yellow + "No providers are available." + reset)
		return "", "", false
	}
	current := strings.TrimSpace(currentProvider)
	isAvailable := func(name string) bool { return u.isProviderSelectable(name, current) }
	labels, disabled := u.providerLabelsWithAvailability(names, isAvailable)
	currentLabel := ""
	if current != "" {
		currentLabel = u.providerLabel(current)
	}
	var selectedDisplay string
	var accepted bool
	var err error
	_ = u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
		selectedDisplay, accepted, err = selectOptionWithDisabled(in, u.termView().ThemedSelectorWriter(), labels, disabled, currentLabel, listWindow(u.view.height, filterHeaderRows), u.view.width, u.view.ColorEnabled(), "reviewer provider", true)
		return nil
	})
	if err != nil {
		u.view.PrintSystemMessage(yellow + "Unable to select reviewer provider: " + err.Error() + reset)
		return "", "", false
	}
	if !accepted {
		return "", "", false
	}
	provider, ok := u.resolveProviderID(stripProviderSetupSuffix(selectedDisplay), names)
	if !ok {
		u.view.PrintSystemMessage(yellow + "Unknown provider: " + sanitizeDiffLine(selectedDisplay, "<ESC>") + reset)
		return "", "", false
	}
	if !isAvailable(provider) {
		if message := u.providerSetupHintMessage(provider); message != "" {
			u.view.PrintSystemMessage(yellow + sanitizeDiffLine(message, "<ESC>") + reset)
		} else {
			u.view.PrintSystemMessage(yellow + "Provider " + u.providerLabel(provider) + " needs setup first." + reset)
		}
		return "", "", false
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if u.inputController.Reader() != nil {
		u.inputController.SetCancel(cancel)
		defer u.inputController.SetCancel(nil)
	}
	u.view.ShowTransientStatus(shortcutHints("Preparing reviewer... Ctrl+C to cancel", u.view.ColorEnabled()))
	backend, _, err := u.providers.factory(fetchCtx, provider)
	var models []string
	if err == nil {
		if lister, ok := interface{}(backend).(interface {
			Models(context.Context) ([]string, error)
		}); ok && backend != nil {
			models, err = lister.Models(fetchCtx)
		} else if backend == nil {
			err = fmt.Errorf("provider factory returned no backend")
		} else {
			err = fmt.Errorf("provider %s does not support model discovery", u.providerLabel(provider))
		}
	}
	u.view.ClearTransientStatus()
	if err != nil {
		u.view.PrintSystemMessage(yellow + "Unable to list reviewer models: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
		return "", "", false
	}
	if len(models) == 0 {
		u.view.PrintSystemMessage(yellow + "The provider returned no models; reviewer unchanged." + reset)
		return "", "", false
	}
	visible := listWindow(u.view.height, filterHeaderRows)
	var selectedModel string
	var result selectorResult
	var selectErr error
	_ = u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
		selectedModel, result, _, selectErr = selectModelWithQuery(in, u.termView().ThemedSelectorWriter(), models, currentModel, "", visible, u.view.width, u.view.ColorEnabled())
		return nil
	})
	if selectErr != nil {
		u.view.PrintSystemMessage(yellow + "Unable to select reviewer model: " + selectErr.Error() + reset)
		return "", "", false
	}
	if result != selectorAccepted || strings.TrimSpace(selectedModel) == "" {
		return "", "", false
	}
	return provider, strings.TrimSpace(selectedModel), true
}

func (h uiAutoreviewHost) PersistAutoreviewPreference(enabled bool) {
	preferences, main := h.ui.runtimePreferenceTarget()
	writer := preferences.Autoreview
	if writer == nil || !main {
		return
	}
	if err := writer.PersistAutoreview(enabled); err != nil {
		h.ui.view.PrintSystemMessage(yellow + "Warning: unable to persist autoreview preference: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
	}
}

func (h uiAutoreviewHost) PersistAutoreviewModel(provider, model string) {
	preferences, main := h.ui.runtimePreferenceTarget()
	writer := preferences.Autoreview
	if writer == nil || !main {
		return
	}
	if err := writer.PersistAutoreviewModel(provider, model); err != nil {
		h.ui.view.PrintSystemMessage(yellow + "Warning: unable to persist autoreview reviewer: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
	}
}

func (h uiAutoreviewHost) PersistAutoreviewRuns(runs int) {
	preferences, main := h.ui.runtimePreferenceTarget()
	writer := preferences.Autoreview
	if writer == nil || !main {
		return
	}
	if err := writer.PersistAutoreviewRuns(runs); err != nil {
		h.ui.view.PrintSystemMessage(yellow + "Warning: unable to persist autoreview runs: " + sanitizeDiffLine(err.Error(), "<ESC>") + reset)
	}
}

func (h uiAutoreviewHost) DrawStatusBar() {
	h.ui.termView().DrawStatusBar()
}

func (h uiAutoreviewHost) ShowToast(message string) { h.ui.view.ShowToast(message) }

func (h uiAutoreviewHost) PrintSystemMessage(message string) {
	h.ui.view.PrintSystemMessage(message)
}

func (u *UI) autoreviewCtrl() *AutoreviewController {
	return u.autoreview.ensureHost(uiAutoreviewHost{u})
}

// AutoreviewEnabled reports whether automatic review is on.
func (u *UI) AutoreviewEnabled() bool {
	return u.autoreview.Enabled()
}

// AutoreviewReviewer returns the configured reviewer provider/model.
func (u *UI) AutoreviewReviewer() (provider, model string) {
	return u.autoreview.Reviewer()
}

// AutoreviewRuns returns the configured maximum number of reviewer passes.
func (u *UI) AutoreviewRuns() int {
	return u.autoreview.Runs()
}

// SetAutoreview installs persisted autoreview state at startup. Empty
// provider/model clears the reviewer; runs <= 0 uses the default limit.
func (u *UI) SetAutoreview(enabled bool, provider, model string, runs int) {
	u.autoreviewCtrl().Configure(enabled, provider, model, runs)
}
