package tools

import (
	"bytes"
	"fmt"
	"strings"
)

func missingOldTextError(data []byte, old string) error {
	hint := nearMissHint(data, old)
	if hint == "" {
		hint = "no unique nearby block"
	}
	return fmt.Errorf("old_text must occur exactly once; found 0 occurrences; %s\nRe-read the current file and copy a unique block of raw file text.", hint)
}

func inconsistentIndentError(data []byte, m editMatch, old, replacement string, ie *indentError) error {
	startLine := 1 + bytes.Count(data[:m.start], []byte("\n"))
	if ie != nil && ie.inNewText {
		lines := splitLinesKeepEOL(replacement)
		if ie.line >= 0 && ie.line < len(lines) {
			rline, _ := splitLineEOL(lines[ie.line])
			return fmt.Errorf("incompatible indentation in new_text at replacement line %d (matched block starts at line %d)\n  new_text: %s\nMatch the indentation style of old_text or the file.", ie.line+1, startLine, excerpt(rline, ""))
		}
		return fmt.Errorf("incompatible indentation in new_text (matched block starts at line %d)\nMatch the indentation style of old_text or the file.", startLine)
	}
	src := splitLinesKeepEOL(old)
	dst := splitLinesKeepEOL(string(data[m.start:m.end]))
	if ie != nil && ie.line >= 0 && ie.line < len(src) && ie.line < len(dst) {
		w, _ := splitLineEOL(src[ie.line])
		g, _ := splitLineEOL(dst[ie.line])
		return fmt.Errorf("inconsistent indentation in old_text at line %d (matched block starts at line %d)\n  old_text: %s\n  file:     %s\nRe-read the current file and copy a unique block of raw file text.", startLine+ie.line, startLine, excerpt(w, g), excerpt(g, w))
	}
	return fmt.Errorf("inconsistent indentation in old_text (matched block starts at line %d)\nRe-read the current file and copy a unique block of raw file text.", startLine)
}

func whitespaceDiffReason(want, got string) string {
	if strings.TrimSpace(want) == "" && strings.TrimSpace(got) == "" {
		return "whitespace differs"
	}
	switch {
	case strings.TrimLeft(want, " \t") == strings.TrimLeft(got, " \t"):
		return "leading indentation differs"
	case strings.TrimRight(want, " \t") == strings.TrimRight(got, " \t"):
		return "trailing whitespace differs"
	default:
		return "surrounding whitespace differs"
	}
}

func hintLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// Rank whole windows for diagnostics only. Stop rather than reporting a
// possibly ambiguous candidate when the comparison budget is exhausted.
func nearMissHint(data []byte, old string) string {
	if stripped, ok := stripReadGutter(old); ok {
		old = stripped
	}
	want, got := hintLines(old), hintLines(string(data))
	best, score, tie := -1, 0, false
	budget := 4_000_000
	for i := range got {
		points := 0
		for j, w := range want {
			if i+j >= len(got) {
				break
			}
			g := got[i+j]
			budget -= 1 + len(w) + len(g)
			if budget < 0 {
				return ""
			}
			a, b := strings.TrimSpace(w), strings.TrimSpace(g)
			if a == "" {
				continue
			}
			switch {
			case w == g:
				points += 4
			case a == b:
				points += 3
			case strings.EqualFold(a, b):
				points += 2
			}
		}
		if points > score {
			best, score, tie = i, points, false
		} else if points == score {
			tie = true
		}
	}
	if best < 0 || tie {
		return ""
	}
	for j, w := range want {
		n := best + j
		if n >= len(got) {
			return fmt.Sprintf("closest block starts at line %d, expected line %d beyond EOF", best+1, n+1)
		}
		g := got[n]
		if g == w {
			continue
		}
		reason := "text differs"
		switch {
		case strings.TrimSpace(w) == strings.TrimSpace(g):
			reason = whitespaceDiffReason(w, g)
		case strings.EqualFold(w, g):
			reason = "letter case differs"
		}
		return fmt.Sprintf("closest block starts at line %d; line %d: %s\n  old_text: %s\n  file:     %s", best+1, n+1, reason, excerpt(w, g), excerpt(g, w))
	}
	return fmt.Sprintf("check the final newline of the block starting at line %d", best+1)
}

// Center bounded, escaped excerpts on the first differing byte.
func excerpt(s, other string) string {
	i := 0
	for i < len(s) && i < len(other) && s[i] == other[i] {
		i++
	}
	start := max(0, i-32)
	end := min(len(s), start+128)
	text := fmt.Sprintf("%q", s[start:end])
	if start > 0 {
		text = "…" + text
	}
	if end < len(s) {
		text += "…"
	}
	return text
}
