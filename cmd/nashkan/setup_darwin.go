package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/curedbylethe/nashkan/internal/domainrules"
	"github.com/curedbylethe/nashkan/internal/proxy"
)

const (
	installCommand = "_install"
	removeCommand  = "_remove"

	sudoPath      = "/usr/bin/sudo"
	launchctlPath = "/bin/launchctl"
)

// service locates and controls the installed parts for one user. Tests replace
// the root folder, the owner of protected files and the command runner.
type service struct {
	root  string
	owner uint32
	home  string
	uid   uint32
	run   func(name string, args ...string) error
}

func newService(uid uint32, home string) service {
	return service{root: "/", home: home, uid: uid, run: runCommand}
}

func (s service) helperPath() string {
	return filepath.Join(s.root, "Library/PrivilegedHelperTools", helperLabel)
}

func (s service) daemonPlist() string {
	return filepath.Join(s.root, "Library/LaunchDaemons", helperLabel+".plist")
}

func (s service) agentPlist() string {
	return filepath.Join(s.home, "Library/LaunchAgents", agentLabel+".plist")
}

func (s service) agentDomain() string { return fmt.Sprintf("gui/%d", s.uid) }

func (s service) daemonJob() []byte {
	return plist(helperLabel, []string{s.helperPath(), helperCommand, strconv.FormatUint(uint64(s.uid), 10)},
		fmt.Sprintf(`	<key>Sockets</key>
	<dict>
		<key>%s</key>
		<dict>
			<key>SockPathName</key>
			<string>%s</string>
			<key>SockPathOwner</key>
			<integer>%d</integer>
			<key>SockPathMode</key>
			<integer>%d</integer>
		</dict>
	</dict>
`, helperSocketName, helperSocketPath, s.uid, 0600))
}

func (s service) agentJob(program string) []byte {
	return plist(agentLabel, []string{program, agentCommand}, `	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
`)
}

func plist(label string, arguments []string, extra string) []byte {
	var out bytes.Buffer
	out.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + label + `</string>
	<key>ProgramArguments</key>
	<array>
`)
	for _, argument := range arguments {
		out.WriteString("\t\t<string>")
		_ = xml.EscapeText(&out, []byte(argument))
		out.WriteString("</string>\n")
	}
	out.WriteString("\t</array>\n" + extra + "</dict>\n</plist>\n")
	return out.Bytes()
}

