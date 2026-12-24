package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCandidatePaths(t *testing.T) {
	paths := candidatePaths("linux", filepath.Join("", "opt", "qcode", "bin", "qcode"), filepath.Join("", "home", "ada"), "", "")
	want := []string{
		filepath.Join("", "opt", "qcode", "bin", "config.toml"),
		filepath.Join("", "home", "ada", ".local", "etc", "qcode", "config.toml"),
		filepath.Join(string(filepath.Separator), "usr", "local", "etc", "qcode", "config.toml"),
		filepath.Join("", "opt", "qcode", "bin", "etc", "config.toml"),
	}
	for i := range want {
		if paths[i] != want[i] {
			t.Fatalf("path %d = %q, want %q", i, paths[i], want[i])
		}
	}
}

func TestCandidatePathsDarwin(t *testing.T) {
	paths := candidatePaths("darwin", "/Applications/qcode", "/Users/ada", "/Users/ada/Library/Application Support", "")
	want := []string{
		"/Applications/config.toml",
		"/Users/ada/Library/Application Support/qcode/config.toml",
		"/Library/Application Support/qcode/config.toml",
		"/Applications/etc/config.toml",
	}
	for i := range want {
		if paths[i] != filepath.FromSlash(want[i]) {
			t.Fatalf("path %d = %q, want %q", i, paths[i], filepath.FromSlash(want[i]))
		}
	}
}

func TestCandidatePathsWindows(t *testing.T) {
	paths := candidatePaths("windows", filepath.Join("C:", "Tools", "qcode.exe"), "", filepath.Join("C:", "Users", "ada", "AppData", "Roaming"), filepath.Join("C:", "ProgramData"))
	if len(paths) != 4 {
		t.Fatalf("got %d paths, want 4", len(paths))
	}
	if paths[1] != filepath.Join("C:", "Users", "ada", "AppData", "Roaming", "qcode", "config.toml") {
		t.Fatalf("user path = %q", paths[1])
	}
	if paths[2] != filepath.Join("C:", "ProgramData", "qcode", "config.toml") {
		t.Fatalf("system path = %q", paths[2])
	}
	if paths[3] != filepath.Join("C:", "Tools", "etc", "config.toml") {
		t.Fatalf("executable-relative path = %q", paths[3])
	}
}

func TestLoadLayersConfiguration(t *testing.T) {
	dir := t.TempDir()
	high := writeConfig(t, dir, "high.toml", `provider = "openai"
theme = "dracula"
model = ""
max_steps = 48
sandbox = true
agent_timeout = "90s"
interactive = true
[web_search]
backend = "brave"
[skills]
paths = [" high ", "low", ""]
autoload_paths = [" high-auto ", "low-auto", ""]
`)
	low := writeConfig(t, dir, "low.toml", `provider = "ollama"
model = "qwen"
theme = "nord-light"
base_url = "http://low.test"
api_key = "low-key"
thinking = "high"
context_window = 8192
auto_compact_threshold = 70
disable_auto_compact = false
max_steps = 16
sandbox = false
danger_skip_tls_verify = true
agent_timeout = "5m"
interactive = false
[web_search]
backend = "duckduckgo"
[skills]
paths = ["low", " /opt/skills ", ""]
autoload_paths = ["low-auto", " /opt/auto-skills ", ""]
`)

	// Candidate paths are ordered highest to lowest priority.
	cfg, inspected, diagnostics := load([]string{high, filepath.Join(dir, "missing.toml"), low})
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics = %v", diagnostics)
	}
	if got, want := strings.Join(inspected, ","), strings.Join([]string{low, high}, ","); got != want {
		t.Fatalf("inspected = %q, want %q", got, want)
	}
	if cfg.Provider != "openai" || cfg.Model != "qwen" || cfg.BaseURL != "http://low.test" || cfg.APIKey != "low-key" || cfg.Thinking != "high" || cfg.Theme != "dracula" {
		t.Fatalf("string settings = %+v", cfg)
	}
	if cfg.ContextWindow == nil || *cfg.ContextWindow != 8192 || cfg.AutoCompactThreshold == nil || *cfg.AutoCompactThreshold != 70 || cfg.DisableAutoCompact == nil || *cfg.DisableAutoCompact || cfg.MaxSteps == nil || *cfg.MaxSteps != 48 || cfg.Sandbox == nil || !*cfg.Sandbox || cfg.DangerSkipTLSVerify == nil || !*cfg.DangerSkipTLSVerify || cfg.AgentTimeout == nil || *cfg.AgentTimeout != "90s" {
		t.Fatalf("scalar settings = %+v", cfg)
	}
	if cfg.Interactive == nil || !*cfg.Interactive {
		t.Fatalf("interactive = %v, want true", cfg.Interactive)
	}
	if cfg.WebSearch.Backend != "brave" {
		t.Fatalf("nested settings = %+v", cfg)
	}
	if got, want := strings.Join(cfg.Skills.Paths, ","), "low,/opt/skills,high"; got != want {
		t.Fatalf("skill paths = %q, want %q", got, want)
	}
	if got, want := strings.Join(cfg.Skills.AutoloadPaths, ","), "low-auto,/opt/auto-skills,high-auto"; got != want {
		t.Fatalf("autoload paths = %q, want %q", got, want)
	}
}

