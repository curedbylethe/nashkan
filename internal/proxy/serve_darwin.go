package proxy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"syscall"
	"time"

	"github.com/curedbylethe/nashkan/internal/domainrules"
	"github.com/curedbylethe/nashkan/internal/netpath"
)

type serverConfig struct {
	agent     bool
	out       io.Writer
	rulesPath string
	port      uint16
	selected  upstream
	ordinary  upstream
}

type liveServer struct {
	proxy       *proxy
	listener    net.Listener
	server      *http.Server
	controlLn   net.Listener
	controlSrv  *http.Server
	watchCancel context.CancelFunc
	watchDone   <-chan struct{}
	serveErr    chan error
	controlErr  chan error
	stopNetwork func()
	wg          sync.WaitGroup
	closeOnce   sync.Once
}

// The helper can still hold the previous listener while withdrawing the PAC.
func listenProxy(ctx context.Context, cfg serverConfig) (net.Listener, error) {
	listen := func(port uint16) (net.Listener, error) {
		return net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	}
	if !cfg.agent || cfg.port == 0 {
		return listen(cfg.port)
	}
	deadline := time.Now().Add(250 * time.Millisecond)
	for {
		ln, err := listen(cfg.port)
		if err == nil {
			return ln, nil
		}
		remaining := time.Until(deadline)
		if !errors.Is(err, syscall.EADDRINUSE) || remaining <= 0 {
			return listen(0)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(min(20*time.Millisecond, remaining)):
		}
	}
}

func startServer(ctx context.Context, cfg serverConfig) (*liveServer, error) {
	resolvedPath, err := domainrules.ResolvePath(cfg.rulesPath)
	if err != nil {
		return nil, err
	}
	rules, err := domainrules.Read(resolvedPath)
	if err != nil {
		return nil, err
	}
	sockPath, err := ControlSocketPath(resolvedPath)
	if err != nil {
		return nil, err
	}
	controlLn, err := listenControl(sockPath)
	if err != nil {
		return nil, err
	}
	listener, err := listenProxy(ctx, cfg)
	if err != nil {
		_ = controlLn.Close()
		return nil, err
	}

	p := newProxy(resolvedPath, rules, cfg.selected, cfg.ordinary)
	p.address = listener.Addr().String()
	// Control starts before the first lease reply. Only foreground servers have an empty state.
	if cfg.agent {
		p.portChanged = cfg.port != 0 && int(cfg.port) != listener.Addr().(*net.TCPAddr).Port
		p.state, p.stateReason = StateSetup, "waiting for the Nashkan helper"
	}
	watchCtx, watchCancel := context.WithCancel(ctx)
	watchDone, err := startRulesWatcher(watchCtx, resolvedPath, func() {
		_, _ = p.reload()
	})
	if err != nil {
		watchCancel()
		_ = listener.Close()
		_ = controlLn.Close()
		return nil, err
	}
	// Close any edit window between the initial Read and watcher registration.
	_, _ = p.reload()

	server := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		MaxHeaderBytes:    16 << 10,
		Handler:           p,
	}
	controlSrv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		MaxHeaderBytes:    16 << 10,
		Handler:           controlHandler(p),
	}

	ls := &liveServer{
		proxy:       p,
		listener:    listener,
		server:      server,
		controlLn:   controlLn,
		controlSrv:  controlSrv,
		watchCancel: watchCancel,
		watchDone:   watchDone,
		serveErr:    make(chan error, 1),
		controlErr:  make(chan error, 1),
	}
	ls.wg.Add(2)
	go func() {
		defer ls.wg.Done()
		ls.controlErr <- controlSrv.Serve(controlLn)
	}()
	go func() {
		defer ls.wg.Done()
		ls.serveErr <- server.Serve(listener)
	}()

	if cfg.out != nil {
		p.mu.Lock()
		current := p.snapshot.rules
		p.mu.Unlock()
		fmt.Fprintf(cfg.out, "proxy=http://%s\n", listener.Addr())
		fmt.Fprintf(cfg.out, "pac=%s\n", current.pacURL(listener.Addr().String()))
	}
	return ls, nil
}

