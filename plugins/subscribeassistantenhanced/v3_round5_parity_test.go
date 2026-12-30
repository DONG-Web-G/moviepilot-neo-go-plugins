package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

// 旧格式观察记录（无 observation_kind，仅有 signals/confidence）应被解析为可复用观察状态，
// 同类信号沿用原计时而不是重置；I:all_aired / I:cooldown 同源切换同样沿用计时。
func TestLegacyObservationRecordParsingAndTimerReuse(t *testing.T) {
	now := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	p, _ := newTestPlugin(now)
	ctx := context.Background()
	sub := &SubscribeRecord{ID: 90, Name: "旧观察剧", Type: MediaTypeTV, TMDBID: 900, Season: intPtr(1), TotalEpisode: 12, State: "R"}
	blockedAt := float64(now.Add(-72 * time.Hour).Unix())

	_ = p.store.UpdateBlocks(ctx, func(m map[string]ObservationRecord) bool {
		m["90"] = ObservationRecord{
			BlockedAt:    blockedAt,
			Reason:       "本地目标已满足",
			Signals:      []string{"L:target_satisfied"},
			Confidence:   ConfidenceLow,
			TotalEpisode: 12,
			Identity:     func() *SubscribeIdentity { id := makeSubscribeIdentity(sub); return &id }(),
		}
		return true
	})
	localSig := &CompletionSignal{
		Completed: true, Confidence: ConfidenceLow, Stable: true,
		Signals: []string{"L:target_satisfied"}, Reason: "本地目标已满足", ScopeTotal: 12,
	}
	ev := CompletionEvidence{
		ScopeTotal: 12, PrimarySignal: *localSig, LocalSignal: localSig, ObservationKind: ObsLowL,
	}
	dec := checkObservation(ctx, p.store, sub, ev, p.cfg, now)
	if dec.Action != "hold" {
		t.Fatalf("expected hold for legacy low observation before timeout, got %+v", dec)
	}
	rec := p.store.ReadBlocks(ctx)["90"]
	if rec.BlockedAt != blockedAt {
		t.Fatalf("legacy observation timer must be preserved, got blocked_at=%v want=%v", rec.BlockedAt, blockedAt)
	}
	if rec.ObservationKind != ObsLowL {
		t.Fatalf("legacy observation kind should be recovered as low_l, got %q", rec.ObservationKind)
	}

	// I 族切换：I:all_aired -> I:cooldown 必须沿用同一观察计时
	_ = p.store.UpdateBlocks(ctx, func(m map[string]ObservationRecord) bool {
		m["90"] = ObservationRecord{
			BlockedAt:       blockedAt,
			Reason:          "季内全部已播",
			ObservationKind: ObsLowI,
			Signals:         []string{"I:all_aired"},
			Confidence:      ConfidenceLow,
			TotalEpisode:    12,
			Identity:        rec.Identity,
		}
		return true
	})
	iSig := &CompletionSignal{
		Completed: true, Confidence: ConfidenceLow, Stable: true,
		Signals: []string{"I:cooldown"}, Reason: "季冷却期已到", ScopeTotal: 12,
	}
	evI := CompletionEvidence{
		ScopeTotal: 12, PrimarySignal: *iSig, ILowSignal: iSig, ObservationKind: ObsLowI,
	}
	dec = checkObservation(ctx, p.store, sub, evI, p.cfg, now)
	if dec.Action != "hold" {
		t.Fatalf("expected hold for switched I-family observation, got %+v", dec)
	}
	if got := p.store.ReadBlocks(ctx)["90"].BlockedAt; got != blockedAt {
		t.Fatalf("I-family switch must preserve observation timer, got %v want %v", got, blockedAt)
	}
}

