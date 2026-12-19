package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/term"

	"qcode/internal/agent"
	"qcode/internal/config"
	"qcode/internal/control"
	"qcode/internal/demo"
	"qcode/internal/learning"
	"qcode/internal/llm"
	"qcode/internal/mcpclient"
	"qcode/internal/memo"
	"qcode/internal/prompt"
	"qcode/internal/redaction"
	"qcode/internal/remote"
	"qcode/internal/session"
	"qcode/internal/settings"
	"qcode/internal/skills"
	"qcode/internal/tools"
	"qcode/internal/trace"
	"qcode/internal/tui"
	qcodeupdate "qcode/internal/update"
)

var version = "dev"

type options struct {
	learningBudget       int
	searchBackend        string
	provider             string
	model                string
	thinking             string
	explicitThinking     bool
	interactive          bool
	baseURL              string
	apiKey               string
	root                 string
	contextWindow        int
	autoCompactThreshold int
	disableAutoCompact   bool
	maxSteps             int
	agentTimeout         time.Duration
	jsonEvents           bool
	verbose              bool
	listProviders        bool
	updateModelMeta      bool
	showVersion          bool
	demo                 bool
	sandbox              bool
	sandboxCommandPaths  []string
	dangerSkipTLSVerify  bool
}

// sandboxCommandPathsFlag collects repeatable --sandbox-command-path values.
// When set, it overrides the merged sandbox_command_paths configuration.
type sandboxCommandPathsFlag []string

func (s *sandboxCommandPathsFlag) String() string {
	return strings.Join(*s, string(os.PathListSeparator))
}

func (s *sandboxCommandPathsFlag) Set(value string) error {
	*s = append(*s, value)
	return nil
}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "qcode:", err)
		os.Exit(1)
	}
}

// writeConfigDiagnostics reports skipped files; a fatal diagnostic is returned
// to the caller and printed separately by the CLI entry point.
func writeConfigDiagnostics(out io.Writer, diagnostics []error, fatal error) {
	for _, diagnostic := range diagnostics {
		if fatal != nil && errors.Is(diagnostic, fatal) {
			continue
		}
		fmt.Fprintln(out, "WARNING:", diagnostic, "Skipping file.")
	}
}

