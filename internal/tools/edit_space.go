package tools

import "strings"

// Match complete lines only. Keep the byte boundaries of the original file,
// including its final terminator only when the caller supplied one.
func spaceMatches(data []byte, old string, indent bool) ([]editMatch, editTolerance) {
	tol := editTolerateTrailing
	if indent {
		tol = editTolerateIndent
	}
	if stripped, ok := stripReadGutter(old); ok {
		old = stripped
		tol |= editTolerateGutter
	}
	if strings.TrimSpace(old) == "" {
		return nil, 0
	}
	lines := splitLinesKeepEOL(string(data))
	want := splitLinesKeepEOL(old)
	key := func(s string) string {
		body, _ := splitLineEOL(s)
		if indent {
			body = strings.TrimLeft(body, " \t")
		}
		return strings.TrimRight(body, " \t")
	}
	for i, s := range want {
		want[i] = key(s)
	}
	var spans []editMatch
	start := 0
	budget := len(data)*8 + len(old)
	for i, line := range lines {
		if i+len(want) > len(lines) {
			break
		}
		end := start
		for j, w := range want {
			raw := lines[i+j]
			budget -= 1 + len(raw)
			if budget < 0 {
				return nil, 0
			} // Never assume uniqueness after a partial scan.
			if key(raw) != w {
				break
			}
			end += len(raw)
			if j+1 == len(want) {
				_, eol := splitLineEOL(raw)
				if !strings.HasSuffix(old, "\n") {
					end -= len(eol)
				} else if eol == "" {
					break
				}
				spans = append(spans, editMatch{start, end})
			}
		}
		start += len(line)
	}
	return spans, tol
}
