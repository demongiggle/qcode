package agent

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"qcode/internal/llm"
	"qcode/internal/prompt"
	"qcode/internal/session"
	"qcode/internal/trust"
)

// SavedMessage explicitly includes images, which are omitted by the wire message type.
type SavedMessage struct {
	llm.Message
	Images    []llm.Image
	ToolCalls []SavedToolCall `json:"tool_calls,omitempty"`
}

// Arguments are bytes rather than RawMessage so even a malformed provider
// tool call can be saved alongside the error it produced.
type SavedToolCall struct {
	ID, Name         string
	Arguments        []byte
	ThoughtSignature string `json:"thought_signature,omitempty"`
}

type SavedState struct {
	ArtifactVersion uint64
	ProviderSession string
	// CacheSessionID is the agent-owned random session identity for
	// prompt_cache_key namespacing (#81). Only the base identity is
	// persisted; transmitted keys are namespaced digests recomputed per
	// request and never stored.
	CacheSessionID                                  string
	PendingImages                                   []llm.Image
	Provider, Model, Thinking, Endpoint, System     string
	Messages                                        []SavedMessage
	LastResponse                                    string
	ContextWindow, ContextOverride, ContextMessages int
	ContextUsed                                     int `json:"context_used,omitempty"`
	ContextUsage                                    *llm.Usage
	Usage                                           llm.SessionUsage
	UsageVersion                                    int `json:"usage_version,omitempty"`
	Remaining                                       int
	Known, Estimated                                bool
	AutoCompact                                     bool
	AutoCompactThreshold, MaxSteps                  int
	Skills                                          []prompt.SkillSummary
	AlwaysContents                                  map[string]string `json:"always_contents,omitempty"`
	PlanMode                                        bool
	LatestPlan                                      *Plan
	SkillPlanMode                                   bool
	InteractiveMode                                 bool
	LatestSkillDraft                                *SkillDraft
	LatestTodo                                      *Todo
	Tools                                           json.RawMessage
}

type persistentTools interface {
	SaveTools() json.RawMessage
	RestoreTools(json.RawMessage) error
}

type skillBodyLoader interface {
	LoadSkill(name string) (string, error)
}

type restoreWarningRecorder interface {
	AddRestoreWarning(warning string)
}

func (t *managedToolset) SaveTools() json.RawMessage {
	if base, ok := t.base.(persistentTools); ok {
		return base.SaveTools()
	}
	return nil
}

func (t *managedToolset) RestoreTools(data json.RawMessage) error {
	if base, ok := t.base.(persistentTools); ok {
		return base.RestoreTools(data)
	}
	return nil
}

func (t *managedToolset) RestoreToolSelections(data json.RawMessage) error {
	if base, ok := t.base.(interface{ RestoreToolSelections(json.RawMessage) error }); ok {
		return base.RestoreToolSelections(data)
	}
	return nil
}

func (t *managedToolset) RestoreWarnings() []string {
	if base, ok := t.base.(interface{ RestoreWarnings() []string }); ok {
		return base.RestoreWarnings()
	}
	return nil
}

func (a *Agent) RestoreWarnings() []string {
	if base, ok := a.tools.(interface{ RestoreWarnings() []string }); ok {
		return base.RestoreWarnings()
	}
	return nil
}