func run(arguments []string, stdin *os.File, stdout, stderr *os.File) (runErr error) {
	policy, _ := redaction.New(redaction.Config{}, redaction.EnvironmentValues())
	diagnosticsOut := &redaction.DiagnosticWriter{Policy: policy, Sink: redaction.Terminal, Out: stderr}
	defer func() { runErr = policy.Error(redaction.Terminal, runErr) }()
	if qcodeupdate.IsReplacementCommand(arguments) {
		return qcodeupdate.RunReplacement(arguments, stdout)
	}
	if len(arguments) > 0 && arguments[0] == "update" {
		err := qcodeupdate.Run(context.Background(), arguments[1:], qcodeupdate.Options{
			CurrentVersion: version,
			Stdout:         stdout,
			Stderr:         stderr,
		})
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	// Guide users of the retired login subcommand to setup.
	if len(arguments) > 0 && arguments[0] == "login" {
		return errors.New("the login subcommand was removed; run `qcode setup` and configure ChatGPT credentials")
	}
	if len(arguments) > 0 && arguments[0] == "config" {
		return runConfig(arguments[1:], stdout, diagnosticsOut)
	}
	if len(arguments) > 0 && arguments[0] == "setup" {
		isTerminal := term.IsTerminal(int(stdin.Fd())) && term.IsTerminal(int(stdout.Fd()))
		return runSetup(arguments[1:], stdin, stdout, diagnosticsOut, isTerminal)
	}
	var selectedSession *tui.SavedSessionSelection
	if len(arguments) > 0 && arguments[0] == "sessions" {
		selection, err := runSessions(arguments[1:], stdin, stdout, diagnosticsOut)
		if err != nil || selection == nil {
			return err
		}
		selectedSession = selection
		arguments = []string{"--cwd", selection.Workspace}
	}

	for {
		switchSelection, err := runInteractive(arguments, stdin, stdout, stderr, diagnosticsOut, selectedSession)
		if err != nil || switchSelection == nil {
			return err
		}
		selectedSession = switchSelection
		arguments = withWorkspaceArg(arguments, switchSelection.Workspace)
	}
}

// runInteractive runs one full pass of flag parsing through the terminal
// UI. It returns a non-nil selection only when /sessions asked to continue
// in another workspace, so the caller can rebuild the UI there.
func runInteractive(arguments []string, stdin, stdout, stderr *os.File, diagnosticsOut *redaction.DiagnosticWriter, selected *tui.SavedSessionSelection) (switchSelection *tui.SavedSessionSelection, runErr error) {
	policy, _ := redaction.New(redaction.Config{}, redaction.EnvironmentValues())
	diagnosticsOut.Policy = policy
	defer func() { runErr = policy.Error(redaction.Terminal, runErr) }()
	var redactionConfig redaction.Config
	var startupInput io.Reader = stdin
	if selected != nil {
		startupInput = selected.Input()
	}
	selectedSession := selected

	opts := options{learningBudget: learning.DefaultBudget, autoCompactThreshold: agent.DefaultAutoCompactThreshold}
	var configPaths []string
	var configuredSkillPaths []string
	var configuredAutoloadPaths []string
	var configuredAlwaysAutoloadPaths []string
	var configuredSelectedSkills []string
	var configuredSelectedAlwaysSkills []string
	var loadedConfig config.Config
	var sandboxCommandPathFlags sandboxCommandPathsFlag
	flags := flag.NewFlagSet("qcode", flag.ContinueOnError)
	flags.SetOutput(diagnosticsOut)
	flags.StringVar(&opts.provider, "provider", env("QCODE_PROVIDER", "ollama"), "LLM provider kind (including ollama-cloud) or configured instance name")
	flags.StringVar(&opts.model, "model", env("QCODE_MODEL", "qwen2.5-coder:7b"), "model identifier (Ollama Cloud has no default)")
	flags.StringVar(&opts.thinking, "thinking", os.Getenv("QCODE_THINKING"), "thinking level for a model that supports it (for example: low, high, max, off)")
	flags.StringVar(&opts.baseURL, "base-url", os.Getenv("QCODE_BASE_URL"), "provider API base URL")
	flags.StringVar(&opts.apiKey, "api-key", os.Getenv("QCODE_API_KEY"), "API key (prefer QCODE_API_KEY or the provider-specific environment variable)")
	flags.StringVar(&opts.root, "cwd", ".", "workspace root")
	flags.IntVar(&opts.contextWindow, "context-window", 0, "model context capacity in tokens for status display (0: automatic)")
	flags.BoolVar(&opts.disableAutoCompact, "disable-auto-compact", false, "disable automatic conversation compaction")
	flags.IntVar(&opts.maxSteps, "max-steps", 32, "maximum model turns per request")
	flags.DurationVar(&opts.agentTimeout, "agent-timeout", agent.DefaultConsultationTimeout, "time allowed for agent consultations, including queue time")
	flags.BoolVar(&opts.jsonEvents, "json-events", false, "emit action events as JSON Lines")
	flags.BoolVar(&opts.verbose, "verbose", false, "one-shot mode: print trace and activity events on stderr (hidden by default)")
	flags.BoolVar(&opts.listProviders, "list-providers", false, "list built-in providers and configured instances")
	flags.BoolVar(&opts.updateModelMeta, "update-model-meta", false, "refresh thinking choices and context limits from Models.dev and exit")
	flags.BoolVar(&opts.showVersion, "version", false, "print version")
	flags.BoolVar(&opts.demo, "demo", false, "run without an LLM or real tool execution")
	flags.BoolVar(&opts.sandbox, "sandbox", false, "isolate tools with bubblewrap (Linux only)")
	flags.Var(&sandboxCommandPathFlags, "sandbox-command-path", "trusted executable directory to mount read-only in the sandbox and prepend to PATH (repeatable, overrides sandbox_command_paths)")
	flags.Lookup("api-key").DefValue = ""
	flags.BoolVar(&opts.dangerSkipTLSVerify, "danger-skip-tls-verify", false, "skip TLS certificate verification (insecure)")
	flags.Usage = func() {
		fmt.Fprintf(diagnosticsOut, "Usage: qcode [options]\n       qcode [options] prompt \"message\"\n       qcode [options] prompt < prompt.txt\n       qcode sessions\n\nWithout a subcommand, qcode starts its terminal UI.\nFor a one-shot run, pass one quoted message or pipe input to the prompt subcommand.\nUse 'qcode sessions' to manage saved sessions across workspaces.\nUse 'qcode setup' to configure providers, including ChatGPT sign-in.\nUse 'qcode update' to install the latest release.\nUse 'qcode config check [--json]' to validate config files with fix suggestions.\n\nOptions:\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(arguments); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, nil
		}
		return nil, err
	}
	args := flags.Args()
	interactive := len(args) == 0
	const promptUsage = "usage: qcode [options] prompt \"message\"  (or pipe input to qcode prompt)"
	if !interactive && args[0] != "prompt" {
		return nil, errors.New("unexpected positional argument. Use `qcode prompt \"message\"` for one-shot mode")
	}
	if len(args) > 2 {
		return nil, errors.New(promptUsage)
	}
	if opts.contextWindow < 0 {
		return nil, fmt.Errorf("context-window must be non-negative")
	}
	if opts.verbose && opts.jsonEvents {
		return nil, errors.New("--verbose and --json-events cannot be combined")
	}
	if opts.showVersion {
		fmt.Fprintln(stdout, version)
		return nil, nil
	}
	if opts.listProviders {
		cfg, _, diagnostics, err := config.Load()
		policy.RegisterSecrets(cfg.Secrets()...)
		writeConfigDiagnostics(diagnosticsOut, diagnostics, err)
		if err != nil {
			return nil, err
		}
		return nil, listConfiguredProviders(stdout, cfg, policy)
	}
	if interactive && !opts.updateModelMeta && (!term.IsTerminal(int(stdin.Fd())) || !term.IsTerminal(int(stdout.Fd()))) {
		return nil, errors.New("interactive mode requires a terminal. Use `qcode prompt` for one-shot mode")
	}
	if !opts.demo {
		cfg, inspectedPaths, diagnostics, err := config.Load()
		policy.RegisterSecrets(cfg.Secrets()...)
		writeConfigDiagnostics(diagnosticsOut, diagnostics, err)
		if err != nil {
			return nil, err
		}
		loadedConfig = cfg
		configPaths = inspectedPaths
		configuredSkillPaths = append([]string(nil), cfg.Skills.Paths...)
		lazyAutoload, alwaysAutoload := cfg.Skills.AutoloadPathsByMode()
		// Legacy autoload_paths entries are lazy; merge both forms.
		configuredAutoloadPaths = append(append([]string(nil), lazyAutoload...), alwaysAutoload...)
		configuredAlwaysAutoloadPaths = append([]string(nil), alwaysAutoload...)
		configuredSelectedSkills, configuredSelectedAlwaysSkills = cfg.Skills.NormalizedSelection()
		redactionConfig = cfg.Redaction
		setFlags := make(map[string]bool)
		flags.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })
		if setFlags["sandbox-command-path"] {
			opts.sandboxCommandPaths = append([]string(nil), sandboxCommandPathFlags...)
		}
		applyConfig(&opts, cfg, setFlags)
		if err := enforceStartupConfigCheck(diagnosticsOut, startupInput, stdin, stdout, stderr, opts.jsonEvents, opts.provider, opts.apiKey); err != nil {
			return nil, err
		}
	} else if len(sandboxCommandPathFlags) > 0 {
		opts.sandboxCommandPaths = append([]string(nil), sandboxCommandPathFlags...)
	}
	policy, err := redaction.New(redactionConfig, append(append(redaction.EnvironmentValues(), loadedConfig.Secrets()...), opts.apiKey))
	if err != nil {
		return nil, err
	}
	diagnosticsOut.Policy = policy
	if opts.updateModelMeta {
		kind, err := resolveProviderKind(loadedConfig, opts.provider)
		if err != nil {
			return nil, err
		}
		if kind != "openai" && kind != "opencode-go" && kind != "gemini" {
			return nil, errors.New("--update-model-meta requires --provider openai, opencode-go, or gemini")
		}
		cachePath, err := llm.ProviderModelMetaCachePath(kind)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		meta, err := llm.RefreshProviderModelMeta(ctx, cachePath, kind, nil)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(stdout, "Updated %s thinking metadata and context limits (%d models).\n", opts.provider, len(meta.Models))
		return nil, nil
	}
	if !opts.demo && providerKind(loadedConfig, opts.provider) == llm.OllamaCloudKind && strings.TrimSpace(opts.model) == "" {
		return nil, fmt.Errorf("provider %s requires a model: pass --model, set QCODE_MODEL, or select a model in `qcode setup`", opts.provider)
	}
	if !opts.demo && opts.model == "" {
		return nil, errors.New("model must not be empty")
	}
	if opts.agentTimeout <= 0 {
		return nil, errors.New("agent-timeout must be a positive duration")
	}

	var promptText string
	switch len(args) {
	case 2:
		promptText = strings.TrimSpace(args[1])
		if promptText == "" {
			return nil, errors.New("prompt message must not be empty")
		}
	case 1:
		stat, err := stdin.Stat()
		if err != nil {
			return nil, err
		}
		if stat.Mode()&os.ModeCharDevice != 0 {
			return nil, errors.New(promptUsage)
		}
		data, err := io.ReadAll(stdin)
		if err != nil {
			return nil, err
		}
		promptText = strings.TrimSpace(string(data))
		if promptText == "" {
			return nil, errors.New("stdin contained no prompt")
		}
	}

	root, err := filepath.Abs(opts.root)
	if err != nil {
		return nil, err
	}
	questionsAvailable := interactive && !opts.jsonEvents
	protectedPaths := append([]string(nil), configPaths...)
	var sandboxCommandPaths []string
	if opts.sandbox && !opts.demo {
		resolved, warnings := tools.ResolveSandboxCommandPaths(opts.sandboxCommandPaths, protectedPaths)
		for _, warning := range warnings {
			fmt.Fprintln(diagnosticsOut, "WARNING:", warning)
		}
		sandboxCommandPaths = resolved
	}
	sandboxActive := false
	sandboxPath := ""
	sandboxNotice := ""
	sandboxChoice := false
	if opts.sandbox && !opts.demo {
		if tools.WorkspaceExposesHome(root) {
			sandboxNotice = "Sandbox disabled: the selected workspace contains your home directory and would expose its secrets."
			sandboxChoice = interactive
		} else if checkedPath, checkErr := tools.CheckSandbox(root, false, sandboxCommandPaths...); checkErr != nil {
			sandboxNotice = "Sandbox unavailable: " + checkErr.Error()
			sandboxChoice = interactive
		} else {
			sandboxActive = true
			sandboxPath = checkedPath
			sandboxNotice = "Sandbox enabled: only approved folders can be changed; home is hidden; web tools start disabled. Enabling either web tool allows networking for web tools and shell commands; disabling both blocks it."
		}
		if !sandboxActive && !interactive {
			fmt.Fprintln(diagnosticsOut, "WARNING:", sandboxNotice, "Continuing without sandbox.")
		}
	}
	// Interactive sessions redraw the screen immediately, so pre-UI warnings
	// would be covered. Keep them for the TUI to show below the header logo.
	var startupWarnings []string
	reportStartupWarning := func(message string) {
		if interactive {
			startupWarnings = append(startupWarnings, message)
			return
		}
		fmt.Fprintln(diagnosticsOut, message)
	}
	allSkillPaths := append(append([]string(nil), configuredSkillPaths...), configuredAutoloadPaths...)
	var autoloadSkills []prompt.SkillSummary
	var autoloadAlwaysBodies map[string]string
	if len(configuredAutoloadPaths) > 0 || len(configuredSelectedSkills) > 0 {
		loaded, alwaysBodies, skillWarnings, discoverErr := startupSkillDataWithWarnings(root, configuredSkillPaths, configuredAutoloadPaths, configuredAlwaysAutoloadPaths, configuredSelectedSkills, configuredSelectedAlwaysSkills)
		if discoverErr != nil {
			fmt.Fprintln(diagnosticsOut, "WARNING: cannot autoload skills:", discoverErr)
		} else {
			autoloadSkills = loaded
			autoloadAlwaysBodies = alwaysBodies
			for _, warning := range skillWarnings {
				reportStartupWarning(warning)
			}
			for _, name := range configuredSelectedSkills {
				found := false
				for _, summary := range autoloadSkills {
					if summary.Name == name {
						found = true
						break
					}
				}
				if !found {
					fmt.Fprintln(diagnosticsOut, "WARNING: configured skill selection not found, skipping:", name)
				}
			}
		}
	}
	skillSelection := skills.NewLazySelection(root, allSkillPaths...)
	skillSelection.SetSelection(skillNames(autoloadSkills), skillAlwaysNames(autoloadSkills))
	var mcpManager *mcpclient.Manager
	if sandboxActive && len(loadedConfig.MCPServers) > 0 {
		fmt.Fprintln(diagnosticsOut, "WARNING: MCP servers are disabled in sandbox mode")
	} else if !opts.demo && len(loadedConfig.MCPServers) > 0 {
		mcpManager = mcpclient.New(loadedConfig.MCPServers, root, diagnosticsOut)
		defer mcpManager.Close()
	}
	registry, err := tools.NewWithOptions(root, tools.Options{MCP: mcpManager, Sandbox: sandboxActive, BubblewrapPath: sandboxPath, ProtectedPaths: protectedPaths, SandboxCommandPaths: sandboxCommandPaths, Skills: skillSelection, SearchBackend: opts.searchBackend, InsecureSkipTLSVerify: opts.dangerSkipTLSVerify})
	if err != nil {
		return nil, err
	}
	providers := &providerBuilder{config: loadedConfig, launchProvider: opts.provider,
		launch: llm.Config{BaseURL: opts.baseURL, APIKey: opts.apiKey, InsecureSkipVerify: opts.dangerSkipTLSVerify},
		policy: policy, warnings: diagnosticsOut}
	var provider llm.Provider
	var toolset agent.Toolset = registry
	if opts.demo {
		session := demo.New(registry.Schemas())
		provider = session.Provider
		toolset = session.Tools
		opts.provider = provider.Name()
		opts.model = demo.Model
	} else {
		prepared, prepareErr := providers.prepareWithThinking(context.Background(), opts.provider, nil, opts.model, opts.thinking)
		if prepareErr != nil {
			return nil, prepareErr
		}
		provider = prepared.Provider
		if llm.Kind(provider) == llm.OllamaCloudKind {
			opts.baseURL = prepared.Endpoint
			if !thinkingAllowed(provider.(llm.ThinkingProvider).ThinkingCapability(opts.model), opts.thinking) {
				if opts.explicitThinking {
					return nil, fmt.Errorf("Ollama Cloud model %q does not advertise thinking level %q; omit --thinking (or QCODE_THINKING) to use the model default", opts.model, opts.thinking)
				}
				reportStartupWarning("WARNING: saved Ollama Cloud thinking level is unavailable; using the model default")
				opts.thinking = ""
			}
		} else if llm.Kind(provider) == "ollama" && !opts.explicitThinking && opts.thinking != "" {
			if tp, ok := provider.(llm.ThinkingProvider); ok && !thinkingAllowed(tp.ThinkingCapability(opts.model), opts.thinking) {
				reportStartupWarning("WARNING: saved Ollama thinking level is unavailable; using the model default")
				opts.thinking = ""
			}
		}
		if prepared.MissingThinkingMeta && opts.thinking != "" {
			reportStartupWarning("WARNING: ignoring configured thinking level because no choices are available")
			opts.thinking = ""
		}
	}
	var learningStore learning.Store
	var memoStore *memo.FileStore
	if !opts.demo {
		dir, err := learning.DefaultDirectory()
		if err != nil {
			fmt.Fprintln(diagnosticsOut, "Learning unavailable:", err)
		} else {
			learningStore = learning.New(dir, func(message string) { fmt.Fprintln(diagnosticsOut, "Learning warning:", message) })
		}
		memoDir, err := memo.DefaultDirectory()
		if err != nil {
			fmt.Fprintln(diagnosticsOut, "Memos unavailable:", err)
		} else {
			memoStore = memo.New(memoDir, func(message string) { fmt.Fprintln(diagnosticsOut, "Memo warning:", message) })
		}
	}
	system := prompt.System
	if !interactive {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		var parallel settings.Parallelism
		if loadedConfig.Parallel != nil {
			parallel.Set(*loadedConfig.Parallel)
		}
		initial := agent.InitialSettings{Thinking: opts.thinking, Skills: autoloadSkills, AlwaysContents: autoloadAlwaysBodies, Parallel: &parallel}
		return nil, runOneShot(ctx, promptText, provider, opts.model, toolset, stderr, stdout, opts.jsonEvents, opts.verbose, opts.maxSteps, system, learningStore, opts.learningBudget, initial, policy)
	}

	if opts.verbose {
		fmt.Fprintln(diagnosticsOut, "note: --verbose only affects one-shot mode; the interactive UI ignores it")
	}

	// Terminal output must go through term.Terminal so asynchronous-looking stream
	// updates do not corrupt the editable input line.
	var ui *tui.UI
	if selectedSession != nil {
		ui = selectedSession.NewUI(stdin, stdout, opts.provider, opts.model)
	} else {
		ui = tui.New(stdin, stdout, nil, opts.provider, opts.model, root)
	}
	if err := applyStartupPreferences(ui, opts, providers); err != nil {
		return nil, err
	}
	services := startupUIServices{
		loadSkills: func() ([]prompt.SkillSummary, error) {
			return skillCatalogData(root, allSkillPaths, configuredAutoloadPaths, configuredAlwaysAutoloadPaths)
		},
		loadSkillBodies: func(names []string) (map[string]string, error) {
			return skillBodiesData(root, allSkillPaths, names)
		},
		skillLocations: skills.Locations(root, allSkillPaths...),
		memoStore:      memoStore,
	}
	if !opts.demo {
		writer, err := config.NewRuntimePreferenceWriter()
		if err != nil {
			fmt.Fprintln(diagnosticsOut, "WARNING: runtime preferences unavailable:", err)
		} else {
			writer.SetLegacyConfig(loadedConfig)
			services.preferences = writer
		}
	}
	services.attach(ui)
	if opts.demo {
		ui.SetDemoPromptScript(demo.InteractivePrompts(), demo.InteractivePromptDelay, demo.InteractiveQueueDelay)
	}
	if len(startupWarnings) > 0 {
		ui.SetStartupWarnings(startupWarnings)
	}
	if sandboxNotice != "" {
		ui.SetStartupNotice(sandboxNotice, sandboxChoice)
	}
	host := control.NewHost(context.Background(), agent.DefaultMaxAgents)
	defer host.Shutdown()
	host.SetAllowedAgentModels(loadedConfig.NormalizedAllowedAgentModels())
	ui.SetAgentManager(host)
	remoteControl := remote.New(ui)
	defer remoteControl.Stop()
	ui.SetRemoteService(remoteControl)
	mainRegistry := registry
	mainProvider := provider
	mainToolset := toolset
	mainSelection := skillSelection
	configureFactory := func(views tui.AgentViewTarget, host *control.Host, saved map[string]agent.SavedState) {
		host.SetProviderResolver(func(ctx context.Context, name string, endpoint *string) (llm.Provider, string, error) {
			p, err := providers.prepare(ctx, name, endpoint)
			return p.Provider, p.Endpoint, err
		})
		_ = host.SetConsultationTimeout(opts.agentTimeout)
		create := func(id, name, model string, isMain bool, selected *agent.CreationBackend) (*agent.Agent, error) {
			currentProvider := mainProvider
			currentToolset := mainToolset
			currentRegistry := mainRegistry
			currentSelection := mainSelection
			currentEndpoint := opts.baseURL
			if !isMain || saved != nil || selected != nil {
				currentSelection = skills.NewLazySelection(root, allSkillPaths...)
				createdRegistry, createErr := tools.NewWithOptions(root, tools.Options{MCP: mcpManager, Sandbox: sandboxActive, BubblewrapPath: sandboxPath, ProtectedPaths: protectedPaths, SandboxCommandPaths: sandboxCommandPaths, Skills: currentSelection, SearchBackend: opts.searchBackend, InsecureSkipTLSVerify: opts.dangerSkipTLSVerify})
				if createErr != nil {
					return nil, createErr
				}
				currentRegistry = createdRegistry
				if opts.demo {
					session := demo.New(createdRegistry.Schemas())
					currentProvider = session.Provider
					currentToolset = session.Tools
				} else {
					backend := agent.CreationBackend{Provider: opts.provider, Endpoint: opts.baseURL}
					if selected != nil {
						backend = *selected
					} else if state, ok := saved[id]; ok {
						backend = agent.CreationBackend{Provider: state.Provider, Endpoint: state.Endpoint}
					} else if !isMain {
						var backendErr error
						backend, backendErr = host.Backend("main")
						if backendErr != nil {
							return nil, backendErr
						}
					}
					creationCtx := backend.Context
					if creationCtx == nil {
						creationCtx = context.Background()
					}
					endpoint := &backend.Endpoint
					if backend.ResolveProfile {
						endpoint = nil
					}
					restoreThinking := ""
					if state, ok := saved[id]; ok {
						restoreThinking = state.Thinking
					}
					prepared, providerErr := providers.prepareWithThinking(creationCtx, backend.Provider, endpoint, model, restoreThinking)
					if providerErr != nil {
						return nil, providerErr
					}
					currentEndpoint = prepared.Endpoint
					currentProvider = prepared.Provider
					if selected != nil {
						if lister, ok := currentProvider.(llm.ModelLister); ok {
							lookup, cancel := context.WithTimeout(creationCtx, 30*time.Second)
							_, discoveryErr := lister.Models(lookup)
							cancel()
							if discoveryErr != nil {
								return nil, discoveryErr
							}
						}
					}
					if validator, ok := currentProvider.(llm.ModelValidator); ok {
						if err := validator.ValidateModel(model); err != nil {
							return nil, err
						}
					}
					currentToolset = createdRegistry
				}
			}
			display, response := views.AddAgentView(id, currentProvider.Name(), model)
			wrappedTools := host.WrapToolset(id, currentToolset, isMain)
			logger := trace.NewAnimated(display, opts.jsonEvents)
			logger.SetColor(tui.ColorEnabled(stdout))
			logger.SetWidth(tui.OutputWidth(stdout))
			initial := agent.InitialSettings{Parallel: &ui.Parallel}
			if saved == nil {
				initial.Skills, initial.AlwaysContents = autoloadSkills, autoloadAlwaysBodies
				if isMain && selected == nil {
					initial.Thinking = opts.thinking
				}
			}
			runner, err := agent.NewConfigured(currentProvider, model, wrappedTools, logger, response, opts.maxSteps, system, initial)
			if err != nil {
				views.RemoveAgentView(id)
				return nil, err
			}
			runner.SetCreationRollback(func() { views.RemoveAgentView(id) })
			runner.SetRedaction(policy)
			runner.SetInteractiveAvailable(questionsAvailable)
			if saved == nil {
				runner.SetInteractiveMode(opts.interactive)
			}
			if isMain {
				runner.SetAutoreviewEnabled(ui.AutoreviewEnabled())
			}
			if saved == nil && len(autoloadSkills) > 0 {
				currentSelection.SetSelection(skillNames(autoloadSkills), skillAlwaysNames(autoloadSkills))
			}
			runner.SetVerbose(ui.VerboseEnabled())
			runner.SetQuestioner(ui.AgentQuestioner(id))
			runner.SetTaskIndicator(false)
			runner.SetLearning(learningStore, opts.learningBudget)
			if isMain && saved == nil && selected == nil {
				runner.SetContextWindow(opts.contextWindow)
			}
			runner.SetAutoCompact(!opts.disableAutoCompact, opts.autoCompactThreshold)
			runner.SetEndpoint(currentEndpoint)
			views.SetAgentSkillHandler(id, func(names, always []string) {
				currentSelection.SetSelection(names, always)
			})
			if sandboxActive {
				currentRegistry.SetDirectoryApprover(ui.AgentDirectoryApprover(id))
			}
			return runner, nil
		}
		host.SetFactory(func(id, name, model string, main bool) (*agent.Agent, error) {
			return create(id, name, model, main, nil)
		})
		host.SetProviderFactory(func(id, name, model string, main bool, backend agent.CreationBackend) (*agent.Agent, error) {
			return create(id, name, model, main, &backend)
		})
	}
	configureFactory(ui, host, nil)
	if _, err := host.CreateMain(opts.model); err != nil {
		return nil, err
	}
	if opts.demo {
		// Seed the scripted collaborator so the demo's delegate_task call
		// exercises a successful background coordination event.
		if _, err := host.Create(opts.model); err != nil {
			return nil, err
		}
	}
	runner, _ := host.Agent("main")
	ui.SetRunner(runner)
	if !opts.demo {
		directory, err := session.DefaultDirectory()
		if err != nil {
			return nil, err
		}
		store, err := session.Open(directory, root)
		if err != nil {
			return nil, err
		}
		store.SetSnapshotFilter(func(snap session.Snapshot) (session.Snapshot, error) { return filterSessionSnapshot(policy, snap) })
		catalog := session.NewCatalog(directory, func(snap session.Snapshot) (session.Snapshot, error) { return filterSessionSnapshot(policy, snap) }, func(name string) string { return policy.Text(redaction.Persistence, name) })
		ui.SetSessionCatalog(catalog)
		sessionFactory := func(views tui.AgentViewTarget) control.SessionHostFactory {
			return func(saved map[string]agent.SavedState) *control.Host {
				replacement := control.NewHost(context.Background(), agent.DefaultMaxAgents)
				replacement.SetAllowedAgentModels(loadedConfig.NormalizedAllowedAgentModels())
				configureFactory(views, replacement, saved)
				return replacement
			}
		}
		if err := ui.EnableSessions(store, tui.SessionBuilders{
			Restore: func(views tui.AgentViewTarget, snap session.Snapshot) (tui.AgentController, error) {
				host, err := sessionFactory(views).Restore(snap)
				if err != nil {
					return nil, err
				}
				return host, nil
			},
			Fresh: func(views tui.AgentViewTarget, main session.SavedAgent) (tui.AgentController, error) {
				host, err := sessionFactory(views).Fresh(main)
				if err != nil {
					return nil, err
				}
				return host, nil
			},
		}); err != nil {
			return nil, err
		}
	}
	err = ui.Run(context.Background())
	switchRequested := ui.HasPendingSessionSwitch()
	if selection := ui.TakeSessionSwitch(); selection != nil {
		return selection, nil
	}
	if switchRequested && ui.SessionSaveFailed() {
		return nil, fmt.Errorf("cannot switch sessions: failed to save the current session")
	}
	return nil, err
}

