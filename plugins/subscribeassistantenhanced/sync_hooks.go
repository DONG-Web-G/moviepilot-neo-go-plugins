package main

// Neo Phase 3 同步链式钩子（v1.0.15+ 宿主已内置，默认单插件超时 3s、全部在宿主锁外派发）。
// 本文件将上游 EventProxy 的核心同步域映射到宿主钩子：
//   - SubscribeEpisodesRefresh → volatility.record(F) + SiteEpisodesRefreshHandler.handle_refresh(S 扩集租约)
//   - ResourceSelection → 洗版下载串行控制 + 识别增强过滤/空池保护 + 近期删除指纹拦截 + 站点证据采样
//   - ResourceSubmit → 自动订阅提交前按真实 info_hash 二次校验删除指纹（手动指定无 SubscribeID 时不拦截）
//   - ResourceDownload → 正式下载前写无 hash 下载待定，覆盖 DownloadAdded 空窗；执行 Stage 1 清源事务
//   - TransferIntercept → 整理落盘前按快照删除旧目标媒体文件（Stage 2），避免 transfer.complete 误删刚入库的新文件
//
// 钩子内所有宿主桥/TMDB/二次识别调用共用同一 2.4s 内部上下文预算，超时/异常一律 fail-open（小于宿主 3s 超时）。

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const syncHookBudget = 2400 * time.Millisecond

func subscribeRecordFromHookSnapshot(d pluginsdk.SubscribeLifecycleEventData) *SubscribeRecord {
	sub := &SubscribeRecord{
		ID: d.SubscribeID, Name: d.Name, Year: d.Year, Type: d.Type,
		TMDBID: d.TMDBID, IMDBID: d.IMDBID, DoubanID: d.DoubanID, BangumiID: d.BangumiID,
		MediaSource: d.MediaSource, MediaID: d.MediaID, Season: d.Season,
		State: d.State, ManualTotalEpisode: d.ManualTotalEpisode,
		SavePath: d.SavePath, Downloader: d.Downloader, Username: d.Username,
		Filter: d.Filter, Sites: append([]int64(nil), d.Sites...),
		BestVersion: d.BestVersion, BestVersionFull: d.BestVersionFull,
		Poster: d.Poster, Date: d.Date, LastUpdate: d.LastUpdate,
		ArchiveReason: strings.TrimSpace(d.ArchiveReason),
	}
	if d.BestVersionTimeoutDays != nil {
		days := *d.BestVersionTimeoutDays
		sub.BestVersionTimeoutDays = &days
	}
	// 兼容某些编译环境 SubscribeLifecycleEventData 的 SubscribeID 字段名
	if sub.ID <= 0 {
		sub.ID = d.SubscribeID
	}
	if d.TotalEpisode != nil {
		sub.TotalEpisode = *d.TotalEpisode
	}
	if d.StartEpisode != nil {
		sub.StartEpisode = *d.StartEpisode
	}
	if d.LackEpisode != nil {
		sub.LackEpisode = *d.LackEpisode
	}
	if eg := strings.TrimSpace(d.EpisodeGroup); eg != "" {
		sub.EpisodeGroup = &eg
	}
	return sub
}

// ---------------- 1. subscribe.episodes_refresh ----------------

