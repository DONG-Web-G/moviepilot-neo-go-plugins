# 下载任务分类与标签（DownloadSiteTag）

MoviePilot Neo Go binary 插件，移植自 MoviePilot V3 插件「下载任务分类与标签」。

| 项 | 值 |
|---|---|
| 插件 ID | `DownloadSiteTag` |
| 显示名 | 下载任务分类与标签 |
| 存储命名空间 | `DownloadSiteTag` |
| 插件版本 | `1.0.0` |
| 二进制 | `downloadsitetag`（Linux amd64，静态） |
| 最低宿主版本 | `1.0.16` |
| 插件作者（移植） | `DONG-Web-G` |
| 上游 | `jxxghp/MoviePilot-Plugins` main `10b38db994dfffc3ad1dc712515448cc475603f3`，`plugins.v3/downloadsitetag/__init__.py`，`plugin_version=3.3.1`，上游作者「叮叮当」（`https://github.com/cikezhu`） |

上游插件描述：自动给下载任务分类与打站点标签、剧集名称标签。

## 功能概览

1. **按下载历史补全标签/分类**（上游 `_complemented_history`）
   - 只处理配置的下载器（`downloaders`，对应 V3 的已启用下载器集合）。
   - 按 `added_on`（Transmission/rTorrent 为 `added_date`）升序稳定排序，先处理原始种子；同一 `(size, name)` 的辅种（无下载历史）沿用原始种子的下载历史视图并清空站点名，避免给辅种误打原始站点标签。
   - 站点标签：下载历史 `torrent_site` → 若种子已带任意站点索引名标签则不再添加 → 否则遍历全部 tracker，套用 tracker 映射并按域名反查站点 → 仍无法识别且无媒体身份/未开启识别兜底时跳过。
   - 剧名标签：下载历史 `title`；无历史且同时开启「自动剧名标签」+「无历史种子识别剧名」时，从资源名识别媒体标题。
   - 分类（仅 qBittorrent）：`enabled_category` 且种子当前无分类且历史有 `type` 时设置；电影 → 电影分类；其它非空类型 → TMDB 题材含 16 则动漫分类，否则电视分类。仅 TMDB 主身份（`tmdbid>0`）且类型为电视剧时查询 TMDB 题材。
   - 前缀与旧标签迁移：`site_prefix`/`media_prefix` 非空时写入带前缀标签，并清理「裸站点名/裸剧名」这一种明确旧形式（不做 `endswith` 泛化清理，避免误删第三方插件标签，与上游 3.3.1 一致）。
   - 只写入真正变化的标签/分类：先从待写标签中去除种子已有标签；分类与现有分类相同则不写；三者均无变化则跳过。
2. **新下载事件即时打标签**（上游 `download_added`）
   - 订阅 `download.added`；按事件声明的下载器（不是默认下载器）处理，仅处理配置中且已连接的下载器。
   - 站点标签、剧名标签、分类与上游事件路径一致；事件路径不检查已存在的标签/分类（上游亦如此）。
3. **媒体标题识别与缓存**（上游 `_recognize_media_title`）
   - 先本地解析资源名的 `name/year/type`，按 Python 兼容键 `["name", "year", "type"]` 存入 KV `MediaTitleCacheV2`。
   - 未命中时调用宿主 `RecognizeMedia`，成功缓存 `{"title": ..., "names": [...]}`；空结果缓存 `{}`（避免重复调用）；识别异常**不**写入缓存（后续可重试）。
   - 命中缓存/新识别后，按 `[title, *names]` 顺序检查种子已有标签（同时检查裸标签与带 `media_prefix` 标签），已有别名则沿用，避免同一媒体重复打多语言标签。
4. **qB / Transmission / rTorrent 标签与分类行为**
   - qBittorrent：先按需 `mode=remove` 移除旧标签，再 `mode=append` 追加新标签，最后单独设置分类（仅 `mode=""` + `category`，不触碰标签）。分类失败时记录上游同款告警并重试一次；宿主在 qB 返回 409 时会自动创建分类再重试，等价上游 `createCategory` 兜底。
   - Transmission / rTorrent：按「原始标签 ∪ 新标签 − 待删标签」整体 `mode=set` 写回；不设置分类（上游非 qB 分支忽略 `_cat`）。