// withWorkspaceArg rewrites the launch --cwd for the next interactive pass:
// flag tokens are scanned (stopping at the first positional argument or
// "--"), any existing --cwd value is dropped, and the new workspace is
// appended to the flag segment so every other launch flag is preserved.
func withWorkspaceArg(args []string, workspace string) []string {
	out := make([]string, 0, len(args)+2)
	i := 0
	for ; i < len(args); i++ {
		arg := args[i]
		if arg == "--" || len(arg) < 2 || arg[0] != '-' {
			break
		}
		name := strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-")
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			if name[:eq] != "cwd" {
				out = append(out, arg)
			}
			continue
		}
		if name == "cwd" {
			if i+1 < len(args) {
				i++ // Drop the flag and its value.
			}
			continue
		}
		out = append(out, arg)
		if launchFlagTakesValue(name) && i+1 < len(args) {
			i++
			out = append(out, args[i])
		}
	}
	out = append(out, "--cwd", workspace)
	out = append(out, args[i:]...)
	return out
}

// launchFlagTakesValue names the non-boolean flags defined by runInteractive,
// so their values are not mistaken for the first positional argument.
func launchFlagTakesValue(name string) bool {
	switch name {
	case "provider", "model", "thinking", "base-url", "api-key", "cwd",
		"context-window", "max-steps", "agent-timeout", "sandbox-command-path":
		return true
	}
	return false
}

