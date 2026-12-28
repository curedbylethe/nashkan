package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/curedbylethe/nashkan/internal/proxy"
)

func runThroughProxy(path string, args []string, errOut io.Writer) int {
	flags := flag.NewFlagSet("nashkan run", flag.ContinueOnError)
	flags.SetOutput(errOut)
	ignore := flags.Bool("ignore-pause", false, "Run even when macOS routing is paused")
	flags.Usage = func() {
		fmt.Fprintln(errOut, "Usage: nashkan [-rules path] run [-ignore-pause] [--] COMMAND [ARGUMENT...]")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 125
	}
	if flags.Arg(0) == "" || path == "" {
		flags.Usage()
		return 125
	}
	fail := func(code int, err error) int { fmt.Fprintln(errOut, "nashkan:", err); return code }
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	st, err := proxy.QueryStatus(ctx, path)
	if err != nil {
		return fail(125, fmt.Errorf("%w; run nashkan setup or start nashkan serve with the same rules file", err))
	}
	if err := checkRunStatus(st, *ignore); err != nil {
		return fail(125, err)
	}
	if _, ok := compareSavedRules(path, st); !ok {
		return fail(125, errors.New("the running proxy has not loaded the saved rules; check nashkan status"))
	}
	env, err := runEnvironment(os.Environ(), "http://"+st.Address)
	if err != nil {
		return fail(125, err)
	}
	name := flags.Arg(0)
	program, err := exec.LookPath(name)
	if errors.Is(err, exec.ErrNotFound) {
		// LookPath skips non-executable files during a PATH search.
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			if _, e := os.Stat(filepath.Join(dir, name)); e == nil {
				return fail(126, fmt.Errorf("%s is not executable", name))
			}
		}
		return fail(127, err)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return fail(127, err)
	}
	if err != nil {
		return fail(126, err)
	}
	err = syscall.Exec(program, flags.Args(), env)
	if errors.Is(err, syscall.ENOEXEC) {
		// Like execvp, let the shell read an executable script without a shebang.
		err = syscall.Exec("/bin/sh", append([]string{"sh", "--", program}, flags.Args()[1:]...), env)
	}
	return fail(126, fmt.Errorf("%s: %w", name, err))
}

func checkRunStatus(st proxy.Status, ignore bool) error {
	if st.Address == "" {
		return errors.New("the running proxy does not report its address; run nashkan setup")
	}
	addr, err := netip.ParseAddrPort(st.Address)
	if err != nil || !addr.Addr().IsLoopback() || addr.Port() == 0 {
		return errors.New("invalid proxy address; restart Nashkan")
	}
	if st.LastError != "" {
		return fmt.Errorf("fix the rules file: %s", st.LastError)
	}
	if (st.State == "" || st.State == proxy.StateApplied) && st.StateReason == "" {
		return nil
	}
	// The helper reports both pauses and failures as text. Only these exact
	// replies allow an override, even when a newer helper adds another reason.
	if st.State == proxy.StateSaved {
		switch st.StateReason {
		case "another user is active on this Mac", "another macOS proxy, PAC or auto-discovery configuration is active", "no site is enabled":
			if ignore {
				return nil
			}
			return fmt.Errorf("paused: %s; use -ignore-pause to run anyway", st.StateReason)
		}
	}
	return fmt.Errorf("%s: %s; check nashkan status or run nashkan setup", st.State, st.StateReason)
}

func runEnvironment(env []string, url string) ([]string, error) {
	var out, bypass, conflicts []string
	seen := make(map[string]bool)
	add := func(host string) {
		if !seen[host] {
			seen[host] = true
			bypass = append(bypass, host)
		}
	}
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		switch key {
		case "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy":
			if value != "" && value != url {
				conflicts = append(conflicts, key)
			}
			if key == "ALL_PROXY" || key == "all_proxy" {
				out = append(out, entry)
			}
		case "NO_PROXY", "no_proxy":
			for _, host := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
				if host == "*" {
					return nil, fmt.Errorf("cannot combine * in %s with other bypass entries", key)
				}
				add(host)
			}
		case "NODE_USE_ENV_PROXY":
		default:
			out = append(out, entry)
		}
	}
	if len(conflicts) > 0 {
		slices.Sort(conflicts)
		return nil, fmt.Errorf("conflicting proxy settings; try env -u %s nashkan run ...", strings.Join(conflicts, " -u "))
	}
	add("localhost")
	add("127.0.0.1")
	add("::1")
	list := strings.Join(bypass, ",")
	return append(out, "HTTPS_PROXY="+url, "https_proxy="+url, "NO_PROXY="+list, "no_proxy="+list, "NODE_USE_ENV_PROXY=1"), nil
}
