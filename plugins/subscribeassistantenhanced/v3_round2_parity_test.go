package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// ==================== 1. 主程序缺集口径对齐（resolve_subscribe_missing） ====================

func TestCheckLSignalUsesEffectiveTotalFromScope(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	_, mock := newTestPlugin(now)
	ctx := context.Background()

	sub := &SubscribeRecord{
		ID: 61, Name: "增集剧", Type: MediaTypeTV, TMDBID: 610, Season: intPtr(1),
		StartEpisode: 1, TotalEpisode: 12, LackEpisode: 0, State: "R",
	}
	mock.subs[sub.ID] = sub
	mock.mediaExists[sub.ID] = makeRange(1, 12)

	// TMDB scope already has 15 episodes while persisted total_episode is stale (12).
	eps15 := make([]TMDBEpisode, 15)
	for i := range eps15 {
		eps15[i] = TMDBEpisode{SeasonNumber: 1, EpisodeNumber: i + 1, AirDate: "2026-10-01"}
	}
	mi := &MediaInfo{Type: MediaTypeTV, TMDBID: 610, Status: "Returning Series", TMDBFound: true}

	scope := SeasonScope{TMDBID: 610, Season: intPtr(1), Episodes: eps15, Total: 15}
	if sig, blk := checkLSignal(ctx, mock, sub, scope, mi, eps15); sig != nil || blk != "主程序缺集口径未满足，未命中 L" {
		t.Fatalf("stale total must not satisfy L against effective total 15, got sig=%+v blk=%q", sig, blk)
	}

	// Manual total episode keeps the persisted target range (12), so 1..12 in library satisfies L.
	manual := *sub
	manual.Note = map[string]any{"manual_total_episode": true}
	scope12 := SeasonScope{TMDBID: 610, Season: intPtr(1), Episodes: eps15[:12], Total: 12}
	if sig, blk := checkLSignal(ctx, mock, &manual, scope12, mi, eps15); sig == nil || blk != "" {
		t.Fatalf("manual total should satisfy L on 1..12, got sig=%+v blk=%q", sig, blk)
	}
	_ = scope
}

func TestResolveSubscribeMissingSubtractsNoteEpisodes(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	_, mock := newTestPlugin(now)
	ctx := context.Background()

	sub := &SubscribeRecord{
		ID: 62, Name: "已下载剧", Type: MediaTypeTV, TMDBID: 620, Season: intPtr(1),
		StartEpisode: 1, TotalEpisode: 3, State: "R",
		CompletedEpisodes: []int{1, 2, 3},
	}
	mock.subs[sub.ID] = sub
	// No library episodes at all: missing 1..3 must be cleared by download history.
	if ok, blk := resolveSubscribeMissing(ctx, mock, sub, nil, nil, false); !ok {
		t.Fatalf("download history should satisfy missing query, blocked=%q", blk)
	}

	// Same sub with only episodes 1..2 downloaded stays unsatisfied.
	partial := *sub
	partial.CompletedEpisodes = []int{1, 2}
	if ok, _ := resolveSubscribeMissing(ctx, mock, &partial, nil, nil, false); ok {
		t.Fatal("partial download history must not satisfy L")
	}
}

