package tui

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"qcode/internal/llm"
	"qcode/internal/session"
)

// Explicit zero must render as zero, never as unknown/unavailable.
func TestUsageReportExplicitZero(t *testing.T) {
	s := llm.SessionUsage{
		Requests: 2, InputReported: 2, OutputReported: 2,
		InputTokens: 0, OutputTokens: 0, TotalTokens: 0,
		CacheReadReported: 2, CacheWriteReported: 2,
		CacheReadTokens: 0, CacheWriteTokens: 0,
	}
	report := formatUsageReport(s)
	for _, want := range []string{
		"Input tokens    0",
		"Output tokens   0",
		"Total tokens    0",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("report missing %q:\n%s", want, report)
		}
	}
	if strings.Contains(report, "Input tokens    unavailable") {
		t.Fatalf("explicit zero shown as unavailable:\n%s", report)
	}
	label := usageLabelFor(tokenRunner{usage: s}, false)
	if label != "I:0 O:0 T:0" {
		t.Fatalf("explicit-zero label = %q", label)
	}
}

// All missing must show unknown in the compact line and unavailable in detail.
func TestUsageReportAllMissing(t *testing.T) {
	s := llm.SessionUsage{Requests: 2, Missing: 2}
	if got := usageLabelFor(tokenRunner{usage: s}, true); got != "unknown" {
		t.Fatalf("all-missing label = %q", got)
	}
	report := formatUsageReport(s)
	for _, want := range []string{
		"Input tokens    unavailable",
		"Output tokens   unavailable",
		"Total tokens    unavailable",
		"Cache-read      unavailable",
		"Cache-write     unavailable",
		"Missing         2 completions",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("report missing %q:\n%s", want, report)
		}
	}
}

// Partially reported sums use the "reported for m/n" shape.
func TestUsageReportPartialCoverage(t *testing.T) {
	s := llm.SessionUsage{
		Requests:    3,
		InputTokens: 500, InputReported: 2,
		OutputTokens: 300, OutputReported: 1,
		TotalTokens:     800,
		CacheReadTokens: 400, CacheReadReported: 1,
		CacheWriteTokens: 0, CacheWriteReported: 0,
		Missing:               1,
		CacheRatioInputTokens: 250, CacheRatioReadTokens: 200, CacheRatioRequests: 1,
	}
	report := formatUsageReport(s)
	for _, want := range []string{
		"Input tokens    500 (reported for 2/3 requests)",
		"Output tokens   300 (reported for 1/3 requests)",
		"input reported for 2/3, output for 1/3 requests",
		"Cache-read      400 (reported for 1/3 requests)",
		"Cache-write     unavailable",
		"80.0% (reported subset)",
		"based on 1/3 requests",
		"Missing         1 completions",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("report missing %q:\n%s", want, report)
		}
	}
	// Compact line must mark the partial total.
	label := usageLabelFor(tokenRunner{usage: s}, true)
	if !strings.Contains(label, "?") {
		t.Fatalf("partial label missing ?: %q", label)
	}
	// Cache-write with zero coverage is unavailable, never zero.
	if strings.Contains(report, "Cache-write     0") {
		t.Fatalf("cache-write zero coverage shown as zero:\n%s", report)
	}
}

// Input-only and output-only requests mark the missing side without showing zero.
func TestUsageLabelInputOnlyOutputOnly(t *testing.T) {
	inputOnly := llm.SessionUsage{Requests: 2, InputReported: 2, InputTokens: 500, TotalTokens: 500}
	label := usageLabelFor(tokenRunner{usage: inputOnly}, true)
	if !strings.Contains(label, "I:500") || !strings.Contains(label, "O:?") || !strings.Contains(label, "?") {
		t.Fatalf("input-only label = %q", label)
	}
	outputOnly := llm.SessionUsage{Requests: 2, OutputReported: 2, OutputTokens: 300, TotalTokens: 300}
	label = usageLabelFor(tokenRunner{usage: outputOnly}, false)
	if !strings.Contains(label, "O:300") || !strings.Contains(label, "I:?") || !strings.Contains(label, "?") {
		t.Fatalf("output-only label = %q", label)
	}
}

