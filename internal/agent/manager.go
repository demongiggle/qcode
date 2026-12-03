package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"qcode/internal/prompt"
	"qcode/internal/session"
)

const (
	DefaultMaxAgents        = 20
	DefaultPromptQueueLimit = 16
	DefaultResultLimit      = 128
	maxHandoffBytes         = 4 * 1024
	maxRosterBytes          = 2 * 1024
	// delegationSource marks prompts accepted via create_agent/delegate_task.
	delegationSource = "delegation"
	// delegationCallbackSource marks automatic main callbacks queued when a
	// delegated sub-agent task finishes. It never triggers a further callback.
	delegationCallbackSource = "delegation-callback"
)

var (
	ErrManagerClosed   = errors.New("agent manager is shutting down")
	ErrUnknownAgent    = session.ErrUnknownAgent
	ErrClosedAgent     = session.ErrClosedAgent
	ErrPromptQueueFull = errors.New("prompt queue is full")
	ErrRequestNotFound = errors.New("prompt request not found")
	ErrRequestPending  = errors.New("prompt request is pending")
)

type Status = session.Status
type AgentSummary = session.Summary
type ManagerEvent = session.Event
type Submission = session.Submission
type PromptResult = session.PromptResult

const (
	StatusIdle               = session.StatusIdle
	StatusRunning            = session.StatusRunning
	StatusWaitingForApproval = session.StatusWaitingForApproval
	StatusCompleted          = session.StatusCompleted
	StatusFailed             = session.StatusFailed
	StatusCancelled          = session.StatusCancelled
	StatusClosing            = session.StatusClosing
	StatusClosed             = session.StatusClosed
)

type SessionFactory func(id, name, model string, main bool) (*Agent, error)

// SetCreationRollback lets a factory discard presentation resources if the
// manager cannot initialize and register the returned agent. The hook is
// consumed during creation, before the agent becomes available for work.
func (a *Agent) SetCreationRollback(rollback func()) { a.creationRollback = rollback }

type managedSession struct {
	summary      AgentSummary
	runner       *Agent
	cancel       context.CancelFunc
	started      time.Time
	active       *promptRequest
	queue        []*promptRequest
	latestPrompt string
}

type promptRequest struct {
	id           string
	targetID     string
	source       string
	actor        string
	prompt       string
	compact      bool
	done         chan struct{}
	result       PromptResult
	err          error
	journalIndex int
	deadline     time.Time
	finished     bool
	abortErr     error
	input        *taskInput
	// files carries delegated sub-agent ChangedFiles into main's callback
	// request so the autoreview gate sees delegated edits. Seeded at
	// request start; main's own tool calls append via AddChangedFiles.
	files []string
}

// AgentManager owns independent agent lifecycles and the shared workspace
// mutation lock. Terminal presentation remains the UI's responsibility.
type AgentManager struct {
	onSteer func(string, string)
	onClose func(string)
	// onStart runs inside a request's goroutine before the runner produces
	// anything, so presentation can record the prompt ahead of its output.
	onStart func(agentID, requestID, prompt string)

	ctx                 context.Context
	cancel              context.CancelFunc
	mu                  sync.RWMutex
	workspace           sync.Mutex
	sessions            map[string]*managedSession
	closed              map[string]struct{}
	order               []string
	nextID              int
	nextRequestID       uint64
	max                 int
	queueLimit          int
	resultLimit         int
	results             map[string]*promptRequest
	resultOrder         []string
	factory             SessionFactory
	providerFactory     ProviderSessionFactory
	providerResolver    ProviderResolver
	events              chan ManagerEvent
	wg                  sync.WaitGroup
	shutdown            bool
	stopOnce            sync.Once
	consultationTimeout time.Duration
	allowedModels       []AllowedAgentModel
	work                []session.WorkRecord
	consultationEvents  []session.ConsultationEvent
	delegationEvents    []session.DelegationEvent
	steeringEvents      []session.SteeringEvent
}

