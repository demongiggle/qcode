package llm

import "strings"

const (
	ThinkingRequestNone            = "none"
	ThinkingRequestReasoningEffort = "reasoning_effort"
	ThinkingRequestObject          = "thinking"
	ThinkingRequestOllamaThink     = "think"
	ThinkingReplayNone             = "none"
	ThinkingReplayReasoningContent = "reasoning_content"
	ThinkingReplayReasoningDetails = "reasoning_details"
)

// ThinkingRequestResponsesReasoning encodes a level as the Responses API
// reasoning object: {"reasoning": {"effort": "<level>"}}.
const ThinkingRequestResponsesReasoning = "responses_reasoning"

// openCodeGoThinkingCatalog records qcode's exact-match OpenCode Go adapters
// and conservative built-in choices. Official CLI runs can replace the choices
// from Models.dev, while request and replay formats stay local.
var openCodeGoThinkingCatalog = map[string]ThinkingCapability{
	// OpenCode Go currently exposes deepseek-flash as an alias of V4.1 Flash.
	// V4.1 accepts these named aliases (as well as a numeric 1–100 budget,
	// which qcode intentionally does not expose as a selector value).
	"deepseek-flash": {
		Supported: true, Adjustable: true, Levels: []string{"low", "high", "max"}, Default: "high",
		RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayReasoningContent,
	},
	"deepseek-v4.1-flash": {
		Supported: true, Adjustable: true, Levels: []string{"low", "high", "max"}, Default: "high",
		RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayReasoningContent,
	},
	"deepseek-v4-flash": {
		Supported: true, Adjustable: true, Levels: []string{"off", "low", "high", "max"}, Default: "high",
		RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayReasoningContent,
	},
	"deepseek-v4-flash-vision-exp": {
		Supported: true, Adjustable: true, Levels: []string{"off", "low", "high", "max"}, Default: "high",
		RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayReasoningContent,
	},
	"deepseek-v4-pro": {
		Supported: true, Adjustable: true, Levels: []string{"off", "high", "max"}, Default: "high",
		RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayReasoningContent,
	},
	"glm-5": {
		Supported: true, Adjustable: true, Levels: []string{"off", "on"}, Default: "on",
		RequestFormat: ThinkingRequestObject, ReplayFormat: ThinkingReplayReasoningContent,
	},
	"glm-5.1": {
		Supported: true, Adjustable: true, Levels: []string{"off", "on"}, Default: "on",
		RequestFormat: ThinkingRequestObject, ReplayFormat: ThinkingReplayReasoningContent,
	},
	"glm-5.2": {
		Supported: true, Adjustable: true, Levels: []string{"high", "max"}, Default: "high",
		RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayReasoningContent,
	},
	"glm-5.3": {
		Supported: true, Adjustable: true, Levels: []string{"low", "high", "max"}, Default: "high",
		RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayReasoningContent,
	},
	"glm-5.3-flash": {
		Supported: true, Adjustable: true, Levels: []string{"low", "high", "max"}, Default: "high",
		RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayReasoningContent,
	},
	"kimi-k2.5": {
		Supported: true, Adjustable: true, Levels: []string{"off", "on"}, Default: "on",
		RequestFormat: ThinkingRequestObject, ReplayFormat: ThinkingReplayReasoningContent,
	},
	"kimi-k2.6": {
		Supported: true, Adjustable: true, Levels: []string{"off", "on"}, Default: "on",
		RequestFormat: ThinkingRequestObject, ReplayFormat: ThinkingReplayReasoningContent,
	},
	// Kimi K3 only advertises the max reasoning tier, so present it as an
	// always-on state instead of a selector with a single invalid alternative.
	"kimi-k3": {
		Supported: true, AlwaysOn: true, Levels: []string{"max"}, Default: "max",
		RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayReasoningContent,
	},
	"hy3": {
		Supported: true, Adjustable: true, Levels: []string{"none", "low", "high"}, Default: "none",
		RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayReasoningContent,
	},
	"hy3-preview": {
		Supported: true, Adjustable: true, Levels: []string{"none", "low", "high"}, Default: "high",
		RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayReasoningContent,
	},
	"hy4-preview": {
		Supported: true, Adjustable: true, Levels: []string{"none", "high"}, Default: "high",
		RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayReasoningContent,
	},
	// Responses-route models accept a reasoning object whose effort is the only
	// knob qcode exposes. Effort sets are model-specific and were verified
	// against the live endpoint on 2026-09-16. Muse Spark 1.3 lists "max" in
	// some upstream error text but rejects it, so it stays hidden.
	"gpt-6.1-sol": {
		Supported: true, Adjustable: true, Levels: []string{"low", "medium", "high", "xhigh", "max", "ultra"},
		RequestFormat: ThinkingRequestResponsesReasoning, ReplayFormat: ThinkingReplayReasoningDetails,
	},
	"gpt-6.2-sol": {
		Supported: true, Adjustable: true, Levels: []string{"low", "medium", "high", "xhigh", "max", "ultra"},
		RequestFormat: ThinkingRequestResponsesReasoning, ReplayFormat: ThinkingReplayReasoningDetails,
	},
	"gpt-5.6-luna": {
		Supported: true, Adjustable: true, Levels: []string{"none", "low", "medium", "high", "xhigh", "max"}, Default: "medium",
		RequestFormat: ThinkingRequestResponsesReasoning, ReplayFormat: ThinkingReplayReasoningDetails,
	},
	"grok-4.6": {
		Supported: true, Adjustable: true, Levels: []string{"minimal", "low", "medium", "high", "xhigh"},
		RequestFormat: ThinkingRequestResponsesReasoning, ReplayFormat: ThinkingReplayReasoningDetails,
	},
	"muse-spark-1.2-contributor": {
		Supported: true, Adjustable: true, Levels: []string{"minimal", "low", "medium", "high", "xhigh"}, Default: "high",
		RequestFormat: ThinkingRequestResponsesReasoning, ReplayFormat: ThinkingReplayReasoningDetails,
	},
	"muse-spark-1.3-contributor": {
		Supported: true, Adjustable: true, Levels: []string{"minimal", "low", "medium", "high", "xhigh"}, Default: "high",
		RequestFormat: ThinkingRequestResponsesReasoning, ReplayFormat: ThinkingReplayReasoningDetails,
	},
}

