# Prompt caching: provider usage semantics and cache capability matrix

Evidence and compatibility reference for epic #70 (cross-provider usage
accounting and prompt-cache effectiveness). Architecture baseline: commit
`768e834` (2026-11-05).

This document is planning evidence, not a new provider or pricing engine. It
records, per request route, what qcode sends, where usage arrives on the
stream, what the fields mean, and what is still unknown. It freezes the
first-release control policy so later issues in the epic implement against
reviewed evidence instead of implementer guesswork.

Upstream documentation was accessed on 2026-11-05. Statements are labeled:

- **Documented upstream** — stated by the provider's public documentation.
- **Verified gateway** — observed in qcode source at the baseline commit
  (files named per claim).
- **Unknown** — not established by either source; must not be assumed.

No live API calls were made to produce this document. All gateway claims are
traceable to fixture-based unit tests under `internal/llm/*_test.go`.

Benchmarking before/after cache-control changes uses the opt-in synthetic
harness documented in `docs/cachebench.md`
(`cmd/qcode-cachebench`; harness only, no live measurements by default).

## 1. Registered providers versus wire protocols

qcode registers six providers (`internal/llm/types.go` registry via
`Register`, listed by `qcode --list-providers`):

| Registered name | Default endpoint | Wire protocols used by `Complete` |
| --- | --- | --- |
| `openai` | `https://api.openai.com/v1` | Responses by default, with protocol discovery for custom endpoints |
| `chatgpt` | `https://api.openai.com/v1` (SIWC Responses contract) | Shared Responses only |
| `opencode-go` | `https://opencode.ai/zen/go/v1` | Chat Completions, shared Responses, or Anthropic Messages, selected via the model catalog |
| `ollama` | `http://127.0.0.1:11434` | Ollama `/api/chat` only |
| `ollama-cloud` | `https://ollama.com` | Ollama `/api/chat` only |
| `gemini` | `https://generativelanguage.googleapis.com/v1beta` | Native `streamGenerateContent` for the official endpoint; catalog discovery for proxies |

Anthropic Messages and OpenAI Responses are **protocols**, not separately
registered providers. Responses is reachable three ways: through the
`opencode-go` model catalog (Section 2), through `chatgpt` (Responses only), and
through `openai` (Responses by default). Do not describe them as providers in
user-facing text, flags, or accounting labels.

Related protocol-sharing facts (verified gateway):

- `chatgpt` and `opencode-go` Responses models share one streaming parser,
  `parseResponsesStream` (`internal/llm/responses.go`), and one input
  encoder, `responsesInput` (`internal/llm/responses.go`). The subscription
  contract differs (`chatgpt` sends `store: false` and uses either top-level
  `instructions` or a leading developer message; see Section 4 and the current
  cache-boundary policy below), but the wire format and usage location are
  the same.
- Anthropic-protocol support on `opencode-go` is protocol compatibility only:
  qcode speaks the Anthropic Messages shape to the gateway
  (`internal/llm/anthropic.go`). That compatibility says nothing about
  whether the gateway accepts `cache_control` breakpoints or bills like
  Claude. Treat gateway cache behavior on that route as **unknown**
  (Section 7).

## 2. `Complete` routing matrix

The provider and its model catalog select the request path. See
`internal/llm/model_routes.go` and [provider discovery](providers.md).

| # | Condition | Request path | Parser |
| --- | --- | --- | --- |
| 1 | `openai` default or Responses selected by a proxy | `POST {base}/responses` | `parseResponsesStream` |
| 2 | provider `opencode-go`, catalog selects Responses | `POST {base}/responses` | `parseResponsesStream` |
| 3 | OpenCode Go or a proxy selects Messages | `POST {base}/messages` | `parseAnthropicStream` |
| 4 | OpenCode Go or a proxy selects Chat Completions | `POST {base}/chat/completions` | `parseOpenAIStream` |
| 5 | provider `chatgpt` (any non-empty model) | `POST {base}/responses` | `parseResponsesStream` |
| 6 | `ollama` or `ollama-cloud` | `POST {base}/api/chat` | NDJSON stream |
| 7 | native Gemini | `POST {base}/models/{model}:streamGenerateContent` | `parseGeminiNativeStream` |

OpenCode Go advertises protocols in each model's `api` object at
`GET {base}/models`. qcode honors a supported `recommended_api`, then considers
Responses, Chat Completions, and
Messages, in that order of preference. Text models with another native
protocol use the gateway's Chat Completions translation. For older catalogs
that omit protocol metadata, qcode uses its legacy routing defaults.

## 3. Per-route reference

### 3.1 OpenAI-compatible Chat Completions

- **Endpoint / override handling (verified gateway):** `POST
  {base}/chat/completions` with `base` defaulting per provider
  (`internal/llm/openai.go`). For `opencode-go` the default base is
  `https://opencode.ai/zen/go/v1`; for Gemini proxies the compatibility
  shim `/chat/completions` is used. A custom `base_url` keeps the same Chat
  Completions path and request shape; it only changes the host. Custom
  endpoints do not load Models.dev metadata (thinking choices or context
  limits) (documented in `docs/providers.md`).
- **Routing headers (verified gateway):** `Content-Type: application/json`;
  `Authorization: Bearer <key>` when a key is set; `User-Agent` and
  `x-opencode-session` are sent only when non-empty; the chat-route
  providers send no extra identification headers beyond those.
- **Usage fields (verified gateway):** `stream_options: {include_usage:
  true}` is always sent; usage arrives as a top-level `usage` object on any
  SSE `data:` line and is decoded into `llm.Usage` (`prompt_tokens`,
  `completion_tokens`, `prompt_tokens_details.cached_tokens` -> `CacheReadTokens`,
  and `completion_tokens_details.reasoning_tokens` -> `ReasoningTokens`, merged
  by presence) (`internal/llm/openai.go`, `openAIUsageWire.mergeInto` /
  `parseOpenAIStream`). No write-token field is mapped on this Chat route.
- **Inclusive versus separate input semantics (documented upstream):**
  `input_tokens` is the inclusive total. Cache detail, when reported, is a
  subset breakdown (`prompt_tokens_details.cached_tokens`, and on Responses
  `cache_write_tokens` / `cache_write_tokens_details`). Ordinary input equals
  `input_tokens - cached_tokens` (minus any writes when reported); qcode does
  not derive `UncachedInputTokens` by subtraction on this route.
- **Streaming event locations (verified gateway):** text deltas in
  `choices[].delta.content`; reasoning in `delta.reasoning_content` /
  `delta.reasoning`; structured reasoning replay in
  `delta.reasoning_details`; tool-call deltas in `delta.tool_calls`. Usage
  may arrive on a terminal event with no `choices`.
- **Missing-field semantics (verified gateway):** if no event carries
  `usage`, `Response.Usage` stays nil. The agent then increments
  `SessionUsage.Missing` instead of adding tokens (`internal/agent/usage.go`)
  and the status bar shows `unknown` / `?` (`docs/token-usage.md`).
- **Cache read/write reporting (verified gateway):** read half-parsed.
  `prompt_tokens_details.cached_tokens` is mapped to `CacheReadTokens` by
  presence (nil = unreported, explicit 0 = zero); `cache_write_tokens` is not
  mapped on Chat Completions and surfaces as unavailable rather than 0.
- **Available controls (verified gateway):** `temperature` (sent only when
  non-nil, and only when the model's thinking capability is
  unsupported); `reasoning_effort` thinking level for exact catalog models;
  tool definitions; tool-call/reasoning replay fields. No cache control is
  sent at baseline.
- **Billing limitations:** per-token billing with discounted cached input is
  documented upstream and varies by model. qcode token counts are not costs:
  there is no pricing table in the client, and counts must never be
  presented as billing.

### 3.1a OpenAI Responses route (the `openai` provider)

- **Endpoint / override handling (verified gateway):** `POST
  {base}/responses` with `base` defaulting to `https://api.openai.com/v1`.
  `IsOfficialOpenAIEndpoint` is true only for the empty/`base_url`-unset
  case and the exact default URL. Custom endpoints can advertise a route
  for each model. Streaming, usage accounting
  and cache accounting reuse the shared Responses core
  (`parseResponsesStream`, `responsesUsageWire`, `buildResponsesBody` in
  `internal/llm/responses.go`).
- **Stateless resend (verified gateway):** the route defaults `store:
  false`; qcode resends the full conversation each turn. `store` is only
  enabled when the caller opts into `StoreResponses`,
  `PreviousResponseID`, or `ConversationID`. Full history is resent in all
  cases.
- **Durable instructions (verified gateway):** leading system messages are
  lifted into a leading `developer` input message, matching the ChatGPT SIWC
  policy. Request-only guidance goes to top-level `instructions` for
  GPT-6.2+ on the official endpoint (billed uncached, keeps the input prefix
  stable); on older models or custom endpoints it is appended as a trailing
  developer message.
