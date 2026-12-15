---
name: verify-claude-cage
description: "Drive the real Claude Cage controller (`_output/bin/cage`), its embedded Workbench WebUI (via headless Chrome CDP), and `cage` / `cage agent` CLI commands against a disposable profile to prove user-facing behavior and capture surviving evidence. Reach for this whenever verifying Workbench UI, settings/display changes, account gating, proxy/egress controls, host tools/plugins, or CLI behavior."
---

# Verify Claude Cage

Drive the real `_output/bin/cage` binary, its localhost Workbench controller (`cage serve`), its embedded React WebUI (in an isolated headless Google Chrome via CDP), and the `cage` / `cage agent` CLI against a disposable `CLAUDE_CAGE_CONFIG`. Never target `~/.claude-cage` or the user's running `Cage.app` / **Sandbox VM**.

Read [features/README.md](./features/README.md) first, then follow the matching feature recipe under `features/`.

## Surfaces & Isolation

- **Primary surfaces driven by this skill:**
  1. **Workbench WebUI** — React SPA embedded in `_output/bin/cage` and served at `http://localhost:<ephemeral-port>/` after exchanging a one-time `POST /api/launch` ticket for an `HttpOnly` `SameSite=Strict` session cookie, driven via headless Chrome CDP.
  2. **`cage` & `cage agent` CLI** — JSON control plane (`capabilities`, `routes`, `doctor`, `init`, `service.start`, `call`, `request`, `job`, `diagnostics`) and top-level `cage` CLI commands pinned to the disposable `CLAUDE_CAGE_CONFIG`.
- **Secondary surfaces (not driven by this fast harness):**
  - Native macOS `Cage.app` shell (`desktop/*.swift`, `WKWebView` `trustedView` proof, Touch ID) — verified via `scripts/build-app.sh` and native Swift tests.
  - Live booted Lima **Sandbox VM** (guest Chromium VNC `:77`, **Guest Desktop Apps**, live `parec` audio stream, live **Host SSH Bridge** traffic, live **Egress Gateway** IP probes) — requires VM boot (`make test-vm` or real-machine acceptance against a started VM). Always report VM-only paths as unverified when only this fast harness ran.
- **Concurrency & isolation:** Multiple verification runs can execute side by side. Each run uses its own disposable `--run-dir` (`/tmp/claude-cage-verify-<run-id>`), disposable `CLAUDE_CAGE_CONFIG` (`<run-dir>/profile/config.json`), ephemeral localhost controller port, and isolated Chrome `--user-data-dir`. Proof artifacts live outside `--run-dir` under `--evidence-dir` (`/tmp/claude-cage-verify-evidence/<run-id>`) so cleanup never deletes evidence.

## Launch

1. Build the current checkout so the embedded WebUI and Go binary match `HEAD`:

```bash
make cage
```

2. Launch an isolated controller + headless Chrome from an empty disposable profile directory:

```bash
CTL=.agents/skills/verify-claude-cage/scripts/control-claude-cage.mjs
RUN_ID="run-$(date +%s)-$$"
RUN_DIR="/tmp/claude-cage-verify-${RUN_ID}"
EVIDENCE_DIR="/tmp/claude-cage-verify-evidence/${RUN_ID}"

# Pure empty profile (zero scaffolding — lands on Account Gate, then First-Run Setup):
node "$CTL" launch \
  --run-id "$RUN_ID" \
  --run-dir "$RUN_DIR" \
  --evidence-dir "$EVIDENCE_DIR"
```

Launch runs `cage agent init --config <config>`, starts `cage agent service.start --config <config>`, waits for `<profile>/control.json` and `GET http://localhost:<port>/healthz` (`{"ready":true}`), and launches an isolated headless Chrome (`--lang=zh-CN`, `--window-size=1440,900`, `--remote-debugging-port=0`). Note that `cage serve` enforces `Host: localhost:<port>` and `Origin: http://localhost:<port>` (requests to `127.0.0.1:<port>` return `403 Host refused`).

- **Post-onboarding verification scaffolding (`--seed-initialized`):** On an empty profile without a booted VM, creating an account lands on the First-Run Setup screen (`首次设置` / `继续准备 Cage`). Pass `--seed-initialized` to `launch` when driving post-onboarding Workbench screens (`设置`, `通用`, `网络与代理`, `插件`, sidebar) without downloading or booting a VM image. This writes `<profile>/initialization.json` (`{"version":1,"completed":true}`, mode `0600`), records it in `state.json.scaffolding`, and removes it during `cleanup`. Always disclose in your verification report when `--seed-initialized` was used, and note that real first-run VM initialization remains unverified by that run.

## Doctor

Run this read-only check before driving any feature and whenever behavior looks off:

