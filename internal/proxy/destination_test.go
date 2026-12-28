package proxy

import (
	"net/netip"
	"testing"
)

func TestPublicDestination(t *testing.T) {
	check := func(ip netip.Addr, want bool) {
		t.Helper()
		if got := publicDestination(ip); got != want {
			t.Errorf("publicDestination(%v) = %t, want %t", ip, got, want)
		}
	}
	// Check the boundaries of refused ranges and their public neighbors.
	for _, r := range [][2]string{
		{"0.0.0.0", "0.255.255.255"},
		{"10.0.0.0", "10.255.255.255"},
		{"100.64.0.0", "100.127.255.255"},
		{"127.0.0.0", "127.255.255.255"},
		{"169.254.0.0", "169.254.255.255"},
		{"172.16.0.0", "172.31.255.255"},
		{"192.0.0.0", "192.0.0.8"},
		{"192.0.0.11", "192.0.0.255"},
		{"192.0.2.0", "192.0.2.255"},
		{"192.88.99.0", "192.88.99.255"},
		{"192.168.0.0", "192.168.255.255"},
		{"198.18.0.0", "198.19.255.255"},
		{"198.51.100.0", "198.51.100.255"},
		{"203.0.113.0", "203.0.113.255"},
		{"224.0.0.0", "255.255.255.255"},
		{"::", "1fff:ffff:ffff:ffff:ffff:ffff:ffff:ffff"},
		{"2001::", "2001:1::"},
		{"2001:1::4", "2001:2:ffff:ffff:ffff:ffff:ffff:ffff"},
		{"2001:4::", "2001:4:111:ffff:ffff:ffff:ffff:ffff"},
		{"2001:4:113::", "2001:1f:ffff:ffff:ffff:ffff:ffff:ffff"},
		{"2001:40::", "2001:1ff:ffff:ffff:ffff:ffff:ffff:ffff"},
		{"2001:db8::", "2001:db8:ffff:ffff:ffff:ffff:ffff:ffff"},
		{"3fff::", "3fff:fff:ffff:ffff:ffff:ffff:ffff:ffff"},
		{"4000::", "ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff"},
	} {
		first, last := netip.MustParseAddr(r[0]), netip.MustParseAddr(r[1])
		check(first, false)
		check(last, false)
		if before := first.Prev(); before.IsValid() {
			check(before, true)
		}
		if after := last.Next(); after.IsValid() {
			check(after, true)
		}
	}
	check(netip.Addr{}, false)
	for _, s := range []string{
		"11.0.0.1", "192.31.196.1", "192.52.193.1", "192.175.48.1",
		"2600::1", "2001:1::2", "2001:20::1", "2001:30::1", "2620:4f:8000::1",
		"::ffff:11.0.0.1", "64:ff9b::b00:1", "2002:b00:1::1",
	} {
		check(netip.MustParseAddr(s), true)
	}
	for _, s := range []string{
		"192.88.99.2", "239.255.255.255", "240.0.0.0", "::1", "::10.0.0.1",
		"::ffff:10.0.0.1", "64:ff9b::a00:1", "2002:a00:1::1",
		"::ffff:100.64.0.1", "64:ff9b::6440:1", "2002:6440:1::1",
		"64:ff9b:1::", "64:ff9b:1:ffff:ffff:ffff:ffff:ffff",
		"100::", "100::ffff:ffff:ffff:ffff", "100:0:0:1::", "100::1:ffff:ffff:ffff:ffff",
		"2001:0:ffff:ffff:ffff:ffff:ffff:ffff", "2001:2::", "2001:2:0:ffff:ffff:ffff:ffff:ffff", "2001:10::",
		"5f00::", "5f00:ffff:ffff:ffff:ffff:ffff:ffff:ffff",
		"fc00::", "fdff:ffff:ffff:ffff:ffff:ffff:ffff:ffff",
		"fe80::", "febf:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "ff00::",
	} {
		check(netip.MustParseAddr(s), false)
	}
}
