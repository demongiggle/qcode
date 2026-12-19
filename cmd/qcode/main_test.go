package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"qcode/internal/agent"
	"qcode/internal/config"
	"qcode/internal/llm"
	"qcode/internal/prompt"
	"qcode/internal/skills"
	"qcode/internal/tools"
)

func TestRetiredLoginSubcommand(t *testing.T) {
	err := run([]string{"login", "chatgpt"}, os.Stdin, os.Stdout, os.Stderr)
	if err == nil || !strings.Contains(err.Error(), "`qcode setup`") {
		t.Fatalf("expected setup guidance, got %v", err)
	}
}

func TestPromptSubcommandRejectsInvalidInput(t *testing.T) {
	for _, tt := range []struct {
		name  string
		args  []string
		input string
		want  string
	}{
		{"legacy positional text", []string{"run the tests"}, "", "unexpected positional argument"},
		{"multiple message arguments", []string{"prompt", "run", "tests"}, "", "usage: qcode [options] prompt"},
		{"empty message argument", []string{"prompt", " "}, "", "prompt message must not be empty"},
		{"empty stdin", []string{"prompt"}, "", "stdin contained no prompt"},
		{"stdin without subcommand", nil, "run the tests", "interactive mode requires a terminal"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stdin, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer stdin.Close()
			if _, err := writer.WriteString(tt.input); err != nil {
				writer.Close()
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			err = run(append([]string{"--demo"}, tt.args...), stdin, os.Stdout, os.Stderr)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("expected error containing %q, got %v", tt.want, err)
			}
		})
	}
}

func TestConfigDiagnosticsIncludeOtherWarningsOnFatalError(t *testing.T) {
	fatal := errors.New("invalid redaction pattern")
	var output bytes.Buffer
	writeConfigDiagnostics(&output, []error{errors.New("parse config other.toml: invalid value"), fatal}, fatal)
	if got := output.String(); !strings.Contains(got, "other.toml: invalid value") || strings.Contains(got, fatal.Error()) {
		t.Fatalf("diagnostics = %q", got)
	}
}

type autoloadProvider struct{ request llm.Request }

func (*autoloadProvider) Name() string { return "autoload-test" }
func (p *autoloadProvider) Complete(_ context.Context, request llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	p.request = request
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "done"}}, nil
}

