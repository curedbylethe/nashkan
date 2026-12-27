package proxy

import (
	"encoding/base64"
	"fmt"
	"sort"
	"strings"
)

// hostRules cover each host and its subdomains. The most specific rule decides.
type hostRules map[string]bool

func (rules hostRules) selected(host string) bool {
	for more := true; more; _, host, more = strings.Cut(host, ".") {
		if enabled, exists := rules[host]; exists {
			return enabled
		}
	}
	return false
}

func (rules hostRules) pacURL(proxyAddress string) string {
	return "data:application/x-ns-proxy-autoconfig;base64," +
		base64.StdEncoding.EncodeToString([]byte(rules.pacScript(proxyAddress)))
}

// active returns the enabled hosts and the disabled hosts that they would cover.
func (rules hostRules) active() (hosts, except []string) {
	hosts = []string{}
	for host, enabled := range rules {
		_, parent, _ := strings.Cut(host, ".")
		if enabled {
			hosts = append(hosts, host)
		} else if rules.selected(parent) {
			except = append(except, host)
		}
	}
	sort.Strings(hosts)
	sort.Strings(except)
	return hosts, except
}

func (rules hostRules) pacScript(proxyAddress string) string {
	hosts, except := rules.active()
	var script strings.Builder
	script.WriteString("function FindProxyForURL(url, host) {\n")
	script.WriteString("  if (!/^https:/i.test(url)) return 'DIRECT';\n")
	script.WriteString("  host = host.toLowerCase().replace(/\\.$/, '');\n")
	if len(hosts) > 0 {
		cases := func(hosts []string, result string) {
			for _, host := range hosts {
				fmt.Fprintf(&script, "      case %q:\n", host)
			}
			fmt.Fprintf(&script, "        return %s;\n", result)
		}
		// Each round drops the first label, as selected does.
		script.WriteString("  while (host) {\n    switch (host) {\n")
		cases(hosts, fmt.Sprintf("%q", "PROXY "+proxyAddress))
		if len(except) > 0 {
			cases(except, "'DIRECT'")
		}
		script.WriteString("    }\n    host = host.split('.').slice(1).join('.');\n  }\n")
	}
	script.WriteString("  return 'DIRECT';\n}\n")
	return script.String()
}
