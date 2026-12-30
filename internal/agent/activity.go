package agent

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"qcode/internal/llm"
	"qcode/internal/trace"
	"qcode/internal/transcript"
)

const (
	maxActivityTargetRunes = 96
)

// toolActivity turns an allowlisted subset of a tool call into safe terminal
// telemetry. It intentionally never returns arbitrary arguments or tool
// content: activities are output-only and may be visible in scrollback.
func toolActivity(call llm.ToolCall, parallel bool) trace.Activity {
	return toolActivityWithContext(call, parallel, "", activityScope{})
}

func toolActivityWithDisplayName(call llm.ToolCall, parallel bool, displayName string) trace.Activity {
	return toolActivityWithContext(call, parallel, displayName, activityScope{})
}

func toolActivityWithContext(call llm.ToolCall, parallel bool, displayName string, scope activityScope) trace.Activity {
	path := activityArgument(call.Arguments, "path")
	name := activityArgument(call.Arguments, "name")
	agentID := activityArgument(call.Arguments, "agent_id")
	pattern := activityArgument(call.Arguments, "pattern")
	query := activityArgument(call.Arguments, "query")
	address := activityURL(activityArgument(call.Arguments, "url"))
	target := func(value, fallback string) string {
		value = activityTarget(value)
		if value == "" {
			return fallback
		}
		return value
	}

	localTool := func(category trace.ActivityCategory, start, completed, detail string) trace.Activity {
		if parallel {
			name := parallelToolName(call.Name)
			result := activity(call.Name, name+" "+detail, name+" "+detail, category)
			result.SubAction = true
			return result
		}
		return activity(call.Name, start+" "+detail, completed+" "+detail, category)
	}

	switch call.Name {
	case "read":
		readTarget := readActivityTarget(path, call.Arguments)
		return localTool(trace.ActivityRead, "Reading", "Read", target(readTarget, "file"))
	case "write":
		return localTool(trace.ActivityWrite, "Writing", "Wrote", target(path, "file"))
	case "edit":
		return localTool(trace.ActivityWrite, "Editing", "Edited", target(path, "file"))
	case "list":
		detail := target(path, ".")
		if path == "" && len(scope.dirs) >= 2 {
			detail = activityTarget(formatSearchLocation("", scope))
		} else if path != "" && (scope.cwd != "" || len(scope.dirs) > 0) {
			detail = activityTarget(formatSearchLocation(path, scope))
		}
		if include := activityArgument(call.Arguments, "include"); include != "" {
			detail += " " + activityTarget(include)
		}
		var opts struct{ Recursive bool }
		if json.Unmarshal(call.Arguments, &opts) == nil && opts.Recursive {
			detail += " recursively"
		}
		return localTool(trace.ActivityRead, "Listing", "Listed", detail)
	case "search":
		detail := "workspace"
		if scope.cwd != "" || len(scope.dirs) > 0 {
			detail = activityTarget(formatSearchLocation(path, scope))
		} else if path != "" {
			detail = activityTarget(path)
		}
		if include := activityArgument(call.Arguments, "include"); include != "" {
			detail += " " + quoteActivity(activityTarget(include))
		}
		if pattern != "" {
			detail += " for " + quoteActivity(activityTarget(pattern))
		}
		return localTool(trace.ActivityRead, "Searching", "Searched", detail)
	case "web_search":
		if query != "" {
			value := activityTarget(query)
			return activity("web_search", "Searching web for "+quoteActivity(value), "Searched web for "+quoteActivity(value), trace.ActivityRead)
		}
		return activity("web_search", "Searching web", "Searched web", trace.ActivityRead)
	case "web_fetch":
		return activity("web_fetch", "Fetching "+target(address, "web page"), "Fetched "+target(address, "web page"), trace.ActivityRead)
	case "shell":
		source := activityArgument(call.Arguments, "command")
		command := shellActivityCommand(source)
		if command == "" {
			return activity("shell", "Running shell command", "Ran shell command", trace.ActivityWrite)
		}
		summary := transcript.ShellSummary(source)
		result := activity("shell", "Running shell command: "+command, "Ran shell command: "+command, trace.ActivityWrite)
		result.CompactStart = summary
		result.CompactCompleted = summary
		return result
	case "view_image":
		return localTool(trace.ActivityRead, "Viewing", "Viewed", target(path, "image"))
	case "skill":
		return activity("skill", "Loading skill "+target(name, "skill"), "Loaded skill "+target(name, "skill"), trace.ActivityAgent)
	case "ask_questions":
		if count := askQuestionsCount(call.Arguments); count == 1 {
			return activity("ask_questions", "Asking the user (1 question)", "Received 1 user answer", trace.ActivityAgent)
		} else if count > 1 {
			return activity("ask_questions", fmt.Sprintf("Asking the user (%d questions)", count), fmt.Sprintf("Received %d user answers", count), trace.ActivityAgent)
		}
		return activity("ask_questions", "Asking the user", "Received user answers", trace.ActivityAgent)
	case "propose_plan":
		title := activityTarget(activityArgument(call.Arguments, "title"))
		if title != "" {
			quoted := quoteActivity(title)
			return activity("propose_plan", "Drafting plan "+quoted, "Proposed plan "+quoted, trace.ActivityAgent)
		}
		return activity("propose_plan", "Drafting plan", "Proposed plan", trace.ActivityAgent)
	case "propose_skill":
		skillName := activityTarget(name)
		location := activityTarget(activityArgument(call.Arguments, "location"))
		start := "Preparing skill draft"
		completed := "Saved skill draft for review"
		if skillName != "" {
			start = "Drafting skill " + skillName
			completed = "Saved skill draft " + skillName
			if location != "" {
				completed += " → " + location
			}
		} else if location != "" {
			completed = "Saved skill draft → " + location
		}
		return activity("propose_skill", start, completed, trace.ActivityAgent)
	case "todo_add":
		return activity("todo_add", "Adding todo "+target(activityArgument(call.Arguments, "title"), "item"), "Added todo "+target(activityArgument(call.Arguments, "title"), "item"), trace.ActivityAgent)
	case "todo_update":
		id := target(activityArgument(call.Arguments, "id"), "item")
		status := activityTarget(activityArgument(call.Arguments, "status"))
		completed := "Updated todo " + id
		if status != "" {
			completed += " → " + status
		}
		return activity("todo_update", "Updating todo "+id, completed, trace.ActivityAgent)
	case "todo_done":
		return activity("todo_done", "Completing todo "+target(activityArgument(call.Arguments, "id"), "item"), "Completed todo "+target(activityArgument(call.Arguments, "id"), "item"), trace.ActivityAgent)
	case "request_directory_access":
		dir := target(path, "directory")
		return activity("request_directory_access", "Requesting access to "+dir, "Granted access to "+dir, trace.ActivityWrite)
	case "change_directory":
		return activity("change_directory", "Switching directory to "+target(path, "directory"), "Switched directory to "+target(path, "directory"), trace.ActivityAgent)
	case "add_working_directory":
		dir := target(path, "directory")
		return activity(call.Name, "Registering dir "+dir, "Added working dir "+dir, trace.ActivityAgent)
	case "list_agents":
		return activity("list_agents", "Listing agents", "Listed agents", trace.ActivityAgent)
	case "list_allow_agent_models":
		role := activityTarget(activityArgument(call.Arguments, "role"))
		if role != "" {
			suffix := " (" + role + ")"
			return activity(call.Name, "Listing agent models"+suffix, "Listed agent models"+suffix, trace.ActivityAgent)
		}
		return activity(call.Name, "Listing agent models", "Listed agent models", trace.ActivityAgent)
	case "search_agent_work":
		scope := "work"
		if agentID != "" {
			scope = activityTarget(agentID) + " work"
		}
		if query != "" {
			detail := scope + " for " + quoteActivity(activityTarget(query))
			return activity("search_agent_work", "Searching "+detail, "Searched "+detail, trace.ActivityAgent)
		}
		return activity("search_agent_work", "Searching agent work history", "Searched agent work history", trace.ActivityAgent)
	case "consult_agents":
		ids := consultAgentIDs(call.Arguments)
		if len(ids) > 0 {
			label := formatCompactList(ids, 4)
			return activity("consult_agents", "Consulting "+label, "Consulted "+label, trace.ActivityAgent)
		}
		return activity("consult_agents", "Waiting for agent consultations", "Collected agent consultation outcomes", trace.ActivityAgent)
	case "create_agent":
		if meta := createAgentMeta(call.Arguments); meta != "" {
			return activity("create_agent", "Creating agent "+meta, "Created agent "+meta, trace.ActivityAgent)
		}
		return activity("create_agent", "Creating agent", "Created agent", trace.ActivityAgent)
	case "delegate_task":
		id := target(agentID, "agent")
		return activity("delegate_task", "Delegating to "+id, "Delegated to "+id, trace.ActivityAgent)
	case "close_agent":
		id := target(agentID, "agent")
		return activity("close_agent", "Closing "+id, "Closed "+id, trace.ActivityAgent)
	default:
		if displayName != "" {
			safe := activityTarget(displayName)
			if strings.HasPrefix(call.Name, "mcp_") {
				safe = "mcp:" + safe
			}
			return activity(call.Name, "Calling "+safe, "Called "+safe, trace.ActivityOther)
		}
		return activity(call.Name, "Using "+activityTarget(call.Name), "Used "+activityTarget(call.Name), trace.ActivityOther)
	}
}

