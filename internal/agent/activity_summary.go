package agent

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"qcode/internal/llm"
	"qcode/internal/trace"
)

var (
	createdAgentIDRe   = regexp.MustCompile(`^created agent ([^\s;]+)`)
	queuePositionRe    = regexp.MustCompile(`\bqueue_position=(\d+)`)
	webSearchResultRe  = regexp.MustCompile(`^\d+\. `)
	mcpDescriptionHead = "MCP server "
)

func (a *Agent) toolDisplayName(name string) string {
	if a.tools == nil {
		return ""
	}
	if namer, ok := a.tools.(interface{ ToolDisplayName(string) string }); ok {
		if label := namer.ToolDisplayName(name); label != "" {
			return label
		}
	}
	if !strings.HasPrefix(name, "mcp_") {
		return ""
	}
	for _, schema := range a.tools.Schemas() {
		if schema.Name != name {
			continue
		}
		if rest, ok := strings.CutPrefix(schema.Description, mcpDescriptionHead); ok {
			if server, after, ok := strings.Cut(rest, ", tool "); ok {
				if toolName, _, ok := strings.Cut(after, ": "); ok && server != "" && toolName != "" {
					return server + "/" + toolName
				}
			}
		}
		break
	}
	return ""
}

func consultAgentIDs(arguments json.RawMessage) []string {
	var args struct {
		Requests []struct {
			AgentID string `json:"agent_id"`
		} `json:"requests"`
	}
	if json.Unmarshal(arguments, &args) != nil {
		return nil
	}
	var ids []string
	for _, req := range args.Requests {
		id := activityTarget(req.AgentID)
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

func createAgentMeta(arguments json.RawMessage) string {
	var args struct {
		Provider      string `json:"provider"`
		Model         string `json:"model"`
		ThinkingLevel string `json:"thinking_level"`
	}
	if json.Unmarshal(arguments, &args) != nil {
		return ""
	}
	model := activityTarget(args.Model)
	provider := activityTarget(args.Provider)
	if model != "" && provider != "" && !strings.Contains(model, "/") {
		model = provider + "/" + model
	}
	var parts []string
	if model != "" {
		parts = append(parts, model)
	}
	if thinking := activityTarget(args.ThinkingLevel); thinking != "" {
		parts = append(parts, thinking)
	}
	if len(parts) == 0 {
		return ""
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

func formatCompactList(items []string, maxItems int) string {
	if len(items) == 0 {
		return ""
	}
	if maxItems < 1 {
		maxItems = 1
	}
	if len(items) <= maxItems {
		return strings.Join(items, ", ")
	}
	return strings.Join(items[:maxItems], ", ") + ", …"
}

// completeToolActivity produces an allowlisted, metadata-only clean-view
// summary after a tool succeeds. It never includes raw file/tool content or
// arbitrary arguments. Returning "" keeps the activity's default Completed text.
func completeToolActivity(base trace.Activity, call llm.ToolCall, execution llm.ToolResult, toolErr error, duration time.Duration) string {
	if toolErr != nil {
		return ""
	}
	switch call.Name {
	case "read":
		return completeReadActivity(base, call.Arguments, execution.Output)
	case "write":
		return completeWriteActivity(base, call.Arguments, execution.Diff)
	case "edit":
		return completeEditActivity(base, call.Arguments, execution.Diff)
	case "list":
		return completeListActivity(base, execution.Output)
	case "search":
		return completeSearchActivity(base, call.Arguments, execution.Output)
	case "view_image":
		return completeImageActivity(base, execution)
	case "shell":
		return completeShellActivity(base, execution.ChangedFiles, duration)
	case "web_search":
		return completeWebSearchActivity(base, execution.Output, duration)
	case "web_fetch":
		return completeWebFetchActivity(base, execution.Output, duration)
	case "propose_plan":
		return completeProposePlanActivity(base, call.Arguments)
	case "skill":
		if strings.Contains(execution.Output, "already in this conversation") {
			name := activityTarget(activityArgument(call.Arguments, "name"))
			if name == "" {
				name = "skill"
			}
			return "Skill " + name + " (already loaded)"
		}
		return ""
	case "add_working_directory":
		if strings.Contains(strings.ToLower(execution.Output), "already registered") {
			dir := activityTarget(activityArgument(call.Arguments, "path"))
			if dir == "" {
				dir = "directory"
			}
			return "Already registered " + dir
		}
		return ""
	case "create_agent":
		return completeCreateAgentActivity(call.Arguments, execution.Output)
	case "delegate_task":
		return completeDelegateActivity(base, execution.Output)
	case "consult_agents":
		return completeConsultActivity(base, execution.Output, duration)
	case "search_agent_work":
		return completeSearchWorkActivity(base, execution.Output)
	case "list_agents":
		return completeListAgentsActivity(execution.Output)
	case "list_allow_agent_models":
		return completeListAllowedModelsActivity(call.Arguments, execution.Output)
	case "close_agent":
		id := activityTarget(activityArgument(call.Arguments, "agent_id"))
		if id == "" {
			id = "agent"
		}
		if strings.Contains(execution.Output, "cancellation pending") {
			return "Closing " + id + " (pending)"
		}
		return "Closed " + id
	default:
		if strings.HasPrefix(call.Name, "mcp_") && strings.HasPrefix(base.Completed, "Called mcp:") {
			label := base.Completed
			if lines := countNonEmptyLines(execution.Output); lines > 0 {
				label += " · " + pluralize(lines, "line", "lines")
			}
			if duration >= time.Second {
				label += " · " + formatCompactDuration(duration)
			}
			return label
		}
		return ""
	}
}

func completeReadActivity(base trace.Activity, arguments json.RawMessage, output string) string {
	lines := countReturnedReadLines(output)
	label := base.Completed
	offset, hasOffset := activityInteger(arguments, "offset")
	lineArg, hasLine := activityInteger(arguments, "line")
	if lines > 0 && (hasOffset || hasLine || activityHasKey(arguments, "limit")) {
		start := offset
		if start < 1 {
			start = lineArg
		}
		if start < 1 {
			start = 1
		}
		path := activityArgument(arguments, "path")
		if path != "" {
			suffix := ":" + strconv.Itoa(start) + "-" + strconv.Itoa(start+lines-1)
			label = "Read " + truncateActivityTarget(path, maxActivityTargetRunes-len(suffix)-len("...")) + suffix
		}
	}
	label += " · " + pluralize(lines, "line", "lines")
	if activityBool(arguments, "anchors") {
		label += " [anchors]"
	}
	return label
}

func completeWriteActivity(base trace.Activity, arguments json.RawMessage, diff string) string {
	target := activityTarget(activityArgument(arguments, "path"))
	if target == "" {
		target = "file"
	}
	added, deleted, created := countDiffStats(diff)
	verb := "Overwrote "
	if base.SubAction {
		verb = "Write "
	} else if created {
		verb = "Created "
	}
	if diff == "" {
		return verb + target
	}
	return verb + target + " " + formatDiffStat(added, deleted)
}

func completeEditActivity(base trace.Activity, arguments json.RawMessage, diff string) string {
	label := base.Completed
	if diff != "" {
		added, deleted, _ := countDiffStats(diff)
		label += " " + formatDiffStat(added, deleted)
	}
	var opts struct {
		Additional []json.RawMessage `json:"additional_edits"`
		ReplaceAll bool              `json:"replace_all"`
		Anchors    bool              `json:"anchors"`
	}
	if json.Unmarshal(arguments, &opts) == nil {
		if n := len(opts.Additional); n > 0 {
			label += fmt.Sprintf(" · %d edits", n+1)
		}
		if opts.ReplaceAll {
			label += " · replace all"
		}
		if opts.Anchors {
			label += " [anchors]"
		}
	}
	return label
}

func completeListActivity(base trace.Activity, output string) string {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" || trimmed == "no files" {
		return base.Completed + " · 0 entries"
	}
	more := false
	count := 0
	for _, line := range strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[more files:") {
			more = true
			continue
		}
		if strings.HasPrefix(line, "[incomplete listing:") {
			continue
		}
		count++
	}
	suffix := pluralize(count, "entry", "entries")
	if more {
		suffix = fmt.Sprintf("%d entries+", count)
	}
	return base.Completed + " · " + suffix
}

func completeSearchActivity(base trace.Activity, arguments json.RawMessage, output string) string {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" || trimmed == "no matches" {
		return base.Completed + " · 0 matches"
	}
	ctxLines, _ := activityInteger(arguments, "context_lines")
	more := false
	incomplete := false
	hits := 0
	for _, line := range strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line == "--" {
			continue
		}
		if strings.HasPrefix(line, "[more matches:") {
			more = true
			continue
		}
		if strings.HasPrefix(line, "[incomplete search:") {
			incomplete = true
			continue
		}
		if strings.HasPrefix(line, "[context trimmed") {
			continue
		}
		if ctxLines > 0 {
			if isSearchContextHit(line) {
				hits++
			}
			continue
		}
		hits++
	}
	suffix := pluralize(hits, "match", "matches")
	if more {
		suffix = fmt.Sprintf("%d matches+", hits)
	}
	if incomplete {
		suffix += " (!)"
	}
	return base.Completed + " · " + suffix
}

