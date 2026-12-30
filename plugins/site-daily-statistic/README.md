# 站点每日数据统计（SiteDailyStatistic）

> MoviePilot Neo Go 插件。移植自 `xiangt920/MoviePilot-Plugins` 的 `SiteDailyStatistic` **v3.4**（V3 插件目录 `plugins/sitedailystatistic/__init__.py`，上游作者 **Xiang**，上游 main `9fc46e1de4ac362f85984379e062e6c6d799b24f`）。
> 本插件不抓取站点页面、不使用 Playwright / SiteFetch / NetFetch，只读取宿主已采集的站点用户快照，并按日保存到插件 KV 后复刻上游的展示、增量与通知逻辑。

## 功能

- 复刻上游配置表单：启用、发送通知、立即运行一次、执行周期、队列数量、统计类型、仪表板组件、统计站点（多选 chips）、站点未读消息、移除失效站点；默认值与上游一致。
- 复刻上游详情页：4 张总量卡（总上传量/总下载量/总做种数/总做种体积）、2 个今日增量饼图、9 列站点明细表；无数据时只显示「暂无数据」。
- 复刻上游仪表盘：按 `dashboard_type` 显示 `today`（仅饼图）/`total`（仅总量卡）/`all`（总量卡 + 饼图）。
- 按日持久化上游字段（`upload/username/user_level/join_at/download/ratio/seeding/seeding_size/leeching/bonus/url/err_msg/message_unread/updated_at`）。
- 通知：完成汇总（标题「站点数据统计」、按增量上传量排序、仅含上传或下载 >0 的站点）、站点未读消息提醒、分享率 <1 预警；`notify` / `sitemsg` 分别控制。
- 定时：按 `cron` 动态注册刷新任务（默认 `5 1 * * *`；留空时在 0–1 点随机生成一次触发）；每日 `59 23 * * *` 保存并推进增量基线。禁用时动态 cron 返回空。
- 动作：`/refresh`、`/save`、`/state`、`/config`、`/ping`；`HandleAction` 与 iframe 代理（`ServeProxyHTTP`）同时支持。
- UI：`ui/index.html` 采用 Bridge v2 nonce + MessagePort（v1 回退）、ready→resize 顺序；提供「数据 / 配置」双页签；`ui/dashboard.html` 为自定义 iframe 仪表盘（`mode: esm`）。

## 配置项

| 键 | 默认值 | 说明 |
|---|---|---|
| `enabled` | `false` | 启用插件 |
| `notify` | `true` | 刷新完成时发送「站点数据统计」汇总通知 |
| `onlyonce` | `false` | 立即运行一次；读取成功后自动复位为 `false` 并异步刷新 |
| `cron` | `5 1 * * *` | 5 段 Vixie Cron；留空时生成 0–1 点随机一次触发（等价上游 `TimerUtils.random_scheduler`） |
| `queue_cnt` | `5` | 上游线程池并发数；Neo 仅读宿主快照，无站点请求并发，保留配置（见“限制”） |
| `statistic_type` | `all` | `all` 全量（通知显示当日累计）；`add` 增量（通知减去 `last_update_time` 基线） |
| `dashboard_type` | `today` | `today` 今日数据 / `total` 汇总数据 / `all` 所有数据 |
| `statistic_sites` | `[]` | 站点 ID 多选；为空表示全部非公开启用站点；已删除站点会被清理，全部失效时自动禁用 |
| `sitemsg` | `true` | 站点未读消息数量变化时发送提醒 |
| `remove_failed` | `false` | 移除失效站点：`true` 时当日数据中不含本次快照缺失的站点；`false` 时保留当日旧值 |

与上游一致的严格校验：Cron 必须是合法 5 段表达式（留空允许）；`statistic_type` 仅 `all`/`add`；`dashboard_type` 仅 `today`/`total`/`all`；`queue_cnt` 允许 `0~100000`（0/空按上游 `or 5` 语义回退使用 5）。

## 数据来源与算法

数据源：

