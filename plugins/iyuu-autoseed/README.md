# IYUU自动辅种（IYUUAutoSeed）

MoviePilot Neo binary 插件，版本 `1.0.55`。

对接 `2025.iyuu.cn` API，自动查询下载器中已完成种子的可辅站点并执行跨站辅种。

### 1.0.55 宿主取种通用域名守卫（防止新增站点重演 M-Team 403）

- 新增 `hostTorrentDownloadURLArg`：仅当 download_url 主机与站点 Web 主机一致（或无主机相对路径）时传相对路径；同站 API/CDN 子域链接保留绝对 URL 交宿主按可信 API 基址/同站规则校验；跨站绝对链接不传；M-Team 且有效 torrent_id 时固定不传 download_url。
- API 换票（无占位符模板 `getAPIEnclosure` / `download-link` 模板 `getTokenEnclosure`）得到的链接在宿主取种时优先只传 `torrent_id`，失败再回退绝对 URL，避免新接入的 API 型站点被相对化后误拼到 Web 主域。
- 新增主机判定矩阵与「TorrentID 优先 + 绝对 URL 回退」回归测试。

### 1.0.54 修复 M-Team 候选经由宿主取种时报 HTTP 403

- 根因：M-Team `genDlToken` 返回的一次性链接（`/api/rss/dlv2`）会 302 跳转到独立 CDN 域名（如 `fr1.halomt.com`）。`fetchOneURL` 把该 dlv2 链接作为 `download_url` 与 `torrent_id` 一起传给宿主 `FetchSiteTorrent`，宿主因路径不是 `/torrent/genDlToken` 跳过 MTorrent 换票分支，按通用站点逻辑把相对路径解析到 Web 域 `kp.m-team.cc/api/...`，被 nginx 拒绝返回 403（日志显示「站点拒绝种子下载请求 (HTTP 403)」）；直连通道按安全策略拒绝跨站重定向也无法兜底。
- 修复：M-Team 候选只传 `torrent_id`、不传 `download_url`，并优先走宿主 `FetchSiteTorrent`（宿主 MTorrent 分支负责换票并跟随 CDN 重定向，跨站自动剥离鉴权头）。
- 新增 `TestMTeamFetchOneURLRoutesToHostWithTorrentIDOnly` 回归测试。

### 1.0.53 候选级失效缓存，避免反复请求已失效候选

- 详情页明确提示「种子不存在 / 已删除 / 错误页」时，为该候选（`源 info_hash|IYUU 站点 ID|torrent_id`）记录 7 天失效缓存并持久化到 KV `reseed_dead_candidates`，后续轮次直接跳过该候选、不再重复请求站点，失败原因仍保留为「候选种子详情页错误」。
- 新增 `detailUnavailableError` 区分候选确定失效与临时网络错误；仅确定失效进入候选缓存，不影响同一源 hash 在其他站点的辅种；清空插件缓存时一并清除。
- 新增详情页失效错误类型与缓存键/过期时间单测。

### 1.0.52 直连取种同站重定向跟随与详情页失效识别

- **直连种子下载跟随同站重定向**：`fetchTorrentDirect` 之前把 301/302/303/307/308 统一按失败处理（日志「种子下载失败 (HTTP 302)」）。现最多跟随 3 跳同站重定向；仅允许 http/https、禁止内嵌账密、目标主机需与初始主机同站（相等或互为子域）、禁止 HTTPS 降级为明文 HTTP，跨站重定向仍拒绝且不携带 Cookie。
- **详情页错误识别**：IYUU 返回的候选 `torrent_id` 在站点已失效时（如观众/家园），详情页返回 200 的错误/种子不存在页面且无下载链接，原先只记笼统的「未获取到取种链接」。现识别错误页标题与「种子不存在 / 已被删除」等文案，失败原因记为「候选种子详情页错误（种子可能不存在或已删除）」，便于判断是上游候选数据失效。
- 新增 `redirect_detail_audit_test.go` 覆盖同站跟随、跨站拒绝、重定向次数限制与错误页识别。