func TestAutoloadSkillDataAndOneShotPrompt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	for path, content := range map[string]string{
		"manual/manual/SKILL.md":    "# Manual only\nNever autoload this.",
		"manual/optional/SKILL.md":  "# Optional\nSelect this manually.",
		"automatic/review/SKILL.md": "---\ndescription: Review code\n---\nSecret body instructions",
		"automatic/review/foo.db":   "SQLite format 3\x00adjacent binary contents\xff",
		"automatic/manual/SKILL.md": "# Automatic override\nBody instructions",
	} {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	paths := []string{"manual"}
	auto := []string{"automatic", "missing"}
	summaries, alwaysBodies, err := autoloadSkillData(root, paths, auto, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(alwaysBodies) != 0 {
		t.Fatalf("always bodies = %#v, want none", alwaysBodies)
	}
	if len(summaries) != 2 || summaries[0].Name != "manual" || summaries[0].Description != "Automatic override" || summaries[1].Name != "review" {
		t.Fatalf("autoload summaries = %#v", summaries)
	}
	for _, summary := range summaries {
		if !summary.Autoload {
			t.Fatalf("autoload flag missing in %#v", summary)
		}
		if summary.AlwaysLoad {
			t.Fatalf("unexpected always-load in %#v", summary)
		}
		if summary.SizeBytes <= 0 {
			t.Fatalf("size missing in %#v", summary)
		}
	}
	selection := skills.NewLazySelection(root, append(paths, auto...)...)
	selection.SetSelection(skillNames(summaries), skillAlwaysNames(summaries))
	if _, err := selection.Load("optional"); err == nil {
		t.Fatal("non-autoloaded skill was enabled")
	}
	for _, test := range []struct{ name, markdown string }{
		{"review", "---\ndescription: Review code\n---\nSecret body instructions"},
		{"manual", "# Automatic override\nBody instructions"},
	} {
		loaded, err := selection.Load(test.name)
		base := filepath.Join(root, "automatic", test.name)
		if err != nil || !strings.Contains(loaded, "\nName: "+test.name+"\n") ||
			!strings.Contains(loaded, "\nSKILL.md path: "+filepath.Join(base, "SKILL.md")+"\n") ||
			!strings.Contains(loaded, "\nBase directory: "+base+"\n\n") || !strings.HasSuffix(loaded, "\n\n"+test.markdown) {
			t.Fatalf("autoloaded skill = %q, %v", loaded, err)
		}
	}
	registry, err := tools.NewWithOptions(root, tools.Options{Skills: selection})
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	stderr, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	provider := &autoloadProvider{}
	if err := runOneShot(context.Background(), "hello", provider, "test-model", registry, stderr, stdout, false, false, 3, prompt.System, nil, 0, agent.InitialSettings{Skills: summaries}); err != nil {
		t.Fatal(err)
	}
	system := provider.request.Messages[0].Content
	if !strings.Contains(system, "Review code") || !strings.Contains(system, "Automatic override") || strings.Contains(system, "Secret body instructions") {
		t.Fatalf("unexpected initial skill context: %s", system)
	}
	if strings.Contains(system, "adjacent binary contents") || strings.Contains(system, filepath.Join(root, "automatic")) {
		t.Fatalf("skill file context or companion contents entered the initial catalog: %s", system)
	}
	for _, name := range []string{"web_fetch", "web_search"} {
		found := false
		for _, tool := range provider.request.Tools {
			if tool.Name == name {
				found = true
			}
		}
		if !found {
			t.Fatalf("one-shot request did not advertise enabled web tool %q", name)
		}
	}
}

type streamingTestProvider struct {
	autoloadProvider
}

func (p *streamingTestProvider) Complete(ctx context.Context, request llm.Request, onText llm.StreamCallback) (llm.Response, error) {
	onText(llm.StreamEvent{Kind: llm.StreamOutput, Text: "streamed answer\n"})
	return p.autoloadProvider.Complete(ctx, request, onText)
}

type failingTestProvider struct{}

func (p *failingTestProvider) Name() string { return "failing-test" }
func (p *failingTestProvider) Complete(_ context.Context, _ llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	return llm.Response{}, errors.New("provider exploded")
}

func runOneShotForTest(t *testing.T, provider llm.Provider, verbose bool) (string, string, error) {
	t.Helper()
	root := t.TempDir()
	registry, err := tools.New(root)
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	runErr := runOneShot(context.Background(), "hello", provider, "test-model", registry, stderr, stdout, false, verbose, 3, prompt.System, nil, 0, agent.InitialSettings{})
	// Close before reading back so all buffered writes are flushed to the file.
	if err := stdout.Close(); err != nil {
		t.Fatal(err)
	}
	if err := stderr.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(stdout.Name())
	if err != nil {
		t.Fatal(err)
	}
	errOut, err := os.ReadFile(stderr.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(out), string(errOut), runErr
}

func TestOneShotSuppressesTraceOutputByDefault(t *testing.T) {
	out, errOut, err := runOneShotForTest(t, &streamingTestProvider{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "streamed answer") {
		t.Fatalf("stdout = %q, want the assistant response", out)
	}
	if errOut != "" {
		t.Fatalf("stderr = %q, want no trace events by default", errOut)
	}
}

func TestOneShotVerbosePrintsTraceEvents(t *testing.T) {
	out, errOut, err := runOneShotForTest(t, &streamingTestProvider{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "streamed answer") {
		t.Fatalf("stdout = %q, want the assistant response", out)
	}
	if !strings.Contains(errOut, "start llm") {
		t.Fatalf("stderr = %q, want trace events with --verbose", errOut)
	}
}

func TestOneShotSurfacesProviderErrors(t *testing.T) {
	_, errOut, err := runOneShotForTest(t, &failingTestProvider{}, false)
	if err == nil || !strings.Contains(err.Error(), "provider exploded") {
		t.Fatalf("expected provider error to surface, got %v", err)
	}
	if errOut != "" {
		t.Fatalf("stderr = %q, want trace events suppressed by default even on failure", errOut)
	}
}

func TestVerboseConflictsWithJSONEvents(t *testing.T) {
	stdin, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	stderr, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	err = run([]string{"--demo", "--verbose", "--json-events", "prompt", "hi"}, stdin, stdout, stderr)
	if err == nil || !strings.Contains(err.Error(), "--verbose") {
		t.Fatalf("expected --verbose/--json-events conflict, got %v", err)
	}
}

func TestAgentTimeoutConfigPrecedence(t *testing.T) {
	opts := options{agentTimeout: agent.DefaultConsultationTimeout}
	applyConfig(&opts, config.Config{}, nil)
	if opts.agentTimeout != 5*time.Minute {
		t.Fatal("missing config changed the default")
	}
	configured := "90s"
	applyConfig(&opts, config.Config{AgentTimeout: &configured}, nil)
	if opts.agentTimeout != 90*time.Second {
		t.Fatal(opts.agentTimeout)
	}
	opts.agentTimeout = time.Minute
	applyConfig(&opts, config.Config{AgentTimeout: &configured}, map[string]bool{"agent-timeout": true})
	if opts.agentTimeout != time.Minute {
		t.Fatal("config overrode explicit flag")
	}
}

func TestListProvidersIncludesGemini(t *testing.T) {
	stdin, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	stderr, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	if err := run([]string{"--list-providers"}, stdin, stdout, stderr); err != nil {
		t.Fatal(err)
	}
	output, err := os.ReadFile(stdout.Name())
	if err != nil {
		t.Fatal(err)
	}
	// --list-providers annotates entries with kind and setup status
	// (e.g. "gemini (Need Setup First)"), so match the gemini line prefix
	// rather than a bare "gemini" line.
	found := false
	for _, line := range strings.Split(string(output), "\n") {
		name := strings.TrimSpace(line)
		if name == "gemini" || strings.HasPrefix(name, "gemini ") || strings.HasPrefix(name, "gemini (") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("provider listing omitted Gemini: %q", output)
	}
}

func TestApplyConfig(t *testing.T) {
	t.Setenv("QCODE_PROVIDER", "")
	t.Setenv("QCODE_MODEL", "")
	t.Setenv("QCODE_BASE_URL", "")
	t.Setenv("QCODE_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	opts := options{provider: "ollama", model: "default-model"}
	maxSteps := 48

	applyConfig(&opts, config.Config{
		Provider: "openai",
		Model:    "configured-model",
		BaseURL:  "https://example.test/v1",
		APIKey:   "configured-key",
		MaxSteps: &maxSteps,
	}, nil)

	if opts.provider != "openai" || opts.model != "configured-model" || opts.baseURL != "https://example.test/v1" || opts.apiKey != "configured-key" || opts.maxSteps != 48 {
		t.Fatalf("options = %+v, want config values", opts)
	}
}

func TestApplyConfigDoesNotOverrideFlagsOrEnvironment(t *testing.T) {
	t.Setenv("QCODE_PROVIDER", "env-provider")
	t.Setenv("QCODE_MODEL", "")
	t.Setenv("QCODE_BASE_URL", "")
	t.Setenv("QCODE_API_KEY", "env-key")
	t.Setenv("OPENAI_API_KEY", "")
	opts := options{
		provider: "env-provider",
		model:    "flag-model",
		baseURL:  "flag-url",
		apiKey:   "env-key",
		maxSteps: 64,
	}
	configuredMaxSteps := 48

	applyConfig(&opts, config.Config{
		Provider: "config-provider",
		Model:    "config-model",
		BaseURL:  "config-url",
		APIKey:   "config-key",
		MaxSteps: &configuredMaxSteps,
	}, map[string]bool{"model": true, "base-url": true, "max-steps": true})

	if opts.provider != "env-provider" || opts.model != "flag-model" || opts.baseURL != "flag-url" || opts.apiKey != "env-key" || opts.maxSteps != 64 {
		t.Fatalf("options = %+v, higher-precedence values were overwritten", opts)
	}
}

func TestApplyConfigDoesNotOverrideAPIKeyFlag(t *testing.T) {
	t.Setenv("QCODE_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	opts := options{apiKey: "flag-key"}

	applyConfig(&opts, config.Config{APIKey: "config-key"}, map[string]bool{"api-key": true})

	if opts.apiKey != "flag-key" {
		t.Fatalf("api key = %q, want flag value", opts.apiKey)
	}
}

func TestApplyConfigDoesNotMixSettingsFromAnotherProvider(t *testing.T) {
	t.Setenv("QCODE_PROVIDER", "")
	t.Setenv("QCODE_MODEL", "")
	t.Setenv("QCODE_BASE_URL", "")
	t.Setenv("QCODE_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	opts := options{
		provider: "opencode-go",
		model:    "default-model",
		maxSteps: 32,
	}
	configuredMaxSteps := 48

	applyConfig(&opts, config.Config{
		Provider: "ollama",
		Model:    "configured-model",
		BaseURL:  "http://ollama.test",
		APIKey:   "configured-key",
		MaxSteps: &configuredMaxSteps,
	}, map[string]bool{"provider": true})

	if opts.provider != "opencode-go" || opts.model != "default-model" || opts.baseURL != "" || opts.apiKey != "" {
		t.Fatalf("options = %+v, mixed provider-specific config", opts)
	}
	if opts.maxSteps != 48 {
		t.Fatalf("max steps = %d, want provider-independent config value", opts.maxSteps)
	}
}

func TestApplyConfigUsesRememberedProviderModel(t *testing.T) {
	t.Setenv("QCODE_PROVIDER", "")
	t.Setenv("QCODE_MODEL", "")
	t.Setenv("QCODE_THINKING", "")
	t.Setenv("QCODE_BASE_URL", "")
	t.Setenv("QCODE_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	opts := options{provider: "opencode-go", model: "default-model"}
	applyConfig(&opts, config.Config{
		Provider:         "chatgpt",
		Model:            "gpt-6-luna",
		Thinking:         "high",
		ProviderModels:   map[string]string{"opencode-go": "muse-spark-1.3-contributor", "chatgpt": "gpt-6-luna"},
		ProviderThinking: map[string]string{"opencode-go": "high"},
	}, map[string]bool{"provider": true})
	if opts.model != "muse-spark-1.3-contributor" || opts.thinking != "high" {
		t.Fatalf("remembered not applied: %+v", opts)
	}
	// Explicit model flag wins over remembered.
	opts = options{provider: "opencode-go", model: "flag-model"}
	applyConfig(&opts, config.Config{
		ProviderModels: map[string]string{"opencode-go": "muse-spark-1.3-contributor"},
	}, map[string]bool{"provider": true, "model": true})
	if opts.model != "flag-model" {
		t.Fatalf("flag model lost: %+v", opts)
	}
}

func TestApplyConfigSandboxPrecedence(t *testing.T) {
	enabled := true
	opts := options{}
	applyConfig(&opts, config.Config{Sandbox: &enabled}, nil)
	if !opts.sandbox {
		t.Fatal("sandbox config was not applied")
	}

	opts.sandbox = false
	applyConfig(&opts, config.Config{Sandbox: &enabled}, map[string]bool{"sandbox": true})
	if opts.sandbox {
		t.Fatal("sandbox config overrode explicit --sandbox=false")
	}
}

func TestContextWindowConfigPrecedence(t *testing.T) {
	t.Setenv("QCODE_PROVIDER", "")
	t.Setenv("QCODE_MODEL", "")
	capacity := 8192
	cfg := config.Config{Provider: "ollama", Model: "test", ContextWindow: &capacity}
	for _, tc := range []struct {
		name  string
		opts  options
		flags map[string]bool
		want  int
	}{
		{"config", options{}, nil, 8192},
		{"flag", options{contextWindow: 4096}, map[string]bool{"context-window": true}, 4096},
		{"automatic flag", options{}, map[string]bool{"context-window": true}, 0},
		{"different model", options{model: "other"}, map[string]bool{"model": true}, 0},
		{"different provider", options{provider: "openai"}, map[string]bool{"provider": true}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			applyConfig(&tc.opts, cfg, tc.flags)
			if tc.opts.contextWindow != tc.want {
				t.Fatalf("got %d want %d", tc.opts.contextWindow, tc.want)
			}
		})
	}
}

func TestAutoCompactConfigPrecedence(t *testing.T) {
	threshold := 70
	disabled := true
	cfg := config.Config{AutoCompactThreshold: &threshold, DisableAutoCompact: &disabled}
	opts := options{autoCompactThreshold: agent.DefaultAutoCompactThreshold}
	applyConfig(&opts, cfg, nil)
	if opts.autoCompactThreshold != 70 || !opts.disableAutoCompact {
		t.Fatalf("config = %+v", opts)
	}
	opts = options{autoCompactThreshold: agent.DefaultAutoCompactThreshold, disableAutoCompact: false}
	applyConfig(&opts, cfg, map[string]bool{"disable-auto-compact": true})
	if opts.disableAutoCompact {
		t.Fatal("explicit flag was overridden by config")
	}
}

func TestSearchBackendConfiguration(t *testing.T) {
	opts := options{provider: "ollama"}
	cfg := config.Config{Provider: "openai", WebSearch: config.WebSearch{Backend: "duckduckgo"}}
	applyConfig(&opts, cfg, map[string]bool{"provider": true})
	if opts.searchBackend != "duckduckgo" {
		t.Fatalf("backend = %q", opts.searchBackend)
	}
}

func TestLearningConfiguration(t *testing.T) {
	opts := options{learningBudget: 1200}
	applyConfig(&opts, config.Config{}, nil)
	if opts.learningBudget != 1200 {
		t.Fatal("missing configuration changed default")
	}
	zero := 0
	applyConfig(&opts, config.Config{Learning: config.Learning{ContextBudget: &zero}}, nil)
	if opts.learningBudget != 0 {
		t.Fatal("zero budget not applied")
	}
}

func TestSandboxCommandPathsConfigPrecedence(t *testing.T) {
	opts := options{}
	applyConfig(&opts, config.Config{SandboxCommandPaths: []string{"/opt/a", "/opt/b"}}, nil)
	if len(opts.sandboxCommandPaths) != 2 {
		t.Fatalf("config paths not applied: %q", opts.sandboxCommandPaths)
	}
	// Explicit flag wins over configuration.
	opts = options{sandboxCommandPaths: []string{"/flag/tools"}}
	applyConfig(&opts, config.Config{SandboxCommandPaths: []string{"/opt/a"}}, map[string]bool{"sandbox-command-path": true})
	if len(opts.sandboxCommandPaths) != 1 || opts.sandboxCommandPaths[0] != "/flag/tools" {
		t.Fatalf("flag did not override config: %q", opts.sandboxCommandPaths)
	}
	// Absent key leaves existing (flag) value alone and remains valid.
	opts = options{}
	applyConfig(&opts, config.Config{}, nil)
	if opts.sandboxCommandPaths != nil {
		t.Fatalf("missing key changed default: %q", opts.sandboxCommandPaths)
	}
}

func TestStartupSkillDataUnionsSelectedAndAutoload(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	for path, content := range map[string]string{
		"manual/manual/SKILL.md":    "# Manual\nManual body",
		"automatic/review/SKILL.md": "---\ndescription: Review code\n---\nReview body",
	} {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	summaries, bodies, err := startupSkillData(root, []string{"manual"}, []string{"automatic"}, nil, []string{"manual", "missing"}, []string{"manual"})
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 2 {
		t.Fatalf("summaries = %#v, want manual+review", summaries)
	}
	byName := map[string]prompt.SkillSummary{}
	for _, s := range summaries {
		byName[s.Name] = s
	}
	if !byName["manual"].AlwaysLoad || len(bodies) != 1 || bodies["manual"] == "" {
		t.Fatalf("manual should be always-loaded with body: %#v %v", byName["manual"], bodies)
	}
	if byName["review"].AlwaysLoad {
		t.Fatalf("review should stay lazy: %#v", byName["review"])
	}
	if !byName["review"].Autoload {
		t.Fatalf("review should keep autoload badge: %#v", byName["review"])
	}
	if byName["manual"].Autoload {
		t.Fatalf("explicit selected manual should not show autoload badge: %#v", byName["manual"])
	}
}

func TestStartupSkillDataWarnsOnAlwaysLoadDowngrade(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	oversized := strings.Repeat("x", 65*1024)
	for path, content := range map[string]string{
		".qcode/skills/good/SKILL.md": "# Good\nValid body",
		".qcode/skills/huge/SKILL.md": oversized,
	} {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	summaries, bodies, warnings, err := startupSkillDataWithWarnings(root, nil, nil, nil, []string{"good", "huge"}, []string{"good", "huge"})
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]prompt.SkillSummary{}
	for _, s := range summaries {
		byName[s.Name] = s
	}
	if !byName["good"].AlwaysLoad || bodies["good"] == "" {
		t.Fatalf("good skill should remain always-loaded: %+v", byName["good"])
	}
	if byName["huge"].AlwaysLoad || bodies["huge"] != "" {
		t.Fatalf("huge skill should downgrade to lazy: %+v", byName["huge"])
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "huge") {
		t.Fatalf("warnings = %v, want downgrade warning for huge", warnings)
	}
}

func TestWithWorkspaceArg(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{"no args", nil, []string{"--cwd", "/ws/b"}},
		{"replaces separate cwd", []string{"--cwd", "/ws/a"}, []string{"--cwd", "/ws/b"}},
		{"replaces equals cwd", []string{"--provider", "p", "--cwd=/ws/a"}, []string{"--provider", "p", "--cwd", "/ws/b"}},
		{"preserves other flags", []string{"--model", "m", "--sandbox", "--cwd", "/ws/a", "--max-steps", "9"}, []string{"--model", "m", "--sandbox", "--max-steps", "9", "--cwd", "/ws/b"}},
		{"value that looks positional", []string{"--model", "prompt", "--cwd", "/ws/a"}, []string{"--model", "prompt", "--cwd", "/ws/b"}},
		{"inserts before prompt positional", []string{"--provider", "p", "prompt", "hi"}, []string{"--provider", "p", "--cwd", "/ws/b", "prompt", "hi"}},
		{"inserts before terminator", []string{"--sandbox", "--"}, []string{"--sandbox", "--cwd", "/ws/b", "--"}},
		{"single dash cwd", []string{"-cwd", "/ws/a", "-model", "m"}, []string{"-model", "m", "--cwd", "/ws/b"}},
		{"repeated sandbox paths", []string{"--sandbox-command-path", "/a", "--sandbox-command-path=/b", "--cwd=/ws/a"}, []string{"--sandbox-command-path", "/a", "--sandbox-command-path=/b", "--cwd", "/ws/b"}},
		{"trailing cwd without value", []string{"--cwd"}, []string{"--cwd", "/ws/b"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := withWorkspaceArg(test.args, "/ws/b"); strings.Join(got, "\x00") != strings.Join(test.want, "\x00") {
				t.Fatalf("withWorkspaceArg(%q) = %q, want %q", test.args, got, test.want)
			}
		})
	}
}
