# 订阅提醒（SubscribeReminder）

MoviePilot Neo binary 插件，版本 `1.1.10`。最低宿主：Neo `1.0.19+`（`min_core_version: "1.0.19-0"`）。

- 上游：`thsrite/MoviePilot-Plugins` 的 `plugins.v3/subscribereminder/__init__.py`（`SubscribeReminder` v2.0.0，上游作者 `thsrite`，commit `50e27d53134f9f2879fd1c53ffcf67b4284934cd`）
- 插件 ID：`SubscribeReminder`
- 二进制：`subscribereminder`（Linux amd64）
- 作者：`DONG-Web-G`
- 接入的宿主 v1.0.17 能力：TMDB `episode_group` 与电影 `release_date`（#534）、V3 消息分类（#535）、IMDB 身份转换（#536）、按季非 TMDB 转换与动态 `MediaSource`（#551）。插件不再保留针对旧宿主的能力探测/降级回退与缺口提示。本轮另以运行时降级方式接入宿主 main `94a9913` 的 #563 Init reason（旧宿主 `Reason` 为空时保留原收敛启发式）；默认消息类型由 `Plugin` 改为 `Subscribe`（订阅），并一次性迁移旧配置遗留的 `Plugin`/`插件`。
- 兼容性：同时兼容宿主 v1.0.17 与包含 #558 修复的下一版本（PR #559 已合入 main：merge `24469dc85c`，含后续提交 `70e0e8d8b`；正式版本待发布）。下一版本的 `GetTMDBMetadata`、季集接口与 `GetDoubanMetadata` 无匹配均返回 404，已按无结果处理；503/5xx/超时仍按逐条失败。v1.0.17 下 `GetDoubanMetadata` 无匹配仍为 200+`Error`、`SearchMedia` 无匹配为 500，因此仍保留收窄后的过渡识别；详见「已知限制」第 10 条。

> **宿主下一版本状态（2026-12-30）**：宿主 main（`94a9913a`，29 commits after v1.0.17）已合入 #562/#563/#568/#569/#570 等新契约，正式版本预期 v1.0.18（尚未发布）。v1.0.17 仍可运行：`InitRequest.Reason` 缺失时插件保留原收敛启发式，默认消息类型与迁移不依赖新宿主字段。

### 1.1.10 适配宿主 #657 修复后的通知转发语义

- 宿主 PR #659（Issue #657，提交 `8addcfc`，随 v1.0.20+ 发布）修复后：未配置内置通知渠道但存在运行中的 `notice.message` 外部转发插件（如 MeowMsg）时，`/host/v1/notify/send` 返回 `Success=true, Delivered=0`；`Success=false + 通知渠道未注册` 只在没有转发插件接管、消息确实未送达时返回。
- 1.1.9 为兼容旧宿主把该失败文案统一降级为 INFO；现通过宿主能力探测 `CoreVersion` 区分版本：**v1.0.20+** 遇到该文案记「未送达」WARN 并提示配置通知渠道或启用 MeowMsg 等转发插件；**旧宿主（≤v1.0.19，含 `v1.0.19-local.*` 构建）** 保持 INFO 事件转发说明，不再误报。
- 新增 `hostCoreVersionAtLeast` 版本比较及新旧宿主行为测试（`TestSendBatchesIssue657FixedHostWarnsWhenNoForwarder`、`TestSendBatchesOldHostVersionKeepsInfo`、`TestHostCoreVersionAtLeast`）。

### 1.1.9 宿主无内置渠道但 notice.message 转发生效时不再误报未送达

- **问题**：宿主 v1.0.19 在未配置内置通知渠道、但存在运行中的 notice.message 外部转发插件（如 MeowMsg）时，事件仍会广播给转发插件并正常送达，但 `notify/send` 响应的 `Message` 仍为 `通知渠道未注册` 且 `Success=false`（`SendWithStats` 的通道解析错误先于外部转发器放行分支返回）。插件此前一律记为「推送…未送达」WARN，造成误报。
- **修复**：默认可广播分类（订阅/下载/整理入库）遇到「通知渠道未注册」时改记 INFO：「宿主未配置内置通知渠道（通知渠道未注册），已交由 notice.message 事件广播，由 MeowMsg 等转发插件负责送达（未启用转发插件则不会收到）；如需内置渠道请到 Neo 设置 → 通知渠道 添加」。仍不宣称已送达；「没有匹配的可发送通知渠道（渠道开关未勾选）」及其他失败原因保持未送达 WARN，站点/插件等管理员范围分类保持 WARN。
- 更新 `reminder_test.go` 覆盖两条路径。

### 1.1.8 手机端小屏布局补充

