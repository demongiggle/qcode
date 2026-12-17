package tools

import (
	"strconv"
)

// A window holds only the as-yet unprinted lines before a possible hit.
// Lines after a hit are emitted immediately, so overlapping windows merge.
type searchWindow struct {
	before []string
	after  int
	last   int
}

type contextPage struct {
	lines         []string
	size, hits    int
	more, trimmed bool
}

func (p *contextPage) append(s string) bool {
	if p.size+len(s)+1 > maxOutput-512 {
		return false
	}
	p.lines = append(p.lines, s)
	p.size += len(s) + 1
	return true
}

func (p *contextPage) add(w *searchWindow, a searchArgs, path string, n int, line string, hit bool) bool {
	if len(line) > 2048 {
		line = "[line text omitted: exceeds 2048 bytes]"
	}
	prefix := path + ":" + strconv.Itoa(n) + ":"
	if hit && p.hits >= a.MaxResults {
		p.more = true
		hit = false
	}
	if hit {
		match := prefix + "> " + line
		if p.size+len(match)+1 > maxOutput-512 {
			p.more = true
			return false
		}
		start := len(p.lines)
		size := p.size
		if start > 0 && (w.last == 0 || w.last < n-len(w.before)-1) {
			if !p.append("--") {
				p.trimmed = true
			}
		}
		for _, s := range w.before {
			if !p.append(s) {
				p.trimmed = true
				break
			}
		}
		if !p.append(match) {
			p.lines = p.lines[:start]
			p.size = size
			p.trimmed = true
			p.append(match)
		}
		p.hits++
		w.before = nil
		w.after = a.ContextLines
		w.last = n
		return true
	}
	context := prefix + "  " + line
	if w.after > 0 {
		if !p.append(context) {
			p.trimmed = true
		}
		w.after--
		w.last = n
	} else {
		if len(w.before) == a.ContextLines {
			w.before = w.before[1:]
		}
		w.before = append(w.before, context)
	}
	return !p.more || w.after > 0
}
