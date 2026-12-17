package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"qcode/internal/llm"
)

func localWriteCall(path string) llm.ToolCall {
	args, _ := json.Marshal(writeArgs{Path: path, Content: "new"})
	return llm.ToolCall{Name: "write", Arguments: args}
}

func TestLocalWriteConflicts(t *testing.T) {
	r, root := editRegistry(t)
	writeFile(t, root, "a", "old")
	for _, pair := range [][2]string{{"a", "./a"}, {"new", "new/child"}, {"new/child", "new"}, {"A", "a"}, {"a", "../outside"}} {
		if _, ok := r.PrepareLocalWrites(root, []llm.ToolCall{localWriteCall(pair[0]), localWriteCall(pair[1])}); ok {
			t.Errorf("accepted %v", pair)
		}
	}
	for _, link := range []struct {
		name, target string
		create       func(string, string) error
	}{
		{"hard", "a", os.Link}, {"soft", "a", os.Symlink}, {"dangling", "missing", os.Symlink}, {"parent", ".", os.Symlink},
	} {
		t.Run(link.name, func(t *testing.T) {
			if err := link.create(filepath.Join(root, link.target), filepath.Join(root, link.name)); err != nil {
				t.Skip(err)
			}
			name := link.name
			if name == "parent" {
				name += "/a"
			}
			if _, ok := r.PrepareLocalWrites(root, []llm.ToolCall{localWriteCall("a"), localWriteCall(name)}); ok {
				t.Fatal("accepted alias")
			}
		})
	}
}

func TestLocalWriteSandbox(t *testing.T) {
	root := t.TempDir()
	r, err := NewWithOptions(root, Options{Sandbox: true, BubblewrapPath: "bwrap", ProtectedPaths: []string{filepath.Join(root, "secret")}})
	if err != nil {
		t.Fatal(err)
	}
	r.approver = func(context.Context, string, string) (string, bool, error) {
		t.Fatal("interactive preflight")
		return "", false, nil
	}
	for _, name := range []string{"secret", "../outside"} {
		if _, ok := r.PrepareLocalWrites(root, []llm.ToolCall{localWriteCall("a"), localWriteCall(name)}); ok {
			t.Fatalf("accepted %s", name)
		}
	}
	jobs, ok := r.PrepareLocalWrites(root, []llm.ToolCall{localWriteCall("a"), localWriteCall("b")})
	if !ok {
		t.Fatal("independent targets rejected")
	}
	writeFile(t, root, "a", "replacement")
	if _, err := jobs[0](context.Background()); err == nil {
		t.Fatal("overwrote replaced target")
	}
	r.DisableTool("write")
	if _, err := jobs[1](context.Background()); err == nil {
		t.Fatal("disabled write ran")
	}
}
