package main

import (
	"context"

	"qcode/internal/config"
	"qcode/internal/llm"
	"qcode/internal/memo"
	"qcode/internal/prompt"
	"qcode/internal/tui"
)

// applyStartupPreferences seeds a newly constructed UI from the launch config
// and the effective provider, model and thinking level (including CLI overrides).
func applyStartupPreferences(ui *tui.UI, opts options, providers *providerBuilder) error {
	cfg := providers.config
	ui.SetRedaction(providers.policy)
	if cfg.Parallel != nil {
		ui.Parallel.Set(*cfg.Parallel)
	}
	kinds := map[string]string{}
	for name := range cfg.Providers {
		if kind, err := cfg.ProviderKind(name); err == nil {
			kinds[name] = kind
		}
	}
	ui.SetProviderInstances(kinds)
	if !opts.demo && !opts.jsonEvents {
		ui.SetProviderFactory(func(ctx context.Context, name string) (llm.Provider, string, error) {
			prepared, err := providers.prepare(ctx, name, nil)
			return prepared.Provider, prepared.Endpoint, err
		})
		ui.SetProviderAvailabilityChecker(providers.availability)
	}
	models, thinking := cfg.SeededProviderModels()
	ui.SetRememberedProviderModels(models, thinking)
	ui.RememberProviderModel(opts.provider, opts.model, opts.thinking)
	ui.SetStatuslineHidden(cfg.StatuslineHidden)
	runs := config.DefaultAutoReviewRuns
	if cfg.AutoReviewRuns != nil {
		runs = *cfg.AutoReviewRuns
	}
	ui.SetAutoreview(cfg.AutoReview != nil && *cfg.AutoReview, cfg.AutoReviewProvider, cfg.AutoReviewModel, runs)
	if cfg.Theme != "" {
		return ui.SetTheme(cfg.Theme)
	}
	return nil
}

// startupUIServices are shared across sessions in the terminal UI.
type startupUIServices struct {
	preferences     *config.RuntimePreferenceWriter
	loadSkills      func() ([]prompt.SkillSummary, error)
	loadSkillBodies func([]string) (map[string]string, error)
	skillLocations  []string
	memoStore       *memo.FileStore
}

func (s startupUIServices) attach(ui *tui.UI) {
	if s.preferences != nil {
		ui.SetRuntimePreferenceWriters(tui.RuntimePreferenceWriters{
			Parallel:      s.preferences,
			Model:         s.preferences,
			Autoreview:    s.preferences,
			Display:       s.preferences,
			Interactive:   s.preferences,
			Skills:        s.preferences,
			AllowedModels: s.preferences,
		})
	}
	ui.SetSkillCatalogLoader(s.loadSkills)
	ui.SetSkillBodyLoader(s.loadSkillBodies)
	ui.SetSkillLocations(s.skillLocations)
	if s.memoStore != nil {
		ui.SetMemoStore(s.memoStore)
	}
}
