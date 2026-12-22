package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestAddWorkingDirectoryToolApproval(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	root, foo := filepath.Join(home, "app"), filepath.Join(home, "foo")
	for _, path := range []string{root, foo} {
		if err := os.Mkdir(path, 0755); err != nil {
			t.Fatal(err)
		}
	}
	r, err := NewWithOptions(root, Options{Sandbox: true, BubblewrapPath: "/bin/true"})
	if err != nil {
		t.Fatal(err)
	}
	const name = "add_working_directory"
	add := func(path string) (string, error) {
		return call(t, r, name, map[string]string{"path": path})
	}
	if _, err := add("../foo"); err == nil || slices.Contains(r.ToolNames(), name) {
		t.Fatal("unattended registry allows registration")
	}
	var register, grant bool
	var prompts []string
	r.RegisterDirectoryAdditionTool(func(_ context.Context, path string) (bool, error) {
		if path != foo {
			t.Fatal("unexpected registration prompt", path)
		}
		prompts = append(prompts, "register")
		return register, nil
	})
	r.SetDirectoryApprover(func(_ context.Context, requested, proposed string) (string, bool, error) {
		if requested != foo || proposed != foo {
			t.Fatal("unexpected sandbox prompt", requested, proposed)
		}
		prompts = append(prompts, "grant")
		return proposed, grant, nil
	})
	for _, path := range []string{"", "../missing", "../f*"} {
		if _, err := add(path); err == nil || len(prompts) != 0 {
			t.Fatal("invalid or wildcard tool path", path, err, prompts)
		}
	}
	for _, accept := range []bool{false, true} {
		register, prompts = accept, nil
		want := []string{"register"}
		if register {
			want = append(want, "grant")
		}
		if _, err := add("../foo"); err == nil || !slices.Equal(prompts, want) {
			t.Fatal(err, prompts)
		}
		if cwd, paths := r.WorkingDirectories(); cwd != root || !slices.Equal(paths, []string{root}) || r.isGranted(foo) {
			t.Fatal("denial changed state", cwd, paths)
		}
	}
	grant, prompts = true, nil
	if _, err := add("~/foo"); err != nil || !slices.Equal(prompts, []string{"register", "grant"}) {
		t.Fatal(err, prompts)
	}
	if cwd, paths := r.WorkingDirectories(); cwd != root || !slices.Equal(paths, []string{root, foo}) || !r.isGranted(foo) {
		t.Fatal("approved registration", cwd, paths)
	}
	if result, err := add(foo); err != nil || !strings.Contains(result, "already registered") || len(prompts) != 2 {
		t.Fatal("duplicate registration", result, err, prompts)
	}
}

