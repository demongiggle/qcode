package agent

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestFormatSearchLocation(t *testing.T) {
	qcode := filepath.Clean("/home/gigo/workspace/qcode")
	shared := filepath.Clean("/home/gigo/workspace/shared-lib")
	api := filepath.Clean("/home/gigo/workspace/api")
	web := filepath.Clean("/home/gigo/workspace/web")
	appASrc := filepath.Clean("/home/gigo/app-a/src")
	appBSrc := filepath.Clean("/home/gigo/app-b/src")

	tests := []struct {
		name  string
		path  string
		scope activityScope
		want  string
	}{
		{
			name:  "no scope falls back to workspace",
			path:  "",
			scope: activityScope{},
			want:  "workspace",
		},
		{
			name:  "single dir empty path uses basename",
			path:  "",
			scope: activityScope{cwd: qcode, dirs: []string{qcode}},
			want:  "qcode",
		},
		{
			name:  "single dir dot uses basename",
			path:  ".",
			scope: activityScope{cwd: qcode, dirs: []string{qcode}},
			want:  "qcode",
		},
		{
			name:  "single dir relative stays short",
			path:  "internal/tui",
			scope: activityScope{cwd: qcode, dirs: []string{qcode}},
			want:  "internal/tui",
		},
		{
			name:  "multi dir empty path lists all registered short names",
			path:  "",
			scope: activityScope{cwd: qcode, dirs: []string{qcode, shared}},
			want:  "qcode, shared-lib",
		},
		{
			name:  "multi dir dot shows active dir only",
			path:  ".",
			scope: activityScope{cwd: qcode, dirs: []string{qcode, shared}},
			want:  "qcode",
		},
		{
			name:  "multi dir relative prefixes active dir",
			path:  "internal/agent",
			scope: activityScope{cwd: qcode, dirs: []string{qcode, shared}},
			want:  "qcode/internal/agent",
		},
		{
			name:  "multi dir sibling via dot-dot resolves to registered label",
			path:  "../shared-lib/pkg/auth",
			scope: activityScope{cwd: qcode, dirs: []string{qcode, shared}},
			want:  "shared-lib/pkg/auth",
		},
		{
			name:  "multi dir absolute path inside second root compacts",
			path:  "/home/gigo/workspace/shared-lib/pkg/a/b/c/d/handlers",
			scope: activityScope{cwd: qcode, dirs: []string{qcode, shared}},
			want:  "shared-lib/…/d/handlers",
		},
		{
			name:  "multi dir colliding basenames disambiguate parent segment",
			path:  "",
			scope: activityScope{cwd: appASrc, dirs: []string{appASrc, appBSrc}},
			want:  "app-a/src, app-b/src",
		},
		{
			name:  "multi dir collision dot shows disambiguated active dir",
			path:  ".",
			scope: activityScope{cwd: appASrc, dirs: []string{appASrc, appBSrc}},
			want:  "app-a/src",
		},
		{
			name:  "four registered dirs summarize overflow",
			path:  "",
			scope: activityScope{cwd: qcode, dirs: []string{qcode, shared, api, web}},
			want:  "qcode, shared-lib, api (+1)",
		},
		{
			name:  "long external absolute path compacts tail",
			path:  "/opt/very/deep/nested/folder/project/internal/handlers",
			scope: activityScope{cwd: qcode, dirs: []string{qcode}},
			want:  "…/internal/handlers",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := formatSearchLocation(tc.path, tc.scope)
			if got != tc.want {
				t.Fatalf("formatSearchLocation(%q) = %q, want %q", tc.path, got, tc.want)
			}
			if strings.Contains(got, "/home/gigo/workspace/") {
				t.Fatalf("location leaked long root path: %q", got)
			}
		})
	}
}

func TestSearchAndListActivityWithMultiDirScope(t *testing.T) {
	qcode := filepath.Clean("/home/gigo/workspace/qcode")
	shared := filepath.Clean("/home/gigo/workspace/shared-lib")
	scope := activityScope{cwd: qcode, dirs: []string{qcode, shared}}

	searchAll := toolActivityWithContext(activityCall("search", `{"pattern":"EndAction"}`), false, "", scope)
	if searchAll.Start != `Searching qcode, shared-lib for "EndAction"` {
		t.Fatalf("searchAll.Start = %q", searchAll.Start)
	}

	searchActive := toolActivityWithContext(activityCall("search", `{"path":".","pattern":"EndAction"}`), false, "", scope)
	if searchActive.Start != `Searching qcode for "EndAction"` {
		t.Fatalf("searchActive.Start = %q", searchActive.Start)
	}

	listAll := toolActivityWithContext(activityCall("list", `{}`), false, "", scope)
	if listAll.Start != "Listing qcode, shared-lib" || listAll.Completed != "Listed qcode, shared-lib" {
		t.Fatalf("listAll = %+v", listAll)
	}

	listSingle := toolActivityWithContext(activityCall("list", `{}`), false, "", activityScope{cwd: qcode, dirs: []string{qcode}})
	if listSingle.Start != "Listing ." || listSingle.Completed != "Listed ." {
		t.Fatalf("listSingle = %+v", listSingle)
	}
}
