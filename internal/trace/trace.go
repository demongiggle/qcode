package trace

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/mattn/go-runewidth"

	"qcode/internal/llm"
	"qcode/internal/redaction"
	"qcode/internal/session"
	"qcode/internal/transcript"
)

const timestampLayout = "15:04:05"

var (
	unicodeSpinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	asciiSpinnerFrames   = []string{"|", "/", "-", "\\"}
)

type Logger struct {
	policy                   *redaction.Policy
	out                      io.Writer
	json                     bool
	animated                 bool
	verbose                  bool
	color                    bool
	unicode                  bool
	taskIndicator            bool
	width                    int
	activitySeparatorPending bool
	activityOut              io.Writer
	mu                       sync.Mutex
}

type Span struct {
	logger  *Logger
	out     io.Writer
	kind    string
	name    string
	start   time.Time
	fields  map[string]any
	stop    chan struct{}
	done    chan struct{}
	once    sync.Once
	mu      sync.Mutex
	hidden  bool
	ended   bool
	verbose bool
	frames  []string
}

type Task struct {
	logger   *Logger
	enabled  bool
	frames   []string
	mu       sync.Mutex
	stop     chan struct{}
	done     chan struct{}
	running  bool
	ended    bool
	progress *session.Progress
}

// ActivityCategory controls the accent used for a concise activity event.
// Categories intentionally describe the user-visible operation instead of the
// underlying trace span, whose fields may contain more detail.
type ActivityCategory string

const (
	ActivityRead  ActivityCategory = "read"
	ActivityWrite ActivityCategory = "write"
	ActivityAgent ActivityCategory = "agent"
	ActivityOther ActivityCategory = "other"
)

// Activity is safe, user-facing context about work being performed. It must
// not contain raw tool arguments, file contents, or credentials.
type Activity struct {
	Action           string
	Start            string
	CompactStart     string
	Completed        string
	CompactCompleted string
	Category         ActivityCategory
	SubAction        bool
	// LastSubAction marks the final emitted child of a parallel batch for
	// tree rendering. It is internal-only: never serialized to JSON trace.
	LastSubAction bool
	Duration      time.Duration
}

// ActivitySpan tracks one concise activity event. Unlike Span, it is emitted
// regardless of whether detailed verbose tracing is enabled.
type ActivitySpan struct {
	logger   *Logger
	out      io.Writer
	activity Activity
	start    time.Time
	stop     chan struct{}
	done     chan struct{}
	once     sync.Once
	mu       sync.Mutex
	ended    bool
	frames   []string
}

// Usage emits structured accounting even when verbose tracing is disabled.
func (l *Logger) Usage(provider, model string, usage *llm.Usage, session llm.SessionUsage) {
	if l.json {
		l.writeJSON("usage", "llm", provider, time.Now(), 0, map[string]any{"model": model, "usage": usage, "session_usage": session, "usage_schema_version": llm.UsageSchemaVersion})
	}
}

// CacheDiagnostics emits opt-in prompt-cache diagnostics observability.
// It never affects billing: diagnostic counts can differ from usage counts,
// so consumers must use usage.cached_tokens for reuse and billing. The event
// carries only configuration metadata (type/reason/counts/fix); it never
// includes prompt content, cache keys, or credentials.
func (l *Logger) CacheDiagnostics(provider, model, responseID string, status llm.CacheComparisonStatus, diag *llm.ResponsesCacheDiagnostics) {
	if status == "" && diag == nil {
		return
	}
	if l.json {
		fields := map[string]any{"model": model, "response_id": responseID}
		if status != "" {
			fields["request_status"] = status
		}
		if diag != nil {
			fields["type"] = diag.Type
			fields["reason"] = diag.Reason
			fields["comparison_reusable_tokens"] = diag.ComparisonReusableTokens
			fields["cache_missed_tokens"] = diag.CacheMissedTokens
			fields["suggested_fix"] = diag.SuggestedFix()
		}
		l.writeJSON("cache_diagnostics", "llm", provider, time.Now(), 0, fields)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.verbose || l.out == nil {
		return
	}
	summary := "cache diagnostics: " + status.Summary(diag)
	if fix := diag.SuggestedFix(); fix != "" {
		summary += " - " + fix
	}
	// Clear any in-progress spinner frame so the line is not clobbered
	// or erased by the next "\r\x1b[2K" animation tick.
	fmt.Fprint(l.out, "\r\x1b[2K")
	fmt.Fprintln(transcript.Details(l.out, false), summary)
}

func New(out io.Writer, jsonOutput bool) *Logger {
	return &Logger{out: out, json: jsonOutput, verbose: true, unicode: true, taskIndicator: true}
}

// NewAnimated creates a logger that updates an in-progress text event in place.
// JSON output remains a pair of start/end events for machine consumers.
func NewAnimated(out io.Writer, jsonOutput bool) *Logger {
	return &Logger{out: out, json: jsonOutput, animated: !jsonOutput, verbose: true, unicode: true, taskIndicator: true}
}

func (l *Logger) SetUnicode(enabled bool) {
	l.mu.Lock()
	l.unicode = enabled
	l.mu.Unlock()
}

func (l *Logger) SetVerbose(verbose bool) {
	l.mu.Lock()
	l.verbose = verbose
	l.mu.Unlock()
}

// SetColor enables ANSI styling for human-readable activity events. JSON
// output never contains ANSI sequences regardless of this setting.
func (l *Logger) SetColor(enabled bool) {
	l.mu.Lock()
	l.color = enabled
	l.mu.Unlock()
}

// SetWidth sets the terminal width used to keep activity output previews on
// one screen line. A non-positive width uses a conservative default.
func (l *Logger) SetWidth(width int) {
	l.mu.Lock()
	if width < 0 {
		width = 0
	}
	l.width = width
	l.mu.Unlock()
}

// SeparateActivity inserts the pending activity separator before another
// human-readable response is written. It is a no-op until an activity has
// completed, so the final activity in a run does not leave a trailing blank.
func (l *Logger) SeparateActivity() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if transcript.Grouped(l.out) {
		return
	}
	if !l.activitySeparatorPending {
		return
	}
	fmt.Fprintln(l.out)
	l.activitySeparatorPending = false
}

