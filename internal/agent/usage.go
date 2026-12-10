package agent

import (
	"context"
	"sync"
	"time"

	"qcode/internal/llm"
)

const maxRecentUsage = 5

type usageTracker struct {
	usageMu      sync.RWMutex
	sessionUsage llm.SessionUsage
	// recentUsage keeps the rolling last maxRecentUsage request snapshots in
	// chronological order for /usage diagnostics. In-memory only; cleared on
	// reset and restore.
	recentUsage []llm.RequestUsage
	// lastResponseID is the most recent Responses id (resp_...) when the
	// provider reported one. It seeds opt-in PreviousResponseID /
	// ComparisonResponseID flows (issue #116). Diagnostic ids expire
	// quickly; a missing id simply means the next request omits the opt-in.
	lastResponseID string
	// lastDiagnostics is the most recent prompt_cache_diagnostics, if any.
	// Diagnostic counts can differ from usage counts; billing always follows
	// Usage, never diagnostics.
	lastDiagnostics      *llm.ResponsesCacheDiagnostics
	lastComparisonStatus llm.CacheComparisonStatus
}

type runUsageKey struct{}

type runUsage struct {
	usage         llm.SessionUsage
	modelDuration time.Duration
}

// RunWithUsage is Run with the prompt's output token count and cumulative
// model call duration. Output tokens are nil if the run fails, makes no model
// calls, or any provider call omits its output count.
func (a *Agent) RunWithUsage(ctx context.Context, userText string) (*int, time.Duration, error) {
	return a.runWithUsage(ctx, userText, nil)
}

func (a *Agent) runWithUsage(ctx context.Context, userText string, input *taskInput) (*int, time.Duration, error) {
	var run runUsage
	err := a.runWithInput(context.WithValue(ctx, runUsageKey{}, &run), userText, input)
	if err != nil || run.usage.Requests == 0 || run.usage.OutputReported != run.usage.Requests || run.modelDuration <= 0 {
		return nil, 0, err
	}
	return llm.IntPtr(run.usage.OutputTokens), run.modelDuration, nil
}

// completeWithRunUsage collects only calls made with this prompt's context,
// including automatic compaction. Session-wide accounting is unchanged.
func (a *Agent) completeWithRunUsage(ctx context.Context, request llm.Request, stream llm.StreamCallback) (llm.Response, error) {
	started := time.Now()
	response, err := a.provider.Complete(ctx, request, stream)
	elapsed := time.Since(started)
	if run, ok := ctx.Value(runUsageKey{}).(*runUsage); ok {
		run.usage.AddResult(response.Usage, err)
		run.modelDuration += elapsed
	}
	return response, err
}

// SessionUsage is safe to read while this agent is running in another tab.
func (a *usageTracker) SessionUsage() llm.SessionUsage {
	a.usageMu.RLock()
	defer a.usageMu.RUnlock()
	return a.sessionUsage
}

// recordUsage aggregates exactly one provider completion into the session
// total. Callers invoke it once per Complete result (normal turns, each
// compaction attempt, learning calls); stream snapshots never aggregate
// separately. Failures without usage are recorded separately. A
// failed call that still carried valid usage keeps that usage. Only one
// provider-level completion is promised: internal provider retries (for
// example auth refreshes) are not visible here and carry no billing claim.
// Per-request Usage pointers are treated as immutable once published and are
// never mutated; the session snapshot copied for trace/UI readers is a plain
// value struct with no shared maps or pointers.
func (a *Agent) recordUsage(usage *llm.Usage, err error) {
	a.recordUsageDetail(usage, err, "", nil)
}

func (a *Agent) recordUsageDetail(usage *llm.Usage, err error, status llm.CacheComparisonStatus, diag *llm.ResponsesCacheDiagnostics) {
	defer a.publishCheckpoint()
	total := a.addUsageRecord(a.model, usage, err, status, diag)
	provider := ""
	if a.provider != nil {
		provider = a.provider.Name()
	}
	a.trace.Usage(provider, a.model, llm.NormalizeUsage(usage), total)
}

// recordResponsesResult records usage plus opt-in Responses observability
// (issue #116): the completed response id for future previous_response_id /
// comparison flows, and prompt_cache_diagnostics for the debug trace.
// Call only for completed responses; truncated/failed partials must not
// seed the baseline. Diagnostics never affect billing; usage remains the
// source of truth.
func (a *Agent) recordResponsesResult(response llm.Response) {
	a.recordResponsesCompleted(response)
	provider := ""
	if a.provider != nil {
		provider = a.provider.Name()
	}
	a.trace.CacheDiagnostics(provider, a.model, response.ResponseID, response.ComparisonStatus, response.CacheDiagnostics)
}