- 新增 `@media (max-width: 640px)` 小屏规则：收紧页面与表单栅格边距，操作按钮支持折行且文字单行显示，下拉菜单/Toast 适配窄屏宽度。主题沿用宿主 CSS 令牌映射（含自定义强调色）。

### 1.1.7 第三轮终极联动审查更新（宿主 main c89204b）

- **配置保存迁移宿主 CAS**：新增 `config_cas.go`，`Init` / `/config` 等三处配置写入统一改用 `ConfigGetWithRevision` + `ConfigSaveIfMatch`（412 冲突短退避重试 3 次、读取失败/缺 revision 直接报错、绝不回退 `ConfigSave`），`hostAPI` 移除 `ConfigSave`，测试桩改为真实 CAS 语义并新增 Unix Socket 端到端验证。
- **通知回执语义修正**：宿主仅在 `delivered==0` 且无运行中的 `notice.message` 转发插件时返回 `Success=false`（有转发插件时返回 `Success=true, Delivered=0`）；`Success=false` 不再误记为「已通过 notice.message 事件广播、MeowMsg 可正常送达」，统一记为未送达 WARN 并附分类相关排障提示，同时保持继续后续批次的上游语义。
- 复核订阅/元数据桥、cron、前端 Bridge v2 与配置字段；上游核心逻辑未改动。

## 功能

按配置时间读取订阅并推送「当天更新」：

- 电视剧订阅：按 `media_source/media_id` 解析完整媒体身份。TMDB 身份直接使用其 ID；非 TMDB 身份（`douban`/`bangumi`/`anilist`/`tvdb`/`imdb` 及动态 `MediaSource`）通过宿主 `ConvertMediaIdentity` 转换为 TMDB，并传入订阅季号 `Season` 参与按季匹配。随后调用 `GetTMDBTVEpisodesWithOptions` 查询该季逐集元数据，并原样透传 `episode_group`（空则省略）；宿主已按请求季对分组结果做过滤，插件从响应中提取分组季的集合并合并当天播出的集号（`E03-E04`）。
- 电视剧无效身份与错误分类：转换返回 `400`/`404`（非法参数、未命中、动态来源无转换插件等）、`ErrUnsupportedCapability`、空候选或候选 `TMDBID<=0`、TMDB 直连 ID 非正整数时，记录「订阅 X 无法转换为有效 TMDB 身份，跳过电视剧提醒」WARN 并跳过；转换返回 `503`/`5xx`/超时/连接失败等真实宿主或提供者故障时按逐条订阅失败处理（返回错误，由 `sendReminder` 记录「订阅 X 更新查询失败」）。季集查询 `GetTMDBTVEpisodesWithOptions` 返回 `404`（季或分组不存在）时静默跳过；`503`/`5xx` 等按逐条失败处理。
- 电影订阅：按完整媒体身份读取上映日期，仅当上映日期为当天时推送。豆瓣身份走 `GetDoubanMetadata` 的 `ReleaseDate`；TMDB 身份走 `GetTMDBMetadata("movie", tmdbID)`，优先使用规范化的 `ReleaseDate`（`YYYY-MM-DD`），为空时回退 `Raw` 别名 `release_date`/`releaseDate`/`ReleaseDate`/`premiere_date`（空首键继续回退）；其它来源（含 IMDB 与动态 `MediaSource`）先 `ConvertMediaIdentity` 得到 TMDB 候选，再 `GetTMDBMetadata("movie", candidate.TMDBID)`。
- 电影无结果/缺日期与错误分类：上映日期缺失或非当天时静默跳过（与上游 `__movie_reminder` 无 `mediainfo` 或无日期时一致），不再输出 #534/#536 缺口 WARN；转换返回 `400`/`404`/`ErrUnsupportedCapability` 或候选无有效 `TMDBID` 也按「无结果」静默跳过；豆瓣 `GetDoubanMetadata` 返回宿主 `404`，或返回 `Error` 且属于明确未找到/404 且无真实故障证据时静默；豆瓣 `RateLimited` 与其它错误仍按逐条失败；`GetTMDBMetadata` 返回宿主 `404`（电影条目不存在）时无日期静默；TMDB 元数据 `503`/`5xx`、转换 `503`/`5xx`/超时/连接失败等按逐条订阅失败记录。
- 按「订阅类型」筛选 `movie` / `tv`；按「消息类型」透传 V3 `MessageType` 的 9 个分类（中文 `MType` 值保持不变）。**默认消息类型为「订阅」(Subscribe)**；旧配置遗留的 `Plugin`/`插件` 在 Init 时一次性迁移为 `Subscribe`（内部标记 `msgtype_migrated_v2`，已有标记后尊重用户显式选择的 `Plugin`）；解析到 `Plugin` 时记录 WARN。
- 每条消息最多 8 项；电视剧在标题下列出 `SxxExx`，电影仅列标题；每批从非空图片中随机选一张。
- 空订阅、空订阅类型按上游语义记录并提前返回；订阅列表读取失败终止本轮（与上游列表异常传播一致）；单条订阅查询异常逐条隔离并继续；宿主通知返回 `Success=false` 时记录未送达 WARN，并继续后续批次（上游 `post_message` 不返回投递结果）；宿主仅在无任何投递（`delivered==0`）且无运行中的 `notice.message` 转发插件时返回 `Success=false`；存在转发插件时返回 `Success=true, Delivered=0`。本插件对 `Success=false` 统一记录未送达 WARN 并附排障提示（不再假设已通过 `notice.message` 广播）。V3 模块/事件派发会吞掉元数据/转换异常并返回 `None`/`[]`；本插件对 503/5xx/超时/连接失败保留逐条失败是**有意的可观测性偏离**，400/404/未命中/不支持能力仍按无结果处理。
- 「立即运行一次」在配置成功持久化（`onlyonce` 复位为 `false`）后 3 秒执行（与上游 APScheduler `date` 任务一致），即使 `enabled=false` 也执行。`Init` 路径无宿主或复位持久化失败时 fail-closed：保留 `onlyonce=true`、不执行，`Init` 仍返回成功；`/config` 保存路径无宿主或 `ConfigSave` 失败时返回错误，保留当前配置与既有待执行任务，不启动新任务。宿主 `SavePluginConfig` 在 `Init` 内插件回写配置后会补发第二次 `Init`（仅 `onlyonce` 由 true 变 false、其余键相同）；插件识别这次单次收敛并保留刚安排的任务，第三次 no-op `Init`、真实配置变化或 `Stop` 仍取消。宿主 main（#563）起 `/_internal/init` 传 `reason`：`config_convergence` 时插件仅应用配置并返回准确 Cron，保留一次性任务、跳过取消/ConfigSave；其它非空 reason 按旧语义；空 reason（v1.0.17）保留上述 `consumeOnceConvergence` 启发式。

