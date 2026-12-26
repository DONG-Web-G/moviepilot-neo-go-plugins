package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// 暂停覆盖待定：清空来源前先释放 MP-Go 待定保护（真实总集数、manual_total_episode、[待定] 备注），
// 恢复成功后才清零 LockedTotal（对齐 pending/state.py::clear_for_pause）。
func TestClearPendingForPauseReleasesMPGoProtection(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	cfg := p.cfg
	cfg.PendingLockEpisodes = 99
	cfg.MarkUserNote = true

	sub := &SubscribeRecord{
		ID: 10, Name: "待定剧", Type: MediaTypeTV, TMDBID: 1000, Season: intPtr(1),
		TotalEpisode: 3, State: "N",
	}
	mock.subs[10] = sub

	if _, err := p.markPendingActive(ctx, cfg, sub, PendingSourceJudge, "低集数", 0, "", false); err != nil {
		t.Fatalf("markPendingActive error: %v", err)
	}
	if sub.TotalEpisode != 99 || !hasPendingNoteTag(sub.UserNote) || !isManualTotalEpisode(sub) {
		t.Fatalf("expected MP-Go pending protection applied, sub=%+v", sub)
	}
	task, ok := p.store.GetSubscribeTask(ctx, 10)
	if !ok || task.State != "P" || task.LockedTotal != 99 {
		t.Fatalf("expected pending task with LockedTotal=99, got %+v ok=%v", task, ok)
	}

	if !p.clearPendingForPause(ctx, cfg, sub, "订阅暂停覆盖待定") {
		t.Fatal("expected clearPendingForPause to report cleared")
	}
	if sub.TotalEpisode != 3 {
		t.Fatalf("expected real total restored to 3, got %d", sub.TotalEpisode)
	}
	if hasPendingNoteTag(sub.UserNote) {
		t.Fatalf("expected [待定] tag removed, got %q", sub.UserNote)
	}
	if isManualTotalEpisode(sub) {
		t.Fatalf("expected manual_total_episode cleared, note=%+v", sub.Note)
	}
	task, ok = p.store.GetSubscribeTask(ctx, 10)
	if !ok {
		t.Fatal("pending task record should remain after pause takeover")
	}
	if task.State != "S" || len(task.PendingSources) != 0 || task.LockedTotal != 0 || task.Reason != "订阅暂停覆盖待定" {
		t.Fatalf("unexpected task after clearPendingForPause: %+v", task)
	}
}

// Stage2 清理快照部分消费：消费集=目标集∩事件集（空则事件集），剩余目标集=剩余历史集∩目标集，
// 全部消费则删除快照键（对齐 cleanup/subscription.py::_consume_clear_history_task）。
func TestStage2HistoryCleanupPartialConsumption(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	nowSec := float64(now.Unix())

	_ = p.store.UpdateCleanupHistories(ctx, func(m map[string]CleanupSnapshot) bool {
		m["k1"] = CleanupSnapshot{
			MediaSource: "themoviedb", MediaID: "100", Type: MediaTypeTV, Season: "S01", Scene: "normal",
			TargetEpisodes: []int{1, 2, 3}, Time: nowSec,
			Histories: []TransferHistoryEntry{
				{ID: 1, Episodes: "E01", Dest: "/lib/S01E01.mkv"},
				{ID: 2, Episodes: "E02", Dest: "/lib/S01E02.mkv"},
				{ID: 3, Episodes: "E03", Dest: "/lib/S01E03.mkv"},
			},
		}
		return true
	})

	// 消费 E02：仅删除 h2，剩余快照保留 h1/h3 且目标集收窄为 [1 3]
	p.handleTransferStageHistoryCleanup(ctx, p.cfg, 100, MediaTypeTV, intPtr(1), intPtr(2), "")
	if len(mock.deletedTransfers) != 1 || mock.deletedTransfers[0].ID != 2 {
		t.Fatalf("expected only history 2 deleted, got %+v", mock.deletedTransfers)
	}
	snap, ok := p.store.ReadCleanupHistories(ctx)["k1"]
	if !ok {
		t.Fatal("expected partial snapshot to remain under k1")
	}
	if len(snap.Histories) != 2 || len(snap.TargetEpisodes) != 2 || snap.TargetEpisodes[0] != 1 || snap.TargetEpisodes[1] != 3 {
		t.Fatalf("unexpected remaining snapshot after partial consume: %+v", snap)
	}

	// 消费 E01：快照继续收窄到仅剩 h3 与目标集 [3]
	p.handleTransferStageHistoryCleanup(ctx, p.cfg, 100, MediaTypeTV, intPtr(1), intPtr(1), "")
	snap, ok = p.store.ReadCleanupHistories(ctx)["k1"]
	if !ok || len(snap.Histories) != 1 || len(snap.TargetEpisodes) != 1 || snap.TargetEpisodes[0] != 3 {
		t.Fatalf("unexpected snapshot after second partial consume: ok=%v snap=%+v", ok, snap)
	}

	// 消费 E03：全部消费后删除快照键
	p.handleTransferStageHistoryCleanup(ctx, p.cfg, 100, MediaTypeTV, intPtr(1), intPtr(3), "")
	if _, ok := p.store.ReadCleanupHistories(ctx)["k1"]; ok {
		t.Fatal("expected snapshot key removed after all histories consumed")
	}
	if len(mock.deletedTransfers) != 3 {
		t.Fatalf("expected 3 deleted histories total, got %d", len(mock.deletedTransfers))
	}

	// 任务目标为空时候选集仍需从事件集回填，剩余目标集由剩余历史集重建
	_ = p.store.UpdateCleanupHistories(ctx, func(m map[string]CleanupSnapshot) bool {
		m["k2"] = CleanupSnapshot{
			MediaSource: "themoviedb", MediaID: "100", Type: MediaTypeTV, Season: "S01", Scene: "normal",
			Time: nowSec,
			Histories: []TransferHistoryEntry{
				{ID: 11, Episodes: "E04"},
				{ID: 12, Episodes: "E05"},
			},
		}
		return true
	})
	p.handleTransferStageHistoryCleanup(ctx, p.cfg, 100, MediaTypeTV, intPtr(1), intPtr(4), "")
	snap2, ok := p.store.ReadCleanupHistories(ctx)["k2"]
	if !ok || len(snap2.Histories) != 1 || snap2.Histories[0].ID != 12 || len(snap2.TargetEpisodes) != 1 || snap2.TargetEpisodes[0] != 5 {
		t.Fatalf("expected remaining snapshot rebuilt from remaining histories, ok=%v snap=%+v", ok, snap2)
	}
}

