package agent

import (
	"context"
	"time"

	"qcode/internal/llm"
	"qcode/internal/trace"
)

// Workers must be local, independent and incapable of asking for approval.
type localWritePreparer interface {
	PrepareLocalWrites(string, []llm.ToolCall) ([]func(context.Context) (llm.ToolResult, error), bool)
}

func (r *promptRun) tryWriteBatch(ctx context.Context, calls []llm.ToolCall) (toolTurn, bool) {
	var turn toolTurn
	if len(calls) < 2 || r.clarificationPending || r.planningQuestionsActive || (r.injectionSeen && !r.injectionApprovedForRun) {
		return turn, false
	}
	a := r.agent
	base := a.tools
	managed, _ := base.(*managedToolset)
	if managed != nil {
		base = managed.base
	}
	source, ok := base.(localWritePreparer)
	if !ok {
		return turn, false
	}
	cwd := a.WorkingDirectory()
	fingerprints := make([]string, len(calls))
	for i, call := range calls {
		if (call.Name != "write" && call.Name != "edit") || !a.modeAllowedTool(call.Name) || !toolEnabled(base, call.Name) {
			return turn, false
		}
		fingerprints[i] = cwd + "\x00" + toolFingerprint(call)
		// Preserve the serial recovery warning and repeat limit.
		if r.identicalToolCalls[fingerprints[i]] != 0 {
			return turn, false
		}
	}
	slots, elapsed := r.dispatchWrites(ctx, managed, source, cwd, calls, &turn)
	if slots == nil {
		return turn, false
	}
	// Unlike reads, completed mutations must be reported even after cancellation.
	a.recordBatch(slots, elapsed, trace.ActivityWrite)
	lastStarted := -1
	for i, slot := range slots {
		if slot.started {
			lastStarted = i
		}
	}
	for i, slot := range slots {
		if !slot.started {
			reason := "Skipped: user steering arrived before this action started."
			if ctx.Err() != nil {
				reason = "Skipped: cancelled before this action started."
			}
			a.messages = append(a.messages, llm.Message{Role: "tool", Name: slot.call.Name, ToolCallID: slot.call.ID, Content: reason})
			continue
		}
		r.identicalToolCalls[fingerprints[i]]++
		details, activity, span := a.startToolActivity(slot.call, true, i == lastStarted, slot.duration)
		a.endToolActivity(details, activity, span, slot.result, slot.err)
		r.finishTool(slot.call, fingerprints[i], slot.result, slot.err, &turn)
	}
	if !slots[len(slots)-1].started {
		a.publishContext()
	}
	if turn.nextSteer == nil {
		turn.nextSteer = r.input.take(false)
	}
	return turn, true
}

func (r *promptRun) dispatchWrites(ctx context.Context, managed *managedToolset, source localWritePreparer, cwd string, calls []llm.ToolCall, turn *toolTurn) (batchSlots, time.Duration) {
	// Hold the same exclusion as a serial mutation across both the identity
	// checks and the last worker. Never retry serially after dispatch.
	if managed != nil {
		managed.manager.workspace.Lock()
		defer managed.manager.workspace.Unlock()
	}
	jobs, ok := source.PrepareLocalWrites(cwd, calls)
	if !ok || len(jobs) != len(calls) {
		return nil, 0
	}
	slots := make(batchSlots, len(calls))
	for i, job := range jobs {
		slots[i] = batchSlot{call: calls[i], run: job}
	}
	r.agent.reportProgress(slots.progressSummary())
	start := time.Now()
	slots.dispatch(ctx, r.input, turn, r.agent.parallel.Limit(), 0)
	elapsed := time.Since(start)
	if managed != nil {
		var files []string
		for _, slot := range slots {
			files = append(files, slot.result.ChangedFiles...)
		}
		if len(files) > 0 {
			managed.manager.AddChangedFiles(managed.id, files...)
		}
	}
	return slots, elapsed
}
