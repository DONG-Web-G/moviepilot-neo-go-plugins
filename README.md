# MoviePilot Neo Go 插件

本仓库维护面向 **MoviePilot Neo（binary 插件 API v1）** 的插件源码、发布包与插件源索引。

## 插件源

在 Neo 的「插件库」中添加：

```text
https://raw.githubusercontent.com/DONG-Web-G/moviepilot-neo-go-plugins/main/registry.json
```

`registry.json` 中每个插件都包含 `id`、`version`、`permissions`、平台安装包 URL、文件大小和 `sha256`；Neo 安装时会按索引校验安装包完整性。

## 当前插件（v2026-12-31）

| 插件 | ID | 版本 | 说明 | 安装包 |
| --- | --- | --- | --- | --- |
| 媒体库刮削 | `LibraryScraper` | `3.3.2` | 定时刮削媒体库，补齐元数据与图片（受控本地刮削桥、季级剧集组、单集 NFO、请求级 mode；需最新宿主本地刮削桥；需宿主 ≥1.0.19-0） | `library-scraper/LibraryScraper-3.3.2-linux-amd64.tar.gz` |
| 自动转移做种 | `TorrentTransfer` | `1.0.44` | qBittorrent 做种转移到其他下载器（需宿主 ≥1.0.19-0） | `plugins/torrent-transfer/torrent-transfer-linux-amd64.tar.gz` |
| MeoW消息通知 | `MeowMsg` | `1.0.39` | MeoW 推送、富文本卡片、事件通知（事件去重与同批合并：整理 5 分钟/命中下载 60 秒窗口，抑制宿主重复入库通知；需宿主 ≥1.0.19-0） | `plugins/meowmsg/meowmsg-linux-amd64.tar.gz` |
| IYUU自动辅种 | `IYUUAutoSeed` | `1.0.47` | 对接 IYUU API 自动跨站辅种（需宿主 ≥1.0.19-0） | `plugins/iyuu-autoseed/iyuu-autoseed-linux-amd64.tar.gz` |
| 订阅助手（增强版） | `SubscribeAssistantEnhanced` | `0.9.34` | 订阅全生命周期自动化管理（需宿主 ≥1.0.19-0） | `plugins/subscribeassistantenhanced/subscribeassistantenhanced-linux-amd64.tar.gz` |
| 栖影自动签到 | `HDHavenSignIn` | `1.2.16` | 栖影 HDHaven 每日自动签到（Cookie 鉴权与会话 Cookie 自动轮换、普通/赌狗签到、失败重试、数据统计；需宿主 ≥1.0.19-0） | `plugins/hdhaven-signin/hdhaven-signin-linux-amd64.tar.gz` |
| 硬盘守卫 | `HardDiskGuard` | `0.4.8` | 保种到期后将本地源文件受控移动到 115 上传监控目录（自定义配置/数据统计界面与宿主目录选择；需宿主 ≥1.0.19-0，默认预演） | `plugins/harddiskguard/harddiskguard-linux-amd64.tar.gz` |
| 蜂巢论坛签到 | `FengchaoSignin` | `1.1.5` | 蜂巢论坛每日签到、PT 人生快照同步、论坛通知与身份/勋章/签到统计（配置/数据双页签；需宿主 ≥1.0.19-0） | `plugins/fengchao-signin/fengchao-signin-linux-amd64.tar.gz` |
| 下载任务分类与标签 | `DownloadSiteTag` | `1.1.5` | 自动给下载任务分类与打站点/剧名标签（历史补全、事件即时打标、qB 未使用标签清理；需宿主 ≥1.0.19-0） | `plugins/download-site-tag/download-site-tag-linux-amd64.tar.gz` |
| 订阅提醒 | `SubscribeReminder` | `1.1.6` | 推送当天订阅电视剧/电影更新（8 项分批、9 类消息类型；默认消息类型为「订阅」；无内置通知渠道时不误报未送达；需宿主 ≥1.0.19-0） | `plugins/subscribe-reminder/subscribe-reminder-linux-amd64.tar.gz` |
| 媒体库服务器刷新 | `MediaServerRefresh` | `1.0.3` | 入库后自动刷新 Emby/Jellyfin/Plex 服务器海报墙（上游 `jxxghp/MoviePilot-Plugins` MediaServerRefresh 1.3.3；事件 `transfer.complete`、延迟刷新、Jellyfin 根库、媒体服清单短缓存；需宿主 ≥1.0.19-0） | `plugins/media-server-refresh/media-server-refresh-linux-amd64.tar.gz` |
| 站点每日数据统计 | `SiteDailyStatistic` | `1.0.3` | 基于宿主站点用户快照统计每日数据（上游 `xiangt920/MoviePilot-Plugins` SiteDailyStatistic 3.4；总览/今日饼图/明细表/仪表盘/通知/远程命令/按域 API；需宿主 ≥1.0.19-0） | `plugins/site-daily-statistic/site-daily-statistic-linux-amd64.tar.gz` |
| PT 站点保号状态 | `PTDepilerMp` | `1.0.3` | 离线规则计算 PT 站点当前等级、保号状态与缺口（上游 `zyt0339/MoviePilot-Plugins` PTDepilerMp 1.38.18；内置 258 站规则；8 列详情页 + 仪表盘；需宿主 ≥1.0.19-0） | `plugins/pt-depiler-mp/pt-depiler-mp-linux-amd64.tar.gz` |
| 媒体库视觉封面 | `MediaCoverGenerator` | `1.0.4` | 为媒体库生成并上传静态/动态封面（CineCircuit `media_cover_generator` 1.0.10；17 种构图、15 种中/英文字体预设、文字质感、动态 WebP/APNG/GIF、预览与历史；事件按受影响媒体定位媒体库（宿主含 #592 库定位）；上传主封面遇本地/上游 413 自动降体积重传，需宿主 ≥1.0.19-0 与 ffmpeg） | `plugins/media-cover-generator/media-cover-generator-linux-amd64.tar.gz` |

> 旧版 `subscribe-assistant-enhanced`（0.1.0）已废弃并从仓库与索引中移除；请使用 `SubscribeAssistantEnhanced`。
>
> **宿主最新状态（2026-12-30，第 4 轮）**：正式版仍为 `v1.0.17`；`main`（`94a9913a`，29 commits after v1.0.17）已合入 #562/PR #577、#563/PR #575、#564/#565、#566/PR #572、#567/PR #579、#568/PR #578、#569/PR #574（文档契约）、#570/PR #576、#571/PR #573、#580 等。全部 10 款插件已按 main 94a9913 新契约完成运行时优雅降级适配，保持原 `min_core_version`（LibraryScraper/FengchaoSignin/DownloadSiteTag/SubscribeReminder `1.0.17+`，其余 `1.0.16`/`1.0.0`）；正式下一版本预期 v1.0.18（尚未发布/tag）。本轮关闭的宿主 Issue：#562/#563/#567/#568/#569/#570；新提交：#581/#582/#583/#584（详见文末本轮记录）。
>
> **第 5 轮补充（2026-12-30）**：宿主 `main` 已推进到 `dabdd6e5`（含 #585/#586/#587/#588，关闭上轮提交的 #581/#582/#583/#584）；本轮新增 3 款移植插件，并为媒体库封面提交宿主能力 Issue #591/#592（暂缓移植）、为站点用户数据桥提交 #590。详见文末第 5 轮记录。
>
> **第 6 轮补充（2026-12-30）**：三款移植插件再次与上游逐项对比查漏并升至 1.0.1（媒体服清单缓存/图标、站点格式化/命令/按域 API/图标、PT 舍入/规则解析/API 默认参数/仪表盘取数）；发布时保留远端并行提交 MeowMsg 1.0.37、SubscribeReminder 1.1.4（并修复并行提交对根 README/registry 中 SubscribeReminder 1.1.4 与第 6 轮记录的覆盖）。详见文末第 6 轮记录。
>
> **第 7 轮补充（2026-12-30）**：宿主 `v1.0.18` 正式版已发布（tag/main `85a680f3`；#590/PR #597、#591/PR #595 已合入并关闭；**#592 仍 open**：无同步/整理/刮削完成事件与按媒体定位库）。本轮新增第 14 款插件 **媒体库视觉封面（MediaCoverGenerator 1.0.0）**，按用户确认“按上游原样打包”字体与样例素材（上游 GPL-3.0，来源与许可见插件 README 及包内 `SOURCES.md`/OFL 文本）。因 #592 未实现，事件触发降级为延迟后按所选媒体库/所选服务器全部库刷新。详见文末第 7 轮记录。
>
> **第 8 轮补充（2026-12-30）**：宿主 `#592` 已由 PR #601 合入 `main`（实现 `5338a97a`，合并 `21d2cde0`；`main` 现 `bea2535f`；正式版仍为 `v1.0.18`）。维护者方案：不新增 `sync.completed`/批级事件；`media.scraped` 向后兼容扩展 `items`/`media_source`/`media_id`/`generated_files`，`media/exists` 扩展 `locations` 库定位（能力位 `event.media_scraped.details.v1`、`mediaserver.exists.libraries.v1`）。本轮将 **媒体库视觉封面升至 1.0.1**：事件延迟窗口聚合受影响媒体→定位受影响媒体库→仅刷新这些库；`sync.completed` 仍不触发；旧宿主 v1.0.18 自动回退旧的全量刷新。详见文末第 8 轮记录。
>
> **第 9 轮补充（2026-12-31）**：全部 14 款插件完成上游核心逻辑深度对齐（以 MP-V3 `plugins.v3` 或上游最新维护分支 `plugins.v2` 为逻辑基准，特殊三款经 CineCircuit 实装上游 1.7.3/1.4.4/2.2.4 核对），并与宿主最新 `main`（`54b6feb`，含 v1.0.18 后 #509/#592/#603/#606 等未发布内容）做前后端联动审查与新能力提前接入；同步向 `4Nest/moviepilot-neo-go` 提交 11 个经源码核实的宿主桥接 Issue（#607–#617）。本轮全部插件 patch 版本升级，索引与安装包同步重建。
>
> **第 10 轮补充（2026-12-31）**：第二轮前后端与宿主最新 `main`（`6549ec6`，已合入 #607–#613、#616、#617 修复）联动审查：按用户要求仅面向最新宿主能力、移除旧宿主兼容回退，并将全部插件 `min_core_version` 统一收紧至 `1.0.19-0`（拦截 v1.0.18 及更早，放行 v1.0.19-dev/beta 与正式版）；同时反向修正了第一轮部分临时兼容代码在新宿主上的副作用；本轮新发现并提交 1 个宿主缺陷 Issue #627（媒体库主封面上传链路丢失上游 HTTP 413 状态码，且上传侧 ErrImageTooLarge 被误映射为 8 MiB 读响应超限文案）；第一轮上报的 #607–#613、#616、#617 共 9 项已由开发者修复合入关闭（其后 #627、#614 亦已修复合入关闭，见第 11 轮补充；当前仅 #615 仍开放跟踪）。全部插件 patch 版本再次升级并重建安装包与索引。
>
> **第 11 轮补充（2026-12-31）**：宿主 `main` 推进至 `bbb254f`，第二轮上报的 **#627** 经 PR #628 修复合入关闭（媒体库主封面上传将本地与上游 413 统一映射为桥 HTTP 413，其他上游非 2xx 保留外层 502 并在 Message 标注 `媒体服务器返回 HTTP <status>`），此前上报的 **#614** 也经 PR #630 修复合入关闭（`NetFetch` 新增 opt-in `include_response_cookies`→`set_cookies` 与禁跟随 3xx 的 `location` 字段，并新增能力位 `net.fetch.cookies.v1`/`net.fetch.redirect_location.v1`）。跟进接入：MediaCoverGenerator 1.0.4 优化 413 重试候选的降质量+缩放跨度，HDHavenSignIn 1.2.16 对齐上游会话 Cookie 自动吸收合并与删除过期处理并透出安全的 3xx Location；`pluginsdk` vendor 同步至 `bbb254f`；`min_core_version` 保持 `1.0.19-0`（仅 #615 仍开放跟踪）。

### 媒体库刮削（LibraryScraper）

- 版本：`3.3.0`
- 最低宿主：Neo `1.0.19+`（manifest 门槛 `1.0.19-0`，兼容 `v1.0.19-dev`/`beta` 预发布与正式版；不支持 `v1.0.18` 及更早）
- 来源：基于 `jxxghp/MoviePilot-Plugins` V3 `libraryscraper` 功能移植
- 作者：`DONG-Web-G`

功能：

- 动态 5 段 Vixie Cron 定时刮削（`cron` 留空默认 `0 0 */7 * *`，保存时严格校验、Init 非法值回退默认；禁用时清空动态任务）+ `onlyonce` 约 3 秒后运行一次并持久化复位；宿主 `config_convergence` Init 幂等跳过一次性消费/回写
- 多目录扫描（`scraper_paths` 每行一个）、`#电影` / `#电视剧` 强制类型、`exclude_paths` 排除、跳过 Jellyfin `.trickplay`；电视剧产出剧集根、季目录与单集文件目标，电影以目录为目标
- NFO 身份：读取 `movie.nfo`/`<目录>.nfo`/`tvshow.nfo` 的 `uniqueid` 与旧式标签，按 `tmdb > imdb > tvdb > douban > bangumi > anilist` 取第一个合法身份；电视剧季目录/单集继承剧集根 `tvshow.nfo`；TMDB/Douban/Bangumi/AniList 直接提交，IMDb/TVDB 经 `ConvertMediaIdentity` 转 TMDB（失败回退路径识别并记录 WARN）
- 受控本地刮削桥（新宿主首选）：`HostClient.ScrapeLocalMedia`（`media.scrape.local.v1`，复用 `storage:write`，无需保存全局 `API_TOKEN`/宿主地址）；请求级 `mode`（默认 `missing_only`，配置 `force_all` 时 `force_all`）、`season`/`episode` 与 `episode_group` 随每次请求传入且不改宿主全局设置
- 季级剧集组沿用：从 `GET /host/v1/transfer/history`（`transfer:read`）分页读取整理历史，按 `media_source/media_id` 与转换后的 TMDB 身份匹配，按 `(date,id)` 倒序取每季最近 `episode_group`，展开 `S01`/`S01-S03` 季范围并写入季目录/单集请求；旧宿主无能力位时跳过
- 单集 NFO/缩略图：宿主目录目标只写剧集/季级资产，因此额外为单集文件目标请求单集 NFO 与 `-thumb.jpg`；非 `force_all` 下已存在 `.nfo` 与 `-thumb.jpg` 的单集跳过
- 旧宿主回退：未宣告 `media.scrape.local.v1` 时回退 `POST {api_url}/api/v1/media/scrape/local`，使用 `api_url`/`api_token`（`X-API-KEY` 或 `API_TOKEN` 环境变量）；按宿主 `{success,message,data}` 判定结果，单实例运行保护
- 动作：`/config`（GET/POST）、`/scan`（仅本地扫描）、`/run`、`/status`（含 `bridge_supported`/`mode_effective`，不输出 Token）
- 权限：`config:read`、`config:write`、`kv:read`、`kv:write`、`metadata:read`、`storage:write`、`transfer:read`
- 已知限制：`force_all` 下宿主单集请求也会重复处理剧集/季级资产（宿主 Issue #582）；整理历史无媒体身份过滤，当前每轮最多扫描 5000 条（宿主 Issue #581）；多集文件按首集处理；旧宿主回退仍需 API Token；串行刮削受宿主 10 分钟预算约束

### 自动转移做种（TorrentTransfer）

- 版本：`1.0.42`
- 来源：移植自 `jxxghp/MoviePilot-Plugins` 的 TorrentTransfer（原作者 ShowMak3r19）
- 作者：`DONG-Web-G`

功能：

- 基于宿主 `HostClient` 的 `ListDownloaders` / `TransferTorrent` 将 qBittorrent 已完成做种转移到宿主已配置的其他下载器（Transmission / rTorrent 等）
- 支持源/目标下载器、路径映射、标签与分类过滤
- 校验后自动开始、待跟踪队列、删除源种子、重复检测与历史记录
- 兼容 qB 5.x BEP-52 Hybrid/v2 跨下载器 hash 别名：使用宿主转种回执的目标实际 hash 跟踪队列，并持久化源→目标 hash 映射避免重复转种
- 复用宿主下载器与通知能力
- 自定义 iframe 配置页（`ui.mode: hybrid`），适配宿主亮/暗色与自定义主题令牌
- 「配置」与「运行记录」拆分为独立页签，支持 `#history` 深链定位
- 宿主 v1.0.17/最新 main 适配（1.0.40）：新增 `action_routes`（`/recheck` 600s，与 cron 10 分钟预算对齐；iframe 等待同步 600s）；Cron 校验改用 SDK `ValidateCronExpr`（支持 `jan..dec`/`sun..sat`、`0`/`7` 周日、严格步长/跨度）；onlyonce 第二次收敛 Init 已核对不重复/不取消并补测试；通知 `MType=资源下载`、Bridge v2、不接入种子 trackers（与上游一致）
- 宿主 main 94a9913 预适配（1.0.41）：#563 Init reason（`config_convergence` 跳过 onlyonce 消费/ConfigSave/异步启动，空 reason 保留旧逻辑）；#569 核对 Init 不获取 `runMu`、`kvGetWithRetry` 有界且受 ctx 约束、在途历史/待跟踪/别名合并保护；#562/#568/#570/#560 无引用记录
- iframe 首屏高度修复（Bridge v2 握手门禁）：高度上报函数在 `readySent` 前直接返回，`sendReadyToHost` 在 v2/窗口两条握手路径成功后重置高度去重节流（`lastSentHeight`/`lastSentAt`）并用 `setTimeout(..., 0)` 立即补发真实高度；修复初始 `resize` 早于 `ready` 被宿主丢弃后首屏停在默认 420px、约 2–3 秒才展开的问题。新增 `ui_bridge_ready_test.go` 回归测试

### MeoW消息通知（MeowMsg）

- 版本：`1.0.37`
- 来源：参考 MeoW 消息通知 2.13.0 的 Neo 重新设计实现
- 作者：`DONG-Web-G`

功能：

- MeoW 推送、富文本 / HTTPS 图片卡片、413 分档降级、历史统计
- 订阅事件：`notice.message`、`transfer.complete`、`subscribe.matched`、`subscribe.added`、`subscribe.complete`、`download.added`、`media.scraped`
- 消息类型过滤、手动发送与测试发送
- 推送经宿主 `net/fetch` 代发（SSRF 校验，仅支持公网地址）
- 自定义 iframe 配置页（20 个配置字段 + 底部保存/取消），适配宿主主题令牌
- 已移除「系统代理 / 宿主全局代理」配置项，请求固定直连
- 整理入库事件按媒体类型展示季集（电影不显示 `S00`），多集包按宿主 `episodes` 展示区间
- 事件去重与同批合并（1.0.35 起，默认开启）：窗口内重复事件只推一次；同批多集整理/刮削事件按媒体合并为一张卡片（`S01E01-E04`、`入库成功（N 个文件）`）；1.0.36 起 `subscribe.matched`/`download.added` 同媒体同季也参与合并，一次订阅命中 5 集从 10 条合并为 1 张「订阅命中并推送下载」卡片，并修正 `subscribe.added` 卡片标题为「新增订阅」；1.0.37 起整理/刮削改为 5 分钟固定等待窗口（`organize_window`，E01 与几分钟后入库的 E02–E05 合并）、命中下载改为 60 秒固定等待窗口（`aggregate_window`），并抑制宿主补发的重复「🎬 入库完成」批次通知
- 宿主热更新重发 Init 时停止旧事件 worker 并取消在途事件；命中授权门禁时重查宿主权限，运行期补授立即生效
- 宿主 v1.0.17/最新 main 适配（1.0.32）：通知分类补齐宿主 10 类（含「智能体」）及全部别名，`msgtypes` 过滤按宿主「系统/插件」回退矩阵；新增 `action_routes`（`/send`、`/config` 180s）；`download.added` 卡片读取 `site_name`/`title_year`/`media_type`/`season_episode`/`download_episodes`/`torrent_title`/`tmdbid` 等新字段；`genre_ids` 三态不消费（卡片类型来自 TMDB 补全）；Bridge v2 核对
- 宿主 main 94a9913 预适配（1.0.33）：#562 `title_is_fallback`（回退资源名只展示一次为「种子」，干净标题取 `title_year`）；#568 `transfer.complete` 消费 `media_source`/`media_id`/`episode_group`（非 TMDB 展示媒体标识、剧集组）；#570 剧集卡片新增「连载状态/下集/最新集」；Init 审计不写配置、无长动作锁（上界约 8.5s）；通知分类/Fail-Closed 行为不变并补文档
- 上游说明：工作区可见 `plugins.v2/meowmsg` 为 1.0.1（作者 Licardo），非 README 所述 XIGUA 2.13.0；分类语义以宿主 v1.0.17 #535 与 V3 `MessageType` 为准
- iframe 首屏高度修复（Bridge v2 握手门禁）：高度上报函数在 `readySent` 前直接返回，`sendReadyToHost` 在 v2/窗口两条握手路径成功后重置高度去重节流（`lastSentHeight`/`lastSentAt`）并用 `setTimeout(..., 0)` 立即补发真实高度；修复初始 `resize` 早于 `ready` 被宿主丢弃后首屏停在默认 420px、约 2–3 秒才展开的问题。新增 `ui_bridge_ready_test.go` 回归测试

### IYUU自动辅种（IYUUAutoSeed）

- 版本：`1.0.45`
- 来源：基于 `jxxghp/MoviePilot-Plugins` V3 `iyuuautoseed` 逻辑移植（原作者 jxxghp / CKun / ShowMak3r19）
- 作者：`DONG-Web-G`

功能：

