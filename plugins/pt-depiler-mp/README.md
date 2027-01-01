# PT 站点保号状态（PTDepilerMp）

MoviePilot Neo binary 插件，版本 `1.0.6`。移植自 **zyt0339/MoviePilot-Plugins** 的 **PTDepilerMp**（`plugins.v2/ptdepilermp`，`plugin_version = "1.38.18"`，上游作者 `zyt0339`）：完全离线地读取宿主已保存的站点用户统计快照，用内置站点等级规则计算当前等级、保号等级与保号缺口。

- 上游来源：`zyt0339/MoviePilot-Plugins` main `e318e5b25dc32398458117d1a7ba657ee11e127c`，`plugins.v2/ptdepilermp`（`__init__.py` 1796 行、`rules.py` 533 行、`site_rules/*.json` 258 个）
- 最低宿主：Neo `1.0.19+`（需 `site.userdata.v1`、`site:read`、`site:userdata:read`、`ui.dashboard_widgets.v1` 用于仪表盘）
- 作者：`DONG-Web-G`
- 类型：Neo binary 插件（hybrid iframe 配置/数据页 + 自定义 iframe 仪表盘）
- 图标：沿用上游 `database.png`

### 1.0.6 手机端数据页紧凑自适配与宿主主题令牌增强

- **手机端数据页（≤768px）**：取消数据页锁定面板高度，改为上半紧凑汇总随页面自然纵向滚动、表格横向滑动；5 个指标卡紧凑排布（4 个状态筛选小卡 + 通栏保号率），筛选与排序区紧凑排列，表格各行正常展示并可整页下滑浏览，不再被压缩到只剩表头。桌面端保留内嵌仅滚动时显示的自定义滚动条。
- **高度上报**：手机端数据页上报真实内容高度（`dataView` 判断排除窄屏），桌面端仍精确上报 `--mp-panel-available-height`。
- **主题适配**：`hexToRgbTriplet` 扩展支持 `rgb()/rgba()`、逗号三元组以及 `color-mix()/oklch()`/命名色（隐藏探针解析为浏览器计算色值），宿主自定义强调色/背景色/文字色与动态浅深切换均能同步；仪表盘补充 `--v-theme-surface-variant`、`--v-theme-on-background` 映射。

### 1.0.5 数据页全屏铺满与内嵌自动隐藏滚动条

- **数据页布局改版**：数据页在宿主面板内铺满可用高度（`#app.is-data-view` 使用 `--mp-panel-available-height` 锁定高度并内部滚动）；左侧「筛选与排序」侧栏（筛选 chips + 排序按钮）固定，右侧「站点保号状态」卡片头部固定、表体（`.ptd-table-scroll`）内部滚动且隐藏原生滚动条。
- **右侧内嵌滚动条**：新增 `.ptd-scrollbar` 自定义细滚动条，仅滚动/拖拽时显示（`is-visible`），停止滚动 900ms 后淡出隐藏；支持拖拽 thumb、`ResizeObserver` 与窗口尺寸变化同步几何。
- **数据页结构**：头部标题/规则库徽章/状态徽章、5 个指标卡（全部站点/已保号/未保号/无法判断/保号率，前四个可点击筛选）、操作区（重新计算、打开未保号站点、打开所有站点）与排序/筛选摘要；表格 6 列（站点/状态/当前等级/保号等级/总结/数据时间），数据时间缺失时回退到全局计算时间。
- **后端 `/state` 增补 `pageRows`**：返回按当前筛选与排序后的行视图（与全量 `rows` 并存，不改变既有上游语义）；新增 `page_rows_test.go` 校验 `pageRows` 随筛选/排序变化。
- **Bridge 高度上报**：数据页上报 `--mp-panel-available-height` 精确可用高度（避免内容高度 +2 引起的外层轻微滚动），配置页仍按内容高度自适应。

### 1.0.4 第三轮终极联动审查更新（宿主 main c89204b）