// Legacy totals stay uncertain and keep the marker.
func TestUsageReportLegacyUncertain(t *testing.T) {
	s := llm.SessionUsage{InputTokens: 500, OutputTokens: 80, TotalTokens: 580, Missing: 1, LegacyUncertain: true}
	label := usageLabelFor(tokenRunner{usage: s}, true)
	if !strings.Contains(label, "?") {
		t.Fatalf("legacy label missing ?: %q", label)
	}
	report := formatUsageReport(s)
	if !strings.Contains(report, "Legacy          yes") {
		t.Fatalf("legacy line missing:\n%s", report)
	}
}

// Mixed providers accumulate as plain token sums.
func TestUsageReportMixedProvidersAreTokenSums(t *testing.T) {
	var s llm.SessionUsage
	s.Add(llm.NewUsage(llm.IntPtr(100), llm.IntPtr(10), llm.IntPtr(60), nil, nil, nil))
	s.Add(llm.NewUsage(llm.IntPtr(200), llm.IntPtr(20), nil, nil, nil, nil))
	if s.InputTokens != 300 || s.OutputTokens != 30 || s.TotalTokens != 330 {
		t.Fatalf("mixed sums = %+v", s)
	}
	report := formatUsageReport(s)
	if !strings.Contains(report, "Input tokens    300") || !strings.Contains(report, "Total tokens    330") {
		t.Fatalf("mixed report:\n%s", report)
	}
}

// Empty session shows zero and names the empty state.
func TestUsageReportNoRequests(t *testing.T) {
	report := formatUsageReport(llm.SessionUsage{})
	if !strings.Contains(report, "no requests yet") {
		t.Fatalf("empty header:\n%s", report)
	}
	if !strings.Contains(report, "Input tokens    0") {
		t.Fatalf("empty input:\n%s", report)
	}
	if got := usageLabelFor(tokenRunner{usage: llm.SessionUsage{}}, false); got != "I:0 O:0 T:0" {
		t.Fatalf("empty label = %q", got)
	}
	// Paired ratio with no eligible input is unavailable.
	if !strings.Contains(report, "Cached share    unavailable (reported subset)") {
		t.Fatalf("empty ratio:\n%s", report)
	}
}

// Narrow-width and ASCII/Unicode status layouts keep the compact line valid.
func TestUsageStatusNarrowASCIIUnicode(t *testing.T) {
	for _, unicode := range []bool{true, false} {
		for _, width := range []int{30, 36, 80, 120} {
			label := usageLabelFor(tokenRunner{usage: llm.SessionUsage{
				Requests: 3, InputReported: 2, InputTokens: 1500,
				OutputReported: 3, OutputTokens: 300, TotalTokens: 1800, Missing: 1,
			}}, unicode)
			bar := statusBar("openai", "gpt", "/w", width, unicode, false, "73% left", label, "2/32")
			for _, line := range strings.Split(bar, "\n") {
				if visibleWidth(line) > width {
					t.Fatalf("unicode=%v width=%d overflow: %q", unicode, width, bar)
				}
				if strings.HasPrefix(line, " ") {
					t.Fatalf("not left-aligned: %q", bar)
				}
			}
			if width >= 80 && !strings.Contains(bar, "I:") {
				t.Fatalf("compact tokens dropped unexpectedly: %q", bar)
			}
			// Full cache statistics never belong in the narrow bar.
			if strings.Contains(bar, "Cache-read") || strings.Contains(bar, "Cached input share") {
				t.Fatalf("detailed cache leaked into status bar: %q", bar)
			}
		}
	}
	unicodeLabel := usageLabelFor(tokenRunner{usage: llm.SessionUsage{InputTokens: 1200, OutputTokens: 340, TotalTokens: 1540, Requests: 2, InputReported: 2, OutputReported: 2}}, true)
	if !strings.Contains(unicodeLabel, "Σ:") {
		t.Fatalf("unicode total marker = %q", unicodeLabel)
	}
	asciiLabel := usageLabelFor(tokenRunner{usage: llm.SessionUsage{InputTokens: 1200, OutputTokens: 340, TotalTokens: 1540, Requests: 2, InputReported: 2, OutputReported: 2}}, false)
	if !strings.Contains(asciiLabel, "T:") || strings.Contains(asciiLabel, "Σ:") {
		t.Fatalf("ascii total marker = %q", asciiLabel)
	}
}

