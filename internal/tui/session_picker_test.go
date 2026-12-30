package tui

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"qcode/internal/redaction"
	"qcode/internal/session"
)

// Separate key events let tests distinguish Esc from an immediately following
// key, as interruptReader does for real terminals with its short timeout.
type sessionPickerKeys struct {
	keys    []string
	pending string
}

func TestCurrentSessionLabel(t *testing.T) {
	entry := session.Entry{Snapshot: session.Snapshot{
		Created: time.Now(), Agents: []session.SavedAgent{{}},
	}, Current: true}
	for _, unicodeEnabled := range []bool{false, true} {
		for _, color := range []bool{false, true} {
			options := sessionPickerOptions{color: color, unicode: unicodeEnabled}
			line := options.renderEntry(entry, true, 80)
			if strings.Count(line, "<<CURRENT>>") != 1 || strings.Contains(line, "Untitled session") {
				t.Fatalf("current empty session label = %q", line)
			}
			entry.Preview = "Current conversation"
			line = options.renderEntry(entry, true, 80)
			if !strings.Contains(line, "<<CURRENT>>") || !strings.Contains(line, entry.Preview) {
				t.Fatalf("current conversation label = %q", line)
			}
			entry.Preview = ""
		}
	}
	if got := sessionName(entry); got != "<<CURRENT>>" {
		t.Fatalf("current session name = %q", got)
	}
	entry.Current = false
	if got := sessionName(entry); got != "Untitled session" {
		t.Fatalf("saved session name = %q", got)
	}
}

func (r *sessionPickerKeys) Read(data []byte) (int, error) {
	if r.pending == "" {
		if len(r.keys) == 0 {
			return 0, io.EOF
		}
		r.pending, r.keys = r.keys[0], r.keys[1:]
	}
	n := copy(data, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}
func (r *sessionPickerKeys) readSelectorEscapeTail() []byte {
	tail := []byte(r.pending)
	r.pending = ""
	return tail
}

func sessionPickerFixture(t *testing.T) (*session.Store, []session.Entry, sessionPickerOptions) {
	t.Helper()
	s, err := session.Open(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		snap, err := s.New()
		if err != nil {
			t.Fatal(err)
		}
		snap.Recency = time.Now().UTC().Add(-time.Duration(i) * time.Hour)
		snap.Preview = fmt.Sprintf("automatic preview %d", i)
		if err := s.Save(snap); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	return s, entries, sessionPickerOptions{visible: 12, width: 120, height: 18, unicode: true,
		rename: s.Rename, setPinned: s.SetPinned, refresh: s.List,
		deleteSession: func(id string) (bool, error) { return false, s.Delete(id) }}
}

func TestSessionPickerRenameClearAndUTF8Editing(t *testing.T) {
	for _, test := range []struct {
		name, initial, want string
		keys                []string
	}{
		{"trim", "", "設計 😀", []string{"設計 😀  "}},
		{"prefill and insert", "設計😀", "設稿😀", []string{"\x1b[D", "\x7f", "稿"}},
		{"delete", "設計😀", "新😀", []string{"\x01", "\x1b[3~", "\x1b[3~", "新", "\x05"}},
		{"clear", "custom name", "", []string{"\x15", "  "}},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, entries, options := sessionPickerFixture(t)
			id := entries[0].ID
			if err := s.Rename(id, test.initial); err != nil {
				t.Fatal(err)
			}
			entries, _ = s.List()
			keys := append([]string{"\t", "\r"}, test.keys...)
			keys = append(keys, "\r", "\r")
			var output strings.Builder
			got, accepted, err := runSessionPicker(&sessionPickerKeys{keys: keys}, &output, entries, options)
			if err != nil || !accepted || got != id {
				t.Fatalf("result: %q %v %v", got, accepted, err)
			}
			metadata, err := s.LoadMetadata(id)
			if err != nil || metadata.Name != test.want {
				t.Fatalf("name: %+v %v, want %q", metadata, err, test.want)
			}
			loaded, _ := s.Load(id)
			if !loaded.Recency.Equal(entries[0].Recency) {
				t.Fatal("rename changed prompt recency")
			}
			if test.want == "" && !strings.Contains(output.String(), entries[0].Preview) {
				t.Fatal("clearing name did not restore automatic label")
			}
		})
	}
}

