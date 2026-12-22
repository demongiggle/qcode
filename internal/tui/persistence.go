package tui

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"time"

	"qcode/internal/redaction"
	"qcode/internal/session"
	"qcode/internal/transcript"
)

type savedCell struct {
	Char  rune
	Style string
}
type savedHistory struct {
	Lines       []string
	Archive     []string
	Current     []savedCell
	Cursor      int
	Pending     []byte
	Style       string
	BaseID      uint64
	Marks       map[uint64]actionMark `json:",omitempty"`
	CurrentMark *actionMark           `json:",omitempty"`
}
type savedView struct {
	ID, Provider, Model string
	History             savedHistory
	Diffs               []string
	Buffer              string
	InFence, Thinking   bool
	Active              bool
	Table               []savedTableLine
	Browsing            bool
	AnchorLine          uint64
	AnchorColumn        int
	Unseen              bool
}
type savedTableLine struct {
	Text    string
	Newline bool
}
type savedPresentation struct {
	Active             string
	Drafts             map[string]string
	Verbose            bool
	Views              []savedView
	ConsultationCursor uint64
	DelegationCursor   uint64
	SteeringCursor     uint64
}

const (
	presentationKind    = "tui"
	presentationVersion = 1
)

type sessionPersistence struct {
	*session.Service
	store    *session.Store
	requests chan struct{}
}

type savedAgentController interface {
	SaveAgents() ([]session.SavedAgent, int)
}

// SessionBuilders prepare an inactive agent controller and its display views.
type SessionBuilders struct {
	Restore func(AgentViewTarget, session.Snapshot) (AgentController, error)
	Fresh   func(AgentViewTarget, session.SavedAgent) (AgentController, error)
}

type sessionAdapter struct {
	ui *UI
	SessionBuilders
}

// EnableSessions installs persistence for interactive, non-demo runs.
func (u *UI) EnableSessions(store *session.Store, builders SessionBuilders) error {
	snap, err := store.New()
	if err != nil {
		return err
	}
	u.installSessionService(store, snap, builders)
	return nil
}

func (u *UI) installSessionService(store *session.Store, snap session.Snapshot, builders SessionBuilders) {
	store.SetDefaultSnapshotFilter(func(snap session.Snapshot) (session.Snapshot, error) { return FilterSnapshot(u.view.redaction, snap) })
	store.SetDefaultNameFilter(func(name string) string { return u.view.redaction.Text(redaction.Persistence, name) })
	adapter := sessionAdapter{ui: u, SessionBuilders: builders}
	u.remote.presentationMu.Lock()
	u.persistence = &sessionPersistence{
		Service: session.NewService(store, snap, adapter),
		store:   store, requests: make(chan struct{}, 1),
	}
	u.remote.presentationMu.Unlock()
}

func presentationData(attachment *session.Attachment) (json.RawMessage, error) {
	if attachment == nil {
		return nil, nil
	}
	if attachment.Kind != presentationKind || attachment.Version != presentationVersion {
		return nil, fmt.Errorf("unsupported saved session attachment")
	}
	// A legacy snapshot without any presentation is represented by no attachment.
	if len(attachment.Data) == 0 || string(attachment.Data) == "null" {
		return nil, fmt.Errorf("missing saved presentation")
	}
	return attachment.Data, nil
}

