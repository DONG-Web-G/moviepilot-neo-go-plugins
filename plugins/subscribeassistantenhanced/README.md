# 订阅助手（增强版）（SubscribeAssistantEnhanced）

MoviePilot Neo binary 插件，版本 `0.9.36`。

Go 移植自 `InfinityPacer/MoviePilot-Plugins` V3 0.8.2（原作者 InfinityPacer），在 Neo SDK 上实现订阅全生命周期管理。

### 0.9.36 主题状态规范化补充

- `applyTheme` 将宿主 `d.theme` 规范为 `light`/`dark`（未知/auto 回退系统色偏），同步设置 `data-host-theme` 并置 `themeApplied = true`，避免后续系统色偏回调覆盖宿主主题；`--accent2` 缺省回退引用宿主 `--accent-hover` 使渐变/强调色跟随自定义主题。既有手机窄屏媒体查询保持不变。

### 0.9.35 第三轮终极联动审查更新（宿主 main c89204b）

- **对齐最新宿主 `SubscribeItem.Season` 语义**：宿主已通过 `EffectiveSubscribeSeasonPtr` 输出有效季号（显式 S00/特别篇为 `&0`，未显式指定季号为 `&1`，电影为 `nil`）；插件原样保留 `&0`，不再把显式特别篇错误归一为 S1。
- **删种全路径接入代际校验（`downloader.delete_guard.v1`）**：`HostAPI.DeleteTorrent` 增加 `addedOn` 参数；`TorrentTask` 新增 `AddedOn`，删种优先使用调用方快照 `added_on` / 任务记录，缺失时实时重查下载器快照，仍缺失正数 `added_on` 时拒绝 hash-only 删除并 WARN（覆盖超时巡检、下载清理、跳过删除等全部路径），测试桩与回归用例同步。
- **Init 配置回写迁移 CAS**：一次性开关复位/配置规范化回写由无条件 `ConfigSave` 改为 `persistConfigMap`（`ConfigGetWithRevision` + `ConfigSaveIfMatch`，合并宿主最新配置、保留未知键、412 重试），测试宿主桥补齐修订头与 `If-Match` 校验。
- 复核 NetFetch、事件/钩子、通知回执、前端 Bridge v2 与后端路由/配置字段一致；上游核心逻辑未改动。

### 上游核心逻辑对齐与 Neo Phase 3 同步钩子（版本仍为 0.9.32）

本轮以 InfinityPacer V3 **0.8.2**（`plugin_version = "0.8.2"`）为主基准复核全部子模块，并用 CineCircuit `0.9.5`（manifest 描述明确其业务包移植自 InfinityPacer **v0.8.1**，早于 0.8.2 的洗版保存路径与快照迁移增强）交叉验证谱系与补丁：

- **接入宿主 v1.0.15+ 已内置的 Phase 3 同步钩子**（宿主默认单插件 3s 超时、锁外执行；钩子内部共用 2.4s 预算并 fail-open）：
  - `subscribe.episodes_refresh`：`volatility.record`（F）先采样刷新当前总集数，再执行 `SiteEpisodesRefreshHandler` 的 6h/24h 站点扩集租约状态机，通过 `Override` 交还宿主写回而不直写订阅表；钩子生效后元数据巡检的旧直写兜底自动让位。
  - `resource.selection`：按上游顺序执行洗版下载串行控制（整部全挡 / 分集按集挡、待定集未知保守全挡）→ 识别增强与空池软拦截恢复 → 近期删除指纹过滤，并持久化站点证据快照；钩子生效后轮询用决策轮次近似采样的路径让位。
  - `resource.submit`：自动订阅提交前按真实 `info_hash` 二次校验删除指纹并取消提交；手动指定（无 `SubscribeID`）不拦截（对齐 `user_specified` 豁免）。
  - `resource.download`：正式下载前写入无 hash 下载待定（10 分钟未确认 hash 宽限老化），在 `DownloadAdded` 空窗期即被完成守卫与串行判定感知；在下载器提交前执行 Stage 1 清源事务。
  - `transfer.intercept`：在新文件落盘**之前**按快照与显式集数消费旧目标清理并删除旧媒体文件，替代原先在 `transfer.complete` 之后才删目标文件的不安全时机。