- **配置保存与 Init 回写迁移宿主 CAS**：`hostAPI` 移除 `ConfigSave`，`saveConfig` 与 `Init` 的 `onlyonce=false` 回写改用 `saveConfigCAS`（`ConfigGetWithRevision` + `ConfigSaveIfMatch`，保留宿主落盘未知/扩展键、412 冲突重读合并重试 4 次、缺 revision 拒绝，绝不回退整表覆盖）。
- 新增 CAS 回归测试（冲突重试与未知键保留、Init 回写冲突重试、缺修订版本拒绝与冲突耗尽）；同步注释（与 `OnEvent` 消费 `site.userdata.refreshed` 互补）；复核站点用户数据桥、仪表盘、前端 Bridge v2 与上游逻辑。

## 功能

- **完全离线**：只读宿主 `ListSites()` 与 `ListSiteUserData()`（最新站点用户统计快照），不访问任何 PT 站点，不使用 SiteFetch/NetFetch、不读取或保存 Cookie/Passkey/UA/代理
- **规则引擎**：嵌入上游 258 个 `site_rules/*.json`（624,799 字节、2,457 个等级项；44 个失效站点、142 个含 `isKept`），并支持 `MP_PLUGIN_DATA_DIR/site_rules` 下的同名 JSON 覆盖；按站点名称忽略大小写精确匹配（上游语义）
- **保号评估**：复刻 `find_level`（名称/别名包含 → manager/vip 关键词 → NexusPHP 标准等级下标/≥9 普通等级映射）、按 `status=="met"` 的等级推断校正、`isKept` 阈值保号（当前 `id` ≥ 首个 `isKept` 的 `id`；VIP/管理组/黄星恒保号）、`evaluate_requirement`（注册时长区间、容量、分享率/范围、魔力、做种数/量、发布数、`alternative` OR、`hnrUnsatisfied` 反向条件等）与未知值三态；`seedingBonus` 按上游跳过
- **等价性细节**：`levelRequirementOverrides` 只影响判定（`evaluate_site` 内部 effective 规则）；保号等级、门槛文本、当前数据着色与总结仍按匹配到的**原始规则**展示（上游 `row["rule"]` 语义，`_retention_level`/`_level_panel`/`_dashboard_rule_detail` 均读原始规则）；容量/数值格式化与 V3 `format_compact_size`（Python `round` 银行家舍入、`1e+16`/负数分支）及 `f"{x:,.2f}"` 一致；字符串容量只按 `rules.py` 正则解析（不接受 `1e3`/`NaN`/千分位），`seedingTime`/`averageSeedingTime` 字符串只接受 ISO 周期
- **配置表单**（与上游 `get_form()` 一致）：立即重新计算一次（`onlyonce`）、保号数据重算周期（5 段 Cron，留空不建任务）、黄星/捐赠者特殊保号站点多选（选项来自宿主启用站点列表）+ 两条信息提示
- **数据页**（与上游 `get_page()` 一致）：8 列 1250px 网格——站点、状态、当前等级、保号等级、上传/下载/分享率、保号上传/下载/分享率、总结、数据时间；4 个状态筛选卡（全部/已保号/未保号/无法判断）、批量打开站点（沙箱无弹窗，降级为 URL 弹层/复制）、排序菜单（保号状态/入站时间/上传量/分享率）、行内展开完整等级规则与当前数据、陈旧/失败标记、站点链接降级
- **仪表盘组件**（`ui/dashboard.html`，与上游 `get_dashboard()` 一致）：4 个过滤卡 + 8 列表格 + 行内展开；整宽 1250px 内部滚动；站点链接保留 `target=_blank` 原意并在沙箱无 `allow-popups` 时降级为可复制 URL 弹层；宿主 `ui.dashboard_widget`（`mode: esm`、`iframe_entry: ui/dashboard.html`、`mount_protocol: iframe`）
- **运行语义**：插件无 `enabled` 开关，始终启用（上游 `get_state()` 恒 True）；`onlyonce` 立即重算并回写关闭（宿主补发 `config_convergence` 时不重复消费）；空 Cron 不注册动态任务；页面筛选/排序状态按上游写入插件数据（Neo 用 KV 并在 `/state` 读取后消费；仪表盘走 `/dashboard`，不消费页面状态，对应上游 `get_dashboard()` 不调用 `_current_page_filter/_current_page_sort`）；Init/刷新/页面/仪表盘读取时按最新快照重算；`/page_filter`/`/page_sort` 缺省/空参数按上游默认（`all`/`retention`），非法 status/sort 的失败与回退语义一致
- **权限与事件**：`config:read`、`config:write`、`kv:read`、`kv:write`、`site:read`、`site:userdata:read`、`ui:esm`；订阅 `site.userdata.refreshed`（复用 `site:userdata:read` 授权，`scope=all` 全站刷新汇总或 `scope=sites` 多站批量刷新汇总后离线重算缓存，`scope=site` 单站刷新不触发全量缓存重算）；无通知、无站点抓取权限