func TestLoadSkipsUnreadableInvalidAndValidationFailingLayers(t *testing.T) {
	dir := t.TempDir()
	badValue := writeConfig(t, dir, "bad-value.toml", "max_steps = 0\n")
	valid := writeConfig(t, dir, "valid.toml", "model = \"valid-model\"\n")
	badTOML := writeConfig(t, dir, "bad-toml.toml", "model = [\n")
	unreadable := filepath.Join(dir, "unreadable.toml")
	if err := os.Mkdir(unreadable, 0o700); err != nil {
		t.Fatal(err)
	}

	cfg, inspected, diagnostics := load([]string{badTOML, valid, badValue, unreadable})
	if cfg.Model != "valid-model" {
		t.Fatalf("config = %+v, want valid layer", cfg)
	}
	if got, want := strings.Join(inspected, ","), strings.Join([]string{unreadable, badValue, valid, badTOML}, ","); got != want {
		t.Fatalf("inspected = %q, want %q", got, want)
	}
	if len(diagnostics) != 3 || !strings.Contains(diagnostics[0].Error(), "read config "+unreadable) || !strings.Contains(diagnostics[1].Error(), "max_steps must be greater than zero") || !strings.Contains(diagnostics[2].Error(), "parse config "+badTOML) {
		t.Fatalf("diagnostics = %v", diagnostics)
	}
}

func TestLoadRejectsUnknownFieldsBySkippingLayer(t *testing.T) {
	path := writeConfig(t, t.TempDir(), "config.toml", "modle = \"typo\"\n")
	cfg, inspected, diagnostics := load([]string{path})
	if cfg.Provider != "" || len(inspected) != 1 || len(diagnostics) != 1 || !strings.Contains(diagnostics[0].Error(), "strict mode") {
		t.Fatalf("load = (%+v, %q, %v)", cfg, inspected, diagnostics)
	}
}

func TestValidationSkipsInvalidValues(t *testing.T) {
	for _, tc := range []struct{ content, message string }{
		{"context_window = -1\n", "context_window"},
		{"auto_compact_threshold = 100\n", "auto_compact_threshold"},
		{"max_steps = 0\n", "max_steps"},
		{"agent_timeout = \"0s\"\n", "agent_timeout"},
		{"theme = \"not-a-theme\"\n", "theme must be one of"},
	} {
		t.Run(tc.message, func(t *testing.T) {
			path := writeConfig(t, t.TempDir(), "config.toml", tc.content)
			_, _, diagnostics := load([]string{path})
			if len(diagnostics) != 1 || !strings.Contains(diagnostics[0].Error(), tc.message) {
				t.Fatalf("diagnostics = %v", diagnostics)
			}
		})
	}
}

