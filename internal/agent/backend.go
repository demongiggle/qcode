package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"qcode/internal/llm"
	"qcode/internal/session"
)

func closeLLMProvider(p llm.Provider) {
	if closer, ok := p.(io.Closer); ok {
		_ = closer.Close()
	}
}

// Immutable view for concurrent catalog/status readers. Execution still owns the
// mutable conversation; a switch is only permitted while execution is idle.
type backendSnapshot struct {
	provider        llm.Provider
	model, thinking string
}

var ErrStaleConfiguration = errors.New("agent configuration changed")

// CreationBackend selects a backend, not a provider instance. Factories must
// construct a fresh provider (and provider session identity) for each agent.
type CreationBackend = session.CreationBackend

// ProviderSessionFactory is optional; SessionFactory remains the default path,
// including restore factories that select backends from saved agent states.
type ProviderSessionFactory func(id, name, model string, main bool, backend CreationBackend) (*Agent, error)

func (m *AgentManager) SetProviderFactory(factory ProviderSessionFactory) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.providerFactory = factory
}

// CreateWithProvider creates an independent agent using the selected backend.
func (m *AgentManager) CreateWithProvider(model string, backend CreationBackend) (AgentSummary, error) {
	return m.createNew(model, nil, backend)
}

// CreateConfigured installs the worker's thinking level before registration.
// An optional backend selects the connection for the fresh worker.
func (m *AgentManager) CreateConfigured(ctx context.Context, model, thinking string, backend ...CreationBackend) (AgentSummary, error) {
	if err := ctx.Err(); err != nil {
		return AgentSummary{}, err
	}
	return m.createNew(model, func(child *Agent) error {
		if err := child.configureCreationThinking(ctx, thinking); err != nil {
			return err
		}
		child.RefreshContext(ctx)
		return ctx.Err()
	}, backend...)
}

// configureCreationThinking runs before the new worker is registered.
func (a *Agent) configureCreationThinking(ctx context.Context, level string) error {
	level = strings.TrimSpace(level)
	if level != "" && ctx.Err() == nil {
		if metadata := a.ModelMetadata(); metadata != nil {
			metadata.RefreshModelMetadata(ctx, a.model)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if level != "" {
		return a.setThinking(level)
	}
	return nil
}

// BackendSwitch contains an externally prepared provider and discovered capacity.
// ContextCapacity is zero when unknown. No discovery is performed by SwitchBackend.
// Provider thinking capabilities must already be available locally.
type BackendSwitch = session.BackendSwitch

// ConfigurationRevision is the optimistic concurrency token for settings changes.
func (m *AgentManager) ConfigurationRevision(id string) (uint64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s := m.sessions[id]
	if _, closed := m.closed[id]; closed || s != nil && s.summary.Status == StatusClosing {
		return 0, fmt.Errorf("%w %q", ErrClosedAgent, id)
	}
	if s == nil {
		return 0, fmt.Errorf("%w %q", ErrUnknownAgent, id)
	}
	return s.runner.configurationRevision.Load(), nil
}

// SwitchBackend atomically replaces settings on the existing Agent, never its
// conversation or capabilities. Read the revision BEFORE external discovery;
// start, close, and configuration changes during discovery are checked here.
// Completed/failed/cancelled agents are idle for this purpose when no work remains.
func (m *AgentManager) SwitchBackend(id string, expectedRevision uint64, next BackendSwitch) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.settingsTargetLocked(id, expectedRevision)
	if err != nil {
		return err
	}
	a := s.runner
	if next.Provider == nil || strings.TrimSpace(next.Model) == "" || next.ContextCapacity < 0 {
		return fmt.Errorf("invalid backend settings")
	}
	level := strings.ToLower(strings.TrimSpace(next.Thinking))
	if level != "" {
		p, ok := next.Provider.(llm.ThinkingProvider)
		if !ok {
			return fmt.Errorf("thinking level %q is not supported by model %q", level, next.Model)
		}
		capability := p.ThinkingCapability(next.Model)
		if !capability.Adjustable || !thinkingLevelAllowed(capability, level) {
			return fmt.Errorf("thinking level %q is not supported by model %q", level, next.Model)
		}
	}
	oldBackend := ""
	if a.provider != nil {
		oldBackend = a.provider.Name()
	}
	backendChanged := oldBackend != next.Provider.Name() || a.endpoint != next.Endpoint
	if backendChanged || a.model != next.Model && llm.ModelRouteFor(a.provider, a.model) != llm.ModelRouteFor(next.Provider, next.Model) {
		stripOpaqueHistoryReplay(a.messages)
	}
	prevProvider := a.provider
	a.setDiagnostics(llm.Response{})
	a.chatGPTContext = chatGPTContextHistory{}
	a.provider, a.endpoint, a.model, a.thinking = next.Provider, next.Endpoint, next.Model, level
	if prevProvider != nil && prevProvider != next.Provider {
		closeLLMProvider(prevProvider)
	}
	a.contextWindow, a.contextOverride = next.ContextCapacity, 0
	a.contextUsage, a.contextMessages = nil, 0
	a.invalidatePreparedCache()
	a.configurationRevision.Add(1)
	s.summary.Model = next.Model
	s.summary.Provider = next.Provider.Name()
	a.publishContext()
	a.publishCheckpoint()
	// Refresh presentation without reporting task completion. A plain status
	// event would make handleAgentEvent print the idle/completed status (e.g.
	// "idle") into the transcript; DirectoryChanged refreshes tab/status bars
	// while skipping completion output, matching Reset.
	m.emitEventLocked(ManagerEvent{Agent: s.summary, DirectoryChanged: true})
	return nil
}

// Backend returns only the non-secret identity needed to create an independent
// agent. It is safe to sample while the parent is running.
func (m *AgentManager) Backend(id string) (CreationBackend, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s := m.sessions[id]
	if s == nil || s.summary.Status == StatusClosing {
		return CreationBackend{}, fmt.Errorf("agent %q is unavailable", id)
	}
	return CreationBackend{Provider: s.runner.provider.Name(), Endpoint: s.runner.endpoint}, nil
}

// ProviderResolver prepares a backend without creating an agent.
type ProviderResolver func(context.Context, string, *string) (llm.Provider, string, error)

func (m *AgentManager) SetProviderResolver(resolve ProviderResolver) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.providerResolver = resolve
}

// stripOpaqueHistoryReplay removes provider- and credential-bound opaque
// reasoning items (such as encrypted_content from Responses) and tool-call
// signatures when switching backends or endpoints. Visible assistant text and
// normalized ToolCalls/tool results remain intact so responsesInput and other
// adapters reconstruct the conversation cleanly without triggering
// invalid_encrypted_content errors under the new credentials.
func stripOpaqueHistoryReplay(messages []llm.Message) {
	for i := range messages {
		messages[i].ReasoningDetails = nil
		messages[i].ReplayProtocol = ""
		for j := range messages[i].ToolCalls {
			messages[i].ToolCalls[j].ThoughtSignature = ""
		}
	}
}