func (u *UI) snapshotPresentation() savedPresentation {
	u.view.mu.Lock()
	s := savedPresentation{Active: u.activeAgent, Verbose: u.verbose, Drafts: u.inputController.DraftsSnapshot()}
	var views []*agentView
	for _, v := range u.views {
		views = append(views, v)
	}
	u.view.mu.Unlock()
	for _, v := range views {
		// The renderer writes through screenMu, so acquire its lock first.
		v.response.stateMu.Lock()
		v.response.diffMu.Lock()
		u.view.mu.Lock()
		h := v.display.history
		h.mu.Lock()
		if v.id == "main" {
			s.ConsultationCursor = u.cursors.consultation
			s.DelegationCursor = u.cursors.delegation
			s.SteeringCursor = u.cursors.steering
		}
		sv := savedView{ID: v.id, Provider: v.provider, Model: v.model, Unseen: v.unseen,
			Browsing: v.viewport.browsing, AnchorLine: v.viewport.anchor.line, AnchorColumn: v.viewport.anchor.column,
			Diffs: append([]string(nil), v.response.diffList...), Buffer: "", InFence: v.response.inFence, Thinking: v.response.thinking,
			History: savedHistory{Lines: append([]string(nil), h.lines...), Archive: append([]string(nil), h.archive...), Cursor: h.cursor, Pending: append([]byte(nil), h.pending...), Style: h.style, BaseID: h.baseID, Marks: maps.Clone(h.marks), CurrentMark: h.currentMark}}
		for _, c := range h.current {
			sv.History.Current = append(sv.History.Current, savedCell{c.char, c.style})
		}
		sv.Active = v.response.active
		for _, line := range v.response.table {
			sv.Table = append(sv.Table, savedTableLine{line.text, line.newline})
		}
		h.mu.Unlock()
		u.view.mu.Unlock()
		v.response.diffMu.Unlock()
		v.response.stateMu.Unlock()
		s.Views = append(s.Views, sv)
	}
	return s
}

func (s savedPresentation) hydrate(views map[string]*agentView, manager AgentController) error {
	if views[s.Active] == nil || len(s.Views) != len(views) {
		return fmt.Errorf("invalid saved tabs")
	}
	seen := map[string]bool{}
	for _, sv := range s.Views {
		v := views[sv.ID]
		if v == nil || seen[sv.ID] {
			return fmt.Errorf("invalid saved tab %q", sv.ID)
		}
		seen[sv.ID] = true
		if sv.History.Cursor < 0 || sv.History.Cursor > len(sv.History.Current) {
			return fmt.Errorf("invalid history cursor")
		}
		h := v.display.history
		v.display.group = nil
		v.display.transient = false
		h.lines = sv.History.Lines
		h.archive = append([]string(nil), sv.History.Archive...)
		if len(h.archive) == 0 {
			// Snapshots written before full-history export was introduced only have
			// the bounded repaint window available.
			h.archive = append([]string(nil), h.lines...)
		}
		h.cursor = sv.History.Cursor
		h.pending = sv.History.Pending
		h.style = sv.History.Style
		h.baseID = sv.History.BaseID
		h.marks, h.currentMark = sv.History.Marks, sv.History.CurrentMark
		// Sessions saved before compact shell labels retain the full command.
		summaries := make(map[string]string)
		upgrade := func(m actionMark) actionMark {
			if m.Operation == "thinking" && m.Label == "Thinking" {
				m.Label = "Thought"
			}
			if m.Operation != "shell" {
				return m
			}
			if m.Label == "Ran shell command" {
				m.Label = "Shell"
				return m
			}
			if command, ok := strings.CutPrefix(m.Label, "Ran shell command: "); ok {
				if _, found := summaries[command]; !found {
					summaries[command] = transcript.ShellSummary(command)
				}
				m.Label = summaries[command]
			}
			return m
		}
		for id, mark := range h.marks {
			h.marks[id] = upgrade(mark)
		}
		if h.currentMark != nil {
			mark := upgrade(*h.currentMark)
			h.currentMark = &mark
		}
		for _, c := range sv.History.Current {
			h.current = append(h.current, historyCell{c.Char, c.Style})
		}
		v.response.diffList = sv.Diffs
		v.response.buffer.WriteString(sv.Buffer)
		v.response.inFence, v.response.thinking, v.response.active = sv.InFence, sv.Thinking, sv.Active
		if sv.Active {
			v.response.renderOut = v.display.NewOutputGroup()
		}
		for _, line := range sv.Table {
			v.response.table = append(v.response.table, markdownTableLine{text: line.Text, newline: line.Newline})
		}
		v.unseen = sv.Unseen
		v.viewport = viewport{browsing: sv.Browsing, anchor: historyPosition{line: sv.AnchorLine, column: sv.AnchorColumn}}
	}
	for id, v := range views {
		if runner, ok := manager.Runner(id); ok {
			if r, ok := runner.(verboseRunner); ok {
				r.SetVerbose(s.Verbose)
			}
			if r, ok := runner.(interface{ RestoreWarnings() []string }); ok {
				for _, warning := range r.RestoreWarnings() {
					v.display.AddLine("Session restore: " + warning)
				}
			}
		}
	}
	return nil
}

