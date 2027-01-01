package tui

import (
	"bytes"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"unicode"

	"qcode/internal/redaction"
	"qcode/internal/transcript"
)

const (
	italic             = "\x1b[3m"
	underline          = "\x1b[4m"
	strikethrough      = "\x1b[9m"
	blue               = "\x1b[34m"
	magenta            = "\x1b[35m"
	gray               = "\x1b[90m"
	maxDiffPreviewRows = 10
)

// MarkdownWriter renders complete Markdown lines as ANSI-styled terminal text.
// Buffering by line keeps syntax correct when a provider splits a delimiter
// such as ** or ``` across streamed chunks.
type MarkdownWriter struct {
	policy        *redaction.Policy
	stream        *redaction.Stream
	out           io.Writer
	renderOut     io.Writer
	plainLineOpen bool
	enabled       bool
	width         int
	unicode       bool
	active        bool
	inFence       bool
	thinking      bool
	thinkingFence bool
	diffs         bool
	stateMu       sync.Mutex
	diffMu        sync.Mutex
	diffList      []string
	buffer        bytes.Buffer
	table         []markdownTableLine
}

func NewMarkdownWriter(out io.Writer, enabled bool, width ...int) *MarkdownWriter {
	writer := &MarkdownWriter{out: out, enabled: enabled, unicode: true}
	if len(width) > 0 {
		writer.width = width[0]
	}
	return writer
}

func (w *MarkdownWriter) OutputGroupsEnabled() bool { return transcript.Grouped(w.out) }

func (w *MarkdownWriter) NewOutputGroup() io.Writer { return transcript.NewGroup(w.out) }

func (w *MarkdownWriter) WriteNotice(message string) {
	transcript.PrintNotice(w.out, message)
}

func (w *MarkdownWriter) output() io.Writer {
	if w.renderOut != nil {
		return w.renderOut
	}
	return w.out
}

func (w *MarkdownWriter) SetUnicode(enabled bool) {
	w.stateMu.Lock()
	w.unicode = enabled
	w.stateMu.Unlock()
}

func (w *MarkdownWriter) SetWidth(width int) {
	w.stateMu.Lock()
	w.width = width
	w.stateMu.Unlock()
}

func (w *MarkdownWriter) EnableDiffs() {
	w.stateMu.Lock()
	w.diffs = true
	w.stateMu.Unlock()
}

func (w *MarkdownWriter) DiffEnabled() bool {
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	return w.diffs
}

// StreamChunkCompletesLine reports whether writing a provider chunk will
// produce visible output instead of only extending the Markdown line buffer.
func (w *MarkdownWriter) StreamChunkCompletesLine(text string) bool {
	return strings.Contains(text, "\n")
}

func (w *MarkdownWriter) WriteDiff(diff string) {
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	if !w.diffs || diff == "" {
		return
	}
	previous := w.renderOut
	w.renderOut = transcript.Details(w.out, true)
	defer func() { w.renderOut = previous }()
	w.diffMu.Lock()
	diff = w.policy.Text(redaction.Terminal, diff)
	number := w.appendStoredDiff(diff)
	w.diffMu.Unlock()
	w.writeDiffPreview(diff, number)
}

// appendStoredDiff stores diff under its file's entry, combining successive
// edits to the same file into one diff instead of one entry per edit call.
// Entries stay in first-edit order, so numbers printed in earlier previews
// keep pointing at the same file. Caller holds diffMu.
func (w *MarkdownWriter) appendStoredDiff(diff string) int {
	path := parseDiffDetails(diff).path
	for index, stored := range w.diffList {
		if parseDiffDetails(stored).path == path {
			w.diffList[index] = mergeDiffText(stored, diff)
			return index + 1
		}
	}
	w.diffList = append(w.diffList, diff)
	return len(w.diffList)
}