func NewAgentManager(ctx context.Context, maxAgents int) *AgentManager {
	if maxAgents <= 0 {
		maxAgents = DefaultMaxAgents
	}
	managerCtx, cancel := context.WithCancel(ctx)
	return &AgentManager{
		ctx: managerCtx, cancel: cancel, max: maxAgents,
		queueLimit: DefaultPromptQueueLimit, resultLimit: DefaultResultLimit,
		consultationTimeout: DefaultConsultationTimeout,
		sessions:            make(map[string]*managedSession), closed: make(map[string]struct{}),
		results: make(map[string]*promptRequest), events: make(chan ManagerEvent, 32),
	}
}

func (m *AgentManager) SetFactory(factory SessionFactory) {
	m.mu.Lock()
	m.factory = factory
	m.mu.Unlock()
}

func (m *AgentManager) Events() <-chan ManagerEvent { return m.events }

func (m *AgentManager) CreateMain(model string) (AgentSummary, error) {
	return m.create("main", "main", model, true)
}

func (m *AgentManager) Create(model string) (AgentSummary, error) {
	return m.createNew(model, nil)
}

func (m *AgentManager) createNew(model string, prepare func(*Agent) error, backend ...CreationBackend) (AgentSummary, error) {
	m.mu.Lock()
	if m.shutdown {
		m.mu.Unlock()
		return AgentSummary{}, fmt.Errorf("agent manager is shutting down")
	}
	if len(m.sessions) >= m.max {
		m.mu.Unlock()
		return AgentSummary{}, fmt.Errorf("agent limit reached (%d including main)", m.max)
	}
	m.nextID++
	id := fmt.Sprintf("agent-%d", m.nextID)
	m.mu.Unlock()
	return m.createPrepared(id, id, model, false, prepare, backend...)
}

// CreateInherited creates a worker and copies the parent agent's capabilities
// into it before the caller can submit work. The parent conversation and its
// main-only orchestration tools remain private to the parent.
func (m *AgentManager) CreateInherited(parentID, model string) (AgentSummary, error) {
	return m.CreateInheritedAt(context.Background(), parentID, model, "")
}

// CreateInheritedAt validates and authorizes cwd against the caller before
// creating a child, then installs its capabilities and directory before it
// becomes available for task submission. Empty cwd inherits the caller's.
// Empty thinking uses the provider default.
func (m *AgentManager) CreateInheritedAt(ctx context.Context, parentID, model, cwd string) (AgentSummary, error) {
	return m.CreateInheritedWithThinking(ctx, parentID, model, "", cwd)
}