func (p *Plugin) OnSubscribeEpisodesRefresh(ctx context.Context, req pluginsdk.SubscribeEpisodesRefreshRequest) (pluginsdk.SubscribeEpisodesRefreshResponse, error) {
	cfg := p.currentConfig()
	if !cfg.Enabled || p.store == nil {
		return pluginsdk.SubscribeEpisodesRefreshResponse{}, nil
	}
	p.refreshHookSeen.Store(true)
	hctx, cancel := context.WithTimeout(ctx, syncHookBudget)
	defer cancel()

	sub := subscribeRecordFromHookSnapshot(req.Subscribe)
	if sub.ID > 0 && p.api != nil {
		if live, err := p.api.GetSubscribe(hctx, sub.ID); err == nil && live != nil {
			sub = live
		}
	}
	if sub.ID <= 0 || resolveSubscribeMediaType(sub) == MediaTypeUnknown {
		return pluginsdk.SubscribeEpisodesRefreshResponse{}, nil
	}
	now := p.now()
	p.markRefreshHookSub(sub.ID, now)
	currentTotal := req.ResolvedTotalEpisode
	if currentTotal <= 0 {
		currentTotal = req.TotalEpisode
	}
	// F：上游在站点证据消费之前记录本次刷新当前总集数。
	if cfg.VolatilityEnabled && currentTotal > 0 {
		recordVolatility(hctx, p.store, currentTotal, sub, cfg.VolatilityWindowSeconds(), float64(now.Unix()))
	}
	if !cfg.SiteTotalProbeEnabled {
		clearAllSiteLeases(hctx, p.store)
		return pluginsdk.SubscribeEpisodesRefreshResponse{}, nil
	}
	// _event_identity_matches：事件显式携带的季/来源/ID 与订阅不一致时不消费。
	dto := req.Subscribe
	if dto.Season != nil && sub.Season != nil && *dto.Season != *sub.Season {
		return pluginsdk.SubscribeEpisodesRefreshResponse{}, nil
	}
	if strings.TrimSpace(dto.MediaSource) != "" && !strings.EqualFold(strings.TrimSpace(dto.MediaSource), strings.TrimSpace(sub.MediaSource)) {
		return pluginsdk.SubscribeEpisodesRefreshResponse{}, nil
	}
	if strings.TrimSpace(dto.MediaID) != "" && strings.TrimSpace(dto.MediaID) != strings.TrimSpace(sub.MediaID) {
		return pluginsdk.SubscribeEpisodesRefreshResponse{}, nil
	}

	mi := &MediaInfo{
		Type: MediaTypeTV, Status: strings.TrimSpace(req.SeriesStatus),
		TMDBFound:   strings.TrimSpace(req.SeriesStatus) != "",
		MediaSource: sub.MediaSource, MediaID: sub.MediaID,
	}
	total, reason, ok := p.siteRefreshLeaseDecision(hctx, sub, mi, currentTotal, cfg, now)
	if !ok {
		return pluginsdk.SubscribeEpisodesRefreshResponse{}, nil
	}
	out := total
	return pluginsdk.SubscribeEpisodesRefreshResponse{
		Override: true, TotalEpisode: &out, Source: "站点集数探测", Reason: reason,
	}, nil
}

