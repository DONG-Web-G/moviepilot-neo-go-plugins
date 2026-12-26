# MoviePilot Neo Go 插件

本仓库维护面向 MoviePilot Neo（binary 插件 API v1）的插件源码、发布包和插件源索引。

## 插件源

在 Neo 的「插件库」中添加：

```text
https://raw.githubusercontent.com/DONG-Web-G/moviepilot-neo-go-plugins/main/registry.json
```


## 当前插件

### 媒体库刮削（LibraryScraper）

- 版本：`3.1.2`
- 类型：Neo binary 插件
- 来源：基于 `jxxghp/MoviePilot-Plugins` V3 的 `libraryscraper` 功能移植
- 作者归属：`DONG-Web-G`
- 作者主页：`https://github.com/DONG-Web-G/moviepilot-neo-go-plugins`

功能：

- 定时执行媒体库刮削
- 支持立即运行一次（`onlyonce`）
- 支持自定义 5 位 cron 表达式
- 支持多目录扫描，每行一个目录
- 支持使用 `#电影` / `#电视剧` 强制指定媒体类型
- 支持排除目录，每行一个目录
- 自动跳过 Jellyfin `.trickplay` 预览缓存目录
- 自动识别电影和电视剧目录/文件
- 自动读取 NFO 中的 TMDB / IMDb / TVDB 媒体身份
- 支持空值、占位文本和非法 TMDB ID 过滤
- 调用 Neo 内置 `/api/v1/media/scrape/local` 执行真实刮削
- 支持两种覆盖模式：
  - 空值：不覆盖已有元数据
  - `force_all`：覆盖所有元数据和图片
- 提供配置页、保存配置、扫描目标、立即运行和状态查询动作

插件目录：

```text
library-scraper/
```

安装包：

```text
library-scraper/LibraryScraper-3.1.2-linux-amd64.tar.gz
```

## 构建

需要 Go 1.19 或更高版本：

```bash
cd library-scraper
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -mod=mod -o libraryscraper .
```

打包：

```bash
tar -czf LibraryScraper-3.1.2-linux-amd64.tar.gz manifest.yaml libraryscraper
```

## 目录结构

```text
.
├── library-scraper/
│   ├── manifest.yaml
│   ├── main.go
│   ├── go.mod
│   ├── go.sum
│   ├── libraryscraper
│   └── LibraryScraper-3.1.2-linux-amd64.tar.gz
├── registry.json
└── README.md
```

## registry.json

插件源索引包含插件 ID、版本、权限、平台包 URL、文件大小和 SHA256 校验值。Neo 安装插件时会使用索引中的 `sha256` 验证下载包完整性。

## 版本更新记录

### 2026-12-26

- 新增 `LibraryScraper` 媒体库刮削插件
- 补齐配置页、动作接口、NFO 识别、路径类型识别、排除路径和 `.trickplay` 跳过
- 接入 Neo 本地媒体刮削接口
- 修正插件作者归属为 `DONG-Web-G`
- 增加 GitHub 插件源索引和 Linux amd64 安装归档
- 补全仓库介绍和插件使用说明

### 2026-12-26（MeoW 1.0.16）

- 兼容 Neo 宿主的 `subscribe.added`、`subscribe.complete` 事件，与 `subscribe.matched` 统一走订阅通知逻辑
- 订阅事件兼容宿主字段别名：`name`、`type`、`tmdbid`、`original_name`、`site_name`
- 下载事件兼容宿主 `download.added` 字段别名：`title_year`、`torrent_title`、`hash`、`path`、`site_name`，卡片新增「种子」「站点」字段
- 补充事件兼容单元测试，`registry.json` 同步 1.0.16 包大小与 SHA256

### 2026-12-26（MeoW 1.0.1）

- MeoW 插件按上游 2.13.0 裁剪：移除上游没有的每日统计报告/定时任务、宿主渠道回退、工作流/MCP/导出入口、去重、默认分类配置和 TMDB 镜像配置
- 保留 MeoW 推送、富文本模板、HTTPS 图片、消息类型过滤、历史统计、手动/测试发送、事件通知和 413 分档降级
- 测试通知模板精简为媒体入库示例，字段表样式与上游风格对齐，并更新 README 与版本号
- 修正 `registry.json` 权限声明，三个插件均可从最新索引正常安装
