#!/usr/bin/env node
// Project-local verification harness for Claude Cage.
// Drives an isolated `_output/bin/cage` controller, its embedded WebUI (via
// headless Chrome CDP), and `cage` / `cage agent` CLI commands against a
// disposable profile directory without touching `~/.claude-cage`.

import { spawn, spawnSync } from "node:child_process";
import { existsSync } from "node:fs";
import { mkdir, readFile, rm, stat, writeFile } from "node:fs/promises";
import { isAbsolute, join, resolve } from "node:path";
import { setTimeout as delay } from "node:timers/promises";

const DEFAULT_BIN = resolve(process.cwd(), "_output/bin/cage");
const CHROME_CANDIDATES = [
  process.env.CAGE_VERIFY_CHROME,
  "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
  "/Applications/Chromium.app/Contents/MacOS/Chromium",
  "/usr/bin/google-chrome",
  "/usr/bin/chromium",
  "/usr/bin/chromium-browser",
].filter(Boolean);

function fail(message, details) {
  const out = { ok: false, error: message, ...(details ? { details } : {}) };
  console.error(JSON.stringify(out, null, 2));
  process.exit(1);
}

function parseFlags(argv) {
  const flags = {};
  const rest = [];
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === "--") {
      rest.push(...argv.slice(i + 1));
      break;
    }
    if (arg.startsWith("--")) {
      const key = arg.slice(2);
      const next = argv[i + 1];
      if (next !== undefined && !next.startsWith("--")) {
        flags[key] = next;
        i++;
      } else {
        flags[key] = true;
      }
    } else {
      rest.push(arg);
    }
  }
  return { flags, rest };
}

function findChrome() {
  for (const candidate of CHROME_CANDIDATES) {
    if (existsSync(candidate)) return candidate;
  }
  return null;
}

function isPidAlive(pid) {
  if (!Number.isInteger(pid) || pid <= 0) return false;
  try {
    process.kill(pid, 0);
    return true;
  } catch (err) {
    return err?.code === "EPERM";
  }
}

function runCage(binary, configPath, args, { input, timeout = 30000 } = {}) {
  const env = { ...process.env, CLAUDE_CAGE_CONFIG: configPath };
  const result = spawnSync(binary, args, {
    env,
    input,
    encoding: "utf8",
    timeout,
  });
  return {
    command: [binary, ...args],
    exit_code: result.status ?? -1,
    signal: result.signal ?? null,
    stdout: result.stdout ?? "",
    stderr: result.stderr ?? "",
    error: result.error ? String(result.error) : null,
  };
}

function cageVersion(binary, configPath) {
  const res = runCage(binary, configPath, ["version"]);
  return res.exit_code === 0 ? res.stdout.trim() : "";
}

async function readState(runDir) {
  const statePath = join(runDir, "state.json");
  try {
    return JSON.parse(await readFile(statePath, "utf8"));
  } catch (err) {
    fail(`Missing or unreadable state.json under ${runDir}`, { cause: String(err) });
  }
}

async function readControl(configPath) {
  const controlPath = join(resolve(configPath, ".."), "control.json");
  return JSON.parse(await readFile(controlPath, "utf8"));
}

async function fetchJSON(url, options = {}) {
  const res = await fetch(url, {
    ...options,
    signal: AbortSignal.timeout(options.timeoutMs ?? 5000),
  });
  const text = await res.text();
  let json = null;
  try {
    json = JSON.parse(text);
  } catch {}
  return { ok: res.ok, status: res.status, text, json };
}

async function waitForFile(filePath, timeoutMs = 15000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (existsSync(filePath)) return true;
    await delay(100);
  }
  return false;
}

