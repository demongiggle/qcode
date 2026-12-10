package agent

import (
	"context"
	"io"
	"testing"

	"qcode/internal/llm"
	"qcode/internal/trace"
)

func TestRecordResponsesResultStoresIDAndDiagnostics(t *testing.T) {
	a := New(&usageProvider{}, "test", &skillToolset{}, trace.New(io.Discard, false), io.Discard, 3)
	if got := a.LastResponseID(); got != "" {
		t.Fatalf("initial id = %q", got)
	}
	if got := a.LastDiagnostics(); got != nil {
		t.Fatalf("initial diagnostics = %+v", got)
	}
	a.recordResponsesResult(llm.Response{
		Usage:      &llm.Usage{InputTokens: llm.IntPtr(100)},
		ResponseID: "resp_123",
		CacheDiagnostics: &llm.ResponsesCacheDiagnostics{
			Type: "cache_miss", Reason: "tools_changed",
			CacheMissedTokens: llm.IntPtr(10),
		},
	})
	if got := a.LastResponseID(); got != "resp_123" {
		t.Fatalf("id = %q", got)
	}
	diag := a.LastDiagnostics()
	if diag == nil || diag.Type != "cache_miss" || diag.Reason != "tools_changed" {
		t.Fatalf("diagnostics = %+v", diag)
	}
	// A result without Responses metadata clears the previous id/diagnostics
	// so callers never chain from a stale baseline.
	a.recordResponsesResult(llm.Response{Usage: &llm.Usage{InputTokens: llm.IntPtr(10)}})
	if got := a.LastResponseID(); got != "" {
		t.Fatalf("empty result must clear id, got %q", got)
	}
	if got := a.LastDiagnostics(); got != nil {
		t.Fatalf("empty result must clear diagnostics, got %+v", got)
	}
}

func TestPreparedRequestWiresResponsesOptInsBehindFlags(t *testing.T) {
	newAgent := func() *Agent {
		a := New(&usageProvider{}, "test", &skillToolset{}, trace.New(io.Discard, false), io.Discard, 3)
		a.messages = []llm.Message{{Role: "user", Content: "hi"}}
		return a
	}
	// Default: no opt-ins even with a last id.
	a := newAgent()
	a.recordResponsesResult(llm.Response{ResponseID: "resp_123", Usage: &llm.Usage{InputTokens: llm.IntPtr(10)}})
	t.Setenv("QCODE_RESPONSES_DIAGNOSTICS", "")
	prep := a.prepareNormalRequest(context.Background(), "")
	if prep.Request.ResponsesOptions().ReportCacheComparison || prep.Request.ResponsesOptions().ComparisonResponseID != "" || prep.Request.ResponsesOptions().PreviousResponseID != "" || prep.Request.ResponsesOptions().StoreResponses {
		t.Fatalf("default must stay stateless: %+v", prep.Request)
	}
	// Diagnostics flag reuses last id as comparison baseline.
	a = newAgent()
	a.recordResponsesResult(llm.Response{ResponseID: "resp_123", Usage: &llm.Usage{InputTokens: llm.IntPtr(10)}})
	t.Setenv("QCODE_RESPONSES_DIAGNOSTICS", "1")
	prep = a.prepareNormalRequest(context.Background(), "")
	if !prep.Request.ResponsesOptions().ReportCacheComparison || prep.Request.ResponsesOptions().ComparisonResponseID != "resp_123" {
		t.Fatalf("diagnostics flag must set comparison: %+v", prep.Request)
	}
	if prep.Request.ResponsesOptions().PreviousResponseID != "" {
		t.Fatalf("diagnostics must not imply continuation: %+v", prep.Request)
	}
	// No continuation auto-wiring: full history + previous_response_id would
	// duplicate every prior turn server-side, so delta sending is deferred
	// and the agent stays diagnostics-only.
	a = newAgent()
	a.recordResponsesResult(llm.Response{ResponseID: "resp_456", Usage: &llm.Usage{InputTokens: llm.IntPtr(10)}})
	t.Setenv("QCODE_RESPONSES_DIAGNOSTICS", "")
	prep = a.prepareNormalRequest(context.Background(), "")
	if prep.Request.ResponsesOptions().PreviousResponseID != "" || prep.Request.ResponsesOptions().StoreResponses {
		t.Fatalf("agent must not auto-chain previous_response_id (delta deferred): %+v", prep.Request)
	}
}

func TestFailedTurnDoesNotSeedBaseline(t *testing.T) {
	// Mirrors agent.go gating: completed turns seed the baseline via
	// recordResponsesResult, failed/truncated turns only count usage via
	// recordUsage and must leave the completed baseline untouched.
	a := New(&usageProvider{}, "test", &skillToolset{}, trace.New(io.Discard, false), io.Discard, 3)
	a.recordResponsesResult(llm.Response{
		ResponseID: "resp_ok", Usage: &llm.Usage{InputTokens: llm.IntPtr(100)},
		CacheDiagnostics: &llm.ResponsesCacheDiagnostics{Type: "cache_hit"},
	})
	a.recordUsage(&llm.Usage{InputTokens: llm.IntPtr(50)}, context.Canceled)
	if got := a.LastResponseID(); got != "resp_ok" {
		t.Fatalf("failed turn overwrote baseline, got %q", got)
	}
	if diag := a.LastDiagnostics(); diag == nil || diag.Type != "cache_hit" {
		t.Fatalf("failed turn overwrote diagnostics: %+v", diag)
	}
}

