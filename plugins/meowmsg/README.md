# MeoW消息通知（MeowMsg）— Neo binary 插件

版本 `1.0.44`。参考 **XIGUA 的 MeoW 消息通知 2.13.0**（MoviePilot V3 插件）的功能清单，在 **MoviePilot Neo Plugin API v1（Go binary 插件）** 上重新设计的 MeoW 推送插件。最低宿主：Neo `1.0.19+`（`net:fetch` 权限）。

> 这不是 1:1 移植：原插件是 V3 的 Python 插件 + Vue 联邦前端，本插件是 Neo 的 Go binary 插件 + 声明式 JSON UI Schema，并受 Neo 宿主能力（`HostClient`）边界约束。相同点与降级项见下文「与 MeoW 2.13.0 的差异与降级项」。功能设计参考自 MeoW消息通知（作者 XIGUA，`wangtao6616-gif/MoviePilot-Plugins-XIGUA`），未复用其代码或资源文件。
>
> 通知分类与消息类型过滤以 **Neo 宿主 v1.0.17** 的 `NormalizeNotificationCategory` / `MessageType` 语义为准；XIGUA MeoW 2.13.0 源码未随本仓库分发，本轮未能逐项复核其分类选项，故不做“与 2.13.0 分类完全一致”的承诺。
>
> 范围说明：上游 2.13.0 没有的每日统计报告/定时任务、宿主渠道回退、工作流/MCP/跨插件导出入口、默认分类配置、TMDB 图片镜像均已移除，仅保留上游核心能力与 Neo 适配必需项。**自 1.0.35 起新增「业务事件去重 + 同批合并」**（`dedup_enabled` / `aggregate_enabled`，默认开启）：宿主按单文件广播 `transfer.complete` / `media.scraped`，4 集入库原会产生 4+4+1=9 条卡片，去重合并后为 1 张「整理入库完成（4 个文件）」+ 1 张「媒体刮削完成」+ 1 条宿主批次通知；**自 1.0.36 起** `subscribe.matched` / `download.added` 也参与合并，一次订阅命中 5 集由 10 条合并为 1 张「订阅命中并推送下载」。

### 1.0.44 整理合并默认等待窗口缩短为 120 秒

- `organize_window` 默认值从 300 秒调整为 120 秒（仍可在 1–600 秒内配置）：整理入库/媒体刮削卡片从首条事件到发送的最长等待由 5 分钟缩短到 2 分钟，同批入库的多集仍会合并为一张卡片；等待期间宿主补发的重复入库批次通知继续暂存，整理卡片成功发送后抑制、失败时补发。
- 同步更新配置说明与默认值测试。

### 1.0.43 整理入库去重时机修复（防通知丢失）

- **问题**：整理入库合并窗口（默认 300s）内，`transfer.complete` 到达时即提前登记去重键，宿主随后补发的「🎬 入库完成」批次通知被当作"已发送整理入库卡片重复"直接抑制；但此时整理卡片尚未发出，若合并卡片发送失败或进程重启，宿主通知已被抑制且卡片未出，通知会彻底丢失。
- **修复**：新增「待发送」登记（`organizePending`）与暂存宿主通知（`heldNotices`）：窗口内到达的宿主入库批次通知先暂存，整理卡片确认发送成功后才丢弃暂存通知并转为已发送去重键；若整理卡片发送失败则立即补发暂存的宿主通知，避免通知丢失。日志区分"暂存待确认 / 已发送丢弃 / 卡片失败补发"。
- 新增 `TestWorkerOrganizeCardFailureFallsBackToHeldHostNotice` 覆盖失败补发路径；原有窗口内抑制逻辑与成功路径行为不变。

### 1.0.42 适配宿主 #649 修复：DNS 失败改返回 HTTP 502 后的分类与重试

- **宿主变更（PR #650）**：`/host/v1/net/fetch` 的 DNS 解析失败（含无可用解析记录）及普通上游传输错误不再返回 HTTP 403 policy，改为返回脱敏 HTTP 502（`APIResponse.Message` 携带原因、无 `X-MP-Host-Reject-Reason`）；SSRF 仍严格返回 403 policy。
- **插件适配**：
  - 新增 `pluginsdk.IsHostStatus(fErr, 502)` 精确分类分支：仅当错误原因含 `解析外网目标域名失败` / `无可用解析记录`（DNS 阶段失败，HTTP 请求尚未发出、结果确定未送达）时判定 `uncertain=false` 并做有界退避重试（默认额外 2 次，间隔 1s/2s）。
  - 普通传输层 502（非 DNS 原因）与 `response_too_large` 保持 `uncertain=true` **不盲目重试**（POST 可能已发出，避免重复推送），详情透传脱敏原因。
  - **保留旧宿主兼容**：旧宿主（如 v1.0.19 镜像）403 policy 中携带 DNS 失败文案的分支继续保留同样的退避重试兜底；真实 SSRF 403 仍 1 次失败不重试。`min_core_version` 维持 `"1.0.19-0"`，SDK 无接口变化。
- **测试**：新增 `meow_dns_502_bridge_test.go`，通过 Unix Socket 模拟宿主接口并使用真实 `pluginsdk.HostClient` 验证新版 502 DNS 重试恢复、耗尽重试准确文案、非 DNS 502 不重试（uncertain）以及真实 SSRF 403 policy 不误入 502 分支。

### 1.0.41 修复 DNS 解析失败被误报为“内网拦截”且通知不重试丢失

- **问题**：宿主 `/host/v1/net/fetch` 的前置校验 `validateExternalFetchURLOpts` 在域名解析失败（`解析外网目标域名失败`，如容器网关 DNS 偶发返回 NXDOMAIN）时也走 `writeBridgePolicyDenied` 返回 HTTP 403 policy，SDK 包装为 `ErrPolicyBlocked`；本插件此前对 `ErrPolicyBlocked` 统一显示固定文案「NetFetch 禁止访问内网 IP、本机…」，掩盖了真实 DNS 原因，且订阅命中合并卡片失败后不重试导致整条通知丢失（随后 DNS 恢复时入库卡片正常发出）。
- **修复**：
  - `ErrPolicyBlocked` 分支透传宿主真实拒绝原因并截断保护；识别 `解析外网目标域名失败` 时显示明确的「域名解析失败（DNS 异常/NXDOMAIN）」提示，不再误报内网 IP 拦截，且 `uncertain=false`（请求未发出，结果确定）。
  - 仅对这类**请求尚未发出的 DNS 解析失败**做有界退避重试（默认额外重试 2 次，间隔 1s / 2s，受 ctx 取消/超时约束）；真实 SSRF 策略拦截（内网 IP、本机等）仍立即失败 1 次不重试，网络超时等可能已发出的“未确认”异常也不重试以防重复推送。
