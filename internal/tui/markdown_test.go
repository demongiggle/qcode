package tui

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"testing"

	qtheme "qcode/internal/theme"
)

var ansiPattern = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func TestMarkdownWriterRendersStreamedSyntax(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, true)
	writer.BeginResponse()
	chunks := []string{
		"# Head", "ing\n\n- **bo", "ld** and `code`\n",
		"> quoted\n```go\nfmt.Println(\"hi\")\n```\n",
		"[site](https://example.com) and ~~old~~\n",
	}
	for _, chunk := range chunks {
		if _, err := writer.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	writer.EndResponse()

	plain := ansiPattern.ReplaceAllString(output.String(), "")
	want := strings.Join([]string{
		"Heading",
		"",
		"• bold and code",
		"│ quoted",
		"╭─ go",
		`│ fmt.Println("hi")`,
		"╰─",
		"• site (https://example.com) and old",
		"",
	}, "\n")
	if plain != want {
		t.Fatalf("plain output:\n%q\nwant:\n%q", plain, want)
	}
	for name, sequence := range map[string]string{"bold": bold, "heading": cyan, "code": yellow, "link": underline, "strike": strikethrough} {
		if !strings.Contains(output.String(), sequence) {
			t.Errorf("output has no %s style", name)
		}
	}
}

func TestMarkdownWriterReportsWhenStreamChunkBecomesVisible(t *testing.T) {
	writer := NewMarkdownWriter(&bytes.Buffer{}, true, 80)
	if writer.StreamChunkCompletesLine("partial") {
		t.Fatal("partial line reported as visible")
	}
	if !writer.StreamChunkCompletesLine("completed\nnext") {
		t.Fatal("completed line reported as buffered")
	}
}

func TestMarkdownWriterRendersAlignedTable(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, true, 80)
	writer.BeginResponse()
	chunks := []string{
		"| Name | Sco", "re | Note |\n| :--- | ---: | :---: |\n",
		"| **Ada** | 7 | ready |\n| Bob | 42 | waiting |",
	}
	for _, chunk := range chunks {
		_, _ = writer.Write([]byte(chunk))
	}
	writer.EndResponse()

	plain := ansiPattern.ReplaceAllString(output.String(), "")
	want := strings.Join([]string{
		"┌──────┬───────┬─────────┐",
		"│ Name │ Score │  Note   │",
		"├──────┼───────┼─────────┤",
		"│ Ada  │     7 │  ready  │",
		"│ Bob  │    42 │ waiting │",
		"└──────┴───────┴─────────┘",
	}, "\n")
	if plain != want {
		t.Fatalf("table output:\n%s\nwant:\n%s", plain, want)
	}
	if !strings.Contains(output.String(), bold+"Name"+reset) {
		t.Fatalf("table header is not bold: %q", output.String())
	}
}

func TestMarkdownWriterBoundsWideTableToTerminal(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, false, 24)
	writer.BeginResponse()
	_, _ = writer.Write([]byte("Name | Description\n--- | ---\nalpha | a very long description that cannot fit\n"))
	writer.EndResponse()

	for _, line := range strings.Split(strings.TrimSuffix(output.String(), "\n"), "\n") {
		if width := visibleWidth(line); width > 24 {
			t.Errorf("table line width = %d: %q", width, line)
		}
	}
	if !strings.Contains(output.String(), "…") {
		t.Fatalf("wide cell was not truncated: %q", output.String())
	}
}

func TestMarkdownWriterLeavesInvalidTableAsMarkdown(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, true, 80)
	writer.BeginResponse()
	_, _ = writer.Write([]byte("| not | a table |\nordinary text\n"))
	writer.EndResponse()
	plain := ansiPattern.ReplaceAllString(output.String(), "")
	if plain != "| not | a table |\n• ordinary text\n" {
		t.Fatalf("output = %q", plain)
	}
}

