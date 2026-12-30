package main

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestConfigDefaultsMatchUpstream(t *testing.T) {
	cfg, warnings := parseConfigMap(nil)
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	want := Config{
		Enabled: false, OnlyOnce: false, Notify: true, SItemMsg: true,
		Cron: "5 1 * * *", QueueCnt: 5, RemoveFailed: false,
		StatisticType: "all", StatisticSites: []int64{}, DashboardType: "today",
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("defaults mismatch\n got=%+v\nwant=%+v", cfg, want)
	}
	if got := cfg.ToMap(); len(got) != 10 {
		t.Fatalf("ToMap keys=%d, want 10", len(got))
	}
}

func TestParseConfigValuesAndWarnings(t *testing.T) {
	cfg, warnings := parseConfigMap(map[string]any{
		"enabled": true, "notify": false, "onlyonce": true, "sitemsg": false,
		"cron": "0 3 * * *", "queue_cnt": "7", "remove_failed": true,
		"statistic_type": "ADD", "dashboard_type": "ALL",
		"statistic_sites": []any{float64(2), "1", float64(2)},
	})
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if !cfg.Enabled || cfg.Notify || !cfg.OnlyOnce || cfg.SItemMsg || !cfg.RemoveFailed {
		t.Fatalf("bool fields mismatch: %+v", cfg)
	}
	if cfg.Cron != "0 3 * * *" || cfg.QueueCnt != 7 || cfg.StatisticType != "add" || cfg.DashboardType != "all" {
		t.Fatalf("scalar fields mismatch: %+v", cfg)
	}
	if !reflect.DeepEqual(cfg.StatisticSites, []int64{2, 1}) {
		t.Fatalf("statistic_sites=%v, want [2 1]", cfg.StatisticSites)
	}

	cfg, warnings = parseConfigMap(map[string]any{
		"cron": "bad cron", "queue_cnt": "-1", "statistic_type": "x",
		"dashboard_type": "y", "statistic_sites": []any{"abc"}, "enabled": "maybe",
	})
	if len(warnings) == 0 {
		t.Fatal("expected warnings for invalid values")
	}
	if cfg.Cron != defaultCron || cfg.QueueCnt != defaultQueueCnt || cfg.StatisticType != "all" || cfg.DashboardType != "today" || len(cfg.StatisticSites) != 0 {
		t.Fatalf("fallback config mismatch: %+v", cfg)
	}
}

func TestValidateConfig(t *testing.T) {
	cfg := defaultConfig()
	if err := validateConfig(cfg); err != nil {
		t.Fatalf("default config should validate: %v", err)
	}
	cfg.Cron = "75 25 * * *"
	if err := validateConfig(cfg); err == nil {
		t.Fatal("invalid cron must be rejected")
	}
	cfg = defaultConfig()
	cfg.StatisticType = "x"
	if err := validateConfig(cfg); err == nil {
		t.Fatal("invalid statistic_type must be rejected")
	}
	cfg = defaultConfig()
	cfg.StatisticSites = []int64{0}
	if err := validateConfig(cfg); err == nil {
		t.Fatal("non-positive site id must be rejected")
	}
	cfg = defaultConfig()
	cfg.QueueCnt = -1
	if err := validateConfig(cfg); err == nil {
		t.Fatal("negative queue_cnt must be rejected")
	}
}

