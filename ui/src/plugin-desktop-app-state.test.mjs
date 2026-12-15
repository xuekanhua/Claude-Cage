import assert from "node:assert/strict";
import test from "node:test";
import {
  builtinDesktopAppPages,
  derivePluginDesktopAppState,
  pluginNavigation,
  isDesktopAppSessionAllowedDuringJob,
  isOwnDesktopAppJob,
  isVMLifecycleJobRunning,
  workspaceDesktopNavigation,
} from "./plugin-desktop-app-state.mjs";

test("another plugin desktop app install does not block Antigravity status polling, display, or session controls", () => {
  const status = {
    vm_running: true,
    job: {
      id: "codex-job-1",
      kind: "desktop-app-install",
      target: "codex/codex",
      running: true,
      message: "正在下载并安装 Codex，可在操作详情查看进度…",
    },
  };
  const antigravity = derivePluginDesktopAppState({
    plugin: "antigravity",
    appID: "antigravity",
    status,
    state: { id: "aaaa", installed: true, running: true, busy: false },
  });
  assert.equal(antigravity.ownJob, false);
  assert.equal(antigravity.ownGlobalJobRunning, false);
  assert.equal(antigravity.otherGlobalJobRunning, true);
  assert.equal(antigravity.canPollStatus, true);
  assert.equal(antigravity.sessionBusy, false);
  assert.equal(antigravity.refreshDisabled, false);
  assert.equal(antigravity.progressMessage, "");
  assert.equal(antigravity.progressHasDetails, false);
  // Package installation / update / removal still waits for the active install.
  assert.equal(antigravity.maintenanceBusy, true);
});

test("the plugin app currently being installed owns the progress banner and blocks its own session start", () => {
  const status = {
    vm_running: true,
    job: {
      id: "codex-job-1",
      kind: "desktop-app-install",
      target: "codex/codex",
      running: true,
      message: "正在下载并安装 Codex，可在操作详情查看进度…",
    },
  };
  const codex = derivePluginDesktopAppState({
    plugin: "codex",
    appID: "codex",
    status,
    state: { id: "bbbb", installed: false, running: false, busy: false },
  });
  assert.equal(codex.ownJob, true);
  assert.equal(codex.ownGlobalJobRunning, true);
  assert.equal(codex.sessionBlockedByGlobalJob, true);
  assert.equal(codex.sessionBusy, true);
  assert.equal(codex.maintenanceBusy, true);
  assert.equal(codex.progressMessage, status.job.message);
  assert.equal(codex.progressHasDetails, true);
});

test("per-app start/stop shows its own progress and speeds up polling even during another app install", () => {
  const status = {
    vm_running: true,
    job: {
      id: "codex-job-1",
      kind: "desktop-app-install",
      target: "codex/codex",
      running: true,
      message: "正在下载并安装 Codex，可在操作详情查看进度…",
    },
  };
  const opening = derivePluginDesktopAppState({
    plugin: "antigravity",
    appID: "antigravity",
    status,
    state: {
      id: "aaaa",
      installed: true,
      running: false,
      busy: true,
      action: "start",
      message: "正在打开 Antigravity…",
    },
  });
  assert.equal(opening.ownSessionBusy, true);
  assert.equal(opening.sessionBusy, true);
  assert.equal(opening.canPollStatus, true);
  assert.equal(opening.pollIntervalMs, 800);
  assert.equal(opening.progressMessage, "正在打开 Antigravity…");
  assert.equal(opening.progressHasDetails, false);
});

test("VM lifecycle jobs pause polling and block session controls", () => {
  const stopping = {
    vm_running: true,
    job: { id: "stop-1", kind: "stop", running: true, message: "正在停止 Cage 环境…" },
  };
  assert.equal(isVMLifecycleJobRunning(stopping.job), true);
  assert.equal(isDesktopAppSessionAllowedDuringJob(stopping.job, "antigravity", "antigravity"), false);
  const view = derivePluginDesktopAppState({
    plugin: "antigravity",
    appID: "antigravity",
    status: stopping,
    state: { id: "aaaa", installed: true, running: true },
  });
  assert.equal(view.canPollStatus, false);
  assert.equal(view.sessionBusy, true);
  assert.equal(view.refreshDisabled, true);
});

test("legacy jobs without target only match when tracked by jobID and fail closed for concurrent sessions", () => {
  const untargeted = { id: "old-1", kind: "desktop-app-install", running: true };
  assert.equal(isOwnDesktopAppJob(untargeted, "antigravity", "antigravity", ""), false);
  assert.equal(isOwnDesktopAppJob(untargeted, "antigravity", "antigravity", "old-1"), true);
  assert.equal(isDesktopAppSessionAllowedDuringJob(untargeted, "antigravity", "antigravity"), false);
});