## 配置

| 配置键 | 默认值 | 说明 |
| --- | --- | --- |
| `enabled` | `false` | 启用插件并注册每日定时任务 |
| `onlyonce` | `false` | 立即运行一次；复位并持久化后 3 秒执行，即使 `enabled=false` 也会执行 |
| `time` | `9` | 每天执行的小时（0–23，按字符串转整数解析；非法值不注册任务并记录错误） |
| `subtype` | `["movie","tv"]` | 订阅类型：`movie` 电影、`tv` 电视剧；兼容逗号分隔字符串与大小写 |
| `msgtype` | `"Subscribe"` | 消息类型：支持 9 个 `MessageType` 名称或显示值，未知值回退 `Manual`（手动处理）；默认「订阅」，旧配置 `Plugin`/`插件` 一次性迁移为 `Subscribe`，`Plugin` 选项保留 |
| `msgtype_migrated_v2` | （无） | 内部标记（仅宿主持久化配置，`/config`、`/state` 不暴露）：记录默认消息类型迁移已评估/完成；已有标记后 Init 不再迁移，用户显式保存的 `Plugin` 被尊重 |

`msgtype` 选项顺序与 V3 `app/schemas/types.py` 一致：
`Download(资源下载)`、`Organize(整理入库)`、`Subscribe(订阅)`、`SiteMessage(站点)`、`MediaServer(媒体服务器)`、`Manual(手动处理)`、`Plugin(插件)`、`Agent(智能体)`、`Other(其它)`。

## UI 布局

上游 `get_form()` 是 UI 唯一真相，`ui/index.html` 原样内嵌 Vuetify 组件树并用最小语义渲染器复刻：

1. 第一行：`启用插件`、`立即运行一次` 两个 `VSwitch`（各 `md=4`，第三列留空）。
2. 第二行（均 `md=4`）：`时间` `VTextField`（placeholder `默认9点`）、`订阅类型` 多选 `VSelect`（电影/电视剧）、`消息类型` 单选 `VSelect`（9 项，默认选中「订阅」）。
3. 第三行：通栏 `VAlert info tonal`，文案「默认每天9点推送，消息类型为「订阅」（需在通知渠道开启「订阅」）；旧版默认的「插件」会自动迁移为「订阅」。若坚持「插件」：宿主「插件」分类默认继承「系统」= 仅管理员（Fail-Closed），不会广播给 MeowMsg 等插件转发，需在通知场景开关/渠道中显式设为全部并开启对应渠道。」。

