# 硬盘守卫（HardDiskGuard）

- 插件 ID：`HardDiskGuard`
- 版本：`0.4.9`
- 类型：Neo binary 插件，`ui.mode: hybrid`（自定义 iframe 配置页与数据统计页，需 `ui:esm` 权限与插件 `http_proxy`；`ui:esm` 未授权时宿主回退原生声明式 UI）
- 来源：迁移自 CineCircuit `seed-upload-after-seed` 1.7.3（保种到期移到 115 上传目录）
- 最低宿主：Neo `1.0.19+`（需包含 `storage.move.v1`、`transfer.history_delete_guard.v1` 等能力；`v1.0.15` 及更早不支持本版本）
- 作者：`DONG-Web-G`

### 0.4.9 第三轮终极联动审查更新（宿主 main c89204b）

- **配置保存迁移宿主 CAS**：新增 `config_cas.go`，`saveConfig`、`restoreConfigAction`、`applyConfigOnInit` 全部改用 `ConfigGetWithRevision` + `ConfigSaveIfMatch`（保留 live 扩展键、412/409 冲突退避重试 3 次、缺 revision 拒绝、失败回滚内存），`hostAPI` 移除 `ConfigSave`。
- **扫描中断安全**：巡检被 ctx 取消/超时中断时跳过自动联动清理、遗留空目录清理与 `gcTaskStates`，避免基于不完整快照误删尚未遍历任务的等待/跳过状态；中断轮不推进 `lastScheduled`，返回 ctx 错误由下次巡检立即重试。
- **冲突跳过文案修正**：宿主 `on_conflict=skip` 纯跳过响应（`SkippedCount>0`、无 Error/Message）不再显示为“移动失败”，改为上游语义「目标已存在，跳过」。
- 复核存储/下载器桥契约与上游逻辑；#632 新快照字段不影响既有解析，部分勾选任务仍按上游整包 `content_path` 语义处理。

### 0.4.6 本轮更新（宿主 main 94a9913 / 下一版本预适配）

- **iframe 首屏高度修复**：修复 Bridge v2 握手门禁下初始 `resize` 早于 `ready` 被宿主丢弃、随后被 2 秒同高度节流延迟到约 2–3 秒后才展开的问题（首屏只显示宿主默认高度）。现在高度上报函数在 `readySent` 前直接返回，`sendReadyToHost` 在 v2/窗口两条握手路径成功后均重置 `lastSentHeight`/`lastSentAt` 并立即用 `setTimeout` 补发真实高度；补 `ui_bridge_ready_test.go` 回归测试。
- **Init 与一次性开关/收敛（#563 审计，无需行为改动）**：`run_once` 只在插件保存路径（`/config` 动作或 iframe 保存经 `saveConfig`）消费：保存前复位并 `ConfigSave`，随后异步预演一次；`Init` 不消费 `run_once`（不写回、不启动扫描），因此不存在宿主补发 `config_convergence` Init 时误消费/取消一次性任务或重复写回的问题；通过宿主配置 API 直接写 `run_once=true` 仍不生效（既有约定）。`Init` 唯一配置回写是“宿主配置被清空且插件 KV 有备份”的恢复分支：复位 `enabled=false`/`run_once=false` 后 `ConfigSave` 一次；收敛轮携带恢复后的配置时只更新备份并 flush 私有 KV，不再写回，不会循环。其余 `Init` 写入仅为插件私有 KV（`config_backup_v1` 与 6 个状态键），幂等。
- **Init 锁与 30s 预算（#569）**：`Init` 不获取 `runMu`（扫描/移动/联动清理长动作锁），不等待在途清理或扫描；`persistMu` 仅保护 `flush` 的短快照+KV 写（扫描/移动主循环不持有，仅在结束时 `flush`）；`Init` 无重试循环，宿主 RPC 串行且各自有默认超时。状态 KV 每进程只在首次 Init 成功加载一次：热更新/收敛 Init 与在途长任务同进程到达时，不再用 KV 旧快照覆盖内存中已推进但尚未 flush 的状态，也不依赖 KV 读取（KV 瞬时失败不会拖慢或中断热更新）；Init 与长任务结束时的 flush 由 `persistMu` 串行化并以当时内存快照落盘。新增测试：持有 `runMu` 时 `Init` 快速返回且不释放该锁；在途状态不会被旧 KV 覆盖。
- **整理历史/下载上下文新字段（#568/#562 审计，保持原匹配）**：清理匹配继续使用“源路径精确匹配 + hash 代际校验 + 严格首层任务目录名兜底”，不引入 `media_source`/`media_id`/`episode_group`/`title`：`TaskState` 未保存媒体身份、清理路径也不读取 `GetDownloadContext` 的媒体身份，且按路径+hash 匹配比按媒体身份更严格；引入媒体身份需新增状态字段/迁移并可能扩大删除范围，故保持原匹配。`#562` 的 `title_is_fallback` 只影响 `download.added`，本插件不订阅事件、任务名来自下载器快照，不适用。新增测试固化“新字段不改变匹配结论”。
- **#570**：本插件无 TMDB 元数据引用。

### 0.4.4 宿主 v1.0.17 / 最新 main 契约核对

