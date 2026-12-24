package tui

import (
	"context"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"qcode/internal/lineedit"
	"qcode/internal/session"
)

func TestFixedComposerSeparatorPreservesTranscriptBlanks(t *testing.T) {
	u, _ := layoutFixture(t)
	_, _ = io.WriteString(u.view.display, "first\n\n\x1b[2m \t\x1b[0m\n")
	before := u.view.display.Snapshot()
	rows := u.termView().RenderHistoryRowsLocked(before)
	if len(rows) != 1 || plainHistoryText(rows[0].text) != "first" {
		t.Fatalf("trailing blank display rows remain: %+v", rows)
	}
	if after := u.view.display.Snapshot(); !reflect.DeepEqual(after, before) {
		t.Fatal("composer spacing changed the retained transcript")
	}
	_, _ = io.WriteString(u.view.display, "second")
	rows = u.termView().RenderHistoryRowsLocked(u.view.display.Snapshot())
	if len(rows) != 4 || plainHistoryText(rows[1].text) != "" || strings.TrimSpace(plainHistoryText(rows[2].text)) != "" || plainHistoryText(rows[3].text) != "second" {
		t.Fatalf("appending content lost internal blank lines: %+v", rows)
	}
}

// Wrapped prompt rows repeat the bar at any width, and their anchor columns
// still point into the one logical source line.
func TestWrappedUserPromptRowsRepeatBar(t *testing.T) {
	h := newHistoryWriter(io.Discard)
	h.AddLine(formatUserPromptLines("alpha beta gamma delta", true, true))
	snapshot := h.Snapshot()
	snapshot.lines = snapshot.lines[:len(snapshot.lines)-1] // Drop the unfinished tail.
	rows := historyRows(snapshot, 12)
	plains := make([]string, len(rows))
	for i, row := range rows {
		plains[i] = plainHistoryText(row.text)
	}
	want := []string{"│ alpha beta", "│ gamma", "│ delta"}
	if !reflect.DeepEqual(plains, want) {
		t.Fatalf("wrapped rows at width 12 = %#v, want %#v", plains, want)
	}
	source := "│ alpha beta gamma delta"
	if got := rows[1].position.column; got != strings.Index(source, "gamma") {
		t.Fatalf("continuation anchor = %d, want column of gamma in %q", got, source)
	}
	for _, width := range []int{8, 80} {
		for _, row := range historyRows(snapshot, width) {
			plain := plainHistoryText(row.text)
			if !strings.HasPrefix(plain, "│ ") {
				t.Fatalf("width %d row %q lost the prompt bar", width, plain)
			}
			if visibleWidth(row.text) > width {
				t.Fatalf("width %d row %q is %d cells wide", width, plain, visibleWidth(row.text))
			}
		}
	}
}

// Fenced-code rows also start with a bar, but without the prompt bar's bold
// they keep the ordinary continuation layout.
func TestFencedCodeBarIsNotTreatedAsUserPrompt(t *testing.T) {
	h := newHistoryWriter(io.Discard)
	h.AddLine(magenta + "│ " + reset + yellow + "alpha beta gamma delta" + reset)
	snapshot := h.Snapshot()
	snapshot.lines = snapshot.lines[:len(snapshot.lines)-1] // Drop the unfinished tail.
	rows := historyRows(snapshot, 12)
	plains := make([]string, len(rows))
	for i, row := range rows {
		plains[i] = plainHistoryText(row.text)
	}
	want := []string{"│ alpha beta", "gamma delta"}
	if !reflect.DeepEqual(plains, want) {
		t.Fatalf("wrapped fence rows = %#v, want %#v", plains, want)
	}
}

func TestViewportPagesOverlapTwoRenderedRows(t *testing.T) {
	for _, wrapped := range []bool{false, true} {
		t.Run(fmt.Sprintf("wrapped=%v", wrapped), func(t *testing.T) {
			h := newHistoryWriter(io.Discard)
			if wrapped {
				// All rows belong to one styled logical line, so position columns
				// distinguish overlapping rows even though their text is identical.
				h.AddLine("\x1b[31m" + strings.Repeat("界", 200) + "\x1b[0m")
			} else {
				for i := 0; i < 40; i++ {
					h.AddLine(fmt.Sprintf("line %d", i))
				}
			}
			rows := historyRows(h.Snapshot(), 10)
			v := viewport{}
			previous := v.page(rows, 10, 0)
			original := previous[0].position
			for _, direction := range []int{1, 1, -1, -1} {
				page := v.page(rows, 10, direction)
				oldOverlap, newOverlap := previous[:2], page[len(page)-2:]
				if direction < 0 {
					oldOverlap, newOverlap = previous[len(previous)-2:], page[:2]
				}
				for i := range oldOverlap {
					if oldOverlap[i] != newOverlap[i] {
						t.Fatalf("direction %d: overlap = %v, want %v", direction, newOverlap, oldOverlap)
					}
				}
				previous = page
			}
			if previous[0].position != original || v.browsing {
				t.Fatalf("round trip did not restore live page: viewport=%+v page=%v", v, previous)
			}
		})
	}
}

