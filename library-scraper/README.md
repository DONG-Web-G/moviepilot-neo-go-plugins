# 媒体库刮削（LibraryScraper）

MoviePilot Neo binary 插件，版本 `3.2.0`。最低宿主：Neo `1.0.17+`（`min_core_version: "1.0.17"`）。

- 来源：基于 `jxxghp/MoviePilot-Plugins` V3 `libraryscraper` 功能移植
- 插件 ID：`LibraryScraper`
- 二进制：`libraryscraper`（Linux amd64）
- 作者：`DONG-Web-G`
- 接入的宿主能力：动态 Cron 三态与 `ValidateCronExpr`（v1.0.15+）、`HostClient.ConfigSave`、v1.0.17 `HostClient.ConvertMediaIdentity`（IMDb/TVDB 等 NFO 身份 → TMDB）、宿主本地刮削接口 `POST /api/v1/media/scrape/local`（支持 `path` / `type_name` / `media_source` / `media_id` / `tmdbid`，v1.0.17 起另支持 `episode_group` 等）

## 功能

- **定时刮削 + 立即运行一次**：启用后向宿主注册动态 Cron 任务（标准 5 段 Vixie Cron；留空使用默认 `0 0 */7 * *`）；`onlyonce=true` 时在 3 秒后运行一次并持久化复位
- **多目录扫描**：`scraper_paths` 每行一个目录，支持 `#电影` / `#电视剧` 强制指定媒体类型；`exclude_paths` 按目录前缀排除；自动跳过 `.trickplay` 预览缓存；目标按「目录 + 媒体类型」去重
- **NFO 媒体身份**：扫描目标目录时读取 `movie.nfo` / `<目录名>.nfo` / `tvshow.nfo` 的 `uniqueid`（及旧式 `tmdbid`/`imdbid`/`tvdbid`/`doubanid`/`bangumiid`/`anilistid` 标签），按 `tmdb > imdb > tvdb > douban > bangumi > anilist` 优先级取第一个合法身份
- **身份提交与转换**：
  - `tmdb`：直接以 `tmdbid`/`media_source=themoviedb` + `media_id` 提交
  - `douban` / `bangumi` / `anilist`：直接以 `media_source` + `media_id` 提交
  - `imdb` / `tvdb`：调用宿主 v1.0.17 `ConvertMediaIdentity` 转为 TMDB 后提交；转换失败/未命中时记录 WARN 并回退为不传显式身份（由宿主按路径识别）
  - 无 NFO 身份：不传显式身份，由宿主按路径/文件名识别
- **宿主本地刮削调用**：`POST {api_url}/api/v1/media/scrape/local`，携带 `X-API-KEY`（宿主 API Token）；按宿主 `{success,message,data}` 响应判定结果，`HTTP 200 + success:false` 视为失败，401/5xx/非 JSON 响应逐项记录失败原因
- **动作**：`/config`（GET 读取 / POST 保存与校验）、`/scan`（仅本地扫描，不访问宿主）、`/run`（扫描并刮削）、`/status`（状态与配置摘要，不输出 API Token）
- **并发保护**：同一时刻只允许一个扫描/刮削任务；定时任务、`onlyonce`、手动 `/run` 交错时后续请求被拒绝并提示

## 配置项

| 配置项 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `enabled` | boolean | `false` | 是否启用定时刮削（禁用时清空动态 Cron） |
| `onlyonce` | boolean | `false` | 立即运行一次（约 3 秒后执行，随后自动复位并持久化 `false`） |
| `cron` | text | `0 0 */7 * *` | 5 段 Vixie Cron（分 时 日 月 周）；留空使用默认值；保存时非法表达式会被拒绝，Init 时非法值回退默认并告警 |
| `mode` | select | `""` | 保留上游 `force_all` 选项；当前宿主本地刮削按系统「刮削开关」策略执行，此字段暂不生效 |
| `scraper_paths` | textarea | 空 | 扫描根目录，每行一个；目录后可追加 `#电影` 或 `#电视剧` |
| `exclude_paths` | textarea | 空 | 排除目录，每行一个（按目录前缀匹配） |
| `err_hosts` | textarea | 空 | 保留兼容字段，当前不参与本地刮削调用 |
| `api_url` | text | `http://127.0.0.1:3001` | 宿主 HTTP 基地址；Neo 默认 `PORT=3001`（不是旧版 3000）。部署端口不同时必须改为实际地址 |
| `api_token` | password | 空 | 宿主全局 `API_TOKEN`，用于 `X-API-KEY` 调用 `/api/v1/media/scrape/local`；留空时尝试读取 `API_TOKEN` 环境变量 |

