# 蜂巢论坛签到（FengchaoSignin）

MoviePilot Neo binary 插件，版本 `1.1.9`。最低宿主：Neo `1.0.19+`（需要宿主 v1.0.17 的 `site:userdata:read`、`public:route`、`plugin.public_routes.v1` 与 NetFetch PUT / 关闭重定向 / 诊断响应头能力）。

蜂巢论坛（<https://fengchao.chat>）每日签到插件：使用论坛「MP 专用 API Key」鉴权，支持定时签到、PT 人生快照同步、结果通知、论坛站外通知回连，以及身份卡、六维能力画像、勋章、签到日历与签到历史展示。

> **宿主 v1.0.17 接入说明**
> - **PT 人生站点统计（#531）**：通过 `HostClient.ListSiteUserData`（`GET /host/v1/sites/user-data`，能力位 `site.userdata.v1`）读取；需管理员授予独立只读权限 `site:userdata:read`。未授权时同步明确失败并提示授权，不会上传空快照。宿主只返回当前受管站点按 `site_id` 去重后的最新有效快照；不包含 indexer `url`，快照 `domain` 使用宿主规范化 `Domain`（与上游差异见「已知差异与限制」）。
> - **论坛站外通知回调（#532）**：manifest 声明 `http_proxy.public_routes`（`POST /fengchao_webhook`，请求体上限 1 MiB，边缘限流 120 次/分钟、burst 60，白名单头 `X-Fengchao-Webhook-Token`、`Idempotency-Key`）与高危权限 `public:route`；公开 URL 为 `https://<MP 公网地址>/api/v1/plugin/public/FengchaoSignin/fengchao_webhook?instance=...#token=...`。需管理员显式授予 `public:route`；未授权或宿主缺少能力位时插件不向论坛注册并明确提示，同一原因 6 小时内只提醒一次。
> - **NetFetch（#539）**：全部论坛 API 请求（含 GET/POST/PUT）走宿主 NetFetch；请求级 `FollowRedirects=false`；`X-Request-Id` / `X-Trace-Id` / `CF-Ray` 诊断头可读；`use_proxy` 对 PUT 也生效；不再有插件直连回退。
> - **Cron（#553）**：宿主 v1.0.17 已支持英文名称、严格校验与错误可见性，但仍坚持单一 Vixie 语义；插件继续按 APScheduler 3.x 语义校验/匹配，并生成纯数字 Vixie 超集表达式由 `OnCron` 过滤。
> - **通知分类（#535）**：插件发送的 `MType` 保持中文值 `站点`；宿主 v1.0.17 的「插件」场景及 `插件/智能体/手动处理` 回退「系统」规则不改变本插件行为（详见「通知」）。
>
> 剩余真实差异（`domain` 取值、NetFetch 单次超时、Cron 插件侧转换、消息本地化、通知默认链接/图标与同步投递、首次保存前默认值、公开授权探测时序等）见「已知差异与限制」。

> **宿主下一版本（main 94a9913）兼容说明（2026-12-30）**：宿主 main 已合入 #562/#563/#568/#569/#570 等新契约，正式版本预期 v1.0.18（尚未发布/tag）。本插件消费 #563 `InitRequest.Reason`：`config_convergence` 只应用配置并返回准确 Cron，不消费一次性开关、不重排、不重复 KV/配置落盘；空 reason（v1.0.17）保持原逻辑。其余 #562/#568/#570 无引用；详见「本轮更新（宿主 main 94a9913 / 下一版本）」。

### 1.1.9 宿主背景令牌同步与主题色解析增强

- **主题适配**：`HOST_THEME_TOKEN_MAP` 补充 `--v-theme-background` ← `--bg-canvas`（此前背景 `--v-theme-background` 未随宿主令牌更新，固定为 Vuetify 默认色）；`hexToRgbTriplet` 扩展支持 `rgb()/rgba()`、三元组与 `color-mix()/oklch()`/命名色（隐藏探针解析），自定义主题颜色与动态浅深切换准确同步。
- **手机端**：页签栏支持横向滚动且隐藏原生滚动条、页签按钮不换行收缩；窄屏页签高度与字号微调。

### 1.1.8 适配宿主 #615/PR #629：移除过时的本地 DNS 预解析提示

- 宿主 #615 已由 PR #629 修复：`NetFetch` 在 `UseProxy=true` 且配置有效全局代理时对域名目标跳过本地 DNS 预解析（仅字面私网/回环/非标端口仍走策略拦截）。插件 `doNetFetch` 移除 `ErrPolicyBlocked` / `ErrForbidden` 分支中过时的「宿主在连接代理前会做本地 DNS 预解析」附加提示，直接透传宿主安全策略拒绝原因，避免在 80/443 端口限制或真实 SSRF 拦截时给出误导说明。
- 更新 `bridge_contract_test.go` 断言：策略拒绝归类为 `apiKindHost` 并透传宿主原因，且不再出现旧「本地 DNS 预解析」文案；其余论坛 API、公开回调、通知与配置逻辑不变。

### 1.1.7 数据页置前并设为默认页签

- 页签顺序调整为「数据 | 配置」（数据页在左、配置页在右）；打开插件后默认加载并展示数据页，配置页改为第二个页签。
- 配置页「查看数据」按钮仍可直接切到数据页；再次点击当前页签仍为刷新数据；左右方向键切换逻辑与移动端窄屏标签布局保持可用；`manifest_ui_test.go` 静态契约测试同步更新（断言页签顺序、默认激活项、`activeTab` 与 `boot` 默认页签）。

### 1.1.6 第三轮终极联动审查更新（宿主 main c89204b）

- 清理 `hostAPI` 中已无调用的 `ConfigSave` 死接口与旧注释；复核 `NetFetch`（`UseProxy` / `FollowRedirects=false`）、论坛 API、通知回执、公开回调路由、配置掩码/CAS 与前端 Bridge v2 均与最新宿主契约一致，上游核心逻辑未改动。
- `api.go` 的 `UseProxy` DNS 失败诊断文案仅在字面私网/回环被拒时可能触发（PR #629 合入后域名目标不再本地预解析），与宿主修复不冲突，保留。

## 上游来源与版本对应

- 上游仓库：`madrays/MoviePilot-Plugins`，`main` 提交 `5e3f834437eb062658861216ad4c34d140a4c05a`
- 上游文件：`plugins.v3/fengchaosignin/__init__.py`（本工作区对照文件 `_port-upstream/fengchaosignin.py`，2541 行）
- 上游插件版本：`plugin_version = "3.1.10"`（`FengchaoSignin`，作者 `madrays`）
- 上游元数据：`plugin_name = "蜂巢论坛签到"`、`plugin_order = 24`、`auth_level = 2`、`plugin_config_prefix = "fengchaosignin_"`
- 本插件：ID `FengchaoSignin`、storage namespace `FengchaoSignin`、binary `fengchaosignin`、版本 `1.1.3`、`min_core_version: 1.0.17`、`author: DONG-Web-G`
- 图标：上游 `icons/fengchao.png` 已下载为 `icon.png`；配置页顶部论坛横版 Logo 已本地化为 `ui/logo.png`（不依赖外链图片）
- 移植原则：配置项、默认值、流程顺序、接口与请求头、幂等键、错误分类、通知标题/正文、历史合并与清理规则、UI 组件树均与上游保持一致；宿主 v1.0.17 的站点用户统计、公开回调路由与 NetFetch 扩展按新契约接入，不再保留旧宿主兼容回退；Cron 语义按插件侧适配；剩余差异见「已知差异与限制」。UI 层用页签承载 V3 的两个弹窗。

### 版本号与请求头说明

上游把 `plugin_version`（3.1.10）写入请求头与快照。本插件按移植要求将插件自身版本定为 `1.1.3`，因此：

| 字段 | 上游 3.1.10 | 本插件 1.1.3 |
| --- | --- | --- |
| `User-Agent` | `MoviePilot-FengchaoSignin/3.1.10` | `MoviePilot-FengchaoSignin/1.1.3` |
| `X-MoviePilot-Plugin-Version` | `3.1.10` | `1.1.3` |
| 快照 `pluginVersion` | `3.1.10` | `1.1.3` |
| `X-MoviePilot-Version` | `settings.VERSION_FLAG` | 宿主 `CoreVersion`（来自 InitRequest / HostCapabilities，当前为 `1.0.17`） |
| 快照 `moviePilotVersion` | `settings.VERSION_FLAG` | 宿主 `CoreVersion` |
| `X-MoviePilot-Instance-Id` / 快照 `instanceId` | 实例 UUID | 实例 UUID（持久化于 KV） |
| `X-MoviePilot-Request-Id` | `<instance>-<uuid4hex>` | `<instance>-<32 位随机 hex>` |

目前没有证据表明论坛对 `User-Agent` / 插件版本设置有最低版本门槛；如有，可调整 `plugin.go` 的 `pluginVersion`（并保持 `manifest.yaml` 版本一致）后重新构建。`instance_id` 与 `X-MoviePilot-Instance-Id` 语义不变。

## 功能

