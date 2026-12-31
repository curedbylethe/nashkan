package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/curedbylethe/go-doctor"
	"github.com/curedbylethe/nashkan/internal/domainrules"
	"github.com/curedbylethe/nashkan/internal/proxy"
)

const doctorRulesLimit = 1 << 20

func runDoctor(store domainrules.Store, args []string, out, errOut io.Writer) int {
	return doctorCommand(args, out, errOut, func() *doctorReport {
		return collectDoctor(store, doctorChecks{
			status: proxy.QueryStatusLimited, listener: proxy.ProbeLoopback,
			installed: serviceInstalled, root: os.Geteuid() == 0, cgo: hasHelper,
		})
	})
}

func doctorCommand(args []string, out, errOut io.Writer, collect func() *doctorReport) int {
	flags := flag.NewFlagSet("nashkan doctor", flag.ContinueOnError)
	flags.SetOutput(errOut)
	asJSON := flags.Bool("json", false, "Write a structured JSON report")
	flags.Usage = func() {
		fmt.Fprintln(errOut, "Usage: nashkan [-rules path] doctor [--json]")
		fmt.Fprintln(errOut, "Check local rules and proxy health without changing settings or contacting sites.")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		flags.Usage()
		return 2
	}

	report := collect()
	write := report.Render
	if *asJSON {
		write = report.WriteJSON
	}
	if err := write(out); err != nil {
		fmt.Fprintf(errOut, "nashkan: write doctor report: %v\n", err)
		return 2
	}
	if report.HasFailures() {
		return 1
	}
	if report.incomplete {
		return 3
	}
	return 0
}

type doctorReport struct {
	*doctor.Report
	incomplete bool
}

func (d *doctorReport) unknown(name, message string) *doctor.Finding {
	d.incomplete = true
	return d.Skip(name, message)
}

type doctorChecks struct {
	status    func(context.Context, string) (proxy.Status, error)
	listener  func(string) error
	installed func() bool
	root      bool
	cgo       bool
}

