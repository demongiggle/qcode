package session

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Checkpoint combines the conversation and the frontend state sampled from it.
type Checkpoint struct {
	Agents     []SavedAgent
	NextID     int
	Work       *WorkHistory
	Attachment *Attachment
}

// PreparedSession owns a validated replacement until the service installs it.
// Failed preparation must release its resources before returning.
type PreparedSession struct {
	Install func()
	Discard func()
}

type SessionAdapter interface {
	Agents() []Summary
	MainCheckpoint() (SavedAgent, bool)
	Revision() uint64
	Checkpoint() (Checkpoint, bool, error)
	FlushEvents()
	PrepareResume(Snapshot) (PreparedSession, error)
	PrepareFresh(SavedAgent) (PreparedSession, error)
}

// Service serializes checkpoints and session changes within a process. The
// store separately serializes file operations across processes.
type Service struct {
	mu            sync.Mutex
	store         *Store
	adapter       SessionAdapter
	current       Snapshot
	lastContent   string
	lastSequence  uint64
	sequenceSaved bool
	lastError     string
}

func NewService(store *Store, current Snapshot, adapter SessionAdapter) *Service {
	return &Service{store: store, current: current, adapter: adapter}
}

// Lock orders external agent operations, such as prompt submission, against
// a session handoff. Service methods acquire this lock unless marked Locked.
func (s *Service) Lock()   { s.mu.Lock() }
func (s *Service) Unlock() { s.mu.Unlock() }

func (s *Service) Current() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

func (s *Service) SaveStatus() (failed, departed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastError != "", !s.current.Left.IsZero()
}

func (s *Service) ReportSave(err error) (newError bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	message := ""
	if err != nil {
		message = err.Error()
	}
	newError = message != "" && message != s.lastError
	s.lastError = message
	return newError
}

func (s *Service) RecordPrompt() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.RecordPromptLocked()
}

func (s *Service) RecordPromptLocked() { s.current.Recency = time.Now().UTC() }

func (s *Service) Save(left bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked(left, s.adapter.Revision())
}

func (s *Service) Poll() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sequence := s.adapter.Revision()
	if s.sequenceSaved && sequence == s.lastSequence && busyAgent(s.adapter.Agents()) == "" {
		return nil
	}
	return s.saveLocked(false, sequence)
}

func (s *Service) saveLocked(left bool, sequence uint64) error {
	checkpoint, ready, err := s.adapter.Checkpoint()
	if err != nil || !ready {
		return err
	}
	snap := s.current
	hasContent, err := snap.updateMetadata(checkpoint)
	if err != nil {
		return err
	}
	if !hasContent && len(s.current.DirectoryKeys) == 0 {
		s.lastSequence, s.sequenceSaved = sequence, true
		return nil
	}
	snap.Agents = checkpoint.Agents
	snap.NextID = checkpoint.NextID
	snap.Attachment = checkpoint.Attachment
	snap.Work = checkpoint.Work
	snap.Recency = ResumeTime(snap)
	snap.Saved = time.Time{}
	snap.Left = time.Time{}
	content, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	if !left && string(content) == s.lastContent {
		s.lastSequence, s.sequenceSaved = sequence, true
		return nil
	}
	snap.Saved = time.Now().UTC()
	if left {
		snap.Left = snap.Saved
	}
	if err := s.store.Save(snap); err != nil {
		return err
	}
	s.current = snap
	s.lastContent = string(content)
	s.lastSequence, s.sequenceSaved = sequence, true
	return nil
}

