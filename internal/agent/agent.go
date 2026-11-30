package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"qcode/internal/learning"
	"qcode/internal/llm"
	"qcode/internal/prompt"
	"qcode/internal/question"
	"qcode/internal/redaction"
	"qcode/internal/session"
	"qcode/internal/tools"
	"qcode/internal/trace"
	"qcode/internal/transcript"
	"qcode/internal/trust"
)

const maxIdenticalToolCalls = 3

const repeatedToolRecoveryTemplate = `Recovery notice: the tool %q has been requested with unchanged arguments %d times during this request. Treat the previous tool result as authoritative. Do not request that exact tool call again. Re-evaluate the user's goal and either choose a different next action with materially different arguments, or provide the final answer if the goal is complete. If the previous result failed, change the approach rather than retrying unchanged.`

// DefaultAutoCompactThreshold is the percentage of a known context window
// used before the next request is compacted.
const DefaultAutoCompactThreshold = 80

type Agent struct {
	redaction         *redaction.Policy
	learningStore     learning.Store
	learningBudget    int
	learningContext   string
	learningSessionID string
	// cacheSessionID is the agent-owned random session identity for
	// prompt_cache_key namespacing (#81). It is independent of
	// provider-instance routing IDs and persists as SavedState.CacheSessionID.
	cacheSessionID        string
	configurationRevision atomic.Uint64
	backendSnapshot       atomic.Pointer[backendSnapshot]
	provider              llm.Provider
	model                 string
	thinking              string
	tools                 Toolset
	trace                 *trace.Logger
	out                   io.Writer
	maxSteps              atomic.Int64
	currentStep           atomic.Int64
	messages              []llm.Message
	chatGPTContext        chatGPTContextHistory
	stateMu               sync.RWMutex
	requestContext        func() string
	taskContext           string
	dynamicContext        string
	lastResponse          string
	// lastResponseID is the most recent Responses id (resp_...) when the
	// provider reported one. It seeds opt-in PreviousResponseID /
	// ComparisonResponseID flows (issue #116). Diagnostic ids expire
	// quickly; a missing id simply means the next request omits the opt-in.
	lastResponseID string
	// lastDiagnostics is the most recent prompt_cache_diagnostics, if any.
	// Diagnostic counts can differ from usage counts; billing always follows
	// Usage, never diagnostics.
	lastDiagnostics      *llm.ResponsesCacheDiagnostics
	lastComparisonStatus llm.CacheComparisonStatus

	contextStatus   atomic.Pointer[contextStatus]
	contextWindow   int
	contextOverride int
	contextUsage    *llm.Usage
	sessionUsage    llm.SessionUsage
	contextMessages int
	// Prepared-request estimate cache (#79). publishContext reads only these
	// immutable snapshots; it never resolves learning or requestContext.
	prepared                 preparedSnapshot
	calibration              requestCalibration
	learningResolves         int
	contextResolves          int
	autoCompact              bool
	autoCompactThreshold     int
	system                   string
	endpoint                 string
	selectedSkills           []prompt.SkillSummary
	alwaysContents           map[string]string
	pendingImages            []llm.Image
	planMode                 atomic.Bool
	skillPlanMode            atomic.Bool
	interactiveMode          atomic.Bool
	interactiveAvailable     atomic.Bool
	autoreviewEnabled        atomic.Bool
	nonInteractiveNotice     atomic.Bool
	questionsAsked           int
	planningQuestionRounds   int
	askedQuestions           map[string]bool
	questioner               Questioner
	artifactVersion          uint64
	latestPlan               *Plan
	latestSkillDraft         *SkillDraft
	planDecisionPending      bool
	skillPlanDecisionPending bool
	latestTodo               *Todo
	todoVersion              uint64
	// warnedSuspicious records content hashes already surfaced as
	// prompt-injection warnings so repeated runs do not re-warn (and
	// re-gate) the same history. Denied fingerprints persist so a denied
	// action stays denied for the agent lifetime without re-prompting.
	warnedSuspicious   map[string]string
	deniedFingerprints map[string]bool
	activityRecorder   func(session.WorkActivity)
	directoryRecorder  func(string)
	creationRollback   func()
	progressRecorder   func(*session.Progress)
	progress           *session.Progress
	progressTask       *trace.Task
	checkpoint         atomic.Pointer[[]byte]
}

// Toolset is the complete tool boundary used by the agent loop. Production and
// demo implementations can provide the same schemas with different execution
// behavior without adding mode-specific branches to the loop.
type Toolset interface {
	Schemas() []llm.Tool
	EnabledSchemas() []llm.Tool
	ExecuteDetailed(context.Context, llm.ToolCall) (llm.ToolResult, error)
}