func TestMarkdownWriterUsesASCIITableBorders(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, false, 80)
	writer.SetUnicode(false)
	writer.BeginResponse()
	_, _ = writer.Write([]byte("| A | B |\n| --- | --- |\n| x | y |\n"))
	writer.EndResponse()
	if got := output.String(); got != "+---+---+\n| A | B |\n+---+---+\n| x | y |\n+---+---+\n" {
		t.Fatalf("ASCII table = %q", got)
	}
}

func TestMarkdownWriterNeutralizesTableEscapeSequences(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, true, 80)
	writer.BeginResponse()
	_, _ = writer.Write([]byte("| Value |\n| --- |\n| safe \x1b[2J |\n"))
	writer.EndResponse()
	plain := ansiPattern.ReplaceAllString(output.String(), "")
	if !strings.Contains(plain, "safe ␛[2J") {
		t.Fatalf("table escape was not neutralized: %q", plain)
	}
}

func TestMarkdownWriterKeepsEscapedAndCodePipesInsideCells(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, true, 80)
	writer.BeginResponse()
	_, _ = writer.Write([]byte("| Plain | Code |\n| --- | --- |\n| one \\| two | `x|y` |\n"))
	writer.EndResponse()
	plain := ansiPattern.ReplaceAllString(output.String(), "")
	if !strings.Contains(plain, "│ one | two │ x|y  │") {
		t.Fatalf("cell pipes split columns: %q", plain)
	}
}

func TestMarkdownWriterPassesThroughWhenDisabled(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, false)
	writer.BeginResponse()
	input := "# heading\n**bold** and `code`"
	if _, err := writer.Write([]byte(input)); err != nil {
		t.Fatal(err)
	}
	writer.EndResponse()
	if output.String() != input {
		t.Fatalf("output = %q", output.String())
	}
}

func TestMarkdownWriterNeutralizesModelEscapeSequences(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, true)
	writer.BeginResponse()
	_, _ = writer.Write([]byte("safe \x1b[2J text"))
	writer.EndResponse()
	plain := ansiPattern.ReplaceAllString(output.String(), "")
	if plain != "• safe ␛[2J text" {
		t.Fatalf("plain output = %q", plain)
	}
}

func TestMarkdownWriterWrapsAtWordBoundaries(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, true, 12)
	writer.BeginResponse()
	_, _ = writer.Write([]byte("one two three four"))
	writer.EndResponse()
	plain := ansiPattern.ReplaceAllString(output.String(), "")
	if plain != "• one two\n  three four" {
		t.Fatalf("wrapped output = %q", plain)
	}
}

func TestMarkdownWriterWrapsWithoutColor(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, false, 7)
	writer.BeginResponse()
	_, _ = writer.Write([]byte("one two three"))
	writer.EndResponse()
	if got := output.String(); got != "• one\n  two\n  three" {
		t.Fatalf("wrapped output = %q", got)
	}
}

func TestMarkdownWriterKeepsCodeGuideOnWrappedRows(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, true, 10)
	writer.BeginResponse()
	_, _ = writer.Write([]byte("```txt\none two three\n```\n"))
	writer.EndResponse()
	plain := ansiPattern.ReplaceAllString(output.String(), "")
	if plain != "╭─ txt\n│ one two\n│ three\n╰─\n" {
		t.Fatalf("wrapped code block = %q", plain)
	}
}

func TestMarkdownWriterUsesASCIIGlyphs(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, true)
	writer.SetUnicode(false)
	writer.BeginResponse()
	_, _ = writer.Write([]byte("- item\n> quote\n```text\nvalue\n```\nsafe \x1b[2J"))
	writer.EndResponse()
	plain := ansiPattern.ReplaceAllString(output.String(), "")
	want := "- item\n| quote\n+- text\n| value\n+-\n* safe <ESC>[2J"
	if plain != want {
		t.Fatalf("ASCII output = %q, want %q", plain, want)
	}
}

