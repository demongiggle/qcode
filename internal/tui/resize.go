package tui

import (
	"fmt"
	"time"
)

func (v *TerminalView) WatchResize() func() {
	events, stop := terminalResizeEvents()
	// Windows consoles do not deliver SIGWINCH.
	var poll <-chan time.Time
	if events == nil {
		ticker := time.NewTicker(250 * time.Millisecond)
		poll, stop = ticker.C, ticker.Stop
	}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-events:
				v.Resize()
			case <-poll:
				v.Resize()
			case <-done:
				return
			}
		}
	}()
	return func() {
		close(done)
		stop()
	}
}

func (v *TerminalView) Resize() {
	width, height := terminalSize(v.out)
	v.mu.Lock()
	if width == v.width && height == v.height {
		v.mu.Unlock()
		return
	}
	v.width, v.height = width, height
	// Terminal reflow can change rows even when their source text is the same.
	// Force the next fixed-layout render to rebuild the full screen.
	v.inputFrame = ""
	allViews := v.views()
	views := make([]*agentView, 0, len(allViews))
	for _, view := range allViews {
		views = append(views, view)
	}
	v.mu.Unlock()
	for _, view := range views {
		view.response.SetWidth(width)
	}
	if len(views) == 0 && v.responseWriter != nil {
		v.responseWriter.SetWidth(width)
	}
	v.commandMenu.setWidth(width)
	v.mu.Lock()
	if ctrl := v.inputCtrl(); ctrl != nil {
		ctrl.SetSize(width, height)
	}
	if height < 4 {
		v.statusActive = false
		fmt.Fprint(v.out, "\x1b[r\x1b[H\x1b[J")
		v.mu.Unlock()
		return
	}
	v.statusActive = true
	bottom := v.StatusScrollBottomLocked()
	start := v.LatestPromptStartLocked()
	fmt.Fprintf(v.out, "\x1b[%d;%dr\x1b[%d;1H", start, bottom, start)
	v.DrawTabBarLocked()
	if v.commandViewActive {
		if ctrl := v.inputCtrl(); ctrl != nil && ctrl.Reader() != nil {
			select {
			case ctrl.Reader().resize <- struct{}{}:
			default:
			}
		}
		v.DrawCommandViewHintLocked()
	} else {
		v.DrawStatusBarLocked()
	}
	v.mu.Unlock()
	v.RepaintActive()
}