func TestLoadReturnsEmptyWhenNoFileExists(t *testing.T) {
	cfg, inspected, diagnostics := load([]string{filepath.Join(t.TempDir(), "missing.toml")})
	if len(inspected) != 0 || len(diagnostics) != 0 || cfg.Provider != "" || cfg.Model != "" || cfg.Theme != "" || len(cfg.Skills.Paths) != 0 {
		t.Fatalf("load = (%+v, %q, %v), want empty result", cfg, inspected, diagnostics)
	}
	if cfg.SandboxCommandPaths != nil {
		t.Fatalf("command paths = %q, want nil for missing file", cfg.SandboxCommandPaths)
	}
}

func TestLoadSandboxCommandPathsOverride(t *testing.T) {
	dir := t.TempDir()
	low := writeConfig(t, dir, "low.toml", "sandbox_command_paths = [\"/opt/a\", \"/opt/b\"]\n")
	high := writeConfig(t, dir, "high.toml", "sandbox_command_paths = [\"/opt/c\"]\n")
	cfg, _, diagnostics := load([]string{high, low})
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics = %v", diagnostics)
	}
	if got, want := strings.Join(cfg.SandboxCommandPaths, ","), "/opt/c"; got != want {
		t.Fatalf("command paths = %q, want %q (override, not additive)", got, want)
	}
	// Existing sandbox=true config without the new key remains valid.
	legacy := writeConfig(t, dir, "legacy.toml", "sandbox = true\n")
	legacyCfg, _, legacyDiags := load([]string{legacy})
	if len(legacyDiags) != 0 || legacyCfg.Sandbox == nil || !*legacyCfg.Sandbox || legacyCfg.SandboxCommandPaths != nil {
		t.Fatalf("legacy config = (%+v, %v)", legacyCfg, legacyDiags)
	}
}

func writeConfig(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAutoloadTableMarksAlwaysAndMergesLayers(t *testing.T) {
	dir := t.TempDir()
	low := writeConfig(t, dir, "low.toml", "[skills]\nautoload_paths = [\"lazy-dir\"]\n[[skills.autoload]]\npath = \"shared\"\n")
	high := writeConfig(t, dir, "high.toml", "[[skills.autoload]]\npath = \"shared\"\nalways_load = true\n[[skills.autoload]]\npath = \"always-dir\"\nalways_load = true\n")
	cfg, _, diagnostics := load([]string{high, low})
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics = %v", diagnostics)
	}
	lazy, always := cfg.Skills.AutoloadPathsByMode()
	if got, want := strings.Join(lazy, ","), "lazy-dir"; got != want {
		t.Fatalf("lazy = %q, want %q", got, want)
	}
	// shared is lazy in the low layer and always in the high layer; the
	// always_load mark is sticky across merges.
	hasSharedAlways := false
	for _, entry := range cfg.Skills.Autoload {
		if entry.Path == "shared" && entry.AlwaysLoad {
			hasSharedAlways = true
		}
	}
	if !hasSharedAlways {
		t.Fatalf("shared autoload entry missing sticky always_load: %+v", cfg.Skills.Autoload)
	}
	if got := strings.Join(always, ","); got != "shared,always-dir" {
		t.Fatalf("always = %q, want shared,always-dir", got)
	}
	if got := strings.Join(cfg.Skills.AllAutoloadPaths(), ","); !strings.Contains(got, "lazy-dir") || !strings.Contains(got, "always-dir") {
		t.Fatalf("all autoload = %q", got)
	}
}

