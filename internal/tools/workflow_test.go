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
		check(call("list", `{"recursive":true,"include":"*_test.go"}`) == "src/pkg/a_test.go")
	case "scope":
		check(call("search", `{"pattern":"needle","include":"*.go","exclude_dirs":[".cache"]}`) == "src/pkg/a_test.go:3:needle")
	case "context":
		s := call("search", `{"path":"src","pattern":"needle","context_lines":2}`)
		check(strings.Contains(s, ":3:> needle"))
		for _, word := range strings.Fields(source) {
			check(strings.Contains(s, word))
		}
	case "edit":
		call("edit", `{"path":"src/pkg/a_test.go","old_text":"one","new_text":"ONE","additional_edits":[{"old_text":"two","new_text":"TWO"},{"old_text":"four","new_text":"FOUR"}]}`)
		data, err := os.ReadFile(filepath.Join(w.r.root, "src/pkg/a_test.go"))
		check(err == nil && string(data) == "ONE\nTWO\nneedle\nFOUR\nfive\n")
	case "log":
		size := 8192
		b, err := newCapture("head_tail", &size)
		if err != nil {
			t.Fatal(err)
		}
		b.Write([]byte(w.log))
		s := b.String()
		w.size = len(s)
		check(strings.HasPrefix(s, "START") && len(s) <= size && strings.HasSuffix(s, "FAIL_END") && strings.Contains(s, "truncated"))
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

