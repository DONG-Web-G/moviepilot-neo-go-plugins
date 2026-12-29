# 蜂巢论坛签到（FengchaoSignin）

MoviePilot Neo binary 插件，版本 `1.0.0`。最低宿主：Neo `1.0.16+`（`net:fetch` 权限自 v1.0.16 起可用）。

蜂巢论坛（<https://fengchao.chat>）每日签到插件：使用论坛「MP 专用 API Key」鉴权，支持定时签到、PT 人生快照同步、结果通知、论坛站外通知回连，以及身份卡、六维能力画像、勋章、签到日历与签到历史展示。

> **宿主能力缺口（当前版本已如实降级）**
> - PT 人生快照同步需要宿主提供站点用户统计，见宿主 Issue [#531](https://github.com/4Nest/moviepilot-neo-go/issues/531)；当前宿主 main 未提供该能力，同步会失败并明确提示，不会伪造数据。
> - 论坛站外通知回连需要社区插件公开 Webhook 回调路由，见宿主 Issue [#532](https://github.com/4Nest/moviepilot-neo-go/issues/532)；当前宿主 main 未提供，插件不会向论坛注册不可回连的地址。
>
> 两项上游功能的配置项、业务代码、重试/通知路径与测试均完整保留，宿主补齐能力后即可启用；详见「宿主能力缺口与降级」。

## 上游来源与版本对应

- 上游仓库：`madrays/MoviePilot-Plugins`，`main` 提交 `5e3f834437eb062658861216ad4c34d140a4c05a`
- 上游文件：`plugins.v3/fengchaosignin/__init__.py`（本工作区对照文件 `_port-upstream/fengchaosignin.py`，2541 行）
- 上游插件版本：`plugin_version = "3.1.10"`（`FengchaoSignin`，作者 `madrays`）
- 上游元数据：`plugin_name = "蜂巢论坛签到"`、`plugin_order = 24`、`auth_level = 2`、`plugin_config_prefix = "fengchaosignin_"`
- 本插件：ID `FengchaoSignin`、storage namespace `FengchaoSignin`、binary `fengchaosignin`、版本 `1.0.0`、`min_core_version: 1.0.16`、`author: DONG-Web-G`
- 图标：上游 `icons/fengchao.png` 已下载为 `icon.png`；配置页顶部论坛横版 Logo 已本地化为 `ui/logo.png`（不依赖外链图片）
- 移植原则：配置项、默认值、流程顺序、接口与请求头、幂等键、错误分类、通知标题/正文、历史合并与清理规则、UI 组件树均与上游保持一致；仅对宿主无法等价提供的两项能力做诚实降级，并在 UI 层用页签承载 V3 的两个弹窗。

### 版本号与请求头说明

上游把 `plugin_version`（3.1.10）写入请求头与快照。本插件按移植要求将插件自身版本定为 `1.0.0`，因此：

| 字段 | 上游 3.1.10 | 本插件 1.0.0 |
| --- | --- | --- |
| `User-Agent` | `MoviePilot-FengchaoSignin/3.1.10` | `MoviePilot-FengchaoSignin/1.0.0` |
| `X-MoviePilot-Plugin-Version` | `3.1.10` | `1.0.0` |
| 快照 `pluginVersion` | `3.1.10` | `1.0.0` |
| `X-MoviePilot-Version` | `settings.VERSION_FLAG` | 宿主 `CoreVersion`（来自 InitRequest / HostCapabilities，当前为 `1.0.16`） |
| 快照 `moviePilotVersion` | `settings.VERSION_FLAG` | 宿主 `CoreVersion` |
| `X-MoviePilot-Instance-Id` / 快照 `instanceId` | 实例 UUID | 实例 UUID（持久化于 KV） |
| `X-MoviePilot-Request-Id` | `<instance>-<uuid4hex>` | `<instance>-<32 位随机 hex>` |

目前没有证据表明论坛对 `User-Agent` / 插件版本设置有最低版本门槛；如有，可调整 `plugin.go` 的 `pluginVersion`（并保持 `manifest.yaml` 版本一致）后重新构建。`instance_id` 与 `X-MoviePilot-Instance-Id` 语义不变。

## 功能

- **每日定时签到**：5 段 Cron（默认 `30 8 * * *`，每天 08:30），触发后再按上游语义随机错峰 0–30 分钟
- **签到流程**：按缓存时效决定是否先 `GET /me` 刷新身份卡与圈子状态 → `POST /check-in` → 按需上传 PT 人生快照 → 按需刷新资格状态 → 发送结果通知 → 写入历史
- **已签到识别**：接口返回 `alreadyCheckedIn` 时按「已签到」记录并通知；签到接口对同一用户/日期幂等
- **失败重试**：签到失败按 `retry_count` / `retry_interval`（小时）安排延迟重试；每次失败写入历史并累加 `failure_count`，成功记录覆盖同日失败记录；重试耗尽后停止并保留失败通知
- **PT 人生同步**：独立定时任务（默认 `0 3 * * *`，随机错峰 0–2 小时）+ 签到按需触发 + 保存配置时「立即同步一次」；上传幂等快照（`schemaVersion: 2`），复用 `clientBatchId`；定时同步失败按 `timed_update_retry_count` / `timed_update_retry_interval` 重试
- **本地站点统计未就绪重试**：当宿主具备统计能力但数据尚未加载（空统计/读取失败）时，按上游 30/90/180 秒本地重试，不发送失败通知；本地重试耗尽后才计入同步重试并通知
- **资格变化通知**：PT 圈子认证通过/暂停、规则进入宽限期/暂停时，按上游标题与文案通知
- **强制刷新信息**：保存配置时一次性重新拉取身份卡、签到摘要与圈子状态，并通知刷新成功/失败
- **结果通知**：通过宿主 `notify:send` 发送签到成功/已签到/失败、PT 人生同步成功/失败、资格变化、信息刷新、论坛通知连接失败等通知；标题与正文按上游文案复刻
- **论坛站外通知（Webhook）**：配置 `webhook_public_url` 与 `webhook_mp_api_key` 后，先做候选地址端到端测试，再原子启用/关闭论坛通知；支持系统通知、回复、私信三类事件；接收端实现 60 秒 120 次限流、7 天事件 ID 幂等、账号绑定校验、事件渲染与通知投递（当前受 #532 限制，见下）
- **账号隔离**：实例 UUID 持久化；更换 API Key 会轮换实例 UUID 并清空旧账号缓存（`last_status`、`last_push_*`、`last_sync_request`）；旧 Key 只保存指纹，不保存明文前缀
- **配置自愈**：非法 Cron 回退默认并告警；数值项按上游范围截断；`enabled` 关闭时清空动态 Cron；一次性开关执行/保存后自动复位并回写配置
- **hybrid UI**：配置页与数据页复刻上游 `get_form()` / `get_page()` 的 Vuetify 组件树；无外链脚本/字体/样式
- **代理开关**：`use_proxy` 通过宿主 NetFetch 的 `use_proxy` 传递（上游「使用系统代理」语义）

## 配置项

以下 25 项与上游 `get_form()` / `init_plugin()` 的配置模型一致；未列出的旧键解析时忽略。

| 键 | 类型/范围 | 默认 | 说明 |
| --- | --- | --- | --- |
| `enabled` | boolean | `true` | 启用蜂巢（总开关；关闭后不注册/清空 Cron 并跳过定时触发；一次性开关与手动动作仍按保存/动作语义执行，与上游一致） |
| `notify` | boolean | `true` | 发送结果通知 |
| `cron` | text | `30 8 * * *` | 签到时间（5 段 Cron；非法值回退默认并告警；空值不注册签到定时任务） |
| `onlyonce` | boolean | `false` | 立即签到一次（保存后约 3 秒执行，自动复位） |
| `update_info_now` | boolean | `false` | 立即同步一次（保存后约 3 秒执行，自动复位） |
| `force_refresh` | boolean | `false` | 强制刷新论坛信息（一次性，保存后约 3 秒执行并复位） |
| `api_key` | password | 空 | MP 专用 API Key（论坛「隐秘的角落」生成）；保存时修剪首尾空白；更换后轮换实例并清理旧账号缓存 |
| `instance_id` | hidden UUID | 自动生成 | 上游高级配置中的实例标识，UI 不展示；优先使用 KV 持久化副本，其次使用配置中的合法 UUID，均缺失时生成 v4 UUID 并回写配置 |
| `history_days` | number 1–3650 | `30` | 签到记录保留天数，超期自动清理 |
| `retry_count` | number 0–10 | `1` | 签到失败重试次数 |
| `retry_interval` | number 1–24 | `2` | 签到重试间隔（小时） |
| `mp_push_enabled` | boolean | `true` | 同步 PT 人生（当前宿主缺少 `site.userdata`，见 #531） |
| `mp_push_interval` | number 1–7 | `1` | PT 人生推送间隔（天）；保留上游字段与校验（上游当前主链路仅按 `timed_update_cron` 触发，该值未参与实际调度） |
| `use_proxy` | boolean | `false` | 使用系统代理（经宿主 NetFetch；PUT 直连回退无法应用系统代理，见下） |
| `timed_update_enabled` | boolean | `true` | 独立同步任务 |
| `timed_update_cron` | text | `0 3 * * *` | PT 人生同步时间（5 段 Cron） |
| `timed_update_retry_count` | number 0–10 | `1` | 同步失败重试次数 |
| `timed_update_retry_interval` | number 1–24 | `2` | 同步重试间隔（小时） |
| `webhook_enabled` | boolean | `false` | 接收论坛通知（当前宿主受 #532 限制，启用会诚实失败并提示） |
| `webhook_system_notification` | boolean | `true` | 系统通知 |
| `webhook_reply_notification` | boolean | `true` | 帖子与评论回复（含私密回复，不含私信） |
| `webhook_private_message` | boolean | `true` | 私信 |
| `webhook_public_url` | url | 空 | MoviePilot 公网地址（必须 HTTPS，允许显式端口与固定路径前缀；禁止账号、查询参数与片段；论坛侧要求可解析到 IPv4） |
| `webhook_mp_api_key` | password | 空 | MoviePilot APIKEY（16–512 字符），仅保存在本机并用于派生当前实例的 Webhook 密钥，不发送给论坛 |
| `webhook_test_now` | boolean | `false` | 保存后测试一次并自动复位 |

配置解析规则与上游一致：

- 布尔值支持 `true/false`、`1/0`、`yes/no`、`on/off`（忽略大小写与首尾空白），其余回退默认值。
- 整数值按 Python `int()` 语义解析后截断到上游范围。
- 非法 Cron 回退默认并写告警日志；英文月/周缩写会在交给宿主调度器前规范化为数字 5 段。
- `webhook_public_url` 与 `webhook_mp_api_key` 的格式在启用论坛通知并执行配置同步时校验；失败原因写入 `webhook_status.error` 并触发节流失败通知。

## 动作接口与路由

上游 `get_api()` 的端点以插件动作（`/api/v1/plugin/FengchaoSignin/action/*`）和 `http_proxy` 命名空间（`/api/v1/plugin/proxy/FengchaoSignin/*`）同时提供；两者调用同一实现。

| 路径（action / proxy） | 方法 | 说明 |
| --- | --- | --- |
| `/state` | GET | 面板状态：当前配置、`get_form()` 组件树、`get_page()` 组件树、版本与生成时间 |
| `/config` | GET / POST / PUT | 读取 / 保存配置（POST/PUT 合并提交字段并重新执行与 V3 `init_plugin` 等价的生效逻辑） |
| `/fengchao_test` | GET | 对应上游 `api_test`：请求 `/me`，返回 `connected` 与状态，并触发资格变化通知 |
| `/fengchao_checkin` | POST | 对应上游 `api_checkin`：立即签到，返回 `history` |
| `/fengchao_sync` | POST | 对应上游 `api_sync`：立即上传快照并刷新资格状态；失败返回错误，不伪造结果 |
| `/fengchao_status` | GET | 对应上游 `api_status`：返回 `lastSync`、`history`、`status`、`webhook` |
| `/fengchao_webhook` | POST | 对应上游 `receive_forum_webhook`：接收论坛通知；要求 `instance` 查询参数与 `X-Fengchao-Webhook-Token` 头 |
| `/fengchao_signin_cron` | POST | 触发签到 Cron 语义（安排 0–30 分钟随机错峰） |
| `/fengchao_info_update_cron` | POST | 触发同步 Cron 语义（安排 0–2 小时随机错峰） |

路由/权限现状：

- 宿主动作接口默认要求管理员；透明代理默认要求管理员，`http_proxy.routes` 最多放宽到登录用户，**没有匿名路由**（见 #532）。
- `/fengchao_webhook` 的宿主代理入口读取真实请求头 `X-Fengchao-Webhook-Token`、`Idempotency-Key`；动作入口因宿主动作网关只透传白名单请求头（`If-Match`、`X-Config-Revision`、`If-None-Match`、`Accept`），额外支持管理员用 query `token`、`idempotency_key` 回退，仅用于排障。
- iframe 通过 Bridge 的 `fetch('/api/v1/plugin/proxy/FengchaoSignin/...')` 访问 `/state`、`/config`；`http_proxy` 已声明 `enabled: true`（`max_body_mb: 4`、`max_concurrency: 4`）。

## 定时任务与重试

宿主按 5 段 Cron 触发动作；宿主 Cron 本身不提供 jitter，因此随机错峰与一次性即时任务均由插件内调度器完成。

| Job ID | 默认 Cron | 动作 | 说明 |
| --- | --- | --- | --- |
| `fengchao_signin_cron` | `30 8 * * *`（跟随 `cron`） | `/fengchao_signin_cron` | 签到；触发后 0–30 分钟随机错峰 |
| `fengchao_info_update_cron` | `0 3 * * *`（跟随 `timed_update_cron`，需 `timed_update_enabled`） | `/fengchao_info_update_cron` | PT 人生快照同步；触发后 0–2 小时随机错峰 |

进程内延迟任务（与上游 APScheduler 内存任务语义对应）：

| 任务 | 触发 | 延迟/节奏 |
| --- | --- | --- |
| 立即任务（签到/同步串行） | 保存配置时 `onlyonce` / `update_info_now` | 3 秒后执行；两者同时开启时先同步、再签到 |
| 强制刷新信息 | 保存配置时 `force_refresh` | 3 秒后执行 |
| 论坛通知配置同步 | `webhook_enabled` 变化、待验证、待关闭、`webhook_test_now` | 5 秒后执行 |
| 签到重试 | 签到失败且未超过 `retry_count` | 距下次 `retry_interval` 小时；每次签到成功/新一轮触发清零 |
| PT 同步重试 | 定时同步失败且未超过 `timed_update_retry_count` | 距下次 `timed_update_retry_interval` 小时；成功清零 |
| 站点统计未就绪重试 | 宿主返回空统计 | 30 / 90 / 180 秒 |
| 签到/同步错峰 | 宿主 Cron 触发 | 0–30 分钟 / 0–2 小时 |

说明：

- 同一 ID 的延迟任务重复安排时覆盖旧任务（与上游 `replace_existing=True` 一致）；重复触发的错峰任务尚未执行时会跳过并记录日志。
- 这些任务保存在插件进程内存中，插件重载/进程退出会丢失（与上游 APScheduler 内存任务一致）；重启后的新 Cron 触发会重新建立。
- 时间按运行时 `TZ` 环境变量（缺失时用系统本地时区）计算；Cron 的 `dom`/`dow` 同时指定时按 OR 语义匹配。
- 宿主 Cron 单次执行超时 10 分钟；插件后台任务另有 3–20 分钟预算，超时后取消并记录。

## 通知

### 结果通知标题

| 场景 | 标题 |
| --- | --- |
| 签到成功 / 已签到 | `【✅ 蜂巢签到成功】` / `【✅ 蜂巢已签到】` |
| 签到失败 | `【❌ 蜂巢签到失败】` |
| PT 人生同步成功 | `【✅ 蜂巢 PT 人生同步成功】` |
| PT 人生同步失败 | `【❌ 蜂巢信息定时更新失败】` |
| 圈子认证通过 / 暂停 | `【✅ 蜂巢 PT 圈子认证通过】` / `【⚠️ 蜂巢 PT 圈子资格暂停】` |
| 认证规则进入宽限期/暂停 | `【⚠️ 蜂巢 PT 认证状态变化】` |
| 强制刷新成功 / 失败 | `【✅ 蜂巢信息已刷新】` / `【⚠️ 蜂巢信息刷新失败】` |
| 论坛通知配置失败 | `【⚠️ 蜂巢论坛通知连接失败】` |

### 论坛通知事件标题与正文

| 事件 | 标题 | 正文要点 |
| --- | --- | --- |
| `integration.webhook.test` | `✅ 蜂巢论坛通知已连通` | 验证时间；点击卡片前往蜂巢论坛 |
| `system.notification.created` | `🔔 蜂巢论坛 · 系统通知` | 标题、正文、通知时间；跳转论坛通知详情 |
| `reply.notification.created` | `💬 蜂巢论坛 · 新回复` | 回复标题、内容、回复时间；跳转完整讨论 |
| `private.message.created` | `✉️ 蜂巢论坛 · 新私信` | 发送者、内容、时间；跳转私信 |

- 通知正文执行与上游一致的文本清洗（去控制字符、截断长度、保留换行），链接经同域/协议校验后回退到论坛通知中心；卡片使用上游配图、分类「站点」并强制纯文本正文（`ForcePlain: true`）。
- 论坛通知失败提醒：同一原因的指纹 6 小时内只提醒一次，并对派生 token 做脱敏。
- 宿主通知分类「站点」默认只通知管理员；如需转发类插件接收，需调整宿主通知设置的投递范围（与仓库内其他签到插件一致）。

## 数据页（`get_page()` 复刻）

数据页展示内容与上游一致：

- 身份卡：头像/占位图标、昵称、`@username`、论坛等级、VIP、积分、帖子/评论/获赞/收藏/关注等统计、注册与最近登录时间、连续签到、上次同步
- 六维能力画像：按 `radar` 数据生成 SVG 雷达图（data URI，不依赖外链图片）；无数据时显示上游占位文案
- 论坛数据统计六项：积分、帖子、评论、获赞、收藏、关注
- 勋章：按分类分组，按上游顺序排列并支持 3 列自适应
- 签到日历：当月按周排列，叠加本地历史与论坛 `recentCheckIns`（论坛记录优先覆盖本地记录），支持补签标识、奖励与今日高亮，附状态图例与数据更新时间
- PT 人生区：站点数、上传/下载、分享率、做种、做种体积、最近同步时间等
- 签到记录表：按日期倒序，最多最近 90 行；列与空状态、状态 chip 配色按上游
- 空状态：无任何签到记录时在主卡后显示 `暂无签到记录` 提示；首次连接前各区块显示上游占位文案

窄屏（`max-width: 959px`）下为上游雷达图所在的绝对定位容器补充了 `min-height: 240px`，避免容器在窄栏中塌陷；仅容器层 CSS 兜底，未改动组件树与数据内容。

## 界面结构

- 上游 V3 中配置页与数据页是两个独立弹窗（`PluginConfigDialog.vue`、`PluginDataDialog.vue`）；Neo 插件详情页只提供一个 hybrid iframe，因此用「配置」「数据」两个页签承载这两个弹窗的内容，**默认展示「配置」**。
- 页签是相对上游唯一新增的容器；未增加页头、额外功能卡片，也未重排字段或替换组件树。
- **配置页**：完整复刻 `get_form()`——顶部 Logo Hero（本地 `ui/logo.png`、「前往论坛」按钮）、「基础设置」「API 接入」「论坛通知」三个 VCard 分区、三个 VExpansionPanel（定时任务 / 重试与记录 / 行为）；字段顺序、label、placeholder、hint、min/max、md 栅格、VSwitch/VTextField 属性、信息卡文案均与上游一致。
- 由于单 iframe 承载，配置页底部提供 V3 弹窗等价的操作按钮：「查看数据」与「保存」；保存后重新拉取 `/state`，若触发了 `onlyonce`/`update_info_now`/`force_refresh` 会自动切到数据页并在 4/9/16 秒后刷新；再次点击当前页签也会刷新。
- **数据页**：完整复刻 `get_page()` 组件树，无额外操作栏。
- **渲染方式**：`ui/index.html` 内置最小 Vuetify 语义渲染器，按后端返回的组件树渲染 VCard/VForm/VRow/VCol/VTextField/VSwitch/VExpansionPanels/VTable/VChip/VAlert 等；样式复刻 Vuetify 3 的栅格、卡片、chip、按钮、输入框、开关、折叠面板、表格与提示样式。
- **主题**：接入宿主 Bridge 推送的 `tokens` / `getTheme`，把宿主 `--bg-surface`、`--fg-primary`、`--fg-secondary`、`--accent-primary`、`--status-*` 等映射为 Vuetify 主题变量；无主题消息时使用 V3 默认调色板；布局高度接入 `--mp-panel-available-height`。
- **Bridge**：自动协商 v2/v1——URL hash 含 `mp_bridge_nonce` 时使用 `version: 2`、`nonce` 与 `MessageChannel` 专属端口，`pagehide` 发送 `unload`；无 nonce（v1.0.16）时保持 `version: 1` + `window.postMessage`；`resize` 持续上报，处理 `theme`、`refresh` 消息。
- **无外链静态资源**：无外链脚本、样式、字体；41 个 MDI 图标路径内联（来自 `@mdi/svg` 7.4.47）。上游使用的 `mdi-coins` 在该图标集版本中不存在，页面用语义相近的 `cash-multiple` 兜底，其余图标名保持上游不变。
- **外链按钮**：宿主社区 iframe 使用 `sandbox="allow-scripts allow-forms"`（无 `allow-popups`），「前往论坛」等 `target=_blank` 按钮无法直接打开新窗口；点击时先尝试 `window.open`，被拦截则弹出包含完整 URL 的提示，供手动访问。
- **约束**：不使用 `window.confirm` / `window.alert`，不使用 `localStorage` / `sessionStorage`；不发起非宿主允许的导航。
- 头像与勋章图片若论坛返回远程 URL，会由 iframe 按 URL 加载（属于用户内容）；配置页 Logo 已本地化，不依赖外链。

## 宿主能力缺口与降级

证据、行号与建议契约见 `_port-upstream/fengchao_host_gaps.md`。相关宿主 Issue：**#531**、**#532**、**#539**。以下为面向用户的降级说明。

### #531 站点用户统计（`site.userdata`）

- 上游 `_get_site_statistics()`（L2512–2541）直接调用 MoviePilot 的 `SiteOper().get_userdata()` 与 `SitesHelper().get_indexers()`；`__api_push_stats()`（L991–1012）筛选受管站点，投影 `name / domain / mpSiteId / siteUserId / username / userLevel / upload / download / bonus / seeding / seedingSize / joinAt`，最多 200 个站点，再 `PUT` 快照。
- Neo 宿主内部已有站点用户统计（`internal/indexer/userdata.go:87` 的 `SiteUserData` 与 `GET /api/v1/site/userdata/latest`，`internal/api/routes_sites_search.go:43`、`:1620`），但插件桥 `GET /host/v1/sites` 只返回 `SiteSummary`（`pkg/pluginsdk/protocol.go:1274`：ID/名称/域名/启用态/凭据布尔/限流等），`HostClient` 无站点用户统计方法；插件也不允许直连宿主数据库或内部 HTTP API。
- **本插件行为**：
  - 保留 `mp_push_enabled`（默认 `true`）、定时/签到/立即同步全部代码路径，以及 `siteUserDataProvider` 预留接口（`ListSiteUserData(ctx) ([]map[string]any, error)`）。
  - 宿主未实现该接口时：`getSiteStatistics` 返回含「宿主缺口 #531」的明确错误；**不访问论坛、不上传空快照、不伪造数据**。
  - 定时触发失败：发送 `【❌ 蜂巢信息定时更新失败】`（原因含 #531），并按 `timed_update_retry_count` / `timed_update_retry_interval` 安排重试；立即同步与签到触发的同步同样如实记录失败（强制刷新只刷新论坛身份/资格信息，不依赖站点用户统计）。
  - 签到成功不因快照失败而重试；成功通知中显示 `📊 PT 同步：本次失败，将由独立同步任务重试`（与上游一致）。
  - `/fengchao_sync` 返回失败消息，不伪造「已同步」结果。
  - 若未来宿主提供 `site.userdata` 能力：插件可直接读取并恢复完整快照；宿主返回空统计时沿用上游 30/90/180 秒「未就绪」本地重试（不发失败通知，不增加同步重试计数）；本地重试耗尽后才按同步失败处理。
- 代码位置：`ptlife.go`（`getSiteStatistics`、`normalizeSiteUserRecord`、`syncPTLife`、`apiPushStats`）、`plugin.go`（`siteUserDataProvider`）、`api.go`（`statsNotReadyError` / `statsUnavailableError`）。

### #532 社区插件公开 Webhook 回调路由

- 上游 `get_api()`（L1688–1704）注册 `POST /fengchao_webhook` 且 `allow_anonymous: True`；`_sync_notification_webhook()`（L1327–1456）把 `https://<MP 公网地址>/api/v1/plugin/FengchaoSignin/fengchao_webhook?instance=...#token=...` 注册到论坛，候选地址先经 `POST /notification-webhook` 端到端测试再 `PUT` 启用；`_verify_webhook_access()`（L1457–1472）校验 `instance` 与 64 位 token 头；`receive_forum_webhook()`（L1568–1614）实现限流、账号绑定、幂等与投递。
- Neo 宿主现状：透明代理 `/api/v1/plugin/proxy/{id}/{rest...}`（`internal/api/routes_plugin_ecosystem.go:28`）默认要求管理员（`:283–297`），`http_proxy.routes` 仅支持 `min_role: admin|user`（`pkg/pluginsdk/manifest.go:285–289`、`:359–365`），没有匿名公开路由；通用 `/api/v1/webhook` 只处理 Emby 删除确认与 TG 回调（`internal/api/routes_cloud_warp_notify.go:118–123`）；插件 SDK/Manifest 也没有公开路由声明或 `PublicWebhookPath` 能力。
- **本插件行为**：
  - 保留 `webhook_enabled` 及三类事件开关、`webhook_public_url`、`webhook_mp_api_key`、`webhook_test_now`、注册指纹、候选地址测试、启用/关闭流程、状态与失败通知节流、完整接收/校验/限流/幂等/渲染/投递代码。
  - 宿主无公开回调能力时（`publicWebhookProvider` 未实现）：**不向论坛注册不可回连的地址**；把 `webhook_status` 写为 `enabled: false, requestedEnabled: true, error: "宿主缺少社区插件公开 Webhook 回调路由能力（宿主缺口 #532），论坛通知暂不可用"`；记录告警并向管理员发送一次失败提醒（同原因 6 小时节流）。若此前已成功注册，关闭时仍会按上游通知论坛关闭并清理本地登记；从未注册成功时不会发出关闭请求。
  - `/fengchao_webhook` 的鉴权、限流、幂等、事件渲染与通知投递可通过管理员代理路径或测试夹具验证；当前宿主下外部论坛无法匿名回连，因此不能端到端收到真实论坛推送。缺口分支在读取/写入绑定账号之前就会返回，因此未完成注册的实例不会写入 `webhook_forum_user_id`，接收端会因账号绑定校验返回 403，这属于预期保护。
  - 若未来宿主提供 `publicWebhookProvider` 等价能力（`PublicWebhookPath(ctx) (path string, supported bool, err error)`，或 Manifest 公开路由 + SDK 能力）：插件会自动使用宿主提供的回调路径完成候选测试与注册。宿主侧还需把 `instance` 查询参数、原始请求体以及 `X-Fengchao-Webhook-Token`、`Idempotency-Key` 自定义头完整转发到插件 `/fengchao_webhook` 逻辑，并保留 4 MiB 请求体上限与 401/403/422/429/503 状态语义。
- 代码位置：`webhook.go`（`normalizedWebhookPublicURL`、`webhookToken`、`webhookRegistrationFingerprintValue`、`syncNotificationWebhook`、`handleForumWebhook`、`renderForumWebhook` 等）、`plugin.go`（`publicWebhookProvider` / `webhookRoutePath`）、`actions.go`（action 与 proxy 入口）。

### 传输层补充差异（NetFetch，宿主 Issue #539）

宿主 `NetFetch` 与上游 `requests` 的传输语义存在差异（已提交宿主 Issue [#539](https://github.com/4Nest/moviepilot-neo-go/issues/539)），插件已做等价回退，完整证据见缺口报告：

1. **PUT 不支持**：宿主 NetFetch 仅接受 GET/POST（`internal/api/plugin_capabilities.go:3342–3344`），而上游快照上传与通知配置启用/关闭都使用 PUT。插件优先调用 NetFetch；识别到方法不支持时回退为进程内直连固定受信域名（上游基址或经校验的 `FENGCHAO_API_BASE`）：建连 8 秒、响应头 20 秒、总超时 28 秒、不跟随重定向、保留完整响应头，响应体上限 8 MiB。直连无法应用宿主系统代理；开启 `use_proxy` 时记录一次告警。
2. **重定向**：NetFetch 会跟随最多 5 次重定向（`plugin_capabilities.go:3379–3384`），上游 `allow_redirects=False`；PUT 直连回退不跟随重定向。对固定的受信 API 基址影响有限。
3. **响应头裁剪**：NetFetch 只返回 `Content-Type`、`ETag`、`Last-Modified`、`Retry-After`（`plugin_capabilities.go:3434–3439`），因此非 JSON 错误中的请求标识（上游读取 `X-Request-Id` / `X-Trace-Id` / `CF-Ray`）通常显示为「无」；`Retry-After` 仍可用于重试节奏。直连回退可读取完整响应头。
4. **超时粒度**：NetFetch 请求超时上限 30 秒（插件传 20 秒），连接与读取超时不再分别区分；直连回退按上游 8 秒建连 / 20 秒读取实现。

这些差异不影响 API 请求头、幂等键、重试策略与通知文案；相关行为均有单测覆盖（PUT 回退、非重定向、重试与超时分类）。

## 与上游代码对应

| 上游位置 | 上游内容 | 本插件实现 |
| --- | --- | --- |
| L40–47、L59–65、L68–111 | API 基址/超时/可重试状态/重试退避/配置安全归一化/Cron | `api.go`、`config.go`、`cron.go`、`util.go` |
| L114–126、L275–475 | APScheduler jitter 调度、`init_plugin` 生效逻辑、立即任务、Webhook 同步调度、计划日志 | `plugin.go`（`OnCron`、`cronJobs`）、`state.go`（`activateConfig`）、`scheduler.go` |
| L476–505 | `get_config_dict`（一次性开关复位） | `config.go`（`ToMap`）、`state.go` |
| L506–680 | 通知、签到/同步重试与失败通知、本地统计重试 | `signin.go`、`ptlife.go`、`state.go` |
| L681–701 | 代理选择 | `api.go`（NetFetch `UseProxy` / PUT 直连回退） |
| L702–767、L2471–2511 | PT 人生同步、周期检查 | `ptlife.go` |
| L768–990 | 签到主流程、API 请求/重试、身份/状态刷新与缓存 | `signin.go`、`api.go`、`util.go` |
| L991–1050 | 快照组装与上传 | `ptlife.go`（`apiPushStats`、`pushStatsWithRetries`） |
| L1051–1262 | 资格变化通知、状态缓存、强制刷新、历史缓存 | `ptlife.go`、`signin.go`、`state.go` |
| L1263–1614 | Webhook URL/token/指纹/状态/失败通知、注册流程、校验、渲染、接收 | `webhook.go`、`actions.go` |
| L1615–1680 | 历史保存（同日合并、失败累计、保留天数、重试信息） | `signin.go`（`saveHistory`） |
| L1681–1750 | `get_state` / `get_api` / `api_*` / `get_service` | `actions.go`、`plugin.go`、`state.go` |
| L1751–2051 | `get_form()` 配置页组件树 | `form.go`、`ui/index.html` |
| L2022–2051 | 奖励/字节格式化 | `util.go`（`formatReward`、`formatBytes`） |
| L2052–2457 | `get_page()` 数据页组件树 | `page.go`、`ui/index.html` |
| L2458–2500 | `stop_service`、`__check_and_push_mp_stats` | `plugin.go`（`Stop`）、`state.go` |
| L2512–2541 | `_get_site_statistics()` | `ptlife.go`（`getSiteStatistics`） |

## 数据与持久化

- 插件数据保存在 KV 命名空间 `FengchaoSignin`，键名与上游 `save_data/get_data` 保持一致：
  `instance_id`、`api_key_prefix`（仅兼容旧数据，新版本清理为 `null`）、`api_key_fingerprint`、`history`、`last_status`、`last_push_time`、`last_push_result`、`last_sync_request`、`webhook_registered`、`webhook_registration_fingerprint`、`webhook_verified_fingerprint`、`webhook_failure_notice`、`webhook_forum_user_id`、`webhook_status`、`webhook_deliveries`。
- 配置保存除写 KV 外，还会通过宿主 `ConfigSave` 回写最终配置（实例 UUID、复位后的开关），与上游 `update_config` 对应；宿主 `PUT /api/v1/plugin/{id}` 热更新同样会执行 `Init` 并遵守同一套 Key 轮换/实例解析逻辑。
- 历史记录按日期（`YYYY-MM-DD` 前缀）合并：同日先失败后成功时用成功记录覆盖并保留失败次数；同日成功后失败不会覆盖成功记录；超出 `history_days` 的记录清理，日期非法的记录跳过清理（与上游一致）。
- 签到重试元数据写入历史记录的 `retry` 字段，且只对实际追加到历史的记录生效（与上游一致）。
- 论坛通知投递幂等键为 `sha256(event + ":" + recipientId + ":" + eventId)`，保留 7 天、最多 200 条，与上游 `webhook_deliveries` 一致。

## 目录

```text
plugins/fengchao-signin/
├── manifest.yaml
├── main.go
├── plugin.go          插件生命周期、宿主能力接口、Cron/错峰、KV 键
├── config.go          配置结构、默认值、解析与校验
├── cron.go            5 段 Cron 解析与下次触发计算
├── util.go            Python 语义辅助（truthy/int/格式化/时间/文本清洗）
├── api.go             论坛 API 客户端（请求头、重试、错误分类、PUT 直连回退）
├── scheduler.go       进程内延迟任务调度器
├── state.go           KV 状态、配置生效、实例/Key 轮换、历史工具
├── signin.go          签到主流程、按需快照/状态刷新、通知、历史合并、签到重试
├── ptlife.go          PT 人生同步、站点统计投影、资格变化通知、同步重试
├── webhook.go         论坛通知注册、鉴权、限流、幂等、渲染与投递
├── actions.go         动作接口、http_proxy 入口、状态组装
├── form.go            get_form() 组件树
├── page.go            get_page() 组件树（含雷达 SVG 与日历）
├── ui/
│   ├── index.html     配置/数据两页签、最小 Vuetify 渲染器、Bridge v2/v1
│   └── logo.png       本地上游横版 Logo
├── icon.png           插件图标
├── fengchaosignin     Linux amd64 二进制
└── README.md
```

测试文件：`api_test.go`、`config_test.go`、`form_test.go`、`manifest_ui_test.go`、`page_test.go`、`plugin_test.go`、`ptlife_test.go`、`signin_test.go`、`testutil_test.go`、`util_test.go`、`webhook_test.go`。

## 构建与测试

在插件目录执行（Go 1.27；模块依赖 vendored `pluginsdk v1.0.15`）：

```bash
cd plugins/fengchao-signin
gofmt -l .                                  # 应无输出
go vet -mod=mod ./...
go test -mod=mod -count=1 -timeout=180s ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=mod -trimpath -ldflags "-s -w" -o fengchaosignin .
```

本次交付验证结果（工作区 `.toolchain/go1.27.5`）：

- `gofmt -l .`：无输出（全部源码/测试已格式化）
- `go vet -mod=mod ./...`：通过（退出码 0）
- `go test -mod=mod -count=1 -v ./...`：**84 个顶层测试函数（含子用例共 99 项）全部 PASS，0 FAIL，0 SKIP**（约 5 秒）
- Linux 构建：`fengchaosignin`，ELF 64-bit LSB executable，x86-64（magic `7F454C46`，machine `0x3E`），大小 `8,638,624` 字节，SHA-256 `D30543D5BF94FE5E1D7C28B5D0BB7D86819B85C1441F56D28EBA49AC1C09969E`
- 测试覆盖：配置默认值/截断/回退、Cron 解析与 jitter、API 请求头/重试/Retry-After/非 JSON 错误/PUT 直连回退/超时上限、签到成功/已签到/失败重试/重试耗尽/无 Key、历史合并与清理、PT 同步缺口降级/未就绪 30-90-180 秒重试/成功上传与筛选/批号复用、资格变化与刷新通知、Webhook 鉴权/限流/幂等/渲染/降级/启用与关闭/6 小时节流、表单与页面组件树（身份卡、雷达、勋章、日历、PT、表格、空状态、90 行限制）、UI 静态契约（两页签、默认配置、Bridge nonce、图标内联、无外链、无 confirm/alert/storage）、动作与代理路由、定时调度与一次性开关复位。

## 已知差异与限制

1. **插件版本号**：`1.0.0` 替代上游 `3.1.10` 出现在 `User-Agent`、`X-MoviePilot-Plugin-Version` 与快照 `pluginVersion`；其余语义不变。若论坛后续要求最低插件版本，需要调整版本后再验证。
2. **宿主版本字段**：`X-MoviePilot-Version` 与快照 `moviePilotVersion` 使用宿主 `CoreVersion`（不再读取上游 `settings.VERSION_FLAG`）。
3. **#531 / #532**：PT 人生同步与论坛通知回连在当前宿主上不可完整工作；插件保留配置、代码与测试并诚实失败，不以假数据或伪造回调地址绕过。详见上节与缺口报告。
4. **PUT 直连回退（#539）**：快照上传与通知配置写入在宿主 NetFetch 不支持 PUT 时改为插件进程直连；此时不跟随重定向、不应用宿主系统代理。`use_proxy` 开启时会有一次告警。
5. **NetFetch 响应头裁剪（#539）**：非 JSON 错误的「请求标识」在 NetFetch 模式下可能为「无」；重试仍依据 `Retry-After`。
6. **内存调度**：jitter、立即任务、重试任务与本地统计重试均为插件进程内任务，插件重载/退出会丢失；与上游 APScheduler 内存任务等价，宿主重启后由新 Cron 触发重新建立。
7. **`mp_push_interval`**：与上游一样保留在配置与表单中，但上游主链路并未用它计算调度；本插件忠实保留该现状。
8. **Cron 名称缩写**：上游 `CronTrigger.from_crontab` 支持英文月/周缩写；本插件内部解析器支持这些写法并会规范化为数字 5 段后交给宿主。
9. **单 iframe 承载**：两个 V3 弹窗改为「配置/数据」页签，配置页底部提供「查看数据 / 保存」操作；这是为适应 Neo 单 iframe 的必要容器调整，未改动上游内容结构。
10. **外链弹窗**：宿主 iframe sandbox 无 `allow-popups`，外链按钮会退化为展示 URL 的提示；这属于宿主沙箱策略，不是配置项缺失。
11. **宿主通知投递范围**：论坛通知与结果通知使用宿主「站点」分类；若宿主通知策略仅向管理员投递，转发类插件需要调整宿主投递范围。
12. **远程用户图片**：论坛返回的头像/勋章图片可能经外链加载；配置页 Logo 与图标均已本地化，无外链脚本/样式/字体。
