# Follow a request through qcode

A user prompt can take several model turns. For example, an agent might ask the model what to inspect, run a directory listing, and send the result back before it can answer. The second request exercises history encoding and tool pairing in addition to everything the first request needed.

## From startup to the first turn

1. The [CLI](../cmd/qcode/main.go) parses launch options and loads configuration. The [provider builder](../cmd/qcode/providers.go) resolves a named instance, credentials, endpoint, and any cached model metadata. A profile called `lab` can use the `openai` adapter and a custom gateway. Non-fatal startup warnings collected during configuration, skill loading, MCP setup, and provider preparation are buffered by [startupWarningSink](../cmd/qcode/startup_warnings.go) for the terminal to render below the header logo (and flushed to stderr if startup exits before entering the UI), instead of printing to stderr where the first redraw would cover them; one-shot runs still print them to stderr.
2. The [agent manager](../internal/agent/manager.go) coordinates agents and their work. In the terminal, [command dispatch](../internal/tui/command_dispatch.go) handles commands such as `/model` locally. Ordinary prompts reach [runWithInput](../internal/agent/run.go).
3. For a normal turn, [prepareNormalRequest](../internal/agent/prepared_request.go) combines conversation history, enabled tools, and current guidance. The agent uses the prepared request for context estimates. A rendered transcript alone cannot reproduce every field the model received.
4. [modelTurn](../internal/agent/run.go) sends an [llm.Request](../internal/llm/types.go) through the selected provider. The adapter selects a protocol, encodes the request, and parses the response stream. [Stream output](../internal/agent/stream_output.go) handles display while the agent collects the completed message and usage.

## What crosses a turn boundary

The agent stores assistant text, tool calls, and results using shared message types. Each tool result points back to a call ID. A provider can also return opaque reasoning data needed on the next turn. The destination adapter decides whether it can replay those bytes. This matters when the provider instance stays the same but the selected model changes protocol. See [the Muse failure](history/muse-replay.md).

[runTurns](../internal/agent/run.go) handles follow-up turns, steering, and mode-specific decisions. In plan mode, an assistant asking a question in prose and a structured questionnaire take different paths. Inspect the parsed message before changing the terminal renderer.

When one response requests two or more independent local reads (`read`, `list`, `search`, `view_image`), [executeReadBatch in read_batch.go](../internal/agent/read_batch.go) can run up to four concurrently by default (configured with `/parallel`) after per-action authorization, staging results until the whole batch commits in request order or is discarded for a pending steer; see the [trust model](trust-model.md#local-read-batches).

A response containing only `write` and `edit` calls can use the same local-batch scheduler ([local_batch.go](../internal/agent/local_batch.go), up to the `/parallel` limit, default four). The [write coordinator](../internal/agent/write_batch.go) holds the manager’s workspace lock through target checks, execution, and change tracking. See [local write batches](trust-model.md#local-write-batches).

Approving implementation goes through `StartPlanImplementation` in [manager.go](../internal/agent/manager.go), which resets the agent for plan execution (`resetForPlanExecution` in [agent.go](../internal/agent/agent.go)) before submitting the plan as the only implementation context.

## What survives a restart

[Agent persistence](../internal/agent/persistence.go) publishes checkpoints with conversation state, model settings, and tool state. The [session store](../internal/session/store.go) handles saved sessions. The [terminal restore path](../internal/tui/persistence.go) stages a replacement session. During restore the agent uses the current system prompt and marks imported conversation content with its provenance.

When a problem appears only after resume, compare the saved message, the restored message, and the outgoing protocol items in that order. For a problem that also occurs in a fresh session, start with [provider selection and encoding](extending-providers.md) or the [symptom map](code-map.md).