- **Cache control (verified gateway):** `prompt_cache_key` is sent only on
  the official endpoint for pre-GPT-5.6 models (on GPT-5.6+ OpenAI routes
  caches automatically and recommends omitting `prompt_cache_key` unless
  separate per-customer accounting is needed, so omitting it enables
  cross-session prefix reuse). Optional `PromptCacheTTL` (`"30m"` or `"12h"`)
  can be opted into via `prompt_cache_options.ttl` on official GPT-5.6+
  routes (omitted by default). A 400 that rejects cache fields is retried
  once with the rejected fields removed; a rejection naming only
  `prompt_cache_options`/`comparison_response`/`ttl` keeps any sent
  `prompt_cache_key`. Other 400s are not retried. Cache-write tokens are
  mapped from `input_tokens_details.cache_write_tokens` (falling back to
  summing `cache_write_tokens_details` TTL buckets when omitted).
- **Thinking (verified gateway):** Models.dev reasoning efforts are sent as
  the Responses `reasoning: {effort, summary:"auto"}` object (not Chat's
  `reasoning_effort`); GPT-6.2+ `none` support follows the catalog entry.
  On official GPT-6+ routes, mid-conversation thinking changes keep top-level
  `reasoning.effort` fixed at the conversation baseline and append a
  `{"type":"configuration_update","reasoning":{"effort":"..."}}` input item
  in place (falling back to top-level effort on a 400 rejection and
  remembering the model as unsupported so later turns do not re-emit it).
  Encrypted reasoning items in the response output are replayed on
  subsequent turns.
- **Temperature:** omitted for reasoning-capable models, sent otherwise,
  mirroring the Chat route.
- **Failure semantics (verified gateway):** terminal `response.failed` /
  `response.incomplete` surface as `ResponsesFailedError` /
  `ResponsesIncompleteError` carrying partial usage. Rejected cache fields
  are the only automatically retried failure.

### 3.2 Custom `base_url` (unofficial hosts)

Custom endpoints can select different protocols per model.

- **`openai` provider on a custom `base_url`** (branch 1): the request goes
  to `{base}/responses`, same wire shape as 3.1a. Differences from the
  official endpoint: thinking choices come from the custom endpoint, `prompt_cache_key` is never sent, and request-only
  guidance uses a trailing developer message rather than top-level
  `instructions`. Usage decoding is identical to 3.1a.
- **`opencode-go` / Gemini proxies on the Chat path** (branch 4): same
  request shape and parser as Section 3.1, with the path preserved under
  the custom host (`/chat/completions`).

Common to both:

- **Usage (unknown):** custom servers may omit `usage`, use a different
  schema, or report non-billable proxy counts. Missing `usage` is handled as
  nil (Sections 3.1 / 3.1a); malformed shapes surface as stream/decode
  errors.
- **Cache capability (unknown):** nothing about the custom server's cache
  behavior follows from the protocol shape. `prompt_cache_key` is sent only
  on the official `openai` host; do not infer cache-breakpoint or billing
  behavior from protocol shape.
- **Billing limitations:** pricing is unknown and may not exist (self-hosted
  proxy). Counts are informational only.

### 3.3 ChatGPT subscription (SIWC Responses)

- **Endpoint / override handling (verified gateway,
  `internal/llm/chatgpt.go`):** default `https://api.openai.com/v1`, `POST
  {base}/responses`, Bearer auth with the OAuth access token from
  ChatGPT sign-in in `qcode setup`. A `base_url` containing `chatgpt.com/backend-api`
  selects the legacy Codex route: `?client_version=` on `/models` and the
  `ChatGPT-Account-Id` header. The legacy route rejects third-party OAuth
  clients (`rejected_by_access_enforcement / no_matching_rule`); the
  supported route is the default. Auth failures (401/403) are retried once
  after a serialized refresh.
- **Subscription contract (verified gateway):** qcode sends durable instructions
  in the first developer message in `input` (see the current cache-boundary
  policy below). The SIWC route rejects system roles. Requests
  use `store: false`, `stream: true`, plain Bearer auth, no
  `ChatGPT-Account-Id` on the supported route. Thinking level, when set, is
  sent as the Responses `reasoning` effort object; empty preserves the
  provider default (`medium`).
- **Routing headers (verified gateway):** `Authorization: Bearer <OAuth
  token>`; on the legacy `chatgpt.com/backend-api` base URL only, also sends
  `ChatGPT-Account-Id`, a stable `session-id` header, and echoes
  `x-codex-turn-state` when returned by the server. No `x-opencode-session`,
  no `anthropic-version`, no API-key header.
- **Usage fields (verified gateway):** shared `parseResponsesStream`: usage
  arrives only in the `response.completed` event as
  `response.usage{input_tokens, output_tokens}` mapped to `llm.Usage`.
  The shared parser also reads `input_tokens_details.cached_tokens` →
  `Usage.CacheReadTokens` and `cache_write_tokens` → `Usage.CacheWriteTokens`.
  Partial deltas carry no usage.
- **Inclusive versus separate input semantics (documented upstream):** same
  Responses accounting as Section 3.1: `input_tokens` is inclusive;
  `cached_tokens` / `cache_write_tokens` are subset details. Both are parsed
  by the shared Responses parser (see above).
- **Streaming event locations (verified gateway):**
  `response.output_text.delta` (text),
  `response.reasoning_summary_text.delta` (thinking),
  `response.output_item.added` + `response.function_call_arguments.delta`
  (tool calls), `response.completed` (output items + usage).
- **Missing-field semantics (verified gateway):** no `response.completed`
  usage object means nil `Usage`, counted as missing (Section 3.1).
- **Cache read/write reporting (verified gateway):** parsed by the shared
  Responses parser: `input_tokens_details.cached_tokens` →
  `Usage.CacheReadTokens`, `cache_write_tokens` → `Usage.CacheWriteTokens`.
- **Available controls (verified gateway):** `reasoning` effort
  (model-specific; typically `low/medium/high/xhigh`, GPT-6-class models also
  `max`/`ultra`), tools, `instructions`. `temperature` is
  never sent. No cache control is sent at baseline.
- **Billing limitations:** ChatGPT plan usage is subscription-based, not
  per-token. Reported tokens are informational and must not be costed.

### 3.4 OpenCode Go Responses route (Muse, Luna, Grok models)

- **Endpoint / override handling (verified gateway,
  `internal/llm/responses.go`, `internal/llm/opencode_go.go`):** `POST
  {base}/responses` under the default `https://opencode.ai/zen/go/v1` or a
  `--base-url` override. Section 2 describes route discovery. Some reasoning
  Responses models reject `temperature` (Luna returns 400), so the adapter
  never sends it.
- **Routing headers (verified gateway):** `User-Agent: qcode` (always),
  `x-opencode-session: <provider UUIDv4>` (always, Section 6),
  `Authorization: Bearer <key>` when set, `Content-Type: application/json`.
- **Usage fields (verified gateway):** same shared Responses parser as
  Section 3.3: `response.completed` → `response.usage{input_tokens,
  output_tokens}`, with `input_tokens_details.cached_tokens` →
  `Usage.CacheReadTokens` and `cache_write_tokens` → `Usage.CacheWriteTokens`.
- **Inclusive versus separate input semantics:** **unknown** for this
  gateway. The shape is Responses-compatible, but whether `input_tokens` is
  inclusive of cached tokens and whether detail subfields exist on this
  route is unverified gateway behavior. Do not copy OpenAI's accounting
  semantics onto gateway-reported counts without route evidence.
- **Streaming event locations (verified gateway):** identical to
  Section 3.3.
- **Missing-field semantics (verified gateway):** nil `Usage` when the
  terminal event carries no usage; counted as missing.
- **Cache read/write reporting (verified gateway):** parsed by the shared
  Responses parser: `input_tokens_details.cached_tokens` →
  `Usage.CacheReadTokens`, `cache_write_tokens` → `Usage.CacheWriteTokens`.
- **Available controls (verified gateway):** `reasoning` effort object for
  adapted models; tools; reasoning-replay via saved `ReasoningDetails`
  output items. No `temperature`. No cache control is sent at baseline.
- **Billing limitations:** gateway billing model is unverified from code;
  counts are informational and must not be costed or compared across
  providers.

### 3.5 OpenCode Go Messages route (Qwen and MiniMax models)

- **Endpoint / override handling (verified gateway,
  `internal/llm/anthropic.go`):** `POST {base}/messages` with
  `anthropic-version: 2023-06-01`, `max_tokens: 8192` (fixed), `stream:
  true`. System messages are lifted to top-level `system`; tool results
  become `tool_result` blocks; assistant turns become `text` + `tool_use`
  blocks.
- **Routing headers (verified gateway):** `x-api-key: <key>` (not
  `Authorization`), plus `User-Agent: qcode` and `x-opencode-session`
  (Section 6).
