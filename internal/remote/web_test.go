package remote

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"qcode/internal/remoteview"
)

func TestRemotePageEmbedsAssets(t *testing.T) {
	for _, test := range []struct {
		name, prefix, path string
		mode               remoteview.Mode
		authAttribute      string
	}{
		{"prefixed Tailscale", "/qcode/session", "/qcode/session", remoteview.ModeTailscale, `data-auth-required="true"`},
		{"authenticated web", "", "/", remoteview.ModePureWeb, `data-auth-required="true"`},
		{"open web", "", "/", remoteview.ModePureWebOpen, `data-auth-required="false"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := New(&testPresentation{}).routesWithAuth(newAuthStore(test.mode), test.prefix)
			req := httptest.NewRequest(http.MethodGet, test.path, nil)
			req.Header.Set(identityHeader, "alice@example.com")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != http.StatusOK {
				t.Fatalf("GET page = %d, want %d", response.Code, http.StatusOK)
			}
			page := response.Body.String()
			for _, fragment := range []string{`<base href="` + test.prefix + `/">`, test.authAttribute} {
				if !strings.Contains(page, fragment) {
					t.Errorf("rendered page is missing %q", fragment)
				}
			}
			if !strings.Contains(page, "<style>"+appCSS+"</style>") {
				t.Error("rendered page is missing the embedded stylesheet")
			}
			if !strings.Contains(page, "<script>"+appJS+"</script>") {
				t.Error("rendered page is missing the embedded script")
			}
			for name, want := range map[string]string{
				"Content-Type":            "text/html; charset=utf-8",
				"Cache-Control":           "no-store",
				"Referrer-Policy":         "no-referrer",
				"Content-Security-Policy": "default-src 'self'; img-src 'self' blob:; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'",
			} {
				if got := response.Header().Get(name); got != want {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
			}
		})
	}
}

func TestBrowserScriptSyntax(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	cmd := exec.Command(node, "--check", "-")
	cmd.Stdin = strings.NewReader(appJS)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("embedded JavaScript syntax: %v\n%s", err, output)
	}
}

func TestRemotePageHasCatalogBackedSelectorControls(t *testing.T) {
	checkAssetFragments(t, "index.html", indexHTML, "viewport-fit=cover")
	checkAssetFragments(t, "app.css", appCSS, "100dvh", "@media (max-width: 480px)", "grid-template-columns: 1fr")
	checkAssetFragments(t, "app.js", appJS,
		"api/v1/catalog", "data.thinking", "Select thinking level", "Select skills",
		"openSkillList", "off [ ] -> lazy [x] -> always [*]",
		"Resume session", "Switch agent", "Type to filter", "No matching entries.",
		"submitSettings", "e.key==='Escape'",
	)
}

func TestRemotePageShowsWaitingIndicator(t *testing.T) {
	checkAssetFragments(t, "index.html", indexHTML, `<div id="waiting" class="waiting"`)
	checkAssetFragments(t, "app.css", appCSS, ".waiting", ".waiting-cancel")
	checkAssetFragments(t, "app.js", appJS,
		"#waiting",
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
	)
}

func TestRemotePageHasAccessibleQueuedPromptPanel(t *testing.T) {
	checkAssetFragments(t, "index.html", indexHTML,
		`id="queue-panel"`, `id="queue-toggle"`, `aria-expanded="false"`,
		`id="queue-list"`, `role="list"`, `tabindex="-1"`,
	)
	checkAssetFragments(t, "app.js", appJS,
		`view.queued_prompts`, `item.intent==='steer'`,
		`queuePanel.classList.toggle('expanded',expanded)`,
		`queueList.scrollTop+=`, `e.altKey&&e.key.toLowerCase()==='q'`,
	)
}

func checkAssetFragments(t *testing.T, name, asset string, fragments ...string) {
	t.Helper()
	for _, fragment := range fragments {
		if !strings.Contains(asset, fragment) {
			t.Errorf("%s is missing %q", name, fragment)
		}
	}
}
