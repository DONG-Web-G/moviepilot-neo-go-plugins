package main

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// TestInitCleansStatisticSitesAndPreservesOnlyOnce 复刻上游 init_plugin：
// 初始化即按现存站点过滤 statistic_sites、按站点顺序归一、__update_config() 回写；
// 清理不得消费 onlyonce，同一次 Init 后续仍应执行“立即运行一次”。
func TestInitCleansStatisticSitesAndPreservesOnlyOnce(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	p := NewPlugin()
	p.now = func() time.Time { return now }
	p.onceDelay = 5 * time.Millisecond
	host := newFakeHost()
	host.sites = []pluginsdk.SiteSummary{
		{ID: 1, Name: "A", Domain: "a.example", Enabled: true},
		{ID: 2, Name: "B", Domain: "b.example", Enabled: true},
	}
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, UpdatedDay: "2026-12-30"})

	resp, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "onlyonce": true, "notify": false, "sitemsg": false,
		"statistic_sites": []any{float64(2), float64(1), float64(99)},
	}})
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	if !resp.Enabled {
		t.Fatal("enabled should stay true when valid sites remain")
	}
	if got := p.currentConfig().StatisticSites; !reflect.DeepEqual(got, []int64{1, 2}) {
		t.Fatalf("selection=%v, want canonical site order [1 2]", got)
	}
	saved := host.savedConfigSnapshot()
	if len(saved) < 2 {
		t.Fatalf("want init cleanup write + onlyonce reset write, got %d: %+v", len(saved), saved)
	}
	// 第一次回写只清理选择，不得提前消费 onlyonce。
	if saved[0]["onlyonce"] != true {
		t.Fatalf("init cleanup must not consume onlyonce: %+v", saved[0])
	}
	if !reflect.DeepEqual(saved[0]["statistic_sites"], []any{float64(1), float64(2)}) {
		t.Fatalf("init cleanup selection write mismatch: %+v", saved[0])
	}
	last := saved[len(saved)-1]
	if last["onlyonce"] != false {
		t.Fatalf("onlyonce must be reset after init: %+v", last)
	}
	if !reflect.DeepEqual(last["statistic_sites"], []any{float64(1), float64(2)}) {
		t.Fatalf("onlyonce reset write must keep cleaned selection: %+v", last)
	}
	// onlyonce 仍执行：站 1 快照落盘。
	waitFor(t, 2*time.Second, func() bool {
		var data map[string]SiteData
		return host.getKV(dayKey("2026-12-30"), &data) && len(data) == 1 && data["A"].Upload == gib
	})
}

// TestInitAllSelectionInvalidDisablesPlugin：全部选中站点已不存在时按 SiteDeleted
// 语义清空选择、禁用插件并复位 onlyonce（不执行刷新）。
func TestInitAllSelectionInvalidDisablesPlugin(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	p := NewPlugin()
	p.now = func() time.Time { return now }
	p.onceDelay = 5 * time.Millisecond
	host := newFakeHost()
	host.sites = []pluginsdk.SiteSummary{
		{ID: 1, Name: "A", Domain: "a.example", Enabled: true},
		{ID: 2, Name: "B", Domain: "b.example", Enabled: true},
	}
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, UpdatedDay: "2026-12-30"})

	resp, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "onlyonce": true, "notify": false, "sitemsg": false,
		"statistic_sites": []any{float64(99)},
	}})
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	if resp.Enabled {
		t.Fatal("plugin should be disabled when all selected sites are gone")
	}
	cfg := p.currentConfig()
	if cfg.Enabled || cfg.OnlyOnce || len(cfg.StatisticSites) != 0 {
		t.Fatalf("config after all-invalid cleanup mismatch: %+v", cfg)
	}
	saved := host.savedConfigSnapshot()
	if len(saved) != 1 {
		t.Fatalf("saved config calls=%d, want 1: %+v", len(saved), saved)
	}
	if saved[0]["enabled"] != false || saved[0]["onlyonce"] != false ||
		!reflect.DeepEqual(saved[0]["statistic_sites"], []any{}) {
		t.Fatalf("disabled config write mismatch: %+v", saved[0])
	}
	time.Sleep(60 * time.Millisecond)
	var data map[string]SiteData
	if host.getKV(dayKey("2026-12-30"), &data) {
		t.Fatalf("all-invalid init must not refresh/save data: %+v", data)
	}
}

