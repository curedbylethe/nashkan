# Test physical-interface egress

Use the probe to compare an ordinary HTTPS request with one bound to a physical
interface while the VPN stays connected. Build from the repository root on
macOS with the Xcode Command Line Tools and the SDK's libcurl.

```sh
xcrun clang -std=c17 -Wall -Wextra -Werror egress-probe.c -lcurl -o /tmp/nashkan-egress-probe
/tmp/nashkan-egress-probe --help
```

1. Connect the VPN in its normal system-tunnel mode. Record the macOS and VPN
   client versions, routing profile, and physical interface (for example
   Wi-Fi on `en0`). Check that the VPN reports connected before and after the
   probes.
2. Choose a controlled HTTPS endpoint that returns HTTP 200 with a single
   plain-text source IP. Look up one destination address per family and use
   `-` for any family you cannot test. Set `interface` to the interface name,
   `echo_url` to the HTTPS URL, and `echo_ipv4` and `echo_ipv6` to the chosen
   destinations. Run the probe with those values.

   ```sh
   /tmp/nashkan-egress-probe "$interface" "$echo_url" "$echo_ipv4" "$echo_ipv6"
   ```

3. Save the outcome of each ordinary and interface-bound request. The two
   requests in each family use the same destination address and HTTPS URL.
   The family label describes the destination. A tunnel can present a
   different address family to the endpoint.
   The probe verifies TLS and establishes fresh TCP connections. It uses no
   application proxy or redirect. The VPN policy stays in force.
4. Compare the endpoint-observed source and local socket address against
   known ISP and VPN egress and interface addresses. A different source shows
   different egress addresses. Matching sources establish only that the
   endpoint observed the same address. Use routing or client policy evidence
   to attribute the path. Record why a family was unavailable when the
   evidence establishes the cause.

Exit status 0 means both requests succeeded in each tested family. Status 1
means a request failed, and status 2 indicates invalid arguments. The
comparison output carries the egress observations. An unsuccessful request
or a successful interface bind alone cannot establish the egress path.

See the [Streisand egress measurements](egress-results.md) for a recorded example.