// readActivityTarget adds the requested one-based line window when the call
// explicitly selects one. This makes separate reads of the same file
// distinguishable without exposing file content.
func readActivityTarget(path string, arguments json.RawMessage) string {
	offset, hasOffset := activityInteger(arguments, "offset")
	line, hasLine := activityInteger(arguments, "line")
	limit, hasLimit := activityInteger(arguments, "limit")
	if !hasOffset && !hasLine && !hasLimit {
		return path
	}
	if offset < 1 {
		offset = line
	}
	if offset < 1 {
		offset = 1
	}
	if limit <= 0 {
		limit = 200
	}
	if limit > 2000 {
		limit = 2000
	}
	end := offset + limit - 1
	if end < offset { // Prevent an overflow from producing a misleading range.
		end = int(^uint(0) >> 1)
	}
	suffix := ":" + strconv.Itoa(offset) + "-" + strconv.Itoa(end)
	// Reserve room for the range so a long path cannot make the useful part of
	// the activity title disappear when it is truncated for the terminal.
	return truncateActivityTarget(path, maxActivityTargetRunes-utf8.RuneCountInString(suffix)-len("...")) + suffix
}

func activity(action, start, completed string, category trace.ActivityCategory) trace.Activity {
	return trace.Activity{Action: action, Start: start, Completed: completed, Category: category}
}

