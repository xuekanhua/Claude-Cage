# Host SSH Bridge via SSH-Channel Sync and Allowlisted Host Relay

We add an opt-in **Host SSH Bridge** that lets terminal tools inside an existing **Sandbox VM** reach explicitly approved SSH hosts (including private/intranet servers and `git` over SSH) without rebuilding the VM, mounting host `~/.ssh`, or weakening the **Egress Gateway**. The host reads `~/.ssh/config`, lets the user opt in per `Host` alias via Workbench settings or `cage ssh`, sanitizes macOS-only directives, rewrites `IdentityFile` into a dedicated guest key path, and atomically pushes the generated SSH config plus user-placed keys from `~/.claude-cage/ssh/keys/` over the existing VM SSH control channel, routing traffic through a host-side allowlisted SSH-only TCP relay.

## Considered Options

- **Mounting host `~/.ssh` or `~/.claude-cage/ssh/keys/` via VirtioFS or an extra `reverse-sshfs` process**: Avoids pushing files over the control channel, but VirtioFS is not configured on existing `Claude-Cage` VMs (requiring VM rebuilds), mounting host `~/.ssh` exposes all host private keys to in-VM agents, and an extra `reverse-sshfs` mount adds another persistent daemon and FUSE failure mode.
- **Opening LAN/private IP:Port allowlists directly in the Egress Gateway**: Allows direct guest dialing without `ProxyCommand`, but breaks private intranet DNS (guest DNS stays DoH-only through the proxy) and widens the VM's raw network boundary.

## Consequences

- Host private keys are never copied automatically; missing referenced keys surface as non-blocking warnings in both Workbench settings and `cage ssh` output, pointing users to `~/.claude-cage/ssh/keys/`.
- Synced files are written inside guest `$HOME/.ssh/` (`0700`/`0600`) owned exclusively by the work user and inaccessible to the browser user; `known_hosts` stays guest-local.
- Incompatible host-local `ProxyCommand` directives are replaced with the bridge `ProxyCommand` with a visible warning, while `ProxyJump` chains are preserved with every hop added to the host relay's `(HostName, Port)` allowlist.
- The host relay validates an `SSH-` protocol banner on upstream connections, rejects unlisted targets and loopback (`localhost`/`127.0.0.1`), and leaves all non-SSH traffic and Tailscale routing untouched.