func TestResolveSubscribeMissingBestVersionSemantics(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	_, mock := newTestPlugin(now)
	ctx := context.Background()

	// Full best-version TV never satisfies the target-missing query for L.
	full := &SubscribeRecord{
		ID: 63, Name: "全集洗版", Type: MediaTypeTV, TMDBID: 630, Season: intPtr(1),
		StartEpisode: 1, TotalEpisode: 3, BestVersion: true, BestVersionFull: true, State: "R",
	}
	mock.subs[full.ID] = full
	mock.mediaExists[full.ID] = []int{1, 2, 3}
	if ok, _ := resolveSubscribeMissing(ctx, mock, full, nil, nil, false); ok {
		t.Fatal("full best-version TV must not satisfy L by library presence")
	}

	// Episode best-version with accept_downloaded=true accepts any downloaded version (priority>0).
	ep := &SubscribeRecord{
		ID: 64, Name: "分集洗版", Type: MediaTypeTV, TMDBID: 640, Season: intPtr(1),
		StartEpisode: 1, TotalEpisode: 3, BestVersion: true, BestVersionFull: false, State: "R",
		CompletedEpisodes: []int{1},
		EpisodePriority:   map[string]int{"2": 60},
	}
	mock.subs[ep.ID] = ep
	if ok, _ := resolveSubscribeMissing(ctx, mock, ep, nil, nil, true); ok {
		t.Fatal("pending episode 3 must keep L unsatisfied")
	}
	ep.EpisodePriority["3"] = 10
	if ok, blk := resolveSubscribeMissing(ctx, mock, ep, nil, nil, true); !ok {
		t.Fatalf("all target episodes downloaded should satisfy L, blocked=%q", blk)
	}

	// Without accept_downloaded, completion requires priority == 100 for every target episode.
	ep.EpisodePriority = map[string]int{"1": 100, "2": 100, "3": 99}
	if ok, _ := resolveSubscribeMissing(ctx, mock, ep, nil, nil, false); ok {
		t.Fatal("priority<100 must not satisfy non-accept-downloaded completion")
	}
	ep.EpisodePriority["3"] = 100
	if ok, blk := resolveSubscribeMissing(ctx, mock, ep, nil, nil, false); !ok {
		t.Fatalf("priority==100 should satisfy completion, blocked=%q", blk)
	}
	// Legacy fallback: empty episode_priority uses current_priority for all target episodes.
	legacy := &SubscribeRecord{
		ID: 65, Name: "旧分集洗版", Type: MediaTypeTV, TMDBID: 650, Season: intPtr(1),
		StartEpisode: 1, TotalEpisode: 3, BestVersion: true, CurrentPriority: 100, State: "R",
	}
	mock.subs[legacy.ID] = legacy
	if ok, blk := resolveSubscribeMissing(ctx, mock, legacy, nil, nil, false); !ok {
		t.Fatalf("current_priority fallback should satisfy episode completion, blocked=%q", blk)
	}

	// Movie best-version only completes at current_priority >= 100.
	movie := &SubscribeRecord{ID: 66, Name: "电影洗版", Type: MediaTypeMovie, TMDBID: 660, BestVersion: true, CurrentPriority: 80}
	mock.subs[movie.ID] = movie
	if ok, _ := resolveSubscribeMissing(ctx, mock, movie, nil, nil, false); ok {
		t.Fatal("movie best-version below priority 100 must not satisfy L")
	}
	movie.CurrentPriority = 100
	if ok, blk := resolveSubscribeMissing(ctx, mock, movie, nil, nil, false); !ok {
		t.Fatalf("movie best-version priority 100 should satisfy L, blocked=%q", blk)
	}
}

// ==================== 2. 站点租约：租约满足判定与高置信完结清理 ====================

func TestSiteLeaseTargetSatisfiedSuppressesAfterSixHours(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	p, mock := newTestPlugin(now)
	p.cfg.SiteTotalProbeEnabled = true

	sub := &SubscribeRecord{
		ID: 71, Name: "站点扩集剧", Type: MediaTypeTV, TMDBID: 710, Season: intPtr(1),
		TotalEpisode: 12, State: "R",
	}
	mock.subs[sub.ID] = sub
	snap := SiteEvidenceSnapshot{
		Kind: "site_total_ahead", Confidence: ConfidenceMedium, MatchLevel: "strict",
		SiteCandidateTotal: 16, ObservedAt: now.UTC().Format(time.RFC3339),
		ExpiresAt: now.UTC().Add(siteEvidenceTTLHours * time.Hour).Format(time.RFC3339),
	}
	saveSiteEvidenceSnapshot(ctx, p.store, sub, snap)

	if tot, _ := evaluateSiteLease(ctx, p.store, mock, sub, nil, nil, 12, p.cfg, now); tot != 16 {
		t.Fatalf("expected lease expansion to 16, got %d", tot)
	}
	// +3h (<6h): lease still applied even though library now covers 16.
	mock.mediaExists[sub.ID] = makeRange(1, 16)
	if tot, _ := evaluateSiteLease(ctx, p.store, mock, sub, nil, nil, 12, p.cfg, now.Add(3*time.Hour)); tot != 16 {
		t.Fatalf("expected lease held within 6h, got %d", tot)
	}
	// +7h (>=6h): library satisfies the leased target -> suppress without clearing.
	if tot, _ := evaluateSiteLease(ctx, p.store, mock, sub, nil, nil, 12, p.cfg, now.Add(7*time.Hour)); tot != 0 {
		t.Fatalf("expected lease suppressed once target satisfied, got %d", tot)
	}
}

