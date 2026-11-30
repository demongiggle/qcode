package config

import (
	"bytes"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

// persistWithProviderMemory is retained for compatibility; it now forwards to
// the profile-based writer so legacy callers never reintroduce deprecated
// root model/thinking or provider_models/provider_thinking entries.
func (w *RuntimePreferenceWriter) persistWithProviderMemory(changes map[string]*string, provider string, modelLiteral, thinkingLiteral *string) error {
	rootChanges := map[string]*string{}
	if value, ok := changes["provider"]; ok {
		rootChanges["provider"] = value
	}
	return w.persistWithProviderProfile(rootChanges, provider, modelLiteral, thinkingLiteral)
}

// patchProviderMemoryTable upserts or removes a single provider entry in a
// [provider_models] or [provider_thinking] table while preserving comments.
// A nil literal removes the entry; otherwise the TOML value replaces it.
func patchProviderMemoryTable(data []byte, table, key string, literal *string) ([]byte, bool, error) {
	if len(data) == 0 {
		if literal == nil {
			return data, false, nil
		}
		newline := "\n"
		var output bytes.Buffer
		output.WriteString("[" + table + "]")
		output.WriteString(newline)
		output.WriteString(providerMemoryKey(key))
		output.WriteString(" = ")
		output.WriteString(*literal)
		output.WriteString(newline)
		return output.Bytes(), true, nil
	}
	var document map[string]any
	if err := toml.Unmarshal(data, &document); err != nil {
		return nil, false, err
	}
	entries, hasTable, tableEnd, err := providerMemoryEntries(data, table)
	if err != nil {
		return nil, false, err
	}
	if entry, found := entries[key]; found {
		if literal == nil {
			removeStart, removeEnd := lineStart(data, entry.keyValueStart), lineEnd(data, entry.keyValueEnd)
			return applyRuntimeConfigEdits(data, []runtimeConfigEdit{{start: removeStart, end: removeEnd}}), true, nil
		}
		if bytes.Equal(data[entry.valueStart:entry.valueEnd], []byte(*literal)) {
			return append([]byte(nil), data...), false, nil
		}
		return applyRuntimeConfigEdits(data, []runtimeConfigEdit{{start: entry.valueStart, end: entry.valueEnd, replacement: []byte(*literal)}}), true, nil
	}
	if literal == nil {
		return append([]byte(nil), data...), false, nil
	}
	if !hasTable {
		newline := detectedNewline(data)
		var inserted bytes.Buffer
		if len(bytes.TrimSpace(data)) > 0 {
			if !endsInNewline(data) {
				inserted.WriteString(newline)
			}
			inserted.WriteString(newline)
		}
		inserted.WriteString("[" + table + "]")
		inserted.WriteString(newline)
		inserted.WriteString(providerMemoryKey(key))
		inserted.WriteString(" = ")
		inserted.WriteString(*literal)
		inserted.WriteString(newline)
		return append(data, inserted.Bytes()...), true, nil
	}
	insertAt := tableEnd
	if insertAt < 0 {
		insertAt = len(data)
	}
	newline := detectedNewline(data)
	var inserted bytes.Buffer
	inserted.WriteString(providerMemoryKey(key))
	inserted.WriteString(" = ")
	inserted.WriteString(*literal)
	inserted.WriteString(newline)
	if insertAt > 0 && data[insertAt-1] != '\n' && data[insertAt-1] != '\r' {
		prefix := []byte(newline)
		prefix = append(prefix, inserted.Bytes()...)
		inserted.Reset()
		inserted.Write(prefix)
	}
	return applyRuntimeConfigEdits(data, []runtimeConfigEdit{{start: insertAt, end: insertAt, replacement: inserted.Bytes()}}), true, nil
}

func providerMemoryKey(key string) string {
	// Provider IDs use only bare-key characters; keep the file readable.
	// Quote anything unexpected so the table stays valid TOML.
	for _, r := range key {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return tomlString(key)
		}
	}
	if key == "" {
		return tomlString(key)
	}
	return key
}

func providerMemoryEntries(data []byte, table string) (map[string]runtimeConfigEntry, bool, int, error) {
	parser := unstable.Parser{}
	parser.Reset(data)
	entries := make(map[string]runtimeConfigEntry)
	hasTable := false
	inTable := false
	inRoot := true
	tableEnd := -1
	for parser.NextExpression() {
		expression := parser.Expression()
		switch expression.Kind {
		case unstable.Table, unstable.ArrayTable:
			path := expressionKeyPath(expression)
			if expression.Kind == unstable.Table && len(path) == 1 && stripKeyQuotes(path[0]) == table {
				hasTable = true
				inTable = true
				inRoot = false
				continue
			}
			if hasTable && tableEnd < 0 && (inTable || inRoot) {
				if offset := expressionTableOffset(data, expression); offset >= 0 {
					tableEnd = lineStart(data, offset)
				}
			}
			inTable = false
			inRoot = false
		case unstable.KeyValue:
			path := expressionKeyPath(expression)
			var name string
			var isMemoryKey bool
			if inTable && len(path) == 1 {
				name = stripKeyQuotes(path[0])
				isMemoryKey = true
			} else if inRoot && len(path) == 2 && stripKeyQuotes(path[0]) == table {
				name = stripKeyQuotes(path[1])
				isMemoryKey = true
			}
			if !isMemoryKey {
				continue
			}
			if _, exists := entries[name]; exists {
				continue
			}
			exprStart := int(expression.Raw.Offset)
			exprEnd := exprStart + int(expression.Raw.Length)
			if exprStart < 0 || exprEnd > len(data) || exprStart >= exprEnd {
				continue
			}
			eq := bytes.IndexByte(data[exprStart:exprEnd], '=')
			if eq < 0 {
				continue
			}
			valueStart := exprStart + eq + 1
			for valueStart < exprEnd && (data[valueStart] == ' ' || data[valueStart] == '\t') {
				valueStart++
			}
			entries[name] = runtimeConfigEntry{
				keyValueStart: exprStart,
				keyValueEnd:   exprEnd,
				valueStart:    valueStart,
				valueEnd:      exprEnd,
			}
		}
	}
	if err := parser.Error(); err != nil {
		return nil, false, -1, err
	}
	return entries, hasTable, tableEnd, nil
}

func stripKeyQuotes(key string) string {
	if len(key) >= 2 {
		if (key[0] == '"' && key[len(key)-1] == '"') || (key[0] == '\'' && key[len(key)-1] == '\'') {
			// Best effort: quoted TOML keys decode to their inner value; the
			// parser preserves the quotes in Data for some forms.
			return key[1 : len(key)-1]
		}
	}
	return key
}