func TestHistoryQuestionChoiceKeepsStylesAndSourceAnchors(t *testing.T) {
	const source = "   2) Navigate a known directory structure (I'll describe it)"
	snapshot := historySnapshot{lines: []historyLine{{id: 7, text: cyan + source + reset}}}
	rows := historyRows(snapshot, 20)
	want := []string{"   2) Navigate a", "      known", "      directory", "      structure", "      (I'll describe", "      it)"}
	if len(rows) != len(want) {
		t.Fatalf("choice rows = %d, want %d: %+v", len(rows), len(want), rows)
	}
	for index, row := range rows {
		if got := plainHistoryText(row.text); got != want[index] || !strings.Contains(row.text, cyan) {
			t.Errorf("row %d lost alignment or style: %q", index, row.text)
		}
		content := want[index]
		if index > 0 {
			content = strings.TrimPrefix(content, "      ")
		}
		if row.position.line != 7 || row.position.column != strings.Index(source, content) {
			t.Errorf("row %d anchor = %+v, want original position of %q", index, row.position, content)
		}
	}
}

func TestViewportPagingSmallViewsAndBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name      string
		count     int
		size      int
		wantStart int
	}{
		{"empty", 0, 5, -1},
		{"short history", 3, 5, 0},
		{"exact page", 5, 5, 0},
		{"one row", 30, 1, 28},
		{"two rows", 30, 2, 27},
		{"three rows", 30, 3, 26},
		{"five rows", 30, 5, 22},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := make([]historyRow, tc.count)
			for i := range rows {
				rows[i] = historyRow{position: historyPosition{line: uint64(i + 1)}, text: fmt.Sprint(i)}
			}
			v := viewport{}
			page := v.page(rows, tc.size, 1)
			if tc.count == 0 {
				if len(page) != 0 || v.browsing {
					t.Fatalf("empty history: page=%v viewport=%+v", page, v)
				}
				return
			}
			if len(page) != min(tc.size, tc.count) || page[0] != rows[tc.wantStart] {
				t.Fatalf("first PageUp = %v, want start %v", page, rows[tc.wantStart])
			}
			for i := 0; i <= tc.count; i++ {
				page = v.page(rows, tc.size, 1)
			}
			if page[0] != rows[0] {
				t.Fatalf("top boundary = %v", page)
			}
			for i := 0; i <= tc.count; i++ {
				page = v.page(rows, tc.size, -1)
			}
			if v.browsing || page[0] != rows[max(0, tc.count-tc.size)] {
				t.Fatalf("bottom boundary: page=%v viewport=%+v", page, v)
			}
		})
	}
}

func TestTranscriptLayoutsUseTwoRowPageOverlap(t *testing.T) {
	for _, fixed := range []bool{false, true} {
		t.Run(fmt.Sprintf("fixed=%v", fixed), func(t *testing.T) {
			u, out := pagingTestUI(t)
			u.view.fixedInput = fixed
			for i := 0; i < 40; i++ {
				u.view.display.AddLine(fmt.Sprintf("line %d", i))
			}
			u.termView().RenderInput(inputPrompt, "draft", 5)
			size := u.view.height - 3 - u.termView().StatusLinesLocked()
			if fixed {
				// The fixture has a single input row, a blank separator, and
				// no queue or candidates.
				size = u.termView().ActiveViewportLocked().visibleRows
			}
			if size <= 2 {
				t.Fatalf("fixture has insufficient transcript rows: %d", size)
			}
			rows := historyRows(u.view.display.Snapshot(), u.view.width)
			if fixed {
				// The fixed composer provides its own separator instead of
				// displaying the snapshot's empty unfinished tail.
				rows = rows[:len(rows)-1]
			}
			tail := len(rows) - size
			before := fileSize(t, out)
			u.termView().ShowPage(1)
			want := rows[tail-size+2]
			if !u.termView().ActiveViewportLocked().browsing || u.termView().ActiveViewportLocked().anchor != want.position {
				t.Fatalf("PageUp viewport = %+v, want anchor %v", u.termView().ActiveViewportLocked(), want.position)
			}
			if fixed {
				if u.view.inputScreenRows[2] != want.text {
					t.Fatalf("top screen row = %q, want %q", u.view.inputScreenRows[2], want.text)
				}
			} else {
				data, err := os.ReadFile(out.Name())
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(data[before:]), "\x1b[2;1H\x1b[J"+want.text) {
					t.Fatalf("PageUp did not render expected top row %q", want.text)
				}
			}
			u.termView().ShowPage(-1)
			if u.termView().ActiveViewportLocked().browsing {
				t.Fatal("PageDown did not restore live output")
			}
		})
	}
}