// siteRefreshLeaseDecision 复刻上游 SiteEpisodesRefreshHandler.handle_refresh 的状态机；
// 宿主收到返回后负责把 total_episode 应用到本次刷新结果并刷新进度，插件不直接写订阅表。
func (p *Plugin) siteRefreshLeaseDecision(ctx context.Context, sub *SubscribeRecord, mi *MediaInfo, currentTotal int, cfg Config, now time.Time) (int, string, bool) {
	if !cfg.SiteTotalProbeEnabled || sub == nil || sub.ID <= 0 {
		return 0, "", false
	}
	sid := strconv.FormatInt(sub.ID, 10)
	ident := makeSiteIdentity(sub)
	task, _ := p.store.GetSubscribeTask(ctx, sub.ID)
	clearRow := func() {
		_ = p.store.UpdateSiteEvidence(ctx, func(m map[string]SiteEvidenceRow) bool {
			if _, ok := m[sid]; !ok {
				return false
			}
			delete(m, sid)
			return true
		})
	}
	markApplied := func(appliedTotal, baseTotal int, reason string) {
		_ = p.store.UpdateSiteEvidence(ctx, func(m map[string]SiteEvidenceRow) bool {
			r := m[sid]
			// 上游 mark_applied：applied_total 未变化时保留原 applied_at，避免重排租约计时。
			if r.Applied != nil && r.Applied.AppliedTotal == appliedTotal {
				r.Identity = &ident
				m[sid] = r
				return true
			}
			r.Identity = &ident
			r.Applied = &SiteEvidenceApplied{
				AppliedTotal: appliedTotal, AppliedBaseTotal: baseTotal,
				AppliedReason: reason, AppliedAt: now.UTC().Format(time.RFC3339),
			}
			m[sid] = r
			return true
		})
	}

	if !eligibleSiteEvidenceSubscribe(sub, &task) {
		clearRow()
		return 0, "", false
	}
	row, hasRow := p.store.ReadSiteEvidence(ctx)[sid]
	if !hasRow || row.Identity == nil || !siteIdentEquals(row.Identity, ident) {
		if hasRow && row.Identity != nil {
			clearRow()
		}
		return 0, "", false
	}
	today := todayDate(now)
	highConf := hasHighConfidenceTMDBCompletion(mi, sub, nil, today)
	liveTotal := sub.TotalEpisode
	if task.LockedTotal > 0 && sub.TotalEpisode == task.LockedTotal && task.OrigTotalEpisode > 0 {
		liveTotal = task.OrigTotalEpisode
	}

	// Branch A: 活跃租约
	if row.Applied != nil && row.Applied.AppliedTotal > 0 {
		appliedTotal := row.Applied.AppliedTotal
		if currentTotal >= appliedTotal || highConf {
			clearRow()
			return 0, "", false
		}
		if row.Snapshot != nil && !isSiteSnapshotExpired(row.Snapshot, now) {
			siteTotal := row.Snapshot.SiteCandidateTotal
			if row.Snapshot.Kind == "site_total_ahead" && siteTotal > appliedTotal {
				markApplied(siteTotal, currentTotal, row.Snapshot.Reason)
				return siteTotal, row.Snapshot.Reason, true
			}
			if row.Snapshot.CompleteHint && row.Snapshot.MatchLevel == "strict" && siteTotal > 0 && siteTotal < appliedTotal {
				clearRow()
				return 0, "", false
			}
		}
		appliedAt, err := time.Parse(time.RFC3339, row.Applied.AppliedAt)
		if err != nil || now.UTC().Before(appliedAt) {
			clearRow()
			return 0, "", false
		}
		age := now.UTC().Sub(appliedAt)
		if age >= siteAppliedMaxHours*time.Hour {
			return 0, "", false
		}
		if age < siteAppliedMinHours*time.Hour {
			return appliedTotal, row.Applied.AppliedReason, true
		}
		if siteLeaseTargetSatisfied(ctx, p.api, sub, mi, nil, appliedTotal) {
			return 0, "", false
		}
		return appliedTotal, row.Applied.AppliedReason, true
	}

	// Branch B: 无活跃租约
	if row.Snapshot == nil || isSiteSnapshotExpired(row.Snapshot, now) {
		return 0, "", false
	}
	siteTotal := row.Snapshot.SiteCandidateTotal
	if currentTotal > siteTotal || liveTotal > siteTotal {
		return 0, "", false
	}
	if highConf {
		clearRow()
		return 0, "", false
	}
	if row.Snapshot.Kind != "site_total_ahead" && row.Snapshot.Kind != "site_complete_total" {
		return 0, "", false
	}
	if siteTotal <= currentTotal {
		return 0, "", false
	}
	if siteTotal > liveTotal {
		markApplied(siteTotal, currentTotal, row.Snapshot.Reason)
	}
	return siteTotal, row.Snapshot.Reason, true
}

// ---------------- 2. resource.selection ----------------

