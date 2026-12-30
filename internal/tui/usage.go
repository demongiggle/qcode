package tui

import (
	"fmt"
	"strings"

	"qcode/internal/llm"
)

func (u *UI) usageLabel() string {
	return usageLabelFor(u.runner, u.view.unicode)
}

func usageLabelFor(value Runner, unicode bool) string {
	runner, ok := value.(interface{ SessionUsage() llm.SessionUsage })
	if !ok {
		return "unknown"
	}
	s := runner.SessionUsage()
	if s.Missing > 0 && s.TotalTokens == 0 && s.Requests == 0 {
		return "unknown"
	}
	if s.Requests > 0 && s.InputReported == 0 && s.OutputReported == 0 {
		return "unknown"
	}
	suffix := ""
	if s.Missing > 0 || s.LegacyUncertain {
		suffix = "?"
	} else if s.Requests > 0 && (s.InputReported < s.Requests || s.OutputReported < s.Requests) {
		// Partial subtotal: some completions omitted one side.
		suffix = "?"
	}
	inputStr := compactTokenCount(s.InputTokens)
	outputStr := compactTokenCount(s.OutputTokens)
	if s.Requests > 0 {
		// Never display an unreported side as a reported zero.
		if s.InputReported == 0 {
			inputStr = "?"
		}
		if s.OutputReported == 0 {
			outputStr = "?"
		}
	}
	label := fmt.Sprintf("I:%s O:%s%s", inputStr, outputStr, suffix)
	label += interfaceGlyph(unicode, " Σ:", " T:") + compactTokenCount(s.TotalTokens)
	return label
}

func (u *UI) stepsLabel() string {
	return stepsLabelFor(u.runner)
}

func stepsLabelFor(value Runner) string {
	runner, ok := value.(stepRunner)
	if !ok {
		return ""
	}
	current, maximum := runner.StepProgress()
	return fmt.Sprintf("%d/%d", current, maximum)
}

func compactTokenCount(tokens int) string {
	if tokens < 1000 {
		return fmt.Sprintf("%d", tokens)
	}
	if tokens < 1_000_000 {
		return compactTokenUnit(tokens, 1000, "K")
	}
	return compactTokenUnit(tokens, 1_000_000, "M")
}

// formatReportedSum renders a session sum with its request coverage. A fully
// reported sum prints as a bare number; a partially reported sum appends its
// coverage as "500 (reported for 2/3 requests)". Zero coverage prints as
// "unavailable" so unreported sides (for example Ollama cache reads, which
// are never reported) are never shown as a reported zero. An empty session
// with no requests prints "0".
func formatReportedSum(sum, reported, requests int) string {
	if requests == 0 {
		return "0"
	}
	if reported <= 0 {
		return "unavailable"
	}
	if reported < requests {
		return fmt.Sprintf("%d (reported for %d/%d requests)", sum, reported, requests)
	}
	return fmt.Sprintf("%d", sum)
}

// formatTotalTokens renders the session total, which is the sum of known
// input and known output components. Coverage names both sides because the
// total is a partial subtotal when either side is missing.
func formatTotalTokens(s llm.SessionUsage) string {
	if s.Requests == 0 {
		return "0"
	}
	if s.InputReported == 0 && s.OutputReported == 0 {
		return "unavailable"
	}
	if s.InputReported == s.Requests && s.OutputReported == s.Requests {
		return fmt.Sprintf("%d", s.TotalTokens)
	}
	return fmt.Sprintf("%d (input reported for %d/%d requests, output reported for %d/%d requests)",
		s.TotalTokens, s.InputReported, s.Requests, s.OutputReported, s.Requests)
}

// formatCachedShare renders the paired-sum ratio as a cached input share over
// the reported subset. It uses only CacheRatio sums (requests with both known
// input and known cache-read counts) and keeps the reported-subset wording.
// Zero eligible input or zero eligible requests prints as "unavailable".
func formatCachedShare(s llm.SessionUsage) string {
	ratio, ok := s.CacheHitRatio()
	if !ok {
		return "unavailable"
	}
	percent := fmt.Sprintf("%.1f%%", ratio*100)
	if s.CacheRatioReadTokens > 0 && percent == "0.0%" {
		percent = "<0.1%"
	}
	return fmt.Sprintf("%s (based on %d/%d requests), %d of %d input tokens cached",
		percent, s.CacheRatioRequests, s.Requests, s.CacheRatioReadTokens, s.CacheRatioInputTokens)
}