- 对接新版 `2025.iyuu.cn` API，按 50 条批量查询下载器已完成种子的可辅站点并自动辅种
- 支持 qBittorrent / Transmission，并在宿主配置 rTorrent 时同样支持；复用宿主下载器与站点 Cookie / API Key
- 使用宿主 `AddTorrent` 回执的实际目标 hash 维护校验队列，兼容 qB 5.x BEP-52 Hybrid/v2
- 支持跳过校验（`skipverify`）、辅种后自动开始、复用保存路径、站点域名标签
- 支持不辅种标签、不辅种目录（`nopaths`）、最小体积（`size`）
- 支持 CookieCloud 与站点 Passkey（精确/子域匹配）
- 支持 `https=1` 特殊站点参数与 M-Team / Monika / GPW / 详情页抓取等专用下载链接
- 对齐 V3 的校验完成检查（`check_recheck`，每 3 分钟一次）与成功/临时失败/永久失败缓存
- 宿主站点限流：读取宿主 v1.0.16+ `SiteSummary` 的 `limit_interval/limit_count/limit_seconds`，在每次站点请求（含直连回退）前执行窗口/最小间隔等待；宿主 `SiteFetch`/`FetchSiteTorrent` 自身也执行共享限流，与插件「单站取种限频」叠加
- IYUU 接口容错：读超时/连接重置等待 2 秒补打一次，频控按 10/20/30 秒退避；同一轮抖动容忍 2 次，第 3 次中止剩余批次并跳过本轮校验检查
- 自定义 iframe 配置页（`ui.mode: hybrid`），「配置」「运行记录」两个独立页签
- 宿主 v1.0.17/最新 main 适配（1.0.43）：新增 `action_routes`（`/recheck` 600s、`/diag` 180s、`/config` 180s、`/clear` 120s）；Cron 校验改用 SDK `ValidateCronExpr`；onlyonce/clearcache 第二次收敛 Init 已核对不重复/不取消并补测试；不读取种子 trackers（与上游一致）；通知/Bridge v2 核对
- 宿主 main 94a9913 预适配（1.0.44）：#563 Init reason（convergence 跳过 `consumeOneShot`/清缓存/ConfigSave/启动）；#569 核对 Init 不取 `runMu`/`recheckMu`；启动态 KV 每进程仅首载一次，避免热更新/收敛用旧 KV 覆盖在途辅种状态；#562/#568/#570/#560 无引用记录
- iframe 首屏高度修复（Bridge v2 握手门禁）：高度上报函数在 `readySent` 前直接返回，`sendReadyToHost` 在 v2/窗口两条握手路径成功后重置高度去重节流（`lastSentHeight`/`lastSentAt`）并用 `setTimeout(..., 0)` 立即补发真实高度；修复初始 `resize` 早于 `ready` 被宿主丢弃后首屏停在默认 420px、约 2–3 秒才展开的问题。新增 `ui_bridge_ready_test.go` 回归测试

### 订阅助手（增强版）（SubscribeAssistantEnhanced）

- 版本：`0.9.32`
- 来源：Go 移植自 `InfinityPacer/MoviePilot-Plugins` V3 0.8.2（原作者 InfinityPacer）
- 作者：`DONG-Web-G`

功能：

- 多场景管理订阅，覆盖订阅待定、自动暂停、暂停低频补搜、无下载处理
- 下载超时 / Tracker / 手动删种与补搜、跳过近期删除
- 自动洗版与分集转全集、整理记录两阶段清理
- 完结守卫多信号引擎、站点集数探测、完成前观察、完成后增集自动纠错
- 识别增强及远程切换状态
- 声明自定义通知类型（待定、暂停/恢复、无下载、洗版、下载异常、清理、完成前观察/纠错、识别增强、维护巡检）
- 命令 `/subscribe_toggle`，事件与 hooks 接入宿主生命周期
- 自定义 iframe 配置页（`ui.mode: hybrid`）
- 宿主 v1.0.17/最新 main 适配（0.9.30）：manifest 新增 10 条 `action_routes`（`/run` 600s；`/meta-check`/`/download-check`/`/best-version-check`/`/verify-check`/`/reset-pending`/`/reset-tasks` 180s；`/common-check`/`/backfill`/`/config` 300s）与 UI 超时对齐；`best_version_cron` 严格 Vixie 校验并回退/告警；订阅媒体识别优先 `ConvertMediaIdentity`（含显式季号），回退名称/豆瓣；`GetTMDBMetadata` 消费 `ReleaseDate`/`Seasons`、`GetTMDBTVEpisodesWithOptions` 支持 `episode_group` 回退；`RecognizeMedia` 消费 `Recognized`/`Degraded`/`ErrorCode` 且 Degraded 不写二次缓存；`download.added`/历史区分标题/种子名并按规范身份匹配订阅；通知/Bridge/NetFetch 核对
- 宿主 main 94a9913 预适配（0.9.31）：#570 host-only 路径消费 `Status`/`NextEpisodeToAir`/`LastEpisodeToAir`/`episode_type`（E/I 完结信号无需插件 TMDB Key，旧宿主回退 Raw）；#562 `title_is_fallback` 历史匹配候选分级；#568 整理历史/`transfer.complete` 消费 `media_source`/`media_id`/`episode_group` 并支持 `S01-S03` 季范围；#563 Init reason（convergence 幂等跳过一次性消费/ConfigSave/StopAll/迁移）；#569 `reset_task`/`backfill_best_version_now` 改为始终后台执行、`ConfigGet` 移出 `p.mu` 并加 10s 预算
- 已知限制：未配置插件 TMDB Key 时 host-only 路径的逐季 `air_date` 仍缺失（宿主 Issue #584；`Status`/`NextEpisodeToAir`/`LastEpisodeToAir`/`episode_type` 已由 #570 补齐），季开播日会回退 `FirstAirDate`
- iframe 首屏高度修复（Bridge v2 握手门禁）：高度上报函数在 `readySent` 前直接返回，`sendReadyToHost` 在 v2/窗口两条握手路径成功后重置高度去重节流（`lastSentHeight`/`lastSentAt`）并用 `setTimeout(..., 0)` 立即补发真实高度；修复初始 `resize` 早于 `ready` 被宿主丢弃后首屏停在默认 420px、约 2–3 秒才展开的问题。新增 `ui_bridge_ready_test.go` 回归测试

### 栖影自动签到（HDHavenSignIn）

- 版本：`1.2.13`
- 类型：Neo binary 插件（hybrid iframe 配置页）
- 站点：栖影 HDHaven（`https://hdhaven.com`）
- 作者：`DONG-Web-G`

功能：

- 每日定时自动签到（5 段 Cron，默认 `30 8 * * *`）
- 两种签到模式：`normal` 普通签到 / `gambler` 赌狗签到（`/api/account/checkin/gamble`）
- 会话 Cookie 鉴权（`hdh_session`）：浏览器登录后复制请求头 Cookie 粘贴到配置；保存时只修剪首尾空白/换行，不压缩 Cookie 内部内容，界面以掩码展示并标明真实字符数，避免误以为 Cookie 被截短
- 失败自动重试：按「重试次数 + 重试间隔」进入重试队列，`*/10 * * * *` 检查任务到点重试；跨午夜在计划时间 24 小时内保留重试，禁用态不承诺自动重试；会话失效/环境校验类错误不盲目重试
- 防重复签到：当日已有成功/已签到记录时跳过；接口 409 或「已签到」文案按已签到处理；「立即签到一次」跳过后仍写入运行记录以提供完成反馈
- 账号切换隔离：Cookie/站点变化时清空账号缓存、历史、运行与重试状态并丢弃在途旧响应；宿主 API 热更新与重启恢复按 Cookie 指纹识别切换
- 结果通知（宿主 `notify:send`，分类「站点」）、账号信息（昵称/等级/积分/保号期限）与签到记录/运行记录展示
- 经宿主 `net/fetch` 代发请求并附加类浏览器请求头（`sec-ch-ua` / `sec-fetch-*`），支持复用宿主全局代理通过 Cloudflare 校验
- 自定义 iframe 配置页，「配置」与「运行记录」拆分为独立页签
- 宿主 v1.0.17/最新 main 适配（1.2.11）：onlyonce 路径增加 2 秒收敛闸门，避免第二次收敛 Init 被刚启动的签到阻塞；`/recheck` 声明 120s（最坏约 70s）；Cron 校验改用 SDK `ValidateCronExpr`（支持名称/`0`/`7`/严格步长）；iframe `/run` 等待 120s；通知 `MType=站点`、Bridge v2、NetFetch 核对；手动/定时 `/run` 与热更新 Init 的锁竞争记录宿主 Issue #569
- 宿主 main 94a9913 预适配（1.2.12，修复 #569）：移除 Init 对 `runMu` 的获取与临时 `onceConvergeGrace`/`onceGate` 闸门，Init 仅持 `configMu` + 短 `p.mu`；状态 KV 每进程仅首启加载一次（`stateLoaded`），热更新以内存为准；在途签到按配置快照+账号代际丢弃旧账号结果；#563 Init reason（convergence 跳过 onlyonce 消费/ConfigSave/重排）
- iframe 首屏高度修复（Bridge v2 握手门禁）：高度上报函数在 `readySent` 前直接返回，`sendReadyToHost` 在 v2/窗口两条握手路径成功后重置高度去重节流（`lastSentHeight`/`lastSentAt`）并用 `setTimeout(..., 0)` 立即补发真实高度；修复初始 `resize` 早于 `ready` 被宿主丢弃后首屏停在默认 420px、约 2–3 秒才展开的问题。新增 `ui_bridge_ready_test.go` 回归测试

### 硬盘守卫（HardDiskGuard）

- 版本：`0.4.6`
- 最低宿主：Neo `1.0.19+`（manifest 门槛 `1.0.19-0`，兼容 `v1.0.19-dev`/`beta` 预发布与正式版；不支持 `v1.0.18` 及更早）
- 来源：CineCircuit `seed-upload-after-seed` 1.7.3（保种到期移到 115 上传目录）
- 类型：Neo binary 插件（`hybrid iframe` 配置/数据统计 UI，需 `ui:esm`；未授权时宿主回退原生 JSON Schema UI）
- 作者：`DONG-Web-G`

功能：

- 扫描 qBittorrent / Transmission 本地保种任务，按完成状态、最短保种时长、必须/排除标签与目录对应筛选；完成时间和做种时长带旧快照回退
- 自定义前端（0.4.0）：数据统计页（状态卡、4 指标、立即检查、策略设置、目录对应、保种等待中、逐任务移动记录与两步确认清除）与配置页（目录配置默认折叠、多行增删/复制/排序、宿主白名单目录选择、联动删除、下载器多选）；入口 `ui/index.html`，动作 `/meta`、`/browse_dirs`（别名 `/local-folders`）、`move_records`；保留原生 `UISchema` 回退
- 目录映射支持 `名称 | movie/tv | 保种目录 => 上传目录` 与旧格式，最长前缀优先；通过宿主脱敏下载上下文补齐任务媒体类型，按类型选行并记录不匹配 skipped
- 默认预演；宿主能力就绪时预演调用只读 `storage.move` 做源存在/目标冲突校验，否则明确标注仅本地路径预演
- 真实移动经宿主 `storage.move.v1`（独立高危 `storage:move`）完成，保留相对保种根路径，宿主负责白名单根校验、缺失目标父目录创建、冲突保护、同盘原子落位及跨盘校验复制替换
- 正确处理 `source_remaining`：目标已落位但源清理失败记为 moved + 源残留，不误报完整成功也不永久卡在冲突
- 默认清理空源任务目录：新移动使用宿主 `cleanup_empty_parents` / `preserve_dirs`，历史遗留 moved 状态（含 `source_remaining` 解除后）通过受控目录列表 + 非递归删除补齐，优先使用状态中的 `SourceRoot`，不删保种根、保存目录或非空目录
- 声明并接入宿主主仪表盘组件：`ui.dashboard_widget` + `enabled_config_key: dashboard_widget`，展示等待/移动/待清理/源残留指标、移动能力状态和等待任务列表
- 同一 hash 被重新添加且 `added_on` 变化时重置旧代际状态；源文件缺失按 skipped 处理
- 可选移动后删除下载器任务（默认关闭）：携带 `added_on` 与 `downloader.delete_guard.v1` 代际校验，`delete_files=false`，不匹配/缺失时 fail-closed
- 可选整理历史联动清理（默认关闭）：`history` / `history_media` / `history_source_media` / `history_source_media_strm` 四种范围均接入宿主受控删除；v1.0.16 `transfer.history_delete_guard.v1` 下源文件/STRM 范围显式传 `delete_strm`，缺失守卫时按范围 fail-closed。按下载 hash + 本地硬链接模式 + 源路径/严格名称匹配，支持游标全量回退与失败重试
- 任务状态 GC（只清理成功读取的下载器；读取失败不误删；moved 未清理始终保留）；配置备份/恢复（恢复后保持未启用）；KV 状态/历史/已处理历史 ID；移动通知与原生状态页
- 真实移动、删任务和联动清理均有宿主能力探测与清晰降级，插件不读取数据库/配置/Token，不直接操作宿主文件系统

宿主能力进展：

- #469 → PR #473：受控 `storage:move`（已合入 main，预期随 `v1.0.16+` 发布；`v1.0.15` 不含）；
- #470 → PR #471/#472：`added_on` 代际校验；
- #474 → PR #477：插件主仪表盘组件，本插件 0.3.2 已接入；
- #475 → PR #476：`storage.move` 空源父目录清理，本插件 0.3.2 已接入新字段；
- #478 → PR #479：`DeleteTransferHistory` 安全删除守卫（`transfer.history_delete_guard.v1`、`delete_strm` 显式控制 STRM）；v1.0.16 已包含，本插件 0.3.3 起据此启用源文件/STRM 范围。
- #509（open，功能）：社区插件 iframe 无法调用宿主目录选择器；维护者已确认采用 `pickDirectory` + `configured_roots` 方案，待排期实现；本插件 0.4.0 已优先调用并保留自绘选择器回退。
- #510（已修复，PR #513 合入 main）：`/host/v1/storage/list|read` 本地根白名单与 `storage/move` 对齐，纳入已启用下载器本地 `save_path` 根并过滤危险根；插件 0.4.0 的保存/启用校验已兼容该行为。
- 宿主 v1.0.17/最新 main 适配（0.4.4）：动作超时 `action_routes` 与 iframe 等待对齐（`/config`、`/clear*`、`/force_cleanup`、`/restore_config` 180s；`/meta` 240s；`/browse_dirs` 120s）；`storage.move` 的 `cleanup_empty_parents`/`preserve_dirs`/`cleaned_empty_dirs`/`cleanup_warnings` 已接入且保留更严格插件侧清理；`GetDownloadContext` 新字段不参与匹配；dashboard/cron/通知/Bridge 核对。
- 宿主 main 94a9913 预适配（0.4.5）：#563 核对 Init 不消费 `run_once`（仅保存路径消费，无需 reason 分支）；#569 状态 KV 每进程仅首载一次（`stateLoaded`），热更新/收敛不再用旧 KV 覆盖在途清理/扫描状态，Init 不取 `runMu`；#568/#562 保持“源路径精确匹配+hash 代际+首层目录名”匹配，不引入媒体身份/标题（避免扩大删除范围）。
- iframe 首屏高度修复（Bridge v2 握手门禁）：高度上报函数在 `readySent` 前直接返回，`sendReadyToHost` 在 v2/窗口两条握手路径成功后重置高度去重节流（`lastSentHeight`/`lastSentAt`）并用 `setTimeout(..., 0)` 立即补发真实高度；修复初始 `resize` 早于 `ready` 被宿主丢弃后首屏停在默认 420px、约 2–3 秒才展开的问题。新增 `ui_bridge_ready_test.go` 回归测试

### 蜂巢论坛签到（FengchaoSignin）

- 版本：`1.1.3`
- 最低宿主：Neo `1.0.19+`（manifest 门槛 `1.0.19-0`，兼容 `v1.0.19-dev`/`beta` 预发布与正式版；不支持 `v1.0.18` 及更早）
- 来源：移植自 `madrays/MoviePilot-Plugins` V3 `plugins.v3/fengchaosignin/__init__.py` v3.1.10（上游作者 `madrays`，commit `5e3f834437eb062658861216ad4c34d140a4c05a`）
- 类型：Neo binary 插件（hybrid iframe；单 iframe 以「配置 / 数据」页签承载 V3 的 `get_form` 与 `get_page` 两个独立弹窗；需 `ui:esm`）
- 作者：`DONG-Web-G`

功能：

- 全部 25 项配置项与默认值、24 个表单字段顺序、hero / 3 个分区卡片 / 3 个折叠面板按上游 `get_form()` 组件树复刻；数据页按 `get_page()` 复刻身份卡、六维能力画像、勋章分组、签到日历、PT 人生与签到记录表
- MP 专用 API Key 鉴权、每日签到（默认 `30 8 * * *`，触发后 0–30 分钟随机错峰）、签到失败重试、结果通知、签到历史合并与保留天数清理
- PT 人生快照：默认启用；定时（默认 `0 3 * * *`，触发后 0–2 小时随机错峰）/ 签到 / 立即同步路径完整；含失败重试、通知、30/90/180 秒本地就绪重试；通过宿主 `ListSiteUserData`（能力 `site.userdata.v1`、独立只读权限 `site:userdata:read`）读取受管站点最新快照，未授权时明确提示授权，不上传空快照（#531）
- 论坛站外通知：Webhook 注册 / 启用 / 关闭 / 候选地址测试、token 与 instance 校验、限流、幂等、事件渲染与投递完整保留；通过 manifest `http_proxy.public_routes` 与高危权限 `public:route` 暴露 `/api/v1/plugin/public/FengchaoSignin/fengchao_webhook`（`ServePublicHTTP`）；未授权或缺少能力位时不向论坛注册不可回连地址并做 6 小时节流告警（#532）
- API 端点 `/fengchao_test`、`/fengchao_checkin`、`/fengchao_sync`、`/fengchao_status`、`/fengchao_webhook` 与代理路由；全部经宿主 NetFetch（GET/POST/PUT、`FollowRedirects=false`、诊断响应头 `X-Request-Id`/`X-Trace-Id`/`CF-Ray`），不再保留直连回退（#539）
- 定时任务通过宿主动态 cron 暴露；Cron 按 APScheduler 3.x 语义校验/匹配（数字星期 0=周一…6=周日、DOM/DOW AND、`last`），宿主执行数字 Vixie 超集表达式并由 `OnCron` 精确过滤；宿主 v1.0.17 已补齐名称/严格校验/非法表达式报错与 `ValidateCronExpr`，但仍保持单一 Vixie 语义（0/7=周日、DOM/DOW OR），插件生成的表达式均通过严格校验（#553）；`onlyonce` 复位持久化并延迟执行；进程内随机错峰与失败重试任务与上游 APScheduler 行为对应
- UI：Bridge v2/v1 nonce 自动协商、主题令牌、resize、pagehide unload、`--mp-panel-available-height`；页签容器为适配 Neo 单 iframe 的必要调整，页内组件树与上游一致；无外链脚本/样式/字体
- 验证：124 个顶层测试函数（含 38 个子用例共 162 项）PASS、0 FAIL/SKIP；`go vet` 通过；Linux amd64 二进制 ELF64 x86-64

宿主能力接入（v1.0.17）：`#531` 站点用户统计、`#532` 社区插件公开 Webhook 回调路由、`#539` NetFetch PUT / 禁止重定向 / 诊断响应头均已接入并移除旧兼容回退；`#553` 宿主保持单一 Vixie 语义并补齐名称/校验/错误可见性，插件侧 APScheduler 语义转换与过滤保留；`#538` 不涉及本插件。1.1.1 补充 `action_routes` 长动作超时声明、公开路由 gating 失败后恢复重验证、空 `account` 处理与 Python `str(float)` bonus 语义等。1.1.2 消费 `InitRequest.Reason`（`config_convergence` 只应用配置/返回 Cron，跳过一次性消费/重排/IO），并改为按变更写 KV 减少正常 Init 重复落盘；保留旧宿主空 reason 逻辑。剩余实现差异（站点 `domain` 与上游 `url`、`public:route` 授权与边缘限流、首次保存前语义、通知默认链接/图标与同步投递等）详见 `plugins/fengchao-signin/README.md` 与 `_port-upstream/fengchao_host_gaps.md`。
- iframe 首屏高度修复（Bridge v2 握手门禁）：高度上报函数在 `readySent` 前直接返回，`sendReadyToHost` 在 v2/窗口两条握手路径成功后重置高度去重节流（`lastSentHeight`/`lastSentAt`）并用 `setTimeout(..., 0)` 立即补发真实高度；修复初始 `resize` 早于 `ready` 被宿主丢弃后首屏停在默认 420px、约 2–3 秒才展开的问题。新增 `ui_bridge_ready_test.go` 回归测试

### 下载任务分类与标签（DownloadSiteTag）

- 版本：`1.1.3`
- 最低宿主：Neo `1.0.19+`（manifest 门槛 `1.0.19-0`，兼容 `v1.0.19-dev`/`beta` 预发布与正式版；不支持 `v1.0.18` 及更早）
- 来源：移植自 `jxxghp/MoviePilot-Plugins` V3 `plugins.v3/downloadsitetag/__init__.py` v3.3.1（上游作者「叮叮当」/ `cikezhu`，commit `10b38db994dfffc3ad1dc712515448cc475603f3`）
- 类型：Neo binary 插件（hybrid iframe 配置页；需 `ui:esm`）
- 作者：`DONG-Web-G`

功能：

- 全部 18 项配置项/默认值、12 行 `get_form()` 组件树、字段顺序与 `cols/md` 比例、3 处 VAlert、tracker 默认映射文本均与上游一致（组件树与默认值经 AST 程序化比对 0 差异）
- 历史补全：按 `added_on` 稳定排序、按 `(size, name)` 关联辅种并清空站点；站点标签（下载历史 → 已有站点索引标签 → 全部 tracker 映射 / 域名反查）、剧名标签、电影/电视/动漫分类、前缀迁移旧裸标签（不做 `endswith` 泛化删除）、仅变化时写回；下载历史直接使用宿主 v1.0.17 `media_source`/`media_id` 成对身份（`tmdb`/`themoviedb` 归一），分类仅在明确 TMDB 身份且类型为电视剧时查询 TMDB（#537）
- `download.added` 事件即时打标签：按事件声明下载器过滤、异步处理避开事件投递超时；优先直接使用宿主 v1.0.17 透传的 `site_name`/`media_type`/`genre_ids`/`media_source`/`media_id` 与快照 `trackers []string`（#537），字段缺失才回退下载历史/下载上下文/TMDB/识别；题材不可得时不写分类，留待历史扫描修正（避免锁错动漫/电视分类）
- 媒体标题识别与 Python 兼容键 `["name","year","type"]` 缓存 `MediaTitleCacheV2`：消费宿主 v1.0.17 `Recognized`/`Degraded`/`ErrorCode`（#552）——确认无匹配写 `{}` 负缓存并在下轮复用，`degraded`/宿主错误不缓存下轮重试；成功时缓存标题与别名，别名沿用；qB `remove → append → setCategory` 顺序与分类失败重试；Transmission/rTorrent 使用 `mode=set` 原始 ∪ 新增 − 待删；非 qB 不设置分类
- 调度：计划任务按 APScheduler 3.x 语义校验/匹配并翻译为宿主数字 Vixie 超集、由 `OnCron` 精确过滤；固定间隔走进程内定时器（分钟最小 5 分钟）、`enabled_del_tags` 注册每 5 分钟清理任务；`onlyonce` 复位持久化并延迟 3 秒执行；禁用时清空动态 cron
- 未使用标签清理完整启用（仅 qB）：按下载器维护 `SyncDownloaderChanges` 增量游标（首次建立基线不清理、`removed_hashes` 触发清理、`full_update` 重置），`ListDownloaderTags` 清册 + 刷新种子快照后计算未使用标签，调用 `DeleteDownloaderTags(UnusedOnly=true)` 删除并记录 `Deleted`/`Skipped`；保存配置/重新初始化清空游标（#533）
- UI：Bridge v2/v1、主题令牌、resize、pagehide unload、`--mp-panel-available-height`；无页头/页签/详情页，仅保留 V3 配置页外层取消/保存动作栏；无外链、无 `window.confirm/alert/prompt`、无 localStorage/sessionStorage
- 验证：163 个顶层测试函数（含 213 个子用例共 376 项）PASS、0 FAIL/SKIP；`go vet` 通过；Linux amd64 二进制 ELF64 x86-64