### 1.0.51 手机端运行记录卡片化适配

- **运行记录页手机适配（≤640px）**：原先 `#hist` 在固定高度 `history-fit` 下 5 列表格（时间/目标站点/种子/InfoHash/状态）受 `word-break: break-all` 挤压逐字竖排。现改为每条记录一张卡片（`data-label` 字段名 + 值），InfoHash 等宽小字号自然折行，状态列主题色胶囊高亮，卡片标题行可折行。
- **页面自然滚动与高度上报**：手机端取消 `html.history-fit` 整页锁定与表内滚动，运行记录随整页纵向滚动；`notifyResize` 在窄屏按内容高度上报。桌面端固定面板高度、表头吸顶、表内滚动保持不变。
- 新增 `ui_mobile_history_test.go` 静态契约测试。

### 1.0.50 浅色主题令牌对齐与手机端顶栏自适配

- **主题适配**：浅色主题 `html[data-theme="light"]` 原硬编码 `#fff/#6450c8/#e3e6ee` 等颜色，会覆盖宿主下发的背景、边框、文字与强调色令牌，导致自定义强调色在浅色模式下不生效；现全部改为 `var(--宿主令牌, 兜底值)` 形式（含 `--accent-fg`、状态色），暗色与 html 背景也引用 `--bg-canvas`。
- **主题状态**：`applyTheme` 规范化 `d.theme` 为 light/dark 并即时置 `themeApplied = true` 与 `data-host-theme`，避免系统色偏跟随逻辑覆盖宿主主题。
- **手机端（≤560px）**：顶部 4 个操作按钮改为 2×2 网格，副标题允许换行不再单行截断，指标卡 2 列自适应、卡片内边距收紧，操作栏显式保留 `[hidden]` 隐藏优先级。

### 1.0.49 适配宿主 #633 修复并更新 #615 代理说明

- **适配 #633（PR #634）**：宿主已修复 qB 含 `.pad` 的 Hybrid 种子快照误报——`has_unwanted_files` 现按剔除 `.pad` 字节的有效总大小计算，无法解析有效总大小/超预算时 Fail-Safe 省略该字段。插件 `hostTorrentFromMap` 改为**仅信任显式 `has_unwanted_files`**，移除 `selected_size < total_size` 字节差推断（避免 raw `total_size` 含 `.pad` 时把完整 Hybrid 种子再次误判为部分勾选），并清理不再使用的 `selected_size` 字段；字段省略时保持未知、不作为排除依据。
- **#615 已修复（PR #629）**：更新 `ErrPolicyBlocked` 处理注释——`UseProxy=true` 且宿主配置有效全局代理时域名目标跳过本地 DNS 预解析；策略拒绝仅对应真实 SSRF/字面私网/非标端口拦截，仍按单次失败节流记录并回退直连一次，不永久禁用后续 NetFetch。
- 更新 `audit_r3_test.go`：覆盖显式 true/false、`.pad` Hybrid 完整种子、`selected_size` 单独存在不推断、字段省略不排除等场景；上游核心逻辑不变。

### 1.0.48 第三轮终极联动审查更新（宿主 main c89204b）

- **接入宿主 #632 文件选择快照**：解析 `selected_size` / `has_unwanted_files`（缺失时按 `selected_size < total_size` 推断），在 qB 源扫描中排除存在未勾选文件的部分勾选/拆包种子，还原上游 2.47 `auto_seed` 的 `total_size != completed` 过滤语义（TR 源不受影响）。
- **NetFetch 策略拒绝误判修复**：宿主 `UseProxy=true` 在 #615/PR #629 合入前仍先本地 DNS 校验，代理场景 DNS/SSRF 拦截返回 403 + policy 头（同时满足 `ErrPolicyBlocked` 与 `ErrForbidden`）；改为优先识别 `ErrPolicyBlocked`，仅节流记录并当次回退直连一次，不再永久禁用后续 NetFetch；真实权限 403/能力缺失仍禁用。
- 复核下载器/站点/通知/UI 契约与上游核心逻辑；`all_files_complete` 因 qB 含 `.pad` Hybrid 种子存在宿主快照误报（已提宿主 Issue #633）未用于就绪判定。

