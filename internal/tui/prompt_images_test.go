package tui

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"qcode/internal/lineedit"
)

func TestComposerImageDrafts(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "test file.png")
	if err := os.WriteFile(path, []byte("\x89PNG\r\n\x1a\n"), 0600); err != nil {
		t.Fatal(err)
	}
	host := &fakeInputHost{activeAgent: "main", workdir: root}
	term := lineedit.NewTerminal(readWriter{Reader: strings.NewReader("x\x7f\x7f\r\x15\r\r"), Writer: io.Discard}, inputPrompt)
	ctrl := NewInputController(nil, nil, term, host)
	ctrl.InstallHooks()
	ctrl.attachImage(host, filepath.Base(path))
	ctrl.attachImage(host, path)
	host.activeAgent = "other"
	ctrl.attachImage(host, path)
	host.activeAgent = "main"
	line, _, err := ctrl.ReadComposerLine()
	if err != nil || line != "" || len(ctrl.draftImages("main")) != 1 || len(ctrl.draftImages("other")) != 1 {
		t.Fatal("Backspace did not remove only the final image in the active draft")
	}
	if _, skip, err := ctrl.ReadComposerLine(); err != nil || !skip {
		t.Fatal("synthetic line interrupt would send attachments")
	}
	if _, skip, err := ctrl.ReadComposerLine(); err != nil || skip {
		t.Fatal("explicit image-only submission was skipped")
	}
	manager := &steeringUIController{submitErr: errors.New("busy")}
	u := New(nil, nil, nil, "test", "test", root)
	u.manager, u.activeAgent = manager, "main"
	u.handleSubmittedLine(context.Background(), "/paste test file.png")
	u.handleSubmittedLine(context.Background(), "\""+path+"\"")
	if len(u.inputController.draftImages("main")) != 2 {
		t.Fatal("path did not stage images")
	}
	if err := u.runActiveTask(context.Background(), ""); err == nil {
		t.Fatal("expected failed submission")
	}
	manager.submitErr = nil
	u.handleSubmittedLine(context.Background(), "")
	if len(manager.submissions[1].Images) != 2 || len(u.inputController.draftImages("main")) != 0 {
		t.Fatal("attachments lost on retry or retained after submission")
	}
}

func TestClipboardImageShortcut(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux clipboard helper")
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("WAYLAND_DISPLAY", "test")
	if err := os.WriteFile(filepath.Join(bin, "wl-paste"), []byte("#!/bin/sh\nprintf '\\211PNG\\r\\n\\032\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	u, frame := layoutFixture(t)
	ctrl := u.inputCtrl()
	ctrl.terminal = lineedit.NewTerminal(readWriter{Reader: strings.NewReader("check\x16\r"), Writer: io.Discard}, inputPrompt)
	ctrl.InstallHooks()
	line, skip, err := ctrl.ReadComposerLine()
	if err != nil || skip || line != "check" {
		t.Fatalf("clipboard shortcut changed prompt: %q, %v", line, err)
	}
	if got := ctrl.draftImages("main"); len(got) != 1 || got[0].MediaType != "image/png" {
		t.Fatal("clipboard image missing")
	}
	u.termView().RenderInput(inputPrompt, line, len(line))
	if !strings.Contains(frame(), "[Image #1] check") {
		t.Fatalf("missing image label: %s", frame())
	}
}