// CompletionGuard 低置信策略与严格模式否决文案（对齐 guard.py::_low_confidence_policy / priority 4/5）。
func TestCompletionGuardLowConfidencePolicyAndStrictReasons(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	p, _ := newTestPlugin(now)
	ctx := context.Background()
	sub := &SubscribeRecord{ID: 30, Name: "守卫剧", Type: MediaTypeTV, TMDBID: 300, Season: intPtr(1), TotalEpisode: 12, State: "R"}

	lowL := func(total int, highRisk bool) CompletionEvidence {
		sig := &CompletionSignal{
			Completed: true, Confidence: ConfidenceLow, Stable: true,
			Signals: []string{"L:target_satisfied"}, Reason: "本地目标已满足",
			ScopeTotal: total, ScopeHighRisk: highRisk,
		}
		return CompletionEvidence{
			ScopeTotal: total, ScopeHighRisk: highRisk, PrimarySignal: *sig, LocalSignal: sig,
			ObservationKind: ObsLowL,
		}
	}

	balancedCfg := p.cfg
	balancedCfg.CompletionGuardMode = "balanced"
	looseCfg := p.cfg
	looseCfg.CompletionGuardMode = "loose"
	strictCfg := p.cfg
	strictCfg.CompletionGuardMode = "strict"

	// L:target_satisfied 且目标范围仅 2 集：balanced 与 loose 都必须观察并给出集数原因
	evSmall := lowL(2, false)
	gd := evaluateCompletionGuard(ctx, p.store, sub, evSmall, false, balancedCfg, now)
	if gd.Allow || !strings.Contains(gd.VetoReason, "当前目标范围仅 2 集，当前目标满足不足以排除后续增集，需要继续观察") {
		t.Fatalf("balanced small L must observe with exact reason, got %+v", gd)
	}
	if gdLoose := evaluateCompletionGuard(ctx, p.store, sub, evSmall, false, looseCfg, now); gdLoose.Allow {
		t.Fatalf("loose mode must still observe L satisfied small scope, got %+v", gdLoose)
	}

	// L:target_satisfied 且高风险：给出高风险原因
	evHighRisk := lowL(5, true)
	gd = evaluateCompletionGuard(ctx, p.store, sub, evHighRisk, false, balancedCfg, now)
	if gd.Allow || !strings.Contains(gd.VetoReason, "当前目标范围共 5 集且被标记为高风险，当前目标满足不足以排除后续增集，需要继续观察") {
		t.Fatalf("high risk L must observe with high-risk reason, got %+v", gd)
	}

	// 非 L 低置信信号：loose/balanced(>=3 且非高风险) 直接放行；strict 统一观察原因
	nonL := CompletionEvidence{
		ScopeTotal: 5,
		PrimarySignal: CompletionSignal{
			Completed: true, Confidence: ConfidenceLow, Stable: true,
			Signals: []string{"I:all_aired"}, Reason: "集数已播完", ScopeTotal: 5,
		},
		ObservationKind: ObsLowL,
	}
	if gd := evaluateCompletionGuard(ctx, p.store, sub, nonL, false, looseCfg, now); !gd.Allow {
		t.Fatalf("loose mode should allow non-L low confidence, got %+v", gd)
	}
	if gd := evaluateCompletionGuard(ctx, p.store, sub, nonL, false, balancedCfg, now); !gd.Allow {
		t.Fatalf("balanced mode should allow >=3 non-high-risk low confidence, got %+v", gd)
	}
	gdStrict := evaluateCompletionGuard(ctx, p.store, sub, nonL, false, strictCfg, now)
	if gdStrict.Allow || !strings.HasSuffix(gdStrict.VetoReason, "现有完成证据不足以排除后续增集，需要继续观察") {
		t.Fatalf("strict mode low confidence reason mismatch: %+v", gdStrict)
	}

	nonLSmall := CompletionEvidence{
		ScopeTotal: 2,
		PrimarySignal: CompletionSignal{
			Completed: true, Confidence: ConfidenceLow, Stable: true,
			Signals: []string{"I:all_aired"}, Reason: "集数已播完", ScopeTotal: 2,
		},
		ObservationKind: ObsLowL,
	}
	if gd := evaluateCompletionGuard(ctx, p.store, sub, nonLSmall, false, balancedCfg, now); gd.Allow ||
		!strings.Contains(gd.VetoReason, "当前目标范围仅 2 集，现有完成证据样本不足以排除后续增集，需要继续观察") {
		t.Fatalf("balanced small non-L low confidence reason mismatch: %+v", gd)
	}

	// P4：不稳定 + 目标完成，strict 否决原因取不稳定原因
	evP4 := CompletionEvidence{
		ScopeTotal: 12,
		PrimarySignal: CompletionSignal{
			Completed: true, Confidence: ConfidenceMedium, Stable: true,
			Signals: []string{"L:target_satisfied", "I:all_aired"}, Reason: "本地目标已满足，已播完", ScopeTotal: 12,
		},
		UnstableSignal:       &CompletionSignal{Signals: []string{"F:unstable"}, Reason: "目标总集数最近 14 天发生变化（12 -> 13）"},
		TargetCompleteSignal: &CompletionSignal{Signals: []string{"L:target_satisfied", "I:all_aired"}, Reason: "本地目标已满足，已播完"},
	}
	gdP4 := evaluateCompletionGuard(ctx, p.store, sub, evP4, false, strictCfg, now)
	if gdP4.Allow || gdP4.VetoReason != "目标总集数最近 14 天发生变化（12 -> 13）" {
		t.Fatalf("strict P4 veto reason mismatch: %+v", gdP4)
	}

	// P5：目标完成，strict 在原因后追加观察说明
	evP5 := CompletionEvidence{
		ScopeTotal: 12,
		PrimarySignal: CompletionSignal{
			Completed: true, Confidence: ConfidenceMedium, Stable: true,
			Signals: []string{"L:target_satisfied", "I:all_aired"}, Reason: "本地目标已满足，已播完", ScopeTotal: 12,
		},
		TargetCompleteSignal: &CompletionSignal{Signals: []string{"L:target_satisfied", "I:all_aired"}, Reason: "本地目标已满足，已播完"},
	}
	gdP5 := evaluateCompletionGuard(ctx, p.store, sub, evP5, false, strictCfg, now)
	wantP5 := "本地目标已满足，已播完。现有证据只能确认当前订阅目标已满足，尚不足以排除后续增集，需要继续观察"
	if gdP5.Allow || gdP5.VetoReason != wantP5 {
		t.Fatalf("strict P5 veto reason mismatch: got %q want %q", gdP5.VetoReason, wantP5)
	}
}