### 上游 `plugins.v2` 2.47 核心对齐说明

- 基准：`jxxghp_MoviePilot-Plugins/plugins.v2/iyuuautoseed` **2.47**（含 `iyuu_helper.py`、`site_limit.py`；非 `plugins/` 下旧 1.9.15）。
- **配置与表单**：`UISchema`、`ui/index.html` 表单项与 `configMap` 同步使用上游键 `downloaders`、`auto_downloader`（单选主辅分离）、`sites`、`site_request_limits`、`dead_seed_clean`、`dead_seed_protect_hours`、`auto_category`；后端同时兼容旧 Neo 键（`host_downloaders`/`separate_downloader`/`host_sites`/`site_rate_limit`/`delete_missing_seeds`/`missing_protect_hours`/`category_reuse`）并双向同步。默认 `notify=false`、`addhosttotag=false`、`reuse_save_path=true`、`labelsafterseed=已整理,辅种`（`cron` 保留 Neo 默认 `23 4 * * *`）。
- **IYUU API 与站点映射**：50 条/批（批次内排序紧凑 JSON + SHA-1 + `sid_sha1` + `timestamp` + `version=8.2.0`），token 头与 60s 超时、时间戳过期刷新重试、无响应 2s 补打、频控 10/20/30s 退避、抖动容忍 2 次、鉴权失败立即中止。`reportExisting` 只上报本机匹配站点子集（空子集改全量），400/429 按 20/40s 退避、失败 300s 冷却，`sid_sha1` 失效重报，首批子集 404 且未出过数据时回退全量清单一次。站点映射依次按域名直配 → 注册域主体 → slug 主体 → nickname → 去分隔符 slug 唯一命中。站点清单拉取失败沿用上次成功缓存。
- **模板驱动下载链接**：替代按固定域名硬编码分支，按 `download-link`、无占位符 API、`rsskey`、`hash/downHash`（downhash API 换凭证）、签名占位符、`passkey`、详情页多候选（xpath 顺序、凭证链接优先、上限 8 条、同站过滤）解析；详情页地址优先 `details_page`。2.47 运行路径不再统一追加 `https=1`，不再无脑给无 passkey 模板追加 `passkey=`。
- **候选与失败策略**：优先精确 `info_hash` 匹配，找不到时保留首个有效重打包种子作为回退（先查目标是否已有该实际 hash）；HTTP 429 立即停止备用链路并设置站点冷却（默认 30s 或按响应解析秒数）。失败判定按状态码与站点可达性缓存：404/410 与确认站点存活后的内容异常按最多 3 次、最短间隔 6 小时退避复验，满 3 次判永久失效（仅 `clearcache` 重置）；429/5xx/401/403/网络传输失败只跳过本轮或触发站点级停手；临时失败缓存 `errSet` 每轮重置，跨轮退避与成功缓存持久化到 KV。支持跨轮熔断（连续 3 轮整站失败后跳过 1/2/4/8 轮）与查重任务按辅种标签补登校验队列。
- **单站取种限频**：严格按上游格式 `站点ID或* 间隔秒(0-86400) 每轮上限(≥1) 24h上限(≥1)`，其中站点 ID 为宿主（本机）站点 ID；间隔未到期也跳过而不原地长等；无规则站点沿用每轮 100 候选上限；配置任一行非法即暂停取种。限频计数独立于 `clearcache`。
- **添加与校验**：始终 `paused=true` 入种；`skip_checking` 仅 qB 传递；复用保存路径时显式关闭 ATM 并在入种后经宿主补设分类；分类复用（`auto_category`）优先原分类否则 `categoryafterseed`。qB `skipverify=true` 且 `auto_start=true` 时保持暂停并入待校验队列，由 `checkRecheck` 对 `progress=0` 任务补发一次 recheck、完成且 `amount_left`/分片核对通过后自动开始；已在运行做种的任务出队。死辅种清理由独立定时任务 `IYUUAutoSeedDeadCleanJob`（复用用户 cron）执行，始终保留数据文件并校验 `added_on` 代际。