- **Usage fields (verified gateway):** `message_start.message.usage.
  input_tokens` seeds `Usage{InputTokens}`; a later
  `message_delta.usage.output_tokens` fills `OutputTokens`. Either half may
  be absent, leaving a partially populated `Usage` (the other field stays
  zero). Upstream Claude fields `cache_read_input_tokens` and
  `cache_creation_input_tokens` **are** read into `Usage.CacheReadTokens` and
  `Usage.CacheWriteTokens` (the TTL subcounts are ignored); when uncached,
  read, and write counts are all known, the complete input token count is
  derived as their sum (`anthropicFinalizeUsage`).
- **Inclusive versus separate input semantics:** **unknown** for this
  gateway. Anthropic protocol compatibility does not prove the gateway
  accepts `cache_control` breakpoints, attributes cache reads/writes, or
  bills like Claude.
- **Streaming event locations (verified gateway):** `content_block_start`
  (tool_use), `content_block_delta` with `text_delta` /
  `input_json_delta`, `message_start` (input usage), `message_delta`
  (output usage).
- **Missing-field semantics (verified gateway):** no usage events means nil
  `Usage`, counted as missing. A lone `message_start` yields input-only
  usage with zero output; consumers must treat zero output as
  "unreported", not as "no output tokens".
- **Cache read/write reporting (verified gateway):** none. No
  `cache_control` is sent on any request at baseline.
- **Available controls (verified gateway):** tools with `input_schema`,
  fixed `max_tokens`. `temperature` and thinking request fields are never
  sent on this route. No cache control is sent at baseline.
- **Billing limitations:** same as Section 3.4 — unverified gateway
  billing; counts are informational.

### 3.6 Ollama (`/api/chat`)

- **Endpoint / override handling (verified gateway,
  `internal/llm/ollama.go`):** `POST {base}/api/chat`, default
  `http://127.0.0.1:11434`. Model catalog from `GET /api/tags` with
  `/api/show` fallback for capabilities.
- **Routing headers (verified gateway):** `Content-Type: application/json`
  only. No auth, session, or version headers.
- **Usage fields (verified gateway):** per-line NDJSON
  `prompt_eval_count` (pointer — presence-gated) and `eval_count`, mapped
  to `Usage{InputTokens, OutputTokens}`. No cache subfields exist in this
  API.
- **Inclusive versus separate input semantics:** not applicable — Ollama
  documents no prompt-cache accounting on this endpoint (documented
  upstream, Ollama chat/usage docs). `prompt_eval_count` is the local
  prompt-evaluation count.
- **Streaming event locations (verified gateway):** `message.content`
  (text), `message.thinking` (thinking), `message.tool_calls` (calls),
  `error` (failure). Usage is set when a line carries `prompt_eval_count`.
- **Missing-field semantics (verified gateway):** lines without
  `prompt_eval_count` leave `Usage` nil; counted as missing like other
  routes.
- **Cache read/write reporting:** unsupported (documented upstream has no
  such fields; verified gateway parses none). Record as **unsupported**,
  not unknown.
- **Available controls (verified gateway):** `options.temperature` when
  non-nil, native `think` field, tools, image data. No cache control
  exists or is sent.
- **Billing limitations:** local inference has no billing. Counts are
  informational.

### 3.7 Gemini Developer API via native GenerateContent (`:streamGenerateContent`)

