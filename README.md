# nashkan
Domain-based split tunneling for macOS

Nashkan keeps a list of domains. It routes HTTPS traffic for them and
[all their subdomains](#know-what-a-rule-covers) through your physical network
while a VPN stays connected. Other traffic keeps its normal route.

## Install and add a domain

You need macOS and Go 1.24 or later.

```sh
go install github.com/curedbylethe/nashkan/cmd/nashkan@latest
nashkan
```

`go install` puts the program in `$(go env GOPATH)/bin` unless you set
`GOBIN`. Add that directory to your `PATH`. `nashkan` opens the list of saved
domains. Press `a`, type a domain, and press Enter.

To route saved domains in Safari, Chrome, and Firefox, run `nashkan setup`
once. It [installs a background service](#route-sites-in-everyday-browsers).
Run `nashkan uninstall` before you remove the program.

## Manage saved domains

Rules are saved in `~/Library/Application Support/Nashkan/rules.json`, whatever
the current folder is. The first saved domain creates this file, and only your
user can read it. Scripts can use these commands.

```sh
nashkan add example.com
nashkan list
nashkan status
nashkan disable example.com
nashkan enable example.com
nashkan remove example.com
nashkan --version
```

Adding a domain creates an enabled rule. Enable and disable can be repeated,
and disabled rules stay saved until removed. `list` prints one tab-separated
hostname and state per line in hostname order. `status` queries the running
proxy over a private Unix socket. For the background service it prints a
[`state`](#check-the-service). It then prints the loaded and saved rule digests
(`rules_digest`, `saved_digest`, `in_sync`), rule counts (`rules`, `enabled`),
open tunnel counts (`tunnels_selected`, `tunnels_ordinary`), the physical
`network` in use or a `network_error`, and `last_error` when the last reload
failed. Feedback goes to standard error. Invalid
commands, failed edits, and `status` when no proxy is running return a nonzero
exit status. Without a command, `nashkan` opens the interactive list in a
terminal. In a script it prints the usage and exits with status 2.

In the list, use ↑ and ↓ to select a domain and ← and → to scroll long
hostnames. Press `a` to add a domain, `e` to enable it, or `d` to disable it.
Press Enter to save a new domain or Esc to cancel. To remove the selected
domain, press `r` and confirm with `y`. Press `f` to read changes saved by
another process and `q` to quit.

While the background service or `nashkan serve` is running, saved changes load
live without restarting the proxy. Each connection uses one complete rule
snapshot, and the CLI and interface compare the loaded digest against your
save. When a rule edit changes a tunnel's route, the proxy closes that tunnel
and cancels any in-progress connection setup for it.
If the rules file is missing, unreadable, or invalid, the proxy keeps the last
good snapshot and reports the error.

Nashkan reports what the proxy has loaded. Browser adoption can take longer.
With system browser routing, open a new Safari window after an edit changes
a site's route. For [cmux](#use-a-dedicated-cmux-browser-profile), open a fresh
tab. For [browsers using the inline PAC](#use-a-browser-that-accepts-a-pac-url),
restart the proxy and relaunch with the new PAC URL.

### Know what a rule covers

A rule for `example.com` covers `example.com` and every subdomain, such as
`cdn.example.com`. It does not cover `notexample.com`. If you add
`www.example.com`, Nashkan saves `example.com` and prints that name.

**Every covered subdomain can see your real IP address.** This includes
subdomains that a page uses without showing them and subdomains that another
company runs. A rule for a shared domain covers every site below it. For
example, `github.io` covers the pages of all GitHub users, and adding
`www.gov.uk` saves `gov.uk`, which covers all sites below `gov.uk`.

The most specific rule decides. To keep a subdomain and the names below it on
the ordinary route, save it as its own rule and disable it. Removing a rule
lets the nearest parent rule decide. Removing an enabled child rule can leave
the site on the physical route, and removing a disabled child rule can put it
back on the physical route. Keep the child rule disabled to use the ordinary
route.

```sh
nashkan add api.example.com
nashkan disable api.example.com
```

To create a new exception for a name such as `www.example.com`, edit
`rules.json` directly. Add an explicit entry for the full name with the value
`false` and keep the other entries. For example, a file with only the enabled
parent and the disabled exception looks like this.

```json
{
  "example.com": true,
  "www.example.com": false
}
```

Once the entry exists, you can enable, disable, or remove it from either
interface.

Add exceptions for internal names that only work through the VPN. They fail
while an enabled rule covers them, because Nashkan looks them up on the
physical network and refuses private addresses.

A page can also load files from unrelated domains, which need their own rules.
If an enabled site is slow or incomplete, one of those domains may not answer
over the VPN. The network panel in your browser's developer tools shows the
domains that a page uses.

Rules from versions that matched exact names also cover subdomains after you
upgrade. Check them with `nashkan list`.

### Use another rules file

Put `-rules` before the command to use a different file. Its folder must exist.

```sh
nashkan -rules rules.json list
```

Earlier versions read `rules.json` in the current directory by default.
Nashkan does not move that file, and it prints a reminder in a folder that has
one. Keep using it with `-rules`, or copy it before you save the first domain.
`cp -n` does not replace rules you have already saved. In that case, add the
old domains with `nashkan add`. Delete the old file to stop the reminder.

```sh
mkdir -p -m 700 "$HOME/Library/Application Support/Nashkan"
cp -n rules.json "$HOME/Library/Application Support/Nashkan/rules.json"
```

## Route sites in everyday browsers

Run setup from your account, without `sudo`. It asks for your password once.

```sh
nashkan setup
```

Enabled sites then use your physical network in Safari, Chrome and Firefox.
Nashkan keeps working after you close the terminal, log out or restart the
Mac. It [finds the physical network](#choose-the-physical-network) under the
VPN and always uses your default rules file.

Setup needs a CGO-enabled macOS build. It installs two parts.

| Part | Runs as | Task |
| --- | --- | --- |
| Agent, in `~/Library/LaunchAgents` | You | Runs the proxy and finds the network. |
| Helper, in `/Library/PrivilegedHelperTools` and `/Library/LaunchDaemons` | root | Publishes a temporary, device-wide proxy setting for your enabled sites. |

Turn off any other system proxy, PAC or proxy auto-discovery. While another
one is active, Nashkan withdraws its setting, and it continues when the other
one is gone. It also pauses while another user is active on the Mac.

A site can see the VPN address while Nashkan is stopped or paused, during a
PAC failure, on Firefox's first request after enabling the site, or in a page
that was already open. Open a new Safari window after enabling a site. HTTP
pages use the ordinary route.

### Check the service

`nashkan status` prints one of these states and, if there is one, a
`state_reason`.

| State | Meaning |
| --- | --- |
| `Applied to macOS` | macOS uses your saved rules for new connections. |
| `Saved` | Your rules are saved, but macOS does not use them now. |
| `Setup needed` | A part is missing or has another version. Run `nashkan setup`. |

If the agent or the helper stops, macOS removes the proxy setting and sites
use the ordinary route. macOS can wait up to 10 seconds before it starts a
part again. The helper withdraws the setting within 5 seconds if the agent
stops answering. The service writes no log. To see proxy messages, run
`nashkan uninstall`, and then start [`nashkan
serve`](#split-browser-https-by-hostname) in a terminal.

### Upgrade or repair

Run `nashkan setup` again after each upgrade, after you move the program, or
to repair a partial setup. Setup restarts the agent and asks for your password
only if the helper must change.

### Remove Nashkan

Run `nashkan uninstall` before you remove the program, because Homebrew and
`go install` do not remove background services.

```sh
nashkan uninstall
```

This removes the agent, the helper and the proxy setting, and keeps your
rules. Add `-delete-rules` to delete them too. If you have already removed the
program, use the helper's copy.

```sh
/Library/PrivilegedHelperTools/com.github.curedbylethe.nashkan.helper uninstall
```

The agent stops routing about one minute after the program is gone. If you
install the program again, run `nashkan setup`.

### Who can request routing

All accounts on the Mac share one helper. It accepts requests from the last
account that ran setup, and `nashkan uninstall` from any account removes it. **Any program that runs as this user can ask Nashkan to route a site**
to a proxy on this Mac. The helper accepts only valid hostnames and a proxy on
`127.0.0.1`, and it writes the PAC script itself. TLS still protects the
content of the connections. The helper accepts at most 5000 enabled sites and
exceptions together. With more, it routes none and `nashkan status` gives the
reason.

See [the background service results](service-results.md) for what is tested.

### Route sites without installing anything

Run the foreground command from your account with `sudo` and give the binary's
full path if it is outside sudo's search path.

```sh
sudo "$(command -v nashkan)" system
```

This command uses your rules and publishes a temporary, device-wide proxy
setting. Leave it running as you use Safari, Chrome or Firefox. Change rules
from a second terminal as your regular user. Press Ctrl-C to stop and withdraw
the setting. macOS also withdraws the setting when its owner process exits.
Nashkan needs a CGO-enabled macOS build for this command. The temporary
SystemConfiguration mechanism was tested on macOS 27.0.1. The background
service and this command cannot run at the same time.

Turn off any active system proxy, PAC or proxy auto-discovery before you start.
If another setting becomes active, this command withdraws its setting and
stops. Use [the isolated-profile setup](#split-browser-https-by-hostname) if
you need to leave the other system proxy active.

## Split browser HTTPS by hostname

`nashkan serve` runs a local proxy for the saved domains. The rules file is a
JSON object with hostnames as keys and booleans as values.

```json
{
  "example.com": true,
  "api.example.com": false
}
```

Rules [cover subdomains](#know-what-a-rule-covers). Enable a redirect target on
another domain explicitly if it also needs the physical route. Other hosts,
including third-party dependencies, follow the ordinary upstream route. Use
Punycode for internationalized names.

With the VPN connected, start the proxy.

```sh
nashkan serve
```

Keep the process running. It prints a loopback `proxy=` URL and an inline
`pac=` URL from the same rule snapshot. Selected DNS and HTTPS use the
physical network. The browser verifies the origin's TLS certificate
through the CONNECT tunnel. The proxy supports DNS hostnames with public addresses and HTTPS on port 443.
For private HTTPS services in a fixed-proxy profile, add those hostnames to
the profile's bypass list so the browser uses the normal system route.
Plain HTTP sent to the fixed proxy returns an error. PAC clients send HTTP
over the ordinary route.

### Choose the physical network

The background service, `nashkan serve` and `nashkan system` use the first connected Wi-Fi, Ethernet or
USB network in the macOS service order that has a router and a DNS server.
VPNs are never candidates. Run `nashkan status` to see the network and the
reason for the choice. An address family that the network lacks is not used.

New selected connections follow network changes without a restart. A tunnel
closes when its local address is gone. If there is no usable network, selected
sites fail and `network_error` names the missing part. They do not move to the
VPN. Other sites keep their normal route. A switch
between two physical networks is [not yet tested](network-results.md#not-tested).

Nashkan asks the macOS resolver to use the chosen network's own DNS server. It
does not use a public DNS server as a substitute. If any DNS server set for a
network is a loopback address, Nashkan skips that network.

| Flag | Effect |
| --- | --- |
| `-interface en7` | Use the network on this interface. |
| `-resolver 192.0.2.1` | Send selected DNS queries directly to this address. |

Use one flag to keep discovery for the other value. With both flags, Nashkan
does not follow network changes. PPPoE and dial-up connections need
`-interface`. Add the interface zone to a link-local IPv6 resolver address. A
build without CGO needs both flags.

macOS local network privacy can block direct queries to a `-resolver` on the
local network. If selected domains fail with a DNS error, remove `-resolver` or
start the proxy from Terminal.app. See [the network discovery
results](network-results.md) for the evidence.

### Use a dedicated cmux browser profile

Use cmux NEXT with the CEF engine and the `browser profile proxy` commands.

```sh
cmux browser profile create --name 'Nashkan'
cmux browser profile proxy set --profile 'Nashkan' --url "$proxy_url"
cmux browser profile open "$https_url" --profile 'Nashkan' --engine cef
```

Set `proxy_url` to the URL printed after `proxy=`. The fixed proxy handles
HTTPS for this profile. Nashkan chooses the upstream path for every new tunnel.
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

### Use a browser that accepts a PAC URL

Set the isolated browser profile's PAC URL to the value printed after
`pac=`. For example, Chromium accepts `--proxy-pac-url="$pac_url"` when
starting a separate browser instance with its own `--user-data-dir`.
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

### Verify with the VPN active

Open an approved domestic site and a separate approved HTTPS source-address
reflector. Compare the reflector's result with its ordinary probe result.
Match the domestic host's selected TCP socket to the physical interface, and
[check the interface of the DNS query](network-results.md#repeat-the-dns-check). Use the site request log to identify any
redirect or third-party host that took the ordinary
route. DNS logging covers lookups performed by Nashkan and does not establish
whether the browser makes independent lookups.

Open fresh test tabs after each rule edit. Check that the selected host
changes upstream route as intended. Stop the proxy and try a fresh selected
navigation. To exercise a scoped-path failure, use a test resolver that
cannot answer on the chosen interface and check the tunnel error and proxy
log. Keep VPN policy in force and keep raw addresses and profile details in
local logs.

See [the cmux verification results](browser-results.md) for the tested setup.

## Test physical-interface egress

Build on macOS with the Xcode command line tools and the SDK's libcurl.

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
   `-` for any family you cannot test. Run the following with your values.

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

## License

Nashkan is available under the [MIT license](LICENSE).