func TestSessionPickerFilteringNamesAndAutomaticPreviews(t *testing.T) {
	s, entries, options := sessionPickerFixture(t)
	if err := s.Rename(entries[1].ID, "設計專案"); err != nil {
		t.Fatal(err)
	}
	entries, _ = s.List()
	for _, query := range []string{"設計", "preview 1"} {
		var output strings.Builder
		got, accepted, err := runSessionPicker(&sessionPickerKeys{keys: []string{query, "\r"}}, &output, entries, options)
		if err != nil || !accepted || got != entries[1].ID {
			t.Fatalf("filter %q: %q %v %v", query, got, accepted, err)
		}
	}
	// Backspace removes a complete rune and Ctrl+U clears the entire query.
	got, accepted, err := runSessionPicker(&sessionPickerKeys{keys: []string{"設計錯", "\x7f", "\r"}}, io.Discard, entries, options)
	if err != nil || !accepted || got != entries[1].ID {
		t.Fatal("UTF-8 backspace filtering", got, accepted, err)
	}
	got, accepted, err = runSessionPicker(&sessionPickerKeys{keys: []string{"absent", "\x15", "\r"}}, io.Discard, entries, options)
	if err != nil || !accepted || got != entries[0].ID {
		t.Fatal("filter reset", got, accepted, err)
	}
}

func TestSessionPickerPinReorderingPreservesSelection(t *testing.T) {
	s, entries, options := sessionPickerFixture(t)
	id := entries[1].ID
	got, accepted, err := runSessionPicker(&sessionPickerKeys{keys: []string{
		arrowDownSequence, "\t", arrowDownSequence, "\r", "\r",
	}}, io.Discard, entries, options)
	if err != nil || !accepted || got != id {
		t.Fatal("pin changed selection", got, accepted, err)
	}
	entries, _ = s.List()
	if !entries[0].Pinned || entries[0].ID != id {
		t.Fatal("pinned session not first", entries)
	}
	var output strings.Builder
	got, accepted, err = runSessionPicker(&sessionPickerKeys{keys: []string{
		"\t", arrowDownSequence, "\r", "\r",
	}}, &output, entries, options)
	if err != nil || !accepted || got != id {
		t.Fatal("unpin changed selection", got, accepted, err)
	}
	if !strings.Contains(output.String(), "Unpin") {
		t.Fatal("pin menu did not update")
	}
	metadata, _ := s.LoadMetadata(id)
	if metadata.Pinned {
		t.Fatal("unpin not persisted")
	}
}

