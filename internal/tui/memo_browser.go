package tui

import (
	"context"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"qcode/internal/memo"
	"qcode/internal/redaction"
)

type memoBrowserMode int

const (
	memoModeList memoBrowserMode = iota
	memoModeSearch
	memoModeDetail
	memoModeEdit
	memoModeDeleteConfirm
	memoModeReplaceConfirm
	memoModePutChoice
)

type memoBrowser struct {
	// Keep originals separate from the terminal-safe strings used by search and rendering.
	memos                        []memo.Memo
	display                      []string
	matches                      []int
	selected, start, choice, top int
	mode, back                   memoBrowserMode
	query, status                string
	editor                       memoEditor
}

func (b *memoBrowser) load(items []memo.Memo, policy *redaction.Policy) {
	b.memos = items
	b.display = make([]string, len(items))
	for i, m := range items {
		b.display[i] = policy.Text(redaction.Terminal, m.Text)
	}
	b.filter()
}

func (b *memoBrowser) filter() {
	b.matches = b.matches[:0]
	q := strings.ToLower(b.query)
	for i, text := range b.display {
		if q == "" || strings.Contains(strings.ToLower(text), q) {
			b.matches = append(b.matches, i)
		}
	}
	b.selected, b.start, b.top = 0, 0, 0
}

func (b *memoBrowser) refresh(ctx context.Context, store memoStore, policy *redaction.Policy, id string) {
	items, err := store.Snapshot(ctx)
	if err != nil {
		b.status = "Refresh failed: " + err.Error()
		return
	}
	old := b.selected
	b.load(items, policy)
	b.selected = max(0, min(old, len(b.matches)-1))
	for i, index := range b.matches {
		if b.memos[index].ID == id {
			b.selected = i
			break
		}
	}
}

func showMemoBrowser(ctx context.Context, u *UI, store memoStore, in io.Reader, out io.Writer, memos []memo.Memo, width, height int, color, unicodeEnabled bool) (string, error) {
	b := &memoBrowser{}
	policy := u.view.redaction
	b.load(memos, policy)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		width, height = commandSize(out, width, height)
		visible := b.render(out, width, height, color, unicodeEnabled, policy)
		key, err := readSelectorKey(in)
		if err != nil {
			return "", err
		}
		if key == selectorResize {
			continue
		}
		if key == string(ctrlC) {
			return "", nil
		}
		b.status = ""
		var item memo.Memo
		if len(b.matches) > 0 {
			item = b.memos[b.matches[b.selected]]
		}
		// A paste is one data event. Never interpret its contents as browser shortcuts.
		if key == bracketedPasteStart {
			text, err := readMemoPaste(in)
			if err != nil {
				return "", err
			}
			switch b.mode {
			case memoModeEdit:
				b.editor.insert(text)
			case memoModeSearch:
				b.query += strings.Join(strings.Fields(text), " ")
				b.filter()
			}
			continue
		}
		switch b.mode {
		case memoModeEdit:
			b.editKey(ctx, store, policy, key)
		case memoModeSearch:
			b.searchKey(key)
		case memoModeDeleteConfirm, memoModeReplaceConfirm, memoModePutChoice:
			msg, err := b.confirmKey(ctx, u, store, item, key)
			if msg != "" || err != nil {
				return msg, err
			}
		default:
			if b.browseKey(ctx, u, store, item, key, width, visible) {
				return "", nil
			}
		}
	}
}

func (b *memoBrowser) editKey(ctx context.Context, store memoStore, policy *redaction.Policy, key string) {
	switch key {
	case "\x1b":
		b.mode = b.back
	case "\r", "\x13":
		saved, err := b.editor.save(ctx, store)
		if err != nil {
			b.status = err.Error()
			return
		}
		b.mode, b.query, b.status = memoModeList, "", "Memo saved"
		b.refresh(ctx, store, policy, saved.ID)
	default:
		b.editor.key(key)
	}
}

func (b *memoBrowser) searchKey(key string) {
	switch key {
	case "\x1b":
		b.query = ""
		b.mode = memoModeList
	case "\r", "\n":
		b.mode = memoModeList
		return
	case "\x7f", "\b":
		b.query = dropLastRune(b.query)
	case "\x15":
		b.query = ""
	default:
		if !printableSelectorKey(key) {
			return
		}
		b.query += key
	}
	b.filter()
}

