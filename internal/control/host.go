package control

import (
	"context"
	"sync"
	"time"

	"qcode/internal/agent"
	"qcode/internal/session"
)

const legacyEventBuffer = 32

type Snapshot struct {
	Sequence       uint64                            `json:"sequence"`
	Agents         []session.Summary                 `json:"agents"`
	Interactions   []Interaction                     `json:"interactions,omitempty"`
	PendingInputs  map[string][]session.QueuedPrompt `json:"pending_inputs,omitempty"`
	SteeringEvents []session.SteeringEvent           `json:"steering_events,omitempty"`
}

// Host is the single in-process application runtime shared by every control
// surface. AgentManager remains responsible for agent execution; Host adds
// transport-neutral snapshots, broadcast events, and human interactions.
type Host struct {
	manager      *agent.AgentManager
	events       *eventBus
	interactions *InteractionBroker
	legacyEvents chan session.Event
	done         chan struct{}
	shutdownOnce sync.Once
}

func NewHost(ctx context.Context, maxAgents int) *Host {
	if ctx == nil {
		ctx = context.Background()
	}
	manager := agent.NewAgentManager(ctx, maxAgents)
	host := &Host{
		manager:      manager,
		events:       newEventBus(defaultEventHistory),
		legacyEvents: make(chan session.Event, legacyEventBuffer),
		done:         make(chan struct{}),
	}
	host.interactions = newInteractionBroker(
		func(interaction Interaction) {
			host.events.publish(Event{Type: EventInteractionRequested, Interaction: &interaction})
		},
		func(resolution Resolution) {
			host.events.publish(Event{Type: EventInteractionResolved, Resolution: &resolution})
		},
	)
	manager.SetSteeringObserver(host.interactions.WithdrawTask)
	manager.SetCloseObserver(host.interactions.WithdrawAgent)
	go host.forwardEvents()
	return host
}

func (h *Host) forwardEvents() {
	defer close(h.done)
	defer close(h.legacyEvents)
	defer h.events.close()
	closed := make(map[string]bool)
	reconcileClosed := func() {
		for _, id := range h.manager.ClosedIDs() {
			if closed[id] {
				continue
			}
			closed[id] = true
			summary := session.Summary{ID: id, Status: session.StatusClosed}
			h.events.publish(Event{Type: EventAgentClosed, Agent: &summary})
			select {
			case h.legacyEvents <- session.Event{Agent: summary, Closed: true}:
			default:
			}
		}
	}
	for event := range h.manager.Events() {
		reconcileClosed()
		if event.Barrier != nil {
			// Barriers belong to the one local presentation consumer. They are
			// deliberately excluded from the broadcast transport contract.
			h.legacyEvents <- event
			continue
		}
		if event.Closed || closed[event.Agent.ID] {
			continue
		}
		eventType := EventAgentChanged
		if event.Consultation {
			eventType = EventConsultationChanged
		}
		summary := event.Agent
		h.events.publish(Event{
			Type: eventType, Agent: &summary, Duration: event.Duration,
			Consultation: event.Consultation, Time: time.Now().UTC(),
			DirectoryChanged: event.DirectoryChanged,
		})
		select {
		case h.legacyEvents <- event:
		default:
		}
	}
	reconcileClosed()
}

// Events preserves the current TUI presentation contract. New adapters should
// use Subscribe so each client receives an independent cursor.
func (h *Host) Events() <-chan session.Event { return h.legacyEvents }

func (h *Host) Subscribe(ctx context.Context, after uint64) *Subscription {
	return h.events.subscribe(ctx, after)
}

// Snapshot is intentionally sampled after the event cursor. Concurrent state
// changes may therefore be replayed twice, but cannot be missed by a client
// that subscribes after Sequence; applying agent snapshots is idempotent.
func (h *Host) Snapshot() Snapshot {
	sequence := h.events.sequence()
	snapshot := Snapshot{Sequence: sequence, Agents: h.List(), Interactions: h.interactions.Pending(), PendingInputs: make(map[string][]session.QueuedPrompt), SteeringEvents: h.SteeringEvents(0)}
	for _, summary := range snapshot.Agents {
		snapshot.PendingInputs[summary.ID] = h.PendingInputs(summary.ID)
	}
	return snapshot
}

func (h *Host) Interactions() *InteractionBroker { return h.interactions }

func (h *Host) BeginInteraction(interaction session.Interaction) (session.InteractionWaiter, error) {
	var waiter session.InteractionWaiter
	err := h.manager.InteractionScope(interaction.AgentID, func(taskID, toolCallID string) error {
		interaction.TaskID = taskID
		interaction.ToolCallID = toolCallID
		var err error
		waiter, err = h.interactions.Begin(interaction)
		return err
	})
	return waiter, err
}

func (h *Host) ResolveInteraction(resolution session.Resolution) error {
	for _, item := range h.interactions.Pending() {
		if item.ID == resolution.InteractionID {
			// Order answers against close/steer under the same lock as Begin.
			return h.manager.InteractionScope(item.AgentID, func(string, string) error {
				return h.interactions.Resolve(resolution)
			})
		}
	}
	return h.interactions.Resolve(resolution)
}

func (h *Host) PendingInteractions() []session.Interaction { return h.interactions.Pending() }

func (h *Host) SetFactory(factory agent.SessionFactory) { h.manager.SetFactory(factory) }

func (h *Host) SetConsultationTimeout(timeout time.Duration) error {
	return h.manager.SetConsultationTimeout(timeout)
}

