# Interface

The terminal UI is a full-viewport, keyboard-driven interface with editable input, per-agent history, full word wrapping, streamed responses, and ANSI-colored Markdown, including aligned GFM tables. Fixed tabs sit at the top and the bottom panel (bordered composer, execution row, single-line metrics bar) stays at the bottom. The normal terminal buffer and scrollback are retained.

Non-fatal startup warnings — such as skipped config files, unavailable MCP servers, missing skill selections, sandbox allowlist rejections, thinking-level fallbacks, or unavailable model metadata — render in yellow below the header logo in interactive mode, so the first redraw does not cover them (and still appear when launching directly into a resumed session). One-shot and piped runs print the same warnings to stderr instead. An explicitly requested unsupported thinking level still fails before any model request where the provider can check it at startup.

The header logo is a compact five-row lowercase `qcode` banner — `#` block letters in ASCII mode, solid and half block glyphs when Unicode is enabled — in a fixed teal gradient; a terminal too narrow for the banner falls back to a single `qcode` line. Under a non-default theme the visible gradient shades are remapped to a gradient in that theme's prompt hue instead of flattening to one color. To the right of the banner, behind a full-height vertical separator, one very short joke from `jokeTexts` appears in muted grey, chosen once per launch: its setup and punchline sit on separate lines, word-wrapped to the column beside the banner and vertically centred against it. When that column would be narrower than 20 cells it is skipped entirely, leaving the banner alone.

The active agent's latest received prompt is pinned directly beneath the tabs, above the scrolling transcript. A `✦` marker (`*` in ASCII mode) introduces up to three wrapped lines on a full-width accent background; long prompts end with an ellipsis. The region updates when a task starts or a steer is delivered, and survives completion, cancellation, failure, and session restore. Queued tasks and pending steers leave it unchanged until delivery. The transcript follows the same timing: the prompt appears when the agent starts the task or the model receives the steer, never while the text is still pending, so removed or replaced pending input leaves no trace in the conversation. Each submitted prompt is set off by a thin `│` bar in the active theme's accent color (`|` in ASCII mode), one space of padding, and slightly more prominent text, with one blank line before and after; the bar repeats on every line of a multiline prompt and on wrapped continuation rows when the terminal is resized. In the transcript, submitted prompts render inline Markdown like responses — inline code, bold, italic, strikethrough, links, and images are styled and their markers consumed — while the bar and line breaks are preserved and heading/list/fence lines stay literal. No-color mode stays verbatim, and the pinned strip above stays literal. `/clear` and `/new` clear it for the active agent. Small terminals reserve fewer prompt rows to leave room for output and input.

The editable composer is pinned above the execution row and metrics bar from launch. It is a rounded bordered box with the input mode in the upper-left border, enabled capabilities in the upper-right border, the `❯` prompt (`>` in ASCII mode) with left/right padding for input, and keyboard hints right-aligned in a bottom interior row. The border highlights when the composer is focused. Modes and placeholders:

- `PROMPT` — `Ask anything...` — starts a task; hints show `↵: send` (`Enter: send` in ASCII mode), or `↵: command` plus `⇥: complete` while a slash command is being completed.
- `STEER` — `Guide the current task...` — guides the running task; hints show `↵: steer · ⇥: queue · ^C: cancel`, plus `Esc: review` while an approval or question waits.
- `QUEUE` — `Add another task...` — appears during manual `/compact` when Tab can queue work; hints show `⇥: queue`.
- In Plan and Skill Plan modes the idle composer title stays `PROMPT`; the mode shows only as the right-side `[PLAN]`/`[SKILL PLAN]` badge (hideable with `/statusline hide mode`). While busy the title is `STEER` (or `QUEUE` during `/compact`) and the badge remains the sole PLAN indicator. Other inputs show `INPUT`.

Capabilities in the border show as compact tags in order `[AR] [REMOTE] [INTERACTIVE]`, shortened to `[RMT]` and `[INT]` as width tightens and moved to an extra header row before overlapping the mode or input. `[AR]` follows `/autoreview`; `REMOTE` means browser control is enabled (not necessarily connected) and `INTERACTIVE` means questions are permitted (not necessarily waiting) — both respect `/statusline` visibility while `[AR]` never hides. No capability repeats in the metrics bar. The row below the composer shows execution state on the left alongside the active model and thinking level on the right (for example `● Ready` idle, animated spinner plus `Working`, `Thinking`, `Waiting for model`, `Generating response`, or `Waiting for user input`, `● 2 queued` when queued work waits, plus `● Completed`, `● Cancelled`, `● Error`). Model and thinking hide independently with no orphan separator, narrowing truncates the model name, and scrolling history replaces the row with a paused hint until Page Down resumes live output. Pending prompts appear in a reserved, multi-row queue area directly above the prompt. It groups pending steering separately from queued tasks, whose text stays in FIFO order; Alt+Q expands it for more room, and Page Up/Page Down scroll that expanded area. Alt+Q folds it back to the smaller queue area, where queued text remains visible. Page Up/Page Down scroll the transcript when the queue is folded. Each agent tab keeps its own queue view and draft. The queue area disappears when its pending work drains. The browser remote control has the same smaller and expanded queue above its input; its expanded list also supports mouse wheel and touch scrolling. The metrics bar is the single-line status bar at the bottom: provider, workspace, remaining context, model turns and session token totals. A typical wide row looks like `◆ Ollama Cloud │ ~/workspace/qcode │ CTX ▰▰▰▰▰▰▰▰▰▱ ~93% │ STEP 0/99999 │ ↑1.5M ↓11K Σ1.5M` (`|` separators and `I:/O:/T:` tokens in ASCII mode). `CTX` keeps its label with a 10-cell remaining-capacity meter (green above 50%, yellow at 20-50%, red below 20%, `~` when estimated); `STEP` keeps its label and is never abbreviated. Once the full row would exceed 80% of the terminal width, the workspace shortens to its last two folders with the root/home prefix preserved (`~/…/projects/qcode`, `/…/uuu/vvv`, `/.../` in ASCII mode) to keep a right-side margin; further narrowing drops the provider icon, tightens separators, clips the workspace tail, reduces the context meter to a percentage, and collapses token counts to their total before hiding workspace, token, and step fields; hidden fields consume no cells and leave no orphan separators or placeholders. Fields return as space permits. Long drafts wrap upward within the input area: the composer breaks at word boundaries so whole words stay together, and each continuation row is indented under the prompt label; only words longer than the remaining width split across rows.

