# 媒体库服务器刷新（MediaServerRefresh）

MoviePilot Neo binary 插件，版本 `1.0.5`。移植自 **jxxghp/MoviePilot-Plugins** 的 **MediaServerRefresh v1.3.3**（上游作者 `jxxghp`，`plugins.v2/mediaserverrefresh` 为上游最新维护分支），在 Neo 上保留上游的事件触发、指定媒体服务器选择、延迟防抖聚合与 Emby/Jellyfin/Plex 刷新语义，刷新动作改由宿主媒体服务器网关执行，API Key 等凭据始终留在宿主。

- 上游来源：`jxxghp/MoviePilot-Plugins` commit `f346efeefb24010af03bd1fd25f3a9eafa7203b6`，`plugins.v2/mediaserverrefresh/__init__.py`（`plugin_version = "1.3.3"`）
- 宿主基线：仅面向最新宿主 `6549ec6` 及之后（含 #591 `ListMediaServers` 轻量清单、#611 `RefreshMediaServer` `library_id`/`server` 契约修复；`min_core_version` 由发布方统一设为 `1.0.19-0`），不再保留旧宿主能力门控与盲 `by_path` 回退
- 作者：`DONG-Web-G`
- 类型：Neo binary 插件（hybrid iframe 配置页）
- 图标：上游 `icons/refresh2.png`（`jxxghp/MoviePilot-Plugins`，GPL-3.0，作者 `jxxghp`），本地化为 `icon.png`

### 1.0.5 手机端小屏布局补充

- 新增 `@media (max-width: 640px)` 小屏规则：收紧 `.wrap` 与 Vuetify 栅格间距，操作按钮栏折行且按钮文字保持单行（不再竖排断字），Toast 宽度不超过视口 92%。主题沿用宿主 CSS 令牌映射。

### 1.0.4 第三轮终极联动审查更新（宿主 main c89204b）

- **事件刷新改为异步执行**：`OnEvent` 在 `Delay=0` 时同步执行 `refreshBatch`（最长 45s 预算，含媒体服务器枚举与 Jellyfin 根库刷新）会超过宿主 `EventDeliveryTimeout=2s` 导致投递失败并阻塞事件队列；改为 `dispatchAsyncRefresh` 异步入队（立即返回，预检使用 `context.WithoutCancel`），新增 `TestOnEventDoesNotBlockOnSlowRefresh` 回归测试。
- **配置保存迁移宿主 CAS**：`saveConfig` 改用 `ConfigGetWithRevision` + `ConfigSaveIfMatch`（412 重读重放、缺 revision 拒绝、绝不回退无条件覆盖），新增 `config_cas_test.go` 覆盖冲突重试/耗尽/缺失修订版本。
- 复核 `RefreshMediaServer`（#611 `mode=library` + `library_id`）、`ListMediaServers`/`ListAnnualMediaServers` 与权限契约；上游核心逻辑未改动。

## 功能

- 监听宿主 `transfer.complete` 事件；仅在插件已启用且事件成功时刷新媒体库（宿主只在成功整理路径发布 `transfer.complete`，失败走 `transfer.failed`；`success` 校验为防御性兼容）
- 上游 `mediaservers`（媒体服务器多选）：**只刷新选中且已启用/已连接的实例**；留空时不刷新任何服务器（与上游 `service_infos` 返回 `None` 一致，不表示全部服务器）
- 复刻上游 1.3.3 Emby / Jellyfin / Plex 三类处理：
  - **Emby / Plex**：上游 `refresh_library_by_items(items)` 经宿主桥按批次内去重后的入库目标路径逐个提交局部刷新（`mode=by_path`，`server` 为选中实例名，`media_type` 取对应条目类型）
  - **Jellyfin**：上游 `refresh_root_library()` 对整批只触发一次根库刷新（`mode=library`，每选中实例每批一次）
