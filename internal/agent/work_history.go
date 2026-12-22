package agent

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"qcode/internal/llm"
	"qcode/internal/prompt"
	"qcode/internal/session"
	"qcode/internal/trust"
)

type WorkMatch struct {
	RequestID string    `json:"request_id"`
	AgentID   string    `json:"agent_id"`
	AgentName string    `json:"agent_name"`
	Available bool      `json:"available"`
	Status    string    `json:"status"`
	Task      string    `json:"task"`
	Findings  string    `json:"findings,omitempty"`
	Files     string    `json:"files,omitempty"`
	Created   time.Time `json:"created"`
	Finished  time.Time `json:"finished,omitempty"`
}

type WorkSearch struct {
	Matches    []WorkMatch `json:"matches"`
	Total      int         `json:"total"`
	NextOffset *int        `json:"next_offset,omitempty"`
}

// AgentKnowledge returns the latest completed finding recorded for an agent.
// This is the same persisted final-answer material that can be injected into
// the main agent's temporary historical context before a consultation.
func (m *AgentManager) AgentKnowledge(agentID string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for index := len(m.work) - 1; index >= 0; index-- {
		work := m.work[index]
		if work.AgentID == agentID && strings.TrimSpace(work.Response) != "" {
			return work.Response
		}
	}
	return ""
}

// SearchWork searches shared tasks, including closed agents and records
// evicted from the in-memory result cache. Only excerpts enter model context.
func (m *AgentManager) SearchWork(query, agentID string, offset int) WorkSearch {
	m.mu.RLock()
	defer m.mu.RUnlock()
	indices := m.matchWorkLocked(query, agentID)
	result := WorkSearch{Matches: []WorkMatch{}, Total: len(indices)}
	offset = max(0, min(offset, len(indices)))
	end := min(offset+10, len(indices))
	for _, index := range indices[offset:end] {
		result.Matches = append(result.Matches, m.workMatchLocked(index, query))
	}
	if end < len(indices) {
		result.NextOffset = &end
	}
	return result
}

func queryTerms(query string) []string {
	words := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	const stop = " a an and are as at be by can could do for from has have how i in is it me of on or please that the their them these this to was we were what when which with would you "
	seen := map[string]bool{}
	var terms []string
	for _, word := range words {
		if !seen[word] && !strings.Contains(stop, " "+word+" ") {
			terms = append(terms, word)
			seen[word] = true
		}
	}
	return terms
}

func (m *workJournal) matchWorkLocked(query, agentID string) []int {
	terms := queryTerms(query)
	type scored struct{ index, score int }
	var matches []scored
	for i, work := range m.work {
		if work.HelperOnly || work.AgentID == "main" || agentID != "" && work.AgentID != agentID {
			continue
		}
		text := strings.ToLower(steeredPrompt(work) + "\n" + work.Response + "\n" + strings.Join(work.ChangedFiles, " ") + "\n" + work.AgentName)
		score := 0
		for _, term := range terms {
			if strings.Contains(text, term) {
				score++
			}
		}
		if score > 0 || strings.TrimSpace(query) == "" {
			matches = append(matches, scored{i, score})
		}
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		return matches[i].index > matches[j].index
	})
	indices := make([]int, len(matches))
	for i, match := range matches {
		indices[i] = match.index
	}
	return indices
}

func excerpt(text, query string, limit int) string {
	if len(text) <= limit {
		return text
	}
	// Locate against the original bytes: Unicode lowercasing can change byte
	// offsets, so case-insensitive matching is performed rune by rune here.
	lower := strings.ToLower(text)
	for _, term := range queryTerms(query) {
		at := strings.Index(lower, term)
		if at < 0 {
			continue
		}
		runesBefore := utf8.RuneCountInString(lower[:at])
		byteAt := 0
		for n := 0; n < runesBefore && byteAt < len(text); n++ {
			_, size := utf8.DecodeRuneInString(text[byteAt:])
			byteAt += size
		}
		start := max(0, byteAt-limit/3)
		for start > 0 && !utf8.RuneStart(text[start]) {
			start--
		}
		if start > 0 {
			return "..." + truncateUTF8(text[start:], limit-3)
		}
		break
	}
	return truncateUTF8(text, limit)
}