func (u *UI) saveSession(left bool) error {
	if u.persistence == nil {
		return nil
	}
	return u.persistence.Save(left)
}

func (u *UI) pollSessionSave() error {
	if u.persistence == nil {
		return nil
	}
	return u.persistence.Poll()
}

func (a sessionAdapter) Revision() uint64 {
	u := a.ui
	u.remote.presentationMu.Lock()
	defer u.remote.presentationMu.Unlock()
	return u.remote.presentationSequence
}

func (a sessionAdapter) Agents() []session.Summary {
	if a.ui.manager == nil {
		return nil
	}
	return a.ui.manager.List()
}

func (a sessionAdapter) MainCheckpoint() (session.SavedAgent, bool) {
	if manager, ok := a.ui.manager.(savedAgentController); ok {
		agents, _ := manager.SaveAgents()
		for _, agent := range agents {
			if agent.Summary.ID == "main" && len(agent.State) != 0 {
				return agent, true
			}
		}
	}
	return session.SavedAgent{}, false
}

func (a sessionAdapter) Checkpoint() (session.Checkpoint, bool, error) {
	runtime := a.ui.manager
	manager, ok := runtime.(savedAgentController)
	if !ok {
		return session.Checkpoint{}, false, nil
	}
	// Capture presentation first so its event cursor cannot be newer than the
	// journal. Manager identities and work must then be captured atomically.
	presentation := a.ui.snapshotPresentation()
	var agents []session.SavedAgent
	var next int
	var work *session.WorkHistory
	if combined, ok := runtime.(interface {
		SaveSessionState() ([]session.SavedAgent, int, *session.WorkHistory)
	}); ok {
		agents, next, work = combined.SaveSessionState()
	} else {
		agents, next = manager.SaveAgents()
		if history, ok := runtime.(interface{ SaveWorkHistory() *session.WorkHistory }); ok {
			work = history.SaveWorkHistory()
		}
	}
	// Stable tab ordering also prevents spurious saves from map iteration order.
	var ordered []savedView
	for _, a := range agents {
		for _, v := range presentation.Views {
			if v.ID == a.Summary.ID {
				ordered = append(ordered, v)
				break
			}
		}
	}
	presentation.Views = ordered
	live := make(map[string]bool, len(agents))
	for _, a := range agents {
		live[a.Summary.ID] = true
	}
	for id := range presentation.Drafts {
		if !live[id] {
			delete(presentation.Drafts, id)
		}
	}
	if !live[presentation.Active] {
		presentation.Active = "main"
	}
	if len(ordered) != len(agents) {
		return session.Checkpoint{}, false, nil // A tab was removed during capture.
	}
	data, err := json.Marshal(presentation)
	if err != nil {
		return session.Checkpoint{}, false, err
	}
	return session.Checkpoint{
		Agents: agents, NextID: next, Work: work,
		Attachment: &session.Attachment{Kind: presentationKind, Version: presentationVersion, Data: data},
	}, true, nil
}

func (u *UI) reportSave(err error) {
	if u.persistence != nil && u.persistence.ReportSave(err) {
		u.view.PrintSystemMessage(yellow + "Session save failed: " + err.Error() + reset)
	}
}

