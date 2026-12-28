package proxy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// movedConn reports a local address that this Mac no longer has.
type movedConn struct{ net.Conn }

func (movedConn) LocalAddr() net.Addr { return &net.TCPAddr{IP: net.ParseIP("192.0.2.55"), Port: 1} }

func TestSelectedNetworkChanges(t *testing.T) {
	origin := startEchoOrigin(t)
	rulesPath := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(rulesPath, []byte(`{"site.test":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	dials := make(chan string, 8)
	record := func(name string) func(string) { return func(string) { dials <- name } }
	onNetwork := func(name string) upstream {
		up := staticUpstream("selected", "11.0.0.1", origin.Addr().String(), record(name))
		up.network = name
		return up
	}
	connect := func(ls *liveServer, host, want string) net.Conn {
		t.Helper()
		conn, _, resp := openConnect(t, ls.Addr(), host, "")
		if got := <-dials; resp.StatusCode != http.StatusOK || got != want {
			t.Fatalf("%s: status %d through %s, want %s", host, resp.StatusCode, got, want)
		}
		return conn
	}

	wifi := onNetwork("wifi")
	dial := wifi.dial
	wifi.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		return movedConn{conn}, err
	}
	ls := startTestLiveServer(t, rulesPath, onNetwork("lan"),
		staticUpstream("ordinary", "11.0.0.2", origin.Addr().String(), record("ordinary")))

	kept := connect(ls, "site.test", "lan")
	defer kept.Close()
	ls.proxy.setSelected(wifi)
	stale := connect(ls, "site.test", "wifi")
	defer stale.Close()

	// No network: selected requests fail with the reason and never use another path.
	ls.proxy.setSelected(upstream{label: "selected", err: errors.New("Wi-Fi has no DNS server")})
	_ = stale.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := stale.Read(make([]byte, 1)); !errors.Is(err, io.EOF) && !strings.Contains(err.Error(), "reset") {
		t.Fatalf("tunnel with a lost local address stayed open: %v", err)
	}
	if st := ls.Status(); st.Network != "" || st.NetworkError != "Wi-Fi has no DNS server" {
		t.Fatalf("status %+v", st)
	}
	failed, reader, resp := openConnect(t, ls.Addr(), "site.test", "")
	defer failed.Close()
	body := make([]byte, 200)
	n, _ := io.ReadAtLeast(io.MultiReader(resp.Body, reader), body, 1)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(body[:n]), "Wi-Fi has no DNS server") || len(dials) != 0 {
		t.Fatalf("status %d body %q dials %d", resp.StatusCode, body[:n], len(dials))
	}
	defer connect(ls, "other.test", "ordinary").Close()

	// A tunnel whose local address remains keeps working, and recovery needs no restart.
	ls.proxy.setSelected(onNetwork("hotspot"))
	defer connect(ls, "site.test", "hotspot").Close()
	if _, err := kept.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	_ = kept.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(kept, make([]byte, 1)); err != nil {
		t.Fatalf("tunnel with a current local address closed: %v", err)
	}
}

func TestDiscoveryStartsAndStops(t *testing.T) {
	rulesPath := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(rulesPath, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	ls, err := startConfiguredServer(context.Background(), serverConfig{rulesPath: rulesPath, agent: true}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if st := ls.Status(); st.State != StateSetup || st.Address != ls.Addr() {
		t.Errorf("before lease: %+v", st)
	}
	// Either result is valid: it depends on the network of the machine.
	if st := ls.Status(); (st.Network == "") == (st.NetworkError == "") {
		t.Errorf("status %+v", st)
	}
	stopped := make(chan struct{})
	go func() { _ = ls.Close(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop")
	}
}

func TestAgentPortRetry(t *testing.T) {
	rules := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(rules, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, release := range []bool{true, false} {
		old, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := uint16(old.Addr().(*net.TCPAddr).Port)
		held, err := old.(*net.TCPListener).File()
		old.Close()
		if err != nil {
			t.Fatal(err)
		}
		defer held.Close()
		cfg := serverConfig{rulesPath: rules, port: port}
		if ls, err := startServer(t.Context(), cfg); err == nil {
			ls.Close()
			t.Fatal("foreground server changed ports")
		}
		cfg.agent = true
		if release {
			time.AfterFunc(60*time.Millisecond, func() { held.Close() })
		}
		start := time.Now()
		ls, err := startServer(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		elapsed := time.Since(start)
		st := ls.Status()
		ls.Close()
		t.Logf("released=%t changed=%t startup=%v", release, st.PortChanged, elapsed)
		if (st.Address == old.Addr().String()) != release || st.PortChanged == release {
			t.Fatalf("release=%t status=%+v", release, st)
		}
		if !release && (elapsed < 250*time.Millisecond || elapsed > time.Second) {
			t.Fatalf("retry took %v", elapsed)
		}
		if release {
			if c, err := net.DialTimeout("tcp4", st.Address, time.Second); err == nil {
				c.Close()
				t.Fatal("listener survived shutdown")
			} else if !errors.Is(err, syscall.ECONNREFUSED) {
				t.Fatal(err)
			}
		}
	}
}
