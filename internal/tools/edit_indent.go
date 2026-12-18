package tools

import "strings"

func indentation(s string) string {
	return s[:len(s)-len(strings.TrimLeft(s, " \t"))]
}

// The minimum common margin may shift. Within the block, every indentation
// difference must follow one consistent mapping between whitespace units.
func margin(lines []string) string {
	var base string
	found := false
	for _, line := range lines {
		if strings.Trim(line, " \t\r\n") == "" {
			continue
		}
		indent := indentation(line)
		if !found || len(indent) < len(base) {
			base = indent
			found = true
		}
	}
	return base
}

type indentError struct {
	inNewText bool
	line      int
}

func adjustIndent(old, actual, replacement string) (string, *indentError) {
	src, dst := splitLinesKeepEOL(old), splitLinesKeepEOL(actual)
	if len(src) != len(dst) {
		return "", &indentError{line: -1}
	}
	from, to := margin(src), margin(dst)
	var unit, target string
	for i, s := range src {
		if strings.Trim(s, " \t\r\n") == "" {
			continue
		}
		a, ok := strings.CutPrefix(indentation(s), from)
		b, valid := strings.CutPrefix(indentation(dst[i]), to)
		if !ok || !valid || (a == "") != (b == "") {
			return "", &indentError{line: i}
		}
		if a != "" && (unit == "" || len(a) < len(unit)) {
			unit, target = a, b
		}
	}
	// A single observed level still provides a tab/space conversion for
	// newly inserted nested lines.
	if unit == "" && from != "" && to != "" && from[0] != to[0] {
		unit, target = from, to
	}
	convert := func(s string) (string, bool) {
		if unit == target {
			return s, true
		}
		if len(s)/len(unit) > 4096/len(target) {
			return "", false
		}
		if len(s)%len(unit) != 0 || strings.Repeat(unit, len(s)/len(unit)) != s {
			return "", false
		}
		return strings.Repeat(target, len(s)/len(unit)), true
	}
	for i, s := range src {
		if strings.Trim(s, " \t\r\n") == "" {
			continue
		}
		mapped, ok := convert(strings.TrimPrefix(indentation(s), from))
		if !ok || to+mapped != indentation(dst[i]) {
			return "", &indentError{line: i}
		}
	}
	lines := splitLinesKeepEOL(replacement)
	if len(to) > 4096 || (len(to) > 0 && len(lines) > (16<<20)/len(to)) {
		return "", &indentError{inNewText: true, line: -1}
	}
	for i, s := range lines {
		if strings.Trim(s, " \t\r\n") == "" {
			continue
		}
		prefix := indentation(s)
		if suffix, ok := strings.CutPrefix(prefix, from); ok {
			mapped, valid := convert(suffix)
			if !valid {
				return "", &indentError{inNewText: true, line: i}
			}
			lines[i] = to + mapped + s[len(prefix):]
		} else if !strings.HasPrefix(prefix, to) {
			// An unindented replacement inherits the matched margin.
			if prefix != "" {
				return "", &indentError{inNewText: true, line: i}
			}
			lines[i] = to + s
		}
	}
	return strings.Join(lines, ""), nil
}
