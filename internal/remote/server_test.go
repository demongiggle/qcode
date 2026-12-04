package remote

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/html"

	"qcode/internal/agent"
	"qcode/internal/remoteview"
	"qcode/internal/session"
)

type testPresentation struct {
	mu             sync.Mutex
	actor          string
	line           string
	presentation   *remoteview.Presentation
	catalog        remoteview.Catalog
	updates        chan struct{}
	connections    chan string
	rejections     chan string
	resolveErr     error
	exportDocument remoteview.ExportDocument
	exportErr      error
	exportMode     string
}

func (p *testPresentation) GenerateExport(mode string) (remoteview.ExportDocument, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.exportMode = mode
	return p.exportDocument, p.exportErr
}

func (p *testPresentation) RemotePresentation() remoteview.Presentation {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.presentation != nil {
		return *p.presentation
	}
	return remoteview.Presentation{Active: "main", Views: []remoteview.AgentView{{ID: "main", Name: "main", Lines: []string{"hello"}}}}
}
func (p *testPresentation) RemoteCatalog(context.Context) remoteview.Catalog {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.catalog
}
func (p *testPresentation) SubscribePresentation(ctx context.Context) <-chan struct{} {
	ch := make(chan struct{}, 8)
	go func() {
		defer close(ch)
		if p.updates == nil {
			<-ctx.Done()
			return
		}
		for {
			select {
			case <-ctx.Done():
				return
			case _, ok := <-p.updates:
				if !ok {
					return
				}
				select {
				case ch <- struct{}{}:
				default:
				}
			}
		}
	}()
	return ch
}
func (p *testPresentation) SubmitRemote(actor, line string) error {
	p.mu.Lock()
	p.actor, p.line = actor, line
	p.mu.Unlock()
	return nil
}
func (p *testPresentation) ResolveRemoteInteraction(actor, id string, value []byte) error {
	p.mu.Lock()
	p.actor, p.line = actor, id+":"+string(value)
	err := p.resolveErr
	p.mu.Unlock()
	return err
}
func (p *testPresentation) RemoteConnection(actor string, connected bool) {
	if p.connections == nil {
		return
	}
	event := "disconnect"
	if connected {
		event = "connect"
	}
	p.connections <- event + ":" + actor
}
func (p *testPresentation) RemoteRequestRejected(method, path, reason string) {
	if p.rejections == nil {
		return
	}
	p.rejections <- method + " " + path + ":" + reason
}

func newTestHandler(t *testing.T) (http.Handler, *testPresentation) {
	t.Helper()
	presentation := &testPresentation{}
	return authorizedTestManager(presentation).routes(), presentation
}

const testSessionKey = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func authorizedTestManager(p remoteview.Provider) *Manager {
	m := New(p)
	m.auth.sessions[sha256.Sum256([]byte(testSessionKey))] = "alice@example.com"
	return m
}

func authorizeTestRequest(r *http.Request) {
	r.Header.Set(identityHeader, "alice@example.com")
	r.Header.Set("Authorization", "Bearer "+testSessionKey)
}

