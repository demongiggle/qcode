package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCatalogManagesSessionsInTheirOwnWorkspace(t *testing.T) {
	dir := t.TempDir()
	first, err := Open(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	second, err := Open(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a, _ := first.New()
	b, _ := second.New()
	b.ID = a.ID // Identity is scoped to the workspace directory.
	a.Recency = time.Now()
	b.Recency = a.Recency.Add(-time.Hour)
	if err := first.Save(a); err != nil {
		t.Fatal(err)
	}
	if err := second.Save(b); err != nil {
		t.Fatal(err)
	}
	// Catalog management must still find this workspace after it is removed.
	if err := os.Remove(second.workspace); err != nil {
		t.Fatal(err)
	}
	c := NewCatalog(dir, nil, nil)
	entries, err := c.List()
	if err != nil || len(entries) != 2 || entries[0].Workspace != a.Workspace || entries[1].Workspace != b.Workspace {
		t.Fatalf("initial catalog = %+v, %v", entries, err)
	}
	if err := c.Rename(entries[1], "Archived workspace"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetPinned(entries[1], true); err != nil {
		t.Fatal(err)
	}
	entries, err = c.List()
	if err != nil || len(entries) != 2 || entries[0].Workspace != b.Workspace || !entries[0].Pinned ||
		entries[0].Name != "Archived workspace" || entries[1].Pinned || entries[1].Name != "" {
		t.Fatalf("edited catalog = %+v, %v", entries, err)
	}
	if err := c.Delete(entries[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Load(a.ID); err != nil {
		t.Fatal("deleted the other workspace's matching ID", err)
	}
	if _, err := second.Load(b.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("selected session remains: %v", err)
	}
	if metadata, err := second.LoadMetadata(b.ID); err != nil || metadata != (Metadata{}) {
		t.Fatalf("selected metadata remains: %+v, %v", metadata, err)
	}

	if err := os.WriteFile(filepath.Join(second.dir, b.ID+".json"), []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	entries, err = c.List()
	if err != nil || len(entries) != 2 || entries[0].Problem == "" && entries[1].Problem == "" {
		t.Fatalf("catalog with corrupt snapshot = %+v, %v", entries, err)
	}
	unrelated := filepath.Join(dir, "unrelated")
	if err := os.Mkdir(unrelated, 0700); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteAll(); err != nil {
		t.Fatal(err)
	}
	if entries, err = c.List(); err != nil || len(entries) != 0 {
		t.Fatalf("after delete all = %+v, %v", entries, err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatal("removed unrelated directory", err)
	}
}

func TestCatalogDeleteAllExceptKeepsExcludedAndValidates(t *testing.T) {
	dir := t.TempDir()
	first, err := Open(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	second, err := Open(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	keep, _ := first.New()
	otherFirst, _ := first.New()
	otherSecond, _ := second.New()
	if err := first.Save(keep); err != nil {
		t.Fatal(err)
	}
	if err := first.Save(otherFirst); err != nil {
		t.Fatal(err)
	}
	if err := second.Save(otherSecond); err != nil {
		t.Fatal(err)
	}
	if err := first.Rename(keep.ID, "keep me"); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(first.dir, "metadata", "33333333333333333333333333333333.name.json")
	if err := os.MkdirAll(filepath.Dir(orphan), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orphan, []byte("orphan"), 0600); err != nil {
		t.Fatal(err)
	}
	c := NewCatalog(dir, nil, nil)
	entries, err := c.List()
	if err != nil || len(entries) != 3 {
		t.Fatalf("catalog = %+v, %v", entries, err)
	}
	var keepEntry Entry
	for _, entry := range entries {
		if entry.ID == keep.ID {
			keepEntry = entry
		}
	}
	bad := keepEntry
	bad.ID = "not-a-session-id"
	if err := c.DeleteAllExcept(bad); err == nil {
		t.Fatal("accepted invalid excluded entry")
	}
	if _, err := second.Load(otherSecond.ID); err != nil {
		t.Fatal("invalid exclusion deleted a session", err)
	}
	if err := c.DeleteAllExcept(keepEntry); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Load(keep.ID); err != nil {
		t.Fatal("excluded session was deleted", err)
	}
	if metadata, err := first.LoadMetadata(keep.ID); err != nil || metadata.Name != "keep me" {
		t.Fatalf("excluded metadata = %+v, %v", metadata, err)
	}
	if _, err := first.Load(otherFirst.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("same-workspace session remains: %v", err)
	}
	if _, err := second.Load(otherSecond.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("other-workspace session remains: %v", err)
	}
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("orphan metadata remains: %v", err)
	}
	if entries, err := c.List(); err != nil || len(entries) != 1 || entries[0].ID != keep.ID {
		t.Fatalf("catalog after DeleteAllExcept = %+v, %v", entries, err)
	}
}

func TestWorkspacePickerIndexesRegistrationsAcrossTabs(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	catalog := NewCatalog(dir, nil, nil)
	api, docs, temporary := t.TempDir(), t.TempDir(), t.TempDir()
	snap, _ := store.New()
	tab := func(paths ...string) SavedAgent {
		state, _ := json.Marshal(map[string]any{"Tools": map[string]any{
			"directories": paths, "cwd": temporary, "Grants": []string{temporary},
		}})
		return SavedAgent{State: state}
	}
	save := func(tabs ...SavedAgent) {
		t.Helper()
		snap.Agents = tabs
		if _, err := snap.updateMetadata(Checkpoint{Agents: tabs}); err != nil {
			t.Fatal(err)
		}
		if err := store.Save(snap); err != nil {
			t.Fatal(err)
		}
	}
	check := func(workspace string, want int) {
		t.Helper()
		entries, err := catalog.ListForWorkspace(workspace, "")
		if err != nil || len(entries) != want {
			t.Fatalf("workspace %q: %v, %v", workspace, entries, err)
		}
		if want > 0 && (entries[0].ID != snap.ID || entries[0].Workspace != snap.Workspace) {
			t.Fatal("lost snapshot identity", entries[0])
		}
	}
	save(tab(snap.Workspace, api), tab(api, docs))
	check(snap.Workspace, 1)
	check(api, 1)
	check(docs, 1)
	check(temporary, 0)
	save(tab(snap.Workspace), tab(api, docs))
	check(api, 1)
	save(tab(snap.Workspace))
	check(api, 0)
	check(docs, 0)
	check(snap.Workspace, 1)
}
