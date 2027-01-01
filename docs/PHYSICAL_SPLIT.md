# 物理分流（HypoMux Split）

物理分流用于「有线校园网 + 手机热点」这类双网卡场景下的**按进程分流**。它不创建虚拟网卡、不改系统代理、不接管默认路由，只在本机回环地址上监听 SOCKS5 / HTTP 代理端口，并把需要走热点的应用显式指向该端口。

该功能集成在 HypoMux 桌面端：侧边栏「流量管理 → 物理分流」（快捷键 `Ctrl+9`）打开独立页面，由后台 Agent 持有配置、恢复记录与本地代理。

与 HypoMux 原版的 TUN 聚合模式互不替代：

| 场景 | 推荐模式 |
| --- | --- |
| 游戏、语音、会议等不读代理设置的 UDP 流量 | HypoMux 虚拟网卡（TUN） |
| 浏览器、下载器、开发工具等可配置或可注入代理设置的 TCP 应用 | 物理分流（split） |

## 链路组成

1. **双网卡同时在线**　有线网卡与手机热点同时连接。通过 `HKLM\SOFTWARE\Policies\Microsoft\Windows\WcmSvc\GroupPolicy` 下的 `fMinimizeConnections=0` 关闭「尽量减少同时连接的数目」策略，并把有线网卡的接口跃点数调到小于无线网卡，使系统默认路由落在有线网上。
2. **本地回环代理**　仅在 `127.0.0.1` 上监听 SOCKS5 与 HTTP 端口。出站套接字通过 `IP_UNICAST_IF` 与源地址绑定到**热点网卡**，因此该代理产生的所有连接在物理层从热点发出，与系统默认路由无关。
3. **按进程分流**　名单内应用由本工具注入启动参数或环境变量后启动（Chromium/Electron 注入 `--proxy-server`、`--proxy-bypass-list`、`--host-resolver-rules`、`--disable-quic`、`--disable-features=DnsOverHttps`，可选独立 `--user-data-dir`；`env` 类工具注入大小写 `HTTP(S)_PROXY` / `ALL_PROXY` / `NO_PROXY`），未列入名单的应用不感知代理，继续走有线。
4. **DNS 防泄漏**　直连模式时，域名由内置解析器解析，查询套接字同样绑定热点网卡，避免走有线网的 DNS；上游代理模式时域名交给上游远程解析（SOCKS5 域名地址 / HTTP CONNECT），本机不做解析。

## 断网保护与暂停

- **断网保护（kill switch）**　热点网卡不可用（未连接、无 IPv4、`Pinner` 未就绪）时，代理直接拒绝连接，SOCKS5 返回 `0x03`（网络不可达），不会回退到默认路由。名单内的应用因此直接断网，而不是悄悄走有线网。界面会显示「运行中 · 热点不可用」并给出警告。
- **暂停**　暂停后代理进入暂停模式，名单内应用的连接改走系统默认路由（即有线直连），状态与日志标注暂停。恢复后重新绑定热点网卡。
- **出口优先级**　`paused` → 回环目标直连 → 上游代理（`socks5://` / `http://`，支持 Basic 认证）→ 热点直连。任何情况下都不会在热点不可用时静默改用默认路由。

## 在 HypoMux 应用内使用

1. 打开侧边栏「物理分流」。
2. 在「网卡角色」里把有线网卡设为**有线出口**、把手机热点设为**热点出口**。每张卡会显示类型、IPv4、当前跃点数与连接状态，虚拟网卡有单独标记。
3. 在「网卡优先级」确认计划（例如 `以太网 25（自动） → 10`、`WLAN 25（自动） → 60`、关闭「尽量减少同时连接的数目」），点击**应用优先级**。写入需要管理员权限（Agent 以管理员运行时可直接写入；否则会提示）；失败自动回滚，应用前会保存恢复点，可随时**恢复原值**。
4. 在「代理与 DNS 设置」核对本地端口（默认 SOCKS5 `10800`、HTTP `10801`）、上游方式与 DNS 模式，点击**保存设置**。
5. 点击页头**开启分流**，本地代理只监听回环地址；需要临时全部走有线时点**暂停分流**。
6. 在「应用名单」填写显示名称与程序路径、选择注入方式（Chromium 浏览器 / Electron 应用 / 环境变量工具 / 自定义）、可选的独立配置目录，点**加入名单**后再**保存设置**，然后对应用点**启动**。名单修改未保存前不能启动。
7. 页面实时显示两张网卡的速率与累计流量、最近代理连接日志，用于核对流量确实从热点发出。

页面数据来自 Agent 的 `split.*` 控制方法（见 [后台控制协议](../../protocol/control/README.md#物理分流)），随页面激活每秒读取一次状态；离开页面后只保留后台代理，不再轮询。

## 主要配置字段

| 字段 | 说明 |
| --- | --- |
| `hotspot_adapter` / `campus_adapter` | 热点出口与有线出口的网卡标识（适配器 ID 或名称） |
| `listen_host` / `socks_port` / `http_port` | 本地监听地址与端口；监听地址必须是回环地址 |
| `upstream` | `mode` 为 `none`（直连绑定热点网卡）、`socks5` 或 `http`，含 `address`、可选 `username` / `password` |
| `dns` | `mode` 为 `adapter`（跟随热点网卡）或 `static`（`servers` 列表）；均绑定热点网卡查询 |
| `priority` | `enabled`、`campus_metric`、`hotspot_metric`、`disable_minimize_connections` |
| `apps[]` | 按进程规则：`id`、`name`、`path`、`kind`（`chromium` / `electron` / `env` / `custom`）、可选 `args`、`env`、`isolate_profile`、`bypass`、`working_dir` |
| `paused` | 暂停开关 |

## 验证记录

已执行并通过：

- `go test ./internal/split/ -count=1`（配置校验、启动参数注入、优先级计划与失败回滚、DNS UDP/TCP 回退、SOCKS5/HTTP 代理、上游认证与远程解析、断网保护、暂停模式、服务生命周期）。
- `go test ./internal/agent/ -run TestSplit`（Agent 内 `split.*` 仅桌面角色可用、缺进程身份与未绑定后台被拒、配置位置与校验、代理启停与暂停、未开启分流时拒绝启动应用）。
- `go build ./internal/split/ ./internal/agent/` 与桌面主程序 `go build ./cmd/hypomux-ui`。
- 前端 `SplitPage` 单元测试（渲染链路与流量、启停/暂停/优先级操作、网卡角色保存、添加应用后保存并启动、错误提示）。

未在真实双网卡环境实机验证（需管理员权限与真实热点）：

- 跃点数写入、`fMinimizeConnections` 策略写入及其回滚恢复；
- 热点网卡绑定的真实出口与两张网卡计数器的流量核对；
- 真实桌面窗口中的页面交互（已完成 `cmd/hypomux-ui` 编译与前端构建，未启动实机窗口点击验证）。

## 开源协议

本组件随仓库整体以 AGPL-3.0 发布，属于 HypoMux 的派生修改，保留原始版权与协议声明。