func TestRequiresNamedTailscaleIdentity(t *testing.T) {
	handler, _ := newTestHandler(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/snapshot", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
}

func TestPureWebUsesQRSessionWithoutTailscaleIdentity(t *testing.T) {
	presentation := &testPresentation{}
	manager := New(presentation)
	auth := newAuthStore(remoteview.ModePureWeb)
	manager.auth = auth
	handler := manager.routesWithAuth(auth)
	login, err := auth.issue("http://192.168.1.10:1234")
	if err != nil {
		t.Fatal(err)
	}
	token := strings.SplitN(login.URL, "#login=", 2)[1]
	body := bytes.NewBufferString(`{"token":"` + token + `"}`)
	loginRequest := httptest.NewRequest(http.MethodPost, "/api/v1/login", body)
	loginRequest.Host = "192.168.1.10:1234"
	loginRequest.Header.Set("Origin", "http://192.168.1.10:1234")
	loginResponse := httptest.NewRecorder()
	handler.ServeHTTP(loginResponse, loginRequest)
	if loginResponse.Code != http.StatusOK {
		t.Fatalf("Pure Web login = %d %s", loginResponse.Code, loginResponse.Body.String())
	}
	var credentials struct {
		Key string `json:"session_key"`
	}
	if err := json.NewDecoder(loginResponse.Body).Decode(&credentials); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/snapshot", nil)
	request.Header.Set("Authorization", "Bearer "+credentials.Key)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"actor":"pure-web"`) {
		t.Fatalf("Pure Web snapshot = %d %s", response.Code, response.Body.String())
	}

	rejected := httptest.NewRequest(http.MethodPost, "/api/v1/actions", bytes.NewBufferString(`{"line":"hello"}`))
	rejected.Host = "192.168.1.10:1234"
	rejected.Header.Set("Authorization", "Bearer "+credentials.Key)
	rejected.Header.Set("Origin", "http://evil.example")
	rejectedResponse := httptest.NewRecorder()
	handler.ServeHTTP(rejectedResponse, rejected)
	if rejectedResponse.Code != http.StatusForbidden {
		t.Fatalf("Pure Web cross-origin status = %d", rejectedResponse.Code)
	}
}

func TestPureWebOpenAllowsDirectUnauthenticatedControl(t *testing.T) {
	presentation := &testPresentation{}
	manager := New(presentation)
	auth := newAuthStore(remoteview.ModePureWebOpen)
	manager.auth = auth
	handler := manager.routesWithAuth(auth)
	login, err := auth.issue("http://192.168.1.10:1234")
	if err != nil {
		t.Fatal(err)
	}
	if !login.OpenAccess || login.URL != "http://192.168.1.10:1234" || login.ExpiresAt != (time.Time{}) {
		t.Fatalf("open remote link = %#v", login)
	}

	snapshot := httptest.NewRequest(http.MethodGet, "/api/v1/snapshot", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, snapshot)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"actor":"pure-web-open"`) {
		t.Fatalf("open remote snapshot = %d %s", response.Code, response.Body.String())
	}

	action := httptest.NewRequest(http.MethodPost, "/api/v1/actions", bytes.NewBufferString(`{"line":"hello"}`))
	action.Host = "192.168.1.10:1234"
	action.Header.Set("Origin", "http://192.168.1.10:1234")
	actionResponse := httptest.NewRecorder()
	handler.ServeHTTP(actionResponse, action)
	if actionResponse.Code != http.StatusAccepted {
		t.Fatalf("open remote action = %d %s", actionResponse.Code, actionResponse.Body.String())
	}
	presentation.mu.Lock()
	defer presentation.mu.Unlock()
	if presentation.actor != "pure-web-open" || presentation.line != "hello" {
		t.Fatalf("open remote action = (%q, %q)", presentation.actor, presentation.line)
	}

	page := httptest.NewRecorder()
	handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "authRequired= false") {
		t.Fatalf("open remote page = %d %s", page.Code, page.Body.String())
	}
}

func TestPureWebStatusDoesNotRequireTailscaleServe(t *testing.T) {
	manager := New(&testPresentation{})
	manager.server = &http.Server{}
	manager.mode = remoteview.ModePureWeb
	manager.url = "http://192.168.1.10:1234"
	status := manager.Status()
	if !status.Running || status.Mode != remoteview.ModePureWeb || status.URL != "http://192.168.1.10:1234" {
		t.Fatalf("Pure Web status = %#v", status)
	}
	if manager.serve != nil || manager.ServeCommand() != "" {
		t.Fatal("Pure Web unexpectedly started tailscale serve")
	}
}

func TestSelectedLANIPv4RejectsUnknownAddress(t *testing.T) {
	if _, err := selectedLANIPv4("203.0.113.99"); err == nil {
		t.Fatal("unknown LAN address was accepted")
	}
}

