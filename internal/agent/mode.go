package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"qcode/internal/llm"
	"qcode/internal/prompt"
	"qcode/internal/session"
)

type modeState struct {
	artifactMu               sync.RWMutex
	planMode                 atomic.Bool
	skillPlanMode            atomic.Bool
	interactiveMode          atomic.Bool
	interactiveAvailable     atomic.Bool
	autoreviewEnabled        bool // Applied by the run goroutine.
	requestedAutoreview      atomic.Bool
	nonInteractiveNotice     atomic.Bool
	questionsAsked           int
	questionOptionRetries    int
	planningQuestionRounds   int
	askedQuestions           map[string]bool
	questioner               Questioner
	artifactVersion          uint64
	latestPlan               *Plan
	latestSkillDraft         *SkillDraft
	planDecisionPending      bool
	skillPlanDecisionPending bool
	latestTodo               *Todo
	todoVersion              uint64
}

// ExecutionMode controls the authority available to an agent request.
type ExecutionMode string

const (
	ModeAct       ExecutionMode = "act"
	ModePlan      ExecutionMode = "plan"
	ModeSkillPlan ExecutionMode = "skillplan"
)

// Plan is the latest complete plan submitted by a Plan-mode agent. It is kept
// as structured data so plan execution never has to guess which assistant message
// the user meant.
type Plan struct {
	Title         string   `json:"title"`
	Summary       string   `json:"summary"`
	Steps         []string `json:"steps"`
	Validation    []string `json:"validation"`
	OpenQuestions []string `json:"open_questions,omitempty"`
}

// SkillDraft is the complete, reviewable artifact produced in Skill Plan
// mode. Location is one of qcode's built-in skill roots.
type SkillDraft struct {
	Name     string `json:"name"`
	Location string `json:"location"`
	Content  string `json:"content"`
}

func (d SkillDraft) clone() SkillDraft { return d }

func renderSkillDraft(d SkillDraft) string {
	path := strings.TrimSuffix(d.Location, "/") + "/" + d.Name + "/SKILL.md"
	return fmt.Sprintf("# Skill draft: %s\n\nTarget: `%s`\n\n```markdown\n%s\n```", d.Name, path, strings.TrimSpace(d.Content))
}

func (p Plan) clone() Plan {
	p.Steps = append([]string(nil), p.Steps...)
	p.Validation = append([]string(nil), p.Validation...)
	p.OpenQuestions = append([]string(nil), p.OpenQuestions...)
	return p
}

func renderPlan(p Plan) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n%s\n\n## Implementation steps\n", p.Title, p.Summary)
	for i, step := range p.Steps {
		fmt.Fprintf(&b, "%d. %s\n", i+1, step)
	}
	b.WriteString("\n## Validation\n")
	for _, check := range p.Validation {
		fmt.Fprintf(&b, "- %s\n", check)
	}
	if len(p.OpenQuestions) > 0 {
		b.WriteString("\n## Open questions\n")
		for _, question := range p.OpenQuestions {
			fmt.Fprintf(&b, "- %s\n", question)
		}
	}
	return strings.TrimSpace(b.String())
}

// PlanMode reports whether this agent is currently read-only.
func (a *modeState) PlanMode() bool { return a.planMode.Load() }

// InteractiveMode reports whether normal-mode questions are enabled for this
// agent. The question tool also requires an interactive host.
func (a *modeState) InteractiveMode() bool { return a.interactiveMode.Load() }

func (a *modeState) InteractiveAvailable() bool { return a.interactiveAvailable.Load() }

func (a *Agent) SetInteractiveMode(enabled bool) {
	a.interactiveMode.Store(enabled)
	a.updateModeSystem()
}

func (a *Agent) SetInteractiveAvailable(available bool) {
	a.interactiveAvailable.Store(available)
	a.nonInteractiveNotice.Store(!available)
	a.updateModeSystem()
}

// SetAutoreviewEnabled schedules the review-decision suffix for the next run.
func (a *modeState) SetAutoreviewEnabled(enabled bool) {
	a.requestedAutoreview.Store(enabled)
}

func (a *Agent) applyRequestedAutoreview() {
	if enabled := a.requestedAutoreview.Load(); enabled != a.autoreviewEnabled {
		a.autoreviewEnabled = enabled
		a.updateModeSystem()
	}
}

