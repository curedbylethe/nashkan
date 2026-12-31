package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/curedbylethe/nashkan/internal/domainrules"
)

// fakePublisher stands in for macOS.
type fakePublisher struct {
	mu   sync.Mutex
	url  string // empty while withdrawn
	urls []string
	err  error
}

func (f *fakePublisher) Publish(url string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if f.url != url {
		f.url = url
		f.urls = append(f.urls, url)
	}
	return nil
}

func (f *fakePublisher) Withdraw() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.url = ""
}

func (f *fakePublisher) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func (f *fakePublisher) current() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.url
}

func listenHelper(t *testing.T) (*net.UnixListener, string) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "nashkan-test-") // t.TempDir is too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "helper.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	return ln, path
}

func startHelper(t *testing.T, uid uint32, pub Publisher) string {
	t.Helper()
	ln, path := listenHelper(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = ServeHelper(ln, uid, time.Minute, pub)
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-done
	})
	return path
}

type fder interface {
	SyscallConn() (syscall.RawConn, error)
}

func socketFD(t *testing.T, socket any) int {
	t.Helper()
	raw, err := socket.(fder).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var fd int
	_ = raw.Control(func(value uintptr) { fd = int(value) })
	return fd
}

// startAnswering serves any request on network and address, as the proxy does.
func startAnswering(t *testing.T, network, address string) net.Listener {
	t.Helper()
	ln, err := net.Listen(network, address)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.NotFoundHandler()}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })
	return ln
}

// speak sends one raw request and returns the open connection and the reply.
func speak(t *testing.T, path string, version byte, request string, fds ...int) (net.Conn, leaseReply, error) {
	t.Helper()
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(2 * leaseTimeout))
	var rights []byte
	if len(fds) > 0 {
		rights = syscall.UnixRights(fds...)
	}
	// A refusing helper may already have closed the connection.
	_, _, _ = conn.WriteMsgUnix([]byte{version}, rights, nil)
	input := json.NewDecoder(conn)
	var reply leaseReply
	if err := input.Decode(&reply); err != nil || reply.Reason != "" {
		return conn, reply, err
	}
	_, _ = io.WriteString(conn, request)
	err = input.Decode(&reply)
	return conn, reply, err
}

