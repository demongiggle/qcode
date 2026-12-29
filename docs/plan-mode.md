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
  answered count. The first option is highlighted. Use Up/Down or a number to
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
  implementation (the same action as `/plan act`), select a
  provider/model/thinking level first and then start implementation, or stay
  in Plan mode. Enter defaults to staying in Plan mode. Select an implementation
  option explicitly to start work.
- `/plan show` opens the latest submitted plan in a temporary, scrollable view.
  It does not add the plan text to the conversation output.
- `/plan off` leaves Plan mode without executing the plan.
- `/plan act` switches to normal mode, clears prior conversation history (and
  any pre-plan todo list), and starts implementing the latest submitted plan
  in a fresh context. The saved plan remains available for `/plan show`, and
  session capabilities (working directory, directory grants, tool toggles,
  skills, provider/model/thinking, cumulative `/usage`, and terminal
  scrollback) are preserved. It is available only when a complete plan exists.

Plan commands are accepted only when the active agent has no running or queued
work. `/new` clears the saved plan and returns the agent to normal mode.

`/plan` is a one-shot handoff; the execution checklist (`/todo`) is the
execution-time counterpart used while implementing. The model maintains one todo
list per agent tab with its `todo_add`, `todo_update`, and `todo_done` tools,
and `/todo show` opens the latest checklist in a scrollable view. Todo state
is separate from plan state: `/plan act` clears any pre-plan todo list along
with old conversation history (while keeping the saved plan for `/plan show`),
`/new` clears both, and sub-agents start with their own empty lists. Every new prompt starts with an empty checklist, including follow-ups. Steering during a run keeps the active list. The terminal archives completed lists on completion and unfinished lists when the next prompt starts.
