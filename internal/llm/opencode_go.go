package llm

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

const openCodeGoBaseURL = "https://opencode.ai/zen/go/v1"

const (
	openCodeGoChatRoute      = "chat/completions"
	openCodeGoMessagesRoute  = "messages"
	openCodeGoResponsesRoute = "responses"
)

// Compatibility defaults for legacy proxies that do not publish protocol metadata.
// A model's advertised protocol always takes precedence.
// Keep routing separate from thinking capabilities: the same model catalog can
// say both how a request is encoded and whether qcode has an adapter for it.
// Source: OpenCode Go model table, checked 2026-09-12.
var legacyOpenCodeModelRoutes = map[string]string{
	"gpt-6.1-sol":                openCodeGoResponsesRoute,
	"gpt-6.2-sol":                openCodeGoResponsesRoute,
	"gpt-5.6-luna":               openCodeGoResponsesRoute,
	"grok-4.6":                   openCodeGoResponsesRoute,
	"minimax-m2.5":               openCodeGoMessagesRoute,
	"minimax-m2.7":               openCodeGoMessagesRoute,
	"minimax-m3":                 openCodeGoMessagesRoute,
	"muse-spark-1.2-contributor": openCodeGoResponsesRoute,
	"muse-spark-1.3-contributor": openCodeGoResponsesRoute,
	"qwen3.5-plus":               openCodeGoMessagesRoute,
	"qwen3.6-plus":               openCodeGoMessagesRoute,
	"qwen3.7-max":                openCodeGoMessagesRoute,
	"qwen3.7-plus":               openCodeGoMessagesRoute,
	"qwen3.8-flash":              openCodeGoMessagesRoute,
	"qwen3.8-max":                openCodeGoMessagesRoute,
}

// legacyOpenCodeRoute supplies the legacy fallback when no catalog entry is available.
func legacyOpenCodeRoute(model string) string {
	if route, ok := legacyOpenCodeModelRoutes[model]; ok {
		return route
	}
	return openCodeGoChatRoute
}

type openCodeRoutes struct {
	models  map[string]string
	expires time.Time
}

func (p *openAIProvider) readOpenCodeModels(r io.Reader) ([]string, error) {
	var catalog struct {
		Data []struct {
			ID         string                     `json:"id"`
			API        map[string]json.RawMessage `json:"api"`
			Modalities struct {
				Output []string `json:"output"`
			} `json:"modalities"`
		} `json:"data"`
	}
	if err := json.NewDecoder(r).Decode(&catalog); err != nil {
		return nil, fmt.Errorf("decode OpenCode Go catalog: %w", err)
	}
	if catalog.Data == nil {
		return nil, fmt.Errorf("OpenCode Go catalog is missing data")
	}
	routes := make(map[string]string, len(catalog.Data))
	models := make([]string, 0, len(catalog.Data))
	for _, m := range catalog.Data {
		if m.ID == "" {
			continue
		}
		route := advertisedOpenCodeRoute(m.ID, m.API, m.Modalities.Output)
		routes[m.ID] = route
		if route != "" {
			models = append(models, m.ID)
		}
	}
	p.routes.Store(&openCodeRoutes{models: routes, expires: time.Now().Add(time.Hour)})
	return models, nil
}

func advertisedOpenCodeRoute(id string, api map[string]json.RawMessage, output []string) string {
	if len(output) > 0 && !slices.Contains(output, "text") {
		return ""
	}
	if len(api) == 0 {
		return legacyOpenCodeRoute(id)
	}
	// Prefer native Responses, then Chat Completions, then Messages when
	// more than one is advertised. Other text protocols can use Go's chat translation.
	for _, protocol := range []string{"responses", "chat-completions", "messages"} {
		if _, ok := api[protocol]; ok {
			if protocol == "chat-completions" {
				return openCodeGoChatRoute
			}
			return protocol
		}
	}
	if _, ok := api["embeddings"]; ok && len(output) == 0 {
		return ""
	}
	if _, ok := api["systemone"]; ok && len(output) == 0 {
		return ""
	}
	return openCodeGoChatRoute
}

