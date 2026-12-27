# Streisand system-tunnel egress on macOS

Measured 2026-12-27 at 03:43 UTC on macOS 27.0.1 (26A434), with Streisand
1.7.1 using its usual system tunnel. macOS reported Streisand connected before
and after the probes. The tunnel used `utun4` and the physical interface was
Wi-Fi on `en0`. The user’s routing policy stayed in effect during the run.
macOS reported On Demand enabled. Streisand's named routing mode and
additional profile rules are unconfirmed. The route and socket observations
below show the policy's effective behavior for these requests.

Both requests in each pair used `https://api64.ipify.org/` at the same fixed
destination address. Public source addresses are represented by A and B. These
labels preserve equality across rows.

| Destination | Connection | Local socket interface | Endpoint-observed source |
| --- | --- | --- | --- |
| IPv4 `173.231.16.77` | Ordinary | `utun4` | IPv4 A |
| IPv4 `173.231.16.77` | Bound to `en0` | `en0` | IPv4 B |
| IPv6 `2607:f2d8:4010:51::5` | Ordinary | `utun4` | IPv4 A |
| IPv6 `2607:f2d8:4010:51::5` | Bound to `en0` | Connect failed | No request observed |

## Interpretation

- **IPv4 direct egress worked.** The ordinary route and socket source were on
  `utun4`. Under the same policy the interface-scoped IPv4 route existed on
  `en0`, the bound socket used that interface’s local address, and the
  endpoint returned a different public source. The policy allowed the
  interface scope to take effect for this destination.
- **Direct IPv6 was unavailable on this Wi-Fi network.** The ordinary IPv6
  route and local socket source were on `utun4`. The endpoint returned the
  same IPv4 source seen for ordinary IPv4, so the server-side source family
  differed from the local destination family. Wi-Fi had no IPv6 address and
  the scoped route lookup returned `not in table`. The bound connection
  failed immediately and the probe reported that the scoped HTTPS path was
  unavailable. This test cannot determine what the policy would allow on
  an IPv6-capable physical network.

The test covers the connected Streisand configuration and the selected
destinations. It measures HTTPS traffic from the probe process.