- 新增 `meow_dns_retry_test.go`（DNS 重试恢复、耗尽重试准确文案、真实 SSRF 不重试），既有降级与契约测试不变。

### 1.0.40 第三轮终极联动审查更新（宿主 main c89204b）

- **配置保存迁移宿主 CAS**：`/config` 保存改用 `ConfigGetWithRevision` + `ConfigSaveIfMatch`（以宿主最新落盘配置为基线保留未知扩展键、叠加本次提交与强类型配置、412 冲突重读重放最多 4 次、缺失修订版本拒绝、`test_on_save` 持久化前复位），彻底移除无条件 `ConfigSave` 整表覆盖。
- 新增 CAS 回归测试（冲突重试与未知键保留、缺失修订版本拒绝、冲突耗尽、非冲突错误不重试且不改内存）；mock bridge 补齐 `GET /host/v1/config` 修订头与 `If-Match` 412 语义。
- 复核 `NetFetch`（固定 `FollowRedirects=false`）、通知渠道与 `channel=web` 命令回执、事件去重合并与上游核心逻辑未偏离；#604/#630/#628/#632 对该插件无新增适用项。

## 能力一览

| 能力 | 实现方式（Neo 能力） |
| --- | --- |
| MeoW 推送 | `HostClient.NetFetch` POST `{server}/{昵称}?msgType=html&htmlHeight=N`（JSON：`title`、`msg`、`imgUrl`、`category`、`url`）。需要宿主 `net.fetch.v1` 特性与 `net:fetch` 授权（Neo v1.0.16+） |
| 宿主通知转发 | 订阅 `notice.message`（`notify:read`），按 `mtype` 分类过滤、可跳过定向通知、按开关转发 |
| 业务事件直连卡片 | 订阅 `transfer.complete`、`subscribe.matched`、`subscribe.added`、`subscribe.complete`、`download.added`、`media.scraped`，生成字段表格卡片；带 TMDB ID 时用 `GetTMDBMetadata`（`metadata:read`）补全 HTTPS 海报、评分、类型、简介（10 分钟内存缓存）。整理入库事件仅电视剧展示季集（电影不显示宿主零值 `S00`），多集包按宿主 `episodes` 展示 `S01E01-E02` / 稀疏列表；`download.added` 使用宿主 v1.0.17+ 的 `title_year`/`media_type`/`season_episode`/`site_name`/`torrent_title`/`tmdbid`（TMDB 补全与链接） |
| 富文本 / HTTPS 图片 | 白名单 HTML 清洗器 + 基础 Markdown 转换器；`<img>`/主图仅接受 HTTPS，拒绝 `javascript:`、`data:`、`http://`、事件属性、`style`/`class`、`script` 等 |
| 分档降级 | `full`（完整 HTML 卡片）→ 可选「去图完整模板 full」（原卡有 `mini_html` 且去图后仍能生成更短的 HTML 正文时，先在 `full` 档去图重发）→ `mini_html`（极简保图，仅在有主图时生成）→ `summary`（纯文本摘要）→ `compact`（560 单元短摘要）。预计超限的常规档位跳过；仅在 MeoW 明确返回 413（HTTP 413，或 2xx 且业务 `status` 为整数 413、显式 `data:false`）时降级，401/403/429 不重试 |
| 历史与统计 | KV 持久化：最近 30 条推送记录、累计成功/失败、今日计数（可超过 30，历史被截断时显示 `N+` 下限）、最近推送时间 |
| 两步清空 | `/history/clear` 登记（60 秒 TTL + 记录总数快照）→ `/history/clear/confirm` 校验期间无新推送后永久清空并重置统计；`/history/clear/cancel` 取消 |
| 消息类型过滤 | `msgtypes` 多选（资源下载、整理入库、订阅、站点、115风控、媒体服务器、手动处理、插件、智能体、系统），留空接收全部；未标明 `mtype` 按「系统」；同时作用于宿主通知与业务事件。别名与回退语义对齐宿主 v1.0.17 #535：`agent/aiagent/ai_agent→智能体`、`guangya/cloudguangya→115风控`；仅选「系统」时兼容放行插件/智能体/手动处理/115风控，仅选「插件」时兼容放行自定义分类 |
| 测试发送 | 顶部「发送测试」动作 `/test`，以及配置项 `test_on_save`（保存后自动推送测试卡片并复位开关）；测试卡片含字段表格 + 折叠详情 + 纯文本回退，计入历史统计 |
| 手动发送 | 插件动作 `POST /send`（含 UI「手动发送」表单）；`title` 默认 `MoviePilot`，`category` 默认 `插件` |
| 动作超时 | 宿主默认动作超时 60s；`manifest.yaml` 的 `action_routes` 为 `/send`、`/config`（保存后测试）声明 `timeout_seconds: 180`（`min_role: admin`），iframe 保存配置的桥接等待同为 180s；`/test` 沿用宿主内置 10m 长动作兜底 |
| 配置界面 | `ui.mode: hybrid`（`mount_protocol: iframe`），`ui/index.html` 提供与 MeoW 截图一致的双列卡片配置页（20 个配置字段 + 底部保存/取消），通过 `http_proxy` 调用 `/state`、`/config` |
| 推送网络 | 经宿主 `net/fetch` 代发，固定直连（`use_proxy` 已移除；SSRF 校验，仅支持公网地址） |

### 权限声明（manifest）

`config:read`、`config:write`、`kv:read`、`kv:write`、`notify:read`、`metadata:read`、`net:fetch`、`ui:esm`

- `metadata:read`：TMDB 元数据补全。
- `net:fetch`：MeoW 推送的宿主公网 HTTP 代发（Neo v1.0.16+）。
- `notify:read`：订阅 `notice.message` 必需的权限。
- 不再申请 `notify:send`：Neo 的通知网关只支持 `telegram | wechat | apppush | webhook`，**没有 MeoW 渠道**，MeoW 推送统一走 `net/fetch`。

