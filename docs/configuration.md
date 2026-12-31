# Configuration

Easiest is the interactive wizard, which writes your user config, backs up
the previous file to `config.toml.bak`, and re-validates on save:

```sh
qcode setup
qcode config check
qcode --list-providers
```

`qcode setup` is menuconfig-style (Up/Down, Enter to open/select, Esc to go
back) and covers providers/models, credentials in `0600` key files, theme,
sandbox, interactive questions, and MCP servers. It requires an interactive
terminal. You can also copy [`config.toml.example`](../config.toml.example)
to one of the locations below and adapt it as needed. All fields are optional:

```toml
provider = "ollama"
max_steps = 32
parallel = 4
theme = "catppuccin-mocha"
agent_timeout = "5m"
sandbox = false
sandbox_command_paths = ["~/.local/bin", "~/go/bin"]
auto_compact_threshold = 80
disable_auto_compact = false
interactive = false

[providers.ollama]
base_url = "http://127.0.0.1:11434"
model = "qwen2.5-coder:7b"

[providers.openai]
api_key_path = "~/.config/qcode/openai.key"
model = "gpt-5"
thinking = "high"

[skills]
paths = ["/opt/qcode/team-skills", ".team/skills"]
autoload_paths = [".team/always-on-skills"]
```

`sandbox = true` requests the same isolation as `--sandbox`; an explicit
`--sandbox=false` overrides it. Fresh sessions and `/new` enable both web
tools outside the sandbox and disable both inside it. Enabling either web
tool through `/tool` allows networking for native web tools and sandboxed
shell commands; disabling both restores isolation. Resume restores saved
tool selections, and helpers inherit them. If sandbox startup fails and
qcode continues without it, both web tools start enabled.

`[web_search].backend` selects the search backend without changing tool
enablement. See [Web tools](web-tools.md) for defaults and limits.

`sandbox_command_paths` is a persistent trusted-code allowlist for sandbox
mode. Each entry expands `~`, resolves symlinks, deduplicates, and must be an
existing directory. The filesystem root and any directory overlapping a
protected qcode configuration file are rejected with a startup warning.
Accepted directories are mounted read-only at their original absolute paths
(home stays hidden except these mounts) and prepended to the sandbox `PATH`.
Repeatable `--sandbox-command-path` overrides the configured list. Omitting
the key preserves the existing sandbox behaviour without migration.

`parallel` limits concurrent calls in each local read or write batch. It defaults to 4 and accepts positive integers. Use `/parallel` to check the limit or `/parallel 8` to save a new value from any tab. Each agent uses the new limit starting with its next batch. One-shot runs also read this setting.

In the normal interactive UI, `/model` (including its explicit thinking
level), `/provider` (provider, model, and thinking together), `/maxsteps`,
`/statusline`, `/skill`, and `/agent allow-models` update the user-level file
synchronously when issued from the `main` tab. On Linux this is `~/.local/etc/qcode/config.toml`; other
platforms use the user configuration path shown below. Existing comments and
unrelated settings, including nested tables such as `[redaction]` and `[skills]`,
are preserved. `/statusline` saves the hidden segment list as the top-level
`statusline_hidden` setting. `/theme` is terminal-wide and saves its
choice from any agent tab, including when the selection is Default (Auto).
`/interactive on|off` also saves from any agent tab, setting `interactive` to
`true` or `false` as the default for new sessions. `/autoreview on|off`, the
reviewer picker, and `/autoreview runs <n>` save from the `main` tab only,
setting `autoreview`, `autoreview_provider`, `autoreview_model`, and
`autoreview_runs` as the defaults for new sessions. `autoreview_runs` caps the
reviewer passes per change (1-10, default 3).
Worker-tab `/agent allow-models` edits apply to the live session only; only
`main`-tab saves persist `[[agents.allow_models]]` to the user file.
Other preference changes in worker tabs, demo mode, one-shot mode, and piped
execution remain session-only. `theme = "default"` keeps the terminal's ANSI
palette and background. The named palettes below are available in `/theme`,
with dark choices followed by light choices. Colors from the linked theme
families are adapted to qcode's prompt, Markdown, status, and diff roles.

