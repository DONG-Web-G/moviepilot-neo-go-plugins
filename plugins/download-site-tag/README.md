# 下载任务分类与标签（DownloadSiteTag）

MoviePilot Neo Go binary 插件，移植自 MoviePilot V3 插件「下载任务分类与标签」。

| 项 | 值 |
|---|---|
| 插件 ID | `DownloadSiteTag` |
| 显示名 | 下载任务分类与标签 |
| 存储命名空间 | `DownloadSiteTag` |
| 插件版本 | `1.1.7` |
| 二进制 | `downloadsitetag`（Linux amd64，静态） |
| 最低宿主版本 | `1.0.19+` |

> **第二轮当前基线（宿主 `6549ec6` 及之后）**：本插件只面向最新宿主原生契约，不再兼容 v1.0.17 等旧宿主；最低宿主版本由发布方统一提升为 `1.0.19-0`（`manifest.yaml` 的 `version`/`min_core_version` 本次未手改）。已删除的旧宿主兼容包括：非 qB 标签预拆逗号/小写折叠与读回探测降级、`SyncDownloaderChanges` 能力不支持时的 TTL 全量降级、`ListDownloaderTags` 的 501 特殊降级、空 `InitRequest.Reason` 的 `tryPreserveConvergedOnlyOnce` 启发式。下文早期版本段落中涉及“旧宿主回退/字段缺失降级”的表述均以本基线为准。
| 插件作者（移植） | `DONG-Web-G` |
| 上游 | `jxxghp/MoviePilot-Plugins` main `bce555afa531fb39dfa8949e0a31bc8619e69a7d`，`plugins.v3/downloadsitetag/__init__.py`，`plugin_version=3.4.0`，上游作者「叮叮当」（`https://github.com/cikezhu`） |

上游插件描述：自动给下载任务分类与打站点标签、剧集名称标签。

### 1.1.7 手机端小屏布局补充

- 新增 `@media (max-width: 640px)` 小屏规则：收紧页面与 Vuetify 行/列负边距（`.wrap`、`.v-row`、`.v-col`）、操作按钮栏允许折行且按钮文字不换行、Toast 最大宽度限制在 92% 视口内，避免窄屏按钮挤压/提示框超宽。主题沿用宿主 CSS 令牌映射。

### 1.1.6 第三轮终极联动审查更新（宿主 main c89204b）

- **配置保存迁移宿主 CAS**：`hostAPI` 移除 `ConfigSave`/旧 `ConfigGet`，`initWithHost` 初始化脏写与 `/config` 保存改用 `saveConfigCAS`（`ConfigGetWithRevision` + `ConfigSaveIfMatch`，以宿主最新配置为基线保留未知键与原始 `interval_*` 形态、412 冲突重试 4 次、缺 revision 拒绝，绝不回退整表覆盖）。
- 新增 CAS 回归测试（冲突重读合并与未知键保留、缺失修订版本拒绝、非冲突错误不重试不改内存）；复核 `SetTorrentTags`/`SyncDownloaderChanges`/`ListDownloaderTags`/`DeleteDownloaderTags` 与 `config_convergence` 收敛语义、前端路由与字段一致。

## 功能概览

1. **按下载历史补全标签/分类**（上游 `_complemented_history`）
   - 只处理配置的下载器（`downloaders`，对应 V3 的已启用下载器集合）。
   - 按 `added_on`（Transmission/rTorrent 为 `added_date`）升序稳定排序，先处理原始种子；同一 `(size, name)` 的辅种（无下载历史）沿用原始种子的下载历史视图并清空站点名，避免给辅种误打原始站点标签。
   - 站点标签：下载历史 `torrent_site` → 若种子已带任意站点索引名标签则不再添加 → 否则遍历全部 tracker，套用 tracker 映射并按域名反查站点 → 仍无法识别且无媒体身份/未开启识别兜底时跳过。qB 快照只有单 tracker；有下载历史行时，若快照 tracker 未解析出站点，会用 `GetDownloadContext.Trackers` 合并后重试；无历史辅种无法取得 qB 全量 tracker，仍受宿主限制（记录受限 WARN，见“已知限制”第 3 条）。
   - 剧名标签：下载历史 `title`；无历史且同时开启「自动剧名标签」+「无历史种子识别剧名」时，从资源名识别媒体标题。识别成功由宿主 `Recognized=true` 确认；仅本地解析/确认无匹配写入 `{}` 负缓存且不打标签（下一轮命中负缓存不再重试），降级/宿主错误不缓存并下一轮重试（见功能概览第 3 点）。若宿主把未识别/无标题下载的 `title` 回退为种子资源名（与 `torrent_name` 完全一致），插件在生成媒体标签前用本地解析片名做保守清洗：解析为空或仅得到季/集标记时保留原值；正常媒体标题不改。事件路径已消费宿主 #562 的 `title_is_fallback`（见功能概览第 2 点）；下载历史仍无回退标记，历史路径继续按 `title == torrent_name` 清洗（见“已知限制”第 2 条）。
   - 分类（仅 qBittorrent）：`enabled_category` 且种子当前无分类且历史有 `type` 时设置；电影 → 电影分类；其它非空类型 → TMDB 题材含 16 则动漫分类，否则电视分类。仅 TMDB 主身份（宿主投影的 `media_source` 归一后为 TMDB 且 `media_id` 非空）且类型为电视剧时查询 TMDB 题材；显式非 TMDB 身份即使带辅助 `tmdbid` 也不查询（与上游 `_DownloadHistoryView.from_record` 一致）。注意：宿主 `ListDownloadHistory` 会先按显式 `media_source`/`media_id`，缺失时按 `tmdbid > doubanid > bangumiid > anilistid > imdbid` 投影身份，插件消费投影结果（不再自行用 `tmdbid` 推断）；因此只有 `tmdbid` 的旧记录在宿主侧也会得到 TMDB 身份，并非“按空处理”。历史补全与上游一致：TMDB 查询失败/无数据时题材为空，按“空→电视”写入（这是最终判定路径）；事件路径在题材不可得时不会提前写入，交由历史扫描修正。
   - 前缀、站点别名与旧标签迁移：站点标签先按 `site_tag_aliases`（每行 `原站点名 -> 标签别名`）替换别名，再拼接 `site_prefix`；站点索引标签集合（含 `JackettIndexers`）同样按别名+前缀生成。站点旧标签清理仅在 `enabled_tag=true` 且站点名非空时执行，只移除种子已有的「裸站点名」或「当前前缀+原站点名」（排除当前别名标签，排序确定化）；剧名仅清理明确的「裸剧名」旧形式，不做 `endswith` 泛化清理，避免误删第三方插件标签（与上游 3.4.0 一致）。事件即时打标签同样应用站点别名。
   - 只写入真正变化的标签/分类：先从待写标签中去除种子已有标签；分类与现有分类相同则不写；三者均无变化则跳过。
