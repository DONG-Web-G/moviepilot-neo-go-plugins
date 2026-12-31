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

func TestAudit7HostRollbackNoFallbackWhenNotApplied(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	sub := &SubscribeRecord{
		ID: 903, Name: "未生效回退剧", Type: MediaTypeTV, TMDBID: 9030, Season: intPtr(1),
		State: "R", CompletedEpisodes: []int{1, 2}, BestVersion: true,
	}
	mock.subs[903] = sub
	// 原生 rollback-episodes 未生效或报错时直接返回 false，绝不回退裸写 completed_episodes 或二次洗版回滚。
	mock.hostRollbackOK = false
	mock.updateErr = errors.New("must not call UpdateSubscribe for completed_episodes")
	mock.hostMutateOK = true
	rolled := p.rollbackDeletedDownloadEpisodes(ctx, sub, []int{2})
	if rolled {
		t.Fatal("non-applied native rollback must report false, not fall back")
	}
	if len(mock.hostRollbackCalls) != 1 {
		t.Fatalf("should attempt native host rollback once, got %v", mock.hostRollbackCalls)
	}
	if len(mock.hostMutateCalls) != 0 {
		t.Fatalf("must not fall back to HostMutateBestVersion rollback, got %v", mock.hostMutateCalls)
	}
}

func TestAudit7MPClientRollbackDirectNativeEndpoint(t *testing.T) {
	hc, mock := newSAEHostClient(t)
	mp := NewMPClient(hc, func() Config { return DefaultConfig() })
	res, err := mp.HostRollbackSubscribeEpisodes(context.Background(), 11, []int{2}, "v1")
	if err != nil || !res.Applied {
		t.Fatalf("native rollback-episodes must be called directly without feature gate: res=%+v err=%v", res, err)
	}
	found := false
	for _, line := range mock.requestLog() {
		if strings.HasPrefix(line, "POST /host/v1/subscribes/rollback-episodes") {
			found = true
		}
		if strings.Contains(line, "/host/v1/capabilities") {
			t.Fatalf("must not probe capabilities for native rollback: %v", mock.requestLog())
		}
	}
	if !found {
		t.Fatalf("expected POST /host/v1/subscribes/rollback-episodes, got %v", mock.requestLog())
	}
}

// ---------------- 最新宿主 include_inactive=true 原生返回 S/P 订阅 ----------------

func TestAudit7ListAllSubscribesIncludesPausedNatively(t *testing.T) {
	hc, mock := newSAEHostClient(t)
	season := 1
	active := pluginsdk.SubscribeItem{ID: 21, Name: "活跃剧", Type: MediaTypeTV, State: "R", Season: &season}
	paused := pluginsdk.SubscribeItem{ID: 22, Name: "暂停剧", Type: MediaTypeTV, State: "S", Season: &season}
	mock.mu.Lock()
	mock.items = []pluginsdk.SubscribeItem{active, paused}
	mock.mu.Unlock()

	mp := NewMPClient(hc, func() Config { return DefaultConfig() })
	subs, err := mp.ListAllSubscribes(context.Background())
	if err != nil || len(subs) != 2 {
		t.Fatalf("expected native list including paused subscriptions, got len=%d err=%v subs=%#v", len(subs), err, subs)
	}
	byID := map[int64]*SubscribeRecord{}
	for _, s := range subs {
		byID[s.ID] = s
	}
	if byID[22] == nil || byID[22].State != "S" || byID[22].Name != "暂停剧" {
		t.Fatalf("paused subscription must come from native include_inactive list, got %#v", byID[22])
	}
	if len(mock.requestLog()) != 1 {
		t.Fatalf("must issue a single native list request without per-id backfill, got %v", mock.requestLog())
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

// 最新宿主 SubscribeItem.Season 由 EffectiveSubscribeSeasonPtr 输出有效季号：
// 显式 S00/特别篇为 &0（非显式默认季已由宿主归一为 &1），插件必须原样保留 &0，
// 否则 S00 订阅会被误当 S1 订阅（错误读取 S01 集数、错误归档季号）。
func TestAudit7HostItemExplicitSpecialSeasonZeroPreserved(t *testing.T) {
	zero := 0
	item := pluginsdk.SubscribeItem{ID: 41, Name: "特别篇剧", Type: MediaTypeTV, State: "R", TMDBID: 410, Season: &zero}
	rec := subscribeRecordFromHostItem(item)
	if rec == nil || rec.Season == nil || *rec.Season != 0 {
		t.Fatalf("host TV explicit S00 season must stay 0, got %#v", rec)
	}
	// 宿主已把非显式默认季归一为 &1：插件直接保留，常规剧集仍是 S1。
	one := 1
	itemRegular := pluginsdk.SubscribeItem{ID: 42, Name: "常规季剧", Type: MediaTypeTV, State: "R", TMDBID: 420, Season: &one}
	recRegular := subscribeRecordFromHostItem(itemRegular)
	if recRegular == nil || recRegular.Season == nil || *recRegular.Season != 1 {
		t.Fatalf("host TV default season must stay S1, got %#v", recRegular)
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
