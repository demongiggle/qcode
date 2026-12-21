package tui

import (
	"context"
	"fmt"
	"time"

	"qcode/internal/session"
)

// WatchTaskIndicator refreshes the status bar and shared task indicator for
// whichever tab is active, including while input or a tool is blocking.
func (v *TerminalView) WatchTaskIndicator() func() {
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		indicatorTicker := time.NewTicker(100 * time.Millisecond)
		defer indicatorTicker.Stop()
		statusTicker := time.NewTicker(2 * time.Second)
		defer statusTicker.Stop()
		for {
			select {
			case <-statusTicker.C:
				v.RefreshStatusBar()
			case <-indicatorTicker.C:
				v.DrawTaskIndicator()
			case <-done:
				return
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
	}
}

func (u *UI) signalUIEvent() {
	if u.uiEvents == nil {
		return
	}
	select {
	case u.uiEvents <- struct{}{}:
	default:
	}
}

func (u *UI) waitForAgentEvent(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-u.uiEvents:
		return nil
	}
}

func (u *UI) activeAgentRunning() bool {
	u.view.Lock()
	id := u.activeAgent
	manager := u.manager
	u.view.Unlock()
	if manager == nil {
		return false
	}
	summary, err := manager.Summary(id)
	return err == nil && summary.Status == session.StatusRunning
}

func (v *TerminalView) DrawTaskIndicator() {
	if v.fixedInput {
		v.mu.Lock()
		v.DrawFixedTaskIndicatorLocked(time.Now())
		v.mu.Unlock()
		return
	}
	v.mu.Lock()
	id, height, active := v.activeAgentID(), v.height, v.statusActive
	manager := v.manager()
	unicode := v.unicode
	v.mu.Unlock()
	if manager == nil || !active || height < 4 {
		return
	}
	summary, err := manager.Summary(id)
	if err != nil {
		return
	}
	message := taskIndicatorMessage(summary, unicode, time.Now(), v.ColorEnabled())
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.manager() != manager || v.activeAgentID() != id || !v.statusActive || v.height < 4 {
		return
	}
	if v.ActiveViewportLocked().browsing {
		message = truncateDiffLine("History paused | Up/Down, PgUp/PgDn: scroll | PgDn: resume", v.width, v.unicode)
		if summary.Status == session.StatusRunning {
			message = truncateDiffLine("Running | History paused | Up/Down, PgUp/PgDn: scroll | PgDn: resume | Ctrl+C: cancel", v.width, v.unicode)
		}
		message = shortcutHints(message, v.ColorEnabled())
	}
	if v.taskIndicatorText == message {
		return
	}
	v.taskIndicatorText = message
	fmt.Fprintf(v.out, "\x1b[s\x1b[?7l\x1b[%d;1H\x1b[2K%s\x1b[?7h\x1b[u", v.StatusTaskRowLocked(), renderThemeStatusBarLine(message, v.width, v.OutputTheme(), true))
}

func (v *TerminalView) FixedTaskIndicatorMessageLocked(summary session.Summary, now time.Time) string {
	if !v.toastUntil.IsZero() && !now.Before(v.toastUntil) {
		v.clearToastLocked()
	}
	if v.ActiveViewportLocked().browsing {
		return shortcutHints(truncateDiffLine("History paused | Up/Down, PgUp/PgDn: scroll | PgDn: resume", v.width, v.unicode), v.ColorEnabled())
	}
	d, ok := v.display.(*agentDisplay)
	details := !ok || d.details
	activeLabel := "Working"
	if ok && d.live != nil {
		activeLabel = "Executing tool"
		if d.live.operation == "thinking" {
			activeLabel = "Thinking"
		}
	}
	if ctrl := v.inputCtrl(); ctrl != nil && ctrl.QuestionnaireActive() {
		summary.Status = session.StatusWaitingForApproval
	}
	switch summary.Status {
	case "", session.StatusIdle, session.StatusCompleted, session.StatusCancelled:
		if summary.QueueDepth == 0 && v.toastMessage != "" {
			line := v.toastPrefix() + v.toastMessage
			return panelStyle(truncateDiffLine(line, v.width, v.unicode), green, v.ColorEnabled())
		}
	}
	message := executionMessage(summary, now, v.unicode, v.ColorEnabled(), details, activeLabel)
	return v.panel.executionRow(message, v.width, v.unicode, v.ColorEnabled())
}