## 文件

| 文件 | 说明 |
| --- | --- |
| `manifest.yaml` | Plugin API v1 清单：事件、权限、`ui.mode: hybrid` + `iframe_entry: ui/index.html` + `http_proxy` |
| `main.go` | `pluginsdk.Serve(newPlugin())` 入口 |
| `plugin.go` | `Plugin` 结构、`Init/Stop/RuntimeStatus`、动作路由、配置保存、手动发送、异步事件 worker、四类业务事件卡片、TMDB 缓存 |
| `config.go` | 27 项强类型配置、规范化与校验、分类归一化、展示文案 |
| `render.go` | 卡片构建（auto/rich/html/text）、按需精简 CSS、HTML 文档、高度近似估算、UTF-16/JSON 包预算、档位选择与载荷 |
| `sanitize.go` | 白名单 HTML 清洗器与 URL 安全校验 |
| `markdown.go` | 基础 Markdown → HTML、`字段：值` 表格识别与渲染 |
| `history.go` | 内存 + KV 存储：历史、统计、今日计数、两步清空 |
| `meow.go` | MeoW 推送客户端（`NetFetch`）、响应/错误分类、413 分档重试 |
| `schema.go` | 声明式 JSON UI Schema：KPI、顶部动作、5 个标签页、配置/发送表单字段 |
| `*_test.go` | 单元测试、假宿主测试、真实 `HostClient` + 模拟宿主 UDS 集成测试、官方一致性套件 |

## 配置项（31 项，`/config` GET/POST）

| 键 | 类型 | 默认 | 说明 |
| --- | --- | --- | --- |
| `enabled` | boolean | `false` | 启用插件（关闭时插件空闲，不处理事件） |
| `server` | text | `https://api.chuckfang.com` | MeoW 服务器地址（http/https，无账号信息/查询/锚点） |
| `nickname` | text | 空 | MeoW 昵称；不能含斜杠、`.`/`..`、不可见字符 |
| `icon_url` | text | 空（Neo 图标） | 通知图标，http/https |
| `notice_enabled` | boolean | `true` | 转发宿主 `notice.message` |
| `msgtypes` | multiselect | `[]` | 接收的通知类型，留空全部；可选 10 个宿主规范分类（含「智能体」） |
| `include_directed` | boolean | `false` | 同时转发带 `userid`/`username` 的定向通知 |
| `event_transfer` | boolean | `true` | `transfer.complete` → 整理入库卡片 |
| `event_subscribe` | boolean | `true` | `subscribe.matched` → 订阅卡片 |
| `event_download` | boolean | `true` | `download.added` → 资源下载卡片 |
| `event_scraped` | boolean | `true` | `media.scraped` → 媒体服务器卡片 |
| `dedup_enabled` | boolean | `true` | 事件去重：时间窗口内相同业务事件只推送一次（仅作用业务事件，不影响手动/测试发送） |
| `dedup_window` | number | `60` | 5–600 秒；去重身份按「事件类型 + 目标路径/媒体身份 + 季集 + 成败」判定，推送失败会撤销登记允许重投 |
| `aggregate_enabled` | boolean | `true` | 同批合并：把 `subscribe.matched` / `download.added` 及整理入库/媒体刮削事件按媒体合并为一张卡片 |
| `aggregate_window` | number | `60` | 1–600 秒；订阅命中/添加下载从首条事件到达起固定等待该时长后合并推送（上限 64 条）；组内仅 1 条时保持原单事件卡片格式 |
| `organize_window` | number | `300` | 1–600 秒；整理入库成功/媒体刮削从首条事件到达起最多等待该时长再合并推送（同剧跨批陆续入库的多集合成一张卡片）；等待期间宿主补发的重复「🎬 入库完成」批次通知会被抑制 |
| `enrich_metadata` | boolean | `true` | 事件补查 TMDB 海报/评分/类型/简介 |
| `render_mode` | select | `auto` | `auto` 智能适配 / `rich` 富文本优先（普通多行「字段：值」转表格）/ `html` 强制 HTML 卡片 / `text` 始终纯文本 |
| `layout_mode` | select | `auto` | `auto`（有主图即左图右文）/ `portrait` 左图右文 / `landscape` 上图下文 |
| `card_width` | number | `260` | 180–500，卡片宽度校准（vp） |
| `rich_width` | number | `89` | 70–100，富文本宽度（%） |
| `body_font_size` | number | `11` | 9–20，详情正文字号（px@校准宽度） |
| `html_height` | number | `0` | 0=自动估算；1–2000 固定 `htmlHeight` |
| `request_timeout` | number | `10` | 3–30 秒（宿主 net/fetch 上限 30 秒） |
| `test_on_save` | boolean | `false` | 保存后发送图文测试并自动复位 |
| `image_priority` | select | `poster` | 保留配置项：`poster` / `image` 均被保存与校验，但当前卡片仅使用单张主图，不影响取图与排版 |
| `agent_enabled` | boolean | `false` | 启用手机可回复（MeoW Agent 兼容项；Neo 当前无 AI 会话接口，仅保存配置） |
| `auto_notify` | boolean | `true` | CC 通知也走可回复通道（兼容项） |
| `reply_category` | text | `CC通知` | 可回复消息分类 |
| `session_id` | text | `meow-agent` | 默认 AI 会话 ID |
| `api_key` | password | 空 | MeoW Agent API Key（兼容项；留空仅普通推送） |
| `manage_server` | text | `https://api.chuckfang.com:12500` | MeoW 管理服务地址 |

> 旧配置中残留的已移除键（如 `use_proxy`、`fallback_channel`、`daily_report_enabled` 等）在解析时被忽略，不会报错。