async function launchChrome(chromePath, chromeDataDir, portFile) {
  await mkdir(chromeDataDir, { recursive: true, mode: 0o700 });
  const args = [
    "--headless=new",
    "--no-first-run",
    "--no-default-browser-check",
    "--disable-gpu",
    "--disable-background-networking",
    "--disable-sync",
    "--lang=zh-CN",
    "--window-size=1440,900",
    "--remote-debugging-port=0",
    `--user-data-dir=${chromeDataDir}`,
    "about:blank",
  ];
  const child = spawn(chromePath, args, {
    detached: true,
    stdio: "ignore",
  });
  child.unref();

  const ok = await waitForFile(portFile, 15000);
  if (!ok) {
    try { process.kill(child.pid, "SIGTERM"); } catch {}
    fail("Headless Chrome did not publish DevToolsActivePort within 15s", { chrome_pid: child.pid });
  }
  const lines = (await readFile(portFile, "utf8")).trim().split(/\r?\n/);
  const cdpPort = Number(lines[0]);
  if (!Number.isInteger(cdpPort) || cdpPort <= 0) {
    try { process.kill(child.pid, "SIGTERM"); } catch {}
    fail("Invalid DevToolsActivePort contents", { lines });
  }
  return { chrome_pid: child.pid, cdp_port: cdpPort };
}

async function mintLaunchURL(control) {
  const base = `http://localhost:${control.port}`;
  const res = await fetchJSON(`${base}/api/launch`, {
    method: "POST",
    headers: { "Content-Type": "application/json", Origin: base },
    body: JSON.stringify({ token: control.token }),
  });
  if (!res.ok || !res.json?.url) {
    fail("Failed to mint launch URL via POST /api/launch", { status: res.status, body: res.text });
  }
  return res.json;
}

// --- Minimal zero-dependency CDP client ---
async function connectPageCDP(cdpPort) {
  const listRes = await fetchJSON(`http://127.0.0.1:${cdpPort}/json/list`);
  if (!listRes.ok || !Array.isArray(listRes.json)) {
    fail("Could not query Chrome CDP /json/list", { status: listRes.status, body: listRes.text });
  }
  const target = listRes.json.find((t) => t.type === "page" && t.webSocketDebuggerUrl);
  if (!target) fail("No debuggable Chrome page target found", { targets: listRes.json });

  const ws = new WebSocket(target.webSocketDebuggerUrl);
  await new Promise((resolveOpen, rejectOpen) => {
    const timer = setTimeout(() => rejectOpen(new Error("CDP WebSocket open timeout")), 10000);
    ws.addEventListener("open", () => { clearTimeout(timer); resolveOpen(); }, { once: true });
    ws.addEventListener("error", (ev) => { clearTimeout(timer); rejectOpen(new Error(`CDP error: ${ev.message || "socket error"}`)); }, { once: true });
  });

  let nextId = 1;
  const pending = new Map();
  ws.addEventListener("message", (event) => {
    const msg = JSON.parse(String(event.data));
    if (msg.id && pending.has(msg.id)) {
      const { resolve: res, reject: rej, timer } = pending.get(msg.id);
      clearTimeout(timer);
      pending.delete(msg.id);
      if (msg.error) rej(new Error(msg.error.message || JSON.stringify(msg.error)));
      else res(msg.result);
    }
  });

  function send(method, params = {}, timeoutMs = 15000) {
    return new Promise((res, rej) => {
      const id = nextId++;
      const timer = setTimeout(() => {
        pending.delete(id);
        rej(new Error(`CDP timeout on ${method}`));
      }, timeoutMs);
      pending.set(id, { resolve: res, reject: rej, timer });
      ws.send(JSON.stringify({ id, method, params }));
    });
  }

  async function evaluate(expression) {
    const result = await send("Runtime.evaluate", {
      expression,
      awaitPromise: true,
      returnByValue: true,
    });
    if (result.exceptionDetails) {
      throw new Error(result.exceptionDetails.exception?.description || result.exceptionDetails.text || "JS evaluation failed");
    }
    return result.result?.value;
  }

  function close() {
    try { ws.close(); } catch {}
  }

  return { send, evaluate, close, target };
}

