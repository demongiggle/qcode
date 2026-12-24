package tui

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"qcode/internal/session"
)

type steeringUIController struct {
	AgentController
	summary       session.Summary
	submissions   []session.PromptSubmission
	submitErr     error
	events        []session.SteeringEvent
	startObserver func(func(string, string, string))
	runner        Runner
}

func (m *steeringUIController) Runner(string) (any, bool) { return m.runner, m.runner != nil }

func (m *steeringUIController) Summary(string) (session.Summary, error) {
	return m.summary, nil
}

func (m *steeringUIController) SubmitPrompt(input session.PromptSubmission) (session.Submission, error) {
	m.submissions = append(m.submissions, input)
	return session.Submission{}, m.submitErr
}

func (*steeringUIController) PendingInputs(string) []session.QueuedPrompt { return nil }
func (*steeringUIController) CancelInput(string, string) error            { return nil }
func (m *steeringUIController) SetStartObserver(next func(string, string, string)) {
	if m.startObserver != nil {
		m.startObserver(next)
	}
}

func (m *steeringUIController) SteeringEvents(after uint64) []session.SteeringEvent {
	var events []session.SteeringEvent
	for _, event := range m.events {
		if event.Sequence > after {
			events = append(events, event)
		}
	}
	return events
}

// Pending and replanning steers stay in the pending panel. The transcript
// records the prompt only once it is delivered to the model; verbose mode adds
// the lifecycle notices around it.
func TestSteeringTranscriptEchoesOnlyDeliveredPrompts(t *testing.T) {
	manager := &steeringUIController{}
	for i, state := range []session.InputState{session.InputPending, session.InputReplanning} {
		manager.events = append(manager.events, session.SteeringEvent{
			Sequence: uint64(i + 1), AgentID: "main",
			Input: session.SteeringInput{ID: "request-2", Source: "terminal", Actor: "local-tui", State: state, Text: "skip generated files"},
		})
	}
	for _, verbose := range []bool{false, true} {
		t.Run(map[bool]string{false: "quiet", true: "verbose"}[verbose], func(t *testing.T) {
			history := newHistoryWriter(io.Discard)
			u := &UI{manager: manager, verbose: verbose, views: map[string]*agentView{}}
			u.views["main"] = &agentView{display: &agentDisplay{ui: u, id: "main", history: history}}
			u.replaySteeringEvents()
			if got := strings.Join(history.Lines(), "\n"); strings.Contains(got, "skip generated files") || (!verbose && got != "") {
				t.Fatalf("undelivered steer changed history: %q", got)
			}
			manager.events = append(manager.events, session.SteeringEvent{
				Sequence: 3, AgentID: "main",
				Input: session.SteeringInput{ID: "request-2", Source: "terminal", Actor: "local-tui", State: session.InputDelivered, Text: "skip generated files"},
			})
			u.replaySteeringEvents()
			got := strings.Join(history.Lines(), "\n")
			if !strings.Contains(got, "| skip generated files") {
				t.Fatalf("delivered steer missing from history: %q", got)
			}
			if verbose {
				for _, want := range []string{
					"Steer request-2 (terminal/local-tui): pending",
					"Steer request-2 (terminal/local-tui): replanning",
					"Steer request-2 (terminal/local-tui): delivered",
				} {
					if !strings.Contains(got, want) {
						t.Fatalf("verbose history missing %q: %q", want, got)
					}
				}
				if strings.Index(got, "replanning") > strings.Index(got, "| skip") || strings.Index(got, "| skip") > strings.Index(got, "delivered") {
					t.Fatalf("prompt echo is not between replanning and delivery: %q", got)
				}
			} else if strings.Contains(got, "Steer request-2") {
				t.Fatalf("quiet mode logged lifecycle notices: %q", got)
			}
			if u.cursors.steering != 3 {
				t.Fatalf("cursor = %d, want 3", u.cursors.steering)
			}
			u.verbose = true
			u.replaySteeringEvents()
			if next := strings.Join(history.Lines(), "\n"); next != got {
				t.Fatalf("enabling verbose replayed consumed events: %q", next)
			}
			manager.events = manager.events[:2]
		})
	}
}