2. **新下载事件即时打标签**（上游 `download_added`）
   - 订阅 `download.added`；按事件声明的下载器（不是默认下载器）处理，仅处理配置中且已连接的下载器。
   - 宿主 v1.0.17（#537）直接透传事件上下文：`site_name`、`media_type`、`genre_ids`、`media_source`、`media_id`。插件优先直接使用这些字段，仅在字段缺失时回退：站点 → 下载历史 `torrent_site` → 快照 `trackers`（qB 仅单 tracker；快照未解析出站点时复用/调用 `GetDownloadContext.Trackers` 合并重试）映射；标题 → 下载历史 → 下载上下文；类型 → 下载历史 → 下载上下文 → 季集字段推断；身份 → 下载历史 → 下载上下文（成对有效；空或 `"0"` 同时清空）；`tmdbid` → 历史 → 下载上下文。字段齐全时不回查历史/下载上下文。宿主 main（#562）新增 `title_is_fallback`：为 `true` 时 `title` 只是回退资源名/兜底片名，事件路径改用 `torrent_title` 本地解析干净片名，并把 `title_year` 作为 `RecognizeMedia` 年份提示；`title_is_fallback=false`（宿主省略该键）时按正常标题处理。
   - 站点标签、剧名标签与上游事件路径一致；事件路径不检查已存在的标签/分类（上游亦如此）。分类仅在题材“确定可得”时写入，题材不可得时跳过并留给历史扫描修正（B1），避免把动漫永久锁成“电视”。
   - 题材仅在“确定可得”时写分类：payload 显式 `genre_ids`（含空列表，视为已知）→ 字段缺失时在 `tmdbid>0` 下查 TMDB（辅助身份，即使显式 `media_source` 非 TMDB 也查询）→ 仍缺失且有标题时识别兜底（要求 `Recognized=true` 且返回非空 `GenreIDs`；`Degraded=true` 记录 WARN（含 `error_code`）并跳过；仅本地解析/确认无匹配不可用）。`RecognizeMedia` 请求携带 `Year` 提示：优先 `title_year` 的 “ (YYYY)” 后缀，其次 `torrent_title` 本地解析年份（旧宿主无 `title_year` 时仍按资源名解析）。若 `tmdbid==0` 且主身份为 TMDB、`media_id` 为数字，用 `media_id` 补 `tmdbID`。TMDB 只补题材，不覆盖事件/历史给出的来源、站点或标题标签。当前宿主 `DownloadAddedEventData` 已通过自定义 `MarshalJSON` 实现 `genre_ids` 三态：nil 省略键、非 nil 空切片显式输出 `"genre_ids":[]`（插件 `payloadGenreIDs` 将其视为已知无题材并判为非动漫），Web/MCP 等上游已知题材路径会透传；上游本身未提供题材（键缺失）时才走 TMDB/识别兜底，失败时按 B1 跳过分类并等待历史扫描。
   - 任一兜底失败都会记录带 `downloader`/`hash` 的 WARN，不伪造数据。
   - 事件写入 TR/rTorrent 标签时，站点先用事件快照/context trackers 解析，写入前会像上游 `_set_torrent_info(_torrent=None)` 一样按 hash 重查下载器最新快照，保留其它插件在事件处理期间新增的标签。qB 走 remove/append/category，不使用原始标签快照。
3. **媒体标题识别与缓存**（上游 `_recognize_media_title`）
   - 先本地解析资源名的 `name/year/type`，按 Python 兼容键 `["name", "year", "type"]` 存入 KV `MediaTitleCacheV2`。
   - 未命中时调用宿主 `RecognizeMedia`，直接消费宿主 v1.0.17 的识别信号（#552）：
     - `Recognized=true`：命中真实元数据身份，缓存 `{"title": ..., "names": [...]}`（`names` 取 `Title`/`EnTitle`/`OriginalTitle` 去重）并返回标题打剧名标签；若已识别但标题为空，按上游缓存 `{}`（避免每轮重复识别），不打标签。
     - `Recognized=false && Degraded=false`：确认无匹配（包含仅本地解析），写入 `{}` 负缓存并返回空，不打剧名标签（与上游一致）。
     - `Recognized=false && Degraded=true`：元数据瞬时异常/不可用，记录 WARN（含 `error_code`），不写缓存、返回空，下一轮扫描重试。
     - 宿主返回 error：记录 ERROR，不写缓存，下一轮扫描重试。
   - **负缓存已恢复**：命中 `{}`（含旧版本遗留的空对象缓存条目）直接按“无匹配”返回，不删除重识别、不打标签；旧版本已写入的非空标题缓存继续兼容使用（`MediaTitleCacheV2` 键与条目格式不变）。
   - **KV 读取失败不污染缓存**：`MediaTitleCacheV2` 仅在 `KVGet` 成功（`err==nil`，found 真/假均算成功）后才标记已加载；读取失败时本轮跳过该种子的识别、也不写缓存（对齐上游 `get_data` 异常冒泡跳过该种子），下次扫描重试并重新加载原缓存，避免用仅含新条目的内存 map 覆盖持久缓存。成功识别时仍整份写回缓存；若 `KVSet` 失败，本轮回滚内存条目、跳过该种子且不写标签（对齐上游 `save_data` 异常），下次扫描重新识别并写回，避免未持久化条目冒充已缓存。
   - **状态 KV 每进程首载后内存为准**：`MediaTitleCacheV2` 在进程内首次识别时惰性加载一次，之后由进程内内存持有；重 Init / `config_convergence` Init 不重置内存缓存、不重读 KV（仅新进程实例重新加载）；`KVGet` 失败的 A4 保护不变。
   - 命中缓存/新识别后，按 `[title, *names]` 顺序检查种子已有标签（同时检查裸标签与带 `media_prefix` 标签），已有别名则沿用，避免同一媒体重复打多语言标签。
   - **#538 近似**：宿主明确不扩展 `names` 别名列表与自定义 `ANIME_GENREIDS`，插件用 `Title`/`EnTitle`/`OriginalTitle` 近似别名集合，动漫题材固定 `[16]`（见“已知限制”）。
4. **qB / Transmission / rTorrent 标签与分类行为**
   - qBittorrent：先按需 `mode=remove` 移除旧标签，再 `mode=append` 追加新标签，最后单独设置分类（仅 `mode=""` + `category`，不触碰标签）。**best-effort**：上游不检查 qB 适配器的 remove/append 返回值（适配器吞错继续），本插件同样在 remove/append 失败时记录 WARN 并继续执行剩余步骤，最终返回首个错误供上层日志（不阻止后续步骤）。分类失败时记录上游同款告警并重试一次；宿主在 qB 返回 409 时会自动创建分类再重试，等价上游 `createCategory` 兜底。
   - Transmission / rTorrent：按「原始标签 ∪ 新标签 − 待删标签」整体 `mode=set` 写回；原始标签在写入前按 hash 从下载器最新快照读取（事件路径同样重查，避免覆盖并发新增标签）；不设置分类（上游非 qB 分支忽略 `_cat`）。直连宿主 #612 修复后契约：桥层 `sanitizeDownloaderTags` 与非 qB 驱动 `NormalizeExactTags` 均只做 TrimSpace、过滤空串/控制字符、区分大小写精确去重，因此插件直接发送原样标签，保留逗号与大小写，不做预拆逗号、不小写折叠、不做读回探测或 TTL 降级。qB 清册删除（`DeleteDownloaderTags`）仍按其独立校验规则预过滤含逗号、>128 rune 或控制字符的标签（避免宿主 400）。