上游 `get_page()` 返回 `[]`，因此本插件**不增加**详情页、页头、导航或页签；只保留 V3 配置页外层的「取消 / 保存」动作栏。iframe 使用 Bridge v2（`nonce` + `MessageChannel/MessagePort`）/ v1 自动协商、宿主主题令牌、`resize`、`pagehide unload` 与 `--mp-panel-available-height`，无外链资源、无 `window.confirm/alert/prompt`、无 localStorage/sessionStorage。

## 调度与执行

- 插件通过 `InitResponse` / `RuntimeStatus` 返回动态 `cron_jobs`：启用且小时合法时注册 `SubscribeReminder` / 「订阅提醒定时服务」/ `0 {hour} * * *`；禁用或非法时间返回非 `nil` 空切片清空宿主动态 cron。与上游 `get_service()` 一致。
- 宿主以 `OnCron("SubscribeReminder")` 触发；同时兼容 `/run`（供 Action 型调度器/手动运行）。
- 运行串行化，避免定时与「立即运行一次」重叠造成重复推送。
- 配置保存（iframe 或宿主 API）分两条路径：
  - iframe `/config`：合并当前配置的部分更新；无宿主或 `ConfigSave` 失败时返回错误并保留当前配置与既有待执行任务；持久化成功后更新内存配置，`onlyonce=true` 立即安排新的一次性任务（同时取消旧任务），`onlyonce=false` 取消旧 pending。
  - 宿主 `Init`：把请求配置视为完整配置；`onlyonce=true` 时先取消旧任务，再复位并持久化 `onlyonce=false`（失败则 fail-closed 保留 `onlyonce=true` 且不执行）；遗留 `Plugin` 消息类型在同一次 Init 内迁移为 `Subscribe` 并写内部标记（与 `onlyonce` 复位共用一次回写，失败则本次运行仍按 `Subscribe` 处理并告警，下次 Init 重试）；宿主因插件回写补发的单次收敛 `Init` 保留本次待执行任务。
- `Init` 将请求中的配置视为完整配置（缺键回退默认）；`/config` 保存则合并当前配置的部分更新。宿主 iframe 与 `SavePluginConfig` 均发送完整五键时配置结果等价；`onlyonce=true` 时宿主 API 会触发第二次收敛 `Init`，插件侧已识别并保留 pending。宿主 main 已提供 `InitRequest.Reason`（#563），插件优先消费 `reason`；空 reason（v1.0.17）保留上述启发式兜底。直接向 `Init` 传部分配置时行为不同，与上游 `init_plugin` 只读取传入配置一致。
- `/run` 为手动运行入口（不检查 `enabled`/小时，便于排障，等价于「立即运行一次」语义）；宿主定时触发仍走 `OnCron` 的启用与合法小时守卫。上游没有 `/run`。
- `Stop` 会取消尚未触发的 `onlyonce`；不等待已进入 `runReminder` 的调用结束（宿主进程退出/重载会终止它）。上游 APScheduler `shutdown()` 默认等待任务结束，属生命周期差异。
- `time` 为整数值的 JSON 浮点（如 `9.0`）按整数 `9` 接受（Go JSON 解码无法区分 `9` 与 `9.0`，宿主回传默认值亦为整数）；字符串 `"9.0"` 与非整数仍被拒绝。

## 与上游的对应关系与差异

已保持：配置键/默认值、`onlyonce` 3 秒延迟与复位持久化、动态 cron 表达式与服务 ID/名称、订阅类型归一化、消息类型 9 项映射、完整媒体身份解析（不回退 `tmdbid`）、非 TMDB 身份转换（含 `season`）、IMDB 走通用转换、TMDB `episode_group` 透传、当天日期匹配、电视剧 `E` 集合并、电影上映日期判断、8 项分批、通知标题「电视剧更新」/「电影更新」、前缀 `📺︎`/`📽︎`、随机图片、逐条异常隔离与日志文案（错误分类差异见下）、通知 `Success=false` 未送达 WARN（宿主无内置渠道且分类可事件转发时改记 INFO，见 1.1.4）。

v1.0.17 宿主能力接入（原 #534/#535/#536/#551 缺口已关闭）：

