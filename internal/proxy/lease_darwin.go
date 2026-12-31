package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"slices"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/curedbylethe/nashkan/internal/domainrules"
)

// HelperVersion identifies the protocol and the behavior of the installed
// helper. Raise it only when an installed helper must be replaced, because
// setup then asks for the administrator password.
//
// A connection starts with one byte, the agent's version, that carries the
// agent's listening socket. The helper greets with a leaseReply and then answers
// every request with another one. Every version must keep that byte and the
// version field in the greeting.
const HelperVersion = 2

const (
	leaseInterval = time.Second
	// leaseTimeout bounds how long an entry outlives an agent that stops answering.
	leaseTimeout = 4 * time.Second
	// greetTimeout is short, because rule changes wait while the agent connects.
	greetTimeout = 500 * time.Millisecond
	probeTimeout = time.Second
	maxHosts     = 5000
	maxRequest   = 2 << 20 // more than maxHosts names of the greatest length
)

// leaseRequest lists the enabled hosts and the hosts below them that are not
// routed. Without Hosts, both stay unchanged.
type leaseRequest struct {
	Hosts  *[]string `json:"hosts,omitempty"`
	Except []string  `json:"except,omitempty"`
}

type leaseReply struct {
	Version int    `json:"version"`
	Applied bool   `json:"applied"`
	Reason  string `json:"reason,omitempty"`
}

// Publisher owns the macOS proxy entry.
type Publisher interface {
	// Publish checks that Nashkan may route now, then adds or updates the entry.
	// It runs about once per second, also when the address is unchanged.
	Publish(pacURL string) error
	Withdraw()
}

// ServeHelper accepts leases from the user uid, one at a time, until no agent
// has connected for the idle time. It trusts nothing that a connection sends.
func ServeHelper(ln *net.UnixListener, uid uint32, idle time.Duration, pub Publisher) error {
	for {
		_ = ln.SetDeadline(time.Now().Add(idle))
		conn, err := ln.AcceptUnix()
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := serveLease(conn, uid, pub); err != nil && !errors.Is(err, io.EOF) {
			log.Printf("lease ended: %v", err)
		}
	}
}

func serveLease(conn *net.UnixConn, uid uint32, pub Publisher) error {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(leaseTimeout))
	peer, err := peerUID(conn)
	if err != nil {
		return err
	}
	if peer != uid {
		return fmt.Errorf("refused user %d", peer)
	}
	version, listener, err := receiveSocket(conn)
	if err != nil {
		return err
	}
	// Holding the socket keeps its port from other programs until the entry is gone.
	defer syscall.Close(listener)
	output := json.NewEncoder(conn)
	refuse := func(err error) error {
		_ = output.Encode(leaseReply{Version: HelperVersion, Reason: err.Error()})
		return err
	}
	if version != HelperVersion {
		return refuse(fmt.Errorf("the agent uses helper version %d", version))
	}
	address, err := listenerAddress(listener)
	if err != nil {
		return refuse(err)
	}

	// This fails if the agent gave up before the helper started, so it publishes nothing.
	if err := output.Encode(leaseReply{Version: HelperVersion}); err != nil {
		return err
	}

	var (
		hosts    hostRules
		hostsErr error
		stale    bool
		pac      *pacServer
	)
	withdraw := func() {
		pub.Withdraw()
		if pac != nil {
			pac.close()
			pac = nil
		}
	}
	defer withdraw()
	apply := func() error {
		if hostsErr != nil {
			return hostsErr
		}
		if len(hosts) == 0 {
			return errors.New("no site is enabled")
		}
		if err := probe(address); err != nil {
			return fmt.Errorf("the proxy does not answer: %w", err)
		}
		if pac == nil {
			started, err := startPAC()
			if err != nil {
				return err
			}
			pac, stale = started, true
		}
		if stale {
			pac.replace(hosts.pacScript(address))
			stale = false
		}
		pacURL, err := pac.check(context.Background())
		if err != nil {
			return err
		}
		return pub.Publish(pacURL)
	}

	limited := &io.LimitedReader{R: requestReader{conn}}
	input := json.NewDecoder(limited)
	input.DisallowUnknownFields()
	for {
		_ = conn.SetDeadline(time.Now().Add(leaseTimeout))
		limited.N = maxRequest
		var request leaseRequest
		if err := input.Decode(&request); err != nil {
			return err
		}
		if request.Hosts != nil {
			hosts, hostsErr = checkHosts(*request.Hosts, request.Except)
			stale = true
		}
		reply := leaseReply{Version: HelperVersion, Applied: true}
		if err := apply(); err != nil {
			// A restarted PAC server gets a new address, so browsers do not wait to retry.
			withdraw()
			reply.Applied, reply.Reason = false, err.Error()
		}
		if err := output.Encode(reply); err != nil {
			return err
		}
	}
}