// publishCheckpoint runs only on the agent's state-owning goroutine. Readers
// receive immutable JSON and never access the live conversation.
func (a *Agent) publishCheckpoint() {
	a.backendSnapshot.Store(&backendSnapshot{provider: a.provider, model: a.model, thinking: a.thinking})
	skills := a.skillSelection()
	s := SavedState{Provider: a.provider.Name(), Model: a.model, Thinking: a.thinking, Endpoint: a.endpoint, System: a.system,
		ContextWindow: a.contextWindow, ContextOverride: a.contextOverride, ContextMessages: a.contextMessages,
		ContextUsage: a.contextUsage, AutoCompact: a.autoCompact, AutoCompactThreshold: a.autoCompactThreshold,
		MaxSteps: a.MaxSteps(), Skills: skills.summaries,
		AlwaysContents: skills.bodies, PendingImages: a.pendingImages,
		PlanMode: a.PlanMode(), SkillPlanMode: a.SkillPlanMode(), InteractiveMode: a.InteractiveMode()}
	if plan, ok := a.LatestPlan(); ok {
		s.LatestPlan = &plan
	}
	if draft, ok := a.LatestSkillDraft(); ok {
		s.LatestSkillDraft = &draft
	}
	if todo, ok := a.LatestTodo(); ok {
		s.LatestTodo = &todo
	}
	s.LastResponse, s.Usage = a.LastResponse(), a.SessionUsage()
	s.UsageVersion = llm.UsageSchemaVersion
	s.ArtifactVersion = a.ArtifactVersion()
	if c := a.contextStatus.Load(); c != nil {
		s.ContextUsed = c.used
		s.Remaining, s.Known, s.Estimated = c.remaining, c.known, c.estimated
	}
	for _, m := range a.messages {
		saved := SavedMessage{Message: m, Images: m.Images}
		for _, call := range m.ToolCalls {
			saved.ToolCalls = append(saved.ToolCalls, SavedToolCall{ID: call.ID, Name: call.Name, Arguments: call.Arguments, ThoughtSignature: call.ThoughtSignature})
		}
		s.Messages = append(s.Messages, saved)
	}
	if t, ok := a.tools.(persistentTools); ok {
		s.Tools = t.SaveTools()
	}
	if p, ok := a.provider.(interface{ SessionIdentity() string }); ok {
		s.ProviderSession = p.SessionIdentity()
	}
	// Persist only the base cache identity; transmitted keys are namespaced
	// digests recomputed per request.
	s.CacheSessionID = a.ensureCacheSessionID()
	// A max-steps update can happen from the UI while the agent goroutine is
	// publishing its checkpoint. Compare-and-swap prevents either checkpoint
	// writer from overwriting the other's update.
	for {
		s.MaxSteps = a.MaxSteps()
		data, err := json.Marshal(s)
		if err != nil {
			return
		}
		previous := a.checkpoint.Load()
		if a.checkpoint.CompareAndSwap(previous, &data) {
			return
		}
	}
}

// updateCheckpointMaxSteps changes only the persisted runtime setting. It is
// intentionally separate from publishCheckpoint because it may be called by
// the UI while the agent is running.
func (a *Agent) updateCheckpointMaxSteps(maxSteps int) {
	for {
		previous := a.checkpoint.Load()
		if previous == nil {
			return
		}
		var state SavedState
		if err := json.Unmarshal(*previous, &state); err != nil {
			return
		}
		state.MaxSteps = maxSteps
		data, err := json.Marshal(state)
		if err != nil {
			return
		}
		if a.checkpoint.CompareAndSwap(previous, &data) {
			return
		}
	}
}

func (a *Agent) SetEndpoint(endpoint string) {
	a.endpoint = endpoint
	a.configurationRevision.Add(1)
	a.publishCheckpoint()
}

// RestoreFreshState applies a checkpoint's settings to a detached new agent.
// Conversation state and provider identity are never imported. Tool selections
// are reapplied after the normal reset, which clears directory grants.
func (a *Agent) RestoreFreshState(data json.RawMessage) error {
	var saved SavedState
	if err := json.Unmarshal(data, &saved); err != nil {
		return err
	}
	fresh := SavedState{
		Provider: saved.Provider, Model: saved.Model, Thinking: saved.Thinking, Endpoint: saved.Endpoint,
		Messages:      []SavedMessage{{Message: llm.Message{Role: "system"}}},
		ContextWindow: saved.ContextWindow, ContextOverride: saved.ContextOverride,
		AutoCompact: saved.AutoCompact, AutoCompactThreshold: saved.AutoCompactThreshold,
		MaxSteps: saved.MaxSteps,
		Skills:   saved.Skills, AlwaysContents: saved.AlwaysContents, InteractiveMode: saved.InteractiveMode,
	}
	settings, err := json.Marshal(fresh)
	if err != nil {
		return err
	}
	if err := a.RestoreState(settings); err != nil {
		return err
	}
	// An empty level explicitly clears a factory's startup thinking preference.
	if err := a.setRestoredThinking(saved.Thinking); err != nil {
		return err
	}
	a.ResetSession()
	if t, ok := a.tools.(interface{ RestoreToolSelections(json.RawMessage) error }); ok && len(saved.Tools) > 0 {
		if err := t.RestoreToolSelections(saved.Tools); err != nil {
			return err
		}
	}
	a.invalidateContextUsage()
	return nil
}

