# 媒体库视觉封面（MediaCoverGenerator）

MoviePilot Neo binary 插件，版本 `1.0.10`。移植自 **misthanl/cinecircuit-plugins** 的 **`media_cover_generator` v1.0.10**（上游作者 misthanl，上游项目 GPL-3.0），在 Neo 上保留上游的 14 个样式选项（含多图拼贴 4 种变体与 3 种动态样式，共 17 种构图）、文字/背景效果、动态封面、预览、历史与事件触发语义；媒体库素材读取与主封面上传由宿主受控桥接执行，媒体服务器凭据始终留在宿主；并接入 `media.scraped` 扩展字段与 `media/exists` 媒体库定位，事件触发按受影响媒体库精准刷新。

### 1.0.10 配置页手机端自然流布局与全屏高度上报修复

- **问题**：手机打开配置页时底部操作栏空出约 260px 空白（`@media (max-width:600px)` 将操作栏改为纵向 flex 后，`.action-feedback` 的 `flex-basis: 260px` 变成高度），底部栏高达 331px，配置表单只剩约 326px 可视高度；同时 `bridge.js` 无参上报的 `documentElement.scrollHeight` 被内部滚动内容撑大，导致宿主把 iframe 拉高后与面板可用高度不一致（底部露白、出现外层滚动条）。
- **手机配置页（≤760px）改为整页自然流**：取消 `.app-inner` 固定高度与 `.config-form` 内部滚动，表单随整页自然纵向滚动；四个子页签紧凑等宽、输入控件 16px 字号防聚焦放大、多选 chips 自适应换行。
- **底部操作栏紧凑吸底**：`position: sticky; bottom: 0`，空反馈容器 `flex: 0 1 auto`（高度 0，实测底部栏从 331px 降至 57px），「取消/重置 / 立即生成 / 保存」单行等宽不折字。
- **高度上报收敛（不改 `bridge.js` 官方桥文件，保持 SHA256 契约）**：全屏模式（数据统计页、桌面配置页）通过 `html.is-panel-locked` 锁定根/body 高度与 overflow，并由 `app.js` 显式上报面板可用高度；手机配置页上报自然内容真实下缘（含下拉菜单占位块）；`scheduleHeight` 增加 90ms 布局稳定复核以消除桥内 RO 无参上报的棘轮竞争，最终上报高度与面板/内容高度一致收敛。
- **桌面端保持不变**：桌面配置页继续全屏铺满、表内滚动、下拉菜单完整展开；数据统计页维持独立默认首页。
- **测试**：新增 `TestMobileConfigPageNaturalFlowContract` 静态契约，并在 390px 手机宽度（浅/深主题）与 1280px 桌面宽度下逐页截图与测量验证。

### 1.0.9 数据统计独立成页并设为默认首页

- **独立一级页面**：插件顶部新增一级页面页签「数据统计 | 配置」（带图标、键盘左右/Home/End 导航与 ARIA 属性）；数据统计不再由底部按钮打开、也不再是带关闭叉号的弹窗式面板，改为与配置页平行的独立全屏页面，数据页右上角提供「刷新」按钮（保留底部刷新入口）。
- **默认打开数据统计**：打开插件默认进入数据统计页（`state.tab` 初始 `data`、首屏 HTML 即渲染数据页显示而配置页隐藏），进入时自动加载统计数据与历史封面；切到配置页时表单与子页签状态保持不变。
- **操作栏精简**：配置页底部去掉重复的「数据统计」按钮，保留「取消/重置」「立即生成」「保存」。
- **测试**：新增 `TestDataPageStandaloneAndDefaultEntry` 锁定一级页签顺序、默认数据页显示与按钮精简；手机与桌面端浅/深主题截图验证通过。

### 1.0.8 手机端配置子页签防裁切

- 手机窄屏（≤480px）下配置页四个子页签（运行设置/封面样式/动态封面/缓存与历史）改为等比弹性铺满（`flex: 1 1 0`），字号与图标/间距收紧，最后一个「缓存与历史」不再被挤出可视宽度。配置页与数据统计页的深浅主题令牌沿用官方 Bridge 令牌下发。

### 1.0.7 空媒体库 / 无可用图片媒体库按跳过处理（不再记为失败）