// Prompts reach a transcript when their agent starts them, through the
// manager's start observer or a delivered steer, never as slash commands.
func TestPromptEchoTargetsAgentViewAndSkipsCommands(t *testing.T) {
	manager := &steeringUIController{}
	history := newHistoryWriter(io.Discard)
	u := &UI{manager: manager, views: map[string]*agentView{}}
	u.views["main"] = &agentView{display: &agentDisplay{ui: u, id: "main", history: history}}
	other := newHistoryWriter(io.Discard)
	u.views["agent-1"] = &agentView{display: &agentDisplay{ui: u, id: "agent-1", history: other}}
	var observer func(string, string, string)
	manager.startObserver = func(next func(string, string, string)) { observer = next }
	u.installStartObserver(manager)
	if observer == nil {
		t.Fatal("start observer was not registered")
	}
	observer("agent-1", "request-1", "review the parser")
	observer("main", "request-2", "/compact")
	observer("main", "request-3", "")
	observer("agent-2", "request-4", "closed tab")
	if got := strings.Join(other.Lines(), "\n"); got != "| review the parser" {
		t.Fatalf("agent-1 history = %q", got)
	}
	if got := strings.Join(history.Lines(), "\n"); got != "" {
		t.Fatalf("commands, empty prompts, and unknown agents changed main history: %q", got)
	}
	observer("main", "request-5", "ordinary task")
	if got := strings.Join(history.Lines(), "\n"); got != "| ordinary task" {
		t.Fatalf("main history = %q", got)
	}
}

func TestFormatUserPromptLines(t *testing.T) {
	colored := func(bar, line string) string {
		return reset + magenta + bold + bar + " " + reset + userPromptTextStyle + line + reset
	}
	for _, test := range []struct {
		name           string
		text           string
		color, unicode bool
		want           string
	}{
		{name: "plain unicode multiline with blank line", text: "first\n\nthird\n", unicode: true, want: "│ first\n│ \n│ third"},
		{name: "plain ascii", text: "first\nsecond", want: "| first\n| second"},
		{name: "crlf and cr normalize", text: "a\r\nb\rc", unicode: true, want: "│ a\n│ b\n│ c"},
		{name: "colored unicode", text: "first\nsecond", color: true, unicode: true,
			want: colored("│", "first") + "\n" + colored("│", "second")},
		{name: "colored ascii", text: "first", color: true, want: colored("|", "first")},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := formatUserPromptLines(test.text, test.color, test.unicode); got != test.want {
				t.Fatalf("formatted = %q, want %q", got, test.want)
			}
			if strings.Contains(formatUserPromptLines(test.text, test.color, test.unicode), "> ") {
				t.Fatalf("formatted prompt kept the old > prefix: %q", formatUserPromptLines(test.text, test.color, test.unicode))
			}
		})
	}
}

// Every physical line of a multiline prompt carries the bar, and the prompt
// group keeps one blank line before and after it.
func TestPromptEchoBarLinesKeepBlankSeparators(t *testing.T) {
	history := newHistoryWriter(io.Discard)
	u := &UI{views: map[string]*agentView{}}
	d := &agentDisplay{ui: u, id: "main", history: history}
	u.views["main"] = &agentView{display: d}
	u.view.display = d
	u.view.unicode = true
	u.view.PrintSystemMessage("before")
	u.echoPrompt("main", "first line\n\nthird line")
	u.view.PrintSystemMessage("after")
	lines := history.Lines()
	for i := range lines {
		lines[i] = plainHistoryText(lines[i])
	}
	want := []string{"before", "", "│ first line", "│ ", "│ third line", "", "after"}
	if !reflect.DeepEqual(lines, want) {
		t.Fatalf("transcript lines = %#v, want %#v", lines, want)
	}
}

