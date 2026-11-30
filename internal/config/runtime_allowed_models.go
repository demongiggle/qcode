package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

func (w *RuntimePreferenceWriter) persistAllowedModels(entries []AllowedAgentModel) error {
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
	updated, changed, err := patchAllowedAgentModels(data, entries)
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

// patchAllowedAgentModels rewrites the [[agents.allow_models]] roster while
// preserving comments and unrelated tables. It removes all existing
// [[agents.allow_models]] blocks and any inline allow_models key under
// [agents], then appends the normalized roster. Empty entries clears the
// roster with an explicit empty list.
func patchAllowedAgentModels(data []byte, entries []AllowedAgentModel) ([]byte, bool, error) {
	// Validate TOML syntax first so we never corrupt a broken file.
	if len(data) != 0 {
		var document map[string]any
		if err := toml.Unmarshal(data, &document); err != nil {
			return nil, false, err
		}
	}
	stripped := stripAllowedAgentModels(data)
	if len(entries) == 0 {
		value := "[]"
		updated, _, err := patchProviderMemoryTable(stripped, "agents", "allow_models", &value)
		return updated, !bytes.Equal(updated, data), err
	}
	var buf bytes.Buffer
	buf.Write(stripped)
	newline := detectedNewline(stripped)
	if len(stripped) > 0 && !endsInNewline(stripped) {
		buf.WriteString(newline)
	}
	if len(bytes.TrimSpace(stripped)) > 0 {
		// Separate from previous content for readability.
		if !endsWithBlankLine(stripped) {
			buf.WriteString(newline)
		}
	}
	for _, entry := range entries {
		buf.WriteString("[[agents.allow_models]]")
		buf.WriteString(newline)
		buf.WriteString("provider = ")
		buf.WriteString(tomlString(entry.Provider))
		buf.WriteString(newline)
		buf.WriteString("model = ")
		buf.WriteString(tomlString(entry.Model))
		buf.WriteString(newline)
		buf.WriteString("role = ")
		buf.WriteString(tomlString(entry.Role))
		buf.WriteString(newline)
	}
	return buf.Bytes(), true, nil
}

func stripAllowedAgentModels(data []byte) []byte {
	if len(data) == 0 {
		return nil
	}
	lines := bytes.SplitAfter(data, []byte("\n"))
	// bytes.SplitAfter keeps trailing empty without newline; handle final line.
	var out bytes.Buffer
	inArrayTable := false
	inAgentsTable := false
	for _, lineBytes := range lines {
		trimmed := strings.TrimSpace(string(lineBytes))
		// Detect table headers ignoring trailing comments for state tracking.
		header := trimmed
		if idx := strings.Index(header, "#"); idx >= 0 {
			header = strings.TrimSpace(header[:idx])
		}
		lower := strings.ToLower(header)
		isArrayAgentsAllow := lower == "[[agents.allow_models]]"
		isAnyTable := strings.HasPrefix(header, "[") && strings.HasSuffix(header, "]")
		if isArrayAgentsAllow {
			inArrayTable = true
			inAgentsTable = false
			continue
		}
		if isAnyTable {
			// Leaving array table on any new table header.
			inArrayTable = false
			// Track [agents] for inline allow_models = ... cleanup.
			if lower == "[agents]" {
				inAgentsTable = true
			} else {
				inAgentsTable = false
			}
			out.Write(lineBytes)
			continue
		}
		if inArrayTable {
			// Skip everything until next table header.
			continue
		}
		if inAgentsTable {
			// Remove inline allow_models key if user hand-wrote it.
			noComment := trimmed
			if idx := strings.Index(noComment, "#"); idx >= 0 {
				noComment = strings.TrimSpace(noComment[:idx])
			}
			// Match allow_models = ... with optional quotes.
			trimmedNoComment := strings.TrimSpace(noComment)
			if strings.HasPrefix(trimmedNoComment, "allow_models") {
				rest := strings.TrimSpace(strings.TrimPrefix(trimmedNoComment, "allow_models"))
				if strings.HasPrefix(rest, "=") {
					continue
				}
			}
		}
		out.Write(lineBytes)
	}
	// Trim trailing blank lines to a single newline for clean appends, but
	// preserve empty file as nil.
	result := out.Bytes()
	if len(bytes.TrimSpace(result)) == 0 {
		return nil
	}
	return result
}

func endsWithBlankLine(data []byte) bool {
	trimmed := bytes.TrimRight(data, "\r\n")
	if len(trimmed) == len(data) {
		return false
	}
	// ends with newline; check if line before is blank.
	rest := bytes.TrimRight(trimmed, "\r\n")
	if len(rest) == len(trimmed) {
		return false
	}
	lastLine := trimmed[len(rest):]
	// lastLine includes newline chars; blank line means only whitespace.
	return len(bytes.TrimSpace(lastLine)) == 0 || bytes.HasSuffix(data, []byte("\n\n"))
}
