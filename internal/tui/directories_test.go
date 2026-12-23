package tui

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"qcode/internal/agent"
	"qcode/internal/control"
	"qcode/internal/llm"
	"qcode/internal/session"
	"qcode/internal/tools"
	"qcode/internal/trace"
)

type directoryInputRunner struct {
	*tools.Registry
	prompts []string
}

func (r *directoryInputRunner) Run(_ context.Context, line string) error {
	r.prompts = append(r.prompts, line)
	return nil
}

func TestDirectoryInputPreviewAndChat(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	root, api := filepath.Join(home, "app"), filepath.Join(home, "my  api")
	debug, demo := filepath.Join(root, "debug"), filepath.Join(root, "demo")
	for _, path := range []string{api, debug, demo} {
		if err := os.MkdirAll(path, 0755); err != nil {
			t.Fatal(err)
		}
	}
	registry, _ := tools.New(root)
	r := &directoryInputRunner{Registry: registry}
	out, err := os.CreateTemp(t.TempDir(), "terminal")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	u := New(nil, out, r, "provider", "model", root)
	u.view.width, u.view.height, u.view.unicode = 120, 30, true
	submit := func(line string) {
		t.Helper()
		if u.handleSubmittedLine(t.Context(), line) {
			t.Fatal("unexpected exit")
		}
	}
	check := func(want ...string) {
		t.Helper()
		if cwd, dirs := r.WorkingDirectories(); cwd != root || !slices.Equal(dirs, want) {
			t.Fatal(cwd, dirs, want)
		}
	}
	submit(`add this path: "~/my  api"`)
	submit("/dirs add ../my  api")
	submit("/dirs add missing")
	submit("/dirs remove 1")
	check(root, api)
	feedSessionKeys(u, "\x1b")
	submit("./de*")
	check(root, api)
	feedSessionKeys(u, "\r")
	submit("/dirs add de*")
	check(root, api, debug, demo)
	submit("/dirs")
	submit("show working dirs")
	submit("remove working dirs 2 and 1")
	check(root, api, debug, demo)
	submit("remove working dirs 2 and 3")
	check(root, demo)
	feedSessionKeys(u, "\r")
	submit("add working directories: ~/my  api and debug")
	check(root, demo, api, debug)
	submit("/dirs remove 3")
	check(root, demo, debug)
	submit("/dirs clear")
	check(root)
	feedSessionKeys(u, "\r")
	submit(`"../my  api"`)
	check(root, api)
	if len(r.prompts) != 0 || !remoteCommandRestricted("/dirs add ~/x") {
		t.Fatal(r.prompts)
	}
	output, _ := os.ReadFile(out.Name())
	if !strings.Contains(string(output), "Add 2 working directories?") || !strings.Contains(string(output), "Esc to cancel") {
		t.Fatal("missing preview", string(output))
	}
	history := strings.Join(u.view.display.Lines(), "\n")
	for _, want := range []string{"Added ~/my  api", "4 working directories", "Working directories (4)", "← active", "cancelled", "cannot remove the active directory"} {
		if !strings.Contains(history, want) {
			t.Fatalf("missing %q in %q", want, history)
		}
	}
	chat := []string{"What is this?", "add this path to README", "check ./demo please", "inspect\n./demo", "/unknown"}
	for _, line := range chat {
		submit(line)
	}
	if !slices.Equal(r.prompts, chat) {
		t.Fatal(r.prompts)
	}
	if err := os.WriteFile(filepath.Join(root, "photo.png"), []byte("\x89PNG\r\n\x1a\n"), 0600); err != nil {
		t.Fatal(err)
	}
	submit("photo.png")
	if len(u.inputController.draftImages(u.activeAgent)) != 1 || !slices.Equal(r.prompts, chat) {
		t.Fatal("image drop was intercepted")
	}
}

