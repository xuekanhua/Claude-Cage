# Workbench settings & display clarity

Workbench settings let a user configure general preferences—including display clarity (`优先流畅` / `balanced_display`, evolving to 3-tier display presets), project file caching, Claude terminal command, and keyboard mode—through either the Workbench UI or `cage agent` CLI, with dry-run support and persisted reload verification.

## Sub-features

- `settings-open-ui` navigates from the Workbench sidebar to `设置 → 通用`.
- `settings-toggle-display-ui` toggles `优先流畅` in the browser and persists it via `保存设置`.
- `settings-dry-run-cli` previews a `settings.patch` without mutating stored settings.
- `settings-patch-cli` applies and verifies a persisted `settings.patch` through a tracked job.

## How to get to it (user POV)

- Click the `设置` button in the Workbench sidebar (or press `⌘,`), then choose `通用` in `设置分组`.
- Run `cage agent call settings.get` and `cage agent call settings.patch --input -` in a terminal.

## Driving it with control-claude-cage

Preconditions:

- Launched with `--seed-initialized` (disclose verification scaffolding in proof report).
- `node "$CTL" doctor --run-dir "$RUN_DIR"` exits `0`.
- Local account created via `node "$CTL" cli --run-dir "$RUN_DIR" --input '{"username":"verify_user","password":"Verify-Test-Password-123!","confirm_password":"Verify-Test-Password-123!"}' -- agent call account.create --input -`.

- **Capture baseline settings via CLI.** Run `node "$CTL" cli --run-dir "$RUN_DIR" --out settings-and-display/before-cli.json -- agent call settings.get`. Record the initial `balanced_display` value (defaults to `false`).
- **Open Workbench and Settings panel.** Run:
  - `node "$CTL" browser goto --run-dir "$RUN_DIR" --mint --wait-ms 2000`
  - `node "$CTL" browser click --run-dir "$RUN_DIR" --role button --name "设置" --wait-ms 800`
  - `node "$CTL" browser snapshot --run-dir "$RUN_DIR" --out settings-and-display/before-aria.txt`
  - `node "$CTL" browser screenshot --run-dir "$RUN_DIR" --out settings-and-display/before.png`
  Confirm `[region] "设置"` and `[switch] "优先流畅 下次启动环境时生效。"` appear with `checked=false`.
- **Toggle display clarity and save in UI.** Run:
  - `node "$CTL" browser click --run-dir "$RUN_DIR" --role switch --name "优先流畅" --wait-ms 400`
  - `node "$CTL" browser click --run-dir "$RUN_DIR" --role button --name "保存设置" --wait-ms 1200`
  - `node "$CTL" browser snapshot --run-dir "$RUN_DIR" --out settings-and-display/after-aria.txt`
  - `node "$CTL" browser screenshot --run-dir "$RUN_DIR" --out settings-and-display/after.png`
  Confirm `[switch] "优先流畅 下次启动环境时生效。"` now shows `checked=true`.
- **Verify persistence from an independent second view.** Run `node "$CTL" cli --run-dir "$RUN_DIR" --out settings-and-display/after-cli.json -- agent call settings.get`. Confirm `stdout_json.data.balanced_display` is `true`.
- **Verify CLI dry-run does not mutate state.** Run `node "$CTL" cli --run-dir "$RUN_DIR" --input '{"patch":{"balanced_display":false},"dry_run":true}' --out settings-and-display/dry-run.json -- agent call settings.patch --input -`, then re-read `settings.get` into `settings-and-display/after-dry-run.json`. Confirm `balanced_display` remains `true`.

## Gotchas

- `保存设置` only appears or enables once a draft field differs from the saved settings.
- Display clarity changes take effect on the next **Sandbox VM** display startup; verifying actual guest `xrandr` framebuffer pixel dimensions requires a booted VM outside this fast harness.
- If a background health monitor briefly holds the operation lock, `settings.patch` or `browser.preferences.set` may return HTTP `409` (`state_conflict`); wait briefly and retry after checking `status`.
