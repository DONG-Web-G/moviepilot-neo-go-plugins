package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestBuildHostSiteRateRules(t *testing.T) {
	sites := []pluginsdk.SiteSummary{
		{ID: 1, Enabled: true, LimitInterval: 3600, LimitCount: 2, LimitSeconds: 20},
		{ID: 2, Enabled: true, LimitSeconds: 5},
		{ID: 3, Enabled: false, LimitInterval: 60, LimitCount: 5, LimitSeconds: 3},
		{ID: 4, Enabled: true},
		{ID: 5, Enabled: true, LimitInterval: 60}, // 窗口缺少次数，且无最小间隔，不能构成有效规则
		{ID: 0, Enabled: true, LimitSeconds: 10},
		{ID: 6, Enabled: true, LimitInterval: -5, LimitCount: -1, LimitSeconds: 12},
	}
	rules := buildHostSiteRateRules(sites)
	want := map[int64]siteHostRateRule{
		1: {Interval: 3600, Count: 2, Seconds: 20},
		2: {Interval: 0, Count: 0, Seconds: 5},
		6: {Interval: 0, Count: 0, Seconds: 12},
	}
	if len(rules) != len(want) {
		t.Fatalf("rules = %+v, want %+v", rules, want)
	}
	for id, w := range want {
		if got, ok := rules[id]; !ok || got != w {
			t.Fatalf("rule[%d] = %+v (ok=%v), want %+v", id, got, ok, w)
		}
	}
	for _, id := range []int64{0, 3, 4, 5} {
		if _, ok := rules[id]; ok {
			t.Fatalf("site %d must not produce a rate rule", id)
		}
	}
}

func TestInitHostSiteRateLimiterFromSiteSummary(t *testing.T) {
	cli, mock := newMockHostClient(t)
	now := time.Now()
	pre := map[int64][]int64{7: {now.Unix()}}
	if err := cli.KVSet(context.Background(), kvHostRateKey, pre); err != nil {
		t.Fatalf("seed host rate state: %v", err)
	}

	p := NewPlugin()
	p.host = cli
	sites := []pluginsdk.SiteSummary{
		{ID: 7, Enabled: true, LimitInterval: 3600, LimitCount: 2, LimitSeconds: 0},
		{ID: 8, Enabled: true},
		{ID: 9, Enabled: true, LimitSeconds: 30},
	}
	l := p.initHostSiteRateLimiter(context.Background(), cli, sites)
	if l == nil {
		t.Fatal("SiteSummary limit fields must initialize the host site rate limiter")
	}
	p.mu.RLock()
	gotLimiter := p.hostRate
	p.mu.RUnlock()
	if gotLimiter != l {
		t.Fatal("initialized limiter must be published to p.hostRate")
	}
	if _, ok := l.rules[8]; ok {
		t.Fatal("site without limit fields must not have a rule")
	}
	if len(l.rules) != 2 {
		t.Fatalf("expected 2 rate rules, got %+v", l.rules)
	}
	l.nowFn = func() time.Time { return now }

	hs := &hostSiteInfo{ID: 7}
	// 已持久化 1 条记录，Count=2：第二次请求放行并记录。
	if err := p.waitHostSiteRate(context.Background(), hs); err != nil {
		t.Fatalf("second request in window should be allowed: %v", err)
	}
	if snap := l.snapshot(); len(snap[7]) != 2 {
		t.Fatalf("expected 2 persisted window entries, got %+v", snap)
	}
	// 达到窗口上限后再次请求必须等待，短超时上下文应返回错误而不是提前放行。
	waitCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := p.waitHostSiteRate(waitCtx, hs); err == nil {
		t.Fatal("third request in window must wait/cancel, not pass immediately")
	}
	if snap := l.snapshot(); len(snap[7]) != 2 {
		t.Fatalf("blocked request must not be recorded as sent, got %+v", snap)
	}

	// 窗口记录已写入 KV，供跨轮/重启继续生效。
	mock.mu.Lock()
	raw := append([]byte(nil), mock.kv[kvHostRateKey]...)
	mock.mu.Unlock()
	var saved map[string][]int64
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("saved host rate state is not valid JSON: %v (%s)", err, raw)
	}
	if len(saved["7"]) != 2 {
		t.Fatalf("host rate state not persisted, got %+v", saved)
	}

	// 换成本轮无任何限流规则时，旧的 p.hostRate 必须清空，不能沿用上一轮规则。
	l2 := p.initHostSiteRateLimiter(context.Background(), cli, []pluginsdk.SiteSummary{{ID: 8, Enabled: true}})
	if l2 != nil {
		t.Fatal("no-limit SiteSummary must not create a limiter")
	}
	p.mu.RLock()
	cleared := p.hostRate
	p.mu.RUnlock()
	if cleared != nil {
		t.Fatal("init must clear the previous limiter when current host has no rate rules")
	}
	if err := p.waitHostSiteRate(context.Background(), hs); err != nil {
		t.Fatalf("cleared limiter must be a no-op, got %v", err)
	}
	if l := p.initHostSiteRateLimiter(context.Background(), nil, sites); l != nil {
		t.Fatal("nil host must not create a limiter")
	}
}

