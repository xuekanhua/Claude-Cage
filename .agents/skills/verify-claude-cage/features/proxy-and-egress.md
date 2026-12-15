# Proxy & egress validation

Proxy and egress validation ensures that **Egress Gateway** configuration rejects unsafe local loopback proxy URLs, keeps secrets out of status replies, surfaces unapplied route diagnostics via `doctor`, and exposes the `网络与代理` panel in the Workbench.

## Sub-features

- `proxy-empty-status` reports zero configured sources without leaking raw proxy URLs.
- `proxy-reject-loopback` refuses `socks5://127.0.0.1:<port>` as an upstream proxy override.
- `proxy-settings-ui` navigates to `网络与代理` from both the Workbench onboarding CTA and `设置`.

## How to get to it (user POV)

- Click `配置网络与代理` on the Workbench welcome stage, or open `设置 → 网络与代理`.
- Run `cage agent call proxy.status` and `cage agent doctor` in a terminal.

## Driving it with control-claude-cage

Preconditions:

- Launched with `--seed-initialized` (disclose scaffolding) and local account created and unlocked.
- `node "$CTL" doctor --run-dir "$RUN_DIR"` exits `0`.

- **Inspect empty proxy status.** Run `node "$CTL" cli --run-dir "$RUN_DIR" --out proxy-and-egress/status.json -- agent call proxy.status`. Exit code is `0`, `stdout_json.data.sources` is empty, and stdout does not contain `proxy_url`.
- **Confirm loopback proxy rejection.** Run `node "$CTL" cli --run-dir "$RUN_DIR" --allow-nonzero --input '{"patch":{"proxy_url":"socks5://127.0.0.1:1"}}' --out proxy-and-egress/reject-loopback.json -- agent call settings.patch --input -`. Exit code is `1` and `stdout_json.error.code` is `request_rejected`.
- **Open Network & Proxy settings in UI.** Run:
  - `node "$CTL" browser goto --run-dir "$RUN_DIR" --mint --wait-ms 2000`
  - `node "$CTL" browser click --run-dir "$RUN_DIR" --role button --name "配置网络与代理" --wait-ms 800`
  - `node "$CTL" browser snapshot --run-dir "$RUN_DIR" --out proxy-and-egress/ui-aria.txt`
  - `node "$CTL" browser screenshot --run-dir "$RUN_DIR" --out proxy-and-egress/ui.png`
  Confirm `[region] "设置"` opens directly on `网络与代理`.

## Gotchas

- Never import real personal proxy subscriptions or credentials during automated verification; use RFC 5737 documentation IPs (`192.0.2.x`) if testing node/source structures.
- Live exit-IP verification and fail-closed traffic blocking require a bundled Mihomo core (`make cage-core`) and a booted **Sandbox VM**, so mark live egress checks as unverified when running this fast harness alone.
