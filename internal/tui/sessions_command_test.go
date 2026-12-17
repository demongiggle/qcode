package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"qcode/internal/session"
)

// sessionsTestUI builds a UI rooted in workspace A whose local store and a
// second workspace B store share one catalog directory.
func sessionsTestUI(t *testing.T) (u *UI, manager *persistenceManager, catalog *session.Catalog, store *session.Store, otherStore *session.Store, catalogDir string) {
	t.Helper()
	u, manager = persistenceUI(t)
	catalogDir = t.TempDir()
	var err error
	store, err = session.Open(catalogDir, u.root)
	if err != nil {
		t.Fatal(err)
	}
	otherStore, err = session.Open(catalogDir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	catalog = session.NewCatalog(catalogDir, nil, nil)
	u.SetSessionCatalog(catalog)
	return u, manager, catalog, store, otherStore, catalogDir
}

func sessionsTestBuilders() SessionBuilders {
	return SessionBuilders{
		Restore: restoredPersistenceManager,
		Fresh: func(views AgentViewTarget, _ session.SavedAgent) (AgentController, error) {
			return freshPersistenceManager(views), nil
		},
	}
}

func enableSessionsForTest(t *testing.T, u *UI, store *session.Store) {
	t.Helper()
	if err := u.EnableSessions(store, sessionsTestBuilders()); err != nil {
		t.Fatal(err)
	}
}

func saveOtherWorkspaceSession(t *testing.T, otherStore *session.Store, preview string) session.Snapshot {
	t.Helper()
	target, _ := persistenceUI(t)
	snap, err := otherStore.New()
	if err != nil {
		t.Fatal(err)
	}
	snap.Agents, _ = target.manager.(savedAgentController).SaveAgents()
	snap.Attachment = testPresentationAttachment(t, target.snapshotPresentation())
	snap.Preview = preview
	snap.Recency = time.Now().UTC().Add(-time.Hour)
	if err := otherStore.Save(snap); err != nil {
		t.Fatal(err)
	}
	return snap
}

func saveCurrentSessionForTest(t *testing.T, u *UI) string {
	t.Helper()
	if err := u.saveSession(false); err != nil {
		t.Fatal(err)
	}
	return u.persistence.Current().ID
}

func feedSessionKeys(u *UI, keys string) {
	for _, b := range []byte(keys) {
		u.inputController.input.data <- b
	}
}

func catalogEntryForTest(t *testing.T, catalog *session.Catalog, id string) session.Entry {
	t.Helper()
	entries, err := catalog.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.ID == id {
			return entry
		}
	}
	t.Fatalf("catalog has no entry %s in %+v", id, entries)
	return session.Entry{}
}

func sessionsSystemOutput(u *UI) string {
	var builder strings.Builder
	builder.WriteString(strings.Join(u.view.display.Lines(), "\n"))
	for _, view := range u.views {
		builder.WriteString("\n")
		builder.WriteString(strings.Join(view.display.Lines(), "\n"))
	}
	return builder.String()
}

func TestSessionsCommandSwitchesToOtherWorkspace(t *testing.T) {
	u, _, catalog, store, otherStore, _ := sessionsTestUI(t)
	enableSessionsForTest(t, u, store)
	defer u.shutdownAgentManager()
	other := saveOtherWorkspaceSession(t, otherStore, "zebra other workspace")
	feedSessionKeys(u, "zebra other workspace\r")
	if result := u.manageSessions(); result != commandExit {
		t.Fatalf("manageSessions = %v, want exit for cross-workspace switch", result)
	}
	selection := u.TakeSessionSwitch()
	if selection == nil {
		t.Fatal("no pending session switch")
	}
	if selection.Workspace != other.Workspace || selection.id != other.ID {
		t.Fatalf("switch = workspace %q id %q, want %q/%q", selection.Workspace, selection.id, other.Workspace, other.ID)
	}
	if selection.input == nil || selection.input != u.inputController.Reader() {
		t.Fatal("switch did not retain the live terminal reader")
	}
	if again := u.TakeSessionSwitch(); again != nil {
		t.Fatalf("second TakeSessionSwitch = %+v, want nil after clearing", again)
	}
	if entry := catalogEntryForTest(t, catalog, other.ID); entry.Workspace != other.Workspace {
		t.Fatalf("catalog entry workspace = %q, want %q", entry.Workspace, other.Workspace)
	}
}

