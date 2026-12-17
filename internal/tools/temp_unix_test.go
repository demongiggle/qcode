//go:build unix

package tools

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func tempNotesPath(t *testing.T) string {
	t.Helper()
	f, err := os.CreateTemp("/tmp", "qcode-*-notes.md")
	if err != nil {
		t.Fatal(err)
	}
	name := f.Name()
	f.Close()
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(name) })
	return name
}

func TestTemporaryReleaseNotes(t *testing.T) {
	r, _ := editRegistry(t)
	path := tempNotesPath(t)
	if _, err := call(t, r, "write", map[string]string{"path": path, "content": "draft"}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatal(err, st)
	}
	if _, err := call(t, r, "write", map[string]string{"path": path, "content": "release notes"}); err != nil {
		t.Fatal(err)
	}
	res, err := editDetailed(t, r, map[string]any{"path": path, "old_text": "release", "new_text": "RC"})
	if err != nil || res.Diff == "" || len(res.ChangedFiles) != 1 {
		t.Fatal(err, res)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "RC notes" {
		t.Fatal(err, string(b))
	}
}

func TestTemporaryTargetsRejected(t *testing.T) {
	r, root := editRegistry(t)
	victim := tempNotesPath(t)
	if err := os.WriteFile(victim, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	sym, hard, pipe := tempNotesPath(t), tempNotesPath(t), tempNotesPath(t)
	if err := os.Symlink(victim, sym); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(victim, hard); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(pipe, 0600); err != nil {
		t.Fatal(err)
	}
	clean := tempNotesPath(t)
	relative, err := filepath.Rel(root, clean)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{sym, hard, pipe, relative, "/tmp/sub/../" + filepath.Base(clean), filepath.Join(t.TempDir(), "nested")} {
		if _, err := call(t, r, "write", map[string]string{"path": path, "content": "oops"}); err == nil {
			t.Fatal(path)
		}
		if _, err := call(t, r, "edit", map[string]string{"path": path, "old_text": "original", "new_text": "oops"}); err == nil {
			t.Fatal(path)
		}
	}
	if b, err := os.ReadFile(victim); err != nil || string(b) != "original" {
		t.Fatal(err, string(b))
	}
	if _, err := os.Stat(clean); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	r.sandbox = &sandboxState{}
	if _, err := call(t, r, "write", map[string]string{"path": clean, "content": "oops"}); err == nil {
		t.Fatal("sandbox bypass")
	}
}
