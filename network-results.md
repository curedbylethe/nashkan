# Network discovery results

Measured 2026-12-27 on macOS 27.0.1 (26A434) with Go 1.27.5 on Apple silicon.
Two VPNs stayed connected and unchanged. One held the default route on
`utun4`, and one was an overlay network. Wi-Fi was `en0` with IPv4 only. All
commands ran from a terminal application other than Terminal.app.

## Discovery and egress

| Command | Observation |
| --- | --- |
| `nashkan serve` | Chose Wi-Fi on `en0` and its own DNS server, and reported that IPv6 was unavailable. |
| Selected request to the source-address reflector | Returned the same source as the probe bound to `en0`, and a different source from the ordinary request. |
| Ordinary request through the proxy | Returned the same source as a request without the proxy. |
| `nashkan serve -interface en0` | Gave the same result as discovery. |
| `nashkan serve -interface en3`, not connected | The selected request failed with `no connected network on interface en3`. Another site still loaded over the ordinary route. |

The overlay VPN published the Wi-Fi router as its own DNS server. An address
alone therefore cannot show which network a DNS server belongs to. Nashkan
uses the service that holds the record.

## Sleep, VPN changes and Safari

The maintainer ran these checks by hand on the same Mac, on a phone hotspot
over Wi-Fi. A loop requested the reflector through `nashkan serve` with a
0.5-second pause between requests.

| Action | Observation |
| --- | --- |
| Sleep, then wake | Requests returned `200` again without a restart. |
| VPN off, then on | Requests kept returning `200`. |
| `sudo nashkan system` without flags | A new Safari window showed the address without the VPN. |

The maintainer saw little change in the time between responses. Exact recovery
times were not recorded.

## Why direct DNS failed

macOS local network privacy blocked it. A direct query to the Wi-Fi DNS server
failed with `EPIPE` for UDP and `EHOSTUNREACH` for TCP, with or without an
interface binding. For the TCP attempts, the kernel log gave `reason: NECP`,
the macOS network policy engine. macOS then logged a blocked local network
access for the application responsible for the shell. The saved
network settings held an explicit denial for that application. HTTPS to public
addresses was not affected.

In this run Apple's `nc` was blocked too. An earlier run from another
application had reached the server with `nc`.

## Which lookup to use

| Method | Interface that carried the query | From the blocked application |
| --- | --- | --- |
| Socket to the Wi-Fi DNS server, bound to `en0` | None, the kernel dropped it | Failed |
| `DNSServiceGetAddrInfo` with the index of `en0` | `en0`, over UDP | Worked |
| `DNSServiceGetAddrInfo` with an interface that has no DNS server | None sent | Returned no address at once |
| `DNSServiceGetAddrInfo` with the index of `utun4` | `utun4`, over HTTPS | Worked |

**Use `DNSServiceGetAddrInfo` with the physical interface index, also in a
future background agent.** Apple's [TN3179](https://developer.apple.com/documentation/technotes/tn3179-understanding-local-network-privacy)
says that names outside `.local` need no local network access when a program
uses the system resolver. It also says that launchd agents do not get the
exemption that daemons and Terminal tools have. A `-resolver` on the local
network stays subject to the permission.

### Repeat the DNS check

Start this command, load a selected site, and look for `via en0`. The number
after the slash is the interface index.

```sh
log stream --info --predicate 'process == "mDNSResponder" AND eventMessage CONTAINS "Sent "'
```

## Not tested

- A live switch between two physical networks, such as Wi-Fi to Ethernet or a
  USB hotspot. Unit tests cover the choice and the switch.
- Exact recovery times after any network change.
- Two connected physical networks, IPv6 on the physical network, and an Intel
  Mac. The Intel build compiles.
- Any launchd job. An approved test must confirm the lookup from an agent. See
  [the live checks for the background service](service-results.md#live-checks).
- Whether macOS shows a permission prompt for an agent, and whether an ad hoc
  signed program keeps the permission after an update. The parts of TN3179
  that were read do not answer the second question. The recommended lookup
  does not use this permission.

### Measure a network change

Enable an approved HTTPS reflector and start `nashkan serve`. Set `proxy_url`
to its `proxy=` value and `echo_url` to the reflector. Then run this loop and
change the network.

```sh
while sleep 0.5; do
  printf '%s ' "$(date +%T)"
  curl -s -m 3 -o /dev/null -w '%{http_code}\n' -x "$proxy_url" "$echo_url"
done
```

The recovery time runs from the moment the new network connects to the first
`200`. The proxy log shows each `selected network` change. Record the
result for each kind of change.