func TestSessionsCommandBusyAgentBlocksSwitch(t *testing.T) {
	u, manager, _, store, otherStore, _ := sessionsTestUI(t)
	enableSessionsForTest(t, u, store)
	defer u.shutdownAgentManager()
	other := saveOtherWorkspaceSession(t, otherStore, "zebra other workspace")
	currentID := u.persistence.Current().ID
	manager.agents[0].Summary.Status = session.StatusRunning
	feedSessionKeys(u, "zebra other workspace\r\x03")
	if result := u.manageSessions(); result != commandHandled {
		t.Fatalf("manageSessions with busy agent = %v, want handled (picker stays)", result)
	}
	if u.HasPendingSessionSwitch() || u.TakeSessionSwitch() != nil {
		t.Fatal("busy agent produced a session switch")
	}
	if u.persistence.Current().ID != currentID || u.persistence.Current().ID == other.ID {
		t.Fatal("busy switch changed the current session")
	}
}

func TestSessionsCommandRestoresSameWorkspaceInPlace(t *testing.T) {
	u, _, _, store, _, _ := sessionsTestUI(t)
	target, _ := persistenceUI(t)
	snap, err := store.New()
	if err != nil {
		t.Fatal(err)
	}
	snap.Agents, _ = target.manager.(savedAgentController).SaveAgents()
	snap.Attachment = testPresentationAttachment(t, target.snapshotPresentation())
	snap.Preview = "same workspace target"
	snap.Recency = time.Now().UTC().Add(-2 * time.Hour)
	if err := store.Save(snap); err != nil {
		t.Fatal(err)
	}
	enableSessionsForTest(t, u, store)
	defer u.shutdownAgentManager()
	feedSessionKeys(u, "same workspace target\r")
	if result := u.manageSessions(); result != commandHandled {
		t.Fatalf("same-workspace restore = %v, want handled", result)
	}
	if u.persistence.Current().ID != snap.ID {
		t.Fatalf("current = %s, want restored %s", u.persistence.Current().ID, snap.ID)
	}
	if u.HasPendingSessionSwitch() || u.TakeSessionSwitch() != nil {
		t.Fatal("same-workspace restore recorded a cross-workspace switch")
	}
}

func TestSessionsCommandCurrentEntryIsNoop(t *testing.T) {
	u, _, _, store, _, _ := sessionsTestUI(t)
	enableSessionsForTest(t, u, store)
	defer u.shutdownAgentManager()
	currentID := saveCurrentSessionForTest(t, u)
	manager := u.manager
	feedSessionKeys(u, "latest answer\r")
	if result := u.manageSessions(); result != commandHandled {
		t.Fatalf("current entry = %v, want handled", result)
	}
	if u.persistence.Current().ID != currentID || u.manager != manager || u.HasPendingSessionSwitch() {
		t.Fatal("selecting the current session changed state")
	}
}

