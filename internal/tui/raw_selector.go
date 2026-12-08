package tui

import "fmt"

const commandViewHint = "Ctrl+C closes view | Esc back"

// BeginRawSelector gives command views the area between tabs and status.
// Conversation controls are hidden until the view returns to the composer.
func (v *TerminalView) BeginRawSelector() {
	if !v.fixedInput || v.out == nil || v.height < 5 {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.commandViewActive = true
	v.commandViewStatusRows = statusBarLineCount(v.StatusBar())
	lastOutputRow := v.StatusScrollBottomLocked()
	firstOutputRow := 2
	fmt.Fprintf(v.out, "\x1b[%d;%dr\x1b[%d;1H\x1b[?7l", firstOutputRow, lastOutputRow, firstOutputRow)
	for row := firstOutputRow; row <= v.StatusTaskRowLocked(); row++ {
		fmt.Fprintf(v.out, "\x1b[%d;1H\x1b[2K%s", row, (themeWriter{palette: v.OutputTheme(), color: true, width: v.width}).paintRow(""))
	}
	fmt.Fprintf(v.out, "\x1b[?7h\x1b[%d;1H", firstOutputRow)
	v.statusBarText = ""
	v.DrawStatusBarLocked()
	v.inputFrame = ""
}

func (v *TerminalView) CommandViewHeightLocked() int {
	return max(1, v.StatusScrollBottomLocked()-1)
}

func (v *TerminalView) DrawCommandViewHintLocked() {
	hint := truncateDiffLine(commandViewHint, v.width, v.unicode)
	hint = renderThemeStatusBarLine(hint, v.width, v.OutputTheme(), v.ColorEnabled())
	fmt.Fprintf(v.out, "\x1b[s\x1b[?7l\x1b[%d;1H\x1b[2K%s\x1b[?7h\x1b[u", v.StatusTaskRowLocked(), hint)
}

func selectorFirstOutputRow(out interface{}) int {
	if positioned, ok := out.(interface{ firstOutputRow() int }); ok {
		return positioned.firstOutputRow()
	}
	return 2
}

// EndRawSelector restores the normal screen region after raw selector output
// has been cleared, then redraws the active output and fixed footer together.
func (v *TerminalView) EndRawSelector() {
	if !v.fixedInput || v.out == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.commandViewActive = false
	v.commandViewStatusRows = 0
	v.statusBarText = ""
	fmt.Fprint(v.out, "\x1b[r")
	v.inputFrame = ""
	v.PaintFixedLocked(0)
}
