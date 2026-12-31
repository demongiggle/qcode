# Skill Plan mode

Skill Plan mode helps turn a rough intention into a focused qcode skill while
keeping creation separate from design approval.

Start the flow with `/skillplan`, then describe the skill you want, or include
the initial idea directly:

```text
/skillplan review database migrations before deployment
```

qcode asks focused questions about when the skill applies, its workflow,
inputs and outputs, constraints, validation, name, and scope. It can ask
follow-up questions when an answer leaves an important decision unresolved.
The mode can inspect workspace context but cannot run shell commands or change
files.

Questions with concrete alternatives offer numbered choices and accept a custom
answer. Open-ended questions, such as a skill name or directory path, carry an
empty choice list and open a text field in the question panel.
If a model supplies descriptions without separate choice labels,
qcode displays those descriptions as the choices. Plan mode and normal
interactive questions use the same handling. As in Plan mode, a re-ask batched
into the same turn as a clarifying explanation is held back once, actions
batched after a questionnaire wait until your answers are processed, and a
question left in plain text is sent back once before the request fails with an
error — see [Plan mode](plan-mode.md).

Once the design is coherent, qcode saves a complete `SKILL.md` draft and asks
whether to create it or stay in Skill Plan mode. Enter defaults to staying.
Choose Create skill explicitly to proceed. Staying lets you review the
draft or request refinements; each complete revision replaces the previous
draft. Press `v` in the decision panel to view the draft in the bottom
report panel and return to the menu; while in Skill Plan mode, Alt+P in the
composer reopens a saved draft. There is no new command for this.

Commands:

- `/skillplan` enters Skill Plan mode and starts a fresh draft when entering
  from another mode.
- `/skillplan <rough intention>` enters the mode and immediately starts the
  guided conversation.
- All text after `/skillplan` describes the skill, including single words
  such as `show`, `create`, and `off`. Only an explicit approval in the
  confirmation prompt writes the skill.

Creation supports qcode's built-in skill roots: `~/.qcode/skills`,
`.agents/skills`, and `.qcode/skills`. The draft must use a valid 1–64
character skill name and fit the 64 KiB `SKILL.md` limit. qcode writes exactly
the reviewed document and never overwrites an existing `SKILL.md`; conflicts
remain in Skill Plan mode so you can choose another name or location.

A skill may reference optional companion files relative to its returned base
directory. `/skillplan` creates only the reviewed `SKILL.md`; supporting files
must already exist or be created separately. Loading the skill does not
automatically read those files or grant access to their directory.

After creation, run `/skill` to refresh discovery and enable the new skill.
See the [qcode skill specification](skill-spec.md) for the complete format and
loading rules.