- **storage.move 新字段**：本插件已按宿主 `storage.move` 契约接入且保留更严格的插件侧防线：真实移动请求设置 `cleanup_empty_parents=true`、`preserve_dirs=[保种根, 任务保存目录]`；响应的 `cleaned_empty_dirs` 计入运行摘要，`cleanup_warnings` 保留为待重试告警；宿主确认清理成功（`cleaned_empty_dirs>0` 且无告警）后不再走插件侧历史清理路径；仅当宿主未清理、返回清理告警或目录仍非空时，才由受控目录列表 + 非递归删除补齐，且插件自身仍校验保种根、`save_path`、非空目录与路径穿越。宿主未返回这些字段时 `cleaned_empty_dirs=0`，自动回退到同一历史清理路径。`storage/list`/`storage/move` 白名单已纳入已启用下载器本地根（#513），插件的保存/启用校验通过 `/host/v1/directories` + `/host/v1/storage/list` 实际授权结果接受这些根，不绕过宿主白名单。
- **GetDownloadContext 新字段**：v1.0.17 新增 `media_source`/`media_id`/`torrent_name`/`trackers`；本插件仅用 `type` 重新选目录行，其余字段不参与匹配/跳过/回退（媒体类型仍以快照字段与 `type` 为准；未知且无上下文时保持保守放行）。`trackers` 不用于识别站点或匹配；宿主 main 已由 PR #564 修复 #560（qB 全量 trackers，旧版 qB 回退单条），本插件既不读取旧单条 `tracker` 也不读取 `trackers`，故不受影响。`media_category` 当前宿主未投影，本插件不依赖。
- **动作与 UI 超时**：宿主默认 60s；`/run`、`/scan`、`/cleanup_history` 已命中内置 10 分钟白名单。原生声明式 UI 回退会直接调用 `/config`、`/clear_history`、`/force_cleanup`、`/restore_config`，这些动作会执行 ConfigSave 与多键 KV flush（单次宿主 RPC 默认 35s 上限），已在 `manifest.action_routes` 声明 180s（`min_role: admin`）；别名 `/clear`、`/cleanup_force` 同样声明 180s，便于外部动作调用。只读动作 `/meta` 会读取宿主下载器列表（SDK 长操作上限 3 分钟），声明 240s；`/browse_dirs`（别名 `/local-folders`）会串行执行能力探测、目录映射与存储列目录（每步默认 35s），声明 120s；`/state` 仍用默认 60s（仅能力探测）。iframe 侧 `/run` 等待 600s（与宿主 10 分钟预算对齐，真实移动可能含多次大文件 `storage.move`）、`/clear_history` 与 `/config` 180s、`/meta` 240s、`/browse_dirs` 120s。
- **manifest / 仪表盘 / 通知 / Bridge / cron**：`ui.dashboard_widget` 通过 v1.0.17 校验（`data_action=/state`、`enabled_config_key=dashboard_widget`、声明式卡片）；通知 `MType=资源下载`（内置分类）；Bridge v2 自动协商已核对（nonce + MessagePort + unload）；Cron 固定 `*/1 * * * *` 为标准 Vixie。`run_once` 仍仅由插件保存路径（`/config` 动作或 iframe 保存）消费；通过宿主配置 API 直接写入 `run_once=true` 时 `Init` 不消费该自定义字段，本轮未改动。

### 0.4.3 页头精简与统计页铺满

- 移除插件内重复的页头（标题/状态/刷新）行，宿主外层已展示插件名称；统计页顶部名称改为「硬盘守卫」。
- 数据统计页贴合宿主可用高度，移除页头后内容区与底部卡片铺满剩余空间，不再留底部空白。

### 0.4.2 状态读取失败闭环与下载器错误统计

- Init 读取任务状态、运行历史、配置备份等任一 KV 失败时回滚本次初始化并明确失败，避免以空/旧内存状态 flush 覆盖宿主中仍可恢复的数据。
- 读取全部下载器失败时计入 `Failed` 与 `downloader_errors`，运行历史与数据统计不再只显示消息而失败数为 0。

### 0.4.1 宿主契约与逻辑审计修复

- 完成源码、上游 V3 与宿主 main 契约审计；修复状态持久化、能力探测、错误处理与下一版本兼容问题，保持原有业务逻辑不变。

## 功能概览

「硬盘守卫」监控 qBittorrent / Transmission 中位于本地保种目录的**已完成**任务，达到最短保种时长后，按目录对应关系把源文件/目录移动到已配置的 115 上传监控目录，由 Neo 的上传整理流程继续处理。插件**不直接上传 115**，也不读取宿主数据库、配置文件、Token 或 Cookie。

核心逻辑与上游 `seed-upload-after-seed` 对齐：

1. **下载器扫描与过滤**
   - 只处理 qBittorrent / Transmission；可选下载器名单，留空为全部。
   - 必须标签（同时包含）/排除标签过滤。
   - 完成状态优先使用宿主 `completed`；旧快照回退 `progress` + `amount_left` / 状态。
   - 保种时长优先 `seed_hours` / `seeding_seconds` / `seed_seconds` / `seedTime` / `seeding_time` / `secondsSeeding`；缺失时按 `completion_on` 或首次发现时间推算。
2. **目录映射与媒体类型**
   - 每行 `名称 | movie/tv | 保种目录 => 上传目录`，旧格式 `名称 | 保种目录 => 上传目录`、`保种目录 => 上传目录` 以及 `->` / `=` 分隔符兼容。
   - 默认目录对同上游 1.7.3（`电视剧 | tv | /media1/downloads/seed => /media1/downloads/115` 与 `/media2` 电影行）；默认未启用且仅预演，启用前仍需通过宿主白名单校验。显式保存 `dir_pairs=""` 不会复活默认映射；`.` 路径段与尾斜杠规范化行为对齐上游。
   - 最长保种目录前缀优先；任务类型已知时优先同行类型，其次不限类型行。任务自带 `media_type`/`type` 仅按上游识别 `movie`/`tv`（大小写不敏感），目录配置与宿主下载上下文的中文类型别名另行规范化。
   - 任务媒体类型优先取任务字段；缺失时通过宿主 `GetDownloadContext`（`download.context.v1`）按 hash 读取脱敏下载上下文的 `type`，再按类型选行；v1.0.17 新增的 `media_source`/`media_id`/`torrent_name`/`trackers` 不参与匹配/跳过/回退；仍未知时按目录能否唯一推断，否则按上游规则保守放行。
   - 不匹配的已完成任务记录为 `skipped`，不会移动；不覆盖已 moved 的状态。
3. **移动前安全规划**
   - 源必须位于保种根与任务保存目录内，且不能是二者本身。
   - 保留相对保种根的子目录层级，目标为「目标父目录 + 单级名称」。
   - 拒绝符号链接/相对路径/`..` 穿越、文件系统根目录、源目标相同或互相包含、源位于上传目录内。
   - 真实路径、符号链接逃逸、目标冲突与跨盘安全由宿主 `storage.move` 二次校验。
