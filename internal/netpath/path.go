// Package netpath finds the physical network that lies beneath any VPN.
package netpath

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// Path is one physical network and the DNS servers that belong to it.
type Path struct {
	Service   string
	Interface string
	Index     int
	IPv4      bool
	IPv6      bool
	Resolvers []netip.Addr
	Reason    string
}

func (p Path) String() string {
	servers := make([]string, len(p.Resolvers))
	for i, resolver := range p.Resolvers {
		servers[i] = resolver.String()
	}
	families := "IPv4 and IPv6"
	if !p.IPv6 {
		families = "IPv4 only, IPv6 unavailable"
	} else if !p.IPv4 {
		families = "IPv6 only, IPv4 unavailable"
	}
	return fmt.Sprintf("%s (%s), DNS %s, %s, %s", p.Service, p.Interface, strings.Join(servers, " "), families, p.Reason)
}

// records holds SystemConfiguration dynamic store entries by key.
type records map[string]any

func (r records) text(key, field string) string {
	entry, _ := r[key].(map[string]any)
	value, _ := entry[field].(string)
	return value
}

func (r records) list(key, field string) []string {
	entry, _ := r[key].(map[string]any)
	values, _ := entry[field].([]any)
	var texts []string
	for _, value := range values {
		if text, ok := value.(string); ok {
			texts = append(texts, text)
		}
	}
	return texts
}

// choose picks the first usable physical network in macOS service order. A
// nonempty iface limits the choice to that interface, whatever its type.
func choose(store records, iface string, needResolver bool) (Path, error) {
	type candidate struct {
		id   string
		rank int
		path Path
	}
	var candidates []candidate
	order := store.list("Setup:/Network/Global/IPv4", "ServiceOrder")
	for key := range store {
		id, ok := strings.CutPrefix(key, "Setup:/Network/Service/")
		id, isInterface := strings.CutSuffix(id, "/Interface")
		// Wi-Fi, Ethernet and USB hotspots are all Ethernet here. VPNs are VPN, PPP or IPSec.
		if !ok || !isInterface || (iface == "" && store.text(key, "Type") != "Ethernet") {
			continue
		}
		path := store.path(id)
		if path.Interface == "" || (iface != "" && path.Interface != iface) {
			continue
		}
		rank := slices.Index(order, id)
		if rank < 0 {
			rank = len(order)
		}
		// macOS demotes a service with the rank Last, Never or Scoped in either record.
		for _, domain := range []string{"Setup:", "State:"} {
			if value := store.text(domain+"/Network/Service/"+id, "PrimaryRank"); value != "" && value != "First" {
				rank += len(order) + 1
				break
			}
		}
		candidates = append(candidates, candidate{id, rank, path})
	}
	slices.SortFunc(candidates, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(a.id, b.id))
	})

	var skipped []string
	usable := candidates[:0]
	for _, c := range candidates {
		if needResolver {
			var err error
			if c.path.Resolvers, err = store.resolvers(c.id, c.path.Interface); err != nil {
				skipped = append(skipped, fmt.Sprintf("%s (%s) has %v", c.path.Service, c.path.Interface, err))
				continue
			}
		}
		usable = append(usable, c)
	}
	switch {
	case len(usable) == 0 && len(skipped) > 0:
		return Path{}, errors.New("no usable physical network: " + strings.Join(skipped, "; "))
	case len(usable) == 0 && iface != "":
		return Path{}, fmt.Errorf("no connected network on interface %s", iface)
	case len(usable) == 0:
		return Path{}, errors.New("no connected Wi-Fi, Ethernet or USB network")
	case len(usable) > 1 && usable[0].rank == usable[1].rank:
		return Path{}, fmt.Errorf("macOS does not rank %s (%s) and %s (%s); choose one with -interface",
			usable[0].path.Service, usable[0].path.Interface, usable[1].path.Service, usable[1].path.Interface)
	}
	path := usable[0].path
	path.Reason = "first usable network in the macOS service order"
	if iface != "" {
		path.Reason = "chosen with -interface"
	}
	if len(skipped) > 0 {
		path.Reason += "; skipped " + strings.Join(skipped, "; ")
	}
	return path, nil
}

// path reports the interface and families for which a service has a router.
func (r records) path(id string) Path {
	path := Path{Service: r.text("Setup:/Network/Service/"+id, "UserDefinedName")}
	for _, family := range []string{"IPv4", "IPv6"} {
		key := "State:/Network/Service/" + id + "/" + family
		if r.text(key, "Router") == "" {
			continue
		}
		for _, address := range r.list(key, "Addresses") {
			ip, err := netip.ParseAddr(address)
			if err != nil || !ip.IsGlobalUnicast() || (ip.Is6() && ip.IsPrivate()) {
				continue
			}
			path.Interface = r.text(key, "InterfaceName")
			path.IPv4 = path.IPv4 || ip.Is4()
			path.IPv6 = path.IPv6 || ip.Is6()
		}
	}
	return path
}

// resolvers returns the service's own DNS servers. One unsuitable server rejects
// the service, because the system resolver could send a query to any of them.
func (r records) resolvers(id, iface string) ([]netip.Addr, error) {
	servers := r.list("Setup:/Network/Service/"+id+"/DNS", "ServerAddresses")
	if len(servers) == 0 {
		servers = r.list("State:/Network/Service/"+id+"/DNS", "ServerAddresses")
	}
	if len(servers) == 0 {
		return nil, errors.New("no DNS server")
	}
	var resolvers []netip.Addr
	for _, server := range servers {
		ip, err := netip.ParseAddr(server)
		if err == nil && ip.Is6() && ip.IsLinkLocalUnicast() && ip.Zone() == "" {
			ip = ip.WithZone(iface)
		}
		if err != nil || CheckResolver(ip, iface) != nil {
			return nil, fmt.Errorf("the unsuitable DNS server %q", server)
		}
		resolvers = append(resolvers, ip)
	}
	return resolvers, nil
}

// CheckResolver rejects an address that cannot be a DNS server on iface's network.
func CheckResolver(ip netip.Addr, iface string) error {
	if !ip.IsValid() || ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() ||
		(ip.IsLinkLocalUnicast() && ip.Zone() != iface) ||
		(ip.Zone() != "" && ip.Zone() != iface) {
		return errors.New("provide the physical network's DNS resolver as an IP address (with the interface zone for link-local IPv6)")
	}
	return nil
}
