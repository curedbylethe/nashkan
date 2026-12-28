package proxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/curedbylethe/nashkan/internal/domainrules"
)

func TestHelperProcessWriter(t *testing.T) {
	if os.Getenv("NASHKAN_PROXY_WRITER_HELPER") != "1" {
		return
	}
	rulesPath := os.Getenv("NASHKAN_WRITER_RULES")
	prefix := os.Getenv("NASHKAN_WRITER_PREFIX")
	count, err := strconv.Atoi(os.Getenv("NASHKAN_WRITER_COUNT"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "bad count: %v\n", err)
		os.Exit(2)
	}
	store := domainrules.Store{Path: rulesPath}
	for i := range count {
		host := fmt.Sprintf("%s-%d.test", prefix, i%4)
		var op domainrules.Operation
		switch i % 3 {
		case 0:
			op = domainrules.Add
		case 1:
			op = domainrules.Disable
		default:
			op = domainrules.Enable
		}
		_, err := store.Update(op, host)
		if err != nil && op == domainrules.Add {
			_, err = store.Update(domainrules.Enable, host)
		}
		if err != nil && op != domainrules.Add {
			_, err = store.Update(domainrules.Add, host)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "writer %s step %d (%s %s): %v\n", prefix, i, op, host, err)
			os.Exit(1)
		}
	}
	os.Exit(0)
}

func startTestLiveServer(t *testing.T, rulesPath string, sel, ord upstream) *liveServer {
	t.Helper()
	ls, err := startServer(context.Background(), serverConfig{
		rulesPath: rulesPath,
		selected:  sel,
		ordinary:  ord,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ls.Close() })
	return ls
}

func staticUpstream(label, ip string, originAddr string, onDial func(string)) upstream {
	addr := netip.MustParseAddr(ip)
	return upstream{
		label: label,
		resolve: func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{addr}, nil
		},
		dial: func(ctx context.Context, _, address string) (net.Conn, error) {
			if onDial != nil {
				onDial(address)
			}
			return new(net.Dialer).DialContext(ctx, "tcp4", originAddr)
		},
	}
}

