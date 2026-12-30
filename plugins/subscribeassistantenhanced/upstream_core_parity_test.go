package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// ---------------- 纯函数回归 ----------------

func TestUpstreamParityTorrentHostExplicitFlags(t *testing.T) {
	// 宿主 isPluginTorrentCompleted 对 99.99% 未完成任务给出 completed=false，即使带历史 completion_on 也不能被插件改判完成。
	info := normalizeHostTorrent("qb", "qBittorrent", map[string]any{
		"hash": "aabb", "name": "near-done", "size": float64(10000), "progress": 99.99,
		"state": "stalled", "raw_state": "stalledDL", "completed": false,
		"completion_on": float64(time.Now().Add(-time.Hour).Unix()), "seeding_time": float64(600),
		"queue_waiting": false,
	})
	if info.Completed {
		t.Fatalf("explicit completed=false must not be overridden by completion_on/progress: %+v", info)
	}
	q := normalizeHostTorrent("qb", "qBittorrent", map[string]any{
		"hash": "ccdd", "name": "queued", "size": float64(1000), "progress": float64(0),
		"state": "downloading", "raw_state": "downloading", "completed": false, "queue_waiting": true,
	})
	if !q.QueueWaiting || q.Completed {
		t.Fatalf("explicit queue_waiting=true must be honored: %+v", q)
	}
	// 旧宿主无 completed 字段时回退上游 _completion_status：体积兜底必须 >=100%，99.99% 不算完成。
	fallback := normalizeHostTorrent("qb", "qBittorrent", map[string]any{
		"hash": "eeff", "name": "fallback", "size": float64(1000), "progress": float64(99.99), "state": "downloading",
	})
	if fallback.Completed {
		t.Fatalf("fallback progress 99.99 must not count completed: %+v", fallback)
	}
	full := normalizeHostTorrent("qb", "qBittorrent", map[string]any{
		"hash": "0011", "size": float64(1000), "progress": float64(100), "state": "downloading",
	})
	if !full.Completed {
		t.Fatalf("fallback progress 100 should count completed: %+v", full)
	}
}

func TestUpstreamParityESignalAndScopeFuture(t *testing.T) {
	today := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	sc := SeasonScope{Season: intPtr(1), Total: 2, Episodes: []TMDBEpisode{
		{EpisodeNumber: 1, AirDate: "2026-12-10"}, {EpisodeNumber: 2, AirDate: "2026-12-20"},
	}}
	if sig := checkESignal(&MediaInfo{Status: "Ended", TMDBFound: false}, sc, today); sig != nil {
		t.Fatalf("tmdb_info absent (TMDBFound=false) must not use residual status for E signal: %+v", sig)
	}
	// finale 分支不依赖 tmdb_info 状态字段，但需唯一末位且已播出。
	scFin := SeasonScope{Season: intPtr(1), Total: 1, Episodes: []TMDBEpisode{{EpisodeNumber: 1, AirDate: "2026-12-20", EpisodeType: "finale"}}}
	if sig := checkESignal(&MediaInfo{Status: "", TMDBFound: false}, scFin, today); sig == nil || sig.Signals[0] != "E:finale" {
		t.Fatalf("finale branch should remain available: %+v", sig)
	}
	// 第 0 集已播基线：上游 _episode_number=0 非 None，后续无日期第 2 集属于未来集。
	scZero := SeasonScope{Episodes: []TMDBEpisode{
		{EpisodeNumber: 0, AirDate: "2026-12-18"}, {EpisodeNumber: 2, AirDate: ""},
	}}
	fut := scopeFutureEpisodes(scZero, today)
	if len(fut) != 1 || fut[0].EpisodeNumber != 2 {
		t.Fatalf("episode 0 last-aired baseline must still produce episode 2 future: %+v", fut)
	}
}

func TestUpstreamParityMissingSeasonAndWeakAlias(t *testing.T) {
	sub := &SubscribeRecord{Name: "剧", Type: MediaTypeTV, Season: intPtr(1), StartEpisode: 1, TotalEpisode: 12}
	// JSON 缺 season_number 时 Go 结构体零值为 0，上游 None 语义为季号通配，不能当作 S00 排除。
	eps := []TMDBEpisode{{EpisodeNumber: 10, SeasonNumber: 0, AirDate: "2026-12-01"}}
	if got := unknownTailEpisodeCount(sub, eps); got != 2 {
		t.Fatalf("missing season_number should match sub season; unknown tail want 2 got %d", got)
	}
	after := episodeCandidatesAfter(sub, []TMDBEpisode{{EpisodeNumber: 10, SeasonNumber: 0, AirDate: "2027-01-05"}}, time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC), false)
	if len(after) != 1 || after[0].EpisodeNumber != 10 {
		t.Fatalf("missing season_number candidate must not be dropped by season filter: %+v", after)
	}
	if !isWeakAlias("Kūrø LongName") { // 去空格 12 个 rune，UTF-8 13 字节：上游按字符数判定 weak
		t.Fatalf("weak alias length must use rune count not byte length")
	}
	if isWeakAlias("中文名") || isWeakAlias("Very Long English Alias") {
		t.Fatalf("CJK or >12 char ASCII alias must not be weak")
	}
}

