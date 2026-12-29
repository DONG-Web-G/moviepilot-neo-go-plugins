# 订阅提醒（SubscribeReminder）

MoviePilot Neo binary 插件，版本 `1.0.0`。最低宿主：Neo `1.0.16+`。

- 上游：`thsrite/MoviePilot-Plugins` 的 `plugins.v3/subscribereminder/__init__.py`（`SubscribeReminder` v2.0.0，上游作者 `thsrite`，commit `50e27d53134f9f2879fd1c53ffcf67b4284934cd`）
- 插件 ID：`SubscribeReminder`
- 二进制：`subscribereminder`（Linux amd64）
- 作者：`DONG-Web-G`
- 宿主能力缺口：[#534](https://github.com/4Nest/moviepilot-neo-go/issues/534)、[#535](https://github.com/4Nest/moviepilot-neo-go/issues/535)、[#536](https://github.com/4Nest/moviepilot-neo-go/issues/536)

## 功能

按配置时间读取订阅并推送「当天更新」：

- 电视剧订阅：按 `media_source/media_id` 解析完整媒体身份，非 TMDB 身份先转换到 TMDB，再查询配置季的逐集元数据；合并当天播出的集号（`E03-E04`）。
- 电影订阅：按完整媒体身份读取上映日期，仅当上映日期为当天时推送。
- 按「订阅类型」筛选 `movie` / `tv`；按「消息类型」透传 V3 `MessageType` 的 9 个分类。
- 每条消息最多 8 项；电视剧在标题下列出 `SxxExx`，电影仅列标题；每批从非空图片中随机选一张。
- 空订阅、空订阅类型、单条查询失败、回连异常均按上游语义记录日志并继续处理其他订阅。
- 「立即运行一次」在保存后 3 秒执行（与上游 APScheduler `date` 任务一致），执行前先复位并持久化 `onlyonce=false`。

## 配置

| 配置键 | 默认值 | 说明 |
| --- | --- | --- |
| `enabled` | `false` | 启用插件并注册每日定时任务 |
| `onlyonce` | `false` | 立即运行一次；复位并持久化后 3 秒执行，即使 `enabled=false` 也会执行 |
| `time` | `9` | 每天执行的小时（0–23，按字符串转整数解析；非法值不注册任务并记录错误） |
| `subtype` | `["movie","tv"]` | 订阅类型：`movie` 电影、`tv` 电视剧；兼容逗号分隔字符串与大小写 |
| `msgtype` | `"Plugin"` | 消息类型：支持 9 个 `MessageType` 名称或显示值，未知值回退 `Manual`（手动处理） |

`msgtype` 选项顺序与 V3 `app/schemas/types.py` 一致：
`Download(资源下载)`、`Organize(整理入库)`、`Subscribe(订阅)`、`SiteMessage(站点)`、`MediaServer(媒体服务器)`、`Manual(手动处理)`、`Plugin(插件)`、`Agent(智能体)`、`Other(其它)`。

## UI 布局

上游 `get_form()` 是 UI 唯一真相，`ui/index.html` 原样内嵌 Vuetify 组件树并用最小语义渲染器复刻：

1. 第一行：`启用插件`、`立即运行一次` 两个 `VSwitch`（各 `md=4`，第三列留空）。
2. 第二行（均 `md=4`）：`时间` `VTextField`（placeholder `默认9点`）、`订阅类型` 多选 `VSelect`（电影/电视剧）、`消息类型` 单选 `VSelect`（9 项）。
3. 第三行：通栏 `VAlert info tonal`，文案「默认每天9点推送，需开启（订阅）通知类型。」。

上游 `get_page()` 返回 `[]`，因此本插件**不增加**详情页、页头、导航或页签；只保留 V3 配置页外层的「取消 / 保存」动作栏。iframe 使用 Bridge v2（`nonce` + `MessageChannel/MessagePort`）/ v1 自动协商、宿主主题令牌、`resize`、`pagehide unload` 与 `--mp-panel-available-height`，无外链资源、无 `window.confirm/alert/prompt`、无 localStorage/sessionStorage。

## 调度与执行

- 插件通过 `InitResponse` / `RuntimeStatus` 返回动态 `cron_jobs`：启用且小时合法时注册 `SubscribeReminder` / 「订阅提醒定时服务」/ `0 {hour} * * *`；禁用或非法时间返回非 `nil` 空切片清空宿主动态 cron。与上游 `get_service()` 一致。
- 宿主以 `OnCron("SubscribeReminder")` 触发；同时兼容 `/run`（供 Action 型调度器/手动运行）。
- 运行串行化，避免定时与「立即运行一次」重叠造成重复推送。
- 配置保存（iframe 或宿主 API）都会先复位 `onlyonce` 并持久化，再按需安排一次性任务；若复位持久化失败则不执行，等待下次 `Init` 重试，避免重启后重复运行。

## 与上游的对应关系与差异

已保持：配置键/默认值、`onlyonce` 3 秒延迟与复位持久化、动态 cron 表达式与服务 ID/名称、订阅类型归一化、消息类型 9 项映射、身份解析与 TMDB 转换、TMDB 季集查询、当天日期匹配、电视剧 E 集合并、电影上映日期判断、8 项分批、通知标题「电视剧更新」/「电影更新」、前缀 `📺︎`/`📽︎`、随机图片、逐条异常隔离与日志文案。

宿主/框架差异：

- **TMDB `episode_group`（宿主 #534）**：宿主季集接口不支持 `episode_group`。插件保留字段与调用路径；非空 `episode_group` 逐条 WARN，并按标准季顺序降级，季集编号可能与上游不一致。空组不受影响。
- **电影 `release_date`（宿主 #534）**：当前宿主 `GetTMDBMetadata` 不填充 `Raw`，也没有 `release_date` 字段。插件优先使用豆瓣原生 `ReleaseDate`（`GetDoubanMetadata`），TMDB/其它身份读取 `TMDBMetadataResponse.Raw["release_date"]`（前向兼容宿主修复）；无法取得日期时明确 WARN 并跳过，**不伪造日期**。
- **IMDB 身份转换（宿主 #536）**：宿主 `SearchMedia/GetDetail` 不支持 `imdb`。电视剧按上游「无法转换」路径 WARN 跳过；电影返回带 `#536` 的明确错误并计入单条查询失败日志。其余 `douban`/`bangumi`/`anilist`/`tvdb` 身份可正常转换。
- **消息分类（宿主 #535）**：插件按上游值原样发送 `MType`。Neo 后端可识别「资源下载/整理入库/订阅/站点/115风控/媒体服务器/手动处理/插件/系统」，没有「智能体」；「其它」被归一为「系统」；默认 `Plugin`（插件）在前端无对应场景，若渠道 `switchs` 显式配置且不含「插件」，可能无法送达。插件不静默改写这些值，详见宿主 Issue #535 与 `_port-upstream/subscribereminder_host_gaps.md`。
- **框架级通知附加信息**：V3 `post_message` 会自动补插件页链接与图标；Neo `SendMessage` 无插件图标/MP 域名，插件仅发送核心 `mtype/title/text/image`。
- **订阅列表范围**：`ListAllSubscribes` 返回 N/R/H/S/P 未归档订阅（含暂停/待定）；V3 `async_list()` 返回订阅表全部行，差异仅在已归档完成订阅，影响极小。
- **主身份投影（关联 #534）**：宿主 `SubscribeItem.MediaSource/MediaID` 按 `TMDBID > DoubanID > BangumiID > 原始身份` 解析后投影；V3 使用订阅主身份。电视剧最终仍查同一 TMDB ID；电影在“豆瓣主身份 + 辅助 TMDBID”时会走 TMDB 路径，在 #534 修复前可能因缺少 `release_date` 而 WARN 跳过（不跨源伪造）。详见缺口报告 5.5。
- **一次性任务持久化失败**：上游 `update_config` 通常吞掉错误；本插件在复位无法持久化时**不执行**，以避免重启后重复一次性提醒。
- **时间来源**：使用宿主注入的 `TZ` 环境变量（宿主 `internal/pluginhost/process.go` 已注入），缺失时回退系统本地时区；上游使用 `settings.TZ`。

## 宿主能力缺口

详细证据、影响与建议契约见仓库根 `_port-upstream/subscribereminder_host_gaps.md`（基于宿主 main `5110cde5c0855113ada72a0f10a71dfa1b31b8dc`）：

- `#534` TMDB `episode_group` 与电影 `release_date`
- `#535` V3 `MessageType` 分类（含「智能体」）与默认「插件」送达
- `#536` IMDB 身份转换

## 权限

`config:read`、`config:write`、`subscribe:read`、`metadata:read`、`notify:send`、`ui:esm`。

不申请 `kv`、`net:fetch`、`event`、`transfer` 等权限；插件无独立持久化缓存需求。

## 构建与测试

```bash
cd plugins/subscribe-reminder
go test -mod=mod -count=1 -timeout=300s ./...
go vet -mod=mod ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=mod -trimpath -ldflags "-s -w" -o subscribereminder .
```

本版本结果：27 个顶层测试函数（含子用例）全部通过、`go vet` 通过；Linux amd64 二进制为 ELF64 x86-64。

## 已知限制

1. 当前宿主缺少 `episode_group` 与 TMDB `release_date` 时，对应订阅按上文降级/跳过（见 #534）。
2. 仅 IMDB 主身份且无 TMDB 的订阅无法转换（见 #536）。
3. 默认消息类型「插件」与「智能体」在 Neo 渠道开关下的可达性依赖宿主修复（见 #535）。
4. 已归档完成订阅不会出现在提醒范围内（与上游差异极小，已记录）。