func TestBuiltinManifestMatchesYAML(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil || m == nil {
		t.Fatalf("load manifest: %v", err)
	}
	b := builtinManifest()
	if err := b.Validate(); err != nil {
		t.Fatalf("builtin manifest invalid: %v", err)
	}
	if !reflect.DeepEqual(*m, b) {
		t.Fatalf("manifest.yaml 与 builtinManifest 不一致\nfile: %+v\nbuiltin: %+v", *m, b)
	}
	wantPerms := []string{
		"config:read", "config:write", "kv:read", "kv:write",
		"site:read", "site:userdata:read", "notify:send", "ui:esm",
	}
	if !reflect.DeepEqual(m.Permissions, wantPerms) {
		t.Fatalf("permissions=%v, want %v", m.Permissions, wantPerms)
	}
	if m.ID != "SiteDailyStatistic" || m.Name != "站点每日数据统计" || m.Version != "1.0.0" ||
		m.MinCoreVersion != "1.0.17" || m.Binary != "sitedailystatistic" ||
		m.Order != 58 || m.AuthLevel != 2 || m.StorageNamespace != "SiteDailyStatistic" {
		t.Fatalf("manifest basic fields mismatch: %+v", m)
	}
	if len(m.Events) != 0 {
		t.Fatalf("events must be empty, got %v", m.Events)
	}
	if len(m.CronJobs) != 2 || m.CronJobs[0].ID != jobRefreshID || m.CronJobs[0].Expr != defaultCron ||
		m.CronJobs[1].ID != jobSaveID || m.CronJobs[1].Expr != saveCron {
		t.Fatalf("cron_jobs mismatch: %+v", m.CronJobs)
	}
	if m.UI.Mode != pluginsdk.RenderModeHybrid || m.UI.IframeEntry != "ui/index.html" || m.UI.MountProtocol != "iframe" {
		t.Fatalf("ui mismatch: %+v", m.UI)
	}
	w := m.UI.DashboardWidget
	if w == nil || w.ID != "overview" || w.Mode != pluginsdk.DashboardWidgetModeESM ||
		w.IframeEntry != "ui/dashboard.html" || w.MountProtocol != "iframe" ||
		w.RefreshIntervalSec != 60 || w.Cols != 12 || w.EnabledConfigKey != "" {
		t.Fatalf("dashboard_widget mismatch: %+v", w)
	}
	if len(m.SidebarNav) != 1 || m.SidebarNav[0].NavKey != "main" || m.SidebarNav[0].Order != 58 {
		t.Fatalf("sidebar_nav mismatch: %+v", m.SidebarNav)
	}
}

func TestSaveConfigRejectsInvalidAndMerges(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	p, host := newFixture(t, defaultConfig(), now)
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Upload: 1})

	err := p.saveConfig(context.Background(), map[string]any{"onlyonce": true, "cron": "bad"})
	if err == nil || !strings.Contains(err.Error(), "Cron") {
		t.Fatalf("invalid cron should be rejected, got %v", err)
	}
	if len(host.savedConfigSnapshot()) != 0 {
		t.Fatal("invalid save must not call ConfigSave")
	}

	err = p.saveConfig(context.Background(), map[string]any{
		"enabled": true, "notify": false, "cron": "0 3 * * *", "queue_cnt": "7",
		"statistic_type": "add", "dashboard_type": "all",
		"statistic_sites": []any{float64(1)}, "sitemsg": false, "remove_failed": true,
		"onlyonce": false,
	})
	if err != nil {
		t.Fatalf("valid save failed: %v", err)
	}
	saved := host.savedConfigSnapshot()
	if len(saved) != 1 {
		t.Fatalf("ConfigSave calls=%d, want 1", len(saved))
	}
	got := saved[0]
	if got["enabled"] != true || got["notify"] != false || got["cron"] != "0 3 * * *" ||
		got["statistic_type"] != "add" || got["dashboard_type"] != "all" ||
		got["remove_failed"] != true || got["sitemsg"] != false || got["onlyonce"] != false {
		t.Fatalf("saved config mismatch: %+v", got)
	}
	cfg := p.currentConfig()
	if cfg.Cron != "0 3 * * *" || cfg.QueueCnt != 7 || !reflect.DeepEqual(cfg.StatisticSites, []int64{1}) {
		t.Fatalf("in-memory config mismatch: %+v", cfg)
	}
}

func TestSaveConfigOnlyOnceSchedulesRefresh(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cfg := defaultConfig()
	cfg.Enabled = true
	p, host := newFixture(t, cfg, now)
	p.onceDelay = 5 * time.Millisecond
	host.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, UpdatedDay: "2026-12-30"})

	host.clearMessages()
	err := p.saveConfig(context.Background(), map[string]any{"onlyonce": true})
	if err != nil {
		t.Fatalf("save failed: %v", err)
	}
	saved := host.savedConfigSnapshot()
	if len(saved) != 1 || saved[0]["onlyonce"] != false {
		t.Fatalf("onlyonce must be persisted false: %+v", saved)
	}
	waitFor(t, 2*time.Second, func() bool {
		var data map[string]SiteData
		return host.getKV(dayKey("2026-12-30"), &data) && len(data) == 1
	})
}