// restoreSessionUsage carries a persisted session total into memory without
// silently upgrading legacy data. Version 2 snapshots round-trip exactly.
// Legacy snapshots (missing UsageVersion) retain their old numeric totals and
// Missing count, start new coverage counters at zero, and stay marked
// uncertain until /new. Request counts and cache data are never reconstructed.
func restoreSessionUsage(saved llm.SessionUsage, version int) llm.SessionUsage {
	if version == llm.UsageSchemaVersion {
		return saved
	}
	legacy := saved
	legacy.InputReported = 0
	legacy.OutputReported = 0
	legacy.CacheReadReported = 0
	legacy.CacheWriteReported = 0
	legacy.CacheReadTokens = 0
	legacy.CacheWriteTokens = 0
	legacy.CacheRatioReadTokens = 0
	legacy.CacheRatioInputTokens = 0
	legacy.CacheRatioRequests = 0
	if legacy.InputTokens != 0 || legacy.OutputTokens != 0 || legacy.TotalTokens != 0 || legacy.Missing != 0 || legacy.Requests != 0 {
		legacy.LegacyUncertain = true
	}
	return llm.MigrateLegacySessionUsage(legacy)
}

// restoreContextUsage invalidates legacy per-request context usage: pre-schema
// totals mixed ambiguous zeros with reported zeros, so they must not feed the
// context display after a resume. Version 2 usage is sanitized, never trusted
// blindly.
func restoreContextUsage(saved *llm.Usage, version int) *llm.Usage {
	if version != llm.UsageSchemaVersion {
		return nil
	}
	return llm.NormalizeUsage(saved)
}

func (a *Agent) setRestoredThinking(level string) error {
	if err := a.setThinking(level); err != nil {
		if llm.Kind(a.provider) == llm.OllamaCloudKind {
			return a.setThinking("")
		}
		return err
	}
	return nil
}