宿主能力接入（v1.0.17）：`#533` 标签清册/清理与 qB 增量、`#537` 完整 tracker 列表 / `download.added` 上下文 / 下载历史媒体身份、`#552` `RecognizeMedia` 识别信号均已接入并移除降级回退；`#538` 宿主明确不扩展（不新增 `names` 字段、动漫题材固定 `[16]`，插件保持 `[title,en_title,original_title]` 近似方案）；`#553` 宿主保持单一 Vixie 语义并补齐名称/校验/错误可见性，插件侧 APScheduler 语义转换与过滤保留。1.1.1 复核确认仍有宿主边界：`#560` qB 快照只有单 tracker、无历史辅种无法取全量；`#561` 订阅自动下载事件缺 `genre_ids` 且空列表被 `omitempty` 丢弃；`#562` 下载历史/事件 `title` 回退种子资源名、Web 带身份无 Title 不回填。**1.1.2**：`download.added` 消费 `#562 title_is_fallback`（true 时改用 `torrent_title` 本地解析片名与 `title_year` 年份提示，分类仍优先媒体身份）；`Init` 消费 `#563 reason`（`config_convergence` 保留 pending、跳过 ConfigSave/游标重置/清理触发）；#560/#561 已随 main PR #564/#565 修复、插件自动受益。插件已实现有历史行时的 `GetDownloadContext` tracker 补全、标题回退保守清洗、>500 标签分块删除与 Init 缓存重载；剩余差异（标签清册 2000 上限、游标重建、本地 `MetaInfo` 近似等）详见 `plugins/download-site-tag/README.md` 与 `_port-upstream/downloadsitetag_host_gaps.md`。
- iframe 首屏高度修复（Bridge v2 握手门禁）：高度上报函数在 `readySent` 前直接返回，`sendReadyToHost` 在 v2/窗口两条握手路径成功后重置高度去重节流（`lastSentHeight`/`lastSentAt`）并用 `setTimeout(..., 0)` 立即补发真实高度；修复初始 `resize` 早于 `ready` 被宿主丢弃后首屏停在默认 420px、约 2–3 秒才展开的问题。新增 `ui_bridge_ready_test.go` 回归测试

### 订阅提醒（SubscribeReminder）

- 版本：`1.1.4`
- 最低宿主：Neo `1.0.19+`（manifest 门槛 `1.0.19-0`，兼容 `v1.0.19-dev`/`beta` 预发布与正式版；不支持 `v1.0.18` 及更早）
- 来源：移植自 `thsrite/MoviePilot-Plugins` V3 `plugins.v3/subscribereminder/__init__.py` v2.0.0（上游作者 `thsrite`，commit `50e27d53134f9f2879fd1c53ffcf67b4284934cd`）
- 类型：Neo binary 插件（hybrid iframe 配置页；需 `ui:esm`）
- 作者：`DONG-Web-G`

功能：

- 5 项配置键/默认值与 `get_form()` 3 行组件树一致：启用插件 / 立即运行一次（2 个 `md=4` 开关）、时间 / 订阅类型 / 9 项消息类型（3 个 `md=4` 字段）、`VAlert info tonal` 提示；上游 `get_page()` 为空，不增加详情页、页头或页签
- 电视剧：按完整 `media_source/media_id` 解析身份（不回退旧 `tmdbid`），非 TMDB 身份（豆瓣/Bangumi/AniList/TVDB/IMDB 及动态 `MediaSource`）通过宿主 `ConvertMediaIdentity`（附带 `Season`）转换为 TMDB（#551/#536），再调用 `GetTMDBTVEpisodesWithOptions` 查询配置季逐集元数据并透传 `episode_group`（#534），合并当天集号（如 `E03-E04`）；电影：按身份读取上映日期（TMDB 使用结构化 `ReleaseDate`，豆瓣用原生字段，其他来源先转换）并仅当天提醒（#534）
- 消息可达性（#535 + 本轮调整）：插件仍透传 9 项中文 `MType`；**默认消息类型改为「订阅」（Subscribe）**，旧配置遗留的 `Plugin`/`插件` 在 Init 时一次性迁移为 `Subscribe`（内部标记 `msgtype_migrated_v2`，已有标记后尊重显式 `Plugin`）；保留 `Plugin` 选项并在解析到它时 WARN——宿主「插件」默认继承「系统」= 仅管理员，Fail-Closed 不广播 `notice.message`，MeowMsg 等转发插件收不到。宿主 v1.0.17 的 9 项归一化（插件/智能体/手动处理未显式配置时回退系统，「其它」归系统，全局/渠道 `off` 仍硬拦截）保持
- 每条消息最多 8 项；标题「电视剧更新 / 电影更新」，前缀 `📺︎` / `📽︎`；从本批非空图片随机选一张；逐条异常隔离并记录上游同款日志；宿主通知 `Success=false` 时记录告警且继续后续批次；宿主无内置通知渠道（`通知渠道未注册`/`没有匹配的可发送通知渠道`）且消息类型为默认 All 分类（资源下载/整理入库/订阅）时改记 INFO（说明已通过 `notice.message` 由 MeoW 等转发插件送达），不再误报未送达
- 9 项 V3 `MessageType` 选项按声明顺序完整保留；`onlyonce` 保存后 3 秒执行，执行前复位并持久化；动态 cron `0 {hour} * * *`，非法小时不注册任务并记录错误
- UI：Bridge v2/v1、主题令牌、resize、pagehide unload、`--mp-panel-available-height`；无外链、无 confirm/alert、无 localStorage/sessionStorage；已用本地模拟宿主验证 Bridge v2 渲染与保存载荷
- 验证：63 个顶层测试函数（含 185 个子用例共 248 项）PASS、0 FAIL/SKIP；`go vet` 通过；Linux amd64 二进制 ELF64 x86-64

宿主能力接入（v1.0.17）：`#534` TMDB `episode_group` 与电影 `release_date`、`#535` V3 `MessageType` 分类与默认「插件」送达、`#536` IMDB 身份转换、`#551` 季号感知转换与动态 `MediaSource` 均已接入并移除旧降级回退。新发现的宿主问题 `#558`（内置非 IMDB 来源 `SearchMedia` 无匹配返回 HTTP 500）已在插件侧按**收窄后的**错误文案过渡识别为无结果（电视剧 WARN 跳过、电影静默跳过）；宿主下一版本 PR #559 已合入 main（merge `24469dc85c`，含 `70e0e8d8b` 修正裸数字子串与 `GetDouban` 无匹配→404/503），#558 已关闭但正式版本待发布；插件保持与 v1.0.17 及下一版本兼容，暂不提升 `min_core_version`，过渡兜底待最低宿主提升后移除。1.1.1 同时修复宿主配置 API `onlyonce` 被收敛第二次 Init 取消的问题（宿主侧跟踪 `#563`）、下一版本 `GetTMDBMetadata`/季集 404 按无结果静默。1.1.2 进一步消费 `#563 InitRequest.Reason`（`config_convergence` 保留 pending、跳过取消/ConfigSave；空 reason 保留旧启发式），并将默认消息类型改为「订阅」+ 旧配置一次性迁移（解决订阅提醒默认 `Plugin` 被宿主 Fail-Closed 导致 MeowMsg 收不到的问题）；剩余差异（宿主主身份投影、通知返回 `Success=false` 仅告警、来源日期差异等）详见 `plugins/subscribe-reminder/README.md` 与 `_port-upstream/subscribereminder_host_gaps.md`。
- iframe 首屏高度修复（Bridge v2 握手门禁）：高度上报函数在 `readySent` 前直接返回，`sendReadyToHost` 在 v2/窗口两条握手路径成功后重置高度去重节流（`lastSentHeight`/`lastSentAt`）并用 `setTimeout(..., 0)` 立即补发真实高度；修复初始 `resize` 早于 `ready` 被宿主丢弃后首屏停在默认 420px、约 2–3 秒才展开的问题。新增 `ui_bridge_ready_test.go` 回归测试

## 构建

各插件均可独立构建，需要 Go 1.27 或更高版本（`go.mod` 均要求 `go 1.27`）：

```bash
cd library-scraper
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=mod -trimpath -ldflags "-s -w" -o libraryscraper .
tar -czf LibraryScraper-3.3.0-linux-amd64.tar.gz manifest.yaml libraryscraper
```

带 iframe 前端的插件（hybrid 模式）需要把 `ui/index.html` 一并打入安装包：

```bash
cd plugins/meowmsg
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=mod -trimpath -ldflags "-s -w" -o meowmsg .
tar -czf meowmsg-linux-amd64.tar.gz manifest.yaml meowmsg ui/index.html
```

校验：

```bash
go vet -mod=mod ./...
go test -mod=mod -count=1 ./...
```

### 媒体库服务器刷新（MediaServerRefresh）

- 版本：`1.0.1`
- 最低宿主：Neo `1.0.19+`（manifest 门槛 `1.0.19-0`，兼容 `v1.0.19-dev`/`beta` 预发布与正式版；不支持 `v1.0.18` 及更早）
- 来源：移植自 `jxxghp/MoviePilot-Plugins` 的 `MediaServerRefresh`（`plugins/mediaserverrefresh`，v1.2，上游作者 `jxxghp`）
- 作者：`DONG-Web-G`

功能：

- 监听宿主 `transfer.complete` 事件；插件已启用时刷新媒体库（宿主仅在整理成功路径发布该事件；`success` 校验仅作旧/异常载荷防御）
- Emby / Plex：按入库目标路径提交局部刷新（`RefreshMediaServer(mode=by_path)`，逐个已启用实例）；Jellyfin：触发根库刷新（`mode=library`，复刻上游 `refresh_root_library()`）
- 延迟时间（秒）：`delay > 0` 时异步定时触发（不阻塞宿主 2 秒事件投递），`delay = 0` 时立即提交；`Stop` 取消未触发的定时器
- 刷新目标路径与宿主整理链路口径一致：优先 `strm_path`，其次 `dest_path`，最后回退 `cloud_path`
- 媒体服务器枚举：`ListAnnualMediaServers`（`mediaserver:read`）；成功结果缓存 30 秒、并发事件合并为一次枚举、失败沿用旧缓存并 10 秒内限频重试、单次枚举 10 秒超时；宿主特征列表明确不含 `stats.annual.v1` 或读取失败且无缓存时回退为全部已启用媒体服 `by_path` 刷新；无已启用 Emby/Jellyfin/Plex 时跳过并记录 WARN
- 图标沿用上游 `refresh2.png`（`icon.png` + manifest `icon`）；权限：`config:read`、`config:write`、`mediaserver:read`、`mediaserver:write`、`ui:esm`；事件 `transfer.complete`；无页面、Cron、KV 与通知
- 差异与限制：宿主刷新网关只有 `by_path`/`item`/`library`/`scheduled_task`，不能按标题 + 年份查询 Emby 剧集条目 ID；Jellyfin 保持根库刷新；宿主整理链路本身也会对入库路径提交带防抖刷新，本插件按上游行为再提交一次；`delay` 上限 86400 秒（上游无上限，超出时保存拒绝）；Neo 无 `settings.MEDIASERVER` 全局类型开关，全部已启用 Emby/Jellyfin/Plex 都会刷新；媒体服概览不暴露 v1.0.17 的 `strm_only`；列表失败回退会连带刷新其它已启用媒体服并将 Jellyfin 降为 `by_path`（宿主缺少轻量清单接口）；缺少可刷新路径时跳过
- UI：`ui/index.html` 与上游 `get_form()` 布局一致（`VForm` 两行 `VRow`：`VCol(12, md=6)` 的「启用插件」`VSwitch`；`VCol(12)` 的「延迟时间（秒）」`VTextField`，placeholder `0`），仅保留 V3 外层「取消 / 保存」动作栏；Bridge v2/v1、主题令牌、ready→resize
- 验证：30 个顶层测试函数（含子用例共 46 项）PASS / 0 FAIL / 0 SKIP；`go vet`、`gofmt` 通过；内联脚本通过 Node `node --check`

### 站点每日数据统计（SiteDailyStatistic）

- 版本：`1.0.1`
- 最低宿主：Neo `1.0.19+`（manifest 门槛 `1.0.19-0`，兼容 `v1.0.19-dev`/`beta` 预发布与正式版；不支持 `v1.0.18` 及更早）
- 来源：移植自 `xiangt920/MoviePilot-Plugins` 的 `SiteDailyStatistic`（`plugins/sitedailystatistic`，v3.4，上游作者 `Xiang`）
- 作者：`DONG-Web-G`

功能：

- 配置页与上游 `get_form()` 一致：启用插件 / 发送通知 / 立即运行一次、执行周期、队列数量、统计类型（全量 / 增量）、仪表板组件（今日数据 / 汇总数据 / 所有数据）、统计站点多选、站点未读消息、移除失效站点（10 个字段、4 行布局与默认值）
- 数据页复刻上游 `get_page()`：4 张总览指标卡（VAvatar 使用上游 `plugin_icon/{upload,download,seed,database}.png` 图标）、2 个今日上传 / 下载饼图（内联 SVG + 图例 + 标题）、9 列站点明细表；无快照时显示「暂无数据」；分享率按 V3 页面 JS 数字语义显示（`2.0→2`、`0.85`、`0`）
- 仪表盘组件 `ui/dashboard.html` 复刻上游 `get_dashboard()`：按 `dashboard_type` 显示今日（饼图）/ 汇总（指标卡）/ 全部（指标卡 + 饼图），以自定义 iframe 仪表盘接入（`ui.dashboard_widget`，`mode: esm`、`iframe_entry: ui/dashboard.html`）
- 每日算法：读取宿主 `ListSiteUserData` 最新快照按日期落 KV（日期 key + 索引 + `last_update_time`），取最新两个日期做增量/累计；`__sub_dict` 负值归零、总览、饼图（GB 保留 1 位）、排序与上游文案；`format_compact_size` 精确复刻 MoviePilot V3（`0.0B` / `1023.0B` / `1.0K` / `1.5K`…、负值 `-1B`）
- 状态与基线：`remove_failed=false` 新一天首轮缺快照沿用上一已存日期数据（保留陈旧 `updated_at` 与通知日期后缀）；未读消息 prev 跨日/同值不重复提醒；`statistic_type=all + remove_failed=true` 不读取/不推进 `last_update_time`（修正上游未绑定崩溃）；Init 按现存站点清理/归一 `statistic_sites`（不消费 `onlyonce`、convergence 跳过）；空 `cron` 生成 00:01–01:00 随机时刻（含 `0 1 * * *`），非收敛 Init 重新生成并取消遗留 onlyonce 定时器
- 通知：`MType=站点`；汇总 + 各站上传/下载（`statistic_type=all` 累计 / `add` 与基线差值）；未读消息仅计数（上游回退文案）；分享率 < 1 预警（NaN 不告警）；尊重 `notify` / `sitemsg`
- 命令与 API：`/site_daily_statistic`（`manifest.commands` + `events: [plugin.action]` + `OnEvent`，先发「开始刷新站点数据 ...」→ 刷新 →「站点数据刷新完成！」）；`GET /refresh_by_domain_daily?domain=&apikey=`（宿主 admin/API_TOKEN 鉴权；按域名匹配站点、返回脱敏快照与未读/分享率提醒，不落盘、不推进基线）
- 定时：刷新任务使用 `cron`（默认 `5 1 * * *`；空则 00:01–01:00 随机每日一次）；`59 23 * * *` 保存基线；`onlyonce` 3 秒后立即运行；动态 Cron 通过 `RuntimeStatus`
- 权限：`config:read`、`config:write`、`kv:read`、`kv:write`、`site:read`、`site:userdata:read`、`notify:send`、`ui:esm`；事件 `plugin.action`（不新增权限）、`action_routes` 增加 `/refresh_by_domain_daily`（admin）
- 限制：不主动抓取站点，仅读取宿主快照（宿主默认每 6 小时刷新一次，可在站点页手动刷新）；无法获取未读消息正文、失败站点错误行与 CustomSites；`queue_cnt` 保留但不产生并发；API 路径比上游多 `/action/` 段（`/api/v1/plugin/SiteDailyStatistic/action/refresh_by_domain_daily`），鉴权由宿主完成、插件不自校验 `apikey`，重复调用未读提醒可能重复；`remove_failed=true` 按语义丢弃缺快照站点（上游字面内存保留）、Init 选择全部失效时按 SiteDeleted 语义清空并禁用；缺失配置键按 `get_form` 默认补齐；仪表盘 60s 自动刷新为宿主默认；并列排序/URL/`updated_at` 差异见插件 README；宿主补全建议见 Issue #590
- 验证：47 个顶层测试函数（含 2 个子用例共 49 项）PASS / 0 FAIL / 0 SKIP；`go vet`、`gofmt` 通过；`ui/index.html` 与 `ui/dashboard.html` 内联脚本通过 Node `node --check`

### PT 站点保号状态（PTDepilerMp）

- 版本：`1.0.1`
- 最低宿主：Neo `1.0.19+`（manifest 门槛 `1.0.19-0`，兼容 `v1.0.19-dev`/`beta` 预发布与正式版；不支持 `v1.0.18` 及更早）
- 来源：移植自 `zyt0339/MoviePilot-Plugins` 的 `PTDepilerMp`（`plugins.v2/ptdepilermp`，v1.38.18，上游作者 `zyt0339`）
- 作者：`DONG-Web-G`

功能：

- 完全离线：只读取宿主 `ListSites` + `ListSiteUserData` 快照，不访问 PT 站点，不使用 SiteFetch / NetFetch / Cookie / Passkey
- 规则引擎：嵌入上游 258 个 `site_rules/*.json`（约 602KB、2457 个等级项；支持 `MP_PLUGIN_DATA_DIR/site_rules` 覆盖），按站点名称忽略大小写精确匹配；复刻 `rules.py` 的当前等级识别、`isKept` 保号阈值、VIP/管理组/黄星特殊保号、等级条件评估（区间/容量/分享率/魔力/做种/时长/alternative/hnr）与未知值三态；`levelRequirementOverrides` 仅影响判定，展示沿用匹配到的原始规则；容量/数值格式化与 V3 `format_compact_size`（Python `round` 银行家舍入、`1e+16`/负数分支）一致，字符串容量/时长只按 `rules.py` 正则与 ISO 周期解析
- 配置表单与上游 `get_form()` 一致：立即重新计算一次、保号数据重算周期（Cron）、黄星/捐赠者特殊保号站点多选 + 两条 VAlert
- 数据页复刻上游 `get_page()`：8 列 1250px 网格、4 个状态筛选卡（全部 / 已保号 / 未保号 / 无法判断）、批量打开 iframe（沙箱无弹窗，降级为 URL 弹层/复制）、排序菜单、行内展开完整等级规则与保号缺口、站点链接与数据时间
- 仪表盘组件 `ui/dashboard.html` 复刻上游 `get_dashboard()`：4 个过滤卡 + 8 列表格 + 行内展开完整等级规则；取数走 `/dashboard`（不消费页面筛选/排序状态），站点链接在沙箱无 `allow-popups` 时降级为可复制 URL 弹层
- 运行：无 `enabled` 开关，插件始终启用；`onlyonce` 立即重算并回写关闭；空 Cron 不建任务；页面筛选/排序状态写入插件 KV 并在 `/state` 消费一次；`/page_filter`、`/page_sort` 缺省/空参数回退 `all`/`retention`；每次刷新及读取页面/仪表盘时按最新快照重算
- 权限：`config:read`、`config:write`、`kv:read`、`kv:write`、`site:read`、`site:userdata:read`、`ui:esm`
- 限制：按上游仅按站点名匹配，Neo 目录默认名称下 258 条规则中 107 条可直接命中（另 32 条可按目录 id 对应但默认不启用，119 条无法匹配）；NexusPHP 快照缺 `join_at` / `seeding_size`（宿主 Issue #590），对应门槛显示数据不足；无 `SiteRefreshed` 事件，改为页面/仪表盘读取时重算；无法读取刷新失败状态与站点完整 URL；注册周数/7 天陈旧/时区显示使用插件进程本地时区（宿主未暴露 `settings.TZ`）；社区沙箱不能 `window.open`，批量打开与站点链接降级为 URL 弹层；保留公开站点（上游 `list_active()` 语义）
- 验证：44 个顶层测试函数（44 项）PASS / 0 FAIL / 0 SKIP；`go vet`、`gofmt` 通过；`ui/index.html` 与 `ui/dashboard.html` 内联脚本通过 Node `node --check`

### 媒体库视觉封面（MediaCoverGenerator）

- 版本：`1.0.1`
- 最低宿主：Neo `1.0.19+`（manifest 门槛 `1.0.19-0`，兼容 `v1.0.19-dev`/`beta` 预发布与正式版；不支持 `v1.0.18` 及更早）
- 来源：移植自 CineCircuit 上游 `misthanl/cinecircuit-plugins` 的 `media_cover_generator` v1.0.10（上游作者 `misthanl`，GPL-3.0）
- 作者：`DONG-Web-G`

功能：

