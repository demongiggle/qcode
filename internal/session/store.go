package session

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const SnapshotVersion = 1

type SavedAgent struct {
	Summary      Summary
	State        json.RawMessage
	LatestPrompt string `json:",omitempty"`
}

type Snapshot struct {
	// Keep this optional lookup field first so /resume can skip unrelated
	// workspaces without reading their conversation payloads.
	DirectoryKeys          []string `json:",omitempty"`
	Version                int
	ID, Workspace, Preview string
	Created, Saved, Left   time.Time
	Agents                 []SavedAgent
	NextID                 int
	Attachment             *Attachment  `json:",omitempty"`
	Work                   *WorkHistory `json:",omitempty"`
	// Recency preserves resume ordering across saves and advances on user prompts.
	Recency time.Time `json:",omitempty"`
}

// Attachment is optional frontend state, encoded and versioned by its owner.
type Attachment struct {
	Kind    string
	Version int
	Data    json.RawMessage
}

type Entry struct {
	Snapshot
	Metadata
	WorkspaceKey    string
	Current         bool
	Linked          bool // /resume entry owned by a different workspace
	Problem         string
	MetadataProblem string
}

type Metadata struct {
	Name   string
	Pinned bool
}

type SnapshotFilter func(Snapshot) (Snapshot, error)

// The filter is installed before the store is used concurrently.
type Store struct {
	dir, workspace string
	workspaceKey   string
	filter         SnapshotFilter
	nameFilter     func(string) string
	mu             sync.Mutex
}

func (s *Store) SetSnapshotFilter(filter SnapshotFilter) { s.filter = filter }
func (s *Store) SetDefaultSnapshotFilter(filter SnapshotFilter) {
	if s.filter == nil {
		s.filter = filter
	}
}

// SetDefaultNameFilter installs the persistence text policy before concurrent
// use, independently of conversation validation and rewriting.
func (s *Store) SetDefaultNameFilter(filter func(string) string) {
	if s.nameFilter == nil {
		s.nameFilter = filter
	}
}
func (s *Store) Sanitize(snap Snapshot) (Snapshot, error) {
	if s.filter != nil {
		return s.filter(snap)
	}
	return snap, nil
}

// LoadForResume rewrites sanitized state before exposing it. The read and
// rewrite share a transaction with all snapshot writers so opening a session
// cannot roll back another process's save or recreate its deletion.
func (s *Store) LoadForResume(id string) (Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	lock, err := s.lockSnapshots()
	if err != nil {
		return Snapshot{}, err
	}
	defer lock.Close()
	snap, err := s.Load(id)
	if err != nil {
		return snap, err
	}
	snap, err = s.Sanitize(snap)
	if err != nil {
		return Snapshot{}, err
	}
	if s.filter != nil {
		if err = s.saveSanitized(snap); err != nil {
			return Snapshot{}, fmt.Errorf("rewrite sanitized session: %w", err)
		}
	}
	return snap, nil
}

func DefaultDirectory() (string, error) {
	if runtime.GOOS == "linux" {
		if p := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(p) {
			return filepath.Join(p, "qcode", "sessions"), nil
		}
		home, err := os.UserHomeDir()
		return filepath.Join(home, ".local", "state", "qcode", "sessions"), err
	}
	p, err := os.UserConfigDir()
	return filepath.Join(p, "qcode", "sessions"), err
}

func Open(directory, workspace string) (*Store, error) {
	p, err := filepath.Abs(workspace)
	if err != nil {
		return nil, err
	}
	p, err = filepath.EvalSymlinks(p)
	if err != nil {
		return nil, err
	}
	s := &Store{dir: filepath.Join(directory, workspaceKey(p)), workspace: p}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return nil, err
	}
	return s, nil
}

func workspaceKey(workspace string) string {
	hash := sha256.Sum256([]byte(workspace))
	return hex.EncodeToString(hash[:])
}

func (s *Store) matchesWorkspace(workspace string) bool {
	if s.workspaceKey != "" {
		return filepath.IsAbs(workspace) && workspaceKey(workspace) == s.workspaceKey
	}
	return workspace == s.workspace
}

func validID(id string) bool {
	b, err := hex.DecodeString(id)
	return err == nil && len(b) == 16
}

func (s *Store) New() (Snapshot, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return Snapshot{}, err
	}
	snap := Snapshot{Version: SnapshotVersion, ID: hex.EncodeToString(id[:]), Workspace: s.workspace, Created: time.Now().UTC()}
	return snap, nil
}

func (s *Store) Save(snap Snapshot) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	lock, err := s.lockSnapshots()
	if err != nil {
		return err
	}
	defer lock.Close()
	return s.save(snap)
}

// Delete removes metadata before the snapshot without reading either. Like
// Save, it is serialized across processes; a later save may recreate the ID.
func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	lock, err := s.lockSnapshots()
	if err != nil {
		return err
	}
	defer lock.Close()
	return s.delete(id)
}