// CreateInheritedWithThinking validates and authorizes cwd against the caller
// before creating a child, then installs its capabilities, thinking level,
// and directory before it becomes available for task submission. Empty model
// inherits the caller's model. Empty thinking uses the provider default.
// Empty cwd inherits the caller's.
func (m *AgentManager) CreateInheritedWithThinking(ctx context.Context, parentID, model, thinking, cwd string, selected ...CreationBackend) (AgentSummary, error) {
	parent, ok := m.Agent(parentID)
	if !ok {
		return AgentSummary{}, fmt.Errorf("unknown agent %q", parentID)
	}
	m.mu.RLock()
	parentSession := m.sessions[parentID]
	if parentSession == nil || parentSession.summary.Status == StatusClosing {
		m.mu.RUnlock()
		return AgentSummary{}, fmt.Errorf("%w %q", ErrClosedAgent, parentID)
	}
	if strings.TrimSpace(model) == "" {
		model = parentSession.summary.Model
	}
	var backend []CreationBackend
	if m.providerFactory != nil {
		backend = []CreationBackend{{Provider: parent.provider.Name(), Endpoint: parent.endpoint}}
	}
	m.mu.RUnlock()
	if len(selected) > 0 {
		backend = selected
	}
	if cwd == "" {
		cwd = parent.WorkingDirectory()
	}
	if cwd != "" {
		tools, ok := parent.tools.(directoryTools)
		if !ok {
			return AgentSummary{}, fmt.Errorf("working directories are unavailable for this agent")
		}
		var err error
		cwd, err = tools.ValidateWorkingDirectory(ctx, cwd)
		if err != nil {
			return AgentSummary{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return AgentSummary{}, err
	}
	return m.createNew(model, func(child *Agent) error {
		if err := child.InheritCapabilitiesFrom(parent); err != nil {
			return fmt.Errorf("inherit capabilities: %w", err)
		}
		if err := child.configureCreationThinking(ctx, thinking); err != nil {
			return err
		}
		if cwd != "" {
			tools, ok := child.tools.(directoryTools)
			if !ok {
				return fmt.Errorf("working directories are unavailable for the child")
			}
			if _, err := tools.ChangeWorkingDirectory(ctx, cwd); err != nil {
				return err
			}
			child.directoryChanged()
		}
		return ctx.Err()
	}, backend...)
}

func (m *AgentManager) create(id, name, model string, main bool) (AgentSummary, error) {
	return m.createPrepared(id, name, model, main, nil)
}

func (m *AgentManager) createPrepared(id, name, model string, main bool, prepare func(*Agent) error, backend ...CreationBackend) (AgentSummary, error) {
	m.mu.RLock()
	factory := m.factory
	providerFactory := m.providerFactory
	shuttingDown := m.shutdown
	m.mu.RUnlock()
	if shuttingDown {
		return AgentSummary{}, fmt.Errorf("agent manager is shutting down")
	}
	if len(backend) > 0 {
		if providerFactory == nil {
			return AgentSummary{}, fmt.Errorf("provider-aware agent factory is not configured")
		}
		selected := backend[0]
		factory = func(id, name, model string, main bool) (*Agent, error) {
			return providerFactory(id, name, model, main, selected)
		}
	}
	if factory == nil {
		return AgentSummary{}, fmt.Errorf("agent factory is not configured")
	}
	runner, err := factory(id, name, model, main)
	if err != nil {
		return AgentSummary{}, err
	}
	registered := false
	defer func() {
		if !registered && runner.creationRollback != nil {
			runner.creationRollback()
		}
		runner.creationRollback = nil
	}()
	if prepare != nil {
		if err := prepare(runner); err != nil {
			return AgentSummary{}, err
		}
	}
	runner.SetActivityRecorder(func(event session.WorkActivity) { m.RecordActivity(id, event) })
	runner.directoryRecorder = func(cwd string) { m.directoryChanged(id, cwd) }
	runner.progressRecorder = func(progress *session.Progress) { m.setProgress(id, progress) }
	summary := AgentSummary{Provider: runner.provider.Name(), ID: id, Name: name, Model: model, Status: StatusIdle, Cwd: runner.WorkingDirectory()}
	m.mu.Lock()
	if m.shutdown {
		m.mu.Unlock()
		return AgentSummary{}, fmt.Errorf("agent manager is shutting down")
	}
	if _, exists := m.sessions[id]; exists {
		m.mu.Unlock()
		return AgentSummary{}, fmt.Errorf("agent %q already exists", id)
	}
	if len(m.sessions) >= m.max {
		m.mu.Unlock()
		return AgentSummary{}, fmt.Errorf("agent limit reached (%d including main)", m.max)
	}
	m.sessions[id] = &managedSession{summary: summary, runner: runner}
	m.order = append(m.order, id)
	registered = true
	m.mu.Unlock()
	if main {
		runner.SetRequestContext(m.RosterContext)
	}
	return summary, nil
}

func (m *AgentManager) Agent(id string) (*Agent, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.sessions[id]
	if !ok {
		return nil, false
	}
	return s.runner, true
}

// Runner exposes a session without coupling terminal code to Agent.
func (m *AgentManager) Runner(id string) (any, bool) {
	return m.Agent(id)
}

// LatestPrompt returns the full most recently started task or delivered steer.
// Pending input never replaces it, and it remains available after a task ends.
func (m *AgentManager) LatestPrompt(id string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if s := m.sessions[id]; s != nil {
		return s.latestPrompt
	}
	return ""
}

// ClearLatestPrompt removes the pinned prompt for one agent without touching
// conversation context. /clear uses it so the active tab returns to a clean
// header; /new clears it via Reset.
func (m *AgentManager) ClearLatestPrompt(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.sessions[id]; s != nil {
		s.latestPrompt = ""
	}
}

func (m *AgentManager) List() []AgentSummary {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]AgentSummary, 0, len(m.order))
	for _, id := range m.order {
		if s := m.sessions[id]; s != nil {
			result = append(result, cloneSummary(s.summary))
		}
	}
	return result
}

func (m *AgentManager) Summary(id string) (AgentSummary, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.sessions[id]
	if !ok {
		return AgentSummary{}, fmt.Errorf("%w %q", ErrUnknownAgent, id)
	}
	return cloneSummary(s.summary), nil
}

