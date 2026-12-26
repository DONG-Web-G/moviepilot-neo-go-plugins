# MeoW消息通知（MeowMsg）— Neo binary 插件

参考 **XIGUA 的 MeoW 消息通知 2.13.0**（MoviePilot V3 插件）的功能清单，在 **MoviePilot Neo Plugin API v1（Go binary 插件）** 上重新设计的 MeoW 推送插件。

> 这不是 1:1 移植：原插件是 V3 的 Python 插件 + Vue 联邦前端，本插件是 Neo 的 Go binary 插件 + 声明式 JSON UI Schema，并受 Neo 宿主能力（`HostClient`）边界约束。相同点与降级项见下文「与 MeoW 2.13.0 的差异与降级项」。功能设计参考自 MeoW消息通知（作者 XIGUA，`wangtao6616-gif/MoviePilot-Plugins-XIGUA`），未复用其代码或资源文件。

## 能力一览

| 能力 | 实现方式（Neo 能力） |
| --- | --- |
| MeoW 推送 | `HostClient.NetFetch` POST `{server}/{昵称}?msgType=html&htmlHeight=N`（JSON：`title`、`msg`、`imgUrl`、`category`、`url`）。需要宿主 `net.fetch.v1` 特性与 `metadata:read` 授权（宿主 `/host/v1/net/fetch` 的权限门禁即 `metadata:read`） |
| 宿主通知转发 | 订阅 `notice.message`（`notify:read`），按 `mtype` 分类过滤、可跳过定向通知、按开关转发 |
| 业务事件直连卡片 | 订阅 `transfer.complete`、`subscribe.matched`、`download.added`、`media.scraped`，生成字段表格卡片；带 TMDB ID 时用 `GetTMDBMetadata`（`metadata:read`）补全 HTTPS 海报、评分、类型、简介（10 分钟内存缓存） |
| 富文本 / HTTPS 图片 | 白名单 HTML 清洗器 + 基础 Markdown 转换器；`<img>`/主图仅接受 HTTPS，拒绝 `javascript:`、`data:`、`http://`、事件属性、`style`/`class`、`script` 等 |
| 分档降级 | `full`（完整 HTML 卡片）→ `mini_html`（极简保图，仅在有主图时生成）→ `summary`（纯文本摘要）→ `compact`（560 单元短摘要）。预计超限的档位跳过；仅在 MeoW 明确返回 413（HTTP 状态码或业务码）时切到下一档 |
| 失败回退（新增） | 可选配置 `fallback_channel`：MeoW 明确未送达时用 `HostClient.SendMessage`（`notify:send`）经宿主通知渠道回退发送纯文本；未确认结果默认不回退 |
| 历史与统计 | KV 持久化：最近 30 条推送记录、累计成功/失败、今日计数（可超过 30，历史被截断时显示 `N+` 下限）、最近推送时间 |
| 两步清空 | `/history/clear` 登记（60 秒 TTL + 记录总数快照）→ `/history/clear/confirm` 校验期间无新推送后永久清空并重置统计；`/history/clear/cancel` 取消 |
| 消息类型过滤 | `msgtypes` 多选（资源下载、整理入库、订阅、站点、115风控、媒体服务器、手动处理、插件、系统），留空接收全部；未标明 `mtype` 按「系统」；同时作用于宿主通知与业务事件 |
| 测试发送 | 顶部「发送测试」动作 `/test`，以及配置项 `test_on_save`（保存后自动推送测试卡片并复位开关）；测试卡片含字段表格 + 折叠详情 + 纯文本回退，计入历史统计 |
| 定时统计 | manifest `cron_jobs`：`daily_stats`，`0 55 23 * * *`（每天 23:55）→ 写入每日快照（保留 `stats_keep_days` 天）；开启 `daily_report_enabled` 时同时推送「MeoW 每日推送统计」卡片 |
| 手动发送 | 插件动作 `/send`；MCP 工具 `send_notice`（`/mcp/send_notice`）；工作流动作 `send_notice`（`/workflow/send_notice`）；跨插件导出 `send_notice`（`/send_notice`）；UI「手动发送」表单 |
| 声明式 UI | `ui.mode: json_schema`，`UISchema()` 返回 KPI + 5 个标签页（概览 / 配置 / 推送记录 / 手动发送 / 运行日志），完整列出 28 个配置项与全部操作 |

### 权限声明（manifest）

