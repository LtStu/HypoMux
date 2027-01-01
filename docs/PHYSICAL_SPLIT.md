# 物理分流（hypomux-split）

`hypomux-split` 是 HypoMux 引擎模块内的独立组件，用于「有线校园网 + 手机热点」这类双网卡场景下的**按进程物理分流**。它不创建虚拟网卡、不改系统代理、不接管默认路由，只在本机回环地址上监听 SOCKS5 / HTTP 代理端口，并把需要走热点的应用显式指向该端口。

与 HypoMux 原版的 TUN 聚合模式互不替代：

| 场景 | 推荐模式 |
| --- | --- |
| 游戏、语音、会议等不读代理设置的 UDP 流量 | HypoMux 虚拟网卡（TUN） |
| 浏览器、下载器、开发工具等可配置或可注入代理设置的 TCP 应用 | `hypomux-split` 物理分流 |

## 链路组成

1. **双网卡同时在线**　有线网卡与手机热点同时连接。`hypomux-split` 通过 `HKLM\SOFTWARE\Policies\Microsoft\Windows\WcmSvc\GroupPolicy` 下的 `fMinimizeConnections=0` 关闭「尽量减少同时连接的数目」策略，并把有线网卡的接口跃点数调到小于无线网卡，使系统默认路由落在有线网上。
2. **本地回环代理**　仅在 `127.0.0.1` 上监听 SOCKS5 与 HTTP 端口。出站套接字通过 `netbind.Interface`（`IP_UNICAST_IF`）与源地址绑定到**热点网卡**，因此该代理产生的所有连接在物理层从热点发出，与系统默认路由无关。
3. **按进程分流**　每个应用规则声明走「热点代理」还是「直连（有线）」。走代理的应用由 `hypomux-split` 注入启动参数（Chromium/Electron 注入 `--proxy-server`、`--proxy-bypass-list`、`--host-resolver-rules`、`--disable-quic`、`--disable-features=DnsOverHttps`，可选独立 `--user-data-dir`；通用工具注入大小写 `HTTP(S)_PROXY` / `ALL_PROXY` / `NO_PROXY`），未列入名单的应用不感知代理，继续走有线。
4. **DNS 防泄漏**　直连模式时，域名由内置解析器解析，查询套接字同样绑定热点网卡，避免走有线网的 DNS；上游代理模式时域名交给上游远程解析（SOCKS5 域名地址 / HTTP CONNECT），本机不做解析。

## 断网保护与暂停

- **断网保护（kill switch）**　热点网卡不可用（未连接、无 IPv4、`Pinner` 未就绪）时，代理直接拒绝连接，SOCKS5 返回 `0x03`（网络不可达），不会回退到默认路由。名单内的应用因此直接断网，而不是悄悄走有线网。
- **暂停**　暂停后代理进入暂停模式，名单内应用的连接改走系统默认路由（即有线直连），面板状态与日志会标注 `paused`。恢复后重新绑定热点网卡。
- **出口优先级**　`paused` → 回环目标直连 → 上游代理（`socks5://` / `http://`，支持 Basic 认证）→ 热点直连。任何情况下都不会在热点不可用时静默改用默认路由。

## 使用

```powershell
# 自检：列出网卡、角色、优先级计划、本地代理与警告
hypomux-split.exe --check

# 启动：拉起本地代理与 Web 面板（默认 127.0.0.1:7788），并打开浏览器
hypomux-split.exe --open

# 只跑命令行代理，不开面板
hypomux-split.exe --no-web --no-start
```

配置文件默认位于 `%AppData%\HypoMuxSplit\config.json`（可用 `--config` 指定），保存时按 0600 原子写入。面板默认地址 `127.0.0.1:7788`（`--web` 可改）。

### 面板操作顺序

1. 在「网卡角色」中把有线网卡设为有线出口、把手机热点设为热点出口。
2. 确认「网卡优先级」生成计划后点击应用（写入跃点数与连接策略，需要**管理员权限**；失败会自动回滚，应用前会备份原值，可在面板恢复）。
3. 在「代理与 DNS」中确认本地端口、上游方式与 DNS，保存后启动本地代理。
4. 在「应用启动器」中添加入口（应用 ID、程序路径、参数、可选独立 profile 目录），点击启动即按代理注入运行。
5. 面板下方实时显示两张网卡的计数器与速率，用于核对流量确实从各自网卡发出。

## 本地面板安全

- 仅接受来自回环地址的连接与请求。
- 写操作要求请求头 `X-Hypomux-Split: 1`，避免跨站表单提交；路径中包含 `..` 的请求直接拒绝。
- 页面带 CSP 限制，仅允许同源资源与内联样式脚本。

## 主要配置字段

| 字段 | 说明 |
| --- | --- |
| `hotspotAdapter` / `campusAdapter` | 热点出口与有线出口的网卡标识（适配器 ID 或名称） |
| `listenHost` / `socksPort` / `httpPort` | 本地监听地址与端口，端口为 0 时自动分配 |
| `upstream` | 可选上游代理；为空表示直连绑定热点网卡 |
| `dns.servers` | 直连模式下绑定热点网卡查询的上游 DNS |
| `priority` | 是否由本工具接管跃点数与连接策略，以及有线/无线的目标跃点数 |
| `apps[]` | 按进程规则：`id`、`name`、`kind`（`proxy` / `direct` / `env`）、`path`、`args`、`profile` 等 |
| `paused` | 暂停开关 |

## 验证记录

已执行并通过：

- `go test ./internal/split/ -count=1`（含配置校验、启动参数注入、优先级计划与失败回滚、DNS UDP/TCP 回退、SOCKS5/HTTP 代理、上游认证与远程解析、断网保护、暂停模式、服务生命周期、面板接口与写操作校验）。
- `go build ./internal/split/ ./cmd/hypomux-split/` 与本机 `--check` 网卡枚举。

未在真实双网卡环境实机验证（需管理员权限与真实热点）：

- 跃点数写入、`fMinimizeConnections` 策略写入及其回滚恢复；
- 热点网卡绑定的真实出口与两张网卡计数器的流量核对；
- 面板在浏览器中的交互回归。

## 开源协议

本组件随仓库整体以 AGPL-3.0 发布，属于 HypoMux 的派生修改，保留原始版权与协议声明。