func TestSessionPickerRenameExcludedByFilterSelectsFirstRemainingMatch(t *testing.T) {
	s, entries, options := sessionPickerFixture(t)
	for i, entry := range entries[:2] {
		if err := s.Rename(entry.ID, fmt.Sprintf("match %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ = s.List()
	got, accepted, err := runSessionPicker(&sessionPickerKeys{keys: []string{
		"match", "\t", "\r", "\x15", "excluded", "\r", "\r",
	}}, io.Discard, entries, options)
	if err != nil || !accepted || got != entries[1].ID {
		t.Fatal("filtered rename did not select first match", got, accepted, err)
	}
}

func TestSessionPickerMenuAndEditorCancellation(t *testing.T) {
	for _, keys := range [][]string{
		{"\t", "\x1b", "\r"},
		{"\t", "\r", "discarded", "\x1b", "\r"},
		{"\t", "\x03"},
		{"\t", "\r", "discarded", "\x03"},
	} {
		s, entries, options := sessionPickerFixture(t)
		var output strings.Builder
		_, _, err := runSessionPicker(&sessionPickerKeys{keys: keys}, &output, entries, options)
		if err != nil {
			t.Fatal(err)
		}
		metadata, err := s.LoadMetadata(entries[0].ID)
		if err != nil || metadata != (session.Metadata{}) {
			t.Fatal("cancel wrote metadata", metadata, err)
		}
		lastFrame := output.String()[strings.LastIndex(output.String(), "\x1b[2;1H"):]
		if strings.Contains(lastFrame, "Resume") || strings.Contains(lastFrame, "discarded") {
			t.Fatal("exit left stale picker text")
		}
	}
}

func TestSessionPickerWriteErrorsStayOpenWithoutOptimisticUpdates(t *testing.T) {
	for _, action := range []string{"rename", "pin", "resume"} {
		t.Run(action, func(t *testing.T) {
			s, entries, options := sessionPickerFixture(t)
			if err := s.Rename(entries[0].ID, "original"); err != nil {
				t.Fatal(err)
			}
			entries, _ = s.List()
			failure := errors.New("disk full")
			options.rename = func(string, string) error { return failure }
			options.setPinned = func(string, bool) error { return failure }
			options.accept = func(string) error { return failure }
			options.refresh = func() ([]session.Entry, error) { t.Fatal("failed edit was refreshed as saved"); return nil, nil }
			keys := []string{"\t", "\r", "\x15", "unsaved", "\r", "\x03"}
			if action == "pin" {
				keys = []string{"\t", arrowDownSequence, "\r", "\x03"}
			}
			if action == "resume" {
				keys = []string{"\r", "\x03"}
			}
			var output strings.Builder
			_, accepted, err := runSessionPicker(&sessionPickerKeys{keys: keys}, &output, entries, options)
			if err != nil || accepted || !strings.Contains(output.String(), "disk full") {
				t.Fatal("error closed picker", accepted, err, output.String())
			}
			metadata, _ := s.LoadMetadata(entries[0].ID)
			if metadata.Name != "original" || metadata.Pinned {
				t.Fatal("failed edit changed metadata", metadata)
			}
		})
	}
}

func TestSessionPreviewActiveTabArchiveCurrentAndFallbacks(t *testing.T) {
	snap := session.Snapshot{Preview: "fallback\n  content"}
	presentation := savedPresentation{Active: "agent-1", Views: []savedView{
		{ID: "main", History: savedHistory{Lines: []string{"main transcript"}}},
		{ID: "agent-1", History: savedHistory{Archive: []string{"one", "two", "", "  three", "four", "five", "six"}, Lines: []string{"wrong retained line"}, Current: []savedCell{{Char: '七'}, {Char: '😀'}}}},
	}}
	snap.Attachment = testPresentationAttachment(t, presentation)
	if got := sessionPreview(snap, nil, 80, true, false); !reflect.DeepEqual(got, []string{"one", "two", "", "  three", "four", "five", "six", "七😀"}) {
		t.Fatal("active archive/current tail", got)
	}
	presentation.Views[1].History.Archive = nil
	snap.Attachment = testPresentationAttachment(t, presentation)
	if got := sessionPreview(snap, nil, 80, true, false); !reflect.DeepEqual(got, []string{"wrong retained line", "七😀"}) {
		t.Fatal("retained fallback", got)
	}
	presentation.Active = "missing"
	snap.Attachment = testPresentationAttachment(t, presentation)
	if got := sessionPreview(snap, nil, 80, true, false); !reflect.DeepEqual(got, []string{"main transcript"}) {
		t.Fatal("main fallback", got)
	}
	presentation.Views = nil
	snap.Attachment = testPresentationAttachment(t, presentation)
	if got := sessionPreview(snap, nil, 80, true, false); !reflect.DeepEqual(got, []string{"fallback", "  content"}) {
		t.Fatal("preview fallback", got)
	}
	snap.Attachment = &session.Attachment{Kind: presentationKind, Version: presentationVersion, Data: json.RawMessage(`broken`)}
	if got := sessionPreview(snap, nil, 80, true, false); len(got) != 2 {
		t.Fatal("invalid presentation fallback", got)
	}
}

func TestSessionPreviewRedactsBeforeTailAndStripsTerminalEscapes(t *testing.T) {
	policy, _ := redaction.New(redaction.Config{}, []string{"exact-secret"})
	presentation := savedPresentation{Active: "main", Views: []savedView{{ID: "main", History: savedHistory{Archive: []string{
		"old line",
		"-----BEGIN PRIVATE KEY-----",
		"private1", "private2", "private3", "private4", "private5",
		"-----END PRIVATE KEY-----",
		"  \x1b[31mexact-\x1b[0msecret\x1b[2J",
		"\x1b]8;;https://secret.test\x1b\\link\x1b]8;;\a",
		"\x1bPignored payload\x1b\\plain\u009b31m text\u009b0m",
	}, Current: []savedCell{{Char: '尾'}}}}}}
	snap := session.Snapshot{}
	snap.Attachment = testPresentationAttachment(t, presentation)
	got := sessionPreview(snap, policy, 80, true, false)
	text := strings.Join(got, "\n")
	if strings.Contains(text, "private1") || strings.Contains(text, "private5") || strings.Contains(text, "exact-secret") || strings.Contains(text, "https") || strings.Contains(text, "ignored") || strings.ContainsAny(text, "\x1b\u009b") {
		t.Fatal("unsafe preview", got)
	}
	if !strings.Contains(text, "  "+redaction.Marker) || !strings.Contains(text, "link") || !strings.Contains(text, "plain text") || got[len(got)-1] != "尾" {
		t.Fatal("lost safe content or indentation", got)
	}
	for _, line := range sessionPreview(snap, policy, 7, true, false) {
		if visibleWidth(line) > 7 {
			t.Fatal("preview too wide", line)
		}
	}
}

func TestSessionPreviewPreservesColorsWithoutBypassingRedaction(t *testing.T) {
	policy, _ := redaction.New(redaction.Config{}, []string{"exact-secret"})
	presentation := savedPresentation{Active: "main", Views: []savedView{{ID: "main", History: savedHistory{Archive: []string{
		green + "+ added line" + reset,
		red + "- removed line" + reset,
		"\x1b[38;2;123;45;67mRGB line" + reset,
		cyan + "carried color",
		"still colored" + reset,
		green + "before " + red + "exact-" + bold + "secret" + reset + cyan + " after" + reset,
		"\x1b]8;;https://hidden.test\x1b\\" + yellow + "link\x1b]8;;\a" + reset + "\x1b[2J\x1b[4;1H",
		"\u009b35mC1 style\u009b0m\x1b[?25l\x1b[3 q",
	}}}}}
	for _, char := range "unfinished" {
		presentation.Views[0].History.Current = append(presentation.Views[0].History.Current, savedCell{Char: char, Style: magenta})
	}
	snap := session.Snapshot{}
	snap.Attachment = testPresentationAttachment(t, presentation)
	preview := sessionPreview(snap, policy, 80, true, true)
	for i, want := range []string{
		green + "+ added line" + reset,
		red + "- removed line" + reset,
		"\x1b[38;2;123;45;67mRGB line" + reset,
		cyan + "carried color" + reset,
		cyan + "still colored" + reset,
	} {
		if preview[i] != want {
			t.Fatalf("line %d lost styling: %q, want %q", i, preview[i], want)
		}
	}
	if !strings.Contains(preview[5], red+redaction.Marker) || !strings.Contains(preview[5], cyan+" after") {
		t.Fatal("redacted text lost surrounding colors", preview[5])
	}
	if preview[len(preview)-1] != magenta+"unfinished"+reset {
		t.Fatal("unfinished saved cells lost their styles", preview)
	}
	text := strings.Join(preview, "\n")
	if strings.Contains(stripSessionEscapes(text), "exact-secret") || !strings.Contains(text, redaction.Marker) || strings.Contains(text, "hidden.test") {
		t.Fatal("colored preview leaked saved content", preview)
	}
	for _, unit := range displayUnits(text) {
		if strings.HasPrefix(unit.raw, "\x1b") && !strings.HasSuffix(unit.raw, "m") {
			t.Fatal("preview retained a terminal control", unit.raw)
		}
	}
	for _, line := range sessionPreview(snap, policy, 9, true, true) {
		if visibleWidth(line) > 9 {
			t.Fatal("colored truncation exceeded width", line)
		}
	}
	plain := sessionPreview(snap, policy, 80, true, false)
	if strings.ContainsAny(strings.Join(plain, "\n"), "\x1b\u009b") {
		t.Fatal("color-disabled preview retained styling", plain)
	}
}

func TestSessionPickerPreviewReservesHintSeparator(t *testing.T) {
	_, entries, options := sessionPickerFixture(t)
	for len(entries) < 20 {
		entries = append(entries, entries[0])
	}
	presentation := savedPresentation{Active: "main", Views: []savedView{{ID: "main"}}}
	for i := 1; i <= 80; i++ {
		presentation.Views[0].History.Archive = append(presentation.Views[0].History.Archive, fmt.Sprintf("%sline %02d%s", green, i, reset))
	}
	entries[0].Attachment = testPresentationAttachment(t, presentation)
	p := sessionPicker{entries: entries, matches: options.matchingIndices(entries, "")}
	options.color = true
	for _, test := range []struct{ height, wantLines int }{{20, 5}, {32, 17}, {60, 45}} {
		lines, visible := p.render(options, 80, test.height)
		if visible != 8 || lines[2+visible] != "" {
			t.Fatal("preview lacks space after the session list", lines)
		}
		divider := lines[3+visible]
		if !strings.HasPrefix(stripSessionEscapes(divider), "╭─ PREVIEW ─") || !strings.HasSuffix(stripSessionEscapes(divider), "─╮") || !strings.Contains(divider, cyan+bold+"PREVIEW"+reset) || visibleWidth(divider) != 80 {
			t.Fatal("preview top border is not a full-width framed PREVIEW box", divider)
		}
		count := 0
		for _, line := range lines[4+visible : len(lines)-3] {
			plain := stripSessionEscapes(line)
			if !strings.HasPrefix(plain, "│ ") || !strings.HasSuffix(plain, " │") || visibleWidth(line) != 80 {
				t.Fatal("preview body row lacks side borders", line)
			}
			if strings.Contains(line, "line ") {
				count++
				if !strings.Contains(line, green) {
					t.Fatal("picker dropped preview colors", line)
				}
			}
		}
		if count != test.wantLines {
			t.Fatalf("height %d shows %d preview lines, want %d", test.height, count, test.wantLines)
		}
		first := fmt.Sprintf("line %02d", 81-test.wantLines)
		if strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(stripSessionEscapes(lines[4+visible]), "│ "), " │")) != first || strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(stripSessionEscapes(lines[len(lines)-4]), "│ "), " │")) != "line 80" {
			t.Fatal("preview did not fit the transcript tail above its bottom border", lines)
		}
		wantBottom := "╰" + strings.Repeat("─", 78) + "╯"
		if stripSessionEscapes(lines[len(lines)-3]) != wantBottom || lines[len(lines)-2] != "" || !strings.Contains(stripSessionEscapes(lines[len(lines)-1]), "Ctrl+C: close") {
			t.Fatal("preview lacks a bottom border and blank line before keyboard hints", lines)
		}
	}
	// Filtering leaves a shorter list and gives the preview more space. An
	// inline error must reserve its own row without displacing the footer.
	p.matches = p.matches[:1]
	p.message = "failed edit"
	lines, visible := p.render(options, 80, 32)
	wantBottom := "╰" + strings.Repeat("─", 78) + "╯"
	if visible != 1 || strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(stripSessionEscapes(lines[5]), "│ "), " │")) != "line 58" || strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(stripSessionEscapes(lines[27]), "│ "), " │")) != "line 80" || stripSessionEscapes(lines[28]) != wantBottom || lines[29] != "" || lines[30] != "Error: failed edit" || !strings.Contains(stripSessionEscapes(lines[31]), "Ctrl+C: close") {
		t.Fatal("filtered preview did not use the space remaining above the error and footer", lines)
	}
	asciiFrame := newPreviewFrame(25, false, false)
	if !strings.HasPrefix(asciiFrame.top, "+- PREVIEW --") || !strings.HasSuffix(asciiFrame.top, "-+") || visibleWidth(asciiFrame.top) != 25 {
		t.Fatal("ASCII preview top border", asciiFrame.top)
	}
	if got := asciiFrame.row("hi"); got != "| hi"+strings.Repeat(" ", 19)+" |" || visibleWidth(got) != 25 {
		t.Fatal("ASCII preview body row", got)
	}
	if asciiFrame.bottom != "+"+strings.Repeat("-", 23)+"+" {
		t.Fatal("ASCII preview bottom border", asciiFrame.bottom)
	}
}