// ModelRoute is a local lookup for selectors and diagnostics. Complete also
// discovers routes on first use, including runs that never opened a selector.
func (p *openAIProvider) ModelRoute(model string) string {
	if p.name != "opencode-go" {
		return ""
	}
	if table := p.routes.Load(); table != nil {
		if route, ok := table.models[model]; ok {
			return route
		}
	}
	return legacyOpenCodeRoute(model)
}

func (p *openAIProvider) resolveOpenCodeRoute(ctx context.Context, model string) (string, error) {
	if !p.routes.Load().fresh() {
		p.routeRefresh.Lock()
		defer p.routeRefresh.Unlock()
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if table := p.routes.Load(); !table.fresh() {
			lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			if _, err := p.fetchModels(lookupCtx); err != nil {
				if ctx.Err() != nil {
					return "", ctx.Err()
				}
				// Retain the previous catalog during a discovery outage. Older
				// custom proxies can also serve inference without a catalog.
				var previous map[string]string
				if table != nil {
					previous = table.models
				}
				if _, known := previous[model]; !known && IsOfficialOpenCodeGoEndpoint(p.baseURL) {
					return "", fmt.Errorf("discover OpenCode Go model protocol: %w", err)
				}
				p.routes.Store(&openCodeRoutes{models: previous, expires: time.Now().Add(time.Minute)})
			}
		}
	}
	route := p.ModelRoute(model)
	if route == "" {
		return "", fmt.Errorf("OpenCode Go model %q does not produce text", model)
	}
	return route, nil
}

func (t *openCodeRoutes) fresh() bool {
	return t != nil && time.Now().Before(t.expires)
}

func init() {
	registerProvider(ProviderDescriptor{
		Kind: "opencode-go", DisplayName: "OpenCode Go", DefaultEndpoint: openCodeGoBaseURL, SetupOrder: 4,
		Auth: ProviderAuthAPIKey, OfficialEndpoint: IsOfficialOpenCodeGoEndpoint,
		apiKeyHint: "QCODE_API_KEY, or a launch API-key override",
	}, newOpenCodeGo)
}

// newOpenCodeGo configures the OpenCode Go gateway. OpenCode asks
// third-party agents to identify themselves, so these
// requests use a narrow qcode-specific User-Agent instead of a browser value.
func newOpenCodeGo(config Config) (Provider, error) {
	sessionID, err := newOpenCodeSessionID()
	if err != nil {
		return nil, fmt.Errorf("create OpenCode Go session ID: %w", err)
	}
	provider, err := newOpenAICompatible(config, openCodeGoBaseURL, "opencode-go", "qcode", sessionID)
	if err != nil {
		return nil, err
	}
	provider.(*openAIProvider).modelMeta = config.ModelMeta
	return provider, nil
}

// IsOfficialOpenCodeGoEndpoint reports whether baseURL selects OpenCode Go's
// built-in endpoint. An empty URL means the built-in endpoint will be used.
func IsOfficialOpenCodeGoEndpoint(baseURL string) bool {
	baseURL = strings.TrimRight(baseURL, "/")
	return baseURL == "" || baseURL == openCodeGoBaseURL || baseURL == "https://opencode.ai/inference/go/v1"
}

func (p *openAIProvider) ValidateModel(model string) error {
	if p.name != "opencode-go" {
		return nil
	}
	return nil
}

// newOpenCodeSessionID returns a UUIDv4 which is stable for the lifetime of a
// provider instance. OpenCode Go uses it to keep related requests on the same
// backend and requires the x-opencode-session header to be present.
func newOpenCodeSessionID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	hexID := hex.EncodeToString(id[:])
	return hexID[0:8] + "-" + hexID[8:12] + "-" + hexID[12:16] + "-" + hexID[16:20] + "-" + hexID[20:32], nil
}