func peerUID(conn *net.UnixConn) (uint32, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var peer *unix.Xucred
	var peerErr error
	if err := raw.Control(func(fd uintptr) {
		peer, peerErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if peerErr != nil {
		return 0, fmt.Errorf("identify the connecting user: %w", peerErr)
	}
	return peer.Uid, nil
}

// readMessage reads data and every descriptor that came with it. macOS adds
// passed descriptors to this process even for a plain read, so each read from
// an agent must go through here.
func readMessage(conn *net.UnixConn, data []byte) (int, []int, error) {
	// Go cannot parse a truncated control message, and its descriptors would stay
	// open. This has room for more than macOS lets one message carry.
	control := make([]byte, 4096)
	n, controlled, _, _, err := conn.ReadMsgUnix(data, control)
	if err != nil {
		// ReadMsgUnix can return -1 on Darwin. An io.Reader must return a nonnegative count.
		return max(n, 0), nil, err
	}
	messages, err := syscall.ParseSocketControlMessage(control[:controlled])
	var received []int
	for _, message := range messages {
		fds, _ := syscall.ParseUnixRights(&message)
		received = append(received, fds...)
	}
	return n, received, err
}

func closeAll(fds []int) {
	for _, fd := range fds {
		_ = syscall.Close(fd)
	}
}

// receiveSocket reads the version byte and the one socket that comes with it.
// The caller closes the descriptor. An os.File could change its blocking mode,
// which the agent shares.
func receiveSocket(conn *net.UnixConn) (byte, int, error) {
	var version [1]byte
	_, received, err := readMessage(conn, version[:])
	if err == nil && len(received) != 1 {
		err = errors.New("expected exactly one listening socket")
	}
	if err != nil {
		closeAll(received)
		return 0, -1, err
	}
	return version[0], received[0], nil
}

// requestReader reads requests and closes descriptors that do not belong there.
type requestReader struct{ conn *net.UnixConn }

func (r requestReader) Read(data []byte) (int, error) {
	n, received, err := readMessage(r.conn, data)
	closeAll(received)
	return n, err
}

func listenerAddress(fd int) (string, error) {
	local, err := syscall.Getsockname(fd)
	if err != nil {
		return "", err
	}
	ipv4, ok := local.(*syscall.SockaddrInet4)
	if !ok || ipv4.Addr != [4]byte{127, 0, 0, 1} {
		return "", errors.New("the listener must use 127.0.0.1")
	}
	// macOS cannot query the listening state. This call fails for any other kind of socket.
	if err := syscall.Listen(fd, syscall.SOMAXCONN); err != nil {
		return "", fmt.Errorf("the socket is not a TCP listener: %w", err)
	}
	return netip.AddrPortFrom(netip.AddrFrom4(ipv4.Addr), uint16(ipv4.Port)).String(), nil
}

func checkHosts(hosts, except []string) (hostRules, error) {
	if len(hosts)+len(except) > maxHosts {
		return nil, fmt.Errorf("more than %d sites and exceptions are in use", maxHosts)
	}
	rules := make(hostRules, len(hosts)+len(except))
	for i, host := range slices.Concat(hosts, except) {
		if normal, err := domainrules.NormalizeHost(host); err != nil || normal != host {
			return nil, fmt.Errorf("invalid hostname %q", host)
		}
		rules[host] = i < len(hosts)
	}
	return rules, nil
}

// ProbeLoopback checks for a reply without sending a destination or opening a tunnel.
func ProbeLoopback(address string) error {
	endpoint, err := netip.ParseAddrPort(address)
	if err != nil || endpoint.Addr() != netip.AddrFrom4([4]byte{127, 0, 0, 1}) || endpoint.Port() == 0 {
		return errors.New("expected a local Nashkan proxy address")
	}
	return probe(endpoint.String())
}

// probe gets any answer from the proxy. A stopped process still accepts connections.
func probe(address string) error {
	conn, err := net.DialTimeout("tcp4", address, probeTimeout)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(probeTimeout))
	if _, err := io.WriteString(conn, "GET / HTTP/1.0\r\n\r\n"); err != nil {
		return err
	}
	_, err = conn.Read(make([]byte, 1))
	return err
}

// ServeAgent runs the proxy on a free port and asks the helper at socket to
// route the enabled hosts to it, until ctx ends or the proxy fails.
func ServeAgent(ctx context.Context, rulesPath, socket string, previous uint16, save func(uint16)) error {
	ls, err := startConfiguredServer(ctx, serverConfig{rulesPath: rulesPath, agent: true, port: previous}, "", "")
	if err != nil {
		return err
	}
	defer ls.Close()
	port := uint16(ls.listener.Addr().(*net.TCPAddr).Port)
	if port != previous {
		save(port)
	}
	return ls.holdLease(ctx, socket)
}

func (ls *liveServer) holdLease(ctx context.Context, socket string) error {
	p := ls.proxy
	l := &lease{socket: socket, listener: ls.listener.(*net.TCPListener)}
	// update runs under reloadMu, after the proxy switched to the current rules.
	update := func() { p.setState(l.update(p.snapshot.rules)) }
	p.reloadMu.Lock()
	p.onRules = func(hostRules) error {
		l.sent = false
		update()
		return nil
	}
	update()
	p.reloadMu.Unlock()

	loop, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(leaseInterval)
		defer ticker.Stop()
		for {
			select {
			case <-loop.Done():
				return
			case <-ticker.C:
				p.reloadMu.Lock()
				if loop.Err() == nil {
					update()
				}
				p.reloadMu.Unlock()
			}
		}
	}()
	defer func() {
		cancel()
		<-done
		p.reloadMu.Lock()
		p.onRules = nil
		l.drop()
		p.reloadMu.Unlock()
	}()
	return ls.wait(ctx, nil)
}

