// Package skills discovers and loads workspace-local agent instructions.
package skills

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	fileName            = "SKILL.md"
	maxFileSize         = 64 * 1024
	maxDescriptionBytes = 8 * 1024
	// maxSummaryBytes bounds the one-line catalog summary. It stays large
	// enough to keep a description's trigger clause ("Use automatically
	// when ...") visible to the model; the previous 160-byte cap cut such
	// clauses off mid-sentence.
	maxSummaryBytes = 1024
)

// Skill is a discovered instruction bundle. Name and Description are safe to
// show in the system prompt; the document itself is only returned on demand.
// SizeBytes is the on-disk SKILL.md size for context estimates. Local is true
// when the skill exists only in workspace-local roots (.agents/skills,
// .qcode/skills, or relative custom paths) and not in any global root.
type Skill struct {
	Name        string
	Description string
	SizeBytes   int
	Local       bool
	path        string
	root        string
}

// Catalog is the immutable set of skills available for one qcode run.
type Catalog struct {
	root      string
	locations []string
	skills    []Skill
}

// Selection makes only user-enabled skills available to the tool.
// Enabled covers both lazy and always-loaded skills; Always is the subset
// whose full text is eagerly injected into the system prompt.
type Selection struct {
	catalog     *Catalog
	root        string
	customPaths []string
	mu          sync.RWMutex
	enabled     map[string]bool
	always      map[string]bool
}

func NewSelection(catalog *Catalog) *Selection {
	return &Selection{catalog: catalog, enabled: map[string]bool{}, always: map[string]bool{}}
}

// NewLazySelection defers skill discovery until a selected skill is loaded.
// This keeps application startup independent of the number and size of skill
// files.
func NewLazySelection(root string, customPaths ...string) *Selection {
	return &Selection{root: root, customPaths: append([]string(nil), customPaths...), enabled: map[string]bool{}, always: map[string]bool{}}
}