// A path followed by "into working dir" used to reach the model as a
// file-copy request. Exercise submission itself so a fallback cannot pass.
func TestAddPathToWorkingDirectoryStaysLocal(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	root := filepath.Join(home, "tmp", "net-lib")
	foo := filepath.Join(home, "tmp", "foo")
	backend := filepath.Join(home, "tmp", "simple-backend")
	spaced := filepath.Join(home, "tmp", "my backend")
	for _, path := range []string{root, foo, backend, spaced} {
		if err := os.MkdirAll(path, 0755); err != nil {
			t.Fatal(err)
		}
	}
	registry, err := tools.New(root)
	if err != nil {
		t.Fatal(err)
	}
	r := &directoryInputRunner{Registry: registry}
	u := New(nil, nil, r, "provider", "model", root)
	for _, tc := range []struct {
		line string
		want string
	}{
		{"add ~/tmp/simple-backend into working dir", backend},
		{"add this ../foo folder to my working directory list", foo},
		{`Could you add the "../my backend" directory to my working dirs?`, spaced},
		{"add this ../missing folder to my working directory list", ""},
		{"please add ../simple-backend to the working directory", backend},
		{"add this path: ~/tmp/simple-backend to my working dirs", backend},
		{`Could you add "~/tmp/my backend" as a working directory?`, spaced},
		{"add ~/tmp/missing into working dir", ""},
	} {
		r.ResetSession()
		u.handleSubmittedLine(t.Context(), tc.line)
		want := []string{root}
		if tc.want != "" {
			want = append(want, tc.want)
		}
		active, paths := r.WorkingDirectories()
		if len(r.prompts) != 0 || active != root || !slices.Equal(paths, want) {
			t.Fatalf("%q: prompts=%v, active=%s, dirs=%v, want %v", tc.line, r.prompts, active, paths, want)
		}
	}
	feedSessionKeys(u, "\r")
	u.handleSubmittedLine(t.Context(), "add ~/tmp/simple-* to working dirs")
	if _, paths := r.WorkingDirectories(); !slices.Equal(paths, []string{root, backend}) {
		t.Fatal("missing wildcard registration", paths)
	}
	chat := []string{"add logging to the working directory", "add a README to the working dir", "add ~/tmp/simple-backend to the README"}
	for _, line := range chat {
		u.handleSubmittedLine(t.Context(), line)
	}
	if !slices.Equal(r.prompts, chat) {
		t.Fatal(r.prompts)
	}
}

func TestWorkingDirectoryCountAndNarrowStatus(t *testing.T) {
	for _, unicode := range []bool{false, true} {
		for _, color := range []bool{false, true} {
			path := "~/long/path/to/服務/abcdefghijklmno"
			p := panelFields{workspace: path, workspaceSuffix: " +12"}
			for width := 13; width <= 64; width++ {
				row := p.statusRow(width, unicode, color)
				bar := statusBarWithDirectories("", "", path, " +12", width, unicode, color, false, []string{"model"}, magenta, blue)
				for _, line := range []string{row, bar} {
					if visibleWidth(line) > width || !strings.Contains(line, " +12") {
						t.Fatalf("width %d: %q", width, line)
					}
					if !unicode && strings.Contains(line, "…") {
						t.Fatal(line)
					}
				}
			}
		}
	}
}

func directoryTestHost(t *testing.T, root string, views AgentViewTarget) *control.Host {
	t.Helper()
	host := control.NewHost(t.Context(), 3)
	host.SetFactory(func(id, name, model string, main bool) (*agent.Agent, error) {
		r, err := tools.New(root)
		if err != nil {
			return nil, err
		}
		p := &directoryPresentationProvider{}
		views.AddAgentView(id, p.Name(), model)
		return agent.New(p, model, host.WrapToolset(id, r, main), trace.New(io.Discard, false), io.Discard, 4), nil
	})
	return host
}

