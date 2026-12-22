// Package remote serves qcode's browser remote-control HTTP and SSE interface.
//
// Remote control is a TUI mirror: Manager reads transport-safe snapshots,
// selector catalogs, export documents, and refresh notifications through the
// neutral internal/remoteview contract implemented by internal/tui.UI, without
// importing internal/tui directly.
package remote

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"mime"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"qcode/internal/agent"
	"qcode/internal/llm"
	"qcode/internal/redaction"
	"qcode/internal/remoteview"
	"qcode/internal/session"
)

const identityHeader = "Tailscale-User-Login"

var _ remoteview.Service = (*Manager)(nil)

type Manager struct {
	ui remoteview.Provider

	lifecycleMu sync.Mutex
	mu          sync.Mutex
	server      *http.Server
	listener    net.Listener
	serve       *exec.Cmd
	serveDone   chan struct{}
	mode        remoteview.Mode
	command     string
	ip          string
	url         string
	clients     int
	auth        *authStore
}

func New(ui remoteview.Provider) *Manager { return &Manager{ui: ui, auth: newAuthStore()} }

func (m *Manager) Start(ctx context.Context, mode remoteview.Mode, address string) (remoteview.Status, error) {
	if mode != remoteview.ModePureWeb && mode != remoteview.ModePureWebOpen && mode != remoteview.ModeTailscale {
		return remoteview.Status{}, fmt.Errorf("unsupported remote mode %q", mode)
	}
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()
	m.mu.Lock()
	if m.server != nil {
		status := m.statusLocked()
		m.mu.Unlock()
		return status, nil
	}
	m.mu.Unlock()

	listenAddress := "127.0.0.1:0"
	publicURL := ""
	publicIP := ""
	if mode != remoteview.ModeTailscale {
		var err error
		publicIP, err = selectedLANIPv4(address)
		if err != nil {
			return remoteview.Status{}, err
		}
		listenAddress = "0.0.0.0:0"
	}
	listener, err := net.Listen("tcp", listenAddress)
	if err != nil {
		return remoteview.Status{}, fmt.Errorf("listen for remote control: %w", err)
	}
	if mode != remoteview.ModeTailscale {
		publicURL = "http://" + net.JoinHostPort(publicIP, fmt.Sprintf("%d", listener.Addr().(*net.TCPAddr).Port))
	}
	if mode == remoteview.ModeTailscale {
		return m.startTailscale(ctx, listener)
	}
	return m.startPureWeb(listener, publicURL, mode)
}

// Networks returns the active, non-loopback IPv4 interfaces usable by Pure
// Web. Subnet is included so the terminal can make multi-homed selection clear.
func (m *Manager) Networks() ([]remoteview.Network, error) { return lanNetworks() }

func (m *Manager) startPureWeb(listener net.Listener, publicURL string, mode remoteview.Mode) (remoteview.Status, error) {
	auth := newAuthStore(mode)
	server := &http.Server{Handler: m.routesWithAuth(auth), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second}
	m.mu.Lock()
	if m.server != nil {
		status := m.statusLocked()
		m.mu.Unlock()
		auth.close()
		_ = server.Close()
		_ = listener.Close()
		return status, nil
	}
	if m.auth != nil {
		m.auth.close()
	}
	m.auth = auth
	m.server, m.listener, m.mode, m.url = server, listener, mode, publicURL
	status := m.statusLocked()
	m.mu.Unlock()
	go func() {
		_ = server.Serve(listener)
		m.mu.Lock()
		if m.server == server {
			auth.close()
			m.server, m.listener, m.mode, m.url = nil, nil, "", ""
		}
		m.mu.Unlock()
	}()
	return status, nil
}

