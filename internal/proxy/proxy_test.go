package proxy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func startEchoOrigin(t *testing.T) net.Listener {
	t.Helper()
	origin, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = origin.Close() })
	go func() {
		for {
			conn, err := origin.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	return origin
}

func openConnect(t *testing.T, proxyAddr, host, trailing string) (net.Conn, *bufio.Reader, *http.Response) {
	t.Helper()
	return openConnectTarget(t, proxyAddr, host+":443", trailing)
}

func openConnectTarget(t *testing.T, proxyAddr, target, trailing string) (net.Conn, *bufio.Reader, *http.Response) {
	t.Helper()
	conn, err := net.Dial("tcp", proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n%s", target, target, trailing)
	reader := bufio.NewReader(conn)
	reply, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	return conn, reader, reply
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestConnectRoutes(t *testing.T) {
	origin := startEchoOrigin(t)
	selectedIP := "11.0.0.1:443"
	ordinaryIP := "11.0.0.2:443"
	initial := map[string]bool{"selected.test": true, "except.selected.test": false, "disabled.test": false, "fail.test": true, "unreachable.test": true}
	var lookups atomic.Int32
	selectedResolve := func(_ context.Context, _, host string) ([]netip.Addr, error) {
		lookups.Add(1)
		if host == "blocked.selected.test." {
			return []netip.Addr{netip.MustParseAddr("100.64.0.1"), netip.MustParseAddr("2001:db8::1")}, nil
		}
		if host == "fail.test." {
			return nil, fmt.Errorf("resolver unavailable")
		}
		return []netip.Addr{netip.MustParseAddr("100.64.0.1"), netip.MustParseAddrPort(selectedIP).Addr()}, nil
	}
	ordinaryResolve := func(_ context.Context, _, _ string) ([]netip.Addr, error) {
		lookups.Add(1)
		return []netip.Addr{netip.MustParseAddr("198.18.0.1"), netip.MustParseAddrPort(ordinaryIP).Addr()}, nil
	}

	for _, tc := range []struct {
		host, destination string
		status            int
		wantErrText       string
	}{
		{"SELECTED.test.", selectedIP, 200, ""},
		{"www.selected.test", selectedIP, 200, ""},
		{"a.except.selected.test", ordinaryIP, 200, ""},
		{"notselected.test", ordinaryIP, 200, ""},
		{"disabled.test", ordinaryIP, 200, ""},
		{"blocked.selected.test", "", 502, "no public destination addresses"},
		{"fail.test", "", 502, "resolver unavailable"},
		{"unreachable.test", selectedIP, 502, "scoped route unavailable"},
		{"127.0.0.1", "", 400, ""},
	} {
		t.Run(tc.host, func(t *testing.T) {
			lookups.Store(0)
			dials := make(chan string, 2)
			dial := func(ctx context.Context, _, address string) (net.Conn, error) {
				dials <- address
				if tc.host == "unreachable.test" {
					return nil, fmt.Errorf("scoped route unavailable")
				}
				return new(net.Dialer).DialContext(ctx, "tcp4", origin.Addr().String())
			}
			testProxy := newProxy(
				"",
				initial,
				upstream{label: "selected", resolve: selectedResolve, dial: dial},
				upstream{label: "ordinary", resolve: ordinaryResolve, dial: dial},
			)
			server := httptest.NewServer(testProxy)
			defer server.Close()
			// A TLS client can send tunnel bytes in the same write as CONNECT.
			conn, reader, reply := openConnect(t, server.Listener.Addr().String(), tc.host, "hello")
			defer conn.Close()
			if reply.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d", reply.StatusCode, tc.status)
			}
			if tc.wantErrText != "" {
				if body := readBody(t, reply); !strings.Contains(body, tc.wantErrText) {
					t.Fatalf("body = %q, want substring %q", body, tc.wantErrText)
				}
			} else {
				_ = reply.Body.Close()
			}
			if tc.status == 200 {
				body := make([]byte, 5)
				if _, err := io.ReadFull(reader, body); err != nil || string(body) != "hello" {
					t.Fatalf("unexpected tunnel payload %q, err=%v", body, err)
				}
			}
			if got := lookups.Load(); tc.status != 400 && got != 1 {
				t.Fatalf("lookups = %d, want 1", got)
			}
			if tc.destination != "" {
				select {
				case got := <-dials:
					if got != tc.destination {
						t.Fatalf("dialed %s, want %s", got, tc.destination)
					}
				default:
					t.Fatalf("no dial to %s", tc.destination)
				}
			}
			if len(dials) != 0 {
				t.Fatalf("unexpected extra upstream dial")
			}
		})
	}
}

func TestConnectPorts(t *testing.T) {
	rules := map[string]bool{"selected.test": true, "except.selected.test": false}
	// Exercise the handler directly, including authorities net/http rejects while parsing.
	for _, suffix := range []string{"", ":", ":0", ":-1", ":https", ":65536", ":0443", ":08443", ":443 ", ":22", ":9443"} {
		t.Run("invalid"+suffix, func(t *testing.T) {
			up := upstream{} // Any lookup or dial would panic.
			r := httptest.NewRequest(http.MethodConnect, "selected.test:443", nil)
			r.URL.Host = "selected.test" + suffix
			w := httptest.NewRecorder()
			newProxy("", rules, up, up).ServeHTTP(w, r)
			if w.Code != 400 || !strings.Contains(w.Body.String(), "443 and 8443") {
				t.Fatalf("got %d %q", w.Code, w.Body.String())
			}
		})
	}

	for _, port := range []string{"443", "8443"} {
		for _, tc := range []struct{ host, route string }{
			{"selected.test", "selected"}, {"cdn.selected.test", "selected"},
			{"except.selected.test", "ordinary"}, {"other.test", "ordinary"},
		} {
			t.Run(tc.host+":"+port, func(t *testing.T) {
				ip := netip.AddrFrom4([4]byte{93, 184, 216, 34})
				var dialed string
				route := func(name string) upstream {
					return upstream{
						resolve: func(context.Context, string, string) ([]netip.Addr, error) { return []netip.Addr{ip}, nil },
						dial: func(_ context.Context, _, addr string) (net.Conn, error) {
							dialed = name + " " + addr
							return nil, fmt.Errorf("stub dial")
						},
					}
				}
				p := newProxy("", rules, route("selected"), route("ordinary"))
				r := httptest.NewRequest(http.MethodConnect, tc.host+":"+port, nil)
				p.ServeHTTP(httptest.NewRecorder(), r)
				if want := tc.route + " " + ip.String() + ":" + port; dialed != want {
					t.Fatalf("dialed %q, want %q", dialed, want)
				}
				ip = netip.MustParseAddr("10.0.0.1")
				dialed = ""
				w := httptest.NewRecorder()
				p.ServeHTTP(w, r)
				if w.Code != 502 || dialed != "" {
					t.Fatalf("private address: status %d, dialed %q", w.Code, dialed)
				}
			})
		}
	}
}

func waitForCondition(t *testing.T, timeout time.Duration, check func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(msg)
}

func TestApplyRulesClosesMismatchedTunnels(t *testing.T) {
	origin := startEchoOrigin(t)
	resolve := func(ip string) func(context.Context, string, string) ([]netip.Addr, error) {
		addr := netip.MustParseAddr(ip)
		return func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{addr}, nil
		}
	}
	dials := make(chan string, 16)
	dial := func(ctx context.Context, _, address string) (net.Conn, error) {
		dials <- address
		return new(net.Dialer).DialContext(ctx, "tcp4", origin.Addr().String())
	}
	p := newProxy(
		"",
		map[string]bool{"disable.test": true, "keep.test": true, "enable.test": false},
		upstream{label: "selected", resolve: resolve("11.0.0.1"), dial: dial},
		upstream{label: "ordinary", resolve: resolve("11.0.0.2"), dial: dial},
	)
	server := httptest.NewServer(p)
	defer server.Close()

	disableConn, disableReader, resp := openConnect(t, server.Listener.Addr().String(), "cdn.disable.test", "")
	defer disableConn.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("disable.test status = %d", resp.StatusCode)
	}
	altConn, altReader, resp := openConnectTarget(t, server.Listener.Addr().String(), "cdn.disable.test:8443", "")
	defer altConn.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("disable.test:8443 status = %d", resp.StatusCode)
	}
	keepConn, keepReader, resp := openConnect(t, server.Listener.Addr().String(), "cdn.keep.test", "")
	defer keepConn.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("keep.test status = %d", resp.StatusCode)
	}
	enableConn, enableReader, resp := openConnect(t, server.Listener.Addr().String(), "cdn.enable.test", "")
	defer enableConn.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("enable.test status = %d", resp.StatusCode)
	}
	for range 4 {
		<-dials
	}

	st := p.status()
	if st.SelectedTunnels != 3 || st.OrdinaryTunnels != 1 {
		t.Fatalf("unexpected tunnel counts: %+v", st)
	}

	changed, closed, _, _ := p.applyRules(map[string]bool{"disable.test": false, "keep.test": true, "enable.test": true})
	if !changed || closed != 3 {
		t.Fatalf("applyRules: changed=%v closed=%d, want true, 3", changed, closed)
	}

	for name, r := range map[string]*bufio.Reader{"disable.test": disableReader, "disable.test:8443": altReader, "enable.test": enableReader} {
		buf := make([]byte, 1)
		if _, err := r.Read(buf); err != io.EOF {
			t.Fatalf("%s after rule change: got %v, want EOF", name, err)
		}
	}

	if _, err := keepConn.Write([]byte("still-open")); err != nil {
		t.Fatalf("write keep.test: %v", err)
	}
	got := make([]byte, len("still-open"))
	if _, err := io.ReadFull(keepReader, got); err != nil || string(got) != "still-open" {
		t.Fatalf("keep.test interrupted: %q, err=%v", got, err)
	}

	// New request for disabled host takes the ordinary route and succeeds.
	reopen, reopenReader, resp := openConnect(t, server.Listener.Addr().String(), "cdn.disable.test", "ok")
	defer reopen.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("disabled host reopen status = %d", resp.StatusCode)
	}
	if addr := <-dials; addr != "11.0.0.2:443" {
		t.Fatalf("disabled host dialed %s, want ordinary 11.0.0.2:443", addr)
	}
	echo := make([]byte, 2)
	if _, err := io.ReadFull(reopenReader, echo); err != nil || string(echo) != "ok" {
		t.Fatalf("disabled host echo = %q, err=%v", echo, err)
	}

	// Removing keep.test closes its selected tunnel.
	changed, closed, _, _ = p.applyRules(map[string]bool{})
	if !changed || closed != 1 {
		t.Fatalf("remove applyRules: changed=%v closed=%d, want true, 1", changed, closed)
	}
	if _, err := keepReader.Read(make([]byte, 1)); err == nil {
		t.Fatal("keep.test remained open after removal")
	}
	_ = reopen.Close()

	waitForCondition(t, 2*time.Second, func() bool {
		st := p.status()
		p.mu.Lock()
		mapLen := len(p.tunnels)
		p.mu.Unlock()
		return st.SelectedTunnels == 0 && st.OrdinaryTunnels == 0 && mapLen == 0
	}, "tunnels were not cleaned up")
}