func isSearchContextHit(line string) bool {
	// Format from search_context.go: "<path>:<line>:> <text>"
	idx := strings.Index(line, ":> ")
	return idx > 0
}

func completeImageActivity(base trace.Activity, execution llm.ToolResult) string {
	if len(execution.Images) > 0 {
		img := execution.Images[0]
		media := shortMediaType(img.MediaType)
		if media != "" {
			return base.Completed + " · " + media + ", " + formatCompactBytes(len(img.Data))
		}
		return base.Completed + " · " + formatCompactBytes(len(img.Data))
	}
	return base.Completed
}

func completeShellActivity(base trace.Activity, changedFiles []string, duration time.Duration) string {
	label := base.CompactCompleted
	if label == "" {
		label = "Shell"
	}
	if duration >= time.Second {
		label += " · " + formatCompactDuration(duration)
	}
	if len(changedFiles) > 0 {
		label += " · " + pluralize(len(changedFiles), "file", "files")
	}
	return label
}

func completeWebSearchActivity(base trace.Activity, output string, duration time.Duration) string {
	label := base.Completed
	if strings.Contains(output, "No results found.") {
		label += " · no results"
	} else {
		count := 0
		for _, line := range strings.Split(output, "\n") {
			if webSearchResultRe.MatchString(line) {
				count++
			}
		}
		if count > 0 {
			label += " · " + pluralize(count, "result", "results")
		}
	}
	if duration >= time.Second {
		label += " · " + formatCompactDuration(duration)
	}
	return label
}

