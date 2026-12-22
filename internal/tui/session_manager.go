package tui

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/term"

	"qcode/internal/redaction"
	"qcode/internal/session"
)

// SavedSessionSelection retains the terminal input reader so that the picker
// and the resumed UI never compete for keystrokes.
type SavedSessionSelection struct {
	Workspace string
	id        string
	input     *interruptReader
}

func (s *SavedSessionSelection) Input() io.Reader { return s.input }

func (s *SavedSessionSelection) NewUI(in, out *os.File, provider, model string) *UI {
	u := newUI(in, out, s.input, nil, provider, model, s.Workspace)
	u.startup.sessionID = s.id
	return u
}

// SetSessionCatalog installs the cross-workspace catalog used by /sessions.
func (u *UI) SetSessionCatalog(catalog *session.Catalog) {
	u.sessionCatalog = catalog
}

// TakeSessionSwitch returns and clears a pending cross-workspace switch
// requested by /sessions, or nil when there is none or the final save failed.
func (u *UI) TakeSessionSwitch() *SavedSessionSelection {
	selection := u.sessionSwitch
	u.sessionSwitch = nil
	if selection == nil || u.SessionSaveFailed() {
		return nil
	}
	return selection
}

// HasPendingSessionSwitch reports whether /sessions requested a
// cross-workspace switch, even if the final save then failed.
func (u *UI) HasPendingSessionSwitch() bool { return u.sessionSwitch != nil }

// SessionSaveFailed reports whether the latest session save failed.
func (u *UI) SessionSaveFailed() bool {
	if u.persistence == nil {
		return false
	}
	failed, _ := u.persistence.SaveStatus()
	return failed
}

// validateSavedSessionWorkspace rejects entries whose saved workspace no
// longer resolves to the original directory.
func validateSavedSessionWorkspace(entry session.Entry) error {
	resolved, err := filepath.EvalSymlinks(entry.Workspace)
	if err != nil {
		return fmt.Errorf("open workspace: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return fmt.Errorf("open workspace: %w", err)
	}
	if resolved != entry.Workspace || !info.IsDir() {
		return fmt.Errorf("saved workspace no longer points to the original directory")
	}
	return nil
}

func ManageSavedSessions(in, out *os.File, catalog *session.Catalog, policy *redaction.Policy) (*SavedSessionSelection, error) {
	if !term.IsTerminal(int(in.Fd())) || !term.IsTerminal(int(out.Fd())) {
		return nil, fmt.Errorf("qcode sessions requires an interactive terminal")
	}
	var byKey map[string]session.Entry
	refresh := func() ([]session.Entry, error) {
		entries, err := catalog.List()
		if err != nil {
			return nil, err
		}
		byKey = make(map[string]session.Entry, len(entries))
		for _, entry := range entries {
			byKey[sessionEntryKey(entry)] = entry
		}
		return entries, nil
	}
	entries, err := refresh()
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		fmt.Fprintln(out, "No saved sessions.")
		return nil, nil
	}
	state, err := term.MakeRaw(int(in.Fd()))
	if err != nil {
		return nil, fmt.Errorf("enable terminal mode: %w", err)
	}
	defer term.Restore(int(in.Fd()), state)
	fmt.Fprint(out, "\x1b[?1049h\x1b[?25l")
	defer fmt.Fprint(out, "\x1b[?25h\x1b[?1049l")
	input := newInterruptReader(in)
	input.setRaw(true)
	input.start()
	defer input.setRaw(false)
	var selection *SavedSessionSelection
	options := sessionPickerOptions{
		visible: maxSessionListRows, color: ColorEnabled(out), unicode: UnicodeEnabled(), manager: true,
		policy: policy, size: func() (int, int) { return terminalSize(out) }, refresh: refresh,
		rename:    func(key, name string) error { return catalog.Rename(byKey[key], name) },
		setPinned: func(key string, pinned bool) error { return catalog.SetPinned(byKey[key], pinned) },
		deleteSession: func(key string) (bool, error) {
			return false, catalog.Delete(byKey[key])
		},
		deleteAllSessions: func() (bool, error) { return false, catalog.DeleteAll() },
		deleteSelected: func(keys []string) error {
			selected := make([]session.Entry, 0, len(keys))
			for _, key := range keys {
				selected = append(selected, byKey[key])
			}
			return catalog.Delete(selected...)
		},
		accept: func(key string) error {
			entry := byKey[key]
			if entry.Problem != "" {
				return fmt.Errorf("%s", entry.Problem)
			}
			if err := validateSavedSessionWorkspace(entry); err != nil {
				return err
			}
			selection = &SavedSessionSelection{Workspace: entry.Workspace, id: entry.ID, input: input}
			return nil
		},
	}
	if _, _, err := runSessionPicker(input, out, entries, options); err != nil && err != io.EOF {
		return nil, err
	}
	return selection, nil
}

// manageSessions implements /sessions: the cross-workspace counterpart of
// /resume. Same-workspace sessions restore in place; another workspace's
// session exits the UI so the process can rebuild it there.
func (u *UI) manageSessions() commandResult {
	return u.browseSessions(true)
}

