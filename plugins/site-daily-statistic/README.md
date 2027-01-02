# 站点每日数据统计（SiteDailyStatistic）

> 上游目录与版本关系说明（本轮复核）：`xiangt920` 仓库无 `plugins.v3/`。`plugins/sitedailystatistic` 是 **v3.4**（MP v1 接口，10 项配置、插件 KV 历史 `PluginData`、自抓站点页面），`plugins.v2/sitedailystatistic` 是 **`plugins.v2` 演进线后续版本 v4.0**（MP v2 接口，精简为 `enabled/onlyonce/dashboard_type/notify_type` 4 项配置、读 `SiteUserData` 表最近日期与「最近日期减 1 个自然日」基线、按域名匹配、监听 `SiteRefreshed` 事件发通知，`package.v2.json` 历史链为 `3.4 → 3.5 → … → 4.0`）。本插件配置面/魔力值/未读/移除失效等能力对应 v3.4 全量功能集（宿主快照 + 插件 KV 按日快照），饼图增量指标过滤（仅 `>0` 进饼图，避免 v3.4 负值未归零导致负饼块）与 v4.0 一致，并已用 Python 对拍验证。

> MoviePilot Neo Go 插件，版本 `1.0.10`。移植自 `xiangt920/MoviePilot-Plugins` 的 `SiteDailyStatistic` **v3.4**（V3 插件目录 `plugins/sitedailystatistic/__init__.py`，上游作者 **Xiang**，上游 main `9fc46e1de4ac362f85984379e062e6c6d799b24f`）。
> 本插件不抓取站点页面、不使用 Playwright / SiteFetch / NetFetch，只读取宿主已采集的站点用户快照，并按日保存到插件 KV 后复刻上游的展示、增量与通知逻辑。

### 1.0.10 残缺快照字段级保护

- 站点返回的新快照字段明显缺失时沿用上次有效值，避免站点改版把残缺值写成真实 0/空：上传/下载量（单调累计值）归零而历史为正、等级/注册时间为空、魔力值归零而历史为正时保留旧值并记 INFO 日志。
- 魔力值沿用旧值时标记 `bonus_unknown`，明细表显示「未知」，数据页提示列出魔力值未知站点；拿到有效快照后自动恢复正常值并清除标记。
- 新增残缺快照字段保留与恢复单测。

### 1.0.9 未配置通知渠道时站点通知失败降级为 INFO 提示

- **问题**：宿主未配置任何通知渠道（或未启用「站点」分类）时，每次刷新/保存触发的站点汇总/预警通知都会返回「通知渠道未匹配或未启用」并按 WARN 记录，日志持续刷错误但实际属于部署配置缺失。
- **修复**：`sendSiteNotification` 识别「通知渠道未匹配或未启用 / 通知渠道未注册 / 没有匹配的可发送通知渠道」等配置缺失原因，改记 INFO「未配置可用通知渠道，跳过站点通知（如需接收请到 Neo 设置→通知渠道 添加渠道并勾选「站点」分类）」；其他真实发送错误仍记 WARN。新增 `notify_reason_test.go`。

### 1.0.8 区分「做种体积未知」与真实 0，避免残缺快照覆盖已知值

- **问题（宿主 #651 / 本插件实测）**：宿主 NexusPHP 解析器对 UBits 自定义货币名「U币」、星陨阁「星焱」未识别，且未解析「当前活动 ↑N ↓M」做种格式导致做种数/用户名回落误抓（UBits `username` 为空、`bonus=4`，星陨阁 `bonus=0`）；观众老式补体积接口返回空体导致 `SeedingSizeKnown=false`（体积未知），而插件此前忽略 `SeedingSizeKnown` 将未知直接写为 `0`。
- **保护修复**：
  - 当 `snap.SeedingSizeKnown` 显式为 `false`（或兼容未带该字段的旧宿主时「做种数 > 0 且体积 ≤ 0」）时，落盘写入 `seeding_size_unknown: true` 并标记为未知，明细表做种体积列展示 **「未知」** 而非误导性的 `0.0B`；总量卡的体积合计跳过未知站点。宿主后续刷新拿到真实体积后自动恢复精确数值。
  - 快照 `Username` 为空串时，保留最近一次非空历史用户名，避免空串覆盖已知值（仍无历史值时按上游语义显示「未知」）。
  - 数据页图表下方提示同步列出「做种体积暂未获取（显示“未知”，不作 0 统计）」的站点名。
- **宿主根因跟踪**：已向 `4Nest/moviepilot-neo-go` 提交 Issue **#651** 修复宿主解析器对 U币 / 星焱、`id=..&hash=` 链接、当前活动 ↑↓ 图标与观众 `torrents.php?mytorrent=seeding` `data-size-bytes` 的解析。
- 新增 `unknown_fields_test.go` 覆盖未知体积不当作 0、明确 0 仍显示 0、空用户名保留历史值等契约。