- 上游 1.3.3 `debounce_delay` 防抖聚合：`delay > 0` 时把条目追加到 `pending_items` 并把截止时间顺延为 `now + delay`（滑动尾沿防抖），窗口静默结束后一次性批量刷新；使用异步定时器避免阻塞宿主 2s 事件投递，`delay = 0` 时在事件回调内立即单条刷新
- `Stop` 对应上游 `stop_service`（`_end_time = 0` 且保留 `_pending_items`）：取消等待并异步提交剩余 pending 批次；重 `Init` 则丢弃上一代未到期 pending，避免跨代误刷
- 刷新目标路径与宿主自身整理链路口径一致：优先 `strm_path`，其次 `dest_path`（宿主事件在 `dest_path` 为空时可能已回填 `cloud_path`），最后回退 `cloud_path`
- 不新增通知、页面、Cron、KV；不读取或保存任何媒体服务器凭据

## 配置

配置字段与布局顺序与上游 1.3.3 `get_form()` 一致（VSwitch enabled → 多选 VSelect mediaservers → VTextField delay）：

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `enabled` | boolean | `false` | 启用插件（上游「启用插件」） |
| `mediaservers` | string[] | `[]` | 媒体服务器（多选，选项来自宿主媒体服清单；留空表示不刷新任何服务器） |
| `delay` | number | `0` | 延迟时间（秒，上游 placeholder `0`）；允许 0–86400 秒，非法值保存时拒绝 |

> 上游对 `delay` 未设置上限，也不做保存校验；本插件为避免超长定时器施加 86400 秒（1 天）安全上限。Init 遇到非法持久化值时回退默认配置（`enabled=false, delay=0, mediaservers=[]`）并记录 WARN。保存支持部分字段合并（未提交键保留当前内存值）。

## 宿主能力映射

| 上游行为 | Neo 实现 |
|---|---|
| `eventmanager.register(EventType.TransferComplete)` | manifest `events: [transfer.complete]` + `OnEvent`；校验 `success`（缺失时按成功兼容旧载荷）。宿主仅在成功整理路径发布 `transfer.complete`，故与上游不检查 success 无实质差异 |
| `MediaServerHelper().get_services(name_filters=self._mediaservers)` | 优先用 `ListMediaServers()`（只读本地 DB/内存客户端清单，无外网请求）获取名称/类型/启用态；所选服务器未被覆盖（如 Plex）或 UI 选项需要全类型清单时用 `ListAnnualMediaServers()` 按 Name 合并补充；`ListMediaServers` 运行时报错时改用 `ListAnnualMediaServers()`。按 `mediaservers` 名称精确过滤且要求 `Enabled=true` 与类型 Emby/Jellyfin/Plex；列表失败时优先沿用最近缓存，无缓存时跳过本批刷新并限频重试（不盲刷 `by_path`） |
| `self._emby.refresh_library_by_items(items)`、`self._plex.refresh_library_by_items(items)` | 对批内去重目标路径逐个 `RefreshMediaServer(server=<实例名>, mode=by_path, path=<目标路径>, media_type=<条目 media_type>)` |
| `self._jellyfin.refresh_root_library()`（每批一次） | `RefreshMediaServer(server=<实例名>, mode=library, library_id="")`（每批每服一次；宿主对空 `library_id` 调 `RefreshRoot`） |
| `debounce_delay` 滑动延迟防抖与 `_pending_items` 聚合 | 单个 `time.AfterFunc` 定时器 + `pendingItems` + 代际号 `debounceGen`；新事件顺延窗口并忽略旧代回调；`Stop` 异步提交剩余批次 |
| `mediaservers` 未配置或 `service_infos` 为空 | 跳过本次刷新并记录 WARN |
| 只读本地 `settings.MEDIASERVER` | 优先使用无外网请求的 `ListMediaServers()`；仅补充 Plex/UI 全类型清单或轻量清单失败时才调用 `ListAnnualMediaServers()`（其会为已启用 Emby/Jellyfin 请求 `/Users`、为 Plex 请求 `/accounts`）。插件对成功且含可刷新实例的枚举结果做 30s TTL 缓存，并发事件合并为一次枚举，单次枚举 10s 超时；失败/超时沿用旧缓存并在 10s 后重试，无旧缓存则限频返回错误并跳过本批刷新 |
| 无 `get_page()`、`get_api()`、Cron | 无 `sidebar_nav`、`action_routes`、`cron_jobs`；若关闭 `ui:esm` 授权则回退为宿主声明式表单（`DataAction=/config`） |

