package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The test binary acts as nashkan when a test starts it with this variable.
func TestMain(m *testing.M) {
	if os.Getenv("NASHKAN_TEST_MAIN") != "" {
		main()
	}
	os.Exit(m.Run())
}

func TestStartWithoutACommand(t *testing.T) {
	start := func(name string, args ...string) (string, error) {
		cmd := exec.Command(name, args...)
		cmd.Env = append(os.Environ(), "NASHKAN_TEST_MAIN=1", "TERM=xterm-256color", "HOME="+t.TempDir())
		cmd.Stdin = strings.NewReader("q")
		output, err := cmd.CombinedOutput()
		return string(output), err
	}
	// script(1) runs its command in a new terminal.
	if output, err := start("/usr/bin/script", "-q", "/dev/null", os.Args[0]); err != nil || !strings.Contains(output, "Saved domains") {
		t.Errorf("in a terminal: err = %v, output %q", err, output)
	}
	for _, args := range [][]string{
		{os.Args[0]},
		{"/usr/bin/script", "-q", "/dev/null", "/bin/sh", "-c", `"$0" </dev/null`, os.Args[0]},
		{"/usr/bin/script", "-q", "/dev/null", "/bin/sh", "-c", `"$0" | cat; exit 2`, os.Args[0]},
	} {
		if output, err := start(args[0], args[1:]...); err == nil || !strings.Contains(output, "Usage") {
			t.Errorf("%q: err = %v, output %q", args[1:], err, output)
		}
	}
}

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
		{nil, 2, "", "Usage"},
		{[]string{""}, 2, "", "Usage"},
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

func TestDefaultRulesDoNotDependOnTheFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	folder := t.TempDir()
	t.Chdir(folder)
	dir := filepath.Join(home, "Library", "Application Support", "Nashkan")
	const notice = "nashkan -rules rules.json"
	nashkan := func(wantCode int, args ...string) (string, string) {
		t.Helper()
		var out, info bytes.Buffer
		if code := run(args, &out, &info); code != wantCode {
			t.Fatalf("%v: exit %d, stderr %q", args, code, &info)
		}
		return out.String(), info.String()
	}

	if out, info := nashkan(0, "list"); out != "" || info != "" {
		t.Fatalf("first list: stdout %q, stderr %q", out, info)
	}
	nashkan(1, "add", "https://a.example")
	if _, err := os.Stat(filepath.Join(home, "Library")); !os.IsNotExist(err) {
		t.Fatalf("reading or a rejected name created a directory: %v", err)
	}

	const old = `{"old.example":true}`
	if err := os.WriteFile("rules.json", []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	if out, info := nashkan(0, "list"); out != "" || !strings.Contains(info, notice) || !strings.Contains(info, dir) {
		t.Fatalf("old file: stdout %q, stderr %q", out, info)
	}
	if out, info := nashkan(0, "-rules", "rules.json", "list"); out != "old.example\tenabled\n" || info != "" {
		t.Fatalf("explicit old file: stdout %q, stderr %q", out, info)
	}

	nashkan(0, "add", "a.example")
	for path, want := range map[string]os.FileMode{dir: 0700, filepath.Join(dir, "rules.json"): 0600} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
			t.Fatalf("%s: %v, err = %v, want %v", path, info, err, want)
		}
	}
	if raw, err := os.ReadFile("rules.json"); err != nil || string(raw) != old {
		t.Fatalf("old file changed: %q, err = %v", raw, err)
	}
	t.Chdir(t.TempDir())
	if out, _ := nashkan(0, "list"); out != "a.example\tenabled\n" {
		t.Fatalf("list from another folder: %q", out)
	}
	t.Chdir(folder)
	if _, info := nashkan(0, "list"); !strings.Contains(info, notice) {
		t.Fatalf("old file ignored without a notice after the first save: %q", info)
	}
	t.Chdir(dir)
	if _, info := nashkan(0, "list"); info != "" {
		t.Fatalf("notice about the file in use: %q", info)
	}

	// An explicit path never creates its directory.
	nashkan(1, "-rules", filepath.Join(home, "missing", "rules.json"), "add", "a.example")
	nashkan(1, "-rules", filepath.Join(home, "missing", "rules.json"), "list")
	if _, err := os.Stat(filepath.Join(home, "missing")); !os.IsNotExist(err) {
		t.Fatalf("explicit path created its directory: %v", err)
	}
}

func TestMissingHomeStillAllowsAnExplicitPath(t *testing.T) {
	t.Setenv("HOME", "")
	var out, info bytes.Buffer
	if code := run([]string{"list"}, &out, &info); code != 1 || !strings.Contains(info.String(), "use -rules") {
		t.Fatalf("exit %d, stderr %q", code, &info)
	}
	if code := run([]string{"-rules", filepath.Join(t.TempDir(), "rules.json"), "list"}, &out, &info); code != 0 {
		t.Fatalf("explicit path: exit %d, stderr %q", code, &info)
	}
}

func TestVersion(t *testing.T) {
	t.Setenv("HOME", "")
	var out, info bytes.Buffer
	code := run([]string{"--version"}, &out, &info)
	if name, version, _ := strings.Cut(strings.TrimSpace(out.String()), " "); code != 0 || name != "nashkan" || version == "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, &out, &info)
	}
}

func TestServeRejectsBadSetup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		rules string
		args  []string
		code  int
		info  string
	}{
		{path, nil, 2, "Usage of nashkan [-rules path] serve"},
		{path, []string{"-interface", "lo0"}, 2, "Usage of nashkan [-rules path] serve"},
		{path, []string{"-interface", "lo0", "-resolver", "192.0.2.1", "extra"}, 2, "Usage of nashkan [-rules path] serve"},
		{path, []string{"-interface", "lo0", "-resolver", "192.0.2.1", "-port", "65536"}, 2, "Usage of nashkan [-rules path] serve"},
		{path, []string{"-interface", "lo0", "-resolver", "192.0.2.1"}, 1, "not loopback"},
		{path + ".missing", []string{"-interface", "lo0", "-resolver", "192.0.2.1"}, 1, "no such file"},
	} {
		var out, info bytes.Buffer
		code := run(append([]string{"-rules", step.rules, "serve"}, step.args...), &out, &info)
		if code != step.code || out.Len() != 0 || !strings.Contains(info.String(), step.info) {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", step.args, code, &out, &info)
		}
	}
}