// filterWashSerialCandidates 复刻 events.py::_filter_pending_serial 的洗版串行控制（纯内存，供钩子与测试使用）。
func filterWashSerialCandidates(sub *SubscribeRecord, task SubscribeTask, torrents map[string]TorrentTask, pendingDownloadEnabled bool, nowSec float64, cands []pluginsdk.ResourceSelectionCandidate) (kept []pluginsdk.ResourceSelectionCandidate, rejected map[string]string) {
	rejected = map[string]string{}
	if !pendingDownloadEnabled || sub == nil || !sub.BestVersion || len(task.DownloadPending) == 0 {
		return cands, rejected
	}
	if isFullBestVersionSub(sub) {
		for _, c := range cands {
			rejected[c.CandidateID] = "洗版订阅存在下载待定任务，整体串行等待"
		}
		return nil, rejected
	}
	pendingSet := map[int]bool{}
	unknown := false
	for k, entry := range task.DownloadPending {
		// 已过宽限期且从未确认 hash 的无 hash 占位不永久卡串行
		if entry.Hash == "" && entry.StartedAt > 0 && float64(nowSec)-entry.StartedAt > pendingGraceSeconds {
			continue
		}
		h := entry.Hash
		if h == "" {
			h = k
		}
		var eps []int
		for th, tt := range torrents {
			if strings.EqualFold(th, h) || (entry.Hash != "" && strings.EqualFold(th, entry.Hash)) {
				eps = tt.Episodes
				break
			}
		}
		if len(eps) == 0 {
			eps = entry.Episodes
		}
		if len(eps) > 0 {
			for _, e := range eps {
				if e > 0 {
					pendingSet[e] = true
				}
			}
		} else {
			unknown = true
		}
	}
	if unknown {
		for _, c := range cands {
			rejected[c.CandidateID] = "洗版待定集数未知，保守跳过候选"
		}
		return nil, rejected
	}
	for _, c := range cands {
		eps := normalizePositiveInts(c.Episodes)
		hit := false
		for _, e := range eps {
			if pendingSet[e] {
				hit = true
				break
			}
		}
		if hit {
			rejected[c.CandidateID] = "该集已有进行中的洗版下载，按集串行跳过"
		} else {
			kept = append(kept, c)
		}
	}
	return kept, rejected
}

