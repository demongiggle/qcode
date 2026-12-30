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

const (
	usageIndent     = "  "
	usageLabelWidth = 16
	usageMaxWidth   = 72
	usageBarWidth   = 10
)

func usageRow(prefix, name, value string, color bool) string {
	labelText := prefix + panelStyle(name, bold, color)
	pad := max(1, usageLabelWidth-visibleWidth(labelText))
	return usageIndent + labelText + strings.Repeat(" ", pad) + value
}

func usageCont(value string) string {
	return strings.Repeat(" ", len(usageIndent)+usageLabelWidth) + value
}

func wrapPlainWords(text string, limit int) []string {
	if limit < 8 || visibleWidth(text) <= limit {
		return []string{text}
	}
	words := strings.Fields(text)
	if len(words) == 0 {
		return []string{""}
	}
	var lines []string
	cur := words[0]
	for _, w := range words[1:] {
		if visibleWidth(cur)+1+visibleWidth(w) <= limit {
			cur += " " + w
		} else {
			lines = append(lines, cur)
			cur = w
		}
	}
	lines = append(lines, cur)
	return lines
}

func usageWrappedRows(name, text, style string, color bool) []string {
	wrapped := wrapPlainWords(text, usageMaxWidth-len(usageIndent)-usageLabelWidth)
	rows := make([]string, 0, len(wrapped))
	for i, part := range wrapped {
		styled := panelStyle(part, style, color)
		if i == 0 {
			rows = append(rows, usageRow("", name, styled, color))
		} else {
			rows = append(rows, usageCont(styled))
		}
	}
	return rows
}

func formatUsageBar(pct float64, width int, style string, unicode, color bool) string {
	if width < 1 {
		width = usageBarWidth
	}
	clamped := max(0.0, min(100.0, pct))
	filled := int((clamped*float64(width) + 50.0) / 100.0)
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
	if requests == 0 {
		return panelStyle("0", valueStyle, color)
	}
	if reported <= 0 {
		return panelStyle("unavailable", gray, color)
	}
	num := formatGroupedInt(sum)
	if reported < requests {
		return panelStyle(num, valueStyle, color) + " " + panelStyle(fmt.Sprintf("(reported for %d/%d requests)", reported, requests), yellow, color)
	}
	styled := panelStyle(num, valueStyle, color)
	if sum >= 1000 {
		styled += " " + panelStyle("("+compactTokenCount(sum)+")", gray, color)
	}
	return styled
}

func styleTotalTokenLines(s llm.SessionUsage, color bool) (first, detail string) {
	if s.Requests == 0 {
		return panelStyle("0", bold, color), ""
	}
	if s.InputReported == 0 && s.OutputReported == 0 {
		return panelStyle("unavailable", gray, color), ""
	}
	num := formatGroupedInt(s.TotalTokens)
	if s.InputReported == s.Requests && s.OutputReported == s.Requests {
		styled := panelStyle(num, bold, color)
		if s.TotalTokens >= 1000 {
			styled += " " + panelStyle("("+compactTokenCount(s.TotalTokens)+")", gray, color)
		}
		return styled, ""
	}
	cov := fmt.Sprintf("input reported for %d/%d, output for %d/%d requests",
		s.InputReported, s.Requests, s.OutputReported, s.Requests)
	return panelStyle(num, bold, color), panelStyle(cov, yellow, color)
}

