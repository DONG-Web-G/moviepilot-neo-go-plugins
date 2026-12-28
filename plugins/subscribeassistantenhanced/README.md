# 订阅助手（增强版）（SubscribeAssistantEnhanced）

MoviePilot Neo binary 插件，版本 `0.9.25`。

Go 移植自 `InfinityPacer/MoviePilot-Plugins` V3 0.8.2（原作者 InfinityPacer），在 Neo SDK 上实现订阅全生命周期管理。

## 功能

- 多场景管理订阅：订阅待定、自动暂停、暂停低频补搜、无下载处理
- 下载超时 / Tracker 异常 / 手动删种与补搜、跳过近期删除
- 自动洗版与分集转全集
- 整理记录两阶段清理
- 完结守卫多信号引擎、站点集数探测、完成前观察
- 完成后增集自动纠错（按 TMDB 新增集数自动重建订阅）
- 识别增强，以及远程切换订阅状态
- 自定义通知类型：待定、暂停/恢复、无下载、洗版、下载异常、清理、完成前观察/纠错、识别增强、维护巡检
- 命令 `/subscribe_toggle <订阅ID或名称>` 切换订阅状态
- 事件与 hooks：订阅事件、下载事件、`message.action`、`plugin.action`、`plugin.data.reset`、`subscribe.completion_check`
- 定时任务：
  - `meta_check`（`0 */3 * * *`）元数据检查
  - `download`（`*/10 * * * *`）下载任务检查
  - `common_check`（`*/30 * * * *`）通用巡检
  - `best_version`（`0 15 * * *`）洗版订阅检查
  - `verify`（`0 */12 * * *`）自动纠错
- 配置界面：`ui.mode: hybrid`（`mount_protocol: iframe`），支持 `#history` 定位与宿主主题令牌

## 权限

`kv:read`、`kv:write`、`config:read`、`config:write`、`metadata:read`、`downloader:read`、`downloader:write`、`mediaserver:read`、`transfer:read`、`transfer:write`、`subscribe:read`、`subscribe:write`、`media:recognize`、`site:read`、`notify:send`、`storage:read`、`storage:delete`、`ui:esm`

## 动作接口

| 动作 | 说明 |
| --- | --- |
| `/summary` | 订阅概览 |
| `/state` | 状态查询 |
| `/run` | 执行一轮维护任务 |
| `/meta-check` | 元数据检查 |
| `/download-check` | 下载任务检查 |
| `/common-check` | 通用巡检 |
| `/best-version-check` | 洗版订阅检查 |
| `/verify-check` | 自动纠错检查 |
| `/backfill` | 洗版回填 |
| `/reset-pending` | 重置待定状态 |
| `/reset-tasks` | 重置任务状态 |
| `/toggle` | 切换订阅状态 |
| `/clear` | 清空记录 |
| `/config` | 读取 / 保存配置 |

## 目录

```text
plugins/subscribeassistantenhanced/
├── manifest.yaml
├── main.go
├── internal/webui/        webui 辅助
├── ui/index.html          hybrid 配置页
├── subscribeassistantenhanced        Linux amd64 二进制
└── subscribeassistantenhanced-linux-amd64.tar.gz
```

## 说明

> 旧版 `subscribe-assistant-enhanced`（0.1.0）已废弃，请使用本插件（ID：`SubscribeAssistantEnhanced`）。

- 0.9.25：修复设置页所有嵌入式下拉/多选（巡检周期、清理范围/场景、无下载策略、暂停补搜场景、补搜间隔、洗版类型、完结守卫模式、识别增强模式/通知/二次识别）的选项标签错误；现统一显示完整中文标签与已选摘要，不再出现单字符标签或原始英文值。
