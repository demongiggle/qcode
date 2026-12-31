package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"qcode/internal/llm"
	"qcode/internal/prompt"
	"qcode/internal/trace"
)

type planningDialogueProvider struct {
	messages []llm.Message
	requests []llm.Request
}

func (*planningDialogueProvider) Name() string { return "planning-dialogue" }
func (p *planningDialogueProvider) Complete(_ context.Context, request llm.Request, stream llm.StreamCallback) (llm.Response, error) {
	index := min(len(p.requests), len(p.messages)-1)
	p.requests = append(p.requests, request)
	message := p.messages[index]
	if message.Content != "" {
		stream(llm.StreamEvent{Kind: llm.StreamOutput, Text: message.Content})
	}
	return llm.Response{Message: message}, nil
}

func planningQuestionMessage() llm.Message {
	return llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
		ID: "ask", Name: "ask_questions",
		Arguments: json.RawMessage(`{"questions":[{"question":"Which store?","options":["SQLite","Postgres"]}]}`),
	}}}
}

func planningSubmissionMessage(mode ExecutionMode) llm.Message {
	call := llm.ToolCall{ID: "submit", Name: "propose_plan", Arguments: json.RawMessage(`{"title":"Storage","summary":"Use SQLite.","steps":["Configure SQLite."],"validation":["Run storage tests."]}`)}
	if mode == ModeSkillPlan {
		call.Name = "propose_skill"
		call.Arguments = json.RawMessage(`{"name":"storage","location":".qcode/skills","content":"---\ndescription: Configure storage.\n---\n\n# Storage\n\nConfigure SQLite and run storage tests."}`)
	}
	return llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{call}}
}

func setPlanningMode(a *Agent, mode ExecutionMode) {
	if mode == ModePlan {
		a.SetPlanMode(true)
	} else {
		a.SetSkillPlanMode(true)
	}
}

func TestPlanningQuestionClarificationLoop(t *testing.T) {
	for _, mode := range []ExecutionMode{ModePlan, ModeSkillPlan} {
		t.Run(string(mode), func(t *testing.T) {
			provider := &planningDialogueProvider{messages: []llm.Message{
				planningQuestionMessage(),
				{Role: "assistant", Content: "SQLite is local; Postgres runs as a shared service."},
				planningQuestionMessage(),
				{Role: "assistant", Content: "I recommend SQLite for this local application."},
				planningQuestionMessage(),
				planningSubmissionMessage(mode),
			}}
			var out bytes.Buffer
			a := New(provider, "model", &modeTestToolset{}, trace.New(io.Discard, false), &out, 8)
			setPlanningMode(a, mode)
			replies := []string{"What is the difference?", "Which would you recommend?", "SQLite"}
			asked := 0
			a.SetQuestioner(func(_ context.Context, questions []Question) ([]string, error) {
				if asked >= len(replies) {
					t.Fatal("questionnaire repeated after the decision")
				}
				if len(questions) != 1 || questions[0].Text != "Which store?" || len(questions[0].Options) != 2 {
					t.Fatalf("question changed: %+v", questions)
				}
				if _, ok := a.LatestPlan(); ok {
					t.Fatal("plan submitted before the decision")
				}
				if _, ok := a.LatestSkillDraft(); ok {
					t.Fatal("skill submitted before the decision")
				}
				reply := replies[asked]
				asked++
				return []string{reply}, nil
			})
			if err := a.Run(context.Background(), "Plan storage for this local application"); err != nil {
				t.Fatal(err)
			}
			if asked != 3 || len(provider.requests) != 6 {
				t.Fatalf("loop ended early: asked=%d requests=%d", asked, len(provider.requests))
			}
			for i, index := range []int{1, 3, 5} {
				messages := provider.requests[index].Messages
				last := messages[len(messages)-1]
				if last.Role != "user" || last.Untrusted || !strings.Contains(last.Content, replies[i]) {
					t.Fatalf("reply was not direct user input: %+v", last)
				}
			}
			if strings.Count(provider.requests[2].Messages[0].Content, prompt.PlanningQuestionContinuation) != 2 {
				t.Fatal("explanation did not trigger a continuation instruction")
			}
			if strings.Count(a.messages[0].Content, prompt.PlanningQuestionContinuation) != 1 {
				t.Fatal("continuation instruction leaked into durable history")
			}
			if !strings.Contains(out.String(), "SQLite is local") || !strings.Contains(out.String(), "I recommend SQLite") {
				t.Fatalf("clarification was not displayed: %s", out.String())
			}
			if mode == ModePlan {
				if _, ready := a.TakePlanDecision(); !ready {
					t.Fatal("completed plan did not reach the implementation decision")
				}
			} else if _, ready := a.TakeSkillPlanDecision(); !ready {
				t.Fatal("completed draft did not reach the creation decision")
			}
		})
	}
}

