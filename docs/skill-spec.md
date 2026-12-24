# qcode skill specification

This document describes how to create a skill that qcode can discover and
make available to an agent. A qcode skill is a directory containing one
focused `SKILL.md` document with reusable instructions for a recurring kind of
work, plus optional companion files.

This is a qcode-specific format. qcode does not execute a skill as a plugin,
interpret a general skill manifest, or merge several instruction files
together.

## Required layout

Create one directory per skill. The directory name is the skill name and must
contain a file named exactly `SKILL.md`:

```text
<skill-root>/
└── <skill-name>/
    └── SKILL.md
```

For the built-in locations and their runtime behavior, see
[Skills](skills.md). The usual workspace locations are:

| Location | Scope |
| --- | --- |
| `~/.qcode/skills/` | User account |
| `<workspace>/.agents/skills/` | Workspace |
| `<workspace>/.qcode/skills/` | Workspace override |

Additional roots can be configured with `skills.paths` in `config.toml`.
Relative configured paths are resolved from the selected workspace and `~`
expands to the current user's home directory.
`skills.autoload_paths` adds roots whose valid skills are also selected at
startup, including in one-shot and piped runs.

## Naming and file requirements

The following rules are enforced during discovery:

- The skill directory name must contain only lowercase `a-z`, `0-9`, `-`, or
  `_`.
- The name must be between 1 and 64 characters.
- `SKILL.md` must be a regular file.
- The resolved `SKILL.md` path must remain inside its containing skill root;
  symlink escapes are ignored.
- The complete file must be no larger than 64 KiB (65,536 bytes) when qcode
  loads it.

Names come from directory names, not from document metadata. For example:

```text
.qcode/skills/review-go/SKILL.md
```

defines the skill name `review-go`. Invalid names and directories without a
usable `SKILL.md` are not listed. An oversized file may still appear in the
selector, but loading it fails with the 64 KiB limit error.