func (a *Agent) RestoreState(data json.RawMessage) error {
	var s SavedState
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	if s.Provider != a.provider.Name() || s.Model != a.model || s.Model == "" || len(s.Messages) == 0 || s.Messages[0].Role != "system" || s.MaxSteps < 1 || s.Remaining < 0 || s.Remaining > 100 {
		return fmt.Errorf("incompatible agent state")
	}
	if p, ok := a.provider.(interface{ RestoreSessionIdentity(string) error }); ok {
		if err := p.RestoreSessionIdentity(s.ProviderSession); err != nil {
			return err
		}
	}
	if t, ok := a.tools.(persistentTools); ok && len(s.Tools) > 0 {
		if err := t.RestoreTools(s.Tools); err != nil {
			return err
		}
	}
	a.messages = nil
	a.chatGPTContext = chatGPTContextHistory{}
	cleanedHistory := false
	for _, m := range s.Messages {
		m.Message.Images = m.Images
		m.Message.ToolCalls = nil
		for _, call := range m.ToolCalls {
			m.Message.ToolCalls = append(m.Message.ToolCalls, llm.ToolCall{ID: call.ID, Name: call.Name, Arguments: call.Arguments, ThoughtSignature: call.ThoughtSignature})
		}
		switch m.Role {
		case "user", "assistant":
			// Mark only imported turns. Keep their text out of JSON envelopes so
			// models cannot mistake history annotations for the answer format.
			content, cleaned := trust.UnwrapRestored(m.Role, m.Content)
			m.Content = content
			cleanedHistory = cleanedHistory || cleaned
			m.Origin = "restored_" + m.Role
			m.Untrusted = true
		case "tool":
			if !m.Untrusted {
				m.Origin = m.Name
				if m.Origin == "" {
					m.Origin = "restored_tool"
				}
				m.Content = trust.Wrap(m.Origin, m.Content)
				m.Untrusted = true
				cleanedHistory = true
			}
		}
		a.messages = append(a.messages, m.Message)
	}
	if llm.Kind(a.provider) != llm.OllamaCloudKind {
		a.endpoint = s.Endpoint
	}
	lastResponse, _ := trust.UnwrapRestored("assistant", s.LastResponse)
	a.setLastResponse(lastResponse)
	a.messages[0].Content = a.system // Never import a system prompt from a saved file.
	if s.Thinking != "" {
		if err := a.setRestoredThinking(s.Thinking); err != nil {
			return fmt.Errorf("incompatible thinking level: %w", err)
		}
	}
	a.contextWindow, a.contextOverride, a.contextMessages = s.ContextWindow, s.ContextOverride, s.ContextMessages
	a.resetUsage(restoreSessionUsage(s.Usage, s.UsageVersion))
	a.contextUsage = restoreContextUsage(s.ContextUsage, s.UsageVersion)
	// Restored history is reference data with new provenance; any prior
	// request-prefix calibration is invalid. The saved meter snapshot is
	// preserved until the next preparation republishes it.
	a.prepared.valid = false
	a.calibration.valid = false
	a.autoCompact, a.autoCompactThreshold = s.AutoCompact, s.AutoCompactThreshold
	a.artifactVersion = s.ArtifactVersion
	a.planMode.Store(s.PlanMode)
	a.skillPlanMode.Store(s.SkillPlanMode)
	a.interactiveMode.Store(s.InteractiveMode)
	// AutoreviewEnabled is intentionally not restored: the global UI config
	// is the single source of truth and is applied at creation time.
	if s.LatestPlan != nil {
		plan := s.LatestPlan.clone()
		a.latestPlan = &plan
	}
	if s.LatestSkillDraft != nil {
		draft := s.LatestSkillDraft.clone()
		a.latestSkillDraft = &draft
	}
	if s.LatestTodo != nil {
		todo := s.LatestTodo.clone()
		a.latestTodo = &todo
	}
	a.maxSteps.Store(int64(s.MaxSteps))
	// Cache identity survives resume. Legacy saves missing the field
	// initialize once; malformed stored values regenerate safely instead of
	// failing the resume.
	if llm.IsValidCacheSessionID(s.CacheSessionID) {
		a.setCacheSessionID(s.CacheSessionID)
	} else {
		a.rotateCacheSessionID()
	}
	alwaysBodies := s.AlwaysContents
	if len(s.Tools) > 0 {
		if loader, ok := a.tools.(skillBodyLoader); ok && len(s.Skills) > 0 {
			refreshed := make(map[string]string, len(s.AlwaysContents))
			for _, skill := range s.Skills {
				if !skill.AlwaysLoad {
					continue
				}
				body, loadErr := loader.LoadSkill(skill.Name)
				if loadErr == nil {
					refreshed[skill.Name] = body
					continue
				}
				if savedBody, ok := s.AlwaysContents[skill.Name]; ok && savedBody != "" {
					refreshed[skill.Name] = savedBody
					if warner, ok := a.tools.(restoreWarningRecorder); ok {
						warner.AddRestoreWarning(fmt.Sprintf("Always-loaded skill %q could not be refreshed from disk (%v); using saved copy.", skill.Name, loadErr))
					}
				}
			}
			alwaysBodies = refreshed
		}
	}
	a.storeSkillSelection(s.Skills, alwaysBodies)
	a.updateModeSystem()
	a.pendingImages = s.PendingImages
	capacity, _ := a.ContextCapacity()
	used := s.ContextUsed
	if used <= 0 {
		if a.contextUsage != nil {
			used = a.contextUsage.Total()
			if a.contextMessages >= 0 && a.contextMessages < len(a.messages) {
				used += estimateTokens(a.messages[a.contextMessages:])
			}
		} else if s.Known && capacity > 0 {
			used = capacity * (100 - max(0, min(100, s.Remaining))) / 100
		}
	}
	a.contextStatus.Store(&contextStatus{
		used:      max(0, used),
		capacity:  capacity,
		remaining: s.Remaining,
		known:     s.Known,
		estimated: s.Estimated,
	})
	if cleanedHistory {
		a.invalidateContextUsage()
	} else {
		a.publishCheckpoint()
	}
	return nil
}