type usageContextInfo struct {
	available bool
	used      int
	capacity  int
	known     bool
	estimated bool
}

type usageReportData struct {
	session          llm.SessionUsage
	context          usageContextInfo
	comparisonStatus llm.CacheComparisonStatus
	comparisonDiag   *llm.ResponsesCacheDiagnostics
	recent           []llm.RequestUsage
	provider         string
	model            string
}

func usageContextFromRunner(value Runner) usageContextInfo {
	if tracker, ok := value.(interface {
		ContextUsage() (used, capacity int, known, estimated bool)
	}); ok {
		used, capacity, known, estimated := tracker.ContextUsage()
		return usageContextInfo{
			available: true,
			used:      max(0, used),
			capacity:  max(0, capacity),
			known:     known && capacity > 0,
			estimated: estimated,
		}
	}
	if tracker, ok := value.(interface {
		ContextCapacity() (int, bool)
		ContextRemaining() (int, bool, bool)
	}); ok {
		capacity, knownCap := tracker.ContextCapacity()
		remaining, knownRem, estimated := tracker.ContextRemaining()
		if knownCap && capacity > 0 {
			used := 0
			if knownRem {
				used = capacity * (100 - max(0, min(100, remaining))) / 100
			}
			return usageContextInfo{
				available: true,
				used:      max(0, used),
				capacity:  capacity,
				known:     true,
				estimated: estimated,
			}
		}
		return usageContextInfo{available: true, estimated: estimated}
	}
	return usageContextInfo{}
}

func formatGroupedInt(n int) string {
	if n < 0 {
		return "-" + formatGroupedInt(-n)
	}
	raw := fmt.Sprintf("%d", n)
	if len(raw) <= 3 {
		return raw
	}
	var b strings.Builder
	rem := len(raw) % 3
	if rem > 0 {
		b.WriteString(raw[:rem])
	}
	for i := rem; i < len(raw); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(raw[i : i+3])
	}
	return b.String()
}

func formatUsageBar(pct float64, width int, style string, unicode, color bool) string {
	if width < 1 {
		width = 20
	}
	clamped := max(0.0, min(100.0, pct))
	filled := int((clamped*float64(width) + 50.0) / 100.0)
	if clamped > 0 && filled == 0 {
		filled = 1
	}
	filled = max(0, min(width, filled))
	on := strings.Repeat(interfaceGlyph(unicode, "▰", "#"), filled)
	off := strings.Repeat(interfaceGlyph(unicode, "▱", "-"), width-filled)
	return panelStyle(on, style, color) + panelStyle(off, gray, color)
}

func formatPercentOneDecimal(numerator, denominator int) string {
	if denominator <= 0 {
		return "0.0%"
	}
	pct := float64(numerator) * 100 / float64(denominator)
	text := fmt.Sprintf("%.1f%%", pct)
	if numerator > 0 && text == "0.0%" {
		return "<0.1%"
	}
	return text
}

func contextHealthStyle(leftPct float64) string {
	switch {
	case leftPct < 20:
		return red
	case leftPct <= 50:
		return yellow
	default:
		return green
	}
}

func cacheShareStyle(ratio float64) string {
	switch {
	case ratio >= 0.5:
		return green
	case ratio >= 0.1:
		return yellow
	case ratio > 0:
		return red
	default:
		return gray
	}
}

func formatContextTokenAmount(tokens int, estimated bool, valueStyle string, color bool) string {
	prefix := ""
	if estimated {
		prefix = "~"
	}
	main := panelStyle(fmt.Sprintf("%s%s tokens", prefix, formatGroupedInt(tokens)), valueStyle, color)
	if tokens >= 1000 {
		main += " " + panelStyle("("+compactTokenCount(tokens)+")", gray, color)
	}
	return main
}

func usageSectionHeading(title string, unicode, color bool) string {
	prefix := ""
	if unicode {
		prefix = panelStyle("▸ ", cyan, color)
	}
	return prefix + panelStyle(title, bold+cyan, color)
}

func styleReportedSum(sum, reported, requests int, valueStyle string, color bool) string {
	raw := formatReportedSum(sum, reported, requests)
	if raw == "unavailable" {
		return panelStyle(raw, gray, color)
	}
	if requests > 0 && reported < requests {
		num, rest, _ := strings.Cut(raw, " ")
		return panelStyle(num, valueStyle, color) + " " + panelStyle(rest, yellow, color)
	}
	styled := panelStyle(raw, valueStyle, color)
	if sum >= 1000 {
		styled += " " + panelStyle("("+compactTokenCount(sum)+")", gray, color)
	}
	return styled
}