// 完成快照重建需剥离快照配置里过期的 episode_group，避免旧剧集组污染新订阅。
func TestCompletionVerifyRebuildDropsStaleEpisodeGroup(t *testing.T) {
	now := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	eps16 := make([]TMDBEpisode, 16)
	for i := 0; i < 16; i++ {
		eps16[i] = TMDBEpisode{SeasonNumber: 1, EpisodeNumber: i + 1, AirDate: "2026-12-01"}
	}
	mock.tmdbEpisodes["800:1:"] = eps16
	season := 1
	_ = p.store.UpdateSnapshots(ctx, func(list []CompletionSnapshot) ([]CompletionSnapshot, bool) {
		return append(list, CompletionSnapshot{
			MediaSource: "themoviedb", MediaID: "800", Season: &season,
			EpisodeGroupID: "", TotalAtCompletion: 12, CompletedAt: float64(now.Unix()),
			SubscribeConfig: map[string]any{
				"name": "快照剧", "year": "2026", "type": MediaTypeTV, "season": 1,
				"episode_group": "stale-group", "best_version": false, "best_version_full": false,
			},
		}), true
	})
	checked, rebuilt := p.runCompletionVerifyAll(ctx, p.cfg)
	if checked != 1 || rebuilt != 1 {
		t.Fatalf("expected one snapshot rebuilt, got checked=%d rebuilt=%d", checked, rebuilt)
	}
	var created *SubscribeRecord
	for id, s := range mock.subs {
		if id > 0 && s.TMDBID == 800 {
			created = s
		}
	}
	if created == nil {
		t.Fatalf("expected rebuilt subscription, got %+v", mock.subs)
	}
	if created.EpisodeGroup != nil && strings.TrimSpace(*created.EpisodeGroup) != "" {
		t.Fatalf("stale episode_group must not leak into rebuilt subscribe, got %q", *created.EpisodeGroup)
	}
	if created.StartEpisode != 13 || created.TotalEpisode != 16 {
		t.Fatalf("rebuilt range mismatch: start=%d total=%d", created.StartEpisode, created.TotalEpisode)
	}
}

// 自动洗版编排/分集转全集/洗版巡检都必须先取得媒体信息；媒体识别失败时跳过本轮动作（对齐上游）。
func TestBestVersionRequiresMediaInfo(t *testing.T) {
	now := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	p.cfg.BestVersionType = "all"
	p.cfg.BestVersionEpisodeToFull = true
	p.cfg.BestVersionTVRemainingDays = 1

	// 1. 编排：无媒体验证时不创建洗版订阅
	movie := &SubscribeRecord{ID: 95, Name: "无媒体电影", Type: MediaTypeMovie, TMDBID: 950, State: "N", CurrentPriority: 10}
	mock.subs[95] = movie
	p.startBestVersionOnComplete(ctx, p.cfg, movie, nil)
	if len(mock.subs) != 1 {
		t.Fatalf("orchestrator must skip creation without mediainfo, subs=%+v", mock.subs)
	}

	// 2. 分集转全集：无媒体验证时不转换
	season := 1
	tvEp := &SubscribeRecord{
		ID: 96, Name: "无媒体分集洗版", Type: MediaTypeTV, TMDBID: 960, Season: &season,
		StartEpisode: 1, TotalEpisode: 3, BestVersion: true, BestVersionFull: false, State: "R",
	}
	mock.subs[96] = tvEp
	mock.mediaExists[96] = []int{1, 2, 3}
	if p.convertEpisodeBestVersionToFullIfReady(ctx, p.cfg, tvEp, "test") {
		t.Fatal("conversion must fail without mediainfo")
	}

	// 3. 洗版巡检：无媒体验证时不标记超时完成
	full := &SubscribeRecord{
		ID: 97, Name: "无媒体全集洗版", Type: MediaTypeTV, TMDBID: 970, Season: &season,
		BestVersion: true, BestVersionFull: true, State: "R",
	}
	mock.subs[97] = full
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		task := m["97"]
		task.BestVersionAnchor = float64(now.Add(-10 * 24 * time.Hour).Unix())
		m["97"] = task
		return true
	})
	_, _, completed, _ := p.runBestVersionCheck(ctx, p.cfg)
	if completed != 0 || mock.subs[97].CurrentPriority == 100 {
		t.Fatalf("verify job must skip overdue completion without mediainfo, completed=%d sub=%+v", completed, mock.subs[97])
	}
	// 有媒体信息后正常完成
	mock.mediaInfos[97] = &MediaInfo{Type: MediaTypeTV, TMDBID: 970, Title: "全集洗版", TMDBFound: true}
	mock.hostMutateOK = true
	_, _, completed, _ = p.runBestVersionCheck(ctx, p.cfg)
	if completed != 1 || mock.subs[97].CurrentPriority != 100 {
		t.Fatalf("verify job should complete overdue full best-version with mediainfo, completed=%d sub=%+v", completed, mock.subs[97])
	}
}

