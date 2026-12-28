package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/curedbylethe/nashkan/internal/domainrules"
	"github.com/curedbylethe/nashkan/internal/proxy"
)

func TestRun(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rules.json")
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	const addr = "127.0.0.1:8123"
	const url = "http://" + addr
	check := func(code int, stdout, stderr string, args ...string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-rules", path, "run"}, args...)...)
		cmd.Env = append(os.Environ(), "NASHKAN_TEST_MAIN=1")
		cmd.Stdin = strings.NewReader("input")
		var out, diag bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &diag
		err := cmd.Run()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code || out.String() != stdout || !strings.Contains(diag.String(), stderr) || (stderr == "" && diag.Len() != 0) {
			t.Errorf("%q: %v stdout %q stderr %q, want %d %q %q", args, err, out.String(), diag.String(), code, stdout, stderr)
		}
	}
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"} {
		t.Setenv(name, "")
	}
	check(125, "", "Usage")
	check(125, "", "flag", "-wrong")
	check(125, "", "setup", "-ignore-pause", "echo", "started")
	control := startMockControl(t, path)
	set := func(st proxy.Status, code int) {
		st.RulesDigest = domainrules.Digest(nil)
		control(st, code)
	}
	control(proxy.Status{Address: addr, State: proxy.StateApplied, RulesDigest: "older"}, 200)
	check(125, "", "rules", "-ignore-pause", "echo", "started")
	set(proxy.Status{State: proxy.StateApplied}, 200)
	check(125, "", "setup", "-ignore-pause", "echo", "started")
	for _, reason := range []string{"another user is active on this Mac", "another macOS proxy, PAC or auto-discovery configuration is active", "no site is enabled"} {
		set(proxy.Status{State: proxy.StateSaved, StateReason: reason, Address: addr}, 200)
		check(125, "", reason, "echo", "started")
		check(0, "started\n", "", "-ignore-pause", "echo", "started")
	}
	for _, st := range []proxy.Status{
		{State: proxy.StateSetup, StateReason: "different version"},
		{State: proxy.StateSaved, StateReason: "the Nashkan helper stopped"},
		{State: proxy.StateSaved, StateReason: "the Nashkan helper stopped answering"},
		{State: proxy.StateSaved, StateReason: "the proxy does not answer"},
		{State: proxy.StateSaved, StateReason: "PAC server failed"},
		{State: proxy.StateSaved, StateReason: "invalid site list"},
		{State: proxy.StateSaved, StateReason: "no site is enabled today"},
		{State: "unknown", StateReason: "no site is enabled"},
		{State: proxy.StateApplied, LastError: "bad rules"},
	} {
		st.Address = addr
		set(st, 200)
		check(125, "", "nashkan", "-ignore-pause", "echo", "started")
	}
	set(proxy.Status{Address: "other.test:8080"}, 200)
	check(125, "", "address", "-ignore-pause", "echo", "started")
	set(proxy.Status{Address: addr}, 200)
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	check(125, "", "rules", "echo", "started")
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	check(42, "inputa b||x\ny|--", "child", "--", "sh", "-c", `cat; printf '%s|%s|%s|%s' "$@"; echo child >&2; exit 42`, "sh", "a b", "", "x\ny", "--")
	set(proxy.Status{Address: addr, State: proxy.StateApplied}, 200)
	check(0, "alive\n", "", "nohup", os.Args[0], "-rules", path, "run", "sh", "-c", `kill -HUP $$; echo alive`)
	check(0, "300\n", "", "sh", "-c", `ulimit -Sn 300 && exec "$@"`, "sh", os.Args[0], "-rules", path, "run", "sh", "-c", "ulimit -Sn")
	check(125, "", "Usage", "--", "")
	check(127, "", "missing-command", "missing-command")
	check(127, "", "missing", filepath.Join(dir, "missing"))
	check(126, "", "rules.json", path)
	check(126, "", dir, dir)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	check(126, "", "rules.json", "rules.json")
	script := filepath.Join(dir, "plain.sh")
	if err := os.WriteFile(script, []byte(`echo "$HTTPS_PROXY|$1|$2"; exit 23`), 0700); err != nil {
		t.Fatal(err)
	}
	check(23, url+"|a b|--\n", "", "plain.sh", "a b", "--")
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(name, "http://other.invalid")
		check(125, "", "env -u "+name+" nashkan run", "echo", "started")
		t.Setenv(name, url)
	}
	t.Setenv("HTTPS_PROXY", "http://old.invalid")
	t.Setenv("https_proxy", "http://old.invalid")
	check(125, "", "env -u HTTPS_PROXY -u https_proxy nashkan run", "echo", "started")
	t.Setenv("HTTPS_PROXY", url)
	t.Setenv("https_proxy", url)
	t.Setenv("NO_PROXY", "a.test, b.test c.test")
	t.Setenv("no_proxy", "c.test\td.test")
	t.Setenv("HTTP_PROXY", "keep")
	t.Setenv("NODE_USE_ENV_PROXY", "0")
	const list = "a.test,b.test,c.test,d.test,localhost,127.0.0.1,::1"
	check(0, url+" "+url+" "+url+" "+url+" keep 1 "+list+" "+list+"\n", "", os.Args[0], "-rules", path, "run", "sh", "-c", `echo "$HTTPS_PROXY $https_proxy $ALL_PROXY $all_proxy $HTTP_PROXY $NODE_USE_ENV_PROXY $NO_PROXY $no_proxy"`)
	for _, v := range []string{"*", "a.test, *"} {
		t.Setenv("no_proxy", v)
		check(125, "", "*", "echo", "started")
	}
}