- **问题**：Emby 中尚无条目的空媒体库（仅返回 Folder 占位，无 Movie/Series 条目）或条目均无海报/背景图的媒体库，生成动态封面时因素材 0 张报「没有可用于生成动态封面的媒体图片」，插件记为失败并累加历史失败计数，Neo 插件页显示多条失败记录。
- **优化**：`generateLibrary` 在素材为空且不满足「抓图失败或上次已有素材」保护条件时返回 `status: "skipped"`（`reason: "empty_library"` 或 `"no_images"`），不调用 `history.Failure()`、不写入 `errors`、不计入失败数；`processLibrary` 记录 INFO 日志并将状态写为 `skipped`（存在历史素材时仍沿用「未读取到封面素材，保留上次封面」保护）。已有封面保护、上传/历史/渲染等其余上游逻辑不变。
- **汇总与 UI**：生成 summary 新增 `skipped_count`；接口提示与前端结果文案显示「跳过 N 个（空库/无可用图片）」；事件触发生成日志增加 `skipped` 字段；当仅存在被跳过的空库时标题显示「生成完成（空媒体库已跳过）」且不再按告警展示。
- 新增 `empty_library_test.go` 覆盖空库/无图库跳过、状态与历史计数。

### 1.0.6 配置页分页与数据统计页全屏

- **配置页改为全屏页头 + 四分类分页**：按「运行设置 / 封面样式 / 动态封面 / 缓存与历史」拆分原有四段长表单，新增带图标的子页签（支持键盘左右/Home/End 切换、ARIA tab 语义）与「媒体库视觉封面 · 配置」页头；配置页与数据统计页一样按宿主注入的 `--mp-panel-available-height` 铺满可用屏幕，页头/分页/底部操作栏固定，表单区自适应高度并在内部滚动，宽屏下内容自动限宽 1280px 居中，桌面与窄屏自适应；所有字段、条件显示、目标选择器与保存/重置/立即生成/数据统计逻辑保持不变。
- **数据统计页全屏铺满**：进入数据统计视图时移除外层页边距与 920px 宽度限制，按宿主注入的 `--mp-panel-available-height` 铺满可用屏幕宽高（头部、筛选、画廊滚动区、底部刷新栏分区布局）；历史画廊改为自适应列数网格（`auto-fill, minmax(220px, 1fr)`），宽屏下自动展示更多列；点击右上角关闭按钮返回配置页（保留上次所在分页）。
- 切换配置分页时自动回到表单顶部；四款前端文件（`index.html` / `style.css` / `app.js` / `bridge.js`）已通过语法校验与亮/暗主题无头浏览器截图检查。

### 1.0.5 第三轮终极联动审查更新（宿主 main c89204b）

- **边界 panic 修复**：`shrinkJPEGForUploadLimit` 在 `maxCount==1` 且候选池 `>1` 时 `(maxCount-1)` 除零导致越界 panic；改为 `maxCount==1` 时直接取最强缩档末档，新增边界回归测试。
- **配置保存迁移宿主 CAS**：改为以宿主最新配置为基线叠加本次提交并经 `ConfigGetWithRevision` + `ConfigSaveIfMatch` 保存（412 冲突重读重放最多 4 轮、缺 revision 拒绝），修复旧内存快照整表覆盖宿主配置页并发保存的问题。
- **旧版 `include_libraries` 配置语义漂移修复**：`configToMap` 仅在 `libraryTargetsPresent` 时输出 `library_targets` 键，避免旧配置保存一次后重启被误判为新选择器模式而变为刷新全部媒体库。
- 同步过期注释/Help 文案；复核 #627/#628 的 413 重试语义、媒体服桥与 4 个前端文件一致，上游核心逻辑未改动。

## 1.0.4 上传 413 重试适配（宿主 #627 / PR #628）

- 宿主 #627 修复后，主封面上传桥对本地超 20 MiB 与上游 Emby/Jellyfin 返回的 413 统一返回 HTTP 413（`code` 为空），非 413 上游失败返回外层 502 并在 Message 标注 `媒体服务器返回 HTTP <status>`。
- 插件保持仅以 `IsHostStatus(err, 413)` 触发 JPEG 降体积重传（外层 502 与读响应超限 `ErrResponseTooLarge` 绝不重传）；重试候选改为对完整「降质量→等比缩尺寸」梯度均匀抽样（首档温和 q86，末档等比缩至 0.4 尺寸），在最多 4 次重传内覆盖 Nginx 等前置代理较小的请求体 413 上限。

