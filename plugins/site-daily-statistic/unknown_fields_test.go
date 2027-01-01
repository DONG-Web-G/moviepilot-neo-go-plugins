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
