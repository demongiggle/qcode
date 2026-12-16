package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"qcode/internal/llm"
)

func TestPrepareLocalReadPreflightAndRevalidation(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if !securePathSupported(root) {
		t.Skip("requires secure sandbox opens")
	}
	allowed, denied := t.TempDir(), t.TempDir()
	secret := filepath.Join(root, "protected.txt")
	for _, path := range []string{secret, filepath.Join(allowed, "first"), filepath.Join(allowed, "next"), filepath.Join(denied, "last")} {
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	r, err := NewWithOptions(root, Options{Sandbox: true, BubblewrapPath: "unused", ProtectedPaths: []string{secret}})
	if err != nil {
		t.Fatal(err)
	}
	var prompts []string
	r.SetDirectoryApprover(func(_ context.Context, requested, proposed string) (string, bool, error) {
		prompts = append(prompts, filepath.Base(requested))
		return proposed, filepath.Base(requested) != "last", nil
	})
	prepare := func(path string) (func(context.Context) (llm.ToolResult, error), error) {
		data, _ := json.Marshal(map[string]string{"path": path})
		return r.PrepareLocalRead(ctx, r.WorkingDirectory(), llm.ToolCall{Name: "read", Arguments: data})
	}
	first, err := prepare(filepath.Join(allowed, "first"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := prepare(filepath.Join(allowed, "next"))
	if err != nil {
		t.Fatal(err)
	}
	if job, err := prepare(filepath.Join(denied, "last")); err == nil || job != nil {
		t.Fatal("denied read was runnable")
	}
	if job, err := prepare(secret); err == nil || job != nil {
		t.Fatal("protected read was runnable")
	}
	if got := strings.Join(prompts, ","); got != "first,last" {
		t.Fatal("grant order or reuse", got)
	}
	if got, err := first(ctx); err != nil || !strings.Contains(got.Output, "fixture") {
		t.Fatal(got, err)
	}
	r.ResetSession()
	if got, err := second(ctx); err == nil || got.Output != "" || len(prompts) != 2 {
		t.Fatal("worker ran or prompted after grant loss", got, err)
	}
}

func TestPrepareLocalReadRejectsInvalidOrChangedTargets(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()
	r, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range []llm.ToolCall{
		{Name: "write"}, {Name: "mcp_fixture"}, {Name: "unknown"},
		{Name: "read", Arguments: json.RawMessage(`{"path":"file","unknown":1}`)},
		{Name: "search", Arguments: json.RawMessage(`{"pattern":"["}`)},
		{Name: "search", Arguments: json.RawMessage(`{"pattern":"a","offset":-1}`)},
	} {
		if job, err := r.PrepareLocalRead(ctx, r.WorkingDirectory(), call); err == nil || job != nil {
			t.Fatal("runnable", call)
		}
	}
	path := filepath.Join(root, "file")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	call := llm.ToolCall{Name: "read", Arguments: json.RawMessage(`{"path":"file"}`)}
	job, err := r.PrepareLocalRead(ctx, r.WorkingDirectory(), call)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := job(ctx); err == nil || got.Output != "" {
		t.Fatal("replaced file read", got, err)
	}
	job, err = r.PrepareLocalRead(ctx, r.WorkingDirectory(), call)
	if err != nil {
		t.Fatal(err)
	}
	r.DisableTool("read")
	if got, err := job(ctx); err == nil || got.Output != "" {
		t.Fatal("disabled tool ran", got, err)
	}
}