func (u *UI) watchSessions() func() {
	if u.persistence == nil {
		return func() {}
	}
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				u.reportSave(u.pollSessionSave())
			case <-u.persistence.requests:
				u.reportSave(u.saveSession(false))
			case <-done:
				return
			}
		}
	}()
	return func() { close(done); <-stopped }
}

func (u *UI) requestSessionSave() {
	// Agent events can arrive while startup is installing persistence.
	u.remote.presentationMu.Lock()
	p := u.persistence
	u.remote.presentationMu.Unlock()
	if p != nil {
		select {
		case p.requests <- struct{}{}:
		default:
		}
	}
}

func (u *UI) recordSessionPrompt() {
	p := u.persistence
	if p == nil {
		return
	}
	p.RecordPrompt()
	u.requestSessionSave()
}

func (u *UI) closeSession() {
	if u.persistence == nil {
		return
	}
	u.reportSave(u.saveSession(true))
}

func (u *UI) resumeSession() {
	u.resumeSessionID("")
}

func (u *UI) resumeSessionID(requestedID string) {
	p := u.persistence
	if p == nil {
		u.view.PrintSystemMessage("Session resume is unavailable.")
		return
	}
	currentID := p.Current().ID
	if requestedID == currentID {
		return
	}
	id := requestedID
	if id == "" {
		if u.sessionCatalog != nil {
			u.browseSessions(false)
			return
		}
		choices, err := p.List()
		if err != nil {
			u.view.PrintSystemMessage("Cannot list sessions: " + err.Error())
			return
		}
		if len(choices) == 0 {
			u.view.PrintSystemMessage("No saved sessions for this workspace.")
			return
		}
		var accepted bool
		_ = u.inputCtrl().RunRawSelector(func(*interruptReader) error {
			id, accepted, err = u.pickSession(choices, u.restoreSession)
			return nil
		})
		u.termView().RepaintActive()
		if err != nil {
			u.view.PrintSystemMessage(err.Error())
			return
		}
		if !accepted {
			return
		}
		id = p.Current().ID
		if id == currentID {
			return
		}
	} else {
		if err := u.restoreSession(id); err != nil {
			if errors.Is(err, os.ErrNotExist) && u.sessionCatalog != nil {
				entries, lookupErr := u.sessionCatalog.ListForWorkspace(p.Current().Workspace, id)
				switch {
				case lookupErr != nil:
					err = lookupErr
				case len(entries) > 1:
					err = fmt.Errorf("ambiguous session ID, use the /resume picker")
				case len(entries) == 1 && entries[0].Linked:
					if err = u.openSessionEntry(entries[0]); err == nil {
						return
					}
				}
			}
			u.view.PrintSystemMessage("Cannot resume: " + err.Error())
			return
		}
	}
	u.activateRestoredTab()
	if _, err := p.store.LoadMetadata(id); err != nil {
		u.view.PrintSystemMessage("Session metadata: " + err.Error())
	}
}

func (u *UI) restoreSession(id string) error        { return u.persistence.Resume(id) }
func (u *UI) deleteSession(id string) (bool, error) { return u.persistence.Delete(id) }
func (u *UI) deleteAllSessions() (bool, error)      { return u.persistence.DeleteAll() }

func (a sessionAdapter) FlushEvents() {
	if flusher, ok := a.ui.manager.(interface{ FlushEvents() }); ok && a.ui.agentEventsDone != nil {
		flusher.FlushEvents()
	}
}