4. **预演与真实移动**
   - 默认 `dry_run=true`。预演时若宿主 `storage.move.v1` 就绪，会调用只读 `MoveStorage(dry_run=true)` 校验源存在与目标冲突；否则明确标注“仅本地路径预演，未校验源存在/目标冲突”。
   - 真实移动调用宿主 `POST /host/v1/storage/move`（`HostClient.MoveStorage`）。目标父目录不存在时由宿主安全创建；同名目标默认 `on_conflict=skip`，绝不覆盖；跨盘由宿主执行受控临时复制 + 校验 + 防覆盖落位。
   - 宿主返回 `source_remaining`（目标已落位但源文件删除失败）时，按“已送达”记为 moved 并明确标记源残留，不会误报完整成功，也不会因重复冲突永久卡住。后续巡检通过宿主 `storage/list` 只读核对残留源是否已被外部清除；确认消失后解除 `SourceRemaining` 并允许继续联动清理，权限/读取失败则保留标记不误清除。
   - 源路径不存在或目标冲突按上游语义记录为 `skipped`，不误报为失败。
   - 移动成功后默认清理空源任务父目录：新移动由宿主 `storage.move.cleanup_empty_parents` + `preserve_dirs` 完成；此前遗留的 moved 状态由受控目录列表 + 非递归删除补齐，绝不删除保种根、任务保存目录或非空目录。宿主未清理、返回清理告警或目录当前非空时不会标记为已检查，后续巡检会在目录变空后重试；`source_remaining` 任务在残留源被清除后同样会继续回收空父目录。历史状态优先使用已保存的 `SourceRoot`，删除当前目录映射行不会阻止历史空目录回收。
   - 宿主能力不足时按任务记录清晰的失败原因，绝不绕过 UDS 在插件进程直接操作宿主文件。
5. **移动后删下载器任务（可选，默认关闭）**
   - 仅在宿主宣告 `downloader.delete_guard.v1`、插件声明 `downloader:write`、任务快照 `added_on > 0` 时调用 `DeleteTorrent`（`delete_files=false`，只删任务不删磁盘文件）。
   - 携带 `added_on` 代际校验；不匹配或缺失时 fail-closed，不降级为 hash-only 删除。
   - rTorrent 的 `added_on` 语义不稳定；首版仅 qBittorrent / Transmission 参与扫描。
6. **整理历史联动清理（可选，默认关闭）**
   - 仅匹配本次/历史 moved 任务对应的**本地硬链接**整理记录（`mode=link/hardlink`、`src_storage=local`、源位于保种根内），并同时校验下载 hash（双方都有时）、精确源路径与严格名称兜底。
   - 优先使用 `/host/v1/transfer/history` 的 `download_hash` 过滤；无命中/过滤不可用时回退到游标全量历史（最多 10 页 × 200 条），只保留本地硬链接记录。
   - 删除范围映射到宿主 `DeleteTransferHistory`：
     - `history`：只删整理记录；
     - `history_media`（默认）：记录 + 入库媒体目标 + 关联 STRM（`delete_dest=true` 且显式 `delete_strm=true`，不删保种源）；
     - `history_source_media`：记录 + 保种源文件 + 入库目标（`delete_src=true`、`delete_dest=true`；不删 STRM，不隐式删种）；
     - `history_source_media_strm`：记录 + 保种源文件 + 入库目标 + 关联 STRM（`delete_src=true`、`delete_dest=true`、`delete_strm=true`）。
   - 上述源文件/STRM 范围依赖宿主 `transfer.history_delete_guard.v1` 安全契约（Neo v1.0.16+：`delete_src` 不再隐式删种，`delete_strm` 需显式传递）；宿主未宣告该能力位时相关范围 fail-closed，仅 `history` 记录删除仍可执行。
   - 预演只统计匹配；全局 `dry_run=true` 时手动 `/cleanup_history` 即使传 `dry_run=false` 也只做预演（与上游 OR 语义一致）。真实删除失败保留 pending 重试；只有该任务匹配到的全部历史记录均处理成功才标记 `cleanup=done`；已处理 ID 持久化避免重复删除。
7. **状态生命周期**
   - 只清理本次成功读取的下载器中已消失的任务状态；读取失败/未选中的下载器状态保留。
   - `moved` 且清理未完成的状态始终保留；已完成清理的 moved 状态按最近更新时间保留上限 200 条。
   - 同一个 hash 被删除后重新添加时，若 `added_on` 发生变化，在目录映射筛选前即重置旧 moved/等待状态（即使新任务改存到未映射目录也不残留旧统计），避免把旧代际的完成时间或清理结果套到新任务；缺失 `added_on` 的旧状态保持保守处理。
   - 运行历史保留 100 条；最近一次运行快照可查。
8. **配置备份与恢复**
   - 每次有效配置保存时备份到插件 KV `config_backup_v1`。
   - 配置被清空/重装后，初始化时自动恢复备份并**强制保持未启用**，不会意外自动运行。
   - UI/动作 `/restore_config` 可手动恢复，恢复后同样保持未启用。
9. **自定义前端（hybrid iframe）与数据统计**
   - `ui/index.html` 提供「数据统计」「配置」两个页签，布局对齐上游 `seed-upload-after-seed`：
     - **数据统计**：状态卡（运行中/仅预演/联动删除/服务时间）、4 指标（已移动/保种等待中/已跟踪任务/巡检间隔）、立即检查、策略设置、目录对应、保种等待中、移动记录（逐任务，由运行历史中的 `stage=moved` 记录展开；`/clear_history` 清空记录但保留任务跟踪与待清理状态）；支持告警、空态、15 秒轮询与移动端布局。
     - **配置**：目录配置卡片默认折叠，可添加/复制/上移/下移/删除多行（名称、媒体类型过滤、本地保种目录、115 上传目录）；展开后的行布局与上游一致。目录选择器通过宿主 `/host/v1/directories` + `/host/v1/storage/list` 只浏览宿主白名单本地根及其子目录，不直接读取插件进程文件系统；联动删除卡片、下载器多选、其余字段与保存按钮按上游布局。保存调用 `POST /config`（整份配置，未在 UI 展示的 `cleanup_empty_parents` 保留原值并随保存提交）。