| Theme family | Dark ID | Light ID |
| --- | --- | --- |
| Catppuccin | `catppuccin-mocha` | `catppuccin-latte` |
| Dracula | `dracula` | `alucard` |
| Gruvbox | `gruvbox-dark` | `gruvbox-light` |
| Solarized | `solarized-dark` | `solarized-light` |
| Nord | `nord-dark` | `nord-light` |
| [Tokyo Night](https://github.com/folke/tokyonight.nvim) | `tokyo-night` | `tokyo-night-day` |
| [One Dark](https://github.com/atom/one-dark-syntax) / [One Light](https://github.com/atom/one-light-syntax) | `one-dark` | `one-light` |
| [Rosé Pine](https://rosepinetheme.com/palette/) | `rose-pine` | `rose-pine-dawn` |
| [Everforest](https://github.com/sainnhe/everforest) | `everforest-dark` | `everforest-light` |
| [Kanagawa](https://github.com/rebelot/kanagawa.nvim) | `kanagawa-wave` | `kanagawa-lotus` |
| [Ayu](https://github.com/ayu-theme/ayu-colors) | `ayu-dark` | `ayu-light` |
| [Flexoki](https://stephango.com/flexoki) | `flexoki-dark` | `flexoki-light` |
| [Night Owl](https://github.com/sdras/night-owl-vscode-theme) | `night-owl` | `light-owl` |
| [Monokai](https://monokai.pro/) | `monokai` | — |
| [GitHub](https://primer.style/foundations/color) | `github-dark` | `github-light` |

Command-line flags, environment variables, and higher-priority configuration
files retain their usual precedence.

`skills.paths` adds directories to the built-in skill locations. Paths from all
configuration layers are appended from lowest to highest priority. Blank paths
are ignored and duplicate trimmed path strings are kept only at their first
occurrence, so their ordering is stable. Absolute paths are used as written;
relative paths are resolved from the selected workspace, and `~` expands to the
current user's home directory. A missing directory is kept in the `/skill` hint
and contributes no skills.

`skills.autoload_paths` also adds directories to discovery and enables every
valid skill in them at the start of a new interactive or one-shot run. These
directories are searched after `skills.paths`, so later definitions win on name
collisions. The setting is additive across configuration layers, with the same
path expansion and deduplication rules as `skills.paths`. Only skill names and
descriptions enter the initial prompt; full `SKILL.md` files are loaded on
demand. `/skill` can change the selection for the active agent tab. Resumed
sessions keep their saved skill selection, including always-load flags and
cached bodies. A missing directory contributes no skills; a discovery error
produces a startup warning. Legacy `autoload_paths` entries are always lazy.

The new representation `[[skills.autoload]]` marks autoload directories as
lazy or always-load (full text eagerly injected):

```toml
[[skills.autoload]]
path = ".team/always-on-skills"
always_load = true

[[skills.autoload]]
path = ".team/lazy-skills"
always_load = false
```

`always_load = true` directories behave like `autoload_paths` except their
valid skills start as always-loaded: the full `SKILL.md` (same header format
as the `skill` tool, wrapped as untrusted reference data with no extra
authority) is prepended after the system prompt and those skills are excluded
from the lazy catalog so no skill is counted twice. Oversize or unreadable
always skills warn and fall back to lazy. Both forms are additive across
layers; an `always_load = true` mark is sticky. In `/skill`, autoloaded
skills show an `(auto)` / `(auto-always)` badge, and the stacked context bar
splits system vs must-load vs lazy vs other vs remaining with no duplication.

`skills.selected`, `skills.selected_always`, and
`[skills.workspaces."<dir>"]` persist an explicit `/skill` selection for new
runs:

```toml
[skills]
selected = ["review-go"]
selected_always = []

[skills.workspaces."/absolute/path/to/project"]
selected = ["project-local-skill"]
selected_always = []
```

`/skill`, `/skill name`, `/skill name!`, and `/skill none` on the `main` tab
save the active selection here, preserving comments and unrelated tables.
Global skills (from `~/.qcode/skills` or absolute/`~` `skills.paths`) are saved
under `[skills]`; workspace-local skills (discovered only from
`<workspace>/.qcode/skills`, `<workspace>/.agents/skills`, or relative
`skills.paths`) are saved under `[skills.workspaces."<canonical-dir>"]` so
switching to another project does not warn about or overwrite another project's
local skills. `selected_always` entries must also appear in `selected`, and
workspace keys must be absolute or `~/...` directory paths. Both global and
per-workspace lists use override semantics: a higher-priority layer with a
non-nil list (including an explicit `[]`) replaces lower layers, unlike
additive `paths`/`autoload`. At startup the global selection and any matching
workspace selection for the current working directory are unioned with autoload
(always wins); unknown or missing skills for the active workspace warn and are
skipped. Resumed sessions keep their saved skill selection, including
always-load flags and cached bodies, and `/new` keeps the active tab selection.

`interactive` defaults to `false`. When enabled in a terminal session, normal
mode may ask up to three distinct, focused questions per submitted prompt.
`/interactive on|off` changes the active agent's setting and saves the default
for new sessions to the user config; restored agents keep their saved setting.
One-shot, piped, non-TTY, and `--json-events` runs never ask blocking questions.

The qcode repository also contains optional official release skills in
[`docs/skills/`](skills/). Browse that collection and decide whether any of
its skills are useful for your work.

`agent_timeout` controls how long `main` waits for a batch of agent consultations
in interactive mode. The default is **five minutes**, allowing time for local
models to answer a focused question. Set a positive duration such as `"90s"`,
`"5m"`, or `"15m"`; zero, negative values, and invalid durations are rejected.
`--agent-timeout 90s` overrides the config value. Changes apply at startup,
including to resumed sessions.

The deadline starts when the batch is submitted and includes queue time. It is
shared by the batch, so waiting for several agents does not multiply the timeout.
Completed replies are kept; failed or expired consultations are reported and
skipped. This setting applies to `consult_agents`, not ordinary user prompts or
background tasks submitted through `delegate_task`.

## Allowed sub-agent models

`[[agents.allow_models]]` is a human-curated roster of models `main` may use
for sub-agents. Each entry names a provider-qualified model plus a hardness
role; there is no thinking level in the file:

```toml
[[agents.allow_models]]
provider = "openai"
model = "gpt-5"
role = "smart"

[[agents.allow_models]]
provider = "openai"
model = "gpt-5-mini"
role = "balanced"

[[agents.allow_models]]
provider = "openai"
model = "gpt-4.1-mini"
role = "cheap"
```

`role` is `smart` (hard reasoning), `balanced` (routine work), or `cheap`
(mechanical work). Entries may mix providers; identity is the provider/model pair.
Main calls `list_allow_agent_models` to see the complete roster and each backend's
thinking capabilities and availability, then passes `provider` and `model` to
`create_agent`. Thinking levels are selected at runtime and never persisted here.
Legacy `thinking_level` keys decode but are ignored.

A nonempty roster restricts main-created children to its listed pairs. An empty
roster uses main's current provider and model. If no curated choice is usable,
main reports the setup or discovery error instead of falling back. Human-created
tabs and existing agents are unaffected. Same-provider children inherit main's
endpoint; other providers use their own connection profile and credentials.

Higher-priority lists replace lower-priority lists. An explicit empty override is:

```toml
[agents]
allow_models = []
```

Entries are trimmed, roles lowercased, deduplicated by provider/model (last wins),
and sorted. Invalid rows are ignored with `qcode config check` warnings.

`/agent allow-models` opens a provider list with selected counts and setup hints.
Enter edits a provider; type filters models, Space cycles off/smart/balanced/cheap,
and Enter saves that provider and returns. Esc discards the current edit; earlier
saves remain. Saved models absent from discovery remain editable and marked not
listed. Discovery errors preserve saved selections.

`/agent allow-models list [provider]` shows all providers by default.
`/agent allow-models clear [provider]` clears the current provider by default;
`clear --all` clears the complete roster. Main-tab saves persist atomically to
the user config while preserving comments and unrelated tables. Empty saves
write an explicit empty list so lower-priority selections do not reappear.
Worker-tab edits remain session-only; persistence failures are reported.

## Provider connection profiles

Each provider can have its own optional `[providers.<name>]` table containing
`base_url`, `api_key_path` (preferred), `api_key` (deprecated inline),
`model`, and `thinking`. Built-in profiles are `ollama`, `ollama-cloud`, `openai`, `gemini`,
`opencode-go`, and `chatgpt`. Named instances add a `type` field identifying one
of these kinds; see [named instances](#named-provider-instances). Profiles do not
change the active provider by themselves; the root `provider` selects the
startup default, and `/provider` changes the active terminal tab.

```toml
provider = "openai"

[providers.openai]
api_key_path = "~/.config/qcode/openai.key"
model = "gpt-5"
thinking = "high"

[providers.ollama]
base_url = "http://127.0.0.1:11434"

[providers.gemini]
api_key_path = "~/.config/qcode/gemini.key"
model = "gemini-3-flash-preview"
thinking = "high"
# Optional; the official endpoint uses the native GenerateContent API by
# default. Set base_url only to route through an OpenAI-compatible proxy.
# base_url = "https://generativelanguage.googleapis.com/v1beta"
```

Profiles merge **field by field** through the usual config layers. An omitted
field inherits; an explicit empty string clears a lower-priority profile value
and lets the provider use its built-in endpoint or no configured key. Higher
priority flags/environment still win. ChatGPT uses `[chatgpt].oauth_path`, not
an API key; `[chatgpt] transport` selects `"websocket"` (the default on the
official SIWC endpoint, with bounded HTTP/SSE fallback) or `"http"` (HTTP/SSE
only), and `QCODE_CHATGPT_TRANSPORT` overrides it. `providers.chatgpt.api_key`, `providers.chatgpt.api_key_path`, or
root `api_key` with `provider = "chatgpt"` is invalid and fails startup (use
OAuth). Edit profiles in config and restart to load changes; `/provider` does
not prompt for or edit keys.

`api_key_path` points at a file holding only the key (one line, no quotes).
The file must be a regular file (no symlink) of at most 64 KiB. Unix requires
mode `0600` or `0400`, and Linux also checks that the current user owns it.

On Windows, qcode checks ownership and the access control list before reading
or replacing an API key or ChatGPT OAuth file. The current user must own it.
Access grants may name only that user, SYSTEM, or the built-in Administrators
group. This includes inherited grants. qcode rejects missing, empty, or
unsupported access lists and creates new files with inheritance disabled and
access limited to the current user. Keep credentials in a private directory
on a filesystem that supports Windows permissions. If an existing file has
broader access, restrict its permissions or choose a new path in `qcode setup`.

qcode expands `~` and `$VAR` and resolves relative paths from the config
file that declares them. A profile with
both `api_key` and `api_key_path` fails to load; keep one source (prefer the
file or env). A missing, unreadable, or wrong-permission key file warns at
startup and leaves the provider without a key (the `/provider` picker shows
Need Setup First); fix it and restart. `qcode config check` reports the same
problem as an error with a hand-fix. File contents are registered for startup
redaction like inline keys.

Root `provider` remains the global default selection. Root `base_url`,
`api_key`, `model`, and `thinking` plus `[provider_models]` /
`[provider_thinking]` are deprecated but still run; `qcode config check` warns
with a move suggestion (for example `root api_key -> [providers.<owner>]
api_key_path`). New per-provider defaults belong under `[providers.<name>]
model/thinking`, which win over remembered and root values. Dotted keys
(`providers.openai.api_key`) and table form (`[providers.openai]`) are
parser-equivalent; style alone never warns.

Legacy root `base_url` and `api_key` remain accepted. Each legacy connection is
bound to the provider declared in that config layer, otherwise to the provider
inherited from lower layers, otherwise to `ollama` (for migration provenance).
For backward compatibility, provider-less legacy credentials also act as global
defaults: when no provider is known yet, they apply to any `--provider` selection
until an explicit `[providers.*]` profile overrides them. A later layer changing the
default does not reassign those credentials. Explicit profile fields win over
legacy values in the same layer. On a successful main-tab `/provider` save,
legacy assignments in the **user file only** move into that original provider's
profile before the default changes. Existing profile fields and comments are
preserved. System/executable layers are not rewritten, and resolved environment
or flag credentials are never copied into config.

Launch `--base-url`, `--api-key`, `QCODE_BASE_URL`, and `QCODE_API_KEY` overrides
stay associated with the provider selected at launch, including when switching
back to it. Switching to another provider uses its own profile/defaults instead
of forwarding the launch overrides. Provider-specific environment keys remain
available for their matching provider: `OLLAMA_API_KEY` for Ollama Cloud,
`OPENAI_API_KEY` for OpenAI, and
`GEMINI_API_KEY` (preferred) or `GOOGLE_API_KEY` for Gemini. At startup, key
precedence is `--api-key` > `QCODE_API_KEY` > provider-specific environment key
> `[providers.<name>].api_key_path` > deprecated inline `api_key` / legacy config.
For Gemini, `GEMINI_API_KEY` takes precedence over `GOOGLE_API_KEY`. Ollama Cloud
requires a key and a model at launch; see [Ollama Cloud](providers.md#ollama-cloud)
for setup and HTTPS proxy configuration.

Main-tab `/provider` writes root `provider` and `[providers.<name>]`
model/thinking together atomically so switching back restores it; an empty
thinking selection removes the profile thinking override, as `/model` does.
Main-tab `/model` likewise updates the current provider's profile entry.
Deprecated root `model`/`thinking` and `[provider_models]`/`[provider_thinking]`
entries for that provider are removed. Other tabs stay session-local. If saving fails, the
live switch remains active and a warning says the default was not saved.
`--provider`, `QCODE_PROVIDER`, and executable-adjacent config can still override
the saved default at the next startup. New terminal tabs use the creating tab's
provider; existing tabs are never switched implicitly. Saved sessions restore
individual providers but get credentials from current config, not checkpoints.

## Config check

`qcode config check [--json]` validates every existing `config.toml` layer plus
their merged result without starting a session. Errors exit non-zero (bad TOML,
unknown provider, ChatGPT with a key, both `api_key` + `api_key_path`, illegal
values, missing/unsafe key files). Warnings exit zero (deprecated root
`base_url`/`api_key`/`model`/`thinking`, inline `providers.*.api_key`,
`provider_models`/`provider_thinking`, plus `[[agents.allow_models]]` roster
issues: empty model, unknown provider, unknown role, invalid UTF-8, and ignored
stale `thinking_level`). Every finding names the file, the dotted
key path (for example `providers.opencode-go.api_key`), what is wrong, and how
to fix it by hand. Human output is the default; `--json` emits
`{"files": [...], "issues": [...]}`.

Startup runs the same check before a real session. Commands that return before
the check are `--demo`, `--version`, `--list-providers`, `config`, `setup`, and
`update`. `qcode sessions` opens its picker before the check, but a session it
launches re-enters startup with `--cwd …` and is then checked normally. No issues stays
silent. Errors print the same report plus a `qcode config check` tip and fail.
Warnings print the same report plus the tip, then wait for Enter in an
interactive terminal so the problem is seen; piped / `--json-events` runs only
print and continue. For a non-ChatGPT launch provider with a nonempty effective
API key, startup filters errors for that provider's `api_key_path` (including
missing, invalid, or unsafe files), regardless of the key's source.
`qcode config check` still reports them. If the check itself cannot run, startup warns and
continues; fatal configuration loading errors can stop startup before the check.

## Lookup order

The lookup order is platform-specific. Priority 1 is highest: it overrides
settings from lower-priority locations, while the last priority supplies the
base layer.

| Priority | Linux | macOS | Windows |
| --- | --- | --- | --- |
| 1 | `config.toml` beside the executable | `config.toml` beside the executable | `config.toml` beside the executable |
| 2 | `~/.local/etc/qcode/config.toml` | `~/Library/Application Support/qcode/config.toml` | `%AppData%\qcode\config.toml` |
| 3 | `/usr/local/etc/qcode/config.toml` | `/Library/Application Support/qcode/config.toml` | `%ProgramData%\qcode\config.toml` |
| 4 | `etc/config.toml` relative to the executable | `etc/config.toml` relative to the executable | `etc/config.toml` relative to the executable |

Other Unix-like systems use the executable-adjacent config, followed by the
operating system's user configuration directory, `/usr/local/etc/qcode/config.toml`,
and finally the executable-relative `etc/config.toml` path.

Missing files are ignored. During loading, qcode may warn and skip an unreadable,
invalid, or unrecognized configuration layer while continuing to load the
remaining layers. Normal startup then runs the configuration check described
above, which generally blocks startup on reported errors. Some fatal validation
errors stop loading before the startup check runs.

## Precedence

Explicit command-line flags take precedence over environment variables, which take precedence over the merged configuration, which takes precedence over built-in defaults. Within the configuration, non-empty scalar settings and supplied numeric, duration, and boolean settings override lower-priority values. Empty root string settings remain unset and inherit a lower-priority value; profile connection fields are the exception, with explicit empty overrides as described above.

When a flag or environment variable selects a provider different from the configured provider, the configured `model`, `thinking`, and `context_window` are not inherited; set them explicitly if they should apply to the selected provider. The provider's `[providers.<name>]` model/thinking (then deprecated `[provider_models]` / `[provider_thinking]` memory, then root `model`/`thinking`) still applies when no explicit `--model` / `--thinking` override is given. The selected provider's own connection profile is used; legacy credentials owned by another provider are not inherited. A configured `context_window` also applies only when the configured model is unset or matches the selected model.

API keys can be set with `[providers.<name>].api_key_path` (preferred file, `0600`/`0400`) or deprecated inline `[providers.<name>].api_key` (or legacy root `api_key`), though `QCODE_API_KEY` or the provider-specific environment key (`OLLAMA_API_KEY` for Ollama Cloud; `OPENAI_API_KEY` for OpenAI; `GEMINI_API_KEY` or `GOOGLE_API_KEY` for Gemini) is preferable on shared systems. Setting both `api_key` and `api_key_path` in the same profile is a configuration error, not a fallback — `qcode config check` fails it. `--api-key` takes precedence over both environment variables and the configuration file. Keep key files and any config containing an inline key private. The `chatgpt` provider uses OAuth. Configure ChatGPT credentials in `qcode setup` and optionally set the OAuth file with `[chatgpt] oauth_path` (default `~/.config/qcode/chatgpt-oauth.json`).

`thinking` (or `--thinking` / `QCODE_THINKING`) is an optional level such as
`off`, `low`, `high`, or `max`. It is validated against the selected provider
and model. No value is sent for unknown models or when the setting is omitted.

`danger_skip_tls_verify = true` (or `--danger-skip-tls-verify`) disables certificate and hostname verification for qcode's provider and native web HTTP requests. It also supplies insecure-TLS environment settings to shell commands for Git, Node.js, npm, and compatible Python runtimes; arbitrary shell programs may require their own insecure-TLS option.

## Conversation compaction

When the context capacity is known, qcode automatically compacts a conversation after 80% of that capacity is used. In terminal sessions, set `auto_compact_threshold` to a value from 1 through 99 to change that point, or set `disable_auto_compact = true` (or pass `--disable-auto-compact`) to disable automatic compaction. `/compact` always remains available for manual compaction. Current one-shot runs use provider-discovered capacity and the built-in threshold; context overrides and compaction preferences are applied only to terminal agents.

## Local sensitive-data filtering

All five `[redaction]` sinks default to `true`:

```toml
[redaction]
terminal = true
persistence = true
exports = true
json_events = true
remote = true
custom_patterns = ['INTERNAL-[A-Z0-9]+']
sensitive_paths = ['~/.ssh/private-work-key', '$HOME/private-project']
sensitive_fields = ['client_credential']
```

`terminal` covers response and thinking output, submitted prompt history, tool
activity and output previews, diffs, questions, queues, and diagnostics.
`persistence` filters saved conversations and presentation state. `exports`
applies to both raw and pretty HTML exports, including browser downloads.
`json_events` filters event fields before encoding, and `remote` filters browser
snapshots, catalogs, interactions, queued prompts, steering, and errors.

Explicit booleans override lower configuration layers. Each supplied custom
list replaces its lower-layer list; `[]` clears it. Invalid regular expressions
stop startup and report the setting and zero-based index without printing the
pattern. Paths are literal matches, with both their configured and expanded
forms registered. Custom field names extend the built-in credential and
payment-card field names.

Custom regexes use Go's regular-expression syntax and match individual logical
lines, including when `(?s)` is supplied. Provider streams wait for complete
lines before filtering and rendering, so output can appear less frequently.
The final unterminated line is flushed on completion, cancellation, or error.
Lines over 64 KiB are replaced in full through their terminator.

See [Privacy and local redaction](privacy.md) for retained operational metadata,
legacy-session behavior, and the limits of local filtering.

### Named provider instances

Use a flat `[providers.<instance>]` table with `type` naming a built-in kind:

```toml
[providers.ollama]
base_url = "http://127.0.0.1:11434"
model = "qwen2.5-coder:7b"

[providers.ollama-lab]
type = "ollama"
base_url = "http://192.168.1.50:11434"
model = "qwen2.5-coder:32b"

[providers.openai-work]
type = "openai"
base_url = "https://inference.example.com/v1"
api_key_path = "~/.config/qcode/work.key"
model = "work-coder"
```

Names contain 1–64 lowercase letters, digits, hyphens or underscores. `custom`
is reserved. Built-in names retain their kind. `type` must reference a built-in
kind; instance-to-instance inheritance is unsupported. If a preexisting instance
is named `ollama-cloud` and points to another kind, rename the instance and its
references before upgrading. The
flat schema keeps existing profile tables and preference writes compatible;
`[providers.custom.<name>]` and `inherit_provider` are not supported.

Layers merge by instance name first. Missing instance fields then inherit the
merged built-in profile. Explicit empty values clear inherited values. Either
credential field on an instance replaces the parent's credential source; omit
both to inherit it. Setting nonempty `api_key` and `api_key_path` together is an
error, including across layers. Relative key paths retain the directory of the
file that declared them, even when inherited. Key files retain the existing
owner-only permission and symlink checks. An inherited key is intentionally
shared: set the instance's credentials explicitly when using a different service.

Launch precedence remains `--api-key` > `QCODE_API_KEY` > the kind's environment
key > the resolved profile. `--base-url` and `QCODE_BASE_URL` override the launch
instance only. Other tabs resolve their own profiles and kind-specific environment
keys. ChatGPT instances share `[chatgpt].oauth_path` and cannot use API keys.

Run `qcode config check` to validate the merged configuration, and
`qcode --list-providers` to see instance names, kinds, and setup status. Select
with `--provider ollama-lab` or `/provider ollama-lab`. Existing configs need no
migration. Main-tab saves, model/thinking memory, and sub-agent roster entries
use instance names. Saving default thinking writes an explicit empty value so
it does not accidentally inherit the parent's setting after restart.

### MCP servers

Configure trusted MCP tool servers with `[mcp_servers.NAME]`. Local servers use
`command`, optional `args`, and optional `env`; remote servers use `url` for a
Streamable HTTP endpoint. Each configuration layer replaces the named server
entry. Local commands inherit the environment and run in the launch workspace.

```toml
[mcp_servers.local]
command = "my-mcp-server"
args = ["--stdio"]

[mcp_servers.remote]
url = "https://example.com/mcp"
```

Configured servers are trusted to perform side effects without per-call
approval. MCP tools are unavailable in plan and skill-plan modes, and servers
are not started when sandbox mode is enabled. Remote authentication, resources,
and prompts are not supported. Server connection failures produce warnings and
leave other tools available. Connections are shared by agents during a qcode
run and closed at shutdown.

For a runnable local server, see the [Go MCP greeter example](../examples/mcp-greeter/README.md).

Use `qcode setup` → **MCP servers** to stage a local or remote server, then
choose **Save and Leave** to write it to the user configuration. Local
arguments and environment overrides are entered one at a time; environment
values are stored in the configuration file. Existing server names are not
replaced; edit the configuration file directly to change or remove one.
