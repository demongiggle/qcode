package tui

import (
	"context"
	"fmt"
	"time"

	"qcode/internal/session"
)

// watchTaskIndicator refreshes the status bar and shared task indicator for
// whichever tab is active, including while input or a tool is blocking.
func (u *UI) watchTaskIndicator() func() {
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
				u.refreshStatusBar()
			case <-indicatorTicker.C:
				u.drawTaskIndicator()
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
	u.screenMu.Lock()
	id := u.activeAgent
	manager := u.manager
	u.screenMu.Unlock()
	if manager == nil {
		return false
	}
	summary, err := manager.Summary(id)
	return err == nil && summary.Status == session.StatusRunning
}

func (u *UI) drawTaskIndicator() {
	if u.fixedInput {
		u.screenMu.Lock()
		u.drawFixedTaskIndicatorLocked(time.Now())
		u.screenMu.Unlock()
		return
	}
	u.screenMu.Lock()
	id, height, active := u.activeAgent, u.height, u.statusActive
	manager := u.manager
	u.screenMu.Unlock()
	if manager == nil || !active || height < 4 {
		return
	}
	summary, err := manager.Summary(id)
	if err != nil {
		return
	}
	message := taskIndicatorMessage(summary, u.unicode, time.Now())
	u.screenMu.Lock()
	defer u.screenMu.Unlock()
	if u.manager != manager || u.activeAgent != id || !u.statusActive || u.height < 4 {
		return
	}
	if u.activeViewportLocked().browsing {
		message = truncateDiffLine("History paused | Up/Down PgUp/PgDn | PgDn to bottom resumes", u.width, u.unicode)
		if summary.Status == session.StatusRunning {
			message = truncateDiffLine("Running | History paused | Up/Down PgUp/PgDn | Ctrl+C cancel", u.width, u.unicode)
		}
	}
	if u.taskIndicatorText == message {
		return
	}
	u.taskIndicatorText = message
	fmt.Fprintf(u.out, "\x1b[s\x1b[?7l\x1b[%d;1H\x1b[2K%s\x1b[?7h\x1b[u", u.statusTaskRowLocked(), renderThemeStatusBarLine(message, u.width, u.outputTheme(), true))
}

func (u *UI) fixedTaskIndicatorMessageLocked(summary session.Summary, now time.Time) string {
	if d, ok := u.display.(*agentDisplay); ok && d.live != nil {
		summary.Progress = nil
	} else if ok && !d.details && summary.Progress != nil {
		progress := *summary.Progress
		switch progress.Summary {
		case "Receiving model thinking", "Receiving model response":
			summary.Progress = nil
		case "Waiting for model response":
			progress.Summary = ""
			summary.Progress = &progress
		}
	}
	message := taskIndicatorMessage(summary, u.unicode, now)
	if u.activeViewportLocked().browsing {
		message = "History paused | Up/Down PgUp/PgDn | PgDn to bottom resumes"
	}
	return truncateDiffLine(message, u.width, u.unicode)
}

// Timer ticks update only the indicator row. Rebuilding the transcript here
// makes idle CPU and every spinner frame grow with the conversation history.
func (u *UI) drawFixedTaskIndicatorLocked(now time.Time) {
	if u.commandViewActive {
		return
	}
	if u.input != nil {
		u.input.mu.Lock()
		raw := u.input.raw
		u.input.mu.Unlock()
		if raw {
			return
		}
	}
	if u.inputFrame == "" || len(u.inputScreenRows) != u.height+1 {
		u.paintFixedLocked(0)
		return
	}
	if u.inputTaskRow <= 0 {
		return
	}
	var summary session.Summary
	if u.manager != nil {
		summary, _ = u.manager.Summary(u.activeAgent)
	}
	message := u.fixedTaskIndicatorMessageLocked(summary, now)
	activity := ""
	if u.inputActivityRow > 0 {
		activity = u.activityRowLocked(now, summary.Status)
	}
	if message == u.inputScreenRows[u.inputTaskRow] && (u.inputActivityRow == 0 || activity == u.inputScreenRows[u.inputActivityRow]) {
		return
	}
	rows := append([]string(nil), u.inputScreenRows...)
	rows[u.inputTaskRow] = message
	if u.inputActivityRow > 0 {
		rows[u.inputActivityRow] = activity
	}
	u.writeFixedScreenLocked(rows, u.inputCursorRow, u.inputCursorColumn)
}

func taskIndicatorMessage(summary session.Summary, unicodeEnabled bool, now time.Time) string {
	if summary.Status == session.StatusClosing {
		return dim + "Closing agent | Cancellation pending" + reset
	}
	if summary.Status == session.StatusWaitingForApproval {
		return dim + "Waiting for input | Ctrl+C to cancel | Enter steer | Tab queue | Esc review" + reset
	}
	if summary.Status != session.StatusRunning {
		return ""
	}
	hints := "Ctrl+C to cancel | Enter steer | Tab queue"
	queued := ""
	if summary.QueueDepth > 0 {
		queued = fmt.Sprintf("%d queued", summary.QueueDepth)
	}
	progress := summary.Progress
	if progress == nil {
		if queued != "" {
			hints = queued + "  " + hints
		}
		return dim + hints + reset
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
	return dim + "Waiting (" + frame + ")" + operation + queued + "  " + hints + reset
}

func activityFrame(unicodeEnabled bool, now time.Time) string {
	frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	if !unicodeEnabled {
		frames = []string{"|", "/", "-", "\\"}
	}
	return frames[int(now.UnixMilli()/100)%len(frames)]
}

func (u *UI) activityRowLocked(now time.Time, status session.Status) string {
	d, ok := u.display.(*agentDisplay)
	if !ok || d.live == nil {
		return ""
	}
	frame, hint := "", ""
	if status == session.StatusRunning {
		frame = activityFrame(u.unicode, now)
		hint = "ctrl+o details"
		if d.details {
			hint = "ctrl+o collapse"
		}
	}
	return formatActivityRow(d.live.operation, d.live.label, frame, hint, u.width, u.unicode, u.out != nil && ColorEnabled(u.out))
}
