package tui

import (
	"strings"
	"time"
)

// tipTexts holds every busy tip, shown while work is running instead of at
// launch. formatBusyTip wraps each entry to at most two lines.
var tipTexts = []string{
	// Commands and terminal navigation.
	"While busy, Enter steers the current task and Tab queues another task. The newest pending steer replaces the previous one.",
	"Alt+Q opens pending work. Use Up/Down to select, Delete to remove, and Esc to return to your draft.",
	"Type `/` to see matching slash commands, keep typing to filter, and press Tab to complete the first match.",
	"When `/` narrows to one command, its subcommands appear indented below; keep typing to narrow them and Tab completes the highlighted subcommand.",
	"Run `/help` to list commands, or `/help <command>` (e.g. `/help model`) for arguments and examples.",
	"Use `/provider` or `/provider openai` to switch an idle tab without restarting; main saves the default.",
	"Set `[providers.<name>]` connection profiles to keep each backend's endpoint and API key separate.",
	"Add `[providers.ollama-lab]` with `type = \"ollama\"` for a second endpoint, then select it with `/provider ollama-lab`.",
	"Use `--provider gemini` with `GEMINI_API_KEY` for Google's native Gemini API; `/provider gemini` switches without restart.",
	"Run `/model` to search the provider catalog with Up/Down + Enter, or `/model <id> [thinking]` to set it directly.",
	"Run `/tool` to toggle tools with Space + Enter, or `/tool <name> on|off`; web tools start enabled outside the sandbox and disabled inside it.",
	"Run `/skill` to pick reusable instruction bundles; only selected skills reach the model and its `skill` tool.",
	"Run `/agent new` to choose a helper's model, then `/agent rename agent-1 review` to name it; up to 20 tabs include main.",
	"Switch agent tabs with Ctrl+PgUp/PgDn or Alt+,/.; each tab keeps its own draft, history, model, and tool settings.",
	"When the view includes the latest output, Home/End move the prompt cursor; while scrolled back, they navigate the transcript.",
	"Press Ctrl+C to cancel the running prompt, a picker, or a `/bash` command without exiting qcode.",
	"Queued prompts stay visible above the prompt while the agent works; press Alt+Q to expand the queue.",
	"Run `/history` to search completed prompts newest-first; Enter views one response, Esc returns to the live view.",
	"`write` and `edit` show 10-line diff previews; run `/diff` or `/diff N` to expand the full stored diff.",
	"Run `/plan` for read-only Plan mode, `/plan show` to review, `/plan act` to implement, `/plan off` to leave.",
	"In a multi-question Plan round, use `/back`, `/next`, `/1`..`/8`, or Alt+Left/Right to revisit a question, then confirm `[Y/n]` on the review step.",
	"Run `/skillplan <idea>` for guided skill design; refine the draft, then approve it with `/skillplan create`.",
	"Run `/clear` to clear the visible conversation and redraw the header.",
	"Run `/bash <cmd>` to execute a shell command from the workspace in the active agent's environment.",
	"Run `/verbose` to toggle detailed tool traces and show hidden untrusted tool output for troubleshooting.",
	"Move through your draft with Left/Right; Home/End or Ctrl+A/E jump to the line ends.",
	"Use Ctrl/Alt+Left/Right or Alt+B/F to move by word; Ctrl+W deletes the previous word.",
	"Long drafts wrap upward at word boundaries with indented continuation rows.",
	"Press Shift+Enter or Ctrl+Enter for a newline (Ctrl+J works everywhere); Enter sends the prompt.",
	"Press Up/Down at the prompt to recall earlier input and return to your unfinished draft.",
	"In pickers type to filter, move with Up/Down or PgUp/PgDn, Enter to apply, Esc clears the filter first then goes back, Ctrl+C cancels all.",
	"Run `/compact` to summarize old context; watch STEP, CTX % left, and the `[PLAN]` badge in the composer border.",
	"Run `/theme` to preview terminal color palettes; Enter applies and saves your choice for future sessions.",
	"The theme picker has Default (Auto) plus 29 dark and light palettes; use Up/Down to preview and Enter to save from any tab.",
	"Model work shows Waiting, Receiving model thinking, or Receiving model response with elapsed time above the status bar.",
	"In a command view, Ctrl+C closes the view while agents keep working; return to the composer to cancel active work.",
	"Set `NO_COLOR=1` before launch to disable styling, or `QCODE_ASCII=1` for ASCII interface glyphs.",

	// Agents and queued work.
	"Run `/agent list` to browse agent status, queues, models, and recent findings; press Enter to switch tabs.",
	"Run `/agent switch <id>` to jump to a tab, or `/agent rename <id> <name>` to label its task.",
	"Run `/agent cancel <id>` to stop another agent's current prompt; `/agent close <id>` closes its tab.",
	"Each agent accepts up to 16 waiting prompts; other tabs keep working independently of its queue.",
	"Cancelling the current prompt lets the next queued prompt start; completed file changes are kept.",
	"Ask main to delegate independent tasks to other agents; all tabs share the workspace, so use clear task boundaries.",
	"Ask main to consult agents about their findings, or search earlier work, including work from closed tabs.",
	"Agent work stays searchable within the saved session after `/compact`, `/new`, or closing a tab.",
	"Agents created by main inherit its provider, model, tools, skills, directory grants, and step limit when created.",
	"Set `--agent-timeout 90s` to change how long main waits for consultations; the deadline includes queue time.",

	// Models, context, and usage.
	"The `/model` picker offers supported thinking levels after model selection; Esc returns to the model list.",
	"New agent tabs show [THINK level] for the provider default when you omit thinking_level.",
	"OpenAI, OpenCode Go, and Gemini cache thinking choices from Models.dev; use `--update-model-meta` to refresh. Ollama uses local metadata.",
	"In normal interactive mode, `/model` and `/maxsteps` on main save user defaults; changes in other tabs stay local.",
	"Run `/maxsteps` to see the model-turn limit, or `/maxsteps 64` to allow more turns per request.",
	"Run `/statusline` to choose status bar segments; narrow terminals keep remote, mode, and model first.",
	"`CTX` shows remaining model capacity; a `~` marks estimated usage and `unknown` means the limit is unavailable.",
	"Use `--context-window 32768` for an unknown context limit; it sets accounting capacity, not the provider's actual limit.",
	"Changing models clears a custom context-window override; check the CTX display after switching.",
	"Automatic compaction starts at 80% context use when capacity is known; set `auto_compact_threshold` to change it.",
	"Use `--disable-auto-compact` to turn off automatic summaries; `/compact` remains available.",
	"`TOK I` and `O` count input and output tokens across requests for the active agent; `?` marks incomplete totals.",
	"The TOK total appears when it fits one or two status rows; widen the terminal or hide segments with `/statusline` for more room.",

	// Saved sessions and exports.
	"Run `/resume` to browse this workspace's saved sessions, or `/resume <session-id>` to restore one directly.",
	"Sessions autosave during interactive work; `/resume` restores tabs, drafts, models, settings, and retained output.",
	"In `/resume`, Tab opens Rename, Pin/Unpin, and Delete; Ctrl+D opens Delete all with confirmation.",
	"The `/resume` picker previews each saved session's latest message. Pins sort first; renaming or pinning preserves prompt-recency order.",
	"If `/resume` reports the snapshots are busy, another process holds the lock; wait a few seconds and retry.",
	"Delete all removes every saved session in this workspace, including sessions hidden by the filter.",
	"Deleting the current session clears all tabs and drafts while keeping main's settings; the confirmation defaults to Cancel.",
	"Finish or cancel running agents before switching sessions with `/resume`; concurrent processes can restore the same session, with the last save winning.",
	"After a crash, `/resume` restores the latest checkpoint; unfinished requests are interrupted and need your direction.",
	"Run `/new` to clear the active tab's context, usage, plans, and directory grants; web tools reset to on outside the sandbox and off inside it.",
	"Run `/export` or `/export pretty` for an HTML timeline of completed prompts and responses, with a tab for each agent.",
	"Run `/export raw` for the full styled transcript, including tool activity, thinking, and diffs.",
	"Export filenames are generated automatically; the terminal saves in your workspace and the browser downloads the file.",
	"Run `/exit` or `/quit` to save and leave; one-shot and demo runs do not create saved sessions.",
	"Saved sessions follow the workspace's canonical path: symlink aliases share sessions, separate worktrees do not.",

	// Planning and skills.
	"Enter `/plan` while idle to investigate safely: Plan mode blocks file changes, shell commands, and delegation.",
	"Plan mode bundles blocking design questions into up to 3 focused rounds per request, then proposes a complete plan with sensible defaults.",
	"Plan and skill-design questions accept a listed choice or a custom answer; Ctrl+C cancels the request.",
	"Run `/interactive on` for up to three questions per prompt; it saves the startup default from any tab. `/interactive` shows it.",
	"Use `/plan show` to scroll through the latest submitted plan, then `/plan act` to start implementation.",
	"Ask qcode to track a todo checklist for multi-step work; it sits above pending work and Alt+T expands it.",
	"Run `/plan off` to leave planning without executing the plan; `/new` clears the saved plan.",
	"Run `/autoreview on` from main to review file-changing work automatically; an `AR` badge shows first on the status bar.",
	"Run `/autoreview` to pick any provider/model as reviewer; it bypasses `/agent allow-models`. `/autoreview off` disables it.",
	"Start the final response with `[skip review]` to skip automatic review for read-only answers.",
	"Create `.qcode/skills/<name>/SKILL.md` for workspace instructions, then run `/skill` to discover and select them.",
	"Put shared personal skills in `~/.qcode/skills/<name>/SKILL.md`; `.agents/skills` also works inside a workspace.",
	"Use lowercase letters, digits, hyphens, or underscores in skill names; keep each SKILL.md within 64 KiB.",
	"Start SKILL.md with a short heading or a front-matter `description:` line so the picker explains its purpose.",
	"Add `paths = [\".team/skills\"]` under `[skills]` in config.toml to discover extra skill directories.",
	"Add `autoload_paths = [\".team/skills\"]` under `[skills]` to enable team skills at startup.",
	"Use `[[skills.autoload]]` with `always_load = true` for eager full-text skills.",
	"`/skill` on main saves `[skills] selected`/`selected_always` in your user config for new runs; resume keeps saved skills.",
	"For duplicate skill names, `.qcode/skills` overrides `.agents/skills` and user skills; configured paths take priority.",
	"Run `/skill name1,name2` to select skills directly, `/skill name!` for always-load, or `/skill none` to clear the active agent's selection.",
	"Run `/skill` again after adding a skill; discovery refreshes without restarting qcode.",
	"Lazy skills add names and summaries; `[*]` skills inject full text. Space cycles off -> lazy -> always.",

	// Durable learning.
	"Run `/learn` after useful work to propose reusable preferences; review the preview and answer yes to save.",
	"Learning is shared across your workspaces on this device; save general preferences and procedures with clear scope.",
	"Run `/learn list` for saved record IDs, then `/learn forget <id>` to review and remove an item.",
	"Run `/learn compact` to review merges and cleanup of saved learning; approved changes create a backup.",
	"Set `context_budget = 0` under `[learning]` to stop retrieving learning while keeping saved records.",
	"`/new` keeps global learning; use `/learn forget <id>` to remove a preference you no longer want.",
	"Run `/memo idea text` to stash a thought while busy; bare `/memo` lists memos newest-first with put-to-prompt.",

	// File tools, web access, and sandboxing.
	"Name a workspace image in your prompt to inspect it with a vision model; PNG, JPEG, WEBP, and GIF are supported.",
	"For large files, ask for a line range; the read tool supports offsets and limits, and search reports matching line numbers.",
	"Ask for public web searches with web_search; the built-in DuckDuckGo backend needs no API key.",
	"Ask web_fetch to read public HTTP(S) pages; it extracts text without executing JavaScript or reading PDFs.",
	"Web tools start enabled outside the sandbox and disabled inside it, including one-shot runs; `/tool` toggles them per agent.",
	"Use `--sandbox` on Linux for bubblewrap isolation; check the startup notice to confirm it is active.",
	"Enabling either web tool allows networking for web tools and sandboxed shell commands; disabling both blocks it.",
	"When sandboxed work needs another directory, the agent can request access; review or edit the path before approving.",
	"Use `--sandbox-command-path ~/.local/bin` for trusted executables in the sandbox; repeat the flag for more directories.",
	"Sandbox command directories are mounted read-only and persist across `/new`; added writable directory grants do not.",
	"Sandbox shell calls get a fresh private `/tmp`; use workspace files for data that must survive between calls.",

	// Browser control.
	"Run `/remote` to control the same agents and queues from a browser, including a phone.",
	"Choose Pure Web only on a trusted LAN; choose Tailscale for HTTPS access from browsers on your tailnet.",
	"Remote login links are single-use and expire after three minutes; run `/remote` again for another browser.",
	"If a remote QR code does not fit, choose Save QR as PNG on the `/remote` screen or use its clickable login heading.",
	"Use `/remote` in the terminal and confirm Close Connection to revoke all browser access.",
	"In the browser, Enter or Steer updates busy work, Queue adds a task, and Tab moves focus; Cancel active work stops the task.",
	"Reloading the same browser tab keeps remote access; a fresh browser session needs a new login link.",

	// Command-line usage and configuration.
	"Run `qcode --help` from your shell for startup flags, or `qcode --list-providers` for providers and named instances.",
	"Start with `qcode --cwd /path/to/project` to choose a workspace without changing your shell's directory.",
	"Pass a prompt such as `qcode prompt \"explain this repository\"` for a one-shot answer, or pipe the message into `qcode prompt`.",
	"In one-shot mode, answers go to stdout and activity goes to stderr; redirect them separately for scripts.",
	"Use `qcode --json-events prompt \"your task\" 2>events.jsonl` for structured activity and per-completion token usage.",
	"Run `qcode --demo` for an offline interactive showcase with mocked tools, todo checklist, queued prompts, diffs, and model selection.",
	"Use `--provider` and `--model` at launch, or set `QCODE_PROVIDER` and `QCODE_MODEL` for shell defaults.",
	"Use `--base-url` or `QCODE_BASE_URL` to point qcode at your provider endpoint.",
	"Set `QCODE_API_KEY`, `OLLAMA_API_KEY`, `OPENAI_API_KEY`, or `GEMINI_API_KEY`/`GOOGLE_API_KEY` for credentials; `--api-key` overrides them.",
	"Use `--thinking` or `QCODE_THINKING` to choose a supported reasoning level at launch.",
	"Flags override environment variables, which override config.toml settings; check these layers when a setting surprises you.",
	"Save your preferred provider, model, thinking level, and step limit in config.toml for future sessions.",
	"A config.toml beside the executable takes priority over user and system config files; unspecified settings are inherited.",
	"Run `qcode --version` to check your installed version, or `qcode update` from your shell to install the latest release.",
}