- 样式与文字：17 种构图（14 种静态 + 3 种动态；UI 提供 14 个样式选项，其中多图拼贴含八宫格/主次拼贴/左右分镜/三联画 4 种变体）；主标题 5 种中文字体预设（文道潮黑、粗雅宋、现代黑体、电影粗黑、典雅宋体）、副标题 10 种英文字体预设（EmblemaOne、Melete、Phosphate、JosefinSans、LilitaOne、Monoton、Plaster、Inter 简洁、Cinema 宽体、Editorial 衬线），系统字体缺失时回退随包 Noto Sans CJK；字号、`clean/shadow/silver` 文字质感、标题配置、数量角标、背景模式/模糊/底色/提亮/颗粒、自动取色、JPEG 质量与排序
- 动态封面：WebP / APNG / GIF（192/256 色），2–60 秒、1–30 fps、最多 500 帧、320×180–1920×1080；由宿主的 `ffmpeg` 编码
- 目标与素材：只列出已启用的 Emby/Jellyfin 服务器与媒体库；经宿主桥读取条目 `Primary`/`Backdrop` 图片字节（并发 4、按字节去重、单图 8 MiB 上限、可选 tag 缓存）；按所选服务器/媒体库生成并上传库主封面
- 跳过/保留/历史：源签名与成品 SHA-256 跳过未变化库；素材读取失败且已有素材时保留旧封面；历史记录原图 + 640×360 缩略图，支持查看/下载/重新应用/批量清理与每库保留数量
- 预览：配置页内置构图样例与“预览当前设置”（只用随包样例源图，不读取/写入媒体服务器；动态预览固定输出 WebP）
- 自动触发：`enabled` 动态 Cron（留空默认 `0 0 * * *`）；事件 `transfer.complete` → 整理完成、`media.scraped` → 刮削完成，延迟窗口内合并重复事件；手动“立即生成”/动作 `/generate` 使用已保存配置
- 事件定位（1.0.1）：宿主含 #592/PR #601 时，延迟窗口结束后按事件中的受影响媒体身份调用 `media/exists` 定位 Emby/Jellyfin 媒体库，与所选服务器/`library_targets` 求交后**只刷新受影响的库**；`sync.completed` 宿主不提供（不触发）；无媒体身份或单窗口超过 64 个媒体时退回全量刷新；旧宿主（如 v1.0.18）自动回退为按所选媒体库/所选服务器全部库刷新
- 容器适配：hybrid iframe 单页，用「配置」「数据统计」两个页签承载上游配置页与历史弹窗，底部提供保存/取消/立即生成

权限：`config:read`、`config:write`、`mediaserver:read`、`mediaserver:write`、`ui:esm`；事件 `transfer.complete`、`media.scraped`；`resources.max_memory_mb: 1024`；动作路由 `/generate`（admin，600s）；`http_proxy` 4 MiB / 并发 4。

限制：

- 事件定位降级：宿主 `sync.completed` 不提供（保留配置不触发）；`organizer.completed` 以逐条 `transfer.complete` 聚合替代；事件可解析媒体身份但宿主未返回任何库（媒体未入库/服务器离线/Plex）时跳过本次并记录日志；无身份或单窗口超过 64 个媒体时退回全量刷新；定位并发 2、单条 30s、整体 2 分钟；延迟队列仅存在内存中，插件/宿主重启后未执行任务丢失
- 宿主媒体库桥仅覆盖 Emby/Jellyfin（不支持飞牛影视；上游本身不支持 Plex）
- 渲染迁移到 Go 后布局/配色/几何按上游算法实现，但字体栅格化、模糊、旋转、取色、颗粒与 JPEG 编码与 Pillow 不同，成品像素/体积不逐字节一致；JosefinSans 可变字体使用默认字重
- 历史由单进程 JSON 索引 + 互斥锁实现（上游为 SQLite + FileLock）；旧版历史/状态迁移未实现
- 默认 `0 0 * * *` 定时（上游由宿主 `schedule_seconds=86400` 决定）；宿主定时任务/动作约 10 分钟上限，高分辨率、高帧率或多库动画可能超时
- 未在真实 Emby/Jellyfin 上做浏览器端到端验证；本机 ffmpeg 仅支持 GIF 编码器，WebP/APNG 真机集成用例跳过（合成与校验用例覆盖），建议先 `dry_run` 预览再对单库上传确认
- 字体与样例按用户确认随上游原样打包（上游 GPL-3.0，字体 OFL/来源说明随包）；文道潮黑、粗雅宋、Phosphate 的再分发权以上游声明为准

验证：125 个顶层测试函数（含子用例共 264 项）PASS / 0 FAIL / 4 SKIP（WebP/APNG ffmpeg 集成 2 项、Windows 符号链接 2 项）；`go vet`、`gofmt` 通过；UI 静态检查 567 项通过、Chromium 模拟宿主冒烟 23 项通过（配置/目标/动态样例/预览/保存→生成/历史/重新应用/批量清理，0 页面错误）；全量 14 款 1195 顶层 / 2113 项 PASS / 5 SKIP。

## 目录结构

```text
.
├── registry.json                       插件源索引
├── README.md
├── library-scraper/                    LibraryScraper 3.3.2
├── plugins/
│   ├── torrent-transfer/               TorrentTransfer 1.0.44
│   ├── meowmsg/                        MeowMsg 1.0.39
│   ├── iyuu-autoseed/                  IYUUAutoSeed 1.0.47
│   ├── subscribeassistantenhanced/     SubscribeAssistantEnhanced 0.9.34
│   ├── hdhaven-signin/                 HDHavenSignIn 1.2.16
│   ├── harddiskguard/                  HardDiskGuard 0.4.8
│   ├── fengchao-signin/                FengchaoSignin 1.1.5
│   ├── download-site-tag/              DownloadSiteTag 1.1.5
│   ├── subscribe-reminder/             SubscribeReminder 1.1.6
│   ├── media-server-refresh/           MediaServerRefresh 1.0.3
│   ├── site-daily-statistic/           SiteDailyStatistic 1.0.3
│   ├── pt-depiler-mp/                  PTDepilerMp 1.0.3
│   └── media-cover-generator/          MediaCoverGenerator 1.0.4
├── main.go / manifest.yaml             早期 MeowNotify 1.0.0 示例（非当前发布插件）
└── vendor/                             Plugin SDK 依赖
```

## 发布规范

- 每次发布需同步更新：`manifest.yaml` 版本、`registry.json` 版本 / `updated_at` / 包 `size` / `sha256`、安装包与仓库二进制
- 安装包内必须包含 `manifest.yaml`、Linux 二进制，以及 hybrid 插件的 `ui/index.html`
- 安装包文件名固定为 `*-linux-amd64.tar.gz`，与 `registry.json` 中 URL 一致
- 提交信息建议使用 `fix:` / `feat:` / `chore:` 前缀，并注明涉及插件与版本

## 版本更新记录

### 2026-12-31（第 11 轮补充：接入宿主 #627 / #614 修复，HDHavenSignIn 1.2.16 / MediaCoverGenerator 1.0.4）

- **宿主基线更新**：宿主 `main` 更新至 `bbb254f81ff1583cff6d61fc8886ba185dd8215f`。第二轮提交的 #627 已由开发者通过 PR #628 修复合入（commit `477f396`），#614 已由 PR #630 修复合入（commit `b1e2e95`）。
- **MediaCoverGenerator 1.0.3 → 1.0.4**：适配 #627 修复后的桥错误语义——上传 413 统一覆盖本地超 20 MiB 与上游 Emby/Jellyfin 413，非 413 上游失败外层 502 不触发重传；重试候选由「前几个纯降质量档」改为对完整「降质量→等比缩尺寸」梯度池均匀抽样（末档缩至 0.4 尺寸），有效应对 Nginx 等前置代理较小的 base64 请求体 413 上限；外层 502 上游 500 不重试。
- **HDHavenSignIn 1.2.15 → 1.2.16**：接入 #614 `IncludeResponseCookies=true` + `SetCookies`（能力位 `net.fetch.cookies.v1`），补齐上游 `client.py` 的 `_session_cookies` 会话 Cookie 自动吸收合并（对齐 `_cookie_header` 覆盖顺序、`parse_set_cookie` 首段解析与 `is_cookie_deletion` 的 `Max-Age=0`/`1970` 过期删除语义），配置 Cookie/站点切换自动重置会话且防旧在途响应串用；3xx 禁跟随改用 `resp.Location` 展示安全跳转目标（剥离 query/fragment/userinfo 防泄露 token/passkey），移除「宿主不返回 Location」过时文案。
- **SDK 与验证**：`pluginsdk` 非测试源码（含 `conformance`）同步至 `bbb254f` 并逐字节核验；两插件 `go vet`、`go test` 全过并重建 Linux amd64 二进制与安装包；全部插件 `min_core_version` 维持 `1.0.19-0`（不新增旧宿主兼容回退分支）。

### 2026-12-31（第 10 轮：第二轮深度前后端联动审查——适配宿主 `6549ec6` 批量修复与仅面向最新宿主）

- **仅支持最新宿主能力并收紧最低版本（不再兼容旧宿主）**：应用户要求，本轮插件只面向最新宿主 `main`（`6549ec6` 及之后）原生能力，移除第一轮及历史遗留的旧宿主兼容/回退分支（如旧宿主 CAS 回退非 CAS 整表写、`channel="web"` 失败回退外推、`ListAllSubscribes`/`EpisodeGroup` 501 回退重试、旧 `TransferTorrent`/`RefreshMediaServer`/`SetTorrentTags`/`CheckMediaExists`/`archive_if_complete` 缺陷绕行补偿等）。全部 14 款插件 `min_core_version` 统一提升至 **`1.0.19-0`**（`manifest.yaml` 与 `registry.json` 同步），明确拦截 `v1.0.18` 及更早版本，同时兼容 `v1.0.19-dev.*`/`beta.*` 预发布构建与 `v1.0.19+` 正式版。
- **宿主已修复能力直接启用**：直接使用宿主已合入的 #607 洗版归档完成钩子与事件、#608 `BestVersionTimeoutDays` 快照三态透传、#609 `TransferTorrent` 结构化部分成功（`Hash`/`Rechecked`）、#610 对齐后的存储删除白名单（含不存在幂等 404 处理与符号链接/允许根边界）、#611 `mode=library` 单库刷新 `library_id` 语义、#612 非 qB 标签保留大小写与逗号、#613 `CheckMediaExists` 外部身份精确匹配、#616 `channel="web"` 直写 Web 消息中心、#617 `ChatID` 透传与命令回执授权。
- **第二轮深层桥接与反向审查**：全面核对各插件 `HostClient` 调用与 `manifest.permissions` 权限点映射、manifest `events`/`hooks`/`action_routes` 声明与 `OnEvent`/`HandleHook`/路由实现的一致性、事件脱敏 `sanitize*` 后的真实 payload 字段与类型、配置脱敏掩码回写保护与 CAS 合并边界、前端 Bridge v2 envelope 与 `ServeProxyHTTP`/`HandleAction` 路径命中、长任务超时与并发互斥；修正了第一轮部分重试/降级/CAS/UI 代码自身引入的边界缺陷。上游核心逻辑保持不变。
- **宿主 Issue 跟踪**：本轮新发现并提交 1 个宿主缺陷 Issue #627（媒体库主封面上传链路丢失上游 HTTP 413 状态码，且上传侧 ErrImageTooLarge 被误映射为 8 MiB 读响应超限文案）；第一轮上报的 #607–#613、#616、#617 共 9 项已由开发者修复合入关闭（其后 #627、#614 亦已修复合入关闭，见第 11 轮补充；当前仅 #615 仍开放跟踪）。
- **验证与发布**：14/14 模块 `go vet -mod=mod`、`go test -mod=mod -count=1`、Linux amd64 交叉编译与 manifest `LoadManifestFile` 校验通过；同步 `pluginsdk` vendor 至宿主 `6549ec6`，重建 14 个 Linux 二进制与 `.tar.gz`（权限与成员结构遵循原发布包），更新 `registry.json`（含 `min_core_version: 1.0.19-0`）与根 README。
- **版本**：LibraryScraper 3.3.1 → **3.3.2**, TorrentTransfer 1.0.43 → **1.0.44**, MeowMsg 1.0.38 → **1.0.39**, IYUUAutoSeed 1.0.46 → **1.0.47**, SubscribeAssistantEnhanced 0.9.33 → **0.9.34**, HDHavenSignIn 1.2.14 → **1.2.15**, HardDiskGuard 0.4.7 → **0.4.8**, FengchaoSignin 1.1.4 → **1.1.5**, DownloadSiteTag 1.1.4 → **1.1.5**, SubscribeReminder 1.1.5 → **1.1.6**, MediaServerRefresh 1.0.2 → **1.0.3**, SiteDailyStatistic 1.0.2 → **1.0.3**, PTDepilerMp 1.0.2 → **1.0.3**, MediaCoverGenerator 1.0.2 → **1.0.3**。

### 2026-12-31（第 9 轮：14 款插件上游核心逻辑对齐 + 宿主下一版本（main `54b6feb`）前后端联动审查）

- **上游核心逻辑对齐**：以各插件 MP-V3 `plugins.v3`（LibraryScraper 3.1.3、DownloadSiteTag 3.4.0、SubscribeAssistantEnhanced 0.8.2、FengchaoSignin v3.1.10、SubscribeReminder v2.0.0）或上游最新维护分支 `plugins.v2`（TorrentTransfer 1.10.5、IYUUAutoSeed 2.47、MediaServerRefresh 1.3.3、PTDepilerMp 1.38.18）为基准；无 MP-V3 目录的特殊插件核对精确上游（HardDiskGuard 对齐 CineCircuit `seed-upload-after-seed` 1.7.3、HDHavenSignIn 协议对齐同源 `hdhavensignin` 1.4.4、MediaCoverGenerator 对齐 CineCircuit `media_cover_generator` v1.0.10、MeowMsg 对照 MeoW 协议与 1.0.1 参考校准 413 降级链）。修正了别名映射、标签过滤顺序、洗版/完结误判、站点限频与失败重试永久排除、字体字重/缓存、保号三态、日期与数值舍入等一批核心偏差，并经数万例 Python↔Go 差分对拍验证。
- **宿主前后端联动审查与修复（保持上游核心逻辑不变）**：逐一核对 SDK `HostClient` DTO 字段 tag、能力位装配清单、事件脱敏 `sanitize*` 载荷与同步 Hook 输入输出/超时预算、权限点映射；修正前端 Bridge v1/v2（nonce + MessagePort）握手、`callAction`/`fetch` 代理路径与 envelope 解包、`pickDirectory`（#509，`cancelled`/`storage` 判断与回退）、沙箱内 `window.confirm`/`localStorage` 限制、手动长任务 `action_routes` `timeout_seconds` 与并发互斥。全面接入 #502 配置 CAS/合并保存（避免宿主整表覆盖冲掉未知键或并发写）、IYUU 2.47 配置键与 `net.fetch` 能力位门控代发（含回退）、下载器 Hybrid 候选 hash（`infohash_v1`/`v2`）查重、媒体服轻量 `ListMediaServers` 优先清单、`site.userdata.refreshed` `scope="sites"` 聚合处理与失败占位行过滤、#591 图片超限 `IsResponseTooLarge` 自动带 `MaxWidth` 重试等。
- **提前接入宿主下一版本（v1.0.18 后 main）能力**：#603 洗版时限三态字段 `best_version_timeout_days`（`nil`/`0`/`>0`）与 `BestVersionTimeoutDaysSet` 桥接映射、规避宿主新保护的 `archive_reason` 与 `note.best_version_*` 禁写字段（改用受控回滚与插件自有状态），识别 `archive_reason == "best_version_timeout"` 自动归档且不误重建洗版；同步钩子快照超时兜底；#592 `media.scraped` 详情与 `media/exists` `Locations` 按媒体定位媒体库（旧宿主按能力位自动回退）。SDK vendor（含 `library-scraper` 独立内层 vendor）已同步至宿主 `54b6feb`。
- **向宿主开发者提交 Issue**：经逐条源码核实并向 `4Nest/moviepilot-neo-go` 提交 **#607–#617**（涵盖 `archive_if_complete` 旁路完成钩子与事件、Hook 快照漏拷 `BestVersionTimeoutDays`、`TransferTorrent` recheck 失败丢目标 hash、存储删除白名单不一致、`mode=library` 忽略 `library_id`、非 qB 标签逗号强拆、`CheckMediaExists` 非 TMDB/IMDB 身份退化、`NetFetch` 响应头/`UseProxy` 本地 DNS 预检、Web 命令回执通道缺失、`chat_id` 群聊回执改写）。
- **验证与发布**：14/14 模块 `go vet -mod=mod`、`go test -mod=mod -count=1`、`GOOS=linux GOARCH=amd64 go build -mod=mod` 全部通过，`LoadManifestFile` manifest 校验全部通过，UI 内联脚本 `node --check` 通过；重建全部 14 个 Linux amd64 二进制与 `*-linux-amd64.tar.gz`（成员与权限按原发布包保持，二进制包内 0755），同步更新 `manifest.yaml` 版本、`registry.json`（版本/权限/`size`/`sha256`/URL/`updated_at`）与根 README。权限新增：TorrentTransfer 增加 `storage:read`（用于 `pickDirectory` 目录选择器），IYUUAutoSeed 增加 `net:fetch`（用于经宿主代理安全代发 IYUU API，未授权时自动回退直连）；`min_core_version` 全部保持不变。
- **版本**：LibraryScraper 3.3.0 → **3.3.1**, TorrentTransfer 1.0.42 → **1.0.43**, MeowMsg 1.0.37 → **1.0.38**, IYUUAutoSeed 1.0.45 → **1.0.46**, SubscribeAssistantEnhanced 0.9.32 → **0.9.33**, HDHavenSignIn 1.2.13 → **1.2.14**, HardDiskGuard 0.4.6 → **0.4.7**, FengchaoSignin 1.1.3 → **1.1.4**, DownloadSiteTag 1.1.3 → **1.1.4**, SubscribeReminder 1.1.4 → **1.1.5**, MediaServerRefresh 1.0.1 → **1.0.2**, SiteDailyStatistic 1.0.1 → **1.0.2**, PTDepilerMp 1.0.1 → **1.0.2**, MediaCoverGenerator 1.0.1 → **1.0.2**。

### 2026-12-30（第 7 轮：新增媒体库视觉封面 MediaCoverGenerator 1.0.0，基于宿主 v1.0.18 媒体库桥）

宿主 `v1.0.18` 正式版已发布（tag/main `85a680f3`；#590/PR #597、#591/PR #595 已合入并关闭，**#592 仍 open**：无同步/整理/刮削完成事件与按媒体定位库）。本轮新增第 14 款插件，移植 CineCircuit `media_cover_generator` v1.0.10；完整证据、文件清单与未修项见 `_port-upstream/issues/RESOLUTIONS-round7.md`：

- **媒体库视觉封面（MediaCoverGenerator 1.0.0）**：完整移植上游 14 个样式选项（17 种构图：14 种静态 + 3 种动态）、字体与文字质感、标题/角标/背景/排序、JPEG 质量、动态封面（WebP/APNG/GIF 及 192/256 色、时长/帧率/帧数/分辨率）、构图样例与当前设置预览、历史原图与缩略图/重新应用/批量清理、每库保留数量、源签名与成品 SHA-256 跳过、素材缓存与清理、动态 Cron 与事件延迟合并、`dry_run` 预演、声明式 UISchema 回退；媒体库/条目/图片读取与主封面上传全部经宿主 v1.0.18 桥接，媒体服务器凭据不进入插件。UI 为 hybrid iframe（配置/数据统计双页签），静态检查 567 项通过、Chromium 模拟宿主冒烟 23 项通过（含保存→生成→历史→重新应用→批量清理，0 页面错误）；本机 GIF 真机集成生成通过，渲染 14 种静态构图与动态帧抽检通过。
- **限制与降级**：#592 未实现，事件触发在延迟窗口结束后按所选媒体库/所选服务器全部库刷新（`sync.completed` 不触发），延迟队列仅内存；“按媒体定位库”缺失会多刷新其他库。宿主媒体库桥仅 Emby/Jellyfin。渲染为 Go 重实现，视觉等价但非逐字节一致；历史为 JSON 索引而非 SQLite；WebP/APNG 真机集成用例因本机 ffmpeg 仅带 GIF 编码器而跳过（编码器探测与输出校验用例覆盖）；未在真实 Emby/Jellyfin 上做浏览器端到端验证。字体与样例按用户确认随上游原样打包（GPL-3.0 + OFL/来源说明），文道潮黑、粗雅宋、Phosphate 再分发权以上游声明为准。
- **验证与发布**：插件 `go test` 112 顶层 / 221 项 PASS（含子用例）/ 4 SKIP / 0 FAIL，`go vet`、`gofmt` 通过；全量 14 款插件 `go test` 顶层 1182 / 2070 项 PASS（含子用例）/ 0 FAIL / 5 SKIP（MGC 4 + MeowMsg 既有 Windows 1），`go vet` 全部通过、`gofmt` clean。重建 Linux amd64 二进制（33,497,248 字节）与安装包（44,713,493 字节，sha256 `73958593fdd5b4a95728a3ead58a898964c08ebb070a40c3aff35c6ba58d25af`，含 UI 全部样例/缩略图、README、LICENSE、字体 OFL 与样例来源说明）；更新 `registry.json`（第 14 条 `MediaCoverGenerator`，`min_core_version: 1.0.18`，`requires.binaries: [ffmpeg]`）与 `updated_at`；共享 SDK vendor 同步到宿主 v1.0.18。
- **版本**：新增 `MediaCoverGenerator 1.0.0`；其余 13 款版本不变（LibraryScraper 3.3.0、TorrentTransfer 1.0.42、MeowMsg 1.0.37、IYUUAutoSeed 1.0.45、SubscribeAssistantEnhanced 0.9.32、HDHavenSignIn 1.2.13、HardDiskGuard 0.4.6、FengchaoSignin 1.1.3、DownloadSiteTag 1.1.3、SubscribeReminder 1.1.4、MediaServerRefresh 1.0.1、SiteDailyStatistic 1.0.1、PTDepilerMp 1.0.1）。

### 2026-12-30（第 8 轮：宿主 #592/PR #601 落地，MediaCoverGenerator 1.0.1 接入按媒体定位库）

宿主 `#592` 已关闭：PR #601（实现 `5338a97a`，合并 `21d2cde0`）合入 `main`，`main` 现 `bea2535f`；正式版仍为 `v1.0.18`。维护者方案为**不新增** `sync.completed`、批级 `organizer.completed`、`metadata.scrape.completed` 或 `mediaserver.refresh`；整理完成沿用逐条 `transfer.complete`（插件侧防抖聚合）；向后兼容扩展 `media.scraped` 与 `POST /host/v1/media/exists`。本轮将媒体库视觉封面升至 1.0.1；完整证据、能力位、定位/降级规则与发布校验见 `_port-upstream/issues/RESOLUTIONS-round8.md`：