func (b *memoBrowser) confirmKey(ctx context.Context, u *UI, store memoStore, item memo.Memo, key string) (string, error) {
	n := 2
	if b.mode == memoModePutChoice {
		n = 3
	}
	switch key {
	case "\x1b":
		b.mode = b.back
	case arrowUpSequence, "\x1b[D":
		b.choice = (b.choice + n - 1) % n
	case arrowDownSequence, "\x1b[C":
		b.choice = (b.choice + 1) % n
	case "\r", "\n":
		if b.choice == n-1 {
			b.mode = b.back
			return "", nil
		}
		if b.mode == memoModeReplaceConfirm {
			b.mode, b.choice = memoModePutChoice, 0
			return "", nil
		}
		if b.mode == memoModePutChoice {
			remove := b.choice == 0
			// A failed removal must never overwrite the previous composer draft.
			if remove {
				if _, err := store.Delete(ctx, item.ID); err != nil {
					b.status = err.Error()
					return "", nil
				}
			}
			if err := putMemoToPrompt(u, item.Text); err != nil {
				return "", err
			}
			return putMemoMessage(remove), nil
		}
		if _, err := store.Delete(ctx, item.ID); err != nil {
			b.status = err.Error()
			return "", nil
		}
		b.mode, b.status = memoModeList, "Memo deleted"
		b.refresh(ctx, store, u.view.redaction, "")
	}

	return "", nil
}

// browseKey returns true when the user closes the browser.
func (b *memoBrowser) browseKey(ctx context.Context, u *UI, store memoStore, item memo.Memo, key string, width, visible int) bool {
	switch key {
	case "q", "Q", "\x1b", "\b", "\x7f":
		if b.mode == memoModeDetail {
			b.mode = memoModeList
			return false
		}
		if key == "\x7f" || key == "\b" {
			if item.ID != "" {
				b.mode, b.back, b.choice = memoModeDeleteConfirm, memoModeList, 1
			}
			return false
		}
		if key == "\x1b" && b.query != "" {
			b.query = ""
			b.filter()
			return false
		}
		return true
	case "/":
		if b.mode == memoModeList {
			b.mode = memoModeSearch
		}
	case "r", "R":
		if b.mode == memoModeList {
			b.refresh(ctx, store, u.view.redaction, item.ID)
		}
	case "a", "A":
		if b.mode == memoModeList {
			b.editor = memoEditor{}
			b.back, b.mode = b.mode, memoModeEdit
		}
	case "e", "E":
		if item.ID != "" {
			b.editor = newMemoEditor(item)
			b.back, b.mode = b.mode, memoModeEdit
		}
	case "d", "D", "\x1b[3~":
		if item.ID != "" {
			b.back, b.mode, b.choice = b.mode, memoModeDeleteConfirm, 1
		}
	case "p", "P":
		if item.ID != "" {
			b.back, b.mode, b.choice = b.mode, memoModePutChoice, 0
			if currentDraftHasText(u) {
				b.mode, b.choice = memoModeReplaceConfirm, 1
			}
		}
	case "\r", "\n", "v", "V":
		if item.ID != "" {
			b.mode, b.top = memoModeDetail, 0
		}
	default:
		if b.mode == memoModeDetail {
			pager := planPager{lines: memoLines(b.display[b.matches[b.selected]], width), top: b.top}
			pager.navigate(key, visible)
			b.top = pager.top
		} else if n := len(b.matches); n > 0 {
			switch key {
			case arrowUpSequence:
				b.selected = (b.selected + n - 1) % n
			case arrowDownSequence:
				b.selected = (b.selected + 1) % n
			case selectorPageUp:
				b.selected = max(0, b.selected-visible)
			case selectorPageDown:
				b.selected = min(n-1, b.selected+visible)
			case "g", "\x1b[H":
				b.selected = 0
			case "G", "\x1b[F":
				b.selected = n - 1
			}
		}
	}
	return false
}

func currentDraftHasText(u *UI) bool {
	u.view.mu.Lock()
	active, inputText := u.activeAgent, u.view.inputText
	u.view.mu.Unlock()
	return strings.TrimSpace(u.inputController.Draft(active)) != "" || strings.TrimSpace(inputText) != ""
}

func putMemoToPrompt(u *UI, text string) error {
	u.view.mu.Lock()
	agent := u.activeAgent
	u.view.mu.Unlock()
	u.inputController.setMemoDraft(agent, text)
	if term := u.inputController.Terminal(); term != nil {
		term.SetExpandedDraft(text)
		// Populate the fixed frame before EndRawSelector restores it.
		u.termView().RenderInput(u.currentInputPrompt(), text, utf8.RuneCountInString(text))
	} else {
		u.inputController.InjectDraft(text)
	}
	u.signalPresentation()
	return nil
}

