package main

import (
	"context"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func threeSites() []pluginsdk.SiteSummary {
	return []pluginsdk.SiteSummary{
		{ID: 1, Name: "A", Domain: "a.example", Enabled: true},
		{ID: 2, Name: "B", Domain: "b.example", Enabled: true},
		{ID: 3, Name: "C", Domain: "c.example", Enabled: true, Public: true},
		{ID: 4, Name: "D", Domain: "d.example", Enabled: false},
	}
}

func TestInitDefaultsAndDynamicCron(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

	p := NewPlugin()
	p.now = func() time.Time { return now }
	host := newFakeHost()
	resp, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: map[string]any{"enabled": true}})
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	if !resp.Enabled || len(resp.CronJobs) != 2 {
		t.Fatalf("init response mismatch: %+v", resp)
	}
	if resp.CronJobs[0].ID != jobRefreshID || resp.CronJobs[0].Expr != defaultCron || resp.CronJobs[0].Action != "/refresh" {
		t.Fatalf("refresh cron mismatch: %+v", resp.CronJobs[0])
	}
	if resp.CronJobs[1].ID != jobSaveID || resp.CronJobs[1].Expr != saveCron || resp.CronJobs[1].Action != "/save" {
		t.Fatalf("save cron mismatch: %+v", resp.CronJobs[1])
	}
	if cfg := p.currentConfig(); cfg.Cron != defaultCron || cfg.QueueCnt != 5 || cfg.StatisticType != "all" ||
		cfg.DashboardType != "today" || !cfg.Notify || !cfg.SItemMsg || !cfg.Enabled {
		t.Fatal("enabled config not applied")
	}

	// cron 留空：自动生成 0–1 点的随机一次触发，且同一进程内稳定。
	p2 := NewPlugin()
	host2 := newFakeHost()
	resp2, err := p2.initWithHost(context.Background(), host2, pluginsdk.InitRequest{Config: map[string]any{"enabled": true, "cron": ""}})
	if err != nil {
		t.Fatalf("init random cron: %v", err)
	}
	expr := resp2.CronJobs[0].Expr
	if !regexp.MustCompile(`^(([1-9]|[1-5][0-9]) 0|0 1) \* \* \*$`).MatchString(expr) {
		t.Fatalf("random cron %q not in 00:01–01:00", expr)
	}
	if err := pluginsdk.ValidateCronExpr(expr); err != nil {
		t.Fatalf("random cron invalid: %v", err)
	}
	if got := p2.cronJobs()[0].Expr; got != expr {
		t.Fatalf("random cron should be stable, got %q want %q", got, expr)
	}
	// 上游 random_scheduler 从 00:00 加 1..60 分钟：59→00:59，60→01:00。
	if got := dailyCronFromMinutes(59); got != "59 0 * * *" {
		t.Fatalf("dailyCronFromMinutes(59)=%q, want 59 0 * * *", got)
	}
	if got := dailyCronFromMinutes(60); got != "0 1 * * *" {
		t.Fatalf("dailyCronFromMinutes(60)=%q, want 0 1 * * *", got)
	}
	if got := dailyCronFromMinutes(1); got != "1 0 * * *" {
		t.Fatalf("dailyCronFromMinutes(1)=%q, want 1 0 * * *", got)
	}
	// 随机生成始终落在 00:01–01:00 内（含 01:00 的映射已由 dailyCronFromMinutes 覆盖）。
	for i := 0; i < 600; i++ {
		got := randomDailyCron()
		if !regexp.MustCompile(`^(([1-9]|[1-5][0-9]) 0|0 1) \* \* \*$`).MatchString(got) {
			t.Fatalf("random cron %q out of 00:01–01:00", got)
		}
	}

	// 禁用时动态 cron 显式清空。
	p3 := NewPlugin()
	host3 := newFakeHost()
	resp3, err := p3.initWithHost(context.Background(), host3, pluginsdk.InitRequest{Config: map[string]any{"enabled": false}})
	if err != nil {
		t.Fatalf("init disabled: %v", err)
	}
	if resp3.Enabled || len(resp3.CronJobs) != 0 {
		t.Fatalf("disabled cron mismatch: %+v", resp3)
	}
}

func TestInitOnlyOnceConsumesFlagAndRuns(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	p := NewPlugin()
	p.now = func() time.Time { return now }
	p.onceDelay = 5 * time.Millisecond
	host := newFakeHost()
	host.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, UpdatedDay: "2026-12-30"})

	resp, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": false, "onlyonce": true, "notify": false, "sitemsg": false,
	}})
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	if resp.Enabled {
		t.Fatal("enabled should remain false")
	}
	saved := host.savedConfigSnapshot()
	if len(saved) != 1 || saved[0]["onlyonce"] != false {
		t.Fatalf("onlyonce must be cleared and saved: %+v", saved)
	}
	waitFor(t, 2*time.Second, func() bool {
		var data map[string]SiteData
		return host.getKV(dayKey("2026-12-30"), &data) && len(data) == 1
	})
}

