package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"sort"
	"strings"
)

type hostRules map[string]bool

func readRules(path string) (hostRules, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw map[string]*bool
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("read rules: %w", err)
	}
	if raw == nil {
		return nil, fmt.Errorf("rules must be a JSON object")
	}
	rules := make(hostRules, len(raw))
	for key, enabled := range raw {
		host, err := normalizeHost(key)
		if err != nil {
			return nil, fmt.Errorf("invalid rule %q: %w", key, err)
		}
		if enabled == nil {
			return nil, fmt.Errorf("rule %q needs true or false", key)
		}
		if _, exists := rules[host]; exists {
			return nil, fmt.Errorf("duplicate hostname %q", host)
		}
		rules[host] = *enabled
	}
	return rules, nil
}

func normalizeHost(value string) (string, error) {
	host := strings.ToLower(strings.TrimSuffix(value, "."))
	_, ipErr := netip.ParseAddr(host)
	if len(host) > 253 || !strings.Contains(host, ".") || ipErr == nil {
		return "", fmt.Errorf("expected a DNS hostname")
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", fmt.Errorf("invalid DNS label")
		}
		for _, character := range label {
			if !(character >= 'a' && character <= 'z' || character >= '0' && character <= '9' || character == '-') {
				return "", fmt.Errorf("use ASCII DNS labels (Punycode for internationalized names)")
			}
		}
	}
	return host, nil
}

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
