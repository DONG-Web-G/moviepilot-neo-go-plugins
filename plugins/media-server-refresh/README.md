# 媒体库服务器刷新（MediaServerRefresh）

MoviePilot Neo binary 插件，版本 `1.0.0`。移植自 **jxxghp/MoviePilot-Plugins** 的 **MediaServerRefresh v1.2**（上游作者 `jxxghp`），在 Neo 上保留上游的事件触发、延迟刷新与 Emby/Jellyfin/Plex 刷新语义，刷新动作改由宿主媒体服务器网关执行，API Key 等凭据始终留在宿主。

- 上游来源：`jxxghp/MoviePilot-Plugins` main `3c66fdf28df4084cf41bc434884d81d35f5ce880`，`plugins/mediaserverrefresh/__init__.py`（`plugin_version = "1.2"`）
- 最低宿主：Neo `1.0.17+`（需要 `mediaserver.refresh.v1`、`mediaserver:read`/`mediaserver:write` 与 `transfer.complete` 事件上下文）
- 作者：`DONG-Web-G`
- 类型：Neo binary 插件（hybrid iframe 配置页）

## 功能

- 监听宿主 `transfer.complete` 事件；仅在插件已启用且事件成功时刷新媒体库
- 复刻上游 Emby / Jellyfin / Plex 三类处理：
  - **Emby / Plex**：按入库目标路径提交局部刷新（`mode=by_path`，`server` 为对应媒体服实例名）
  - **Jellyfin**：触发根库刷新（`mode=library`；上游同样因“找不到单条刷新 API”而调用 `refresh_root_library()`）
- 支持上游「延迟时间（秒）」：`delay > 0` 时异步延时触发，不阻塞宿主事件投递；`delay = 0` 时在事件回调内立即提交
- 刷新目标路径与宿主自身整理链路保持一致：优先 `strm_path`，其次 `dest_path`，最后回退 `cloud_path`
- 不新增通知、页面、Cron、KV；不读取或保存任何媒体服务器凭据

## 配置

配置表单与上游 `get_form()` 完全一致（VForm → VRow/VCol → VSwitch，再一行 VCol → VTextField）：

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `enabled` | boolean | `false` | 启用插件（上游「启用插件」） |
| `delay` | number | `0` | 延迟时间（秒，上游 placeholder `0`）；允许 0–86400 秒，非法值保存时拒绝 |

> 上游对 `delay` 未设置上限；本插件为避免超长定时器施加 86400 秒（1 天）安全上限，超出时保存返回校验错误。

## 宿主能力映射

| 上游行为 | Neo 实现 |
|---|---|
| `eventmanager.register(EventType.TransferComplete)` | manifest `events: [transfer.complete]` + `OnEvent`；校验 `success`（缺失时按成功兼容旧载荷） |
| `settings.MEDIASERVER` 判断 Emby/Jellyfin/Plex | `ListAnnualMediaServers()` 获取已启用媒体服务器（`mediaserver:read`）并逐类型分流；列表读取失败时回退为一次全服务器 `by_path` 刷新 |
| `self._emby.refresh_library_by_items(items)`、`self._plex.refresh_library_by_items(items)` | `RefreshMediaServer(server=<实例名>, mode=by_path, path=<目标路径>, media_type=<事件 media_type>)` |
| `self._jellyfin.refresh_root_library()` | `RefreshMediaServer(server=<实例名>, mode=library)` |
| `time.sleep(delay)` 延迟 | `delay > 0` 使用 `time.AfterFunc` 异步定时；`Stop` 时取消未触发的定时器 |
| `settings.MEDIASERVER` 为空直接返回 | 无已启用的 Emby/Jellyfin/Plex 时跳过并记录 WARN |
| 无 `get_page()`、`get_api()`、Cron | 无 `sidebar_nav`、`action_routes`、`cron_jobs`；若关闭 `ui:esm` 授权则回退为宿主声明式表单（`DataAction=/config`） |

## 与上游的差异与限制

1. **刷新粒度**：上游 Emby/Plex 通过“条目标题/年份/类型/分类 + 目标路径”调用媒体服条目级刷新；Neo 宿主网关当前只暴露 `by_path` / `item` / `library` / `scheduled_task` 四种模式，本插件使用 `by_path`（与宿主自身整理链路一致）。Jellyfin 仍保持根库刷新语义。
2. **事件载荷**：Neo `transfer.complete` 不包含上游 `mediainfo.category` 等字段；`by_path`/`library` 模式不需要这些字段，行为不受影响。
3. **异步延迟**：Neo 宿主事件投递单次超时 2s，因此 `delay > 0` 的等待改为异步定时器；上游是在事件监听线程内阻塞 `sleep`。`delay = 0` 保持立即执行。
4. **宿主内置刷新**：Neo 整理链路本身已会对入库路径调度媒体服局部刷新（带防抖）；本插件按上游行为会再次提交刷新请求，宿主防抖队列会合并重复路径，不会造成重复扫描。
5. 不访问任何站点、下载器或外网；无 API Token、Cookie、Passkey 存储。

## 权限与清单

- 权限：`config:read`、`config:write`、`mediaserver:read`、`mediaserver:write`、`ui:esm`
- 事件：`transfer.complete`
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

本轮验证：顶层 21 个测试函数（含子用例共 33 项）PASS / 0 FAIL / 0 SKIP；`go vet`、`gofmt` 通过；`ui/index.html` 内联脚本通过 Node `node --check`。

Linux amd64 机构建：

```powershell
$env:GOOS='linux'; $env:GOARCH='amd64'
& $go build -mod=mod -trimpath -ldflags '-s -w' -o mediaserverrefresh .
```

## UI

`ui/index.html` 复刻上游 `get_form()` 布局：`VForm` 内两行 `VRow`，第一行 `VCol(cols=12, md=6)` 放置「启用插件」`VSwitch`，第二行 `VCol(cols=12)` 放置「延迟时间（秒）」`VTextField`（`placeholder: '0'`）；仅在外层保留配置页「取消 / 保存」动作栏。采用宿主设计令牌适配明暗主题，实现 Bridge v2 nonce/MessagePort 与 v1 回退、`ready` 握手后立即上报高度，无外链资源、无 `confirm/alert`、无 `localStorage/sessionStorage`。