func TestPlanningQuestionBatchDefersActionsUntilRepliesAreProcessed(t *testing.T) {
	for _, mode := range []ExecutionMode{ModePlan, ModeSkillPlan} {
		t.Run(string(mode), func(t *testing.T) {
			ask := planningQuestionMessage()
			ask.ToolCalls[0].Arguments = json.RawMessage(`{"questions":[{"question":"Which store?","options":["SQLite","Postgres"]},{"question":"Which directory?","options":["data/","db/"]}]}`)
			ask.ToolCalls = append(ask.ToolCalls,
				llm.ToolCall{ID: "read", Name: "read", Arguments: json.RawMessage(`{"path":"unrelated.go"}`)},
				planningSubmissionMessage(mode).ToolCalls[0],
			)
			provider := &planningDialogueProvider{messages: []llm.Message{ask, planningSubmissionMessage(mode)}}
			tools := &modeTestToolset{}
			a := New(provider, "model", tools, trace.New(io.Discard, false), io.Discard, 3)
			setPlanningMode(a, mode)
			a.SetQuestioner(func(context.Context, []Question) ([]string, error) {
				return []string{"What is the difference?", "data/"}, nil
			})
			if err := a.Run(context.Background(), "Plan storage"); err != nil {
				t.Fatal(err)
			}
			if tools.called != "" || len(provider.requests) != 2 {
				t.Fatalf("actions ran before processing replies: tools=%q requests=%d", tools.called, len(provider.requests))
			}
			messages := provider.requests[1].Messages
			for _, message := range messages[len(messages)-4 : len(messages)-1] {
				if message.Role != "tool" {
					t.Fatalf("tool-call pairing broken: %+v", messages)
				}
			}
			last := messages[len(messages)-1]
			if last.Role != "user" || last.Untrusted || !strings.Contains(last.Content, "What is the difference?") || !strings.Contains(last.Content, "data/") {
				t.Fatalf("batched replies lost: %+v", last)
			}
			for _, message := range messages[len(messages)-3 : len(messages)-1] {
				if !strings.Contains(message.Content, "deferred") {
					t.Fatalf("premature action was not deferred: %+v", message)
				}
			}
		})
	}
}

func TestPlanningQuestionLoopRespectsLimitsAndCancellation(t *testing.T) {
	for _, mode := range []ExecutionMode{ModePlan, ModeSkillPlan} {
		for _, cancel := range []bool{false, true} {
			name := string(mode) + "/step-limit"
			if cancel {
				name = string(mode) + "/cancel"
			}
			t.Run(name, func(t *testing.T) {
				provider := &planningDialogueProvider{messages: []llm.Message{
					planningQuestionMessage(), {Role: "assistant", Content: "Here is an explanation."},
				}}
				a := New(provider, "model", &modeTestToolset{}, trace.New(io.Discard, false), io.Discard, 3)
				setPlanningMode(a, mode)
				a.SetQuestioner(func(context.Context, []Question) ([]string, error) {
					if cancel {
						return nil, context.Canceled
					}
					return []string{"What is the difference?"}, nil
				})
				err := a.Run(context.Background(), "Plan storage")
				if cancel {
					if !errors.Is(err, context.Canceled) || len(provider.requests) != 1 {
						t.Fatalf("cancellation ignored: err=%v requests=%d", err, len(provider.requests))
					}
				} else if err == nil || !strings.Contains(err.Error(), "maximum of 3 model steps") || len(provider.requests) != 3 {
					t.Fatalf("step limit ignored: err=%v requests=%d", err, len(provider.requests))
				}
				if _, ready := a.TakePlanDecision(); ready {
					t.Fatal("incomplete planning triggered implementation")
				}
				if _, ready := a.TakeSkillPlanDecision(); ready {
					t.Fatal("incomplete planning triggered creation")
				}
			})
		}
	}
}