- **每日定时签到**：5 段 Cron（默认 `30 8 * * *`，每天 08:30），按 APScheduler 3.x `from_crontab` 语义校验与匹配；宿主按数字 Vixie 超集表达式触发后，插件再判断当前分钟是否真正命中，命中后按上游语义随机错峰 0–30 分钟
- **签到流程**：按缓存时效决定是否先 `GET /me` 刷新身份卡与圈子状态 → `POST /check-in` → 按需上传 PT 人生快照 → 按需刷新资格状态 → 发送结果通知 → 写入历史
- **已签到识别**：接口返回 `alreadyCheckedIn` 时按「已签到」记录并通知；签到接口对同一用户/日期幂等
- **失败重试**：签到失败按 `retry_count` / `retry_interval`（小时）安排延迟重试；每次失败写入历史并累加 `failure_count`，成功记录覆盖同日失败记录；重试耗尽后停止并保留失败通知
- **PT 人生同步**：独立定时任务（默认 `0 3 * * *`，Cron 语义同签到，随机错峰 0–2 小时）+ 签到按需触发 + 保存配置时「立即同步一次」；站点数据来自宿主 `ListSiteUserData`；上传幂等快照（`schemaVersion: 2`），复用 `clientBatchId`；定时同步失败按 `timed_update_retry_count` / `timed_update_retry_interval` 重试
- **本地站点统计未就绪重试**：宿主返回 `ready=false`、`items` 为空或读取失败（非权限错误）时，按上游 30/90/180 秒本地重试，不发送失败通知；本地重试耗尽后才计入同步重试并通知。`ErrForbidden` 不按未就绪重试，而是明确提示缺少 `site:userdata:read` 授权
- **资格变化通知**：PT 圈子认证通过/暂停、规则进入宽限期/暂停时，按上游标题与文案通知
- **强制刷新信息**：保存配置时一次性重新拉取身份卡、签到摘要与圈子状态，并通知刷新成功/失败
- **结果通知**：通过宿主 `notify:send` 发送签到成功/已签到/失败、PT 人生同步成功/失败、资格变化、信息刷新、论坛通知连接失败等通知；标题与正文按上游文案复刻
- **论坛站外通知（Webhook）**：配置 `webhook_public_url` 与 `webhook_mp_api_key` 后，经宿主公开回调路由 `POST /api/v1/plugin/public/FengchaoSignin/fengchao_webhook` 接收论坛通知；先做候选地址端到端测试，再原子启用/关闭论坛通知；支持系统通知、回复、私信三类事件；接收端实现 60 秒 120 次限流、7 天事件 ID 幂等、账号绑定校验、事件渲染与通知投递
- **账号隔离**：实例 UUID 持久化；更换 API Key 会轮换实例 UUID 并清空旧账号缓存（`last_status`、`last_push_*`、`last_sync_request`）；旧 Key 只保存指纹，不保存明文前缀
- **配置自愈**：空值/非法 Cron 回退默认并告警（空值不是“不注册”）；数值项按上游范围截断；`enabled` 关闭时清空动态 Cron；一次性开关执行/保存后自动复位并回写配置
- **hybrid UI**：配置页与数据页复刻上游 `get_form()` / `get_page()` 的 Vuetify 组件树；无外链脚本/字体/样式
- **代理开关**：`use_proxy` 通过宿主 NetFetch 的 `use_proxy` 传递（上游「使用系统代理」语义）；GET/POST/PUT 均生效

## 配置项

以下 25 项与上游 `get_form()` / `init_plugin()` 的配置模型一致；未列出的旧键解析时忽略。

| 键 | 类型/范围 | 默认 | 说明 |
| --- | --- | --- | --- |
| `enabled` | boolean | `true` | 启用蜂巢（总开关；关闭后不注册/清空 Cron 并跳过定时触发，宿主按启用态拒绝公开回调路由；一次性开关与手动动作仍按保存/动作语义执行，与上游一致） |
| `notify` | boolean | `true` | 发送结果通知 |
| `cron` | text | `30 8 * * *` | 签到时间（5 段 Cron，按 APScheduler 3.x 语义校验：数字星期 0=周一…6=周日、DOM/DOW 同时受限为 AND、日字段支持 `last`；空值/非法值回退默认并告警，与上游 `_safe_cron` 一致） |
| `onlyonce` | boolean | `false` | 立即签到一次（保存后约 3 秒执行，自动复位） |
| `update_info_now` | boolean | `false` | 立即同步一次（保存后约 3 秒执行，自动复位） |
| `force_refresh` | boolean | `false` | 强制刷新论坛信息（一次性，保存后约 3 秒执行并复位） |
| `api_key` | password | 空 | MP 专用 API Key（论坛「隐秘的角落」生成）；保存时修剪首尾空白；更换后轮换实例并清理旧账号缓存 |
| `instance_id` | hidden UUID | 自动生成 | 上游高级配置中的实例标识，UI 不展示；优先使用 KV 持久化副本，其次使用配置中的合法 UUID，均缺失时生成 v4 UUID 并回写配置 |
| `history_days` | number 1–3650 | `30` | 签到记录保留天数，超期自动清理 |
| `retry_count` | number 0–10 | `1` | 签到失败重试次数 |
| `retry_interval` | number 1–24 | `2` | 签到重试间隔（小时） |
| `mp_push_enabled` | boolean | `true` | 同步 PT 人生（需要管理员授予 `site:userdata:read`，否则同步失败并提示授权） |
| `mp_push_interval` | number 1–7 | `1` | PT 人生推送间隔（天）；保留上游字段与校验（上游当前主链路仅按 `timed_update_cron` 触发，该值未参与实际调度） |
| `use_proxy` | boolean | `false` | 使用系统代理（经宿主 NetFetch；GET/POST/PUT 均生效） |
| `timed_update_enabled` | boolean | `true` | 独立同步任务 |
| `timed_update_cron` | text | `0 3 * * *` | PT 人生同步时间（5 段 Cron，语义同 `cron`） |
| `timed_update_retry_count` | number 0–10 | `1` | 同步失败重试次数 |
| `timed_update_retry_interval` | number 1–24 | `2` | 同步重试间隔（小时） |
| `webhook_enabled` | boolean | `false` | 接收论坛通知（需要管理员授予高危权限 `public:route`；未授权时保存/同步会明确失败并提示授予，不向论坛注册） |
| `webhook_system_notification` | boolean | `true` | 系统通知 |
| `webhook_reply_notification` | boolean | `true` | 帖子与评论回复（含私密回复，不含私信） |
| `webhook_private_message` | boolean | `true` | 私信 |
| `webhook_public_url` | url | 空 | MoviePilot 公网地址（必须 HTTPS，允许显式端口与固定路径前缀；禁止账号、查询参数与片段；论坛侧要求可解析到 IPv4） |
| `webhook_mp_api_key` | password | 空 | MoviePilot APIKEY（16–512 字符），仅保存在本机并用于派生当前实例的 Webhook 密钥，不发送给论坛 |
| `webhook_test_now` | boolean | `false` | 保存后测试一次并自动复位 |

配置解析规则与上游一致：

- 布尔值支持 `true/false`、`1/0`、`yes/no`、`on/off`（忽略大小写与首尾空白），其余回退默认值。
- 整数值按 Python `int()` 语义解析后截断到上游范围。
- Cron 按 APScheduler 3.x 语义校验（数字星期 0=周一…6=周日、7 非法；月/周英文名称大小写不敏感、不可与数字混用、不支持步长；DOM 与 DOW 同时受限为 AND；日字段支持 `last` 且可与数字子表达式逗号并列；`from_crontab` 按空白切 5 段，不支持带空格的 `1st mon` 等位置表达式）。空值/非法值回退默认并写告警日志。
- 交给宿主的是**纯数字 Vixie 超集表达式**：名称转数字、APS 星期映射为宿主 1=周一…6=周六、0=周日，`last` 放宽为 28-31，DOM 与 DOW 同时受限时宿主只按 DOM 候选日触发、DOW 写 `*`。宿主 v1.0.17 仍按单一 Vixie 语义触发（已支持名称与严格校验）；插件在 `OnCron` 内按 APScheduler 语义过滤当前分钟。生成的表达式只含数字、`*`、逗号与空格，可通过 `pluginsdk.ValidateCronExpr` 严格校验（测试已断言）。
- `webhook_public_url` 与 `webhook_mp_api_key` 的格式在启用论坛通知并执行配置同步时校验；失败原因写入 `webhook_status.error` 并触发节流失败通知。

## 动作接口与路由

上游 `get_api()` 的端点以插件动作（`/api/v1/plugin/FengchaoSignin/action/*`）和 `http_proxy` 命名空间（`/api/v1/plugin/proxy/FengchaoSignin/*`）同时提供；两者调用同一实现。

| 路径（action / proxy） | 方法 | 说明 |
| --- | --- | --- |
| `/state` | GET | 面板状态：当前配置、`get_form()` 组件树、`get_page()` 组件树、版本与生成时间 |
| `/config` | GET / POST / PUT | 读取 / 保存配置（POST/PUT 合并提交字段并重新执行与 V3 `init_plugin` 等价的生效逻辑） |
| `/fengchao_test` | GET | 对应上游 `api_test`：请求 `/me`，返回 `connected` 与状态，并触发资格变化通知 |
| `/fengchao_checkin` | POST | 对应上游 `api_checkin`：立即签到，返回 `history` |
| `/fengchao_sync` | POST | 对应上游 `api_sync`：立即上传快照并刷新资格状态；首次状态读取失败或快照上传失败返回错误（后台 `syncRequest` 触发的第二次状态读取失败只告警，与上游 `try` 块一致）；缺少 `site:userdata:read` 授权时返回明确授权错误，不伪造结果 |
| `/fengchao_status` | GET | 对应上游 `api_status`：返回 `lastSync`、`history`、`status`、`webhook` |
| `/fengchao_webhook` | POST | 对应上游 `receive_forum_webhook`：接收论坛通知。公开回调入口为 `POST /api/v1/plugin/public/FengchaoSignin/fengchao_webhook`（`ServePublicHTTP`，读取 query `instance`、请求头 `X-Fengchao-Webhook-Token`/`Idempotency-Key` 与原始 body）；管理员代理 `/_proxy/fengchao_webhook` 与动作入口仅用于排障（动作入口因动作网关不透传自定义头，只支持 query `token`/`idempotency_key` 回退；公开入口不接受 query token） |
| `/fengchao_signin_cron` | POST | 管理员手动触发签到 Cron 语义：绕过“当前分钟是否命中 APScheduler 规则”的到期检查，仍安排 0–30 分钟随机错峰；插件禁用或已有 pending 错峰任务时不安排，返回 `success:false` 与原因 |
| `/fengchao_info_update_cron` | POST | 管理员手动触发同步 Cron 语义：绕过到期检查，仍安排 0–2 小时随机错峰；独立同步任务关闭或已有 pending 错峰任务时不安排，返回 `success:false` 与原因 |

