package agent

import (
	"context"
	"io"
	"slices"
	"testing"

	"qcode/internal/tools"
	"qcode/internal/trace"
)

var (
	_ ToggleableToolset = (*tools.Registry)(nil)
	_ ToggleableToolset = (*managedToolset)(nil)
	_ ToggleableToolset = (*modeToolset)(nil)
)

func TestAgentToolSelectionAcrossToolsets(t *testing.T) {
	for _, test := range []struct {
		name    string
		managed bool
		base    func(*tools.Registry) Toolset
	}{
		{name: "direct registry", base: func(r *tools.Registry) Toolset { return r }},
		{name: "managed registry", managed: true, base: func(r *tools.Registry) Toolset { return r }},
		{name: "managed capability without registry methods", managed: true, base: func(r *tools.Registry) Toolset {
			return struct{ ToggleableToolset }{r}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			registry, err := tools.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			toolset := test.base(registry)
			if test.managed {
				manager := NewAgentManager(context.Background(), 2)
				t.Cleanup(manager.Shutdown)
				toolset = manager.WrapToolset("main", toolset, true)
			}
			a := New(&fakeProvider{}, "model", toolset, trace.New(io.Discard, false), io.Discard, 5)
			checkSelection := func(enabled bool) {
				t.Helper()
				if a.ToolEnabled("read") != enabled || registry.ToolEnabled("read") != enabled || hasTool(a.enabledSchemas(), "read") != enabled {
					t.Fatalf("read selection disagrees with the requested enabled state %t", enabled)
				}
				if names := a.ToolNames(); !slices.Contains(names, "read") || slices.Contains(names, "create_agent") {
					t.Fatalf("tool picker names = %v", names)
				}
				if advertised := hasTool(a.enabledSchemas(), "create_agent"); advertised != test.managed {
					t.Fatalf("create_agent advertised = %t, want %t", advertised, test.managed)
				}
			}
			checkSelection(true)
			a.ToggleTool("read", false)
			checkSelection(false)
			a.ToggleTool("read", true)
			checkSelection(true)
		})
	}
}

func TestAgentToolSelectionFallsBackToSchemas(t *testing.T) {
	registry, err := tools.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registry.DisableTool("write")
	// Embedding just Toolset also exercises providers with immutable schemas.
	a := New(&fakeProvider{}, "model", struct{ Toolset }{registry}, trace.New(io.Discard, false), io.Discard, 5)
	if names := a.ToolNames(); !slices.Contains(names, "read") || !slices.Contains(names, "write") {
		t.Fatalf("tool names = %v", names)
	}
	a.ToggleTool("read", false)
	a.ToggleTool("write", true)
	if !a.ToolEnabled("read") || a.ToolEnabled("write") || a.ToolEnabled("missing") {
		t.Fatal("enabled state must follow the toolset's advertised schemas")
	}
}

func TestAgentToolSelectionPreservesPlanningRestrictions(t *testing.T) {
	for _, test := range []struct {
		name, proposal string
		setMode        func(*Agent, bool)
	}{
		{"plan", "propose_plan", (*Agent).SetPlanMode},
		{"skill plan", "propose_skill", (*Agent).SetSkillPlanMode},
	} {
		t.Run(test.name, func(t *testing.T) {
			registry, err := tools.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			a := New(&fakeProvider{}, "model", registry, trace.New(io.Discard, false), io.Discard, 5)
			test.setMode(a, true)
			a.ToggleTool("write", false)
			a.ToggleTool("read", false)
			a.ToggleTool("ask_questions", false)
			if !registry.ToolEnabled("write") || registry.ToolEnabled("read") {
				t.Fatal("planning mode must forward only allowed tool toggles")
			}
			if a.ToolEnabled("write") || a.ToolEnabled("read") || !a.ToolEnabled("ask_questions") || !a.ToolEnabled(test.proposal) {
				t.Fatal("planning mode tool availability changed")
			}
			if names := a.ToolNames(); slices.Contains(names, "write") || !slices.Contains(names, "read") || !slices.Contains(names, test.proposal) {
				t.Fatalf("planning mode tool names = %v", names)
			}
			test.setMode(a, false)
			if !a.ToolEnabled("write") || a.ToolEnabled("read") {
				t.Fatal("leaving planning mode changed the current tool selection")
			}
		})
	}
}
