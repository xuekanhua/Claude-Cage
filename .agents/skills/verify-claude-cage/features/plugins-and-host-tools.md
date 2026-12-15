# Plugins & host tools

Plugins and host tools let a user browse built-in and marketplace plugins in the Workbench `插件` view and inspect registered host tools through the controller API.

## Sub-features

- `plugins-open-ui` opens the `插件` panel from the Workbench sidebar.
- `host-tools-api` lists registered host tools through `cage agent request GET /api/host-tools`.

## How to get to it (user POV)

- Click the `插件` button in the Workbench sidebar (`主导航`).
- Run `cage agent request GET /api/host-tools` in a terminal.

## Driving it with control-claude-cage

Preconditions:

- Launched with `--seed-initialized` (disclose scaffolding) and local account created and unlocked.
- `node "$CTL" doctor --run-dir "$RUN_DIR"` exits `0`.

- **Query host tools via CLI.** Run `node "$CTL" cli --run-dir "$RUN_DIR" --out plugins-and-host-tools/host-tools.json -- agent request GET /api/host-tools`. Exit code is `0` and the JSON payload returns the plugin/tool catalog state for the disposable profile.
- **Open Plugins view in browser.** Run:
  - `node "$CTL" browser goto --run-dir "$RUN_DIR" --mint --wait-ms 2000`
  - `node "$CTL" browser click --run-dir "$RUN_DIR" --role button --name "插件" --wait-ms 1000`
  - `node "$CTL" browser snapshot --run-dir "$RUN_DIR" --out plugins-and-host-tools/ui-aria.txt`
  - `node "$CTL" browser screenshot --run-dir "$RUN_DIR" --out plugins-and-host-tools/ui.png`
  Confirm the Plugins view renders with `Cage` identity visible and no uncaught error screen.

## Gotchas

- Fetching remote plugin marketplace metadata requires outbound network access; verify local built-in plugin state without assuming GitHub marketplace availability in offline environments.
- Executing a guest-to-host MCP tool call requires a running **Sandbox VM** and explicit user approval, which is outside this VM-less fast harness.
