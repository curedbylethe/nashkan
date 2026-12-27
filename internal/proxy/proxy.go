package proxy

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"time"

	"github.com/curedbylethe/nashkan/internal/domainrules"
)

type upstream struct {
	label   string
	resolve func(context.Context, string, string) ([]netip.Addr, error)
	dial    func(context.Context, string, string) (net.Conn, error)
}

func (up upstream) connect(ctx context.Context, host string) (net.Conn, error) {
	addresses, err := up.resolve(ctx, "ip", host+".")
	if err != nil {
		return nil, fmt.Errorf("DNS: %w", err)
	}
	lastErr := fmt.Errorf("DNS returned no public destination addresses")
	for _, ip := range addresses {
		ip = ip.Unmap()
		if !ip.IsGlobalUnicast() || ip.IsPrivate() {
			continue
		}
		conn, err := up.dial(ctx, "tcp", netip.AddrPortFrom(ip, 443).String())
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

type proxy struct {
	rules    hostRules
	selected upstream
	ordinary upstream
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		http.Error(w, "use HTTPS through this proxy", http.StatusMethodNotAllowed)
		return
	}
	host, port, err := net.SplitHostPort(r.URL.Host)
	if err != nil || port != "443" {
		http.Error(w, "expected CONNECT hostname:443", http.StatusBadRequest)
		return
	}
	host, err = domainrules.NormalizeHost(host)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	up := p.ordinary
	if p.rules[host] {
		up = p.selected
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	target, err := up.connect(ctx, host)
	cancel()
	if err != nil {
		log.Printf("%s host=%s failed: %v", up.label, host, err)
		http.Error(w, up.label+" upstream unavailable", http.StatusBadGateway)
		return
	}
	defer target.Close()

	client, buffer, err := http.NewResponseController(w).Hijack()
	if err != nil {
		log.Printf("%s host=%s hijack: %v", up.label, host, err)
		return
	}
	defer client.Close()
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
		target.(*net.TCPConn).CloseWrite()
	}()
	io.Copy(client, target)
	client.Close()
	target.Close()
	<-clientDone
}