## 宿主与权限

- 最低宿主：以 `manifest.yaml` 的 `min_core_version` 为准，仅面向最新宿主原生契约（`mediaserver.library_media.v1`、`mediaserver.library_artwork.write.v1`、`event.media_scraped.details.v1`、`mediaserver.exists.libraries.v1`），不再包含旧宿主降级分支。
- 权限：`config:read`、`config:write`、`mediaserver:read`、`mediaserver:write`、`ui:esm`。
- 事件：`transfer.complete`、`media.scraped`；能力位（运行时探测）：`mediaserver.library_media.v1`、`mediaserver.library_artwork.write.v1`、`event.media_scraped.details.v1`、`mediaserver.exists.libraries.v1`。
- 外部依赖：`ffmpeg`（宿主 v1.0.18 媒体镜像已包含；动态封面编码必需，静态封面不依赖）。`requires.binaries: [ffmpeg]`。
- 宿主不支持飞牛影视；Plex 也不在 #591 媒体库桥范围内，因此目标选择只列出已启用的 **Emby / Jellyfin** 服务器（与上游支持飞牛不同，见“限制”）。

## 功能

- **17 种构图**（14 个样式选项；多图拼贴含八宫格/主次拼贴/左右分镜/三联画 4 种变体）：焦点单图、多图拼贴、海报长廊、斜向画廊、扇形叠影、斜切大图、留白双海报、扇形叠卡、杂志拼版、胶片横窗、极简巨幕，以及动态轮播、动态斜向海报墙、动态斜切轮播。
- **文字与画面**：主/副标题字体预设与字号、`clean/shadow/silver` 文字质感、标题配置（`库名或库 ID=中文|英文`）、数量角标、留白背景（纯色/柔焦/渐变）、模糊/底色占比/提亮/颗粒、背景底色自动取色或手填、JPEG 质量、排序（随机/入库/首映）。
- **动态封面**：WebP / APNG / GIF；GIF 192/256 色；时长 2–60 秒、帧率 1–30、最多 500 帧；分辨率 320×180 至 1920×1080；由宿主 ffmpeg 编码，超过 20 MiB 或编码失败会明确报错且不破坏旧成品。
- **目标选择**：列出已启用 Emby/Jellyfin 与媒体库；支持多服务器、多媒体库；未选媒体库时更新所选服务器全部库；`max_libraries` 限制单次处理数量。
- **素材读取**：按库条目 `has_primary`/`backdrop_count` 与图片优先级（默认优先海报图，可回退旧 `image_sources`）读取条目图片字节；单图上限 8 MiB；并发 4、按字节去重、最多 `source_limit` 张；可按 tag 使用图片二级缓存（`clean_images=false` 时保留，128 项/48 MiB 上限）。
- **跳过与保留**：`skip_unchanged` 基于源签名（服务器/库/标题/条目数/tag/配置/版本）快速跳过未变化库；基于成品 SHA-256 跳过内容未变化库；读取素材失败且此前有素材时保留上次封面；保存最新成品按服务器+库哈希原子替换。
- **上传与历史**：非 `dry_run` 时通过宿主桥上传主封面；每次成功生成写历史（原图 + 640×360 缩略图、计数、每库保留数量、页面显示数量）；历史支持查看大图、下载、重新应用（重新上传到对应库）与批量清理；`dry_run` 只生成预览并写历史，不上传。
- **预览与样例**：配置页提供构图样例与“预览当前设置”；预览只用随包样例源图，不读取/写入媒体服务器；异步渲染并轮询，动态预览固定输出 WebP；风格/配置变化后旧预览自动失效。
- **自动生成**：
  - 定时：`enabled=true` 时注册动态 cron；`cron` 留空默认每日 **`0 0 * * *`**；`enabled=false` 时清空调度。
  - 事件：`trigger_event` 可选整理完成/同步完成/刮削完成；整理完成映射宿主逐条 `transfer.complete`，刮削完成映射 `media.scraped`，同步完成在 Neo 无宿主事件（不触发）；延迟窗口内聚合受影响媒体，宿主支持定位时只刷新定位到的受影响媒体库，否则退回旧的全量刷新；详见“事件与定时”。
  - 手动：配置页「立即生成」/动作 `/generate` 使用**已保存配置**；若表单未保存会提示先保存。
