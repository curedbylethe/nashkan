package proxy

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/curedbylethe/nashkan/internal/domainrules"
)

type TunnelPath string

const (
	PathSelected TunnelPath = "selected"
	PathOrdinary TunnelPath = "ordinary"
)

// States of the background service, from the user's point of view.
const (
	StateSaved   = "Saved"
	StateApplied = "Applied to macOS"
	StateSetup   = "Setup needed"
)

type Status struct {
	Address         string    `json:"address,omitempty"`
	RulesPath       string    `json:"rules_path"`
	RulesDigest     string    `json:"rules_digest"`
	RuleCount       int       `json:"rule_count"`
	EnabledCount    int       `json:"enabled_count"`
	LoadedAt        time.Time `json:"loaded_at"`
	LastError       string    `json:"last_error,omitempty"`
	SelectedTunnels int       `json:"selected_tunnels"`
	OrdinaryTunnels int       `json:"ordinary_tunnels"`
	Network         string    `json:"network,omitempty"`
	NetworkError    string    `json:"network_error,omitempty"`
	// State is empty unless the background service runs this proxy.
	State       string `json:"state,omitempty"`
	StateReason string `json:"state_reason,omitempty"`
}

type ruleSnapshot struct {
	rules        hostRules
	digest       string
	enabledCount int
	loadedAt     time.Time
}

func newRuleSnapshot(rules map[string]bool) *ruleSnapshot {
	cloned := make(hostRules, len(rules))
	enabledCount := 0
	for host, enabled := range rules {
		cloned[host] = enabled
		if enabled {
			enabledCount++
		}
	}
	return &ruleSnapshot{
		rules:        cloned,
		digest:       domainrules.Digest(cloned),
		enabledCount: enabledCount,
		loadedAt:     time.Now().UTC(),
	}
}

type upstream struct {
	label   string
	network string
	err     error // why the path is unavailable
	resolve func(context.Context, string, string) ([]netip.Addr, error)
	dial    func(context.Context, string, string) (net.Conn, error)
}

func (up upstream) connect(ctx context.Context, host, port string) (net.Conn, error) {
	if up.err != nil {
		return nil, up.err
	}
	addresses, err := up.resolve(ctx, "ip", host+".")
	if err != nil {
		return nil, fmt.Errorf("DNS: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("canceled: %w", err)
	}
	lastErr := fmt.Errorf("DNS returned no public destination addresses")
	for _, ip := range addresses {
		ip = ip.Unmap()
		if !publicDestination(ip) {
			continue
		}
		conn, err := up.dial(ctx, "tcp", net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = fmt.Errorf("connect: %w", err)
		if ctx.Err() != nil {
			break
		}
	}
	return nil, lastErr
}

type trackedTunnel struct {
	id     uint64
	host   string
	path   TunnelPath
	cancel context.CancelFunc

	mu     sync.Mutex
	closed bool
	target net.Conn
	client net.Conn
}

func (t *trackedTunnel) close() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	cancel := t.cancel
	target := t.target
	client := t.client
	t.target = nil
	t.client = nil
	t.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if target != nil {
		_ = target.Close()
	}
	if client != nil {
		_ = client.Close()
	}
}

func (t *trackedTunnel) attachTarget(conn net.Conn) bool {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		_ = conn.Close()
		return false
	}
	t.target = conn
	t.mu.Unlock()
	return true
}

func (t *trackedTunnel) attachClient(conn net.Conn) bool {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return false
	}
	t.client = conn
	t.mu.Unlock()
	return true
}

func (t *trackedTunnel) isClosed() bool {
	t.mu.Lock()
	closed := t.closed
	t.mu.Unlock()
	return closed
}

// lostAddress reports whether the tunnel's local address is missing from local.
func (t *trackedTunnel) lostAddress(local []net.Addr) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.target == nil {
		return false
	}
	address, ok := t.target.LocalAddr().(*net.TCPAddr)
	return ok && !slices.ContainsFunc(local, func(candidate net.Addr) bool {
		network, ok := candidate.(*net.IPNet)
		return ok && network.IP.Equal(address.IP)
	})
}

type proxy struct {
	rulesPath string
	selected  upstream
	ordinary  upstream

	reloadMu sync.Mutex
	onRules  func(hostRules) error

	mu            sync.Mutex
	snapshot      *ruleSnapshot
	lastError     string
	state         string
	stateReason   string
	address       string
	nextID        uint64
	tunnels       map[string]map[uint64]*trackedTunnel
	selectedCount int
	ordinaryCount int
	closing       bool
	wg            sync.WaitGroup
}