func (m *AgentManager) Rename(id, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("agent name must not be empty")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	if !ok {
		return fmt.Errorf("unknown agent %q", id)
	}
	if s.summary.Status == StatusClosing {
		return fmt.Errorf("%w %q", ErrClosedAgent, id)
	}
	s.summary.Name = truncateUTF8(name, 64)
	return nil
}

func (m *AgentManager) UpdateModel(id, model string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	if !ok {
		return fmt.Errorf("unknown agent %q", id)
	}
	if s.summary.Status == StatusRunning || s.summary.Status == StatusWaitingForApproval || s.summary.Status == StatusClosing {
		return fmt.Errorf("agent %q is %s", id, s.summary.Status)
	}
	s.summary.Model = model
	s.runner.configurationRevision.Add(1)
	return nil
}

func (m *AgentManager) Reset(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	if !ok {
		return fmt.Errorf("unknown agent %q", id)
	}
	if s.summary.Status == StatusRunning || s.summary.Status == StatusWaitingForApproval || s.summary.Status == StatusClosing {
		return fmt.Errorf("agent %q is %s", id, s.summary.Status)
	}
	s.summary.Status = StatusIdle
	s.summary.CurrentTask = ""
	s.summary.LastOutcome = ""
	s.summary.ChangedFiles = nil
	s.summary.Error = ""
	s.latestPrompt = ""
	s.runner.resetSession()
	s.runner.invalidateContextUsage()
	s.summary.Cwd = s.runner.WorkingDirectory()
	select {
	case m.events <- ManagerEvent{Agent: cloneSummary(s.summary), DirectoryChanged: true}:
	default:
	}
	return nil
}

// Configure orders live setting changes against closure. The callback must
// only update runner settings and must not call back into the manager.
func (m *AgentManager) Configure(id string, update func() error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[id]
	if _, closed := m.closed[id]; closed || s != nil && s.summary.Status == StatusClosing {
		return fmt.Errorf("%w %q", ErrClosedAgent, id)
	}
	if s == nil {
		return fmt.Errorf("%w %q", ErrUnknownAgent, id)
	}
	return update()
}

// ConfigureIdle applies settings to an explicit agent after catalog lookups.
func (m *AgentManager) ConfigureIdle(id string, revision uint64, update func() error) error {
	return m.Configure(id, func() error {
		s := m.sessions[id]
		if m.shutdown {
			return ErrManagerClosed
		}
		if s.active != nil || len(s.queue) != 0 || s.summary.Status == StatusRunning || s.summary.Status == StatusWaitingForApproval {
			return fmt.Errorf("%w: %q", session.ErrAgentBusy, id)
		}
		if s.runner.configurationRevision.Load() != revision {
			return ErrStaleConfiguration
		}
		if err := update(); err != nil {
			return err
		}
		s.summary.Model = s.runner.backendSnapshot.Load().model
		s.runner.configurationRevision.Add(1)
		return nil
	})
}

func (m *AgentManager) Start(id, task string) error {
	_, err := m.Submit(id, task)
	return err
}

// Submit appends a prompt to the target agent's FIFO and returns immediately.
func (m *AgentManager) Submit(id, task string) (Submission, error) {
	_, submission, err := m.submit(id, task)
	return submission, err
}

// QueuedPrompts returns an independent FIFO snapshot of an agent's pending work.
func (m *AgentManager) QueuedPrompts(id string) []session.QueuedPrompt {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s := m.sessions[id]
	if s == nil {
		return nil
	}
	items := make([]session.QueuedPrompt, len(s.queue))
	for i, req := range s.queue {
		items[i] = session.QueuedPrompt{RequestID: req.id, Prompt: req.prompt, Source: req.source, Actor: req.actor, Intent: session.IntentQueue, State: session.InputPending}
	}
	return items
}

// SubmitCompact queues manual compaction alongside prompts for the same agent.
// The UI can keep accepting input and switching tabs while it runs.
func (m *AgentManager) SubmitCompact(id string) (Submission, error) {
	_, submission, err := m.submitRequest(id, "/compact", time.Time{}, true)
	return submission, err
}