func styleTotalTokens(s llm.SessionUsage, color bool) string {
	raw := formatTotalTokens(s)
	if raw == "unavailable" {
		return panelStyle(raw, gray, color)
	}
	if s.Requests > 0 && (s.InputReported < s.Requests || s.OutputReported < s.Requests) {
		num, rest, _ := strings.Cut(raw, " ")
		return panelStyle(num, bold, color) + " " + panelStyle(rest, yellow, color)
	}
	styled := panelStyle(raw, bold, color)
	if s.TotalTokens >= 1000 {
		styled += " " + panelStyle("("+compactTokenCount(s.TotalTokens)+")", gray, color)
	}
	return styled
}

func styleCachedShare(s llm.SessionUsage, color bool) string {
	raw := formatCachedShare(s)
	ratio, ok := s.CacheHitRatio()
	if !ok {
		return panelStyle(raw, gray, color)
	}
	percent, rest, okCut := strings.Cut(raw, " ")
	style := cacheShareStyle(ratio)
	if !okCut {
		return panelStyle(percent, bold+style, color)
	}
	return panelStyle(percent, bold+style, color) + " " + panelStyle(rest, gray, color)
}

func formatCurrentCacheValue(recent []llm.RequestUsage, s llm.SessionUsage, unicode, color bool) string {
	if len(recent) == 0 {
		if s.Requests == 0 {
			return panelStyle("no requests yet", gray, color)
		}
		return panelStyle("no recent request in memory", gray, color)
	}
	sep := panelStyle(interfaceGlyph(unicode, " · ", " | "), gray, color)
	latest := recent[len(recent)-1]
	label := panelStyle(fmt.Sprintf("#%d", latest.Index), bold+cyan, color)
	if latest.Model != "" {
		label += " " + panelStyle(sanitizeDiffLine(latest.Model, "<ESC>"), magenta, color)
	}
	if latest.Failed && latest.Usage.IsAbsent() {
		return label + sep + panelStyle("failed (no usage)", red+bold, color)
	}
	parts := []string{label}
	in, okIn := latest.Usage.KnownInput()
	cr, okCr := latest.Usage.KnownCacheRead()
	cw, okCw := latest.Usage.KnownCacheWrite()
	if okIn && okCr && in > 0 {
		ratio := float64(cr) / float64(in)
		pct := formatPercentOneDecimal(cr, in)
		parts = append(parts, panelStyle(pct+" cached", bold+cacheShareStyle(ratio), color))
	}
	readStyle := gray
	if okCr && cr > 0 {
		readStyle = green
	}
	writeStyle := gray
	if okCw && cw > 0 {
		writeStyle = yellow
	}
	parts = append(parts,
		panelStyle("read=", gray, color)+panelStyle(formatOptionalTokenCount(cr, okCr), readStyle, color),
		panelStyle("write=", gray, color)+panelStyle(formatOptionalTokenCount(cw, okCw), writeStyle, color),
	)
	if uc, okUc := latest.Usage.KnownUncached(); okUc {
		parts = append(parts, panelStyle("uncached=", gray, color)+panelStyle(fmt.Sprintf("%d", uc), cyan, color))
	}
	if latest.CacheDiagnostics != nil && latest.CacheDiagnostics.Type != "" {
		diagStyle := yellow
		switch latest.CacheDiagnostics.Type {
		case "cache_hit":
			diagStyle = bold + green
		case "cache_miss":
			diagStyle = bold + red
		}
		diagText := panelStyle(latest.CacheDiagnostics.Type, diagStyle, color)
		if latest.CacheDiagnostics.Reason != "" {
			diagText += " " + panelStyle("("+latest.CacheDiagnostics.Reason+")", yellow, color)
		}
		if latest.CacheDiagnostics.ComparisonReusableTokens != nil {
			diagText += " " + panelStyle(fmt.Sprintf("reusable=%d", *latest.CacheDiagnostics.ComparisonReusableTokens), gray, color)
		}
		if latest.CacheDiagnostics.CacheMissedTokens != nil {
			diagText += " " + panelStyle(fmt.Sprintf("missed=%d", *latest.CacheDiagnostics.CacheMissedTokens), yellow, color)
		}
		parts = append(parts, diagText)
	}
	if latest.Failed {
		parts = append(parts, panelStyle("[failed]", bold+red, color))
	}
	return strings.Join(parts, sep)
}