func TestHistoryBoundaryJumpsPreserveDraftAndResumeLiveOutput(t *testing.T) {
	for _, fixed := range []bool{false, true} {
		t.Run(fmt.Sprintf("fixed=%v", fixed), func(t *testing.T) {
			u, out := pagingTestUI(t)
			u.view.fixedInput = fixed
			u.AddAgentView("main", "demo", "demo")
			background, _ := u.AddAgentView("agent-1", "demo", "demo")
			for i := 0; i < 40; i++ {
				fmt.Fprintf(u.view.display, "line %d\n", i)
			}
			u.termView().RenderInput(inputPrompt, "draft", 3)
			u.termView().ShowPage(1)
			u.inputController.input.route([]byte("\x1b[H"))
			v := u.termView().ActiveViewportLocked()
			oldest := historyRows(u.view.display.Snapshot(), u.view.width)[0]
			if !v.browsing || v.anchor != oldest.position {
				t.Fatalf("Home viewport = %+v, want oldest position %v", v, oldest.position)
			}
			before := fileSize(t, out)
			_, _ = io.WriteString(u.view.display, "latest streamed output\n")
			_, _ = io.WriteString(background, "background output\n")
			if v.anchor != oldest.position || !v.browsing {
				t.Fatal("streaming moved the Home position")
			}
			u.inputController.input.route([]byte("\x1b[F"))
			if v.browsing {
				t.Fatal("End did not resume live output")
			}
			data, err := os.ReadFile(out.Name())
			if err != nil {
				t.Fatal(err)
			}
			visible := string(data[before:])
			if fixed {
				screen := newFixedScreen(u.view.width, u.view.height)
				screen.feed(string(data))
				var rows strings.Builder
				for _, row := range screen.rows {
					rows.WriteString(string(row))
					rows.WriteByte('\n')
				}
				visible = rows.String()
			}
			if !strings.Contains(visible, "latest streamed output") || strings.Contains(visible, "background output") {
				t.Fatal("End did not restore the active tab's latest output")
			}
			if u.view.inputText != "draft" || u.view.inputPosition != 3 {
				t.Fatalf("history jump changed draft: text=%q position=%d", u.view.inputText, u.view.inputPosition)
			}
			before = fileSize(t, out)
			_, _ = io.WriteString(u.view.display, "live continuation\n")
			if fileSize(t, out) <= before {
				t.Fatal("End did not resume subsequent streamed output")
			}
		})
	}
}

func TestHistoryBoundaryOnEmptyAndShortHistory(t *testing.T) {
	for _, text := range []string{"", "short transcript"} {
		t.Run(text, func(t *testing.T) {
			u, _ := pagingTestUI(t)
			if text != "" {
				u.view.display.AddLine(text)
			}
			u.termView().ShowHistoryBoundary(true)
			u.termView().ShowHistoryBoundary(false)
			if u.termView().ActiveViewportLocked().browsing {
				t.Fatal("End left short history paused")
			}
		})
	}
}

func TestViewportKeepsAnchorAsOutputArrives(t *testing.T) {
	h := newHistoryWriter(io.Discard)
	for i := 0; i < 30; i++ {
		h.AddLine(fmt.Sprintf("line %d", i))
	}
	v := viewport{}
	page := v.page(historyRows(h.Snapshot(), 80), 5, 1)
	anchor := page[0].position
	for i := 30; i < 70; i++ {
		h.AddLine(fmt.Sprintf("line %d", i))
	}
	page = v.page(historyRows(h.Snapshot(), 80), 5, 0)
	if !v.browsing || page[0].position != anchor {
		t.Fatalf("page moved: %v", page)
	}
	for i := 0; i < 20 && v.browsing; i++ {
		v.page(historyRows(h.Snapshot(), 80), 5, -1)
	}
	if v.browsing {
		t.Fatal("PageDown did not resume live output")
	}
}

