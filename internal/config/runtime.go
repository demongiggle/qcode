package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"qcode/internal/theme"
)

// RuntimePreferenceWriter stores preferences changed by the interactive TUI.
// It deliberately writes only the user configuration layer; normal config
// precedence still decides whether those values are effective next startup.
type RuntimePreferenceWriter struct {
	mu             sync.Mutex
	path           string
	legacyProvider string
	providerConfig Config
}

// RuntimePreferences is kept as a descriptive alias for callers that refer
// to the persisted values rather than the implementation detail of writing
// them.
type RuntimePreferences = RuntimePreferenceWriter

// NewRuntimePreferenceWriter returns a writer for the current user's qcode
// configuration file.
func NewRuntimePreferenceWriter() (*RuntimePreferenceWriter, error) {
	path, err := currentUserConfigPath()
	if err != nil {
		return nil, err
	}
	return newRuntimePreferenceWriter(path), nil
}

// NewRuntimePreferences is an alias constructor for callers that use the
// preference-oriented name.
func NewRuntimePreferences() (*RuntimePreferenceWriter, error) {
	return NewRuntimePreferenceWriter()
}

func newRuntimePreferenceWriter(path string) *RuntimePreferenceWriter {
	return &RuntimePreferenceWriter{path: path}
}

func currentUserConfigPath() (string, error) {
	if runtime.GOOS == "linux" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("locate home directory: %w", err)
		}
		return userConfigPath(runtime.GOOS, home, ""), nil
	}
	configDir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locate user config directory: %w", err)
	}
	return userConfigPath(runtime.GOOS, "", configDir), nil
}

// userConfigPath returns the user-level configuration path used for runtime
// preferences. Keep this in sync with the user-level candidate in
// candidatePaths, while leaving system and executable-adjacent layers alone.
func userConfigPath(goos, home, userConfigDir string) string {
	switch goos {
	case "linux":
		return filepath.Join(home, ".local", "etc", "qcode", fileName)
	case "darwin", "windows":
		return filepath.Join(userConfigDir, "qcode", fileName)
	default:
		return filepath.Join(userConfigDir, "qcode", fileName)
	}
}

