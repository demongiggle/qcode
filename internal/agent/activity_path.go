package agent

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	maxCompactPathRunes = 32
	maxRootsLabelRunes  = 40
	maxRootLabelRunes   = 20
)

type activityScope struct {
	cwd  string
	dirs []string
}

func (a *Agent) activityScope() activityScope {
	cwd, dirs := a.WorkingDirectories()
	if registered := a.RegisteredDirectories(); len(registered) > 0 {
		dirs = registered
	}
	return activityScope{cwd: cwd, dirs: dirs}
}

// formatSearchLocation returns a short, human-readable location for search
// (and multi-directory list) activity labels without leaking long paths.
// When rawPath is empty and multiple working directories are registered, all
// registered roots are summarized with the shortest unique names.
func formatSearchLocation(rawPath string, scope activityScope) string {
	rawPath = strings.TrimSpace(rawPath)
	known := knownActivityDirs(scope)
	labels := shortDirLabels(known)

	inspectionDirs := scope.dirs
	if len(inspectionDirs) < 2 {
		if scope.cwd != "" {
			inspectionDirs = []string{scope.cwd}
		}
	}

	if rawPath == "" {
		if len(inspectionDirs) == 0 {
			return "workspace"
		}
		return formatRootsLabel(inspectionDirs, labels)
	}

	clean := filepath.Clean(rawPath)
	if clean == "." {
		if scope.cwd != "" {
			if label := labels[filepath.Clean(scope.cwd)]; label != "" {
				return compactPathText(label, maxCompactPathRunes)
			}
		}
		return "."
	}

	resolved := clean
	checkRoots := filepath.IsAbs(rawPath)
	if !checkRoots && scope.cwd != "" && (clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator))) {
		resolved = filepath.Clean(filepath.Join(scope.cwd, clean))
		checkRoots = true
	}

	if checkRoots {
		if root, rel := matchLongestRoot(resolved, known); root != "" {
			label := compactPathText(labels[root], maxRootLabelRunes)
			if rel == "." || rel == "" {
				return label
			}
			rel = filepath.ToSlash(rel)
			return joinCompactRootRel(label, rel)
		}
		if filepath.IsAbs(rawPath) {
			return compactAbsPath(filepath.ToSlash(clean), maxCompactPathRunes)
		}
	}

	rel := filepath.ToSlash(clean)
	if len(scope.dirs) >= 2 && scope.cwd != "" && !strings.HasPrefix(rel, "..") {
		if label := labels[filepath.Clean(scope.cwd)]; label != "" {
			return joinCompactRootRel(compactPathText(label, maxRootLabelRunes), rel)
		}
	}
	return compactRelPath(rel, maxCompactPathRunes)
}

func knownActivityDirs(scope activityScope) []string {
	var out []string
	for _, dir := range scope.dirs {
		if dir == "" {
			continue
		}
		clean := filepath.Clean(dir)
		if !slices.Contains(out, clean) {
			out = append(out, clean)
		}
	}
	if scope.cwd != "" {
		clean := filepath.Clean(scope.cwd)
		if !slices.Contains(out, clean) {
			out = append(out, clean)
		}
	}
	return out
}

// shortDirLabels returns the shortest unique slash-separated suffix for each
// directory (e.g., "qcode" when unique, "app-a/src" vs "app-b/src" on collision).
func shortDirLabels(dirs []string) map[string]string {
	labels := make(map[string]string, len(dirs))
	if len(dirs) == 0 {
		return labels
	}
	type item struct {
		path  string
		parts []string
		depth int
	}
	items := make([]item, 0, len(dirs))
	for _, dir := range dirs {
		clean := filepath.Clean(dir)
		slash := filepath.ToSlash(clean)
		parts := splitPathSegments(slash)
		if len(parts) == 0 {
			labels[clean] = slash
			continue
		}
		items = append(items, item{path: clean, parts: parts, depth: 1})
	}
	labelFor := func(it item) string {
		if it.depth >= len(it.parts) {
			return strings.Join(it.parts, "/")
		}
		return strings.Join(it.parts[len(it.parts)-it.depth:], "/")
	}
	for {
		counts := make(map[string][]int, len(items))
		for i, it := range items {
			key := labelFor(it)
			counts[key] = append(counts[key], i)
		}
		expanded := false
		for _, idxs := range counts {
			if len(idxs) < 2 {
				continue
			}
			for _, i := range idxs {
				if items[i].depth < len(items[i].parts) {
					items[i].depth++
					expanded = true
				}
			}
		}
		if !expanded {
			break
		}
	}
	for _, it := range items {
		labels[it.path] = labelFor(it)
	}
	return labels
}