## 动作 / API

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| GET | `/config` | 返回规范化后的完整配置（UI 表单 `data_action`） |
| POST | `/config` | 校验并保存配置；`test_on_save=true` 时发送测试卡片并复位开关（最坏含去图 full 共 4 次请求；宿主 v1.0.17+ 动作超时 180s，旧宿主回退默认 60s） |
| GET | `/overview` | 就绪状态、今日/累计/成功/失败/受理率/最近推送/图文占比/告警列表 |
| GET | `/history` | 统计、最近 30 条记录（含 `status` 展示字段）、待确认清空请求 |
| POST | `/history/clear` | 登记清空请求（60 秒内有效；TTL 内新推送会使确认被拒绝） |
| POST | `/history/clear/confirm` | 校验后永久删除记录并重置统计 |
| POST | `/history/clear/cancel` | 取消待确认请求 |
| POST | `/test` | 发送测试卡片（启用 + 已配置 + 能力满足时才可发送；沿用宿主内置 10m 长动作兜底） |
| POST | `/send` | 手动发送：`title`、`text`、`rich_message`、`rich_message_format`（`markdown`/`html`）、`image`/`poster`、`link`、`category`、`render_mode`、`layout_mode`（另兼容 UI 表单的 `send_*` 键；最坏含去图 full 共 4 次请求，宿主 v1.0.17+ 动作超时 180s） |

手动发送/测试的响应 `data` 为推送结果对象：`{ok, uncertain, tier, mode, height, code, source, detail}`。

## 声明式 UI（`UISchema`）

- **顶部 KPI（每次加载实时计算）**：今日推送（含累计与图文占比）、受理率（成功/失败数）、失败/未确认、最近推送（含当前版式策略）。
- **顶部动作**：`发送测试`（`/test`，刷新）。
- **概览**：运行状态告警（已就绪 / 未就绪原因）、分档降级与统计口径说明。
- **配置**：5 个表单分组（基础连接 / 通知来源 / 排版与卡片 / 手机可回复 / 测试），均 `data_action=/config`、`submit_action=/config`，字段级 `help`/`min`/`max`/`step`/`options` 提示完整；字段键集合与 `Config.ToMap()` 完全一致（有测试保证）。
- **推送记录**：待确认清空提示（登记后动态出现）、最近推送记录表（`/history` → `history`，列：时间/分类/标题/版式/高度/状态/说明）、操作条（清空记录、确认清空、取消清空，均带确认弹窗）。
- **手动发送**：表单（标题、正文、富文本内容、富文本格式、HTTPS 图片、跳转链接、分类、排版/布局覆盖）提交到 `/send`。
- **运行日志**：`log_stream`，`log_scope=plugin:MeowMsg`。

> 宿主声明式渲染器的固定行为：表单提交按钮统一显示为「保存配置」；所有表单字段（含「手动发送」的 `send_*` 键）会合并进每个动作按钮的请求体（服务端忽略无关键）；该表单区块的说明文字已注明「提交即发送，不修改插件配置」。

## 分档降级与统计口径（与 2.13.0 对齐的部分）

- 预算常量：消息包 `4096` UTF-16 单元、信封预留 `384`、摘要上限 `560`、摘要后缀 `"\n（此通知为摘要）"`；`bodyBudget = (4096-384-json(url)-json(icon)-json(category))/2 - json(title)`，`json(s)` 计入引号/反斜杠/控制字符转义与代理对。
- 档位生成：`full`（HTML 卡片或纯文本）、`mini_html`（有主图时生成；保留同一主图 + 90 单元摘要），预计不超预算才进入尝试列表；都没进入尝试且正文超 560 单元时先 `summary`，最后总是 `compact`。
- 降级顺序：常规候选按预算过滤为 `full → mini_html →（summary）→ compact`；当常规 `full` 收到 413 且 `mini_html` 存在、去图后仍能生成更短的 HTML 正文时，先以 `tier=full` 去图重发一次（最多 4 次 HTTP 请求），仍 413 才回到原卡片的后续常规档位；`full` 因预计超限未发送时不会插入去图重试。
- 重试：仅明确 413（HTTP 413 / 2xx 且整数业务码 413、`data` 显式为布尔 `false`）切下一档；401/403/404/429 与其他 4xx、业务失败不重试；超时、网络异常、408、5xx、非 `data:false` 的异常业务响应标记 `uncertain=true`（计入失败，记录为「未确认」）。固定 `follow_redirects=false` 禁用跟随 3xx（对齐上游 `allow_redirects=False`，面向最新宿主原生能力）。
- 提示文案：HTTP/业务码 200/400/401/403/404/413/429 的中文提示与 2.13.0 一致；精简档位不截断长链接（超 350 单元整条省略），超长图标回退默认图标；非 `full` 档位标题按 `_fit_text(title,72)` 以 JSON 转义长度裁剪到 72 单元。
- 记录：每条通知只记一次（最终档位、版式、高度、状态、说明）；最近 30 条最新在前；`success/failed/day_count/day_partial/last_time`；今日计数可超过 30，日切换后从历史重新计数，历史滚满且累计更多时显示 `N+`。
- 版式命名：左图右文 / 上图下文 / 通知富文本 / 富文本卡片 / 纯文本；极简保图为「极简保图 · 左图右文/上图下文」；摘要档为「摘要纯文本」、高度 0。

## 与 MeoW 2.13.0 的差异与降级项（如实说明）