### 1.0.7 订阅宿主站点快照刷新事件自动同步，修复部分站点数据陈旧/缺失

- **问题实测**：插件原仅按配置 cron（默认每天 01:05）读取一次宿主缓存快照；凌晨 01:05 宿主快照仍是昨日 21:52 的 `updated_day`，被原样写入 `daily_2027-01-01`，与昨日 `daily_2026-12-31` 数值完全相同，导致今日增量全为 0、饼图站点消失；白天宿主 03:14/09:14 等刷新快照后插件也不会自动同步，造成“有些站点数据获取不了”。NAS 实测 11:42 手动触发刷新后 9 个站点立即全部拿到 `2027-01-01` 最新快照。
- **修复**：新增订阅宿主保留事件 `site.userdata.refreshed`（权限复用已授予的 `site:userdata:read`，**不新增任何权限**，不走高危 `site:userdata:refresh`）：收到事件后在后台防抖（15 秒）同步 `refreshAllSiteDataOpts`，更新插件每日 KV；`OnEvent` 立即返回满足宿主 2 秒投递硬超时；停用插件或 `Stop`/重载时取消待执行同步。事件后台同步为静默模式（`allowNotify=false`），不会因宿主多次刷新快照而反复发送汇总/分享率/未读通知。
- **展示说明**：数据页图表下方新增提示，明确饼图仅展示增量大于 0 的站点（全部站点见明细表）；当某站点快照日期仍早于今日存储日期时列出该站点名称与快照日期，方便定位站点自身刷新失败。
- **测试**：新增 `events_sync_test.go`（OnEvent 立即返回、防抖合并、更新 KV、静默不通知、禁用忽略）并更新 manifest Events 断言；权限集合保持不变。

### 1.0.6 手机端数据页自然滚动与状态主题色修正

- **手机端数据页（≤768px）**：取消锁定面板高度的内部滚动，改为上半部分（指标卡、今日上传/下载饼图）与明细表随页面自然滚动；饼图高度在手机端压缩为 200px，明细表横向滑动且不再被压成只剩表头，右侧内嵌自动隐藏滚动条在手机端隐藏（改由页面滚动承担）。桌面端全屏 + 上半固定 + 内嵌自动隐藏滚动条保持不变。
- **主题色修正**：`--success`/`--error` 原引用宿主不存在的 `--status-success`/`--status-error` 导致恒用兜底值，改为回退引用宿主真实令牌 `--status-ok`/`--status-err`。
- **仪表盘小屏**：补充 `max-width:600px` 媒体查询（边距、栅格间距、饼图高度自适应）。
- 更新 `TestDataPageFullscreenAndEmbeddedScrollbarContract` 断言覆盖手机端与状态令牌标记。

### 1.0.5 数据页全屏铺满与内嵌自动隐藏滚动条

- **数据页全屏布局**：数据页（`body.is-data-view`）按宿主面板可用高度（`--mp-panel-available-height`）铺满并内部滚动；页签、4 张总量卡与今日上传/下载饼图固定在上半部分，低高度面板下按高度媒体查询自动压缩饼图（≤860px / ≤740px / ≤640px）以保留明细表可视区域。
- **明细表内部滚动**：9 列站点明细表放入 `.table-card` 圆角卡片，`.table-wrap` 独立纵向/横向滚动并隐藏原生滚动条，表头 `position: sticky` 固定在卡片顶部。
- **右侧内嵌自动隐藏滚动条**：新增 `.sds-scrollbar` 自定义细滚动条，仅滚动/拖拽时显示（`is-visible`），停止滚动 900ms 后淡出隐藏；支持拖拽 thumb、`ResizeObserver` 与窗口尺寸变化同步几何。
- **Bridge 高度上报**：数据页上报面板可用高度（`avail`），配置页继续按内容高度自适应；切换页签或重新渲染表格后刷新滚动条几何并保持隐藏。
- **测试**：新增 `TestDataPageFullscreenAndEmbeddedScrollbarContract` 锁定全屏布局、内部滚动与内嵌滚动条静态契约。

### 1.0.4 第三轮终极联动审查更新（宿主 main c89204b）

- **配置保存迁移宿主 CAS**：新增 `config_cas.go`，`saveConfig`、`Init` 一次性开关复位、`persistSelection`、`persistSelectionDisabled` 四处配置写入全部改用 `ConfigGetWithRevision` + `ConfigSaveIfMatch`（保留 live 扩展键、412/409 冲突重试 3 次、缺 revision 拒绝、绝不回退 `ConfigSave`），`hostAPI` 移除 `ConfigSave`。
- 新增 CAS 回归测试；复核站点快照/统计聚合、KV 历史、通知与前端 Bridge v2/仪表盘路由一致，上游核心逻辑未改动。

## 功能