func collectDoctor(store domainrules.Store, checks doctorChecks) *doctorReport {
	d := &doctorReport{Report: doctor.New("Nashkan doctor")}
	d.Section("Configuration")
	if store.Path == "" {
		d.Fail("Rules", "No rules path is available").Fix("Run from your login account or pass -rules PATH before doctor.")
		return d
	}
	if store.CreateDir && checks.root {
		d.Fail("Login account", "The background service belongs to your login account").
			Fix("Run nashkan doctor without sudo.")
		return d
	}

	path, err := domainrules.ResolvePath(store.Path)
	var rules map[string]bool
	if err == nil {
		rules, err = domainrules.ReadLimited(path, doctorRulesLimit)
	}
	switch {
	case errors.Is(err, os.ErrNotExist) && store.CreateDir:
		d.Info("Rules", "No default rules file is saved yet").Fix("Save a rule with nashkan add DOMAIN.")
	case errors.Is(err, os.ErrNotExist):
		d.Fail("Rules", "The selected rules file is missing").Fix("Check the path passed to -rules.")
		return d
	case errors.Is(err, domainrules.ErrRulesTooLarge):
		d.unknown("Rules", "The file exceeds the 1 MiB diagnostic limit").
			Fix("Run nashkan list locally to check the file.")
		return d
	case errors.Is(err, os.ErrPermission):
		d.Fail("Rules", "The rules file or its directory is inaccessible").
			Fix("Use the owning account and check read access to the rules file and search access to its directories.")
		return d
	case err != nil:
		d.Fail("Rules", "The rules file could not be read or validated").
			Fix("Run nashkan list with the same -rules option, if used, to see the local error.")
		return d
	default:
		enabled := 0
		for _, active := range rules {
			if active {
				enabled++
			}
		}
		d.Pass("Rules", fmt.Sprintf("%d saved, %d enabled", len(rules), enabled))
		if enabled == 0 {
			d.Warn("Enabled domains", "There are no enabled rules").
				Fix("Use nashkan tui to add or enable a domain. Use the same -rules option if you supplied one.")
		}
	}

	d.Section("Local proxy")
	statusCommand := "nashkan status"
	if !store.CreateDir {
		statusCommand = "nashkan -rules PATH status"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	st, err := checks.status(ctx, store.Path)
	cancel()
	if errors.Is(err, proxy.ErrProxyNotRunning) {
		reportMissingProxy(d, store.CreateDir, checks)
		return d
	}
	if err != nil || st.RulesDigest == "" {
		d.unknown("Proxy control", "The control socket did not return usable status").
			Fix("Run " + statusCommand + " locally for the error. If the proxy is unresponsive, restart it using its usual startup command.")
		return d
	}

	d.Pass("Proxy control", "The running proxy returned status")
	inSync := st.RulesDigest == domainrules.Digest(rules) && st.LastError == ""
	if inSync {
		d.Pass("Rule synchronization", "The running proxy has the saved rules")
	} else {
		d.Fail("Rule synchronization", "The proxy has not confirmed the current rules").
			Fix("Wait briefly and rerun doctor. If it persists, run " + statusCommand + " locally for the reload error.")
	}
	if err := checks.listener(st.Address); err != nil {
		d.Fail("Loopback listener", "The reported proxy listener did not answer").
			Fix("Restart the proxy using its usual startup command, then rerun doctor.")
		return d
	}
	d.Pass("Loopback listener", "The local proxy answered")
	if st.PortChanged {
		d.Warn("Proxy port", "The proxy could not keep its saved port").
			Fix("Restart commands started with nashkan run and update any browser profile that uses a fixed proxy address.")
	}

	if inSync {
		reportDoctorRouting(d, st, statusCommand)
	}
	return d
}

func reportMissingProxy(d *doctorReport, defaultRules bool, checks doctorChecks) {
	switch {
	case !defaultRules:
		d.Fail("Proxy control", "No running proxy found for the selected rules").
			Fix("Start nashkan -rules PATH serve with the same file and your usual options.")
	case !checks.cgo:
		d.Fail("Background service", "This build cannot set up the macOS helper").
			Fix("Install the Xcode Command Line Tools and rebuild with CGO_ENABLED=1, then run nashkan setup.")
	case checks.installed():
		d.Fail("Background service", "An agent file is present, but no proxy answered").
			Fix("Wait about 10 seconds for launchd, then rerun doctor. If it persists, check Login Items & Extensions and run nashkan setup.")
	default:
		d.Fail("Proxy control", "No running proxy found for the default rules").
			Fix("Run nashkan setup for the background service, or start nashkan serve for a browser profile.")
	}
}

func reportDoctorRouting(d *doctorReport, st proxy.Status, statusCommand string) {
	d.Section("Routing")
	switch st.State {
	case proxy.StateApplied:
		d.Pass("macOS proxy setting", "The service reports that it published the PAC")
	case proxy.StateSetup:
		if st.StateReason == "the installed Nashkan helper has a different version" {
			d.Fail("Privileged helper", "The installed helper has a different version").
				Fix("Run nashkan setup from your login account to update the helper.")
		} else {
			d.Fail("Privileged helper", "The background service could not establish a helper session").
				Fix("Wait about 10 seconds and rerun doctor. If it persists, run nashkan setup from your login account.")
		}
	case proxy.StateSaved:
		reportDoctorPause(d, st.StateReason, statusCommand)
	case "":
		d.Info("macOS proxy setting", "The proxy did not report background-service state").
			Detail("For serve, check that your browser profile uses this proxy. For system, check the foreground command's output.")
	default:
		d.unknown("macOS proxy setting", "The service reported an unfamiliar state").
			Fix("Run " + statusCommand + " locally for details.")
	}

	if st.EnabledCount == 0 {
		return
	}
	switch {
	case st.NetworkError != "":
		d.Fail("Physical network", "The proxy could not configure a physical interface and DNS").
			Fix("Connect Wi-Fi or Ethernet and check its DNS settings. Run " + statusCommand + " locally for the network error.")
	case st.Network != "":
		d.Pass("Physical network", "The proxy has an interface and DNS configuration")
	default:
		d.unknown("Physical network", "The proxy did not report an interface or a discovery error").
			Fix("Wait for discovery, then rerun doctor or run " + statusCommand + " locally.")
	}
}

func reportDoctorPause(d *doctorReport, reason, statusCommand string) {
	const name = "macOS proxy setting"
	switch reason {
	case "no site is enabled":
		d.Info(name, "No PAC is needed while all rules are disabled")
	case "another macOS proxy, PAC or auto-discovery configuration is active":
		d.Fail(name, "Another macOS proxy, PAC or auto-discovery setting is active").
			Fix("Use an isolated browser profile, or turn off the other proxy if you control it.")
	case "another user is active on this Mac":
		d.Fail(name, "Another account is active at the Mac").
			Fix("Switch to the account that ran nashkan setup.")
	default:
		d.Fail(name, "The service reports that the PAC is not applied").
			Fix("Wait briefly and rerun doctor. If it persists, run " + statusCommand + " locally for the reason.")
	}
}