// /usage reads the active agent, so tab switches change the view.
func TestUsageCommandActiveTabSwitching(t *testing.T) {
	var output bytes.Buffer
	u := &UI{view: TerminalView{display: newHistoryWriter(&output)}}
	u.runner = tokenRunner{usage: llm.SessionUsage{Requests: 1, InputReported: 1, InputTokens: 100, OutputReported: 1, OutputTokens: 10, TotalTokens: 110}}
	u.handleUsageCommand([]string{"/usage"})
	first := output.String()
	output.Reset()
	u.runner = tokenRunner{usage: llm.SessionUsage{Requests: 1, InputReported: 1, InputTokens: 900, OutputReported: 1, OutputTokens: 90, TotalTokens: 990}}
	u.handleUsageCommand([]string{"/usage"})
	second := output.String()
	if !strings.Contains(first, "Input tokens    100") || !strings.Contains(second, "Input tokens    900") {
		t.Fatalf("tab switch did not change view:\n%s\n---\n%s", first, second)
	}
}

// /usage is read-only and safe while the agent is running.
func TestUsageCommandSafeWhileRunning(t *testing.T) {
	var output bytes.Buffer
	usage := llm.SessionUsage{Requests: 2, InputReported: 2, InputTokens: 500, OutputReported: 2, OutputTokens: 50, TotalTokens: 550}
	u := &UI{
		runner:      tokenRunner{usage: usage},
		manager:     &layoutManager{states: map[string]session.Status{"main": session.StatusRunning}},
		activeAgent: "main",
		view:        TerminalView{display: newHistoryWriter(&output)},
	}
	u.handleUsageCommand([]string{"/usage"})
	if !strings.Contains(output.String(), "Input tokens    500") {
		t.Fatalf("running agent usage missing:\n%s", output.String())
	}
	// Read-only: the snapshot is unchanged and no usage error is printed.
	if got := u.runner.(tokenRunner).usage; got != usage {
		t.Fatalf("runner mutated: %+v", got)
	}
	u.handleUsageCommand([]string{"/usage", "extra"})
	if !strings.Contains(output.String(), "Usage: /usage") {
		t.Fatalf("bad args did not print usage:\n%s", output.String())
	}
}

// Ratio wording and rounding.
func TestUsageReportCachedShareRounding(t *testing.T) {
	s := llm.SessionUsage{Requests: 3, CacheRatioInputTokens: 3, CacheRatioReadTokens: 1, CacheRatioRequests: 2}
	report := formatUsageReport(s)
	if !strings.Contains(report, "33.3% (reported subset)") || !strings.Contains(report, "based on 2/3 requests") {
		t.Fatalf("rounding:\n%s", report)
	}
	if strings.Contains(strings.ToLower(report), "hit rate") {
		t.Fatalf("ratio uses forbidden rate language:\n%s", report)
	}
	empty := formatUsageReport(llm.SessionUsage{Requests: 2})
	if !strings.Contains(empty, "Cached share    unavailable (reported subset)") {
		t.Fatalf("zero denominator:\n%s", empty)
	}
}

type diagnosticRunner struct {
	tokenRunner
	status llm.CacheComparisonStatus
	diag   *llm.ResponsesCacheDiagnostics
	recent []llm.RequestUsage
}

func (r diagnosticRunner) LastCacheComparison() (llm.CacheComparisonStatus, *llm.ResponsesCacheDiagnostics) {
	return r.status, r.diag
}

func (r diagnosticRunner) RecentUsage() []llm.RequestUsage {
	return r.recent
}

