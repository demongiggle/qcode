package tui

import (
	"bytes"
	"strings"
	"testing"
)

func TestChatGPTProviderStatusLabel(t *testing.T) {
	for _, provider := range []string{"chatgpt", "ChatGPT"} {
		got := statusBarWithStatuslineHidden(provider, "gpt", "~/code", 120, true, false, false, nil, magenta, blue)
		if !strings.Contains(got, "ChatGPT") {
			t.Fatalf("status bar = %q, want ChatGPT provider label", got)
		}
	}
}

func TestProviderDisplayNames(t *testing.T) {
	for _, tc := range []struct{ id, want string }{
		{"Ollama", "Ollama"}, {"openai", "OpenAI"}, {"opencode-go", "OpenCode Go"}, {"chatgpt", "ChatGPT"},
		{"custom-provider", "custom-provider"},
	} {
		if got := providerDisplayName(tc.id); got != tc.want {
			t.Errorf("providerDisplayName(%q) = %q, want %q", tc.id, got, tc.want)
		}
	}
}

func TestStatusSeparatorGlyphs(t *testing.T) {
	if got := statusSeparator(true); got != " · " {
		t.Fatalf("unicode separator = %q, want %q", got, " · ")
	}
	if got := statusSeparator(false); got != " . " {
		t.Fatalf("ascii separator = %q, want %q", got, " . ")
	}
	if visibleWidth(statusSeparator(true)) != 3 || visibleWidth(statusSeparator(false)) != 3 {
		t.Fatalf("separator widths = %d/%d, want 3/3", visibleWidth(statusSeparator(true)), visibleWidth(statusSeparator(false)))
	}
}

func TestStatuslineTwoLineAlignment(t *testing.T) {
	// Overflow wraps to a second left-aligned line: high priority first,
	// remainder second, each fitting its own width.
	got := statusBar("Ollama", "qwen", "/w", 40, true, false, "73% left", "I:1 O:2", "2/32")
	lines := strings.Split(got, "\n")
	if len(lines) != 2 {
		t.Fatalf("want two lines, got %q", got)
	}
	for _, line := range lines {
		if visibleWidth(line) > 40 {
			t.Fatalf("line width = %d: %q", visibleWidth(line), line)
		}
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "  ") {
			t.Fatalf("line not left-aligned: %q", line)
		}
	}
	if !strings.Contains(lines[0], "Ollama") || !strings.Contains(lines[1], "[TOK I:1 O:2]") {
		t.Fatalf("priority split wrong: %q", got)
	}
}

func TestStatuslineHiddenFiltering(t *testing.T) {
	full := statusBarWithStatuslineHidden("Ollama", "qwen", "~/code", 120, true, false, false, nil, magenta, blue, "73% left", "I:1 O:2", "2/32", "PLAN", "high")
	for _, want := range []string{"Ollama", "[MODEL qwen]", "[CTX 73% left]", "[WS ~/code]", "[TOK I:1 O:2]", "[STEP 2/32]", "[MODE PLAN]", "[THINK high]"} {
		if !strings.Contains(full, want) {
			t.Fatalf("full bar missing %q: %q", want, full)
		}
	}
	hidden := statusBarWithStatuslineHidden("Ollama", "qwen", "~/code", 120, true, false, false, []string{"tok", "think"}, magenta, blue, "73% left", "I:1 O:2", "2/32", "PLAN", "high")
	if strings.Contains(hidden, "[TOK ") || strings.Contains(hidden, "[THINK ") {
		t.Fatalf("hidden segments remain: %q", hidden)
	}
	if !strings.Contains(hidden, "[STEP 2/32]") || !strings.Contains(hidden, "[CTX 73% left]") {
		t.Fatalf("visible segments missing: %q", hidden)
	}
	// The model toggle controls the combined provider prefix and MODEL unit.
	modelHidden := statusBarWithStatuslineHidden("Ollama", "qwen", "~/code", 120, true, false, false, []string{"model"}, magenta, blue, "73% left")
	if strings.Contains(modelHidden, "Ollama") || strings.Contains(modelHidden, "[MODEL ") {
		t.Fatalf("model unit remains: %q", modelHidden)
	}
}