5. **自动删除未使用标签**（上游 `_task_del_unused_tags` / `_del_unused_tags`）
   - 保留 `enabled_del_tags` 配置、每 5 分钟清理任务、初始化调用与每轮扫描后清理路径。
   - **当前宿主缺口（Issue #533）**：无标签定义清册/删除与 qB 增量事件 API。插件诚实降级：只输出一次明确告警，不伪造删除、不静默关闭功能；代码内保留未来宿主扩展接口（`ListDownloaderTags`/`DeleteDownloaderTags`）与基于种子快照差集的 RID 等价触发路径，宿主补齐后可直接启用。
6. **配置界面**
   - 逐项复刻上游 `get_form()` 的 Vuetify 组件树：字段顺序、VRow/VCol 的 `cols/md` 比例、VSwitch/VCheckboxBtn/VTextField/VSelect/VTextarea/VAlert 的 label/placeholder/hint/items/默认值、3 处 VAlert 文案与位置、tracker 映射默认文本均一致。
   - 上游 `get_page()` 返回 `None`，本插件**没有**详情页/页头/导航/页签；iframe 内只渲染配置表单与 V3 配置页外层的「取消/保存」动作栏。
   - 使用最小 Vuetify 语义渲染器按内嵌组件树生成 DOM；`downloaders` 的 items 为运行时数据（对应上游 `DownloaderHelper().get_configs()`），由 `GET /state` 提供。
   - Bridge v2/v1 自动协商：URL hash 有 `mp_bridge_nonce` 时使用 v2 + `MessageChannel`/`MessagePort` 通道，无 nonce 时回退 v1 + `window.postMessage`；支持 `ready`/`request`/`response`/`theme`/`resize`/`unload`、`pagehide` 卸载、宿主 `--mp-panel-available-height` 与主题 token。无外链资源、无 `window.confirm/alert/prompt`、无 `localStorage/sessionStorage`。

## 配置项（与上游完全一致）

| 配置键 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `enabled` | bool | `false` | 启用插件 |
| `enabled_tag` | bool | `true` | 自动站点标签 |
| `enabled_media_tag` | bool | `false` | 自动剧名标签 |
| `enabled_category` | bool | `false` | 自动设置分类 |
| `onlyonce` | bool | `false` | 补全下载历史的标签与分类（一次性任务）；保存/启动后复位并立即执行一次 |
| `enabled_del_tags` | bool | `false` | 自动删除未使用标签（当前宿主降级，见 Issue #533） |
| `enabled_media_recognize` | bool | `false` | 无历史种子识别剧名 |
| `site_prefix` | string | `""` | 站点标签前缀 |
| `media_prefix` | string | `""` | 剧名标签前缀 |
| `downloaders` | string[] | `[]` | 下载器（多选；仅已启用下载器会出现在选项） |
| `interval` | string | `计划任务` | 定时任务：`禁用` / `计划任务` / `固定间隔` |
| `interval_cron` | string | `5 4 * * *` | 计划任务设置（5 段 cron） |
| `interval_time` | string | `"6"` | 固定间隔设置（每 N 小时/分钟；分钟最小 5） |
| `interval_unit` | string | `小时` | 单位：`小时` / `分钟` |
| `category_movie` | string | `电影` | 电影分类名称 |
| `category_tv` | string | `电视` | 电视分类名称 |
| `category_anime` | string | `动漫` | 动漫分类名称 |
| `tracker_mappings_str` | string | 见下 | Tracker 域名映射规则 |

默认 tracker 映射文本（与上游 `_tracker_mappings_default` 逐字一致）：

```text
chdbits.xyz -> ptchdbits.co
agsvpt.trackers.work -> agsvpt.com
tracker.cinefiles.info -> audiences.me
# 格式说明：tracker域名 -> 映射域名
# 使用 -> 作为分隔符
# 每行一个映射规则，空行和以#开头的行会被忽略
# 站点管理中必须存在对应的域名才能生效
```

映射解析：支持 `->`、`→`、`:`、`：` 与空格分隔；`#` 开头与空行忽略；用户规则覆盖同名默认规则（保留默认位置），新规则追加。默认映射始终保留（与上游一致）。

## 与上游源码对应关系