- 复刻上游配置表单：启用、发送通知、立即运行一次、执行周期、队列数量、统计类型、仪表板组件、统计站点（多选 chips）、站点未读消息、移除失效站点；默认值与上游 `get_form` 一致。
- 复刻上游详情页：4 张总量卡（VAvatar 内使用上游 `plugin_icon/{upload,download,seed,database}.png` 图标）、2 个今日增量饼图、9 列站点明细表；无数据时只显示「暂无数据」。
- 复刻上游仪表盘：按 `dashboard_type` 显示 `today`（仅饼图）/`total`（仅总量卡）/`all`（总量卡 + 饼图）。
- 按日持久化上游字段（`upload/username/user_level/join_at/download/ratio/seeding/seeding_size/leeching/bonus/url/err_msg/message_unread/updated_at`）。
- 通知：完成汇总（标题「站点数据统计」、按（增量）上传量降序、仅含上传或下载 >0 的站点）、站点未读消息提醒（仅未读数量变化时）、分享率 <1 预警；`notify` / `sitemsg` 分别控制。
- 定时：按 `cron` 动态注册刷新任务（默认 `5 1 * * *`；留空时生成 00:01–01:00 的随机一次触发，含 `0 1 * * *`；任务 id 固定为 `SiteDailyStatistic`）；每日 `59 23 * * *` 保存并推进增量基线。禁用时动态 cron 返回空。
- 远程命令：`/site_daily_statistic`（`manifest.commands` + `events: [plugin.action]` + `OnEvent`），先发「开始刷新站点数据 ...」→ 刷新 → 发「站点数据刷新完成！」，消息带命令来源的 `channel/userid/chat_id`。
- 动作：`/refresh`、`/save`、`/state`、`/config`、`/ping`、`/refresh_by_domain_daily`；`HandleAction` 与 iframe 代理（`ServeProxyHTTP`）同时支持。
- UI：`ui/index.html` 采用 Bridge v2 nonce + MessagePort（v1 回退）、ready→resize 顺序；提供「数据 / 配置」双页签；`ui/dashboard.html` 为自定义 iframe 仪表盘（`mode: esm`）。

## 配置项

| 键 | 默认值 | 说明 |
|---|---|---|
| `enabled` | `false` | 启用插件 |
| `notify` | `true` | 刷新完成时发送「站点数据统计」汇总通知 |
| `onlyonce` | `false` | 立即运行一次；读取成功后自动复位为 `false` 并异步刷新 |
| `cron` | `5 1 * * *` | 5 段 Vixie Cron；留空时在 00:01–01:00 随机生成一次触发（等价上游 `TimerUtils.random_scheduler`，间隔 1..60 分钟） |
| `queue_cnt` | `5` | 上游线程池并发数；Neo 仅读宿主快照，无站点请求并发，保留配置（见“限制”） |
| `statistic_type` | `all` | `all` 全量（通知显示当日累计）；`add` 增量（通知减去 `last_update_time` 基线） |
| `dashboard_type` | `today` | `today` 今日数据 / `total` 汇总数据 / `all` 所有数据 |
| `statistic_sites` | `[]` | 站点 ID 多选；为空表示全部非公开启用站点；Init 与刷新按宿主站点列表清理并回写（按站点列表顺序归一），全部失效时自动禁用；ListSites 失败/暂空时保护现有选择 |
| `sitemsg` | `true` | 站点未读消息数量变化时发送提醒 |
| `remove_failed` | `false` | 移除失效站点：`false` 时缺快照站点保留当日旧值（当日为空时沿用上一已存日期数据）；`true` 时从空开始、丢弃缺快照站点 |

严格校验（Neo 新增）：Cron 必须是合法 5 段表达式（留空允许）；`statistic_type` 仅 `all`/`add`；`dashboard_type` 仅 `today`/`total`/`all`；`queue_cnt` 允许 `0~100000`（上游 `_queue_cnt` 原样保存，仅在并发时以 `int(x or 5)` 回退 5；Neo 无并发、不产生行为差异）。`/config` 保存遇到任何非法项（含非法站点 ID）直接拒绝；Init 走宽松解析：非法配置项告警并回退默认，`statistic_sites` 逐项忽略非法 ID、保留有效项（对齐上游过滤语义）。
缺失键按 `get_form` 默认值补齐；上游 `init_plugin` 对缺失键取 `config.get(...)`（`None`/falsy），差异见“限制 15”。

## 数据来源与算法

数据源：

- `HostClient.ListSites()` → `GET /host/v1/sites`（`site:read`）：站点选项、名称、域名、公开/启用状态。
- `HostClient.ListSiteUserData()` → `GET /host/v1/sites/user-data`（`site:userdata:read`）：每站最新成功快照。
- 插件 KV（`kv:read/kv:write`）：`daily_<YYYY-MM-DD>`（当日 `map[站点名]SiteData`）、`daily_index`（日期索引）、`last_update_time`（增量基线日期）。