func (a *Agent) skillToolExplicitlyDisabled() bool {
	if configurable, ok := a.tools.(ToggleableToolset); ok {
		return !configurable.ToolEnabled("skill")
	}
	return false
}

func (a *Agent) effectiveSkills() ([]prompt.SkillSummary, map[string]string) {
	skills := a.skillSelection()
	skillToolDisabled := a.skillToolExplicitlyDisabled()
	filtered := make(map[string]string, len(skills.bodies))
	var summaries []prompt.SkillSummary
	for _, skill := range skills.summaries {
		if skill.AlwaysLoad {
			summaries = append(summaries, skill)
			if body, ok := skills.bodies[skill.Name]; ok {
				filtered[skill.Name] = body
			}
			continue
		}
		if !skillToolDisabled {
			summaries = append(summaries, skill)
		}
	}
	return summaries, filtered
}

func (a *Agent) activeSkillPromptSection() string {
	summaries, bodies := a.effectiveSkills()
	return prompt.SkillPromptSection(summaries, bodies)
}

func (a *Agent) modeSystem() string {
	summaries, filtered := a.effectiveSkills()
	base := prompt.SystemForInteractiveWithAlways(summaries, filtered, a.PlanMode(), a.SkillPlanMode(), a.InteractiveMode(), a.interactiveAvailable.Load())
	if !a.PlanMode() && !a.SkillPlanMode() && a.nonInteractiveNotice.Load() {
		base += prompt.NonInteractiveSuffix
	}
	if !a.PlanMode() && !a.SkillPlanMode() && a.autoreviewEnabled {
		base += prompt.AutoreviewSuffix
	}
	return base
}

func (a *Agent) updateModeSystem() {
	a.system = a.modeSystem()
	if len(a.messages) > 0 && a.messages[0].Role == "system" {
		a.messages[0].Content = a.system
	}
	a.skillContext.reset(a.activeSkillPromptSection())
	a.invalidateContextUsage()
}

// syncSkillsPrompt applies a skill-selection or skill-tool change. Before the
// conversation has started it updates messages[0] directly; once turns exist
// it keeps messages[0] frozen so mid-conversation changes do not bust the
// prompt cache prefix, letting prepareNormalRequest emit an append-only delta.
func (a *Agent) syncSkillsPrompt() {
	if len(a.messages) <= 1 {
		a.updateModeSystem()
		return
	}
	a.system = a.modeSystem()
	a.invalidateContextUsage()
}

// SetPlanMode changes the agent's default mode for future requests. The TUI
// only exposes this while the agent is idle, so an active run cannot change
// authority midway through a request.
func (a *Agent) SetPlanMode(enabled bool) {
	a.modeState.setPlanMode(enabled)
	a.updateModeSystem()
}

func (a *modeState) setPlanMode(enabled bool) {
	a.artifactMu.Lock()
	defer a.artifactMu.Unlock()
	a.planMode.Store(enabled)
	if enabled {
		a.skillPlanMode.Store(false)
		a.skillPlanDecisionPending = false
	} else {
		a.planDecisionPending = false
	}
}

// SkillPlanMode reports whether this agent is designing a qcode skill in the
// read-only guided workflow.
func (a *modeState) SkillPlanMode() bool { return a.skillPlanMode.Load() }

// SetSkillPlanMode changes the default mode for future requests. Skill Plan
// and implementation Plan modes are mutually exclusive.
func (a *Agent) SetSkillPlanMode(enabled bool) {
	a.modeState.setSkillPlanMode(enabled)
	a.updateModeSystem()
}

func (a *modeState) setSkillPlanMode(enabled bool) {
	a.artifactMu.Lock()
	defer a.artifactMu.Unlock()
	a.skillPlanMode.Store(enabled)
	if enabled {
		a.planMode.Store(false)
		a.planDecisionPending = false
	} else {
		a.skillPlanDecisionPending = false
	}
}

// LatestSkillDraft returns a copy of the most recently submitted draft.
func (a *modeState) LatestSkillDraft() (SkillDraft, bool) {
	a.artifactMu.RLock()
	defer a.artifactMu.RUnlock()
	if a.latestSkillDraft == nil {
		return SkillDraft{}, false
	}
	return a.latestSkillDraft.clone(), true
}