// updateMetadata indexes registrations across live tabs in the same pass as
// preview extraction. Temporary visits and sandbox grants do not link sessions.
func (s *Snapshot) updateMetadata(checkpoint Checkpoint) (bool, error) {
	s.DirectoryKeys = nil
	seen := map[string]bool{s.Workspace: true}
	// The journal covers queued prompts and reset or compacted conversations.
	work := checkpoint.Work
	hasContent := work != nil && (len(work.Records) > 0 || len(work.Events) > 0 || len(work.SteeringEvents) > 0)
	for _, a := range checkpoint.Agents {
		var state struct {
			Tools    struct{ Directories []string }
			Messages []struct {
				Role, Content string
				Images        []json.RawMessage
			}
		}
		if err := json.Unmarshal(a.State, &state); err != nil {
			return false, err
		}
		for _, path := range state.Tools.Directories {
			if !seen[path] && filepath.IsAbs(path) {
				seen[path] = true
				s.DirectoryKeys = append(s.DirectoryKeys, workspaceKey(path))
			}
		}
		for _, m := range state.Messages {
			if m.Role == "user" && (strings.TrimSpace(m.Content) != "" || len(m.Images) > 0) {
				hasContent = true
			}
			if a.Summary.ID == "main" && (m.Role == "user" || m.Role == "assistant") && strings.TrimSpace(m.Content) != "" {
				s.Preview = m.Content
			}
		}
	}
	slices.Sort(s.DirectoryKeys)
	return hasContent || len(s.DirectoryKeys) != 0, nil
}

func busyAgent(agents []Summary) string {
	for _, agent := range agents {
		switch agent.Status {
		case StatusRunning, StatusWaitingForApproval, StatusClosing:
			return agent.ID
		}
	}
	return ""
}

func (s *Service) List() ([]Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listLocked()
}

func (s *Service) listLocked() ([]Entry, error) {
	entries, err := s.store.List()
	if err != nil {
		return nil, err
	}
	for i := range entries {
		entries[i].Current = entries[i].ID == s.current.ID
	}
	return entries, nil
}

// BusyAgent returns the ID of a running, approval-waiting, or closing
// agent, or "" when every agent can be handed off safely.
func (s *Service) BusyAgent() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return busyAgent(s.adapter.Agents())
}

// DeleteCurrentWith runs the prepare-fresh-then-remove-then-install handoff
// with a caller-supplied removal, so global deletions that include the
// current session share the local Delete/DeleteAll semantics.
func (s *Service) DeleteCurrentWith(remove func() error) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deleteCurrentLocked(remove)
}

func (s *Service) Resume(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == s.current.ID {
		return nil
	}
	if busy := busyAgent(s.adapter.Agents()); busy != "" {
		return fmt.Errorf("finish or cancel busy agent %s before resuming", busy)
	}
	snap, err := s.store.LoadForResume(id)
	if err != nil {
		return err
	}
	prepared, err := s.adapter.PrepareResume(snap)
	if err != nil {
		return err
	}
	s.adapter.FlushEvents()
	if err := s.saveLocked(true, s.adapter.Revision()); err != nil {
		prepared.Discard()
		return fmt.Errorf("cannot save current session: %w", err)
	}
	s.install(prepared, snap)
	return nil
}

func (s *Service) Delete(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != s.current.ID {
		return false, s.store.Delete(id)
	}
	return s.deleteCurrentLocked(func() error { return s.store.Delete(id) })
}

func (s *Service) DeleteAll() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := s.listLocked()
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if entry.Current {
			return s.deleteCurrentLocked(func() error {
				if err := s.store.DeleteAll(s.current.ID); err != nil {
					return err
				}
				return s.store.Delete(s.current.ID)
			})
		}
	}
	return false, s.store.DeleteAll()
}

func (s *Service) deleteCurrentLocked(remove func() error) (bool, error) {
	if busy := busyAgent(s.adapter.Agents()); busy != "" {
		return false, fmt.Errorf("finish or cancel busy agent %s before deleting the current session", busy)
	}
	main, ok := s.adapter.MainCheckpoint()
	if !ok {
		return false, fmt.Errorf("main agent checkpoint is unavailable")
	}
	snap, err := s.store.New()
	if err != nil {
		return false, err
	}
	prepared, err := s.adapter.PrepareFresh(main)
	if err != nil {
		return false, err
	}
	if err := remove(); err != nil {
		prepared.Discard()
		return false, err
	}
	s.install(prepared, snap)
	return true, nil
}

func (s *Service) install(prepared PreparedSession, snap Snapshot) {
	prepared.Install()
	s.current = snap
	s.current.Recency = ResumeTime(snap)
	s.current.Left = time.Time{}
	s.lastContent = ""
	s.sequenceSaved = false
	s.lastError = ""
}
