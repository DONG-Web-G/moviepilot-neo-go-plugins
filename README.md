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

## 插件移植来源

| Neo 插件 | 原始来源 | 原插件 | 说明 |
|---|---|---|---|
| MediaCoverGenerator | `https://github.com/DONG-Web-G/cinecircuit-plugins` | `media_cover_generator` | CC 媒体封面生成器移植 |
| SubtitleManager | `https://github.com/DONG-Web-G/cinecircuit-plugins` | `subtitle_manager` | CC 字幕管理器移植 |
| brush_flow | `https://github.com/DONG-Web-G/cinecircuit-plugins` | `brush_flow` | CC 刷流插件移植 |
| cast_profile_enricher | `https://github.com/DONG-Web-G/cinecircuit-plugins` | `cast_profile_enricher` | CC 演职员补全插件移植 |
| cloud_copy | `https://github.com/DONG-Web-G/cinecircuit-plugins` | `cloud_copy` | CC 网盘复制插件移植 |
| cookiecloud | `https://github.com/DONG-Web-G/cinecircuit-plugins` | `cookiecloud` | CC CookieCloud 插件移植 |
| douban_wish | `https://github.com/DONG-Web-G/cinecircuit-plugins` | `douban_wish` | CC 豆瓣想看插件移植 |
| explore_menu | `https://github.com/DONG-Web-G/cinecircuit-plugins` | `explore_menu` | CC 片库探索插件移植 |
| storage_recycle_cleaner | `https://github.com/DONG-Web-G/cinecircuit-plugins` | `storage_recycle_cleaner` | CC 网盘回收站清理插件移植 |
| torrent_transfer | `https://github.com/DONG-Web-G/cinecircuit-plugins` | `torrent_transfer` | CC 下载器转移插件移植 |
| MeowNotify | `https://github.com/DONG-Web-G/cinecircuit-plugins` | `meow-notify` | CC MeoW 消息通知插件移植 |
| LibraryScraper | `https://github.com/jxxghp/MoviePilot-Plugins` | `plugins.v3/libraryscraper` | MoviePilot 官方 V3 媒体库刮削插件移植 |

> 表中列出的 CC 插件原始仓库为 `DONG-Web-G/cinecircuit-plugins`，原插件作者信息按各自上游保留；本仓库移植版本统一标记作者为 `DONG-Web-G`。

## 版本更新记录

### 2026-12-26

- 新增 `LibraryScraper` 媒体库刮削插件
- 补齐配置页、动作接口、NFO 识别、路径类型识别、排除路径和 `.trickplay` 跳过
- 接入 Neo 本地媒体刮削接口
- 修正插件作者归属为 `DONG-Web-G`
- 增加 GitHub 插件源索引和 Linux amd64 安装归档
- 补全仓库介绍和插件使用说明