5. **自动删除未使用标签**（上游 `_task_del_unused_tags` / `_del_unused_tags`）
   - 宿主已提供标签清册/删除与 qB 增量语义；插件直接使用原生增量桥。复用已声明的 `downloader:read`/`downloader:write` 权限（无需新增权限），**仅 qBittorrent 可用**：非 qB 下载器由插件直接跳过。`SyncDownloaderChanges` 出错（包括 `ErrUnsupportedCapability`、网络抖动、超时等）统一记录 ERROR 并等待下一轮重试增量接口，不再进入全量未使用标签降级，也不删除游标；`ListDownloaderTags` 出错同样统一记录 ERROR 后返回。`enabled_del_tags` 默认仍为 `false`。
   - 触发结构保持上游一致：`DeleteUnusedTags` 每 5 分钟 cron（`*/5 * * * *`）、`Init` 与保存配置后各异步调用一次、每轮历史补全结束后对每个已扫描下载器调用一次。
   - **增量游标（对应上游 `_del_tags_task_rid`）**：按下载器保存宿主 `SyncDownloaderChanges` 的 `next_cursor`；`Init`/保存配置时清空游标表（等价上游 `init_plugin` 重置）。首次（无游标）调用 `cursor=0` 建立基线（`full_update=true`）并保存 `next_cursor`，记录初始化日志，不清理；之后用上次游标拉取，先更新 `next_cursor`；`full_update=true` 时记录重置并跳过；仅 `removed_hashes` 非空时记录“发现删除种子”并触发清理；单个下载器出错记录 ERROR 并继续其它下载器。
   - **清理**：`ListDownloaderTags` 取全部标签定义（空则记录“当前没有任何标签，跳过”）；重新 `ListDownloaders` 取该下载器最新快照（取不到/无种子则记录“查询不到任何种子”并跳过）；收集种子 `tags` 计算未使用集合；按 **≤500** 分块调用 `DeleteDownloaderTags{Downloader, Tags: chunk, UnusedOnly: true}`（宿主会保护在用标签），逐块记录 `deleted`/`skipped`，单块错误记录 ERROR 后继续后续块。
6. **配置界面**
   - 逐项复刻上游 `get_form()` 的 Vuetify 组件树：字段顺序、VRow/VCol 的 `cols/md` 比例、VSwitch/VCheckboxBtn/VTextField/VSelect/VTextarea/VAlert 的 label/placeholder/hint/items/默认值、3 处 VAlert 文案与位置、tracker 映射默认文本均一致。
   - 上游 `get_page()` 返回 `None`，本插件**没有**详情页/页头/导航/页签；iframe 内只渲染配置表单与 V3 配置页外层的「取消/保存」动作栏。
   - 使用最小 Vuetify 语义渲染器按内嵌组件树生成 DOM；`downloaders` 的 items 为运行时数据（对应上游 `DownloaderHelper().get_configs()`），由 `GET /state` 提供。
   - Bridge v2/v1 自动协商：URL hash 有 `mp_bridge_nonce` 时使用 v2 + `MessageChannel`/`MessagePort` 通道，无 nonce 时回退 v1 + `window.postMessage`；支持 `ready`/`request`/`response`/`theme`/`resize`/`unload`、`pagehide` 卸载、宿主 `--mp-panel-available-height` 与主题 token。无外链资源、无 `window.confirm/alert/prompt`、无 `localStorage/sessionStorage`。

## 配置项（与上游完全一致）

| 配置键 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `enabled` | bool | `false` | 启用插件 |
| `enabled_tag` | bool | `true` | 自动站点标签（表单默认；非空配置缺键/`null` 时按上游为 `false`，见下） |
| `enabled_media_tag` | bool | `false` | 自动剧名标签 |
| `enabled_category` | bool | `false` | 自动设置分类 |
| `onlyonce` | bool | `false` | 补全下载历史的标签与分类（一次性任务）；保存/启动后复位并立即执行一次，旧待执行任务会被取消 |
| `enabled_del_tags` | bool | `false` | 自动删除未使用标签（仅 qB；宿主 v1.0.17 可用，复用 `downloader:read`/`downloader:write`） |
| `enabled_media_recognize` | bool | `false` | 无历史种子识别剧名 |
| `site_prefix` | string | `""` | 站点标签前缀 |
| `site_tag_aliases` | string | `""` | 站点标签别名（多行文本，每行 `原站点名 -> 标签别名`，支持 `#` 注释；别名不含英文逗号与额外 `->`，前缀在别名后拼接） |
| `media_prefix` | string | `""` | 剧名标签前缀 |
| `downloaders` | string[] | `[]` | 下载器（多选；仅已启用下载器会出现在选项） |
| `interval` | string | `计划任务` | 定时任务：`禁用` / `计划任务` / `固定间隔` |
| `interval_cron` | string | `5 4 * * *` | 计划任务设置（5 段 Cron，APScheduler `from_crontab` 语义；支持名称/`last`/数字星期 0=周一，插件翻译为宿主 v1.0.17 标准 Vixie 超集并二次过滤，详见调度说明） |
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

配置读取与回写语义（A6）：

- **空配置**（首次安装/无保存）：沿用 `get_form` 默认值，`enabled_tag=true`。
- **非空配置缺键/显式 `null`**：按上游 `config.get(key)` 的 falsy 语义，缺失的布尔键为 `false`；特别地，非空配置缺少 `enabled_tag` 时站点标签**关闭**（不是表单默认的开启）。其余字符串键仍走 `or 默认值`（显式空串回退默认；`" "` 等空白值不 TrimSpace、不回退）。
- **内部保存**（`onlyonce` 复位、首次植入 `tracker_mappings_str`）：在收到的原始配置字典上修改并写回，保留未知键、未出现的键以及原始 `interval_time`/`interval_unit`/`interval_cron` 形态（如数字 `6` 不被改成 `"6"`），与上游 `update_config(config)` 一致。
- **表单/API 视图**：`/config`、`GET /state`、保存响应返回 19 个已知键的规范化表单配置，不暴露未知键（这是 iframe 表单约定，属**有意差异**）；持久化仍保留未知键与原始值形态。部分保存（body 只含部分键）会以最近一次原始配置为基底合并，未出现的键与未知键不丢。
- **定时值空白**：上游仅对 `""` 应用 `or 默认值`；`" "` 视为非默认值。`interval=" "` 不匹配 `计划任务`/`固定间隔`，不注册主任务；`interval_cron=" "` 在计划任务模式下按非法 Cron 告警且不注册；`interval_unit=" "` 走非“小时”分支（按分钟处理）。

## 与上游源码对应关系

