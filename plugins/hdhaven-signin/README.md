# 栖影自动签到（HDHavenSignIn）

MoviePilot Neo binary 插件，版本 `1.2.13`。最低宿主：Neo `1.0.16+`（`net:fetch` 权限自 v1.0.16 起可用）。

栖影 HDHaven（<https://hdhaven.com>）每日自动签到插件：使用浏览器会话 Cookie 鉴权，支持普通签到 / 赌狗签到、失败自动重试、结果通知、账号信息与签到记录展示。

### 1.2.10 数据统计页默认首屏

- 页签顺序调整为「数据统计 / 配置 / 运行记录」，打开插件默认展示数据统计页；仍支持通过 `#config` / `#history` 定位。

### 1.2.11 宿主 v1.0.17 / 最新 main 审计修订

- **onlyonce 与宿主收敛 Init（Issue #563 同源交互）**：宿主 `SavePluginConfigWithCondition` 在 Init 飞行期间检测到插件回写 `onlyonce=false` 后会立即再次调用 Init 收敛运行态（该 Init 调用默认超时 30s）。此前一次性签到 goroutine 会抢先占住 `runMu`，第二次 Init 需等待整次签到（签到 20s + 账号刷新 20s + 通知 15s，叠加 KV 落盘最坏约 70s），可能导致宿主保存配置报错。现改为：Init 复位 `onlyonce` 并 `ConfigSave` 成功后，一次性任务先等待紧随其后的收敛 Init（由第二次 Init 在持有 `runMu` 后放行；最多等待 `onceConvergeGrace=2s`）再执行；无收敛 Init 时超时后照常执行；已有待执行任务时不重复排队。`ConfigSave` 失败仍不启动任务并把内存开关恢复为 `true`。
- **残余限制**：若在手动/定时 `/run` 正在执行时通过宿主管理 API（非 iframe）热更新配置，Init 仍需等待 `runMu` 释放，最坏约 70s、可能超过宿主 30s 的 Init 预算并返回保存失败；iframe 保存走 `/config` 代理不触发 Init，不受影响。该限制需宿主侧提供 Init 原因/修订或放宽预算（与 #563 一并评估；已提交宿主 Issue [#569](https://github.com/4Nest/moviepilot-neo-go/issues/569)），本轮仅消除 onlyonce 自身造成的收敛竞争。
- **Cron 校验对齐宿主严格 Vixie**：`isValidCronExpr` 改为直接复用 `pluginsdk.ValidateCronExpr`（宿主 v1.0.17 / PR #554 单一实现），接受 `jan..dec` / `sun..sat` 名称、`sat-sun` 等范围与 `dow 0/7=周日`，拒绝超字段跨度步长（如 `*/60` 分、`*/24` 时、`*/31` 日、`*/12` 月、`*/7` 周、`1-5/9`）、名称/数字混用（如 `mon-5`）、`+1`、`7/2` 等宿主会拒绝的写法，避免“保存成功但宿主 Init 拒收/跳过”或反向误拒合法表达式。错误提示与 UI hint 同步更新。
- **动作超时**：`/recheck` 到点重试最坏约 55s 网络（签到 20s + 账号刷新 20s + 通知 15s），叠加两次 KV 落盘（每次上限 8s）最坏约 70s，超过宿主默认 60s；manifest 与内置清单新增 `action_routes`（`/recheck`，`timeout_seconds: 120`，`min_role: admin`）。`/run`、`/refresh` 已在宿主内置 10m 长动作白名单，不重复声明。iframe 的 `/run` 120s、`/refresh` 60s、`/config` 60s 桥接等待可覆盖各自最坏耗时（`/run` 最坏约 70s、`/refresh` 单次 20s、`/config` 仅本地保存）。
- **NetFetch 新能力核对（不改）**：栖影接口仅用 GET/POST，不需要 `PUT`；保持默认跟随重定向（`http://` 站点地址可平滑跳转 HTTPS）；Cloudflare 校验仍按 HTML 特征识别（`isHTMLBody`），未使用 `CF-Ray` 等诊断头；响应体远小于 8MiB 上限，超限时按网络类错误进入重试判定。`follow_redirects=false`、诊断响应头与 8MiB 上限对当前流程无影响。
- **通知与 Bridge**：结果通知 `MType="站点"` 与宿主 v1.0.17 分类集一致（默认仅通知管理员，属宿主 Fail-Closed 策略，见文末说明）；Bridge v2/v1 自动协商与宿主 `bridge.js` 一致，无改动。
- **宿主 main `5184758e83`（PR #564/#565）复核**：`#560`（qB 全量 trackers）与 `#561`（`download.added` `genre_ids` 三态）均不涉及本插件（不消费下载器快照 trackers，也不订阅 `download.added`）；`#562`（下载标题回退）与 `#563`（Init 收敛重发）仍 open，本插件只once 闸门即针对 `#563` 的收敛二次 Init 交互，不依赖宿主修复。
- **最低宿主**：保持 `1.0.16`；`action_routes` 仅在宿主 v1.0.17+ 生效，旧宿主按默认 60s/内置规则处理。若后续统一提升最低宿主，可同步清理该兼容说明。

