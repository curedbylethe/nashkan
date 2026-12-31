# Route HTTPS in everyday browsers

## Set up the background service

Use a CGO-enabled macOS build. Run setup from your own account. Setup asks for
an administrator password if it needs to install or replace the helper.

```sh
nashkan setup
```

Safari, Chrome and Firefox then use your physical network for enabled sites
on HTTPS ports 443 and 8443. On other HTTPS ports, enabled sites
fail to load. Nashkan does not retry over the VPN.

On port 9443, Chrome showed `ERR_TUNNEL_CONNECTION_FAILED` and Firefox
showed “Server Not Found”. Safari keeps loading a blank page and shows
no error. If the site works on 443, check the port before
troubleshooting DNS.

The service runs independently of the terminal in your login session. It
[finds the physical network](network.md) under the VPN and always uses the
[default rules file](rules.md).

Setup installs two parts.

| Part | Runs as | Task |
| --- | --- | --- |
| Agent, in `~/Library/LaunchAgents` | You | Runs the proxy and finds the network. |
| Helper, in `/Library/PrivilegedHelperTools` and `/Library/LaunchDaemons` | root | Publishes a temporary, device-wide proxy setting for your enabled sites. |

Turn off any other system proxy, proxy auto-configuration (PAC) or proxy auto-discovery. While another
one is active, Nashkan withdraws its setting, and it continues when the other
one is gone. It also pauses while another user is active on the Mac.

A site can see the VPN address while Nashkan is stopped or paused, during a
PAC failure, on Firefox's first request after enabling the site, or in a page
that was already open. After a brief outage, an open Safari page can stay
on the ordinary route even after Nashkan resumes routing. Try a new Safari
window after an outage or after enabling a site. HTTP pages use the ordinary
route.

## Diagnose local problems

Run doctor from the account that starts Nashkan.

```sh
nashkan doctor
```

For a foreground proxy started with a custom rules file, select the same
file with `nashkan -rules PATH doctor`. Add `--json` after `doctor` to
write one versioned JSON report to stdout. Usage and output errors go to
stderr. The JSON report includes each finding's section, status, name,
message, and any details or fixes.

| Exit code | Meaning |
| --- | --- |
| `0` | All applicable checks completed without a failure. The report can contain warnings, such as a changed proxy port. |
| `1` | At least one check failed. Follow its fix and rerun doctor. |
| `2` | Invalid arguments or the report could not be written. |
| `3` | A check was indeterminate and no check failed. Follow the advice on the skipped check. |

If a downstream command closes a pipe early, macOS can terminate doctor
with `SIGPIPE`. Shells commonly report exit status `141` in this case.

Doctor validates saved rules, compares them with the running proxy's
snapshot, and asks the loopback listener for an HTTP reply. It validates
up to 1 MiB of rules. If the file is larger, use `nashkan list` locally.
Disabled subdomain rules can be intentional exceptions. Review rule
precedence in [Manage domain rules and exceptions](rules.md).

The report uses the running service's last helper and publication state.
The helper can report a competing system proxy, a different active login,
or a failure to publish its proxy auto-configuration (PAC). An installed
agent file alone only confirms that the file exists. With a foreground
proxy, check the browser profile or the foreground command's output.

Doctor reads local state and contacts the loopback proxy. It omits rule
names, local paths, IP addresses, and raw system errors. Run `nashkan status`
locally for the original service and discovery messages. Use the same
`-rules PATH` before `status` if you selected a custom file. Doctor can see
that the proxy has an interface and DNS configuration. Use
[Verify the browser route](#verify-the-browser-route) to check which path
a browser takes. That test makes external requests with the VPN connected.

## Check the service

`nashkan status` prints one of these states and, if there is one, a
`state_reason`.

| State | Meaning |
| --- | --- |
| `Applied to macOS` | Nashkan has loaded your saved rules and published the proxy setting to macOS. |
| `Saved` | Your rules are saved, but macOS does not use them now. |
| `Setup needed` | A part is missing or has another version. Run `nashkan setup`. |

The `address` field shows the current loopback proxy address. The agent
saves its port in `proxy-port` beside the default rules. Reuse is best
effort. If the helper still holds the port, the agent retries for up to
250 ms before asking macOS for a free port. When routing resumes, the
helper publishes a fresh PAC URL after the PAC server answers.

`port_changed=true` means the last start could not keep the saved port.
A missing or invalid file leaves nothing to compare, so `false` does
not guarantee the same address. The agent replaces a damaged file on
the next successful save. Restart [running commands](run.md) if
the address changed. Another program on the old port can see destination
hostnames and block requests. Certificate checks protect the HTTPS content.

If the agent or the helper stops, macOS removes the proxy setting and sites
use the ordinary route. macOS can wait up to 10 seconds before it starts a
part again. The helper withdraws the setting if the agent stops answering.
This took 4 seconds in the [live service checks](service-results.md#live-results).
The service writes no log. To see proxy messages, run `nashkan uninstall`
and then start [`nashkan serve`](browser-profiles.md#start-the-proxy) in a terminal.

## Verify the browser route

Keep the VPN connected. Use an approved HTTPS endpoint that reports the
public IP address it sees. Choose a hostname that resolves to the same single
destination IP address on both routes. Add a rule for that hostname, then
disable it to record the ordinary route. Enable the rule and repeat with the
same HTTPS URL. Wait for `in_sync=true` in `nashkan status` after each edit,
and open a fresh browser window for each request.

Different source addresses show that the endpoint observed different public
IPs. To identify the physical route, compare with the
[interface-bound probe](egress-probe.md).
If you cannot confirm that both requests reached the same destination address,
or if the endpoint reports the same source address, treat the browser route as
inconclusive. Remove a rule you created for the test, or restore an existing
rule to its original state.

## Upgrade or repair

Run `nashkan setup` again after each upgrade, after you move the program, or
to repair a partial setup. Setup restarts the agent and asks for your password
only if the helper must change. If macOS blocks the agent, allow Nashkan in
**Login Items & Extensions** under **General** in **System Settings** and run
setup again.

## Remove Nashkan

Run `nashkan uninstall` before you remove the program to remove the
background service.

```sh
nashkan uninstall
```

This removes the agent, the helper and the proxy setting, and keeps your
rules and saved port. Add `-delete-rules` to delete both. If you have already
removed the program, use the helper's copy. Older helpers leave the saved
port in place even with `-delete-rules`.

```sh
/Library/PrivilegedHelperTools/com.github.curedbylethe.nashkan.helper uninstall
```

The agent stops routing about one minute after the program is gone. If you
install the program again, run `nashkan setup`.

## Who can request routing

All accounts on the Mac share one helper. It accepts requests from the last
account that ran setup, and `nashkan uninstall` from any account removes it.
**Any program that runs as this user can ask Nashkan to route a site**
to a proxy on this Mac. The helper accepts only valid hostnames and a proxy on
`127.0.0.1`, and it writes the PAC script itself. TLS still protects the
content of the connections. The helper accepts at most 5000 enabled sites and
exceptions together. With more, it routes none and `nashkan status` gives the
reason.

See [the background service results](service-results.md) for what is tested.

## Route sites without installing the service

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
stops. Use [the isolated-profile setup](browser-profiles.md) if
you need to leave the other system proxy active.