func TestStatuslinePriorityDropsTokBeforeStep(t *testing.T) {
	// Even two lines can overflow: TOK (lowest) drops before STEP.
	got := statusBarWithStatuslineHidden("Ollama", "qwen", "/w", 30, true, false, false, nil, magenta, blue, "73% left", "I:1 O:2", "2/32")
	lines := strings.Split(got, "\n")
	if len(lines) != 2 {
		t.Fatalf("priority order wrong, want two lines: %q", got)
	}
	for _, line := range lines {
		if visibleWidth(line) > 30 {
			t.Fatalf("width = %d: %q", visibleWidth(line), got)
		}
		if strings.HasPrefix(line, " ") {
			t.Fatalf("line not left-aligned: %q", line)
		}
	}
	if !strings.Contains(got, "[STEP 2/32]") || strings.Contains(got, "[TOK ") {
		t.Fatalf("priority order wrong: %q", got)
	}
}

func TestStatuslineShortensInteractiveBeforeDropping(t *testing.T) {
	wide := statusBarWithStatuslineHidden("Ollama", "qwen", "~/code", 200, true, false, false, nil, magenta, blue, "73% left", "I:1 O:2", "", "INTERACTIVE")
	if !strings.Contains(wide, "[MODE INTERACTIVE]") {
		t.Fatalf("wide bar should keep full label: %q", wide)
	}
	// At 36 columns even two lines overflow with the full label, so the
	// fitter squeezes INTERACTIVE to INT (dropping TOK if needed).
	const narrowWidth = 36
	got := statusBarWithStatuslineHidden("Ollama", "qwen", "~/code", narrowWidth, true, false, false, nil, magenta, blue, "73% left", "I:1 O:2", "", "INTERACTIVE")
	lines := strings.Split(got, "\n")
	for _, line := range lines {
		if visibleWidth(line) > narrowWidth {
			t.Fatalf("mode not shortened: %q width=%d want<=%d", got, visibleWidth(line), narrowWidth)
		}
		if strings.HasPrefix(line, " ") {
			t.Fatalf("line not left-aligned: %q", line)
		}
	}
	if !strings.Contains(got, "[MODE INT]") || strings.Contains(got, "INTERACTIVE") {
		t.Fatalf("mode not shortened: %q", got)
	}
}

func TestStatuslineCommandShowHideReset(t *testing.T) {
	var output bytes.Buffer
	u := &UI{runtimePreferences: (&runtimePreferenceRecorder{}).writers(), view: TerminalView{display: newHistoryWriter(&output)}}
	u.SetStatuslineHidden(nil)

	u.handleStatuslineCommand([]string{"/statusline", "tok", "off"})
	if got := u.StatuslineHidden(); len(got) != 1 || got[0] != "tok" {
		t.Fatalf("hidden = %q", got)
	}
	bar := statusBarWithStatuslineHidden("Ollama", "qwen", "~/code", 120, true, false, false, u.StatuslineHidden(), magenta, blue, "73% left", "I:1 O:2")
	if strings.Contains(bar, "[TOK ") {
		t.Fatalf("tok remains: %q", bar)
	}

	u.handleStatuslineCommand([]string{"/statusline", "show", "tok"})
	if len(u.StatuslineHidden()) != 0 {
		t.Fatalf("hidden after show = %q", u.StatuslineHidden())
	}

	u.handleStatuslineCommand([]string{"/statusline", "hide", "ctx, step"})
	hidden := statusHiddenSet(u.StatuslineHidden())
	if !hidden["ctx"] || !hidden["step"] {
		t.Fatalf("hidden after hide = %q", u.StatuslineHidden())
	}

	u.handleStatuslineCommand([]string{"/statusline", "reset"})
	if len(u.StatuslineHidden()) != 0 {
		t.Fatalf("hidden after reset = %q", u.StatuslineHidden())
	}

	u.handleStatuslineCommand([]string{"/statusline", "bogus", "off"})
	if len(u.StatuslineHidden()) != 0 {
		t.Fatalf("unknown segment changed hidden = %q", u.StatuslineHidden())
	}
	output.Reset()
	u.handleStatuslineCommand([]string{"/statusline", "show"})
	if !strings.Contains(output.String(), "Statusline hidden") {
		t.Fatalf("show output = %q", output.String())
	}
}

func TestStatuslinePreferenceMainTabOnly(t *testing.T) {
	recorder := &runtimePreferenceRecorder{}
	u := &UI{manager: &preferenceAgentController{}, activeAgent: "agent-1", runtimePreferences: recorder.writers(), view: TerminalView{display: newHistoryWriter(&bytes.Buffer{})}}
	u.applyStatuslineHidden([]string{"tok"})
	if recorder.statusCalls != 0 {
		t.Fatalf("child tab persisted statusline: %+v", recorder)
	}
	u.activeAgent = "main"
	u.applyStatuslineHidden([]string{"tok"})
	if recorder.statusCalls != 1 || len(recorder.hidden) != 1 || recorder.hidden[0] != "tok" {
		t.Fatalf("main tab persistence = %+v", recorder)
	}
}