路由与权限现状：

- 宿主动作接口默认要求管理员；管理员透明代理默认要求管理员，`http_proxy.routes` 最多放宽到登录用户。公开 Webhook 回调通过独立的 `http_proxy.public_routes` 暴露，不经过动作/代理命名空间。
- **动作超时**：宿主默认给插件动作 60 秒执行预算；本插件在 `manifest.yaml` 的 `action_routes` 中声明 `/fengchao_test` 120 秒、`/fengchao_checkin` 600 秒、`/fengchao_sync` 600 秒（`min_role` 保持 `admin`，上限 600 秒）。原因是上游请求策略会对 GET/PUT/check-in POST 做最多 3 次尝试（每次 20 秒单次超时 + 1/3 秒退避）：`/fengchao_test` 最坏约 65 秒，`/fengchao_checkin` 最坏约 4 次请求（含状态 syncRequest 再上传时约 6 次），`/fengchao_sync` 最坏约 4–5 次请求；不声明时会被宿主在 60 秒提前取消并返回 504。`/state`、`/config` 等仍使用宿主默认 60 秒。
- **公开回调路由**（manifest）：`http_proxy.public_routes` 声明 1 条精确路径：
  ```yaml
  - path: /fengchao_webhook
    methods: [POST]
    max_body_bytes: 1048576
    rate_limit: {requests_per_minute: 120, burst: 60}
    allowed_headers: [X-Fengchao-Webhook-Token, Idempotency-Key]
  ```
  宿主在边缘强制执行 `public:route` 授权、插件启用态、路径/方法校验、1 MiB 请求体上限（413）、按插件+路由+客户端 IP 的 120 rpm / burst 60 限流（429）、敏感/内部头剥离与白名单头透传；转发到插件 UDS `/_public/fengchao_webhook` 时覆写 `X-MP-Public-Route: true`、`X-MP-Client-IP`、`X-MP-Plugin-ID`。插件在 `ServePublicHTTP` 中再做上游的 token/instance/账号绑定/事件/幂等/限流校验。
- **公开 URL**：`https://<webhook_public_url>/api/v1/plugin/public/FengchaoSignin/fengchao_webhook?instance=<uuid>#token=<hmac>`。路径前缀优先使用 `GetHostCapabilities().PublicRoutePrefix`，缺省回退 SDK 常量 `/api/v1/plugin/public/`（等价于 `Manifest.PublicRouteURLPath("/fengchao_webhook")`）。
- **能力与授权探测**：`syncNotificationWebhook` 每次注册/验证前调用 `GetHostCapabilities`，同时检查 `HasFeature(pluginsdk.HostFeaturePublicRoutes)` 与 `HasGrantedPermission(pluginsdk.PermPublicRoute)`；两者缺一都不向论坛注册，并写入可读原因 + 6 小时节流失败提醒。宿主授权变更即时生效但不向插件推送；插件不轮询，只在 webhook 配置/URL/事件变化、插件 Init/配置保存、`webhook_test_now` 时重新探测。gating 失败会清除 `webhook_verified_fingerprint`（持久化）并保留 `webhook_registered` 语义；授权恢复后上述下一次触发会因 `webhookVerificationPending` 重新执行候选测试/启用并恢复状态。`enabled=false` 时宿主按插件启用态拒绝公开路由（403）；该组合下候选测试/回调会被宿主门控，但不会影响 `webhook_enabled=false` 时向论坛关闭 webhook 的流程。
- **动作入口排障**：`/fengchao_webhook` 动作与 `/_proxy/fengchao_webhook` 代理继续保留。动作网关只透传白名单请求头（`If-Match`、`X-Config-Revision`、`If-None-Match`、`Accept`），因此动作入口额外支持管理员 query `token`、`idempotency_key`；token 可能进入 URL/访问日志，仅排障用。公开入口只认 `X-Fengchao-Webhook-Token` 头，不接受 query token。
- **manifest 权限**（9 项）：`kv:read`、`kv:write`、`config:read`、`config:write`、`notify:send`、`net:fetch`、`site:userdata:read`、`public:route`、`ui:esm`。
  - `site:userdata:read`：站点用户统计独立只读权限（不由 `site:read` 隐式包含），PT 人生快照同步必需。
  - `public:route`：高危权限，默认不授予；仅用于开放上述公开回调路由。
- 不再申请 `site:read`：v1.0.17 快照只通过 `site:userdata:read` 读取，插件不再调用 `ListSites`，按最小权限原则移除。
  - `net:fetch`：全部论坛 API 请求经宿主 NetFetch。
- iframe 通过 Bridge 的 `fetch('/api/v1/plugin/proxy/FengchaoSignin/...')` 访问 `/state`、`/config`；`http_proxy` 已声明 `enabled: true`（`max_body_mb: 4`、`max_concurrency: 4`）。

## 定时任务与重试

宿主 v1.0.17 的插件 Cron 仍坚持**单一标准 5 段 Vixie 语义**（`dow` 0/7=周日、1=周一；DOM+DOW 同时受限时取 OR），不引入 APScheduler 兼容模式或结构化 Trigger。宿主本次已补齐：

- 大小写不敏感英文名称 `jan..dec` / `sun..sat`（含范围，如 `sat-sun`、`fri-sun`）；
- 严格步长与名称/数字混用校验，并提供 `pluginsdk.ValidateCronExpr`；
- 非法/空表达式不再静默跳过：静态清单与 `/_internal/init` 明确报错并带 `job_id`，心跳与 tick 兜底拒绝覆写并记录去重告警。

上游使用 APScheduler 3.x `CronTrigger.from_crontab`（数字星期 0=周一、DOM/DOW AND、日字段支持 `last`），与宿主语义不同。本插件的适配方式是：

1. 配置按 APScheduler 3.x 语义校验/保存（`cron.go` 的 `parseAPSCron`）；空值/非法值按上游 `_safe_cron` 回退默认并告警；
2. `cronJobs()` 生成宿主可执行的纯数字 Vixie **超集**表达式：名称转数字；APS 星期 0=周一…6=周日 映射为宿主 1=周一…6=周六、0=周日；`last` 放宽为 28-31；DOM 与 DOW 同时受限时宿主只按 DOM 候选日触发且 DOW 写 `*`；结果只含数字、`*`、逗号与空格，测试用 `pluginsdk.ValidateCronExpr` 断言可被宿主严格校验；
3. 宿主按该表达式触发 `/_internal/cron/{jobID}` → `OnCron` 后，插件按当前配置的 APScheduler 匹配器判断**当前分钟**是否真正命中（使用 `p.loc`，忽略秒）；不命中只记录日志并跳过，命中才安排随机错峰；
4. 动作入口 `/fengchao_signin_cron`、`/fengchao_info_update_cron` 是管理员手动触发，绕过第 3 步的到期检查（仍检查启用态/同步开关并安排错峰；若插件禁用、独立同步任务关闭或已有 pending 错峰任务，则不安排并返回 `success:false` 与原因，不再返回“已安排”）。

宿主超集表达式可能比实际计划多触发（例如 `last` 在每月 28-31 日、DOM/DOW 双受限时在 DOM 候选日），多出的触发由插件过滤，不会漏掉 APScheduler 会触发的时刻。插件发给宿主的表达式始终是纯数字合法表达式，因此不会触发宿主 v1.0.17 的 Init/心跳非法表达式错误；宿主 Cron 本身不提供 jitter，随机错峰与一次性即时任务均由插件内调度器完成。

| Job ID | 默认 Cron | 动作 | 说明 |
| --- | --- | --- | --- |
| `fengchao_signin_cron` | `30 8 * * *`（跟随 `cron`；空值/非法值回退默认） | `/fengchao_signin_cron` | 签到；宿主按超集表达式触发，插件过滤后 0–30 分钟随机错峰 |
| `fengchao_info_update_cron` | `0 3 * * *`（跟随 `timed_update_cron`，需 `timed_update_enabled`；空值/非法值回退默认） | `/fengchao_info_update_cron` | PT 人生快照同步；宿主按超集表达式触发，插件过滤后 0–2 小时随机错峰 |

进程内延迟任务（与上游 APScheduler 内存任务语义对应）：

| 任务 | 触发 | 延迟/节奏 |
| --- | --- | --- |
| 立即任务（签到/同步串行） | 保存配置时 `onlyonce` / `update_info_now` | 3 秒后执行；两者同时开启时先同步、再签到 |
| 强制刷新信息 | 保存配置时 `force_refresh` | 3 秒后执行 |
| 论坛通知配置同步 | `webhook_enabled` 变化、待验证、待关闭、`webhook_test_now` | 5 秒后执行 |
| 签到重试 | 签到失败且未超过 `retry_count` | 距下次 `retry_interval` 小时；每次签到成功/新一轮触发清零 |
| PT 同步重试 | 定时同步失败且未超过 `timed_update_retry_count` | 距下次 `timed_update_retry_interval` 小时；成功清零 |
| 站点统计未就绪重试 | 宿主返回 `ready=false` / 空 `Items` / 读取失败（非权限错误） | 30 / 90 / 180 秒 |
| 签到/同步错峰 | 宿主 Cron 触发 | 0–30 分钟 / 0–2 小时 |

