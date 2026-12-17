package tools

import (
	"strings"
	"testing"
)

func refs(t *testing.T, r *Registry) []string {
	s := pairedRead(t, r, "read", `{"path":"f","anchors":true}`)
	var ids []string
	for _, line := range strings.Split(strings.TrimSuffix(s, "\n"), "\n") {
		id, _, ok := strings.Cut(line, "\t")
		if !ok {
			t.Fatal(s)
		}
		ids = append(ids, id)
	}
	return ids
}
func TestAnchorRange(t *testing.T) {
	r, root := editRegistry(t)
	writeFile(t, root, "f", "same\r\nmiddle\r\nsame\r\nlast")
	ids := refs(t, r)
	s := pairedRead(t, r, "read", `{"path":"f","anchors":true,"offset":3,"limit":1}`)
	if !strings.HasPrefix(s, ids[2]+"\tsame\n") {
		t.Fatal(s)
	}
	res, err := editDetailed(t, r, map[string]any{"path": "f", "anchors": true, "old_text": ids[1] + ".." + ids[2], "new_text": "changed\nagain", "additional_edits": []map[string]string{{"old_text": ids[3], "new_text": "end"}}})
	if err != nil || res.Diff == "" || len(res.ChangedFiles) != 1 {
		t.Fatal(err, res)
	}
	if s := readFile(t, root, "f"); s != "same\r\nchanged\r\nagain\r\nend" {
		t.Fatal(s)
	}
	_, err = editDetailed(t, r, map[string]any{"path": "f", "anchors": true, "old_text": ids[0], "new_text": ""})
	if err != nil || readFile(t, root, "f") != "changed\r\nagain\r\nend" {
		t.Fatal(err)
	}
}
func TestStaleAnchorRejected(t *testing.T) {
	r, root := editRegistry(t)
	original := "a\nb\nc\n"
	writeFile(t, root, "f", original)
	ids := refs(t, r)
	for _, tc := range []struct {
		path, src, ref, extra string
		all                   bool
	}{
		{"f", "a\nother\nc\n", ids[0] + ".." + ids[2], "", false},
		{"g", original, ids[0], "", false},
		{"f", original, ids[2] + ".." + ids[1], "", false},
		{"f", original, ids[0] + ".." + ids[2], ids[1], false},
		{"f", original, ids[0], "9#00000000000000000000", false},
		{"f", original, ids[1], "", true},
		{"f", original, "a", "", false},
	} {
		writeFile(t, root, tc.path, tc.src)
		a := map[string]any{"path": tc.path, "anchors": true, "old_text": tc.ref, "new_text": "x", "replace_all": tc.all}
		if tc.extra != "" {
			a["additional_edits"] = []map[string]string{{"old_text": tc.extra, "new_text": "y"}}
		}
		res, err := editDetailed(t, r, a)
		if err == nil || res.Diff != "" || readFile(t, root, tc.path) != tc.src {
			t.Fatal(tc, res, err)
		}
	}
}