func (m *Manager) startTailscale(ctx context.Context, listener net.Listener) (remoteview.Status, error) {
	dnsName, tailscaleIP, err := tailscaleEndpoint(ctx)
	if err != nil {
		_ = listener.Close()
		return remoteview.Status{}, err
	}
	id, err := randomID()
	if err != nil {
		_ = listener.Close()
		return remoteview.Status{}, err
	}
	prefix := "/qcode/" + id
	auth := newAuthStore(remoteview.ModeTailscale)
	started := false
	defer func() {
		if !started {
			auth.close()
		}
	}()
	server := &http.Server{Handler: m.routesWithAuth(auth, prefix), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second}
	go func() { _ = server.Serve(listener) }()
	target := "http://" + listener.Addr().String()
	var cmd *exec.Cmd
	var port int
	for attempt := range 34 {
		port = tailscaleHTTPSPort(attempt)
		for retry := range 3 {
			cmd, err = startTailscaleServe(ctx, port, prefix, target)
			if !tailscaleConfigChanged(err) || retry == 2 {
				break
			}
			select {
			case <-ctx.Done():
				_ = server.Close()
				_ = listener.Close()
				return remoteview.Status{}, ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
		if err == nil {
			break
		}
		if !tailscalePortOccupied(err, port) {
			_ = server.Close()
			_ = listener.Close()
			return remoteview.Status{}, annotateTailscaleError(err)
		}
	}
	if err != nil {
		_ = server.Close()
		_ = listener.Close()
		return remoteview.Status{}, errors.New("no available Tailscale HTTPS port for remote control (tried 443, 8443, and 10000-10031)")
	}

	url := remoteURL(dnsName, prefix, port)
	m.mu.Lock()
	if m.server != nil {
		status := m.statusLocked()
		m.mu.Unlock()
		_ = cmd.Process.Signal(os.Interrupt)
		_ = cmd.Wait()
		_ = server.Close()
		_ = listener.Close()
		return status, nil
	}
	done := make(chan struct{})
	if m.auth != nil {
		m.auth.close()
	}
	m.auth = auth
	started = true
	m.server, m.listener, m.serve, m.serveDone, m.mode, m.command, m.ip, m.url = server, listener, cmd, done, remoteview.ModeTailscale, strings.Join(cmd.Args, " "), tailscaleIP, url
	status := m.statusLocked()
	m.mu.Unlock()
	go func() {
		defer close(done)
		_ = cmd.Wait()
		m.mu.Lock()
		if m.serve == cmd {
			auth.close()
			staleServer, staleListener := m.server, m.listener
			m.serve = nil
			m.server, m.listener, m.serveDone, m.mode, m.command, m.ip, m.url = nil, nil, nil, "", "", "", ""
			m.mu.Unlock()
			_ = staleServer.Close()
			_ = staleListener.Close()
			return
		}
		m.mu.Unlock()
	}()
	return status, nil
}

func tailscaleHTTPSPort(attempt int) int {
	switch attempt {
	case 0:
		return 443
	case 1:
		return 8443
	default:
		return 10000 + attempt - 2
	}
}

func tailscalePortOccupied(err error, port int) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), fmt.Sprintf("listener already exists for port %d", port))
}

func tailscaleConfigChanged(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "another client is changing the serve config")
}

func startTailscaleServe(ctx context.Context, port int, prefix, target string) (*exec.Cmd, error) {
	cmd := exec.CommandContext(ctx, "tailscale", "serve", fmt.Sprintf("--https=%d", port), "--set-path="+prefix, target)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start tailscale serve: %w", err)
	}
	ready := make(chan error, 1)
	go watchServeOutput(stdout, ready)
	select {
	case err := <-ready:
		if err != nil {
			_ = cmd.Process.Kill()
			_, _ = io.Copy(io.Discard, stdout)
			_ = cmd.Wait()
			return nil, err
		}
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, errors.New("tailscale serve did not become ready; run `tailscale serve` once to complete HTTPS setup")
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, ctx.Err()
	}
	return cmd, nil
}

func selectedLANIPv4(selected string) (string, error) {
	networks, err := lanNetworks()
	if err != nil {
		return "", err
	}
	for _, network := range networks {
		if selected == "" || network.Address == selected {
			return network.Address, nil
		}
	}
	if selected != "" {
		return "", fmt.Errorf("%q is not an active LAN IPv4 address", selected)
	}
	return "", errors.New("Pure Web needs an active LAN IPv4 address")
}