func styleComparisonSummary(status llm.CacheComparisonStatus, diag *llm.ResponsesCacheDiagnostics, color bool) string {
	summary := status.Summary(diag)
	if summary == "" {
		return ""
	}
	if !color {
		return summary
	}
	switch {
	case diag != nil && diag.Type == "cache_hit":
		return panelStyle(summary, green, true)
	case diag != nil && diag.Type == "cache_miss":
		return panelStyle(summary, red, true)
	default:
		return panelStyle(summary, yellow, true)
	}
}

// formatUsageReport renders the read-only detailed view for /usage. It is a
// pure function of the session snapshot so active-tab switching shows each
// agent's own totals and concurrent reads stay safe.
func formatUsageReport(s llm.SessionUsage) string {
	return renderUsageReport(usageReportData{session: s}, false, false)
}

func renderUsageReport(data usageReportData, unicode, color bool) string {
	s := data.session
	var reqLabel string
	switch s.Requests {
	case 0:
		reqLabel = "no requests yet"
	case 1:
		reqLabel = "1 request"
	default:
		reqLabel = fmt.Sprintf("%d requests", s.Requests)
	}
	sep := panelStyle(interfaceGlyph(unicode, " · ", " | "), gray, color)
	header := fmt.Sprintf("Usage for active agent (%s):", reqLabel)
	if color {
		icon := ""
		if unicode {
			icon = panelStyle("◆ ", cyan, true)
		}
		header = icon + panelStyle("Usage for active agent", bold+magenta, true) + " " + panelStyle("("+reqLabel+")", cyan, true) + panelStyle(":", gray, true)
	} else if unicode {
		header = "◆ " + header
	}
	if backend := joinFields(" / ", sanitizeDiffLine(providerDisplayName(data.provider), "<ESC>"), sanitizeDiffLine(data.model, "<ESC>")); backend != "" {
		header += sep + panelStyle(backend, cyan, color)
	}

	label := func(name string) string { return panelStyle(name, bold, color) }
	lines := []string{header}

	// Context section
	ctx := data.context
	if ctx.known && ctx.capacity > 0 {
		clampedUsed := min(ctx.capacity, max(0, ctx.used))
		usedPct := float64(clampedUsed) * 100 / float64(ctx.capacity)
		left := max(0, ctx.capacity-clampedUsed)
		leftPct := max(0.0, 100.0-usedPct)
		health := contextHealthStyle(leftPct)
		tilde := ""
		if ctx.estimated {
			tilde = "~"
		}
		usedPctStr := formatPercentOneDecimal(clampedUsed, ctx.capacity)
		leftPctStr := fmt.Sprintf("%.1f%%", leftPct)
		lines = append(lines,
			usageSectionHeading("Context", unicode, color)+"  "+
				formatUsageBar(usedPct, 16, health, unicode, color)+"  "+
				panelStyle(tilde+usedPctStr+" used", bold+health, color)+sep+
				panelStyle(tilde+leftPctStr+" left", gray, color),
			"  "+label("Used context:")+" "+formatContextTokenAmount(ctx.used, ctx.estimated, health, color)+sep+
				label("Total context:")+" "+formatContextTokenAmount(ctx.capacity, false, cyan, color)+sep+
				label("Remaining:")+" "+formatContextTokenAmount(left, ctx.estimated, health, color),
		)
	} else if ctx.available {
		lines = append(lines,
			usageSectionHeading("Context", unicode, color)+"  "+
				label("Used context:")+" "+formatContextTokenAmount(ctx.used, ctx.estimated, cyan, color)+sep+
				label("Total context:")+" "+panelStyle("unavailable", gray, color),
		)
	} else {
		lines = append(lines,
			usageSectionHeading("Context", unicode, color)+"  "+
				label("Used context:")+" "+panelStyle("unavailable", gray, color)+sep+
				label("Total context:")+" "+panelStyle("unavailable", gray, color),
		)
	}

	// Tokens section
	inGlyph, outGlyph, totGlyph := "", "", ""
	if unicode {
		inGlyph = panelStyle("↑ ", cyan, color)
		outGlyph = panelStyle("↓ ", green, color)
		totGlyph = panelStyle("Σ ", magenta, color)
	}
	inLine := inGlyph + label("Input tokens:") + " " + styleReportedSum(s.InputTokens, s.InputReported, s.Requests, cyan, color)
	outLine := outGlyph + label("Output tokens:") + " " + styleReportedSum(s.OutputTokens, s.OutputReported, s.Requests, green, color)
	totLine := totGlyph + label("Total tokens:") + " " + styleTotalTokens(s, color)
	partialTokens := s.Requests > 0 && (s.InputReported < s.Requests || s.OutputReported < s.Requests)
	lines = append(lines, usageSectionHeading("Tokens", unicode, color))
	if partialTokens {
		lines = append(lines, "  "+inLine, "  "+outLine, "  "+totLine)
	} else {
		lines = append(lines, "  "+inLine+sep+outLine+sep+totLine)
	}

	// Cache section (current + session)
	cacheHeading := usageSectionHeading("Cache", unicode, color)
	if ratio, ok := s.CacheHitRatio(); ok {
		pct := formatPercentOneDecimal(s.CacheRatioReadTokens, s.CacheRatioInputTokens)
		style := cacheShareStyle(ratio)
		cacheHeading += "    " + formatUsageBar(ratio*100, 16, style, unicode, color) + "  " + panelStyle(pct+" cached", bold+style, color)
	}
	crLine := label("Cache-read tokens:") + " " + styleReportedSum(s.CacheReadTokens, s.CacheReadReported, s.Requests, green, color)
	cwLine := label("Cache-write tokens:") + " " + styleReportedSum(s.CacheWriteTokens, s.CacheWriteReported, s.Requests, yellow, color)
	partialCache := s.Requests > 0 && ((s.CacheReadReported > 0 && s.CacheReadReported < s.Requests) || (s.CacheWriteReported > 0 && s.CacheWriteReported < s.Requests))
	lines = append(lines,
		cacheHeading,
		"  "+label("Current cache:")+" "+formatCurrentCacheValue(data.recent, s, unicode, color),
		"  "+label("Cached input share (reported subset):")+" "+styleCachedShare(s, color),
	)
	if partialCache {
		lines = append(lines, "  "+crLine, "  "+cwLine)
	} else {
		lines = append(lines, "  "+crLine+sep+cwLine)
	}
	if comp := styleComparisonSummary(data.comparisonStatus, data.comparisonDiag, color); comp != "" {
		lines = append(lines, "  "+label("Last cache comparison:")+" "+comp)
		if fix := data.comparisonDiag.SuggestedFix(); fix != "" {
			lines = append(lines, "  "+panelStyle("Cache tip: "+fix, yellow, color))
		}
	}

	// Recent requests section
	if len(data.recent) > 0 {
		lines = append(lines, usageSectionHeading(fmt.Sprintf("Recent requests (last %d):", len(data.recent)), unicode, color))
		for _, rec := range data.recent {
			lines = append(lines, "  "+formatRecentRequestRow(rec, color))
		}
	}

	// Status & notes
	missingStyle := gray
	if s.Missing > 0 {
		missingStyle = yellow
	}
	failedStyle := gray
	if s.FailedWithoutUsage > 0 {
		failedStyle = red
	}
	legacy := "no"
	legacyStyle := gray
	if s.LegacyUncertain {
		legacy = "yes (restored totals may mix pre-schema-2 zeros with reported counts)"
		legacyStyle = yellow
	}
	missingField := label("Missing completions:") + " " + panelStyle(fmt.Sprintf("%d", s.Missing), missingStyle, color)
	failedField := label("Failed requests without usage:") + " " + panelStyle(fmt.Sprintf("%d", s.FailedWithoutUsage), failedStyle, color)
	legacyField := label("Legacy uncertain totals:") + " " + panelStyle(legacy, legacyStyle, color)
	lines = append(lines, usageSectionHeading("Status", unicode, color))
	if s.LegacyUncertain {
		lines = append(lines, "  "+missingField+sep+failedField, "  "+legacyField)
	} else {
		lines = append(lines, "  "+missingField+sep+failedField+sep+legacyField)
	}
	lines = append(lines,
		"  "+panelStyle("Notes: Cached tokens occupy context and are included in input totals.", dim, color),
		"  "+panelStyle("Unknown means unreported, not zero. Partial subtotals are not bills. Mixed-provider totals are token sums only.", dim, color),
	)
	return strings.Join(lines, "\n")
}