func (a sessionAdapter) PrepareResume(snap session.Snapshot) (session.PreparedSession, error) {
	if a.Restore == nil {
		return session.PreparedSession{}, fmt.Errorf("session restore is unavailable")
	}
	presentation := savedPresentation{Active: "main", Verbose: a.ui.VerboseEnabled()}
	data, err := presentationData(snap.Attachment)
	if err != nil {
		return session.PreparedSession{}, err
	}
	if data != nil {
		if err := json.Unmarshal(data, &presentation); err != nil {
			return session.PreparedSession{}, err
		}
	}
	stage := a.ui.stageAgentViews()
	manager, err := a.Restore(stage, snap)
	if err != nil {
		if manager != nil {
			manager.Shutdown()
		}
		return session.PreparedSession{}, err
	}
	if data == nil {
		for id := range stage.views {
			presentation.Views = append(presentation.Views, savedView{ID: id})
		}
	}
	if err := presentation.hydrate(stage.views, manager); err != nil {
		manager.Shutdown()
		return session.PreparedSession{}, err
	}
	return a.prepared(stage, manager, presentation, false)
}

func (a sessionAdapter) PrepareFresh(main session.SavedAgent) (session.PreparedSession, error) {
	if a.Fresh == nil {
		return session.PreparedSession{}, fmt.Errorf("fresh session creation is unavailable")
	}
	stage := a.ui.stageAgentViews()
	manager, err := a.Fresh(stage, main)
	if err != nil {
		if manager != nil {
			manager.Shutdown()
		}
		return session.PreparedSession{}, fmt.Errorf("cannot prepare fresh session: %w", err)
	}
	if len(stage.views) != 1 {
		manager.Shutdown()
		return session.PreparedSession{}, fmt.Errorf("invalid fresh session interface")
	}
	return a.prepared(stage, manager, savedPresentation{Active: "main", Verbose: a.ui.VerboseEnabled()}, true)
}

func (a sessionAdapter) prepared(stage *stagedAgentViews, manager AgentController, presentation savedPresentation, fresh bool) (session.PreparedSession, error) {
	value, found := manager.Runner(presentation.Active)
	runner, ok := value.(Runner)
	if !found || !ok || stage.views[presentation.Active] == nil {
		manager.Shutdown()
		return session.PreparedSession{}, fmt.Errorf("missing runner for saved tab %q", presentation.Active)
	}
	return session.PreparedSession{
		Discard: manager.Shutdown,
		Install: func() { a.ui.installSession(stage, manager, runner, presentation, fresh) },
	}, nil
}

func (u *UI) installSession(stage *stagedAgentViews, manager AgentController, runner Runner, presentation savedPresentation, fresh bool) {
	u.shutdownAgentManager()
	u.view.mu.Lock()
	u.views = stage.views
	stage.views = nil
	for _, v := range u.views {
		v.display.staged = false
		v.display.history.onChange = u.signalPresentation
	}
	u.applySessionPresentationLocked(presentation)
	u.selectAgentViewLocked()
	label := u.setRunnerLocked(runner)
	u.manager = manager
	if fresh {
		u.view.queue = queuePanel{}
	}
	u.view.mu.Unlock()
	if fresh {
		u.inputController.ResetInteractions()
	}
	u.applyRunnerPresentation(runner, label)
	u.startAgentEvents(manager)
	u.signalPresentation()
}

func (u *UI) applySessionPresentationLocked(presentation savedPresentation) {
	u.view.clearToastLocked()
	u.activeAgent = presentation.Active
	u.inputController.ReplaceDrafts(presentation.Drafts)
	u.verbose = presentation.Verbose
	u.cursors.consultation = presentation.ConsultationCursor
	u.cursors.delegation = presentation.DelegationCursor
	u.cursors.steering = presentation.SteeringCursor
}

func (u *UI) selectAgentViewLocked() {
	v := u.views[u.activeAgent]
	u.view.display = v.display
	u.view.responseWriter = v.response
	u.provider = v.provider
	u.model = v.model
	u.skills.onSkills = v.onSkills
}

func (u *UI) activateRestoredTab() {
	u.updateActiveCancellation()
	u.termView().RepaintActive()
	if draft := u.inputController.Draft(u.activeAgent); draft != "" {
		u.inputController.InjectDraft(draft)
	}
}
