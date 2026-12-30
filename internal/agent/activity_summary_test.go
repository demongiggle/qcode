package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"qcode/internal/llm"
)

func TestToolActivityNewAndEnrichedLabels(t *testing.T) {
	tests := []struct {
		name         string
		call         llm.ToolCall
		displayName  string
		wantStart    string
		wantCompact  string
		wantComplete string
	}{
		{
			name:         "propose_plan",
			call:         activityCall("propose_plan", `{"title":"Fix cache","steps":["a","b"],"validation":["go test"]}`),
			wantStart:    `Drafting plan "Fix cache"`,
			wantComplete: `Proposed plan "Fix cache"`,
		},
		{
			name:         "propose_skill",
			call:         activityCall("propose_skill", `{"name":"pdf-notes","location":".qcode/skills","content":"secret"}`),
			wantStart:    "Drafting skill pdf-notes",
			wantComplete: "Saved skill draft pdf-notes → .qcode/skills",
		},
		{
			name:         "todo_update with status",
			call:         activityCall("todo_update", `{"id":"t1","status":"doing"}`),
			wantStart:    "Updating todo t1",
			wantComplete: "Updated todo t1 → doing",
		},
		{
			name:         "list default dot and include",
			call:         activityCall("list", `{"include":"*.go","recursive":true}`),
			wantStart:    "Listing . *.go recursively",
			wantComplete: "Listed . *.go recursively",
		},
		{
			name:         "search with path and include",
			call:         activityCall("search", `{"path":"internal","include":"*.go","pattern":"TODO"}`),
			wantStart:    `Searching internal "*.go" for "TODO"`,
			wantComplete: `Searched internal "*.go" for "TODO"`,
		},
		{
			name:         "shell sets compact start and completed",
			call:         activityCall("shell", `{"command":"go test ./internal/agent -v"}`),
			wantStart:    "Running shell command: go test ./internal/agent -v",
			wantCompact:  "Shell · go test",
			wantComplete: "Ran shell command: go test ./internal/agent -v",
		},
		{
			name:         "create_agent includes model and thinking",
			call:         activityCall("create_agent", `{"provider":"openai","model":"gpt-5-mini","thinking_level":"low","task":"secret"}`),
			wantStart:    "Creating agent (openai/gpt-5-mini, low)",
			wantComplete: "Created agent (openai/gpt-5-mini, low)",
		},
		{
			name:         "consult_agents lists distinct ids",
			call:         activityCall("consult_agents", `{"requests":[{"agent_id":"agent-2","prompt":"secret"},{"agent_id":"agent-3","prompt":"secret2"}]}`),
			wantStart:    "Consulting agent-2, agent-3",
			wantComplete: "Consulted agent-2, agent-3",
		},
		{
			name:         "search_agent_work includes scope and query",
			call:         activityCall("search_agent_work", `{"agent_id":"agent-2","query":"cache miss"}`),
			wantStart:    `Searching agent-2 work for "cache miss"`,
			wantComplete: `Searched agent-2 work for "cache miss"`,
		},
		{
			name:         "list_allow_agent_models with role",
			call:         activityCall("list_allow_agent_models", `{"role":"cheap"}`),
			wantStart:    "Listing agent models (cheap)",
			wantComplete: "Listed agent models (cheap)",
		},
		{
			name:         "mcp uses display name instead of hash",
			call:         activityCall("mcp_3a9f8c1d7e2b4a0f6c5d8e9a1b2c3d4e", `{"secret":"value"}`),
			displayName:  "github/get_issue",
			wantStart:    "Calling mcp:github/get_issue",
			wantComplete: "Called mcp:github/get_issue",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := toolActivityWithDisplayName(tc.call, false, tc.displayName)
			if got.Start != tc.wantStart {
				t.Errorf("Start = %q, want %q", got.Start, tc.wantStart)
			}
			if got.Completed != tc.wantComplete {
				t.Errorf("Completed = %q, want %q", got.Completed, tc.wantComplete)
			}
			if tc.wantCompact != "" && (got.CompactStart != tc.wantCompact || got.CompactCompleted != tc.wantCompact) {
				t.Errorf("Compact = (%q, %q), want %q", got.CompactStart, got.CompactCompleted, tc.wantCompact)
			}
			if strings.Contains(got.Start+got.Completed, "secret") {
				t.Errorf("activity leaked secret content: %+v", got)
			}
		})
	}
}

