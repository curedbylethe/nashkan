package netpath

import (
	"maps"
	"strings"
	"testing"
)

func service(id, name, kind string) records {
	return records{
		"Setup:/Network/Service/" + id:                map[string]any{"UserDefinedName": name},
		"Setup:/Network/Service/" + id + "/Interface": map[string]any{"Type": kind},
		// macOS writes an empty list when the user has not set a server.
		"Setup:/Network/Service/" + id + "/DNS": map[string]any{"ServerAddresses": []any{}},
	}
}

func connected(id, name, kind, iface, address, router string, dns ...any) records {
	r := service(id, name, kind)
	family := "/IPv4"
	if strings.Contains(address, ":") {
		family = "/IPv6"
	}
	r["State:/Network/Service/"+id+family] = map[string]any{
		"InterfaceName": iface, "Router": router, "Addresses": []any{address}}
	if dns != nil {
		r["State:/Network/Service/"+id+"/DNS"] = map[string]any{"ServerAddresses": dns}
	}
	return r
}

func network(order []any, parts ...records) records {
	all := records{"Setup:/Network/Global/IPv4": map[string]any{"ServiceOrder": order}}
	for _, part := range parts {
		maps.Copy(all, part)
	}
	return all
}

func with(base records, key string, entry map[string]any) records {
	copied := maps.Clone(base)
	copied[key] = entry
	return copied
}

func TestChoose(t *testing.T) {
	order := []any{"vpn", "lan", "usb", "wifi", "mesh"}
	wifi := connected("wifi", "Wi-Fi", "Ethernet", "en7", "192.0.2.10", "192.0.2.1", "192.0.2.1")
	lan := connected("lan", "Office", "Ethernet", "en4", "198.51.100.9", "198.51.100.1", "198.51.100.53")
	hotspot := connected("usb", "iPhone", "Ethernet", "en5", "172.20.10.2", "172.20.10.1", "172.20.10.1")
	vpn := connected("vpn", "Tunnel", "VPN", "utun4", "203.0.113.2", "203.0.113.1", "203.0.113.53")
	vpn["State:/Network/Service/vpn"] = map[string]any{"PrimaryRank": "First"}
	mesh := service("mesh", "Mesh", "VPN")
	// A mesh VPN can publish the physical network's DNS server as its own.
	mesh["State:/Network/Service/mesh/DNS"] = map[string]any{"InterfaceName": "utun5", "ServerAddresses": []any{"192.0.2.1"}}
	const wifiDNS, lanDNS = "State:/Network/Service/wifi/DNS", "State:/Network/Service/lan/DNS"

	for _, test := range []struct {
		name     string
		store    records
		iface    string
		noDNS    bool
		want     string
		contains string
		err      string
	}{
		{name: "one VPN", store: network(order, wifi, vpn), want: "en7", contains: "Wi-Fi (en7), DNS 192.0.2.1, IPv4 only, IPv6 unavailable, first usable"},
		{name: "two VPNs", store: network(order, wifi, vpn, mesh), want: "en7", contains: "DNS 192.0.2.1,"},
		{name: "no VPN", store: network(order, wifi), want: "en7"},
		{name: "Ethernet before Wi-Fi", store: network(order, wifi, lan, vpn), want: "en4", contains: "DNS 198.51.100.53"},
		{name: "Wi-Fi before Ethernet", store: network([]any{"wifi", "lan"}, wifi, lan), want: "en7"},
		{name: "demoted Ethernet", store: with(network(order, wifi, lan), "State:/Network/Service/lan", map[string]any{"PrimaryRank": "Never"}), want: "en7"},
		{name: "Ethernet demoted by the user", store: with(network(order, wifi, lan), "Setup:/Network/Service/lan", map[string]any{"PrimaryRank": "Never"}), want: "en7"},
		{name: "USB hotspot", store: network(order, hotspot, vpn), want: "en5"},
		{name: "unplugged Ethernet", store: network(order, service("lan", "Office", "Ethernet"), wifi), want: "en7"},
		{name: "no router", store: network(order, wifi, connected("lan", "VM", "Ethernet", "vnic0", "10.0.0.1", "", "10.0.0.1")), want: "en7"},
		{name: "first network lacks DNS", store: with(network(order, wifi, lan), lanDNS, nil), want: "en7", contains: "skipped Office (en4) has no DNS server"},
		{name: "user DNS wins", store: with(network(order, wifi), "Setup:/Network/Service/wifi/DNS", map[string]any{"ServerAddresses": []any{"192.0.2.99"}}), want: "en7", contains: "DNS 192.0.2.99,"},
		{name: "link-local IPv6 resolver", store: network(order, connected("wifi", "Wi-Fi", "Ethernet", "en7", "2001:db8::2", "fe80::1", "fe80::1")), want: "en7", contains: "DNS fe80::1%en7, IPv6 only"},
		{name: "missing resolver", store: with(network(order, wifi, vpn, mesh), wifiDNS, nil), err: "Wi-Fi (en7) has no DNS server"},
		{name: "manual resolver", store: with(network(order, wifi), wifiDNS, nil), noDNS: true, want: "en7"},
		{name: "loopback resolver", store: with(network(order, wifi), wifiDNS, map[string]any{"ServerAddresses": []any{"192.0.2.1", "127.0.0.1"}}), err: `unsuitable DNS server "127.0.0.1"`},
		{name: "no physical network", store: network(order, vpn, mesh), err: "no connected Wi-Fi, Ethernet or USB network"},
		{name: "self-assigned address", store: network(order, connected("wifi", "Wi-Fi", "Ethernet", "en7", "169.254.3.4", "169.254.0.1")), err: "no connected Wi-Fi"},
		{name: "empty store", store: records{}, err: "no connected Wi-Fi"},
		{name: "ambiguous", store: network(nil, wifi, lan), err: "choose one with -interface"},
		{name: "interface override", store: network(order, wifi, lan), iface: "en7", want: "en7", contains: "chosen with -interface"},
		{name: "override is not connected", store: network(order, wifi), iface: "en9", err: "no connected network on interface en9"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path, err := choose(test.store, test.iface, !test.noDNS)
			if test.err != "" {
				if err == nil || !strings.Contains(err.Error(), test.err) {
					t.Fatalf("got %v, %v; want error %q", path, err, test.err)
				}
				return
			}
			if err != nil || path.Interface != test.want || !strings.Contains(path.String(), test.contains) {
				t.Fatalf("got %v, %v; want %s with %q", path, err, test.want, test.contains)
			}
		})
	}
}