// runOneShot parameter order mirrors the flag definitions: jsonEvents then
// verbose. The two are mutually exclusive and rejected during flag validation.
// Trace and activity events are hidden unless verbose is set.
func runOneShot(ctx context.Context, promptText string, provider llm.Provider, model string, toolset agent.Toolset, stderr, stdout *os.File, jsonEvents bool, verbose bool, maxSteps int, system string, learningStore learning.Store, learningBudget int, initial agent.InitialSettings, policies ...*redaction.Policy) error {
	var policy *redaction.Policy
	if len(policies) > 0 {
		policy = policies[0]
	}
	host := control.NewHost(ctx, 1)
	defer host.Shutdown()
	host.SetFactory(func(id, name, model string, main bool) (*agent.Agent, error) {
		logger := newTraceLogger(stderr, jsonEvents, verbose)
		responseWriter := newResponseWriter(stdout)
		responseWriter.SetRedaction(policy)

		runner, err := agent.NewConfigured(provider, model, toolset, logger, responseWriter, maxSteps, system, initial)
		if err != nil {
			return nil, err
		}
		runner.SetRedaction(policy)
		runner.SetInteractiveAvailable(false)
		runner.SetLearning(learningStore, learningBudget)
		return runner, nil
	})
	if _, err := host.CreateMain(model); err != nil {
		return err
	}
	_, err := host.SubmitAndWait(ctx, "main", promptText)
	return err
}