### 1.2.9 错误分类与初始化 fail-closed

- 宿主安全策略拒绝优先于权限拒绝识别；权限/策略错误不再进入自动重试队列，也不会被误提示开启代理（仅真实网络错误追加代理建议）。
- KV 读取失败时 Init 回滚并失败，避免新配置沿用旧账号状态；一次性开关 ConfigSave 失败时不启动任务并恢复内存开关。
- 状态、账号与站点指纹在同一把锁下取快照后持久化，避免账号切换时混写旧状态与新指纹。

### 1.2.8 宿主契约与逻辑审计修复

- 完成源码、上游 V3 与宿主 main 契约审计；修复状态持久化、能力探测、错误处理与下一版本兼容问题，保持原有业务逻辑不变。

## 功能

- **每日定时签到**：按 5 段 Vixie Cron（默认 `30 8 * * *`，每天 08:30；支持 `jan..dec` / `sun..sat` 缩写与 `0/7=周日`）自动执行
- **两种签到模式**：
  - `normal` 普通签到：稳定获得积分
  - `gambler` 赌狗签到：有几率暴击多倍积分，也有几率扣积分（`POST /api/account/checkin/gamble`）
- **会话 Cookie 鉴权**：浏览器登录栖影后复制请求头 Cookie（含 `hdh_session=...`）到插件配置；不使用账号密码，不尝试自动登录/过人机验证
- **失败自动重试**：签到失败（非会话失效/环境校验类）按「重试次数 + 重试间隔」进入重试队列，由 `*/10 * * * *` 检查任务到点重试；每日首次失败重新获得重试次数。跨午夜的重试任务在计划时间 24 小时内保留并继续执行；插件禁用态不会承诺/安排无法运行的自动重试
- **防重复签到**：当日已有成功/已签到记录时跳过，不再请求签到接口；接口返回 409 或「已签到」文案也按已签到处理；「立即签到一次」命中跳过时也会写入运行记录，后台轮询能给出完成反馈
- **账号切换隔离**：更换会话 Cookie 或站点地址时，自动清空旧账号缓存、签到历史、运行记录与待重试任务并递增账号代际；在途旧账号签到/刷新响应返回后会被丢弃；iframe 保存、宿主管理 API 热更新与重启恢复均按 Cookie SHA-256 指纹识别切换
- **结果通知**：通过宿主 `notify:send` 推送签到成功/失败结果（分类「站点」）
- **账号信息与签到记录**：hybrid iframe 配置页提供 KPI、账号卡片（昵称、等级/VIP、积分、保号期限、上次签到）、签到记录表与运行记录表
- **数据统计页**：独立「数据统计」页签（默认首屏），单屏仪表盘布局（按宿主 `--mp-panel-available-height` 自动铺满可用高度，无需纵向滚动），展示累计签到天数、当前/最长连续签到、成功率、累计积分收益、平均收益、失败重试等指标卡；近 30 天签到日历（签到/失败/漏签）、近 30 天积分收益柱状图、签到模式与触发方式分布、月度统计表
- **复用宿主代理**：经宿主 `net/fetch` 代发请求（`use_proxy` 默认开启）；宿主直连栖影可能被 Cloudflare 拦截，走宿主全局代理可正常访问
- **类浏览器请求头**：自动附加 `sec-ch-ua` / `sec-fetch-*` / `Referer` / `Origin` 等站点校验所需请求头，避免 `BROWSER_REQUIRED`
- **声明式回退界面**：`ui:esm` 未授权时宿主回退到声明式表单，表单区块声明 `data_action=/config` 回填当前配置，避免保存时把 Cookie 等字段重置

## 配置项