// Neo transfer.complete 缺 download_hash 时，按整理集数清理同订阅下载待定，避免待定永久残留。
func TestClearDownloadPendingByEpisodesFallback(t *testing.T) {
	now := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	cfg := p.cfg
	cfg.PendingDownloadEnabled = true
	sub := &SubscribeRecord{ID: 99, Name: "待定清理剧", Type: MediaTypeTV, TMDBID: 990, Season: intPtr(1), TotalEpisode: 2, State: "R"}
	mock.subs[99] = sub

	hash1 := strings.Repeat("a", 40)
	hash2 := strings.Repeat("b", 40)
	p.registerDownloadAdded(ctx, cfg, sub, hash1, "qb", "Show.S01E01", "", "", "", "site", []int{1})
	p.registerDownloadAdded(ctx, cfg, sub, hash2, "qb", "Show.S01E02", "", "", "", "site", []int{2})
	task, _ := p.store.GetSubscribeTask(ctx, 99)
	if len(task.DownloadPending) != 2 {
		t.Fatalf("expected 2 download pending entries, got %+v", task.DownloadPending)
	}
	p.clearDownloadPendingByEpisodes(ctx, cfg, 99, []int{1})
	task, _ = p.store.GetSubscribeTask(ctx, 99)
	if len(task.DownloadPending) != 1 {
		t.Fatalf("expected only E01 pending cleared, got %+v", task.DownloadPending)
	}
	if _, still := task.DownloadPending[hash2]; !still {
		t.Fatalf("unrelated E02 pending must remain, got %+v", task.DownloadPending)
	}
	p.clearDownloadPendingByEpisodes(ctx, cfg, 99, []int{2})
	task, _ = p.store.GetSubscribeTask(ctx, 99)
	if len(task.DownloadPending) != 0 {
		t.Fatalf("expected all pending entries cleared, got %+v", task.DownloadPending)
	}
	if _, has := task.PendingSources[PendingSourceDownload]; has {
		t.Fatalf("download pending source should be cleared when no pending entries remain: %+v", task.PendingSources)
	}
}

// 关闭站点探测时批量清理必须同时移除 applied 与 snapshot，防止重新开启后旧证据复活。
func TestDisableSiteProbeClearsSnapshotAndLease(t *testing.T) {
	now := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	sub := &SubscribeRecord{ID: 91, Name: "站点证据剧", Type: MediaTypeTV, TMDBID: 910, Season: intPtr(1), TotalEpisode: 12, State: "R"}
	mock.subs[91] = sub
	saveSiteEvidenceSnapshot(ctx, p.store, sub, SiteEvidenceSnapshot{
		Kind: "site_total_ahead", Confidence: ConfidenceMedium, MatchLevel: "strict",
		SiteCandidateTotal: 16, SiteTotal: 16, Reason: "站点候选最大集数 16 大于当前目标 12",
		ObservedAt: now.UTC().Format(time.RFC3339),
		ExpiresAt:  now.UTC().Add(time.Hour).Format(time.RFC3339),
	})
	_ = p.store.UpdateSiteEvidence(ctx, func(m map[string]SiteEvidenceRow) bool {
		row := m["91"]
		row.Applied = &SiteEvidenceApplied{AppliedTotal: 16, AppliedBaseTotal: 12, AppliedReason: "site", AppliedAt: now.UTC().Format(time.RFC3339)}
		m["91"] = row
		return true
	})
	cfg := p.cfg
	cfg.SiteTotalProbeEnabled = false
	if total, _ := evaluateSiteLease(ctx, p.store, mock, sub, nil, nil, 12, cfg, now); total != 0 {
		t.Fatalf("disabled probe should return 0, got %d", total)
	}
	row, ok := p.store.ReadSiteEvidence(ctx)["91"]
	if ok && (row.Applied != nil || row.Snapshot != nil) {
		t.Fatalf("disabling site probe must clear both lease and snapshot, got %+v", row)
	}
}