type afterHijackWriter struct {
	http.ResponseWriter
	after func()
}

func (w afterHijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, buffer, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil {
		w.after()
	}
	return conn, buffer, err
}

func TestInSetupTunnelCanceledOnRuleChange(t *testing.T) {
	origin := startEchoOrigin(t)
	staticResolve := func(ip string) func(context.Context, string, string) ([]netip.Addr, error) {
		addr := netip.MustParseAddr(ip)
		return func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{addr}, nil
		}
	}

	t.Run("after hijack", func(t *testing.T) {
		selected := staticUpstream("selected", "11.0.0.1", origin.Addr().String(), nil)
		p := newProxy("", map[string]bool{"stall.test": true}, selected, upstream{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p.ServeHTTP(afterHijackWriter{w, func() {
				p.applyRules(map[string]bool{"stall.test": false})
			}}, r)
		}))
		defer server.Close()

		conn, reader, resp := openConnect(t, server.Listener.Addr().String(), "stall.test", "")
		defer conn.Close()
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusServiceUnavailable || string(body) != "route changed while connecting\n" || err != nil {
			t.Fatalf("CONNECT response = %d, %q, %v", resp.StatusCode, body, err)
		}
		if _, err := reader.ReadByte(); err != io.EOF {
			t.Fatalf("rejected CONNECT read = %v, want EOF", err)
		}
	})

	t.Run("stalled DNS on selected", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		dialed := make(chan struct{}, 1)
		p := newProxy(
			"",
			map[string]bool{"stall.test": true},
			upstream{
				label: "selected",
				resolve: func(ctx context.Context, _, _ string) ([]netip.Addr, error) {
					close(started)
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-release:
						return []netip.Addr{netip.MustParseAddr("11.0.0.1")}, nil
					}
				},
				dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
					dialed <- struct{}{}
					return new(net.Dialer).DialContext(ctx, "tcp4", origin.Addr().String())
				},
			},
			upstream{label: "ordinary", resolve: staticResolve("11.0.0.2"), dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return new(net.Dialer).DialContext(ctx, "tcp4", origin.Addr().String())
			}},
		)
		server := httptest.NewServer(p)
		defer server.Close()
		defer close(release)

		respCh := make(chan *http.Response, 1)
		errCh := make(chan error, 1)
		go func() {
			conn, _, resp := openConnect(t, server.Listener.Addr().String(), "stall.test", "")
			defer conn.Close()
			respCh <- resp
			errCh <- nil
		}()
		<-started
		p.applyRules(map[string]bool{"stall.test": false})

		resp := <-respCh
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", resp.StatusCode)
		}
		<-errCh
		select {
		case <-dialed:
			t.Fatal("canceled selected setup dialed upstream")
		default:
		}
	})

	for _, tc := range []struct {
		name     string
		initial  map[string]bool
		updated  map[string]bool
		stallSel bool
	}{
		{"stalled dial on selected", map[string]bool{"stall.test": true}, map[string]bool{"stall.test": false}, true},
		{"stalled dial on ordinary", map[string]bool{"stall.test": false}, map[string]bool{"stall.test": true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{})
			stallDial := func(ctx context.Context, _, _ string) (net.Conn, error) {
				close(started)
				<-ctx.Done()
				return nil, ctx.Err()
			}
			normalDial := func(ctx context.Context, _, _ string) (net.Conn, error) {
				return new(net.Dialer).DialContext(ctx, "tcp4", origin.Addr().String())
			}
			selDial, ordDial := normalDial, stallDial
			if tc.stallSel {
				selDial, ordDial = stallDial, normalDial
			}
			p := newProxy(
				"",
				tc.initial,
				upstream{label: "selected", resolve: staticResolve("11.0.0.1"), dial: selDial},
				upstream{label: "ordinary", resolve: staticResolve("11.0.0.2"), dial: ordDial},
			)
			server := httptest.NewServer(p)
			defer server.Close()

			respCh := make(chan *http.Response, 1)
			go func() {
				conn, _, resp := openConnect(t, server.Listener.Addr().String(), "stall.test", "")
				defer conn.Close()
				respCh <- resp
			}()
			<-started
			p.applyRules(tc.updated)

			resp := <-respCh
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503", resp.StatusCode)
			}
		})
	}
}