// LatestSkillDraftParts exposes the draft through primitive return values so
// UI packages can consume it without depending on Agent's concrete type.
func (a *modeState) LatestSkillDraftParts() (name, location, content string, ok bool) {
	draft, ok := a.LatestSkillDraft()
	return draft.Name, draft.Location, draft.Content, ok
}

// LatestSkillDraftText returns a reviewable rendering of the current draft.
func (a *modeState) LatestSkillDraftText() (string, bool) {
	draft, ok := a.LatestSkillDraft()
	if !ok {
		return "", false
	}
	return renderSkillDraft(draft), true
}

// ClearLatestSkillDraft starts a fresh guided skill-design flow.
func (a *Agent) ClearLatestSkillDraft() {
	a.replaceSkillDraft(nil)
	a.publishCheckpoint()
}

func (a *Agent) saveSkillDraft(draft SkillDraft) {
	a.replaceSkillDraft(&draft)
	a.publishCheckpoint()
}

// TakeSkillPlanDecision returns the latest draft once when the interactive
// host should ask whether to create it or remain in Skill Plan mode.
func (a *modeState) TakeSkillPlanDecision() (string, bool) {
	text, _, ready := a.TakeModeDecision(session.InteractionSkillPlanDecision)
	return text, ready
}

// LatestPlan returns a copy of the executable plan, if one has been saved.
func (a *modeState) LatestPlan() (Plan, bool) {
	a.artifactMu.RLock()
	defer a.artifactMu.RUnlock()
	if a.latestPlan == nil {
		return Plan{}, false
	}
	return a.latestPlan.clone(), true
}

// LatestPlanText returns the rendered latest plan for a user-facing handoff.
func (a *modeState) LatestPlanText() (string, bool) {
	plan, ok := a.LatestPlan()
	if !ok {
		return "", false
	}
	return renderPlan(plan), true
}

// ClearLatestPlan starts a fresh planning handoff while retaining prior plan
// revisions in the conversation transcript.
func (a *Agent) ClearLatestPlan() {
	a.replacePlan(nil)
	a.publishCheckpoint()
}

// TakePlanDecision returns the latest plan once when the interactive host
// should ask whether to implement it or remain in Plan mode.
func (a *modeState) TakePlanDecision() (string, bool) {
	text, _, ready := a.TakeModeDecision(session.InteractionPlanDecision)
	return text, ready
}

func (a *Agent) enabledSchemas() []llm.Tool {
	if !a.PlanMode() && !a.SkillPlanMode() {
		base := a.tools.EnabledSchemas()
		base = append(base, todoAddSchema(), todoUpdateSchema(), todoDoneSchema())
		// Keep ask_questions in the tool list for the entire request even after
		// the 3-question budget is exhausted so the tool prefix never mutates
		// mid-run (avoiding a tools_changed prompt-cache miss). The execution
		// handler still enforces the 3-question limit.
		if a.InteractiveMode() && a.interactiveAvailable.Load() {
			return append(base, askQuestionsSchema(1))
		}
		return base
	}
	filtered := make([]llm.Tool, 0)
	for _, tool := range a.tools.EnabledSchemas() {
		if a.modeAllowedTool(tool.Name) {
			filtered = append(filtered, tool)
		}
	}
	filtered = append(filtered, askQuestionsSchema())
	if a.PlanMode() {
		return append(filtered, proposePlanSchema())
	}
	return append(filtered, proposeSkillSchema())
}

func (a *Agent) executeDetailed(ctx context.Context, call llm.ToolCall) (result llm.ToolResult, err error) {
	defer func() {
		if err == nil && (call.Name == "change_directory" || call.Name == "add_working_directory") {
			a.directoryChanged()
		}
	}()
	if !a.PlanMode() && !a.SkillPlanMode() {
		if call.Name == "ask_questions" {
			if !a.InteractiveMode() || !a.interactiveAvailable.Load() {
				return llm.ToolResult{}, fmt.Errorf("ask_questions is unavailable; enable /interactive in a terminal session")
			}
			return a.askQuestions(ctx, call.Arguments)
		}
		switch call.Name {
		case "todo_add":
			return a.todoAdd(call.Arguments)
		case "todo_update":
			return a.todoUpdate(call.Arguments)
		case "todo_done":
			return a.todoDone(call.Arguments)
		}
		return a.tools.ExecuteDetailed(ctx, call)
	}
	return (&modeToolset{base: a.tools, owner: a}).ExecuteDetailed(ctx, call)
}

