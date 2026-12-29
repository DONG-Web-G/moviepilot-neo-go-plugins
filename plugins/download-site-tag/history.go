package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const mediaSourceTMDB = "themoviedb"

// historyRecord 是下载历史里插件需要的字段（宿主 DTO 白名单投影）。
type historyRecord struct {
	TorrentSite string
	Type        string
	Title       string
	TMDBID      int
}

// historyView 对应上游 _DownloadHistoryView：避免修改宿主记录，同时可被辅种共享（指针别名语义）。
type historyView struct {
	TorrentSite string
	MediaID     string
	Type        string
	Title       string
	MediaSource string
	TMDBID      int
}

// historyViewFromRecord 复刻上游 _DownloadHistoryView.from_record：
// 媒体身份必须成对有效；Neo 下载历史无 media_source/media_id，仅能以 tmdbid>0 推断 TMDB 主身份，
// 该差异已记录在 _port-upstream/downloadsitetag_host_gaps.md。
func historyViewFromRecord(rec historyRecord) *historyView {
	view := &historyView{
		TorrentSite: rec.TorrentSite,
		Type:        rec.Type,
		Title:       rec.Title,
		TMDBID:      rec.TMDBID,
	}
	if rec.TMDBID > 0 {
		view.MediaSource = mediaSourceTMDB
		view.MediaID = strconv.Itoa(rec.TMDBID)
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
	indexers     map[string]struct{}
	mappings     trackerMappingSet
	dispose      map[torrentKey]*historyView
	historyCache map[string]*historyCacheEntry
}

func newHistoryScanState(cfg Config, sites *siteCatalog) *historyScanState {
	return &historyScanState{
		cfg:          cfg,
		sites:        sites,
		indexers:     sites.indexerSet(cfg.SitePrefix),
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
		// 通过 tracker 仍无法识别站点，且媒体身份、类型、标题均为空，且未开启识别兜底 → 跳过。
		if history.TorrentSite == "" && history.MediaID == "" && history.Type == "" && history.Title == "" &&
			!(cfg.EnabledMediaTag && cfg.EnabledMediaRecognize) {
			return nil
		}
	}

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
		tagsToWrite = append(tagsToWrite, generateSiteTag(history.TorrentSite, cfg.SitePrefix))
	}
	if cfg.EnabledMediaTag && history.Title != "" {
		tagsToWrite = append(tagsToWrite, generateMediaTag(history.Title, cfg.MediaPrefix))
	}

	category := ""
	if svc.isQB() && cfg.EnabledCategory && torrentCat == "" && history.Type != "" {
		var genreIDs []int
		historyType := normalizeMediaType(history.Type)
		// 仅 TMDB 主身份且类型为电视剧时查询 TMDB 题材（对应上游 chain.tmdb_info）。
		if history.MediaSource == mediaSourceTMDB && history.MediaID != "" && historyType == "电视剧" {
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

	// 清理“裸站点名/裸剧名”旧形式标签（仅在配置前缀时才会成为旧形式；不做 endswith 泛化清理）。
	tagsToRemove := make([]string, 0, 2)
	existingTags := stringSet(tags)
	if len(tags) > 0 {
		if history.TorrentSite != "" {
			currentSiteTag := cfg.SitePrefix + history.TorrentSite
			if _, exists := existingTags[history.TorrentSite]; exists && history.TorrentSite != currentSiteTag {
				tagsToRemove = append(tagsToRemove, history.TorrentSite)
			}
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
			Type:        item.Type,
			Title:       item.Title,
			TMDBID:      item.TMDBID,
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
	tags = uniqueNonEmpty(tags...)
	tagsToRemove = uniqueNonEmpty(tagsToRemove...)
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

	logTags := tags
	if svc.isQB() {
		// 1) 先移除需要删除的标签（失败不中止后续步骤）。
		if len(tagsToRemove) > 0 {
			if _, err := api.SetTorrentTags(ctx, pluginsdk.SetTorrentTagsRequest{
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
			if _, err := api.SetTorrentTags(ctx, pluginsdk.SetTorrentTagsRequest{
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
		// 3) 设置分类（仅 qB；失败时记录上游同款告警并重试当前种子）。
		if category != "" {
			cat := category
			req := pluginsdk.SetTorrentTagsRequest{
				Downloader: svc.Name,
				Hashes:     []string{hash},
				Category:   &cat,
			}
			if _, err := api.SetTorrentTags(ctx, req); err != nil {
				pluginsdk.LogWarn(fmt.Sprintf("下载器 %s 种子id: %s 设置分类 %s 失败：%s, 尝试创建分类再设置 ...", svc.Name, hash, category, err.Error()), nil)
				if _, retryErr := api.SetTorrentTags(ctx, req); retryErr != nil {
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
			if _, err := api.SetTorrentTags(ctx, pluginsdk.SetTorrentTagsRequest{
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

// warnUnusedTagsUnsupported 输出一次明确的降级提示（避免每 5 分钟刷屏）。
func (p *Plugin) warnUnusedTagsUnsupported() {
	p.delWarnOnce.Do(func() {
		pluginsdk.LogWarn(logTag+"自动删除未使用标签已启用，但当前宿主未提供标签定义清册/删除能力（ListDownloaderTags/DeleteDownloaderTags；见 Issue #533 与 _port-upstream/downloadsitetag_host_gaps.md），已诚实跳过清理；配置、5 分钟任务与扫描后清理代码路径均保留。", nil)
	})
}

// taskDelUnusedTags 对应上游 _task_del_unused_tags（公共服务，每 5 分钟）：
// 宿主提供标签清册扩展时，以“种子 hash 快照差集”近似 qB RID 的 torrents_removed 触发条件：
// 首次仅建立基线，之后发现种子被删除时触发清理。宿主未提供扩展时只输出一次降级告警。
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
	cleaner, supported := api.(tagDefinitionHost)
	if !supported {
		// 当前宿主无标签定义清册/删除能力：直接诚实降级，避免每 5 分钟做一次无意义的重快照采集。
		p.warnUnusedTagsUnsupported()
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
		current := map[string]struct{}{}
		for _, t := range svc.torrents() {
			hash := strings.ToLower(strings.TrimSpace(t.Hash))
			if hash != "" {
				current[hash] = struct{}{}
			}
		}
		p.delMu.Lock()
		prev, initialized := p.delSeen[svc.Name]
		if !initialized {
			p.delSeen[svc.Name] = current
			p.delMu.Unlock()
			// 近似上游 rid=0 首次同步：只建立基线，不清理。
			pluginsdk.LogInfo(logTag+"初始化删除未使用标签任务基线 for "+svc.Name+"（快照差集等价 RID 基线）", nil)
			continue
		}
		removed := false
		for hash := range prev {
			if _, stillThere := current[hash]; !stillThere {
				removed = true
				break
			}
		}
		p.delSeen[svc.Name] = current
		p.delMu.Unlock()
		if removed {
			pluginsdk.LogInfo(logTag+"删除未使用标签任务 for "+svc.Name+" 发现删除种子，即将执行清理未使用标签操作！", nil)
			p.delUnusedTagsWithCleaner(ctx, svc, cleaner)
		}
	}
}

// delUnusedTags 对应上游 _del_unused_tags：每轮补全结束后按配置调用（仅 qB）。
func (p *Plugin) delUnusedTags(ctx context.Context, api hostAPI, svc *downloaderService) {
	if svc == nil || !svc.isQB() {
		return
	}
	cleaner, supported := api.(tagDefinitionHost)
	if !supported || cleaner == nil {
		p.warnUnusedTagsUnsupported()
		return
	}
	// 上游 _del_unused_tags 未传入 torrents 时会重新 get_torrents()；这里同样刷新快照，
	// 避免把本轮刚写入的新标签误判为“未使用”而立即删除。
	snapshots, err := api.ListDownloaders(ctx)
	if err != nil {
		pluginsdk.LogError(logTag+"删除所有未被任何种子使用的标签时发生了错误: "+err.Error(), nil)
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
	p.delUnusedTagsWithCleaner(ctx, fresh, cleaner)
}

func (p *Plugin) delUnusedTagsWithCleaner(ctx context.Context, svc *downloaderService, cleaner tagDefinitionHost) {
	if svc == nil || !svc.isQB() || cleaner == nil {
		return
	}
	allTags, err := cleaner.ListDownloaderTags(ctx, svc.Name)
	if err != nil {
		pluginsdk.LogError(logTag+"删除所有未被任何种子使用的标签时发生了错误: "+err.Error(), nil)
		return
	}
	allTags = uniqueNonEmpty(allTags...)
	if len(allTags) == 0 {
		pluginsdk.LogInfo(logTag+"下载器: "+svc.Name+" 当前没有任何标签，跳过删除未使用标签操作", nil)
		return
	}
	torrents := svc.torrents()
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
	if err := cleaner.DeleteDownloaderTags(ctx, svc.Name, unused); err != nil {
		pluginsdk.LogError(logTag+"删除所有未被任何种子使用的标签时发生了错误: "+err.Error(), nil)
		return
	}
	pluginsdk.LogInfo(logTag+"删除所有未被任何种子使用的标签: "+strings.Join(unused, ","), nil)
}

// recognizeMediaTitle 对应上游 _recognize_media_title：
// 本地解析 name/year/type → 按 Python 兼容键查 MediaTitleCacheV2 → 未命中调用宿主识别 → 成功时持久缓存
// → 按 [title, *names] 顺序沿用种子已有别名标签。
// 其中的“本地解析”由插件侧轻量解析器近似 MetaInfo（Neo 未提供独立本地解析 API），仅决定缓存身份；
// 实际识别由宿主 RecognizeMedia 完成。
//
// 成功判据（A1 过渡方案）：目标宿主 Recognize 在元数据识别失败/出错时仍返回本地解析标题（TMDBID=0、
// 无身份/元数据字段），因此不能仅按 Title 非空判成功；改由 mediaRecognizeResponseHasIdentity 判断。
// 仅本地解析结果/空结果/宿主错误均视为未识别：不写缓存、不打剧名标签，下次扫描重试。这与上游
// “无命中缓存 {}”不同（避免把宿主瞬时错误永久负缓存），宿主补齐 recognized 信号后再评估恢复。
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
			// 旧版空结果负缓存（{}）：新语义不再保留负缓存，删除后重新识别一次。
			delete(p.titleCache, cacheKey)
			exists = false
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
		if !mediaRecognizeResponseHasIdentity(resp) {
			// 仅本地解析标题/无身份无元数据：视为未识别，不写缓存，下一轮扫描重试。
			pluginsdk.LogDebug(logTag+"媒体识别未返回真实身份或元数据，按未识别处理（不缓存，下次扫描重试）: "+torrentName, nil)
			return "", nil
		}
		title := strings.TrimSpace(resp.Title)
		if title == "" {
			// 有身份/元数据但无标题：同样无法打剧名标签，不缓存，等待后续扫描重试。
			pluginsdk.LogWarn(logTag+"媒体识别返回身份/元数据但缺少标题，按未识别处理（不缓存）: "+torrentName, nil)
			return "", nil
		}
		names := uniqueNonEmpty(strings.TrimSpace(resp.Title), strings.TrimSpace(resp.EnTitle), strings.TrimSpace(resp.OriginalTitle))
		p.titleCache[cacheKey] = map[string]any{"title": title, "names": names}
		// 上游每次保存整份缓存；仅成功结果写入。
		p.persistTitleCacheLocked(ctx)
		entry = p.titleCache[cacheKey]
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

// mediaRecognizeResponseHasIdentity 判断宿主 MediaRecognizeResponse 是否带有真实媒体身份或元数据。
//
// 目标宿主 Recognize 在元数据识别失败时会返回本地解析结果（Title/EnTitle/Year/Type/季集/编码等），
// TMDBID=0 且无身份/元数据字段；这些字段与上游 recognize_media 无命中返回 None 的语义不同。
// 在宿主提供 recognized 信号前，以 TMDBID/IMDBID/DoubanID 或真实元数据字段（OriginalTitle/Overview/
// Poster/Backdrop/Genres/GenreIDs/VoteAverage/NumberOfSeasons/Seasons/Category/Extra 等）作为成功判据，
// 仅 Title/EnTitle/Year/Type/季集/编码等本地解析字段不算。
func mediaRecognizeResponseHasIdentity(resp *pluginsdk.MediaRecognizeResponse) bool {
	if resp == nil {
		return false
	}
	if resp.TMDBID > 0 || strings.TrimSpace(resp.IMDBID) != "" || strings.TrimSpace(resp.DoubanID) != "" {
		return true
	}
	if strings.TrimSpace(resp.OriginalTitle) != "" || strings.TrimSpace(resp.Poster) != "" ||
		strings.TrimSpace(resp.Backdrop) != "" || strings.TrimSpace(resp.Overview) != "" ||
		resp.VoteAverage > 0 || resp.NumberOfSeasons > 0 || len(resp.Seasons) > 0 ||
		len(resp.Genres) > 0 || len(resp.GenreIDs) > 0 || strings.TrimSpace(resp.Category) != "" ||
		len(resp.Extra) > 0 {
		return true
	}
	return false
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

// persistTitleCacheLocked 将整份缓存持久化；调用方需持有 cacheMu。
func (p *Plugin) persistTitleCacheLocked(ctx context.Context) {
	api := p.currentHost()
	if api == nil {
		return
	}
	if err := api.KVSet(ctx, mediaTitleCacheKVKey, p.titleCache); err != nil {
		pluginsdk.LogWarn(logTag+"保存媒体标题缓存失败: "+err.Error(), nil)
	}
}
