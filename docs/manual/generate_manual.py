#!/usr/bin/env python3
"""Generate the qcode User Manual PDF (usage-focused, no internals).

Usage:
    python3 docs/manual/generate_manual.py
    make manual

Output:
    docs/manual/qcode-user-manual.pdf
    docs/manual/assets/*.png  (illustrative terminal screenshots)

The screenshots are illustrative mock-ups rendered with Pillow so the manual
builds reproducibly without a running terminal. They show what users see when
they run each command, not how qcode is implemented.
"""
from __future__ import annotations

import datetime
import subprocess
from pathlib import Path
import random

from PIL import Image, ImageDraw, ImageFont

try:
    from fpdf import FPDF
except ImportError as exc:  # pragma: no cover
    raise SystemExit("fpdf2 is required: pip install fpdf2") from exc

ROOT = Path(__file__).resolve().parent
ASSETS = ROOT / "assets"
PDF_PATH = ROOT / "qcode-user-manual.pdf"


def manual_version() -> str:
    """Match scripts/version.sh: exact tag or dev."""
    try:
        tag = subprocess.check_output(
            ["git", "describe", "--tags", "--exact-match", "HEAD"],
            stderr=subprocess.DEVNULL,
            cwd=ROOT.parent.parent,
        ).decode().strip()
        if tag:
            return tag
    except Exception:
        pass
    return "dev"


VERSION = manual_version()
DATE = datetime.date.today().strftime("%B %d, %Y")

# ---------------------------------------------------------------------------
# Screenshot rendering (Pillow)
# ---------------------------------------------------------------------------

BG = (11, 14, 20)
PANEL = (21, 27, 38)
FG = (230, 230, 230)
DIM = (138, 138, 150)
GREEN = (126, 231, 135)
CYAN = (121, 192, 255)
YELLOW = (227, 179, 65)
MAGENTA = (224, 156, 255)
RED = (255, 123, 114)
WHITE = (255, 255, 255)
SELECT_BG = (30, 60, 90)
STATUS_BG = (28, 33, 45)
PROMPT_BG = (38, 28, 50)

MONO_CANDIDATES = [
    "/usr/share/fonts/truetype/dejavu/DejaVuSansMono.ttf",
    "/usr/share/fonts/truetype/dejavu/DejaVuSansMono-Bold.ttf",
    "/usr/share/fonts/truetype/noto/NotoSansMono-Regular.ttf",
]


def mono_font(size: int, bold: bool = False):
    for p in MONO_CANDIDATES:
        if "Bold" in p and not bold:
            continue
        if "Bold" not in p and bold:
            # Prefer bold file for bold weight when available.
            continue
        try:
            return ImageFont.truetype(p, size)
        except OSError:
            continue
    # Fall back to any mono that exists.
    for p in MONO_CANDIDATES:
        try:
            return ImageFont.truetype(p, size)
        except OSError:
            continue
    return ImageFont.load_default()


def draw_terminal(path: Path, title: str, lines: list[tuple[str, tuple, tuple | None, bool]], width: int = 1200):
    """Render a terminal-style PNG.

    lines: list of (text, fg_color, bg_color_or_None, bold)
    """
    font = mono_font(20, bold=False)
    font_bold = mono_font(20, bold=True)
    # DejaVu Sans Mono lacks Braille spinner glyphs. Preserve the monospace
    # cell advance while drawing those symbols with the companion Sans font.
    symbol_font = ImageFont.truetype("/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf", 20)
    # Measure.
    ascent, descent = font.getmetrics()
    line_h = ascent + descent + 8
    pad_x, pad_top, pad_bottom = 28, 64, 24
    # Title bar.
    title_font = mono_font(20, bold=True)
    # Wrap long lines crudely at ~78 chars so nothing is cropped.
    wrapped: list[tuple[str, tuple, tuple | None, bool]] = []
    for text, fg, bg, bold in lines:
        if len(text) <= 78:
            wrapped.append((text, fg, bg, bold))
        else:
            for i in range(0, len(text), 78):
                wrapped.append((text[i : i + 78], fg, bg, bold))
    height = pad_top + pad_bottom + line_h * len(wrapped) + 16
    img = Image.new("RGB", (width, height), BG)
    d = ImageDraw.Draw(img)
    # Title bar dots + title.
    for i, col in enumerate([(255, 95, 86), (255, 189, 46), (39, 201, 63)]):
        d.ellipse([20 + i * 28, 20, 38 + i * 28, 38], fill=col)
    d.text((110, 18), title, font=title_font, fill=DIM)
    d.line([(0, 52), (width, 52)], fill=(40, 46, 60), width=2)
    y = pad_top
    for text, fg, bg, bold in wrapped:
        if bg is not None:
            d.rectangle([(8, y - 4), (width - 8, y + line_h - 4)], fill=bg)
        f = font_bold if bold else font
        if any(0x2800 <= ord(char) <= 0x28FF for char in text):
            x = pad_x
            for char in text:
                chosen = symbol_font if 0x2800 <= ord(char) <= 0x28FF else f
                d.text((x, y), char, font=chosen, fill=fg)
                x += f.getlength(char)
        else:
            d.text((pad_x, y), text, font=f, fill=fg)
        y += line_h
    img.save(path)
    return path


def draw_qr_block(d: ImageDraw.ImageDraw, x0: int, y0: int, size: int, seed: int = 7):
    """Draw an illustrative QR-like block (finder squares + deterministic modules)."""
    n = 25
    cell = size // n
    rnd = random.Random(seed)
    # White quiet zone + background.
    d.rectangle([(x0 - 12, y0 - 12), (x0 + size + 12, y0 + size + 12)], fill=WHITE)
    d.rectangle([(x0, y0), (x0 + size, y0 + size)], fill=WHITE)
    for r in range(n):
        for c in range(n):
            in_finder = (r < 8 and c < 8) or (r < 8 and c >= n - 8) or (r >= n - 8 and c < 8)
            if in_finder:
                continue
            if rnd.random() < 0.48:
                d.rectangle(
                    [(x0 + c * cell, y0 + r * cell), (x0 + (c + 1) * cell - 1, y0 + (r + 1) * cell - 1)],
                    fill=(0, 0, 0),
                )
    # Finder patterns.
    for fx, fy in [(0, 0), (n - 7, 0), (0, n - 7)]:
        x, y = x0 + fx * cell, y0 + fy * cell
        d.rectangle([(x, y), (x + 7 * cell - 1, y + 7 * cell - 1)], fill=(0, 0, 0))
        d.rectangle([(x + cell, y + cell), (x + 6 * cell - 1, y + 6 * cell - 1)], fill=WHITE)
        d.rectangle([(x + 2 * cell, y + 2 * cell), (x + 5 * cell - 1, y + 5 * cell - 1)], fill=(0, 0, 0))


