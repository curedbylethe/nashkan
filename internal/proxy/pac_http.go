package proxy

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

const pacTimeout = time.Second

type pacDocument struct {
	url  string
	body string
}

type pacServer struct {
	server   *http.Server
	listener net.Listener
	prefix   string
	revision uint64
	current  atomic.Pointer[pacDocument]
}

func startPAC() (*pacServer, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &pacServer{listener: ln, prefix: "/pac/" + rand.Text() + "/"}
	p.server = &http.Server{
		Handler:           http.HandlerFunc(p.serve),
		ReadTimeout:       pacTimeout,
		ReadHeaderTimeout: pacTimeout,
		WriteTimeout:      pacTimeout,
		MaxHeaderBytes:    4096,
	}
	p.server.SetKeepAlivesEnabled(false)
	go func() { _ = p.server.Serve(ln) }()
	return p, nil
}

func (p *pacServer) close() {
	_ = p.listener.Close()
	_ = p.server.Close()
}

// replace is called by the serialized rule publisher.
func (p *pacServer) replace(script string) {
	p.revision++
	p.current.Store(&pacDocument{
		url:  fmt.Sprintf("http://%s%s%d.pac", p.listener.Addr(), p.prefix, p.revision),
		body: script,
	})
}

func (p *pacServer) serve(w http.ResponseWriter, r *http.Request) {
	doc := p.current.Load()
	if doc == nil || !strings.HasPrefix(r.URL.Path, p.prefix) ||
		(r.Method != http.MethodGet && r.Method != http.MethodHead) {
		http.NotFound(w, r)
		return
	}
	// A browser may finish fetching an older URL during the update.
	w.Header().Set("Content-Type", "application/x-ns-proxy-autoconfig")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", fmt.Sprint(len(doc.body)))
	_, _ = io.WriteString(w, doc.body)
}

func (p *pacServer) check(ctx context.Context) (string, error) {
	doc := p.current.Load()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, doc.url, nil)
	if err != nil {
		return "", err
	}
	client := http.Client{Timeout: pacTimeout, Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("PAC self-check: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(len(doc.body))+1))
	if err != nil || resp.StatusCode != http.StatusOK || string(body) != doc.body {
		return "", fmt.Errorf("PAC self-check: unexpected response (HTTP %d)", resp.StatusCode)
	}
	return doc.url, nil
}