- **Endpoint / override handling (verified gateway,
  `internal/llm/gemini_native.go`, `internal/llm/gemini.go`):** `POST
  {root}/models/{model}:streamGenerateContent?alt=sse` with `root`
  defaulting to `https://generativelanguage.googleapis.com/v1beta`
  (the `.../v1beta/openai` compat default is normalized to this root).
  Auth is `x-goog-api-key`, not `Authorization: Bearer`. Custom `base_url`
  proxies with native catalogs also use this route. The SDK
  reference (`google-antigravity/antigravity-sdk-python`) connects natively
  via `GeminiAPIEndpoint(api_key)` / `GEMINI_API_KEY` and surfaces
  `UsageMetadata{cached_content_token_count, thoughts_token_count,
  service_tier}`; qcode now uses that native shape directly (#104).
- **Usage fields (verified gateway):** every SSE `data:` chunk may carry
  `usageMetadata{promptTokenCount, candidatesTokenCount, thoughtsTokenCount,
  cachedContentTokenCount, totalTokenCount}` (cumulative, last wins).
  Decoded via `geminiNativeUsageWire.mergeInto` into `llm.Usage`:
  input = `promptTokenCount` (inclusive, includes cached per
  `https://googleapis.github.io/js-genai/release_docs/interfaces/types.UsageMetadata.html`);
  output = `candidatesTokenCount` + `thoughtsTokenCount` (reasoning is a
  subset, never added); cache-read = `cachedContentTokenCount`;
  reasoning = `thoughtsTokenCount`. `totalTokenCount` is informational.
  The compat proxy path still uses `stream_options.include_usage` and maps
  `prompt_tokens_details.cached_tokens` when present.
- **Cache read/write reporting (verified gateway):**
  native `cachedContentTokenCount` feeds `CacheReadReported` and the
  `/usage` `Cached input share (reported subset)` ratio. When the route
  omits cache details, `/usage` correctly shows `unavailable`, never `0`.
  No write field exists on this route; writes are never inferred.
- **Available controls (verified gateway):** `generationConfig.thinkingConfig`
  with `thinkingLevel` (3/4-series, e.g. `HIGH`, `XHIGH` for Hydrogen) or
  `thinkingBudget` (2.5-series, `none` → 0, best-effort budgets otherwise);
  tool definitions as `tools[{functionDeclarations}]` with
  `additionalProperties` stripped (Gemini rejects it with 400); tool-call
  `thoughtSignature` replayed verbatim in the next `contents` (required for
  Gemini 3 reasoning chains). `temperature` is never sent (fixed sampling
  defaults). No `prompt_cache_key` is sent (frozen #81, OpenAI-official-only).
- **Prefix stability (verified gateway, #103):** durable `messages[0]`
  becomes native `system_instruction` byte-stable; per-request cwd /
  learning / dynamic / work history / notice / recovery moves to a trailing
  `user` part (ChatGPT uses `developer`; Gemini uses `user` because
  developer-role support is undocumented on compat and unnecessary natively).
  Trust wrappers are preserved. `PrefixHash` still changes on dynamic-only
  edits so calibration invalidates, while the wire prefix
  (`system_instruction` + append-only `contents`) stays stable for
  implicit-cache match.
- **Billing limitations:** implicit caching only. Gemini 3/3.1/3.5 need
  4096 minimum prefix, 2.5 needs 2048 (see Gemini Cache Billing); short
  prompts never hit. Counts are informational, never bills.

### Unsupported versus unknown

| Behavior | Unsupported (will not implement) | Unknown (needs evidence before use) |
| --- | --- | --- |
| Ollama cache fields/endpoints | Yes — no such API surface | — |
| Custom-endpoint cache semantics | — | Yes — varies by server |
| `chatgpt` cache controls | Not in first release (Section 8) | Whether SIWC honors them at all |
| OpenCode Go Responses cache accounting | Not in first release | Whether counts are inclusive; whether detail fields exist |
| OpenCode Go Messages `cache_control` / Claude billing | — | Yes — protocol shape proves nothing |
| `openai` (Responses) cache detail fields | Parser reads `cached_tokens` / `cache_write_tokens` when present | Whether every model returns them |

## 4. Sample payloads (absent versus explicit-zero)

Shapes are taken from the baseline adapters. `llm.Usage` serializes as
`{"prompt_tokens": N, "completion_tokens": M}`; a nil `*Usage` serializes as
`null` and means "unreported", which is different from explicit zero.

### Chat Completions usage event

Usage present:

```json
{"id": "chatcmpl-1", "choices": [], "usage": {"prompt_tokens": 1200, "completion_tokens": 340}}
```

Usage absent (any event without `usage`; `Response.Usage == nil`):

```json
{"id": "chatcmpl-1", "choices": [{"delta": {"content": "hi"}}]}
```

Explicit zero (decodes to `Usage{0, 0}`, non-nil — counts as reported):

```json
{"id": "chatcmpl-1", "choices": [], "usage": {"prompt_tokens": 0, "completion_tokens": 0}}
```

Minimal Chat request body sent by qcode (verified gateway):

```json
{"stream": true, "stream_options": {"include_usage": true}, "model": "gpt-5", "messages": []}
```

### Responses usage event (`chatgpt` and OpenCode Go Responses)

Usage present (only inside `response.completed`):

```json
{"type": "response.completed", "response": {"output": [], "usage": {"input_tokens": 15000, "output_tokens": 320}}}
```

Usage absent (`Response.Usage == nil`):

```json
{"type": "response.completed", "response": {"output": []}}
```

Explicit zero:

```json
{"type": "response.completed", "response": {"output": [], "usage": {"input_tokens": 0, "output_tokens": 0}}}
```

Upstream detail shape (documented upstream, **not** parsed at baseline —
shown so later issues know what to add):

```json
{"usage": {"input_tokens": 12000, "input_tokens_details": {"cached_tokens": 4000, "cache_write_tokens": 7000}}}
```

### Anthropic Messages usage events (OpenCode Go Messages route)

Input usage at stream start:

```json
{"type": "message_start", "message": {"usage": {"input_tokens": 900}}}
```

Output usage later:

```json
{"type": "message_delta", "usage": {"output_tokens": 120}}
```

Neither event (`Response.Usage == nil`); or input-only, which decodes to
`Usage{InputTokens: 900}` with `OutputTokens` zero meaning "unreported",
not "free of output".

Upstream Claude cache shape (documented upstream, **not** parsed, and
gateway support **unknown**):

```json
{"usage": {"input_tokens": 900, "cache_read_input_tokens": 800, "cache_creation_input_tokens": 100}}
```

### Ollama usage line

Usage present:

```json
{"message": {"role": "assistant", "content": "hi"}, "prompt_eval_count": 42, "eval_count": 7}
```

Usage absent (`Response.Usage == nil` — any line without
`prompt_eval_count`):

```json
{"message": {"role": "assistant", "content": "hi"}}
```

Explicit zero (presence-gated: decodes to `Usage{0, 0}`, non-nil):

```json
{"message": {"role": "assistant", "content": "hi"}, "prompt_eval_count": 0, "eval_count": 0}
```

## 5. `x-opencode-session` behavior and restore/reset lifecycle

(Verified gateway: `internal/llm/openai.go`, `internal/llm/opencode_go.go`,
`internal/agent/persistence.go`, `internal/agent/agent.go`.)

- **Creation:** `newOpenCodeGo` mints one UUIDv4 per provider instance
  (`newOpenCodeSessionID`) and stores it as `sessionID`. The `openai`
  provider constructs with an empty session ID.
- **Sending:** every `opencode-go` request carries
  `x-opencode-session: <uuid>` — `GET /models` and all three `Complete`
  routes (Chat, Responses, Messages). The same value is reused across all
  requests from one provider instance (covered by
  `TestOpenCodeGoReusesSessionIDForAllRequests`). The `openai`, `chatgpt`,
  and `ollama` providers never send this header.
- **Purpose:** non-secret routing identity that keeps related requests on
  the same gateway backend. It is safe to persist and is not a credential.
- **Checkpoint:** `publishCheckpoint` saves it as `SavedState.ProviderSession`
  whenever the provider implements `SessionIdentity()`.
- **Restore:** `RestoreState` calls
  `RestoreSessionIdentity`, which accepts only UUID-shaped values and only
  when the provider name is `opencode-go`; anything else fails with
  `invalid provider session identity`. `/resume` therefore continues on the
  same gateway session.
- **Fresh state:** `RestoreFreshState` never imports conversation state or
  provider identity — only settings (provider, model, thinking, endpoint,
  context/tools config). A fresh agent mints a new provider instance and a
  new session ID.
- **Reset (`/new`, `ResetSession`):** clears conversation history,
  `sessionUsage`, `contextUsage`, learning state, and tool grants, but does
  **not** rotate the provider instance or its session ID. (Separately,
  provider/model switches refresh context accounting and clear the custom
  capacity override — `docs/providers.md`.) Gateway-side cache entries, if
  any, are unaffected by client resets — a reset changes the rendered prefix
  and therefore normally ends prefix reuse.

## 6. Streaming and accounting notes

- **Every current `Complete` implementation requests streaming, including
  when `onText` is nil** (verified gateway): Chat (`"stream": true` plus
  `stream_options.include_usage`), both Responses adapters (`"stream":
  true`), Anthropic Messages (`"stream": true`), Ollama (`"stream": true`).
  A nil callback only skips fan-out; the transport still streams and usage
  still arrives on stream events. Non-streaming transport support is outside
  this epic.
- **Context usage is not billing.** `CTX` shows remaining capacity from the
  latest completion's input+output counts (or an estimate); it includes
  cached input in the context and must not be read as spend
  (`docs/context.md`).
- **Session totals are reported counts with a missing-counter**, not
  invoices: `SessionUsage{InputTokens, OutputTokens, TotalTokens, Missing}`
  accumulates per completion; nil usage increments `Missing`
  (`internal/agent/usage.go`, `docs/token-usage.md`).
- **A cache key does not guarantee a hit.** Documented upstream: keys
  influence routing/accounting separation, not pinning; reuse additionally
  requires prefix match, minimum length, lifetime, same machine/region/org,
  and unchanged prefix-affecting settings (model, tools, reasoning effort,
  verbosity, compaction).
- **Preserved boundaries (not changed by this issue):** tool-call and
  reasoning replay formats per route, trust wrappers
  (`trust.Wrap`/`UnwrapRestored`, `origin`/`untrusted` provenance),
  output/session redaction, and agent isolation (per-agent counters) all
  stay as-is. Cache work must not move untrusted content between roles to
  chase prefix stability (deferred explicitly below).

## 7. Frozen first-release control policy

Until separately reviewed route/model evidence lands, the only new cache
control permitted is:

- Official OpenAI Responses route (`IsOfficialOpenAIEndpoint` true,
  `p.name == "openai"`) **may** receive a stable `prompt_cache_key`.
  Key choice and rotation policy belong
  to the implementing issue, with the constraint that keys separate
  accounting groups and never carry secrets.

Everything else receives **no new cache fields**:

- Custom OpenAI-compatible endpoints, `chatgpt`, OpenCode Go
  Responses/Messages routes, and Ollama: no `prompt_cache_key`, no
  breakpoint markers, no retention/TTL fields, no prewarm flags.
- The existing `x-opencode-session` header behavior is preserved exactly
  (Section 5); it is routing identity, not a cache control, and must not be
  repurposed as one.
- No existing request field is removed or renamed to make room for caching.

Additional controls require separately reviewed route/model evidence, not
implementer guesswork — in particular, Anthropic-shaped Messages requests
need gateway evidence that `cache_control` is accepted and how it is
billed before any breakpoint is sent.

Cache writes are reported where the protocol exposes them (a later issue
adds the detail parsers) even though this release does not request
explicit writes.

## 8. Explicitly deferred

- Explicit cache-breakpoint markers (`prompt_cache_breakpoint`,
  `cache_control`).
- Extended retention / TTL selection (`prompt_cache_retention`,
  `prompt_cache_options.ttl`).
- Prewarming (`prompt_cache_options.prewarm`).
- Pricing tables and any cost computation in the client.
- Relocating untrusted content between roles (system/developer/user/tool)
  to engineer prefix stability. Trust boundaries outrank cache-hit rates.

## 9. Resolved versus unresolved evidence

Resolved by this document: the four registered providers; the seven-branch
routing matrix; model protocol discovery; per-route endpoints, headers,
usage locations, and missing semantics; sample absent/explicit-zero
payloads; session-header lifecycle; streaming-always; the frozen control
policy.

Unresolved (carried forward, not assumed):

1. Whether OpenCode Go Responses `input_tokens` is inclusive of cached
   tokens, and whether the gateway forwards `input_tokens_details`.
2. Whether OpenCode Go accepts `cache_control` on the Messages route, what
   it bills, and whether Claude cache prices apply.
3. Whether the SIWC (`chatgpt`) endpoint honors `prompt_cache_key`,
   breakpoints, or extended retention.
4. Per-model minimum cacheable lengths and cache lifetimes for the gateway
   routes (upstream values describe OpenAI/Claude directly, not the
   gateway).
5. Custom-endpoint usage schemas and cache behavior (per-server unknowns).
6. Whether gateway Responses usage ever includes per-lifetime write
   breakdowns (`cache_write_tokens_details`).

## 10. References

- OpenAI prompt-caching guide (documented upstream; fetched 2026-11-05):
  `https://developers.openai.com/docs/guides/prompt-caching` — key/rotation
  guidance, breakpoint modes, `input_tokens_details` shapes, lifetime and
  billing rules for GPT-5.6 and later versus earlier models.
- Claude prompt-caching docs (cited, not re-fetched for this issue;
  accessed 2026-11-05):
  `https://platform.claude.com/docs/en/build-with-claude/prompt-caching` —
  `cache_control` breakpoints, `cache_read_input_tokens` /
  `cache_creation_input_tokens`. Gateway applicability unknown (Section 3.5).
- OpenCode Go docs (cited; accessed 2026-11-05):
  `https://opencode.ai/docs/go/` — gateway endpoint and protocol routing
  context. Route evidence comes from qcode source, not this page.
- Ollama chat API docs (cited; accessed 2026-11-05):
  `https://docs.ollama.com/api/chat` — `/api/chat` request/stream shape;
  no cache surface.
- qcode sources at baseline `768e834`: `internal/llm/openai.go`,
  `internal/llm/chatgpt.go`, `internal/llm/opencode_go.go`,
  `internal/llm/responses.go`, `internal/llm/anthropic.go`,
  `internal/llm/ollama.go`, `internal/llm/thinking.go`,
  `internal/llm/types.go`, `internal/agent/persistence.go`,
  `internal/agent/usage.go`, `internal/agent/agent.go`;
  `docs/providers.md`, `docs/token-usage.md`, `docs/context.md`.

## 11. Verification

- Route names, model IDs, headers, and usage locations verified against the
  files listed above; links verified against `docs/providers.md`,
  `docs/token-usage.md`, and `docs/context.md`.
- Fixture-based tests only; no live API calls: `go test ./...`.

## 12. Normalized usage and session coverage contract (schema 2)

Issue #73. Shared contract only — no adapter cache mapping, no aggregation
UI, no costs, no provider capability switches.

### Per-request `llm.Usage`

- All fields are optional `*int`: `InputTokens` (complete logical input),
  `OutputTokens`, `CacheReadTokens`, `CacheWriteTokens`,
  `UncachedInputTokens`, `ReasoningTokens`. `nil` means unknown; a pointer
  to zero is an explicitly reported zero.
- JSON keys: `prompt_tokens`, `completion_tokens` (kept),
  `cache_read_tokens`, `cache_write_tokens`, `uncached_input_tokens`,
  `reasoning_tokens`. Unknown serializes as `null`, never as numeric zero.
- `InputTokens` is inclusive of cache reads/writes exactly once.
  `OutputTokens` already includes reported reasoning when the protocol says
  so. Reasoning and cache counters are breakdown subsets and are never added
  to totals. Per-request total is the sum of known input and known output
  (partial subtotal when either side is missing); 1000 input / 100 output /
  800 cache-read / 20 reasoning yields 1100.
- Nil/all-unknown `Usage` is absent usage. Negative wire values become
  unknown for that field. Cache reads or writes individually exceeding known
  inclusive input — or a known breakdown sum exceeding it — are discarded
  for ratios/aggregation while valid input/output totals are retained.
  Reasoning exceeding output becomes unknown. Inconsistent optional metadata
  never fails successful text generation.
- Provider wire JSON structs stay private to adapters
  (`openAIUsageWire`, `responsesUsageWire`, Anthropic/Ollama event shapes);
  wire usage is never decoded directly into normalized `Usage`. Shared
  validation lives in `llm.NormalizeUsage` with presence-safe accessors
  (`KnownInput`, `KnownOutput`, `KnownCacheRead`, `KnownCacheWrite`,
  `KnownUncached`, `KnownReasoning`, `Total`, `IsAbsent`, `NewUsage`,
  `IntPtr`). Consumers must never dereference unknown fields or display
  them as a reported zero.
- `llm.Request` carries `PromptCacheKey string`, a session-stable namespaced
  cache identity (provider/model/purpose; `internal/llm/cachekey.go`). The
  shared Responses builder emits it as `prompt_cache_key` only when the
  target is the official OpenAI endpoint (`IsOfficialOpenAIEndpoint`) and a
  cache session exists; custom base URLs (including OpenCode Go) never
  receive it. The ChatGPT route uses the same official-endpoint gate.
  Cache-key emission is still independent of any cache-control policy.

### Session `llm.SessionUsage`

- Existing integer sums and JSON names are kept: `input_tokens`,
  `output_tokens`, `total_tokens`, `missing_completions`. `TotalTokens` is
  the sum of the known input and known output components (partial subtotal
  when either side is missing). Successful calls with no usable usage add
  to `missing_completions`. Failed calls with no usable usage add to
  `failed_without_usage`. Older saved totals can include failures in
  `missing_completions`.
- Added coverage bookkeeping (all `snake_case`): `requests`,
  `input_reported`, `output_reported`, `cache_read_reported`,
  `cache_write_reported`, `cache_read_tokens`, `cache_write_tokens`,
  `cache_ratio_read_tokens`, `cache_ratio_input_tokens`,
  `cache_ratio_requests`, `legacy_uncertain`. Counters count requests,
  never token quantities.
- Cache-ratio sums include only requests with both known complete input and
  known valid cache-read counts. The hit ratio is
  `cache_ratio_read_tokens / cache_ratio_input_tokens` and is unavailable
  when there are no eligible requests or the denominator is zero; it can
  never be negative or exceed 100%. `cache_ratio_read_tokens` is separate
  from every reported cache-read sum.
- `legacy_uncertain` marks sessions that may mix pre-schema-2 ambiguous
  zeros with presence-aware counts (e.g. checkpoints restored from before
  `UsageSchemaVersion` 2). Trace `usage` events carry
  `usage_schema_version: 2` (`llm.UsageSchemaVersion`).
- Specialized adapter cache mapping (#74–#76) and full aggregation UI (#77)
  build on this contract; this issue only keeps those call sites compiling
  with minimal presence-safe behavior.

## 13. Session-stable cache keys for the official OpenAI Responses route (#81)

Implemented control under the frozen policy (Section 7). Upstream contract:
`prompt_cache_key` is a documented OpenAI field (prompt-caching guide,
`prompt_cache_key` examples for Responses and Chat Completions; SIWC key
examples in the multi-turn agent guide). The client sends it only on the
official OpenAI Responses route
(`p.name == "openai"` and `IsOfficialOpenAIEndpoint` true). All other
routes omit it even when `Request` carries a key.

- **Identity:** each agent owns one random UUIDv4 cache-session identity,
  independent of provider-instance IDs. Persisted as
  `SavedState.CacheSessionID` (base identity only). Lazily generated when
  missing from legacy saves; malformed stored values regenerate safely.
  Never derived from prompt content, credentials, cwd, or personal
  identifiers.
- **Stability:** the same base identity is reused across normal/tool turns
  and compaction within an agent session, survives resume, and is distinct
  per agent. `/new` (`ResetSession`) rotates the identity.
- **Namespacing:** the transmitted key is
  `NamespacedCacheKey(base, provider, model, purpose)` — a fixed-length
  64-character hex digest of non-secret namespace components only, so the
  wire value stays within the documented API limit regardless of model ID
  length. Model/provider switches keep the agent identity but change the
  transmitted namespace; switching back may reuse a namespace. Normal
  requests use purpose `chat`; compaction uses `compact`; learning
  proposals use `learn`, so auxiliary requests cannot share the chat key.
- **Routing separation:** the existing `x-opencode-session` header behavior
  is unchanged on all three OpenCode Go routes; the cache identity is a
  different lifecycle.
- **Failures:** no explicit cache markers, TTL/retention, prewarm,
  model-route additions, or config UI. A 400 cache-field rejection is retried
  once without any cache fields (safe: a 400 rejects before execution, so no
  billable completion is replayed).

Session partitioning prioritizes isolation and a stable identity per agent.
Separate agents never share an identity, which may reduce cross-session
reuse and guarantees no hit-rate improvement. Existing automatic provider
caching remains provider-owned. Key material never appears in trace spans,
session usage, or UI; persistence stores only the base identity.

## ChatGPT, OpenAI Responses, and Gemini request context refinement

ChatGPT and OpenAI Responses put durable instructions in the first developer
message in Responses `input`. During a running conversation, qcode inserts the
working directory, agent roster and work-history excerpts before the new user
message, or after a completed group of tool results, in strictly append-only
order. Each subsequent request replays those context updates at their original
positions. When a field changes, qcode adds an update for that field. Roster
and work-history excerpts retain their trust wrappers.

On official GPT-6+ ChatGPT and OpenAI Responses routes, changing the thinking
level mid-conversation keeps top-level `reasoning.effort` fixed at the
conversation's initial baseline and appends an inline
`{"type":"configuration_update","reasoning":{"effort":"..."}}` input item so
the prior prefix stays cacheable.

Retrieved learning, question budgets, and recovery notices travel via
`RequestOnlyInstructions` (top-level `instructions` on official GPT-6.2+, or a
trailing developer message on older models and custom endpoints). The context
updates live in memory. After resume, model/backend switch, or compaction,
qcode rebuilds them from current state against the new history.

Gemini continues to send request context as a trailing user message, which its
endpoints accept. The request estimate includes the messages and tools sent to
each provider.

The [official prompt caching guide](https://developers.openai.com/api/docs/guides/prompt-caching)
explains that reuse requires a matching prefix and recommends stable content
before changing content. This layout improves eligibility; actual cache reads
still depend on the model, cache lifetime and server routing. Live SIWC hit-rate
improvement must be measured with provider-reported usage across real turns.


## ChatGPT SIWC and OpenAI Responses cache boundaries (current policy)

This section supersedes the historical #81 exclusions of ChatGPT above.
On the official endpoint (`https://api.openai.com/v1`), both `chatgpt` and
`openai` send the session-stable, provider/model/purpose-namespaced
`prompt_cache_key` on pre-GPT-5.6 models only. On GPT-5.6 and later, OpenAI
handles cache routing automatically and recommends omitting `prompt_cache_key`
unless separate per-customer cache accounting is needed; omitting it avoids
`prompt_cache_key_changed` misses and allows cross-session / cross-agent
prefix reuse when durable instructions and tool definitions match. Session
resume, reset, compaction and learning retain their existing identity
lifecycle for pre-GPT-5.6 routes.

Durable instructions lead the input as a developer message for all ChatGPT and
OpenAI Responses models. Environment updates (`cwd`, dynamic context, work
history) and GPT-6+ mid-conversation `configuration_update` reasoning effort
changes are inserted in strictly append-only order where they first apply, and
later requests preserve them in place alongside assistant output and reasoning
items. Current learning references and request-only notices follow the
replayable history. On official GPT-6.2+ requests they use top-level
`instructions`, which OpenAI renders after input and bills uncached. Older
models, unknown model names, and custom endpoints use a trailing developer
message for that guidance.

The server selects implicit cache writes and lookup boundaries by default.
Callers may opt into `PromptCacheTTL` (`"30m"` or `"12h"`) via
`prompt_cache_options.ttl` on official GPT-5.6+ routes. Custom and legacy
endpoints omit `prompt_cache_key` and `prompt_cache_options.ttl`; the legacy
`chatgpt.com/backend-api` fallback forwards a stable `session-id` header and
echoes `x-codex-turn-state` when present. `store:false` and `stream:true`
remain required on SIWC. A 400 cache-field rejection is retried once without
the rejected `prompt_cache_*` fields, keeping the developer-message shape so
the reusable prefix stays byte-identical. A 400 rejecting
`configuration_update` is retried once using top-level `reasoning.effort`, and
the provider remembers that model as unsupported so later turns send top-level
effort directly without re-emitting `configuration_update`.
Other 400s are not retried.

Sources: [SIWC models and inference](https://developers.openai.com/siwc/token-sharing-open-source/models-and-inference)
establishes the public Responses endpoint and stateless streaming contract;
[OpenAI prompt caching](https://developers.openai.com/api/docs/guides/prompt-caching)
establishes model-specific boundaries, routing keys and the multi-turn tool-result
pattern. On GPT-5.6 and later, keys are for accounting separation rather than
necessary routing optimization; the breakpoints address prefix reuse.

Validation is structural and offline: endpoint/model gating, continuation prefix
stability, images, opaque replay, empty keys and rejection behavior. No live cache
rate or improvement over Codex has been established. Measure matched real sessions
with `sum(cached_tokens) / sum(input_tokens)`, separately report cold and repeated
turns, and retain missing-usage coverage and latency. Note that on GPT-6.2+
(and any model following GPT-6.2+ Responses behavior), top-level `instructions`
are billed as uncached input even when repeated; request-only learning/recovery
guidance routed there therefore lowers the measured `cached_tokens / input_tokens`
ratio without implying broken prefix matching, while reusable guidance stays in
the leading developer input message. An aggregate ratio alone cannot diagnose
misses without per-request `cached_tokens`/`cache_write_tokens` and cache
diagnostics (see `/usage`'s rolling last-five-requests breakdown). A 97% OpenCode
result on a different model/workload is not a directly comparable target. See
[cachebench](cachebench.md) for synthetic measurement and its limitations.

## Codex static comparison (gpt-6.x SIWC, no live calls)

Snapshot: `openai/codex @ 583ec34` (Nov 2026), surveyed via sparse checkout
(`codex-rs/core`, `codex-rs/codex-api`, `codex-rs/protocol`).
qcode baseline at the time of the comparison: `internal/llm/chatgpt.go`
(`buildCodexBody`, `doCodex`),
`internal/llm/chatgpt_cache.go` (`chatGPTCacheInput`), `internal/llm/responses.go`
(`responsesInput`, `responsesUsageWire`, `parseResponsesStream`),
`internal/llm/cachekey.go`, `internal/agent/prepared_request.go`
(`prepareNormalRequest`), `internal/agent/cache_session.go`.

### qcode baseline (Codex parity, all models)

- SIWC contract: `POST {base}/responses` on `https://api.openai.com/v1`,
  `store: false`, `stream: true`, Bearer OAuth, no `ChatGPT-Account-Id`.
- Durable system content always becomes a leading developer message in
  `input`. Request-only guidance rides a trailing developer message on older
  models and custom endpoints; on official GPT-6.2+ endpoints it is sent as
  top-level `instructions` (appended after input, billed uncached, excluded
  from the cacheable prefix). The durable prefix itself never uses top-level
  `instructions`. Verified by `TestChatGPTCachePolicyRouting` and
  `TestChatGPTCodexParityBaselineWire`.
- Cache controls on official endpoint only
  (`IsOfficialOpenAIEndpoint`): session-stable hashed `prompt_cache_key`
  (`NamespacedCacheKey(base, provider, model, purpose)`, 64-char digest,
  rotated on `/new`, namespaced by model/purpose) and nothing else. No
  `prompt_cache_options`, no explicit `prompt_cache_breakpoint` markers —
  implicit caching only, like Codex. The trailing ephemeral developer tail
  is unmarked; assistant/reasoning replay is untouched. Continuation keeps
  the first N items byte-identical
  (`TestChatGPTCacheBoundariesSurviveContinuation`).
- Thinking: `thinkingFields` omits `reasoning` when no level is set
  (server default preserved); otherwise sends the Responses `reasoning`
  effort object. No `verbosity`, `text.format`, `parallel_tool_calls`,
  `configuration_update`, `allowed_tools`, `defer_loading`, TTL, prewarm,
  or `previous_response_id` is sent.
- Rejection: a 400 mentioning `prompt_cache*` is retried once without any
  `prompt_cache_*` fields, keeping the developer-message shape so the
  reusable prefix stays byte-identical; other 400s are not retried.

### Codex wire (same snapshot)

- Request type: `codex-api/src/common.rs` `ResponsesApiRequest` carries
  `model, stream, input, tools, tool_choice: "auto", parallel_tool_calls,
  reasoning (always `Some`, model default resolved), store: false,
  stream: true, include: ["reasoning.encrypted_content", ...],
  prompt_cache_key (optional), prompt_cache_options (only when a per-turn
  `prompt_cache_ttl` override is set), text (verbosity/output schema),
  no top-level `instructions` field. Base instructions enter `input` as the
  first developer message with thread-namespaced stable IDs
  (`core/src/client.rs` `build_responses_request`).
- Key policy: `core/src/thread_manager.rs` `PromptCacheKey::{SessionDerived,
  Custom, Omit}` (default `SessionDerived`), independent of session identity
  headers. Derivation (`core/src/client.rs` `session_derived_cache_key`):
  `session_id_override`, else `source:parent_thread_id` for internal
  sessions, else `responses_metadata.session_id` (raw thread UUID, not a
  hash). Inherited by child/delegate/guardian sessions unless overridden.
  Tests: `core/tests/suite/prompt_cache_key.rs`.
- Prefix: `Prompt { base_instructions, input, tools }` plus thread-scoped
  prefix IDs; `for_prompt()` normalization; reference-context injected once
  then diffed; settings/permission/environment changes appended after the
  existing prefix (`core/tests/suite/prompt_caching.rs`
  `prefixes_context_and_instructions_once_and_consistently_across_requests`,
  `overrides_turn_context_but_keeps_cached_prefix_and_key_constant`).
  No `prompt_cache_breakpoint` string exists anywhere under `codex-rs`
  (implicit caching only); `prompt_cache_options` is `None` unless the host
  passes a TTL override.
- Transport: HTTP sends full `input` with `store: false`; WebSocket reuses
  one connection per turn and sends only the delta with
  `previous_response_id` when the full logical request is a compatible
  extension (`core/src/client.rs` continuation logic). This saves bytes, not
  cache eligibility: KV reuse still needs an exact prefix match.
- Reasoning mid-conversation: on supported GPT-6+ models Codex appends a
  `configuration_update` input item to change effort while keeping
  top-level `reasoning.effort` unchanged, preserving the earlier prefix.
  Tool evolution uses stable definitions plus `allowed_tools` /
  `defer_loading` / incremental `AdditionalTools` instead of rewriting the
  tool list.
- Usage: `codex-api/src/sse/responses.rs` `ResponseCompletedUsage` maps
  `input_tokens_details.cached_tokens` and `cache_write_tokens` into
  `TokenUsage { input_tokens, cached_input_tokens,
  cache_write_input_tokens, ... }` as `i64` with `#[serde(default)]`
  (missing/null becomes `0`). `protocol/src/protocol.rs` `TokenUsage`
  reports `cached_input` and `non_cached_input = input - cached`.

### Diff matrix (qcode vs Codex)

| Area | qcode | Codex | Cache relevance |
| --- | --- | --- | --- |
| `prompt_cache_key` value | 64-char SHA-256 digest of (base, provider, model, purpose) | raw `session_id` (or `source:parent_thread`) | For GPT-5.6+ the key is accounting separation, not routing; form alone should not change hit rate. Model/purpose namespacing rotates the key where Codex keeps it. |
| Key lifecycle | per-agent, survives resume, rotates on `/new`, changes on model switch | per-thread, survives resume/fork, inherited by children, stable across model switches | Model-switch and compact/learn purpose changes start a new accounting group in qcode. |
| `prompt_cache_options` | never sent (implicit default, like Codex) | omitted unless a TTL override is set (server implicit default) | Parity: both rely on the server implicit default; no explicit-send vs omit mismatch. |
| Breakpoints | none explicit (implicit only) | none explicit (implicit only) | Parity. Previously qcode marked every user/tool-result ending, consuming up to 4 write slots and risking implicit-write misses when modes mixed; removed to match Codex. |
| `gpt-6.1-terra` | key only, no options/breakpoints, so no 400 path in practice; key rejection (if ever) falls back to keyless same-shape retry | sends no cache fields, so no 400 path | Parity. Version-compare explicit gating removed with the implicit-only wire. |
| Instructions | durable content always leading developer message in `input`; request-only guidance: trailing developer message, or top-level `instructions` on official GPT-6.2+ | first developer message in `input`, never top-level `instructions` (asserted `body["instructions"] is none`) | Durable-prefix parity; request-only tail differs by route (GPT-6.2+ official uses top-level `instructions`), never part of the cached prefix |
| Reasoning | omitted when thinking is empty | always explicit (default resolved), plus summary/context/verbosity controls | Both stable if unchanged; mid-session thinking changes break the prefix on qcode (top-level change) where Codex uses `configuration_update` on supported GPT-6+. qcode has no verbosity/text control. |
| Tools | full list resent each turn, stable order, no `allowed_tools`/`defer_loading` | stable list plus `allowed_tools`, `defer_loading: true`, incremental `AdditionalTools` | Same prefix when stable; Codex avoids rewriting the tool prefix when the callable set changes. |
| Tail at the comparison snapshot | request-only developer message moved after new history on each turn | permissions and environment updates appended to prior history | The moving message shortened the matching prefix. The current ChatGPT request builder keeps reusable context at its original position. |
| `store` / `previous_response_id` | `store: false`, full resend, no `previous_response_id` | `store: false`; HTTP full resend, WebSocket delta via `previous_response_id` when compatible | Transport parity on HTTP; WebSocket delta is a byte saver, not a separate cache switch. |
| Compaction | new shorter prefix, new purpose key (`compact`) | new shorter prefix, same session-derived key | Both reset the reusable prefix; qcode additionally separates accounting. |
| Usage parse | presence-aware pointers: missing/null details stay unknown (`unavailable`, never `0`); inconsistent breakdowns discarded | `i64` defaults: missing/null details become `0` | Explains the reported symptom directly: the same SIWC payload with omitted `input_tokens_details` shows `unavailable` in qcode `/usage`/trace and `0 cached` in Codex. Neither is a hit. |

### Shipped parity change (this issue)

- ChatGPT wire is now implicit-only for all models: stable key only, no
  `prompt_cache_options`, no explicit breakpoints, always leading
  developer instructions. Only `internal/llm/chatgpt.go` and
  `internal/llm/chatgpt_cache.go` changed; OpenCode Go, Anthropic,
  Ollama, Gemini, agent prefix, and usage accounting are untouched.
  (The `openai` provider later migrated to Responses under #115.)
- Remaining deltas vs Codex (not changed here by scope): raw thread-ID key
  vs hashed namespaced digest (accounting-only on GPT-5.6+, no routing
  effect); always-explicit reasoning/verbosity/text controls vs omit-when-
  empty; `allowed_tools`/`defer_loading`/incremental tools vs stable full
  list; WebSocket `previous_response_id` delta vs HTTP full resend;
  `configuration_update` for mid-session effort changes (no live
  measurement yet).

### Interpreting zero and unavailable cache reads on SIWC

qcode reads `response.usage.input_tokens_details.cached_tokens` from the
terminal Responses event. A reported zero contributes zero reads and the
reported input to the share. An absent or invalid cache count leaves that
request outside the share. Neither outcome identifies the cause of a miss.
Set `QCODE_RESPONSES_DIAGNOSTICS=1` before starting the session. After
each completed Responses turn, `/usage` explains whether qcode skipped
the comparison for lack of a baseline ID, sent it and received no usable
report, retried without it after a cache-field rejection, or received a
provider result. A returned `unavailable` is an explicit provider result. The share
always uses the reported token counts. OpenAI's SIWC guide gives no minimum
cache share for subscription traffic. [SIWC models and inference](https://developers.openai.com/siwc/token-sharing-open-source/models-and-inference) · [Prompt cache diagnostics](https://developers.openai.com/api/docs/guides/prompt-caching/diagnostics)

An HTTP rejection before streaming counts as a failed request without
usage. On the official endpoint qcode retries a pre-stream HTTP 503 with
`subscription_sharing_user_unavailable` or
`subscription_sharing_usage_unavailable` once with the same credentials.
It waits one second by default and honors a valid `Retry-After` of up to
five seconds. For longer waits it surfaces the error immediately. A failure
after streaming starts returns any reported partial usage. [SIWC errors and recovery](https://developers.openai.com/siwc/token-sharing-open-source/errors-and-recovery)

### Remaining work (deferred, out of scope here)

- Preserve the prefix across thinking changes on supported GPT-6+ via a
  `configuration_update` input item instead of changing top-level
  `reasoning.effort`; keep verbosity/text controls stable or absent.
- Adopt append-only tool evolution (`allowed_tools`/`defer_loading`-style)
  only if tool churn is proven to break the prefix; otherwise keep the
  stable full list.
- Keep trust boundaries: never move untrusted content between roles to
  chase prefix stability. Keep the single 400-cache-rejection retry
  (safe: 400 rejects before execution).

Live matched-session hit-rate measurement (`sum(cached_tokens) /
sum(input_tokens)`, cold vs repeated turns, latency retained) remains
deferred by requester; fixture tests plus `go test ./...` are the
acceptance basis for this issue.

## Responses coverage for issue #116

The default ChatGPT request uses `store:false`, sends the full history,
and uses implicit caching and function tools. Cache comparisons and
structured output are opt-in.

Shared core: `internal/llm/responses.go:buildResponsesBody` is used by both
the `chatgpt` and `opencode-go` Responses routes, and by the API-key
`openai` provider (#115). `chatgpt` prepends
durable instructions as the leading developer message and applies the 6.2+
top-level `instructions` dual-track; other routes pass `responsesInput`
directly. Cache-key policy (#81/Codex parity) is unchanged: only the official
endpoint may send `prompt_cache_key`.

### Phase 1 — Diagnostics (observability only)

- Request: `llm.Request.ComparisonResponseID` ->
  `prompt_cache_options.comparison_response_id`. Omit on the first turn; pass
  the previous completed response `id` (`llm.Response.ResponseID`,
  `Agent.LastResponseID`) on later turns. Testing a fix keeps the baseline id.
- Response: `prompt_cache_diagnostics` parsed from
  `response.completed:response.prompt_cache_diagnostics` into
  `llm.Response.CacheDiagnostics` (`type/reason/comparison_reusable_tokens/
  cache_missed_tokens`) and `Agent.LastDiagnostics`. Surfaced in the debug
  trace as `cache_diagnostics` (`internal/trace:CacheDiagnostics`). The active agent’s
  `/usage` shows the latest completed turn’s comparison status. With
  diagnostics enabled, the JSON trace records `request_status` as
  `no_baseline`, `requested`, or `retried_without_comparison`.
  The `type` and `reason` fields describe a returned provider report.
- Types: `cache_hit`, `cache_miss` (+`reason` + fix via
  `ResponsesDiagnosticsFix`), `comparison_response_not_found` (expired/missing
  record — pick another recent completed response from the same org),
  `unavailable` (model without support or inconclusive — use the response
  normally). Expired-id and old-model paths never fail the completion.
- Billing: diagnostics never changes matching, hit rate, or billing.
  `cache_hit` can still bill new tokens; 6.2+ can report `cache_hit` while
  billing top-level `instructions` uncached. Always measure reuse and billing
  with `usage.input_tokens_details.cached_tokens`, never with diagnostic
  counts. SIWC uses ChatGPT plan access. API-key prices do not establish
  plan charges.
- Retry: a 400 mentioning `prompt_cache_options`/`comparison_response`
  retries once without the comparison id (safe: 400 rejects before execution).
  A comparison-only rejection keeps the stable `prompt_cache_key` so
  accounting separation survives.
- Agent wiring (no config migration): `prepareNormalRequest` reuses
  `Agent.LastResponseID` as `comparison_response_id` only when
  `QCODE_RESPONSES_DIAGNOSTICS=1`. Default stays stateless +
  implicit-cache-only.

### Phase 2 — Stateful continuation

- [Sign in with ChatGPT over HTTP](https://developers.openai.com/siwc/token-sharing-open-source/preview-limitations#responses-api-requirements)
  requires `store:false` and full input history. qcode rejects storage and
  continuation options for this route before sending a request. OpenAI also
  documents connection-local continuation for WebSocket clients.
- On compatible `opencode-go` routes, callers can opt into storage and use
  either `PreviousResponseID` or `ConversationID`. Send only the new items
  when continuing. If the server rejects the ID, the caller can start a new
  request with the full history. qcode returns the error so a delta never
  gets sent as a standalone conversation.
- Automatic continuation in the agent remains open. With
  `previous_response_id`, prior input tokens still count toward billing.
  The 40–80% cache-utilization improvement OpenAI reported was from
  internal tests comparing Responses with Chat Completions. Measure any
  continuation benefit on qcode's workload. [OpenAI migration guide](https://developers.openai.com/api/docs/guides/migrate-to-responses)

### Phase 3 — Tools + structured output (opt-in)

- `ResponseFormat` -> `text.format` (`json_schema`/`json_object`/`text` +
  optional `verbosity` via `Verbosity`); `ToolChoice` -> `tool_choice`;
  `ParallelToolCalls` -> `parallel_tool_calls`.
- `BuiltinTools` passthrough for `web_search`/`file_search`/
  `code_interpreter`/`computer`/`image_generation`/`mcp` on compatible
  Responses routes. Sign in with ChatGPT HTTP forwards web search only,
  subject to model and account support. A user-configurable allowlist
  remains open.
- Keep tool definitions and ordering stable; prefer `tool_choice:none` or an
  allowlist over rewriting the list (`tools_changed` is the most common
  miss).

### Phase 4 — Reasoning / lifecycle + stream robustness

- `ReasoningSummary` overrides the summary detail (`auto`/`concise`/
  `detailed`) while keeping the `thinkingFields` effort; empty preserves the
  `auto`-when-enabled default. `MaxOutputTokens`, `ServiceTier`, `Metadata`,
  `Background`, `Truncation`, and `Include` (e.g.
  `reasoning.encrypted_content`) are available on compatible routes.
  Sign in with ChatGPT HTTP omits `Background`, `MaxOutputTokens`,
  `Metadata`, and `Truncation`.
- Stream: refusal text can come from a delta, `response.refusal.done`,
  or the final output. A stream that ends before a terminal response
  returns an error with the partial output. Terminal events also
  capture the response ID, usage, and diagnostics when present.
  `output_item.done` and `function_call_arguments.done` can fill gaps
  in the streamed tool call.
- Explicit cache controls (`ttl`/`retention`/explicit breakpoints) remain
  unsent. The SIWC preview explicitly excludes `prompt_cache_retention`.
- Truncation/failure semantics: `incomplete` (for example
  `max_output_tokens`, `content_filter`) and `failed` abort the turn with
  a typed `ResponsesIncompleteError`/`ResponsesFailedError`, but the
  partial content, usage, response id, and diagnostics are preserved for
  accounting and surfaced to the caller.

Built-in tools stay Request-layer opt-in (`Request.BuiltinTools` with
provider-side known-type allowlist); the agent Toolset does not auto-map MCP
tools to Responses built-ins — that allowlist lives in a future config change.

Fixtures cover cache diagnostics, cache accounting, and stream handling.
Live GPT-5.6+ diagnostics and a multi-turn tool chain using server-side
continuation are still unverified.

## ChatGPT SIWC quota & prefix-stability investigation (2026-11-23)

This section records findings from investigating why `qcode`'s `chatgpt` (SIWC)
provider can experience lower prompt-cache hit rates and faster token-quota
burn than the official Codex app, along with the fixes landed and the tool-list
stability audit. For the subsequent comparative study against
`open-webui-chatgpt-siwc`, live SIWC quirks, and the WebSocket delta-continuation
fix (PR #189), see [ChatGPT SIWC caching study](history/chatgpt-siwc-caching.md).

### Structural gaps vs. Codex app (and WebSocket continuation)

- **Transport and backend:** On the official SIWC endpoint (`https://api.openai.com/v1`),
  `qcode` now defaults to a persistent authenticated Responses WebSocket
  (`wss://api.openai.com/v1/responses`, one connection per agent provider instance)
  with connection-local `previous_response_id` delta continuation (`store: false`),
  automatically falling back to HTTP/SSE when the socket cannot connect, hits a
  cooldown/lock timeout, or drops before the first event. Configure `[chatgpt]
  transport = "http"` (or `QCODE_CHATGPT_TRANSPORT=http`) to force HTTP/SSE only.
  Custom/legacy `base_url` overrides stay on HTTP/SSE.
- **Strict-extension continuation:** Each turn sends only the newly appended items
  plus `previous_response_id` (stripping already-upstream response outputs) when the
  request strictly extends the lane's prior turn on the same connection generation
  (matching model, tools, top-level config, prefix hashes, idle TTL, and no top-level
  `instructions`). Any mismatch, reconnect, or `previous_response_not_found` safely
  falls back to a full-context frame.
- **Prefix and reasoning overhead:** On full-context frames and HTTP fallback turns,
  avoidable prefix mutations (`tools_changed`, moving per-turn instructions) or
  missing reasoning replay still directly increase uncached input and output reasoning
  tokens.

### Fixes landed

1. **Encrypted reasoning continuity on stateless Responses calls**
   (`internal/llm/chatgpt.go`, `internal/llm/responses.go`)
   - Eligible stateless `chatgpt` and `openai` Responses requests automatically
     include `"reasoning.encrypted_content"` in `include` when the model
     supports reasoning and `thinking != "none"` (and for `openai`, when
     `!StoreResponses && PreviousResponseID == "" && ConversationID == ""`).
   - Replaying opaque reasoning items across tool continuations avoids forcing
     the model to re-derive reasoning from scratch.
   - **Trade-off:** Requests, responses, and persisted histories are larger and
     may reach context compaction earlier.
2. **Strip opaque reasoning on backend or endpoint switches**
   (`internal/agent/backend.go`)
   - `SwitchBackend` preserves conversation history, so switching credentials
     or providers with replayed encrypted reasoning items can trigger
     `invalid_encrypted_content`.
   - When the provider name or endpoint changes, `stripOpaqueHistoryReplay`
     clears `ReasoningDetails` and `ToolCalls[j].ThoughtSignature` while
     preserving assistant text, visible `Thinking`, and tool-call/result pairs.
3. **Omit redundant interactive question-budget notice**
   (`internal/agent/prepared_request.go`)
   - `questionBudgetNotice()` previously injected
     `"Interactive questions remaining for this request: 3."` on every turn in
     interactive mode, even though `InteractiveModeSuffix` in the durable
     system prompt already states the 3-question limit.
   - It now emits the notice only when `questionsAsked > 0`, eliminating
     unnecessary request-only instructions / moving trailing developer messages
     on ordinary tool turns.
4. **Omit empty work-history `TaskContext` payload**
   (`internal/agent/work_history.go`)
   - `managedToolset.TaskContext` now returns `""` when no prior agent work
     matches, instead of injecting `AgentHistoryReference` plus an empty
     `{"matches":[],"related_agents":0}` payload on every main prompt.
   - Matching work-history results still appear, and `search_agent_work`
     remains available.
5. **Keep `ask_questions` in `tools` for the full request**
   (`internal/agent/mode.go`)
   - Previously, `Agent.enabledSchemas()` dropped `ask_questions` once
     `questionsAsked == 3`, mutating `tools` mid-run and causing a
     `tools_changed` cache miss.
   - `ask_questions` now stays in the tool array for the entire request; the
     handler (`askQuestions`) still enforces the 3-question limit and returns
     an error on a 4th call without prompting the user.
6. **Thread-safe `cacheSessionID` and distinct child cache keys**
   (`internal/agent/cache_session.go`, `internal/agent/persistence.go`)
   - Access to `Agent.cacheSessionID` is synchronized under `stateMu`.
   - Child agents intentionally keep their own distinct `cacheSessionID` rather
     than cloning the parent's, because child agents may run on different
     providers or models.

### Tool-array stability audit

Every site that assembles or mutates the `tools` array was audited for dynamic
changes that could trigger `tools_changed` cache misses:

- **Deterministic and static across turns:**
  - Core registry (`internal/tools/tools.go`): fixed registration slice
    (`r.schemas`), filtered only by `r.disabled`.
  - Manager tools (`internal/agent/manager_tools.go`): static `managerSchemas()`
    appended in fixed order for `main`.
  - Todo and mode tools (`internal/agent/mode.go`, `internal/agent/todo.go`):
    static per execution mode (`act` / `plan` / `skillplan`).
  - MCP tool ordering (`internal/mcpclient/client.go`): `Manager.Schemas()`
    sorts by tool name, avoiding Go map-iteration nondeterminism.
  - Wire serialization (`internal/llm/responses.go`): preserves tool slice
    order and serializes parameter maps deterministically via `encoding/json`.
- **Remaining causes of mid-session `tools` changes:**
  - **MCP `notifications/tools/list_changed`** (`internal/mcpclient/client.go`):
    if a connected MCP server pushes a tool-list change notification,
    `Manager.refresh()` immediately replaces that server's entries in
    `m.entries`, changing `tools` on the next turn.
  - **Explicit user actions (expected):** `/tool` enable/disable, `/plan`,
    `/skillplan`, `/interactive`, and one-time tool restriction when spawning
    an autoreview reviewer (`internal/tui/autoreview.go`).