// askQuestionsCount reports how many questions a ask_questions call contains.
// It returns 0 when the arguments do not parse so callers can fall back to
// the generic activity labels.
func askQuestionsCount(arguments json.RawMessage) int {
	var request struct {
		Questions []json.RawMessage `json:"questions"`
	}
	if json.Unmarshal(arguments, &request) != nil {
		return 0
	}
	return len(request.Questions)
}

func activityArgument(arguments json.RawMessage, key string) string {
	var values map[string]json.RawMessage
	if json.Unmarshal(arguments, &values) != nil {
		return ""
	}
	var value string
	if json.Unmarshal(values[key], &value) != nil {
		return ""
	}
	return value
}

// activityInteger accepts the same integral number encodings as the read
// tool, including local models that serialize an integer as a decimal string.
func activityInteger(arguments json.RawMessage, key string) (int, bool) {
	var values map[string]json.RawMessage
	if json.Unmarshal(arguments, &values) != nil {
		return 0, false
	}
	data, ok := values[key]
	if !ok {
		return 0, false
	}
	value := strings.TrimSpace(string(data))
	if len(value) > 0 && value[0] == '"' {
		if json.Unmarshal(data, &value) != nil {
			return 0, false
		}
	}
	number, err := strconv.ParseFloat(value, 64)
	maxInt := int64(^uint(0) >> 1)
	minInt := -maxInt - 1
	if err != nil || math.IsInf(number, 0) || math.IsNaN(number) || math.Trunc(number) != number || number < float64(minInt) || number > float64(maxInt) {
		return 0, false
	}
	return int(number), true
}

func activityURL(value string) string {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return parsed.Host
}

func activityTarget(value string) string {
	return truncateActivityTarget(value, maxActivityTargetRunes)
}

// shellActivityCommand keeps the full command for the persistent activity
// history. Long commands are wrapped across a few terminal rows with
// indentation when rendered instead of being shortened with an ellipsis.
// It uses the same control-character sanitization as other activity targets.
func shellActivityCommand(command string) string {
	command = strings.TrimSpace(command)
	var out strings.Builder
	out.Grow(len(command))
	for _, character := range command {
		if unicode.IsControl(character) {
			out.WriteRune('?')
		} else {
			out.WriteRune(character)
		}
	}
	return out.String()
}

func truncateActivityTarget(value string, maxRunes int) string {
	value = strings.TrimSpace(value)
	var out strings.Builder
	count := 0
	for _, character := range value {
		if unicode.IsControl(character) {
			out.WriteRune('?')
		} else {
			out.WriteRune(character)
		}
		count++
		if count == maxRunes {
			if utf8.RuneCountInString(value) > count {
				out.WriteString("...")
			}
			break
		}
	}
	return out.String()
}

func quoteActivity(value string) string {
	return `"` + value + `"`
}
