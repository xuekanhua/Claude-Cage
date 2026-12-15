# Built-in guest desktop apps & CLI tools

Claude Cage exposes Claude, Codex Desktop, and Antigravity as peer built-in **Guest Desktop Apps** in the Workbench sidebar and status API, alongside dedicated `cage codex` and `cage agy` CLI subcommands that dispatch cleanly and fail closed when no **Sandbox VM** is running.

## Sub-features

- `builtin-tools-sidebar-ui` verifies Claude, Codex Desktop, and Antigravity appear as peer entries in the Workbench sidebar.
- `builtin-tools-status-api` confirms `GET /api/status` reports `builtin_desktop_apps` including `codex` and `antigravity`.
- `builtin-tools-cli-help` confirms `cage help` advertises `codex`, `agy`, and `ssh` subcommands.
- `builtin-tools-cli-failclosed` verifies `cage codex` and `cage agy` dispatch as reserved subcommands and exit cleanly with a clear diagnostic when the **Sandbox VM** / **Egress Gateway** is not running.

## How to get to it (user POV)

- Open the authenticated Workbench and inspect the left sidebar (`主导航`) for Claude, Codex Desktop, and Antigravity entries.
- Run `cage help`, `cage agent request GET /api/status`, `cage codex`, and `cage agy` in a terminal.

## Driving it with control-claude-cage

Preconditions:

- Launched with `--seed-initialized` (disclose verification scaffolding in proof report) and local account created and unlocked.
- `node "$CTL" doctor --run-dir "$RUN_DIR"` exits `0`.

- **Inspect Workbench sidebar.** Run:
  - `node "$CTL" browser goto --run-dir "$RUN_DIR" --mint --wait-ms 2000`
  - `node "$CTL" browser snapshot --run-dir "$RUN_DIR" --out builtin-tools/sidebar-aria.txt`
  - `node "$CTL" browser screenshot --run-dir "$RUN_DIR" --out builtin-tools/sidebar.png`
  Confirm Claude, `Codex Desktop`, and `Antigravity` appear as peer sidebar items with `Cage` identity visible.
- **Inspect `/api/status` built-in desktop apps.** Run `node "$CTL" cli --run-dir "$RUN_DIR" --out builtin-tools/status.json -- agent request GET /api/status`. Confirm `builtin_desktop_apps` includes entries for `codex` (`Codex Desktop`) and `antigravity` (`Antigravity`).
- **Verify CLI help listing.** Run `node "$CTL" cli --run-dir "$RUN_DIR" --out builtin-tools/cli-help.json -- help`. Confirm `cage codex`, `cage agy`, and `cage ssh` are documented in stdout.
- **Verify `cage codex` and `cage agy` fail-closed dispatch.** Run:
  - `node "$CTL" cli --run-dir "$RUN_DIR" --allow-nonzero --out builtin-tools/cli-codex-failclosed.json -- codex`
  - `node "$CTL" cli --run-dir "$RUN_DIR" --allow-nonzero --out builtin-tools/cli-agy-failclosed.json -- agy`
  Confirm both exit nonzero promptly with a clear environment/VM-not-running or proxy/config diagnostic rather than an unknown-command error or hang.

## Gotchas

- Launching, installing, or streaming the Codex Desktop or Antigravity desktop windows inside the guest, and executing live `cage codex` / `cage agy` sessions, require a booted **Sandbox VM** with an active **Egress Gateway**, which is outside this fast harness.
- If the browser is currently inside `设置`, click `返回工作台` (or re-run `browser goto --mint`) before capturing the main sidebar snapshot.
