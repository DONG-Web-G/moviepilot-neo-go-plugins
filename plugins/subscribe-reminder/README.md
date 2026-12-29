# 订阅提醒（SubscribeReminder）

MoviePilot Neo binary 插件，版本 `1.1.0`。最低宿主：Neo `1.0.17+`（`min_core_version: "1.0.17"`）。

- 上游：`thsrite/MoviePilot-Plugins` 的 `plugins.v3/subscribereminder/__init__.py`（`SubscribeReminder` v2.0.0，上游作者 `thsrite`，commit `50e27d53134f9f2879fd1c53ffcf67b4284934cd`）
- 插件 ID：`SubscribeReminder`
- 二进制：`subscribereminder`（Linux amd64）
- 作者：`DONG-Web-G`
- 接入的宿主 v1.0.17 能力：TMDB `episode_group` 与电影 `release_date`（#534）、V3 消息分类（#535）、IMDB 身份转换（#536）、按季非 TMDB 转换与动态 `MediaSource`（#551）。插件不再保留针对旧宿主的能力探测/降级回退与缺口提示。

## 功能

按配置时间读取订阅并推送「当天更新」：

- 电视剧订阅：按 `media_source/media_id` 解析完整媒体身份。TMDB 身份直接使用其 ID；非 TMDB 身份（`douban`/`bangumi`/`anilist`/`tvdb`/`imdb` 及动态 `MediaSource`）通过宿主 `ConvertMediaIdentity` 转换为 TMDB，并传入订阅季号 `Season` 参与按季匹配。随后调用 `GetTMDBTVEpisodesWithOptions` 查询该季逐集元数据，并原样透传 `episode_group`（空则省略）；宿主已按请求季对分组结果做过滤，插件从响应中提取分组季的集合并合并当天播出的集号（`E03-E04`）。
- 电视剧无效身份判定：转换返回 `400`/`404`（非法参数、未命中、动态来源无转换插件等）、`ErrUnsupportedCapability`、空候选或候选 `TMDBID<=0`、TMDB 直连 ID 非正整数时，记录「订阅 X 无法转换为有效 TMDB 身份，跳过电视剧提醒」WARN 并跳过；其它转换/宿主机异常按逐条订阅失败处理（返回错误，由 `sendReminder` 记录「订阅 X 更新查询失败」）。
- 电影订阅：按完整媒体身份读取上映日期，仅当上映日期为当天时推送。豆瓣身份走 `GetDoubanMetadata` 的 `ReleaseDate`；TMDB 身份走 `GetTMDBMetadata("movie", tmdbID)`，优先使用规范化的 `ReleaseDate`（`YYYY-MM-DD`），为空时回退 `Raw` 别名 `release_date`/`releaseDate`/`ReleaseDate`/`premiere_date`（空首键继续回退）；其它来源（含 IMDB 与动态 `MediaSource`）先 `ConvertMediaIdentity` 得到 TMDB 候选，再 `GetTMDBMetadata("movie", candidate.TMDBID)`。
- 电影无结果/缺日期：上映日期缺失或非当天时静默跳过（与上游 `__movie_reminder` 无 `mediainfo` 或无日期时一致），不再输出 #534/#536 缺口 WARN；转换返回 `400`/`404`/`ErrUnsupportedCapability` 或候选无有效 `TMDBID` 也按「无结果」静默跳过；其它转换异常、豆瓣接口错误/限流、TMDB 元数据错误按逐条订阅失败记录。
- 按「订阅类型」筛选 `movie` / `tv`；按「消息类型」透传 V3 `MessageType` 的 9 个分类（中文 `MType` 值保持不变）。
- 每条消息最多 8 项；电视剧在标题下列出 `SxxExx`，电影仅列标题；每批从非空图片中随机选一张。
- 空订阅、空订阅类型按上游语义记录并提前返回；订阅列表读取失败终止本轮（与上游列表异常传播一致）；单条订阅查询异常逐条隔离并继续；宿主通知返回 `Success=false` 时记录未送达 WARN，并继续后续批次（上游 `post_message` 不返回投递结果）。
- 「立即运行一次」在保存后 3 秒执行（与上游 APScheduler `date` 任务一致），执行前先复位并持久化 `onlyonce=false`；无宿主或复位持久化失败时保留 pending、不执行。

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
- 配置保存（iframe 或宿主 API）在宿主已连接时先复位 `onlyonce` 并持久化，再按需安排一次性任务；若复位持久化失败（或无宿主）则不执行并保留 `onlyonce=true`，等待下次 `Init`/保存重试，避免重启后重复运行。
- `Init` 将请求中的配置视为完整配置（缺键回退默认）；`/config` 保存则合并当前配置的部分更新。正常宿主保存完整配置时两条路径等价；直接向 `Init` 传部分配置时行为不同，与上游 `init_plugin` 只读取传入配置一致。
- `/run` 为手动运行入口（不检查 `enabled`/小时，便于排障，等价于「立即运行一次」语义）；宿主定时触发仍走 `OnCron` 的启用与合法小时守卫。上游没有 `/run`。
- `Stop` 会取消尚未触发的 `onlyonce`；不等待已进入 `runReminder` 的调用结束（宿主进程退出/重载会终止它）。上游 APScheduler `shutdown()` 默认等待任务结束，属生命周期差异。
- `time` 为整数值的 JSON 浮点（如 `9.0`）按整数 `9` 接受（Go JSON 解码无法区分 `9` 与 `9.0`，宿主回传默认值亦为整数）；字符串 `"9.0"` 与非整数仍被拒绝。