func TestManagedDirectorySettingsAndLinkedResume(t *testing.T) {
	root, api, other := t.TempDir(), t.TempDir(), t.TempDir()
	dir := t.TempDir()
	store, err := session.Open(dir, root)
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.CreateTemp(t.TempDir(), "terminal")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	u := New(nil, out, nil, "test", "model", root)
	u.view.width = 440
	host := directoryTestHost(t, root, u)
	u.SetAgentManager(host)
	defer u.shutdownAgentManager()
	if _, err := host.CreateMain("model"); err != nil {
		t.Fatal(err)
	}
	if err := u.switchAgent("main"); err != nil {
		t.Fatal(err)
	}
	if err := u.EnableSessions(store, sessionsTestBuilders()); err != nil {
		t.Fatal(err)
	}
	catalog := session.NewCatalog(dir, nil, nil)
	u.SetSessionCatalog(catalog)
	u.handleSubmittedLine(t.Context(), "/dirs add "+api)
	id := saveCurrentSessionForTest(t, u)
	for _, path := range []string{root, api, other} {
		entries, err := catalog.ListForWorkspace(path, "")
		if err != nil || (path == other && len(entries) != 0) || (path != other && (len(entries) != 1 || entries[0].ID != id || entries[0].Linked != (path == api))) {
			t.Fatal(path, entries, err)
		}
	}
	if entries, err := catalog.List(); err != nil || len(entries) != 1 {
		t.Fatal("duplicate session in /sessions", entries, err)
	}
	for _, hidden := range []bool{false, true} {
		if hidden {
			u.SetStatuslineHidden([]string{"ws"})
		}
		remote := u.RemotePresentation()
		for _, bar := range []string{u.termView().StatusBar(), remote.StatusBar, remote.Views[0].StatusBar} {
			if strings.Contains(bar, root+" +1") == hidden {
				t.Fatal("inconsistent workspace segment", bar)
			}
		}
	}
	apiStore, _ := session.Open(dir, api)
	for _, cmd := range []string{"/resume", "/resume " + id} {
		v, _ := persistenceUI(t)
		v.root = api
		enableSessionsForTest(t, v, apiStore)
		v.SetSessionCatalog(catalog)
		if cmd == "/resume" {
			// Rename from the linked directory, then open the same snapshot.
			feedSessionKeys(v, "\t\rshared\r\r")
		}
		if !v.handleSubmittedLine(t.Context(), cmd) {
			t.Fatalf("%s did not hand off: %s", cmd, sessionsSystemOutput(v))
		}
		if target := v.TakeSessionSwitch(); target == nil || target.Workspace != root || target.id != id {
			t.Fatal("wrong target", target)
		}
		v.shutdownAgentManager()
	}
	if metadata, err := store.LoadMetadata(id); err != nil || metadata.Name != "shared" {
		t.Fatal("linked rename did not edit owner", metadata, err)
	}
	if entries, _ := apiStore.List(); len(entries) != 0 {
		t.Fatal("duplicate session", entries)
	}
	// Bulk actions in /resume apply to the local store only.
	v, _ := persistenceUI(t)
	v.root = api
	enableSessionsForTest(t, v, apiStore)
	v.SetSessionCatalog(catalog)
	saveCurrentSessionForTest(t, v)
	feedSessionKeys(v, "\x04"+arrowDownSequence+"\r")
	v.handleSubmittedLine(t.Context(), "/resume")
	v.shutdownAgentManager()
	if entries, err := apiStore.List(); err != nil || len(entries) != 0 {
		t.Fatal("bulk deletion retained local entries", entries, err)
	}
	snap, err := store.LoadForResume(id)
	if err != nil {
		t.Fatal(err)
	}
	var saved agent.SavedState
	if err := json.Unmarshal(snap.Agents[0].State, &saved); err != nil {
		t.Fatal(err)
	}
	resumed, _ := tools.New(root)
	if err := resumed.RestoreTools(saved.Tools); err != nil {
		t.Fatal(err)
	}
	if _, dirs := resumed.WorkingDirectories(); !slices.Equal(dirs, []string{root, api}) {
		t.Fatal(dirs)
	}
	u.handleSubmittedLine(t.Context(), "/new")
	saveCurrentSessionForTest(t, u)
	if entries, err := catalog.ListForWorkspace(api, ""); err != nil || len(entries) != 0 {
		t.Fatal("stale session registration after /new", entries, err)
	}
}