func TestCompleteToolActivitySummaries(t *testing.T) {
	tests := []struct {
		name        string
		call        llm.ToolCall
		displayName string
		result      llm.ToolResult
		err         error
		duration    time.Duration
		parallel    bool
		want        string
	}{
		{
			name:   "read adjusts range and appends line count and anchors",
			call:   activityCall("read", `{"path":"a.go","offset":1,"limit":200,"anchors":true}`),
			result: llm.ToolResult{Output: "1:a\n2:b\n3:c\n"},
			want:   "Read a.go:1-3 · 3 lines [anchors]",
		},
		{
			name:   "write created",
			call:   activityCall("write", `{"path":"new.go","content":"secret"}`),
			result: llm.ToolResult{Diff: "--- /dev/null\n+++ b/new.go\n@@ -0,0 +1,2 @@\n+a\n+b\n"},
			want:   "Created new.go (+2)",
		},
		{
			name:   "write overwrote",
			call:   activityCall("write", `{"path":"old.go","content":"secret"}`),
			result: llm.ToolResult{Diff: "--- a/old.go\n+++ b/old.go\n@@ -1,2 +1,2 @@\n-old\n+new\n+more\n"},
			want:   "Overwrote old.go (+2 -1)",
		},
		{
			name:     "write parallel keeps Write prefix",
			call:     activityCall("write", `{"path":"new.go","content":"secret"}`),
			result:   llm.ToolResult{Diff: "--- /dev/null\n+++ b/new.go\n@@ -0,0 +1,2 @@\n+a\n+b\n"},
			parallel: true,
			want:     "Write new.go (+2)",
		},
		{
			name:   "edit with diff stats and additional edits",
			call:   activityCall("edit", `{"path":"a.go","old_text":"x","new_text":"y","additional_edits":[{"old_text":"m","new_text":"n"}]}`),
			result: llm.ToolResult{Diff: "--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-x\n+y\n+z\n"},
			want:   "Edited a.go (+2 -1) · 2 edits",
		},
		{
			name:   "list paged entries",
			call:   activityCall("list", `{"path":"src"}`),
			result: llm.ToolResult{Output: "a.go\nb.go\n[more files: repeat with offset=2]"},
			want:   "Listed src · 2 entries+",
		},
		{
			name:   "search zero matches",
			call:   activityCall("search", `{"path":"src","pattern":"NOPE"}`),
			result: llm.ToolResult{Output: "no matches"},
			want:   `Searched src for "NOPE" · 0 matches`,
		},
		{
			name:   "search context lines counts hits only",
			call:   activityCall("search", `{"path":"src","pattern":"foo","context_lines":1}`),
			result: llm.ToolResult{Output: "a.go:1:  before\na.go:2:> foo\na.go:3:  after\n--\nb.go:9:> foo\n[incomplete search: 1 files skipped]"},
			want:   `Searched src for "foo" · 2 matches (!)`,
		},
		{
			name:   "view_image media and size",
			call:   activityCall("view_image", `{"path":"pic.png"}`),
			result: llm.ToolResult{Images: []llm.Image{{MediaType: "image/png", Data: make([]byte, 2048)}}},
			want:   "Viewed pic.png · png, 2 KB",
		},
		{
			name:     "shell duration and changed files",
			call:     activityCall("shell", `{"command":"go test ./..."}`),
			result:   llm.ToolResult{ChangedFiles: []string{"a.go", "b.go"}},
			duration: 3400 * time.Millisecond,
			want:     "Shell · go test · 3.4s · 2 files",
		},
		{
			name:     "web_search result count and duration",
			call:     activityCall("web_search", `{"query":"go 1.24"}`),
			result:   llm.ToolResult{Output: "[Untrusted web search results; backend: duckduckgo]\n\n1. One\nhttps://a\ns\n\n2. Two\nhttps://b\ns\n"},
			duration: 1500 * time.Millisecond,
			want:     `Searched web for "go 1.24" · 2 results · 1.5s`,
		},
		{
			name:     "web_fetch host-only with content type and size",
			call:     activityCall("web_fetch", `{"url":"https://example.test/secret?token=abc"}`),
			result:   llm.ToolResult{Output: "Source: https://example.test/secret?token=abc\nContent-Type: text/html; charset=utf-8\n[Untrusted web content]\n\n" + strings.Repeat("x", 4096)},
			duration: 1200 * time.Millisecond,
			want:     "Fetched example.test · html, 4 KB · 1.2s",
		},
		{
			name: "propose_plan step and open question counts",
			call: activityCall("propose_plan", `{"title":"Plan A","steps":["1","2","3"],"open_questions":["q1"]}`),
			want: `Proposed plan "Plan A" · 3 steps, 1 open`,
		},
		{
			name:   "skill already loaded",
			call:   activityCall("skill", `{"name":"review"}`),
			result: llm.ToolResult{Output: `Note: skill "review" is already in this conversation with identical content.`},
			want:   "Skill review (already loaded)",
		},
		{
			name:   "add_working_directory already registered",
			call:   activityCall("add_working_directory", `{"path":"../shared"}`),
			result: llm.ToolResult{Output: "Working directory already registered."},
			want:   "Already registered ../shared",
		},
		{
			name:   "create_agent parses id model and tasked",
			call:   activityCall("create_agent", `{"model":"gpt-5-mini","thinking_level":"high","task":"secret task"}`),
			result: llm.ToolResult{Output: `created agent agent-2 using model "openai/gpt-5-mini" with thinking_level "high" and accepted task asynchronously; request_id=r1; queue_position=1`},
			want:   "Created agent-2 (gpt-5-mini, high) · tasked",
		},
		{
			name:   "delegate_task queue position",
			call:   activityCall("delegate_task", `{"agent_id":"agent-2","prompt":"secret"}`),
			result: llm.ToolResult{Output: "task accepted by agent-2; request_id=r1; queue_position=2"},
			want:   "Delegated to agent-2 (q#2)",
		},
		{
			name:     "consult_agents ok and failed breakdown",
			call:     activityCall("consult_agents", `{"requests":[{"agent_id":"agent-2","prompt":"a"},{"agent_id":"agent-3","prompt":"b"}]}`),
			result:   llm.ToolResult{Output: `[{"agent_id":"agent-2","status":"completed"},{"agent_id":"agent-3","status":"failed"}]`},
			duration: 12 * time.Second,
			want:     "Consulted 2 agents (1 ok, 1 failed) · 12s",
		},
		{
			name:   "search_agent_work uses total hits",
			call:   activityCall("search_agent_work", `{"query":"cache"}`),
			result: llm.ToolResult{Output: `{"matches":[{"request_id":"r1"}],"total":7,"next_offset":1}`},
			want:   `Searched work for "cache" · 7 hits`,
		},
		{
			name:   "list_agents counts running",
			call:   activityCall("list_agents", `{}`),
			result: llm.ToolResult{Output: `[{"status":"running"},{"status":"idle"},{"status":"waiting-for-approval"}]`},
			want:   "Listed 3 agents (2 running)",
		},
		{
			name:   "list_allow_agent_models counts entries",
			call:   activityCall("list_allow_agent_models", `{"role":"cheap"}`),
			result: llm.ToolResult{Output: `[{},{},{}]`},
			want:   "Listed 3 agent models (cheap)",
		},
		{
			name:   "close_agent pending vs closed",
			call:   activityCall("close_agent", `{"agent_id":"agent-2"}`),
			result: llm.ToolResult{Output: "agent agent-2 closure accepted; cancellation pending"},
			want:   "Closing agent-2 (pending)",
		},
		{
			name:   "close_agent completed",
			call:   activityCall("close_agent", `{"agent_id":"agent-2"}`),
			result: llm.ToolResult{Output: "agent agent-2 closed"},
			want:   "Closed agent-2",
		},
		{
			name:        "mcp lines",
			call:        activityCall("mcp_3a9f8c1d7e2b4a0f6c5d8e9a1b2c3d4e", `{}`),
			displayName: "sqlite/query",
			result:      llm.ToolResult{Output: "row1\nrow2\nrow3\n"},
			want:        "Called mcp:sqlite/query · 3 lines",
		},
		{
			name:   "error returns empty so error row owns rendering",
			call:   activityCall("read", `{"path":"missing.go"}`),
			err:    errors.New("no such file"),
			result: llm.ToolResult{},
			want:   "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			base := toolActivityWithDisplayName(tc.call, tc.parallel, tc.displayName)
			got := completeToolActivity(base, tc.call, tc.result, tc.err, tc.duration)
			if got != tc.want {
				t.Fatalf("completeToolActivity() = %q, want %q", got, tc.want)
			}
			if tc.name == "web_fetch" && (strings.Contains(got, "token") || strings.Contains(got, "secret")) {
				t.Fatalf("web_fetch leaked URL path/query: %q", got)
			}
			if strings.Contains(got, "secret") {
				t.Fatalf("summary leaked secret: %q", got)
			}
		})
	}
}

func TestToolActivityDisplayNameFromMCPSchemaFallback(t *testing.T) {
	a := &Agent{tools: &mcpDescriptionToolset{}}
	if got := a.toolDisplayName("mcp_deadbeef"); got != "github/list_prs" {
		t.Fatalf("toolDisplayName = %q, want github/list_prs", got)
	}
}

type mcpDescriptionToolset struct {
	stubToolset
}

func (*mcpDescriptionToolset) Schemas() []llm.Tool {
	return []llm.Tool{{
		Name:        "mcp_deadbeef",
		Description: "MCP server github, tool list_prs: List pull requests",
	}}
}

type stubToolset struct{}

func (*stubToolset) Schemas() []llm.Tool        { return nil }
func (*stubToolset) EnabledSchemas() []llm.Tool { return nil }
func (*stubToolset) ExecuteDetailed(context.Context, llm.ToolCall) (llm.ToolResult, error) {
	return llm.ToolResult{}, nil
}
