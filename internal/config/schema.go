package config

import (
	"strings"

	"qcode/internal/mcpclient"
	"qcode/internal/redaction"
)

// WebSearch selects the search backend at startup.
type WebSearch struct {
	Backend string `toml:"backend"`
}

type Learning struct {
	ContextBudget *int `toml:"context_budget"`
}

// Skills configures additional directories containing skill folders. Each
// directory should contain <name>/SKILL.md entries.
//
// AutoloadPaths is the legacy lazy-only form: every valid skill in those
// directories is selected at startup but stays lazy (catalog only).
// Autoload is the new representation: each entry marks a directory as
// lazy or always-load (full text eagerly injected). Both forms are
// additive across configuration layers.
//
// Selected is the persisted explicit /skill selection: skill names that
// start selected (lazy catalog only). SelectedAlways is the persisted
// always-load subset whose full SKILL.md is eagerly injected. Both use
// override semantics across layers: a higher-priority layer with a
// non-nil list (including an explicit empty list) replaces lower layers,
// so a user can narrow or clear system-wide defaults. An empty list is an
// explicit none; a missing key inherits. Every always name is also
// treated as selected.
type Skills struct {
	Paths          []string        `toml:"paths"`
	AutoloadPaths  []string        `toml:"autoload_paths"`
	Autoload       []AutoloadEntry `toml:"autoload"`
	Selected       []string        `toml:"selected"`
	SelectedAlways []string        `toml:"selected_always"`
}

// AutoloadEntry marks one autoload directory with its load mode.
type AutoloadEntry struct {
	Path       string `toml:"path"`
	AlwaysLoad bool   `toml:"always_load"`
}

// AutoloadPathsByMode splits the merged autoload configuration into lazy
// directories and always-load directories. Legacy autoload_paths entries
// are always lazy. Entries are trimmed, deduped, and order-stable.
func (s Skills) AutoloadPathsByMode() (lazy []string, always []string) {
	seenLazy := map[string]bool{}
	seenAlways := map[string]bool{}
	add := func(dst *[]string, seen map[string]bool, path string) {
		path = strings.TrimSpace(path)
		if path == "" {
			return
		}
		if seen[path] {
			return
		}
		seen[path] = true
		*dst = append(*dst, path)
	}
	for _, path := range s.AutoloadPaths {
		add(&lazy, seenLazy, path)
	}
	for _, entry := range s.Autoload {
		if strings.TrimSpace(entry.Path) == "" {
			continue
		}
		if entry.AlwaysLoad {
			add(&always, seenAlways, entry.Path)
		} else {
			add(&lazy, seenLazy, entry.Path)
		}
	}
	return lazy, always
}

// AllAutoloadPaths returns every autoload directory (lazy + always) in
// discovery order: legacy lazy paths first, then the new table entries.
func (s Skills) AllAutoloadPaths() []string {
	lazy, always := s.AutoloadPathsByMode()
	return append(append([]string(nil), lazy...), always...)
}