说明：

- 同一 ID 的延迟任务重复安排时覆盖旧任务（与上游 `replace_existing=True` 一致）；重复触发的错峰任务尚未执行时会跳过并记录日志。
- 这些任务保存在插件进程内存中，插件重载/进程退出会丢失（与上游 APScheduler 内存任务一致）；重启后的新 Cron 触发会重新建立。
- 时间按插件运行时 `TZ` 环境变量（缺失时用系统本地时区）计算；宿主 Cron 的分钟判断使用宿主进程本地时区，因此宿主与插件应保持同一运行时区，否则宿主触发分钟/小时/日期可能与插件过滤使用的 `p.loc` 不一致，造成漏触发。
- Cron 语义为 APScheduler 3.x：数字星期 0=周一、1=周二 … 6=周日（7 非法；例如 `0 8 * * 1` 是周二、`0 8 * * 1-5` 是周二至周六、`0 8 1 * 0` 是“1 日且周一”）；DOM 与 DOW 同时受限时为 AND；日字段支持 `last`（可与数字子表达式逗号并列，如 `last,15`）；月/周名称大小写不敏感、不可与数字混用、不支持步长（`jan/2`、`mon-fri/2` 非法）；`*`/`*/step` 的 step 必须 >0 且不超过字段跨度（分钟 59、小时 23、日 30、月 11、周 6）；范围步长满足 `step <= (last 或 MAX) - first`。`from_crontab` 按空白切 5 段，因此不支持带空格的 `1st mon` 等位置表达式。
- `logPlan` 的“下次”按 APScheduler 语义计算，而不是宿主超集表达式的下一次触发时间；宿主超集可能多触发的日子会被 `OnCron` 跳过。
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

### 通知分类（宿主 v1.0.17 / #535）

- 本插件发送的 `MType` 中文值保持不变：`站点`。所有结果通知、资格变化通知与论坛通知投递均使用「站点」分类。
- 宿主 v1.0.17 前端通知场景新增「插件」（默认 `admin`；旧配置未包含「插件」时自动继承「系统」）；后端对 V3 的 9 项分类归一化：`插件`、`智能体`、`手动处理` 未显式配置时统一回退「系统」；`其它`/`Other` 归一为「系统」；全局或渠道 `off` 仍硬拦截（Fail-Closed）。不再存在“默认 `Plugin` 消息被静默丢弃”的问题。
- 前端仍保持精简，不新增独立的「智能体」「手动处理」开关；这两类在未显式配置时继承「系统」策略。
- 本插件不发送「插件/智能体/手动处理」分类，上述归一化不改变本插件行为；「站点」的默认全局范围仍为 `admin`（仅管理员），全局关闭「站点」或渠道开关未包含「站点」（渠道开关为空表示接收全部分类）时仍会拦截。如需转发类渠道接收，请在宿主通知设置中调整「站点」范围与渠道开关。
- 与 V3 通知基类的差异：上游 `_PluginBase.post_message` 会为无 `link` 通知默认填入 MoviePilot 插件页链接并注入插件图标，且非 strict 投递经消息队列异步入队；Neo 宿主 `notify/send` 为同步发送、无默认 link/icon，且不暴露 MP 公网基址。因此本插件的结果/失败/资格类通知不带默认插件页链接/图标，慢渠道会拖慢签到/同步动作；公开回调另受宿主 15 秒单次转发超时（详见「已知差异与限制」#16）。

### 论坛通知事件标题与正文

| 事件 | 标题 | 正文要点 |
| --- | --- | --- |
| `integration.webhook.test` | `✅ 蜂巢论坛通知已连通` | 验证时间；点击卡片前往蜂巢论坛 |
| `system.notification.created` | `🔔 蜂巢论坛 · 系统通知` | 标题、正文、通知时间；跳转论坛通知详情 |
| `reply.notification.created` | `💬 蜂巢论坛 · 新回复` | 回复标题、内容、回复时间；跳转完整讨论 |
| `private.message.created` | `✉️ 蜂巢论坛 · 新私信` | 发送者、内容、时间；跳转私信 |

- 通知正文执行与上游一致的文本清洗（去控制字符、截断长度、保留换行），链接经同域/协议校验后回退到论坛通知中心；卡片使用上游配图、分类「站点」并强制纯文本正文（`ForcePlain: true`）。
- 论坛通知失败提醒：同一原因的指纹 6 小时内只提醒一次，并对派生 token 做脱敏。公开回调不可用（宿主缺能力位 / 管理员未授予 `public:route` / 能力探测失败）同样按此策略提醒。
- 公开回调的限流为两层：宿主边缘按 `插件+路由+客户端 IP` 的 120 次/分钟、burst 60，加上插件内上游的 60 秒 120 次全局窗口；更严格的一层先拒绝（429）。

## 数据页（`get_page()` 复刻）

数据页展示内容与上游一致：

- 身份卡：头像/占位图标、昵称、`@username`、论坛等级、VIP、积分、帖子/评论/获赞/收藏/关注等统计、注册与最近登录时间、连续签到、上次同步
- 六维能力画像：按 `radar` 数据生成 SVG 雷达图（data URI，不依赖外链图片）；无数据时显示上游占位文案
- 论坛数据统计六项：积分、帖子、评论、获赞、收藏、关注
- 勋章：按分类分组，按上游顺序排列并支持 3 列自适应
- 签到日历：当月按周排列，叠加本地历史与论坛 `recentCheckIns`（论坛记录优先覆盖本地记录），支持补签标识、奖励与今日高亮，附状态图例与数据更新时间
- PT 人生区：站点数、上传/下载、分享率、做种、做种体积、最近同步时间等
- 签到记录表：按日期倒序，最多最近 90 行；列与空状态、状态 chip 配色按上游
- 空状态：无任何签到记录时在主卡后显示 `暂无签到记录` 提示；首次连接前（含论坛返回 `account: {}` 空对象）各区块显示上游占位文案

窄屏（`max-width: 959px`）下为上游雷达图所在的绝对定位容器补充了 `min-height: 240px`，避免容器在窄栏中塌陷；仅容器层 CSS 兜底，未改动组件树与数据内容。

## 界面结构

- 上游 V3 中配置页与数据页是两个独立弹窗（`PluginConfigDialog.vue`、`PluginDataDialog.vue`）；Neo 插件详情页只提供一个 hybrid iframe，因此用「配置」「数据」两个页签承载这两个弹窗的内容，**默认展示「配置」**。
- 页签是相对上游唯一新增的容器；未增加页头、额外功能卡片，也未重排字段或替换组件树。
- **配置页**：完整复刻 `get_form()`——顶部 Logo Hero（本地 `ui/logo.png`、「前往论坛」按钮）、「基础设置」「API 接入」「论坛通知」三个 VCard 分区、三个 VExpansionPanel（定时任务 / 重试与记录 / 行为）；字段顺序、label、placeholder、hint、min/max、md 栅格、VSwitch/VTextField 属性、信息卡文案均与上游一致。
- 由于单 iframe 承载，配置页底部提供 V3 弹窗等价的操作按钮：「查看数据」与「保存」；保存后重新拉取 `/state`，若触发了 `onlyonce`/`update_info_now`/`force_refresh` 会自动切到数据页并在 4/9/16 秒后刷新；再次点击当前页签也会刷新。
- **数据页**：完整复刻 `get_page()` 组件树，无额外操作栏。
- **渲染方式**：`ui/index.html` 内置最小 Vuetify 语义渲染器，按后端返回的组件树渲染 VCard/VForm/VRow/VCol/VTextField/VSwitch/VExpansionPanels/VTable/VChip/VAlert 等；样式复刻 Vuetify 3 的栅格、卡片、chip、按钮、输入框、开关、折叠面板、表格与提示样式。
- **主题**：接入宿主 Bridge 推送的 `tokens` / `getTheme`，把宿主 `--bg-surface`、`--fg-primary`、`--fg-secondary`、`--accent-primary`、`--status-*` 等映射为 Vuetify 主题变量；无主题消息时使用 V3 默认调色板；布局高度接入 `--mp-panel-available-height`。
- **Bridge**：自动协商 v2/v1——URL hash 含 `mp_bridge_nonce` 时使用 `version: 2`、`nonce` 与 `MessageChannel` 专属端口，`pagehide` 发送 `unload`；无 nonce 时保持 `version: 1` + `window.postMessage`；`resize` 持续上报，处理 `theme`、`refresh` 消息。
- **无外链静态资源**：无外链脚本、样式、字体；41 个 MDI 图标路径内联（来自 `@mdi/svg` 7.4.47）。上游使用的 `mdi-coins` 在该图标集版本中不存在，页面用语义相近的 `cash-multiple` 兜底，其余图标名保持上游不变。
- **外链按钮**：宿主社区 iframe 使用 `sandbox="allow-scripts allow-forms"`（无 `allow-popups`），「前往论坛」等 `target=_blank` 按钮无法直接打开新窗口；点击时先尝试 `window.open`，被拦截则弹出包含完整 URL 的提示，供手动访问。
- **约束**：不使用 `window.confirm` / `window.alert`，不使用 `localStorage` / `sessionStorage`；不发起非宿主允许的导航。
- 头像与勋章图片若论坛返回远程 URL，会由 iframe 按 URL 加载（属于用户内容）；配置页 Logo 已本地化，不依赖外链。