While an agent is running, a transient tip appears at the bottom of the transcript — one blank row below the latest activity or output, with a theme-colored `tip:` label and a grey body wrapped to at most two lines. It rotates to the next tip on each new busy episode and every 20 seconds during a long wait, hides in the expanded details view and on very short terminals, and is never saved to the transcript, session, or exports.

One blank separator row sits between each pair of visible terminal regions: the pinned prompt and the transcript, the transcript and pending prompts or command suggestions, suggestions and pending prompts, Steer and Queued work, and everything above and the composer. This applies to every prompt mode and model, including while shell activity is running. Trailing blank output rows do not add extra separator rows. Very small terminals keep minimum output and pending work visible instead, omitting separators that would hide content.

To attach an image, press **Ctrl+V** in the terminal composer or enter `/paste` if your terminal intercepts the shortcut. The clipboard belongs to the machine running qcode. Linux and FreeBSD read Wayland (`ext_data_control_manager_v1` / `zwlr_data_control_manager_v1`) and X11 clipboards natively, falling back to `wl-paste`, `xclip`, or `powershell.exe` on WSL when needed. You can also enter `/paste path/to/image.png` or drop a file path onto an empty prompt and press Enter to stage it. Repeat to attach more images. Backspace at the start of the text removes the last image.

In Remote Web, paste into the prompt, drop images on the composer, or use **+**. Click a thumbnail to remove it. Both interfaces accept PNG, JPEG, WebP and GIF up to 20 MiB each. Use a model that accepts images. You can send images alone, add instructions, steer a running task or queue the next prompt. Draft images stay in memory per tab. Submitted images are saved with the conversation.

Long pastes into a non-empty draft stay together as one draft block, including their newlines and tabs. The composer shows `[head ... (hide N characters) ... tail]` for each long paste, with a Unicode character count and the first/last characters as preview: a paste collapses when it reaches 100 characters or more than 3 lines (a single trailing newline does not count as an extra line). A paste into an empty prompt stays inline and editable. Short pastes stay inline and editable. Pasting never submits a prompt: press Enter to submit the full draft and show its contents in the transcript. You can type before or after a collapsed paste block; Left/Right moves across it as a whole, and Backspace/Delete removes the whole block.

Typing `/` opens up to five matching command suggestions directly above the prompt. Type more characters to filter them or press Tab to complete the first match. When the filter narrows to a single command, its first-argument subcommands appear indented beneath it; keep typing to narrow them and press Tab to complete the highlighted subcommand. Suggestions stay in their own area while output streams, and disappear when the draft no longer matches a command; they are not saved in conversation history.

Input editing follows terminal conventions: Left/Right moves by character, Ctrl+Left/Right and Alt+Left/Right move by word, Alt+B/F provide Meta word movement, Ctrl+W deletes the previous word, and Ctrl+A/E move to the beginning/end of the line. When the current view includes the end of the output, Home/End move to the beginning/end of the prompt. When the view is above the end, Home/End navigate the transcript.

Set `NO_COLOR=1` to disable response styling. UTF-8 terminals use Unicode interface glyphs; other locales fall back to ASCII without disabling color. Set `QCODE_ASCII=1` to force the ASCII-safe display mode.

## Bottom panel

The bottom panel has three stacked parts: the bordered composer, the execution row, and the metrics bar.

```text
╭─ STEER ───────────────────────────────────────── [AR] [REMOTE] [INTERACTIVE] ─╮
│ ❯ █                                                                           │
│                                             ↵: steer · ⇥: queue · ^C: cancel  │
╰───────────────────────────────────────────────────────────────────────────────╯
 ⠦ Waiting for model                                     inkling-2-small · max
 ◆ Ollama Cloud │ ~/workspace/qcode │ CTX ▰▰▰▰▰▰▰▰▰▱ ~93% │ STEP 0/99999 │ ↑1.5M ↓11K Σ1.5M
```

The composer border names the mode (`PROMPT`, `STEER`, `QUEUE`) with its placeholder (`Ask anything...`, `Guide the current task...`, `Add another task...`) and right-aligned hints for the actions that fit (`↵: send`, `↵: steer`, `⇥: queue`, `⇥: complete`, `^C: cancel`, `Esc: review`); hints change with busy, approval, command, and compaction state, and spell out `Enter`, `Tab`, and `|` in ASCII mode. Capability and mode tags (`[AR]`, `[REMOTE]`/`[RMT]`, and the mode badge `[INTERACTIVE]`/`[INT]`, `[PLAN]`, or `[SKILL PLAN]`) share the top border in that order; the mode badge is the sole PLAN indicator (the idle title stays `PROMPT` in Plan and Skill Plan modes, and the title is `STEER`/`QUEUE` while busy). The execution row pairs a state marker (`●` idle/done, animated spinner while running) with the model and thinking level on the right; it also carries queue depth (`· N queued`) or a history-paused hint. The metrics bar carries `◆ provider │ workspace │ CTX meter ~% │ STEP n/max │ ↑ ↓ Σ` with theme-muted separators and labels; see `/statusline` for hiding individual segments. Narrow terminals keep the composer usable by shortening tags and hints, then by compressing the execution and metrics rows as described above.

