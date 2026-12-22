package agent

import (
	"bytes"
	"context"
	"encoding/json"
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
	"qcode/internal/trace"
)

const maxIdenticalToolCalls = 3

const repeatedToolRecoveryTemplate = `Recovery notice: the tool %q has been requested with unchanged arguments %d times during this request. Treat the previous tool result as authoritative. Do not request that exact tool call again. Re-evaluate the user's goal and either choose a different next action with materially different arguments, or provide the final answer if the goal is complete. If the previous result failed, change the approach rather than retrying unchanged.`

// DefaultAutoCompactThreshold is the percentage of a known context window
// used before the next request is compacted.
const DefaultAutoCompactThreshold = 80

type Agent struct {
	debug debugRecorder
	conversation
	contextBudget
	modeState
	agentSettings
	usageTracker

	redaction         *redaction.Policy
	learningStore     learning.Store
	learningBudget    int
	learningContext   string
	learningSessionID string
	// cacheSessionID is the agent-owned random session identity for
	// prompt_cache_key namespacing (#81). It is independent of
	// provider-instance routing IDs and persists as SavedState.CacheSessionID.
	cacheSessionID string
	tools          Toolset
	trace          *trace.Logger
	out            io.Writer
	currentStep    atomic.Int64
	stateMu        sync.RWMutex
	requestContext func() string

	learningResolves int
	contextResolves  int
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
}

// releaseContext runs only after the runner returns (or while it is idle).
// Journal records live in the manager and are deliberately retained.
func (a *Agent) releaseContext() {
	closeLLMProvider(a.provider)
	a.messages = nil
	a.chatGPTContext = chatGPTContextHistory{}
	a.skillContext = skillContextHistory{}
	a.pendingImages = nil
	a.taskContext, a.dynamicContext = "", ""
	a.checkpoint.Store(nil)
	a.setLastResponse("")
	a.artifactMu.Lock()
	a.latestPlan, a.latestSkillDraft = nil, nil
	a.latestTodo = nil
	a.todoVersion = 0
	a.artifactMu.Unlock()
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
	a := &Agent{
		trace: logger, out: out, tools: toolset,
		agentSettings: agentSettings{provider: provider, model: model},
		conversation:  conversation{system: system, messages: []llm.Message{{Role: "system", Content: system}}},
		contextBudget: contextBudget{autoCompact: true, autoCompactThreshold: DefaultAutoCompactThreshold},
	}
	a.rotateCacheSessionID()
	a.maxSteps.Store(int64(maxSteps))
	a.publishContext()
	return a
}

func (a *Agent) SetVerbose(verbose bool) { a.trace.SetVerbose(verbose) }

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

func thinkingCapability(p llm.Provider, model string) llm.ThinkingCapability {
	if provider, ok := p.(llm.ThinkingProvider); ok {
		return provider.ThinkingCapability(model)
	}
	return llm.ThinkingCapability{RequestFormat: llm.ThinkingRequestNone, ReplayFormat: llm.ThinkingReplayNone}
}

// setThinking chooses an optional model-supported level. An empty value means
// use the provider/model default and omit optional request fields.
func (a *Agent) setThinking(level string) error {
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

func thinkingLevelAllowed(capability llm.ThinkingCapability, level string) bool {
	for _, allowed := range capability.Levels {
		if level == allowed {
			return true
		}
	}
	return false
}

func (a *Agent) setSkillsWithContents(skills []prompt.SkillSummary, contents map[string]string) {
	a.storeSkillSelection(skills, contents)
	a.syncSkillsPrompt()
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
	skills := source.skillSelection()
	a.setSkillsWithContents(skills.summaries, skills.bodies)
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
	a.setLastResponse("")
	a.resetUsage(llm.SessionUsage{})
	a.learningContext = ""
	a.learningSessionID = ""
	a.planMode.Store(false)
	a.skillPlanMode.Store(false)
	a.questionsAsked = 0
	a.planningQuestionRounds = 0
	a.askedQuestions = nil
	a.artifactMu.Lock()
	a.latestPlan = nil
	a.latestSkillDraft = nil
	a.latestTodo = nil
	a.todoVersion++
	a.artifactMu.Unlock()
	a.system = a.modeSystem()
	a.messages = []llm.Message{{Role: "system", Content: a.system}}
	a.chatGPTContext = chatGPTContextHistory{}
	a.skillContext.reset(a.activeSkillPromptSection())
	// /new rotates the cache-session identity so the next session cannot
	// reuse the previous session's cache accounting group.
	a.rotateCacheSessionID()
	if resetter, ok := a.tools.(interface{ ResetSession() }); ok {
		resetter.ResetSession()
	}
}

// ResetForPlanExecution exits Plan mode and discards prior conversation history
// so implementation starts in a fresh context focused only on the approved
// plan. Provider/model/thinking, tools (cwd, directory grants, toggles),
// skills, runtime settings, cumulative session usage, and latestPlan (for
// /plan show) are preserved.
func (a *Agent) ResetForPlanExecution() {
	a.resetForPlanExecution()
}

func (a *Agent) resetForPlanExecution() {
	a.pendingImages = nil
	a.taskContext, a.dynamicContext = "", ""
	a.setLastResponse("")
	a.setDiagnostics(llm.Response{})
	a.learningContext = ""
	a.questionsAsked = 0
	a.planningQuestionRounds = 0
	a.askedQuestions = nil
	a.artifactMu.Lock()
	a.planMode.Store(false)
	a.skillPlanMode.Store(false)
	a.planDecisionPending = false
	a.skillPlanDecisionPending = false
	a.latestTodo = nil
	a.todoVersion++
	a.artifactMu.Unlock()
	a.system = a.modeSystem()
	a.messages = []llm.Message{{Role: "system", Content: a.system}}
	a.chatGPTContext = chatGPTContextHistory{}
	a.skillContext.reset(a.activeSkillPromptSection())
	a.contextMessages = 0
	a.rotateCacheSessionID()
	a.invalidateContextUsage()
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
	names := toolNames(a.tools)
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
	toggleTool(a.tools, name, enabled)
	if name == "skill" {
		a.syncSkillsPrompt()
		return
	}
	a.invalidateContextUsage()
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
	return toolEnabled(a.tools, name)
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
