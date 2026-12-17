package tui

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func TestSelectModelFiltersThenSelects(t *testing.T) {
	models := []string{"alpha-code", "beta-chat", "gamma-code"}
	input := strings.NewReader("code" + arrowDownSequence + "\r")
	var output bytes.Buffer

	selected, accepted, err := selectModel(input, &output, models, "alpha-code", 3, 80, false)
	if err != nil {
		t.Fatal(err)
	}
	if !accepted || selected != "gamma-code" {
		t.Fatalf("selection = %q, %v", selected, accepted)
	}
	if !strings.Contains(output.String(), "Select model | Matches: 2/3\nFilter: code") {
		t.Fatalf("selector did not show filtered count: %q", output.String())
	}
}

func TestSelectModelSearchHandlesLargeCatalog(t *testing.T) {
	models := make([]string, 500)
	for index := range models {
		models[index] = fmt.Sprintf("model-%03d", index)
	}
	var output bytes.Buffer
	selected, accepted, err := selectModel(strings.NewReader("model-499\r"), &output, models, "", 10, 80, false)
	if err != nil {
		t.Fatal(err)
	}
	if !accepted || selected != "model-499" {
		t.Fatalf("selection = %q, %v", selected, accepted)
	}
	if lines := strings.Count(output.String(), "\n"); lines > 130 {
		t.Fatalf("selector rendered %d lines for a 10-row viewport", lines)
	}
}

func TestSelectModelCanCancel(t *testing.T) {
	selected, accepted, err := selectModel(strings.NewReader(string([]byte{ctrlC})), &bytes.Buffer{}, []string{"one"}, "", 1, 80, false)
	if err != nil || accepted || selected != "" {
		t.Fatalf("selection = %q, %v, %v", selected, accepted, err)
	}
}

func TestSelectModelSupportsPageNavigation(t *testing.T) {
	models := make([]string, 30)
	for i := range models {
		models[i] = fmt.Sprintf("model-%02d", i)
	}
	var output bytes.Buffer
	selected, accepted, err := selectModel(strings.NewReader(selectorPageDown+"\r"), &output, models, "", 5, 80, false)
	if err != nil || !accepted || selected != "model-05" {
		t.Fatalf("selection = %q, accepted = %v, err = %v", selected, accepted, err)
	}
	if lines := strings.Count(output.String(), "\n"); lines != 16 {
		t.Fatalf("rendered lines = %d, want two bounded eight-row renders", lines)
	}
}

func TestSelectThinkingShowsOnlyThinkingLevels(t *testing.T) {
	var output bytes.Buffer
	selected, accepted, err := selectThinking(strings.NewReader(arrowDownSequence+"\r"), &output, []string{"low", "high"}, "low", 2, 80, false)
	if err != nil || !accepted || selected != "high" {
		t.Fatalf("selection = %q, accepted = %v, err = %v", selected, accepted, err)
	}
	if got := output.String(); !strings.Contains(got, "Select thinking level | Options: 2") || strings.Contains(got, "Filter:") {
		t.Fatalf("thinking selector output = %q", got)
	}
}

func TestSelectThinkingEscapeReturnsToParent(t *testing.T) {
	selected, accepted, back, err := selectThinkingWithBack(strings.NewReader("\x1b"), &bytes.Buffer{}, []string{"low", "high"}, "low", 2, 80, false)
	if err != nil || accepted || !back || selected != "" {
		t.Fatalf("selection = %q, accepted = %v, back = %v, err = %v", selected, accepted, back, err)
	}
}

func TestSelectModelBackPreservesQueryAndSelection(t *testing.T) {
	models := []string{"alpha-code", "beta-code", "gamma-chat"}
	var output bytes.Buffer
	// First Esc clears the filter; second Esc goes back with the cleared query.
	selected, result, query, err := selectModelWithQuery(&sessionPickerKeys{keys: []string{"c", "o", "d", "e", arrowDownSequence, "\x1b", "\x1b"}}, &output, models, "alpha-code", "", 3, 80, false)
	if err != nil || result != selectorBack || selected != "alpha-code" || query != "" {
		t.Fatalf("back result = %q, %v, query %q, err %v", selected, result, query, err)
	}

	selected, result, query, err = selectModelWithQuery(strings.NewReader("\r"), &output, models, selected, query, 3, 80, false)
	if err != nil || result != selectorAccepted || selected != "alpha-code" || query != "" {
		t.Fatalf("restored result = %q, %v, query %q, err %v", selected, result, query, err)
	}
}