### 1.0.45 本轮更新（宿主 main 94a9913 / 下一版本预适配）

- **iframe 首屏高度修复**：修复 Bridge v2 握手门禁下初始 `resize` 早于 `ready` 被宿主丢弃、随后被 2 秒同高度节流延迟到约 2–3 秒后才展开的问题（首屏只显示宿主默认高度）。现在高度上报函数在 `readySent` 前直接返回，`sendReadyToHost` 在 v2/窗口两条握手路径成功后均重置 `lastSentHeight`/`lastSentAt` 并立即用 `setTimeout` 补发真实高度；补 `ui_bridge_ready_test.go` 回归测试。
- **Init 触发原因（#563）**：`Init` 读取 `InitRequest.Reason`。`config_convergence` 轮只应用最新配置并计算 `Enabled`/`SidebarNav`/`CronJobs`，跳过一次性开关消费（不清缓存、不 `ConfigSave`、不启动异步一次性运行），避免宿主补发收敛 Init 时重复运行或重复回写；`startup`/`user_save`/`reload` 仍按原语义消费并复位 `onlyonce`/`clearcache`；旧宿主 `reason == ""` 保留原有逻辑（按配置值消费并回写）。`runReseed` 入口的 `consumeOneShot` 仍保证 iframe/手动 `/run` 路径可消费未处理开关，Init 已消费时为幂等 no-op。
- **Init 锁与 30s 预算（#569）**：`Init` 不获取 `runMu`（辅种长动作锁）与 `recheckMu`（校验检查锁），不等待在途辅种/校验任务；一次性运行由 `runOnceAsync` 在后台排队获取 `runMu`。`Init` 仅执行有界操作（能力探测 3s 超时、启动态 KV 6 次读取、可选 1 次 `ConfigSave` + 4 个缓存 KV 写），`cfgMu`/`persistMu` 只保护配置消费与 KV 落盘临界区：在途辅种主循环不持有它们（`flushCaches` 仅在运行结束时获取 `persistMu`），因此 Init 不等待长任务。启动态 KV（历史/缓存/最近统计/待校验队列）每进程只在全部读取成功后加载一次：热更新/收敛 Init 与在途任务同进程到达时不再用旧 KV 快照覆盖内存中已推进但尚未 `flushCaches` 的状态，也不因 KV 瞬时读取失败而中断热更新；首次读取部分失败时保持未加载标记，下一次 Init 重试（回退旧行为）。新增测试：持 `runMu`/`recheckMu` 时 `Init` 快速返回、一次性运行在锁释放后仅执行一次；在途历史/缓存/统计不被旧 KV 覆盖；KV 瞬时失败后下次 Init 重试加载。
- **#562/#568/#570/#560 核对**：本插件不订阅 `download.added`/`transfer.complete`，不读取整理历史与 TMDB 元数据，故 #562（`title_is_fallback`）、#568（`media_source`/`media_id`/`episode_group`）、#570（TMDB `Status`/`NextEpisodeToAir`/`LastEpisodeToAir`）无引用、无需消费；#560 涉及的快照 `trackers` 不参与站点匹配（目标站点由 IYUU API 返回的站点域名与宿主站点列表匹配），快照 `tracker`/`trackers` 均未读取，无需接入。

### 1.0.43 宿主 v1.0.17 / 最新 main 契约核对

