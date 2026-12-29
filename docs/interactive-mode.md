# Interactive questions

Interactive questions let qcode pause normal work to ask one focused question
when resolving an ambiguity would otherwise require several broad searches or
reads. The agent should inspect facts that are cheap to find directly.

Interactive questions are off by default. Use `/interactive on` for the active
agent, `/interactive off` to disable them, or `/interactive` to show the current
setting. In normal terminal sessions, `/interactive on|off` also saves the
startup default to your user config from any agent tab. On Linux this is
`~/.local/etc/qcode/config.toml`. Demo mode keeps changes session-only. You can
also enable questions for new terminal sessions directly in `config.toml`:

```toml
interactive = true
```

The active tab shows `[INTERACTIVE]` in the composer border, or `[INT]`
when space is tight. Plan and Skill Plan modes show their own mode labels and
retain their existing question behavior. Newly inherited agents copy their
parent's setting; `/new` keeps the toggle, and saved sessions restore it.

The agent may ask one question at a time, up to three distinct questions per
submitted prompt. qcode requests 2–6 suggestions and allows a custom answer.
If suggestions are missing, qcode asks the model to retry up to twice before
showing a free-text prompt. Only answered questions count toward the limit.
Your answer becomes user context in that agent's conversation.

The question replaces the composer in a temporary panel. Use Up/Down or a
number to select an option, then press Enter. Choose Other to type a custom
answer. Free-text questions open directly for editing. PgUp/PgDn scroll the
panel while the conversation remains visible. Question text and answer
summaries stay out of the transcript. Plan and Skill Plan rounds can contain
several questions. Use `/back`, `/next`, `/1`.. `/8`, or Alt+Left/Alt+Right
to revisit them before confirming the round with Enter.

If a question arrives while you are typing, qcode saves your unfinished prompt
and restores it after the answer. Questions for other tabs wait there; switching
away from a displayed question suspends it so other tabs remain usable. Esc
defers the question and opens the composer; Esc in the composer returns to it.
From the composer, Enter can steer the busy task, withdrawing unanswered
questions and approvals before replanning. Ctrl+C cancels the request. The browser remote can also
answer a pending question.

One-shot prompts, piped input, non-TTY runs, and `--json-events` never wait for
answers. The question tool is unavailable in those runs, and the model proceeds
using the context and tools it has.