func TestSelectModelEscapeClearsFilterFirst(t *testing.T) {
	models := []string{"alpha-code", "beta-code", "gamma-chat"}
	var output bytes.Buffer
	// Typing filters to two matches; Esc clears the filter and Enter then
	// accepts the first unfiltered model instead of leaving the selector.
	selected, result, query, err := selectModelWithQuery(&sessionPickerKeys{keys: []string{"c", "o", "d", "e", "\x1b", "\r"}}, &output, models, "alpha-code", "", 3, 80, false)
	if err != nil || result != selectorAccepted || selected != "alpha-code" || query != "" {
		t.Fatalf("escape-clear result = %q, %v, query %q, err %v", selected, result, query, err)
	}
}

func TestFilteredListKeepsNavigationInFooter(t *testing.T) {
	u, _ := layoutFixture(t)
	v := u.termView()
	v.width = 50
	v.BeginRawSelector()
	var body bytes.Buffer
	writer := selectorWriter{themeWriter: themeWriter{out: &body}, view: v}
	query := strings.Repeat("ab", 80)
	renderModelSelector(writer, []string{"model"}, nil, 0, 0, 1, v.width, query, false, "model", true)
	lines := strings.Split(body.String(), "\n")
	if len(lines) != 4 || lines[0] != "Select model | Matches: 0/1" || !strings.HasPrefix(lines[1], "Filter: ab") || visibleWidth(lines[1]) > v.width || strings.Contains(body.String(), "Esc") {
		t.Fatalf("filter layout = %q", body.String())
	}
	if got := listFooter(v.listActions, v.listLeaveHint, v.width); got != "Enter: select | Esc: clear filter | Ctrl+C: close" {
		t.Fatalf("filtered footer = %q", got)
	}
	renderModelSelector(writer, []string{"model"}, []int{0}, 0, 0, 1, v.width, "", false, "model", true)
	if v.listLeaveHint != selectorLeaveHint {
		t.Fatalf("cleared filter footer = %q", v.listLeaveHint)
	}
}

func TestSelectOptionWithDisabledSkipsUnselectable(t *testing.T) {
	options := []string{"alpha", "beta (Need Setup First)", "gamma"}
	disabled := map[string]bool{"beta (Need Setup First)": true}
	var output bytes.Buffer
	// From alpha, Down must skip disabled beta and land on gamma.
	selected, accepted, err := selectOptionWithDisabled(strings.NewReader(arrowDownSequence+"\r"), &output, options, disabled, "alpha", 3, 80, false, "provider", false)
	if err != nil || !accepted || selected != "gamma" {
		t.Fatalf("down skipped = %q, %v, %v", selected, accepted, err)
	}
	// Up from alpha wraps to gamma, skipping disabled.
	output.Reset()
	selected, accepted, err = selectOptionWithDisabled(strings.NewReader(arrowUpSequence+"\r"), &output, options, disabled, "alpha", 3, 80, false, "provider", false)
	if err != nil || !accepted || selected != "gamma" {
		t.Fatalf("up wrap = %q, %v, %v", selected, accepted, err)
	}
	// Enter on a fully disabled list is ignored; Esc then leaves.
	output.Reset()
	selected, result, err := selectOptionWithResultAndDisabled(strings.NewReader("\r\x1b"), &output, []string{"a (Need Setup First)"}, map[string]bool{"a (Need Setup First)": true}, "", 1, 80, false, "provider", false)
	if err != nil || result != selectorBack || selected != "" {
		t.Fatalf("disabled enter = %q, %v, %v", selected, result, err)
	}
	// Disabled rows render without the active highlight.
	output.Reset()
	line := renderModelLineWithDisabled(options, []int{0, 1, 2}, disabled, 1, false, 80, false)
	if !strings.Contains(line, "beta (Need Setup First)") {
		t.Fatalf("disabled line = %q", line)
	}
	// Disabled rows show grey when color is enabled.
	greyLine := renderModelLineWithDisabled(options, []int{0, 1, 2}, disabled, 1, false, 80, true)
	if !strings.Contains(greyLine, gray) || !strings.Contains(greyLine, "beta (Need Setup First)") {
		t.Fatalf("disabled grey line = %q", greyLine)
	}
	// Enabled selection keeps the active highlight, not grey.
	activeLine := renderModelLineWithDisabled(options, []int{0, 1, 2}, disabled, 2, true, 80, true)
	if strings.Contains(activeLine, gray) {
		t.Fatalf("enabled line should not be grey = %q", activeLine)
	}
}