## 配置项

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `onlyonce` | boolean | `false` | 立即重新计算一次（上游「立即重新计算一次」） |
| `cron` | cron | `""` | 保号数据重算周期（5 段 Vixie Cron；留空不创建定时任务；非法表达式保存时拒绝） |
| `donor_sites` | string[] | `[]` | 黄星/捐赠者特殊保号站点（按站点名称，忽略大小写去重） |

> 上游没有 `enabled`/`dashboard_widget` 开关；本插件保持始终启用与仪表盘始终注册。
>
> 配置保存（`/config`）对 `cron` 做 5 段校验并拒绝非法表达式：宿主 `Init` 会拒绝非法 `cron_jobs` 并回滚配置，故在保存前拦截；上游 MoviePilot 会保存非法值，但 `_configure_calculation_jobs` 仅记 error、不建任务（Init 读到非法 cron 时本插件同样告警且不建任务，保持兼容）。

## 数据来源与字段映射

| 上游 | Neo | 说明 |
|---|---|---|
| `SiteOper().list_active()` | `ListSites()`（`site:read`） | 只保留启用站点（**包含公开站**）；`site_url` 优先用宿主脱敏 `URL`（含 http/https、端口、路径），老宿主缺失时回退 `https://<domain>` |
| `SiteOper().get_userdata_latest()` | `ListSiteUserData()`（`site:userdata:read`） | 宿主按 `site_id` 去重返回最新成功快照；关联优先 `site_id`，缺省再按站点名忽略大小写，并在同名/同 id 多行中按 `updated_day`/`updated_time` 取最新（对应上游按名称分组取最新） |
| `user_level`、`upload`、`download`、`ratio`、`bonus`、`seeding`、`leeching`、`seeding_size`、`join_at`、`updated_day`、`updated_time` | `SiteUserDataItem` 同名字段 | 协议字段齐全；但 NexusPHP HTML 解析当前不填 `join_at`/`seeding_size`（宿主 Issue #590），对应门槛显示「数据不足」 |
| `err_msg`/刷新失败 | `LastRefreshOK` / `LastErrorCode`（脱敏枚举） | 最近刷新失败立即判陈旧；「从未成功仅失败」的最小投影不填数值字段，避免把 Go 零值误判为已知门槛 |
| `SiteRefreshed` 事件 | `site.userdata.refreshed`（`scope=all`/`sites`） | 宿主每批全量/多站刷新仅发布一条脱敏汇总事件（白名单 key：`scope`/`site_id`/`site_ids`/`succeeded_count`/`failed_count`/`trigger`/`refreshed_at`）；收到后只读本地快照重算缓存，不访问站点 |

## 规则与覆盖范围

- 规则文件与上游 `zyt0339/MoviePilot-Plugins@e318e5b` **逐字节一致**（258 文件 SHA-256 全量比对；624,799 字节、2,457 个等级项、44 个失效站点、142 个含 `isKept`），已随二进制 `//go:embed`；运行时可读取 `MP_PLUGIN_DATA_DIR/site_rules/*.json` 覆盖同名规则（新增/修改无需重新打包）。
- 规则匹配严格按上游「站点名称忽略大小写精确匹配」，不做域名/站点 id/别名兜底。按 Neo 内置站点目录默认名称，258 条规则中约 **107 条可命中**（另 32 条只能按目录 id 对应，例如 `HDChina` ↔「瓷器」，默认不启用；119 条无法匹配，多为 Neo 目录未收录的海外站）。这是上游语义与 Neo 站点目录差异导致，不是规则丢失。
- 规则文件实际出现的 21 个条件字段与算法已覆盖（另有 `name`/`nameAka`/`groupType`/`isKept`/`privilege` 等元数据字段）；`privilege`、`alternative`、`hnrUnsatisfied`、`seedingTime`/`averageSeedingTime` 等不在等级门槛展示文本中（与上游一致）。