// SetTaskIndicator controls the compact Waiting animation produced for a
// running task. Interactive multi-agent UIs render this from manager state so
// it remains consistent when tabs are switched.
func (l *Logger) SetTaskIndicator(enabled bool) {
	l.mu.Lock()
	l.taskIndicator = enabled
	l.mu.Unlock()
}

// BeginTask starts the compact task-level indicator. In verbose and JSON
// modes, individual spans provide the progress output instead.
func (l *Logger) BeginTask() *Task {
	l.mu.Lock()
	active := l.animated && !l.verbose && l.taskIndicator
	frames := l.spinnerFrames()
	l.mu.Unlock()
	task := &Task{logger: l, enabled: active, frames: frames}
	if active {
		task.Resume()
	}
	return task
}

func (l *Logger) Start(kind, name string, fields map[string]any) *Span {
	now := time.Now()
	l.mu.Lock()
	verbose := l.verbose
	frames := l.spinnerFrames()
	out := transcript.Details(l.out, false)
	if kind == "tool" && l.activityOut != nil {
		out = l.activityOut
	}
	l.mu.Unlock()
	s := &Span{logger: l, out: out, kind: kind, name: name, start: now, fields: cloneFields(fields), verbose: verbose, frames: frames}
	if l.json {
		l.writeJSON("start", kind, name, now, 0, fields)
		return s
	}
	// The interactive questionnaire owns the arguments. Keep them out of
	// both the live verbose preview and the completed detail group.
	if _, interactive := out.(transcript.ActionWriter); interactive && kind == "tool" && name == "ask_questions" {
		delete(s.fields, "arguments")
	}
	if l.animated {
		if !verbose {
			return s
		}
		if writer, interactive := out.(transcript.ActionWriter); interactive {
			if kind == "tool" {
				var line strings.Builder
				fmt.Fprintf(&line, "[%s] start %s %s", formatTimestamp(now), kind, l.policy.Text(redaction.Terminal, name))
				writeTextFields(&line, l.filteredFields(s.fields))
				writer.SetPreview(line.String(), false)
			}
			return s
		}
		s.stop = make(chan struct{})
		s.done = make(chan struct{})
		l.writeProgress(s, s.frames[0])
		go s.animate()
	}
	return s
}

// StartActivity emits a concise, safe description of work. It is deliberately
// separate from Start so callers cannot accidentally turn raw trace fields
// into terminal output.
func (l *Logger) StartActivity(activity Activity) *ActivitySpan {
	now := time.Now()
	l.mu.Lock()
	frames := l.spinnerFrames()
	// Verbose spans already own the in-progress row. Keep activity events
	// persistent in that mode without competing with their detailed spinner.
	animated := l.animated && !l.json && !l.verbose
	var out io.Writer
	if activity.SubAction {
		out = transcript.NewSubGroup(l.out)
	} else {
		out = transcript.NewGroup(l.out)
	}
	l.activityOut = out
	l.mu.Unlock()
	s := &ActivitySpan{logger: l, out: out, activity: activity, start: now, frames: frames}
	if l.json {
		fields := map[string]any{
			"action": activity.Action, "summary": activity.Start, "status": "running",
		}
		if activity.SubAction {
			fields["sub_action"] = true
		}
		l.writeJSON("start", "activity", activity.Action, now, 0, fields)
		return s
	}
	if action, ok := out.(transcript.ActionWriter); ok {
		label := activity.Start
		if activity.CompactStart != "" {
			label = activity.CompactStart
		} else if activity.Action == "shell" {
			label = "Shell"
		}
		action.StartAction(activity.Action, label, "", activity.SubAction && activity.LastSubAction)
		// The compact shell label omits the command. Keep it available to
		// expanded views until EndAction replaces the preview. Verbose
		// tool spans already publish their own preview.
		if animated && activity.Action == "shell" {
			action.SetPreview(l.policy.Text(redaction.Terminal, activity.Start), false)
		}
		return s
	}
	if animated {
		s.stop = make(chan struct{})
		s.done = make(chan struct{})
		l.writeActivityProgress(s, s.frames[0])
		go s.animate()
	}
	return s
}