func formatCurrentCacheLines(recent []llm.RequestUsage, s llm.SessionUsage, unicode, color bool) []string {
	if len(recent) == 0 {
		if s.Requests == 0 {
			return []string{usageRow("", "Current cache", panelStyle("no requests yet", gray, color), color)}
		}
		return []string{usageRow("", "Current cache", panelStyle("no recent request in memory", gray, color), color)}
	}
	sep := panelStyle(interfaceGlyph(unicode, " · ", " | "), gray, color)
	latest := recent[len(recent)-1]
	headParts := []string{panelStyle(fmt.Sprintf("#%d", latest.Index), bold+cyan, color)}
	if latest.Model != "" {
		headParts[0] += " " + panelStyle(sanitizeDiffLine(latest.Model, "<ESC>"), magenta, color)
	}
	if latest.Failed && latest.Usage.IsAbsent() {
		headParts = append(headParts, panelStyle("failed (no usage)", red+bold, color))
		return []string{usageRow("", "Current cache", strings.Join(headParts, sep), color)}
	}
	in, okIn := latest.Usage.KnownInput()
	cr, okCr := latest.Usage.KnownCacheRead()
	cw, okCw := latest.Usage.KnownCacheWrite()
	if okIn && okCr && in > 0 {
		ratio := float64(cr) / float64(in)
		pct := formatPercentOneDecimal(cr, in)
		headParts = append(headParts, panelStyle(pct+" cached", bold+cacheShareStyle(ratio), color))
	}
	if latest.CacheDiagnostics != nil && latest.CacheDiagnostics.Type != "" {
		diagStyle := yellow
		switch latest.CacheDiagnostics.Type {
		case "cache_hit":
			diagStyle = bold + green
		case "cache_miss":
			diagStyle = bold + red
		}
		headParts = append(headParts, panelStyle(latest.CacheDiagnostics.Type, diagStyle, color))
	}
	if latest.Failed {
		headParts = append(headParts, panelStyle("[failed]", bold+red, color))
	}
	rows := []string{usageRow("", "Current cache", strings.Join(headParts, sep), color)}

	readStyle, writeStyle := gray, gray
	if okCr && cr > 0 {
		readStyle = green
	}
	if okCw && cw > 0 {
		writeStyle = yellow
	}
	readVal := formatOptionalGroupedTokenCount(cr, okCr)
	writeVal := formatOptionalGroupedTokenCount(cw, okCw)
	counts := []string{
		panelStyle("read ", gray, color) + panelStyle(readVal, readStyle, color),
		panelStyle("write ", gray, color) + panelStyle(writeVal, writeStyle, color),
	}
	if uc, okUc := latest.Usage.KnownUncached(); okUc {
		counts = append(counts, panelStyle("uncached ", gray, color)+panelStyle(formatGroupedInt(uc), cyan, color))
	}
	rows = append(rows, usageCont(strings.Join(counts, sep)))

	if d := latest.CacheDiagnostics; d != nil {
		var diagParts []string
		if d.Reason != "" {
			diagParts = append(diagParts, panelStyle("reason: ", gray, color)+panelStyle(d.Reason, yellow, color))
		}
		if d.ComparisonReusableTokens != nil {
			diagParts = append(diagParts, panelStyle("reusable ", gray, color)+panelStyle(formatGroupedInt(*d.ComparisonReusableTokens), cyan, color))
		}
		if d.CacheMissedTokens != nil {
			diagParts = append(diagParts, panelStyle("missed ", gray, color)+panelStyle(formatGroupedInt(*d.CacheMissedTokens), yellow, color))
		}
		if len(diagParts) > 0 {
			rows = append(rows, usageCont(strings.Join(diagParts, sep)))
		}
	}
	return rows
}