func formatOptionalTokenCount(value int, ok bool) string {
	if !ok {
		return "unknown"
	}
	return fmt.Sprintf("%d", value)
}

func formatRecentRequestRow(rec llm.RequestUsage, color bool) string {
	label := panelStyle(fmt.Sprintf("#%d", rec.Index), bold+cyan, color)
	if rec.Model != "" {
		label += " " + panelStyle(sanitizeDiffLine(rec.Model, "<ESC>"), magenta, color)
	}
	in, okIn := rec.Usage.KnownInput()
	cr, okCr := rec.Usage.KnownCacheRead()
	cw, okCw := rec.Usage.KnownCacheWrite()

	inStyle, crStyle, cwStyle := gray, gray, gray
	if okIn {
		inStyle = cyan
	}
	if okCr && cr > 0 {
		crStyle = green
	}
	if okCw && cw > 0 {
		cwStyle = yellow
	}
	kv := func(k, v, style string) string {
		return panelStyle(k+"=", gray, color) + panelStyle(v, style, color)
	}
	parts := []string{
		kv("input", formatOptionalTokenCount(in, okIn), inStyle),
		kv("cached", formatOptionalTokenCount(cr, okCr), crStyle),
		kv("cache-write", formatOptionalTokenCount(cw, okCw), cwStyle),
	}
	if uc, okUc := rec.Usage.KnownUncached(); okUc {
		parts = append(parts, kv("uncached", fmt.Sprintf("%d", uc), cyan))
	}
	if rec.CacheDiagnostics != nil && rec.CacheDiagnostics.Type != "" {
		diagStyle := yellow
		switch rec.CacheDiagnostics.Type {
		case "cache_hit":
			diagStyle = bold + green
		case "cache_miss":
			diagStyle = bold + red
		}
		diag := panelStyle(fmt.Sprintf("%q", rec.CacheDiagnostics.Type), diagStyle, color)
		if rec.CacheDiagnostics.Reason != "" {
			diag += " " + panelStyle(fmt.Sprintf("(%q)", rec.CacheDiagnostics.Reason), yellow, color)
		}
		parts = append(parts, panelStyle("diag=", gray, color)+diag)
	}
	line := label + panelStyle(": ", gray, color) + strings.Join(parts, panelStyle(", ", gray, color))
	if rec.Failed {
		line += " " + panelStyle("[failed]", bold+red, color)
	}
	return line
}