func (s *Store) delete(id string) error {
	if !validID(id) {
		return fmt.Errorf("invalid session ID")
	}
	for _, path := range []string{
		filepath.Join(s.dir, "metadata", id+".name.json"),
		filepath.Join(s.dir, "metadata", id+".pin.json"),
		filepath.Join(s.dir, id+".json"),
	} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// DeleteAll removes every snapshot and metadata entry in this workspace. An
// optional excluded ID lets a caller retain its current session until a fresh
// replacement is prepared and every other deletion has succeeded.
func (s *Store) DeleteAll(excluded ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	lock, err := s.lockSnapshots()
	if err != nil {
		return err
	}
	defer lock.Close()
	skip := make(map[string]bool, len(excluded))
	for _, id := range excluded {
		if !validID(id) {
			return fmt.Errorf("invalid session ID")
		}
		skip[id] = true
	}
	ids := map[string]bool{}
	for _, directory := range []string{s.dir, filepath.Join(s.dir, "metadata")} {
		files, err := os.ReadDir(directory)
		if os.IsNotExist(err) && directory != s.dir {
			continue
		}
		if err != nil {
			return err
		}
		for _, file := range files {
			id := strings.TrimSuffix(file.Name(), ".json")
			if directory != s.dir {
				switch {
				case strings.HasSuffix(file.Name(), ".name.json"):
					id = strings.TrimSuffix(file.Name(), ".name.json")
				case strings.HasSuffix(file.Name(), ".pin.json"):
					id = strings.TrimSuffix(file.Name(), ".pin.json")
				default:
					continue
				}
			}
			if strings.HasSuffix(file.Name(), ".json") && validID(id) && !skip[id] {
				ids[id] = true
			}
		}
	}
	ordered := make([]string, 0, len(ids))
	for id := range ids {
		ordered = append(ordered, id)
	}
	sort.Strings(ordered)
	for _, id := range ordered {
		if err := s.delete(id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) save(snap Snapshot) error {
	if !validID(snap.ID) || snap.Workspace != s.workspace || snap.Version != SnapshotVersion {
		return fmt.Errorf("invalid session snapshot")
	}
	snap, err := s.Sanitize(snap)
	if err != nil {
		return err
	}
	return s.saveSanitized(snap)
}

// saveSanitized persists a snapshot that has already passed through Sanitize.
// Only the post-Sanitize result may use this path, so nothing unsanitized
// ever reaches disk via this helper. It repeats the identity validation that
// save performs after filtering, then does the same marshal + atomicWrite.
func (s *Store) saveSanitized(snap Snapshot) error {
	if !validID(snap.ID) || snap.Workspace != s.workspace || snap.Version != SnapshotVersion {
		return fmt.Errorf("invalid filtered session snapshot")
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	return atomicWrite(s.dir, snap.ID+".json", data)
}

// atomicWrite creates a private temporary file and replaces only its target.
// Snapshot saves and individual metadata fields never overwrite one another.
func atomicWrite(dir, name string, data []byte) error {
	f, err := os.CreateTemp(dir, ".session-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return replaceFile(f.Name(), filepath.Join(dir, name))
}

func (s *Store) Load(id string) (Snapshot, error) {
	var snap Snapshot
	if !validID(id) {
		return snap, fmt.Errorf("invalid session ID")
	}
	data, err := os.ReadFile(filepath.Join(s.dir, id+".json"))
	if err != nil {
		return snap, err
	}
	var stored struct {
		*Snapshot
		Presentation json.RawMessage // Legacy terminal state.
	}
	stored.Snapshot = &snap
	if err := json.Unmarshal(data, &stored); err != nil {
		return snap, err
	}
	if snap.Attachment == nil && len(stored.Presentation) > 0 && string(stored.Presentation) != "null" {
		snap.Attachment = &Attachment{Kind: "tui", Version: 1, Data: stored.Presentation}
	}
	if snap.ID != id || !s.matchesWorkspace(snap.Workspace) || snap.Version != SnapshotVersion {
		return snap, fmt.Errorf("incompatible session snapshot %s", id)
	}
	return snap, nil
}

func Departure(s Snapshot) time.Time {
	if !s.Left.IsZero() {
		return s.Left
	}
	return s.Saved
}

// ResumeTime retains the existing order for snapshots saved before Recency was
// introduced. A new session without a prompt starts at its creation time.
func ResumeTime(s Snapshot) time.Time {
	if !s.Recency.IsZero() {
		return s.Recency
	}
	if when := Departure(s); !when.IsZero() {
		return when
	}
	return s.Created
}

// listHeader carries only the snapshot fields the resume picker and the
// remote catalog need. Agent checkpoints, presentation history, and work
// journals are deliberately absent: decoding them for every saved session
// (and running the redaction filter over all of it) is what made listing
// slow, while the picker only shows the preview, timestamps, and tab count.
// Agents counts tabs without retaining any checkpoint bytes: each stored
// array element decodes into a zero-size value, so no agent state, terminal
// history, or journal payload is ever materialized.
type listHeader struct {
	DirectoryKeys          []string
	Version                int
	ID, Workspace, Preview string
	Created, Saved, Left   time.Time
	Recency                time.Time `json:",omitempty"`
	Agents                 []struct{}
}

// loadListHeader reads the picker-visible snapshot fields without parsing
// agent checkpoints, presentation history, or work journals. It enforces the
// same identity checks as Load so foreign or incompatible files are
// reported as problems rather than listed as sessions.
func (s *Store) loadListHeader(id string) (Snapshot, int, error) {
	data, err := os.ReadFile(filepath.Join(s.dir, id+".json"))
	if err != nil {
		return Snapshot{}, 0, err
	}
	var header listHeader
	if err := json.Unmarshal(data, &header); err != nil {
		return Snapshot{}, 0, err
	}
	if header.ID != id || !s.matchesWorkspace(header.Workspace) || header.Version != SnapshotVersion {
		return Snapshot{}, 0, fmt.Errorf("incompatible session snapshot %s", id)
	}
	snap := Snapshot{
		DirectoryKeys: header.DirectoryKeys,
		Version:       header.Version,
		ID:            header.ID,
		Workspace:     header.Workspace,
		Preview:       header.Preview,
		Created:       header.Created,
		Saved:         header.Saved,
		Left:          header.Left,
		Recency:       header.Recency,
	}
	return snap, len(header.Agents), nil
}

// List returns the picker-visible summary of every saved session. Only the
// metadata header of each snapshot file is decoded, and the installed filter
// runs on that metadata-only snapshot (no Agents, Attachment, or Work), so
// the redacted preview shown in the picker never carries conversation payload
// and listing cost stays proportional to file headers rather than history.
//
// Deliberate trade-off: deep payload validation now happens at resume time
// (Store.LoadForResume) rather than list time. A snapshot whose agent
// payload the policy would reject still cannot leak: only the redacted
// preview is displayed, the payload itself is never loaded, and LoadForResume
// still validates and sanitizes the full snapshot before restoring it. Such
// a session lists without a problem marker and fails when resumed.
func (s *Store) List() ([]Entry, error) {
	return s.list("", "")
}

func (s *Store) list(directoryKey, requestedID string) ([]Entry, error) {
	files, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var entries []Entry
	for _, file := range files {
		if !strings.HasSuffix(file.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(file.Name(), ".json")
		if !validID(id) || requestedID != "" && id != requestedID {
			continue
		}
		if directoryKey != "" && !s.hasDirectoryKey(id, directoryKey) {
			continue
		}
		metadata, metadataErr := s.LoadMetadata(id)
		entry := Entry{Metadata: metadata, WorkspaceKey: s.workspaceKey, Linked: directoryKey != ""}
		if metadataErr != nil {
			entry.MetadataProblem = metadataErr.Error()
		}
		snap, tabs, err := s.loadListHeader(id)
		// A concurrent save may have removed the registration since the probe.
		if directoryKey != "" && (err != nil || !slices.Contains(snap.DirectoryKeys, directoryKey)) {
			continue
		}
		if err == nil {
			snap, err = s.Sanitize(snap)
		}
		if err != nil {
			// Both decoding and filtering failures belong to this entry. Never
			// expose its rejected payload or let it hide healthy sessions.
			entry.Snapshot = Snapshot{ID: id}
			info, statErr := file.Info()
			if os.IsNotExist(statErr) {
				continue
			}
			if statErr == nil {
				entry.Saved = info.ModTime()
			}
			entry.Problem = "Unreadable or incompatible snapshot"
			problem, filterErr := s.Sanitize(Snapshot{ID: id, Workspace: s.workspace, Version: SnapshotVersion, Preview: "Unreadable or incompatible snapshot: " + err.Error()})
			if filterErr == nil && strings.TrimSpace(problem.Preview) != "" {
				entry.Problem = problem.Preview
			}
			entries = append(entries, entry)
			continue
		}
		entry.Snapshot = snap
		if tabs > 0 {
			// Preserve the tab count the picker ("N agents") and the remote
			// catalog (agent_count) display. These placeholders carry no
			// checkpoint state: they are attached after filtering, so the
			// filter never sees them and they cannot leak payload.
			entry.Snapshot.Agents = make([]SavedAgent, tabs)
		}
		entries = append(entries, entry)
	}
	sortEntries(entries)
	return entries, nil
}

func sortEntries(entries []Entry) {
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Pinned != entries[j].Pinned {
			return entries[i].Pinned
		}
		return ResumeTime(entries[i].Snapshot).After(ResumeTime(entries[j].Snapshot))
	})
}

// hasDirectoryKey only probes the first JSON field. Old and single-directory
// sessions begin with Version and have no cross-workspace registrations.
func (s *Store) hasDirectoryKey(id, key string) bool {
	f, err := os.Open(filepath.Join(s.dir, id+".json"))
	if err != nil {
		return false
	}
	defer f.Close()
	d := json.NewDecoder(f)
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	if field, err := d.Token(); err != nil || field != "DirectoryKeys" {
		return false
	}
	var keys []string
	return d.Decode(&keys) == nil && slices.Contains(keys, key)
}