func (m *AgentManager) workMatchLocked(index int, query string) WorkMatch {
	w := m.work[index]
	s := m.sessions[w.AgentID]
	available := s != nil && s.summary.Status != StatusClosing
	return WorkMatch{RequestID: w.RequestID, AgentID: w.AgentID, AgentName: truncateUTF8(w.AgentName, 64), Available: available,
		Status: w.Status, Task: excerpt(steeredPrompt(w), query, 256), Findings: excerpt(w.Response, query, 768), Files: truncateUTF8(strings.Join(w.ChangedFiles, ", "), 256), Created: w.Created, Finished: w.Finished}
}

// TaskContext is computed once before each new main request, on the agent's
// owning goroutine. It searches the shared journal and suggests one best match
// per agent, with pagination available through search_agent_work.
func (t *managedToolset) TaskContext(query string) string {
	if !t.main {
		return ""
	}
	m := t.manager
	m.mu.RLock()
	defer m.mu.RUnlock()
	indices := m.matchWorkLocked(query, "")
	if len(indices) == 0 {
		return ""
	}
	seen := map[string]bool{}
	matches := []WorkMatch{}
	for _, index := range indices {
		id := m.work[index].AgentID
		if seen[id] {
			continue
		}
		seen[id] = true
		if len(matches) < DefaultMaxAgents {
			matches = append(matches, m.workMatchLocked(index, query))
		}
	}
	data, _ := json.Marshal(struct {
		Matches       []WorkMatch `json:"matches"`
		RelatedAgents int         `json:"related_agents"`
	}{matches, len(seen)})
	return prompt.AgentHistoryReference + string(data)
}

func (t *managedToolset) searchWork(arguments json.RawMessage) (llm.ToolResult, error) {
	var args struct {
		Query   string `json:"query"`
		AgentID string `json:"agent_id"`
		Offset  int    `json:"offset"`
	}
	if err := json.Unmarshal(arguments, &args); err != nil {
		return llm.ToolResult{}, fmt.Errorf("invalid search_agent_work arguments: %w", err)
	}
	if args.Offset < 0 {
		return llm.ToolResult{}, fmt.Errorf("offset must be non-negative")
	}
	data, _ := json.Marshal(t.manager.SearchWork(args.Query, args.AgentID, args.Offset))
	return llm.ToolResult{Output: string(data)}, nil
}

func (m *AgentManager) SaveWorkHistory() *session.WorkHistory {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.saveWorkHistoryLocked()
}

// WorkRecords returns an independent snapshot of the durable request journal.
// Presentation code uses this narrower view instead of the persistence shape.
func (m *AgentManager) WorkRecords() []session.WorkRecord {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.snapshot()
}

func (m *AgentManager) saveWorkHistoryLocked() *session.WorkHistory {
	state := &session.WorkHistory{NextRequestID: m.nextRequestID, Events: append([]session.ConsultationEvent(nil), m.consultationEvents...), SteeringEvents: append([]session.SteeringEvent(nil), m.steeringEvents...), Delegations: append([]session.DelegationEvent(nil), m.delegationEvents...)}
	if len(m.work) > 0 {
		state.Records = m.snapshot()
	}
	return state
}

// RestoreWorkHistory runs on a detached, restored manager before any requests.
// Old snapshots have no journal. Unfinished requests are recorded as interrupted
// and are never resubmitted implicitly.
func (m *AgentManager) RestoreWorkHistory(saved *session.WorkHistory) error {
	if saved == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.shutdown {
		return ErrManagerClosed
	}
	if len(m.work) != 0 || m.nextRequestID != 0 {
		return fmt.Errorf("work history already initialized")
	}
	records, err := validateWorkHistory(saved, m.nextID)
	if err != nil {
		return err
	}
	m.restoreEvents(saved)
	m.work, m.nextRequestID = records, saved.NextRequestID
	for i := range m.work {
		work := &m.work[i]
		for j := range work.Steers {
			if work.Steers[j].State == session.InputPending || work.Steers[j].State == session.InputReplanning {
				m.steerStateLocked(&promptRequest{journalIndex: i, targetID: work.AgentID}, j, session.InputInterrupted)
			}
		}
		if _, exists := m.sessions[work.AgentID]; !exists {
			m.closed[work.AgentID] = struct{}{}
		}
		if work.Status == "queued" || work.Status == "running" {
			work.Status, work.Error, work.Finished = "interrupted", "Interrupted when the previous process ended", time.Now().UTC()
			work.Response = ""
			if work.Consultation {
				m.recordConsultationEventLocked(session.ConsultationEvent{AgentID: work.AgentID, RequestID: work.RequestID, Status: work.Status, Error: work.Error})
			}
		}
	}
	return nil
}