func TestFixedLayoutSeparatesModelAndMetricsAtNarrowWidths(t *testing.T) {
	u, _ := layoutFixture(t)
	u.provider, u.model, u.root = "Ollama", "qwen", "/w"
	u.view.width, u.view.height = 40, 24
	u.termView().RenderInput(inputPrompt, "", 0)
	first, second := u.view.inputScreenRows[u.view.height-1], u.view.inputScreenRows[u.view.height]
	if first == "" || second == "" {
		t.Fatalf("want two status rows, got %q and %q", first, second)
	}
	for _, line := range []string{first, second} {
		if visibleWidth(line) > u.view.width {
			t.Fatalf("status row width = %d: %q", visibleWidth(line), line)
		}
		if strings.HasPrefix(line, " ") {
			t.Fatalf("status row not left-aligned: %q", line)
		}
	}
	if !strings.HasSuffix(first, "qwen") || !strings.Contains(second, "Ollama") || !strings.Contains(second, "TOK unknown") {
		t.Fatalf("priority split wrong: %q | %q", first, second)
	}
	// Single-line widths keep a single status row.
	wide, _ := layoutFixture(t)
	wide.provider, wide.model, wide.root = "Ollama", "qwen", "/w"
	wide.view.width, wide.view.height = 120, 24
	wide.termView().RenderInput(inputPrompt, "", 0)
	if wide.view.inputScreenRows[wide.view.height] == "" {
		t.Fatal("want a status row")
	}
}

func TestStatuslinePreservesLongWorkspaceTail(t *testing.T) {
	const root = "/home/user/source/parent-folder-with-long-name/qcode"
	for _, test := range []struct {
		name    string
		width   int
		color   bool
		unicode bool
	}{
		{"plain", 64, false, true},
		{"colored", 68, true, true},
		{"ascii", 68, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			bar := statusBar("Ollama", "qwen", root, test.width, test.unicode, test.color, "73% left", "I:1 O:2")
			lines := strings.Split(bar, "\n")
			if len(lines) != 2 {
				t.Fatalf("want two status rows: %q", bar)
			}
			for _, line := range lines {
				if visibleWidth(line) > test.width {
					t.Fatalf("row exceeds width: %q", line)
				}
			}
			for _, text := range []string{"parent-folder-with-long-name/qcode", "MODEL", "qwen", "CTX", "73% left", "TOK", "I:1 O:2"} {
				if !strings.Contains(bar, text) {
					t.Fatalf("status bar lost %q: %q", text, bar)
				}
			}
		})
	}
}

func TestStatuslineMovesWorkspaceToSecondRow(t *testing.T) {
	bar := statusBar("Ollama", "qwen", "/home/user/source/parent-folder-with-long-name/qcode", 48, true, false)
	lines := strings.Split(bar, "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "[MODEL qwen]") || !strings.Contains(lines[1], "parent-folder-with-long-name/qcode]") {
		t.Fatalf("want model and complete workspace tail on separate rows: %q", bar)
	}
	for _, line := range lines {
		if visibleWidth(line) > 48 {
			t.Fatalf("row exceeds width: %q", line)
		}
	}
}

func TestStatuslineWorkspaceTinyRowFallbackAndHidden(t *testing.T) {
	const root = "/home/user/very-long-parent/very-long-project"
	bar := statusBarWithStatuslineHidden("Ollama", "qwen", root, 18, true, false, false, []string{"model"}, magenta, blue)
	if !strings.Contains(bar, "[WS ") || !strings.Contains(bar, "…") || visibleWidth(bar) > 18 {
		t.Fatalf("want WS shortened to fit a tiny row: %q", bar)
	}
	hidden := statusBarWithStatuslineHidden("Ollama", "qwen", root, 80, true, false, false, []string{"ws"}, magenta, blue)
	if strings.Contains(hidden, "[WS ") || strings.Contains(hidden, "very-long-project") {
		t.Fatalf("hidden workspace is visible: %q", hidden)
	}
	web := statusBarWithRemoteColors("Ollama", "qwen", root, 100, true, true, false, webStatusModelColor, webStatusWorkspaceColor)
	if !strings.Contains(web, root) || !strings.Contains(web, webStatusWorkspaceColor) {
		t.Fatalf("browser formatter lost full workspace or styling: %q", web)
	}
}