| 键 | 类型 | 默认 | 说明 |
| --- | --- | --- | --- |
| `enabled` | boolean | `false` | 启用定时签到（总开关，同时控制 cron 与侧栏入口） |
| `notify` | boolean | `true` | 签到成功/失败时发送宿主通知 |
| `use_proxy` | boolean | `true` | 通过宿主全局代理访问栖影（Cloudflare 场景建议开启） |
| `onlyonce` | boolean | `false` | 保存后立即签到一次（一次性，自动复位） |
| `server` | text | `https://hdhaven.com` | 站点地址（仅 http/https，禁止查询参数/锚点） |
| `cookie` | password | 空 | 会话 Cookie，浏览器登录后从请求头复制（含 `hdh_session=...`）。保存只修剪首尾空白/换行，不清洗内部 `;`、`=` 或空格；已保存 Cookie 默认只显示 8 个掩码点并显示真实字符数，点击「查看明文」可主动核对完整值（请勿在共享屏幕时查看）；未修改时保存不会覆盖原值，清空后保存才删除 |
| `mode` | select | `normal` | `normal` 普通签到 / `gambler` 赌狗签到 |
| `cron` | text | `30 8 * * *` | 每日签到 Cron（合法 5 段 Vixie：支持 `*`、列表、范围、步长及 `jan..dec` / `sun..sat` 缩写；步长不得超过字段跨度）；留空关闭定时签到 |
| `retry_count` | number | `1` | 失败重试次数（0~5，0 = 不重试） |
| `retry_interval_hours` | number | `2` | 失败后重试间隔小时数（1~24） |
| `history_days` | number | `30` | 签到记录保留天数（1~365） |

> 旧配置中残留的未声明键在解析时被忽略；非法值在启动时回退默认值并记录告警，在保存配置时直接拒绝并提示原因。

## 动作接口

| 动作 | 方法 | 说明 |
| --- | --- | --- |
| `/state` | GET | 面板状态（KPI、账号、今日状态、重试队列、配置字段、签到记录、运行记录、数据统计） |
| `/config` | GET / POST | 读取 / 保存配置（POST 仅覆盖提交的字段） |
| `/run` | POST | 立即签到（手动；宿主内置 10m 长动作兜底） |
| `/recheck` | POST | 检查失败重试队列（到点则重试；manifest 声明 120s 动作超时，admin） |
| `/refresh` | POST | 仅刷新账号信息（GET `/api/auth/me`），不签到（宿主内置 10m 长动作兜底） |
| `/clear` | POST | 清空签到记录、运行记录与重试队列 |
| `/ping` | GET | 探活 |

## 定时任务

| Job ID | 默认 Cron | 动作 | 说明 |
| --- | --- | --- | --- |
| `HDHavenSignInJob` | `30 8 * * *`（跟随配置 `cron`） | `/run` | 每日签到 |
| `HDHavenSignInRetryJob` | `*/10 * * * *` | `/recheck` | 失败重试队列检查 |

插件禁用时返回空 cron 切片显式清空动态任务；`cron` 留空时仅保留重试检查任务。

## 权限

`kv:read`、`kv:write`、`config:read`、`config:write`、`notify:send`、`net:fetch`、`ui:esm`

- `net:fetch`：宿主公网 HTTP 代发（Neo v1.0.16+）。
- `notify:send`：签到结果通知（`/host/v1/notify/send`）。
- `ui:esm`：hybrid iframe 自定义配置页。

## 栖影接口

站点为 Next.js 前端 + JSON REST API，本插件调用：

| 接口 | 方法 | 用途 |
| --- | --- | --- |
| `/api/auth/me` | GET | 账号信息（昵称、积分、等级、VIP、保号期限、今日签到状态） |
| `/api/account/checkin` | POST | 普通签到 |
| `/api/account/checkin/gamble` | POST | 赌狗签到 |

错误分类与处理：

| 响应 | 提示 | 是否重试 |
| --- | --- | --- |
| `401` | 会话失效，重新复制 Cookie | 否 |
| `403 BROWSER_REQUIRED` | 网页接口限制程序访问（提示查看站点 OPENAPI 授权） | 否 |
| `403 SESSION_VERIFY_REQUIRED` | 出口环境变化，需浏览器访问 `/verify-session` 后更新 Cookie | 否 |
| `403` + Cloudflare HTML | 被 Cloudflare 拦截，检查宿主代理 / `use_proxy` | 是（瞬时） |
| `429` | 请求过于频繁 | 是（瞬时） |
| `409` / 已签到文案 | 今日已签到（视作成功） | — |
| `5xx` / 网络错误 | 服务异常/网络错误 | 是（瞬时） |

