package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"qcode/internal/config"
	"qcode/internal/redaction"
	"qcode/internal/tui"
)

func TestWithWorkspaceArgPreservesAllValueFlags(t *testing.T) {
	in := []string{
		"--provider", "openai",
		"--model", "gpt-5.6-luna",
		"--thinking", "high",
		"--base-url", "https://example.test/v1",
		"--api-key", "sk-test",
		"--cwd", "/old/workspace",
		"--context-window", "128000",
		"--max-steps", "40",
		"--agent-timeout", "30s",
		"--sandbox-command-path", "/usr/local/bin",
		"--sandbox",
	}
	got := withWorkspaceArg(in, "/new/workspace")
	if slices.Contains(got, "/old/workspace") {
		t.Fatalf("old --cwd value leaked into rewritten args: %v", got)
	}
	idx := slices.Index(got, "--cwd")
	if idx < 0 || idx+1 >= len(got) || got[idx+1] != "/new/workspace" {
		t.Fatalf("rewritten args missing --cwd /new/workspace: %v", got)
	}
	for _, flagName := range []string{"--provider", "--model", "--thinking", "--base-url", "--api-key", "--context-window", "--max-steps", "--agent-timeout", "--sandbox-command-path", "--sandbox"} {
		if !slices.Contains(got, flagName) {
			t.Fatalf("rewritten args dropped %s: %v", flagName, got)
		}
	}

	// Also verify --cwd=old form and positional arguments after "--".
	gotEq := withWorkspaceArg([]string{"--cwd=/old/ws", "--model", "m1", "--", "extra"}, "/target/ws")
	wantEq := []string{"--model", "m1", "--cwd", "/target/ws", "--", "extra"}
	if !slices.Equal(gotEq, wantEq) {
		t.Fatalf("withWorkspaceArg(--cwd=) = %v, want %v", gotEq, wantEq)
	}
}

func TestStartupSkillCatalogBodiesAndAutoloadWarnings(t *testing.T) {
	workspace := t.TempDir()
	autoloadDir := filepath.Join(t.TempDir(), "autoload")
	alwaysDir := filepath.Join(t.TempDir(), "always")

	writeSkill := func(base, name, desc, body string) {
		t.Helper()
		dir := filepath.Join(base, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		content := "---\ndescription: " + desc + "\n---\n" + body
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeSkill(filepath.Join(workspace, ".qcode", "skills"), "local-a", "Local skill", "Local instructions")
	writeSkill(autoloadDir, "lazy-auto", "Lazy autoload", "Lazy instructions")
	writeSkill(alwaysDir, "eager-auto", "Always autoload", "Eager instructions")

	allPaths := []string{autoloadDir, alwaysDir}
	summaries, err := skillCatalogData(workspace, allPaths, allPaths, []string{alwaysDir})
	if err != nil {
		t.Fatalf("skillCatalogData error = %v", err)
	}
	byName := map[string]bool{}
	for _, s := range summaries {
		byName[s.Name] = true
		if s.Name == "eager-auto" && (!s.Autoload || !s.AlwaysLoad) {
			t.Fatalf("eager-auto flags = %+v", s)
		}
		if s.Name == "lazy-auto" && (!s.Autoload || s.AlwaysLoad) {
			t.Fatalf("lazy-auto flags = %+v", s)
		}
	}
	for _, want := range []string{"local-a", "lazy-auto", "eager-auto"} {
		if !byName[want] {
			t.Fatalf("skillCatalogData missing %q: %+v", want, summaries)
		}
	}

	bodies, err := skillBodiesData(workspace, allPaths, []string{"local-a", "eager-auto"})
	if err != nil {
		t.Fatalf("skillBodiesData error = %v", err)
	}
	if !strings.Contains(bodies["local-a"], "Local instructions") || !strings.Contains(bodies["eager-auto"], "Eager instructions") {
		t.Fatalf("skillBodiesData returned unexpected bodies: %+v", bodies)
	}

	// Empty names returns nil without error.
	if empty, err := skillBodiesData(workspace, allPaths, nil); err != nil || empty != nil {
		t.Fatalf("skillBodiesData(nil) = (%v, %v)", empty, err)
	}

	// startupSkillDataWithWarnings combines autoload + selected + selectedAlways.
	loaded, loadedBodies, warnings, err := startupSkillDataWithWarnings(
		workspace, nil, allPaths, []string{alwaysDir},
		[]string{"local-a"}, []string{"local-a"},
	)
	if err != nil {
		t.Fatalf("startupSkillDataWithWarnings error = %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if len(loaded) != 3 {
		t.Fatalf("loaded skills = %d, want 3: %+v", len(loaded), loaded)
	}
	if !strings.Contains(loadedBodies["local-a"], "Local instructions") || !strings.Contains(loadedBodies["eager-auto"], "Eager instructions") {
		t.Fatalf("startupSkillDataWithWarnings bodies = %+v", loadedBodies)
	}
}

func TestApplyStartupPreferencesAndAttachServices(t *testing.T) {
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer inR.Close()
	defer inW.Close()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer outR.Close()
	defer outW.Close()

	parallel := 3
	autoreview := true
	runs := 5
	cfg := config.Config{
		Provider:           "openai",
		Model:              "gpt-5.6-luna",
		Parallel:           &parallel,
		AutoReview:         &autoreview,
		AutoReviewProvider: "openai",
		AutoReviewModel:    "gpt-5.6-luna",
		AutoReviewRuns:     &runs,
		Theme:              "default",
		StatuslineHidden:   []string{"cwd"},
	}
	policy, _ := redaction.New(redaction.Config{}, nil)
	providers := &providerBuilder{config: cfg, launchProvider: "openai", policy: policy}
	opts := options{provider: "openai", model: "gpt-5.6-luna", thinking: "medium"}

	ui := tui.New(inR, outW, nil, "openai", "gpt-5.6-luna", t.TempDir())
	if err := applyStartupPreferences(ui, opts, providers); err != nil {
		t.Fatalf("applyStartupPreferences error = %v", err)
	}
	if ui.Parallel.Limit() != 3 {
		t.Fatalf("ui.Parallel.Limit() = %d, want 3", ui.Parallel.Limit())
	}
	if !ui.AutoreviewEnabled() {
		t.Fatal("expected AutoreviewEnabled() = true")
	}

	writer := config.NewRuntimePreferenceWriterForPath(filepath.Join(t.TempDir(), "config.toml"))
	services := startupUIServices{
		preferences:    writer,
		skillLocations: []string{"/tmp/skills"},
	}
	services.attach(ui)
}
