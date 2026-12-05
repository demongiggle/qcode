// Package config loads qcode's optional TOML configuration file.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"qcode/internal/redaction"
)

const fileName = "config.toml"

// errFatalProviderConfig marks validation failures that must fail startup
// instead of silently skipping the file (e.g. chatgpt + api_key, which
// previously failed fast in main). Load returns these as fatal errors.
var errFatalProviderConfig = errors.New("invalid provider credentials")

// Load returns the configuration assembled from every existing configuration
// file. Candidate paths are listed from highest to lowest priority, so layers
// are applied in reverse order. paths contains every existing file inspected;
// diagnostics describe files that were skipped without preventing other
// layers from loading.
func Load() (Config, []string, []error, error) {
	executable, err := os.Executable()
	if err != nil {
		return Config{}, nil, nil, fmt.Errorf("locate executable: %w", err)
	}
	home := ""
	userConfigDir := ""
	if runtime.GOOS == "linux" {
		home, err = os.UserHomeDir()
		if err != nil {
			return Config{}, nil, nil, fmt.Errorf("locate home directory: %w", err)
		}
	} else {
		userConfigDir, err = os.UserConfigDir()
		if err != nil {
			return Config{}, nil, nil, fmt.Errorf("locate user config directory: %w", err)
		}
	}
	cfg, paths, diagnostics := load(candidatePaths(runtime.GOOS, executable, home, userConfigDir, os.Getenv("ProgramData")))
	for _, diagnostic := range diagnostics {
		var invalid *redaction.InvalidPatternError
		if errors.As(diagnostic, &invalid) {
			return Config{}, paths, diagnostics, diagnostic
		}
		if errors.Is(diagnostic, errFatalProviderConfig) {
			return Config{}, paths, diagnostics, diagnostic
		}
	}
	return cfg, paths, diagnostics, nil
}

func candidatePaths(goos, executable, home, userConfigDir, programData string) []string {
	executableDir := filepath.Dir(executable)
	paths := []string{filepath.Join(executableDir, fileName)}
	switch goos {
	case "linux":
		paths = append(paths,
			filepath.Join(home, ".local", "etc", "qcode", fileName),
			filepath.Join(string(filepath.Separator), "usr", "local", "etc", "qcode", fileName),
		)
	case "darwin":
		paths = append(paths,
			filepath.Join(userConfigDir, "qcode", fileName),
			filepath.Join(string(filepath.Separator), "Library", "Application Support", "qcode", fileName),
		)
	case "windows":
		paths = append(paths, filepath.Join(userConfigDir, "qcode", fileName))
		if programData != "" {
			paths = append(paths, filepath.Join(programData, "qcode", fileName))
		}
	default:
		paths = append(paths,
			filepath.Join(userConfigDir, "qcode", fileName),
			filepath.Join(string(filepath.Separator), "usr", "local", "etc", "qcode", fileName),
		)
	}
	paths = append(paths, filepath.Join(executableDir, "etc", fileName))
	return paths
}

func load(paths []string) (Config, []string, []error) {
	var merged Config
	var inspected []string
	var diagnostics []error
	// apiKeyPathDirs tracks the directory of the highest-priority layer that
	// set each provider's api_key_path, so relative paths resolve from the
	// file that declared them even after layers merge.
	apiKeyPathDirs := map[string]string{}
	for i := len(paths) - 1; i >= 0; i-- {
		path := paths[i]
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		inspected = append(inspected, path)
		if err != nil {
			diagnostics = append(diagnostics, fmt.Errorf("read config %s: %w", path, err))
			continue
		}

		cfg, err := decodeConfig(data, true)
		if err != nil {
			diagnostics = append(diagnostics, fmt.Errorf("parse config %s: %w", path, err))
			continue
		}
		if err := validateLayer(path, cfg); err != nil {
			diagnostics = append(diagnostics, err)
			continue
		}
		// Bind legacy fields at their original layer, before later defaults change.
		// When no provider is known yet (global), also track them as global
		// defaults so provider-less configs keep working for any --provider.
		// Scoped profiles still own their layer for migration provenance.
		var raw struct {
			BaseURL *string `toml:"base_url"`
			APIKey  *string `toml:"api_key"`
		}
		_ = toml.Unmarshal(data, &raw)
		isGlobal := cfg.Provider == "" && merged.Provider == ""
		owner := cfg.Provider
		if owner == "" {
			owner = merged.Provider
		}
		if owner == "" {
			owner = "ollama"
		}
		var legacy Config
		if raw.BaseURL != nil || raw.APIKey != nil {
			legacy.Providers = map[string]ProviderProfile{owner: {BaseURL: raw.BaseURL, APIKey: raw.APIKey}}
		}
		if err := validateLayer(path, legacy); err != nil {
			diagnostics = append(diagnostics, err)
			continue
		}
		merge(&merged, legacy)
		merge(&merged, cfg)
		for name, profile := range cfg.Providers {
			if profile.APIKeyPath != nil {
				apiKeyPathDirs[name] = filepath.Dir(path)
			}
		}
		// A legacy layer never sets api_key_path, so provenance only tracks
		// explicit profile entries above.
		if isGlobal {
			if cfg.BaseURL != "" {
				merged.globalBaseURL = cfg.BaseURL
			}
			if cfg.APIKey != "" {
				merged.globalAPIKey = cfg.APIKey
			}
		}
		if raw.BaseURL != nil || raw.APIKey != nil {
			if merged.legacyConnectionOwners == nil {
				merged.legacyConnectionOwners = make(map[string]string)
			}
			merged.legacyConnectionOwners[filepath.Clean(path)] = owner
		}
		merged.connectionsLoaded = true
	}
	if err := inheritInstances(&merged, apiKeyPathDirs); err != nil {
		diagnostics = append(diagnostics, fmt.Errorf("provider instances: %v: %w", err, errFatalProviderConfig))
		return merged, inspected, diagnostics
	}
	// Resolve merged api_key_path files last so higher-priority paths win and
	// relative entries resolve from their declaring file. Failures are
	// layer-style diagnostics (startup continues; the affected provider simply
	// has no key until fixed). `qcode config check` reports them as errors.
	// A merged profile with both inline api_key and api_key_path is ambiguous
	// and fails startup.
	for name, profile := range merged.Providers {
		hasInline := profile.APIKey != nil && *profile.APIKey != ""
		hasPath := profile.APIKeyPath != nil && strings.TrimSpace(*profile.APIKeyPath) != ""
		if hasInline && hasPath {
			diagnostics = append(diagnostics, fmt.Errorf("parse config: providers.%s has both api_key and api_key_path; remove one (prefer api_key_path): %w", name, errFatalProviderConfig))
			// Drop the ambiguous key so startup redaction never sees two sources.
			cleared := profile
			empty := ""
			cleared.APIKey = &empty
			merged.Providers[name] = cleared
			continue
		}
		if !hasPath {
			continue
		}
		key, err := resolveProfileAPIKey(profile, apiKeyPathDirs[name])
		if err != nil {
			diagnostics = append(diagnostics, fmt.Errorf("parse config: providers.%s.api_key_path: %w", name, err))
			cleared := profile
			empty := ""
			cleared.APIKey = &empty
			merged.Providers[name] = cleared
			continue
		}
		merged.Providers[name] = ProviderProfile{
			Type:       profile.Type,
			BaseURL:    profile.BaseURL,
			APIKey:     stringPointer(key),
			APIKeyPath: profile.APIKeyPath,
			Model:      profile.Model,
			Thinking:   profile.Thinking,
		}
	}
	return merged, inspected, diagnostics
}