- **媒体库视觉封面 1.0.1**：新增能力探测（`event.media_scraped.details.v1`、`mediaserver.exists.libraries.v1`）；`media.scraped` 解析 `items`/`media_source`/`media_id`/`generated_files`（新宿主无生成文件则跳过）；`transfer.complete` 逐条事件在延迟窗口内按媒体身份聚合去重（缺失身份时支持上游式路径解析）；窗口结束后逐条调用 `media/exists` 取 `locations`，与所选服务器/`library_targets` 求交，仅刷新受影响媒体库；`sync.completed` 仍不触发；无身份或单窗口超过 64 个媒体退回全量刷新；旧宿主 v1.0.18 自动回退旧行为。UI 增加触发事件提示；新测试覆盖聚合→定位→定向生成、未命中/失败跳过、部分失败、能力位与旧宿主回退。
- **共享 SDK vendor**：同步 `main` 的 `pkg/pluginsdk`（`events.go`、`hostclient.go`、`protocol.go` 3 文件：`MediaScrapedItem`/`generated_files`/`items`、`MediaExistsLocation`/`Exists`/`Locations` 与两个能力位；另含 #509 的 `ui.directory_picker.v1` 常量）。
- **验证与发布**：MGC `go test` 125 顶层 / 264 项 PASS（含子用例）/ 4 SKIP / 0 FAIL；全量 14 款 1195 顶层 / 2113 项 PASS / 0 FAIL / 5 SKIP；`go vet`、`gofmt` 全部通过；UI 静态 567 项、Chromium 冒烟 23 项通过；重建二进制（33,546,400 字节）与安装包（44,731,149 字节，sha256 `42112d941a66cb26e2693b7ef133b7403af096eead7e176a0b4e5887d0202896`，49 成员）；更新 `registry.json`（MGC 1.0.1）与根 README；发布提交与逐文件校验见 RESOLUTIONS-round8.md。
- **版本**：`MediaCoverGenerator 1.0.0 → 1.0.1`；其余 13 款版本不变（LibraryScraper 3.3.0、TorrentTransfer 1.0.42、MeowMsg 1.0.37、IYUUAutoSeed 1.0.45、SubscribeAssistantEnhanced 0.9.32、HDHavenSignIn 1.2.13、HardDiskGuard 0.4.6、FengchaoSignin 1.1.3、DownloadSiteTag 1.1.3、SubscribeReminder 1.1.4、MediaServerRefresh 1.0.1、SiteDailyStatistic 1.0.1、PTDepilerMp 1.0.1）；`min_core_version` 保持 `1.0.18`（新能力按宿主能力位启用，旧宿主回退）。

### 2026-12-30（第 6 轮：三款移植插件二次上游对比查漏，MediaServerRefresh / SiteDailyStatistic / PTDepilerMp 1.0.1）

对三款插件再次与上游源码（jxxghp v1.2、xiangt920 v3.4、zyt0339 v1.38.18）及 MoviePilot V3 框架语义逐项复核；本轮确认并修复以下遗漏/偏差（完整证据、未修项与逐文件校验见 `_port-upstream/issues/RESOLUTIONS-round6.md`）：

- **MediaServerRefresh 1.0.1**：补上游图标 `refresh2.png`（`icon.png` + manifest `icon`）；宿主 `ListAnnualMediaServers` 每次枚举会请求各媒体服 `/Users`、`/accounts`，新增 30 秒成功缓存、并发合并、失败沿用旧缓存 + 10 秒限频重试、单次 10 秒超时；按 `InitRequest.HostFeatures` 对 `stats.annual.v1` 保守门控（特征列表明确缺失才跳过枚举回退全服务器 `by_path`）；README 校正 success、`settings.MEDIASERVER`、StrmOnly 与回退口径。验证：30 顶层 / 46 项 PASS。
- **SiteDailyStatistic 1.0.1**：修复字节容量格式化（V3 `StringUtils.str_filesize` <1K 为 `0.0B`/`1023.0B`、负值 `-1B`，此前误为 `0B`/`1023B`）与页面分享率（JS 数字显示 `2.0→2`）；空 cron 随机定时补齐 `00:01–01:00`；`all+remove_failed` 不读取/不推进 `last_update_time`；Init 按现存站点清理/归一 `statistic_sites`（不消费 `onlyonce`、convergence 跳过）并取消遗留 onlyonce；`remove_failed=false` 新一天首轮缺快照沿用上一已存数据、未读 prev 跨日不重复提醒；补齐 `/site_daily_statistic` 远程命令与 `GET /refresh_by_domain_daily`（宿主 admin/API_TOKEN 鉴权）；指标卡改用上游 `plugin_icon` 四张 PNG；UI 占位/回退改 `0.0B`。验证：47 顶层 / 49 项 PASS。
- **PTDepilerMp 1.0.1**：`/page_filter`、`/page_sort` 缺省/空参数按上游默认（`all`/`retention`）；容量/数值格式化改为 Python `round` 银行家舍入与 `str(float)` 入口行为（`1152B→1.12K` 等）；字符串容量/时长只按 `rules.py` 正则/ISO 周期解析；展示改用匹配到的原始规则（`levelRequirementOverrides` 仅影响判定）；补齐 `gapText` `trueDownloaded/trueUploaded` 顺序、规则文件名 `strip`、`joinBefore` 时区对齐、Python falsy 语义与同名/同 id 快照取最新；仪表盘新增不消费页面状态的 `/dashboard` 取数并在沙箱内对站点链接降级；README 修正 Public 站点/UISchema/内部动作说明。验证：44 顶层 / 44 项 PASS。
- **范围与宿主**：本轮未新增宿主 Issue；#590（站点用户数据字段/刷新事件/触发刷新）与 #592（媒体库事件/按媒体定位库）保持 open；#591 已由宿主 PR #595 合入 main 并关闭（P0 接口在 main，正式版待发布）；MSR 轻量媒体服实例清单（不触发 `/Users`、`/accounts`）与 PT 宿主时区（`settings.TZ`）作为后续候选记录。媒体库视觉封面继续按用户确认暂缓，待正式版接口就绪后可启动完整移植。
- **验证与发布**：全量 13 款插件 `go test` 合计 **1849 项 PASS（含子用例）/ 1 SKIP（MeowMsg 既有 Windows 平台用例）/ 0 FAIL**（顶层 1070）；`go vet`、`gofmt` 全部通过；三款 UI 内联脚本通过 Node `--check`；重建 3 款 Linux amd64 二进制与安装包（MSR 含 `icon.png`；Site 含 `ui/dashboard.html` + `ui/plugin_icon/*.png`；PT 含 `ui/dashboard.html`）；更新 `registry.json` `updated_at` 与三款 size/sha256；发布保留远端并行提交 MeowMsg 1.0.37、SubscribeReminder 1.1.4，并修复并行提交对根 README/registry 中 SubscribeReminder 1.1.4 与第 6 轮记录的覆盖。
- **版本**：MediaServerRefresh 1.0.0 → **1.0.1**、SiteDailyStatistic 1.0.0 → **1.0.1**、PTDepilerMp 1.0.0 → **1.0.1**；`min_core_version` 与权限不变（Site 新增 `events: [plugin.action]`、`commands` 与 `/refresh_by_domain_daily` 路由，不新增权限）。其余 10 款版本不变（LibraryScraper 3.3.0、TorrentTransfer 1.0.42、MeowMsg 1.0.37、IYUUAutoSeed 1.0.45、SubscribeAssistantEnhanced 0.9.32、HDHavenSignIn 1.2.13、HardDiskGuard 0.4.6、FengchaoSignin 1.1.3、DownloadSiteTag 1.1.3、SubscribeReminder 1.1.4）。

### 2026-12-30（SubscribeReminder 1.1.4：宿主无内置通知渠道时不再误报「未送达」）

- **问题**：Neo `systemconfig.Notifications` 为空（未配置任何内置通知渠道）时，宿主通知桥对插件返回 `Success=false / 通知渠道未注册`，但宿主对默认范围 All 的分类（资源下载/整理入库/订阅）仍广播 `notice.message`，MeowMsg 等转发插件实际可送达（线上 15:52:16 订阅提醒报「未送达」的同一秒，MeoW 历史已成功推送「电视剧更新」）。插件原先把所有 `Success=false` 都记为未送达 WARN，导致每次运行误报。
- **修复**：`reminder.go` 识别 `通知渠道未注册` / `没有匹配的可发送通知渠道` 且消息类型为 `订阅/资源下载/整理入库`（宿主默认 scope=All）时，改为 INFO 说明已通过 `notice.message` 事件广播并可经 MeoW 等转发插件送达，并提示可在 Neo「设置 → 通知渠道」添加内置渠道；`插件/站点/媒体服务器/手动处理/智能体/其它` 等默认 admin 分类及其他失败仍记 WARN 未送达并继续后续批次。
- **验证与发布**：`go vet`、`go test -count=1 ./...` 通过（新增 3 个测试函数）；重建 Linux amd64 二进制与 `subscribe-reminder-linux-amd64.tar.gz`，`manifest.yaml`、插件/根 README 与 `registry.json` 同步 1.1.4；无权限与 `min_core_version` 变更。

### 2026-12-30（MeowMsg 1.0.37：整理合并窗口 5 分钟 / 命中下载 60 秒，抑制宿主重复入库通知）

- **背景**：1.0.36 的合并窗口仅 3 秒静默；实测同一订阅 5 集分两批整理（16:22 的 E01 与 16:27 的 E02–E05），E01 单独推送；宿主整理后还会补发一条重复的「🎬 入库完成：<标题> (2026)」批次通知。
- **修改**：新增 `organize_window`（默认 300 秒，1–600）：整理入库成功与媒体刮削进入独立缓冲，从首条事件到达起固定等待，同剧跨批陆续入库的集数合并为一张卡片（两类事件仍独立成组，不跨类型合并）；入库失败不等待。`aggregate_window` 默认改为 60 秒（1–600，旧默认 3 秒自动迁移），订阅命中/添加下载从首条到达起固定等待 60 秒后合并推送。整理事件到达即登记「标题+年份」键（15 分钟窗口），宿主补发的「🎬 入库完成」`notice.message` 匹配时抑制并记 INFO 日志；等待期间宿主通知不再提前冲刷整理缓冲。
- **版本**：MeowMsg 1.0.36 → **1.0.37**；`registry.json` 同步 size/sha256；`dedup_test.go` 更新配置默认/裁剪/迁移用例并新增 3 个异步 worker 测试，`go vet` + `go test ./...` 全过。

### 2026-12-30（MeowMsg 1.0.36：订阅命中与添加下载纳入同批合并）

- **问题**：1.0.35 的合并只覆盖 `transfer.complete` / `media.scraped`。新订阅首搜一次性推送 5 集时，宿主每集成对下发 `subscribe.matched` + `download.added`，插件逐条推送，10 条通知连发（16:12:47–16:12:54 实测）。
- **修复**：`aggregatableEvent` 纳入 `subscribe.matched` / `download.added`；两者共用同一分组键（媒体身份 TMDB > 来源:ID > 标题+年份 + 季号，季号从 `season`/`season_episode` 解析）；同批事件合并为一张卡片——两类都有为「订阅命中并推送下载」（订阅/季集 `S01E01-E05`/站点/下载器/大小/保存路径/种子列表/订阅 ID），仅命中为「订阅命中」，仅下载为「已添加下载任务」；`download.added` 的 `tmdbid` 与 `title_year` 也纳入媒体身份识别；顺带修正 `subscribe.added` 卡片标题显示为「新增订阅」（原误标为「订阅命中」）。
- **版本**：MeowMsg 1.0.35 → **1.0.36**；不新增权限、配置键与默认值不变；`registry.json` 同步 size/sha256；新增 5 个合并回归测试（含真实宿主 DTO 字段与异步 worker），全量 `go test ./...` 通过。

### 2026-12-30（MeowMsg 1.0.35：业务事件去重与同批合并，修复一次入库刷屏）

- **问题**：宿主按单文件广播 `transfer.complete` / `media.scraped`，批次再发一条 `notice.message`；MeoW 逐条直推且无去重，4 集入库 → 4+4+1=9 条通知，重复整理时进一步放大（宿主 main 侧未修复该粒度）。
- **修复（插件侧）**：新增 `dedup_enabled`/`dedup_window`（默认 60 秒）与 `aggregate_enabled`/`aggregate_window`（默认 3 秒）；窗口内相同业务事件只推首次（失败撤销登记可重投），短窗口内同媒体的多条整理/刮削事件按「媒体身份+类型+季+成败」合并为一张卡片（`S01E01-E04`、`入库成功（N 个文件）`、路径去重截断标注）；单条组保持旧卡片格式；`notice.message` 到达前先冲刷批次保持顺序。
- **版本**：仅 MeowMsg 1.0.34 → **1.0.35**；不新增权限，`min_core_version` 保持 `1.0.16`；`registry.json` 已同步 size/sha256；新增 `dedup_test.go` 回归测试，全量 `go test ./...` 通过。

### 2026-12-30（第 5 轮：新增 MediaServerRefresh / SiteDailyStatistic / PTDepilerMp 三款移植插件；媒体库封面待宿主接口）

本轮新增 3 款移植插件，均从 Neo 版本 `1.0.0` 起发布，保持 `min_core_version: "1.0.17"`（所需宿主能力均在 v1.0.17 正式版中）；同时评估 CineCircuit `media_cover_generator`（媒体库视觉封面 1.0.10），因宿主缺少媒体库素材读取与库主封面上传桥，按用户确认先提交宿主 Issue，待接口就绪后再完整移植。

