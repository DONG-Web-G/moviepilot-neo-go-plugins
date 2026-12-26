# 自动转移做种（Neo）

基于 HostClient `ListDownloaders` 与 `TransferTorrent`，支持源/目标下载器、路径映射及基础转移能力。

## 降级说明
Neo HostClient 未提供统一的跨下载器删除源任务、种子文件导出、Tracker 细节和实时进度字段，因此不宣称远程 TorrentTransfer 1:1。当前仅创建目标任务并 recheck；源任务保留以避免不可逆操作。复杂过滤、重复检测、历史和通知需后续按宿主新增能力补齐。