## Temporary reports and questions

In the interactive terminal, a report replaces the composer above the execution
row and metrics bar. The transcript keeps updating. The panel usually takes
about a third of the screen and uses at most half. Closing it restores the
draft, attachments, queue and todo views, and reading position.

The local reports are `/usage`, `/diff [number]`, `/help [command]`, `/dirs`, `/statusline show`,
`/interactive`, `/maxsteps`, `/parallel`, `/autoreview runs`,
`/agent allow-models list [provider]`, and `/coffee`. Use Up/Down to scroll,
PgUp/PgDn to page, or Home/End to jump to either end. In `/diff`, Left/Right
(or Alt+Left/Alt+Right) step through saved diffs. Esc, Enter, `q`, and
Ctrl+C close the report. Ctrl+C here leaves running work alone. A blocking
question takes priority over a report. Plan and skill-draft reviews open in
this same panel: press `v` in the plan/skill decision panel to view the
artifact and return to that panel, or press Alt+P in the composer while in
Plan or Skill Plan mode to reopen the saved artifact.

Questions use the same space. Use Up/Down or a number to select an answer,
then Enter to confirm. Choose Other for a custom reply when offered. Questions
without options open directly for typing. PgUp/PgDn scroll within the panel.
Esc defers a pending question and Ctrl+C cancels the request. See
[Plan mode](plan-mode.md) for review and revision controls.

Temporary reports, questions, and answer summaries stay out of the terminal
transcript and its raw export. The agent still receives submitted answers.
Browser commands and plain-text output keep their usual presentation.

## Slash commands

The following UI-focused commands are available in interactive mode. Feature-specific commands (`/agent`, `/skill`) are documented in their respective topic pages.

Submitting a registered slash command does not leave the command itself in the transcript — only its output appears, in the terminal, the browser remote, saved sessions, and raw exports. Text starting with `/` that is not a registered command is sent to the active agent as a literal prompt and appears in the transcript like any other submitted prompt.

Six more everyday commands also live here: `/bash` runs a shell command, `/compact [show]` manages context compaction, `/export [pretty|raw|debug]` saves HTML or a JSON debug trace, `/help [command]` explains any command, and `/exit`/`/quit` save the session and leave qcode.

Use `/help` to list commands, or `/help <command>` to see a command's arguments and a short description. The leading `/` is optional in the command name.

With color enabled, section headings such as **Sessions** use the theme's accent color. Keyboard hints highlight the keys in bold using the prompt color. Field labels are bold, and divider lines and filter placeholders are muted. With `NO_COLOR`, the same labels and shortcuts remain in plain text. Saved-session, theme, and memo previews sit in a rounded **PREVIEW** box (ASCII mode uses the `+-` corners) instead of a divider, reserving its border rows even on short viewports.

The first row names the list and labels its counts. In a searchable list,
`Matches: 2/8` means two of the eight entries match the filter shown on the
second row. In a positional list such as agents, theme, or thinking level,
the first row shows `Position: i/n` (or `Options: n` for a fixed choice)
instead; in the agent list, the second row labels the columns instead.
Keyboard actions appear in the footer. For example, `/tool` shows `Space: toggle`
and `Enter: apply`. Esc clears the active filter first and then goes back a
level or leaves the command; typing a filter changes `Esc: back` to
`Esc: clear filter`, while Ctrl+C cancels immediately.

Special command views, including `/history`, plan and skill draft viewers, and
selectors, hide the pinned prompt, composer, execution row, and metrics bar.
A running agent continues in the background while you browse.
Closing the view restores the pinned prompt, draft, and conversation reading
position. Ctrl+C in the normal composer cancels the active agent task.

