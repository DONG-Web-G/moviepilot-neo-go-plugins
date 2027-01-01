# 自动转移做种（TorrentTransfer）

MoviePilot Neo binary 插件，版本 `1.0.51`。

将源下载器（qBittorrent）中已完成做种的种子，转移到宿主已配置的其他下载器（支持 Transmission / rTorrent 等），并复用宿主下载器与通知能力。

### 1.0.51 手机端运行记录卡片化适配

- **运行记录页手机适配（≤640px）**：原先 5 列表格（时间/种子名称/Hash/状态/说明）在手机宽度下挤压换行且锁定在面板高度内内部滚动，长 Hash 逐行堆叠。现改为每条记录一张卡片（左侧字段名 + 右侧值，`td[data-label]` 驱动），状态列渲染为主题色胶囊、Hash 使用等宽小字号，长名称/说明自然换行。
- **页面自然滚动与高度上报**：手机端取消 `history-fit` 固定高度和表内纵向滚动，改由页面整页滚动浏览所有记录；`notifyResize` 在窄屏按内容真实高度上报（桌面端保持固定可用高度、表内滚动不变）。底部「清空记录」栏手机端吸底。桌面表格渲染与列字段不变。
- 新增 `ui_mobile_history_test.go` 静态契约测试。

### 1.0.50 手机端底部按钮与指标卡自适应

- **底部操作栏**：`.btn` 增加 `white-space: nowrap`，手机端（≤560px）底部按钮组（立即执行/校验检查/取消/保存）不再把文字拆成「立即执/行」「取/消」，按组自然折行并紧凑排布；窄屏下底栏改为可折行 flex。
- **指标卡**：`360px~520px` 宽度区间指标卡恢复 2 列网格（原为 ≤520px 单列堆叠过高），更短屏幕即可看到配置内容。

### 1.0.49 修复部分勾选种子转往 Transmission 等非 qB 目标长期暂停

- **问题**：2026-12-31 实测 qB 部分勾选种子（如「士兵荣耀」E07 未勾选、E08 已选）经 TorrentTransfer 继承未勾选文件转入 TR 后，TR 停在 `99.65%`（缺 1 个 4MiB 分片）且保持暂停；插件等待 `readyToSeed()`（progress ≥ 0.999 且 amount_left = 0）永不满足，60 次超时后停止跟踪，源任务 qB 保留、TR 遗留暂停任务，后续每轮记录「目标未就绪」。
- **根因**：多文件种子中未勾选文件与已勾选文件共享跨边界分片（实测 E07 尾部 2,366,735 字节 + E08 头部 1,827,569 字节 = 1 个 4 MiB 分片）；qB 按完整分片统计可部分做种，而目标端继承未勾选文件后该分片永远无法凑齐，目标无法达到 100%。
- **修复**：`downloader.file_selection.v1` 的未勾选继承仅对 qB→qB 目标放行；源为部分勾选包（快照 `has_unwanted_files=true`）且目标类型非 qBittorrent 时按「部分勾选跳过」处理并保留源任务（历史详情说明跨文件边界分片原因，按 hash 指纹去重不刷记录）。qB→qB 继承、目标已存在的去重/等待与上游核心逻辑不变。
- 新增 `audit_r5_partial_transmission_test.go`；更新 `audit_r3_test.go` 中继承未勾选文件/导出失败回退用例的目标为 qB 目标，并保留非 qB 跳过回归。

### 1.0.48 接入宿主 #635 结构化 TransferTorrent warning_code（含 #633 修复核对）

- **接入 `downloader.transfer.warning_code.v1`（Issue #635 / PR #637）**：同步 `pluginsdk` vendor 至宿主 `c8f6c3e`；`transferViaHostDetailed` 优先读取 `TransferTorrentResponse.WarningCode` 稳定枚举并分支处理，字段缺失（未宣告能力位的宿主）时保留既有中文 `Message` 文本兜底：
  - `selection_guard_failed`：目标保持暂停、未启动且未 recheck；不补发重检、不进入自动开始/删源队列，保留源任务并记录告警（即使宿主 Message 不再包含旧中文短语也能稳定识别）。
  - `recheck_failed`：仍执行一次有界 `ControlTorrents(recheck)` 补偿；补发成功按干净成功闭环，失败则保留告警；驱动“不支持显式 recheck”仍按能力降级不刷告警。
  - `already_exists_selection_kept` / `start_failed`：Message 省略时用内置中文告警文案兜底，记录到运行历史；`start_failed` 仍纳入待跟踪队列由后续自动开始补偿。
