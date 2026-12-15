import test from "node:test";
import assert from "node:assert/strict";
import {
  buildClearAllPayload,
  buildSelectAllPayload,
  buildToggleAliasPayload,
  buildToggleEnabledPayload,
  collectKnownAliasNames,
  deriveSSHBridgeView,
  normalizeSSHBridgeStatus,
} from "./ssh-bridge-state.mjs";

const sampleDisabledStatus = {
  enabled: false,
  host_config_path: "/Users/alice/.ssh/config",
  host_config_found: true,
  keys_dir: "/Users/alice/.claude-cage/ssh/keys",
  approved_aliases: [],
  aliases: [
    {
      name: "prod",
      host_name: "10.20.30.40",
      port: 2222,
      user: "deploy",
      proxy_jump: "bastion",
      original_proxy_command: "cloudflared access ssh --hostname %h",
      identity_key_names: ["prod_key"],
      approved: false,
      missing_keys: ["prod_key"],
      proxy_command_warning: "宿主机 ProxyCommand (cloudflared access ssh --hostname %h) 将在同步时替换为 Host SSH Bridge 中继指令",
    },
    {
      name: "staging",
      host_name: "10.20.30.50",
      port: 22,
      user: "ops",
      approved: false,
    },
  ],
  allowlist: [],
  warnings: [],
  missing_keys: [],
  synced: false,
  relay_running: false,
};

test("default disabled state shows discovered unchecked aliases and disabled status parity", () => {
  const status = normalizeSSHBridgeStatus(sampleDisabledStatus);
  const view = deriveSSHBridgeView(status, { vmReady: true });

  assert.equal(view.enabled, false);
  assert.equal(view.syncState, "disabled");
  assert.equal(view.totalCount, 2);
  assert.equal(view.approvedCount, 0);
  assert.equal(view.newUncheckedCount, 0);
  assert.equal(view.allApproved, false);
  assert.equal(view.noneApproved, true);
  assert.equal(view.keysDir, "/Users/alice/.claude-cage/ssh/keys");
  assert.equal(view.aliases[0].endpointLabel, "deploy@10.20.30.40:2222");
  assert.equal(view.aliases[0].hasProxyCommandWarning, true);
  assert.equal(view.aliases[0].hasMissingKeys, true);
  assert.equal(view.aliases[0].isNew, false);
});

test("enable/disable, individual alias toggle, select-all, and clear-all payloads", () => {
  assert.deepEqual(buildToggleEnabledPayload(true), { enabled: true });
  assert.deepEqual(buildToggleEnabledPayload(false), { enabled: false });

  const status = normalizeSSHBridgeStatus({
    ...sampleDisabledStatus,
    enabled: true,
    approved_aliases: ["prod"],
    aliases: sampleDisabledStatus.aliases.map((a) => ({
      ...a,
      approved: a.name === "prod",
    })),
  });

  // Checking staging preserves prod and adds staging.
  assert.deepEqual(buildToggleAliasPayload(status, "staging", true), {
    approved_aliases: ["prod", "staging"],
  });

  // Unchecking prod removes only prod.
  assert.deepEqual(buildToggleAliasPayload(status, "prod", false), {
    approved_aliases: [],
  });

  // Select all uses approve_all so server validates and approves all discovered aliases.
  assert.deepEqual(buildSelectAllPayload(), { approve_all: true });

  // Clear all resets approved_aliases explicitly to [].
  assert.deepEqual(buildClearAllPayload(), { approved_aliases: [] });
});

test("toggling an alias drops stale approved aliases removed from host SSH config", () => {
  const statusWithStale = normalizeSSHBridgeStatus({
    ...sampleDisabledStatus,
    enabled: true,
    approved_aliases: ["removed-host", "prod", "also-gone"],
    aliases: [
      { ...sampleDisabledStatus.aliases[0], approved: true },
      { ...sampleDisabledStatus.aliases[1], approved: false },
    ],
  });

  // Checking staging must drop "removed-host" and "also-gone" so the server never returns HTTP 400.
  assert.deepEqual(buildToggleAliasPayload(statusWithStale, "staging", true), {
    approved_aliases: ["prod", "staging"],
  });

  // Unchecking prod must also drop stale aliases.
  assert.deepEqual(buildToggleAliasPayload(statusWithStale, "prod", false), {
    approved_aliases: [],
  });
});