刷新流程（`/refresh`、命令、`onlyonce`，等价上游 `refresh_all_site_data(save=False)`）：

1. 读取 `ListSites`，过滤 `Public` 与未启用站点；按 `statistic_sites` 过滤；清理已删除站点（与 Init 相同的归一/全部失效禁用逻辑）。
2. 读取 `last_update_time`：仅当 `statistic_type=add` 或 `remove_failed=false` 时读取并加载基线；`all+remove_failed=true` 不读取、不携带基线（见“限制 11”）。
3. 读取今日已存数据与上一已存日期；`remove_failed=false` 时：今日已存非空→保留本次刷新站点的今日旧值；今日已存为空（新一天首轮）→以上一已存日期中本次刷新站点的数据作为初始值（保留旧 `updated_at`，近似上游进程内存 `_sites_data` 的跨日保留，v3.1/v3.2）；`remove_failed=true` 时从空开始。未读提醒的 prev 另按“当日已存→若空/缺站点则上一已存日期”取值。
4. 读取 `ListSiteUserData` 并按 `site_id` 合并；`updated_at` 取宿主 `updated_day`（无则 `updated_at[:10]`，再否则今日）；缺失快照的站点按 `remove_failed` 语义保留或丢弃。
5. 每个站点更新前：未读数量变化 → 未读提醒；`0 < ratio < 1` → 分享率预警。
6. 按 `notify` 生成并发送汇总通知（含缺快照但保留旧值的站点；`updated_at` 早于今日时站点名后加 `（日期）`）。
7. 保存今日数据。
8. 推进 `last_update_time`：存在基线且 `save=true`（23:59 保存任务）→ 保存 `last_update_time=今日`；或 `statistic_type=add` 且尚无基线 → 保存 `last_update_time=今日`。

`/save`（23:59 任务）与 `/refresh` 的唯一差异是 `save=true`：有基线时将 `last_update_time` 推进到今日（`all+remove_failed=true` 不读取也不推进）。`onlyonce` 使用 `/refresh` 语义，在插件初始化 3 秒后执行（上游 `BackgroundScheduler` 行为）。

初始化（`init_plugin` 对齐）：
- 配置解析后，若 `statistic_sites` 非空且 `ListSites` 成功且非空，则按当前站点列表过滤并**按站点顺序归一**，有变化才回写配置；全部选中站点失效时清空选择、禁用插件并复位 `onlyonce`；清理不改动 `onlyonce`。`convergence` Init 跳过清理，避免与宿主收敛循环重复写配置。
- 留空 `cron` 时每次非 convergence Init 重新生成随机时刻（上游每次重建 `get_service` 都重算）。
- 非 convergence Init 会取消上一轮尚未触发的 `onlyonce` 定时器（对应上游 `init_plugin` 开头 `stop_service()`）；`convergence` 保留本次刚安排的定时器。

展示算法（`/state`）：

- 最新日期 = `today`，次新日期 = `yesterday`（来自 KV 日期索引；不要求是日历昨日，与上游 V3 一致）。
- 总量卡：对最新日期全部站点求和；大小用 `formatCompactSize`，做种数用千分位。小容量按上游 V3 `format_compact_size` 显示为 `N.0B`（`0→0.0B`、`1→1.0B`、`1023→1023.0B`）；负数走字符串分支（`-1→-1B`）。
- 今日饼图：对每个站点计算 `today - yesterday`（昨日缺站点时直接取今日值，负值归 0）；仅保留增量 >0 的站点；`labels` 顺序与最新日期按上传降序的站点顺序一致；`series = round(bytes/1024³, 1)`；标题 `今日上传（{today}）共 {round(sum,2)} GB`（无站点时总量显示 `0`）。
- 明细表：按上传量降序；用户名/等级为空显示「未知」；分享率按 V3 前端 `{{ config?.text }}` 的 JS 数字显示：`0→0`、`0.85→0.85`、`2.0→2`、`1e-7→1e-7`（整数不带 `.0`）；魔力 `f'{bonus:,.1f}'`。

`formatCompactSize` 复刻 MoviePilot V3 `StringUtils.str_filesize = format_compact_size`（`app/foundation/size.py`，默认 precision=2）：`0→0.0B`、`1→1.0B`、`1023→1023.0B`、`1024→1.0K`、`1536→1.5K`、`1048576→1.0M`、`1024^4→1.0T`、`1024^4-1→1024.0G`、`-1→-1B`。通知文案逐字符保留上游的【汇总】、【站点】、`上传量：`、`下载量：` 与 `————————————` 分隔符；分享率预警文案里的 `分享率 {ratio}` 仍用 `formatPyFloat` 近似 Python `str(float)`（整数会带 `.0`；极小值不转指数形式），与页面表格的 JS 数字显示不同。

## 远程命令与按域名刷新 API

远程命令（对应上游 `get_command`）：