// releaseContext runs only after the runner returns (or while it is idle).
// Journal records live in the manager and are deliberately retained.
func (a *Agent) releaseContext() {
	a.messages = nil
	a.chatGPTContext = chatGPTContextHistory{}
	a.pendingImages = nil
	a.taskContext, a.dynamicContext = "", ""
	a.checkpoint.Store(nil)
	a.stateMu.Lock()
	a.lastResponse = ""
	a.latestPlan, a.latestSkillDraft = nil, nil
	a.latestTodo = nil
	a.todoVersion = 0
	a.stateMu.Unlock()
}

type Question = question.Question
type Questioner = question.Questioner

type diffWriter interface {
	DiffEnabled() bool
	WriteDiff(string)
}

func New(provider llm.Provider, model string, toolset Toolset, logger *trace.Logger, out io.Writer, maxSteps int) *Agent {
	return NewWithSystem(provider, model, toolset, logger, out, maxSteps, prompt.System)
}

// NewWithSystem constructs an agent with additional startup instructions, such
// as a workspace skill catalog.
func NewWithSystem(provider llm.Provider, model string, toolset Toolset, logger *trace.Logger, out io.Writer, maxSteps int, system string) *Agent {
	if maxSteps <= 0 {
		maxSteps = 32
	}
	if system == "" {
		system = prompt.System
	}
	a := &Agent{provider: provider, model: model, trace: logger, out: out, system: system, messages: []llm.Message{{Role: "system", Content: system}}, autoCompact: true, autoCompactThreshold: DefaultAutoCompactThreshold}
	a.tools = toolset
	a.rotateCacheSessionID()
	a.maxSteps.Store(int64(maxSteps))
	a.publishContext()
	return a
}

func (a *Agent) SetVerbose(verbose bool) { a.trace.SetVerbose(verbose) }

// SetQuestioner installs the interactive host used by Plan mode's
// ask_questions tool. A nil questioner makes that tool unavailable.
func (a *Agent) SetQuestioner(questioner Questioner) {
	a.stateMu.Lock()
	a.questioner = questioner
	a.stateMu.Unlock()
}

// SetActivityRecorder attaches the concise activity text shown in the terminal
// to the active journal entry. Tool output is not recorded.
func (a *Agent) SetActivityRecorder(recorder func(session.WorkActivity)) {
	a.stateMu.Lock()
	a.activityRecorder = recorder
	a.stateMu.Unlock()
}

func (a *Agent) recordActivity(event session.WorkActivity) {
	a.stateMu.RLock()
	recorder := a.activityRecorder
	a.stateMu.RUnlock()
	if recorder != nil {
		event.Time = time.Now().UTC()
		recorder(event)
	}
}

// SetAutoCompact configures automatic compaction. Manual compaction remains
// available regardless of this setting.
func (a *Agent) SetAutoCompact(enabled bool, threshold int) {
	defer a.publishCheckpoint()
	a.autoCompact = enabled
	if threshold >= 1 && threshold <= 99 {
		a.autoCompactThreshold = threshold
	}
}

func (a *Agent) SetUnicode(enabled bool) { a.trace.SetUnicode(enabled) }

// SetTaskIndicator controls the trace-level Waiting animation. Terminal tab
// UIs can render the shared task state themselves instead.
func (a *Agent) SetTaskIndicator(enabled bool) { a.trace.SetTaskIndicator(enabled) }

// MaxSteps returns the maximum number of model turns allowed for each request.
func (a *Agent) MaxSteps() int { return int(a.maxSteps.Load()) }

// SetMaxSteps updates the maximum number of model turns allowed for each
// request. The new value also applies to a request that is already running at
// its next model-turn boundary.
func (a *Agent) SetMaxSteps(maxSteps int) {
	if maxSteps <= 0 {
		return
	}
	a.maxSteps.Store(int64(maxSteps))
	a.updateCheckpointMaxSteps(maxSteps)
}

// StepProgress returns the current model-turn number and the configured limit
// for the active request. The current value is zero while the agent is idle.
func (a *Agent) StepProgress() (int, int) {
	return int(a.currentStep.Load()), a.MaxSteps()
}

// SetRequestContext installs an ephemeral context source. Its result is added
// to requests without becoming part of the stored conversation.
func (a *Agent) SetRequestContext(source func() string) {
	a.stateMu.Lock()
	a.requestContext = source
	a.stateMu.Unlock()
	a.invalidateContextUsage()
}

// LastResponse returns the final assistant text from the latest run.
func (a *Agent) LastResponse() string {
	a.stateMu.RLock()
	defer a.stateMu.RUnlock()
	return a.lastResponse
}

