package tui

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestBusyTipRotatesEveryTwentySeconds(t *testing.T) {
	v := &TerminalView{}
	start := time.Unix(1_700_000_000, 0)
	first := v.busyTipLocked(true, start)
	if first == "" {
		t.Fatal("busy tip is empty")
	}
	wantIndex := initialBusyTipIndex % len(tipTexts)
	if first != tipTexts[wantIndex] {
		t.Fatalf("first busy tip = %q, want seeded tip %q", first, tipTexts[wantIndex])
	}
	if got := v.busyTipLocked(true, start.Add(19*time.Second)); got != first {
		t.Fatalf("tip changed before 20s: %q vs %q", got, first)
	}
	second := v.busyTipLocked(true, start.Add(20*time.Second))
	if want := tipTexts[(wantIndex+1)%len(tipTexts)]; second != want {
		t.Fatalf("tip at 20s = %q, want next %q", second, want)
	}
	// A long jump advances by whole rotation steps, not just one.
	third := v.busyTipLocked(true, start.Add(65*time.Second))
	if want := tipTexts[(wantIndex+3)%len(tipTexts)]; third != want {
		t.Fatalf("tip at 65s = %q, want %q", third, want)
	}
}

func TestBusyTipAdvancesOnNewEpisode(t *testing.T) {
	v := &TerminalView{}
	start := time.Unix(1_700_000_000, 0)
	first := v.busyTipLocked(true, start)
	if got := v.busyTipLocked(false, start.Add(time.Second)); got != "" {
		t.Fatalf("idle tip = %q, want empty", got)
	}
	second := v.busyTipLocked(true, start.Add(2*time.Second))
	wantIndex := initialBusyTipIndex % len(tipTexts)
	if want := tipTexts[(wantIndex+1)%len(tipTexts)]; second != want {
		t.Fatalf("new episode tip = %q, want next %q (first %q)", second, want, first)
	}
}

func TestAllBusyTipsFitTwoLinesAt80Columns(t *testing.T) {
	for _, tip := range tipTexts {
		lines := formatBusyTip(tip, 80, true, false, 4)
		if len(lines) < 1 || len(lines) > 2 {
			t.Fatalf("tip renders as %d lines at width 80: %q", len(lines), tip)
		}
		for _, l := range lines {
			if visibleWidth(l) > 80 {
				t.Fatalf("tip line exceeds width 80: %q", l)
			}
		}
		if !strings.HasPrefix(lines[0], "    tip: ") {
			t.Fatalf("first tip line = %q, want indent + tip label", lines[0])
		}
	}
}

func TestTipsIncludeThemePicker(t *testing.T) {
	for _, tip := range tipTexts {
		if strings.Contains(tip, "`/theme`") {
			return
		}
	}
	t.Fatal("busy tips do not mention /theme")
}

func TestFormatBusyTipColorRespectsFlag(t *testing.T) {
	tip := "Run `/help` to list commands."
	colored := strings.Join(formatBusyTip(tip, 80, true, true, 4), "\n")
	if !strings.Contains(colored, yellow+"tip:"+reset) || !strings.Contains(colored, gray) {
		t.Fatalf("colored tip missing label/body styling: %q", colored)
	}
	plain := strings.Join(formatBusyTip(tip, 80, true, false, 4), "\n")
	if strings.Contains(plain, "\x1b") {
		t.Fatalf("plain tip should not contain ANSI codes: %q", plain)
	}
	if !strings.Contains(plain, "tip: ") {
		t.Fatalf("plain tip missing prefix: %q", plain)
	}
}

func TestFormatBusyTipStaysWithinTwoLinesOnNarrowTerminals(t *testing.T) {
	tip := "In pickers type to filter, move with Up/Down or PgUp/PgDn, Enter to apply, Esc clears the filter first then goes back, Ctrl+C cancels all."
	for _, width := range []int{40, 30, 20} {
		lines := formatBusyTip(tip, width, false, false, 4)
		if len(lines) > 2 {
			t.Fatalf("width %d produced %d lines: %q", width, len(lines), lines)
		}
		for _, l := range lines {
			if visibleWidth(l) > width {
				t.Fatalf("width %d line exceeds width: %q", width, l)
			}
		}
	}
}

func TestPrintHeaderOmitsTip(t *testing.T) {
	var out bytes.Buffer
	u := &UI{runner: statusRunner{}, view: TerminalView{display: newHistoryWriter(&out), width: 80, statusActive: true}}
	u.termView().PrintHeader()
	got := out.String()
	if strings.Contains(got, "Tools enabled:") || strings.Contains(got, "Tools disabled:") {
		t.Fatalf("header should omit tools block: %q", got)
	}
	if strings.Contains(got, "tip: ") {
		t.Fatalf("header should omit the busy tip: %q", got)
	}
}