func TestPlanningStandaloneAnswerCanFinishWithoutQuestionnaire(t *testing.T) {
	provider := &planningDialogueProvider{messages: []llm.Message{{Role: "assistant", Content: "SQLite is local."}}}
	a := New(provider, "model", &modeTestToolset{}, trace.New(io.Discard, false), io.Discard, 3)
	a.SetPlanMode(true)
	if err := a.Run(context.Background(), "What is SQLite?"); err != nil {
		t.Fatal(err)
	}
	if len(provider.requests) != 1 {
		t.Fatal("standalone answer unnecessarily continued planning")
	}
}

func TestPlanningQuestionCombinedTextAndAskDefersQuestionnaire(t *testing.T) {
	for _, mode := range []ExecutionMode{ModePlan, ModeSkillPlan} {
		t.Run(string(mode), func(t *testing.T) {
			combined := planningQuestionMessage()
			combined.Content = "Good questions \u2014 let me answer those directly, then I'll re-confirm scope."
			provider := &planningDialogueProvider{messages: []llm.Message{
				planningQuestionMessage(),
				combined,
				{Role: "assistant", Content: "SQLite is local; Postgres runs as a shared service."},
				planningQuestionMessage(),
				planningSubmissionMessage(mode),
			}}
			var out bytes.Buffer
			a := New(provider, "model", &modeTestToolset{}, trace.New(io.Discard, false), &out, 8)
			setPlanningMode(a, mode)
			replies := []string{"What is the difference?", "SQLite"}
			asked := 0
			a.SetQuestioner(func(_ context.Context, questions []Question) ([]string, error) {
				if asked >= len(replies) {
					t.Fatal("questionnaire repeated after the decision")
				}
				reply := replies[asked]
				asked++
				return []string{reply}, nil
			})
			if err := a.Run(context.Background(), "Plan storage"); err != nil {
				t.Fatal(err)
			}
			if asked != 2 {
				t.Fatalf("questionnaire shown before answer was read: asked=%d requests=%d", asked, len(provider.requests))
			}
			if len(provider.requests) != 5 {
				t.Fatalf("combined answer and re-ask were not split: asked=%d requests=%d", asked, len(provider.requests))
			}
			// The deferred turn must not have invoked the questionnaire: the
			// tool result paired with the combined call reports deferral.
			combinedReq := provider.requests[2].Messages
			foundDeferred := false
			for _, message := range combinedReq {
				if message.Role == "tool" && strings.Contains(message.Content, "deferred") {
					foundDeferred = true
				}
			}
			if !foundDeferred {
				t.Fatalf("combined questionnaire was not deferred: %+v", combinedReq)
			}
			if !strings.Contains(out.String(), "Good questions") || !strings.Contains(out.String(), "SQLite is local") {
				t.Fatalf("answer was not shown before re-ask: %s", out.String())
			}
		})
	}
}

func planningQuestionWithText(id, text string) llm.Message {
	args, _ := json.Marshal(map[string]any{
		"questions": []map[string]any{{"question": text, "options": []string{"A", "B"}}},
	})
	return llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: id, Name: "ask_questions", Arguments: args}}}
}

