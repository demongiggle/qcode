package remoteview

import (
	"encoding/json"
	"testing"
	"time"

	"qcode/internal/session"
)

func TestPresentationAndCatalogJSONRoundTrip(t *testing.T) {
	now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	rows := []CompactRow{
		{Index: 0, Label: "Edited a.go", Tone: "edit"},
		{Index: 1, Label: "Read b.go", Tone: "tool", SubAction: true},
	}
	orig := Presentation{
		Sequence:         42,
		Active:           "main",
		StatusBar:        "main | model-a",
		PromptColor:      "#d58cff",
		PromptMarker:     "✦",
		PromptBackground: "#1b1d2b",
		Agents:           []session.Summary{{ID: "main", Name: "Main", Model: "model-a", Status: session.StatusRunning}},
		Interactions:     []session.Interaction{{ID: "interaction-1", AgentID: "main", Kind: session.InteractionQuestions}},
		PendingInputs:    map[string][]session.QueuedPrompt{"main": {{RequestID: "req-1", Prompt: "next"}}},
		SteeringEvents:   []session.SteeringEvent{{Sequence: 1, AgentID: "main", Input: session.SteeringInput{ID: "req-1"}}},
		Views: []AgentView{{
			ID:            "main",
			Name:          "Main",
			Provider:      "ollama",
			Model:         "model-a",
			Cwd:           "/workspace",
			StatusBar:     "bar",
			Status:        "running",
			Lines:         []string{"hello"},
			BaseID:        2,
			CompactRows:   &rows,
			LiveAction:    "Reading b.go",
			LiveTone:      "read",
			QueuedPrompts: []session.QueuedPrompt{{RequestID: "req-1", Prompt: "next"}},
			LatestPrompt:  "do work",
		}},
	}
	data, err := json.Marshal(orig)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Presentation
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Sequence != orig.Sequence || decoded.Active != orig.Active || len(decoded.Views) != 1 || decoded.Views[0].LatestPrompt != "do work" {
		t.Fatalf("decoded presentation = %+v", decoded)
	}
	if decoded.Views[0].CompactRows == nil || len(*decoded.Views[0].CompactRows) != 2 || (*decoded.Views[0].CompactRows)[0].Tone != "edit" || !(*decoded.Views[0].CompactRows)[1].SubAction {
		t.Fatalf("decoded compact_rows = %+v", decoded.Views[0].CompactRows)
	}

	catalog := Catalog{
		DeferredThinking: true,
		Models:           []string{"model-a"},
		Thinking:         map[string]ThinkingState{"model-a": {Levels: []string{"low", "high"}, Current: "low"}},
		Tools:            []ToolState{{Name: "read", Enabled: true}},
		Skills:           []SkillState{{Name: "review", Selected: true, Always: true, SizeBytes: 12}},
		Sessions:         []SessionState{{ID: "s1", Preview: "Preview", Saved: now, Current: true, AgentCount: 1}},
	}
	catalogData, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	var decodedCatalog Catalog
	if err := json.Unmarshal(catalogData, &decodedCatalog); err != nil {
		t.Fatal(err)
	}
	if !decodedCatalog.DeferredThinking || len(decodedCatalog.Models) != 1 || decodedCatalog.Thinking["model-a"].Current != "low" || len(decodedCatalog.Sessions) != 1 {
		t.Fatalf("decoded catalog = %+v", decodedCatalog)
	}
}

func TestModeValuesAndErrors(t *testing.T) {
	if ModePureWeb != "pure-web" || ModePureWebOpen != "pure-web-open" || ModeTailscale != "tailscale" {
		t.Fatalf("unexpected mode constants: %q %q %q", ModePureWeb, ModePureWebOpen, ModeTailscale)
	}
	if ErrExportUsage == nil || ErrInvalidAgentSettings == nil || ErrSessionChanged == nil {
		t.Fatal("sentinel errors must be non-nil")
	}
}
