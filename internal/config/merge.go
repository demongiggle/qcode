package config

import (
	"strings"

	"qcode/internal/mcpclient"
	"qcode/internal/redaction"
)

func merge(dst *Config, incoming Config) {
	for name, server := range incoming.MCPServers {
		if dst.MCPServers == nil {
			dst.MCPServers = make(map[string]mcpclient.ServerConfig)
		}
		dst.MCPServers[name] = server
	}
	for name, profile := range incoming.Providers {
		if dst.Providers == nil {
			dst.Providers = make(map[string]ProviderProfile)
		}
		current := dst.Providers[name]
		if profile.Type != nil {
			value := *profile.Type
			current.Type = &value
		}
		if profile.BaseURL != nil {
			value := *profile.BaseURL
			current.BaseURL = &value
		}
		if profile.APIKey != nil {
			value := *profile.APIKey
			current.APIKey = &value
		}
		if profile.APIKeyPath != nil {
			value := *profile.APIKeyPath
			current.APIKeyPath = &value
		}
		if profile.Model != nil {
			value := *profile.Model
			current.Model = &value
		}
		if profile.Thinking != nil {
			value := *profile.Thinking
			current.Thinking = &value
		}
		dst.Providers[name] = current
	}
	for name, model := range incoming.ProviderModels {
		if dst.ProviderModels == nil {
			dst.ProviderModels = make(map[string]string)
		}
		dst.ProviderModels[name] = model
	}
	for name, thinking := range incoming.ProviderThinking {
		if dst.ProviderThinking == nil {
			dst.ProviderThinking = make(map[string]string)
		}
		if strings.TrimSpace(thinking) == "" {
			delete(dst.ProviderThinking, name)
			continue
		}
		dst.ProviderThinking[name] = thinking
	}
	mergeRedaction(&dst.Redaction, incoming.Redaction)
	if incoming.Learning.ContextBudget != nil {
		dst.Learning.ContextBudget = incoming.Learning.ContextBudget
	}
	if incoming.WebSearch.Backend != "" {
		dst.WebSearch.Backend = incoming.WebSearch.Backend
	}
	if incoming.Provider != "" {
		dst.Provider = incoming.Provider
	}
	if incoming.BaseURL != "" {
		dst.BaseURL = incoming.BaseURL
	}
	if incoming.APIKey != "" {
		dst.APIKey = incoming.APIKey
	}
	if incoming.Model != "" {
		dst.Model = incoming.Model
	}
	if incoming.Thinking != "" {
		dst.Thinking = incoming.Thinking
	}
	if incoming.ChatGPT.OAuthPath != "" {
		dst.ChatGPT.OAuthPath = incoming.ChatGPT.OAuthPath
	}
	if transport := strings.ToLower(strings.TrimSpace(incoming.ChatGPT.Transport)); transport != "" {
		dst.ChatGPT.Transport = transport
	}
	if incoming.Interactive != nil {
		dst.Interactive = incoming.Interactive
	}
	if incoming.AutoReview != nil {
		dst.AutoReview = incoming.AutoReview
	}
	if strings.TrimSpace(incoming.AutoReviewProvider) != "" {
		dst.AutoReviewProvider = strings.TrimSpace(incoming.AutoReviewProvider)
	}
	if strings.TrimSpace(incoming.AutoReviewModel) != "" {
		dst.AutoReviewModel = strings.TrimSpace(incoming.AutoReviewModel)
	}
	if incoming.AutoReviewRuns != nil {
		dst.AutoReviewRuns = incoming.AutoReviewRuns
	}
	if incoming.ContextWindow != nil {
		dst.ContextWindow = incoming.ContextWindow
	}
	if incoming.AutoCompactThreshold != nil {
		dst.AutoCompactThreshold = incoming.AutoCompactThreshold
	}
	if incoming.DisableAutoCompact != nil {
		dst.DisableAutoCompact = incoming.DisableAutoCompact
	}
	if incoming.Parallel != nil {
		dst.Parallel = incoming.Parallel
	}
	if incoming.MaxSteps != nil {
		dst.MaxSteps = incoming.MaxSteps
	}
	if incoming.AgentTimeout != nil {
		dst.AgentTimeout = incoming.AgentTimeout
	}
	if incoming.Sandbox != nil {
		dst.Sandbox = incoming.Sandbox
	}
	if incoming.SandboxCommandPaths != nil {
		dst.SandboxCommandPaths = append([]string(nil), incoming.SandboxCommandPaths...)
	}
	if incoming.DangerSkipTLSVerify != nil {
		dst.DangerSkipTLSVerify = incoming.DangerSkipTLSVerify
	}
	if incoming.StatuslineHidden != nil {
		dst.StatuslineHidden = append([]string(nil), incoming.StatuslineHidden...)
	}
	if incoming.Theme != "" {
		dst.Theme = incoming.Theme
	}
	dst.Skills.Paths = appendUniquePaths(dst.Skills.Paths, incoming.Skills.Paths)
	dst.Skills.AutoloadPaths = appendUniquePaths(dst.Skills.AutoloadPaths, incoming.Skills.AutoloadPaths)
	dst.Skills.Autoload = appendUniqueAutoload(dst.Skills.Autoload, incoming.Skills.Autoload)
	mergeSkillSelection(&dst.Skills, incoming.Skills)
	mergeAllowedAgentModels(&dst.Agents, incoming.Agents)
}