func lanNetworks() ([]remoteview.Network, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("list network interfaces: %w", err)
	}
	var networks []remoteview.Network
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			ip, subnet, err := net.ParseCIDR(address.String())
			if err != nil || ip.To4() == nil || ip.IsLinkLocalUnicast() {
				continue
			}
			networks = append(networks, remoteview.Network{Name: iface.Name, Address: ip.String(), Subnet: subnet.String()})
		}
	}
	return networks, nil
}

// remoteURL is the browser-facing address for the Serve mount. The web page
// sets its own base URL so relative API paths work without a trailing slash.
func remoteURL(dnsName, prefix string, port int) string {
	host := strings.TrimSuffix(dnsName, ".")
	if port != 443 {
		host = net.JoinHostPort(host, fmt.Sprintf("%d", port))
	}
	return "https://" + host + prefix
}

func watchServeOutput(reader io.Reader, ready chan<- error) {
	scanner := bufio.NewScanner(reader)
	var lines []string
	for scanner.Scan() {
		line := scanner.Text()
		lines = append(lines, line)
		if strings.Contains(line, "Available within your tailnet") {
			ready <- nil
			return
		}
	}
	message := strings.TrimSpace(strings.Join(lines, "\n"))
	if message == "" {
		message = "tailscale serve exited before becoming ready"
	}
	ready <- errors.New(message)
}

func tailscaleEndpoint(ctx context.Context) (string, string, error) {
	command := exec.CommandContext(ctx, "tailscale", "status", "--json")
	output, err := command.CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(output))
		if detail == "" {
			detail = err.Error()
		}
		return "", "", fmt.Errorf("tailscale is unavailable or disconnected: %w", annotateTailscaleError(errors.New(detail)))
	}
	var status struct {
		BackendState string
		Self         struct {
			DNSName      string
			TailscaleIPs []string
		}
	}
	if err := json.Unmarshal(output, &status); err != nil {
		return "", "", fmt.Errorf("decode tailscale status: %w", err)
	}
	if status.BackendState != "Running" {
		return "", "", fmt.Errorf("tailscale is not connected (state %q)", status.BackendState)
	}
	if status.Self.DNSName == "" {
		return "", "", errors.New("tailscale status did not report a MagicDNS name")
	}
	for _, ip := range status.Self.TailscaleIPs {
		if !strings.Contains(ip, ":") {
			return status.Self.DNSName, ip, nil
		}
	}
	return status.Self.DNSName, "", nil
}

const tailscaleOperatorHint = "Tailscale needs permission to enable remote control. Run `sudo tailscale set --operator=$USER` once, then retry `/remote`."

func annotateTailscaleError(err error) error {
	if err == nil {
		return nil
	}
	message := err.Error()
	lower := strings.ToLower(message)
	if !strings.Contains(lower, "access denied") &&
		!strings.Contains(lower, "permission") &&
		!strings.Contains(lower, "not authorized") &&
		!strings.Contains(lower, "unauthorized") &&
		!strings.Contains(lower, "must be root") &&
		!strings.Contains(lower, "operator") {
		return err
	}
	return errors.New(tailscaleOperatorHint)
}

func randomID() (string, error) {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	var id strings.Builder
	id.Grow(2)
	for range 2 {
		value, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			return "", fmt.Errorf("create remote path: %w", err)
		}
		id.WriteByte(alphabet[value.Int64()])
	}
	return id.String(), nil
}

func (m *Manager) Stop() error {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()
	m.mu.Lock()
	server, listener, cmd, done := m.server, m.listener, m.serve, m.serveDone
	if m.auth != nil {
		m.auth.close()
	}
	m.server, m.listener, m.serve, m.serveDone, m.mode, m.command, m.ip, m.url = nil, nil, nil, nil, "", "", "", ""
	m.mu.Unlock()
	if server == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = server.Shutdown(ctx)
	if listener != nil {
		_ = listener.Close()
	}
	if cmd != nil && cmd.Process != nil {
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			_ = cmd.Process.Kill()
		}
		if done != nil {
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
		}
	}
	return nil
}

func (m *Manager) Status() remoteview.Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statusLocked()
}