// mergeDiffText appends incoming hunks to existing, dropping the incoming
// ---/+++ header pair when existing already carries one.
func mergeDiffText(existing, incoming string) string {
	body := strings.TrimSuffix(incoming, "\n")
	if lines := strings.Split(body, "\n"); hasDiffHeaders(lines) && hasDiffHeaders(diffLinesOf(existing)) {
		body = strings.Join(lines[2:], "\n")
	}
	if strings.TrimSpace(body) == "" {
		return existing
	}
	return strings.TrimSuffix(existing, "\n") + "\n" + body
}

func hasDiffHeaders(lines []string) bool {
	return len(lines) >= 2 && strings.HasPrefix(lines[0], "--- ") && strings.HasPrefix(lines[1], "+++ ")
}

func diffLinesOf(diff string) []string {
	return strings.Split(strings.TrimSuffix(diff, "\n"), "\n")
}

func (w *MarkdownWriter) ResetDiffs() {
	w.diffMu.Lock()
	w.diffList = nil
	w.diffMu.Unlock()
}

// StoredDiffs returns a snapshot of the saved diffs, one per file in
// first-edit order; successive edits to a file are combined into its diff.
func (w *MarkdownWriter) StoredDiffs() []string {
	if w == nil {
		return nil
	}
	w.diffMu.Lock()
	defer w.diffMu.Unlock()
	if len(w.diffList) == 0 {
		return nil
	}
	return append([]string(nil), w.diffList...)
}

// StoredDiff returns a saved diff by 1-based number. Number zero selects the latest.
func (w *MarkdownWriter) StoredDiff(number int) (string, int, int, bool) {
	if w == nil {
		return "", number, 0, false
	}
	w.diffMu.Lock()
	defer w.diffMu.Unlock()
	total := len(w.diffList)
	if number == 0 {
		number = total
	}
	if number < 1 || number > total {
		return "", number, total, false
	}
	return w.diffList[number-1], number, total, true
}

// WriteStoredDiff expands a numbered diff. Number zero selects the latest.
func (w *MarkdownWriter) WriteStoredDiff(number int) (int, int, bool) {
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	diff, resolved, total, ok := w.StoredDiff(number)
	if !ok {
		return resolved, total, false
	}
	number = resolved
	previous := w.renderOut
	w.renderOut = transcript.NewGroup(w.out)
	defer func() { w.renderOut = previous }()

	details := parseDiffDetails(diff)
	w.writeDiffSummary(details, number, true)
	w.writeDiffLines(details.lines, false)
	w.writeDiffFooter("")
	return number, total, true
}

func (w *MarkdownWriter) writeDiffPreview(diff string, number int) {
	details := parseDiffDetails(diff)
	w.writeDiffSummary(details, number, false)
	available := maxDiffPreviewRows - 2
	truncated := len(details.lines) > available
	indices := balancedDiffIndices(details.lines, available)
	preview := make([]string, 0, len(indices))
	for _, index := range indices {
		preview = append(preview, details.lines[index])
	}
	w.writeDiffLines(preview, true)
	if truncated {
		omitted := len(details.lines) - len(preview)
		separator := "·"
		if !w.unicode {
			separator = "-"
		}
		w.writeDiffFooter(fmt.Sprintf("/diff %d to expand %s %d hidden", number, separator, omitted))
	} else {
		w.writeDiffFooter("")
	}
}

type diffDetails struct {
	action    string
	path      string
	additions int
	deletions int
	lines     []string
}

func parseDiffDetails(diff string) diffDetails {
	details := diffDetails{action: "Edited", path: "file"}
	oldPath := ""
	newPath := ""
	lines := strings.Split(strings.TrimSuffix(diff, "\n"), "\n")
	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "--- "):
			oldPath = strings.TrimPrefix(line, "--- ")
			continue
		case strings.HasPrefix(line, "+++ "):
			newPath = strings.TrimPrefix(line, "+++ ")
			continue
		case strings.HasPrefix(line, "Binary file changed: "):
			details.path = strings.TrimPrefix(line, "Binary file changed: ")
		}
		if strings.HasPrefix(line, "+") {
			details.additions++
		} else if strings.HasPrefix(line, "-") {
			details.deletions++
		}
		details.lines = append(details.lines, line)
	}
	if newPath != "" && newPath != "/dev/null" {
		details.path = strings.TrimPrefix(newPath, "b/")
	} else if oldPath != "" && oldPath != "/dev/null" {
		details.path = strings.TrimPrefix(oldPath, "a/")
	}
	if oldPath == "/dev/null" {
		details.action = "Added"
	} else if newPath == "/dev/null" {
		details.action = "Deleted"
	}
	return details
}