// 旧采样列表升级时补齐变化状态；F 信号原因使用“目标总集数最近 {N} 天发生变化（{detail}）”。
func TestVolatilityLegacyStateRebuildAndFReason(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()

	entry := VolatilityEntry{Records: []VolatilitySample{
		{Total: 10, TS: 100}, {Total: 12, TS: 200}, {Total: 12, TS: 300},
	}}
	ensureVolatilityChangeState(&entry, 600)
	if entry.LastTotal != 12 || entry.LastTotalChangedAt != 200 || entry.UnstableUntil != 800 ||
		entry.LastTotalBeforeChange != 10 || entry.LastTotalAfterChange != 12 || entry.LastTotalChangeDirection != "up" {
		t.Fatalf("legacy volatility state rebuild mismatch: %+v", entry)
	}

	sub := &SubscribeRecord{ID: 31, Name: "波动剧", Type: MediaTypeTV, TMDBID: 310, Season: intPtr(1), TotalEpisode: 13, State: "R"}
	mock.subs[31] = sub
	recordVolatility(ctx, p.store, 12, sub, p.cfg.VolatilityWindowSeconds(), float64(now.Add(-2*time.Hour).Unix()))
	recordVolatility(ctx, p.store, 13, sub, p.cfg.VolatilityWindowSeconds(), float64(now.Add(-1*time.Hour).Unix()))

	eps := make([]TMDBEpisode, 13)
	for i := 0; i < 13; i++ {
		eps[i] = TMDBEpisode{
			SeasonNumber: 1, EpisodeNumber: i + 1,
			AirDate: time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i*7).Format("2006-01-02"),
		}
	}
	mi := &MediaInfo{Type: MediaTypeTV, MediaSource: "themoviedb", MediaID: "310", TMDBID: 310, TMDBFound: true}
	ev := evaluateCompletionEvidence(ctx, p.store, mock, sub, mi, eps, p.cfg, false, now)
	if ev.UnstableSignal == nil {
		t.Fatalf("expected F:unstable signal, got %+v", ev)
	}
	want := fmt.Sprintf("目标总集数最近 %d 天发生变化（12 -> 13）", p.cfg.VolatilityWindowDays)
	if ev.UnstableSignal.Reason != want {
		t.Fatalf("F reason mismatch: got %q want %q", ev.UnstableSignal.Reason, want)
	}
}