## 与上游的差异与限制

1. **NexusPHP 快照字段缺失**：旧版宿主 NexusPHP 路径 `join_at`/`seeding_size` 可能为空/0；本插件优先使用宿主 `SeedingSizeKnown`（明确已知 0 也可作为已知值）与 `JoinAt`，仍缺失时保持「数据不足/unknown」，绝不把未知值置零。
2. **刷新失败判定**：新宿主通过 `LastRefreshOK`/`LastErrorCode` 暴露脱敏失败状态，失败立即判陈旧（并用 `LastRefreshAt` 补充展示时间）；老宿主缺少该特性时回退为按 `updated_day` 超过 7 天或缺失判陈旧。
3. **刷新事件**：支持宿主时订阅 `site.userdata.refreshed`（需 `site:userdata:read` 授权，宿主 fail-closed 校验），`scope=all`（对应上游全站刷新）及多站批量汇总 `scope=sites` 后重算缓存；`scope=site` 单站刷新不触发全站缓存重算（对应上游 `site_id != "*"` 口径），但读取页面/仪表盘时仍会按最新快照重算。
4. **站点 URL**：优先使用宿主脱敏 `site.URL`（剥离 userinfo/query/fragment 的 http/https 地址），缺失时回退 `https://<domain>`；批量打开在社区沙箱中降级为 URL 弹层/复制。
5. **站点名称规则匹配**：仅按上游名称匹配；如站点在 Neo 中改名，需要重命名站点或等待规则/directory 对应（未引入偏离上游的自动别名表）。
6. **仪表盘容器适配**：Neo 无 V3 仪表盘父 DOM 访问；`ui/dashboard.html` 通过 Bridge 主题 token 与自身尺寸适配（模拟上游 420–760px 高度钳制、内部滚动），不读取父页面样式。
7. **无通知/无外部 API**：与上游一致（上游只提供 `page_filter`/`page_sort` 两个内部 API）。manifest 仅声明只读刷新事件 `site.userdata.refreshed`，不声明 `action_routes` 或静态 `cron_jobs`（定时任务经 Init 动态 `CronJobs` 注册，宿主触发 `/_internal/cron/<jobID>` 进入 `OnCron`）。Neo 额外提供 iframe/宿主桥接内部动作 `/state`（页面取数并消费筛选/排序）、`/dashboard`（仪表盘取数，不消费页面状态）、`/config`（配置页读写）、`/refresh`（立即重算）、`/ping`（健康检查）与重算动作 `/ptdepiler_recalc`，均由插件 Bridge/宿主调用。
8. **配置保存的 Cron 校验**：保存时拒绝非法 5 段表达式（见上）；Init 读入外部配置的非法 cron 时仅告警、不建任务（与上游 `_configure_calculation_jobs` 一致）。
9. **沙箱内站点链接**：数据页与仪表盘都保留上游 `target=_blank` 原意；社区 iframe 无 `allow-popups` 时，数据页与仪表盘均降级为可复制的 URL 弹层（上游可直接新开窗口）。
10. **时区来源**：注册周数、7 天陈旧判定与 `generatedAt` 使用插件进程本地时区；宿主未向插件暴露 `settings.TZ`（上游 `__init__.py:344,482-488` 与 cron 调度使用 `settings.TZ`）。宿主系统时区与 MoviePilot 时区配置一致时无差异；若需严格对齐，需要宿主在 Init/能力桥暴露时区。

## UI