func skillSummaries(catalog *skills.Catalog) []prompt.SkillSummary {
	return summariesForSkills(catalog.Skills())
}

func summariesForSkills(available []skills.Skill) []prompt.SkillSummary {
	summaries := make([]prompt.SkillSummary, len(available))
	for i, skill := range available {
		summaries[i] = prompt.SkillSummary{Name: skill.Name, Description: skill.Description, SizeBytes: skill.SizeBytes}
	}
	return summaries
}

func skillNames(summaries []prompt.SkillSummary) []string {
	names := make([]string, len(summaries))
	for i, skill := range summaries {
		names[i] = skill.Name
	}
	return names
}

func skillAlwaysNames(summaries []prompt.SkillSummary) []string {
	var names []string
	for _, skill := range summaries {
		if skill.AlwaysLoad {
			names = append(names, skill.Name)
		}
	}
	return names
}

func markAutoloadFlags(summaries []prompt.SkillSummary, catalog *skills.Catalog, autoloadPaths, alwaysPaths []string) []prompt.SkillSummary {
	autoloadSet := map[string]bool{}
	if catalog != nil {
		for _, skill := range catalog.SkillsInPaths(autoloadPaths...) {
			autoloadSet[skill.Name] = true
		}
	}
	alwaysSet := map[string]bool{}
	if catalog != nil {
		for _, skill := range catalog.SkillsInPaths(alwaysPaths...) {
			alwaysSet[skill.Name] = true
		}
	}
	for i, summary := range summaries {
		if autoloadSet[summary.Name] {
			summaries[i].Autoload = true
		}
		if alwaysSet[summary.Name] {
			summaries[i].Autoload = true
			summaries[i].AlwaysLoad = true
		}
	}
	return summaries
}