- 命令：`/site_daily_statistic`；动作标识 `site_daily_statistic`；`manifest.commands` 声明，manifest `events` 仅声明 `plugin.action`（不新增权限）。
- `OnEvent` 兼容 `action` 或 `command` 字段；非本插件动作直接忽略。执行顺序：发送「开始刷新站点数据 ...」→ `refreshAllSiteData(save=false)` → 成功则发送「站点数据刷新完成！」；两条消息带 `channel/userid/chat_id`，不指定 `mtype`（宿主归入「插件」默认通知分类，对应上游 `post_message(channel=..., title=..., userid=...)` 未传 `mtype`）。
- 与上游差异：宿主单次事件投递硬超时 2s，因此刷新与回执在后台协程执行；刷新失败时只记录日志、不发完成气泡（上游未捕获异常同样不会继续）；宿主运行态 `enabled` 跟随插件 `enabled` 配置，配置禁用时命令不会被宿主列出/投递（`/refresh`、`/save`、`/refresh_by_domain_daily` 动作路由在进程运行时可继续调用，`OnCron` 以 `enabled` 闸门保护）；上游禁用时 `PluginAction` 处理器仍可能响应命令。

按域名刷新 API（对应上游 `get_api` 的 `GET /refresh_by_domain_daily`）：

- 路径：`GET /api/v1/plugin/SiteDailyStatistic/action/refresh_by_domain_daily?domain=<域名>`；manifest `action_routes` 显式声明 `min_role: admin`、`timeout_seconds: 300`。
- 鉴权：由宿主 `RequireAdmin` 完成——管理员 JWT，或全局 `API_TOKEN` 经 `X-API-KEY` / `?apikey=` / `?token=`（`?apikey=` 与上游 query 参数一致，因此上游式调用 `...?domain=x&apikey=<API_TOKEN>` 可用）。插件不自行校验 `apikey`（无法读取宿主 `API_TOKEN`）；使用管理员 JWT 而不带 `apikey` 也会成功（上游会判“API密钥错误”）。
- 语义：`domain` 先归一化（去协议/路径/端口/`www.`，大小写不敏感）再与宿主站点 `domain` 精确匹配，不接受站点 ID 或站点名称；找到后读取该站最新成功快照，按上游顺序触发未读提醒（若 `sitemsg`）与分享率预警（`0<ratio<1`），不发送汇总通知，**不写每日 KV、不改当日数据/基线**（上游 `refresh_by_domain` 也只更新内存 `_sites_data`）。
- 返回：`{success, message, data}`；成功 `message="站点 {domain} 刷新成功"`，失败文案对齐上游（`站点 {domain} 不存在` / `站点 {domain} 刷新数据失败，未获取到数据`）；缺少 `domain` 时返回 `缺少 domain 参数`。`data` 是脱敏站点快照（与每日数据同字段）并补 `site_id/site_name/site_domain`，不含上游 `to_dict()` 的解析器内部/凭据字段。
- 与上游差异：路径多了 `/action/` 段；鉴权模型见上；不能触发真实抓取，只能读取宿主最近成功快照；重复调用时未读 prev 仍取当日/上一日已存数据，同一未读数可能重复提醒（上游进程内更新后可抑制）。

## 限制与降级（重要）