- 动作新增：`GET /meta`（下载器候选，读取失败返回 `warning` 不阻断配置页）、`GET|POST /browse_dirs`（别名 `/local-folders`，宿主受控目录浏览）、`/state` 增加 `move_records` 及等待/移动列表的 `downloader_name`/时间/路径字段；`ServeProxyHTTP` 仅放行 UI 所需读写动作（写动作强制 POST），`/run` 的“立即检查”保持原有语义（`dry_run` 开启时即预演）。
- 原生 UI 与动作保留：`/state`、`/page`、`/status`、`/config`、`/run`、`/scan`、`/cleanup_history`、`/force_cleanup`、`/clear_history`、`/restore_config`；`ui:esm` 未授权时宿主回退原生 `UISchema`（旧概览/配置/运行记录仍可用）。
- 写状态动作（`/config`、`/clear`、`/clear_history`、`/force_cleanup`、`/cleanup_force`、`/restore_config`）在 `manifest.action_routes` 声明 180s，避免原生 UI 回退下被宿主默认 60s 截断多键 KV flush；iframe 的 `/run`、`/clear_history`、`/config` 等待预算分别对齐为 600s、180s、180s。
10. **主仪表盘组件**
    - manifest 声明 `ui.dashboard_widget`，联动持久化配置 `dashboard_widget`；开启且宿主宣告 `ui.dashboard_widgets.v1` 时，在主仪表盘显示：
      - 等待保种 / 已移动到上传目录 / 待联动清理 / 源文件残留指标；
      - 真实移动能力状态；
      - 等待保种任务列表（前 5 项）。
    - 数据来自插件自身 `/state`，每 60 秒刷新；插件禁用/未启动时不暴露、不轮询。
11. **通知**
    - 真实移动成功后可发通知；只包含数量、任务名和失败/跳过/源残留统计，不携带完整本地路径。

## 安装与宿主前置条件

1. 宿主需为 **Neo 1.0.16+**，并具备 `storage.move.v1`、`storage.bridge.v1`、`storage.delete.v1`、`history.read.v1`、`transfer.history_delete.v1`、`transfer.history_delete_guard.v1`、`download.context.v1`、`downloader.delete_guard.v1`、`ui.dashboard_widgets.v1`（主仪表盘组件；插件逐项探测并降级）。`v1.0.15` 及更早宿主不含 `storage.move.v1`/`storage:move`，Manifest 校验会拒绝旧宿主不认识的权限，因此无法安装 0.2.0+，只能留在 0.1.0（仅预演）或先升级宿主。
2. **Neo「目录配置」**中必须登记保种目录与上传目录所在的本地根目录：
   - 插件以宿主 `/host/v1/directories` 返回的本地 `DownloadPath` / `LibraryPath` / `StrmPath` 作为保存校验与目录选择器白名单；
   - 只在下载器 `save_path` 出现、未登记到 `Directories` 的目录：宿主 #510（PR #513）已把已启用下载器的本地根纳入 `/host/v1/storage/list` 白名单，并同步补充到 `/host/v1/directories`，因此现在可由选择器列出并保存/启用；危险根仍由宿主过滤；
   - 目录对应左侧（保种根）和右侧（上传根）必须位于这些根内，否则保存/启用会被拒绝；宿主 `storage/move` 另有更宽的根校验，但插件不会绕过自身白名单；
   - 插件会把目标父目录传给宿主，宿主负责在通过白名单/符号链接校验后创建缺失目录。
3. 安装时授权插件声明的权限（见下表）。拒绝 `storage:move` 时仍可预演但不能真实移动；拒绝历史清理所需权限时联动清理会明确失败；拒绝 `downloader:write` 时删任务会降级拒绝；拒绝 `ui:esm` 时自定义前端不会加载，宿主回退原生声明式 UI，配置/统计页功能不完整但插件仍可通过旧 UI/动作使用。插件自身声明 `http_proxy`（宿主需支持 HTTP 透明代理；v1.0.16 已支持），无需额外用户授权。
4. 默认 `dry_run=true`。确认预演输出后再：启用插件、关闭仅预演，才会执行真实移动。

## 权限

| 权限 | 用途 | 风险 |
| --- | --- | --- |
| `kv:read` / `kv:write` | 保存任务状态、运行历史、配置备份、已处理历史 ID | 低 |
| `config:read` / `config:write` | 读取/保存插件配置、恢复备份 | 低 |
| `downloader:read` | `ListDownloaders`、下载上下文媒体类型查询 | 低 |
| `notify:send` | 移动完成通知 | 低 |
| `downloader:write` | 移动后按 `added_on` 代际校验删任务（默认关闭） | 高，仅 `delete_task_after_move=true` 时调用 |
| `transfer:read` | 读取整理历史以匹配 moved 任务 | 低 |
| `transfer:write` | 删除已匹配的整理历史记录（默认关闭） | 高 |
| `storage:read` | 启用时读取宿主目录白名单、目录选择器列目录（`/host/v1/storage/list`），以及历史遗留空任务父目录是否为空 | 低 |
| `storage:delete` | 历史清理范围连带删除目标文件，或受控非递归删除确认为空的历史任务目录 | 高 |
| `storage:move` | 真实受控移动（默认仅预演，能力未就绪时报错） | 高 |
| `ui:esm` | 加载自定义 iframe 配置/数据统计界面（本地静态 `ui/index.html`；未授权时宿主回退原生 UI） | 高，需用户明确授权 |

`storage:move` 与 `downloader:write` 均为独立高危权限，需要用户在宿主中明确授权；插件不会通过 `storage:write`/`storage:delete` 或 hash-only 降级绕过。

## 配置

| 字段 | 说明 | 默认 |
| --- | --- | --- |
| `enabled` | 启用定时巡检（手动“立即检查”也要求启用；`/scan` 预演可绕过） | `false` |
| `dry_run` | 仅预演不实际移动 | `true` |
| `notification_enabled` | 移动成功后通知 | `false` |
| `dashboard_widget` | 是否在宿主主仪表盘显示硬盘守卫声明式组件（需 `ui.dashboard_widgets.v1`） | `false` |
| `cleanup_empty_parents` | 移动后清理确认为空的任务父目录，不删保种根/save_path；新移动由宿主清理，历史遗留（包括 `source_remaining` 解除后）由受控目录列表+非递归删除补齐，优先使用状态中的 `SourceRoot` | `true` |
| `downloaders` | 监控下载器名单，留空全部 | `[]` |
| `dir_pairs` | 目录对应文本，每行一组 | 空 |
| `min_seed_hours` | 最短保种时长（小时，≥1） | `72` |
| `check_interval_minutes` | 定时巡检节流间隔（分钟，≥5） | `30` |
| `required_tags` / `exclude_tags` | 必须同时包含 / 排除标签（逗号分隔） | 空 |
| `cleanup_history_enabled` | 移动后自动联动清理整理历史（仅真实模式） | `false` |
| `cleanup_delete_scope` | 联动删除范围（见上） | `history_media` |
| `delete_task_after_move` | 移动后按 `added_on` 校验删除下载器任务（保留文件） | `false` |
| `run_once` | 保存后立即以预演模式扫描一次，不持久化 | `false` |