func TestSessionsCommandDeleteCurrentStartsFresh(t *testing.T) {
	u, _, catalog, store, _, _ := sessionsTestUI(t)
	enableSessionsForTest(t, u, store)
	defer u.shutdownAgentManager()
	oldID := saveCurrentSessionForTest(t, u)
	if err := store.Rename(oldID, "delete current"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPinned(oldID, true); err != nil {
		t.Fatal(err)
	}
	feedSessionKeys(u, "delete current"+"\t"+arrowUpSequence+"\r"+arrowDownSequence+"\r")
	if result := u.manageSessions(); result != commandHandled {
		t.Fatalf("delete current = %v, want handled with picker closed", result)
	}
	newID := u.persistence.Current().ID
	if newID == oldID || newID == "" {
		t.Fatalf("fresh session not installed: %q (old %q)", newID, oldID)
	}
	if _, err := store.Load(oldID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted session remains: %v", err)
	}
	if metadata, err := store.LoadMetadata(oldID); err != nil || metadata != (session.Metadata{}) {
		t.Fatalf("deleted metadata remains: %+v, %v", metadata, err)
	}
	// Autosave and clean exit must not resurrect the departing session.
	if err := u.saveSession(false); err != nil {
		t.Fatal(err)
	}
	u.closeSession()
	if _, err := store.Load(oldID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("autosave resurrected the deleted session: %v", err)
	}
	if entries, err := catalog.List(); err != nil || len(entries) != 0 {
		t.Fatalf("catalog after delete current = %+v, %v", entries, err)
	}
}

func TestSessionsCommandDeleteAllIncludingCurrent(t *testing.T) {
	u, _, catalog, store, otherStore, _ := sessionsTestUI(t)
	enableSessionsForTest(t, u, store)
	defer u.shutdownAgentManager()
	oldID := saveCurrentSessionForTest(t, u)
	other := saveOtherWorkspaceSession(t, otherStore, "zebra other workspace")
	feedSessionKeys(u, "\x04"+arrowDownSequence+"\r")
	if result := u.manageSessions(); result != commandHandled {
		t.Fatalf("delete all = %v, want handled with picker closed", result)
	}
	if entries, err := catalog.List(); err != nil || len(entries) != 0 {
		t.Fatalf("catalog after delete all = %+v, %v", entries, err)
	}
	if _, err := otherStore.Load(other.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("other workspace session remains: %v", err)
	}
	if _, err := store.Load(oldID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("current session remains: %v", err)
	}
	if newID := u.persistence.Current().ID; newID == oldID || newID == "" {
		t.Fatalf("delete all did not install a fresh session: %q", newID)
	}
}

func TestSessionsCommandDeleteAllWithUnsavedCurrentKeepsConversation(t *testing.T) {
	u, _, catalog, store, otherStore, _ := sessionsTestUI(t)
	enableSessionsForTest(t, u, store)
	defer u.shutdownAgentManager()
	currentID := u.persistence.Current().ID
	manager := u.manager
	other := saveOtherWorkspaceSession(t, otherStore, "zebra other workspace")
	feedSessionKeys(u, "\x04"+arrowDownSequence+"\r\x03")
	if result := u.manageSessions(); result != commandHandled {
		t.Fatalf("delete all unsaved = %v, want handled", result)
	}
	if entries, err := catalog.List(); err != nil || len(entries) != 0 {
		t.Fatalf("catalog after delete all = %+v, %v", entries, err)
	}
	if _, err := otherStore.Load(other.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("other workspace session remains: %v", err)
	}
	if u.persistence.Current().ID != currentID || u.manager != manager {
		t.Fatal("delete all replaced an unsaved current conversation")
	}
}

func TestSessionsCommandMarkedDeleteIncludingCurrent(t *testing.T) {
	u, _, _, store, otherStore, _ := sessionsTestUI(t)
	enableSessionsForTest(t, u, store)
	defer u.shutdownAgentManager()
	oldID := saveCurrentSessionForTest(t, u)
	other := saveOtherWorkspaceSession(t, otherStore, "zebra other workspace")
	// Mark the current session under its preview filter, clear the filter,
	// mark the other workspace's session, then confirm Delete marked. The
	// picker stays open on the fresh session, so close it with Ctrl+C.
	feedSessionKeys(u, "latest answer"+"\x18"+"\x15"+"zebra other workspace"+"\x18"+"\x1b[3~"+arrowDownSequence+"\r"+"\x03")
	if result := u.manageSessions(); result != commandHandled {
		t.Fatalf("marked delete = %v, want handled", result)
	}
	if _, err := store.Load(oldID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marked current session remains: %v", err)
	}
	if _, err := otherStore.Load(other.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marked other session remains: %v", err)
	}
	if newID := u.persistence.Current().ID; newID == oldID || newID == "" {
		t.Fatalf("marked delete did not install a fresh session: %q", newID)
	}
	if u.HasPendingSessionSwitch() {
		t.Fatal("marked delete recorded a switch")
	}
}

func TestSessionsCommandMarkedDeleteExcludingCurrentWhileBusy(t *testing.T) {
	u, manager, _, store, otherStore, _ := sessionsTestUI(t)
	enableSessionsForTest(t, u, store)
	defer u.shutdownAgentManager()
	currentID := saveCurrentSessionForTest(t, u)
	first := saveOtherWorkspaceSession(t, otherStore, "zebra one")
	second := saveOtherWorkspaceSession(t, otherStore, "zebra two")
	manager.agents[0].Summary.Status = session.StatusRunning
	feedSessionKeys(u, "zebra"+"\x18"+arrowDownSequence+"\x18"+"\x1b[3~"+arrowDownSequence+"\r"+"\x03")
	if result := u.manageSessions(); result != commandHandled {
		t.Fatalf("busy marked delete = %v, want handled", result)
	}
	for _, snap := range []session.Snapshot{first, second} {
		if _, err := otherStore.Load(snap.ID); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("marked session %s remains: %v", snap.Preview, err)
		}
	}
	if u.persistence.Current().ID != currentID {
		t.Fatal("busy marked delete replaced the current session")
	}
	if _, err := store.Load(currentID); err != nil {
		t.Fatal("unmarked current session was deleted", err)
	}
}

