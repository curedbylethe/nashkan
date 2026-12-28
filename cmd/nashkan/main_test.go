package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/curedbylethe/nashkan/internal/domainrules"
	"github.com/curedbylethe/nashkan/internal/proxy"
)

// The test binary acts as nashkan when a test starts it with this variable.
func TestMain(m *testing.M) {
	runCommand = func(name string, args ...string) error {
		return fmt.Errorf("a test tried to run %s %q", name, args)
	}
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
		{[]string{"add", "A.example."}, 0, "", "No running proxy found"},
		{[]string{"disable", "a.example"}, 0, "", "No running proxy found"},
		{[]string{"disable", "A.example"}, 0, "", "already disabled"},
		{[]string{"add", "a.example"}, 1, "", "already saved"},
		{[]string{"list"}, 0, "a.example\tdisabled\nz.example\tdisabled\n", ""},
		{[]string{"enable", "a.example"}, 0, "", "No running proxy found"},
		{[]string{"enable", "a.example"}, 0, "", "already enabled"},
		{[]string{"list"}, 0, "a.example\tenabled\nz.example\tdisabled\n", ""},
		{[]string{"remove", "a.example"}, 0, "", "No running proxy found"},
		{[]string{"enable", "a.example"}, 1, "", "add it first"},
		{[]string{"add", "www.b.example"}, 0, "", "enabled b.example and its subdomains"},
		{[]string{"remove", "b.example"}, 0, "", "No running proxy found"},
		{[]string{"add", "https://a.example"}, 1, "", "without a scheme"},
		{[]string{"remove"}, 2, "", "Usage"},
		{[]string{"status", "extra"}, 2, "", "Usage"},
		{[]string{"status"}, 1, "", "no running proxy found"},
		{nil, 2, "", "Usage"},
		{[]string{""}, 2, "", "Usage"},
		{[]string{"list"}, 0, "z.example\tdisabled\n", ""},
	} {
		var out, info bytes.Buffer
		code := run(append([]string{"-rules", path}, step.args...), &out, &info)
		if code != step.code || out.String() != step.out || !strings.Contains(info.String(), step.info) {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", step.args, code, &out, &info)
		}
		if strings.Contains(strings.ToLower(info.String()), "restart") {
			t.Fatalf("%v asked for a proxy restart: %q", step.args, &info)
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
		{path, []string{"-interface", ""}, 2, "Usage of nashkan [-rules path] serve"},
		{path, []string{"-resolver", ""}, 2, "Usage of nashkan [-rules path] serve"},
		{path, []string{"-interface", "lo0"}, 1, "not loopback"},
		{path, []string{"-resolver", "127.0.0.1"}, 1, "provide the physical network's DNS resolver"},
		{path, []string{"-resolver", "fe80::1"}, 1, "with the interface zone"},
		{path, []string{"-interface", "en0", "-resolver", "fe80::1"}, 1, "with the interface zone"},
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

func startMockControl(t *testing.T, rulesPath string) (setState func(proxy.Status, int)) {
	t.Helper()
	sockPath, err := proxy.ControlSocketPath(rulesPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(sockPath), 0700); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sockPath, 0600); err != nil {
		_ = ln.Close()
		_ = os.Remove(sockPath)
		t.Fatal(err)
	}

	var mu sync.Mutex
	var current proxy.Status
	reloadCode := http.StatusOK
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		st := current
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(st)
	})
	mux.HandleFunc("POST /reload", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		st := current
		code := reloadCode
		mu.Unlock()
		if code == http.StatusOK && st.LastError == "" {
			if rules, err := domainrules.Read(rulesPath); err == nil && st.RulesDigest == "" {
				st.RulesDigest = domainrules.Digest(rules)
				st.RuleCount = len(rules)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(st)
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = os.Remove(sockPath)
	})
	return func(st proxy.Status, code int) {
		mu.Lock()
		current = st
		reloadCode = code
		mu.Unlock()
	}
}