1. **没有 Agent 可回复通道，也不提供工作流/MCP/跨插件导出入口**：V3 版的 `taskId`、`replyOptions`、`X-MeoW-Reply-Enabled`、手机回复拉取/关闭任务/续期、AI 智能体工具注册、工作流动作 `send_notice` 在本插件中均未实现；手动推送统一走 `/send`（或 UI 表单）。
2. **转发宿主通知拿不到富文本**：Neo `notice.message` 载荷只有 `channel/mtype/title/text/image/link/userid/username`，没有 `rich_message`/`rich_message_format`。因此「转发宿主通知」只能基于纯文本与 HTTPS 图片生成卡片；`字段：值` → 表格只在 `rich`/`html` 模式下生效（2.13.0 的 `rich` 模式也转换旧模板）。真正富文本需经 `/send` 或插件自有业务事件传入。
3. **未实现图片比例探测**：无 32KiB 文件头解析、证书校验、1 小时成功/30 秒失败缓存；`layout_mode=auto` 时「智能双布局」等价于「有主图即左图右文（2:3 竖版裁剪）」；`landscape` 需显式选择。
4. **无双图切换（原位切图）与模板封面提取**：仅一张主图（`image`/`poster`/TMDB `poster_path`）；富文本模板中的 `<img>` 只作为正文图片保留，不会提升为卡片主图；`buttons` 仅支持 URL 外链按钮（最多 6 个），`callback_data` 按钮被丢弃。
5. **高度为近似估算**：按假设视口 360px、正文字号 vw、行数估算 + 表格/按钮附加，不渲染测量；未实现竖版长表续排、标题合并、长文通栏切换等 `_fit_*` 逻辑。可用 `html_height` 固定高度覆盖。
6. **消息包精简策略更简单**：只做「预计超限跳过 + 413 换档」，未实现 2.13.0 的多轮段落合并/缩短文字/减少按钮与副图的预算适配。
7. **富文本清洗器是独立实现**：保留标签白名单（p/br/hr/div/span/b/strong/i/em/u/s/del/ins/mark/small/sub/sup/code/pre/blockquote/ul/ol/li/a/img/h1-h4/table/thead/tbody/tfoot/tr/th/td/details/summary/figure/figcaption/section），属性仅 `a[href,title]`、`img[src(https),alt,title]`、`th/td[colspan,rowspan]`、`details[open]`、`ol[start]`；`class`/`style`/`bordered`/`compact` 等属性一律剥离，表格样式由内置 CSS 提供；`style`/`script`/`iframe`/`svg`/`form` 等连同内容丢弃；`javascript:`/`data:`/`http://` 图片和相对链接被拒绝。Markdown 仅支持标题、粗体/斜体/删除线、行内代码、围栏代码、链接/图片、自动链接、列表、引用、分隔线；Markdown 中的原始 HTML 按文本转义。
8. **锁屏与 CSS 不是逐像素复刻**：保留「干净摘要 + 零宽占位换行 + `<style>` + 卡片」结构、按需精简 CSS 与深色模式，但样式规则为本插件自写。
9. **图片仅 HTTPS**：2.13.0 接受 http/https；本插件按需求收紧为 HTTPS，HTTP 图片被丢弃（通知降级为无图或纯文本）；TMDB 海报直接使用 `https://image.tmdb.org`，不做镜像替换。
10. **事件处理为异步队列**：宿主 `/_internal/event` 投递硬超时 2 秒，`OnEvent` 只做过滤并入队（容量 64，满则丢弃并告警），由后台 worker 推送（单条/单组按 `4×request_timeout+15s` 限时，覆盖去图 full 在内的完整降级链；Stop/热更新取消 worker 上下文会立即中止在途请求）；`Stop` 时最多等待 1.5 秒，未处理事件计入日志。
11. **依赖宿主实现细节**：`net.fetch.v1` 缺失或未授予 `net:fetch` 时，`Init` 后会被能力门禁拦截并明确告知（不发起请求）；命中 `net:fetch` 门禁或打开 `/state`、概览、测试与发送时会重查宿主授权，运行期补授立即生效（无需重载插件）；能力探测失败（老宿主无 `/host/v1/capabilities`）时乐观尝试并在失败时给出原因。**最低宿主：Neo `1.0.16+`**（`net:fetch` 权限自 v1.0.16 起可用）。
12. **go.mod 的 `replace` 为仓库内 vendor 路径**：与同仓库其他 Go 插件一致，`replace github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk => ../../vendor/github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk`；在仓库内构建可直接复用 `vendor/` 下的 SDK。独立构建时需将该 `replace` 改为对应 SDK 模块版本。
13. **宿主热更新会重发 Init**：宿主 `PUT /api/v1/plugin/{id}` 会在不调用 `Stop` 的情况下再次执行 `Init`；插件会先停止并取消旧事件 worker/在途事件，避免每次热更新泄漏 goroutine。
14. **宿主通知与业务事件默认同时开启**：`notice_enabled=true` 且四个 `event_*` 默认 `true`；宿主对整理入库、下载、订阅等动作既发送通知（`notice.message`）也广播业务事件，默认配置下同一动作可能收到两条卡片。如需只保留一条，可通过 `/config` 关闭 `notice_enabled` 或对应 `event_*`；
15. **事件去重与同批合并（1.0.35 起，1.0.37 调整窗口）**：宿主按单文件广播 `transfer.complete`/`media.scraped`，同一批可能被重复整理；一次订阅命中 N 集还会成对产生 N 条 `subscribe.matched` + N 条 `download.added`。插件在 worker 内分两条缓冲：① **整理缓冲**（整理入库成功 / 媒体刮削）：从首条事件到达起等待 `organize_window`（默认 300 秒，固定窗口），把同一部剧陆续入库的多集（如 E01 先入库、E02–E05 几分钟后入库）按媒体身份（TMDB > 来源:ID > 标题+年份）+ 类型 + 季 + 成败合并为一张卡片（「季集」`S01E01-E05`、「状态」`入库成功（N 个文件）`、路径去重且最多展示 4 条后标注「… 等 N 个文件」）；入库失败立即通知、不等待；整理入库与媒体刮削各自独立成组，互不合并。② **快速缓冲**（订阅命中 / 添加下载）：从首条事件到达起固定等待 `aggregate_window`（默认 60 秒），同组混合两类事件合并为「订阅命中并推送下载」，仅命中为「订阅命中」，仅下载为「已添加下载任务」；组内仅 1 条时沿用原单事件卡片。去重按 `dedup_window`（默认 60 秒）在进入缓冲前抑制相同事件（重复整理同路径、宿主重投），推送失败撤销登记。非合并事件（如 `notice.message`）到达时不会打断整理缓冲，只立即冲刷快速缓冲；等待整理缓冲期间或刚发送整理卡片后，宿主补发的「🎬 入库完成：<标题> (<年份>)」批次通知会在 15 分钟窗口内被抑制（`recentKeys` 按标题+年份匹配），不再重复推送。`Stop` 时未冲刷的缓冲会记录丢弃数量。

## 构建与测试

```bash
cd plugins/meowmsg

# 依赖：Go 1.19+（本地验证使用 1.27.5），Windows/Linux 均可
go vet ./...
go test ./...

# 交叉编译 Linux amd64（已实测通过）
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o meowmsg .
tar -czf meowmsg-linux-amd64.tar.gz manifest.yaml meowmsg ui/index.html
```

测试覆盖（`go test ./...` 全绿，另在 Windows 临时目录用 `meowmsg.exe` 跑通官方 `conformance.Run` 全部 10 项检查）：

