# Incremental Multi-Tool and Tool Adapter Evolution on Claude Cage

We evolve this fork of `Claude-Cage` incrementally—preserving existing multi-account Claude support, the plugin market, mobile link, Tailscale, `reverse-sshfs` project sharing, and `~/.claude-cage` VM compatibility—by introducing a unified **Tool Adapter** contract for three **Built-in Tools** (Claude, Codex, and Antigravity). All three share the `cage <tool>` **Host CLI Bridge** (`cage claude`, `cage codex`, `cage agy`) with strict pass-through arguments, on-demand first-class **Guest Desktop Apps** on the existing `linux-app-desktop.sh` runner, fail-closed **Egress Gateway** checks, VM-browser OAuth routing, and non-destructive MCP configuration synchronization, targeting macOS (Apple Silicon) as the primary verified platform while keeping Windows and Linux buildable.

## Considered Options

- **Pruning and refactoring `Claude-Cage` into a multi-Profile VirtioFS architecture (like `claudelocal`)**: Simplifies per-profile isolation, but breaks compatibility with existing `~/.claude-cage` VMs and removes features we still want to retain (multi-account Claude scheduling, plugin market, Tailscale, mobile link).
- **Keeping Codex and Antigravity as external `hostbridge` plugins instead of Built-in Tools**: Avoids adding a `ToolAdapter` abstraction, but fragments CLI pass-through, OAuth routing, and non-destructive MCP syncing across asymmetric code paths.
- **Requiring interactive per-directory authorization prompts for `cage codex` / `cage agy`**: Tighter first-visit consent, but creates two conflicting directory-sharing models inside the same `cage` CLI alongside `cage claude`.

## Consequences

- Existing **Sandbox VM** instances require no rebuild: `codex` and `agy` CLIs install lazily on first invocation (or via tool updates), and **Guest Desktop Apps** install on demand (Codex `.deb` with SHA verification; Antigravity `Antigravity.tar.gz` via updater manifest with strict origin-pinned GCS `crc32c` fallback on ARM64).
- `codex` and `agy` become reserved `cage` subcommands alongside `claude`; existing Claude accounts sharing those names receive a clear conflict diagnostic instead of silent misrouting.
- Claude keeps its existing multi-account scheduling and per-account desktop instances, while Codex and Antigravity start with a single default account state inside the **Sandbox VM**.