1. **不主动触发站点抓取（保持快照语义）**：宿主每 6 小时执行内置「站点数据刷新」`SiteChain.RefreshAllUserData`；插件 `/refresh`、命令、`onlyonce`、23:59 任务与 `/refresh_by_domain_daily` 读取宿主最近一次快照（最多约 6 小时延迟，受宿主调度与站点熔断影响）。上游在刷新时实时抓取页面，Neo 不复刻 Playwright / `siteuserinfo` 抓取。当前宿主 main 已新增 `POST /host/v1/sites/user-data/refresh`（权限 `site:userdata:refresh`，带冷却限流，超频返回 429），但属新增高危权限且与插件 cron/手动刷新叠加易触发 429；本插件为保持权限集合不变、避免重复授权弹窗与上游统计流程漂移，暂不接入该端点。
2. **只读最新快照，不读历史**：`/host/v1/sites/user-data` 只返回每站最新一条；插件用自己的 KV 按日累积。若插件在 23:59 后/整天未运行，该日历史可能缺失；`siteuserdata` 表实际保留历史行，若宿主提供按日历史查询可完全替代插件自存。宿主快照可能是昨日成功数据，通知中会以 `（日期）` 后缀标注，页面不显示该后缀。
3. **未读消息正文不可得**：宿主快照只提供 `message_unread` 数量（严禁返回正文）。本插件使用上游回退文案：`站点 {name} 收到 {n} 条新消息，请登陆查看`（仅标题、无正文）。宿主另有每 30 分钟「站点站内信巡检」会发送正文通知，可能与本提醒重复；建议在宿主侧统一去重或提供可选未读摘要。Neo 宿主解析器不产生上游的 `99999` 未读哨兵，因此未做特殊跳过。
4. **失败站点/错误信息最小投影**：`ListSiteUserData` 不暴露原始 `err_msg`；#590 之后最近刷新失败的站点可带 `last_refresh_ok=false`、`last_error_code`（脱敏枚举）与 `last_refresh_at`：有历史成功快照时保留原数值与 `updated_day`（插件按陈旧日期正常统计），从未成功时仅返回站点身份+失败状态（`updated_day`/`updated_at` 为空）。插件已识别后者并视为“无可用快照”，不会把全 0 占位值伪造成当日数据；`remove_failed` 为近似：`false` 时缺快照站点保留当日已存值，当日已存为空（新一天首轮）时沿用上一已存日期数据；`true` 时从空开始丢弃。旧宿主不返回 `last_refresh_ok`（`nil`）时维持原行为。
5. **`queue_cnt` 不产生效果**：Neo 不发起站点请求，仅读宿主快照；配置保留以维持表单一致，并说明其并发语义已由宿主内置刷新任务承担。
6. **无 `CustomSites` / 站点优先级**：上游站点选项/刷新对象包含 `CustomSites` 配置，并按 `list_order_by_pri()` 排序；Neo 仅统计宿主受管站点（`/host/v1/sites`），站点选项与 `statistic_sites` 归一顺序采用宿主 `ListSites` 返回顺序（无优先级字段）。
7. **远程命令差异**：上游 `get_command` 经 `PluginAction` 事件广播；Neo 用 `manifest.commands` 精准投递到本插件，`events` 仅 `plugin.action`（无新增权限）。消息回执不指定 `mtype`（归入「插件」默认分类），插件在收到后台协程中发送并检查 `success`/`message` 结果（避免 2s 事件投递超时）。宿主 #617（PR #623）已支持透传 `chat_id` 并在命令上下文（`DispatchPluginCommand` 入队授权、15 分钟非滑动 TTL）内允许「插件」分类回执回到原群 `ChatID`；插件两条回执均在 5 分钟超时预算内发出并同时携带 `UserID`/`ChatID`（超出 TTL 时宿主按 Fail-Closed 策略回退 `UserID`/管理员目标）。本插件依赖最低宿主版本原生支持的 #616（PR #625）：`channel="web"` 同步写入 Web 消息中心 `message` 表（`Action=1`）并在响应体返回结果；插件直接按原始 `channel="web"` 携带原 `UserID`/`ChatID` 发送并检查 `err` 与 `Success`，不做任何 `channel=""` 回退或外部渠道外推，失败仅记录 WARN 日志。完成事件 `PluginAction action=sitedailystatistic_refresh_complete` 仍未广播（最小权限集不含 `event:emit`）。插件 `enabled=false` 时宿主不列出/不投递命令（`mp.enabled` 取自插件运行态），上游禁用时处理器仍可能响应。
8. **按域名 API 差异**：见上节；路径为 `/api/v1/plugin/SiteDailyStatistic/action/refresh_by_domain_daily`，鉴权由宿主 admin/API_TOKEN 完成，不能触发抓取，不落盘，`data` 为脱敏快照。
9. **无 `SiteDeleted` 事件**：Neo 公共事件不包含站点删除；插件在 Init（非 convergence）与下次刷新时按 `ListSites` 清理选择集合并按站点顺序归一后写回，全部失效时自动禁用并复位 `onlyonce`（上游仅在 SiteDeleted 事件中禁用；若站点在插件停机期间被删，上游重启后会清空选择但仍保持启用并转而统计全部站点，Neo 选择禁用）。若宿主 `ListSites` 返回空或失败，不会误清空选择（保护性跳过）；`ListSites` 仅部分缺失时按站点已删除处理，属无 SiteDeleted 事件的近似；配置页会过滤已不存在的站点选项，保存时一并清理。
10. **首日无基线**：首日昨日数据为空，饼图直接显示今日累计（与上游 `__sub_dict` 行为一致）；这并非 bug。若上一已存日期也不存在，`remove_failed=false` 无旧值可沿用。
11. **上游 `all + remove_failed` 崩溃已修正**：上游在该组合下读取基线分支被跳过，稍后引用 `last_update_time` 抛 `UnboundLocalError`；Neo 按“未绑定视为空”处理：该组合不读取基线、`/refresh` 与 `/save` 均不推进 `last_update_time`、不携带基线。
12. **UI 容器与资源差异**：上游 V3 由前端分别展示 `get_form` 配置页与 `get_page` 详情页；Neo 插件详情页只挂载一个 iframe，本插件以「数据 / 配置」双页签承载（默认数据页，参照 HDHaven 约定），字段顺序、栅格、文案、卡片/图表/表格结构保持上游布局。指标卡图标由内联 SVG 改为上游 `plugin_icon/{upload,download,seed,database}.png`（取自 `_upstream-v3/MoviePilot-Plugins-main/icons/`，即上游卡片 `./plugin_icon/*.png` 对应的资源），放在 `ui/plugin_icon/`；打包时必须使用 `--all-ui-assets`（或等价方式）递归包含 `ui/` 资源，否则只有 `ui/index.html`。页签与操作栏属于 Neo 容器适配，不是上游内容。
13. **饼图实现**：上游使用 `VApexChart`（ApexCharts）；Neo 无 ApexCharts 依赖，使用内联 SVG 饼图 + 图例，配色取 ApexCharts 默认色系近似，高度/列宽/标题/无数据文案与上游一致。
14. **存储上限**：KV 单 key ≤ 8MB；本插件单日数据序列化超过 7MB 时拒绝写入并报错；日期索引最多保留 3650 天（约 10 年），超出后删除最旧日期 key（上游不删除历史，但页面只读最新两个日期）。
15. **配置缺失键与类属性默认值**：上游 `init_plugin` 对缺失键（或显式 `null`）`config.get(k)` 得 `None`（`notify/sitemsg/remove_failed` 为 falsy，`statistic_type` 视为全量，`cron` 为空→随机，`dashboard_type or "today"`）；`config` 为空时使用类属性 `_notify=False/_sitemsg=True/_cron=""`。Neo 统一按 `get_form` 默认值补齐（`notify=true/sitemsg=true/cron="5 1 * * *"/statistic_type=all`）；正常保存的配置含全部 10 键，仅在外部部分写入或旧配置缺键时可见差异。
16. **字段与排序细节**：`url` 取宿主 `site.Domain`（上游为完整 `site_url`，宿主 ListSites 不暴露 URL）；`updated_at` 取宿主快照 `updated_day`（上游实时抓取时写抓取当日）；`err_msg` 恒为空字符串；API `data` 为脱敏快照（上游 `to_dict()` 含解析器/凭据字段）。通知中并列上传量按上传量→下载量→站点名稳定排序（上游用 `upload + rand/1000`，rand 为线程完成序的内存插入下标，上游本身不确定）；页面表格/饼图并列上传量按站点名排序（上游保留存储顺序的稳定排序）。
17. **仪表盘**：`ui.dashboard_widget` 使用 `mode: esm` + `iframe_entry: ui/dashboard.html` + `mount_protocol: iframe`，由宿主以 `surface="dashboard"` 的沙箱 iframe 挂载（社区插件）。未设置 `enabled_config_key`（上游无开关），沿用宿主默认启用语义；`refresh_interval_sec: 60` 与宿主默认值一致（上游 `get_dashboard` 的 `attrs={}` 未声明自动刷新）。打包发布时需使用 `--all-ui-assets`（或等价参数）确保 `ui/dashboard.html` 与 `ui/plugin_icon/*.png` 被包含。
18. **禁用时的 23:59 保存任务**：上游 `get_service()` 无论是否 `enabled` 都会追加 `SiteDailyStatistic00`（`59 23 * * *`）保存任务（上游边界问题）；Neo 按既定约定在插件禁用时返回空动态 cron，不注册/不执行刷新与保存任务（`OnCron` 也以 `enabled` 闸门保护）。