| 上游函数/常量 | 本插件实现 |
|---|---|
| `init_plugin` | `plugin.go:initWithHost`、`config.go:applyInitConfig`/`applyConfigMap` |
| `service_infos` | `host.go:loadServices` |
| `get_service` | `plugin.go:cronJobs` + `restartFixedIntervalScheduler` + `cron.go`（计划任务经 APScheduler 语义校验/翻译后走宿主 cron，固定间隔走进程内定时器） |
| `get_api` / `get_command` | 上游为空；额外提供 `/config`、`/state`、`/options`、`/ping`、`/run`（手动补全，不经 OnCron 命中过滤）供 iframe 与宿主使用 |
| `_complemented_history` | `history.go:runComplementedHistory`、`processHistoryTorrent` |
| `_DownloadHistoryView.from_record` | `history.go:historyViewFromRecord`（`media_source`/`media_id` 成对归一，接受宿主 `tmdb` 与 V3 `themoviedb`；身份由宿主按显式 > `tmdbid` > `doubanid` > `bangumiid` > `anilistid` > `imdbid` 投影，插件不自行推断） |
| `_generate_site_tag` / `_generate_media_tag` | `torrent.go` |
| `_recognize_media_title` | `history.go:recognizeMediaTitle` + `meta.go` 本地解析；直接消费 `Recognized`/`Degraded`/`ErrorCode`（#552），恢复 `{}` 负缓存 |
| `_genre_ids_get_cat` | `torrent.go:genreIDsGetCat` |
| `_parse_tracker_mappings` | `tracker.go:parseTrackerMappings`/`resolveTrackerMappings` |
| `_torrent_key` / `_torrents_sort` / `_get_hash` / `_get_trackers` / `_get_label` / `_get_category` | `torrent.go` |
| `_set_torrent_info` | `history.go:setTorrentInfo`（qB remove/append best-effort；TR/rTorrent 写入前按 hash 重查原始标签） |
| `_task_del_unused_tags` / `_del_unused_tags` | `history.go:taskDelUnusedTags`/`delUnusedTags`（`SyncDownloaderChanges` 游标 + `ListDownloaderTags`/`DeleteDownloaderTags(UnusedOnly)`；未使用标签按 ≤500 分块删除） |
| `download_added` | `event.go:OnEvent`/`handleDownloadAdded`（异步；直读 payload 上下文，缺失才回退；qB 单 tracker 失败时用 `GetDownloadContext.Trackers` 重试；宿主回退标题做保守清洗） |
| `get_form` | `ui/index.html` 内嵌 `UPSTREAM_FORM_TREE` + `UPSTREAM_FORM_DEFAULTS` 与最小 Vuetify 渲染器 |
| `get_page` | 无（上游 `pass`，不创建详情页/侧栏） |
| `stop_service` | `plugin.go:Stop`（停止定时器、取消待执行 onlyonce 并取消在途扫描/事件） |
| `CronTrigger.from_crontab`（APScheduler 3.x） | `cron.go:parseAPSCronFromCrontab`/`Matches`/`hostVixieExpr`（校验、精确匹配、数字 Vixie 超集翻译） |
| `str_to_number` | `config.go:strToNumber` |
| `custom_intersection` | `tracker.go:customIntersection`（保留上游算法，当前主流程未使用） |

## 调度实现说明

宿主 v1.0.17 的 `pluginhost/cron.go` 使用单一标准 5 段 Vixie cron（`0/7=周日`、`1=周一`；DOM 与 DOW 同时受限时为 OR），补齐大小写不敏感英文名称（`jan..dec`、`sun..sat`，含 `sat-sun` 等范围）、严格步长/混用校验与 `pluginsdk.ValidateCronExpr`；非法/空表达式在 Init/心跳/tick 明确报错并去重告警（不再静默跳过），但仍不提供 APScheduler 3.x 双轨语义（`0=周一`、DOM/DOW AND、`last`、`?`/`L`）。上游 `interval_cron` 则由 APScheduler 3.x `CronTrigger.from_crontab()` 解析。为在 Neo 上保持上游计划语义，插件分两层处理。

### 计划任务（`interval=计划任务`）

1. **校验/匹配（APScheduler 3.x 语义，`cron.go`）**
   - 按空白切 5 段：`minute hour day month day_of_week`；秒固定为 0（匹配时忽略当前秒）。
   - 数字星期 **0=周一 … 6=周日**（与 Vixie 的 0=周日不同），`7` 非法；名称 `mon..sun`、`jan..dec` 大小写不敏感；名称与数字不可混用（`mon-5` 非法）；名称/范围不支持步长（`jan/2`、`mon-fri/2` 非法）。
   - `*`/`*/step` 的 `step <= MAX-MIN`（分 59、时 23、日 30、月 11、周 6）；`first[-last][/step]` 满足 `first>=MIN`、`last<=MAX`、`first<=last`、`step <= (last 或 MAX)-first`。例如 `*/59`、`0-59/59` 合法，`*/60`、`59/2` 非法。
   - `day` 支持单独的 `last`（当月最后一天，可与其他表达式用逗号并列）；**DOM 与 DOW 同时受限时为 AND**（APScheduler 字段逐项匹配）。
   - 不支持 `1st mon` 等带空格的 APS 扩展（`from_crontab` 会切成 6 段而非法），也不支持 `?`/`L`。有意差异：APScheduler 正则未锚定会容忍 `janfoo`/`lastly` 之类尾随内容，这里按文档化语法严格校验。
   - **非法/空白表达式**：记录一次 ERROR（同一表达式去重）且**不注册主 cron**；`OnCron` 也不执行。注意仅显式空串 `""` 在配置解析时按上游 `or 默认值` 回退为 `5 4 * * *`；`" "` 按非法处理并告警。`interval` 本身为空白时既不匹配“计划任务”也不匹配“固定间隔”，不注册/不启动主任务。宿主 v1.0.17 也会校验/报告其收到的表达式，但本插件只下发翻译后的标准 Vixie 表达式。
2. **翻译为宿主数字 Vixie 超集（`hostVixieExpr`）**
   - 分/时与纯数字月/日原样保留；名称字段转数字（`jan..dec` → 1..12）。
   - 星期统一按 APScheduler 集合映射到宿主：APS 0=周一 → 宿主 1，…，APS 6=周日 → 宿主 0。例如 `5 4 * * 1` 在 APS 是周二，宿主表达式为 `5 4 * * 2`；`5 4 * * mon` → `5 4 * * 1`。
   - 日期含 `last` 时并入 `28-31`；日期与星期同时受限时宿主星期用 `*`（避免宿主 DOM/DOW 的 OR 语义），由插件过滤；全集合用 `*`。
   - 因此宿主表达式可能比 APScheduler **多触发**（如 `0 12 1 * mon` 翻译为 `0 12 1 * *`），但不会漏触发。
   - 生成的宿主数字表达式在测试中通过宿主 `pluginsdk.ValidateCronExpr` 严格校验（`TestAPSCronHostTranslationIsSupersetAndParseable`）。
3. **OnCron 精确过滤**
   - 宿主动态 cron（job ID `DownloadSiteTag`）经 `/_internal/cron/{jobID}` 调用 `OnCron`。计划任务模式下，`OnCron` 先用 APScheduler 匹配器判断 `nowLocal()` 当前本地分钟是否命中；未命中直接返回，命中才执行。`OnCron` 的 `"/run"` 兼容分支同样受此过滤（宿主 cron 动作路径不是手动入口）。
   - **手动动作 `/run`**：`POST /api/v1/plugin/DownloadSiteTag/action/run`（`HandleAction`）直接执行补全，不经 `OnCron`/命中过滤，也不要求 `interval=计划任务`；固定间隔/禁用模式下仍可用。若调用宿主 `TriggerCron` 或 `/_internal/cron/...` 手动触发 cron 本身，仍会进入 `OnCron` 并被过滤。