- `HostClient.ListSites()` → `GET /host/v1/sites`（`site:read`）：站点选项、名称、公开/启用状态。
- `HostClient.ListSiteUserData()` → `GET /host/v1/sites/user-data`（`site:userdata:read`）：每站最新成功快照。
- 插件 KV（`kv:read/kv:write`）：`daily_<YYYY-MM-DD>`（当日 `map[站点名]SiteData`）、`daily_index`（日期索引）、`last_update_time`（增量基线日期）。

刷新流程（`/refresh`，等价上游 `refresh_all_site_data(save=False)`）：

1. 读取 `ListSites`，过滤 `Public` 与未启用站点；按 `statistic_sites` 过滤；清理已删除的站点 ID（全部失效则禁用插件并停止）。
2. 读取 `last_update_time` 对应基线；`statistic_type=add` 或 `remove_failed=false` 时加载。
3. 读取今日已存数据；`remove_failed=false` 时保留本次刷新站点的旧值，`true` 时从空开始。
4. 读取 `ListSiteUserData` 并按 `site_id` 合并；`updated_at` 取宿主 `updated_day`；缺失快照的站点按 `remove_failed` 语义保留或丢弃。
5. 每个站点更新前：未读数量变化 → 未读提醒；`0 < ratio < 1` → 分享率预警。
6. 按 `notify` 生成并发送汇总通知。
7. 保存今日数据；若原有基线且 `save=true`（23:59 保存任务），或 `statistic_type=add` 且尚无基线，则保存 `last_update_time=今日`。

`/save`（23:59 任务）与 `/refresh` 的唯一差异是 `save=true`：有基线时将 `last_update_time` 推进到今日。`onlyonce` 使用 `/refresh` 语义，在插件初始化 3 秒后执行（上游 `BackgroundScheduler` 行为）。

展示算法（`/state`）：

- 最新日期 = `today`，次新日期 = `yesterday`（来自 KV 日期索引；不要求是日历昨日，与上游 V3 一致）。
- 总量卡：对最新日期全部站点求和；大小用 `formatCompactSize`，做种数用千分位。
- 今日饼图：对每个站点计算 `today - yesterday`（昨日缺站点时直接取今日值，负值归 0）；仅保留增量 >0 的站点；`labels` 顺序与最新日期按上传降序的站点顺序一致；`series = round(bytes/1024³, 1)`；标题 `今日上传（{today}）共 {round(sum,2)} GB`（无站点时总量显示 `0`）。
- 明细表：按上传量降序；用户名/等级为空显示「未知」；分享率 0 显示 `0`；魔力 `f'{bonus:,.1f}'`。

`formatCompactSize` 复刻 MoviePilot `format_compact_size`（默认 precision=2）：`0→0B`、`1023→1023B`、`1024→1.0K`、`1536→1.5K`、`1048576→1.0M`、`1024^4→1.0T`。通知文案逐字符保留上游的【汇总】、【站点】、`上传量：`、`下载量：` 与 `————————————` 分隔符。

## 限制与降级（重要）