// 完成证据/站点诊断原因对齐上游：L+I 合成原因不使用“且”，站点冲突/扩集否决使用上游原因格式。
func TestCompletionEvidenceReasonFormats(t *testing.T) {
	now := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	season := 1
	sub := &SubscribeRecord{
		ID: 98, Name: "原因格式剧", Type: MediaTypeTV, TMDBID: 980, Season: &season,
		StartEpisode: 1, TotalEpisode: 12, State: "R",
	}
	mock.subs[98] = sub
	mock.mediaExists[98] = makeRange(1, 12)
	mi := &MediaInfo{Type: MediaTypeTV, MediaSource: "themoviedb", MediaID: "980", TMDBID: 980, TMDBFound: true}
	eps := make([]TMDBEpisode, 12)
	for i := 0; i < 12; i++ {
		eps[i] = TMDBEpisode{
			SeasonNumber: 1, EpisodeNumber: i + 1,
			AirDate: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i*7).Format("2006-01-02"),
		}
	}
	ev := evaluateCompletionEvidence(ctx, p.store, mock, sub, mi, eps, p.cfg, false, now)
	if ev.TargetCompleteSignal == nil || ev.LocalSignal == nil || ev.ILowSignal == nil {
		t.Fatalf("expected L+I target complete evidence, got %+v", ev)
	}
	want := ev.LocalSignal.Reason + "，" + ev.ILowSignal.Reason
	if ev.TargetCompleteSignal.Reason != want {
		t.Fatalf("target complete reason mismatch: got %q want %q", ev.TargetCompleteSignal.Reason, want)
	}
	if strings.Contains(ev.TargetCompleteSignal.Reason, "，且") {
		t.Fatalf("target complete reason must not contain extra 且: %q", ev.TargetCompleteSignal.Reason)
	}

	// 站点证据原因格式：分类原因与冲突诊断原因
	cands := []DecisionCandidateBrief{
		{Title: "ReasonShow.S01E16.1080p", Episodes: []int{16}},
	}
	snap := classifySiteCandidates(sub, cands, 12, now)
	if snap.Kind != "site_total_ahead" || snap.Reason != "站点候选最大集数 16 大于当前目标 12" {
		t.Fatalf("site classify reason mismatch: %+v", snap)
	}
	saveSiteEvidenceSnapshot(ctx, p.store, sub, snap)
	sm := *mi
	sm.TMDBFound = false // 避免 TMDB 高置信 E 短路，进入 S 阶段
	// 关闭站点扩集探测与完结证据后，ahead 只记录诊断冲突信号
	cfg := p.cfg
	cfg.SiteTotalProbeEnabled = false
	cfg.SiteCompletionEvidenceEnable = false
	evSite := evaluateCompletionEvidence(ctx, p.store, mock, sub, &sm, eps, cfg, true, now)
	if evSite.SiteConflict == nil || evSite.SiteConflict.Reason != "site_total_ahead: 站点候选最大集数 16 大于当前目标 12" {
		t.Fatalf("site conflict diagnostic reason mismatch: %+v", evSite.SiteConflict)
	}
	// 开启扩集探测后，ahead 作为硬否决并输出上游一致的否决原因
	cfg.SiteTotalProbeEnabled = true
	evAhead := evaluateCompletionEvidence(ctx, p.store, mock, sub, &sm, eps, cfg, true, now)
	if evAhead.HardVeto == nil || evAhead.HardVeto.Reason != "站点证据显示目标总集数 16 高于当前目标 12，等待扩展订阅目标" {
		t.Fatalf("site ahead veto reason mismatch: %+v", evAhead.HardVeto)
	}
}