4. **相位与边界**
   - 宿主 cron 循环默认每 30 秒 tick，按宿主本地时间匹配、每分钟至多触发一次；实际触发落在首个命中分钟的 tick 上（最多约 30 秒延迟），不补跑。
   - 插件在收到调用时用当前本地分钟复核。若宿主 tick 恰在分钟末尾、请求跨到下一分钟才到达，单分钟精确表达式可能被过滤（宿主已按上一分钟去重）；需要更强容错时可用多分钟值或 `*`。
   - 时区使用宿主/插件进程本地时区（上游使用 `settings.TZ`）；跨时区/DST 切换由宿主本地时间决定。

### 固定间隔（`interval=固定间隔`）

- 宿主 `CronJobSpec` 只支持 cron 表达式，无法精确表达任意 N 分钟/小时；本插件在进程内按真正 interval 触发（首次等待一个完整间隔，之后循环）。保留上游规则：单位小时时 `<=0` 不调度并告警；单位非小时按分钟处理，`<5` 钳制为 5 并记录上游同款日志「启动定时服务: 最小不少于5分钟, 防止执行间隔太短任务冲突」。
- 进程重启会重新开始一个完整间隔；不注册主 cron。

### 删除未使用标签

- `enabled_del_tags` 时注册 `DeleteUnusedTags`（`*/5 * * * *`），初始化/保存配置时也会调用一次，每轮扫描下载器结束后还会按配置清理。宿主 cron 在整 5 分钟边界（00/05/10/…，再叠加 tick 相位）触发，而非上游“自注册起每 5 分钟”。
- 启用后使用 qB 增量游标发现删种并清理未使用标签定义；首次（或重新初始化/保存配置后）只建立基线、不清理。详细语义见功能概览第 5 点。

### 一次性任务（`onlyonce`）

- 保存/启动后复位为 `false` 并持久化，延迟 3 秒执行一次补全；定时器带可取消 generation 与“armed 快照”：再次保存、真实配置变化、`Stop` 会取消尚未触发的旧任务，连续触发只保留最新一次请求（对应上游 `init_plugin` 重建 date job 与 `stop_service` 移除任务）。
- **宿主收敛 Init**：宿主配置 API 保存 `onlyonce=true` 时，插件第一次 Init 复位并持久化 `false` 后会触发宿主补发第二次 Init（仅 `onlyonce` 由 `true→false`，其余已知配置相同）。插件将这次 Init 识别为宿主收敛：保留 pending、标记已收敛一次，不再取消/重复安排；之后任何非 `config_convergence` 的 Init（如 `startup`/`user_save`/`reload`）、真实配置变化（`enabled`/`downloaders`/`interval*` 等）或 `Stop` 仍取消。iframe/动作保存路径不参与该判定，保存时直接取消旧 pending 并按新 `onlyonce` 重新安排。宿主 main（#563）起 `/_internal/init` 会传 `reason`：`config_convergence` 时插件仅应用配置/运行态并保留 pending（标记已收敛），不取消/不重排、不写配置、不重置未使用标签游标、不触发清理任务；其它 reason（`startup`/`user_save`/`reload`）按上游 `init_plugin` 语义取消旧 pending 并按新配置处理；空 reason 不再做任何收敛启发式保留。
- 已开始执行的扫描由生命周期上下文取消；对同一 `runMu` 的并发扫描串行化。

- 动态 cron 通过 `InitResponse.CronJobs` 与 `RuntimeStatus` 以三态语义上报（禁用时返回非 nil 空切片清空动态任务）；宿主在插件通过能力桥更新配置后会立即同步运行态。

## 宿主 v1.0.17 能力接入与剩余差异

相关 Issue：**#533**（标签清册/清理与 qB 增量）、**#537**（tracker 列表 / `download.added` 上下文 / 下载历史媒体身份）、**#538**（识别别名与动漫题材配置；宿主明确不扩展）、**#552**（`RecognizeMedia` 识别信号）、**#553**（动态 Cron；宿主保持单一 Vixie 并补齐名称/校验/错误可见性）。链接：[#533](https://github.com/4Nest/moviepilot-neo-go/issues/533)、[#537](https://github.com/4Nest/moviepilot-neo-go/issues/537)、[#538](https://github.com/4Nest/moviepilot-neo-go/issues/538)、[#552](https://github.com/4Nest/moviepilot-neo-go/issues/552)、[#553](https://github.com/4Nest/moviepilot-neo-go/issues/553)。完整历史证据见 `_port-upstream/downloadsitetag_host_gaps.md`。

| 能力/差异 | Issue | 本插件接入与剩余边界 |
|---|---|---|
| qB 标签定义清册/删除与增量游标 | #533（已解决） | `ListDownloaderTags`、`DeleteDownloaderTags`（`UnusedOnly=true`）、`SyncDownloaderChanges`；复用 `downloader:read`/`downloader:write`，仅 qB，非 qB 跳过。首次仅建立基线、`full_update` 重置跳过、`removed_hashes` 非空才清理；5 分钟 cron、初始化/保存调用与扫描后清理均保留。单次删除 >500 时插件按 ≤500 分块逐块调用并继续后续块；清册 >2000 仍受宿主截断限制 |
| 完整 tracker 列表 | #537（已解决，qB 快照例外） | TR/rTorrent 快照提供全量 tracker；**qB 快照仅 `info.tracker` 单条**。有下载历史行时，历史/事件路径在快照未解析出站点时调用/复用 `GetDownloadContext.Trackers` 合并重试；无历史辅种无法取得 qB 全量 tracker，仍受宿主限制（记录受限 WARN）。完整修复需宿主 qB 快照 `includeTrackers` 或按 hash 的 tracker 接口 |
| `download.added` 上下文 | #537（已解决） | 直读 `site_name`、`media_type`、`genre_ids`、`media_source`、`media_id`、`tmdbid`；仅字段缺失时回退历史/上下文/快照 tracker/TMDB/识别 |
| `download.added` 标题回退标记 | #562（main 已解决；v1.0.17 无该字段） | 消费 `title_is_fallback`：为 true 时 `title` 不作干净媒体标题，剧名标签/识别兜底改用 `torrent_title` 本地解析片名；`title_year` 提供识别年份提示；分类仍优先 `genre_ids`/`tmdbid`/媒体身份；字段缺失保持旧行为 |
| Init 触发原因 | #563（宿主已解决） | 消费 `InitRequest.Reason`：`config_convergence` 仅应用配置/运行态、保留 pending、不写配置/不重置游标/不触发清理；其它 reason（含空 reason）直接按上游 `init_plugin` 语义处理，不做收敛启发式 |
| 整理历史上下文字段 | #568（与插件无关） | 本插件只调用 `ListDownloadHistory`（`downloader:read`），不调用 `/host/v1/transfer/history`、不订阅 `transfer.complete`；既有 `DownloadHistoryItem.media_source`/`media_id` 已使用，`episode_group` 未使用；无回归 |
| TMDB 元数据扩展字段 | #570（与插件无关） | 仅使用 `GetTMDBMetadata` 的 `GenreIDs` 补题材；`Status`/`NextEpisodeToAir`/`LastEpisodeToAir` 无需求，不消费 |
| 下载历史媒体身份 | #537（已解决） | 读取 `DownloadHistoryItem.media_source`/`media_id`，成对归一（接受 `tmdb`/`themoviedb`，空或 `"0"` 同时清空）；分类仅在投影后的 TMDB 身份且 `media_id` 非空、类型为电视剧时查询 TMDB。宿主先按显式身份、缺失时按 `tmdbid > doubanid > bangumiid > anilistid > imdbid` 投影；旧记录因此可能带投影 TMDB 身份（非“按空处理”），插件不自行推断 |
| `RecognizeMedia` 识别信号 | #552（已解决） | 直接消费 `Recognized`/`Degraded`/`ErrorCode`：正缓存、`{}` 负缓存、降级/宿主错误不缓存并下轮重试；事件识别兜底要求 `Recognized` 且题材非空 |
| 动态 Cron | #553（已解决） | 保留 APScheduler 解析 + 宿主数字 Vixie 超集 + `OnCron` 精确过滤；生成表达式通过 `pluginsdk.ValidateCronExpr` 校验（宿主 v1.0.17 仍为单一 Vixie 语义） |
| 识别别名 `names` / `ANIME_GENREIDS` | #538（宿主明确不扩展） | 近似使用 `[title, en_title, original_title]` 作为别名；动漫题材固定 16；不再作为待解决缺口 |
| 本地 `MetaInfo` 解析 | 实现近似 | 轻量解析器近似 `name/year/type` 决定缓存身份，并将 `Year`/`MediaType` 作为识别提示；见“已知限制” |
| 站点/域名匹配 | 实现近似 | `ListSites` 返回全部已配置站点；tracker 域名按精确域名或标签边界子域匹配（近似上游 `get_url_domain` 归一效果） |

