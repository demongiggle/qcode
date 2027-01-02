package tools

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"qcode/internal/prompt"
)

type seamSkillLoader struct {
	selected []string
	bodies   map[string]string
}

func (s *seamSkillLoader) Selected() []string { return append([]string(nil), s.selected...) }
func (s *seamSkillLoader) Load(name string) (string, error) {
	if body, ok := s.bodies[name]; ok {
		return body, nil
	}
	return "", errors.New("not found")
}

func TestRegistrySchemasByteExactAndEdgeMethods(t *testing.T) {
	root := t.TempDir()
	skills := &seamSkillLoader{
		selected: nil,
		bodies:   map[string]string{"guide": "# Guide"},
	}

	r1, err := NewWithOptions(root, Options{Skills: skills})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := NewWithOptions(root, Options{Skills: skills})
	if err != nil {
		t.Fatal(err)
	}

	// Deterministic byte-identical JSON schemas across independent Registry instances.
	b1, err := json.Marshal(r1.EnabledSchemas())
	if err != nil {
		t.Fatal(err)
	}
	b2, err := json.Marshal(r2.EnabledSchemas())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b1, b2) {
		t.Fatal("EnabledSchemas JSON is not deterministic across independent Registry instances")
	}

	// Update only after reviewing intentional changes to the default tool schemas.
	const wantSchemaHash = "1028e96698f1d0a4ef475d070e8545c57560675625374e66d01ac28d442f89c1"
	if got := fmt.Sprintf("%x", sha256.Sum256(b1)); got != wantSchemaHash {
		t.Fatalf("EnabledSchemas SHA-256 = %s, want %s", got, wantSchemaHash)
	}

	// Exact default tool ordering and omission of unused skill schema when Selected() is empty.
	wantDefaultOrder := []string{
		"web_fetch", "web_search", "read", "write", "edit",
		"list", "change_directory", "search", "shell", "view_image",
	}
	var gotOrder []string
	for _, tool := range r1.EnabledSchemas() {
		gotOrder = append(gotOrder, tool.Name)
		if tool.Parameters["type"] != "object" {
			t.Fatalf("tool %q schema type = %v, want object", tool.Name, tool.Parameters["type"])
		}
		if tool.Parameters["additionalProperties"] != false {
			t.Fatalf("tool %q schema missing additionalProperties=false", tool.Name)
		}
		if req, exists := tool.Parameters["required"]; exists && req == nil {
			t.Fatalf("tool %q schema has nil required (breaks strict validators)", tool.Name)
		}
	}
	if !slices.Equal(gotOrder, wantDefaultOrder) {
		t.Fatalf("EnabledSchemas order = %v, want %v", gotOrder, wantDefaultOrder)
	}

	// Lock key tool descriptions & required parameters so splitting tools.go cannot silently drift schemas.
	byName := map[string]map[string]any{}
	descByName := map[string]string{}
	for _, tool := range r1.Schemas() {
		byName[tool.Name] = tool.Parameters
		descByName[tool.Name] = tool.Description
	}
	if descByName["read"] != prompt.ReadTool || descByName["write"] != prompt.WriteTool || descByName["edit"] != prompt.EditTool || descByName["shell"] != prompt.ShellTool || descByName["search"] != prompt.SearchTool {
		t.Fatal("core tool descriptions diverged from prompt constants")
	}
	for toolName, wantProps := range map[string][]string{
		"read":   {"path", "anchors", "offset", "limit"},
		"write":  {"path", "content"},
		"edit":   {"path", "old_text", "new_text", "anchors", "additional_edits", "replace_all"},
		"search": {"pattern", "path", "max_results", "offset", "context_lines", "include", "exclude_dirs"},
		"shell":  {"command", "timeout_ms", "output_mode", "max_output_bytes"},
	} {
		props, _ := byName[toolName]["properties"].(map[string]any)
		for _, prop := range wantProps {
			if _, ok := props[prop]; !ok {
				t.Fatalf("tool %q schema missing property %q", toolName, prop)
			}
		}
	}

	// Enabling a selected skill advertises the skill tool; LoadSkill loads its body.
	skills.selected = []string{"guide"}
	withSkill := r1.EnabledSchemas()
	if withSkill[len(withSkill)-1].Name != "skill" {
		t.Fatalf("expected skill tool to be advertised when Selected() is non-empty")
	}
	if body, err := r1.LoadSkill("guide"); err != nil || body != "# Guide" {
		t.Fatalf("LoadSkill(guide) = (%q, %v)", body, err)
	}

	// Registry without MCP or skills handles edge methods cleanly.
	if got := r1.ToolDisplayName("read"); got != "" {
		t.Fatalf("ToolDisplayName without MCP = %q, want empty", got)
	}
	r1.AddRestoreWarning("  ")
	r1.AddRestoreWarning("missing saved dir")
	if warnings := r1.RestoreWarnings(); !slices.Equal(warnings, []string{"missing saved dir"}) {
		t.Fatalf("RestoreWarnings = %v", warnings)
	}
	noSkillReg, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := noSkillReg.LoadSkill("guide"); err == nil {
		t.Fatal("LoadSkill without skill loader should return error")
	}
}
