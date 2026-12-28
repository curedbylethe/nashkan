package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/curedbylethe/nashkan/internal/domainrules"
	"github.com/curedbylethe/nashkan/internal/proxy"
)

// fakeMac stands in for sudo, launchctl and the installed helper.
type fakeMac struct {
	service
	t         *testing.T
	program   string
	loaded    map[string]int // job to the number of starts
	passwords int
	version   int // helper version inside every copy
	noSudo    bool
}

func newFakeMac(t *testing.T) *fakeMac {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"Library/LaunchDaemons", "var/run", "home/user", "bin"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	mac := &fakeMac{t: t, program: filepath.Join(root, "bin/nashkan & co"), loaded: map[string]int{}, version: proxy.HelperVersion}
	mac.service = service{root: root, owner: uint32(os.Getuid()), home: filepath.Join(root, "home/user"), uid: 501, run: mac.command}
	mac.upgrade("one")
	return mac
}

func (m *fakeMac) upgrade(content string) {
	m.t.Helper()
	if err := os.WriteFile(m.program, []byte(content), 0755); err != nil {
		m.t.Fatal(err)
	}
}

func (m *fakeMac) command(name string, args ...string) error {
	call := strings.Join(args, " ")
	switch {
	case name == sudoPath:
		if m.noSudo {
			return errors.New("canceled")
		}
		m.passwords++
		if args[1] == removeCommand {
			return m.removeHelper()
		}
		return m.installHelper(args[0])
	case name == launchctlPath && args[0] == "print":
		if m.loaded[args[1]] == 0 {
			return errors.New("could not find service")
		}
		return nil
	case name == launchctlPath && args[0] == "bootout":
		m.loaded[args[1]] = 0
		return nil
	case name == launchctlPath && args[0] == "bootstrap":
		if output, err := exec.Command("/usr/bin/plutil", "-lint", args[2]).CombinedOutput(); err != nil {
			m.t.Errorf("%s: %s", args[2], output)
		}
		m.loaded[args[1]+"/"+strings.TrimSuffix(filepath.Base(args[2]), ".plist")]++
		return nil
	case args[0] == helperVersionCommand:
		if _, err := os.Stat(name); err != nil {
			return err
		}
		if args[1] != strconv.Itoa(m.version) {
			return errors.New("another version")
		}
		return nil
	}
	return fmt.Errorf("unexpected command %s %s", name, call)
}

func (m *fakeMac) mustSetup(passwords int) {
	m.t.Helper()
	before := m.passwords
	if err := m.setup(m.program, io.Discard); err != nil {
		m.t.Fatal(err)
	}
	if got := m.passwords - before; got != passwords {
		m.t.Fatalf("setup asked for %d passwords, want %d", got, passwords)
	}
	if m.loaded["system/"+helperLabel] != 1 || m.loaded["gui/501/"+agentLabel] != 1 {
		m.t.Fatalf("loaded jobs: %v", m.loaded)
	}
	if err := m.checkHelper(); err != nil {
		m.t.Fatal(err)
	}
}

func TestSetupInstallsUpgradesAndRepairs(t *testing.T) {
	mac := newFakeMac(t)
	mac.mustSetup(1)
	for path, want := range map[string]os.FileMode{mac.helperPath(): 0755, mac.daemonPlist(): 0644, mac.agentPlist(): 0644} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
			t.Fatalf("%s: %v, err = %v", path, info, err)
		}
	}
	job, _ := os.ReadFile(mac.daemonPlist())
	for _, want := range []string{"<string>" + helperSocketPath + "</string>", "<integer>501</integer>", "<integer>384</integer>", "<string>501</string>"} {
		if !strings.Contains(string(job), want) {
			t.Errorf("helper job lacks %s:\n%s", want, job)
		}
	}
	if agent, _ := os.ReadFile(mac.agentPlist()); !strings.Contains(string(agent), "nashkan &amp; co</string>") {
		t.Errorf("agent job does not name the program:\n%s", agent)
	}

	// An upgrade that keeps the helper version asks for nothing.
	mac.upgrade("two")
	mac.mustSetup(0)
	if helper, _ := os.ReadFile(mac.helperPath()); string(helper) != "one" {
		t.Fatalf("helper changed to %q without a password", helper)
	}

	for name, damage := range map[string]func() error{
		"helper missing":           func() error { return os.Remove(mac.helperPath()) },
		"job file missing":         func() error { return os.Remove(mac.daemonPlist()) },
		"job file changed":         func() error { return os.WriteFile(mac.daemonPlist(), []byte("x"), 0644) },
		"helper writable by group": func() error { return os.Chmod(mac.helperPath(), 0775) },
		"job not loaded":           func() error { mac.loaded["system/"+helperLabel] = 0; return nil },
	} {
		if err := damage(); err != nil {
			t.Fatal(err)
		}
		if mac.checkHelper() == nil {
			t.Errorf("%s: not noticed", name)
		}
		mac.mustSetup(1)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(mac.helperPath()), ".*")); len(left) != 0 {
		t.Fatalf("staged files left: %v", left)
	}
}