func (h *Host) CreateMain(model string) (session.Summary, error) { return h.manager.CreateMain(model) }
func (h *Host) Create(model string) (session.Summary, error)     { return h.manager.Create(model) }
func (h *Host) List() []session.Summary                          { return h.manager.List() }
func (h *Host) Summary(id string) (session.Summary, error)       { return h.manager.Summary(id) }
func (h *Host) Agent(id string) (*agent.Agent, bool)             { return h.manager.Agent(id) }
func (h *Host) Runner(id string) (any, bool)                     { return h.manager.Runner(id) }
func (h *Host) LatestPrompt(id string) string                    { return h.manager.LatestPrompt(id) }
func (h *Host) ClearLatestPrompt(id string)                      { h.manager.ClearLatestPrompt(id) }

func (h *Host) Start(id, task string) error { return h.manager.Start(id, task) }
func (h *Host) Submit(id, task string) (session.Submission, error) {
	return h.manager.Submit(id, task)
}
func (h *Host) QueuedPrompts(id string) []session.QueuedPrompt {
	return h.manager.QueuedPrompts(id)
}
func (h *Host) SubmitCompact(id string) (session.Submission, error) {
	return h.manager.SubmitCompact(id)
}
func (h *Host) SubmitAndWait(ctx context.Context, id, task string) (session.PromptResult, error) {
	return h.manager.SubmitAndWait(ctx, id, task)
}
func (h *Host) GetResult(requestID string) (session.PromptResult, error) {
	return h.manager.GetResult(requestID)
}

func (h *Host) Rename(id, name string) error       { return h.manager.Rename(id, name) }
func (h *Host) Cancel(id string) error             { return h.manager.Cancel(id) }
func (h *Host) Close(id string) error              { return h.manager.Close(id) }
func (h *Host) ClosedIDs() []string                { return h.manager.ClosedIDs() }
func (h *Host) Reset(id string) error              { return h.manager.Reset(id) }
func (h *Host) UpdateModel(id, model string) error { return h.manager.UpdateModel(id, model) }
func (h *Host) SetAllowedAgentModels(entries []agent.AllowedAgentModel) {
	h.manager.SetAllowedAgentModels(entries)
}
func (h *Host) AllowedAgentModels() []agent.AllowedAgentModel {
	return h.manager.AllowedAgentModels()
}
func (h *Host) Configure(id string, update func() error) error {
	return h.manager.Configure(id, update)
}
func (h *Host) ConfigureIdle(id string, revision uint64, update func() error) error {
	return h.manager.ConfigureIdle(id, revision, update)
}

func (h *Host) SetWaitingForApproval(id string, waiting bool) {
	h.manager.SetWaitingForApproval(id, waiting)
}

func (h *Host) WrapToolset(id string, tools agent.Toolset, main bool) agent.Toolset {
	return h.manager.WrapToolset(id, tools, main)
}
func (h *Host) AgentKnowledge(id string) string { return h.manager.AgentKnowledge(id) }

func (h *Host) SaveAgents() ([]session.SavedAgent, int) { return h.manager.SaveAgents() }
func (h *Host) SaveSessionState() ([]session.SavedAgent, int, *session.WorkHistory) {
	return h.manager.SaveSessionState()
}
func (h *Host) SaveWorkHistory() *session.WorkHistory { return h.manager.SaveWorkHistory() }
func (h *Host) WorkRecords() []session.WorkRecord     { return h.manager.WorkRecords() }
func (h *Host) RestoreAgents(saved []session.SavedAgent, nextID int) error {
	return h.manager.RestoreAgents(saved, nextID)
}
func (h *Host) RestoreWorkHistory(saved *session.WorkHistory) error {
	return h.manager.RestoreWorkHistory(saved)
}
func (h *Host) ConsultationEvents(after uint64) []session.ConsultationEvent {
	return h.manager.ConsultationEvents(after)
}
func (h *Host) FlushEvents() { h.manager.FlushEvents() }

func (h *Host) Shutdown() {
	h.shutdownOnce.Do(func() {
		h.manager.Shutdown()
		<-h.done
	})
}

func (h *Host) SubmitPrompt(input session.PromptSubmission) (session.Submission, error) {
	sub, err := h.manager.SubmitPrompt(input)

	return sub, err
}
func (h *Host) PendingInputs(id string) []session.QueuedPrompt { return h.manager.PendingInputs(id) }
func (h *Host) CancelInput(id, promptID string) error          { return h.manager.CancelInput(id, promptID) }
func (h *Host) SteeringEvents(after uint64) []session.SteeringEvent {
	return h.manager.SteeringEvents(after)
}

func (h *Host) CancelTask(id, observedID string) error { return h.manager.CancelTask(id, observedID) }
func (h *Host) SetStartObserver(observer func(agentID, requestID, prompt string)) {
	h.manager.SetStartObserver(observer)
}

// SetProviderFactory enables explicit backend selection for new agents.
func (h *Host) SetProviderFactory(factory agent.ProviderSessionFactory) {
	h.manager.SetProviderFactory(factory)
}

func (h *Host) CreateWithProvider(model string, backend agent.CreationBackend) (session.Summary, error) {
	return h.manager.CreateWithProvider(model, backend)
}

func (h *Host) CreateConfigured(ctx context.Context, model, thinking string, backend ...session.CreationBackend) (session.Summary, error) {
	return h.manager.CreateConfigured(ctx, model, thinking, backend...)
}

func (h *Host) ConfigurationRevision(id string) (uint64, error) {
	return h.manager.ConfigurationRevision(id)
}

func (h *Host) SwitchBackend(id string, expectedRevision uint64, next agent.BackendSwitch) error {
	return h.manager.SwitchBackend(id, expectedRevision, next)
}

func (h *Host) Backend(id string) (agent.CreationBackend, error) { return h.manager.Backend(id) }

func (h *Host) SetProviderResolver(r agent.ProviderResolver) { h.manager.SetProviderResolver(r) }
