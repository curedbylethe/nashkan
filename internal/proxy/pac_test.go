package proxy

import (
	"encoding/base64"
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

func TestPACRoutesOnlyEnabledHTTPS(t *testing.T) {
	script := hostRules{"selected.test": true, "disabled.test": false}.pacScript("127.0.0.1:8080")
	script += `
function run() {
  return [
    FindProxyForURL("https://selected.test/", "SELECTED.test."),
    FindProxyForURL("http://selected.test/", "selected.test"),
    FindProxyForURL("https://disabled.test/", "disabled.test"),
    FindProxyForURL("https://other.test/", "other.test")
  ].join("|");
}
`
	cmd := exec.Command("/usr/bin/osascript", "-l", "JavaScript", "-")
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "PROXY 127.0.0.1:8080|DIRECT|DIRECT|DIRECT" {
		t.Fatalf("PAC evaluation: %s (%v)", out, err)
	}
}
