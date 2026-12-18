package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"qcode/internal/llm"
)

func editRegistry(t *testing.T) (*Registry, string) {
	t.Helper()
	root := t.TempDir()
	registry, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	return registry, root
}

func writeFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, root, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func editDetailed(t *testing.T, registry *Registry, args map[string]any) (llm.ToolResult, error) {
	t.Helper()
	data, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return registry.ExecuteDetailed(context.Background(), llm.ToolCall{Name: "edit", Arguments: data})
}

// TestEditExactMatchStaysByteExact guards the original behavior: an exact
// match replaces once and reports no tolerated difference.
func TestEditExactMatchStaysByteExact(t *testing.T) {
	registry, root := editRegistry(t)
	writeFile(t, root, "a.txt", "alpha\r\nbeta\r\ngamma\r\n")

	result, err := editDetailed(t, registry, map[string]any{"path": "a.txt", "old_text": "beta\r\n", "new_text": "BETA\r\n"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.ChangedFiles) != 1 || result.ChangedFiles[0] != "a.txt" {
		t.Fatalf("edit reported changed files %v, want [a.txt]", result.ChangedFiles)
	}
	if result.Output != "edited a.txt" {
		t.Fatalf("output = %q, want no tolerated-difference note", result.Output)
	}
	if got := readFile(t, root, "a.txt"); got != "alpha\r\nBETA\r\ngamma\r\n" {
		t.Fatalf("file = %q", got)
	}
}

// TestEditToleratesReadGutter covers the copy-paste trap created by read's
// "     1\t" line decoration.
func TestEditToleratesReadGutter(t *testing.T) {
	registry, root := editRegistry(t)
	writeFile(t, root, "a.txt", "one\ntwo\nthree\n")

	// Read the file the way a model does, then edit with the gutter intact.
	readOut, err := call(t, registry, "read", map[string]any{"path": "a.txt"})
	if err != nil {
		t.Fatal(err)
	}
	snippet := strings.TrimSuffix(readOut, "\n") // "     1\tone\n     2\ttwo\n     3\tthree"

	result, err := editDetailed(t, registry, map[string]any{"path": "a.txt", "old_text": snippet, "new_text": "     1\tone\n     2\tTWO\n     3\tthree"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Output, "gutter") {
		t.Fatalf("output = %q, want a gutter note", result.Output)
	}
	if got := readFile(t, root, "a.txt"); got != "one\nTWO\nthree\n" {
		t.Fatalf("file = %q", got)
	}
}

// TestEditToleratesCRLF covers the hidden-EOL trap: read strips "\r", so a
// multi-line snippet arrives with LF only.
func TestEditToleratesCRLF(t *testing.T) {
	registry, root := editRegistry(t)
	writeFile(t, root, "a.txt", "one\r\ntwo\r\nthree\r\n")

	result, err := editDetailed(t, registry, map[string]any{"path": "a.txt", "old_text": "one\ntwo", "new_text": "one\n2"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Output, "line-ending") {
		t.Fatalf("output = %q, want a line-ending note", result.Output)
	}
	// Untouched lines keep CRLF and the replacement adopts the file's ending.
	if got := readFile(t, root, "a.txt"); got != "one\r\n2\r\nthree\r\n" {
		t.Fatalf("file = %q", got)
	}
	if result.Diff == "" {
		t.Fatal("expected a diff for a successful edit")
	}
}

// TestEditCRLFKeepsUntouchedMixedEOL ensures the tolerant path never rewrites
// line endings outside the replaced span.
func TestEditCRLFKeepsUntouchedMixedEOL(t *testing.T) {
	registry, root := editRegistry(t)
	writeFile(t, root, "a.txt", "a\r\nb\nc\r\n")

	if _, err := editDetailed(t, registry, map[string]any{"path": "a.txt", "old_text": "b\nc", "new_text": "b\nC"}); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, root, "a.txt"); got != "a\r\nb\nC\r\n" {
		t.Fatalf("file = %q", got)
	}
}

// TestEditToleratesGutterAndCRLF covers the most common real copy: a read
// result from a CRLF file carries both the gutter and LF-only endings, so
// neither single-trap fallback alone can match it.
func TestEditToleratesGutterAndCRLF(t *testing.T) {
	registry, root := editRegistry(t)
	writeFile(t, root, "a.txt", "one\r\ntwo\r\nthree\r\n")

	readOut, err := call(t, registry, "read", map[string]any{"path": "a.txt"})
	if err != nil {
		t.Fatal(err)
	}
	snippet := strings.TrimSuffix(readOut, "\n")
	if strings.Contains(snippet, "\r") {
		t.Fatalf("read output = %q, want no CRLF", snippet)
	}

	result, err := editDetailed(t, registry, map[string]any{"path": "a.txt", "old_text": snippet, "new_text": "     1\tone\n     2\tTWO\n     3\tthree"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"gutter", "line-ending"} {
		if !strings.Contains(result.Output, want) {
			t.Fatalf("output = %q, want %q", result.Output, want)
		}
	}
	// Gutter gone, CRLF preserved.
	if got := readFile(t, root, "a.txt"); got != "one\r\nTWO\r\nthree\r\n" {
		t.Fatalf("file = %q", got)
	}
}

// TestEditGutterReplaceAllUsesPerMatchLineEnding keeps a gutter-tolerated
// replace_all from stamping the first span's terminator onto later spans in a
// mixed-EOL file: each span follows the line ending that its own match sees.
func TestEditGutterReplaceAllUsesPerMatchLineEnding(t *testing.T) {
	registry, root := editRegistry(t)
	writeFile(t, root, "a.txt", "X\r\nY\nX\n")

	if _, err := editDetailed(t, registry, map[string]any{"path": "a.txt", "old_text": "     1\tX", "new_text": "a\nb", "replace_all": true}); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, root, "a.txt"); got != "a\r\nb\r\nY\na\nb\n" {
		t.Fatalf("file = %q", got)
	}
}

// TestSpliceMatchesUsesPerMatchReplacement pins the splice contract directly.
func TestSpliceMatchesUsesPerMatchReplacement(t *testing.T) {
	got, err := spliceMatches([]byte("aXbXc"), []editMatch{{start: 1, end: 2}, {start: 3, end: 4}}, [][]byte{[]byte("1"), []byte("2")})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "a1b2c" {
		t.Fatalf("spliced = %q", got)
	}
}

// TestSpliceMatchesRejectsReplacementCountMismatch keeps a caller bug loud
// instead of silently deleting matched bytes.
func TestSpliceMatchesRejectsReplacementCountMismatch(t *testing.T) {
	if _, err := spliceMatches([]byte("aXb"), []editMatch{{start: 1, end: 2}}, nil); err == nil {
		t.Fatal("expected an internal error for a missing replacement")
	}
}

// TestEditMixedEOLFirstLevelWins pins the deliberate first-level-wins rule: an
// exact LF occurrence is edited alone, and the CRLF twin is left for the model
// to re-read rather than silently rewritten.
func TestEditMixedEOLFirstLevelWins(t *testing.T) {
	t.Run("replace_all edits only the exact subset", func(t *testing.T) {
		registry, root := editRegistry(t)
		writeFile(t, root, "a.txt", "a\nbX\na\r\nb\n")
		result, err := editDetailed(t, registry, map[string]any{"path": "a.txt", "old_text": "a\nb", "new_text": "y\nz", "replace_all": true})
		if err != nil {
			t.Fatal(err)
		}
		if result.Output != "edited a.txt" {
			t.Fatalf("output = %q, want no tolerated-difference note", result.Output)
		}
		if got := readFile(t, root, "a.txt"); got != "y\nzX\na\r\nb\n" {
			t.Fatalf("file = %q", got)
		}
	})
	t.Run("exactly-once ignores the CRLF twin", func(t *testing.T) {
		registry, root := editRegistry(t)
		writeFile(t, root, "a.txt", "a\nbX\na\r\nb\n")
		if _, err := editDetailed(t, registry, map[string]any{"path": "a.txt", "old_text": "a\nb", "new_text": "y\nz"}); err != nil {
			t.Fatalf("exact subset should be unambiguous, got %v", err)
		}
		if got := readFile(t, root, "a.txt"); got != "y\nzX\na\r\nb\n" {
			t.Fatalf("file = %q", got)
		}
	})
}

// TestEditReplaceAll covers the explicit multi-occurrence path.
func TestEditReplaceAll(t *testing.T) {
	registry, root := editRegistry(t)
	writeFile(t, root, "a.txt", "x\ny\nx\n")

	if _, err := editDetailed(t, registry, map[string]any{"path": "a.txt", "old_text": "x", "new_text": "1", "replace_all": true}); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, root, "a.txt"); got != "1\ny\n1\n" {
		t.Fatalf("file = %q", got)
	}
}

// TestEditAmbiguousOccurrences verifies the default stays exactly-once and the
// error names the recovery options.
func TestEditAmbiguousOccurrences(t *testing.T) {
	registry, root := editRegistry(t)
	writeFile(t, root, "a.txt", "x\nx\n")

	_, err := editDetailed(t, registry, map[string]any{"path": "a.txt", "old_text": "x", "new_text": "1"})
	if err == nil {
		t.Fatal("expected an ambiguity error")
	}
	for _, want := range []string{"found 2 occurrences", "replace_all"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want %q", err, want)
		}
	}
	if got := readFile(t, root, "a.txt"); got != "x\nx\n" {
		t.Fatalf("file = %q, want unchanged", got)
	}
}

