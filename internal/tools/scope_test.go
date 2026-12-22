package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestSelectedProjects(t *testing.T) {
	root := t.TempDir()
	foo, bar, nested := filepath.Join(root, "Foo"), filepath.Join(root, "Bar"), filepath.Join(root, "Foo", "nested")
	for _, dir := range []string{foo, bar, nested, filepath.Join(root, "Unrelated")} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "item"), []byte("match "+filepath.Base(dir)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	r, err := New(foo)
	if err != nil {
		t.Fatal(err)
	}
	before := r.ToolNames()
	commit, err := r.PrepareDirectoryAddition(t.Context(), []string{bar, nested}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := commit(); err != nil {
		t.Fatal(err)
	}
	invoke := func(tool string, args map[string]any) string {
		t.Helper()
		text, err := call(t, r, tool, args)
		if err != nil {
			t.Fatal(err)
		}
		return filepath.ToSlash(text)
	}
	if !slices.Equal(before, r.ToolNames()) {
		t.Fatal("registration changed the available tools")
	}
	if runtime.GOOS != "windows" {
		if out := invoke("shell", map[string]any{"command": "cat ../Bar/item"}); !strings.Contains(out, "match Bar") {
			t.Fatal(out)
		}
	}
	for _, tool := range []string{"list", "search"} {
		args := map[string]any{"max_results": 2}
		if tool == "list" {
			args["recursive"] = true
		} else {
			args["pattern"] = "match"
		}
		out := invoke(tool, args)
		if !strings.Contains(out, "../Bar/item") || !strings.Contains(out, "offset=2") || strings.Contains(out, "nested/item") {
			t.Fatal(out)
		}
		args["offset"] = 2
		out = invoke(tool, args)
		if !strings.Contains(out, "nested/item") || strings.Count(out, "item") != 1 {
			t.Fatal(out)
		}
		args["path"] = "."
		args["offset"] = 0
		if out := invoke(tool, args); strings.Contains(out, "Bar") || !strings.Contains(out, "nested/item") {
			t.Fatal(out)
		}
	}
	if out := invoke("list", nil); !strings.Contains(out, "../Bar/item") {
		t.Fatal(out)
	}
	invoke("edit", map[string]any{"path": "../Bar/item", "old_text": "match Bar", "new_text": "match Updated"})
	if out := invoke("read", map[string]any{"path": "../Bar/item"}); !strings.Contains(out, "Updated") {
		t.Fatal(out)
	}
	invoke("write", map[string]any{"path": filepath.Join(bar, "item"), "content": "match Bar"})
	if r.WorkingDirectory() != foo {
		t.Fatal("active directory moved")
	}
	if err := r.RemoveWorkingDirectories(2); err != nil {
		t.Fatal(err)
	}
	if out := invoke("search", map[string]any{"pattern": "match"}); strings.Contains(out, "Bar") || strings.Contains(out, "Unrelated") || strings.Count(out, "match") != 2 {
		t.Fatal(out)
	}
	// The list limits default walks. Existing explicit reads still work.
	if out := invoke("read", map[string]any{"path": "../Bar/item"}); !strings.Contains(out, "match Bar") {
		t.Fatal(out)
	}
	if _, err := call(t, r, "write", map[string]any{"path": "../Bar/item", "content": "oops"}); err == nil {
		t.Fatal("write after removal")
	}
}
