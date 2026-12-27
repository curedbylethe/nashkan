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
	"syscall"
	"time"

	"github.com/curedbylethe/nashkan/internal/domainrules"
)

// Serve routes HTTPS for the enabled hosts in the rules file through one
// physical interface, until the listener fails. It prints the proxy and PAC URLs to out.
func Serve(out io.Writer, rulesPath, interfaceName, resolverIP string, port uint16) error {
	rules, err := domainrules.Read(rulesPath)
	if err != nil {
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

	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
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
	server := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		MaxHeaderBytes:    16 << 10,
		Handler: &proxy{
			rules: rules,
			selected: upstream{label: "selected interface=" + iface.Name,
				resolve: resolver.LookupNetIP, dial: direct.DialContext},
			ordinary: upstream{label: "ordinary",
				resolve: net.DefaultResolver.LookupNetIP, dial: ordinary.DialContext},
		},
	}

	fmt.Fprintf(out, "proxy=http://%s\n", listener.Addr())
	fmt.Fprintf(out, "pac=%s\n", hostRules(rules).pacURL(listener.Addr().String()))
	return server.Serve(listener)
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
