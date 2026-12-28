# Route HTTPS in an isolated browser profile

Use an isolated browser profile if you need to keep an existing system proxy
active. Nashkan routes traffic from the profile according to its
[domain rules](rules.md). Enable a redirect target on an unrelated domain
explicitly if that domain also needs the physical route.

## Start the proxy

With the VPN connected, start the proxy.

```sh
nashkan serve
```

Keep the process running. It prints a loopback `proxy=` URL and an inline
`pac=` URL from the same rule snapshot. Selected DNS and HTTPS use the
[physical network](network.md). The browser verifies the origin's TLS
certificate through the CONNECT tunnel. The proxy supports DNS hostnames
with public addresses and HTTPS on ports 443 and 8443.
On other HTTPS ports, enabled sites fail with a proxy error. Nashkan
does not retry over the VPN.

Plain HTTP sent to the fixed proxy returns an error. PAC clients send HTTP
over the ordinary route.

## Bypass the proxy for private and Tailscale names

In a fixed-proxy profile, add each private or Tailscale hostname you use
to the browser's proxy bypass list. Include both short names and full
names if you use both, for example `nas` and `nas.example.ts.net`.
The browser then resolves and connects to those names over the normal
system route. Disabling a Nashkan rule alone still sends the request to
the fixed proxy, which refuses [non-public destinations](rules.md#public-destinations)
including Tailscale's shared IPv4 range (`100.64.0.0/10`) and private IPv6
addresses.

With a PAC, leave those names outside enabled rules or add disabled
exceptions for them. The browser then connects directly.

## Use a dedicated cmux browser profile

Use cmux NEXT with the CEF engine and the `browser profile proxy` commands.
In a second terminal, set `proxy_url` to the URL printed after `proxy=` and
`https_url` to the HTTPS page you want to open.

```sh
cmux browser profile create --name 'Nashkan'
cmux browser profile proxy set --profile 'Nashkan' --url "$proxy_url"
cmux browser profile open "$https_url" --profile 'Nashkan' --engine cef
```

The fixed proxy handles HTTPS for this profile. Nashkan chooses the upstream
path for every new tunnel.
An unavailable selected path causes a tunnel error with the reason in the
proxy log. If the proxy stops, new tunnels in this profile fail until you
point it at a running proxy or clear the profile's proxy.

While `nashkan serve` runs, edits saved with the CLI, the interface, or
another process reload automatically. You do not need to restart the proxy or
update the profile URL. Open a fresh tab in the same profile to avoid cached
responses. The proxy closes open tunnels whose route changes and applies the
loaded rules to new tunnels.
Clear the dedicated profile setting with
`cmux browser profile proxy clear --profile 'Nashkan'` when finished.

## Use a browser that accepts a PAC URL

Set the isolated browser profile's proxy auto-configuration (PAC) URL to the
value printed after `pac=`. For Chromium, set `pac_url` to that value and pass
`--proxy-pac-url="$pac_url"` when starting an instance with its own
`--user-data-dir`.
The script selects one loopback proxy for enabled sites and sends
unselected requests via `DIRECT`, which uses the normal system route.
The PAC runs without a DNS lookup. The inline URL keeps the script available
even when the proxy stops.

The inline `pac=` URL is printed once at startup and does not change when rules
reload. After an edit changes a site's route, restart `nashkan serve` and
relaunch the isolated browser instance with the new printed URL. Chromium can
retain a successful PAC and reuse open sockets. Navigation and tab reload
alone do not install a new inline script. Until you relaunch, the proxy applies
its loaded rules to the requests it still receives. The installed cmux profile
command configures a fixed proxy, so use the dedicated-profile procedure above
for cmux.

## Verify with the VPN active

Open an approved domestic site and a separate approved HTTPS source-address
reflector. Compare the reflector's result with its
[ordinary probe result](egress-probe.md), using the same HTTPS URL and
destination IP address for both requests.
Match the domestic host's selected TCP socket to the physical interface, and
[check the interface of the DNS query](network-results.md#repeat-the-dns-check).
Use the site request log to identify any redirect or third-party host that
took the ordinary route. DNS logging covers lookups performed by Nashkan and does not establish
whether the browser makes independent lookups.

Open fresh test tabs after each rule edit. Check that the selected host
changes upstream route as intended. Stop the proxy and try a fresh selected
navigation. To exercise a scoped-path failure, use a test resolver that
cannot answer on the chosen interface and check the tunnel error and proxy
log. Keep VPN policy in force and keep raw addresses and profile details in
local logs.

See [the cmux verification results](browser-results.md) for the tested setup.