type recognizeCall struct {
	title    string
	subtitle string
}

// 二次识别所有状态入缓存、缓存 key 覆盖副标题/自定义词等维度，失败原因脱敏并在多路由失败时以 "; " 聚合。
func TestSecondaryRouteCachingAndFailureAggregation(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	cfg := p.cfg
	cfg.RecognitionGuardMode = "balanced"
	cfg.RecognitionGuardTMDBRecheckMode = "all"
	sub := &SubscribeRecord{
		ID: 41, Name: "识别剧", Type: MediaTypeTV, TMDBID: 410, Year: "2026",
		Season: intPtr(1), CustomWords: "测试词",
	}
	cand := RecognitionCandidate{
		Title: "Show.S01E01.1080p", Description: "[tmdbid=999] 完整季 资源",
		MediaType: MediaTypeTV,
	}

	// 1. 两个路由均失败：失败原因聚合、脱敏并缓存
	var calls []recognizeCall
	mock.recognizeFn = func(title, subtitle, mt string) (*MediaInfo, error) {
		calls = append(calls, recognizeCall{title: title, subtitle: subtitle})
		return nil, errors.New("识别服务异常")
	}
	sec := p.recGuard.runSecondaryDualRoute(ctx, cfg, sub, cand)
	if sec.Status != "failed" || !strings.Contains(sec.Failure, "识别服务异常") || !strings.Contains(sec.Failure, "; ") {
		t.Fatalf("expected aggregated failure result, got %+v", sec)
	}
	if len(calls) != 2 {
		t.Fatalf("expected 2 route recognitions, got %d: %+v", len(calls), calls)
	}
	if calls[1].subtitle != cand.Description || !strings.Contains(calls[1].title, "完整季") {
		t.Fatalf("title_subtitle route must keep raw subtitle and promoted title, got %+v", calls[1])
	}
	if sec2 := p.recGuard.runSecondaryDualRoute(ctx, cfg, sub, cand); sec2.Status != "failed" || len(calls) != 2 {
		t.Fatalf("failed route results must be cached, got %+v calls=%d", sec2, len(calls))
	}

	// 2. 路由一 empty、路由二 failed：结果必须为 failed，不能被 empty 覆盖
	calls = nil
	mock.recognizeFn = func(title, subtitle, mt string) (*MediaInfo, error) {
		calls = append(calls, recognizeCall{title: title, subtitle: subtitle})
		if strings.Contains(title, "完整季") {
			return nil, errors.New("第二路由失败")
		}
		return nil, nil
	}
	p.recGuard = NewRecognitionGuard(mock, 100)
	sec = p.recGuard.runSecondaryDualRoute(ctx, cfg, sub, cand)
	if sec.Status != "failed" || !strings.Contains(sec.Failure, "第二路由失败") {
		t.Fatalf("expected failed when one route fails after empty, got %+v", sec)
	}

	// 3. 所有路由 empty：empty 结果同样入缓存，重复调用不再触发识别
	calls = nil
	mock.recognizeFn = func(title, subtitle, mt string) (*MediaInfo, error) {
		calls = append(calls, recognizeCall{title: title, subtitle: subtitle})
		return nil, nil
	}
	p.recGuard = NewRecognitionGuard(mock, 100)
	sec = p.recGuard.runSecondaryDualRoute(ctx, cfg, sub, cand)
	if sec.Status != "empty" {
		t.Fatalf("expected empty result, got %+v", sec)
	}
	if len(calls) != 2 {
		t.Fatalf("expected 2 calls before caching, got %d", len(calls))
	}
	sec = p.recGuard.runSecondaryDualRoute(ctx, cfg, sub, cand)
	if sec.Status != "empty" || len(calls) != 2 {
		t.Fatalf("empty route results must be cached, got %+v calls=%d", sec, len(calls))
	}
}