- **修复的真实逻辑失真/宿主桥适配缺陷**：
  - 种子完成态误判：宿主快照已给出 `completed=false`（含 99.99% 钳位保护与明确未完成 `raw_state` 优先）时，插件原先仍用旧 `completion_on`/`seeding_time` 或 `progress >= 0.9999` 反向判为完成并移出监控；现优先信任宿主 `completed`/`queue_waiting` 布尔值，回退路径严格 `downloaded >= target_size`（100%）。排除标签恢复上游精确大小写匹配。
  - Stage 2 二次按 ID 删除已删历史记录：宿主 `DeleteTransferHistory` 在 Stage 1 已删除历史行，Stage 2 再按同 ID 调用必得 404 并无限恢复重试；现生产桥改走 `/host/v1/storage/delete-file`（`MPClient.DeleteMediaFile`）按快照 `Dest`/`StrmPath` 路径受控删除、文件已不存在（404）幂等成功，失败子集按上游口径收窄目标集后原子恢复。
  - 完结信号/范围/媒体工具：E 信号 `status` 分支仅在 `tmdb_info` 存在（`TMDBFound`）时读取；`scope_future_episodes` 支持第 0 集已播基线；`unknown_tail_episode_count`/`episode_candidates_after`/`first_scope_episode_air_date` 对缺 `season_number` 的集按上游 `None` 通配季号；`check_observation` 总集数严格取 `evidence.scope_total or signal.scope_total`（不回退 `sub.total_episode` 伪造增集释放）；守卫优先级 2 按完整高置信信号比较；暂停无插件暂停记录时 `resume` 不变更宿主状态。
  - 无下载策略与洗版顺序：无下载动作先取首个后缀匹配项再校验合法性（首项非法返回 nil）；分集转全集恢复上游「先登记完成快照（失败即中止）→ 归档历史 → 原地更新」顺序；回填统计按 `episode_priority` 缺键口径。暂停补搜定时器回调校验指针身份与代际，旧回调不执行也不清除新调度（吸收 CineCircuit `pause/probe.py` 修复）。
  - 识别增强：目标 `tmdb_id`/`douban_id` 仅取规范主身份（非 TMDB 订阅残留 `tmdbid` 与辅助 `doubanid` 不再触发跨源硬否决或误放行）；TV 目标季为 nil 时不虚构默认 S1；全集洗版范围置信度依赖 TMDB 主身份与非空分集；`candidate_same_identity` 的 `risk` 默认 `none`；`user_allow` 文案与 `_candidate_text` 不裁剪首尾空格对齐上游；弱别名长度改按 rune 计算；二次识别上下文超时/取消不写负缓存。
  - 站点证据分类：`classifySiteCandidates` 对带元数据候选补齐季冲突（`multi_season`/`season_missing`/`season_conflict`）、可选身份冲突（`identity_conflict`）、`site_total` 取显式总集数、`complete_hint` 只查上游标题正则、冲突优先选 `strict` 层级（与 `classify_site_contexts` 500 例随机差分一致）。
