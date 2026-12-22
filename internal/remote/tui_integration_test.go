package remote

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"qcode/internal/agent"
	"qcode/internal/remoteview"
	"qcode/internal/session"
	"qcode/internal/tui"
)

// Exercise the real shared renderer at the download boundary, independently
// of the browser's limited presentation snapshot.
type exportUIPresentation struct {
	*testPresentation
	ui *tui.UI
}

func (p *exportUIPresentation) GenerateExport(mode string) (remoteview.ExportDocument, error) {
	return p.ui.GenerateExport(mode)
}

func newExportPresentation(t *testing.T) (*exportUIPresentation, string) {
	t.Helper()
	root := t.TempDir()
	out, err := os.CreateTemp(t.TempDir(), "terminal")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { out.Close() })
	ui := tui.New(out, out, nil, "test", "test-model", root)
	writer, _ := ui.AddAgentView("main", "test", "test-model")
	writer.Write([]byte("full archive tool output\n"))
	manager := agent.NewAgentManager(context.Background(), 20)
	t.Cleanup(manager.Shutdown)
	err = manager.RestoreWorkHistory(&session.WorkHistory{NextRequestID: 1, Records: []session.WorkRecord{{RequestID: "request-1", AgentID: "main", Status: "completed", Prompt: "Journal prompt", Response: "**Journal answer**"}}})
	if err != nil {
		t.Fatal(err)
	}
	ui.SetAgentManager(manager)
	return &exportUIPresentation{testPresentation: &testPresentation{}, ui: ui}, root
}

func TestExportEndpointRendersFullHistoryWithoutWritingFiles(t *testing.T) {
	p, root := newExportPresentation(t)
	handler := authorizedTestManager(p).routes()
	for _, tc := range []struct{ mode, want, absent string }{
		{"pretty", "<strong>Journal answer</strong>", "full archive tool output"},
		{"raw", "full archive tool output", "Journal answer"},
		{"debug", "Journal answer", "<!doctype html>"},
		{"", "<strong>Journal answer</strong>", "full archive tool output"},
	} {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/export?mode="+tc.mode, nil)
		authorizeTestRequest(request)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if tc.mode == "debug" && (response.Header().Get("Content-Type") != "application/json" || !json.Valid(response.Body.Bytes()) || !strings.Contains(response.Header().Get("Content-Disposition"), ".json") || !strings.Contains(response.Body.String(), "full archive tool output")) {
			t.Fatal(response)
		}
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), tc.want) || strings.Contains(response.Body.String(), tc.absent) {
			t.Fatalf("%s export: %d %s", tc.mode, response.Code, response.Body.String())
		}
	}
	for _, arg := range []string{"report.html", "pretty raw"} {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/export?mode="+url.QueryEscape(arg), nil)
		authorizeTestRequest(request)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("invalid argument %q: %d", arg, response.Code)
		}
	}
	files, err := os.ReadDir(root)
	if err != nil || len(files) != 0 {
		t.Fatalf("download wrote host files: %v %v", files, err)
	}
}
