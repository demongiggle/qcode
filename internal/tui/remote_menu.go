package tui

import (
	"fmt"
	"strings"
)

const remoteMenuWake = "\x00"

type remoteMenuChoice int

const (
	remoteAccept remoteMenuChoice = iota
	remoteSaveQR
	remoteCloseConnection
)

type remoteCloseChoice int

const (
	remoteBack remoteCloseChoice = iota
	remoteConfirmClose
)

type remoteCloseResult int

const (
	remoteCloseConfirmed remoteCloseResult = iota
	remoteCloseBack
	remoteCloseCancelled
)

func (u *UI) selectRemoteMode(current RemoteMode) (RemoteMode, bool, error) {
	modes := []RemoteMode{RemoteModePureWeb, RemoteModePureWebOpen, RemoteModeTailscale}
	selected := 0
	for index, mode := range modes {
		if mode == current {
			selected = index
			break
		}
	}
	var mode RemoteMode
	var accepted bool
	err := u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
		for {
			rows := renderRemoteModeMenu(u.termView().ThemedSelectorWriter(), modes, selected, u.view.width, ColorEnabled(u.view.out))
			key, err := readSelectorKey(in)
			if err != nil {
				clearSelector(u.termView().ThemedSelectorWriter(), rows)
				return err
			}
			switch key {
			case "\r", "\n":
				clearSelector(u.termView().ThemedSelectorWriter(), rows)
				mode, accepted = modes[selected], true
				return nil
			case string([]byte{ctrlC}), "\x1b":
				clearSelector(u.termView().ThemedSelectorWriter(), rows)
				return nil
			case arrowUpSequence, arrowDownSequence:
				if key == arrowUpSequence {
					selected = (selected - 1 + len(modes)) % len(modes)
				} else {
					selected = (selected + 1) % len(modes)
				}
				clearSelector(u.termView().ThemedSelectorWriter(), rows)
			}
		}
	})
	return mode, accepted, err
}

func renderRemoteModeMenu(out interface{ Write([]byte) (int, error) }, modes []RemoteMode, selected, width int, color bool) int {
	setListFooter(out, "Enter: select | Up/Down: move", selectorLeaveHint)
	rows := []string{"Remote control | Connection method"}
	for index, mode := range modes {
		name, detail := "Pure Web", "Trusted LAN HTTP; scan a one-time QR link"
		if mode == RemoteModePureWebOpen {
			name, detail = "Pure Web (No auth, danger!)", "Trusted LAN HTTP; anyone who knows the URL can control qcode"
		} else if mode == RemoteModeTailscale {
			name, detail = "Tailscale", "HTTPS through tailscale serve and named tailnet identity"
		}
		prefix := "  "
		if index == selected {
			prefix = "> "
		}
		line := prefix + name + interfaceGlyph(UnicodeEnabled(), " — ", " - ") + detail
		if color && index == selected {
			line = cyan + bold + line + reset
		}
		rows = append(rows, line)
	}
	for i, row := range rows {
		row = truncateDiffLine(row, width, false)
		if i == 0 {
			row = viewHeading(row, color)
		}
		printSelectorRow(out, row)
	}
	return len(rows)
}

func (u *UI) selectRemoteNetwork(networks []RemoteNetwork) (bool, RemoteNetwork, bool, error) {
	selected := 0
	var accepted, back bool
	var chosen RemoteNetwork
	err := u.inputCtrl().RunRawSelector(func(in *interruptReader) error {
		for {
			rows := renderRemoteNetworkMenu(u.termView().ThemedSelectorWriter(), networks, selected, u.view.width, ColorEnabled(u.view.out))
			key, err := readSelectorKey(in)
			if err != nil {
				clearSelector(u.termView().ThemedSelectorWriter(), rows)
				return err
			}
			switch key {
			case "\r", "\n":
				clearSelector(u.termView().ThemedSelectorWriter(), rows)
				accepted, chosen = true, networks[selected]
				return nil
			case string([]byte{ctrlC}):
				clearSelector(u.termView().ThemedSelectorWriter(), rows)
				return nil
			case "\x1b":
				clearSelector(u.termView().ThemedSelectorWriter(), rows)
				back = true
				return nil
			case arrowUpSequence, arrowDownSequence:
				if key == arrowUpSequence {
					selected = (selected - 1 + len(networks)) % len(networks)
				} else {
					selected = (selected + 1) % len(networks)
				}
				clearSelector(u.termView().ThemedSelectorWriter(), rows)
			}
		}
	})
	return accepted, chosen, back, err
}