Cron 任务 `HardDiskGuardJob` 每分钟唤醒，内部按 `check_interval_minutes` 节流（与手动运行/“立即检查”互不重置）；上次计划巡检时间单独持久化。

## 本地开发与构建

```bash
cd plugins/harddiskguard
go test -mod=mod -count=1 ./...
go vet -mod=mod ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=mod -trimpath -ldflags "-s -w" -o harddiskguard .
tar -czf harddiskguard-linux-amd64.tar.gz manifest.yaml harddiskguard ui/index.html
```

- `go.mod` 通过 `replace` 使用本仓库 `vendor/github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk`；vendor 已同步宿主 v1.0.17 SDK（含 `storage_move.go` 的 `cleanup_empty_parents`/`preserve_dirs`/`cleaned_empty_dirs`/`cleanup_warnings`、`downloader_torrent.go`、`hostclient_capability.go`、`dashboard_widget.go`、`transfer.history_delete_guard.v1` 与 `DeleteTransferHistoryRequest.DeleteSTRM` 等）。构建时需与本仓库 vendor 一起使用；独立构建插件源码会缺少该替换。
- 安装包包含 `manifest.yaml`、`harddiskguard` 二进制与 `ui/index.html`。
- 单元测试均为离线测试，覆盖路径规划/完成与保种回退/媒体类型选行/状态 GC/配置备份恢复/宿主能力降级/移动成功与源残留/删任务代际校验/整理历史清理及游标回退/通知/动作/UI 契约，以及 `move_records`、`/meta`、`/browse_dirs`（宿主白名单/越界回退/能力缺失/截断）、`ServeProxyHTTP` 路由与方法限制、`action_routes` 与 UI 超时预算（含 `/meta` 240s、`/browse_dirs` 120s）、`storage.move` 原生空目录清理契约（`preserve_dirs`/`cleaned_empty_dirs`/`cleanup_warnings`）。

## 0.4.0 自定义配置/数据统计 UI 与宿主目录选择联动

- 前端由 `json_schema` 改为 `ui.mode: hybrid` + `ui/index.html`（需 `ui:esm` 权限）；保留原有 `UISchema` 与动作，`ui:esm` 未授权时宿主回退原生声明式三页签 UI。新增 `http_proxy` 仅放行展示/配置所需动作，写动作强制 POST。
- **Bridge v2/v1 自动协商**：按照宿主官方 `bridge.js` 规则，从 URL hash 读取 `mp_bridge_nonce`；有 nonce 时以 `version: 2` + `nonce` 握手并在 `ready` 转移 `MessageChannel` 专属端口（适配已合入 #501 / PR #511 的宿主 main 与 v1.0.17+），无 nonce 时保持 `version: 1` / `window.postMessage`（适配 v1.0.16），同时监听 `pagehide` 发送 `unload`。两端都不需要提高 `min_core_version`。
- **配置页**（布局对照上游截图）：目录配置卡片默认折叠；展开后支持逐行编辑「名称 / 媒体类型过滤 / 本地保种目录 / 115 上传目录」，以及添加、复制、上移、下移、删除；目录选择器通过宿主 `/host/v1/directories` + `/host/v1/storage/list` 只浏览宿主白名单本地根及其子目录；联动删除卡片、下载器多选与其余字段按上游布局；保存为整份配置。
- **数据统计页**：替换原“概览”，展示状态卡（运行中/仅预演/联动删除/服务时间）、4 指标（已移动/保种等待中/已跟踪任务/巡检间隔）、立即检查、策略设置、目录对应、保种等待中与移动记录（逐任务）；清除记录为两步确认，仅清运行记录/移动记录，保留任务跟踪与清理待办。
- 后端新增：`GET /meta`（下载器候选，读取失败降级 `warning`）、`GET|POST /browse_dirs`（别名 `/local-folders`，仅宿主白名单根/目录，1000 条截断，越界回退根视图）、`/state` 新增 `move_records` 与等待/移动列表的 `downloader_name`/时间/路径字段、`/clear_history` 的 `cleared` 改为实际清除的移动记录数（另返 `runs`）、`ServeProxyHTTP` 统一代理分发；扫描、移动、删任务、联动清理、GC 等核心逻辑不变。
- **宿主目录选择器优先 + 回退**：目录选择依赖宿主 `storage.bridge.v1` + `storage:read`（v1.0.16 已具备）。宿主已确认在 Bridge v2 中新增 `pickDirectory`（Issue #509，复用 `StoragePathPickerDialog`，`scope=configured_roots`，范围含配置目录根与已启用下载器本地保存根，待排期实现）；本插件已提前在目录按钮上优先调用 `pickDirectory`，对当前宿主 main（`7ea40b94`，已含 #510、尚未实现 #509）或 v1.0.16 自动回退自绘选择器（`/browse_dirs` + 宿主 `/host/v1/directories` / `/host/v1/storage/list`）。
- **保存/启用白名单兼容 #510**：除 `/host/v1/directories` 白名单外，对不在其中的目录以宿主 `/host/v1/storage/list` 的实际授权结果作为补充判据。宿主 #510 已由 PR #513 修复并合入 main（`7ea40b94`）：`storage/list` 纳入已启用下载器本地根，下载器保种目录可直接保存/启用；白名单外的路径仍被宿主拒绝并 fail-closed。
- `cleanup_empty_parents` 在上游参考 UI 中无对应项：自定义配置页不单列该开关，但会保留加载配置中的原值并随保存提交（默认 `true`）；原生回退 UI 仍可修改。
- 新增离线测试覆盖：目录浏览（根视图/子目录/越界回退/能力缺失/宿主错误/截断）、下载器元数据降级、`move_records`/别名/清除联动、`ServeProxyHTTP` 路由与方法限制、manifest hybrid/`ui:esm`/`http_proxy`。