func TestDirectoryRegistrations(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	root := filepath.Join(home, "app[1]")
	api, docs := filepath.Join(root, "dev api"), filepath.Join(root, "dev docs")
	for _, path := range []string{docs, api} {
		if err := os.MkdirAll(path, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "dev file"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(docs, filepath.Join(root, "dev alias")); err != nil {
			t.Fatal(err)
		}
	}
	r, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	check := func(active string, want ...string) {
		t.Helper()
		cwd, dirs := r.WorkingDirectories()
		if cwd != active || !slices.Equal(dirs, want) {
			t.Fatalf("got %s %v, want %s %v", cwd, dirs, active, want)
		}
		dirs[0] = "mutated copy"
	}
	check(root, root)
	for _, bad := range []string{"", "missing", "dev file", "missing*", "dev["} {
		if _, err := r.ExpandWorkingDirectories(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	if paths, err := r.ExpandWorkingDirectories("~"); err != nil || !slices.Equal(paths, []string{home}) {
		t.Fatal(paths, err)
	}
	paths, err := r.ExpandWorkingDirectories("de? [ad]*")
	if err != nil || !slices.Equal(paths, []string{api, docs}) {
		t.Fatal(paths, err)
	}
	commit, err := r.PrepareDirectoryAddition(t.Context(), paths, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(root, root)
	if err := commit(); err != nil {
		t.Fatal(err)
	}
	check(root, root, api, docs)
	if paths, err := r.ExpandWorkingDirectories("dev*"); err != nil || len(paths) != 0 {
		t.Fatal("duplicate registrations", paths, err)
	}
	for _, path := range []string{api, docs, home, api} {
		if _, err := r.ChangeWorkingDirectory(t.Context(), path); err != nil {
			t.Fatal(err)
		}
		if path == home {
			check(home, root, api, docs, home)
			if err := r.RemoveWorkingDirectories(4); err == nil {
				t.Fatal("removed temporary active directory")
			}
		} else {
			check(path, root, api, docs)
		}
	}
	for _, n := range []int{0, 2, 4} {
		if err := r.RemoveWorkingDirectories(n); err == nil {
			t.Fatal("unexpected removal", n)
		}
	}
	if err := r.RemoveWorkingDirectories(1); err != nil {
		t.Fatal(err)
	}
	check(api, api, docs)
	if err := r.RestoreTools(r.SaveTools()); err != nil {
		t.Fatal(err)
	}
	check(api, api, docs)
	if _, err := r.ChangeWorkingDirectory(t.Context(), home); err != nil {
		t.Fatal(err)
	}
	if err := r.ClearWorkingDirectories(); err != nil {
		t.Fatal(err)
	}
	check(home, home)
	if _, err := r.ChangeWorkingDirectory(t.Context(), docs); err != nil {
		t.Fatal(err)
	}
	check(docs, home, docs)
	r.ResetSession()
	check(root, root)
}

func TestDirectoryAdditionApprovalAndResume(t *testing.T) {
	root, api, docs := t.TempDir(), t.TempDir(), t.TempDir()
	r, err := NewWithOptions(root, Options{Sandbox: true, BubblewrapPath: "/bin/true"})
	if err != nil {
		t.Fatal(err)
	}
	r.SetDirectoryApprover(func(context.Context, string, string) (string, bool, error) {
		t.Fatal("called the model's approval queue")
		return "", false, nil
	})
	if _, err := r.ExpandWorkingDirectories(api); err != nil || r.isGranted(api) {
		t.Fatal("preview granted access", err)
	}
	allow := func(_ context.Context, _, path string) (string, bool, error) {
		return path, path == api, nil
	}
	if _, err := r.PrepareDirectoryAddition(t.Context(), []string{api, docs}, allow); err == nil || r.isGranted(api) {
		t.Fatal("denied match left a grant", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	commit, err := r.PrepareDirectoryAddition(ctx, []string{api}, allow)
	if err != nil || r.isGranted(api) {
		t.Fatal("preparation changed live grants", err)
	}
	cancel()
	if err := commit(); err != context.Canceled || r.isGranted(api) {
		t.Fatal(err)
	}
	commit, err = r.PrepareDirectoryAddition(t.Context(), []string{api}, allow)
	if err != nil {
		t.Fatal(err)
	}
	if err := commit(); err != nil || !r.isGranted(api) {
		t.Fatal(err)
	}
	var state savedTools
	if err := json.Unmarshal(r.SaveTools(), &state); err != nil {
		t.Fatal(err)
	}
	state.Directories = append(state.Directories, api, docs, filepath.Join(root, "missing"))
	encoded, _ := json.Marshal(state)
	if err := r.RestoreTools(encoded); err != nil {
		t.Fatal(err)
	}
	if _, paths := r.WorkingDirectories(); !slices.Equal(paths, []string{root, api}) || len(r.RestoreWarnings()) != 2 {
		t.Fatal(paths, r.RestoreWarnings())
	}
	if err := r.ClearWorkingDirectories(); err != nil || !r.isGranted(api) {
		t.Fatal("clearing directories changed grants", err)
	}
	if err := r.RestoreToolSelections(encoded); err != nil || r.isGranted(api) {
		t.Fatal(err)
	}
	if _, paths := r.WorkingDirectories(); !slices.Equal(paths, []string{root}) {
		t.Fatal(paths)
	}
}
