package skills

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeTestSkill(t *testing.T, root, relDir, name, desc, body string) {
	t.Helper()
	dir := filepath.Join(root, relDir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "---\ndescription: " + desc + "\n---\n" + body
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSelectionAndLazySelectionMethods(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	workspace := t.TempDir()
	customDir := filepath.Join(t.TempDir(), "custom-skills")
	writeTestSkill(t, workspace, ".qcode/skills", "local-skill", "Workspace skill", "Local body text")
	writeTestSkill(t, customDir, "", "global-skill", "Global skill", "Global body text")

	// 1. LazySelection before catalog discovery retains requested names & always flags.
	lazy := NewLazySelection(workspace, customDir)
	lazy.SetSelection([]string{"local-skill", "global-skill"}, []string{"local-skill"})
	if got := lazy.Selected(); !slices.Equal(got, []string{"global-skill", "local-skill"}) {
		t.Fatalf("LazySelection.Selected() = %v", got)
	}
	if got := lazy.Always(); !slices.Equal(got, []string{"local-skill"}) {
		t.Fatalf("LazySelection.Always() = %v", got)
	}
	if !lazy.IsAlways("local-skill") || lazy.IsAlways("global-skill") {
		t.Fatal("LazySelection.IsAlways mismatch")
	}

	// SetAlways automatically enables a skill even if Set omitted it.
	lazy.Set([]string{"global-skill"})
	lazy.SetAlways([]string{"local-skill"})
	if !lazy.IsAlways("local-skill") || !slices.Contains(lazy.Selected(), "local-skill") {
		t.Fatalf("SetAlways must keep skill enabled: selected=%v always=%v", lazy.Selected(), lazy.Always())
	}

	// Load triggers lazy discovery and returns the SKILL.md content.
	loaded, err := lazy.Load("local-skill")
	if err != nil || !strings.Contains(loaded, "Local body text") {
		t.Fatalf("LazySelection.Load(local-skill) = (%q, %v)", loaded, err)
	}

	// 2. Catalog-backed Selection filters unknown names on Set and SetAlways.
	catalog, err := Discover(workspace, customDir)
	if err != nil {
		t.Fatal(err)
	}
	sel := NewSelection(catalog)
	sel.SetSelection([]string{"global-skill", "nonexistent"}, []string{"local-skill", "ghost"})
	if got := sel.Selected(); !slices.Equal(got, []string{"global-skill", "local-skill"}) {
		t.Fatalf("Selection.Selected() = %v, want [global-skill local-skill]", got)
	}
	if got := sel.Always(); !slices.Equal(got, []string{"local-skill"}) {
		t.Fatalf("Selection.Always() = %v, want [local-skill]", got)
	}
}
