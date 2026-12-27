package proxy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func TestConnectRoutes(t *testing.T) {
	origin, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer origin.Close()
	go func() {
		for {
			conn, err := origin.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				io.Copy(conn, conn)
			}()
		}
	}()

	selectedIP := "192.0.2.1:443"
	ordinaryIP := "192.0.2.2:443"
	p := &proxy{
		rules: hostRules{"selected.test": true, "disabled.test": false, "fail.test": true, "unreachable.test": true},
		selected: upstream{label: "selected", resolve: func(_ context.Context, _, host string) ([]netip.Addr, error) {
			if host == "fail.test." {
				return nil, fmt.Errorf("resolver unavailable")
			}
			return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddrPort(selectedIP).Addr()}, nil
		}},
		ordinary: upstream{label: "ordinary", resolve: func(_ context.Context, _, _ string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddrPort(ordinaryIP).Addr()}, nil
		}},
	}
	for _, tc := range []struct {
		host, destination string
		status            int
	}{
		{"SELECTED.test.", selectedIP, 200},
		{"www.selected.test", ordinaryIP, 200},
		{"notselected.test", ordinaryIP, 200},
		{"disabled.test", ordinaryIP, 200},
		{"fail.test", "", 502},
		{"unreachable.test", selectedIP, 502},
		{"127.0.0.1", "", 400},
	} {
		t.Run(tc.host, func(t *testing.T) {
			dials := make(chan string, 2)
			testProxy := *p
			dial := func(ctx context.Context, _, address string) (net.Conn, error) {
				dials <- address
				if tc.host == "unreachable.test" {
					return nil, fmt.Errorf("scoped route unavailable")
				}
				return new(net.Dialer).DialContext(ctx, "tcp4", origin.Addr().String())
			}
			testProxy.selected.dial, testProxy.ordinary.dial = dial, dial
			server := httptest.NewServer(&testProxy)
			defer server.Close()
			conn, err := net.Dial("tcp", server.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			// A TLS client can send tunnel bytes in the same write as CONNECT.
			fmt.Fprintf(conn, "CONNECT %s:443 HTTP/1.1\r\nHost: %s:443\r\n\r\nhello", tc.host, tc.host)
			reader := bufio.NewReader(conn)
			reply, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
			if err != nil {
				t.Fatal(err)
			}
			if reply.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d", reply.StatusCode, tc.status)
			}
			if tc.status == 200 {
				body := make([]byte, 5)
				if _, err := io.ReadFull(reader, body); err != nil || string(body) != "hello" {
					t.Fatalf("unexpected tunnel payload %q, err=%v", body, err)
				}
			}
			if tc.destination != "" {
				select {
				case got := <-dials:
					if got != tc.destination {
						t.Fatalf("dialed %s, want %s", got, tc.destination)
					}
				default:
					t.Fatalf("no dial to %s", tc.destination)
				}
			}
			if len(dials) != 0 {
				t.Fatalf("unexpected extra upstream dial")
			}
		})
	}
}
