# Repository instructions

Nashkan is a macOS project for domain-based split tunneling. The egress probe
tests whether the configured VPN policy allows a connection scoped to a
physical interface.

- Read [the workflow](.agents/workflow.md) for verification and documentation
  requirements. Use the commands in [README.md](README.md) to build and run
  the probe.
- Keep the VPN policy and system routing in effect during measurements. Use
  the same HTTPS URL and destination address for both requests in each pair.
- Use endpoint-observed source IPs and local route or interface evidence
  together when attributing egress. Report unavailable IP families and
  inconclusive results explicitly. Keep raw logs and VPN profile details
  local.