## 0.3.3 宿主 v1.0.16 删除契约联动修复

- 适配宿主 v1.0.16 `transfer.history_delete_guard.v1` 安全契约：`delete_strm` 需显式传递，`delete_dest` 不再隐式删除关联 `.strm`。`history_media` 现显式发送 `delete_dest=true` + `delete_strm=true`；`history_source_media` 发送 `delete_src=true` + `delete_dest=true`；`history_source_media_strm` 额外发送 `delete_strm=true`。
- 宿主宣告 `transfer.history_delete_guard.v1` 时，`history_source_media` / `history_source_media_strm` 不再因旧“隐式删种”风险 fail-closed；缺少该能力位的宿主仍按范围 fail-closed（仅 `history` 记录删除仍可执行）。
- 修正能力文案中的“需要 Neo 2.0.0+”为“需要 Neo 1.0.16+”，与宿主正式版本号一致。
- 新增回归测试覆盖：`history_media` 必须同时传 `DeleteDest` 与 `DeleteSTRM`；`history_source_media` / `_strm` 在具备守卫时放行并正确区分 STRM；无守卫时源文件/STRM 档 fail-closed、`history` 档仍可执行。

## 0.3.2 最低宿主版本修正

- 宿主正式发布标签是 `v1.0.x`（v1.0.16 已发布），但插件此前按源码默认值声明 `min_core_version: "2.0.0"`，导致正式宿主显示“不兼容（需 ≥2.0.0）”。
- 0.2.0+ 需要宿主 `storage.move.v1`、`storage:move` 权限、`downloader.delete_guard.v1`、`storage.move.cleanup_empty_parents` 与 `ui.dashboard_widgets.v1`；这些能力已随宿主 `v1.0.16` 发布，`v1.0.15` 及更早不具备。
- 将 `min_core_version` 修正为 `1.0.16`。`v1.0.15` 及更早宿主仍会显示不兼容（正确行为）：它们缺少 `storage.move.v1`，且 Manifest 权限校验不接受 `storage:move`。升级插件无法解决，需要升级宿主；`0.1.0` 是最后一个可在 `v1.0.15` 安装的版本，但只能预演，不能真实移动。

## 0.3.1 审查补齐

- `source_remaining` 任务不再被永久排除在历史空目录清理之外：源残留期间父目录非空会安全跳过，残留源被清除后下一轮巡检继续回收空父目录。
- 历史空目录清理优先使用状态中已保存的 `SourceRoot`，当前 `dir_pairs` 被删除或改名后仍可清理旧 moved 状态留下的空目录；仅当 `SourceRoot` 缺失时才回退当前目录映射。
- 收紧“目录已消失”判断：宿主 `storage/list` 对 `EvalSymlinks` 失败统一返回 403，只有底层明确为 `no such file` / `not exist` 等缺失错误或 HTTP 404 才视为目录已消失；权限不足、符号链接循环等错误保留告警并继续重试。
- 宿主清理告警在下一次巡检仅确认“直接父目录已不存在”时不会被静默清除；只有确认删除成功才清除告警，避免丢失更高层祖先目录的清理失败信息。
- 修复插件源索引 `registry.json` 的 UTF-8 BOM 问题：此前 Windows 工具链写入 BOM，导致宿主 Go JSON 解析报 `invalid character 'ueff'`，无法拉取本插件源。当前索引为无 BOM UTF-8。
- 新增回归测试覆盖 `source_remaining` 解除后回收、映射移除后清理、403 权限错误与缺失路径分类、宿主告警保留、保护根目录等边界。

## 0.3.0 最终对比补齐

- 仅针对本插件与上游 1.7.3 重新对比：接入宿主主仪表盘组件、历史遗留空目录清理、同 hash 新代际状态重置、源缺失分类、运行摘要计数与能力诊断。
- 宿主 PR #477 已落地插件仪表盘组件：本插件使用 `ui.dashboard_widget` + `enabled_config_key: dashboard_widget` 注册声明式卡片，数据动作限定为 `/state`，刷新间隔 60 秒。
- 宿主 PR #476 已落地空目录回收：新移动使用 `cleanup_empty_parents=true` 与 `preserve_dirs=[seed_root, save_path]`；历史遗留 moved 状态由受控目录读取与非递归删除补齐，清理失败只记录告警，不改变 moved 结果。只有确认清理完成才标记 `parent_checked`；宿主未清理、带告警或目录仍非空时保持待重试，避免目录之后变空却不再回收。
- 同 hash 任务被重新添加且 `added_on` 变化时，重置旧代际状态，防止旧完成时间/旧清理结果误用到新任务；缺失 `added_on` 时无法区分，保持保守跳过。
- 整理历史源文件联动删除在旧宿主（无 `transfer.history_delete_guard.v1`）下继续 fail-closed；Neo v1.0.16 起宿主已按 Issue #478 提供安全契约（`delete_src` 不再隐式删种），插件按能力位放行并按范围显式传递 `delete_strm`。

## 宿主能力与已知限制