- `sanitize_test.go` / `markdown_test.go`：HTML 清洗、URL 策略、Markdown、字段表识别与转义；
- `render_test.go`：UTF-16/JSON 预算、四种排版模式、HTTPS 图片与 TMDB 原图地址、高度估算、档位选择与各档载荷、紧凑模式省略长链接；
- `history_test.go`：统计、跨天、30 条上限与 `N+` 下限、两步清空（取消/过期/新推送拒绝/仅统计）、持久化失败容错；
- `meow_test.go`：推送成功、请求形状、413 逐档降级（HTTP 与业务码）、413 耗尽、各类 4xx/5xx/429/408/异常响应/网络与策略错误、未配置不记录、能力门禁；
- `plugin_test.go`：配置规范化（27 项全覆盖、类型容错、非法值拒绝）、manifest 校验（不再声明导出/工作流/MCP/定时任务/notify:send）、Init/Stop/RuntimeStatus、UI Schema 完整性与动作可达性（已移除的 `/stats*` 与 `/send_notice` 系列动作不可达）、配置保存与 `test_on_save`、`/send`/UI 表单/测试、历史与统计动作、通知过滤（定向/类型）、四类业务事件与 TMDB 补全/缓存、文案辅助；
- `host_v1017_test.go`：宿主 v1.0.17 #535 分类集合/别名/回退矩阵与 msgtypes 表单选项、`/send` 分类归一化、`action_routes`（`/send`、`/config` 180s）与 iframe 保存超时、`download.added` 新字段/TMDB 补全/`genre_ids` 三态不影响卡片；
- `integration_test.go`：真实 `*pluginsdk.HostClient` 经 Unix Socket 对模拟宿主桥完成 Init → `/test` → KV → 异步事件 → `/config` → 重启恢复 → 两步清空全链路；
- `conformance_test.go`：官方一致性套件（Linux/macOS 运行；Windows 跳过，已用临时清单人工验证通过）。

## 发布状态

- 当前版本 `1.0.37` 已打包为 `meowmsg-linux-amd64.tar.gz` 并登记在 `registry.json`（id `MeowMsg`，含 size / sha256）。

### 1.0.37 跨批整理合并（整理 5 分钟 / 命中下载 60 秒）与宿主重复入库通知抑制

- **背景**：1.0.36 的合并窗口仅 3 秒静默。实测同一订阅 5 集在 16:22–16:27 分两批整理（E01 先整理、E02–E05 四分钟后才整理），E01 单独推送、其余合并；宿主还会在整理后补发一条重复的「🎬 入库完成」批次通知。
- **整理合并窗口**：新增 `organize_window`（默认 `300` 秒，1–600，固定窗口从首条事件到达起算）。整理入库成功与媒体刮削进入独立整理缓冲；同一窗口内陆续入库的 E01–E05 合并为一张「整理入库完成（5 个文件）」与一张「媒体刮削完成」（两者独立分组、不跨类型合并）。入库失败不等待、立即通知。等待期间到达的 `notice.message` 不再提前冲刷整理缓冲。
- **命中下载合并窗口**：`aggregate_window` 默认由 `3` 秒改为 `60` 秒（范围扩至 1–600 秒），改为从首条事件到达起固定等待；旧配置里保存的旧默认 `3` 会在升级时自动迁移为 `60`。一次订阅命中的 `subscribe.matched` + `download.added` 同组合并逻辑不变。
- **宿主重复入库通知抑制**：整理事件到达即登记「标题+年份」键（15 分钟窗口）；宿主随后补发的 `🎬 入库完成：<标题> (<年份>)` `notice.message` 与该键匹配时直接抑制并记 INFO 日志，避免 E01–E05 合并卡片后 3 分钟又收到一条重复入库通知。
- **版本**：MeowMsg 1.0.36 → **1.0.37**；`registry.json` 同步 size/sha256；`dedup_test.go` 更新配置默认/裁剪/迁移用例，并新增跨批整理合并、通知不打断整理缓冲、等待中抑制宿主入库通知 3 个异步 worker 测试；全量 `go vet` + `go test ./...` 通过。

### 1.0.36 订阅命中与添加下载纳入同批合并（修复一次订阅多集连发）

- **背景**：1.0.35 只合并 `transfer.complete` / `media.scraped`。新订阅首搜一次推送 5 集时，宿主每集下发 `subscribe.matched` + `download.added` 各一条，插件逐条推送，10 条通知连发（实测 16:12:47–16:12:54）。
- **合并范围**：`aggregatableEvent` 纳入 `subscribe.matched` / `download.added`；两者共用分组键 `sub|<媒体身份>|<季号>`（身份 TMDB > 来源:ID > 标题+年份，`download.added` 兼容 `tmdbid` 与 `title_year` 年份拆分；季号读自 `season` 或 `season_episode`/`season_fmt`，集号从 `season_episode`/`download_episodes` 的 `E05`/`E01-E05` 解析）。
- **合并卡片**：同组 >1 条时——两类都有 →「订阅命中并推送下载」（分类 订阅；字段：订阅、季集、状态、站点、下载器、大小、保存路径、种子、订阅 ID）；仅命中 →「订阅命中」（状态：订阅命中 N 个种子）；仅下载 →「已添加下载任务」（状态：已添加 N 个下载任务，保留媒体类型行）；种子列表超过 4 条截断为「… 等 N 个种子」。单条组沿用原卡片。
- **顺带修正**：`subscribe.added` 生命周期卡片原文案误用「订阅命中」，改为「新增订阅」（`subscribe.complete` 保持「订阅已完成」）。
- **测试**：`dedup_test.go` 新增 5 个用例（10 条成对事件合并 1 张、仅订阅命中、仅下载、单集成对、异步 worker 合并），全量 `go test ./...` 通过；不新增权限/配置键，`min_core_version` 保持 `1.0.16`。

### 1.0.35 事件去重与同批合并（修复一次入库刷屏）

