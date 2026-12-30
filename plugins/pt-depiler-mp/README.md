# PT 站点保号状态（PTDepilerMp）

MoviePilot Neo binary 插件，版本 `1.0.0`。移植自 **zyt0339/MoviePilot-Plugins** 的 **PTDepilerMp**（`plugins.v2/ptdepilermp`，`plugin_version = "1.38.18"`，上游作者 `zyt0339`）：完全离线地读取宿主已保存的站点用户统计快照，用内置站点等级规则计算当前等级、保号等级与保号缺口。

- 上游来源：`zyt0339/MoviePilot-Plugins` main `e318e5b25dc32398458117d1a7ba657ee11e127c`，`plugins.v2/ptdepilermp`（`__init__.py` 1796 行、`rules.py` 533 行、`site_rules/*.json` 258 个）
- 最低宿主：Neo `1.0.17+`（需 `site.userdata.v1`、`site:read`、`site:userdata:read`、`ui.dashboard_widgets.v1` 用于仪表盘）
- 作者：`DONG-Web-G`
- 类型：Neo binary 插件（hybrid iframe 配置/数据页 + 自定义 iframe 仪表盘）
- 图标：沿用上游 `database.png`

## 功能

- **完全离线**：只读宿主 `ListSites()` 与 `ListSiteUserData()`（最新站点用户统计快照），不访问任何 PT 站点，不使用 SiteFetch/NetFetch、不读取或保存 Cookie/Passkey/UA/代理
- **规则引擎**：嵌入上游 258 个 `site_rules/*.json`（602,429 字节、2,457 个等级项；44 个失效站点、142 个含 `isKept`），并支持 `MP_PLUGIN_DATA_DIR/site_rules` 下的同名 JSON 覆盖；按站点名称忽略大小写精确匹配（上游语义）
- **保号评估**：复刻 `find_level`（名称/别名包含 → manager/vip 关键词 → NexusPHP 标准等级下标/≥9 普通等级映射）、按 `status=="met"` 的等级推断校正、`isKept` 阈值保号（当前 `id` ≥ 首个 `isKept` 的 `id`；VIP/管理组/黄星恒保号）、`evaluate_requirement`（注册时长区间、容量、分享率/范围、魔力、做种数/量、发布数、`alternative` OR、`hnrUnsatisfied` 反向条件等）与未知值三态；`seedingBonus` 按上游跳过
- **配置表单**（与上游 `get_form()` 一致）：立即重新计算一次（`onlyonce`）、保号数据重算周期（5 段 Cron，留空不建任务）、黄星/捐赠者特殊保号站点多选（选项来自宿主启用站点列表）+ 两条信息提示
- **数据页**（与上游 `get_page()` 一致）：8 列 1250px 网格——站点、状态、当前等级、保号等级、上传/下载/分享率、保号上传/下载/分享率、总结、数据时间；4 个状态筛选卡（全部/已保号/未保号/无法判断）、批量打开站点（沙箱无弹窗，降级为 URL 弹层/复制）、排序菜单（保号状态/入站时间/上传量/分享率）、行内展开完整等级规则与当前数据、陈旧/失败标记、站点链接降级
- **仪表盘组件**（`ui/dashboard.html`，与上游 `get_dashboard()` 一致）：4 个 CSS 过滤卡 + 8 列表格 + 行内展开；整宽 1250px 内部滚动；宿主 `ui.dashboard_widget`（`mode: esm`、`iframe_entry: ui/dashboard.html`、`mount_protocol: iframe`）
- **运行语义**：插件无 `enabled` 开关，始终启用（上游 `get_state()` 恒 True）；`onlyonce` 立即重算并回写关闭（宿主补发 `config_convergence` 时不重复消费）；空 Cron 不注册动态任务；页面筛选/排序状态按上游写入插件数据（Neo 用 KV 并在读取后消费）；Init/刷新/页面/仪表盘读取时按最新快照重算
- **权限**：`config:read`、`config:write`、`kv:read`、`kv:write`、`site:read`、`site:userdata:read`、`ui:esm`；无通知、无事件订阅、无站点抓取权限

## 配置项

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `onlyonce` | boolean | `false` | 立即重新计算一次（上游「立即重新计算一次」） |
| `cron` | cron | `""` | 保号数据重算周期（5 段 Vixie Cron；留空不创建定时任务） |
| `donor_sites` | string[] | `[]` | 黄星/捐赠者特殊保号站点（按站点名称，忽略大小写去重） |

> 上游没有 `enabled`/`dashboard_widget` 开关；本插件保持始终启用与仪表盘始终注册。

## 数据来源与字段映射