- **#633 核对**：宿主已修复 qB `.pad` Hybrid 快照误报（`has_unwanted_files` 按剔除 `.pad` 字节的有效总大小计算、无法解析时 Fail-Safe 省略，`all_files_complete` 同理）；本插件快照解析不依赖字节差推断，字段省略时保持未知并按现有保守回退处理。
- 新增 `audit_r4_test.go` 覆盖上述 4 类 warning_code（含 Message 为空、不含旧文案与待跟踪队列行为）；上游核心逻辑不变。

### 1.0.47 第三轮终极联动审查更新（宿主 main c89204b / #632 细查）

- **#632 非原子排除路径护栏告警识别**：qB/rTorrent/含 `.pad` Hybrid 目标在文件勾选对齐失败时宿主返回成功回执但保持目标暂停且跳过 recheck；插件不再将其误判为 recheck 失败去补发重检或纳入自动开始/删源队列，改为脱敏透传告警并保留源任务，避免目标重下未选文件后误删源。
- **本地种子回退防护**：宿主导出失败回退本地 `.torrent` + `AddTorrent`（无法继承文件勾选）前，先用 `sourcePartialSelection`（优先快照 `has_unwanted_files`，回退 `.fastresume` `file_priority`）判定部分勾选包，命中则放弃回退并保留源任务。
- **告警透传**：宿主普通告警（目标已存在未覆盖勾选状态、加种告警）脱敏后写入运行记录；继承未勾选文件成功转种时历史详情追加提示；补发重检成功仍按干净成功处理。
- 复核 #632 下部分勾选目标 `readyToSeed()`（`all_files_complete=false` 但 `seeding`/`progress=100` 仍就绪）、`HasHostFeature` 单次探测失败安全降级、直连模式 `.fastresume` 防护与安全删源队列；上游核心逻辑未改动。

### 上游 `plugins.v2` 1.10.5 核心对齐说明

- 基准：`jxxghp_MoviePilot-Plugins/plugins.v2/torrenttransfer` **1.10.5**（非 `plugins/` 下陈旧 1.6）。
- 过滤顺序与上游一致：`nopaths` 目录前缀 → `includecategory` → 空标签分支（`transferemptylabel=true` 时空标签不再被 `nolabels`/`includelabels` 拦截）→ 非空标签先 `nolabels` 后 `includelabels`（包含式全标签匹配）；移除旧版额外硬编码排除 `刷流` 标签的逻辑，仅按用户配置标签过滤。
- 兼容上游配置键 `fromdownloader`/`todownloader`（与 Neo `from_downloader`/`to_downloader` 同步）；路径映射规范化反斜杠、支持根目录 `/` 与空保存目录回退目标根路径。
- 已存在目标但未开启 `deleteduplicate` 或未就绪跳过的任务统一计入 `skipped_exists`；保留上游标签合并（`remainoldtag`）与分类保留（`remainoldcat`）语义、qB 专属 `skipverify` 与源种子 `announce` 缺失时的 `.fastresume` tracker 恢复。
- 保留的 Neo 宿主安全适配（与上游 1.10.5 差异）：目标经宿主 `TransferTorrent` 导出（避免原始种子离开宿主进程），本地 `.torrent` 仅作回退；源删种（含 `deleteduplicate`）延后到目标校验完成且具备 `added_on` 代际保护后执行（上游在入种成功后立即按 hash 删源）；路径匹配使用目录边界而非裸字符串前缀；不硬编码限制目录前缀但保留宿主源 qB 导出约束。

### 1.0.46 本轮更新（接入宿主 #632 文件勾选继承与文件选择能力位）