- **#534 `episode_group` 与 `release_date`**：本插件依赖最低宿主版本的原生 `metadata.tmdb_episode_group.v1` 能力，电视剧提醒通过 `GetTMDBTVEpisodesWithOptions(Season, EpisodeGroup)` 直接透传订阅的 `episode_group`，不做去分组重试或旧宿主降级（任何桥错误包括 501/超时/5xx 均按当次查询失败返回，数据级 404 按上游语义静默跳过），宿主返回的分组响应（`Season`/`Seasons`/`Episodes`）按匹配分季条目取集。电影优先读取 `TMDBMetadataResponse.ReleaseDate`，保留空首键回退的 `Raw` 别名兼容；缺日期静默跳过。
- **#535 消息分类与 Fail-Closed**：插件仍按配置值原样发送中文 `MType`。v1.0.17 宿主行为：前端场景新增「插件」（默认 `admin`，旧配置未含时继承「系统」）；后端 9 项独立归一化，`插件`/`智能体`/`手动处理` 未显式配置时回退「系统」；`其它`→「系统」；全局或渠道 `off` 仍硬拦截；前端不新增「智能体」「手动处理」独立开关。**「插件」分类默认继承「系统」= 仅管理员（admin），宿主 `EmitDispatch`/`shouldDispatchNotice` 对 admin 分类 Fail-Closed 不广播 `notice.message`，因此 MeowMsg 等订阅 `notice.message` 的转发插件收不到；宿主「系统设置 → 通知渠道 → 测试通知」强制 `SkipDispatchHook: true`，也不会触发 `notice.message`。** 本轮将默认 `msgtype` 改为 `Subscribe`（订阅，默认全局范围 `all`），MeowMsg 可收到；如坚持选 `Plugin`，需在宿主通知场景开关/通知渠道中显式把「插件」设为全部范围（非仅管理员）并开启对应渠道，插件会记录 WARN。插件继续消费 `Success=false` 并记录未送达 WARN，不中止后续批次。
- **#536 IMDB 身份转换**：`imdb` 不再有特殊分支、`host_issue` 字段或「IMDB 身份转换不可用」错误；电视剧与电影均走 `ConvertMediaIdentity`（宿主 `SearchMedia` 支持 `source=imdb`），失败按无效身份/无结果或逐条失败分类。
- **#551 按季/动态来源转换**：非 TMDB 电视剧在 `ConvertMediaIdentity` 中传 `Season`，由宿主按季匹配；不再手动调用 `MatchTMDBMetadata` 做回退。动态 `MediaSource` 由宿主 `media.recognize_convert` 钩子派发到来源插件实现，本插件只消费转换结果，不声明 hooks、不实现转换处理器；未安装对应转换插件时宿主返回 404，电视剧按无效身份 WARN 跳过、电影按无结果静默跳过。

剩余框架/实现差异：