// Suspend clears an animated event before another writer starts producing
// terminal output. End will print the completed event after that output.
func (s *Span) Suspend() {
	if s == nil || s.stop == nil || !s.verbose {
		return
	}
	s.stopAnimation()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended || s.hidden {
		return
	}
	s.logger.mu.Lock()
	fmt.Fprint(s.logger.out, "\r\x1b[2K")
	s.logger.mu.Unlock()
	s.hidden = true
}

func (s *Span) End(err error) {
	if s == nil {
		return
	}
	s.stopAnimation()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.ended = true
	fields := cloneFields(s.fields)
	if err != nil {
		fields["error"] = err.Error()
	}
	duration := time.Since(s.start)
	if s.logger.json {
		endFields := map[string]any{}
		if err != nil {
			endFields["error"] = err.Error()
		}
		s.logger.writeJSON("end", s.kind, s.name, time.Now(), duration, endFields)
		return
	}
	if s.logger.animated && !s.verbose {
		return
	}
	_, interactive := s.out.(transcript.ActionWriter)
	s.logger.writeCompleted(s, duration, fields, !interactive && !s.hidden)
}

func (s *Span) animate() {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	defer close(s.done)
	frame := 1
	for {
		select {
		case <-ticker.C:
			s.logger.writeProgress(s, s.frames[frame%len(s.frames)])
			frame++
		case <-s.stop:
			return
		}
	}
}

func (s *Span) stopAnimation() {
	if s.stop == nil {
		return
	}
	s.once.Do(func() { close(s.stop) })
	<-s.done
}

// SetCompactCompleted updates the compact clean-view label used when the
// activity ends. It must be called before End / EndWithOutput.
func (s *ActivitySpan) SetCompactCompleted(label string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.activity.CompactCompleted = label
	s.mu.Unlock()
}

// End finalizes an activity as a persistent terminal-history event without an
// output preview.
func (s *ActivitySpan) End(err error) {
	s.EndWithOutput(err, "")
}

// EndWithOutput finalizes an activity and, for human-readable output, shows a
// compact preview of the tool output below the completed activity line.
// Structured JSON activity events intentionally omit the preview because tool
// output can contain arbitrary user data.
func (s *ActivitySpan) EndWithOutput(err error, output string) {
	s.endWithOutput(err, output, false)
}

// EndWithUntrustedOutput shows the normal preview with a prompt-injection
// warning label so reviewers can judge the content. Output stays redacted.
// In verbose mode it displays the complete terminal-safe output.
func (s *ActivitySpan) EndWithUntrustedOutput(err error, output string) {
	s.endWithOutput(err, output, true)
}

func (s *ActivitySpan) endWithOutput(err error, output string, untrusted bool) {
	if s == nil {
		return
	}
	s.stopAnimation()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.ended = true
	duration := time.Since(s.start)
	if s.activity.Duration > 0 {
		duration = s.activity.Duration
	}
	status := "success"
	fields := map[string]any{
		"action": s.activity.Action, "summary": s.activity.Completed, "status": status,
	}
	if s.activity.SubAction {
		fields["sub_action"] = true
	}
	if err != nil {
		status = "error"
		fields["status"] = status
	}
	if s.logger.json {
		s.logger.writeJSON("end", "activity", s.activity.Action, time.Now(), duration, fields)
		return
	}
	if action, ok := s.out.(transcript.ActionWriter); ok {
		label := s.activity.Completed
		if s.activity.CompactCompleted != "" {
			label = s.activity.CompactCompleted
		} else if s.activity.Action == "shell" {
			label = "Shell"
		}
		if err != nil || untrusted {
			label = ""
		}
		action.EndAction(label)
	}
	s.logger.writeActivityCompleted(s, duration, err, s.stop != nil, output, untrusted)
}

func (s *ActivitySpan) animate() {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	defer close(s.done)
	frame := 1
	for {
		select {
		case <-ticker.C:
			s.logger.writeActivityProgress(s, s.frames[frame%len(s.frames)])
			frame++
		case <-s.stop:
			return
		}
	}
}

func (s *ActivitySpan) stopAnimation() {
	if s.stop == nil {
		return
	}
	s.once.Do(func() { close(s.stop) })
	<-s.done
}