func TestSessionPickerFitsShortAndNarrowViewports(t *testing.T) {
	_, entries, options := sessionPickerFixture(t)
	p := sessionPicker{entries: entries, matches: []int{0, 1, 2}}
	for height := 1; height <= 18; height++ {
		for _, mode := range []sessionPickerMode{sessionPickerList, sessionPickerActions, sessionPickerRename, sessionPickerDelete, sessionPickerDeleteAll} {
			p.mode = mode
			for _, message := range []string{"", "failed edit"} {
				p.message = message
				lines, _ := p.render(options, 20, height)
				if len(lines) != height {
					t.Fatalf("height %d rendered %d", height, len(lines))
				}
				var output strings.Builder
				paintSessionRows(&output, lines, 20, true)
				if strings.Contains(output.String(), "\n") {
					t.Fatal("render scrolls bottom row")
				}
				for _, line := range lines {
					if visibleWidth(truncateDiffLine(line, 20, true)) > 20 {
						t.Fatal("row too wide", line)
					}
				}
			}
		}
	}
	p.mode, p.message = sessionPickerList, ""
	full, _ := p.render(options, 120, 12)
	short, _ := p.render(options, 120, 5)
	if !strings.Contains(strings.Join(full, "\n"), "PREVIEW") || strings.Contains(strings.Join(short, "\n"), "PREVIEW") {
		t.Fatal("preview did not shrink first")
	}
	_, visible := p.render(options, 120, 4)
	if visible != 1 {
		t.Fatal("list rows did not shrink after preview", visible)
	}
}