func TestRefreshFirstDayNotificationsAndData(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Notify = true
	cfg.SItemMsg = true
	p, host := newFixture(t, cfg, now)
	host.sites = threeSites()
	host.setUserData(
		pluginsdk.SiteUserDataItem{
			SiteID: 1, Name: "A", Domain: "a.example", Username: "alice", UserLevel: "Elite",
			JoinAt: "2020-01-01", Bonus: 1234.56, Upload: 3 * gib, Download: gib, Ratio: 0.8,
			Seeding: 7, SeedingSize: 50 * gib, Leeching: 2, LeechingSize: 2 * gib,
			MessageUnread: 2, UpdatedDay: "2026-12-30",
		},
		pluginsdk.SiteUserDataItem{
			SiteID: 2, Name: "B", Domain: "b.example", Username: "bob", UserLevel: "Power User",
			Upload: gib, Download: 0, Ratio: 2.0, Seeding: 1, SeedingSize: 10 * gib,
			MessageUnread: 0, UpdatedDay: "2026-12-30",
		},
		pluginsdk.SiteUserDataItem{SiteID: 3, Name: "C", Domain: "c.example", Upload: 9 * gib, UpdatedDay: "2026-12-30"},
		pluginsdk.SiteUserDataItem{SiteID: 4, Name: "D", Domain: "d.example", Upload: 9 * gib, UpdatedDay: "2026-12-30"},
	)

	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	var data map[string]SiteData
	if !host.getKV(dayKey("2026-12-30"), &data) {
		t.Fatal("day data not saved")
	}
	if len(data) != 2 {
		t.Fatalf("saved sites=%v, want A/B only", data)
	}
	a := data["A"]
	if a.Upload != 3*gib || a.Download != gib || a.Username != "alice" || a.UserLevel != "Elite" ||
		a.JoinAt != "2020-01-01" || a.Bonus != 1234.56 || a.Ratio != 0.8 || a.Seeding != 7 ||
		a.SeedingSize != 50*gib || a.Leeching != 2 || a.MessageUnread != 2 || a.UpdatedAt != "2026-12-30" ||
		a.URL != "a.example" {
		t.Fatalf("site A data mismatch: %+v", a)
	}
	if data["B"].Upload != gib || data["B"].Username != "bob" {
		t.Fatalf("site B data mismatch: %+v", data["B"])
	}
	if _, ok := data["C"]; ok {
		t.Fatal("public site C must not be counted")
	}
	if _, ok := data["D"]; ok {
		t.Fatal("disabled site D must not be counted")
	}

	msgs := host.messagesSnapshot()
	if len(msgs) != 3 {
		t.Fatalf("messages=%d, want 3: %+v", len(msgs), host.titles())
	}
	for _, m := range msgs {
		if m.MType != "站点" {
			t.Fatalf("message mtype=%q, want 站点", m.MType)
		}
	}
	if msgs[0].Title != "站点 A 收到 2 条新消息，请登陆查看" || msgs[0].Text != "" {
		t.Fatalf("unread fallback mismatch: %+v", msgs[0])
	}
	if msgs[1].Title != "【站点分享率低预警】" || msgs[1].Text != "站点 A 分享率 0.8，请注意！" {
		t.Fatalf("ratio warning mismatch: %+v", msgs[1])
	}
	if msgs[2].Title != "站点数据统计" || !strings.Contains(msgs[2].Text, "总上传：4.0G") ||
		!strings.Contains(msgs[2].Text, "总下载：1.0G") {
		t.Fatalf("digest mismatch: %+v", msgs[2])
	}
	if _, err := p.loadLastUpdateTime(context.Background()); err != nil {
		t.Fatalf("load last update: %v", err)
	}
	if got, _ := p.loadLastUpdateTime(context.Background()); got != "" {
		t.Fatalf("all mode must not set last_update_time, got %q", got)
	}

	// 同一天再次刷新：未读数量变化才提醒；累计通知仍按全量发送。
	host.clearMessages()
	items := host.siteData.Items
	items[0].MessageUnread = 3
	host.setUserData(items...)
	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refresh 2: %v", err)
	}
	msgs = host.messagesSnapshot()
	if len(msgs) != 3 || msgs[0].Title != "站点 A 收到 3 条新消息，请登陆查看" {
		t.Fatalf("second unread notification mismatch: %+v", host.titles())
	}
	host.clearMessages()
	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refresh 3: %v", err)
	}
	if titles := host.titles(); len(titles) != 2 || titles[0] != "【站点分享率低预警】" {
		t.Fatalf("unchanged unread count must not notify, got %v", titles)
	}
}