## 如何获取会话 Cookie

1. 浏览器登录栖影 <https://hdhaven.com>。
2. 打开开发者工具 → Network（网络）→ 任意 `hdhaven.com` 请求 → 请求头 → 复制 `Cookie` 整行（至少包含 `hdh_session=...`）。
3. 打开 Neo 插件「栖影自动签到」→ 配置 → 粘贴到「会话 Cookie」→ 保存。保存后输入框默认只显示掩码，并提示「当前已保存 N 个字符」；需要核对完整内容时点击「查看明文」，用后请及时点「隐藏明文」。粘贴新 Cookie 可替换，清空后保存可删除。
4. 点击「刷新账号」验证 Cookie 可用（能显示昵称与积分）；再点击「立即签到」或等待定时任务。如果配置页顶部出现「最近一次刷新账号失败」提示，按提示处理：`会话已失效` 时重新登录并更新 Cookie，`网络/代理` 类错误时检查宿主代理。

## 目录

```text
plugins/hdhaven-signin/
├── manifest.yaml
├── main.go
├── config.go        配置结构、解析与校验
├── client.go        栖影 API 客户端（宿主 net/fetch 代发）
├── plugin.go        插件生命周期、签到/重试/通知/持久化、HTTP 代理
├── schema.go        iframe 字段与面板状态（KPI/账号/记录/统计）
├── stats.go         数据统计聚合（连续签到、日历、模式/触发/月度统计）
├── plugin_test.go   单元测试（假宿主）
├── stats_test.go    数据统计聚合测试
├── audit_test.go    宿主联动审计回归测试（清单/重试/HTML 校验/持久化串行化）
├── host_v1017_test.go 宿主 v1.0.17 回归（严格 Vixie Cron、/recheck 动作超时、onlyonce 与并发 Init）
├── v1018_audit_test.go 宿主 main 94a9913 回归（Init 不等待 runMu、账号切换丢弃旧结果、reason-aware）
├── ui/index.html    hybrid 配置页
├── hdhavensignin    Linux amd64 二进制
└── hdhaven-signin-linux-amd64.tar.gz
```

## 构建与测试

```bash
cd plugins/hdhaven-signin
go vet -mod=mod ./...
go test -mod=mod -count=1 ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=mod -trimpath -ldflags "-s -w" -o hdhavensignin .
tar -czf hdhaven-signin-linux-amd64.tar.gz manifest.yaml hdhavensignin ui/index.html
```

## 说明

### 1.2.7 宿主 Bridge v2/v1 自动协商

- 宿主 #501 / PR #511 将社区 iframe bridge 升级为 Bridge v2：main / 下一正式版只接受 `version: 2` + per-document `nonce`，并在 `ready` 时转移 `MessagePort`；`v1.0.16` 仍为 v1（无 nonce、window 通道）。
- 本版 `ui/index.html` 按 URL hash 的 `mp_bridge_nonce` 自动协商：有 nonce 时以 `version: 2` 握手并转移 `MessageChannel` 专属端口、`pagehide` 发送 `unload`；无 nonce 时保持 `version: 1` / `window.postMessage`；同时保留 nonce 回传，兼容 `v1.0.16` 与 main，无需提高 `min_core_version`。
- 1.2.6 中“固定 v1 + nonce”的说明已被本版取代（该组合会被 Bridge v2 宿主拒收）。

### 1.2.6 宿主 v1.0.16 与下一版本联动修复

- `net:fetch` 权限更新与 `min_core_version: 1.0.16`：宿主 v1.0.16 起 `/host/v1/net/fetch` 要求独立 `net:fetch`，旧 `metadata:read` 声明会被 403；旧宿主 v1.0.15 不认识 `net:fetch`，因此最低宿主提升为 1.0.16。
- iframe 桥接兼容：`ui/index.html` 启动时从 URL hash 读取宿主下发的 `mp_bridge_nonce` 并随 `ready`/`resize`/`request` 消息回传；在 v1.0.16（无 nonce）与宿主 main（强制 nonce）上均可工作，不启用 MessagePort，避免旧宿主不兼容。
- 账号/签到响应校验收紧：空账号对象、空签到对象、5xx 携带“已签到”文案、缺失字段等不再被误判成功；错误正文统一脱敏 Cookie/token 后再进入历史、KV、通知与 `/state`。
- Cookie/站点切换按 SHA-256 指纹隔离账号状态；KV 读取失败或缺失时清理并持久化旧状态；刷新、签到、清空之间串行化；副作用动作仅接受 POST；`min_core_version` 与清单权限保持同步。