// lease is the agent's end of one helper connection.
type lease struct {
	socket   string
	listener *net.TCPListener
	conn     *net.UnixConn
	input    *json.Decoder
	sent     bool
	greeted  bool // by any helper since the agent started
}

func (l *lease) drop() {
	if l.conn != nil {
		_ = l.conn.Close()
		l.conn = nil
	}
}

var errHelperVersion = errors.New("the installed Nashkan helper has a different version")

// open connects and passes the listener. It fails unless the helper greets back.
func (l *lease) open() error {
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: l.socket, Net: "unix"})
	if err != nil {
		// launchd keeps the socket open while the helper is installed for this user.
		l.greeted = false
		return err
	}
	raw, err := l.listener.SyscallConn()
	if err == nil {
		var sendErr error
		_ = conn.SetDeadline(time.Now().Add(greetTimeout))
		err = raw.Control(func(fd uintptr) {
			_, _, sendErr = conn.WriteMsgUnix([]byte{HelperVersion}, syscall.UnixRights(int(fd)), nil)
		})
		err = errors.Join(err, sendErr)
	}
	input := json.NewDecoder(conn)
	var greeting leaseReply
	if err == nil {
		err = input.Decode(&greeting)
	}
	if err == nil && greeting.Version != HelperVersion {
		err = errHelperVersion
	}
	if err != nil {
		_ = conn.Close()
		return err
	}
	l.conn, l.input, l.sent, l.greeted = conn, input, false, true
	return nil
}

// update renews the lease for rules and returns the resulting state and its reason.
func (l *lease) update(rules hostRules) (string, string) {
	if l.conn == nil {
		if err := l.open(); errors.Is(err, errHelperVersion) {
			return StateSetup, err.Error()
		} else if err != nil && l.greeted {
			return StateSaved, "the Nashkan helper stopped; macOS starts it again within about 10 seconds"
		} else if err != nil {
			return StateSetup, "the Nashkan helper does not answer: " + err.Error()
		}
	}
	var request leaseRequest
	if !l.sent {
		hosts, except := rules.active()
		request.Hosts, request.Except = &hosts, except
	}
	_ = l.conn.SetDeadline(time.Now().Add(leaseTimeout))
	var reply leaseReply
	err := json.NewEncoder(l.conn).Encode(request)
	if err == nil {
		err = l.input.Decode(&reply)
	}
	if err != nil {
		l.drop()
		return StateSaved, "the Nashkan helper stopped answering; trying again"
	}
	l.sent = true
	if !reply.Applied {
		return StateSaved, reply.Reason
	}
	return StateApplied, ""
}