// Avoid attributing unrelated misses to gutters or line endings.
func TestEditMissMentionsRawBytes(t *testing.T) {
	registry, root := editRegistry(t)
	writeFile(t, root, "a.txt", "alpha\n")

	_, err := editDetailed(t, registry, map[string]any{"path": "a.txt", "old_text": "not-there", "new_text": "x"})
	if err == nil {
		t.Fatal("expected a mismatch error")
	}
	for _, want := range []string{"raw file text", "no unique nearby block"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want %q", err, want)
		}
	}
}

// TestEditMissReportsMultiLineHint distinguishes a stale multi-line snippet
// from a completely absent one.
func TestEditMissReportsMultiLineHint(t *testing.T) {
	registry, root := editRegistry(t)
	writeFile(t, root, "a.txt", "first\nsecond\nthird\n")

	_, err := editDetailed(t, registry, map[string]any{"path": "a.txt", "old_text": "first\nstale", "new_text": "x"})
	if err == nil {
		t.Fatal("expected a mismatch error")
	}
	if !strings.Contains(err.Error(), "line 2: text differs") {
		t.Fatalf("error = %q", err)
	}
}

// TestEditSchemaExposesReplaceAll keeps the schema, decoder, and prompt in sync.
func TestEditSchemaExposesReplaceAll(t *testing.T) {
	registry, _ := editRegistry(t)
	var found bool
	for _, schema := range registry.Schemas() {
		if schema.Name != "edit" {
			continue
		}
		found = true
		properties, ok := schema.Parameters["properties"].(map[string]any)
		if !ok {
			t.Fatalf("edit schema properties = %T", schema.Parameters["properties"])
		}
		property, ok := properties["replace_all"].(map[string]any)
		if !ok {
			t.Fatalf("replace_all property = %T", properties["replace_all"])
		}
		if property["type"] != "boolean" {
			t.Fatalf("replace_all type = %v", property["type"])
		}
		if required, ok := schema.Parameters["required"].([]string); ok {
			for _, name := range required {
				if name == "replace_all" {
					t.Fatal("replace_all must stay optional")
				}
			}
		}
		if !strings.Contains(schema.Description, "gutter") {
			t.Fatalf("description = %q, want the copy-paste contract", schema.Description)
		}
	}
	if !found {
		t.Fatal("edit schema not found")
	}
}

