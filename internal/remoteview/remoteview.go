// Package remoteview defines the neutral presentation contract shared between
// internal/tui and internal/remote.
//
// qcode's browser remote control is intentionally a TUI mirror: a live terminal
// presentation provider (internal/tui.UI) produces transport-safe snapshots,
// selector catalogs, export documents, and refresh signals, while
// internal/remote serves them over HTTP/SSE without importing internal/tui.
package remoteview

import (
	"context"
	"errors"
	"time"

	"qcode/internal/session"
)

var (
	// ErrExportUsage indicates an unsupported export mode or obsolete output-path argument.
	ErrExportUsage = errors.New("Usage: /export [pretty|raw|debug] (output filenames are generated automatically)")
	// ErrInvalidAgentSettings indicates a malformed or empty remote agent settings update.
	ErrInvalidAgentSettings = errors.New("invalid agent settings")
	// ErrSessionChanged indicates the live session was replaced while a settings update ran.
	ErrSessionChanged = errors.New("the live session changed")
)

// CompactRow references the corresponding detailed line. Label replaces the
// line for a collapsed action and otherwise the browser reuses its text.
type CompactRow struct {
	Index     int    `json:"index"`
	Label     string `json:"label,omitempty"`
	Tone      string `json:"tone,omitempty"`
	SubAction bool   `json:"sub_action,omitempty"`
}

// AgentView is a transport-safe snapshot of one agent tab.
type AgentView struct {
	Cwd           string                 `json:"cwd,omitempty"`
	StatusBar     string                 `json:"status_bar,omitempty"`
	ID            string                 `json:"id"`
	Name          string                 `json:"name"`
	Provider      string                 `json:"provider,omitempty"`
	Model         string                 `json:"model,omitempty"`
	Status        string                 `json:"status"`
	Lines         []string               `json:"lines"`
	BaseID        uint64                 `json:"base_id,omitempty"`
	CompactRows   *[]CompactRow          `json:"compact_rows,omitempty"`
	LiveAction    string                 `json:"live_action,omitempty"`
	LiveTone      string                 `json:"live_tone,omitempty"`
	QueuedPrompts []session.QueuedPrompt `json:"queued_prompts,omitempty"`
	LatestPrompt  string                 `json:"latest_prompt,omitempty"`
}

// Presentation is the full TUI-mirrored snapshot rendered by browser clients.
type Presentation struct {
	PendingInputs    map[string][]session.QueuedPrompt `json:"pending_inputs,omitempty"`
	SteeringEvents   []session.SteeringEvent           `json:"steering_events,omitempty"`
	Sequence         uint64                            `json:"sequence"`
	Active           string                            `json:"active"`
	StatusBar        string                            `json:"status_bar"`
	PromptColor      string                            `json:"prompt_color,omitempty"`
	PromptMarker     string                            `json:"prompt_marker,omitempty"`
	PromptBackground string                            `json:"prompt_background,omitempty"`
	Views            []AgentView                       `json:"views"`
	Agents           []session.Summary                 `json:"agents"`
	Interactions     []session.Interaction             `json:"interactions,omitempty"`
}

// Catalog contains the read-only selector data needed by the browser UI.
// It mirrors existing TUI runtime state without mutating it.
type Catalog struct {
	DeferredThinking bool                     `json:"deferred_thinking,omitempty"`
	Models           []string                 `json:"models"`
	Thinking         map[string]ThinkingState `json:"thinking"`
	Tools            []ToolState              `json:"tools"`
	Skills           []SkillState             `json:"skills"`
	Sessions         []SessionState           `json:"sessions"`
}

// ToolState describes whether one tool is enabled for an agent.
type ToolState struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

// ThinkingState contains the selectable thinking levels for one model.
// Models without an adjustable thinking capability are omitted.
type ThinkingState struct {
	Levels  []string `json:"levels"`
	Current string   `json:"current,omitempty"`
}

