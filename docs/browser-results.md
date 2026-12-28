# cmux browser split-routing results

Tested on macOS 27.0.1 with the CEF engine in cmux NEXT Nightly
2.0.0 (build 5188488021801). Streisand was connected in its normal system
tunnel mode. Wi-Fi was `en0`. The test used a dedicated fixed-proxy profile. This run predates subdomain
matching and automatic rule reload. See the [current browser profile guide](browser-profiles.md)
and [domain rules](rules.md#know-what-a-rule-covers) for current behavior.

## Browser routes and DNS

| Request | Rule state | Observation |
| --- | --- | --- |
| `karlancer.com` | Added and enabled | The proxy connected through `en0`. |
| `www.karlancer.com` | Initially absent | The redirect target took the ordinary route. |
| `karlancer.com` and `www.karlancer.com` | Enabled | Both connected through `en0`. cmux subsequently requested the site's CDN. A separate HTTPS check through the same proxy followed one redirect and returned HTTP 200. |
| `cdn.karlancer.com` | Absent | The browser requested the CDN through the ordinary route. Add it explicitly if it also needs scoped egress. Other hosts follow the same exact-name rule. |
| `api64.ipify.org` | Absent | cmux displayed the same source address as the ordinary IPv4 probe. The physical-interface probe returned a different source. |
| `karlancer.com` | Disabled and then removed | New browser CONNECTs used the ordinary route in both snapshots. |

For the scoped requests, the proxy's DNS sockets reached the resolver
advertised on Wi-Fi. Their local source address matched `en0`, as did
the scoped HTTPS sockets. This covers the DNS requests made by the proxy.
No browser-wide DNS trace was captured.

The paired probe reproduced the earlier direct IPv4 result. Ordinary
IPv6 worked for the reflector. Scoped IPv6 was still unavailable on this
network.

## Rule changes and failure behavior

Each rule transition used a new proxy snapshot and a fresh browser CONNECT.
The cmux profile uses a fixed proxy URL, so this workflow has no PAC refresh.
Stop the old proxy to close its tunnels. Start the new snapshot and update
the profile URL before opening a fresh tab. An in-place refresh of a page
can reuse cached responses or an existing browser connection.

With an unresponsive scoped resolver, the proxy logged a DNS failure and cmux
reported `ERR_TUNNEL_CONNECTION_FAILED` for the selected site. After the proxy
stopped, a fresh selected navigation reported `ERR_PROXY_CONNECTION_FAILED`.

For browsers that accept an inline PAC, the rule snapshot is part of the URL.
Start a new browser instance with the new URL to replace the old script and
connection pool. Chromium documents [PAC caching and fallback behavior](https://chromium.googlesource.com/chromium/src/net/%2B/cb9cd25315b240a99ac310c14fa9a549c3362939/docs/proxy.md).
The optional inline PAC's generated rules were checked locally. The live
browser measurements used cmux's fixed profile.
