// Package session defines the shared, implementation-neutral contract between
// multi-agent orchestration and terminal presentation.
package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"qcode/internal/llm"
)

var (
	ErrInteractionWithdrawn = errors.New("interaction withdrawn by user steering")
	ErrUnknownAgent         = errors.New("unknown agent")
	ErrClosedAgent          = errors.New("closed agent")
	ErrAgentBusy            = errors.New("agent is not idle")
)

type InteractionKind string

const (
	InteractionDirectoryApproval InteractionKind = "directory_approval"
	InteractionQuestions         InteractionKind = "questions"
	InteractionPlanDecision      InteractionKind = "plan_decision"
	InteractionSkillPlanDecision InteractionKind = "skill_plan_decision"
)

type Interaction struct {
	TaskID     string          `json:"task_id,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	ID         string          `json:"id"`
	AgentID    string          `json:"agent_id"`
	Kind       InteractionKind `json:"kind"`
	Payload    json.RawMessage `json:"payload,omitempty"`
	CreatedAt  time.Time       `json:"created_at"`
}

type Resolution struct {
	Withdrawn     bool            `json:"withdrawn,omitempty"`
	InteractionID string          `json:"interaction_id"`
	Value         json.RawMessage `json:"value,omitempty"`
	ResolvedBy    string          `json:"resolved_by,omitempty"`
}

type InteractionWaiter interface {
	InteractionInfo() Interaction
	Wait(context.Context) (Resolution, error)
}

type Status string

const (
	StatusIdle               Status = "idle"
	StatusRunning            Status = "running"
	StatusWaitingForApproval Status = "waiting-for-approval"
	StatusCompleted          Status = "completed"
	StatusFailed             Status = "failed"
	StatusCancelled          Status = "cancelled"
	StatusClosing            Status = "closing"
	StatusClosed             Status = "closed"
)

type Summary struct {
	Provider     string    `json:"provider,omitempty"`
	Cwd          string    `json:"cwd,omitempty"`
	ActiveTaskID string    `json:"active_task_id,omitempty"`
	Progress     *Progress `json:"progress,omitempty"`
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Model        string    `json:"model"`
	Status       Status    `json:"status"`
	QueueDepth   int       `json:"queue_depth,omitempty"`
	CurrentTask  string    `json:"current_task,omitempty"`
	LastOutcome  string    `json:"last_outcome,omitempty"`
	ChangedFiles []string  `json:"changed_files,omitempty"`
	Error        string    `json:"error,omitempty"`
}

// Progress describes the current model operation, independently of task status.
// Summary contains safe presentation text, never tool arguments or output.
type Progress struct {
	Summary   string    `json:"summary"`
	StartedAt time.Time `json:"started_at"`
}

// Elapsed measures time in the current operation, rounded down to seconds.
func (p Progress) Elapsed(now time.Time) time.Duration {
	if p.StartedAt.IsZero() || now.Before(p.StartedAt) {
		return 0
	}
	return now.Sub(p.StartedAt).Truncate(time.Second)
}

// Submission identifies an accepted prompt and its position behind the
// currently running prompt. QueuePosition is zero when it starts immediately.
type Submission struct {
	Intent        SubmissionIntent `json:"intent,omitempty"`
	State         InputState       `json:"state,omitempty"`
	ParentTaskID  string           `json:"parent_task_id,omitempty"`
	RequestID     string           `json:"request_id"`
	TargetID      string           `json:"target_id"`
	QueuePosition int              `json:"queue_position"`
}

// QueuedPrompt is a pending request in an agent's FIFO queue.
type QueuedPrompt struct {
	Actor     string           `json:"actor,omitempty"`
	Intent    SubmissionIntent `json:"intent,omitempty"`
	State     InputState       `json:"state,omitempty"`
	Source    string           `json:"source,omitempty"`
	RequestID string           `json:"request_id"`
	Prompt    string           `json:"prompt"`
}

// PromptResult is the complete, untruncated result of one submitted prompt.
type PromptResult struct {
	RequestID string `json:"request_id"`
	TargetID  string `json:"target_id"`
	Response  string `json:"response,omitempty"`
}

// WorkActivity is a concise, user-facing tool event recorded for one request.
// Its summary matches the activity text shown in the terminal, not tool output.
type WorkActivity struct {
	Time    time.Time `json:"time"`
	Action  string    `json:"action"`
	Summary string    `json:"summary"`
	Success bool      `json:"success"`
}

const MaxWorkActivities = 256

type Event struct {
	// Closed marks final removal from the live roster, after cancellation exits.
	Closed bool
	// DirectoryChanged refreshes presentation without reporting task completion.
	DirectoryChanged bool
	Agent            Summary
	Duration         time.Duration
	// OutputTokens is the finished prompt's output token usage, if known.
	OutputTokens *int
	// ModelDuration is the cumulative time spent in model calls during the run.
	ModelDuration time.Duration
	// Consultation wakes consumers to read the durable consultation event log.
	Consultation bool
	// Delegated marks a worker completion already reported by the delegation log.
	Delegated bool
	// Delegation wakes consumers to read the durable delegation event log.
	// It is emitted when a delegated sub-agent task finishes and a callback
	// for main has been queued or merged.
	Delegation bool
	// Barrier is acknowledged after earlier presentation events are drained.
	Barrier chan struct{}
}

// WorkRecord retains one request independently of conversation compaction,
// result-cache eviction, and closing an agent tab.
type WorkRecord struct {
	// HelperOnly keeps a helper's journal entry out of main's model context
	// even after the helper changes folders or closes.
	HelperOnly          bool            `json:"helper_only,omitempty"`
	Source              string          `json:"source,omitempty"`
	Actor               string          `json:"actor,omitempty"`
	Steers              []SteeringInput `json:"steers,omitempty"`
	RequestID           string          `json:"request_id"`
	AgentID             string          `json:"agent_id"`
	AgentName           string          `json:"agent_name"`
	Model               string          `json:"model"`
	Prompt              string          `json:"prompt"`
	Response            string          `json:"response,omitempty"`
	ChangedFiles        []string        `json:"changed_files,omitempty"`
	Activities          []WorkActivity  `json:"activities,omitempty"`
	ActivitiesTruncated bool            `json:"activities_truncated,omitempty"`
	Status              string          `json:"status"`
	Error               string          `json:"error,omitempty"`
	Created             time.Time       `json:"created"`
	Started             time.Time       `json:"started,omitempty"`
	Finished            time.Time       `json:"finished,omitempty"`
	Consultation        bool            `json:"consultation,omitempty"`
}

type ConsultationEvent struct {
	Sequence  uint64        `json:"sequence"`
	AgentID   string        `json:"agent_id"`
	RequestID string        `json:"request_id,omitempty"`
	Status    string        `json:"status"`
	Error     string        `json:"error,omitempty"`
	Time      time.Time     `json:"time"`
	Elapsed   time.Duration `json:"elapsed_ns"`
}

type DelegationEvent struct {
	Sequence           uint64        `json:"sequence"`
	AgentID            string        `json:"agent_id"`
	RequestID          string        `json:"request_id,omitempty"`
	CallbackID         string        `json:"callback_id,omitempty"`
	CallbackBytes      int           `json:"callback_bytes,omitempty"`       // Entire queued prompt after merging.
	TotalCallbackBytes int64         `json:"total_callback_bytes,omitempty"` // Session total through this event.
	Status             string        `json:"status"`
	Error              string        `json:"error,omitempty"`
	Time               time.Time     `json:"time"`
	Elapsed            time.Duration `json:"elapsed_ns"`
}

type WorkHistory struct {
	NextRequestID  uint64
	Records        []WorkRecord
	SteeringEvents []SteeringEvent `json:"steering_events,omitempty"`
	Events         []ConsultationEvent
	Delegations    []DelegationEvent `json:"delegations,omitempty"`
}

// SubmissionIntent separates task FIFO work from input to the observed task.
type SubmissionIntent string

const (
	IntentAutomatic SubmissionIntent = "automatic"
	IntentSteer     SubmissionIntent = "steer"
	IntentQueue     SubmissionIntent = "queue"
)

type InputState string

const (
	InputRunning     InputState = "running"
	InputPending     InputState = "pending"
	InputReplanning  InputState = "replanning"
	InputDelivered   InputState = "delivered"
	InputSuperseded  InputState = "superseded"
	InputCancelled   InputState = "cancelled"
	InputInterrupted InputState = "interrupted"
)

// ImageLabels identifies attachments without exposing their contents to logs and queues.
func ImageLabels(count int) string {
	var labels strings.Builder
	for i := 1; i <= count; i++ {
		if i > 1 {
			labels.WriteByte(' ')
		}
		fmt.Fprintf(&labels, "[Image #%d]", i)
	}
	return labels.String()
}

type PromptSubmission struct {
	Images         []llm.Image      `json:"-"`
	AgentID        string           `json:"agent_id"`
	ObservedTaskID string           `json:"observed_task_id,omitempty"`
	Prompt         string           `json:"prompt"`
	Intent         SubmissionIntent `json:"intent"`
	Source         string           `json:"source,omitempty"`
	Actor          string           `json:"actor,omitempty"`
}
type SteeringInput struct {
	ID           string     `json:"id"`
	ParentTaskID string     `json:"parent_task_id"`
	Text         string     `json:"text"`
	Source       string     `json:"source,omitempty"`
	Actor        string     `json:"actor,omitempty"`
	State        InputState `json:"state"`
	Created      time.Time  `json:"created"`
	Updated      time.Time  `json:"updated"`
	Replaces     string     `json:"replaces,omitempty"`
	ReplacedBy   string     `json:"replaced_by,omitempty"`
}
type SteeringEvent struct {
	Sequence uint64        `json:"sequence"`
	AgentID  string        `json:"agent_id"`
	Input    SteeringInput `json:"input"`
}

// DebugTrace is a live-session export only. Request Messages and Tools are
// zero-based indices into Values. Published JSON payloads are immutable.
type DebugTrace struct {
	Values []json.RawMessage `json:"values"`
	Events []DebugEvent      `json:"events"`
}

type DebugEvent struct {
	Time      time.Time       `json:"time"`
	AgentID   string          `json:"agent_id"`
	RequestID string          `json:"request_id,omitempty"`
	Kind      string          `json:"kind"`
	Data      json.RawMessage `json:"data"`
	Error     string          `json:"error,omitempty"`
}
