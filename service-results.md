# Background service results

**Setup, routing, recovery and removal pass on one Mac.** Restart, sleep,
network changes, a second user and a second proxy are [still open](#open-live-checks).

## Live results

Measured on 2026-12-28 on macOS 27.0.1 (26A434) on Apple silicon, with the VPN
connected and one enabled site. The program was built from `61c60ac`. Routes
were compared through an HTTPS source-address reflector with a client that
uses Apple's networking. No browser was used in this run.

| Check | Result |
| --- | --- |
| `nashkan setup` | `Applied to macOS`. The enabled site used the physical network in 3 of 3 requests. Another site stayed on the VPN. |
| Protected files | The helper, its launchd file and all their parent folders belong to root. Other users cannot write to them. |
| `nashkan setup` again | No password request. The helper process kept running. |
| `SIGKILL` to the agent, 3 times | Setting gone after 45–193 ms, back after 0.1 s, 0.4 s and 9.1 s. |
| `SIGSTOP` to the agent, twice | Setting gone after 4.0 s, and the site used the VPN. Back 0.7–1.0 s after `SIGCONT`. |
| `SIGKILL` to the helper, 3 times | Setting gone after 49–117 ms, back after 1.5 s, 1.9 s and 9.8 s. |
| Delete the program | Setting gone after 64 s. launchd did not start the agent again. |
| `uninstall` from the helper's copy | No service, helper file or setting was left. The rules stayed. |

The two recoveries above 9 s include the wait before launchd starts a part
again, which is up to 10 seconds by default. After the test rules were deleted,
services, files, proxy settings and VPN state matched the baseline.

Name lookup works from the LaunchAgent. macOS saved no local network permission
for Nashkan and logged no decision about one.

## Recovery without launchd

These checks used stand-ins for `sudo`, `launchctl` and the macOS proxy setting.
Measured on 2026-12-27 on the same Mac with Go 1.27.5.
The agent loop and the helper loop ran as separate processes. A stand-in
recorded when the helper published or withdrew the proxy setting.

| Event | Withdrawn after | Published again |
| --- | --- | --- |
| `SIGKILL` to the agent, 5 times | 1–3 ms | 13–22 ms after a new agent started |
| `SIGSTOP` to the agent, 3 times | 3.1–3.7 s | 1.0 s after `SIGCONT` |
| `SIGKILL` to the helper, 3 times | Not measured, because macOS removes the setting | 1.3–1.7 s after a new helper started |

While the helper was suspended, the first rule change waited 4.0 s for it and
the next three waited 1.0–1.5 s. The proxy itself switches routes before it
asks the helper.

In two runs, each process used at most 0.25% of one CPU core and 13 MB of
memory with one enabled site and no traffic, over 20 seconds.

## Open live checks

These checks need approval from the maintainer. Record the baseline before the
first check, and compare it after every check.

```sh
scutil --proxy
launchctl print system/com.github.curedbylethe.nashkan.helper
launchctl print "gui/$(id -u)/com.github.curedbylethe.nashkan"
ls -l /Library/PrivilegedHelperTools /Library/LaunchDaemons ~/Library/LaunchAgents
```

Keep the VPN connected. For routes, compare an approved HTTPS source-address
reflector in a new browser window with the ordinary route. For times, run
`nashkan status` in a loop.

| Check | Expected result |
| --- | --- |
| Enable a site and open it in Safari, Chrome and Firefox. | A new window uses the physical network. |
| Run `nashkan setup` after an upgrade with the same helper version. | No password request. |
| Log out and in, and restart the Mac. | `Applied to macOS` without a command. |
| Sleep and wake, turn Wi-Fi off and on, and change the network. | Routing returns. Record the times. |
| Turn on another system proxy, then turn it off. | `Saved` with a reason, then `Applied to macOS`. |
| Switch to another user and back. | No Nashkan setting while the other user is active. |