| 上游 | Neo | 说明 |
|---|---|---|
| `SiteOper().list_active()` | `ListSites()`（`site:read`） | 过滤 `Public` 站点；保留启用站点；`site_url` 用 `https://<domain>` 生成（宿主无完整 URL） |
| `SiteOper().get_userdata_latest()` | `ListSiteUserData()`（`site:userdata:read`） | 宿主按 `site_id` 去重返回最新成功快照；按站点名称忽略大小写选取最新日期 |
| `user_level`、`upload`、`download`、`ratio`、`bonus`、`seeding`、`leeching`、`seeding_size`、`join_at`、`updated_day`、`updated_time` | `SiteUserDataItem` 同名字段 | 协议字段齐全；但 NexusPHP HTML 解析当前不填 `join_at`/`seeding_size`（宿主 Issue #590），对应门槛显示「数据不足」 |
| `err_msg`/刷新失败 | 不可得 | 宿主只返回最新成功行；`stale` 按 `updated_day` 超过 7 天或缺失判断（Issue #590） |
| `SiteRefreshed` 事件 | 不可用 | 宿主无该插件事件；改为 Init/刷新/读取页面与仪表盘时重算 |

## 规则与覆盖范围

- 规则文件与上游 `zyt0339/MoviePilot-Plugins@e318e5b` 一致：**258 个 JSON**（约 588 KiB），已随二进制 `//go:embed`；运行时可读取 `MP_PLUGIN_DATA_DIR/site_rules/*.json` 覆盖同名规则（新增/修改无需重新打包）。
- 规则匹配严格按上游「站点名称忽略大小写精确匹配」，不做域名/站点 id/别名兜底。按 Neo 内置站点目录默认名称，258 条规则中约 **107 条可命中**（另 32 条只能按目录 id 对应，例如 `HDChina` ↔「瓷器」，默认不启用；119 条无法匹配，多为 Neo 目录未收录的海外站）。这是上游语义与 Neo 站点目录差异导致，不是规则丢失。
- 25 个规则条件字段与算法已覆盖；`privilege`、`alternative` 等仅用于评估、不在等级门槛展示文本中（与上游一致）。

## 与上游的差异与限制

1. **NexusPHP 快照字段缺失**：宿主 `join_at`/`seeding_size` 在 NexusPHP 路径为空/0，导致「注册时长」「做种量」门槛大量显示数据不足；对应宿主 Issue #590（已提交）。
2. **无法读取刷新失败状态**：宿主过滤失败行、不暴露 `err_msg`/最后尝试时间；只能按超过 7 天判陈旧，无法「刷新失败立即陈旧」。
3. **无 `SiteRefreshed` 事件**：插件在 Init、刷新、读取页面/仪表盘时重算；cron 为空时，宿主 6 小时站点刷新完成不会自动触发重算（读取时即可看到最新）。
4. **无完整站点 URL**：宿主 `SiteSummary` 只有 `domain`；站点链接统一 `https://<domain>`（http/非 443/子路径站点可能不精确），批量打开在社区沙箱中降级为 URL 弹层/复制（无 `allow-popups`）。
5. **站点名称规则匹配**：仅按上游名称匹配；如站点在 Neo 中改名，需要重命名站点或等待规则/directory 对应（未引入偏离上游的自动别名表）。
6. **仪表盘容器适配**：Neo 无 V3 仪表盘父 DOM 访问；`ui/dashboard.html` 通过 Bridge 主题 token 与自身尺寸适配（模拟上游 420–760px 高度钳制、内部滚动），不读取父页面样式。
7. **无通知/无事件/无外部 API**：与上游一致（上游只提供 `page_filter`/`page_sort` 两个内部 API，已由 iframe 动作实现）。

## UI

- `ui/index.html`：Neo 单 iframe 容器内的「数据 / 配置」双页签（默认数据页，参照 `hdhaven-signin`；上游为详情弹窗 + 配置弹窗）：
  - 数据页：摘要卡行（全部/已保号/未保号/无法判断 + 批量打开 iframe + 排序卡）、8 列 1250px 网格表格、状态 chip 展开完整等级规则与当前数据；空筛选显示「当前筛选没有站点」；
  - 配置页：VSwitch、VCronField、VSelect（多选 chips）、两条 VAlert 与取消/保存动作栏；字段顺序、文案与上游 `get_form()` 一致。
- `ui/dashboard.html`：4 个 CSS 过滤卡 + 8 列表格 + 行内展开；由 `ui.dashboard_widget` 以沙箱 iframe 挂载。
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

本轮验证：顶层 29 个测试函数（29 项）PASS / 0 FAIL / 0 SKIP；`go vet`、`gofmt` 通过；`ui/index.html` 与 `ui/dashboard.html` 内联脚本通过 Node `node --check`。测试覆盖规则加载/匹配/等级与保号/overrides/评估器、配置与 donor_sites、数据装配与筛选/排序、onlyonce/动态 Cron、动作/代理、manifest 同步、UI 静态契约与 Bridge ready。

Linux amd64 机构建（打包须包含 `ui/dashboard.html`）：

```powershell
$env:GOOS='linux'; $env:GOARCH='amd64'
& $go build -mod=mod -trimpath -ldflags '-s -w' -o ptdepilermp .
# 安装包：用 _port-upstream/tools/package_plugin.py --plugin-dir <dir> --all-ui-assets
```

## 宿主能力缺口（已提交 Issue）

- [#590](https://github.com/4Nest/moviepilot-neo-go/issues/590)：NexusPHP 用户统计补齐 `join_at`/`seeding_size`、暴露刷新失败状态/最后尝试时间、新增 `site.userdata.refreshed` 事件、插件触发刷新。
- 相关设计证据与测试计划见 `_port-upstream/research-ptdepiler.md`。