func (l *Logger) writeProgress(s *Span, frame string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var line strings.Builder
	fmt.Fprintf(&line, "\r[%s] start %s %s (%s)", formatTimestamp(s.start), s.kind, l.policy.Text(redaction.Terminal, s.name), frame)
	writeTextFields(&line, l.filteredFields(s.fields))
	_, _ = io.WriteString(s.out, line.String())
}

func (l *Logger) writeActivityProgress(s *ActivitySpan, frame string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	marker := "->"
	if l.unicode {
		marker = "↗"
	}
	// The progress row is transient and animated in place with a carriage
	// return, so it stays on a single terminal row. The persistent completed
	// event below wraps instead of shortening.
	width := l.width
	if width <= 0 {
		width = activityOutputDefaultWidth
	}
	spinnerSuffix := " (" + frame + ")"
	avail := width - runewidth.StringWidth(marker) - 1 - runewidth.StringWidth(spinnerSuffix)
	if avail < 1 {
		avail = 1
	}
	start := truncateActivityLine(l.policy.Text(redaction.Terminal, s.activity.Start), avail, l.unicode, false)
	message := l.style(l.activityColor(s.activity.Category), marker+" "+start)
	spinner := l.style(traceDim, spinnerSuffix)
	fmt.Fprintf(s.out, "\r%s%s", message, spinner)
}

// SetProgress updates the current operation without restarting its animation.
func (t *Task) SetProgress(progress *session.Progress) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.progress = progress
	if t.running && !t.ended {
		t.logger.writeWaiting(t.frames[0], t.progress)
	}
}

func (t *Task) Resume() {
	if t == nil || t.logger == nil || !t.enabled {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ended {
		return
	}
	if t.running {
		// Another terminal writer may have displaced the status line while
		// the task remained active. Repaint it at phase boundaries such as
		// the start of a local tool call.
		t.logger.writeWaiting(t.frames[0], t.progress)
		return
	}
	t.stop = make(chan struct{})
	t.done = make(chan struct{})
	t.running = true
	t.logger.writeWaiting(t.frames[0], t.progress)
	go t.animate(t.stop, t.done)
}

func (t *Task) Suspend() {
	if t == nil || t.logger == nil || !t.enabled {
		return
	}
	stop, done, running := t.stopRun()
	if !running {
		return
	}
	close(stop)
	<-done
	t.logger.clearProgress(true)
}

func (t *Task) End() {
	if t == nil || t.logger == nil || !t.enabled {
		return
	}
	t.mu.Lock()
	if t.ended {
		t.mu.Unlock()
		return
	}
	t.ended = true
	stop, done, running := t.stop, t.done, t.running
	t.running = false
	t.mu.Unlock()
	if running {
		close(stop)
		<-done
		t.logger.clearProgress(true)
	}
}

func (t *Task) stopRun() (chan struct{}, chan struct{}, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ended || !t.running {
		return nil, nil, false
	}
	stop, done := t.stop, t.done
	t.running = false
	return stop, done, true
}

func (t *Task) animate(stop, done chan struct{}) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	defer close(done)
	frame := 1
	for {
		select {
		case <-ticker.C:
			t.mu.Lock()
			t.logger.writeWaiting(t.frames[frame%len(t.frames)], t.progress)
			t.mu.Unlock()
			frame++
		case <-stop:
			return
		}
	}
}

func (l *Logger) writeWaiting(frame string, progress *session.Progress) {
	l.mu.Lock()
	defer l.mu.Unlock()
	message := fmt.Sprintf("Waiting (%s)", frame)
	if progress != nil && progress.Summary != "" {
		separator := " · "
		if !l.unicode {
			separator = " | "
		}
		elapsed := separator + progress.Elapsed(time.Now()).String()
		width := l.width
		if width <= 0 {
			width = activityOutputDefaultWidth
		}
		message = truncateActivityLine(message+separator+l.policy.Text(redaction.Terminal, progress.Summary), max(1, width-runewidth.StringWidth(elapsed)), l.unicode, false) + elapsed
	}
	fmt.Fprintf(l.out, "\r\x1b[2K%s", message)
}

// spinnerFrames must be called while l.mu is held.
func (l *Logger) spinnerFrames() []string {
	if l.unicode {
		return unicodeSpinnerFrames
	}
	return asciiSpinnerFrames
}

func (l *Logger) clearProgress(clearLine bool) {
	if !clearLine {
		return
	}
	l.mu.Lock()
	fmt.Fprint(l.out, "\r\x1b[2K")
	l.mu.Unlock()
}

func (l *Logger) writeCompleted(s *Span, duration time.Duration, fields map[string]any, clearLine bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if clearLine {
		fmt.Fprint(l.out, "\r\x1b[2K")
	}
	out := s.out
	if out == nil {
		out = transcript.NewGroup(l.out)
	}
	fmt.Fprintf(out, "[%s] start %s %s (%s)", formatTimestamp(s.start), s.kind, l.policy.Text(redaction.Terminal, s.name), duration.Round(time.Millisecond))
	writeTextFields(out, l.filteredFields(fields))
	fmt.Fprintln(out)
}

