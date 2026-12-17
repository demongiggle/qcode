package agent

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"qcode/internal/llm"
	"qcode/internal/session"
	"qcode/internal/trace"
	"qcode/internal/trust"
)

const (
	readWorkers        = 4
	maxStagedReadBytes = 128 << 20
	withheldRead       = "Withheld: read batch not released."
	skippedRead        = "Skipped: user steering superseded this read batch."
)

// Only a toolset that can bind a non-interactive, local-only operation may
// opt in. Never dispatch an arbitrary ExecuteDetailed based on the call name.
type localReadPreparer interface {
	PrepareLocalRead(context.Context, string, llm.ToolCall) (func(context.Context) (llm.ToolResult, error), error)
}

type readSlot struct {
	call       llm.ToolCall
	run        func(context.Context) (llm.ToolResult, error)
	result     llm.ToolResult
	err        error
	duration   time.Duration
	text       string
	suspicious bool
}

type readBatch struct {
	source localReadPreparer
	cwd    string
	slots  []readSlot
}

// No interaction, I/O or state change before the entire turn qualifies.
func (r *promptRun) localReadBatch(calls []llm.ToolCall) (*readBatch, bool) {
	if len(calls) < 2 || r.clarificationPending || r.planningQuestionsActive ||
		(r.injectionSeen && !r.injectionApprovedForRun) {
		return nil, false
	}
	base := r.agent.tools
	if managed, ok := base.(*managedToolset); ok {
		base = managed.base
	}
	source, ok := base.(localReadPreparer)
	if !ok {
		return nil, false
	}
	b := &readBatch{source: source, cwd: r.agent.WorkingDirectory(), slots: make([]readSlot, len(calls))}
	counts := make(map[string]int, len(r.identicalToolCalls))
	maps.Copy(counts, r.identicalToolCalls)
	recovery := r.recoveryInstruction
	for i, call := range calls {
		switch call.Name {
		case "read", "list", "search", "view_image":
		default:
			return nil, false
		}
		if !r.agent.modeAllowedTool(call.Name) || !toolEnabled(base, call.Name) {
			return nil, false
		}
		fingerprint := b.cwd + "\x00" + toolFingerprint(call)
		counts[fingerprint]++
		if counts[fingerprint] >= maxIdenticalToolCalls {
			return nil, false
		}
		if counts[fingerprint] == maxIdenticalToolCalls-1 {
			recovery = fmt.Sprintf(repeatedToolRecoveryTemplate, call.Name, counts[fingerprint])
		}
		b.slots[i].call = call
	}
	r.identicalToolCalls, r.recoveryInstruction = counts, recovery
	return b, true
}

// Serialize dispatch and the single commit point with SubmitPrompt. The
// callback only starts a goroutine or appends staged messages. No I/O,
// approvals, publication callbacks or waits under the manager lock.
func (c *taskInput) readBoundary(ctx context.Context, commit func()) *session.SteeringInput {
	if c != nil {
		c.manager.mu.Lock()
		defer c.manager.mu.Unlock()
		if item := c.takeLocked(false); item != nil {
			return item
		}
	}
	if ctx.Err() == nil {
		commit()
	}
	return nil
}

func parallelToolName(name string) string {
	switch name {
	case "read":
		return "Read"
	case "list":
		return "List"
	case "search":
		return "Search"
	case "view_image":
		return "View Image"
	}
	return ""
}

