package llm

import (
	"fmt"
	"strings"
)

const geminiBaseURL = "https://generativelanguage.googleapis.com/v1beta/openai"

func normalizeGeminiModelID(modelID string) string {
	modelID = strings.TrimSpace(modelID)
	return strings.TrimPrefix(modelID, "models/")
}

// Google's OpenAI-compatible /models endpoint returns IDs but no capability
// flags. The official embeddings documentation identifies this family and
// legacy IDs as embedding-only; exclude those IDs without claiming capabilities
// for the remaining catalog entries. See:
// https://ai.google.dev/gemini-api/docs/openai#list-models
// https://ai.google.dev/gemini-api/docs/embeddings
func isKnownGeminiEmbeddingModel(modelID string) bool {
	modelID = normalizeGeminiModelID(modelID)
	return strings.HasPrefix(modelID, "gemini-embedding-") || modelID == "embedding-001" || modelID == "text-embedding-004"
}

func init() {
	registerProvider(ProviderDescriptor{
		Kind: "gemini", DisplayName: "Gemini", DefaultEndpoint: geminiBaseURL, SetupOrder: 5,
		Auth: ProviderAuthAPIKey, OfficialEndpoint: isGeminiOfficialBaseURL,
		apiKeyHint: "GEMINI_API_KEY, GOOGLE_API_KEY, QCODE_API_KEY, or --api-key",
	}, newGemini)
}

// Gemini uses native GenerateContent by default and discovers proxy protocols.
func newGemini(config Config) (Provider, error) {
	provider, err := newOpenAICompatible(config, geminiBaseURL, "gemini", "", "")
	if err != nil {
		return nil, err
	}
	p := provider.(*openAIProvider)
	p.modelMeta = config.ModelMeta
	return p, nil
}

