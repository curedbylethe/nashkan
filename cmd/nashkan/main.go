package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"

	"golang.org/x/term"

	"github.com/curedbylethe/nashkan/internal/domainrules"
	"github.com/curedbylethe/nashkan/internal/proxy"
)

const browserApply = "Browser reload required. Restart the browser proxy, then update the cmux profile and open a fresh tab, or relaunch your PAC-enabled browser with the new PAC URL."

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, out, errOut io.Writer) int {
	flags := flag.NewFlagSet("nashkan", flag.ContinueOnError)
	flags.SetOutput(errOut)
	defaultPath, pathErr := defaultRulesPath()
	path := flags.String("rules", defaultPath, "Path to the rules file")
	showVersion := flags.Bool("version", false, "Print the version and exit")
	flags.Usage = func() {
		fmt.Fprintln(errOut, "Usage: nashkan [-rules path] [list|tui]")
		fmt.Fprintln(errOut, "       nashkan [-rules path] {add|remove|enable|disable} DOMAIN")
		fmt.Fprintln(errOut, "       nashkan [-rules path] serve -interface NAME -resolver IP [-port N]")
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
	if *path == "" && pathErr != nil {
		fmt.Fprintf(errOut, "nashkan: find the default rules file: %v (use -rules to select one)\n", pathErr)
		return 1
	}
	command := flags.Arg(0)
	if command == "" && flags.NArg() == 0 && interactive(out) {
		command = "tui"
	}
	if command == "" || *path == "" {
		flags.Usage()
		return 2
	}

	store := domainrules.Store{Path: *path, CreateDir: *path == defaultPath}
	notice := ""
	if store.CreateDir {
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
	case "tui":
		if flags.NArg() > 1 {
			flags.Usage()
			return 2
		}
		err = runTUI(store, notice)
	case "serve":
		serve := flag.NewFlagSet("nashkan [-rules path] serve", flag.ContinueOnError)
		serve.SetOutput(errOut)
		interfaceName := serve.String("interface", "", "Physical interface for enabled domains, for example en0")
		resolver := serve.String("resolver", "", "IP address of the physical network's DNS resolver")
		port := serve.Uint("port", 0, "Loopback port (0 chooses a free port)")
		if err := serve.Parse(flags.Args()[1:]); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
		if serve.NArg() != 0 || *interfaceName == "" || *resolver == "" || *port > 65535 {
			serve.Usage()
			return 2
		}
		err = proxy.Serve(out, *path, *interfaceName, *resolver, uint16(*port))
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
				fmt.Fprintln(errOut, browserApply)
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
		return fmt.Sprintf("Added %s and enabled it.", host)
	case domainrules.Remove:
		return fmt.Sprintf("Removed %s.", host)
	default:
		return fmt.Sprintf("%s is %s.", host, stateLabel(operation == domainrules.Enable))
	}
}
