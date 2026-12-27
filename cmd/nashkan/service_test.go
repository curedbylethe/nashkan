package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMissingProgramEndsTheAgentAfterAGracePeriod(t *testing.T) {
	const interval, grace = 5 * time.Millisecond, 300 * time.Millisecond
	program := filepath.Join(t.TempDir(), "nashkan")
	install := func() {
		t.Helper()
		if err := os.WriteFile(program, nil, 0700); err != nil {
			t.Fatal(err)
		}
	}
	install()
	ctx, cancel := watchProgram(context.Background(), program, interval, grace)
	defer cancel()

	// An upgrade removes the file and puts another one in its place.
	if err := os.Remove(program); err != nil {
		t.Fatal(err)
	}
	time.Sleep(grace / 4)
	install()
	select {
	case <-ctx.Done():
		t.Fatal("an upgrade ended the agent")
	case <-time.After(2 * grace):
	}

	if err := os.Remove(program); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	select {
	case <-ctx.Done():
	case <-time.After(10 * grace):
		t.Fatal("the agent outlived its program")
	}
	if elapsed := time.Since(start); elapsed < grace/2 {
		t.Fatalf("ended after only %v", elapsed)
	}
	if !errors.Is(context.Cause(ctx), errProgramGone) {
		t.Fatalf("cause = %v", context.Cause(ctx))
	}
}
