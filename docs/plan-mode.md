# Plan mode

Plan mode lets an agent investigate a task without changing the workspace. It
is persistent for the active agent and is restored with the saved session.

Use `/plan` while the agent is idle to enter it and start a fresh planning
handoff. The agent can inspect files,
search text, view images, load skills, and use explicitly enabled web-reading
tools. Mutation tools, shell execution, directory grants, and sub-agent
orchestration are unavailable and are rejected at the tool boundary.

When the investigation is complete, qcode iterates with you until the spec is
clear enough to implement without major guesses, then asks the model to
submit a complete, self-contained plan containing a summary, ordered
implementation steps, and validation checks. That submitted plan becomes the
latest executable plan. Earlier revisions stay visible in the conversation,
but only the latest revision is used for the handoff—and because execution
clears prior conversation history, the submitted plan captures all necessary
context, decisions, file paths, and assumptions on its own. The model should
not submit the plan while material decisions remain unresolved;
`open_questions` lists only items you explicitly deferred or could not answer.

Commands:

- `/plan` enters Plan mode and shows the `[PLAN]` badge in the composer border (hideable via `/statusline hide mode`).
- `/plan add offline search` enters Plan mode and immediately sends
  `add offline search` as your request. All text after `/plan` is request
  text, including single words such as `show`, `act`, and `off`.
- During planning, the agent opens blocking questionnaires for unresolved
  spec-defining decisions (goals and scope, key user-visible behavior or API
  changes, architecture, or compatibility) and uses sensible defaults for minor
  details. Questions are bundled into 1-2 focused rounds (capped at 3 rounds
  per request), one decision per question. qcode requests 2–6 choices for
  each question. If choices are missing, qcode asks the model to retry up
  to twice without using a question round. On the third attempt, questions
  still missing choices accept free text. You can always type a custom
  answer, even when choices are available. Each round
  lets the same planning request continue, and actions the model batches after
  a questionnaire in the same turn wait until your answers have been
  processed. Ctrl+C cancels the questionnaire.
- A temporary panel replaces the composer and shows the question number and
  answered count. The first option is highlighted. In Plan mode the model puts
  its recommended option first and labels it `[recommend]`; qcode ensures
  exactly the first option carries that label. Use Up/Down or a number to
  select, then Enter to confirm. Select Other to type a custom answer.
  PgUp/PgDn scroll long descriptions and the review. In a round with several
  questions, answers stay in the panel until you submit the round to
  the agent. You can revisit an earlier
  question and change its answer. Use `/back` and `/next` (or Alt+Left and
  Alt+Right) to move between questions, `/1`..`/8` to jump to one, and `/done`
  or `[Y/n]` (`Enter` or `y`) on the review step to submit (`n` returns to
  revise). A revisited question shows its current
  answer. Choose a replacement or press Enter to keep it. `/done` with unanswered
  questions takes you to the first one instead of submitting. Esc/tab deferral
  keeps every collected answer and the current question.
- A custom reply can ask for clarification about the question or its choices.
  The agent answers it in text first so you can read it before deciding, then
  asks again for any unresolved decision, continuing the same planning request
  until a complete plan is submitted. A re-ask batched into the same turn as
  the explanation is held back once per custom reply so the explanation
  reaches you first. Planning questions arrive through the questionnaire: if
  the model ends a reply with a prose question instead, qcode asks it once to
  reopen the questionnaire, and a repeated prose question ends the planning
  request with an error rather than leaving an unanswerable text question.
  The normal model step limit still applies.
- After a complete plan is submitted, qcode asks whether to start
  implementation, select a
  provider/model/thinking level first and then start implementation, or stay
  in Plan mode. Enter defaults to starting implementation. Select Stay in
  Plan mode explicitly to request revisions instead. Press `v` in this
  decision panel to view the plan in the bottom report panel and return to
  the menu, or press Alt+P in the composer while in Plan mode to reopen a
  saved plan. There is no new command for this: `/plan show` remains request
  text, not a subcommand.
- Starting implementation switches to normal mode and clears prior conversation
  history and any pre-plan todo list. The latest submitted plan becomes the
  starting point for a fresh context. The saved plan and
  session capabilities (working directory, directory grants, tool toggles,
  skills, provider/model/thinking, cumulative `/usage`, and terminal
  scrollback) are preserved.

Plan commands are accepted only when the active agent has no running or queued
work. `/new` clears the saved plan and returns the agent to normal mode.

`/plan` is a one-shot handoff; the execution checklist (`/todo`) is the
execution-time counterpart used while implementing. The model maintains one todo
list per agent tab with its `todo_add`, `todo_update`, and `todo_done` tools,
and `/todo show` opens the latest checklist in a scrollable view. Todo state
is separate from plan state. Starting implementation clears any pre-plan todo list
with old conversation history and keeps the saved plan.
`/new` clears both. Sub-agents start with their own empty lists. Every new prompt starts with an empty checklist, including follow-ups. Steering during a run keeps the active list. The terminal archives completed lists on completion and unfinished lists when the next prompt starts.
