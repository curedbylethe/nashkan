package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/curedbylethe/nashkan/internal/domainrules"
)

const browserApply = "Browser reload required. Restart the browser proxy, then update the cmux profile and open a fresh tab, or relaunch your PAC-enabled browser with the new PAC URL."

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, out, errOut io.Writer) int {
	flags := flag.NewFlagSet("nashkan", flag.ContinueOnError)
	flags.SetOutput(errOut)
	path := flags.String("rules", "rules.json", "Path to the browser proxy's rule file")
	flags.Usage = func() {
		fmt.Fprintln(errOut, "Usage: nashkan [-rules path] {list|tui}")
		fmt.Fprintln(errOut, "       nashkan [-rules path] {add|remove|enable|disable} DOMAIN")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() == 0 || *path == "" {
		flags.Usage()
		return 2
	}

	store := domainrules.Store{Path: *path}
	command := flags.Arg(0)
	var err error
	switch domainrules.Operation(command) {
	case "list":
		if flags.NArg() != 1 {
			flags.Usage()
			return 2
		}
		err = list(store, out)
	case "tui":
		if flags.NArg() != 1 {
			flags.Usage()
			return 2
		}
		err = runTUI(store)
	case domainrules.Add, domainrules.Remove, domainrules.Enable, domainrules.Disable:
		if flags.NArg() != 2 {
			flags.Usage()
			return 2
		}
		var host string
		var changed bool
		host, changed, err = store.Update(domainrules.Operation(command), flags.Arg(1))
		if err == nil {
			if changed {
				fmt.Fprintln(errOut, updateMessage(domainrules.Operation(command), host))
				fmt.Fprintln(errOut, browserApply)
			} else {
				fmt.Fprintf(errOut, "%s is already %s.\n", host, stateLabel(command == string(domainrules.Enable)))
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
