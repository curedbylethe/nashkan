//go:build cgo

package netpath

import (
	"context"
	"testing"
	"time"
)

func TestWatchReportsAndStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reports := 0
	done, err := Watch(ctx, "", true, func(path Path, err error) {
		reports++
		if err == nil && (path.Index == 0 || len(path.Resolvers) == 0) {
			t.Errorf("incomplete path %+v", path)
		}
		// The result depends on the network of the machine that runs the test.
		t.Logf("path=%v err=%v", path, err)
	})
	if err != nil {
		t.Fatal(err)
	}
	if reports == 0 {
		t.Fatal("Watch returned before the first report")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Watch did not stop")
	}
}

func TestLookupObeysCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if addresses, err := (Path{Index: 1, IPv4: true}).Lookup(ctx, "example.com."); err == nil {
		t.Fatalf("canceled lookup returned %v", addresses)
	}
}
