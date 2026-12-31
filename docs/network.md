# Physical network selection

The background service, `nashkan serve` and `nashkan system` use the first
connected Wi-Fi, Ethernet or USB network in macOS service order with a usable
address, a router and suitable DNS servers. Automatic discovery excludes VPNs and places demoted services after
other candidates. If the highest-ranked candidates tie, choose one with
`-interface` in a foreground command. Run `nashkan doctor` to check whether
the proxy has a physical network and DNS configuration. Use `nashkan status`
locally to see the chosen network, the reason for the choice and the available
address families.

New selected connections follow network changes without a restart. A tunnel
closes when its local address is gone. If there is no usable network, selected
sites fail and `network_error` names the missing part. They do not move to the
VPN. Other sites keep their normal route. A switch
between two physical networks is [not yet tested](network-results.md#not-tested).

## DNS and explicit settings

Nashkan asks the macOS resolver to use the chosen network's own DNS server. It
does not use a public DNS server as a substitute. Nashkan skips a network
if any of its DNS servers is unsuitable. This includes loopback, unspecified
and multicast addresses.

The following flags apply to `nashkan serve` and `nashkan system`.

| Flag | Effect |
| --- | --- |
| `-interface en7` | Use the network on this interface. |
| `-resolver 192.0.2.1` | Send selected DNS queries directly to this address. |
| `-port 8080` | Use this loopback port for the proxy. The default, `0`, selects a free port. |

Set only `-interface` or `-resolver` to keep discovery for the other value.
With both set, Nashkan does not follow network changes. PPPoE and dial-up connections need
`-interface`. Add the interface zone to a link-local IPv6 resolver address. A
build without CGO needs both flags for `serve`. The `system` command requires
CGO.

macOS local network privacy can block direct queries to a `-resolver` on the
local network. If selected domains fail with a DNS error, remove `-resolver` or
start the proxy from Terminal.app. See [the network discovery
results](network-results.md) for the evidence.