func (s *Selection) Selected() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var names []string
	for name, enabled := range s.enabled {
		if enabled {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// Always returns the sorted subset of selected skills marked always-load.
func (s *Selection) Always() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var names []string
	for name := range s.always {
		if s.enabled[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// IsAlways reports whether a selected skill is marked always-load.
func (s *Selection) IsAlways(name string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.enabled[name] && s.always[name]
}

// SetAlways replaces the always-load subset. Names are also enabled, so an
// always skill remains loadable via the skill tool (which then dedups).
func (s *Selection) SetAlways(names []string) {
	s.mu.RLock()
	catalog := s.catalog
	s.mu.RUnlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	next := map[string]bool{}
	for _, name := range names {
		if catalog == nil {
			next[name] = true
			continue
		}
		for _, skill := range catalog.skills {
			if name == skill.Name {
				next[name] = true
				break
			}
		}
	}
	s.always = next
	for name := range next {
		s.enabled[name] = true
	}
}

// SetSelection replaces both the enabled set and the always-load subset.
func (s *Selection) SetSelection(names, alwaysNames []string) {
	s.Set(names)
	s.SetAlways(alwaysNames)
	// Set cleared always above; re-enable any always name dropped by Set
	// when the catalog was available at Set time.
	s.mu.Lock()
	for name := range s.always {
		s.enabled[name] = true
	}
	s.mu.Unlock()
}

func (s *Selection) Set(names []string) {
	s.mu.RLock()
	catalog := s.catalog
	s.mu.RUnlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.enabled = map[string]bool{}
	for _, name := range names {
		if catalog == nil {
			s.enabled[name] = true
			continue
		}
		for _, skill := range catalog.skills {
			if name == skill.Name {
				s.enabled[name] = true
				break
			}
		}
	}
	// Prune always flags for deselected skills; keep the rest.
	for name := range s.always {
		if !s.enabled[name] {
			delete(s.always, name)
		}
	}
	if s.always == nil {
		s.always = map[string]bool{}
	}
}

func (s *Selection) Load(name string) (string, error) {
	s.mu.RLock()
	enabled := s.enabled[name]
	catalog := s.catalog
	root := s.root
	customPaths := append([]string(nil), s.customPaths...)
	s.mu.RUnlock()
	if !enabled {
		return "", fmt.Errorf("skill %q is not enabled for this session", name)
	}
	if catalog != nil {
		return catalog.Load(name)
	}
	if root == "" {
		return "", fmt.Errorf("no skills are available")
	}
	return loadByName(root, customPaths, name)
}

type skillSource struct {
	base  string
	label string
	local bool
}

func isWorkspaceLocalPath(configured string) bool {
	base := strings.TrimSpace(configured)
	if base == "~" || strings.HasPrefix(base, "~/") || strings.HasPrefix(base, "~"+string(filepath.Separator)) {
		return false
	}
	return !filepath.IsAbs(base)
}

func sourceRoots(root string, customPaths ...string) (string, []skillSource, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", nil, fmt.Errorf("resolve workspace: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	// Lower-precedence sources come first so a workspace or configured path
	// can override a skill installed for the current user.
	var sources []skillSource
	if home, homeErr := os.UserHomeDir(); homeErr == nil && home != "" {
		sources = append(sources, skillSource{base: filepath.Join(home, ".qcode", "skills"), label: "~/.qcode/skills", local: false})
	}
	sources = append(sources,
		skillSource{base: filepath.Join(abs, ".agents", "skills"), label: ".agents/skills", local: true},
		skillSource{base: filepath.Join(abs, ".qcode", "skills"), label: ".qcode/skills", local: true},
	)
	for _, configured := range customPaths {
		configured = strings.TrimSpace(configured)
		if configured == "" {
			continue
		}
		sources = append(sources, skillSource{base: resolvePath(abs, configured), label: configured, local: isWorkspaceLocalPath(configured)})
	}
	return abs, sources, nil
}

// loadByName resolves a single skill across roots in reverse precedence order
// without scanning unrelated skill directories or reading other SKILL.md files.
func loadByName(root string, customPaths []string, name string) (string, error) {
	if !validName(name) {
		return "", fmt.Errorf("unknown skill %q", name)
	}
	_, sources, err := sourceRoots(root, customPaths...)
	if err != nil {
		return "", err
	}
	for i := len(sources) - 1; i >= 0; i-- {
		base := sources[i].base
		if resolved, evalErr := filepath.EvalSymlinks(base); evalErr == nil {
			base = resolved
		}
		dirInfo, dirErr := os.Stat(base)
		if dirErr != nil {
			if os.IsNotExist(dirErr) {
				continue
			}
			return "", fmt.Errorf("read skills directory %s: %w", sources[i].label, dirErr)
		}
		if !dirInfo.IsDir() {
			continue
		}
		// Match Discover's DirEntry.IsDir check: a symlink to another
		// skill directory must not shadow the selected definition.
		dir := filepath.Join(base, name)
		entry, err := os.Lstat(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return "", fmt.Errorf("inspect skill directory %q: %w", name, err)
		}
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, fileName)
		info, statErr := os.Stat(path)
		if statErr != nil {
			if os.IsNotExist(statErr) {
				continue
			}
			return "", fmt.Errorf("inspect skill %q: %w", name, statErr)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		resolved, evalErr := filepath.EvalSymlinks(path)
		if evalErr != nil || !within(base, resolved) {
			continue
		}
		data, readErr := readSkill(resolved)
		if readErr != nil {
			return "", fmt.Errorf("read skill %q: %w", name, readErr)
		}
		return formatSkillContext(name, resolved, data), nil
	}
	return "", fmt.Errorf("unknown skill %q", name)
}

func formatSkillContext(name, path string, data []byte) string {
	return fmt.Sprintf("Skill context:\nName: %s\nSKILL.md path: %s\nBase directory: %s\n\n%s", name, path, filepath.Dir(path), data)
}

// Locations returns the built-in and configured skill directories without
// reading any directories or skill files. Missing locations are included so
// callers can show users every path qcode will check on demand.
func Locations(_ string, customPaths ...string) []string {
	locations := []string{"~/.qcode/skills", ".agents/skills", ".qcode/skills"}
	for _, configured := range customPaths {
		if configured = strings.TrimSpace(configured); configured != "" {
			locations = append(locations, configured)
		}
	}
	return locations
}

// Create writes one reviewed skill document to a built-in qcode skill root.
// It never overwrites an existing SKILL.md.
func Create(root, location, name, content string) (string, error) {
	if !validName(name) {
		return "", fmt.Errorf("skill name must contain 1-64 lowercase letters, digits, hyphens, or underscores")
	}
	if content == "" {
		return "", fmt.Errorf("skill content must not be empty")
	}
	if !utf8.ValidString(content) {
		return "", fmt.Errorf("skill content must be valid UTF-8")
	}
	if len(content) > maxFileSize {
		return "", fmt.Errorf("skill content exceeds qcode's 64 KiB limit")
	}

	workspace, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve workspace: %w", err)
	}
	var skillRoot string
	switch location {
	case "~/.qcode/skills":
		home, homeErr := os.UserHomeDir()
		if homeErr != nil {
			return "", fmt.Errorf("resolve home skill directory: %w", homeErr)
		}
		if home == "" {
			return "", fmt.Errorf("resolve home skill directory: home directory is empty")
		}
		skillRoot = filepath.Join(home, ".qcode", "skills")
	case ".agents/skills":
		skillRoot = filepath.Join(workspace, ".agents", "skills")
	case ".qcode/skills":
		skillRoot = filepath.Join(workspace, ".qcode", "skills")
	default:
		return "", fmt.Errorf("unsupported skill location %q", location)
	}

	if err := os.MkdirAll(skillRoot, 0o755); err != nil {
		return "", fmt.Errorf("create skill root: %w", err)
	}
	directory := filepath.Join(skillRoot, name)
	if info, statErr := os.Lstat(directory); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("skill directory %s is not a regular directory", directory)
		}
	} else if !os.IsNotExist(statErr) {
		return "", fmt.Errorf("inspect skill directory: %w", statErr)
	} else if mkdirErr := os.Mkdir(directory, 0o755); mkdirErr != nil {
		return "", fmt.Errorf("create skill directory: %w", mkdirErr)
	}

	path := filepath.Join(directory, fileName)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if os.IsExist(err) {
			return "", fmt.Errorf("skill %q already exists at %s; choose another name or location", name, path)
		}
		return "", fmt.Errorf("create skill document: %w", err)
	}
	if _, err = io.WriteString(file, content); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return "", fmt.Errorf("write skill document: %w", err)
	}
	if err = file.Close(); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("close skill document: %w", err)
	}
	return path, nil
}