// busyTipRotation is how long one tip stays on screen while work keeps
// running before the next tip replaces it.
const busyTipRotation = 20 * time.Second

// busyTipMinOutputRows is the smallest transcript height that shows a busy
// tip: the last line, its blank separator, and up to two tip lines. On
// shorter screens the live activity row keeps the space instead.
const busyTipMinOutputRows = 4

// initialBusyTipIndex seeds the rotation so the first busy tip varies
// between launches.
var initialBusyTipIndex = pickInitialBusyTipIndex()

func pickInitialBusyTipIndex() int {
	if len(tipTexts) == 0 {
		return 0
	}
	return int(time.Now().UnixNano()%int64(len(tipTexts))) % len(tipTexts)
}

// busyTipLocked returns the tip for the current busy episode. A new episode
// advances to the next tip, and a long episode advances again every
// busyTipRotation, setting v.busyTipAdvanced so the task-indicator tick can
// repaint the rotated tip promptly. running=false resets the episode
// timer. The caller must hold v.mu.
func (v *TerminalView) busyTipLocked(running bool, now time.Time) string {
	if len(tipTexts) == 0 {
		return ""
	}
	if !v.busyTipSeeded {
		v.busyTipSeeded = true
		v.busyTipIndex = initialBusyTipIndex % len(tipTexts)
	}
	if !running {
		v.busyTipSince = time.Time{}
		return ""
	}
	if v.busyTipSince.IsZero() {
		if v.busyTipShown {
			v.busyTipIndex++
		}
		v.busyTipShown = true
		v.busyTipSince = now
	} else if elapsed := now.Sub(v.busyTipSince); elapsed >= busyTipRotation {
		steps := int(elapsed / busyTipRotation)
		v.busyTipIndex += steps
		v.busyTipSince = v.busyTipSince.Add(time.Duration(steps) * busyTipRotation)
		v.busyTipAdvanced = true
	}
	v.busyTipIndex %= len(tipTexts)
	return tipTexts[v.busyTipIndex]
}