func (p *Plugin) OnResourceSelection(ctx context.Context, req pluginsdk.ResourceSelectionRequest) (pluginsdk.ResourceSelectionResponse, error) {
	cfg := p.currentConfig()
	if !cfg.Enabled || p.store == nil || req.Subscribe == nil || len(req.Candidates) == 0 {
		return pluginsdk.ResourceSelectionResponse{}, nil
	}
	p.selectionHookSeen.Store(true)
	start := time.Now()
	hctx, cancel := context.WithTimeout(ctx, syncHookBudget)
	defer cancel()

	sub := subscribeRecordFromHookSnapshot(*req.Subscribe)
	if sub.ID <= 0 || resolveSubscribeMediaType(sub) == MediaTypeUnknown {
		return pluginsdk.ResourceSelectionResponse{}, nil
	}
	p.markSelectionHookSub(sub.ID, p.now())
	rejectIDs := map[string]string{}

	// 站点证据采样：钩子候选为宿主为该订阅实际评估出的候选，带显式季范围与总集数元数据。
	if cfg.SiteTotalProbeEnabled || cfg.SiteCompletionEvidenceEnable {
		task, _ := p.store.GetSubscribeTask(hctx, sub.ID)
		if eligibleSiteEvidenceSubscribe(sub, &task) {
			briefs := make([]DecisionCandidateBrief, 0, len(req.Candidates))
			for _, c := range req.Candidates {
				season := c.BeginSeason
				if season == nil && len(c.SeasonList) == 1 {
					s := c.SeasonList[0]
					season = &s
				}
				briefs = append(briefs, DecisionCandidateBrief{
					Title: c.Title, Description: c.Description, SiteName: c.SiteName,
					Episodes: c.Episodes, IsSeasonPack: c.IsSeasonPack,
					TotalEpisode: c.TotalEpisode, Season: season,
					SeasonList: c.SeasonList, HasSiteMeta: true,
				})
			}
			targetTotal := sub.TotalEpisode
			if task.LockedTotal > 0 && sub.TotalEpisode == task.LockedTotal && task.TMDBEpisodes > 0 {
				targetTotal = task.TMDBEpisodes
			}
			snap := classifySiteCandidates(sub, briefs, targetTotal, p.now())
			saveSiteEvidenceSnapshot(hctx, p.store, sub, snap)
		}
	}

	// 1. 洗版下载串行控制（上游顺序在识别增强与删除指纹之前）
	task, _ := p.store.GetSubscribeTask(hctx, sub.ID)
	kept, serialRejected := filterWashSerialCandidates(sub, task, p.store.ReadTorrents(hctx), cfg.PendingDownloadEnabled, float64(p.now().Unix()), req.Candidates)
	for id, reason := range serialRejected {
		rejectIDs[id] = reason
	}

	// 2. 识别增强（带空池软拦截恢复；受 2.4s 预算约束，超时未评估候选 fail-open 保留）
	if cfg.RecognitionGuardMode != "off" && len(kept) > 0 {
		st := ParseRecognitionStrategy(cfg.RecognitionGuardMode, cfg.RecognitionGuardCustomConfig)
		g := p.currentRecGuard()
		var mi *MediaInfo
		var fullEps []TMDBEpisode
		// 全集洗版目标范围需要分集信息时仅在预算充足时经宿主桥获取；普通订阅无需额外请求。
		if sub.BestVersionFull && sub.Season != nil && p.api != nil {
			if subMI, err := p.api.FetchMediaInfo(hctx, sub); err == nil && subMI != nil {
				mi = subMI
				if subscribeTMDBID(sub) > 0 {
					fullEps, _ = p.api.FetchTMDBEpisodes(hctx, subscribeTMDBID(sub), *sub.Season, subscribeEpisodeGroup(sub))
				}
			}
		}
		type decPair struct {
			idx  int // 原 kept 下标
			dec  RecognitionDecision
			cand RecognitionCandidate
		}
		pairs := make([]decPair, 0, len(kept))
		retainedIdx := make([]int, 0, len(kept))
		timedOut := false
		for i, c := range kept {
			if hctx.Err() != nil || time.Since(start) > syncHookBudget-450*time.Millisecond {
				timedOut = true
				break
			}
			cand := hookCandidateToRecognition(c)
			dec := g.EvaluateSingle(hctx, cfg, sub, mi, fullEps, cand)
			pairs = append(pairs, decPair{idx: i, dec: dec, cand: cand})
			if dec.FinalAction != "block" && dec.FinalAction != "soft_block" {
				retainedIdx = append(retainedIdx, i)
			}
		}
		// 未评估候选（仅超时情形）保持原顺序保留；超时时不触发空池恢复以免误放已拦截风险。
		if timedOut {
			evaluated := map[int]bool{}
			for _, pr := range pairs {
				evaluated[pr.idx] = true
			}
			for i := range kept {
				if !evaluated[i] {
					retainedIdx = append(retainedIdx, i)
				}
			}
		} else if len(retainedIdx) == 0 && len(pairs) > 0 {
			for i := range pairs {
				if pairs[i].dec.FinalAction == "soft_block" && st.IsRecoverable(pairs[i].dec.Code) {
					pairs[i].dec.FinalAction = "observe"
					retainedIdx = append(retainedIdx, pairs[i].idx)
				}
			}
		}
		retainedSet := map[int]bool{}
		for _, idx := range retainedIdx {
			retainedSet[idx] = true
		}
		sort.Ints(retainedIdx)
		var nextKept []pluginsdk.ResourceSelectionCandidate
		for i, c := range kept {
			if !retainedSet[i] {
				for _, pr := range pairs {
					if pr.idx == i {
						rejectIDs[c.CandidateID] = "识别增强过滤：" + nonEmptyOr(pr.dec.Reason, pr.dec.Code)
						break
					}
				}
			} else {
				nextKept = append(nextKept, c)
			}
		}
		kept = nextKept

		// 3. 识别通知（上游 notification_payload：按通知模式过滤动作后统计、首条决策键限频）
		if cfg.Notify && cfg.RecognitionGuardNotify != "off" && len(pairs) > 0 {
			notifyActions := map[string]bool{"block": true, "soft_block": true}
			if cfg.RecognitionGuardNotify == "all" {
				notifyActions["observe"] = true
			}
			var notifyPairs []decPair
			bCnt, sbCnt, oCnt := 0, 0, 0
			for _, pr := range pairs {
				if !notifyActions[pr.dec.FinalAction] {
					continue
				}
				notifyPairs = append(notifyPairs, pr)
				switch pr.dec.FinalAction {
				case "block":
					bCnt++
				case "soft_block":
					sbCnt++
				case "observe":
					oCnt++
				}
			}
			if len(notifyPairs) > 0 {
				first := notifyPairs[0].dec
				if g.ShouldNotifyRateLimited(sub.ID, first, cfg.RecognitionGuardNotifyInterval, float64(p.now().Unix())) {
					items := make([]recognitionNotifyItem, 0, len(notifyPairs))
					for i, pr := range notifyPairs {
						if i >= notificationMaxCandidates {
							break
						}
						items = append(items, recognitionNotifyItem{Cand: pr.cand, Dec: pr.dec})
					}
					detailText := ""
					if cfg.RecognitionGuardNotify == "detail" || cfg.RecognitionGuardNotify == "all" {
						detailText = strings.Join(formatRecognitionNotificationDetailLines(items), "\n")
					}
					p.sendStructuredNotify(hctx, notifyPayload{
						NoticeType: NoticeRecognition,
						Title:      fmt.Sprintf("🔎 识别增强：%s 候选风险", nonEmptyOr(sub.Name, "订阅")),
						Sub:        sub,
						Media:      mi,
						ExtraFields: []notifyField{
							{Label: "拦截", Value: fmt.Sprintf("%d 条", bCnt)},
							{Label: "软拦截", Value: fmt.Sprintf("%d 条", sbCnt)},
							{Label: "观察", Value: fmt.Sprintf("%d 条", oCnt)},
							{Label: "限频", Value: fmt.Sprintf("%d 秒", cfg.RecognitionGuardNotifyInterval)},
						},
						DetailText:      detailText,
						Diagnostic:      detailText != "",
						DiagnosticTitle: "候选明细",
					})
				}
			}
		}
	}

	// 4. 删除指纹防重选（预读一次 KV，按真实 info_hash 匹配；上游 enclosure/page_url 因桥脱敏不在钩子载荷内）
	if cfg.SkipDeletion && len(kept) > 0 {
		allDeletes := p.store.ReadDeletes(hctx)
		for _, c := range kept {
			if _, rejected := rejectIDs[c.CandidateID]; rejected {
				continue
			}
			var hashes []string
			if strings.TrimSpace(c.InfoHash) != "" {
				hashes = []string{c.InfoHash}
			}
			if hit, _ := matchDeleteFingerprintInRecords(allDeletes, hashes, "", c.SiteName, "", "", true); hit {
				rejectIDs[c.CandidateID] = "命中近期删除资源指纹"
			}
		}
	}

	if len(rejectIDs) == 0 {
		return pluginsdk.ResourceSelectionResponse{}, nil
	}
	return pluginsdk.ResourceSelectionResponse{
		RejectIDs: rejectIDs,
		Source:    pluginName,
		Reason:    "洗版串行控制 + 识别增强 + 近期删除指纹过滤",
	}, nil
}