func TestRecentUsageRollingWindowAndIsolation(t *testing.T) {
	a := New(&usageProvider{}, "gpt-6.2-sol", &skillToolset{}, trace.New(io.Discard, false), io.Discard, 3)
	if got := a.RecentUsage(); len(got) != 0 {
		t.Fatalf("initial recent usage = %+v, want empty", got)
	}
	// Record 7 requests so only #3..#7 remain in the rolling 5-request window.
	for i := 1; i <= 3; i++ {
		a.recordResponsesResult(llm.Response{
			Usage: llm.NewUsage(llm.IntPtr(i*100), llm.IntPtr(10), llm.IntPtr(0), llm.IntPtr(i*50), nil, nil),
			CacheDiagnostics: &llm.ResponsesCacheDiagnostics{
				Type:   "cache_miss",
				Reason: "input_changed",
			},
		})
	}
	// #4: explicit zeros with cache_hit.
	a.recordResponsesResult(llm.Response{
		Usage:            llm.NewUsage(llm.IntPtr(0), llm.IntPtr(0), llm.IntPtr(0), llm.IntPtr(0), llm.IntPtr(0), nil),
		CacheDiagnostics: &llm.ResponsesCacheDiagnostics{Type: "cache_hit"},
	})
	// #5: model switch + Anthropic-style explicit uncached input, unknown cache-write.
	a.model = "qwen3.6-plus"
	a.recordUsage(llm.NewUsage(llm.IntPtr(1000), llm.IntPtr(50), llm.IntPtr(800), nil, llm.IntPtr(200), nil), nil)
	// #6: missing usage (all unknown).
	a.model = "llama3"
	a.recordUsage(nil, nil)
	// #7: failed request with partial usage and diagnostics (must not seed LastResponseID).
	a.model = "gpt-6.2-sol"
	a.recordUsageDetail(
		llm.NewUsage(llm.IntPtr(500), nil, llm.IntPtr(400), nil, nil, nil),
		context.Canceled,
		llm.CacheComparisonRequested,
		&llm.ResponsesCacheDiagnostics{Type: "cache_hit"},
	)

	recent := a.RecentUsage()
	if len(recent) != 5 {
		t.Fatalf("len(recent) = %d, want 5: %+v", len(recent), recent)
	}
	wantIndices := []int{3, 4, 5, 6, 7}
	for i, wantIdx := range wantIndices {
		if recent[i].Index != wantIdx {
			t.Fatalf("recent[%d].Index = %d, want %d", i, recent[i].Index, wantIdx)
		}
	}
	// #3: input=300, cached=0, write=150, uncached=unknown, diag=cache_miss(input_changed).
	if in, ok := recent[0].Usage.KnownInput(); !ok || in != 300 {
		t.Fatalf("#3 input = (%d, %v)", in, ok)
	}
	if cr, ok := recent[0].Usage.KnownCacheRead(); !ok || cr != 0 {
		t.Fatalf("#3 cache-read = (%d, %v)", cr, ok)
	}
	if cw, ok := recent[0].Usage.KnownCacheWrite(); !ok || cw != 150 {
		t.Fatalf("#3 cache-write = (%d, %v)", cw, ok)
	}
	if _, ok := recent[0].Usage.KnownUncached(); ok {
		t.Fatalf("#3 uncached should be unknown")
	}
	if recent[0].CacheDiagnostics == nil || recent[0].CacheDiagnostics.Type != "cache_miss" || recent[0].CacheDiagnostics.Reason != "input_changed" {
		t.Fatalf("#3 diag = %+v", recent[0].CacheDiagnostics)
	}
	// #4: explicit zeros stay reported (ok==true, value==0).
	if uc, ok := recent[1].Usage.KnownUncached(); !ok || uc != 0 {
		t.Fatalf("#4 explicit-zero uncached = (%d, %v)", uc, ok)
	}
	// #5: model recorded, uncached=200, cache-write unknown.
	if recent[2].Model != "qwen3.6-plus" {
		t.Fatalf("#5 model = %q", recent[2].Model)
	}
	if uc, ok := recent[2].Usage.KnownUncached(); !ok || uc != 200 {
		t.Fatalf("#5 uncached = (%d, %v)", uc, ok)
	}
	if _, ok := recent[2].Usage.KnownCacheWrite(); ok {
		t.Fatalf("#5 cache-write should be unknown")
	}
	// #6: missing usage stays nil (all unknown).
	if recent[3].Usage != nil || recent[3].Failed {
		t.Fatalf("#6 = %+v, want nil usage and Failed=false", recent[3])
	}
	// #7: failed flag set, partial usage and diagnostics preserved.
	if !recent[4].Failed || recent[4].CacheDiagnostics == nil || recent[4].CacheDiagnostics.Type != "cache_hit" {
		t.Fatalf("#7 = %+v", recent[4])
	}

	// Mutating the returned snapshot must not affect stored records.
	*recent[0].Usage.InputTokens = 999999
	recent[0].CacheDiagnostics.Type = "mutated"
	again := a.RecentUsage()
	if in, _ := again[0].Usage.KnownInput(); in != 300 || again[0].CacheDiagnostics.Type != "cache_miss" {
		t.Fatalf("stored recent usage was mutated: %+v", again[0])
	}

	// Reset clears the rolling buffer.
	a.ResetSession()
	if got := a.RecentUsage(); len(got) != 0 {
		t.Fatalf("after ResetSession recent usage = %+v, want empty", got)
	}
}