func newProxy(rulesPath string, initial map[string]bool, selected, ordinary upstream) *proxy {
	return &proxy{
		rulesPath: rulesPath,
		selected:  selected,
		ordinary:  ordinary,
		snapshot:  newRuleSnapshot(initial),
		tunnels:   make(map[string]map[uint64]*trackedTunnel),
	}
}

func (p *proxy) beginTunnel(ctx context.Context, host string) (*trackedTunnel, upstream, context.Context, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closing {
		return nil, upstream{}, nil, false
	}
	path := PathOrdinary
	up := p.ordinary
	if p.snapshot.rules.selected(host) {
		path = PathSelected
		up = p.selected
	}
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	p.nextID++
	tunnel := &trackedTunnel{
		id:     p.nextID,
		host:   host,
		path:   path,
		cancel: cancel,
	}
	byHost := p.tunnels[host]
	if byHost == nil {
		byHost = make(map[uint64]*trackedTunnel)
		p.tunnels[host] = byHost
	}
	byHost[tunnel.id] = tunnel
	if path == PathSelected {
		p.selectedCount++
	} else {
		p.ordinaryCount++
	}
	p.wg.Add(1)
	return tunnel, up, dialCtx, true
}

func (p *proxy) removeTunnel(t *trackedTunnel) {
	p.mu.Lock()
	if byHost := p.tunnels[t.host]; byHost != nil {
		if _, exists := byHost[t.id]; exists {
			delete(byHost, t.id)
			if len(byHost) == 0 {
				delete(p.tunnels, t.host)
			}
			if t.path == PathSelected {
				p.selectedCount--
			} else {
				p.ordinaryCount--
			}
		}
	}
	p.mu.Unlock()
	p.wg.Done()
}

func (p *proxy) applyRules(rules map[string]bool) (changed bool, closed int, hadError bool, digest string) {
	next := newRuleSnapshot(rules)

	p.mu.Lock()
	hadError = p.lastError != ""
	p.lastError = ""
	if p.snapshot != nil && p.snapshot.digest == next.digest {
		digest = p.snapshot.digest
		p.mu.Unlock()
		return false, 0, hadError, digest
	}
	p.snapshot = next
	// The old lease decision only applies to the previous snapshot.
	if p.state != "" {
		p.awaitLease()
	}
	digest = next.digest
	var toClose []*trackedTunnel
	for host, byHost := range p.tunnels {
		enabled := next.rules.selected(host)
		for _, tunnel := range byHost {
			if (tunnel.path == PathSelected && !enabled) || (tunnel.path == PathOrdinary && enabled) {
				toClose = append(toClose, tunnel)
			}
		}
	}
	p.mu.Unlock()

	for _, tunnel := range toClose {
		tunnel.close()
	}
	return true, len(toClose), hadError, digest
}

// setSelected routes new selected tunnels through up and closes selected
// tunnels whose local address left this Mac, because they can only stall.
func (p *proxy) setSelected(up upstream) {
	local, localErr := net.InterfaceAddrs()

	p.mu.Lock()
	changed := up.network != p.selected.network || fmt.Sprint(up.err) != fmt.Sprint(p.selected.err)
	p.selected = up
	var toClose []*trackedTunnel
	for _, byHost := range p.tunnels {
		for _, tunnel := range byHost {
			if localErr == nil && tunnel.path == PathSelected && tunnel.lostAddress(local) {
				toClose = append(toClose, tunnel)
			}
		}
	}
	p.mu.Unlock()

	for _, tunnel := range toClose {
		tunnel.close()
	}
	if up.err != nil && changed {
		log.Printf("selected network unavailable: %v closed_tunnels=%d", up.err, len(toClose))
	} else if changed || len(toClose) > 0 {
		log.Printf("selected network: %s closed_tunnels=%d", up.network, len(toClose))
	}
}

func (p *proxy) reload() (Status, error) {
	p.reloadMu.Lock()
	defer p.reloadMu.Unlock()

	rules, err := domainrules.Read(p.rulesPath)
	if err != nil {
		p.mu.Lock()
		if err.Error() != p.lastError {
			log.Printf("rules reload failed (keeping loaded snapshot %s): %v", p.snapshot.digest, err)
			p.lastError = err.Error()
		}
		st := p.statusLocked()
		p.mu.Unlock()
		return st, err
	}

	changed, closed, hadError, digest := p.applyRules(rules)
	if changed {
		log.Printf("rules reloaded digest=%s closed_tunnels=%d", digest, closed)
		if p.onRules != nil {
			if err := p.onRules(rules); err != nil {
				return p.status(), err
			}
		}
	} else if hadError {
		log.Printf("rules reload recovered digest=%s", digest)
	}
	return p.status(), nil
}

