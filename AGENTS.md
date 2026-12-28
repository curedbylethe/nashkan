# Repository instructions

Nashkan is a macOS project for domain-based split tunneling. It provides a
physical-interface egress probe (`egress-probe.c`) and one command,
`cmd/nashkan`, that manages domain rules and runs a loopback HTTPS browser
proxy (`internal/proxy`).

- Read [the workflow](.agents/workflow.md) for verification and documentation
  requirements. Use the [quick start](README.md) for `nashkan` and the
  [egress probe guide](docs/egress-probe.md) for the probe.
- Keep the VPN policy and system routing in effect during measurements. Use
  the same HTTPS URL and destination address for both requests in each pair.
- Use endpoint-observed source IPs and local route or interface evidence
  together when attributing egress. Report unavailable IP families and
  inconclusive results explicitly. Keep raw logs and VPN profile details
  local.