func TestUpstreamParityNoDownloadAndResumeGuards(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	cfg.MovieNoDownloadDays = 30
	cfg.TVNoDownloadDays = 30
	cfg.NoDownloadActions = []string{"invalid_tv", "pause_tv"}
	sub := &SubscribeRecord{Name: "剧", Type: MediaTypeTV, Season: intPtr(1), Date: "2026-01-01 00:00:00"}
	mi := &MediaInfo{FirstAirDate: "2026-01-01"}
	if dec := evaluateNoDownloadPolicy(sub, mi, nil, cfg, now); dec != nil {
		t.Fatalf("upstream validates first suffix-matching action; invalid first item must yield nil, got %+v", dec)
	}
	p, mock := newTestPlugin(now)
	sub.State = "S"
	mock.subs[sub.ID] = sub
	changed, err := p.resumeSubscribe(context.Background(), cfg, sub, nil, true)
	if err != nil || changed {
		t.Fatalf("resume without plugin pause record must be no-op, got changed=%v err=%v", changed, err)
	}
	if mock.subs[sub.ID].State != "S" {
		t.Fatalf("resume without pause record must not change S state")
	}
}

func TestUpstreamParityObservationScopeAndGuardPrimary(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	p, _ := newTestPlugin(now)
	ctx := context.Background()
	sub := &SubscribeRecord{ID: 77, Name: "观察剧", Type: MediaTypeTV, Season: intPtr(1), TotalEpisode: 12}
	ident := makeSubscribeIdentity(sub)
	_ = p.store.UpdateBlocks(ctx, func(m map[string]ObservationRecord) bool {
		m["77"] = ObservationRecord{
			ObservationKind: ObsLowL, Signals: []string{"L:target_satisfied"}, Confidence: ConfidenceLow,
			TotalEpisode: 5, BlockedAt: float64(now.Add(-time.Hour).Unix()), Identity: &ident,
		}
		return true
	})
	sig := CompletionSignal{Completed: true, Confidence: ConfidenceLow, Stable: true, Signals: []string{"L:target_satisfied"}, Reason: "订阅目标范围已无待下载集"}
	ev := CompletionEvidence{ScopeTotal: 0, ObservationKind: ObsLowL, LocalSignal: &sig, PrimarySignal: sig}
	dec := checkObservation(ctx, p.store, sub, ev, p.cfg, now)
	if dec.Action != "hold" || dec.Reason == "观察期间目标总集数增长" {
		t.Fatalf("zero scope_total must not fall back to sub.total_episode and fake episode growth: %+v", dec)
	}

	high := CompletionSignal{Completed: true, Confidence: ConfidenceHigh, Stable: true, Signals: []string{"E:finale"}, Reason: "末集 finale", ScopeTotal: 12}
	otherPrimary := high
	otherPrimary.Reason = "另一条同标签但不同上下文的信号"
	evGuard := CompletionEvidence{HighCompletion: &high, PrimarySignal: otherPrimary, ObservationKind: ObsHighCompletion}
	gd := evaluateCompletionGuard(ctx, p.store, sub, evGuard, false, p.cfg, now)
	if gd.Allow {
		t.Fatalf("priority 2 high completion requires full signal equality, not just identical tags: %+v", gd)
	}
}

