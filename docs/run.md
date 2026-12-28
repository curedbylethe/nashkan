# Run one terminal command through Nashkan

With [the service](service.md) applied, put `nashkan run --` before a
command. You can also use a foreground `nashkan serve` with the same rules
file. Starting a command needs no administrator password.

```sh
nashkan run -- curl https://example.com
nashkan run -- git clone https://github.com/OWNER/REPOSITORY
nashkan run -- bun run scraper.ts
nashkan run -- zsh
```

The last example starts a shell. Type `exit` to leave it. Only the command
and its children inherit the settings. Your original shell stays unchanged.

Programs that honor the HTTPS proxy send requests to Nashkan. Enabled sites
use the physical network. Other sites follow the ordinary route, usually
through the VPN. Plain HTTP, SSH, HTTP/3 and programs that ignore proxy
variables are outside this command's scope.

## Check the destination first

Unlike a browser using the PAC, the command sends even sites without rules
to the proxy. Nashkan accepts public hostnames on ports 443 and 8443.
Requests to private addresses, IP literals, names without a dot and other
ports fail unless the program bypasses Nashkan. For example, `kubectl`
may need a bypass entry for a private cluster endpoint.

Some VPN apps in “fake IP” mode return placeholders in `198.18.0.0/15`
for every ordinary DNS lookup. Nashkan [refuses these addresses](rules.md#public-destinations),
so every proxied site without an enabled rule fails in that mode.

## Proxy and bypass settings

Nashkan sets `HTTPS_PROXY` and `https_proxy` to its current loopback URL
and sets `NODE_USE_ENV_PROXY=1`. It leaves `HTTP_PROXY` alone. If either
spelling of `HTTPS_PROXY` or `ALL_PROXY` points elsewhere, Nashkan names
the conflict. To unset just that variable for one command, use, for example,
`env -u HTTPS_PROXY nashkan run -- curl https://example.com`.

Nashkan combines `NO_PROXY` and `no_proxy`, accepts spaces or commas, and
adds `localhost`, `127.0.0.1` and `::1`. It gives both variables the same
list. It rejects a standalone `*` because some clients only honor it when
it is the entire list. Programs interpret wildcards, address ranges and
IPv6 entries differently. An enabled site that matches a bypass entry
takes the ordinary route, typically the VPN.

## Pauses and restarts

`nashkan run [-ignore-pause] [--] COMMAND [ARGUMENT...]` prints the pause
reason if another user or proxy configuration is active or no site is
enabled. Use `-ignore-pause` to start anyway in those three cases. It
cannot override setup or service failures. If an older agent omits its
address, run `nashkan setup` to update it.

Nashkan exits with 125 for incorrect usage or a failed startup check, 126
if it cannot execute the command and 127 if it cannot find it. Once
started, the command supplies its own exit status.

Your command keeps the proxy address it received at startup. The background
agent tries to reuse its port after a restart. If it succeeds, retry failed
requests. If the address changes, restart the command with `nashkan run`.
A running command cannot discover the new address. Check `address` and
`port_changed` in [service status](service.md).

While the port is free, new connections fail immediately. If another program
takes it, that program can see the destination hostname and refuse or drop
connections. Your command cannot tell whether the proxy is Nashkan. Keep
certificate checks on so the other program cannot read the HTTPS content.

## Coding agents

- Claude Code can use Nashkan for WebFetch and Bash commands.
- Codex shell commands follow the sandbox policy. With network access
  off, they cannot reach Nashkan.
- Use `nashkan run -- opencode run --standalone "…"`. A service that
  was already running keeps its own environment, so its web fetches
  may still use the VPN.

Keep sandbox protections in place. Tool permissions and allowlists still
apply. Searches on the provider's servers run outside your Mac.

An agent that uses the HTTPS proxy to reach its model provider also loses
that connection when Nashkan stops. To keep the provider on the ordinary
route, add its hostname to the bypass list before starting the agent.
For example, replace `api.example.com` with the provider's actual host.

```sh
NO_PROXY="${NO_PROXY:+$NO_PROXY,}api.example.com" nashkan run -- claude
```

This depends on the agent honoring the bypass list. A provider may use
more than one hostname.
