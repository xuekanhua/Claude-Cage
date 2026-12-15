# Agent CLI & diagnostics export

The `cage agent` control plane exposes structured JSON capability discovery, live HTTP route listing, health checks (`doctor`), and redacted diagnostic bundle export for automation and troubleshooting.

## Sub-features

- `agent-capabilities` returns protocol version and supported operations.
- `agent-routes` lists live HTTP routes exposed by the running controller.
- `agent-doctor` checks config, controller, and proxy health without mutating state.
- `agent-diagnostics-export` exports a non-empty redacted ZIP diagnostic archive and refuses to overwrite an existing file.

## How to get to it (user POV)

- Run `cage agent capabilities`, `cage agent routes`, `cage agent doctor`, and `cage agent diagnostics --output <path>` in a terminal.
- Click `导出诊断包` on the First-Run Setup or Settings diagnostics view in the Workbench.

## Driving it with control-claude-cage

Preconditions:

- Launched with `node "$CTL" launch` (`--no-browser` is sufficient for CLI-only runs).
- `node "$CTL" doctor --run-dir "$RUN_DIR"` exits `0`.

- **Verify capabilities.** Run `node "$CTL" cli --run-dir "$RUN_DIR" --out agent-cli-and-diagnostics/capabilities.json -- agent capabilities`. Confirm `stdout_json.protocol` is `1` and `stdout_json.data.operations` includes `settings.patch`.
- **Verify live routes.** Run `node "$CTL" cli --run-dir "$RUN_DIR" --out agent-cli-and-diagnostics/routes.json -- agent routes`. Confirm exit code `0` and routes include `/api/settings` and `/api/status`.
- **Verify doctor.** Run `node "$CTL" cli --run-dir "$RUN_DIR" --out agent-cli-and-diagnostics/doctor.json -- agent doctor`. Confirm exit code `0` and `stdout_json.config_path` matches the disposable profile.
- **Export redacted diagnostics bundle and check overwrite protection.** Run:
  - `node "$CTL" cli --run-dir "$RUN_DIR" --out agent-cli-and-diagnostics/export.json -- agent diagnostics --output "$EVIDENCE_DIR/agent-cli-and-diagnostics/diagnostics.zip"`
  - `node "$CTL" cli --run-dir "$RUN_DIR" --allow-nonzero --out agent-cli-and-diagnostics/export-exists.json -- agent diagnostics --output "$EVIDENCE_DIR/agent-cli-and-diagnostics/diagnostics.zip"`
  Confirm the first call exits `0` and creates a non-empty ZIP archive under `$EVIDENCE_DIR`, and the second call exits `2` with `error.code: "invalid_input"` instead of overwriting it.

## Gotchas

- Always pass `--config` (handled automatically by `control-claude-cage.mjs cli` for `agent` subcommands) or pin `CLAUDE_CAGE_CONFIG`; omitting it queries `~/.claude-cage/config.json`.
- `cage agent diagnostics` refuses to overwrite an existing output path; always point `--output` at a fresh path inside `$EVIDENCE_DIR`.
