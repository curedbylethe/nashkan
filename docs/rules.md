# Manage domain rules

Rules are saved in `~/Library/Application Support/Nashkan/rules.json`, whatever
the current folder is. The first saved domain creates this file, and only your
user can read it. Use DNS hostnames and write internationalized names in
Punycode.

## Command line

Scripts can use these commands.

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
[`state`](service.md#check-the-service). While the proxy is running, it prints
the loaded and saved rule digests
(`rules_digest`, `saved_digest`, `in_sync`), rule counts (`rules`, `enabled`),
open tunnel counts (`tunnels_selected`, `tunnels_ordinary`), the physical
`network` in use or a `network_error`, and `last_error` when the last reload
failed. Feedback goes to standard error. Invalid commands, failed edits,
and `status` when no proxy is running return a nonzero
exit status. Without a command, `nashkan` opens the interactive list in a
terminal. You can also open it with `nashkan tui`. In a script, running without
a command prints the usage and exits with status 2.

## Terminal controls

In the list, use ↑ and ↓ to select a domain and ← and → to scroll long
hostnames. Press `a` to add a domain, `e` to enable it, or `d` to disable it.
Press Enter to save a new domain or Esc to cancel. To remove the selected
domain, press `r` and confirm with `y`. Press `f` to read changes saved by
another process and `q` to quit.

## How rule changes take effect

While the background service or `nashkan serve` is running, saved changes load
live without restarting the proxy. Each connection uses one complete rule
snapshot, and the CLI and interface compare the loaded digest against your
save. When a rule edit changes a tunnel's route, the proxy closes that tunnel
and cancels any in-progress connection setup for it.
If the rules file is missing, unreadable, or invalid, the proxy keeps the last
good snapshot and reports the error.

Nashkan reports what the proxy has loaded. Browser adoption can take longer.
With system browser routing, open a new Safari window after an edit changes
a site's route. For [cmux](browser-profiles.md#use-a-dedicated-cmux-browser-profile),
open a fresh tab. For [browsers using the inline PAC](browser-profiles.md#use-a-browser-that-accepts-a-pac-url),
restart the proxy and relaunch with the new PAC URL.

## Know what a rule covers

A rule for `example.com` covers `example.com` and every subdomain, such as
`cdn.example.com`. It does not cover `notexample.com`. If you add
`www.example.com`, Nashkan saves `example.com` and prints that name.

**Every covered subdomain can see your physical network's public IP address.** This includes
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
physical network and connects only to [public addresses](#public-destinations).

A page can also load files from unrelated domains, which need their own rules.
If an enabled site is slow or incomplete, one of those domains may not answer
over the VPN. The network panel in your browser's developer tools shows the
domains that a page uses.

Rules from versions that matched exact names also cover subdomains after you
upgrade. Check them with `nashkan list`.

## Public destinations

Any program that can connect to the loopback proxy can use it to reach
public sites. Nashkan does not check the program or user. On both routes,
it resolves the hostname once, skips unsuitable addresses and connects to
each address it accepts in turn until one works. If none qualify, the proxy
reports `DNS returned no public destination addresses`.

Some VPN and proxy apps use a “fake IP” mode that returns placeholder
addresses from `198.18.0.0/15`. In a fixed-proxy profile, Nashkan uses
the system resolver for sites without an enabled rule. If it returns
only these placeholders, every such site fails with the error above.
Turn off fake IP mode in the app or [use the PAC](browser-profiles.md#use-a-browser-that-accepts-a-pac-url)
so the browser sends only enabled sites to Nashkan.

Nashkan accepts unicast IPv4 and IPv6 destinations in the following ranges.

- For IPv4, it excludes multicast and reserved space and the ranges that
  [IANA's IPv4 registry](https://www.iana.org/assignments/iana-ipv4-special-registry/iana-ipv4-special-registry.xhtml)
  marks as not globally reachable. These include private, shared, loopback,
  link-local, benchmarking and documentation addresses.
- For native IPv6, it accepts only `2000::/3` and excludes ranges that
  [IANA's IPv6 registry](https://www.iana.org/assignments/iana-ipv6-special-registry/iana-ipv6-special-registry.xhtml)
  marks as not globally reachable.
- More specific entries marked globally reachable take precedence inside
  `192.0.0.0/24` and `2001::/23`. Nashkan refuses the deprecated relay
  block `192.88.99.0/24`, Teredo (`2001::/32`) and the former ORCHID block
  (`2001:10::/28`) because their public reachability is unclear.
- IPv4-mapped addresses, well-known NAT64 (`64:ff9b::/96`) and 6to4
  (`2002::/16`) qualify only if the embedded IPv4 address qualifies.
  This lets DNS64 return public sites on IPv6-only networks. Nashkan
  cannot identify a network's own NAT64 prefix within public IPv6 space.

## Use another rules file

Put `-rules` before the command to use a different file. Its folder must exist.

```sh
nashkan -rules rules.json list
```

Earlier versions read `rules.json` in the current directory by default.
Nashkan does not move that file, and it prints a reminder if you run
it from a folder with a separate `rules.json`. Keep using the file with
`-rules`, or copy it before you save the first domain.
`cp -n` does not replace rules you have already saved. In that case, add the
old domains with `nashkan add`. Delete the old file to stop the reminder.

```sh
mkdir -p -m 700 "$HOME/Library/Application Support/Nashkan"
cp -n rules.json "$HOME/Library/Application Support/Nashkan/rules.json"
```