func TestUpstreamParityRecognitionCanonicalIdentity(t *testing.T) {
	ctx := context.Background()
	g := NewRecognitionGuard(nil, 100)
	cfg := DefaultConfig()
	cfg.RecognitionGuardMode = "balanced"
	cfg.RecognitionGuardCustomConfig = ""
	cfg.RecognitionGuardTMDBRecheckMode = "off"

	// 豆瓣主身份订阅携带遗留 TMDBID=777：不得用 777 触发显式 TMDB 错配否决。
	doubanSub := &SubscribeRecord{
		ID: 1, Name: "豆瓣剧", Type: MediaTypeTV, Season: intPtr(1), StartEpisode: 1, TotalEpisode: 12,
		MediaSource: "douban", MediaID: "12345", DoubanID: "12345", TMDBID: 777,
	}
	d := g.EvaluateSingle(ctx, cfg, doubanSub, &MediaInfo{TMDBFound: false}, nil, RecognitionCandidate{
		Title: "豆瓣剧 第1集 1080p", Year: 2026, Episodes: []int{1}, ExplicitTMDBID: 999,
	})
	if d.Code == "tmdb_id_mismatch" {
		t.Fatalf("residual TMDBID on non-TMDB subscription must not drive target.tmdb_id mismatch: %+v", d)
	}

	// TMDB 主身份订阅携带辅助豆瓣 ID：豆瓣辅助 ID 错配不得触发 douban_id_mismatch。
	tmdbSub := &SubscribeRecord{
		ID: 2, Name: "TMDB剧", Type: MediaTypeTV, Season: intPtr(1), StartEpisode: 1, TotalEpisode: 12,
		MediaSource: "themoviedb", MediaID: "500", TMDBID: 500, DoubanID: "1111",
	}
	d2 := g.EvaluateSingle(ctx, cfg, tmdbSub, &MediaInfo{TMDBFound: true}, nil, RecognitionCandidate{
		Title: "TMDB剧 第1集 1080p", Year: 2026, Episodes: []int{1}, ExplicitDoubanID: "2222",
	})
	if d2.Code == "douban_id_mismatch" {
		t.Fatalf("auxiliary DoubanID on TMDB-primary subscription must not drive target.douban_id mismatch: %+v", d2)
	}

	// TV 订阅 season 为 nil：目标范围不相交按范围原因否决，不虚构默认 S1 去判季冲突。
	nilSeasonSub := &SubscribeRecord{ID: 3, Name: "剧", Type: MediaTypeTV, StartEpisode: 5, TotalEpisode: 6}
	d3 := g.EvaluateSingle(ctx, cfg, nilSeasonSub, nil, nil, RecognitionCandidate{
		Title: "其它剧 S02E01", Year: 2026, Season: intPtr(2), Episodes: []int{1},
	})
	if d3.Code != "target_range_not_covered" || !strings.Contains(d3.Reason, "完全不相交") {
		t.Fatalf("nil target season should skip season conflict and reach disjoint-range check: %+v", d3)
	}

	// trusted same identity 快速放行 risk 默认为 none（与上游 _decision 默认值一致）。
	d4 := g.EvaluateSingle(ctx, cfg, tmdbSub, nil, nil, RecognitionCandidate{
		Title: "TMDB剧 第1集", Year: 2026, Episodes: []int{1},
		CandidateRecognized: true, MatchSource: "tmdbid", ExplicitTMDBID: 500,
	})
	if d4.Code != "candidate_same_identity" || d4.Risk != "none" {
		t.Fatalf("candidate_same_identity risk must default to none: %+v", d4)
	}
}

// ---------------- 同步钩子 ----------------

func TestUpstreamParityManifestDeclaresPhase3Hooks(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if m.Version != pluginVersion {
		t.Fatalf("manifest version must remain 0.9.32, got %s", m.Version)
	}
	for _, h := range []string{
		pluginsdk.HookPluginDataReset, pluginsdk.HookSubscribeCompletionCheck,
		pluginsdk.HookSubscribeEpisodesRefresh, pluginsdk.HookResourceSelection,
		pluginsdk.HookResourceSubmit, pluginsdk.HookResourceDownload, pluginsdk.HookTransferIntercept,
	} {
		if !m.HasHook(h) {
			t.Fatalf("manifest missing hook %q", h)
		}
	}
}

func TestUpstreamParityWashSerialPure(t *testing.T) {
	nowSec := float64(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC).Unix())
	cands := []pluginsdk.ResourceSelectionCandidate{
		{CandidateID: "a", Title: "A", Episodes: []int{3}},
		{CandidateID: "b", Title: "B", Episodes: []int{4}},
	}
	// 整部洗版：下载待定时整体串行，拒绝全部后续候选。
	fullSub := &SubscribeRecord{ID: 10, Type: MediaTypeTV, BestVersion: true, BestVersionFull: true}
	task := SubscribeTask{DownloadPending: map[string]DownloadPendingEntry{"h1": {Hash: "h1", StartedAt: nowSec, Episodes: []int{3}}}}
	kept, rej := filterWashSerialCandidates(fullSub, task, map[string]TorrentTask{"h1": {Hash: "h1", Episodes: []int{3}}}, true, nowSec, cands)
	if len(kept) != 0 || len(rej) != 2 {
		t.Fatalf("full BV wash serial should reject all candidates while pending: kept=%d rej=%v", len(kept), rej)
	}
	// 分集洗版：只拒绝覆盖待定集 E03 的候选，保留 E04。
	epSub := &SubscribeRecord{ID: 11, Type: MediaTypeTV, BestVersion: true, BestVersionFull: false}
	kept, rej = filterWashSerialCandidates(epSub, task, map[string]TorrentTask{"h1": {Hash: "h1", Episodes: []int{3}}}, true, nowSec, cands)
	if len(kept) != 1 || kept[0].CandidateID != "b" || len(rej) != 1 {
		t.Fatalf("episode BV serial should only reject overlapping E03: kept=%+v rej=%v", kept, rej)
	}
	// 开关关闭不拦截。
	kept, _ = filterWashSerialCandidates(fullSub, task, nil, false, nowSec, cands)
	if len(kept) != 2 {
		t.Fatalf("pending_download_enabled=false must bypass wash serial")
	}
}