func hookCandidateToRecognition(c pluginsdk.ResourceSelectionCandidate) RecognitionCandidate {
	eps := normalizePositiveInts(c.Episodes)
	season := c.BeginSeason
	if season == nil && len(c.SeasonList) > 0 {
		lo := c.SeasonList[0]
		for _, s := range c.SeasonList {
			if s < lo {
				lo = s
			}
		}
		if c.EndSeason == nil || *c.EndSeason == lo {
			season = &lo
		}
	}
	cand := RecognitionCandidate{
		Title: c.Title, Description: c.Description, SiteName: c.SiteName,
		Episodes: eps, Season: season,
	}
	if season != nil {
		if *season == 0 {
			cand.SeasonKind = "special"
		} else {
			cand.SeasonKind = "main"
		}
	}
	return cand
}

// ---------------- 3. resource.submit ----------------

func (p *Plugin) OnResourceSubmit(ctx context.Context, req pluginsdk.ResourceSubmitRequest) (pluginsdk.ResourceSubmitResponse, error) {
	cfg := p.currentConfig()
	// 上游 on_resource_submit：skip_deletion 关闭、user_specified 手动指定、无订阅来源均跳过。
	if !cfg.Enabled || !cfg.SkipDeletion || req.InfoHash == "" || req.SubscribeID <= 0 {
		return pluginsdk.ResourceSubmitResponse{}, nil
	}
	hctx, cancel := context.WithTimeout(ctx, syncHookBudget)
	defer cancel()
	if p.api != nil {
		sub, err := p.api.GetSubscribe(hctx, req.SubscribeID)
		if err != nil || sub == nil {
			return pluginsdk.ResourceSubmitResponse{}, nil
		}
		if mt := resolveSubscribeMediaType(sub); mt != MediaTypeMovie && mt != MediaTypeTV {
			return pluginsdk.ResourceSubmitResponse{}, nil
		}
	}
	allDeletes := p.store.ReadDeletes(hctx)
	if hit, rec := matchDeleteFingerprintInRecords(allDeletes, []string{req.InfoHash}, "", req.SiteName, "", "", true); hit {
		pluginsdk.LogInfo("SubscribeAssistantEnhanced resource.submit 命中近期删除指纹", map[string]any{
			"subscribe_id": req.SubscribeID, "hash": req.InfoHash,
		})
		_ = rec
		return pluginsdk.ResourceSubmitResponse{
			Cancel: true, Source: pluginName, Reason: "命中近期删除资源指纹",
		}, nil
	}
	return pluginsdk.ResourceSubmitResponse{}, nil
}

