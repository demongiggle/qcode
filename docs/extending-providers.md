# Add or maintain a provider

**Start with a model ID qcode has never seen.** Capture a minimal catalog entry and a synthetic completion from the target endpoint. Check which protocol the endpoint advertises, how it represents tool calls, and what it expects on the next turn. A successful first prompt can hide a broken continuation. The [Muse incident](history/muse-replay.md) shows how this happened.

For setup and current behavior, see [Providers](providers.md). For the surrounding agent loop, see [Follow a request](architecture.md).

## Decide what needs to change

| Situation | Where to work |
| --- | --- |
| Another endpoint uses an existing adapter | Configure a [named instance](configuration.md#provider-connection-profiles). Test the same model ID on both endpoints. |
| A new model advertises an existing protocol | Exercise discovery with its catalog entry. Fix missing catalog fields or normalization in [model_routes.go](../internal/llm/model_routes.go) if needed. |
| An existing gateway adds a new protocol | Add the request encoder, stream parser, and replay rules in [internal/llm](../internal/llm/). Connect them to discovery and dispatch together. |
| A service needs distinct authentication, setup, or session behavior | Add a built-in provider and integrate it with configuration, setup, and the CLI. |

## Connect a built-in provider

1. Implement `llm.Provider` and a `func(Config) (Provider, error)` factory. Use the configured HTTP client and TLS settings, pass the caller's context to requests, close response bodies, and honor cancellation during streaming. See [interfaces and registration](../internal/llm/types.go).
2. Register the built-in with `registerProvider(ProviderDescriptor{...}, factory)` in `init`. Set its kind, display name, endpoint, auth policy, and setup order. Zero setup order hides it from setup. The public `Register` helper supplies only a factory. Compare [OpenCode Go](../internal/llm/opencode_go.go) with [Ollama Cloud](../internal/llm/ollama_cloud.go).
3. Review [ResolveConnection](../internal/llm/descriptor.go) before sending credentials. `OfficialEndpoint` affects both key requirements and Models.dev loading. The OAuth branch currently uses ChatGPT credentials. Validate any new auth flow in offline checks and during provider preparation. Keep the configured endpoint as the destination for credentials even when catalog entries contain URLs.
4. Add the kind to [validProvider](../internal/config/provider_config.go). Check environment keys, [named instance validation](../internal/config/instances.go), [config check diagnostics](../internal/config/check.go), [setup](../cmd/qcode/setup.go), CLI help, [example configuration](../config.toml.example), and the [user guide](providers.md). Test a named instance as well as the built-in name.
5. Implement supported optional interfaces. `ModelLister` feeds the picker, `ThinkingProvider` supplies selectable settings, `ModelMetadataProvider` can enrich a selected model, `ContextWindowProvider` supplies capacity, and `ModelValidator` can reject known incompatibilities early.

## Choose a protocol automatically

Keep three identities distinct. A profile named `lab` can have kind `openai` and use Chat Completions for one model and Responses for another.

| Value | Use |
| --- | --- |
| `provider.Name()` | Identify the configured instance in settings and saved sessions. |
| `llm.Kind(provider)` | Select provider-specific behavior such as authentication and request preparation. |
| `llm.ModelRouteFor(provider, model)` | Inspect the last known route on an instance that exposes it. This lookup performs no network I/O. |

For gateways, resolve the exact ID against the configured endpoint. Honor a supported recommendation when consistent with the advertised protocols. Choose a supported alternative deterministically when several exist. An ID-only listing establishes availability but gives no protocol evidence. Preserve a documented default for that case. Avoid adding new model names to the legacy OpenCode Go fallback table.

The [shared resolver](../internal/llm/model_routes.go) serves OpenCode Go and custom OpenAI and Gemini endpoints. [Complete](../internal/llm/openai.go) handles direct prompts that bypass the picker. Keep discovery per instance, publish complete snapshots, and preserve a usable previous snapshot through temporary outages. Test refresh, concurrent readers, cancellation, and an unreachable catalog. A single-protocol provider such as Ollama can use its native request path for new model IDs.

A retry can duplicate work. The custom OpenAI fallback only switches to Chat Completions after a missing Responses endpoint with no explicit route or stored continuation. Preserve model errors, authentication errors, rate limits, and interrupted streams. Check [cache benchmark labels](../cmd/qcode-cachebench/record.go) when adding a route.

## Discover thinking and context limits

Protocol, reasoning controls, and context capacity are separate pieces of evidence. A model that supports reasoning may expose no adjustable effort. Use the selected protocol's encoder for the advertised choices. Keep absent values distinct from explicit zero or false. Omit unsupported sampling fields and leave defaults to the provider when the user has made no selection.

- **Live endpoint data** belongs to the provider instance. Check [thinking encoders](../internal/llm/thinking.go) and [context discovery](../internal/llm/context.go). Test a direct prompt with an explicit thinking level because [startup validation](../cmd/qcode/providers.go) can run before the first completion.
- **Models.dev** supplies cached thinking choices and context limits for official OpenAI, Gemini, and OpenCode Go endpoints. `qcode --provider opencode-go --update-model-meta` forces a refresh and exits. It does not refresh the live routing table. Listing models refreshes that table. See [cache parsing and replacement](../internal/llm/model_meta.go).
- **Adding a metadata source** requires checking the provider ID mapping, cache validation, supported kinds, and the [CLI refresh branch](../cmd/qcode/main.go). Keep older valid caches readable. Verify a failed refresh preserves the last good snapshot. ChatGPT uses account metadata. Ollama and Ollama Cloud query their own APIs.

## Preserve history across protocols

Normalize text, images, tools, and usage into shared types. Preserve tool IDs and arguments across streamed deltas and final snapshots. Match each result to its call. Keep displayable thinking in `Message.Thinking`. Store opaque replay data in `ReasoningDetails` with its originating `ReplayProtocol`.

Check the destination's expected item types before replaying older untagged sessions. Reconstruct incompatible turns from normalized text and tool calls. Preserve native encrypted items when required by a compatible continuation. Trace [Responses encoding](../internal/llm/responses.go), [backend switches](../internal/agent/backend.go), and [checkpoint restoration](../internal/agent/persistence.go). Verify that request-only guidance survives an alternate protocol.

For usage, preserve the difference between an absent count and a reported zero. Report unavailable usage as nil. Document any changes to cache or token semantics in the [protocol reference](prompt-caching.md).

## Verify the change

Use synthetic HTTP fixtures with an unfamiliar model ID. Assert the actual path, auth headers, body, and parsed stream. Exercise a tool call followed by its result, a switch to another protocol, and a restored session. Check that unsupported models are filtered only with evidence and that no credential or private conversation appears in fixtures.

Start with [routing tests](../internal/llm/model_routes_test.go), [metadata tests](../internal/llm/model_meta_test.go), [provider conformance](../internal/llm/provider_conformance_test.go), and [CLI instance tests](../cmd/qcode/providers_test.go). Run from the repository root.

```sh
go test ./internal/llm ./internal/config ./internal/agent ./internal/tui ./cmd/qcode ./cmd/qcode-cachebench
```

When a change fixes a hard-to-reproduce failure, add the symptom and regression test to the [code map](code-map.md) and record the investigation in [history](history/README.md).