func TestRunReseedInitializesHostSiteRateLimiter(t *testing.T) {
	sites := []pluginsdk.SiteSummary{
		{ID: 11, Name: "pt", Domain: "pt.example", Enabled: true, LimitInterval: 3600, LimitCount: 2, LimitSeconds: 20},
	}
	run := startIYUUReseedRun(t, iyuuTestHashes(iyuuTestBatchSize), map[int][]string{1: {"ok"}}, "", sites...)
	if run.err != nil {
		t.Fatalf("runReseed failed: %v", run.err)
	}
	run.plugin.mu.RLock()
	l := run.plugin.hostRate
	run.plugin.mu.RUnlock()
	if l == nil {
		t.Fatal("runReseed must initialize host site rate limiter from SiteSummary")
	}
	l.mu.Lock()
	rule, ok := l.rules[11]
	l.mu.Unlock()
	if !ok || rule != (siteHostRateRule{Interval: 3600, Count: 2, Seconds: 20}) {
		t.Fatalf("unexpected rule for site 11: %+v (ok=%v)", rule, ok)
	}
	if snap := l.snapshot(); len(snap) != 0 {
		t.Fatalf("no candidate should not consume site rate budget, got %+v", snap)
	}

	// 宿主未配置任何限流字段（或旧宿主返回全 0）时不应启用前置限流。
	run2 := startIYUUReseedRun(t, iyuuTestHashes(iyuuTestBatchSize), map[int][]string{1: {"ok"}}, "",
		pluginsdk.SiteSummary{ID: 11, Name: "pt", Domain: "pt.example", Enabled: true})
	run2.plugin.mu.RLock()
	noLimiter := run2.plugin.hostRate
	run2.plugin.mu.RUnlock()
	if noLimiter != nil {
		t.Fatalf("host without rate limit fields must not create a limiter, got %+v", noLimiter)
	}
}

func TestCollectDiagReportsHostRateLimit(t *testing.T) {
	cli, mock := newMockHostClient(t)
	mock.mu.Lock()
	mock.snaps = []pluginsdk.DownloaderSnapshot{{Name: "qb", Type: "qbittorrent"}}
	mock.sites = []pluginsdk.SiteSummary{
		{ID: 11, Name: "pt", Domain: "pt.example", Enabled: true, LimitInterval: 3600, LimitCount: 2},
		{ID: 12, Name: "plain", Domain: "plain.example", Enabled: true},
	}
	mock.mu.Unlock()
	p := NewPlugin()
	p.host = cli
	p.hostFeatures = map[string]bool{pluginsdk.HostFeatureSiteRateLimit: true}
	info, err := p.collectDiag(context.Background())
	if err != nil {
		t.Fatalf("collectDiag failed: %v", err)
	}
	siteInfo, ok := info["host_sites"].(map[string]any)
	if !ok {
		t.Fatalf("host_sites missing: %#v", info)
	}
	if got := siteInfo["with_rate_limit"]; got != 1 {
		t.Fatalf("with_rate_limit = %v, want 1", got)
	}
	features, ok := info["host_features"].(map[string]any)
	if !ok {
		t.Fatalf("host_features missing: %#v", info)
	}
	if got := features["site_rate_limit"]; got != true {
		t.Fatalf("host_features.site_rate_limit = %v, want true", got)
	}
}