func TestHintRanksWholeBlocks(t *testing.T) {
	s := nearMissHint([]byte("}\nwrong\nend\n}\nright\nactual\nfinish\n"), "}\nright\nexpected\nfinish")
	for _, part := range []string{"line 4", "line 6", `  old_text: "expected"`, `  file:     "actual"`} {
		if !strings.Contains(s, part) {
			t.Fatal(s)
		}
	}
	if s := nearMissHint([]byte("\t}\n\t}\n"), "    }"); s != "" {
		t.Fatal(s)
	}
	if s := nearMissHint([]byte("start\n"+strings.Repeat("a", 2000)+"\x1b\nend"), "start\nb\nend"); len(s) > 500 || strings.Contains(s, "\x1b") {
		t.Fatal(len(s))
	}
	for _, tc := range []struct {
		src, old, want string
	}{
		{"a\n\t\t},\n", "a\n\t\t\t},\n", "leading indentation differs"},
		{"a\n\t},  \n", "a\n\t},\n", "trailing whitespace differs"},
		{"a\n\t},  \n", "a\n  },\n", "surrounding whitespace differs"},
		{"a\n\t\n", "a\n  \n", "whitespace differs"},
	} {
		if got := nearMissHint([]byte(tc.src), tc.old); !strings.Contains(got, tc.want) {
			t.Fatalf("%q vs %q: got %q, want %q", tc.src, tc.old, got, tc.want)
		}
	}
}

