package transcript

import "testing"

func TestShellSummary(t *testing.T) {
	cases := map[string]string{
		"git status":                     "Shell · git status",
		"git -C sub status":              "Shell · git",
		"git push origin main":           "Shell · git push",
		"git status && go test ./...":    "Shell · git status, go test",
		"cat file | grep x | sort":       "Shell · cat, grep, sort",
		"echo hi > /tmp/x":               "Shell · echo",
		"FOO=bar go build ./...":         "Shell · go build",
		"":                               "Shell",
		"echo 'unbalanced":               "Shell",
		"a && b && c && d && e && f":     "Shell · a, b, c, d, …",
		"npm run build && npm install":   "Shell · npm run, npm install",
		"(echo hi) | tee /tmp/x":         "Shell · echo, tee",
		"go test ./... && go test ./...": "Shell · go test",
		"echo $(git diff)":               "Shell · echo, git diff",
		"rm -rf /tmp/x":                  "Shell · rm",
		"cargo clippy && cargo fmt":      "Shell · cargo clippy, cargo fmt",
	}
	for input, want := range cases {
		if got := ShellSummary(input); got != want {
			t.Errorf("ShellSummary(%q) = %q, want %q", input, got, want)
		}
	}
}