## 宿主能力接入（v1.0.17）

宿主 Issue **#531**、**#532**、**#539**、**#553** 均已解决并随 v1.0.17 提供；本节说明插件如何消费这些能力。历史审计与缺口背景见 `_port-upstream/fengchao_host_gaps.md`（其中记录的旧缺口已被本版本移除）。

### #531 站点用户统计（`site:userdata:read`）

- 上游 `_get_site_statistics()`（L2512–2541）读取 `SiteOper().get_userdata()` 与 `SitesHelper().get_indexers()`（不按 `is_active` 过滤；V3 `site.py` 自行处理启用态），按 `{updated_day}_{name}` 去重、`updated_day` 倒序取每个受管站点最新一条；`__api_push_stats()`（L991–1012）跳过无名/错误行，投影 `name / domain / mpSiteId / siteUserId / username / userLevel / upload / download / bonus / seeding / seedingSize / joinAt`（`domain` 取 indexer `url`、`mpSiteId` 取 indexer `id`），最多 200 条后 `PUT` 快照。
- 宿主 v1.0.17 提供：
  - 能力位 `site.userdata.v1`；`HostClient.ListSiteUserData(ctx) (*pluginsdk.SiteUserDataResponse, error)`；端点 `GET /host/v1/sites/user-data`；独立只读权限 `site:userdata:read`（未声明/未授权返回 `ErrForbidden`）。
  - `SiteUserDataResponse{Ready bool, Items []SiteUserDataItem}`；空数据 `200 + ready:false, items:[]`；每个 `SiteUserDataItem` 为 19 项强类型脱敏投影（`SiteID/Name/Domain/SiteUserID/Username/UserLevel/JoinAt/Bonus/Upload/Download/Ratio/Seeding/SeedingSize/Leeching/LeechingSize/MessageUnread/UpdatedDay/UpdatedTime/UpdatedAt`）。
  - 宿主只返回**当前受管站点**按 `site_id` 去重后的**最新有效快照**（已过滤失败行与未受管站点），**不返回 indexer `url`**，`Domain` 为规范化域名。
- 本插件行为：
  - `getSiteStatistics` 直接调用 `hostAPI.ListSiteUserData`（`*pluginsdk.HostClient` 天然实现）；`apiPushStats` 用强类型字段组装快照，不再调用 `ListSites`、不按 `SiteSummary.Enabled` 过滤、不再自行做 `err_msg/auth_failed` 过滤或按日去重。
  - 字段映射：`name`/`domain`（宿主 `Domain`，trim）/`mpSiteId`（`SiteID` 十进制字符串，`<=0` 为空）/`siteUserId`（`SiteUserID`）/`username`/`userLevel`/`upload`/`download`/`seeding`/`seedingSize`（负值归一为 0）/`bonus`（按上游 `_safe_bonus`：非负有限数字字符串、最多 4 位小数；NaN/Inf/负数/超精度 → `"0"`；`float64` 整数按 `str(float)` 保留 `.0`，如 `5.0`）/`joinAt`。
  - 排序与上限：按 `updated_day` 倒序、同一日 `SiteID` 升序稳定排序，再取前 200 条；空缺 `updated_day` 排最后。
  - `ready=false`、`Items` 为空、读取失败（非 `ErrForbidden`）→ `statsNotReadyError`，沿用上游 30/90/180 秒本地重试（本地阶段不发失败通知、不增加同步重试计数；耗尽后才按同步失败处理）。
  - 宿主返回 `ErrForbidden` → `siteUserDataForbiddenError`（明确提示 `site:userdata:read` 未授权），**不当作本地未就绪重试**；不请求论坛、不上传空快照；定时触发仍按 `timed_update_retry_count` / `timed_update_retry_interval` 重试并发送 `【❌ 蜂巢信息定时更新失败】`（原因包含授权提示），`/fengchao_sync` 返回明确错误。
  - 签到成功不因快照失败而重试；成功通知中显示 `📊 PT 同步：本次失败，将由独立同步任务重试`（与上游一致）。
  - 已知差异：`domain` 值取宿主规范化 `Domain`，上游取 indexer `url`（宿主不提供该字段）；排序在 `updated_day` 相同时使用 `SiteID` 升序（上游稳定排序保留原始记录顺序）。
- 代码位置：`ptlife.go`（`getSiteStatistics`、`apiPushStats`、`pushStatsWithRetries`、`syncPTLife`、`scheduleLocalStatsRetry`）、`plugin.go`（`hostAPI` 含 `ListSiteUserData`）、`api.go`（`statsNotReadyError`）。

### #532 公开 Webhook 回调（`public:route`）

- 上游 `get_api()`（L1688–1704）注册 `POST /fengchao_webhook` 且 `allow_anonymous: True`；`_sync_notification_webhook()`（L1327–1456）把 `https://<MP 公网地址>/api/v1/plugin/FengchaoSignin/fengchao_webhook?instance=...#token=...` 注册到论坛，候选地址先经 `POST /notification-webhook` 端到端测试再 `PUT` 启用；`_verify_webhook_access()`（L1457–1472）校验 `instance` 与 64 位 `X-Fengchao-Webhook-Token` 头；`receive_forum_webhook()`（L1568–1614）实现限流、账号绑定、幂等与投递。
- 宿主 v1.0.17 提供：
  - Manifest `http_proxy.public_routes`（精确路径、方法、`max_body_bytes`、`rate_limit`、`allowed_headers`）与高危权限 `public:route`；默认关闭，需管理员显式授予并支持实时撤销。
  - 公网入口 `/api/v1/plugin/public/{id}{path}`，转发到插件 UDS `/_public{path}`（SDK 去掉 `/_public` 后调用 `PublicRoutePlugin.ServePublicHTTP`）；完整保留 query 与白名单头，强制剥离敏感/内部头并覆写 `X-MP-Public-Route` / `X-MP-Client-IP` / `X-MP-Plugin-ID`；请求体 413、边缘限流 429。
  - `HostCapabilitiesResponse.PublicRoutePrefix`（`/api/v1/plugin/public/`）与 `Manifest.PublicRouteURLPath`；能力位 `plugin.public_routes.v1`。
- 本插件行为：
  - `ServePublicHTTP(w, r)`（实现 `pluginsdk.PublicRoutePlugin`）：只接受 `/fengchao_webhook` 的 `POST`；从 query 读取 `instance`，从请求头读取 `X-Fengchao-Webhook-Token`、`Idempotency-Key`，读取原始 body（上限 1 MiB，与 manifest 一致）；交给 `handleForumWebhook`，用 `writeWebhookResponse` 输出同状态码/JSON。**不接受 query token** 作为公开回调鉴权（动作入口的 query 回退仅保留给管理员排障）。
  - 回调 URL：`webhookCallbackPath` 用 `GetHostCapabilities().PublicRoutePrefix`（缺省 `pluginsdk.PublicRoutePathPrefix`）拼接 `/FengchaoSignin/fengchao_webhook`，生成 `/api/v1/plugin/public/FengchaoSignin/fengchao_webhook`；`buildNotificationWebhookURL` 输出该完整路径；注册指纹包含新 URL。
  - 能力/授权门控：`probeWebhookPublicRoute` 检查 `HasFeature(HostFeaturePublicRoutes)` 与 `HasGrantedPermission(PermPublicRoute)`；`syncNotificationWebhook` 区分：
    - 能力探测失败 → 状态 `enabled:false, requestedEnabled:true, error:"无法读取宿主能力状态，无法确认公开回调路由与授权：..."`；
    - 宿主未宣告 `plugin.public_routes.v1`（v1.0.17 不应出现）→ 错误明确提示需 Neo ≥ 1.0.17，不向论坛注册；
    - 管理员未授予 `public:route` → 错误明确提示“请授予 public:route 后重新保存配置”，不向论坛注册；
    - 以上均写 `webhook_status.error`、记录告警并发送一次 `【⚠️ 蜂巢论坛通知连接失败】`；同一原因 6 小时内节流。
  - 关闭流程不要求公开路由：`webhook_enabled=false` 且配置同步被触发时（包括此前注册成功后关闭，或 `webhook_test_now=true` 触发的同步），只要已配置 API Key，插件仍会 `PUT` 关闭论坛通知并清理本地登记；因此**即使从未注册成功，`webhook_test_now=true` 且禁用时也可能发出关闭请求**。关闭分支不会清除 `webhook_forum_user_id`（上游同样保留）。
  - 未启用/未注册时：公开入口仍按上游协议返回 503/403/422 等；`webhook_status` 写入可读原因；不伪造“已启用”状态。
  - 接收契约：成功响应 `{"success": true, "message": "...", "data": null}`（对齐上游 `schemas.Response`）；`Idempotency-Key` 超过 300 字符（按 Unicode 字符计数）返回 422；请求体在第一个 JSON 对象后有多余内容返回 422；不支持的 event/缺少事件 ID 返回 422；账号绑定不一致返回 403；未启用/未完成配置返回 503；限流返回 429；通知投递失败返回 500 且不写入幂等记录（论坛可重试）。校验顺序对齐 FastAPI：依赖参数 `instance`/`token` 长度（422）→ 启用态/密钥（503）→ token/instance 鉴权（401）→ `Idempotency-Key` 长度（422）→ 请求体（422）。错误响应沿用 FastAPI 风格 `{"detail": "..."}`，但为简化文案（非 FastAPI 校验错误数组）；`message` 不做上游的请求语言本地化（已知差异）。
  - 管理员排障入口：`/api/v1/plugin/proxy/FengchaoSignin/fengchao_webhook`（读取真实请求头）与动作 `/fengchao_webhook`（query token/idempotency 回退）继续保留；公开入口与动作入口共用同一 `handleForumWebhook`。