func appendUniquePaths(existing, incoming []string) []string {
	seen := make(map[string]struct{}, len(existing))
	for _, path := range existing {
		seen[path] = struct{}{}
	}
	for _, path := range incoming {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		if _, ok := seen[path]; ok {
			continue
		}
		seen[path] = struct{}{}
		existing = append(existing, path)
	}
	return existing
}

func appendUniqueAutoload(existing, incoming []AutoloadEntry) []AutoloadEntry {
	seen := make(map[string]int, len(existing))
	for i, entry := range existing {
		seen[strings.TrimSpace(entry.Path)] = i
	}
	for _, entry := range incoming {
		entry.Path = strings.TrimSpace(entry.Path)
		if entry.Path == "" {
			continue
		}
		if idx, ok := seen[entry.Path]; ok {
			// An always-load mark is sticky across layers.
			existing[idx].AlwaysLoad = existing[idx].AlwaysLoad || entry.AlwaysLoad
			continue
		}
		seen[entry.Path] = len(existing)
		existing = append(existing, entry)
	}
	return existing
}

// mergeSkillSelection overlays an incoming explicit skill selection with
// override semantics. A non-nil incoming list replaces the merged value,
// preserving an explicit empty list as "none". Missing keys inherit. Every
// always name stays selected.
func mergeSkillSelection(dst *Skills, incoming Skills) {
	if incoming.Selected != nil {
		normalized, _, ok := normalizeSkillSelection(incoming.Selected)
		if ok {
			if len(normalized) == 0 {
				dst.Selected = []string{}
			} else {
				dst.Selected = append([]string(nil), normalized...)
			}
		} else {
			// Validation rejects the layer before merge; keep the prior
			// value rather than merging invalid names.
			return
		}
	}
	if incoming.SelectedAlways != nil {
		normalized, _, ok := normalizeSkillSelection(incoming.SelectedAlways)
		if ok {
			if len(normalized) == 0 {
				dst.SelectedAlways = []string{}
			} else {
				dst.SelectedAlways = append([]string(nil), normalized...)
			}
		} else {
			return
		}
	}
	if dst.SelectedAlways == nil {
		return
	}
	if dst.Selected == nil {
		dst.Selected = append([]string(nil), dst.SelectedAlways...)
		return
	}
	selectedSet := map[string]bool{}
	for _, name := range dst.Selected {
		selectedSet[strings.TrimSpace(name)] = true
	}
	for _, name := range dst.SelectedAlways {
		if !selectedSet[name] {
			dst.Selected = append(dst.Selected, name)
			selectedSet[name] = true
		}
	}
	// Keep the selected list deterministic after sticky inclusion.
	for i := 1; i < len(dst.Selected); i++ {
		for j := i; j > 0 && dst.Selected[j] < dst.Selected[j-1]; j-- {
			dst.Selected[j], dst.Selected[j-1] = dst.Selected[j-1], dst.Selected[j]
		}
	}
}

func mergeRedaction(dst *redaction.Config, src redaction.Config) {
	for _, pair := range []struct {
		dst **bool
		src *bool
	}{{&dst.Terminal, src.Terminal}, {&dst.Persistence, src.Persistence}, {&dst.Exports, src.Exports}, {&dst.JSONEvents, src.JSONEvents}, {&dst.Remote, src.Remote}} {
		if pair.src != nil {
			*pair.dst = pair.src
		}
	}
	for _, pair := range []struct {
		dst *[]string
		src []string
	}{{&dst.CustomPatterns, src.CustomPatterns}, {&dst.SensitivePaths, src.SensitivePaths}, {&dst.SensitiveFields, src.SensitiveFields}} {
		if pair.src != nil {
			*pair.dst = append([]string{}, pair.src...)
		}
	}
}
