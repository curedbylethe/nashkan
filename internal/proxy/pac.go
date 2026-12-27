package proxy

import (
	"encoding/base64"
	"fmt"
	"sort"
	"strings"
)

type hostRules map[string]bool

func (rules hostRules) pacURL(proxyAddress string) string {
	return "data:application/x-ns-proxy-autoconfig;base64," +
		base64.StdEncoding.EncodeToString([]byte(rules.pacScript(proxyAddress)))
}

func (rules hostRules) enabledHosts() []string {
	hosts := []string{}
	for host, enabled := range rules {
		if enabled {
			hosts = append(hosts, host)
		}
	}
	sort.Strings(hosts)
	return hosts
}

func (rules hostRules) pacScript(proxyAddress string) string {
	hosts := rules.enabledHosts()
	var script strings.Builder
	script.WriteString("function FindProxyForURL(url, host) {\n")
	script.WriteString("  if (!/^https:/i.test(url)) return 'DIRECT';\n")
	script.WriteString("  host = host.toLowerCase().replace(/\\.$/, '');\n")
	if len(hosts) > 0 {
		script.WriteString("  switch (host) {\n")
		for _, host := range hosts {
			fmt.Fprintf(&script, "    case %q:\n", host)
		}
		fmt.Fprintf(&script, "      return %q;\n  }\n", "PROXY "+proxyAddress)
	}
	script.WriteString("  return 'DIRECT';\n}\n")
	return script.String()
}