func TestHelperRefusals(t *testing.T) {
	good := startAnswering(t, "tcp4", "127.0.0.1:0")
	everywhere := startAnswering(t, "tcp4", "0.0.0.0:0")
	other := startAnswering(t, "tcp4", "127.0.0.1:0")
	datagram, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer datagram.Close()
	connected, err := net.Dial("tcp4", good.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer connected.Close()
	ipv6 := startAnswering(t, "tcp6", "[::1]:0")
	uid := uint32(os.Getuid())
	fd := socketFD(t, good)
	const hosts = `{"hosts":["site.test"]}`
	tooMany, _ := json.Marshal(map[string][]string{"hosts": make([]string, maxHosts+1)})

	for _, tc := range []struct {
		name    string
		uid     uint32
		version byte
		request string
		fds     []int
		reason  string // empty when the helper closes without an answer
	}{
		{"another user", uid + 1, HelperVersion, hosts, []int{fd}, ""},
		{"no listener", uid, HelperVersion, hosts, nil, ""},
		{"two listeners", uid, HelperVersion, hosts, []int{fd, socketFD(t, other)}, ""},
		{"listener on every address", uid, HelperVersion, hosts, []int{socketFD(t, everywhere)}, "must use 127.0.0.1"},
		{"IPv6 listener", uid, HelperVersion, hosts, []int{socketFD(t, ipv6)}, "must use 127.0.0.1"},
		{"UDP socket", uid, HelperVersion, hosts, []int{socketFD(t, datagram)}, "not a TCP listener"},
		{"connected socket", uid, HelperVersion, hosts, []int{socketFD(t, connected)}, "not a TCP listener"},
		{"another version", uid, HelperVersion + 1, hosts, []int{fd}, "helper version"},
		{"URL as host", uid, HelperVersion, `{"hosts":["https://site.test"]}`, []int{fd}, "invalid hostname"},
		{"script in host", uid, HelperVersion, `{"hosts":["a.test\": return 'PROXY x'; case \"b.test"]}`, []int{fd}, "invalid hostname"},
		{"unnormalized host", uid, HelperVersion, `{"hosts":["Site.test."]}`, []int{fd}, "invalid hostname"},
		{"one invalid host of two", uid, HelperVersion, `{"hosts":["site.test","-"]}`, []int{fd}, "invalid hostname"},
		{"invalid exception", uid, HelperVersion, `{"hosts":["site.test"],"except":["https://a.site.test"]}`, []int{fd}, "invalid hostname"},
		{"too many hosts", uid, HelperVersion, string(tooMany), []int{fd}, "more than"},
		{"PAC content", uid, HelperVersion, `{"hosts":["site.test"],"pac":"function FindProxyForURL(){}"}`, []int{fd}, ""},
		{"PAC address", uid, HelperVersion, `{"hosts":["site.test"],"url":"http://127.0.0.1:1/x.pac"}`, []int{fd}, ""},
		{"no hosts", uid, HelperVersion, `{}`, []int{fd}, "no site is enabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pub := &fakePublisher{}
			_, reply, err := speak(t, startHelper(t, tc.uid, pub), tc.version, tc.request, tc.fds...)
			if tc.reason == "" && !errors.Is(err, io.EOF) && !errors.Is(err, syscall.ECONNRESET) {
				t.Errorf("reply %+v, err = %v, want a closed connection", reply, err)
			}
			if tc.reason != "" && (err != nil || !strings.Contains(reply.Reason, tc.reason)) {
				t.Errorf("reply %+v, err = %v, want %q", reply, err, tc.reason)
			}
			if reply.Applied || len(pub.urls) != 0 {
				t.Errorf("helper published %v", pub.urls)
			}
		})
	}
	if _, reply, err := speak(t, startHelper(t, uid, &fakePublisher{}), HelperVersion, hosts, fd); err != nil || !reply.Applied {
		t.Fatalf("valid request: reply %+v, err = %v", reply, err)
	}
}

func TestHelperClosesUnwantedDescriptors(t *testing.T) {
	uid := uint32(os.Getuid())
	fd := socketFD(t, startAnswering(t, "tcp4", "127.0.0.1:0"))
	path := startHelper(t, uid, &fakePublisher{})
	count := func() int {
		t.Helper()
		dir, err := os.Open("/dev/fd")
		if err != nil {
			t.Fatal(err)
		}
		defer dir.Close()
		// On Darwin a descriptor may close before os.ReadDir can stat its entry.
		names, err := dir.Readdirnames(-1)
		if err != nil {
			t.Fatal(err)
		}
		return len(names)
	}
	many := make([]int, 250)
	for i := range many {
		many[i] = fd
	}
	before := count()
	for range 5 {
		for _, fds := range [][]int{many[:2], many} {
			conn, reply, err := speak(t, path, HelperVersion, "{}", fds...)
			_ = conn.Close()
			if err == nil {
				t.Fatalf("accepted %d sockets: %+v", len(fds), reply)
			}
		}
	}
	// The one valid lease ends too, and with it descriptors that came late.
	conn, _, err := speak(t, path, HelperVersion, "{}", fd)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _ = conn.(*net.UnixConn).WriteMsgUnix([]byte("{}"), syscall.UnixRights(many...), nil)
	if err := json.NewDecoder(conn).Decode(&leaseReply{}); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	waitForCondition(t, time.Second, func() bool { return count() <= before+2 }, "the helper kept descriptors that it refused")
}