`config:read`、`config:write`、`kv:read`、`kv:write`、`notify:read`、`notify:send`、`metadata:read`

- `metadata:read`：宿主 `net/fetch` 与 `metadata/tmdb` 两个桥端点的统一权限门禁（宿主实现如此，不是插件额外要求）。
- `notify:read`：订阅 `notice.message` 必需的权限。
- `notify:send`：仅用于可选的宿主渠道回退（`fallback_channel`）；Neo 的通知网关只支持 `telegram | wechat | apppush | webhook`，**没有 MeoW 渠道**，所以 MeoW 推送不能走 `SendMessage`。

## 文件

| 文件 | 说明 |
| --- | --- |
| `manifest.yaml` | Plugin API v1 清单：事件、权限、导出、工作流动作、MCP 工具、定时任务、`ui.mode: json_schema` |
| `main.go` | `pluginsdk.Serve(newPlugin())` 入口 |
| `plugin.go` | `Plugin` 结构、`Init/Stop/RuntimeStatus`、动作路由、配置保存、手动发送、异步事件 worker、四类业务事件卡片、定时统计、TMDB 缓存 |
| `config.go` | 28 项强类型配置、规范化与校验、分类归一化、展示文案 |
| `render.go` | 卡片构建（auto/rich/html/text）、按需精简 CSS、HTML 文档、高度近似估算、UTF-16/JSON 包预算、档位选择与载荷 |
| `sanitize.go` | 白名单 HTML 清洗器与 URL 安全校验 |
| `markdown.go` | 基础 Markdown → HTML、`字段：值` 表格识别与渲染 |
| `history.go` | 内存 + KV 存储：历史、统计、今日计数、两步清空、每日快照 |
| `meow.go` | MeoW 推送客户端（`NetFetch`）、响应/错误分类、413 分档重试、宿主渠道回退 |
| `schema.go` | 声明式 JSON UI Schema：KPI、顶部动作、5 个标签页、配置/发送表单字段 |
| `*_test.go` | 单元测试、假宿主测试、真实 `HostClient` + 模拟宿主 UDS 集成测试、官方一致性套件 |

## 配置项（28 项，`/config` GET/POST）

| 键 | 类型 | 默认 | 说明 |
| --- | --- | --- | --- |
| `enabled` | boolean | `false` | 启用插件（关闭时插件空闲，不处理事件/Cron） |
| `server` | text | `https://api.chuckfang.com` | MeoW 服务器地址（http/https，无账号信息/查询/锚点） |
| `nickname` | text | 空 | MeoW 昵称；不能含斜杠、`.`/`..`、不可见字符 |
| `icon_url` | text | 空（MP 官方图标） | 通知图标，http/https |
| `default_category` | text | `插件` | 手动发送默认分类，最多 10 字 |
| `notice_enabled` | boolean | `true` | 转发宿主 `notice.message` |
| `msgtypes` | multiselect | `[]` | 接收的通知类型，留空全部 |
| `include_directed` | boolean | `false` | 同时转发带 `userid`/`username` 的定向通知 |
| `dedup_seconds` | number | `0` | 相同通知去重窗口（0–600 秒，0=关闭） |
| `event_transfer` | boolean | `true` | `transfer.complete` → 整理入库卡片 |
| `event_subscribe` | boolean | `true` | `subscribe.matched` → 订阅卡片 |
| `event_download` | boolean | `true` | `download.added` → 资源下载卡片 |
| `event_scraped` | boolean | `true` | `media.scraped` → 媒体服务器卡片 |
| `enrich_metadata` | boolean | `true` | 事件补查 TMDB 海报/评分/类型/简介 |
| `tmdb_image_mirror` | text | 空（关闭） | TMDB 图片镜像前缀（HTTPS），如 `https://tmdb.melonhu.cn/img` |
| `render_mode` | select | `auto` | `auto` 智能适配 / `rich` 富文本优先（普通多行「字段：值」转表格）/ `html` 强制 HTML 卡片 / `text` 始终纯文本 |
| `layout_mode` | select | `auto` | `auto`（有主图即左图右文）/ `portrait` 左图右文 / `landscape` 上图下文 |
| `card_width` | number | `260` | 180–500，卡片宽度校准（vp） |
| `rich_width` | number | `89` | 70–100，富文本宽度（%） |
| `body_font_size` | number | `11` | 9–20，详情正文字号（px@校准宽度） |
| `html_height` | number | `0` | 0=自动估算；1–2000 固定 `htmlHeight` |
| `use_proxy` | boolean | `true` | `NetFetch` 是否复用宿主全局代理（宿主未配置代理时仍直连） |
| `request_timeout` | number | `10` | 3–30 秒（宿主 net/fetch 上限 30 秒） |
| `fallback_channel` | select | 空（关闭） | `telegram` / `wechat` / `apppush` / `webhook`，MeoW 明确未送达时回退 |
| `fallback_on_uncertain` | boolean | `false` | 未确认（超时/5xx）时是否也回退（可能重复） |
| `test_on_save` | boolean | `false` | 保存后发送图文测试并自动复位 |
| `daily_report_enabled` | boolean | `false` | 23:55 定时统计后推送统计卡片（分类「系统」） |
| `stats_keep_days` | number | `60` | 7–365，每日快照保留天数 |