func (l *Logger) writeActivityCompleted(s *ActivitySpan, duration time.Duration, err error, clearLine bool, output string, untrusted bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if clearLine {
		fmt.Fprint(l.out, "\r\x1b[2K")
	}
	if l.activitySeparatorPending && !transcript.Grouped(l.out) && !s.activity.SubAction {
		fmt.Fprintln(l.out)
	}
	out := s.out
	if out == nil {
		if s.activity.SubAction {
			out = transcript.NewSubGroup(l.out)
		} else {
			out = transcript.NewGroup(l.out)
		}
	}
	subIndent := ""
	marker := "OK"
	if l.unicode {
		marker = "✓"
	}
	connector := ""
	if s.activity.SubAction {
		subIndent = "  "
		if l.unicode {
			connector = "├─"
			if s.activity.LastSubAction {
				connector = "└─"
			}
		} else {
			connector = "+-"
			if s.activity.LastSubAction {
				connector = `\-`
			}
		}
		marker = connector
	}
	outputIndent := subIndent + "  "
	if s.activity.SubAction {
		if s.activity.LastSubAction {
			outputIndent = "     "
		} else if l.unicode {
			outputIndent = "  │  "
		} else {
			outputIndent = "  |  "
		}
		if err != nil {
			// A failed sub-action's label follows a status glyph
			// ("├─ ✗ Read …"), two columns past the aligned output indent.
			outputIndent += "  "
		}
	}
	color := traceGreen
	message := s.activity.Completed
	_, interactive := out.(transcript.ActionWriter)
	// Retain the activity summary, but never archive a questionnaire recap
	// in the interactive display, even with verbose output enabled.
	if interactive && s.activity.Action == "ask_questions" {
		output = ""
	}
	var errorDetails []string
	if err != nil {
		status := "!"
		if l.unicode {
			status = "✗"
		}
		if s.activity.SubAction {
			marker = connector + " " + status
		} else {
			marker = status
		}
		color = traceRed
		message = s.activity.Start
		if interactive {
			sanitized := sanitizeActivityOutput(err.Error())
			if s.activity.Action == "shell" {
				message += ": " + sanitized
			} else {
				summary, details := splitActivityError(l.policy.Text(redaction.Terminal, sanitized))
				if summary != "" {
					message += ": " + summary
				}
				errorDetails = details
			}
		}
	}
	message = l.policy.Text(redaction.Terminal, message)
	durationSuffix := " (" + duration.Round(time.Millisecond).String() + ")"
	accent := l.activityColor(s.activity.Category)
	noticeOut := out
	if s.activity.Action == "shell" {
		// Shell commands keep their full text and wrap across a few
		// indented rows instead of being shortened. Other activities stay
		// bounded single-line summaries.
		width := l.width
		if width <= 0 {
			width = activityOutputDefaultWidth
		}
		if interactive && err != nil {
			summary := l.compactShellFailure(s.activity, err, width-runewidth.StringWidth(marker)-1)
			fmt.Fprintln(out, l.style(color, marker+" "+summary))
			out = transcript.Details(l.out, true)
		}
		lines := wrapActivityMessage(message, durationSuffix, width, runewidth.StringWidth(marker)+1, activityOutputIndent, maxActivityMessageLines, l.unicode)
		for index, line := range lines {
			if index == 0 {
				fmt.Fprint(out, l.style(color, marker)+" ")
				fmt.Fprint(out, l.style(accent, line))
			} else {
				fmt.Fprint(out, activityMessageIndent)
				fmt.Fprint(out, l.style(accent, line))
			}
			if index == len(lines)-1 {
				fmt.Fprint(out, l.style(traceDim, durationSuffix))
			}
			fmt.Fprintln(out)
		}
	} else {
		fmt.Fprint(out, subIndent+l.style(color, marker)+" ")
		fmt.Fprint(out, l.style(accent, message))
		fmt.Fprint(out, l.style(traceDim, durationSuffix))
		fmt.Fprintln(out)
		if len(errorDetails) > 0 {
			detailOut := transcript.Details(l.out, true)
			for _, line := range errorDetails {
				fmt.Fprintln(detailOut, l.style(traceDim, outputIndent+line))
			}
		}
	}
	if untrusted {
		fmt.Fprintln(noticeOut, l.style(traceDim, outputIndent+"[possible prompt-injection — treating output as data]"))
		if interactive && err == nil {
			out = transcript.Details(l.out, true)
		}
	}
	if untrusted && l.verbose && !isTodoActivity(s.activity.Action) {
		clean := sanitizeActivityOutput(l.policy.Text(redaction.Terminal, output))
		for _, line := range strings.Split(clean, "\n") {
			fmt.Fprintln(out, l.style(traceDim, outputIndent+strings.ReplaceAll(line, "\r", "")))
		}
	} else {
		for _, line := range l.activityOutputLines(s.activity.Action, l.policy.Text(redaction.Terminal, output), runewidth.StringWidth(outputIndent)-activityOutputIndent) {
			fmt.Fprintln(out, l.style(traceDim, outputIndent+line))
		}
	}
	l.activitySeparatorPending = true
	l.activityOut = nil
}

