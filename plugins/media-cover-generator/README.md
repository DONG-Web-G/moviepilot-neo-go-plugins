# 媒体库视觉封面（MediaCoverGenerator）

MoviePilot Neo binary 插件，版本 `1.0.0`。移植自 **misthanl/cinecircuit-plugins** 的 **`media_cover_generator` v1.0.10**（上游作者 misthanl，上游项目 GPL-3.0），在 Neo 上保留上游的 14 个样式选项（含多图拼贴 4 种变体与 3 种动态样式，共 17 种构图）、文字/背景效果、动态封面、预览、历史与事件触发语义；媒体库素材读取与主封面上传改由宿主 v1.0.18+ 的受控桥接执行，媒体服务器凭据始终留在宿主。

## 宿主与权限

- 最低宿主：**Neo `1.0.18+`**（需要 `mediaserver.library_media.v1` 与 `mediaserver.library_artwork.write.v1`，分别用于媒体库/条目/图片字节读取与库主封面上传；上游 #591 在 v1.0.18 正式发布）。
- 权限：`config:read`、`config:write`、`mediaserver:read`、`mediaserver:write`、`ui:esm`。
- 事件：`transfer.complete`、`media.scraped`。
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
  - 事件：`trigger_event` 可选整理完成/同步完成/刮削完成；映射到宿主 `transfer.complete`/`media.scraped`/（同步完成暂无宿主事件）；延迟窗口内合并重复事件，窗口结束后生成一次。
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

## 事件与定时（宿主能力限制）

宿主 v1.0.18 的 #592 仍处于 open 状态，尚未提供 `sync.completed`、批量 `organizer.completed` 或“按媒体定位目标库”的接口。因此本插件的自动触发作如下**明确降级**：

- 整理完成 → `transfer.complete`（逐条）；刮削完成 → `media.scraped`（逐条）；同步完成暂时没有宿主事件，配置项保留但事件不会触发（日志记录）。
- 事件触发**不能只刷新包含该媒体的库**：延迟窗口结束后，按当前 `library_targets`（非空）刷新所选媒体库；若为空则刷新所选服务器的全部库。可能比上游多生成/刷新其他库。
- 事件延迟窗口内重复事件合并；定时器仅存在内存中，插件重启/宿主重启后未执行的延迟任务会丢失（README 明示；不静默补偿）。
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
8. **自动触发**：见上节；`sync.completed` 暂不可用，无按媒体定位库；事件队列仅内存、无重启恢复。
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

- `go test -mod=mod -count=1 ./...`：112 个顶层测试函数（含子用例共 221 项）PASS / 0 FAIL / 4 SKIP（WebP/APNG ffmpeg 集成 2 项、Windows 符号链接 2 项）；`go vet`、`gofmt` 通过。
- UI：静态/语法断言 567 项通过；Chromium 模拟宿主冒烟 23 项通过（配置加载、目标选择、动态样例、预览、保存→生成、历史加载、重新应用、批量清理，0 页面错误）；`ui/bridge.js` 与宿主 v1.0.18 官方文件 SHA-256 一致（`ui_test.go` 断言）。
- 本机 ffmpeg 真机集成：GIF 动态生成端到端通过；本机 ffmpeg 4.2.4 仅带 GIF 编码器，WebP/APNG 真机集成跳过（编码器探测与输出校验用例覆盖）。未在真实 Emby/Jellyfin 上做浏览器端到端；建议安装后先使用 `dry_run` 预览，再对单个媒体库执行上传并确认主封面生效。

## 来源与许可

- 上游：`misthanl/cinecircuit-plugins` `cinecircuit_plugins/media_cover_generator` v1.0.10（GPL-3.0）。
- 字体/样例：上游 `assets/fonts`、`assets/sample-*`、`assets/source-*`；字体许可见 `render/assets/fonts/SOURCES.md` 与同目录 OFL 文本，样例来源见 `render/assets/sources/sample-sources.json`。
- 上游 GPL-3.0 许可证文本随插件源码见 `LICENSE`；本插件修改与宿主适配代码同样按 GPL-3.0 分发。

