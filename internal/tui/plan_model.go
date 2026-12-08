package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"qcode/internal/llm"
	"qcode/internal/session"
)

// handlePlanActWithModelSelection lets the user pick a provider, model, and
// thinking level before implementing the approved plan. Cancelling any
// selector keeps the agent in Plan mode without starting implementation.
func (u *UI) handlePlanActWithModelSelection(ctx context.Context) {
	controller, ok := u.runner.(planController)
	if !ok {
		u.view.PrintSystemMessage(yellow + "Plan mode is unavailable." + reset)
		return
	}
	if _, exists := controller.LatestPlanText(); !exists {
		u.view.PrintSystemMessage(yellow + "No complete plan is available. Ask qcode to submit a plan first." + reset)
		return
	}
	if u.manager == nil {
		u.view.PrintSystemMessage(yellow + "Plan execution requires the interactive agent manager." + reset)
		return
	}
	if !u.activeAgentConfigurable() {
		return
	}
	if !u.selectPlanBackendAndCommit(ctx) {
		return
	}
	u.handlePlanCommand(ctx, []string{"/plan", "act"})
}

// selectPlanBackendAndCommit runs provider/model/thinking selectors and
// commits the chosen backend. It reports whether the caller should proceed
// with plan implementation. Any cancellation or failure leaves Plan mode
// active and returns false.
func (u *UI) selectPlanBackendAndCommit(ctx context.Context) bool {
	if manager, ok := u.manager.(backendController); ok && u.providers.factory != nil {
		return u.selectPlanProviderAndCommit(ctx, manager)
	}
	return u.selectPlanModelAndCommit(ctx)
}

