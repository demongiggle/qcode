package config

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

func stringPointer(value string) *string { return &value }

func optionalTOMLString(value string) *string {
	if value == "" {
		return nil
	}
	quoted := tomlString(value)
	return &quoted
}

type runtimeConfigEdit struct {
	start       int
	end         int
	replacement []byte
}

type runtimeConfigEntry struct {
	keyValueStart int
	keyValueEnd   int
	valueStart    int
	valueEnd      int
}

// patchRuntimeConfig validates the complete existing document first, then
// changes only the managed root-level values. The TOML AST supplies exact
// assignment ranges, which keep comments, spacing, and unrelated settings intact.
func patchRuntimeConfig(data []byte, changes map[string]*string) ([]byte, bool, error) {
	if len(data) == 0 {
		rendered := renderRuntimeKeys(changes, "\n")
		return append([]byte(nil), rendered...), len(rendered) != 0, nil
	}

	var document map[string]any
	if err := toml.Unmarshal(data, &document); err != nil {
		return nil, false, err
	}

	entries, firstTable, err := runtimeConfigEntries(data)
	if err != nil {
		return nil, false, err
	}

	var edits []runtimeConfigEdit
	missing := make(map[string]*string)
	for key, value := range changes {
		entry, found := entries[key]
		if value == nil {
			if found {
				removeStart, removeEnd := entry.keyValueStart, entry.keyValueEnd
				endOfLine := lineEnd(data, entry.keyValueEnd)
				if len(bytes.TrimSpace(data[entry.keyValueEnd:endOfLine])) == 0 {
					removeStart, removeEnd = lineStart(data, entry.keyValueStart), endOfLine
				}
				edits = append(edits, runtimeConfigEdit{
					start:       removeStart,
					end:         removeEnd,
					replacement: nil,
				})
			}
			continue
		}
		if found {
			if bytes.Equal(data[entry.valueStart:entry.valueEnd], []byte(*value)) {
				continue
			}
			edits = append(edits, runtimeConfigEdit{
				start:       entry.valueStart,
				end:         entry.valueEnd,
				replacement: []byte(*value),
			})
			continue
		}
		missing[key] = value
	}

	if len(missing) != 0 {
		insertAt := firstTable
		if insertAt < 0 {
			insertAt = len(data)
		}
		newline := detectedNewline(data)
		inserted := renderRuntimeKeys(missing, newline)
		if firstTable < 0 && len(data) > 0 && !endsInNewline(data) {
			inserted = append([]byte(newline), inserted...)
		}
		edits = append(edits, runtimeConfigEdit{start: insertAt, end: insertAt, replacement: inserted})
	}

	if len(edits) == 0 {
		return append([]byte(nil), data...), false, nil
	}
	return applyRuntimeConfigEdits(data, edits), true, nil
}

func runtimeConfigEntries(data []byte) (map[string]runtimeConfigEntry, int, error) {
	parser := unstable.Parser{}
	parser.Reset(data)
	entries := make(map[string]runtimeConfigEntry)
	firstTable := -1
	inRoot := true
	for parser.NextExpression() {
		expression := parser.Expression()
		switch expression.Kind {
		case unstable.Table, unstable.ArrayTable:
			if firstTable < 0 {
				// Table nodes do not carry a Raw range, but their keys do.
				keys := expression.Key()
				keys.Next()
				firstTable = lineStart(data, int(keys.Node().Raw.Offset))
			}
			inRoot = false
		case unstable.KeyValue:
			if !inRoot {
				continue
			}
			keyIterator := expression.Key()
			keyIterator.Next()
			key := keyIterator.Node()
			if key == nil || keyIterator.Node().Next() != nil {
				continue
			}
			name := string(key.Data)
			if name != "provider" && name != "base_url" && name != "api_key" && name != "model" && name != "thinking" && name != "parallel" && name != "max_steps" && name != "interactive" && name != "autoreview" && name != "autoreview_provider" && name != "autoreview_model" && name != "autoreview_runs" && name != "statusline_hidden" && name != "theme" && name != "sandbox" && name != "sandbox_command_paths" {
				continue
			}
			// Array nodes do not carry a Raw range. Derive the value span
			// from the key and the complete assignment, including closing
			// brackets and any whitespace or comments inside the array.
			keyValueEnd := int(expression.Raw.Offset + expression.Raw.Length)
			valueStart := int(key.Raw.Offset + key.Raw.Length)
			valueStart += bytes.IndexByte(data[valueStart:keyValueEnd], '=') + 1
			for valueStart < keyValueEnd && (data[valueStart] == ' ' || data[valueStart] == '\t') {
				valueStart++
			}
			entries[name] = runtimeConfigEntry{
				keyValueStart: int(expression.Raw.Offset),
				keyValueEnd:   keyValueEnd,
				valueStart:    valueStart,
				valueEnd:      keyValueEnd,
			}
		}
	}
	if err := parser.Error(); err != nil {
		return nil, -1, err
	}
	return entries, firstTable, nil
}