## 与上游的差异与限制

1. **刷新粒度与 #611 契约**：上游 Emby/Plex `refresh_library_by_items(items)` 内部按条目定位具体媒体库后做库级刷新；最新宿主（#611，PR #621 + `ec5c187`）的 `RefreshMediaServer` 已支持 `mode=library` 时非空 `library_id` 调 `RefreshLibrary`（单次转义校验，拒绝 `/\?#%`、`..`），空 `library_id` 调 `RefreshRoot`，且 `server` 失配会返回明确错误而非静默成功。上游 1.3.3 中 Emby/Plex 本来走 `by_path`、Jellyfin 走 `refresh_root_library()`（从不传非空 `library_id`），因此本插件保持 Emby/Plex `by_path`（批内按路径去重）与 Jellyfin `library` 空 `library_id` 根库刷新（每批每服一次）即可与上游一致，无需额外 `library_id` 补偿。
2. **事件载荷**：Neo `transfer.complete` 不包含上游 `mediainfo.category` 字段；桥接刷新不依赖 category，行为不受影响。
3. **异步延迟与预检查**：Neo 宿主事件投递单次超时 2s，因此 `delay > 0` 的防抖等待改为进程内异步定时器（滑动尾沿语义与上游一致，而非上游线程内 1s 粒度 sleep 轮询）；`delay = 0` 保持立即执行。`delay > 0` 时事件入队前会做选中服务器可用性预检查（复用缓存，无已连接选中服务器则直接丢弃），刷新前再次过滤。
4. **宿主内置刷新**：Neo 整理链路本身已会对入库路径调度媒体服局部刷新（带防抖）；本插件按上游行为会再次提交刷新请求，宿主防抖队列会合并重复路径，不会造成重复扫描。
5. **媒体服枚举开销与缓存**：轻量 `ListMediaServers` 只读本地配置与客户端清单；仅补充 Plex/UI 全类型清单或轻量清单运行时报错时才调用 `ListAnnualMediaServers`（会为已启用 Emby/Jellyfin 调 `/Users`、为 Plex 调 `/accounts`）。插件对成功且含可刷新实例的清单做 30s TTL 缓存、并发合并、单次 10s 超时；失败/超时沿用旧缓存并以 10s 间隔重试，无旧缓存时限频返回错误并跳过本批刷新。成功返回空清单（或无 Emby/Jellyfin/Plex）时不缓存，便于新启用实例下次事件立即生效。
6. **实例级选择替代类型级选择**：上游 1.3.3 已通过 `mediaservers` 支持实例级选择（替代旧版全局 `settings.MEDIASERVER` 类型开关），本插件已完整对齐。
7. **StrmOnly 实例无法过滤（v1.0.17 宿主能力缺口）**：在仍保留媒体服 `strm_only` 配置的宿主（v1.0.17 基线）上，`ListAnnualMediaServers` 返回全部已注册实例且概览不暴露 `strm_only`；插件按实例名显式刷新，因此会把 `strm_only` 实例也纳入刷新。宿主 `ScheduleRefresh` 在 `server` 为空时会跳过 `strm_only` 实例（整理链路自动刷新默认走该路径），但插件直连 `RefreshMediaServer` 桥时 `by_path` 会先解析出实例名再显式调度、`library` 模式也按实例名执行，不会触发该跳过逻辑。较新宿主已移除媒体服 `strm_only` 配置，该差异仅影响仍在使用该字段的宿主；若后续恢复该能力，可在概览/轻量清单中暴露后据此跳过。
8. **枚举失败不盲刷（已删除旧宿主回退）**：插件不再根据 `InitRequest.HostFeatures` 做 `stats.annual.v1`/`mediaserver.library_media.v1` 门控，也已删除 `serverListSupported`/`annualListDisabled` 和 `refreshSelectedByPathFallback`。枚举失败且无旧缓存时，只按 10s 退避窗口限频重试并跳过本批刷新（记 WARN），绝不因未知实例类型而把 Jellyfin 按 `by_path` 误刷或向未确认连接状态的服务器盲发刷新。
9. **缺少刷新路径时跳过**：若 `transfer.complete` 的 `strm_path`/`dest_path`/`cloud_path` 都为空，本插件记录 WARN 并跳过；上游会用缺失的 `target_path` 继续调用（Emby 可能抛错、Plex 会退化为全库刷新、Jellyfin 仍根库刷新）。宿主成功整理事件正常都会带路径，此差异仅在异常/旧载荷下出现。
10. 不访问任何站点、下载器或外网；无 API Token、Cookie、Passkey 存储。