func completeWebFetchActivity(base trace.Activity, output string, duration time.Duration) string {
	label := base.Completed
	media := ""
	body := output
	if idx := strings.Index(output, "\n[Untrusted web content]\n\n"); idx >= 0 {
		header := output[:idx]
		body = output[idx+len("\n[Untrusted web content]\n\n"):]
		for _, line := range strings.Split(header, "\n") {
			if ct, ok := strings.CutPrefix(line, "Content-Type: "); ok {
				media = shortMediaType(ct)
				break
			}
		}
	}
	size := len(strings.TrimSpace(body))
	var meta []string
	if media != "" {
		meta = append(meta, media)
	}
	if size > 0 {
		meta = append(meta, formatCompactBytes(size))
	}
	if len(meta) > 0 {
		label += " · " + strings.Join(meta, ", ")
	}
	if duration >= time.Second {
		label += " · " + formatCompactDuration(duration)
	}
	return label
}

func completeProposePlanActivity(base trace.Activity, arguments json.RawMessage) string {
	var args struct {
		Steps         []json.RawMessage `json:"steps"`
		OpenQuestions []json.RawMessage `json:"open_questions"`
	}
	if json.Unmarshal(arguments, &args) != nil {
		return ""
	}
	label := base.Completed
	if n := len(args.Steps); n > 0 {
		label += " · " + pluralize(n, "step", "steps")
		if q := len(args.OpenQuestions); q > 0 {
			label += fmt.Sprintf(", %d open", q)
		}
	}
	return label
}

func completeCreateAgentActivity(arguments json.RawMessage, output string) string {
	id := "agent"
	if match := createdAgentIDRe.FindStringSubmatch(output); len(match) == 2 {
		id = activityTarget(match[1])
	}
	label := "Created " + id
	if meta := createAgentMeta(arguments); meta != "" {
		label += " " + meta
	}
	if task := strings.TrimSpace(activityArgument(arguments, "task")); task != "" && strings.Contains(output, "accepted task") {
		label += " · tasked"
	}
	return label
}

func completeDelegateActivity(base trace.Activity, output string) string {
	if match := queuePositionRe.FindStringSubmatch(output); len(match) == 2 {
		return base.Completed + " (q#" + match[1] + ")"
	}
	return ""
}