- **默认消息类型偏离上游**：上游默认 `Plugin`；本插件默认 `Subscribe`（订阅），并把旧配置遗留的 `Plugin`/`插件` 一次性迁移为 `Subscribe`（标记 `msgtype_migrated_v2`）。原因见上条：宿主对「插件」分类默认 admin 且不广播 `notice.message`，MeowMsg 收不到。`Plugin` 选项保留；用户显式选择 `Plugin` 且已有标记时保留并 WARN。
- **框架级通知附加信息**：Neo `NotifyMessageRequest` 已有 `Link` 字段且宿主会消费，但宿主未向插件提供 MP_DOMAIN/插件详情页地址来源，通知模型也没有插件图标输入；插件仅发送核心 `mtype/title/text/image`，不伪造链接与图标。V3 `post_message` 会自动补插件页链接与图标。
- **订阅列表范围（已核对一致）**：依赖最新宿主原生 `include_inactive=true` 能力，直接调用 `ListAllSubscribes` 一次获取 N/R/H/S/P 全部未归档订阅（含暂停/待定），不回退 `ListSubscribes`（接口中已移除 `ListSubscribes`；桥返回 501 或任意错误时本轮提醒直接报错中止，不会漏掉 S/P）。宿主 `/host/v1/subscribes` GET 返回 JSON key 为 `items`，与 SDK `listSubscribes` 解析字段一致。V3 完成订阅时先写历史再删除订阅行，宿主归档同样删除行；两者列表都只返回剩余订阅，**不存在“已归档完成订阅”差异**（旧 README/缺口报告的此条已撤销）。
- **主身份投影**：宿主 `SubscribeItem.MediaSource/MediaID` 按 `TMDBID > DoubanID > BangumiID > 原始身份` 解析后投影；V3 使用订阅主身份。电影在“豆瓣主身份 + 辅助 TMDBID”时会走 TMDB 路径，v1.0.17 已能读取 TMDB `release_date`，仅当豆瓣与 TMDB 上映日期不一致时结果可能不同；电视剧在宿主优先投影出辅助 TMDBID 时可能直接进入 TMDB 直连路径，跳过 V3 的按季 `async_convert_media_identity`，若辅助 TMDBID 与按季转换结果不同，结果也可能不同（不只是电影）。
- **一次性任务持久化失败与无宿主保存**：`Init` 路径上游按“先 `add_job` 再 `update_config`”执行，持久化抛异常时不会启动 scheduler；本插件显式 fail-closed（不调度、保留 `onlyonce=true`、`Init` 仍返回 OK）。`/config` 保存路径上游只有在宿主保存成功后才重新初始化，失败时旧任务保留；本插件同样在 `ConfigSave` 成功后才取消/调度 pending，失败或无宿主时返回错误并保留旧配置与旧任务（不再像早期版本那样先取消 pending，也不再在无宿主时静默返回成功）。
- **转换/查询异常日志分类**：V3 的模块/事件派发（`async_run_module`、异步 dispatcher、事件派发）会吞掉提供者异常并转为 `None`/`[]`，上游通常走「无法转换为有效 TMDB 身份」WARN 或静默跳过；旧审计“按上游冒泡到逐条 except”的前提不成立。本插件**有意**将 `503`/`5xx`/超时/连接失败等真实宿主或提供者故障保留为逐条失败（便于运维发现）；`400`/`404`/未命中/不支持能力按无结果处理；`GetTMDBTVEpisodesWithOptions` 与 `GetTMDBMetadata` 的 404 静默；豆瓣无匹配 200+`Error` 仅在明确未找到且无真实故障证据时静默。电影 TMDB 直连 ID 非正整数时本插件按逐条失败（上游模块拒绝后通常为无结果），同属该可观测性偏离。这是相对上游的可观测性偏离，常规推送集合不受影响。
- **来源日期与来源能力差异（未改功能，仅披露）**：上游电影日期取识别来源的 `release_date`。本插件对 `douban` 用豆瓣日期、`themoviedb` 用 TMDB 日期，其它来源（含 `bangumi`/`anilist`/`imdb`/`tvdb`/动态来源）先转 TMDB 再读 TMDB 日期。因此 `bangumi`（上游取 `date`/`air_date`）与 `anilist`（上游取 `startDate`）的日期源可能与 TMDB 不同；上游 IMDB 模块不填电影 `release_date`、TVDB 无内置识别模块，故这两类电影上游通常永不命中，而 Neo 可能通过转换后的 TMDB 日期新增提醒；上游无 TVDB→TMDB 内置转换规则，Neo 宿主支持 TVDB 转换，故 TVDB 电视剧 Neo 可能提醒而上游跳过；动态来源在 Neo 依赖宿主 `media.recognize_convert` 钩子（V3 依赖 `MediaRecognize`/`MediaRecognizeConvert` 事件生态）。宿主 `MediaCandidate` 未暴露来源原生 `release_date`，插件无法读取该字段。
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

本轮测试结果：63 个顶层测试函数（含 185 个子用例共 248 项）全部通过、`go vet` 通过、`gofmt -l .` 无输出；Linux amd64 二进制/安装包与 `registry.json` 由 Lead 统一重建/更新。其中包含基于真实 `pluginsdk.HostClient` 的 Unix domain socket 宿主桥测试，覆盖转换错误 400/404/不支持能力与 503/500 的分类、分组季集请求与电影 `ReleaseDate` 读取路径。

## 更新（1.1.4：修复宿主无内置通知渠道时误报「未送达」）

- **现象与根因**：Neo 未配置任何内置通知渠道时（`systemconfig.Notifications=[]`），宿主通知桥对插件的 `SendMessage` 返回 `Success=false, Message=通知渠道未注册`（或 `没有匹配的可发送通知渠道（目标渠道未启用或未勾选对应消息分类开关）`）；但宿主 `SendWithStats` 在 `shouldDispatchNotice` 为真时仍会调用 `OnDispatch` 广播 `notice.message` 事件（默认范围 All 的分类：资源下载/整理入库/订阅），MeowMsg 等订阅该事件的插件会正常转发。实测线上 15:52:16 订阅提醒记录「未送达：通知渠道未注册」的同一秒，MeoW 推送历史已有 `订阅 | 电视剧更新 | ok=True`，提醒实际已送达。插件此前对所有 `Success=false` 一律记 WARN「推送…未送达」，造成每次运行误报。
- **修复**：`reminder.go` 新增 `hostNoChannelReason`（识别 `通知渠道未注册` / `没有匹配的可发送通知渠道`）与 `eventForwardableMessageType`（复用 `resolveMessageType`，仅 `Download/Organize/Subscribe` 即资源下载/整理入库/订阅的默认 scope 为 All，可经 `notice.message` 转发）；`sendBatches` 对「无内置渠道 + 可事件转发分类」改记 INFO（说明 `notice.message` 事件已广播、MeoW 等转发插件可正常送达，并提示可在 Neo「设置 → 通知渠道」添加内置渠道并继续后续批次）；`Plugin`/`站点`/`媒体服务器`/`手动处理`/`智能体`/`其它` 等默认 admin 分类或其他失败原因仍记 WARN「未送达」并继续。
- **测试**：`reminder_test.go` 新增 `TestSendBatchesHostNoChannelWithSubscribeLogsInfoNotUndelivered`（两种宿主无渠道文案）、`TestSendBatchesNoChannelReasonKeepsWarnForNonSubscribeOrOtherFailures`（插件/站点分类、其它错误、空原因仍 WARN）、`TestHostNoChannelReasonAndForwardableMessageType`；既有 `Success=false` 测试（`插件` 分类）保持 WARN 不变。
- **兼容性**：不新增权限、不改 `min_core_version`（仍 `1.0.17`）、不改配置键与推送内容；仅日志级别与文案。

