# Nashkan

Nashkan is a macOS tool for opening selected HTTPS sites over Wi-Fi or
Ethernet while your VPN stays connected. In Safari, Chrome, and Firefox,
enabled domains use the physical network and other sites follow their usual
route.

## Get started

On macOS, install Go 1.25.0 or later and the Xcode Command Line Tools. Install
Nashkan with CGO enabled.

```sh
CGO_ENABLED=1 go install github.com/curedbylethe/nashkan/cmd/nashkan@latest
```

To install from a checkout, run `CGO_ENABLED=1 go install ./cmd/nashkan` from
the repository root.

Add the directory printed by `go env GOBIN` to your `PATH`. If it prints
nothing, use `$(go env GOPATH)/bin`.

Connect your VPN. Replace `example.com` with the domain you want to route.
A rule for a domain also covers its subdomains, and those sites can see your
physical network's public IP address. [Check what a rule covers](docs/rules.md#know-what-a-rule-covers).

```sh
nashkan add example.com
nashkan list
nashkan setup
nashkan doctor
```

Run setup from your own account. It can ask for an administrator password to
install the helper that sets the macOS proxy. If you already use a system
proxy, use an [isolated browser profile](docs/browser-profiles.md). When the
doctor report says the service published the PAC, open the site in a new
browser window. [Read the doctor report](docs/service.md#diagnose-local-problems)
if a check fails.
[Verify which route the browser uses](docs/service.md#verify-the-browser-route)
by comparing the public IP address with and without a test rule enabled.

For one terminal command, try `nashkan run -- curl https://example.com`.
[Check which programs and destinations work](docs/run.md) before starting
a shell or coding agent.

Run `nashkan` in a terminal to manage your rules interactively. To remove the
background service and keep your rules, run `nashkan uninstall` before
removing the binary.

## Documentation

- [Manage domain rules and exceptions](docs/rules.md)
- [Set up, troubleshoot, or remove the background service](docs/service.md)
- [Use an isolated browser profile](docs/browser-profiles.md)
- [Check physical network selection and DNS](docs/network.md)
- [Test physical-interface egress](docs/egress-probe.md)

## License

[MIT](LICENSE)