- **容器适配（相对上游新增）**：Neo 插件页只有一个 iframe，本插件用「配置」「数据统计」两个页签承载上游配置页与历史弹窗，并在底部提供保存/取消/立即生成入口。

## 配置字段

与上游 `config_schema` 对齐（值域/默认值相同）：

| 区块 | 字段 |
|---|---|
| 运行设置 | `enabled`、`cron`、`trigger_event`、`delay`、`dry_run`、`max_libraries`、`selected_servers`、`library_targets`（后两者在 iframe 中以服务器/媒体库多选呈现） |
| 封面样式 | `cover_style_base`、`cover_style_variant`、`sort_by`、`use_primary`、`show_library_title`、`show_item_count`、`title_config`、`zh_font_preset`、`en_font_preset`、`zh_font_size`、`en_font_size`、`resolution`、`custom_width`、`custom_height`、`source_limit`、`background_color`、`blur_radius`、`background_mode`、`text_finish`、`background_mix`、`background_light`、`background_grain`、`animation_direction`、`jpeg_quality` |
| 动态封面 | `animation_format`、`animation_colors`、`animation_duration`、`animation_fps`、`animation_resolution` |
| 缓存与历史 | `clean_images`、`clean_fonts`、`save_recent_covers`、`skip_unchanged`、`covers_history_limit_per_library`、`covers_page_history_limit` |

隐藏兼容字段 `server_id`、`library_ids`、`include_libraries`、`style`、`image_sources`、`include_types`、`title_map`、`show_count` 会被保留；`title_config` 优先于 `title_map`，库 ID 优先于库名。

## 生成流程

1. 校验所选服务器仍启用且为 Emby/Jellyfin；读取所选服务器/库（含 `library_targets` 失效校验）。
2. 对每个库读取条目（`include_types` 按库集合类型或 `include_types` 覆盖；`sort_by` 传给宿主，宿主不支持时忽略并返回实际排序）。
3. 计算源签名；若上次状态为 `updated`、签名一致、输出文件完整、`skip_unchanged=true` 且非 `dry_run`，直接标记 `unchanged`。
4. 拉取最多 `source_limit` 张图片（并发 4、字节去重、按 tag 缓存）；读取失败且此前有素材时保留上次封面并报错。
5. 静态渲染为 JPEG（质量 `jpeg_quality`）；动态渲染帧并通过 ffmpeg 编码为配置格式；输出文件名按 `sha256(server\0library)[:24]` 生成，原子替换。
6. 若成品 SHA-256 与上次一致且非 `dry_run`，标记 `unchanged`（不上传）；否则按 `dry_run` 记录 `preview` 或上传并记录 `updated`。
7. 写本地状态与历史；按 `clean_images` 清理图片缓存。

## 事件与定时（#592 能力）

宿主 #592 已由 PR #601 合入。维护者方案为：**不新增** `sync.completed`、批级 `organizer.completed`、`metadata.scrape.completed` 或 `mediaserver.refresh`；整理完成沿用逐条 `transfer.complete`（插件侧延迟聚合）；向后兼容扩展 `media.scraped` 与 `POST /host/v1/media/exists`。