func TestResumeLegacyWorkingDirectoryFromPicker(t *testing.T) {
	for _, withCwd := range []bool{true, false} {
		dir, root := t.TempDir(), t.TempDir()
		store, err := session.Open(dir, root)
		if err != nil {
			t.Fatal(err)
		}
		snap, _ := store.New()
		want := snap.Workspace
		legacy := map[string]any{"Disabled": map[string]bool{"write": true}}
		if withCwd {
			want = t.TempDir()
			legacy["cwd"] = want
		}
		rawTools, _ := json.Marshal(legacy)
		state := agent.SavedState{
			Model: "model", Provider: "directory-presentation", MaxSteps: 4, Tools: rawTools,
			Messages: []agent.SavedMessage{
				{Message: llm.Message{Role: "system"}},
				{Message: llm.Message{Role: "user", Content: "legacy prompt"}},
			},
		}
		data, _ := json.Marshal(state)
		snap.Preview = "legacy prompt"
		snap.Agents = []session.SavedAgent{{
			Summary: session.Summary{ID: "main", Name: "main", Model: "model", Status: session.StatusCompleted},
			State:   data,
		}}
		if err := store.Save(snap); err != nil {
			t.Fatal(err)
		}
		// Exercise the old snapshot, then the same ID after a new-format save.
		for range 2 {
			u, _ := persistenceUI(t)
			u.root = root
			u.SetSessionCatalog(session.NewCatalog(dir, nil, nil))
			err = u.EnableSessions(store, SessionBuilders{Restore: func(views AgentViewTarget, snapshot session.Snapshot) (AgentController, error) {
				factory := control.SessionHostFactory(func(map[string]agent.SavedState) *control.Host {
					return directoryTestHost(t, u.root, views)
				})
				return factory.Restore(snapshot)
			}})
			if err != nil {
				t.Fatal(err)
			}

			feedSessionKeys(u, "legacy prompt\r\x03")
			if u.handleSubmittedLine(t.Context(), "/resume") || u.persistence.Current().ID != snap.ID {
				t.Fatalf("failed to resume legacy snapshot: %s", sessionsSystemOutput(u))
			}
			runner := u.runner.(*agent.Agent)
			active, paths := runner.WorkingDirectories()
			if active != want || !slices.Equal(paths, []string{want}) || runner.ToolEnabled("write") {
				t.Fatal("legacy settings lost", active, paths)
			}
			saveCurrentSessionForTest(t, u)
			u.shutdownAgentManager()
		}
	}
}

func TestTerminalDirectoryApproval(t *testing.T) {
	root, external := t.TempDir(), t.TempDir()
	registry, err := tools.NewWithOptions(root, tools.Options{Sandbox: true, BubblewrapPath: "/bin/true"})
	if err != nil {
		t.Fatal(err)
	}
	registry.SetDirectoryApprover(func(context.Context, string, string) (string, bool, error) {
		t.Fatal("local registration used the background approval queue")
		return "", false, nil
	})
	out, err := os.CreateTemp(t.TempDir(), "terminal")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	r := &directoryInputRunner{Registry: registry}
	u := New(nil, out, r, "test", "model", root)
	feedSessionKeys(u, "\rn\r")
	u.handleSubmittedLine(t.Context(), "/dirs add "+external)
	if _, paths := r.WorkingDirectories(); len(paths) != 1 {
		t.Fatal("denied registration changed directories", paths)
	}
	feedSessionKeys(u, "\ry\r")
	u.handleSubmittedLine(t.Context(), "/dirs add "+external)
	if _, paths := r.WorkingDirectories(); !slices.Equal(paths, []string{root, external}) {
		t.Fatal("approved registration failed", paths, sessionsSystemOutput(u))
	}
}

func TestModelDirectoryRegistrationNeedsTerminalConfirmation(t *testing.T) {
	root, extra := t.TempDir(), t.TempDir()
	out, err := os.CreateTemp(t.TempDir(), "terminal")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	u := New(nil, out, nil, "test", "model", root)
	host := directoryTestHost(t, root, u)
	u.SetAgentManager(host)
	defer u.shutdownAgentManager()
	if _, err := host.CreateMain("model"); err != nil {
		t.Fatal(err)
	}
	if err := u.switchAgent("main"); err != nil {
		t.Fatal(err)
	}
	r, err := tools.New(root)
	if err != nil {
		t.Fatal(err)
	}
	r.RegisterDirectoryAdditionTool(u.AgentDirectoryAdditionApprover("main"))
	args, _ := json.Marshal(map[string]string{"path": extra})
	call := llm.ToolCall{Name: "add_working_directory", Arguments: args}
	for _, answer := range []string{"", "n", "y"} {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		result := make(chan error, 1)
		go func() {
			_, err := r.Execute(ctx, call)
			result <- err
		}()
		// The prompt interrupts the composer before the UI handles it.
		for _, key := range []byte{ctrlU, '\r'} {
			select {
			case b := <-u.inputController.input.data:
				if b != key {
					t.Fatalf("unexpected composer key %q", b)
				}
			case <-ctx.Done():
				t.Fatal("terminal was not asked for confirmation")
			}
		}
		feedSessionKeys(u, answer+"\r")
		u.inputCtrl().HandlePendingApproval(ctx)
		err = <-result
		cancel()
		want := []string{root}
		if answer == "y" {
			want = append(want, extra)
		}
		if cwd, dirs := r.WorkingDirectories(); cwd != root || !slices.Equal(dirs, want) || (err == nil) != (answer == "y") {
			t.Fatalf("answer %q: cwd=%s, dirs=%v, err=%v", answer, cwd, dirs, err)
		}
	}
}