// validSkillSelectionName reports whether a persisted skill selection name
// matches the skill directory shape [a-z0-9-_]{1,64}. It mirrors skills
// discovery without importing that package.
func validSkillSelectionName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// normalizeSkillSelection trims, drops blanks, dedupes, and sorts skill
// names. It returns the normalized list and the first invalid name, if any.
func normalizeSkillSelection(names []string) ([]string, string, bool) {
	seen := map[string]bool{}
	var out []string
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if !validSkillSelectionName(name) {
			return nil, raw, false
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	// Deterministic order for config comparisons and persistence.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out, "", true
}

// NormalizedSelection returns the merged explicit selection with always
// names included in the selected set. Names are trimmed, deduped, and
// sorted; invalid names are dropped for startup tolerance.
func (s Skills) NormalizedSelection() (selected []string, always []string) {
	seenSelected := map[string]bool{}
	for _, raw := range s.Selected {
		name := strings.TrimSpace(raw)
		if name == "" || !validSkillSelectionName(name) {
			continue
		}
		if !seenSelected[name] {
			seenSelected[name] = true
			selected = append(selected, name)
		}
	}
	seenAlways := map[string]bool{}
	for _, raw := range s.SelectedAlways {
		name := strings.TrimSpace(raw)
		if name == "" || !validSkillSelectionName(name) {
			continue
		}
		if !seenAlways[name] {
			seenAlways[name] = true
			always = append(always, name)
		}
		if !seenSelected[name] {
			seenSelected[name] = true
			selected = append(selected, name)
		}
	}
	// Sort for deterministic startup and comparisons.
	for i := 1; i < len(selected); i++ {
		for j := i; j > 0 && selected[j] < selected[j-1]; j-- {
			selected[j], selected[j-1] = selected[j-1], selected[j]
		}
	}
	for i := 1; i < len(always); i++ {
		for j := i; j > 0 && always[j] < always[j-1]; j-- {
			always[j], always[j-1] = always[j-1], always[j]
		}
	}
	return selected, always
}

// Config contains settings that may be supplied by a qcode config file.
// ChatGPT holds the ChatGPT subscription (OAuth) settings. OAuthPath points
// at the JSON file written by ChatGPT sign-in in `qcode setup`. Empty means the default
// ~/.config/qcode/chatgpt-oauth.json. It never holds a secret itself.
// Transport selects "websocket" (default on the official SIWC endpoint, with
// bounded HTTP/SSE fallback) or "http" (HTTP/SSE only).
type ChatGPT struct {
	OAuthPath string `toml:"oauth_path"`
	Transport string `toml:"transport"`
}

// ProviderProfile overrides connection fields independently. A nil field inherits;
// a pointer to an empty string explicitly clears a lower-priority value.
//
// APIKeyPath points at a file holding the provider API key (0600 or 0400,
// owner-only, no symlink). It is the preferred replacement for inline APIKey.
// Model and Thinking are the per-provider counterparts of the deprecated root
// model/thinking and provider_models/provider_thinking memory tables.
type ProviderProfile struct {
	// Type identifies the built-in protocol used by a named instance.
	Type       *string `toml:"type"`
	BaseURL    *string `toml:"base_url"`
	APIKey     *string `toml:"api_key"`
	APIKeyPath *string `toml:"api_key_path"`
	Model      *string `toml:"model"`
	Thinking   *string `toml:"thinking"`
}

// Autoreview run limits. A run is one reviewer pass; the chain starts with the
// first review and each reviewer callback can start another pass until the
// configured limit stops the loop.
const (
	DefaultAutoReviewRuns = 3
	MaxAutoReviewRuns     = 10
)

type Config struct {
	MCPServers             map[string]mcpclient.ServerConfig `toml:"mcp_servers"`
	Providers              map[string]ProviderProfile        `toml:"providers"`
	connectionsLoaded      bool
	legacyConnectionOwners map[string]string
	globalBaseURL          string
	globalAPIKey           string

	Redaction            redaction.Config  `toml:"redaction"`
	Learning             Learning          `toml:"learning"`
	Skills               Skills            `toml:"skills"`
	WebSearch            WebSearch         `toml:"web_search"`
	Provider             string            `toml:"provider"`
	BaseURL              string            `toml:"base_url"`
	APIKey               string            `toml:"api_key"`
	Model                string            `toml:"model"`
	Thinking             string            `toml:"thinking"`
	ProviderModels       map[string]string `toml:"provider_models"`
	ProviderThinking     map[string]string `toml:"provider_thinking"`
	ChatGPT              ChatGPT           `toml:"chatgpt"`
	Agents               Agents            `toml:"agents"`
	Interactive          *bool             `toml:"interactive"`
	AutoReview           *bool             `toml:"autoreview"`
	AutoReviewProvider   string            `toml:"autoreview_provider"`
	AutoReviewModel      string            `toml:"autoreview_model"`
	AutoReviewRuns       *int              `toml:"autoreview_runs"`
	ContextWindow        *int              `toml:"context_window"`
	AutoCompactThreshold *int              `toml:"auto_compact_threshold"`
	DisableAutoCompact   *bool             `toml:"disable_auto_compact"`
	Parallel             *int              `toml:"parallel"`
	MaxSteps             *int              `toml:"max_steps"`
	AgentTimeout         *string           `toml:"agent_timeout"`
	Sandbox              *bool             `toml:"sandbox"`
	SandboxCommandPaths  []string          `toml:"sandbox_command_paths"`
	DangerSkipTLSVerify  *bool             `toml:"danger_skip_tls_verify"`
	StatuslineHidden     []string          `toml:"statusline_hidden"`
	Theme                string            `toml:"theme"`
}