func TestSessionPickerDeleteConfirmationDefaultsAndCancellation(t *testing.T) {
	for _, cancel := range []string{"\r", "\x1b", "\x03"} {
		t.Run(fmt.Sprintf("key=%q", cancel), func(t *testing.T) {
			_, entries, options := sessionPickerFixture(t)
			entries[0].Name, entries[0].Current = "named session", true
			options.deleteSession = func(string) (bool, error) { t.Fatal("deleted without confirmation"); return false, nil }
			keys := []string{"\t", arrowDownSequence, arrowDownSequence, "\r", cancel}
			if cancel != "\x03" {
				// Cancel and Esc return to Delete in the actions menu.
				keys = append(keys, "\r", "\x03")
			}
			var output strings.Builder
			_, accepted, err := runSessionPicker(&sessionPickerKeys{keys: keys}, &output, entries, options)
			text := output.String()
			if err != nil || accepted || !strings.Contains(text, "> Cancel") || !strings.Contains(text, "Delete session | named session") || !strings.Contains(text, "All tabs, drafts, and conversation history will be cleared.") {
				t.Fatal("confirmation", accepted, err, text)
			}
			if cancel != "\x03" && strings.Count(text, "Delete session | named session") != 2 {
				t.Fatal("cancel did not return to Delete action", text)
			}
		})
	}
}