func skillCatalogData(root string, customPaths, autoloadPaths, alwaysPaths []string) ([]prompt.SkillSummary, error) {
	catalog, err := skills.Discover(root, customPaths...)
	if err != nil {
		return nil, err
	}
	summaries := skillSummaries(catalog)
	return markAutoloadFlags(summaries, catalog, autoloadPaths, alwaysPaths), nil
}

func skillBodiesData(root string, customPaths, names []string) (map[string]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	catalog, err := skills.Discover(root, customPaths...)
	if err != nil {
		return nil, err
	}
	bodies := make(map[string]string, len(names))
	for _, name := range names {
		body, err := catalog.Load(name)
		if err != nil {
			return nil, err
		}
		bodies[name] = body
	}
	return bodies, nil
}

func autoloadSkillData(root string, configuredPaths, autoloadPaths, alwaysPaths []string) ([]prompt.SkillSummary, map[string]string, error) {
	allPaths := append(append([]string(nil), configuredPaths...), autoloadPaths...)
	catalog, err := skills.Discover(root, allPaths...)
	if err != nil {
		return nil, nil, err
	}
	autoloaded := catalog.SkillsInPaths(autoloadPaths...)
	summaries := summariesForSkills(autoloaded)
	summaries = markAutoloadFlags(summaries, catalog, autoloadPaths, alwaysPaths)
	bodies := make(map[string]string)
	for i, summary := range summaries {
		if !summary.AlwaysLoad {
			continue
		}
		body, err := catalog.Load(summary.Name)
		if err != nil {
			// Warn-and-fallback to lazy on oversize or read errors.
			summaries[i].AlwaysLoad = false
			continue
		}
		bodies[summary.Name] = body
	}
	return summaries, bodies, nil
}

