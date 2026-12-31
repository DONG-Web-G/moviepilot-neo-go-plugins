# 媒体库刮削（LibraryScraper）

MoviePilot Neo binary 插件（版本 `3.3.3`）。仅面向最新宿主原生契约（`media.scrape.local.v1` 本地刮削桥、`transfer.history_context.v1` 整理历史上下文），不再兼容或回退旧宿主 REST。最低安装版本由 `manifest.yaml` 的 `min_core_version` 约束。

- 来源：基于 `jxxghp/MoviePilot-Plugins` V3 `libraryscraper` 功能移植
- 插件 ID：`LibraryScraper`
- 二进制：`libraryscraper`（Linux amd64）
- 作者：`DONG-Web-G`
- 接入的宿主能力：
  - 动态 Cron 三态与 `ValidateCronExpr`（v1.0.15+）、`HostClient.ConfigSave`
  - v1.0.17 `HostClient.ConvertMediaIdentity`（IMDb/TVDB 等 NFO 身份 → TMDB）
  - **受控本地刮削桥（Issue [#567](https://github.com/4Nest/moviepilot-neo-go/issues/567)）** `HostClient.ScrapeLocalMedia`（`POST /host/v1/media/scrape/local`，能力位 `media.scrape.local.v1`，复用 `storage:write` 权限；支持请求级 `mode`、`season`/`episode`、`episode_group`）
  - **Issue [#568](https://github.com/4Nest/moviepilot-neo-go/issues/568) 整理历史上下文**：`GET /host/v1/transfer/history` 暴露 `media_source`/`media_id`/`episode_group`（能力位 `transfer.history_context.v1`）

### 3.3.3 第三轮终极联动审查更新（宿主 main c89204b）

- **配置保存迁移宿主 CAS**：新增 `config_cas.go`，`Init` 一次性开关复位与 `/config` 保存统一改用 `ConfigGetWithRevision` + `ConfigSaveIfMatch`（412 冲突重试 3 次、缺失修订版本拒绝写入、绝不回退无条件 `ConfigSave`），合并时保留宿主未知键并清理退役键 `api_url` / `api_token` / `clear_api_token`，避免与宿主配置页并发保存互相覆盖及旧凭据残留。
- **TMDB 身份转换缓存修正**：`lookupTMDBConverted` 仅对成功结果与确认未命中（0）写缓存，网络/调用等瞬时错误不再负缓存，避免一次元数据抖动导致进程生命周期内永久降级路径识别；同时防御 nil ctx。
- 复核最新宿主 `ScrapeLocalMedia` / `ConvertMediaIdentity` / `ListTransferHistory` 等桥契约、权限与 UISchema 均匹配；#604/#614/#630/#632/#628/#629 对 LibraryScraper 不适用；上游核心逻辑未改动。

## 功能

- **定时刮削 + 立即运行一次**：启用后向宿主注册动态 Cron 任务（标准 5 段 Vixie Cron；留空使用默认 `0 0 */7 * *`）；`onlyonce=true` 时在 3 秒后运行一次并持久化复位
- **多目录扫描**：`scraper_paths` 每行一个目录，支持 `#电影` / `#电视剧` 强制指定媒体类型（对齐上游：恰好一个 `#` 才切分后缀；根下同时存在 `电影`/`电视剧` 分类目录时只处理匹配分类）；`exclude_paths` 按目录路径分量排除（兼容末尾斜杠并剪枝目录）；自动跳过并剪枝 `.trickplay` 预览缓存目录
- **类型识别优先级（对齐上游）**：强制类型 > 文件名季集/集号识别（如 `S01E01`/`1x01`/`第1集`）> 扫描根相对目录中的精确分类层（`电视剧`/`tv`/`series` 与 `电影`/`movie`/`movies`，不区分英文大小写）> 显式季目录父级 > 默认电影；修复无分类目录名下剧集被误判为电影的问题
- **媒体后缀**：`.mkv/.mp4/.avi/.mov/.wmv/.ts/.m2ts/.rmvb/.flv/.webm/.iso` 之外补齐宿主支持的 `.strm` 及常见 `.mpg/.mpeg/.m4v/.vob/.asf`
- **目标粒度（电视剧）**：
  - 剧集根目录（`tvshow.nfo`、剧集海报/背景/Logo）
  - 各季目录（季海报、`season.nfo`，并携带该季剧集组）
  - 各单集媒体文件（`<文件名>.nfo`、`-thumb.jpg`）——显式覆盖单集 NFO/缩略图；多集文件（`S01E01-E02`/`S01E01E02`）请求不强制单一 `episode`，交由宿主解析完整集号列表写多集 NFO
  - 电影：电影在扫描根子目录中（或扫描根自身含电影 NFO）时提交所在目录（`movie.nfo`、海报等）；文件直接平铺在扫描根且根无电影 NFO 时按上游 `__get_scrape_item` 回退为单文件目标，避免多部平铺电影合并为一个根目录目标
- **NFO 媒体身份**：读取 `movie.nfo` / `<目录名>.nfo` / `tvshow.nfo` 的 `uniqueid`（及旧式 `tmdbid`/`imdbid`/`tvdbid`/`doubanid`/`bangumiid`/`anilistid` 标签），按 `tmdb > imdb > tvdb > douban > bangumi > anilist` 优先级取第一个合法身份；电视剧季目录/单集会自动向上继承剧集根 `tvshow.nfo` 的身份
- **身份提交与转换**：
  - `tmdb`：直接以 `tmdbid`/`media_source=themoviedb` + `media_id` 提交
  - `douban` / `bangumi` / `anilist`：直接以 `media_source` + `media_id` 提交
  - `imdb` / `tvdb`：调用宿主 `ConvertMediaIdentity` 转为 TMDB 后提交；转换失败/未命中时记录 WARN 并回退为不传显式身份（由宿主按路径识别）；转换结果按身份缓存
  - 无 NFO 身份：不传显式身份，由宿主按路径/文件名识别
- **宿主受控本地刮削桥**：`HostClient.ScrapeLocalMedia`（`media.scrape.local.v1`），无需保存宿主全局 `API_TOKEN` 或填写宿主地址；请求级 `mode` 与 `episode_group` 由宿主在当次请求内应用，绝不修改系统刮削设置。宿主桥未连接时直接报错，不回退旧宿主 REST
- **请求级覆盖模式**：`mode` 配置映射为宿主请求级模式——默认 `""` → `missing_only`（仅补齐缺失 NFO/图片，保留已有文件）；`force_all` → `force_all`（覆盖已有 NFO/图片，仍尊重管理员显式关闭的 skip 项）。不修改宿主全局设置
- **季级剧集组沿用**：电视剧通过 `GET /host/v1/transfer/history`（分页按 `status=true` 拉取后客户端按媒体身份匹配）读取整理历史；按 `(date, id)` 倒序取每季最近一次带 `episode_group` 的记录，展开 `S01`/`S01-S03` 季范围，按媒体身份（`media_source:media_id` 与转换后的 `tmdb:<id>` 双键）匹配；为季目录与单集请求写入 `episode_group`；查询历史失败时记录告警并跳过剧集组沿用（不影响刮削）
- **单集请求优化**：非 `force_all` 模式下，若单集的 `.nfo` 与 `-thumb.jpg` 均已存在则跳过该单集文件请求；剧集/季目录目标仍保留（宿主快速跳过已存在资产）
- **宿主 #582 递归目录刮削适配（桥执行顺序）**：宿主支持电视剧目录递归刮削单集时，目录请求的 `episode_group` 对整目录生效。插件在不改变目标集合与请求数的前提下调整桥执行顺序：`missing_only` 先执行各季目录与单集目标、最后执行剧集根目录补齐遗漏，避免无剧集组的根目录递归先用默认编排写入单集 NFO 导致剧集组丢失；`force_all` 先执行剧集根目录、再执行各季目录与单集目标，由后执行者覆写正确剧集组
- **媒体服务器刷新与 `media.scraped`**：上游本插件不订阅事件、不直接刷新 Emby/Jellyfin/Plex；宿主本地刮削桥在写入资产后自动广播 `media.scraped` 并对写入路径做媒体服务器防抖局部刷新（桥内部与本地刮削执行链共用 `executeLocalMediaScrape`）在写入资产后自动广播 `media.scraped`（含 #592 details/items）并对写入路径做媒体服务器防抖局部刷新，插件不重复刷新以免循环或重复请求
- **动作**：`/config`（GET 读取 / POST 保存与校验）、`/scan`（仅本地扫描，不访问宿主）、`/run`（扫描并刮削）、`/status`（状态与配置摘要；含 `bridge_supported`、`mode_effective`）
- **并发与停止保护**：同一时刻只允许一个扫描/刮削任务；定时任务、`onlyonce`、手动 `/run` 交错时后续请求被拒绝并提示。`Stop`（对齐上游 `stop_service`/`_event`）取消尚未触发的 `onlyonce` 定时器并取消在途刮削上下文，刮削循环逐项检查 `ctx` 取消/超时即停止后续请求；重复 `scheduleOnce` 替换旧定时器。整理历史分页在宿主忽略 `page` 参数重复返回同一页时提前终止

## 配置项

| 配置项 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `enabled` | boolean | `false` | 是否启用定时刮削（禁用时清空动态 Cron） |
| `onlyonce` | boolean | `false` | 立即运行一次（约 3 秒后执行，随后自动复位并持久化 `false`） |
| `cron` | text | `0 0 */7 * *` | 5 段 Vixie Cron（分 时 日 月 周）；留空使用默认值；保存时非法表达式会被拒绝，Init 时非法值回退默认并告警 |
| `mode` | select | `""` | 请求级覆盖模式：默认（补齐缺失，映射宿主 `missing_only`）；`force_all`（覆盖所有元数据和图片） |
| `scraper_paths` | textarea | 空 | 扫描根目录，每行一个；目录后可追加 `#电影` 或 `#电视剧` |
| `exclude_paths` | textarea | 空 | 排除目录，每行一个（按目录前缀匹配） |
| `err_hosts` | textarea | 空 | 保留兼容字段，当前不参与本地刮削调用 |

> **已移除旧宿主回退配置**：`api_url`、`api_token`（以及临时清空开关）仅服务于旧宿主 REST 回退，现已随回退逻辑一并移除；插件不再保存任何宿主 API Token。

## 动作接口

| 动作 | 方法 | 说明 |
|---|---|---|
| `/config` | GET / POST | 读取或保存配置；POST 校验 Cron 与 `mode`，保存时复位 `onlyonce` 并按需调度运行 |
| `/scan` | POST | 仅本地扫描目标并解析 NFO 身份，不访问宿主；返回目录/季/单集目标列表 |
| `/run` | POST | 扫描并调用宿主本地刮削桥执行刮削 |
| `/status` | POST | 查看启用状态、Cron、模式、桥支持、路径、是否运行中 |

## 定时与一次性语义

- **动态 Cron**：`Init` 返回 `CronJobs`（三态语义：禁用时返回非 nil 空切片以清空旧任务；启用时返回单条 `LibraryScraperJob` / `Expr=cron` / `Action=/run`）；`RuntimeStatus` 心跳同步。
- **Cron 校验**：使用 SDK `ValidateCronExpr`（与宿主 v1.0.17 的 5 段 Vixie 校验一致）；`cron` 留空按默认 `0 0 */7 * *`。保存时非法表达式直接报错，`Init`（例如宿主导入非法旧配置）回退默认并记录 WARN，避免宿主因非法表达式跳过调度。
- **onlyonce**：`Init` 或 `/config` 读取到 `onlyonce=true` 时，先将其复位为 `false` 并调用 `ConfigSave` 持久化，成功后延迟 3 秒异步运行一次；持久化失败时保留 `true`、不启动运行，等待下次 Init 重试。
- **宿主 Init reason（#563）**：`InitRequest.Reason == config_convergence` 时只应用配置并返回运行态，**不消费 onlyonce、不重写配置、不取消/重排一次性任务**；同配置重复 Init 看到已持久化的 `onlyonce=false` 不会重复执行。`user_save`/`startup`/`reload` 按正常流程消费一次性开关。
- **任务预算**：宿主为 `/run` 动作与定时任务均提供 10 分钟预算；插件对每次 `/run` 或 onlyonce 使用 10 分钟上下文上限。目标很多时请拆分 `scraper_paths` 或依赖定时任务分批。

## 权限

`config:read`、`config:write`、`metadata:read`、`storage:write`、`transfer:read`。

- `config:read` / `config:write`：插件配置读写与收敛。
- `metadata:read`：`ConvertMediaIdentity`（内部走 `/host/v1/metadata/search`）身份转换。
- `storage:write`：宿主受控本地刮削桥（写 NFO/图片）复用该权限；首次升级需管理员批准。
- `transfer:read`：读取整理历史以沿用季级剧集组；未授权时仅跳过剧集组沿用并记录 WARN，刮削本身仍可用。
- 已移除从未调用的 `kv:read` / `kv:write` 权限；不声明未实现的 `transfer.complete` / `media.scraped` 事件订阅。

## 与上游的对应关系与差异

- 上游 V3 通过内部整理链（`TransferHistoryOper` + `MediaScraper`）直接读写 NFO/图片，并可按季在递归刮削时套用 `episode_group`；Neo 插件通过宿主受控本地刮削桥完成等价能力，不直接访问宿主数据库与内部服务。
- 上游 `mode=force_all` 控制是否覆盖已有元数据/图片；新宿主请求级 `mode` 已对接到位（`""` → `missing_only`，`force_all` → `force_all`），不改全局设置。宿主桥按每次请求的 `mode` 执行，与全局刮削开关解耦。
- 上游「季级剧集组沿用」依赖整理历史的 `episode_group` 与季范围文本；本插件从 `GET /host/v1/transfer/history` 读取新暴露的 `episode_group`/`season`/`media_source`/`media_id`，按上游同样的 `(date,id)` 倒序与 `S01`/`S01-S03` 展开规则实现。与上游差异：
  - 新宿主整理历史接口虽已支持单组 `media_source`/`media_id` 过滤（`transfer.history_filter.identity.v1`），但单部作品需同时按 NFO 原始外部身份与换算后的 `tmdb` 身份多键匹配，服务端单身份过滤无法一次覆盖，故分页拉取 `status=true`（每页 200，宿主上限 200）后客户端匹配；单轮最多扫描 25 页 × 200 条 = 5000 条，超出时记录 WARN 并可能遗漏较早记录的剧集组。
- 上游对单集文件（扁平目录或无重命名目录层级时）会直接以文件为目标；本插件对电视剧提交剧集根、季目录与单集文件目标（显式提交单集目标），并通过桥内执行顺序保证宿主 #582 递归刮削下季级剧集组不被剧集根目录请求抢占/覆盖；电影在文件直接平铺于无 NFO 的扫描根时回退为单文件目标（其余情况按电影目录目标）。上游 `TV_RENAME_FORMAT`/`MOVIE_RENAME_FORMAT` 自定义层级和 `SCRAP_FOLLOW_TMDB=false` 时从整理记录回填标题未在插件桥暴露，分别由宿主识别/刮削链按系统设置处理。
- 上游 NFO 身份识别覆盖 TMDB/IMDb/TVDB 等；本插件直接提交 TMDB/Douban/Bangumi/AniList 身份，IMDb/TVDB 通过 `ConvertMediaIdentity` 转 TMDB 后提交（转换失败时回退路径识别）。

## 本轮更新（第二轮宿主联动审查）

- **仅面向最新宿主，移除旧宿主 REST 回退**：删除 `media.scrape.local.v1` 未宣告时的 REST 回退分支，以及仅服务回退的 `api_url`/`api_token` 配置项与 UI 字段、REST 客户端代码（`runScrape`）；刮削统一走 `ScrapeLocalMedia` 桥，宿主未连接时明确报错。
- **移除旧宿主剧集组能力门控**：`applyEpisodeGroups` 直接读取整理历史（最新宿主原生具备 `transfer.history_context.v1`），不再做 `HasHostFeature` 探测跳过。
- **权限最小化**：移除从未调用的 `kv:read`/`kv:write` 权限（`manifest.yaml` 与代码同步），保留 `config:read`、`config:write`、`metadata:read`、`storage:write`、`transfer:read`。
- **#613 契约核对**：本插件不调用 `CheckMediaExists`，无丢弃/篡改 `media_source`/`media_id` 的绕行代码；补充 `MediaExistsRequest`/`MediaExistsLocation` JSON tag 与能力位字面量契约测试。

## 已知限制

1. **需要宿主本地刮削桥**：必须具备 `media.scrape.local.v1` 与 `transfer.history_context.v1` 的最新宿主；不再支持 v1.0.17 等无桥旧宿主。
2. **`force_all` 的请求量与重复剧集资产**：宿主对每次单集文件请求也会检查/重写剧集根与季级资产（`mode=force_all` 时会重写）；大库执行 `force_all` 可能较慢并产生较多图片下载，建议分批或优先使用默认补齐模式。
3. **整理历史客户端多键匹配**：新宿主整理历史接口虽已支持单组 `media_source`/`media_id` 过滤（`transfer.history_filter.identity.v1`），但单部作品需同时按 NFO 原始外部身份与换算后的 `tmdb` 身份多键匹配，服务端单身份过滤无法一次覆盖，故客户端分页匹配上限 5000 条（含重复页保护）；整理历史非常长时较早的季级剧集组可能未沿用。无本地 NFO 身份且未传显式身份的电视剧目录也不预取剧集组，由宿主按路径识别。
4. **多集文件解析依赖宿主**：多集文件不传单一 `episode` 交由宿主解析完整集号列表与剧集组；若个别文件名命名极不规范导致宿主解析器未识别多集范围，则退化为宿主可解析到的集号。
5. **自定义重命名目录层级**：用户自定义复杂 `MOVIE_RENAME_FORMAT` 多层分类目录时桥未暴露该设置，极端层级下可能退化为目录目标。
6. **NFO IMDb/TVDB 依赖宿主转换**：`ConvertMediaIdentity` 未命中/失败会回退路径识别并记录 WARN（业务降级，非宿主版本兼容）。
7. **串行刮削**：逐目标串行调用；单轮耗时受宿主 10 分钟预算限制。`/run` 与定时任务并发时由插件拒绝后到者。
8. **本地路径与宿主权限**：刮削目标必须在宿主允许的本地媒体库/STRM 受控根目录内且不属于敏感路径；宿主会拒绝非法/敏感路径并返回 `success:false`，插件逐项记录失败。
9. **权限升级**：`storage:write`、`transfer:read` 权限升级后需管理员在宿主中批准；未批准时桥刮削按项失败（403）并记录告警。
10. **不支持自定义词表/识别参数**：本地刮削使用宿主系统设置与识别引擎，插件不额外传递识别参数。

## 构建与测试

```bash
cd library-scraper
go test -mod=mod -count=1 -timeout=120s ./...
go vet -mod=mod ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=mod -trimpath -ldflags "-s -w" -o libraryscraper .
```

验证命令：`go test -mod=mod -count=1 ./...`、`go vet -mod=mod ./...`、`GOOS=linux GOARCH=amd64 go build -mod=mod` 与 `pluginsdk.LoadManifestFile`（`manifest_validate_test.go`）。

测试覆盖：配置解析与归一化、动态 Cron、NFO 身份解析、季号/季范围/季集文件名解析、电视剧目录/季目录/单集目标扫描与排除、NFO 身份继承、桥身份映射（TMDB/IMDb/豆瓣/TVDB 转换回退）、受控桥请求字段、桥失败分类、请求级 `mode`、整理历史剧集组沿用（含 IMDb→TMDB 转换）、非 `force_all` 单集跳过、宿主桥未连接报错、Init reason 幂等、onlyonce 收敛与持久化失败、`/config`、`/status`、`OnCron`、UISchema/Manifest 权限一致、`MediaExistsRequest` JSON tag 契约；`upstream_align_test.go` 覆盖强制类型过滤、无分类名电视剧识别、平铺电影单文件回退、多集请求省略单集 `episode` 与桥执行顺序、`Stop` 取消、历史重复页终止保护。

## 迁移说明

- 仅支持最新宿主（主模型统一将 `min_core_version` 设为 `"1.0.19-0"`）；旧配置中的 `api_url`/`api_token` 不再读取，也不会被写回。
- `storage:write`、`transfer:read` 权限需管理员批准。
- `mode` 请求级生效：默认补齐缺失（`missing_only`），选择 `force_all` 时覆盖已有 NFO/图片。
- `Init` 识别宿主 `reason=config_convergence`，收敛轮不重复消费/回写 `onlyonce`。