func TestSiteLeaseHighConfidenceCompletionClearsLease(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	p, mock := newTestPlugin(now)
	p.cfg.SiteTotalProbeEnabled = true

	sub := &SubscribeRecord{
		ID: 72, Name: "完结剧", Type: MediaTypeTV, TMDBID: 720, Season: intPtr(1),
		TotalEpisode: 12, State: "R",
	}
	mock.subs[sub.ID] = sub
	exp := now.UTC().Add(siteEvidenceTTLHours * time.Hour).Format(time.RFC3339)
	saveSiteEvidenceSnapshot(ctx, p.store, sub, SiteEvidenceSnapshot{
		Kind: "site_total_ahead", Confidence: ConfidenceMedium, MatchLevel: "strict",
		SiteCandidateTotal: 16, ObservedAt: now.UTC().Format(time.RFC3339), ExpiresAt: exp,
	})

	// Branch B: TMDB finale confirms completion -> lease evidence removed even without applied marker.
	eps := make([]TMDBEpisode, 12)
	for i := range eps {
		eps[i] = TMDBEpisode{SeasonNumber: 1, EpisodeNumber: i + 1, AirDate: "2026-10-01"}
	}
	eps[11].EpisodeType = "finale"
	mi := &MediaInfo{Type: MediaTypeTV, TMDBID: 720, Status: "Returning Series", TMDBFound: true}
	if tot, _ := evaluateSiteLease(ctx, p.store, mock, sub, mi, eps, 12, p.cfg, now); tot != 0 {
		t.Fatalf("expected high-confidence finale to stop site expansion, got %d", tot)
	}
	if rows := p.store.ReadSiteEvidence(ctx); len(rows) != 0 {
		t.Fatalf("expected lease evidence cleared on TMDB completion, got %+v", rows)
	}

	// Branch A: active lease cleared when TMDB status becomes Ended.
	saveSiteEvidenceSnapshot(ctx, p.store, sub, SiteEvidenceSnapshot{
		Kind: "site_total_ahead", Confidence: ConfidenceMedium, MatchLevel: "strict",
		SiteCandidateTotal: 16, ObservedAt: now.UTC().Format(time.RFC3339), ExpiresAt: exp,
	})
	if tot, _ := evaluateSiteLease(ctx, p.store, mock, sub, nil, nil, 12, p.cfg, now); tot != 16 {
		t.Fatalf("expected lease applied, got %d", tot)
	}
	ended := &MediaInfo{Type: MediaTypeTV, TMDBID: 720, Status: "Ended", TMDBFound: true}
	if tot, _ := evaluateSiteLease(ctx, p.store, mock, sub, ended, eps, 12, p.cfg, now.Add(time.Hour)); tot != 0 {
		t.Fatalf("expected active lease cleared on Ended status, got %d", tot)
	}
	if rows := p.store.ReadSiteEvidence(ctx); len(rows) != 0 {
		t.Fatalf("expected applied lease cleared, got %+v", rows)
	}
}

// ==================== 3. 暂停恢复通知文案对齐 ====================

func TestFormatPauseResumeDetailUpstreamParity(t *testing.T) {
	cases := []struct {
		reason, detail, want string
	}{
		{PauseReasonPreAir, "电视剧 示例剧 (2026) S1，开播日期：2027-01-01，距今 10 天，暂未到订阅窗口", "示例剧 (2026) S1，开播日期：2027-01-01，已进入订阅窗口"},
		{PauseReasonPreAir, "开播日期：2027-01-01，距今 10 天，暂未到订阅窗口", "开播日期：2027-01-01，已进入订阅窗口"},
		{PauseReasonPreAir, "上映日期未知，暂停等待", "已进入订阅窗口"},
		{PauseReasonAiringGap, "下一集日期：2027-01-05，距今 7 天", "下一集日期：2027-01-05，已进入播出窗口"},
		{PauseReasonAiringGap, "无日期说明", "已进入播出窗口"},
		{PauseReasonAutoUser, "用户 admin 命中规则", "用户规则暂停已解除"},
		{PauseReasonNoDownload, "长期无下载", "暂停条件已解除"},
		{PauseReasonExternal, "", "暂停条件已解除"},
	}
	for _, c := range cases {
		if got := formatPauseResumeDetail(c.reason, c.detail); got != c.want {
			t.Fatalf("reason=%s detail=%q: got %q want %q", c.reason, c.detail, got, c.want)
		}
	}
}

// ==================== 4. 前端字段与一次性动作对齐 ====================

func TestUIFieldsAndOneTimeActionMutex(t *testing.T) {
	data, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("read ui/index.html: %v", err)
	}
	html := string(data)
	for _, needle := range []string{
		"k:'airing_pause_delay_days'",
		"k:'onlyonce'",
		"k:'reset_task'",
		"data-cfg",
		"otherCb.checked = false",
		"opts:optList('off','关闭','audit','审计','loose','宽松','balanced','平衡','strict','严格')",
		"opts:optList('off','关闭','all','全部','strict','严格','balanced_strict','平衡和严格')",
		"opts:optList('24','24','48','48','72','72','96','96','120','120','144','144')",
	} {
		if !strings.Contains(html, needle) {
			t.Fatalf("ui/index.html missing expected frontend parity snippet: %s", needle)
		}
	}
}
