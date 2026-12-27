package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommandLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(path, []byte(`{"Z.example.":false}`), 0640); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		args []string
		code int
		out  string
		info string
	}{
		{[]string{"list"}, 0, "z.example\tdisabled\n", ""},
		{[]string{"add", "A.example."}, 0, "", "Browser reload required"},
		{[]string{"disable", "a.example"}, 0, "", "Browser reload required"},
		{[]string{"disable", "A.example"}, 0, "", "already disabled"},
		{[]string{"add", "a.example"}, 1, "", "already saved"},
		{[]string{"list"}, 0, "a.example\tdisabled\nz.example\tdisabled\n", ""},
		{[]string{"enable", "a.example"}, 0, "", "Browser reload required"},
		{[]string{"enable", "a.example"}, 0, "", "already enabled"},
		{[]string{"list"}, 0, "a.example\tenabled\nz.example\tdisabled\n", ""},
		{[]string{"remove", "a.example"}, 0, "", "Browser reload required"},
		{[]string{"enable", "a.example"}, 1, "", "add it first"},
		{[]string{"add", "https://a.example"}, 1, "", "without a scheme"},
		{[]string{"remove"}, 2, "", "Usage"},
		{[]string{"list"}, 0, "z.example\tdisabled\n", ""},
	} {
		var out, info bytes.Buffer
		code := run(append([]string{"-rules", path}, step.args...), &out, &info)
		if code != step.code || out.String() != step.out || !strings.Contains(info.String(), step.info) {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", step.args, code, &out, &info)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0640 {
		t.Fatalf("rules permissions = %v", info.Mode().Perm())
	}
}