func TestUsageCommandShowsReportedShareAndOutcomes(t *testing.T) {
	var s llm.SessionUsage
	s.Add(llm.NewUsage(llm.IntPtr(10000), nil, llm.IntPtr(1), nil, nil, nil))
	s.AddResult(nil, context.Canceled)
	s.Add(nil)
	var out bytes.Buffer
	u := UI{runner: diagnosticRunner{tokenRunner: tokenRunner{usage: s}, status: llm.CacheComparisonRequested, diag: &llm.ResponsesCacheDiagnostics{Type: "cache_miss", Reason: "tools_changed"}}, view: TerminalView{display: newHistoryWriter(&out)}}
	u.handleUsageCommand([]string{"/usage"})
	for _, want := range []string{
		"<0.1% (reported subset)",
		"based on 1/3 requests",
		"1 / 10,000 input cached",
		"Missing         1 completions",
		"Failed          1 requests without usage",
		`Comparison      "cache_miss" ("tools_changed")`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in report:\n%s", want, out.String())
		}
	}
}

func TestUsageCommandShowsRollingRecentRequests(t *testing.T) {
	var s llm.SessionUsage
	u1 := llm.NewUsage(llm.IntPtr(4000), llm.IntPtr(100), llm.IntPtr(0), llm.IntPtr(3800), nil, nil)
	u2 := llm.NewUsage(llm.IntPtr(4200), llm.IntPtr(120), llm.IntPtr(3800), nil, nil, nil)
	u3 := llm.NewUsage(llm.IntPtr(1000), llm.IntPtr(50), llm.IntPtr(700), llm.IntPtr(100), llm.IntPtr(200), nil)
	u4 := llm.NewUsage(llm.IntPtr(0), llm.IntPtr(0), llm.IntPtr(0), llm.IntPtr(0), llm.IntPtr(0), nil)
	s.Add(u1)
	s.Add(u2)
	s.Add(u3)
	s.Add(u4)
	s.AddResult(nil, context.Canceled)

	recent := []llm.RequestUsage{
		{Index: 3, Model: "gpt-6.2-sol", Usage: u1, CacheDiagnostics: &llm.ResponsesCacheDiagnostics{Type: "cache_miss", Reason: "tools_changed"}},
		{Index: 4, Model: "gpt-6.2-sol", Usage: u2, CacheDiagnostics: &llm.ResponsesCacheDiagnostics{Type: "cache_hit"}},
		{Index: 5, Model: "qwen3.6-plus", Usage: u3},
		{Index: 6, Model: "gpt-6.2-sol", Usage: u4},
		{Index: 7, Model: "llama3", Usage: nil, Failed: true},
	}

	var out bytes.Buffer
	u := UI{
		runner: diagnosticRunner{
			tokenRunner: tokenRunner{usage: s},
			status:      llm.CacheComparisonRequested,
			diag:        &llm.ResponsesCacheDiagnostics{Type: "cache_hit"},
			recent:      recent,
		},
		view: TerminalView{display: newHistoryWriter(&out)},
	}
	u.handleUsageCommand([]string{"/usage"})
	report := out.String()
	for _, want := range []string{
		"Recent requests (last 5)",
		"#3 gpt-6.2-sol",
		"input 4,000 | cached 0 | write 3,800",
		`diag "cache_miss" ("tools_changed")`,
		"#4 gpt-6.2-sol",
		"input 4,200 | cached 3,800 | write unknown",
		`diag "cache_hit"`,
		"#5 qwen3.6-plus",
		"input 1,000 | cached 700 | write 100 | uncached 200",
		"#6 gpt-6.2-sol",
		"input 0 | cached 0 | write 0 | uncached 0",
		"#7 llama3 [failed]",
		"input unknown | cached unknown | write unknown",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("missing %q in report:\n%s", want, report)
		}
	}
	if strings.Contains(strings.ToLower(report), "hit rate") {
		t.Fatalf("report uses forbidden rate language:\n%s", report)
	}
	if got := formatRecentUsage(nil); got != "" {
		t.Fatalf("empty recent usage = %q, want empty", got)
	}
}