func TestSessionPickerThreeActionsNavigateAndScroll(t *testing.T) {
	_, entries, options := sessionPickerFixture(t)
	for height := 1; height <= 6; height++ {
		p := sessionPicker{entries: entries, matches: []int{0}, mode: sessionPickerActions}
		for action, want := range []string{"Rename", "Pin", "Delete"} {
			p.action = action
			lines, _ := p.render(options, 80, height)
			if !strings.Contains(strings.Join(lines, "\n"), "> "+want) {
				t.Fatalf("height %d lost selected action %s: %v", height, want, lines)
			}
		}
		p.mode = sessionPickerDelete
		for choice, want := range []string{"Cancel", "Delete"} {
			p.confirmation = choice
			lines, _ := p.render(options, 80, height)
			if !strings.Contains(strings.Join(lines, "\n"), "> "+want) {
				t.Fatalf("height %d lost selected choice %s: %v", height, want, lines)
			}
		}
	}
	for _, navigation := range [][]string{{arrowUpSequence}, {arrowDownSequence, arrowDownSequence}, {arrowDownSequence, arrowDownSequence, arrowDownSequence, arrowUpSequence}} {
		calls := 0
		options.height = 3
		options.deleteSession = func(id string) (bool, error) {
			calls++
			if id != entries[0].ID {
				t.Fatal("wrong entry", id)
			}
			return true, nil
		}
		keys := append([]string{"\t"}, navigation...)
		keys = append(keys, "\r", arrowDownSequence, "\r")
		_, accepted, err := runSessionPicker(&sessionPickerKeys{keys: keys}, io.Discard, entries, options)
		if err != nil || !accepted || calls != 1 {
			t.Fatal("navigation did not reach Delete", accepted, err, calls)
		}
	}
}

func TestSessionPickerDeleteRetainsFilterAndSelectsAdjacentMatch(t *testing.T) {
	for deleted := 0; deleted < 3; deleted++ {
		t.Run(fmt.Sprint(deleted), func(t *testing.T) {
			s, entries, options := sessionPickerFixture(t)
			for i, entry := range entries {
				if err := s.Rename(entry.ID, fmt.Sprintf("match %d", i)); err != nil {
					t.Fatal(err)
				}
			}
			extra, _ := s.New()
			if err := s.Save(extra); err != nil {
				t.Fatal(err)
			}
			entries, _ = s.List()
			matches := options.matchingIndices(entries, "match")
			adjacent := deleted + 1
			if adjacent == len(matches) {
				adjacent = deleted - 1
			}
			want := entries[matches[adjacent]].ID
			id := entries[matches[deleted]].ID
			keys := []string{"match"}
			for i := 0; i < deleted; i++ {
				keys = append(keys, arrowDownSequence)
			}
			keys = append(keys, "\t", arrowUpSequence, "\r", arrowDownSequence, "\r", "\r")
			var output strings.Builder
			got, accepted, err := runSessionPicker(&sessionPickerKeys{keys: keys}, &output, entries, options)
			if err != nil || !accepted || got != want || !strings.Contains(output.String(), "Resume | Matches: 2/3") || !strings.Contains(output.String(), "Filter: match") {
				t.Fatal("selection or filter changed", got, want, accepted, err)
			}
			if _, err := s.Load(id); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("snapshot remains", err)
			}
		})
	}
}