- 栖影网页接口有 Cloudflare 校验与风控（429 限流），默认通过宿主全局代理访问；若宿主未配置 `PROXY_HOST`，`use_proxy` 会自动回退直连。
- 登录完全依赖配置里的会话 Cookie：Cookie 失效（401）时插件只提示重新复制，不会走账号密码登录流程。
- 插件数据（签到记录、运行记录、账号缓存、重试队列与 Cookie 指纹）保存在插件 KV 命名空间 `HDHavenSignIn`，重装不丢失；更换 Cookie/站点会清空这些账号绑定状态，避免旧账号「今日已签到」或失败次数污染新账号。
- 宿主 `PUT /api/v1/plugin/{id}` 热更新配置会再次执行 `Init`；插件在 `Init` 中同样校验 Cookie 指纹并清理旧账号状态，无需依赖 iframe 保存路径。
- 签到结果通知使用宿主内置分类「站点」；该分类默认仅通知管理员（宿主通知范围策略），如需让通知转发类插件收到，需在宿主通知设置中调整该分类的投递范围。

### 下一版本（宿主 main `94a9913`，v1.0.18 预期）审计与适配

- **iframe 首屏高度修复**：修复 Bridge v2 握手门禁下初始 `resize` 早于 `ready` 被宿主丢弃、随后被 2 秒同高度节流延迟到约 2–3 秒后才展开的问题（首屏只显示宿主默认高度）。现在高度上报函数在 `readySent` 前直接返回，`sendReadyToHost` 在 v2/窗口两条握手路径成功后均重置 `lastSentHeight`/`lastSentAt` 并立即用 `setTimeout` 补发真实高度；补 `ui_bridge_ready_test.go` 回归测试。
> 本轮保持 `min_core_version` 与权限不变，发布版本升至 `1.2.13`；`/host/v1/init` 的 `reason` 为可选字段，旧宿主缺失时保持原逻辑。

- **#569 移除 Init 对 `runMu` 的获取（修复规范 §3.3 违规）**：
  - `Init` 不再获取/等待在途签到/刷新共享的 `runMu`，改为 `configMu`（配置状态锁）+ 短 `p.mu`；在途签到/刷新继续以「配置快照 + 账号代际」运行，完成后由代际校验丢弃旧账号结果。
  - `Init` 代码路径完全不引用 `runMu`：仅本进程**首次** Init 从 KV 恢复状态（`stateLoaded` 标记）；此后所有状态修改都先更新内存再 `flush`，内存始终不旧于 KV，因此进程内热更新（`user_save`/`reload`）直接以内存状态为准，不重读 KV，也不会覆盖在途签到已写入的状态。
  - 新增 `v1018_audit_test.go`：长签到持锁期间 `Init(config_convergence)` / `Init(user_save)` 均 <1s 返回；账号切换时旧签到结果被丢弃且不落库；新账号签到正常；直接占锁场景验证 Init 不触碰 `runMu`。
- **移除 `onceConvergeGrace` / `onceGate`**：Init 不再阻塞后，旧闸门（让一次性任务等待收敛 Init 拿锁）已无意义并会延迟一次性签到。一次性任务改为立即在后台获取 `runMu` 执行；`oncePending` 保持到任务结束，避免并发 Init/保存重复调度（重复签到请求）；`Stop` 语义不变。
- **#563 Init `reason`**：`config_convergence` 只应用最新配置、校正账号指纹/重试状态并返回准确 `Enabled`/`SidebarNav`/`CronJobs`；**跳过** `onlyonce` 消费、`ConfigSave` 与一次性任务重排，也不重读 KV（避免覆盖在途签到已更新的内存状态）。`user_save`/`startup`/`reload` 与旧宿主空 reason 保持原有一次性消费/落盘逻辑。
- **#562/#568/#570 核对结论**：本插件不订阅 `download.added`、不消费整理历史/媒体身份上下文、不调用宿主 TMDB 元数据接口，三组新字段与本插件无关，无代码改动。
- **测试**：重写/更新 `host_v1017_test.go` 中 onlyonce 用例（不再依赖已移除的闸门；空 reason 仍消费并写回 `onlyonce=false`），`audit_fix_test.go` 同步移除 `onceGate` 断言；既有 v1.0.17 回归保持通过。