## 本轮更新（宿主 main 94a9913 / 下一版本）

- **iframe 首屏高度修复**：修复 Bridge v2 握手门禁下初始 `resize` 早于 `ready` 被宿主丢弃、随后被 2 秒同高度节流延迟到约 2–3 秒后才展开的问题（首屏只显示宿主默认高度）。现在高度上报函数在 `readySent` 前直接返回，`sendReadyToHost` 在 v2/窗口两条握手路径成功后均重置 `lastSentHeight`/`lastSentAt` 并立即用 `setTimeout` 补发真实高度；补 `ui_bridge_ready_test.go` 回归测试。
- **默认消息类型改为「订阅」+ 旧配置一次性迁移（#535 Fail-Closed 处理）**：
  - `config.go`：`defaultMsgTypeName` 改为 `Subscribe`；新增内部标记键 `msgtype_migrated_v2`；`planMsgTypeMigration` 仅当配置显式给出 `msgtype` 且解析为 `Plugin`（名称或显示值「插件」）时迁移；已有标记则不再迁移并尊重显式 `Plugin`；`buildInitConfigForSave` 保留原始未知键、规范化五键并写标记。
  - `plugin.go:initWithHost`：迁移与 `onlyonce` 复位共用一次 `ConfigSave`；仅迁移写回失败时本次运行仍按 `Subscribe` 处理并 WARN，下次 Init 重试；`saveConfig` 始终写标记并尊重用户选择（含 `Plugin`）；`sendReminder`/Init/`saveConfig` 在有效类型为 `Plugin` 时记录 WARN（说明宿主 admin Fail-Closed 与 MeowMsg 不转发）；`/config`、`/state` 仍只暴露五键。
  - `ui/index.html`：默认 `msgtype` 改为 `Subscribe`；提示 Alert 更新为「默认订阅、旧版插件自动迁移、坚持插件时宿主仅管理员且 MeowMsg 等不转发」。
  - **旧宿主兼容**：迁移不依赖宿主新字段；无 `msgtype` 的旧/空配置默认即 `Subscribe` 且不写配置；`Plugin` 选项保留。
- **#563 Init reason**：`initWithHost` 在 `req.Reason == config_convergence` 时仅应用配置并返回准确 Cron，保留一次性任务（标记已收敛）、跳过取消/`ConfigSave`；其它非空 reason（`startup`/`user_save`/`reload`）按旧语义并停用收敛启发式；`reason==""`（v1.0.17）继续使用 `consumeOnceConvergence`。新增 `markOnceConverged`。
- **#569 锁审计**：`Init` 不获取 `runReminder` 持有的 `runMu`；收敛 Init 跳过取消/落盘；新增 `TestInitDoesNotWaitForRunReminderLock` 验证在途推送持锁时 Init 快速返回。
- **#570/#562/#568 核对**：电影元数据仍只读取 `ReleaseDate`（`#570` 的 `Status`/`NextEpisodeToAir`/`LastEpisodeToAir` 无需求）；本插件不订阅 `download.added`（#562 无关）；不调用 `/host/v1/transfer/history`、不订阅 `transfer.complete`（#568 无关）；无改动。
- **测试**：新增 `config_test.go`（`TestPlanMsgTypeMigration`、`TestBuildInitConfigForSavePreservesUnknownKeysAndWritesMarker`）与 `migration_reason_test.go`（迁移/幂等/显式 Plugin/迁移失败重试/`config_convergence` 保留 pending 且不写配置/`user_save` 取消 pending/Plugin WARN/`runMu` 持锁快速返回）；原有旧宿主空 reason 收敛、第三次 no-op、Stop 取消等测试保持通过。
- **兼容性**：`min_core_version` 保持 `1.0.17`；无新增权限/事件/依赖；默认值与迁移行为变化需在发布说明中注明。

## 已知限制

