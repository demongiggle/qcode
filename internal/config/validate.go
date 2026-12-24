package config

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"qcode/internal/redaction"
	"qcode/internal/settings"
	"qcode/internal/theme"
)

func validate(path string, cfg Config) error { return validateConfig(path, cfg, false) }

func validateConfig(path string, cfg Config, partial bool) error {
	for name, profile := range cfg.Providers {
		kind, err := cfg.ProviderKind(name)
		if partial && profile.Type == nil && !validProvider(name) && settings.ValidProviderName(name) {
			kind, err = "", nil
		}
		if err != nil {
			return fmt.Errorf("parse config %s: %w", path, err)
		}
		if kind == "chatgpt" && profile.APIKey != nil && *profile.APIKey != "" {
			return fmt.Errorf("parse config %s: providers.%s.api_key is unsupported (use OAuth): %w", path, name, errFatalProviderConfig)
		}
		if kind == "chatgpt" && profile.APIKeyPath != nil && strings.TrimSpace(*profile.APIKeyPath) != "" {
			return fmt.Errorf("parse config %s: providers.%s.api_key_path is unsupported (use OAuth): %w", path, name, errFatalProviderConfig)
		}
		if err := validateProfileCredentials(path, name, profile); err != nil {
			return err
		}
		if profile.Model != nil && !utf8.ValidString(*profile.Model) {
			return fmt.Errorf("parse config %s: providers.%s.model contains invalid UTF-8", path, name)
		}
		if profile.Thinking != nil && !utf8.ValidString(*profile.Thinking) {
			return fmt.Errorf("parse config %s: providers.%s.thinking contains invalid UTF-8", path, name)
		}
	}
	if cfg.Provider == "chatgpt" && cfg.APIKey != "" {
		return fmt.Errorf("parse config %s: chatgpt api_key is unsupported (use OAuth): %w", path, errFatalProviderConfig)
	}
	if transport := strings.ToLower(strings.TrimSpace(cfg.ChatGPT.Transport)); transport != "" && transport != "websocket" && transport != "http" {
		return fmt.Errorf("parse config %s: chatgpt.transport must be \"websocket\" or \"http\"", path)
	}
	if err := redaction.Validate(cfg.Redaction); err != nil {
		return fmt.Errorf("parse config %s: %w", path, err)
	}
	if !utf8.ValidString(cfg.AutoReviewProvider) || !utf8.ValidString(cfg.AutoReviewModel) {
		return fmt.Errorf("parse config %s: autoreview_provider/autoreview_model contains invalid UTF-8", path)
	}
	if cfg.AutoReviewRuns != nil && (*cfg.AutoReviewRuns < 1 || *cfg.AutoReviewRuns > MaxAutoReviewRuns) {
		return fmt.Errorf("parse config %s: autoreview_runs must be between 1 and %d", path, MaxAutoReviewRuns)
	}
	if cfg.ContextWindow != nil && *cfg.ContextWindow < 0 {
		return fmt.Errorf("parse config %s: context_window must be non-negative", path)
	}
	if cfg.AutoCompactThreshold != nil && (*cfg.AutoCompactThreshold < 1 || *cfg.AutoCompactThreshold > 99) {
		return fmt.Errorf("parse config %s: auto_compact_threshold must be between 1 and 99", path)
	}
	if cfg.Parallel != nil && *cfg.Parallel <= 0 {
		return fmt.Errorf("parse config %s: parallel must be greater than zero", path)
	}
	if cfg.MaxSteps != nil && *cfg.MaxSteps <= 0 {
		return fmt.Errorf("parse config %s: max_steps must be greater than zero", path)
	}
	if cfg.AgentTimeout != nil {
		duration, err := time.ParseDuration(*cfg.AgentTimeout)
		if err != nil || duration <= 0 {
			return fmt.Errorf("parse config %s: agent_timeout must be a positive duration, such as \"5m\"", path)
		}
	}
	if cfg.StatuslineHidden != nil {
		for _, segment := range cfg.StatuslineHidden {
			if !validStatuslineSegment(segment) {
				return fmt.Errorf("parse config %s: statusline_hidden contains unknown segment %q (want one of remote, mode, model, think, ws, ctx, step, tok)", path, segment)
			}
		}
	}
	if cfg.Theme != "" && !theme.ValidID(cfg.Theme) {
		var ids []string
		for _, palette := range theme.All() {
			ids = append(ids, palette.ID)
		}
		return fmt.Errorf("parse config %s: theme must be one of %s", path, strings.Join(ids, ", "))
	}
	if err := validateProviderModels(path, cfg.ProviderModels, cfg.ProviderThinking); err != nil {
		return err
	}
	if err := validateSkillSelection(path, cfg.Skills); err != nil {
		return err
	}
	return nil
}

