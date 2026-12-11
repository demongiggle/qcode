package llm

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"qcode/internal/chatgptoauth"
)

// ProviderAuth also determines which credentials qcode setup prompts for.
type ProviderAuth uint8

const (
	ProviderAuthNone ProviderAuth = iota
	ProviderAuthAPIKey
	ProviderAuthOAuth
)

// ProviderDescriptor describes a built-in provider independently of its
// configured profile name.
type ProviderDescriptor struct {
	Kind, DisplayName, DefaultEndpoint string
	Auth                               ProviderAuth
	SetupOrder                         int // Zero excludes the provider from setup.
	// NormalizeEndpoint validates endpoints with provider-specific restrictions.
	// It runs before a credential can be used.
	NormalizeEndpoint func(string) (string, error)
	// UseProfileEndpoint prevents restored or inherited routes from overriding
	// a destination chosen by the current profile or launch options.
	UseProfileEndpoint bool
	// OfficialEndpoint identifies routes that require a key and load Models.dev
	// metadata. An API-key provider without this predicate always requires a key.
	OfficialEndpoint func(string) bool

	apiKeyHint string
}

func registerProvider(descriptor ProviderDescriptor, factory Factory) {
	registryMu.Lock()
	defer registryMu.Unlock()
	registry[descriptor.Kind] = providerRegistration{factory: factory, descriptor: descriptor}
}

// DescribeProvider gives extensions without built-in metadata their registry
// name as a display label and leaves their connection settings to the factory.
func DescribeProvider(kind string) ProviderDescriptor {
	registryMu.RLock()
	defer registryMu.RUnlock()
	descriptor := registry[kind].descriptor
	if descriptor.Kind == "" {
		return ProviderDescriptor{Kind: kind, DisplayName: kind}
	}
	return descriptor
}

func SetupProviderKinds() []string {
	registryMu.RLock()
	defer registryMu.RUnlock()
	var providers []ProviderDescriptor
	for _, entry := range registry {
		if entry.descriptor.SetupOrder > 0 {
			providers = append(providers, entry.descriptor)
		}
	}
	sort.Slice(providers, func(i, j int) bool {
		if providers[i].SetupOrder == providers[j].SetupOrder {
			return providers[i].Kind < providers[j].Kind
		}
		return providers[i].SetupOrder < providers[j].SetupOrder
	})
	kinds := make([]string, len(providers))
	for i, provider := range providers {
		kinds[i] = provider.Kind
	}
	return kinds
}

// ModelRouteFor returns the protocol for the configured provider instance
// using its last discovered catalog. It does not perform network I/O.
func ModelRouteFor(provider any, model string) string {
	if router, ok := provider.(interface{ ModelRoute(string) string }); ok {
		return router.ModelRoute(model)
	}
	return ""
}

func ProviderRouteChanged(provider any, oldModel, newModel string) bool {
	return oldModel != "" && oldModel != newModel && ModelRouteFor(provider, oldModel) != ModelRouteFor(provider, newModel)
}

func (d ProviderDescriptor) UsesModelMetadata(endpoint string) bool {
	return d.OfficialEndpoint != nil && d.OfficialEndpoint(endpoint)
}

type ProviderResolutionMode uint8

const (
	ProviderOffline ProviderResolutionMode = iota
	ProviderPrepare
)

// ResolveConnection applies the same endpoint and credential policy in setup
// availability checks and provider construction. Offline mode only inspects
// local credentials. Prepare can refresh OAuth before model discovery. The result is the endpoint to
// record in checkpoints. Provider factories still receive the configured URL.
func (d ProviderDescriptor) ResolveConnection(ctx context.Context, cfg Config, mode ProviderResolutionMode) (string, error) {
	name := cfg.InstanceName
	if name == "" {
		name = d.Kind
	}
	endpoint := cfg.BaseURL
	if d.NormalizeEndpoint != nil {
		var err error
		endpoint, err = d.NormalizeEndpoint(endpoint)
		if err != nil {
			return "", err
		}
	}
	switch d.Auth {
	case ProviderAuthAPIKey:
		if d.OfficialEndpoint == nil && strings.TrimSpace(cfg.APIKey) == "" {
			return "", fmt.Errorf("provider %s requires an API key: use `qcode setup`, [providers.%s].api_key_path, %s", name, name, d.apiKeyHint)
		}
		if d.UsesModelMetadata(endpoint) && cfg.APIKey == "" {
			return endpoint, fmt.Errorf("provider %s (%s) requires an API key: set [providers.%s].api_key_path (preferred), %s", name, d.Kind, name, d.apiKeyHint)
		}
	case ProviderAuthOAuth:
		if cfg.APIKey != "" {
			return endpoint, fmt.Errorf("provider %s (chatgpt) uses ChatGPT OAuth configured in qcode setup; clear api-key", name)
		}
		if mode == ProviderOffline {
			return endpoint, checkChatGPTOAuth(cfg.ChatGPTOAuthPath)
		}
		return endpoint, prepareChatGPTOAuth(ctx, cfg)
	}
	return endpoint, nil
}

func checkChatGPTOAuth(path string) error {
	tokens, err := chatgptoauth.Load(path)
	if err != nil {
		return fmt.Errorf("run `qcode setup` and configure ChatGPT credentials")
	}
	if tokens.RefreshToken == "" && tokens.NeedsRefresh(time.Now()) {
		return fmt.Errorf("chatgpt token expired and no refresh token; re-authenticate with ChatGPT in `qcode setup`")
	}
	if tokens.AccessToken == "" {
		return fmt.Errorf("run `qcode setup` and configure ChatGPT credentials")
	}
	return nil
}

func prepareChatGPTOAuth(ctx context.Context, cfg Config) error {
	client := cfg.HTTP
	if client == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		if cfg.InsecureSkipVerify {
			transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // Explicit user opt-out.
		}
		client = &http.Client{Timeout: 30 * time.Second, Transport: transport}
	}
	authCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := chatgptoauth.GetValidTokensWithSecrets(authCtx, client, cfg.ChatGPTOAuthPath, cfg.RegisterSecrets)
	return err
}