> **为什么需要 `api_url` / `api_token`**：宿主子进程环境变量采用最小白名单，**不再向插件注入 `API_TOKEN` / `MP_PUBLIC_URL`**；而 `/api/v1/media/scrape/local` 是管理员级本地刮削接口（仅接受管理员 JWT 或全局 `API_TOKEN`）。因此需要管理员在插件配置中显式填写宿主地址与 API Token。Token 会保存在插件配置中（仅管理员可查看/编辑），请勿在日志或公开渠道分享；如后续宿主提供插件级本地刮削能力，可移除该配置项。测试/自建环境也可用 `API_TOKEN`、`MP_PUBLIC_URL` 环境变量覆盖。对应宿主能力缺口已提交 [Issue #567](https://github.com/4Nest/moviepilot-neo-go/issues/567)。

## 动作接口

| 动作 | 方法 | 说明 |
|---|---|---|
| `/config` | GET / POST | 读取或保存配置；POST 校验 Cron/API 地址与 `mode`，保存时复位 `onlyonce` 并按需调度运行 |
| `/scan` | POST | 仅本地扫描目标并解析 NFO 身份，不访问宿主 API |
| `/run` | POST | 扫描并调用宿主本地刮削接口执行刮削 |
| `/status` | POST | 查看启用状态、Cron、路径、API 地址、Token 是否已配置、是否运行中 |

## 定时与一次性语义

- **动态 Cron**：`Init` 返回 `CronJobs`（三态语义：禁用时返回非 nil 空切片以清空旧任务；启用时返回单条 `LibraryScraperJob` / `Expr=cron` / `Action=/run`）；`RuntimeStatus` 心跳同步。
- **Cron 校验**：使用 SDK `ValidateCronExpr`（与宿主 v1.0.17 的 5 段 Vixie 校验一致）；`cron` 留空按默认 `0 0 */7 * *`。保存时非法表达式直接报错，`Init`（例如宿主导入非法旧配置）回退默认并记录 WARN，避免宿主因非法表达式跳过调度。
- **onlyonce**：`Init` 或 `/config` 读取到 `onlyonce=true` 时，先将其复位为 `false` 并调用 `ConfigSave` 持久化，成功后延迟 3 秒异步运行一次；持久化失败时保留 `true`、不启动运行，等待下次 Init 重试。宿主在插件回写配置后补发第二次收敛 `Init` 时，第二次 `Init` 看到 `onlyonce=false`，不会取消/重复已调度的一次性运行（与三款 1.1.1 插件相同处理；背景见宿主 Issue #563）。
- **任务预算**：宿主为 `/run` 动作（内置长动作白名单）与定时任务均提供 10 分钟预算；插件对每次 `/run` 或 onlyonce 使用 10 分钟上下文上限。目标很多时请拆分 `scraper_paths` 或依赖定时任务分批。

## 权限

`config:read`、`config:write`、`kv:read`、`kv:write`、`metadata:read`（`metadata:read` 用于 v1.0.17 `ConvertMediaIdentity` / 元数据查询）。不再声明未实现的 `transfer.complete` / `media.scraped` 事件订阅。

## 与上游的对应关系与差异

- 上游 V3 通过内部整理链（`TransferHistoryOper` + `MediaScraper`）直接读写 NFO/图片，并可读取整理历史中的 `episode_group`；Neo 插件不允许直接访问宿主数据库与内部服务，因此改为调用宿主本地刮削 REST。
- 上游 `mode=force_all` 控制是否覆盖已有元数据/图片；当前宿主本地刮削接口不接收该开关，按系统「刮削设置 → 刮削开关」三态策略执行，插件保留 `mode` 字段但暂不生效（宿主 Issue [#567](https://github.com/4Nest/moviepilot-neo-go/issues/567)）。
- 上游「季级剧集组沿用」依赖整理历史的 `episode_group` 与该剧各季映射；宿主插件桥 `GET /host/v1/transfer/history` 的 `TransferHistoryEntry` 目前不返回 `episode_group` 与 `media_source/media_id`，`transfer.complete` 事件 DTO 也不含 `episode_group`，因此本插件暂无法取得可信的季级剧集组，未实现该能力（宿主 Issue [#568](https://github.com/4Nest/moviepilot-neo-go/issues/568)，待宿主补齐后可接入）。
- 上游 NFO 身份识别覆盖 TMDB/IMDb/TVDB 等；Neo 本地刮削 REST 直接支持 TMDB/Douban/Bangumi/AniList 身份，IMDb/TVDB 通过 `ConvertMediaIdentity` 转 TMDB 后提交（转换失败时回退路径识别）；若宿主后续允许本地刮削直接接受 IMDb/TVDB 身份，可移除转换步骤。

## 已知限制

1. **依赖全局 API Token**：当前没有插件级本地刮削桥能力，需在插件配置中保存宿主 `API_TOKEN`；该 Token 为管理员级凭据，插件配置页/存储对管理员可见。建议宿主后续增加受权限约束的本地刮削插件能力（宿主 Issue [#567](https://github.com/4Nest/moviepilot-neo-go/issues/567)）。
2. **`mode` 与 `err_hosts` 不生效**：保留配置键与表单字段以兼容旧配置，当前不改变宿主刮削策略。
3. **季级剧集组未实现**：受宿主整理历史桥字段限制（宿主 Issue [#568](https://github.com/4Nest/moviepilot-neo-go/issues/568)）；多季剧集根目录只提交剧集身份，宿主会按自身季目录发现逻辑处理。
4. **NFO IMDb/TVDB 依赖宿主转换**：`ConvertMediaIdentity` 未命中/失败会回退路径识别并记录 WARN，可能识别失败或与 NFO 不一致；TMDB/Douban/Bangumi/AniList NFO 身份直接提交更可靠。
5. **串行刮削**：逐目标串行调用；单轮耗时受宿主 10 分钟预算限制。`/run` 与定时任务并发时由插件拒绝后到者。
6. **本地路径与宿主权限**：刮削目标必须在宿主可访问的本地路径且不属于敏感路径；宿主会拒绝非法/敏感路径并返回 `success:false`，插件逐项记录失败。
7. **API 地址/端口**：默认 `http://127.0.0.1:3001` 对应 Neo 默认 `PORT=3001`；容器或自定义端口部署需在配置中修改，否则连接失败。
8. **不支持自定义词表/识别参数**：本地刮削使用宿主系统设置与识别引擎，插件不额外传递识别参数。

## 构建与测试

```bash
cd library-scraper
go test -mod=mod -count=1 -timeout=120s ./...
go vet -mod=mod ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=mod -trimpath -ldflags "-s -w" -o libraryscraper .
```

本版本结果：14 个顶层测试函数（含 5 个子用例共 19 项）全部通过、`go vet` 通过；`main.go` / `main_test.go` 的 `gofmt -l` 无输出（`vendor/` 为宿主 SDK 原样同步，不格式化）；Linux amd64 二进制为 ELF64 x86-64。

测试覆盖：配置解析与归一化（布尔/字符串兼容、空 Cron、非法 Cron/API 地址/mode 回退与严格保存拒绝、env Token/URL 回退）、动态 Cron 生成/禁用清空/非法回退、`RuntimeStatus`、NFO 身份解析（TMDB/IMDb/TVDB/Douban/Bangumi/AniList、优先级、旧式标签、非法值）、目录扫描（电影/电视剧目标、`.trickplay`、排除目录、去重、类型推断）、请求构造与鉴权（TMDB/IMDb 转换/豆瓣/TVDB 转换失败回退、`X-API-KEY`）、响应分类（`200+success:false`、401、500、非 JSON、成功）、缺少 Token 与无目标行为、宿主收敛下 onlyonce 只运行一次且仅持久化一次、持久化失败保留开关、`/config` 校验与部分更新、`/status` 不泄露 Token、`OnCron` 分发/全失败/未知任务、UISchema 配置键与 `manifest.yaml` 一致性。

## 迁移说明（3.1.3 → 3.2.0）

- 新增 `api_url`、`api_token` 配置；旧版本依赖的 `MP_PUBLIC_URL` / `API_TOKEN` 环境变量在宿主当前版本不会注入，升级后请填写两项配置（`api_url` 默认 `http://127.0.0.1:3001`）。
- `cron` 与 `onlyonce` 现已真正生效（旧 3.1.3 仅保存字段未调度）；`onlyonce` 在 Init 或保存配置后约 3 秒运行。
- `onlyonce` 复位与任务调度在宿主第二次收敛 Init 下保持幂等；`Init` 内复位失败时保留开关等待重试。
- 清单移除未使用的 `transfer.complete` / `media.scraped` 事件订阅与缺失的 `icon` 引用，新增 `metadata:read` 权限；`min_core_version` 提升到 `1.0.17`。
- 安装包重新打包为 `LibraryScraper-3.2.0-linux-amd64.tar.gz`（二进制权限 `0755`，修正 3.1.3 包内二进制为 `0644` 的问题）。
