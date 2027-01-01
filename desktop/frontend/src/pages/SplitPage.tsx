import { Button, Chip, Input, Label, TextField } from "@heroui/react";
import { GitFork, Play, Plus, RefreshCw, Rocket, ShieldCheck, Square, Trash2 } from "lucide-react";
import { Component, useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { ReactNode } from "react";
import { usePageActive } from "../components/shell/PageActivity";
import { PageHeader } from "../components/shell/PageHeader";
import { Choice } from "../components/ui/Choice";
import { Notice } from "../components/ui/Notice";
import { ServiceMessage } from "../components/ui/ServiceMessage";
import { Panel } from "../components/ui/Surfaces";
import { Toggle } from "../components/ui/Toggle";
import { useI18n } from "../i18n/i18n";
import {
  appServices,
  type SplitAdapter,
  type SplitAppKind,
  type SplitAppRule,
  type SplitConfig,
  type SplitReply,
  type SplitStatus,
} from "../platform/services";
import { startSerialPoll } from "../platform/serialPoll";
import "./split.css";

const rateUnits = ["B/s", "KB/s", "MB/s", "GB/s"];
const byteUnits = ["B", "KB", "MB", "GB"];

function scale(value: number, units: readonly string[]) {
  let size = Math.max(0, Number.isFinite(value) ? value : 0);
  let index = 0;
  while (size >= 1024 && index < units.length - 1) {
    size /= 1024;
    index += 1;
  }
  const digits = index === 0 ? 0 : size >= 100 ? 0 : 1;
  return `${size.toFixed(digits)} ${units[index]}`;
}

const formatRate = (value: number) => scale(value, rateUnits);
const formatBytes = (value: number) => scale(value, byteUnits);
const reasonText = (reason: unknown) => (typeof reason === "string" ? reason : reason instanceof Error ? reason.message : String(reason));
const clone = <T,>(value: T): T => JSON.parse(JSON.stringify(value)) as T;

function appSlug(name: string, path: string, existing: SplitAppRule[]) {
  const leaf = path.split(/[\\/]/).filter(Boolean).pop()?.replace(/\.[^.]+$/, "") ?? "";
  const base = (name.trim() || leaf || "app").toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "") || "app";
  if (!existing.some(app => app.id === base)) return base;
  for (let n = 2; ; n += 1) {
    const candidate = `${base}-${n}`;
    if (!existing.some(app => app.id === candidate)) return candidate;
  }
}

