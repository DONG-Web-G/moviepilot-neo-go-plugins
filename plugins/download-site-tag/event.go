package main

import (
	"context"
	"fmt"
	"strconv"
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
// 宿主 v1.0.17 的 download.added 直接透传事件上下文（#537）：
//   - site：payload site_name →（字段缺失）下载历史 torrent_site → 快照 trackers / 下载上下文 Trackers 映射；
//   - title：payload title →（缺失）下载历史 title → 下载上下文 title；
//     宿主 #562 的 title_is_fallback=true 表示 title 不是真实媒体标题：此时优先使用 torrent_title 本地解析干净片名
//     （解析为空/仅季集标记时保留 title），并可用 title_year 提供识别年份提示；title_is_fallback=false 时走常规保守清洗；
//   - type：payload media_type/type →（缺失）下载历史 type → 下载上下文 type → 季集字段推断；
//   - 媒体身份：payload media_source/media_id →（缺失）下载历史 media_source/media_id → 下载上下文；
//     来源/ID 必须成对有效（空或 "0" 同时清空），不再用 tmdbid 推断主身份；
//   - tmdbid：payload → 历史 → 下载上下文；若 tmdbid==0 且主身份为 TMDB、media_id 为数字，用 media_id 补 tmdbID；
//   - genre_ids：payload 显式 genre_ids（含空列表，视为已知）→ 字段缺失时在 tmdbid>0 下查 TMDB（仅作题材兜底，
//     即使显式 media_source 非 TMDB 也查询）→ 仍缺失且有标题时识别兜底（要求 Recognized 且题材非空）；
//     仍不可得则不写分类（等历史扫描修正，避免把动漫锁成“电视”，B1）。
//
// 字段齐全时不再回查历史/下载上下文；TMDB 只补题材，不覆盖事件/历史给出的来源、站点或标题标签。
// 兜底查询（ListSites/GetDownloadContext/GetTMDBMetadata/RecognizeMedia）失败时记录带 downloader/hash 的 WARN，
// 不伪造数据；事件处理最终不依赖这些失败值时只写已确定的部分。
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

	// 上游上下文：torrent_info.site_name（宿主 #537 已透传）。
	site := firstNonEmptyString(
		payloadString(payload, "site_name"),
		payloadString(payload, "site"),
		payloadString(payload, "torrent_site"),
	)

	// 上游上下文：media_info.title / type / genre_ids。
	mediaTitle := firstNonEmptyString(
		payloadString(payload, "title"),
		payloadString(payload, "name"),
	)
	// 宿主 #562：title_is_fallback=true 时 title 只是回退资源名/兜底片名，不能当作干净媒体标题。
	// 宿主在 false 时省略该键，payloadBool 返回 false 即对应正常标题分支。
	titleIsFallback := payloadBool(payload, "title_is_fallback")
	titleYearHint := payloadString(payload, "title_year")
	// 宿主事件标题回退为资源名时，torrent_title 用于识别 F2 标题回退并做保守清洗。
	torrentName := payloadString(payload, "torrent_title")
	mediaType := firstNonEmptyString(
		payloadString(payload, "media_type"),
		payloadString(payload, "type"),
	)
	tmdbID := payloadInt(payload, "tmdbid", "tmdb_id")
	genreIDs, genreKnown := payloadGenreIDs(payload)
	identitySource, identityID := normalizeMediaIdentity(
		payloadString(payload, "media_source"),
		payloadString(payload, "media_id", "mediaid"),
	)
	// 若 tmdbid 缺失但主身份为 TMDB 且 media_id 为数字，用 media_id 补 tmdbID（仅用于题材兜底）。
	if tmdbID == 0 && isTMDBSource(identitySource) && identityID != "" {
		if n, err := strconv.Atoi(identityID); err == nil && n > 0 {
			tmdbID = n
		}
	}

	// 只有 payload 字段缺失时才回查下载历史（字段齐全时事件上下文直接生效）。
	var record *historyRecord
	if hash != "" && (site == "" || mediaTitle == "" || mediaType == "" || tmdbID == 0 || identitySource == "" || identityID == "") {
		rec, err := p.lookupHistoryRecord(ctx, api, map[string]*historyCacheEntry{}, hash)
		if err != nil {
			pluginsdk.LogWarn(logTag+"下载添加事件回查下载历史失败，继续使用事件字段: "+err.Error(), eventLogFields(downloader, hash))
		} else {
			record = rec
		}
	}
	if record != nil {
		if torrentName == "" {
			torrentName = record.TorrentName
		}
		if site == "" {
			site = record.TorrentSite
		}
		if mediaTitle == "" {
			mediaTitle = record.Title
		}
		if mediaType == "" {
			mediaType = record.Type
		}
		if tmdbID == 0 {
			tmdbID = record.TMDBID
		}
		if identitySource == "" || identityID == "" {
			if source, id := normalizeMediaIdentity(record.MediaSource, record.MediaID); source != "" && id != "" {
				identitySource, identityID = source, id
			}
		}
	}

	// 找到对应下载器快照中的种子 trackers：仅用于站点兜底解析。
	// 写入时不再复用它作为原始标签快照（见下方 setTorrentInfo(..., nil, ...)）。
	var trackers []string
	if hash != "" {
		if tv, found := findTorrentByHash(svc.Snapshot, hash); found {
			trackers = append(trackers, tv.Trackers...)
			if torrentName == "" {
				torrentName = tv.Name
			}
		}
	}

	// 宿主 GetDownloadContext 补齐事件/历史缺失的 title/type/tmdbid/身份与 trackers（只读脱敏）。
	// 同一事件最多调用一次：needContext 已取过时，站点兜底复用结果（含失败结果），不重复请求。
	var dc *pluginsdk.DownloadContextResponse
	dcAttempted := false
	contextWarned := false
	loadContext := func() *pluginsdk.DownloadContextResponse {
		if dcAttempted {
			return dc
		}
		dcAttempted = true
		var err error
		dc, err = api.GetDownloadContext(ctx, hash)
		if err != nil && !contextWarned {
			contextWarned = true
			pluginsdk.LogWarn(logTag+"下载添加事件查询下载上下文失败（GetDownloadContext）: "+err.Error(), eventLogFields(downloader, hash))
		}
		return dc
	}
	needContext := hash != "" && (mediaTitle == "" || mediaType == "" || tmdbID == 0 ||
		identitySource == "" || identityID == "" || (site == "" && len(trackers) == 0))
	if needContext {
		if dc = loadContext(); dc != nil {
			if torrentName == "" {
				torrentName = strings.TrimSpace(dc.TorrentName)
			}
			if mediaTitle == "" {
				mediaTitle = strings.TrimSpace(dc.Title)
			}
			if mediaType == "" {
				mediaType = strings.TrimSpace(dc.Type)
			}
			if tmdbID == 0 {
				tmdbID = dc.TMDBID
			}
			if identitySource == "" || identityID == "" {
				if source, id := normalizeMediaIdentity(dc.MediaSource, dc.MediaID); source != "" && id != "" {
					identitySource, identityID = source, id
				}
			}
			// 上下文已取到则合并进候选 trackers；即使快照已有单 tracker 也合并，避免丢弃全量列表。
			trackers = appendUnique(trackers, dc.Trackers...)
		}
	}
	// 历史/上下文补齐身份后，再次尝试用 TMDB 数值 media_id 补 tmdbID。
	if tmdbID == 0 && isTMDBSource(identitySource) && identityID != "" {
		if n, err := strconv.Atoi(identityID); err == nil && n > 0 {
			tmdbID = n
		}
	}
	// F2/#562：生成标签/识别题材前解析媒体标题。title_is_fallback=true 时优先使用 torrent_title 解析出的
	// 干净片名（不使用可能只是回退资源名的 title）；title_is_fallback=false（含宿主省略该键）时走常规保守清洗。
	mediaTitle = resolveEventMediaTitle(mediaTitle, torrentName, titleIsFallback)

	// 站点兜底：快照 trackers（优先）或下载上下文 trackers → 映射/域名 → 站点名（同历史补全算法）。
	// qB 快照只有单 tracker；快照未能解析出站点时，复用/调用 GetDownloadContext 补齐全量 trackers 后重试。
	var catalog *siteCatalog
	var catalogErr error
	loadCatalog := func() *siteCatalog {
		if catalog != nil || catalogErr != nil {
			return catalog
		}
		sites, err := api.ListSites(ctx)
		if err != nil {
			catalogErr = err
			pluginsdk.LogWarn(logTag+"下载添加事件按 tracker 补站点失败（ListSites）: "+err.Error(), eventLogFields(downloader, hash))
			return nil
		}
		catalog = buildSiteCatalog(sites)
		return catalog
	}
	mappings := resolveTrackerMappings(cfg.TrackerMappingsStr)
	if site == "" && len(trackers) > 0 {
		if c := loadCatalog(); c != nil {
			site = resolveSiteFromTrackers(c, mappings, trackers)
		}
	}
	if site == "" && svc.isQB() && hash != "" {
		if dc == nil {
			dc = loadContext()
		}
		if dc != nil && len(dc.Trackers) > 0 {
			merged := appendUnique(trackers, dc.Trackers...)
			if c := loadCatalog(); c != nil {
				site = resolveSiteFromTrackers(c, mappings, merged)
			}
		}
	}

	// 宿主 DTO 没有 media_type 时，用季集字段推断剧集（仅作为分类兜底，不参与识别）。
	if strings.TrimSpace(mediaType) == "" &&
		(strings.TrimSpace(payloadString(payload, "season_episode")) != "" ||
			strings.TrimSpace(payloadString(payload, "download_episodes")) != "") {
		mediaType = "电视剧"
	}

	// 题材：仅在需要分类且为电视剧时补齐（宿主 v1.0.17 事件上下文已直接透传 genre_ids；
	// 仅字段缺失时才用 TMDB/识别兜底）。
	// genreKnown 表示题材“确定可得”：payload 显式 genre_ids（含空列表）或元数据接口给出了明确题材。
	// 查询失败/无结论时保持 false，最终不写分类，让后续历史扫描可修正，避免永久锁错分类（B1）。
	if !genreKnown && cfg.EnabledCategory && normalizeMediaType(mediaType) == "电视剧" {
		// tmdbid 仅作为辅助身份补题材：即使显式 media_source 非 TMDB 也查询 TMDB 题材，
		// 但不会用 TMDB 结果改写事件/历史给出的站点与标题标签。
		if tmdbID > 0 {
			info, err := api.GetTMDBMetadata(ctx, "tv", tmdbID, "")
			switch {
			case err != nil:
				pluginsdk.LogWarn(logTag+"下载添加事件查询 TMDB 题材失败: "+err.Error(), eventLogFields(downloader, hash, map[string]any{"tmdbid": tmdbID}))
			case info == nil:
				pluginsdk.LogWarn(logTag+"下载添加事件未查询到 TMDB 题材，跳过分类等待历史补全", eventLogFields(downloader, hash, map[string]any{"tmdbid": tmdbID}))
			case len(info.GenreIDs) > 0:
				genreIDs = info.GenreIDs
				genreKnown = true
			default:
				pluginsdk.LogWarn(logTag+"下载添加事件 TMDB 未返回题材，跳过分类等待历史补全", eventLogFields(downloader, hash, map[string]any{"tmdbid": tmdbID}))
			}
		}
		if !genreKnown && strings.TrimSpace(mediaTitle) != "" {
			resp, err := api.RecognizeMedia(ctx, pluginsdk.MediaRecognizeRequest{
				Title:     mediaTitle,
				Year:      eventRecognizeYear(titleYearHint, torrentName),
				MediaType: "电视剧",
			})
			switch {
			case err != nil:
				pluginsdk.LogWarn(logTag+"下载添加事件识别题材失败（RecognizeMedia）: "+err.Error(), eventLogFields(downloader, hash))
			case resp == nil:
				pluginsdk.LogWarn(logTag+"下载添加事件识别返回空响应，跳过分类等待历史补全", eventLogFields(downloader, hash))
			case resp.Degraded:
				// 元数据瞬时异常/不可用：记录 WARN（含脱敏错误码），不写分类。
				pluginsdk.LogWarn(logTag+"下载添加事件识别降级（degraded，error_code="+resp.ErrorCode+"），跳过分类等待历史补全", eventLogFields(downloader, hash))
			case !resp.Recognized:
				// 仅本地解析/确认无匹配：识别结果不可用（与上游无命中一致）。
				pluginsdk.LogWarn(logTag+"下载添加事件识别未返回真实身份，跳过分类等待历史补全", eventLogFields(downloader, hash))
			case len(resp.GenreIDs) > 0:
				genreIDs = resp.GenreIDs
				genreKnown = true
			default:
				pluginsdk.LogWarn(logTag+"下载添加事件识别未返回题材，跳过分类等待历史补全", eventLogFields(downloader, hash))
			}
		}
	}

	// 生成标签与分类（事件路径不检查已有标签/分类，与上游 download_added 一致）。
	tags := make([]string, 0, 2)
	if cfg.EnabledTag && site != "" {
		tags = append(tags, generateSiteTag(site, cfg.SitePrefix, parseSiteTagAliases(cfg.SiteTagAliases)))
	}
	if cfg.EnabledMediaTag && mediaTitle != "" {
		tags = append(tags, generateMediaTag(mediaTitle, cfg.MediaPrefix))
	}
	category := ""
	if cfg.EnabledCategory && mediaType != "" {
		if normalizeMediaType(mediaType) == "电影" || genreKnown {
			category = genreIDsGetCat(cfg, mediaType, genreIDs)
		} else {
			// 题材不可得：不写分类，等待下次历史扫描（此时 TMDB/识别恢复后可正确判定动漫）。
			pluginsdk.LogWarn(logTag+"下载添加事件题材信息不可得，跳过分类等待历史补全", eventLogFields(downloader, hash))
		}
	}

	if hash == "" || (len(tags) == 0 && category == "") {
		return
	}
	// 上游事件调用 _set_torrent_info 时 _torrent=None（写入前按 hash 重查下载器最新快照）；
	// 这里同样传 nil：早期快照 trackers 只用于上面的站点兜底解析，不作为写入时的原始标签快照，
	// 避免覆盖事件处理期间其它插件新增的标签（A3）。TR/rTorrent 的原始标签由 setTorrentInfo 在写入前重查。
	if err := p.setTorrentInfo(ctx, api, svc, hash, nil, tags, category, nil, false, nil); err != nil {
		pluginsdk.LogError(logTag+"分析添加下载事件时发生了错误: "+err.Error(), eventLogFields(downloader, hash))
	}
}