func TestSetupNoticesAnInterruptedReplacement(t *testing.T) {
	mac := newFakeMac(t)
	mac.mustSetup(1)
	mac.uid++ // another account sets up the same Mac
	mac.run = func(name string, args ...string) error {
		if name == launchctlPath && args[0] == "bootstrap" {
			return errors.New("interrupted")
		}
		return mac.command(name, args...)
	}
	if err := mac.setup(mac.program, io.Discard); err == nil {
		t.Fatal("interrupted setup reported success")
	}
	mac.run = mac.command
	if mac.checkHelper() == nil {
		t.Fatal("setup accepts a helper that never replaced the old one")
	}
	if err := mac.setup(mac.program, io.Discard); err != nil || mac.passwords != 3 || mac.loaded["system/"+helperLabel] != 1 {
		t.Fatalf("repair: err = %v, passwords = %d, jobs = %v", err, mac.passwords, mac.loaded)
	}
}

func TestInstallHelperKeepsTheOldOneOnFailure(t *testing.T) {
	mac := newFakeMac(t)
	mac.mustSetup(1)
	mac.version++
	mac.upgrade("wrong version")
	if err := mac.setup(mac.program, io.Discard); err == nil {
		t.Fatal("installed a program that is not the requested helper")
	}
	if helper, _ := os.ReadFile(mac.helperPath()); string(helper) != "one" {
		t.Fatalf("helper = %q", helper)
	}

	mac = newFakeMac(t)
	if err := os.Chmod(filepath.Join(mac.root, "Library"), 0777); err != nil {
		t.Fatal(err)
	}
	if err := mac.setup(mac.program, io.Discard); err == nil || !strings.Contains(err.Error(), "must belong to root") {
		t.Fatalf("writable parent folder: %v", err)
	}
	if _, err := os.Stat(mac.helperPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("helper installed below a writable folder: %v", err)
	}
	if err := mac.checkProtected(mac.root + "/missing"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file: %v", err)
	}
	mac.owner++
	if err := mac.checkProtected(filepath.Join(mac.root, "bin")); err == nil {
		t.Fatal("accepted a file of another owner")
	}
}

func TestUninstall(t *testing.T) {
	mac := newFakeMac(t)
	mac.mustSetup(1)
	installed := []string{mac.helperPath(), mac.daemonPlist(), mac.agentPlist(), filepath.Join(mac.root, helperSocketPath)}
	if err := os.WriteFile(installed[3], nil, 0600); err != nil {
		t.Fatal(err)
	}
	// Only the helper's copy is left.
	if err := os.Remove(mac.program); err != nil {
		t.Fatal(err)
	}

	mac.noSudo = true
	if err := mac.uninstall(mac.helperPath()); err == nil || !strings.Contains(err.Error(), "still installed") {
		t.Fatalf("canceled password: %v", err)
	}
	if mac.loaded["gui/501/"+agentLabel] != 0 {
		t.Fatal("agent still runs after a canceled password")
	}
	mac.noSudo = false
	if err := mac.uninstall(mac.helperPath()); err != nil {
		t.Fatal(err)
	}
	for _, path := range installed {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is left, err = %v", path, err)
		}
	}
	if mac.loaded["system/"+helperLabel] != 0 {
		t.Error("helper job is still loaded")
	}
	before := mac.passwords
	if err := mac.uninstall(mac.helperPath()); err != nil || mac.passwords != before {
		t.Fatalf("second uninstall: err = %v, passwords = %d", err, mac.passwords-before)
	}
}

func TestDeleteRulesKeepsOtherFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Nashkan")
	rules := filepath.Join(dir, "rules.json")
	write := func(names ...string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	write("rules.json", ".rules.json.lock", "notes.txt")
	savePort(rules, 52345)
	if err := deleteRulesFile(rules); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != "notes.txt" {
		t.Fatalf("left %v, err = %v", entries, err)
	}
	if err := os.Remove(filepath.Join(dir, "notes.txt")); err != nil {
		t.Fatal(err)
	}
	write("rules.json")
	if err := deleteRulesFile(rules); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty folder is left: %v", err)
	}
	if err := deleteRulesFile(rules); err != nil {
		t.Fatalf("nothing to delete: %v", err)
	}

	shared := t.TempDir()
	if err := os.WriteFile(filepath.Join(shared, "notes.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shared, dir); err != nil {
		t.Fatal(err)
	}
	write("rules.json")
	if err := deleteRulesFile(rules); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("linked folder: %v, err = %v", entries, err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}

	write()
	linked := filepath.Join(t.TempDir(), "linked.json")
	if err := os.WriteFile(linked, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(linked, rules); err != nil {
		t.Fatal(err)
	}
	if err := deleteRulesFile(rules); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{linked, rules} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s is left: %v", path, err)
		}
	}
}