// --- Commands ---

async function cmdLaunch(flags) {
  const runId = flags["run-id"] || `run-${Date.now()}-${process.pid}`;
  const runDir = resolve(flags["run-dir"] || `/tmp/claude-cage-verify-${runId}`);
  const evidenceDir = resolve(flags["evidence-dir"] || `/tmp/claude-cage-verify-evidence/${runId}`);
  const binary = resolve(flags.bin || DEFAULT_BIN);
  const noBrowser = Boolean(flags["no-browser"]);
  const seedInitialized = Boolean(flags["seed-initialized"]);

  if (!existsSync(binary)) {
    fail(`Cage binary not found at ${binary}. Run 'make cage' first.`);
  }
  if (evidenceDir === runDir || evidenceDir.startsWith(runDir + "/")) {
    fail("--evidence-dir must live outside --run-dir so cleanup never deletes proof artifacts.", { runDir, evidenceDir });
  }

  const profileDir = join(runDir, "profile");
  const configPath = join(profileDir, "config.json");
  await mkdir(runDir, { recursive: true, mode: 0o700 });
  await mkdir(evidenceDir, { recursive: true, mode: 0o755 });

  const initRes = runCage(binary, configPath, ["agent", "init", "--config", configPath]);
  if (initRes.exit_code !== 0) {
    fail("cage agent init failed", initRes);
  }

  const scaffolding = [];
  if (seedInitialized) {
    const initMarkerPath = join(profileDir, "initialization.json");
    await writeFile(initMarkerPath, JSON.stringify({ version: 1, completed: true }) + "\n", { mode: 0o600 });
    scaffolding.push({
      path: initMarkerPath,
      purpose: "Marks first-run VM initialization completed so post-onboarding Workbench UI screens can be driven without downloading/booting a VM image.",
    });
  }

  const startRes = runCage(binary, configPath, ["agent", "service.start", "--config", configPath]);
  if (startRes.exit_code !== 0) {
    fail("cage agent service.start failed", startRes);
  }

  const controlPath = join(profileDir, "control.json");
  if (!(await waitForFile(controlPath, 10000))) {
    fail("Controller started but control.json did not appear", { controlPath });
  }
  const control = await readControl(configPath);
  const baseURL = `http://localhost:${control.port}`;
  const rollbackController = () => {
    if (isPidAlive(control.pid)) {
      try { process.kill(control.pid, "SIGTERM"); } catch {}
    }
  };

  // Wait for /healthz ready:true
  let healthy = false;
  for (let i = 0; i < 50; i++) {
    try {
      const h = await fetchJSON(`${baseURL}/healthz`, { timeoutMs: 2000 });
      if (h.ok && h.json?.ready === true) { healthy = true; break; }
    } catch {}
    await delay(100);
  }
  if (!healthy) {
    rollbackController();
    fail("Controller /healthz did not become ready", { baseURL, pid: control.pid });
  }

  let browserInfo = { enabled: false, chrome_pid: null, cdp_port: null, chrome_path: null };
  if (!noBrowser) {
    const chromePath = findChrome();
    if (!chromePath) {
      rollbackController();
      fail("No Chrome/Chromium binary found for CDP driving. Set CAGE_VERIFY_CHROME or pass --no-browser.");
    }
    const chromeDataDir = join(runDir, "chrome-profile");
    const portFile = join(chromeDataDir, "DevToolsActivePort");
    try {
      const launched = await launchChrome(chromePath, chromeDataDir, portFile);
      browserInfo = { enabled: true, chrome_path: chromePath, ...launched };
    } catch (err) {
      rollbackController();
      throw err;
    }
  }

  const state = {
    run_id: runId,
    created_at: new Date().toISOString(),
    binary,
    binary_version: cageVersion(binary, configPath),
    run_dir: runDir,
    evidence_dir: evidenceDir,
    profile_dir: profileDir,
    config_path: configPath,
    control_path: controlPath,
    controller_pid: control.pid,
    controller_port: control.port,
    controller_url: baseURL,
    browser: browserInfo,
    scaffolding,
  };
  await writeFile(join(runDir, "state.json"), JSON.stringify(state, null, 2), { mode: 0o600 });
  console.log(JSON.stringify({ ok: true, ...state }, null, 2));
}