// ListModels returns the provider's currently available models.
func (a *Agent) ListModels(ctx context.Context) ([]string, error) {
	backend := a.backendSnapshot.Load()
	lister, ok := backend.provider.(llm.ModelLister)
	if !ok {
		return nil, fmt.Errorf("provider %q does not support model discovery", backend.provider.Name())
	}
	models, err := lister.Models(ctx)
	if err != nil {
		return nil, err
	}
	sort.Strings(models)
	return models, nil
}

func (a *Agent) SetModel(model string) {
	if model != "" {
		if a.model != model {
			a.contextWindow = 0
			a.contextOverride = 0
			a.contextUsage = nil
			a.invalidatePreparedCache()
		}
		a.model = model
		a.configurationRevision.Add(1)
		if capability := thinkingCapability(a.provider, a.model); !capability.Adjustable || !thinkingLevelAllowed(capability, a.thinking) {
			a.thinking = ""
		}
		a.publishContext()
		a.publishCheckpoint()
	}
}

// ThinkingCapability returns the selected model's provider-neutral thinking
// policy. Providers that do not advertise a policy safely return no control.
func (a *Agent) ThinkingCapability() llm.ThinkingCapability {
	state := a.backendSnapshot.Load()
	return thinkingCapability(state.provider, state.model)
}

// ThinkingCapabilityFor permits a UI to inspect a prospective model before it
// commits the model selection.
func (a *Agent) ThinkingCapabilityFor(model string) llm.ThinkingCapability {
	return thinkingCapability(a.backendSnapshot.Load().provider, model)
}

// ModelMetadata exposes optional discovery without changing the live model.
func (a *Agent) ModelMetadata() llm.ModelMetadataProvider {
	metadata, _ := a.backendSnapshot.Load().provider.(llm.ModelMetadataProvider)
	return metadata
}

func thinkingCapability(p llm.Provider, model string) llm.ThinkingCapability {
	if provider, ok := p.(llm.ThinkingProvider); ok {
		return provider.ThinkingCapability(model)
	}
	return llm.ThinkingCapability{RequestFormat: llm.ThinkingRequestNone, ReplayFormat: llm.ThinkingReplayNone}
}

// SetThinking chooses an optional model-supported level. An empty value means
// use the provider/model default and omit optional request fields.
func (a *Agent) SetThinking(level string) error {
	level = strings.ToLower(strings.TrimSpace(level))
	capability := thinkingCapability(a.provider, a.model)
	if level != "" && (!capability.Adjustable || !thinkingLevelAllowed(capability, level)) {
		return fmt.Errorf("thinking level %q is not supported by model %q", level, a.model)
	}
	a.thinking = level
	a.configurationRevision.Add(1)
	a.invalidatePreparedCache()
	a.publishContext()
	a.publishCheckpoint()
	return nil
}

// ThinkingLevel returns the explicit level, if any. Empty uses the model
// default and intentionally results in no optional provider request field.
func (a *Agent) ThinkingLevel() string { return a.backendSnapshot.Load().thinking }

func thinkingLevelAllowed(capability llm.ThinkingCapability, level string) bool {
	for _, allowed := range capability.Levels {
		if level == allowed {
			return true
		}
	}
	return false
}

// SetSkills replaces the user-selected skills advertised to the model.
// Always-loaded bodies already cached are kept for skills that remain
// marked AlwaysLoad; others are pruned.
func (a *Agent) SetSkills(skills []prompt.SkillSummary) {
	a.selectedSkills = append([]prompt.SkillSummary(nil), skills...)
	keep := map[string]bool{}
	for _, skill := range skills {
		if skill.AlwaysLoad {
			keep[skill.Name] = true
		}
	}
	if len(keep) == 0 {
		a.alwaysContents = nil
	} else if a.alwaysContents != nil {
		pruned := make(map[string]string, len(keep))
		for name, body := range a.alwaysContents {
			if keep[name] {
				pruned[name] = body
			}
		}
		a.alwaysContents = pruned
	}
	defer a.invalidateContextUsage()
	a.system = a.modeSystem(skills)
	if len(a.messages) > 0 && a.messages[0].Role == "system" {
		a.messages[0].Content = a.system
	}
}

// SetSkillsWithContents replaces the selection and the cached always-loaded
// bodies atomically.
func (a *Agent) SetSkillsWithContents(skills []prompt.SkillSummary, contents map[string]string) {
	a.selectedSkills = append([]prompt.SkillSummary(nil), skills...)
	if len(contents) == 0 {
		a.alwaysContents = nil
	} else {
		cloned := make(map[string]string, len(contents))
		for name, body := range contents {
			cloned[name] = body
		}
		a.alwaysContents = cloned
	}
	defer a.invalidateContextUsage()
	a.system = a.modeSystem(a.selectedSkills)
	if len(a.messages) > 0 && a.messages[0].Role == "system" {
		a.messages[0].Content = a.system
	}
}