- **自定义前端与目录选择**：0.4.0 起使用 `hybrid iframe`（`ui/index.html`）并自动协商 Bridge v2（main/v1.0.17+）与 v1（v1.0.16），需宿主授予 `ui:esm`；未授权时宿主回退原生声明式 UI（旧三页签仍保留）。目录选择优先调用宿主 Bridge v2 `pickDirectory`（Issue #509 方案）；宿主尚未实现时回退自绘选择器，只浏览宿主白名单本地根及其子目录（`storage.bridge.v1` + `storage:read`），不能任意浏览整个文件系统。保存/启用校验额外接受宿主 `storage/list` 实际授权的下载器本地根（宿主 #510 / PR #513 已合入 main）；手动输入仍受插件校验与宿主白名单双重约束。
- **配置字段差异**：上游配置页无 `cleanup_empty_parents`；自定义 UI 不显示该开关，但会保留加载配置中的原值并随保存提交（默认 `true`）。如需关闭，可通过 `/config` API 或原生回退 UI 修改。
- **清除记录语义**：`/clear_history` 清空运行历史（含 `move_records`），不会清除任务跟踪状态 `tasks`/`moved_tasks`/`cleanup_pending`；这是为了保留清理待办与空目录回收。清除后 `last_run` 可能为空，直到下一次巡检。
- **主仪表盘组件**：宿主 PR #477 已实现 `ui.dashboard_widget` / `dashboard_widgets` 与 `ui.dashboard_widgets.v1`；本插件 0.3.2 已接入。旧宿主不支持该特性时开关仅保存，不显示组件。
- **空源任务目录**：宿主 PR #476 已实现移动后的 `cleanup_empty_parents` / `preserve_dirs`；本插件另外通过 `storage.bridge.v1` + `storage:read`/`storage:delete` 的受控非递归删除补齐历史遗留目录，不触碰保种根、保存目录或非空目录。
- **空目录回收取舍**：历史遗留目录只尝试删除“直接任务父目录”；若该父目录下仅剩空子目录（无文件），宿主非递归删除会把它视为非空并拒绝，插件不会递归遍历或强制删除，需人工确认后处理。
- **整理历史源文件/STRM 联动**：Neo v1.0.16 已按 Issue #478 提供 `transfer.history_delete_guard.v1`（`delete_src` 只删源文件、不再隐式删种；`delete_strm` 需显式传递），插件据此启用 `history_source_media` / `history_source_media_strm`，并在范围包含 STRM 时显式传 `delete_strm=true`。

此前提出并已在宿主 main 落地的能力缺口（预期随 `v1.0.16+` 发布）已不再降级：

- #469 → PR #473：独立 `storage:move`、`storage.move.v1`、`/host/v1/storage/move`（白名单根、跨盘校验复制、冲突保护、`source_remaining`）；
- #470 → PR #471/#472：`DeleteTorrentRequest.added_on` 与 `downloader.delete_guard.v1`。
- #474 → PR #477：插件主仪表盘组件（声明式卡片 + 自定义 ESM 视图）与 `ui.dashboard_widgets.v1`；
- #475 → PR #476：`storage.move.cleanup_empty_parents` / `preserve_dirs` 与空源父目录回收。
- #478 → PR #479：`DeleteTransferHistory` 安全删除守卫（`transfer.history_delete_guard.v1`、`delete_strm` 显式控制 STRM 清理）。

## 与上游的对应关系

| 上游 `seed-upload-after-seed` | Neo 硬盘守卫 |
| --- | --- |
| `sdk.require('torrents').inventory` / `operate(remove, added_on=)` | 宿主 `ListDownloaders` / `DeleteTorrent(AddedOn)` 经 UDS |
| 直读 `cc.db` / `download_task_metadata` | 宿主受控 `GetDownloadContext`（脱敏 `type`） |
| 直读本机文件系统 / 直接 `os.rename` | 宿主 `storage.move`（插件进程不触盘） |
| 直连 CC 整理历史 batch-delete | 宿主 `ListTransferHistory` / `DeleteTransferHistory` |
| 仪表盘插件组件 | `ui.dashboard_widget` + `enabled_config_key: dashboard_widget` + `/state` |
| 移动后空任务文件夹清理 | 宿主 `storage.move.cleanup_empty_parents` + `preserve_dirs` |
| 自定义配置页 / 数据统计页（CC 宿主编排 + 插件 `local-folders` / `page`） | `hybrid iframe` 页签（配置/数据统计）+ 插件 `/meta`、`/browse_dirs`、`/state`、`/run`、`/config`、`/clear_history` |
| 本地目录选择器 | 宿主 `pickDirectory` 优先（#509 方案），未实现时回退自绘弹窗 + 宿主 `/host/v1/directories` + `/host/v1/storage/list`（仅白名单根） |

## 上游 1.7.3 逐函数复核记录（0.4.6 源码内修正）

基准为 NAS 原样提取的 CineCircuit `seed-upload-after-seed` 1.7.3（`plugin.py` 2251 行、`manifest.json` / `manifest.py`、`frontend.js`、`README.md`、`CHANGELOG.md` 全部核对）。

