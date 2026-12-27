package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// ---------------- Neo main (PR #438) 受控 rollback-episodes 接入 ----------------

func TestAudit7HostRollbackPreferredInDeletedCleanup(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()

	tv := &SubscribeRecord{
		ID: 901, Name: "宿主回退剧", Type: MediaTypeTV, TMDBID: 9010, Season: intPtr(1),
		State: "R", CompletedEpisodes: []int{1, 2, 3}, BestVersion: true,
	}
	mock.subs[901] = tv
	mock.hostRollbackOK = true
	rolled := p.rollbackDeletedDownloadEpisodes(ctx, tv, []int{2, 3})
	if !rolled {
		t.Fatal("host rollback-episodes success must mark rolledBack=true to skip duplicate best-version rollback")
	}
	if len(mock.hostRollbackCalls) != 1 || mock.hostRollbackCalls[0] != "901:[2 3]" {
		t.Fatalf("expected host rollback call with tv episodes, got %v", mock.hostRollbackCalls)
	}
	if len(mock.hostMutateCalls) != 0 {
		t.Fatalf("legacy host mutation must not be called when controlled rollback succeeded: %v", mock.hostMutateCalls)
	}
	found := false
	for _, it := range p.store.ReadAuditHistory(ctx) {
		if it.Action == "回退已完成集数(宿主受控回退)" && strings.Contains(it.Reason, "rollback-episodes") {
			found = true
		}
	}
	if !found {
		t.Fatalf("controlled rollback should record audit, got %#v", p.store.ReadAuditHistory(ctx))
	}

	// 电影：episodes 传 nil（宿主按电影语义回退 0/[0]）。
	movie := &SubscribeRecord{ID: 902, Name: "宿主回退电影", Type: MediaTypeMovie, TMDBID: 9020, State: "R"}
	mock.subs[902] = movie
	rolled = p.rollbackDeletedDownloadEpisodes(ctx, movie, nil)
	if !rolled || len(mock.hostRollbackCalls) != 2 {
		t.Fatalf("movie rollback should use host rollback, calls=%v rolled=%v", mock.hostRollbackCalls, rolled)
	}
	if mock.hostRollbackCalls[1] != "902:[]" {
		t.Fatalf("movie rollback should pass empty episodes, got %q", mock.hostRollbackCalls[1])
	}
}

func TestAudit7HostRollbackFallsBackWhenUnsupported(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	sub := &SubscribeRecord{
		ID: 903, Name: "旧宿主回退剧", Type: MediaTypeTV, TMDBID: 9030, Season: intPtr(1),
		State: "R", CompletedEpisodes: []int{1, 2}, BestVersion: true,
	}
	mock.subs[903] = sub
	// hostRollbackOK=false 表示旧宿主没有该能力：继续走既有 UpdateSubscribe→受控 rollback 兜底。
	mock.hostRollbackOK = false
	mock.updateErr = errors.New("HTTP 422 rejected_fields=[completed_episodes]")
	mock.hostMutateOK = true
	rolled := p.rollbackDeletedDownloadEpisodes(ctx, sub, []int{2})
	if !rolled {
		t.Fatal("legacy best-version rollback fallback should still report handled")
	}
	if len(mock.hostRollbackCalls) != 1 {
		t.Fatalf("should attempt host rollback once before fallback, got %v", mock.hostRollbackCalls)
	}
	if len(mock.hostMutateCalls) != 1 || mock.hostMutateCalls[0] != "903:rollback" {
		t.Fatalf("legacy fallback must call HostMutateBestVersion rollback, got %v", mock.hostMutateCalls)
	}
}

func TestAudit7MPClientRollbackFeatureGate(t *testing.T) {
	hc, mock := newSAEHostClient(t)
	cfg := DefaultConfig()
	mp := NewMPClient(hc, func() Config { return cfg })
	ctx := context.Background()

	// 1) v1.0.15 宿主能力清单无 subscribe.rollback_episodes.v1：不得发 rollback 请求，返回未应用供回退。
	res, err := mp.HostRollbackSubscribeEpisodes(ctx, 11, []int{2}, "")
	if err != nil || res.Applied {
		t.Fatalf("host without rollback feature must return Applied=false,nil, got res=%+v err=%v", res, err)
	}
	mock.mu.Lock()
	before := len(mock.rollbackReqs)
	mock.mu.Unlock()
	if before != 0 {
		t.Fatalf("feature-gated call must not POST rollback-episodes on v1.0.15, got %d requests", before)
	}

	// 2) 具备能力的新宿主：调用 POST rollback-episodes 并解析成功响应。
	mock.mu.Lock()
	mock.features = []string{pluginsdk.HostFeatureSubscribeRollbackEpisodes}
	mock.mu.Unlock()
	// 能力缓存按宿主实例生效：模拟宿主升级/重连后重置宿主连接，重新探测能力。
	mp.SetHost(hc)
	res, err = mp.HostRollbackSubscribeEpisodes(ctx, 11, []int{2, 3}, "")
	if err != nil || !res.Applied {
		t.Fatalf("host with rollback feature should apply: res=%+v err=%v", res, err)
	}
	mock.mu.Lock()
	reqs := append([]pluginsdk.RollbackSubscribeEpisodesRequest(nil), mock.rollbackReqs...)
	mock.mu.Unlock()
	if len(reqs) != 1 || reqs[0].SubscribeID != 11 || len(reqs[0].Episodes) != 2 || reqs[0].Episodes[0] != 2 || reqs[0].Episodes[1] != 3 {
		t.Fatalf("unexpected rollback request: %#v", reqs)
	}
}