// Discover finds skills in the built-in locations and any custom paths. A
// skill is a directory containing SKILL.md. Later locations take precedence
// when multiple locations define the same name.
func Discover(root string, customPaths ...string) (*Catalog, error) {
	abs, sources, err := sourceRoots(root, customPaths...)
	if err != nil {
		return nil, err
	}
	byName := make(map[string]Skill)
	hasGlobal := make(map[string]bool)
	locations := Locations(abs, customPaths...)
	for _, source := range sources {
		base := source.base
		if resolved, err := filepath.EvalSymlinks(base); err == nil {
			base = resolved
		}
		entries, err := os.ReadDir(base)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("read skills directory %s: %w", source.label, err)
		}
		for _, entry := range entries {
			if !entry.IsDir() || !validName(entry.Name()) {
				continue
			}
			path := filepath.Join(base, entry.Name(), fileName)
			info, err := os.Stat(path)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return nil, fmt.Errorf("inspect skill %q: %w", entry.Name(), err)
			}
			if !info.Mode().IsRegular() {
				continue
			}
			// Never let an instruction file escape the selected workspace through
			// a symlink; skills become model-visible context.
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil || !within(base, resolved) {
				continue
			}
			description, err := description(path)
			if err != nil {
				return nil, fmt.Errorf("read skill %q: %w", entry.Name(), err)
			}
			if !source.local {
				hasGlobal[entry.Name()] = true
			}
			byName[entry.Name()] = Skill{Name: entry.Name(), Description: description, SizeBytes: int(min(int64(maxFileSize+1), info.Size())), path: resolved, root: base}
		}
	}
	items := make([]Skill, 0, len(byName))
	for _, skill := range byName {
		skill.Local = !hasGlobal[skill.Name]
		items = append(items, skill)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	return &Catalog{root: abs, locations: locations, skills: items}, nil
}