### 明确未声明的权限

- **不声明 `transfer:read`**：本插件不调用 `/host/v1/transfer/*`；下载历史接口由 `downloader:read` 保护（宿主 v1.0.17 `host_bridge_phase2.go:660`），已核对。
- 不声明 `notify:send`、`net:fetch`、`site:fetch`、`event:emit`：上游无通知、直连外网、站点抓取或自定义事件发布需求，遵循最小权限。
- 声明：`kv:read`、`kv:write`、`config:read`、`config:write`、`downloader:read`、`downloader:write`、`site:read`、`metadata:read`、`media:recognize`、`ui:esm`。

## 界面还原说明

- `ui/index.html` 以 `UPSTREAM_FORM_TREE` / `UPSTREAM_FORM_DEFAULTS` 保留上游 `get_form()` 的组件树与默认数据；测试会解析并逐项校验 13 行布局、每行列比例、字段顺序、label/placeholder/hint/items/rows、VAlert 文案与位置、默认值与 tracker 默认文本。
- 渲染器为最小 Vuetify 语义实现：`VForm/VRow/VCol/VSwitch/VCheckboxBtn/VTextField/VSelect/VTextarea/VAlert`，按 Vuetify 12 列栅格（`cols`/`md`，md 断点 960px）、56px outlined 字段、tonal info alert、chips 多选与下拉菜单。
- 仅额外保留 V3 配置页外层的「取消/保存」动作栏（上游配置页由宿主提供保存动作；Neo iframe 需自备才能保存配置）；没有详情页/页头/导航/页签。
- 多选 `downloaders` 对应上游 `multiple + chips + clearable`，选项来自宿主 `GetMetadataOptions`（已启用下载器），与上游 `DownloaderHelper().get_configs()` 等价。
- 无外部脚本/字体/样式；主题通过宿主 `theme`/token 注入，支持 `--mp-panel-available-height` 与 resize 上报。

## 文件结构

