# 自动转移做种（TorrentTransfer）

MoviePilot Neo binary 插件，版本 `1.0.39`。

将源下载器（qBittorrent）中已完成做种的种子，转移到宿主已配置的其他下载器（支持 Transmission / rTorrent 等），并复用宿主下载器与通知能力。

### 1.0.39 运行记录页铺满可用高度

- 运行记录页按宿主注入的 `--mp-panel-available-height` 固定高度，历史表格随剩余空间铺满并在表内滚动；页脚「清空记录」位于面板底部。
- 配置页仍按内容自适应高度，切换页签时重新上报 iframe 高度，避免历史页与配置页之间残留大块空白。

### 1.0.38 旧代际队列隔离与持久化一致性

- 旧代际待跟踪记录清理按源下载器隔离，并移到待跟踪对账之前执行；其它下载器同 hash 的任务不会被误清，旧队列也不会先进入自动开始/删源分支。
- 待跟踪 hash 集合只匹配当前源下载器，且旧代际记录不再阻塞新任务转种。
- Init 迁移写回增加版本校验，pending 与别名 flush 统一由 `ioMu` 串行化；无宿主时不消费脏标记，避免并发变更丢失持久化。

### 1.0.37 宿主契约与逻辑审计修复

- 完成源码、上游 V3 与宿主 main 契约审计；修复状态持久化、能力探测、错误处理与下一版本兼容问题，保持原有业务逻辑不变。

## 功能

- 基于宿主 `HostClient` 的 `ListDownloaders` / `TransferTorrent` 读取源种子并创建目标任务
- 支持源 / 目标下载器选择与路径映射
- 标签与分类过滤、重复检测可配置是否删除重复项
- 目标校验通过后自动开始；维护待跟踪队列，避免不可逆操作
- 支持删除源种子、转移运行记录
- 定时任务：
  - `TorrentTransferJob`（默认 `0 2 * * *`）定时执行转移
  - `TorrentTransferCheckJob`（默认 `*/2 * * * *`）周期检查转移队列
- 通知：通过宿主 `notify:send` 发送转移结果
- 配置界面：`ui.mode: hybrid`（`mount_protocol: iframe`），`ui/index.html` 提供配置页与运行记录页
  - 「配置」与「运行记录」为独立页签，支持 `#history` hash 定位
  - 适配宿主亮/暗主题与自定义主题令牌
- 支持 `sidebar_nav` 侧边栏入口

## 权限

`kv:read`、`kv:write`、`config:read`、`config:write`、`notify:send`、`downloader:read`、`downloader:write`、`ui:esm`

## 动作接口

| 动作 | 说明 |
| --- | --- |
| `/run` | 立即执行一轮转移 |
| `/recheck` | 执行转移队列校验检查 |
| `/state` | 查看运行状态与运行记录 |
| `/config` | 读取 / 保存配置 |
| `/clear` | 清空运行记录 |

## 目录

```text
plugins/torrent-transfer/
├── manifest.yaml
├── main.go
├── internal/          下载器与 webui 辅助
├── ui/index.html      hybrid 配置页
├── torrenttransfer    Linux amd64 二进制
└── torrent-transfer-linux-amd64.tar.gz
```

## 说明

Neo `HostClient` 未提供统一的跨下载器删除源任务、种子文件导出、Tracker 细节和实时进度字段，因此源任务默认保留，避免不可逆操作；复杂过滤、重复检测、历史和通知按宿主能力补齐。

### 1.0.36 宿主 Bridge v2/v1 自动协商

- 宿主 #501 / PR #511 将社区 iframe bridge 升级为 Bridge v2：main / 下一正式版只接受 `version: 2` + per-document `nonce`，并在 `ready` 时转移 `MessagePort`；`v1.0.16` 仍为 v1（无 nonce、window 通道）。
- `ui/index.html` 按 URL hash 的 `mp_bridge_nonce` 自动协商：有 nonce 时以 `version: 2` 握手并转移 `MessageChannel` 专属端口、`pagehide` 发送 `unload`；无 nonce 时保持 `version: 1` / `window.postMessage`；兼容两代宿主，无需提高 `min_core_version`。

### 1.0.35 宿主联动修复

- iframe 桥接兼容：`ui/index.html` 从 URL hash 读取宿主下发的 `mp_bridge_nonce` 并随 `ready`/`resize`/`request` 回传；兼容宿主 v1.0.16（无 nonce）与强制 nonce 的宿主 main。
- 说明：宿主 v1.0.16 起 `DeleteTransferHistory(delete_src=true)` 不再隐式删种、`delete_strm` 显式控制 STRM；本插件当前未调用整理历史删除。