func balancedDiffIndices(lines []string, limit int) []int {
	if limit >= len(lines) {
		indices := make([]int, len(lines))
		for index := range lines {
			indices[index] = index
		}
		return indices
	}
	selected := make(map[int]bool, limit)
	add := func(index int) {
		if index >= 0 && index < len(lines) && len(selected) < limit {
			selected[index] = true
		}
	}
	metadata := 0
	for index, line := range lines {
		if strings.HasPrefix(line, "@@") {
			add(index)
			metadata++
			if metadata == 2 {
				break
			}
		}
	}
	for index, line := range lines {
		if strings.HasPrefix(line, " ") {
			add(index)
			break
		}
	}
	removals := make([]int, 0, limit)
	additions := make([]int, 0, limit)
	for index, line := range lines {
		if strings.HasPrefix(line, "-") {
			removals = append(removals, index)
		} else if strings.HasPrefix(line, "+") {
			additions = append(additions, index)
		}
	}
	for index := 0; len(selected) < limit && (index < len(removals) || index < len(additions)); index++ {
		if index < len(removals) {
			add(removals[index])
		}
		if index < len(additions) {
			add(additions[index])
		}
	}
	for index := range lines {
		add(index)
	}
	indices := make([]int, 0, len(selected))
	for index := range selected {
		indices = append(indices, index)
	}
	sort.Ints(indices)
	return indices
}

func (w *MarkdownWriter) writeDiffSummary(details diffDetails, number int, expanded bool) {
	marker := "• "
	separator := "·"
	if !w.unicode {
		marker = "* "
		separator = "-"
	}
	escapeLabel := "␛"
	if !w.unicode {
		escapeLabel = "<ESC>"
	}
	details.path = sanitizeDiffLine(details.path, escapeLabel)
	suffix := fmt.Sprintf(" (+%d -%d) %s diff %d", details.additions, details.deletions, separator, number)
	if expanded {
		suffix += " " + separator + " expanded"
	}
	plain := fmt.Sprintf("%s%s %s%s", marker, details.action, details.path, suffix)
	if w.width > 0 && visibleWidth(plain) > w.width {
		available := w.width - visibleWidth(marker)
		if available < 1 {
			marker = ""
			available = w.width
		}
		plain = marker + truncateDiffLine(details.action+" "+details.path, available, w.unicode)
		if w.enabled {
			fmt.Fprintln(w.output(), cyan+marker+reset+bold+strings.TrimPrefix(plain, marker)+reset)
			return
		}
		fmt.Fprintln(w.output(), plain)
		return
	}
	if !w.enabled {
		fmt.Fprintln(w.output(), plain)
		return
	}
	fmt.Fprintf(w.output(), "%s%s%s%s%s %s%s (%s+%d%s %s-%d%s) %s%s diff %d%s", cyan, marker, reset, bold, details.action, details.path, reset, green, details.additions, reset, red, details.deletions, reset, dim, separator, number, reset)
	if expanded {
		fmt.Fprintf(w.output(), " %s%s expanded%s", dim, separator, reset)
	}
	fmt.Fprintln(w.output())
}

func (w *MarkdownWriter) writeDiffLines(lines []string, truncate bool) {
	for _, line := range lines {
		w.writeStyledDiffLine(line, truncate)
	}
}

func diffLineStyle(line string) string {
	switch {
	case strings.HasPrefix(line, "@@"):
		return cyan
	case strings.HasPrefix(line, "+"):
		return green
	case strings.HasPrefix(line, "-"):
		return red
	case strings.HasPrefix(line, "..."):
		return yellow
	default:
		return dim
	}
}