// ---------------- 4. resource.download ----------------

func (p *Plugin) OnResourceDownload(ctx context.Context, req pluginsdk.ResourceDownloadRequest) (pluginsdk.ResourceDownloadResponse, error) {
	cfg := p.currentConfig()
	if !cfg.Enabled || p.store == nil || req.SubscribeID <= 0 {
		return pluginsdk.ResourceDownloadResponse{}, nil
	}
	hctx, cancel := context.WithTimeout(ctx, syncHookBudget)
	defer cancel()
	var sub *SubscribeRecord
	if p.api != nil {
		s, err := p.api.GetSubscribe(hctx, req.SubscribeID)
		if err != nil || s == nil {
			return pluginsdk.ResourceDownloadResponse{}, nil
		}
		sub = s
	}
	if sub == nil || (resolveSubscribeMediaType(sub) != MediaTypeMovie && resolveSubscribeMediaType(sub) != MediaTypeTV) {
		return pluginsdk.ResourceDownloadResponse{}, nil
	}

	// 上游 mark_download_started：仅在 pending_download_enabled 时写无 hash 下载待定。
	// 这里只写 KV download_pending（由 hasActiveDownloads 的 10 分钟无 hash 宽限自动老化），
	// 不在下载器派发前直接锁 total_episode 或请求宿主置 DB P，避免影响正式下载提交。
	if cfg.PendingDownloadEnabled {
		nowSec := float64(p.now().Unix())
		key := hashlessPendingKey("", "", req.Title, nowSec)
		if strings.TrimSpace(req.InfoHash) != "" {
			// 有预解析 hash 时用 hash 作种子，避免同标题多版本互相覆盖占位
			key = hashlessPendingKey("hash:"+strings.ToLower(req.InfoHash), "", "", nowSec)
		}
		entry := DownloadPendingEntry{
			Hash: "", PendingInfoHash: strings.ToLower(strings.TrimSpace(req.InfoHash)),
			StartedAt: nowSec, Episodes: normalizePositiveInts(req.Episodes),
			Downloader: req.Downloader, Title: req.Title, Description: req.Description,
		}
		_ = p.store.UpdateSubscribes(hctx, func(m map[string]SubscribeTask) bool {
			t := m[strconv.FormatInt(sub.ID, 10)]
			if t.DownloadPending == nil {
				t.DownloadPending = map[string]DownloadPendingEntry{}
			}
			t.DownloadPending[key] = entry
			m[strconv.FormatInt(sub.ID, 10)] = t
			return true
		})
	}

	// 上游 on_resource_download 在正式下载前执行 Stage 1 清理（此处已处于下载器提交前，时机一致）。
	if ok, _, _ := cleanupEnabledForSubscribe(cfg, sub); ok {
		eps := normalizePositiveInts(req.Episodes)
		if len(eps) == 0 {
			eps = parseTitleEpisodes(strings.TrimSpace(req.Title + " " + req.Description))
		}
		p.handleDownloadStageHistoryCleanup(hctx, cfg, sub, req.Title, eps)
	}

	// MarkPending 固定 false：不触发宿主把 DB state 改为 P，保持插件自有 R/N + total 锁待定模型。
	return pluginsdk.ResourceDownloadResponse{Cancel: false, MarkPending: false}, nil
}