// 新增态（N）进入待定前应调度一次延迟补搜（scene=新增待定处理）。
func TestPendingNewStateSchedulesDelayedSearch(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	defer p.timers.StopAll()
	ctx := context.Background()
	cfg := p.cfg
	cfg.PendingLockEpisodes = 99
	cfg.AutoTVPendingEpisodes = 1

	sub := &SubscribeRecord{
		ID: 51, Name: "新番", Type: MediaTypeTV, TMDBID: 510, Season: intPtr(1),
		TotalEpisode: 1, State: "N",
	}
	mock.subs[51] = sub

	res := p.tryEnterPendingFromJudge(ctx, cfg, sub, nil, nil)
	if !res.Stopped || res.State != "P" {
		t.Fatalf("expected N-state subscription to enter pending, got %+v", res)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mock.mu.Lock()
		found := false
		for _, id := range mock.forceSearched {
			if id == 51 {
				found = true
				break
			}
		}
		mock.mu.Unlock()
		if found {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("expected delayed single-subscribe search to be triggered for N-state pending entry")
}

// 低进度诊断文案对齐 get_timeout_reason，人工复核标题按 _manual_review_title_reason 改写。
func TestTimeoutReasonFormatAndManualReviewTitle(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	cfg := p.cfg
	cfg.DownloadTimeoutMinutes = 60
	cfg.DownloadQueueGraceMultiplier = 2
	cfg.DownloadRetryLimit = 1
	cfg.DownloadProgressThreshold = 10

	sub := &SubscribeRecord{ID: 61, Name: "超时剧", Type: MediaTypeTV, TMDBID: 610, Season: intPtr(1), TotalEpisode: 10, State: "R"}
	mock.subs[61] = sub
	hash := "cccccccccccccccccccccccccccccccccccccccc"
	p.registerDownloadAdded(ctx, cfg, sub, hash, "qb", "Show.S01E01.1080p", "desc", "https://pt.site/download.php?id=1", "https://pt.site/details.php?id=1", "ptsite", []int{1})

	p.nowFunc = func() time.Time { return now.Add(200 * time.Minute) }
	act, detail := p.evaluateTorrentState(ctx, cfg, NormalizedTorrent{Downloader: "qb", Hash: hash, Title: "Show.S01E01.1080p", Progress: 0.02, State: "stalledDL"}, sub)
	if act != "manual_review" {
		t.Fatalf("expected manual_review at retry limit, got %q detail=%q", act, detail)
	}
	wantDetail := "订阅种子，下载时长 3.33 小时，超时窗口 1 小时内进度增长 2.00%，低于 10%（低进度删除 1/1 次）"
	if detail != wantDetail {
		t.Fatalf("timeout reason mismatch:\n got %q\nwant %q", detail, wantDetail)
	}
	if got := manualReviewTitleReason(detail); got != "订阅种子，下载连续超时，下载时长 3.33 小时，超时窗口 1 小时内进度增长 2.00%，低于 10%（低进度删除 1/1 次）" {
		t.Fatalf("manual review title reason mismatch: %q", got)
	}
	if got := manualReviewTitleReason("其他原因"); got != "下载连续超时，其他原因" {
		t.Fatalf("manual review title fallback mismatch: %q", got)
	}
}