## 动作 / API

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| GET | `/config` | 返回规范化后的完整配置（UI 表单 `data_action`） |
| POST | `/config` | 校验并保存配置；`test_on_save=true` 时发送测试卡片并复位开关 |
| GET | `/overview` | 就绪状态、今日/累计/成功/失败/受理率/最近推送/图文占比/告警列表 |
| GET | `/history` | 统计、最近 30 条记录（含 `status` 展示字段）、每日快照行、待确认清空请求 |
| POST | `/history/clear` | 登记清空请求（60 秒内有效；TTL 内新推送会使确认被拒绝） |
| POST | `/history/clear/confirm` | 校验后永久删除记录并重置统计 |
| POST | `/history/clear/cancel` | 取消待确认请求 |
| GET | `/stats`、`/stats/daily` | 统计与每日快照（`daily` 数组供表格渲染） |
| POST | `/stats/run` | 立即汇总每日快照（不推送报告） |
| POST | `/test` | 发送测试卡片（启用 + 已配置 + 能力满足时才可发送） |
| POST | `/send`、`/send_notice`、`/mcp/send_notice` | 手动发送：`title`、`text`、`rich_message`、`rich_message_format`（`markdown`/`html`）、`image`/`poster`、`link`、`category`、`render_mode`、`layout_mode`（另兼容 UI 表单的 `send_*` 键） |
| POST | `/workflow/send_notice` | 工作流动作：解包 `{action_id, params, context}`，可从 `context.poster/backdrop/image/still` 拾取 HTTPS 海报 |

手动发送/测试的响应 `data` 为推送结果对象：`{ok, uncertain, tier, mode, height, code, source, detail, fallback}`。

## 声明式 UI（`UISchema`）

- **顶部 KPI（每次加载实时计算）**：今日推送（含累计与图文占比）、受理率（成功/失败数）、失败/未确认、最近推送（含当前版式策略）。
- **顶部动作**：`发送测试`（`/test`，刷新）、`立即统计`（`/stats/run`，刷新）。
- **概览**：运行状态告警（已就绪 / 未就绪原因）、分档降级与统计口径说明、每日统计表（`/stats/daily` → `daily`）。
- **配置**：5 个表单分组（基础连接 / 通知来源 / 排版与卡片 / 降级与回退 / 测试与统计），均 `data_action=/config`、`submit_action=/config`，字段级 `help`/`min`/`max`/`step`/`options`/`visible` 提示完整；字段键集合与 `Config.ToMap()` 完全一致（有测试保证）。
- **推送记录**：待确认清空提示（登记后动态出现）、最近推送记录表（`/history` → `history`，列：时间/分类/标题/版式/高度/状态/说明）、操作条（清空记录、确认清空、取消清空，均带确认弹窗）。
- **手动发送**：表单（标题、正文、富文本内容、富文本格式、HTTPS 图片、跳转链接、分类、排版/布局覆盖）提交到 `/send`；说明区块列出 API/MCP/工作流入口。
- **运行日志**：`log_stream`，`log_scope=plugin:MeowMsg`。

> 宿主声明式渲染器的固定行为：表单提交按钮统一显示为「保存配置」；所有表单字段（含「手动发送」的 `send_*` 键）会合并进每个动作按钮的请求体（服务端忽略无关键）；该表单区块的说明文字已注明「提交即发送，不修改插件配置」。

## 分档降级与统计口径（与 2.13.0 对齐的部分）

