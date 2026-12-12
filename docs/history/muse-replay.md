# HTTP 400 on Responses input after a model switch

The provider rejected `input[2]` with “did not match any supported type” after a conversation started on Muse Ember and continued on Muse Spark. The failure involved both model discovery and saved history. The fix landed in `45be01f`.

## Why a fresh prompt worked

The old OpenCode Go route table recognized Spark as a Responses model. Ember was new, so qcode used the Chat Completions fallback. Both models advertised Responses in the provider catalog. The first turn succeeded because the gateway could serve Ember through Chat Completions.

The saved assistant message contained text, a normalized tool call, and a Chat Completions reasoning detail of type `reasoning.encrypted`. Its `format` field said `openai-responses-v1`. That string described the reasoning payload. The surrounding object still used the Chat Completions schema.

When preparing Spark's request, the Responses encoder treated the reasoning array as a complete assistant turn. It inserted the incompatible object at the third input position and skipped the normalized assistant text and tool call. The tool result survived, leaving it without a matching call. Fixing discovery alone would still leave older sessions vulnerable.

## How to check a recurrence

1. Compare the exact model IDs and the protocols used when saving and replaying the turn. An instance name can stay the same across a protocol change.
2. Inspect the serialized `input` array locally. The error index is zero-based and refers to encoded items. One saved assistant message can produce several items.
3. Check the item type and call IDs. In this fixture the repaired sequence is an assistant message with `output_text`, a `function_call`, and a `function_call_output` with the same `call_id`. A tool-only turn can omit the assistant text.
4. Check both tagged and older untagged messages. Preserve valid native Responses output. When opaque details are incompatible, reconstruct the turn from normalized fields.

Run the [replay fixtures](../../internal/llm/responses_test.go) and [discovery fixture](../../internal/llm/opencode_go_test.go) offline from the repository root.

```sh
go test ./internal/llm -run 'Test(ResponsesInputReconstructsChatToolHistory|ResponsesInputReplaysOutputAndToolResult|OpenCodeGoDiscoversCompletionProtocol)$'
```

The original saved session was replayed locally against a captured public catalog. That check verified the outgoing request structure. The regression fixtures use synthetic content and require no account credentials. See [provider maintenance](../extending-providers.md#preserve-history-across-protocols).