func renderRuntimeKeys(changes map[string]*string, newline string) []byte {
	var output bytes.Buffer
	for _, key := range []string{"provider", "model", "thinking", "max_steps", "parallel", "interactive", "autoreview", "autoreview_provider", "autoreview_model", "autoreview_runs", "statusline_hidden", "theme", "sandbox", "sandbox_command_paths"} {
		value, ok := changes[key]
		if !ok || value == nil {
			continue
		}
		output.WriteString(key)
		output.WriteString(" = ")
		output.WriteString(*value)
		output.WriteString(newline)
	}
	return output.Bytes()
}

func expressionKeyPath(expression *unstable.Node) []string {
	var path []string
	iter := expression.Key()
	for iter.Next() {
		node := iter.Node()
		if node == nil {
			continue
		}
		path = append(path, string(node.Data))
	}
	return path
}

func expressionTableOffset(data []byte, expression *unstable.Node) int {
	iter := expression.Key()
	if !iter.Next() {
		return -1
	}
	node := iter.Node()
	if node == nil {
		return -1
	}
	offset := int(node.Raw.Offset)
	if offset < 0 || offset > len(data) {
		return -1
	}
	return offset
}

func applyRuntimeConfigEdits(data []byte, edits []runtimeConfigEdit) []byte {
	// Edits are applied from right to left, so offsets remain valid.
	for i := 0; i < len(edits); i++ {
		for j := i + 1; j < len(edits); j++ {
			if edits[j].start > edits[i].start {
				edits[i], edits[j] = edits[j], edits[i]
			}
		}
	}
	updated := append([]byte(nil), data...)
	for _, edit := range edits {
		updated = append(updated[:edit.start], append(append([]byte(nil), edit.replacement...), updated[edit.end:]...)...)
	}
	return updated
}

func lineStart(data []byte, offset int) int {
	if offset > len(data) {
		offset = len(data)
	}
	if newline := bytes.LastIndexByte(data[:offset], '\n'); newline >= 0 {
		return newline + 1
	}
	return 0
}

func lineEnd(data []byte, offset int) int {
	if offset > len(data) {
		offset = len(data)
	}
	if newline := bytes.IndexByte(data[offset:], '\n'); newline >= 0 {
		return offset + newline + 1
	}
	return len(data)
}

func detectedNewline(data []byte) string {
	if bytes.Contains(data, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}

func endsInNewline(data []byte) bool {
	return len(data) > 0 && (data[len(data)-1] == '\n' || data[len(data)-1] == '\r')
}

func tomlString(value string) string {
	var output strings.Builder
	output.Grow(len(value) + 2)
	output.WriteByte('"')
	for _, character := range value {
		switch character {
		case '\\':
			output.WriteString(`\\`)
		case '"':
			output.WriteString(`\"`)
		case '\b':
			output.WriteString(`\b`)
		case '\t':
			output.WriteString(`\t`)
		case '\n':
			output.WriteString(`\n`)
		case '\f':
			output.WriteString(`\f`)
		case '\r':
			output.WriteString(`\r`)
		default:
			if character < 0x20 || character == 0x7f {
				output.WriteString(fmt.Sprintf(`\u%04x`, character))
			} else {
				output.WriteRune(character)
			}
		}
	}
	output.WriteByte('"')
	return output.String()
}