func renderDiffReport(diff string, number int, unicode, color bool) string {
	details := parseDiffDetails(diff)
	marker := "• "
	separator := "·"
	escapeLabel := "␛"
	if !unicode {
		marker = "* "
		separator = "-"
		escapeLabel = "<ESC>"
	}
	details.path = sanitizeDiffLine(details.path, escapeLabel)
	var b strings.Builder
	if color {
		fmt.Fprintf(&b, "%s%s%s%s%s %s%s (%s+%d%s %s-%d%s) %s%s diff %d%s", cyan, marker, reset, bold, details.action, details.path, reset, green, details.additions, reset, red, details.deletions, reset, dim, separator, number, reset)
	} else {
		fmt.Fprintf(&b, "%s%s %s (+%d -%d) %s diff %d", marker, details.action, details.path, details.additions, details.deletions, separator, number)
	}
	for _, line := range details.lines {
		line = sanitizeDiffLine(line, escapeLabel)
		b.WriteByte('\n')
		if color {
			b.WriteString(diffLineStyle(line))
			b.WriteString(line)
			b.WriteString(reset)
		} else {
			b.WriteString(line)
		}
	}
	return b.String()
}

func (w *MarkdownWriter) writeStyledDiffLine(line string, truncate bool) {
	escapeLabel := "␛"
	if !w.unicode {
		escapeLabel = "<ESC>"
	}
	line = sanitizeDiffLine(line, escapeLabel)
	marker := "│ "
	if !w.unicode {
		marker = "| "
	}
	if w.width > 0 && w.width < visibleWidth(marker)+1 {
		marker = ""
	}
	contentWidth := 0
	if w.width > 0 {
		contentWidth = w.width - visibleWidth(marker)
		if contentWidth < 1 {
			contentWidth = 1
		}
	}
	if truncate {
		line = truncateDiffLine(line, contentWidth, w.unicode)
	}
	styledMarker := marker
	if w.enabled {
		styledMarker = dim + marker + reset
	}
	rendered := line
	if w.enabled {
		rendered = diffLineStyle(line) + line + reset
	}
	fmt.Fprintln(w.output(), wrapANSI(styledMarker+rendered, w.width, styledMarker))
}

func (w *MarkdownWriter) writeDiffFooter(text string) {
	marker := "╰─"
	if !w.unicode {
		marker = "+-"
	}
	line := marker
	if text != "" {
		line += " " + text
	}
	line = truncateDiffLine(line, w.width, w.unicode)
	if w.enabled {
		fmt.Fprintln(w.output(), dim+line+reset)
		return
	}
	fmt.Fprintln(w.output(), line)
}

func truncateDiffLine(line string, width int, unicodeEnabled bool) string {
	if width <= 0 || visibleWidth(line) <= width {
		return line
	}
	suffix := "..."
	if unicodeEnabled {
		suffix = "…"
	} else if width < len(suffix) {
		suffix = suffix[:width]
	}
	limit := width - visibleWidth(suffix)
	if limit < 0 {
		limit = 0
	}
	units := displayUnits(line)
	var output strings.Builder
	used := 0
	for _, unit := range units {
		if used+unit.width > limit {
			break
		}
		output.WriteString(unit.raw)
		used += unit.width
	}
	output.WriteString(suffix)
	return output.String()
}

func sanitizeDiffLine(line, escapeLabel string) string {
	var output strings.Builder
	for _, char := range line {
		switch {
		case char == '\x1b':
			output.WriteString(escapeLabel)
		case char == '\t' || char >= 32:
			output.WriteRune(char)
		default:
			fmt.Fprintf(&output, "<0x%02X>", char)
		}
	}
	return output.String()
}

func (w *MarkdownWriter) BeginResponse() {
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	w.active = true
	w.renderOut = transcript.NewGroup(w.out)
	w.plainLineOpen = false
	w.stream = w.policy.Stream(redaction.Terminal)
	w.thinking = false
	w.thinkingFence = false
	w.inFence = false
	w.buffer.Reset()
	w.table = nil
}

