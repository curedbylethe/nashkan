package proxy

import (
	"context"
	"net"
	"testing"
	"time"
)

func TestPACServer(t *testing.T) {
	start := func() *pacServer {
		p, err := startPAC()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.close)
		return p
	}
	p := start()
	p.replace("first")
	first := p.current.Load().url
	p.replace("second")
	if first == p.current.Load().url {
		t.Fatal("PAC URL repeated on update")
	}

	other := start()
	other.replace("first")
	if p.prefix == other.prefix {
		t.Fatal("PAC nonce repeated across starts")
	}

	for i := 0; i < 64; i++ {
		t.Run("fetch", func(t *testing.T) {
			t.Parallel()
			if _, err := p.check(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestPACCloseInterruptsConnections(t *testing.T) {
	p, err := startPAC()
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	p.replace("script")
	conn, err := net.Dial("tcp4", p.listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("GET /"))
	p.close()
	_ = conn.SetReadDeadline(time.Now().Add(pacTimeout))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("PAC connection stayed open")
	} else if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatalf("PAC connection stalled: %v", err)
	}
	if _, err := p.check(context.Background()); err == nil {
		t.Fatal("self-check accepted a closed PAC listener")
	}
}