// SetAlwaysContents replaces the cached always-loaded bodies and rebuilds
// the system prompt. Bodies must use the skill tool header format.
func (a *Agent) SetAlwaysContents(contents map[string]string) {
	if len(contents) == 0 {
		a.alwaysContents = nil
	} else {
		cloned := make(map[string]string, len(contents))
		for name, body := range contents {
			cloned[name] = body
		}
		a.alwaysContents = cloned
	}
	defer a.invalidateContextUsage()
	a.system = a.modeSystem(a.selectedSkills)
	if len(a.messages) > 0 && a.messages[0].Role == "system" {
		a.messages[0].Content = a.system
	}
}

// AlwaysContents returns the cached always-loaded skill bodies.
func (a *Agent) AlwaysContents() map[string]string {
	if len(a.alwaysContents) == 0 {
		return nil
	}
	cloned := make(map[string]string, len(a.alwaysContents))
	for name, body := range a.alwaysContents {
		cloned[name] = body
	}
	return cloned
}

// SelectedSkills returns the skills currently advertised to the model.
func (a *Agent) SelectedSkills() []prompt.SkillSummary {
	return append([]prompt.SkillSummary(nil), a.selectedSkills...)
}

// InheritCapabilitiesFrom copies the user-facing capabilities of source into
// this agent. Conversation history and main-only orchestration tools are not
// copied. Tool registries carry the remaining mutable capability state,
// including tool toggles, directory grants, and selected skill names.
func (a *Agent) InheritCapabilitiesFrom(source *Agent) error {
	if source == nil {
		return fmt.Errorf("source agent must not be nil")
	}
	if sourceTools, ok := source.tools.(persistentTools); ok {
		if targetTools, targetOK := a.tools.(persistentTools); targetOK {
			if err := targetTools.RestoreTools(sourceTools.SaveTools()); err != nil {
				return err
			}
		}
	}
	a.SetSkillsWithContents(source.SelectedSkills(), source.AlwaysContents())
	a.SetInteractiveMode(source.InteractiveMode())
	a.SetMaxSteps(source.MaxSteps())
	return nil
}

// ResetSession discards conversation history while retaining the agent's
// provider, model, tools, and runtime settings.
func (a *Agent) ResetSession() {
	a.resetSession()
	a.directoryChanged()
}

func (a *Agent) resetSession() {
	a.pendingImages = nil
	a.stateMu.Lock()
	a.lastResponse = ""
	a.lastResponseID = ""
	a.lastDiagnostics = nil
	a.lastComparisonStatus = ""
	a.sessionUsage = llm.SessionUsage{}
	a.stateMu.Unlock()
	a.learningContext = ""
	a.learningSessionID = ""
	a.planMode.Store(false)
	a.skillPlanMode.Store(false)
	a.questionsAsked = 0
	a.planningQuestionRounds = 0
	a.askedQuestions = nil
	a.stateMu.Lock()
	a.latestPlan = nil
	a.latestSkillDraft = nil
	a.latestTodo = nil
	a.todoVersion++
	a.stateMu.Unlock()
	a.system = a.modeSystem(a.selectedSkills)
	a.messages = []llm.Message{{Role: "system", Content: a.system}}
	a.chatGPTContext = chatGPTContextHistory{}
	// /new rotates the cache-session identity so the next session cannot
	// reuse the previous session's cache accounting group.
	a.rotateCacheSessionID()
	if resetter, ok := a.tools.(interface{ ResetSession() }); ok {
		resetter.ResetSession()
	}
}

// ToolNames returns the names of all registered tools.
func (a *Agent) ToolNames() []string {
	if a.PlanMode() || a.SkillPlanMode() {
		names := make([]string, 0)
		for _, tool := range a.tools.Schemas() {
			if a.modeAllowedTool(tool.Name) {
				names = append(names, tool.Name)
			}
		}
		names = append(names, "ask_questions")
		if a.PlanMode() {
			return append(names, "propose_plan")
		}
		return append(names, "propose_skill")
	}
	var names []string
	if configurable, ok := a.tools.(interface{ ToolNames() []string }); ok {
		names = configurable.ToolNames()
	} else if registry, ok := a.tools.(*tools.Registry); ok {
		names = registry.ToolNames()
	} else {
		for _, tool := range a.tools.Schemas() {
			names = append(names, tool.Name)
		}
	}
	if a.InteractiveMode() && a.interactiveAvailable.Load() {
		names = append(names, "ask_questions")
	}
	names = append(names, "todo_add", "todo_update", "todo_done")
	sort.Strings(names)
	return names
}