// formatBusyTip renders one busy tip at the given width, indented
// indentCells columns to sit under the live activity label. At most two
// lines are returned; overflow on the second line ends with an ellipsis.
// With color, only the "tip:" label is colored — yellow, which the theme
// transforms to its Warning color — while the body stays grey, which the
// theme transforms to its Muted color.
func formatBusyTip(text string, width int, unicode, color bool, indentCells int) []string {
	prefix := strings.Repeat(" ", indentCells)
	line := prefix + "tip: " + text
	if width > 0 {
		line = wrapANSI(line, width, prefix+"     ")
	}
	lines := strings.Split(line, "\n")
	if len(lines) > 2 {
		lines = lines[:2]
		if width > 1 && visibleWidth(lines[1]) > width-1 {
			lines[1] = truncateDiffLine(lines[1], width-1, unicode)
		}
	}
	if !color {
		return lines
	}
	for i, l := range lines {
		trimmed := strings.TrimLeft(l, " ")
		spaces := l[:len(l)-len(trimmed)]
		if i == 0 {
			body := strings.TrimPrefix(trimmed, "tip: ")
			lines[i] = spaces + yellow + "tip:" + reset + gray + " " + body + reset
		} else {
			lines[i] = spaces + gray + trimmed + reset
		}
	}
	return lines
}
