package agent

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync/atomic"

	"qcode/internal/llm"
	"qcode/internal/prompt"
	"qcode/internal/settings"
	"qcode/internal/trace"
)

type agentSettings struct {
	parallel              *settings.Parallelism
	configurationRevision atomic.Uint64
	backendSnapshot       atomic.Pointer[backendSnapshot]
	provider              llm.Provider
	model                 string
	endpoint              string
	thinking              string
	maxSteps              atomic.Int64
	skills                atomic.Pointer[skillSelection]
}

type InitialSettings struct {
	Parallel       *settings.Parallelism
	Thinking       string
	Skills         []prompt.SkillSummary
	AlwaysContents map[string]string
}

// NewConfigured initializes the model's thinking level and skill selection
// before the agent is registered with a manager.
func NewConfigured(provider llm.Provider, model string, toolset Toolset, logger *trace.Logger, out io.Writer, maxSteps int, system string, initial InitialSettings) (*Agent, error) {
	a := NewWithSystem(provider, model, toolset, logger, out, maxSteps, system)
	a.parallel = initial.Parallel
	if len(initial.Skills) > 0 {
		a.setSkillsWithContents(initial.Skills, initial.AlwaysContents)
	}
	if initial.Thinking != "" {
		if err := a.setThinking(initial.Thinking); err != nil {
			return nil, err
		}
	}
	return a, nil
}

type settingsEditor struct{ agent *Agent }

func (s settingsEditor) SetModel(model, thinking string, contextCapacity int) error {
	a := s.agent
	if strings.TrimSpace(model) == "" || contextCapacity < 0 {
		return fmt.Errorf("invalid model settings")
	}
	thinking = strings.ToLower(strings.TrimSpace(thinking))
	capability := thinkingCapability(a.provider, model)
	if thinking != "" && (!capability.Adjustable || !thinkingLevelAllowed(capability, thinking)) {
		return fmt.Errorf("thinking level %q is not supported by model %q", thinking, model)
	}
	if a.model != model {
		if llm.ProviderRouteChanged(a.provider, a.model, model) {
			stripOpaqueHistoryReplay(a.messages)
		}
		a.contextWindow = 0
		a.contextOverride = 0
		a.contextUsage = nil
		a.chatGPTContext = chatGPTContextHistory{}
	}
	a.model, a.thinking = model, thinking
	if contextCapacity > 0 && a.contextOverride == 0 {
		a.contextWindow = contextCapacity
	}
	a.invalidatePreparedCache()
	a.publishContext()
	return nil
}

func (s settingsEditor) SetSkills(skills []prompt.SkillSummary, bodies map[string]string) {
	s.agent.setSkillsWithContents(skills, bodies)
}

// MaxSteps returns the maximum number of model turns allowed for each request.
func (a *agentSettings) MaxSteps() int { return int(a.maxSteps.Load()) }

// ListModels returns the provider's currently available models.
func (a *agentSettings) ListModels(ctx context.Context) ([]string, error) {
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

func (a *agentSettings) ModelRoute(model string) string {
	return llm.ModelRouteFor(a.backendSnapshot.Load().provider, model)
}

// ThinkingCapability returns the selected model's provider-neutral thinking
// policy. Providers that do not advertise a policy safely return no control.
func (a *agentSettings) ThinkingCapability() llm.ThinkingCapability {
	state := a.backendSnapshot.Load()
	return thinkingCapability(state.provider, state.model)
}

// ThinkingCapabilityFor permits a UI to inspect a prospective model before it
// commits the model selection.
func (a *agentSettings) ThinkingCapabilityFor(model string) llm.ThinkingCapability {
	return thinkingCapability(a.backendSnapshot.Load().provider, model)
}

// ModelMetadata exposes optional discovery without changing the live model.
func (a *agentSettings) ModelMetadata() llm.ModelMetadataProvider {
	metadata, _ := a.backendSnapshot.Load().provider.(llm.ModelMetadataProvider)
	return metadata
}

// ThinkingLevel returns the explicit level, if any. Empty uses the model
// default and intentionally results in no optional provider request field.
func (a *agentSettings) ThinkingLevel() string { return a.backendSnapshot.Load().thinking }

// A skillSelection owns its summaries and bodies. Both are immutable once
// published so readers can use a snapshot across updates.
type skillSelection struct {
	summaries []prompt.SkillSummary
	bodies    map[string]string
}

func (a *agentSettings) storeSkillSelection(skills []prompt.SkillSummary, bodies map[string]string) {
	next := skillSelection{summaries: append([]prompt.SkillSummary(nil), skills...)}
	if len(bodies) > 0 {
		next.bodies = maps.Clone(bodies)
	}
	a.skills.Store(&next)
}

func (a *agentSettings) skillSelection() skillSelection {
	if selection := a.skills.Load(); selection != nil {
		return *selection
	}
	return skillSelection{}
}

// AlwaysContents returns a copy of the cached always-loaded skill bodies.
func (a *agentSettings) AlwaysContents() map[string]string {
	return maps.Clone(a.skillSelection().bodies)
}

// SelectedSkills returns a copy of the skills advertised to the model.
func (a *agentSettings) SelectedSkills() []prompt.SkillSummary {
	return slices.Clone(a.skillSelection().summaries)
}