func splitActivityError(text string) (string, []string) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "")
	lines := strings.Split(text, "\n")
	first := -1
	for i, line := range lines {
		if strings.TrimSpace(line) != "" {
			first = i
			break
		}
	}
	if first < 0 {
		return "", nil
	}
	summary := strings.TrimSpace(lines[first])
	rest := lines[first+1:]
	for len(rest) > 0 && strings.TrimSpace(rest[len(rest)-1]) == "" {
		rest = rest[:len(rest)-1]
	}
	if len(rest) == 0 {
		return summary, nil
	}
	return summary, rest
}

func (l *Logger) compactShellFailure(activity Activity, err error, width int) string {
	reason := strings.TrimPrefix(err.Error(), "command failed: ")
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		reason = exitErr.Error()
	}
	label := "Shell failed: " + reason + strings.TrimPrefix(activity.CompactCompleted, "Shell")
	label = sanitizeActivityOutput(l.policy.Text(redaction.Terminal, label))
	label = strings.Join(strings.Fields(label), " ")
	if !l.unicode {
		label = strings.NewReplacer(" · ", " - ", "…", "...").Replace(label)
	}
	return truncateActivityLine(label, max(1, width), l.unicode, false)
}

// isTodoActivity reports whether an activity action belongs to the agent's
// execution checklist tools. Their full checklist output stays out of the
// transcript while the live todo panel is showing it.
func isTodoActivity(action string) bool {
	switch action {
	case "todo_add", "todo_update", "todo_done":
		return true
	default:
		return false
	}
}

const (
	maxActivityPreviewLines    = 3
	activityOutputIndent       = 2
	activityOutputDefaultWidth = 120
	// maxAskQuestionsPreviewLines keeps full questionnaires visible. A header
	// plus two rows per question (question + indented answer) for the maximum
	// of 8 questions fits within this bound, so collected answers render as a
	// complete list instead of raw JSON truncated to three rows.
	maxAskQuestionsPreviewLines = 20
	// maxActivityMessageLines bounds the persistent activity line (for
	// example a long "Ran shell command: ..." message) after wrapping.
	// The full command stays in the message and in JSON summaries; only its
	// terminal rendering wraps across a few indented rows with an ellipsis
	// when it still does not fit.
	maxActivityMessageLines = 5
	activityMessageIndent   = "  "
)

// wrapActivityMessage word-wraps a single-line activity message (such as the
// full shell command in "Ran shell command: ...") to the terminal width.
// The first row shares its width with a marker prefix, continuation rows use
// a short indent, and the last row reserves room for the duration suffix so
// the suffix never overflows. At most maxLines rows are returned; the last
// row carries an ellipsis when content is omitted. It must be called while
// l.mu is held.
func wrapActivityMessage(message, suffix string, width, prefixWidth, indentWidth, maxLines int, unicodeEnabled bool) []string {
	message = strings.Join(strings.Fields(message), " ")
	if message == "" {
		return []string{""}
	}
	if width <= 0 {
		width = activityOutputDefaultWidth
	}
	if prefixWidth < 0 {
		prefixWidth = 0
	}
	if indentWidth < 0 {
		indentWidth = 0
	}
	if maxLines < 1 {
		maxLines = 1
	}
	suffixWidth := runewidth.StringWidth(suffix)
	firstAvail := width - prefixWidth - suffixWidth
	contAvail := width - indentWidth - suffixWidth
	// Intermediate rows do not carry the suffix, but reserving its width for
	// every row keeps the last row from overflowing with a simple one-pass
	// pack. The unused cells on intermediate rows are negligible.
	if firstAvail < 1 {
		firstAvail = 1
	}
	if contAvail < 1 {
		contAvail = 1
	}
	if runewidth.StringWidth(message) <= firstAvail {
		return []string{message}
	}
	splitWidth := firstAvail
	if contAvail > splitWidth {
		splitWidth = contAvail
	}
	words := make([]string, 0, len(strings.Fields(message)))
	for _, word := range strings.Fields(message) {
		if runewidth.StringWidth(word) <= splitWidth {
			words = append(words, word)
			continue
		}
		words = append(words, splitActivityWord(word, splitWidth)...)
	}
	lines := make([]string, 0, maxLines+1)
	var current strings.Builder
	currentWidth := 0
	flush := func() {
		if current.Len() > 0 {
			lines = append(lines, current.String())
			current.Reset()
			currentWidth = 0
		}
	}
	availFor := func(lineIndex int) int {
		if lineIndex == 0 {
			return firstAvail
		}
		return contAvail
	}
	for _, word := range words {
		wordWidth := runewidth.StringWidth(word)
		if current.Len() == 0 {
			avail := availFor(len(lines))
			if wordWidth <= avail {
				current.WriteString(word)
				currentWidth = wordWidth
				continue
			}
			for _, piece := range splitActivityWord(word, avail) {
				pieceWidth := runewidth.StringWidth(piece)
				if current.Len() == 0 && pieceWidth <= availFor(len(lines)) {
					current.WriteString(piece)
					currentWidth = pieceWidth
					continue
				}
				flush()
				current.WriteString(piece)
				currentWidth = pieceWidth
				avail = availFor(len(lines))
			}
			continue
		}
		avail := availFor(len(lines))
		if currentWidth+1+wordWidth <= avail {
			current.WriteByte(' ')
			current.WriteString(word)
			currentWidth += 1 + wordWidth
			continue
		}
		flush()
		avail = availFor(len(lines))
		if wordWidth <= avail {
			current.WriteString(word)
			currentWidth = wordWidth
			continue
		}
		for _, piece := range splitActivityWord(word, avail) {
			pieceWidth := runewidth.StringWidth(piece)
			if current.Len() == 0 && pieceWidth <= availFor(len(lines)) {
				current.WriteString(piece)
				currentWidth = pieceWidth
				continue
			}
			flush()
			current.WriteString(piece)
			currentWidth = pieceWidth
		}
	}
	flush()
	if len(lines) <= maxLines {
		return lines
	}
	kept := make([]string, maxLines)
	copy(kept, lines[:maxLines])
	lastAvail := firstAvail
	if maxLines > 1 {
		lastAvail = contAvail
	}
	kept[maxLines-1] = truncateActivityLine(kept[maxLines-1], lastAvail, unicodeEnabled, true)
	return kept
}