- **配置与默认值**（上游 `_default_config` / `_normalize_config` 257–304，`manifest.json` 字段）：已把 `dir_pairs` 默认值补回上游两行示例，并在 `UISchema` 同步；显式 `dir_pairs=""` 仍保持空。`enabled=false`、`dry_run=true`、通知/删任务/联动清理关闭、`min_seed_hours=72`、`check_interval_minutes=30`、`history_media` 均与上游一致。Neo 额外有 `cleanup_empty_parents=true`（对应上游固有行为）和 `dashboard_widget=false`。上游数值越界/无效 scope 会夹取或回退，Neo 保存配置显式报错拒绝；上游允许重复 `(seed,type)` 行（同长取先配置行），Neo 为防止歧义/目录环路拒绝重复键及交叉包含映射，保留该安全收紧。`Meaningful` 不把默认 `dir_pairs` 当用户自定义数据。
- **完成状态**（上游 `_is_completed` 1336–1342 vs `parity.go:isCompleted`）：上游函数体只看 `progress>=100 && amount_left==0`，并不读 `state`。Neo 宿主下载器快照在 `adapters.go` 已生成规范化 `completed` 且不输出 `amount_left`，故保留“宿主 `completed` 优先，`progress/amount_left` 与 `seeding`/`completed`/`stalledup`/`uploading` 回退”的桥接契约，不能按上游裸字段替换导致宿主已完成任务全部漏判。
- **保种时长与阈值**（上游 `_seeding_seconds` / `_completed_timestamp` / `_scan_and_move` 1300–1333、1805、1889–1927 vs `seedingSeconds` / `completedTimestamp` / `resolvedSeedSeconds`）：字段顺序完全一致；`seed_hours` 乘 3600，其余为秒；缺失时 `now-completed_on`（字段顺序 `completed_on`、`completion_on`、`doneDate`、`completed_at`），再回退 `now-first_seen`。判断为 `< min_seconds` 即 `>=` 最短时长触发。上游与 Neo 均无最小体积、做种人数或分享率过滤项。
- **标签与下载器**（上游 `_filter_downloaders` 1711–1743、`_tag_sets` / `_task_tags` / `_tag_allowed` 1022–1043 vs `tagsAllowed` / `normalizeDownloaderType`）：必须标签为全部满足（子集），排除标签任一命中即拒，大小写不敏感；配置支持中英文逗号/换行分隔，任务标签取下载器任务 `tags`。Neo 补齐 `qb`/`tr` 简写与空 type 兼容；Neo `DownloaderSnapshot` 无独立 UID，下载器名单按名称匹配（宿主删除接口同样用名称）。上游支持 CC `download_task_metadata`（`cc.db`）媒体类型，Neo 禁止读库，使用任务字段 + `GetDownloadContext` + 目录唯一类型推断。
- **目录映射与媒体类型**（上游 `_split_pair_meta` / `_pair_meta_for_save_path` / `_infer_media_type_from_save_path` 854–1018 vs `parseDirPairs` / `matchPair` / `inferMediaTypeFromSavePath`）：支持 `=>`、`->`、`=` 与 `名称 | 类型 | src => dst`；路径边界前缀、同类型 > 未限制类型 > 最长保种目录、同长保序一致。本轮修正任务 `media_type`/`type` 不再把 `film`/`电影` 等别名当成上游的任务类型（仅 `movie`/`tv` 大小写不敏感），配置行和宿主上下文中文别名仍正常归一；补齐无害 `.` 段规范化（`..` 仍在 Clean 前拒绝）。未映射任务静默不计 skipped；映射不到上传根由行解析/移动规划拒绝；媒体类型不一致只对已完成且标签放行任务记 `skipped`，不覆盖 moved。
- **移动规划与执行**（上游 `_source_path` / `_relative_for_source` / `_move_source` / `_move_task_files` 1411–1625 vs `taskSourcePath` / `planMove` / `run`）：`content_path` 优先，缺失时 `save_path + 无分隔符 name`；目标保留相对 SeedRoot 层级，目标为 `uploadRoot + rel`。拒绝保种根/保存目录本身、越界、相同/包含路径、符号链接与目标已存在（上游干跑返回成功+原因/实际跳过，Neo 干跑 stage 均为 `dry_run` 且 summary skipped+1）。实际移动只走 `MoveStorage`（TargetPath=父目录、Name=末级名、`OnConflict=skip`），跨盘复制校验由宿主完成。`source_remaining` 记为 moved 并累计源残留，若开启删任务仍按上游触发；后续 Neo 用只读 `storage/list` 核对残留源是否已被外部清除，消失后解除标记以继续联动/空目录清理。宿主包装成 403/字符串错误的 Lstat 缺失以及 item 级 `no such file` 本轮统一归为源缺失 `skipped`。
- **空源目录**（上游 `_remove_empty_dir` / `_cleanup_empty_parents_for_moved` 1523–1655 vs `cleanup.go`/`storage.go`）：上游移动后只针对直接源父目录（并清其内部空子目录），排除 SeedRoot 与 save_path。Neo 新移动使用宿主 `cleanup_empty_parents=true` + `preserve_dirs=[SeedRoot, savePath]`，宿主契约会从直接父目录向上回收严格为空的中间祖先，直到 `preserve_dirs`、`SourceRoot` 或白名单根（边界由宿主保护，测试固化）；旧状态/未确认项走插件只读列目录 + 非递归删除，仅处理直接父目录且不删 SeedRoot/savePath。
- **移动后删任务**（上游 `_delete_downloader_task` 1376–1407 vs `host.go:deleteTaskAfterMoveSafely`）：均要求 `added_on>0`、`delete_files=false`；Neo 另需 `downloader.delete_guard.v1` 与 `downloader:write`，绝不 hash-only 降级。删除失败只记 `task_deleted=false`/`task_delete_error` 与计数，不回滚移动。
- **整理历史匹配与范围**（上游 475–778 vs `cleanup.go`）：上游精确键为 `content_path != save_path` 时的完整 content_path，否则完整任务名；精确零命中才用不含集数标记的完整任务名/content 末级名做严格前缀兜底，限定 local/provider_key=local、action 空或 hardlink、source 位于 SeedRoot 内。Neo 实际清理对齐“精确源路径在前、精确零命中才名称兜底”与四种 scope 名称，但按 Neo 防误删契约收紧：mode=`link/hardlink`（兼容旧空 mode）、成功状态、本地源/目标、无云盘路径；双方 hash 冲突必拒，名称兜底还要求同 hash 证据与 `save_path` 第一层完整任务目录名；一记录多任务命中、分页不完整、删除警告均保持 pending。以上 hash/文件状态收紧由既有安全测试固化，不放宽。`history_media` 在 Neo 显式传 `DeleteDest=true, DeleteSTRM=true`（宿主 `delete_dest` 不隐式删 STRM），`history_source_media` 不删 STRM，`_strm` 三删，`history` 仅记录。Neo 分批逐 ID 调 `DeleteTransferHistory`（上游 CC 每批 500 ID）。
- **本轮历史清理修正**：分页从 `50×10` 改为宿主上限 `200×10`（对齐 README 与上游尽可能多读）；手动 `/cleanup_history` 改为上游 `dry_run = cfg.dry_run or payload.dry_run`，全局预演不能被请求体关闭；真实清理现在实际读取并跳过 KV `cleanup_handled_v1` 中已处理 ID（预演不扣），同时把已处理 ID 计入该任务 `all_done` 回推，修复部分批次后续完成后无法标 `done`/重复删除问题。
- **状态 GC、代际、摘要、备份与通知**（上游 1628–2251 vs `plugin.go`）：GC 仅作用于成功读取的下载器，消失的非 moved 删除，未完成清理的 moved 永留，已 done 且消失的 moved 超 200 条按更新时间裁剪；预演不 GC。`added_on` 变化重置已提前到目录映射前，即使新任务改存未映射目录也清除旧状态；缺失 `added_on` 保守保留。定时检查补上游 10 秒容差，标记仍在成功扫描结束时写入。运行保留 100 次摘要，另提供逐任务 `move_records`；通知仅真实移动成功且开关开启时发送，Neo 为保护隐私只写任务名/数量/统计不写完整目标路径（上游含路径，最多 10 条）。配置备份/恢复使用插件 KV，上游恢复保留备份 `enabled`，Neo 自动/手动恢复均强制 `enabled=false` 防意外运行；Init 不消费 `run_once`、不取 `runMu`，`stateLoaded` 每进程首载一次；iframe Bridge v1/v2、`pickDirectory`/`configured_roots` 回退、首屏高度与页内确认均未改动，版本与权限未变。