async function cmdDoctor(flags) {
  const runDir = resolve(flags["run-dir"] || fail("--run-dir is required"));
  const state = await readState(runDir);
  const checks = {};

  checks.controller_process_alive = isPidAlive(state.controller_pid);

  let control = null;
  try {
    control = await readControl(state.config_path);
    checks.control_file_owned = control.pid === state.controller_pid && control.port === state.controller_port;
  } catch {
    checks.control_file_owned = false;
  }

  const currentVersion = cageVersion(state.binary, state.config_path);
  checks.binary_version_match = Boolean(currentVersion && currentVersion === state.binary_version);

  try {
    const h = await fetchJSON(`${state.controller_url}/healthz`, { timeoutMs: 3000 });
    checks.healthz_ready = Boolean(h.ok && h.json?.ready === true);
  } catch {
    checks.healthz_ready = false;
  }

  const docRes = runCage(state.binary, state.config_path, ["agent", "doctor", "--config", state.config_path]);
  let docJSON = null;
  try { docJSON = JSON.parse(docRes.stdout); } catch {}
  checks.agent_doctor_ok = Boolean(docRes.exit_code === 0 && docJSON?.protocol === 1 && docJSON?.config_path === state.config_path);

  if (state.browser?.enabled) {
    checks.chrome_process_alive = isPidAlive(state.browser.chrome_pid);
    try {
      const cdp = await fetchJSON(`http://127.0.0.1:${state.browser.cdp_port}/json/version`, { timeoutMs: 3000 });
      checks.cdp_ready = Boolean(cdp.ok && cdp.json?.webSocketDebuggerUrl);
    } catch {
      checks.cdp_ready = false;
    }
  }

  const ok = Object.values(checks).every(Boolean);
  const report = {
    ok,
    run_id: state.run_id,
    controller_url: state.controller_url,
    config_path: state.config_path,
    binary_version: currentVersion,
    checks,
  };
  console.log(JSON.stringify(report, null, 2));
  if (!ok) process.exit(1);
}

async function cmdMintURL(flags) {
  const runDir = resolve(flags["run-dir"] || fail("--run-dir is required"));
  const state = await readState(runDir);
  const control = await readControl(state.config_path);
  const minted = await mintLaunchURL(control);
  console.log(JSON.stringify({ ok: true, url: minted.url, controller: minted.controller, config_path: minted.config_path }, null, 2));
}

async function cmdCLI(flags, rest) {
  const runDir = resolve(flags["run-dir"] || fail("--run-dir is required"));
  const state = await readState(runDir);
  if (rest.length === 0) fail("Pass cage CLI arguments after '--'");

  const args = [...rest];
  // Automatically pin --config for `agent` subcommands if caller omitted it.
  if (args[0] === "agent" && !args.includes("--config")) {
    args.push("--config", state.config_path);
  }
  const input = flags["input-file"]
    ? await readFile(resolve(flags["input-file"]), "utf8")
    : typeof flags.input === "string"
      ? flags.input
      : undefined;

  const result = runCage(state.binary, state.config_path, args, { input });
  let parsedStdout = null;
  try { parsedStdout = JSON.parse(result.stdout); } catch {}
  const record = {
    ok: result.exit_code === 0,
    ...result,
    ...(parsedStdout !== null ? { stdout_json: parsedStdout } : {}),
  };
  if (flags.out) {
    const outPath = isAbsolute(flags.out) ? flags.out : join(state.evidence_dir, flags.out);
    await mkdir(resolve(outPath, ".."), { recursive: true });
    await writeFile(outPath, JSON.stringify(record, null, 2));
  }
  console.log(JSON.stringify(record, null, 2));
  if (result.exit_code !== 0 && !flags["allow-nonzero"]) {
    process.exit(result.exit_code || 1);
  }
}