func (p *openAIProvider) ThinkingCapability(model string) ThinkingCapability {
	return p.thinkingCapabilityForRoute(model, p.ModelRoute(model))
}

func (p *openAIProvider) thinkingCapabilityForRoute(model, route string) ThinkingCapability {
	none := ThinkingCapability{RequestFormat: ThinkingRequestNone, ReplayFormat: ThinkingReplayNone}
	info, listed := p.catalogInfo(model)
	if info.reasoning != nil && !*info.reasoning {
		return none
	}
	if route != openCodeGoChatRoute && route != openCodeGoResponsesRoute && route != geminiNativeRoute {
		return none
	}
	if p.name == "gemini" && route != openCodeGoResponsesRoute {
		return p.geminiThinkingCapability(model)
	}
	var options ProviderModelOptions
	var hasOptions bool
	if p.modelMeta != nil && p.modelMeta.Provider == p.name && DescribeProvider(p.name).UsesModelMetadata(p.baseURL) {
		options, hasOptions = p.modelMeta.Models[model]
	}
	if len(info.options.Effort) > 0 || info.options.Toggle {
		options, hasOptions = info.options, true
	}
	var capability ThinkingCapability
	if p.name == "opencode-go" && IsOfficialOpenCodeGoEndpoint(p.baseURL) {
		capability = openCodeGoThinkingCatalog[model]
	}
	if !capability.Supported || (route == openCodeGoResponsesRoute) != (capability.RequestFormat == ThinkingRequestResponsesReasoning) {
		if !hasOptions || (p.name == "opencode-go" && !listed) {
			return none
		}
		switch {
		case route == openCodeGoResponsesRoute && len(options.Effort) > 0:
			capability = ThinkingCapability{RequestFormat: ThinkingRequestResponsesReasoning, ReplayFormat: ThinkingReplayReasoningDetails}
		case route == openCodeGoChatRoute && len(options.Effort) > 0:
			capability = ThinkingCapability{RequestFormat: ThinkingRequestReasoningEffort, ReplayFormat: ThinkingReplayReasoningContent}
		case route == openCodeGoChatRoute && options.Toggle:
			capability = ThinkingCapability{RequestFormat: ThinkingRequestObject, ReplayFormat: ThinkingReplayReasoningContent}
		default:
			return none
		}
	}
	if hasOptions {
		return syncedThinkingCapability(capability, options)
	}
	capability.Levels = append([]string(nil), capability.Levels...)
	return capability
}

