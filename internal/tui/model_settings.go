package tui

import (
	"context"
	"fmt"

	"qcode/internal/session"
)

func modelContextCapacity(ctx context.Context, runner any, model string) int {
	if tracker, ok := runner.(interface {
		DiscoverContextWindow(context.Context, string) (int, bool)
	}); ok {
		capacity, _ := tracker.DiscoverContextWindow(ctx, model)
		return capacity
	}
	return 0
}

func (u *UI) commitModelSelection(ctx context.Context, target settingsTarget, runner modelRunner, model, thinking string) (oldModel, provider string, applied bool) {
	capacity := modelContextCapacity(ctx, runner, model)
	applied = u.applyActiveSettings(target, func(editor session.AgentSettings) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if editor != nil {
			return editor.SetModel(model, thinking, capacity)
		}
		standalone, ok := runner.(interface{ SetModel(string) })
		if !ok {
			return fmt.Errorf("model selection is unavailable")
		}
		standalone.SetModel(model)
		return nil
	}, func() {
		u.view.mu.Lock()
		oldModel, provider = u.model, u.provider
		u.model = model
		if view := u.views[target.id]; view != nil {
			view.model = model
		}
		u.view.mu.Unlock()
		u.persistModelPreference(provider, model, thinking)
	})
	if applied {
		u.termView().DrawStatusBar()
		u.signalPresentation()
	}
	return
}
