# Providers and modes

qcode supports local Ollama, Ollama Cloud, OpenAI-compatible APIs, Gemini, OpenCode Go, and ChatGPT subscriptions.

For changes to discovery, routing, or session replay, read [Add or maintain a provider](extending-providers.md) and the [Muse model-switch investigation](history/muse-replay.md).

Easiest onboarding is `qcode setup`: it picks the active provider, stores API
keys in `0600` key files, verifies the connection, and lets you select a model.
You can also configure manually below. Validate with `qcode config check` and
inspect setup status with `qcode --list-providers`.

Normal agent turns leave temperature unspecified, preserving the provider's
model defaults, including parameters stored in an Ollama model.

## Switching providers without restarting

In the normal terminal UI:

```text
/provider
/provider openai
/provider ollama-cloud
/provider gemini
/provider opencode-go
/provider chatgpt
```

Bare `/provider` lists the same registry as `qcode --list-providers`, highlighting
this tab's current provider. Up/Down and Enter choose; Esc goes back or leaves the
picker, and Ctrl+C cancels the command. Providers without credentials show
` (Need Setup First)`, are dimmed, and cannot be chosen with the keyboard:
configure the credentials in `qcode setup` first. Direct names are validated
against that registry. `/help provider` shows usage and examples.

Only the active tab changes. Finish or cancel its work first; running, queued,
approval-waiting, or closing work cannot be switched. Discovery is cancellable,
and if new work or configuration changes arrive during selection, the pending
switch is rejected rather than overwriting them.

qcode associates each provider with its last-used model. Switching restores
that provider's remembered model when it is still in the target catalog,
without prompting. If no remembered model exists, the current model is kept
when the target catalog contains it. Otherwise qcode opens the model picker
and, when applicable, the target's thinking-level picker. A restored or
retained model keeps its thinking level only if the target supports it;
otherwise the level resets to the target default. Provider/model/thinking
commit together:
cancelling a picker, failed credentials/discovery, or an empty catalog leaves
the old selection and saved default unchanged. Selecting the already active
provider does not rebuild the backend, but main can still save that selection.

History, skills, tools, drafts, modes, and cumulative token totals are kept.
Context accounting is refreshed for the new backend, clearing the old custom
capacity override. Because reasoning/tool history can be backend-specific, qcode
warns that the next request may fail; run `/new` if a fresh conversation is needed.

