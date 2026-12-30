package agent

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"qcode/internal/llm"
	"qcode/internal/session"
	"qcode/internal/trace"
)

type batchSlot struct {
	started    bool
	call       llm.ToolCall
	run        func(context.Context) (llm.ToolResult, error)
	result     llm.ToolResult
	err        error
	duration   time.Duration
	text       string
	suspicious bool
}

// Serialize dispatch and the single commit point with SubmitPrompt. The
// callback only starts a goroutine or appends staged messages. No I/O,
// approvals, publication callbacks or waits under the manager lock.
func (c *taskInput) batchBoundary(ctx context.Context, commit func()) *steerMessage {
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
	case "write":
		return "Write"
	case "edit":
		return "Edit"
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

type batchSlots []batchSlot

func (slots batchSlots) progressSummary() string {
	var names []string
	for _, slot := range slots {
		name := parallelToolName(slot.call.Name)
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return fmt.Sprintf("Parallel %s (%d calls)", strings.Join(names, " + "), len(slots))
}

// A zero limit disables the read payload budget for mutations.
// Jobs are launched directly, never queued in a worker pool. Joining via
// done transfers ownership of exactly one indexed slot to the coordinator.
func (slots batchSlots) dispatch(ctx context.Context, input *taskInput, turn *toolTurn, workers, limit int) bool {
	localWorkers := min(workers, len(slots))
	done := make(chan int, localWorkers)
	var next, running, total int
	for {
		for next < len(slots) && running < localWorkers && turn.nextSteer == nil && ctx.Err() == nil && (limit == 0 || total <= limit) {
			index := next
			next++
			slot := &slots[index]
			if slot.err != nil {
				total += len(slot.err.Error())
				continue
			}
			turn.nextSteer = input.batchBoundary(ctx, func() {
				slot.started = true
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
		slot := &slots[<-done]
		running--
		total += len(slot.result.Output)
		for _, image := range slot.result.Images {
			total += len(image.Data)
		}
		if slot.err != nil {
			total += len(slot.err.Error())
		}
	}
	return limit != 0 && total > limit
}

func (a *Agent) recordBatch(slots batchSlots, batchDuration time.Duration, category trace.ActivityCategory) {
	batchLabel := fmt.Sprintf("Parallel (%d calls)", len(slots))
	failed := 0
	for _, slot := range slots {
		if !slot.started || slot.err != nil {
			failed++
		}
	}
	compact := batchLabel
	if batchDuration >= 100*time.Millisecond {
		compact += " · " + formatCompactDuration(batchDuration)
	}
	if failed > 0 {
		compact += fmt.Sprintf(" · %d failed", failed)
	}
	a.progressTask.Suspend()
	parent := a.trace.StartActivity(trace.Activity{
		Action:           "parallel",
		Start:            batchLabel,
		Completed:        batchLabel,
		CompactCompleted: compact,
		Category:         category,
		Duration:         batchDuration,
	})
	parent.End(nil)
	a.recordActivity(session.WorkActivity{Action: "parallel", Summary: batchLabel, Success: failed == 0})
}