func (u *UI) selectPlanProviderAndCommit(ctx context.Context, manager backendController) bool {
	u.view.mu.Lock()
	id, oldProvider, oldModel, runner := u.activeAgent, u.provider, u.model, u.runner
	writer := u.runtimePreferences.Model
	u.view.mu.Unlock()
	revision, err := manager.ConfigurationRevision(id)
	if err != nil {
		u.view.PrintSystemMessage(yellow + err.Error() + reset)
		return false
	}
	oldThinking := ""
	if thinking, ok := runner.(thinkingRunner); ok {
		oldThinking = thinking.ThinkingLevel()
	}
	names := u.availableProviderNames()
	isAvailable := func(name string) bool { return u.isProviderSelectable(name, oldProvider) }
	labels, disabled := u.providerLabelsWithAvailability(names, isAvailable)
	visible := listWindow(u.view.height, 1)
	for {
		var selectedDisplay string
		var accepted bool
		var err error
		_ = u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
			selectedDisplay, accepted, err = selectOptionWithDisabled(in, u.termView().ThemedSelectorWriter(), labels, disabled, u.providerLabel(oldProvider), visible, u.view.width, ColorEnabled(u.view.out), "provider", false)
			return nil
		})
		if err != nil {
			u.view.PrintSystemMessage(yellow + "Unable to select provider: " + err.Error() + reset)
			return false
		}
		if !accepted {
			u.view.PrintSystemMessage(dim + "Provider/model selection cancelled; staying in Plan mode." + reset)
			return false
		}
		resolved, ok := u.resolveProviderID(stripProviderSetupSuffix(selectedDisplay), names)
		if !ok {
			u.view.PrintSystemMessage(yellow + "Unknown provider: " + sanitizeDiffLine(selectedDisplay, "<ESC>") + ". Supported: " + strings.Join(labels, ", ") + reset)
			return false
		}
		if !isAvailable(resolved) {
			if message := u.providerSetupHintMessage(resolved); message != "" {
				u.view.PrintSystemMessage(yellow + sanitizeDiffLine(message, "<ESC>") + reset)
			} else {
				u.view.PrintSystemMessage(yellow + "Provider " + u.providerLabel(resolved) + " needs setup first." + reset)
			}
			continue
		}
		name := resolved
		fetchCtx, cancel := context.WithCancel(ctx)
		u.inputController.SetCancel(cancel)
		u.view.ShowTransientStatus(dim + "Preparing provider... Ctrl+C to cancel" + reset)
		lookupCtx, stopLookup := context.WithTimeout(fetchCtx, 30*time.Second)
		provider, endpoint, err := u.providers.factory(lookupCtx, name)
		var models []string
		if err == nil {
			if provider == nil || provider.Name() != name {
				err = fmt.Errorf("provider factory returned an incompatible backend")
			} else if lister, ok := provider.(llm.ModelLister); ok {
				models, err = lister.Models(lookupCtx)
			} else {
				err = fmt.Errorf("provider %s does not support model discovery", u.providerLabel(name))
			}
		}
		stopLookup()
		u.view.ClearTransientStatus()
		if err != nil {
			u.inputController.SetCancel(nil)
			cancel()
			if errors.Is(err, context.Canceled) {
				u.view.PrintSystemMessage(dim + "Provider/model selection cancelled; staying in Plan mode." + reset)
			} else {
				u.view.PrintSystemMessage(yellow + "Unable to switch provider: " + err.Error() + reset)
			}
			return false
		}
		if len(models) == 0 {
			u.inputController.SetCancel(nil)
			cancel()
			u.view.PrintSystemMessage(yellow + "The provider returned no models; staying in Plan mode." + reset)
			return false
		}
		// Associate each provider with its last-used model so switching back
		// restores it when still available.
		u.rememberProviderModel(oldProvider, oldModel, oldThinking)
		initial := ""
		if name == oldProvider {
			initial = oldModel
		} else if rememberedModel, _, ok := u.rememberedProviderModel(name); ok && containsOption(models, rememberedModel) {
			initial = rememberedModel
		} else if containsOption(models, oldModel) {
			initial = oldModel
		}
		candidate := &providerModelRunner{provider: provider, models: models}
		model, level, accepted, back, selectErr := u.selectPlanModelThinking(fetchCtx, candidate, initial, visible)
		if selectErr != nil {
			u.inputController.SetCancel(nil)
			cancel()
			u.view.PrintSystemMessage(yellow + "Unable to select model: " + selectErr.Error() + reset)
			return false
		}
		if back {
			u.inputController.SetCancel(nil)
			cancel()
			continue
		}
		if !accepted {
			u.inputController.SetCancel(nil)
			cancel()
			u.view.PrintSystemMessage(dim + "Provider/model selection cancelled; staying in Plan mode." + reset)
			return false
		}
		if validator, ok := provider.(llm.ModelValidator); ok {
			if err := validator.ValidateModel(model); err != nil {
				u.inputController.SetCancel(nil)
				cancel()
				u.view.PrintSystemMessage(yellow + err.Error() + reset)
				return false
			}
		}
		capacity := 0
		if tracker, ok := provider.(llm.ContextWindowProvider); ok {
			contextCtx, stop := context.WithTimeout(fetchCtx, 2*time.Second)
			if value, err := tracker.ContextWindow(contextCtx, model); err == nil && value > 0 {
				capacity = value
			}
			stop()
		}
		if err := fetchCtx.Err(); err != nil {
			u.inputController.SetCancel(nil)
			cancel()
			u.view.PrintSystemMessage(yellow + "Provider/model selection cancelled or timed out; staying in Plan mode." + reset)
			return false
		}
		if err := u.commitProvider(manager, id, revision, writer, session.BackendSwitch{Provider: provider, Endpoint: endpoint, Model: model, Thinking: level, ContextCapacity: capacity}); err != nil {
			u.inputController.SetCancel(nil)
			cancel()
			u.view.PrintSystemMessage(yellow + "Unable to switch provider: " + err.Error() + reset)
			return false
		}
		u.inputController.SetCancel(nil)
		cancel()
		u.signalPresentation()
		u.termView().DrawStatusBar()
		u.view.PrintSystemMessage(green + "Provider: " + u.providerLabel(name) + interfaceGlyph(u.view.unicode, " · model: ", " | model: ") + sanitizeDiffLine(model, "<ESC>") + reset)
		if oldThinking != "" && level == "" {
			u.view.PrintSystemMessage(dim + "Thinking reset to the target provider/model default." + reset)
		}
		u.view.PrintSystemMessage(yellow + "History kept. This provider uses a different backend, so the next request may fail — if it does, run /new to start fresh." + reset)
		return true
	}
}