// SubmitAndWait appends a prompt, then waits for that prompt's full result.
// Cancelling the wait does not remove or cancel the accepted prompt.
func (m *AgentManager) SubmitAndWait(ctx context.Context, id, task string) (PromptResult, error) {
	req, _, err := m.submit(id, task)
	if err != nil {
		return PromptResult{}, err
	}
	select {
	case <-req.done:
		return req.result, req.err
	case <-ctx.Done():
		return PromptResult{}, ctx.Err()
	}
}

// GetResult returns a completed prompt result without consuming it.
func (m *AgentManager) GetResult(requestID string) (PromptResult, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	req, ok := m.results[requestID]
	if ok {
		return req.result, req.err
	}
	for _, s := range m.sessions {
		if s.active != nil && s.active.id == requestID {
			return PromptResult{}, ErrRequestPending
		}
		for _, queued := range s.queue {
			if queued.id == requestID {
				return PromptResult{}, ErrRequestPending
			}
		}
	}
	return PromptResult{}, ErrRequestNotFound
}

func (m *AgentManager) submit(id, task string) (*promptRequest, Submission, error) {
	return m.submitRequest(id, task, time.Time{}, false)
}

func (m *AgentManager) submitRequest(id, task string, deadline time.Time, compact bool) (*promptRequest, Submission, error) {
	if strings.TrimSpace(task) == "" {
		return nil, Submission{}, fmt.Errorf("task must not be empty")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.submitRequestLocked(id, strings.TrimSpace(task), deadline, compact)
}
func (m *AgentManager) submitRequestLocked(id, task string, deadline time.Time, compact bool, attribution ...string) (*promptRequest, Submission, error) {
	if m.shutdown {
		return nil, Submission{}, ErrManagerClosed
	}
	if !deadline.IsZero() && !time.Now().Before(deadline) {
		return nil, Submission{}, context.DeadlineExceeded
	}
	s, ok := m.sessions[id]
	if !ok {
		if _, closed := m.closed[id]; closed {
			return nil, Submission{}, fmt.Errorf("%w %q", ErrClosedAgent, id)
		}
		return nil, Submission{}, fmt.Errorf("%w %q", ErrUnknownAgent, id)
	}
	if s.summary.Status == StatusClosing {
		return nil, Submission{}, fmt.Errorf("%w %q", ErrClosedAgent, id)
	}
	if s.active != nil && len(s.queue) >= m.queueLimit {
		return nil, Submission{}, fmt.Errorf("%w for agent %q (limit %d)", ErrPromptQueueFull, id, m.queueLimit)
	}
	if m.nextRequestID == ^uint64(0) {
		return nil, Submission{}, fmt.Errorf("prompt request ID space exhausted")
	}
	m.nextRequestID++
	req := &promptRequest{
		id: fmt.Sprintf("request-%d", m.nextRequestID), targetID: id,
		prompt: task, compact: compact, done: make(chan struct{}),
		journalIndex: len(m.work), deadline: deadline,
	}
	if len(attribution) > 0 {
		req.source = attribution[0]
	}
	if len(attribution) > 1 {
		req.actor = attribution[1]
	}
	m.work = append(m.work, session.WorkRecord{
		Source: req.source, Actor: req.actor, RequestID: req.id, AgentID: id, AgentName: s.summary.Name, Model: s.summary.Model,
		Prompt: req.prompt, Status: "queued", Created: time.Now().UTC(), Consultation: !deadline.IsZero(),
	})
	position := 0
	if s.active == nil {
		m.startRequestLocked(id, s, req)
	} else {
		s.queue = append(s.queue, req)
		position = len(s.queue)
		s.summary.QueueDepth = len(s.queue)
		m.emitLocked(s.summary, 0)
	}
	return req, Submission{RequestID: req.id, TargetID: id, QueuePosition: position}, nil
}

func (m *AgentManager) startRequestLocked(id string, s *managedSession, req *promptRequest) {
	var runCtx context.Context
	var cancel context.CancelFunc
	if req.deadline.IsZero() {
		runCtx, cancel = context.WithCancel(m.ctx)
	} else {
		runCtx, cancel = context.WithDeadline(m.ctx, req.deadline)
	}
	req.input = &taskInput{manager: m, request: req}
	s.active = req
	// Even work that finishes before a picker commits invalidates its snapshot.
	s.runner.configurationRevision.Add(1)
	s.summary.ActiveTaskID = req.id
	s.cancel = cancel
	s.started = time.Now()
	m.work[req.journalIndex].Status = "running"
	m.work[req.journalIndex].Started = s.started.UTC()
	s.summary.Status = StatusRunning
	s.summary.Progress = nil
	s.summary.QueueDepth = len(s.queue)
	s.summary.CurrentTask = truncateUTF8(req.prompt, 512)
	if !req.compact && !strings.HasPrefix(req.prompt, "/") {
		s.latestPrompt = req.prompt
	}
	if req.source == delegationCallbackSource && len(req.files) > 0 {
		// Seed delegated edits so main's callback summary includes them.
		// Main's own tool calls during the callback append on top.
		s.summary.ChangedFiles = append([]string(nil), req.files...)
	} else {
		s.summary.ChangedFiles = nil
	}
	s.summary.Error = ""
	runner := s.runner
	start := m.onStart
	m.wg.Add(1)
	m.emitLocked(s.summary, 0)
	go func() {
		defer m.wg.Done()
		if start != nil {
			start(id, req.id, req.prompt)
		}
		var outcome string
		var err error
		var outputTokens *int
		var modelDuration time.Duration
		if req.compact {
			outcome, err = runner.Compact(runCtx)
		} else {
			outputTokens, modelDuration, err = runner.runWithUsage(runCtx, req.prompt, req.input)
			outcome = runner.LastResponse()
		}
		if runCtx.Err() != nil {
			err = runCtx.Err()
		}
		cancel()
		m.finish(id, req, err, outcome, outputTokens, modelDuration)
	}()
}

func (m *AgentManager) finish(id string, req *promptRequest, err error, outcome string, outputTokens *int, modelDuration time.Duration) {
	m.mu.Lock()
	s := m.sessions[id]
	if s == nil || s.active != req {
		m.mu.Unlock()
		return
	}
	closing := s.summary.Status == StatusClosing
	if closing {
		err = context.Canceled
	}
	if req.abortErr != nil {
		err, outcome = req.abortErr, ""
	} else if !req.deadline.IsZero() && !time.Now().Before(req.deadline) {
		err, outcome = context.DeadlineExceeded, ""
	}
	fullOutcome := outcome
	if req.finished {
		// Cancellation cannot roll back a tool action that was already in
		// flight. Retain its actual changed files without reviving a late reply.
		m.work[req.journalIndex].ChangedFiles = append([]string(nil), s.summary.ChangedFiles...)
	}
	m.completeRequestLocked(req, outcome, err, s.summary.ChangedFiles)
	m.cancelSteersLocked(req)
	s.active = nil
	s.summary.ActiveTaskID = ""
	s.summary.Progress = nil
	s.cancel = nil
	duration := time.Since(s.started)
	if closing {
		// A closing sub-agent still owes main its completion callback.
		callbackStatus := requestStatus(err)
		var callbackErr string
		if err != nil {
			callbackErr = err.Error()
		}
		m.enqueueDelegationCallbackLocked(req, callbackStatus, "", callbackErr, s.summary.ChangedFiles, duration)
		m.finalizeCloseLocked(id, s)
		m.mu.Unlock()
		return
	}
	if err == nil {
		s.summary.Status = StatusCompleted
		s.summary.LastOutcome = truncateUTF8(strings.TrimSpace(fullOutcome), maxHandoffBytes)
		s.summary.Error = ""
	} else if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		s.summary.Status = StatusCancelled
		s.summary.Error = ""
		if errors.Is(err, context.DeadlineExceeded) {
			s.summary.Error = "Agent consultation timed out"
		}
	} else {
		// Provider, network, and tool errors are routinely transient. Keep the
		// error for the tab and roster, but leave every agent ready for its next
		// prompt without requiring a session reset.
		s.summary.Status = StatusIdle
		s.summary.Error = truncateUTF8(err.Error(), 1024)
	}
	s.summary.QueueDepth = len(s.queue)
	if err != nil {
		outputTokens = nil
		modelDuration = 0
	}
	m.emitEventLocked(ManagerEvent{Agent: s.summary, Duration: duration, OutputTokens: outputTokens, ModelDuration: modelDuration})
	// Notify main about delegated sub-agent completion (success or fail) so it
	// can gather details and decide next steps. Idle main starts the callback
	// immediately; busy main queues it behind current work.
	{
		callbackStatus := requestStatus(err)
		var callbackErr string
		if err != nil {
			callbackErr = err.Error()
		}
		var callbackResponse string
		if err == nil {
			callbackResponse = fullOutcome
		}
		m.enqueueDelegationCallbackLocked(req, callbackStatus, callbackResponse, callbackErr, s.summary.ChangedFiles, duration)
	}
	for !m.shutdown && len(s.queue) > 0 {
		next := s.queue[0]
		s.queue = s.queue[1:]
		s.summary.QueueDepth = len(s.queue)
		if !next.deadline.IsZero() && !time.Now().Before(next.deadline) {
			m.completeRequestLocked(next, "", context.DeadlineExceeded, nil)
			continue
		}
		m.startRequestLocked(id, s, next)
		break
	}
	m.mu.Unlock()
}