async function cmdBrowser(subcmd, flags) {
  const runDir = resolve(flags["run-dir"] || fail("--run-dir is required"));
  const state = await readState(runDir);
  if (!state.browser?.enabled) fail("Browser was disabled for this verification run (--no-browser)");

  const cdp = await connectPageCDP(state.browser.cdp_port);
  try {
    await cdp.send("Page.enable");
    await cdp.send("Runtime.enable");
    await cdp.send("Accessibility.enable");

    if (subcmd === "goto") {
      let url = flags.url;
      if (flags.mint || !url) {
        const control = await readControl(state.config_path);
        url = (await mintLaunchURL(control)).url;
      }
      await cdp.send("Page.navigate", { url });
      const waitMs = Number(flags["wait-ms"] || 1200);
      await delay(waitMs);
      const info = await cdp.evaluate(`({ href: location.href, title: document.title, textSample: (document.body?.innerText || "").slice(0, 300) })`);
      console.log(JSON.stringify({ ok: true, navigated: true, ...info }, null, 2));
      return;
    }

    if (subcmd === "wait-text") {
      const needle = flags.text || fail("--text is required");
      const timeoutMs = Number(flags["timeout-ms"] || 10000);
      const deadline = Date.now() + timeoutMs;
      while (Date.now() < deadline) {
        const found = await cdp.evaluate(`(document.body?.innerText || "").includes(${JSON.stringify(needle)})`);
        if (found) {
          console.log(JSON.stringify({ ok: true, matched: needle }, null, 2));
          return;
        }
        await delay(150);
      }
      const sample = await cdp.evaluate(`(document.body?.innerText || "").slice(0, 500)`);
      fail(`Timed out waiting for text: ${needle}`, { textSample: sample });
    }

    if (subcmd === "snapshot") {
      const tree = await cdp.send("Accessibility.getFullAXTree");
      const lines = [];
      for (const node of tree.nodes || []) {
        if (node.ignored) continue;
        const role = node.role?.value || "";
        const name = node.name?.value || "";
        const value = node.value?.value;
        if (!role || role === "none" || role === "generic" || role === "InlineTextBox") continue;
        if (!name && value === undefined && !["RootWebArea", "main", "navigation", "dialog", "form"].includes(role)) continue;
        const checkedProp = (node.properties || []).find((p) => p.name === "checked")?.value?.value;
        const disabledProp = (node.properties || []).find((p) => p.name === "disabled")?.value?.value;
        const parts = [`[${role}]`];
        if (name) parts.push(JSON.stringify(name));
        if (value !== undefined && value !== "") parts.push(`value=${JSON.stringify(value)}`);
        if (checkedProp !== undefined) parts.push(`checked=${checkedProp}`);
        if (disabledProp) parts.push("disabled=true");
        lines.push(parts.join(" "));
      }
      const text = lines.join("\n") + "\n";
      if (flags.out) {
        const outPath = isAbsolute(flags.out) ? flags.out : join(state.evidence_dir, flags.out);
        await mkdir(resolve(outPath, ".."), { recursive: true });
        await writeFile(outPath, text, "utf8");
        console.log(JSON.stringify({ ok: true, out: outPath, node_count: lines.length }, null, 2));
      } else {
        process.stdout.write(text);
      }
      return;
    }

    if (subcmd === "screenshot") {
      const out = flags.out || fail("--out is required for screenshot");
      const outPath = isAbsolute(out) ? out : join(state.evidence_dir, out);
      await mkdir(resolve(outPath, ".."), { recursive: true });
      const shot = await cdp.send("Page.captureScreenshot", { format: "png" });
      await writeFile(outPath, Buffer.from(shot.data, "base64"));
      const meta = await stat(outPath);
      console.log(JSON.stringify({ ok: true, out: outPath, bytes: meta.size }, null, 2));
      return;
    }

    if (subcmd === "click" || subcmd === "fill") {
      const role = flags.role || "";
      const name = flags.name || "";
      const selector = flags.selector || "";
      const value = flags.value ?? "";
      if (!selector && !name) fail("Pass --name (optionally with --role) or --selector");

      const actionResult = await cdp.evaluate(`(() => {
        const role = ${JSON.stringify(role)};
        const name = ${JSON.stringify(name)};
        const selector = ${JSON.stringify(selector)};
        const action = ${JSON.stringify(subcmd)};
        const value = ${JSON.stringify(value)};

        function visible(el) {
          const style = getComputedStyle(el);
          if (style.display === "none" || style.visibility === "hidden") return false;
          const rect = el.getBoundingClientRect();
          return rect.width > 0 && rect.height > 0;
        }
        function labelText(el) {
          const aria = el.getAttribute("aria-label");
          if (aria) return aria.trim();
          const labelledBy = el.getAttribute("aria-labelledby");
          if (labelledBy) {
            const t = labelledBy.split(/\\s+/).map(id => document.getElementById(id)?.innerText || "").join(" ").trim();
            if (t) return t;
          }
          if (el.id) {
            const lbl = document.querySelector(\`label[for="\${CSS.escape(el.id)}"]\`);
            if (lbl) return lbl.innerText.trim();
          }
          const parentLabel = el.closest("label");
          if (parentLabel && (el.tagName === "INPUT" || el.tagName === "SELECT" || el.tagName === "TEXTAREA")) {
            return parentLabel.innerText.trim();
          }
          if (el.placeholder) return el.placeholder.trim();
          return (el.innerText || el.textContent || "").trim().replace(/\\s+/g, " ");
        }
        function matchesRole(el, want) {
          if (!want) return true;
          const explicit = el.getAttribute("role");
          if (explicit === want) return true;
          const tag = el.tagName.toLowerCase();
          const type = (el.getAttribute("type") || "").toLowerCase();
          if (want === "button") return tag === "button" || (tag === "input" && ["button", "submit", "reset"].includes(type));
          if (want === "link") return tag === "a" && el.hasAttribute("href");
          if (want === "textbox") return tag === "textarea" || (tag === "input" && !["checkbox", "radio", "button", "submit", "hidden", "file"].includes(type));
          if (want === "checkbox") return tag === "input" && type === "checkbox";
          if (want === "switch") return explicit === "switch" || (tag === "input" && type === "checkbox");
          if (want === "combobox") return tag === "select";
          if (want === "tab") return explicit === "tab" || tag === "button";
          return false;
        }

        let target = null;
        if (selector) {
          target = document.querySelector(selector);
        } else {
          const candidates = [...document.querySelectorAll("button, a[href], input, textarea, select, [role]")].filter(visible);
          target = candidates.find(el => matchesRole(el, role) && labelText(el) === name)
            || candidates.find(el => matchesRole(el, role) && labelText(el).includes(name));
        }
        if (!target) return { ok: false, error: "Element not found", role, name, selector };

        target.scrollIntoView({ block: "center", inline: "center" });
        if (action === "click") {
          target.focus?.();
          target.click();
          return { ok: true, tag: target.tagName.toLowerCase(), label: labelText(target), checked: target.checked };
        }
        target.focus?.();
        const proto = target.tagName === "TEXTAREA" ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
        const setter = Object.getOwnPropertyDescriptor(proto, "value")?.set;
        if (setter) setter.call(target, value);
        else target.value = value;
        target.dispatchEvent(new Event("input", { bubbles: true }));
        target.dispatchEvent(new Event("change", { bubbles: true }));
        return { ok: true, tag: target.tagName.toLowerCase(), label: labelText(target), filled: true };
      })()`);
      if (!actionResult?.ok) fail(`Browser ${subcmd} failed`, actionResult);
      await delay(Number(flags["wait-ms"] || 250));
      console.log(JSON.stringify(actionResult, null, 2));
      return;
    }

    if (subcmd === "eval") {
      const expr = flags.expr || fail("--expr is required");
      const value = await cdp.evaluate(expr);
      console.log(JSON.stringify({ ok: true, value }, null, 2));
      return;
    }

    fail(`Unknown browser subcommand: ${subcmd}`);
  } finally {
    cdp.close();
  }
}

