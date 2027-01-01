/* HypoMux 物理分流面板 —— 无依赖原生 JS */
(function () {
  "use strict";

  var state = null;
  var pollTimer = null;
  var formLoadedKey = "";
  var snoozeFormUntil = 0;

  var $ = function (id) { return document.getElementById(id); };

  function api(path, method, body) {
    var options = { method: method || "GET", headers: {} };
    if (options.method !== "GET") {
      options.headers["X-Hypomux-Split"] = "1";
      options.headers["Content-Type"] = "application/json";
      if (body !== undefined) options.body = JSON.stringify(body);
    }
    return fetch(path, options).then(function (response) {
      return response.text().then(function (text) {
        var data = {};
        try { data = text ? JSON.parse(text) : {}; } catch (e) { data = { error: text }; }
        if (!response.ok) {
          throw new Error(data.error || ("请求失败 (" + response.status + ")"));
        }
        return data;
      });
    });
  }

  var toastTimer = null;
  function toast(message, kind) {
    var node = $("toast");
    node.textContent = message;
    node.className = "toast " + (kind || "");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(function () { node.classList.add("hidden"); }, 4200);
  }

  function escapeHtml(value) {
    return String(value == null ? "" : value)
      .replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;").replace(/'/g, "&#39;");
  }

  function fmtBytes(bytes) {
    var value = Number(bytes) || 0;
    var units = ["B", "KB", "MB", "GB", "TB"];
    var index = 0;
    while (value >= 1024 && index < units.length - 1) { value /= 1024; index++; }
    return (index === 0 ? value.toFixed(0) : value.toFixed(value >= 100 ? 0 : 1)) + " " + units[index];
  }

  function fmtRate(bytesPerSecond) {
    return fmtBytes(bytesPerSecond) + "/s";
  }

  function fmtClock(iso) {
    var date = new Date(iso);
    if (isNaN(date.getTime())) return "—";
    var pad = function (n) { return n < 10 ? "0" + n : "" + n; };
    return pad(date.getHours()) + ":" + pad(date.getMinutes()) + ":" + pad(date.getSeconds());
  }

  var modeLabels = {
    hotspot: "热点出口",
    upstream: "上游代理",
    paused: "暂停·有线",
    loopback: "本机回环"
  };

  // ---------- rendering ----------
  function render() {
    if (!state) return;
    var cfg = state.config;
    var running = state.running;
    var pill = $("global-state");
    if (running && state.paused) { pill.textContent = "已暂停"; pill.className = "pill pill-paused"; }
    else if (running) { pill.textContent = "分流运行中"; pill.className = "pill pill-running"; }
    else { pill.textContent = "未启动"; pill.className = "pill pill-idle"; }

    $("btn-start").classList.toggle("hidden", running);
    $("btn-stop").classList.toggle("hidden", !running);
    $("toggle-pause").disabled = !running;
    $("toggle-pause").checked = !!state.paused;

    $("stat-line").textContent = "累计 " + state.stats.total + " 次 · 活动 " + state.stats.active +
      " · 失败 " + state.stats.failed + " · ↑ " + fmtBytes(state.stats.bytes_up) + " ↓ " + fmtBytes(state.stats.bytes_down);

    renderChain(cfg, running);
    renderWarnings(state.warnings || []);
    renderAdapters(state);
    renderNicStats(state);
    renderApps(cfg, running);
    renderLogs(state.logs || []);
    syncSettingsForm(state);
  }

  function setStep(step, level, badge, desc) {
    var node = document.querySelector('.chain-step[data-step="' + step + '"]');
    node.classList.remove("ok", "warn", "err");
    if (level) node.classList.add(level);
    var badgeNode = node.querySelector('[data-role="badge"]');
    badgeNode.textContent = badge;
    badgeNode.className = "badge badge-" + (level || "idle");
    if (desc !== undefined) node.querySelector('[data-role="desc"]').innerHTML = desc;
  }

  function adapterLine(adapter) {
    return escapeHtml(adapter.name) + " · " + escapeHtml(adapter.ipv4 || "无 IPv4");
  }

  function renderChain(cfg, running) {
    // 步骤 1：网卡共存与优先级
    var plan = state.priority_plan || { changes: [] };
    var changes = plan.changes || [];
    var backup = state.backup;
    var p = cfg.priority;
    if (!p.enabled) {
      setStep(1, "idle", "未启用", "已关闭自动调整；请手动把有线跃点数设为小于热点（当前 有线 " + p.campus_metric + " / 热点 " + p.hotspot_metric + "），并关闭“尽量减少同时连接的数目”策略。");
    } else if (state.priority_plan_error) {
      setStep(1, "warn", "待选择", escapeHtml(state.priority_plan_error));
    } else if (changes.length === 0 && !plan.disable_minimize_connections) {
      setStep(1, "ok", backup ? "已优化" : "已符合要求", "有线网卡跃点数已小于热点网卡，默认流量优先走有线。");
    } else if (changes.length === 0) {
      setStep(1, "ok", "已优化", "跃点数：有线 " + p.campus_metric + " &lt; 热点 " + p.hotspot_metric + "；系统连接策略已关闭或无需改动。");
    } else {
      var text = changes.map(function (change) {
        return escapeHtml(change.adapter_name) + " 跃点数 " + change.from + (change.from_auto ? "(自动)" : "") + " → " + change.to;
      }).join("；");
      if (plan.disable_minimize_connections) text += "；并关闭“尽量减少同时连接的数目”策略";
      setStep(1, "warn", "可优化", text);
    }
    $("btn-priority-restore").disabled = !backup;

    // 步骤 2：热点出口绑定
    if (!state.hotspot.found || state.hotspot.problem) {
      setStep(2, "warn", "未就绪", state.hotspot.found
        ? adapterLine(state.hotspot.adapter) + " —— " + escapeHtml(state.hotspot.problem)
        : escapeHtml(state.hotspot.problem || "请先在右侧选择热点网卡"));
    } else if (cfg.upstream && cfg.upstream.mode && cfg.upstream.mode !== "none") {
      setStep(2, "ok", "链式上游", "所有名单内应用的流量经本地代理转发到 <b>" + escapeHtml(cfg.upstream.mode).toUpperCase() + " " +
        escapeHtml(cfg.upstream.address) + "</b>；请确认上游代理自身的出口也已绑定到 " + adapterLine(state.hotspot.adapter) + "。");
    } else if (!running) {
      setStep(2, "warn", "待开启", "热点网卡 " + adapterLine(state.hotspot.adapter) + " 就绪；点击右上角“开启分流”后，出站套接字将绑定到该网卡。");
    } else if (state.paused) {
      setStep(2, "warn", "已暂停", "暂停期间名单内应用改走有线默认路由；恢复后重新绑定热点网卡 " + adapterLine(state.hotspot.adapter) + "。");
    } else {
      var dnsInfo = (state.hotspot.adapter.dns || []).join(", ") || "未下发";
      setStep(2, "ok", "已绑定", "出站套接字源地址 <b>" + escapeHtml(state.hotspot.adapter.ipv4) +
        "</b>（接口索引 " + state.hotspot.adapter.if_index + "）→ 仅从 " + adapterLine(state.hotspot.adapter) +
        " 发出；热点断开时名单内应用直接断网，不回退有线。DNS：" + escapeHtml(dnsInfo));
    }

    // 步骤 3：按进程分流
    var apps = cfg.apps || [];
    if (!running) {
      setStep(3, "warn", "待开启", apps.length
        ? "名单内已有 " + apps.length + " 个应用；开启分流后通过下方“分流启动”按钮启动它们。"
        : "尚未添加应用：开启分流后，在下方“应用分流启动器”添加浏览器 / 开发工具 / AI 工具。");
    } else if (apps.length === 0) {
      setStep(3, "warn", "待添加", "本地代理已监听 <b>" + escapeHtml(state.endpoints.http || "") + "</b>，但名单为空；请在下方添加需要通过热点访问的应用。");
    } else {
      setStep(3, state.paused ? "warn" : "ok", state.paused ? "已暂停" : apps.length + " 个应用",
        "本地代理 SOCKS5 <b>" + escapeHtml(state.endpoints.socks || "") + "</b> / HTTP <b>" + escapeHtml(state.endpoints.http || "") +
        "</b>；未列入名单的应用完全不受影响，原生走有线。");
    }

    // 步骤 4：DNS
    var dnsMode = cfg.dns ? cfg.dns.mode : "adapter";
    if (cfg.upstream && cfg.upstream.mode && cfg.upstream.mode !== "none") {
      setStep(4, "ok", "远端解析", "上游代理解析域名（SOCKS5 以域名形式发出请求），本机不会为名单内应用发起 DNS 查询。");
    } else if (dnsMode === "static") {
      setStep(4, "ok", "静态 DNS", "DNS 查询发往 <b>" + escapeHtml((cfg.dns.servers || []).join(", ")) + "</b>，且套接字同样绑定热点网卡；浏览器启动时额外禁用本机 DNS。");
    } else if (state.hotspot.found && state.hotspot.adapter && (state.hotspot.adapter.dns || []).length) {
      setStep(4, "ok", "热点 DNS", "DNS 查询绑定热点网卡发往 <b>" + escapeHtml(state.hotspot.adapter.dns.join(", ")) + "</b>，不经过校园网 DNS；浏览器启动参数强制代理解析域名。");
    } else {
      setStep(4, "warn", "需配置", "热点网卡没有下发 DNS 服务器。请在右侧“DNS 模式”改为指定 DNS（如 223.5.5.5、119.29.29.29），或改用链式上游代理。");
    }

    $("chain-summary").textContent = cfg.campus_adapter || cfg.hotspot_adapter
      ? "有线优先 · 名单应用仅走热点"
      : "尚未分配网卡角色";
  }

  function renderWarnings(warnings) {
    var box = $("warnings");
    if (!warnings.length) { box.innerHTML = ""; return; }
    box.innerHTML = warnings.map(function (text) {
      return '<div class="warn-item">' + escapeHtml(text) + "</div>";
    }).join("");
  }

  var adapterTypeLabels = { ethernet: "以太网", wifi: "Wi-Fi", other: "其他" };

  function renderAdapters(status) {
    var box = $("adapter-list");
    var adapters = status.adapters || [];
    if (!adapters.length) {
      box.innerHTML = '<div class="empty">未发现网卡，请检查系统网络适配器。</div>';
      return;
    }
    box.innerHTML = adapters.map(function (adapter) {
      var isHotspot = adapter.id === status.config.hotspot_adapter;
      var isCampus = adapter.id === status.config.campus_adapter;
      var cls = "adapter" + (isHotspot ? " role-hotspot" : "") + (isCampus ? " role-campus" : "") + (adapter.up ? "" : " down");
      var badges = "";
      if (isHotspot) badges += '<span class="badge badge-hot">热点出口</span>';
      if (isCampus) badges += '<span class="badge badge-campus">有线优先</span>';
      if (adapter.virtual) badges += '<span class="badge badge-idle">虚拟</span>';
      if (!adapter.up) badges += '<span class="badge badge-idle">未连接</span>';
      var actions = "";
      actions += '<button class="btn btn-small ' + (isHotspot ? "active-role" : "btn-ghost") + '" data-action="set-hotspot" data-id="' + escapeHtml(adapter.id) + '">' +
        (isHotspot ? "✓ 热点出口" : "设为热点出口") + "</button>";
      actions += '<button class="btn btn-small ' + (isCampus ? "active-role-campus" : "btn-ghost") + '" data-action="set-campus" data-id="' + escapeHtml(adapter.id) + '">' +
        (isCampus ? "✓ 有线优先" : "设为有线网卡") + "</button>";
      return '<div class="' + cls + '">' +
        '<div class="adapter-top"><span class="adapter-name">' + escapeHtml(adapter.name) + "</span>" +
        '<span class="badge badge-idle">' + (adapterTypeLabels[adapter.type] || adapter.type) + "</span>" + badges + "</div>" +
        '<div class="adapter-desc" title="' + escapeHtml(adapter.description) + '">' + escapeHtml(adapter.description || "") + "</div>" +
        '<div class="adapter-meta">' +
          "<span>IPv4 <b>" + escapeHtml(adapter.ipv4 || "—") + (adapter.prefix ? "/" + adapter.prefix : "") + "</b></span>" +
          "<span>跃点数 <b>" + adapter.metric + (adapter.auto_metric ? " (自动)" : " (手动)") + "</b></span>" +
          "<span>DNS <b>" + escapeHtml((adapter.dns || []).join(", ") || "—") + "</b></span>" +
          (adapter.speed_mbps ? "<span>速率 <b>" + adapter.speed_mbps + " Mbps</b></span>" : "") +
        "</div>" +
        '<div class="adapter-actions">' + actions + "</div>" +
      "</div>";
    }).join("");
  }

  function renderNicStats(status) {
    var box = $("nic-stats");
    var stats = status.nic_stats || [];
    var relevant = stats.filter(function (item) { return item.role || item.available; });
    relevant.sort(function (a, b) { return roleWeight(a.role) - roleWeight(b.role); });
    if (!relevant.length) { box.innerHTML = '<div class="empty">暂无网卡流量数据。</div>'; return; }
    var peak = 1024;
    relevant.forEach(function (item) { peak = Math.max(peak, item.rx_rate, item.tx_rate); });
    box.innerHTML = relevant.map(function (item) {
      var roleBadge = item.role === "hotspot" ? '<span class="badge badge-hot">热点出口</span>'
        : item.role === "campus" ? '<span class="badge badge-campus">有线优先</span>' : "";
      var rxWidth = Math.max(2, Math.round(item.rx_rate / peak * 100));
      var txWidth = Math.max(2, Math.round(item.tx_rate / peak * 100));
      return '<div class="nic-stat">' +
        '<div class="nic-stat-head"><span class="nic-stat-name">' + escapeHtml(item.name) + roleBadge + "</span>" +
        '<span class="hint">' + (item.online ? "在线" : "离线") + "</span></div>" +
        '<div class="nic-bars">' +
          '<div><div class="nic-bar-label"><span>↓ 接收</span><b>' + fmtRate(item.rx_rate) + "</b></div>" +
          '<div class="nic-bar-track"><div class="nic-bar-fill" style="width:' + rxWidth + '%"></div></div></div>' +
          '<div><div class="nic-bar-label"><span>↑ 发送</span><b>' + fmtRate(item.tx_rate) + "</b></div>" +
          '<div class="nic-bar-track"><div class="nic-bar-fill tx" style="width:' + txWidth + '%"></div></div></div>' +
        "</div>" +
        '<div class="hint" style="margin-top:6px">累计 ↓ ' + fmtBytes(item.rx_bytes) + " · ↑ " + fmtBytes(item.tx_bytes) + "</div>" +
      "</div>";
    }).join("");
  }

  function roleWeight(role) {
    if (role === "hotspot") return 0;
    if (role === "campus") return 1;
    return 2;
  }

  var kindLabels = { chromium: "Chromium 浏览器", electron: "Electron 应用", env: "环境变量工具", custom: "自定义" };

  function renderApps(cfg, running) {
    var box = $("app-list");
    var apps = cfg.apps || [];
    if (!apps.length) {
      box.innerHTML = '<div class="empty">还没有应用。展开下方“添加应用”，把查资料用的浏览器、开发工具或 AI 工具加进来；它们通过本页启动后只走热点。</div>';
      return;
    }
    box.innerHTML = apps.map(function (app) {
      var initial = (app.name || "?").trim().slice(0, 1).toUpperCase();
      var badges = '<span class="badge badge-idle">' + (kindLabels[app.kind] || app.kind) + "</span>";
      if (app.isolate_profile && (app.kind === "chromium" || app.kind === "electron")) {
        badges += '<span class="badge badge-hot">独立配置目录</span>';
      }
      return '<div class="app-item">' +
        '<div class="app-icon">' + escapeHtml(initial) + "</div>" +
        '<div class="app-info"><div class="app-name">' + escapeHtml(app.name) + " " + badges + "</div>" +
        '<div class="app-path" title="' + escapeHtml(app.path) + '">' + escapeHtml(app.path) + "</div></div>" +
        '<div class="app-actions">' +
          '<button class="btn btn-small btn-primary" data-action="launch" data-id="' + escapeHtml(app.id) + '"' + (running ? "" : " disabled") + ">分流启动</button>" +
          '<button class="btn btn-small btn-ghost" data-action="copy" data-id="' + escapeHtml(app.id) + '">复制命令</button>' +
          '<button class="btn btn-small btn-ghost" data-action="remove-app" data-id="' + escapeHtml(app.id) + '">移除</button>' +
        "</div>" +
      "</div>";
    }).join("");
  }

  function renderLogs(logs) {
    var body = $("log-body");
    if (!logs.length) {
      body.innerHTML = '<tr><td colspan="6" class="empty">暂无连接。通过名单内的应用发起请求后，这里会显示每条连接使用了哪张网卡出口。</td></tr>';
      return;
    }
    var rows = logs.slice(0, 80).map(function (entry) {
      var mode = modeLabels[entry.mode] || entry.mode;
      var via = mode;
      if (entry.mode === "hotspot" && entry.adapter) via += " · " + entry.adapter;
      if (entry.mode === "upstream" && entry.upstream) via += " · " + entry.upstream;
      var modeClass = entry.error ? "badge-err" : entry.mode === "hotspot" ? "badge-hot"
        : entry.mode === "upstream" ? "badge-ok" : entry.mode === "paused" ? "badge-warn" : "badge-idle";
      var target = escapeHtml(entry.target || "—");
      if (entry.resolved_ip) target += '<div class="log-muted">→ ' + escapeHtml(entry.resolved_ip) + "</div>";
      if (entry.error) target += '<div class="log-err">' + escapeHtml(entry.error) + "</div>";
      return "<tr>" +
        "<td>" + fmtClock(entry.time) + "</td>" +
        "<td>" + escapeHtml(entry.proto) + "</td>" +
        '<td class="log-target">' + target + "</td>" +
        '<td><span class="badge ' + modeClass + '">' + escapeHtml(via) + "</span></td>" +
        "<td>" + entry.duration_ms + " ms</td>" +
        "<td>↑ " + fmtBytes(entry.bytes_up) + "<br>↓ " + fmtBytes(entry.bytes_down) + "</td>" +
      "</tr>";
    }).join("");
    body.innerHTML = rows;
  }

  // ---------- settings form ----------
  function configKey(cfg) {
    return JSON.stringify([
      cfg.upstream, cfg.dns, cfg.sock_port, cfg.http_port,
      cfg.priority.enabled, cfg.priority.campus_metric, cfg.priority.hotspot_metric, cfg.priority.disable_minimize_connections
    ]);
  }

  function syncSettingsForm(status) {
    var cfg = status.config;
    var key = configKey(cfg);
    var active = document.activeElement;
    var editing = active && ["INPUT", "SELECT"].indexOf(active.tagName) >= 0 && active.closest("#form-settings");
    if (editing || Date.now() < snoozeFormUntil) return;
    if (key === formLoadedKey) return;
    formLoadedKey = key;
    $("set-upstream-mode").value = cfg.upstream.mode || "none";
    $("set-upstream-addr").value = cfg.upstream.address || "";
    $("set-upstream-user").value = cfg.upstream.username || "";
    $("set-upstream-pass").value = cfg.upstream.password || "";
    $("set-dns-mode").value = cfg.dns.mode || "adapter";
    $("set-dns-servers").value = (cfg.dns.servers || []).join(", ");
    $("set-socks-port").value = cfg.sock_port;
    $("set-http-port").value = cfg.http_port;
    $("set-campus-metric").value = cfg.priority.campus_metric;
    $("set-hotspot-metric").value = cfg.priority.hotspot_metric;
    $("set-disable-minimize").checked = !!cfg.priority.disable_minimize_connections;
    $("set-priority-enabled").checked = !!cfg.priority.enabled;
    $("elevated-hint").textContent = status.elevated ? "管理员权限：已获取" : "管理员权限：未获取（写入系统设置会失败）";
    $("elevated-hint").className = "hint " + (status.elevated ? "hint-ok" : "hint-warn");
  }

  // ---------- actions ----------
  function saveConfig(mutator, okMessage) {
    if (!state) return Promise.resolve();
    var next = JSON.parse(JSON.stringify(state.config));
    mutator(next);
    return api("/api/config", "POST", next).then(function (result) {
      if (result.status) { state = result.status; render(); }
      if (result.warning) toast(result.warning, "err");
      else if (okMessage) toast(okMessage, "ok");
    }).catch(function (error) { toast(error.message, "err"); });
  }

  function bindEvents() {
    $("btn-start").addEventListener("click", function () {
      api("/api/server/start", "POST").then(function () { toast("本地代理已启动", "ok"); refresh(); })
        .catch(function (error) { toast(error.message, "err"); });
    });
    $("btn-stop").addEventListener("click", function () {
      api("/api/server/stop", "POST").then(function () { toast("本地代理已停止，已在运行的应用将无法联网", "ok"); refresh(); })
        .catch(function (error) { toast(error.message, "err"); });
    });
    $("btn-refresh").addEventListener("click", function () { refresh(); toast("已刷新网卡列表", "ok"); });
    $("toggle-pause").addEventListener("change", function (event) {
      api("/api/pause", "POST", { paused: event.target.checked }).then(function () {
        toast(event.target.checked ? "已暂停分流：名单内应用临时改走有线" : "已恢复分流：名单内应用重新只走热点", "ok");
        refresh();
      }).catch(function (error) { toast(error.message, "err"); });
    });
    $("btn-priority-apply").addEventListener("click", function () {
      api("/api/priority/apply", "POST").then(function (result) {
        var changes = (result.plan && result.plan.changes) || [];
        toast(changes.length ? "网卡优先级已调整并保存恢复记录" : "网卡优先级已符合要求", "ok");
        refresh();
      }).catch(function (error) { toast(error.message, "err"); });
    });
    $("btn-priority-restore").addEventListener("click", function () {
      api("/api/priority/restore", "POST").then(function () { toast("已恢复优化前的跃点数与连接策略", "ok"); refresh(); })
        .catch(function (error) { toast(error.message, "err"); });
    });

    $("adapter-list").addEventListener("click", function (event) {
      var button = event.target.closest("button[data-action]");
      if (!button) return;
      var id = button.getAttribute("data-id");
      if (button.getAttribute("data-action") === "set-hotspot") {
        saveConfig(function (cfg) { cfg.hotspot_adapter = id; }, "已设为热点出口");
      } else if (button.getAttribute("data-action") === "set-campus") {
        saveConfig(function (cfg) { cfg.campus_adapter = id; }, "已设为有线优先网卡");
      }
    });

    $("app-list").addEventListener("click", function (event) {
      var button = event.target.closest("button[data-action]");
      if (!button) return;
      var id = button.getAttribute("data-id");
      var action = button.getAttribute("data-action");
      if (action === "launch") {
        button.disabled = true;
        api("/api/launch/" + encodeURIComponent(id), "POST").then(function (result) {
          toast("已启动：" + result.spec.name, "ok");
        }).catch(function (error) {
          toast(error.message, "err");
          button.disabled = false;
        });
      } else if (action === "copy") {
        api("/api/launch/" + encodeURIComponent(id), "GET").then(function (spec) {
          var text = spec.summary;
          if (navigator.clipboard && navigator.clipboard.writeText) {
            navigator.clipboard.writeText(text).then(function () { toast("已复制启动命令", "ok"); })
              .catch(function () { window.prompt("复制以下命令：", text); });
          } else {
            window.prompt("复制以下命令：", text);
          }
        }).catch(function (error) { toast(error.message, "err"); });
      } else if (action === "remove-app") {
        saveConfig(function (cfg) {
          cfg.apps = (cfg.apps || []).filter(function (app) { return app.id !== id; });
        }, "已从名单移除");
      }
    });

    $("form-app").addEventListener("submit", function (event) {
      event.preventDefault();
      var path = $("app-path").value.trim();
      if (!path) { toast("请填写程序路径", "err"); return; }
      var args = $("app-args").value.trim();
      var bypass = $("app-bypass").value.split(/[,，]/).map(function (s) { return s.trim(); }).filter(Boolean);
      var rule = {
        id: "app-" + Date.now().toString(36),
        name: $("app-name").value.trim(),
        path: path,
        kind: $("app-kind").value,
        args: args ? args.split(/\s+/) : [],
        isolate_profile: $("app-isolate").checked,
        bypass: bypass
      };
      saveConfig(function (cfg) {
        cfg.apps = cfg.apps || [];
        cfg.apps.push(rule);
      }, "已添加到分流名单").then(function () {
        $("app-name").value = ""; $("app-path").value = ""; $("app-args").value = ""; $("app-bypass").value = "";
        $("app-kind").value = ""; $("app-isolate").checked = true;
      });
    });

    $("form-settings").addEventListener("submit", function (event) {
      event.preventDefault();
      snoozeFormUntil = Date.now() + 2500;
      var servers = $("set-dns-servers").value.split(/[,，\s]+/).map(function (s) { return s.trim(); }).filter(Boolean);
      saveConfig(function (cfg) {
        cfg.upstream = {
          mode: $("set-upstream-mode").value,
          address: $("set-upstream-addr").value.trim(),
          username: $("set-upstream-user").value.trim(),
          password: $("set-upstream-pass").value
        };
        cfg.dns = { mode: $("set-dns-mode").value, servers: servers };
        cfg.sock_port = parseInt($("set-socks-port").value, 10) || 0;
        cfg.http_port = parseInt($("set-http-port").value, 10) || 0;
        cfg.priority.campus_metric = parseInt($("set-campus-metric").value, 10) || 0;
        cfg.priority.hotspot_metric = parseInt($("set-hotspot-metric").value, 10) || 0;
        cfg.priority.disable_minimize_connections = $("set-disable-minimize").checked;
        cfg.priority.enabled = $("set-priority-enabled").checked;
      }, "设置已保存").then(function () {
        formLoadedKey = "";
        snoozeFormUntil = 0;
      });
    });
  }

  // ---------- polling ----------
  function refresh() {
    return api("/api/state", "GET").then(function (data) {
      state = data;
      render();
    }).catch(function (error) {
      var pill = $("global-state");
      pill.textContent = "面板已断开";
      pill.className = "pill pill-idle";
    });
  }

  function boot() {
    bindEvents();
    refresh();
    pollTimer = setInterval(refresh, 1000);
    window.addEventListener("beforeunload", function () { clearInterval(pollTimer); });
  }

  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", boot);
  else boot();
})();