func TestHelperIgnoresAnAgentThatGaveUp(t *testing.T) {
	ln, path := listenHelper(t)
	defer ln.Close()
	proxyLn := startAnswering(t, "tcp4", "127.0.0.1:0")
	l := &lease{socket: path, listener: proxyLn.(*net.TCPListener)}
	start := time.Now()
	if state, reason := l.update(hostRules{"site.test": true}); state != StateSetup || !strings.Contains(reason, "does not answer") {
		t.Fatalf("state %q, reason %q", state, reason)
	}
	if elapsed := time.Since(start); elapsed > 2*greetTimeout {
		t.Fatalf("a silent helper held the agent for %v", elapsed)
	}
	pub := &fakePublisher{}
	if err := ServeHelper(ln, uint32(os.Getuid()), 50*time.Millisecond, pub); err != nil {
		t.Fatal(err)
	}
	if len(pub.urls) != 0 {
		t.Fatalf("published %v for a closed connection", pub.urls)
	}
}

func TestHelperKeepsLeaseWithTooManyHosts(t *testing.T) {
	path := startHelper(t, uint32(os.Getuid()), &fakePublisher{})
	proxyLn := startAnswering(t, "tcp4", "127.0.0.1:0")
	l := &lease{socket: path, listener: proxyLn.(*net.TCPListener)}
	defer l.drop()
	rules := hostRules{}
	for i := range maxHosts + 1 {
		rules[fmt.Sprintf("site%d.test", i)] = true
	}
	for range 3 {
		if state, reason := l.update(rules); state != StateSaved || !strings.Contains(reason, "more than 5000") {
			t.Fatalf("state %q, reason %q", state, reason)
		}
	}
	l.sent = false
	if state, reason := l.update(hostRules{"site.test": true}); state != StateApplied {
		t.Fatalf("after fewer hosts: state %q, reason %q", state, reason)
	}

	// Another account can remove the helper while this agent runs.
	l.drop()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if state, reason := l.update(hostRules{"site.test": true}); state != StateSetup {
		t.Fatalf("helper removed: state %q, reason %q", state, reason)
	}
}

func TestHelperWithdrawsWhenAgentStopsAnswering(t *testing.T) {
	uid := uint32(os.Getuid())
	const hosts = `{"hosts":["site.test"]}`

	t.Run("silent agent", func(t *testing.T) {
		t.Parallel()
		pub := &fakePublisher{}
		ln := startAnswering(t, "tcp4", "127.0.0.1:0")
		_, reply, err := speak(t, startHelper(t, uid, pub), HelperVersion, hosts, socketFD(t, ln))
		if err != nil || !reply.Applied {
			t.Fatalf("reply %+v, err = %v", reply, err)
		}
		start := time.Now()
		waitForCondition(t, leaseTimeout+time.Second, func() bool { return pub.current() == "" }, "entry outlived a silent agent")
		if elapsed := time.Since(start); elapsed < leaseTimeout/2 {
			t.Fatalf("withdrew after only %v", elapsed)
		}
	})
	t.Run("stuck proxy", func(t *testing.T) {
		t.Parallel()
		pub := &fakePublisher{}
		// Accepts connections in the kernel, as a stopped process does.
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		_, reply, err := speak(t, startHelper(t, uid, pub), HelperVersion, hosts, socketFD(t, ln))
		if err != nil || reply.Applied || !strings.Contains(reply.Reason, "does not answer") || len(pub.urls) != 0 {
			t.Fatalf("reply %+v, err = %v, published %v", reply, err, pub.urls)
		}
	})
	t.Run("closed connection", func(t *testing.T) {
		t.Parallel()
		pub := &fakePublisher{}
		ln := startAnswering(t, "tcp4", "127.0.0.1:0")
		conn, reply, err := speak(t, startHelper(t, uid, pub), HelperVersion, hosts, socketFD(t, ln))
		if err != nil || !reply.Applied {
			t.Fatalf("reply %+v, err = %v", reply, err)
		}
		_ = conn.Close()
		waitForCondition(t, time.Second, func() bool { return pub.current() == "" }, "entry outlived its agent")
	})
}

func TestHelperExitsWhenIdle(t *testing.T) {
	ln, _ := listenHelper(t)
	defer ln.Close()
	if err := ServeHelper(ln, uint32(os.Getuid()), 10*time.Millisecond, &fakePublisher{}); err != nil {
		t.Fatal(err)
	}
}

func fetchPAC(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	return readBody(t, resp)
}