test("container desktops remain visible but cannot open or poll, while ordinary plugin pages still work", () => {
  const app = { key: "app:editor/ui", kind: "desktop-app" };
  const view = { key: "editor/docs" };
  const pages = [app, view];
  const remote = pluginNavigation(pages, app.key, { account_desktops_supported: false });
  assert.equal(remote.pages[0].unsupported, true);
  assert.equal(remote.openPage, undefined);
  assert.deepEqual(remote.desktopAppPages, []);
  assert.equal(pluginNavigation(pages, view.key, { account_desktops_supported: false }).openPage, view);
  const local = pluginNavigation(pages, app.key, { account_desktops_supported: true });
  assert.equal(local.openPage, app);
  assert.deepEqual(local.desktopAppPages, [app]);
  assert.equal(local.pages[0].unsupported, undefined);
});

test("workspaceDesktopNavigation surfaces built-in Codex Desktop & Antigravity alongside Claude and deduplicates legacy plugins", () => {
  const status = {
    account_desktops_supported: true,
    builtin_desktop_apps: [
      {
        tool_id: "codex",
        plugin: "codex-app",
        app_id: "codex",
        title: "Codex Desktop",
        browser_url: "https://chatgpt.com/codex",
        multi_instance: false,
      },
      {
        tool_id: "antigravity",
        plugin: "antigravity-app",
        app_id: "antigravity",
        title: "Antigravity",
        browser_url: "https://antigravity.google",
        multi_instance: false,
      },
    ],
  };
  const legacyCodex = { key: "app:codex-app/codex", kind: "desktop-app", plugin: "codex-app", app: { id: "codex", title: "Codex" } };
  const legacyAgy = { key: "app:antigravity-app/antigravity", kind: "desktop-app", plugin: "antigravity-app", app: { id: "antigravity", title: "Antigravity" } };
  const thirdPartyApp = { key: "app:cursor-app/cursor", kind: "desktop-app", plugin: "cursor-app", app: { id: "cursor", title: "Cursor" } };
  const pluginView = { key: "clock/main", plugin: "clock", view: { id: "main" }, title: "Clock" };

  const nav = workspaceDesktopNavigation({
    pluginPages: [legacyCodex, legacyAgy, thirdPartyApp, pluginView],
    selected: "app:codex-app/codex",
    status,
  });

  assert.deepEqual(
    nav.builtinDesktopApps.map((p) => [p.key, p.title, p.browserUrl, p.builtin, p.multiInstance]),
    [
      ["app:codex-app/codex", "Codex Desktop", "https://chatgpt.com/codex", true, false],
      ["app:antigravity-app/antigravity", "Antigravity", "https://antigravity.google", true, false],
    ],
  );
  // Legacy codex-app & antigravity-app plugins are deduplicated from plugin pages; third-party apps & views stay.
  assert.deepEqual(nav.pages.map((p) => p.key), ["app:cursor-app/cursor", "clock/main"]);
  // Built-in Codex Desktop opens cleanly.
  assert.equal(nav.openPage?.key, "app:codex-app/codex");
  assert.equal(nav.openPage?.builtin, true);
  // All supported desktop apps (built-in + third-party) participate in status polling.
  assert.deepEqual(
    nav.desktopAppPages.map((p) => p.key),
    ["app:codex-app/codex", "app:antigravity-app/antigravity", "app:cursor-app/cursor"],
  );
});

test("workspaceDesktopNavigation works without installed plugins and respects unsupported container environments", () => {
  const builtins = builtinDesktopAppPages({});
  assert.deepEqual(builtins.map((p) => p.key), ["app:codex-app/codex", "app:antigravity-app/antigravity"]);

  const localNoPlugins = workspaceDesktopNavigation({
    pluginPages: [],
    selected: "app:antigravity-app/antigravity",
    status: { account_desktops_supported: true },
  });
  assert.equal(localNoPlugins.openPage?.key, "app:antigravity-app/antigravity");
  assert.equal(localNoPlugins.openPage?.browserUrl, "https://antigravity.google");
  assert.equal(localNoPlugins.desktopAppPages.length, 2);

  const unsupported = workspaceDesktopNavigation({
    pluginPages: [],
    selected: "app:antigravity-app/antigravity",
    status: { account_desktops_supported: false },
  });
  assert.equal(unsupported.builtinDesktopApps.every((p) => p.unsupported), true);
  assert.equal(unsupported.openPage, undefined);
  assert.deepEqual(unsupported.desktopAppPages, []);
  // Browser fallback URL remains available even when Guest Desktop Apps are unsupported.
  assert.equal(unsupported.builtinDesktopApps[0].browserUrl, "https://chatgpt.com/codex");
  assert.equal(unsupported.builtinDesktopApps[1].browserUrl, "https://antigravity.google");
});