func TestMarkdownWriterStylesThinkingGray(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, true, 80)
	writer.BeginResponse()
	writer.BeginThinking()
	_, _ = writer.Write([]byte("considering options"))
	writer.EndThinking()
	_, _ = writer.Write([]byte("**final answer**"))
	writer.EndResponse()

	if !strings.Contains(output.String(), gray+"considering options"+reset) {
		t.Fatalf("thinking was not gray: %q", output.String())
	}
	if !strings.Contains(output.String(), bold+"final answer"+reset) {
		t.Fatalf("final answer lost normal Markdown styling: %q", output.String())
	}
	plain := ansiPattern.ReplaceAllString(output.String(), "")
	if plain != "• considering options\n• final answer" {
		t.Fatalf("plain output = %q", plain)
	}
}

func TestMarkdownWriterAlignsStructuredThinking(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, true, 40)
	writer.BeginResponse()
	writer.BeginThinking()
	_, _ = writer.Write([]byte("Two things to look at:\n\n1. make print-config piped into python json.load failed because the command is echoed before its JSON output\n"))
	writer.EndThinking()

	plain := ansiPattern.ReplaceAllString(output.String(), "")
	want := "• Two things to look at:\n\n  1. make print-config piped into python\n     json.load failed because the\n     command is echoed before its JSON\n     output\n"
	if plain != want {
		t.Fatalf("thinking output = %q, want %q", plain, want)
	}
}

func TestMarkdownWriterKeepsThinkingCodeTreesFreeOfMarkers(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, true, 80)
	writer.BeginResponse()
	writer.BeginThinking()
	_, _ = writer.Write([]byte("I'll create a clean pipeline:\n```\nllm_training_pipeline/\n├── config/\n│   └── config.yaml\n└── README.md\n```\n"))
	writer.EndThinking()

	plain := ansiPattern.ReplaceAllString(output.String(), "")
	want := "• I'll create a clean pipeline:\n  ```\n  llm_training_pipeline/\n  ├── config/\n  │   └── config.yaml\n  └── README.md\n  ```\n"
	if plain != want {
		t.Fatalf("thinking tree output = %q, want %q", plain, want)
	}
}

func TestMarkdownWriterRendersColoredDiff(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, true, 80)
	writer.EnableDiffs()
	writer.WriteDiff("--- a/file.go\n+++ b/file.go\n@@ -1,1 +1,1 @@\n-old\n+new")
	got := output.String()
	for name, sequence := range map[string]string{
		"summary marker": cyan + "• ",
		"file name":      bold + "Edited file.go",
		"hunk":           cyan + "@@",
		"removal":        red + "-old",
		"addition":       green + "+new",
		"gutter":         dim + "│ ",
	} {
		if !strings.Contains(got, sequence) {
			t.Errorf("diff has no %s style: %q", name, got)
		}
	}
}

func TestMarkdownWriterSummarizesAddedFile(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, false, 80)
	writer.EnableDiffs()
	writer.WriteDiff("--- /dev/null\n+++ b/new.go\n@@ -0,0 +1,1 @@\n+package main")
	if got := output.String(); !strings.HasPrefix(got, "• Added new.go (+1 -0) · diff 1\n") {
		t.Fatalf("added-file summary = %q", got)
	}
}

func TestMarkdownWriterDoesNotRenderDiffUnlessEnabled(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, true, 80)
	writer.WriteDiff("+not shown")
	if output.Len() != 0 || writer.DiffEnabled() {
		t.Fatalf("disabled diff output = %q", output.String())
	}
}

func TestMarkdownWriterNeutralizesDiffEscapeSequences(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, true, 80)
	writer.EnableDiffs()
	writer.WriteDiff("+safe \x1b[2J\r\a")
	plain := ansiPattern.ReplaceAllString(output.String(), "")
	if plain != "• Edited file (+1 -0) · diff 1\n│ +safe ␛[2J<0x0D><0x07>\n╰─\n" {
		t.Fatalf("diff output = %q", plain)
	}
}