## 与上游的对应关系与差异

已保持：配置键/默认值、`onlyonce` 3 秒延迟与复位持久化、动态 cron 表达式与服务 ID/名称、订阅类型归一化、消息类型 9 项映射、完整媒体身份解析（不回退 `tmdbid`）、非 TMDB 身份转换（含 `season`）、IMDB 走通用转换、TMDB `episode_group` 透传、当天日期匹配、电视剧 `E` 集合并、电影上映日期判断、8 项分批、通知标题「电视剧更新」/「电影更新」、前缀 `📺︎`/`📽︎`、随机图片、逐条异常隔离与日志文案、通知 `Success=false` 未送达 WARN。

v1.0.17 宿主能力接入（原 #534/#535/#536/#551 缺口已关闭）：

- **#534 `episode_group` 与 `release_date`**：电视剧提醒通过 `GetTMDBTVEpisodesWithOptions(Season, EpisodeGroup)` 透传订阅的 `episode_group`，不再有降级 WARN；宿主返回的分组响应（`Season`/`Seasons`/`Episodes`）按匹配分季条目取集。电影优先读取 `TMDBMetadataResponse.ReleaseDate`，保留空首键回退的 `Raw` 别名兼容；缺日期静默跳过。
- **#535 消息分类**：插件仍按上游值原样发送中文 `MType`。v1.0.17 宿主行为：前端场景新增「插件」（默认 `admin`，旧配置未含时继承「系统」）；后端 9 项独立归一化，`插件`/`智能体`/`手动处理` 未显式配置时回退「系统」；`其它`→「系统」；全局或渠道 `off` 仍硬拦截；前端不新增「智能体」「手动处理」独立开关。因此默认 `Plugin`（插件）消息不再因渠道未勾选「插件」而被静默丢弃；插件继续消费 `Success=false` 并记录未送达 WARN，不中止后续批次。
- **#536 IMDB 身份转换**：`imdb` 不再有特殊分支、`host_issue` 字段或「IMDB 身份转换不可用」错误；电视剧与电影均走 `ConvertMediaIdentity`（宿主 `SearchMedia` 支持 `source=imdb`），失败按无效身份/无结果或逐条失败分类。
- **#551 按季/动态来源转换**：非 TMDB 电视剧在 `ConvertMediaIdentity` 中传 `Season`，由宿主按季匹配；不再手动调用 `MatchTMDBMetadata` 做回退。动态 `MediaSource` 由宿主 `media.recognize_convert` 钩子派发到来源插件实现，本插件只消费转换结果，不声明 hooks、不实现转换处理器；未安装对应转换插件时宿主返回 404，电视剧按无效身份 WARN 跳过、电影按无结果静默跳过。

剩余框架/实现差异：