- **同步 `pluginsdk` vendor 至宿主 `c89204b`（PR #632，Issue #631 修复）**：宿主 `TransferTorrent` 现默认继承源下载器未勾选文件状态（纯 v1 非 `.pad` 的 Transmission 目标在 `torrent-add` 时原子透传 `files-unwanted`；qB/rTorrent/Hybrid 走临时暂停入种 + 路径优先对齐护栏），快照新增 `total_size`/`selected_size`/`has_unwanted_files`/`all_files_complete` 并宣告 `downloader.file_selection.v1` 能力位。
- **按 `downloader.file_selection.v1` 能力位自适应**（`min_core_version` 保持 `1.0.19-0`）：
  - 宿主支持 `downloader.file_selection.v1`：部分勾选种子包**正常转种**，由宿主在入种阶段原子继承未勾选文件，目标端保持未选文件不下载，选中文件校验完整后按原安全队列自动开始与删源（同步修正了宿主 TR `Completed` 字节统计口径，目标 `readyToSeed` 判定准确）。
  - 宿主不支持该能力位（如旧版宿主）或处于直连转种模式：继续保留 1.0.45 的 `.fastresume` `file_priority` 防护跳过，防止目标端重下未选文件导致做种队列卡死。
- 新增 `file_selection.v1` 宿主下部分勾选包正常转种且不提前删源的集成测试，全仓库 14 个模块 `go vet`/`go test` 全部通过。

### 1.0.45 本轮更新（部分勾选种子包防护 / 宿主 #631）

- **部分勾选种子包自动跳过**：qBittorrent 中「只勾选部分集数下载」的多集包（例如订阅 E06 时排除媒体库已有 E05），qB 汇报的 `progress=100%` 与 `*UP` 状态只统计已勾选文件，而 `.fastresume` 中未勾选文件的 `file_priority=0`。此前这类任务会被当作完整做种包转入 Transmission，TR 默认把所有文件设为 `wanted=true` 重下未勾选的集数，导致目标进度长期不到 100%、源种子一直无法安全删除，同时双客户端同 passkey 在线触发站点重复下载告警。
- 现在新增转移前读取源 `.fastresume` 的 `file_priority`：只要存在优先级为 `0` 的未勾选文件即跳过本次新转移（摘要提示「部分勾选跳过 N 个」，运行记录按指纹去重只记一次，不重复刷屏），保留源端做种任务与数据。
- **不影响已存在目标的去重**：若目标下载器中已经存在同一任务且已校验完整，仍按原有 `deleteduplicate` 逻辑正常去重删源（不删除数据文件）；若源 `.fastresume` 不存在/未挂载或解析失败则 fail-open 不拦截；目标已存在的其他任务与待跟踪队列安全删源策略保持不变。
- 宿主桥文件勾选/优先级透传能力缺口与快照未区分未勾选文件的问题已向宿主提交 Issue `4Nest/moviepilot-neo-go#631`。

### 1.0.42 本轮更新（宿主 main 94a9913 / 下一版本预适配）

- **iframe 首屏高度修复**：修复 Bridge v2 握手门禁下初始 `resize` 早于 `ready` 被宿主丢弃、随后被 2 秒同高度节流延迟到约 2–3 秒后才展开的问题（首屏只显示宿主默认高度）。现在高度上报函数在 `readySent` 前直接返回，`sendReadyToHost` 在 v2/窗口两条握手路径成功后均重置 `lastSentHeight`/`lastSentAt` 并立即用 `setTimeout` 补发真实高度；补 `ui_bridge_ready_test.go` 回归测试。
- **Init 触发原因（#563）**：`Init` 读取 `InitRequest.Reason`。`config_convergence` 轮只应用最新配置并计算 `Enabled`/`SidebarNav`/`CronJobs`，跳过 `onlyonce` 消费、`ConfigSave` 与异步启动，避免宿主补发收敛 Init 时重复运行或重复回写；`startup`/`user_save`/`reload` 仍按原语义消费并复位 `onlyonce`；旧宿主 `reason == ""` 保留原有逻辑。`saveConfig`（`/config` 动作或 iframe 保存）路径不变。
- **Init 锁与 30s 预算（#569）**：`Init` 不获取 `runMu`；`runOnceAsync` 只启动 goroutine 调用 `runTransfer`，由后者排队获取 `runMu`，`checkPendingQueue` 使用 `TryLock`（转移执行中直接跳过）；故 `Init` 不等待在途转移或队列校验。`Init` 的 `kvGetWithRetry` 最多 3 次且受 ctx 约束，只读取 3 个 KV 键；`ConfigSave` 仅在消费 `onlyonce` 时发生；`ioMu` 仅覆盖状态迁移/落盘的 KV 写临界区（在途转移主体不持有，`runTransfer` 仅在结束 flush 时获取），不构成长任务锁等待；极端情况下主任务结束时的 flush 可能短暂排在 Init 的迁移写回之后。在途状态隔离已核对：历史仅在内存为空且 `!historyDirty` 时回填，待跟踪队列尊重 `pendingDirty`/`pendingVersion` 且只合并缺失项，别名按 `UpdatedAt` 取新，均不会用 KV 旧值覆盖在途转移进度。无 30s 超时风险。
- **#562/#568/#570/#560 核对**：本插件不订阅 `download.added`/`transfer.complete`，不读取整理历史与 TMDB 元数据，故 #562（`title_is_fallback`）、#568（`media_source`/`media_id`/`episode_group`）、#570（TMDB `Status`/`NextEpisodeToAir`/`LastEpisodeToAir`）无引用、无需消费；#560 涉及的快照 `trackers` 为脱敏 `scheme://host[:port]`，不含 announce 路径/passkey，无法重建 `.torrent`，转移以宿主 `TransferTorrent` 导出优先、本地 `.torrent`+`.fastresume` 兜底，不读取快照 `trackers`，无需接入。

