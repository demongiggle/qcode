package tui

import (
	"bytes"
	"strings"
	"testing"
)

func TestStartupTipStableWithinProcess(t *testing.T) {
	first := startupTip()
	second := startupTip()
	if first == "" {
		t.Fatal("startup tip is empty")
	}
	if first != second {
		t.Fatalf("startup tip changed within process: %q vs %q", first, second)
	}
}

func TestAllTipsFitOneOrTwoLines(t *testing.T) {
	for _, tip := range tipTexts {
		line := "Tip: " + tip
		wrapped := wrapANSI(line, 80, "  ")
		lines := strings.Split(wrapped, "\n")
		if len(lines) < 1 || len(lines) > 2 {
			t.Fatalf("tip renders as %d lines at width 80: %q", len(lines), tip)
		}
		for _, l := range lines {
			if visibleWidth(l) > 80 {
				t.Fatalf("tip line exceeds width 80: %q", l)
			}
		}
	}
}

func TestTipsIncludeThemePicker(t *testing.T) {
	for _, tip := range tipTexts {
		if strings.Contains(tip, "`/theme`") {
			return
		}
	}
	t.Fatal("startup tips do not mention /theme")
}

func TestFormatTipColorRespectsFlag(t *testing.T) {
	colored := formatTip(80, true)
	if !strings.Contains(colored, tipVivid) || !strings.Contains(colored, reset) || !strings.Contains(colored, "Tip: ") {
		t.Fatalf("colored tip missing vivid styling: %q", colored)
	}
	plain := formatTip(80, false)
	if strings.Contains(plain, "\x1b") {
		t.Fatalf("plain tip should not contain ANSI codes: %q", plain)
	}
	if !strings.Contains(plain, "Tip: ") {
		t.Fatalf("plain tip missing prefix: %q", plain)
	}
}

func TestFormatTipStaysWithinTwoLinesOnNarrowTerminals(t *testing.T) {
	for _, width := range []int{40, 30, 20} {
		got := formatTip(width, false)
		lines := strings.Split(got, "\n")
		if len(lines) > 2 {
			t.Fatalf("width %d produced %d lines: %q", width, len(lines), got)
		}
		for _, l := range lines {
			if visibleWidth(l) > width {
				t.Fatalf("width %d line exceeds width: %q", width, l)
			}
		}
	}
}

func TestPrintHeaderShowsTipWithoutToolSummary(t *testing.T) {
	var out bytes.Buffer
	u := &UI{runner: statusRunner{}, view: TerminalView{display: newHistoryWriter(&out), width: 80, statusActive: true}}
	u.termView().PrintHeader()
	got := out.String()
	if strings.Contains(got, "Tools enabled:") || strings.Contains(got, "Tools disabled:") {
		t.Fatalf("header should omit tools block: %q", got)
	}
	tip := strings.Index(got, "Tip: ")
	if tip < 0 {
		t.Fatalf("header missing tip block: %q", got)
	}
}

func TestPrintTipWritesTipLine(t *testing.T) {
	var out bytes.Buffer
	u := &UI{runner: statusRunner{}, view: TerminalView{display: newHistoryWriter(&out), width: 80}}
	u.termView().PrintTip()
	got := out.String()
	if !strings.Contains(got, "Tip: ") {
		t.Fatalf("printTip output missing tip: %q", got)
	}
	// printTip with nil out must fall back to plain text without panicking.
	if strings.Contains(got, "\x1b") {
		t.Fatalf("nil-out tip should be plain text: %q", got)
	}
}