func TestSessionPickerDeleteLastMatchAndLastEntryRemainUsable(t *testing.T) {
	for _, filtered := range []bool{false, true} {
		t.Run(fmt.Sprint(filtered), func(t *testing.T) {
			s, entries, options := sessionPickerFixture(t)
			for _, entry := range entries[1:] {
				if !filtered {
					if err := s.Delete(entry.ID); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := s.Rename(entries[0].ID, "only-match"); err != nil {
				t.Fatal(err)
			}
			entries, _ = s.List()
			keys := []string{}
			if filtered {
				keys = append(keys, "only-match")
			}
			keys = append(keys, "\t", arrowUpSequence, "\r", arrowDownSequence, "\r", "\r", arrowDownSequence)
			if filtered {
				keys = append(keys, "\x15", "\r")
			} else {
				keys = append(keys, "\x03")
			}
			var output strings.Builder
			_, accepted, err := runSessionPicker(&sessionPickerKeys{keys: keys}, &output, entries, options)
			if err != nil || accepted != filtered || !strings.Contains(output.String(), "No matching sessions") {
				t.Fatal("empty picker unusable", accepted, err, output.String())
			}
		})
	}
}

func TestSessionPickerDeleteFailureRefreshesPartialMetadataInline(t *testing.T) {
	s, entries, options := sessionPickerFixture(t)
	id := entries[0].ID
	if err := s.Rename(id, "before"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPinned(id, true); err != nil {
		t.Fatal(err)
	}
	entries, _ = s.List()
	options.deleteSession = func(id string) (bool, error) {
		// Simulate removal of the name followed by an error removing the pin.
		if err := s.Rename(id, ""); err != nil {
			t.Fatal(err)
		}
		return false, errors.New("pin removal failed")
	}
	var output strings.Builder
	_, accepted, err := runSessionPicker(&sessionPickerKeys{keys: []string{"\t", arrowUpSequence, "\r", arrowDownSequence, "\r", "\x03"}}, &output, entries, options)
	if err != nil || accepted || !strings.Contains(output.String(), "Cannot delete: pin removal failed") {
		t.Fatal("failure did not remain inline", accepted, err, output.String())
	}
	frames := strings.Split(output.String(), "\x1b[2;1H")
	failedFrame := frames[len(frames)-2]
	if strings.Contains(failedFrame, "before") || !strings.Contains(failedFrame, entries[0].Preview) || !strings.Contains(failedFrame, "◆") || !strings.Contains(failedFrame, "PREVIEW") {
		t.Fatal("partial metadata removal was not refreshed", failedFrame)
	}
}

func TestSessionPickerDeleteConfirmationUsesNameOfCorruptSession(t *testing.T) {
	_, entries, options := sessionPickerFixture(t)
	entries[0].Name, entries[0].Problem = "corrupt named session", "invalid snapshot"
	options.deleteSession = func(string) (bool, error) { return true, nil }
	var output strings.Builder
	_, accepted, err := runSessionPicker(&sessionPickerKeys{keys: []string{"\t", arrowUpSequence, "\r", arrowUpSequence, "\r"}}, &output, entries, options)
	if err != nil || !accepted || !strings.Contains(output.String(), "Delete session | corrupt named session") {
		t.Fatal("confirmation hid custom name behind error", accepted, err, output.String())
	}
}

func TestSessionPickerNavigationRepaintsPreviewAndClearsEntireArea(t *testing.T) {
	_, entries, options := sessionPickerFixture(t)
	options.visible = 1
	var output strings.Builder
	id, accepted, err := runSessionPicker(&sessionPickerKeys{keys: []string{selectorPageDown, arrowDownSequence, selectorPageUp, "\r"}}, &output, entries, options)
	if err != nil || !accepted || id != entries[1].ID {
		t.Fatal("paging", id, accepted, err)
	}
	frames := strings.Split(output.String(), "\x1b[2;1H")
	if !strings.Contains(frames[1], entries[0].Preview) || !strings.Contains(frames[2], entries[1].Preview) || !strings.Contains(frames[3], entries[2].Preview) {
		t.Fatal("preview did not follow selection", frames)
	}
	last := frames[len(frames)-1]
	if strings.Contains(last, "PREVIEW") || strings.Count(last, "\x1b[2K") != options.height {
		t.Fatal("exit did not clear entire rendered area", last)
	}
}

func TestSessionPickerTerminalRedactionIncludesNamesAndEditor(t *testing.T) {
	s, entries, options := sessionPickerFixture(t)
	policy, _ := redaction.New(redaction.Config{}, []string{"sensitive-name"})
	options.policy = policy
	entries[0].Name = "sensitive-name"
	if err := s.Rename(entries[0].ID, "sensitive-name"); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	_, _, err := runSessionPicker(&sessionPickerKeys{keys: []string{"\t", "\r", "\x15", "sensitive-name", "\x03"}}, &output, entries, options)
	if err != nil || strings.Contains(output.String(), "sensitive-name") || !strings.Contains(output.String(), redaction.Marker) {
		t.Fatal("name/editor redaction", err, output.String())
	}
	// Masking for display must not change the editor's underlying custom name.
	_, _, err = runSessionPicker(&sessionPickerKeys{keys: []string{"\t", "\r", "\r", "\x03"}}, io.Discard, entries, options)
	metadata, loadErr := s.LoadMetadata(entries[0].ID)
	if err != nil || loadErr != nil || metadata.Name != "sensitive-name" {
		t.Fatal("display redaction changed stored name", metadata, err, loadErr)
	}
}

func TestResumeAllowsConcurrentSessionAndReportsMetadataProblems(t *testing.T) {
	u, _ := persistenceUI(t)
	dir := t.TempDir()
	store, err := session.Open(dir, u.root)
	if err != nil {
		t.Fatal(err)
	}
	other, err := session.Open(dir, u.root)
	if err != nil {
		t.Fatal(err)
	}
	snap, _ := other.New()
	target, _ := persistenceUI(t)
	snap.Agents, _ = target.manager.(savedAgentController).SaveAgents()
	snap.Attachment = testPresentationAttachment(t, target.snapshotPresentation())
	if err := other.Save(snap); err != nil {
		t.Fatal(err)
	}
	if err := other.Rename(snap.ID, "session name"); err != nil {
		t.Fatal(err)
	}
	if err := other.SetPinned(snap.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := other.LoadForResume(snap.ID); err != nil {
		t.Fatal(err)
	}
	if err := u.EnableSessions(store, SessionBuilders{Restore: restoredPersistenceManager}); err != nil {
		t.Fatal(err)
	}
	defer func() { u.shutdownAgentManager(); u.closeSession() }()
	u.resumeSessionID(snap.ID)
	if u.persistence.Current().ID != snap.ID {
		t.Fatal("concurrent resume blocked")
	}
	if err := u.saveSession(false); err != nil {
		t.Fatal(err)
	}
	if metadata, err := other.LoadMetadata(snap.ID); err != nil || metadata != (session.Metadata{Name: "session name", Pinned: true}) {
		t.Fatal("resume/autosave reverted metadata", metadata, err)
	}
	// Corrupt names still permit switching away and back to the valid snapshot.
	paths, _ := filepath.Glob(filepath.Join(dir, "*", "metadata", snap.ID+".name.json"))
	if len(paths) != 1 {
		t.Fatal("name path", paths)
	}
	if err := os.WriteFile(paths[0], []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	second, _ := other.New()
	second.Agents, second.Attachment = snap.Agents, snap.Attachment
	if err := other.Save(second); err != nil {
		t.Fatal(err)
	}
	u.resumeSessionID(second.ID)
	u.resumeSessionID(snap.ID)
	if u.persistence.Current().ID != snap.ID {
		t.Fatal("metadata problem blocked restore")
	}
	if !strings.Contains(strings.Join(u.view.display.Lines(), "\n"), "Session metadata:") {
		t.Fatal("metadata error not reported")
	}
}

func TestResumeRunningAgentGuardPreservesCurrentSession(t *testing.T) {
	u, m := persistenceUI(t)
	store, _ := session.Open(t.TempDir(), u.root)
	if err := u.EnableSessions(store, SessionBuilders{}); err != nil {
		t.Fatal(err)
	}
	defer u.closeSession()
	id := u.persistence.Current().ID
	m.agents[0].Summary.Status = session.StatusRunning
	if err := u.restoreSession(strings.Repeat("a", 32)); err == nil || !strings.Contains(err.Error(), "busy agent main") {
		t.Fatal("running guard", err)
	}
	if u.persistence.Current().ID != id {
		t.Fatal("running session switched")
	}
}

func TestSessionNameUsesConfiguredPersistenceRedaction(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("persistence=%v", enabled), func(t *testing.T) {
			u, _ := persistenceUI(t)
			policy, _ := redaction.New(redaction.Config{Persistence: &enabled}, []string{"name-secret"})
			u.SetRedaction(policy)
			store, _ := session.Open(t.TempDir(), u.root)
			if err := u.EnableSessions(store, SessionBuilders{}); err != nil {
				t.Fatal(err)
			}
			defer u.closeSession()
			if err := u.saveSession(false); err != nil {
				t.Fatal(err)
			}
			id := u.persistence.Current().ID
			if err := store.Rename(id, "name-secret"); err != nil {
				t.Fatal(err)
			}
			metadata, err := store.LoadMetadata(id)
			want := "name-secret"
			if enabled {
				want = redaction.Marker
			}
			if err != nil || metadata.Name != want {
				t.Fatal("configured name redaction", metadata, err)
			}
		})
	}
}

func TestSessionPickerCleanupUsesResizedCommandView(t *testing.T) {
	_, entries, options := sessionPickerFixture(t)
	calls := 0
	options.size = func() (int, int) {
		calls++
		if calls == 1 {
			return 120, 18
		}
		return 20, 3
	}
	var output strings.Builder
	_, _, err := runSessionPicker(&sessionPickerKeys{keys: []string{"\x03"}}, &output, entries, options)
	if err != nil {
		t.Fatal(err)
	}
	final := output.String()[strings.LastIndex(output.String(), "\x1b[2;1H"):]
	if strings.Count(final, "\x1b[2K") != 3 || strings.Contains(final, "\x1b[5;1H") {
		t.Fatal("cleanup wrote outside resized command view", final)
	}
}