### 1.0.40 宿主 v1.0.17 / 最新 main 契约核对

- **onlyonce 与宿主第二次收敛 Init**：`Init` 在 `ConfigSave` 前复位 `onlyonce=false` 并启动异步运行一次；不登记可被后续 `Init` 取消的 pending 定时任务。宿主 v1.0.17 在 `Init` 内回写配置后补发收敛第二次 `Init`（只带 `onlyonce=false` 的最新配置）时，不会再次消费、重复持久化或重复启动运行。`ConfigSave` 失败时 `Init` 返回错误并恢复内存 `onlyonce=true`；`saveConfig` 失败回滚内存配置且不运行。
- **动作与 UI 超时**：宿主默认动作预算 60s，`/run` 命中内置 10 分钟白名单；`manifest.action_routes` 追加 `/recheck` 600s（与每 2 分钟校验检查 cron 共享 10 分钟预算，涉及多下载器快照 + 目标状态对账 + 启动/删源），`min_role` 保持 `admin`；iframe 侧 `/recheck` 等待 600s。
- **Cron 校验**：改用宿主 v1.0.17 `pluginsdk.ValidateCronExpr`（标准 5 段 Vixie），与宿主一致支持 `jan..dec` / `sun..sat` 大小写不敏感缩写、`0`/`7` 均为周日、严格步长上界与区间跨度、禁止名称与数字混用；此前插件会接受 `*/60 * * * *` 并拒绝宿主可调度的 `0 2 * * mon`。
- **trackers（#537/#560）**：转移由宿主 `TransferTorrent` 导出并写入原始 `.torrent`；本插件仅在宿主导出失败时回退本地 `.torrent`（缺失 `announce` 时按 qB `.fastresume` 恢复 tracker，与上游一致）。快照 `trackers` 为脱敏后的 `scheme://host[:port]`，不含 announce 路径/passkey，不能用于重建可用 tracker；本插件不读取快照 `trackers`（也不读取旧单条 `tracker`）。宿主 main 已由 PR #564 修复 #560（qB 全量 tracker、旧版 qB 回退单条），对「宿主导出优先、`.fastresume` 兜底」的转移路径无行为影响。
- **通知与 Bridge v2**：通知 `MType=资源下载`（v1.0.17 内置分类）并检查投递回执；iframe 已按 Bridge v2 自动协商（nonce + MessagePort + pagehide unload，保留 v1.0.16 兼容），本轮回归核对未发现协议缺口。

### 1.0.39 运行记录页铺满可用高度

- 运行记录页按宿主注入的 `--mp-panel-available-height` 固定高度，历史表格随剩余空间铺满并在表内滚动；页脚「清空记录」位于面板底部。
- 配置页仍按内容自适应高度，切换页签时重新上报 iframe 高度，避免历史页与配置页之间残留大块空白。

