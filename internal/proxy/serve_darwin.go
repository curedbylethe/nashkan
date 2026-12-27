package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/curedbylethe/nashkan/internal/domainrules"
)

type serverConfig struct {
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
	sockPath    string
	watchCancel context.CancelFunc
	watchDone   <-chan struct{}
	serveErr    chan error
	controlErr  chan error
	wg          sync.WaitGroup
	closeOnce   sync.Once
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
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", cfg.port))
	if err != nil {
		_ = controlLn.Close()
		_ = os.Remove(sockPath)
		return nil, err
	}

	p := newProxy(resolvedPath, rules, cfg.selected, cfg.ordinary)
	watchCtx, watchCancel := context.WithCancel(ctx)
	watchDone, err := startRulesWatcher(watchCtx, resolvedPath, func() {
		_, _ = p.reload()
	})
	if err != nil {
		watchCancel()
		_ = listener.Close()
		_ = controlLn.Close()
		_ = os.Remove(sockPath)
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
		sockPath:    sockPath,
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
		ls.watchCancel()
		<-ls.watchDone
		ls.proxy.closeAllTunnels()
		_ = ls.server.Close()
		_ = ls.controlSrv.Close()
		_ = os.Remove(ls.sockPath)
		ls.wg.Wait()
	})
	return nil
}

// Serve routes HTTPS for the enabled hosts in the rules file through one
// physical interface, until the listener fails. It prints the proxy and PAC URLs to out.
func Serve(out io.Writer, rulesPath, interfaceName, resolverIP string, port uint16) error {
	return ServeContext(context.Background(), out, rulesPath, interfaceName, resolverIP, port)
}

// ServeContext runs Serve until ctx is canceled or either listener fails.
func ServeContext(ctx context.Context, out io.Writer, rulesPath, interfaceName, resolverIP string, port uint16) error {
	if _, err := domainrules.Read(rulesPath); err != nil {
		return err
	}
	iface, err := net.InterfaceByName(interfaceName)
	if err != nil {
		return err
	}
	if iface.Flags&net.FlagLoopback != 0 {
		return errors.New("choose a physical interface, not loopback")
	}
	dnsIP, err := netip.ParseAddr(resolverIP)
	if err != nil || dnsIP.IsUnspecified() || dnsIP.IsLoopback() || dnsIP.IsMulticast() ||
		(dnsIP.IsLinkLocalUnicast() && dnsIP.Zone() != iface.Name) ||
		(dnsIP.Zone() != "" && dnsIP.Zone() != iface.Name) {
		return errors.New("provide the physical network's DNS resolver as an IP address (with the interface zone for link-local IPv6)")
	}

	direct := net.Dialer{Timeout: 2 * time.Second, Control: bindInterface(iface.Index)}
	ordinary := net.Dialer{Timeout: 2 * time.Second}
	resolver := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			conn, err := direct.DialContext(ctx, network, netip.AddrPortFrom(dnsIP, 53).String())
			if err == nil {
				log.Printf("selected DNS %s interface=%s local=%s resolver=%s", network, iface.Name, conn.LocalAddr(), conn.RemoteAddr())
			}
			return conn, err
		},
	}

	ls, err := startServer(ctx, serverConfig{
		out:       out,
		rulesPath: rulesPath,
		port:      port,
		selected: upstream{label: "selected interface=" + iface.Name,
			resolve: resolver.LookupNetIP, dial: direct.DialContext},
		ordinary: upstream{label: "ordinary",
			resolve: net.DefaultResolver.LookupNetIP, dial: ordinary.DialContext},
	})
	if err != nil {
		return err
	}
	defer func() { _ = ls.Close() }()

	select {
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