- 契约字段：`media.scraped` 携带 `media_source`/`media_id`/`generated_files`/`items`；`media/exists` 返回 `exists`/`server_id`/`library_ids`/`locations`。插件直接按最新宿主契约使用，不做旧宿主降级。
- 事件映射：整理完成 → `transfer.complete`（逐条，同一媒体在延迟窗口内合并）；刮削完成 → `media.scraped`（要求 `generated_files` 非空，否则按无变更跳过）；同步完成在宿主无对应事件，配置保留但不会触发（UI 提示与日志说明）。
- 定位流程（宿主宣告两项能力时）：
  1. 延迟窗口（`delay` 秒）内收集受影响媒体身份：`media.scraped` 的 `items[]`/顶层字段，或 `transfer.complete` 的 `media_source`/`media_id`/`tmdb_id`/`title`/`year`/`media_type`；缺少身份时按上游 `event_refresh.py` 从脱敏路径解析标题/年份；同一媒体按规范身份/TMDB ID/标题+年份+类型去重。
  2. 窗口结束后逐条调用 `POST /host/v1/media/exists`（仅 `mediaserver:read`），把返回的 `locations` 与当前 `selected_servers` 求交；配置了 `library_targets` 时再与所选媒体库求交。
  3. 至少定位到一个媒体库时，仅生成/刷新这些库（`max_libraries`、任务超时等限制不变）；媒体库读取/主封面上传仍走原有桥接。
  4. 若事件没有可解析的媒体身份，或单窗口受影响媒体超过 **64** 个（超出单次定位上限），退回旧行为：按当前 `library_targets`（非空）或所选服务器全部库刷新。若媒体身份可解析但宿主未返回任何库（例如媒体不在实时 Emby/Jellyfin 库、所选服务器离线或为 Plex），则跳过本次刷新并记录日志，不退回全量。
- 事件延迟窗口内重复事件合并；定时器与待定位媒体列表仅存在内存中，插件重启/宿主重启后未执行任务丢失（不静默补偿）。
- 定位并发 2、单条超时 30 秒、整体 2 分钟；定位失败或部分失败的单条跳过，其他媒体仍可定位。
- 定时生成受 `enabled` 控制；手动「立即生成」与事件触发不受 `enabled` 限制（与上游一致）。
- 宿主定时任务/动作约 10 分钟上限；高分辨率、高帧率、多库动画可能超时，请降低 `max_libraries`、`animation_fps`、`animation_duration` 或 `animation_resolution`。

## 相对上游的差异与限制

1. **渲染不是逐字节一致**：Go 的字体栅格化/度量、模糊、缩放、旋转、accent 取色、颗粒噪声与 JPEG 编码与 Pillow 不同；布局、配色与几何按上游算法移植，视觉等价但成品像素/体积不同。
2. **媒体服务器范围**：宿主仅提供 Emby/Jellyfin 媒体库桥；上游的飞牛影视与 Plex（上游本身不支持 Plex）不在目标列表内。
3. **没有 `context.items` 服务**：用插件私有 `covers/state.json` 保存每库最新状态（输出路径、签名、SHA-256 等），语义对应上游 `context.items`；不再导入旧版 `output` 目录历史（新插件 ID 与旧数据无对应关系）。
4. **历史索引**：上游用 SQLite + FileLock；本插件用单进程 JSON 索引 + 互斥锁；旧版历史迁移未实现。历史保留、计数、删除、重新应用语义保留。
5. **字体**：为保持与上游视觉一致，默认字体/样例素材按上游随包提供；`render/assets/fonts/SOURCES.md` 与 OFL 文本记录来源与许可，其中文道潮黑、粗雅宋、Phosphate 上游声明不授予再分发权，公开再分发前请确认权利。Noto CJK 字体已随包，不再首次运行时下载；`clean_fonts` 仅清理数据目录中的同名 Noto 缓存（若存在），内置字体不受影响。Go 不支持可变字体轴，JosefinSans 使用默认字重。
6. **预览**：预览任务保留 120 秒；单次只允许一个渲染中的预览；异步/同步与失败文案对齐上游；二进制传输替代上游 `image_words` 打包（Neo iframe 可用）。
7. **素材缓存/清理**：仅当 tag 非空且 `clean_images=false` 时写缓存；`clean_images=true` 在生成结束后清空；缓存上限 128 项/48 MiB。
8. **自动触发**：见上节；`sync.completed` 宿主不提供（保留配置不触发）；`organizer.completed` 以逐条 `transfer.complete` 聚合替代；按 `media/exists` 定位受影响库；事件队列仅内存、无重启恢复；单窗口超过 64 个媒体退回全量刷新。
9. **停用语义**：Neo 插件进程停用后 iframe/动作/历史都不可用；仅配置 `enabled=false` 时插件仍运行、可手动生成/预览/查历史，只是不注册定时任务。
10. **UI 回退**：若宿主未授权 `ui:esm` 或 iframe 不可用，宿主可使用声明式 UI Schema 编辑全部可见配置与查看历史列表，但没有实时样例/当前设置预览/条件布局（请在 grant `ui:esm` 后使用 iframe 页面）。
11. **默认 cron**：上游由宿主按 `schedule_seconds=86400` 决定时刻；Neo 约定 `0 0 * * *`。
12. **配置保存**：`/config` 保存前校验启用的非法 cron 与 `library_targets`；保存后宿主会触发 `config_convergence` Init。