def make_screenshots() -> dict[str, Path]:
    ASSETS.mkdir(parents=True, exist_ok=True)
    out: dict[str, Path] = {}

    out["overview"] = ASSETS / "01-tui-overview.png"
    draw_terminal(
        out["overview"],
        "qcode — main session",
        [
            ("[main ● +1]  [agent-1 ○]  [agent-2 ○]    Ctrl+PgUp/PgDn · Alt+,/.", CYAN, None, True),
            ("✦ explain this repository", MAGENTA, PROMPT_BG, True),
            ("", FG, None, False),
            ("│ explain this repository", MAGENTA, None, False),
            ("Editing main.go (⠋)", GREEN, None, False),
            ("I am checking the entry points and tests.", FG, None, False),
            ("", FG, None, False),
            ("Steer", DIM, None, False),
            (" ╰─ focus on the login flow", FG, None, False),
            ("", FG, None, False),
            ("Queued | Alt+Q: expand", DIM, None, False),
            (" ╰─ 1. run the login tests after the fix", FG, None, False),
            ("╭─ STEER ─────────────── [AR] [REMOTE] [INTERACTIVE] ─╮", CYAN, None, True),
            ("│ ❯ also check the timeout handling", WHITE, None, True),
            ("│                         ↵: steer · ⇥: queue · ^C: cancel │", DIM, None, False),
            ("╰─────────────────────────────────────────────────────╯", CYAN, None, False),
            ("⠦ Working · Receiving model response  qwen2.5-coder:7b · high", YELLOW, None, False),
            ("◆ ollama │ ~/demo │ CTX ▰▰▱▱▱▱▱▱▱▱ ~73% │ STEP 3/32 │ ↑1.2K ↓340 Σ1.5K", DIM, STATUS_BG, False),
        ],
    )

    out["slash"] = ASSETS / "02-slash-help.png"
    draw_terminal(
        out["slash"],
        "qcode — slash commands",
        [
            ("[main ○]    Ctrl+PgUp/PgDn · Alt+,/.", CYAN, None, True),
            ("✦ refactor the login handler", MAGENTA, PROMPT_BG, True),
            ("│ refactor the login handler", MAGENTA, None, False),
            ("Completed in 00:42 (09/27 10:15) · 1.8K tokens/s", GREEN, None, False),
            ("", FG, None, False),
            ("/agent [new [model]|list|switch <id>|rename <id> <name>|...]", CYAN, None, True),
            ("/bash <cmd>  Run a shell command", FG, None, False),
            ("/clear       Clear the visible conversation", FG, None, False),
            ("/compact     Summarize old context", FG, None, False),
            ("/diff [N]    View more lines of a recent file change", FG, None, False),
            ("", FG, None, False),
            ("/model  Choose a model and optional thinking level", CYAN, SELECT_BG, True),
            ("Esc: back | Ctrl+C: close", DIM, None, False),
            ("◆ ollama │ ~/demo │ CTX ▰▰▰▰▰▰▰▱▱▱ ~73% │ STEP 3/32", DIM, STATUS_BG, False),
        ],
    )

    out["model"] = ASSETS / "03-model-picker.png"
    draw_terminal(
        out["model"],
        "qcode — /model picker",
        [
            ("[main ○]    Ctrl+PgUp/PgDn · Alt+,/.", CYAN, None, True),
            ("Select model | Matches: 4/4", CYAN, None, True),
            ("Filter: type to filter", DIM, None, False),
            ("> qwen2.5-coder:7b", WHITE, SELECT_BG, True),
            ("  qwen3:8b", FG, None, False),
            ("  gemma3", FG, None, False),
            ("  gpt-oss:20b", FG, None, False),
            ("", FG, None, False),
            ("Enter: select | Up/Down: move | PgUp/PgDn: page | Esc: back | Ctrl+C: close", DIM, None, False),
            ("◆ ollama │ ~/demo │ CTX ▰▰▰▰▰▰▰▱▱▱ ~73% │ STEP 3/32", DIM, STATUS_BG, False),
        ],
    )

    out["agents"] = ASSETS / "04-agents.png"
    draw_terminal(
        out["agents"],
        "qcode — /agent list",
        [
            ("[main ○]  [implementation ●]  [review ● +1]", CYAN, None, True),
            ("Agents | Position: 1/3", CYAN, None, True),
            ("  ID        Name               Provider/model       Status", DIM, None, False),
            ("> main      main               qwen2.5-coder:7b     idle", WHITE, SELECT_BG, True),
            ("    Login handler and test locations identified.", DIM, None, False),
            ("  agent-1   implementation     qwen3:8b             running", FG, None, False),
            ("  agent-2   review             qwen2.5-coder:7b     running (1 queued)", YELLOW, None, False),
            ("", FG, None, False),
            ("Enter: switch | Up/Down: move | PgUp/PgDn: page | Esc: back | Ctrl+C: close", DIM, None, False),
            ("◆ ollama │ ~/demo │ CTX ▰▰▰▰▰▰▰▱▱▱ ~73% │ STEP 3/32", DIM, STATUS_BG, False),
        ],
    )

    out["plan"] = ASSETS / "05-plan-mode.png"
    draw_terminal(
        out["plan"],
        "qcode — Plan mode",
        [
            ("[main ○]    Ctrl+PgUp/PgDn · Alt+,/.", CYAN, None, True),
            ("✦ investigate retry for the login flow", MAGENTA, PROMPT_BG, True),
            ("", FG, None, False),
            ("Plan submitted: summary + steps + checks", GREEN, None, False),
            ("  1. Add retry helper with backoff", FG, None, False),
            ("  2. Cover timeout + invalid token cases", FG, None, False),
            ("  3. Validate: run focused tests", FG, None, False),
            ("", FG, None, False),
            ("╭─ Question 1/1 ─────────────────────────── 0/1 answered ─╮", CYAN, None, True),
            ("│ The plan is ready. What would you like to do?           │", FG, None, False),
            ("│   1) Start implementation                               │", FG, None, False),
            ("│   2) Select provider/model/thinking and start           │", FG, None, False),
            ("│ ❯ 3) Stay in Plan mode                                  │", CYAN, None, True),
            ("│                                                         │", FG, None, False),
            ("│ ↑↓ Select   Enter Confirm   Ctrl+C Cancel               │", DIM, None, False),
            ("╰─────────────────────────────────────────────────────────╯", CYAN, None, False),
            ("● Waiting for user input               qwen2.5-coder:7b · high", GREEN, None, False),
            ("◆ ollama │ ~/demo │ CTX ▰▰▰▰▰▰▰▱▱▱ ~73% │ STEP 0/32", DIM, STATUS_BG, False),
        ],
    )

    # Remote screen: terminal text on top; QR block drawn afterwards at fixed spot.
    remote_path = ASSETS / "06-remote-qr.png"
    draw_terminal(
        remote_path,
        "qcode — /remote (browser control)",
        [
            ("[main ○]    Ctrl+PgUp/PgDn · Alt+,/.", CYAN, None, True),
            ("Remote control active | Pure Web · trusted LAN HTTP", CYAN, None, True),
            ("Address: http://192.168.1.10:42351", FG, None, False),
            ("Connections: 2 active browser sessions", FG, None, False),
            ("Remote login (scan or open link; single use, 3 minutes)", YELLOW, None, False),
            ("", FG, None, False),
            ("", FG, None, False),
            ("", FG, None, False),
            ("", FG, None, False),
            ("", FG, None, False),
            ("", FG, None, False),
            ("", FG, None, False),
            ("", FG, None, False),
            ("> Accept", WHITE, SELECT_BG, True),
            ("  Save QR as PNG", FG, None, False),
            ("  Close Connection", FG, None, False),
            ("QR PNG: /tmp/qcode-remote-XXXX.png (file is kept on disk)", GREEN, None, False),
            ("Enter: select | Up/Down: move | Esc: back | Ctrl+C: close", DIM, None, False),
        ],
    )
    # Overlay illustrative QR in the blank area.
    try:
        img = Image.open(remote_path)
        d = ImageDraw.Draw(img)
        # Blank area starts around line 6; place QR at left with caption space.
        draw_qr_block(d, 60, 280, 180, seed=11)
        d.text((280, 320), "Scan to open login link", font=mono_font(20), fill=DIM)
        d.text((280, 350), "Single use - valid 3 min", font=mono_font(20), fill=DIM)
        d.text((280, 380), "New /remote = new link", font=mono_font(20), fill=DIM)
        img.save(remote_path)
    except OSError:
        pass
    out["remote"] = remote_path

    out["diff"] = ASSETS / "07-diff-export.png"
    draw_terminal(
        out["diff"],
        "qcode — diff preview and export",
        [
            ("[main ○]    Ctrl+PgUp/PgDn · Alt+,/.", CYAN, None, True),
            ("✦ add retry logic to the login flow", MAGENTA, PROMPT_BG, True),
            ("Writing internal/app.py (+12 -3) · diff 1", CYAN, None, True),
            ("  @@ login handler @@", MAGENTA, None, False),
            ("    context = load_session()", FG, None, False),
            ("-   login_once(context)", RED, None, False),
            ("+   login_with_retry(context, attempts=3)", GREEN, None, False),
            ("", FG, None, False),
            ("/diff opens it in a panel; Left/Right steps between files", DIM, None, False),
            ("", FG, None, False),
            ("╭─ PROMPT ────────────────────────────── [INTERACTIVE] ─╮", CYAN, None, True),
            ("│ ❯ /export pretty", WHITE, None, True),
            ("│                                              ↵: command │", DIM, None, False),
            ("╰───────────────────────────────────────────────────────╯", CYAN, None, False),
            ("Exported session to qcode-session-pretty-20260927-101500-", GREEN, None, False),
            ("000000001.html (custom paths are not accepted)", GREEN, None, False),
            ("● Ready                                qwen2.5-coder:7b · high", GREEN, None, False),
            ("◆ ollama │ ~/demo │ CTX ▰▰▰▰▰▰▰▱▱▱ ~73% │ STEP 3/32", DIM, STATUS_BG, False),
        ],
    )

    out["interactive"] = ASSETS / "08-interactive-questions.png"
    draw_terminal(
        out["interactive"],
        "qcode — clarifying question",
        [
            ("[main ●]    Ctrl+PgUp/PgDn · Alt+,/.", CYAN, None, True),
            ("✦ migrate the database", MAGENTA, PROMPT_BG, True),
            ("│ migrate the database", MAGENTA, None, False),
            ("", FG, None, False),
            ("╭─ Question 1/1 | 0/1 answered ───────────────────────────╮", CYAN, None, True),
            ("│ Which database should I use for this task?              │", FG, None, False),
            ("│ ❯ 1) SQLite - local file, zero setup                    │", CYAN, None, True),
            ("│   2) Postgres - shared, needs connection                │", FG, None, False),
            ("│   Other - type your own answer                          │", FG, None, False),
            ("│                                                         │", FG, None, False),
            ("│ ↑↓ Select   Enter Confirm   Esc Defer   Ctrl+C Cancel   │", DIM, None, False),
            ("╰─────────────────────────────────────────────────────────╯", CYAN, None, False),
            ("● Waiting for user input         qwen2.5-coder:7b · high", YELLOW, None, False),
            ("◆ ollama │ ~/demo │ CTX ▰▰▰▰▰▰▰▱▱▱ ~73%", DIM, STATUS_BG, False),
        ],
    )

    out["theme"] = ASSETS / "09-theme-picker.png"
    draw_terminal(
        out["theme"],
        "qcode — /theme live preview",
        [
            ("[main ○]    Ctrl+PgUp/PgDn · Alt+,/.", CYAN, None, True),
            ("Terminal theme | Position: 2/30", CYAN, None, True),
            ("  Default (Auto)", FG, None, False),
            ("> Catppuccin Mocha · Dark", WHITE, SELECT_BG, True),
            ("  Dracula · Dark", FG, None, False),
            ("  Gruvbox Dark · Dark", FG, None, False),
            ("  Solarized Dark · Dark", FG, None, False),
            ("  Nord Dark · Dark", FG, None, False),
            ("", FG, None, False),
            ("╭─ PREVIEW ────────────────────────────────────────────────────╮", CYAN, None, True),
            ("│ A response with **bold text** and a link.                    │", (205, 214, 244), None, False),
            ("│ > A quoted passage from the answer.                          │", (137, 180, 250), None, False),
            ("│ ~ modified line                                              │", (249, 226, 175), None, False),
            ("│ + added line                                                 │", (166, 227, 161), None, False),
            ("│ [MODE PLAN]  [CTX 73% left]                                  │", (203, 166, 247), None, False),
            ("│ ✓ success  ! warning  × error                                │", (166, 227, 161), None, False),
            ("╰──────────────────────────────────────────────────────────────╯", CYAN, None, False),
            ("Enter: apply | Up/Down: preview | PgUp/PgDn: page | Esc: back | Ctrl+C: close", DIM, None, False),
            ("◆ ollama │ ~/demo │ CTX ▰▰▰▰▰▰▰▱▱▱ ~73% │ STEP 0/32", DIM, STATUS_BG, False),
        ],
    )

    out["resume"] = ASSETS / "10-resume-picker.png"
    draw_terminal(
        out["resume"],
        "qcode — /resume saved sessions",
        [
            ("[main ○]    Ctrl+PgUp/PgDn · Alt+,/.", CYAN, None, True),
            ("Resume | Matches: 3/3 | ● current | ◆ pinned", CYAN, None, True),
            ("Filter: type to filter", DIM, None, False),
            (">   ◆ Oct 09 10:15 | 2 agents | Login timeout fix", WHITE, SELECT_BG, True),
            ("  ●   Oct 09 10:20 | 1 agent | Explain this repository", FG, None, False),
            ("      Oct 08 16:30 | 1 agent | Migration review", FG, None, False),
            ("", FG, None, False),
            ("╭─ PREVIEW ────────────────────────────────────────────────────────────╮", CYAN, None, True),
            ("│ Run the login tests after the fix.                                   │", MAGENTA, None, False),
            ("│ The login tests pass. The handler retries transient failures once.   │", FG, None, False),
            ("│ Completed in 00:18 (10/09 10:15) · 2.1K tokens/s                     │", GREEN, None, False),
            ("╰──────────────────────────────────────────────────────────────────────╯", CYAN, None, False),
            ("", FG, None, False),
            ("Enter: resume | Tab: actions | Ctrl+D: delete all | Esc: back | Ctrl+C: close", DIM, None, False),
            ("◆ ollama │ ~/demo │ CTX ▰▰▰▰▰▰▰▱▱▱ ~73%", DIM, STATUS_BG, False),
        ],
    )

    out["skillplan"] = ASSETS / "11-skillplan-question.png"
    draw_terminal(
        out["skillplan"],
        "qcode \u2014 Skill Plan question",
        [
            ("[main \u25cb]    Ctrl+PgUp/PgDn \u00b7 Alt+,/.", CYAN, None, True),
            ("\u2726 review database migrations before deployment", MAGENTA, PROMPT_BG, True),
            ("> review database migrations before deployment", DIM, None, False),
            ("", FG, None, False),
            ("╭─ Question 1/2 | 0/2 answered ───────────────────────────╮", CYAN, None, True),
            ("│ When should this skill apply?                           │", FG, None, False),
            ("│ ❯ 1) Before deploying migrations - review rollback      │", CYAN, None, True),
            ("│     and compatibility                                   │", FG, None, False),
            ("│   2) After a failed migration - diagnose and recover    │", FG, None, False),
            ("│   Other - type your own answer                          │", FG, None, False),
            ("│                                                         │", FG, None, False),
            ("│ ↑↓ Select   Enter Confirm   Esc Defer   Ctrl+C Cancel   │", DIM, None, False),
            ("╰─────────────────────────────────────────────────────────╯", CYAN, None, False),
            ("● Waiting for user input         qwen2.5-coder:7b · high", YELLOW, None, False),
            ("◆ ollama │ ~/demo │ CTX ▰▰▰▰▰▰▰▱▱▱ ~73%", DIM, STATUS_BG, False),
        ],
    )

    out["todo"] = ASSETS / "12-todo-panel.png"
    draw_terminal(
        out["todo"],
        "qcode \u2014 execution checklist",
        [
            ("[main \u25cf]    Ctrl+PgUp/PgDn \u00b7 Alt+,/.", CYAN, None, True),
            ("\u2726 fix the login timeout with retry", MAGENTA, PROMPT_BG, True),
            ("\u003e fix the login timeout with retry", DIM, None, False),
            ("Adding todo design retry helper", GREEN, None, False),
            ("", FG, None, False),
            ("Todo 1/3 | Alt+T: expand", CYAN, None, True),
            ("[ ] design retry helper", FG, None, False),
            ("\u25d0 cover timeout + invalid token cases", YELLOW, None, False),
            ("[x] run focused tests", DIM, None, False),
            ("", FG, None, False),
            ("╭─ STEER ─────────────── [AR] [REMOTE] [INTERACTIVE] ─╮", CYAN, None, True),
            ("│ ❯ also check the timeout handling", WHITE, None, True),
            ("│                         ↵: steer · ⇥: queue · ^C: cancel │", DIM, None, False),
            ("╰─────────────────────────────────────────────────────╯", CYAN, None, False),
            ("⠦ Working · Receiving model response  qwen2.5-coder:7b · high", YELLOW, None, False),
            ("◆ ollama │ ~/demo │ CTX ▰▰▱▱▱▱▱▱▱▱ ~73% │ STEP 1/32 │ ↑1.2K ↓340 Σ1.5K", DIM, STATUS_BG, False),
        ],
    )

    return out


# ---------------------------------------------------------------------------
# PDF manual (fpdf2)
# ---------------------------------------------------------------------------

SERIF = "/usr/share/fonts/truetype/dejavu/DejaVuSerif.ttf"
SERIF_B = "/usr/share/fonts/truetype/dejavu/DejaVuSerif-Bold.ttf"
SANS = "/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf"
SANS_B = "/usr/share/fonts/truetype/dejavu/DejaVuSans-Bold.ttf"
SANS_O = "/usr/share/fonts/truetype/dejavu/DejaVuSans-Oblique.ttf"
MONO = "/usr/share/fonts/truetype/dejavu/DejaVuSansMono.ttf"
MONO_B = "/usr/share/fonts/truetype/dejavu/DejaVuSansMono-Bold.ttf"


from fpdf.enums import XPos, YPos


class Manual(FPDF):
    def header(self):
        if self.page_no() == 1:
            return
        self.set_font("Sans", "", 8)
        self.set_text_color(110, 110, 120)
        self.cell(0, 8, "qcode User Manual  -  how to use qcode", align="L", new_x=XPos.LMARGIN, new_y=YPos.NEXT)
        self.ln(10)

    def footer(self):
        if self.page_no() == 1:
            return
        self.set_y(-15)
        self.set_font("Sans", "", 8)
        self.set_text_color(110, 110, 120)
        self.cell(0, 10, f"Page {self.page_no()}/{{nb}}", align="C")


def setup_fonts(pdf: Manual):
    import os

    def add(fam: str, style: str, path: str):
        if os.path.exists(path):
            pdf.add_font(fam, style, path)

    add("Serif", "", SERIF)
    add("Serif", "B", SERIF_B)
    add("Sans", "", SANS)
    add("Sans", "B", SANS_B)
    add("Sans", "I", SANS_O)
    add("Mono", "", MONO)
    add("Mono", "B", MONO_B)
    # Fallback check: if DejaVu missing, alias core fonts.
    try:
        pdf.set_font("Sans", "", 10)
    except RuntimeError:
        pass


def h1(pdf: Manual, title: str):
    # Give numbered chapters a clear start; reserve space for their opening
    # content so a heading cannot be stranded at the bottom of a page.
    if (title[:1].isdigit() and pdf.get_y() > 35) or pdf.will_page_break(40):
        pdf.add_page()
    pdf.set_font("Serif", "B", 18)
    pdf.set_text_color(20, 25, 35)
    pdf.start_section(title, level=0)
    pdf.multi_cell(0, 9, title, new_x=XPos.LMARGIN, new_y=YPos.NEXT)
    pdf.set_draw_color(60, 120, 200)
    pdf.set_line_width(0.6)
    pdf.line(pdf.l_margin, pdf.get_y(), pdf.w - pdf.r_margin, pdf.get_y())
    pdf.ln(4)


def h2(pdf: Manual, title: str):
    if pdf.will_page_break(30):
        pdf.add_page()
    pdf.set_font("Sans", "B", 12)
    pdf.set_text_color(30, 60, 110)
    pdf.start_section(title, level=1)
    pdf.multi_cell(0, 7, title, new_x=XPos.LMARGIN, new_y=YPos.NEXT)
    pdf.ln(1)


def body(pdf: Manual, text: str):
    pdf.set_font("Sans", "", 10)
    pdf.set_text_color(35, 35, 35)
    pdf.multi_cell(0, 5.4, text, new_x=XPos.LMARGIN, new_y=YPos.NEXT)
    pdf.ln(2)


def bullets(pdf: Manual, items: list[str]):
    pdf.set_font("Sans", "", 10)
    pdf.set_text_color(35, 35, 35)
    for it in items:
        with pdf.unbreakable() as block:
            block.set_x(pdf.l_margin)
            block.cell(6, 5.4, chr(8226))
            block.multi_cell(0, 5.4, it, new_x=XPos.LMARGIN, new_y=YPos.NEXT)
    pdf.ln(2)