- 预算常量：消息包 `4096` UTF-16 单元、信封预留 `384`、摘要上限 `560`、摘要后缀 `"\n（此通知为摘要）"`；`bodyBudget = (4096-384-json(url)-json(icon)-json(category))/2 - json(title)`，`json(s)` 计入引号/反斜杠/控制字符转义与代理对。
- 档位生成：`full`（HTML 卡片或纯文本）、`mini_html`（有主图时生成；保留同一主图 + 90 单元摘要），预计不超预算才进入尝试列表；都没进入尝试且正文超 560 单元时先 `summary`，最后总是 `compact`。
- 重试：仅明确 413（HTTP 413 / 业务码 413）切下一档；429、4xx、业务失败不重试；超时、网络异常、408、5xx、响应格式异常标记 `uncertain=true`（计入失败，记录为「未确认」）。
- 提示文案：HTTP/业务码 200/400/401/403/404/413/429 的中文提示与 2.13.0 一致；精简档位不截断长链接（超 350 单元整条省略），超长图标回退默认图标；非 `full` 档位标题裁剪到 72 单元。
- 记录：每条通知只记一次（最终档位、版式、高度、状态、说明）；最近 30 条最新在前；`success/failed/day_count/day_partial/last_time`；今日计数可超过 30，日切换后从历史重新计数，历史滚满且累计更多时显示 `N+`。
- 版式命名：左图右文 / 上图下文 / 通知富文本 / 富文本卡片 / 纯文本；极简保图为「极简保图 · 左图右文/上图下文」；摘要档为「摘要纯文本」、高度 0。

## 与 MeoW 2.13.0 的差异与降级项（如实说明）

1. **没有 Agent 可回复通道**：V3 版的 `taskId`、`replyOptions`、`X-MeoW-Reply-Enabled`、手机回复拉取/关闭任务/续期、AI 智能体工具注册等均未实现（Neo 插件 SDK 无 Agent 框架，`NetFetch` 也不能读取响应头里的自定义字段）。替代：MCP 工具 `send_notice` 供外部智能体调用。
2. **转发宿主通知拿不到富文本**：Neo `notice.message` 载荷只有 `channel/mtype/title/text/image/link/userid/username`，没有 `rich_message`/`rich_message_format`。因此「转发宿主通知」只能基于纯文本与 HTTPS 图片生成卡片；`字段：值` → 表格只在 `rich`/`html` 模式下生效（2.13.0 的 `rich` 模式也转换旧模板）。真正富文本需经 `/send`、MCP、工作流或插件自有业务事件传入。
3. **未实现图片比例探测**：无 32KiB 文件头解析、证书校验、1 小时成功/30 秒失败缓存；`layout_mode=auto` 时「智能双布局」等价于「有主图即左图右文（2:3 竖版裁剪）」；`landscape` 需显式选择。
4. **无双图切换（原位切图）与模板封面提取**：仅一张主图（`image`/`poster`/TMDB `poster_path`）；富文本模板中的 `<img>` 只作为正文图片保留，不会提升为卡片主图；`buttons` 仅支持 URL 外链按钮（最多 6 个），`callback_data` 按钮被丢弃。
5. **高度为近似估算**：按假设视口 360px、正文字号 vw、行数估算 + 表格/按钮附加，不渲染测量；未实现竖版长表续排、标题合并、长文通栏切换等 `_fit_*` 逻辑。可用 `html_height` 固定高度覆盖。
6. **消息包精简策略更简单**：只做「预计超限跳过 + 413 换档」，未实现 2.13.0 的多轮段落合并/缩短文字/减少按钮与副图的预算适配。
7. **富文本清洗器是独立实现**：保留标签白名单（p/br/hr/div/span/b/strong/i/em/u/s/del/ins/mark/small/sub/sup/code/pre/blockquote/ul/ol/li/a/img/h1-h4/table/thead/tbody/tfoot/tr/th/td/details/summary/figure/figcaption/section），属性仅 `a[href,title]`、`img[src(https),alt,title]`、`th/td[colspan,rowspan]`、`details[open]`、`ol[start]`；`class`/`style`/`bordered`/`compact` 等属性一律剥离，表格样式由内置 CSS 提供；`style`/`script`/`iframe`/`svg`/`form` 等连同内容丢弃；`javascript:`/`data:`/`http://` 图片和相对链接被拒绝。Markdown 仅支持标题、粗体/斜体/删除线、行内代码、围栏代码、链接/图片、自动链接、列表、引用、分隔线；Markdown 中的原始 HTML 按文本转义。
8. **锁屏与 CSS 不是逐像素复刻**：保留「干净摘要 + 零宽占位换行 + `<style>` + 卡片」结构、按需精简 CSS 与深色模式，但样式规则为本插件自写。
9. **TMDB 镜像默认关闭**：2.13.0 默认把 `image.tmdb.org` 换成第三方镜像；本插件默认不替换，需显式配置 `tmdb_image_mirror`（HTTPS 前缀）。
10. **图片仅 HTTPS**：2.13.0 接受 http/https；本插件按需求收紧为 HTTPS，HTTP 图片被丢弃（通知降级为无图或纯文本）。
11. **定时统计与回退渠道是新增能力**：2.13.0 没有独立的每日定时统计/报告推送，也没有宿主渠道回退；这两项按本次任务要求在 Neo 版新增，口径已在配置说明中标注。
12. **事件处理为异步队列**：宿主 `/_internal/event` 投递硬超时 2 秒，`OnEvent` 只做过滤并入队（容量 64，满则丢弃并告警），由后台 worker 以 45 秒超时调用 `NetFetch` 推送；`Stop` 时最多等待 1.5 秒，未处理事件计入日志。
13. **工作流自动取图有限**：仅在 `context` 顶层存在 `poster`/`backdrop`/`image`/`still` 且为 HTTPS 时使用；不解析任意上游节点输出结构。
14. **依赖宿主实现细节**：`net.fetch.v1` 缺失或未授予 `metadata:read` 时，`Init` 后会被能力门禁拦截并明确告知（不发起请求）；能力探测失败（老宿主无 `/host/v1/capabilities`）时乐观尝试并在失败时给出原因。
15. **go.mod 的 `replace` 为工作区路径**：与同仓库其他 Go 插件一致，当前指向 `../../../neo-meow-notify/vendor/github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk`；发布/独立构建前应改为 SDK 模块版本或 vendored 依赖。

