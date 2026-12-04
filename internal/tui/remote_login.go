package tui

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/skip2/go-qrcode"
)

// Login credentials never pass through display/history: those are exported,
// persisted, and mirrored to remote controllers.
func (u *UI) showRemoteLogin(login RemoteLogin) {
	qr, err := qrcode.New(login.URL, qrcode.Medium)
	var rows []string
	if err == nil {
		rows = terminalQRWithUnicode(qr.Bitmap(), u.view.unicode)
	}
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	if u.remote.loginTimer != nil {
		u.remote.loginTimer.Stop()
	}
	u.detachRemoteQRFileLocked()
	u.remote.login, u.remote.qr = &login, rows
	if login.OpenAccess {
		if u.view.fixedInput {
			u.termView().PaintFixedLocked(0)
		}
		return
	}
	u.remote.loginTimer = time.AfterFunc(time.Until(login.ExpiresAt), func() {
		u.view.mu.Lock()
		defer u.view.mu.Unlock()
		if u.remote.login != &login {
			return
		}
		// Drop the raw token as soon as its display expires. The saved PNG,
		// if any, is kept on disk.
		u.remote.login.URL, u.remote.qr = "", nil
		u.detachRemoteQRFileLocked()
		if u.view.fixedInput {
			u.termView().PaintFixedLocked(0)
		} else if u.view.out != nil {
			fmt.Fprintln(u.view.out, "\r\nLogin link expired. Run /remote for a new link.\r")
		}
	})
	if u.view.fixedInput {
		u.termView().PaintFixedLocked(0)
	} else if u.view.out != nil {
		for i, row := range u.remoteLoginRows(max(1, u.view.width), max(1, u.view.height-4)) {
			if i == 0 {
				row = u.remoteLoginHeading(row)
			}
			fmt.Fprintf(u.view.out, "%s\r\n", row)
		}
	}
}

func (u *UI) clearRemoteLogin() {
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	if u.remote.loginTimer != nil {
		u.remote.loginTimer.Stop()
		u.remote.loginTimer = nil
	}
	u.detachRemoteQRFileLocked()
	if u.remote.login == nil {
		return
	}
	u.remote.login, u.remote.qr = nil, nil
	if u.view.fixedInput {
		u.termView().PaintFixedLocked(0)
	}
}

// saveRemoteQR stores only the current login's QR in a private temporary file.
// The file is kept on disk so a saved copy remains after the login expires,
// is replaced, or the panel is dismissed.
func (u *UI) saveRemoteQR() (string, error) {
	u.view.mu.Lock()
	defer u.view.mu.Unlock()
	if u.remote.login == nil || u.remote.login.URL == "" || (!u.remote.login.OpenAccess && !time.Now().Before(u.remote.login.ExpiresAt)) {
		return "", errors.New("login link expired; run /remote for a new link")
	}
	if u.remote.qrFile != "" {
		return u.remote.qrFile, nil
	}
	image, err := qrcode.Encode(u.remote.login.URL, qrcode.Medium, 512)
	if err != nil {
		return "", fmt.Errorf("generate QR PNG: %w", err)
	}
	file, err := os.CreateTemp("", "qcode-remote-*.png")
	if err != nil {
		return "", fmt.Errorf("create QR PNG: %w", err)
	}
	path := file.Name()
	if _, err = file.Write(image); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return "", fmt.Errorf("write QR PNG: %w", err)
	}
	if err = file.Close(); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("close QR PNG: %w", err)
	}
	u.remote.qrFile = path
	return path, nil
}

// Caller holds screenMu. Detaching forgets the saved path without deleting
// the file so the user's saved QR PNG remains on disk.
func (u *UI) detachRemoteQRFileLocked() {
	u.remote.qrFile = ""
}