func (a *Agent) savePlan(plan Plan) {
	a.replacePlan(&plan)
	a.publishCheckpoint()
}

func proposePlanSchema() llm.Tool {
	stringArray := func(description string) map[string]any {
		return map[string]any{"type": "array", "description": description, "items": map[string]any{"type": "string"}}
	}
	return llm.Tool{Name: "propose_plan", Description: prompt.ProposePlanTool, Parameters: map[string]any{
		"type": "object", "additionalProperties": false,
		"properties": map[string]any{
			"title":          map[string]any{"type": "string", "description": prompt.PlanTitleParameter},
			"summary":        map[string]any{"type": "string", "description": prompt.PlanSummaryParameter},
			"steps":          stringArray(prompt.PlanStepsParameter),
			"validation":     stringArray(prompt.PlanValidationParameter),
			"open_questions": stringArray(prompt.PlanQuestionsParameter),
		},
		"required": []string{"title", "summary", "steps", "validation"},
	}}
}

func proposeSkillSchema() llm.Tool {
	return llm.Tool{Name: "propose_skill", Description: prompt.ProposeSkillTool, Parameters: map[string]any{
		"type": "object", "additionalProperties": false,
		"properties": map[string]any{
			"name":     map[string]any{"type": "string", "description": prompt.SkillDraftNameParameter},
			"location": map[string]any{"type": "string", "enum": []string{"~/.qcode/skills", ".agents/skills", ".qcode/skills"}, "description": prompt.SkillLocationParameter},
			"content":  map[string]any{"type": "string", "description": prompt.SkillContentParameter},
		},
		"required": []string{"name", "location", "content"},
	}}
}

func askQuestionsSchema(limit ...int) llm.Tool {
	maxItems := 8
	description := prompt.AskQuestionsTool
	if len(limit) > 0 {
		maxItems = limit[0]
		description = prompt.InteractiveQuestionsTool
	}
	question := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"question": map[string]any{"type": "string", "description": prompt.QuestionTextParameter},
			"options": map[string]any{
				"type":        "array",
				"minItems":    2,
				"maxItems":    6,
				"items":       map[string]any{"type": "string"},
				"description": prompt.QuestionOptionsParameter,
			},
		},
		"required": []string{"question", "options"},
	}
	return llm.Tool{Name: "ask_questions", Description: description, Parameters: map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties":           map[string]any{"questions": map[string]any{"type": "array", "minItems": 1, "maxItems": maxItems, "items": question}},
		"required":             []string{"questions"},
	}}
}

const maxPlanningQuestionRounds = 3
const maxQuestionOptionRetries = 2

var errQuestionOptions = errors.New("retry ask_questions with 2-6 meaningful options for each question. Users can also type a custom answer")