func TestReloadPreservesSnapshotAndClearsError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.json")
	initial := `{"keep.test":true}`
	if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	p := newProxy(path, map[string]bool{"keep.test": true}, upstream{label: "selected"}, upstream{label: "ordinary"})
	origDigest := p.status().RulesDigest

	if err := os.WriteFile(path, []byte("{broken"), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := p.reload()
	if err == nil {
		t.Fatal("expected reload error on invalid JSON")
	}
	if st.RulesDigest != origDigest || st.LastError == "" {
		t.Fatalf("unexpected status after error: %+v", st)
	}

	// Restoring the exact previous rules clears LastError without changing digest.
	if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	st, err = p.reload()
	if err != nil {
		t.Fatalf("unexpected reload error after restore: %v", err)
	}
	if st.RulesDigest != origDigest || st.LastError != "" {
		t.Fatalf("unexpected status after restore: %+v", st)
	}
}

func TestAgentWaitsForCurrentRules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	p := newProxy(path, map[string]bool{"a.example": true}, upstream{}, upstream{})
	p.setState(StateApplied, "")
	p.onRules = func(hostRules) error {
		if st := p.status(); st.EnabledCount != 0 || st.State != StateSetup {
			t.Errorf("before helper reply: %+v", st)
		}
		p.setState(StateSaved, "no site is enabled")
		return nil
	}
	if st, err := p.reload(); err != nil || st.State != StateSaved {
		t.Fatalf("after helper reply: %+v, %v", st, err)
	}
}
