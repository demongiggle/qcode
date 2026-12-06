package lineedit

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestParseEnhancedKey(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		wantOK   bool
		wantKind EnhancedKeyKind
		wantOut  string
		wantCons int
	}{
		// Kitty CSI-u Ctrl combinations
		{name: "kitty-ctrl-c", input: "\x1b[99;5u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x03", wantCons: 7},
		{name: "kitty-ctrl-c-numlock", input: "\x1b[99;133u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x03", wantCons: 9},
		{name: "kitty-ctrl-c-capslock", input: "\x1b[99;69u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x03", wantCons: 8},
		{name: "kitty-ctrl-c-press", input: "\x1b[99;5:1u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x03", wantCons: 9},
		{name: "kitty-ctrl-c-repeat", input: "\x1b[99;5:2u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x03", wantCons: 9},
		{name: "kitty-ctrl-c-release", input: "\x1b[99;5:3u", wantOK: true, wantKind: EnhancedIgnore, wantCons: 9},
		{name: "kitty-ctrl-c-cyrillic-base", input: "\x1b[1089::99;5u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x03", wantCons: 13},
		{name: "kitty-ctrl-shift-c-ignored", input: "\x1b[99;6u", wantOK: true, wantKind: EnhancedIgnore, wantCons: 7},
		{name: "kitty-ctrl-a", input: "\x1b[97;5u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x01", wantCons: 7},
		{name: "kitty-ctrl-d", input: "\x1b[100;5u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x04", wantCons: 8},
		{name: "kitty-ctrl-e", input: "\x1b[101;5u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x05", wantCons: 8},
		{name: "kitty-ctrl-h", input: "\x1b[104;5u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x08", wantCons: 8},
		{name: "kitty-ctrl-j", input: "\x1b[106;5u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\n", wantCons: 8},
		{name: "kitty-ctrl-k", input: "\x1b[107;5u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x0b", wantCons: 8},
		{name: "kitty-ctrl-l", input: "\x1b[108;5u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x0c", wantCons: 8},
		{name: "kitty-ctrl-n", input: "\x1b[110;5u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x0e", wantCons: 8},
		{name: "kitty-ctrl-o", input: "\x1b[111;5u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x0f", wantCons: 8},
		{name: "kitty-ctrl-p", input: "\x1b[112;5u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x10", wantCons: 8},
		{name: "kitty-ctrl-u", input: "\x1b[117;5u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x15", wantCons: 8},
		{name: "kitty-ctrl-w", input: "\x1b[119;5u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x17", wantCons: 8},
		{name: "kitty-ctrl-x", input: "\x1b[120;5u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x18", wantCons: 8},
		{name: "kitty-ctrl-bracket-escape", input: "\x1b[91;5u", wantOK: true, wantKind: EnhancedEscape, wantCons: 7},

		// Kitty CSI-u Alt combinations
		{name: "kitty-alt-q", input: "\x1b[113;3u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1bq", wantCons: 8},
		{name: "kitty-alt-shift-q", input: "\x1b[113;4u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1bQ", wantCons: 8},
		{name: "kitty-alt-shift-q-subparam", input: "\x1b[113:81;4u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1bQ", wantCons: 11},
		{name: "kitty-alt-t", input: "\x1b[116;3u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1bt", wantCons: 8},
		{name: "kitty-alt-shift-t", input: "\x1b[116;4u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1bT", wantCons: 8},
		{name: "kitty-alt-comma", input: "\x1b[44;3u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1b,", wantCons: 7},
		{name: "kitty-alt-dot", input: "\x1b[46;3u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1b.", wantCons: 7},
		{name: "kitty-alt-b", input: "\x1b[98;3u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1bb", wantCons: 7},
		{name: "kitty-alt-f", input: "\x1b[102;3u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1bf", wantCons: 8},
		{name: "kitty-alt-backspace", input: "\x1b[127;3u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1b\x7f", wantCons: 8},

		// Kitty Escape / Enter / Space / Backspace / Tab / Keypad
		{name: "kitty-escape", input: "\x1b[27u", wantOK: true, wantKind: EnhancedEscape, wantCons: 5},
		{name: "kitty-escape-numlock", input: "\x1b[27;129u", wantOK: true, wantKind: EnhancedEscape, wantCons: 9},
		{name: "kitty-enter", input: "\x1b[13u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\r", wantCons: 5},
		{name: "kitty-enter-numlock", input: "\x1b[13;129u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\r", wantCons: 9},
		{name: "kitty-shift-enter", input: "\x1b[13;2u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\n", wantCons: 7},
		{name: "kitty-ctrl-enter", input: "\x1b[13;5u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\n", wantCons: 7},
		{name: "kitty-shift-enter-numlock", input: "\x1b[13;130u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\n", wantCons: 9},
		{name: "kitty-shift-space", input: "\x1b[32;2u", wantOK: true, wantKind: EnhancedBytes, wantOut: " ", wantCons: 7},
		{name: "kitty-shift-backspace", input: "\x1b[127;2u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x7f", wantCons: 8},
		{name: "kitty-ctrl-backspace", input: "\x1b[127;5u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x17", wantCons: 8},
		{name: "kitty-shift-tab", input: "\x1b[9;2u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1b[Z", wantCons: 6},
		{name: "kitty-kp-enter", input: "\x1b[57414u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\r", wantCons: 8},
		{name: "kitty-shift-kp-enter", input: "\x1b[57414;2u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\n", wantCons: 10},
		{name: "kitty-kp-5", input: "\x1b[57404u", wantOK: true, wantKind: EnhancedBytes, wantOut: "5", wantCons: 8},
		{name: "kitty-kp-up", input: "\x1b[57419u", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1b[A", wantCons: 8},
		{name: "kitty-modifier-only-ignored", input: "\x1b[57441u", wantOK: true, wantKind: EnhancedIgnore, wantCons: 8},

		// xterm modifyOtherKeys (CSI 27 ; mod ; codepoint ~)
		{name: "xterm-ctrl-c", input: "\x1b[27;5;99~", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x03", wantCons: 10},
		{name: "xterm-ctrl-C-capslock", input: "\x1b[27;5;67~", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x03", wantCons: 10},
		{name: "xterm-ctrl-o", input: "\x1b[27;5;111~", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x0f", wantCons: 11},
		{name: "xterm-ctrl-u", input: "\x1b[27;5;117~", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x15", wantCons: 11},
		{name: "xterm-ctrl-j", input: "\x1b[27;5;106~", wantOK: true, wantKind: EnhancedBytes, wantOut: "\n", wantCons: 11},
		{name: "xterm-alt-q", input: "\x1b[27;3;113~", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1bq", wantCons: 11},
		{name: "xterm-alt-shift-t", input: "\x1b[27;4;84~", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1bT", wantCons: 10},
		{name: "xterm-alt-comma", input: "\x1b[27;3;44~", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1b,", wantCons: 10},
		{name: "xterm-alt-dot", input: "\x1b[27;3;46~", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1b.", wantCons: 10},
		{name: "xterm-alt-backspace", input: "\x1b[27;3;127~", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1b\x7f", wantCons: 11},
		{name: "xterm-shift-enter", input: "\x1b[27;2;13~", wantOK: true, wantKind: EnhancedBytes, wantOut: "\n", wantCons: 10},
		{name: "xterm-ctrl-enter", input: "\x1b[27;5;13~", wantOK: true, wantKind: EnhancedBytes, wantOut: "\n", wantCons: 10},
		{name: "xterm-plain-enter", input: "\x1b[27;1;13~", wantOK: true, wantKind: EnhancedBytes, wantOut: "\r", wantCons: 10},
		{name: "xterm-plain-escape", input: "\x1b[27;1;27~", wantOK: true, wantKind: EnhancedEscape, wantCons: 10},
		{name: "xterm-shift-space", input: "\x1b[27;2;32~", wantOK: true, wantKind: EnhancedBytes, wantOut: " ", wantCons: 10},
		{name: "xterm-shift-backspace", input: "\x1b[27;2;127~", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x7f", wantCons: 11},

		// Functional keys with Kitty lock bits or event types
		{name: "arrow-up-numlock", input: "\x1b[1;129A", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1b[A", wantCons: 8},
		{name: "alt-left-numlock", input: "\x1b[1;131D", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1b[1;3D", wantCons: 8},
		{name: "alt-left-press", input: "\x1b[1;3:1D", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1b[1;3D", wantCons: 8},
		{name: "alt-left-release", input: "\x1b[1;3:3D", wantOK: true, wantKind: EnhancedIgnore, wantCons: 8},
		{name: "pageup-numlock", input: "\x1b[5;129~", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1b[5~", wantCons: 8},
		{name: "ctrl-pageup-numlock", input: "\x1b[5;133~", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1b[5;5~", wantCons: 8},
		{name: "delete-numlock", input: "\x1b[3;129~", wantOK: true, wantKind: EnhancedBytes, wantOut: "\x1b[3~", wantCons: 8},

		// Canonical sequences must NOT re-trigger normalization (idempotency)
		{name: "canonical-arrow", input: "\x1b[A", wantOK: false},
		{name: "canonical-pageup", input: "\x1b[5~", wantOK: false},
		{name: "canonical-ctrl-pageup", input: "\x1b[5;5~", wantOK: false},
		{name: "canonical-alt-left", input: "\x1b[1;3D", wantOK: false},
		{name: "canonical-delete", input: "\x1b[3~", wantOK: false},
		{name: "canonical-paste-start", input: "\x1b[200~", wantOK: false},
		{name: "canonical-paste-end", input: "\x1b[201~", wantOK: false},
		{name: "incomplete-csi", input: "\x1b[99;5", wantOK: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseEnhancedKey([]byte(tc.input + "tail"))
			if ok != tc.wantOK {
				t.Fatalf("ParseEnhancedKey(%q) ok = %v, want %v (got=%+v)", tc.input, ok, tc.wantOK, got)
			}
			if !ok {
				return
			}
			if got.Kind != tc.wantKind || string(got.Bytes) != tc.wantOut || got.Consumed != tc.wantCons {
				t.Fatalf("ParseEnhancedKey(%q) = {Kind:%v Bytes:%q Consumed:%d}, want {Kind:%v Bytes:%q Consumed:%d}",
					tc.input, got.Kind, got.Bytes, got.Consumed, tc.wantKind, tc.wantOut, tc.wantCons)
			}
			// Idempotency guarantee: decoded Bytes must never re-match ParseEnhancedKey.
			if got.Kind == EnhancedBytes && len(got.Bytes) > 0 {
				if again, matched := ParseEnhancedKey(got.Bytes); matched {
					t.Fatalf("ParseEnhancedKey(%q) -> %q re-matched as %+v", tc.input, got.Bytes, again)
				}
			}
		})
	}
}

func TestTerminalHandlesEnhancedHotkeysDirectly(t *testing.T) {
	t.Run("editing-hotkeys-kitty-and-xterm", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			keys string
			want string
		}{
			{name: "kitty-ctrl-a-e-w-k", keys: "one two three\x1b[119;5u\x1b[97;5uSTART \x1b[101;5uEND\r", want: "START one two END"},
			{name: "xterm-ctrl-a-e-w-k", keys: "one two three\x1b[27;5;119~\x1b[27;5;97~START \x1b[27;5;101~END\r", want: "START one two END"},
			{name: "kitty-ctrl-u", keys: "discard\x1b[117;5ukeep\r", want: "keep"},
			{name: "xterm-ctrl-u", keys: "discard\x1b[27;5;117~keep\r", want: "keep"},
			{name: "kitty-alt-b-f-backspace", keys: "alpha beta\x1b[98;3uX\x1b[102;3u\x1b[127;3u\r", want: "alpha "},
			{name: "xterm-alt-b-f-backspace", keys: "alpha beta\x1b[27;3;98~X\x1b[27;3;102~\x1b[27;3;127~\r", want: "alpha "},
			{name: "kitty-ctrl-j-newline", keys: "line1\x1b[106;5uline2\r", want: "line1\nline2"},
			{name: "xterm-ctrl-j-newline", keys: "line1\x1b[27;5;106~line2\r", want: "line1\nline2"},
			{name: "kitty-shift-space-and-backspace", keys: "ab\x1b[32;2uc\x1b[127;2u\r", want: "ab "},
			{name: "xterm-shift-space-and-backspace", keys: "ab\x1b[27;2;32~c\x1b[27;2;127~\r", want: "ab "},
			{name: "kitty-numlock-enter-submits", keys: "hello\x1b[13;129u", want: "hello"},
			{name: "kitty-numlock-alt-left", keys: "one two\x1b[1;131DX\r", want: "one Xtwo"},
			{name: "kitty-kp-enter-submits", keys: "hello\x1b[57414u", want: "hello"},
			{name: "kitty-key-release-ignored", keys: "hi\x1b[99;5:3u!\r", want: "hi!"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				terminal := NewTerminal(readWriter{keyReader{strings.NewReader(tc.keys)}, io.Discard}, "> ")
				line, err := terminal.ReadLine()
				if err != nil || line != tc.want {
					t.Fatalf("ReadLine() = %q, %v; want %q", line, err, tc.want)
				}
			})
		}
	})

	t.Run("ctrl-c-and-ctrl-d-eof", func(t *testing.T) {
		for _, seq := range []string{"\x1b[99;5u", "\x1b[27;5;99~", "\x1b[100;5u", "\x1b[27;5;100~"} {
			terminal := NewTerminal(readWriter{keyReader{strings.NewReader(seq)}, io.Discard}, "> ")
			_, err := terminal.ReadLine()
			if err != io.EOF {
				t.Fatalf("seq %q: err = %v, want io.EOF", seq, err)
			}
		}
	})

	t.Run("ctrl-o-invokes-key-handler", func(t *testing.T) {
		for _, seq := range []string{"\x1b[111;5u", "\x1b[27;5;111~"} {
			var got []rune
			terminal := NewTerminal(readWriter{keyReader{strings.NewReader("a" + seq + "b\r")}, io.Discard}, "> ")
			terminal.KeyHandler = func(r rune) bool {
				if r == '\x0f' {
					got = append(got, r)
					return true
				}
				return false
			}
			line, err := terminal.ReadLine()
			if err != nil || line != "ab" || len(got) != 1 {
				t.Fatalf("seq %q: line=%q got=%v err=%v", seq, line, got, err)
			}
		}
	})

	t.Run("kitty-escape-submits-on-escape", func(t *testing.T) {
		for _, seq := range []string{"\x1b[27u", "\x1b[27;129u", "\x1b[27;1;27~"} {
			var out bytes.Buffer
			terminal := NewTerminal(readWriter{keyReader{strings.NewReader("draft" + seq)}, &out}, "> ")
			terminal.SubmitOnEscape = func() bool { return true }
			line, err := terminal.ReadLine()
			if err != nil || line != "draft" || terminal.SubmissionKey != KeyEscape {
				t.Fatalf("seq %q: line=%q key=%v err=%v", seq, line, terminal.SubmissionKey, err)
			}
		}
	})
}