func TestMarkdownWriterLimitsAndBalancesDiffPreview(t *testing.T) {
	var lines []string
	lines = append(lines, "--- a/file.go", "+++ b/file.go", "@@ -1,12 +1,12 @@")
	for index := range 12 {
		lines = append(lines, fmt.Sprintf("-old %d", index))
	}
	for index := range 12 {
		lines = append(lines, fmt.Sprintf("+new %d", index))
	}
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, false, 80)
	writer.EnableDiffs()
	writer.WriteDiff(strings.Join(lines, "\n"))

	preview := strings.TrimSuffix(output.String(), "\n")
	if rows := strings.Count(preview, "\n") + 1; rows != maxDiffPreviewRows {
		t.Fatalf("preview rows = %d:\n%s", rows, preview)
	}
	for _, expected := range []string{"• Edited file.go (+12 -12) · diff 1", "│ -old 0", "│ -old 3", "│ +new 0", "│ +new 2", "╰─ /diff 1 to expand · 17 hidden"} {
		if !strings.Contains(preview, expected) {
			t.Errorf("preview missing %q:\n%s", expected, preview)
		}
	}
}

func TestDiffPreviewIgnoresTrailingNewline(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, false, 80)
	writer.EnableDiffs()
	writer.WriteDiff("--- a/file.go\n+++ b/file.go\n@@ -1 +1 @@\n-old\n+new\n")

	got := output.String()
	if strings.Contains(got, "│ \n") {
		t.Fatalf("preview includes a synthetic empty line: %q", got)
	}
	if rows := strings.Count(strings.TrimSuffix(got, "\n"), "\n") + 1; rows != 5 {
		t.Fatalf("preview rows = %d: %q", rows, got)
	}
}

func TestMarkdownWriterExpandsNumberedDiff(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, false, 80)
	writer.EnableDiffs()
	writer.WriteDiff("--- a/one\n+++ b/one\n-old\n+new")
	writer.WriteDiff("--- a/two\n+++ b/two\n-before\n+after")
	output.Reset()

	number, total, ok := writer.WriteStoredDiff(1)
	if !ok || number != 1 || total != 2 {
		t.Fatalf("expanded diff = number %d, total %d, ok %v", number, total, ok)
	}
	if got := output.String(); !strings.Contains(got, "• Edited one (+1 -1) · diff 1 · expanded\n") || !strings.Contains(got, "│ +new\n") || strings.Contains(got, "+after\n") {
		t.Fatalf("expanded output = %q", got)
	}
	output.Reset()
	if number, total, ok = writer.WriteStoredDiff(0); !ok || number != 2 || total != 2 || !strings.Contains(output.String(), "│ +after\n") {
		t.Fatalf("latest diff = number %d, total %d, ok %v, output %q", number, total, ok, output.String())
	}

	writer.ResetDiffs()
	if _, total, ok := writer.WriteStoredDiff(0); ok || total != 0 {
		t.Fatalf("diffs remained after reset: total %d, ok %v", total, ok)
	}
}