func TestUsageCommandComparisonWithNoProviderReport(t *testing.T) {
	for _, tc := range []struct {
		status llm.CacheComparisonStatus
		want   string
	}{
		{"", ""},
		{llm.CacheComparisonNoBaseline, "skipped (no previous completed response ID)"},
		{llm.CacheComparisonRequested, "requested, but the provider returned no usable diagnostics"},
		{llm.CacheComparisonRetriedWithoutID, "retried without comparison after a cache-field rejection"},
	} {
		var out bytes.Buffer
		u := UI{runner: diagnosticRunner{status: tc.status}, view: TerminalView{display: newHistoryWriter(&out)}}
		u.handleUsageCommand([]string{"/usage"})
		hasComp := strings.Contains(out.String(), "Comparison")
		if hasComp != (tc.want != "") {
			t.Errorf("status %q: comparison presence=%v want=%v\n%s", tc.status, hasComp, tc.want != "", out.String())
		}
		if tc.want != "" {
			collapsed := strings.Join(strings.Fields(out.String()), " ")
			if !strings.Contains(collapsed, tc.want) {
				t.Errorf("status %q: missing %q in report:\n%s", tc.status, tc.want, out.String())
			}
		}
	}
}

// Ollama never reports cache reads: zero coverage stays unavailable, never zero.
func TestUsageReportOllamaCacheReadUnavailable(t *testing.T) {
	s := llm.SessionUsage{
		Requests: 2, InputReported: 2, InputTokens: 400,
		OutputReported: 2, OutputTokens: 80, TotalTokens: 480,
	}
	report := formatUsageReport(s)
	if !strings.Contains(report, "Cache-read      unavailable") {
		t.Fatalf("ollama cache-read:\n%s", report)
	}
	if strings.Contains(report, "Cache-read      0") {
		t.Fatalf("ollama cache-read shown as zero:\n%s", report)
	}
}

// /help knows /usage via the shared command table.
func TestUsageHelpListsCommand(t *testing.T) {
	if _, ok := findSlashCommand("/usage"); !ok {
		t.Fatal("/usage missing from slashCommands")
	}
	if _, ok := findSlashCommand("usage"); !ok {
		t.Fatal("usage without slash missing")
	}
	var output bytes.Buffer
	u := &UI{view: TerminalView{display: newHistoryWriter(&output), width: 100}}
	u.printCommandHelp(nil)
	if !strings.Contains(output.String(), "/usage") {
		t.Fatalf("help list missing /usage:\n%s", output.String())
	}
	output.Reset()
	u.printCommandHelp([]string{"/usage"})
	if !strings.Contains(output.String(), "/usage") {
		t.Fatalf("help detail missing /usage:\n%s", output.String())
	}
}

type contextUsageRunner struct {
	diagnosticRunner
	used, capacity   int
	known, estimated bool
}

func (r contextUsageRunner) ContextUsage() (int, int, bool, bool) {
	return r.used, r.capacity, r.known, r.estimated
}

