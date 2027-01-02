# MoviePilot Neo Go 插件

面向 **MoviePilot Neo（binary 插件 API v1）** 的社区插件源码、Linux amd64 安装包与插件源索引。各插件详细配置与上游说明见对应插件目录内的 README。

## 插件源与安装

在 Neo「插件库」中添加以下插件源即可在线浏览和安装：

```text
https://raw.githubusercontent.com/DONG-Web-G/moviepilot-neo-go-plugins/main/registry.json
```

- **最低宿主版本**：全部插件要求 **Neo `1.0.19+`**（`min_core_version` 统一为 `1.0.19-0`，兼容 `v1.0.19-dev.*` / `beta` 预发布与正式版，**不支持 `v1.0.18` 及更早版本**）。仅面向最新宿主原生能力，不含旧宿主降级分支。
- **架构**：当前仅发布 `linux/amd64` 包，宿主安装时会按 `registry.json` 校验文件大小与 `sha256`。
- `MediaCoverGenerator` 额外需要宿主环境具备 `ffmpeg`（用于动态封面）。

## 插件列表

| 插件（点击看说明） | ID | 版本 | 功能 | 安装包 |
| --- | --- | --- | --- | --- |
| [媒体库刮削](library-scraper/README.md) | `LibraryScraper` | `3.3.3` | 定时对媒体库进行刮削，补齐元数据、NFO 与缩略图 | [tar.gz](library-scraper/LibraryScraper-3.3.3-linux-amd64.tar.gz) |
| [自动转移做种](plugins/torrent-transfer/README.md) | `TorrentTransfer` | `1.0.51` | 将 qBittorrent 种子转移到其他下载器 | [tar.gz](plugins/torrent-transfer/torrent-transfer-linux-amd64.tar.gz) |
| [MeoW消息通知](plugins/meowmsg/README.md) | `MeowMsg` | `1.0.44` | MeoW 推送、富文本卡片、事件通知与消息合并去重 | [tar.gz](plugins/meowmsg/meowmsg-linux-amd64.tar.gz) |
| [IYUU自动辅种](plugins/iyuu-autoseed/README.md) | `IYUUAutoSeed` | `1.0.55` | 对接 IYUU API 自动跨站辅种 | [tar.gz](plugins/iyuu-autoseed/iyuu-autoseed-linux-amd64.tar.gz) |
| [订阅助手（增强版）](plugins/subscribeassistantenhanced/README.md) | `SubscribeAssistantEnhanced` | `0.9.36` | 订阅全生命周期自动化管理（洗版、补搜、完结守卫等） | [tar.gz](plugins/subscribeassistantenhanced/subscribeassistantenhanced-linux-amd64.tar.gz) |
| [栖影自动签到](plugins/hdhaven-signin/README.md) | `HDHavenSignIn` | `1.2.17` | 栖影 HDHaven 每日签到、会话 Cookie 自动轮换与统计 | [tar.gz](plugins/hdhaven-signin/hdhaven-signin-linux-amd64.tar.gz) |
| [硬盘守卫](plugins/harddiskguard/README.md) | `HardDiskGuard` | `0.4.9` | 保种到期后将本地源文件受控移动到 115 上传目录 | [tar.gz](plugins/harddiskguard/harddiskguard-linux-amd64.tar.gz) |
| [蜂巢论坛签到](plugins/fengchao-signin/README.md) | `FengchaoSignin` | `1.1.9` | 蜂巢论坛每日签到、PT 人生快照同步与签到统计 | [tar.gz](plugins/fengchao-signin/fengchao-signin-linux-amd64.tar.gz) |
| [下载任务分类与标签](plugins/download-site-tag/README.md) | `DownloadSiteTag` | `1.1.7` | 自动给下载任务打站点标签、分类与剧名标签 | [tar.gz](plugins/download-site-tag/download-site-tag-linux-amd64.tar.gz) |
| [订阅提醒](plugins/subscribe-reminder/README.md) | `SubscribeReminder` | `1.1.10` | 推送当天订阅电视剧集与上映电影更新提醒 | [tar.gz](plugins/subscribe-reminder/subscribe-reminder-linux-amd64.tar.gz) |
| [媒体库服务器刷新](plugins/media-server-refresh/README.md) | `MediaServerRefresh` | `1.0.5` | 入库后自动刷新 Emby / Jellyfin / Plex 海报墙 | [tar.gz](plugins/media-server-refresh/media-server-refresh-linux-amd64.tar.gz) |
| [站点每日数据统计](plugins/site-daily-statistic/README.md) | `SiteDailyStatistic` | `1.0.10` | 基于宿主站点快照统计与展示每日站点数据 | [tar.gz](plugins/site-daily-statistic/site-daily-statistic-linux-amd64.tar.gz) |
| [PT 站点保号状态](plugins/pt-depiler-mp/README.md) | `PTDepilerMp` | `1.0.6` | 离线计算 PT 站点等级、保号状态与缺口 | [tar.gz](plugins/pt-depiler-mp/pt-depiler-mp-linux-amd64.tar.gz) |
| [媒体库视觉封面](plugins/media-cover-generator/README.md) | `MediaCoverGenerator` | `1.0.10` | 为媒体库生成并上传静态/动态封面（需 ffmpeg） | [tar.gz](plugins/media-cover-generator/media-cover-generator-linux-amd64.tar.gz) |

> 旧版 `subscribe-assistant-enhanced`（0.1.0）已废弃移除，请使用 `SubscribeAssistantEnhanced`。

## 目录结构

```text
.
├── registry.json        插件源索引
├── library-scraper/     LibraryScraper 源码与发布包
├── plugins/<name>/      其余各插件源码与发布包（含 README.md）
└── vendor/              本地 pluginsdk 依赖（各插件 go.mod replace 引用）
```

根目录的 `main.go` / `manifest.yaml` 是早期 MeowNotify 示例模板，不属于当前发布的 14 款插件。

## 构建与发布规范

需要 Go 1.27+，在各插件目录内独立构建：

```bash
go vet -mod=mod ./...
go test -mod=mod -count=1 ./...
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=mod -trimpath -ldflags "-s -w" -o <binary> .
```

发布要求：

- 同步更新 `manifest.yaml`（含 `version`、`min_core_version`、内置 `Manifest()`）与 `registry.json`（`version`、`min_core_version`、`permissions`、`updated_at`、`artifacts.linux/amd64` 的 `url`/`size`/`sha256`）。
- 安装包文件名以 `*-linux-amd64.tar.gz` 结尾并与 URL 一致；包内二进制权限 `0755`，`manifest.yaml`、`ui/` 等资源为 `0644`；文件 mode 在 Git 中保持 `100644`。
- 提交信息使用 `feat:` / `fix:` / `chore:` 前缀并注明插件与版本。