- **onlyonce/clearcache 与宿主第二次收敛 Init**：本插件不使用“3 秒后执行”的 pending 定时器，而是在 `Init` 内同步消费 `onlyonce`/`clearcache`、写回 false 并立即启动异步运行。宿主 v1.0.17 在 `Init` 内插件回写配置后会补发一次收敛 `Init`（只带回写后的最新配置），本插件在该次 `Init` 中两个开关均为 false，不会再次消费、不会重复 `ConfigSave`，也不会重复启动运行；`runReseed` 入口的 `consumeOneShot` 在 Init 已消费时为幂等 no-op，仅保证 iframe/手动 `/run` 路径也能消费未处理的开关。Init 消费持久化失败时不消费开关、不启动运行，保留 `onlyonce`/`clearcache` 供下次 `Init` 或手动运行重试；`saveConfig` 持久化失败时回滚内存配置。
- **动作与 UI 超时**：宿主默认动作预算 60s，`/run` 命中内置 10 分钟白名单。`manifest.action_routes` 显式声明 `/recheck` 600s（与每 3 分钟校验检查 cron 共享 10 分钟预算）、`/diag` 180s（下载器快照 ≤90s + 站点列表 ≤30s）、`/config` 180s（配置保存 + 可选 4 个缓存 KV 写）、`/clear` 120s（2 个 KV 写）；`min_role` 保持 `admin`。iframe 侧 `/recheck` 等待 600s、`/state` 90s（下载器 ≤45s + 站点 ≤30s）、`/config` 180s、`/clear` 120s、`/run` 保持 600s。
- **Cron 校验**：改用宿主 v1.0.17 `pluginsdk.ValidateCronExpr`（标准 5 段 Vixie），与宿主一致支持 `jan..dec` / `sun..sat` 大小写不敏感缩写、`0`/`7` 均为周日、严格步长上界与区间跨度、禁止名称与数字混用；此前插件会接受 `*/60 * * * *` 并拒绝宿主可调度的 `0 2 * * mon`。仍不支持 APScheduler 的 `last`、`?`、`L`、`W` 等非标准语法。
- **trackers（#537/#560）**：本插件按 IYUU API 返回的站点/域名与宿主站点列表匹配，不做基于种子 tracker 的站点识别/过滤；宿主快照的 `trackers []string` 与旧单条 `tracker` 均未被本插件读取（上游 IYUU 同样不使用 tracker）。宿主 main 已由 PR #564 修复 #560（qB 使用 `includeTrackers=true` 返回全量 tracker，旧版 qB 回退单条；TR/rTorrent 原本即全量），本插件既不依赖 v1.0.17 的单条快照，也不依赖 main 的全量快照，故无需接入且行为不变。
- **通知与 Bridge v2**：通知 `MType=站点`（v1.0.17 内置分类）并检查投递回执；iframe 已按 Bridge v2 自动协商（nonce + MessagePort + pagehide unload，保留 v1.0.16 兼容），本轮回归核对未发现协议缺口。
- **NetFetch**：IYUU API 请求使用插件直连 `http.Client`（显式 60 秒超时 + 无响应补打/频控退避），超出宿主 NetFetch 30 秒单次上限且不是站点代发语义，故未迁移；站点取种仍优先走宿主 `SiteFetch`/`FetchSiteTorrent`，仅在宿主不可用时按上游语义直连回退。

### 1.0.42 运行记录一屏内嵌滚动

- 运行记录页按宿主 `--mp-panel-available-height` 约束为一屏，记录表格使用右侧内嵌纵向滚动条并保持表头吸顶；宿主页面不再随记录数量上下滚动。
- 配置页保持内容自适应高度，切换页签时自动重新上报 iframe 高度。

### 1.0.41 BEP-52 v2 摘要与宿主限流回退修复

- BEP-52：纯 v2 种子只返回 SHA-256，不再伪造 v1 SHA-1 摘要；Hybrid 同时返回 v1/v2；拒绝重复键与 `meta version=2` 却缺少 `file tree` 的畸形 info。
- 宿主 `SiteFetch`/`FetchSiteTorrent`/M-Team API 返回 429 或 `ErrRateLimited` 时不再回退直连绕过限流；记录站点冷却并让后续宿主调用与直连回退遵守该冷却。
- 宿主站点预限流器改用 Unix 纳秒记录请求时间，修复按秒截断造成的最小间隔低估、窗口小于最小间隔时丢失最后一条记录，以及仅配置最小间隔时数组无限增长。