## 权限与清单

- 权限：`config:read`、`config:write`、`mediaserver:read`、`mediaserver:write`、`ui:esm`
- 事件：`transfer.complete`
- 图标：`icon.png`（上游 `icons/refresh2.png`，GPL-3.0，作者 `jxxghp`）
- 资源：`max_memory_mb: 128`；`http_proxy.enabled: true`（仅用于 iframe 配置读写，`max_body_mb: 4`）
- UI：`mode: hybrid`、`iframe_entry: ui/index.html`、`mount_protocol: iframe`
- 无 `sidebar_nav`（上游无详情页）

## 构建与测试

```powershell
$root='C:\Users\华为\Documents\deepseek-harness\default-workspace'
$repo=Join-Path $root 'moviepilot-neo-go-plugins'
$go=Join-Path $root '.toolchain\go1.27.5\bin\go.exe'
$env:TMP=Join-Path $root '.t'; $env:TEMP=$env:TMP
$env:GOSUMDB='off'; $env:CGO_ENABLED='0'
$env:GOMODCACHE='C:\Users\华为\go\pkg\mod'; $env:GOCACHE=Join-Path $root '.t\gocache'
Push-Location (Join-Path $repo 'plugins\media-server-refresh')
& $go test -mod=mod -count=1 -timeout=300s -v ./...
& $go vet -mod=mod ./...
Pop-Location
```

本轮验证：顶层 30 个测试函数（含子用例共 46 项）PASS / 0 FAIL / 0 SKIP；`go vet`、`gofmt` 通过；`ui/index.html` 内联脚本通过 Node `node --check`。

Linux amd64 机构建：

```powershell
$env:GOOS='linux'; $env:GOARCH='amd64'
& $go build -mod=mod -trimpath -ldflags '-s -w' -o mediaserverrefresh .
```

## UI

`ui/index.html` 复刻上游 1.3.3 `get_form()` 布局：三行 `VRow` 依次为「启用插件」`VSwitch`、「媒体服务器」多选列表（数据来自 `GET /mediaservers`，保留已选但暂不在列表中的名称）与「延迟时间（秒）」`VTextField`（`placeholder: '0'`）；`UISchema` 同步声明 `enabled` / `mediaservers(multiselect)` / `delay`。仅在外层保留配置页「取消 / 保存」动作栏。采用宿主设计令牌适配明暗主题，实现 Bridge v2 nonce/MessagePort 与 v1 回退、`ready` 握手后立即上报高度，无外链资源、无 `confirm/alert`、无 `localStorage/sessionStorage`。