func (w *MarkdownWriter) BeginThinking() {
	w.stateMu.Lock()
	w.flushRedaction()
	if w.OutputGroupsEnabled() {
		w.finishGroupedText()
	}
	w.renderOut = transcript.NewGroup(w.out)
	w.plainLineOpen = false
	w.thinking = true
	if action, ok := w.renderOut.(transcript.ActionWriter); ok {
		action.StartAction("thinking", "Thinking", "Thinking", false)
	}
	w.stateMu.Unlock()
}

func (w *MarkdownWriter) EndThinking() {
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	if !w.thinking {
		return
	}
	w.flushRedaction()
	if w.buffer.Len() > 0 {
		w.renderLine(strings.TrimSuffix(w.buffer.String(), "\r"))
		w.buffer.Reset()
		fmt.Fprintln(w.output())
	}
	w.thinking = false
	w.thinkingFence = false
	if w.OutputGroupsEnabled() && w.plainLineOpen {
		fmt.Fprintln(w.output())
	}
	if action, ok := w.renderOut.(transcript.ActionWriter); ok {
		action.EndAction("Thinking")
	}
	w.renderOut = transcript.NewGroup(w.out)
	w.plainLineOpen = false
}

func (w *MarkdownWriter) EndResponse() {
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	if !w.active {
		return
	}
	w.flushRedaction()
	if w.buffer.Len() > 0 {
		w.consumeLine(strings.TrimSuffix(w.buffer.String(), "\r"), w.OutputGroupsEnabled())
	}
	w.flushTable()
	if w.OutputGroupsEnabled() && w.plainLineOpen {
		fmt.Fprintln(w.output())
	}
	w.buffer.Reset()
	w.inFence = false
	w.thinking = false
	w.thinkingFence = false
	w.table = nil
	w.active = false
	if w.enabled {
		fmt.Fprint(w.output(), reset)
	}
}

// finishGroupedText closes a partial line before changing between answer and
// thinking, without adding padding to an already terminated or empty stream.
func (w *MarkdownWriter) finishGroupedText() {
	if w.buffer.Len() > 0 {
		w.consumeLine(strings.TrimSuffix(w.buffer.String(), "\r"), true)
		w.buffer.Reset()
	}
	w.flushTable()
	if w.plainLineOpen {
		fmt.Fprintln(w.output())
	}
}

func (w *MarkdownWriter) SetRedaction(p *redaction.Policy) {
	w.stateMu.Lock()
	w.policy = p
	w.stream = nil
	w.stateMu.Unlock()
}

func (w *MarkdownWriter) Write(data []byte) (int, error) {
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	n := len(data)
	if !w.active {
		return w.out.Write([]byte(w.policy.Text(redaction.Terminal, string(data))))
	}
	if w.stream == nil {
		w.stream = w.policy.Stream(redaction.Terminal)
	}
	data = []byte(w.stream.Feed(string(data)))
	if !w.enabled && w.width <= 0 {
		if len(data) > 0 {
			w.plainLineOpen = data[len(data)-1] != '\n'
		}
		_, err := w.output().Write(data)
		return n, err
	}
	w.writeBuffered(data)
	if len(data) > 0 {
		if action, ok := w.output().(transcript.ActionWriter); ok {
			action.SetPreview(w.buffer.String(), true)
		}
	}
	return n, nil
}
func (w *MarkdownWriter) writeBuffered(data []byte) {
	for len(data) > 0 {
		newline := bytes.IndexByte(data, '\n')
		if newline < 0 {
			w.buffer.Write(data)
			break
		}
		w.buffer.Write(data[:newline])
		w.consumeLine(strings.TrimSuffix(w.buffer.String(), "\r"), true)
		w.buffer.Reset()
		data = data[newline+1:]
	}
}
func (w *MarkdownWriter) flushRedaction() {
	if w.stream != nil {
		data := []byte(w.stream.Flush())
		if !w.enabled && w.width <= 0 {
			if len(data) > 0 {
				w.plainLineOpen = data[len(data)-1] != '\n'
			}
			_, _ = w.output().Write(data)
		} else {
			w.writeBuffered(data)
		}
	}
}