func TestUpstreamParitySelectionSubmitAndDownloadHooks(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	sub := &SubscribeRecord{
		ID: 21, Name: "热播剧", Type: MediaTypeTV, Season: intPtr(1), State: "R",
		MediaSource: "themoviedb", MediaID: "2100", TMDBID: 2100, TotalEpisode: 12, StartEpisode: 1,
	}
	mock.subs[sub.ID] = sub

	// 1. skip_deletion 预下载按真实 info_hash 拦截；resource.submit 对手动下载（无 SubscribeID）放行。
	_ = p.store.UpdateDeletes(ctx, func(m map[string]DeleteRecord) bool {
		m["deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"] = DeleteRecord{
			Hash: "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", DeleteTime: float64(now.Unix()), DeleteType: "timeout",
		}
		return true
	})
	cfg := p.cfg
	cfg.SkipDeletion = true
	cfg.SiteTotalProbeEnabled = false
	cfg.SiteCompletionEvidenceEnable = false
	p.cfg = cfg

	selResp, err := p.OnResourceSelection(ctx, pluginsdk.ResourceSelectionRequest{
		Subscribe: &pluginsdk.SubscribeLifecycleEventData{
			SubscribeID: sub.ID, Name: sub.Name, Type: MediaTypeTV, Season: intPtr(1),
			MediaSource: "themoviedb", MediaID: "2100", TotalEpisode: intPtr(12),
		},
		Candidates: []pluginsdk.ResourceSelectionCandidate{
			{CandidateID: "bad", Title: "热播剧 S01E01", InfoHash: "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", Episodes: []int{1}},
			{CandidateID: "ok", Title: "热播剧 S01E02", InfoHash: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Episodes: []int{2}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, hit := selResp.RejectIDs["bad"]; !hit {
		t.Fatalf("resource.selection must reject fingerprint-matching hash: %+v", selResp)
	}
	if _, hit := selResp.RejectIDs["ok"]; hit {
		t.Fatalf("clean hash must not be rejected: %+v", selResp)
	}

	submitCancel, _ := p.OnResourceSubmit(ctx, pluginsdk.ResourceSubmitRequest{
		SubscribeID: sub.ID, InfoHash: "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", Title: "热播剧",
	})
	if !submitCancel.Cancel {
		t.Fatalf("resource.submit must cancel real info_hash hit for auto subscription")
	}
	submitManual, _ := p.OnResourceSubmit(ctx, pluginsdk.ResourceSubmitRequest{
		SubscribeID: 0, InfoHash: "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", Title: "手动指定",
	})
	if submitManual.Cancel {
		t.Fatalf("manual user-specified download (no SubscribeID) must not be cancelled by skip_deletion")
	}

	// 2. resource.download 在 DownloadAdded 前建立无 hash 下载待定，且不提前把宿主 DB 改 P 或锁 99 集。
	beforeTotal := mock.subs[sub.ID].TotalEpisode
	dlResp, err := p.OnResourceDownload(ctx, pluginsdk.ResourceDownloadRequest{
		SubscribeID: sub.ID, HasHash: true, InfoHash: "abcdabcdabcdabcdabcdabcdabcdabcdabcdabcd",
		Title: "HotShow.S01E05.1080p", Episodes: []int{5}, Downloader: "qb",
	})
	if err != nil || dlResp.Cancel || dlResp.MarkPending {
		t.Fatalf("unexpected resource.download decision: %+v err=%v", dlResp, err)
	}
	if mock.subs[sub.ID].State != "R" || mock.subs[sub.ID].TotalEpisode != beforeTotal {
		t.Fatalf("resource.download must not mutate host DB state/total before dispatch: %+v", mock.subs[sub.ID])
	}
	if !p.hasActiveDownloads(ctx, sub.ID) {
		t.Fatalf("pre-download pending must immediately count as active download")
	}
	// DownloadAdded 正式登记后应消费无 hash 占位而非重复残留。
	p.registerDownloadAdded(ctx, cfg, sub, "abcdabcdabcdabcdabcdabcdabcdabcdabcdabcd", "qb", "HotShow.S01E05.1080p", "", "", "", "站A", []int{5})
	st, _ := p.store.GetSubscribeTask(ctx, sub.ID)
	for _, e := range st.DownloadPending {
		if e.Hash == "" {
			t.Fatalf("hashless pending placeholder should be consumed by matching hash download: %+v", st.DownloadPending)
		}
	}

	// 3. 站点分类前置季校验：错季候选不能提供扩集证据，季匹配且 TotalEpisode=16 才能 ahead。
	otherSeason := classifySiteCandidates(sub, []DecisionCandidateBrief{
		{Title: "热播剧 S02E16", Episodes: []int{16}, TotalEpisode: 16, Season: intPtr(2), HasSiteMeta: true},
	}, 12, now)
	if otherSeason.Kind != "site_conflict" || otherSeason.MatchLevel != "season_conflict" {
		t.Fatalf("wrong-season ahead candidate must be season_conflict, got %+v", otherSeason)
	}
	multiSeason := classifySiteCandidates(sub, []DecisionCandidateBrief{
		{Title: "热播剧 S01-S02", Episodes: []int{16}, TotalEpisode: 16, SeasonList: []int{1, 2}, HasSiteMeta: true},
	}, 12, now)
	if multiSeason.Kind != "site_conflict" || multiSeason.MatchLevel != "multi_season" {
		t.Fatalf("multi-season candidate must be multi_season conflict, got %+v", multiSeason)
	}
	ahead := classifySiteCandidates(sub, []DecisionCandidateBrief{
		{Title: "热播剧 S01E16", Episodes: []int{16}, TotalEpisode: 16, Season: intPtr(1), SeasonList: []int{1}, HasSiteMeta: true},
	}, 12, now)
	if ahead.Kind != "site_total_ahead" || ahead.SiteTotal != 16 {
		t.Fatalf("valid season meta candidate should yield site_total_ahead with meta total 16: %+v", ahead)
	}
}

func TestUpstreamParityEpisodesRefreshHookLeaseAndVolatility(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	p.cfg.SiteTotalProbeEnabled = true
	p.cfg.VolatilityEnabled = true
	sub := &SubscribeRecord{
		ID: 31, Name: "站点剧", Type: MediaTypeTV, Season: intPtr(1), State: "R",
		MediaSource: "themoviedb", MediaID: "3100", TMDBID: 3100, TotalEpisode: 12, StartEpisode: 1,
	}
	mock.subs[sub.ID] = sub
	// 预置非过期的站点扩集快照（kind=site_total_ahead，候选 16 > 当前 12）。
	saveSiteEvidenceSnapshot(ctx, p.store, sub, SiteEvidenceSnapshot{
		Kind: "site_total_ahead", Confidence: ConfidenceMedium, MatchLevel: "strict",
		SiteCandidateTotal: 16, MaxEpisode: 16, Reason: "站点候选最大集数 16 大于当前目标 12",
		ObservedAt: now.UTC().Format(time.RFC3339), ExpiresAt: now.Add(24 * time.Hour).UTC().Format(time.RFC3339),
	})

	resp, err := p.OnSubscribeEpisodesRefresh(ctx, pluginsdk.SubscribeEpisodesRefreshRequest{
		Subscribe: pluginsdk.SubscribeLifecycleEventData{
			SubscribeID: sub.ID, Name: sub.Name, Type: MediaTypeTV, Season: intPtr(1),
			MediaSource: "themoviedb", MediaID: "3100", TotalEpisode: intPtr(12),
		},
		TotalEpisode: 12, ResolvedTotalEpisode: 13,
	})
	if err != nil || !resp.Override || resp.TotalEpisode == nil || *resp.TotalEpisode != 16 || resp.Source != "站点集数探测" {
		t.Fatalf("expected site lease override to 16 via refresh hook, got %+v err=%v", resp, err)
	}
	// 宿主钩子模式负责写回 total；插件钩子本身不直接调 UpdateSubscribe。
	if mock.subs[sub.ID].TotalEpisode != 12 {
		t.Fatalf("refresh hook must return override to host rather than directly mutating subscription total: %d", mock.subs[sub.ID].TotalEpisode)
	}
	// F 波动采样必须记录刷新的当前总集数（ResolvedTotalEpisode=13），而非订阅锁定/当前目标 12。
	vol := p.store.ReadVolatility(ctx)[strconv.FormatInt(sub.ID, 10)]
	if vol.LastTotal != 13 {
		t.Fatalf("volatility record must use refreshed current_total_episode=13, got %d", vol.LastTotal)
	}
	if !p.refreshHookSeen.Load() {
		t.Fatalf("refresh hook seen flag should be set")
	}
}

type mediaFileRecorderAPI struct {
	HostAPI
	mu        sync.Mutex
	deleted   []string
	failPaths map[string]bool
}

func (m *mediaFileRecorderAPI) DeleteMediaFile(_ context.Context, storage, path string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failPaths[path] {
		return false, fmt.Errorf("模拟删除失败: %s", path)
	}
	m.deleted = append(m.deleted, storage+":"+path)
	return true, nil
}

func TestUpstreamParityTransferInterceptPathDeletion(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	rec := &mediaFileRecorderAPI{HostAPI: mock, failPaths: map[string]bool{"/lib/e2.mkv": true}}
	p.api = rec
	p.cfg.Notify = false

	key := "themoviedb|3200|S01|normal|1,2"
	_ = p.store.UpdateCleanupHistories(ctx, func(m map[string]CleanupSnapshot) bool {
		m[key] = CleanupSnapshot{
			SubscribeID: 32, MediaSource: "themoviedb", MediaID: "3200", OriginMediaSource: "themoviedb", OriginMediaID: "3200",
			Type: MediaTypeTV, Season: "S01", Scene: "normal", TargetEpisodes: []int{1, 2},
			ModeLabel: "普通订阅", Time: float64(now.Unix()),
			Histories: []TransferHistoryEntry{
				{ID: 901, Episodes: "E01", Dest: "/lib/e1.mkv", DestStorage: "local"},
				{ID: 902, Episodes: "E02", Dest: "/lib/e2.mkv", DestStorage: "local"},
			},
		}
		return true
	})
	// 即使新文件目标路径与旧目标文件路径完全相同（洗版同文件名），也在新文件写入前按快照删除旧文件，
	// 且只对成功删除的集从快照移除；E02 删除失败则保留对应条目，不取消本次整理。
	resp, err := p.OnTransferIntercept(ctx, pluginsdk.TransferInterceptRequest{
		SubscribeID: 32, TMDBID: 3200, MediaType: MediaTypeTV, Season: intPtr(1),
		Episodes: []int{1}, Dest: "/lib/e1.mkv",
	})
	if err != nil || resp.Cancel {
		t.Fatalf("transfer.intercept should pre-clean without cancelling transfer: %+v err=%v", resp, err)
	}
	if len(rec.deleted) != 1 || rec.deleted[0] != "local:/lib/e1.mkv" {
		t.Fatalf("expected only E01 dest file deleted by path, got %+v", rec.deleted)
	}
	// 路径删除模式下绝不能再对已被 Stage 1 删除的整理历史 ID 调 DeleteTransferHistory。
	if len(mock.deletedTransfers) != 0 {
		t.Fatalf("Stage 2 must not re-delete transfer history IDs already removed in Stage 1: %+v", mock.deletedTransfers)
	}
	// E01 消费后快照不再存在；E02 未被本次集数消费仍保留在剩余快照中。
	remaining, ok := p.store.ReadCleanupHistories(ctx)[key]
	if !ok || len(remaining.Histories) != 1 || remaining.Histories[0].ID != 902 {
		t.Fatalf("unclaimed E02 history must remain in snapshot: ok=%v snap=%+v", ok, remaining)
	}
	// 显式 meta 集数缺失时按集场景拒绝消费（上游 _match_clear_history_task 的 meta_episodes 保护）。
	p.OnTransferIntercept(ctx, pluginsdk.TransferInterceptRequest{
		SubscribeID: 32, TMDBID: 3200, MediaType: MediaTypeTV, Season: intPtr(1), Episodes: nil,
	})
	if len(rec.deleted) != 1 {
		t.Fatalf("missing explicit episodes must not trigger episode-scoped Stage 2 deletion")
	}
}

// startSAECustomUDS 启动自定义 Unix Socket 宿主桥用于真实 MPClient + HostClient 集成验证。
func startSAECustomUDS(t *testing.T, handler http.Handler) *pluginsdk.HostClient {
	t.Helper()
	sockPath := filepath.Join(os.TempDir(), fmt.Sprintf("sae_parity_%d_%d.sock", os.Getpid(), time.Now().UnixNano()%10000000))
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Skipf("当前环境不支持 Unix domain socket: %v", err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
		_ = os.Remove(sockPath)
	})
	return pluginsdk.NewHostClient(sockPath, "test-token")
}

func TestUpstreamParityRealHostBridgeTwoStageCleanup(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	deletedHistoryIDs := map[int64]bool{}
	var historyDeleteCalls []pluginsdk.DeleteTransferHistoryRequest
	var storageDeletePaths []string
	deadHistoryCalls := 0

	host := startSAECustomUDS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/host/v1/capabilities":
			_ = json.NewEncoder(w).Encode(pluginsdk.HostCapabilitiesResponse{
				CoreVersion: "v1.0.17", APIVersion: 1,
				Features: []string{pluginsdk.HostFeatureTransferHistoryDeleteGuard},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/host/v1/transfer/history/delete":
			var req pluginsdk.DeleteTransferHistoryRequest
			_ = json.Unmarshal(raw, &req)
			historyDeleteCalls = append(historyDeleteCalls, req)
			if deletedHistoryIDs[req.ID] {
				// 与真实宿主 deleteTransferHistoryCore 一致：记录行已删除时再次按 ID 删除返回 404。
				deadHistoryCalls++
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "message": "整理历史记录不存在"})
				return
			}
			deletedHistoryIDs[req.ID] = true
			_ = json.NewEncoder(w).Encode(pluginsdk.DeleteTransferHistoryResponse{
				Success: true, ID: req.ID, RecordDeleted: true, SrcDeleted: req.DeleteSrc,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/host/v1/storage/delete-file":
			var req pluginsdk.DeleteStorageFileRequest
			_ = json.Unmarshal(raw, &req)
			storageDeletePaths = append(storageDeletePaths, req.Storage+":"+req.Path)
			if strings.Contains(req.Path, "gone") {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "message": "存储文件不存在"})
				return
			}
			_ = json.NewEncoder(w).Encode(pluginsdk.StorageDeleteResponse{
				Success: true, Deleted: true, Storage: req.Storage, Path: req.Path,
			})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"items":[],"data":[],"success":true}`))
		}
	}))

	p, _ := newTestPlugin(now)
	p.api = NewMPClient(host, func() Config { return p.currentConfig() })
	p.cfg.SubscriptionCleanupHistoryType = "tv"
	p.cfg.SubscriptionCleanupHistoryScenes = []string{"best_version_episode"}
	p.cfg.Notify = false

	sub := &SubscribeRecord{
		ID: 60, Name: "清理剧", Type: MediaTypeTV, MediaSource: "themoviedb", MediaID: "600", TMDBID: 600,
		Season: intPtr(1), StartEpisode: 1, TotalEpisode: 12, BestVersion: true, BestVersionFull: false,
	}
	// 构造两条整理历史供 Stage 1 查询：真实 MPClient 走 /host/v1/transfer/history —— 上面的 default 分支返回空，
	// 因此直接向 store 注入快照验证 Stage 2 真实桥删除路径，同时单独调用 MPClient.DeleteTransferHistory 验证 Stage 1 已删记录。
	if err := p.api.DeleteTransferHistory(context.Background(), 901, true, false, false); err != nil {
		t.Fatalf("Stage 1 history delete failed: %v", err)
	}
	_ = p.store.UpdateCleanupHistories(context.Background(), func(m map[string]CleanupSnapshot) bool {
		m["k1"] = CleanupSnapshot{
			SubscribeID: sub.ID, MediaSource: "themoviedb", MediaID: "600", Type: MediaTypeTV, Season: "S01",
			Scene: "best_version_episode", TargetEpisodes: []int{1, 2}, Time: float64(now.Unix()),
			Histories: []TransferHistoryEntry{
				{ID: 901, Episodes: "E01", Dest: "/media/e1.mkv", DestStorage: "local"},
				{ID: 902, Episodes: "E02", Dest: "/media/gone_e2.mkv", DestStorage: "local"},
			},
		}
		return true
	})
	// Stage 2 分两次按集消费：第一次消费 E01 后 E02 仍在剩余快照；第二次 E02 目标文件已不存在（404）按幂等成功处理并清空快照。
	p.handleTransferStageHistoryCleanup(context.Background(), p.cfg, 600, MediaTypeTV, intPtr(1), intPtr(1), "/media/e1.mkv")
	if _, ok := p.store.ReadCleanupHistories(context.Background())["k1"]; !ok {
		t.Fatalf("after consuming only E01, remaining E02 snapshot must still exist")
	}
	p.handleTransferStageHistoryCleanup(context.Background(), p.cfg, 600, MediaTypeTV, intPtr(1), intPtr(2), "/media/e2.mkv")

	mu.Lock()
	defer mu.Unlock()
	if deadHistoryCalls != 0 {
		t.Fatalf("Stage 2 must never re-delete an already-deleted history row (got %d extra ID delete calls)", deadHistoryCalls)
	}
	if len(historyDeleteCalls) != 1 {
		t.Fatalf("expected exactly 1 history delete (Stage 1), got %d", len(historyDeleteCalls))
	}
	if len(storageDeletePaths) != 2 {
		t.Fatalf("expected both dest paths to go through storage/delete-file (incl. idempotent 404), got %+v", storageDeletePaths)
	}
	if _, ok := p.store.ReadCleanupHistories(context.Background())["k1"]; ok {
		t.Fatalf("snapshot should be fully consumed even when dest file was already missing (404)")
	}
}

func TestUpstreamParitySiteIdentityMetaConflict(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	sub := &SubscribeRecord{ID: 88, Name: "剧", Type: MediaTypeTV, Season: intPtr(1), MediaSource: "themoviedb", MediaID: "3100", TMDBID: 3100}
	snap := classifySiteCandidates(sub, []DecisionCandidateBrief{
		{Title: "剧 S01E16 完结", Episodes: []int{16}, TotalEpisode: 16, Season: intPtr(1), TMDBID: 9999, HasSiteMeta: true, HasIdentityMeta: true},
	}, 12, now)
	if snap.Kind != "site_conflict" || snap.MatchLevel != "identity_conflict" {
		t.Fatalf("explicit mismatched TMDB identity must yield identity_conflict, got %+v", snap)
	}
}

type failKeyKV struct {
	inner   KVBackend
	failKey string
}

func (f *failKeyKV) KVGet(ctx context.Context, key string, dst any) (bool, error) {
	return f.inner.KVGet(ctx, key, dst)
}

func (f *failKeyKV) KVSet(ctx context.Context, key string, value any) error {
	if key == f.failKey {
		return fmt.Errorf("KV 写入失败模拟: %s", key)
	}
	return f.inner.KVSet(ctx, key, value)
}

func TestUpstreamParityConverterSnapshotFailureAborts(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	p.store = NewTaskStore(&failKeyKV{inner: NewMemoryKV(), failKey: kvSnapshots})
	p.cfg.BestVersionEpisodeToFull = true
	p.cfg.Notify = false
	sub := &SubscribeRecord{
		ID: 66, Name: "分集洗版剧", Type: MediaTypeTV, Season: intPtr(1), MediaSource: "themoviedb", MediaID: "6600", TMDBID: 6600,
		StartEpisode: 1, TotalEpisode: 2, BestVersion: true, BestVersionFull: false,
	}
	mock.subs[sub.ID] = sub
	mock.mediaInfos[sub.ID] = &MediaInfo{Type: MediaTypeTV, TMDBID: 6600, MediaSource: "themoviedb", TMDBFound: true}
	mock.mediaExists[sub.ID] = []int{1, 2}

	ok := p.convertEpisodeBestVersionToFullIfReady(context.Background(), p.cfg, sub, "单元测试")
	if ok {
		t.Fatalf("converter must abort when completion snapshot persistence fails")
	}
	if len(mock.subHistory) != 0 {
		t.Fatalf("upstream snapshot-first order must abort before archiving subscription history on snapshot failure")
	}
}

func TestUpstreamParitySelectionHookRecognitionAndSiteSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	sub := &SubscribeRecord{
		ID: 91, Name: "热播剧", Type: MediaTypeTV, Season: intPtr(1), State: "R",
		MediaSource: "themoviedb", MediaID: "9100", TMDBID: 9100, TotalEpisode: 12, StartEpisode: 1,
	}
	mock.subs[sub.ID] = sub
	p.cfg.RecognitionGuardMode = "strict"
	p.cfg.RecognitionGuardTMDBRecheckMode = "off"
	p.cfg.RecognitionGuardCustomConfig = `{"keywords":{"hard_block":["绝对不要"]}}`
	p.cfg.RecognitionGuardNotify = "off"
	p.cfg.SiteTotalProbeEnabled = true
	p.cfg.SkipDeletion = false

	resp, err := p.OnResourceSelection(ctx, pluginsdk.ResourceSelectionRequest{
		Subscribe: &pluginsdk.SubscribeLifecycleEventData{
			SubscribeID: sub.ID, Name: sub.Name, Type: MediaTypeTV, Season: intPtr(1), State: "R",
			MediaSource: "themoviedb", MediaID: "9100", TotalEpisode: intPtr(12),
		},
		Candidates: []pluginsdk.ResourceSelectionCandidate{
			{CandidateID: "blocked", Title: "绝对不要 热播剧 S01E03", BeginSeason: intPtr(1), Episodes: []int{3}},
			{CandidateID: "keep", Title: "热播剧 S01E02 2026", BeginSeason: intPtr(1), Episodes: []int{2}, TotalEpisode: 16},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := resp.RejectIDs["blocked"]; !ok {
		t.Fatalf("hard_block candidate should be rejected by selection hook: %+v", resp)
	}
	if _, ok := resp.RejectIDs["keep"]; ok {
		t.Fatalf("clean episode 16 candidate must survive selection hook: %+v", resp)
	}
	row, ok := p.store.ReadSiteEvidence(ctx)[strconv.FormatInt(sub.ID, 10)]
	if !ok || row.Snapshot == nil || row.Snapshot.Kind != "site_total_ahead" || row.Snapshot.SiteCandidateTotal != 16 {
		t.Fatalf("selection hook should persist ahead site evidence snapshot for eligible sub: %+v", row)
	}
	if !p.selectionHookSeen.Load() {
		t.Fatalf("selectionHookSeen flag must be set")
	}
}