func (m *Manager) statusLocked() remoteview.Status {
	return remoteview.Status{Running: m.server != nil, Mode: m.mode, URL: m.url, Connections: m.clients}
}

// ServeCommand returns the Tailscale command that backs the active remote-control session.
func (m *Manager) ServeCommand() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.command
}

// TailscaleIP returns this node's IPv4 Tailscale address while remote control is active.
func (m *Manager) TailscaleIP() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ip
}

func (m *Manager) routes(prefix ...string) http.Handler {
	m.mu.Lock()
	auth := m.auth
	m.mu.Unlock()
	return m.routesWithAuth(auth, prefix...)
}

func (m *Manager) routesWithAuth(auth *authStore, prefix ...string) http.Handler {
	base := ""
	if len(prefix) > 0 {
		base = strings.TrimSuffix(prefix[0], "/")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		m.index(w, base+"/", auth.mode)
	})
	mux.HandleFunc("POST /api/v1/login", auth.exchange)
	api := http.NewServeMux()
	api.HandleFunc("GET /api/v1/snapshot", m.snapshot)
	api.HandleFunc("GET /api/v1/catalog", m.catalog)
	api.HandleFunc("GET /api/v1/export", m.export)
	api.HandleFunc("GET /api/v1/events", m.events)
	api.HandleFunc("POST /api/v1/agents/{id}/cancel", m.cancelActive)
	api.HandleFunc("POST /api/v1/agents/{id}/settings", m.agentSettings)
	api.HandleFunc("POST /api/v1/prompts", m.prompt)
	api.HandleFunc("POST /api/v1/prompts/{id}/cancel", m.cancelPrompt)
	api.HandleFunc("POST /api/v1/actions", m.action)
	api.HandleFunc("POST /api/v1/interactions/{id}/resolve", m.resolveInteraction)
	if auth.mode == remoteview.ModePureWebOpen {
		mux.Handle("/api/v1/", api)
	} else {
		mux.Handle("/api/v1/", auth.requireSession(m, api))
	}
	handler := m.authenticate(auth.mode, mux)
	if base == "" {
		return handler
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == base {
			r = r.Clone(r.Context())
			r.URL.Path, r.URL.RawPath = "/", ""
		}
		if strings.HasPrefix(r.URL.Path, base+"/") {
			http.StripPrefix(base, handler).ServeHTTP(w, r)
			return
		}
		handler.ServeHTTP(w, r)
	})
}

func (m *Manager) authenticate(mode remoteview.Mode, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		identity := "pure-web"
		if mode == remoteview.ModePureWebOpen {
			identity = "pure-web-open"
		}
		if mode == remoteview.ModeTailscale {
			identity = strings.TrimSpace(r.Header.Get(identityHeader))
			if identity == "" {
				m.reportRejectedRequest(r, "missing Tailscale-User-Login")
				http.Error(w, "a named Tailscale user identity is required", http.StatusUnauthorized)
				return
			}
		}
		if r.Method != http.MethodGet {
			origin := r.Header.Get("Origin")
			scheme := "http"
			if mode == remoteview.ModeTailscale {
				scheme = "https"
			}
			if origin != "" && origin != scheme+"://"+r.Host {
				m.reportRejectedRequest(r, "cross-origin request")
				http.Error(w, "cross-origin request rejected", http.StatusForbidden)
				return
			}
		}
		r.Header.Set("X-Qcode-Actor", identity)
		next.ServeHTTP(w, r)
	})
}

func (m *Manager) reportRejectedRequest(r *http.Request, reason string) {
	logger, ok := m.ui.(remoteview.RequestLogger)
	if ok {
		logger.RemoteRequestRejected(r.Method, r.URL.Path, reason)
	}
}

func (m *Manager) index(w http.ResponseWriter, basePath string, mode remoteview.Mode) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob:; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'")
	w.Header().Set("Cache-Control", "no-store")
	_ = indexTemplate.Execute(w, remotePage{BasePath: basePath, AuthRequired: mode != remoteview.ModePureWebOpen})
}