func (w *MarkdownWriter) renderCompleteLine(line string, newline bool) {
	w.renderLine(line)
	if newline {
		fmt.Fprint(w.output(), "\n")
	}
}

func (w *MarkdownWriter) renderLine(line string) {
	escapeLabel := "␛"
	if !w.unicode {
		escapeLabel = "<ESC>"
	}
	line = strings.ReplaceAll(line, "\x1b", escapeLabel)
	if w.thinking {
		w.writeThinkingStatement(line)
		return
	}
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
		if !w.enabled {
			w.inFence = !w.inFence
			fmt.Fprint(w.output(), wrapANSI(line, w.width, leadingWhitespace(line)))
			return
		}
		if w.inFence {
			label := "╰─"
			if !w.unicode {
				label = "+-"
			}
			w.writeRendered(magenta+label+reset, "")
			w.inFence = false
			return
		}
		language := strings.TrimSpace(trimmed[3:])
		label := "╭─"
		if !w.unicode {
			label = "+-"
		}
		if language != "" {
			label += " " + language
		}
		w.writeRendered(magenta+label+reset, "")
		w.inFence = true
		return
	}
	if w.inFence {
		if !w.enabled {
			fmt.Fprint(w.output(), wrapANSI(line, w.width, leadingWhitespace(line)))
			return
		}
		marker := "│ "
		if !w.unicode {
			marker = "| "
		}
		styledMarker := magenta + marker + reset
		w.writeRendered(styledMarker+yellow+line+reset, styledMarker)
		return
	}
	if !w.enabled {
		if isPlainStatement(line, w.unicode) {
			w.writeStatement(line, "")
		} else {
			fmt.Fprint(w.output(), wrapANSI(line, w.width, leadingWhitespace(line)))
		}
		return
	}
	if trimmed == "---" || trimmed == "***" || trimmed == "___" {
		rule := "─"
		if !w.unicode {
			rule = "-"
		}
		w.writeRendered(gray+strings.Repeat(rule, 40)+reset, "")
		return
	}
	leading := line[:len(line)-len(strings.TrimLeftFunc(line, unicode.IsSpace))]
	content := strings.TrimLeftFunc(line, unicode.IsSpace)
	if level, heading := heading(content); level > 0 {
		color := cyan
		if level >= 3 {
			color = blue
		}
		headingStyle := bold + color
		w.writeRendered(leading+headingStyle+renderInline(heading, headingStyle)+reset, leading)
		return
	}
	if strings.HasPrefix(content, "> ") || content == ">" {
		quote := strings.TrimSpace(strings.TrimPrefix(content, ">"))
		continuation := leading + "  "
		marker := "│ "
		if !w.unicode {
			marker = "| "
		}
		w.writeRendered(leading+cyan+marker+reset+italic+renderInline(quote, italic)+reset, continuation)
		return
	}
	if marker, rest, ok := listItem(content, w.unicode); ok {
		continuation := leading + strings.Repeat(" ", visibleWidth(marker))
		w.writeRendered(leading+cyan+marker+reset+renderInline(rest), continuation)
		return
	}
	if content == "" || strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t") || strings.HasPrefix(content, "|") {
		w.writeRendered(renderInline(line), leading)
		return
	}
	w.writeStatement(line, "")
}

func (w *MarkdownWriter) writeRendered(rendered, continuation string) {
	fmt.Fprint(w.output(), wrapANSI(rendered, w.width, continuation))
}

func (w *MarkdownWriter) writeStatement(line, style string) {
	leading := leadingWhitespace(line)
	content := strings.TrimLeftFunc(line, unicode.IsSpace)
	if content == "" || !isPlainStatement(line, w.unicode) {
		rendered := line
		if w.enabled && style != "" {
			rendered = style + line + reset
		}
		w.writeRendered(rendered, leading)
		return
	}
	marker := "• "
	if !w.unicode {
		marker = "* "
	}
	markerStyle := cyan
	if style != "" {
		markerStyle = style
	}
	renderedContent := renderInline(content)
	if w.enabled && style != "" {
		renderedContent = style + content + reset
	}
	if w.enabled {
		w.writeRendered(leading+markerStyle+marker+reset+renderedContent, leading+"  ")
		return
	}
	w.writeRendered(leading+marker+content, leading+"  ")
}