func TestPlanningQuestionRoundLimitAndBudgetNotices(t *testing.T) {
	for _, mode := range []ExecutionMode{ModePlan, ModeSkillPlan} {
		t.Run(string(mode), func(t *testing.T) {
			submitTool := "propose_plan"
			if mode == ModeSkillPlan {
				submitTool = "propose_skill"
			}
			provider := &planningDialogueProvider{messages: []llm.Message{
				planningQuestionWithText("ask-1", "Round 1?"),
				planningQuestionWithText("ask-2", "Round 2?"),
				planningQuestionWithText("ask-3", "Round 3?"),
				planningQuestionWithText("ask-4", "Round 4 should be rejected?"),
				planningSubmissionMessage(mode),
			}}
			a := New(provider, "model", &modeTestToolset{}, trace.New(io.Discard, false), io.Discard, 8)
			setPlanningMode(a, mode)
			asked := 0
			a.SetQuestioner(func(context.Context, []Question) ([]string, error) {
				asked++
				return []string{"A"}, nil
			})
			if err := a.Run(context.Background(), "Plan with many rounds"); err != nil {
				t.Fatal(err)
			}
			if asked != maxPlanningQuestionRounds {
				t.Fatalf("asked = %d, want %d", asked, maxPlanningQuestionRounds)
			}
			if len(provider.requests) != 5 {
				t.Fatalf("requests = %d, want 5", len(provider.requests))
			}
			// Request 0: before any questions, no budget notice is injected.
			if strings.Contains(provider.requests[0].Messages[0].Content, "Planning question round") {
				t.Fatalf("unexpected budget notice before first round: %s", provider.requests[0].Messages[0].Content)
			}
			// Request 1 (after round 1): 2 rounds remaining.
			if !strings.Contains(provider.requests[1].Messages[0].Content, "Planning question rounds remaining for this request: 2.") {
				t.Fatalf("missing 2-remaining notice: %s", provider.requests[1].Messages[0].Content)
			}
			// Request 2 (after round 2): soft convergence notice with 1 remaining.
			if !strings.Contains(provider.requests[2].Messages[0].Content, "Planning question rounds remaining for this request: 1. Prefer calling "+submitTool+" now") {
				t.Fatalf("missing soft convergence notice: %s", provider.requests[2].Messages[0].Content)
			}
			// Request 3 (after round 3): limit reached notice.
			if !strings.Contains(provider.requests[3].Messages[0].Content, "Planning question round limit reached for this request.") {
				t.Fatalf("missing limit-reached notice: %s", provider.requests[3].Messages[0].Content)
			}
			// Request 4 (after rejected 4th ask_questions): tool error explains the limit, and ask_questions stays in tool schema.
			foundLimitErr := false
			for _, message := range provider.requests[4].Messages {
				if message.Role == "tool" && message.Name == "ask_questions" && strings.Contains(message.Content, "planning question round limit (3) reached") && strings.Contains(message.Content, submitTool) {
					foundLimitErr = true
				}
			}
			if !foundLimitErr {
				t.Fatalf("4th ask_questions did not return round limit error: %+v", provider.requests[4].Messages)
			}
			if !hasTool(a.enabledSchemas(), "ask_questions") {
				t.Fatal("ask_questions schema was dropped after hitting round limit")
			}

			// A new Run resets the planning round budget cleanly.
			provider2 := &planningDialogueProvider{messages: []llm.Message{
				planningQuestionWithText("ask-next", "Fresh request question?"),
				planningSubmissionMessage(mode),
			}}
			a.provider = provider2
			if err := a.Run(context.Background(), "Second planning request"); err != nil {
				t.Fatal(err)
			}
			if asked != maxPlanningQuestionRounds+1 {
				t.Fatalf("planning round budget did not reset on new Run: asked=%d", asked)
			}
		})
	}
}