func pairedRead(t *testing.T, r *Registry, name, args string) string {
	t.Helper()
	ctx := context.Background()
	c := llm.ToolCall{Name: name, Arguments: json.RawMessage(args)}
	s, err := r.Execute(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	run, err := r.PrepareLocalRead(ctx, r.WorkingDirectory(), c)
	if err != nil {
		t.Fatal(err)
	}
	got, err := run(ctx)
	if err != nil || got.Output != s {
		t.Fatal(got, err, s)
	}
	return filepath.ToSlash(s)
}
func TestFilteredSearch(t *testing.T) {
	r := fixture(t).r
	// Opening either binary would produce a skipped-file warning.
	for _, f := range []string{"src/pkg/other.txt", ".cache/b.go"} {
		if err := os.WriteFile(filepath.Join(r.root, f), []byte{0}, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if s := pairedRead(t, r, "search", `{"pattern":"o","include":"*.go","exclude_dirs":[".cache"],"offset":1,"max_results":1}`); !strings.HasPrefix(s, "src/pkg/a_test.go:2:two") || strings.Contains(s, "incomplete") {
		t.Fatal(s)
	}
	if s := pairedRead(t, r, "search", `{"path":"src","pattern":"needle","include":"*.go","exclude_dirs":["src"]}`); s != "src/pkg/a_test.go:3:needle" {
		t.Fatal(s)
	}
	if s := pairedRead(t, r, "search", `{"pattern":"needle","include":"*.GO"}`); s != "no matches" {
		t.Fatal(s)
	}
	for _, args := range []string{`{"include":"["}`, `{"include":"a/b"}`, `{"exclude_dirs":[".."]}`} {
		if _, err := r.search(context.Background(), json.RawMessage(args)); err == nil {
			t.Fatal(args)
		}
	}
}
func TestRecursiveList(t *testing.T) {
	r := fixture(t).r
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(r.root, "link")); err != nil {
		t.Log(err)
	}
	if s := pairedRead(t, r, "list", `{"recursive":true,"exclude_dirs":[".cache"]}`); s != "src/pkg/a_test.go" {
		t.Fatal(s)
	}
	if s := pairedRead(t, r, "list", `{"recursive":true,"max_results":1}`); s != ".cache/00.go\n[more files: repeat with offset=1]" {
		t.Fatal(s)
	}
	if s := pairedRead(t, r, "list", `{"recursive":true,"offset":64}`); s != "src/pkg/a_test.go" {
		t.Fatal(s)
	}
	if s := pairedRead(t, r, "list", `{"recursive":true,"offset":65}`); s != "no files" {
		t.Fatal(s)
	}
	for _, a := range []string{`{"recursive":true,"offset":-1}`, `{"include":"*"}`, `{"recursive":true,"max_results":1001}`} {
		if _, err := r.list(context.Background(), json.RawMessage(a)); err == nil {
			t.Fatal(a)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.list(ctx, json.RawMessage(`{"recursive":true}`)); err != context.Canceled {
		t.Fatal(err)
	}
}

func TestRecursiveListBytePage(t *testing.T) {
	r := fixture(t).r
	for i := 0; i < 400; i++ {
		if err := os.WriteFile(filepath.Join(r.root, fmt.Sprintf("%03d%s", i, strings.Repeat("x", 200))), nil, 0644); err != nil {
			t.Fatal(err)
		}
	}
	page := pairedRead(t, r, "list", `{"recursive":true,"max_results":1000}`)
	n := strings.Count(page, "\n")
	if n == 0 || len(page) > maxOutput || !strings.HasSuffix(page, fmt.Sprintf("offset=%d]", n)) {
		t.Fatal(n, len(page))
	}
	rest := pairedRead(t, r, "list", fmt.Sprintf(`{"recursive":true,"max_results":1000,"offset":%d}`, n))
	if n+strings.Count(rest, "\n")+1 != 465 {
		t.Fatal(n)
	}
}
func TestSearchWindows(t *testing.T) {
	r := fixture(t).r
	s := pairedRead(t, r, "search", `{"path":"src","pattern":"o","context_lines":2,"max_results":1}`)
	if !strings.Contains(s, ":1:> one\nsrc/pkg/a_test.go:2:  two") || !strings.Contains(s, "offset=1") {
		t.Fatal(s)
	}
	s = pairedRead(t, r, "search", `{"path":"src","pattern":"o","context_lines":2,"offset":1}`)
	if strings.Count(s, "\n") != 4 || strings.Count(s, ":> ") != 2 || !strings.Contains(s, ":2:> two") {
		t.Fatal(s)
	}
	for _, n := range []int{-1, 11} {
		if _, err := r.search(context.Background(), json.RawMessage(fmt.Sprintf(`{"context_lines":%d}`, n))); err == nil {
			t.Fatal(n)
		}
	}
	data := strings.Repeat("hit\n"+strings.Repeat("a", 2048)+"\n", 100)
	if err := os.WriteFile(filepath.Join(r.root, "src/b"), []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
	s = pairedRead(t, r, "search", `{"path":"src","pattern":"hit","context_lines":1}`)
	if len(s) > maxOutput || !strings.Contains(s, fmt.Sprintf("offset=%d;", strings.Count(s, ":> hit"))) {
		t.Fatal(len(s))
	}
}

func TestBatchValidation(t *testing.T) {
	r := fixture(t).r
	for _, rule := range []string{
		`{"old_text":"absent","new_text":"new"}`,
		`{"old_text":"changed","new_text":"later"}`,
		`{"old_text":"one","new_text":"duplicate"}`,
		`{"old_text":"ne","new_text":"overlap"}`,
		`{"old_text":"o","new_text":"ambiguous"}`,
		`{"old_text":"two"}`,
	} {
		result, err := r.editDetailed(context.Background(), json.RawMessage(`{"path":"src/pkg/a_test.go","old_text":"one","new_text":"changed","additional_edits":[`+rule+`]}`))
		if err == nil || !strings.Contains(err.Error(), "rule 2") || len(result.ChangedFiles) != 0 || result.Diff != "" {
			t.Fatal(rule, result, err)
		}
		data, err := os.ReadFile(filepath.Join(r.root, "src/pkg/a_test.go"))
		if err != nil || string(data) != source {
			t.Fatal(err, string(data))
		}
	}
}
func TestBatchOrder(t *testing.T) {
	r := fixture(t).r
	path := filepath.Join(r.root, "f")
	if err := os.WriteFile(path, []byte("ab零\r\nend\n"), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := r.editDetailed(context.Background(), json.RawMessage(`{"path":"f","old_text":"零\n","new_text":"三\n","additional_edits":[{"old_text":"a","new_text":""},{"old_text":"b","new_text":"B"}]}`))
	if err != nil || len(result.ChangedFiles) != 1 || result.Diff == "" {
		t.Fatal(result, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "B三\r\nend\n" {
		t.Fatal(err, string(data))
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
}

func TestBatchLimits(t *testing.T) {
	r := fixture(t).r
	rule := map[string]string{"old_text": "two", "new_text": "TWO"}
	for _, tc := range []struct {
		count int
		all   bool
	}{{16, false}, {1, true}} {
		var extra []map[string]string
		for i := 0; i < tc.count; i++ {
			extra = append(extra, rule)
		}
		_, err := call(t, r, "edit", map[string]any{"path": "src/pkg/a_test.go", "old_text": "one", "new_text": "ONE", "additional_edits": extra, "replace_all": tc.all})
		if err == nil || !strings.Contains(err.Error(), "additional_edits") {
			t.Fatal(err)
		}
	}
}