// awaitLease marks the agent unready before startup or with mu held.
func (p *proxy) awaitLease() {
	p.state, p.stateReason = StateSetup, "waiting for the Nashkan helper"
}

func (p *proxy) setState(state, reason string) {
	p.mu.Lock()
	changed := state != p.state || reason != p.stateReason
	p.state, p.stateReason = state, reason
	p.mu.Unlock()
	if changed {
		log.Printf("state: %s %s", state, reason)
	}
}

func (p *proxy) status() Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.statusLocked()
}

func (p *proxy) statusLocked() Status {
	networkError := ""
	if p.selected.err != nil {
		networkError = p.selected.err.Error()
	}
	return Status{
		RulesPath:       p.rulesPath,
		RulesDigest:     p.snapshot.digest,
		RuleCount:       len(p.snapshot.rules),
		EnabledCount:    p.snapshot.enabledCount,
		LoadedAt:        p.snapshot.loadedAt,
		LastError:       p.lastError,
		SelectedTunnels: p.selectedCount,
		OrdinaryTunnels: p.ordinaryCount,
		Network:         p.selected.network,
		NetworkError:    networkError,
		State:           p.state,
		StateReason:     p.stateReason,
		Address:         p.address,
	}
}

func (p *proxy) closeAllTunnels() {
	p.mu.Lock()
	p.closing = true
	var toClose []*trackedTunnel
	for _, byHost := range p.tunnels {
		for _, tunnel := range byHost {
			toClose = append(toClose, tunnel)
		}
	}
	p.mu.Unlock()

	for _, tunnel := range toClose {
		tunnel.close()
	}
	p.wg.Wait()
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		http.Error(w, "use HTTPS through this proxy", http.StatusMethodNotAllowed)
		return
	}
	host, port, err := net.SplitHostPort(r.URL.Host)
	if err != nil || (port != "443" && port != "8443") {
		http.Error(w, "expected CONNECT hostname:port (supported ports are 443 and 8443)", http.StatusBadRequest)
		return
	}
	host, err = domainrules.NormalizeHost(host)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	tunnel, up, dialCtx, ok := p.beginTunnel(r.Context(), host)
	if !ok {
		http.Error(w, "proxy shutting down", http.StatusServiceUnavailable)
		return
	}
	defer func() {
		tunnel.close()
		p.removeTunnel(tunnel)
	}()

	const routeChanged = "route changed while connecting"
	target, err := up.connect(dialCtx, host, port)
	if err != nil {
		if tunnel.isClosed() {
			log.Printf("%s host=%s canceled: route changed during setup", up.label, host)
			http.Error(w, routeChanged, http.StatusServiceUnavailable)
			return
		}
		log.Printf("%s host=%s failed: %v", up.label, host, err)
		http.Error(w, fmt.Sprintf("%s upstream unavailable: %v", up.label, err), http.StatusBadGateway)
		return
	}
	if !tunnel.attachTarget(target) || tunnel.isClosed() {
		log.Printf("%s host=%s canceled: route changed during setup", up.label, host)
		http.Error(w, routeChanged, http.StatusServiceUnavailable)
		return
	}

	client, buffer, err := http.NewResponseController(w).Hijack()
	if err != nil {
		log.Printf("%s host=%s hijack: %v", up.label, host, err)
		return
	}
	if !tunnel.attachClient(client) {
		defer client.Close()
		if err := client.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
			return
		}
		fmt.Fprintf(buffer, "HTTP/1.1 503 Service Unavailable\r\nConnection: close\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\n\r\n%s\n", len(routeChanged)+1, routeChanged)
		_ = buffer.Flush()
		return
	}
	if _, err := buffer.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	if err := buffer.Flush(); err != nil {
		return
	}

	log.Printf("%s host=%s connected local=%s peer=%s", up.label, host, target.LocalAddr(), target.RemoteAddr())
	// Keep any bytes that net/http buffered after the CONNECT headers.
	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		io.Copy(target, buffer)
		if cw, ok := target.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	io.Copy(client, target)
	tunnel.close()
	<-clientDone
}