func TestLiveReloadExternalEditsAndMeasuredClose(t *testing.T) {
	origin := startEchoOrigin(t)
	rulesPath := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(rulesPath, []byte(`{"site.test":true,"keep.test":true}`), 0600); err != nil {
		t.Fatal(err)
	}

	dials := make(chan string, 32)
	recordDial := func(addr string) { dials <- addr }
	ls := startTestLiveServer(t, rulesPath,
		staticUpstream("selected", "11.0.0.1", origin.Addr().String(), recordDial),
		staticUpstream("ordinary", "11.0.0.2", origin.Addr().String(), recordDial),
	)

	// Hold one selected tunnel on site.test and one on keep.test.
	siteConn, siteReader, resp := openConnect(t, ls.Addr(), "site.test", "")
	defer siteConn.Close()
	if resp.StatusCode != 200 || <-dials != "11.0.0.1:443" {
		t.Fatalf("site.test initial route failed: status=%d", resp.StatusCode)
	}
	keepConn, keepReader, resp := openConnect(t, ls.Addr(), "keep.test", "")
	defer keepConn.Close()
	if resp.StatusCode != 200 || <-dials != "11.0.0.1:443" {
		t.Fatalf("keep.test initial route failed: status=%d", resp.StatusCode)
	}

	// Disable site.test via Store.Update (atomic rename) without calling POST /reload.
	start := time.Now()
	res, err := (domainrules.Store{Path: rulesPath}).Update(domainrules.Disable, "site.test")
	if err != nil {
		t.Fatal(err)
	}

	closedCh := make(chan error, 1)
	go func() {
		_, err := siteReader.Read(make([]byte, 1))
		closedCh <- err
	}()
	select {
	case err := <-closedCh:
		if err == nil {
			t.Fatal("site.test tunnel stayed readable after disable")
		}
		elapsed := time.Since(start)
		t.Logf("selected tunnel closed after atomic disable in %v", elapsed)
		if elapsed > 2*time.Second {
			t.Fatalf("selected tunnel close took too long: %v", elapsed)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("site.test tunnel was not closed after disable")
	}

	waitForCondition(t, 2*time.Second, func() bool {
		st, err := QueryStatus(context.Background(), rulesPath)
		return err == nil && st.RulesDigest == res.Digest
	}, "watcher did not load disabled snapshot")

	// keep.test must remain open and echo traffic.
	if _, err := keepConn.Write([]byte("alive")); err != nil {
		t.Fatalf("write keep.test: %v", err)
	}
	buf := make([]byte, 5)
	if _, err := io.ReadFull(keepReader, buf); err != nil || string(buf) != "alive" {
		t.Fatalf("keep.test interrupted: %q, err=%v", buf, err)
	}

	// New request for disabled site.test uses ordinary route and succeeds.
	ordConn, ordReader, resp := openConnect(t, ls.Addr(), "site.test", "ok")
	defer ordConn.Close()
	if resp.StatusCode != 200 || <-dials != "11.0.0.2:443" {
		t.Fatalf("disabled site.test did not take ordinary route: status=%d", resp.StatusCode)
	}
	reply := make([]byte, 2)
	if _, err := io.ReadFull(ordReader, reply); err != nil || string(reply) != "ok" {
		t.Fatalf("disabled site.test echo failed: %q, err=%v", reply, err)
	}

	// In-place write re-enables site.test and closes the held ordinary tunnel.
	if err := os.WriteFile(rulesPath, []byte(`{"site.test":true,"keep.test":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	ordClosed := make(chan error, 1)
	go func() {
		_, err := ordReader.Read(make([]byte, 1))
		ordClosed <- err
	}()
	select {
	case err := <-ordClosed:
		if err == nil {
			t.Fatal("ordinary tunnel stayed open after enable")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ordinary tunnel was not closed after in-place enable")
	}

	// Next request for site.test takes selected route again.
	selConn, _, resp := openConnect(t, ls.Addr(), "site.test", "")
	defer selConn.Close()
	if resp.StatusCode != 200 || <-dials != "11.0.0.1:443" {
		t.Fatalf("re-enabled site.test did not take selected route: status=%d", resp.StatusCode)
	}

	// Remove keep.test and verify its tunnel closes.
	if _, err := (domainrules.Store{Path: rulesPath}).Update(domainrules.Remove, "keep.test"); err != nil {
		t.Fatal(err)
	}
	keepClosed := make(chan error, 1)
	go func() {
		_, err := keepReader.Read(make([]byte, 1))
		keepClosed <- err
	}()
	select {
	case err := <-keepClosed:
		if err == nil {
			t.Fatal("keep.test stayed open after remove")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("keep.test tunnel was not closed after remove")
	}
}

func TestLiveInvalidMissingAndUnreadableFiles(t *testing.T) {
	origin := startEchoOrigin(t)
	dir := t.TempDir()
	rulesPath := filepath.Join(dir, "rules.json")
	valid := `{"good.test":true}`
	if err := os.WriteFile(rulesPath, []byte(valid), 0600); err != nil {
		t.Fatal(err)
	}
	dials := make(chan string, 8)
	ls := startTestLiveServer(t, rulesPath,
		staticUpstream("selected", "11.0.0.1", origin.Addr().String(), func(a string) { dials <- a }),
		staticUpstream("ordinary", "11.0.0.2", origin.Addr().String(), func(a string) { dials <- a }),
	)
	origDigest := ls.Status().RulesDigest
	var lastError string

	assertStillGood := func(label string) {
		t.Helper()
		waitForCondition(t, 2*time.Second, func() bool {
			st, err := QueryStatus(context.Background(), rulesPath)
			return err == nil && st.RulesDigest == origDigest && st.LastError != "" && st.LastError != lastError
		}, label+": watcher did not report a new error")
		st, err := RequestReload(context.Background(), rulesPath)
		if err == nil {
			t.Fatalf("%s: expected reload error", label)
		}
		if st.RulesDigest != origDigest || st.LastError == "" {
			t.Fatalf("%s: unexpected status %+v", label, st)
		}
		lastError = st.LastError
		conn, _, resp := openConnect(t, ls.Addr(), "good.test", "")
		_ = conn.Close()
		if resp.StatusCode != 200 || <-dials != "11.0.0.1:443" {
			t.Fatalf("%s: lost last good route (status=%d)", label, resp.StatusCode)
		}
	}

	// Invalid JSON.
	if err := os.WriteFile(rulesPath, []byte(`{"good.test":`), 0600); err != nil {
		t.Fatal(err)
	}
	assertStillGood("invalid")

	// Missing file.
	if err := os.Remove(rulesPath); err != nil {
		t.Fatal(err)
	}
	assertStillGood("missing")

	// Unreadable file (skip if running as root).
	if os.Geteuid() != 0 {
		if err := os.WriteFile(rulesPath, []byte(valid), 0000); err != nil {
			t.Fatal(err)
		}
		assertStillGood("unreadable")
		if err := os.Chmod(rulesPath, 0600); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := os.WriteFile(rulesPath, []byte(valid), 0600); err != nil {
			t.Fatal(err)
		}
	}

	// Restoring valid content clears LastError via the watcher.
	waitForCondition(t, 2*time.Second, func() bool {
		st, err := QueryStatus(context.Background(), rulesPath)
		return err == nil && st.RulesDigest == origDigest && st.LastError == ""
	}, "LastError did not clear after restoring valid rules file")
}

func TestRulesWatcherDoesNotRetryUnchangedUnreadableFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can open unreadable rules")
	}
	rulesPath := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(rulesPath, []byte("{}"), 0000); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	changed := make(chan struct{}, 1)
	done, err := startRulesWatcher(ctx, rulesPath, func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-changed:
		t.Fatal("watcher retried unchanged unreadable rules")
	case <-time.After(500 * time.Millisecond):
	}
	if err := os.Chmod(rulesPath, 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher missed restored permissions")
	}
}

func TestLiveRulesRejectNonRegularFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rules.json")
	if err := os.WriteFile(path, []byte(`{"good.test":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	ls, err := startServer(context.Background(), serverConfig{rulesPath: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		done := make(chan struct{})
		go func() { _ = ls.Close(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("proxy did not shut down")
		}
	})
	original := ls.Status().RulesDigest
	replaceWithPipe := func() {
		t.Helper()
		pipe := filepath.Join(dir, "pipe")
		if err := syscall.Mkfifo(pipe, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(pipe, path); err != nil {
			t.Fatal(err)
		}
	}
	replaceWithPipe()
	waitForCondition(t, 2*time.Second, func() bool {
		st := ls.Status()
		return st.RulesDigest == original && strings.Contains(st.LastError, "must be a regular file")
	}, "watcher did not report the non-regular rules file")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	st, err := RequestReload(ctx, path)
	if err == nil || !strings.Contains(err.Error(), "must be a regular file") || st.RulesDigest != original {
		t.Fatalf("explicit reload status = %+v, error = %v", st, err)
	}
	valid := filepath.Join(dir, "next.json")
	if err := os.WriteFile(valid, []byte(`{"new.test":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(valid, path); err != nil {
		t.Fatal(err)
	}
	want := domainrules.Digest(map[string]bool{"new.test": true})
	waitForCondition(t, 2*time.Second, func() bool {
		st := ls.Status()
		return st.RulesDigest == want && st.LastError == ""
	}, "watcher did not load the replacement regular file")
	replaceWithPipe()
	waitForCondition(t, 2*time.Second, func() bool {
		return strings.Contains(ls.Status().LastError, "must be a regular file")
	}, "watcher did not report the non-regular file before shutdown")
}

func TestControlClientRejectsSymlinkDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "control")
	if err := os.Symlink(t.TempDir(), dir); err != nil {
		t.Fatal(err)
	}
	sockPath := filepath.Join(dir, "test.sock")
	if _, err := requestControl(context.Background(), sockPath, http.MethodGet, "/status"); err == nil || !strings.Contains(err.Error(), "must be a real directory") {
		t.Fatalf("control request error = %v, want invalid control directory", err)
	}
}

func TestLiveRestartStaleSocketAndDuplicateProxy(t *testing.T) {
	origin := startEchoOrigin(t)
	rulesPath := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(rulesPath, []byte(`{"first.test":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	sel := staticUpstream("selected", "11.0.0.1", origin.Addr().String(), nil)
	ord := staticUpstream("ordinary", "11.0.0.2", origin.Addr().String(), nil)

	ls1, err := startServer(context.Background(), serverConfig{rulesPath: rulesPath, selected: sel, ordinary: ord})
	if err != nil {
		t.Fatal(err)
	}
	oldDigest := ls1.Status().RulesDigest
	sockPath, err := ControlSocketPath(rulesPath)
	if err != nil {
		t.Fatal(err)
	}

	// Starting a second proxy for the same rules file fails.
	if lsDup, err := startServer(context.Background(), serverConfig{rulesPath: rulesPath, selected: sel, ordinary: ord}); err == nil {
		_ = lsDup.Close()
		t.Fatal("expected duplicate proxy startup to fail")
	}

	if err := ls1.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(sockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("control socket remained after close: %v", err)
	}
	if _, err := QueryStatus(context.Background(), rulesPath); !errors.Is(err, ErrProxyNotRunning) {
		t.Fatalf("expected ErrProxyNotRunning after close, got %v", err)
	}

	// Simulate a stale Unix socket left behind by a crash.
	if err := ensurePrivateDir(filepath.Dir(sockPath)); err != nil {
		t.Fatal(err)
	}
	staleFD, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Bind(staleFD, &syscall.SockaddrUnix{Name: sockPath}); err != nil {
		_ = syscall.Close(staleFD)
		t.Fatal(err)
	}
	_ = syscall.Close(staleFD)

	// Edit rules while stopped and start a new proxy.
	res, err := (domainrules.Store{Path: rulesPath}).Update(domainrules.Add, "second.test")
	if err != nil {
		t.Fatal(err)
	}
	type startResult struct {
		server *liveServer
		err    error
	}
	const starters = 8
	start := make(chan struct{})
	results := make(chan startResult, starters)
	for range starters {
		go func() {
			<-start
			server, err := startServer(context.Background(), serverConfig{rulesPath: rulesPath, selected: sel, ordinary: ord})
			results <- startResult{server, err}
		}()
	}
	close(start)
	var ls2 *liveServer
	for range starters {
		result := <-results
		if result.err != nil {
			if !strings.Contains(result.err.Error(), "already running") {
				t.Errorf("unexpected concurrent startup error: %v", result.err)
			}
			continue
		}
		t.Cleanup(func() { _ = result.server.Close() })
		if ls2 != nil {
			t.Error("multiple proxies started over one stale socket")
		}
		ls2 = result.server
	}
	if ls2 == nil {
		t.Fatal("no proxy started over stale socket")
	}
	st, err := QueryStatus(context.Background(), rulesPath)
	if err != nil {
		t.Fatal(err)
	}
	if st.Address != ls2.Addr() {
		t.Fatalf("address = %q, want %q", st.Address, ls2.Addr())
	}
	if st.RulesDigest != res.Digest || st.RulesDigest == oldDigest {
		t.Fatalf("after restart digest = %s, want %s (old %s)", st.RulesDigest, res.Digest, oldDigest)
	}

	// Socket permissions must remain 0600 and directory 0700.
	info, err := os.Lstat(sockPath)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("control socket perm = %v, err=%v", info, err)
	}
	dirInfo, err := os.Lstat(filepath.Dir(sockPath))
	if err != nil || dirInfo.Mode().Perm() != 0700 {
		t.Fatalf("control dir perm = %v, err=%v", dirInfo, err)
	}
}

func TestLiveMultiProcessRaceAndConvergence(t *testing.T) {
	origin := startEchoOrigin(t)
	rulesPath := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(rulesPath, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	ls := startTestLiveServer(t, rulesPath,
		staticUpstream("selected", "11.0.0.1", origin.Addr().String(), nil),
		staticUpstream("ordinary", "11.0.0.2", origin.Addr().String(), nil),
	)

	var wg sync.WaitGroup
	stopClients := make(chan struct{})
	for c := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stopClients:
					return
				default:
				}
				host := fmt.Sprintf("w%d-%d.test", id%2, i%4)
				conn, _, err := tryOpenConnect(ls.Addr(), host)
				if err == nil {
					_ = conn.Close()
				}
			}
		}(c)
	}

	writerErrs := make(chan error, 3)
	for w := range 3 {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcessWriter$")
		cmd.Env = append(os.Environ(),
			"NASHKAN_PROXY_WRITER_HELPER=1",
			"NASHKAN_WRITER_RULES="+rulesPath,
			fmt.Sprintf("NASHKAN_WRITER_PREFIX=w%d", w),
			"NASHKAN_WRITER_COUNT=15",
		)
		go func() {
			out, err := cmd.CombinedOutput()
			if err != nil {
				writerErrs <- fmt.Errorf("%v: %s", err, out)
				return
			}
			writerErrs <- nil
		}()
	}
	for range 3 {
		if err := <-writerErrs; err != nil {
			close(stopClients)
			wg.Wait()
			t.Fatal(err)
		}
	}
	close(stopClients)
	wg.Wait()

	finalRules, err := domainrules.Read(rulesPath)
	if err != nil {
		t.Fatal(err)
	}
	wantDigest := domainrules.Digest(finalRules)
	waitForCondition(t, 3*time.Second, func() bool {
		st, err := QueryStatus(context.Background(), rulesPath)
		return err == nil && st.RulesDigest == wantDigest && st.LastError == ""
	}, "proxy did not converge to final saved rules digest")
}

func tryOpenConnect(proxyAddr, host string) (net.Conn, *http.Response, error) {
	conn, err := net.DialTimeout("tcp", proxyAddr, time.Second)
	if err != nil {
		return nil, nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := fmt.Fprintf(conn, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n\r\n", host, host); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	_ = resp.Body.Close()
	return conn, resp, nil
}

func TestLiveNoLeakedTunnelsOrGoroutines(t *testing.T) {
	origin := startEchoOrigin(t)
	rulesPath := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(rulesPath, []byte(`{"leak.test":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	ls := startTestLiveServer(t, rulesPath,
		staticUpstream("selected", "11.0.0.1", origin.Addr().String(), nil),
		staticUpstream("ordinary", "11.0.0.2", origin.Addr().String(), nil),
	)
	time.Sleep(50 * time.Millisecond)
	baseGoroutines := runtime.NumGoroutine()

	conns := make([]net.Conn, 0, 20)
	for i := range 20 {
		host := "leak.test"
		if i%2 == 1 {
			host = "other.test"
		}
		conn, _, resp := openConnect(t, ls.Addr(), host, "")
		if resp.StatusCode != 200 {
			_ = conn.Close()
			t.Fatalf("tunnel %d status = %d", i, resp.StatusCode)
		}
		conns = append(conns, conn)
	}

	// Disable leak.test to close half the tunnels from the proxy side.
	if err := os.WriteFile(rulesPath, []byte(`{"leak.test":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := RequestReload(context.Background(), rulesPath); err != nil {
		t.Fatal(err)
	}
	for _, conn := range conns {
		_ = conn.Close()
	}

	waitForCondition(t, 2*time.Second, func() bool {
		st := ls.Status()
		ls.proxy.mu.Lock()
		mapLen := len(ls.proxy.tunnels)
		ls.proxy.mu.Unlock()
		return st.SelectedTunnels == 0 && st.OrdinaryTunnels == 0 && mapLen == 0
	}, "tracking entries leaked after tunnels closed")

	waitForCondition(t, 2*time.Second, func() bool {
		return runtime.NumGoroutine() <= baseGoroutines+2
	}, fmt.Sprintf("goroutines leaked: base=%d now=%d", baseGoroutines, runtime.NumGoroutine()))
}

func TestControlSocketAcrossTemporaryDirectories(t *testing.T) {
	rulesPath := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(rulesPath, []byte(`{"site.test":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	serverTemp, err := os.MkdirTemp("/tmp", "nashkan-server-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(serverTemp) })
	t.Setenv("TMPDIR", serverTemp)
	ls := startTestLiveServer(t, rulesPath, upstream{}, upstream{})

	t.Setenv("TMPDIR", "/tmp")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	status, err := QueryStatus(ctx, rulesPath)
	if err != nil || status.RulesDigest != ls.Status().RulesDigest {
		t.Fatalf("status across temporary directories = %+v, %v", status, err)
	}
	update, err := (domainrules.Store{Path: rulesPath}).Update(domainrules.Disable, "site.test")
	if err != nil {
		t.Fatal(err)
	}
	status, err = RequestReload(ctx, rulesPath)
	if err != nil || status.RulesDigest != update.Digest {
		t.Fatalf("reload across temporary directories = %+v, %v", status, err)
	}
}

func TestControlSocketPathStaysShortForDeepPaths(t *testing.T) {
	const maxUnixSocketPath = 100
	deepDir := filepath.Join(t.TempDir(), strings.Repeat("nested-dir-", 10))
	if err := os.MkdirAll(deepDir, 0700); err != nil {
		t.Fatal(err)
	}
	rulesPath := filepath.Join(deepDir, "rules.json")
	if err := os.WriteFile(rulesPath, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	sockPath, err := ControlSocketPath(rulesPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(sockPath) > maxUnixSocketPath {
		t.Fatalf("socket path length = %d (%q), want <= %d", len(sockPath), sockPath, maxUnixSocketPath)
	}
	origin := startEchoOrigin(t)
	ls := startTestLiveServer(t, rulesPath,
		staticUpstream("selected", "11.0.0.1", origin.Addr().String(), nil),
		staticUpstream("ordinary", "11.0.0.2", origin.Addr().String(), nil),
	)
	if _, err := QueryStatus(context.Background(), rulesPath); err != nil {
		t.Fatalf("QueryStatus on deep path failed: %v", err)
	}
	_ = ls
}

func TestControlSocketPathRelativeAndDifferentDirectories(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	fileA := filepath.Join(dirA, "rules.json")
	fileB := filepath.Join(dirB, "rules.json")
	if err := os.WriteFile(fileA, []byte(`{"a.test":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte(`{"a.test":true}`), 0600); err != nil {
		t.Fatal(err)
	}

	t.Chdir(dirA)
	sockRelA, err := ControlSocketPath("rules.json")
	if err != nil {
		t.Fatal(err)
	}
	sockAbsA, err := ControlSocketPath(fileA)
	if err != nil {
		t.Fatal(err)
	}
	if sockRelA != sockAbsA {
		t.Fatalf("dirA socket mismatch: relative=%q absolute=%q", sockRelA, sockAbsA)
	}

	origin := startEchoOrigin(t)
	startTestLiveServer(t, "rules.json",
		staticUpstream("selected", "11.0.0.1", origin.Addr().String(), nil),
		staticUpstream("ordinary", "11.0.0.2", origin.Addr().String(), nil),
	)
	if _, err := QueryStatus(context.Background(), fileA); err != nil {
		t.Fatalf("QueryStatus by absolute path missed proxy started with relative path: %v", err)
	}

	t.Chdir(dirB)
	sockRelB, err := ControlSocketPath("rules.json")
	if err != nil {
		t.Fatal(err)
	}
	if sockRelB == sockRelA {
		t.Fatalf("dirB relative rules.json collided with dirA socket %q", sockRelA)
	}
	if _, err := QueryStatus(context.Background(), "rules.json"); !errors.Is(err, ErrProxyNotRunning) {
		t.Fatalf("dirB QueryStatus hit dirA proxy: err=%v", err)
	}
}

func TestLivePACReloadAndSelfCheckFailure(t *testing.T) {
	rulesPath := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(rulesPath, []byte(`{"site.test":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	ls := startTestLiveServer(t, rulesPath, upstream{}, upstream{})
	tunnel, _, _, ok := ls.proxy.beginTunnel(context.Background(), "site.test")
	if !ok {
		t.Fatal("proxy did not start a tunnel")
	}
	defer ls.proxy.removeTunnel(tunnel)

	pac, err := startPAC()
	if err != nil {
		t.Fatal(err)
	}
	defer pac.close()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	type publication struct {
		url    string
		closed bool
	}
	published := make(chan publication, 8)
	stopped := make(chan error, 1)
	publisher, worker := net.Pipe()
	defer publisher.Close()
	defer worker.Close()
	go func() {
		stopped <- ls.servePAC(ctx, pac, func(url string) error {
			select {
			case published <- publication{url, tunnel.isClosed()}:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}, func() { _ = worker.Close() })
	}()
	next := func() publication {
		t.Helper()
		select {
		case p := <-published:
			return p
		case <-ctx.Done():
			t.Fatal("missing PAC publication")
			return publication{}
		}
	}
	first := next()
	if first.closed {
		t.Fatal("tunnel closed before the first publication")
	}
	store := domainrules.Store{Path: rulesPath}
	if _, err := store.Update(domainrules.Disable, "site.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := RequestReload(ctx, rulesPath); err != nil {
		t.Fatal(err)
	}
	for update := next(); ; update = next() {
		if update.url != first.url {
			if !update.closed || strings.Contains(pac.current.Load().body, "site.test") {
				t.Fatal("new PAC was published before the route and tunnel changed")
			}
			break
		}
	}

	// A served listener with an invalid PAC response must also be retired.
	ls.proxy.reloadMu.Lock()
	doc := pac.current.Load()
	pac.current.Store(&pacDocument{url: "http://" + pac.listener.Addr().String() + "/invalid", body: doc.body})
	ls.proxy.reloadMu.Unlock()
	select {
	case err := <-stopped:
		if err == nil || !strings.Contains(err.Error(), "PAC self-check") {
			t.Fatalf("unexpected stop reason: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("proxy did not stop after failed PAC self-check")
	}
	_ = publisher.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := publisher.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("failed self-check did not disconnect the publisher: %v", err)
	}
	if conn, err := net.DialTimeout("tcp4", pac.listener.Addr().String(), 200*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Fatal("PAC listener survived failed self-check")
	}
}