func steeredPrompt(work session.WorkRecord) string {
	text := work.Prompt
	for _, item := range work.Steers {
		if item.State == session.InputDelivered {
			text += "\nUser steering (" + item.Actor + "): " + item.Text
		}
	}
	return text
}

type workJournal struct {
	work          []session.WorkRecord
	nextRequestID uint64
}

func (m *workJournal) recordQueued(req *promptRequest, agent AgentSummary) int {
	index := len(m.work)
	m.work = append(m.work, session.WorkRecord{
		Source: req.source, Actor: req.actor,
		RequestID: req.id, AgentID: req.targetID,
		AgentName: agent.Name, Model: agent.Model,
		Prompt: req.prompt, Status: "queued", Created: time.Now().UTC(),
		Consultation: !req.deadline.IsZero(),
		ChangedFiles: append([]string(nil), req.files...),
	})
	return index
}

func (m *workJournal) allocateRequestID() (string, bool) {
	if m.nextRequestID == ^uint64(0) {
		return "", false
	}
	m.nextRequestID++
	return fmt.Sprintf("request-%d", m.nextRequestID), true
}

func (m *workJournal) recordFinished(index int, response string, err error, files []string) *session.WorkRecord {
	work := &m.work[index]
	work.Status, work.Finished = requestStatus(err), time.Now().UTC()
	work.ChangedFiles = append([]string(nil), files...)
	if err == nil {
		work.Response = response
	} else {
		work.Error = err.Error()
	}
	return work
}

func (m *workJournal) snapshot() []session.WorkRecord {
	records := make([]session.WorkRecord, len(m.work))
	for i, work := range m.work {
		records[i] = cloneWorkRecord(work)
	}
	return records
}

func cloneWorkRecord(work session.WorkRecord) session.WorkRecord {
	work.ChangedFiles = append([]string(nil), work.ChangedFiles...)
	work.Steers = append([]session.SteeringInput(nil), work.Steers...)
	work.Activities = append([]session.WorkActivity(nil), work.Activities...)
	return work
}

func validateWorkHistory(saved *session.WorkHistory, nextAgentID int) ([]session.WorkRecord, error) {
	seen := map[string]bool{}
	records := make([]session.WorkRecord, 0, len(saved.Records))
	for _, work := range saved.Records {
		n, err := strconv.ParseUint(strings.TrimPrefix(work.RequestID, "request-"), 10, 64)
		if err != nil || n == 0 || n > saved.NextRequestID || work.RequestID != fmt.Sprintf("request-%d", n) || seen[work.RequestID] || work.AgentID == "" {
			return nil, fmt.Errorf("invalid work history request")
		}
		if work.AgentID != "main" {
			id, err := strconv.Atoi(strings.TrimPrefix(work.AgentID, "agent-"))
			if err != nil || id < 1 || id > nextAgentID || work.AgentID != fmt.Sprintf("agent-%d", id) {
				return nil, fmt.Errorf("invalid work history agent")
			}
		}
		switch work.Status {
		case "queued", "running", "completed", "failed", "cancelled", "timed_out", "interrupted":
		default:
			return nil, fmt.Errorf("invalid work history status")
		}
		seen[work.RequestID] = true
		work = cloneWorkRecord(work)
		work.Response, _ = trust.UnwrapRestored("assistant", work.Response)
		records = append(records, work)
	}
	if err := validateEventSequences(saved); err != nil {
		return nil, err
	}
	for i := range records {
		for _, item := range records[i].Steers {
			n, err := strconv.ParseUint(strings.TrimPrefix(item.ID, "request-"), 10, 64)
			if err != nil || n == 0 || n > saved.NextRequestID || item.ID != fmt.Sprintf("request-%d", n) || seen[item.ID] || item.ParentTaskID != records[i].RequestID {
				return nil, fmt.Errorf("invalid steering input")
			}
			seen[item.ID] = true
			switch item.State {
			case session.InputPending, session.InputReplanning, session.InputDelivered, session.InputSuperseded, session.InputCancelled, session.InputInterrupted:
			default:
				return nil, fmt.Errorf("invalid steering state")
			}
		}
	}
	return records, nil
}

func (m *workJournal) recordActivity(index int, event session.WorkActivity) {
	if index < 0 || index >= len(m.work) {
		return
	}
	work := &m.work[index]
	if len(work.Activities) >= session.MaxWorkActivities {
		work.ActivitiesTruncated = true
		return
	}
	work.Activities = append(work.Activities, event)
}

func (m *workJournal) recordStarted(index int, started time.Time) {
	m.work[index].Status = "running"
	m.work[index].Started = started.UTC()
}
