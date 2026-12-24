package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func TestUserConfigPath(t *testing.T) {
	tests := []struct {
		name, goos, home, configDir, want string
	}{
		{name: "linux", goos: "linux", home: "/home/ada", want: "/home/ada/.local/etc/qcode/config.toml"},
		{name: "darwin", goos: "darwin", configDir: "/Users/ada/Library/Application Support", want: "/Users/ada/Library/Application Support/qcode/config.toml"},
		{name: "windows", goos: "windows", configDir: filepath.Join("C:", "Users", "ada", "AppData", "Roaming"), want: filepath.Join("C:", "Users", "ada", "AppData", "Roaming", "qcode", "config.toml")},
		{name: "other unix", goos: "freebsd", configDir: "/home/ada/.config", want: "/home/ada/.config/qcode/config.toml"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := userConfigPath(test.goos, test.home, test.configDir); got != test.want {
				t.Fatalf("userConfigPath = %q, want %q", got, test.want)
			}
		})
	}
}

func TestPersistModelCreatesOnlyRequestedKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "qcode", "config.toml")
	writer := newRuntimePreferenceWriter(path)
	if err := writer.PersistModel("openai", "new-model", ""); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"[providers.openai]", `model = "new-model"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("new config missing %q: %q", want, text)
		}
	}
	if strings.Contains(text, "provider_models") || strings.Contains(text, "provider_thinking") {
		t.Fatalf("deprecated memory in new config: %q", text)
	}
	if strings.Contains(text, "thinking") {
		t.Fatalf("unexpected thinking in new config: %q", text)
	}
	if err := writer.PersistModel("openai", "new-model", "low"); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text = string(data)
	for _, want := range []string{"[providers.openai]", `model = "new-model"`, `thinking = "low"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("explicit thinking config missing %q: %q", want, text)
		}
	}
	if strings.Contains(text, "provider_models") || strings.Contains(text, "provider_thinking") {
		t.Fatalf("deprecated memory in explicit config: %q", text)
	}
	assertMode(t, filepath.Dir(path), 0o700)
	assertMode(t, path, 0o600)
}

func TestPersistUpdatesManagedKeysAndPreservesTOML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	original := `# keep this comment
provider = "openai"
model = "old-model" # keep this inline comment
thinking = "high" # keep this thinking note
max_steps = 16
unrelated = "keep"

[web_search]
backend = "duckduckgo"
`
	if err := os.WriteFile(path, []byte(original), 0o640); err != nil {
		t.Fatal(err)
	}
	writer := newRuntimePreferenceWriter(path)
	if err := writer.PersistModel("openai", "new-model", ""); err != nil {
		t.Fatal(err)
	}
	if err := writer.PersistMaxSteps(64); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, want := range []string{
		"# keep this comment",
		`provider = "openai"`,
		`max_steps = 64`,
		`unrelated = "keep"`,
		"# keep this inline comment",
		"# keep this thinking note",
		"[web_search]",
		`backend = "duckduckgo"`,
		"[providers.openai]",
		`model = "new-model"`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("updated config missing %q: %s", want, got)
		}
	}
	if strings.Contains(got, "provider_models") || strings.Contains(got, "provider_thinking") {
		t.Fatalf("deprecated memory remains: %s", got)
	}
	// Deprecated root model/thinking must not be reintroduced.
	if strings.Contains(got, `model = "old-model"`) || strings.Contains(got, `model = "new-model" # keep this inline comment`) {
		t.Fatalf("deprecated root model remains: %s", got)
	}
	if strings.Contains(got, "thinking =") && !strings.Contains(got, "[providers.openai]") {
		t.Fatalf("cleared thinking override remains in root: %s", got)
	}
	assertMode(t, path, 0o640)

	var parsed Config
	if err := loadAndDecodeForTest(data, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Model != "" || parsed.Thinking != "" || parsed.MaxSteps == nil || *parsed.MaxSteps != 64 {
		t.Fatalf("deprecated root not removed: %+v", parsed)
	}
	if model, _, ok := parsed.ProviderModel("openai"); !ok || model != "new-model" {
		t.Fatalf("profile model missing: %+v", parsed.Providers)
	}
}

func TestPersistInsertsRootKeysBeforeTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	original := `provider = "ollama"

[web_search]
backend = "duckduckgo"
`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := newRuntimePreferenceWriter(path).PersistMaxSteps(64); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if want := strings.Replace(original, "[web_search]", "max_steps = 64\n[web_search]", 1); text != want {
		t.Fatalf("updated config = %q, want %q", text, want)
	}
	var parsed Config
	if err := loadAndDecodeForTest(data, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.MaxSteps == nil || *parsed.MaxSteps != 64 {
		t.Fatalf("parsed max_steps = %+v", parsed.MaxSteps)
	}
}

func TestPersistRejectsMalformedConfigWithoutChangingIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	original := []byte("model = [\n")
	if err := os.WriteFile(path, original, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := newRuntimePreferenceWriter(path).PersistMaxSteps(64); err == nil {
		t.Fatal("PersistMaxSteps succeeded for malformed TOML")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(original) {
		t.Fatalf("malformed config changed from %q to %q", original, got)
	}
	assertMode(t, path, 0o640)
}

func TestPersistReportsUnwritableTargetWithoutChangingParent(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(parent, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "config.toml")
	if err := newRuntimePreferenceWriter(path).PersistMaxSteps(64); err == nil {
		t.Fatal("PersistMaxSteps succeeded below a regular file")
	}
	data, err := os.ReadFile(parent)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "keep" {
		t.Fatalf("unwritable parent changed to %q", data)
	}
	if err := newRuntimePreferenceWriter(path).PersistTheme("dracula"); err == nil {
		t.Fatal("PersistTheme succeeded below a regular file")
	}
}

func TestPersistThemePreservesTOMLAndValidatesIDs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	original := `# retain this comment
provider = "openai"
theme = "default" # keep this note

[web_search]
backend = "duckduckgo"
`
	if err := os.WriteFile(path, []byte(original), 0o640); err != nil {
		t.Fatal(err)
	}
	writer := newRuntimePreferenceWriter(path)
	if err := writer.PersistTheme(" Dracula "); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"# retain this comment", `provider = "openai"`, `theme = "dracula" # keep this note`, "[web_search]", `backend = "duckduckgo"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("updated config missing %q: %s", want, text)
		}
	}
	var parsed Config
	if err := loadAndDecodeForTest(data, &parsed); err != nil || parsed.Theme != "dracula" {
		t.Fatalf("decoded theme = %q, err = %v", parsed.Theme, err)
	}
	assertMode(t, path, 0o640)
	if err := writer.PersistTheme("not-a-theme"); err == nil {
		t.Fatal("PersistTheme accepted an unknown theme")
	}
	unchanged, err := os.ReadFile(path)
	if err != nil || string(unchanged) != text {
		t.Fatalf("invalid theme changed config: %q, %v", unchanged, err)
	}
}

func TestPersistThemeCreatesUserPreference(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.toml")
	if err := newRuntimePreferenceWriter(path).PersistTheme("solarized-light"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(data), "theme = \"solarized-light\"\n"; got != want {
		t.Fatalf("new config = %q, want %q", got, want)
	}
}

func TestPersistInteractiveCreatesExplicitUserPreference(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		path := filepath.Join(t.TempDir(), "nested", "config.toml")
		if err := newRuntimePreferenceWriter(path).PersistInteractive(enabled); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var parsed Config
		if err := loadAndDecodeForTest(data, &parsed); err != nil {
			t.Fatal(err)
		}
		if parsed.Interactive == nil || *parsed.Interactive != enabled {
			t.Fatalf("saved interactive = %v, want explicit %v", parsed.Interactive, enabled)
		}
	}
}

func TestPersistInteractivePreservesTOMLAndRoundTrips(t *testing.T) {
	for _, original := range []string{
		"# keep this comment\ninteractive = false # keep this note\n\n[skills]\npaths = [\"local\"]\n",
		"# keep this comment\n\"interactive\" = false # keep this note\n\n[skills]\npaths = [\"local\"]\n",
		"# keep this comment\n\n[skills]\npaths = [\"local\"]\ninteractive = false # keep this note\n",
	} {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte(original), 0o640); err != nil {
			t.Fatal(err)
		}
		writer := newRuntimePreferenceWriter(path)
		for _, enabled := range []bool{true, false, false} {
			if err := writer.PersistInteractive(enabled); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var parsed Config
			if err := loadAndDecodeForTest(data, &parsed); err != nil {
				t.Fatal(err)
			}
			if parsed.Interactive == nil || *parsed.Interactive != enabled {
				t.Fatalf("saved interactive = %v, want %v", parsed.Interactive, enabled)
			}
			for _, want := range []string{"# keep this comment", "# keep this note", "[skills]\npaths = [\"local\"]\n"} {
				if !strings.Contains(string(data), want) {
					t.Fatalf("config lost %q: %s", want, data)
				}
			}
			if strings.HasPrefix(original, "# keep this comment\n\n[skills]") && !strings.HasSuffix(string(data), "interactive = false # keep this note\n") {
				t.Fatalf("nested interactive setting changed: %s", data)
			}
			assertMode(t, path, 0o640)
		}
	}
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("mode for %s = %04o, want %04o", path, got, want)
	}
}

func TestPersistSelectedSkillsCreatesSkillsTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "qcode", "config.toml")
	writer := newRuntimePreferenceWriter(path)
	if err := writer.PersistSelectedSkills([]string{"review-go", "alpha"}, []string{"alpha"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"[skills]", `selected = ["alpha", "review-go"]`, `selected_always = ["alpha"]`} {
		if !strings.Contains(text, want) {
			t.Fatalf("config missing %q: %s", want, text)
		}
	}
	var parsed Config
	if err := loadAndDecodeForTest(data, &parsed); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(parsed.Skills.Selected, ","), "alpha,review-go"; got != want {
		t.Fatalf("selected = %q, want %q", got, want)
	}
	if got, want := strings.Join(parsed.Skills.SelectedAlways, ","), "alpha"; got != want {
		t.Fatalf("selected_always = %q, want %q", got, want)
	}
}

func TestPersistSelectedSkillsPreservesAndUpdates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	original := "# keep this comment\nprovider = \"openai\"\n\n[skills]\npaths = [\"local\"]\nselected = [\"old\"]\nselected_always = []\n\n[web_search]\nbackend = \"duckduckgo\"\n"
	if err := os.WriteFile(path, []byte(original), 0o640); err != nil {
		t.Fatal(err)
	}
	writer := newRuntimePreferenceWriter(path)
	if err := writer.PersistSelectedSkills(nil, nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"# keep this comment", `provider = "openai"`, "[skills]", `paths = ["local"]`, "selected = []", "selected_always = []", "[web_search]"} {
		if !strings.Contains(text, want) {
			t.Fatalf("config lost %q: %s", want, text)
		}
	}
	var parsed Config
	if err := loadAndDecodeForTest(data, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Skills.Selected == nil || len(parsed.Skills.Selected) != 0 {
		t.Fatalf("cleared selected not explicit empty: %#v", parsed.Skills.Selected)
	}
}

func TestPersistSelectedSkillsRejectsInvalid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := newRuntimePreferenceWriter(path).PersistSelectedSkills([]string{"Bad Name"}, nil); err == nil {
		t.Fatal("PersistSelectedSkills accepted an invalid skill name")
	}
}

func TestPersistWorkspaceSelectedSkills(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	projA := filepath.Join(home, "my project a")
	projB := filepath.Join(home, "project-b")
	projC := filepath.Join(home, "project-c")
	for _, dir := range []string{projA, projB, projC} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	original := "# keep comment\r\nprovider = \"openai\"\r\n\r\n[web_search]\r\nbackend = \"duckduckgo\"\r\n"
	if err := os.WriteFile(path, []byte(original), 0o640); err != nil {
		t.Fatal(err)
	}
	writer := newRuntimePreferenceWriter(path)

	// Save global + local skills for projA.
	if err := writer.PersistWorkspaceSelectedSkills(projA, []string{"global-one"}, nil, []string{"sync-qcode-docs"}, []string{"sync-qcode-docs"}); err != nil {
		t.Fatal(err)
	}
	firstBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Idempotent repeat save keeps bytes and CRLF identical.
	if err := writer.PersistWorkspaceSelectedSkills(projA, []string{"global-one"}, nil, []string{"sync-qcode-docs"}, []string{"sync-qcode-docs"}); err != nil {
		t.Fatal(err)
	}
	secondBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(firstBytes) != string(secondBytes) {
		t.Fatalf("repeat save changed file:\nfirst:  %q\nsecond: %q", firstBytes, secondBytes)
	}
	if strings.Contains(strings.ReplaceAll(string(secondBytes), "\r\n", ""), "\n") {
		t.Fatalf("CRLF was not preserved: %q", secondBytes)
	}

	// Save global + local skills for projB without clobbering projA.
	if err := writer.PersistWorkspaceSelectedSkills(projB, []string{"global-one", "global-two"}, []string{"global-two"}, []string{"local-b"}, nil); err != nil {
		t.Fatal(err)
	}
	// Save only global skills in projC: must NOT create an empty projC table.
	if err := writer.PersistWorkspaceSelectedSkills(projC, []string{"global-one", "global-two"}, []string{"global-two"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "project-c") {
		t.Fatalf("unexpected empty workspace table created for projC:\n%s", data)
	}
	cfg, _, diagnostics := load([]string{path})
	if len(diagnostics) != 0 {
		t.Fatalf("reload diagnostics = %v\ncontent:\n%s", diagnostics, data)
	}
	selA, alwaysA := cfg.Skills.NormalizedSelectionForWorkspace(projA)
	if got, want := strings.Join(selA, ","), "global-one,global-two,sync-qcode-docs"; got != want {
		t.Fatalf("projA selected = %q, want %q", got, want)
	}
	if got, want := strings.Join(alwaysA, ","), "global-two,sync-qcode-docs"; got != want {
		t.Fatalf("projA always = %q, want %q", got, want)
	}
	selB, alwaysB := cfg.Skills.NormalizedSelectionForWorkspace(projB)
	if got, want := strings.Join(selB, ","), "global-one,global-two,local-b"; got != want {
		t.Fatalf("projB selected = %q, want %q", got, want)
	}
	if got, want := strings.Join(alwaysB, ","), "global-two"; got != want {
		t.Fatalf("projB always = %q, want %q", got, want)
	}
	selC, alwaysC := cfg.Skills.NormalizedSelectionForWorkspace(projC)
	if got, want := strings.Join(selC, ","), "global-one,global-two"; got != want {
		t.Fatalf("projC selected = %q, want %q", got, want)
	}
	if got, want := strings.Join(alwaysC, ","), "global-two"; got != want {
		t.Fatalf("projC always = %q, want %q", got, want)
	}

	// Clearing projA's local skills updates existing table to empty lists.
	if err := writer.PersistWorkspaceSelectedSkills(projA, []string{"global-one"}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	cfg, _, diagnostics = load([]string{path})
	if len(diagnostics) != 0 {
		t.Fatalf("reload diagnostics after clear = %v", diagnostics)
	}
	selA, alwaysA = cfg.Skills.NormalizedSelectionForWorkspace(projA)
	if got, want := strings.Join(selA, ","), "global-one"; got != want {
		t.Fatalf("projA selected after clear = %q, want %q", got, want)
	}
	if len(alwaysA) != 0 {
		t.Fatalf("projA always after clear = %v, want empty", alwaysA)
	}
}

func TestPersistWorkspaceSelectedSkillsUpdatesHomeAliasAndOverridesLowerLayer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	projA := filepath.Join(home, "proj-a")
	projLower := filepath.Join(home, "proj-lower")
	for _, dir := range []string{projA, projLower} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	initial := "[skills.workspaces.\"~/proj-a\"]\nselected = [\"old\"]\n"
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	writer := newRuntimePreferenceWriter(path)
	writer.SetLegacyConfig(Config{
		Skills: Skills{
			Workspaces: map[string]WorkspaceSkills{
				canonicalWorkspacePath(projLower): {Selected: []string{"system-local"}},
			},
		},
	})
	// Updating via canonical absolute path reuses the existing ~/proj-a table.
	if err := writer.PersistWorkspaceSelectedSkills(projA, nil, nil, []string{"fresh"}, nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), "[skills.workspaces.") != 1 {
		t.Fatalf("expected ~/proj-a table to be updated in place, got:\n%s", data)
	}
	// Clearing projLower writes an explicit empty override because a lower layer configured it.
	if err := writer.PersistWorkspaceSelectedSkills(projLower, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, diagnostics := load([]string{path})
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics = %v\ncontent:\n%s", diagnostics, data)
	}
	if !cfg.Skills.HasWorkspaceSelection(projLower) {
		t.Fatalf("expected explicit empty override table for lower-layer workspace, got:\n%s", data)
	}
}

func loadAndDecodeForTest(data []byte, cfg *Config) error {
	return toml.Unmarshal(data, cfg)
}

func TestSequentialPreferencesPreserveOtherTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	const keep = "# existing setup\r\n[web_search]\r\nbackend = \"duckduckgo\" # keep this\r\n"
	if err := os.WriteFile(path, []byte(keep), 0640); err != nil {
		t.Fatal(err)
	}
	w := newRuntimePreferenceWriter(path)
	roster := []AllowedAgentModel{{Provider: "openai", Model: "worker", Role: "smart"}}
	var firstSave string
	for pass := 0; pass < 2; pass++ {
		if err := w.PersistModel("openai", "main-model", "low"); err != nil {
			t.Fatal(err)
		}
		if err := w.PersistSelectedSkills([]string{"review"}, []string{"review"}); err != nil {
			t.Fatal(err)
		}
		if err := w.PersistAllowedAgentModels(roster); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		if pass == 0 {
			firstSave = text
		} else if text != firstSave {
			t.Fatalf("repeating the same preferences changed the file:\nfirst:  %q\nsecond: %q", firstSave, text)
		}
		cfg, err := decodeConfig(data, true)
		if err != nil {
			t.Fatal(err)
		}
		model, thinking, ok := cfg.ProviderModel("openai")
		if !ok || model != "main-model" || thinking != "low" {
			t.Fatalf("saved provider = %q/%q", model, thinking)
		}
		if !slices.Equal(cfg.Skills.Selected, []string{"review"}) || !slices.Equal(cfg.Skills.SelectedAlways, []string{"review"}) {
			t.Fatalf("saved skills = %+v", cfg.Skills)
		}
		if got := cfg.NormalizedAllowedAgentModels(); !slices.Equal(got, roster) {
			t.Fatalf("saved roster = %+v", got)
		}
		if !strings.Contains(text, keep) || strings.Contains(strings.ReplaceAll(text, "\r\n", ""), "\n") {
			t.Fatalf("unrelated bytes or CRLF changed: %q", data)
		}
		assertMode(t, path, 0640)
	}
}

func TestPersistParallelReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	writer := newRuntimePreferenceWriter(path)
	for _, n := range []int{8, 1} {
		if err := writer.PersistParallel(n); err != nil {
			t.Fatal(err)
		}
		cfg, _, warnings := load([]string{path})
		if len(warnings) > 0 || cfg.Parallel == nil || *cfg.Parallel != n {
			t.Fatalf("reload parallel = %v, want %d, warnings %v", cfg.Parallel, n, warnings)
		}
	}
	if err := writer.PersistParallel(0); err == nil {
		t.Fatal("saved zero")
	}
	if err := os.WriteFile(path, []byte("parallel = -1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, warnings := load([]string{path}); len(warnings) == 0 {
		t.Fatal("accepted negative limit")
	}
}
