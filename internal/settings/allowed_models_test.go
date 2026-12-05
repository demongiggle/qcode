package settings

import (
	"reflect"
	"testing"
)

func TestNormalizeAllowedAgentModels(t *testing.T) {
	valid := AllowedAgentModel{Provider: " team_lab ", Model: " m ", Role: " SMART ", ThinkingLevel: "high"}
	badModel := AllowedAgentModel{Provider: "team_lab", Model: string([]byte{0xff}), Role: "smart"}
	unknown := AllowedAgentModel{Provider: "missing", Model: "m", Role: "cheap"}
	rows := []AllowedAgentModel{
		valid, badModel,
		{Provider: "ollama", Model: "a", Role: "balanced"},
		{Provider: "team_lab", Model: "m", Role: "cheap"},
		{Provider: "TEAM_LAB", Model: "m", Role: "smart"},
		{Provider: "ollama", Model: "a", Role: "invalid"},
		unknown,
	}
	want := []AllowedAgentModel{
		{Provider: "ollama", Model: "a", Role: "balanced"},
		{Provider: "team_lab", Model: "m", Role: "cheap"},
	}
	known := func(name string) bool { return name == "team_lab" || name == "ollama" }
	if got, rejected := NormalizeAllowedAgentModels(rows, known); !reflect.DeepEqual(got, want) || rejected == nil || *rejected != badModel {
		t.Fatalf("normalized = %+v, rejected = %+v", got, rejected)
	}
	if got, _ := NormalizeAllowedAgentModels([]AllowedAgentModel{valid}, nil); len(got) != 1 || got[0].Role != "smart" || got[0].ThinkingLevel != "" || rows[0] != valid {
		t.Fatalf("normalizing a legacy entry produced %+v, input = %+v", got, rows[0])
	}
	if got, _ := NormalizeAllowedAgentModels([]AllowedAgentModel{unknown}, nil); !reflect.DeepEqual(got, []AllowedAgentModel{unknown}) {
		t.Fatalf("valid provider names should survive until catalog validation: %v", got)
	}
	if got, _ := NormalizeAllowedAgentModels(nil, known); got != nil {
		t.Fatalf("unset roster = %#v", got)
	}
	if got, _ := NormalizeAllowedAgentModels([]AllowedAgentModel{}, known); got == nil || len(got) != 0 {
		t.Fatalf("explicit empty roster = %#v", got)
	}
}