// Caller holds screenMu. The QR is either displayed intact or omitted.
func (u *UI) remoteLoginRows(width, height int) []string {
	if u.remote.login == nil || width < 1 || height < 1 {
		return nil
	}
	login := u.remote.login
	if login.OpenAccess {
		rows := []string{"Remote link (NO AUTH" + interfaceGlyph(u.view.unicode, " — ", " - ") + "anyone with this URL can control qcode)"}
		for remaining := login.URL; len(remaining) > 0; {
			n := min(len(remaining), width)
			rows = append(rows, remaining[:n])
			remaining = remaining[n:]
		}
		rows = append(rows, "")
		if len(u.remote.qr) > 0 && visibleWidth(u.remote.qr[0]) <= width && len(rows)+len(u.remote.qr) <= height {
			rows = append(rows, u.remote.qr...)
		} else {
			rows = append(rows, "Enlarge the terminal or select Save QR as PNG.")
		}
		if len(rows) > height {
			return []string{truncateDiffLine("Enlarge the terminal or select Save QR as PNG.", width, false)}
		}
		for i := range rows {
			rows[i] = truncateDiffLine(rows[i], width, u.view.unicode)
		}
		return rows
	}
	if !time.Now().Before(login.ExpiresAt) {
		return []string{truncateDiffLine("Login link expired. Run /remote for a new link.", width, false)}
	}
	rows := []string{"Remote login (click or scan; single use)", "Valid for 3 minutes; expires at " + login.ExpiresAt.Format("15:04:05")}
	// The unmodified URL remains one logical line when it fits; otherwise
	// wrap it by terminal cells without passing it through shared history.
	for remaining := login.URL; len(remaining) > 0; {
		n := min(len(remaining), width)
		rows = append(rows, remaining[:n])
		remaining = remaining[n:]
	}
	rows = append(rows, "")
	if len(u.remote.qr) > 0 && visibleWidth(u.remote.qr[0]) <= width && len(rows)+len(u.remote.qr) <= height {
		rows = append(rows, u.remote.qr...)
	} else {
		rows = append(rows, "Enlarge the terminal or select Save QR as PNG.")
	}
	if len(rows) > height {
		return []string{truncateDiffLine("Enlarge the terminal or select Save QR as PNG.", width, false)}
	}
	for i := range rows {
		rows[i] = truncateDiffLine(rows[i], width, u.view.unicode)
	}
	return rows
}

// OSC 8 keeps the complete target clickable even when the displayed URL wraps.
// Add it after layout so the secret target never affects measured row widths.
func (u *UI) remoteLoginHeading(row string) string {
	if u.remote.login == nil || u.remote.login.URL == "" || (!u.remote.login.OpenAccess && !time.Now().Before(u.remote.login.ExpiresAt)) {
		return row
	}
	return terminalLink(row, u.remote.login.URL)
}

func terminalLink(label, target string) string {
	return "\x1b]8;;" + target + "\x1b\\" + label + "\x1b]8;;\x1b\\"
}

func terminalQR(bitmap [][]bool) []string {
	return terminalQRWithUnicode(bitmap, true)
}

func terminalQRWithUnicode(bitmap [][]bool, unicodeEnabled bool) []string {
	var rows []string
	if !unicodeEnabled {
		// Two spaces per module preserve the square QR geometry using only
		// ASCII characters. Explicit backgrounds keep its contrast intact.
		for _, modules := range bitmap {
			var row strings.Builder
			for _, black := range modules {
				if black {
					row.WriteString("\x1b[40m  ")
				} else {
					row.WriteString("\x1b[47m  ")
				}
			}
			row.WriteString("\x1b[0m")
			rows = append(rows, row.String())
		}
		return rows
	}
	for y := 0; y < len(bitmap); y += 2 {
		var row strings.Builder
		row.WriteString("\x1b[30;47m")
		for x, top := range bitmap[y] {
			bottom := y+1 < len(bitmap) && bitmap[y+1][x]
			switch {
			case top && bottom:
				row.WriteRune('█')
			case top:
				row.WriteRune('▀')
			case bottom:
				row.WriteRune('▄')
			default:
				row.WriteByte(' ')
			}
		}
		row.WriteString("\x1b[0m")
		rows = append(rows, row.String())
	}
	return rows
}