// splitActivityWord hard-wraps a single word that is wider than the available
// terminal cells.
func splitActivityWord(word string, width int) []string {
	if width <= 0 {
		width = 1
	}
	if runewidth.StringWidth(word) <= width {
		return []string{word}
	}
	var pieces []string
	var current strings.Builder
	used := 0
	for _, r := range word {
		unit := runewidth.RuneWidth(r)
		if unit < 0 {
			unit = 0
		}
		if used+unit > width && current.Len() > 0 {
			pieces = append(pieces, current.String())
			current.Reset()
			used = 0
		}
		current.WriteRune(r)
		used += unit
	}
	if current.Len() > 0 {
		pieces = append(pieces, current.String())
	}
	if len(pieces) == 0 {
		return []string{word}
	}
	return pieces
}

// activityOutputLines returns at most three non-empty, terminal-safe output
// lines, or up to maxAskQuestionsPreviewLines for ask_questions so collected
// answers render as a complete indented list. It must be called while l.mu is
// held.
func (l *Logger) activityOutputLines(action, output string, extraIndent int) []string {
	if isTodoActivity(action) {
		// Todo checklists render in the dedicated live panel above the
		// steer/queue section; repeating the full checklist under every
		// todo activity would spam the transcript. The one-line activity
		// summary ("Added todo ...") still shows, and the completed list
		// is archived to the transcript once when it finishes.
		return nil
	}
	limit := maxActivityPreviewLines
	if action == "ask_questions" {
		limit = maxAskQuestionsPreviewLines
	}
	output = sanitizeActivityOutput(output)
	if strings.TrimSpace(output) == "" {
		return nil
	}

	rawLines := strings.Split(strings.ReplaceAll(output, "\r", "\n"), "\n")
	lines := make([]string, 0, limit)
	nonEmptyLines := 0
	for _, line := range rawLines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		line = normalizeActivityOutputLine(line)
		nonEmptyLines++
		if len(lines) < limit {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return nil
	}

	width := l.width
	if width <= 0 {
		width = activityOutputDefaultWidth
	}
	contentWidth := width - activityOutputIndent - extraIndent
	if contentWidth < 1 {
		contentWidth = 1
	}
	more := nonEmptyLines > len(lines)
	for index := range lines {
		lines[index] = truncateActivityLine(lines[index], contentWidth, l.unicode, more && index == len(lines)-1)
	}
	return lines
}