func (m *Manager) snapshot(w http.ResponseWriter, r *http.Request) {
	presentation := m.ui.RemotePresentation()
	writeJSON(w, http.StatusOK, map[string]any{
		"runtime":      map[string]any{"sequence": presentation.Sequence, "agents": presentation.Agents, "interactions": presentation.Interactions, "pending_inputs": presentation.PendingInputs, "steering_events": presentation.SteeringEvents},
		"presentation": presentation, "actor": m.redact(r.Header.Get("X-Qcode-Actor")),
	})
}

func (m *Manager) catalog(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	id := r.URL.Query().Get("agent_id")
	model := r.URL.Query().Get("model")
	if id == "" {
		writeJSON(w, http.StatusOK, m.ui.RemoteCatalog(ctx))
		return
	}
	ui, ok := m.ui.(remoteview.AgentSettingsProvider)
	if !ok {
		http.Error(w, "agent catalogs are unavailable", http.StatusNotImplemented)
		return
	}
	catalog, err := ui.RemoteAgentCatalogForModel(ctx, id, model)
	if err != nil {
		http.Error(w, m.redact(err.Error()), http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, catalog)
}

func (m *Manager) agentSettings(w http.ResponseWriter, r *http.Request) {
	ui, ok := m.ui.(remoteview.AgentSettingsProvider)
	if !ok {
		http.Error(w, "agent settings are unavailable", http.StatusNotImplemented)
		return
	}
	var settings remoteview.AgentSettings
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&settings); err != nil {
		http.Error(w, "invalid agent settings", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := ui.ConfigureRemoteAgent(ctx, r.PathValue("id"), settings); err != nil {
		http.Error(w, m.redact(err.Error()), statusForAgentSettings(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func statusForAgentSettings(err error) int {
	switch {
	case errors.Is(err, session.ErrUnknownAgent), errors.Is(err, session.ErrClosedAgent):
		return http.StatusNotFound
	case errors.Is(err, session.ErrAgentBusy), errors.Is(err, agent.ErrStaleConfiguration), errors.Is(err, remoteview.ErrSessionChanged):
		return http.StatusConflict
	case errors.Is(err, remoteview.ErrInvalidAgentSettings):
		return http.StatusBadRequest
	case errors.Is(err, agent.ErrManagerClosed):
		return http.StatusServiceUnavailable
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout
	default:
		return http.StatusInternalServerError
	}
}

func (m *Manager) export(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	query := r.URL.Query()
	if len(query) > 1 || len(query["mode"]) > 1 || len(query) == 1 && !query.Has("mode") {
		http.Error(w, remoteview.ErrExportUsage.Error(), http.StatusBadRequest)
		return
	}
	document, err := m.ui.GenerateExport(query.Get("mode"))
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, remoteview.ErrExportUsage) {
			status = http.StatusBadRequest
		}
		http.Error(w, m.redact(err.Error()), status)
		return
	}
	if strings.TrimSpace(query.Get("mode")) == "debug" {
		w.Header().Set("Content-Type", "application/json")
	} else {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	}
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": document.Filename}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(document.Data)
}

func (m *Manager) action(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Line string `json:"line"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		http.Error(w, "invalid action", http.StatusBadRequest)
		return
	}
	if err := m.ui.SubmitRemote(r.Header.Get("X-Qcode-Actor"), request.Line); err != nil {
		http.Error(w, m.redact(err.Error()), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"accepted": true})
}

func (m *Manager) resolveInteraction(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Value json.RawMessage `json:"value"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || len(request.Value) == 0 || !json.Valid(request.Value) {
		http.Error(w, "invalid interaction resolution", http.StatusBadRequest)
		return
	}
	err := m.ui.ResolveRemoteInteraction(r.Header.Get("X-Qcode-Actor"), r.PathValue("id"), request.Value)
	if err != nil && strings.Contains(err.Error(), "already resolved") {
		http.Error(w, m.redact(err.Error()), http.StatusConflict)
		return
	}
	if err != nil && strings.Contains(err.Error(), "not found") {
		http.Error(w, m.redact(err.Error()), http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, m.redact(err.Error()), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"resolved": true})
}

func (m *Manager) events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	m.mu.Lock()
	m.clients++
	m.mu.Unlock()
	defer func() { m.mu.Lock(); m.clients--; m.mu.Unlock() }()
	if logger, ok := m.ui.(remoteview.ConnectionLogger); ok {
		actor := r.Header.Get("X-Qcode-Actor")
		logger.RemoteConnection(actor, true)
		defer logger.RemoteConnection(actor, false)
	}
	ctx := r.Context()
	presentation := m.ui.SubscribePresentation(ctx)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	_, _ = io.WriteString(w, "event: refresh\ndata: {}\n\n")
	flusher.Flush()
	for {
		select {
		case _, ok := <-presentation:
			if !ok {
				return
			}
			_, _ = io.WriteString(w, "event: refresh\ndata: {}\n\n")
		case <-ticker.C:
			_, _ = io.WriteString(w, ": heartbeat\n\n")
		case <-ctx.Done():
			return
		}
		flusher.Flush()
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// Text requests keep the JSON API. Multipart requests put the same JSON
// first, followed by binary images in display order.
func readPrompt(r *http.Request, input *session.PromptSubmission) error {
	decode := func(reader io.Reader) error {
		decoder := json.NewDecoder(reader)
		decoder.DisallowUnknownFields()
		if decoder.Decode(input) != nil || decoder.Decode(new(any)) != io.EOF {
			return errors.New("invalid prompt")
		}
		return nil
	}
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "multipart/form-data" {
		return decode(r.Body)
	}
	parts, err := r.MultipartReader()
	if err != nil {
		return errors.New("invalid multipart prompt")
	}
	meta, err := parts.NextPart()
	if err != nil || meta.FormName() != "prompt" {
		return errors.New("missing prompt metadata")
	}
	if err := decode(meta); err != nil {
		return err
	}
	for {
		part, err := parts.NextPart()
		if err == io.EOF {
			return nil
		}
		if err != nil || part.FormName() != "image" {
			return errors.New("invalid image attachment")
		}
		image, err := llm.ReadImage(part)
		if err != nil {
			return fmt.Errorf("image %d: %w", len(input.Images)+1, err)
		}
		input.Images = append(input.Images, image)
	}
}

func (m *Manager) prompt(w http.ResponseWriter, r *http.Request) {
	var input session.PromptSubmission
	if err := readPrompt(r, &input); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ui, ok := m.ui.(remoteview.PromptProvider)
	if !ok {
		http.Error(w, "structured prompts unavailable", http.StatusNotImplemented)
		return
	}
	sub, err := ui.SubmitRemotePrompt(r.Header.Get("X-Qcode-Actor"), input)
	if err != nil {
		http.Error(w, m.redact(err.Error()), http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusAccepted, sub)
}
func (m *Manager) cancelPrompt(w http.ResponseWriter, r *http.Request) {
	var input struct {
		AgentID string `json:"agent_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input); err != nil {
		http.Error(w, "invalid cancellation", http.StatusBadRequest)
		return
	}
	ui, ok := m.ui.(remoteview.PromptProvider)
	if !ok {
		http.Error(w, "unavailable", http.StatusNotImplemented)
		return
	}
	if err := ui.CancelRemoteInput(input.AgentID, r.PathValue("id")); err != nil {
		http.Error(w, m.redact(err.Error()), http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"removed": true})
}

func (m *Manager) cancelActive(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ObservedTaskID string `json:"observed_task_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input); err != nil {
		http.Error(w, "invalid cancellation", http.StatusBadRequest)
		return
	}
	ui, ok := m.ui.(remoteview.ActiveCanceller)
	if !ok {
		http.Error(w, "unavailable", http.StatusNotImplemented)
		return
	}
	if err := ui.CancelRemoteActive(r.PathValue("id"), input.ObservedTaskID); err != nil {
		http.Error(w, m.redact(err.Error()), http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"cancelled": true})
}

func (m *Manager) redact(text string) string {
	if filter, ok := m.ui.(remoteview.Redactor); ok {
		return filter.RedactRemote(text)
	}
	return (*redaction.Policy)(nil).Text(redaction.Remote, text)
}
