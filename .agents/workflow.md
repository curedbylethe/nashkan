## Tracker

- Forge: GitHub (`curedbylethe/nashkan`)

## Verification

- For Go code changes, run `go test -race -count=1 ./...`, `go vet ./...`,
  and `go build ./...` on macOS. Set `HOME` to a temporary folder when a manual
  check saves rules without `-rules`.
- For egress probe code changes, build on macOS and check the CLI help using
  the commands in [the egress probe guide](../docs/egress-probe.md).
- For changes to routing or egress behavior, also run the [paired HTTPS comparison](../docs/egress-probe.md)
  against an approved endpoint with the target VPN's normal
  policy active. Record the outcome by destination family and explain any
  unavailable path. A path failure can be a valid measured result when the
  probe reports it correctly.

## Docs

- Prose feedback: Vale, Engentic baseline
- Update the relevant guide in `docs/` when invocation, flags, or result
  interpretation change. Update [the quick start](../README.md) when
  installation or first use changes.
- Redact public source IPs and VPN profile details in shared measurements.

## Tools

- ProjectMem: local