// PersistModel records a model selection and its optional explicit thinking
// level for the given provider in its [providers.<name>] profile. An empty
// thinking value removes the profile thinking override so lower-priority
// configuration can be inherited. Deprecated root model/thinking and
// provider_models/provider_thinking entries for this provider are removed so
// `config check` stays clean.
func (w *RuntimePreferenceWriter) PersistModel(provider, model, thinking string) error {
	if w == nil {
		return errors.New("runtime preference writer is nil")
	}
	provider, model, thinking = strings.TrimSpace(provider), strings.TrimSpace(model), strings.TrimSpace(thinking)
	if !w.hasProvider(provider) {
		return fmt.Errorf("unknown provider %q", provider)
	}
	if model == "" {
		return errors.New("model must not be empty")
	}
	if !utf8.ValidString(model) || !utf8.ValidString(thinking) {
		return errors.New("runtime preference contains invalid UTF-8")
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	return w.persistWithProviderProfile(nil, provider, stringPointer(tomlString(model)), optionalTOMLString(thinking))
}

// PersistMaxSteps records the positive model-turn limit in the user config.
func (w *RuntimePreferenceWriter) PersistMaxSteps(maxSteps int) error {
	if w == nil {
		return errors.New("runtime preference writer is nil")
	}
	if maxSteps <= 0 {
		return errors.New("max steps must be greater than zero")
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	value := strconv.Itoa(maxSteps)
	return w.persist(map[string]*string{"max_steps": &value})
}

// PersistInteractive records the default question mode for future sessions.
func (w *RuntimePreferenceWriter) PersistInteractive(enabled bool) error {
	if w == nil {
		return errors.New("runtime preference writer is nil")
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	value := strconv.FormatBool(enabled)
	return w.persist(map[string]*string{"interactive": &value})
}

// PersistAutoreview records the default autoreview toggle for future sessions.
func (w *RuntimePreferenceWriter) PersistAutoreview(enabled bool) error {
	if w == nil {
		return errors.New("runtime preference writer is nil")
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	value := strconv.FormatBool(enabled)
	return w.persist(map[string]*string{"autoreview": &value})
}

// PersistAutoreviewModel records the reviewer provider/model for future sessions.
// Empty provider and model clear the stored reviewer.
func (w *RuntimePreferenceWriter) PersistAutoreviewModel(provider, model string) error {
	if w == nil {
		return errors.New("runtime preference writer is nil")
	}
	provider = strings.TrimSpace(provider)
	model = strings.TrimSpace(model)
	if !utf8.ValidString(provider) || !utf8.ValidString(model) {
		return errors.New("autoreview model contains invalid UTF-8")
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	changes := map[string]*string{}
	if provider == "" {
		changes["autoreview_provider"] = nil
	} else {
		value := tomlString(provider)
		changes["autoreview_provider"] = &value
	}
	if model == "" {
		changes["autoreview_model"] = nil
	} else {
		value := tomlString(model)
		changes["autoreview_model"] = &value
	}
	return w.persist(changes)
}

// PersistAutoreviewRuns records the maximum number of reviewer passes for
// future sessions.
func (w *RuntimePreferenceWriter) PersistAutoreviewRuns(runs int) error {
	if w == nil {
		return errors.New("runtime preference writer is nil")
	}
	if runs < 1 || runs > MaxAutoReviewRuns {
		return fmt.Errorf("autoreview_runs must be between 1 and %d", MaxAutoReviewRuns)
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	value := strconv.Itoa(runs)
	return w.persist(map[string]*string{"autoreview_runs": &value})
}

// statuslineHiddenOrder is the canonical order used when persisting the
// statusline_hidden denylist. It follows status bar priority from highest to
// lowest so the stored list stays deterministic.
var statuslineHiddenOrder = []string{"remote", "mode", "model", "think", "ws", "ctx", "step", "tok"}

// PersistStatuslineHidden records which status bar segments stay hidden in the
// user config. An empty list removes the override so later startups show every
// segment again.
func (w *RuntimePreferenceWriter) PersistStatuslineHidden(hidden []string) error {
	if w == nil {
		return errors.New("runtime preference writer is nil")
	}
	normalized, err := normalizeStatuslineHidden(hidden)
	if err != nil {
		return err
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if len(normalized) == 0 {
		return w.persist(map[string]*string{"statusline_hidden": nil})
	}
	value := encodeStatuslineHidden(normalized)
	return w.persist(map[string]*string{"statusline_hidden": &value})
}

// PersistTheme records the selected terminal palette in the user config.
func (w *RuntimePreferenceWriter) PersistTheme(id string) error {
	if w == nil {
		return errors.New("runtime preference writer is nil")
	}
	id = strings.ToLower(strings.TrimSpace(id))
	if !theme.ValidID(id) {
		return fmt.Errorf("unknown theme %q", id)
	}
	if !utf8.ValidString(id) {
		return errors.New("theme contains invalid UTF-8")
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	value := tomlString(id)
	return w.persist(map[string]*string{"theme": &value})
}

// PersistSelectedSkills records the explicit /skill selection in the user
// config's [skills] table. Both lists are normalized (trimmed, deduped,
// sorted); every always name is also treated as selected. Empty lists are
// stored as explicit [] so a cleared selection overrides lower layers.
func (w *RuntimePreferenceWriter) PersistSelectedSkills(selected, always []string) error {
	if w == nil {
		return errors.New("runtime preference writer is nil")
	}
	normalizedSelected, normalizedAlways, err := normalizeSelectedSkillsPreference(selected, always)
	if err != nil {
		return err
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	return w.persistSkills(normalizedSelected, normalizedAlways)
}

// PersistAllowedAgentModels records the human-curated [[agents.allow_models]]
// roster in the user config. Entries are normalized (trimmed, validated,
// deduped, sorted); an empty list clears the roster to the default
// main-provider/model behavior. Thinking levels are never persisted: human input
// with thinking_level is rejected so main always decides thinking at runtime.
func (w *RuntimePreferenceWriter) PersistAllowedAgentModels(entries []AllowedAgentModel) error {
	if w == nil {
		return errors.New("runtime preference writer is nil")
	}
	for _, raw := range entries {
		if !utf8.ValidString(raw.Provider) || !utf8.ValidString(raw.Model) || !utf8.ValidString(raw.Role) {
			return errors.New("allowed agent model contains invalid UTF-8")
		}
		if strings.TrimSpace(raw.ThinkingLevel) != "" {
			return errors.New("allowed agent model must not set thinking_level; main decides thinking at runtime")
		}
	}
	normalized := normalizeAllowedAgentModels(entries, w.hasProvider)
	// Validate after normalization: normalization drops invalid rows, so any
	// drop means the caller passed a bad entry. Report it instead of silently
	// persisting a subset.
	if len(normalized) != len(entries) {
		// Find first bad entry for a helpful error. Re-check with same rules.
		seen := map[string]bool{}
		for _, raw := range entries {
			provider := strings.TrimSpace(raw.Provider)
			model := strings.TrimSpace(raw.Model)
			role := strings.TrimSpace(strings.ToLower(raw.Role))
			key := provider + "\x00" + model
			if seen[key] {
				continue
			}
			seen[key] = true
			if provider == "" || model == "" || !w.hasProvider(provider) || !validAgentRole(role) {
				return fmt.Errorf("invalid allowed agent model %q %q %q (want valid provider, non-empty model, role smart|balanced|cheap)", raw.Provider, raw.Model, raw.Role)
			}
		}
		// Dedupe caused the length difference; that's fine, persist deduped.
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.persistAllowedModels(normalized)
}

func normalizeStatuslineHidden(hidden []string) ([]string, error) {
	seen := make(map[string]bool, len(hidden))
	for _, segment := range hidden {
		clean := strings.ToLower(strings.TrimSpace(segment))
		if clean == "" {
			continue
		}
		if !utf8.ValidString(clean) {
			return nil, errors.New("statusline segment contains invalid UTF-8")
		}
		known := false
		for _, candidate := range statuslineHiddenOrder {
			if clean == candidate {
				known = true
				break
			}
		}
		if !known {
			return nil, fmt.Errorf("unknown statusline segment %q", segment)
		}
		seen[clean] = true
	}
	normalized := make([]string, 0, len(seen))
	for _, candidate := range statuslineHiddenOrder {
		if seen[candidate] {
			normalized = append(normalized, candidate)
		}
	}
	return normalized, nil
}

func encodeStatuslineHidden(hidden []string) string {
	parts := make([]string, 0, len(hidden))
	for _, segment := range hidden {
		parts = append(parts, tomlString(segment))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func (w *RuntimePreferenceWriter) persist(changes map[string]*string) error {
	if strings.TrimSpace(w.path) == "" {
		return errors.New("runtime preference path is empty")
	}
	path := filepath.Clean(w.path)
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return fmt.Errorf("create user config directory %s: %w", parent, err)
	}

	data, mode, exists, err := readRuntimeConfig(path)
	if err != nil {
		return err
	}
	original := append([]byte(nil), data...)
	if _, switching := changes["provider"]; switching {
		data, err = migrateLegacyConnection(data, w.legacyProvider)
		if err != nil {
			return fmt.Errorf("update config %s: %w", path, err)
		}
	}
	updated, changed, err := patchRuntimeConfig(data, changes)
	changed = changed || !bytes.Equal(original, data)
	if err != nil {
		return fmt.Errorf("update config %s: %w", path, err)
	}
	if !changed {
		return nil
	}
	if !exists {
		mode = 0o600
	}
	if err := writeRuntimeConfigAtomically(path, updated, mode); err != nil {
		return fmt.Errorf("write config %s: %w", path, err)
	}
	return nil
}

func readRuntimeConfig(path string) ([]byte, os.FileMode, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0o600, false, nil
	}
	if err != nil {
		return nil, 0, true, fmt.Errorf("read config %s: %w", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, 0, true, fmt.Errorf("stat config %s: %w", path, err)
	}
	return data, info.Mode().Perm(), true, nil
}

func writeRuntimeConfigAtomically(path string, data []byte, mode os.FileMode) error {
	parent := filepath.Dir(path)
	temporary, err := os.CreateTemp(parent, ".config.toml.tmp-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)

	if err := temporary.Chmod(mode.Perm()); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return err
	}
	return nil
}

func (w *RuntimePreferenceWriter) hasProvider(name string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.providerConfig.HasProvider(name)
}