func TestPlanningRepairsProseAndMalformedQuestions(t *testing.T) {
	for _, first := range []llm.Message{
		{Role: "assistant", Content: "Which store should the plan target?"},
		{Role: "assistant", Content: "要用哪個資料庫？"},
		{Role: "assistant", Content: "Which store?\n\n1. SQLite\n2. Postgres"},
		{Role: "assistant", ToolCalls: []llm.ToolCall{{Name: "ask_questions", ID: "bad", Arguments: json.RawMessage(`{"questions":[{"question":"Which store? Which directory?","choices":["SQLite","Postgres"]}]}`)}}},
	} {
		if len(first.ToolCalls) > 0 {
			// A plan batched after a malformed question must wait for its retry.
			first.ToolCalls = append(first.ToolCalls, planningSubmissionMessage(ModePlan).ToolCalls[0])
		}
		provider := &planningDialogueProvider{messages: []llm.Message{first, planningQuestionMessage(), planningSubmissionMessage(ModePlan)}}
		var activity bytes.Buffer
		a := New(provider, "model", &modeTestToolset{}, trace.New(&activity, false), io.Discard, 4)
		a.SetPlanMode(true)
		shown := 0
		a.SetQuestioner(func(_ context.Context, qs []Question) ([]string, error) {
			shown++
			if len(qs) != 1 || len(qs[0].Options) != 2 {
				t.Fatalf("questionnaire = %+v", qs)
			}
			return []string{"SQLite"}, nil
		})
		if err := a.Run(context.Background(), "Plan storage"); err != nil {
			t.Fatal(err)
		}
		if _, ok := a.LatestPlan(); !ok || shown != 1 || len(provider.requests) != 3 || a.planningQuestionRounds != 1 {
			t.Fatalf("plan=%v shown=%d rounds=%d requests=%d", ok, shown, a.planningQuestionRounds, len(provider.requests))
		}
		if !strings.Contains(activity.String(), "SQLite") || strings.Contains(activity.String(), "Continue with the user message") {
			t.Fatalf("activity preview = %s", activity.String())
		}
	}
}

func TestPlanningFollowupWithPreamble(t *testing.T) {
	followup := planningQuestionWithText("export", "Which export format?")
	followup.Content = "One more decision about exports."
	for _, tc := range []struct {
		name, reply string
		wantTurns   int
	}{
		{"selected option", "SQLite", 3},
		{"custom clarification", "Explain the alternatives", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			messages := []llm.Message{planningQuestionMessage(), followup}
			if tc.wantTurns == 4 {
				messages = append(messages, followup)
			}
			provider := &planningDialogueProvider{messages: append(messages, planningSubmissionMessage(ModePlan))}
			a := New(provider, "model", &modeTestToolset{}, trace.New(io.Discard, false), io.Discard, 5)
			a.SetPlanMode(true)
			shown := 0
			a.SetQuestioner(func(_ context.Context, qs []Question) ([]string, error) {
				shown++
				if shown == 1 {
					return []string{tc.reply}, nil
				}
				if qs[0].Text != "Which export format?" {
					t.Fatalf("unexpected followup %+v", qs)
				}
				return []string{"A"}, nil
			})
			if err := a.Run(context.Background(), "Plan storage and export"); err != nil {
				t.Fatal(err)
			}
			if _, ok := a.LatestPlan(); !ok || len(provider.requests) != tc.wantTurns || shown != 2 {
				t.Fatalf("plan=%v turns=%d shown=%d", ok, len(provider.requests), shown)
			}
		})
	}
}

func TestPlanningRepeatedProseQuestionStopsAfterRetry(t *testing.T) {
	provider := &planningDialogueProvider{messages: []llm.Message{{Role: "assistant", Content: "Which store?"}}}
	a := New(provider, "model", &modeTestToolset{}, trace.New(io.Discard, false), io.Discard, 8)
	a.SetPlanMode(true)
	err := a.Run(context.Background(), "Plan storage")
	if err == nil || !strings.Contains(err.Error(), "without opening the questionnaire") || len(provider.requests) != 2 {
		t.Fatalf("requests=%d err=%v", len(provider.requests), err)
	}
}