func startupSkillData(root string, configuredPaths, autoloadPaths, alwaysPaths, selected, selectedAlways []string) ([]prompt.SkillSummary, map[string]string, error) {
	summaries, bodies, _, err := startupSkillDataWithWarnings(root, configuredPaths, autoloadPaths, alwaysPaths, selected, selectedAlways)
	return summaries, bodies, err
}

func startupSkillDataWithWarnings(root string, configuredPaths, autoloadPaths, alwaysPaths, selected, selectedAlways []string) ([]prompt.SkillSummary, map[string]string, []string, error) {
	allPaths := append(append([]string(nil), configuredPaths...), autoloadPaths...)
	catalog, err := skills.Discover(root, allPaths...)
	if err != nil {
		return nil, nil, nil, err
	}
	byName := map[string]skills.Skill{}
	for _, skill := range catalog.Skills() {
		byName[skill.Name] = skill
	}
	autoloadSet := map[string]bool{}
	for _, skill := range catalog.SkillsInPaths(autoloadPaths...) {
		autoloadSet[skill.Name] = true
	}
	alwaysAutoloadSet := map[string]bool{}
	for _, skill := range catalog.SkillsInPaths(alwaysPaths...) {
		alwaysAutoloadSet[skill.Name] = true
	}
	selectedSet := map[string]bool{}
	for _, name := range selected {
		if _, ok := byName[name]; ok {
			selectedSet[name] = true
		}
	}
	selectedAlwaysSet := map[string]bool{}
	for _, name := range selectedAlways {
		if _, ok := byName[name]; ok {
			selectedAlwaysSet[name] = true
			selectedSet[name] = true
		}
	}
	var summaries []prompt.SkillSummary
	for _, skill := range catalog.Skills() {
		if !autoloadSet[skill.Name] && !selectedSet[skill.Name] {
			continue
		}
		summary := prompt.SkillSummary{Name: skill.Name, Description: skill.Description, SizeBytes: skill.SizeBytes}
		if autoloadSet[skill.Name] || alwaysAutoloadSet[skill.Name] {
			summary.Autoload = true
		}
		if alwaysAutoloadSet[skill.Name] || selectedAlwaysSet[skill.Name] {
			summary.AlwaysLoad = true
		}
		summaries = append(summaries, summary)
	}
	bodies := make(map[string]string)
	var warnings []string
	for i, summary := range summaries {
		if !summary.AlwaysLoad {
			continue
		}
		body, err := catalog.Load(summary.Name)
		if err != nil {
			summaries[i].AlwaysLoad = false
			warnings = append(warnings, fmt.Sprintf("WARNING: always-load skill %q failed to load (%v); keeping it lazy", summary.Name, err))
			continue
		}
		bodies[summary.Name] = body
	}
	return summaries, bodies, warnings, nil
}