func TestLiveProxySyncAndStatus(t *testing.T) {
	rulesPath := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(rulesPath, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	setState := startMockControl(t, rulesPath)
	cli := func(wantCode int, args ...string) (string, string) {
		t.Helper()
		var out, info bytes.Buffer
		if code := run(append([]string{"-rules", rulesPath}, args...), &out, &info); code != wantCode {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", args, code, &out, &info)
		}
		return out.String(), info.String()
	}

	// Matching digest on add/enable and disable/remove.
	setState(proxy.Status{RulesDigest: ""}, http.StatusOK)
	_, info := cli(0, "add", "alpha.example")
	if !strings.Contains(info, "Loaded by the running proxy") || !strings.Contains(info, "new window in Safari") || !strings.Contains(info, "inline PAC") {
		t.Fatalf("unexpected add confirmation: %q", info)
	}
	if strings.Contains(strings.ToLower(info), "restart") {
		t.Fatalf("add asked for restart: %q", info)
	}

	rules, err := domainrules.Read(rulesPath)
	if err != nil {
		t.Fatal(err)
	}
	alphaDigest := domainrules.Digest(rules)
	setState(proxy.Status{RulesDigest: alphaDigest, RuleCount: 1, EnabledCount: 1, SelectedTunnels: 2, OrdinaryTunnels: 1, Address: "127.0.0.1:52345", PortChanged: true,
		Network: "Wi-Fi (en0)", NetworkError: "no DNS server"}, http.StatusOK)
	out, _ := cli(0, "status")
	for _, want := range []string{
		"rules_digest=" + alphaDigest,
		"saved_digest=" + alphaDigest,
		"in_sync=true",
		"rules=1",
		"enabled=1",
		"tunnels_selected=2",
		"address=127.0.0.1:52345", "port_changed=true",
		"tunnels_ordinary=1",
		"network=Wi-Fi (en0)",
		"network_error=no DNS server",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("status missing %q:\n%s", want, out)
		}
	}

	setState(proxy.Status{RulesDigest: ""}, http.StatusOK)
	_, info = cli(0, "disable", "alpha.example")
	if !strings.Contains(info, "closed open selected tunnels") || strings.Contains(strings.ToLower(info), "restart") {
		t.Fatalf("unexpected disable confirmation: %q", info)
	}

	for _, state := range []string{"enable", "disable"} {
		t.Run("remove "+state+"d child", func(t *testing.T) {
			cli(0, "add", "example.com")
			cli(0, "add", "api.example.com")
			cli(0, state, "api.example.com")
			_, info := cli(0, "remove", "api.example.com")
			for _, want := range []string{"Parent rules can still apply", "new window in Safari", "inline PAC"} {
				if !strings.Contains(info, want) {
					t.Errorf("removal confirmation missing %q: %q", want, info)
				}
			}
			if strings.Contains(info, "closed open selected tunnels") {
				t.Errorf("removal claimed tunnel closure: %q", info)
			}
			out, _ := cli(0, "list")
			if !strings.Contains(out, "example.com\tenabled\n") || strings.Contains(out, "api.example.com") {
				t.Errorf("unexpected rules after removal: %q", out)
			}
			cli(0, "remove", "example.com")
		})
	}

	// Newer snapshot mismatch.
	setState(proxy.Status{RulesDigest: "different-digest", RuleCount: 2, EnabledCount: 1}, http.StatusOK)
	_, info = cli(0, "enable", "alpha.example")
	if !strings.Contains(info, "newer rules snapshot") {
		t.Fatalf("expected newer snapshot message, got %q", info)
	}
	out, _ = cli(0, "status")
	if !strings.Contains(out, "in_sync=false") || !strings.Contains(out, "rules_digest=different-digest") {
		t.Fatalf("unexpected mismatch status:\n%s", out)
	}

	// Proxy reload error (422 with retained snapshot).
	setState(proxy.Status{RulesDigest: alphaDigest, LastError: "invalid JSON"}, http.StatusUnprocessableEntity)
	_, info = cli(0, "remove", "alpha.example")
	if !strings.Contains(info, "kept its previous rules: invalid JSON") {
		t.Fatalf("expected reload error message, got %q", info)
	}
	out, _ = cli(0, "status")
	if !strings.Contains(out, "in_sync=false") || !strings.Contains(out, "last_error=invalid JSON") {
		t.Fatalf("unexpected error status:\n%s", out)
	}
}