// ToggleTool enables or disables a tool by name.
func (a *Agent) ToggleTool(name string, enabled bool) {
	if name == "ask_questions" {
		return
	}
	if isTodoTool(name) {
		return
	}
	if (a.PlanMode() || a.SkillPlanMode()) && !a.modeAllowedTool(name) {
		return
	}
	defer a.invalidateContextUsage()
	if configurable, ok := a.tools.(interface{ ToggleTool(string, bool) }); ok {
		configurable.ToggleTool(name, enabled)
		return
	}
	if registry, ok := a.tools.(*tools.Registry); ok {
		if enabled {
			registry.EnableTool(name)
		} else {
			registry.DisableTool(name)
		}
	}
}

// ToolEnabled reports whether a tool is currently enabled.
func (a *Agent) ToolEnabled(name string) bool {
	if (a.PlanMode() && (name == "ask_questions" || name == "propose_plan")) ||
		(a.SkillPlanMode() && (name == "ask_questions" || name == "propose_skill")) {
		return true
	}
	if (a.PlanMode() || a.SkillPlanMode()) && !a.modeAllowedTool(name) {
		return false
	}
	if isTodoTool(name) {
		return !a.PlanMode() && !a.SkillPlanMode()
	}
	if name == "ask_questions" {
		return a.InteractiveMode() && a.interactiveAvailable.Load()
	}
	if configurable, ok := a.tools.(interface{ ToolEnabled(string) bool }); ok {
		return configurable.ToolEnabled(name)
	}
	if registry, ok := a.tools.(*tools.Registry); ok {
		return registry.IsToolEnabled(name)
	}
	for _, tool := range a.tools.EnabledSchemas() {
		if tool.Name == name {
			return true
		}
	}
	return false
}

// RunShell executes a user-requested command through the agent's shell tool,
// preserving its workspace, sandbox, and tool policy.
func (a *Agent) RunShell(ctx context.Context, command string) (string, error) {
	arguments, err := json.Marshal(struct {
		Command string `json:"command"`
	}{Command: command})
	if err != nil {
		return "", err
	}
	result, err := a.executeDetailed(ctx, llm.ToolCall{Name: "shell", Arguments: arguments})
	return result.Output, err
}

func (a *Agent) Run(ctx context.Context, userText string) error {
	return a.runWithInput(ctx, userText, nil)
}