async function cmdCleanup(flags) {
  const runDir = resolve(flags["run-dir"] || fail("--run-dir is required"));
  const state = await readState(runDir);
  const actions = { chrome_killed: false, controller_killed: false, control_retired: false };

  if (state.browser?.chrome_pid && isPidAlive(state.browser.chrome_pid)) {
    try {
      process.kill(state.browser.chrome_pid, "SIGTERM");
      actions.chrome_killed = true;
    } catch {}
    for (let i = 0; i < 30 && isPidAlive(state.browser.chrome_pid); i++) await delay(100);
    if (isPidAlive(state.browser.chrome_pid)) {
      try { process.kill(state.browser.chrome_pid, "SIGKILL"); } catch {}
    }
  }

  if (state.controller_pid && isPidAlive(state.controller_pid)) {
    try {
      process.kill(state.controller_pid, "SIGTERM");
      actions.controller_killed = true;
    } catch {}
    for (let i = 0; i < 80; i++) {
      if (!existsSync(state.control_path) && !isPidAlive(state.controller_pid)) {
        actions.control_retired = true;
        break;
      }
      await delay(100);
    }
    if (isPidAlive(state.controller_pid)) {
      try { process.kill(state.controller_pid, "SIGKILL"); } catch {}
    }
  } else {
    actions.control_retired = !existsSync(state.control_path);
  }

  await rm(runDir, { recursive: true, force: true, maxRetries: 5, retryDelay: 200 });
  const evidencePreserved = existsSync(state.evidence_dir);
  const out = {
    ok: evidencePreserved,
    run_id: state.run_id,
    removed_run_dir: runDir,
    evidence_dir: state.evidence_dir,
    evidence_preserved: evidencePreserved,
    actions,
  };
  console.log(JSON.stringify(out, null, 2));
  if (!evidencePreserved) process.exit(1);
}