func TestRedactionLayersAndInvalidRegex(t *testing.T) {
	dir := t.TempDir()
	low := writeConfig(t, dir, "low.toml", `[redaction]
terminal = false
persistence = false
exports = false
json_events = false
remote = false
custom_patterns = ['PRIVATE-[0-9]+']
sensitive_paths = ['/private/file']
sensitive_fields = ['client_credential']
`)
	high := writeConfig(t, dir, "high.toml", `[redaction]
terminal = true
persistence = true
custom_patterns = []
sensitive_paths = []
sensitive_fields = []
`)
	cfg, _, diagnostics := load([]string{high, low})
	if len(diagnostics) != 0 || cfg.Redaction.Terminal == nil || !*cfg.Redaction.Terminal || !*cfg.Redaction.Persistence || *cfg.Redaction.Exports || *cfg.Redaction.JSONEvents || *cfg.Redaction.Remote {
		t.Fatal("boolean precedence failed")
	}
	if cfg.Redaction.CustomPatterns == nil || cfg.Redaction.SensitivePaths == nil || cfg.Redaction.SensitiveFields == nil || len(cfg.Redaction.CustomPatterns)+len(cfg.Redaction.SensitivePaths)+len(cfg.Redaction.SensitiveFields) != 0 {
		t.Fatal("empty lists failed to replace lower layers")
	}
	invalid := writeConfig(t, dir, "invalid.toml", `[redaction]
custom_patterns = ['fine', 'private-regex[']
`)
	_, _, diagnostics = load([]string{invalid})
	if len(diagnostics) != 1 || !strings.Contains(diagnostics[0].Error(), "redaction.custom_patterns[1]") || strings.Contains(diagnostics[0].Error(), "private-regex") {
		t.Fatalf("unsafe diagnostic: %v", diagnostics)
	}
}

func TestSelectedMergeOverride(t *testing.T) {
	dir := t.TempDir()
	low := writeConfig(t, dir, "low.toml", "[skills]\nselected = [\"beta\", \"alpha\"]\nselected_always = [\"alpha\"]\n")
	high := writeConfig(t, dir, "high.toml", "[skills]\nselected = [\"gamma\"]\n")
	cfg, _, diagnostics := load([]string{high, low})
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics = %v", diagnostics)
	}
	// selected_always is inherited (nil) so the sticky always mark stays
	// and its skill remains selected.
	if got, want := strings.Join(cfg.Skills.Selected, ","), "alpha,gamma"; got != want {
		t.Fatalf("selected = %q, want %q", got, want)
	}
	if got, want := strings.Join(cfg.Skills.SelectedAlways, ","), "alpha"; got != want {
		t.Fatalf("selected_always = %q, want %q", got, want)
	}
	cleared := writeConfig(t, dir, "cleared.toml", "[skills]\nselected = [\"gamma\"]\nselected_always = []\n")
	cfg, _, diagnostics = load([]string{cleared, low})
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics = %v", diagnostics)
	}
	if got, want := strings.Join(cfg.Skills.Selected, ","), "gamma"; got != want {
		t.Fatalf("cleared selected = %q, want %q", got, want)
	}
	if len(cfg.Skills.SelectedAlways) != 0 {
		t.Fatalf("cleared selected_always = %q, want empty", cfg.Skills.SelectedAlways)
	}
	explicitNone := writeConfig(t, dir, "none.toml", "[skills]\nselected = []\nselected_always = []\n")
	cfg, _, diagnostics = load([]string{explicitNone, low})
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics = %v", diagnostics)
	}
	if cfg.Skills.Selected == nil || len(cfg.Skills.Selected) != 0 {
		t.Fatalf("explicit empty selected not preserved: %#v", cfg.Skills.Selected)
	}
	if cfg.Skills.SelectedAlways == nil || len(cfg.Skills.SelectedAlways) != 0 {
		t.Fatalf("explicit empty selected_always not preserved: %#v", cfg.Skills.SelectedAlways)
	}
}

func TestSelectedValidation(t *testing.T) {
	for _, tc := range []struct{ content, message string }{
		{"[skills]\nselected = [\"Bad Name\"]\n", "invalid skill name"},
		{"[skills]\nselected_always = [\"good\"]\nselected = [\"other\"]\n", "without matching"},
		{"[skills]\nselected = [\"good\"]\nselected_always = [\"BAD\"]\n", "invalid skill name"},
		{"[skills.workspaces.\"relative/dir\"]\nselected = [\"good\"]\n", "invalid workspace path"},
		{"[skills.workspaces.\"/abs/proj\"]\nselected = [\"Bad Name\"]\n", "invalid skill name"},
		{"[skills.workspaces.\"/abs/proj\"]\nselected = [\"other\"]\nselected_always = [\"good\"]\n", "without matching"},
	} {
		path := writeConfig(t, t.TempDir(), "config.toml", tc.content)
		_, _, diagnostics := load([]string{path})
		if len(diagnostics) != 1 || !strings.Contains(diagnostics[0].Error(), tc.message) {
			t.Fatalf("content %q diagnostics = %v, want %q", tc.content, diagnostics, tc.message)
		}
	}
}