func TestViewportReflowsStyledWideText(t *testing.T) {
	h := newHistoryWriter(io.Discard)
	h.AddLine("\x1b[31m你好世界你好世界你好世界你好世界\x1b[0m")
	for i := 0; i < 10; i++ {
		h.AddLine("tail")
	}
	rows := historyRows(h.Snapshot(), 8)
	v := viewport{browsing: true, anchor: rows[2].position}
	anchor := v.anchor
	page := v.page(historyRows(h.Snapshot(), 12), 3, 0)
	if page[0].position.line != anchor.line || page[0].position.column > anchor.column {
		t.Fatalf("resize lost logical position: %v", page)
	}
	if !strings.Contains(page[0].text, "\x1b[31m") {
		t.Fatal("wrapped page lost style")
	}
	v.page(historyRows(h.Snapshot(), 8), 3, 0)
	if v.anchor != anchor {
		t.Fatal("repeated reflow drifted anchor")
	}
	for _, row := range page {
		if visibleWidth(row.text) > 12 {
			t.Fatalf("wide row: %q", row.text)
		}
	}
}

func TestViewportClampsEvictedAnchor(t *testing.T) {
	h := newHistoryWriter(io.Discard)
	for i := 0; i < maxHistoryLines; i++ {
		h.AddLine("line")
	}
	v := viewport{browsing: true, anchor: historyPosition{line: 2}}
	h.AddLine("trigger eviction")
	snapshot := h.Snapshot()
	page := v.page(historyRows(snapshot, 80), 10, 0)
	if !v.browsing || page[0].position.line != snapshot.lines[0].id {
		t.Fatalf("evicted anchor not clamped: %v", v)
	}
}

func TestHistorySnapshotIncludesUnfinishedStyledText(t *testing.T) {
	h := newHistoryWriter(io.Discard)
	for _, b := range []byte("\x1b[31m你好") {
		_, _ = h.Write([]byte{b})
	}
	snapshot := h.Snapshot()
	if len(snapshot.lines) != 1 || snapshot.lines[0].text != "\x1b[31m你好\x1b[0m" {
		t.Fatalf("snapshot = %#v", snapshot)
	}
	if len(h.Lines()) != 0 {
		t.Fatal("snapshot committed unfinished output")
	}
	_, _ = h.Write([]byte("\nnext"))
	next := h.Snapshot()
	if next.lines[0].id != snapshot.lines[0].id || next.lines[1].id <= next.lines[0].id {
		t.Fatal("line IDs changed on commit")
	}
}

func TestHistorySnapshotKeepsRewriteCursor(t *testing.T) {
	h := newHistoryWriter(io.Discard)
	_, _ = io.WriteString(h, "abcdef\rxy")
	s := h.Snapshot()
	if plainHistoryText(s.lines[0].text) != "xycdef" || s.cursor != 2 {
		t.Fatalf("snapshot: %#v", s)
	}
}

func TestApprovalReturnsToLiveBeforeReading(t *testing.T) {
	u, out := pagingTestUI(t)
	for i := 0; i < 40; i++ {
		fmt.Fprintf(u.view.display, "line %d\n", i)
	}
	u.termView().ShowPage(1)
	u.inputController.terminal = lineedit.NewTerminal(readWriter{Reader: strings.NewReader("\rn\r"), Writer: out}, "> ")
	before := fileSize(t, out)
	_, approved, err := u.ApproveDirectory(context.Background(), "/tmp", "/tmp")
	if err != nil || approved {
		t.Fatalf("approval=%v err=%v", approved, err)
	}
	if u.view.viewport.browsing {
		t.Fatal("approval remained in browsing mode")
	}
	data, _ := os.ReadFile(out.Name())
	if !strings.Contains(string(data[before:]), "Additional directory access requested") {
		t.Fatal("approval request hidden")
	}
}

func pagingTestUI(t *testing.T) (*UI, *os.File) {
	t.Helper()
	out, err := os.CreateTemp(t.TempDir(), "terminal")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close() })
	u := New(nil, out, nil, "demo", "demo", ".")
	u.view.height, u.view.width, u.view.statusActive = 12, 60, true
	u.inputController.terminal = lineedit.NewTerminal(readWriter{Reader: strings.NewReader(""), Writer: out}, "> ")
	return u, out
}

func fileSize(t *testing.T, out *os.File) int64 {
	t.Helper()
	s, err := out.Stat()
	if err != nil {
		t.Fatal(err)
	}
	return s.Size()
}