func syncedThinkingCapability(adapter ThinkingCapability, options ProviderModelOptions) ThinkingCapability {
	choices := []string(nil)
	if adapter.RequestFormat == ThinkingRequestObject {
		if options.Toggle {
			choices = []string{"off", "on"}
		}
	} else {
		choices = append([]string(nil), options.Effort...)
	}
	if len(choices) == 0 {
		adapter.Levels = nil
		adapter.Default = ""
		adapter.Adjustable = false
		if adapter.AlwaysOn {
			// The model remains a fixed reasoning model, but no selector value is
			// inferred when Models.dev lists no caller-controlled option.
			adapter.Supported = true
		} else {
			adapter.Supported = false
			adapter.AlwaysOn = false
		}
		return adapter
	}
	adapter.Levels = choices
	adapter.Supported = true
	adapter.AlwaysOn = len(choices) == 1
	adapter.Adjustable = len(choices) > 1
	if containsChoice(choices, adapter.Default) {
		return adapter
	}
	if adapter.AlwaysOn {
		adapter.Default = choices[0]
	} else {
		adapter.Default = ""
	}
	return adapter
}

func containsChoice(choices []string, choice string) bool {
	for _, candidate := range choices {
		if candidate == choice {
			return true
		}
	}
	return false
}

func validThinkingLevel(capability ThinkingCapability, level string) bool {
	for _, candidate := range capability.Levels {
		if level == candidate {
			return true
		}
	}
	return false
}

// thinkingFields resolves the single optional request encoding. Off is a
// thinking-object setting even for models that use reasoning_effort for their
// enabled tiers; this prevents sending mutually exclusive fields together.
func thinkingFields(capability ThinkingCapability, level string) map[string]any {
	level = strings.ToLower(strings.TrimSpace(level))
	if level == "" || (!capability.Adjustable && !capability.AlwaysOn) || !validThinkingLevel(capability, level) {
		return nil
	}
	if capability.RequestFormat == ThinkingRequestOllamaThink {
		if level == "off" {
			return map[string]any{"think": false}
		}
		if level == "on" {
			return map[string]any{"think": true}
		}
		return map[string]any{"think": level}
	}
	// Responses models pass the wire-native effort through directly, including
	// "none" when the model supports disabling reasoning. Request an automatic
	// summary for enabled reasoning so the Responses reasoning-summary stream is
	// available to qcode's thinking view.
	if capability.RequestFormat == ThinkingRequestResponsesReasoning {
		reasoning := map[string]any{"effort": level}
		if level != "none" {
			reasoning["summary"] = "auto"
		}
		return map[string]any{"reasoning": reasoning}
	}
	if level == "off" {
		return map[string]any{"thinking": map[string]any{"type": "disabled"}}
	}
	if capability.RequestFormat == ThinkingRequestObject {
		return map[string]any{"thinking": map[string]any{"type": "enabled"}}
	}
	if capability.RequestFormat == ThinkingRequestReasoningEffort {
		return map[string]any{"reasoning_effort": level}
	}
	return nil
}