func applyConfig(opts *options, cfg config.Config, setFlags map[string]bool) {
	if cfg.Interactive != nil {
		opts.interactive = *cfg.Interactive
	}
	if !setFlags["agent-timeout"] && cfg.AgentTimeout != nil {
		opts.agentTimeout, _ = time.ParseDuration(*cfg.AgentTimeout) // Validated by config.Load.
	}
	opts.searchBackend = cfg.WebSearch.Backend
	if cfg.Learning.ContextBudget != nil {
		opts.learningBudget = *cfg.Learning.ContextBudget
	}
	if !setFlags["provider"] && os.Getenv("QCODE_PROVIDER") == "" && cfg.Provider != "" {
		opts.provider = cfg.Provider
	}
	// A model, base URL, and API key describe the configured provider. Do not
	// carry them over when a higher-precedence source selects another provider.
	// They can still be supplied explicitly through their own flag or env var.
	// Converged precedence for model/thinking: [providers.<name>] model/thinking
	// first, then the deprecated provider_models/provider_thinking memory, then
	// deprecated root model/thinking when the root provider matches.
	cloud := providerKind(cfg, opts.provider) == llm.OllamaCloudKind
	providerConfigApplies := cfg.Provider == opts.provider || (cfg.Provider == "" && !cloud)
	if !setFlags["model"] && os.Getenv("QCODE_MODEL") == "" {
		if profileModel, _, ok := cfg.ProviderModel(opts.provider); ok {
			opts.model = profileModel
		} else if rememberedModel, _, ok := cfg.RememberedProviderModel(opts.provider); ok {
			opts.model = rememberedModel
		} else if providerConfigApplies && cfg.Model != "" {
			opts.model = cfg.Model
		} else if cloud {
			opts.model = ""
		}
	}
	opts.explicitThinking = setFlags["thinking"] || os.Getenv("QCODE_THINKING") != ""
	if !opts.explicitThinking {
		if profileThinking, ok := cfg.ProfileThinking(opts.provider); ok {
			opts.thinking = profileThinking
		} else if _, rememberedThinking, ok := cfg.RememberedProviderModel(opts.provider); ok {
			opts.thinking = rememberedThinking
		} else if providerConfigApplies && cfg.Thinking != "" {
			opts.thinking = cfg.Thinking
		}
	}
	// A configured capacity belongs to the configured model and provider.
	if providerConfigApplies && (cfg.Model == "" || cfg.Model == opts.model) && !setFlags["context-window"] && cfg.ContextWindow != nil {
		opts.contextWindow = *cfg.ContextWindow
	}
	if cfg.AutoCompactThreshold != nil {
		opts.autoCompactThreshold = *cfg.AutoCompactThreshold
	}
	if !setFlags["disable-auto-compact"] && cfg.DisableAutoCompact != nil {
		opts.disableAutoCompact = *cfg.DisableAutoCompact
	}
	applyProviderConnection(opts, cfg, setFlags)
	if !setFlags["max-steps"] && cfg.MaxSteps != nil {
		opts.maxSteps = *cfg.MaxSteps
	}
	if !setFlags["sandbox"] && cfg.Sandbox != nil {
		opts.sandbox = *cfg.Sandbox
	}
	if !setFlags["sandbox-command-path"] && cfg.SandboxCommandPaths != nil {
		opts.sandboxCommandPaths = append([]string(nil), cfg.SandboxCommandPaths...)
	}
	if !setFlags["danger-skip-tls-verify"] && cfg.DangerSkipTLSVerify != nil {
		opts.dangerSkipTLSVerify = *cfg.DangerSkipTLSVerify
	}
}

// newTraceLogger silences the human-readable trace stream unless verbose is
// set. Explicitly requested JSON events are always emitted; only the default
// human-readable chatter is suppressed.
func newTraceLogger(out io.Writer, jsonOutput bool, verbose bool) *trace.Logger {
	if !verbose && !jsonOutput {
		out = io.Discard
	}
	var logger *trace.Logger
	if file, ok := out.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		logger = trace.NewAnimated(out, jsonOutput)
	} else {
		logger = trace.New(out, jsonOutput)
	}
	if file, ok := out.(*os.File); ok {
		logger.SetColor(tui.ColorEnabled(file))
		logger.SetWidth(tui.OutputWidth(file))
	}
	logger.SetUnicode(tui.UnicodeEnabled())
	return logger
}

func newResponseWriter(out *os.File) *tui.MarkdownWriter {
	writer := tui.NewMarkdownWriter(out, tui.ColorEnabled(out), tui.OutputWidth(out))
	writer.SetUnicode(tui.UnicodeEnabled())
	return writer
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
func firstEnv(names ...string) string {
	for _, name := range names {
		if value := os.Getenv(name); value != "" {
			return value
		}
	}
	return ""
}

func filterSessionSnapshot(policy *redaction.Policy, snap session.Snapshot) (session.Snapshot, error) {
	// Share one per-snapshot line cache across the presentation and every
	// agent state below: the memoized transform is pure, so each distinct
	// line is redacted once per snapshot instead of once per field.
	// FilterSnapshot reuses this cache; agent.FilterSavedState reaches the
	// same one through p.Text. A nil policy keeps its existing semantics.
	if policy != nil {
		policy = policy.Cached()
	}
	filtered, err := tui.FilterSnapshot(policy, snap)
	if err != nil {
		return session.Snapshot{}, err
	}
	if !policy.Enabled(redaction.Persistence) {
		return filtered, nil
	}
	for i := range filtered.Agents {
		data, err := agent.FilterSavedState(policy, filtered.Agents[i].State)
		if err != nil {
			return session.Snapshot{}, err
		}
		filtered.Agents[i].State = data
	}
	return filtered, nil
}