func eventLogFields(downloader, hash string, extra ...map[string]any) map[string]any {
	fields := map[string]any{
		"downloader": downloader,
		"hash":       hash,
	}
	for _, item := range extra {
		for k, v := range item {
			fields[k] = v
		}
	}
	return fields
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

// payloadBool 读取事件 payload 的布尔标记（宿主 JSON 解码为 bool）。
// 字段缺失/null/非法值按 false 处理（宿主在 false 时本身省略 title_is_fallback 键）。
func payloadBool(payload map[string]any, key string) bool {
	v, ok := payload[key]
	if !ok || v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "1", "yes":
			return true
		}
	}
	return false
}

// payloadGenreIDs 读取事件 payload 的 genre_ids，并返回该键是否“显式提供”（含空列表）。
// 显式空列表视为已知题材（无动漫题材 → 电视）；键缺失或 null 视为未知，需要 TMDB/识别兜底。
func payloadGenreIDs(payload map[string]any) ([]int, bool) {
	v, ok := payload["genre_ids"]
	if !ok || v == nil {
		return nil, false
	}
	switch x := v.(type) {
	case []int:
		out := make([]int, 0, len(x))
		for _, n := range x {
			if n > 0 {
				out = append(out, n)
			}
		}
		return out, true
	case []any:
		out := make([]int, 0, len(x))
		for _, item := range x {
			if n := asInt64(item); n > 0 {
				out = append(out, int(n))
			}
		}
		return out, true
	case []float64:
		out := make([]int, 0, len(x))
		for _, f := range x {
			if f > 0 {
				out = append(out, int(f))
			}
		}
		return out, true
	default:
		return nil, false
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