var geminiThinkingCatalog = map[string]ThinkingCapability{
	// Gemini 2.5 Flash can disable reasoning. Gemini 2.5 Pro does not.
	// Google documents dynamic thinking ("on") by default for 2.5 Flash/Pro and
	// disabled ("none") for 2.5 Flash-Lite.
	"gemini-2.5-flash":      {Supported: true, Adjustable: true, Levels: []string{"none", "minimal", "low", "medium", "high"}, Default: "medium", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	"gemini-2.5-flash-lite": {Supported: true, Adjustable: true, Levels: []string{"none", "minimal", "low", "medium", "high"}, Default: "none", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	"gemini-2.5-pro":        {Supported: true, Adjustable: true, Levels: []string{"minimal", "low", "medium", "high"}, Default: "high", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	// Gemini 3 / 3.x models and "-latest" aliases.
	"gemini-3-flash-preview":             {Supported: true, Adjustable: true, Levels: []string{"minimal", "low", "medium", "high"}, Default: "high", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	"gemini-3-pro-preview":               {Supported: true, Adjustable: true, Levels: []string{"minimal", "low", "medium", "high"}, Default: "high", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	"gemini-3.1-flash-lite":              {Supported: true, Adjustable: true, Levels: []string{"minimal", "low", "medium", "high"}, Default: "minimal", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	"gemini-3.1-flash-lite-preview":      {Supported: true, Adjustable: true, Levels: []string{"minimal", "low", "medium", "high"}, Default: "minimal", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	"gemini-3.1-pro-preview":             {Supported: true, Adjustable: true, Levels: []string{"low", "medium", "high"}, Default: "high", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	"gemini-3.1-pro-preview-customtools": {Supported: true, Adjustable: true, Levels: []string{"low", "medium", "high"}, Default: "high", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	"gemini-3.5-flash":                   {Supported: true, Adjustable: true, Levels: []string{"minimal", "low", "medium", "high"}, Default: "medium", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	"gemini-3.5-flash-lite":              {Supported: true, Adjustable: true, Levels: []string{"minimal", "low", "medium", "high"}, Default: "minimal", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	"gemini-3.6-flash":                   {Supported: true, Adjustable: true, Levels: []string{"minimal", "low", "medium", "high"}, Default: "medium", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	"gemini-3.7-flash":                   {Supported: true, Adjustable: true, Levels: []string{"low", "medium", "high"}, Default: "medium", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	"gemini-3.8-flash":                   {Supported: true, Adjustable: true, Levels: []string{"low", "medium", "high"}, Default: "medium", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	"gemini-flash-latest":                {Supported: true, Adjustable: true, Levels: []string{"low", "medium", "high"}, Default: "medium", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	"gemini-flash-lite-latest":           {Supported: true, Adjustable: true, Levels: []string{"minimal", "low", "medium", "high"}, Default: "minimal", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	"gemini-pro-latest":                  {Supported: true, Adjustable: true, Levels: []string{"low", "medium", "high"}, Default: "high", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	// Neon and Hydrogen support xhigh. Only Helium also supports minimal.
	"gemini-4-carbon":   {Supported: true, Adjustable: true, Levels: []string{"low", "medium", "high"}, Default: "medium", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	"gemini-4-argon":    {Supported: true, Adjustable: true, Levels: []string{"low", "medium", "high"}, Default: "medium", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	"gemini-4-hydrogen": {Supported: true, Adjustable: true, Levels: []string{"low", "medium", "high", "xhigh"}, Default: "high", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	"gemini-4-neon":     {Supported: true, Adjustable: true, Levels: []string{"low", "medium", "high", "xhigh"}, Default: "high", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
	"gemini-helium":     {Supported: true, Adjustable: true, Levels: []string{"minimal", "low", "medium", "high", "xhigh"}, Default: "high", RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone},
}

func (p *openAIProvider) geminiThinkingCapability(model string) ThinkingCapability {
	if p.name != "gemini" || p.baseURL == "" {
		return ThinkingCapability{RequestFormat: ThinkingRequestNone, ReplayFormat: ThinkingReplayNone}
	}
	model = normalizeGeminiModelID(model)

	capability, known := geminiThinkingCatalog[model]
	var options ProviderModelOptions
	var exists bool
	if p.modelMeta != nil && p.modelMeta.Provider == "gemini" && geminiUseNative(p) {
		options, exists = p.modelMeta.Models[model]
	}
	if info, ok := p.catalogInfo(model); ok && len(info.options.Effort) > 0 {
		options, exists = info.options, true
	}
	if !known {
		if !exists || len(options.Effort) == 0 {
			return ThinkingCapability{RequestFormat: ThinkingRequestNone, ReplayFormat: ThinkingReplayNone}
		}
		return syncedThinkingCapability(ThinkingCapability{RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayNone}, options)
	}
	if !exists || len(options.Effort) == 0 {
		// Metadata may be absent when loading failed or did not report this
		// model. Retain the conservative, exact-model built-in mapping rather
		// than disabling known-safe controls or guessing new ones.
		capability.Levels = append([]string(nil), capability.Levels...)
		return capability
	}

	levels := make([]string, 0, len(options.Effort))
	for _, level := range options.Effort {
		if containsChoice(capability.Levels, level) {
			levels = appendUnique(levels, level)
		}
	}
	if len(levels) == 0 {
		return ThinkingCapability{RequestFormat: ThinkingRequestNone, ReplayFormat: ThinkingReplayNone}
	}
	capability.Levels = levels
	capability.Adjustable = len(levels) > 1
	capability.AlwaysOn = len(levels) == 1
	if !containsChoice(levels, capability.Default) {
		capability.Default = ""
	}
	return capability
}

// Gemini's OpenAI-compatible function-calling translator rejects JSON Schema's
// additionalProperties keyword with a generic 400 INVALID_ARGUMENT
// ("Request contains an invalid argument."). qcode's shared tool schemas set
// additionalProperties:false for strict validation on other providers, so strip
// it recursively on the Gemini route only. All other keywords are preserved
// and caller maps are never mutated.
func geminiToolParameters(params map[string]any) map[string]any {
	if params == nil {
		return nil
	}
	out := make(map[string]any, len(params))
	for key, value := range params {
		if key == "additionalProperties" {
			continue
		}
		out[key] = geminiStripSchemaValue(value)
	}
	return out
}

func geminiStripSchemaValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return geminiToolParameters(typed)
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = geminiStripSchemaValue(item)
		}
		return out
	default:
		return value
	}
}

func (p *openAIProvider) geminiValidateThinking(model, level string) error {
	level = strings.ToLower(strings.TrimSpace(level))
	if level == "" {
		return nil
	}
	if !validThinkingLevel(p.ThinkingCapability(model), level) {
		return fmt.Errorf("thinking level %q is not supported by model %q", level, model)
	}
	return nil
}

var _ ThinkingProvider = (*openAIProvider)(nil)
var _ ModelLister = (*openAIProvider)(nil)
var _ ContextWindowProvider = (*openAIProvider)(nil)
