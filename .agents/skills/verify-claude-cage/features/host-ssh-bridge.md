# Host SSH Bridge

Host SSH Bridge lets a user opt in to syncing explicitly approved host SSH aliases into the **Sandbox VM** through an allowlisted host relay without ever reading or copying `~/.ssh` private keys, controllable from Workbench Settings (`设置 → Host SSH Bridge`) and the `cage ssh` CLI.

## Sub-features

- `ssh-bridge-cli-status` inspects default disabled status and profile-scoped `keys_dir` via `cage ssh status --json`.
- `ssh-bridge-agent-routes` verifies `/api/ssh-bridge`, `/api/ssh-bridge/sync`, and `/api/ssh-bridge/open-keys-dir` are registered in `cage agent routes`.
- `ssh-bridge-ui-toggle` opens `设置 → Host SSH Bridge` in the browser and toggles `启用 Host SSH Bridge` while confirming CLI parity.
- `ssh-bridge-cli-disable` disables Host SSH Bridge via `cage ssh disable` and confirms `enabled: false` via `cage ssh status --json`.

## How to get to it (user POV)

- Click `设置` in the Workbench sidebar, then select `Host SSH Bridge` in `设置分组`.
- Run `cage ssh status|enable|disable|sync` (with optional `--json`) or `cage agent routes` in a terminal.

## Driving it with control-claude-cage

Preconditions:

- Launched with `--seed-initialized` (disclose verification scaffolding in proof report) and local account created and unlocked.
- `node "$CTL" doctor --run-dir "$RUN_DIR"` exits `0`.

- **Verify default CLI status & profile isolation.** Run `node "$CTL" cli --run-dir "$RUN_DIR" --out host-ssh-bridge/ssh-status-before.json -- ssh status --json`. Confirm `enabled` is `false` and `keys_dir` resolves inside `$RUN_DIR/profile/` (never `~/.claude-cage`).
- **Verify route registration.** Run `node "$CTL" cli --run-dir "$RUN_DIR" --out host-ssh-bridge/agent-routes.json -- agent routes`. Confirm `/api/ssh-bridge`, `/api/ssh-bridge/sync`, and `/api/ssh-bridge/open-keys-dir` are present.
- **Open Host SSH Bridge panel in browser.** Run:
  - `node "$CTL" browser goto --run-dir "$RUN_DIR" --mint --wait-ms 2000`
  - `node "$CTL" browser click --run-dir "$RUN_DIR" --role button --name "设置" --wait-ms 800`
  - `node "$CTL" browser click --run-dir "$RUN_DIR" --role button --name "Host SSH Bridge" --wait-ms 800`
  - `node "$CTL" browser snapshot --run-dir "$RUN_DIR" --out host-ssh-bridge/ssh-panel-before-aria.txt`
  - `node "$CTL" browser screenshot --run-dir "$RUN_DIR" --out host-ssh-bridge/ssh-panel-before.png`
  Confirm `[switch] "启用 Host SSH Bridge"` appears with `checked=false` and `Cage` identity is visible.
- **Enable via UI and verify CLI parity.** Run:
  - `node "$CTL" browser click --run-dir "$RUN_DIR" --role switch --name "启用 Host SSH Bridge" --wait-ms 1000`
  - `node "$CTL" browser snapshot --run-dir "$RUN_DIR" --out host-ssh-bridge/ssh-panel-after-aria.txt`
  - `node "$CTL" browser screenshot --run-dir "$RUN_DIR" --out host-ssh-bridge/ssh-panel-after.png`
  - `node "$CTL" cli --run-dir "$RUN_DIR" --out host-ssh-bridge/ssh-status-after-enable.json -- ssh status --json`
  Confirm the UI switch is `checked=true` and `ssh-status-after-enable.json` reports `"enabled": true`.
- **Disable via CLI and verify state.** Run:
  - `node "$CTL" cli --run-dir "$RUN_DIR" --out host-ssh-bridge/ssh-disable.json -- ssh disable --json`
  - `node "$CTL" cli --run-dir "$RUN_DIR" --out host-ssh-bridge/ssh-status-after-disable.json -- ssh status --json`
  Confirm `"enabled": false`.

## Gotchas

- Never edit `~/.ssh/config` or copy real private keys during verification; only read host alias discovery if present and keep all writes inside `$RUN_DIR/profile/`.
- Without a running **Sandbox VM**, enabling Host SSH Bridge leaves sync state as `waiting_vm` (`未同步（环境未运行，启动后自动同步）`), and `cage ssh sync` cannot push config into a guest. Live relay forwarding and guest `ssh` execution require a booted VM outside this fast harness.
