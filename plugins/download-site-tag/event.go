package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// eventHandleTimeout 为异步事件处理预算：够完成 ListDownloaders + 历史回查 + TMDB/识别兜底，
// 同时不无限占用插件进程。
const eventHandleTimeout = 3 * time.Minute

// OnEvent 订阅 download.added 事件并异步处理（宿主事件投递硬超时 2 秒，至多一次）。
// 对应上游 download_added：启用时即时给新增任务打站点标签/剧名标签/分类。
func (p *Plugin) OnEvent(_ context.Context, ev pluginsdk.PluginEvent) error {
	if ev.Type != pluginsdk.EventDownloadAdded {
		return nil
	}
	cfg, api := p.currentConfigAndHost()
	if !cfg.Enabled || api == nil || len(ev.Payload) == 0 {
		return nil
	}
	payload := make(map[string]any, len(ev.Payload))
	for k, v := range ev.Payload {
		payload[k] = v
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				pluginsdk.LogError(logTag+fmt.Sprintf("分析添加下载事件时发生了错误: panic: %v", r), nil)
			}
		}()
		// 串行处理事件，避免同一批下载在并发处理时重复读写标签。
		p.eventMu.Lock()
		defer p.eventMu.Unlock()
		ctx, cancel := context.WithTimeout(p.lifecycleContext(), eventHandleTimeout)
		defer cancel()
		p.handleDownloadAdded(ctx, payload)
	}()
	return nil
}