- 代码位置：`webhook.go`（`probeWebhookPublicRoute`、`webhookCallbackPath`、`webhookPublicAvailable`、`webhookRouteUnavailable`、`ServePublicHTTP`、`syncNotificationWebhook`、`handleForumWebhook`、`renderForumWebhook` 等）、`plugin.go`（`webhookRoutePath`、`builtinManifest` 公开路由声明）、`manifest.yaml`、`actions.go`（action 与 proxy 入口）。

### #539 NetFetch 传输

- 宿主 v1.0.17 NetFetch 扩展：支持 `PUT`（`net.fetch.put.v1`）、请求级 `follow_redirects:false`（`net.fetch.no_redirect.v1`）、响应头白名单新增 `X-Request-Id`、`X-Trace-Id`、`CF-Ray`（`net.fetch.response_headers.v1`）；仍为单次超时（宿主默认 18s、上限 30s），不拆分连接/读取。
- 本插件行为：
  - 所有论坛 API 请求（GET/POST/PUT）统一走 `doAPITransport -> doNetFetch -> host.NetFetch`；每次请求显式设置 `FollowRedirects=false`（对应上游 `allow_redirects=False`）与 `TimeoutSeconds=20`，并透传 `UseProxy`（`use_proxy` 对 PUT 也生效）。
  - 已移除插件直连 HTTP 客户端（`directClient` / `newDirectHTTPClient` / `doDirectRequest`）、PUT 直连回退、代理回退告警与相关常量；宿主 NetFetch 返回的错误直接按传输错误分类（权限/策略拒绝、超时、连接失败），不再尝试直连。
  - 3xx 由宿主直接返回（不跟随），插件按上游语义作为最终响应处理：非 JSON 的 3xx 走非 JSON 错误并按 GET/PUT 可重试策略重试，JSON 的 3xx 直接解析。
  - 非 JSON 错误保留请求标识解析：`X-Request-Id` > `X-Trace-Id` > `CF-Ray`，均缺失显示「无」；`Retry-After` 继续驱动重试退避；请求头、幂等键、Request-Id 重放语义不变。
  - 超时错误文案改为：`等待蜂巢论坛响应超时（实际 X 秒；宿主 NetFetch 单次超时 20 秒，未拆分建连/读取超时，可能被本机代理或网络提前中断）`；不再出现“建连上限 8 秒/插件直连”等旧文案。
  - 已知限制：上游 `requests` 的 8 秒建连 / 20 秒读取被合并为宿主单次 20 秒（宿主上限 30 秒）；`ConnectTimeout` 与 `ReadTimeout` 不再区分文案；NetFetch 响应头仍只返回安全白名单（含上述诊断头与 `Retry-After`、`Content-Type`、`ETag`、`Last-Modified`），其它响应头不可见；响应体上限由宿主控制（8 MiB）。
- 代码位置：`api.go`（`doAPITransport`、`doNetFetch`、`apiNonJSONError`、`forumRequest`）、`plugin.go`（`hostAPI.NetFetch`）、`api_test.go`。

### #553 Cron

见「定时任务与重试」：宿主仍只提供单一 Vixie 语义，插件保留 APScheduler 解析/校验/匹配 + 纯数字 Vixie 超集表达式 + `OnCron` 过滤；宿主 v1.0.17 已补齐名称、严格校验、`pluginsdk.ValidateCronExpr` 与错误可见性，插件生成的宿主表达式均通过严格校验，不再依赖“宿主静默跳过”的旧行为。

## 与上游代码对应

