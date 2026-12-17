package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"qcode/internal/llm"
	"strings"
	"testing"
)

const source = "one\ntwo\nneedle\nfour\nfive\n"

type workflow struct {
	r           *Registry
	log         string
	calls, size int
}

func fixture(t testing.TB) *workflow {
	root := t.TempDir()
	for _, d := range []string{"src/pkg", ".cache"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0755); err != nil {
			t.Fatal(err)
		}
	}
	r, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	w := &workflow{r: r, log: "START" + strings.Repeat("x", 128<<10) + "FAIL_END"}
	for i := 0; i < 64; i++ {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf(".cache/%02d.go", i)), []byte(source), 0644); err != nil {
			t.Fatal(err)
		}
	}
	w.reset(t)
	return w
}
func (w *workflow) reset(t testing.TB) {
	if err := os.WriteFile(filepath.Join(w.r.root, "src/pkg/a_test.go"), []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
}
func (w *workflow) run(t testing.TB, name string) {
	w.calls, w.size = 0, 0
	call := func(tool, args string) string {
		s, err := w.r.Execute(context.Background(), llm.ToolCall{Name: tool, Arguments: json.RawMessage(args)})
		if err != nil {
			t.Fatal(err)
		}
		w.calls++
		w.size += len(s)
		return filepath.ToSlash(s)
	}
	check := func(ok bool) {
		if !ok {
			t.Fatal(name, "unexpected result")
		}
	}
	switch name {
	case "find":
		check(strings.Contains(call("list", "{}"), "src/"))
		check(call("list", `{"path":"src"}`) == "pkg/")
		check(call("list", `{"path":"src/pkg"}`) == "a_test.go")
	case "scope":
		out := call("search", `{"pattern":"needle"}`)
		var hits []string
		for _, s := range strings.Split(out, "\n") {
			if strings.HasPrefix(s, "src/") {
				hits = append(hits, s)
			}
		}
		check(strings.Join(hits, "") == "src/pkg/a_test.go:3:needle")
	case "context":
		check(call("search", `{"path":"src","pattern":"needle"}`) == "src/pkg/a_test.go:3:needle")
		s := call("read", `{"path":"src/pkg/a_test.go","offset":1,"limit":5}`)
		for _, word := range strings.Fields(source) {
			check(strings.Contains(s, word))
		}
	case "edit":
		for _, word := range []string{"one", "two", "four"} {
			call("edit", fmt.Sprintf(`{"path":"src/pkg/a_test.go","old_text":"%s","new_text":"%s"}`, word, strings.ToUpper(word)))
		}
		data, err := os.ReadFile(filepath.Join(w.r.root, "src/pkg/a_test.go"))
		check(err == nil && string(data) == "ONE\nTWO\nneedle\nFOUR\nfive\n")
	case "log":
		var b limitedBuffer
		b.Write([]byte(w.log))
		s := b.String()
		w.size = len(s)
		check(strings.HasPrefix(s, "START") && !strings.Contains(s, "FAIL_END") && strings.Contains(s, "truncated"))
	default:
		t.Fatal(name)
	}
}

var scenarios = []string{"find", "scope", "context", "edit", "log"}

func TestWorkflowFixtures(t *testing.T) {
	for _, n := range scenarios {
		t.Run(n, func(t *testing.T) { fixture(t).run(t, n) })
	}
}
func BenchmarkToolWorkflow(b *testing.B) {
	for _, n := range scenarios {
		b.Run(n, func(b *testing.B) {
			w := fixture(b)
			schema, err := json.Marshal(w.r.EnabledSchemas())
			if err != nil {
				b.Fatal(err)
			}
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if n == "edit" {
					b.StopTimer()
					w.reset(b)
					b.StartTimer()
				}
				w.run(b, n)
			}
			b.ReportMetric(float64(w.calls), "calls/op")
			b.ReportMetric(float64(w.size), "result-B/op")
			b.ReportMetric(float64(len(schema)), "schema-B")
		})
	}
}