func TestRefreshAddModeBaselineAndSave(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.StatisticType = "add"
	cfg.SItemMsg = false
	p, host := newFixture(t, cfg, now)
	host.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, Download: 0, Ratio: 2, UpdatedDay: "2026-12-30"})

	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("day1 refresh: %v", err)
	}
	if got, _ := p.loadLastUpdateTime(context.Background()); got != "2026-12-30" {
		t.Fatalf("add mode first refresh should set baseline, got %q", got)
	}
	msgs := host.messagesSnapshot()
	if len(msgs) != 1 || !strings.Contains(msgs[0].Text, "总上传：1.0G") {
		t.Fatalf("day1 digest mismatch: %+v", msgs)
	}

	// 第二天：增量 = 3G - 1G = 2G；普通刷新不推进 last_update_time。
	now = now.AddDate(0, 0, 1)
	p.now = func() time.Time { return now }
	host.clearMessages()
	host.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: 3 * gib, Download: 0, Ratio: 2, UpdatedDay: "2026-12-31"})
	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("day2 refresh: %v", err)
	}
	msgs = host.messagesSnapshot()
	if len(msgs) != 1 || !strings.Contains(msgs[0].Text, "总上传：2.0G") {
		t.Fatalf("day2 incremental digest mismatch: %+v", msgs)
	}
	if got, _ := p.loadLastUpdateTime(context.Background()); got != "2026-12-30" {
		t.Fatalf("normal refresh must not advance baseline, got %q", got)
	}

	// 23:59 保存任务推进基线；之后同日再刷新增量归零，不发通知。
	host.clearMessages()
	if err := p.refreshAllSiteData(context.Background(), true); err != nil {
		t.Fatalf("save refresh: %v", err)
	}
	if got, _ := p.loadLastUpdateTime(context.Background()); got != "2026-12-31" {
		t.Fatalf("save should advance baseline, got %q", got)
	}
	host.clearMessages()
	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("post-save refresh: %v", err)
	}
	if titles := host.titles(); len(titles) != 0 {
		t.Fatalf("post-save incremental should be zero, got %v", titles)
	}
}

func TestRemoveFailedApproximationAndNoCrash(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Notify = false
	cfg.SItemMsg = false
	cfg.RemoveFailed = true
	p, host := newFixture(t, cfg, now)
	host.sites = []pluginsdk.SiteSummary{
		{ID: 1, Name: "A", Domain: "a.example", Enabled: true},
		{ID: 2, Name: "B", Domain: "b.example", Enabled: true},
	}
	// 预置今日旧数据（含 B），模拟当天早先成功、随后快照缺失的站点。
	seedSiteData(t, p, "2026-12-30", map[string]SiteData{
		"A": {Upload: 1 * gib, Ratio: 2},
		"B": {Upload: 2 * gib, Ratio: 2},
	})
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: 3 * gib, Ratio: 2, UpdatedDay: "2026-12-30"})

	// 上游 all+remove_failed 组合会触发 UnboundLocalError；Neo 必须安全完成。
	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	var data map[string]SiteData
	if !host.getKV(dayKey("2026-12-30"), &data) {
		t.Fatal("day data not saved")
	}
	if len(data) != 1 || data["A"].Upload != 3*gib {
		t.Fatalf("remove_failed should drop missing site B: %+v", data)
	}

	// remove_failed=false 时保留缺快照站点的当日旧值。
	cfg2 := testConfig()
	cfg2.Notify = false
	cfg2.SItemMsg = false
	cfg2.RemoveFailed = false
	p2, host2 := newFixture(t, cfg2, now)
	host2.sites = []pluginsdk.SiteSummary{
		{ID: 1, Name: "A", Domain: "a.example", Enabled: true},
		{ID: 2, Name: "B", Domain: "b.example", Enabled: true},
	}
	seedSiteData(t, p2, "2026-12-30", map[string]SiteData{
		"A": {Upload: 1 * gib, Ratio: 2},
		"B": {Upload: 2 * gib, Ratio: 2},
	})
	host2.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: 3 * gib, Ratio: 2, UpdatedDay: "2026-12-30"})
	if err := p2.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refresh keep-old: %v", err)
	}
	var data2 map[string]SiteData
	if !host2.getKV(dayKey("2026-12-30"), &data2) {
		t.Fatal("day data not saved")
	}
	if len(data2) != 2 || data2["B"].Upload != 2*gib || data2["A"].Upload != 3*gib {
		t.Fatalf("remove_failed=false should retain B: %+v", data2)
	}
}