### 1.0.40 宿主契约与逻辑审计修复

- 完成源码、上游 V3 与宿主 main 契约审计；修复状态持久化、能力探测、错误处理与下一版本兼容问题，保持原有业务逻辑不变。

## 功能

- 基于宿主 `HostClient` 复用下载器（qBittorrent / Transmission，宿主配置 rTorrent 时一并支持）与站点 Cookie / API Key，无需在插件内重复填写下载器或站点凭据
- 对接新版 `2025.iyuu.cn` API，批量（50 条）查询可辅站点并自动辅种（对齐上游高峰期超时修复）
- 支持跳过校验（`skipverify`）、辅种后自动开始、复用保存路径、站点域名标签
- 支持不辅种标签、不辅种目录（`nopaths`）、最小体积（`size`）
- 支持 CookieCloud 与站点 Passkey（精确 / 子域匹配）
- 2.47 运行路径按 IYUU 下载模板与详情页候选取种（保留 M-Team API 换票、RSS key、downhash 等模板分支与宿主 `FetchSiteTorrent` 代取）
- 对齐上游 2.47 的校验完成检查（`check_recheck`，每 3 分钟一次）、成功缓存 / 每轮临时失败缓存 / 6 小时间隔 3 次退避与永久失效缓存
- 宿主站点限流：读取宿主 v1.0.16+ `SiteSummary` 的 `limit_interval/limit_count/limit_seconds`，在每次站点请求（宿主代发与直连回退）前按窗口/最小间隔等待；宿主 `SiteFetch`/`FetchSiteTorrent` 自身也执行共享限流；与插件「单站取种限频」叠加，较严格者生效
- 分页查询支持；`sid_sha1` 过期自动重试；源种子失败缓存跳过
- IYUU 接口容错：未响应（读超时/连接重置）等待 2 秒补打一次，频控按 10/20/30 秒退避；同一轮抖动累计超过 2 次即中止剩余批次，中止时跳过本轮校验检查
- 定时任务：
  - `IYUUAutoSeedJob`（默认 `23 4 * * *`）定时自动辅种
  - `IYUUAutoSeedRecheckJob`（默认 `*/3 * * * *`）校验完成检查
- 通知：通过宿主 `notify:send` 发送运行结果
- 配置界面：`ui.mode: hybrid`（`mount_protocol: iframe`）
  - 「配置」与「运行记录」为独立页签，支持 `#history` hash 定位
  - 适配宿主亮/暗主题令牌

## 权限

`kv:read`、`kv:write`、`config:read`、`config:write`、`notify:send`、`downloader:read`、`downloader:write`、`site:read`、`site:fetch`、`ui:esm`

## 动作接口

| 动作 | 说明 |
| --- | --- |
| `/run` | 立即执行一轮辅种 |
| `/recheck` | 检查待校验任务 |
| `/config` | 读取 / 保存配置 |
| `/clear` | 清空运行记录 |
| `/diag` | 下载器诊断 |

## 目录

```text
plugins/iyuu-autoseed/
├── manifest.yaml
├── main.go
├── internal/          bencode / cookiecloud / downloader / webui 辅助
├── ui/index.html      hybrid 配置页
├── iyuuautoseed       Linux amd64 二进制
└── iyuu-autoseed-linux-amd64.tar.gz
```

## 来源

基于 `jxxghp/MoviePilot-Plugins` V3 `iyuuautoseed` 逻辑移植（原作者 jxxghp / CKun / ShowMak3r19）。

### 1.0.40 运行时能力探测

- Init 阶段除读取握手 `HostFeatures` 外，额外调用一次宿主 `/host/v1/capabilities` 合并运行时能力；探测失败保持原有安全降级，不会臆测放行。
- 这避免宿主热更新或下一版本只在 capabilities 端点宣告 `downloader.delete_guard.v1` / `site.fetch_torrent.v1` 时，插件长期沿用旧握手快照而错误跳过安全能力。