- `ui/index.html`：Neo 单 iframe 容器内的「数据 / 配置」双页签（默认数据页，参照 `hdhaven-signin`；上游为详情弹窗 + 配置弹窗）：
  - 数据页：摘要卡行（全部/已保号/未保号/无法判断 + 批量打开 iframe + 排序卡）、8 列 1250px 网格表格、状态 chip 展开完整等级规则与当前数据；空筛选显示「当前筛选没有站点」；
  - 配置页：VSwitch、VCronField、VSelect（多选 chips）、两条 VAlert 与取消/保存动作栏；字段顺序、文案与上游 `get_form()` 一致。
- `ui/dashboard.html`：4 个过滤卡 + 8 列表格 + 行内展开；站点链接保留 `target=_blank` 并在沙箱内降级为 URL 弹层；由 `ui.dashboard_widget` 以沙箱 iframe 挂载。
- 使用内联 MDI 图标（check/circle/chevron/close/save 等）；无外链、无 `confirm/alert`、无 `localStorage/sessionStorage`、不访问父 DOM；Bridge v2 nonce/MessagePort + v1 回退，ready 前不上报高度。

## 构建与测试

```powershell
$root='C:\Users\华为\Documents\deepseek-harness\default-workspace'
$repo=Join-Path $root 'moviepilot-neo-go-plugins'
$go=Join-Path $root '.toolchain\go1.27.5\bin\go.exe'
$env:TMP=Join-Path $root '.t'; $env:TEMP=$env:TMP
$env:GOSUMDB='off'; $env:CGO_ENABLED='0'
$env:GOMODCACHE='C:\Users\华为\go\pkg\mod'; $env:GOCACHE=Join-Path $root '.t\gocache'
Push-Location (Join-Path $repo 'plugins\pt-depiler-mp')
& $go test -mod=mod -count=1 -timeout=300s -v ./...
& $go vet -mod=mod ./...
Pop-Location
```

本轮验证（第二轮查漏后）：顶层 44 个测试函数（44 项）PASS / 0 FAIL / 0 SKIP；`go vet`、`gofmt` 通过；`ui/index.html`、`ui/dashboard.html` 内联脚本与运行时生成的批量打开 `srcdoc` 脚本均通过 Node `node --check`。测试覆盖规则加载/匹配/等级与保号/overrides/评估器、配置与 donor_sites、数据装配与筛选/排序、onlyonce/动态 Cron、动作/代理、manifest 同步、UI 静态契约与 Bridge ready；第二轮新增 `parity_test.go`（15 项）：容量/数值 Python 银行家舍入与边界、字符串容量/时长解析、Python falsy 语义、`levelRequirementOverrides` 展示/判定与 `join_at` 时区对齐、快照按天取最新、`gapText` 其它条件顺序、retained+stale 统计重叠、`/page_filter`/`/page_sort` 缺省参数（action+proxy）、`/dashboard` 不消费页面状态、UISchema 文案、规则语料规模与文件名大小写。

差分核对：用临时脚本（已删除）对 258 条规则（`1demo` 模板除外）与上游 `rules.py` 逐函数比对 8,998 个 `find_level`、17,996 个 `evaluate_site`、4,912 个 `evaluate_requirement`、2,456 条等级门槛展示文本，差异 0；并全量比对 258 个规则文件 SHA-256（0 差异）。

Linux amd64 机构建（打包须包含 `ui/dashboard.html`）：

```powershell
$env:GOOS='linux'; $env:GOARCH='amd64'
& $go build -mod=mod -trimpath -ldflags '-s -w' -o ptdepilermp .
# 安装包：用 _port-upstream/tools/package_plugin.py --plugin-dir <dir> --all-ui-assets
```

## 宿主能力缺口（已提交 Issue）

- [#590](https://github.com/4Nest/moviepilot-neo-go/issues/590)：NexusPHP 用户统计补齐 `join_at`/`seeding_size`、暴露刷新失败状态/最后尝试时间、新增 `site.userdata.refreshed` 事件、插件触发刷新。
- 相关设计证据与测试计划见 `_port-upstream/research-ptdepiler.md`。