// ---------------- 宿主 ListSubscribes 不含 S/P 的适配 ----------------

func TestAudit7ListAllSubscribesIncludesTrackedPaused(t *testing.T) {
	hc, mock := newSAEHostClient(t)
	season := 1
	active := pluginsdk.SubscribeItem{ID: 21, Name: "活跃剧", Type: MediaTypeTV, State: "R", Season: &season}
	paused := pluginsdk.SubscribeItem{ID: 22, Name: "暂停剧", Type: MediaTypeTV, State: "S", Season: &season}
	mock.mu.Lock()
	mock.items = []pluginsdk.SubscribeItem{active, paused}
	mock.activeItems = []pluginsdk.SubscribeItem{active}
	mock.useActiveItems = true
	mock.mu.Unlock()

	mp := NewMPClient(hc, func() Config { return DefaultConfig() })
	mp.SetTaskIDsProvider(func(context.Context) []int64 { return []int64{22, 999} })
	subs, err := mp.ListAllSubscribes(context.Background())
	if err != nil || len(subs) != 2 {
		t.Fatalf("expected active + tracked paused subscriptions, got len=%d err=%v subs=%#v", len(subs), err, subs)
	}
	byID := map[int64]*SubscribeRecord{}
	for _, s := range subs {
		byID[s.ID] = s
	}
	if byID[22] == nil || byID[22].State != "S" || byID[22].Name != "暂停剧" {
		t.Fatalf("tracked paused subscription must be backfilled via GetSubscribe, got %#v", byID[22])
	}
}

func TestAudit7WatchTickKeepsExternallyPausedSubscription(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	p.cfg.Enabled = true
	p.cfg.NewSubWatchInterval = 10
	p.cfg.PendingEnhancedEnabled = false
	p.cfg.PauseEnhancedEnabled = false

	active := &SubscribeRecord{ID: 31, Name: "活跃剧", Type: MediaTypeTV, TMDBID: 310, Season: intPtr(1), State: "R"}
	paused := &SubscribeRecord{ID: 32, Name: "暂停剧", Type: MediaTypeTV, TMDBID: 320, Season: intPtr(1), State: "S"}
	mock.subs[31] = active
	mock.subs[32] = paused
	mock.listOverride = []*SubscribeRecord{active} // 模拟宿主 /host/v1/subscribes 排除 S

	p.mu.Lock()
	p.subsSeeded = true
	p.knownSubs = map[int64]subWatchSnapshot{
		31: {ID: 31, State: "R", Sub: active},
		32: {ID: 32, State: "R", Sub: paused},
	}
	p.mu.Unlock()
	// 插件本地持有暂停订阅的暂停记录任务；列表缺失时回查必须保留该任务而不是当订阅消失清空。
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		m["32"] = SubscribeTask{PauseReason: PauseReasonPreAir, PauseSince: float64(now.Unix()) - 60, State: "S"}
		return true
	})

	p.runWatchTick(ctx, p.cfg)

	p.mu.RLock()
	snap, exists := p.knownSubs[32]
	p.mu.RUnlock()
	if !exists || snap.State != "S" {
		t.Fatalf("paused subscription must stay in knownSubs after watch tick, got exists=%v snap=%#v", exists, snap)
	}
	if task, ok := p.store.GetSubscribeTask(ctx, 32); !ok || task.PauseReason != PauseReasonPreAir {
		t.Fatalf("paused task must not be cleared as disappeared, got ok=%v task=%#v", ok, task)
	}
}

func TestAudit7HostItemSeasonZeroNormalizedToS1(t *testing.T) {
	zero := 0
	item := pluginsdk.SubscribeItem{ID: 41, Name: "默认季剧", Type: MediaTypeTV, State: "R", TMDBID: 410, Season: &zero}
	rec := subscribeRecordFromHostItem(item)
	if rec == nil || rec.Season == nil || *rec.Season != 1 {
		t.Fatalf("host TV season 0 must normalize to S1, got %#v", rec)
	}
}

func TestAudit7PanelStateExposesPausedProbeAndGuard(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.Local)
	p, _ := newTestPlugin(now)
	ctx := context.Background()
	_ = p.store.UpdateSubscribes(ctx, func(m map[string]SubscribeTask) bool {
		m["51"] = SubscribeTask{
			PauseReason:                  PauseReasonPreAir,
			PauseSince:                   float64(now.Unix()) - 3600,
			PauseDetail:                  "未开播",
			PausedProbeScheduledRunAt:    float64(now.Unix()) + 7200,
			PausedProbeResumeGuardReason: PauseReasonPreAir,
			PausedProbeResumeGuardUntil:  float64(now.Unix()) + 86400,
			State:                        "S",
		}
		return true
	})
	st := p.panelStateJSON(ctx)
	rows, _ := st["paused_subscriptions"].([]map[string]any)
	if len(rows) != 1 {
		t.Fatalf("expected 1 paused row, got %#v", st["paused_subscriptions"])
	}
	probe, _ := rows[0]["probe"].(string)
	guard, _ := rows[0]["guard"].(string)
	if probe == "-" || !strings.Contains(probe, "计划") {
		t.Fatalf("paused row must expose scheduled probe time, got %q", probe)
	}
	if guard == "-" || !strings.Contains(guard, "至") {
		t.Fatalf("paused row must expose resume guard window, got %q", guard)
	}
	raw, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("read ui/index.html failed: %v", err)
	}
	html := string(raw)
	for _, want := range []string{"低频补搜：", "恢复保护：", "var themeApplied = false;", "if (!themeApplied && n < 6)"} {
		if !strings.Contains(html, want) {
			t.Fatalf("SAE ui missing %q", want)
		}
	}
}