// TestInitCleanupProtectsSelectionOnFailureOrEmpty 与 convergence：ListSites 失败/空
// 结果不得误清空选择；convergence Init 不重复清理/回写。
func TestInitCleanupProtectsSelectionOnFailureOrEmpty(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	baseCfg := func() map[string]any {
		return map[string]any{
			"enabled": true, "notify": false, "sitemsg": false,
			"statistic_sites": []any{float64(1), float64(99)},
		}
	}

	// ListSites 失败：保留选择、不写配置。
	p1 := NewPlugin()
	p1.now = func() time.Time { return now }
	h1 := newFakeHost()
	h1.sitesErr = errFake
	if _, err := p1.initWithHost(context.Background(), h1, pluginsdk.InitRequest{Config: baseCfg()}); err != nil {
		t.Fatalf("init (list error): %v", err)
	}
	if got := p1.currentConfig().StatisticSites; !reflect.DeepEqual(got, []int64{1, 99}) {
		t.Fatalf("list error must keep selection, got %v", got)
	}
	if n := len(h1.savedConfigSnapshot()); n != 0 {
		t.Fatalf("list error must not write config, calls=%d", n)
	}

	// ListSites 返回空：保护性跳过。
	p2 := NewPlugin()
	p2.now = func() time.Time { return now }
	h2 := newFakeHost()
	if _, err := p2.initWithHost(context.Background(), h2, pluginsdk.InitRequest{Config: baseCfg()}); err != nil {
		t.Fatalf("init (empty list): %v", err)
	}
	if got := p2.currentConfig().StatisticSites; !reflect.DeepEqual(got, []int64{1, 99}) {
		t.Fatalf("empty list must keep selection, got %v", got)
	}
	if n := len(h2.savedConfigSnapshot()); n != 0 {
		t.Fatalf("empty list must not write config, calls=%d", n)
	}

	// convergence Init：跳过清理，避免与宿主收敛循环重复写配置。
	p3 := NewPlugin()
	p3.now = func() time.Time { return now }
	h3 := newFakeHost()
	h3.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	if _, err := p3.initWithHost(context.Background(), h3, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonConfigConvergence, Config: baseCfg(),
	}); err != nil {
		t.Fatalf("init (convergence): %v", err)
	}
	if got := p3.currentConfig().StatisticSites; !reflect.DeepEqual(got, []int64{1, 99}) {
		t.Fatalf("convergence must not clean selection, got %v", got)
	}
	if n := len(h3.savedConfigSnapshot()); n != 0 {
		t.Fatalf("convergence must not write config, calls=%d", n)
	}
}

// TestInitRegeneratesRandomCron：非 convergence Init 且 cron 为空时重算随机时刻；
// convergence 保留当前随机时刻（避免收敛时改期）。
func TestInitRegeneratesRandomCron(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	p := NewPlugin()
	p.now = func() time.Time { return now }
	p.randomCron = "bad"
	h := newFakeHost()
	resp, err := p.initWithHost(context.Background(), h, pluginsdk.InitRequest{Config: map[string]any{"enabled": true, "cron": ""}})
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	if len(resp.CronJobs) != 2 || resp.CronJobs[0].Expr == "bad" {
		t.Fatalf("random cron should be regenerated on init: %+v", resp.CronJobs)
	}
	if err := pluginsdk.ValidateCronExpr(resp.CronJobs[0].Expr); err != nil {
		t.Fatalf("regenerated random cron invalid: %v", err)
	}
	p.randomCron = "7 0 * * *"
	resp2, err := p.initWithHost(context.Background(), h, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonConfigConvergence, Config: map[string]any{"enabled": true, "cron": ""},
	})
	if err != nil {
		t.Fatalf("convergence init: %v", err)
	}
	if len(resp2.CronJobs) != 2 || resp2.CronJobs[0].Expr != "7 0 * * *" {
		t.Fatalf("convergence must keep current random cron, got %+v", resp2.CronJobs)
	}
}

