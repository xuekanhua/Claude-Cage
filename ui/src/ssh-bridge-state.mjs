export function normalizeSSHBridgeStatus(raw) {
  const source = raw && typeof raw === "object" ? raw : {};
  const aliases = Array.isArray(source.aliases)
    ? source.aliases
        .filter((item) => item && typeof item.name === "string" && item.name.trim() !== "")
        .map((item) => ({
          name: item.name.trim(),
          host_name: typeof item.host_name === "string" ? item.host_name : "",
          port: Number.isInteger(item.port) && item.port > 0 ? item.port : 22,
          user: typeof item.user === "string" ? item.user : "",
          proxy_jump: typeof item.proxy_jump === "string" ? item.proxy_jump : "",
          original_proxy_command: typeof item.original_proxy_command === "string" ? item.original_proxy_command : "",
          identity_files: Array.isArray(item.identity_files) ? item.identity_files : [],
          identity_key_names: Array.isArray(item.identity_key_names) ? item.identity_key_names : [],
          stripped_directives: Array.isArray(item.stripped_directives) ? item.stripped_directives : [],
          source_file: typeof item.source_file === "string" ? item.source_file : "",
          approved: Boolean(item.approved),
          is_new: Boolean(item.is_new),
          missing_keys: Array.isArray(item.missing_keys) ? item.missing_keys : [],
          proxy_command_warning: typeof item.proxy_command_warning === "string" ? item.proxy_command_warning : "",
        }))
    : [];

  return {
    enabled: Boolean(source.enabled),
    host_config_path: typeof source.host_config_path === "string" ? source.host_config_path : "",
    host_config_found: Boolean(source.host_config_found),
    keys_dir: typeof source.keys_dir === "string" ? source.keys_dir : "",
    approved_aliases: Array.isArray(source.approved_aliases)
      ? source.approved_aliases.filter((a) => typeof a === "string" && a.trim() !== "")
      : [],
    aliases,
    allowlist: Array.isArray(source.allowlist) ? source.allowlist : [],
    warnings: Array.isArray(source.warnings) ? source.warnings : [],
    missing_keys: Array.isArray(source.missing_keys) ? source.missing_keys : [],
    synced: Boolean(source.synced),
    relay_running: Boolean(source.relay_running),
    last_synced_at: typeof source.last_synced_at === "string" ? source.last_synced_at : "",
    last_error: typeof source.last_error === "string" ? source.last_error : "",
  };
}

export function collectKnownAliasNames(status) {
  const normalized = normalizeSSHBridgeStatus(status);
  return new Set(normalized.aliases.map((alias) => alias.name));
}

export function deriveSSHBridgeView(rawStatus, { vmReady = true, knownBeforeNames = null } = {}) {
  const status = normalizeSSHBridgeStatus(rawStatus);
  const aliases = status.aliases.map((alias) => {
    const endpoint = `${alias.user ? `${alias.user}@` : ""}${alias.host_name || alias.name}:${alias.port}`;
    const appearedDuringSession =
      knownBeforeNames instanceof Set && knownBeforeNames.size > 0 && !knownBeforeNames.has(alias.name);
    const isNew = !alias.approved && (alias.is_new || appearedDuringSession);
    return {
      ...alias,
      endpointLabel: endpoint,
      isNew,
      hasMissingKeys: alias.missing_keys.length > 0,
      hasProxyCommandWarning: alias.proxy_command_warning !== "",
    };
  });

  const approvedCount = aliases.filter((a) => a.approved).length;
  const totalCount = aliases.length;
  const newUncheckedCount = aliases.filter((a) => a.isNew).length;

  let syncState = "disabled";
  if (status.enabled) {
    if (status.last_error) {
      syncState = "error";
    } else if (status.synced) {
      syncState = "synced";
    } else if (!vmReady) {
      syncState = "waiting_vm";
    } else {
      syncState = "pending";
    }
  }

  return {
    enabled: status.enabled,
    hostConfigPath: status.host_config_path,
    hostConfigFound: status.host_config_found,
    keysDir: status.keys_dir,
    aliases,
    approvedAliases: status.approved_aliases,
    allowlist: status.allowlist,
    warnings: status.warnings,
    missingKeys: status.missing_keys,
    synced: status.synced,
    relayRunning: status.relay_running,
    lastSyncedAt: status.last_synced_at,
    lastError: status.last_error,
    syncState,
    totalCount,
    approvedCount,
    newUncheckedCount,
    allApproved: totalCount > 0 && approvedCount === totalCount,
    noneApproved: approvedCount === 0,
  };
}

export function buildToggleEnabledPayload(enabled) {
  return { enabled: Boolean(enabled) };
}

export function buildToggleAliasPayload(rawStatus, aliasName, checked) {
  const status = normalizeSSHBridgeStatus(rawStatus);
  const currentSet = new Set(status.approved_aliases);
  if (checked) {
    currentSet.add(aliasName);
  } else {
    currentSet.delete(aliasName);
  }
  const ordered = [];
  for (const alias of status.aliases) {
    if (currentSet.has(alias.name)) {
      ordered.push(alias.name);
      currentSet.delete(alias.name);
    }
  }
  for (const extra of currentSet) {
    ordered.push(extra);
  }
  return { approved_aliases: ordered };
}

export function buildSelectAllPayload() {
  return { approve_all: true };
}

export function buildClearAllPayload() {
  return { approved_aliases: [] };
}
