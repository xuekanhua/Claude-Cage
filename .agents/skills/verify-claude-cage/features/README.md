# Claude Cage verification map

This directory is the maintained source for verifying the user-facing behavior of Claude Cage. Read this index before driving the app, then follow the matching feature recipe.

## Baseline preconditions

- Build `_output/bin/cage` from the current checkout (`make cage`).
- Launch an isolated controller and headless Chrome using `node .agents/skills/verify-claude-cage/scripts/control-claude-cage.mjs launch --run-id "$RUN_ID" --run-dir "$RUN_DIR" --evidence-dir "$EVIDENCE_DIR"` (add `--seed-initialized` only for post-onboarding Workbench recipes and disclose its use).
- Run `node "$CTL" doctor --run-dir "$RUN_DIR"` and require exit code `0` with `controller_process_alive`, `control_file_owned`, `binary_version_match`, `healthz_ready`, `agent_doctor_ok`, `chrome_process_alive`, and `cdp_ready` all `true`.
- Never drive an instance connected to `~/.claude-cage` or started outside the current verification run.
- Headless Chrome runs with `--lang=zh-CN`, so UI accessible names in these recipes match the default Simplified Chinese catalog.

## Driving conventions

- Start every recipe from a clean launched state unless its preconditions say otherwise.
- Prefer ARIA roles (`button`, `textbox`, `switch`, `radio`, `combobox`) and accessible names over CSS selectors or coordinates.
- Treat every command as literal; keep quoted names and flags unchanged.
- Run all browser interactions through `node "$CTL" browser ... --run-dir "$RUN_DIR"`.
- Run all CLI commands through `node "$CTL" cli --run-dir "$RUN_DIR" -- ...` so `CLAUDE_CAGE_CONFIG` is pinned to the disposable profile.
- Always run `node "$CTL" cleanup --run-dir "$RUN_DIR"` after every run (pass or fail) and confirm proof files survive under `$EVIDENCE_DIR`.

## Proof and skip reporting

- Capture both the user action and the resulting state, not only the final screen.
- UI proof includes an ARIA snapshot (`*.txt`) and a PNG screenshot (`*.png`) with `Cage` identity visible.
- CLI proof includes the command, stdout, stderr, and exit code (`--out <file>.json`).
- Mutation proof includes an independent read-only second view of the persisted state.
- Record the feature ID and entry point used alongside every artifact under `$EVIDENCE_DIR/<feature-id>/`.
- Report any path requiring a live booted Lima **Sandbox VM** (guest Chromium VNC, **Guest Desktop Apps**, live `parec` audio, live **Host SSH Bridge** connections, live **Egress Gateway** exit IP) as unverified in this fast harness rather than weakening the recipe.

## Feature entry contract

Each feature file starts with an H1 title and one summary paragraph, followed by exactly four H2 sections in order:

1. `Sub-features`
2. `How to get to it (user POV)`
3. `Driving it with control-claude-cage`
4. `Gotchas`

Keep implementation details out of the map. Name only user paths, stable handles, required state, commands, and observable proof.

## Features

- [Account Gate & session unlock](./account-gate.md) covers unauthenticated gating, local account registration in the browser and via CLI, recovery key issuance, lock/unlock, and first-run setup transition.
- [Workbench settings & display clarity](./settings-and-display.md) covers opening Settings, switching 3-tier display presets (`极速（1x）` / `均衡（1.5x）` / `清晰（2x）`), saving changes in the UI, dry-run `settings.patch` via CLI, cross-checking stored state, and inspecting Resources display telemetry.
- [Host SSH Bridge](./host-ssh-bridge.md) covers `设置 → Host SSH Bridge`, toggling enable/disable in the UI, `cage ssh status|enable|disable|sync` CLI parity, and `/api/ssh-bridge` route registration.
- [Built-in guest desktop apps & CLI tools](./builtin-tools.md) covers sidebar Built-in Guest Desktop Apps (Claude, Codex Desktop, Antigravity), `/api/status` `builtin_desktop_apps`, `cage help`, and `cage codex` / `cage agy` CLI fail-closed dispatch.
- [Proxy & egress validation](./proxy-and-egress.md) covers inspecting empty proxy state, rejecting forbidden loopback proxy addresses, observing unapplied-route diagnostics, and navigating to `网络与代理` in the Workbench.
- [Plugins & host tools](./plugins-and-host-tools.md) covers opening the Workbench `插件` view and inspecting built-in host tools and plugin state across UI and `cage agent` API routes.
- [Agent CLI & diagnostics export](./agent-cli-and-diagnostics.md) covers `cage agent` capability discovery, live route inspection, health diagnostics (`doctor`), and redacted diagnostic bundle export.
