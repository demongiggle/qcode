package tools

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

// Keep a fixed prefix and use the remaining space as a circular suffix.
// Delay reserving marker space until we know output exceeded the budget.
type shellCapture struct {
	legacy    limitedBuffer
	buf       []byte
	head, pos int
	total     int64
}

func newCapture(mode string, budget *int) (*shellCapture, error) {
	b := &shellCapture{}
	if mode == "" && budget == nil {
		return b, nil
	}
	size := maxOutput
	if budget != nil {
		size = *budget
	}
	if size < 1024 || size > maxOutput {
		return nil, errors.New("max_output_bytes must be 1024-65536")
	}
	switch mode {
	case "", "head":
		b.head = size
	case "tail":
	case "head_tail":
		b.head = size / 4
	default:
		return nil, errors.New("output_mode must be head, tail or head_tail")
	}
	b.buf = make([]byte, size)
	return b, nil
}

func (b *shellCapture) Write(p []byte) (int, error) {
	if b.buf == nil {
		return b.legacy.Write(p)
	}
	n := len(p)
	if b.total < int64(b.head) {
		k := copy(b.buf[b.total:b.head], p)
		p = p[k:]
	}
	b.total += int64(n)
	ring := b.buf[b.head:]
	if len(ring) == 0 {
		return n, nil
	}
	if len(p) >= len(ring) {
		copy(ring, p[len(p)-len(ring):])
		b.pos = 0
	} else {
		k := copy(ring[b.pos:], p)
		copy(ring, p[k:])
		b.pos = (b.pos + len(p)) % len(ring)
	}
	return n, nil
}
func (b *shellCapture) String() string {
	if b.buf == nil {
		return b.legacy.String()
	}
	if b.total <= int64(len(b.buf)) {
		return string(b.buf[:b.total])
	}
	prefix := b.buf[:b.head]
	ring := b.buf[b.head:]
	suffix := append([]byte(nil), ring[b.pos:]...)
	suffix = append(suffix, ring[:b.pos]...)
	// Leave room for the byte count even for an int64-sized stream.
	const reserve = 48
	if len(suffix) > 0 {
		suffix = suffix[reserve:]
		for len(suffix) > 0 && !utf8.RuneStart(suffix[0]) {
			suffix = suffix[1:]
		}
	} else {
		prefix = prefix[:len(prefix)-reserve]
	}
	for len(prefix) > 0 {
		_, n := utf8.DecodeLastRune(prefix)
		if n != 1 || prefix[len(prefix)-1] < utf8.RuneSelf {
			break
		}
		prefix = prefix[:len(prefix)-1]
	}
	return fmt.Sprintf("%s\n[truncated: %d bytes omitted]\n%s", prefix, b.total-int64(len(prefix)+len(suffix)), suffix)
}
