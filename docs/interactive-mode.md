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

The agent may ask one question at a time, with suggested choices or a custom
answer. It can ask at most three distinct questions per submitted prompt. A
question with choices prompts `Choose an option or type your own answer.`; an
open-ended question with no choices prompts `Type your answer.` Your answer
becomes user context in that agent's conversation. It is not saved to global
learning automatically; `/learn` retains its review and approval flow.

While answering, the question is shown in the output and the view follows to it.
Use PgUp/PgDn to review earlier output while answering. Your answer stays in the
input field while scrolling. After answering, cancelling, or deferring, the
previous history position is restored. Plan and Skill Plan questionnaires can
contain several questions; they keep a sticky progress area above the transcript
and let you move back and forth with `/back`, `/next`, `/1`..`/8`, or Alt+Left/
Alt+Right before confirming `[Y/n]` on the final review step to submit the round.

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