func (m *AgentManager) storeResultLocked(req *promptRequest, result PromptResult, err error) {
	req.result = result
	req.err = err
	m.results[req.id] = req
	m.resultOrder = append(m.resultOrder, req.id)
	for len(m.resultOrder) > m.resultLimit {
		delete(m.results, m.resultOrder[0])
		m.resultOrder = m.resultOrder[1:]
	}
}

func (m *AgentManager) Cancel(id string) error {
	m.mu.RLock()
	s, ok := m.sessions[id]
	if !ok {
		m.mu.RUnlock()
		return fmt.Errorf("unknown agent %q", id)
	}
	cancel := s.cancel
	status := s.summary.Status
	m.mu.RUnlock()
	if cancel == nil || status != StatusRunning && status != StatusWaitingForApproval {
		return fmt.Errorf("agent %q is not running", id)
	}
	cancel()
	return nil
}

func (m *AgentManager) Close(id string) error {
	return m.close(context.Background(), id)
}

func (m *AgentManager) close(ctx context.Context, id string) error {
	if id == "main" {
		return fmt.Errorf("main agent cannot be closed")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	s, ok := m.sessions[id]
	if !ok {
		if _, closed := m.closed[id]; closed {
			return nil
		}
		return fmt.Errorf("unknown agent %q", id)
	}
	if s.summary.Status == StatusClosing {
		return nil
	}
	if m.shutdown {
		return ErrManagerClosed
	}
	s.summary.Status = StatusClosing
	s.summary.Progress = nil
	for _, req := range s.queue {
		m.completeRequestLocked(req, "", context.Canceled, nil)
		if req.source == delegationSource {
			m.enqueueDelegationCallbackLocked(req, requestStatus(context.Canceled), "", context.Canceled.Error(), nil, 0)
		}
	}
	s.queue = nil
	s.summary.QueueDepth = 0
	if s.active != nil {
		m.cancelSteersLocked(s.active)
	}
	// InteractionScope uses this lock too: no late request can open between
	// marking the agent closing and withdrawing its existing interactions.
	if m.onClose != nil {
		m.onClose(id)
	}
	if s.active != nil {
		m.emitLocked(s.summary, 0)
		s.cancel()
		return nil
	}
	m.finalizeCloseLocked(id, s)
	return nil
}

func (m *AgentManager) finalizeCloseLocked(id string, s *managedSession) {
	delete(m.sessions, id)
	m.closed[id] = struct{}{}
	for i, candidate := range m.order {
		if candidate == id {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
	s.summary.Status = StatusClosed
	s.runner.releaseContext()
	s.runner = nil
	s.latestPrompt = ""
	select {
	case m.events <- ManagerEvent{Agent: cloneSummary(s.summary), Closed: true}:
	default:
	}
}

// ClosedIDs is durable reconciliation state, independent of buffered events.
func (m *AgentManager) ClosedIDs() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	ids := make([]string, 0, len(m.closed))
	for id := range m.closed {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// SetCloseObserver runs under the manager lock and must not call the manager.
func (m *AgentManager) SetCloseObserver(observer func(string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onClose = observer
}

func (m *AgentManager) SetWaitingForApproval(id string, waiting bool) {
	m.mu.Lock()
	if s := m.sessions[id]; s != nil {
		if waiting && s.summary.Status == StatusRunning {
			s.summary.Status = StatusWaitingForApproval
			m.emitLocked(s.summary, 0)
		} else if !waiting && s.summary.Status == StatusWaitingForApproval {
			s.summary.Status = StatusRunning
			m.emitLocked(s.summary, 0)
		}
	}
	m.mu.Unlock()
}

func (m *AgentManager) AddChangedFiles(id string, files ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[id]
	if s == nil {
		return
	}
	seen := make(map[string]bool, len(s.summary.ChangedFiles))
	for _, path := range s.summary.ChangedFiles {
		seen[path] = true
	}
	for _, path := range files {
		if path = strings.TrimSpace(path); path != "" && !seen[path] {
			s.summary.ChangedFiles = append(s.summary.ChangedFiles, path)
			seen[path] = true
		}
	}
	sort.Strings(s.summary.ChangedFiles)
}

// RecordActivity attaches one concise activity summary to the agent's running
// request. Tool output never enters the work journal.
func (m *AgentManager) RecordActivity(id string, event session.WorkActivity) {
	if event.Action == "" || event.Summary == "" {
		return
	}
	if event.Time.IsZero() {
		event.Time = time.Now().UTC()
	}
	event.Action = truncateUTF8(event.Action, 64)
	event.Summary = truncateUTF8(event.Summary, 1024)
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[id]
	if s == nil || s.active == nil || s.active.journalIndex < 0 || s.active.journalIndex >= len(m.work) {
		return
	}
	work := &m.work[s.active.journalIndex]
	if len(work.Activities) >= session.MaxWorkActivities {
		work.ActivitiesTruncated = true
		return
	}
	work.Activities = append(work.Activities, event)
}

func (m *AgentManager) RosterContext() string {
	list := m.List()
	var lines []string
	for _, item := range list {
		if item.ID == "main" {
			continue
		}
		line := fmt.Sprintf("- %s name=%q model=%q status=%s", item.ID, truncateUTF8(item.Name, 40), truncateUTF8(item.Model, 60), item.Status)
		if item.Cwd != "" {
			line += " cwd=" + strconvQuote(truncateUTF8(item.Cwd, 160))
		}
		if item.CurrentTask != "" {
			line += " task=" + strconvQuote(truncateUTF8(item.CurrentTask, 80))
		}
		if item.LastOutcome != "" {
			line += " outcome=" + strconvQuote(truncateUTF8(item.LastOutcome, 100))
		}
		if len(item.ChangedFiles) > 0 {
			line += " files=" + truncateUTF8(strings.Join(item.ChangedFiles, ","), 80)
		}
		if item.Error != "" {
			line += " error=" + strconvQuote(truncateUTF8(item.Error, 80))
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return ""
	}
	text := prompt.AgentRosterReference + strings.Join(lines, "\n")
	return truncateUTF8(text, maxRosterBytes)
}

func (m *AgentManager) emitLocked(summary AgentSummary, duration time.Duration) {
	m.emitEventLocked(ManagerEvent{Agent: summary, Duration: duration})
}

func (m *AgentManager) emitEventLocked(event ManagerEvent) {
	event.Agent = cloneSummary(event.Agent)
	select {
	case m.events <- event:
	default:
	}
}

func (m *AgentManager) Shutdown() {
	m.stopOnce.Do(func() {
		m.mu.Lock()
		m.shutdown = true
		for _, s := range m.sessions {
			for _, req := range s.queue {
				m.completeRequestLocked(req, "", context.Canceled, nil)
			}
			s.queue = nil
			s.summary.QueueDepth = 0
		}
		m.mu.Unlock()
		m.cancel()
		m.wg.Wait()
		close(m.events)
	})
}

func cloneSummary(summary AgentSummary) AgentSummary {
	summary.ChangedFiles = append([]string(nil), summary.ChangedFiles...)
	if summary.Progress != nil {
		progress := *summary.Progress
		summary.Progress = &progress
	}
	return summary
}

func truncateUTF8(value string, limit int) string {
	if limit <= 0 || len(value) <= limit {
		return value
	}
	end := limit
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	if end > 3 {
		return value[:end-3] + "..."
	}
	return value[:end]
}

func strconvQuote(value string) string {
	data, _ := json.Marshal(value)
	return string(data)
}
