package proxy

import (
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/curedbylethe/nashkan/internal/domainrules"
)

func TestReadRulesAndPAC(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(path, []byte(`{"SELECTED.test.":true,"disabled.test":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	rules, err := domainrules.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if !rules["selected.test"] || rules["disabled.test"] || len(rules) != 2 {
		t.Fatalf("unexpected rules %v", rules)
	}
	url := hostRules(rules).pacURL("127.0.0.1:8080")
	const prefix = "data:application/x-ns-proxy-autoconfig;base64,"
	if !strings.HasPrefix(url, prefix) {
		t.Fatalf("unexpected PAC URL %q", url)
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(url, prefix))
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	if !strings.Contains(script, `case "selected.test":`) ||
		!strings.Contains(script, `return "PROXY 127.0.0.1:8080";`) ||
		!strings.Contains(script, "return 'DIRECT';") || strings.Contains(script, "disabled.test") {
		t.Fatalf("unexpected PAC script %s", script)
	}
}

func TestInvalidRules(t *testing.T) {
	for _, raw := range []string{
		`null`, `{"https://example.test":true}`, `{"example.test":null}`,
		`{"EXAMPLE.test.":true,"example.test":false}`, `{"*.example.test":true}`,
	} {
		path := filepath.Join(t.TempDir(), "rules.json")
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := domainrules.Read(path); err == nil {
			t.Errorf("accepted invalid rules %s", raw)
		}
	}
}

func TestPACAndProxyAgreeOnRoutes(t *testing.T) {
	rules := hostRules{
		"selected.test": true, "except.selected.test": false, "back.except.selected.test": true,
		"disabled.test": false, "on.disabled.test": true,
	}
	const viaProxy = "PROXY 127.0.0.1:8080"
	var calls, want []string
	for _, tc := range []struct{ host, route string }{
		{"selected.test", viaProxy},
		{"cdn.selected.test", viaProxy},
		{"a.b.selected.test", viaProxy},
		{"notselected.test", "DIRECT"},
		{"selected.test.other", "DIRECT"},
		{"test", "DIRECT"},
		{"except.selected.test", "DIRECT"},
		{"a.except.selected.test", "DIRECT"},
		{"a.back.except.selected.test", viaProxy},
		{"disabled.test", "DIRECT"},
		{"a.disabled.test", "DIRECT"},
		{"a.on.disabled.test", viaProxy},
		{"other.test", "DIRECT"},
	} {
		if got := rules.selected(tc.host); got != (tc.route == viaProxy) {
			t.Errorf("selected(%q) = %v", tc.host, got)
		}
		calls = append(calls, fmt.Sprintf("FindProxyForURL('https://%s/', %q)", tc.host, tc.host))
		want = append(want, tc.route)
	}
	calls = append(calls, `FindProxyForURL("https://cdn.selected.test/", "CDN.Selected.test.")`, `FindProxyForURL("http://selected.test/", "selected.test")`)
	want = append(want, viaProxy, "DIRECT")

	for _, tc := range []struct{ url, host, route string }{
		{"https://selected.test:443/", "selected.test", viaProxy},
		{"https://selected.test:8443/", "selected.test", viaProxy},
		{"https://selected.test:9443/", "selected.test", viaProxy},
		{"https://except.selected.test:8443/", "except.selected.test", "DIRECT"},
		{"https://[::1]:8443/", "::1", "DIRECT"},
	} {
		calls = append(calls, fmt.Sprintf("FindProxyForURL(%q, %q)", tc.url, tc.host))
		want = append(want, tc.route)
	}

	script := rules.pacScript("127.0.0.1:8080") + "function run() { return [" + strings.Join(calls, ",") + "].join('|'); }"
	cmd := exec.Command("/usr/bin/osascript", "-l", "JavaScript", "-")
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != strings.Join(want, "|") {
		t.Fatalf("PAC evaluation: %s (%v)\nwant %s", out, err, strings.Join(want, "|"))
	}
}