func (a *Agent) askQuestions(ctx context.Context, arguments json.RawMessage) (llm.ToolResult, error) {
	var request struct {
		Questions []struct {
			Text    string            `json:"question"`
			Options []json.RawMessage `json:"options,omitempty"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(arguments, &request); err != nil {
		return llm.ToolResult{}, fmt.Errorf("invalid questions: %w", err)
	}
	if len(request.Questions) == 0 || len(request.Questions) > 8 {
		return llm.ToolResult{}, fmt.Errorf("ask_questions requires 1-8 questions")
	}
	normal := !a.PlanMode() && !a.SkillPlanMode()
	if normal {
		if len(request.Questions) != 1 {
			return llm.ToolResult{}, fmt.Errorf("interactive mode requires exactly one question")
		}
		if a.questionsAsked >= 3 {
			return llm.ToolResult{}, fmt.Errorf("interactive question limit reached for this request")
		}
		key := strings.ToLower(strings.Join(strings.Fields(request.Questions[0].Text), " "))
		if a.askedQuestions[key] {
			return llm.ToolResult{}, fmt.Errorf("this question was already asked in this request")
		}
	} else if a.planningQuestionRounds >= maxPlanningQuestionRounds {
		submitTool := "propose_plan"
		artifact := "plan"
		if a.SkillPlanMode() {
			submitTool = "propose_skill"
			artifact = "skill draft"
		}
		return llm.ToolResult{}, fmt.Errorf("planning question round limit (%d) reached for this request; submit the %s now with %s using reasonable defaults for any minor remaining details", maxPlanningQuestionRounds, artifact, submitTool)
	}
	questions := make([]Question, len(request.Questions))
	var missing []int
	for i, item := range request.Questions {
		questions[i] = Question{Text: strings.TrimSpace(item.Text), AllowCustom: true}
		if questions[i].Text == "" {
			return llm.ToolResult{}, fmt.Errorf("question %d must not be empty", i+1)
		}
		if len(item.Options) == 0 {
			missing = append(missing, i+1)
		}
		for _, rawOption := range item.Options {
			option, description, err := parseQuestionOption(rawOption)
			if err != nil {
				return llm.ToolResult{}, fmt.Errorf("question %d: %w", i+1, err)
			}
			if option == "" {
				return llm.ToolResult{}, fmt.Errorf("question %d has an empty option", i+1)
			}
			questions[i].Options = append(questions[i].Options, option)
			questions[i].OptionDescriptions = append(questions[i].OptionDescriptions, description)
		}
		if len(questions[i].Options) == 1 || len(questions[i].Options) > 6 {
			return llm.ToolResult{}, fmt.Errorf("question %d must have 2-6 options", i+1)
		}
		if a.PlanMode() {
			markFirstOptionRecommended(questions[i].Options)
		}
	}

	// Count rejected questionnaires, not individual questions. On the third
	// attempt keep any supplied choices and allow free text for the rest.
	if len(missing) > 0 && a.questionOptionRetries < maxQuestionOptionRetries {
		a.questionOptionRetries++
		return llm.ToolResult{}, fmt.Errorf("missing options for questions %v: %w", missing, errQuestionOptions)
	}
	a.questionOptionRetries = 0

	a.artifactMu.RLock()
	questioner := a.questioner
	a.artifactMu.RUnlock()
	if questioner == nil {
		return llm.ToolResult{}, fmt.Errorf("ask_questions requires an interactive terminal")
	}
	answers, err := questioner(ctx, questions)
	if err != nil {
		return llm.ToolResult{}, err
	}
	if len(answers) != len(questions) {
		return llm.ToolResult{}, fmt.Errorf("questionnaire returned %d answers for %d questions", len(answers), len(questions))
	}
	if normal {
		a.questionsAsked++
		if a.askedQuestions == nil {
			a.askedQuestions = make(map[string]bool)
		}
		a.askedQuestions[strings.ToLower(strings.Join(strings.Fields(questions[0].Text), " "))] = true
	} else {
		a.planningQuestionRounds++
	}
	customReply := false
	for i, q := range questions {
		if !selectedOption(q.Options, answers[i]) {
			customReply = true
			break
		}
	}
	answerText := formatQuestionAnswers(questions, answers)
	userAnswer := answerText
	if len(questions) == 1 {
		userAnswer = fmt.Sprintf("In response to %q: %s", questions[0].Text, answers[0])
	}
	return llm.ToolResult{
		Output:           answerText,
		UserAnswer:       userAnswer,
		CustomUserAnswer: customReply,
	}, nil
}

// formatQuestionAnswers renders collected answers as an indented list for both
// the model transcript and the terminal activity preview. It replaces the
// previous raw JSON output so scrollback shows the actual answers instead of
// `{"answers": [...]}`.
func formatQuestionAnswers(questions []Question, answers []string) string {
	var out strings.Builder
	if len(questions) == 1 {
		out.WriteString("User answer:\n")
	} else {
		fmt.Fprintf(&out, "User answers (%d):\n", len(questions))
	}
	for i, question := range questions {
		text := strings.Join(strings.Fields(strings.TrimSpace(question.Text)), " ")
		if text == "" {
			text = "(empty question)"
		}
		out.WriteString("- " + text + "\n")
		answer := ""
		if i < len(answers) {
			answer = strings.Trim(strings.ReplaceAll(strings.ReplaceAll(answers[i], "\r\n", "\n"), "\r", "\n"), "\n")
		}
		if answer == "" {
			out.WriteString("  → (no answer)\n")
			continue
		}
		lines := strings.Split(answer, "\n")
		for j, line := range lines {
			line = strings.TrimRight(line, " \t")
			if j == 0 {
				out.WriteString("  → " + line + "\n")
			} else if strings.TrimSpace(line) == "" {
				out.WriteString("\n")
			} else {
				out.WriteString("    " + line + "\n")
			}
		}
	}
	return strings.TrimSuffix(out.String(), "\n")
}

const recommendLabel = "[recommend]"

// markFirstOptionRecommended normalizes option labels for Plan-mode
// questions: any trailing [recommend] tag (case-insensitive) is stripped
// from every option, then the first option gets the canonical tag. The
// Plan prompt tells the model to put its recommended option first, so the
// tag marks that choice in every renderer without changing option order
// or the parallel descriptions.
func markFirstOptionRecommended(options []string) {
	for i, option := range options {
		if stripped := stripRecommendLabel(option); stripped != "" {
			options[i] = stripped
		}
	}
	if len(options) > 0 && !strings.HasSuffix(options[0], recommendLabel) {
		options[0] += " " + recommendLabel
	}
}

func stripRecommendLabel(option string) string {
	trimmed := strings.TrimSpace(option)
	if len(trimmed) >= len(recommendLabel) && strings.EqualFold(trimmed[len(trimmed)-len(recommendLabel):], recommendLabel) {
		return strings.TrimSpace(trimmed[:len(trimmed)-len(recommendLabel)])
	}
	return trimmed
}

// selectedOption reports whether answer picks one of options, ignoring a
// trailing [recommend] tag on either side so typing the bare label of the
// recommended option still counts as selecting it, not as a custom reply.
func selectedOption(options []string, answer string) bool {
	for _, option := range options {
		if option == answer || stripRecommendLabel(option) == strings.TrimSpace(answer) {
			return true
		}
	}
	return false
}

// Some models return choice objects even when the schema requests strings.
// The label remains the answer; the description is shown beside it. A
// description-only object uses its text as the label rather than losing choices
// when a model retries the rejected question without options.
func parseQuestionOption(raw json.RawMessage) (string, string, error) {
	var label string
	if err := json.Unmarshal(raw, &label); err == nil {
		return strings.TrimSpace(label), "", nil
	}
	var option struct {
		Label       string `json:"label"`
		Description string `json:"description,omitempty"`
	}
	if err := json.Unmarshal(raw, &option); err != nil {
		return "", "", fmt.Errorf("option must be a string or an object with a label: %w", err)
	}
	label = strings.TrimSpace(option.Label)
	description := strings.TrimSpace(option.Description)
	if label == "" {
		return description, "", nil
	}
	return label, description, nil
}

func planAllowedTool(name string) bool {
	switch name {
	case "web_fetch", "web_search", "read", "list", "search", "view_image", "skill", "list_agents", "search_agent_work", "ask_questions", "propose_plan":
		return true
	default:
		return false
	}
}

func skillPlanAllowedTool(name string) bool {
	switch name {
	case "web_fetch", "web_search", "read", "list", "search", "view_image", "skill", "list_agents", "search_agent_work", "ask_questions", "propose_skill":
		return true
	default:
		return false
	}
}

func (a *modeState) modeAllowedTool(name string) bool {
	if a.PlanMode() {
		return planAllowedTool(name)
	}
	if a.SkillPlanMode() {
		return skillPlanAllowedTool(name)
	}
	return true
}

// modeToolset is the enforcement boundary for Plan mode. It forwards all
// mutable tool state to the existing registry while filtering and rejecting
// dangerous calls independently of model instructions.
type modeToolset struct {
	base  Toolset
	owner *Agent
}

func (t *modeToolset) Schemas() []llm.Tool {
	base := t.base.Schemas()
	if !t.owner.PlanMode() && !t.owner.SkillPlanMode() {
		return base
	}
	filtered := make([]llm.Tool, 0, len(base)+2)
	for _, tool := range base {
		if t.owner.modeAllowedTool(tool.Name) {
			filtered = append(filtered, tool)
		}
	}
	filtered = append(filtered, askQuestionsSchema())
	if t.owner.PlanMode() {
		return append(filtered, proposePlanSchema())
	}
	return append(filtered, proposeSkillSchema())
}

func (t *modeToolset) EnabledSchemas() []llm.Tool {
	base := t.base.EnabledSchemas()
	if !t.owner.PlanMode() && !t.owner.SkillPlanMode() {
		return base
	}
	filtered := make([]llm.Tool, 0, len(base)+2)
	for _, tool := range base {
		if t.owner.modeAllowedTool(tool.Name) {
			filtered = append(filtered, tool)
		}
	}
	filtered = append(filtered, askQuestionsSchema())
	if t.owner.PlanMode() {
		return append(filtered, proposePlanSchema())
	}
	return append(filtered, proposeSkillSchema())
}

func (t *modeToolset) ExecuteDetailed(ctx context.Context, call llm.ToolCall) (llm.ToolResult, error) {
	if t.owner.PlanMode() {
		if call.Name == "propose_plan" {
			var plan Plan
			if err := json.Unmarshal(call.Arguments, &plan); err != nil {
				return llm.ToolResult{}, fmt.Errorf("invalid plan: %w", err)
			}
			plan.Title = strings.TrimSpace(plan.Title)
			plan.Summary = strings.TrimSpace(plan.Summary)
			if plan.Title == "" || plan.Summary == "" || len(plan.Steps) == 0 || len(plan.Validation) == 0 {
				return llm.ToolResult{}, fmt.Errorf("plan requires a title, summary, at least one step, and at least one validation check")
			}
			for i := range plan.Steps {
				plan.Steps[i] = strings.TrimSpace(plan.Steps[i])
			}
			for i := range plan.Validation {
				plan.Validation[i] = strings.TrimSpace(plan.Validation[i])
			}
			for i := range plan.OpenQuestions {
				plan.OpenQuestions[i] = strings.TrimSpace(plan.OpenQuestions[i])
			}
			planText := renderPlan(plan)
			t.owner.savePlan(plan)
			return llm.ToolResult{Output: planText, EndTurn: true}, nil
		}
		if call.Name == "ask_questions" {
			return t.owner.askQuestions(ctx, call.Arguments)
		}
		if !planAllowedTool(call.Name) {
			return llm.ToolResult{}, fmt.Errorf("tool %q is unavailable in Plan mode; Plan mode is read-only", call.Name)
		}
	}
	if t.owner.SkillPlanMode() {
		if call.Name == "propose_skill" {
			var draft SkillDraft
			if err := json.Unmarshal(call.Arguments, &draft); err != nil {
				return llm.ToolResult{}, fmt.Errorf("invalid skill draft: %w", err)
			}
			draft.Name = strings.TrimSpace(draft.Name)
			draft.Location = strings.TrimSpace(draft.Location)
			draft.Content = strings.TrimSpace(draft.Content)
			if err := validateSkillDraft(draft); err != nil {
				return llm.ToolResult{}, err
			}
			t.owner.saveSkillDraft(draft)
			return llm.ToolResult{Output: renderSkillDraft(draft) + "\n\nDraft saved for review. Do not create files until the user explicitly approves it in the confirmation prompt.", EndTurn: true}, nil
		}
		if call.Name == "ask_questions" {
			return t.owner.askQuestions(ctx, call.Arguments)
		}
		if !skillPlanAllowedTool(call.Name) {
			return llm.ToolResult{}, fmt.Errorf("tool %q is unavailable in Skill Plan mode; Skill Plan mode is read-only", call.Name)
		}
	}
	return t.base.ExecuteDetailed(ctx, call)
}

func validateSkillDraft(draft SkillDraft) error {
	if draft.Name == "" || len(draft.Name) > 64 {
		return fmt.Errorf("skill name must contain 1-64 lowercase letters, digits, hyphens, or underscores")
	}
	for _, r := range draft.Name {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return fmt.Errorf("skill name must contain 1-64 lowercase letters, digits, hyphens, or underscores")
		}
	}
	switch draft.Location {
	case "~/.qcode/skills", ".agents/skills", ".qcode/skills":
	default:
		return fmt.Errorf("skill location must be ~/.qcode/skills, .agents/skills, or .qcode/skills")
	}
	if draft.Content == "" {
		return fmt.Errorf("skill content must not be empty")
	}
	if !utf8.ValidString(draft.Content) {
		return fmt.Errorf("skill content must be valid UTF-8")
	}
	if len(draft.Content) > 64*1024 {
		return fmt.Errorf("skill content exceeds qcode's 64 KiB limit")
	}
	return nil
}

func (t *modeToolset) ResetSession() {
	if resetter, ok := t.base.(interface{ ResetSession() }); ok {
		resetter.ResetSession()
	}
}

func (t *modeToolset) ToolNames() []string {
	names := make([]string, 0)
	for _, name := range toolNames(t.base) {
		if t.owner.modeAllowedTool(name) {
			names = append(names, name)
		}
	}
	if t.owner.PlanMode() {
		names = append(names, "ask_questions", "propose_plan")
	} else if t.owner.SkillPlanMode() {
		names = append(names, "ask_questions", "propose_skill")
	}
	return names
}

func (t *modeToolset) ToggleTool(name string, enabled bool) {
	if (t.owner.PlanMode() || t.owner.SkillPlanMode()) && !t.owner.modeAllowedTool(name) {
		return
	}
	toggleTool(t.base, name, enabled)
}

func (t *modeToolset) ToolEnabled(name string) bool {
	if (t.owner.PlanMode() && (name == "ask_questions" || name == "propose_plan")) ||
		(t.owner.SkillPlanMode() && (name == "ask_questions" || name == "propose_skill")) {
		return true
	}
	if (t.owner.PlanMode() || t.owner.SkillPlanMode()) && !t.owner.modeAllowedTool(name) {
		return false
	}
	return toolEnabled(t.base, name)
}

func (t *modeToolset) SaveTools() json.RawMessage {
	if persistent, ok := t.base.(persistentTools); ok {
		return persistent.SaveTools()
	}
	return nil
}

func (t *modeToolset) RestoreTools(data json.RawMessage) error {
	if persistent, ok := t.base.(persistentTools); ok {
		return persistent.RestoreTools(data)
	}
	return nil
}

func (t *modeToolset) RestoreWarnings() []string {
	if warnings, ok := t.base.(interface{ RestoreWarnings() []string }); ok {
		return warnings.RestoreWarnings()
	}
	return nil
}

func (t *modeToolset) TaskContext(text string) string {
	if contextual, ok := t.base.(interface{ TaskContext(string) string }); ok {
		return contextual.TaskContext(text)
	}
	return ""
}

func (t *modeToolset) WorkspaceState(ctx context.Context) map[string]string {
	if tracker, ok := t.base.(interface {
		WorkspaceState(context.Context) map[string]string
	}); ok {
		return tracker.WorkspaceState(ctx)
	}
	return nil
}

// TakeModeDecision atomically captures the artifact identity and its contents.
func (a *modeState) TakeModeDecision(kind session.InteractionKind) (string, uint64, bool) {
	a.artifactMu.Lock()
	defer a.artifactMu.Unlock()
	switch kind {
	case session.InteractionPlanDecision:
		if a.planDecisionPending && a.latestPlan != nil {
			a.planDecisionPending = false
			return renderPlan(*a.latestPlan), a.artifactVersion, true
		}
	case session.InteractionSkillPlanDecision:
		if a.skillPlanDecisionPending && a.latestSkillDraft != nil {
			a.skillPlanDecisionPending = false
			return renderSkillDraft(*a.latestSkillDraft), a.artifactVersion, true
		}
	}
	return "", a.artifactVersion, false
}

func (a *modeState) ArtifactVersion() uint64 {
	a.artifactMu.RLock()
	defer a.artifactMu.RUnlock()
	return a.artifactVersion
}

func (a *modeState) resetQuestions() {
	a.questionsAsked = 0
	a.questionOptionRetries = 0
	a.planningQuestionRounds = 0
	a.askedQuestions = make(map[string]bool)
}

func (a *modeState) replacePlan(next *Plan) {
	a.artifactMu.Lock()
	defer a.artifactMu.Unlock()
	a.artifactVersion++
	a.latestPlan = next
	a.planDecisionPending = next != nil
}

func (a *modeState) replaceSkillDraft(next *SkillDraft) {
	a.artifactMu.Lock()
	defer a.artifactMu.Unlock()
	a.artifactVersion++
	a.latestSkillDraft = next
	a.skillPlanDecisionPending = next != nil
}

func (a *modeState) clearSteeredArtifacts() {
	a.artifactMu.Lock()
	a.artifactVersion++
	a.latestPlan = nil
	a.latestSkillDraft = nil
	a.planDecisionPending = false
	a.skillPlanDecisionPending = false
	a.artifactMu.Unlock()
}

// SetQuestioner installs the interactive host used by Plan mode's
// ask_questions tool. A nil questioner makes that tool unavailable.
func (a *modeState) SetQuestioner(questioner Questioner) {
	a.artifactMu.Lock()
	a.questioner = questioner
	a.artifactMu.Unlock()
}
