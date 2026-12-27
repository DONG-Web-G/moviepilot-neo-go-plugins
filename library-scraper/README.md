# 媒体库刮削（LibraryScraper）

MoviePilot Neo binary 插件，版本 `3.1.2`。

## 功能

- 定时对配置的媒体目录进行刮削，支持立即运行一次（`onlyonce`）
- 支持自定义 5 位 cron 周期表达式
- 支持多目录扫描（每行一个目录）
- 支持 `#电影` / `#电视剧` 强制指定媒体类型
- 支持排除目录（每行一个目录）
- 自动跳过 Jellyfin `.trickplay` 预览缓存目录
- 自动识别电影和电视剧目录 / 文件
- 支持 NFO 媒体身份识别（TMDB / IMDb / TVDB）
- 支持空值、占位文本和非法 TMDB ID 过滤
- 调用 Neo `/api/v1/media/scrape/local` 执行真实刮削
- 支持覆盖模式：空值不覆盖已有元数据；`force_all` 覆盖所有元数据和图片

## 配置项

| 配置项 | 类型 | 说明 |
|---|---|---|
| `enabled` | boolean | 是否启用定时刮削 |
| `onlyonce` | boolean | 是否立即运行一次 |
| `cron` | text | 5 位 cron 表达式，默认 `0 0 */7 * *` |
| `mode` | select | 为空不覆盖已有元数据；`force_all` 覆盖所有元数据和图片 |
| `scraper_paths` | textarea | 刮削路径，每行一个目录，可追加 `#电影` 或 `#电视剧` |
| `exclude_paths` | textarea | 排除路径，每行一个目录 |
| `err_hosts` | textarea | 错误主机配置 |

## 使用说明

1. 打开 Neo 插件库，添加本仓库的 `registry.json`。
2. 搜索「媒体库刮削」并安装。
3. 打开插件配置页，填写刮削路径。
4. 如需强制指定媒体类型，可填写：
   ```text
   /vol2/1000/media/电视剧#电视剧
   /vol2/1000/media/电影#电影
   ```
5. 设置 cron，或打开「立即运行一次」。
6. 点击「立即运行一次」后，插件会扫描目录并调用 Neo 本地刮削接口。

## 动作接口

| 动作 | 方法 | 说明 |
|---|---|---|
| `/config` | GET/POST | 读取或保存配置 |
| `/scan` | POST | 扫描待刮削目标 |
| `/run` | POST | 扫描并执行刮削 |
| `/status` | POST | 查看当前状态 |

## 权限

`config:read`、`config:write`、`kv:read`、`kv:write`

## 移植说明

功能来源为 `jxxghp/MoviePilot-Plugins` 的 V3 `libraryscraper` 插件。Neo 插件 SDK 未公开整理历史季级剧集组的数据库接口，因此路径、类型、NFO、排除目录和真实 Neo 刮削调用已移植；季级剧集组直接继承仍需 Neo 宿主公开对应能力。
