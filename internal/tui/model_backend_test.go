package tui

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func (r *configurableModelRunner) ModelRoute(model string) string {
	if model == "muse-spark-1.3-contributor" {
		return "responses"
	}
	return "messages"
}

func TestSetModelCommandWarnsOnBackendChange(t *testing.T) {
	var output bytes.Buffer
	runner := &configurableModelRunner{
		models: []string{"minimax-m3", "muse-spark-1.3-contributor"},
	}
	u := &UI{
		runner:          runner,
		inputController: InputController{input: newInterruptReader(strings.NewReader(""))},
		provider:        "opencode-go",
		model:           "minimax-m3",
		view:            TerminalView{display: newHistoryWriter(&output)},
	}
	u.setModelCommand(context.Background(), []string{"/model", "muse-spark-1.3-contributor"})
	if !strings.Contains(output.String(), "History kept. This model uses a different backend") {
		t.Fatalf("cross-backend switch did not warn: %q", output.String())
	}
	output.Reset()
	u.setModelCommand(context.Background(), []string{"/model", "minimax-m3"})
	// Switching back is also cross-backend, so it warns again.
	if !strings.Contains(output.String(), "History kept.") {
		t.Fatalf("switch back did not warn: %q", output.String())
	}
}

func TestSetModelCommandQuietOnSameBackend(t *testing.T) {
	var output bytes.Buffer
	runner := &configurableModelRunner{
		models: []string{"minimax-m3", "minimax-m2.7"},
	}
	u := &UI{
		runner:          runner,
		inputController: InputController{input: newInterruptReader(strings.NewReader(""))},
		provider:        "opencode-go",
		model:           "minimax-m3",
		view:            TerminalView{display: newHistoryWriter(&output)},
	}
	u.setModelCommand(context.Background(), []string{"/model", "minimax-m2.7"})
	if strings.Contains(output.String(), "History kept.") {
		t.Fatalf("same-backend switch warned unexpectedly: %q", output.String())
	}
}