// handleDownloadAdded 是事件处理核心（便于单测同步调用）。
// 上游从 event.context 直接读取 torrent_info.site_name 与 media_info.{title,type,genre_ids}；
// Neo 的插件事件 DTO 未透传这些字段（见 Issue #537），此处按以下优先级等价补齐：
//   - site：payload 可选 site_name → 下载历史 torrent_site → 种子单 tracker 映射；
//   - title：payload title → 下载历史 title → 下载上下文 title；
//   - type：payload 可选 type → 下载历史 type → 下载上下文 type → 季集字段推断；
//   - tmdbid：payload → 历史 → 下载上下文；
//   - genre_ids：payload 可选字段 → TMDB（tmdbid>0）→ 无 tmdbid 时识别兜底。
func (p *Plugin) handleDownloadAdded(ctx context.Context, payload map[string]any) {
	if ctx == nil || ctx.Err() != nil {
		return
	}
	cfg, api := p.currentConfigAndHost()
	if !cfg.Enabled || api == nil {
		return
	}
	if len(payload) == 0 {
		return
	}

	downloader := firstNonEmptyString(
		payloadString(payload, "downloader"),
		payloadString(payload, "downloader_name"),
	)
	if downloader == "" {
		pluginsdk.LogInfo("触发添加下载事件，但没有获取到下载器信息，跳过后续处理", nil)
		return
	}
	svc, ok := p.findService(ctx, api, cfg, downloader)
	if !ok {
		pluginsdk.LogInfo("触发添加下载事件，但没有监听下载器 "+downloader+"，跳过后续处理", nil)
		return
	}
	hash := firstNonEmptyString(
		payloadString(payload, "download_hash"),
		payloadString(payload, "hash"),
		payloadString(payload, "info_hash"),
	)

	// 下载历史是当前宿主下最可靠的站点/媒体上下文来源；查询失败不致命，继续使用事件字段。
	var record *historyRecord
	if hash != "" {
		rec, err := p.lookupHistoryRecord(ctx, api, map[string]*historyCacheEntry{}, hash)
		if err != nil {
			pluginsdk.LogWarn(logTag+"下载添加事件回查下载历史失败，继续使用事件字段: "+err.Error(), nil)
		} else {
			record = rec
		}
	}

	// 上游上下文：torrent_info.site_name。
	site := firstNonEmptyString(
		payloadString(payload, "site_name"),
		payloadString(payload, "site"),
		payloadString(payload, "torrent_site"),
	)
	if site == "" && record != nil {
		site = record.TorrentSite
	}

	// 上游上下文：media_info.title / type / genre_ids。
	mediaTitle := firstNonEmptyString(
		payloadString(payload, "title"),
		payloadString(payload, "name"),
	)
	mediaType := firstNonEmptyString(
		payloadString(payload, "type"),
		payloadString(payload, "media_type"),
	)
	tmdbID := payloadInt(payload, "tmdbid", "tmdb_id")
	genreIDs := payloadIntSlice(payload["genre_ids"])
	mediaSource := strings.TrimSpace(payloadString(payload, "media_source"))
	if mediaTitle == "" && record != nil {
		mediaTitle = record.Title
	}
	if mediaType == "" && record != nil {
		mediaType = record.Type
	}
	if tmdbID == 0 && record != nil {
		tmdbID = record.TMDBID
	}

	// 找到对应下载器快照中的种子（用于 tracker 兜底与 setTorrentInfo 的原始标签）。
	var torrentPtr *torrentView
	if hash != "" {
		if tv, found := findTorrentByHash(svc.Snapshot, hash); found {
			torrentPtr = &tv
		}
	}

	// 站点兜底：种子 trackers → 映射/域名 → 站点名（同历史补全算法）。
	if site == "" && torrentPtr != nil && len(torrentPtr.Trackers) > 0 {
		if sites, err := api.ListSites(ctx); err == nil {
			site = resolveSiteFromTrackers(buildSiteCatalog(sites), resolveTrackerMappings(cfg.TrackerMappingsStr), torrentPtr.Trackers)
		}
	}

	// 宿主 GetDownloadContext 可补齐历史缺失的 title/type/tmdbid（只读脱敏）。
	if hash != "" && (mediaTitle == "" || mediaType == "" || tmdbID == 0) {
		if dc, err := api.GetDownloadContext(ctx, hash); err == nil && dc != nil {
			if mediaTitle == "" {
				mediaTitle = strings.TrimSpace(dc.Title)
			}
			if mediaType == "" {
				mediaType = strings.TrimSpace(dc.Type)
			}
			if tmdbID == 0 {
				tmdbID = dc.TMDBID
			}
		}
	}

	// 宿主 DTO 没有 media_type 时，用季集字段推断剧集（仅作为分类兜底，不参与识别）。
	if strings.TrimSpace(mediaType) == "" &&
		(strings.TrimSpace(payloadString(payload, "season_episode")) != "" ||
			strings.TrimSpace(payloadString(payload, "download_episodes")) != "") {
		mediaType = "电视剧"
	}

	// 题材：仅在需要分类且为电视剧时补齐（上游事件上下文直接带 genre_ids；Neo 需 TMDB/识别补查）。
	if genreIDs == nil && cfg.EnabledCategory && normalizeMediaType(mediaType) == "电视剧" {
		allowTMDB := mediaSource == "" || isTMDBSource(mediaSource)
		if allowTMDB && tmdbID > 0 {
			if info, err := api.GetTMDBMetadata(ctx, "tv", tmdbID, ""); err == nil && info != nil {
				genreIDs = info.GenreIDs
			}
		}
		if genreIDs == nil && tmdbID == 0 && strings.TrimSpace(mediaTitle) != "" {
			// 无 TMDB 主身份时，参考上游事件上下文的 genre_ids，用识别结果补一次题材。
			if resp, err := api.RecognizeMedia(ctx, pluginsdk.MediaRecognizeRequest{
				Title:     mediaTitle,
				MediaType: "电视剧",
			}); err == nil && resp != nil {
				genreIDs = resp.GenreIDs
			}
		}
	}

	// 生成标签与分类（事件路径不检查已有标签/分类，与上游 download_added 一致）。
	tags := make([]string, 0, 2)
	if cfg.EnabledTag && site != "" {
		tags = append(tags, generateSiteTag(site, cfg.SitePrefix))
	}
	if cfg.EnabledMediaTag && mediaTitle != "" {
		tags = append(tags, generateMediaTag(mediaTitle, cfg.MediaPrefix))
	}
	category := ""
	if cfg.EnabledCategory && mediaType != "" {
		category = genreIDsGetCat(cfg, mediaType, genreIDs)
	}

	if hash == "" || (len(tags) == 0 && category == "") {
		return
	}
	// 上游事件调用 _set_torrent_info 时 _torrent=None（内部按 hash 再查一次）；
	// 这里已有快照种子时直接复用（hasOriginalTags=false 仍会从该种子读取原始标签，等价于内部查询结果）。
	if err := p.setTorrentInfo(ctx, api, svc, hash, torrentPtr, tags, category, nil, false, nil); err != nil {
		pluginsdk.LogError(logTag+"分析添加下载事件时发生了错误: "+err.Error(), nil)
	}
}

func isTMDBSource(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "themoviedb", "tmdb":
		return true
	default:
		return false
	}
}

func payloadString(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := payload[key]; ok {
			if s, ok := v.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					return trimmed
				}
			}
		}
	}
	return ""
}

func payloadInt(payload map[string]any, keys ...string) int {
	for _, key := range keys {
		if v, ok := payload[key]; ok {
			if n := asInt64(v); n > 0 {
				return int(n)
			}
		}
	}
	return 0
}

func payloadIntSlice(v any) []int {
	switch x := v.(type) {
	case nil:
		return nil
	case []int:
		out := make([]int, 0, len(x))
		for _, n := range x {
			if n > 0 {
				out = append(out, n)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case []any:
		out := make([]int, 0, len(x))
		for _, item := range x {
			if n := asInt64(item); n > 0 {
				out = append(out, int(n))
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case []float64:
		out := make([]int, 0, len(x))
		for _, f := range x {
			if f > 0 {
				out = append(out, int(f))
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	default:
		return nil
	}
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