// The physical split page drives the Agent-hosted proxy: adapter roles,
// priority apply/restore, proxy and DNS settings, per-process launch list and
// the live NIC counters used to verify the hotspot egress.
function SplitPageContent() {
  const { locale } = useI18n();
  const t = (zh: string, en: string) => locale === "en" ? en : zh;
  const active = usePageActive();
  const [status, setStatus] = useState<SplitStatus>();
  const [draft, setDraft] = useState<SplitConfig>();
  const [dirty, setDirty] = useState(false);
  const [pending, setPending] = useState("");
  const [error, setError] = useState("");
  const [message, setMessage] = useState("");
  const [readFailed, setReadFailed] = useState(false);
  const [appName, setAppName] = useState("");
  const [appPath, setAppPath] = useState("");
  const [appKind, setAppKind] = useState<SplitAppKind>("chromium");
  const [appIsolate, setAppIsolate] = useState(false);
  const pendingRef = useRef(false);
  const dirtyRef = useRef(false);
  const heading = useRef<HTMLHeadingElement>(null);

  dirtyRef.current = dirty;
  useEffect(() => {
    heading.current?.focus({ preventScroll: true });
  }, []);

  // A fresh snapshot replaces the draft only while it has no local edits.
  useEffect(() => {
    if (!status || dirtyRef.current) return;
    setDraft(status.config);
  }, [status]);

  const run = useCallback(async (key: string, call: () => Promise<SplitReply>, success?: string) => {
    if (pendingRef.current) return;
    pendingRef.current = true;
    setPending(key);
    setError("");
    setMessage("");
    try {
      const reply = await call();
      if (reply.status) setStatus(reply.status);
      if (reply.error) {
        setError(reply.error);
      } else {
        if (success) setMessage(success);
        if (reply.status) {
          setDraft(reply.status.config);
          setDirty(false);
        }
        if (reply.launch) {
          setMessage(t(`${reply.launch.name} 已通过本地代理启动`, `${reply.launch.name} launched through the local proxy`));
        }
      }
    } catch (reason) {
      setError(reasonText(reason));
    } finally {
      pendingRef.current = false;
      setPending("");
    }
  }, [locale]);

  useEffect(() => {
    if (!active) return;
    let alive = true;
    const stop = startSerialPoll(async () => {
      if (pendingRef.current) return;
      try {
        const reply = await appServices.split.state();
        if (!alive) return;
        if (reply.status) setStatus(reply.status);
        if (reply.error && !reply.status) setError(reply.error);
        setReadFailed(false);
      } catch {
        if (alive) setReadFailed(true);
      }
    }, 1000, { immediate: true });
    return () => {
      alive = false;
      stop();
    };
  }, [active]);

  const edit = (mutate: (next: SplitConfig) => void) => {
    setDraft(current => {
      const base = current ?? status?.config;
      if (!base) return current;
      const next = clone(base);
      mutate(next);
      return next;
    });
    setDirty(true);
    setMessage("");
  };

  const saveConfig = (config: SplitConfig, success?: string) => run("save", () => appServices.split.saveConfig(config), success ?? t("设置已保存", "Settings saved"));

  const assignRole = (role: "hotspot" | "campus", adapter: SplitAdapter) => {
    const base = clone(draft ?? status?.config);
    if (!base) return;
    if (role === "hotspot") base.hotspot_adapter = base.hotspot_adapter === adapter.id ? "" : adapter.id;
    else base.campus_adapter = base.campus_adapter === adapter.id ? "" : adapter.id;
    void saveConfig(base, role === "hotspot"
      ? t(`已把 ${adapter.name} 设为热点出口`, `${adapter.name} set as the hotspot egress`)
      : t(`已把 ${adapter.name} 设为有线出口`, `${adapter.name} set as the wired egress`));
  };

  const addApp = () => {
    const path = appPath.trim();
    if (!path) return;
    const name = appName.trim() || path.split(/[\\/]/).filter(Boolean).pop() || path;
    edit(next => {
      next.apps = [...(next.apps ?? []), { id: appSlug(appName, path, next.apps ?? []), name, path, kind: appKind, isolate_profile: appIsolate || undefined }];
    });
    setAppName("");
    setAppPath("");
    setAppIsolate(false);
    setMessage(t("已加入名单，保存设置后生效", "Added to the list. Save settings to apply."));
  };

  const removeApp = (id: string) => {
    edit(next => { next.apps = (next.apps ?? []).filter(app => app.id !== id); });
  };

  const kindLabel = (kind: SplitAppKind) => kind === "chromium" ? t("Chromium 浏览器", "Chromium browser")
    : kind === "electron" ? t("Electron 应用", "Electron app")
      : kind === "env" ? t("环境变量工具", "Environment tool") : t("自定义", "Custom");

  const kindItems = useMemo(() => ([
    { id: "chromium", label: t("Chromium 浏览器", "Chromium browser"), description: t("Chrome / Edge / Brave 等，注入代理参数并禁用 QUIC", "Chrome / Edge / Brave: proxy switches, QUIC disabled") },
    { id: "electron", label: t("Electron 应用", "Electron app"), description: t("同样使用 Chromium 启动参数", "Also uses Chromium switches") },
    { id: "env", label: t("环境变量工具", "Environment tool"), description: t("通过 HTTP(S)_PROXY 等变量走代理", "Uses HTTP(S)_PROXY environment variables") },
    { id: "custom", label: t("自定义", "Custom"), description: t("只生成基础代理参数", "Basic proxy arguments only") },
  ]), [locale]);

  const saved = status?.config;
  const current = draft ?? saved;
  const enabled = !!current;
  const busy = pending !== "";
  const running = !!status?.running;
  const paused = !!status?.paused;
  const apps = current?.apps ?? [];
  const priorityChanges = status?.priority_plan?.changes ?? [];
  const chain = status ? [
    {
      id: "priority",
      label: t("网卡优先级", "Adapter priority"),
      state: status.priority_plan_error ? "wait" : priorityChanges.length === 0 && !status.priority_plan?.disable_minimize_connections ? "ok" : status.backup ? "ok" : "todo",
      detail: status.priority_plan_error
        ? t("待选择网卡", "Waiting for adapters")
        : status.backup
          ? t("已写入并记录恢复点", "Applied with a restore point")
          : priorityChanges.length === 0 && !status.priority_plan?.disable_minimize_connections
            ? t("当前已是目标状态", "Already in the target state")
            : t("计划就绪，等待应用", "Plan ready to apply"),
    },
    {
      id: "proxy",
      label: t("本地回环代理", "Loopback proxy"),
      state: running ? "ok" : "todo",
      detail: running
        ? `${status.endpoints.socks ?? "—"} · ${status.endpoints.http ?? "—"}`
        : t("未启动", "Stopped"),
    },
    {
      id: "egress",
      label: t("热点出口绑定", "Hotspot egress"),
      state: status.hotspot_ready ? "ok" : running && !paused ? "warn" : "todo",
      detail: status.hotspot_ready
        ? t(`流量绑定到 ${status.hotspot.adapter?.name ?? status.hotspot.adapter_id}`, `Pinned to ${status.hotspot.adapter?.name ?? status.hotspot.adapter_id}`)
        : status.hotspot.problem || t("尚未选择热点网卡", "No hotspot adapter selected"),
    },
    {
      id: "apps",
      label: t("按进程分流", "Per-process split"),
      state: apps.length === 0 ? "todo" : running ? "ok" : "wait",
      detail: apps.length === 0
        ? t("名单为空，全部应用保持直连", "Empty list: every app stays direct")
        : running ? t(`${apps.length} 个应用走热点代理`, `${apps.length} apps through the hotspot proxy`) : t(`${apps.length} 个应用待启动`, `${apps.length} apps ready to launch`),
    },
  ] : [];

  const plan = status?.priority_plan;
  const planLines = plan ? [
    ...priorityChanges.map(change => t(
      `${change.adapter_name} 跃点数 ${change.from}${change.from_auto ? "（自动）" : ""} → ${change.to}`,
      `${change.adapter_name} metric ${change.from}${change.from_auto ? " (automatic)" : ""} → ${change.to}`,
    )),
    ...(plan.disable_minimize_connections ? [t("关闭“尽量减少同时连接的数目”策略", "Turn off “Minimize the number of simultaneous connections”")] : []),
  ] : [];

  const statusChip = !status ? t("读取中", "Loading")
    : running && paused ? t("已暂停（走有线直连）", "Paused (direct via wired)")
      : running && !status.hotspot_ready ? t("运行中 · 热点不可用", "Running · hotspot unavailable")
        : running ? t("分流运行中", "Split running") : t("未开启", "Off");

  return <main className="split-page" aria-label={t("物理分流", "Physical Split")}>
    <PageHeader title={t("物理分流", "Physical Split")} titleRef={heading} titleFocusable
      badge={<Chip size="sm" variant="soft" color={running ? (status?.hotspot_ready && !paused ? "success" : "warning") : "default"}>{statusChip}</Chip>}
      description={t("有线走默认路由，名单内应用经本地回环代理从手机热点发出；热点断开时名单内应用直接断网。",
        "Wired keeps the default route; listed apps leave through the hotspot via a loopback proxy, and lose connectivity when the hotspot drops.")}
      actions={<>
        <Button variant="secondary" size="sm" isIconOnly aria-label={t("刷新状态", "Refresh state")}
          isDisabled={busy} onPress={() => void run("refresh", () => appServices.split.state())}>
          <RefreshCw size={15} />
        </Button>
        <Button size="sm" variant={running ? "secondary" : "primary"} isDisabled={busy || !status}
          onPress={() => void (running
            ? run("stop", () => appServices.split.stop(), t("已停止物理分流", "Split stopped"))
            : run("start", () => appServices.split.start(), t("已开启物理分流", "Split started")))}>
          {running ? <Square size={14} /> : <Play size={14} />}
          {running ? t("停止分流", "Stop split") : t("开启分流", "Start split")}
        </Button>
        <Button size="sm" variant="secondary" isDisabled={busy || !running}
          onPress={() => void run("pause", () => appServices.split.pause(!paused),
            paused ? t("已恢复走热点代理", "Hotspot proxy resumed") : t("已暂停：名单内应用改走有线直连", "Paused: listed apps go direct via wired"))}>
          {paused ? t("恢复分流", "Resume split") : t("暂停分流", "Pause split")}
        </Button>
      </>} />

    {readFailed && !status && <Notice intent="error">
      <div className="split-notice-row">
        {t("无法读取物理分流状态，请确认后台服务正在运行。", "Split status is unavailable. Check the background service.")}
        <Button size="sm" variant="secondary" onPress={() => void run("refresh", () => appServices.split.state())}>{t("重试", "Retry")}</Button>
      </div>
    </Notice>}
    {error && <Notice intent="error"><ServiceMessage message={error} fallback={t("物理分流操作失败，请检查网卡与端口设置。", "The split operation failed. Check adapters and ports.")} /></Notice>}
    {status?.warnings?.length ? <Notice intent="warning">
      <ul className="split-warnings">{status.warnings.map(warning => <li key={warning}>{warning}</li>)}</ul>
    </Notice> : null}
    {message && <p className="split-message" role="status">{message}</p>}

    {status && <Panel className="split-chain" aria-label={t("分流链路", "Split chain")}>
      <ol>
        {chain.map((step, index) => <li key={step.id} data-step={step.id} data-state={step.state}>
          <span className="split-step-index">{index + 1}</span>
          <div><strong>{step.label}</strong><small>{step.detail}</small></div>
          <Chip size="sm" variant="soft" color={step.state === "ok" ? "success" : step.state === "warn" ? "warning" : "default"}>
            {step.state === "ok" ? t("就绪", "Ready") : step.state === "warn" ? t("需处理", "Attention") : step.state === "todo" ? t("待完成", "Pending") : t("等待", "Waiting")}
          </Chip>
        </li>)}
      </ol>
    </Panel>}

    <div className="split-columns">
      <div className="split-column">
        <Panel className="split-section" aria-label={t("网卡角色", "Adapter roles")}>
          <div className="split-section-heading">
            <h2>{t("网卡角色", "Adapter roles")}</h2>
            <small>{status ? (status.elevated ? t("管理员权限", "Administrator") : t("非管理员：可分流，不能改优先级", "Not elevated: split works, priority does not")) : ""}</small>
          </div>
          <ul className="split-adapters">
            {(status?.adapters ?? []).map(adapter => {
              const role = status?.config.hotspot_adapter === adapter.id ? "hotspot"
                : status?.config.campus_adapter === adapter.id ? "campus" : "";
              const other = role === "hotspot" ? status?.config.campus_adapter : status?.config.hotspot_adapter;
              return <li key={adapter.id} data-role={role || undefined} data-up={adapter.up}>
                <div className="split-adapter-name">
                  <strong>{adapter.name}</strong>
                  <small>
                    {[adapter.type === "wifi" ? "Wi-Fi" : adapter.type === "ethernet" ? t("以太网", "Ethernet") : adapter.type,
                      adapter.ipv4 || t("无 IPv4", "no IPv4"), t(`跃点数 ${adapter.metric}${adapter.auto_metric ? " 自动" : ""}`, `metric ${adapter.metric}${adapter.auto_metric ? " auto" : ""}`),
                      adapter.up ? t("已连接", "Connected") : t("未连接", "Disconnected")].join(" · ")}
                  </small>
                </div>
                <div className="split-adapter-actions">
                  {role === "hotspot" && <Chip size="sm" variant="soft" color="accent">{t("热点出口", "Hotspot egress")}</Chip>}
                  {role === "campus" && <Chip size="sm" variant="soft" color="success">{t("有线出口", "Wired egress")}</Chip>}
                  {adapter.virtual && <Chip size="sm" variant="soft">{t("虚拟", "Virtual")}</Chip>}
                  <Button size="sm" variant="ghost" isDisabled={busy || !enabled || adapter.id === other}
                    onPress={() => assignRole("hotspot", adapter)}>
                    {role === "hotspot" ? t("取消热点", "Clear hotspot") : t("设为热点", "Set hotspot")}
                  </Button>
                  <Button size="sm" variant="ghost" isDisabled={busy || !enabled || adapter.id === other}
                    onPress={() => assignRole("campus", adapter)}>
                    {role === "campus" ? t("取消有线", "Clear wired") : t("设为有线", "Set wired")}
                  </Button>
                </div>
              </li>;
            })}
          </ul>
          {status?.campus.problem && <p className="split-hint">{t(`有线出口：${status.campus.problem}`, `Wired egress: ${status.campus.problem}`)}</p>}
        </Panel>

        <Panel className="split-section" aria-label={t("网卡流量", "Adapter traffic")}>
          <div className="split-section-heading">
            <h2>{t("网卡流量", "Adapter traffic")}</h2>
            <small>{t("累计/实时，用于核对流量确实从热点发出", "Totals and live rates to confirm the hotspot egress")}</small>
          </div>
          <ul className="split-stats">
            {(status?.nic_stats ?? []).slice(0, 6).map(stat => <li key={stat.id} data-role={stat.role || undefined}>
              <span className="split-stat-name">
                <strong>{stat.name}</strong>
                <small>{stat.role === "hotspot" ? t("热点出口", "Hotspot egress") : stat.role === "campus" ? t("有线出口", "Wired egress") : t("其他", "Other")}</small>
              </span>
              <span className="split-stat-cell"><small>{t("下行", "Down")}</small><strong>{stat.available ? formatRate(stat.rx_rate) : "—"}</strong><small>{stat.available ? formatBytes(stat.rx_bytes) : ""}</small></span>
              <span className="split-stat-cell"><small>{t("上行", "Up")}</small><strong>{stat.available ? formatRate(stat.tx_rate) : "—"}</strong><small>{stat.available ? formatBytes(stat.tx_bytes) : ""}</small></span>
            </li>)}
          </ul>
        </Panel>

        <Panel className="split-section" aria-label={t("应用名单", "Application list")}>
          <div className="split-section-heading">
            <h2>{t("应用名单", "Application list")}</h2>
            <small>{t("名单内应用走热点代理，未列入的应用完全不受影响", "Listed apps use the hotspot proxy; everything else is untouched")}</small>
          </div>
          <ul className="split-apps">
            {apps.length === 0 && <li className="split-empty">{t("尚未添加应用。添加后点击保存设置，再点“启动”。", "No apps yet. Add one, save settings, then press Launch.")}</li>}
            {apps.map(app => <li key={app.id}>
              <div className="split-adapter-name">
                <strong>{app.name}</strong>
                <small>{kindLabel(app.kind)} · {app.path}{app.isolate_profile ? t(" · 独立配置目录", " · separate profile") : ""}</small>
              </div>
              <div className="split-adapter-actions">
                <Button size="sm" variant="secondary" isDisabled={busy || dirty || !running}
                  onPress={() => void run(`launch:${app.id}`, () => appServices.split.launch(app.id))}>
                  <Rocket size={14} />{t("启动", "Launch")}
                </Button>
                <Button size="sm" variant="ghost" isIconOnly aria-label={t(`移除 ${app.name}`, `Remove ${app.name}`)} isDisabled={busy}
                  onPress={() => removeApp(app.id)}>
                  <Trash2 size={15} />
                </Button>
              </div>
            </li>)}
          </ul>
          {dirty && apps.length > 0 && <p className="split-hint">{t("名单已修改，保存设置后才能启动应用。", "The list changed. Save settings before launching an app.")}</p>}
          <div className="split-app-form">
            <TextField value={appName} onChange={setAppName}>
              <Label>{t("显示名称（可选）", "Display name (optional)")}</Label>
              <Input placeholder={t("例如 Chrome-热点", "e.g. Chrome-Hotspot")} autoComplete="off" spellCheck={false} />
            </TextField>
            <TextField className="split-app-path" value={appPath} onChange={setAppPath}>
              <Label>{t("程序路径", "Program path")}</Label>
              <Input placeholder={t("例如 C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe", "e.g. C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe")}
                autoComplete="off" spellCheck={false} />
            </TextField>
            <Choice label={t("注入方式", "Injection")} caption={t("注入方式", "Injection")} items={kindItems} value={appKind}
              onChange={value => setAppKind(value as SplitAppKind)} selectedText={kindLabel(appKind)} />
            <Toggle label={t("使用独立浏览器配置目录", "Use a separate browser profile")} checked={appIsolate} onChange={setAppIsolate}>
              {t("独立配置目录", "Separate profile")}
            </Toggle>
            <Button size="sm" variant="secondary" isDisabled={busy || !enabled || !appPath.trim()} onPress={addApp}>
              <Plus size={14} />{t("加入名单", "Add")}
            </Button>
          </div>
        </Panel>

        <Panel className="split-section" aria-label={t("最近连接", "Recent connections")}>
          <div className="split-section-heading">
            <h2>{t("最近连接", "Recent connections")}</h2>
            <small>{status ? t(`累计 ${status.stats.total} 次，失败 ${status.stats.failed}，活动 ${status.stats.active}`, `${status.stats.total} total, ${status.stats.failed} failed, ${status.stats.active} active`) : ""}</small>
          </div>
          <div className="split-logs-wrap" role="table" aria-label={t("最近连接", "Recent connections")}>
            <div className="split-logs-head" role="row">
              <span role="columnheader">{t("时间", "Time")}</span>
              <span role="columnheader">{t("目标", "Target")}</span>
              <span role="columnheader">{t("方式", "Path")}</span>
              <span role="columnheader">{t("耗时", "Elapsed")}</span>
              <span role="columnheader">{t("流量（上/下）", "Bytes (up/down)")}</span>
            </div>
            {(status?.logs ?? []).slice(0, 20).map((entry, index) => <div key={`${entry.time}-${index}`} className="split-log-row" role="row" data-error={entry.error ? "true" : undefined}>
              <span role="cell">{new Date(entry.time).toLocaleTimeString(locale === "en" ? "en-US" : "zh-CN", { hour12: false })}</span>
              <span role="cell" className="split-log-target">{entry.proto} {entry.target}</span>
              <span role="cell">{entry.mode}{entry.error ? ` · ${entry.error}` : ""}</span>
              <span role="cell">{entry.duration_ms} ms</span>
              <span role="cell">{formatBytes(entry.bytes_up)} / {formatBytes(entry.bytes_down)}</span>
            </div>)}
            {(status?.logs ?? []).length === 0 && <div className="split-log-row split-log-empty" role="row">
              <span role="cell">{t("暂无代理连接记录。", "No proxied connections yet.")}</span>
            </div>}
          </div>
        </Panel>
      </div>

      <div className="split-column">
        <Panel className="split-section" aria-label={t("代理与 DNS 设置", "Proxy and DNS settings")}>
          <div className="split-section-heading">
            <h2>{t("代理与 DNS 设置", "Proxy and DNS settings")}</h2>
            {dirty && <Chip size="sm" variant="soft" color="warning">{t("未保存", "Unsaved")}</Chip>}
          </div>
          {current && <div className="split-form">
            <p className="split-hint">{t(`仅监听回环地址 ${current.listen_host}；上游为“直连”时流量直接绑定热点网卡发出。`, `Loopback only (${current.listen_host}); direct mode pins sockets to the hotspot adapter.`)}</p>
            <div className="split-form-row">
              <TextField value={String(current.socks_port)} onChange={value => edit(next => { next.socks_port = Number(value.replace(/\D/g, "")) || 0; })}>
                <Label>{t("SOCKS5 端口", "SOCKS5 port")}</Label>
                <Input inputMode="numeric" autoComplete="off" />
              </TextField>
              <TextField value={String(current.http_port)} onChange={value => edit(next => { next.http_port = Number(value.replace(/\D/g, "")) || 0; })}>
                <Label>{t("HTTP 端口", "HTTP port")}</Label>
                <Input inputMode="numeric" autoComplete="off" />
              </TextField>
            </div>
            <div className="split-form-row">
              <Choice label={t("上游方式", "Upstream")} caption={t("上游方式", "Upstream")} value={current.upstream.mode}
                onChange={value => edit(next => { next.upstream.mode = value as SplitConfig["upstream"]["mode"]; })}
                selectedText={current.upstream.mode === "socks5" ? t("SOCKS5 上游", "SOCKS5 upstream") : current.upstream.mode === "http" ? t("HTTP 上游", "HTTP upstream") : t("直连（绑定热点网卡）", "Direct (pinned hotspot)")}
                items={[
                  { id: "none", label: t("直连（绑定热点网卡）", "Direct (pinned hotspot)"), description: t("不依赖其他代理软件", "No other proxy app needed") },
                  { id: "socks5", label: t("SOCKS5 上游", "SOCKS5 upstream"), description: t("链到 Clash / v2rayN 等", "Chain to Clash / v2rayN") },
                  { id: "http", label: t("HTTP 上游", "HTTP upstream"), description: t("HTTP CONNECT 代理", "HTTP CONNECT proxy") },
                ]} />
              <TextField value={current.upstream.address ?? ""} isDisabled={current.upstream.mode === "none"}
                onChange={value => edit(next => { next.upstream.address = value; })}>
                <Label>{t("上游地址", "Upstream address")}</Label>
                <Input placeholder="127.0.0.1:7890" autoComplete="off" spellCheck={false} />
              </TextField>
            </div>
            {current.upstream.mode !== "none" && <div className="split-form-row">
              <TextField value={current.upstream.username ?? ""} onChange={value => edit(next => { next.upstream.username = value; })}>
                <Label>{t("上游用户名（可选）", "Upstream user (optional)")}</Label>
                <Input autoComplete="off" spellCheck={false} />
              </TextField>
              <TextField value={current.upstream.password ?? ""} onChange={value => edit(next => { next.upstream.password = value; })}>
                <Label>{t("上游密码（可选）", "Upstream password (optional)")}</Label>
                <Input type="password" autoComplete="off" spellCheck={false} />
              </TextField>
            </div>}
            <div className="split-form-row">
              <Choice label={t("DNS 模式", "DNS mode")} caption={t("DNS 模式", "DNS mode")} value={current.dns.mode}
                onChange={value => edit(next => { next.dns.mode = value as SplitConfig["dns"]["mode"]; })}
                selectedText={current.dns.mode === "static" ? t("静态 DNS", "Static DNS") : t("跟随热点网卡", "Use hotspot adapter DNS")}
                items={[
                  { id: "adapter", label: t("跟随热点网卡", "Use hotspot adapter DNS"), description: t("用热点网卡下发的 DNS，同样绑定热点发出", "Hotspot DNS servers, pinned to the hotspot") },
                  { id: "static", label: t("静态 DNS", "Static DNS"), description: t("手动填写 DNS 服务器地址", "Explicit DNS servers") },
                ]} />
              <TextField value={(current.dns.servers ?? []).join(", ")} isDisabled={current.dns.mode !== "static"}
                onChange={value => edit(next => { next.dns.servers = value.split(/[,\s]+/).map(item => item.trim()).filter(Boolean); })}>
                <Label>{t("静态 DNS 服务器", "Static DNS servers")}</Label>
                <Input placeholder="223.5.5.5, 119.29.29.29" autoComplete="off" spellCheck={false} />
              </TextField>
            </div>
            <div className="split-priority-settings">
              <Toggle label={t("自动调整网卡优先级", "Adjust adapter priority")} checked={current.priority.enabled}
                onChange={checked => edit(next => { next.priority.enabled = checked; })}>
                {t("自动调整网卡优先级", "Adjust adapter priority")}
              </Toggle>
              <div className="split-form-row">
                <TextField value={String(current.priority.campus_metric)} isDisabled={!current.priority.enabled}
                  onChange={value => edit(next => { next.priority.campus_metric = Number(value.replace(/\D/g, "")) || 0; })}>
                  <Label>{t("有线跃点数", "Wired metric")}</Label>
                  <Input inputMode="numeric" autoComplete="off" />
                </TextField>
                <TextField value={String(current.priority.hotspot_metric)} isDisabled={!current.priority.enabled}
                  onChange={value => edit(next => { next.priority.hotspot_metric = Number(value.replace(/\D/g, "")) || 0; })}>
                  <Label>{t("热点跃点数", "Hotspot metric")}</Label>
                  <Input inputMode="numeric" autoComplete="off" />
                </TextField>
              </div>
              <Toggle label={t("关闭“尽量减少同时连接的数目”", "Disable minimize simultaneous connections")}
                checked={current.priority.disable_minimize_connections} disabled={!current.priority.enabled}
                onChange={checked => edit(next => { next.priority.disable_minimize_connections = checked; })}>
                {t("关闭“尽量减少同时连接的数目”", "Disable minimize simultaneous connections")}
              </Toggle>
            </div>
            <div className="split-actions">
              <Button size="sm" isDisabled={busy || !dirty} onPress={() => void saveConfig(clone(current))}>
                {t("保存设置", "Save settings")}
              </Button>
              <Button size="sm" variant="ghost" isDisabled={busy || !dirty || !saved}
                onPress={() => { setDraft(saved); setDirty(false); setMessage(""); }}>
                {t("放弃修改", "Discard changes")}
              </Button>
            </div>
          </div>}
        </Panel>

        <Panel className="split-section" aria-label={t("网卡优先级", "Adapter priority")}>
          <div className="split-section-heading">
            <h2>{t("网卡优先级", "Adapter priority")}</h2>
            {status?.backup && <Chip size="sm" variant="soft" color="success">{t("已有恢复点", "Restore point saved")}</Chip>}
          </div>
          {status?.priority_plan_error
            ? <p className="split-hint">{status.priority_plan_error}</p>
            : planLines.length > 0
              ? <ul className="split-plan">{planLines.map(line => <li key={line}>{line}</li>)}</ul>
              : <p className="split-hint">{t("当前网卡优先级已符合目标，无需写入。", "Adapter priority already matches the target.")}</p>}
          {plan?.warnings?.length ? <ul className="split-plan split-plan-warning">{plan.warnings.map(warning => <li key={warning}>{warning}</li>)}</ul> : null}
          {status && !status.elevated && <p className="split-hint">{t("应用或恢复网卡优先级需要管理员权限；只做本地代理分流则不需要。", "Applying or restoring priority needs administrator rights; the local proxy alone does not.")}</p>}
          <div className="split-actions">
            <Button size="sm" isDisabled={busy || !status || !status.config.priority.enabled || !!status.priority_plan_error}
              onPress={() => void run("priority", () => appServices.split.applyPriority(), t("已写入网卡优先级", "Adapter priority applied"))}>
              <ShieldCheck size={14} />{t("应用优先级", "Apply priority")}
            </Button>
            <Button size="sm" variant="secondary" isDisabled={busy || !status?.backup}
              onPress={() => void run("restore", () => appServices.split.restorePriority(), t("已恢复原来的网卡设置", "Original adapter settings restored"))}>
              {t("恢复原值", "Restore")}
            </Button>
          </div>
          {status?.backup && <p className="split-hint">{t(`记录时间 ${new Date(status.backup.applied_at).toLocaleString(locale === "en" ? "en-US" : "zh-CN")}`, `Recorded ${new Date(status.backup.applied_at).toLocaleString("en-US")}`)}</p>}
        </Panel>

        <Panel className="split-section split-tip" aria-label={t("使用步骤", "How to use")}>
          <div className="split-section-heading"><h2>{t("使用步骤", "How to use")}</h2><GitFork size={16} aria-hidden="true" /></div>
          <ol className="split-steps">
            <li>{t("同时连上有线和手机热点，在上方为两张网卡分别指定角色。", "Connect wired and hotspot, then assign both roles above.")}</li>
            <li>{t("应用网卡优先级（需管理员），让系统默认走有线。", "Apply priority (administrator) so the default route stays wired.")}</li>
            <li>{t("保存设置并开启分流，本地代理只监听 127.0.0.1。", "Save, then start: the proxy listens on 127.0.0.1 only.")}</li>
            <li>{t("把需要走热点的应用加入名单并启动；其余应用照常走有线。", "Add and launch the apps that should use the hotspot; everything else stays wired.")}</li>
            <li>{t("热点断开时名单内应用会直接断网（防回退）；需要临时全部走有线可点“暂停分流”。", "If the hotspot drops, listed apps lose connectivity (no fallback); pause to use wired for everything.")}</li>
          </ol>
          <p className="split-hint">{t("游戏、语音等不读取代理设置的 UDP 流量请继续使用 HypoMux 的虚拟网卡模式。",
            "Games and voice (UDP) that ignore proxy settings still belong to HypoMux's virtual adapter mode.")}</p>
        </Panel>
      </div>
    </div>
  </main>;
}

class SplitErrorBoundary extends Component<{ children: ReactNode; title: string; retry: string }, { failed: boolean }> {
  state = { failed: false };
  static getDerivedStateFromError() {
    return { failed: true };
  }
  render() {
    if (this.state.failed) {
      return <main className="split-page" aria-label={this.props.title}>
        <Panel className="split-section">
          <div className="split-section-heading"><h2>{this.props.title}</h2></div>
          <div className="split-actions"><Button size="sm" variant="secondary" onPress={() => this.setState({ failed: false })}>{this.props.retry}</Button></div>
        </Panel>
      </main>;
    }
    return this.props.children;
  }
}

export function SplitPage() {
  const { locale } = useI18n();
  return <SplitErrorBoundary
    title={locale === "en" ? "The physical split page could not be displayed. Network settings were not changed." : "物理分流页面显示异常，未修改你的网络设置。"}
    retry={locale === "en" ? "Reload page" : "重新加载页面"}>
    <SplitPageContent />
  </SplitErrorBoundary>;
}