func (a *Agent) recordResponsesCompleted(response llm.Response) {
	defer a.publishCheckpoint()
	total := a.addCompletedResponse(a.model, response)
	provider := ""
	if a.provider != nil {
		provider = a.provider.Name()
	}
	a.trace.Usage(provider, a.model, llm.NormalizeUsage(response.Usage), total)
}

// RecentUsage returns up to the last five request usage records for this agent
// in chronological order (oldest to newest). Safe to read concurrently.
func (a *usageTracker) RecentUsage() []llm.RequestUsage {
	a.usageMu.RLock()
	defer a.usageMu.RUnlock()
	if len(a.recentUsage) == 0 {
		return nil
	}
	out := make([]llm.RequestUsage, len(a.recentUsage))
	for i, rec := range a.recentUsage {
		rec.Usage = rec.Usage.Clone()
		rec.CacheDiagnostics = rec.CacheDiagnostics.Clone()
		out[i] = rec
	}
	return out
}

// LastResponseID returns the most recent completed Responses id, or "" when
// the last completed response did not report one. Truncated/failed partials
// never update it.
func (a *usageTracker) LastResponseID() string {
	a.usageMu.RLock()
	defer a.usageMu.RUnlock()
	return a.lastResponseID
}

// LastDiagnostics returns the most recent completed prompt_cache_diagnostics,
// or nil when the last completed response did not report any.
func (a *usageTracker) LastDiagnostics() *llm.ResponsesCacheDiagnostics {
	_, diag := a.LastCacheComparison()
	return diag
}

// LastCacheComparison returns the request path and server report from the
// same completed turn, including when the server omitted its report.
func (a *usageTracker) LastCacheComparison() (llm.CacheComparisonStatus, *llm.ResponsesCacheDiagnostics) {
	a.usageMu.RLock()
	defer a.usageMu.RUnlock()
	return a.lastComparisonStatus, a.lastDiagnostics
}

func (a *usageTracker) addUsage(usage *llm.Usage, err error) llm.SessionUsage {
	return a.addUsageRecord("", usage, err, "", nil)
}

func (a *usageTracker) addUsageRecord(model string, usage *llm.Usage, err error, status llm.CacheComparisonStatus, diag *llm.ResponsesCacheDiagnostics) llm.SessionUsage {
	a.usageMu.Lock()
	defer a.usageMu.Unlock()
	return a.appendUsageLocked(model, usage, err, status, diag)
}

func (a *usageTracker) addCompletedResponse(model string, response llm.Response) llm.SessionUsage {
	a.usageMu.Lock()
	defer a.usageMu.Unlock()
	total := a.appendUsageLocked(model, response.Usage, nil, response.ComparisonStatus, response.CacheDiagnostics)
	a.lastResponseID = response.ResponseID
	a.lastDiagnostics = response.CacheDiagnostics.Clone()
	a.lastComparisonStatus = response.ComparisonStatus
	return total
}

func (a *usageTracker) appendUsageLocked(model string, usage *llm.Usage, err error, status llm.CacheComparisonStatus, diag *llm.ResponsesCacheDiagnostics) llm.SessionUsage {
	a.sessionUsage.AddResult(usage, err)
	total := a.sessionUsage
	entry := llm.RequestUsage{
		Index:            total.Requests,
		Model:            model,
		Usage:            llm.NormalizeUsage(usage).Clone(),
		Failed:           err != nil,
		ComparisonStatus: status,
		CacheDiagnostics: diag.Clone(),
	}
	a.recentUsage = append(a.recentUsage, entry)
	if len(a.recentUsage) > maxRecentUsage {
		a.recentUsage = append([]llm.RequestUsage(nil), a.recentUsage[len(a.recentUsage)-maxRecentUsage:]...)
	}
	return total
}

func (a *usageTracker) setDiagnostics(response llm.Response) {
	a.usageMu.Lock()
	a.lastResponseID = response.ResponseID
	a.lastDiagnostics = response.CacheDiagnostics.Clone()
	a.lastComparisonStatus = response.ComparisonStatus
	a.usageMu.Unlock()
}

func (a *usageTracker) resetUsage(total llm.SessionUsage) {
	a.usageMu.Lock()
	defer a.usageMu.Unlock()
	a.sessionUsage = total
	a.recentUsage = nil
	a.lastResponseID = ""
	a.lastDiagnostics = nil
	a.lastComparisonStatus = ""
}
