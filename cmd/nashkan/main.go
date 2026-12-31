package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/curedbylethe/nashkan/internal/domainrules"
	"github.com/curedbylethe/nashkan/internal/proxy"
)

const systemWorkerCommand = "_system-worker"

// Nashkan and launchd start these roles. They are not part of the user interface.
var roles = map[string]func([]string) error{
	systemWorkerCommand:  systemWorker,
	helperCommand:        runHelper,
	helperVersionCommand: checkHelperVersion,
	agentCommand:         runAgent,
	installCommand:       runAsRoot(service.installHelper),
	removeCommand:        runAsRoot(func(s service, _ string) error { return s.removeHelper() }),
}

func main() {
	if len(os.Args) > 1 {
		if role, ok := roles[os.Args[1]]; ok {
			if err := role(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "nashkan: %v\n", err)
				os.Exit(1)
			}
			return
		}
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, out, errOut io.Writer) int {
	flags := flag.NewFlagSet("nashkan", flag.ContinueOnError)
	flags.SetOutput(errOut)
	defaultPath, pathErr := defaultRulesPath()
	path := flags.String("rules", defaultPath, "Path to the rules file")
	showVersion := flags.Bool("version", false, "Print the version and exit")
	flags.Usage = func() {
		fmt.Fprintln(errOut, "Usage: nashkan [-rules path] [list|tui|status]")
		fmt.Fprintln(errOut, "       nashkan [-rules path] doctor [--json]")
		fmt.Fprintln(errOut, "       nashkan [-rules path] {add|remove|enable|disable} DOMAIN")
		fmt.Fprintln(errOut, "       nashkan [-rules path] run [-ignore-pause] [--] COMMAND [ARGUMENT...]")
		fmt.Fprintln(errOut, "       nashkan setup")
		fmt.Fprintln(errOut, "       nashkan uninstall [-delete-rules]")
		fmt.Fprintln(errOut, "       nashkan [-rules path] serve [-interface NAME] [-resolver IP] [-port N]")
		fmt.Fprintln(errOut, "       sudo nashkan [-rules path] system [-interface NAME] [-resolver IP] [-port N]")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *showVersion {
		// Go records the module version for tagged, go install and Git checkout builds.
		if build, ok := debug.ReadBuildInfo(); ok {
			fmt.Fprintln(out, "nashkan", build.Main.Version)
			return 0
		}
		fmt.Fprintln(errOut, "nashkan: this build has no version information")
		return 1
	}
	command := flags.Arg(0)
	if command == "run" {
		return runThroughProxy(*path, flags.Args()[1:], errOut)
	}
	if command == "doctor" {
		emptyRules := false
		flags.Visit(func(f *flag.Flag) {
			emptyRules = emptyRules || f.Name == "rules" && *path == ""
		})
		if emptyRules {
			fmt.Fprintln(errOut, "nashkan: -rules requires a nonempty path")
			return 2
		}
		store := domainrules.Store{Path: *path, CreateDir: *path == defaultPath && pathErr == nil}
		return runDoctor(store, flags.Args()[1:], out, errOut)
	}
	if command != "system" && *path == "" && pathErr != nil {
		fmt.Fprintf(errOut, "nashkan: find the default rules file: %v (use -rules to select one)\n", pathErr)
		return 1
	}
	if command == "" && flags.NArg() == 0 && interactive(out) {
		command = "tui"
	}
	if command == "" || (command != "system" && *path == "") {
		flags.Usage()
		return 2
	}

	store := domainrules.Store{Path: *path, CreateDir: *path == defaultPath}
	notice := ""
	if store.CreateDir && command != "system" {
		notice = unusedRulesNotice(defaultPath)
	}
	if notice != "" {
		fmt.Fprintf(errOut, "%s\nRules are now saved in %s.\n", notice, defaultPath)
	}
	var err error
	switch domainrules.Operation(command) {
	case "list":
		if flags.NArg() != 1 {
			flags.Usage()
			return 2
		}
		err = list(store, out)
	case "status":
		if flags.NArg() != 1 {
			flags.Usage()
			return 2
		}
		err = printStatus(store, out)
	case "setup", "uninstall":
		sub := flag.NewFlagSet("nashkan "+command, flag.ContinueOnError)
		sub.SetOutput(errOut)
		deleteRules := false
		if command == "uninstall" {
			sub.BoolVar(&deleteRules, "delete-rules", false, "Also delete your saved rules")
		}
		if err := sub.Parse(flags.Args()[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
		if sub.NArg() != 0 {
			sub.Usage()
			return 2
		}
		if *path != defaultPath {
			fmt.Fprintf(errOut, "nashkan: the background service always uses %s; omit -rules\n", defaultPath)
			return 2
		}
		if command == "setup" {
			err = runSetup(store, errOut)
		} else {
			err = runUninstall(*path, deleteRules, errOut)
		}
	case "tui":
		if flags.NArg() > 1 {
			flags.Usage()
			return 2
		}
		err = runTUI(store, notice)
	case "serve", "system":
		serve := flag.NewFlagSet("nashkan [-rules path] "+command, flag.ContinueOnError)
		serve.SetOutput(errOut)
		interfaceName := serve.String("interface", "", "Physical interface for enabled domains (default: found automatically)")
		resolver := serve.String("resolver", "", "IP address of the physical network's DNS resolver (default: found automatically)")
		port := serve.Uint("port", 0, "Loopback port (0 chooses a free port)")
		if err := serve.Parse(flags.Args()[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
		// An empty value is usually an unset shell variable, not a request for discovery.
		emptyFlag := false
		serve.Visit(func(f *flag.Flag) { emptyFlag = emptyFlag || f.Value.String() == "" })
		if serve.NArg() != 0 || emptyFlag || *port > 65535 {
			serve.Usage()
			return 2
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if command == "serve" {
			err = proxy.ServeContext(ctx, out, *path, *interfaceName, *resolver, uint16(*port))
		} else {
			var explicitPath string
			explicit := false
			flags.Visit(func(f *flag.Flag) {
				if f.Name == "rules" {
					explicit, explicitPath = true, *path
				}
			})
			if explicit && explicitPath == "" {
				fmt.Fprintln(errOut, "nashkan: -rules requires a nonempty path")
				return 2
			}
			err = runSystem(ctx, out, errOut, explicitPath, *interfaceName, *resolver, uint16(*port))
		}
	case domainrules.Add, domainrules.Remove, domainrules.Enable, domainrules.Disable:
		if flags.NArg() != 2 {
			flags.Usage()
			return 2
		}
		var res domainrules.UpdateResult
		res, err = store.Update(domainrules.Operation(command), flags.Arg(1))
		if err == nil {
			if res.Changed {
				fmt.Fprintln(errOut, updateMessage(domainrules.Operation(command), res.Host))
				fmt.Fprintln(errOut, syncProxyMessage(store.Path, domainrules.Operation(command), res.Digest))
			} else {
				fmt.Fprintf(errOut, "%s is already %s.\n", res.Host, stateLabel(command == string(domainrules.Enable)))
			}
		}
	default:
		fmt.Fprintf(errOut, "Unknown command %q.\n", command)
		flags.Usage()
		return 2
	}
	if err != nil {
		fmt.Fprintf(errOut, "nashkan: %v\n", err)
		return 1
	}
	return 0
}

func interactive(out io.Writer) bool {
	file, ok := out.(*os.File)
	return ok && term.IsTerminal(int(file.Fd())) && term.IsTerminal(int(os.Stdin.Fd()))
}

// defaultRulesPath is the same file for every working directory.
func defaultRulesPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "Nashkan", "rules.json"), nil
}

// unusedRulesNotice points out a rules.json in the current directory, which was
// the default before rules moved to one file per user.
func unusedRulesNotice(defaultPath string) string {
	old, err := os.Stat("rules.json")
	if err != nil {
		return ""
	}
	if current, err := os.Stat(defaultPath); err == nil && os.SameFile(old, current) {
		return ""
	}
	return "rules.json in this folder is not used. To use it, run: nashkan -rules rules.json"
}

func compareSavedRules(path string, st proxy.Status) (string, bool) {
	resolved, err := domainrules.ResolvePath(path)
	if err != nil {
		return "unavailable", false
	}
	rules, err := domainrules.Read(resolved)
	if err != nil {
		return "unavailable", false
	}
	digest := domainrules.Digest(rules)
	return digest, st.RulesDigest == digest && st.LastError == ""
}

func printStatus(store domainrules.Store, out io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	st, err := proxy.QueryStatus(ctx, store.Path)
	if errors.Is(err, proxy.ErrProxyNotRunning) {
		if !store.CreateDir {
			return fmt.Errorf("no running proxy found for %s; start nashkan serve", store.Path)
		}
		state, advice := proxy.StateSetup, "run nashkan setup"
		if serviceInstalled() {
			state, advice = proxy.StateSaved, "macOS starts the background service again within about 10 seconds; if this message stays, run nashkan setup"
		}
		if _, err := fmt.Fprintf(out, "state=%s\n", state); err != nil {
			return err
		}
		// The service cannot start with a rules file that it cannot read.
		if _, err := store.List(); err != nil {
			return err
		}
		return fmt.Errorf("no running proxy found; %s", advice)
	}
	if err != nil {
		return err
	}
	savedDigest, inSync := compareSavedRules(store.Path, st)
	if st.State == proxy.StateApplied && !inSync {
		st.State, st.StateReason = proxy.StateSaved, "the background service has not loaded the saved rules"
	}
	if st.State != "" {
		if _, err := fmt.Fprintf(out, "state=%s\n", st.State); err != nil {
			return err
		}
	}
	if st.StateReason != "" {
		if _, err := fmt.Fprintf(out, "state_reason=%s\n", st.StateReason); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(out,
		"rules_digest=%s\nsaved_digest=%s\nin_sync=%t\nrules=%d\nenabled=%d\ntunnels_selected=%d\ntunnels_ordinary=%d\n",
		st.RulesDigest, savedDigest, inSync, st.RuleCount, st.EnabledCount, st.SelectedTunnels, st.OrdinaryTunnels,
	); err != nil {
		return err
	}
	if st.Address != "" {
		if _, err := fmt.Fprintf(out, "address=%s\nport_changed=%t\n", st.Address, st.PortChanged); err != nil {
			return err
		}
	}
	if st.Network != "" {
		if _, err := fmt.Fprintf(out, "network=%s\n", st.Network); err != nil {
			return err
		}
	}
	if st.NetworkError != "" {
		if _, err := fmt.Fprintf(out, "network_error=%s\n", st.NetworkError); err != nil {
			return err
		}
	}
	if st.LastError != "" {
		if _, err := fmt.Fprintf(out, "last_error=%s\n", st.LastError); err != nil {
			return err
		}
	}
	return nil
}

func syncProxyMessage(rulesPath string, operation domainrules.Operation, digest string) string {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	st, err := proxy.RequestReload(ctx, rulesPath)
	if errors.Is(err, proxy.ErrProxyNotRunning) {
		return "No running proxy found for this rules file. Run nashkan setup to route your default rules in the background, or start nashkan serve. In Safari, open a new window after enabling a site."
	}
	if st.LastError != "" {
		return fmt.Sprintf("Saved, but the running proxy kept its previous rules: %s", st.LastError)
	}
	if err != nil {
		return fmt.Sprintf("Saved, but could not confirm with the running proxy: %v", err)
	}
	if st.RulesDigest != digest {
		return "Saved, and the running proxy loaded a newer rules snapshot from another change."
	}
	if operation == domainrules.Disable {
		return "Loaded by the running proxy and closed open selected tunnels. Open a fresh tab if a page shows cached content."
	}
	switch st.State {
	case proxy.StateApplied:
		return "Applied to macOS. New connections use it shortly. Open a new window in Safari; pages that are already open can keep their old route."
	case proxy.StateSetup:
		return fmt.Sprintf("Saved. Setup needed: %s. Run nashkan setup.", st.StateReason)
	case proxy.StateSaved:
		return fmt.Sprintf("Saved, but not applied to macOS: %s.", st.StateReason)
	}
	return "Loaded by the running proxy. Open a fresh tab in cmux, or a new window in Safari; inline PAC browsers still need a new PAC URL."
}

func list(store domainrules.Store, out io.Writer) error {
	entries, err := store.List()
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if _, err := fmt.Fprintf(out, "%s\t%s\n", entry.Host, stateLabel(entry.Enabled)); err != nil {
			return err
		}
	}
	return nil
}

func stateLabel(enabled bool) string {
	if enabled {
		return "enabled"
	}
	return "disabled"
}

func updateMessage(operation domainrules.Operation, host string) string {
	switch operation {
	case domainrules.Add:
		return fmt.Sprintf("Added and enabled %s and its subdomains.", host)
	case domainrules.Remove:
		return fmt.Sprintf("Removed %s.\nParent rules can still apply.", host)
	default:
		return fmt.Sprintf("%s is %s.", host, stateLabel(operation == domainrules.Enable))
	}
}