### 1.0.38 启用宿主站点访问频率流控

- 宿主 v1.0.16 起在 `SiteFetch`/`FetchSiteTorrent` 层执行共享站点限流（#454 / PR #455），并在 `SiteSummary` 暴露 `limit_interval`、`limit_count`、`limit_seconds` 与 `site.rate_limit.v1` 能力；此前因 v1.0.15 不暴露这些字段，插件侧依赖被移除。
- 本版每轮辅种开始时读取上述字段并初始化 `siteHostRateLimiter`，从 KV 恢复上一轮窗口记录；在每次站点请求前（宿主代发与直连回退均覆盖）按相同窗口/最小间隔等待，与插件自有「单站取种限频」叠加生效。旧宿主字段为空或站点未配置限流时自动跳过，不影响现有行为。
- `/diag` 增加 `host_sites.with_rate_limit` 与 `host_features.site_rate_limit`；启动日志输出生效规则数，便于确认宿主限流是否被识别。
- 新增规则解析、限流器初始化/等待/持久化与 `runReseed` 接线测试；全量单测与 vet 通过；重建 Linux amd64 安装包并同步 registry。

### 1.0.37 IYUU 接口超时/连接重置容错

- 针对高峰期 IYUU API 批次查询出现 `context deadline exceeded (Client.Timeout exceeded while awaiting headers)` 与 `connection reset by peer`：
  - 请求未获取到响应（读超时、连接重置/拒绝、响应体读取中断）时等待 2 秒补打一次；时间戳过期刷新后补打一次；频控（HTTP/业务 429 或“访问频率过快”）按 10/20/30 秒退避且不占用常规重试次数。
  - 批次查询的 404 / “未查询到可辅种数据”按空批次跳过，不再记为接口失败，也不消耗抖动容忍次数；运行摘要额外统计空批次数，便于识别端点异常返回 404 的情况。
  - 同一轮对读超时/时间戳过期等可恢复抖动累计容忍 2 次（跳过对应批次继续）；第 3 次仍失败时中止本轮剩余批次，避免 IYUU 整体不可用时每批都空等 60 秒。鉴权失败（401/403/缺少 token）或其他 API 错误立即中止本轮。
  - 中止本轮时跳过 `check_recheck`，留待下一轮补发；运行摘要与通知区分“完成/中止”及原因（鉴权失败/连续抖动/接口异常），并显示失败批次与剩余跳过批次。
- 单批 50 条、60 秒显式超时与既有辅种、过滤、缓存逻辑保持不变。

### 1.0.36 宿主 Bridge v2/v1 自动协商

- 宿主 #501 / PR #511 将社区 iframe bridge 升级为 Bridge v2：main / 下一正式版只接受 `version: 2` + per-document `nonce`，并在 `ready` 时转移 `MessagePort`；`v1.0.16` 仍为 v1（无 nonce、window 通道）。
- `ui/index.html` 按 URL hash 的 `mp_bridge_nonce` 自动协商：有 nonce 时以 `version: 2` 握手并转移 `MessageChannel` 专属端口、`pagehide` 发送 `unload`；无 nonce 时保持 `version: 1` / `window.postMessage`；兼容两代宿主，无需提高 `min_core_version`。

### 1.0.35 宿主联动修复

- 死辅种清理按宿主 `downloader.delete_guard.v1` 向 `DeleteTorrent` 传递 `AddedOn`（`added_on`）代际字段；宿主未宣告该能力位时跳过自动清理并写入运行记录，绝不退化为 hash-only 删除。
- iframe 桥接兼容：`ui/index.html` 从 URL hash 读取 `mp_bridge_nonce` 并随 `ready`/`resize`/`request` 回传，兼容宿主 v1.0.16 与强制 nonce 的宿主 main。
- 说明：宿主 v1.0.16 的 `delete_src` 不再隐式删种、`delete_strm` 显式控制 STRM；本插件不涉及整理历史删除。
