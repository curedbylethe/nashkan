package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"syscall"
	"time"

	"github.com/curedbylethe/nashkan/internal/domainrules"
)

func main() {
	rulesPath := flag.String("rules", "", "JSON file mapping hostnames to enabled states")
	interfaceName := flag.String("interface", "", "physical interface for selected hosts (for example en0)")
	resolverIP := flag.String("resolver", "", "IP address of the physical network's DNS resolver")
	port := flag.Uint("port", 0, "loopback port (0 chooses a free port)")
	flag.Parse()
	if flag.NArg() != 0 || *rulesPath == "" || *interfaceName == "" || *resolverIP == "" || *port > 65535 {
		flag.Usage()
		os.Exit(2)
	}

	rules, err := domainrules.Read(*rulesPath)
	if err != nil {
		log.Fatal(err)
	}
	iface, err := net.InterfaceByName(*interfaceName)
	if err != nil {
		log.Fatal(err)
	}
	if iface.Flags&net.FlagLoopback != 0 {
		log.Fatal("choose a physical interface, not loopback")
	}
	dnsIP, err := netip.ParseAddr(*resolverIP)
	if err != nil || dnsIP.IsUnspecified() || dnsIP.IsLoopback() || dnsIP.IsMulticast() ||
		(dnsIP.IsLinkLocalUnicast() && dnsIP.Zone() != iface.Name) ||
		(dnsIP.Zone() != "" && dnsIP.Zone() != iface.Name) {
		log.Fatal("provide the physical network's DNS resolver as an IP address (with the interface zone for link-local IPv6)")
	}

	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		log.Fatal(err)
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

	fmt.Printf("proxy=http://%s\n", listener.Addr())
	fmt.Printf("pac=%s\n", hostRules(rules).pacURL(listener.Addr().String()))
	log.Fatal(server.Serve(listener))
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