func TestServiceCommandsAndStates(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(t.TempDir())
	cli := func(wantCode int, wantOut, wantInfo string, args ...string) {
		t.Helper()
		var out, info strings.Builder
		if code := run(args, &out, &info); code != wantCode || !strings.Contains(out.String(), wantOut) || !strings.Contains(info.String(), wantInfo) {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", args, code, &out, &info)
		}
	}
	cli(2, "", "omit -rules", "-rules", "other.json", "setup")
	cli(2, "", "omit -rules", "-rules", "other.json", "uninstall")
	cli(2, "", "Usage", "setup", "extra")
	cli(2, "", "Usage", "setup", "-delete-rules")

	cli(1, "state=Setup needed\n", "run nashkan setup", "status")
	agent := service{home: home}.agentPlist()
	if err := os.MkdirAll(filepath.Dir(agent), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agent, nil, 0600); err != nil {
		t.Fatal(err)
	}
	cli(1, "state=Saved\n", "starts the background service again", "status")

	cli(0, "", "nashkan setup", "add", "a.example")
	path, err := defaultRulesPath()
	if err != nil {
		t.Fatal(err)
	}
	valid, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"a.example":true,}`), 0600); err != nil {
		t.Fatal(err)
	}
	cli(1, "state=Saved\n", "read rules", "status")
	// This stops before it installs anything.
	cli(1, "", "read rules", "setup")
	if err := os.WriteFile(path, valid, 0600); err != nil {
		t.Fatal(err)
	}
	setState := startMockControl(t, path)
	setState(proxy.Status{State: proxy.StateApplied}, http.StatusOK)
	cli(0, "", "Applied to macOS", "add", "b.example")
	cli(0, "state=Saved\nstate_reason=the background service has not loaded", "", "status")
	setState(proxy.Status{State: proxy.StateSaved, StateReason: "another user is active"}, http.StatusOK)
	cli(0, "", "not applied to macOS: another user is active", "add", "c.example")
	setState(proxy.Status{State: proxy.StateSetup, StateReason: "no helper"}, http.StatusOK)
	cli(0, "", "Setup needed: no helper", "add", "d.example")
	cli(0, "state=Setup needed\nstate_reason=no helper\n", "", "status")
}

func TestAgentPortFile(t *testing.T) {
	rules := filepath.Join(t.TempDir(), "rules.json")
	path := portPath(rules)
	if err := os.WriteFile(rules, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if readPort(path) != 0 {
		t.Fatal("missing hint")
	}
	for _, bad := range []string{"", "0", "80", "-1", "65536", "1234x", "12345\nextra"} {
		if err := os.WriteFile(path, []byte(portPrefix+bad), 0600); err != nil {
			t.Fatal(err)
		}
		if readPort(path) != 0 {
			t.Fatalf("accepted %q", bad)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	savePort(rules, 1234)
	savePort(rules, 65535)
	if got := readPort(path); got != 65535 {
		t.Fatalf("saved %d", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	savePort(rules, 1234)
	if readPort(path) != 0 {
		t.Fatal("directory hint")
	}
}

func TestPortHintPreservesLinkedRules(t *testing.T) {
	rules := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(portPath(rules), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(portPath(rules), rules); err != nil {
		t.Fatal(err)
	}
	savePort(rules, 52345)
	if got, err := os.ReadFile(rules); err != nil || string(got) != "{}" {
		t.Fatalf("rules = %q, %v", got, err)
	}
}

func TestPortHintPreservesOtherFiles(t *testing.T) {
	rules := filepath.Join(t.TempDir(), "rules.json")
	for _, path := range []string{rules, portPath(rules)} {
		if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	savePort(rules, 52345)
	if got, err := os.ReadFile(portPath(rules)); err != nil || string(got) != "{}" {
		t.Errorf("other rules = %q, %v", got, err)
	}
	if err := deleteRulesFile(rules); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(portPath(rules)); err != nil {
		t.Fatal(err)
	}
}

func TestAgentReadOnlyFolder(t *testing.T) {
	dir := t.TempDir()
	rules := filepath.Join(dir, "rules.json")
	if err := os.WriteFile(rules, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	if err := (domainrules.Store{Path: rules, CreateDir: true}).Create(); err != nil {
		t.Fatal(err)
	}
	savePort(rules, 52345)
}

func TestFirstPortSaveDoesNotReplaceConcurrentFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "proxy-port")
	data := strings.NewReader(portPrefix + "52345\n")
	err := stageFile(path, data, 0600, func(staged, path string) error {
		_, err := (domainrules.Store{Path: path}).Update(domainrules.Add, "example.com")
		if err != nil {
			return err
		}
		return publishPort(staged, path)
	})
	if !errors.Is(err, os.ErrExist) {
		t.Fatalf("first save = %v", err)
	}
	rules, err := domainrules.Read(path)
	if err != nil || !rules["example.com"] {
		t.Fatalf("concurrent rules = %v, %v", rules, err)
	}
}
