---
description: Sync qcode README, docs, manual, and demo.gif to the current code when the working directory is named qcode.
---

# Sync qcode docs to the current code

Bring every living qcode doc and generated artifact back in line with the
code that currently ships in this checkout. Code is the truth; docs follow.

## When to use

- The user asks to sync, refresh, update, or audit qcode documentation
  against the current codebase.
- A code change has landed (new/renamed flag, slash command, config key,
  provider, theme, TUI behavior, session behavior, ...) and the docs,
  manual, or demo may now be stale.

## Hard gate — check this first

Run only when the basename of the current working directory is exactly
`qcode` (for example `/home/gigo/workspace/qcode`).

- If the basename is anything else, stop immediately, make no edits, and
  tell the user the directory must be named `qcode` for this skill to run.
  Do not rename or move the directory to satisfy the gate.
- If the basename is `qcode` but the repo markers are missing (`go.mod`,
  `Makefile`, `README.md`, `docs/`), stop and report that this does not look
  like a qcode checkout.

## Source of truth

Current code wins over existing prose. Build the reference from the code,
in this order:

1. The built binary and its help output: `make build`, then the relevant
   `./bin/qcode --help` / subcommand help the docs describe.
2. Flag, slash-command, subcommand, and config-key definitions in
   `cmd/qcode/` and `internal/` (search by the domain name, e.g. the flag
   or command string) — this is also the evidence for `docs/cli.md`,
   `docs/interface.md`, and `docs/configuration.md`.
3. Tests (`*_test.go`) when code behavior is ambiguous — they show intended,
   exercised behavior.
4. `config.toml.example` for config keys and defaults.

Existing docs are stale candidates, never evidence. Never document a flag,
command, setting, or feature you could not find in the sources above; if a
documented item no longer exists in code, remove or correct it in the living
docs. If code and tests disagree, or a feature looks half-finished, do not
document aspirational behavior — list it as an unresolved discrepancy in the
final report instead of guessing.

## Scope

In scope — audit and update all of these:

- `README.md` (root): demo link, headline features, quick start, doc links.
- Living guides in `docs/*.md`, starting from the index in `docs/README.md`
  and its "Where to put a new document" rule: each rule has one owning guide
  (e.g. `cli.md` for flags, `interface.md` for shipped TUI behavior,
  `configuration.md` for config, `providers.md`, `architecture.md` for data
  flow, `code-map.md` for code/test locations, `build.md` for build and
  artifact regeneration). Update the owner and cross-link; do not duplicate
  one rule into several guides.
- `docs/code-map.md`: module/file/test locations for changed behavior.
- `config.toml.example`: keys, defaults, and comments vs. config parsing.
- Manual: `docs/manual/generate_manual.py` (source text and illustrative
  screens), `docs/manual/README.md` (feature inventory and regeneration
  notes), and the generated `docs/manual/qcode-user-manual.pdf` plus
  `docs/manual/assets/*.png`.
- Demo: `docs/assets/demo.cast` and `docs/assets/demo.gif`, produced via
  `scripts/record-demo.py` (`make demo-record` / `make demo-gif`).
- `docs/skills/*/SKILL.md` bundled examples, only if the skill format or
  behavior they demonstrate changed in code.
- Referenced images that still exist and are still pictured correctly
  (e.g. `docs/assets/qcode-dark.png`, `qcode-light.png`); do not redraw or
  hand-edit generated images.

Out of scope:

- `docs/history/**` — historical snapshots tied to their original revision.
  Leave them byte-for-byte untouched, even where current code supersedes
  them. If a living guide points at a history page as current guidance, fix
  the link in the living guide instead.
- Product code. This skill syncs docs to code; it does not change behavior.
  If the code itself looks wrong, report it, do not fix it in this sync.
- Releases, tags, and publishing. Leave changes in the working tree for
  review; commit or push only if the user explicitly asks.

## Workflow

1. **Gate and baseline.** Confirm the hard gate above. Record
   `git status --porcelain` and note any pre-existing uncommitted changes;
   preserve them and never clobber user edits in files you will touch — if
   a target file is already dirty, read its diff first and merge carefully,
   or stop and ask if you cannot reconcile it.
2. **Snapshot the current code.** Run `make build` and capture the help
   output for the areas the docs cover. Prioritize what changed: check
   recent history (`git log --oneline`, and changes since the last release
   tag, e.g. `git describe --tags --abbrev=0`) for renamed/added/removed
   flags, commands, config keys, providers, and visible TUI behavior, then
   spot-check the release-facing headlines in `README.md`.
