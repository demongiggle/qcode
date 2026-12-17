package agent

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"

	"qcode/internal/llm"
	"qcode/internal/tools"
)

func TestFailedShellTailMessage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	r, err := tools.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	call := llm.ToolCall{ID: "failed", Name: "shell", Arguments: json.RawMessage(`{"command":"printf '%09000d' 1; echo FINAL_ERROR >&2; exit 7","output_mode":"tail","max_output_bytes":1024}`)}
	result, err := r.ExecuteDetailed(context.Background(), call)
	msg := toolResultMessage(call, toolResultText(result, err))
	if err == nil || !msg.Untrusted || !strings.Contains(msg.Content, "FINAL_ERROR") || !strings.Contains(msg.Content, "exit status 7") {
		t.Fatal(msg.Content, err)
	}
}