| 上游函数/常量 | 本插件实现 |
|---|---|
| `init_plugin` | `plugin.go:initWithHost`、`config.go:applyConfigMap` |
| `service_infos` | `host.go:loadServices` |
| `get_service` | `plugin.go:cronJobs` + `restartFixedIntervalScheduler`（计划任务/清理走宿主 cron，固定间隔走进程内定时器） |
| `get_api` / `get_command` | 上游为空；额外提供 `/config`、`/state`、`/options`、`/ping` 供 iframe 与宿主使用 |
| `_complemented_history` | `history.go:runComplementedHistory`、`processHistoryTorrent` |
| `_generate_site_tag` / `_generate_media_tag` | `torrent.go` |
| `_recognize_media_title` | `history.go:recognizeMediaTitle` + `meta.go` 本地解析 |
| `_genre_ids_get_cat` | `torrent.go:genreIDsGetCat` |
| `_parse_tracker_mappings` | `tracker.go:parseTrackerMappings`/`resolveTrackerMappings` |
| `_torrent_key` / `_torrents_sort` / `_get_hash` / `_get_trackers` / `_get_label` / `_get_category` | `torrent.go` |
| `_set_torrent_info` | `history.go:setTorrentInfo` |
| `_task_del_unused_tags` / `_del_unused_tags` | `history.go:taskDelUnusedTags`/`delUnusedTags`（宿主缺口降级 + 可选扩展） |
| `download_added` | `event.go:OnEvent`/`handleDownloadAdded`（异步） |
| `get_form` | `ui/index.html` 内嵌 `UPSTREAM_FORM_TREE` + `UPSTREAM_FORM_DEFAULTS` 与最小 Vuetify 渲染器 |
| `get_page` | 无（上游 `pass`，不创建详情页/侧栏） |
| `stop_service` | `plugin.go:Stop`（停止定时器并取消在途扫描/事件） |
| `str_to_number` | `config.go:strToNumber` |
| `custom_intersection` | `tracker.go:customIntersection`（保留上游算法，当前主流程未使用） |

## 调度实现说明

- **计划任务**：`interval=计划任务` 时通过宿主动态 cron（job ID `DownloadSiteTag`）按 `interval_cron` 触发；宿主 cron 为 5 段标准 cron、按分钟检查。
- **固定间隔**：宿主 `CronJobSpec` 只支持 cron 表达式，无法精确表达任意 N 分钟/小时；本插件在进程内按真正 interval 触发（首次等待一个完整间隔，之后循环）。保留上游规则：单位小时时 `<=0` 不调度并告警；单位非小时按分钟处理，`<5` 钳制为 5 并记录上游同款日志「启动定时服务: 最小不少于5分钟, 防止执行间隔太短任务冲突」。
- **删除未使用标签**：`enabled_del_tags` 时注册 `DeleteUnusedTags`（`*/5 * * * *`），初始化时也会调用一次；与上游「每 5 分钟」一致。
- **一次性任务**：`onlyonce` 保存/启动后复位为 `false` 并持久化，延迟 3 秒执行一次补全。
- 动态 cron 通过 `InitResponse.CronJobs` 与 `RuntimeStatus` 以三态语义上报（禁用时返回非 nil 空切片清空动态任务）；宿主在插件通过能力桥更新配置后会立即同步运行态。

## 宿主能力适配与缺口（Issue 关联）

完整证据与建议契约见 `_port-upstream/downloadsitetag_host_gaps.md`。相关 Issue：**#533**（标签清册/清理与 qB 增量）、**#537**（tracker 列表 / `download.added` 上下文 / 下载历史媒体身份）、**#538**（识别别名与动漫题材配置）。链接：[#533](https://github.com/4Nest/moviepilot-neo-go/issues/533)、[#537](https://github.com/4Nest/moviepilot-neo-go/issues/537)、[#538](https://github.com/4Nest/moviepilot-neo-go/issues/538)。

