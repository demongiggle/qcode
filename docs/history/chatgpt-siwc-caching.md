# ChatGPT SIWC prompt caching study and WebSocket continuation

Investigation record comparing `qcode`'s ChatGPT (Sign in with ChatGPT / SIWC) provider against [`lutzkind/open-webui-chatgpt-siwc`](https://github.com/lutzkind/open-webui-chatgpt-siwc), documenting live SIWC caching constraints and the WebSocket delta-continuation fix landed in PR #189.

## Symptom

On ChatGPT subscription (SIWC) sessions over HTTP (`POST https://api.openai.com/v1/responses`), multi-turn agent loops can report zero or unexpectedly low `usage.input_tokens_details.cached_tokens` and burn subscription quota faster than Codex, even when `qcode` already preserves byte-identical durable prefixes, stable tool arrays, append-only context updates, and encrypted reasoning replay.

## Trigger

Any multi-turn ChatGPT SIWC conversation or client-side tool loop (`model -> tool -> model`) sent as independent stateless HTTP/SSE requests (`store: false`, full `input` resent on every turn).

## Evidence and comparison (`open-webui-chatgpt-siwc` vs `qcode`)

Reviewing `lutzkind/open-webui-chatgpt-siwc` (`app/caching.py`, `app/continuation.py`, `app/ws_transport.py`, `app/main.py`, `app/telemetry.py`, `README.md`) alongside `qcode` ([chatgpt.go](../../internal/llm/chatgpt.go), [chatgpt_cache.go](../../internal/llm/chatgpt_cache.go), [responses.go](../../internal/llm/responses.go), [chatgpt_context.go](../../internal/agent/chatgpt_context.go), [cache_session.go](../../internal/agent/cache_session.go)) surfaced both a structural transport gap and several hard SIWC production quirks.

### Live SIWC quirks established by `open-webui-chatgpt-siwc` (2026-10-18)

1. **HTTP vs WebSocket continuation & `cached_tokens` reporting:**
   - SIWC over HTTP requires `store: false` and rejects `previous_response_id`; in live SIWC testing, HTTP turns did not report retained-prefix `cached_tokens`.
   - SIWC **accepts** a persistent authenticated Responses WebSocket (`wss://api.openai.com/v1/responses`) with connection-local `previous_response_id` continuation while keeping `store: false`. On continuations, retransmitted bytes drop to only the newly appended items and SIWC **reports the retained prefix in `usage.input_tokens_details.cached_tokens`**.
2. **Explicit cache breakpoints and `prompt_cache_options` are rejected on SIWC:**
   - Direct production SIWC requests reject both `prompt_cache_breakpoint: {"mode": "explicit"}` (on developer messages and tool outputs) and request-level `prompt_cache_options` with HTTP 400 `invalid_parameter`.
   - `prompt_cache_retention` is also excluded on SIWC.
3. **No WebSocket stream multiplexing (`stream_id` unsupported):**
   - SIWC rejects `stream_id` with `invalid_request_error` ("Unsupported parameter: stream_id").
   - A single WebSocket connection therefore carries one active request at a time; concurrent callers must serialize or fall back to HTTP/SSE.
4. **WebSocket-only transport events and sparse `response.completed` output:**
   - SIWC WebSockets emit internal events (`codex.response.metadata`, `response.metadata`, `responsesapi.websocket_timing`) that must not be treated as user-facing Responses stream events.
   - SIWC can emit completed items on `response.output_item.done` while leaving `response.completed.response.output` empty.
5. **60-minute server socket lifetime:**
   - OpenAI closes Responses WebSockets at 60 minutes; clients should rotate connections proactively (for example at 55 minutes) and resume with a full-context frame on the new connection.
6. **`prompt_cache_key` routing behavior by model generation:**
   - On GPT-5.6 and later, OpenAI handles cache routing automatically and keys only separate cache accounting (omitting the key allows cross-session prefix reuse). Pre-GPT-5.6 models benefit from a stable key.

### Side-by-side mechanism comparison (prior to PR #189)

