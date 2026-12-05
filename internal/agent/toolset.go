package agent

import (
	"context"

	"qcode/internal/llm"
)

// Toolset is the tool boundary used by the agent loop. Production and demo
// implementations can expose the same schemas with different execution.
type Toolset interface {
	Schemas() []llm.Tool
	EnabledSchemas() []llm.Tool
	ExecuteDetailed(context.Context, llm.ToolCall) (llm.ToolResult, error)
}

// ToggleableToolset optionally exposes tool selection in addition to the
// schemas and execution required by Toolset.
type ToggleableToolset interface {
	Toolset
	ToolNames() []string
	ToggleTool(name string, enabled bool)
	ToolEnabled(name string) bool
}

func toolNames(t Toolset) []string {
	if configurable, ok := t.(ToggleableToolset); ok {
		return configurable.ToolNames()
	}
	schemas := t.Schemas()
	names := make([]string, len(schemas))
	for i, schema := range schemas {
		names[i] = schema.Name
	}
	return names
}

func toggleTool(t Toolset, name string, enabled bool) {
	if configurable, ok := t.(ToggleableToolset); ok {
		configurable.ToggleTool(name, enabled)
	}
}

func toolEnabled(t Toolset, name string) bool {
	if configurable, ok := t.(ToggleableToolset); ok {
		return configurable.ToolEnabled(name)
	}
	for _, schema := range t.EnabledSchemas() {
		if schema.Name == name {
			return true
		}
	}
	return false
}