## API（iframe 代理路径，JSON 统一 `{success,message,data}`）

| 路径 | 方法 | 说明 |
|---|---|---|
| `/ping` | GET | 健康检查 |
| `/config` | GET/POST | 读取/保存完整配置 |
| `/state` | GET | 配置与媒体服务器摘要 |
| `/targets?servers=<JSON数组>` | GET | 启用服务器与所选服务器媒体库 |
| `/libraries?server_id=` | GET | 单服务器媒体库 |
| `/inventory` | GET | 排障用库存 |
| `/sample?style=&variant=` | GET | 样例图（二进制；`animated_wedge` 现场生成） |
| `/preview` | POST | `{config,async}` 当前设置预览（异步返回 `preview_id`） |
| `/preview_status?id=` | GET | 预览状态/元数据 |
| `/preview_image?id=` | GET | 预览图（二进制） |
| `/generate` | POST | 使用已保存配置生成一次（动作路由 `/generate`，超时 600s） |
| `/history` | GET | 历史列表与计数 |
| `/history_image?id=&thumbnail=1` | GET | 历史原图/缩略图（二进制） |
| `/history_delete` | POST | `{ids}` 清理历史 |
| `/history_apply` | POST | `{id}` 重新上传历史封面 |

`HandleAction` 支持上述 JSON 动作（`/generate` 为 cron/动作入口）；二进制接口仅通过代理。

## 验证

- `go test -mod=mod -count=1 ./...`：125 个顶层测试函数（含子用例共 264 项）PASS / 0 FAIL / 4 SKIP（WebP/APNG ffmpeg 集成 2 项、Windows 符号链接 2 项）；`go vet`、`gofmt` 通过。新增 #592 事件/定位测试覆盖：`media.scraped` 扩展字段与生成文件策略、`transfer.complete` 聚合去重、`media/exists` 请求与库定位过滤（已选服务器/`library_targets`）、未命中/全部失败跳过、部分失败、无身份或超过 64 个媒体回退全量刷新、生成目标库过滤、最新宿主直连契约测试。
- 全量 14 款：1195 顶层 / 2113 项（含子用例）PASS / 0 FAIL / 5 SKIP（MGC 4 + MeowMsg 既有 Windows 1）；其余 13 款与第 7 轮一致。
- UI：静态/语法断言 567 项通过；Chromium 模拟宿主冒烟 23 项通过（配置加载、目标选择、动态样例、预览、保存→生成、历史加载、重新应用、批量清理，0 页面错误）；`ui/bridge.js` 与最新宿主 `internal/api/plugin_bridge.js`（LF 归一化）内容一致（`ui_test.go` 断言）。
- 本机 ffmpeg 真机集成：GIF 动态生成端到端通过；本机 ffmpeg 4.2.4 仅带 GIF 编码器，WebP/APNG 真机集成跳过（编码器探测与输出校验用例覆盖）。未在真实 Emby/Jellyfin 上做浏览器端到端；建议安装后先使用 `dry_run` 预览，再对单个媒体库执行上传并确认主封面生效。

## 来源与许可

- 上游：`misthanl/cinecircuit-plugins` `cinecircuit_plugins/media_cover_generator` v1.0.10（GPL-3.0）。
- 字体/样例：上游 `assets/fonts`、`assets/sample-*`、`assets/source-*`；字体许可见 `render/assets/fonts/SOURCES.md` 与同目录 OFL 文本，样例来源见 `render/assets/sources/sample-sources.json`。
- 上游 GPL-3.0 许可证文本随插件源码见 `LICENSE`；本插件修改与宿主适配代码同样按 GPL-3.0 分发。