| Area | `open-webui-chatgpt-siwc` | `qcode` (pre-PR #189) |
| --- | --- | --- |
| **Transport** | HTTP/SSE (default) + optional persistent WebSocket (`wss://api.openai.com/v1/responses`) with `previous_response_id` delta continuation. | HTTP/SSE only (`store: false`, full resend every turn); `previous_response_id` rejected locally. |
| **`prompt_cache_key` gating** | Manual boolean (`CACHE_ROUTING_KEY=false`), no model-version check. | Automatic: official endpoint + pre-GPT-5.6 only; omitted on GPT-5.6+. |
| **`prompt_cache_key` derivation** | Content-derived 32-char SHA-256 of `(model, first user item)`. | Identity-derived 64-char SHA-256 of `(UUIDv4 CacheSessionID, provider, model, purpose)` separating `chat`/`compact`/`learn` (never hashes prompt content). |
| **Explicit breakpoints** | Implemented behind `CACHE_BREAKPOINTS=false`; off because SIWC rejects with HTTP 400. | Never sent (implicit caching only, Codex parity). |
| **`prompt_cache_options`** | Never sent (`prompt_cache_retention` stripped); no 400 retry. | Opt-in `ttl` / `comparison_response_id` with single automatic 400 strip-and-retry. |
| **Prefix stability** | Proxy-level only (`system` -> `developer`, relies on Open WebUI). | Agent-level: leading durable `developer` prompt, append-only `developer` context deltas, GPT-6.2+ uncached top-level `instructions`, GPT-6+ inline `configuration_update` for thinking changes, automatic `reasoning.encrypted_content` replay. |
| **Diagnostics / telemetry** | Local content-free JSON telemetry with rolling 32-request item-hash prefix diffs (`common_items`, `first_diff`, `wire_reduction`). | Presence-aware `llm.Usage` (`*int` distinguishing unreported vs `0`, TTL bucket summing), `/usage` rolling share, opt-in `QCODE_RESPONSES_DIAGNOSTICS=1`. |

## Cause

`qcode` already handled HTTP-side prefix stability better than a stateless proxy, but it lacked the **persistent WebSocket transport and connection-local `previous_response_id` delta continuation** that SIWC requires to retain state across tool-loop turns and report `cached_tokens`.

## Fix (PR #189)

1. **Shared Responses event parser** ([responses.go](../../internal/llm/responses.go)):
   - Extracted `responsesEventParser` from `parseResponsesStream` so SSE `data:` lines and WebSocket text frames drive the exact same event state machine.
   - Added `response.output_item.done` capture as a fallback when `response.completed.response.output` is empty.
2. **ChatGPT WebSocket transport and delta planner** ([chatgpt_ws.go](../../internal/llm/chatgpt_ws.go), [chatgpt.go](../../internal/llm/chatgpt.go)):
   - Enabled by default on the official SIWC endpoint (`https://api.openai.com/v1`) when no custom `HTTP` client is injected (`[chatgpt] transport = "websocket" | "http"` or `QCODE_CHATGPT_TRANSPORT`). Custom and legacy endpoints remain on HTTP/SSE.
   - Keeps one persistent socket per `chatGPTProvider` (which is already one per `Agent`), rotating at 55 minutes and on OAuth access-token change, with `64 MiB` read limit (`coder/websocket` defaults to `32 KiB`).
   - Plans connection-local delta continuations only when the incoming full `input` is a proven strict prefix extension of the lane's previous request (matching connection generation, idle TTL, model, tools, top-level config, prefix item hashes, and no top-level `instructions`).
   - Strips replayed assistant output items (`reasoning`, `function_call`, `message`) from the delta before sending `type: "response.create"` + `previous_response_id` + `store: false`.
   - Falls back cleanly to full-context frames on mismatch, reconnect, `previous_response_not_found`, or `websocket_connection_limit_reached`, and falls back to HTTP/SSE on dial failure (30s cooldown), lock-busy timeout, or pre-first-event drop.
3. **Socket cleanup via `io.Closer`** ([agent.go](../../internal/agent/agent.go), [backend.go](../../internal/agent/backend.go), [manager.go](../../internal/agent/manager.go)):
   - `chatGPTProvider` implements `io.Closer`; `Agent.releaseContext`, `SwitchBackend` (for the replaced provider), and `AgentManager.Shutdown` close closable providers so idle WebSockets are never leaked.

## Invariants future changes must preserve

- **Never fall back or retry mid-stream:** once the first non-internal Responses event arrives on a WebSocket turn, disconnects/errors must return the partial response and error, mark the lane unusable, and close the socket.
- **Close the socket on `ctx` cancellation:** canceling a streaming turn leaves unread server frames on the wire; always close the socket and invalidate the lane so the next turn starts cleanly.
- **Role-check `message` output stripping:** output signature matching must verify `role` (for example `"assistant"`), so a user replying with the same text as the previous assistant message is never stripped from the delta.
- **Isolate auxiliary lanes:** `PromptCacheKey` separates `chat`, `compact`, and `learn` lanes so auxiliary requests never overwrite the main chat lane's `response_id`, and a busy single-lane lock falls back to HTTP/SSE.
- **Exclude `comparison_response_id` from the continuation config hash:** `QCODE_RESPONSES_DIAGNOSTICS=1` rotates `comparison_response_id` on every turn and must not invalidate delta continuation.
- **Keep `SetReadLimit` well above 32 KiB:** encrypted reasoning and large tool outputs routinely exceed `coder/websocket`'s 32 KiB default.
- **Keep injected-`HTTP` tests offline by default:** when `llm.Config.HTTP != nil` and `ChatGPTTransport == ""`, keep the provider on HTTP so mock-HTTP unit tests never dial the network.
- **Do not enable `prompt_cache_breakpoint` on SIWC without live verification:** SIWC rejects it with HTTP 400 `invalid_parameter`.

## Verification

```sh
go test -race ./internal/llm -run 'TestChatGPT(WS|TransportSelectionDefaults|Cache)'
go test -race ./internal/agent -run 'TestManagerClosesClosableProvidersOnCloseSwitchAndShutdown'
go test -race ./internal/config -run 'TestLoadMergesAndValidatesChatGPTTransport'
go test -race ./cmd/qcode -run 'TestProviderBuilderChatGPTTransportWiring'
```

Regression fixtures:
- [chatgpt_ws_test.go](../../internal/llm/chatgpt_ws_test.go) — multi-turn tool loop continuation, role-safe output stripping, empty `response.completed.output` recovery, fallback reasons, `configuration_update` continuation, `previous_response_not_found`, `websocket_connection_limit_reached`, HTTP fallback & cooldown, mid-stream abort, 401 OAuth refresh, 400 cache-field fallback, separate lanes + busy lock fallback, and context cancellation.
- [provider_close_test.go](../../internal/agent/provider_close_test.go) — `Close`, `SwitchBackend`, and `Shutdown` cleanup.
- [config_test.go](../../internal/config/config_test.go) and [providers_test.go](../../cmd/qcode/providers_test.go) — `[chatgpt] transport` and `QCODE_CHATGPT_TRANSPORT` wiring.

See also the living [prompt caching guide](../prompt-caching.md) and [provider maintenance guide](../extending-providers.md).