func TestWriteDiffCoalescesSameFileDiffs(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, false, 80)
	writer.EnableDiffs()
	writer.WriteDiff("--- a/one.go\n+++ b/one.go\n@@ -1 +1 @@\n-old\n+new")
	writer.WriteDiff("--- a/two.go\n+++ b/two.go\n@@ -1 +1 @@\n-before\n+after")
	// A later edit to one.go (after another file) joins diff 1 instead of
	// becoming a separate one-line diff 3.
	writer.WriteDiff("--- a/one.go\n+++ b/one.go\n@@ -2 +2 @@\n-older\n+newer")
	if strings.Contains(output.String(), "diff 3") {
		t.Fatalf("successive same-file edit created a new diff number: %q", output.String())
	}
	diffs := writer.StoredDiffs()
	if len(diffs) != 2 {
		t.Fatalf("stored diffs = %d, want 2 (one per file): %q", len(diffs), diffs)
	}
	if count := strings.Count(diffs[0], "--- a/one.go"); count != 1 {
		t.Fatalf("merged diff repeats the file header %d times:\n%s", count, diffs[0])
	}

	output.Reset()
	number, total, ok := writer.WriteStoredDiff(1)
	if !ok || number != 1 || total != 2 {
		t.Fatalf("expanded merged diff = number %d, total %d, ok %v", number, total, ok)
	}
	got := output.String()
	for _, expected := range []string{"• Edited one.go (+2 -2) · diff 1 · expanded", "│ +new\n", "│ +newer\n"} {
		if !strings.Contains(got, expected) {
			t.Errorf("expanded merged diff missing %q: %q", expected, got)
		}
	}
	if strings.Contains(got, "+after") {
		t.Fatalf("merged diff leaked another file's hunks: %q", got)
	}

	// Creating a file and then editing it stays a single Added diff.
	writer.ResetDiffs()
	writer.WriteDiff("--- /dev/null\n+++ b/new.go\n@@ -0,0 +1 @@\n+package main")
	writer.WriteDiff("--- a/new.go\n+++ b/new.go\n@@ -1 +1 @@\n-package main\n+package app")
	if diffs := writer.StoredDiffs(); len(diffs) != 1 {
		t.Fatalf("added-then-edited diffs = %d, want 1: %q", len(diffs), diffs)
	}
	output.Reset()
	writer.WriteStoredDiff(1)
	if got := output.String(); !strings.Contains(got, "• Added new.go") || !strings.Contains(got, "│ +package app") {
		t.Fatalf("added-then-edited merged diff = %q", got)
	}
}

func TestExpandedDiffWrapsWithGuide(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, false, 12)
	writer.EnableDiffs()
	writer.WriteDiff("--- a/file\n+++ b/file\n+abcdefghijklmnop")
	output.Reset()

	writer.WriteStoredDiff(1)
	got := output.String()
	if !strings.Contains(got, "│ +abcdefghi\n│ jklmnop\n") {
		t.Fatalf("wrapped expanded diff lost its guide: %q", got)
	}
}

func TestDiffPreviewStaysWithinRowsOnNarrowTerminal(t *testing.T) {
	var output bytes.Buffer
	writer := NewMarkdownWriter(&output, false, 1)
	writer.SetUnicode(false)
	writer.EnableDiffs()
	writer.WriteDiff(strings.Repeat("+very-long-line\n", 12))
	if rows := strings.Count(strings.TrimSuffix(output.String(), "\n"), "\n") + 1; rows != maxDiffPreviewRows {
		t.Fatalf("preview rows = %d: %q", rows, output.String())
	}
}

