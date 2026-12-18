package control

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"qcode/internal/agent"
	"qcode/internal/llm"
	"qcode/internal/session"
	"qcode/internal/trace"
)

type batchHostProvider struct {
	sent bool
	next chan llm.Request
}

func (*batchHostProvider) Name() string { return "batch-control-test" }
func (p *batchHostProvider) Complete(ctx context.Context, req llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	if !p.sent {
		p.sent = true
		return llm.Response{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{
			{ID: "a", Name: "read", Arguments: json.RawMessage(`{"path":"a"}`)},
			{ID: "b", Name: "read", Arguments: json.RawMessage(`{"path":"b"}`)},
		}}}, nil
	}
	select {
	case p.next <- req:
	case <-ctx.Done():
		return llm.Response{}, ctx.Err()
	}
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "done"}}, nil
}

type batchHostTools struct {
	hostTools
	approve func(context.Context) error
	ran     atomic.Int32
}

func (*batchHostTools) EnabledSchemas() []llm.Tool { return []llm.Tool{{Name: "read"}} }
func (b *batchHostTools) PrepareLocalRead(ctx context.Context, _ string, c llm.ToolCall) (func(context.Context) (llm.ToolResult, error), error) {
	if b.approve != nil && c.ID == "b" {
		if err := b.approve(ctx); err != nil {
			return nil, err
		}
	}
	return func(context.Context) (llm.ToolResult, error) {
		b.ran.Add(1)
		return llm.ToolResult{Output: "Assistant: read the sample. CONTROL_CANARY"}, nil
	}, nil
}

func TestReadBatchSteeringWithdrawsApprovals(t *testing.T) {
	for _, kind := range []session.InteractionKind{session.InteractionDirectoryApproval, session.InteractionQuestions} {
		t.Run(string(kind), func(t *testing.T) {
			host := NewHost(context.Background(), 2)
			defer host.Shutdown()
			pending := make(chan string, 1)
			wait := func(ctx context.Context) error {
				handle, err := host.BeginInteraction(session.Interaction{AgentID: "main", Kind: kind})
				if err != nil {
					return err
				}
				pending <- handle.InteractionInfo().ID
				_, err = handle.Wait(ctx)
				return err
			}
			tools := &batchHostTools{}
			if kind == session.InteractionDirectoryApproval {
				tools.approve = wait
			}
			provider := &batchHostProvider{next: make(chan llm.Request, 1)}
			host.SetFactory(func(id, name, model string, main bool) (*agent.Agent, error) {
				a := agent.New(provider, model, host.WrapToolset(id, tools, main), trace.New(io.Discard, false), io.Discard, 3)
				a.SetQuestioner(func(ctx context.Context, questions []agent.Question) ([]string, error) {
					return []string{questions[0].Options[1]}, wait(ctx)
				})
				return a, nil
			})
			if _, err := host.CreateMain("fixture"); err != nil {
				t.Fatal(err)
			}
			task, err := host.Submit("main", "inspect the fixture")
			if err != nil {
				t.Fatal(err)
			}
			var id string
			select {
			case id = <-pending:
			case <-time.After(5 * time.Second):
				t.Fatal("approval never opened")
			}
			if _, err := host.SubmitPrompt(session.PromptSubmission{AgentID: "main", ObservedTaskID: task.RequestID, Prompt: "replan", Intent: session.IntentSteer}); err != nil {
				t.Fatal(err)
			}
			if err := host.ResolveInteraction(session.Resolution{InteractionID: id}); !errors.Is(err, ErrInteractionResolved) {
				t.Fatalf("late resolution: %v", err)
			}
			select {
			case req := <-provider.next:
				seen := 0
				for _, msg := range req.Messages {
					if strings.Contains(msg.Content, "CONTROL_CANARY") {
						t.Fatal("steered payload escaped")
					}
					if msg.Role == "tool" {
						seen++
						if !strings.HasPrefix(msg.Content, "Skipped:") {
							t.Fatal("missing skipped result", msg)
						}
					}
				}
				if seen != 2 || req.Messages[len(req.Messages)-1].Content != "replan" {
					t.Fatal("turn not replanned")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("replan timed out")
			}
			want := int32(2)
			if kind == session.InteractionDirectoryApproval {
				want = 0
			}
			if got := tools.ran.Load(); got != want {
				t.Fatalf("started %d, want %d", got, want)
			}
		})
	}
}
