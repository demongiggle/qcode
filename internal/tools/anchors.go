package tools

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"strconv"
	"strings"
)

// Hash the prefix through the selected line, including raw terminators.
// This also detects changes between the endpoints of an anchored range.
func anchorHash(path string) hash.Hash {
	h := sha256.New()
	h.Write([]byte(path + "\x00"))
	return h
}
func lineRef(h hash.Hash, n int) string {
	return fmt.Sprintf("%d#%x", n, h.Sum(nil)[:10])
}
func rawLine(data []byte, eof bool) (int, []byte, error) {
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		return i + 1, data[:i+1], nil
	}
	if eof && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func bindAnchors(data []byte, path string, rules []editRule) error {
	type endpoint struct {
		ref   string
		rule  int
		first bool
	}
	pending := map[int][]endpoint{}
	for i, r := range rules {
		if r.NewText == nil {
			return fmt.Errorf("rule %d requires new_text", i+1)
		}
		parts := strings.Split(r.OldText, "..")
		if len(parts) > 2 {
			return errors.New("expected one line reference or start..end")
		}
		prev := 0
		for j, ref := range parts {
			num, digest, ok := strings.Cut(ref, "#")
			n, err := strconv.Atoi(num)
			if !ok || err != nil || n <= prev || len(digest) != 20 {
				return fmt.Errorf("invalid or unordered line references in rule %d", i+1)
			}
			pending[n] = append(pending[n], endpoint{ref, i, j == 0})
			prev = n
		}
		rules[i].span = &editMatch{}
	}
	h := anchorHash(path)
	for n, start := 1, 0; start < len(data) && len(pending) > 0; n++ {
		size, line, _ := rawLine(data[start:], true)
		h.Write(line)
		for _, p := range pending[n] {
			if p.ref != lineRef(h, n) {
				return fmt.Errorf("stale line reference at line %d; read again with anchors=true", n)
			}
			span := rules[p.rule].span
			if p.first {
				span.start = start
			}
			span.end = start + size
		}
		delete(pending, n)
		start += size
	}
	if len(pending) > 0 {
		return errors.New("line reference beyond EOF; read again with anchors=true")
	}
	return nil
}

func anchoredText(base string, original []byte) []byte {
	if base == "" {
		return nil
	}
	if bytes.HasSuffix(original, []byte("\n")) && !strings.HasSuffix(base, "\n") {
		base += "\n"
	}
	return withLineEnding(base, lineEndingAt(original, 0))
}
