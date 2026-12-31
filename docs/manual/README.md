# qcode User Manual (PDF)

Usage-focused guide for people using qcode. It intentionally omits
implementation and architecture details and shows how to use each feature.

The **Use cases** pages after chapter 3 walk through repository onboarding,
bug fixes with queued checks, planning with execution checklists, independent agent tabs, reusable skills,
and resuming or sharing work. The guide also covers automatic code review with `/autoreview`, pinned latest prompts,
steering and pending-work removal, the live Todo panel with Alt+T, pasted-block and image-paste (`/paste`) handling, /compact show inspection,
questions and local reports (including `/usage` and `/diff`) in a temporary panel, enriched tool-activity summaries,
model-operation progress and elapsed time, Gemini (including Neon and Helium) and named provider instances with
change_directory, multiple registered working directories with `/dirs`, and directory approvals, allowed-model roster for helper
model choice with main-decided thinking levels, `qcode setup` wizard and MCP servers,
tool approvals and prompt-injection
warnings, cross-backend model-switch warnings and /provider switching, ChatGPT subscription login,
iterative Plan-mode question rounds, slash-command subcommand hints with Tab completion,
word-wrapped composer drafts, latest-message /resume previews and snapshot-busy retries,
cross-workspace `/sessions` (and bare-`/sessions` rejection in the browser), the `/coffee`
thank-you command, the fresh-context plan handoff, parallel local read and
write batches with batch release, submitted prompts rendered as inline Markdown,
precise edit-indentation failures, recursive filename listing, search filters and context, multi-part and
anchored edits, shell tail/head-plus-tail capture, the unsandboxed direct-`/tmp` write
exception, and startup thinking-level warnings shown below the header logo,
provider/instance switching with `qcode --list-providers`,
local redaction, terminal themes,
transcript boundary navigation, token totals, workspace path shortening, skill
autoloading, always-load and companion files, official skills, and sandbox command directories.

- **PDF:** [`qcode-user-manual.pdf`](qcode-user-manual.pdf)
- **Screenshots:** [`assets/`](assets/) — illustrative terminal screens
  rendered for print clarity (TUI layout, `/help`, `/model` names only,
  agents, Plan mode, Todo checklist, Skill Plan question panel, `/remote` QR, diff/export,
  `/interactive` question panel, `/theme` live PREVIEW box, and `/resume` with pins
  and its PREVIEW-box transcript preview).

## Regenerate

Requires Python 3.10+ with `fpdf2` 2.8+ (table support), `Pillow`, and DejaVu fonts (the generator uses
`/usr/share/fonts/truetype/dejavu/`):

```sh
python3 -m pip install 'fpdf2>=2.8' Pillow
make manual
# or:
python3 docs/manual/generate_manual.py
```

Output is `docs/manual/qcode-user-manual.pdf` plus refreshed PNGs in
`docs/manual/assets/`. Commit both the script output and sources so the
manual is reviewable as a PDF in the PR.

After regenerating, render the PDF pages and inspect them for clipping,
overlapping text, and screenshot legibility. For example, with Poppler:

```sh
pdftoppm -scale-to 1400 -png docs/manual/qcode-user-manual.pdf /tmp/qcode-manual
```

If Poppler is unavailable, render with PyMuPDF (`python3 -m pip install PyMuPDF`):

```sh
python3 - <<'PY'
from pathlib import Path
import pymupdf

output = Path('/tmp/qcode-manual-pages')
output.mkdir(exist_ok=True)
with pymupdf.open('docs/manual/qcode-user-manual.pdf') as document:
    for number, page in enumerate(document, 1):
        page.get_pixmap(matrix=pymupdf.Matrix(1.5, 1.5)).save(output / f'{number:02d}.png')
PY
```

Check command table wrapping and repeated headings, figure order, and page
footers. Command-view examples hide the pinned prompt, composer, execution row,
and metrics bar, with keyboard actions in a footer owned by the command view
(`Enter: … | … | Esc: back | Ctrl+C: close`, or `Esc: clear filter` while a filter
is typed). Ctrl+C there leaves agents working; Ctrl+C in the composer cancels
active work. Esc clears the active filter first and then goes back or leaves.

## Refresh the README demo

Requires Python 3 on Linux/macOS, Go, and [agg](https://github.com/asciinema/agg):

```sh
make demo-record
make demo-gif
```

The recording uses the current binary in `--demo` mode with a temporary home
and workspace. It shows the pinned latest prompt, the bordered composer with
mode and hints, the execution row and single-line metrics bar, the live Todo checklist, Enter steering, Tab queueing,
the pending panel, mocked diffs, theme previews, and transcript navigation
without calling a model or running real tools. Check representative GIF
frames against the recording after each refresh. If `agg` is missing, install it with `cargo install --git https://github.com/asciinema/agg` (or your package manager) before `make demo-gif`.

## Scope rule

Keep this manual about **using** qcode: install, prompt, queue, pastes, commands,
models, providers, agents with working directories and allowed-model roster, plans, todo checklists, skills, tools with
approvals and web access, sessions, privacy, browser control,
settings, and troubleshooting. Do not add package layouts, control-plane,
event-bus, provider wire formats, or other internals here.

While an agent is busy, Enter steers its current task; Tab queues a separate task. In the browser, use Steer/Queue; Tab navigates normally. Steering waits for the current response or executing tool, withdraws unanswered interactions, and replaces earlier pending steering. Alt+Q opens pending work; Up/Down selects, Delete removes, and Esc closes. Pending text is added to the transcript only when the agent starts working on it. Ctrl+C cancels active work.
