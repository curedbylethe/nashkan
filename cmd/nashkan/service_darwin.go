package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/curedbylethe/nashkan/internal/domainrules"
	"github.com/curedbylethe/nashkan/internal/proxy"
)

const (
	agentCommand         = "_agent"
	helperCommand        = "_helper"
	helperVersionCommand = "_helper-version"

	agentLabel       = "com.github.curedbylethe.nashkan"
	helperLabel      = agentLabel + ".helper"
	helperSocketName = "Lease"
	helperSocketPath = "/var/run/" + helperLabel + ".sock"

	// launchd delays a job that ran for less than 10 seconds, so the helper lingers.
	helperIdle = 15 * time.Second

	programInterval = 5 * time.Second
	programGrace    = time.Minute
)

var errProgramGone = errors.New("the nashkan program is gone")

// checkHelperVersion succeeds if this program can be the helper of the given version.
func checkHelperVersion(args []string) error {
	if !hasHelper || len(args) != 1 || args[0] != strconv.Itoa(proxy.HelperVersion) {
		return errors.New("this program does not contain the requested helper")
	}
	return nil
}

func portPath(rules string) string {
	return filepath.Join(filepath.Dir(rules), "proxy-port")
}

const portPrefix = "nashkan-port="

func readPort(path string) uint16 {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return 0
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return 0
	}
	// Five digits and an optional newline, plus one byte to detect excess data.
	data, err := io.ReadAll(io.LimitReader(f, int64(len(portPrefix)+7)))
	if err != nil || len(data) > len(portPrefix)+6 || !strings.HasPrefix(string(data), portPrefix) {
		return 0
	}
	port, err := strconv.ParseUint(strings.TrimSuffix(string(data[len(portPrefix):]), "\n"), 10, 16)
	if err != nil || port < 1024 {
		return 0
	}
	return uint16(port)
}

func savePort(rules string, port uint16) {
	path := portPath(rules)
	data := strings.NewReader(portPrefix + strconv.Itoa(int(port)) + "\n")
	_ = stageFile(path, data, 0600, publishPort)
}

func publishPort(staged, path string) error {
	// Only replace a known hint. Link fails if another file appears first.
	if readPort(path) == 0 {
		return os.Link(staged, path)
	}
	return os.Rename(staged, path)
}

// runAgent routes the default rules until its program is gone. It returns an
// error after any other end, which makes launchd start it again.
func runAgent([]string) error {
	path, err := defaultRulesPath()
	if err != nil {
		return err
	}
	if err := (domainrules.Store{Path: path, CreateDir: true}).Create(); err != nil {
		return err
	}
	program, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := watchProgram(ctx, program, programInterval, programGrace)
	defer cancel()
	save := func(port uint16) { savePort(path, port) }
	if err := proxy.ServeAgent(ctx, path, helperSocketPath, readPort(portPath(path)), save); err != nil {
		return err
	}
	if cause := context.Cause(ctx); !errors.Is(cause, errProgramGone) {
		return fmt.Errorf("the agent stopped: %v", cause)
	}
	return nil
}

// watchProgram ends the returned context with errProgramGone after path has
// been missing for the grace time. An upgrade replaces the file sooner.
func watchProgram(ctx context.Context, path string, interval, grace time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		seen := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				seen = time.Now()
			} else if time.Since(seen) >= grace {
				cancel(errProgramGone)
				return
			}
		}
	}()
	return ctx, func() { cancel(nil) }
}