func (b *readBatch) progressSummary() string {
	var names []string
	for _, slot := range b.slots {
		name := parallelToolName(slot.call.Name)
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return fmt.Sprintf("Parallel %s (%d calls)", strings.Join(names, " + "), len(b.slots))
}

func (r *promptRun) executeReadBatch(ctx context.Context, b *readBatch) (toolTurn, error) {
	var turn toolTurn
	a := r.agent
	defer r.input.setToolCall("")
	for i := range b.slots {
		slot := &b.slots[i]
		if err := ctx.Err(); err != nil {
			return turn, err
		}
		if turn.nextSteer = r.input.take(false); turn.nextSteer != nil {
			return r.discardReads(ctx, b, turn, skippedRead)
		}
		r.input.setToolCall(slot.call.ID)
		slot.run, slot.err = b.source.PrepareLocalRead(ctx, b.cwd, slot.call)
		if errors.Is(slot.err, session.ErrInteractionWithdrawn) {
			turn.nextSteer = r.input.take(false)
			return r.discardReads(ctx, b, turn, skippedRead)
		}
		if errors.Is(slot.err, context.Canceled) {
			return turn, slot.err
		}
	}
	r.input.setToolCall("")
	a.reportProgress(b.progressSummary())
	started := time.Now()
	overflow := b.dispatch(ctx, r.input, &turn)
	batchDuration := time.Since(started)
	if err := ctx.Err(); err != nil {
		return turn, err
	}
	if turn.nextSteer == nil {
		turn.nextSteer = r.input.take(false)
	}
	if turn.nextSteer != nil {
		return r.discardReads(ctx, b, turn, skippedRead)
	}
	if overflow {
		return r.discardReads(ctx, b, turn, "Withheld: read batch exceeded the staging limit. Request fewer files.")
	}

	flagged := false
	for i := range b.slots {
		slot := &b.slots[i]
		slot.text = toolResultText(slot.result, slot.err)
		slot.suspicious = trust.Suspicious(slot.text) || (slot.err != nil && trust.Suspicious(slot.err.Error()))
		flagged = flagged || slot.suspicious
	}
	if flagged {
		// A release decision must not silently become authority for a
		// subsequent action, even when the warning was seen before.
		r.injectionSeen = true
		if turn.nextSteer = r.input.take(false); turn.nextSteer != nil {
			return r.discardReads(ctx, b, turn, skippedRead)
		}
		if !a.approveReadRelease(ctx, len(b.slots)) {
			turn.nextSteer = r.input.take(false)
			if turn.nextSteer != nil {
				return r.discardReads(ctx, b, turn, skippedRead)
			}
			return r.discardReads(ctx, b, turn, withheldRead)
		}
	}
	messages := make([]llm.Message, 0, len(b.slots)+1)
	var images []llm.Image
	for _, slot := range b.slots {
		messages = append(messages, toolResultMessage(slot.call, slot.text))
		images = append(images, slot.result.Images...)
	}
	if len(images) > 0 {
		messages = append(messages, loadedImagesMessage(images))
	}
	released := false
	turn.nextSteer = r.input.readBoundary(ctx, func() {
		a.messages = append(a.messages, messages...)
		released = true
	})
	if !released {
		return r.discardReads(ctx, b, turn, skippedRead)
	}
	a.publishContext()
	batchLabel := fmt.Sprintf("Parallel (%d calls)", len(b.slots))
	a.progressTask.Suspend()
	parent := a.trace.StartActivity(trace.Activity{
		Action:    "parallel",
		Start:     batchLabel,
		Completed: batchLabel,
		Category:  trace.ActivityRead,
		Duration:  batchDuration,
	})
	parent.End(nil)
	batchOK := true
	for _, slot := range b.slots {
		if slot.err != nil {
			batchOK = false
			break
		}
	}
	a.recordActivity(session.WorkActivity{Action: "parallel", Summary: batchLabel, Success: batchOK})
	for _, slot := range b.slots {
		details, activity, span := a.startToolActivity(slot.call, true, slot.duration)
		span.End(slot.err)
		if slot.suspicious {
			a.noteSuspicious("tool:"+slot.call.Name, slot.text)
			activity.EndWithUntrustedOutput(slot.err, slot.result.Output)
		} else {
			activity.EndWithOutput(slot.err, slot.result.Output)
		}
		a.recordActivity(session.WorkActivity{Action: details.Action, Summary: details.Completed, Success: slot.err == nil})
	}
	turn.nextSteer = r.input.take(false)
	return turn, nil
}

// Jobs are launched directly, never queued in a worker pool. Joining via
// done transfers ownership of exactly one indexed slot to the coordinator.
func (b *readBatch) dispatch(ctx context.Context, input *taskInput, turn *toolTurn) bool {
	done := make(chan int, readWorkers)
	var next, running, total int
	for {
		for next < len(b.slots) && running < readWorkers && turn.nextSteer == nil && ctx.Err() == nil && total <= maxStagedReadBytes {
			index := next
			next++
			slot := &b.slots[index]
			if slot.err != nil {
				total += len(slot.err.Error())
				continue
			}
			turn.nextSteer = input.readBoundary(ctx, func() {
				running++
				go func() {
					slotStart := time.Now()
					slot.result, slot.err = slot.run(ctx)
					slot.duration = time.Since(slotStart)
					done <- index
				}()
			})
		}
		if running == 0 {
			break
		}
		slot := &b.slots[<-done]
		running--
		total += len(slot.result.Output)
		for _, image := range slot.result.Images {
			total += len(image.Data)
		}
		if slot.err != nil {
			total += len(slot.err.Error())
		}
	}
	return total > maxStagedReadBytes
}

func (r *promptRun) discardReads(ctx context.Context, b *readBatch, turn toolTurn, reason string) (toolTurn, error) {
	if err := ctx.Err(); err != nil {
		return turn, err
	}
	for _, slot := range b.slots {
		r.agent.messages = append(r.agent.messages, llm.Message{Role: "tool", Name: slot.call.Name, ToolCallID: slot.call.ID, Content: reason})
	}
	r.agent.publishContext()
	return turn, nil
}

func (a *Agent) approveReadRelease(ctx context.Context, count int) bool {
	a.artifactMu.RLock()
	questioner := a.questioner
	a.artifactMu.RUnlock()
	if questioner == nil {
		return false
	}
	answers, err := questioner(ctx, []Question{{
		Text:    fmt.Sprintf("Possible prompt injection in a batch of %d local reads. Release all results, including images, to the model and transcript? This does not approve future tool actions.", count),
		Options: []string{"Withhold batch", "Release batch"},
	}})
	return err == nil && len(answers) == 1 && answers[0] == "Release batch"
}
