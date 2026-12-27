//go:build cgo

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestSystemRequiresSudo(t *testing.T) {
	t.Setenv("SUDO_UID", "")
	var out, errOut bytes.Buffer
	got := run([]string{"system", "-interface", "en0", "-resolver", "192.0.2.1"}, &out, &errOut)
	if got != 1 || !strings.Contains(errOut.String(), "with sudo") {
		t.Fatalf("system returned %d and %q", got, errOut.String())
	}
}

func TestPublisherValidatesAndStopsOnConflict(t *testing.T) {
	const url = "http://127.0.0.1:8080/pac/ABCDEFGHIJKLMNOPQRSTUVWXYZ/1.pac"
	conflict := errors.New("another macOS proxy is active")
	for _, tc := range []struct {
		name, input string
		want        string
		valid       bool
		disconnect  bool
	}{
		{"conflict", url, conflict.Error(), true, false},
		{"worker shutdown", url, "EOF", true, true},
		{"external", strings.Replace(url, "127.0.0.1", "127.0.0.2", 1), "invalid loopback PAC address", false, false},
		{"port", strings.Replace(url, "8080", "99999", 1), "invalid loopback PAC port", false, false},
		{"oversized", strings.Repeat("x", 300), "buffer full", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent, worker := net.Pipe()
			defer worker.Close()
			done := make(chan error, 1)
			called := 0
			withdrawn := false
			go func() {
				defer parent.Close()
				done <- awaitPAC(parent, func(got string) error {
					called++
					if got != url {
						t.Errorf("unexpected publication %q", got)
					}
					if called > 1 {
						return conflict
					}
					return nil
				}, func() { withdrawn = true })
			}()
			_ = worker.SetDeadline(time.Now().Add(time.Second))
			_, _ = io.WriteString(worker, tc.input+"\n")
			if tc.valid {
				var ack [1]byte
				if _, err := io.ReadFull(worker, ack[:]); err != nil || ack[0] != 1 {
					t.Fatalf("missing acknowledgment: %v", err)
				}
				if tc.disconnect {
					_ = worker.Close()
				} else {
					_, _ = io.WriteString(worker, tc.input+"\n")
				}
			}
			if err := <-done; err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("publisher error = %v, want %q", err, tc.want)
			}
			if !withdrawn {
				t.Fatal("publisher returned before withdrawing its entry")
			}
			if !tc.valid && called != 0 {
				t.Fatal("publisher accepted invalid input")
			}
		})
	}
}

func TestWorkerCancelsWhenPublisherDiesBetweenChecks(t *testing.T) {
	parent, worker := net.Pipe()
	defer worker.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = readPublisher(ctx, worker, cancel)
	_ = parent.Close()
	<-ctx.Done()
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("worker kept running after the publisher disconnected: %v", ctx.Err())
	}
}

func TestHelperNeedsItsUserAndRoot(t *testing.T) {
	// No account has this ID, so this never reaches publication.
	entry := &pacEntry{uid: 1<<31 - 7}
	defer entry.Withdraw()
	if err := entry.Publish("http://127.0.0.1:1/x.pac"); err == nil || !strings.Contains(err.Error(), "another user") {
		t.Fatalf("published for an inactive user: %v", err)
	}
	if err := runHelper([]string{"501"}); err == nil {
		t.Fatal("helper ran outside launchd")
	}
}
