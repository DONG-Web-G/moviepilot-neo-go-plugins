package main

import (
	"context"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func boolPtrSite(b bool) *bool { return &b }

func TestUnknownSeedingSizeNotWrittenAsZero(t *testing.T) {
	now := time.Date(2027, 1, 1, 14, 30, 0, 0, time.Local)
	cfg := testConfig()
	cfg.Notify = false
	p, host := newFixture(t, cfg, now)
	defer p.Stop(context.Background())

	host.sites = []pluginsdk.SiteSummary{
		{ID: 6, Name: "观众", Domain: "audiences.me", Enabled: true},
		{ID: 1, Name: "馒头", Domain: "m-t.example", Enabled: true},
	}
	host.setUserData(
		pluginsdk.SiteUserDataItem{
			SiteID: 6, Domain: "audiences.me", Username: "1421378230", Bonus: 91814.7,
			Seeding: 201, SeedingSize: 0, SeedingSizeKnown: boolPtrSite(false), UpdatedDay: "2027-01-01",
		},
		pluginsdk.SiteUserDataItem{
			SiteID: 1, Domain: "m-t.example", Username: "alice", Bonus: 100,
			Seeding: 0, SeedingSize: 0, SeedingSizeKnown: boolPtrSite(true), UpdatedDay: "2027-01-01",
		},
	)
	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	day, found, err := p.loadDay(context.Background(), "2027-01-01")
	if err != nil || !found {
		t.Fatalf("loadDay failed: %v", err)
	}
	if !day["观众"].SeedingSizeUnknown || day["观众"].SeedingSize != 0 {
		t.Fatalf("观众做种体积未知标记错误: %+v", day["观众"])
	}
	if day["馒头"].SeedingSizeUnknown {
		t.Fatalf("明确 0 做种体积不应标为未知: %+v", day["馒头"])
	}
	rows := buildSiteRows(map[string]SiteData{"观众": day["观众"], "馒头": day["馒头"]})
	byName := map[string]SiteRow{}
	for _, r := range rows {
		byName[r.Name] = r
	}
	if byName["观众"].SeedingSizeText != "未知" {
		t.Fatalf("观众体积展示应为未知, got %q", byName["观众"].SeedingSizeText)
	}
	if byName["馒头"].SeedingSizeText == "未知" {
		t.Fatalf("馒头明确 0 不应显示未知: %q", byName["馒头"].SeedingSizeText)
	}
	tot := buildTotals(map[string]SiteData{"观众": day["观众"], "馒头": day["馒头"]})
	if tot.SeedingSize != 0 || tot.SeedingSizeText == "" {
		t.Fatalf("unexpected totals: %+v", tot)
	}
}

func TestEmptyUsernamePreservedFromPrev(t *testing.T) {
	now := time.Date(2027, 1, 1, 14, 30, 0, 0, time.Local)
	cfg := testConfig()
	cfg.Notify = false
	p, host := newFixture(t, cfg, now)
	defer p.Stop(context.Background())

	host.sites = []pluginsdk.SiteSummary{{ID: 8, Name: "UBits", Domain: "ubits.club", Enabled: true}}
	host.setUserData(pluginsdk.SiteUserDataItem{
		SiteID: 8, Domain: "ubits.club", Username: "", Bonus: 4, Seeding: 121, SeedingSize: 3270000000000,
		UpdatedDay: "2027-01-01",
	})
	// 预置今天已有非空用户名的旧值
	seedSiteData(t, p, "2027-01-01", map[string]SiteData{
		"UBits": {Username: "1421378230", Bonus: 50754.9, Upload: 1020000000000},
	})
	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	day, found, err := p.loadDay(context.Background(), "2027-01-01")
	if err != nil || !found {
		t.Fatalf("loadDay: %v", err)
	}
	if day["UBits"].Username != "1421378230" {
		t.Fatalf("empty snapshot username should preserve previous non-empty username, got %q", day["UBits"].Username)
	}
}

func TestMissingSnapshotFieldsPreservedAndBonusMarkedUnknown(t *testing.T) {
	now := time.Date(2027, 1, 2, 14, 30, 0, 0, time.Local)
	cfg := testConfig()
	cfg.Notify = false
	p, host := newFixture(t, cfg, now)
	defer p.Stop(context.Background())

	host.sites = []pluginsdk.SiteSummary{{ID: 4, Name: "星陨阁", Domain: "xingyungept.org", Enabled: true}}
	seedSiteData(t, p, "2027-01-02", map[string]SiteData{
		"星陨阁": {
			Username: "星焱", UserLevel: "Elite", JoinAt: "2023-05-01",
			Upload: 1500000000000, Download: 200000000000, Bonus: 77955.8,
			Seeding: 90, SeedingSize: 2495891395051,
		},
	})
	// 模拟站点改版后的残缺快照：等级/注册时间解析为空、上传/下载/魔力值归零。
	host.setUserData(pluginsdk.SiteUserDataItem{
		SiteID: 4, Domain: "xingyungept.org", Username: "星焱",
		Upload: 0, Download: 0, Bonus: 0, Seeding: 90, SeedingSize: 2495891395051,
		UpdatedDay: "2027-01-02",
	})
	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	day, found, err := p.loadDay(context.Background(), "2027-01-02")
	if err != nil || !found {
		t.Fatalf("loadDay: %v found=%v", err, found)
	}
	d := day["星陨阁"]
	if d.Upload != 1500000000000 || d.Download != 200000000000 {
		t.Fatalf("单调累计字段不应被 0 覆盖: %+v", d)
	}
	if d.Bonus != 77955.8 || !d.BonusUnknown {
		t.Fatalf("魔力值归零应沿用上次值并标记未知: %+v", d)
	}
	if d.UserLevel != "Elite" || d.JoinAt != "2023-05-01" {
		t.Fatalf("空文本字段应沿用上次值: %+v", d)
	}
	rows := buildSiteRows(map[string]SiteData{"星陨阁": d})
	if len(rows) != 1 || rows[0].BonusText != "未知" || !rows[0].BonusUnknown {
		t.Fatalf("残缺魔力值展示应为未知: %+v", rows)
	}

	// 后续拿到有效快照后应恢复正常值并清除未知标记。
	host.setUserData(pluginsdk.SiteUserDataItem{
		SiteID: 4, Domain: "xingyungept.org", Username: "星焱", UserLevel: "Elite", JoinAt: "2023-05-01",
		Upload: 1600000000000, Download: 210000000000, Bonus: 80000, Seeding: 90, SeedingSize: 2495891395051,
		UpdatedDay: "2027-01-02",
	})
	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refresh2: %v", err)
	}
	day2, _, _ := p.loadDay(context.Background(), "2027-01-02")
	d2 := day2["星陨阁"]
	if d2.Bonus != 80000 || d2.BonusUnknown {
		t.Fatalf("有效快照应恢复真实魔力值并清除未知标记: %+v", d2)
	}
}
