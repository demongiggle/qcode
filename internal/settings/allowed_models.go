package settings

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf8"
)

// AllowedAgentModel is one human-curated entry in the allowed sub-agent roster.
// Provider identifies a built-in provider or a configured instance.
type AllowedAgentModel struct {
	Provider string `toml:"provider" json:"provider"`
	Model    string `toml:"model" json:"model"`
	Role     string `toml:"role" json:"role"`
	// Deprecated: accepted for old TOML files. Main chooses thinking at runtime.
	ThinkingLevel string `toml:"thinking_level" json:"-"`
}

const (
	AgentRoleSmart    = "smart"
	AgentRoleBalanced = "balanced"
	AgentRoleCheap    = "cheap"
)

func ValidAgentRole(role string) bool {
	switch role {
	case AgentRoleSmart, AgentRoleBalanced, AgentRoleCheap:
		return true
	}
	return false
}

// ValidProviderName checks the shared syntax for built-in and configured names.
func ValidProviderName(name string) bool {
	if name == "custom" || len(name) == 0 || len(name) > 64 {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// NormalizeAllowedAgentModels trims and validates each row, keeps the last
// valid row for each provider/model pair, and returns the sorted roster and
// the first rejected row. A nil roster stays nil. Callers with a resolved
// provider catalog can additionally validate membership with knownProvider.
func NormalizeAllowedAgentModels(entries []AllowedAgentModel, knownProvider func(string) bool) ([]AllowedAgentModel, *AllowedAgentModel) {
	if entries == nil {
		return nil, nil
	}
	type identity struct{ provider, model string }
	byModel := make(map[identity]AllowedAgentModel, len(entries))
	var rejected *AllowedAgentModel
	for _, raw := range entries {
		provider := strings.TrimSpace(raw.Provider)
		model := strings.TrimSpace(raw.Model)
		role := strings.ToLower(strings.TrimSpace(raw.Role))
		if !ValidProviderName(provider) || model == "" || !utf8.ValidString(model) ||
			!ValidAgentRole(role) || (knownProvider != nil && !knownProvider(provider)) {
			if rejected == nil {
				rejected = &raw
			}
			continue
		}
		byModel[identity{provider, model}] = AllowedAgentModel{Provider: provider, Model: model, Role: role}
	}
	out := make([]AllowedAgentModel, 0, len(byModel))
	for _, entry := range byModel {
		out = append(out, entry)
	}
	slices.SortFunc(out, func(a, b AllowedAgentModel) int {
		if order := cmp.Compare(a.Provider, b.Provider); order != 0 {
			return order
		}
		return cmp.Compare(a.Model, b.Model)
	})
	return out, rejected
}
