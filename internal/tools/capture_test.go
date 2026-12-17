package tools

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCaptureChunks(t *testing.T) {
	size := 1024
	for _, mode := range []string{"head", "tail", "head_tail"} {
		for _, input := range []string{"", "abc", strings.Repeat("a", size), strings.Repeat("a", size+1), "START" + strings.Repeat("四", 4000) + "END"} {
			var want string
			for _, step := range []int{1, 57, len(input) + 1} {
				b, err := newCapture(mode, &size)
				if err != nil {
					t.Fatal(err)
				}
				for i := 0; i < len(input); i += step {
					b.Write([]byte(input[i:min(len(input), i+step)]))
				}
				s := b.String()
				if step == 1 {
					want = s
				}
				if len(b.buf) != size || s != want || len(s) > size || !utf8.ValidString(s) {
					t.Fatal(mode, step, len(s))
				}
				if len(input) <= size {
					if s != input {
						t.Fatal(mode, s)
					}
					continue
				}
				before, rest, ok := strings.Cut(s, "\n[truncated: ")
				count, after, end := strings.Cut(rest, " bytes omitted]\n")
				if !ok || !end || !strings.HasPrefix(input, before) || !strings.HasSuffix(input, after) || count != fmt.Sprint(len(input)-len(before)-len(after)) {
					t.Fatal(mode, s)
				}
			}
		}
	}
}

func TestShellCaptureFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	r := fixture(t).r
	for _, opts := range []map[string]any{{"output_mode": "unknown"}, {"max_output_bytes": 0}, {"max_output_bytes": 65537}} {
		opts["command"] = "echo ran"
		if s, err := call(t, r, "shell", opts); err == nil || s != "" {
			t.Fatal(s, err)
		}
	}
	s, err := call(t, r, "shell", map[string]any{"command": "echo START; printf '%09000d' 1; echo FAIL_END >&2; exit 7", "output_mode": "head_tail", "max_output_bytes": 8192})
	if err == nil || !strings.Contains(err.Error(), "exit status 7") || len(s) > 8192 || !strings.HasPrefix(s, "START") || !strings.Contains(s, "FAIL_END") {
		t.Fatal(s, err)
	}
}