func TestUsageReportShowsContextAndCurrentCacheWithColor(t *testing.T) {
	var s llm.SessionUsage
	u1 := llm.NewUsage(llm.IntPtr(10000), llm.IntPtr(1200), llm.IntPtr(8000), llm.IntPtr(500), llm.IntPtr(1500), nil)
	s.Add(u1)
	recent := []llm.RequestUsage{
		{
			Index: 1,
			Model: "gpt-5.6-luna",
			Usage: u1,
			CacheDiagnostics: &llm.ResponsesCacheDiagnostics{
				Type:                     "cache_hit",
				ComparisonReusableTokens: llm.IntPtr(8000),
			},
		},
	}
	runner := contextUsageRunner{
		diagnosticRunner: diagnosticRunner{
			tokenRunner: tokenRunner{usage: s},
			status:      llm.CacheComparisonRequested,
			diag:        &llm.ResponsesCacheDiagnostics{Type: "cache_hit"},
			recent:      recent,
		},
		used:      25600,
		capacity:  128000,
		known:     true,
		estimated: true,
	}
	data := usageReportData{
		session:          runner.SessionUsage(),
		context:          usageContextFromRunner(runner),
		comparisonStatus: runner.status,
		comparisonDiag:   runner.diag,
		recent:           runner.recent,
		provider:         "openai",
		model:            "gpt-5.6-luna",
	}
	plain := renderUsageReport(data, true, false)
	styled := renderUsageReport(data, true, true)
	if stripSessionEscapes(styled) != plain {
		t.Fatalf("styled and plain text differ:\nstyled=%q\nplain=%q", stripSessionEscapes(styled), plain)
	}
	for _, want := range []string{
		"◆ Usage for active agent (1 request) · OpenAI / gpt-5.6-luna",
		"▸ Context",
		"Remaining       ▰▰▰▰▰▰▰▰▱▱  ~80.0% left (~20.0% used)",
		"Used context    ~25,600 tokens (25.6K)",
		"Total context   128,000 tokens (128K)",
		"Left context    ~102,400 tokens (102.4K)",
		"▸ Tokens",
		"↑ Input tokens  10,000 (10K)",
		"↓ Output tokens 1,200 (1.2K)",
		"Σ Total tokens  11,200 (11.2K)",
		"▸ Cache",
		"Cached share    ▰▰▰▰▰▰▰▰▱▱  80.0% (reported subset)",
		"based on 1/1 requests · 8,000 / 10,000 input cached",
		"Current cache   #1 gpt-5.6-luna · 80.0% cached · cache_hit",
		"read 8,000 · write 500 · uncached 1,500",
		"reusable 8,000",
		"Cache-read      8,000 (8K)",
		"Cache-write     500",
		`Comparison      "cache_hit"`,
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("plain report missing %q:\n%s", want, plain)
		}
	}
	for i, line := range strings.Split(plain, "\n") {
		if visibleWidth(line) > usageMaxWidth {
			t.Errorf("plain line %d exceeds %d cols (%d): %q", i, usageMaxWidth, visibleWidth(line), line)
		}
	}
	if !strings.Contains(styled, bold+magenta) || !strings.Contains(styled, green) || !strings.Contains(styled, cyan) {
		t.Fatalf("styled report missing semantic colors: %q", styled)
	}
	if strings.Contains(strings.ToLower(plain), "hit rate") {
		t.Fatalf("report uses forbidden rate language:\n%s", plain)
	}

	// Verify low remaining context (15% left = 85% used) fills only 2 of 10 cells in red, matching CTX in the status line.
	lowData := data
	lowData.context = usageContextInfo{available: true, used: 108800, capacity: 128000, known: true, estimated: true}
	lowStyled := renderUsageReport(lowData, true, true)
	lowPlain := stripSessionEscapes(lowStyled)
	if !strings.Contains(lowPlain, "Remaining       ▰▰▱▱▱▱▱▱▱▱  ~15.0% left (~85.0% used)") {
		t.Fatalf("low remaining context bar wrong:\n%s", lowPlain)
	}
	if !strings.Contains(lowStyled, red+"▰▰"+reset) {
		t.Fatalf("low remaining context bar should be red: %q", lowStyled)
	}

	ascii := renderUsageReport(data, false, false)
	if strings.ContainsAny(ascii, "◆▸▰▱↑↓Σ·") {
		t.Fatalf("ASCII usage report contained Unicode glyphs:\n%s", ascii)
	}
	if !strings.Contains(ascii, "Remaining       ########--  ~80.0% left (~20.0% used)") {
		t.Fatalf("ASCII context bar wrong:\n%s", ascii)
	}
	if !strings.Contains(ascii, "Used context    ~25,600 tokens (25.6K)") || !strings.Contains(ascii, "Total context   128,000 tokens (128K)") {
		t.Fatalf("ASCII usage report missing context sizes:\n%s", ascii)
	}
	for i, line := range strings.Split(ascii, "\n") {
		if visibleWidth(line) > usageMaxWidth {
			t.Errorf("ASCII line %d exceeds %d cols (%d): %q", i, usageMaxWidth, visibleWidth(line), line)
		}
	}
}