func (ls *liveServer) Addr() string {
	return ls.listener.Addr().String()
}

func (ls *liveServer) Status() Status {
	return ls.proxy.status()
}

func (ls *liveServer) Close() error {
	ls.closeOnce.Do(func() {
		if ls.stopNetwork != nil {
			ls.stopNetwork()
		}
		ls.watchCancel()
		<-ls.watchDone
		ls.proxy.closeAllTunnels()
		_ = ls.server.Close()
		_ = ls.controlSrv.Close()
		ls.wg.Wait()
	})
	return nil
}

// Serve routes HTTPS for the enabled hosts in the rules file through the
// physical network, until the listener fails. It prints the proxy and PAC URLs
// to out. An empty interfaceName or resolverIP is discovered and kept current.
func Serve(out io.Writer, rulesPath, interfaceName, resolverIP string, port uint16) error {
	return ServeContext(context.Background(), out, rulesPath, interfaceName, resolverIP, port)
}

// ServeContext runs Serve until ctx is canceled or either listener fails.
func ServeContext(ctx context.Context, out io.Writer, rulesPath, interfaceName, resolverIP string, port uint16) error {
	ls, err := startConfiguredServer(ctx, serverConfig{out: out, rulesPath: rulesPath, port: port}, interfaceName, resolverIP)
	if err != nil {
		return err
	}
	defer ls.Close()
	return ls.wait(ctx, nil)
}

// ServeSystemContext supplies checked PAC URLs to the system proxy publisher.
func ServeSystemContext(ctx context.Context, rulesPath, interfaceName, resolverIP string, port uint16, publish func(string) error, withdraw func()) error {
	ls, err := startConfiguredServer(ctx, serverConfig{rulesPath: rulesPath, port: port}, interfaceName, resolverIP)
	if err != nil {
		return err
	}
	defer ls.Close()
	pac, err := startPAC()
	if err != nil {
		return err
	}
	defer pac.close()
	return ls.servePAC(ctx, pac, publish, withdraw)
}

func startConfiguredServer(ctx context.Context, cfg serverConfig, interfaceName, resolverIP string) (*liveServer, error) {
	if _, err := domainrules.Read(cfg.rulesPath); err != nil {
		return nil, err
	}
	if interfaceName != "" {
		iface, err := net.InterfaceByName(interfaceName)
		if err != nil {
			return nil, err
		}
		if iface.Flags&net.FlagLoopback != 0 {
			return nil, errors.New("choose a physical interface, not loopback")
		}
	}
	var resolver netip.Addr
	if resolverIP != "" {
		var err error
		if resolver, err = netip.ParseAddr(resolverIP); err != nil {
			return nil, fmt.Errorf("resolver: %w", err)
		}
		// Without -interface, any zone passes here and is compared with each discovered interface.
		if err := netpath.CheckResolver(resolver, cmp.Or(interfaceName, resolver.Zone(), "unknown")); err != nil {
			return nil, err
		}
	}

	ordinary := net.Dialer{Timeout: 2 * time.Second}
	cfg.selected = upstream{label: "selected", err: errors.New("the physical network is not known yet")}
	cfg.ordinary = upstream{label: "ordinary", resolve: net.DefaultResolver.LookupNetIP, dial: ordinary.DialContext}
	if interfaceName != "" && resolverIP != "" {
		iface, err := net.InterfaceByName(interfaceName)
		if err != nil {
			return nil, err
		}
		cfg.selected = selectedUpstream(netpath.Path{Interface: iface.Name, Index: iface.Index}, resolver)
		cfg.selected.network = fmt.Sprintf("%s, DNS %s, set with -interface and -resolver", iface.Name, resolver)
		return startServer(ctx, cfg)
	}

	ls, err := startServer(ctx, cfg)
	if err != nil {
		return nil, err
	}
	networkCtx, cancel := context.WithCancel(ctx)
	done, err := netpath.Watch(networkCtx, interfaceName, resolverIP == "", func(path netpath.Path, err error) {
		if err == nil && resolver.IsValid() {
			path.Resolvers = []netip.Addr{resolver}
			err = netpath.CheckResolver(resolver, path.Interface)
		}
		if err != nil {
			ls.proxy.setSelected(upstream{label: "selected", err: err})
			return
		}
		ls.proxy.setSelected(selectedUpstream(path, resolver))
	})
	if err != nil {
		cancel()
		_ = ls.Close()
		return nil, err
	}
	ls.stopNetwork = func() {
		cancel()
		<-done
	}
	return ls, nil
}

