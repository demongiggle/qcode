package agent

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"qcode/internal/llm"
	"qcode/internal/tools"
	"qcode/internal/trace"
)

// Gate real local jobs so the test can force an out-of-order completion.
type gatedWrites struct {
	*tools.Registry
	entered chan string
	release chan struct{}
	edit    chan struct{}
}

func (g *gatedWrites) PrepareLocalWrites(cwd string, calls []llm.ToolCall) ([]func(context.Context) (llm.ToolResult, error), bool) {
	jobs, ok := g.Registry.PrepareLocalWrites(cwd, calls)
	for i, job := range jobs {
		jobs[i] = func(ctx context.Context) (llm.ToolResult, error) {
			release := g.release
			if calls[i].ID == "b" {
				release = g.edit
			}
			g.entered <- calls[i].ID
			select {
			case <-ctx.Done():
				return llm.ToolResult{}, ctx.Err()
			case <-release:
			}
			return job(ctx)
		}
	}
	return jobs, ok
}

func TestWriteBatch(t *testing.T) {
	for _, stop := range []bool{false, true} {
		name := "ordered"
		if stop {
			name = "cancel"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			reg, err := tools.New(root)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "b"), []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			calls := []llm.ToolCall{
				{ID: "a", Name: "write", Arguments: []byte(`{"path":"a","content":"first"}`)},
				{ID: "b", Name: "edit", Arguments: []byte(`{"path":"b","old_text":"old","new_text":"second"}`)},
				readCall("c", "write", "sub/c"), readCall("d", "write", "sub/d"), readCall("e", "write", "sub/e"), readCall("f", "write", "sub/f"),
			}
			p := &batchProvider{turns: [][]llm.ToolCall{calls}}
			g := &gatedWrites{reg, make(chan string, 6), make(chan struct{}), make(chan struct{})}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			m := NewAgentManager(context.Background(), 2)
			defer m.Shutdown()
			var log bytes.Buffer
			out := &diffLifecycleWriter{}
			a := New(p, "test", m.WrapToolset("main", g, true), trace.New(&log, false), out, 4)
			m.SetFactory(func(string, string, string, bool) (*Agent, error) { return a, nil })
			if _, err := m.CreateMain("test"); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- a.Run(ctx, "change files") }()
			for range 4 {
				if id := nextBatchID(t, g.entered); id == "e" || id == "f" {
					t.Fatal("worker limit exceeded")
				}
			}
			if m.workspace.TryLock() {
				m.workspace.Unlock()
				t.Fatal("manager lock missing")
			}
			close(g.edit)
			if id := nextBatchID(t, g.entered); id != "e" {
				t.Fatalf("next job %s", id)
			}
			if stop {
				cancel()
			} else {
				close(g.release)
			}
			err = <-done
			files := m.List()[0].ChangedFiles
			if stop {
				if !errors.Is(err, context.Canceled) || !slices.Equal(files, []string{"b"}) || len(g.entered) != 0 {
					t.Fatalf("cancel err=%v files=%v extra workers=%d", err, files, len(g.entered))
				}
				// f never started, so e is the last emitted child (cancelled).
				if !strings.Contains(log.String(), "  └─ ✗ Write sub/e") || strings.Contains(log.String(), "Write sub/f") {
					t.Fatalf("cancel trace last-child:\n%s", log.String())
				}
				if _, err := os.Stat(filepath.Join(root, files[0])); err != nil {
					t.Fatal(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(files, []string{"a", "b", "sub/c", "sub/d", "sub/e", "sub/f"}) {
				t.Fatalf("files %v", files)
			}
			messages := p.requests[1].Messages
			for i, msg := range messages[len(messages)-len(calls):] {
				if msg.ToolCallID != calls[i].ID || strings.Contains(msg.Content, "ERROR:") {
					t.Fatalf("slot %d: %+v", i, msg)
				}
			}
			if len(out.diffs) < 2 || !strings.Contains(out.diffs[0], "first") || !strings.Contains(out.diffs[1], "second") {
				t.Fatalf("diffs %v", out.diffs)
			}
			if !strings.Contains(log.String(), "Parallel (6 calls)") || !strings.Contains(log.String(), "  └─ Write sub/f") {
				t.Fatal(log.String())
			}
		})
	}
}

func TestWriteBatchSerialFallback(t *testing.T) {
	root := t.TempDir()
	reg, err := tools.NewWithOptions(root, tools.Options{Sandbox: true, BubblewrapPath: "bwrap"})
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	reg.SetDirectoryApprover(func(_ context.Context, path, _ string) (string, bool, error) {
		asked = append(asked, filepath.Base(path))
		return "", false, nil
	})
	p := &batchProvider{turns: [][]llm.ToolCall{
		{{ID: "one", Name: "write", Arguments: []byte(`{"path":"a","content":"old"}`)},
			{ID: "two", Name: "edit", Arguments: []byte(`{"path":"./a","old_text":"old","new_text":"updated"}`)}},
		{readCall("three", "write", "../outside-one"), readCall("four", "write", "../outside-two")},
	}}
	var log bytes.Buffer
	a := New(p, "test", reg, trace.New(&log, false), &diffLifecycleWriter{}, 4)
	if err := a.Run(context.Background(), "change files"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "a"))
	if err != nil || string(data) != "updated" || strings.Contains(log.String(), "Parallel (") {
		t.Fatalf("data=%s err=%v trace=%s", data, err, log.String())
	}
	if !slices.Equal(asked, []string{"outside-one", "outside-two"}) {
		t.Fatalf("approvals %v", asked)
	}
}