func TestWorkspaceSkillSelectionMergeAndLookup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	projA := filepath.Join(home, "proj-a")
	projB := filepath.Join(home, "proj-b")
	projC := filepath.Join(home, "proj-c")
	for _, dir := range []string{projA, projB, projC} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	low := writeConfig(t, dir, "low.toml", fmt.Sprintf(`
[skills]
selected = ["global-a"]
selected_always = []

[skills.workspaces."~/proj-a"]
selected = ["old-a"]
selected_always = ["old-a"]

[skills.workspaces.%q]
selected = ["only-b"]
selected_always = []
`, projB))
	high := writeConfig(t, dir, "high.toml", fmt.Sprintf(`
[skills.workspaces.%q]
selected = ["sync-qcode-docs"]
selected_always = []
`, projA))

	cfg, _, diagnostics := load([]string{high, low})
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics = %v", diagnostics)
	}
	selA, alwaysA := cfg.Skills.NormalizedSelectionForWorkspace(projA)
	if got, want := strings.Join(selA, ","), "global-a,sync-qcode-docs"; got != want {
		t.Fatalf("projA selected = %q, want %q", got, want)
	}
	if len(alwaysA) != 0 {
		t.Fatalf("projA always = %v, want empty", alwaysA)
	}
	selB, alwaysB := cfg.Skills.NormalizedSelectionForWorkspace(projB)
	if got, want := strings.Join(selB, ","), "global-a,only-b"; got != want {
		t.Fatalf("projB selected = %q, want %q", got, want)
	}
	if len(alwaysB) != 0 {
		t.Fatalf("projB always = %v, want empty", alwaysB)
	}
	selC, alwaysC := cfg.Skills.NormalizedSelectionForWorkspace(projC)
	if got, want := strings.Join(selC, ","), "global-a"; got != want {
		t.Fatalf("projC selected = %q, want %q", got, want)
	}
	if len(alwaysC) != 0 {
		t.Fatalf("projC always = %v, want empty", alwaysC)
	}
}

func TestLoadMergesChatGPTOAuthPath(t *testing.T) {
	dir := t.TempDir()
	high := writeConfig(t, dir, "high.toml", "[chatgpt]\noauth_path = \"/tmp/high-oauth.json\"\n")
	low := writeConfig(t, dir, "low.toml", "provider = \"chatgpt\"\n[chatgpt]\noauth_path = \"/tmp/low-oauth.json\"\n")
	cfg, _, diagnostics := load([]string{high, low})
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics = %v", diagnostics)
	}
	if cfg.ChatGPT.OAuthPath != "/tmp/high-oauth.json" {
		t.Fatalf("oauth_path = %q, want high override", cfg.ChatGPT.OAuthPath)
	}
}

func TestLoadMergesAndValidatesChatGPTTransport(t *testing.T) {
	dir := t.TempDir()
	high := writeConfig(t, dir, "high.toml", "[chatgpt]\ntransport = \"HTTP\"\n")
	low := writeConfig(t, dir, "low.toml", "provider = \"chatgpt\"\n[chatgpt]\ntransport = \"websocket\"\n")
	cfg, _, diagnostics := load([]string{high, low})
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics = %v", diagnostics)
	}
	if cfg.ChatGPT.Transport != "http" {
		t.Fatalf("transport = %q, want http override", cfg.ChatGPT.Transport)
	}

	bad := writeConfig(t, dir, "bad.toml", "[chatgpt]\ntransport = \"grpc\"\n")
	_, _, badDiags := load([]string{bad})
	if len(badDiags) != 1 || !strings.Contains(badDiags[0].Error(), "chatgpt.transport") {
		t.Fatalf("bad diagnostics = %v, want chatgpt.transport error", badDiags)
	}
}