- **保留的 Neo 有意演进/宿主适配（不回退）**：
  - MP-Go 待定采用 R/N 保活 + `total_episode` 锁定 + `[待定]` 备注而非 DB `P`（`MP-Go 核心会跳过 DB state="P" 的订阅`，见 `lifecycle.go` 头部与 README 既有说明）；对应暂停补搜总开关关闭时不自动恢复（既有 `TestAuditDownloadResumeHonorsPauseSwitch` 保护）、`Unindexed` 低集数兜底待定均保留。
  - `H&R` 默认排除标签不按 `&` 拆分（上游 `_init_modules` 将 `"H&R"` 替换为 `"H,R"` 会拆成单字母标签，Neo 保留完整标签更安全）；9 类通知 `MType` 沿用宿主归一化分类 `订阅`/`资源下载`/`整理入库`（上游统一用 `NotificationType.Subscribe`，宿主通知开关按这些分类过滤，已有 `TestRound6NoticeTypesDeclaredAndForwardedToHost` 覆盖）；数值配置最小值钳位（防止 0 天超时立即触发破坏性动作）与多版本 `version_id` 受控回滚保护保留。
  - 宿主桥脱敏限制：`resource.selection`/`resource.submit` 钩子载荷按宿主安全契约剥离 `Enclosure`/`PageURL`/`Cookie`，故同步钩子内删除指纹主要按真实 `info_hash` 匹配；无 hash 的链接子串/资源身份匹配仍由本地下载历史与任务记录补全路径承担。

### 0.9.30 宿主 v1.0.17 / 最新 main 审计修复