// writeThinkingStatement keeps structured Markdown inside the thinking block
// aligned with the block's statement marker. Plain statements already get a
// marker from writeStatement; list items and other structured lines need an
// explicit block indent because they bypass that marker path.
func (w *MarkdownWriter) writeThinkingStatement(line string) {
	content := strings.TrimLeftFunc(line, unicode.IsSpace)
	trimmed := strings.TrimSpace(content)
	if w.thinkingFence {
		w.writeIndentedThinkingLine(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			w.thinkingFence = false
		}
		return
	}
	if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
		w.writeIndentedThinkingLine(line)
		w.thinkingFence = true
		return
	}
	if content == "" || isPlainStatement(line, w.unicode) {
		w.writeStatement(line, gray)
		return
	}

	leading := leadingWhitespace(line)
	indent := leading + "  "
	rendered := indent + content
	if w.enabled {
		rendered = gray + rendered + reset
	}
	continuation := indent
	if marker, _, ok := listItem(content, w.unicode); ok {
		continuation += strings.Repeat(" ", visibleWidth(marker))
	}
	w.writeRendered(rendered, continuation)
}

func (w *MarkdownWriter) writeIndentedThinkingLine(line string) {
	leading := leadingWhitespace(line)
	content := strings.TrimLeftFunc(line, unicode.IsSpace)
	indent := leading + "  "
	rendered := indent + content
	if w.enabled {
		rendered = gray + rendered + reset
	}
	w.writeRendered(rendered, indent)
}

func isPlainStatement(line string, unicodeEnabled bool) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t") || strings.HasPrefix(trimmed, "|") {
		return false
	}
	if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") || strings.HasPrefix(trimmed, ">") {
		return false
	}
	if trimmed == "---" || trimmed == "***" || trimmed == "___" {
		return false
	}
	if level, _ := heading(trimmed); level > 0 {
		return false
	}
	_, _, list := listItem(trimmed, unicodeEnabled)
	return !list
}

func leadingWhitespace(line string) string {
	return line[:len(line)-len(strings.TrimLeftFunc(line, unicode.IsSpace))]
}

func heading(line string) (int, string) {
	level := 0
	for level < len(line) && level < 6 && line[level] == '#' {
		level++
	}
	if level == 0 || level >= len(line) || line[level] != ' ' {
		return 0, line
	}
	return level, strings.TrimSpace(line[level:])
}

func listItem(line string, unicodeEnabled bool) (string, string, bool) {
	if len(line) >= 2 && (line[0] == '-' || line[0] == '*' || line[0] == '+') && line[1] == ' ' {
		rest := line[2:]
		if strings.HasPrefix(strings.ToLower(rest), "[x] ") {
			if !unicodeEnabled {
				return "[x] ", rest[4:], true
			}
			return "☑ ", rest[4:], true
		}
		if strings.HasPrefix(rest, "[ ] ") {
			if !unicodeEnabled {
				return "[ ] ", rest[4:], true
			}
			return "☐ ", rest[4:], true
		}
		if !unicodeEnabled {
			return "- ", rest, true
		}
		return "• ", rest, true
	}
	dot := strings.Index(line, ". ")
	if dot > 0 {
		for _, char := range line[:dot] {
			if !unicode.IsDigit(char) {
				return "", line, false
			}
		}
		return line[:dot+2], line[dot+2:], true
	}
	return "", line, false
}