Keep the document in readable UTF-8 Markdown. qcode prepends a labeled context
header to the complete file content returned by the `skill` tool. The header
contains the skill name, absolute resolved `SKILL.md` path, and base directory
(the document's containing directory). The original Markdown, including front
matter and whitespace, follows unchanged. The 64 KiB limit applies to the
document, before the header is added.

## Description and summary parsing

The description is the short summary shown in the `/skill` selector and in
the model's workspace-skill list. qcode reads only the first 8 KiB while
finding this summary, so put it at the top of the document.

The preferred form is a simple, single-line description inside a front matter
block:

```markdown
---
description: Review Go changes for correctness, maintainability, and test coverage.
---

# Review Go changes
```

qcode recognizes only a `description:` line in a block that starts with
`---` and has a later closing `---`. It does not use other front matter
fields, including `name`, to configure the skill. The front matter remains
part of the document returned by the `skill` tool.

If qcode cannot find a description, it uses the first non-empty line after
the front matter, or the first non-empty line in the file when there is no
front matter. If there is no usable text, it displays `Workspace instructions`.
The displayed summary is whitespace-normalized to one line and truncated to
1024 bytes when necessary.

Keep the summary specific enough for an agent to decide whether the skill
applies. For example, prefer `Review Go changes for correctness and test
coverage` over `Help with code`. Put the conditions that trigger the skill
inside the summary limit, because the agent decides from the summary alone
whether to load the full document.

## Writing the instruction body

The body is free-form Markdown, but it should be focused and self-contained.
Write instructions that change qcode's decisions for the target workflow:

- state when the skill applies and when it does not;
- describe the desired outcome and important workflow decisions;
- identify required inputs, outputs, formats, and repository conventions;
- document safety, privacy, approval, or side-effect boundaries specific to
  the workflow;
- describe the checks that establish a successful result;
- say when qcode should stop and ask the user for a missing decision.

Avoid generic coding advice, exhaustive tutorials, speculative edge cases, and
rules that expand the user's request. Do not assume that merely selecting a
skill authorizes a write, shell command, network request, or other side
effect; qcode's normal tool and user-approval rules still apply.

A practical structure is:

```markdown
# Skill title

## When to use

Requests covered by this skill and important exclusions.

## Workflow

The decisions, tools, and artifacts that matter for this workflow.

## Constraints

Workflow-specific safety, compatibility, and stopping conditions.

## Validation

Checks to run and what success looks like.
```

This structure is a recommendation, not a parser requirement. qcode does not
require particular headings or keywords in the body.

## Optional companion files

Keep the workflow and instructions for using supporting files in `SKILL.md`.
A skill may also contain references, scripts, templates, images, databases,
and other assets:

```text
<skill-root>/query/
├── SKILL.md
├── references/schema.md
└── foo.db
```

Resolve bundled file references relative to the base directory returned by
the `skill` tool unless the skill explicitly specifies another base. For
example, `foo.db` with base directory `/opt/skills/query` resolves to
`/opt/skills/query/foo.db`. Pass absolute paths to tools so references keep
working after the agent changes its working directory. The returned paths
identify the winning definition when multiple roots define the same name,
and use the resolved document's location when symlinks are involved.

qcode loads only `SKILL.md`; it does not automatically ingest or execute
companion files or add their contents to the initial catalog. Read them only
when needed with existing tools: `read` for text, `view_image` for images, or
appropriate shell commands for binary assets such as databases. Loading a
skill does not change the agent's working directory or grant access to its
directory. Existing sandbox directory approvals, tool availability, and
execution-mode restrictions still apply to companion files and commands.

[`/skillplan`](skillplan.md) creates only the reviewed `SKILL.md`. Supporting
files must already exist or be created separately.

## Discovery, selection, and loading

In interactive mode, `/skill` refreshes the catalog and displays each
discovered skill's name, summary, size, and autoload badge. The user can
filter the list, cycle modes with Space (off -> lazy -> always-load), and
press Enter to apply the selection. The selection is associated with the
active agent tab.

Selecting a skill lazily does not immediately add its full document to the
model context. qcode adds only the selected name and summary to the agent's
system prompt. When the selected skill applies, the agent is expected to call
the `skill` tool with the exact directory name. qcode then returns the
complete `SKILL.md` content after the context header described above.
Interactive selection and autoloaded skills use the same loading format.
Promoting a skill to always-load instead injects its full document eagerly in
a separate block after the system prompt (same header format, wrapped as
untrusted reference data). The `skill` tool still accepts always-loaded names.
When the complete text already appears in the conversation, the tool returns
a short already-loaded note instead of another copy. When the file changed,
the tool returns the full new text.

The `skill` tool refuses to load a name that was not selected for the current
agent. Removing a skill from the selection therefore prevents its instructions
from being loaded, even if the skill is still present on disk. Always-load is
per-tab, inherited by sub-agents like the current selection, and persisted in
`SavedState`/remote resume with cached bodies.

One-shot and piped invocations do not provide the interactive `/skill`
selection step. Use `skills.autoload_paths` (lazy) or `[[skills.autoload]]`
with `always_load = true` to enable skills in those runs. `skills.selected`
and `skills.selected_always` also apply to one-shot runs:

```toml
[skills]
autoload_paths = [".team/skills"]
selected = ["review-go"]
selected_always = []

[[skills.autoload]]
path = ".team/always"
always_load = true
```

New interactive runs also start with these skills selected: the persisted
global `selected`/`selected_always` plus any matching
`[skills.workspaces."<dir>"]` entry for the current working directory, unioned
with autoload (always wins). Resumed sessions retain their saved selection,
and `/skill` can change the active tab's selection. `/skill` on the main tab
updates global selections under `[skills]` and workspace-local selections
under `[skills.workspaces."<dir>"]` in the user config.

## Precedence and overrides

qcode searches locations from lower to higher precedence. If multiple roots
contain the same skill name, the later root replaces the earlier one in full:

1. `~/.qcode/skills/`
2. `<workspace>/.agents/skills/`
3. `<workspace>/.qcode/skills/`
4. configured `skills.paths`, in the order listed
5. configured `skills.autoload_paths`, in the order listed

Use `<workspace>/.qcode/skills/<name>/SKILL.md` when the workspace must
override a user-level or `.agents` skill. qcode does not merge the documents
from two versions.

Missing roots are harmless and remain visible in the `/skill` location hint.
New or changed skills are picked up when qcode refreshes discovery through
`/skill`.

## Validation checklist

Before relying on a new or changed skill:

1. Confirm the path is `<skill-root>/<valid-name>/SKILL.md`.
2. Confirm the document is no larger than 64 KiB and the summary is within
   the first 8 KiB.
3. Run qcode interactively and invoke `/skill`.
4. Confirm the intended name and summary appear, then select the skill.
5. Run a representative request and verify that the agent loads the skill by
   its exact name when the workflow applies.
6. Check that the result follows the documented constraints and validation
   steps.
7. If the skill references companion files, confirm the returned path and
   base directory identify the intended definition, then read a reference
   through that base directory using the normal access-approval flow.

## Complete example

Directory:

```text
.qcode/skills/review-go/
└── SKILL.md
```

`SKILL.md`:

```markdown
---
description: Review Go changes for correctness, idiomatic design, concurrency risks, and test coverage.
---

# Review Go changes

## When to use

Use this skill for a Go code review, including a request to compare a branch,
review a patch, or assess whether a change is ready to merge.

## Workflow

- Establish the comparison base and inspect the complete diff.
- Trace changed behavior to its callers and error paths.
- Check tests for the changed behavior and identify meaningful gaps.
- Run focused Go tests, then broader tests when practical.
- Report findings by severity with file and line references.

## Constraints

- Preserve unrelated working-tree changes.
- Do not modify code unless the user asks for a fix.
- Treat environment-dependent test failures separately from code failures.

## Validation

Every finding should be supported by the diff, surrounding code, or a
reproducible test result.
```