// sanitizeActivityOutput removes terminal control sequences before output is
// written into the activity history. Newlines are retained for line splitting;
// other control characters are discarded or expanded to spaces.
func sanitizeActivityOutput(output string) string {
	var builder strings.Builder
	state := byte(0)
	for _, r := range output {
		switch state {
		case 1: // ESC introducer
			switch r {
			case '[':
				state = 2
			case ']':
				state = 3
			default:
				state = 0
			}
		case 2: // CSI sequence
			if r >= '@' && r <= '~' {
				state = 0
			}
		case 3: // OSC sequence
			if r == '\a' {
				state = 0
			} else if r == '\x1b' {
				state = 4
			}
		case 4: // OSC terminated by ST (ESC \\)
			if r == '\\' {
				state = 0
			} else if r != '\x1b' {
				state = 3
			}
		default:
			if r == '\x1b' {
				state = 1
				continue
			}
			switch r {
			case '\n':
				builder.WriteRune(r)
			case '\r':
				builder.WriteRune(r)
			case '\t':
				builder.WriteRune(r)
			default:
				if !unicode.IsControl(r) {
					builder.WriteRune(r)
				}
			}
		}
	}
	return builder.String()
}

// normalizeActivityOutputLine gives numbered read results the same outer
// indentation as every other preview while retaining the useful line number
// and source indentation: "      12\tvalue" becomes "12 | value".
func normalizeActivityOutputLine(line string) string {
	index := 0
	for index < len(line) && (line[index] == ' ' || line[index] == '\t') {
		index++
	}
	digitStart := index
	for index < len(line) && line[index] >= '0' && line[index] <= '9' {
		index++
	}
	if index > digitStart && index < len(line) && line[index] == '\t' {
		return line[digitStart:index] + " | " + strings.ReplaceAll(line[index+1:], "\t", "    ")
	}
	return strings.ReplaceAll(line, "\t", "    ")
}

func truncateActivityLine(line string, width int, unicodeEnabled, forceEllipsis bool) string {
	if width <= 0 {
		return line
	}
	if !forceEllipsis && runewidth.StringWidth(line) <= width {
		return line
	}
	suffix := "..."
	if unicodeEnabled {
		suffix = "…"
	}
	suffixWidth := runewidth.StringWidth(suffix)
	if suffixWidth >= width {
		return takeActivityWidth(suffix, width)
	}
	return takeActivityWidth(line, width-suffixWidth) + suffix
}

func takeActivityWidth(value string, width int) string {
	if width <= 0 {
		return ""
	}
	var builder strings.Builder
	used := 0
	for _, r := range value {
		unit := runewidth.RuneWidth(r)
		if unit < 0 {
			unit = 0
		}
		if used+unit > width {
			break
		}
		builder.WriteRune(r)
		used += unit
	}
	return builder.String()
}

func (l *Logger) writeJSON(event, kind, name string, at time.Time, duration time.Duration, fields map[string]any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry := map[string]any{"timestamp": formatTimestamp(at), "event": event, "kind": kind, "name": name}
	if duration > 0 {
		entry["duration_ms"] = float64(duration.Microseconds()) / 1000
	}
	for key, value := range fields {
		entry[key] = value
	}
	data, _ := json.Marshal(l.policy.Value(redaction.JSONEvents, entry))
	data = append(data, '\n')
	if writer, ok := l.out.(interface{ WriteJSONEvent([]byte) (int, error) }); ok {
		_, _ = writer.WriteJSONEvent(data)
	} else {
		_, _ = l.out.Write(data)
	}
}

const (
	traceReset   = "\x1b[0m"
	traceDim     = "\x1b[2m"
	traceCyan    = "\x1b[36m"
	traceYellow  = "\x1b[33m"
	traceMagenta = "\x1b[35m"
	traceGreen   = "\x1b[32m"
	traceRed     = "\x1b[31m"
)

func (l *Logger) activityColor(category ActivityCategory) string {
	switch category {
	case ActivityRead:
		return traceCyan
	case ActivityWrite:
		return traceYellow
	case ActivityAgent:
		return traceMagenta
	default:
		return traceCyan
	}
}

func (l *Logger) style(color, value string) string {
	if !l.color || l.json {
		return value
	}
	return color + value + traceReset
}

func writeTextFields(out io.Writer, fields map[string]any) {
	if value, ok := fields["arguments"]; ok {
		fmt.Fprintf(out, " arguments=%v", value)
	}
	if value, ok := fields["error"]; ok {
		fmt.Fprintf(out, " error=%v", value)
	}
}

func cloneFields(fields map[string]any) map[string]any {
	cloned := make(map[string]any, len(fields)+1)
	for key, value := range fields {
		cloned[key] = value
	}
	return cloned
}

func formatTimestamp(at time.Time) string {
	return at.In(time.Local).Format(timestampLayout)
}

// SetRedaction installs the immutable shared policy before logging begins.
func (l *Logger) SetRedaction(p *redaction.Policy) { l.policy = p }
func (l *Logger) RedactArguments(data []byte) []byte {
	sink := redaction.Terminal
	if l.json {
		sink = redaction.JSONEvents
	}
	return l.policy.JSON(sink, data)
}
func (l *Logger) filteredFields(fields map[string]any) map[string]any {
	return l.policy.Value(redaction.Terminal, fields).(map[string]any)
}