- **媒体库服务器刷新（MediaServerRefresh 1.0.0）**：监听 `transfer.complete`，按上游 v1.2 行为刷新 Emby/Jellyfin/Plex：Emby/Plex 使用宿主 `RefreshMediaServer(mode=by_path)` 按目标路径局部刷新，Jellyfin 使用 `mode=library` 根库刷新；`delay` 改为异步定时（不阻塞 2s 事件投递）；使用 `ListAnnualMediaServers` 枚举并分类型，失败回退全局路径刷新；配置表单与上游一致（enabled + delay）；测试 21 顶层 / 33 项 PASS。
- **站点每日数据统计（SiteDailyStatistic 1.0.0）**：配置/详情/仪表盘复刻上游 v3.4；数据源改为宿主 `ListSites` + `ListSiteUserData` + 插件 KV 按日快照；复刻总览卡、今日饼图、9 列明细表、通知、分享率预警、未读计数提醒、`onlyonce`、动态 Cron 与 23:59 基线保存；`format_compact_size` 精确复刻；修正上游 `statistic_type=all + remove_failed=true` 崩溃；测试 30 顶层 / 30 项 PASS。
- **PT 站点保号状态（PTDepilerMp 1.0.0）**：离线规则引擎（嵌入 258 个站点规则、2457 个等级项），`ListSites` + `ListSiteUserData` 装配；配置表单/详情页/仪表盘复刻上游 v1.38.18；4 状态筛选卡、排序、批量打开降级、行内完整等级规则、保号缺口；`onlyonce`/动态 Cron；测试 29 顶层 / 29 项 PASS。
- **媒体库视觉封面（暂缓）**：研究报告见 `_port-upstream/research-media-cover.md`：上游无 `get_form`/`get_page`，使用 `config_schema` + `@cinecircuit/plugin-sdk` 自定义前端；核心流程强依赖媒体服务器库目录、库条目 + 图片 tag、条目图片字节与 `set_primary_image`。Neo 当前仅有 Emby 库列表（仅 id/raw_id/name）、整理历史聚合的 `library.lite` 与只读签名图片 URL；没有库条目列表、图片字节桥与库主封面上传接口，且 Plex 上游本就不支持。另：Go 纯渲染与 Pillow 不可能逐字节一致，部分上游字体再分发许可未确认。已提交宿主 Issue [#591](https://github.com/4Nest/moviepilot-neo-go/issues/591)（P0 媒体库素材读取 + 库主封面上传）与 [#592](https://github.com/4Nest/moviepilot-neo-go/issues/592)（P1 事件与按媒体定位库）；待接口就绪后按报告路线完整移植。
- **宿主 Issue**：本轮新提交 [#590](https://github.com/4Nest/moviepilot-neo-go/issues/590)（站点用户统计桥：NexusPHP `join_at`/`seeding_size`、刷新失败状态、`site.userdata.refreshed` 事件、插件触发刷新）、[#591](https://github.com/4Nest/moviepilot-neo-go/issues/591)、[#592](https://github.com/4Nest/moviepilot-neo-go/issues/592)；归档见 `_port-upstream/issues/28-30-*.md`。
- **验证与发布**：全量 13 款插件 `go test` 合计 **1774 项 PASS（含子用例）/ 1 SKIP（MeowMsg 既有 Windows 平台用例）/ 0 FAIL**（顶层 1007）；`go vet`、`gofmt` 通过；新增 3 款 Linux amd64 二进制与安装包，更新 `registry.json`（`updated_at`、包 size/sha256）、根 README 与插件 README；发布与逐文件校验见 `_port-upstream/issues/RESOLUTIONS-round5.md`。
- **版本**：新增 MediaServerRefresh 1.0.0、SiteDailyStatistic 1.0.0、PTDepilerMp 1.0.0；其余 10 款版本保持不变（LibraryScraper 3.3.0、TorrentTransfer 1.0.42、MeowMsg 1.0.34、IYUUAutoSeed 1.0.45、SubscribeAssistantEnhanced 0.9.32、HDHavenSignIn 1.2.13、HardDiskGuard 0.4.6、FengchaoSignin 1.1.3、DownloadSiteTag 1.1.3、SubscribeReminder 1.1.3）。

### 2026-12-30（补充：iframe 首屏半页/约 3 秒展开修复，9 款 UI 插件 patch 升级）

> 本轮为第 4 轮（`1c9f35c8`）之后的补丁：修复全部 9 款带 iframe UI 插件在**首屏只显示宿主默认高度（约半页、内部滚动条）、约 2–3 秒后才展开**的问题。

- **根因**：宿主（正式版 v1.0.17 与 main `94a9913a` 均如此）的 Bridge v2 在收到插件 `ready` 握手前会丢弃所有 `resize` 与桥接请求（`hostBridge.ts` 的 `handshakeCompleted` 门禁）；宿主 iframe 初始高度为 420px（`EsmPluginMount` `useState(compact ? 220 : 420)`）。插件 iframe 启动时先调用 `notifyResize()`、后调用 `sendReadyToHost()`，首个 `resize` 被丢弃后又被 2 秒同高度去重节流挡住，只能等 1 秒定时器在 2–3 秒后补发，表现为先显示半页、约 3 秒后才展开。属于插件侧违反握手顺序，不是宿主缺陷（未新提宿主 Issue）。
- **修复**：9 款 UI 的高度上报函数统一加 `if (!readySent) return;`；`sendReadyToHost()` 在 v2（MessagePort）与窗口两条握手路径成功后重置 `lastSentHeight`/`lastSentAt`，并用 `setTimeout(..., 0)` 立即补发真实高度；HardDiskGuard 补 `readySent` 变量与幂等 `sendReadyToHost`。每款新增 `ui_bridge_ready_test.go` 固化上述不变量，9 个内联脚本均通过 `node --check`。
- **版本**：TorrentTransfer 1.0.42、MeowMsg 1.0.34、IYUUAutoSeed 1.0.45、SubscribeAssistantEnhanced 0.9.32、HDHavenSignIn 1.2.13、HardDiskGuard 0.4.6、FengchaoSignin 1.1.3、DownloadSiteTag 1.1.3、SubscribeReminder 1.1.3；LibraryScraper 无 iframe UI，保持 3.3.0。
- **验证与发布**：全量 10 款插件 `go test` 合计 **1682 项 PASS（含子用例）/ 1 SKIP（MeowMsg 既有 Windows 平台用例）/ 0 FAIL**（顶层 927 项）；`go vet`、`gofmt` 通过；重建 9 款 Linux amd64 二进制与安装包并更新 `registry.json`（`updated_at`、size、sha256）；`min_core_version` 与权限均不变。产物与发布校验见 `_port-upstream/issues/RESOLUTIONS-v1018.md` 补充节。

### 2026-12-30（宿主 main 94a9913 / v1.0.18 预适配：全部 10 款插件更新）

宿主正式版仍为 `v1.0.17`，但 `main` 已合入并关闭本轮跟踪的 #562/#563/#567/#568/#569/#570（对应 PR #577/#575/#579/#578/#574/#576，另含 #564/#565/#566/#571/#580）。本轮依据 main `94a9913a` 的新契约对全部 10 款插件做运行时优雅降级适配并升版；所有插件保持原 `min_core_version`（旧宿主 v1.0.17 继续运行，新字段缺失/能力未宣告时回退原逻辑）。

- **LibraryScraper 3.3.0**：接入 `media.scrape.local.v1` 受控本地刮削桥（复用 `storage:write`，不再需要保存全局 API Token），保留旧宿主 REST + Token 回退；请求级 `mode`（默认 `missing_only` / `force_all`）生效；通过 `transfer:read` 读取整理历史 `media_source`/`media_id`/`episode_group`，按 `(date,id)` 倒序与 `S01-S03` 季范围沿用季级剧集组；电视剧新增季目录与单集文件目标以写单集 NFO/缩略图（非 `force_all` 时跳过已完整单集）；修正季目录继承 `tvshow.nfo` 身份；Init `config_convergence` 幂等。宿主后续缺口另提 #581/#582。
- **SubscribeAssistantEnhanced 0.9.31**：host-only 路径消费 #570 `Status`/`NextEpisodeToAir`/`LastEpisodeToAir`/`episode_type`（E/I 完结信号无需插件 TMDB Key）；#562 `title_is_fallback` 历史匹配候选分级；#568 整理历史/事件按 `media_source`/`media_id`/`episode_group`+季范围匹配；#563 `config_convergence` 幂等跳过一次性消费/ConfigSave/StopAll；#569 `reset_task`/`backfill_best_version_now` 改为始终后台执行，`ConfigGet` 移出 `p.mu` 并加 10s 预算。
- **MeowMsg 1.0.33**：`title_is_fallback=true` 时资源名只展示一次为「种子」、干净标题取 `title_year`；`transfer.complete` 展示/解析媒体标识与剧集组；剧集卡片新增「连载状态/下集/最新集」；Init 不写配置、无长动作锁（审计结论）；通知分类与 Fail-Closed 行为不变。
- **HDHavenSignIn 1.2.12**：修复 #569——Init 不再获取 `runMu`（仅 `configMu` + 短 `p.mu`），移除临时 `onceConvergeGrace`/`onceGate`；状态 KV 每进程仅首启加载一次（`stateLoaded`），热更新以内存为准；#563 `config_convergence` 跳过 onlyonce 消费/ConfigSave/重排。
- **IYUUAutoSeed 1.0.44 / TorrentTransfer 1.0.41**：#563 Init reason（convergence 跳过一次性消费/ConfigSave/启动）；#569 核对 Init 不取长动作锁；IYUU 增加启动态 KV 仅首载守卫，避免热更新用旧 KV 覆盖在途辅种状态；TT 保留在途状态合并保护。
- **HardDiskGuard 0.4.5**：#563 核对 Init 不消费 `run_once`（仅保存路径消费，无需 reason 分支）；#569 增加状态 KV 仅首载守卫，热更新不再覆盖在途清理/扫描状态；#568/#562 保持路径+hash 精确匹配，不引入媒体身份/标题。
- **FengchaoSignin 1.1.2 / DownloadSiteTag 1.1.2 / SubscribeReminder 1.1.2**：#563 Init reason（convergence 跳过一次性消费/IO/写回，保留旧宿主空 reason 启发式）；DS 消费 #562 `title_is_fallback`；**SubscribeReminder 默认消息类型改为「订阅」（Subscribe）**并对旧配置 `Plugin`/`插件` 做一次性迁移（`msgtype_migrated_v2`），保留 `Plugin` 选项并 WARN，解决默认 `Plugin` 被宿主 Fail-Closed 导致 MeowMsg 收不到订阅提醒的问题；Fengchao 改为按变更写 KV。
- **宿主 Issue**：本轮关闭 #562/#563/#567/#568/#569/#570；新提交 [#581](https://github.com/4Nest/moviepilot-neo-go/issues/581) 整理历史媒体身份过滤、[#582](https://github.com/4Nest/moviepilot-neo-go/issues/582) 本地刮削目录递归/重复资产、[#583](https://github.com/4Nest/moviepilot-neo-go/issues/583) 测试通知不触发 `notice.message`、[#584](https://github.com/4Nest/moviepilot-neo-go/issues/584) TMDB `Seasons.air_date`。
- **验证与发布**：全量 10 款插件 `go test` 合计 **1673 项 PASS（含子用例）/ 1 SKIP（MeowMsg 既有 Windows 平台用例）/ 0 FAIL**；`go vet`、`gofmt` 通过；重建全部 10 款 Linux amd64 二进制与安装包，更新 `registry.json`（`updated_at` 与各包 size/sha256）、根 README 与插件 README；`min_core_version` 全部保持原值；新增权限仅 LibraryScraper `storage:write`/`transfer:read`。产物与发布校验见 `_port-upstream/issues/RESOLUTIONS-v1018.md`。
- **版本**：LibraryScraper 3.3.0、TorrentTransfer 1.0.41、MeowMsg 1.0.33、IYUUAutoSeed 1.0.44、SubscribeAssistantEnhanced 0.9.31、HDHavenSignIn 1.2.12、HardDiskGuard 0.4.5、FengchaoSignin 1.1.2、DownloadSiteTag 1.1.2、SubscribeReminder 1.1.2。

### 2026-12-30（宿主 v1.0.17 / 最新 main 能力补齐：七款插件升级）

在 1.1.1 之后，基于宿主 **v1.0.17 正式版**与 **main `5184758e83`**（含 #558/#559、#560/PR #564、#561/PR #565；#562/#563 仍 open，正式下一版本待发布）审计其余七款插件并补齐确认缺口；本轮仅这七款插件升版，其余三款保持 1.1.1（DownloadSiteTag 1.1.1 仅更新 README 中 #560/#561 下一版本说明，无代码/版本变更）：

- **SubscribeAssistantEnhanced 0.9.30**：manifest 新增 10 条 `action_routes`（修复 5 个运维动作等只能走宿主默认 60s/被截断的问题）；`best_version_cron` 严格 Vixie 校验（非法回退/告警，不再输出宿主会拒绝的表达式）；`FetchMediaInfo` 优先 `ConvertMediaIdentity`（含显式季号/动态来源），回退名称/豆瓣；`GetTMDBMetadata` 消费 `ReleaseDate`/`Seasons`、分集回退 `GetTMDBTVEpisodesWithOptions`（`episode_group`）；`RecognizeMedia` 消费 `Recognized`/`Degraded`/`ErrorCode` 且 Degraded 不写二次缓存；`download.added`/历史区分 `title`/`torrent_title` 并按规范身份匹配订阅；补齐 onlyonce/`Stop`/reset 取消语义与收敛测试。验证：156 顶层 / 35 子用例 / 191 项 PASS。
- **MeowMsg 1.0.32**：通知分类补齐宿主 v1.0.17 的 10 类（含「智能体」）与全部别名，`msgtypes` 过滤按宿主「系统/插件」回退矩阵；新增 `action_routes`（`/send`、`/config` 180s）；`download.added` 卡片读取 `site_name`/`title_year`/`media_type`/`season_episode`/`download_episodes`/`torrent_title`/`tmdbid` 等新字段；`genre_ids` 三态不消费；Bridge v2 核对。验证：53 顶层 / 168 子用例 / 220 项 PASS、1 SKIP（Windows 平台用例）。
- **HDHavenSignIn 1.2.11**：onlyonce 路径增加 2 秒收敛闸门，避免宿主第二次收敛 Init 被刚启动的签到反压超时；`/recheck` 声明 120s（最坏约 70s）；Cron 校验改用 SDK `ValidateCronExpr`（支持名称/`0`/`7`/严格步长）；iframe `/run` 等待 120s；残余“在途 `/run` × 热更新 Init 30s 预算”记录宿主 Issue #569。验证：58 顶层 / 4 子用例 / 62 项 PASS。
- **IYUUAutoSeed 1.0.43**：`action_routes`（`/recheck` 600s、`/diag` 180s、`/config` 180s、`/clear` 120s）与 UI 超时对齐；Cron 校验改用 SDK `ValidateCronExpr`；onlyonce/clearcache 第二次收敛 Init 核对并补测试；不读取种子 trackers（与上游一致）。验证：108 顶层 / 32 子用例 / 140 项 PASS。
- **TorrentTransfer 1.0.40**：`/recheck` 声明 600s 并与 UI 对齐；Cron 校验改用 SDK `ValidateCronExpr`；onlyonce 收敛/失败回滚核对并补测试；不读取种子 trackers（与上游一致）。验证：60 顶层 / 60 项 PASS。
- **HardDiskGuard 0.4.4**：动作超时 `action_routes`（`/config`、`/clear*`、`/force_cleanup`、`/restore_config` 180s；`/meta` 240s；`/browse_dirs` 120s）与 UI 对齐；`storage.move` 新字段继续按更严格插件侧清理接入；`GetDownloadContext` 新字段不参与匹配；dashboard/cron/通知/Bridge 核对。验证：91 顶层 / 38 子用例 / 129 项 PASS。
- **LibraryScraper 3.2.0**：修复 cron/onlyonce 未实现、`runScrape` 依赖宿主不再注入的 `API_TOKEN`/`MP_PUBLIC_URL` 且默认端口错误（3000→Neo 默认 3001）、`200+success:false` 被误判成功、NFO 身份仅 TMDB 且忽略 IMDb/TVDB、manifest 权限/事件/图标与二进制权限（0644→0755）等问题；改为显式 `api_url`/`api_token` 配置，接入动态 Cron、`ConvertMediaIdentity`、`media_source`/`media_id` 提交与声明式表单 `data_action=/config`；补 14 顶层 / 5 子用例 / 19 项测试。验证：19 项 PASS。
- **宿主下一版本与新建 Issue**：v1.0.17 仍为最新正式版；main 已修 #560/#561（下一版本生效，DownloadSiteTag 1.1.1 自动受益）；#562/#563 仍 open。本轮新建宿主 Issue：[#567](https://github.com/4Nest/moviepilot-neo-go/issues/567) 本地刮削插件能力与请求级 `force_all`、[#568](https://github.com/4Nest/moviepilot-neo-go/issues/568) 整理历史暴露 `episode_group`/媒体身份、[#569](https://github.com/4Nest/moviepilot-neo-go/issues/569) 热更新 Init 30s 预算与长动作锁、[#570](https://github.com/4Nest/moviepilot-neo-go/issues/570) TMDB 元数据 DTO 补齐。
- **验证与发布**：全量 10 款插件 `go test` 合计 **1558 PASS / 1 SKIP（MeowMsg Windows 平台用例）/ 0 FAIL**；`go vet`、`gofmt` 无差异；重建 7 款 Linux amd64 二进制与安装包，更新 `registry.json`、根 README、插件 README 与 `_port-upstream` 文档。
- 版本：SubscribeAssistantEnhanced 0.9.30、MeowMsg 1.0.32、HDHavenSignIn 1.2.11、IYUUAutoSeed 1.0.43、TorrentTransfer 1.0.40、HardDiskGuard 0.4.4、LibraryScraper 3.2.0。

### 2026-12-30（第二轮上游对比与宿主下一版本核对：三款插件 1.1.1）

三款插件再次独立对比上游源码与 MoviePilot V3 框架语义，并核对宿主 v1.0.17 与下一版本 #558 修复（PR #559 已合入 main、正式版本待发布）。本轮仅三款插件升 1.1.1，`min_core_version` 保持 `1.0.17`；其余插件与 LibraryScraper 未变：

- **FengchaoSignin 1.1.1**：修复大额小数 `bonus` 被 Go `'g'` 科学计数法转成非法文本后归零（`pyFloatStr` 对齐 Python `str(float)`，`1234567.89` 等现可原样上传）；`manifest.yaml`/内置 manifest 增加 `action_routes`（`/fengchao_test` 120s、`/fengchao_checkin` 与 `/fengchao_sync` 600s），避免长动作被宿主默认 60s 超时截断；空 `account:{}` 不再当作有效账号（身份卡/刷新/签到缓存/数据页占位修正）；公开路由 gating 失败清除 `webhook_verified_fingerprint`，授权恢复后同配置 Init/保存/`webhook_test_now` 可重新验证恢复；API 响应拒绝首个 JSON 值后的尾随内容；手动 Cron 动作未实际安排时如实返回失败；缓存压缩先切片后过滤、超大浮点配置钳制等边界修复；README 披露首次保存前语义、通知默认链接/图标与同步投递等差异。验证：117 顶层 / 34 子用例 / 151 项 PASS。
- **DownloadSiteTag 1.1.1**：修复宿主配置 API 保存 `onlyonce=true` 时，宿主因插件回写配置补发第二次 Init 导致一次性任务被取消（SubscribeReminder 同样修复；FengchaoSignin 复核不受影响）；qB 快照只有单 tracker 的场景下，历史/事件路径在站点仍为空且有历史行时经 `GetDownloadContext.Trackers` 合并重试（无历史辅种仍受宿主限制）；宿主把种子资源名回退为 title 时用本地解析器保守清洗媒体标签；未使用标签 >500 时分块删除并逐块记录；`Init` 重置标题缓存使清空 KV 后重新加载；README 修正旧记录身份投影、qB tracker、标题回退与 `genre_ids` 说明。验证：155 顶层 / 211 子用例 / 366 项 PASS。
- **SubscribeReminder 1.1.1**：修复上述 `onlyonce` 宿主收敛取消（真实配置变化/Stop/第三次 no-op Init 仍取消）；下一版本 `GetTMDBMetadata`、季集查询 404 按无结果静默（503/500 仍逐条失败）；收紧 #558 过渡兜底——真实 500/连接失败/超时不再被吞，同时保留 v1.0.17 裸/包裹 404 与负缓存识别（ID 含 `500` 的 404 仍正确）；豆瓣电影无匹配文案按无结果静默、限流/真实错误仍失败；`saveConfig` 持久化失败/无宿主时不再误取消旧 pending；README 纠正 V3 模块吞异常前提、删除“已归档订阅差异”、精确化通知 Link/icon、补充来源日期差异与 #558 移除条件。验证：48 顶层 / 172 子用例 / 220 项 PASS。
- **宿主下一版本（#558 修复，PR #559）**：已合入 main（merge `24469dc85c`，含后续提交 `70e0e8d8b`），#558 已关闭，正式版本待发布。合并版本将普通非 IMDB 无匹配映射为 404、`GetTMDB` 404/503、`GetDouban` 无匹配/不可用映射为 404/503，并改为基于 HTTP/结构化上下文判断（修正裸数字子串误判）；真实提供者 5xx/超时仍为 500。审计期间已提交 PR 评论，合并后复核确认数字子串与 `GetDouban` 映射已修正，另提交复核评论。插件保持与 v1.0.17 及合并后下一版本兼容，暂不提升 `min_core_version`；#558 收窄兜底待最低宿主提升到含该修复的正式版本后移除。
- **新宿主 Issue**：`#560` qB 快照/无历史辅种全量 trackers；`#561` 订阅 `download.added` 缺 `genre_ids` 且空列表被 `omitempty` 丢弃；`#562` 下载历史/事件 title 回退种子名与 Web 标题不回填；`#563` Init 收敛重发无法与用户取消区分（建议 `InitRequest` 暴露原因/修订）。
- **验证与发布**：三插件全量 `go test` 合计 737 项 PASS（0 FAIL/SKIP），`go vet`、`gofmt` 无差异；重建三款 Linux amd64 二进制与安装包，`registry.json`、根 README 与插件 README 同步；`_port-upstream/issues/RESOLUTIONS-v111-round2.md` 汇总本轮审计/修复/宿主跟进。
- 版本：FengchaoSignin 1.1.1、DownloadSiteTag 1.1.1、SubscribeReminder 1.1.1。
- **后续宿主进展（2026-12-30）**：#560 已由 PR #564（`b9d9b02d40` / merge `bef355e297`）修复、#561 已由 PR #565（`17e011038e` / merge `5184758e83`）修复并关闭，正式下一版本待发布；#562/#563 仍 open；当前 main 为 `5184758e83`。DownloadSiteTag 1.1.1 已按快照 `trackers []string` 与 `genre_ids` 三态（键存在含空数组）处理，下一版本宿主上线后自动受益，无需改动；SubscribeReminder 与 #558/#559 的兼容说明保持不变。

### 2026-12-29（宿主 v1.0.17 能力接入：FengchaoSignin / DownloadSiteTag / SubscribeReminder 1.1.0）

宿主本轮提出的 Issue 已全部在 **v1.0.17** 发布处理（release tag `v1.0.17`，发布提交 `704b28db4feb`，2026-12-29T15:32:13Z；对照表：`_port-upstream/issues/RESOLUTIONS-v1017.md`）。本次三款插件升级接入新能力、移除旧宿主兼容回退，并把最低宿主提升到 `1.0.17`：

- **FengchaoSignin 1.1.0**（`min_core_version: 1.0.17`）：PT 人生快照改用 `ListSiteUserData`（#531，新增独立权限 `site:userdata:read`；宿主仅返回受管站点最新快照且不含 `url`，`domain` 使用宿主规范化值；`ready=false`/权限错误分类、200 条与排序、bonus 格式化）；论坛通知改为 manifest `http_proxy.public_routes` + 高危权限 `public:route` + `ServePublicHTTP`（#532）；全部 API 请求改走 NetFetch，使用 PUT、`FollowRedirects=false` 与诊断响应头（#539），移除直连回退；按最小权限移除 `site:read`；Cron 保留 APScheduler 3.x 解析/匹配 + 纯数字 Vixie 超集 + `OnCron` 过滤（#553）；通知分类按 v1.0.17 口径更新（#535）。验证：108 个顶层测试函数（32 个子用例，共 140 项）PASS。
- **DownloadSiteTag 1.1.0**（`min_core_version: 1.0.17`）：未使用标签清理完整启用（仅 qB），使用 `SyncDownloaderChanges` 增量游标（首次基线、`removed_hashes` 触发、`full_update` 重置）与 `ListDownloaderTags`/`DeleteDownloaderTags(UnusedOnly=true)`（#533）；事件优先使用宿主直接透传的 `site_name`/`media_type`/`genre_ids`/`media_source`/`media_id` 与快照 `trackers []string`，下载历史使用 `media_source`/`media_id`（#537）；识别直接消费 `Recognized`/`Degraded`/`ErrorCode`，恢复确认无匹配的 `{}` 负缓存、瞬时异常与宿主错误不缓存（#552）；`#538` 宿主明确不扩展（`names` 与动漫题材固定 16 保持近似方案）；Cron 按 v1.0.17 单一 Vixie 语义修正文档与校验（#553）。验证：137 个顶层测试函数（205 个子用例，共 342 项）PASS。
- **SubscribeReminder 1.1.0**（`min_core_version: 1.0.17`）：非 TMDB 电视剧改用 `ConvertMediaIdentity`（携带 `Season`，支持 IMDB 与动态 `MediaSource`，#536/#551）替换 `MatchTMDBMetadata`；`GetTMDBTVEpisodesWithOptions` 透传 `episode_group`、使用结构化 `ReleaseDate`（#534）；电影缺日期静默跳过、转换 400/404/不支持能力按无结果分类、503/500 逐条失败；消息分类按 v1.0.17 口径说明（#535）；针对新发现的宿主问题 #558（内置非 IMDB 来源 `SearchMedia` 无匹配返回 HTTP 500）在插件侧按错误文案过渡识别为无结果。验证：39 个顶层测试函数（107 个子用例，共 146 项）PASS。
- **共享 SDK vendor**：同步到宿主 main（`573bb71930802bf6ae2f61c9307dff8c4f03be21`）的 `pkg/pluginsdk`（新增 `cron.go`、`media_convert.go`，更新 `conformance.go`、`manifest.go`、`hostclient.go`、`protocol.go` 等 14 个文件；vendor 中该 SDK 共 25 个文件，与宿主 main 逐文件一致）；v1.0.17 发布提交 `704b28db4feb` 相对该提交仅调整 Telegram release 脚本，SDK 无差异。三款插件 `go.mod` require 改为 `pluginsdk v1.0.17`（replace 到共享 vendor）。
- **范围与兼容**：仅三款本轮涉事插件提升 `min_core_version` 到 `1.0.17`；其余六款插件与 LibraryScraper 保持原最低版本，共享 SDK 更新后回归测试全部通过（`SubscribeAssistantEnhanced` 测试假宿主补齐 v1.0.16 已宣告的 `transfer.history_delete_guard.v1` 能力位，仅测试修复）。
- **新宿主发现**：已提交 Issue #558：`SearchMedia` 对内置非 IMDB 来源（douban/bangumi/anilist/tvdb）无匹配时返回 `metadata.ErrNoMetadataResult`，桥接层未映射，以 HTTP 500 返回（IMDB 无匹配为 404）。
- **验证与发布**：三插件全量 Go 测试通过（合计 628 项 PASS，0 FAIL/SKIP）、`go vet` 与 `gofmt` 无差异；重新构建三款 Linux amd64 二进制（ELF64 x86-64）与安装包，README 与 `registry.json` 同步。
- 版本：FengchaoSignin 1.1.0、DownloadSiteTag 1.1.0、SubscribeReminder 1.1.0。

### 2026-12-29（三款 V3 移植插件核心逻辑复核：Cron 语义、识别判定、并发与协议补修）

- 完成三款插件与上游核心逻辑的独立复核（报告：`_port-upstream/audit-fengchao.md`、`audit-downloadsitetag.md`、`audit-subscribereminder.md`），修复已确认差异并补齐回归测试：
  - `FengchaoSignin`：APScheduler 3.x Cron 语义（数字星期 0=周一…6=周日、DOM/DOW AND、`last`、名称/步长校验）与宿主数字 Vixie 超集适配（`OnCron` 精确过滤、手动 Cron 动作绕过）；`/fengchao_sync` 二次 status 读取失败按上游吞错；`cachedStatus` 深拷贝与 Webhook 投递锁内落盘；API base 日志脱敏；`_format_reward` 按 Python 舍入/`%g`；Webhook 成功体 `data:null`、`Idempotency-Key` 300 字符、拒绝尾部 JSON、投递失败 500；#531 预留路径按 `Enabled` 过滤并记录 `domain`/`url` 差异。
  - `DownloadSiteTag`：识别成功需真实身份/元数据（仅本地解析不再缓存/打标签）；`onlyonce` 可取消；事件 TR/rTorrent 写入前按 hash 重查；KV 读取失败不覆盖缓存；qB remove/append best-effort；配置缺键/原始键保留；事件兜底查询 WARN；`interval_cron` APScheduler 校验与超集过滤；事件题材不可得时不锁定分类，保留历史扫描修正能力。
  - `SubscribeReminder`：非 TMDB 电视剧按季 `MatchTMDBMetadata` 回退；消费 `SendMessage.Success=false` 记录未送达 WARN；转换异常分类；`release_date` 空首键回退；无宿主 `onlyonce` 保留 pending；缺 `episode_number` 跳过；补充 `Init`/`Stop` 取消 pending 测试。
- 新增宿主 Issue：`#551` 季号感知转换与动态 `MediaSource`（待处理）、`#552` `RecognizeMedia` 识别信号（维护者已评估采纳 `recognized`/`media_source`/`media_id`/`degraded`，实现中）、`#553` 动态 Cron 的 APScheduler 语义（已由 PR #554 关闭：宿主保持单一 Vixie 语义并补齐名称/校验/错误可见性，V3 表达式继续由插件侧转换）；并在 `#531`/`#532` 补充 `url`/`Enabled` 与公开路由入口细节。
- 验证：三插件全量 Go 测试通过（顶层测试函数 100 / 119 / 35，含子用例共 121 / 303 / 103 项 PASS，0 FAIL/SKIP）、`go vet` 通过、`gofmt` 无差异；重建 Linux amd64 二进制与安装包，README 与 `registry.json` 已同步。
- 版本：FengchaoSignin 1.0.1、DownloadSiteTag 1.0.1、SubscribeReminder 1.0.1。

### 2026-12-29（新增蜂巢论坛签到 / 下载任务分类与标签 / 订阅提醒三款 V3 移植插件）

- 新增 `FengchaoSignin` 1.0.0：移植 madrays/MoviePilot-Plugins V3 3.1.10；签到、PT 人生快照、论坛通知、API/Webhook，以及身份卡/能力画像/勋章/日历/签到记录数据页；单 iframe 以「配置 / 数据」页签承载 V3 两个弹窗，页内组件树与上游一致；宿主缺口 #531/#532/#539 保留配置与代码路径并诚实降级。
- 新增 `DownloadSiteTag` 1.0.0：移植 jxxghp/MoviePilot-Plugins V3 3.3.1；历史补全、`download.added` 即时打标、识别缓存、qB/TR/rTorrent 标签分类、固定间隔与 5 分钟清理任务；`get_form()` 组件树与默认值经 AST 与上游比对完全一致；宿主缺口 #533/#537/#538 降级。
- 新增 `SubscribeReminder` 1.0.0：移植 thsrite/MoviePilot-Plugins V3 2.0.0；完整媒体身份、TMDB 季集、电影上映日期、8 项分批、9 类消息类型、onlyonce 与动态 cron；宿主缺口 #534/#535/#536 降级。
- UI 统一修复单选 VSelect 的 outlined 边框与 56px 高度，补齐 `md=4` 列宽并保持上游 3 行组件树；三款 hybrid UI 均支持 Bridge v2/v1 自动协商、主题 token、resize、pagehide unload，无外链资源/confirm/localStorage。
- 验证：三插件全量 Go 测试通过（顶层测试函数 84 / 88 / 27，含子用例共 99 / 139 / 86 项 PASS，0 FAIL/SKIP）、`go vet` 通过；重建 Linux amd64 二进制与安装包；下载分类标签 UI 组件树/默认值 AST 比对 0 差异，订阅提醒经模拟宿主验证 Bridge v2 渲染与保存载荷，蜂巢签到完成配置/数据页组件树与静态契约测试。
- 宿主 Issue：#531 站点用户统计、#532 社区插件公开 Webhook 回调路由、#533 下载器标签清册/清理与 qB 增量、#534 TMDB episode_group 与电影 release_date、#535 V3 MessageType 分类与默认「插件」送达、#536 IMDB 身份转换、#537 下载上下文 enrichment、#538 识别别名与动漫题材、#539 NetFetch PUT / 禁止重定向 / 诊断响应头。
- 版本：FengchaoSignin 1.0.0、DownloadSiteTag 1.0.0、SubscribeReminder 1.0.0；README、`registry.json` 与三款安装包同步。

### 2026-12-29（HDHavenSignIn 1.2.10：数据统计页置顶并作为默认首屏）

- 页签顺序调整为「数据统计 / 配置 / 运行记录」，打开插件默认展示数据统计页，仍支持通过 `#config` / `#history` 定位。
- 重建 Linux amd64 安装包并同步 `registry.json` 与 README。

### 2026-12-29（TorrentTransfer 1.0.39 / IYUUAutoSeed 1.0.42 / HardDiskGuard 0.4.3：运行记录与统计页布局适配）

- 自动转移做种运行记录页改为贴合宿主 `--mp-panel-available-height` 可用高度：历史表格填满剩余区域并在表内滚动，清空记录操作栏固定在面板底部。
- IYUU 运行记录页约束为宿主可用高度的一屏内：表格右侧内嵌纵向滚动条、表头吸顶，宿主页面不再随记录数量上下滚动。
- 硬盘守卫移除插件内重复页头（标题/状态/刷新行），统计页名称改为「硬盘守卫」，并让数据统计卡片铺满宿主可用高度。
- 三插件版本、README、Linux amd64 安装包与 `registry.json` 已同步。

### 2026-12-29（六插件审计复核：错误分类、代际队列与状态一致性补修）

- 复核上一轮修复方向并补修确定问题：HDHaven 策略/权限错误分类与 KV 读失败 fail-closed、一次性开关保存失败不启动；HardDiskGuard KV 事务读取与全局下载器失败计数；TorrentTransfer 旧代际清理按源下载器隔离并前移到对账前、pending 迁移写回竞态与 flush 串行化；MeowMsg 初始化窗口停止标记与历史加载事务化；IYUU 纯 v2 不再伪造 v1 摘要、宿主 429 不回退直连、预限流器纳秒时间与窗口保留；SubscribeAssistantEnhanced 宿主解锁失败恢复本地待定状态。
- 版本：HardDiskGuard 0.4.2、HDHavenSignIn 1.2.9、IYUUAutoSeed 1.0.41、MeowMsg 1.0.31、SubscribeAssistantEnhanced 0.9.29、TorrentTransfer 1.0.38；全量 Go 测试与 go vet 通过并重建 Linux amd64 安装包。

### 2026-12-29（六插件全面源码/宿主契约审计修复）

- 完成六款插件源码、上游 V3 与宿主 main/下一版本契约审计，保持上游业务逻辑不变，修复代际删源、KV fail-closed、运行时能力探测、订阅受控回退、事件 worker 生命周期、Agent 凭据误发和 BEP-52 v2 hash 校验等确定问题。
- HardDiskGuard 0.4.1、HDHavenSignIn 1.2.8、IYUUAutoSeed 1.0.40、MeowMsg 1.0.30、SubscribeAssistantEnhanced 0.9.28、TorrentTransfer 1.0.37 均通过全量 go test/vet，并重建 Linux amd64 安装包。

### 2026-12-29（IYUUAutoSeed 1.0.38：启用宿主站点访问频率流控）

- **背景**：宿主 v1.0.16 已按 #454 / PR #455 在 `SiteFetch`/`FetchSiteTorrent` 层执行共享站点限流，并通过 `SiteSummary` 暴露 `limit_interval`、`limit_count`、`limit_seconds` 与 `site.rate_limit.v1` 能力；插件 1.0.31 曾因 v1.0.15 不返回这些字段而移除客户端依赖。
- **插件侧启用**：每轮辅种读取宿主站点限流字段并初始化 `siteHostRateLimiter`，从 KV 恢复上一轮窗口记录；在每次站点请求前（宿主代发与直连回退均覆盖）按相同窗口/最小间隔等待，与插件自有「单站取种限频」叠加生效。旧宿主字段为空或站点未配置限流时自动跳过。
- **可观测性**：`/diag` 增加 `host_sites.with_rate_limit` 与 `host_features.site_rate_limit`；启动日志输出生效规则数。
- **验证**：新增规则解析、限流器初始化/等待/持久化与 `runReseed` 接线测试；IYUU 全量单测与 `go vet` 通过；重建 Linux amd64 安装包并同步 `registry.json` 版本/大小/sha256。

### 2026-12-29（IYUUAutoSeed 1.0.37：IYUU 接口超时/连接重置容错）

- **问题根因**：IYUU API 在高峰期出现读超时（`context deadline exceeded (Client.Timeout exceeded while awaiting headers)`）与连接重置（`connection reset by peer`）；旧实现只对“时间戳过期”重试，单批 60 秒失败后仍逐批继续，16 批最多空等约 16 分钟，并把业务 404 空批次也记为接口失败。
- **请求级容错**：未获取到响应（读超时、连接重置/拒绝、响应体读取中断）时等待 2 秒补打一次；时间戳过期刷新后补打一次；频控（HTTP/业务 429 或“访问频率过快”）按 10/20/30 秒退避且不占用常规重试次数；鉴权失败与其他 API 错误不重试。
- **批次级熔断**：业务 404/“未查询到可辅种数据”按空批次跳过并在摘要统计空批次数；读超时/时间戳过期等可恢复抖动同一轮容忍 2 次，第 3 次中止剩余批次；鉴权失败或其他 API 错误立即中止。中止时跳过本轮 `check_recheck`，通知与运行摘要区分“完成/中止”及原因，并显示失败批次数与剩余跳过批次数。
- **验证**：新增请求级/批次级离线测试（超时与连接重置补打、频控退避、抖动容忍与中止、鉴权/API 立即中止、404 空批次、中止跳过校验检查）；IYUU 全量单测与 `go vet` 通过；重建 Linux amd64 安装包并同步 `registry.json` 版本/大小/sha256。

### 2026-12-29（HardDiskGuard 0.4.0：自定义配置/数据统计 UI、宿主受控目录选择、move_records 与代理）

- **前端 UI 重构**：`ui.mode` 由 `json_schema` 改为 `hybrid`，新增自包含 `ui/index.html`（`ui:esm` + `http_proxy`），按参考插件截图提供「数据统计」「配置」两个页签；当前“概览”预览页替换为数据统计页（状态卡、已移动/保种等待中/已跟踪任务/巡检间隔、立即检查、策略设置、目录对应、保种等待中、移动记录）。
- **Bridge v2/v1 自动协商**：宿主 main 已合入 #501 / PR #511（Bridge v2），新宿主只接受 `version: 2` + `nonce` + `MessagePort`，v1.0.16 仍为 v1。`ui/index.html` 按 URL hash 的 `mp_bridge_nonce` 自动选择 v2（转移专属端口）或 v1（window 通道），并监听 `pagehide` 发送 `unload`，两代宿主兼容且无需提高 `min_core_version`。
- **目录配置**：卡片默认折叠，展开后逐行编辑名称、媒体类型过滤、本地保种目录、115 上传目录，支持添加/复制/上移/下移/删除；目录按钮在 Bridge v2 下优先调用宿主 `pickDirectory`（#509 方案：复用 `StoragePathPickerDialog`，`scope=configured_roots`，待排期实现；#510 已由 PR #513 合入），当前宿主 main 尚未实现或 v1.0.16 自动回退自绘选择器（`/host/v1/directories` + `/host/v1/storage/list` 白名单根）。
- **保存/启用白名单前向兼容**：除 `/host/v1/directories` 外，对不在其中的目录以宿主 `/host/v1/storage/list` 实际授权结果补充校验；宿主 #510（PR #513）已合入 main，`storage/list` 纳入已启用下载器本地根，下载器保种目录可直接保存/启用，越界路径仍 fail-closed。
- **后端新增**：`GET /meta`（下载器候选，失败降级 warning）、`GET|POST /browse_dirs`（别名 `/local-folders`，1000 条截断）、`/state` 新增 `move_records` 与等待/移动列表 `downloader_name`/时间/路径字段、`/clear_history` 的 `cleared` 改为实际清除的移动记录数（另返 `runs` 运行次数）、`ServeProxyHTTP` 仅放行 UI 所需动作（写动作强制 POST）；保留原生 `UISchema` 和原有动作作为 `ui:esm` 未授权时的回退，声明式 `dashboard_widget` 保持不变。
- **清理与清除语义**：`/clear_history` 清空运行历史与 `move_records`，保留 `tasks`/`moved_tasks`/`cleanup_pending` 以继续清理与空目录回收；`cleanup_empty_parents` 未在自定义 UI 单列，但保留配置原值并随整份保存提交。
- **宿主 Issue**：#509（插件 iframe 缺少一等目录选择器）维护者已确认采用 `pickDirectory` + `configured_roots` 方案，前置 #501 Bridge v2 与 #510 均已合入，待排期实现，本插件已提前优先调用+回退；#510（`/host/v1/storage/list|read` 白名单与 `storage/move` 不一致、遗漏下载器本地根）已由 PR #513 修复并合入 main，已启用下载器的本地 `save_path` 根自动纳入白名单与目录适配层，无需再手工登记到 `Directories`（危险根仍由宿主过滤）。
- **验证**：HardDiskGuard 离线单测/vet 通过（新增目录浏览、`/meta`、`move_records`、代理路由与方法限制、manifest hybrid 断言）；重建 Linux amd64 安装包（含 `ui/index.html`），同步 `registry.json` 版本/权限/大小/sha256。

### 2026-12-29（五款 hybrid 插件适配宿主 Bridge v2/v1 自动协商）

宿主 #501 / PR #511 将 community iframe bridge 升级为 Bridge v2：main / 下一正式版只接受 `version: 2` + per-document `nonce`，并在 `ready` 时转移 `MessagePort`；`v1.0.16` 仍为 v1（无 nonce、window 通道）。上一轮交付的五款 hybrid 插件 UI 固定使用 `version: 1` + nonce，会在 Bridge v2 宿主上被拒收，本版统一改为自动协商：

- **HDHavenSignIn 1.2.7**、**IYUUAutoSeed 1.0.36**、**MeowMsg 1.0.29**、**SubscribeAssistantEnhanced 0.9.27**、**TorrentTransfer 1.0.36**：`ui/index.html` 按 URL hash 的 `mp_bridge_nonce` 自动选择 v2（`version: 2` + `nonce`，`ready` 转移 `MessageChannel` 专属端口，请求/主题/高度走端口，`pagehide` 发送 `unload`）或 v1（`version: 1`、无 nonce、window 通道，兼容 `v1.0.16`）。
- 无需提高 `min_core_version`；manifest 权限、后端逻辑与各插件既有 v1.0.16 适配保持不变；重建五款 Linux amd64 安装包并同步 `registry.json` 版本/大小/sha256。
- 与 HardDiskGuard 0.4.0 的 Bridge v2 适配一致；宿主 `pickDirectory`（#509，待实现）仅 HardDiskGuard 目录选择器使用，其余插件不涉及。

### 2026-12-29（六款插件联动审查：宿主 v1.0.16 / main 兼容、net:fetch、删除代际、iframe nonce）

针对宿主 v1.0.16（已发布）与 main（含 #484/#485/#486/#487/#488/#491 后续修复）完成六款插件前端、后端与宿主联动审查：

- **`net:fetch` 权限与最低宿主**：宿主 v1.0.16 起 `/host/v1/net/fetch` 仅接受独立 `net:fetch` 权限。`HDHavenSignIn`、`MeowMsg`、`SubscribeAssistantEnhanced` 清单由 `metadata:read` 改为/补充 `net:fetch`，并将 `min_core_version` 提升为 `1.0.16`（v1.0.15 SDK 不认识 `net:fetch`，会拒绝加载）；三款插件 registry 权限与 `min_core_version` 同步更新。`MeowMsg` 的 `metadata:read` 仅保留给 TMDB 元数据。
- **iframe bridge nonce 兼容**：宿主 main 的 community iframe bridge 强制每条消息携带 per-document `mp_bridge_nonce` 完成 `ready` 握手。五款 hybrid 插件（HDHavenSignIn / IYUUAutoSeed / MeowMsg / SubscribeAssistantEnhanced / TorrentTransfer）的 `ui/index.html` 当时从 URL hash 读取 nonce 并随 `ready` / `resize` / `request` 回传，采用 `version: 1` + nonce（未启用 MessagePort）。**注意**：宿主 #501 / PR #511 随后将 main 升级为 Bridge v2 并只接受 `version: 2`，该组合会被新宿主拒收；已由上一节五款插件适配条目改为 v2/v1 自动协商。
- **删除代际与 STRM 契约**：`IYUUAutoSeed` 死辅种清理在宿主宣告 `downloader.delete_guard.v1` 时传递 `added_on`，缺失能力时跳过自动清理并记录原因；`HardDiskGuard` 适配 `transfer.history_delete_guard.v1`：`history_media` 显式传 `delete_dest` + `delete_strm`，`history_source_media` / `_strm` 在具备守卫时放行、缺失时按范围 fail-closed；vendor SDK 补齐 `DeleteSTRM`、`StrmDeleted` 与守卫能力常量。
- **订阅与事件契约**：`SubscribeAssistantEnhanced` 优先通过宿主 `ListAllSubscribes(include_inactive=true)` 获取暂停/待定订阅，整理历史 Stage 2 显式传 `delete_strm=true`；`MeowMsg` 支持宿主 v1.0.16 结构化 `notice.message`（title/subtitle/summary/fields/blocks/links）回退解析，避免纯结构化通知被丢弃。
- **健壮性修复**：HDHavenSignIn 收敛空响应误判、错误正文脱敏、账号/站点指纹隔离、KV 失败清理、并发与动作方法限制等（1.2.4–1.2.6 累计）；IYUU 校验 AddedOn 后才清理。
- **宿主 Issue**：本次向宿主提交 5 个联动问题（#501 bridge 协议兼容、#502 配置 CAS 在 SDK/L4 不可达、#503 长动作超时白名单、#504 #488 诊断无前端消费、#505 net:fetch 发布说明未兑现 `#466` 升级顺序承诺）；Meow AI 回复按要求不提交。

### 2026-12-29（HDHavenSignIn 1.2.5：显式查看 Cookie 明文 + 配置页显示最近刷新失败原因）

- 针对“Cookie 保存后变少”的反复反馈，新增显式「查看明文 / 隐藏明文」：默认仍只返回掩码；用户主动点击后才通过 `POST /cookie/reveal` 取回真实 Cookie 并显示，页面加载、轮询与 `/state` 不会自动把明文写入 DOM。查看时给出安全提示，便于核对保存长度与内容。
- 配置页新增「最近一次刷新账号失败」提示，读取最近一次 refresh 运行记录的 `kind=session_expired` / 原因；Cookie 更换或刷新成功后自动消失。这样不会只留下“当前积分 —”，能直接看到“栖影登录会话已失效，请重新登录后复制最新 Cookie”。
- 新增测试：显式 POST 才返回 Cookie、GET 的 action/proxy 均不泄露、`/state` 与 `/config` 不泄露；刷新失败 401 暴露可读错误、成功刷新后清除旧错误；UI 校验「查看明文/隐藏明文」与提示元素。

### 2026-12-29（HDHavenSignIn 1.2.4：修复保存后 Cookie “变少”的误解与空白清洗问题）

- 问题现象：保存 Cookie 后输入框从一长串字符变成 8 个圆点，看起来像 Cookie 被截短。根因并非保存链路截断：`/state` 与 `/config` 只向 iframe 返回固定掩码 `••••••••`，旧版「显示」按钮却会把这 8 个掩码点当作真实值展示，且提示未说明掩码不代表实际长度。
- 修复：`/state` 增加 `cookie_chars`（完整 Cookie 字符数）与 `cookie_mask`；Cookie 输入框已保存时「显示」改为不可回显并标明“不可回显”，提示中明确显示“当前已保存 N 个字符（8 个掩码点不代表真实长度）”；粘贴新 Cookie 后可正常显示/隐藏，清空后保存才删除。
- 修复：`normalizeCookie` 不再用 `strings.Fields` 折叠 Cookie 内部空格/Tab，只修剪首尾空白并把换行折叠为空格；同时拒绝 Cookie 中的 NUL 等非法控制字符，避免保存时改变 Cookie 值。
- 新增回归测试：验证 160+ 字符多段 Cookie 完整写入宿主与内存、状态仅返回掩码与真实长度、再次保存掩码不覆盖原值、显式空值才清除；验证内部双空格/Tab 保留与 NUL 拒绝；校验 UI 包含“不可回显”与长度提示。

### 2026-12-28（HardDiskGuard 0.3.2：修正最低宿主版本为 1.0.16，修复“不兼容”误判）

- 原因：插件此前按宿主源码默认值声明 `min_core_version: "2.0.0"`，但宿主正式发布标签一直是 `v1.0.x`（当前最新 `v1.0.15`），`2.0.0` 只存在于源码/文档默认值，从未随 release 发布。因此正式宿主的目录页显示“不兼容（需 ≥2.0.0）”，无法安装 0.2.0+。
- 0.2.0+ 依赖的 `storage.move.v1`（PR #473）、`downloader.delete_guard.v1`（PR #471/#472）、`storage.move.cleanup_empty_parents`（PR #476）与 `ui.dashboard_widgets.v1`（PR #477）目前只在 main 合入，尚未包含在任何正式版中；预期随下一宿主版本 `v1.0.16+` 发布。
- 已将 `min_core_version` 修正为 `1.0.16`。`v1.0.15` 及更早宿主仍然会显示不兼容，这是正确的：这些宿主没有 `storage.move.v1` 与 `storage:move` 权限，旧宿主 Manifest 校验会拒绝该权限，无法安全执行真实移动。需要先升级宿主到包含这些能力的构建/下一正式版；仅升级插件不能解决。
- 0.1.0 是最后一个可在 `v1.0.15` 安装的版本，但它同样没有真实移动能力（仅预演）。

### 2026-12-28（HardDiskGuard 0.3.1：修复插件源索引 BOM，并补齐审查发现的空目录清理边界）

- 修复插件源索引 `registry.json` 的 UTF-8 BOM：此前在 Windows 上通过 PowerShell 写回索引时带入了 `EF BB BF`，宿主 Go JSON 解析报 `invalid character 'ueff'`，导致插件源「自己（DONG-Web-G main）」拉取失败。现已改为无 BOM UTF-8，并通过远端原始内容字节与 JSON 解析验证；同时补充说明，后续索引发布需用无 BOM UTF-8。
- 独立审查发现并修复：`source_remaining` 任务此前被永久排除在历史空目录清理外；现在残留源未清除时父目录非空会安全跳过，残留源清除后下一轮巡检继续回收。
- 历史空目录清理优先使用状态中已保存的 `SourceRoot`，当前 `dir_pairs` 删除/改名后仍能回收旧空目录；仅 `SourceRoot` 缺失时回退当前映射。
- 收紧空目录缺失判断：`storage/list` 的 403 仅在底层明确为 `no such file`/`not exist` 或 HTTP 404 时视为目录消失；权限不足、符号链接循环等保留告警并重试，不再把 403 误当“已删除”。
- 宿主清理告警在后续巡检仅确认直接父目录不存在时保持保留，不再静默清除；只有确认删除成功才清除。新增回归测试覆盖保存根回退、403 权限与缺失区分、`source_remaining` 解除后清理、告警保留及保护根目录。
- 已知取舍：历史空目录仅尝试删除直接任务父目录，不递归删除“仅包含空子目录”的父目录；宿主非递归删除会拒绝该情况，插件明确保留不处理。

### 2026-12-28（HardDiskGuard 0.3.0：最终对比并接入宿主主仪表盘组件）

- 接入宿主 PR #477 的 `ui.dashboard_widgets.v1`：硬盘守卫声明声明式主仪表盘组件，使用 `enabled_config_key: dashboard_widget` 联动配置开关，`data_action: /state`，展示等待/已移动/待联动清理/源残留指标、真实移动状态与等待任务列表；配置页和当前状态页增加能力诊断。
- 对齐上游历史空目录清理：`cleanup_empty_parents` 默认改为 `true`，新移动由宿主 `storage.move` 的 `cleanup_empty_parents` + `preserve_dirs` 处理；旧 moved 状态通过 `storage:read` 检查空目录并使用受控非递归 `storage:delete` 补齐，失败保留告警、不改变 moved 结果。仅确认清理完成才标记已检查；宿主未清理、带清理告警或目录仍非空时保持待重试，目录变空后下次巡检再回收。默认配置不会因该默认值被误判为用户数据覆盖配置备份。
- 补齐任务代际与结果分类：同一 hash 被重新添加且 `added_on` 变化时重置旧状态；新任务不完整时移除旧 moved 状态；源文件不存在按 skipped 处理；运行摘要补齐下载器、最短保种、空目录数、告警数、删任务失败与代际重置计数。
- 保留上游 `history_source_media` / `history_source_media_strm` 配置与匹配逻辑，但宿主 `DeleteTransferHistory(delete_src=true)` 会隐式 `RemoveTorrents(..., true)` 且未做 `added_on` 校验，继续 fail-closed；已提交宿主 Bug Issue #478。
- 新增 `runtime_parity_test.go` 覆盖主仪表盘 manifest 契约与 `/state` 数据路径、历史空目录清理与非空目录后续重试、宿主已清理/未清理两种回退路径、代际重置、源缺失分类及宿主空目录告警摘要。

### 2026-12-28（HardDiskGuard 0.2.1：对齐上游核心逻辑并接入宿主 main 新能力）

- 完成上游核心逻辑对比补齐：保种时间/完成时间回退、最长前缀与类型选行、媒体类型不匹配记录、移动前源/目标包含关系校验、相对目录层级保留、任务状态 GC、配置备份/恢复、运行状态快照、整理历史联动清理、失败重试与已处理历史去重、移动后安全删任务、空任务文件夹清理能力位。
- 接入宿主 main 新能力：#469 的 `storage.move.v1`/`storage:move` 与 #470 的 `downloader.delete_guard.v1`/`added_on` 已合入；实际移动使用受控 `MoveStorage`（`TargetPath` 父目录 + 单级 `Name`，保留相对保种根层级），删任务仅在 `added_on>0` 且代际校验能力就绪时调用，绝不 hash-only 降级；预演在能力就绪时调用只读 `dry_run` 校验。当时误按源码默认值写为“需要 Neo 2.0.0”，已在 0.3.2 修正为 `1.0.16`。
- 使用宿主 `download.context.v1` 的脱敏下载上下文 `type` 补全媒体类型，不直读 `download_task_metadata`；整理历史清理使用宿主 `ListTransferHistory`/`DeleteTransferHistory`，支持 hash 过滤与游标全量回退。
- 新增 `source_remaining` 语义处理与 UI 提示；新增 `storage:move`、`downloader:write`、`transfer:read/write`、`storage:delete` 权限声明；`min_core_version` 当时提升为 `2.0.0`（0.3.2 已按正式发布标签修正为 `1.0.16`）；vendor SDK 同步宿主 main（含 `storage_move.go`、`downloader_torrent.go`、`hostclient_capability.go`）。
- 新增 40+ 离线测试函数（含表驱动子用例；假宿主注入，不触盘、不直连宿主）：能力/权限门禁、真实移动与源残留、删任务代际校验、媒体类型上下文选行、整理历史预演/删除/失败保留/全量回退、配置备份恢复、GC、通知、动作与 UI 契约。
- 向宿主提交 2 个已核实最新 main 缺失的能力 Issue：#474 插件仪表盘组件贡献能力、#475 `storage.move` 空源任务文件夹回收；现有 #469/#470 已关闭并实现，不再重复提交。

### 2026-12-28（HardDiskGuard 0.1.0：迁移保种到期移动到 115 上传目录）

- 从 CineCircuit `seed-upload-after-seed` 迁移为 Neo binary 插件 `HardDiskGuard`，显示名称为「硬盘守卫」。
- 保留核心逻辑：下载器完成任务扫描、保种时长阈值、qBittorrent/Transmission 过滤、目录映射、标签过滤、预演、移动状态/历史 KV、运行通知与原生 JSON Schema 配置页。
- 默认 `dry_run=true`；实际移动只通过宿主受控 `storage.move.v1`/`storage:move` 执行，插件不读取 `cc.db`、`app.env`、Token，不直连宿主 HTTP，也不直接操作宿主文件系统。
- 源插件的“移动后删下载器任务”和“联动清理整理历史”能力保留为后续扩展位：当前 Neo v1.0.15 缺少安全的 `added_on` 删除代际校验和外部插件 storage move/history delete 组合契约，插件默认不执行这些高危动作；已向宿主仓库提交对应能力 Issue。
- 新增 `plugins/harddiskguard`、`registry.json` 条目和 Linux amd64 安装包；插件单测/vet/无 CGO 构建通过。

### 2026-12-28（SubscribeAssistantEnhanced 0.9.25：修复设置页下拉/多选标签显示）

- 修复 iframe 配置页全部嵌入式下拉与多选控件：前端 `optList` 误用单参数签名，只接收到首个值字符串并按字符两两切分为选项，导致所有下拉项显示单字符/空白、已选值显示原始英文值（如 `no_download`）。现改为变参解析（兼容数组入参），巡检周期、清理范围/场景、无下载策略、暂停补搜场景、补搜间隔、洗版类型、完结守卫模式、识别增强模式/通知/二次识别均恢复完整中文标签与正确选中回显。
- 新增 `ui_optlist_test.go` 回归测试，校验全部 13 个 `optList` 调用点的值/标签参数成对；经本地无头 Edge 实际打开下拉菜单复核显示与选中状态正常。
- 重新构建 Linux amd64 安装包并同步 `registry.json` 版本/包大小/SHA256。

### 2026-12-28（MeowMsg 1.0.27 / HDHavenSignIn 1.2.3：宿主联动深审修复）

- HDHavenSignIn 1.2.3：按 Cookie SHA-256 指纹隔离账号状态——更换 Cookie/站点时清空账号缓存、签到历史、运行记录与待重试任务并递增账号代际；iframe 保存、宿主管理 API 热更新（重发 Init）与重启恢复均生效；在途旧账号签到/刷新响应返回后丢弃，不再覆盖新账号缓存或追加旧历史。
- HDHavenSignIn 1.2.3：修复「立即签到一次」命中今日已签到时前端无反馈（跳过也写入运行记录）；修复失败重试在禁用态仍承诺重试、以及 23:30 失败后跨午夜 00:00 被清空导致次日重试丢失的问题（计划时间 24 小时内保留并继续执行；禁用时不再安排重试）；声明式回退表单补充 `data_action=/config`，`ui:esm` 撤销时回填当前配置而非用默认值覆盖 Cookie。
- HDHavenSignIn 1.2.3：iframe「清空记录」改用页内确认弹窗（宿主 iframe sandbox 无 `allow-modals`，`window.confirm` 恒返回 false）；Cron 保存按宿主解析语义校验范围/列表/步长，避免保存宿主解析失败后被静默跳过的表达式。
- MeowMsg 1.0.27：整理入库事件仅对电视剧展示季集，电影不再显示宿主零值造成的 `S00`；读取宿主 `episodes` 数组展示多集区间/稀疏列表；宿主热更新重发 Init 时先停止旧事件 worker 并取消在途事件；`metadata:read` 授权门禁命中时重查宿主权限，运行期补授立即生效；`image_priority` 文案改为如实标注为保留项。
- 新增 HDHavenSignIn `audit_test.go` 与 MeowMsg 回归测试；两插件 Windows 原生 `go test -mod=mod -count=3 ./...`、`go vet -mod=mod ./...` 与 Linux amd64 无 CGO 构建通过；`registry.json` 版本/包大小/SHA256 已同步并校验包内 manifest、UI 与二进制一致。
- 向宿主仓库提交 2 个已核对 live main 的非 AI 问题：#466 `net:fetch` 权限硬切导致现有插件在 main 上 403 且无法与 v1.0.15 双向兼容；#467 标准插件事件缺少 `transfer.failed` 导致 MeowMsg 整理入库异常卡片不可达。MeowMsg 的 AI/Agent 相关发现按要求未提交 Issue。

### 2026-12-28（TorrentTransfer / IYUUAutoSeed 宿主联动深审修复）

- TorrentTransfer 1.0.34：修复 qB 5.x BEP-52 Hybrid/v2 转入 Transmission/rTorrent 时源/目标 hash 不同导致待跟踪队列找不到目标、无法自动开始/删源的问题；使用宿主 `TransferTorrent` 回执的目标实际 hash 对账、开始、校验，删源仍用源 hash；转种失败/超时后以 `Recheck=false` 幂等探测恢复目标 hash；待跟踪中的源不再重复转种；`AlreadyExists` 时目标未就绪或状态未知一律 fail-closed 不删源；新增源→目标 hash 别名 KV 缓存，避免默认不删源配置下每轮重复转种；旧版 qBittorrent/宿主导出失败时回退读取本地 `.torrent`（缺 announce 时按 `.fastresume` 恢复 tracker）并经宿主加种；`ListDownloaders` 手动运行增加兜底超时；cron 保存按宿主解析语义校验范围/步长。
- IYUUAutoSeed 1.0.34：使用宿主 `AddTorrent` 回执的目标实际 hash 维护待校验队列与 recheck/start，避免 Hybrid hash 不一致导致队列被误删、种子永不自动开始；识别宿主 rTorrent 类型，暂停入种后立即补发 recheck，并在 `checkRecheck` 中为 rTorrent 补发校验；为 `FetchSiteTorrent`（75s）、`SiteFetch`、`ListDownloaders`、`ListSites` 增加无 deadline 时的兜底上下文，避免 SDK 35s 默认值截断宿主 60s 取种预算；cron 保存按宿主解析语义校验范围/步长。
- TorrentTransfer / IYUUAutoSeed 的 iframe UI「清空记录」改用页内确认弹窗，全部移除 `window.confirm()`：宿主 iframe sandbox（`allow-scripts allow-forms`）禁止模态对话框，旧实现会静默返回 false 导致按钮永不执行。
- 新增 `audit_round8_test.go` 回归测试（目标 hash 跟踪、错误探测、别名持久化、本地种子回退、rTorrent 校验、cron 校验、UI 约束）；两插件 Windows 原生 `go test`/`go vet` 与 Linux amd64 无 CGO 构建通过。
- 向宿主仓库提交 3 个已复核 main 仍未修复的问题：#460 插件下载器 `save_path` 被 PathGuard 误拒、#461 SDK `FetchSiteTorrent` 35s 默认超时与宿主 60s 预算不一致、#462 下载器快照未投影 Hybrid `infohash_v1/v2`。

### 2026-12-28（三插件第三轮宿主联动审查：SAE 多版本受控回滚与定时任务防护）

- SubscribeAssistantEnhanced 0.9.24：修复多版本订阅在 Neo v1.0.15 删种/回退已完成集数时，受控洗版 `rollback` 未透传 `version_id` 导致宿主清空全部启用版本优先级与显式达标标记的跨版本数据损坏风险；现从下载任务记录透传 `version_rule_id`，缺失时保守跳过并记录审计（单版本订阅行为不变）。
- SubscribeAssistantEnhanced 0.9.24：`OnCron` 改为仅接受已知 jobID，未知/过期 jobID 忽略，不再误触发全量巡检（与 TorrentTransfer / IYUUAutoSeed 对齐）。
- 新增 `audit_round8_test.go` 回归测试；三插件 Windows 原生测试与 vet、Linux amd64 无 CGO 构建均通过。
- 按宿主 `v1.0.15` 及 main 源码复核多版本受控订阅接口与 v1.0.15 行为；未发现尚未修复且可复现的新宿主缺陷，本轮不提交 GitHub Issue。

### 2026-12-28（HDHavenSignIn 1.2.1：第二轮宿主联动审计修复）

- 更换会话 Cookie 后自动清空旧账号缓存并持久化，避免展示上一账号的积分/昵称
- 账号接口显式返回 `success:false` 时按业务错误处理，不再写入空账号缓存
- 签到响应缺少 `success` 且无任何结果字段时按业务错误处理，避免误判签到成功；`401/403/429` 优先按鉴权/风控/限流分类，不再被「已签到」文案误判
- 401/403/429 与 Cloudflare 网页校验、空 JSON 等错误处理回归测试补齐
- 负收益（赌狗扣分）通知文案改为「积分变化」，成功/失败通知分类与文案回归验证
- 「立即签到一次」后台结果轮询改用状态签名（记录数+首条时间+今日签到态），记录达到上限后仍能正确刷新并弹出结果提示
- 新增审计回归测试；`registry.json` 包大小与 SHA256 同步更新

### 2026-12-28（宿主 v1.0.15 联动审查与安全修复）

- 统一将五个插件的 SDK 依赖对齐宿主 `v1.0.15`，修复共享 vendor SDK 旧快照/下划线文件名导致的实际编译失效。
- TorrentTransfer 1.0.30：对齐 v1.0.15 HostClient 与下载器转种桥。
- MeowMsg 1.0.26：对齐 v1.0.15 事件、通知与 iframe 桥接协议。
- IYUUAutoSeed 1.0.31：移除宿主 `SiteSummary` 不存在的限流字段依赖；加强 Cookie 域边界与重定向安全。
- SubscribeAssistantEnhanced 0.9.21：补齐 v1.0.15 订阅桥兼容层，并禁止运行态通过宿主已连接时的旧本机 REST 回退绕过 UDS 能力边界。
- HDHavenSignIn 1.2.2：完成 v1.0.15 配置、通知、代理与 hybrid iframe 契约复核。
- 五个插件均通过 `go test -mod=mod -count=1 ./...` 与 `go vet -mod=mod ./...`；重新构建 Linux amd64 安装包并同步 `registry.json` 校验值。

### 2026-12-28（三插件上游 V3 核心逻辑对齐）

- TorrentTransfer 1.0.32：对齐 V3，目标任务始终先暂停，校验完成后才自动开始；`skipverify` 仅对 qBittorrent 生效；空标签转移不再被 include-label 过滤错误拦截；单侧路径映射为空时保留原保存路径，不再错误中止整轮。
- IYUUAutoSeed 1.0.32：对齐上游 v2.37，IYUU 查询批次固定为 50；时间戳过期业务响应刷新 timestamp 并限次重试；保留已有模板取种、失败缓存与站点限流逻辑。
- SubscribeAssistantEnhanced 0.9.22：按实际上游 `SubscribeAssistantEnhanced_v0.8.2` tag 源码（源码版本 0.6.14）复核生命周期、洗版、待定/暂停、完结守卫与保存路径；不把发布页与 tag 不一致的功能臆加。
- 三个插件 hybrid iframe UI 修复：hash 深链响应、取消失败提示、状态低频刷新。
- 宿主正式 v1.0.15 去重审查未发现尚未修复且阻断三插件的宿主缺陷，本轮不提交 GitHub Issue。

### 2026-12-28（三插件第二轮深度 V3 对比）

- TorrentTransfer 1.0.33：补齐上游 torrent 文件处理，安全解析 bencode；原种缺 announce 时从同 hash `.fastresume` 恢复 tracker，并生成 announce-list；新增 10 MiB/深度/重复键/尾部数据安全校验与回归测试。
- IYUUAutoSeed 1.0.33：全面复核上游 v2.45/v2.37 流程，确认批次 50、站点限流、模板取种、失败缓存、校验/死辅种逻辑已对齐；补强 timestamp 过期业务响应的刷新重试回归测试。
- SubscribeAssistantEnhanced 0.9.23：对照实际 `SubscribeAssistantEnhanced_v0.8.2` tag（源码版本 0.6.14）及 V3 测试，修复非 `themoviedb` 媒体源残留 TMDBID 误触 TMDB 查询；其余生命周期/洗版/完结守卫/下载清理逻辑未发现确定差异。
- 三插件 Windows 原生测试与 vet、Linux amd64 无 CGO 构建均通过；宿主正式 v1.0.15 仍无符合条件的未修复缺陷，本轮不提交 Issue。

### 2026-12-28（HDHavenSignIn 1.2.0：宿主联动审计修复 + 统计页铺满可用高度）

- 统计页按宿主 `--mp-panel-available-height` token 自动铺满可用视口高度，行内卡片自适应拉伸；宿主窗口变化时随主题 token 推送重新计算；窄屏仍按内容滚动
- 修复插件状态持久化竞态：`flush` 与 `clearHistory` 共用 `ioMu` 串行化，避免在途旧快照覆盖清空/新记录
- 修复跨天遗留重试状态未清理（启动、检查任务时自动清理）与清空 Cookie 后重试仍写失败记录的问题
- 修复 200 HTML 校验页被误判为非 JSON 响应：签到/账号接口统一识别为 Cloudflare/网页校验错误并给出代理提示；空 JSON 响应明确报错
- 「立即签到一次」保存后前端自动轮询刷新签到结果；已配置 Cookie 但未刷新账号时的文案优化
- 内置回退清单补齐 SidebarNav / CronJobs / Resources 并与 `manifest.yaml` 对齐；日志字段避开宿主脱敏关键字
- 新增 `audit_test.go` 回归测试；`registry.json` 包大小与 SHA256 同步更新

### 2026-12-28（HDHavenSignIn 1.1.1：数据统计页单屏布局）

- 数据统计页改为单屏仪表盘：顶部 6 个指标卡一行；日历（7 列）与收益柱状图（5 列）并排；模式/触发合并卡片与月度统计并排
- 压缩卡片内边距、日历格子高度（30px）与表格字号/列数（模式去掉「签到天数」、月度去掉「成功次数」）；980×800 下整页高度约 646px，无需纵向滚动
- 窄屏（≤860px / ≤520px）自动回退为纵向堆叠
- `registry.json` 包大小与 SHA256 同步更新

### 2026-12-28（HDHavenSignIn 1.1.0：新增数据统计页）

- 新增数据统计聚合（`stats.go`）：累计签到天数、当前/最长连续签到、签到成功率、累计积分收益、平均每次收益、失败/重试次数、首末签到日期
- 新增近 30 天签到日历（已签到/失败/漏签/无数据）、近 30 天积分收益柱状图（支持赌狗负收益）、签到模式（普通/赌狗）分布、触发方式（定时/手动/重试）占比、月度统计表
- iframe 新增「数据统计」页签（配置 / 运行记录 / 数据统计），适配亮/暗主题与窄屏
- 新增 `stats_test.go` 覆盖连续签到、成功率、日历状态、模式/触发/月度聚合、负收益与空数据
- `registry.json` 包大小与 SHA256 同步更新

### 2026-12-28（新增 HDHavenSignIn 1.0.0）

- 新增 `HDHavenSignIn` 栖影自动签到插件：Cookie 鉴权（`hdh_session`）、普通/赌狗签到、失败重试队列、结果通知、账号信息与签到/运行记录展示
- 定时任务：`HDHavenSignInJob`（跟随配置 cron，默认 `30 8 * * *`）与 `HDHavenSignInRetryJob`（`*/10 * * * *` 重试检查）
- 经宿主 `net/fetch` 代发并附加 `sec-ch-ua` / `sec-fetch-*` 等请求头，支持 `use_proxy` 复用宿主全局代理通过 Cloudflare
- 新增 hybrid iframe 配置页（配置 + 运行记录页签、账号卡片、KPI、签到/运行记录表），适配宿主亮/暗主题令牌
- `registry.json` 新增条目并同步包大小与 SHA256

### 2026-12-27（夜间：日志补齐 + 权限声明核对）

- 4 个插件补齐运行日志埋点（`pluginsdk.LogInfo/LogWarn`）：TorrentTransfer（初始化/配置保存/定时任务/转移轮次/待跟踪队列/逐条结果/清空）、IYUUAutoSeed（初始化/配置保存/定时任务/辅种轮次/待校验队列/逐条结果）、SubscribeAssistantEnhanced（初始化/停止/配置保存/各巡检任务/审计记录/事件）、LibraryScraper（初始化/配置保存/扫描/刮削轮次/逐条目标）
- MeowMsg 补充动作请求与代理请求日志
- 版本升级：LibraryScraper 3.1.3、TorrentTransfer 1.0.29、MeowMsg 1.0.25、IYUUAutoSeed 1.0.30、SubscribeAssistantEnhanced 0.9.20；`registry.json` 包大小与 SHA256 已同步
- 核对 5 个插件 manifest 权限声明与实际 HostClient 调用：均覆盖所需权限（`downloader:read/write`、`site:read/fetch`、`metadata:read`、`media:recognize`、`site:read`、`storage:read/delete`、`transfer:read/write`、`subscribe:read/write`、`notify:send/read`、`config:read/write`、`kv:read/write`、`ui:esm`）

### 2026-12-27

- 移除废弃的 `subscribe-assistant-enhanced` 0.1.0 旧目录与 `registry.json` 条目
- 仓库当前保留 5 个有效插件：LibraryScraper 3.1.3、TorrentTransfer 1.0.29、MeowMsg 1.0.25、IYUUAutoSeed 1.0.30、SubscribeAssistantEnhanced 0.9.20

### 2026-12-27（MeoW 1.0.24 / TT 1.0.28 / IYUU 1.0.29）

- MeoW：移除系统代理配置 `use_proxy` 及请求代理字段；修复 iframe 保存隐藏字段、多选下拉、数字校验、主题对比度与 resize
- TorrentTransfer：修复下拉搜索框、卡片行高对齐、主题令牌与系统主题适配；运行记录拆分为独立页签
- IYUUAutoSeed：运行记录拆分为独立页签；补充站点限流与分页相关测试

### 2026-12-26（IYUUAutoSeed 1.0.6）

- 新增 `IYUUAutoSeed` IYUU 自动辅种插件（Go 移植版）
- 对齐上游 V3 逻辑：重检队列与每 3 分钟校验检查、统计口径、200 条分批查询、`sid_sha1` 过期重试、源种子失败缓存跳过
- 支持特殊下载链接：M-Team API、Monika RSS key、GPW 详情页、hdchina/hdsky/hdcity/totheglory 详情页抓取
- 修复 bencode 解析越界/递归深度、CookieCloud 域名匹配方向、qB 添加结果判定、TR RPC 参数校验等问题
- 增加单元测试并更新 `registry.json` 包大小与 SHA256

### 2026-12-26（LibraryScraper）

- 新增 `LibraryScraper` 媒体库刮削插件
- 补齐配置页、动作接口、NFO 识别、路径类型识别、排除路径和 `.trickplay` 跳过
- 接入 Neo 本地媒体刮削接口，修正插件作者归属为 `DONG-Web-G`
- 增加 GitHub 插件源索引和 Linux amd64 安装归档

### 2026-12-26（MeoW 1.0.16 / 1.0.1）

- MeoW 1.0.16：兼容 `subscribe.added`、`subscribe.complete` 事件，兼容订阅/下载事件字段别名，卡片新增「种子」「站点」字段
- MeoW 1.0.1：按上游 2.13.0 裁剪，移除每日统计报告/定时任务、宿主渠道回退、工作流/MCP/导出入口、去重等；保留推送、富文本模板、HTTPS 图片、消息类型过滤、历史统计与 413 分档降级
- 修正 `registry.json` 权限声明，三个插件均可从最新索引正常安装
