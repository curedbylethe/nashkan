package proxy

import (
	"encoding/base64"
	"fmt"
	"sort"
	"strings"
)

type hostRules map[string]bool

func (rules hostRules) pacURL(proxyAddress string) string {
	var hosts []string
	for host, enabled := range rules {
		if enabled {
			hosts = append(hosts, host)
		}
	}
	sort.Strings(hosts)

	var script strings.Builder
	script.WriteString("function FindProxyForURL(url, host) {\n")
	script.WriteString("  host = host.toLowerCase().replace(/\\.$/, '');\n")
	if len(hosts) > 0 {
		script.WriteString("  switch (host) {\n")
		for _, host := range hosts {
			fmt.Fprintf(&script, "    case %q:\n", host)
		}
		fmt.Fprintf(&script, "      return %q;\n  }\n", "PROXY "+proxyAddress)
	}
	script.WriteString("  return 'DIRECT';\n}\n")
	return "data:application/x-ns-proxy-autoconfig;base64," +
		base64.StdEncoding.EncodeToString([]byte(script.String()))
}
