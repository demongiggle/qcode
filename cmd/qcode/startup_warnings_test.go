package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"qcode/internal/llm"
	"qcode/internal/redaction"
	"qcode/internal/tui"
)

func TestStartupWarningSink(t *testing.T) {
	t.Run("non-interactive writes straight to fallback", func(t *testing.T) {
		var fallback bytes.Buffer
		sink := newStartupWarningSink(false, &fallback, nil)
		sink.Report("WARNING: one")
		fmt.Fprintln(sink, "WARNING: two")
		got := fallback.String()
		if !strings.Contains(got, "WARNING: one\n") || !strings.Contains(got, "WARNING: two\n") {
			t.Fatalf("fallback = %q", got)
		}
	})

	t.Run("interactive buffers and flushes to fallback on early exit", func(t *testing.T) {
		var fallback bytes.Buffer
		sink := newStartupWarningSink(true, &fallback, nil)
		sink.Report("WARNING: first")
		if _, err := sink.Write([]byte("WARNING: part ")); err != nil {
			t.Fatal(err)
		}
		if _, err := sink.Write([]byte("one\r\nWARNING: part two")); err != nil {
			t.Fatal(err)
		}
		if fallback.Len() != 0 {
			t.Fatalf("interactive sink wrote early to fallback: %q", fallback.String())
		}
		sink.FlushToFallback()
		got := fallback.String()
		for _, want := range []string{"WARNING: first\n", "WARNING: part one\n", "WARNING: part two\n"} {
			if !strings.Contains(got, want) {
				t.Fatalf("flushed fallback missing %q: %q", want, got)
			}
		}
	})

	t.Run("interactive attaches to UI, redacts secrets, and drains unshown warnings on detach", func(t *testing.T) {
		var fallback bytes.Buffer
		secret := "super-secret-startup-token-12345"
		policy, err := redaction.New(redaction.Config{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		activePolicy := policy
		sink := newStartupWarningSink(true, &fallback, func() *redaction.Policy { return activePolicy })
		sink.Report("WARNING: leaked " + secret)

		// Register secret later (just like config.Load / redaction.New in runInteractive).
		updated, err := redaction.New(redaction.Config{}, []string{secret})
		if err != nil {
			t.Fatal(err)
		}
		activePolicy = updated

		in, out, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer in.Close()
		defer out.Close()
		ui := tui.New(in, out, nil, "ollama", "test", t.TempDir())
		ui.SetRedaction(updated)

		sink.AttachUI(ui)
		sink.FlushToFallback()
		if fallback.Len() != 0 {
			t.Fatalf("FlushToFallback should be a no-op after AttachUI, got %q", fallback.String())
		}

		// Runtime warning before UI renders queues on UI.
		fmt.Fprintln(sink, "WARNING: late arrival "+secret)

		// If UI never reached runStartupSequence, DetachUI flushes unshown warnings to fallback.
		sink.DetachUI()
		got := fallback.String()
		if strings.Contains(got, secret) {
			t.Fatalf("redaction failed, secret leaked: %q", got)
		}
		if !strings.Contains(got, "WARNING: leaked "+redaction.Marker) || !strings.Contains(got, "WARNING: late arrival "+redaction.Marker) {
			t.Fatalf("detached fallback missing unshown warnings: %q", got)
		}
	})
}

func TestOneShotStartupWarningsStillPrintToStderr(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux config path fixture")
	}
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".local", "etc", "qcode")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const providerName = "oneshot-warning-test"
	llm.Register(providerName, func(llm.Config) (llm.Provider, error) { return &autoloadProvider{}, nil })
	cfg := "[skills]\nselected = [\"missing-skill\"]\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	mk := func(name string) *os.File {
		f, err := os.CreateTemp(t.TempDir(), name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	in, out, errOut := mk("in"), mk("out"), mk("err")
	if err := run([]string{"--provider", providerName, "--model", "test", "--cwd", root, "prompt", "hi"}, in, out, errOut); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(errOut.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "WARNING: configured skill selection not found, skipping: missing-skill") {
		t.Fatalf("one-shot stderr missing warning: %q", got)
	}
}

func TestWorkspaceLocalSkillSelectionScopedByWorkingDir(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux config path fixture")
	}
	home := t.TempDir()
	projA := t.TempDir()
	projB := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".local", "etc", "qcode")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Create a global skill and a projA-only local skill.
	globalSkillDir := filepath.Join(home, ".qcode", "skills", "global-ok")
	if err := os.MkdirAll(globalSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(globalSkillDir, "SKILL.md"), []byte("# Global skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	localSkillDir := filepath.Join(projA, ".qcode", "skills", "sync-qcode-docs")
	if err := os.MkdirAll(localSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localSkillDir, "SKILL.md"), []byte("# Sync docs\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	const providerName = "workspace-skill-warning-test"
	llm.Register(providerName, func(llm.Config) (llm.Provider, error) { return &autoloadProvider{}, nil })
	cfg := fmt.Sprintf("[skills]\nselected = [\"global-ok\"]\nselected_always = []\n\n[skills.workspaces.%q]\nselected = [\"sync-qcode-docs\"]\nselected_always = []\n", projA)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	runPrompt := func(cwd string) string {
		t.Helper()
		mk := func(name string) *os.File {
			f, err := os.CreateTemp(t.TempDir(), name)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { f.Close() })
			return f
		}
		in, out, errOut := mk("in"), mk("out"), mk("err")
		if err := run([]string{"--provider", providerName, "--model", "test", "--cwd", cwd, "prompt", "hi"}, in, out, errOut); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(errOut.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(got)
	}

	// Project B does not have sync-qcode-docs and must NOT warn about Project A's local skill.
	if stderrB := runPrompt(projB); strings.Contains(stderrB, "sync-qcode-docs") {
		t.Fatalf("project B unexpectedly warned about project A's local skill: %q", stderrB)
	}
	// Project A loads its local skill without warnings.
	if stderrA := runPrompt(projA); strings.Contains(stderrA, "WARNING:") {
		t.Fatalf("project A had unexpected warning: %q", stderrA)
	}
	// Removing sync-qcode-docs from Project A should still warn when running in Project A.
	if err := os.RemoveAll(localSkillDir); err != nil {
		t.Fatal(err)
	}
	if stderrMissing := runPrompt(projA); !strings.Contains(stderrMissing, "WARNING: configured skill selection not found, skipping: sync-qcode-docs") {
		t.Fatalf("project A missing warning after local skill removal: %q", stderrMissing)
	}
}