- **背景**：宿主（v1.0.17 与 main）对每个整理完成的文件各发一条 `transfer.complete`、每个刮削文件各发一条 `media.scraped`，批次完成后再发一条 `notice.message`；MeoW 此前逐条直推且无去重，4 集入库会产生 9 条通知（重复整理时更多）。
- **新增配置**：`dedup_enabled`（默认 `true`）、`dedup_window`（默认 `60` 秒，5–600）、`aggregate_enabled`（默认 `true`）、`aggregate_window`（默认 `3` 秒，1–10）；UISchema「通知来源」分组同步展示，`Config.ToMap` / `configFromMap` / `normalize` 全部接入。
- **去重**：`eventDedupKey` 按业务自然键生成身份（整理：`dest_path` + 成败，无路径时退回媒体身份+季集；刮削：`target_path` 或标题+年份+季集；通知：分类+标题+正文+图片+链接+定向用户；订阅：订阅 ID+标题+种子+站点+状态；下载：哈希+标题+保存路径），窗口内重复事件只推首次并记 `MeoW 重复事件已抑制` 日志；推送失败时 `forget` 撤销登记，允许重投重试。
- **同批合并**：worker 用滑动静默窗口收集 `transfer.complete`/`media.scraped`，按「媒体身份 + 类型 + 季 + 成败」分组；同组多条合并为一张卡片（季集合并 `S01E01-E04`、`入库成功（N 个文件）`、路径去重上限 4 条并标注「… 等 N 个文件」）；单条组保持旧卡片不变；批内重复事件先去重再计数；`notice.message` 等非合并事件到达前先冲刷缓冲保持顺序；批上限 64 条 / 最长等待 3 倍窗口。
- **测试**：新增 `dedup_test.go`（去重键身份、窗口抑制/过期/关闭、失败撤销、同批合并卡片字段与计数、路径截断、单条回退、多分组、刮削合并、异步 worker 合并、通知前冲刷顺序），全量 `go test ./...` 通过；既有 `genre_ids` 三态测试显式关闭去重以逐条比对卡片，TMDB 缓存测试改为第二集不同路径。
- **兼容性**：不新增权限、不改 `min_core_version`（仍 `1.0.16`）；旧配置缺少新键时取默认值（开启）。

### 1.0.32 宿主 v1.0.17 / 最新 main 审计修订

- **通知分类补齐**：`MessageCategories` 增加「智能体」（现为 10 类，与宿主 v1.0.17 `NormalizeNotificationCategory` / `isKnownNotificationCategory` 一致）；`normalizeCategory` 补齐 `agent` / `aiagent` / `ai_agent` → 智能体、`guangya` / `cloudguangya` → 115风控。`msgtypes` 选项、`/send` 手动分类与 UI 选项均随 `MessageCategories` 自动更新。
- **过滤语义对齐 #535**：`categoryAllowed` 对齐宿主 `channelAllowsCategory`——显式命中放行；「115风控/插件/智能体/手动处理」未单独勾选时回退「系统」开关；自定义/未知分类仅在勾选「插件」或「系统」时放行（Fail-Closed）。未标明 `mtype` 仍按「系统」。
- **自定义分类与「交互」**：宿主内部使用的 `MType="交互"` 与第三方自定义分类不再被强制归为「系统」，而是按自定义分类回退策略处理（勾选「系统」或「插件」时放行，与宿主一致）。
- **手动发送分类**：`/send` 的 `category` 与卡片构建统一按宿主规则归一化（如 `下载`→资源下载、`Agent`→智能体、`其它`→系统）；未识别的自定义分类原样保留，`cleanCategory` 仍限 10 字。
- **动作超时**：`/send` 与 `/config`（`test_on_save`）最坏经历 full → 去图 full（条件满足时）→ mini_html → compact 共 4 次请求、每次 `request_timeout` 上限 30s（最坏约 120s），超过宿主默认 60s；manifest 与内置清单声明 `action_routes`（`timeout_seconds: 180`、`min_role: admin`），iframe 保存配置的桥接等待同为 180s。`/test` 继续使用宿主内置 10m 兜底。仅面向最新宿主原生 `action_routes` 规则。
- **宿主通知广播范围（宿主行为，非插件缺陷）**：宿主 `notice.message` 仅对全局范围不是 `admin/off` 的分类广播；默认 `资源下载/整理入库/订阅` 为 `all`，而 `站点/115风控/媒体服务器/系统`（及继承「系统」的 `插件/智能体/手动处理`）默认 `admin`，不会进入插件转发。需要通过 `notice.message` 转发这些分类时，请在宿主通知设置中调整对应分类的投递范围；本插件的 `msgtypes` 过滤只在宿主已广播的事件上生效。
- **宿主 main `5184758e83`（PR #564/#565）复核**：`download.added` 的 `genre_ids` 改为三态 JSON（键缺失=题材未知、显式 `[]`=已判定无题材、非空=TMDB 题材 ID），订阅自动下载也会透传。MeowMsg 不按题材分类、也不直接展示数字题材 ID（卡片「类型」来自 TMDB 元数据补全），因此**不消费 `genre_ids`**，三态变化不影响过滤与卡片；已用 `genre_ids` 缺失/`[]`/非空三组用例测试。`#560`（qB trackers）与 MeowMsg 无关；`#562`（`download.added` 标题回退）仍 open，卡片同时展示「任务」（优先 `title_year`）与「种子」，可直观区分标题与资源名；`#563`（Init 收敛重发）仍 open，本插件 Init 不写配置，不触发二次收敛。
- **未改项（核对结论）**：
  - TMDB 补查不依赖 v1.0.17 新增的 `ReleaseDate`（`EpisodeGroup` 属于订阅事件 DTO，不在 `GetTMDBMetadata` 响应中）；当前卡片所需海报/评分/类型/简介已满足，`download.added` 现在也复用同一补全能力。`GetTMDBMetadata` 的 404（无匹配）与 503/5xx（提供者异常）均按可选补全静默降级，不影响通知送达，仅记录 debug 日志。
  - 图片是作为 HTTPS URL 交给 MeoW 服务端抓取，插件自身不下载图片；宿主 `net/fetch` 的 8MiB 响应上限、1MiB 桥接请求体上限与诊断响应头不影响当前推送流程；固定 `follow_redirects=false` 对齐上游 `allow_redirects=False`（最新宿主原生支持该参数，不再按旧宿主能力位回退）。
  - 宿主 `notice.message` 的 `notice_type` 与安全只读 `buttons`（URL 按钮）本轮未消费：render 层已有 URL 按钮（Actions）能力但当前没有输入路径；如需把宿主通知按钮映射为 Meow 卡片按钮（≤6 个），建议作为后续增强单独评估（涉及卡片预算与 413 降级）。
  - Bridge v2/v1 自动协商与宿主 `docs/plugin-sdk/bridge.js` 握手流程一致，无改动。
  - 上游参考核对：本仓库工作区可见的 `MoviePilot-Plugins/plugins.v2/meowmsg` 为早期 `1.0.1`（作者 Licardo，仅支持通知转发/测试），不是 README 所述 XIGUA MeoW `2.13.0`；因此本轮分类对齐以宿主 v1.0.17 与 V3 `MessageType` 为准。

