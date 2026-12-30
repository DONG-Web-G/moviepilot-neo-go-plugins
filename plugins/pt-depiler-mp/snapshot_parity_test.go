package main

import (
	"context"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestSnapshotKnownFlagsRefreshFailureAndURL(t *testing.T) {
	knownFalse, knownTrue := false, true
	refreshFail := false
	now := fixedNow()

	item := userItem(1, "SiteA", "Power User", "2025-01-01T00:00:00Z", 100, 50, 2, 10, 1, 0, 0, "2026-12-30", "10:00:00")
	item.SeedingSize = 0
	item.SeedingSizeKnown = &knownTrue
	u := buildUser(&item)
	if v, ok := u.Fields["seeding_size"]; !ok || v.(float64) != 0 {
		t.Fatalf("SeedingSizeKnown=true 时 0 应作为已知做种量，got=%#v", u.Fields["seeding_size"])
	}
	if got := evaluateRequirement(u, RuleLevel{"seedingSize": 0}, now); got.Status != "met" {
		t.Fatalf("已知 0 做种量满足 0 门槛应 met，got=%+v", got)
	}

	item.SeedingSize = 999
	item.SeedingSizeKnown = &knownFalse
	u = buildUser(&item)
	if _, ok := u.Fields["seeding_size"]; ok {
		t.Fatal("SeedingSizeKnown=false 时不应把 seeding_size 伪造为已知值")
	}

	item.SeedingSizeKnown = nil
	item.LastRefreshOK = &refreshFail
	item.UpdatedDay, item.UpdatedTime = "2026-12-30", "11:00:00"
	u = buildUser(&item)
	if u.ErrMsg == "" || !snapshotStale(u, now) {
		t.Fatalf("LastRefreshOK=false 应写入失败标记并判陈旧，err=%q stale=%v", u.ErrMsg, snapshotStale(u, now))
	}

	item.LastRefreshOK = nil
	item.LastErrorCode = "rate_limited"
	u = buildUser(&item)
	if u.ErrMsg != "rate_limited" || !snapshotStale(u, now) {
		t.Fatalf("老协议带 LastErrorCode 应视为刷新失败陈旧，got=%q stale=%v", u.ErrMsg, snapshotStale(u, now))
	}

	item.LastRefreshOK = nil
	item.LastErrorCode = ""
	item.UpdatedDay, item.UpdatedTime = "", ""
	item.UpdatedAt = "2026-12-30T08:09:10+08:00"
	u = buildUser(&item)
	if u.UpdatedDay != "2026-12-30" || u.UpdatedTime != "08:09:10" || snapshotStale(u, now) {
		t.Fatalf("UpdatedAt 回退提取日期时间失败: day=%q time=%q stale=%v", u.UpdatedDay, u.UpdatedTime, snapshotStale(u, now))
	}

	// 从未成功仅失败的最小投影：上传/下载/魔力保持未知而非 0。
	minimal := pluginsdk.SiteUserDataItem{
		SiteID: 2, Name: "FailOnly", LastRefreshOK: &refreshFail, LastErrorCode: "auth_failed",
		LastRefreshAt: "2026-12-30T09:00:00Z", SeedingSizeKnown: &knownFalse,
	}
	mu := buildUser(&minimal)
	if _, ok := mu.Fields["upload"]; ok || mu.ErrMsg == "" || !snapshotStale(mu, now) {
		t.Fatalf("最小失败投影不应填充已知数值 0: fields=%v", mu.Fields)
	}

	site := pluginsdk.SiteSummary{Name: "SiteA", Domain: "fallback.example", URL: "http://pt.example:8080/path", Enabled: true}
	if got := siteSummaryURL(site); got != "http://pt.example:8080/path" {
		t.Fatalf("优先使用脱敏 site.URL，got=%q", got)
	}
	site.URL = "https://user:pass@pt.example/"
	if got := siteSummaryURL(site); got != "https://fallback.example" {
		t.Fatalf("含凭据 site.URL 应拒绝并回退域名，got=%q", got)
	}
}

func TestSiteUserDataRefreshedEventRecalculatesOnAllScope(t *testing.T) {
	host := newFakeHost()
	host.sites = []pluginsdk.SiteSummary{siteSummary(1, "HDD", "hdd.example", true)}
	host.userData = &pluginsdk.SiteUserDataResponse{Ready: true, Items: []pluginsdk.SiteUserDataItem{
		userItem(1, "HDD", "User", "2024-01-01", 10, 10, 1, 10, 1, 0, 0, "2026-12-30", "08:00:00"),
	}}
	p := newTestPlugin(host)
	if _, err := p.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	// 单站 scope 不触发上游的全站刷新语义；全站 scope=all 触发重算。
	host.userData.Items[0].UserLevel = "Power User"
	p.rows[0].User.UserLevel = "SentinelBeforeEvent"
	if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{Type: pluginsdk.EventSiteUserDataRefreshed, Payload: map[string]any{"scope": "site"}}); err != nil {
		t.Fatal(err)
	}
	if p.rows[0].User.UserLevel != "SentinelBeforeEvent" {
		t.Fatal("scope=site 不应触发全站缓存重算")
	}
	if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{Type: pluginsdk.EventSiteUserDataRefreshed, Payload: map[string]any{"scope": "all"}}); err != nil {
		t.Fatal(err)
	}
	if p.rows[0].User.UserLevel != "Power User" {
		t.Fatalf("scope=all 应触发全站快照重算: %+v", p.rows[0].User)
	}
}

func TestUpstreamHelperEdgeParity(t *testing.T) {
	if !truthyAny("  ") || cleanLevelName(false) != "" || cleanLevelName(0) != "" {
		t.Fatal("Python truthiness / str(value or '') 语义不一致")
	}
	if got := formatDurationRequirement(0); got != "无" {
		t.Fatalf("duration_fmt(0)=%q want 无", got)
	}
	if got := formatDurationRequirement(" P1Y "); got != " P1年 " {
		t.Fatalf("duration_fmt 保留空白语义不一致: %q", got)
	}
	if got := formatDurationRequirement(" "); got != " " {
		t.Fatalf("duration_fmt(' ')=%q want ' '", got)
	}
	now := fixedNow()
	if got := membershipWeeks("2026/12/01 00:00:00", now); got != "数据不足" {
		t.Fatalf("fromisoformat 不应接受斜杠日期: %q", got)
	}
	uSlash := &User{UpdatedDay: "2026/12/29"}
	if !snapshotStale(uSlash, now) {
		t.Fatal("updated_day 斜杠日期应判陈旧")
	}
	targets, ok := ratioTargets([]any{"2", "10"})
	if !ok || len(targets) != 2 || targets[0] != 10 || targets[1] != 2 {
		t.Fatalf("字符串二元列表应先按字符串排序再 float: %v %v", targets, ok)
	}
	targets, ok = ratioTargets([]any{true, 2})
	if !ok || targets[0] != 1 || targets[1] != 2 {
		t.Fatalf("bool 目标值 float 转换失败: %v %v", targets, ok)
	}

	u := newUser()
	u.JoinAt = "2026-01-31T10:00:00.123456+00:00"
	nowUTC, err := time.Parse(time.RFC3339, "2026-12-30T12:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	iv := evaluateRequirement(u, RuleLevel{"interval": "P1Y"}, nowUTC)
	gap, ok := iv.Gaps["interval"].(map[string]any)
	if !ok || gap["target"] != "2027-01-31T10:00:00.123456+00:00" {
		t.Fatalf("interval target 应对齐 Python isoformat: %#v", iv.Gaps["interval"])
	}
}