func (m *AgentManager) SaveAgents() ([]session.SavedAgent, int) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.saveAgentsLocked()
}

// SaveSessionState captures identities, checkpoints, and work under one lock.
// Otherwise concurrent creation could save a journal with an agent ID newer
// than the snapshot's NextID, making the snapshot impossible to restore.
func (m *AgentManager) SaveSessionState() ([]session.SavedAgent, int, *session.WorkHistory) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	agents, next := m.saveAgentsLocked()
	return agents, next, m.saveWorkHistoryLocked()
}

func (m *AgentManager) saveAgentsLocked() ([]session.SavedAgent, int) {
	var result []session.SavedAgent
	for _, id := range m.order {
		s := m.sessions[id]
		if s.summary.Status == StatusClosing {
			continue
		}
		if data := s.runner.checkpoint.Load(); data != nil {
			summary := cloneSummary(s.summary)
			summary.Progress = nil
			var identity struct{ Model string }
			_ = json.Unmarshal(*data, &identity)
			summary.Model = identity.Model
			result = append(result, session.SavedAgent{Summary: summary, State: append(json.RawMessage(nil), (*data)...), LatestPrompt: s.latestPrompt})
		}
	}
	return result, m.nextID
}

// FlushEvents requires an active presentation consumer and an idle manager.
// The UI calls it before saving a session it is about to leave.
func (m *AgentManager) FlushEvents() {
	done := make(chan struct{})
	m.events <- session.Event{Barrier: done}
	<-done
}

// RestoreAgents is used on a detached manager before any tasks or event readers start.
func (m *AgentManager) RestoreAgents(saved []session.SavedAgent, nextID int) error {
	if nextID < 0 {
		return fmt.Errorf("invalid next agent ID")
	}
	seen := map[string]bool{}
	for _, item := range saved {
		if item.Summary.ID == "" || seen[item.Summary.ID] {
			return fmt.Errorf("invalid agent IDs")
		}
		seen[item.Summary.ID] = true
		if item.Summary.ID != "main" {
			n, err := strconv.Atoi(strings.TrimPrefix(item.Summary.ID, "agent-"))
			if err != nil || n < 1 || n > nextID || item.Summary.ID != fmt.Sprintf("agent-%d", n) {
				return fmt.Errorf("invalid saved agent ID")
			}
		}
	}
	if !seen["main"] || len(saved) > m.max {
		return fmt.Errorf("invalid saved agent roster")
	}
	for _, item := range saved {
		if _, err := m.create(item.Summary.ID, item.Summary.Name, item.Summary.Model, item.Summary.ID == "main"); err != nil {
			return err
		}
		s := m.sessions[item.Summary.ID]
		if err := s.runner.RestoreState(item.State); err != nil {
			return err
		}
		s.runner.debug.record("restored_messages", s.runner.debug.messages(s.runner.messages), nil)
		s.summary = item.Summary
		s.summary.Provider = s.runner.provider.Name()
		s.summary.Cwd = s.runner.WorkingDirectory()
		s.summary.LastOutcome, _ = trust.UnwrapRestored("assistant", s.summary.LastOutcome)
		s.latestPrompt = item.LatestPrompt
		if s.summary.Status == StatusRunning || s.summary.Status == StatusWaitingForApproval {
			s.summary.Status = StatusCancelled
			s.summary.Error = "Interrupted when the previous process ended"
		}
		s.summary.QueueDepth = 0
		s.summary.ActiveTaskID = ""
		s.summary.Progress = nil
	}
	m.nextID = nextID
	return nil
}