func TestSessionsCommandRenameAndPinOtherWorkspace(t *testing.T) {
	u, _, catalog, store, otherStore, _ := sessionsTestUI(t)
	enableSessionsForTest(t, u, store)
	defer u.shutdownAgentManager()
	other := saveOtherWorkspaceSession(t, otherStore, "zebra other workspace")
	feedSessionKeys(u, "zebra other workspace"+"\t\r"+"renamed other"+"\r"+"\t"+arrowDownSequence+"\r"+"\x03")
	if result := u.manageSessions(); result != commandHandled {
		t.Fatalf("rename/pin = %v, want handled", result)
	}
	entry := catalogEntryForTest(t, catalog, other.ID)
	if entry.Name != "renamed other" || !entry.Pinned {
		t.Fatalf("catalog entry after rename/pin = name %q pinned %t, want renamed other/true", entry.Name, entry.Pinned)
	}
}

func TestSessionsCommandProblemEntryEnterStaysInPicker(t *testing.T) {
	u, _, _, store, otherStore, catalogDir := sessionsTestUI(t)
	enableSessionsForTest(t, u, store)
	defer u.shutdownAgentManager()
	currentID := u.persistence.Current().ID
	other := saveOtherWorkspaceSession(t, otherStore, "zebra other workspace")
	paths, err := filepath.Glob(filepath.Join(catalogDir, "*", other.ID+".json"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("find other session file: %v, %v", paths, err)
	}
	if err := os.WriteFile(paths[0], []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	feedSessionKeys(u, "\r\x03")
	if result := u.manageSessions(); result != commandHandled {
		t.Fatalf("problem entry = %v, want handled with picker still open until Ctrl+C", result)
	}
	if u.HasPendingSessionSwitch() || u.persistence.Current().ID != currentID {
		t.Fatal("entering a problem entry changed the current session")
	}
}

func TestSessionsCommandUnavailableWithoutPersistenceOrCatalog(t *testing.T) {
	t.Run("no persistence", func(t *testing.T) {
		u, _ := persistenceUI(t)
		u.SetSessionCatalog(session.NewCatalog(t.TempDir(), nil, nil))
		if result := u.manageSessions(); result != commandHandled {
			t.Fatalf("result = %v, want handled", result)
		}
		if !strings.Contains(sessionsSystemOutput(u), "Session management is unavailable.") {
			t.Fatalf("missing unavailable message in %q", sessionsSystemOutput(u))
		}
		if u.HasPendingSessionSwitch() {
			t.Fatal("unavailable command recorded a switch")
		}
	})
	t.Run("no catalog", func(t *testing.T) {
		u, _, _, store, _, _ := sessionsTestUI(t)
		u.sessionCatalog = nil
		enableSessionsForTest(t, u, store)
		defer u.shutdownAgentManager()
		if result := u.manageSessions(); result != commandHandled {
			t.Fatalf("result = %v, want handled", result)
		}
		if !strings.Contains(sessionsSystemOutput(u), "Session management is unavailable.") {
			t.Fatalf("missing unavailable message in %q", sessionsSystemOutput(u))
		}
	})
}

func TestSessionsCommandEmptyCatalog(t *testing.T) {
	u, _, _, store, _, _ := sessionsTestUI(t)
	enableSessionsForTest(t, u, store)
	defer u.shutdownAgentManager()
	if result := u.manageSessions(); result != commandHandled {
		t.Fatalf("empty catalog = %v, want handled", result)
	}
	if !strings.Contains(sessionsSystemOutput(u), "No saved sessions.") {
		t.Fatalf("missing empty message in %q", sessionsSystemOutput(u))
	}
}

func TestSessionsCommandTakeSwitchHonorsSaveFailure(t *testing.T) {
	u, _, _, store, _, _ := sessionsTestUI(t)
	enableSessionsForTest(t, u, store)
	defer u.shutdownAgentManager()
	selection := &SavedSessionSelection{Workspace: "/elsewhere", id: "abc"}
	u.sessionSwitch = selection
	if !u.HasPendingSessionSwitch() {
		t.Fatal("pending switch not reported")
	}
	u.persistence.ReportSave(errors.New("disk full"))
	if !u.SessionSaveFailed() {
		t.Fatal("save failure not reported")
	}
	if got := u.TakeSessionSwitch(); got != nil {
		t.Fatalf("TakeSessionSwitch with failed save = %+v, want nil", got)
	}

	u.persistence.ReportSave(nil)
	if u.SessionSaveFailed() {
		t.Fatal("cleared save reported as failed")
	}
	u.sessionSwitch = selection
	if got := u.TakeSessionSwitch(); got != selection {
		t.Fatalf("TakeSessionSwitch = %+v, want the pending selection", got)
	}
	if u.HasPendingSessionSwitch() {
		t.Fatal("TakeSessionSwitch did not clear the pending switch")
	}
}

// blockSessionPinRemoval replaces a session's pin metadata file with a
// non-empty directory so removing that session fails partway.
func blockSessionPinRemoval(t *testing.T, catalogDir string, id string) {
	t.Helper()
	snaps, err := filepath.Glob(filepath.Join(catalogDir, "*", id+".json"))
	if err != nil || len(snaps) != 1 {
		t.Fatalf("find session file: %v, %v", snaps, err)
	}
	pin := filepath.Join(filepath.Dir(snaps[0]), "metadata", id+".pin.json")
	if err := os.MkdirAll(pin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pin, "block-removal"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSessionsCommandDeleteAllFailureKeepsCurrentSession(t *testing.T) {
	u, _, _, store, otherStore, catalogDir := sessionsTestUI(t)
	enableSessionsForTest(t, u, store)
	defer u.shutdownAgentManager()
	oldID := saveCurrentSessionForTest(t, u)
	other := saveOtherWorkspaceSession(t, otherStore, "zebra other workspace")
	blockSessionPinRemoval(t, catalogDir, other.ID)
	manager := u.manager
	feedSessionKeys(u, "\x04"+arrowDownSequence+"\r"+"\x03")
	if result := u.manageSessions(); result != commandHandled {
		t.Fatalf("delete all with partial failure = %v, want handled", result)
	}
	if u.persistence.Current().ID != oldID || u.manager != manager {
		t.Fatal("partial delete-all replaced the current session")
	}
	if _, err := store.Load(oldID); err != nil {
		t.Fatal("partial delete-all removed the current snapshot", err)
	}
	if _, err := otherStore.Load(other.ID); err != nil {
		t.Fatal("blocked session snapshot should remain", err)
	}
}

func TestSessionsCommandMarkedDeleteFailureKeepsCurrentSession(t *testing.T) {
	u, _, _, store, otherStore, catalogDir := sessionsTestUI(t)
	enableSessionsForTest(t, u, store)
	defer u.shutdownAgentManager()
	oldID := saveCurrentSessionForTest(t, u)
	other := saveOtherWorkspaceSession(t, otherStore, "zebra other workspace")
	blockSessionPinRemoval(t, catalogDir, other.ID)
	manager := u.manager
	feedSessionKeys(u, "latest answer"+"\x18"+"\x15"+"zebra other workspace"+"\x18"+"\x1b[3~"+arrowDownSequence+"\r"+"\x03")
	if result := u.manageSessions(); result != commandHandled {
		t.Fatalf("marked delete with partial failure = %v, want handled", result)
	}
	if u.persistence.Current().ID != oldID || u.manager != manager {
		t.Fatal("partial marked delete replaced the current session")
	}
	if _, err := store.Load(oldID); err != nil {
		t.Fatal("partial marked delete removed the current snapshot", err)
	}
	if _, err := otherStore.Load(other.ID); err != nil {
		t.Fatal("blocked session snapshot should remain", err)
	}
}
