# Memos

`/memo` is a lightweight, global scratchpad for ideas you do not want to lose
while qcode is busy. It never steers the active agent, never queues model
work, and is never injected into model context.

## Quick capture

```text
/memo check edge case where path has spaces after the refactor lands
/memo
```

- `/memo {text}` saves one memo instantly, while the agent is idle and while
  it is busy (Steer/Queue states).
- Saving does not clear or clobber unfinished input drafts, does not submit a
  prompt, and stays on the same view with a brief `Memo saved (N total)`
  confirmation.
- `/memo` with only whitespace opens the manage view instead of saving an
  empty memo.

## Global scope

- The memo list is global: directories and workspaces share the same list.
- Memos persist across sessions, `/new`, `/resume`, tab switches, and full
  restarts, under the OS state dir (`qcode/memos`, e.g.
  `~/.local/state/qcode/memos` on Linux,
  `~/Library/Application Support/qcode/memos` on macOS,
  `%AppData%/qcode/memos` on Windows).
- You can store up to 200 memos. Each memo can contain up to 4096 UTF-8
  bytes after trimming surrounding whitespace. Newlines and tabs are allowed.

## Manage view

Run `/memo` in the terminal to browse the newest memos first. The preview
follows the selection. The browser uses the active theme and adjusts to
terminal resizing.

| Key | Action |
| --- | --- |
| Up, Down, PgUp, PgDn, Home, End | Navigate the list or scroll the full memo |
| `/` | Filter the displayed text as you type. Enter applies the filter and Esc clears it |
| Enter or `v` | Open the full memo with its creation and update times |
| `a` | Add a memo from the list |
| `e`, `d`, `p` | Edit, delete, or put the selected memo from the list or detail view |
| Delete | Open the delete confirmation with Cancel selected |
| `r` | Reload the list after changes in another session |
| `q`, Esc, Backspace in detail | Return to the list |
| Ctrl+C | Close the browser from any screen and discard unsaved edits. A running agent continues |

Use Up/Down and Enter in confirmation screens. Esc goes back without
making changes. Press `q` in the list to return to the composer.

### Adding and editing

The editor stays inside the browser. Enter saves, Ctrl+J inserts a newline,
and Tab inserts a tab. Shift+Enter also inserts a newline in terminals that
report it separately. You can paste multiple lines or use arrow keys to
edit existing text. Esc discards the edit and returns to the previous screen.

The header counts UTF-8 bytes. If the text exceeds the limit or saving
fails, the editor keeps your changes and shows the error inline.

## Put to prompt

- Selecting put fills the current TUI input box without submitting, so you can
  edit before pressing Enter.
- If the input box already has draft text, qcode asks for confirmation and
  only replaces on explicit approval (Cancel is the safe default).
- After confirmation, choose put and remove (default: one-shot ideas are
  consumed) or put and retain (keep the memo). Esc cancels without changes.

### Sensitive text

Terminal redaction masks detected values in the browser, editor, and draft
created by Put. The memo file and live draft keep the original text.
Submitting that draft can send the original values to your provider.
[Saved session drafts](privacy.md#saved-sessions) follow the separate
persistence policy.

## Differences from existing features

- `/memo` is user-owned and never enters model context.
- `/todo show`: the agent's execution checklist for the current task.
  `/memo` is global and user-owned.
- `/history`: completed prompts/responses. `/memo` holds un-sent future ideas.

## Non-interactive use

V1 is TUI-only. One-shot prompts, piped input, non-TTY runs, `--json-events`,
demo mode, and remote control do not expose memo operations; the manage view
requires an interactive terminal and quick-capture reports
`Memos are unavailable in this run` when no store is configured.