func TestTrailingFallback(t *testing.T) {
	for _, tc := range []struct {
		src, old, new, want string
		all                 bool
	}{
		{"a \t\r\nb\r\n", "a\nb", "c\nd", "c\r\nd\r\n", false},
		{"a\nb\n", "a  \n", "x\n", "x\nb\n", false},
		{"a  \na\n", "a\n", "b\n", "a  \nb\n", false},
		{"a \na  \n", "a\n", "x", "", false},
		{"a \n", "a\n", "x", "", true},
		{"a b\n", "a  b\n", "x", "", false},
		{"prefix a \n", "a\n", "x", "", false},
		{"a \na \na \n", "a\na\n", "x", "", false},
	} {
		r, root := editRegistry(t)
		writeFile(t, root, "f", tc.src)
		res, err := editDetailed(t, r, map[string]any{"path": "f", "old_text": tc.old, "new_text": tc.new, "replace_all": tc.all})
		if tc.want == "" {
			if err == nil {
				t.Fatal(tc)
			}
			tc.want = tc.src
		} else if err != nil {
			t.Fatal(tc, err)
		}
		if tc.src == "a\nb\n" && !strings.Contains(res.Output, "trailing whitespace") {
			t.Fatal(res)
		}
		if s := readFile(t, root, "f"); s != tc.want {
			t.Fatalf("%v: got %q", tc, s)
		}
	}
}

func TestIndentFallback(t *testing.T) {
	for _, tc := range []struct{ src, old, new, want string }{
		{"\treturn\n", "    return", "    return nil", "\treturn nil\n"},
		{"\treturn\n", "    return", "\treturn nil", "\treturn nil\n"},
		{"\treturn\n", "    return", "return nil", "\treturn nil\n"},
		{"\tif x {\r\n\t\ta()\r\n\t}\r\n", "    if x {\n        a()\n    }", "    if y {\n        b()\n\n        c()\n    }", "\tif y {\r\n\t\tb()\r\n\r\n\t\tc()\r\n\t}\r\n"},
		{"\tfoo\n\tbar\n", "    foo\n        bar", "changed", ""},
		{"\tfoo\n\t\tfoo\n", "    foo", "x", ""},
		{"\tfoo\n", "    foo\n", "", ""},
		{"\tfoo\n", "    FOO", "x", ""},
	} {
		r, root := editRegistry(t)
		writeFile(t, root, "f", tc.src)
		res, err := editDetailed(t, r, map[string]any{"path": "f", "old_text": tc.old, "new_text": tc.new})
		if tc.want == "" && tc.new != "" {
			if err == nil {
				t.Fatal(tc)
			}
			tc.want = tc.src
		} else if err != nil || !strings.Contains(res.Output, "indentation adjustment") {
			t.Fatal(tc, err, res)
		}
		if s := readFile(t, root, "f"); s != tc.want {
			t.Fatalf("%v: got %q", tc, s)
		}
	}
}