func TestAgentKeepsLease(t *testing.T) {
	rulesPath := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(rulesPath, []byte(`{"one.test":true,"off.one.test":false,"off.test":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	ls := startTestLiveServer(t, rulesPath, upstream{}, upstream{})
	uid := uint32(os.Getuid())
	pub := &fakePublisher{}
	ln, path := listenHelper(t)
	// Reuse the path, as launchd does when it starts the helper again.
	ln.SetUnlinkOnClose(false)
	serve := func(stop <-chan struct{}) {
		conn, err := ln.AcceptUnix()
		if err != nil {
			return
		}
		go func() {
			<-stop
			_ = conn.Close()
		}()
		_ = serveLease(conn, uid, pub)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- ls.holdLease(ctx, path+".missing") }()
	state := func(want, reason string) {
		t.Helper()
		waitForCondition(t, 3*leaseInterval, func() bool {
			st := ls.Status()
			return st.State == want && strings.Contains(st.StateReason, reason)
		}, "state "+want+" "+reason)
	}
	state(StateSetup, "does not answer")
	cancel()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}

	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	stopHelper := make(chan struct{})
	go serve(stopHelper)
	go func() { stopped <- ls.holdLease(ctx, path) }()
	state(StateApplied, "")
	first := pub.current()
	if body := fetchPAC(t, first); !strings.Contains(body, `"one.test"`) || !strings.Contains(body, `"off.one.test"`) || strings.Contains(body, `"off.test"`) || !strings.Contains(body, ls.Addr()) {
		t.Fatalf("unexpected PAC: %s", body)
	}

	// A saved change is applied before the reload answers.
	store := domainrules.Store{Path: rulesPath}
	change := func(operation domainrules.Operation, host string) Status {
		t.Helper()
		if _, err := store.Update(operation, host); err != nil {
			t.Fatal(err)
		}
		st, err := RequestReload(context.Background(), rulesPath)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	if st := change(domainrules.Add, "two.test"); st.State != StateApplied || pub.current() == first || !strings.Contains(fetchPAC(t, pub.current()), "two.test") {
		t.Fatalf("add: %+v at %s", st, pub.current())
	}
	change(domainrules.Disable, "two.test")
	if st := change(domainrules.Disable, "one.test"); st.State != StateSaved || pub.current() != "" {
		t.Fatalf("no enabled site: %+v at %q", st, pub.current())
	}
	if st := change(domainrules.Enable, "one.test"); st.State != StateApplied {
		t.Fatalf("enable: %+v", st)
	}

	// Another proxy configuration pauses routing, and its end resumes it.
	before := pub.current()
	pub.fail(errors.New("another configuration"))
	state(StateSaved, "another configuration")
	if pub.current() != "" {
		t.Fatal("entry stayed next to another configuration")
	}
	pub.fail(nil)
	state(StateApplied, "")
	if pub.current() == before {
		t.Fatal("restarted PAC server kept its address")
	}

	// The helper ends and a new one starts on the same socket.
	before = pub.current()
	go serve(ctx.Done())
	close(stopHelper)
	waitForCondition(t, 3*leaseInterval, func() bool {
		url := pub.current()
		return url != "" && url != before && ls.Status().State == StateApplied
	}, "routing did not return after the helper ended")

	cancel()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	waitForCondition(t, time.Second, func() bool { return pub.current() == "" }, "entry outlived the agent")
	_ = ln.Close()
}

func TestAgentReportsAnotherHelperVersion(t *testing.T) {
	ln, path := listenHelper(t)
	defer ln.Close()
	go func() {
		conn, err := ln.AcceptUnix()
		if err != nil {
			return
		}
		_ = json.NewEncoder(conn).Encode(leaseReply{Version: HelperVersion + 1})
		_ = conn.Close()
	}()
	proxyLn := startAnswering(t, "tcp4", "127.0.0.1:0")
	l := &lease{socket: path, listener: proxyLn.(*net.TCPListener)}
	if state, reason := l.update(hostRules{"site.test": true}); state != StateSetup || !strings.Contains(reason, "different version") {
		t.Fatalf("state %q, reason %q", state, reason)
	}
}