func TestStatisticSitesFilterAndPrune(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Notify = false
	cfg.SItemMsg = false
	cfg.StatisticSites = []int64{1, 99}
	p, host := newFixture(t, cfg, now)
	host.sites = threeSites()[:2]
	host.setUserData(
		pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, Ratio: 2, UpdatedDay: "2026-12-30"},
		pluginsdk.SiteUserDataItem{SiteID: 2, Name: "B", Upload: 2 * gib, Ratio: 2, UpdatedDay: "2026-12-30"},
	)
	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	saved := host.savedConfigSnapshot()
	if len(saved) != 1 || !reflect.DeepEqual(saved[0]["statistic_sites"], []any{float64(1)}) {
		t.Fatalf("pruned selection not saved: %+v", saved)
	}
	if got := p.currentConfig().StatisticSites; !reflect.DeepEqual(got, []int64{1}) {
		t.Fatalf("in-memory selection=%v", got)
	}
	var data map[string]SiteData
	if !host.getKV(dayKey("2026-12-30"), &data) || len(data) != 1 || data["A"].Upload != gib {
		t.Fatalf("selected site filter mismatch: %+v", data)
	}

	// 所选站点全部失效：清理选择并禁用（上游 SiteDeleted 行为）。
	cfg2 := testConfig()
	cfg2.Notify = false
	cfg2.SItemMsg = false
	cfg2.StatisticSites = []int64{99}
	p2, host2 := newFixture(t, cfg2, now)
	host2.sites = threeSites()[:2]
	host2.setUserData(
		pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, UpdatedDay: "2026-12-30"},
		pluginsdk.SiteUserDataItem{SiteID: 2, Name: "B", Upload: 2 * gib, UpdatedDay: "2026-12-30"},
	)
	if err := p2.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refresh all-deleted: %v", err)
	}
	if p2.currentConfig().Enabled || len(p2.currentConfig().StatisticSites) != 0 {
		t.Fatalf("all selected sites deleted should disable plugin: %+v", p2.currentConfig())
	}
	var none map[string]SiteData
	if host2.getKV(dayKey("2026-12-30"), &none) {
		t.Fatalf("disabled selection must not save data: %+v", none)
	}
}

func TestNotifyToggles(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

	cfg := testConfig()
	cfg.Notify = false
	cfg.SItemMsg = true
	p, host := newFixture(t, cfg, now)
	host.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, Ratio: 2, MessageUnread: 1, UpdatedDay: "2026-12-30"})
	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if titles := host.titles(); len(titles) != 1 || titles[0] != "站点 A 收到 1 条新消息，请登陆查看" {
		t.Fatalf("notify=false should suppress digest only, got %v", titles)
	}

	cfg2 := testConfig()
	cfg2.Notify = true
	cfg2.SItemMsg = false
	p2, host2 := newFixture(t, cfg2, now)
	host2.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	host2.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, Ratio: 0.5, MessageUnread: 5, UpdatedDay: "2026-12-30"})
	if err := p2.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refresh2: %v", err)
	}
	titles := host2.titles()
	if len(titles) != 2 || titles[0] != "【站点分享率低预警】" || titles[1] != "站点数据统计" {
		t.Fatalf("sitemsg=false should suppress unread only, got %v", titles)
	}
}

func TestOnCron(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Notify = false
	cfg.SItemMsg = false
	cfg.StatisticType = "add"
	p, host := newFixture(t, cfg, now)
	host.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, Ratio: 2, UpdatedDay: "2026-12-30"})

	if err := p.OnCron(context.Background(), jobRefreshID); err != nil {
		t.Fatalf("OnCron refresh: %v", err)
	}
	if got, _ := p.loadLastUpdateTime(context.Background()); got != "2026-12-30" {
		t.Fatalf("baseline after add-mode cron=%q", got)
	}
	// 基线已存在时 /save 任务推进日期；构造昨日基线以验证推进到今日。
	if err := p.saveLastUpdateTime(context.Background(), "2026-12-29"); err != nil {
		t.Fatalf("seed baseline: %v", err)
	}
	if err := p.OnCron(context.Background(), jobSaveID); err != nil {
		t.Fatalf("OnCron save: %v", err)
	}
	if got, _ := p.loadLastUpdateTime(context.Background()); got != "2026-12-30" {
		t.Fatalf("save cron should advance baseline, got %q", got)
	}
	// 禁用后 cron 不执行。
	p.mu.Lock()
	p.cfg.Enabled = false
	p.mu.Unlock()
	host.clearMessages()
	if err := p.OnCron(context.Background(), jobRefreshID); err != nil {
		t.Fatalf("disabled OnCron: %v", err)
	}
}
