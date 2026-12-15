# Account Gate & session unlock

Account Gate protects a fresh Claude Cage profile until a local administrator account is created and unlocked, issuing a one-time recovery key and gating both WebUI access and `cage agent` settings/control operations.

## Sub-features

- `account-gate-blocked` rejects settings reads before an account exists with an actionable `account_missing` error.
- `account-create-ui` registers a local username and password in the browser and reveals the recovery key.
- `account-create-cli` registers the same local account via `cage agent call account.create` and unlocks the controller.
- `account-lock-unlock` locks the session and restores access with the registered password.

## How to get to it (user POV)

- Open the Workbench URL in a browser on a fresh profile to reach `注册 Cage 账户`.
- Run `cage agent call account.create --input -` in a terminal.
- Open `账户菜单，<username>` in the Workbench sidebar or `设置 → 账户` to lock/manage the account.

## Driving it with control-claude-cage

Preconditions:

- Launched from an empty disposable profile without `--seed-initialized`.
- `node "$CTL" doctor --run-dir "$RUN_DIR"` exits `0`.

- **Confirm uncreated account blocks settings.** Run `node "$CTL" cli --run-dir "$RUN_DIR" --allow-nonzero --out account-gate/blocked.json -- agent call settings.get`. Exit code is `3` and `stdout_json.error.code` is `account_missing` with `next_action: "account.create"`.
- **Open Account Gate in browser.** Run `node "$CTL" browser goto --run-dir "$RUN_DIR" --mint --wait-ms 2000` and capture `node "$CTL" browser snapshot --run-dir "$RUN_DIR" --out account-gate/register-aria.txt` plus `node "$CTL" browser screenshot --run-dir "$RUN_DIR" --out account-gate/register.png`. The heading reads `注册 Cage 账户` and the `创建本地账户` button is disabled.
- **Create account through browser form.** Run:
  - `node "$CTL" browser fill --run-dir "$RUN_DIR" --role textbox --name "用户名" --value "verify_user"`
  - `node "$CTL" browser fill --run-dir "$RUN_DIR" --role textbox --name "设置密码" --value "Verify-Test-Password-123!"`
  - `node "$CTL" browser fill --run-dir "$RUN_DIR" --role textbox --name "确认密码" --value "Verify-Test-Password-123!"`
  - `node "$CTL" browser click --run-dir "$RUN_DIR" --role button --name "创建本地账户" --wait-ms 1500`
  Confirm the recovery key view or post-registration screen appears, and save `account-gate/after-register-aria.txt` and `account-gate/after-register.png`.
- **Confirm unlocked state from a second view.** Run `node "$CTL" cli --run-dir "$RUN_DIR" --out account-gate/settings-unlocked.json -- agent call settings.get`. Exit code is `0` and `stdout_json.data` returns the active settings object.

## Gotchas

- `cage serve` refuses `127.0.0.1:<port>` with `403 Host refused`; always navigate via `--mint` (which targets `http://localhost:<port>`).
- Passwords must meet the account strength policy; short weak passwords keep `创建本地账户` disabled or return a validation error.
- On an empty profile without `--seed-initialized`, completing registration lands on `首次设置` (`请在本机 Cage 窗口完成初始化`) because no VM image has been initialized yet.