| 上游位置 | 上游内容 | 本插件实现 |
| --- | --- | --- |
| L40–47、L59–65、L68–111 | API 基址/超时/可重试状态/重试退避/配置安全归一化/Cron | `api.go`、`config.go`、`cron.go`、`util.go` |
| L114–126、L275–475 | APScheduler jitter 调度、`init_plugin` 生效逻辑、立即任务、Webhook 同步调度、计划日志 | `plugin.go`（`OnCron` / `triggerCronManually`、`cronJobs`）、`state.go`（`activateConfig`）、`scheduler.go`；Cron 解析/过滤见 `cron.go` |
| L476–505 | `get_config_dict`（一次性开关复位） | `config.go`（`ToMap`）、`state.go` |
| L506–680 | 通知、签到/同步重试与失败通知、本地统计重试 | `signin.go`、`ptlife.go`、`state.go` |
| L681–701 | 代理选择 | `api.go`（NetFetch `UseProxy`；`FollowRedirects=false`） |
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
| L2512–2541 | `_get_site_statistics()` | `ptlife.go`（`getSiteStatistics`，宿主强类型 `ListSiteUserData`） |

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
├── plugin.go          插件生命周期、宿主能力接口 hostAPI、Cron/错峰、KV 键
├── config.go          配置结构、默认值、解析与校验
├── cron.go            APScheduler 3.x 兼容 Cron 解析/校验/匹配、宿主数字超集表达式与下次触发计算
├── util.go            Python 语义辅助（truthy/int/格式化/时间/文本清洗/bonus）
├── api.go             论坛 API 客户端（请求头、重试、错误分类、NetFetch 传输）
├── scheduler.go       进程内延迟任务调度器
├── state.go           KV 状态、配置生效、实例/Key 轮换、历史工具
├── signin.go          签到主流程、按需快照/状态刷新、通知、历史合并、签到重试
├── ptlife.go          PT 人生同步、站点用户统计投影、资格变化通知、同步重试
├── webhook.go         论坛通知注册、公开回调、鉴权、限流、幂等、渲染与投递
├── actions.go         动作接口、http_proxy 入口、状态组装
├── form.go            get_form() 组件树
├── page.go            get_page() 组件树（含雷达 SVG 与日历）
├── ui/
│   ├── index.html     配置/数据两页签、最小 Vuetify 渲染器、Bridge v2/v1
│   └── logo.png       本地上游横版 Logo
├── icon.png           插件图标
├── fengchaosignin     Linux amd64 二进制（构建产物）
└── README.md
```

测试文件：`api_test.go`、`config_test.go`、`cron_test.go`、`form_test.go`、`manifest_ui_test.go`、`page_test.go`、`plugin_test.go`、`ptlife_test.go`、`reason_test.go`、`signin_test.go`、`testutil_test.go`、`util_test.go`、`webhook_test.go`。

## 构建与测试

在插件目录执行（Go 1.27；模块依赖 vendored `pluginsdk v1.0.17`）：

```bash
cd plugins/fengchao-signin
gofmt -l .                                  # 应无输出
go vet -mod=mod ./...
go test -mod=mod -count=1 -timeout=300s ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=mod -trimpath -ldflags "-s -w" -o fengchaosignin .
```

v1.1.3（本轮审计修复；宿主 main 94a9913 预适配）验证结果（工作区 `.toolchain/go1.27.5`，`CGO_ENABLED=0`）：

- `gofmt -l .`：无输出（全部源码/测试已格式化）
- `go vet -mod=mod ./...`：通过（退出码 0）
- `go test -mod=mod -count=1 -timeout=300s -v ./...`：**124 个顶层测试函数（含子用例共 162 项）全部 PASS，0 FAIL，0 SKIP**
- Linux amd64 `fengchaosignin`、`fengchao-signin-linux-amd64.tar.gz` 与 `registry.json` 由 Lead 统一重建/更新；插件版本 `1.1.3`、`min_core_version` `1.0.17`。
- 测试覆盖：配置默认值/截断/回退、APScheduler 3.x Cron 校验/匹配（数字星期、DOM/DOW AND、`last`、名称/步长边界）、宿主数字超集表达式与逐分钟超集断言、`pluginsdk.ValidateCronExpr` 严格校验、OnCron 到期过滤与手动动作绕过、API 请求头/重试/Retry-After/非 JSON 错误/诊断响应头优先级/NetFetch PUT 与 `FollowRedirects=false`/3xx 直接处理/超时上限/无直连回退、API base 日志脱敏、签到成功/已签到/失败重试/重试耗尽/无 Key、历史合并与清理、PT 同步（强类型站点字段映射/排序/200 条/bonus 边界/`ready=false` 与空 Items/`ErrForbidden` 授权错误/未就绪 30-90-180 秒重试/成功通知与批号复用）、`/fengchao_sync` 首次与第二次 status 读取失败分支、资格变化与刷新通知、`cachedStatus` 深拷贝与并发读写、Webhook 鉴权/限流/幂等/渲染/能力与授权探测/无能力与无授权降级/6 小时节流/启用与关闭/成功体 `data:null`/`Idempotency-Key` 长度/尾随 JSON/投递失败 500/并发投递落盘顺序/公开回调 `ServePublicHTTP` 协议与 query token 拒绝、`formatReward` 的 Python 舍入与 `:g` 边界、表单与页面组件树（身份卡、雷达、勋章、日历、PT、表格、空状态、90 行限制）、UI 静态契约（两页签、默认配置、Bridge nonce、图标内联、无外链、无 confirm/alert/storage）、动作与代理路由、定时调度与一次性开关复位；二次审计修复覆盖 Python `str(float)`/大额 bonus、`action_routes`、空 `account`、公开授权撤销/恢复、尾随 JSON、手动 Cron 未安排文案、缓存数组截断顺序、超大浮点配置截断、onlyonce 宿主收敛第二次 Init 保留 pending 任务。

## 本轮更新（宿主 main 94a9913 / 下一版本）

- **iframe 首屏高度修复**：修复 Bridge v2 握手门禁下初始 `resize` 早于 `ready` 被宿主丢弃、随后被 2 秒同高度节流延迟到约 2–3 秒后才展开的问题（首屏只显示宿主默认高度）。现在高度上报函数在 `readySent` 前直接返回，`sendReadyToHost` 在 v2/窗口两条握手路径成功后均重置 `lastSentHeight`/`lastSentAt` 并立即用 `setTimeout` 补发真实高度；补 `ui_bridge_ready_test.go` 回归测试。
- **#563 Init reason**：`plugin.go:initWithHost` 消费 `req.Reason`。`config_convergence` 走 `applyConvergenceConfig`：只应用配置（内存 `cfg` + `active*` 运行态）、合并 `HostFeatures` 并返回准确 `CronJobs`；**不**调用 `GetHostCapabilities`、不 `loadKVState`、不消费 `onlyonce`/`update_info_now`/`force_refresh`/`webhook_test_now`、不取消/重排随机错峰任务、不 `saveKV`/`persistConfig`；收敛配置若含一次性开关则保持未消费并记录 WARN。其它非空 reason（`startup`/`user_save`/`reload`）与空 reason（v1.0.17）走原 `activateConfig` 逻辑；`reason==config_convergence` 不再依赖旧启发式（本插件原本就不会取消 `jobManualRun`，现有空 reason 收敛回归测试保留通过）。
- **#569 锁与 Init 时长审计**：
  - `Init` 仅持有 `configMu`（与 `saveConfigFromBody` 串行，保护配置保存/生效状态），不获取签到/推送长动作锁 `signinMu`/`pushMu`/`webhookLock`；`TestInitDoesNotWaitForLongActionLocks` 覆盖在途签到/推送持锁时 `config_convergence`/`user_save` Init 均快速返回。
  - 收敛 Init 已消除全部宿主桥 IO（`TestInitReasonConfigConvergenceSkipsIOAndKeepsPendingTask` 断言 KV 读/写、能力探测、配置回写均为 0 增量）。
  - 正常 Init 的 KV 落盘改为按变更写：实例 UUID 仅变化时 `saveKV`，API Key 指纹仅变化或存在遗留 prefix 时写入，避免重复 `saveKV`（`TestInitUnchangedConfigSkipsRedundantWrites`）。`loadKVState` 共享 8 秒上下文；`GetHostCapabilities` 2 秒；`saveKV`/`persistConfig` 各 8 秒；正常 UDS 路径为毫秒级，收敛路径无这些调用。
  - 残留边界：正常 `user_save`/启动 Init 仍会读取 KV 并探测能力，极端慢宿主下最坏耗时仍受上述超时约束（理论可超过 30 秒）；本轮不再压缩正常 Init 的读写语义，仅消除收敛与无变化写入。
- **#562/#568/#570 核对**：本插件不订阅 `download.added`、不调用 `/host/v1/transfer/history`、不订阅 `transfer.complete`、不调用 TMDB 元数据接口；无引用/无改动。
- **测试**：新增 `reason_test.go`（收敛跳过 IO 并保留 pending、收敛应用配置并返回准确 Cron、收敛不消费一次性开关、`user_save` 保留一次性消费语义、长动作持锁不阻塞 Init、未变化配置不重复落盘）；原有空 reason 收敛、`TestInitSchedulesOneShotTasksAndResetsFlags`、`TestHostConvergenceSecondInitKeepsPendingManualTask`、Key 轮换/实例解析等测试保持通过。
- **兼容性**：`min_core_version` 保持 `1.0.17`；旧宿主无 `Reason` 字段走原逻辑；无新增权限/依赖。

## 已知差异与限制

1. **插件版本号**：`1.1.3` 替代上游 `3.1.10` 出现在 `User-Agent`、`X-MoviePilot-Plugin-Version` 与快照 `pluginVersion`；其余语义不变。若论坛后续要求最低插件版本，需要调整版本后再验证。
2. **宿主版本字段**：`X-MoviePilot-Version` 与快照 `moviePilotVersion` 使用宿主 `CoreVersion`（当前 `1.0.17`），不再读取上游 `settings.VERSION_FLAG`。
3. **站点统计 `domain`、受管范围与失败行（#531）**：宿主 `SiteUserDataItem` 不提供 indexer `url`，快照 `domain` 使用宿主规范化 `Domain`，上游使用 indexer `url`；宿主 provider 只返回当前受管站点按 `site_id` 去重后的最新有效快照并已过滤失败行/未受管站点，插件不再调用 `ListSites`、不再按 `SiteSummary.Enabled` 过滤、不再自行按 `err_msg`/日期去重（上游 `get_indexers()` 也不按 `is_active` 过滤）。上游 `_get_site_statistics` 只按受管站点名称过滤、不显式过滤 `err_msg` 行，而宿主 provider 已过滤失败行并返回最新有效快照；本插件信任 provider，不重复过滤。`updated_day` 相同时按 `SiteID` 升序（上游稳定排序保留原始顺序）。`bonus` 依据宿主 `float64` 按 Python `str(float)` 语义格式化：`1e-4 <= |值| < 1e16` 使用定点（整数保留 `.0`、大额小数保留小数位），`>= 1e16` 或 `< 1e-4` 使用科学计数（如 `1e+16`、`1e-05`）；因此 `1234567.89`、`1000000.5` 可原样通过上游 `\d{1,34}(\.\d{1,4})?` 校验，而 `1e16`/`1e-05`/超过 4 位小数仍归为 `0`，与上游对 `Float` 列的行为一致。
4. **公开回调的权限与边缘限制（#532）**：需管理员授予高危权限 `public:route`；未授权时不会注册论坛回调。宿主边缘另加 `插件+路由+客户端 IP` 维度 120 次/分钟、burst 60 限流，并与插件内上游 60 秒 120 次全局窗口叠加；宿主强制 1 MiB 请求体上限并剥离未列入 `allowed_headers` 的请求头（含 Cookie/Authorization/X-MP-* 等）。公开 URL 使用 Neo 路径 `/api/v1/plugin/public/FengchaoSignin/fengchao_webhook`（上游为 `/api/v1/plugin/FengchaoSignin/fengchao_webhook`）。管理员撤销 `public:route` 后宿主立即拒绝公开回调；宿主授权变更不向插件推送，插件不轮询，仅在 webhook 配置/URL/事件变化、插件 Init/配置保存、`webhook_test_now` 时重新探测。gating 失败会清除 `webhook_verified_fingerprint` 并持久化，保留 `webhook_registered` 语义；授权恢复后上述下一次触发会重新执行候选测试/启用并恢复 `webhook_status`。`enabled=false`（插件总开关关闭）时宿主按启用态拒绝公开路由（403）；该组合下候选测试/回调会被宿主门控，但不会改变 `webhook_enabled=false` 时向论坛关闭 webhook 的流程。
5. **NetFetch 超时与响应头（#539）**：上游 `requests` 的 8 秒建连 / 20 秒读取合并为宿主单次 20 秒（宿主上限 30 秒），`ConnectTimeout`/`ReadTimeout` 不再区分文案；响应头仍只返回安全白名单（`Content-Type`、`ETag`、`Last-Modified`、`Retry-After`、`X-Request-Id`、`X-Trace-Id`、`CF-Ray`），其它响应头不可见；响应体上限由宿主控制（8 MiB）。`use_proxy` 现对 GET/POST/PUT 均生效。
6. **内存调度与停止**：jitter、立即任务、重试任务与本地统计重试均为插件进程内任务，插件重载/退出会丢失；与上游 APScheduler 内存任务等价，宿主重启后由新 Cron 触发重新建立。`Stop` 只取消定时器，不等待已启动的后台任务（上游 `shutdown()` 默认等待）；重载/停用瞬间正在进行的通知或历史写入可能丢失。后台任务另有 3–20 分钟预算，单次通知提交另有 15 秒超时上界（上游无对应总超时）；宿主 `notify/send` 为同步发送，公开回调另受宿主 15 秒转发超时，慢网络/慢渠道下 15 秒上界或动作 60 秒默认超时仍可能被触及（见 #16、#17）。
7. **`mp_push_interval`**：与上游一样保留在配置与表单中，但上游主链路并未用它计算调度；本插件忠实保留该现状。
8. **Cron 语义与宿主适配（#553）**：插件按 APScheduler 3.x `from_crontab` 校验/匹配，宿主只执行插件生成的纯数字 Vixie 超集表达式，`OnCron` 再按 APScheduler 语义过滤当前分钟；手动 Cron 动作绕过到期检查。具体差异：
   - 数字星期 0=周一 … 6=周日（7 非法），与宿主 Vixie 的 0=周日相反；`1-5` 在 APScheduler 中是周二至周六，`0` 是周一；
   - DOM 与 DOW 同时受限时是 AND（宿主为 OR）；`0 8 1 * 0` 仅在“1 日且周一”执行；
   - 日字段支持 `last`（宿主 Vixie 无此语义，超集表达式放宽为 28-31 后由插件过滤）；
   - 名称大小写不敏感、不可与数字混用、不支持步长；`*/step` 与范围步长按 APScheduler 上限校验；
   - 有意收紧：APScheduler 3.11.3 的月/周名称与 `last` 正则未锚定，`from_crontab` 实际会按前缀接受 `mon-5`（=mon）、`jan/2`（=jan）、`mon-fri/2`（=mon-fri）、`last/2`（=last）等；本插件按审计/任务约定将这些写法判为非法并回退默认，不复制该正则前缀行为；
   - `from_crontab` 按空白切 5 段，不支持带空格的 `1st mon` 等位置表达式；
   - 宿主 v1.0.17 明确保持单一标准 Vixie 语义并补齐名称/严格校验/错误可见性；插件仍按 APScheduler 语义转换/过滤，发送纯数字超集表达式并通过 `pluginsdk.ValidateCronExpr`；超集可能多触发，由 `OnCron` 过滤；`logPlan` 的“下次”按 APScheduler 语义计算；
   - 宿主 Cron 与插件必须使用同一运行时区（`TZ`），否则过滤可能漏触发。
9. **Webhook 接收契约**：成功体 `data:null`、`Idempotency-Key` >300 字符 422、尾随多余 JSON 422、投递失败 500 已与上游对齐；校验顺序对齐 FastAPI：`instance`/`token` 长度（422）→ 启用态/密钥（503）→ 鉴权（401）→ `Idempotency-Key` 长度（422）→ 请求体（422）。仍存在差异：`message` 不做上游的请求语言本地化；422 的 `detail` 为简化字符串而非 FastAPI 校验错误数组；动作入口仅支持 query token/idempotency 回退（token 可能进入 URL/访问日志，仅供排障）；公开入口不接受 query token；公开入口的 413/429 可能由宿主在进入插件前直接返回（响应格式为宿主统一错误体，而非 FastAPI `{"detail":...}`）。插件访问论坛 API 的响应 JSON 解码也拒绝首个 JSON 值后的尾随内容（与 `requests.Response.json()` 一致）。
10. **单 iframe 承载**：两个 V3 弹窗改为「配置/数据」页签，配置页底部提供「查看数据 / 保存」操作；这是为适应 Neo 单 iframe 的必要容器调整，未改动上游内容结构。
11. **外链弹窗**：宿主 iframe sandbox 无 `allow-popups`，外链按钮会退化为展示 URL 的提示；这属于宿主沙箱策略，不是配置项缺失。
12. **宿主通知投递范围**：论坛通知与结果通知使用宿主「站点」分类；「站点」默认全局范围仍为仅管理员（`admin`），若宿主通知策略仅向管理员投递，转发类渠道需要调整宿主通知范围/渠道开关（`插件/智能体/手动处理` 回退「系统」的规则不适用于「站点」）。
13. **无时区时间显示**：论坛 Webhook 事件的 `createdAt` 若不带时区，插件按原值展示（不换算）；上游 `_format_webhook_time` 会把无时区时间按系统本地时区解释后再转 `settings.TZ`。容器/宿主运行时区与 `settings.TZ` 一致时无实际差异；不一致时显示时间可能相差一个时区偏移。带时区时间（`Z`/`±HH:MM`）两端均正确换算。
14. **远程用户图片**：论坛返回的头像/勋章图片可能经外链加载；配置页 Logo 与图标均已本地化，无外链脚本/样式/字体。
15. **首次保存配置前的运行语义（F5）**：Neo 首次安装时宿主下发的配置为空 map，本插件按 `get_form()` 默认值运行（注册签到与同步任务、`history_days=30`、同步重试 1/2）；上游类默认值为 `_cron=None`、`_history_days=None`、`_timed_update_retry_count=0`、`_timed_update_retry_interval=0`，首次保存配置前不注册签到任务、不清理历史、同步失败不重试。该差异在首次保存配置后消失；如需严格对齐可在首次保存前使用上游类默认，当前保留 form 默认行为并在此说明。
16. **通知框架差异（F6）**：V3 `_PluginBase.post_message` 会为无 `link` 的通知默认填入 MP 插件页链接、注入插件图标，且非 strict 投递经消息队列异步入队立即返回；Neo 宿主 `notify/send` 为同步发送、不提供默认 link/icon 或 MP 公网基址，公开回调路由另有 15 秒单次转发超时。因此本插件的结果/失败/资格类通知不带默认插件页链接/图标，慢渠道会拖慢签到/同步动作，webhook 投递在慢渠道下可能超过 15 秒而返回 504（论坛可重试）。本轮仅文档披露，不改代码/上游默认逻辑；如需完全复刻，需宿主提供默认插件页链接/图标、MP 公网基址或异步通知/可配置公开路由超时。
17. **其他已知限制（M5/M7）**：`logPlan` 输出的“下次”是不含 jitter 的计划分钟（上游 APScheduler `next_run_time` 含随机错峰延迟）；宿主首次 `/_internal/init` 预算为 5 秒（main 94a9913 起运行期热更新/收敛 Init 固定 30 秒），而插件正常 Init 最多执行 15 次 KV 读取（共享 8 秒上限）+ capabilities 探测（2 秒）+ 条件性 KV 写入（8 秒/次，仅变化时）+ 可选 ConfigSave（8 秒）及 webhook 启用时的指纹探测，极慢存储/宿主下存在启动超时风险；正常 UDS 路径远低于预算。`config_convergence` 收敛 Init 不读取 KV、不探测能力、不落盘，不受该风险影响。

## 1.1.1 二次审计修复记录

- **F1**：`pyFloatStr` 按 Python `str(float)` 重写（`1e-4 <= |值| < 1e16` 定点、范围外科学计数、`-0.0`/NaN/Inf 对齐）；`safeBonus(1234567.89)=="1234567.89"`、`safeBonus(1000000.5)=="1000000.5"`，`1e16`/`1e-5`/超 4 位小数仍归 `0`；`formatReward`/`pyStr` 既有测试通过。
- **F3**：`manifest.yaml` 与 `builtinManifest()` 新增 `action_routes`：`/fengchao_test` 120s、`/fengchao_checkin` 600s、`/fengchao_sync` 600s（`min_role: admin`）；manifest/YAML 一致性与范围校验测试已补。
- **F4**：`notifyStatusTransition`、`cacheCheckinResult`、`identityRefreshDue`、`page` 均只把非空 `account` 当有效账号；`account:{}` 不再生成全零身份卡或抑制 `/me` 刷新；补 `/me`+`/status`、缓存、占位与 identityRefreshDue 测试。
- **F2**：gating 失败清除 `webhookVerifiedFingerprint` 并落盘、保留 `webhookRegistered`；授权恢复后同配置 Init/保存/`webhook_test_now` 可重新验证恢复；补“成功→撤销→失败→恢复→Init 恢复”测试。`enabled=false` 时仍不改变关闭 webhook 的流程。
- **M2**：`decodeAPIJSON` 拒绝首个 JSON 值后的尾随内容（`requests.Response.json()` 语义），补尾随对象/文本/空白测试。
- **M3**：缓存压缩先按原始数组截断（30/6/60/31）再过滤非对象，与上游 `[:N]` + `isinstance` 顺序一致。
- **M4**：手动 Cron 动作在插件禁用、独立同步任务关闭或已有 pending 错峰任务时返回 `success:false` 与未安排原因。
- **M6**：`pyInt` 对超大浮点钳制到 int64 边界，`safeConfigInt(1e300,...)` 截断到上限而非下限。
- **onlyonce 复核**：本插件 `activateConfig` 不取消 `jobManualRun`，宿主补发第二次 Init（同配置 `onlyonce=false`）不会取消已安排的一次性任务；已补 `TestHostConvergenceSecondInitKeepsPendingManualTask` 回归测试。iframe 保存语义不变。
- **M1**：`Idempotency-Key` 长度校验移至启用态/鉴权之后、请求体之前，对齐 FastAPI 依赖校验顺序。
- **M5/M7**：保留实现，限制见 #17。
- **宿主侧跟进**：本轮为订阅提醒/下载分类相关宿主问题提交 PR #559 评论与 #560-#563；本插件不调用 `SearchMedia`/`GetTMDB`/`GetDouban`，PR #559 对 FengchaoSignin 无直接影响；#563（Init 收敛重发）已在宿主 main 以 `InitRequest.Reason` 关闭，本轮插件改为消费 reason，空 reason 仍保留原收敛回归测试。

### 宿主桥契约联动审查补充（g6-signin）

- **NetFetch 能力位与错误分类**：`FollowRedirects=false` 改为按 `net.fetch.no_redirect.v1` 能力位门控（旧宿主无该位时省略字段回退默认跟随）；新增 `ErrUnsupportedCapability`（非重试 `host` 类并提示升级宿主）与 `ErrRateLimited`（宿主桥预检 429 限流，映射为可重试类并给出限流说明）分支；`UseProxy=true` 被本地 DNS/SSRF 策略 403 拦截时提示宿主本地 DNS 预解析原因。`Retry-After`、`x-request-id`、`x-trace-id`、`cf-ray` 均在宿主响应头白名单内，契约一致。
- **站点统计桥缺失不再误重试**：`ListSiteUserData` 依赖的 `site.userdata.v1` 能力位缺失（宿主未实现 `SiteUserDataProvider` 时该接口固定返回 HTTP 503「站点用户统计网关未配置」，而非 501），现提前返回专用 `siteUserDataUnsupportedError`（同时兜底 `ErrUnsupportedCapability` 与该 503 文案），不再误当“统计尚未加载”触发 30s/90s/180s 本地未就绪重试。
- **配置保存乐观锁与未知键保留**：`persistConfig`（含 `/config` 保存与一次性任务标志复位落盘）经 `saveConfigPreserving` 强制走最新宿主 `ConfigGetWithRevision` + `ConfigSaveIfMatch` CAS（412 冲突短退避最多重试 3 次），保留宿主配置中 `ToMap()` 未列出的扩展键并避免覆盖并发写入；冲突耗尽、ETag 缺失或读取失败直接返回错误，绝不回退无条件 `ConfigSave` 盲写。
- **iframe 表单细节**：`renderTextInput` 兼容后端 `form.go` 使用的 `prepend_inner_icon`（下划线）键名（此前 3 个输入框前置图标不显示），并为 `type=password`（`api_key`、`webhook_mp_api_key`）补充明文显示/隐藏眼睛切换按钮。