// selectPlanModelThinking always prompts for a model and then for a thinking
// level when the backend supports it. Back reports Esc at the model step so
// the caller can return to the provider picker.
func (u *UI) selectPlanModelThinking(ctx context.Context, runner *providerModelRunner, initial string, visible int) (string, string, bool, bool, error) {
	query := ""
	current := initial
	for {
		var model, nextQuery string
		var result selectorResult
		var err error
		_ = u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
			model, result, nextQuery, err = selectModelWithQuery(in, u.termView().ThemedSelectorWriter(), runner.models, current, query, visible, u.view.width, ColorEnabled(u.view.out))
			return nil
		})
		query = nextQuery
		if err != nil || result != selectorAccepted {
			return "", "", false, result == selectorBack, err
		}
		current = model
		level, accepted, back, err := u.selectThinkingLevelWithBack(ctx, runner, model, visible)
		if back {
			continue
		}
		return model, level, accepted, false, err
	}
}

func (u *UI) selectPlanModelAndCommit(ctx context.Context) bool {
	target, ok := u.beginActiveSettings()
	if !ok {
		return false
	}
	runner, ok := u.runner.(modelRunner)
	if !ok {
		u.view.PrintSystemMessage(yellow + "Model selection is unavailable." + reset)
		return false
	}
	fetchCtx, cancel := context.WithCancel(ctx)
	u.inputController.SetCancel(cancel)
	u.view.ShowTransientStatus(dim + "Waiting for models...  Ctrl+C to cancel" + reset)
	models, err := runner.ListModels(fetchCtx)
	u.inputController.SetCancel(nil)
	cancel()
	u.view.ClearTransientStatus()
	if errors.Is(err, context.Canceled) {
		u.view.PrintSystemMessage(dim + "Provider/model selection cancelled; staying in Plan mode." + reset)
		return false
	}
	if err != nil {
		u.view.PrintSystemMessage(yellow + "Unable to list models: " + err.Error() + reset)
		return false
	}
	if len(models) == 0 {
		u.view.PrintSystemMessage(dim + "The provider returned no models; staying in Plan mode." + reset)
		return false
	}
	visible := listWindow(u.view.height, filterHeaderRows)
	modelQuery := ""
	var selected, level string
	for {
		var result selectorResult
		var selectErr error
		_ = u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
			selected, result, modelQuery, selectErr = selectModelWithQuery(in, u.termView().ThemedSelectorWriter(), models, u.currentModel(), modelQuery, visible, u.view.width, ColorEnabled(u.view.out))
			return nil
		})
		if selectErr != nil {
			u.view.PrintSystemMessage(yellow + "Unable to select model: " + selectErr.Error() + reset)
			return false
		}
		if result != selectorAccepted {
			u.view.PrintSystemMessage(dim + "Provider/model selection cancelled; staying in Plan mode." + reset)
			return false
		}
		var selectedThinking, back bool
		level, selectedThinking, back, err = u.selectThinkingLevelWithBack(ctx, runner, selected, visible)
		if err != nil {
			u.view.PrintSystemMessage(yellow + "Unable to select thinking level: " + err.Error() + reset)
			return false
		}
		if back {
			continue
		}
		if !selectedThinking {
			u.view.PrintSystemMessage(dim + "Provider/model selection cancelled; staying in Plan mode." + reset)
			return false
		}
		break
	}
	oldModel, provider, applied := u.commitModelSelection(ctx, target, runner, selected, level)
	if !applied {
		return false
	}
	message := green + "Model: " + sanitizeDiffLine(selected, "<ESC>")
	if level != "" {
		message += interfaceGlyph(u.view.unicode, " · thinking: ", " | thinking: ") + sanitizeDiffLine(level, "<ESC>")
	}
	u.view.PrintSystemMessage(message + reset)
	if llm.ProviderRouteChanged(u.providerKind(provider), oldModel, selected) {
		u.view.PrintSystemMessage(yellow + "History kept. This model uses a different backend than the previous one, so the next request may fail — if it does, run /new to start fresh." + reset)
	}
	return true
}