### 1.0.31 初始化窗口与历史加载一致性

- 移除 Init 阶段提前清除 `workerStopping` 的竞态：初始化/重载窗口内宿主事件不会再被同步执行 45 秒网络操作。
- 历史、统计与待清空请求改为全部读取成功后一次性替换内存；任一 KV 读取失败时 Init 直接失败，不再以空状态启动并在下一次推送时覆盖旧记录。

### 1.0.29 宿主 Bridge v2/v1 自动协商

- 宿主 #501 / PR #511 将社区 iframe bridge 升级为 Bridge v2：main / 下一正式版只接受 `version: 2` + per-document `nonce`，并在 `ready` 时转移 `MessagePort`；`v1.0.16` 仍为 v1（无 nonce、window 通道）。
- `ui/index.html` 按 URL hash 的 `mp_bridge_nonce` 自动协商：有 nonce 时以 `version: 2` 握手并转移 `MessageChannel` 专属端口、`pagehide` 发送 `unload`；无 nonce 时保持 `version: 1` / `window.postMessage`；兼容两代宿主，无需提高 `min_core_version`。

### 1.0.28 宿主联动修复

- `net:fetch` 权限与 `min_core_version: 1.0.16`：适配宿主 v1.0.16 的独立 `net:fetch` 门禁，能力门禁、运行期补授权刷新与错误提示同步更新；`metadata:read` 仅用于 TMDB 元数据。
- 事件契约补齐：`notice.message` 顶层 `title`/`text` 为空时，回退解析宿主 v1.0.16 的结构化 `content`（title/subtitle/summary/fields/blocks/links/footer），避免纯结构化通知被静默跳过。
- iframe 桥接兼容：`ui/index.html` 从 URL hash 读取 `mp_bridge_nonce` 并随 `ready`/`resize`/`request` 回传，兼容宿主 v1.0.16 与强制 nonce 的宿主 main。
- 每次发版需同步更新：`manifest.yaml` 版本、`plugin.go` 的 `pluginVer`、`registry.json` 版本与包校验值、仓库二进制与安装包。

### 下一版本（宿主 main `94a9913`，v1.0.18 预期）审计与适配

- **iframe 首屏高度修复**：修复 Bridge v2 握手门禁下初始 `resize` 早于 `ready` 被宿主丢弃、随后被 2 秒同高度节流延迟到约 2–3 秒后才展开的问题（首屏只显示宿主默认高度）。现在高度上报函数在 `readySent` 前直接返回，`sendReadyToHost` 在 v2/窗口两条握手路径成功后均重置 `lastSentHeight`/`lastSentAt` 并立即用 `setTimeout` 补发真实高度；补 `ui_bridge_ready_test.go` 回归测试。
> 本轮保持 `min_core_version` 与权限不变，发布版本升至 `1.0.34`；新字段均为可选消费，旧宿主（v1.0.17）下卡片行为不变。

- **#562 `download.added` 标题回退**：解析 `title_is_fallback`。为 `true` 时 `title` 只是回退资源名，不再当作干净媒体标题：干净标题优先取 `title_year`（「任务」行），资源名（`torrent_title`，缺失时回退 `title`）只展示一次为「种子」行，避免「任务」「种子」重复或把资源名误标为媒体标题；`title_year` 为空时仅展示「种子」一行；若 `title_year` 与资源名等价也只展示一次。旧宿主无该字段时保持原「任务（title_year>title>种子名兜底）+ 种子」行为。`download.added` 同时解析 `media_source`/`media_id`，仅当来源为 TMDB 且为纯数字 ID 时安全推导 `tmdbid` 用于元数据补全/链接。
- **#568 `transfer.complete` 上下文**：解析 `media_source`/`media_id`/`episode_group`。TMDB 来源可安全推导 `tmdbid` 用于元数据补全与 TMDB 链接；非 TMDB 来源（douban/bangumi 等）在 `metadata:read` 权限内无法安全映射 TMDB，不参与补全，仅以「媒体标识：来源:ID」展示；`episode_group` 以「剧集组」展示（旧宿主为空不新增行）。
- **#570 宿主 TMDB 结构化字段**：`GetTMDBMetadata` 补全在剧集卡片中新增「连载状态」（`Status`，常见值本地化为 已完结/已取消/连载中/制作中/计划中/试播集，未知值原样展示）、「下集」（`NextEpisodeToAir` → `SxxExx（播出日期）`）；无下集时以「最新集」展示 `LastEpisodeToAir`。电影卡片不展示剧集字段；旧宿主这些字段为空时不新增任何行，卡片内容与既有测试一致。
- **#563/#569 Init 审计结论（不改为强制 reason 分支）**：MeowMsg 的 `Init` **不写配置**（无 `ConfigSave`、无一次性开关）、**不获取长动作锁**（插件没有 `runMu`/长动作互斥）；其耗时上界为 `stopWorker` 等待旧 worker 退出 ≤1.5s + `store.Load` ≤5s + 宿主能力探测 ≤2s ≈ 8.5s，远低于宿主 30s Init 预算。`config_convergence` 轮会幂等重载配置/状态并重启 worker，不产生配置回写，因此无需额外分支；旧宿主空 reason 行为一致。新增测试固定「Init 不写配置且快速返回」基线。
- **通知分类与 Fail-Closed 提醒**：现有通知分类/回退矩阵与 `notice.message` 行为不变。宿主对 `admin`/`off` 范围分类 Fail-Closed 不广播 `notice.message`；本轮由 B 组把 `SubscribeReminder` 默认 `msgtype` 调整为「订阅」（`Subscribe`）并对遗留 `Plugin`/`插件` 做一次性迁移——若管理员仍显式选择「插件」类型，宿主默认仅通知管理员，MeowMsg 不会收到该类订阅提醒（需在宿主通知设置中调整投递范围）。本插件对此不做任何特判。
- **测试**：新增 `v1018_audit_test.go`（`title_is_fallback` 重复/等价/缺省/旧宿主、TMDB 身份推导、`transfer.complete` 媒体标识/剧集组/TMDB 推导、`Status`/`Next`/`Last` 消费与电影/旧宿主回退、Init 不写配置审计）；既有测试保持通过。