1. **无法主动刷新站点**：宿主每 6 小时执行内置「站点数据刷新」`SiteChain.RefreshAllUserData`；插件 `/refresh`、`onlyonce`、23:59 任务只能读取宿主**最近一次**成功快照（最多约 6 小时延迟，受宿主调度与站点熔断影响）。上游在刷新时实时抓取页面，Neo 不复刻 Playwright / `siteuserinfo` 抓取。宿主已有 `SiteChain.RefreshAllUserData` / `RefreshSingleUserData` 与管理员 API `POST /api/v1/site/userdata/refresh`，但未暴露给插件桥；建议宿主新增 `POST /host/v1/sites/user-data/refresh`（及可选历史查询）以达成真正等价。
2. **只读最新快照，不读历史**：`/host/v1/sites/user-data` 只返回每站最新一条；插件用自己的 KV 按日累积。若插件在 23:59 后/整天未运行，该日历史可能缺失；`siteuserdata` 表实际保留历史行，若宿主提供按日历史查询可完全替代插件自存。
3. **未读消息正文不可得**：宿主快照只提供 `message_unread` 数量（严禁返回正文）。本插件使用上游回退文案：`站点 {name} 收到 {n} 条新消息，请登陆查看`（仅标题、无正文）。宿主另有每 30 分钟「站点站内信巡检」会发送正文通知，可能与本提醒重复；建议在宿主侧统一去重或提供可选未读摘要。
4. **失败站点/错误信息不可得**：`ListSiteUserData` 自动过滤失败行，且不暴露 `err_msg`。`remove_failed` 为近似：缺快照站点在 `false` 时保留当日旧值、在 `true` 时丢弃；首次即失败的站点不会显示为 0 值/错误行。上游的线程级失败重试、`_sites_data[site].err_msg` 与逐站错误日志不在 Neo 复刻范围内。
5. **`queue_cnt` 不产生效果**：Neo 不发起站点请求，仅读宿主快照；配置保留以维持表单一一致，并说明其并发语义已由宿主内置刷新任务承担。
6. **无 `CustomSites`**：上游站点选项/刷新对象包含 `CustomSites` 配置；Neo 仅统计宿主受管站点（`/host/v1/sites`）。
7. **无上游 API / 命令**：上游 `GET /refresh_by_domain_daily?domain=&apikey=` 依赖宿主 `API_TOKEN`；Neo 无法读取该 token，改由管理员动作路由 `/refresh`、`/save` 触发（`/api/v1/plugin/SiteDailyStatistic/action/refresh`），不提供 `apikey` 校验。上游 `/site_daily_statistic` 命令依赖 `plugin.action` 事件订阅；按本轮 `events` 留空约定未注册命令，改由 cron、`onlyonce`、动作路由触发。上游完成后广播的 `PluginAction action=sitedailystatistic_refresh_complete` 亦未广播（最小权限集不含 `event:emit`）。
8. **无 `SiteDeleted` 事件**：Neo 公共事件不包含站点删除；插件在下次刷新时按 `ListSites` 清理选择集合并写回，全部失效时自动禁用。若宿主 `ListSites` 暂时返回空，不会误清空选择（保护性跳过）；配置页会过滤已不存在的站点选项，保存时一并清理。
9. **首日无基线**：首日昨日数据为空，饼图直接显示今日累计（与上游 `__sub_dict` 行为一致）；这并非 bug。
10. **上游 `all + remove_failed` 崩溃已修正**：上游在该组合下 `last_update_time` 未绑定会抛 `UnboundLocalError`；Neo 初始化为空值并安全完成。
11. **UI 容器差异**：上游 V3 由前端分别展示 `get_form` 配置页与 `get_page` 详情页；Neo 插件详情页只挂载一个 iframe，本插件以「数据 / 配置」双页签承载（默认数据页，参照 HDHaven 约定），字段顺序、栅格、文案、卡片/图表/表格结构保持上游布局。页签本身属于 Neo 容器适配，不是上游内容。
12. **饼图实现**：上游使用 `VApexChart`（ApexCharts）；Neo 无 ApexCharts 依赖，使用内联 SVG 饼图 + 图例，配色取 ApexCharts 默认色系近似，高度/列宽/标题/无数据文案与上游一致。
13. **存储上限**：KV 单 key ≤ 8MB；本插件单日数据序列化超过 7MB 时拒绝写入并报错；日期索引最多保留 3650 天（约 10 年），超出后删除最旧日期 key（上游不删除历史，但页面只读最新两个日期）。
14. **`dashboard_widget` 说明**：`ui.dashboard_widget` 使用 `mode: esm` + `iframe_entry: ui/dashboard.html` + `mount_protocol: iframe`，由宿主以 `surface="dashboard"` 的沙箱 iframe 挂载（社区插件）。未设置 `enabled_config_key`（上游无开关），沿用宿主默认启用语义。打包发布时需使用 `--all-ui-assets`（或等价参数）确保 `ui/dashboard.html` 被包含。

## 宿主 Issue 候选（附证据）