```bash
node "$CTL" doctor --run-dir "$RUN_DIR"
```

It exits `0` only when every check passes:
- `controller_process_alive` — recorded `controller_pid` is running.
- `control_file_owned` — `<profile>/control.json` exists and matches both `controller_pid` and `controller_port`.
- `binary_version_match` — `_output/bin/cage version` matches the running build recorded at launch.
- `healthz_ready` — `GET http://localhost:<port>/healthz` returns `{"ready":true}`.
- `agent_doctor_ok` — `cage agent doctor --config <config>` exits `0` with `protocol: 1` for our exact `config_path`.
- `chrome_process_alive` & `cdp_ready` — recorded headless Chrome PID is alive and CDP `/json/version` responds.

Refuse to drive an instance whose `doctor` fails or whose `--run-dir` was not created by your run.

## Drive

All driving goes through `.agents/skills/verify-claude-cage/scripts/control-claude-cage.mjs`:

- **Open authenticated Workbench in headless Chrome** (mints a one-time `POST /api/launch` URL and navigates):
  ```bash
  node "$CTL" browser goto --run-dir "$RUN_DIR" --mint --wait-ms 2000
  ```
- **Inspect accessible UI state & capture proof:**
  ```bash
  node "$CTL" browser snapshot --run-dir "$RUN_DIR" --out "<feature>/before-aria.txt"
  node "$CTL" browser screenshot --run-dir "$RUN_DIR" --out "<feature>/after.png"
  ```
- **Interact via ARIA role and accessible name** (prefer `--role` + `--name` over CSS selectors; never click by coordinates):
  ```bash
  node "$CTL" browser click --run-dir "$RUN_DIR" --role button --name "设置"
  node "$CTL" browser click --run-dir "$RUN_DIR" --role switch --name "优先流畅"
  node "$CTL" browser click --run-dir "$RUN_DIR" --role button --name "保存设置"
  node "$CTL" browser fill --run-dir "$RUN_DIR" --role textbox --name "用户名" --value "verify_user"
  node "$CTL" browser wait-text --run-dir "$RUN_DIR" --text "保存设置"
  ```
- **Run `cage` / `cage agent` CLI commands pinned to the disposable profile:**
  ```bash
  node "$CTL" cli --run-dir "$RUN_DIR" --out "<feature>/settings-after.json" -- agent call settings.get
  node "$CTL" cli --run-dir "$RUN_DIR" --input '{"username":"verify_user","password":"Verify-Test-Password-123!","confirm_password":"Verify-Test-Password-123!"}' -- agent call account.create --input -
  ```

## Evidence

Write all proof artifacts under `$EVIDENCE_DIR/<feature-id>/` (outside `$RUN_DIR`):

- Exercise the real user path (browser controls, `cage` / `cage agent` CLI); never call test-only setters.
- Capture both the action and the resulting state — not just the final screen.
- UI proofs include an ARIA snapshot (`*.txt`) and a PNG screenshot (`*.png`) showing app identity (`Cage`).
- CLI proofs include command, stdout, stderr, and exit code (`--out <file>.json`).
- Mutation proofs include an independent read-only second view (e.g., `cage agent call settings.get` after a UI save, or a fresh browser reload).
- Dry-run proofs must verify via a read-only check that stored state did not change.

## Cleanup

Always run cleanup after every verification run — including failed runs — so no controller process, port, or scratch profile is left behind:

```bash
node "$CTL" cleanup --run-dir "$RUN_DIR"
```

Cleanup:
- Sends `SIGTERM` (and `SIGKILL` fallback) **only** to the `chrome_pid` and `controller_pid` recorded in `$RUN_DIR/state.json` — never kills by process name.
- Waits for `<profile>/control.json` to retire cleanly before removing `$RUN_DIR` (including any `--seed-initialized` scaffolding).
- **Never** deletes `$EVIDENCE_DIR`. Confirm `"evidence_preserved": true` in the cleanup output and verify proof files exist on disk afterward.

## Helpers

- [scripts/control-claude-cage.mjs](./scripts/control-claude-cage.mjs) (executable Node.js >= 22 script, zero external dependencies):
  - `node "$CTL" launch --run-id <id> --run-dir <dir> --evidence-dir <dir> [--seed-initialized] [--no-browser] [--bin <path>]`
  - `node "$CTL" doctor --run-dir <dir>`
  - `node "$CTL" mint-url --run-dir <dir>`
  - `node "$CTL" cli --run-dir <dir> [--out <file>] [--input <json> | --input-file <path>] [--allow-nonzero] -- <cage args...>`
  - `node "$CTL" browser <goto|wait-text|snapshot|screenshot|click|fill|eval> --run-dir <dir> [options]`
  - `node "$CTL" cleanup --run-dir <dir>`