// validStatuslineSegment reports whether a statusline_hidden entry names a
// known status bar segment. Matching is case-insensitive; surrounding spaces
// are ignored so TOML lists stay forgiving.
func validStatuslineSegment(segment string) bool {
	switch strings.ToLower(strings.TrimSpace(segment)) {
	case "remote", "mode", "model", "think", "ws", "ctx", "step", "tok":
		return true
	}
	return false
}

func validateSkillSelection(path string, skills Skills) error {
	if err := validateSkillSelectionLists(path, "skills", skills.Selected, skills.SelectedAlways); err != nil {
		return err
	}
	if len(skills.Workspaces) == 0 {
		return nil
	}
	keys := make([]string, 0, len(skills.Workspaces))
	for workspace := range skills.Workspaces {
		keys = append(keys, workspace)
	}
	sort.Strings(keys)
	for _, workspace := range keys {
		if !validWorkspacePathKey(workspace) {
			return fmt.Errorf("parse config %s: skills.workspaces contains invalid workspace path %q (want an absolute or ~/... directory path)", path, workspace)
		}
		entry := skills.Workspaces[workspace]
		prefix := fmt.Sprintf("skills.workspaces[%q]", workspace)
		if err := validateSkillSelectionLists(path, prefix, entry.Selected, entry.SelectedAlways); err != nil {
			return err
		}
	}
	return nil
}

func validateSkillSelectionLists(path, prefix string, selectedList, alwaysList []string) error {
	selected := map[string]bool{}
	for _, raw := range selectedList {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if !validSkillSelectionName(name) {
			return fmt.Errorf("parse config %s: %s.selected contains invalid skill name %q (want 1-64 lowercase letters, digits, hyphens, or underscores)", path, prefix, raw)
		}
		selected[name] = true
	}
	for _, raw := range alwaysList {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if !validSkillSelectionName(name) {
			return fmt.Errorf("parse config %s: %s.selected_always contains invalid skill name %q (want 1-64 lowercase letters, digits, hyphens, or underscores)", path, prefix, raw)
		}
		if !selected[name] {
			return fmt.Errorf("parse config %s: %s.selected_always contains %q without matching %s.selected entry", path, prefix, name, prefix)
		}
	}
	return nil
}

// merge overlays values supplied by incoming onto dst. Empty string fields are
// intentionally unset, while skill paths are additive across layers.
// Skill selection uses override semantics: a higher-priority layer with a
// non-nil list (including an explicit empty list) replaces lower layers, so a
// user can narrow or clear system-wide defaults. Every always name stays
// selected. Repeatable
// --sandbox-command-path flags override the merged configuration entirely.
func validateProviderModels(path string, models, thinking map[string]string) error {
	for name, model := range models {
		if !validProvider(name) && !settings.ValidProviderName(name) {
			return fmt.Errorf("parse config %s: unknown provider_models entry %q", path, name)
		}
		if strings.TrimSpace(model) == "" {
			return fmt.Errorf("parse config %s: provider_models.%s must not be empty", path, name)
		}
		if !utf8.ValidString(model) {
			return fmt.Errorf("parse config %s: provider_models.%s contains invalid UTF-8", path, name)
		}
	}
	for name, level := range thinking {
		if !validProvider(name) && !settings.ValidProviderName(name) {
			return fmt.Errorf("parse config %s: unknown provider_thinking entry %q", path, name)
		}
		if !utf8.ValidString(level) {
			return fmt.Errorf("parse config %s: provider_thinking.%s contains invalid UTF-8", path, name)
		}
	}
	return nil
}