1. 通知不附带 V3 的插件页链接与图标：Neo 通知 DTO 有 `Link` 字段，但宿主未提供 MP_DOMAIN/插件详情页地址来源，通知模型也无图标输入；插件不伪造。
2. `/run` 不检查 `enabled` 与时间配置，是手动排障入口；`Stop` 不等待已进入运行中的提醒任务结束。
3. `Init`（完整配置）与 `/config`（部分合并）的配置语义不同；`Init` 路径一次性任务复位持久化失败时 fail-closed 保留开关等待重试；`/config` 路径保存失败或无宿主时返回错误并保留旧配置与旧 pending。
4. 宿主按 `TMDBID > DoubanID > BangumiID` 投影订阅主身份；电影（豆瓣主身份 + 辅助 TMDBID 日期不一致）与电视剧（辅助 TMDBID 与按季转换结果不同）的提醒结果可能与上游不同。
5. 动态 `MediaSource` 转换依赖宿主 `media.recognize_convert` 钩子及对应来源插件；未安装时电视剧按无效身份 WARN 跳过、电影按无结果静默跳过。
6. 来源日期与来源能力差异：`bangumi`/`anilist` 电影日期源可能与上游不同；IMDB/TVDB 电影及 TVDB 电视剧在 Neo 可能新增提醒（上游通常不命中/无内置规则）；宿主 `MediaCandidate` 未暴露来源原生 `release_date`，无法完全复刻上游各来源日期；详见「与上游的对应关系与差异」。
7. 宿主 #538 不提供 `names` 别名与可配置动漫类型编号；本插件未使用，若未来引入相关需求需重新评估。
8. 宿主前端不新增「智能体」「手动处理」独立开关：这两类 `msgtype` 在未显式配置时按「系统」回退生效（插件仍完整透传 9 项值）；「其它」在宿主侧归一为「系统」。
9. 宿主通知返回 `Success=false` 时只记录告警并继续后续批次；若需将未送达视为失败，可在后续版本根据运维需求调整。宿主未配置任何内置通知渠道（`systemconfig.Notifications` 为空）时，宿主仍会为默认范围 All 的分类（资源下载/整理入库/订阅）广播 `notice.message`，因此这类 `通知渠道未注册`/`没有匹配的可发送通知渠道` 响应在可事件转发分类下记 INFO（说明已由 notice.message 转交 MeoW 等转发插件），其余 `Success=false` 仍记 WARN 未送达。
10. **#558 过渡兜底（仍保留，兼容 v1.0.17）**：宿主 v1.0.17 对内置非 IMDB 来源（douban/bangumi/anilist/tvdb）的 `SearchMedia` 无匹配返回 HTTP 500（`metadata.ErrNoMetadataResult` 未映射，宿主 Issue #558），`GetDoubanMetadata` 无匹配返回 200+`Error`。PR #559 已合入 main（merge `24469dc85c`，含后续提交 `70e0e8d8b`）：(a) 普通非 IMDB 无匹配→404、`GetTMDB` 404/503、`GetDouban` 无匹配→404/不可用→503；(b) `isMetadataNotFoundErr` 改用 HTTP/结构化上下文判断，含 `500` 等数字的条目 ID 不再误判；(c) 真实提供者 5xx/超时仍为 500（按现有设计）。正式版本尚未发布。因本插件最低宿主仍为 `1.0.17`，仍保留**窄化**过渡识别：仅 400/404/不支持能力、明确的未匹配/负缓存/未找到文案且无真实故障证据（HTTP 401/403/429/5xx、timeout、connection 等）时判无结果；真实 5xx 带聚合前缀、超时、连接失败等一律逐条失败；含 `500` 的 404 文本仍判无结果。**移除条件**：将 `min_core_version` 提升到包含 #558 修复的正式版本（并确认 503/5xx 仍为逐条失败语义）后，可仅依赖 404 状态码并移除文案兜底。
11. **消息类型迁移标记与 Fail-Closed**：默认 `Subscribe`；旧配置 `Plugin`/`插件` 一次性迁移为 `Subscribe`，标记 `msgtype_migrated_v2` 仅存在于宿主持久化配置（`/config`、`/state` 仍返回五键，不暴露内部键）。通过插件 UI 或 `/config` 保存的显式 `Plugin` 一定带标记并被尊重；若管理员绕过插件、通过宿主 API 直接写入 `msgtype=Plugin` 且此前从未产生标记，会被视为遗留配置迁移。`Plugin` 分类在宿主默认继承「系统」= 仅管理员，Fail-Closed 不广播 `notice.message`（MeowMsg 等收不到），插件在 Init/保存/发送解析到 `Plugin` 时均记录 WARN；如确需插件转发，须在宿主通知场景开关/渠道中显式将「插件」设为全部范围并开启对应渠道。