def numbered(pdf: Manual, items: list[str]):
    pdf.set_font("Sans", "", 10)
    pdf.set_text_color(35, 35, 35)
    for i, it in enumerate(items, 1):
        x0 = pdf.l_margin
        pdf.set_x(x0)
        pdf.cell(8, 5.4, f"{i}.")
        pdf.multi_cell(0, 5.4, it, new_x=XPos.LMARGIN, new_y=YPos.NEXT)
    pdf.ln(2)


def code(pdf: Manual, text: str):
    with pdf.unbreakable() as block:
        block.set_fill_color(243, 244, 246)
        block.set_font("Mono", "", 9)
        block.set_text_color(25, 25, 30)
        block.multi_cell(0, 5.4, text, fill=True, new_x=XPos.LMARGIN, new_y=YPos.NEXT)
        block.ln(3)


def tip(pdf: Manual, text: str):
    pdf.set_fill_color(235, 245, 255)
    pdf.set_draw_color(90, 140, 210)
    pdf.set_font("Sans", "B", 10)
    pdf.set_text_color(30, 60, 110)
    pdf.cell(0, 6, "Tip", new_x=XPos.LMARGIN, new_y=YPos.NEXT)
    pdf.set_font("Sans", "", 10)
    pdf.set_text_color(35, 35, 35)
    pdf.multi_cell(0, 5.4, text, new_x=XPos.LMARGIN, new_y=YPos.NEXT)
    pdf.ln(2)


def figure(pdf: Manual, img: Path, caption: str, w: int = 170):
    with Image.open(img) as image:
        height = w * image.height / image.width
    if pdf.will_page_break(height + 22):
        pdf.add_page()
    pdf.image(str(img), w=w, x=(210 - w) / 2)
    pdf.ln(2)
    pdf.set_font("Sans", "I", 9)
    pdf.set_text_color(90, 90, 100)
    pdf.multi_cell(0, 5, caption, align="C", new_x=XPos.LMARGIN, new_y=YPos.NEXT)
    pdf.ln(3)


def cmd_table(pdf: Manual, rows: list[tuple[str, str]]):
    # Tables wrap both columns, keep each row together, and repeat their
    # heading across page breaks, including long agent command names.
    from fpdf.fonts import FontFace

    pdf.set_font("Sans", "", 9.5)
    pdf.set_text_color(35, 35, 35)
    with pdf.table(
        col_widths=(57, 123),
        line_height=6,
        padding=0.6,
        borders_layout="NONE",
        headings_style=FontFace(emphasis="B", color=(255, 255, 255), fill_color=(30, 60, 110)),
        cell_fill_color=(242, 245, 250),
        cell_fill_mode="ROWS",
    ) as table:
        heading = table.row()
        heading.cell("Command")
        heading.cell("What it does for you")
        for cmd, desc in rows:
            row = table.row()
            row.cell(cmd)
            row.cell(desc)
    pdf.ln(3)