## 宿主 Issue 候选（附证据）

1. `POST /host/v1/sites/user-data/refresh` 已在宿主 main 实现（`host_bridge.go`，需 `site:userdata:refresh` 权限与冷却限流）；后续若接入，应使用 `HasHostFeature("site.userdata_refresh.v1")` 门控并对 429/不支持回退到快照读取。
2. 新增 `GET /host/v1/sites/user-data/history?from=&to=`（每日每站取最后成功快照）；可替代插件自存，消除插件停机导致的历史空洞，并支撑 v2 4.0 风格历史聚合。
3. 可选提供未读消息摘要（独立权限/长度/数量限制），或明确由宿主站内信巡检统一负责并在快照中标注，避免重复提醒。
4. 失败状态最小投影已由 `last_refresh_ok`/`last_error_code`/`last_refresh_at` 提供；插件已消费 `last_refresh_ok` 跳过无历史成功快照的失败占位行（原始 `err_msg` 因安全脱敏仍不开放）。
5. 插件命令回执桥（原 Issue #616/#617）已在宿主 PR #625/#623 修复并作为最低宿主版本原生依赖：`channel="web"` 同步落 Web 消息表并返回 `Delivered=1`，`chat_id` 在命令授权 TTL 内可投回原群；插件始终原样直达发送、失败绝不回退或外推。

## 测试与构建

已执行：

```powershell
$root='C:\Users\华为\Documents\deepseek-harness\default-workspace'
$env:TMP=Join-Path $root '.t'; $env:TEMP=$env:TMP
$env:GOSUMDB='off'; $env:CGO_ENABLED='0'; $env:GOCACHE=Join-Path $root '.t\gocache'
Push-Location (Join-Path $root 'moviepilot-neo-go-plugins\plugins\site-daily-statistic')
& (Join-Path $root '.toolchain\go1.27.5\bin\go.exe') test -mod=mod -count=1 -timeout=300s -v ./...
& (Join-Path $root '.toolchain\go1.27.5\bin\go.exe') vet -mod=mod ./...
Pop-Location
```