- **框架级通知附加信息**：V3 `post_message` 会自动补插件页链接与图标；Neo `SendMessage` 无插件图标/MP 域名，插件仅发送核心 `mtype/title/text/image`。
- **订阅列表范围**：`ListAllSubscribes` 返回 N/R/H/S/P 未归档订阅（含暂停/待定）；V3 `async_list()` 返回订阅表全部行，差异仅在已归档完成订阅，影响极小。
- **主身份投影**：宿主 `SubscribeItem.MediaSource/MediaID` 按 `TMDBID > DoubanID > BangumiID > 原始身份` 解析后投影；V3 使用订阅主身份。电视剧最终仍查同一 TMDB ID；电影在“豆瓣主身份 + 辅助 TMDBID”时会走 TMDB 路径，v1.0.17 已能读取 TMDB `release_date`，仅当豆瓣与 TMDB 上映日期不一致时结果可能不同。
- **一次性任务持久化失败**：上游按“先 `add_job` 再 `update_config`”执行，持久化抛异常时不会启动 scheduler；本插件显式 fail-closed（不调度、保留 `onlyonce=true`、`Init` 仍返回 OK），并在无宿主时与 `Init` 保持一致。若上游仅返回非异常失败标记，上游代码不再检查，本插件更严格。
- **转换/查询异常日志分类**：电视剧转换的宿主机/传输异常按上游冒泡到逐条订阅异常，记录「订阅 X 更新查询失败：…」；只有「非法输入/未命中/无转换器/空候选」才记录「无法转换为有效 TMDB 身份」WARN 并跳过。电影转换的同类错误按无结果静默跳过，其它错误走逐条失败。
- **`episode_number<=0`**：上游跳过 `episode_number is None`；Go DTO 无法区分缺省与 `0`，且 TMDB 集号从 1 开始，故 `<=0` 一律跳过。上游不对返回集再按 `season_number` 过滤；本插件按匹配分季条目取集（宿主已按请求季/分组季过滤），避免分组响应中的季号差异。
- **`time` 数值**：JSON 整数值浮点按整数处理（见「调度与执行」），`"9.0"`/`9.5` 仍拒绝。
- **时间来源**：使用宿主注入的 `TZ` 环境变量（宿主 `internal/pluginhost/process.go` 已注入），缺失时回退系统本地时区；上游使用 `settings.TZ`。
- **`#538` 不适用**：宿主不扩展 `names` 别名与 `ANIME_GENREIDS`，本插件未使用这两个字段，无行为影响。

## 权限

`config:read`、`config:write`、`subscribe:read`、`metadata:read`、`notify:send`、`ui:esm`。

不申请 `kv`、`net:fetch`、`event`、`transfer` 等权限，也不声明 `hooks`/`events`；插件无独立持久化缓存需求。

## 构建与测试

```bash
cd plugins/subscribe-reminder
go test -mod=mod -count=1 -timeout=300s ./...
go vet -mod=mod ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=mod -trimpath -ldflags "-s -w" -o subscribereminder .
```

本版本结果：39 个顶层测试函数（含子用例共 146 项）全部通过、`go vet` 通过、`gofmt -l .` 无输出；Linux amd64 二进制为 ELF64 x86-64。其中包含基于真实 `pluginsdk.HostClient` 的 Unix domain socket 宿主桥测试，覆盖转换错误 400/404/不支持能力与 503/500 的分类、分组季集请求与电影 `ReleaseDate` 读取路径。

## 已知限制

1. 已归档完成订阅不会出现在提醒范围内（与上游差异极小，已记录）。
2. 通知不附带 V3 的插件页链接与图标（框架无等价输入）。
3. `/run` 不检查 `enabled` 与时间配置，是手动排障入口；`Stop` 不等待已进入运行中的提醒任务结束。
4. `Init`（完整配置）与 `/config`（部分合并）的配置语义不同；一次性任务复位持久化失败时 fail-closed 保留开关等待重试。
5. 宿主按 `TMDBID > DoubanID > BangumiID` 投影订阅主身份；极少数情况下（主身份为豆瓣且辅助 TMDBID 的上映日期与豆瓣不同）电影提醒结果可能与上游不同。
6. 动态 `MediaSource` 转换依赖宿主 `media.recognize_convert` 钩子及对应来源插件；未安装时电视剧按无效身份 WARN 跳过、电影按无结果静默跳过。
7. 宿主 #538 不提供 `names` 别名与可配置动漫类型编号；本插件未使用，若未来引入相关需求需重新评估。
8. 宿主前端不新增「智能体」「手动处理」独立开关：这两类 `msgtype` 在未显式配置时按「系统」回退生效（插件仍完整透传 9 项值）；「其它」在宿主侧归一为「系统」。
9. 宿主通知返回 `Success=false` 时只记录未送达 WARN 并继续后续批次；若需将未送达视为失败，可在后续版本根据运维需求调整。
10. 宿主 v1.0.17 当前对内置非 IMDB 来源（douban/bangumi/anilist/tvdb）的 `SearchMedia` 无匹配返回 HTTP 500（`metadata.ErrNoMetadataResult` 未映射，宿主 Issue #558）；插件按错误文案“所有元数据来源均未返回结果/未匹配到对应影视条目”过渡识别为无结果，保证电视剧 WARN 跳过、电影静默跳过。宿主修复后应改为仅依赖 400/404 状态码并移除该特判。