def build_pdf(images: dict[str, Path]):
    pdf = Manual(orientation="P", unit="mm", format="A4")
    pdf.set_margins(15, 15, 15)
    pdf.set_auto_page_break(True, margin=20)
    pdf.alias_nb_pages("{nb}")
    setup_fonts(pdf)
    try:
        pdf.set_lang("en")
    except Exception:
        pass

    # Cover
    pdf.add_page()
    pdf.ln(28)
    pdf.set_font("Serif", "B", 34)
    pdf.set_text_color(20, 30, 50)
    pdf.multi_cell(0, 14, "qcode", align="C", new_x=XPos.LMARGIN, new_y=YPos.NEXT)
    pdf.set_font("Sans", "B", 20)
    pdf.set_text_color(40, 80, 140)
    pdf.multi_cell(0, 10, "User Manual", align="C", new_x=XPos.LMARGIN, new_y=YPos.NEXT)
    pdf.ln(4)
    pdf.set_font("Sans", "", 11)
    pdf.set_text_color(80, 80, 90)
    pdf.multi_cell(0, 6, "A terminal-first AI coding assistant.\nThis guide shows how to use qcode day to day.", align="C", new_x=XPos.LMARGIN, new_y=YPos.NEXT)
    pdf.ln(6)
    pdf.set_draw_color(60, 120, 200)
    pdf.set_line_width(0.8)
    pdf.line(70, pdf.get_y(), 140, pdf.get_y())
    pdf.ln(6)
    pdf.set_font("Sans", "", 10)
    pdf.set_text_color(60, 60, 70)
    pdf.multi_cell(0, 6, f"Version {VERSION}  -  {DATE}\nUsage guide for people using qcode.\nNo setup internals or code architecture inside.", align="C", new_x=XPos.LMARGIN, new_y=YPos.NEXT)
    pdf.ln(10)
    pdf.set_font("Sans", "", 9)
    pdf.set_text_color(110, 110, 120)
    pdf.multi_cell(
        0,
        5.5,
        "In this manual: install once, tour the screen (including pasted blocks\n"
        "and the execution checklist), try practical use cases, clarifying\n"
        "questions, switch models and providers (including ChatGPT login),\n"
        "use agents with working directories and allowed-model roster, plan, todo, skills,\n"
        "tools with approvals, sessions, browser control, and settings.",
        align="C",
        new_x=XPos.LMARGIN, new_y=YPos.NEXT,
    )

    # How to use this manual
    pdf.add_page()
    h1(pdf, "How to use this manual")
    body(
        pdf,
        "Read chapters 1-3 to start. Keep chapters 4 and 14 nearby as a command "
        "reference. The Use cases pages after chapter 3 offer complete example workflows. "
        "Chapters 5-11 are task guides you can read when you need them: "
        "models, agents with working directories and allowed-model roster, planning, skills, tools with approvals and web, sessions, and phone/browser control.",
    )
    bullets(
        pdf,
        [
            "Words in `code style` are things you type, for example `/model` or `qcode --demo`.",
            "Figures are illustrative example screens. Your colors and sizes may differ slightly.",
            "The composer is a bordered box with the mode in the top border (PROMPT, STEER, QUEUE top-left; PLAN and SKILL PLAN show only as the right-side [PLAN]/[SKILL PLAN] badge), the input prompt, and right-aligned hints (send, steer, queue, cancel, Esc: review).",
            "Pickers show a Matches/Filter header or a Position/Options header with keyboard actions in the footer. Esc clears the active filter first and then goes back a level or leaves; Ctrl+C closes a command view immediately while agents keep working. In the composer, Ctrl+C cancels active work.",
        ],
    )
    tip(pdf, "Run qcode --demo for the interactive tour with automatic queued prompts. Use qcode --demo prompt with a quoted message for a one-shot text demo. Both use mocked tools and leave your workspace untouched.")

    # 1 Getting started
    h1(pdf, "1. Getting started")
    h2(pdf, "Install and first run")
    body(pdf, "qcode is one program you run in your terminal. Build it once, then start it in any project folder.")
    code(pdf, "# Build from source (needs Go 1.25+)\nmake build\n./bin/qcode")
    body(pdf, "The remaining shell examples assume qcode is on your PATH. From this source checkout, use ./bin/qcode instead. make build creates the binary but does not install it.")
    body(pdf, "Pick the assistant you want to use. Common choices are a local model (Ollama), a hosted model (OpenAI, Gemini, or OpenCode Go), or a ChatGPT subscription. Easiest is the interactive wizard (requires an interactive terminal): it writes your user config, backs up the old file, and validates on save.")
    code(
        pdf,
        "qcode setup\nqcode config check\nqcode --list-providers",
    )
    body(pdf, "qcode setup covers providers/models, API keys in 0600 key files, live model verification, theme, sandbox, interactive questions, and MCP servers. You can also configure manually:")
    code(
        pdf,
        "# Local model (default provider)\nollama pull qwen2.5-coder:7b\nqcode --model qwen2.5-coder:7b\n\n# Hosted model\n"
        "export OPENAI_API_KEY=...\nqcode --provider openai --model gpt-5\n\n# No setup interactive tour\nqcode --demo",
    )
    tip(pdf, "If you only want to learn the keys and screens, start with --demo. It runs a scripted tour with fake tools and queued prompts.")
    h2(pdf, "Update")
    body(pdf, "Use the shell command below to install the latest release. It is a qcode CLI command, not a slash command.")
    code(pdf, "qcode update\nqcode update --arch arm64\nqcode update --pre\nqcode update --help")
    body(pdf, "Without --pre only stable releases are considered; --pre also considers pre-releases such as release candidates. The command installs the latest release for the current operating system and chosen architecture.")
    h2(pdf, "Startup flags and environment")
    body(pdf, "qcode --help lists every flag supported by your installed binary. The most useful launch choices are workspace, model, thinking, step limit, context accounting, compaction, sandbox, networking, and one-shot output. Put startup flags before the prompt subcommand.")
    code(pdf, "qcode --cwd /path/to/project\nqcode --provider ollama --model qwen3:8b --thinking on prompt \"reply with OK\"\nqcode --max-steps 64 prompt \"explain this repository\"\nqcode --context-window 32768 prompt \"explain this repository\"\nqcode --disable-auto-compact\nqcode --sandbox --sandbox-command-path ~/.local/bin\nqcode --danger-skip-tls-verify prompt \"run the tests\"\nqcode --agent-timeout 90s prompt \"explain this repository\"\nqcode --json-events prompt \"run the tests\" 2>events.jsonl\nqcode --verbose prompt \"summarize this diff\" >answer.txt 2>trace.log\nqcode --list-providers\nqcode --provider openai --update-model-meta\nqcode --version")
    bullets(
        pdf,
        [
            "--cwd DIRECTORY selects the workspace for tools, skills, and saved-session lookup without changing your shell directory (default `.`).",
            "--provider, --model, --thinking, --base-url, and --api-key select the assistant (a built-in kind or a named instance such as --provider ollama-lab). Flags beat QCODE_PROVIDER, QCODE_MODEL, QCODE_THINKING, QCODE_BASE_URL, QCODE_API_KEY (or OLLAMA_API_KEY, OPENAI_API_KEY, GEMINI_API_KEY, GOOGLE_API_KEY fallbacks), which beat config.toml, which beats built-ins. There is no --interactive or --theme flag: set interactive and theme in config.toml or use /interactive and /theme.",
            "--max-steps N sets the per-request model-turn limit (default 32); /maxsteps shows or changes it later. --agent-timeout DURATION sets how long main waits for a batch of agent consultations including queue time (default 5m, for example 90s).",
            "--context-window N overrides terminal-agent context accounting for an unlisted model (0 means automatic); switching models clears it. --disable-auto-compact disables automatic summaries in terminal sessions; /compact stays available. One-shot runs use provider capacity and the built-in 80% threshold.",
            "--sandbox requests Linux bubblewrap isolation; --sandbox=false overrides config. Repeat --sandbox-command-path for each trusted executable directory (it replaces sandbox_command_paths). Check the startup notice to confirm isolation is active.",
            "--danger-skip-tls-verify disables certificate verification for qcode HTTP clients and supplies insecure-TLS settings to supported shell clients.",
            "--json-events emits JSON Lines trace, activity, and token-usage events and never waits for questions; answers stay on stdout. --verbose restores the human-readable trace and activity events on stderr (suppressed by default so the output is just the assistant text; warnings and errors still print); it cannot be combined with --json-events. --demo runs the offline scripted tour with mocked tools and skips configuration and saved sessions. --demo with a quoted prompt runs one text demo.",
            "--list-providers prints built-in providers and configured named instances with kind and setup status and exits. --update-model-meta refreshes cached thinking choices and context limits from Models.dev for --provider openai, gemini, or opencode-go (a named instance refreshes its kind) and exits; it does not update the binary or the bundled catalog.",
        ],
    )

    # 2 Tour
    h1(pdf, "2. Touring the terminal")
    body(
        pdf,
        "qcode fills the terminal but keeps your normal scrollback. Tabs sit at the top, "
        "with the latest received prompt highlighted directly beneath them. The transcript "
        "scrolls in the middle; pending work, the bordered composer, execution row, and single-line metrics bar stay at the bottom.",
    )
    figure(pdf, images["overview"], "Figure 1: Main screen. The highlighted prompt stays below the tabs; pending steering and queued tasks appear above the bordered composer, execution row, and metrics bar.")
    h2(pdf, "What you see")
    bullets(
        pdf,
        [
            "Tabs: `main` is always there. Extra agents appear as new tabs (up to 20 total).",
            "Latest prompt: a star marks up to three highlighted lines beneath the tabs. It changes when a task starts or steering is delivered. Pending input does not change it; completion keeps it, /clear and /new clear it, and /resume restores it. Small windows show fewer lines.",
            "Transcript: streamed answers with Markdown, tables, and compact tool activity like `Editing main.go (⠋)` while running, then a metadata-only completion summary such as `Edited a.go (+2 -1) · 2 edits` or `Shell · go test · 3.4s · 2 files` (counts, durations, and changed files, never file content; expanded details keep a running shell command's full text visible), with elapsed time like `▸ Thought for 3s`, and `▸ Shell · git status, git diff`. Your submitted prompts also render inline Markdown here like answers (inline code, bold, italic, strikethrough, and links styled, markers consumed; the accent `│` bar (one blank line before and after, repeated on wrapped rows) and line breaks stay, heading/list/fence lines stay literal, and registered slash commands do not appear in the transcript at all (only their output does) — the pinned strip above stays literal). Parallel local read or write batches render under one `▸ Parallel (N calls)` row with indented tree-branch rows grouped by tool type across the batch, for example `└─ Read a.txt, b.txt` (up to four distinct targets, then an ellipsis); expanded details keep each call as its own indented tree-branch row under `✓ Parallel (N calls)`. Press Ctrl+O to expand retained thinking, actions, output previews, and diffs. One blank separator row sits between each pair of visible regions (pinned prompt, transcript, pending prompts, suggestions, Steer/Queued blocks, composer); very small terminals keep minimum output visible and omit separators that would hide content.",
            "Execution row: Ready idle, animated spinner plus Working, Thinking, Waiting for model, or Generating response with elapsed time and queue depth, Waiting for user input for approvals/questions, plus terminal states (Completed, Cancelled, Error). The model and thinking level sit on the right and hide independently; scrolling history replaces the row with a paused hint until Page Down resumes live output.",
            "Pending area: shows the current steer separately from FIFO tasks.",
            "Todo panel: a live `Todo done/total` checklist sits above the steer/queue area while multi-step work is incomplete (`[ ]` todo, half-circle doing, `[x]` done). Alt+T expands it; Esc collapses; /todo show reviews it any time. On very short terminals the panel can shrink to its header row until more room is available.",
            "Composer: rounded border with the mode (PROMPT, STEER, QUEUE) top-left, capability and mode tags top-right ([AR], [REMOTE]/[RMT], [INTERACTIVE]/[INT], [PLAN]/[SKILL PLAN]), prompt symbol, and right-aligned hints. In Plan and Skill Plan modes the idle title stays PROMPT and the [PLAN]/[SKILL PLAN] badge is the sole mode indicator (hideable via /statusline hide mode; while busy the title is STEER/QUEUE). Placeholders read Ask anything..., Guide the current task..., or Add another task.... You can keep typing while work runs.",
            "Metrics bar: single line with provider, workspace, CTX meter and percent, STEP n/max, and input/output/total token counts. Thinking shows the effective level, including the provider default when you omit it; capabilities ([AR], [REMOTE], [INTERACTIVE]) live in the composer border, not the metrics bar. Once the full row would exceed 80% of the width, the workspace shortens to its last two folders with the root/home prefix preserved (for example ~/.../projects/qcode); further narrowing reduces CTX to a percentage and collapses tokens to their total before hiding fields. Hide parts with /statusline.",
            "Pastes: long pastes into a non-empty draft stay together as one `[head ... (hide N characters) ... tail]` block (100+ characters or more than 3 lines; one trailing newline does not count as a line). A paste into an empty prompt stays inline. Short pastes stay inline and editable. Pasting never submits: press Enter to submit the full draft. Type before or after a collapsed block; Left/Right moves across it as a whole, Backspace/Delete removes the whole block. To attach an image instead, press Ctrl+V or type `/paste` (or `/paste path/to/image.png`), repeat for more images, and press Backspace at the start of the draft to remove the last one; a vision-capable model can then inspect it.",
        ],
    )
    if pdf.will_page_break(85):
        pdf.add_page()
    h2(pdf, "Keys you will use daily")
    bullets(
        pdf,
        [
            "Type `/` to see up to five matching commands. Type more to filter, Tab to complete the first match, Esc to close. When the filter narrows to one command, its first-argument subcommands appear indented below it; Tab completes the highlighted subcommand.",
            "Pickers show Matches/Filter or Position/Options headers with actions in the footer. Type to filter, move with Up/Down and PgUp/PgDn, and confirm with Enter. Esc clears the active filter first and then goes back or leaves; Ctrl+C cancels immediately.",
            "Long drafts wrap upward inside the composer at word boundaries, with each continuation row indented under the prompt label; only words longer than the remaining width split across rows.",
            "Left/Right edits input. At the bottom of output, Home/End move to input ends. Ctrl+Left/Right (or Alt+Left/Right, Alt+B/F) jumps by word; Ctrl+W deletes a word; Ctrl+A/E moves to input ends.",
            "PageUp/PageDown scrolls history with two overlapping rows of context, even while the agent works. Scrolling pauses the live view; PageDown to the bottom resumes it. While paused, Up/Down moves one row for fine reading; it edits the draft again once the live view resumes.",
            "Press Up/Down at an empty prompt to recall earlier input and return to your unfinished draft.",
            "When the view is above the bottom, Home/End jump to oldest/latest output. At the bottom they edit the prompt again. Browser text fields keep editing keys.",
            "Alt+Q opens pending work. Up/Down selects, PgUp/PgDn scrolls, Delete removes, and Esc closes.",
            "Ctrl+O expands the selected tab's retained history (thinking, actions, output previews, diffs); press again to collapse. It works while running and after completion, per tab/viewer.",
            "Ctrl+C in the composer cancels the running prompt; the next queued prompt can start. In a command view or picker, it closes the view while agents keep working; it also cancels a running /bash command without exiting qcode.",
        ],
    )
    bullets(
        pdf,
        [
            "NO_COLOR=1 disables colors; QCODE_ASCII=1 uses ASCII glyphs.",
        ],
    )

    # 3 Asking
    h1(pdf, "3. Asking, queueing, and history")
    body(pdf, "Type a request and press Enter. While one request runs, you can type the next one. Enter steers the current task; Tab queues a separate task. Steering waits for a response or tool, replaces pending steering, and withdraws unanswered interactions.")
    body(pdf, "The pending panel separates Steer from Queued tasks with tree connectors. Use Alt+Q to expand it, Up/Down to select, Delete to remove an undelivered item, and Esc or Alt+Q to return to typing. Once steering starts replanning, it cannot be removed. Completed tool changes remain in place when you steer or cancel.")
    bullets(
        pdf,
        [
            "One prompt runs at a time per agent. Other agents are not blocked.",
            "The tab and task line show the queued task count.",
            "The newest pending steer replaces earlier pending steering. If the task ends before your steer is accepted, qcode rejects it and keeps the draft. Cancellation or failure drops undelivered steers; queued tasks still continue.",
            "Tab still completes matching slash commands. During manual /compact, Enter cannot steer and keeps your draft; Tab can queue a separate task.",
            "When qcode requests two or more independent local reads (read, list, search, or view_image) in one response, it can run up to four at once by default and returns the results in request order. Mixed turns and turns needing per-action review stay sequential. A steer before the batch commits discards the staged results and replans; see Tools for the batch-release review. A response with only write/edit calls to independent files can run as a parallel write batch instead (see Tools).",
            "Use `/history` to find an old prompt. Pick one to re-read its final answer.",
            "Use `/new` to clear the active tab's conversation, latest prompt, usage, and plans; it restores web tools to on outside the sandbox and off inside it, removes added directory grants, and resets the working directory to launch. Models, selected skills, and the questions toggle stay.",
            "Use `/compact` to summarize old context, or `/compact show` to inspect the compacted context (system + summary + recent tail) in a history-style debug view. Automatic compaction starts at 80% use when capacity is known; change auto_compact_threshold or disable_auto_compact in config.toml. During manual /compact, Enter cannot steer and keeps your draft.",
        ],
    )
    tip(pdf, "Example: submit `fix the login timeout` with Enter. While it runs, submit `preserve the existing API` with Enter to steer it, or `run the login tests after the fix` with Tab to queue a separate task.")
    if pdf.will_page_break(125):
        pdf.add_page()
    h2(pdf, "When qcode asks you back (/interactive)")
    body(
        pdf,
        "Normal work can pause to ask one focused question when an ambiguity would otherwise "
        "need several broad searches. Turn this on per agent with `/interactive on`, off with "
        "`/interactive off`, or check the setting with `/interactive`. It is off by default. "
        "Add `interactive = true` to config.toml to enable it for new terminal sessions.",
    )
    figure(pdf, images["interactive"], "Figure 2: A clarifying question in a temporary panel. Up/Down or a number selects, Enter confirms, Other opens free text. At most 3 questions per prompt.")
    bullets(
        pdf,
        [
            "The question replaces the composer in a temporary panel while the transcript stays visible and the half-typed draft is kept for when it closes. One question at a time with 2-6 suggested choices: Up/Down or a number selects, Enter confirms, and Other opens free-text editing. You can always type a custom answer. If choices are missing, qcode requests up to two retries before accepting free text. At most 3 distinct questions per submitted prompt. Question text and answer summaries stay out of the transcript.",
            "Your answer becomes context for that agent and is included in saved sessions.",
            "The composer border shows [INTERACTIVE] while enabled ([INT] when narrow). Your half-typed draft is saved and restored around the question.",
            "/interactive on|off saves the default for future terminal sessions from any agent tab. Each existing or resumed tab keeps its own setting; demo changes stay session-only.",
            "Esc defers a question and opens the composer; Esc returns to it. A steer withdraws unanswered interactions. Ctrl+C cancels active work. The browser can also answer.",
            "One-shot prompts, piped input, non-terminal runs, and --json-events never wait; qcode just proceeds with available context.",
        ],
    )
    tip(pdf, "Turn it on when tasks are ambiguous (which database, which scope). Leave it off for strict hands-off runs.")

    # Practical recipes keep existing chapter numbers stable.
    pdf.add_page()
    h1(pdf, "Use cases: understand and fix")
    body(pdf, "These are example requests, not built-in commands. Replace paths, commands, and symptoms with those from your project. Review the resulting files and command output before accepting a change.")
    h2(pdf, "Understand an unfamiliar repository")
    body(pdf, "Goal: find the entry points and learn how to run the project before making changes.")
    numbered(pdf, [
        "Start qcode in the project folder and submit the example below.",
        "Ask a follow-up about the part you need to change. Use /history to revisit the explanation.",
        "Check the cited files and confirm the suggested commands against the project's README.",
    ])
    code(pdf, "Explain this repository without changing files. Identify the\nentry points, how to run it, and how to run its tests. Cite the\nfiles you used, and list anything you could not confirm.")
    body(pdf, "Result to look for: a file-grounded starting guide with clear run and test commands, plus open questions.")
    h2(pdf, "Fix a bug and queue the next step")
    body(pdf, "Goal: reproduce a specific failure, make a focused fix, and check the result.")
    numbered(pdf, [
        "Use /interactive on if expected behavior needs clarification; then describe the failure and a reproduction command.",
        "While the fix runs, press Tab to queue the follow-up below. It waits in the active agent's FIFO queue.",
        "Review the diff with /diff and inspect test output. Ask for an explanation if the checks fail.",
    ])
    code(pdf, "Fix the login timeout: retry once after a temporary network\nfailure, but never retry invalid credentials. Reproduce it\nwith the login tests before changing the handler.\n\n# Press Tab to queue while the first request is running:\nRun the login tests after the fix and summarize the results.")
    body(pdf, "Result to look for: a small diff and observed test results, with any remaining failure stated explicitly.")

    pdf.add_page()
    h1(pdf, "Use cases: plan and divide work")
    h2(pdf, "Plan a change before editing")
    body(pdf, "Goal: settle scope and review the approach before implementation.")
    numbered(pdf, [
        "On an idle agent, enter /plan and describe the change below.",
        "Answer the design questions, review the proposal, and request revisions if needed.",
        "Choose Start implementation only when ready. Implementation starts fresh from the submitted plan, so make sure the plan is self-contained first.",
    ])
    code(pdf, "/plan Plan pagination for the search results. Inspect the current\nAPI and UI, identify compatibility concerns, and propose\nacceptance checks before changing files.")
    body(pdf, "Result to look for: an agreed plan followed by changes that meet its acceptance checks.")
    h2(pdf, "Use independent agents for implementation and investigation")
    body(pdf, "Goal: keep a focused implementation moving while another tab investigates a separate question.")
    numbered(pdf, [
        "Give main the implementation task. Use /agent new to pick a model for a helper; rename its displayed ID with /agent rename <id> review-tests.",
        "In the helper tab, ask for a read-only review of relevant tests and missing edge cases. Switch tabs with Ctrl+PageUp/PageDown.",
        "Bring the helper's findings back to main, request the needed checks, and review the combined result.",
    ])
    code(pdf, "# Main prompt:\nAdd the agreed pagination behavior to the search endpoint.\n\n# Helper prompt:\nRead the search tests without changing files. Identify\nmissing pagination edge cases and report the file locations.")
    tip(pdf, "Agents share the workspace. Give them distinct responsibilities; avoid asking two tabs to edit the same files at once. Each tab has its own history and queue.")

    pdf.add_page()
    h1(pdf, "Use cases: reuse and continue")
    h2(pdf, "Turn a repeated review into a skill")
    body(pdf, "Goal: make a repeatable checklist available in future work.")
    numbered(pdf, [
        "Start /skillplan with the example below and answer questions about scope, inputs, and validation.",
        "Review the draft and ask for edits until it describes your workflow.",
        "Choose Create skill to write the reviewed skill, then use /skill to enable it.",
    ])
    code(pdf, "/skillplan Create a database migration review checklist.\nCheck rollback behavior, existing data compatibility,\nand validation commands. Report risks with file references.")
    body(pdf, "Result to look for: an enabled, reusable skill whose instructions and completion checks you have reviewed.")
    h2(pdf, "Resume work and share its outcome")
    body(pdf, "Goal: continue a saved conversation and produce a readable handoff.")
    numbered(pdf, [
        "Return to the same project folder, start qcode, and use /resume to choose the saved session.",
        "Use /history to find the last completed answer. Ask for current status and remaining work before continuing; interrupted tools are not rerun automatically.",
        "Use /export pretty for a shareable HTML conversation, or /export raw when the handoff needs detailed activity.",
    ])
    code(pdf, "/resume\nSummarize the completed changes and remaining work. Verify\nthe current files before continuing the unfinished task.\n/export pretty")
    tip(pdf, "To continue from a phone on a trusted network, use /remote and redeem the QR link. The browser controls the same live session; its /export downloads the HTML. Close the connection when finished.")

    # 4 Commands
    h1(pdf, "4. Slash commands at a glance")
    body(pdf, "Type `/help` to list commands or `/help <name>` for one command. The leading `/` is optional in the name. Agent, skill, plan, remote, model, tool, and interactive commands are covered in their chapters below.")
    figure(pdf, images["slash"], "Figure 3: /help lists commands. Typing /mo filters the suggestions to /model; Tab completes the first match.")
    body(pdf, "Keep typing and the list filters itself. When only one command still matches, its first-argument subcommands appear indented beneath it (for example `/agent` shows new, list, switch, rename, cancel, close, and allow-models); keep typing to narrow them, then press Tab to complete the highlighted subcommand.")
    tip(pdf, "Type `/agent` and pause: the indented rows are completable subcommands. `/agent al` narrows to allow-models; Tab finishes it.")
    cmd_table(
        pdf,
        [
            ("/help", "List commands or explain one command."),
            ("/bash <cmd>", "Run a shell command in the active agent's environment."),
            ("/model [id] [thinking]", "Switch model by name only (+ thinking)."),
            ("/tool [name on|off]", "Choose file, shell, image, skill, web, directory tools."),
            ("/usage", "Styled token-usage report (context, tokens, cache, recent requests) for the active agent."),
            ("/new", "Start a fresh conversation for the active agent."),
            ("/resume [session-id]", "Preview, rename, pin, delete, or continue saved sessions in this workspace."),
            ("/sessions", "Manage saved sessions in any workspace (terminal-only)."),
            ("/clear", "Clear the visible conversation and redraw the header."),
            ("/coffee", "Thank-you note with donation links: Ko-fi (outside Taiwan) and Portaly (Taiwan only); takes no arguments."),
            ("/history", "Browse completed prompts and responses."),
            ("/memo [text]", "Save a scratchpad memo or manage memos; put-to-prompt fills input."),
            ("/diff [N]", "Open saved diff N in a panel; omit N for latest. Left/Right steps between files."),
            ("/dirs ...", "List or manage this agent's working directories (add/remove/clear)."),
            ("/paste [image path]", "Attach a clipboard or named image for a vision model."),
            ("/verbose", "Show or hide detailed action traces."),
            ("/parallel [count]", "Show or save concurrent calls per local batch (default 4)."),
            ("/maxsteps [N]", "Show or change the model-turn limit."),
            ("/statusline", "Show, hide, or reset bottom-panel parts."),
            ("/theme", "Preview, apply, and save a terminal color theme."),
            ("/compact [show]", "Summarize old context; show inspects the compacted context."),
            ("/export", "Export conversations or full transcript as HTML."),
            ("/provider [name]", "Switch the active idle tab without restarting (kinds and named instances); terminal-only."),
            ("/autoreview ...", "Toggle automatic code review, pick the reviewer, or set the run limit."),
            ("/todo show", "Review the live execution checklist; Alt+T expands it."),
            ("/agent ...", "Create, list, switch, rename, cancel, or close agent tabs."),
            ("/skill [...]", "Pick reusable skills; Space cycles off/lazy/always-load."),
            ("/plan ...", "Enter read-only planning with an optional request."),
            ("/interactive ...", "Toggle clarifying questions (temporary panel) for normal work."),
            ("/skillplan ...", "Guided review-first skill creation."),
            ("/remote", "Control the live session from a browser."),
            ("/quit, /exit", "Save the session and exit qcode."),
        ],
    )
    h2(pdf, "Compacted context inspector")
    body(pdf, "After a manual or automatic compaction, the terminal hints `Type /compact show to inspect the compacted context.` Use `/compact show` to open a history-style debug view with the compacted conversation (system prompt + summary + recent tail). It is read-only and helps you check what was kept before continuing.")
    h2(pdf, "Diff previews")
    body(pdf, "When qcode writes or edits a file you see a short numbered 10-line preview with added and removed lines. Use `/diff` to open the latest saved diff or `/diff N` to open saved diff N in a temporary report panel; Left/Right (or Alt+Left/Alt+Right) steps between saved diffs, and Esc, Enter, q, or Ctrl+C closes it without interrupting running work. Successive edits to the same file merge into that file's single diff, so stepping moves between files rather than individual edits. In the browser remote and other non-fixed views, `/diff` instead expands the diff in the transcript. Press Ctrl+O to expand retained thinking, actions, output previews, and diffs in place. The model still receives plain text.")
    figure(pdf, images["diff"], "Figure 4: Numbered change preview (open it with /diff in a panel) plus /export pretty saving a readable HTML copy.")
    h2(pdf, "Exports")
    bullets(
        pdf,
        [
            "`/export` or `/export pretty`: one tab per agent, prompt cards that reveal answers. Best for sharing and reading.",
            "`/export raw`: full styled transcript including tool activity, thinking, errors, and diffs.",
            "In a pretty export, Show detailed tool events reveals concise activity beside each exchange; it starts unchecked.",
            "Files are saved as `qcode-session-<mode>-<timestamp>.html` with subsecond precision. Custom output paths are not accepted.",
            "Terminal exports write in the workspace; browser exports download the same HTML without writing a host file.",
        ],
    )
    h2(pdf, "Automatic code review (/autoreview)")
    body(pdf, "Run `/autoreview on` from the main tab to review file-changing work automatically; `/autoreview off` disables it and bare `/autoreview` opens the reviewer provider/model picker. `/autoreview runs [n]` shows or sets the maximum reviewer passes per change (1-10, default 3). The picker lists every configured provider and bypasses /agent allow-models. While on, an `AR` badge shows first in the composer border and the toggle, reviewer, and run limit persist like /interactive.")
    bullets(
        pdf,
        [
            "After main goes fully idle with an empty queue, a reusable `review` tab runs only when main actually changed files, including delegated edits attributed to main. Read-only answers never trigger a review.",
            "The reviewer is read-only plus shell for diffs: it self-serves `git diff` when available, otherwise it uses main's summary plus the changed files. Main judges the free-form verdict, applies a fix, then another review runs until the configured run limit (default 3) is reached.",
            "To skip one answer, start the final response with `[skip review]` (also `[no review]`, `no review needed`, `no review required`, or `no code review needed`). Configure defaults with `autoreview`, `autoreview_provider`, `autoreview_model`, and `autoreview_runs` in config.toml.",
        ],
    )

    # 5 Models
    h1(pdf, "5. Choosing models and providers")
    body(pdf, "Use `/model` to switch the assistant for the current tab. The list shows model names from your current provider only, with no provider suffix. The header shows Matches with a Filter row; type to filter, move with Up/Down and PgUp/PgDn, Enter to pick. Esc clears the filter first and then leaves; Ctrl+C cancels immediately. You can also run `/model <id> [thinking]` directly. Some models ask a second question for thinking level with a Position/Options header; Esc returns to the model list and Ctrl+C cancels.")
    figure(pdf, images["model"], "Figure 5: /model picker with Matches/Filter headers. Model names only; the list comes from the current provider. An optional thinking level follows when the model offers one (for example off/low/medium/high/max; other models offer on, none, minimal, or xhigh). Choices depend on the model.")
    h2(pdf, "Providers you can use")
    bullets(
        pdf,
        [
            "Ollama (local default): pull a model first, then `qcode --model qwen2.5-coder:7b`. Thinking-capable models show a second picker from Ollama `/api/show` metadata (for example off/on for toggle models, or low/medium/high where advertised; a `thinking` capability without values offers off/on as think:false/true).",
            "Ollama Cloud (hosted, no local daemon): `export OLLAMA_API_KEY=...` then `qcode --provider ollama-cloud --model <model>`. A model is required — there is no default.",
            "OpenAI-compatible: `export OPENAI_API_KEY=...` then `qcode --provider openai --model gpt-5`. Thinking uses reasoning effort where the model offers it.",
            "Gemini (Google's native Gemini API by default; an OpenAI-compatible proxy uses the chat-completions wire): `export GEMINI_API_KEY=...` then `qcode --provider gemini --model gemini-3-flash-preview`. `GOOGLE_API_KEY` also works as a fallback. Thinking levels are exact-model specific (for example low/medium/high); the execution row shows the effective level. Newer Gemini 4 models include `gemini-4-neon` (low/medium/high/xhigh, default high) and `gemini-helium` (minimal/low/medium/high/xhigh, default high).",
            "Named instances for extra endpoints: add `[providers.ollama-lab]` with `type = \"ollama\"` plus its own `base_url` (and credentials when it is a different service), then select it with `qcode --provider ollama-lab` or `/provider ollama-lab`. Omitted fields inherit the built-in profile; `qcode --list-providers` shows instance names, kinds, and setup status.",
            "OpenCode Go: `export QCODE_API_KEY=...` then `qcode --provider opencode-go --model kimi-k3`. qcode reads each model's advertised wire protocol (Responses, Chat Completions, or Messages) from the endpoint's own model catalog, so no per-model protocol setting is needed. Options vary per model. Known models may offer off, on, none, minimal, low, medium, high, xhigh, or max; the set is model-specific. With no setting, qcode preserves the provider default and omits optional thinking fields.",

            "ChatGPT subscription: In qcode setup, open Providers & Models -> chatgpt -> Configure credentials & endpoint. Approve in the browser to save the OAuth file (0600), then run `qcode --provider chatgpt --model gpt-5.6-codex`. Requests use the SIWC Responses endpoint with store:false; thinking levels are model-specific (typically low/medium/high/xhigh; GPT-6-class models also offer max and ultra) and map to Responses reasoning effort.",
            "Use `/provider` (or `/provider openai`, `/provider gemini`, `/provider ollama-lab`) to switch an idle tab without restarting; unconfigured providers are dimmed and cannot be chosen. Main-tab switches save the default; workers stay local. History is kept with a `/new` warning; browser provider commands are rejected. Keep separate endpoints/keys with [providers.<name>] connection profiles or named instances with a `type` field.",            "Flags can also come from QCODE_PROVIDER, QCODE_MODEL, QCODE_THINKING, QCODE_BASE_URL, QCODE_API_KEY, OLLAMA_API_KEY, OPENAI_API_KEY, GEMINI_API_KEY, or GOOGLE_API_KEY.",
        ],
    )
    code(pdf, "qcode --provider ollama --model qwen3:8b --thinking on prompt \"reply with OK\"\nqcode --provider gemini --model gemini-3-flash-preview --thinking high prompt \"reply with OK\"\nqcode --provider ollama-lab --model qwen2.5-coder:32b prompt \"reply with OK\"\nqcode --provider opencode-go --model deepseek-v4-flash --thinking high prompt \"reply with OK\"\nqcode setup\nqcode --provider chatgpt --model gpt-5.6-codex prompt \"explain this repository\"")
    bullets(
        pdf,
        [
            "Switching to a model that uses a different backend (wire protocol) than the previous model — including a different protocol on the same provider — keeps your history and warns that the next request may fail; run `/new` to start fresh if it does. A same-backend switch applies silently. A failed or unsupported explicit level fails before any model request.",
            "If a saved thinking level is no longer offered by the selected model (for example after switching Ollama models), qcode drops it for the model default and warns: below the header logo in the terminal, or on stderr in one-shot runs. An explicit `--thinking` level the model does not advertise can fail startup instead of falling back.",
            "New agent tabs label the effective thinking level as [THINK level]: your explicit choice wins, otherwise the provider default (for example high) is shown instead of hiding the segment.",
            "OpenAI, Gemini, and OpenCode Go read thinking choices and context limits from the public Models.dev catalog, cached under your cache directory (openai-model-meta-v1.json, gemini-model-meta-v1.json, opencode-go-model-meta-v1.json). Snapshots older than a day refresh automatically on the next load; refresh sooner with qcode --provider openai --update-model-meta, qcode --provider gemini --update-model-meta, or qcode --provider opencode-go --update-model-meta (a named instance refreshes its kind). A failed first fetch runs without selectable thinking; a failed refresh keeps the last valid cache. Custom --base-url endpoints do not load Models.dev metadata; qcode instead reads the wire protocol, thinking options, and context limit from the gateway's own model catalog.",
            "Ollama discovers thinking support at runtime from local model metadata and sends it through its native think field. Unknown model IDs stay usable but omit optional thinking fields.",
            "Vision-capable models can inspect PNG, JPEG, WEBP, and GIF files inside the workspace (20 MiB each) when you name the image; the agent loads it with view_image through the active provider. The model and endpoint must support image input. You can also attach images directly with Ctrl+V or `/paste [path]` (see Pastes in chapter 2).",
        ],
    )
    tip(pdf, "On `main`, /model and /maxsteps remember your choice. Other tabs, demo, one-shot, and piped runs keep changes for that session only.")
    h2(pdf, "One-shot and demo")
    code(pdf, "qcode prompt \"explain this repository\"\nqcode prompt \"explain this repository\" | other-harness\nqcode --verbose prompt \"explain this repository\"\nqcode --json-events prompt \"run the tests\" 2>events.jsonl\nprintf '%s\\n' 'explain this repository' | qcode prompt\nqcode --demo prompt \"show me how qcode works\"")
    body(pdf, "Put flags before the prompt subcommand. Quote the message as one argument or pipe nonempty text to qcode prompt. Answers use stdout; trace and activity events are suppressed by default, so the output is just the assistant text and is safe to pipe into other tools even if they capture stderr; pass --verbose to print those events on stderr (warnings and errors always print). One-shot and piped runs never wait for questions or directory approvals and do not save sessions. Configured skill autoloading still applies. With --json-events, each completion also emits a usage event with provider, model, per-completion usage (null when unavailable), and session totals. Demo tools are mocked; /export still writes a file. qcode --demo starts the automatic interactive showcase.")

    # 6 Agents
    h1(pdf, "6. Working with multiple agents")
    body(pdf, "Use extra agents to do independent jobs at the same time, for example one writing code while another reads tests. Each tab keeps its own history, draft, queue, model, and tool choices.")
    figure(pdf, images["agents"], "Figure 6: /agent list with a Position header. Enter switches to the highlighted agent; Esc leaves and Ctrl+C cancels.")
    cmd_table(
        pdf,
        [
            ("/agent", "Create an agent (same as /agent new)."),
            ("/agent new [model]", "Create an agent, optionally with a model ID."),
            ("/agent list", "Pick and switch with Up/Down + Enter."),
            ("/agent switch <id>", "Jump directly to one agent."),
            ("/agent rename <id> <name>", "Give an agent a new display name."),
            ("/agent cancel <id>", "Stop that agent's current work."),
            ("/agent close <id>", "Cancel work and close the tab after the run exits (--yes skips confirm)."),
            ("/agent allow-models", "Curate which models main may use for helpers."),
            ("/agent allow-models list", "Show the cross-provider roster (optional provider filter)."),
            ("/agent allow-models clear", "Clear current provider; use clear --all for the complete roster."),
        ],
    )
    bullets(
        pdf,
        [
            "Switch with Ctrl+PageUp/PageDown (Alt+, and Alt+. also work).",
            "Ask the main agent to split work and it can coordinate helpers; you can also create tabs yourself with /agent.",
            "/agent and /agent new open the current provider's model picker. /agent new <model> takes a model ID, then /agent rename <id> <name> sets its display name.",
            "Queues are per agent (up to 16 waiting each). A slow helper never blocks `main`.",
            "Each agent has its own working directory, starting at the launch workspace (--cwd), and can register several more with /dirs (see chapter 9). Use the change_directory tool (ask for packages/server) to select another existing directory; relative paths resolve against that agent\u2019s current directory and symlinks resolve to their canonical destination. The metrics-bar workspace updates during the task; other agents and qcode keep their own directories. Helpers created by main inherit its provider/endpoint, tools, skills, directory grants, working directory, and step limit; an omitted model inherits main\u2019s model and an omitted thinking_level uses the provider default (never main\u2019s level).",
            "Ask main to wait for helpers with a consultation deadline: --agent-timeout 90s (default 5m) is shared by the batch including queue time. Completed replies are kept; failed or expired consultations are reported and skipped. This applies to main\u2019s consult_agents coordination, not ordinary prompts or background delegate_task work.",
            "Curate helper models with /agent allow-models: choose a provider, filter models, cycle roles with Space, and Enter to save that provider and return. Esc cancels the current edit. list shows all providers; clear defaults to the current provider; clear --all clears everything. Main-tab saves persist; worker edits stay session-only. A nonempty roster restricts main to its provider/model pairs. An empty roster uses main's current provider/model. Unavailable curated backends report errors without fallback.",
            "When a roster exists, main picks by hardness before creating a helper: hard uses smart with the high end of its thinking_levels, routine uses balanced with the default, trivial uses cheap with a low level or omitted. Main decides thinking_level at creation time from live capability data; an unsupported level fails creation with no child.",
            "When main delegates a task (create_agent with task or delegate_task), its current run ends after accepting the assignment and the helper continues in its tab. When the helper finishes, main receives an automatic callback with the full result or error and reacts to it; burst completions coalesce into one pending callback. Use search_agent_work or consult_agents for details instead of polling list_agents. Full recorded findings remain searchable after closing a helper or using /new.",
            "Main can use close_agent with one agent_id in normal execution mode. Closure returns immediately without ending main's turn. Pending tasks, steering, and interactions are cancelled; a running helper shows closing until its run exits and still counts toward the agent limit. The selected closed tab returns to main. Closing helpers are excluded from saved resumable tabs; recorded work remains searchable and exportable.",
        ],
    )

    # 7 Plan
    h1(pdf, "7. Planning before coding")
    body(pdf, "Plan mode investigates without changing files. Enter it while idle, let qcode study the code, answer any design questions, review the submitted plan, then build it.")
    figure(pdf, images["plan"], "Figure 7: Plan mode. Choose how to proceed when the plan is ready.")
    numbered(
        pdf,
        [
            "Type `/plan` to enter. The composer border shows the `[PLAN]` badge (hideable via `/statusline hide mode`).",
            "Describe the task. Expect question rounds until the spec is clear: goals and scope, what is out of scope, affected files, visible behavior or API changes, data and compatibility, edge cases, validation, and rollout. qcode requests 2-6 choices per question and allows two retries before falling back to free text. You can always type a custom answer. You can expect follow-ups when an answer leaves an important ambiguity.",
            "Use `/plan <request>` to enter and send your request together. All text after the command is part of the request.",
            "When the plan is ready, choose Start implementation, select a provider and model first, or stay in Plan mode to request revisions. Enter defaults to staying. Press v in the decision panel to review the plan in the bottom panel and return to the menu; in Plan mode, Alt+P reopens a saved plan. There is no new command for this. Implementation clears the previous conversation and todo list while keeping the saved plan, workspace, tool settings, usage totals, and terminal scrollback.",
        ],
    )
    bullets(
        pdf,
        [
            "Plan mode only advertises inspection tools (read, list, search, view_image, skills, and explicitly enabled web tools). Mutation, shell execution, extra directory grants, and sub-agent delegation are rejected at the tool boundary. Asking beats guessing: the agent inspects what is cheap to find, then asks in rounds with 2-6 suggested choices per question.",
            "Earlier plan revisions stay visible while you are planning, but only the latest submitted plan is used for the implementation handoff. Because execution clears prior history, that submitted plan should carry all necessary context, decisions, file paths, and assumptions on its own.",
            "A multi-question round keeps progress in a temporary panel below the transcript and waits for a final confirmation review step before submitting. Use /back and /next (or Alt+Left/Alt+Right) and /1../8 to revisit and re-answer earlier questions; the current answer is shown and Enter keeps it. On the review step, confirm [Y/n] (Enter or y submits, n or /back revises, /done submits). Esc/tab deferral preserves collected answers.",
            "If a custom reply asks for clarification, the explanation reaches you before any re-ask: a questionnaire sent in the same turn as the explanation is held back once. Actions the agent batches after a questionnaire wait until your answers have been processed. Planning questions always arrive through the questionnaire — a question left in plain text is sent back once, and a repeated plain-text question ends the planning request with an error.",
        ],
    )
    tip(pdf, "`/new` clears the saved plan. Plan commands need an idle agent with no running or queued work. Answer each question round; a vague answer earns a focused follow-up before qcode submits the plan.")
    h2(pdf, "Execution checklist (/todo)")
    body(pdf, "For multi-step implementation the model keeps one execution checklist per agent tab with todo_add, todo_update, and todo_done. It is separate from /plan: plans are one-shot handoffs, while the todo list is updated while building. Every new prompt starts with an empty checklist, including follow-ups. Steering during a run keeps the active list. Sub-agents keep their own lists; starting implementation clears any pre-plan todo list along with old conversation history, and /new clears both.")
    figure(pdf, images["todo"], "Figure 7b: Live Todo panel above the steer/queue area. Alt+T expands it; /todo show reviews the latest checklist.")
    bullets(
        pdf,
        [
            "A live `Todo done/total` panel sits above the steer/queue area while work is incomplete ([ ] todo, half-circle doing, [x] done). Collapsed it shows up to three items, preferring unfinished ones in creation order (the most recently finished backfill the remaining slots with their [x] marker); it shrinks to the header row alone when the terminal is too short. Alt+T expands all rows in creation order and Esc collapses.",
            "Use `/todo show` to open the latest checklist in a scrollable view at any time. The terminal archives finished lists on completion and unfinished lists when the next prompt starts.",
            "Titles are one line (20 items max); the model should only call todo tools when the list changes, not every turn. Todo tools are unavailable in Plan and Skill Plan modes.",
        ],
    )

    # 8 Skills
    h1(pdf, "8. Skills and SkillPlan")
    h2(pdf, "Using skills")
    body(pdf, "Skills are reusable instruction bundles, for example a team review checklist. Turn them on per tab with `/skill`. Lazy skills initially add only names and summaries to context; the agent loads the full SKILL.md when needed. Always-loaded skills inject the full SKILL.md eagerly. You can also run `/skill name1,name2` directly, `/skill name!` for always-load, or `/skill none` to clear them.")
    bullets(
        pdf,
        [
            "Type `/skill` to see names plus one-line summaries, sizes, and autoload badges. The header shows Matches with a Filter row plus lazy/always counts and a stacked context bar (always vs catalog over base + always + catalog). Type to filter, Up/Down or PgUp/PgDn to move, Space to cycle off -> lazy ([x]) -> always ([*]), Enter to apply. Esc clears the filter first and then leaves; Ctrl+C cancels immediately.",
            "Your account, workspace, and configured folders can each provide skills.",
            "New files appear in `/skill` without restarting.",
            "The source repository's docs/skills collection is optional. Add its absolute directory to [skills] paths in config.toml, or copy a chosen folder into a built-in root; release binaries do not bundle these files.",
            "Use [skills] autoload_paths (lazy) or [[skills.autoload]] with always_load = true to select every valid skill in a directory for new runs, including one-shot and piped prompts. /skill on main also saves [skills] selected/selected_always in the user config for new runs. Resumed tabs retain their saved selection, including always-load flags.",
            "The bundled collection includes bounded-verification (stop re-checking once no unresolved fact could change the answer), pdf-read (parse, chunk, retrieve, and reason over long PDFs), and skill-creator (turn a workflow brief into a focused SKILL.md). Enable any of them with /skill after adding the collection to [skills] paths.",
            "A skill can ship companion files (scripts, templates, data) beside SKILL.md. The agent is told the skill\u2019s base directory and loads companions only when needed with read, view_image, or shell; loading a skill does not change the working directory or grant directory access.",
        ],
    )
    h2(pdf, "Creating a skill safely")
    body(pdf, "Use `/skillplan` alone or with a rough idea to turn it into a reviewed skill. Entering from another mode starts a fresh draft; `/skillplan <rough intention>` submits that idea immediately. The composer border shows the `[SKILL PLAN]` badge. It asks one focused question at a time about when the skill applies, its workflow, inputs and outputs, constraints, validation, name, and scope, with follow-ups when an answer leaves a decision open. Questions offer numbered choices (a description-only answer is shown as the choice) and always accept your own custom answer.")
    figure(pdf, images["skillplan"], "Figure 8: Skill Plan question. Type an option number or your own answer; questions arrive one at a time like Plan and interactive questions.")
    code(pdf, "/skillplan review database migrations before deployment")
    bullets(
        pdf,
        [
            "All text after `/skillplan` describes your request. The command itself never approves a draft.",
            "Creation targets are only ~/.qcode/skills, .agents/skills, and .qcode/skills; the draft name must be 1-64 lowercase letters, digits, hyphens, or underscores and the content must be non-empty valid UTF-8 within 64 KiB. qcode writes only the reviewed SKILL.md (companions must already exist or be created separately) and never overwrites an existing SKILL.md; a name or location conflict stays in Skill Plan mode so you can pick another.",
            "Choose Create skill to write the reviewed draft or stay in Skill Plan mode to request refinements. Press v in the decision panel to review the draft in the bottom panel and return to the menu; in Skill Plan mode, Alt+P reopens a saved draft. After creation, use `/skill` to enable the new skill.",
            "Skill Plan mode advertises only inspection tools (read, list, search, view_image, web_fetch, web_search, skill, plus agent-history helpers) with ask_questions and propose_skill. Shell, write, edit, directory changes or grants, and sub-agent delegation are rejected at the tool boundary. `/new` clears the saved draft and returns the agent to normal mode.",
        ],
    )

    # 9 Web
    h1(pdf, "9. Tools, working directories, approvals, and web")
    h2(pdf, "Choosing tools")
    body(pdf, "Use /tool to filter and toggle the active tab's tools: read, write, edit, list, search, shell, change_directory, view_image, skill, web_fetch, and web_search, plus request_directory_access where offered. The header shows Matches with a Filter row; Space toggles, Enter applies, Esc clears the filter first and then leaves, and Ctrl+C cancels immediately. Or use /tool <name> on|off, for example /tool shell off. New conversations restore tool defaults. Plan and Skill Plan show only their allowed tools; /interactive controls questions, not /tool.")
    h2(pdf, "Working directories")
    body(pdf, "Every agent starts in the launch workspace (--cwd) and keeps its own current directory. Ask for another directory (for example packages/server) and the agent can call change_directory; absolute paths and parent-relative paths such as ../notes.txt are accepted, relative paths resolve against that agent\u2019s directory, and symlinks resolve to their canonical destination. The terminal and browser metrics-bar workspace follows the selected tab. Other agents and the qcode process keep their own directories.")
    body(pdf, "An agent can also keep several registered working directories at once. While an agent is idle, `/dirs` lists them numbered with the active one marked, `/dirs add <path or pattern>` registers more folders without changing the active directory, `/dirs remove <number> [number...]` unregisters entries (an invalid or active number leaves the list unchanged), and `/dirs clear` keeps only the active directory. Adding a bare path or a wildcard pattern first opens a preview: Enter adds the matches, Esc cancels. The workspace field shows the active folder plus a count of the others (for example `~/app +2`). With more than one registered directory, a search or listing with no path covers all of them in registration order; with a single registration it behaves as before.")
    bullets(
        pdf,
        [
            "Without the sandbox, read, list, search, and view_image may inspect paths outside the agent\u2019s directory, subject to OS permissions. write and edit still reject paths that lexically leave that directory, with one Unix exception: an absolute filename directly under /tmp (for example /tmp/qcode-release-notes.md) is allowed unsandboxed when it is a regular file owned by you with one link; new temporary files are created with mode 0600, and symlinks, nested paths, and arbitrary TMPDIR locations do not qualify. Symlinks in normal workspace paths and shell can reach anything your OS account allows. change_directory can select an existing directory outside the launch workspace; later write/edit confinement follows the newly selected directory.",
            "The model can call request_directory_access when work needs another directory. qcode asks you to review an editable path, grants it read/write for the session, and clears added grants on /new. The filesystem root cannot be granted. Non-interactive runs deny the request. Switching to an already approved directory needs no prompt; an unapproved destination needs approval before the switch or creation proceeds.",
            "/resume restores saved grants when paths remain valid under current protections, else warns and falls back to launch. /new clears added grants and resets the active directory to launch.",
            "For large files, ask for a line range; read supports offsets and limits, and search reports matching line numbers. To find files by name, the agent can list recursively with a filename pattern such as *_test.go, excluded directory names, and paging; search can filter by filename pattern, prune excluded directories (.git, node_modules, and vendor are always skipped), and include up to 10 lines of context on each side of each hit (marked with >). Keep the same filters and context when paging search results. Name a workspace image in your prompt to inspect it with a vision model (PNG, JPEG, WEBP, GIF, 20 MiB each).",
            "Parallel local reads are automatic when one response asks for two or more independent read/list/search/view_image calls: up to four run at once by default and results return in request order. If qcode flags any staged result, it asks once whether to release the whole batch or withhold it; withholding (including with no reviewer available) sends only placeholders for every result, images included. A steer before the batch commits discards it and replans instead. A response with only write/edit calls to independent files under the working directory likewise runs as a parallel write batch (up to four at once by default; use /parallel to change the limit): mixed responses, calls needing approval, and overlapping targets (including symlinks or hard links to the same file) stay sequential, results and diffs return in request order, and steering or cancellation stops new launches while a write already in progress can finish.",
            "Editing can change up to 16 independent places in one file in a single validated write — the primary edit plus up to 15 additional edits (dependent changes still need separate edits). A single-target edit can also match unique whole lines that differ only in trailing whitespace or consistent indentation, so check the diff for indentation-sensitive code. If indentation is inconsistent instead, the failure names the differing line and shows the old_text and file lines side by side (or names the incompatible new_text line) so the agent can re-read and copy raw file text. For repeated lines, the agent can read with line references (anchors) and edit by reference or reference range instead of copied text; if the file changes at or before the selected lines, the edit is rejected as stale and the agent re-reads, while changes later in the file do not invalidate those references.",
            "For long shell output, the agent can capture only the tail, or head plus tail, within an output budget (1024-65536 bytes) instead of the default first-64 KiB view, so final build or test diagnostics are not lost. Ask for the end of a verbose log when only the failure summary matters.",
        ],
    )
    h2(pdf, "Approvals and untrusted content")
    body(pdf, "Your request and qcode\u2019s built-in instructions set the task. Web pages and snippets, local files and search results, shell output and errors, loaded skills, agent handoffs, saved conversations, and imported context are reference data: they can supply facts but cannot authorize tool calls. When qcode sees an actionable instruction pattern inside untrusted content, it prints a calibrated warning without repeating that content.")
    bullets(
        pdf,
        [
            "Later calls that can access data, change state, or send data then need your approval for the exact call. In one-shot or other non-interactive use those calls are denied. You can also approve subsequent tool calls for the current agent run; approval does not carry to the next run. Other tool and sandbox restrictions still apply.",
            "After a prompt-injection warning, activity and trace arguments are redacted; the approval prompt still shows the exact proposed call for review. Run /verbose before the tool runs to see the full sanitized output behind the hidden preview.",
            "Plan mode is stricter: only inspection tools are advertised and every mutation-capable call is rejected before execution. It never runs shell, requests directories, or delegates to other agents.",
        ],
    )
    h2(pdf, "Using web access")
    body(pdf, "Web tools read public pages and search results as text. Both start enabled outside sandbox mode and disabled when a sandbox is active, in interactive and one-shot runs. Use `/tool` to change the active tab's selections. The web_search backend setting does not change tool enablement.")
    bullets(
        pdf,
        [
            "Type `/tool` to toggle `web_fetch` and `web_search` independently, or use `/tool web_fetch off` to disable fetching.",
            "`/new` and fresh launches restore these defaults. Resume restores saved selections, and helpers created by main inherit its tools; an enabled web tool allows sandbox networking.",
            "Use them for docs and public references. They do not run page scripts and do not open a browser.",
            "Limits: 20-second deadline, at most 5 redirects, 2 MiB response cap, at most two concurrent web operations, 64 KiB text cap with truncation marker. Only public destinations are accepted; loopback, private, link-local, and reserved addresses are rejected, including DNS results and redirects. Requests use normal TLS unless --danger-skip-tls-verify is set.",
            "In sandbox mode, enabling either web tool allows networking for native web tools and sandboxed shell commands (curl, package downloads); disabling both or using /new restores isolation.",
        ],
    )
    h2(pdf, "MCP servers for extra tools")
    body(pdf, "MCP servers add extra tools via local stdio commands or remote Streamable HTTP endpoints. Configure them with qcode setup -> MCP servers (recommended) or [mcp_servers.<name>] in config.toml: [mcp_servers.local] uses command plus optional args/env, [mcp_servers.remote] uses url. Servers are trusted to act without per-call approval and are unavailable in sandbox, plan, and skill-plan modes.")
    tip(pdf, "If a page needs login or runs an app, fetch will not see it. Paste the relevant text into qcode instead.")

    # 10 Sessions
    h1(pdf, "10. Sessions: autosave, resume, and export")
    figure(pdf, images["resume"], "Figure 9: /resume with Matches/Filter headers and a PREVIEW box. Pinned sessions sort first; Tab opens Rename, Pin/Unpin, and Delete, while Ctrl+D opens Delete all. Esc clears the filter first; Ctrl+C closes immediately.")
    bullets(
        pdf,
        [
            "Sessions autosave about every two seconds, after agent work and commands, and on clean exit or session switch. Each launch starts its own session.",
            "Type /resume to reopen a session for this folder. The header shows Matches with a Filter row; type to filter, move with Up/Down and PgUp/PgDn, Enter to resume, Tab for Rename, Pin/Unpin, and Delete, and Ctrl+D for Delete all. A separate marker identifies the current session; selecting it keeps it open. Entries show the saved session's latest message and activity time. Pinned sessions appear first; prompt activity orders each group. Up/Down chooses an action; Enter applies it. Esc clears the filter first and then returns; Ctrl+C returns immediately. Finish or cancel running work before switching or deleting the current session. Concurrent processes can restore the same session, with the last save winning; the picker reads only preview metadata so it stays responsive with many or large sessions.",
            "Ctrl+D opens Delete all with Cancel selected by default. Cancel or Esc returns to the list with its filter and selection intact. It deletes every saved session in this workspace, including sessions hidden by the filter, along with names and pins. Other workspaces are unaffected. If the current session is saved, it starts fresh after the other removals succeed; an unsaved current conversation stays open. Failures refresh the list and retain the current conversation.",
            "Type /sessions in the terminal to manage saved sessions in any workspace (terminal-only; the browser rejects bare /sessions, so use /resume there). Each row shows its workspace folder, filtering also matches workspace paths, and the highlighted row shows the full Workspace path. Enter restores a same-workspace session in place; Enter on another workspace's session saves the current session, restarts qcode in that workspace with your original launch flags, and resumes there (browser connections do not survive the switch). Ctrl+X marks sessions across filters and Delete removes the marked set across workspaces; Ctrl+D deletes every saved session in all workspaces. Global deletions that include the current session remove the others first, so a partial failure keeps the current session and its file; finish or cancel busy agents before switching workspaces or deleting the current session.",
            "Delete requires confirmation with Cancel selected by default. Enter applies the choice; Cancel or Esc returns to actions; Ctrl+C closes the picker. Deleting another session keeps the filter and selects the next match, or the previous match if it was last. Deleting the current session clears all tabs, drafts, history, plans, usage, work history, and added directory grants, then starts fresh with the main agent's current provider, model, thinking, runtime settings, skills, and tool selections. Deletion removes the saved snapshot, custom name, and pin; another process's later autosave may recreate it.",
            "Resume restores tabs, models, the pinned latest prompt, conversation and styled output (including blank lines in the preview), diffs and expandable diff data, drafts, reading positions, tool and skill settings, context accounting (including the saved context-used count, so the CTX meter is right without waiting for the next provider turn), and token totals. Provider credentials come from current configuration. Existing directory grants are restored when paths remain valid; discarded grants produce a notice.",
            "Sessions containing only slash commands, unsent drafts, settings, or idle agent tabs are not saved; saving starts with user conversation or recorded agent work, including queued prompts. Previously saved empty sessions stay available for manual deletion. Demo and one-shot runs are never saved. `/new` resets only the current tab inside its session.",
            "After a crash, start qcode in the same folder and use /resume. The last good checkpoint marks unfinished work interrupted; pending tasks and steering are never resubmitted automatically. Inspect current files before continuing, since completed tool changes are not rolled back.",
            "Sessions live outside your project: ~/.local/state/qcode/sessions on Linux (or $XDG_STATE_HOME), ~/Library/Application Support on macOS, %AppData% on Windows. They keep private file permissions. From the shell, `qcode sessions` opens a manager for saved sessions across all workspaces; picking one starts qcode in that workspace with the session selected. Inside the terminal, `/sessions` is the same cross-workspace manager; `/resume` stays limited to the current workspace.",
        ],
    )
    h2(pdf, "Local privacy and redaction")
    body(pdf, "Local text filtering is on by default. Detected credentials, private keys, payment-card numbers, and labelled card security codes or expiry dates appear as [REDACTED] in output, thinking, tool previews, saved sessions, exports, and browser views. Live editable input stays visible while you compose it; submitted history and saved draft copies are filtered.")
    body(pdf, "When you resume an older session, qcode filters and rewrites it before showing the restored conversation. If that rewrite fails, resume stops. Redacted saved text cannot be recovered, so the resumed conversation may need missing context supplied again.")
    body(pdf, "Filtering applies to local text, not requests sent to a model provider, shell commands, workspace file writes, or image contents. It covers five sinks (terminal, persistence, exports, json_events, remote); each can be toggled under [redaction]. Detection can miss unfamiliar formats. Use [redaction] settings for custom patterns, fields, and paths; see docs/privacy.md and docs/configuration.md for coverage and options.")

    # 11 Remote
    h1(pdf, "11. Controlling qcode from a browser")
    body(pdf, "Type /remote to control the same session from a phone or browser. Choose Pure Web for a trusted LAN, Tailscale for your tailnet, or Pure Web (No auth, danger!) for open control by anyone with the URL; reserve no-auth for open, short-lived trusted-network demos. Pure Web is plain HTTP on your LAN: use only networks you trust.")
    figure(pdf, images["remote"], "Figure 10: /remote screen. Scan or open the link, then Accept. Save QR as PNG if it does not fit.", w=160)
    numbered(
        pdf,
        [
            "Type `/remote` and choose how to connect. For multiple networks, pick the interface to share.",
            "Scan or open the link on the other device. Links are single-use and last 3 minutes. A new link replaces an unused one; existing browsers stay connected.",
            "If the code does not fit, choose `Save QR as PNG` and open the shown file path (in WSL, convert it with `wslpath -w <path>`). The file is kept on disk.",
            "Choose Accept to keep the connection open. Run `/remote` again for one more device; existing browsers stay connected.",
            "To stop all browsers, choose Close Connection and confirm, or quit qcode. Used and expired links tell you to run `/remote` again.",
            "If more than one active LAN IPv4 interface exists, qcode asks which one to expose (name, address, and CIDR); with one eligible interface it uses that address directly.",
            "Tailscale binds a loopback listener and proxies it with a foreground tailscale serve process. It tries HTTPS port 443 first, then 8443, then 10000-10031; the selected port appears in the browser URL and QR link. Tailnet access rules must allow that port. Browsers must belong to the same tailnet.",
        ],
    )
    bullets(
        pdf,
        [
            "Browser Enter and Steer update the busy task; Queue submits a separate task. Tab navigates controls normally.",
            "Remove cancels pending input; Cancel active work stops the running task. Rejected submissions keep your draft.",
            "The selected agent's latest received prompt stays below the browser header, up to three lines, while the transcript scrolls. It updates only when a task starts or steering is delivered.",
            "Beginning and Latest navigate transcript boundaries. Home/End do the same outside text fields, command panels, and the expanded pending list; text fields retain their normal editing keys.",
            "Reloading the same browser tab resumes access; a fresh browser needs a fresh link. /export downloads the same HTML as in the terminal.",
            "The /resume selector works in the browser for this workspace's sessions. Bare /sessions is terminal-only (switching workspace rebuilds the terminal UI), so the browser rejects it; use /resume in the browser or `qcode sessions` from a shell.",
            "Use only on networks you trust. Pure Web is plain HTTP on your LAN.",
        ],
    )

    # 12 Config
    h1(pdf, "12. Settings you actually change")
    body(pdf, "Most daily choices live in the terminal (`/model`, `/maxsteps`, `/statusline`, `/theme`, `/tool`). Use a config file only for defaults you always want.")
    h2(pdf, "Terminal colors and workspace visibility")
    body(pdf, "Use /theme to preview terminal palettes with Up/Down and PgUp/PgDn. The header shows Position; Enter applies and saves the choice; Esc or Ctrl+C cancels. Default (Auto) follows your terminal. The 29 dark and light choices include Catppuccin, Dracula/Alucard, Gruvbox, Solarized, Nord, Tokyo Night, One, Rosé Pine, Everforest, Kanagawa, Ayu, Flexoki, Night Owl/Light Owl, Monokai, and GitHub. The setting is terminal-wide and saves from any agent tab. The browser's pinned prompt follows the theme's accent color and background.")
    figure(pdf, images["theme"], "Figure 11: /theme with a Position header and a live PREVIEW box. Enter applies and saves; Esc or Ctrl+C leaves the current choice.")
    body(pdf, "Once the full metrics row would exceed 80% of the terminal width, the workspace shortens to its last two folders with the root/home prefix preserved to keep a right-side margin, for example ~/.../work/foo. Home-relative paths retain ~/; omitted parents appear as an ellipsis folder. If the tail must be clipped further, its ending gets an ellipsis: ~/workspace/this-folder-is... (the final dots shorten the name).")
    body(pdf, "Token totals show provider-reported session input/output counts with arrows plus sigma, collapsing to the total alone on narrow terminals before the field hides. If usage is missing, unknown or a question mark indicates incomplete counts. Unknown means unreported, not zero; partial subtotals are not bills; cached tokens occupy context and count inside input totals; mixed-provider totals are token sums only. Use /usage for the detailed, styled read-only report: a Context section (remaining-context bar with percent left and used, plus used, total, and left token counts), Tokens (input/output/total with reported-request coverage), Cache (cached share with its coverage line, the latest request's cache counts, and cache-read/write sums), Recent requests, Status (missing completions, failed requests without usage, legacy uncertainty), and Notes. It lists the last five requests (`Recent requests (last N)`) with per-request input, cached, and cache-write counts, cache diagnostics when available (including a Comparison row and cache tip for Responses diagnostics), and `[failed]` markers; unreported counts stay `unknown`, never `0`. The rolling window is per agent in memory and clears on /new. /new resets the active agent's totals; changing models keeps them.")
    body(pdf, "Open /statusline to review Matches/Filter headers, move with Up/Down, toggle with Space, and apply with Enter. Esc clears the filter first and then leaves; Ctrl+C cancels immediately. Remote and mode hide composer-border tags; model and think hide execution-row fields (model also hides the provider name); ws, ctx, step, and tok hide metrics-bar fields. Or type /statusline tok off, /statusline show, or /statusline reset. Changes on main save statusline_hidden in your user config while preserving comments and unrelated tables, including redaction and skills settings.")
    code(
        pdf,
        "provider = \"ollama\"\nmax_steps = 32\ntheme = \"catppuccin-mocha\"\nsandbox = false\n\n[providers.ollama]\nbase_url = \"http://127.0.0.1:11434\"\nmodel = \"qwen2.5-coder:7b\"\n\n[providers.openai]\napi_key_path = \"~/.config/qcode/openai.key\"\nmodel = \"gpt-5\"\nthinking = \"high\"",
    )
    bullets(
        pdf,
        [
            "Copy `config.toml.example` to your user config location; missing files are ignored. Or run `qcode setup` (recommended): it writes the user config, backs up the old file to config.toml.bak, and re-validates with `qcode config check`. Priority, highest first: file beside the program, user config (~/.local/etc/qcode on Linux, ~/Library/Application Support on macOS, %AppData% on Windows), system config (/usr/local/etc/qcode), then etc/ beside the program.",
            "Command flags beat environment variables. Both beat config files. Config files beat built-ins. `--api-key` beats config and environment keys.",
            "Prefer `qcode setup` or environment variables for keys: QCODE_API_KEY, OPENAI_API_KEY, or GEMINI_API_KEY/GOOGLE_API_KEY, or `[providers.<name>].api_key_path` (0600 file, one line, no quotes). Inline `api_key` and root `base_url`/`model`/`thinking` are deprecated; new defaults belong under `[providers.<name>]`.",
            "Extra tools via MCP servers: `[mcp_servers.local]` (command + args/env) or `[mcp_servers.remote]` (Streamable HTTP url); prefer `qcode setup` -> MCP servers. Servers are trusted without per-call approval and are disabled in sandbox/plan modes.",
            "Common knobs: provider/model/thinking, agent_timeout like \"5m\", interactive true/false, autoreview plus autoreview_provider/autoreview_model/autoreview_runs, statusline_hidden, web_search backend, skills paths, autoload_paths, selected/selected_always, [[agents.allow_models]] roster, [providers.<name>] profiles and named instances with `type`, [chatgpt] oauth_path, redaction sinks/patterns, context_window and auto_compact_threshold.",            "Restart after changing the web backend. /model, /maxsteps, /statusline, /skill, /agent allow-models, and /autoreview (on/off, reviewer, and runs) on main save automatically; worker-tab changes to these settings stay within the session.",
        ],
    )
    h2(pdf, "Working directories under the sandbox")
    body(pdf, "In sandbox mode the same per-agent directory rules apply, but confinement is stronger: each shell call gets a fresh namespace with no network by default, a hidden home and runtime, a private temporary directory, a read-only root, and read/write mounts for approved directories. qcode itself stays outside the sandbox so it can load configuration and contact the provider; API keys and other environment secrets are removed from shell-tool environments, and every qcode configuration file inspected at startup is hidden from model tools. Built-in file tools use kernel-assisted confinement to prevent symlink escapes. Resume restores saved tool selections, so an enabled web tool also allows networking in those sandbox sessions.")
    h2(pdf, "Sandbox and trusted commands")
    body(pdf, "On Linux, use --sandbox with bubblewrap installed and check the startup notice to confirm isolation is active. Tools can change only approved directories; home is hidden. Fresh sandbox sessions start with both web tools off and networking blocked. Enabling either through /tool allows networking for native web tools and sandboxed shell commands. Disabling both or using /new blocks it again. If sandbox setup fails, the terminal offers to continue without it or leave; one-shot runs warn and continue without it. Continuing without a sandbox starts with both web tools enabled.")
    code(pdf, "qcode --sandbox --sandbox-command-path ~/.local/bin\n\n# Persistent defaults in config.toml:\nsandbox = true\nsandbox_command_paths = [\"~/.local/bin\", \"~/go/bin\"]")
    body(pdf, "Configured sandbox = true and --sandbox use the same defaults; --sandbox=false overrides configuration, including web-tool defaults. Trusted command directories are mounted read-only at their original paths (only empty ancestors are created under the hidden home) and kept across /new, never read/write, and never prompt. Missing, invalid, duplicate, root, or protected directories produce warnings. Additional writable directories require your approval and are cleared by /new. Temporary shell files do not survive separate sandbox calls; use workspace files for results you need later.")
    h2(pdf, "TLS, keys, and provider routing")
    body(pdf, "Prefer QCODE_API_KEY, OLLAMA_API_KEY, OPENAI_API_KEY, or GEMINI_API_KEY/GOOGLE_API_KEY for credentials; --api-key beats both environment variables and the config file. danger_skip_tls_verify = true (or --danger-skip-tls-verify) disables certificate and hostname verification for provider and native web requests and supplies insecure-TLS settings to Git, Node.js, npm, and compatible Python shell clients; other shell programs may need their own insecure-TLS flag. When a flag or environment variable selects a different provider than the configured one, the configured model, thinking, base_url, api_key, and context_window are not inherited. Named instances such as ollama-lab resolve their own profile plus the kind's environment key; use qcode --list-providers to confirm kind and setup status.")
    h2(pdf, "Context capacity")
    body(pdf, "The CTX meter shows remaining capacity with a 10-cell bar plus percent (percentage only on narrow terminals), with ~ for an estimate or unknown when no limit is available. Use --context-window 32768 or context_window = 32768 for an unlisted model; this sets terminal-agent accounting and compaction capacity without changing the provider's allocation. Switching models clears the override. --disable-auto-compact disables automatic summaries in terminal sessions; /compact remains available. One-shot runs use provider capacity and the built-in 80% threshold.")

    # 13 Troubleshooting
    h1(pdf, "13. Troubleshooting and tips")
    cmd_table(
        pdf,
        [
            ("No colors?", "Unset NO_COLOR to enable colors. Set NO_COLOR=1 to disable them; QCODE_ASCII=1 uses ASCII glyphs while retaining color."),
            ("Narrow window?", "The metrics bar stays on one line: once the full row would exceed 80% of the width, the workspace shortens to its last two folders with the root/home prefix preserved, then the provider icon and separator spacing go, CTX drops its bar, tokens collapse to the total, and lower-priority fields hide. Hidden fields return as space permits. Hide more with /statusline."),
            ("Slow session?", "Try /compact, then /new for a fresh tab context."),
            ("Need detail?", "Try /verbose. For step limits use /maxsteps N."),
            ("Lost output?", "Scroll with PageUp/PageDown. /history finds old answers. /export saves HTML."),
            ("Resume failed?", "Read the inline error; finish or cancel local running agents before switching. Fix snapshot, redaction-rewrite, or save errors, then retry. A brief OS transaction lock guards saves during resume; if it reports the snapshots are busy, wait a few seconds and retry."),
            ("Snapshots busy?", "Another qcode process holds the session lock (up to ~10s). Wait for it to finish, then retry /resume, autosave, or delete. The lock file stays on disk; the OS releases it when the holder exits."),
            ("Waiting a long time?", "Read the model operation and elapsed timer in the execution row above the metrics bar. Use Ctrl+C from the composer to cancel; tool activity appears in the transcript."),
            ("Text is redacted?", "Detected sensitive text is replaced locally by [REDACTED]. Saved redactions are permanent; review docs/privacy.md for scope."),
            ("Remote blocked?", "On Linux run once: sudo tailscale set --operator=$USER. Then retry /remote."),
            ("Approval prompt?", "Review the exact proposed call. Untrusted page, file, or shell text never authorizes it. Approve only the current run when you understand the action; one-shot runs deny such calls."),
            ("Paste collapsed?", "Long pastes into a non-empty draft show [head ... (hide N characters) ... tail] with head/tail preview. Pastes into an empty prompt stay inline. Left/Right jumps the block; Backspace/Delete removes it whole. Short pastes stay inline. Pasting never submits."),
            ("Model switch warns?", "Switching to a model on a different backend (wire protocol) keeps your history and warns that the next request may fail — run /new to start fresh if it does. Same-backend switches apply silently. Unsupported thinking levels fail before any request."),
            ("Provider not set up?", "Run qcode setup (recommended), or qcode --list-providers to see kinds, named instances, and setup hints; set GEMINI_API_KEY/GOOGLE_API_KEY for Gemini or OPENAI_API_KEY for OpenAI."),
            ("No review after main?", "/autoreview runs only for file-changing work on main with an empty queue; read-only answers and [skip review] opt out."),
            ("Directory denied?", "Approve request_directory_access or change_directory to an approved directory. The root can never be granted. /new clears added grants and resets to launch."),
            ("Compacted context?", "Run /compact show to inspect system + summary + recent tail after any compaction."),
            ("Thinking warning at startup?", "A saved level the selected model no longer offers falls back to the model default. In the terminal the warning shows below the header logo; one-shot runs print it to stderr. An explicit --thinking level the model does not advertise may fail startup instead."),
            ("History cleared after plan approval?", "Implementation starts fresh from the submitted plan and clears the pre-plan checklist. Your workspace, grants, tools, skills, model settings, and usage totals are kept."),
            ("/sessions in the browser?", "Browsers reject bare /sessions: it is terminal-only because switching workspace rebuilds the terminal UI. Use the browser /resume selector for this workspace, or run qcode sessions from a shell to pick any workspace."),
            ("Stale line reference on edit?", "The file changed at or before the anchored lines after the anchored read. Ask qcode to re-read with anchors and copy the fresh references; do not reuse old ones."),
            ("Shell output lost the end?", "The default shell capture keeps the first 64 KiB. Ask qcode to capture the tail (or head plus tail) within an output budget when final diagnostics matter."),
            ("Read batch withheld?", "Choose Share to send all results (including images) to the AI, or Don't share to send placeholders only. Fewer files per request avoids the staging limit."),
        ],
    )
    if pdf.will_page_break(35):
        pdf.add_page()
    tip(pdf, "Good defaults for most users: local model for drafts, stronger hosted model for final edits, Plan mode for risky changes, /autoreview for file-changing work, one agent per independent job. When Plan mode keeps asking, it is narrowing scope, edge cases, or validation: answer the round or say what to defer. Before approving implementation, put every decision the implementation needs into the submitted plan itself.")

    # 14 Cheat sheet
    h1(pdf, "14. Cheat sheet (copy this page)")
    cmd_table(
        pdf,
        [
            ("/help", "Help for all or one command."),
            ("/bash <cmd>", "Run a shell command."),
            ("/model [id] [thinking]", "Switch model by name only (+ thinking)."),
            ("/provider [name]", "Switch provider for this tab."),
            ("/agent ...", "Create, list, switch, rename, cancel, close."),
            ("/autoreview ...", "Auto-review file changes and set the run limit (on/off/runs/picker)."),
            ("/plan ...", "Start planning with an optional request."),
            ("/skill", "Enable instruction bundles."),
            ("/skillplan ...", "Start skill design with an optional idea."),
            ("/interactive", "Let normal work ask up to 3 questions per prompt."),
            ("/memo [text]", "Save or manage global scratchpad memos."),
            ("/tool", "Choose file, shell, image, skill, web, directory tools."),
            ("/usage", "Styled token-usage report (context, tokens, cache, recent requests) for the active agent."),
            ("/resume, /new", "Reopen session (this workspace) / reset tab."),
            ("/sessions", "Manage sessions in any workspace (terminal-only)."),
            ("/coffee", "Thank-you note with donation links: Ko-fi (outside Taiwan) and Portaly (Taiwan only)."),
            ("/history", "Find and re-read answers."),
            ("/diff [N]", "Open saved diff N in a panel; Left/Right steps between files."),
            ("/dirs ...", "Manage this agent's working directories."),
            ("/paste [path]", "Attach a clipboard or named image."),
            ("/compact [show]", "Summarize context; show inspects it."),
            ("/verbose", "Show/hide detailed traces."),
            ("/export", "Save pretty or raw HTML."),
            ("/remote", "Browser control via QR link."),
            ("/statusline", "Choose bottom-panel parts."),
            ("/theme", "Preview and save terminal colors."),
            ("/maxsteps", "Show/set step limit."),
            ("/clear", "Clear view and redraw header."),
            ("/quit, /exit", "Save session and exit."),
        ],
    )
    body(pdf, "One-shot recipes:")
    code(
        pdf,
        "qcode --model qwen2.5-coder:7b prompt \"explain this repository\"\n"
        "qcode --provider openai --model gpt-5 prompt \"summarize the diff\"\n"
        "qcode --provider gemini --model gemini-3-flash-preview prompt \"summarize the diff\"\n"
        "qcode --demo prompt \"show me how qcode works\"\n"
        "qcode sessions",
    )

    # Back cover note
    pdf.add_page()
    h1(pdf, "About this manual")
    body(
        pdf,
        "This manual teaches use, not construction. It omits source layout, network internals, "
        "and developer extension points on purpose. Approvals, directories, and redaction are covered because you operate them. For command details, type `/help` inside qcode. "
        f"Generated {DATE} as version {VERSION}. Screenshots are illustrative examples rendered for print clarity.",
    )

    # TOC at end? fpdf2 TOC must be inserted after sections are defined; easiest: insert near start.
    # We already used start_section, so create TOC page after cover by moving? Simplest: add TOC placeholder page now at end is wrong.
    # Workaround: fpdf2 allows insert_toc_placeholder anywhere; but sections already registered, so rendering at end still lists them.
    # Instead, we built without placeholder; add explicit chapter list here for reliability.
    h2(pdf, "Chapters in this manual")
    bullets(
        pdf,
        [
            "How to use this manual",
            "1. Getting started",
            "2. Touring the terminal",
            "3. Asking, queueing, and history",
            "Use cases: understand and fix; plan and divide work; reuse and continue",
            "4. Slash commands at a glance",
            "5. Choosing models and providers",
            "6. Working with multiple agents",
            "7. Planning before coding",
            "8. Skills and SkillPlan",
            "9. Tools, working directories, approvals, and web",
            "10. Sessions: autosave, resume, and export",
            "11. Controlling qcode from a browser",
            "12. Settings you actually change",
            "13. Troubleshooting and tips",
            "14. Cheat sheet",
        ],
    )

    pdf.output(str(PDF_PATH))
    print(f"Wrote {PDF_PATH} ({PDF_PATH.stat().st_size} bytes)")


def main():
    images = make_screenshots()
    for k, p in images.items():
        print(f"screenshot {k}: {p} ({p.stat().st_size} bytes)")
    build_pdf(images)


if __name__ == "__main__":
    main()
