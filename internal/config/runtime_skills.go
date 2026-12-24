package config

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

func normalizeSelectedSkillsPreference(selected, always []string) ([]string, []string, error) {
	for _, raw := range append(append([]string(nil), selected...), always...) {
		if !utf8.ValidString(raw) {
			return nil, nil, errors.New("skill selection contains invalid UTF-8")
		}
	}
	normalizedSelected, invalid, ok := normalizeSkillSelection(selected)
	if !ok {
		return nil, nil, fmt.Errorf("invalid skill name %q (want 1-64 lowercase letters, digits, hyphens, or underscores)", invalid)
	}
	normalizedAlways, invalid, ok := normalizeSkillSelection(always)
	if !ok {
		return nil, nil, fmt.Errorf("invalid skill name %q (want 1-64 lowercase letters, digits, hyphens, or underscores)", invalid)
	}
	// Every always name stays selected for a valid [skills] document.
	selectedSet := map[string]bool{}
	for _, name := range normalizedSelected {
		selectedSet[name] = true
	}
	for _, name := range normalizedAlways {
		if !selectedSet[name] {
			normalizedSelected = append(normalizedSelected, name)
			selectedSet[name] = true
		}
	}
	for i := 1; i < len(normalizedSelected); i++ {
		for j := i; j > 0 && normalizedSelected[j] < normalizedSelected[j-1]; j-- {
			normalizedSelected[j], normalizedSelected[j-1] = normalizedSelected[j-1], normalizedSelected[j]
		}
	}
	return normalizedSelected, normalizedAlways, nil
}

func encodeSkillSelectionList(names []string) string {
	if len(names) == 0 {
		return "[]"
	}
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, tomlString(name))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func (w *RuntimePreferenceWriter) persistSkills(selected, always []string) error {
	return w.updateConfig(func(data []byte) ([]byte, error) {
		updated, _, err := patchSkillsSelection(data, encodeSkillSelectionList(selected), encodeSkillSelectionList(always))
		return updated, err
	})
}

func (w *RuntimePreferenceWriter) persistWorkspaceSkills(workspace string, selected, always, localSelected, localAlways []string, createIfMissing bool) error {
	return w.updateConfig(func(data []byte) ([]byte, error) {
		updated, _, err := patchSkillsSelection(data, encodeSkillSelectionList(selected), encodeSkillSelectionList(always))
		if err != nil {
			return nil, err
		}
		updated, _, err = patchWorkspaceSkillsSelection(updated, workspace, encodeSkillSelectionList(localSelected), encodeSkillSelectionList(localAlways), createIfMissing)
		return updated, err
	})
}

func patchSkillsSelection(data []byte, selectedValue, alwaysValue string) ([]byte, bool, error) {
	if len(data) == 0 {
		newline := "\n"
		var output bytes.Buffer
		output.WriteString("[skills]")
		output.WriteString(newline)
		output.WriteString("selected = ")
		output.WriteString(selectedValue)
		output.WriteString(newline)
		output.WriteString("selected_always = ")
		output.WriteString(alwaysValue)
		output.WriteString(newline)
		return output.Bytes(), true, nil
	}
	var document map[string]any
	if err := toml.Unmarshal(data, &document); err != nil {
		return nil, false, err
	}
	entries, hasSkills, skillsEnd, err := skillsConfigEntries(data)
	if err != nil {
		return nil, false, err
	}
	desired := map[string]string{
		"selected":        selectedValue,
		"selected_always": alwaysValue,
	}
	var edits []runtimeConfigEdit
	var missing []string
	for _, key := range []string{"selected", "selected_always"} {
		want := desired[key]
		entry, found := entries[key]
		if found {
			if bytes.Equal(data[entry.valueStart:entry.valueEnd], []byte(want)) {
				continue
			}
			edits = append(edits, runtimeConfigEdit{
				start:       entry.valueStart,
				end:         entry.valueEnd,
				replacement: []byte(want),
			})
			continue
		}
		missing = append(missing, key)
	}
	if len(missing) != 0 {
		newline := detectedNewline(data)
		var inserted bytes.Buffer
		if !hasSkills {
			if len(data) > 0 && !endsInNewline(data) {
				inserted.WriteString(newline)
			}
			if len(bytes.TrimSpace(data)) > 0 {
				inserted.WriteString(newline)
			}
			inserted.WriteString("[skills]")
			inserted.WriteString(newline)
			for _, key := range []string{"selected", "selected_always"} {
				inserted.WriteString(key)
				inserted.WriteString(" = ")
				inserted.WriteString(desired[key])
				inserted.WriteString(newline)
			}
			edits = append(edits, runtimeConfigEdit{start: len(data), end: len(data), replacement: inserted.Bytes()})
		} else {
			insertAt := skillsEnd
			if insertAt < 0 {
				insertAt = len(data)
			}
			for _, key := range missing {
				inserted.WriteString(key)
				inserted.WriteString(" = ")
				inserted.WriteString(desired[key])
				inserted.WriteString(newline)
			}
			// Ensure the inserted block starts on its own line.
			if insertAt > 0 && insertAt < len(data) && data[insertAt-1] != '\n' && data[insertAt-1] != '\r' {
				prefix := []byte(newline)
				prefix = append(prefix, inserted.Bytes()...)
				inserted.Reset()
				inserted.Write(prefix)
			}
			edits = append(edits, runtimeConfigEdit{start: insertAt, end: insertAt, replacement: inserted.Bytes()})
		}
	}
	if len(edits) == 0 {
		return append([]byte(nil), data...), false, nil
	}
	return applyRuntimeConfigEdits(data, edits), true, nil
}