func TestDisplayBuffersWhileBrowsingAndRestoresPartialTail(t *testing.T) {
	for _, managed := range []bool{false, true} {
		t.Run(fmt.Sprint(managed), func(t *testing.T) {
			u, out := pagingTestUI(t)
			if managed {
				u.AddAgentView("main", "demo", "demo")
			}
			for i := 0; i < 40; i++ {
				fmt.Fprintf(u.view.display, "line %d\n", i)
			}
			u.termView().ShowPage(1)
			before := fileSize(t, out)
			_, _ = io.WriteString(u.view.display, "new streamed line\npartial")
			if fileSize(t, out) != before {
				t.Fatal("stream overwrote browsing page")
			}
			u.termView().ResetPage()
			data, _ := os.ReadFile(out.Name())
			if !strings.Contains(string(data[before:]), "partial") {
				t.Fatal("return to live lost partial line")
			}
			before = fileSize(t, out)
			_, _ = io.WriteString(u.view.display, " continuation\n")
			if fileSize(t, out) <= before {
				t.Fatal("live output did not resume")
			}
		})
	}
}

func TestCompletionAndBackgroundOutputPreserveViewport(t *testing.T) {
	u, out := pagingTestUI(t)
	u.AddAgentView("main", "demo", "demo")
	background, _ := u.AddAgentView("agent-1", "demo", "demo")
	for i := 0; i < 40; i++ {
		fmt.Fprintf(u.view.display, "line %d\n", i)
	}
	u.termView().ShowPage(1)
	anchor := u.views["main"].viewport.anchor
	before := fileSize(t, out)
	_, _ = io.WriteString(background, "background output\n")
	u.handleAgentEvent(session.Event{Agent: session.Summary{ID: "main", Status: session.StatusCompleted}})
	// A completion can repaint status, but its persistent notice stays in history.
	data, _ := os.ReadFile(out.Name())
	if strings.Contains(string(data[before:]), "Completed in") || strings.Contains(string(data[before:]), "background output") {
		t.Fatal("completion or background output overwrote page")
	}
	if u.views["main"].viewport.anchor != anchor || !u.views["main"].viewport.browsing {
		t.Fatal("completion moved viewport")
	}
	// Tab selection changes only which viewport is resolved by repaint.
	u.view.mu.Lock()
	u.activeAgent, u.view.display = "agent-1", u.views["agent-1"].display
	u.termView().RepaintActiveLocked(0)
	u.activeAgent, u.view.display = "main", u.views["main"].display
	u.termView().RepaintActiveLocked(0)
	u.view.mu.Unlock()
	if u.views["main"].viewport.anchor != anchor {
		t.Fatal("tab repaint lost anchor")
	}
}

func TestConcurrentPagingAndOutput(t *testing.T) {
	u, _ := pagingTestUI(t)
	u.AddAgentView("main", "demo", "demo")
	for i := 0; i < 40; i++ {
		fmt.Fprintf(u.view.display, "seed %d\n", i)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			fmt.Fprintf(u.view.display, "stream %d\n", i)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			u.termView().ShowPage(1)
			u.termView().ShowPage(-1)
		}
	}()
	wg.Wait()
	u.termView().ResetPage()
	if len(u.view.display.Lines()) != 140 {
		t.Fatal("paging dropped output")
	}
}

func TestHistoryBoundaryKeysEditPromptInLiveView(t *testing.T) {
	for _, resumeKey := range []string{"", "\x1b[F", pageDownSequence} {
		t.Run(fmt.Sprintf("resumeKey=%q", resumeKey), func(t *testing.T) {
			u, _ := pagingTestUI(t)
			for i := 0; i < 40; i++ {
				u.view.display.AddLine(fmt.Sprintf("line %d", i))
			}
			if resumeKey != "" {
				u.inputController.input.route([]byte(pageUpSequence))
				if !u.termView().ActiveViewportLocked().browsing {
					t.Fatal("PageUp did not enter history browsing")
				}
				u.inputController.input.route([]byte(resumeKey))
				if u.termView().ActiveViewportLocked().browsing {
					t.Fatal("history navigation did not restore live view")
				}
			}
			u.inputController.input.route([]byte("draft\x1b[HX\x1b[FY\r"))
			editor := lineedit.NewTerminal(readWriter{Reader: u.inputController.input, Writer: io.Discard}, inputPrompt)
			line, err := editor.ReadLine()
			if err != nil || line != "XdraftY" || u.termView().ActiveViewportLocked().browsing {
				t.Fatalf("Home/End must edit the live prompt: line=%q err=%v viewport=%+v", line, err, u.termView().ActiveViewportLocked())
			}
		})
	}
}