func renderRemoteNetworkMenu(out interface{ Write([]byte) (int, error) }, networks []RemoteNetwork, selected, width int, color bool) int {
	setListFooter(out, "Enter: select | Up/Down: move", selectorLeaveHint)
	rows := []string{"Pure Web | LAN interface"}
	for index, network := range networks {
		prefix := "  "
		if index == selected {
			prefix = "> "
		}
		line := fmt.Sprintf("%s%s%s%s (subnet %s)", prefix, network.Name, interfaceGlyph(UnicodeEnabled(), " — ", " - "), network.Address, network.Subnet)
		if color && index == selected {
			line = cyan + bold + line + reset
		}
		rows = append(rows, line)
	}
	for i, row := range rows {
		row = truncateDiffLine(row, width, false)
		if i == 0 {
			row = viewHeading(row, color)
		}
		printSelectorRow(out, row)
	}
	return len(rows)
}

func (u *UI) showRemoteActive(status RemoteStatus) error {
	selected := remoteAccept
	notice := ""
	staticRows := 7 // title, address, connections, spacer, and three actions
	if status.Mode != RemoteModeTailscale {
		staticRows++
	}
	// Keep this page modal while agent output streams in the background. The
	// raw selector prevents fixed-layout redraws from replacing the QR page.
	u.armRemoteMenu()
	u.termView().BeginRawSelector()
	defer func() {
		u.setRemoteMenuActive(false)
		if in := u.inputController.Reader(); in != nil {
			in.setRaw(false)
		}
		u.termView().EndRawSelector()
	}()
	for {
		u.view.mu.Lock()
		loginHeight := max(1, u.termView().CommandViewHeightLocked()-staticRows-1)
		u.view.mu.Unlock()
		if notice != "" {
			loginHeight = max(1, loginHeight-len(strings.Split(wrapANSI(notice, u.view.width, ""), "\n")))
		}
		u.view.mu.Lock()
		loginRows := u.remoteLoginRows(u.view.width, loginHeight)
		loginURL := ""
		if u.remote.login != nil {
			loginURL = u.remote.login.URL
		}
		u.view.mu.Unlock()
		rows := renderRemoteActiveMenu(u.termView().ThemedSelectorWriter(), status, selected, loginRows, loginURL, notice, u.view.width, ColorEnabled(u.view.out))
		key, err := readSelectorKey(u.inputController.Reader())
		if err != nil {
			clearSelector(u.termView().ThemedSelectorWriter(), rows)
			return err
		}
		switch key {
		case remoteMenuWake:
			clearSelector(u.termView().ThemedSelectorWriter(), rows)
			return nil
		case string([]byte{ctrlC}), "\x1b":
			clearSelector(u.termView().ThemedSelectorWriter(), rows)
			return nil
		case arrowUpSequence, arrowDownSequence:
			if key == arrowUpSequence {
				selected = (selected - 1 + 3) % 3
			} else {
				selected = (selected + 1) % 3
			}
			clearSelector(u.termView().ThemedSelectorWriter(), rows)
		case "\r", "\n":
			clearSelector(u.termView().ThemedSelectorWriter(), rows)
			if selected == remoteAccept {
				u.clearRemoteLogin()
				return nil
			}
			if selected == remoteSaveQR {
				path, err := u.saveRemoteQR()
				if err != nil {
					notice = "Unable to save QR: " + err.Error()
				} else {
					notice = "QR PNG: " + path
				}
				continue
			}
			confirmation, err := u.confirmRemoteClose(status)
			if err != nil {
				return err
			}
			switch confirmation {
			case remoteCloseBack:
				continue
			case remoteCloseCancelled:
				return nil
			}
			u.clearRemoteLogin()
			if err := u.remote.service.Stop(); err != nil {
				return err
			}
			u.termView().DrawStatusBar()
			u.view.PrintSystemMessage(green + "Remote connection closed." + reset)
			return nil
		}
	}
}

func (u *UI) setRemoteMenuActive(active bool) {
	u.remote.menuMu.Lock()
	u.remote.menuActive, u.remote.menuWake = active, false
	u.remote.menuMu.Unlock()
}