// setup installs or repairs the helper if needed, then starts program as the agent.
func (s service) setup(program string, info io.Writer) error {
	if err := s.checkHelper(); err != nil {
		fmt.Fprintf(info, "Nashkan needs a small helper that runs as root and tells macOS which sites to route (%v).\nmacOS asks for your password to install it.\n", err)
		if err := s.run(sudoPath, program, installCommand); err != nil {
			return fmt.Errorf("the helper is not installed: %w", err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(s.agentPlist()), 0755); err != nil {
		return err
	}
	if err := replaceFile(s.agentPlist(), bytes.NewReader(s.agentJob(program)), 0644, nil); err != nil {
		return err
	}
	return s.load(s.agentDomain(), agentLabel, s.agentPlist())
}

// checkHelper explains why the installed helper cannot serve this program and user.
func (s service) checkHelper() error {
	for _, path := range []string{s.helperPath(), s.daemonPlist()} {
		if err := s.checkProtected(path); errors.Is(err, os.ErrNotExist) {
			return errors.New("it is not installed yet")
		} else if err != nil {
			return err
		}
	}
	job, err := os.ReadFile(s.daemonPlist())
	if err != nil {
		return err
	}
	if !bytes.Equal(job, s.daemonJob()) {
		return errors.New("it is set up differently or for another user")
	}
	if s.run(s.helperPath(), helperVersionCommand, strconv.Itoa(proxy.HelperVersion)) != nil {
		return errors.New("this version needs a new one")
	}
	if s.run(launchctlPath, "print", "system/"+helperLabel) != nil {
		return errors.New("macOS has not loaded it")
	}
	return nil
}

// checkProtected reports whether only the owner can replace path.
func (s service) checkProtected(path string) error {
	for {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != s.owner || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0022 != 0 {
			return fmt.Errorf("%s must belong to root, and other users must not be able to change it", path)
		}
		if path == s.root {
			return nil
		}
		path = filepath.Dir(path)
	}
}

// installHelper runs as root. Every step can be repeated, and a failed copy
// leaves an earlier helper in place.
func (s service) installHelper(program string) error {
	source, err := os.Open(program)
	if err != nil {
		return err
	}
	defer source.Close()
	for _, path := range []string{s.helperPath(), s.daemonPlist()} {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		if err := s.checkProtected(filepath.Dir(path)); err != nil {
			return err
		}
	}
	if err := replaceFile(s.helperPath(), source, 0755, func(staged string) error {
		if err := s.run(staged, helperVersionCommand, strconv.Itoa(proxy.HelperVersion)); err != nil {
			return err
		}
		// If this step ends early from here on, setup sees that no helper is loaded.
		return s.unload("system/" + helperLabel)
	}); err != nil {
		return err
	}
	if err := replaceFile(s.daemonPlist(), bytes.NewReader(s.daemonJob()), 0644, nil); err != nil {
		return err
	}
	for _, path := range []string{s.helperPath(), s.daemonPlist()} {
		if err := s.checkProtected(path); err != nil {
			return err
		}
	}
	return s.load("system", helperLabel, s.daemonPlist())
}

// uninstall removes every installed part. program can be the helper itself.
func (s service) uninstall(program string) error {
	if err := s.unload(s.agentDomain() + "/" + agentLabel); err != nil {
		return err
	}
	if err := removeFiles(s.agentPlist()); err != nil {
		return err
	}
	_, helperErr := os.Lstat(s.helperPath())
	_, jobErr := os.Lstat(s.daemonPlist())
	if errors.Is(helperErr, os.ErrNotExist) && errors.Is(jobErr, os.ErrNotExist) &&
		s.run(launchctlPath, "print", "system/"+helperLabel) != nil {
		return nil
	}
	if err := s.run(sudoPath, program, removeCommand); err != nil {
		return fmt.Errorf("routing has stopped, but the helper is still installed; run uninstall again: %w", err)
	}
	return nil
}

// removeHelper runs as root.
func (s service) removeHelper() error {
	if err := s.unload("system/" + helperLabel); err != nil {
		return err
	}
	return removeFiles(s.daemonPlist(), filepath.Join(s.root, helperSocketPath), s.helperPath())
}

func (s service) load(domain, label, plistPath string) error {
	if err := s.unload(domain + "/" + label); err != nil {
		return err
	}
	return s.run(launchctlPath, "bootstrap", domain, plistPath)
}

// unload waits for the job to end, because launchctl can return before that.
func (s service) unload(target string) error {
	for attempt := range 40 {
		if s.run(launchctlPath, "print", target) != nil {
			return nil
		}
		if attempt > 0 {
			time.Sleep(250 * time.Millisecond)
		}
		_ = s.run(launchctlPath, "bootout", target)
	}
	return fmt.Errorf("macOS did not stop %s", target)
}

// replaceFile puts source at path in one step, after check accepts the new file.
func replaceFile(path string, source io.Reader, mode os.FileMode, check func(string) error) error {
	return stageFile(path, source, mode, func(staged, path string) error {
		if check != nil {
			if err := check(staged); err != nil {
				return err
			}
		}
		return os.Rename(staged, path)
	})
}

func stageFile(path string, source io.Reader, mode os.FileMode, publish func(string, string) error) error {
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := io.Copy(file, source); err != nil {
		return err
	}
	if err := file.Chmod(mode); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return publish(file.Name(), path)
}

func removeFiles(paths ...string) error {
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// runCommand is a variable so that tests cannot reach the real sudo and launchctl.
var runCommand = func(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	if name == sudoPath {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stderr, os.Stderr
		return cmd.Run()
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", filepath.Base(name), strings.Join(args, " "), err, bytes.TrimSpace(output))
	}
	return nil
}

// runAsRoot is the part of setup and uninstall that sudo starts.
func runAsRoot(step func(s service, program string) error) func([]string) error {
	return func([]string) error {
		uid, err := strconv.ParseUint(os.Getenv("SUDO_UID"), 10, 32)
		if os.Geteuid() != 0 || err != nil || uid == 0 {
			return errors.New("nashkan setup and nashkan uninstall start this step with sudo")
		}
		program, err := os.Executable()
		if err != nil {
			return err
		}
		return step(newService(uint32(uid), ""), program)
	}
}

func userService() (s service, program string, err error) {
	if os.Geteuid() == 0 {
		return s, "", errors.New("run this command without sudo; it asks for your password when needed")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return s, "", err
	}
	program, err = os.Executable()
	return newService(uint32(os.Getuid()), home), program, err
}

func serviceInstalled() bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	_, err = os.Stat(service{home: home}.agentPlist())
	return err == nil
}

func runSetup(store domainrules.Store, info io.Writer) error {
	if !hasHelper {
		return errors.New("setup requires a macOS build with CGO enabled")
	}
	// The agent cannot start with a rules file that it cannot read.
	if _, err := store.List(); err != nil {
		return err
	}
	s, program, err := userService()
	if err != nil {
		return err
	}
	if err := s.setup(program, info); err != nil {
		return err
	}
	st := waitForService(store.Path, 15*time.Second)
	switch {
	case st.State == "":
		return errors.New("the background service does not answer. Stop nashkan serve or nashkan system if one is running, allow Nashkan in System Settings > General > Login Items & Extensions, and run nashkan setup again")
	case st.State == proxy.StateSetup:
		return fmt.Errorf("setup is not complete: %s. Allow Nashkan in System Settings > General > Login Items & Extensions, and run nashkan setup again", st.StateReason)
	case st.State == proxy.StateApplied:
		fmt.Fprintln(info, "Nashkan is set up. Your enabled sites are applied to macOS. In Safari, open a new window.")
	case st.EnabledCount == 0:
		fmt.Fprintln(info, "Nashkan is set up. Add a site with: nashkan add example.com")
	default:
		fmt.Fprintf(info, "Nashkan is set up, but routing is paused: %s.\n", st.StateReason)
	}
	return nil
}

// waitForService returns early once the agent has nothing left to wait for.
func waitForService(rulesPath string, limit time.Duration) proxy.Status {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	for {
		st, err := proxy.QueryStatus(ctx, rulesPath)
		if err == nil && (st.State == proxy.StateApplied || st.State == proxy.StateSaved && st.EnabledCount == 0) {
			return st
		}
		select {
		case <-ctx.Done():
			return st
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func runUninstall(rulesPath string, deleteRules bool, info io.Writer) error {
	s, program, err := userService()
	if err != nil {
		return err
	}
	if err := s.uninstall(program); err != nil {
		return err
	}
	if !deleteRules {
		fmt.Fprintf(info, "Nashkan is uninstalled. Your rules stay in %s.\n", rulesPath)
		return nil
	}
	if err := deleteRulesFile(rulesPath); err != nil {
		return err
	}
	fmt.Fprintln(info, "Nashkan is uninstalled and your rules are deleted.")
	return nil
}

func deleteRulesFile(path string) error {
	// The saved path can be a link to the rules.
	target, err := domainrules.ResolvePath(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	dir, name := filepath.Split(target)
	if err := removeFiles(target, filepath.Join(dir, "."+name+".lock"), path); err != nil {
		return err
	}
	if hint := portPath(path); readPort(hint) != 0 {
		if err := removeFiles(hint); err != nil {
			return err
		}
	}
	_ = syscall.Rmdir(filepath.Dir(path)) // keeps a link, and a folder that holds anything else
	return nil
}