结果：`go test` **顶层 47 项 / 含子用例 49 项 PASS / 0 FAIL / 0 SKIP**；`go vet` 通过；`ui/index.html` 与 `ui/dashboard.html` 内联脚本均通过 Node `--check`；改动的 Go 文件 `gofmt -l` clean。

测试覆盖：manifest 与 builtin 同步（含 `icon`、`events: [plugin.action]`、`commands: /site_daily_statistic`、`action_routes: /refresh_by_domain_daily`）、最小权限/路由/cron；配置默认值/解析/校验/站点 ID 宽松保留有效项、`statistic_sites` 归一与全部失效、Init 清理（含 onlyonce 不被消费、ListSites 失败/空保护、convergence 跳过、随机 cron 重算、重新初始化取消遗留 onlyonce 定时器）；`formatCompactSize` 精确边界（含 `0.0B/1.0B/1023.0B/1024.0K/1.0K/1.0T/-1B`）、魔力/分享率（JS 数字语义含指数）/GB/千分位格式化；`__sub_dict` 增量与负值归零、首日基线、饼图排序/标题/无数据；汇总通知全量/增量/陈旧日期/空值；刷新落盘、公开/禁用站点过滤、`statistic_sites` 清理与全部失效自动禁用、`remove_failed` 近似、新一天缺快照沿用上一日数据、当日已有数据不回退、未读 prev 跨日不重复提醒、`notify`/`sitemsg` 开关、`onlyonce`、add 模式基线与 23:59 保存、`all+remove_failed` 不读取/不推进基线；`/site_daily_statistic` 命令事件（开始/完成气泡、通道/用户/会话、仅 command 兼容、非本插件忽略）、`/refresh_by_domain_daily` 成功/失败/通知/不落盘/代理路由/域名归一；`HandleAction` / `ServeProxyHTTP` / `UISchema`；UI 上游文案/栅格/表格/图表/Bridge v2 与 ready→resize、卡片 `plugin_icon` 图片引用与 PNG 有效性、`0.0B` 占位。

构建（Linux amd64，输出文件名与 manifest `binary` 一致）：

```powershell
$env:GOOS='linux'; $env:GOARCH='amd64'
& (Join-Path $root '.toolchain\go1.27.5\bin\go.exe') build -mod=mod -trimpath -ldflags '-s -w' -o sitedailystatistic .
```

打包（需包含 `ui/dashboard.html`、`ui/plugin_icon/*.png` 与 `icon.png`）：

```powershell
python _port-upstream/tools/package_plugin.py --plugin-dir moviepilot-neo-go-plugins/plugins/site-daily-statistic --all-ui-assets
```

## 文件清单

- `manifest.yaml` / `manifest.go`：插件清单与内置镜像（`min_core_version: 1.0.17`，权限最小集，`events: [plugin.action]`、`commands: /site_daily_statistic`、Hybrid iframe + 自定义 iframe 仪表盘）。
- `config.go`：配置模型、默认值、宽松解析（Init 回退）、严格保存校验与 `statistic_sites` 归一。
- `store.go`：KV 日期索引/单日数据/上一已存日期回退/`last_update_time`，7MB 单日保护、3650 天清理。
- `refresh.go`：上游快照合并、`remove_failed`/`statistic_sites`、Init 清理、旧数据沿用、通知、`last_update_time` 语义。
- `api.go`：`/refresh_by_domain_daily` 单站刷新语义（域名归一、快照读取、未读/分享率提醒）。
- `state.go`：`/state` 视图、总量卡、今日增量饼图、明细行。
- `format.go`：`formatCompactSize`（V3 `format_compact_size` 语义）、魔力/分享率（页面 JS 数字/通知 Python 浮点）/GB/千分位格式化。
- `plugin.go`：生命周期、动态 cron、`onlyonce`、命令事件、动作、代理、配置保存。
- `ui.go`：声明式 UISchema 回退。
- `ui/index.html`：数据/配置双页签（Bridge v2/v1、ready→resize、内联 SVG 饼图、上游 `plugin_icon` 卡片图标）。
- `ui/dashboard.html`：自定义 iframe 仪表盘（按 `dashboard_type` 渲染）。
- `ui/plugin_icon/{upload,download,seed,database}.png`：上游卡片图标（取自 `_upstream-v3/MoviePilot-Plugins-main/icons/`）。
- `ui_bridge_ready_test.go` / `ui_test.go` / `audit_test.go` / 其余 `*_test.go`：测试。
- `icon.png`：上游插件图标 `Collabora_A.png`。