test("newly discovered unchecked aliases are visually distinguished without auto-approving", () => {
  const initialStatus = normalizeSSHBridgeStatus({
    ...sampleDisabledStatus,
    enabled: true,
    approved_aliases: ["prod"],
    aliases: [
      { ...sampleDisabledStatus.aliases[0], approved: true },
      { ...sampleDisabledStatus.aliases[1], approved: false },
    ],
  });
  const knownBefore = collectKnownAliasNames(initialStatus);

  // Host ~/.ssh/config gains two new aliases: one flagged is_new by backend,
  // and another detected by live refresh diff while unchecked.
  const refreshed = normalizeSSHBridgeStatus({
    ...initialStatus,
    aliases: [
      { ...sampleDisabledStatus.aliases[0], approved: true, is_new: false },
      { ...sampleDisabledStatus.aliases[1], approved: false, is_new: false },
      {
        name: "brand-new",
        host_name: "10.99.0.1",
        port: 22,
        approved: false,
        is_new: true,
      },
      {
        name: "live-discovered",
        host_name: "10.99.0.2",
        port: 2200,
        approved: false,
      },
    ],
  });

  const view = deriveSSHBridgeView(refreshed, {
    vmReady: true,
    knownBeforeNames: knownBefore,
  });

  assert.equal(view.approvedCount, 1);
  assert.equal(view.newUncheckedCount, 2);
  assert.equal(view.aliases.find((a) => a.name === "prod").isNew, false);
  assert.equal(view.aliases.find((a) => a.name === "staging").isNew, false);
  assert.equal(view.aliases.find((a) => a.name === "brand-new").isNew, true);
  assert.equal(view.aliases.find((a) => a.name === "brand-new").approved, false);
  assert.equal(view.aliases.find((a) => a.name === "live-discovered").isNew, true);
  assert.equal(view.aliases.find((a) => a.name === "live-discovered").approved, false);

  // Toggling staging does NOT auto-approve brand-new or live-discovered.
  assert.deepEqual(buildToggleAliasPayload(refreshed, "staging", true), {
    approved_aliases: ["prod", "staging"],
  });
});

test("non-blocking missing keys, ProxyCommand warnings, and live sync status parity", () => {
  const syncedWithWarnings = normalizeSSHBridgeStatus({
    ...sampleDisabledStatus,
    enabled: true,
    synced: true,
    relay_running: true,
    last_synced_at: "2026-12-15T10:00:00Z",
    approved_aliases: ["prod"],
    aliases: [
      { ...sampleDisabledStatus.aliases[0], approved: true },
      { ...sampleDisabledStatus.aliases[1], approved: false },
    ],
    warnings: [
      {
        code: "proxy_command_replaced",
        alias: "prod",
        original: "cloudflared access ssh --hostname %h",
        message: "宿主机 ProxyCommand (cloudflared access ssh --hostname %h) 将在同步时替换为 Host SSH Bridge 中继指令",
      },
    ],
    missing_keys: [
      {
        alias: "prod",
        key_name: "prod_key",
        original_path: "~/.ssh/prod_key",
        expected_host_path: "/Users/alice/.claude-cage/ssh/keys/prod_key",
        keys_dir: "/Users/alice/.claude-cage/ssh/keys",
      },
    ],
  });

  const syncedView = deriveSSHBridgeView(syncedWithWarnings, { vmReady: true });
  assert.equal(syncedView.syncState, "synced");
  assert.equal(syncedView.relayRunning, true);
  assert.equal(syncedView.warnings.length, 1);
  assert.equal(syncedView.missingKeys.length, 1);
  assert.equal(syncedView.missingKeys[0].key_name, "prod_key");

  // VM stopped parity with `cage ssh status`.
  const stoppedView = deriveSSHBridgeView(
    normalizeSSHBridgeStatus({ ...syncedWithWarnings, synced: false, relay_running: false }),
    { vmReady: false },
  );
  assert.equal(stoppedView.syncState, "waiting_vm");

  // Error state parity.
  const errorView = deriveSSHBridgeView(
    normalizeSSHBridgeStatus({ ...syncedWithWarnings, synced: false, last_error: "guest sync timeout" }),
    { vmReady: true },
  );
  assert.equal(errorView.syncState, "error");
  assert.equal(errorView.lastError, "guest sync timeout");
});
