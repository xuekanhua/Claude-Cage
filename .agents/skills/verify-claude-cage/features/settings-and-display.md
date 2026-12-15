# Workbench settings & display clarity

Workbench settings let a user configure general preferences—including the 3-tier display preset selector (`极速（1x）` / `均衡（1.5x）` / `清晰（2x）` mapped to `display_preset`: `fast` / `balanced` / `sharp`), project file caching, Claude terminal command, and keyboard mode—plus inspect environment resource and display canvas telemetry through either the Workbench UI or `cage agent` CLI, with dry-run support and persisted reload verification.

## Sub-features

- `settings-open-ui` navigates from the Workbench sidebar to `设置 → 通用` and verifies all three display preset buttons (`极速（1x）`, `均衡（1.5x）`, `清晰（2x）`).
- `settings-select-display-preset-ui` switches display presets (`fast` / `balanced` / `sharp`) in the browser and persists changes via `保存设置`.
- `settings-dry-run-cli` previews a `settings.patch` (`display_preset`) without mutating stored settings.
- `resources-display-telemetry` inspects `GET /api/environment/resources` and the `设置 → 环境与恢复` `计算资源` panel for resource limits and live display canvas telemetry.

## How to get to it (user POV)

- Click the `设置` button in the Workbench sidebar (or press `⌘,`), choose `通用` in `设置分组` to adjust `显示预设`, and choose `环境与恢复` to view `计算资源` and display telemetry.
- Run `cage agent call settings.get`, `cage agent call settings.patch --input -`, and `cage agent request GET /api/environment/resources` in a terminal.

## Driving it with control-claude-cage

Preconditions:

- Launched with `--seed-initialized` (disclose verification scaffolding in proof report).
- `node "$CTL" doctor --run-dir "$RUN_DIR"` exits `0`.
- Local account created via `node "$CTL" cli --run-dir "$RUN_DIR" --input '{"username":"verify_user","password":"Verify-Test-Password-123!","confirm_password":"Verify-Test-Password-123!"}' -- agent call account.create --input -`.

- **Capture baseline settings via CLI.** Run `node "$CTL" cli --run-dir "$RUN_DIR" --out settings-and-display/settings-before.json -- agent call settings.get`. Record the initial `display_preset` value.
- **Open Workbench and Settings panel.** Run:
  - `node "$CTL" browser goto --run-dir "$RUN_DIR" --mint --wait-ms 2000`
  - `node "$CTL" browser click --run-dir "$RUN_DIR" --role button --name "设置" --wait-ms 800`
  - `node "$CTL" browser snapshot --run-dir "$RUN_DIR" --out settings-and-display/before-aria.txt`
  - `node "$CTL" browser screenshot --run-dir "$RUN_DIR" --out settings-and-display/before.png`
  Confirm `[region] "设置"` and the `[group] "显示预设"` buttons `极速（1x）`, `均衡（1.5x）`, and `清晰（2x）` are visible.
- **Switch to `极速（1x）` and save in UI.** Run:
  - `node "$CTL" browser click --run-dir "$RUN_DIR" --role button --name "极速（1x）" --wait-ms 400`
  - `node "$CTL" browser click --run-dir "$RUN_DIR" --role button --name "保存设置" --wait-ms 1200`
  - `node "$CTL" browser snapshot --run-dir "$RUN_DIR" --out settings-and-display/after-fast-aria.txt`
  - `node "$CTL" browser screenshot --run-dir "$RUN_DIR" --out settings-and-display/after-fast.png`
  Verify persistence via `node "$CTL" cli --run-dir "$RUN_DIR" --out settings-and-display/settings-after-fast.json -- agent call settings.get` (`stdout_json.data.display_preset === "fast"`).
- **Switch to `清晰（2x）` and save in UI.** Run:
  - `node "$CTL" browser click --run-dir "$RUN_DIR" --role button --name "清晰（2x）" --wait-ms 400`
  - `node "$CTL" browser click --run-dir "$RUN_DIR" --role button --name "保存设置" --wait-ms 1200`
  Verify persistence via `node "$CTL" cli --run-dir "$RUN_DIR" --out settings-and-display/settings-after-sharp.json -- agent call settings.get` (`stdout_json.data.display_preset === "sharp"`).
- **Verify CLI dry-run does not mutate state.** Run `node "$CTL" cli --run-dir "$RUN_DIR" --input '{"patch":{"display_preset":"balanced"},"dry_run":true}' --out settings-and-display/dry-run.json -- agent call settings.patch --input -`, then re-read `settings.get` into `settings-and-display/after-dry-run.json`. Confirm `display_preset` remains `"sharp"`.
- **Inspect Resources & display telemetry.** Run:
  - `node "$CTL" cli --run-dir "$RUN_DIR" --out settings-and-display/resources.json -- agent request GET /api/environment/resources`
  - `node "$CTL" browser click --run-dir "$RUN_DIR" --role button --name "环境与恢复" --wait-ms 800`
  - `node "$CTL" browser snapshot --run-dir "$RUN_DIR" --out settings-and-display/resources-aria.txt`
  - `node "$CTL" browser screenshot --run-dir "$RUN_DIR" --out settings-and-display/resources.png`
  Confirm `计算资源` renders in the UI and `/api/environment/resources` returns valid resource limits and defaults.

## Gotchas

- `保存设置` only enables once a draft field differs from the saved settings.
- Display preset changes take effect on the next **Sandbox VM** display startup; verifying actual guest `xrandr` framebuffer pixel dimensions and live `display` canvas telemetry (`当前画布分辨率`, `画布像素总量`, `像素预算缩放`) requires a booted VM outside this fast harness.
- If a background health monitor briefly holds the operation lock, `settings.patch` or `browser.preferences.set` may return HTTP `409` (`state_conflict`); wait briefly and retry after checking `status`.
