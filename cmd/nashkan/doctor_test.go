package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/curedbylethe/nashkan/internal/domainrules"
	"github.com/curedbylethe/nashkan/internal/proxy"
)

func TestDoctorReports(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private-rules.json")
	if err := os.WriteFile(path, []byte(`{"private.example": true, "off.private.example": false}`), 0600); err != nil {
		t.Fatal(err)
	}
	digest := domainrules.Digest(map[string]bool{"private.example": true, "off.private.example": false})
	healthy := proxy.Status{
		State: proxy.StateApplied, RulesDigest: digest, RuleCount: 2, EnabledCount: 1,
		Address: "127.0.0.1:41414", Network: "private Wi-Fi, DNS 192.0.2.101",
	}
	for _, tc := range []struct {
		name      string
		change    func(*proxy.Status)
		statusErr error
		listenErr error
		wantCode  int
		wantText  string
		wantName  string
		wantLevel string
		noProbe   bool
		custom    bool
		wantFix   string
	}{
		{name: "healthy", wantText: "PASS  Physical network: The proxy has an interface and DNS configuration", wantName: "Physical network", wantLevel: "pass"},
		{name: "degraded", change: func(st *proxy.Status) { st.PortChanged = true }, wantText: "WARN  Proxy port:", wantName: "Proxy port", wantLevel: "warn"},
		{name: "foreground", change: func(st *proxy.Status) { st.State = "" }, wantText: "INFO  macOS proxy setting:", wantName: "macOS proxy setting", wantLevel: "info"},
		{name: "listener failed", listenErr: errors.New("private-listener-error"), wantCode: 1, wantText: "FAIL  Loopback listener:", wantName: "Loopback listener", wantLevel: "fail"},
		{name: "stale rules", change: func(st *proxy.Status) { st.LastError = "private.example could not be loaded" }, wantCode: 1, wantText: "FAIL  Rule synchronization:", wantName: "Rule synchronization", wantLevel: "fail"},
		{name: "network failed", change: func(st *proxy.Status) { st.NetworkError = "private Wi-Fi: 192.0.2.101 is unsuitable" }, wantCode: 1, wantText: "FAIL  Physical network:", wantName: "Physical network", wantLevel: "fail"},
		{name: "custom network failed", custom: true, change: func(st *proxy.Status) {
			st.State, st.NetworkError = "", "private Wi-Fi cannot be configured"
		}, wantCode: 1, wantText: "FAIL  Physical network:", wantName: "Physical network", wantLevel: "fail", wantFix: "nashkan -rules PATH status"},
		{name: "system conflict", change: func(st *proxy.Status) {
			st.State, st.StateReason = proxy.StateSaved, "another macOS proxy, PAC or auto-discovery configuration is active"
		}, wantCode: 1, wantText: "FAIL  macOS proxy setting: Another macOS proxy", wantName: "macOS proxy setting", wantLevel: "fail"},
		{name: "helper version", change: func(st *proxy.Status) {
			st.State, st.StateReason = proxy.StateSetup, "the installed Nashkan helper has a different version"
		}, wantCode: 1, wantText: "FAIL  Privileged helper: The installed helper has a different version", wantName: "Privileged helper", wantLevel: "fail"},
		{name: "missing proxy", statusErr: proxy.ErrProxyNotRunning, wantCode: 1, wantText: "FAIL  Background service:", wantName: "Background service", wantLevel: "fail", noProbe: true},
		{name: "indeterminate control", statusErr: context.DeadlineExceeded, wantCode: 3, wantText: "SKIP  Proxy control:", wantName: "Proxy control", wantLevel: "skip", noProbe: true},
		{name: "indeterminate network", change: func(st *proxy.Status) { st.Network = "" }, wantCode: 3, wantText: "SKIP  Physical network:", wantName: "Physical network", wantLevel: "skip"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := healthy
			if tc.change != nil {
				tc.change(&st)
			}
			collect := func() *doctorReport {
				return collectDoctor(domainrules.Store{Path: path, CreateDir: !tc.custom}, doctorChecks{
					status: func(ctx context.Context, gotPath string) (proxy.Status, error) {
						if _, ok := ctx.Deadline(); !ok || gotPath != path {
							t.Fatal("doctor must query the selected file with a deadline")
						}
						return st, tc.statusErr
					},
					listener: func(address string) error {
						if tc.noProbe || address != st.Address {
							t.Fatalf("unexpected listener probe for %q", address)
						}
						return tc.listenErr
					},
					installed: func() bool { return true },
					cgo:       true,
				})
			}
			for _, args := range [][]string{nil, {"--json"}} {
				var out, errOut bytes.Buffer
				if code := doctorCommand(args, &out, &errOut, collect); code != tc.wantCode || errOut.Len() != 0 {
					t.Fatalf("code = %d, stderr = %q\n%s", code, &errOut, &out)
				}
				for _, private := range []string{"private", "192.0.2.101", "41414", digest, "\x1b"} {
					if strings.Contains(out.String(), private) {
						t.Errorf("report contains %q: %s", private, &out)
					}
				}
				if tc.wantFix != "" && !strings.Contains(out.String(), tc.wantFix) {
					t.Errorf("missing remediation command %q in %s", tc.wantFix, &out)
				}
				if args == nil {
					if !strings.Contains(out.String(), tc.wantText) || !strings.Contains(out.String(), "Summary:") {
						t.Fatalf("missing report text %q in:\n%s", tc.wantText, &out)
					}
					if (tc.listenErr != nil || tc.name == "stale rules") && strings.Contains(out.String(), "\nRouting\n") {
						t.Fatal("routing checks should be omitted after listener or synchronization failure")
					}
					continue
				}
				var report struct {
					Version  int
					Title    string
					Findings []struct {
						Section, Name, Status string
						Fixes                 []string
					}
				}
				if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.Version != 1 || report.Title != "Nashkan doctor" {
					t.Fatalf("invalid JSON report:\n%s\n%v", &out, err)
				}
				if len(report.Findings) == 0 || report.Findings[0].Section != "Configuration" {
					t.Fatalf("missing ordered configuration finding: %s", &out)
				}
				found := false
				for _, f := range report.Findings {
					if f.Name == tc.wantName && f.Status == tc.wantLevel {
						found = true
						if (f.Status == "fail" || f.Status == "warn" || f.Status == "skip") && len(f.Fixes) == 0 {
							t.Errorf("finding %q lacks remediation", f.Name)
						}
					}
				}
				if !found {
					t.Errorf("missing %s %s in %s", tc.wantLevel, tc.wantName, &out)
				}
			}
		})
	}
}

func TestDoctorStopsAtRulesFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rules.json")
	for _, tc := range []struct {
		name, data string
		code       int
	}{
		{name: "missing explicit file", code: 1},
		{name: "normalized duplicate", data: `{"a.example": true, "A.example.": false}`, code: 1},
		{name: "too large", data: strings.Repeat(" ", doctorRulesLimit+1), code: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.data != "" {
				if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Remove(path) })
			}
			collect := func() *doctorReport {
				// Unset callbacks fail the test if a dependent check runs.
				return collectDoctor(domainrules.Store{Path: path}, doctorChecks{})
			}
			var out bytes.Buffer
			if code := doctorCommand(nil, &out, io.Discard, collect); code != tc.code || strings.Contains(out.String(), "\nLocal proxy\n") {
				t.Fatalf("code = %d, output = %q", code, &out)
			}
		})
	}
}

func TestDoctorRejectsEmptyRulesFlag(t *testing.T) {
	var out, errOut bytes.Buffer
	args := []string{"-rules", "", "doctor", "--json"}
	if code := run(args, &out, &errOut); code != 2 || out.Len() != 0 || !strings.Contains(errOut.String(), "-rules requires a nonempty path") {
		t.Fatalf("code = %d, stdout = %q, stderr = %q", code, &out, &errOut)
	}
}

type doctorBrokenWriter struct{}

func (doctorBrokenWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestDoctorCLI(t *testing.T) {
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"doctor", "--help"}, 0},
		{[]string{"doctor", "--bad-option"}, 2},
		{[]string{"doctor", "extra"}, 2},
	} {
		var out, errOut bytes.Buffer
		if code := run(tc.args, &out, &errOut); code != tc.code || out.Len() != 0 || !strings.Contains(errOut.String(), "doctor [--json]") {
			t.Fatalf("args = %v, code = %d, stdout = %q, stderr = %q", tc.args, code, &out, &errOut)
		}
	}
	collect := func() *doctorReport {
		return collectDoctor(domainrules.Store{}, doctorChecks{})
	}
	for _, args := range [][]string{nil, {"--json"}} {
		var errOut bytes.Buffer
		if code := doctorCommand(args, doctorBrokenWriter{}, &errOut, collect); code != 2 || !strings.Contains(errOut.String(), "write doctor report") {
			t.Fatalf("code = %d, stderr = %q", code, &errOut)
		}
	}
}