func (u *UI) browseSessions(global bool) commandResult {
	if u.persistence == nil || u.sessionCatalog == nil {
		u.view.PrintSystemMessage("Session management is unavailable.")
		return commandHandled
	}
	catalog := u.sessionCatalog
	beforeID := u.persistence.Current().ID
	isCurrent := func(entry session.Entry) bool {
		cur := u.persistence.Current()
		return entry.ID == cur.ID && entry.Workspace == cur.Workspace
	}
	var byKey map[string]session.Entry
	refresh := func() ([]session.Entry, error) {
		var entries []session.Entry
		var err error
		if global {
			entries, err = catalog.List()
		} else {
			entries, err = catalog.ListForWorkspace(u.persistence.Current().Workspace, "")
		}
		if err != nil {
			return nil, err
		}
		cur := u.persistence.Current()
		byKey = make(map[string]session.Entry, len(entries))
		for i := range entries {
			// The catalog never marks the live session; do it here from a
			// fresh snapshot so the picker can flag and guard it.
			entries[i].Current = entries[i].ID == cur.ID && entries[i].Workspace == cur.Workspace
			byKey[sessionEntryKey(entries[i])] = entries[i]
		}
		return entries, nil
	}
	entries, err := refresh()
	if err != nil {
		u.view.PrintSystemMessage("Cannot list sessions: " + err.Error())
		return commandHandled
	}
	if len(entries) == 0 {
		if global {
			u.view.PrintSystemMessage("No saved sessions.")
		} else {
			u.view.PrintSystemMessage("No saved sessions for this workspace.")
		}
		return commandHandled
	}
	options := sessionPickerOptions{
		refresh: refresh,
		rename: func(key, name string) error {
			return catalog.Rename(byKey[key], name)
		},
		setPinned: func(key string, pinned bool) error {
			return catalog.SetPinned(byKey[key], pinned)
		},
		deleteSession: func(key string) (bool, error) {
			entry := byKey[key]
			if isCurrent(entry) {
				// Throw the current session away and start fresh; closing
				// the picker mirrors /resume deleting the current session.
				return u.persistence.Delete(entry.ID)
			}
			return false, catalog.Delete(entry)
		},
		deleteAllSessions: func() (bool, error) {
			for _, entry := range byKey {
				if isCurrent(entry) {
					current := entry
					return u.persistence.DeleteCurrentWith(func() error {
						// Remove everything else first; only a fully
						// successful sweep may delete the current
						// snapshot, mirroring Service.DeleteAll. A
						// partial failure keeps the current session
						// and its file instead of discarding the
						// prepared replacement.
						if err := catalog.DeleteAllExcept(current); err != nil {
							return err
						}
						return catalog.Delete(current)
					})
				}
			}
			return false, catalog.DeleteAll()
		},
		deleteSelected: func(keys []string) error {
			var others []session.Entry
			var current session.Entry
			includesCurrent := false
			for _, key := range keys {
				entry := byKey[key]
				if isCurrent(entry) {
					current, includesCurrent = entry, true
				} else {
					others = append(others, entry)
				}
			}
			if !includesCurrent {
				return catalog.Delete(others...)
			}
			// The marked-delete path discards the closed flag, so the picker
			// stays open and refreshes onto the fresh session. Remove the
			// non-current entries first so a partial failure cannot delete
			// the current snapshot while discarding the replacement.
			_, err := u.persistence.DeleteCurrentWith(func() error {
				if err := catalog.Delete(others...); err != nil {
					return err
				}
				return catalog.Delete(current)
			})
			return err
		},
		accept: func(key string) error { return u.openSessionEntry(byKey[key]) },
	}
	if !global {
		// Bulk deletion stays scoped to sessions owned by this workspace.
		options.deleteAllSessions = u.deleteAllSessions
		options.deleteSelected = nil
	}
	var pickerErr error
	_ = u.inputCtrl().RunRawSelector(func(*interruptReader) error {
		_, _, pickerErr = u.pickCatalogSession(entries, options)
		return nil
	})
	u.termView().RepaintActive()
	if pickerErr != nil && !errors.Is(pickerErr, io.EOF) {
		u.view.PrintSystemMessage(pickerErr.Error())
	}
	if u.sessionSwitch != nil {
		return commandExit
	}
	if id := u.persistence.Current().ID; id != beforeID {
		u.activateRestoredTab()
		if _, err := u.persistence.store.LoadMetadata(id); err != nil {
			u.view.PrintSystemMessage("Session metadata: " + err.Error())
		}
	}
	return commandHandled
}

// Sessions have one owning workspace, even when found through another
// registered directory. Use the same handoff for /resume and /sessions.
func (u *UI) openSessionEntry(entry session.Entry) error {
	if entry.Problem != "" {
		return errors.New(entry.Problem)
	}
	if err := validateSavedSessionWorkspace(entry); err != nil {
		return err
	}
	cur := u.persistence.Current()
	if entry.Workspace == cur.Workspace {
		return u.restoreSession(entry.ID)
	}
	if busy := u.persistence.BusyAgent(); busy != "" {
		return fmt.Errorf("finish or cancel busy agent %s before switching sessions", busy)
	}
	u.sessionSwitch = &SavedSessionSelection{
		Workspace: entry.Workspace,
		id:        entry.ID,
		input:     u.inputController.Reader(),
	}
	return nil
}