// selectedUpstream scopes DNS and connections to path. A manual resolver gets
// direct queries. Otherwise the system resolver asks the network's own server.
func selectedUpstream(path netpath.Path, manual netip.Addr) upstream {
	direct := net.Dialer{Timeout: 2 * time.Second, Control: bindInterface(path.Index)}
	up := upstream{
		label:   "selected interface=" + path.Interface,
		network: path.String(),
		dial:    direct.DialContext,
		resolve: func(ctx context.Context, _, host string) ([]netip.Addr, error) {
			log.Printf("selected DNS interface=%s via the system resolver", path.Interface)
			return path.Lookup(ctx, host)
		},
	}
	if manual.IsValid() {
		resolver := &net.Resolver{
			PreferGo: true,
			Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				conn, err := direct.DialContext(ctx, network, netip.AddrPortFrom(manual, 53).String())
				if err == nil {
					log.Printf("selected DNS %s interface=%s local=%s resolver=%s", network, path.Interface, conn.LocalAddr(), conn.RemoteAddr())
				}
				return conn, err
			},
		}
		// Both families stay unset when both flags are given.
		family := "ip"
		if path.IPv4 && !path.IPv6 {
			family = "ip4"
		} else if path.IPv6 && !path.IPv4 {
			family = "ip6"
		}
		up.resolve = func(ctx context.Context, _, host string) ([]netip.Addr, error) {
			return resolver.LookupNetIP(ctx, family, host)
		}
	}
	return up
}

func (ls *liveServer) servePAC(ctx context.Context, pac *pacServer, publish func(string) error, withdraw func()) error {
	defer withdraw()
	fail := make(chan error, 1)
	p := ls.proxy
	p.reloadMu.Lock()
	var failed error
	check := func() error {
		if failed != nil {
			return failed
		}
		pacURL, err := pac.check(ctx)
		if err == nil {
			err = publish(pacURL)
		}
		if err != nil {
			failed = err
			pac.close()
			fail <- err
		}
		return err
	}
	p.onRules = func(rules hostRules) error {
		pac.replace(rules.pacScript(ls.Addr()))
		return check()
	}
	err := p.onRules(p.snapshot.rules)
	p.reloadMu.Unlock()
	defer func() {
		p.reloadMu.Lock()
		p.onRules = nil
		p.reloadMu.Unlock()
	}()
	if err != nil {
		return err
	}

	// The publisher withdraws if these checks stop arriving.
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	done := make(chan struct{})
	stop := make(chan struct{})
	defer func() {
		close(stop)
		<-done
	}()
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				p.reloadMu.Lock()
				err := check()
				p.reloadMu.Unlock()
				if err != nil {
					return
				}
			}
		}
	}()
	return ls.wait(ctx, fail)
}

func (ls *liveServer) wait(ctx context.Context, pacErr <-chan error) error {
	select {
	case err := <-pacErr:
		return err
	case <-ctx.Done():
		return nil
	case err := <-ls.serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case err := <-ls.controlErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func bindInterface(index int) func(string, string, syscall.RawConn) error {
	return func(network, _ string, conn syscall.RawConn) error {
		level, option := syscall.IPPROTO_IP, syscall.IP_BOUND_IF
		switch network {
		case "tcp6", "udp6":
			level, option = syscall.IPPROTO_IPV6, syscall.IPV6_BOUND_IF
		case "tcp4", "udp4":
		default:
			return fmt.Errorf("cannot scope socket for %s", network)
		}
		var bindErr error
		err := conn.Control(func(fd uintptr) {
			bindErr = syscall.SetsockoptInt(int(fd), level, option, index)
		})
		if err != nil {
			return err
		}
		return bindErr
	}
}
