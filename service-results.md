# Background service results

**The installed service has not run on a live Mac yet.** The checks below used
stand-ins for `sudo`, `launchctl` and the macOS proxy setting. They registered
no service and changed no system setting. The [live checks](#live-checks) need
approval from the maintainer.

## Recovery without launchd

Measured 2026-12-27 on macOS 27.0.1 (26A434) with Go 1.27.5 on Apple silicon.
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

These times exclude the wait before launchd starts a part again, which is up
to 10 seconds by default. An earlier test of the publication mechanism measured
91–145 ms until macOS removed the setting after `SIGKILL`.

## Live checks

Use a test account or a spare Mac first. Record the baseline before the first
check, and compare it after every check.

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
| Run `nashkan setup` with one enabled site. | One password request, then `Applied to macOS`. The site uses the physical network. |
| Look for a local network prompt from macOS. | Routing works without an answer. |
| Run `nashkan setup` again, and again after an upgrade with the same helper version. | No password request. |
| Log out and in, and restart the Mac. | `Applied to macOS` without a command. |
| Send `SIGKILL` to the agent, then to the helper. | The setting disappears and returns. Record both times. |
| Send `SIGSTOP` to the agent. | The setting disappears within 5 seconds. |
| Sleep and wake, turn Wi-Fi off and on, and change the network. | Routing returns. Record the times. |
| Turn on another system proxy, then turn it off. | `Saved` with a reason, then `Applied to macOS`. |
| Switch to another user and back. | No Nashkan setting while the other user is active. |
| Delete the program and wait about one minute. | The setting disappears. |
| Run `uninstall` from the helper's copy. | No service, helper file or setting is left. The rules stay. |
