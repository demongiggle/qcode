# Context usage

The metrics bar shows `CTX ▰▰▰▰▰▰▰▰▰▱ ~93%` (percentage only when narrow), using the latest completion's input and output token counts (not cumulative billed usage). OpenAI and OpenCode Go request streamed usage; Ollama uses `prompt_eval_count` and `eval_count`. Cached input remains part of the context. The value refreshes after each run and after `/new`, `/model`, `/skill`, or `/tool`. Starting implementation also refreshes it: execution discards prior conversation history, so accounting restarts from the system prompt plus the submitted plan (cumulative `/usage` totals are kept). The used count is saved in each session checkpoint and restored with the session, so the meter is correct after a resume without waiting for the next provider turn; older checkpoints without a saved used count reconstruct it from the saved usage plus trailing-message estimates, or from the remaining percentage and the saved context window. See the styled **Context** section of `/usage` in [Session token usage](token-usage.md#detailed-view-usage).

## Window limits

qcode uses the selected model’s context limit from the provider catalog when available. Official OpenAI, OpenCode Go, and Gemini endpoints can also use [cached Models.dev metadata](providers.md). ChatGPT can supply a window through the account catalog. Bundled limits provide a fallback for known models. ChatGPT Codex slugs also fall back to the matching base-model window (or a conservative Codex estimate) so new slugs do not show `CTX unknown`. Ollama prefers the loaded model's allocated window from [`/api/ps`](https://docs.ollama.com/api/ps) and falls back to the native maximum from `/api/show` (`model_info.*.context_length`) and then `/api/tags` (`details.context_length`) when the model is not loaded, so `CTX` keeps a capacity instead of going unknown before the first completion. Unknown limits show `CTX unknown`.

For custom endpoints or unlisted models in terminal sessions, supply
`--context-window 32768` or `context_window = 32768` in `config.toml`. The flag
takes precedence. This sets qcode's capacity for context accounting and
automatic compaction; it does not change provider limits. Switching models
clears the override. One-shot runs use provider-discovered capacity.

Demo mode reports a fake 8192-token window for its scripted model and estimates
token use from the serialized conversation. It shows an estimated percentage
even though the mocked provider does not report token usage.

## Estimates

A `~` prefix marks an estimate when usage is unavailable, the session is new, or messages/tool definitions changed since the last measured response. Estimates use serialized text size and may be inaccurate for images and model-specific tokenization. Percentages are clamped to 0–100%. The display does not reserve room for the next response; the agent separately uses context accounting to trigger [automatic compaction](configuration.md#conversation-compaction), enabled at 80% use by default when capacity is known. `/compact` remains available manually.

## References

Usage parsing follows the [OpenAI Chat API](https://developers.openai.com/api/reference/resources/chat) and [Ollama usage fields](https://docs.ollama.com/api/usage).