| 缺口 | Issue | 本插件降级/适配 |
|---|---|---|
| qB 标签定义清册/清理与 `sync_maindata` 增量能力 | #533 | 保留配置、5 分钟任务、扫描后清理与初始化调用；当前宿主无能力时只记录一次明确降级告警；保留可选扩展接口与快照差集触发路径，不伪造成功 |
| 下载器快照完整 tracker 列表（rTorrent 当前无 tracker） | #537 | 优先使用宿主单 `tracker`；若未来快照提供 `trackers` 数组（字符串或 `{url|announce,tier}`）自动遍历全部 tracker；无 tracker 时回退历史/已有标签 |
| `download.added` 缺少 `site_name`/`media_type`/`genre_ids`（领域 payload 有 site/type，但插件 DTO 白名单丢弃；`genre_ids` 领域 payload 也没有） | #537 | 站点：payload 可选字段 → 下载历史 `torrent_site` → 快照 tracker 映射；标题：payload → 历史 → 下载上下文；类型：payload → 历史 → 下载上下文 → 季集字段推断；题材：payload 可选 `genre_ids` → TMDB（`tmdbid>0`）→ 无 tmdbid 时识别兜底；事件处理异步，避免 2 秒事件投递超时 |
| 下载历史缺少 `media_source`/`media_id` | #537 | 以 `tmdbid>0` 推断 TMDB 主身份；仅 `tmdbid>0 && type==电视剧` 时查询 TMDB 题材；README/缺口报告说明非 TMDB 主身份带辅助 `tmdbid` 的边界差异 |
| `MediaRecognizeResponse` 缺少 `names` 别名列表 | #538 | 以 `[title, en_title, original_title]` 作为别名集合沿用；无法覆盖的港台/其他译名回退标准标题 |
| `ANIME_GENREIDS` 系统配置不可见 | #538 | 固定使用上游默认 `[16]`（TMDB Animation）；不新增非上游配置项 |
| 本地 `MetaInfo` 解析 | 非宿主缺口 | Neo 无独立本地解析 API；插件用轻量解析器近似 `MetaInfo.name/year/type` 决定缓存身份，识别本身调用宿主 `RecognizeMedia`。极端资源名可能导致缓存键与上游不同（多一次识别或缓存未命中），不影响标签语义；README 明示 |
| 站点/域名匹配 | 非缺口 | `ListSites` 返回全部已配置站点（含停用），等价上游 `get_indexers()` 的「全部已配置站点」用法；tracker 域名按精确域名或标签边界子域匹配（近似上游 `get_url_domain` 归一效果） |

### 明确未声明的权限

- **不声明 `transfer:read`**：本插件不调用 `/host/v1/transfer/*`；下载历史接口由 `downloader:read` 保护（宿主 `host_bridge_phase2.go:548`），已核对。
- 不声明 `notify:send`、`net:fetch`、`site:fetch`、`event:emit`：上游无通知、直连外网、站点抓取或自定义事件发布需求，遵循最小权限。
- 声明：`kv:read`、`kv:write`、`config:read`、`config:write`、`downloader:read`、`downloader:write`、`site:read`、`metadata:read`、`media:recognize`、`ui:esm`。

## 界面还原说明

- `ui/index.html` 以 `UPSTREAM_FORM_TREE` / `UPSTREAM_FORM_DEFAULTS` 保留上游 `get_form()` 的组件树与默认数据；测试会解析并逐项校验 12 行布局、每行列比例、字段顺序、label/placeholder/hint/items/rows、VAlert 文案与位置、默认值与 tracker 默认文本。
- 渲染器为最小 Vuetify 语义实现：`VForm/VRow/VCol/VSwitch/VCheckboxBtn/VTextField/VSelect/VTextarea/VAlert`，按 Vuetify 12 列栅格（`cols`/`md`，md 断点 960px）、56px outlined 字段、tonal info alert、chips 多选与下拉菜单。
- 仅额外保留 V3 配置页外层的「取消/保存」动作栏（上游配置页由宿主提供保存动作；Neo iframe 需自备才能保存配置）；没有详情页/页头/导航/页签。
- 多选 `downloaders` 对应上游 `multiple + chips + clearable`，选项来自宿主 `GetMetadataOptions`（已启用下载器），与上游 `DownloaderHelper().get_configs()` 等价。
- 无外部脚本/字体/样式；主题通过宿主 `theme`/token 注入，支持 `--mp-panel-available-height` 与 resize 上报。

## 文件结构

```text
download-site-tag/
├─ main.go                 # pluginsdk.Serve(NewPlugin())
├─ plugin.go               # 生命周期、动态 cron、固定间隔定时器、HTTP proxy/动作
├─ config.go               # 全部配置项、默认值、解析/回写
├─ tracker.go              # tracker 映射、站点目录、域名归一、Python 兼容缓存键
├─ torrent.go              # 快照种子视图、排序、标签/分类辅助
├─ meta.go                 # 本地资源名解析（缓存身份近似 MetaInfo）
├─ history.go              # 历史补全算法、setTorrentInfo、识别缓存、未使用标签清理
├─ event.go                # download.added 事件异步处理
├─ host.go                 # hostAPI 接口、下载器服务视图、可选标签清册扩展接口
├─ *_test.go               # 配置/映射/解析/历史/事件/调度/HTTP/UI/manifest 测试
├─ manifest.yaml
├─ ui/index.html
├─ downloadsitetag         # Linux amd64 二进制（构建产物）
└─ README.md
```