func comparisonStyle(diag *llm.ResponsesCacheDiagnostics) string {
	switch {
	case diag != nil && diag.Type == "cache_hit":
		return green
	case diag != nil && diag.Type == "cache_miss":
		return red
	default:
		return yellow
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
	header := fmt.Sprintf("Usage for active agent (%s)", reqLabel)
	if color {
		icon := ""
		if unicode {
			icon = panelStyle("◆ ", cyan, true)
		}
		header = icon + panelStyle("Usage for active agent", bold+magenta, true) + " " + panelStyle("("+reqLabel+")", cyan, true)
	} else if unicode {
		header = "◆ " + header
	}
	if backend := joinFields(" / ", sanitizeDiffLine(providerDisplayName(data.provider), "<ESC>"), sanitizeDiffLine(data.model, "<ESC>")); backend != "" {
		header += sep + panelStyle(backend, cyan, color)
	}

	lines := []string{header}

	// Context section — solid bar represents remaining context, matching CTX in the status line.
	lines = append(lines, usageSectionHeading("Context", unicode, color))
	ctx := data.context
	if ctx.known && ctx.capacity > 0 {
		clampedUsed := min(ctx.capacity, max(0, ctx.used))
		left := max(0, ctx.capacity-clampedUsed)
		leftPct := float64(left) * 100 / float64(ctx.capacity)
		usedPct := max(0.0, 100.0-leftPct)
		health := contextHealthStyle(leftPct)
		tilde := ""
		if ctx.estimated {
			tilde = "~"
		}
		leftPctStr := fmt.Sprintf("%.1f%%", leftPct)
		usedPctStr := formatPercentOneDecimal(clampedUsed, ctx.capacity)
		if clampedUsed == 0 {
			usedPctStr = "0.0%"
		} else if usedPct >= 99.95 && clampedUsed < ctx.capacity {
			usedPctStr = "99.9%"
		}
		barValue := formatUsageBar(leftPct, usageBarWidth, health, unicode, color) + "  " +
			panelStyle(tilde+leftPctStr+" left", bold+health, color) + " " +
			panelStyle("("+tilde+usedPctStr+" used)", gray, color)
		lines = append(lines,
			usageRow("", "Remaining", barValue, color),
			usageRow("", "Used context", formatContextTokenAmount(ctx.used, ctx.estimated, health, color), color),
			usageRow("", "Total context", formatContextTokenAmount(ctx.capacity, false, cyan, color), color),
			usageRow("", "Left context", formatContextTokenAmount(left, ctx.estimated, health, color), color),
		)
	} else if ctx.available {
		lines = append(lines,
			usageRow("", "Used context", formatContextTokenAmount(ctx.used, ctx.estimated, cyan, color), color),
			usageRow("", "Total context", panelStyle("unavailable", gray, color), color),
		)
	} else {
		lines = append(lines,
			usageRow("", "Used / Total", panelStyle("unavailable", gray, color), color),
		)
	}

	// Tokens section
	inGlyph, outGlyph, totGlyph := "", "", ""
	if unicode {
		inGlyph = panelStyle("↑ ", cyan, color)
		outGlyph = panelStyle("↓ ", green, color)
		totGlyph = panelStyle("Σ ", magenta, color)
	}
	totFirst, totDetail := styleTotalTokenLines(s, color)
	lines = append(lines,
		usageSectionHeading("Tokens", unicode, color),
		usageRow(inGlyph, "Input tokens", styleReportedSum(s.InputTokens, s.InputReported, s.Requests, cyan, color), color),
		usageRow(outGlyph, "Output tokens", styleReportedSum(s.OutputTokens, s.OutputReported, s.Requests, green, color), color),
		usageRow(totGlyph, "Total tokens", totFirst, color),
	)
	if totDetail != "" {
		lines = append(lines, usageCont(totDetail))
	}

	// Cache section (session share + current request cache + totals + comparison)
	lines = append(lines, usageSectionHeading("Cache", unicode, color))
	if ratio, ok := s.CacheHitRatio(); ok {
		pct := formatPercentOneDecimal(s.CacheRatioReadTokens, s.CacheRatioInputTokens)
		style := cacheShareStyle(ratio)
		bar := formatUsageBar(ratio*100, usageBarWidth, style, unicode, color)
		lines = append(lines,
			usageRow("", "Cached share", bar+"  "+panelStyle(pct, bold+style, color)+" "+panelStyle("(reported subset)", gray, color), color),
			usageCont(panelStyle(fmt.Sprintf("based on %d/%d requests", s.CacheRatioRequests, s.Requests), gray, color)+
				sep+panelStyle(fmt.Sprintf("%s / %s input cached", formatGroupedInt(s.CacheRatioReadTokens), formatGroupedInt(s.CacheRatioInputTokens)), gray, color)),
		)
	} else {
		lines = append(lines,
			usageRow("", "Cached share", panelStyle("unavailable", gray, color)+" "+panelStyle("(reported subset)", gray, color), color),
		)
	}
	lines = append(lines, formatCurrentCacheLines(data.recent, s, unicode, color)...)
	lines = append(lines,
		usageRow("", "Cache-read", styleReportedSum(s.CacheReadTokens, s.CacheReadReported, s.Requests, green, color), color),
		usageRow("", "Cache-write", styleReportedSum(s.CacheWriteTokens, s.CacheWriteReported, s.Requests, yellow, color), color),
	)
	if summary := data.comparisonStatus.Summary(data.comparisonDiag); summary != "" {
		lines = append(lines, usageWrappedRows("Comparison", summary, comparisonStyle(data.comparisonDiag), color)...)
		if fix := data.comparisonDiag.SuggestedFix(); fix != "" {
			lines = append(lines, usageWrappedRows("Cache tip", fix, yellow, color)...)
		}
	}

	// Recent requests section
	if len(data.recent) > 0 {
		lines = append(lines, usageSectionHeading(fmt.Sprintf("Recent requests (last %d)", len(data.recent)), unicode, color))
		for _, rec := range data.recent {
			lines = append(lines, formatRecentRequestLines(rec, unicode, color)...)
		}
	}

	// Status section
	missingStyle, failedStyle, legacyStyle := gray, gray, gray
	if s.Missing > 0 {
		missingStyle = yellow
	}
	if s.FailedWithoutUsage > 0 {
		failedStyle = red
	}
	legacy := "no"
	if s.LegacyUncertain {
		legacy = "yes (restored totals may mix pre-schema-2 zeros with reported counts)"
		legacyStyle = yellow
	}
	lines = append(lines,
		usageSectionHeading("Status", unicode, color),
		usageRow("", "Missing", panelStyle(fmt.Sprintf("%d", s.Missing), missingStyle, color)+" "+panelStyle("completions", gray, color), color),
		usageRow("", "Failed", panelStyle(fmt.Sprintf("%d", s.FailedWithoutUsage), failedStyle, color)+" "+panelStyle("requests without usage", gray, color), color),
	)
	lines = append(lines, usageWrappedRows("Legacy", legacy, legacyStyle, color)...)

	// Notes section
	lines = append(lines,
		usageSectionHeading("Notes", unicode, color),
		usageIndent+panelStyle("Cached tokens occupy context and are included in input totals.", dim, color),
		usageIndent+panelStyle("Unknown means unreported, not zero. Partial subtotals are not bills.", dim, color),
		usageIndent+panelStyle("Mixed-provider totals are token sums only.", dim, color),
	)
	return strings.Join(lines, "\n")
}

func formatOptionalGroupedTokenCount(value int, ok bool) string {
	if !ok {
		return "unknown"
	}
	return formatGroupedInt(value)
}

func formatRecentRequestLines(rec llm.RequestUsage, unicode, color bool) []string {
	sep := panelStyle(interfaceGlyph(unicode, " · ", " | "), gray, color)
	head := usageIndent + panelStyle(fmt.Sprintf("#%d", rec.Index), bold+cyan, color)
	if rec.Model != "" {
		head += " " + panelStyle(sanitizeDiffLine(rec.Model, "<ESC>"), magenta, color)
	}
	if rec.Failed {
		head += " " + panelStyle("[failed]", bold+red, color)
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
		return panelStyle(k+" ", gray, color) + panelStyle(v, style, color)
	}
	parts := []string{
		kv("input", formatOptionalGroupedTokenCount(in, okIn), inStyle),
		kv("cached", formatOptionalGroupedTokenCount(cr, okCr), crStyle),
		kv("write", formatOptionalGroupedTokenCount(cw, okCw), cwStyle),
	}
	if uc, okUc := rec.Usage.KnownUncached(); okUc {
		parts = append(parts, kv("uncached", formatGroupedInt(uc), cyan))
	}
	rows := []string{head, "      " + strings.Join(parts, sep)}
	if rec.CacheDiagnostics != nil && rec.CacheDiagnostics.Type != "" {
		diagStyle := yellow
		switch rec.CacheDiagnostics.Type {
		case "cache_hit":
			diagStyle = bold + green
		case "cache_miss":
			diagStyle = bold + red
		}
		diag := panelStyle("diag ", gray, color) + panelStyle(fmt.Sprintf("%q", rec.CacheDiagnostics.Type), diagStyle, color)
		if rec.CacheDiagnostics.Reason != "" {
			diag += " " + panelStyle(fmt.Sprintf("(%q)", rec.CacheDiagnostics.Reason), yellow, color)
		}
		rows = append(rows, "      "+diag)
	}
	return rows
}

// formatRecentUsage renders up to the last five requests alongside session
// totals so /usage can distinguish cold writes, small inputs, and repeated
// cache misses. Unknown/unreported values stay "unknown", never "0".
func formatRecentUsage(recent []llm.RequestUsage) string {
	if len(recent) == 0 {
		return ""
	}
	lines := make([]string, 0, len(recent)*2+1)
	lines = append(lines, fmt.Sprintf("Recent requests (last %d)", len(recent)))
	for _, rec := range recent {
		lines = append(lines, formatRecentRequestLines(rec, false, false)...)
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