Configure separate endpoints/keys with [connection profiles](configuration.md#provider-connection-profiles).
Official OpenAI, Gemini, and OpenCode Go endpoints require API credentials;
their custom endpoints can remain unauthenticated. Ollama Cloud requires a
key even with a custom HTTPS proxy. For ChatGPT, sign in through `qcode setup`.
Missing credentials produce setup guidance rather than changing the live tab.
On main, provider/model/thinking save to the user config. Worker selections are
session-local. New tabs inherit their creator's provider, and `/resume` restores
each saved tab with its own provider and current matching credentials.

`/provider` is terminal-only: browser status reflects switches but browser
provider commands are rejected. One-shot, piped, JSON-event, and demo runs do not
support runtime provider switching; continue using startup flags there. There
are no new provider arguments to `/new`, `/resume`, or `/agent new`, and no
in-session endpoint/key editor.

## Ollama (default)

```sh
ollama pull qwen2.5-coder:7b
qcode --model qwen2.5-coder:7b
```

### Thinking levels

Thinking-capable Ollama models expose the same two-stage model picker as OpenCode Go:
select a model, then choose from the thinking options advertised by Ollama's `/api/show`
metadata (for example `off`/`on` for boolean toggle models, or string levels such as
`low`/`medium`/`high` when the model advertises them). When a model advertises the
`thinking` capability without explicit `thinking.values`, qcode offers `off` and `on`
and sends `think: false` or `think: true`.

For automation, pass `--thinking` (or set `QCODE_THINKING` / `thinking` in
`config.toml`):

```sh
qcode --provider ollama --model qwen3:8b --thinking on prompt "reply with OK"
```

qcode discovers thinking capability from Ollama's runtime metadata and preserves
Ollama's default behavior when no explicit level is selected. If a saved or
configured level is no longer advertised by the selected model, the level is
dropped for the model default with a warning — below the header logo in the
terminal, on stderr in one-shot runs (see [Interface](interface.md)).

### Context window

qcode prefers the loaded model's allocated window from `/api/ps` and falls
back to the native maximum from `/api/show` (`model_info.*.context_length`)
and then `/api/tags` (`details.context_length`) when the model is not loaded,
so `CTX` keeps a capacity instead of going unknown before the first
completion. See [Context usage](context.md#window-limits).

## Ollama Cloud

`ollama-cloud` connects directly to `https://ollama.com/api`. Prompts and any
included tool results or images are sent to the hosted service. No local Ollama
installation or daemon is required.

Create an [Ollama API key](https://ollama.com/settings/keys), then run
`qcode setup`. Under **Providers & Models → ollama-cloud**, configure the key
and pick **Fetch Cloud catalog & select model**. You can make it the startup
default or switch an idle tab with `/provider ollama-cloud`. The catalog check
does not perform inference or an account check, so a rejected key may only be
reported on the first prompt.

For a one-shot launch, set `OLLAMA_API_KEY` in your environment and pass a model:

```sh
qcode --provider ollama-cloud --model gemma4:31b prompt "Reply with OK"
```

Use the exact model ID from the [Cloud catalog](https://ollama.com/api/tags),
not a local `:cloud` alias. Direct launch requires `--model`, `QCODE_MODEL`, or
a saved Cloud model. To use a private key file instead of an environment variable:

```toml
[providers.ollama-cloud]
api_key_path = "~/.config/qcode/ollama-cloud.key"
model = "gemma4:31b"
```

A custom `base_url`, such as `https://gateway.example/ollama/api`, must be HTTPS.
That proxy receives the Bearer key and request data; use only a proxy you trust.
Redirects are not followed. Resumed tabs use the currently configured endpoint
and key, not an endpoint saved in a session checkpoint.

Tools, images, and thinking output depend on the selected model. qcode offers
thinking controls and automatic context sizing when Cloud metadata provides them.
When it doesn't, chat still works with the model's default thinking behavior;
you can supply `--context-window` if you know the limit. A saved level the
model does not advertise falls back to that default with a warning below the
header logo (stderr in one-shot runs); an explicit `--thinking` level the
model does not advertise fails startup instead.

If you previously configured a named instance called `ollama-cloud`, rename
that instance and update references to it before upgrading: the name is now
reserved for the built-in provider.

## OpenAI-compatible

```sh
export OPENAI_API_KEY=...
qcode --provider openai --model gpt-5
```

The `openai` provider defaults to the OpenAI Responses API (`POST /responses`)
with API-key auth, full conversation history resend (`store: false`), and the
same prompt-cache policy as the rest of qcode: `prompt_cache_key` is sent
only on the official `https://api.openai.com/v1` endpoint (and is withheld
for custom `base_url` gateways), a 400 that rejects a cache field retries
once without it, and durable system content leads the input as a developer
message while request-only guidance uses top-level `instructions` on GPT-6.2
and later (otherwise a trailing developer message). `/usage` reports cache
reads like the other routes; the Responses route additionally maps
`input_tokens_details.cache_write_tokens` to `CacheWriteTokens`.

For a custom OpenAI endpoint, qcode checks `GET {base}/models` for the exact
model's `recommended_api`, `api`, or `supported_endpoints`. It can select
Responses, Chat Completions, or Messages. For ID-only catalogs, qcode tries
Responses first. If the endpoint is missing (a generic HTTP 404 or 405),
qcode tries Chat Completions once and remembers a successful route for that
model. Model-specific errors and stateful Responses requests skip this retry.

### Thinking levels

For the official OpenAI endpoint, qcode reads the exact model's reasoning
effort choices from the public [Models.dev catalog](https://models.dev/api.json)
and sends a selected value as the Responses API's `reasoning: {effort,
summary}` object; encrypted reasoning is replayed across tool turns.
On first use, qcode caches this metadata at
`qcode/openai-model-meta-v1.json` in the user's cache directory. Snapshots
older than 24 hours refresh automatically on the next load. Refresh thinking
choices and context limits immediately with:

```sh
qcode --provider openai --update-model-meta
```

Only exact model IDs with catalog effort options get thinking support; models
with multiple choices show the thinking selector. Custom OpenAI-compatible
base URLs use the gateway’s own model metadata. Ollama
continues to discover installed-model thinking support from its local API.

## Gemini

Gemini is a separate provider identity that uses Google's native
GenerateContent API, by default at
`https://generativelanguage.googleapis.com/v1beta`.
qcode recognizes native Gemini proxies by their `models[].name` entries.
It uses `:streamGenerateContent` with `x-goog-api-key` for native requests.
Proxies that list IDs in `data[]` default to Chat Completions and can
advertise a protocol for each model. It can be selected
at startup or switched to in the terminal UI without occupying the OpenAI
provider slot:

```sh
export GEMINI_API_KEY=...
qcode --provider gemini --model gemini-3-flash-preview
```

`GOOGLE_API_KEY` is also supported as a fallback environment variable. For a
persistent setup, use a Gemini key file and provider-specific model settings:

```toml
[providers.gemini]
api_key_path = "~/.config/qcode/gemini.key"
model = "gemini-3-flash-preview"
thinking = "high"
# base_url = "https://generativelanguage.googleapis.com/v1beta"
```

The API key file should contain only the key on one line. On Unix, use mode
`0600` or `0400`. See [provider connection profiles](configuration.md#provider-connection-profiles)
for validation and precedence. The `base_url` can also be set with
`--base-url`; omitting it uses Google's default endpoint. `qcode --list-providers`
includes `gemini`, and `/provider gemini` discovers models through the
native `GET /v1beta/models` endpoint (proxies use compat `/models`). `qcode --provider gemini --update-model-meta`
refreshes the per-user thinking and context-limit metadata cache.

qcode follows native model catalog pages and reads `inputTokenLimit`.
When `supportedGenerationMethods` is present, the picker includes models
advertising GenerateContent or its streaming variant. An ID alone gives
no information about tool support.

### Gemini thinking levels

Thinking controls are exact-model specific, and the status bar shows the
effective level (your explicit choice, or the provider default when omitted).
The built-in mappings expose `none`, `minimal`, `low`, `medium`, and `high`
for Gemini 2.5 Flash (default `medium`) and Flash-Lite (default `none`);
Gemini 2.5 Pro exposes `minimal`, `low`, `medium`, and `high` (default `high`,
thinking cannot be disabled). Gemini 3 / 3.x Flash and Pro models expose their
documented efforts (for example `minimal`, `low`, `medium`, `high` for
`gemini-3-flash-preview` with default `high`; `low`, `medium`, `high` for
`gemini-3.1-pro-preview`, `gemini-3.7-flash`, `gemini-3.8-flash`, and the
`-latest` aliases). Gemini 4 Carbon and Argon expose `low`, `medium`, and
`high` (default `medium`). The current models have these built-in choices.

| Exact ID | Supported levels | Google default |
| --- | --- | --- |
| `gemini-4-neon` | `low`, `medium`, `high`, `xhigh` | `high` |
| `gemini-4-hydrogen` | `low`, `medium`, `high`, `xhigh` | `high` |
| `gemini-helium` | `minimal`, `low`, `medium`, `high`, `xhigh` | `high` |

Model IDs prefixed with
`models/` (as returned by the live `/models` endpoint) are normalized before
lookup. Metadata narrows these built-in choices. For new IDs qcode uses the
effort levels advertised for that exact model. With no explicit choice, qcode omits
`generationConfig.thinkingConfig` and leaves Google's model default in effect
(official route uses `thinkingLevel` for 3/4-series and `thinkingBudget` for
2.5-series; proxy compat still uses `reasoning_effort`). Unsupported
explicit levels fail before the model request. Exact model IDs and
availability can change; see [thinking](https://ai.google.dev/gemini-api/docs/thinking)
and [OpenAI compatibility](https://ai.google.dev/gemini-api/docs/openai#thinking).

### Neon and Helium in the agent loop

[Neon](https://aistudio.google.com/docs/whats-new-gemini-4-neon) and
[Helium](https://aistudio.google.com/docs/models/gemini-helium) share a
1,048,576-token window across input, thinking and output. qcode leaves
`maxOutputTokens` unset. A single request, including streaming, can generate
at most 65,536 tokens within the remaining window. qcode does not implement
[long decode](https://aistudio.google.com/docs/long-decode) continuation.
Custom gateways may advertise different limits.

Google applies [implicit caching](https://aistudio.google.com/docs/caching)
automatically to eligible prompts of at least 4,096 tokens. Reuse a stable
prefix for a chance of a hit. Neither model supports explicit `cachedContent`.
In native streams qcode uses the last reported value of each counter, including
zero. Cached reads are part of the prompt count. Output includes candidate
and thinking tokens once, with thinking also shown separately when reported.
Missing cache counters remain unknown.

qcode keeps GenerateContent for client-managed history, streaming and local
tool execution. It returns native function IDs on calls and matching results,
groups parallel results in one user turn and preserves
[thought signatures](https://aistudio.google.com/docs/thought-signatures?generate-content=true)
on their original parts, including empty final text. Older saved sessions
cannot recover signatures already discarded. Start a new conversation if
Google rejects such a history. Tool approval and result wrapping still run
locally. OpenAI-compatible gateways retain their existing wire format.

The [Interactions API](https://aistudio.google.com/docs/interactions-overview)
could simplify server-managed history via `previous_interaction_id` and
enable background jobs. It defaults to `store=true` with server-side retention.
A future adapter would need to resend request-scoped instructions, tools and
generation settings on each call, map streamed steps and function results,
and offer `store=false` with local step replay for stateless use. That choice
precludes background execution. Neon supports both APIs, so no migration
or change in storage policy is needed for this loop.

### Live Neon smoke test

The Go regression tests use mocked HTTP responses. They do not establish live
model access. For a billable live check, use a paid Gemini project, export
`GEMINI_API_KEY` securely, and run the updated qcode on the official endpoint
without saved thinking overrides. Use a fresh directory with no private files.

```sh
mkdir neon-smoke && cd neon-smoke
printf 'next.txt\n' > start.txt
printf 'orange-427\n' > next.txt
qcode --provider gemini --model gemini-4-neon prompt "Reply only OK"
qcode --provider gemini --model gemini-4-neon --thinking low
```

1. Expect `OK` on the first call. Both commands use the native streaming route.
2. In the interactive session, ask for a 20-line numbered story. Check that
   text appears progressively, then use `/usage` to inspect reported counters.
3. Ask “Use the file reader to read start.txt. In a separate tool call,
   read the file it names and quote its contents. Do not use the shell.”
   Verify two sequential reads under normal permissions and `orange-427`.
   Ask “Which file contained it?” and expect `next.txt` without a signature
   or function-response error.
4. Exit and repeat with `--thinking xhigh`. With `--thinking minimal` expect
   a local unsupported-level error before generation. A short smoke test
   need not produce a cache hit.

## OpenCode Go

```sh
export QCODE_API_KEY=...
qcode --provider opencode-go --model kimi-k3
```

The OpenCode Go API base URL defaults to `https://opencode.ai/zen/go/v1` and
can be overridden with `--base-url`. qcode reads `GET {base}/models` before
the first completion and matches the exact model ID to its advertised `api`
protocols. qcode honors a supported `recommended_api`. Otherwise it prefers
Responses, then Chat
Completions, then Anthropic Messages. For other text protocols it uses the
gateway's Chat Completions translation.

qcode caches the catalog for one hour per provider instance. Listing models
refreshes it immediately. A temporary discovery failure can reuse a previous
route. Custom proxies without a catalog, ID-only entries, and unlisted IDs
use the legacy routing defaults.

For the per-route evidence behind usage accounting and prompt-cache
capabilities (endpoints, usage fields, streaming locations, and unknowns),
see [Prompt caching](prompt-caching.md).

### Thinking levels

The live catalog supplies context limits and reasoning options. qcode uses
the selected protocol to encode effort levels for Responses and Chat
Completions. Chat models may also advertise a thinking toggle. The Messages
adapter uses the provider default. For missing metadata, qcode consults
[Models.dev](https://models.dev/api.json) and bundled model information.

On first use of the official OpenCode Go endpoint, qcode fetches and caches this
metadata under the user's cache directory at
`qcode/opencode-go-model-meta-v1.json`. OpenAI, Gemini and OpenCode Go
automatically refresh Models.dev snapshots older than 24 hours on the next
load. The following command refreshes thinking choices and context limits
immediately. Protocol discovery uses the endpoint's own catalog.

```sh
qcode --provider opencode-go --update-model-meta
```

`--update-model-meta` also refreshes the OpenAI or Gemini catalog when used with
`--provider openai` or `--provider gemini`, respectively.

A failed refresh keeps the last valid cache. Custom `--base-url` endpoints
use their own catalog for discovery.

For automation, pass an explicit level with `--thinking` (or `QCODE_THINKING` /
`thinking` in `config.toml`):

```sh
qcode --provider opencode-go --model deepseek-v4-flash --thinking high prompt "reply with OK"
```

Known models may support `off`, `on`, `none`, `minimal`, `low`, `medium`,
`high`, `xhigh`, or `max`; the available set is model-specific. With no
setting, qcode preserves the provider default and omits optional thinking
fields. Models without advertised choices use their default settings. An
unsupported explicit level fails before making a model request. qcode preserves
required reasoning replay data across tool turns for known models that require
it.

Responses-route models receive the selected level as a `reasoning` object with
an `effort` field. GPT 5.6 Luna accepts `none`, `low`, `medium`, `high`,
`xhigh`, and `max`, so it can disable reasoning. Grok 4.6 and the Muse Spark
contributor models accept `minimal`, `low`, `medium`, `high`, and `xhigh`; they
can lower reasoning effort but cannot turn it off. qcode shows reasoning
summaries streamed by these models in its thinking view. These routes omit
`temperature`; Luna rejects it as an unsupported parameter.

## ChatGPT subscription

Run `qcode setup` and open
**Providers & Models → chatgpt → Configure credentials & endpoint** to sign in.

```sh
qcode --provider chatgpt --model gpt-5.6-codex prompt "explain this repository"
```

The `chatgpt` provider talks to the Sign in with ChatGPT Responses endpoint
(`https://api.openai.com/v1`) with the OAuth file written during sign-in.
The login follows the open-source Sign in with ChatGPT flow: first registration uses `client_id=dynamic_agent_client`
with `agent_name_hint=qcode` and a stable `ext_agent_host_id`, then reuses the
issued client; open the printed URL, approve, and the `127.0.0.1/auth/callback`
loopback completes (paste back only for remote browsers).
Tokens live at `~/.config/qcode/chatgpt-oauth.json` (`[chatgpt] oauth_path`
overrides). Unix uses mode `0600`. On Windows, qcode creates a user-only
access control list and [validates existing permissions](configuration.md#provider-connection-profiles). Tokens refresh automatically with a 5-minute
margin and retry once on 401. Requests send the SIWC contract
(`store: false`, `stream: true`) with plain Bearer auth and no
`ChatGPT-Account-Id` header. The first `developer` message in `input` carries the
durable instructions for every ChatGPT model. [Prompt caching](prompt-caching.md#chatgpt-siwc-and-openai-responses-cache-boundaries-current-policy)

A `401 rejected_by_access_enforcement /
no_matching_rule` means the request went to the private
`chatgpt.com/backend-api` route: remove any chatgpt `base_url` override so the
default `https://api.openai.com/v1` is used. Then re-authenticate with ChatGPT
in `qcode setup`. Thinking levels come from each model's
`supported_reasoning_levels` in the account catalog, with a bundled Codex
catalog as a fallback. For example,
Luna offers `low`, `medium`, `high`, `xhigh`, and `max` (default `medium`),
while Sol/Terra variants also offer `ultra` and may default to `low`.
Unknown models without metadata remain usable but have no thinking selector.
Explicit unsupported levels fail before inference; empty preserves the
provider default by omitting `reasoning`. Selected levels are sent as the
Responses `reasoning` effort. Account catalog context windows take precedence over bundled limits
and Codex-suffix estimates, so `CTX` shows remaining capacity instead of
`unknown`.

## Vision

Vision-capable models can inspect PNG, JPEG, WEBP, and GIF files inside the workspace. Name the image in the prompt; the agent can load it with `view_image` and send it through the active provider:

```sh
qcode --provider ollama --model gemma3 prompt "describe assets/screenshot.png"
```

Images are limited to 20 MiB each. Ollama receives native `images` data; OpenAI
sends Responses `input_image` parts (the `image_url` wire shape is used only by
the OpenAI-compatible Chat Completions routes, e.g. Gemini proxies and
OpenCode Go). OpenCode Go encodes images for the
selected model's route: Chat Completions image parts, Messages base64 image
blocks, or Responses `input_image` parts. The selected model and endpoint must
support image input.

## One-shot mode

Use the `prompt` subcommand for non-interactive use. Assistant text goes to stdout; trace and activity events are suppressed by default so the output is safe to pipe into other tools. `--verbose` restores those events on stderr; `--json-events` serializes machine-readable trace and activity records as JSON Lines instead of human-readable events:

```sh
qcode prompt "explain this repository" | other-harness
qcode --verbose prompt "explain this repository"
qcode --json-events prompt "run the tests" 2>events.jsonl
printf '%s\n' 'explain this repository' | qcode prompt
```

Put startup flags before `prompt`. Quote the message as one argument, or pipe
text into `qcode prompt` without a message argument. See the [command-line reference](cli.md) for all startup options.

## Demo mode

Demo mode runs the full agent loop without configuring or connecting to an LLM:

```sh
qcode --demo prompt "show me how qcode works"
```

Run `qcode --demo` to start an automatic interactive showcase.
It submits one full tool tour and two follow-up prompts while work is running.
The pending area displays the queued prompts in FIFO order, and the tabs and
task indicator show their count. Mocked model and tool calls pause long enough
to try Ctrl+C, typing, scrolling, and tab navigation. You can continue entering
prompts after the showcase.

Enter steers a busy task and Tab queues a separate task; Alt+Q opens the pending
panel. The latest received prompt stays highlighted below the tabs and changes
when a task starts or steering is delivered. The task indicator shows waiting,
streaming thinking or responses, and elapsed operation time. Demo runs also
show numbered write/edit diffs (use `/diff` to expand them), a Markdown feature table,
and a large fake `/model` catalog for search and keyboard navigation.

The status bar divides estimated scripted token counts by a fake 8192-token
window for `scripted-demo`. Tools are mocked: the agent's tour does not read or
change workspace files or execute shell commands. Configuration files,
provider credentials, and saved sessions are skipped; model and provider flags
do not select a real model. Interactive commands remain usable, including
`/export`, which writes HTML by default or JSON with `/export debug`.

## Environment variables

Flags can also be set with `QCODE_PROVIDER`, `QCODE_MODEL`, `QCODE_THINKING`, `QCODE_BASE_URL`, and `QCODE_API_KEY`. See [Configuration](configuration.md) for precedence rules.

## Multiple endpoints of the same kind

Configure `[providers.ollama-lab]` with `type = "ollama"` and its own `base_url`
to add a second Ollama server. See [named instances](configuration.md#named-provider-instances)
for a complete example and inheritance rules. Use `qcode --list-providers`,
`--provider ollama-lab`, or `/provider ollama-lab` to discover and select it.

Each tab retains its instance, connection, and model/thinking state. Saved
sessions retain the instance name and endpoint, while credentials are resolved
from the current configuration when resumed. Sub-agent model rosters also accept
instance names. ChatGPT instances use the shared OAuth configuration.

Live model catalogs and Ollama thinking discovery belong to each client instance.
Models.dev disk metadata is shared by kind only for the official endpoint: it is
public model metadata, not a credential or endpoint-specific catalog. Custom
endpoints do not load official metadata. `--update-model-meta` accepts an instance
and refreshes its kind's Models.dev metadata.