- `/provider [name]` switches only the active idle tab's provider or named instance. Without a name it opens the registry picker with the current provider highlighted. Unconfigured providers show ` (Need Setup First)` and cannot be selected. It restores the provider's last-used model when available, otherwise keeps a supported model or asks for one; cancellation leaves the old selection unchanged. Main-tab changes save the default; workers stay local. History is kept with a `/new` warning. See [Providers](providers.md#switching-providers-without-restarting) and [named instances](configuration.md#named-provider-instances). This command is terminal-only.
- `/model` fetches the provider's models. Search a large catalog by typing, move through matches with Up/Down, and select with Enter. Switching to a model that uses a different backend (wire protocol) than the previous model keeps the history and warns that the next request may fail — run `/new` to start fresh if it does.
- `/new` returns the active tab to the launch workspace, clears its other registered directories, conversation, latest prompt, token totals, plans, and added directory grants, and restores tool defaults: both web tools enabled outside the sandbox, both disabled inside it with networking blocked. It keeps the provider, model, workspace, selected skills, and interactive-question preference. Other tabs and recorded agent work remain available.
- `/dirs` shows the selected agent's [working directories](agents.md#working-directories). Use `/dirs add ~/api`, `/dirs remove 2`, or `/dirs clear` while idle. Bare directory paths and wildcard patterns open a preview. The terminal and browser workspace field shows the active folder and the number of other directories, such as `~/app +2`. The count stays visible as the path shortens. `/statusline ws off` hides both.
- `/resume` opens sessions saved here or linked through registered directories, with filtering and saved-session previews (latest message). Up/Down and Page Up/Down navigate; Enter restores; Tab opens Rename, Pin/Unpin, and Delete; Ctrl+D opens Delete all; Esc clears the filter first and then returns to the composer; Ctrl+C returns to the composer immediately. Selecting the current session keeps it open. Finish or cancel running agents before switching or deleting the current session. See [Saved sessions](#saved-sessions).
- `/sessions` opens saved sessions in any workspace and is terminal-only (the browser remote control rejects the bare command). The list shows each session's workspace folder, filtering also matches workspace paths, and the highlighted row shows its full `Workspace:` path. Enter restores a same-workspace session in place; Enter on another workspace's session saves the current session, restarts the UI in that workspace with the original launch flags preserved, and resumes there. Ctrl+X marks sessions across workspace filters and Delete removes the marked set; Ctrl+D deletes every saved session in all workspaces. Deleting the current session starts a fresh empty conversation in the same workspace. Finish or cancel busy agents before switching workspaces or deleting the current session. See [Saved sessions](#saved-sessions).
- `/clear` redraws the interactive banner, which lists enabled and disabled tools for the active agent.
- `/coffee` prints a short thank-you note with the author's donation links — Ko-fi ([https://ko-fi.com/gigoliao](https://ko-fi.com/gigoliao)) for supporters outside Taiwan, and Portaly ([https://portaly.cc/wowgigo/support](https://portaly.cc/wowgigo/support)) for supporters in Taiwan only — for users who want to tip qcode's development. It takes no arguments; with arguments it prints `Usage: /coffee` instead of reaching the model.
- `/verbose` records additional timestamped diagnostics, including tool arguments. Press Ctrl+O to view them.
- `/parallel [count]` shows or saves the maximum concurrent calls per local batch across all tabs. The default is 4. Use `/parallel 1` to run calls one at a time. The batch total and filename preview are independent of this limit.
- `/maxsteps` shows the current per-request model-turn limit; `/maxsteps N` updates it for the active agent.
- `/usage` shows detailed token usage for the active agent in a styled, read-only report panel: a Context section (remaining-context bar plus used/total/left counts), input/output/total tokens, cache-read/write sums with reported-request coverage, the missing-completion count, legacy uncertainty, the cached share (reported subset), and a rolling last-five-requests breakdown with per-request counts and cache diagnostics when available. It is safe while that agent is working. See [Session token usage](token-usage.md#detailed-view-usage).
- `/statusline` opens a toggle list for bottom-panel segments (remote, mode, model, think, ws, ctx, step, tok); Space toggles, Enter applies. `/statusline <name> on|off`, `/statusline hide|show a,b`, `/statusline show`, and `/statusline reset` work without the picker. Remote and mode hide the `[REMOTE]` and `[INTERACTIVE]` capability tags in the composer border; model and think independently hide the model name and thinking level in the execution row (the model toggle also hides the provider name in the metrics bar); ws, ctx, step, and tok hide metrics-bar fields. The `AR` autoreview badge always shows first in the composer border when `/autoreview` is on and is never hidden by `/statusline`. Once the full metrics row would exceed 80% of the terminal width, the workspace shortens to its last two folders with the root/home prefix preserved before further compression: the row then reduces the context meter to a percentage and collapses token counts to their total. Fields return as space permits. Use `/statusline show` to inspect the full values for enabled fields at any width, including the border badges and execution-row model info. Changes on main persist to `statusline_hidden` in config.toml.
- `/theme` opens a terminal-only picker with a live Markdown and status preview. Use Up/Down and Enter to apply, or Esc/Ctrl+C to cancel. It includes Default (Auto) and 29 dark/light palettes from Catppuccin, Dracula/Alucard, Gruvbox, Solarized, Nord, Tokyo Night, One, Rosé Pine, Everforest, Kanagawa, Ayu, Flexoki, Night Owl/Light Owl, Monokai, and GitHub. See [Configuration](configuration.md) for theme IDs and source palettes. The choice recolors retained and future terminal output, updates the browser's pinned-prompt accent and background, and saves to the user config from any agent tab.
- `/diff` and `/diff N` expand the latest write/edit diff preview (see below).
- `/bash <cmd>` runs a shell command in the active agent's environment (e.g. `/bash pwd`); Ctrl+C cancels a running `/bash` without exiting qcode.
- `/compact` summarizes old context to make room for new work; `/compact show` opens the compacted context (system + summary + recent tail) in a history-style debug view.
- `/export`, `/export pretty`, and `/export raw` save a readable conversation export or the full styled transcript as standalone HTML (`qcode-session-<mode>-<timestamp>.html` in the workspace; custom paths are not accepted). Use `/export debug` for a [JSON debug trace](#debug-exports). See [HTML exports](#html-exports).
- `/help [command]` lists all slash commands or explains one command (the leading `/` is optional in the name).
- `/exit` and `/quit` save the session and exit qcode.
- `/history` opens a searchable, newest-first list of completed prompts for the active agent. Select a prompt to read only that prompt and its final response; leaving the browser restores the conversation view without changing its reading position.
- `/memo [text]` saves a global scratchpad memo without disturbing agent work, or opens the manage view when text is omitted. Quick-capture works while idle and while busy, preserves drafts, and never triggers model work. The manage view lists memos newest-first with add/edit/del and put-to-prompt on Enter (fills the input without submitting; non-empty drafts require replace confirmation; put defaults to remove with opt-in retain). See [Memos](memo.md).
- `/tool` opens the active agent's tool list. Type to filter, Space toggles, and Enter applies; `/tool <name> on|off` changes a tool directly, for example `/tool shell off`. File, shell, image, skill, and web tools can be toggled. Web tools start enabled outside the sandbox and disabled inside it. Enabling either web tool also allows sandboxed shell commands to use the network; disabling both blocks networking. Plan and Skill Plan modes restrict the available list; use `/interactive` to control normal-mode questions. See [Web tools](web-tools.md) for web access.
- `/plan [request]` enters read-only Plan mode. Include a request to start planning immediately. Choose whether to implement the submitted plan in the confirmation panel; press `v` there to review the plan first, or Alt+P in Plan mode to reopen it. See [Plan mode](plan-mode.md).
- `/todo show` opens the active agent's execution checklist in a scrollable view. Unlike `/plan`, the todo list is an execution-time checklist: the model maintains it with its `todo_add`, `todo_update`, and `todo_done` tools while implementing, and each tab owns its own list. Every new prompt starts with an empty checklist, including follow-ups. Steering during a run keeps the active list. The terminal archives completed lists on completion and unfinished lists when the next prompt starts. A live `Todo n/m` panel also sits above the steer/queue area while work is incomplete; see [Execution checklist panel](#execution-checklist-todo-panel).
- `/interactive on|off` controls normal-mode questions for the active agent and saves the default for future sessions to the user config; `/interactive` reports the setting. See [Interactive questions](interactive-mode.md).
- `/autoreview on|off` toggles automatic code review after main finishes (main-tab only, works while busy); bare `/autoreview` opens the reviewer provider/model picker for any configured provider (bypasses `/agent allow-models`); `/autoreview runs [n]` shows or sets the maximum reviewer passes per change (1-10, default 3). When on, an `AR` badge shows first in the composer border. After main becomes fully idle with an empty queue, a reusable `review` tab runs the review only when main actually changed files, including delegated edits attributed to main's callback — read-only answers (for example "is this issue fixed" with no edits) never trigger a review. The agent decides: it can also opt out by starting its final response with `[skip review]` (also `no review needed`, `no review required`, `no code review needed`). Otherwise the reviewer runs (read-only plus shell for diffs; self-serves `git diff` when available, otherwise uses main's summary plus changed files), main judges the free-form verdict and applies a fix, then another review runs until the configured cap is reached or new read-only or skipped work cancels the chain. Reviewer, toggle, and run limit persist globally like `/interactive`.
- `/skillplan [idea]` enters Skill Plan mode. Include an idea to start designing the skill immediately. Choose Create skill in the confirmation panel to write it; press `v` there to review the draft first, or Alt+P in Skill Plan mode to reopen it. Both planning commands treat all following text as a request. See [Skill Plan mode](skillplan.md).

## Saved sessions

Tab opens **Rename**, **Pin/Unpin**, and **Delete**, in that order, for the highlighted session. Use Up/Down and Enter in the menu, or Esc to return to the list. Short menus scroll to keep the selected action visible. Rename starts with the custom name and supports UTF-8 text, Left/Right, Home/End, Backspace/Delete, and Ctrl+U to clear. Enter saves trimmed text; an empty name restores the automatic label; Esc discards edits.

Delete opens a confirmation showing the session's name, with **Cancel** selected by default. Up/Down chooses Cancel or Delete; Enter applies the choice. Cancel or Esc returns to the actions menu; Ctrl+C closes the picker. Deleting another session retains the filter and selects the next matching row at the deleted position, or the previous row if it was last. An empty list stays open; clear the filter with Ctrl+U or exit. Removal errors appear inline and the list refreshes to reflect any metadata already removed.

If you launch in `~/app` and register `~/api`, terminal `/resume` finds the same saved session in either directory. Selecting it from `~/api` reopens `~/app` using the same workspace switch as `/sessions` and restores the saved active directory. The picker shows the owning workspace for a linked entry. Renaming, pinning, or deleting that entry affects the one saved session everywhere. Temporary directory switches do not create links.

**Ctrl+D** opens **Delete all** directly from the session list, as shown in the keyboard hints. It requires confirmation, with **Cancel** selected by default; Cancel or Esc returns to the list with the filter and selection intact, and Ctrl+C closes the picker. It removes every saved session, custom name, and pin in the current workspace, including entries hidden by the filter; linked sessions owned by other workspaces are unaffected. The hotkey works even when the filter matches no rows. If the current session is saved, Delete all prepares a fresh conversation and removes its snapshot last, after the other removals succeed. A failure retains the current conversation and refreshes the picker to show partial removal. An unsaved current conversation stays open.

Deleting the current session requires all local agents to finish or cancel. It clears all tabs, drafts, conversation history, plans, token totals, work history, added directory grants, and provider session identity, then returns to a fresh composer with one main agent. That agent keeps the current main agent's provider, endpoint, model, thinking level, runtime settings, skills, and tool selections, even when another tab was active. If preparing the replacement or deleting files fails, the current conversation stays open. The empty replacement is saved only once it contains ordinary savable content.

`/sessions` uses the same picker over every workspace, headed `Sessions | Marked: N`. Each row carries a folder column with the workspace folder name, the filter matches workspace paths as well as names and previews, and the highlighted session shows a `Workspace:` line with its full path. Enter on a session in the current workspace restores it in place, exactly like `/resume`. Enter on another workspace's session saves the current session, leaves the UI without printing the exit banner, and rebuilds the UI in that workspace with the session restored and the original launch flags (provider, model, sandbox, and so on) preserved; browser remote connections do not survive the switch. A busy agent blocks the cross-workspace switch. Unlike `/resume`, whose Ctrl+D deletes only this workspace, Ctrl+D in `/sessions` deletes every saved session in all workspaces, and marked deletions (Ctrl+X under changing filters, then Delete) can span workspaces. Those global deletions follow the same current-session rule: when they include the current session, the conversation is thrown away and a fresh empty session starts in the same workspace, never saved again under the old ID; when the current conversation was never saved, Delete all removes the files and leaves the open conversation untouched. A global Delete all or marked deletion that includes the current session removes the non-current sessions first and deletes the current snapshot last, only after that sweep succeeds — a partial failure keeps the current conversation open with its saved file intact and refreshes the picker to show what was removed. The standalone `qcode sessions` manager remains the way to browse sessions before starting qcode.

Each row shows its name or automatic conversation preview, prompt activity time, agent count, a current-session marker (`<<CURRENT>>`), and a distinct pin marker (`◆`, or `^`). Current sessions without a name or preview show the current marker without an "Untitled session" label. Filtering matches custom names and automatic previews. Pinned sessions appear first; both groups keep their prompt-recency order until an accepted user prompt, including queued prompts and steering from the terminal or browser. Rename and pin changes preserve recency and selection; if a renamed session stops matching the filter, the first remaining match is selected.

A panel beneath the list uses the available command-view space for the saved session preview: the latest message of its main tab, redacted for display. Listing reads only this preview metadata rather than the saved transcript, which keeps the picker responsive in workspaces with many or large sessions. The preview sits in a rounded `PREVIEW` box below the session list, which shows up to eight rows, with a blank line before the keyboard hints and any inline error. Redaction still applies, and cursor movement and other terminal controls are removed. Small terminals reduce preview lines before list rows and hide the preview when needed. Edit and restore errors remain visible inside the picker.

Interactive sessions autosave changed state every two seconds and after agent events and commands, with a final save on clean exit or session switch. Each launch starts a separate session; resuming continues the selected session. Multiple processes can resume and save the same session. Each save atomically replaces the complete conversation snapshot without merging; the last successful save wins. Resume's read and redaction rewrite share a brief OS transaction lock with saves and deletions, so opening a session cannot overwrite a save made during that rewrite. The hidden `.snapshots.lock` file stays in place; the OS releases the lock when the transaction or process ends. Names and pins each use independent atomic replacement, so autosaves never overwrite those edits. Deletion removes the custom name and pin first, then the snapshot, without parsing them; corrupted sessions can be deleted. A later autosave from another process may recreate a deleted session. Current-session deletion never saves the departing conversation; subsequent saves use the replacement's new ID. Old per-session `.lock` directories are ignored. Sessions containing only slash commands, unsent drafts, settings, or idle agent tabs are not saved; saving starts with user conversation or recorded agent work, including queued prompts. Previously saved empty sessions remain available for manual deletion. Demo/one-shot runs are not saved. `/new` still resets only the active agent within the current saved session.

Unreadable, incompatible, or unfilterable snapshots remain listed as **Unavailable** without hiding healthy sessions or exposing rejected conversation data. `/resume <session-id>` loads that session directly without listing unrelated snapshots.

Resume restores all agent tabs, providers, and models, each agent's pinned latest prompt, conversation messages and images, retained styled output (including events, errors, thinking, and diffs), expandable diff data, drafts, reading positions, tool/skill settings, context accounting, and token totals. Existing directory grants are restored when their paths remain valid under current protections; discarded grants produce a notice. Provider credentials come from current configuration and are not saved. The retained history limit remains 5,000 lines per tab; terminal dimensions can change wrapping.

Sessions live outside the workspace: `$XDG_STATE_HOME/qcode/sessions` on Linux (default `~/.local/state/qcode/sessions`), `~/Library/Application Support/qcode/sessions` on macOS, and `%AppData%/qcode/sessions` on Windows. Canonical workspace paths identify session groups, so symlink aliases share sessions and separate worktrees do not. Snapshots contain conversation and tool output and use private file permissions where supported. Sessions are retained without automatic deletion. Custom names and pins live independently in `metadata/<session-id>.name.json` and `metadata/<session-id>.pin.json` beneath the workspace's session directory. Missing metadata means unnamed and unpinned. Metadata errors are reported while valid conversations can still be restored.

After a crash, recovery uses the latest successful checkpoint and marks unfinished agents interrupted. It preserves saved output but never automatically reruns tools or model requests. Unresolved tool results are marked as having an unknown outcome before the next user-directed run. Files on disk and external processes are not rolled back. Session-save errors are shown; a failed save prevents switching away from the current session. The exit banner confirms **Session saved!** only after a successful final checkpoint. Empty sessions report that there is no new conversation to save; failed final saves report failure even if an earlier checkpoint exists.

## Steering and pending work

While an agent is busy, terminal Enter steers its current task; Tab queues a separate task (slash-command Tab completion still works). Browser Enter and **Steer** steer, **Queue** queues, and Tab keeps native focus navigation. Idle submission starts an ordinary task. Steering during manual `/compact` is unavailable and keeps your draft; Tab can queue work.

A steer waits for the streaming response or executing tool to finish. Completed output and side effects stay recorded. Unanswered approvals and questions are withdrawn, and unstarted tool actions are skipped before replanning. Esc defers terminal approvals or questions and opens the composer; Esc from the composer returns to the deferred interaction. For a round with several questions, deferring also keeps the answers collected so far and the question you were on. Ctrl+C cancels active work.

When the model requests two or more independent local reads (only `read`, `list`, `search`, or `view_image`) in one response, qcode can run up to four at once by default. The batch is automatic. Single calls, mixed turns (including edits and shell commands), and turns requiring per-action review stay sequential. File access questions are handled one at a time before any worker starts. Results, including errors and images, are returned in request order.

A pending steer before a batch commits stops further launches. In-flight reads finish, the entire staged batch is discarded, and each call gets a skipped result before replanning. If the whole batch commits first, it stays recorded even when a steer arrives during display or checkpoint publication. See [batch review](trust-model.md#local-read-batches) for the release policy. While a batch runs, progress reads `Parallel Read + List + Search + View Image (6 calls)` (only the tools present). When the batch commits, it emits one `Parallel (N calls)` parent activity followed by indented tree-branch sub-actions (`├─ Read …`, `├─ List …`, …, `└─ View Image …`) without repeating `Parallel`.

A response containing only `write` and `edit` calls to independent files under the working directory can likewise run concurrently, up to the `/parallel` limit (default 4). Responses mixing in other tools, needing approval, or targeting overlapping paths — including symlinks or hard links to the same file — stay sequential. Results and diffs appear in request order; steering or cancellation stops new launches, and a write already in progress can finish. See [local write batches](trust-model.md#local-write-batches).

Steering belongs to the current task and its one final answer. The newest pending steer replaces earlier pending steering; delivered instructions remain in the conversation. Pending steers and queued tasks are shown only in the pending panel until the agent engages with them; their prompt then joins the transcript ahead of the resulting output. Pending work shows steering separately from queued tasks. Detailed steering lifecycle messages appear only with `/verbose` enabled. Alt+Q opens the pending panel: Up/Down selects, Page Up/Down scrolls, Delete removes a pending item, and Esc or Alt+Q returns to the composer. Browser pending items have **Remove** controls. Removal stops working once a steer starts replanning. Task cancellation or failure cancels undelivered steers while FIFO work continues. If the task finishes before a steer is accepted, the submission is rejected and its draft is preserved; it cannot steer a different task automatically. Resuming a session marks unfinished work interrupted without resubmitting it.

The terminal groups pending input under separate headings, without inline source or lifecycle labels:

```text
Steer
 ╰─ adjust the button to be more flexible

Queued | Alt+Q: expand
 │  1. after that please commit the code
 ╰─ 2. The commit message should be as short as possible
```

ASCII mode uses `|` and `+-` for the tree connectors. Wrapped and multiline prompts keep their indentation; each item retains its identity for selection and removal.

## Execution checklist (todo) panel

For multi-step work the model keeps one execution checklist per agent tab with `todo_add`, `todo_update`, and `todo_done` (titles are one line, at most 20 items). It is separate from `/plan`: plans are one-shot handoffs, while the todo list is updated during implementation. Every new prompt starts with an empty checklist, including follow-ups. Steering during a run keeps the active list. The terminal archives completed lists on completion and unfinished lists when the next prompt starts. Sub-agents keep their own lists and never inherit the caller's; starting implementation clears any pre-plan todo list along with old conversation history, `/new` clears both, and saved sessions restore it.

While items remain incomplete, a live panel sits directly above the steer/queue area so progress stays visible without opening a viewer:

```text
Todo 1/3 | Alt+T: expand
[ ] design retry helper
◐ cover timeout + invalid token cases
[x] run focused tests
```

`[ ]` is todo, `◐` (`[-]` in ASCII mode) is doing, and `[x]` is done. The collapsed panel shows up to three items, preferring unfinished items in creation order; when fewer than three unfinished items remain, the most recently finished items backfill the remaining slots (with their `[x]` marker). `Alt+T` (or `Alt+Shift+T`) expands it to scroll all rows in creation order, and `Esc` collapses an expanded panel. The header shows `Todo done/total` plus the expand/close hint, or `Todo n/m Alt+T` on very narrow terminals. The panel hides when the list is empty or every item is done; a finished list is archived once to the transcript as a checklist group. Use `/todo show` to review the latest checklist in a scrollable view at any time.

## Activity events

The terminal and browser remote start with a clean transcript. While a tool runs, its row shows the action and target, for example `Editing main.go (⠋)`. Consecutive edits update that row with the latest file. When the agent moves on, the row settles as `Edited main.go`. Parallel batches of local reads or independent file changes render under a single `▸ Parallel (N calls)` row with indented tree-branch rows (`├─`/`└─`) grouped by tool type across the batch — for example `├─ List src/` and `└─ Read a.txt, b.txt` (up to four distinct targets plus an ellipsis per tool); a following sequential call starts its own top-level row. Expanded details and non-interactive output keep each parallel call as its own indented tree-branch row under `✓ Parallel (N calls)`. Waiting for a provider shows `Waiting (⠋)`, and streamed reasoning shows `Thinking (⠋)`. When the stream finishes, the row shows its elapsed time, such as `▸ Thought for 3s`. Shell calls show `▸ Shell` while running and settle into a short command list, such as `▸ Shell · git status, git diff`. Expand details to see the command arguments. Agent messages, warnings, tool failures, and approvals remain visible. Question text and choices appear in the temporary panel.

Press **Ctrl+O** to expand the selected tab’s retained history, including earlier thinking, individual actions, output previews, and diffs. Press it again to collapse the details. A muted shortcut hint follows the latest activity while the agent works. In the browser you can click it. The shortcut also works after completion. Each viewer and agent tab has its own selection. Raw exports include the recorded detail in either view.

## Scrolling

Use Page Up and Page Down to scroll through qcode's output history, including while an agent is running. Each page retains two visible rows from the previous page for reading context, including wrapped text. Very short views move at least one row. While paused, Up and Down move a single row for finer control; they keep editing the prompt once the live view resumes. Scrolling back pauses the live view: new output is still recorded, but the page you are reading stays in place. Page Down to the latest content resumes live output.

When the current view is above the end of the output, Home jumps to the oldest retained transcript row and End jumps to the latest content and resumes live output. When the view includes the end of the output, Home/End move the prompt cursor to the beginning/end. This depends on the visible position, including after resizing or changes to the prompt layout. History browsing is per agent tab; an expanded queue does not change these Home/End bindings. In the `/remote` browser page, use the **Beginning** and **Latest** buttons, or Home/End while focus is outside text fields, command panels, and the expanded queue list. Home/End keep their normal editing behavior in browser text fields.

Each agent tab remembers its reading position across tab switches and terminal resizing. Completion and cancellation do not force a paused view to the bottom. Directory approval requests return to live output so the question is visible before you answer. History is bounded; if the content you were reading is evicted, the next repaint shows the oldest retained content.

## Thinking streams

In the expanded view, provider-delimited thinking streams in subtle gray and answers use normal Markdown styling. Ollama uses `message.thinking`; OpenAI-compatible providers may use `reasoning_content` or `reasoning` deltas.

## Diff previews

In the expanded view, `write` and `edit` tool calls display numbered, 10-line Codex-style diff previews with a file summary, change counts, guided body, and colored additions, removals, and hunk headers. Use `/diff` or `/diff N` in either view to inspect stored diffs in the temporary report panel (starting at the latest diff or diff `N`, with Left/Right or Alt+Left/Alt+Right to switch between saved diffs; successive edits to the same file are combined into that file's single diff, so navigation steps between files rather than individual one-line edits; remote/non-fixed views expand the diff in the transcript); tool results sent back to the model remain plain text.

## Run completion notice

Runtime notices use the theme’s muted gray. Compaction messages read `Conversation compacted.`, and successful runs end with a notice such as `Completed in 12s (09/27 10:15) · 82 tokens/s`. Archived Todo lists use the same gray and show each item on an indented row. The rate is the output tokens reported for that run (including reasoning tokens) divided by the cumulative time spent in model calls, excluding tool execution and approval waits. Rates below 10 show one decimal place when fractional, and rates at or above a thousand are compacted with `K`/`M` suffixes. It is omitted if any model call in the run did not report its output count.

## HTML exports

Use `/export` or `/export pretty` to save a readable conversation export. Each
agent has its own tab, with completed prompts and final responses ordered oldest
first by submission time. Each exchange starts as a prompt card; select a card
to reveal its full response. Responses render as Markdown, including code blocks
and tables. Closed agents with completed history are included. Consultations,
unsuccessful requests, and work still in progress are omitted from this view.

Use the **Show detailed tool events** checkbox to reveal recorded operations
such as shell commands, file edits, searches, and agent actions. Events are
hidden by default and appear in the exchange where they ran. qcode retains up to
256 concise events per request; tool output is not included. Older saved sessions
may not have structured tool events to display.

Use `/export raw` for the full styled transcript, including tool activity,
thinking, errors, and diffs. Raw exports use the full available archive, including
output removed from the terminal's 5,000-line viewing window or by `/clear`.

Both modes generate a standalone HTML file. The terminal saves it in the
workspace as `qcode-session-<mode>-<timestamp>.html`; browser remote control
downloads the same document. Filenames include subsecond precision. Custom output
paths are no longer accepted: `/export report.html` shows the new command usage.

Pretty exports initially select the active agent. Use the tab bar to switch
agents; Left/Right and Home/End work while a tab has keyboard focus. Printing
includes all agents. Without JavaScript, all agent sections remain readable.
Images in Markdown appear as links, so opening an export does not fetch them.

Pretty exports use the saved request journal, so recorded work survives context
compaction, `/new`, and session restores. Older sessions without a journal may
have no structured prompt history; use `/export raw` to read their available
transcript instead. Times use the exporting machine's local timezone and show
the UTC offset.


## Debug exports

Run `/export debug` in the session you want to investigate. The terminal writes
`qcode-session-debug-<timestamp>.json` in the workspace. The browser downloads
the same JSON. Review it before sharing. Export redaction applies, but prompts,
source code, command output, images, and other private data can still be present.

The file includes the work history, terminal transcripts, and a chronological
`trace.events` list across agents. Follow `agent_id` and `request_id` to isolate a
task. For each request, look up each `data.Messages` index and the `data.Tools`
index in `trace.values` to reconstruct the messages and tool schemas. Indices
start at zero. Identical payloads share one entry to keep long sessions smaller.

The trace captures qcode's calls to provider adapters, including system prompts,
model options, streamed text grouped by kind, responses, usage, and errors.
Tool events include arguments, results as returned to the agent, diffs, and
reasons for skipped actions. Tool limits and read approvals still apply.
Provider-internal retries, HTTP headers, and network frames are outside the trace.

Detailed events stay in memory through context compaction and `/clear`.
Export before leaving the session. After a restore, `restored_messages` references
the conversation retained in the checkpoint. Earlier individual calls cannot
be reconstructed from that checkpoint.
