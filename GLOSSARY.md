# Claude Cage

A local VM-based isolated workbench and host CLI bridge for running AI coding harnesses, isolated browser sessions, and Linux desktop applications with fail-closed proxy networking and controlled host integration.

## Language

**Sandbox VM**:
The long-lived isolated Linux virtual machine that runs AI coding tools, browser sessions, and **Guest Desktop Apps** separated from unshared host files and direct host networking.
_Avoid_: Sandbox container, Docker container, guest image

**Egress Gateway**:
The fail-closed proxy and network confinement layer ensuring all **Sandbox VM** traffic exits exclusively through the configured upstream proxy with no direct fallback.
_Avoid_: Proxy helper, system proxy, VPN

**Built-in Tool**:
A first-class AI coding tool integrated into the workbench (Claude, Codex, or Antigravity) with both **Host CLI Bridge** access and an on-demand **Guest Desktop App**.
_Avoid_: Plugin, preset, provider

**Tool Adapter**:
The per-tool contract for a **Built-in Tool** defining its **Host CLI Bridge** invocation, on-demand **Guest Desktop App** provisioning, OAuth routing, and non-destructive MCP configuration sync inside the **Sandbox VM**.
_Avoid_: Tool plugin, driver, wrapper

**Host CLI Bridge**:
The host terminal command interface that ensures the **Sandbox VM** is ready, shares the active project directory, and attaches the terminal directly to a **Built-in Tool** inside the VM.
_Avoid_: Wrapper script, remote shell, SSH wrapper

**Guest Desktop App**:
A Linux GUI application (such as Claude Desktop, Codex Desktop, or Antigravity App) running inside the **Sandbox VM** in its own isolated display session and shown inside the workbench.
_Avoid_: Native app, host client, remote app

**Host SSH Bridge**:
The opt-in controlled channel allowing terminal tools inside the **Sandbox VM** to reach explicitly allowlisted SSH hosts via the host without automatically copying host private keys or weakening the **Egress Gateway**.
_Avoid_: SSH proxy, LAN bypass, direct egress
