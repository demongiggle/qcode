package agent

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"qcode/internal/llm"
	"qcode/internal/trace"
)

func activityCall(name, arguments string) llm.ToolCall {
	return llm.ToolCall{Name: name, Arguments: json.RawMessage(arguments)}
}

func TestToolActivityUsesAllowlistedSummaries(t *testing.T) {
	tests := []struct {
		name      string
		call      llm.ToolCall
		start     string
		completed string
		category  trace.ActivityCategory
	}{
		{"read", activityCall("read", `{"path":"internal/agent/agent.go"}`), "Reading internal/agent/agent.go", "Read internal/agent/agent.go", trace.ActivityRead},
		{"read range", activityCall("read", `{"path":"internal/agent/agent.go","offset":120,"limit":61}`), "Reading internal/agent/agent.go:120-180", "Read internal/agent/agent.go:120-180", trace.ActivityRead},
		{"read range with decimal string", activityCall("read", `{"path":"internal/agent/agent.go","offset":"120.0","limit":"2.0"}`), "Reading internal/agent/agent.go:120-121", "Read internal/agent/agent.go:120-121", trace.ActivityRead},
		{"write", activityCall("write", `{"path":"README.md","content":"secret"}`), "Writing README.md", "Wrote README.md", trace.ActivityWrite},
		{"web search", activityCall("web_search", `{"query":"Go context compaction"}`), `Searching web for "Go context compaction"`, `Searched web for "Go context compaction"`, trace.ActivityRead},
		{"fetch", activityCall("web_fetch", `{"url":"https://example.test/path?token=secret#fragment"}`), "Fetching example.test", "Fetched example.test", trace.ActivityRead},
		{"create agent", activityCall("create_agent", `{}`), "Creating agent", "Created agent", trace.ActivityAgent},
		{"delegate", activityCall("delegate_task", `{"agent_id":"agent-2","prompt":"secret task"}`), "Starting background task for agent-2", "Background task accepted by agent-2", trace.ActivityAgent},
		{"shell", activityCall("shell", `{"command":"echo secret"}`), "Running shell command: echo secret", "Ran shell command: echo secret", trace.ActivityWrite},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := toolActivity(tc.call, false)
			if got.Start != tc.start || got.Completed != tc.completed || got.Category != tc.category {
				t.Fatalf("activity = %+v", got)
			}
		})
	}
}

func TestToolActivitySanitizesAndBoundsTargets(t *testing.T) {
	got := toolActivity(activityCall("read", `{"path":"first\nsecond"}`), false)
	if strings.ContainsAny(got.Start, "\r\n") || !strings.Contains(got.Start, "first?second") {
		t.Fatalf("sanitized activity = %q", got.Start)
	}
	long := strings.Repeat("x", maxActivityTargetRunes+1)
	got = toolActivity(activityCall("read", `{"path":"`+long+`"}`), false)
	if !strings.HasSuffix(got.Start, "...") || len([]rune(got.Start)) > len([]rune("Reading "))+maxActivityTargetRunes+3 {
		t.Fatalf("bounded activity = %q", got.Start)
	}
	long = strings.Repeat("x", maxActivityTargetRunes)
	got = toolActivity(activityCall("read", `{"path":"`+long+`","offset":120,"limit":2}`), false)
	if !strings.HasSuffix(got.Start, ":120-121") {
		t.Fatalf("read range was hidden by path truncation: %q", got.Start)
	}
}

func TestToolActivityShellCommandIsSingleLineAndFull(t *testing.T) {
	command := "printf 'first\nsecond' " + strings.Repeat("x", 200)
	got := toolActivity(activityCall("shell", `{"command":`+strconv.Quote(command)+`}`), false)
	if strings.ContainsAny(got.Start, "\r\n") || !strings.Contains(got.Start, "first?second") {
		t.Fatalf("shell activity = %q", got.Start)
	}
	if strings.ContainsRune(got.Start, '…') {
		t.Fatalf("shell activity was shortened: %q", got.Start)
	}
	if !strings.HasSuffix(got.Start, strings.Repeat("x", 200)) {
		t.Fatalf("shell activity did not keep the full command: %q", got.Start)
	}
	if !strings.HasSuffix(got.Completed, strings.Repeat("x", 200)) {
		t.Fatalf("shell completed did not keep the full command: %q", got.Completed)
	}
}

func TestToolActivityParallelSubActionsOmitParallelPrefix(t *testing.T) {
	tests := []struct {
		name string
		call llm.ToolCall
		want string
	}{
		{"read", activityCall("read", `{"path":"a.go"}`), "Read a.go"},
		{"list", activityCall("list", `{"path":"src"}`), "List src"},
		{"list recursive", activityCall("list", `{"path":"src","recursive":true}`), "List src recursively"},
		{"search", activityCall("search", `{"pattern":"needle"}`), `Search workspace for "needle"`},
		{"search empty", activityCall("search", `{}`), "Search workspace"},
		{"view image", activityCall("view_image", `{"path":"pic.png"}`), "View Image pic.png"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := toolActivity(tc.call, true)
			if !got.SubAction || got.Start != tc.want || got.Completed != tc.want || got.Category != trace.ActivityRead {
				t.Fatalf("parallel activity = %+v, want SubAction=true label=%q", got, tc.want)
			}
		})
	}
}