func validName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func resolvePath(workspace, configured string) string {
	base := strings.TrimSpace(configured)
	if base == "~" || strings.HasPrefix(base, "~/") || strings.HasPrefix(base, "~"+string(filepath.Separator)) {
		if home, err := os.UserHomeDir(); err == nil {
			if base == "~" {
				base = home
			} else {
				base = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(base, "~/"), "~"+string(filepath.Separator)))
			}
		}
	}
	if !filepath.IsAbs(base) {
		base = filepath.Join(workspace, base)
	}
	base = filepath.Clean(base)
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		return resolved
	}
	return base
}

// Skills returns a defensive copy suitable for rendering in a prompt.
func (c *Catalog) Skills() []Skill {
	if c == nil {
		return nil
	}
	return append([]Skill(nil), c.skills...)
}

// SkillsInPaths returns discovered skills whose winning definition comes from
// one of the configured directories. The result follows catalog name order.
func (c *Catalog) SkillsInPaths(paths ...string) []Skill {
	if c == nil || len(paths) == 0 {
		return nil
	}
	roots := make(map[string]bool, len(paths))
	for _, path := range paths {
		if strings.TrimSpace(path) != "" {
			roots[resolvePath(c.root, path)] = true
		}
	}
	var selected []Skill
	for _, skill := range c.skills {
		if roots[skill.root] {
			selected = append(selected, skill)
		}
	}
	return selected
}

// Locations returns the configured and built-in skill directories in the
// order in which they are searched. Missing directories are retained so the
// UI can explain every location that qcode checks.
func (c *Catalog) Locations() []string {
	if c == nil {
		return nil
	}
	return append([]string(nil), c.locations...)
}

// Path returns the discovered SKILL.md path for display to the user.
func (s Skill) Path() string { return s.path }

// Load returns the skill's name, resolved document path, and base directory,
// followed by the complete, unchanged document. Names not in the startup
// catalog are deliberately unavailable until qcode is restarted.
func (c *Catalog) Load(name string) (string, error) {
	if c == nil {
		return "", fmt.Errorf("no skills are available")
	}
	for _, skill := range c.skills {
		if skill.Name != name {
			continue
		}
		path, err := filepath.EvalSymlinks(skill.path)
		if err != nil {
			return "", err
		}
		if !within(skill.root, path) {
			return "", fmt.Errorf("skill %q is outside its skill directory", name)
		}
		data, err := readSkill(path)
		if err != nil {
			return "", fmt.Errorf("read skill %q: %w", name, err)
		}
		return formatSkillContext(skill.Name, path, data), nil
	}
	return "", fmt.Errorf("unknown skill %q", name)
}

func description(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxDescriptionBytes))
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(string(data))
	if strings.HasPrefix(text, "---\n") {
		if end := strings.Index(text[4:], "\n---"); end >= 0 {
			for _, line := range strings.Split(text[4:4+end], "\n") {
				key, value, ok := strings.Cut(line, ":")
				if ok && strings.TrimSpace(key) == "description" && strings.TrimSpace(value) != "" {
					return oneLine(strings.Trim(strings.TrimSpace(value), "\"'")), nil
				}
			}
			text = strings.TrimSpace(text[4+end+4:])
		}
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "#"))
		if line != "" {
			return oneLine(line), nil
		}
	}
	return "Workspace instructions", nil
}

func readSkill(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file")
	}
	if info.Size() > maxFileSize {
		return nil, fmt.Errorf("exceeds the %d KiB limit", maxFileSize/1024)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFileSize {
		return nil, fmt.Errorf("exceeds the %d KiB limit", maxFileSize/1024)
	}
	return data, nil
}

func oneLine(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	if len(value) <= maxSummaryBytes {
		return value
	}
	cut := value[:maxSummaryBytes-3]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	if idx := strings.LastIndex(cut, " "); idx > 0 {
		cut = cut[:idx]
	}
	return strings.TrimSpace(cut) + "..."
}