## 构建与测试

```bash
cd plugins/meowmsg

# 依赖：Go 1.19+（本地验证使用 1.27.5），Windows/Linux 均可
go vet ./...
go test ./...

# 交叉编译 Linux amd64（已实测通过）
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o meowmsg .
tar -czf meowmsg-1.0.0-linux-amd64.tar.gz manifest.yaml meowmsg
```

测试覆盖（`go test ./...` 全绿，另在 Windows 临时目录用 `meowmsg.exe` 跑通官方 `conformance.Run` 全部 10 项检查）：

- `sanitize_test.go` / `markdown_test.go`：HTML 清洗、URL 策略、Markdown、字段表识别与转义；
- `render_test.go`：UTF-16/JSON 预算、四种排版模式、HTTPS 图片与镜像、高度估算、档位选择与各档载荷、紧凑模式省略长链接；
- `history_test.go`：统计、跨天、30 条上限与 `N+` 下限、两步清空（取消/过期/新推送拒绝/仅统计）、每日快照与裁剪、持久化失败容错；
- `meow_test.go`：推送成功、请求形状、413 逐档降级（HTTP 与业务码）、413 耗尽、各类 4xx/5xx/429/408/异常响应/网络与策略错误、回退渠道、未配置不记录、能力门禁；
- `plugin_test.go`：配置规范化（28 项全覆盖、类型容错、非法值拒绝）、manifest 校验、Init/Stop/RuntimeStatus、UI Schema 完整性与动作可达性、配置保存与 `test_on_save`、`/send`/MCP/工作流/UI 表单/测试、历史与统计动作、通知过滤（定向/类型/去重）、四类业务事件与 TMDB 补全/缓存/镜像、每日统计 Cron 与报告、文案辅助；
- `integration_test.go`：真实 `*pluginsdk.HostClient` 经 Unix Socket 对模拟宿主桥完成 Init → `/test` → KV → 异步事件 → `/config` → 重启恢复 → 两步清空全链路；
- `conformance_test.go`：官方一致性套件（Linux/macOS 运行；Windows 跳过，已用临时清单人工验证通过）。

## 尚未执行的事项

- 未提交 git、未修改 `registry.json` / 根 `README.md`、未打包发布归档、未安装到任何 Neo 实例。
- 发布前需：确认 SDK 依赖来源（`go.mod` 的 `replace`）、构建 `linux/amd64`（及需要的 arm64）产物、在 `registry.json` 增加 `MeowMsg` 条目（id `MeowMsg`、version `1.0.0`、artifact url/size/sha256）。