// --- Entrypoint ---
const [, , command, ...rawArgs] = process.argv;
if (!command || command === "--help" || command === "-h") {
  console.log(`Usage:
  control-claude-cage.mjs launch --run-id <id> --run-dir <dir> --evidence-dir <dir> [--seed-initialized] [--no-browser] [--bin <path>]
  control-claude-cage.mjs doctor --run-dir <dir>
  control-claude-cage.mjs mint-url --run-dir <dir>
  control-claude-cage.mjs cli --run-dir <dir> [--out <file>] [--input <json> | --input-file <path>] [--allow-nonzero] -- <cage args...>
  control-claude-cage.mjs browser <goto|wait-text|snapshot|screenshot|click|fill|eval> --run-dir <dir> [options]
  control-claude-cage.mjs cleanup --run-dir <dir>`);
  process.exit(0);
}

if (command === "browser") {
  const [subcmd, ...browserArgs] = rawArgs;
  const { flags } = parseFlags(browserArgs);
  await cmdBrowser(subcmd, flags);
} else {
  const { flags, rest } = parseFlags(rawArgs);
  switch (command) {
    case "launch": await cmdLaunch(flags); break;
    case "doctor": await cmdDoctor(flags); break;
    case "mint-url": await cmdMintURL(flags); break;
    case "cli": await cmdCLI(flags, rest); break;
    case "cleanup": await cmdCleanup(flags); break;
    default: fail(`Unknown command: ${command}`);
  }
}