func renderInline(line string, baseStyle ...string) string {
	var out strings.Builder
	restore := ""
	if len(baseStyle) > 0 {
		restore = baseStyle[0]
	}
	for len(line) > 0 {
		switch {
		case strings.HasPrefix(line, "!["):
			if altEnd := strings.Index(line[2:], "]("); altEnd >= 0 {
				altEnd += 2
				if urlEnd := strings.IndexByte(line[altEnd+2:], ')'); urlEnd >= 0 {
					urlEnd += altEnd + 2
					out.WriteString(magenta + "[image: " + line[2:altEnd] + "]" + reset + restore)
					out.WriteString(gray + " (" + line[altEnd+2:urlEnd] + ")" + reset + restore)
					line = line[urlEnd+1:]
					continue
				}
			}
		case line[0] == '[':
			if textEnd := strings.Index(line, "]("); textEnd > 0 {
				if urlEnd := strings.IndexByte(line[textEnd+2:], ')'); urlEnd >= 0 {
					urlEnd += textEnd + 2
					out.WriteString(underline + cyan + line[1:textEnd] + reset + restore)
					out.WriteString(gray + " (" + line[textEnd+2:urlEnd] + ")" + reset + restore)
					line = line[urlEnd+1:]
					continue
				}
			}
		case line[0] == '`':
			if end := strings.IndexByte(line[1:], '`'); end >= 0 {
				end++
				out.WriteString(cyan + line[1:end] + reset + restore)
				line = line[end+1:]
				continue
			}
		case strings.HasPrefix(line, "**") || strings.HasPrefix(line, "__"):
			marker := line[:2]
			if end := strings.Index(line[2:], marker); end >= 0 {
				end += 2
				out.WriteString(bold + line[2:end] + reset + restore)
				line = line[end+2:]
				continue
			}
		case strings.HasPrefix(line, "~~"):
			if end := strings.Index(line[2:], "~~"); end >= 0 {
				end += 2
				out.WriteString(strikethrough + line[2:end] + reset + restore)
				line = line[end+2:]
				continue
			}
		case line[0] == '*' || line[0] == '_':
			marker := line[0]
			if end := strings.IndexByte(line[1:], marker); end >= 0 {
				end++
				out.WriteString(italic + line[1:end] + reset + restore)
				line = line[end+1:]
				continue
			}
		}
		out.WriteByte(line[0])
		line = line[1:]
	}
	return out.String()
}

// renderInlineCode styles single-backtick `code` spans on a single line while
// leaving every other character (including _, *, ~, links, unmatched backticks,
// and multi-backtick runs like `` or ```) verbatim.
func renderInlineCode(line, restore string) string {
	var out strings.Builder
	for len(line) > 0 {
		if line[0] == '`' {
			ticks := 1
			for ticks < len(line) && line[ticks] == '`' {
				ticks++
			}
			if ticks > 1 {
				out.WriteString(line[:ticks])
				line = line[ticks:]
				continue
			}
			if end := strings.IndexByte(line[1:], '`'); end > 0 {
				end++
				out.WriteString(cyan + line[1:end] + reset + restore)
				line = line[end+1:]
				continue
			}
		}
		out.WriteByte(line[0])
		line = line[1:]
	}
	return out.String()
}

// renderPromptInline styles inline `code` spans in a submitted prompt the same
// way LLM responses style inline code, while leaving all other text verbatim
// (including underscores, asterisks, strikethrough, links, images, heading and
// list markers, line breaks, and fenced-code blocks). When rendering is
// disabled the prompt is returned verbatim. An optional base style restores
// the prompt's own styling after each code span instead of the terminal
// default, so the whole prompt reads as one message.
func renderPromptInline(text string, enabled, unicodeEnabled bool, baseStyle ...string) string {
	if !enabled {
		return text
	}
	restore := ""
	if len(baseStyle) > 0 {
		restore = baseStyle[0]
	}
	escapeLabel := "␛"
	if !unicodeEnabled {
		escapeLabel = "<ESC>"
	}
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	lines := strings.Split(normalized, "\n")
	inFence := false
	for i, line := range lines {
		line = strings.ReplaceAll(line, "\x1b", escapeLabel)
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			lines[i] = line
			continue
		}
		if inFence {
			lines[i] = line
			continue
		}
		lines[i] = renderInlineCode(line, restore)
	}
	return strings.Join(lines, "\n")
}
