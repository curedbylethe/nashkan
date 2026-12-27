## Tracker

- Forge: GitHub (`curedbylethe/nashkan`)

## Verification

- For egress probe code changes, build on macOS and check the CLI help using
  the commands in README.md under "Test physical-interface egress".
- For changes to routing or egress behavior, also run the README's paired
  HTTPS comparison against an approved endpoint with the target VPN's normal
  policy active. Record the outcome by destination family and explain any
  unavailable path. A path failure can be a valid measured result when the
  probe reports it correctly.

## Docs

- Prose feedback: Vale, Engentic baseline
- Update README.md when probe invocation or result interpretation changes.
- Redact public source IPs and VPN profile details in shared measurements.

## Tools

- ProjectMem: local