func TestStatuslinePreservesHomeRelativeWorkspace(t *testing.T) {
	for _, test := range []struct {
		root    string
		width   int
		unicode bool
		want    string
	}{
		{"~/work/foo", 33, true, "~/work/foo"},
		{"~/source/company/work/foo", 37, true, "~/…/work/foo"},
		{"~/source/company/work/foo", 39, false, "~/.../work/foo"},
	} {
		bar := statusBar("Ollama", "qwen", test.root, test.width, test.unicode, false)
		if !strings.Contains(bar, "[WS "+test.want+"]") || !strings.Contains(bar, "[MODEL qwen]") {
			t.Fatalf("want home-relative workspace %q and model: %q", test.want, bar)
		}
		for _, line := range strings.Split(bar, "\n") {
			if visibleWidth(line) > test.width {
				t.Fatalf("status row exceeds width: %q", line)
			}
		}
	}
}

func TestStatuslineClipsWorkspaceNameWithoutChangingParent(t *testing.T) {
	const root = "~/workspace/this-folder-is-very-very-long"
	bar := statusBarWithStatuslineHidden("Ollama", "qwen", root, 30, true, false, false, []string{"model"}, magenta, blue)
	if bar != "[WS ~/workspace/this-folder-…]" {
		t.Fatalf("workspace parent must remain intact when clipping the name: %q", bar)
	}
	bar = statusBarWithStatuslineHidden("Ollama", "qwen", root, 18, true, false, false, []string{"model"}, magenta, blue)
	if bar != "[WS ~/…/this-fol…]" {
		t.Fatalf("omitted parent must be marked explicitly: %q", bar)
	}
}

func TestStatuslineTokenTotalFitsWrappedRow(t *testing.T) {
	for _, color := range []bool{false, true} {
		for _, unicode := range []bool{false, true} {
			total := interfaceGlyph(unicode, "Σ:150", "T:150")
			for _, width := range []int{48, 19} {
				bar := statusBar("Ollama", "qwen", "/w", width, unicode, color, "73% left", "I:120 O:30 "+total)
				if width == 19 {
					bar = statusBarWithStatuslineHidden("p", "m", "/w", width, unicode, color, false, []string{"ws", "ctx"}, magenta, blue, "73% left", "I:120 O:30 "+total)
				}
				lines := strings.Split(bar, "\n")
				if len(lines) != 2 {
					t.Fatalf("want wrapped status: %q", bar)
				}
				if !strings.Contains(lines[1], "TOK") || !strings.Contains(lines[1], "I:120 O:30") {
					t.Fatalf("want tokens on second row: %q", bar)
				}
				if strings.Contains(bar, total) != (width == 48) {
					t.Fatalf("total should depend on available row space (width %d): %q", width, bar)
				}
				for _, line := range lines {
					if visibleWidth(line) > width {
						t.Fatalf("row exceeds width %d: %q", width, line)
					}
				}
			}
		}
	}
}

func TestStatuslineShortensWorkspaceAtEightyPercentWidth(t *testing.T) {
	tests := []struct {
		name      string
		root      string
		unicode   bool
		underW    int
		atW       int
		wantShort string
	}{
		{
			name:      "non-home unicode",
			root:      "/usr/local/xxx/yyy/zzz/uuu/vvv",
			unicode:   true,
			underW:    112, // full width 89 <= 89 (80%)
			atW:       111, // full width 89 > 88 (80%)
			wantShort: "/…/uuu/vvv",
		},
		{
			name:      "non-home ascii",
			root:      "/usr/local/xxx/yyy/zzz/uuu/vvv",
			unicode:   false,
			underW:    112,
			atW:       111,
			wantShort: "/.../uuu/vvv",
		},
		{
			name:      "home unicode",
			root:      "~/workspace/company/projects/qcode",
			unicode:   true,
			underW:    117, // full width 93 <= 93 (80%)
			atW:       116, // full width 93 > 92 (80%)
			wantShort: "~/…/projects/qcode",
		},
		{
			name:      "home ascii",
			root:      "~/workspace/company/projects/qcode",
			unicode:   false,
			underW:    117,
			atW:       116,
			wantShort: "~/.../projects/qcode",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			under := statusBar("Ollama", "qwen", tc.root, tc.underW, tc.unicode, false, "73% left", "I:1.2K O:340")
			if strings.Contains(under, "\n") || !strings.Contains(under, "[WS "+tc.root+"]") {
				t.Fatalf("under 80%% should keep full path on one line: %q", under)
			}
			at := statusBar("Ollama", "qwen", tc.root, tc.atW, tc.unicode, false, "73% left", "I:1.2K O:340")
			if strings.Contains(at, "\n") || !strings.Contains(at, "[WS "+tc.wantShort+"]") {
				t.Fatalf("at 80%% should shorten path to %q on one line: %q", tc.wantShort, at)
			}
		})
	}
}