### 1.0.38 旧代际队列隔离与持久化一致性

- 旧代际待跟踪记录清理按源下载器隔离，并移到待跟踪对账之前执行；其它下载器同 hash 的任务不会被误清，旧队列也不会先进入自动开始/删源分支。
- 待跟踪 hash 集合只匹配当前源下载器，且旧代际记录不再阻塞新任务转种。
- Init 迁移写回增加版本校验，pending 与别名 flush 统一由 `ioMu` 串行化；无宿主时不消费脏标记，避免并发变更丢失持久化。

### 1.0.37 宿主契约与逻辑审计修复

- 完成源码、上游 V3 与宿主 main 契约审计；修复状态持久化、能力探测、错误处理与下一版本兼容问题，保持原有业务逻辑不变。

## 功能

- 基于宿主 `HostClient` 的 `ListDownloaders` / `TransferTorrent` 读取源种子并创建目标任务
- 支持源 / 目标下载器选择与路径映射
- 标签与分类过滤、重复检测可配置是否删除重复项
- 目标校验通过后自动开始；维护待跟踪队列，避免不可逆操作
- 支持删除源种子、转移运行记录
- 定时任务：
  - `TorrentTransferJob`（默认 `0 2 * * *`）定时执行转移
  - `TorrentTransferCheckJob`（默认 `*/2 * * * *`）周期检查转移队列
- 通知：通过宿主 `notify:send` 发送转移结果
- 配置界面：`ui.mode: hybrid`（`mount_protocol: iframe`），`ui/index.html` 提供配置页与运行记录页
  - 「配置」与「运行记录」为独立页签，支持 `#history` hash 定位
  - 适配宿主亮/暗主题与自定义主题令牌
- 支持 `sidebar_nav` 侧边栏入口

## 权限

`kv:read`、`kv:write`、`config:read`、`config:write`、`notify:send`、`downloader:read`、`downloader:write`、`ui:esm`

## 动作接口

| 动作 | 说明 |
| --- | --- |
| `/run` | 立即执行一轮转移 |
| `/recheck` | 执行转移队列校验检查 |
| `/state` | 查看运行状态与运行记录 |
| `/config` | 读取 / 保存配置 |
| `/clear` | 清空运行记录 |

## 目录

```text
plugins/torrent-transfer/
├── manifest.yaml
├── main.go
├── internal/          下载器与 webui 辅助
├── ui/index.html      hybrid 配置页
├── torrenttransfer    Linux amd64 二进制
└── torrent-transfer-linux-amd64.tar.gz
```

## 说明

Neo `HostClient` 未提供统一的跨下载器删除源任务、种子文件导出和实时进度字段，因此源任务默认保留，避免不可逆操作；v1.0.17 起快照提供脱敏 `trackers`（main 已由 PR #564 修复为 qB 全量），但不含 announce 路径/passkey，不能用于重建可用 tracker，本插件仍以宿主 `TransferTorrent` 与 `.fastresume` 回退为准；复杂过滤、重复检测、历史和通知按宿主能力补齐。

### 1.0.36 宿主 Bridge v2/v1 自动协商

- 宿主 #501 / PR #511 将社区 iframe bridge 升级为 Bridge v2：main / 下一正式版只接受 `version: 2` + per-document `nonce`，并在 `ready` 时转移 `MessagePort`；`v1.0.16` 仍为 v1（无 nonce、window 通道）。
- `ui/index.html` 按 URL hash 的 `mp_bridge_nonce` 自动协商：有 nonce 时以 `version: 2` 握手并转移 `MessageChannel` 专属端口、`pagehide` 发送 `unload`；无 nonce 时保持 `version: 1` / `window.postMessage`；兼容两代宿主，无需提高 `min_core_version`。

### 1.0.35 宿主联动修复

- iframe 桥接兼容：`ui/index.html` 从 URL hash 读取宿主下发的 `mp_bridge_nonce` 并随 `ready`/`resize`/`request` 回传；兼容宿主 v1.0.16（无 nonce）与强制 nonce 的宿主 main。
- 说明：宿主 v1.0.16 起 `DeleteTransferHistory(delete_src=true)` 不再隐式删种、`delete_strm` 显式控制 STRM；本插件当前未调用整理历史删除。