func TestComposerSubmissionAfterTaskFinishesStartsOrdinaryTask(t *testing.T) {
	for _, status := range []session.Status{session.StatusCompleted, session.StatusFailed, session.StatusCancelled} {
		t.Run(string(status), func(t *testing.T) {
			manager := &steeringUIController{summary: session.Summary{ID: "main", Status: status}}
			u := New(nil, nil, nil, "test", "test", ".")
			u.manager, u.activeAgent = manager, "main"
			u.inputController.composerReading, u.inputController.observedTaskID = true, "request-1"
			u.inputController.submissionIntent = session.IntentAutomatic
			u.inputController.terminal.KeyHandler('\r')
			u.inputController.composerReading = false
			if err := u.runActiveTask(context.Background(), "next task"); err != nil {
				t.Fatal(err)
			}
			if len(manager.submissions) != 1 {
				t.Fatalf("submissions = %+v", manager.submissions)
			}
			got := manager.submissions[0]
			if got.ObservedTaskID != "" || got.Intent != session.IntentAutomatic || got.Prompt != "next task" {
				t.Fatalf("finished task retained by composer: %+v", got)
			}
		})
	}
}

func TestComposerObservesTaskStartingWhileIdle(t *testing.T) {
	manager := &steeringUIController{summary: session.Summary{ID: "main", Status: session.StatusRunning, ActiveTaskID: "request-1"}}
	u := New(nil, nil, nil, "test", "test", ".")
	u.manager, u.activeAgent, u.inputController.composerReading = manager, "main", true
	u.inputController.submissionIntent = session.IntentAutomatic
	u.inputController.terminal.KeyHandler('\r')
	u.inputController.composerReading = false
	if err := u.runActiveTask(context.Background(), "update this task"); err != nil {
		t.Fatal(err)
	}
	if got := manager.submissions[0].ObservedTaskID; got != "request-1" {
		t.Fatalf("observed task = %q, want request-1", got)
	}
}

func TestComposerRetainsDraftWhenObservedTaskChanges(t *testing.T) {
	for _, changedBeforeEnter := range []bool{false, true} {
		t.Run(map[bool]string{false: "completion after Enter", true: "next task before Enter"}[changedBeforeEnter], func(t *testing.T) {
			conflict := errors.New("observed task is no longer accepting steering")
			manager := &steeringUIController{summary: session.Summary{ID: "main", Status: session.StatusRunning, ActiveTaskID: "request-1"}, submitErr: conflict}
			u := New(nil, nil, nil, "test", "test", ".")
			u.manager, u.activeAgent = manager, "main"
			u.inputController.composerReading, u.inputController.observedTaskID = true, "request-1"
			u.inputController.submissionIntent = session.IntentAutomatic
			if changedBeforeEnter {
				manager.summary.ActiveTaskID = "request-2"
			}
			u.inputController.terminal.KeyHandler('\r')
			u.inputController.composerReading = false
			if !changedBeforeEnter {
				manager.summary.ActiveTaskID = ""
				manager.summary.Status = session.StatusCompleted
			}
			const draft = "keep this instruction 你好"
			if err := u.runActiveTask(context.Background(), draft); !errors.Is(err, conflict) {
				t.Fatalf("submission error = %v, want conflict", err)
			}
			if len(manager.submissions) != 1 || manager.submissions[0].ObservedTaskID != "request-1" {
				t.Fatalf("steer redirected or retried: %+v", manager.submissions)
			}
			if got := u.inputController.drafts["main"]; got != draft {
				t.Fatalf("draft = %q, want %q", got, draft)
			}
			var restored []byte
			deadline := time.NewTimer(time.Second)
			defer deadline.Stop()
			for len(restored) < len(draft) {
				select {
				case next := <-u.inputController.input.injected:
					restored = append(restored, next)
				case <-deadline.C:
					t.Fatal("draft was not restored to the composer")
				}
			}
			if string(restored) != draft {
				t.Fatalf("restored composer = %q, want %q", restored, draft)
			}
		})
	}
}