// TestInitResetsPendingOnlyOnceOnReinit：非 convergence 的重新初始化会取消上一轮
// 未触发的 onlyonce（上游 init_plugin 开头 stop_service()）；convergence 作为宿主
// 配置回写后的同步调用则保留本次刚安排的定时器。
func TestInitResetsPendingOnlyOnceOnReinit(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	base := func(onlyOnce bool) map[string]any {
		return map[string]any{
			"enabled": true, "onlyonce": onlyOnce, "notify": false, "sitemsg": false,
		}
	}

	// 非 convergence 重新初始化：旧 onlyonce 定时器被取消，不执行刷新。
	p := NewPlugin()
	p.now = func() time.Time { return now }
	p.onceDelay = 200 * time.Millisecond
	h := newFakeHost()
	h.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	h.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, UpdatedDay: "2026-12-30"})
	if _, err := p.initWithHost(context.Background(), h, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonStartup, Config: base(true),
	}); err != nil {
		t.Fatalf("init (startup): %v", err)
	}
	if _, err := p.initWithHost(context.Background(), h, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonUserSave, Config: base(false),
	}); err != nil {
		t.Fatalf("init (user_save): %v", err)
	}
	time.Sleep(320 * time.Millisecond)
	var data map[string]SiteData
	if h.getKV(dayKey("2026-12-30"), &data) {
		t.Fatalf("re-init must cancel pending onlyonce, but refresh ran: %+v", data)
	}

	// convergence：保留刚安排的 onlyonce 定时器，刷新照常执行。
	p2 := NewPlugin()
	p2.now = func() time.Time { return now }
	p2.onceDelay = 60 * time.Millisecond
	h2 := newFakeHost()
	h2.sites = h.sites
	h2.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, UpdatedDay: "2026-12-30"})
	if _, err := p2.initWithHost(context.Background(), h2, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonStartup, Config: base(true),
	}); err != nil {
		t.Fatalf("init2 (startup): %v", err)
	}
	if _, err := p2.initWithHost(context.Background(), h2, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonConfigConvergence, Config: base(false),
	}); err != nil {
		t.Fatalf("init2 (convergence): %v", err)
	}
	waitFor(t, 2*time.Second, func() bool {
		var d map[string]SiteData
		return h2.getKV(dayKey("2026-12-30"), &d) && len(d) == 1
	})
}

