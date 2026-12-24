package main

import (
	"fmt"
	"io"
	"strings"
	"sync"

	"qcode/internal/redaction"
	"qcode/internal/tui"
)

// startupWarningSink routes non-fatal diagnostics so interactive launches do
// not print them to stderr right before the terminal UI clears and redraws the
// screen. Before the UI attaches, lines are buffered and flushed to fallback if
// startup exits early; once attached, warnings render inside the UI instead.
// Non-interactive launches write straight through to fallback.
type startupWarningSink struct {
	mu          sync.Mutex
	interactive bool
	fallback    io.Writer
	policy      func() *redaction.Policy
	buffered    []string
	pendingLine string
	ui          *tui.UI
	handedOff   bool
}

func newStartupWarningSink(interactive bool, fallback io.Writer, policy func() *redaction.Policy) *startupWarningSink {
	return &startupWarningSink{
		interactive: interactive,
		fallback:    fallback,
		policy:      policy,
	}
}

func (s *startupWarningSink) redact(message string) string {
	if s.policy == nil {
		return message
	}
	if p := s.policy(); p != nil {
		return p.Text(redaction.Terminal, message)
	}
	return message
}

// Report records one complete warning message.
func (s *startupWarningSink) Report(message string) {
	message = strings.TrimRight(message, "\r\n")
	if strings.TrimSpace(message) == "" {
		return
	}
	if !s.interactive {
		if s.fallback != nil {
			fmt.Fprintln(s.fallback, message)
		}
		return
	}
	s.mu.Lock()
	ui := s.ui
	if ui == nil && !s.handedOff {
		s.buffered = append(s.buffered, message)
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	if ui != nil {
		ui.PrintWarning(s.redact(message))
		return
	}
	if s.fallback != nil {
		fmt.Fprintln(s.fallback, message)
	}
}

// Write implements io.Writer by splitting incoming diagnostic text into lines.
func (s *startupWarningSink) Write(p []byte) (int, error) {
	if !s.interactive {
		if s.fallback == nil {
			return len(p), nil
		}
		return s.fallback.Write(p)
	}
	text := strings.ReplaceAll(string(p), "\r\n", "\n")
	var live []string
	var ui *tui.UI
	var toFallback []string

	s.mu.Lock()
	s.pendingLine += text
	for {
		idx := strings.IndexByte(s.pendingLine, '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimSpace(s.pendingLine[:idx])
		s.pendingLine = s.pendingLine[idx+1:]
		if line == "" {
			continue
		}
		switch {
		case s.ui != nil:
			ui = s.ui
			live = append(live, line)
		case !s.handedOff:
			s.buffered = append(s.buffered, line)
		default:
			toFallback = append(toFallback, line)
		}
	}
	s.mu.Unlock()

	for _, line := range live {
		ui.PrintWarning(s.redact(line))
	}
	for _, line := range toFallback {
		if s.fallback != nil {
			fmt.Fprintln(s.fallback, line)
		}
	}
	return len(p), nil
}

// AttachUI hands buffered startup warnings to ui and routes subsequent
// warnings to ui.PrintWarning until DetachUI is called.
func (s *startupWarningSink) AttachUI(ui *tui.UI) {
	if !s.interactive || ui == nil {
		return
	}
	s.mu.Lock()
	if rem := strings.TrimSpace(s.pendingLine); rem != "" {
		s.buffered = append(s.buffered, rem)
	}
	s.pendingLine = ""
	raw := s.buffered
	s.buffered = nil
	s.mu.Unlock()

	if len(raw) > 0 {
		redacted := make([]string, 0, len(raw))
		for _, line := range raw {
			if line = strings.TrimSpace(s.redact(line)); line != "" {
				redacted = append(redacted, line)
			}
		}
		if len(redacted) > 0 {
			ui.SetStartupWarnings(redacted)
		}
	}

	s.mu.Lock()
	if rem := strings.TrimSpace(s.pendingLine); rem != "" {
		s.buffered = append(s.buffered, rem)
	}
	s.pendingLine = ""
	late := s.buffered
	s.buffered = nil
	s.handedOff = true
	s.ui = ui
	s.mu.Unlock()

	for _, line := range late {
		if line = strings.TrimSpace(s.redact(line)); line != "" {
			ui.PrintWarning(line)
		}
	}
}

// DetachUI stops routing warnings to the UI and flushes any startup warnings
// that the UI exited before rendering back to fallback.
func (s *startupWarningSink) DetachUI() {
	if !s.interactive {
		return
	}
	s.mu.Lock()
	ui := s.ui
	s.ui = nil
	rem := strings.TrimSpace(s.pendingLine)
	s.pendingLine = ""
	s.mu.Unlock()

	if ui != nil {
		for _, warning := range ui.DrainUnshownStartupWarnings() {
			if s.fallback != nil {
				fmt.Fprintln(s.fallback, warning)
			}
		}
	}
	if rem != "" && s.fallback != nil {
		fmt.Fprintln(s.fallback, rem)
	}
}

// FlushToFallback writes any buffered warnings to fallback if the UI was never
// attached (for example, when startup exited early on a fatal error).
func (s *startupWarningSink) FlushToFallback() {
	if !s.interactive {
		return
	}
	s.mu.Lock()
	if s.handedOff {
		s.mu.Unlock()
		return
	}
	if rem := strings.TrimSpace(s.pendingLine); rem != "" {
		s.buffered = append(s.buffered, rem)
	}
	s.pendingLine = ""
	buffered := s.buffered
	s.buffered = nil
	s.mu.Unlock()

	if s.fallback == nil {
		return
	}
	for _, line := range buffered {
		fmt.Fprintln(s.fallback, line)
	}
}