func (u *UI) armRemoteMenu() {
	u.setRemoteMenuActive(true)
	in := u.inputController.Reader()
	if in != nil {
		in.setRaw(true)
	}
	u.remote.menuMu.Lock()
	wake := u.remote.menuActive && u.remote.menuWake
	u.remote.menuMu.Unlock()
	if wake && in != nil {
		in.wakeRaw()
	}
}

func (u *UI) dismissRemoteMenuForInput() {
	u.remote.menuMu.Lock()
	active := u.remote.menuActive && !u.remote.menuWake
	if active {
		u.remote.menuWake = true
	}
	u.remote.menuMu.Unlock()
	if active {
		if in := u.inputController.Reader(); in != nil {
			in.wakeRaw()
		}
	}
}

func renderRemoteActiveMenu(out interface{ Write([]byte) (int, error) }, status RemoteStatus, selected remoteMenuChoice, loginRows []string, loginURL, notice string, width int, color bool) int {
	setListFooter(out, "Enter: select | Up/Down: move", selectorLeaveHint)
	separator := interfaceGlyph(UnicodeEnabled(), " · ", " | ")
	mode := "Pure Web" + separator + "trusted LAN HTTP"
	if status.Mode == RemoteModePureWebOpen {
		mode = "Pure Web (NO AUTH)" + separator + "anyone with the URL can control qcode"
	}
	if status.Mode == RemoteModeTailscale {
		mode = "Tailscale" + separator + "HTTPS and tailnet identity"
	}
	rows := []string{
		"Remote control active | " + mode,
		"Address: " + status.URL,
		fmt.Sprintf("Connections: %d active browser sessions", status.Connections),
	}
	if status.Mode == RemoteModePureWeb {
		rows = append(rows, "Warning: LAN HTTP is unencrypted; use only on a trusted network.")
	} else if status.Mode == RemoteModePureWebOpen {
		rows = append(rows, "DANGER: no login is required; anyone with this URL has full remote control.")
	}
	loginStart := len(rows)
	rows = append(rows, loginRows...)
	loginEnd := len(rows)
	if notice != "" {
		rows = append(rows, strings.Split(wrapANSI(notice, width, ""), "\n")...)
	}
	rows = append(rows, "", "  Accept", "  Save QR as PNG", "  Close Connection")
	actionStart := len(rows) - 3
	for index := range rows {
		row := rows[index]
		if index == actionStart+int(selected) {
			row = ">" + row[1:]
			if color {
				row = cyan + bold + row + reset
			}
		}
		row = truncateDiffLine(row, width, false)
		switch index {
		case 0:
			row = viewHeading(row, color)
		case 1, 2:
			row = fieldLabel(row, color)
		case loginStart:
			if loginStart < loginEnd {
				row = viewHeading(row, color)
			}
		}
		if loginURL != "" && index >= loginStart && index < loginEnd {
			loginRow := index - loginStart
			if loginRow == 0 || (row != "" && strings.Contains(loginURL, row)) {
				row = terminalLink(row, loginURL)
			}
		}
		printSelectorRow(out, row)
	}
	return len(rows)
}

func (u *UI) confirmRemoteClose(status RemoteStatus) (remoteCloseResult, error) {
	selected := remoteBack
	for {
		rows := []string{
			fmt.Sprintf("Close remote connection? This disconnects %d browser sessions.", status.Connections),
			"  Back",
			"  Close Connection",
		}
		for index, row := range rows {
			if index == 1+int(selected) {
				row = ">" + row[1:]
				if ColorEnabled(u.view.out) {
					row = cyan + bold + row + reset
				}
			}
			row = truncateDiffLine(row, u.view.width, false)
			if index == 0 {
				row = viewHeading(row, u.view.ColorEnabled())
			}
			printSelectorRow(u.termView().ThemedSelectorWriter(), row)
		}
		key, err := readSelectorKey(u.inputController.Reader())
		clearSelector(u.termView().ThemedSelectorWriter(), len(rows))
		if err != nil {
			return remoteCloseCancelled, err
		}
		if key == string([]byte{ctrlC}) {
			return remoteCloseCancelled, nil
		}
		if key == "\x1b" {
			return remoteCloseBack, nil
		}
		switch key {
		case arrowUpSequence, arrowDownSequence:
			selected = 1 - selected
		case "\r", "\n":
			if selected == remoteConfirmClose {
				return remoteCloseConfirmed, nil
			}
			return remoteCloseBack, nil
		}
	}
}