// ---------------- 5. transfer.intercept ----------------

func (p *Plugin) OnTransferIntercept(ctx context.Context, req pluginsdk.TransferInterceptRequest) (pluginsdk.TransferInterceptResponse, error) {
	cfg := p.currentConfig()
	if !cfg.Enabled || p.store == nil {
		return pluginsdk.TransferInterceptResponse{}, nil
	}
	hctx, cancel := context.WithTimeout(ctx, syncHookBudget)
	defer cancel()
	mt := normalizeMediaType(req.MediaType)
	seasonStr := ""
	if req.Season != nil {
		seasonStr = fmt.Sprintf("S%02d", *req.Season)
	}

	// 只使用任务显式集数 req.Episodes（对齐上游 meta.episode_list），不从目标路径猜测后触发按集删除。
	eventEps := normalizePositiveInts(req.Episodes)
	matchFn := func(snap CleanupSnapshot) bool {
		if mt != MediaTypeUnknown && snap.Type != "" && snap.Type != mt {
			return false
		}
		matched := false
		if req.SubscribeID > 0 && snap.SubscribeID > 0 {
			matched = snap.SubscribeID == req.SubscribeID
		} else if req.TMDBID > 0 {
			if normalizeMediaSourceKey(snap.MediaSource) == "tmdb" && snap.MediaID == strconv.Itoa(req.TMDBID) {
				matched = true
			} else if normalizeMediaSourceKey(snap.OriginMediaSource) == "tmdb" && snap.OriginMediaID == strconv.Itoa(req.TMDBID) {
				matched = true
			}
		}
		if !matched {
			return false
		}
		if snap.Type == MediaTypeTV && snap.Season != "" && (seasonStr == "" || snap.Season != seasonStr) {
			return false
		}
		return true
	}
	p.claimAndCleanStage2(hctx, cfg, matchFn, eventEps)
	// 上游 handle_history_clear 无论成功与否都不取消本次整理（失败快照已恢复待重试）。
	return pluginsdk.TransferInterceptResponse{Cancel: false}, nil
}