func skillsConfigEntries(data []byte) (map[string]runtimeConfigEntry, bool, int, error) {
	parser := unstable.Parser{}
	parser.Reset(data)
	entries := make(map[string]runtimeConfigEntry)
	hasSkills := false
	inSkills := false
	inRoot := true
	skillsEnd := -1
	for parser.NextExpression() {
		expression := parser.Expression()
		switch expression.Kind {
		case unstable.Table, unstable.ArrayTable:
			path := expressionKeyPath(expression)
			if expression.Kind == unstable.Table && len(path) == 1 && path[0] == "skills" {
				hasSkills = true
				inSkills = true
				inRoot = false
				continue
			}
			if hasSkills && skillsEnd < 0 && (inSkills || inRoot) {
				if offset := expressionTableOffset(data, expression); offset >= 0 {
					skillsEnd = lineStart(data, offset)
				}
			}
			inSkills = false
			inRoot = false
		case unstable.KeyValue:
			path := expressionKeyPath(expression)
			var name string
			var isSkillsKey bool
			if inSkills && len(path) == 1 && (path[0] == "selected" || path[0] == "selected_always") {
				name = path[0]
				isSkillsKey = true
			} else if inRoot && len(path) == 2 && path[0] == "skills" && (path[1] == "selected" || path[1] == "selected_always") {
				name = path[1]
				isSkillsKey = true
			}
			if !isSkillsKey {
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
	return entries, hasSkills, skillsEnd, nil
}

func patchWorkspaceSkillsSelection(data []byte, workspace, selectedValue, alwaysValue string, createIfMissing bool) ([]byte, bool, error) {
	if len(data) == 0 {
		if !createIfMissing {
			return data, false, nil
		}
		newline := "\n"
		var output bytes.Buffer
		output.WriteString("[skills.workspaces." + tomlString(workspace) + "]")
		output.WriteString(newline)
		output.WriteString("selected = ")
		output.WriteString(selectedValue)
		output.WriteString(newline)
		output.WriteString("selected_always = ")
		output.WriteString(alwaysValue)
		output.WriteString(newline)
		return output.Bytes(), true, nil
	}
	var document map[string]any
	if err := toml.Unmarshal(data, &document); err != nil {
		return nil, false, err
	}
	loc, err := workspaceSkillsConfigEntries(data, workspace)
	if err != nil {
		return nil, false, err
	}
	if !loc.hasTable && len(loc.entries) == 0 {
		if !createIfMissing {
			return append([]byte(nil), data...), false, nil
		}
		newline := detectedNewline(data)
		var inserted bytes.Buffer
		if len(bytes.TrimSpace(data)) > 0 {
			if !endsInNewline(data) {
				inserted.WriteString(newline)
			}
			if !endsWithBlankLine(data) {
				inserted.WriteString(newline)
			}
		}
		inserted.WriteString("[skills.workspaces." + tomlString(workspace) + "]")
		inserted.WriteString(newline)
		inserted.WriteString("selected = ")
		inserted.WriteString(selectedValue)
		inserted.WriteString(newline)
		inserted.WriteString("selected_always = ")
		inserted.WriteString(alwaysValue)
		inserted.WriteString(newline)
		return applyRuntimeConfigEdits(data, []runtimeConfigEdit{{start: len(data), end: len(data), replacement: inserted.Bytes()}}), true, nil
	}

	desired := map[string]string{
		"selected":        selectedValue,
		"selected_always": alwaysValue,
	}
	var edits []runtimeConfigEdit
	var missing []string
	for _, key := range []string{"selected", "selected_always"} {
		want := desired[key]
		entry, found := loc.entries[key]
		if found {
			if bytes.Equal(data[entry.valueStart:entry.valueEnd], []byte(want)) {
				continue
			}
			edits = append(edits, runtimeConfigEdit{
				start:       entry.valueStart,
				end:         entry.valueEnd,
				replacement: []byte(want),
			})
			continue
		}
		missing = append(missing, key)
	}
	if len(missing) != 0 {
		newline := detectedNewline(data)
		var inserted bytes.Buffer
		insertAt := loc.tableInsertAt
		prefix := ""
		if !loc.hasTable {
			insertAt = loc.dottedInsertAt
			prefix = loc.dottedPrefix
		}
		if insertAt < 0 {
			insertAt = len(data)
		}
		for _, key := range missing {
			inserted.WriteString(prefix)
			inserted.WriteString(key)
			inserted.WriteString(" = ")
			inserted.WriteString(desired[key])
			inserted.WriteString(newline)
		}
		if insertAt > 0 && data[insertAt-1] != '\n' && data[insertAt-1] != '\r' {
			prefixed := []byte(newline)
			prefixed = append(prefixed, inserted.Bytes()...)
			inserted.Reset()
			inserted.Write(prefixed)
		}
		edits = append(edits, runtimeConfigEdit{start: insertAt, end: insertAt, replacement: inserted.Bytes()})
	}
	if len(edits) == 0 {
		return append([]byte(nil), data...), false, nil
	}
	return applyRuntimeConfigEdits(data, edits), true, nil
}

type workspaceSkillsLocation struct {
	entries        map[string]runtimeConfigEntry
	hasTable       bool
	tableInsertAt  int
	dottedPrefix   string
	dottedInsertAt int
}

func workspaceSkillsConfigEntries(data []byte, workspace string) (workspaceSkillsLocation, error) {
	parser := unstable.Parser{}
	parser.Reset(data)
	loc := workspaceSkillsLocation{
		entries:        make(map[string]runtimeConfigEntry),
		tableInsertAt:  -1,
		dottedInsertAt: -1,
	}
	var table []string
	inTargetTable := false
	for parser.NextExpression() {
		expression := parser.Expression()
		switch expression.Kind {
		case unstable.Table, unstable.ArrayTable:
			path := expressionKeyPath(expression)
			table = path
			if expression.Kind == unstable.Table && len(path) == 3 && path[0] == "skills" && path[1] == "workspaces" && sameWorkspacePath(path[2], workspace) {
				if !loc.hasTable {
					loc.hasTable = true
					if offset := expressionTableOffset(data, expression); offset >= 0 {
						loc.tableInsertAt = lineEnd(data, offset)
					}
				}
				inTargetTable = true
				continue
			}
			inTargetTable = false
		case unstable.KeyValue:
			keyPath := expressionKeyPath(expression)
			full := make([]string, 0, len(table)+len(keyPath))
			full = append(full, table...)
			full = append(full, keyPath...)
			if len(full) != 4 || full[0] != "skills" || full[1] != "workspaces" || !sameWorkspacePath(full[2], workspace) {
				continue
			}
			name := full[3]
			if name != "selected" && name != "selected_always" {
				continue
			}
			exprStart := int(expression.Raw.Offset)
			exprEnd := exprStart + int(expression.Raw.Length)
			if exprStart < 0 || exprEnd > len(data) || exprStart >= exprEnd {
				continue
			}
			if inTargetTable {
				loc.tableInsertAt = lineEnd(data, exprEnd)
			} else if !loc.hasTable {
				loc.dottedInsertAt = lineEnd(data, exprEnd)
				if loc.dottedPrefix == "" {
					switch len(table) {
					case 0:
						loc.dottedPrefix = "skills.workspaces." + tomlString(full[2]) + "."
					case 1:
						loc.dottedPrefix = "workspaces." + tomlString(full[2]) + "."
					case 2:
						loc.dottedPrefix = tomlString(full[2]) + "."
					}
				}
			}
			if _, exists := loc.entries[name]; exists {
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
			loc.entries[name] = runtimeConfigEntry{
				keyValueStart: exprStart,
				keyValueEnd:   exprEnd,
				valueStart:    valueStart,
				valueEnd:      exprEnd,
			}
		}
	}
	if err := parser.Error(); err != nil {
		return workspaceSkillsLocation{}, err
	}
	return loc, nil
}