// formatRecentUsage renders up to the last five requests alongside session
// totals so /usage can distinguish cold writes, small inputs, and repeated
// cache misses. Unknown/unreported values stay "unknown", never "0".
func formatRecentUsage(recent []llm.RequestUsage) string {
	if len(recent) == 0 {
		return ""
	}
	lines := make([]string, 0, len(recent)+1)
	lines = append(lines, fmt.Sprintf("  Recent requests (last %d):", len(recent)))
	for _, rec := range recent {
		lines = append(lines, "    "+formatRecentRequestRow(rec, false))
	}
	return strings.Join(lines, "\n")
}

// handleUsageCommand prints the detailed usage view for the active agent. It
// performs no writes and never touches manager configuration, so it is safe
// to run while that agent is working.
func (u *UI) handleUsageCommand(fields []string) {
	if len(fields) != 1 {
		u.view.PrintSystemMessage(yellow + "Usage: /usage" + reset)
		return
	}
	report := u.usageReport()
	if report == "" {
		report = yellow + "Usage is unavailable." + reset
	}
	u.view.PrintSystemMessage(report)
}

func (u *UI) usageReport() string {
	runner, ok := u.runner.(interface{ SessionUsage() llm.SessionUsage })
	if !ok {
		return ""
	}
	data := usageReportData{
		session:  runner.SessionUsage(),
		context:  usageContextFromRunner(u.runner),
		provider: u.provider,
		model:    u.model,
	}
	if source, ok := u.runner.(interface {
		LastCacheComparison() (llm.CacheComparisonStatus, *llm.ResponsesCacheDiagnostics)
	}); ok {
		data.comparisonStatus, data.comparisonDiag = source.LastCacheComparison()
	}
	if source, ok := u.runner.(interface {
		RecentUsage() []llm.RequestUsage
	}); ok {
		data.recent = source.RecentUsage()
	}
	u.view.mu.Lock()
	unicode := u.view.unicode
	u.view.mu.Unlock()
	return renderUsageReport(data, unicode, u.view.ColorEnabled())
}

func compactTokenUnit(tokens, unit int, suffix string) string {
	scaled := (tokens*10 + unit/2) / unit
	value := fmt.Sprintf("%d", scaled/10)
	if fraction := scaled % 10; fraction != 0 {
		value += fmt.Sprintf(".%d", fraction)
	}
	return value + suffix
}