// SkillState describes one selectable skill in the remote catalog.
type SkillState struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Selected    bool   `json:"selected"`
	Always      bool   `json:"always,omitempty"`
	Autoload    bool   `json:"autoload,omitempty"`
	SizeBytes   int    `json:"size_bytes,omitempty"`
}

// SessionState exposes every saved session in the same order as the TUI.
type SessionState struct {
	ID         string    `json:"id"`
	Preview    string    `json:"preview"`
	Created    time.Time `json:"created,omitempty"`
	Saved      time.Time `json:"saved,omitempty"`
	Left       time.Time `json:"left,omitempty"`
	Recency    time.Time `json:"recency,omitempty"`
	Current    bool      `json:"current,omitempty"`
	Busy       bool      `json:"busy,omitempty"`
	Problem    string    `json:"problem,omitempty"`
	AgentCount int       `json:"agent_count"`
}

// AgentSettings is the JSON payload for updating one remote-targeted agent.
type AgentSettings struct {
	Model    string          `json:"model,omitempty"`
	Thinking string          `json:"thinking,omitempty"`
	Tools    map[string]bool `json:"tools,omitempty"`
	Skills   []string        `json:"skills,omitempty"`
}

// ExportDocument is shared by workspace saves and browser downloads.
type ExportDocument struct {
	Filename string
	Data     []byte
}

// Login describes a terminal-issued remote browser login URL.
type Login struct {
	URL        string
	ExpiresAt  time.Time
	OpenAccess bool
}

// Mode selects how the browser-facing listener is exposed.
type Mode string

const (
	ModePureWeb     Mode = "pure-web"
	ModePureWebOpen Mode = "pure-web-open"
	ModeTailscale   Mode = "tailscale"
)

// Status is the current browser remote-control lifecycle state.
type Status struct {
	Running     bool
	Mode        Mode
	URL         string
	Connections int
}

// Network is a LAN IPv4 address available for a Pure Web listener.
type Network struct {
	Name    string
	Address string
	Subnet  string
}

// Provider is the presentation contract mirrored by internal/remote.
type Provider interface {
	RemotePresentation() Presentation
	RemoteCatalog(context.Context) Catalog
	SubscribePresentation(context.Context) <-chan struct{}
	SubmitRemote(actor, line string) error
	ResolveRemoteInteraction(actor, id string, value []byte) error
	GenerateExport(mode string) (ExportDocument, error)
}

// AgentSettingsProvider is an optional Provider extension for per-agent
// model, thinking, tool, and skill discovery and updates.
type AgentSettingsProvider interface {
	RemoteAgentCatalogForModel(ctx context.Context, id, model string) (Catalog, error)
	ConfigureRemoteAgent(ctx context.Context, id string, settings AgentSettings) error
}

// PromptProvider is an optional Provider extension for structured busy-agent
// prompt steering, queueing, and pending-input cancellation.
type PromptProvider interface {
	SubmitRemotePrompt(actor string, input session.PromptSubmission) (session.Submission, error)
	CancelRemoteInput(agentID, promptID string) error
}

// ActiveCanceller is an optional Provider extension for cancelling an active task.
type ActiveCanceller interface {
	CancelRemoteActive(agentID, observedTaskID string) error
}

// ConnectionLogger is an optional Provider extension notified when browser
// event streams connect or disconnect.
type ConnectionLogger interface {
	RemoteConnection(actor string, connected bool)
}

// RequestLogger is an optional Provider extension notified when a remote HTTP
// request is rejected before reaching API handlers.
type RequestLogger interface {
	RemoteRequestRejected(method, path, reason string)
}

// Redactor is an optional Provider extension that applies the host's remote
// redaction policy to actor identifiers and error responses.
type Redactor interface {
	RedactRemote(text string) string
}

// Service is the lifecycle contract implemented by internal/remote.Manager and
// driven by the terminal's /remote commands.
type Service interface {
	Networks() ([]Network, error)
	Start(ctx context.Context, mode Mode, address string) (Status, error)
	IssueLogin(ctx context.Context) (Login, error)
	LoginState() string
	Stop() error
	Status() Status
}
