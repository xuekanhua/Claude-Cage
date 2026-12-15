import React, { useCallback, useEffect, useRef, useState } from "react";
import {
  AlertTriangle,
  CheckCircle2,
  FolderOpen,
  KeyRound,
  LoaderCircle,
  RefreshCw,
  ShieldAlert,
} from "lucide-react";
import { api } from "./api";
import { useTranslation } from "./interface-language.mjs";
import {
  buildClearAllPayload,
  buildSelectAllPayload,
  buildToggleAliasPayload,
  buildToggleEnabledPayload,
  collectKnownAliasNames,
  deriveSSHBridgeView,
  normalizeSSHBridgeStatus,
} from "./ssh-bridge-state.mjs";
import "./ssh-bridge-settings.css";

const REFRESH_INTERVAL_MS = 4000;

export function SSHBridgeSettings({ status: workbenchStatus }) {
  const tr = useTranslation();
  const [bridgeStatus, setBridgeStatus] = useState(null);
  const [loading, setLoading] = useState(true);
  const [mutating, setMutating] = useState(false);
  const [syncing, setSyncing] = useState(false);
  const [openingDir, setOpeningDir] = useState(false);
  const [feedback, setFeedback] = useState("");
  const [error, setError] = useState("");
  const initialKnownNamesRef = useRef(null);

  const vmReady = Boolean(workbenchStatus?.ready);

  const fetchStatus = useCallback(async ({ signal, silent = false } = {}) => {
    try {
      const raw = await api("/ssh-bridge", undefined, "GET", {}, { signal });
      if (signal?.aborted) return;
      const normalized = normalizeSSHBridgeStatus(raw);
      if (initialKnownNamesRef.current === null) {
        initialKnownNamesRef.current = collectKnownAliasNames(normalized);
      }
      setBridgeStatus(normalized);
      if (!silent) setError("");
    } catch (e) {
      if (signal?.aborted) return;
      if (!silent) setError(e.message || tr("无法读取 Host SSH Bridge 状态。"));
    } finally {
      if (!signal?.aborted) setLoading(false);
    }
  }, [tr]);

  useEffect(() => {
    const controller = new AbortController();
    void fetchStatus({ signal: controller.signal });
    const onFocus = () => {
      void fetchStatus({ silent: true });
    };
    const timer = window.setInterval(() => {
      if (document.visibilityState === "visible") {
        void fetchStatus({ silent: true });
      }
    }, REFRESH_INTERVAL_MS);
    window.addEventListener("focus", onFocus);
    window.addEventListener("cage-window-focus", onFocus);
    return () => {
      controller.abort();
      window.clearInterval(timer);
      window.removeEventListener("focus", onFocus);
      window.removeEventListener("cage-window-focus", onFocus);
    };
  }, [fetchStatus]);

  const mutate = async (payload, okMessage = "") => {
    setMutating(true);
    setError("");
    setFeedback("");
    try {
      const updated = normalizeSSHBridgeStatus(await api("/ssh-bridge", payload));
      initialKnownNamesRef.current = collectKnownAliasNames(updated);
      setBridgeStatus(updated);
      if (okMessage) setFeedback(okMessage);
    } catch (e) {
      setError(e.message || tr("更新 Host SSH Bridge 配置失败。"));
    } finally {
      setMutating(false);
    }
  };

  const syncNow = async () => {
    setSyncing(true);
    setError("");
    setFeedback("");
    try {
      const updated = normalizeSSHBridgeStatus(await api("/ssh-bridge/sync", {}));
      setBridgeStatus(updated);
      setFeedback(
        updated.synced
          ? tr("已将已勾选的 SSH 配置与密钥同步至 Sandbox VM。")
          : tr("已刷新 Host SSH Bridge 状态。"),
      );
    } catch (e) {
      setError(e.message || tr("同步 Host SSH Bridge 失败。"));
    } finally {
      setSyncing(false);
    }
  };

  const openKeysDir = async () => {
    setOpeningDir(true);
    setError("");
    setFeedback("");
    try {
      const result = await api("/ssh-bridge/open-keys-dir", {});
      if (result?.opened) {
        setFeedback(tr("已在文件管理器中打开专用密钥目录。"));
      } else if (result?.message) {
        setFeedback(result.message);
      } else {
        setFeedback(tr("已确保专用密钥目录存在。"));
      }
    } catch (e) {
      setError(e.message || tr("无法打开专用密钥目录。"));
    } finally {
      setOpeningDir(false);
    }
  };

  const view = deriveSSHBridgeView(bridgeStatus, {
    vmReady,
    knownBeforeNames: initialKnownNamesRef.current,
  });

  const busy = loading || mutating || syncing;
  const syncLabel =
    view.syncState === "disabled"
      ? tr("已关闭")
      : view.syncState === "synced"
        ? tr("已同步")
        : view.syncState === "waiting_vm"
          ? tr("未同步（环境未运行，启动后自动同步）")
          : view.syncState === "error"
            ? tr("同步失败")
            : tr("待同步");
  const syncPillClass =
    view.syncState === "synced"
      ? "ssh-bridge-pill ssh-bridge-pill--ok"
      : view.syncState === "error"
        ? "ssh-bridge-pill ssh-bridge-pill--error"
        : view.syncState === "waiting_vm" || view.syncState === "pending"
          ? "ssh-bridge-pill ssh-bridge-pill--warn"
          : "ssh-bridge-pill";

  return (
    <section className="ssh-bridge-settings" aria-label={tr("Host SSH Bridge")}>
      <div className="section-title">
        <h3>{tr("Host SSH Bridge")}</h3>
        <p>{tr("按别名显式勾选同步宿主机 SSH 配置，仅通过宿主机白名单 SSH 中继访问已批准目标。绝不自动读取或复制宿主机 ~/.ssh 下的私钥。")}</p>
      </div>

      <div className="settings-card">
        <label className="settings-row settings-switch-row">
          <span className="settings-row-copy">
            <strong>{tr("启用 Host SSH Bridge")}</strong>
            <small>
              {tr("默认关闭。开启后仅同步下方已勾选的命名 Host 别名，宿主机配置或专用密钥目录变更时自动增量同步。")}
            </small>
          </span>
          <input
            type="checkbox"
            role="switch"
            aria-label={tr("启用 Host SSH Bridge")}
            checked={view.enabled}
            disabled={busy}
            onChange={(event) =>
              void mutate(
                buildToggleEnabledPayload(event.target.checked),
                event.target.checked ? tr("已启用 Host SSH Bridge。") : tr("已关闭 Host SSH Bridge。"),
              )
            }
          />
        </label>

        <div className="ssh-bridge-status-bar">
          <div className="ssh-bridge-status-pills" role="status">
            <span className={syncPillClass}>
              {view.syncState === "synced" && <CheckCircle2 size={13} aria-hidden="true" />}
              {view.syncState === "error" && <AlertTriangle size={13} aria-hidden="true" />}
              {tr("同步状态")}：{syncLabel}
            </span>
            <span className={view.relayRunning ? "ssh-bridge-pill ssh-bridge-pill--ok" : "ssh-bridge-pill"}>
              {tr("宿主机中继")}：{view.relayRunning ? tr("运行中") : tr("未运行")}
            </span>
            {view.lastSyncedAt && (
              <span className="ssh-bridge-pill">
                {tr("最近同步")}：
                {new Date(view.lastSyncedAt).toLocaleTimeString(document.documentElement.lang, {
                  hour: "2-digit",
                  minute: "2-digit",
                  second: "2-digit",
                })}
              </span>
            )}
          </div>
          <div className="ssh-bridge-actions">
            <button
              type="button"
              className="quiet-button"
              disabled={busy}
              onClick={() => void fetchStatus()}
            >
              <RefreshCw size={13} className={loading ? "spin" : ""} aria-hidden="true" />
              {tr("刷新")}
            </button>
            <button
              type="button"
              className="secondary-button"
              disabled={busy || !view.enabled}
              onClick={() => void syncNow()}
            >
              {syncing ? <LoaderCircle size={14} className="spin" aria-hidden="true" /> : <RefreshCw size={14} aria-hidden="true" />}
              {tr("立即同步")}
            </button>
          </div>
        </div>
      </div>

      <div className="settings-card">
        <div className="settings-row">
          <div className="settings-row-copy">
            <strong>{tr("专用 SSH 私钥目录")}</strong>
            <small className="ssh-bridge-path" title={view.keysDir}>
              {view.keysDir || "~/.claude-cage/ssh/keys"}
            </small>
            <small>
              {tr("如需私钥认证，请将对应私钥文件手动复制到此目录；放入后会自动同步到 Sandbox VM（仅工作用户可读写）。")}
            </small>
          </div>
          <div className="settings-row-control">
            <button
              type="button"
              className="secondary-button"
              disabled={openingDir}
              onClick={() => void openKeysDir()}
            >
              {openingDir ? <LoaderCircle size={14} className="spin" aria-hidden="true" /> : <FolderOpen size={14} aria-hidden="true" />}
              {tr("打开密钥目录")}
            </button>
          </div>
        </div>
      </div>

      {view.missingKeys.length > 0 && (
        <div className="ssh-bridge-notice" role="status">
          <div className="ssh-bridge-notice-head">
            <span className="ssh-bridge-notice-title">
              <KeyRound size={15} aria-hidden="true" />
              {tr("缺失私钥（非阻塞）")}
            </span>
            <button
              type="button"
              className="quiet-button"
              disabled={openingDir}
              onClick={() => void openKeysDir()}
            >
              <FolderOpen size={13} aria-hidden="true" />
              {tr("打开密钥目录")}
            </button>
          </div>
          <small>
            {tr("以下已勾选别名引用的私钥尚未放入专用目录，不会阻塞配置同步；放入对应文件名后将自动生效：")} <code>{view.keysDir}</code>
          </small>
          <ul>
            {view.missingKeys.map((item) => (
              <li key={`${item.alias}:${item.key_name}`}>
                <strong>{item.alias}</strong>：<code>{item.key_name}</code>
              </li>
            ))}
          </ul>
        </div>
      )}

      {view.warnings.length > 0 && (
        <div className="ssh-bridge-notice" role="status">
          <div className="ssh-bridge-notice-head">
            <span className="ssh-bridge-notice-title">
              <ShieldAlert size={15} aria-hidden="true" />
              {tr("ProxyCommand 替换告警")}
            </span>
          </div>
          <ul>
            {view.warnings.map((warn, index) => (
              <li key={`${warn.code}:${warn.alias}:${index}`}>
                <strong>{warn.alias}</strong>：{warn.message}
              </li>
            ))}
          </ul>
        </div>
      )}

      {(view.lastError || error) && (
        <p className="error-message" role="alert">
          {error || view.lastError}
        </p>
      )}

      {feedback && (
        <p className="ssh-bridge-feedback" role="status">
          {feedback}
        </p>
      )}

      <div className="settings-card">
        <div className="ssh-bridge-alias-header">
          <div className="ssh-bridge-alias-header-copy">
            <strong>
              {tr("宿主机 SSH 别名")} ({view.approvedCount}/{view.totalCount})
            </strong>
            <small className="ssh-bridge-path">
              {view.hostConfigPath || "~/.ssh/config"}
              {view.newUncheckedCount > 0 ? ` · ${view.newUncheckedCount} ${tr("个新发现待批准")}` : ""}
            </small>
          </div>
          <div className="ssh-bridge-actions">
            <button
              type="button"
              className="quiet-button"
              disabled={busy || view.totalCount === 0 || view.allApproved}
              onClick={() => void mutate(buildSelectAllPayload())}
            >
              {tr("一键全选")}
            </button>
            <button
              type="button"
              className="quiet-button"
              disabled={busy || view.noneApproved}
              onClick={() => void mutate(buildClearAllPayload())}
            >
              {tr("全部取消")}
            </button>
          </div>
        </div>

        {loading ? (
          <div className="ssh-bridge-empty">{tr("正在读取宿主机 SSH 配置…")}</div>
        ) : view.aliases.length === 0 ? (
          <div className="ssh-bridge-empty">
            {view.hostConfigFound
              ? tr("未在宿主机 SSH 配置中发现命名 Host 别名（通配符 Host * 不会自动同步）。")
              : tr("未检测到宿主机 ~/.ssh/config 文件。创建配置后可点击刷新查看。")}
          </div>
        ) : (
          <div className="ssh-bridge-alias-list" role="list">
            {view.aliases.map((alias) => (
              <label
                key={alias.name}
                className="ssh-bridge-alias-row check-line"
                data-new={alias.isNew ? "true" : "false"}
                role="listitem"
              >
                <input
                  type="checkbox"
                  checked={alias.approved}
                  disabled={busy}
                  onChange={(event) =>
                    void mutate(buildToggleAliasPayload(bridgeStatus, alias.name, event.target.checked))
                  }
                />
                <span className="ssh-bridge-alias-body">
                  <span className="ssh-bridge-alias-top">
                    <strong>{alias.name}</strong>
                    {alias.isNew && (
                      <span className="ssh-bridge-pill ssh-bridge-pill--new">
                        {tr("新发现 · 待批准")}
                      </span>
                    )}
                    {alias.proxy_jump && (
                      <span className="ssh-bridge-pill">ProxyJump: {alias.proxy_jump}</span>
                    )}
                  </span>
                  <span className="ssh-bridge-meta">
                    <code>{alias.endpointLabel}</code>
                    {alias.identity_key_names.length > 0 && (
                      <span>
                        {tr("密钥")}: <code>{alias.identity_key_names.join(", ")}</code>
                      </span>
                    )}
                  </span>
                  {(alias.hasProxyCommandWarning || alias.hasMissingKeys) && (
                    <span className="ssh-bridge-inline-tags">
                      {alias.hasProxyCommandWarning && (
                        <span className="ssh-bridge-pill ssh-bridge-pill--warn" title={alias.proxy_command_warning}>
                          {tr("ProxyCommand 将被替换")}
                        </span>
                      )}
                      {alias.hasMissingKeys && (
                        <span className="ssh-bridge-pill ssh-bridge-pill--warn">
                          {tr("缺少私钥")}: {alias.missing_keys.join(", ")}
                        </span>
                      )}
                    </span>
                  )}
                </span>
              </label>
            ))}
          </div>
        )}
      </div>
    </section>
  );
}