// TestAllRemoveFailedDoesNotReadOrAdvanceBaseline：all + remove_failed=true 时上游
// last_update_time 未绑定（UnboundLocalError）；按“未设置时视为空”修复后，
// /refresh 与 /save 都不推进 last_update_time、不携带基线。
func TestAllRemoveFailedDoesNotReadOrAdvanceBaseline(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Notify = false
	cfg.SItemMsg = false
	cfg.RemoveFailed = true
	p, host := newFixture(t, cfg, now)
	host.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: 2 * gib, Ratio: 2, UpdatedDay: "2026-12-30"})
	if err := p.saveLastUpdateTime(context.Background(), "2026-12-29"); err != nil {
		t.Fatalf("seed baseline: %v", err)
	}
	seedSiteData(t, p, "2026-12-29", map[string]SiteData{"A": {Upload: gib, UpdatedAt: "2026-12-29"}})

	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if got, _ := p.loadLastUpdateTime(context.Background()); got != "2026-12-29" {
		t.Fatalf("all+remove_failed /refresh must not advance baseline, got %q", got)
	}
	// 通过 /refresh 动作再验证一次。
	refreshEnv := decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: "POST", Action: "/refresh"}))
	if !refreshEnv.Success {
		t.Fatalf("/refresh action failed: %s", refreshEnv.Message)
	}
	if got, _ := p.loadLastUpdateTime(context.Background()); got != "2026-12-29" {
		t.Fatalf("all+remove_failed action /refresh must not advance baseline, got %q", got)
	}
	if err := p.refreshAllSiteData(context.Background(), true); err != nil {
		t.Fatalf("save: %v", err)
	}
	if got, _ := p.loadLastUpdateTime(context.Background()); got != "2026-12-29" {
		t.Fatalf("all+remove_failed /save must not advance baseline, got %q", got)
	}
	// 通过 /save 动作再验证一次。
	env := decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: "POST", Action: "/save"}))
	if !env.Success {
		t.Fatalf("/save action failed: %s", env.Message)
	}
	if got, _ := p.loadLastUpdateTime(context.Background()); got != "2026-12-29" {
		t.Fatalf("all+remove_failed action /save must not advance baseline, got %q", got)
	}

	// 对照：add + remove_failed=true 仍会读取并在 save 时推进基线。
	cfg2 := testConfig()
	cfg2.Notify = false
	cfg2.SItemMsg = false
	cfg2.RemoveFailed = true
	cfg2.StatisticType = "add"
	p2, host2 := newFixture(t, cfg2, now)
	host2.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	host2.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: 2 * gib, Ratio: 2, UpdatedDay: "2026-12-30"})
	if err := p2.saveLastUpdateTime(context.Background(), "2026-12-29"); err != nil {
		t.Fatalf("seed baseline 2: %v", err)
	}
	if err := p2.refreshAllSiteData(context.Background(), true); err != nil {
		t.Fatalf("add refresh: %v", err)
	}
	if got, _ := p2.loadLastUpdateTime(context.Background()); got != "2026-12-30" {
		t.Fatalf("add+remove_failed /save should advance baseline, got %q", got)
	}
}

// TestNewDayMissingSnapshotCarriesPreviousDay：remove_failed=false 且当日已存数据为空
// 时，新一天首轮刷新对缺快照站点沿用上一已存日期数据（保留旧 updated_at），
// 通知中带陈旧日期后缀；当日已有数据时不回退。
func TestNewDayMissingSnapshotCarriesPreviousDay(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Notify = true
	cfg.SItemMsg = false
	p, host := newFixture(t, cfg, now)
	host.sites = []pluginsdk.SiteSummary{
		{ID: 1, Name: "A", Domain: "a.example", Enabled: true},
		{ID: 2, Name: "B", Domain: "b.example", Enabled: true},
	}
	seedSiteData(t, p, "2026-12-29", map[string]SiteData{
		"A": {Upload: 2 * gib, Download: gib, UpdatedAt: "2026-12-29"},
		"B": {Upload: gib, Download: 0, UpdatedAt: "2026-12-29"},
	})
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: 3 * gib, Download: gib, Ratio: 2, UpdatedDay: "2026-12-30"})

	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	var data map[string]SiteData
	if !host.getKV(dayKey("2026-12-30"), &data) {
		t.Fatal("day data not saved")
	}
	b, ok := data["B"]
	if !ok || b.Upload != gib || b.UpdatedAt != "2026-12-29" {
		t.Fatalf("B should carry previous-day data with stale updated_at: %+v", data)
	}
	if a := data["A"]; a.Upload != 3*gib || a.UpdatedAt != "2026-12-30" {
		t.Fatalf("A should use fresh snapshot: %+v", a)
	}
	msgs := host.messagesSnapshot()
	if len(msgs) != 1 || msgs[0].Title != "站点数据统计" {
		t.Fatalf("digest mismatch: %+v", host.titles())
	}
	if !strings.Contains(msgs[0].Text, "【B】（2026-12-29）\n上传量：1.0G\n下载量：0.0B") {
		t.Fatalf("carried B should keep stale date suffix:\n%s", msgs[0].Text)
	}
}