3. **Inventory the docs.** List `docs/*.md`, the manual sources, and the
   demo assets. For each living doc, map its claims to code evidence and
   categorize findings: stale (contradicts code), missing (shipped feature
   undocumented), orphaned (documents a removed feature), or broken
   (dead relative link, anchor, or referenced image). Check that every
   living page is linked from `docs/README.md` or another guide.
4. **Edit the living docs.** Update `README.md`, the owning `docs/*.md`
   guides, `docs/README.md`, `docs/code-map.md`, and
   `config.toml.example` to match the code. Keep each file's existing
   structure, voice, heading style, and relative-link style; prefer the
   smallest correct edit over a rewrite. Give every changed rule one owner
   page and link to it from the others.
5. **Update the manual source.** If user-visible behavior changed, update
   the text and illustrative screens in `docs/manual/generate_manual.py`
   and the feature inventory in `docs/manual/README.md`. Keep the manual
   about *using* qcode (install, prompt, queue, commands, models,
   providers, sessions, settings, troubleshooting) — no package layouts,
   wire formats, or other internals, per the manual's scope rule.
6. **Regenerate the artifacts — always, when the tools are available.**
   - Manual: `make manual` (Python 3.10+, `fpdf2>=2.8`, `Pillow`, DejaVu
     fonts; see `docs/manual/README.md`). This refreshes
     `docs/manual/qcode-user-manual.pdf` and `docs/manual/assets/*.png`
     together — never hand-edit the PDF or PNGs.
   - Demo: `make demo-record` then `make demo-gif` (Go, Python 3, and
     `agg`; see the `Makefile`). The recording uses the current binary in
     offline `--demo` mode with a temporary home/workspace — no model
     calls, no real tools, no credentials. Never hand-edit
     `demo.cast`/`demo.gif`, and never record with a real home directory
     or API keys.
   - If a tool or dependency is missing, do not fake the output: finish
     the source edits so a later regeneration is correct, and report
     exactly which step was skipped, what is missing, and the command to
     run once it is installed.
7. **Verify** (see Validation), then report the diff grouped by file:
   what changed and the code evidence for it, which artifacts were
   regenerated or skipped and why, checks passed or failed, and any
   unresolved discrepancies left for the user's decision.

## Constraints

- Hard gate: basename of the working directory must be exactly `qcode`.
- Code is truth. No documented flag, command, config key, or feature may
  lack code evidence; no code change is made by this skill.
- `docs/history/**` stays untouched, including historical benchmark and
  investigation results tied to their original revisions.
- Generated outputs (`qcode-user-manual.pdf`, manual PNGs, `demo.cast`,
  `demo.gif`) are regenerated only through their generators
  (`make manual`, `make demo-record`, `make demo-gif`), never edited or
  assembled by hand. Source edits and generated outputs land together.
- The demo stays offline and credential-free; docs and screenshots must
  not leak keys, tokens, or real home-directory content.
- Selecting this skill does not by itself authorize side effects beyond
  the doc edits and regenerations above; normal tool approval rules still
  apply, and publishing (push, release, tag) is never part of a sync.
- If the user explicitly asks for an audit-only report in the current
  request, that overrides the default edit-and-regenerate behavior:
  report findings and make no edits.

## Validation

A sync is done only when all applicable checks pass:

- Gate confirmed (`qcode` basename, repo markers present) and recorded.
- `make build` succeeds, and every flag/command/key named in the updated
  docs was verified against help output or source definitions.
- `make test` passes (docs sync should not break the module; a failure
  that pre-dates the sync is reported as such, with evidence).
- Links: every relative link and image reference in `README.md`, living
  `docs/*.md`, and `docs/manual/README.md` resolves to an existing file,
  and linked anchors still match headings.
- Manual visual check: render PDF pages (`pdftoppm` if available, else
  PyMuPDF as shown in `docs/manual/README.md`), inspect representative
  pages for clipping, overlapping text, figure order, and legibility, and
  view the refreshed manual PNGs.
- Demo visual check: view representative frames of the refreshed
  `demo.gif` and confirm they show the current TUI and that every feature
  the recording script showcases still exists in `--demo` mode;
  `demo.cast` and `demo.gif` were refreshed together.
- Stale-name sweep: search the living docs for removed flags/commands;
  they must not remain outside `docs/history/`. New or renamed items
  appear in their owning guide, in the manual if user-visible, and in
  `README.md` only if they are headline features.
- `git status` review: only intended doc, manual/demo source, generated
  artifact, and `config.toml.example` files changed — no product code,
  no `docs/history/` changes, no unrelated or pre-existing user files
  swept in. Any skipped regeneration is named in the report, never
  silently omitted.