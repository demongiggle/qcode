package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	"qcode/internal/llm"
	"qcode/internal/prompt"
	"qcode/internal/session"
)

type settingsTestProvider struct {
	providerUIBackend
	block bool
	calls chan string
}

func (p *settingsTestProvider) Complete(ctx context.Context, request llm.Request, onText llm.StreamCallback) (llm.Response, error) {
	p.calls <- request.Messages[0].Content
	if p.block {
		<-ctx.Done()
		return llm.Response{}, ctx.Err()
	}
	return p.providerUIBackend.Complete(ctx, request, onText)
}

func TestTerminalModelChangeRejectsConcurrentWorkOrSettings(t *testing.T) {
	for _, tc := range []struct {
		name, wantError string
	}{
		{"running prompt", "agent is not idle"},
		{"finished prompt", "agent configuration changed"},
		{"browser settings", "agent configuration changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, host, preferences := newProviderUI(t, "")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			p := &settingsTestProvider{
				providerUIBackend: providerUIBackend{name: "ollama", models: []string{"shared", "replacement"}},
				block:             tc.name == "running prompt",
				calls:             make(chan string, 1),
			}
			p.onModels = func() {
				switch tc.name {
				case "running prompt":
					if _, err := u.SubmitRemotePrompt("browser", session.PromptSubmission{AgentID: "main", Prompt: "work", Intent: session.IntentQueue}); err != nil {
						t.Fatal(err)
					}
					select {
					case <-p.calls:
					case <-ctx.Done():
						t.Fatal("prompt did not reach the provider")
					}
				case "finished prompt":
					if _, err := host.SubmitAndWait(ctx, "main", "work"); err != nil {
						t.Fatal(err)
					}
				case "browser settings":
					if err := u.ConfigureRemoteAgent(ctx, "main", RemoteAgentSettings{Skills: []string{"review"}}); err != nil {
						t.Fatal(err)
					}
				}
			}
			u.SetSkillCatalog([]prompt.SkillSummary{{Name: "review"}}, nil)
			revision, err := host.ConfigurationRevision("main")
			if err != nil {
				t.Fatal(err)
			}
			if err := host.SwitchBackend("main", revision, session.BackendSwitch{Provider: p, Model: "shared"}); err != nil {
				t.Fatal(err)
			}

			u.setModelCommand(ctx, []string{"/model", "replacement"})

			if got := providerOutput(u, "main"); !strings.Contains(got, tc.wantError) {
				t.Fatalf("output missing %q: %s", tc.wantError, got)
			}
			if state := providerState(t, host, "main"); state.Model != "shared" || preferences.modelCalls != 0 {
				t.Fatalf("rejected change altered model or preferences: model=%s, writes=%d", state.Model, preferences.modelCalls)
			}
		})
	}
}