// TestTodayDataPresentDoesNotFallBack：当日已有数据时上游用当日数据覆盖内存，
// 不再回退上一日；remove_failed=true 始终从空开始（丢弃缺快照站点）。
func TestTodayDataPresentDoesNotFallBack(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

	cfg := testConfig()
	cfg.Notify = false
	cfg.SItemMsg = false
	p, host := newFixture(t, cfg, now)
	host.sites = []pluginsdk.SiteSummary{
		{ID: 1, Name: "A", Domain: "a.example", Enabled: true},
		{ID: 2, Name: "B", Domain: "b.example", Enabled: true},
	}
	seedSiteData(t, p, "2026-12-29", map[string]SiteData{"B": {Upload: gib, UpdatedAt: "2026-12-29"}})
	seedSiteData(t, p, "2026-12-30", map[string]SiteData{"A": {Upload: gib, UpdatedAt: "2026-12-30"}})
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: 2 * gib, Ratio: 2, UpdatedDay: "2026-12-30"})
	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	var data map[string]SiteData
	if !host.getKV(dayKey("2026-12-30"), &data) {
		t.Fatal("day data not saved")
	}
	if _, ok := data["B"]; ok || len(data) != 1 {
		t.Fatalf("today data present must not fall back to previous day: %+v", data)
	}

	// remove_failed=true：即使上一日有 B，也从空开始丢弃缺快照站点。
	cfg2 := testConfig()
	cfg2.Notify = false
	cfg2.SItemMsg = false
	cfg2.RemoveFailed = true
	p2, host2 := newFixture(t, cfg2, now)
	host2.sites = host.sites
	seedSiteData(t, p2, "2026-12-29", map[string]SiteData{"A": {Upload: gib, UpdatedAt: "2026-12-29"}, "B": {Upload: gib, UpdatedAt: "2026-12-29"}})
	host2.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: 3 * gib, Ratio: 2, UpdatedDay: "2026-12-30"})
	if err := p2.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refresh remove_failed: %v", err)
	}
	var data2 map[string]SiteData
	if !host2.getKV(dayKey("2026-12-30"), &data2) || len(data2) != 1 {
		t.Fatalf("remove_failed=true must not carry old sites: %+v", data2)
	}
}

// TestUnreadPrevAcrossDaysNoSpam：未读提醒仅在 prev != new 时发送；prev 参考
// 当日已存数据，当日为空时回退上一已存日期（remove_failed=false/true 一致）。
func TestUnreadPrevAcrossDaysNoSpam(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

	for _, removeFailed := range []bool{false, true} {
		name := "keep"
		if removeFailed {
			name = "remove"
		}
		t.Run(name, func(t *testing.T) {
			cfg := testConfig()
			cfg.Notify = false
			cfg.SItemMsg = true
			cfg.RemoveFailed = removeFailed
			p, host := newFixture(t, cfg, now)
			host.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
			seedSiteData(t, p, "2026-12-29", map[string]SiteData{
				"A": {Upload: gib, Ratio: 2, MessageUnread: 2, UpdatedAt: "2026-12-29"},
			})
			host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: 2 * gib, Ratio: 2, MessageUnread: 2, UpdatedDay: "2026-12-30"})
			// 新一天首轮：prev 取上一日 2，new=2 → 不提醒。
			if err := p.refreshAllSiteData(context.Background(), false); err != nil {
				t.Fatalf("refresh1: %v", err)
			}
			if titles := host.titles(); len(titles) != 0 {
				t.Fatalf("unchanged unread must not notify on first refresh of day, got %v", titles)
			}
			// 同日再刷新：prev 取当日 2，new=2 → 仍不提醒（remove_failed=true 也不重复）。
			if err := p.refreshAllSiteData(context.Background(), false); err != nil {
				t.Fatalf("refresh2: %v", err)
			}
			if titles := host.titles(); len(titles) != 0 {
				t.Fatalf("unchanged unread must not re-notify, got %v", titles)
			}
			// 未读数变化 → 提醒一次；随后不变不再提醒。
			host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: 2 * gib, Ratio: 2, MessageUnread: 3, UpdatedDay: "2026-12-30"})
			if err := p.refreshAllSiteData(context.Background(), false); err != nil {
				t.Fatalf("refresh3: %v", err)
			}
			titles := host.titles()
			if len(titles) != 1 || titles[0] != "站点 A 收到 3 条新消息，请登陆查看" {
				t.Fatalf("changed unread should notify once, got %v", titles)
			}
			host.clearMessages()
			if err := p.refreshAllSiteData(context.Background(), false); err != nil {
				t.Fatalf("refresh4: %v", err)
			}
			if titles := host.titles(); len(titles) != 0 {
				t.Fatalf("unchanged unread must not notify again, got %v", titles)
			}
		})
	}
}