func TestPlanningMissingOptionsFallback(t *testing.T) {
	ask := planningQuestionMessage()
	ask.ToolCalls[0].Arguments = json.RawMessage(`{"questions":[{"question":"Which store?","options":["SQLite","Postgres"]},{"question":"Which directory?","options":[]}]}`)
	provider := &planningDialogueProvider{messages: []llm.Message{ask, ask, ask, planningSubmissionMessage(ModePlan)}}
	a := New(provider, "model", &modeTestToolset{}, trace.New(io.Discard, false), io.Discard, 5)
	a.SetPlanMode(true)
	shown := 0
	a.SetQuestioner(func(_ context.Context, qs []Question) ([]string, error) {
		shown++
		if len(provider.requests) != 3 || len(qs) != 2 || len(qs[0].Options) != 2 || len(qs[1].Options) != 0 || !qs[1].AllowCustom {
			t.Fatalf("unexpected questionnaire on turn %d: %+v", len(provider.requests), qs)
		}
		return []string{"SQLite", "data/"}, nil
	})
	if err := a.Run(context.Background(), "Plan storage"); err != nil {
		t.Fatal(err)
	}
	if shown != 1 || a.planningQuestionRounds != 1 || len(provider.requests) != 4 || a.questionOptionRetries != 0 {
		t.Fatalf("shown=%d rounds=%d requests=%d retries=%d", shown, a.planningQuestionRounds, len(provider.requests), a.questionOptionRetries)
	}
	for _, req := range provider.requests[1:3] {
		last := req.Messages[len(req.Messages)-1]
		if last.Role != "tool" || !strings.Contains(last.Content, "missing options for questions [2]") || !strings.Contains(last.Content, "retry ask_questions") {
			t.Fatalf("missing correction: %+v", last)
		}
	}
}

func TestPlanModeQuestionsMarkFirstOptionRecommended(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mode       ExecutionMode
		options    []string
		want       []string
		wantCustom bool
	}{
		{"plan untagged", ModePlan, []string{"SQLite", "Postgres"}, []string{"SQLite [recommend]", "Postgres"}, false},
		{"plan tag on second", ModePlan, []string{"SQLite", "Postgres [recommend]"}, []string{"SQLite [recommend]", "Postgres"}, false},
		{"plan tag case and duplicates", ModePlan, []string{"SQLite [Recommend]", "Postgres [recommend]"}, []string{"SQLite [recommend]", "Postgres"}, false},
		{"skill plan untagged", ModeSkillPlan, []string{"SQLite", "Postgres"}, []string{"SQLite", "Postgres"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := New(&planningDialogueProvider{messages: []llm.Message{{Role: "assistant", Content: "done"}}}, "model", &modeTestToolset{}, trace.New(io.Discard, false), io.Discard, 3)
			setPlanningMode(a, tc.mode)
			var shown []Question
			a.SetQuestioner(func(_ context.Context, questions []Question) ([]string, error) {
				shown = questions
				// Answer with the bare first label, as a typed reply would.
				return []string{stripRecommendLabel(questions[0].Options[0])}, nil
			})
			arguments, err := json.Marshal(map[string]any{
				"questions": []map[string]any{{"question": "Which store?", "options": tc.options}},
			})
			if err != nil {
				t.Fatal(err)
			}
			result, err := a.askQuestions(context.Background(), arguments)
			if err != nil {
				t.Fatal(err)
			}
			if len(shown) != 1 || strings.Join(shown[0].Options, "|") != strings.Join(tc.want, "|") {
				t.Fatalf("options = %v, want %v", shown, tc.want)
			}
			if result.CustomUserAnswer != tc.wantCustom {
				t.Fatalf("custom = %v, want %v (bare label should count as selecting the option)", result.CustomUserAnswer, tc.wantCustom)
			}
		})
	}
}

func TestPlanPromptPutsRecommendedOptionFirst(t *testing.T) {
	for name, text := range map[string]string{
		"PlanModeSuffix":   prompt.PlanModeSuffix,
		"AskQuestionsTool": prompt.AskQuestionsTool,
	} {
		lower := strings.ToLower(text)
		if !strings.Contains(lower, "recommend") || !strings.Contains(lower, "[recommend]") || !strings.Contains(lower, "first") {
			t.Fatalf("%s must instruct putting the recommended option first with [recommend]: %q", name, text)
		}
	}
	if strings.Contains(prompt.SkillPlanModeSuffix, "[recommend]") || strings.Contains(prompt.InteractiveModeSuffix, "[recommend]") {
		t.Fatal("[recommend] instruction leaked outside Plan mode")
	}
}
