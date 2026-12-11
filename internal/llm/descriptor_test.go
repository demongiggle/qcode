package llm

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestProviderRouteChanged(t *testing.T) {
	tests := []struct {
		provider, oldModel, newModel string
		want                         bool
	}{
		{"opencode-go", "minimax-m3", "muse-spark-1.3-contributor", true},
		{"opencode-go", "minimax-m3", "minimax-m2.7", false},
		{"opencode-go", "muse-spark-1.2-contributor", "muse-spark-1.3-contributor", false},
		{"opencode-go", "kimi-k3", "minimax-m3", true},
		{"opencode-go", "", "muse-spark-1.3-contributor", false},
		{"opencode-go", "minimax-m3", "minimax-m3", false},
		{"ollama", "qwen3:8b", "gemma3", false},
		{"openai", "gpt-5", "gpt-5-mini", false},
	}
	for _, test := range tests {
		if got := ProviderRouteChanged(&openAIProvider{name: test.provider}, test.oldModel, test.newModel); got != test.want {
			t.Errorf("ProviderRouteChanged(%q,%q,%q) = %v, want %v", test.provider, test.oldModel, test.newModel, got, test.want)
		}
	}
}

func TestSetupProviderDescriptorsKeepOrderAndLabels(t *testing.T) {
	want := []string{"ollama", "ollama-cloud", "openai", "opencode-go", "gemini", "chatgpt"}
	if got := SetupProviderKinds(); !slices.Equal(got, want) {
		t.Fatalf("setup providers = %v, want %v", got, want)
	}
	labels := []string{"Ollama", "Ollama Cloud", "OpenAI", "OpenCode Go", "Gemini", "ChatGPT"}
	for i, kind := range want {
		descriptor := DescribeProvider(kind)
		if descriptor.DisplayName != labels[i] || descriptor.DefaultEndpoint == "" {
			t.Errorf("%s has incomplete descriptor: %+v", kind, descriptor)
		}
	}
	if got := DescribeProvider("custom"); got.DisplayName != "custom" || got.SetupOrder != 0 {
		t.Fatalf("extension descriptor = %+v", got)
	}
}

func TestProviderResolutionSharesEndpointAndKeyRules(t *testing.T) {
	for _, test := range []struct {
		name, kind, endpoint, key string
		wantEndpoint, problem     string
		metadata                  bool
	}{
		{name: "local Ollama", kind: "ollama"},
		{name: "official OpenAI", kind: "openai", endpoint: openAIBaseURL + "/", wantEndpoint: openAIBaseURL + "/", problem: "[providers.test-profile].api_key_path", metadata: true},
		{name: "custom OpenAI", kind: "openai", endpoint: "http://custom.test/v1", wantEndpoint: "http://custom.test/v1"},
		{name: "official OpenCode Go", kind: "opencode-go", problem: "[providers.test-profile].api_key_path", metadata: true},
		{name: "native Gemini", kind: "gemini", endpoint: geminiNativeBaseURL, wantEndpoint: geminiNativeBaseURL, problem: "GEMINI_API_KEY", metadata: true},
		{name: "compat Gemini", kind: "gemini", endpoint: geminiBaseURL, wantEndpoint: geminiBaseURL, key: "test-key", metadata: true},
		{name: "custom Gemini", kind: "gemini", endpoint: "http://custom.test/v1", wantEndpoint: "http://custom.test/v1"},
		{name: "Cloud requires HTTPS", kind: OllamaCloudKind, endpoint: "http://custom.test", key: "test-key", problem: "absolute HTTPS URL"},
		{name: "Cloud requires a key on custom endpoints", kind: OllamaCloudKind, endpoint: "https://custom.test/gateway", key: " ", problem: "OLLAMA_API_KEY"},
		{name: "Cloud normalizes endpoint", kind: OllamaCloudKind, endpoint: "https://custom.test/gateway/api/", key: "test-key", wantEndpoint: "https://custom.test/gateway"},
		{name: "ChatGPT rejects API keys", kind: "chatgpt", key: "test-key", problem: "uses ChatGPT OAuth"},
	} {
		t.Run(test.name, func(t *testing.T) {
			descriptor := DescribeProvider(test.kind)
			cfg := Config{InstanceName: "test-profile", BaseURL: test.endpoint, APIKey: test.key}
			for _, mode := range []ProviderResolutionMode{ProviderOffline, ProviderPrepare} {
				resolved, err := descriptor.ResolveConnection(context.Background(), cfg, mode)
				if test.problem == "" && err != nil || test.problem != "" && (err == nil || !strings.Contains(err.Error(), test.problem)) {
					t.Errorf("mode %d: error = %v, want %q", mode, err, test.problem)
				}
				if resolved != test.wantEndpoint {
					t.Errorf("mode %d: endpoint = %q, want %q", mode, resolved, test.wantEndpoint)
				}
				if got := descriptor.UsesModelMetadata(resolved); got != test.metadata {
					t.Errorf("mode %d: model metadata = %t, want %t", mode, got, test.metadata)
				}
			}
		})
	}
}
