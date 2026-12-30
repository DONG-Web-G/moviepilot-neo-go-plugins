package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// mediaSourceTMDB 是插件内部规范化后的 TMDB 来源标识。
// V3 MediaSource.TMDB 与宿主 projection 的值不同：V3 为 "themoviedb"，宿主为 "tmdb"；
// normalizeMediaSource 将两者统一为内部 canonical（V3 值），其余来源按 V3 规则规范化。
const mediaSourceTMDB = "themoviedb"

// mediaSourceIdentifierRe 对应 V3 MediaSource 动态来源标识：^[a-z][a-z0-9._-]{0,63}$。
var mediaSourceIdentifierRe = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,63}$`)

// normalizeMediaSource 复刻 V3 normalize_media_source：
// trim + casefold；内置别名归一（tmdb→themoviedb、audio_db→theaudiodb、douban_music→doubanmusic）；
// 内置来源原样返回；合法动态来源标识（^[a-z][a-z0-9._-]{0,63}$）原样返回；其它非法/空值返回空串。
func normalizeMediaSource(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	switch s {
	case "tmdb", "themoviedb":
		return mediaSourceTMDB
	case "audio_db":
		return "theaudiodb"
	case "douban_music":
		return "doubanmusic"
	case "douban", "bangumi", "anilist", "imdb", "tvdb", "musicbrainz", "theaudiodb", "doubanmusic":
		return s
	}
	if mediaSourceIdentifierRe.MatchString(s) {
		return s
	}
	return ""
}

// isTMDBSource 判断归一后的来源是否为 TMDB（兼容宿主 "tmdb" 与 V3 "themoviedb"）。
func isTMDBSource(source string) bool {
	return normalizeMediaSource(source) == mediaSourceTMDB
}

// normalizeMediaIdentity 复刻上游 _DownloadHistoryView.from_record 的身份成对规则：
// 来源或 media_id 为空、或 media_id 为 "0" 时两者一起置空；media_id 去首尾空白。
func normalizeMediaIdentity(rawSource, rawID string) (string, string) {
	source := normalizeMediaSource(rawSource)
	mediaID := strings.TrimSpace(rawID)
	if source == "" || mediaID == "" || mediaID == "0" {
		return "", ""
	}
	return source, mediaID
}

// historyRecord 是下载历史里插件需要的字段（宿主 DTO 白名单投影）。
type historyRecord struct {
	TorrentSite string
	TorrentName string
	Type        string
	Title       string
	TMDBID      int
	MediaSource string
	MediaID     string
}

// historyView 对应上游 _DownloadHistoryView：避免修改宿主记录，同时可被辅种共享（指针别名语义）。
type historyView struct {
	TorrentSite string
	MediaID     string
	Type        string
	Title       string
	MediaSource string
}

// historyViewFromRecord 复刻上游 _DownloadHistoryView.from_record：
// 直接使用宿主 v1.0.17 投影的 media_source/media_id（#537）；两者必须成对有效（空或 "0" 同时置空）。
// 宿主 ListDownloadHistory 会先按显式 media_source/media_id，缺失时按
// tmdbid > doubanid > bangumiid > anilistid > imdbid 投影身份；插件只消费投影结果，不自行用 tmdbid 推断。
// 因此只有 tmdbid 的旧记录在宿主侧也会得到 TMDB 身份（不是“按空处理”）。
func historyViewFromRecord(rec historyRecord) *historyView {
	source, mediaID := normalizeMediaIdentity(rec.MediaSource, rec.MediaID)
	view := &historyView{
		TorrentSite: rec.TorrentSite,
		Type:        rec.Type,
		Title:       rec.Title,
		MediaSource: source,
		MediaID:     mediaID,
	}
	return view
}

type historyCacheEntry struct {
	found  bool
	record historyRecord
}

type historyScanState struct {
	cfg          Config
	sites        *siteCatalog
	siteAliases  map[string]string
	indexers     map[string]struct{}
	mappings     trackerMappingSet
	dispose      map[torrentKey]*historyView
	historyCache map[string]*historyCacheEntry

	// 无下载历史的 qB 种子无法通过 GetDownloadContext 获取全量 tracker；
	// 每轮至多记录一次带 hash 的 WARN，并在轮末给出计数，避免辅种多时刷屏。
	noHistoryTrackerWarned bool
	noHistoryTrackerFirst  string
	noHistoryTrackerCount  int
}

func newHistoryScanState(cfg Config, sites *siteCatalog) *historyScanState {
	aliases := parseSiteTagAliases(cfg.SiteTagAliases)
	return &historyScanState{
		cfg:          cfg,
		sites:        sites,
		siteAliases:  aliases,
		indexers:     sites.indexerSet(cfg.SitePrefix, aliases),
		mappings:     resolveTrackerMappings(cfg.TrackerMappingsStr),
		dispose:      map[torrentKey]*historyView{},
		historyCache: map[string]*historyCacheEntry{},
	}
}

// runComplementedHistory 对应上游 _complemented_history：
// 按 added_on 升序扫描各下载器种子；结合下载历史/辅种去重/tracker 映射/媒体识别补全站点标签、
// 剧名标签与分类；仅在有变化时写入；最后按配置清理未使用标签。
func (p *Plugin) runComplementedHistory(ctx context.Context) error {
	// 串行化定时任务与一次性任务，避免同一批种子被并发重复处理（上游 APScheduler 默认单实例）。
	p.runMu.Lock()
	defer p.runMu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil
	}
	// Stop 时（上游 stop_service 置 _event）取消在途扫描；与调用方 ctx（cron 超时等）任一取消即停止。
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	stopOnLifecycle := context.AfterFunc(p.lifecycleContext(), cancelRun)
	defer stopOnLifecycle()
	ctx = runCtx
	if err := ctx.Err(); err != nil {
		return nil
	}
	cfg, api := p.currentConfigAndHost()
	if api == nil {
		return nil
	}
	services, ok := p.loadServices(ctx, api, cfg)
	if !ok {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return nil
	}
	sites, err := api.ListSites(ctx)
	if err != nil {
		// 上游 SitesHelper 抛错会中断整个任务；这里同样跳过本轮，避免在缺少站点目录时误打标签。
		pluginsdk.LogError(logTag+"获取站点列表失败，跳过本次补全: "+err.Error(), nil)
		return nil
	}
	state := newHistoryScanState(cfg, buildSiteCatalog(sites))
	pluginsdk.LogInfo(logTag+"开始执行 ...", nil)

	for _, svc := range services {
		if ctx.Err() != nil {
			pluginsdk.LogInfo(logTag+"停止服务", nil)
			return nil
		}
		pluginsdk.LogInfo(logTag+"开始扫描下载器 "+svc.Name+" ...", nil)
		torrents := svc.torrents()
		if len(torrents) == 0 {
			// 上游：get_torrents 失败或没有种子时直接跳过该下载器。
			continue
		}
		sortTorrentsByAddedOn(torrents)
		pluginsdk.LogInfo(fmt.Sprintf("%s按时间重新排序 %s 种子数：%d", logTag, svc.Name, len(torrents)), nil)
		pluginsdk.LogInfo(logTag+"下载器 "+svc.Name+" 分析种子信息中 ...", nil)
		for i := range torrents {
			if ctx.Err() != nil {
				pluginsdk.LogInfo(logTag+"停止服务", nil)
				return nil
			}
			t := &torrents[i]
			if err := p.processHistoryTorrent(ctx, api, state, svc, t); err != nil {
				pluginsdk.LogError(logTag+"分析种子信息时发生了错误: "+err.Error(), map[string]any{
					"downloader": svc.Name,
					"hash":       t.Hash,
				})
			}
		}
		if cfg.EnabledDelTags {
			p.delUnusedTags(ctx, api, svc)
		}
	}
	if state.noHistoryTrackerCount > 1 {
		pluginsdk.LogInfo(fmt.Sprintf("%s本轮有 %d 个 qB 种子无下载历史，无法通过 GetDownloadContext 补全全量 tracker（首个 hash=%s）；辅种站点标签可能缺失", logTag, state.noHistoryTrackerCount, state.noHistoryTrackerFirst), nil)
	}
	pluginsdk.LogInfo(logTag+"执行完成", nil)
	return nil
}

// processHistoryTorrent 处理单个种子，等价上游 _complemented_history 内层 try 块。
func (p *Plugin) processHistoryTorrent(ctx context.Context, api hostAPI, state *historyScanState, svc *downloaderService, t *torrentView) error {
	cfg := state.cfg
	key, hasKey := torrentKeyOf(*t)
	hash := strings.TrimSpace(t.Hash)
	if hash == "" {
		return nil
	}
	tags := append([]string{}, t.Tags...)
	torrentCat := ""
	if svc.isQB() {
		torrentCat = t.Category
	}

	record, err := p.lookupHistoryRecord(ctx, api, state.historyCache, hash)
	if err != nil {
		return err
	}

	var history *historyView
	if record == nil {
		if hasKey {
			if existing, ok := state.dispose[key]; ok {
				// 辅种：共享原始种子（有下载历史时）的历史视图，并清空站点名以重新识别站点。
				history = existing
				history.TorrentSite = ""
			} else {
				history = &historyView{}
			}
		} else {
			history = &historyView{}
		}
	} else {
		history = historyViewFromRecord(*record)
		if hasKey {
			state.dispose[key] = history
		}
	}

	// 种子已有任意“站点索引名”标签时，不再添加站点标签（并清空历史站点）。
	if containsAnyTag(state.indexers, tags) {
		history.TorrentSite = ""
	} else if history.TorrentSite == "" {
		// 站点名为空时遍历全部 tracker，应用映射后按域名反查站点。
		history.TorrentSite = resolveSiteFromTrackers(state.sites, state.mappings, t.Trackers)
		// qB 快照只有单 tracker；有下载历史时可经 GetDownloadContext 补齐全量 tracker 后重试。
		// 无历史辅种无法取得全量 tracker，记录受限告警（每轮首条带 hash，轮末汇总），不伪造站点。
		if history.TorrentSite == "" && svc.isQB() && hash != "" {
			if record != nil {
				dc, ctxErr := api.GetDownloadContext(ctx, hash)
				if ctxErr != nil {
					pluginsdk.LogWarn(logTag+"下载历史补全查询下载上下文失败（GetDownloadContext），无法补全 qB 全量 tracker: "+ctxErr.Error(), map[string]any{
						"downloader": svc.Name,
						"hash":       hash,
					})
				} else if dc != nil && len(dc.Trackers) > 0 {
					merged := appendUnique(t.Trackers, dc.Trackers...)
					history.TorrentSite = resolveSiteFromTrackers(state.sites, state.mappings, merged)
				}
			} else {
				if !state.noHistoryTrackerWarned {
					state.noHistoryTrackerWarned = true
					state.noHistoryTrackerFirst = hash
					pluginsdk.LogWarn(logTag+"qB 种子无下载历史记录，无法通过 GetDownloadContext 获取全量 tracker，仅按快照 tracker 解析站点: "+hash, map[string]any{
						"downloader": svc.Name,
						"hash":       hash,
					})
				}
				state.noHistoryTrackerCount++
			}
		}
		// 通过 tracker 仍无法识别站点，且媒体身份、类型、标题均为空，且未开启识别兜底 → 跳过。
		if history.TorrentSite == "" && history.MediaID == "" && history.Type == "" && history.Title == "" &&
			!(cfg.EnabledMediaTag && cfg.EnabledMediaRecognize) {
			return nil
		}
	}

	// F2：宿主在未识别/无标题路径会把 title 回退为种子资源名；仅当标题与历史/快照种子名
	// 完全一致时，按本地解析结果清洗媒体标题（解析为空则保留原值，匹配上游 metainfo.name or torrent.title）。
	// 非回退标题一律不改，避免影响已正确标题。
	fallbackTorrentName := t.Name
	if record != nil && strings.TrimSpace(record.TorrentName) != "" {
		fallbackTorrentName = record.TorrentName
	}
	history.Title = cleanFallbackMediaTitle(history.Title, fallbackTorrentName)

	// 无下载历史标题时，按资源名识别媒体标题（仅带真实身份/元数据的成功结果持久缓存；
	// 仅本地解析/空结果/识别异常不缓存，下次扫描重试）。
	if history.Title == "" && cfg.EnabledMediaTag && cfg.EnabledMediaRecognize && t.Name != "" {
		title, err := p.recognizeMediaTitle(ctx, cfg, t.Name, tags)
		if err != nil {
			// 缓存读取失败等存储异常：与上游 get_data 异常冒泡一致，本轮跳过该种子且不写缓存。
			return err
		}
		history.Title = title
	}

	// 生成待写入标签与分类。
	tagsToWrite := make([]string, 0, 2)
	if cfg.EnabledTag && history.TorrentSite != "" {
		tagsToWrite = append(tagsToWrite, generateSiteTag(history.TorrentSite, cfg.SitePrefix, state.siteAliases))
	}
	if cfg.EnabledMediaTag && history.Title != "" {
		tagsToWrite = append(tagsToWrite, generateMediaTag(history.Title, cfg.MediaPrefix))
	}

	category := ""
	if svc.isQB() && cfg.EnabledCategory && torrentCat == "" && history.Type != "" {
		var genreIDs []int
		historyType := normalizeMediaType(history.Type)
		// 仅 TMDB 主身份（显式 media_source==TMDB 且 media_id 非空）且类型为电视剧时查询 TMDB 题材
		// （对应上游 chain.tmdb_info；宿主已投影 media_source/media_id，不再用 tmdbid 推断身份）。
		if isTMDBSource(history.MediaSource) && history.MediaID != "" && historyType == "电视剧" {
			if tmdbID, convErr := strconv.Atoi(history.MediaID); convErr == nil && tmdbID > 0 {
				info, tmdbErr := api.GetTMDBMetadata(ctx, "tv", tmdbID, "")
				if tmdbErr != nil {
					pluginsdk.LogWarn(logTag+"查询 TMDB 题材失败: "+tmdbErr.Error(), map[string]any{"tmdbid": tmdbID})
				} else if info != nil {
					genreIDs = info.GenreIDs
				}
			}
		}
		category = genreIDsGetCat(cfg, history.Type, genreIDs)
	}

	// 上游 3.4.0 标签清理：站点旧标签清理仅在 enabled_tag 开启且站点名非空时执行；
	// 只清理裸站点名与「当前前缀+原站点名」两种明确旧形式（排除当前别名标签），不做后缀泛化清理。
	tagsToRemove := make([]string, 0, 3)
	existingTags := stringSet(tags)
	if len(tags) > 0 {
		if cfg.EnabledTag && history.TorrentSite != "" {
			currentSiteTag := generateSiteTag(history.TorrentSite, cfg.SitePrefix, state.siteAliases)
			originalTags := stringSet([]string{history.TorrentSite, cfg.SitePrefix + history.TorrentSite})
			delete(originalTags, currentSiteTag)
			var siteRemovals []string
			for tag := range originalTags {
				if _, exists := existingTags[tag]; exists {
					siteRemovals = append(siteRemovals, tag)
				}
			}
			sort.Strings(siteRemovals)
			tagsToRemove = append(tagsToRemove, siteRemovals...)
		}
		if history.Title != "" {
			currentMediaTag := cfg.MediaPrefix + history.Title
			if _, exists := existingTags[history.Title]; exists && history.Title != currentMediaTag {
				tagsToRemove = append(tagsToRemove, history.Title)
			}
		}
	}

	// 去除种子已经存在的标签。
	if len(tagsToWrite) > 0 && len(tags) > 0 {
		tagsToWrite = tagsMinus(tagsToWrite, existingTags)
	}
	// 分类一致则无需修改。
	if category == torrentCat {
		category = ""
	}
	// 当前种子不需要任何修改。
	if category == "" && len(tagsToWrite) == 0 && len(tagsToRemove) == 0 {
		return nil
	}

	return p.setTorrentInfo(ctx, api, svc, hash, t, tagsToWrite, category, tags, true, tagsToRemove)
}

// resolveSiteFromTrackers 应用 tracker 映射并按域名反查站点名（对应上游 L360-372）。
func resolveSiteFromTrackers(catalog *siteCatalog, mappings trackerMappingSet, trackers []string) string {
	if catalog == nil {
		return ""
	}
	for _, tracker := range trackers {
		domain := ""
		if mapped, matched := mappings.lookup(tracker); matched {
			domain = normalizeDomain(mapped)
		} else {
			domain = trackerHost(tracker)
		}
		if domain == "" {
			continue
		}
		if siteName, ok := catalog.lookupSiteByDomain(domain); ok {
			return siteName
		}
	}
	return ""
}

// lookupHistoryRecord 按 hash 查询下载历史；单轮扫描内缓存结果（值拷贝，每个种子仍构造独立视图）。
func (p *Plugin) lookupHistoryRecord(ctx context.Context, api hostAPI, cache map[string]*historyCacheEntry, hash string) (*historyRecord, error) {
	if entry, ok := cache[hash]; ok {
		if !entry.found {
			return nil, nil
		}
		record := entry.record
		return &record, nil
	}
	page, err := api.ListDownloadHistory(ctx, pluginsdk.ListDownloadHistoryRequest{
		DownloadHash: hash,
		Count:        1,
	})
	if err != nil {
		return nil, err
	}
	entry := &historyCacheEntry{}
	if page != nil && len(page.Items) > 0 {
		item := page.Items[0]
		entry.found = true
		entry.record = historyRecord{
			TorrentSite: item.TorrentSite,
			TorrentName: item.TorrentName,
			Type:        item.Type,
			Title:       item.Title,
			TMDBID:      item.TMDBID,
			MediaSource: item.MediaSource,
			MediaID:     item.MediaID,
		}
	}
	cache[hash] = entry
	if !entry.found {
		return nil, nil
	}
	record := entry.record
	return &record, nil
}

// findTorrentByHash 从下载器快照按 hash 查找种子；使用 SDK 的 hybrid/v1/v2 匹配规则（比上游精确相等更稳健）。
func findTorrentByHash(snapshot pluginsdk.DownloaderSnapshot, hash string) (torrentView, bool) {
	for _, row := range snapshot.Torrents {
		if pluginsdk.TorrentMapMatchesHash(row, hash) {
			return newTorrentView(row), true
		}
	}
	return torrentView{}, false
}

// setTorrentInfo 对应上游 _set_torrent_info：
//   - qBittorrent：先移除待删标签 → 追加新标签（/torrents/addTags 语义）→ 单独设置分类（失败时告警并重试一次，
//     宿主内部会在 409 时自动 createCategory 再重试；精确对齐上游的 remove → add → setCategory 顺序）；
//     remove/append 为 best-effort：上游不检查 qB 适配器返回值（适配器吞错返回 False），失败后仍继续后续步骤，
//     记录 WARN 并最终返回首个错误供上层日志；
//   - Transmission/rTorrent：取原始标签 ∪ 新标签 − 待删标签后整体写回（mode=set）；
//   - 非 qB 不设置分类（与上游一致）。
func (p *Plugin) setTorrentInfo(ctx context.Context, api hostAPI, svc *downloaderService, hash string, torrent *torrentView, tags []string, category string, originalTags []string, hasOriginalTags bool, tagsToRemove []string) error {
	if svc == nil || api == nil {
		return nil
	}
	hash = strings.TrimSpace(hash)
	if hash == "" {
		return nil
	}
	tags = cleanTorrentTagsForBridge(tags)
	tagsToRemove = cleanTorrentTagsForBridge(tagsToRemove)
	category = strings.TrimSpace(category)

	if torrent == nil {
		// 上游：事件路径 _torrent=None 时按 hash 重新查询下载器种子。
		snapshots, err := api.ListDownloaders(ctx)
		if err != nil {
			pluginsdk.LogError(logTag+"设置种子标签与分类时发生了错误: 通过 "+hash+" 查询不到任何种子!", nil)
			return nil
		}
		found := false
		for _, snap := range snapshots {
			if strings.TrimSpace(snap.Name) != svc.Name {
				continue
			}
			if tv, ok := findTorrentByHash(snap, hash); ok {
				torrent = &tv
				found = true
			}
			break
		}
		if !found || torrent == nil {
			pluginsdk.LogError(logTag+"设置种子标签与分类时发生了错误: 通过 "+hash+" 查询不到任何种子!", nil)
			return nil
		}
		pluginsdk.LogInfo(logTag+"设置种子标签与分类: "+hash+" 查询到 1 个种子", nil)
	}
	if torrent == nil {
		return nil
	}
	if !hasOriginalTags {
		originalTags = append([]string{}, torrent.Tags...)
		hasOriginalTags = true
	}

	var firstErr error
	recordErr := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	setTags := func(req pluginsdk.SetTorrentTagsRequest) error {
		res, err := api.SetTorrentTags(ctx, req)
		if err != nil {
			return err
		}
		if res != nil && !res.Success {
			if strings.TrimSpace(res.Message) != "" {
				return fmt.Errorf("宿主返回 success=false: %s", res.Message)
			}
			return errors.New("宿主返回 success=false")
		}
		return nil
	}

	logTags := tags
	if svc.isQB() {
		// 1) 先移除需要删除的标签（失败不中止后续步骤）。
		if len(tagsToRemove) > 0 {
			if err := setTags(pluginsdk.SetTorrentTagsRequest{
				Downloader: svc.Name,
				Hashes:     []string{hash},
				Mode:       pluginsdk.TorrentTagModeRemove,
				Tags:       tagsToRemove,
			}); err != nil {
				pluginsdk.LogWarn(logTag+"移除旧标签失败，继续后续步骤: "+err.Error(), map[string]any{
					"downloader": svc.Name,
					"hash":       hash,
				})
				recordErr(err)
			}
		}
		// 2) 再添加新标签（addTags 语义；失败仍继续设置分类）。
		if len(tags) > 0 {
			if err := setTags(pluginsdk.SetTorrentTagsRequest{
				Downloader: svc.Name,
				Hashes:     []string{hash},
				Mode:       pluginsdk.TorrentTagModeAppend,
				Tags:       tags,
			}); err != nil {
				pluginsdk.LogWarn(logTag+"追加新标签失败，继续后续步骤: "+err.Error(), map[string]any{
					"downloader": svc.Name,
					"hash":       hash,
				})
				recordErr(err)
			}
		}
		// 3) 设置分类（仅 qB；失败时记录上游同款告警并重试当前种子；宿主 SetTorrentCategory 内部会在 409 创建分类并重试）。
		if category != "" {
			cat := category
			req := pluginsdk.SetTorrentTagsRequest{
				Downloader: svc.Name,
				Hashes:     []string{hash},
				Category:   &cat,
			}
			if err := setTags(req); err != nil {
				pluginsdk.LogWarn(fmt.Sprintf("下载器 %s 种子id: %s 设置分类 %s 失败：%s, 尝试创建分类再设置 ...", svc.Name, hash, category, err.Error()), nil)
				if retryErr := setTags(req); retryErr != nil {
					pluginsdk.LogWarn(logTag+"重试设置分类仍失败: "+retryErr.Error(), map[string]any{
						"downloader": svc.Name,
						"hash":       hash,
						"category":   category,
					})
					recordErr(retryErr)
				}
			}
		}
		logTags = tags
	} else {
		// Transmission / rTorrent（以及其它非 qB 下载器）：整体设置最终标签集合。
		if len(tags) > 0 || len(tagsToRemove) > 0 {
			finalTags := appendUnique(nil, originalTags...)
			finalTags = appendUnique(finalTags, tags...)
			if len(tagsToRemove) > 0 {
				finalTags = tagsMinus(finalTags, stringSet(tagsToRemove))
			}
			finalTags = cleanTorrentTagsForBridge(finalTags)
			if err := setTags(pluginsdk.SetTorrentTagsRequest{
				Downloader: svc.Name,
				Hashes:     []string{hash},
				Mode:       pluginsdk.TorrentTagModeSet,
				Tags:       finalTags,
			}); err != nil {
				return err
			}
			logTags = finalTags
		}
	}

	message := logTag + "下载器: " + svc.Name + " 种子id: " + hash
	if len(logTags) > 0 {
		message += "  标签: " + strings.Join(logTags, ",")
	}
	if category != "" {
		message += "  分类: " + category
	}
	pluginsdk.LogWarn(message, nil)
	// 上层记录首个错误；后续步骤均已在上面 best-effort 执行。
	return firstErr
}

// cleanTorrentTagsForBridge 按宿主 SetTorrentTags 的 sanitizeDownloaderTags 规则预清洗标签：
// 去除首尾空白、丢弃空白标签与含 NUL/CR/LF 的标签、按小写去重（保留首次出现的原始大小写）。
// 防止整批标签经宿主清洗后为空导致 mode=append/remove 被 400 拒绝。
func cleanTorrentTagsForBridge(items []string) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		for _, part := range strings.Split(item, ",") {
			tag := strings.TrimSpace(part)
			if tag == "" || strings.ContainsAny(tag, "\x00\r\n") {
				continue
			}
			key := strings.ToLower(tag)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, tag)
		}
	}
	return out
}

// taskDelUnusedTags 对应上游 _task_del_unused_tags（公共服务，每 5 分钟）：
// 遍历已配置且已连接的下载器，仅 qB；用宿主 SyncDownloaderChanges 的隔离增量游标维护每下载器
// 的“RID”（对应上游 downloader_obj.qbc.sync_maindata(rid=...)）：
//   - 首次（无游标）：cursor=0 建立基线（宿主返回 full_update=true），保存 next_cursor，不清理；
//   - 之后：用上次游标拉取增量，先更新 next_cursor；full_update=true 时记录重置并跳过；
//   - removed_hashes 非空时才执行清理；
//   - 单个下载器出错记录 ERROR 并继续其它下载器。
func (p *Plugin) taskDelUnusedTags(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	stopOnLifecycle := context.AfterFunc(p.lifecycleContext(), cancelRun)
	defer stopOnLifecycle()
	ctx = runCtx
	cfg, api := p.currentConfigAndHost()
	if !cfg.EnabledDelTags || api == nil {
		return
	}
	services, ok := p.loadServices(ctx, api, cfg)
	if !ok {
		return
	}
	for _, svc := range services {
		if !svc.isQB() || ctx.Err() != nil {
			continue
		}
		p.delMu.Lock()
		if p.delCursors == nil {
			p.delCursors = map[string]int64{}
		}
		if p.delFallback == nil {
			p.delFallback = map[string]bool{}
		}
		cursor, initialized := p.delCursors[svc.Name]
		useFullFallback := p.delFallback[svc.Name]
		p.delMu.Unlock()
		if useFullFallback {
			p.delUnusedTags(ctx, api, svc)
			continue
		}
		if !initialized {
			resp, err := api.SyncDownloaderChanges(ctx, pluginsdk.SyncDownloaderChangesRequest{
				Downloader: svc.Name,
				Cursor:     0,
			})
			if err != nil {
				if p.handleSyncUnsupportedFallback(ctx, api, svc, err) {
					continue
				}
				pluginsdk.LogError(logTag+"删除未使用标签公共服务，下载器："+svc.Name+"   发生了错误: "+err.Error(), nil)
				continue
			}
			next := int64(0)
			fullUpdate := false
			if resp != nil {
				next = resp.NextCursor
				fullUpdate = resp.FullUpdate
			}
			p.delMu.Lock()
			p.delCursors[svc.Name] = next
			p.delMu.Unlock()
			pluginsdk.LogInfo(fmt.Sprintf("%s初始化删除未使用标签任务 RID for %s  full_update: %v", logTag, svc.Name, fullUpdate), nil)
			continue
		}
		resp, err := api.SyncDownloaderChanges(ctx, pluginsdk.SyncDownloaderChangesRequest{
			Downloader: svc.Name,
			Cursor:     cursor,
		})
		if err != nil {
			if p.handleSyncUnsupportedFallback(ctx, api, svc, err) {
				continue
			}
			pluginsdk.LogError(logTag+"删除未使用标签公共服务，下载器："+svc.Name+"   发生了错误: "+err.Error(), nil)
			continue
		}
		next := cursor
		fullUpdate := false
		truncated := false
		var removedHashes []string
		if resp != nil {
			next = resp.NextCursor
			fullUpdate = resp.FullUpdate
			removedHashes = resp.RemovedHashes
			truncated = resp.Truncated
		}
		p.delMu.Lock()
		p.delCursors[svc.Name] = next
		p.delMu.Unlock()
		if fullUpdate {
			pluginsdk.LogInfo(fmt.Sprintf("%s重置删除未使用标签任务 RID for %s  full_update: %v", logTag, svc.Name, fullUpdate), nil)
			continue
		}
		if len(removedHashes) > 0 || truncated {
			pluginsdk.LogInfo(fmt.Sprintf("%s删除未使用标签任务 RID for %s 发现删除种子，即将执行清理未使用标签操作！", logTag, svc.Name), nil)
			p.delUnusedTags(ctx, api, svc)
		}
	}
}

// handleSyncUnsupportedFallback 在宿主增量变更桥不支持（旧宿主未实现 #533 或返回 501 ErrUnsupportedCapability）时，
// 将对应下载器切换到全量未使用标签核对，避免每 5 分钟刷错误日志且永不清理。返回 true 表示已处理。
func (p *Plugin) handleSyncUnsupportedFallback(ctx context.Context, api hostAPI, svc *downloaderService, err error) bool {
	if !errors.Is(err, pluginsdk.ErrUnsupportedCapability) {
		return false
	}
	p.delMu.Lock()
	if p.delFallback == nil {
		p.delFallback = map[string]bool{}
	}
	p.delFallback[svc.Name] = true
	delete(p.delCursors, svc.Name)
	p.delMu.Unlock()
	pluginsdk.LogWarn(logTag+"宿主不支持 qB 增量变更桥（ErrUnsupportedCapability），降级为全量核对未使用标签: "+svc.Name, nil)
	p.delUnusedTags(ctx, api, svc)
	return true
}

// unusedTagDeleteBatchSize 对齐宿主单次 DeleteDownloaderTags 上限（MaxDownloaderDeleteTags=500）。
// 超过上限时插件分块调用并逐块记录，避免整批被宿主拒绝而一个都不删。
const unusedTagDeleteBatchSize = 500

// maxDownloaderDeleteTagRunes 对齐宿主 DeleteDownloaderTags 单标签最大字符数（MaxDownloaderTagLength=128）。
const maxDownloaderDeleteTagRunes = 128

// filterHostDeletableTags 预过滤会被宿主 validateDownloaderDeleteTags 以 400 拒绝的标签：
// 宿主拒绝任一项即整批失败（包括含逗号、含控制字符、空串或超过 128 rune 的标签）。
// 注意 ListDownloaderTags 投影只过滤控制字符/空白，并不剔除逗号与超长标签，因此必须在此预过滤。
func filterHostDeletableTags(tags []string) (valid []string, skipped int) {
	out := make([]string, 0, len(tags))
	seen := make(map[string]struct{}, len(tags))
	for _, raw := range tags {
		tag := strings.TrimSpace(raw)
		if tag == "" || strings.Contains(tag, ",") || utf8.RuneCountInString(tag) > maxDownloaderDeleteTagRunes ||
			strings.IndexFunc(tag, unicode.IsControl) >= 0 {
			skipped++
			continue
		}
		if _, dup := seen[tag]; dup {
			continue
		}
		seen[tag] = struct{}{}
		out = append(out, tag)
	}
	return out, skipped
}

// delUnusedTags 对应上游 _del_unused_tags：每轮补全结束后按配置调用（仅 qB），
// 也可由 taskDelUnusedTags 在增量游标发现删种后调用：
//   - ListDownloaderTags 取全部标签定义；空则记录“当前没有任何标签，跳过”；
//   - 重新 ListDownloaders 取该下载器最新快照（避免把本轮刚写入的新标签误判为未使用），
//     取不到/无种子则记录“查询不到任何种子”并跳过；
//   - 汇总种子已用标签（torrentView.Tags），计算未使用集合；
//   - 按 ≤500 分块调用 DeleteDownloaderTags{Downloader, Tags: chunk, UnusedOnly: true}
//     （宿主会保护在用标签）；逐块记录 Deleted/Skipped，单块错误记录 ERROR 后继续后续块。
func (p *Plugin) delUnusedTags(ctx context.Context, api hostAPI, svc *downloaderService) {
	if svc == nil || !svc.isQB() || api == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tagResp, err := api.ListDownloaderTags(ctx, svc.Name)
	if err != nil {
		if errors.Is(err, pluginsdk.ErrUnsupportedCapability) {
			pluginsdk.LogWarn(logTag+"宿主不支持 qB 标签清册查询，跳过删除未使用标签操作: "+err.Error(), nil)
			return
		}
		pluginsdk.LogError(logTag+"删除所有未被任何种子使用的标签时发生了错误: "+err.Error(), nil)
		return
	}
	var allTags []string
	if tagResp != nil {
		allTags = tagResp.Tags
	}
	allTags, skippedInvalid := filterHostDeletableTags(allTags)
	if skippedInvalid > 0 {
		pluginsdk.LogWarn(logTag+"下载器: "+svc.Name+" 有 "+strconv.Itoa(skippedInvalid)+" 个标签不符合宿主删除清册校验（含逗号/控制字符/超长），已跳过以防整批 400 失败", nil)
	}
	if len(allTags) == 0 {
		pluginsdk.LogInfo(logTag+"下载器: "+svc.Name+" 当前没有任何标签，跳过删除未使用标签操作", nil)
		return
	}
	if tagResp != nil && tagResp.Truncated {
		pluginsdk.LogWarn(logTag+"下载器: "+svc.Name+" 标签清册被宿主截断（total="+strconv.Itoa(tagResp.Total)+"），仅按返回的标签清理", nil)
	}
	// 上游 _del_unused_tags 未传入 torrents 时会重新 get_torrents()；这里同样刷新快照，
	// 避免把本轮刚写入的新标签误判为“未使用”而立即删除。
	snapshots, err := api.ListDownloaders(ctx)
	if err != nil {
		pluginsdk.LogWarn(logTag+"删除所有未被任何种子使用的标签时发生了错误或查询不到任何种子!", nil)
		return
	}
	var fresh *downloaderService
	for _, snap := range snapshots {
		if strings.TrimSpace(snap.Name) == svc.Name {
			fresh = &downloaderService{Name: snap.Name, Type: snap.Type, Snapshot: snap}
			break
		}
	}
	if fresh == nil || !fresh.isQB() {
		pluginsdk.LogWarn(logTag+"删除所有未被任何种子使用的标签时发生了错误或查询不到任何种子!", nil)
		return
	}
	torrents := fresh.torrents()
	if len(torrents) == 0 {
		pluginsdk.LogWarn(logTag+"删除所有未被任何种子使用的标签时发生了错误或查询不到任何种子!", nil)
		return
	}
	pluginsdk.LogInfo(fmt.Sprintf("%s删除所有未被任何种子使用的标签: %s 查询到 %d 个种子", logTag, svc.Name, len(torrents)), nil)
	used := map[string]struct{}{}
	for _, t := range torrents {
		for _, tag := range t.Tags {
			used[tag] = struct{}{}
		}
	}
	unused := make([]string, 0, len(allTags))
	for _, tag := range allTags {
		if _, ok := used[tag]; !ok {
			unused = append(unused, tag)
		}
	}
	if len(unused) == 0 {
		return
	}
	batchCount := (len(unused) + unusedTagDeleteBatchSize - 1) / unusedTagDeleteBatchSize
	for start := 0; start < len(unused); start += unusedTagDeleteBatchSize {
		end := start + unusedTagDeleteBatchSize
		if end > len(unused) {
			end = len(unused)
		}
		batch := unused[start:end]
		batchNo := start/unusedTagDeleteBatchSize + 1
		delResp, err := api.DeleteDownloaderTags(ctx, pluginsdk.DeleteDownloaderTagsRequest{
			Downloader: svc.Name,
			Tags:       batch,
			UnusedOnly: true,
		})
		if err != nil {
			pluginsdk.LogError(logTag+"删除所有未被任何种子使用的标签时发生了错误: "+err.Error(), map[string]any{
				"downloader":  svc.Name,
				"batch":       batchNo,
				"batch_count": batchCount,
			})
			continue
		}
		deleted := batch
		var skipped []string
		if delResp != nil {
			if !delResp.Success {
				pluginsdk.LogWarn(logTag+"删除所有未被任何种子使用的标签返回未成功（success=false）: "+delResp.Message, map[string]any{
					"downloader":  svc.Name,
					"batch":       batchNo,
					"batch_count": batchCount,
				})
			}
			if delResp.Deleted != nil {
				deleted = uniqueNonEmpty(delResp.Deleted...)
			}
			skipped = uniqueNonEmpty(delResp.Skipped...)
		}
		message := fmt.Sprintf("%s删除所有未被任何种子使用的标签（第 %d/%d 批）: %s", logTag, batchNo, batchCount, strings.Join(deleted, ","))
		if len(skipped) > 0 {
			message += "（宿主跳过在用标签: " + strings.Join(skipped, ",") + "）"
		}
		pluginsdk.LogInfo(message, nil)
	}
}

// recognizeMediaTitle 对应上游 _recognize_media_title：
// 本地解析 name/year/type → 按 Python 兼容键查 MediaTitleCacheV2 → 未命中调用宿主识别 → 按识别信号缓存
// → 按 [title, *names] 顺序沿用种子已有别名标签。
// 其中的“本地解析”由插件侧轻量解析器近似 MetaInfo（Neo 未提供独立本地解析 API），仅决定缓存身份；
// 实际识别由宿主 RecognizeMedia 完成。
//
// 识别语义（宿主 v1.0.17 #552，直接消费 Recognized/Degraded/ErrorCode）：
//   - Recognized=true：命中真实元数据身份，缓存 {"title", "names"} 并返回标题；
//     若已识别但标题为空，按上游写入 {} 空结果（避免每轮重复识别），不打剧名标签；
//   - Recognized=false && Degraded=true：元数据瞬时异常/不可用，记录 WARN（含 error_code），
//     不写缓存、返回空，下一轮扫描重试；
//   - Recognized=false && Degraded=false：确认无匹配（含仅本地解析），写入 {} 负缓存并返回空；
//   - 宿主 error：记录 ERROR，不写缓存，下一轮扫描重试。
//
// 缓存命中 {}（含旧版空结果）视为负缓存命中，直接返回空且不再重复识别；旧版非空标题缓存继续兼容使用。
func (p *Plugin) recognizeMediaTitle(ctx context.Context, cfg Config, torrentName string, torrentTags []string) (string, error) {
	if strings.TrimSpace(torrentName) == "" {
		return "", nil
	}
	meta := parseTorrentMeta(torrentName)
	name := strings.TrimSpace(meta.Name)
	if name == "" {
		return "", nil
	}
	cacheKey := mediaTitleCacheKey(name, meta.Year, meta.Type)

	p.cacheMu.Lock()
	defer p.cacheMu.Unlock()
	if err := p.ensureTitleCacheLocked(ctx); err != nil {
		// 与上游 get_data 异常冒泡一致：本轮跳过该种子，不写缓存，下次扫描重试。
		return "", err
	}

	entry, exists := p.titleCache[cacheKey]
	if exists {
		if title, _ := cacheEntryTitleAndNames(entry); title == "" {
			// 负缓存命中（确认无匹配的 {} 或旧版空条目）：直接按无匹配返回，不删除、不重新识别。
			return "", nil
		}
	}
	if !exists {
		api := p.currentHost()
		if api == nil {
			return "", nil
		}
		req := pluginsdk.MediaRecognizeRequest{Title: torrentName}
		if meta.Year != "" {
			req.Year = meta.Year
		}
		switch meta.Type {
		case "电视剧":
			req.MediaType = "电视剧"
		case "电影":
			req.MediaType = "电影"
		}
		resp, err := api.RecognizeMedia(ctx, req)
		if err != nil {
			// 暂时性服务异常不永久记为未识别，后续扫描仍可重试。
			pluginsdk.LogError(logTag+"识别媒体标题失败: "+torrentName+" "+err.Error(), nil)
			return "", nil
		}
		if resp == nil {
			pluginsdk.LogWarn(logTag+"媒体识别返回空响应，按瞬时异常处理（不缓存，下次扫描重试）: "+torrentName, nil)
			return "", nil
		}
		switch {
		case resp.Recognized:
			title := strings.TrimSpace(resp.Title)
			if title == "" {
				// 上游：recognize_media 有结果但 title 为空时缓存 {}（避免每轮重复识别），不打标签。
				pluginsdk.LogWarn(logTag+"媒体识别已命中但缺少标题，写入空结果缓存: "+torrentName, nil)
				p.titleCache[cacheKey] = map[string]any{}
			} else {
				names := uniqueNonEmpty(strings.TrimSpace(resp.Title), strings.TrimSpace(resp.EnTitle), strings.TrimSpace(resp.OriginalTitle))
				p.titleCache[cacheKey] = map[string]any{"title": title, "names": names}
			}
			// 上游每次保存整份缓存；save_data 异常会跳过该种子且不写标签，这里同样回滚内存条目后返回错误。
			if err := p.persistTitleCacheLocked(ctx); err != nil {
				delete(p.titleCache, cacheKey)
				pluginsdk.LogWarn(logTag+"保存媒体标题缓存失败，本轮跳过该种子且不写标签: "+err.Error(), nil)
				return "", err
			}
			entry = p.titleCache[cacheKey]
		case resp.Degraded:
			// 元数据瞬时异常/不可用：不缓存，下一次扫描重试。
			pluginsdk.LogWarn(logTag+"媒体识别元数据暂时不可用（degraded，error_code="+resp.ErrorCode+"），按未识别处理（不缓存，下次扫描重试）: "+torrentName, nil)
			return "", nil
		default:
			// 确认无匹配（含仅本地解析）：与上游一致写入 {} 负缓存，避免每轮重复调用识别接口。
			pluginsdk.LogDebug(logTag+"媒体识别确认无匹配，写入空结果缓存: "+torrentName, nil)
			p.titleCache[cacheKey] = map[string]any{}
			if err := p.persistTitleCacheLocked(ctx); err != nil {
				delete(p.titleCache, cacheKey)
				pluginsdk.LogWarn(logTag+"保存媒体标题缓存失败，本轮跳过该种子且不写标签: "+err.Error(), nil)
				return "", err
			}
			return "", nil
		}
	}

	title, names := cacheEntryTitleAndNames(entry)
	if title == "" {
		return "", nil
	}
	// 每颗种子各自沿用已有标签，不把某颗种子的标签选择传播到其它种子。
	for _, alias := range append([]string{title}, names...) {
		if alias == "" {
			continue
		}
		if containsString(torrentTags, alias) || containsString(torrentTags, generateMediaTag(alias, cfg.MediaPrefix)) {
			return alias, nil
		}
	}
	return title, nil
}

// cacheEntryTitleAndNames 解析缓存条目（兼容 KV JSON 解码后的 []any/[]string 与旧数据）。
func cacheEntryTitleAndNames(entry any) (string, []string) {
	entryMap, ok := entry.(map[string]any)
	if !ok || entryMap == nil {
		return "", nil
	}
	title, _ := entryMap["title"].(string)
	if strings.TrimSpace(title) == "" {
		return "", nil
	}
	names := []string{}
	switch v := entryMap["names"].(type) {
	case []string:
		names = uniqueNonEmpty(v...)
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				parts = append(parts, s)
			}
		}
		names = uniqueNonEmpty(parts...)
	}
	return title, names
}

// resetTitleCache 清空进程内标题缓存并标记未加载（供测试显式重置）。
// 运行期状态 KV 每进程首载后内存为准，Init 不调用本函数；KV 读取失败保护仍由
// ensureTitleCacheLocked 负责（读取失败不置 loaded、不用空缓存覆盖持久缓存）。
func (p *Plugin) resetTitleCache() {
	p.cacheMu.Lock()
	p.titleCache = map[string]any{}
	p.titleCacheLoaded = false
	p.cacheMu.Unlock()
}

// ensureTitleCacheLocked 惰性加载 MediaTitleCacheV2；调用方需持有 cacheMu。
// 仅在 KVGet 成功（err==nil，found 真/假均算成功）后才置 titleCacheLoaded=true；
// 读取失败时保持未加载，本轮跳过识别且不写缓存，避免用仅含新条目的缓存覆盖持久缓存（A4）。
func (p *Plugin) ensureTitleCacheLocked(ctx context.Context) error {
	if p.titleCacheLoaded {
		return nil
	}
	if p.titleCache == nil {
		p.titleCache = map[string]any{}
	}
	api := p.currentHost()
	if api == nil {
		return fmt.Errorf("宿主能力不可用")
	}
	var raw map[string]any
	found, err := api.KVGet(ctx, mediaTitleCacheKVKey, &raw)
	if err != nil {
		pluginsdk.LogWarn(logTag+"读取媒体标题缓存失败，本轮跳过识别且不写缓存: "+err.Error(), nil)
		return err
	}
	p.titleCacheLoaded = true
	if !found || raw == nil {
		return nil
	}
	p.titleCache = raw
	return nil
}

// persistTitleCacheLocked 将整份缓存持久化；失败时返回错误（对齐上游 save_data 异常），
// 由调用方回滚内存条目并跳过该种子。调用方需持有 cacheMu。
func (p *Plugin) persistTitleCacheLocked(ctx context.Context) error {
	api := p.currentHost()
	if api == nil {
		return fmt.Errorf("宿主能力不可用")
	}
	if err := api.KVSet(ctx, mediaTitleCacheKVKey, p.titleCache); err != nil {
		return err
	}
	return nil
}