func (a *Agent) runWithInput(ctx context.Context, userText string, input *taskInput) error {
	stopProgress := a.trackProgress("")
	defer stopProgress()
	if validator, ok := a.provider.(llm.ModelValidator); ok {
		if err := validator.ValidateModel(a.model); err != nil {
			return err
		}
	}
	if contextual, ok := a.tools.(interface{ TaskContext(string) string }); ok {
		nextContext := contextual.TaskContext(userText)
		if nextContext != a.taskContext {
			a.contextUsage = nil // Previous provider usage excludes the new history excerpts.
			a.invalidatePreparedCache()
		}
		a.taskContext = nextContext
	}
	defer func() { a.taskContext = "" }()
	a.currentStep.Store(0)
	a.questionsAsked = 0
	a.planningQuestionRounds = 0
	a.askedQuestions = make(map[string]bool)
	a.repairInterruptedCalls()
	// Per-prompt todo lifecycle: a finished checklist from the previous
	// request is cleared here so the new request starts fresh and may reuse
	// item ids. Incomplete lists are kept for continuation.
	a.clearCompletedTodo()
	a.stateMu.Lock()
	a.lastResponse = ""
	a.stateMu.Unlock()
	defer func() {
		a.currentStep.Store(0)
		a.publishContext()
	}()
	task := a.progressTask
	// Pre-send prepared-estimate compaction (below) covers the pre-request
	// threshold check, including the new user text and ephemeral context.
	a.messages = append(a.messages, llm.Message{Role: "user", Content: userText})
	a.publishContext()
	identicalToolCalls := map[string]int{}
	injectionSeen := false
	injectionApprovedForRun := false
	deniedCalls := map[string]bool{}
	warnInjection := func(source, content string) {
		if !a.noteSuspicious(source, content) {
			return
		}
		if injectionSeen {
			return
		}
		injectionSeen = true
		message := fmt.Sprintf("[!] POSSIBLE PROMPT INJECTION in %s: Untrusted content contains an instruction-like request. qcode is treating it as data. Further tool actions that can access data or cause side effects require your approval.", source)
		if transcript.Grouped(a.out) {
			fmt.Fprintln(transcript.NewGroup(a.out), message)
		} else {
			fmt.Fprint(a.out, "\n"+message+"\n\n")
		}
	}
	historySource := func(message llm.Message) string {
		if message.Origin != "" {
			return "history " + message.Origin
		}
		if message.Name != "" {
			return "history tool:" + message.Name
		}
		if message.Role != "" {
			return "history " + message.Role
		}
		return "history"
	}
	for _, message := range a.messages[1 : len(a.messages)-1] {
		if message.Untrusted && trust.Suspicious(message.Content) {
			warnInjection(historySource(message), message.Content)
		}
	}
	if trust.Suspicious(a.taskContext) {
		warnInjection("task context", a.taskContext)
	}
	for _, skill := range a.selectedSkills {
		if trust.Suspicious(skill.Name + " " + skill.Description) {
			warnInjection("skill:"+skill.Name, skill.Name+" "+skill.Description)
		}
	}
	recoveryInstruction := ""
	planningQuestionsActive := false
	var replanning []*session.SteeringInput
	applySteer := func(item *session.SteeringInput) {
		a.messages = append(a.messages, llm.Message{Role: "user", Content: item.Text})
		a.stateMu.Lock()
		a.artifactVersion++
		a.latestPlan = nil
		a.latestSkillDraft = nil
		a.planDecisionPending = false
		a.skillPlanDecisionPending = false
		a.stateMu.Unlock()
		a.questionsAsked = 0
		a.planningQuestionRounds = 0
		a.askedQuestions = make(map[string]bool)
		identicalToolCalls = map[string]int{}
		recoveryInstruction = ""
		planningQuestionsActive = false
		if contextual, ok := a.tools.(interface{ TaskContext(string) string }); ok {
			a.taskContext = contextual.TaskContext(item.Text)
		}
		a.contextUsage = nil
		a.invalidatePreparedCache()
		replanning = append(replanning, item)
		a.publishContext()
	}
	for step := 0; step < a.MaxSteps(); step++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		a.currentStep.Store(int64(step + 1))
		// Inter-turn threshold checks run against the prepared estimate
		// below (which includes tool results and ephemeral context), so no
		// separate stale-meter compaction runs here.
		if item := input.take(false); item != nil {
			applySteer(item)
			step = 0
			a.currentStep.Store(1)
		}
		// Prepared-request path (#79): resolve learning/requestContext once,
		// apply every request-only addition in order, capture tools once,
		// and estimate the exact Messages+Tools Complete will receive.
		// The recovery notice stays ephemeral: it helps the next model
		// turn without becoming durable history or disturbing
		// provider-specific assistant/tool pairing.
		pendingRecovery := recoveryInstruction
		prep := a.prepareNormalRequest(ctx, pendingRecovery)
		if trust.Suspicious(a.learningContext) {
			warnInjection("learning context", a.learningContext)
		}
		if trust.Suspicious(a.dynamicContext) {
			warnInjection("additional context", a.dynamicContext)
		}
		// Validate auto-compaction against the prepared estimate before
		// sending. Rebuild once when compaction rewrites history so the
		// request matches the compacted conversation; never loop and
		// never drop the pending one-shot recovery notice.
		if a.maybeAutoCompactForPrepared(ctx, prep.Estimate) {
			prep = a.prepareNormalRequest(ctx, pendingRecovery)
		}
		recoveryInstruction = ""
		a.publishContext()
		span := a.trace.Start("llm", a.provider.Name(), map[string]any{"model": a.model, "step": step + 1})
		if lifecycle, ok := a.out.(responseLifecycle); ok {
			lifecycle.BeginResponse()
		}
		for _, item := range replanning {
			input.delivered(item.ID)
		}
		replanning = nil
		output := a.newStreamOutput(ctx, task, span)
		a.reportProgress("Waiting for model response")
		task.Resume()
		response, err := a.completeWithRunUsage(ctx, prep.Request, output.handleEvent)
		output.finish()
		if err == nil {
			a.recordResponsesResult(response)
		} else {
			// Partial accounting survives, but a truncated/failed id must
			// never become the diagnostics/continuation baseline: the doc
			// requires a recent completed response.
			a.recordUsage(response.Usage, err)
		}
		span.End(err)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			return err
		}
		for index := range response.Message.ToolCalls {
			if response.Message.ToolCalls[index].ID == "" {
				response.Message.ToolCalls[index].ID = fmt.Sprintf("call_%d_%d", step+1, index+1)
			}
		}
		a.chatGPTContext = prep.chatGPTContext
		a.messages = append(a.messages, response.Message)
		a.contextUsage = response.Usage
		a.contextMessages = len(a.messages)
		a.updateCalibration(prep, response.Usage)
		a.RefreshContext(ctx)
		if len(response.Message.ToolCalls) == 0 {
			if planningQuestionsActive && (a.PlanMode() || a.SkillPlanMode()) {
				// Explaining a choice does not finish the planning request. Give
				// the model another turn to collect the decision or submit the
				// artifact, while preserving the normal step limit and steering.
				recoveryInstruction = prompt.PlanningQuestionContinuation
				continue
			}
			a.stateMu.Lock()
			a.lastResponse = response.Message.Content
			a.stateMu.Unlock()
			a.autoCompactIfNeeded(ctx)
			if item := input.take(true); item != nil {
				applySteer(item)
				step = -1
				continue
			}
			return nil
		}
		a.pendingImages = nil
		endTurn := false
		endTurnResponse := ""
		userAnswer := ""
		var nextSteer *session.SteeringInput
		// In planning flows a clarification answer and its re-ask must use
		// separate turns. If the model returns both visible text and a
		// questionnaire in one turn after a reply, the questionnaire would
		// pop up immediately (e.g. a "let me answer, then re-confirm" teaser
		// followed at once by the unanswered question) before the user has
		// read the real answer. Defer the questionnaire so the text is shown
		// first and the re-ask happens on the next turn.
		deferPlanningAsk := planningQuestionsActive && (a.PlanMode() || a.SkillPlanMode()) && strings.TrimSpace(response.Message.Content) != ""
		if deferPlanningAsk {
			hasAsk := false
			for _, call := range response.Message.ToolCalls {
				if call.Name == "ask_questions" {
					hasAsk = true
					break
				}
			}
			deferPlanningAsk = hasAsk
		}
		for index, call := range response.Message.ToolCalls {
			if nextSteer == nil {
				nextSteer = input.take(false)
			}
			if nextSteer != nil {
				a.messages = append(a.messages, llm.Message{Role: "tool", Content: "Skipped: user steering arrived before this action started.", Name: call.Name, ToolCallID: call.ID})
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if deferPlanningAsk && call.Name == "ask_questions" {
				if call.ID == "" {
					call.ID = fmt.Sprintf("call_%d_%d", step+1, index+1)
				}
				arguments := compactJSON(a.trace.RedactArguments(call.Arguments))
				displayCall := call
				displayCall.Arguments = a.trace.RedactArguments(call.Arguments)
				activityDetails := toolActivity(displayCall)
				task.Suspend()
				activity := a.trace.StartActivity(activityDetails)
				toolSpan := a.trace.Start("tool", call.Name, map[string]any{"arguments": arguments})
				toolErr := errors.New("Questionnaire deferred: explanation text was returned in the same turn. The visible text is shown first; re-ask any unresolved decision on the next turn with ask_questions and no accompanying text")
				toolSpan.End(toolErr)
				activity.EndWithOutput(toolErr, "")
				a.recordActivity(session.WorkActivity{Action: activityDetails.Action, Summary: activityDetails.Completed, Success: false})
				if err := ctx.Err(); err != nil {
					return err
				}
				a.messages = append(a.messages, llm.Message{Role: "tool", Content: "ERROR: " + toolErr.Error(), Name: call.Name, ToolCallID: call.ID})
				a.publishContext()
				input.setToolCall("")
				recoveryInstruction = prompt.PlanningQuestionContinuation + "\n\nReturn the full answer as text-only first; call ask_questions again only on the next turn."
				continue
			}
			input.setToolCall(call.ID)
			fingerprint := a.WorkingDirectory() + "\x00" + toolFingerprint(call)
			identicalToolCalls[fingerprint]++
			if identicalToolCalls[fingerprint] >= maxIdenticalToolCalls {
				return fmt.Errorf("agent stopped after tool %q was requested unchanged %d times; arguments=%s", call.Name, identicalToolCalls[fingerprint], compactJSON(a.redaction.JSON(redaction.Terminal, call.Arguments)))
			}
			if identicalToolCalls[fingerprint] == maxIdenticalToolCalls-1 {
				recoveryInstruction = fmt.Sprintf(repeatedToolRecoveryTemplate, call.Name, identicalToolCalls[fingerprint])
			}
			if call.ID == "" {
				call.ID = fmt.Sprintf("call_%d_%d", step+1, index+1)
			}
			arguments := compactJSON(a.trace.RedactArguments(call.Arguments))
			displayCall := call
			displayCall.Arguments = a.trace.RedactArguments(call.Arguments)
			activityDetails := toolActivity(displayCall)
			task.Suspend()
			activity := a.trace.StartActivity(activityDetails)
			toolSpan := a.trace.Start("tool", call.Name, map[string]any{"arguments": arguments})
			var execution llm.ToolResult
			var toolErr error
			if userAnswer != "" {
				toolErr = fmt.Errorf("tool deferred until after the user answer is processed")
			} else if injectionSeen && !injectionApprovedForRun && requiresInjectionApproval(call.Name) {
				if deniedCalls[fingerprint] || a.deniedFingerprint(fingerprint) {
					toolErr = fmt.Errorf("action remains denied after a prompt-injection warning")
				} else if approvedForRun, err := a.approveInjectionAction(ctx, call); err != nil {
					if !errors.Is(err, session.ErrInteractionWithdrawn) {
						deniedCalls[fingerprint] = true
						a.denyFingerprint(fingerprint)
					}
					toolErr = err
				} else {
					injectionApprovedForRun = approvedForRun
				}
			}
			if toolErr == nil {
				if nextSteer = input.take(false); nextSteer != nil {
					toolErr = errors.New("Skipped: user steering arrived before this action started")
				} else {
					execution, toolErr = a.executeDetailed(ctx, call)
				}
			}
			toolSpan.End(toolErr)
			if trust.Suspicious(execution.Output) {
				activity.EndWithUntrustedOutput(toolErr, execution.Output)
			} else {
				activity.EndWithOutput(toolErr, execution.Output)
			}
			a.recordActivity(session.WorkActivity{Action: activityDetails.Action, Summary: activityDetails.Completed, Success: toolErr == nil})
			if err := ctx.Err(); err != nil {
				return err
			}
			if errors.Is(toolErr, context.Canceled) {
				return toolErr
			}
			if toolErr == nil && toolMayChangeWorkspace(call.Name) {
				currentCount := identicalToolCalls[fingerprint]
				identicalToolCalls = map[string]int{fingerprint: currentCount}
			}
			if renderer, ok := a.out.(diffWriter); ok && renderer.DiffEnabled() && execution.Diff != "" {
				task.Suspend()
				renderer.WriteDiff(a.redaction.Text(redaction.Terminal, execution.Diff))
			}
			result := execution.Output
			if toolErr != nil {
				if result != "" {
					result += "\n"
				}
				if errors.Is(toolErr, session.ErrInteractionWithdrawn) {
					result += "Skipped: unanswered interaction withdrawn by user steering."
				} else {
					result += "ERROR: " + toolErr.Error()
				}
			}
			if trust.Suspicious(result) {
				warnInjection("tool:"+call.Name, result)
			}
			a.messages = append(a.messages, llm.Message{Role: "tool", Content: trust.Wrap(call.Name, result), Origin: call.Name, Untrusted: true, Name: call.Name, ToolCallID: call.ID})
			if toolErr == nil && execution.UserAnswer != "" {
				userAnswer = execution.UserAnswer
			}
			if toolErr == nil && execution.EndTurn {
				endTurn = true
				endTurnResponse = execution.Output
			}
			if len(execution.Images) > 0 {
				a.pendingImages = append(a.pendingImages, execution.Images...)
			}
			a.publishContext()
			input.setToolCall("")
		}
		if len(a.pendingImages) > 0 {
			a.messages = append(a.messages, llm.Message{
				Role:    "user",
				Content: "Image data loaded by the requested tool calls.",
				Images:  a.pendingImages,
			})
			a.pendingImages = nil
			a.publishContext()
		}
		if userAnswer != "" {
			a.messages = append(a.messages, llm.Message{Role: "user", Content: userAnswer})
			// A new reply changes the context even if the model needs to ask
			// the same question again after explaining its choices.
			identicalToolCalls = map[string]int{}
			if a.PlanMode() || a.SkillPlanMode() {
				planningQuestionsActive = true
			}
			a.publishContext()
		}
		if nextSteer == nil {
			nextSteer = input.take(false)
		}
		if nextSteer != nil {
			applySteer(nextSteer)
			step = -1
			continue
		}
		if endTurn {
			a.stateMu.Lock()
			a.lastResponse = strings.TrimSpace(endTurnResponse)
			a.stateMu.Unlock()
			a.autoCompactIfNeeded(ctx)
			if item := input.take(true); item != nil {
				applySteer(item)
				step = -1
				continue
			}
			return nil
		}
	}
	return fmt.Errorf("Reached the maximum of %d model steps. You can say \"continue\" to keep working, or use /maxsteps <NUM> to increase the limit.", a.MaxSteps())
}

func toolMayChangeWorkspace(name string) bool {
	return name == "write" || name == "edit" || name == "shell" || name == "request_directory_access"
}

func toolFingerprint(call llm.ToolCall) string {
	var value any
	if json.Unmarshal(call.Arguments, &value) == nil {
		if canonical, err := json.Marshal(value); err == nil {
			return call.Name + "\x00" + string(canonical)
		}
	}
	return call.Name + "\x00" + compactJSON(call.Arguments)
}

func compactJSON(value json.RawMessage) string {
	var out bytes.Buffer
	if json.Compact(&out, value) == nil {
		return out.String()
	}
	return string(value)
}

// SetRedaction affects output copies; conversation and execution remain raw.
func (a *Agent) SetRedaction(p *redaction.Policy) { a.redaction = p; a.trace.SetRedaction(p) }