1. 新增 `POST /host/v1/sites/user-data/refresh`（支持 `site_id`/`domain`/空=全部），复用 `SiteChain.RefreshAllUserData/RefreshSingleUserData`、限流与审计；让 `/refresh`、`onlyonce`、23:59 任务与上游“实时刷新后统计”一致。
2. 新增 `GET /host/v1/sites/user-data/history?from=&to=`（每日每站取最后成功快照）；可替代插件自存，消除插件停机导致的历史空洞，并支撑 v2 4.0 风格历史聚合。
3. 可选提供未读消息摘要（独立权限/长度/数量限制），或明确由宿主站内信巡检统一负责并在快照中标注，避免重复提醒。
4. 在 `site.userdata.v1` 增加只读 `err_msg`/失败状态投影，用于失败站点展示与 `remove_failed` 精确语义。
5. 现有管理员 API `POST /api/v1/site/userdata/refresh` 可作为上述桥端点的实现基础（证据：`internal/api/routes_sites_search.go` 的 `handleSiteUserDataRefresh`；`internal/chain/site.go` 的 `RefreshAllUserData`/`RefreshSingleUserData`；`internal/pluginhost/host_bridge.go` 目前仅实现 `GET /host/v1/sites/user-data`）。

## 测试与构建

已执行：

```powershell
$root='C:\Users\华为\Documents\deepseek-harness\default-workspace'
$env:TMP=Join-Path $root '.t'; $env:TEMP=$env:TMP
$env:GOSUMDB='off'; $env:CGO_ENABLED='0'; $env:GOCACHE=Join-Path $root '.t\gocache'
Push-Location (Join-Path $root 'moviepilot-neo-go-plugins\plugins\site-daily-statistic')
& (Join-Path $root '.toolchain\go1.27.5\bin\go.exe') test -mod=mod -count=1 -timeout=300s ./...
& (Join-Path $root '.toolchain\go1.27.5\bin\go.exe') vet -mod=mod ./...
Pop-Location
```

结果：`go test` **30 项 PASS / 0 FAIL / 0 SKIP**；`go vet` 通过；`ui/index.html` 与 `ui/dashboard.html` 内联脚本均通过 Node `--check`；`gofmt` 已执行。

测试覆盖：manifest 与 builtin 同步、最小权限/路由/cron/命令为空；配置默认值/解析/校验/站点 ID 解析；`formatCompactSize` 精确边界、魔力/分享率/GB 格式化；`__sub_dict` 增量与负值归零、首日基线、饼图排序/标题/无数据；汇总通知全量/增量/陈旧日期/空值；刷新落盘、公开/禁用站点过滤、`statistic_sites` 清理与全部失效自动禁用、`remove_failed` 近似、未读/分享率/`notify`/`sitemsg` 开关、`onlyonce`、add 模式基线与 23:59 保存、`all+remove_failed` 不崩溃；`HandleAction` / `ServeProxyHTTP` / `UISchema`；UI 上游文案/栅格/表格/图表/Bridge v2 与 ready→resize。

构建（Linux amd64，输出文件名与 manifest `binary` 一致）：

```powershell
$env:GOOS='linux'; $env:GOARCH='amd64'
& (Join-Path $root '.toolchain\go1.27.5\bin\go.exe') build -mod=mod -trimpath -ldflags '-s -w' -o sitedailystatistic .
```

## 文件清单

- `manifest.yaml` / `manifest.go`：插件清单与内置镜像（`min_core_version: 1.0.17`，权限最小集，Hybrid iframe + 自定义 iframe 仪表盘）。
- `config.go`：配置模型、默认值、宽松解析（Init 回退）与严格保存校验。
- `store.go`：KV 日期索引/单日数据/`last_update_time`，7MB 单日保护、3650 天清理。
- `refresh.go`：上游快照合并、`remove_failed`/`statistic_sites`、通知、`last_update_time` 语义。
- `state.go`：`/state` 视图、总量卡、今日增量饼图、明细行。
- `format.go`：`formatCompactSize`、魔力/分享率/GB/千分位格式化。
- `plugin.go`：生命周期、动态 cron、`onlyonce`、动作、代理、配置保存。
- `ui.go`：声明式 UISchema 回退。
- `ui/index.html`：数据/配置双页签（Bridge v2/v1、ready→resize、内联 SVG 饼图与图标）。
- `ui/dashboard.html`：自定义 iframe 仪表盘（按 `dashboard_type` 渲染）。
- `ui_bridge_ready_test.go` / `ui_test.go` / 其余 `*_test.go`：测试。
- `icon.png`：上游插件图标 `Collabora_A.png`。