func splitPathSegments(slash string) []string {
	raw := strings.Split(slash, "/")
	out := make([]string, 0, len(raw))
	for _, part := range raw {
		if part != "" && part != "." {
			out = append(out, part)
		}
	}
	return out
}

func formatRootsLabel(roots []string, labels map[string]string) string {
	names := make([]string, 0, len(roots))
	for _, root := range roots {
		clean := filepath.Clean(root)
		label := labels[clean]
		if label == "" {
			label = filepath.Base(clean)
		}
		if label != "" && !slices.Contains(names, label) {
			names = append(names, label)
		}
	}
	if len(names) == 0 {
		return "workspace"
	}
	if len(names) == 1 {
		return compactPathText(names[0], maxCompactPathRunes)
	}
	// Try fitting up to 3 short names within maxRootsLabelRunes.
	limit := min(len(names), 3)
	for n := limit; n >= 2; n-- {
		shown := strings.Join(names[:n], ", ")
		remaining := len(names) - n
		candidate := shown
		if remaining > 0 {
			candidate = fmt.Sprintf("%s (+%d)", shown, remaining)
		}
		if utf8.RuneCountInString(candidate) <= maxRootsLabelRunes {
			return candidate
		}
	}
	return fmt.Sprintf("%s (+%d)", compactPathText(names[0], 24), len(names)-1)
}

func matchLongestRoot(target string, roots []string) (bestRoot, bestRel string) {
	for _, root := range roots {
		rel, err := filepath.Rel(root, target)
		if err != nil {
			continue
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if len(root) > len(bestRoot) {
			bestRoot = root
			bestRel = rel
		}
	}
	return bestRoot, bestRel
}

func joinCompactRootRel(rootLabel, rel string) string {
	full := rootLabel + "/" + rel
	if utf8.RuneCountInString(full) <= maxRootsLabelRunes && len(splitPathSegments(rel)) <= 3 {
		return full
	}
	budget := max(12, maxRootsLabelRunes-utf8.RuneCountInString(rootLabel)-1)
	return rootLabel + "/" + compactRelPath(rel, budget)
}

func compactRelPath(rel string, maxRunes int) string {
	parts := splitPathSegments(rel)
	if len(parts) == 0 {
		return rel
	}
	if len(parts) <= 3 && utf8.RuneCountInString(rel) <= maxRunes {
		return rel
	}
	if len(parts) >= 2 {
		tail := "…/" + parts[len(parts)-2] + "/" + parts[len(parts)-1]
		if utf8.RuneCountInString(tail) <= maxRunes {
			return tail
		}
	}
	last := "…/" + parts[len(parts)-1]
	if utf8.RuneCountInString(last) <= maxRunes {
		return last
	}
	return compactPathText(last, maxRunes)
}

func compactAbsPath(abs string, maxRunes int) string {
	parts := splitPathSegments(abs)
	if len(parts) == 0 {
		return abs
	}
	if utf8.RuneCountInString(abs) <= maxRunes && len(parts) <= 3 {
		return abs
	}
	if len(parts) >= 2 {
		tail := "…/" + parts[len(parts)-2] + "/" + parts[len(parts)-1]
		if utf8.RuneCountInString(tail) <= maxRunes {
			return tail
		}
	}
	last := "…/" + parts[len(parts)-1]
	return compactPathText(last, maxRunes)
}

func compactPathText(value string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(value) <= maxRunes {
		return value
	}
	runes := []rune(value)
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	// Keep tail intact when trimming paths so the leaf directory stays readable.
	return "…" + string(runes[len(runes)-(maxRunes-1):])
}