## 构建与测试

在 `plugins/download-site-tag` 目录（使用工作区 Go 1.27.5 与本地 vendor SDK）：

```powershell
$root='C:\Users\华为\Documents\deepseek-harness\default-workspace'
$env:TMP=Join-Path $root '.t'; $env:TEMP=$env:TMP
$env:GOCACHE=Join-Path $root '.gocache-downloadsitetag'
$env:GOMODCACHE=Join-Path $root '.gomodcache-downloadsitetag'
$env:GOSUMDB='off'; $env:CGO_ENABLED='0'
$go=Join-Path $root '.toolchain\go1.27.5\bin\go.exe'
Push-Location (Join-Path $root 'moviepilot-neo-go-plugins\plugins\download-site-tag')
& $go test -mod=mod -count=1 -timeout=300s -v ./...
& $go vet -mod=mod ./...
$env:GOOS='linux'; $env:GOARCH='amd64'
& $go build -mod=mod -trimpath -ldflags '-s -w' -o downloadsitetag .
Pop-Location
```

本次交付验证结果：

- `go test -mod=mod -count=1 -timeout=300s -v ./...`：**88 个顶层测试函数（含子用例共 139 项）PASS / 0 FAIL / 0 SKIP**（短 TMP 工作区 `.t`，无意外跳过）
- `go vet -mod=mod ./...`：通过
- Linux amd64 构建成功：`downloadsitetag`，大小 `8171680` 字节，ELF magic `7F454C46`
- UI：内嵌组件树 JSON 合法、JS 通过 Node 语法检查、无外链/原生弹窗/存储访问

测试覆盖：配置默认值与解析/回写、tracker 映射解析/合并/顺序、域名与站点目录、排序/去重/辅种、站点标签/剧名标签/分类生成与旧标签迁移、动漫分类、无历史识别缓存（成功/空结果/异常/别名/前缀）、qB 与 TR 标签写入顺序与分类重试、事件字段与历史/tracker/TMDB/识别兜底、禁用/计划任务/固定间隔/清理任务/onlyonce、HTTP `/state`/`/config`/`/options`、UI 布局与 Bridge 契约、manifest 与 YAML 一致性。

## 已知限制与风险

1. **标签清册清理不可用**（Issue #533）：当前宿主下 `enabled_del_tags` 只记录降级告警；需要在宿主补齐 `ListDownloaderTags`/`DeleteDownloaderTags`（或等价能力）后启用。
2. **事件上下文依赖回查**（Issue #537）：`download.added` 的站点/类型依赖下载历史、下载上下文、快照 tracker 与 TMDB/识别兜底；极端情况下（历史与上下文均不可用、无 tracker）可能少打站点标签或动漫分类。事件为异步处理且宿主投递为至多一次（2 秒硬超时），极端并发下仍可能因队列满丢事件（宿主语义）。
   - 另：宿主事件脱敏在 `title` 为空时会回退为 `torrent_title`；若上游 `media_info.title` 为空，上游不会打剧名标签，而本插件可能按宿主 DTO 把资源名当作标题。该边界来源于宿主 DTO 语义，已在缺口报告记录。
3. **完整 tracker 列表缺失**（Issue #537）：当前只对 qB 单 `tracker`/TR 单 tracker 生效，rTorrent 完全无 tracker；多 tracker 种子可能无法命中站点。
4. **历史媒体身份推断**（Issue #537）：以 `tmdbid>0` 近似 `media_source == TMDB`；非 TMDB 主身份带辅助 `tmdbid` 时可能多查一次 TMDB 题材，动漫判定存在边界差异。
5. **识别别名与动漫题材配置**（Issue #538）：仅用 `title/en_title/original_title` 做别名沿用；`ANIME_GENREIDS` 固定 16。
6. **本地解析近似**：复杂/非标准资源名可能与 MoviePilot `MetaInfo` 结果不同，影响 `MediaTitleCacheV2` 键与识别类型提示；不影响已识别标题标签的基本语义。
7. **固定间隔调度**：由插件进程内定时器实现（非宿主 cron），插件进程重启会重新开始一个完整间隔；与上游 APScheduler 在 V3 进程内的行为等价但宿主侧不可见为 cron 任务。
8. **qB 分类自动创建**：由宿主 `SetTorrentCategory` 在 409 时自动 `createCategory` 并重试（`qbittorrent.go:1537+`）；插件保留失败告警与一次重试，但不再直接调用 `createCategory`（宿主未暴露该 API）。