```text
download-site-tag/
├─ main.go                 # pluginsdk.Serve(NewPlugin())
├─ plugin.go               # 生命周期、动态 cron、固定间隔定时器、HTTP proxy/动作
├─ cron.go                 # APScheduler CronTrigger.from_crontab 语义解析/匹配与宿主数字 cron 超集翻译
├─ config.go               # 全部配置项、默认值、解析/回写
├─ tracker.go              # tracker 映射、站点目录、域名归一、Python 兼容缓存键
├─ torrent.go              # 快照种子视图、排序、标签/分类辅助
├─ meta.go                 # 本地资源名解析（缓存身份近似 MetaInfo）
├─ history.go              # 历史补全算法、setTorrentInfo、识别缓存、未使用标签清理
├─ event.go                # download.added 事件异步处理
├─ host.go                 # hostAPI 接口、下载器服务视图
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

v1.1.3（本轮审计修复）验证结果：

- `go test -mod=mod -count=1 -timeout=300s -v ./...`：**163 个顶层测试函数（含子用例合计 376 项）PASS / 0 FAIL / 0 SKIP**
- `go vet -mod=mod ./...`：通过；`gofmt -l .`：为空
- Linux amd64 `downloadsitetag`、`download-site-tag-linux-amd64.tar.gz` 与 `registry.json` 由 Lead 统一重建/更新；插件版本 `1.1.3`、`min_core_version` `1.0.17`
- UI：既有组件树 JSON/JS 语法/Bridge 测试随 `go test` 套件通过（本次未改 UI）

测试覆盖：配置默认值与解析/回写（含缺失/`null` `enabled_tag`、原始未知键与 `interval_*` 形态保留、空白值）、tracker 映射解析/合并/顺序、域名与站点目录、`trackers` 数组优先与单 `tracker` 回退、qB 单 tracker 未命中时经 `GetDownloadContext` 补全重试/context 失败/无历史不调用、排序/去重/辅种、站点标签/剧名标签/分类生成与旧标签迁移、回退标题保守清洗（完整资源名、年份开头、中文季名、解析为空、正常标题不变、事件题材兜底使用清洗标题）、**#562 `title_is_fallback`（true 时使用 `torrent_title` 解析片名与 `title_year` 年份提示、torrent 不可解析时保留事件标题、分类优先媒体身份、显式 false 保留正常标题）**、动漫分类与 TMDB 显式身份条件（`tmdb`/`themoviedb` 兼容、非 TMDB + `tmdbid` 不查、无身份/`media_id=0`/非数字不查）、无历史识别（`Recognized` 成功缓存、`{}` 负缓存命中不重试、`Degraded` 不缓存重试、宿主错误不缓存、旧 `{}` 负缓存、旧非空缓存兼容、缓存读取失败不覆盖、缓存写入失败回滚并重试、Init 后重载缓存、别名/前缀）、qB remove/append best-effort 与分类重试、TR 事件写入前按 hash 重查、事件新上下文直读与历史/上下文/tracker/TMDB/识别回退（失败路径、题材不可得跳过分类且历史可修正、`media_id` 补 `tmdbID`、上下文 `Trackers` 回退、rTorrent 多 tracker）、qB 标签清册清理（首次基线/`removed_hashes` 触发/`full_update` 重置/无标签/无种子/非 qB/List 与 Delete 错误/`UnusedOnly`/501 分块/首块失败继续/Skipped/初始化调用/保存配置重置/5 分钟 cron/扫描后清理）、禁用/计划任务/固定间隔/清理任务、`onlyonce` 最新请求与取消（保存/真实配置变化/重初始化/Stop/宿主收敛保留/第三次 no-op 取消）、**#563 Init reason（`config_convergence` 保留 pending/跳过 ConfigSave/不重置游标、`reload` 取消 pending、空 reason 保留旧启发式、`runMu` 持锁时 Init 快速返回）**、APScheduler Cron 解析/匹配/非法表达式/数字星期/`last`/DOM+DOW AND/宿主数字超集翻译/`pluginsdk.ValidateCronExpr` 宿主契约、`OnCron` 过滤与手动 `/run`、HTTP `/state`/`/config`/`/options`、UI 布局与 Bridge 契约、manifest 与 YAML 一致性。

## 本轮更新（宿主 main 94a9913 / 下一版本）

- **iframe 首屏高度修复**：修复 Bridge v2 握手门禁下初始 `resize` 早于 `ready` 被宿主丢弃、随后被 2 秒同高度节流延迟到约 2–3 秒后才展开的问题（首屏只显示宿主默认高度）。现在高度上报函数在 `readySent` 前直接返回，`sendReadyToHost` 在 v2/窗口两条握手路径成功后均重置 `lastSentHeight`/`lastSentAt` 并立即用 `setTimeout` 补发真实高度；补 `ui_bridge_ready_test.go` 回归测试。
- **#562 `title_is_fallback`**：`event.go:handleDownloadAdded` 用 `payloadBool` 读取布尔标记；`meta.go:resolveEventMediaTitle` 在 `true` 时优先用 `torrent_title` 的本地解析片名，解析为空/仅季集标记时保留原 `title`（与上游 `metainfo.name or torrent.title` 一致）；`eventRecognizeYear` 从 `title_year` 的 “ (YYYY)” 后缀或 `torrent_title` 提取年份传给 `RecognizeMedia.Year`。分类仍优先 `genre_ids` → `tmdbid`/TMDB 身份 → `RecognizeMedia`，不再把回退标题当干净媒体标题。`title_is_fallback=false` 时正常媒体标题不被改写；字段缺失（v1.0.17）保持原 `cleanFallbackMediaTitle` 行为。测试：`event_test.go` 的 `TestHandleDownloadAddedTitleFallbackUsesTorrentTitleAndYear`、`...KeepsFallbackWhenTorrentUnparseable`、`...PrefersMediaIdentityForCategory`、`...FalseKeepsEventTitle`。
- **#563 Init reason**：`plugin.go:initWithHost` 消费 `req.Reason`。`config_convergence` 仅应用配置并按需重挂固定间隔定时器（仅 `Enabled`/`Interval`/`IntervalTime`/`IntervalUnit` 变化时），保留 pending 并标记已收敛，跳过 `ConfigSave`、未使用标签游标重置、清理任务触发与 onlyonce 重排；其它 reason 走原有语义；空 reason 也已不再保留 `tryPreserveConvergedOnlyOnce` 启发式（函数已删除）。测试：`schedule_test.go` 的 `TestInitReasonConfigConvergencePreservesPendingAndSkipsConfigSave`、`TestInitReasonReloadCancelsPendingOnlyOnce`；原 `TestInitPreservesPendingOnlyOnceOnHostConvergence` / 第三次 no-op 测试保持通过。
- **#568 整理历史**：本插件不调用 `/host/v1/transfer/history`、不订阅 `transfer.complete`；下载历史 `media_source`/`media_id` 既有消费逻辑无回归，`episode_group` 未使用；无改动。
- **#569 Init 锁/预算审计**：`Init` 只使用 `mu`（短）、`onceMu`（短）、`saveMu`（仅配置保存）与 `timerMu`（短）；历史补全任务独占的 `runMu` 不在 Init 任何路径获取；配置只在 dirty（onlyonce 复位/缺 `tracker_mappings_str`）时写回。收敛 Init 不写配置/不重置游标/不触发异步清理，历史任务持锁期间 Init 仍可快速返回（`TestInitDoesNotWaitForHistoryRunLock`）。Init 中唯一宿主桥写为 dirty 时的 `ConfigSave`（8s 级宿主桥超时），未新增长网络 I/O。
- **#570 TMDB 扩展字段**：仅使用 `GetTMDBMetadata` 的 `GenreIDs` 补题材；`Status`/`NextEpisodeToAir`/`LastEpisodeToAir` 无需求，不消费。
- **宿主基线**：仅面向宿主 `6549ec6` 及之后，删除全部旧宿主兼容回退；`min_core_version` 由发布方统一设为 `1.0.19-0`；无新增权限/事件/依赖。
- **本轮测试**：`go test -mod=mod -count=1 -timeout=300s -v ./...` → 163 个顶层测试函数（含子用例共 376 项）全部 PASS / 0 FAIL / 0 SKIP；`go vet -mod=mod ./...` 通过；`gofmt -l .` 为空；Linux 二进制/安装包与 `registry.json` 由 Lead 统一构建/发布。

## 已知限制与风险

1. **标签清册/清理的范围与宿主上限**（#533 已解决，不再降级）：仅 qBittorrent；非 qB 跳过。宿主标签清册默认上限 2000 条（`truncated=true` 时插件记录 WARN 并仅按返回的标签清理；>2000 需宿主分页能力）、单次删除上限 500 条；插件按 ≤500 分块调用并逐块记录 Deleted/Skipped，单块错误记录 ERROR 后继续后续块（不再整批失败）。qB 增量游标在插件重新初始化/保存配置、进程重启或宿主游标失效时只重建基线（`full_update=true`），基线建立前/停机期间的删种不会事后补触发基于增量游标的清理（但启用清理时，历史扫描结束后的清理仍会按当前占用集合清理未使用标签）；首次调用只建立基线、不清理（与上游一致）。清理按当前种子占用集合 + `UnusedOnly=true`，不会删除在用标签。
2. **事件上下文与业务数据回退**（#537、#561、#562 均已在当前宿主解决）：宿主直接透传 `site_name`/`media_type`/`title_is_fallback`/`genre_ids`（三态）/`media_source`/`media_id`；仅在事件上游本身未提供某业务字段时回退下载历史、下载上下文、快照 tracker、TMDB 与识别（这是业务数据缺失回退，不是旧宿主协议降级）。极端情况下（历史/上下文/快照/事件字段均缺失）仍可能少打站点标签；题材不可得时事件路径**不写分类**（避免锁成电视），留待后续历史扫描修正。各兜底失败记录带 `downloader`/`hash` 的 WARN（按事件逐次记录，不做全局节流）。事件为异步处理且宿主投递为至多一次（2 秒硬超时），极端并发下仍可能因队列满丢事件（宿主语义）。
   - **标题回退**：`download.added` 的 `title_is_fallback=true` 时 `title` 可能是宿主解析器兜底片名或原始种子名，插件改用 `torrent_title` 本地解析片名（解析为空/仅季集标记时保留 `title`），分类与识别不再把该标题当真实元数据标题；`title_is_fallback=false`（宿主省略该键）时正常标题不改，仅在 `title == torrent_title` 时按 `parseTorrentMeta(title).Name` 保守清洗。下载历史无回退标记，历史路径仅在 `title == torrent_name` 时清洗。
3. **tracker 与站点匹配**（#537 已解决，qB 快照例外；宿主 Issue #560 跟踪 qB 全量 tracker）：TR/rTorrent 快照提供全量 `trackers []string`（脱敏为 `scheme://host[:port]`）；**qB 快照只有 `info.tracker` 单条**。历史/事件路径在站点仍为空且 qB 快照 tracker 未解析出站点时，会调用/复用 `GetDownloadContext.Trackers` 合并后重试；但 `GetDownloadContext` 需要下载历史行，**无下载历史的辅种仍无法取得 qB 全量 tracker**，只能按快照单 tracker 解析站点（插件记录带 hash 的受限 WARN；每轮首条告警，多时轮末汇总）。完整修复需宿主在 qB 快照提供全量 trackers（qB ≥5.1 `includeTrackers=true`）或提供按 hash 的 tracker 接口而不要求历史行。多 tracker 通过映射/域名匹配；极端域名（`www.`、多级域名、嵌套站点域名等）仍为近似匹配，可能与上游 `get_url_domain` 归一效果略有差异。
4. **媒体身份与事件题材**（#537、#561 已在当前宿主解决）：历史分类按宿主投影后的 TMDB 身份（`media_source` 归一后为 TMDB 且 `media_id` 非空）且类型为电视剧时查询 TMDB；显式非 TMDB 身份即使带辅助 `tmdbid` 也不查；只有旧 `tmdbid` 的行会由宿主投影为 TMDB 身份（插件不自行推断）。事件 DTO 的 `genre_ids` 已通过自定义 `MarshalJSON` 保留三态（nil 省略、显式空数组输出 `[]`），插件对显式 `[]` 直接判为非动漫分类。事件路径在 payload 缺 `genre_ids`（上游本身未提供题材）时可用 `tmdbid`（或 TMDB 身份的数字 `media_id`）作为辅助身份查 TMDB 题材，但 TMDB 只补题材，不覆盖来源、站点或标题标签；仍不可得时按 B1 跳过分类并等待历史扫描。
5. **识别别名与动漫题材配置**（#538 宿主明确不扩展）：`names` 近似取 `[title, en_title, original_title]`，无法覆盖的港台/其他译名回退标准标题；`ANIME_GENREIDS` 固定 16（TMDB Animation）。
6. **识别与负缓存语义**（#552 已解决）：直接使用宿主 `Recognized`/`Degraded`/`ErrorCode`；确认无匹配缓存 `{}`（负缓存），降级/宿主错误不缓存并下轮重试。旧版 `{}` 条目直接作为负缓存命中（不再删除重识别）；旧版非空标题缓存无法回溯区分是否来自旧启发式，仍按命中使用（`MediaTitleCacheV2` 键与条目格式保持兼容）；如需彻底重验可清空该 KV 后重新识别。每次 `Init` 会重置进程内缓存并重新读取 KV，因此清空 KV 后重新初始化/重启即可生效（不重启进程时需等待下一次 `Init`）。旧非空缓存暂未做版本化/自动重验（避免破坏兼容与产生额外识别调用），如风险不可接受可清空该 KV。
7. **本地解析近似**：复杂/非标准资源名可能与 MoviePilot `MetaInfo` 结果不同，既影响 `MediaTitleCacheV2` 缓存键/命中（多一次识别或缓存未命中），也影响传给 `RecognizeMedia` 的 `Year`/`MediaType` 提示，极端资源名可能进一步影响识别结果与标签；通常不影响常规资源名。F2 标题回退清洗与 #562 `title_is_fallback` 路径同样使用该本地解析器，年份开头/中文数字季/纯季集标记等边界按“解析为空或仅季集标记则保留原值”处理。上游 `MetaInfo` 的显式 ID 标签（`[tmdbid=]`/`{[tmdbid=;type=]}` 等）由宿主识别器从完整资源名解析，插件不重复实现。
8. **固定间隔调度**：由插件进程内定时器实现（非宿主 cron），插件进程重启会重新开始一个完整间隔；与上游 APScheduler 在 V3 进程内的行为等价但宿主侧不可见为 cron 任务。`onlyonce` 待执行任务可被再次保存/真实配置变化/非 `config_convergence` 的 Init/`Stop` 取消，宿主显式 `reason=config_convergence` 的收敛 Init 会保留 pending；已开始的扫描由生命周期上下文取消。
9. **计划任务语义与限制**：插件按 APScheduler 3.x `CronTrigger.from_crontab` 语义校验/匹配并翻译为宿主数字 Vixie 超集，再在 `OnCron` 精确过滤；支持名称、数字星期（0=周一…6=周日）、`last`、DOM/DOW AND。宿主 v1.0.17（#553）保持单一标准 Vixie 语义（0/7=周日、DOM/DOW OR），但已补齐名称/范围（大小写不敏感）、严格校验与非法/空表达式的错误可见性；本插件发送纯数字超集表达式，APScheduler 语义转换继续在插件侧完成。`1st mon`、`?`、`L` 等不在 5 段 `from_crontab` 子集；`last/2`、`janfoo` 等 APScheduler 正则未锚定容忍的写法在本插件按严格语法处理。非法/空白 `interval_cron` 不注册并记录 ERROR。宿主 tick 相位/跨分钟边界可能导致单分钟精确表达式延迟或漏触发（不补跑）；时区为进程本地时区。手动 `HandleAction /run` 不受计划过滤，`TriggerCron`/`OnCron` 仍受过滤。
10. **qB 写入 best-effort**：remove/append 失败会继续剩余步骤并返回首个错误，可能出现部分成功状态（旧标签未删/新标签未加但分类已设）；后续历史扫描在 qB 可写时通常可收敛。分类失败仍保留告警+重试一次；分类自动创建由宿主 `SetTorrentCategory` 在 409 时处理（插件不再直接调用 `createCategory`）。
11. **配置回写差异**：内部保存保留未知键与原始 `interval_*` 形态，但 `/config` 与 `GET /state` 返回 19 键规范化表单（iframe 约定）；部分保存以最近原始配置为基底合并，不会补齐原始配置缺失的键。`interval`/`interval_cron`/`interval_unit` 不做 TrimSpace，空白值按上游语义处理。
12. **初始化/保存触发的清理为异步**：`Init`/保存配置后调用一次未使用标签任务改为异步 goroutine（2 分钟超时）以避免阻塞 `Init` 响应；上游在 `init_plugin` 中同步调用。异步执行可能与 3 秒后的 `onlyonce` 或 5 分钟 cron 交错；游标表由互斥锁保护、清理本身受 `UnusedOnly=true` 保护，但并发触发时同一下载器的增量同步可能重复执行。