func TestRenderPromptInline(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		want     string
		styled   []string
		unstyled bool
	}{
		{
			name:   "inline code",
			input:  "run `go test` now",
			want:   "run go test now",
			styled: []string{cyan + "go test" + reset},
		},
		{
			name:   "underscores inside code span stay literal and styled",
			input:  "check `_xx_` and `foo_bar_baz`",
			want:   "check _xx_ and foo_bar_baz",
			styled: []string{cyan + "_xx_" + reset, cyan + "foo_bar_baz" + reset},
		},
		{
			name:     "underscores stay literal",
			input:    "fix _xx_, foo_bar_baz, and __init__",
			want:     "fix _xx_, foo_bar_baz, and __init__",
			unstyled: true,
		},
		{
			name:     "asterisks stay literal",
			input:    "a **bold** and *italic* word",
			want:     "a **bold** and *italic* word",
			unstyled: true,
		},
		{
			name:     "strikethrough stays literal",
			input:    "a ~~old~~ word",
			want:     "a ~~old~~ word",
			unstyled: true,
		},
		{
			name:     "link stays literal",
			input:    "[site](https://example.com)",
			want:     "[site](https://example.com)",
			unstyled: true,
		},
		{
			name:     "image stays literal",
			input:    "![alt](https://example.com/img.png)",
			want:     "![alt](https://example.com/img.png)",
			unstyled: true,
		},
		{
			name:     "unmatched delimiters stay literal",
			input:    "`code and *star",
			want:     "`code and *star",
			unstyled: true,
		},
		{
			name:     "empty and multi-backtick runs stay literal",
			input:    "use `` or ```foo``` here",
			want:     "use `` or ```foo``` here",
			unstyled: true,
		},
		{
			name:   "heading marker stays literal",
			input:  "# Title `x`",
			want:   "# Title x",
			styled: []string{cyan + "x" + reset},
		},
		{
			name:     "list marker and emphasis stay literal",
			input:    "- item **b**",
			want:     "- item **b**",
			unstyled: true,
		},
		{
			name:   "fenced block stays verbatim",
			input:  "```go\nx := `y` **z**\n```\nafter `code`",
			want:   "```go\nx := `y` **z**\n```\nafter code",
			styled: []string{cyan + "code" + reset},
		},
		{
			name:   "multiline keeps line breaks without prefixes",
			input:  "first `a`\nsecond **b**\nthird _c_",
			want:   "first a\nsecond **b**\nthird _c_",
			styled: []string{cyan + "a" + reset},
		},
		{
			name:   "crlf and cr normalize to line breaks",
			input:  "a `x`\r\nb **y**\rc",
			want:   "a x\nb **y**\nc",
			styled: []string{cyan + "x" + reset},
		},
		{
			name:     "escape byte sanitized with unicode",
			input:    "safe \x1b[2J text",
			want:     "safe ␛[2J text",
			unstyled: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := renderPromptInline(tc.input, true, true)
			if plain := ansiPattern.ReplaceAllString(got, ""); plain != tc.want {
				t.Fatalf("plain = %q, want %q", plain, tc.want)
			}
			if tc.unstyled && got != tc.want {
				t.Errorf("rendered %q added unexpected styling, want %q", got, tc.want)
			}
			for _, sequence := range tc.styled {
				if !strings.Contains(got, sequence) {
					t.Errorf("rendered %q missing style %q", got, sequence)
				}
			}
		})
	}

	t.Run("disabled returns input verbatim", func(t *testing.T) {
		input := "`code` **bold** [site](https://example.com)"
		if got := renderPromptInline(input, false, true); got != input {
			t.Fatalf("disabled = %q, want %q", got, input)
		}
	})

	t.Run("escape byte sanitized in ascii mode", func(t *testing.T) {
		got := renderPromptInline("safe \x1b[2J text", true, false)
		if plain := ansiPattern.ReplaceAllString(got, ""); plain != "safe <ESC>[2J text" {
			t.Fatalf("plain = %q, want %q", plain, "safe <ESC>[2J text")
		}
	})

	t.Run("code span recolors with theme prompt color", func(t *testing.T) {
		rendered := renderPromptInline("`x`", true, true)
		dracula, ok := qtheme.Lookup("dracula")
		if !ok {
			t.Fatal("dracula palette not found")
		}
		if got := qtheme.TransformANSI(rendered, dracula); !strings.Contains(got, "139;233;253") {
			t.Fatalf("themed code span = %q, want Dracula Prompt RGB 139;233;253", got)
		}
	})

	// With a base style, plain text after an inline span restores the prompt
	// style instead of falling back to the terminal default.
	t.Run("base style restores after spans", func(t *testing.T) {
		got := renderPromptInline("a `x` b", true, true, userPromptTextStyle)
		want := "a " + cyan + "x" + reset + userPromptTextStyle + " b"
		if got != want {
			t.Fatalf("rendered = %q, want %q", got, want)
		}
	})
}