func putMemoMessage(remove bool) string {
	if remove {
		return "Memo put to prompt and removed."
	}
	return "Memo put to prompt and retained."
}

func memoLines(text string, width int) []string {
	return panelLines(strings.ReplaceAll(text, "\t", "    "), width)
}

func (b *memoBrowser) render(out io.Writer, width, height int, color, unicodeEnabled bool, policy *redaction.Policy) int {
	lines := make([]string, height)
	if b.status != "" && height > 1 {
		height--
		lines[height] = panelStyle(memoPreview(policy.Text(redaction.Terminal, b.status)), yellow, color)
	}
	if b.mode == memoModeEdit {
		return b.editor.render(out, lines, width, height, color, unicodeEnabled, policy)
	}
	var item memo.Memo
	text := ""
	if len(b.matches) > 0 {
		idx := b.matches[b.selected]
		item, text = b.memos[idx], b.display[idx]
	}
	visible := 1
	switch b.mode {
	case memoModeList, memoModeSearch:
		actions := "/: search | a: add | Enter: view | e: edit | d: delete | p: put | r: reload"
		lines[0] = viewHeading(matchSummary("Memos", len(b.matches), len(b.memos)), color)
		first := 1
		if b.mode == memoModeSearch || b.query != "" {
			if b.mode == memoModeSearch {
				actions = "Enter: apply | Ctrl+U: clear"
			}
			lines[min(first, height-1)] = filterLine(policy.Text(redaction.Terminal, b.query), width)
			first++
		}
		setListFooter(out, actions, selectorLeaveHint)
		if len(b.matches) == 0 {
			if height > first {
				lines[first] = "No matches."
				if len(b.memos) == 0 {
					lines[first] = "No memos yet. Press a to add one."
				}
			}
			break
		}
		avail := height - first
		visible = max(1, avail)
		gap := 0
		if avail >= 4 {
			if avail >= 5 {
				gap = 1
			}
			visible = min(10, min(avail/2, avail-3-gap))
		}
		b.start = selectorStart(b.selected, len(b.matches), visible, b.start)
		for row := 0; row < visible && first+row < height && b.start+row < len(b.matches); row++ {
			idx := b.matches[b.start+row]
			stamp := ""
			if width >= 36 {
				stamp = b.memos[idx].CreatedAt.Local().Format("2006-01-02 15:04  ")
			}
			label := stamp + memoPreview(b.display[idx])
			lines[first+row] = "  " + label
			if b.start+row == b.selected {
				lines[first+row] = panelStyle("> "+label, cyan+bold, color)
			}
		}
		if top := first + visible + gap; top+2 < height {
			frame := newPreviewFrame(width, unicodeEnabled, color)
			lines[top] = frame.top
			body := memoLines(text, max(1, frame.innerWidth))
			for row := top + 1; row < height-1; row++ {
				content := ""
				if i := row - (top + 1); i < len(body) {
					content = body[i]
				}
				lines[row] = frame.row(content)
			}
			lines[height-1] = frame.bottom
		}
	case memoModeDetail:
		setListFooter(out, "e: edit | d: delete | p: put | PgUp/PgDn: page | q: back", selectorLeaveHint)
		lines[0] = viewHeading(fmt.Sprintf("Memo %d/%d  Created %s  Updated %s", b.selected+1, len(b.matches), item.CreatedAt.Local().Format("2006-01-02 15:04"), item.UpdatedAt.Local().Format("2006-01-02 15:04")), color)
		body := memoLines(text, width)
		visible = max(1, height-1)
		b.top = min(b.top, max(0, len(body)-visible))
		copy(lines[1:height], body[b.top:])
	default:
		setListFooter(out, "Enter: choose | Up/Down: move", selectorLeaveHint)
		title, options := "Delete selected memo?", []string{"Delete", "Cancel"}
		switch b.mode {
		case memoModeReplaceConfirm:
			title, options = "Replace current draft?", []string{"Replace draft", "Cancel"}
		case memoModePutChoice:
			title, options = "Put memo in prompt", []string{"Put and remove", "Put and retain", "Cancel"}
		}
		lines[0] = viewHeading(title, color)
		first := min(2, max(0, height-len(options)))
		if first > 1 {
			lines[1] = memoPreview(text)
		}
		offset := max(0, b.choice-(height-first)+1)
		for i := offset; i < len(options) && first+i-offset < height; i++ {
			row := first + i - offset
			lines[row] = "  " + options[i]
			if b.choice == i {
				lines[row] = panelStyle("> "+options[i], cyan+bold, color)
			}
		}
	}
	paintSessionRows(out, lines, width, unicodeEnabled)
	return visible
}