// TestPluginActionCommandRefreshesAndReplies：/site_daily_statistic 命令（plugin.action）
// 先发“开始刷新站点数据 ...”，刷新后发“站点数据刷新完成！”，并带通道/用户/会话。
func TestPluginActionCommandRefreshesAndReplies(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Notify = false
	cfg.SItemMsg = false
	p, host := newFixture(t, cfg, now)
	host.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, Ratio: 2, UpdatedDay: "2026-12-30"})

	err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{
		Type: pluginsdk.EventPluginAction,
		Payload: map[string]any{
			"plugin_id": "SiteDailyStatistic", "command": "/site_daily_statistic",
			"action": "site_daily_statistic", "channel": "telegram",
			"userid": "10001", "chat_id": "-100200", "args": "", "raw_text": "/site_daily_statistic",
		},
	})
	if err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool {
		var data map[string]SiteData
		return host.getKV(dayKey("2026-12-30"), &data) && len(data) == 1
	})
	waitFor(t, 2*time.Second, func() bool { return len(host.messagesSnapshot()) >= 2 })
	msgs := host.messagesSnapshot()
	if len(msgs) != 2 {
		t.Fatalf("command messages=%d, want 2: %+v", len(msgs), host.titles())
	}
	if msgs[0].Title != "开始刷新站点数据 ..." || msgs[1].Title != "站点数据刷新完成！" {
		t.Fatalf("command message titles mismatch: %v", host.titles())
	}
	for i, m := range msgs {
		if m.Channel != "telegram" || m.UserID != "10001" || m.ChatID != "-100200" || m.MType != "" {
			t.Fatalf("message %d target mismatch: %+v", i, m)
		}
		if m.Text != "" {
			t.Fatalf("command message %d should have no body, got %q", i, m.Text)
		}
	}

	// 只有 command 字段（无 action）也兼容；非本插件动作忽略。
	p2, host2 := newFixture(t, cfg, now)
	host2.sites = host.sites
	host2.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, Ratio: 2, UpdatedDay: "2026-12-30"})
	if err := p2.OnEvent(context.Background(), pluginsdk.PluginEvent{
		Type:    pluginsdk.EventPluginAction,
		Payload: map[string]any{"command": "/site_daily_statistic", "channel": "wechat", "userid": "u1"},
	}); err != nil {
		t.Fatalf("OnEvent (command only): %v", err)
	}
	waitFor(t, 2*time.Second, func() bool {
		var data map[string]SiteData
		return host2.getKV(dayKey("2026-12-30"), &data) && len(data) == 1
	})
	waitFor(t, 2*time.Second, func() bool { return len(host2.messagesSnapshot()) >= 2 })

	p3, host3 := newFixture(t, cfg, now)
	host3.sites = host.sites
	host3.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, Ratio: 2, UpdatedDay: "2026-12-30"})
	if err := p3.OnEvent(context.Background(), pluginsdk.PluginEvent{
		Type:    pluginsdk.EventPluginAction,
		Payload: map[string]any{"action": "other_plugin_action", "command": "/other"},
	}); err != nil {
		t.Fatalf("OnEvent (other): %v", err)
	}
	time.Sleep(60 * time.Millisecond)
	var none map[string]SiteData
	if host3.getKV(dayKey("2026-12-30"), &none) || len(host3.messagesSnapshot()) != 0 {
		t.Fatalf("unrelated action must be ignored, data=%v messages=%v", none, host3.titles())
	}
}