func completeConsultActivity(base trace.Activity, output string, duration time.Duration) string {
	var replies []struct {
		Status string `json:"status"`
	}
	if json.Unmarshal([]byte(output), &replies) != nil || len(replies) == 0 {
		return ""
	}
	okCount, failedCount := 0, 0
	for _, reply := range replies {
		if reply.Status == "completed" {
			okCount++
		} else {
			failedCount++
		}
	}
	var status []string
	if okCount > 0 || failedCount == 0 {
		status = append(status, fmt.Sprintf("%d ok", okCount))
	}
	if failedCount > 0 {
		status = append(status, fmt.Sprintf("%d failed", failedCount))
	}
	label := fmt.Sprintf("Consulted %s (%s)", pluralize(len(replies), "agent", "agents"), strings.Join(status, ", "))
	if duration >= time.Second {
		label += " · " + formatCompactDuration(duration)
	}
	return label
}

func completeSearchWorkActivity(base trace.Activity, output string) string {
	var result struct {
		Matches    []json.RawMessage `json:"matches"`
		Total      int               `json:"total"`
		NextOffset *int              `json:"next_offset"`
	}
	if json.Unmarshal([]byte(output), &result) != nil {
		return ""
	}
	count := len(result.Matches)
	if result.Total > count {
		count = result.Total
	}
	suffix := pluralize(count, "hit", "hits")
	if result.NextOffset != nil && result.Total <= len(result.Matches) {
		suffix = fmt.Sprintf("%d hits+", len(result.Matches))
	}
	return base.Completed + " · " + suffix
}

func completeListAgentsActivity(output string) string {
	var list []struct {
		Status string `json:"status"`
	}
	if json.Unmarshal([]byte(output), &list) != nil {
		return ""
	}
	running := 0
	for _, item := range list {
		if item.Status == string(StatusRunning) || item.Status == string(StatusWaitingForApproval) {
			running++
		}
	}
	label := "Listed " + pluralize(len(list), "agent", "agents")
	if running > 0 {
		label += fmt.Sprintf(" (%d running)", running)
	}
	return label
}

func completeListAllowedModelsActivity(arguments json.RawMessage, output string) string {
	var models []json.RawMessage
	if json.Unmarshal([]byte(output), &models) != nil {
		return ""
	}
	label := "Listed " + pluralize(len(models), "agent model", "agent models")
	if role := activityTarget(activityArgument(arguments, "role")); role != "" {
		label += " (" + role + ")"
	}
	return label
}

func countReturnedReadLines(output string) int {
	if output == "" {
		return 0
	}
	trimmed := strings.TrimSuffix(output, "\n")
	if trimmed == "" {
		return 0
	}
	return strings.Count(trimmed, "\n") + 1
}

func countNonEmptyLines(text string) int {
	count := 0
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) != "" {
			count++
		}
	}
	return count
}

func countDiffStats(diff string) (added, deleted int, created bool) {
	for _, line := range strings.Split(strings.TrimSuffix(diff, "\n"), "\n") {
		switch {
		case line == "--- /dev/null":
			created = true
		case strings.HasPrefix(line, "--- "), strings.HasPrefix(line, "+++ "), strings.HasPrefix(line, "@@"):
		case strings.HasPrefix(line, "+"):
			added++
		case strings.HasPrefix(line, "-"):
			deleted++
		}
	}
	return added, deleted, created
}

func formatDiffStat(added, deleted int) string {
	if deleted == 0 {
		return fmt.Sprintf("(+%d)", added)
	}
	return fmt.Sprintf("(+%d -%d)", added, deleted)
}

func shortMediaType(media string) string {
	media, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(media)), ";")
	if _, sub, ok := strings.Cut(media, "/"); ok && sub != "" {
		if sub == "xhtml+xml" {
			return "html"
		}
		if sub == "plain" {
			return "text"
		}
		return sub
	}
	return media
}

func formatCompactDuration(d time.Duration) string {
	if d < 10*time.Second {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return d.Round(time.Second).String()
}

func formatCompactBytes(n int) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	if n < 1024*1024 {
		return fmt.Sprintf("%d KB", max(1, (n+512)/1024))
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
}

func pluralize(n int, singular, plural string) string {
	if n == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", n, plural)
}

func activityHasKey(arguments json.RawMessage, key string) bool {
	var values map[string]json.RawMessage
	if json.Unmarshal(arguments, &values) != nil {
		return false
	}
	_, ok := values[key]
	return ok
}

func activityBool(arguments json.RawMessage, key string) bool {
	var values map[string]json.RawMessage
	if json.Unmarshal(arguments, &values) != nil {
		return false
	}
	var value bool
	return json.Unmarshal(values[key], &value) == nil && value
}
