package config

import (
	"os"
	"sort"
	"strings"
)

func validProvider(name string) bool {
	switch name {
	case "ollama", "ollama-cloud", "openai", "opencode-go", "chatgpt", "gemini":
		return true
	}
	return false
}

func ProviderEnvironmentAPIKey(name string) string {
	switch name {
	case "ollama-cloud":
		return strings.TrimSpace(os.Getenv("OLLAMA_API_KEY"))
	case "openai":
		return os.Getenv("OPENAI_API_KEY")
	case "gemini":
		if value := os.Getenv("GEMINI_API_KEY"); value != "" {
			return value
		}
		return os.Getenv("GOOGLE_API_KEY")
	default:
		return ""
	}
}

// ProviderConnection resolves a provider's merged connection. Directly constructed
// legacy Config values still use flat fields for their selected provider (or
// the caller's provider when Provider is omitted). Loaded configs use explicit
// profiles first, then global provider-less defaults, and never reassign
// scoped legacy credentials to another provider.
//
// api_key_path files are resolved during load into the profile APIKey, so the
// returned key already includes file content. Launch precedence stays in the
// caller: --api-key > QCODE_API_KEY > provider-specific environment key > config.
func (c Config) ProviderConnection(name string) (baseURL, apiKey string) {
	if !c.connectionsLoaded && (c.Provider == "" || name == c.Provider) {
		baseURL, apiKey = c.BaseURL, c.APIKey
	} else if c.connectionsLoaded {
		baseURL, apiKey = c.globalBaseURL, c.globalAPIKey
	}
	p := c.Providers[name]
	if p.BaseURL != nil {
		baseURL = *p.BaseURL
	}
	if p.APIKey != nil {
		apiKey = *p.APIKey
	}
	return
}

// Secrets returns all configured nonempty API keys, including inactive profiles,
// legacy fields, and global provider-less defaults, for startup redaction.
// Values are deduplicated and sorted.
func (c Config) Secrets() []string {
	seen := map[string]bool{}
	if c.APIKey != "" {
		seen[c.APIKey] = true
	}
	if c.globalAPIKey != "" {
		seen[c.globalAPIKey] = true
	}
	for _, p := range c.Providers {
		if p.APIKey != nil && *p.APIKey != "" {
			seen[*p.APIKey] = true
		}
	}
	values := make([]string, 0, len(seen))
	for value := range seen {
		values = append(values, value)
	}
	sort.Strings(values)
	return values
}

// SeededProviderModels returns per-provider last-used models for UI memory,
// merging deprecated provider_models/provider_thinking with explicit
// [providers.<name>] model/thinking (profiles win). Explicit empty profile
// thinking clears the remembered entry. Callers seed interactive switching
// from this so profile saves survive restarts.
func (c Config) SeededProviderModels() (models map[string]string, thinking map[string]string) {
	models = make(map[string]string, len(c.ProviderModels)+len(c.Providers))
	for k, v := range c.ProviderModels {
		if strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			continue
		}
		models[k] = v
	}
	thinking = make(map[string]string, len(c.ProviderThinking)+len(c.Providers))
	for k, v := range c.ProviderThinking {
		if strings.TrimSpace(k) == "" {
			continue
		}
		if strings.TrimSpace(v) == "" {
			continue
		}
		thinking[k] = v
	}
	for name, profile := range c.Providers {
		if profile.Model != nil && strings.TrimSpace(*profile.Model) != "" {
			models[name] = strings.TrimSpace(*profile.Model)
		}
		if profile.Thinking != nil {
			level := strings.TrimSpace(*profile.Thinking)
			if level == "" {
				delete(thinking, name)
			} else {
				thinking[name] = level
			}
		}
	}
	return models, thinking
}

// RememberedProviderModel returns the last model (and thinking level) recorded
// for a provider. The second result reports whether a model was remembered.
// An empty thinking level means the provider/model default.
func (c Config) RememberedProviderModel(provider string) (model, thinking string, ok bool) {
	if c.ProviderModels == nil {
		return "", "", false
	}
	model, ok = c.ProviderModels[provider]
	if !ok || strings.TrimSpace(model) == "" {
		return "", "", false
	}
	if c.ProviderThinking != nil {
		thinking = c.ProviderThinking[provider]
	}
	return model, thinking, true
}

// ProviderModel returns the per-provider default from
// [providers.<name>] model/thinking. It is the converged replacement for the
// deprecated root model/thinking + provider_models/provider_thinking memory:
// an explicit profile entry wins, otherwise the caller falls back to remembered
// and root values. An explicit empty string clears and reports not-ok.
func (c Config) ProviderModel(name string) (model, thinking string, ok bool) {
	p, exists := c.Providers[name]
	if !exists {
		return "", "", false
	}
	if p.Model != nil && strings.TrimSpace(*p.Model) != "" {
		model = strings.TrimSpace(*p.Model)
		ok = true
	} else {
		return "", "", false
	}
	if thinking, ok := c.ProfileThinking(name); ok {
		return model, thinking, true
	}
	if c.ProviderThinking != nil {
		// Preserve legacy memory when the profile does not set thinking.
		// The caller (applyConfig) already prefers remembered entries; this
		// keeps direct callers consistent.
		thinking = c.ProviderThinking[name]
	}
	return model, thinking, ok
}

// ProfileThinking returns the explicit [providers.<name>] thinking value.
// The second result reports whether the profile sets the key at all; an
// explicit empty string clears to the provider default and returns "", true.
func (c Config) ProfileThinking(name string) (string, bool) {
	p, exists := c.Providers[name]
	if !exists || p.Thinking == nil {
		return "", false
	}
	return strings.TrimSpace(*p.Thinking), true
}

// EffectiveModel resolves the startup model/thinking for a provider with the
// converged precedence: profile > remembered > root (when the root provider
// matches or no root provider is set). Direct Config values without load use
// the same rule via ProviderConnection-style flat fallback.
func (c Config) EffectiveModel(provider string) (model, thinking string) {
	if m, t, ok := c.ProviderModel(provider); ok {
		return m, t
	}
	if m, t, ok := c.RememberedProviderModel(provider); ok {
		return m, t
	}
	if c.Provider == "" || c.Provider == provider {
		return c.Model, c.Thinking
	}
	return "", ""
}
