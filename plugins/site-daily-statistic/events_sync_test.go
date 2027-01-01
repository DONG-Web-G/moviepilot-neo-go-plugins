package main

import (
	"context"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestSiteUserDataRefreshedEventSilentSync(t *testing.T) {
	now := time.Date(2027, 1, 1, 3, 20, 0, 0, time.Local)
	cfg := testConfig()
	cfg.Notify = true
	cfg.SItemMsg = true
	p, host := newFixture(t, cfg, now)
	defer p.Stop(context.Background())
	p.evDebounce = 25 * time.Millisecond

	host.sites = []pluginsdk.SiteSummary{
		{ID: 1, Name: "馒头", Domain: "m-team.cc", Enabled: true},
		{ID: 3, Name: "PTzone", Domain: "ptzone.xyz", Enabled: true},
	}
	host.setUserData(
		pluginsdk.SiteUserDataItem{SiteID: 1, Domain: "m-team.cc", Upload: 100, Download: 10, Ratio: 2.0, UpdatedDay: "2027-01-01"},
		pluginsdk.SiteUserDataItem{SiteID: 3, Domain: "ptzone.xyz", Upload: 200, Download: 20, Ratio: 3.0, UpdatedDay: "2027-01-01"},
	)
	// 先写入旧当日快照（值为 50/60，updated_at 昨日）
	seedSiteData(t, p, "2027-01-01", map[string]SiteData{
		"馒头":     {Upload: 50, UpdatedAt: "2026-12-31"},
		"PTzone": {Upload: 60, UpdatedAt: "2026-12-31"},
	})

	start := time.Now()
	for i := 0; i < 3; i++ {
		if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{Type: pluginsdk.EventSiteUserDataRefreshed, Payload: map[string]any{"scope": "all"}}); err != nil {
			t.Fatalf("OnEvent: %v", err)
		}
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatalf("OnEvent must return immediately (2s host limit), took %v", time.Since(start))
	}

	waitFor(t, 2*time.Second, func() bool {
		m := map[string]SiteData{}
		if ok := host.getKV("daily_2027-01-01", &m); !ok {
			return false
		}
		return m["馒头"].Upload == 100 && m["PTzone"].Upload == 200
	})
	// 事件同步为静默模式：即使 notify/sitemsg=true 也不刷汇总通知
	if msgs := host.messagesSnapshot(); len(msgs) != 0 {
		t.Fatalf("event sync should be silent, got %d messages: %+v", len(msgs), msgs)
	}
	day, found, err := p.loadDay(context.Background(), "2027-01-01")
	if err != nil || !found || day["馒头"].UpdatedAt != "2027-01-01" {
		t.Fatalf("expected updated_at today, got %+v found=%v err=%v", day, found, err)
	}
}

func TestSiteUserDataRefreshedDisabledIgnored(t *testing.T) {
	now := time.Date(2027, 1, 1, 3, 20, 0, 0, time.Local)
	cfg := testConfig()
	cfg.Enabled = false
	p, host := newFixture(t, cfg, now)
	defer p.Stop(context.Background())
	p.evDebounce = 10 * time.Millisecond
	host.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "馒头", Domain: "m-team.cc", Enabled: true}}
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Upload: 100, UpdatedDay: "2027-01-01"})
	if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{Type: pluginsdk.EventSiteUserDataRefreshed, Payload: map[string]any{"scope": "all"}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)
	var m map[string]SiteData
	if host.getKV("daily_2027-01-01", &m) {
		t.Fatal("disabled plugin must not sync on refresh event")
	}
}