- **动作超时**：`manifest.yaml` 新增 `action_routes`（全部 `admin`）：`/run` 600s、`/meta-check` / `/download-check` / `/best-version-check` / `/verify-check` / `/reset-pending` / `/reset-tasks` 180s、`/common-check` / `/backfill` / `/config` 300s，与 `ui/index.html` 客户端超时对齐。修复此前 5 个运维动作（以及待定/任务重置、配置保存）只能走宿主默认 60s、被直接截断的问题；`/run` 与 `/backfill` 原本命中宿主内置 10m 白名单，现同时显式声明。
- **洗版 Cron 校验**：`best_version_cron` 改为与宿主一致的严格 5 段 Vixie 校验。空值仍表示不注册洗版任务；非法值回退到当前有效值（或默认 `0 15 * * *`），记录 `invalid_best_version_cron` 配置告警并持久化修正；`BuildCronJobs` 不再输出非法表达式，避免 v1.0.17 在 Init/热更新时因 `validateCronJobs` 拒绝启动或拒绝保存。
- **订阅媒体识别**：`FetchMediaInfo` 优先按 `media_source/media_id` 调宿主 `ConvertMediaIdentity`（携带显式季号，支持动态 `media_source`）；非 TMDB 主身份不再使用订阅上遗留的 `tmdbid` 跨源猜测。转换能力不可用或未命中时保留名称匹配与豆瓣兜底；`GetTMDBMetadata` 回退消费结构化 `ReleaseDate`/`Seasons`，剧集回退 `FirstAirDate`。404/明确未命中按无结果处理；503、真实 5xx、超时、连接失败返回错误；v1.0.17 的“500 + 明确未找到文本”与豆瓣“200 + Error”仍按未命中处理。
- **分集查询**：未配置插件 TMDB Key 时，`FetchTMDBEpisodes` 回退宿主 `GetTMDBTVEpisodesWithOptions`（v1.0.17 支持 `episode_group`）；配置 Key 时仍优先直连 TMDB 以保留 `episode_type`（`mid_season`/`finale`）。宿主逐集 DTO 不含 `episode_type`（以及 `TMDBMetadataResponse` 不含 `Status`/`NextEpisodeToAir`/`LastEpisodeToAir`，已提交宿主 Issue [#570](https://github.com/4Nest/moviepilot-neo-go/issues/570)），走宿主回退时这些信号为空，依赖这些信号的用户可在“兼容连接设置”配置插件 TMDB Key 继续使用直连路径。
- **识别增强**：`RecognizeTitle` 消费 `Recognized/MediaSource/MediaID/Degraded/ErrorCode`。`Degraded=true` 返回可识别的降级错误，识别增强按 `failed` fail-open 处理且**不写入二次识别缓存**（下次评估会重试），不再把瞬时故障缓存成“无结果”或误用本地解析标题；确认无匹配时不返回本地解析标题；其他识别失败与确认无匹配仍按上游语义缓存。未宣告 `media.recognize.identity.v1` 的旧宿主保持原语义。
- **下载事件与历史**：`download.added` 以 `torrent_title` 作为种子名（`title` 仅作媒体标题/回退），`download_episodes` 缺失时依次按种子名、媒体标题解析集数；缺失 `subscribe_id` 时按 `media_source/media_id`（或 `tmdbid`）匹配唯一订阅，歧义时不猜测并回退轮询。`DownloadHistoryRow` 透传宿主 #537 的 `media_source/media_id`，优先按规范身份匹配订阅（非 TMDB 历史记录不再用 TMDBID 跨源匹配），保留 TMDBID/标题回退。宿主 #564 的种子 trackers 列表与 #565 的 `genre_ids` 三态当前不被本插件消费（本插件只读 tracker 响应关键字，不使用种子 tracker URL 或题材 ID）。
- **一次性任务收敛**：`onlyonce`/`reset_task`/`backfill_best_version_now` 在 Init 内复位并持久化；宿主随后补发的收敛 Init 不会取消或重复执行一次性任务。一次性全量巡检仅在插件 `Stop` 与 `plugin.data.reset`（宿主随后会终止并重启插件进程）时取消，避免重置窗口内与订阅状态恢复相互干扰（新增回归测试）。
- **协议核对**：通知 `MType`（`订阅`/`资源下载`/`整理入库`）均为宿主 #535 归一化分类；Bridge v2 的 nonce/MessagePort/unload/theme 握手完整；NetFetch 仅使用 GET，8MiB 超限按真实故障处理。

### 0.9.29 待定解锁失败补偿

- `clearPendingActive` 在宿主解锁失败时恢复清除前的本地待定快照并返回错误，等待下一轮重试；避免本地已变成 R，而宿主仍保留 `total_episode` 锁定与 `[待定]` 备注。
- 更新混合补丁回归测试：受保护字段回退失败必须明确报错，同时保留宿主已生效的白名单字段。

### 0.9.28 宿主契约与逻辑审计修复

- 完成源码、上游 V3 与宿主 main 契约审计；修复状态持久化、能力探测、错误处理与下一版本兼容问题，保持原有业务逻辑不变。

## 功能

- 多场景管理订阅：订阅待定、自动暂停、暂停低频补搜、无下载处理
- 下载超时 / Tracker 异常 / 手动删种与补搜、跳过近期删除
- 自动洗版与分集转全集
- 整理记录两阶段清理
- 完结守卫多信号引擎、站点集数探测、完成前观察
- 完成后增集自动纠错（按 TMDB 新增集数自动重建订阅）
- 识别增强，以及远程切换订阅状态
- 自定义通知类型：待定、暂停/恢复、无下载、洗版、下载异常、清理、完成前观察/纠错、识别增强、维护巡检
- 命令 `/subscribe_toggle <订阅ID或名称>` 切换订阅状态
- 事件与 hooks：订阅事件、下载事件、`message.action`、`plugin.action`、`plugin.data.reset`、`subscribe.completion_check`、`subscribe.episodes_refresh`、`resource.selection`、`resource.submit`、`resource.download`、`transfer.intercept`
- 定时任务：
  - `meta_check`（`0 */3 * * *`）元数据检查
  - `download`（`*/10 * * * *`）下载任务检查
  - `common_check`（`*/30 * * * *`）通用巡检
  - `best_version`（`0 15 * * *`）洗版订阅检查
  - `verify`（`0 */12 * * *`）自动纠错
- 配置界面：`ui.mode: hybrid`（`mount_protocol: iframe`），支持 `#history` 定位与宿主主题令牌

## 权限

`kv:read`、`kv:write`、`config:read`、`config:write`、`metadata:read`、`net:fetch`、`downloader:read`、`downloader:write`、`mediaserver:read`、`transfer:read`、`transfer:write`、`subscribe:read`、`subscribe:write`、`media:recognize`、`site:read`、`notify:send`、`storage:read`、`storage:delete`、`ui:esm`

最低宿主：Neo `1.0.16+`（`net:fetch` 权限自 v1.0.16 起可用；`metadata:read` 仅用于 TMDB 元数据）。`1.0.16` 缺少身份转换/识别信号能力时自动降级为名称匹配与旧识别语义；完整能力（`ConvertMediaIdentity`、`media.recognize.identity.v1`、`episode_group`、结构化 `ReleaseDate`）需 `1.0.17+`，建议实际部署使用 `1.0.17+`。

## 动作接口

| 动作 | 说明 |
| --- | --- |
| `/summary` | 订阅概览 |
| `/state` | 状态查询 |
| `/run` | 执行一轮维护任务 |
| `/meta-check` | 元数据检查 |
| `/download-check` | 下载任务检查 |
| `/common-check` | 通用巡检 |
| `/best-version-check` | 洗版订阅检查 |
| `/verify-check` | 自动纠错检查 |
| `/backfill` | 洗版回填 |
| `/reset-pending` | 重置待定状态 |
| `/reset-tasks` | 重置任务状态 |
| `/toggle` | 切换订阅状态 |
| `/clear` | 清空记录 |
| `/config` | 读取 / 保存配置 |

动作超时以 `manifest.yaml` 的 `action_routes` 为准（均为 `admin`）：`/run` 600s、`/meta-check` / `/download-check` / `/best-version-check` / `/verify-check` / `/reset-pending` / `/reset-tasks` 180s、`/common-check` / `/backfill` / `/config` 300s，其余动作沿用宿主默认 60s。

## 目录

```text
plugins/subscribeassistantenhanced/
├── manifest.yaml
├── main.go
├── internal/webui/        webui 辅助
├── ui/index.html          hybrid 配置页
├── subscribeassistantenhanced        Linux amd64 二进制
└── subscribeassistantenhanced-linux-amd64.tar.gz
```

## 说明

> 旧版 `subscribe-assistant-enhanced`（0.1.0）已废弃，请使用本插件（ID：`SubscribeAssistantEnhanced`）。

- 0.9.25：修复设置页所有嵌入式下拉/多选（巡检周期、清理范围/场景、无下载策略、暂停补搜场景、补搜间隔、洗版类型、完结守卫模式、识别增强模式/通知/二次识别）的选项标签错误；现统一显示完整中文标签与已选摘要，不再出现单字符标签或原始英文值。
- 0.9.26：适配宿主 v1.0.16 联动契约：清单新增 `net:fetch`（自定义 TMDB 代发）并将最低宿主提升到 `1.0.16`；`ListAllSubscribes` 优先通过宿主 `include_inactive=true` 获取暂停/待定订阅；整理历史 Stage 2 显式传 `delete_strm=true`；iframe 配置页支持宿主 `mp_bridge_nonce` 桥接握手。
- 0.9.27：适配宿主 Bridge v2（#501 / PR #511）：`ui/index.html` 按 URL hash 的 `mp_bridge_nonce` 自动协商——有 nonce 时以 `version: 2` + `MessagePort` 专属端口握手并监听 `pagehide` 发送 `unload`，无 nonce 时保持 v1/window 通道，兼容 `v1.0.16` 与 main；无需提高 `min_core_version`。

### 下一版本（宿主 main `94a9913`，v1.0.18 预期）审计与适配

- **iframe 首屏高度修复**：修复 Bridge v2 握手门禁下初始 `resize` 早于 `ready` 被宿主丢弃、随后被 2 秒同高度节流延迟到约 2–3 秒后才展开的问题（首屏只显示宿主默认高度）。现在高度上报函数在 `readySent` 前直接返回，`sendReadyToHost` 在 v2/窗口两条握手路径成功后均重置 `lastSentHeight`/`lastSentAt` 并立即用 `setTimeout` 补发真实高度；补 `ui_bridge_ready_test.go` 回归测试。
> 本轮保持 `min_core_version`、权限与依赖不变，发布版本升至 `0.9.32`；旧宿主（v1.0.17）下新字段缺失时保持原有行为。

- **#570 宿主 TMDB 元数据（E/I 完结信号无需插件 TMDB Key）**：`mediaInfoFromHostTMDB` 优先读取结构化 `Status` / `NextEpisodeToAir` / `LastEpisodeToAir`（并映射 `EpisodeType` 到插件 `TMDBEpisode`）；旧宿主结构化字段为空时回退 `Raw["status"]` 与 `Raw` 中的 `next_episode_to_air`/`last_episode_to_air`；`fetchTMDBEpisodesFromHost` 同步映射逐集 `episode_type`，使 `E:ended`、`E:finale`、`I:last_ep_beyond` 等信号在 host-only 路径（未配置插件 TMDB Key 或直连失败）同样可得。直连 TMDB 仍优先，宿主为回退来源。
- **#562 `download.added` 标题回退**：解析 `title_is_fallback`。为 `true` 时 `title` 仅作为回退资源名，不再当作干净媒体标题：种子任务标题/清理沿用 `torrent_title` 语义；下载历史匹配按候选优先级 `torrent_title` → 干净媒体标题（`title_year` 去括号年份/`original_name`）→ 回退资源名进行，其中回退资源名只匹配历史 `TorrentName` 并标注来源（日志 `matched_by=title_fallback`），不会按历史 `Title` 误配；旧宿主无该字段时完全保持旧逻辑。
- **#568 整理历史与 `transfer.complete` 上下文**：`TransferHistoryEntry` 映射 `media_source`/`media_id`/`episode_group`；Stage 1 历史匹配优先按订阅/历史显式身份（跨来源仅在有 TMDBID 桥接时确认，冲突不做不可逆删除）并校验剧集组，同时支持宿主 `Season` 季范围文本（如 `S01-S03`）；清理快照新增原始订阅主身份与剧集组；Stage 2 优先按 `transfer.complete` 的 `media_source`/`media_id`/`episode_group` 匹配快照（同媒体不同剧集组不串消费），并支持 `tmdb_id` 缺失时按规范身份解析唯一订阅（同时校验季号/剧集组）。旧宿主空值回退原 TMDBID/标题路径。
- **#563 Init `reason`**：`InitRequest.Reason == config_convergence` 时只应用配置、重建运行态并返回准确 `Enabled`/`CronJobs`：跳过一次性开关（`onlyonce`/`reset_task`/`backfill_best_version_now`）消费、`ConfigSave`、历史迁移、站点租约清理与定时器 `StopAll`，不取消同轮 `user_save` 已安排的一次性巡检；非收敛 reason 与旧宿主空 reason 保持原语义。
- **#569 Init 锁/30s 预算审计**：`Init` 不获取长动作锁 `runMu`；`reset_task`/`backfill_best_version_now` 改为**始终后台执行**（不再在 Init 内同步执行或等待 `runMu`；同轮一次性全量巡检会等待其完成后再执行，保持先后顺序），Init 立即返回；空配置回退的 `host.ConfigGet` 移出 `p.mu` 并施加 10s 有界超时；`p.timers.StopAll()` 与 `startWatcherLoop()` 均为短内存锁/非阻塞启动。收敛 Init 仅剩配置解析 + ≤2s 能力探测（若触发）+ 短锁与秒级监听重建，预算远低于 30s。新增并发 Init 快速返回与后台补齐测试。
- **测试**：新增 `v1018_audit_test.go`（宿主 TMDB 结构化字段/旧宿主 Raw 回退/直连失败回退、`title_is_fallback` 历史匹配语义、TransferHistory 上下文与 Stage1/Stage2/归属解析、reason-aware 收敛与一次性消费、Init 不等待 `runMu`）；既有 v1.0.17 回归测试保持通过。