func executionMessage(summary session.Summary, now time.Time, unicode, color, details bool, activeLabel string) string {
	marker := interfaceGlyph(unicode, "●", "*")
	state, style := "Ready", green
	switch summary.Status {
	case session.StatusRunning:
		marker = activityFrame(unicode, now)
		state, style = activeLabel, yellow
		if progress := summary.Progress; progress != nil && progress.Summary != "" {
			state = sanitizeDiffLine(progress.Summary, "<ESC>")
			elapsed := details
			switch progress.Summary {
			case "Waiting for model response":
				if !details {
					state = "Waiting for model"
				}
			case "Receiving model thinking":
				style = magenta
				if !details {
					state = "Thinking"
				}
			case "Receiving model response":
				if !details {
					state = "Generating response"
				}
			default:
				elapsed = true
			}
			if elapsed {
				marker += " " + progress.Elapsed(now).String()
			}
		}
	case session.StatusWaitingForApproval:
		state, style = "Waiting for user input", yellow
	case session.StatusCompleted:
		state = "Completed"
	case session.StatusCancelled:
		state, style = "Cancelled", yellow
	case session.StatusFailed:
		state, style = "Error", red
	case session.StatusClosing:
		state, style = "Closing agent | Cancellation pending", yellow
	case session.StatusClosed:
		state, style = "Closed", dim
	}
	if summary.QueueDepth > 0 {
		count := fmt.Sprintf("%d queued", summary.QueueDepth)
		if summary.Status == session.StatusRunning || summary.Status == session.StatusWaitingForApproval {
			state += statusSeparator(unicode) + count
		} else {
			state, style = count, magenta
		}
	}
	return panelStyle(marker+" "+state, style, color)
}

// Timer ticks update only the indicator row. Rebuilding the transcript here
// makes idle CPU and every spinner frame grow with the conversation history.
func (v *TerminalView) DrawFixedTaskIndicatorLocked(now time.Time) {
	if v.commandViewActive {
		return
	}
	if ctrl := v.inputCtrl(); ctrl != nil && ctrl.IsRaw() {
		return
	}
	if v.inputFrame == "" || len(v.inputScreenRows) != v.height+1 {
		v.PaintFixedLocked(0)
		return
	}
	if v.inputTaskRow <= 0 {
		return
	}
	var summary session.Summary
	if manager := v.manager(); manager != nil {
		summary, _ = manager.Summary(v.activeAgentID())
	}
	v.busyTipAdvanced = false
	v.busyTipLocked(summary.Status == session.StatusRunning, now)
	if v.busyTipAdvanced {
		// The busy tip rotated after 20s; reproject the transcript so the
		// new tip replaces the old one.
		v.PaintFixedLocked(0)
		return
	}
	message := v.FixedTaskIndicatorMessageLocked(summary, now)
	activity := ""
	if v.inputActivityRow > 0 {
		activity = v.ActivityRowLocked(now, summary.Status)
	}
	if message == v.inputScreenRows[v.inputTaskRow] && (v.inputActivityRow == 0 || activity == v.inputScreenRows[v.inputActivityRow]) {
		return
	}
	rows := append([]string(nil), v.inputScreenRows...)
	rows[v.inputTaskRow] = message
	if v.inputActivityRow > 0 {
		rows[v.inputActivityRow] = activity
	}
	v.WriteFixedScreenLocked(rows, v.inputCursorRow, v.inputCursorColumn)
}

func taskIndicatorMessage(summary session.Summary, unicodeEnabled bool, now time.Time, color bool) string {
	if summary.Status == session.StatusClosing {
		return panelStyle("Closing agent | Cancellation pending", dim, color)
	}
	if summary.Status == session.StatusWaitingForApproval {
		return shortcutHints("Waiting for input | Ctrl+C: cancel | Enter: steer | Tab: queue | Esc: review", color)
	}
	if summary.Status != session.StatusRunning {
		return ""
	}
	hints := shortcutHints("Ctrl+C: cancel | Enter: steer | Tab: queue", color)
	queued := ""
	if summary.QueueDepth > 0 {
		queued = fmt.Sprintf("%d queued", summary.QueueDepth)
	}
	progress := summary.Progress
	if progress == nil {
		if queued != "" {
			hints = queued + "  " + hints
		}
		return hints
	}
	frame := activityFrame(unicodeEnabled, now)
	separator := interfaceGlyph(unicodeEnabled, " · ", " | ")
	operation := ""
	if progress.Summary != "" {
		operation = separator + progress.Elapsed(now).String() + separator + sanitizeDiffLine(progress.Summary, "<ESC>")
	}
	if queued != "" {
		queued = separator + queued
	}
	return panelStyle("Waiting ("+frame+")"+operation+queued, dim, color) + "  " + hints
}

func activityFrame(unicodeEnabled bool, now time.Time) string {
	frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	if !unicodeEnabled {
		frames = []string{"|", "/", "-", "\\"}
	}
	return frames[int(now.UnixMilli()/100)%len(frames)]
}

func (v *TerminalView) ActivityRowLocked(now time.Time, status session.Status) string {
	d, ok := v.display.(*agentDisplay)
	if !ok || d.live == nil {
		return ""
	}
	if isTodoActivityOperation(d.live.operation) {
		return ""
	}
	frame, hint := "", ""
	if status == session.StatusRunning {
		frame = activityFrame(v.unicode, now)
		hint = "ctrl+o details"
		if d.details {
			hint = "ctrl+o collapse"
		}
	}
	return formatActivityRow(d.live.operation, d.live.label, frame, hint, v.width, v.unicode, v.ColorEnabled(), d.live.subAction, d.live.lastSubAction)
}