func TestEditIndentErrors(t *testing.T) {
	t.Run("old_text inconsistent indentation reports matched line without false zero occurrences", func(t *testing.T) {
		r, root := editRegistry(t)
		writeFile(t, root, "overlays.go", "package server\n\t\ta()\n\t\t},\n")
		_, err := editDetailed(t, r, map[string]any{
			"path":     "overlays.go",
			"old_text": "\t\ta()\n\t\t\t},",
			"new_text": "\t\tb()\n\t\t},",
		})
		if err == nil {
			t.Fatal("expected inconsistent indentation error")
		}
		got := err.Error()
		for _, want := range []string{
			"inconsistent indentation in old_text at line 3 (matched block starts at line 2)",
			`  old_text: "\t\t\t},"`,
			`  file:     "\t\t},"`,
			"\nRe-read the current file and copy a unique block of raw file text.",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("error = %q, want %q", got, want)
			}
		}
		for _, bad := range []string{"rule 1:", "found 0 occurrences", "surrounding whitespace differs"} {
			if strings.Contains(got, bad) {
				t.Fatalf("error = %q, must not contain %q", got, bad)
			}
		}
	})

	t.Run("new_text incompatible indentation blames new_text instead of old_text", func(t *testing.T) {
		r, root := editRegistry(t)
		writeFile(t, root, "a.go", "\tif x {\n\t\ta()\n\t}\n")
		_, err := editDetailed(t, r, map[string]any{
			"path":     "a.go",
			"old_text": "    if x {\n        a()\n    }",
			"new_text": "    if x {\n      b()\n    }",
		})
		if err == nil {
			t.Fatal("expected incompatible new_text indentation error")
		}
		got := err.Error()
		for _, want := range []string{
			"incompatible indentation in new_text at replacement line 2 (matched block starts at line 1)",
			`  new_text: "      b()"`,
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("error = %q, want %q", got, want)
			}
		}
		for _, bad := range []string{"rule 1:", "found 0 occurrences", "Re-read the current file"} {
			if strings.Contains(got, bad) {
				t.Fatalf("error = %q, must not contain %q", got, bad)
			}
		}
	})

	t.Run("single-edit ambiguous whitespace omits rule prefix, batch includes it", func(t *testing.T) {
		r, root := editRegistry(t)
		writeFile(t, root, "a.go", "\tfoo\n\t\tfoo\nbar\n")
		_, err := editDetailed(t, r, map[string]any{
			"path":     "a.go",
			"old_text": "    foo",
			"new_text": "x",
		})
		if err == nil || !strings.Contains(err.Error(), "ambiguous whitespace match (2 occurrences)") || strings.Contains(err.Error(), "rule 1:") {
			t.Fatalf("single-edit ambiguous error = %v", err)
		}

		_, err = editDetailed(t, r, map[string]any{
			"path":     "a.go",
			"old_text": "bar",
			"new_text": "BAR",
			"additional_edits": []map[string]any{
				{"old_text": "    foo", "new_text": "x"},
			},
		})
		if err == nil || !strings.Contains(err.Error(), "rule 2: ambiguous whitespace match (2 occurrences)") {
			t.Fatalf("batch ambiguous error = %v", err)
		}
	})
}