func TestReportsRejectedRemoteRequest(t *testing.T) {
	presentation := &testPresentation{rejections: make(chan string, 1)}
	handler := New(presentation).routes()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/events", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
	select {
	case rejection := <-presentation.rejections:
		want := "GET /api/v1/events:missing Tailscale-User-Login"
		if rejection != want {
			t.Fatalf("rejection = %q, want %q", rejection, want)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for rejected request")
	}
}

func TestSnapshotIncludesRuntimeAndPresentation(t *testing.T) {
	handler, _ := newTestHandler(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/snapshot", nil)
	authorizeTestRequest(request)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"actor":"alice@example.com"`) || !strings.Contains(response.Body.String(), `"hello"`) {
		t.Fatalf("response = %d %s", response.Code, response.Body.String())
	}
}

func TestCatalogIncludesSelectorData(t *testing.T) {
	presentation := &testPresentation{catalog: remoteview.Catalog{
		Models:   []string{"model-a"},
		Thinking: map[string]remoteview.ThinkingState{"model-a": {Levels: []string{"low", "high"}, Current: "low"}},
		Skills:   []remoteview.SkillState{{Name: "review", Selected: true}},
		Sessions: []remoteview.SessionState{{ID: "session-1", Preview: "Review the release"}},
	}}
	handler := authorizedTestManager(presentation).routes()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/catalog", nil)
	authorizeTestRequest(request)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("response = %d %s", response.Code, response.Body.String())
	}
	for _, fragment := range []string{`"model-a"`, `"low"`, `"review"`, `"selected":true`, `"session-1"`} {
		if !strings.Contains(response.Body.String(), fragment) {
			t.Fatalf("catalog response = %s, missing %s", response.Body.String(), fragment)
		}
	}
}

func TestRemotePageHasCatalogBackedSelectorControls(t *testing.T) {
	for _, fragment := range []string{
		"api/v1/catalog",
		"data.thinking",
		"Select thinking level",
		"Select skills",
		"Resume session",
		"Switch agent",
		"Type to filter",
		"No matching entries.",
		"submitSettings",
		"e.key==='Escape'",
		"viewport-fit=cover",
		"100dvh",
		"@media (max-width: 480px)",
		"grid-template-columns: 1fr",
	} {
		if !strings.Contains(indexHTML, fragment) {
			t.Fatalf("remote page is missing selector behavior %q", fragment)
		}
	}
}

func TestRemotePageShowsWaitingIndicator(t *testing.T) {
	for _, fragment := range []string{
		`<div id="waiting" class="waiting"`,
		`#waiting`,
		`.waiting-cancel`,
		"spinnerFrames=['⠋'",
		"'Waiting ('",
		"waitingDetails(waitingSummary)",
		"if(detailed || !modelPhase)text+=waitingDetails(waitingSummary)",
		"summary.status==='waiting-for-approval'",
		"Date.parse(progress.started_at)",
		"waitingSummary=activeSummary||null",
		"waitingQueued+' queued'",
		"'api/v1/agents/'+encodeURIComponent(target)+'/cancel'",
		"setInterval(()=>{if(!waitingRunning)return;waitingFrame++;drawWaiting()},100)",
	} {
		if !strings.Contains(indexHTML, fragment) {
			t.Fatalf("remote page is missing waiting indicator behavior %q", fragment)
		}
	}
}

func TestRemotePageHasAccessibleQueuedPromptPanel(t *testing.T) {
	for _, fragment := range []string{
		`id="queue-panel"`, `id="queue-toggle"`, `aria-expanded="false"`,
		`id="queue-list"`, `role="list"`, `tabindex="-1"`,
		`view.queued_prompts`, `item.intent==='steer'`,
		`queuePanel.classList.toggle('expanded',expanded)`,
		`queueList.scrollTop+=`, `e.altKey&&e.key.toLowerCase()==='q'`,
	} {
		if !strings.Contains(indexHTML, fragment) {
			t.Fatalf("remote page is missing queue panel behavior %q", fragment)
		}
	}
}

func TestEventsReportConnectionLifecycle(t *testing.T) {
	presentation := &testPresentation{connections: make(chan string, 2)}
	manager := authorizedTestManager(presentation)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/events", nil).WithContext(ctx)
	authorizeTestRequest(request)
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		manager.routes().ServeHTTP(response, request)
		close(done)
	}()

	select {
	case event := <-presentation.connections:
		if event != "connect:alice@example.com" {
			t.Fatalf("connect event = %q", event)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for connect event")
	}
	cancel()
	select {
	case event := <-presentation.connections:
		if event != "disconnect:alice@example.com" {
			t.Fatalf("disconnect event = %q", event)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for disconnect event")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("events handler did not stop")
	}
}

func TestPrefixedServePathRoutesToAPI(t *testing.T) {
	presentation := &testPresentation{}
	handler := authorizedTestManager(presentation).routes("/qcode/session")
	request := httptest.NewRequest(http.MethodGet, "/qcode/session/api/v1/snapshot", nil)
	authorizeTestRequest(request)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"hello"`) {
		t.Fatalf("response = %d %s", response.Code, response.Body.String())
	}
}

func TestRemotePageURLs(t *testing.T) {
	for _, test := range []struct {
		name        string
		prefix      string
		browserPath string
		backendPath string
	}{
		{"bare path", "/qcode/ab", "/qcode/ab", "/qcode/ab"},
		{"trailing slash", "/qcode/ab", "/qcode/ab/", "/qcode/ab/"},
		{"query and fragment", "/qcode/ab", "/qcode/ab?view=main#transcript", "/qcode/ab?view=main"},
		{"Serve strips bare path", "/qcode/ab", "/qcode/ab", "/"},
		{"Serve strips trailing slash", "/qcode/ab", "/qcode/ab/", "/"},
		{"Serve strips path with query", "/qcode/ab", "/qcode/ab?view=main#transcript", "/?view=main"},
		{"root", "", "/", "/"},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := New(&testPresentation{}).routes(test.prefix)
			request := httptest.NewRequest(http.MethodGet, test.backendPath, nil)
			request.Header.Set(identityHeader, "alice@example.com")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
			}
			if location := response.Header().Get("Location"); location != "" {
				t.Fatalf("unexpected redirect to %q", location)
			}
			if !strings.Contains(response.Body.String(), "qcode remote") {
				t.Fatal("response is missing the remote page")
			}

			// Resolve relative API URLs as a browser would. Tailscale strips the
			// mount before proxying, so the backend cannot use the request path
			// to determine the page's public base URL.
			browserURL, err := url.Parse("https://host.tailnet.ts.net" + test.browserPath)
			if err != nil {
				t.Fatal(err)
			}
			baseURL := browserURL
			tokenizer := html.NewTokenizer(strings.NewReader(response.Body.String()))
			for tokenType := tokenizer.Next(); tokenType != html.ErrorToken; tokenType = tokenizer.Next() {
				if tokenType != html.StartTagToken && tokenType != html.SelfClosingTagToken {
					continue
				}
				token := tokenizer.Token()
				if token.Data != "base" {
					continue
				}
				for _, attr := range token.Attr {
					if attr.Key == "href" {
						baseURL, err = browserURL.Parse(attr.Val)
						if err != nil {
							t.Fatal(err)
						}
					}
				}
				break
			}
			for _, endpoint := range []string{"snapshot", "catalog", "events", "actions", "interactions/interaction-1/resolve"} {
				got, err := baseURL.Parse("api/v1/" + endpoint)
				if err != nil {
					t.Fatal(err)
				}
				want := "https://host.tailnet.ts.net" + test.prefix + "/api/v1/" + endpoint
				if got.String() != want {
					t.Errorf("browser API URL = %q, want %q", got, want)
				}
			}
		})
	}
}

func TestRemoteURLHasNoTrailingSlash(t *testing.T) {
	got := remoteURL("host.tailnet.ts.net.", "/qcode/ab", 443)
	want := "https://host.tailnet.ts.net/qcode/ab"
	if got != want {
		t.Fatalf("remoteURL = %q, want %q", got, want)
	}
	got = remoteURL("host.tailnet.ts.net.", "/qcode/ab", 8443)
	want = "https://host.tailnet.ts.net:8443/qcode/ab"
	if got != want {
		t.Fatalf("remoteURL = %q, want %q", got, want)
	}
}

func TestTailscaleFallsBackWhenHTTPSPortIsOccupied(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a Unix shell to stand in for tailscale")
	}
	dir := t.TempDir()
	fakeTailscale := `#!/bin/sh
if [ "$1" = "status" ]; then
  printf '%s\n' '{"BackendState":"Running","Self":{"DNSName":"host.tailnet.ts.net.","TailscaleIPs":["100.1.2.3"]}}'
  exit 0
fi
if [ "$1" = "serve" ] && [ "$2" = "--https=443" ]; then
  if [ ! -e "$QCODE_FAKE_MARKER" ]; then
    : > "$QCODE_FAKE_MARKER"
    printf '%s\n' 'Another client is changing the serve config; please try again.'
    exit 1
  fi
  printf '%s\n' 'sending serve config: updating config: listener already exists for port 443'
  exit 1
fi
if [ "$1" = "serve" ] && [ "$2" = "--https=8443" ]; then
  printf '%s\n' 'Available within your tailnet:'
  exec sleep 30
fi
exit 1
`
	if err := os.WriteFile(filepath.Join(dir, "tailscale"), []byte(fakeTailscale), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QCODE_FAKE_MARKER", filepath.Join(dir, "first-attempt"))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	manager := New(&testPresentation{})
	t.Cleanup(func() { _ = manager.Stop() })
	status, err := manager.Start(context.Background(), remoteview.ModeTailscale, "")
	if err != nil {
		t.Fatal(err)
	}
	if !status.Running || !strings.HasPrefix(status.URL, "https://host.tailnet.ts.net:8443/qcode/") {
		t.Fatalf("fallback remote status = %+v", status)
	}
	login, err := manager.IssueLogin(context.Background())
	if err != nil || !strings.HasPrefix(login.URL, status.URL+"#login=") {
		t.Fatalf("fallback login = %+v, error = %v", login, err)
	}
	if !strings.Contains(manager.ServeCommand(), "--https=8443") {
		t.Fatalf("Serve command = %q", manager.ServeCommand())
	}
}

func TestWatchServeOutput(t *testing.T) {
	ready := make(chan error, 1)
	watchServeOutput(strings.NewReader("Available within your tailnet:\nhttps://host.example.ts.net\n"), ready)
	if err := <-ready; err != nil {
		t.Fatal(err)
	}
	failed := make(chan error, 1)
	watchServeOutput(strings.NewReader("serve needs setup\n"), failed)
	if err := <-failed; err == nil || !strings.Contains(err.Error(), "needs setup") {
		t.Fatalf("error = %v", err)
	}
}

func TestAnnotateTailscaleErrorAddsOperatorSetupHint(t *testing.T) {
	annotated := annotateTailscaleError(errors.New("Access denied: serve config denied\n\nUse 'sudo tailscale serve --https=443 --set-path=/qcode/abc http://127.0.0.1:1234'."))
	if annotated.Error() != tailscaleOperatorHint {
		t.Fatalf("annotated error = %q, want %q", annotated, tailscaleOperatorHint)
	}

	unchanged := annotateTailscaleError(errors.New("tailscale is disconnected"))
	if strings.Contains(unchanged.Error(), tailscaleOperatorHint) {
		t.Fatalf("unrelated error received operator hint: %q", unchanged)
	}

	alreadyHinted := annotateTailscaleError(errors.New("permission denied; run tailscale set --operator=alice"))
	if alreadyHinted.Error() != tailscaleOperatorHint {
		t.Fatalf("operator error = %q, want %q", alreadyHinted, tailscaleOperatorHint)
	}
}

func TestRandomIDIsTwoLowercaseLettersOrDigits(t *testing.T) {
	id, err := randomID()
	if err != nil {
		t.Fatal(err)
	}
	if len(id) != 2 {
		t.Fatalf("ID length = %d, want 2", len(id))
	}
	for _, char := range id {
		if (char < 'a' || char > 'z') && (char < '0' || char > '9') {
			t.Fatalf("ID is not lowercase letters or digits: %q", id)
		}
	}
}

func TestActionIsAttributedAndSameOrigin(t *testing.T) {
	handler, presentation := newTestHandler(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/actions", bytes.NewBufferString(`{"line":"fix it"}`))
	request.Host = "host.tailnet.ts.net"
	authorizeTestRequest(request)
	request.Header.Set("Origin", "https://host.tailnet.ts.net")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusAccepted {
		t.Fatalf("response = %d %s", response.Code, response.Body.String())
	}
	presentation.mu.Lock()
	if presentation.actor != "alice@example.com" || presentation.line != "fix it" {
		t.Fatalf("action = (%q, %q)", presentation.actor, presentation.line)
	}
	presentation.mu.Unlock()

	rejected := httptest.NewRequest(http.MethodPost, "/api/v1/actions", bytes.NewBufferString(`{"line":"fix it"}`))
	rejected.Host = "host.tailnet.ts.net"
	authorizeTestRequest(rejected)
	rejected.Header.Set("Origin", "https://evil.example")
	rejectedResponse := httptest.NewRecorder()
	handler.ServeHTTP(rejectedResponse, rejected)
	if rejectedResponse.Code != http.StatusForbidden {
		t.Fatalf("cross-origin status = %d", rejectedResponse.Code)
	}
}

func TestRemoteResolvesSharedInteraction(t *testing.T) {
	handler, presentation := newTestHandler(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/interaction-1/resolve", bytes.NewBufferString(`{"value":["Postgres"]}`))
	request.Host = "host.tailnet.ts.net"
	authorizeTestRequest(request)
	request.Header.Set("Origin", "https://host.tailnet.ts.net")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("response = %d %s", response.Code, response.Body.String())
	}
	presentation.mu.Lock()
	defer presentation.mu.Unlock()
	if presentation.actor != "alice@example.com" || presentation.line != `interaction-1:["Postgres"]` {
		t.Fatalf("resolution = (%q, %q)", presentation.actor, presentation.line)
	}
}

func TestExportDownloadUsesSharedDocument(t *testing.T) {
	for _, mode := range []string{"", "pretty", "raw"} {
		t.Run(mode, func(t *testing.T) {
			handler, p := newTestHandler(t)
			p.exportDocument = remoteview.ExportDocument{Filename: "qcode-session-pretty-20260922-120000-000000001.html", Data: []byte("<!doctype html><p>Shared export</p>")}
			request := httptest.NewRequest(http.MethodGet, "/api/v1/export?mode="+mode, nil)
			authorizeTestRequest(request)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK || response.Body.String() != string(p.exportDocument.Data) || p.exportMode != mode {
				t.Fatalf("download: %d %s mode=%q", response.Code, response.Body.String(), p.exportMode)
			}
			if response.Header().Get("Content-Type") != "text/html; charset=utf-8" || response.Header().Get("Cache-Control") != "no-store" || !strings.Contains(response.Header().Get("Content-Disposition"), p.exportDocument.Filename) {
				t.Fatalf("headers: %v", response.Header())
			}
		})
	}
}

func TestExportDownloadErrorsAndAuthorization(t *testing.T) {
	handler, p := newTestHandler(t)
	for _, authorized := range []bool{false, true} {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/export?mode=pretty", nil)
		if authorized {
			authorizeTestRequest(request)
			p.exportErr = remoteview.ErrExportUsage
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		expected := http.StatusUnauthorized
		if authorized {
			expected = http.StatusBadRequest
		}
		if response.Code != expected {
			t.Fatalf("status = %d want %d", response.Code, expected)
		}
	}
	p.exportErr = errors.New("render failed")
	request := httptest.NewRequest(http.MethodGet, "/api/v1/export?mode=raw", nil)
	authorizeTestRequest(request)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("render failure: %d", response.Code)
	}
	for _, query := range []string{"path=report.html", "mode=raw&path=x", "mode=raw&mode=pretty"} {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/export?"+query, nil)
		authorizeTestRequest(request)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("query %q: %d", query, response.Code)
		}
	}
}

type agentSettingsTestPresentation struct {
	testPresentation
	catalogID, catalogModel, settingsID string
	settings                            remoteview.AgentSettings
	settingsErr                         error
}

func (p *agentSettingsTestPresentation) RemoteAgentCatalogForModel(_ context.Context, id, model string) (remoteview.Catalog, error) {
	p.catalogID, p.catalogModel = id, model
	return remoteview.Catalog{Models: []string{"worker-model"}}, nil
}

func (p *agentSettingsTestPresentation) ConfigureRemoteAgent(_ context.Context, id string, settings remoteview.AgentSettings) error {
	p.settingsID, p.settings = id, settings
	return p.settingsErr
}

func TestAgentSettingsRoutesRetainTarget(t *testing.T) {
	presentation := &agentSettingsTestPresentation{}
	handler := authorizedTestManager(presentation).routes()
	catalog := httptest.NewRequest(http.MethodGet, "/api/v1/catalog?agent_id=agent-2&model=worker%3Amodel", nil)
	authorizeTestRequest(catalog)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, catalog)
	if response.Code != http.StatusOK || presentation.catalogID != "agent-2" || presentation.catalogModel != "worker:model" || !strings.Contains(response.Body.String(), "worker-model") {
		t.Fatalf("catalog = %d %s, target %q, model %q", response.Code, response.Body.String(), presentation.catalogID, presentation.catalogModel)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/agents/agent-2/settings", strings.NewReader(`{"skills":[]}`))
	authorizeTestRequest(request)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || presentation.settingsID != "agent-2" || presentation.settings.Skills == nil {
		t.Fatalf("settings = %d %s, target %q, payload %+v", response.Code, response.Body.String(), presentation.settingsID, presentation.settings)
	}
}

func TestAgentSettingsRoutesClassifyErrors(t *testing.T) {
	for _, test := range []struct {
		err  error
		want int
	}{
		{session.ErrUnknownAgent, http.StatusNotFound},
		{session.ErrClosedAgent, http.StatusNotFound},
		{session.ErrAgentBusy, http.StatusConflict},
		{agent.ErrStaleConfiguration, http.StatusConflict},
		{remoteview.ErrSessionChanged, http.StatusConflict},
		{remoteview.ErrInvalidAgentSettings, http.StatusBadRequest},
		{agent.ErrManagerClosed, http.StatusServiceUnavailable},
		{context.DeadlineExceeded, http.StatusGatewayTimeout},
		{errors.New("model discovery unavailable"), http.StatusInternalServerError},
	} {
		t.Run(test.err.Error(), func(t *testing.T) {
			presentation := &agentSettingsTestPresentation{settingsErr: fmt.Errorf("update failed: %w", test.err)}
			handler := authorizedTestManager(presentation).routes()
			request := httptest.NewRequest(http.MethodPost, "/api/v1/agents/agent-2/settings", strings.NewReader(`{"model":"worker"}`))
			authorizeTestRequest(request)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != test.want {
				t.Fatalf("status = %d, want %d: %s", response.Code, test.want, response.Body.String())
			}
		})
	}
}

func TestSnapshotAndCatalogWireFormatPreserveJSONSchema(t *testing.T) {
	now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	compactRows := []remoteview.CompactRow{{Index: 0, Label: "Edited a.go", Tone: "edit"}}
	presentation := &testPresentation{
		presentation: &remoteview.Presentation{
			Sequence:         7,
			Active:           "main",
			StatusBar:        "main | model-a",
			PromptColor:      "#d58cff",
			PromptMarker:     "✦",
			PromptBackground: "#1b1d2b",
			Agents:           []session.Summary{{ID: "main", Name: "Main", Model: "model-a", Status: session.StatusRunning}},
			Interactions:     []session.Interaction{{ID: "interaction-1", AgentID: "main", Kind: session.InteractionQuestions}},
			PendingInputs:    map[string][]session.QueuedPrompt{"main": {{RequestID: "req-2", Prompt: "queued"}}},
			SteeringEvents:   []session.SteeringEvent{{Sequence: 1, AgentID: "main", Input: session.SteeringInput{ID: "req-2"}}},
			Views: []remoteview.AgentView{{
				ID:            "main",
				Name:          "Main",
				Provider:      "ollama",
				Model:         "model-a",
				Cwd:           "/workspace",
				StatusBar:     "agent bar",
				Status:        "running",
				Lines:         []string{"line 1"},
				BaseID:        3,
				CompactRows:   &compactRows,
				LiveAction:    "Reading b.go",
				LiveTone:      "read",
				QueuedPrompts: []session.QueuedPrompt{{RequestID: "req-2", Prompt: "queued"}},
				LatestPrompt:  "fix tests",
			}},
		},
		catalog: remoteview.Catalog{
			DeferredThinking: true,
			Models:           []string{"model-a"},
			Thinking:         map[string]remoteview.ThinkingState{"model-a": {Levels: []string{"low", "high"}, Current: "low"}},
			Tools:            []remoteview.ToolState{{Name: "read", Enabled: true}},
			Skills:           []remoteview.SkillState{{Name: "review", Description: "Review", Selected: true, Always: true, Autoload: true, SizeBytes: 42}},
			Sessions:         []remoteview.SessionState{{ID: "s1", Preview: "Preview", Created: now, Saved: now, Recency: now, Current: true, AgentCount: 1}},
		},
	}
	handler := authorizedTestManager(presentation).routes()

	snapshotReq := httptest.NewRequest(http.MethodGet, "/api/v1/snapshot", nil)
	authorizeTestRequest(snapshotReq)
	snapshotResp := httptest.NewRecorder()
	handler.ServeHTTP(snapshotResp, snapshotReq)
	if snapshotResp.Code != http.StatusOK {
		t.Fatalf("snapshot = %d %s", snapshotResp.Code, snapshotResp.Body.String())
	}
	var snapshotBody map[string]any
	if err := json.Unmarshal(snapshotResp.Body.Bytes(), &snapshotBody); err != nil {
		t.Fatal(err)
	}
	if snapshotBody["actor"] != "alice@example.com" {
		t.Fatalf("actor = %v", snapshotBody["actor"])
	}
	rt, ok := snapshotBody["runtime"].(map[string]any)
	if !ok || rt["sequence"] != float64(7) {
		t.Fatalf("runtime = %#v", snapshotBody["runtime"])
	}
	for _, key := range []string{"sequence", "agents", "interactions", "pending_inputs", "steering_events"} {
		if _, exists := rt[key]; !exists {
			t.Fatalf("runtime missing key %q in %s", key, snapshotResp.Body.String())
		}
	}
	pres, ok := snapshotBody["presentation"].(map[string]any)
	if !ok {
		t.Fatalf("presentation = %#v", snapshotBody["presentation"])
	}
	for _, key := range []string{"sequence", "active", "status_bar", "prompt_color", "prompt_marker", "prompt_background", "views", "agents", "interactions", "pending_inputs", "steering_events"} {
		if _, exists := pres[key]; !exists {
			t.Fatalf("presentation missing key %q in %s", key, snapshotResp.Body.String())
		}
	}
	views, ok := pres["views"].([]any)
	if !ok || len(views) != 1 {
		t.Fatalf("views = %#v", pres["views"])
	}
	view := views[0].(map[string]any)
	for _, key := range []string{"id", "name", "provider", "model", "cwd", "status_bar", "status", "lines", "base_id", "compact_rows", "live_action", "live_tone", "queued_prompts", "latest_prompt"} {
		if _, exists := view[key]; !exists {
			t.Fatalf("view missing key %q in %s", key, snapshotResp.Body.String())
		}
	}

	catalogReq := httptest.NewRequest(http.MethodGet, "/api/v1/catalog", nil)
	authorizeTestRequest(catalogReq)
	catalogResp := httptest.NewRecorder()
	handler.ServeHTTP(catalogResp, catalogReq)
	if catalogResp.Code != http.StatusOK {
		t.Fatalf("catalog = %d %s", catalogResp.Code, catalogResp.Body.String())
	}
	var catalogBody map[string]any
	if err := json.Unmarshal(catalogResp.Body.Bytes(), &catalogBody); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"deferred_thinking", "models", "thinking", "tools", "skills", "sessions"} {
		if _, exists := catalogBody[key]; !exists {
			t.Fatalf("catalog missing key %q in %s", key, catalogResp.Body.String())
		}
	}
}

type syncSSEWriter struct {
	mu      sync.Mutex
	header  http.Header
	body    bytes.Buffer
	flushed chan struct{}
}

func newSyncSSEWriter() *syncSSEWriter {
	return &syncSSEWriter{header: make(http.Header), flushed: make(chan struct{}, 8)}
}

func (w *syncSSEWriter) Header() http.Header { return w.header }
func (w *syncSSEWriter) WriteHeader(int)     {}
func (w *syncSSEWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.body.Write(p)
}
func (w *syncSSEWriter) Flush() {
	select {
	case w.flushed <- struct{}{}:
	default:
	}
}
func (w *syncSSEWriter) BodyString() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.body.String()
}

func TestEventsStreamEmitsRefreshAndTracksConnections(t *testing.T) {
	updates := make(chan struct{}, 2)
	presentation := &testPresentation{updates: updates, connections: make(chan string, 2)}
	manager := authorizedTestManager(presentation)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/events", nil).WithContext(ctx)
	authorizeTestRequest(req)
	resp := newSyncSSEWriter()
	done := make(chan struct{})
	go func() {
		manager.routes().ServeHTTP(resp, req)
		close(done)
	}()

	select {
	case event := <-presentation.connections:
		if event != "connect:alice@example.com" {
			t.Fatalf("connect event = %q", event)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for connect")
	}
	if got := manager.Status().Connections; got != 1 {
		t.Fatalf("connections while active = %d, want 1", got)
	}
	updates <- struct{}{}
	deadline := time.Now().Add(time.Second)
	for strings.Count(resp.BodyString(), "event: refresh\ndata: {}\n\n") < 2 && time.Now().Before(deadline) {
		select {
		case <-resp.flushed:
		case <-time.After(10 * time.Millisecond):
		}
	}
	if got := strings.Count(resp.BodyString(), "event: refresh\ndata: {}\n\n"); got < 2 {
		t.Fatalf("refresh count = %d, body = %q", got, resp.BodyString())
	}
	cancel()
	<-done
	if got := manager.Status().Connections; got != 0 {
		t.Fatalf("connections after disconnect = %d, want 0", got)
	}
}

func TestManagerStartRejectsUnsupportedModeAndLoginStateTransitions(t *testing.T) {
	manager := New(&testPresentation{})
	if _, err := manager.Start(context.Background(), remoteview.Mode("invalid"), ""); err == nil {
		t.Fatal("unsupported mode succeeded")
	}
	if _, err := manager.IssueLogin(context.Background()); err == nil {
		t.Fatal("IssueLogin succeeded while server was off")
	}
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := manager.IssueLogin(cancelledCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled IssueLogin error = %v, want context.Canceled", err)
	}
	if state := manager.LoginState(); state != "none" {
		t.Fatalf("initial LoginState = %q, want none", state)
	}

	now := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	manager.server = &http.Server{}
	manager.url = "https://host.tailnet.ts.net/qcode/ab"
	manager.auth.now = func() time.Time { return now }
	if _, err := manager.IssueLogin(context.Background()); err != nil {
		t.Fatal(err)
	}
	if state := manager.LoginState(); state != "available" {
		t.Fatalf("issued LoginState = %q, want available", state)
	}
	now = now.Add(loginLifetime)
	if state := manager.LoginState(); state != "expired" {
		t.Fatalf("expired LoginState = %q, want expired", state)
	}

	openAuth := newAuthStore(remoteview.ModePureWebOpen)
	if state := openAuth.state(); state != "open" {
		t.Fatalf("open mode LoginState = %q, want open", state)
	}
}

func TestResolveInteractionErrorStatusCodes(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		err  error
		want int
	}{
		{name: "malformed json", body: `{`, want: http.StatusBadRequest},
		{name: "missing value", body: `{}`, want: http.StatusBadRequest},
		{name: "already resolved", body: `{"value":"ok"}`, err: errors.New("interaction already resolved"), want: http.StatusConflict},
		{name: "not found", body: `{"value":"ok"}`, err: errors.New("interaction not found"), want: http.StatusNotFound},
		{name: "invalid answer", body: `{"value":"ok"}`, err: errors.New("answer must not be blank"), want: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &testPresentation{resolveErr: tc.err}
			handler := authorizedTestManager(p).routes()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/interaction-1/resolve", strings.NewReader(tc.body))
			authorizeTestRequest(req)
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			if resp.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", resp.Code, tc.want, resp.Body.String())
			}
		})
	}
}

func TestOptionalProviderCapabilitiesReturnNotImplemented(t *testing.T) {
	handler, _ := newTestHandler(t)
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/v1/catalog?agent_id=agent-1", ""},
		{http.MethodPost, "/api/v1/agents/agent-1/settings", `{"model":"m"}`},
		{http.MethodPost, "/api/v1/prompts", `{"agent_id":"main","prompt":"hi"}`},
		{http.MethodPost, "/api/v1/prompts/req-1/cancel", `{"agent_id":"main"}`},
		{http.MethodPost, "/api/v1/agents/main/cancel", `{"observed_task_id":"req-1"}`},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			authorizeTestRequest(req)
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			if resp.Code != http.StatusNotImplemented {
				t.Fatalf("status = %d, want %d: %s", resp.Code, http.StatusNotImplemented, resp.Body.String())
			}
		})
	}
}
