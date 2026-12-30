package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func stateFixtureHost() *fakeHost {
	host := newFakeHost()
	host.sites = []pluginsdk.SiteSummary{
		siteSummary(1, "HDU", "hdupt.com", true),
		siteSummary(2, "NoData", "nodata.example.com", true),
		siteSummary(3, "DisabledSite", "disabled.example.com", false),
		siteSummary(4, "2xFree", "2xfree.org", true),
		siteSummary(5, "DonorSite", "donor.example.com", true),
	}
	host.userData = &pluginsdk.SiteUserDataResponse{
		Ready: true,
		Items: []pluginsdk.SiteUserDataItem{
			userItem(1, "HDU", "Veteran User", "2024-01-01 00:00:00", 5_000_000_000_000, 800_000_000_000, 6.0, 100.0, 5, 1, 0, "2026-12-30", "10:00:00"),
			userItem(4, "2xFree", "User", "", 1000, 2000, 0.5, 1.0, 0, 0, 0, "2026-12-30", "10:00:00"),
			userItem(5, "DonorSite", "User", "", 1000, 2000, 0.5, 1.0, 0, 0, 0, "2026-12-30", "10:00:00"),
		},
	}
	return host
}

func collectPageJSON(t *testing.T, page []any) string {
	t.Helper()
	raw, err := json.Marshal(page)
	if err != nil {
		t.Fatalf("marshal page: %v", err)
	}
	return string(raw)
}

func TestBuildStateAssemblyAndFilters(t *testing.T) {
	host := stateFixtureHost()
	p := newTestPlugin(host)
	p.cfg = Config{DonorSites: []string{"DonorSite"}}
	// 不经过 Init，直接验证状态装配；KV 为空 → 默认 all/retention。
	state, err := p.buildState(context.Background())
	if err != nil {
		t.Fatalf("buildState: %v", err)
	}
	if state.Filter != "all" || state.Sort != "retention" {
		t.Fatalf("默认筛选/排序异常: %s %s", state.Filter, state.Sort)
	}
	if state.Summary.All != 4 || state.Summary.Retained != 2 || state.Summary.Unretained != 0 || state.Summary.Unknown != 2 || state.Summary.Stale != 1 {
		t.Fatalf("摘要统计异常: %+v", state.Summary)
	}
	// 只保留启用站点（DisabledSite 被过滤）。
	if len(state.Rows) != 4 {
		t.Fatalf("rows=%d want 4", len(state.Rows))
	}
	var hdu, noData, dead, donor *RowView
	for i := range state.Rows {
		switch state.Rows[i].SiteName {
		case "HDU":
			hdu = &state.Rows[i]
		case "NoData":
			noData = &state.Rows[i]
		case "2xFree":
			dead = &state.Rows[i]
		case "DonorSite":
			donor = &state.Rows[i]
		}
	}
	if hdu == nil || noData == nil || dead == nil || donor == nil {
		t.Fatalf("缺少站点行: %+v", state.Rows)
	}
	if hdu.StatusKey != "retained" || hdu.StatusText != "已保号" || hdu.Summary != "已保号" {
		t.Fatalf("HDU 应为已保号: %+v", hdu)
	}
	if hdu.SiteURL != "https://hdupt.com" {
		t.Fatalf("site url = %q", hdu.SiteURL)
	}
	if hdu.CurrentName != "Veteran User" || hdu.RetainedName != "Veteran User" {
		t.Fatalf("HDU 当前/保号等级异常: %q %q", hdu.CurrentName, hdu.RetainedName)
	}
	if len(hdu.Levels) != 9 {
		t.Fatalf("HDU 等级数=%d want 9", len(hdu.Levels))
	}
	foundRetention := false
	for _, lv := range hdu.Levels {
		if lv.IsRetention {
			foundRetention = true
			if lv.Name != "Veteran User（保号等级）" || lv.Color != "success" || !lv.Reached {
				t.Fatalf("保号等级项异常: %+v", lv)
			}
		}
	}
	if !foundRetention {
		t.Fatal("HDU 展开面板缺少保号等级标记")
	}
	if noData.StatusKey != "unknown" || noData.Summary != "未匹配等级规则" || noData.CurrentName != "数据不足" || noData.RetainedName != "未配置" {
		t.Fatalf("无快照站点展示异常: %+v", noData)
	}
	if !noData.Stale || noData.UpdateText != "无快照（陈旧/失败）" {
		t.Fatalf("无快照站点应为陈旧/失败: stale=%v text=%q", noData.Stale, noData.UpdateText)
	}
	if dead.StatusKey != "unknown" || dead.Summary != "上游规则已标记站点失效" {
		t.Fatalf("dead 规则站点展示异常: %+v", dead)
	}
	if donor.StatusKey != "retained" || donor.RetainedName != "黄星（特殊保号）" || donor.Summary != "黄星保号，已保号" {
		t.Fatalf("黄星站点展示异常: %+v", donor)
	}
	if donor.Stale {
		t.Fatal("黄星站点有今日快照，不应 stale")
	}

	pageJSON := collectPageJSON(t, state.Page)
	for _, marker := range []string{
		"全部 4", "已保号 2", "未保号 0", "无法判断 2",
		"✓ 当前 · 全部 4", "page_sort", "page_filter",
		"打开未保号站点", "打开所有站点", "保号状态 ▾", "入站时间", "上传量", "分享率",
		"站点", "当前等级", "保号等级", "上传/下载/分享率", "保号上传/下载/分享率", "总结", "数据时间",
		"1250px", "6fr", "20fr", "VExpansionPanels", "ptd-open-urls", "hdupt.com",
		"Veteran User（保号等级）", "黄星（特殊保号）",
	} {
		if !strings.Contains(pageJSON, marker) {
			t.Fatalf("页面树缺少标记 %q", marker)
		}
	}
	// 当前数据摘要中 HDU 有 join_at，注册时长应显示周数；NoData 无快照显示数据不足。
	if !strings.Contains(pageJSON, "注册时长 156周") {
		t.Fatalf("HDU 注册时长应显示 156周；page=%s", pageJSON[:minInt(len(pageJSON), 200)])
	}
	// 页面不包含“陈旧/失败”摘要卡（上游在携带批量打开 iframe 时移除该卡）。
	if strings.Contains(pageJSON, `"label":"陈旧/失败"`) {
		t.Fatal("页面不应包含陈旧/失败摘要卡")
	}
	if !strings.Contains(pageJSON, "无快照（陈旧/失败）") {
		t.Fatal("页面数据时间应标注陈旧/失败")
	}

	// 筛选/排序：unretained + join_at。
	host.kv[kvPageFilter] = "unretained"
	host.kv[kvPageSort] = "join_at"
	state, err = p.buildState(context.Background())
	if err != nil {
		t.Fatalf("buildState filter: %v", err)
	}
	if state.Filter != "unretained" || state.Sort != "join_at" {
		t.Fatalf("筛选/排序状态未生效: %s %s", state.Filter, state.Sort)
	}
	// 无未保号站点 → 空状态。
	if !strings.Contains(collectPageJSON(t, state.Page), "当前筛选没有站点") {
		t.Fatal("unretained 筛选应显示空状态")
	}
	// 状态读取一次即消费。
	state, _ = p.buildState(context.Background())
	if state.Filter != "all" || state.Sort != "retention" {
		t.Fatalf("筛选/排序应为一次性状态（消费后回默认），got=%s %s", state.Filter, state.Sort)
	}
}

func TestSortViewsParity(t *testing.T) {
	rows := []RowView{
		{SiteName: "R1", Retained: boolPtr(true), JoinAt: "2024-01-02 00:00:00", UploadBytes: 10, CurrentUpload: "10", CurrentRatio: "2.00", RatioValue: 2},
		{SiteName: "R2", Retained: boolPtr(false), JoinAt: "2024-01-01 00:00:00", UploadBytes: 30, CurrentUpload: "30", CurrentRatio: "1.00", RatioValue: 1},
		{SiteName: "R3", Retained: nil, JoinAt: "", CurrentUpload: "数据不足", CurrentRatio: "数据不足"},
		{SiteName: "R4", Retained: boolPtr(true), JoinAt: "2023-12-31 00:00:00", UploadBytes: 20, CurrentUpload: "20", CurrentRatio: "3.00", RatioValue: 3},
	}
	// retention: 已保号在前，其余在后；同权重 join_at 升序（R4 2023 在 R1 2024 前；R3 缺失最后）。
	got := sortViews(rows, sortRetention)
	order := make([]string, 0, len(got))
	for _, row := range got {
		order = append(order, row.SiteName)
	}
	if strings.Join(order, ",") != "R4,R1,R2,R3" {
		t.Fatalf("retention 排序=%v", order)
	}
	// upload 降序；同权重 join_at 升序。
	got = sortViews(rows, sortUpload)
	order = order[:0]
	for _, row := range got {
		order = append(order, row.SiteName)
	}
	if strings.Join(order, ",") != "R2,R4,R1,R3" {
		t.Fatalf("upload 排序=%v", order)
	}
	// ratio 降序。
	got = sortViews(rows, sortRatio)
	order = order[:0]
	for _, row := range got {
		order = append(order, row.SiteName)
	}
	if strings.Join(order, ",") != "R4,R1,R2,R3" {
		t.Fatalf("ratio 排序=%v", order)
	}
	// join_at 升序、缺失最后。
	got = sortViews(rows, sortJoinAt)
	order = order[:0]
	for _, row := range got {
		order = append(order, row.SiteName)
	}
	if strings.Join(order, ",") != "R4,R2,R1,R3" {
		t.Fatalf("join_at 排序=%v", order)
	}
}

func TestRowViewGapAndMetricColoring(t *testing.T) {
	repo := NewRuleRepository("")
	_, rule, _ := repo.Match("HDU")
	now := fixedNow()
	user := &User{
		UserLevel: "Insane User",
		Fields: map[string]any{
			"upload": float64(4_000_000_000_000), "download": float64(600_000_000_000),
			"ratio": 6.0, "bonus": 100.0,
		},
	}
	row := SiteRow{
		SiteID: 9, SiteName: "HDU", SiteURL: "https://hdupt.com", User: user,
		RuleID: "HDU", Rule: rule, Result: EvaluateSite(user, "HDU", rule, now), Stale: false,
	}
	view := rowViewFor(row, now)
	if view.StatusKey != "unretained" || view.StatusText != "未保号" {
		t.Fatalf("状态异常: %+v", view)
	}
	if view.RetainedName != "Veteran User" {
		t.Fatalf("保号等级=%q want Veteran User", view.RetainedName)
	}
	if !strings.Contains(view.Summary, "目标：") || !strings.Contains(view.Summary, "下载 139.7G") || !strings.Contains(view.Summary, "数据不足：注册时长") {
		t.Fatalf("保号缺口总结异常: %q", view.Summary)
	}
	// 当前数据：缺 join_at → 注册时长数据不足且相对保号等级为 warning；上传/下载/分享率/魔力为 success。
	classes := map[string]string{}
	for _, metric := range view.CurrentMetrics {
		classes[metric.Label] = metric.Class
		if metric.Label == "注册时长" && metric.Value != "数据不足" {
			t.Fatalf("缺 join_at 时注册时长应为数据不足，got=%q", metric.Value)
		}
	}
	if classes["注册时长"] != "text-warning" {
		t.Fatalf("注册时长应为 text-warning，got=%q", classes["注册时长"])
	}
	if classes["上传"] != "text-success" || classes["下载"] != "text-warning" || classes["分享率"] != "text-success" || classes["魔力"] != "text-success" {
		t.Fatalf("当前数据着色异常（下载不足应为 warning，其余 success）: %v", classes)
	}
	// 展开面板：当前等级以下 reachable；保号等级标记；门槛含下载 698.49G / 分享率 5.95 / 注册时长 40周。
	if len(view.Levels) != 9 {
		t.Fatalf("levels=%d", len(view.Levels))
	}
	var veteran *levelView
	for i := range view.Levels {
		if view.Levels[i].IsRetention {
			veteran = &view.Levels[i]
		}
	}
	if veteran == nil {
		t.Fatal("缺少保号等级项")
	}
	for _, part := range []string{"下载 698.49G", "分享率 5.95", "注册时长 40周"} {
		if !strings.Contains(veteran.RequirementText, part) {
			t.Fatalf("保号等级门槛缺少 %q: %q", part, veteran.RequirementText)
		}
	}
	if !strings.Contains(veteran.RequirementText, "上传 无要求") {
		t.Fatalf("上传无要求应显示 无要求: %q", veteran.RequirementText)
	}
}

func TestInitEnabledAlwaysTrueAndOnlyOnceReason(t *testing.T) {
	host := stateFixtureHost()
	p := newTestPlugin(host)
	resp, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Reason: pluginsdk.InitReasonStartup})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if !resp.OK || !resp.Enabled {
		t.Fatalf("上游无 enabled 开关，InitResponse.Enabled 必须恒 true: %+v", resp)
	}
	if len(resp.CronJobs) != 0 {
		t.Fatalf("默认 cron 为空不应注册任务: %+v", resp.CronJobs)
	}
	if len(host.configSaves) != 0 {
		t.Fatalf("未设置 onlyonce 不应 ConfigSave: %v", host.configSaves)
	}
	if enabled, nav, crons := p.RuntimeStatus(context.Background()); !enabled || len(nav) != 1 || len(crons) != 0 {
		t.Fatalf("RuntimeStatus 异常: enabled=%v nav=%d crons=%d", enabled, len(nav), len(crons))
	}

	// onlyonce=true：真正消费后回写 onlyonce=false（ConfigSave 一次）。
	host2 := stateFixtureHost()
	p2 := newTestPlugin(host2)
	resp, err = p2.initWithHost(context.Background(), host2, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonStartup,
		Config: map[string]any{"onlyonce": true, "cron": "0 3 * * *", "donor_sites": []any{"HDU"}},
	})
	if err != nil || !resp.Enabled {
		t.Fatalf("onlyonce Init 失败: %v resp=%+v", err, resp)
	}
	if len(host2.configSaves) != 1 {
		t.Fatalf("onlyonce 应 ConfigSave 一次，got=%d", len(host2.configSaves))
	}
	saved := host2.configSaves[0]
	if saved["onlyonce"] != false || saved["cron"] != "0 3 * * *" {
		t.Fatalf("回写配置异常: %+v", saved)
	}
	if len(resp.CronJobs) != 1 || resp.CronJobs[0].Expr != "0 3 * * *" || resp.CronJobs[0].Action != recalcActionPath {
		t.Fatalf("动态 cron 异常: %+v", resp.CronJobs)
	}
	if p2.currentConfig().OnlyOnce {
		t.Fatal("消费后内存 onlyonce 应为 false")
	}

	// config_convergence：不得重复消费 onlyonce / ConfigSave / 重算。
	host3 := stateFixtureHost()
	p3 := newTestPlugin(host3)
	resp, err = p3.initWithHost(context.Background(), host3, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonConfigConvergence,
		Config: map[string]any{"onlyonce": true, "cron": "0 3 * * *"},
	})
	if err != nil || !resp.Enabled {
		t.Fatalf("convergence Init 失败: %v", err)
	}
	if len(host3.configSaves) != 0 {
		t.Fatalf("convergence 不应 ConfigSave: %v", host3.configSaves)
	}
	if !p3.currentConfig().OnlyOnce {
		t.Fatal("convergence 不应消费 onlyonce")
	}
	if len(p3.rows) != 0 {
		t.Fatalf("convergence 不应触发重算，rows=%d", len(p3.rows))
	}
	if len(resp.CronJobs) != 1 {
		t.Fatalf("convergence 仍应返回准确 CronJobs: %+v", resp.CronJobs)
	}
}

func TestCronValidationAndRuntimeStatus(t *testing.T) {
	host := stateFixtureHost()
	p := newTestPlugin(host)
	// 外部保存的非法 cron：Init 不失败、不注册任务（上游只记 error）。
	resp, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonUserSave,
		Config: map[string]any{"cron": "61 * * * *"},
	})
	if err != nil {
		t.Fatalf("非法 cron 不应导致 Init 失败: %v", err)
	}
	if len(resp.CronJobs) != 0 {
		t.Fatalf("非法 cron 不应注册任务: %+v", resp.CronJobs)
	}
	if enabled, _, crons := p.RuntimeStatus(context.Background()); !enabled || len(crons) != 0 {
		t.Fatalf("非法 cron 时 RuntimeStatus 应返回空 cron 且仍启用")
	}
	// /config 保存非法 cron：严格拒绝。
	body, _ := json.Marshal(map[string]any{"cron": "61 * * * *"})
	res := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/config", Method: http.MethodPost, Body: body})
	if res == nil || !strings.Contains(string(res.Body), `"success":false`) {
		t.Fatalf("非法 cron 保存应失败: %s", string(res.Body))
	}
	// 空 cron 显式清空动态任务（非 nil 空切片）。
	p.mu.Lock()
	p.cfg.Cron = ""
	p.mu.Unlock()
	if jobs := p.cronJobs(); jobs == nil || len(jobs) != 0 {
		t.Fatalf("空 cron 应返回非 nil 空切片: %#v", jobs)
	}
}

func TestSaveConfigDonorsAndOnlyOnce(t *testing.T) {
	host := stateFixtureHost()
	p := newTestPlugin(host)
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Reason: pluginsdk.InitReasonStartup}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	beforeSaves := len(host.configSaves)
	body, _ := json.Marshal(map[string]any{
		"onlyonce":    true,
		"cron":        " */30 * * * * ",
		"donor_sites": []any{" HDU ", "hdu", "DonorSite"},
	})
	res := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/config", Method: http.MethodPost, Body: body})
	if !strings.Contains(string(res.Body), `"success":true`) {
		t.Fatalf("/config 保存失败: %s", string(res.Body))
	}
	if len(host.configSaves) != beforeSaves+1 {
		t.Fatalf("应 ConfigSave 一次，got=%d", len(host.configSaves)-beforeSaves)
	}
	saved := host.configSaves[len(host.configSaves)-1]
	if saved["onlyonce"] != false || saved["cron"] != "*/30 * * * *" {
		t.Fatalf("保存配置异常: %+v", saved)
	}
	donors, _ := saved["donor_sites"].([]string)
	if len(donors) != 2 || donors[0] != "HDU" || donors[1] != "DonorSite" {
		t.Fatalf("donor_sites 归一化异常: %#v", saved["donor_sites"])
	}
	cfg := p.currentConfig()
	if cfg.OnlyOnce || len(cfg.DonorSites) != 2 || cfg.Cron != "*/30 * * * *" {
		t.Fatalf("内存配置异常: %+v", cfg)
	}
	// 只提交 cron 的局部保存不应清空 donor_sites。
	body, _ = json.Marshal(map[string]any{"cron": ""})
	res = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/config", Method: http.MethodPost, Body: body})
	if !strings.Contains(string(res.Body), `"success":true`) {
		t.Fatalf("局部保存失败: %s", string(res.Body))
	}
	if got := p.currentConfig(); got.Cron != "" || len(got.DonorSites) != 2 {
		t.Fatalf("局部保存应保留 donor_sites 并更新 cron: %+v", got)
	}
}

func TestFilterSortActionsAndProxy(t *testing.T) {
	host := stateFixtureHost()
	p := newTestPlugin(host)
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Reason: pluginsdk.InitReasonStartup}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	// 代理 GET /page_filter：写 KV 与内存；随后 /state 消费。
	req := httptest.NewRequest(http.MethodGet, "http://plugin.local/page_filter?status=unretained&sort=join_at", nil)
	rec := httptest.NewRecorder()
	p.ServeProxyHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"success":true`) {
		t.Fatalf("page_filter 代理失败: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if v, ok := host.kvValue(kvPageFilter); !ok || v != "unretained" {
		t.Fatalf("KV page_filter=%q ok=%v", v, ok)
	}
	if v, ok := host.kvValue(kvPageSort); !ok || v != "join_at" {
		t.Fatalf("KV page_sort=%q ok=%v", v, ok)
	}
	req = httptest.NewRequest(http.MethodGet, "http://plugin.local/state", nil)
	rec = httptest.NewRecorder()
	p.ServeProxyHTTP(rec, req)
	var envelope struct {
		Success bool         `json:"success"`
		Data    StatePayload `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("state JSON: %v body=%s", err, rec.Body.String())
	}
	if !envelope.Success || envelope.Data.Filter != "unretained" || envelope.Data.Sort != "join_at" {
		t.Fatalf("state 筛选/排序异常: %+v", envelope)
	}
	if _, ok := host.kvValue(kvPageFilter); ok {
		t.Fatal("page_filter 读取后应删除 KV")
	}

	// /page_sort 校验：非法 sort 失败；非法 status 回退 all。
	req = httptest.NewRequest(http.MethodGet, "http://plugin.local/page_sort?sort=bad&status=retained", nil)
	rec = httptest.NewRecorder()
	p.ServeProxyHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 sort 应 400，got=%d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "http://plugin.local/page_sort?sort=upload&status=bad", nil)
	rec = httptest.NewRecorder()
	p.ServeProxyHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("非法 status 应回退 all，got=%d", rec.Code)
	}
	if v, _ := host.kvValue(kvPageFilter); v != "all" {
		t.Fatalf("非法 status 应回退 all，KV=%q", v)
	}
	if v, _ := host.kvValue(kvPageSort); v != "upload" {
		t.Fatalf("KV sort=%q want upload", v)
	}

	// HandleAction：非法 status 失败；合法 page_filter 成功。
	res := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{
		Action: "/page_filter", Method: http.MethodGet, Query: map[string]string{"status": "bad"},
	})
	if !strings.Contains(string(res.Body), `"success":false`) {
		t.Fatalf("非法 status 应失败: %s", string(res.Body))
	}
	res = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{
		Action: "/page_filter", Method: http.MethodGet, Query: map[string]string{"status": "retained", "sort": "ratio"},
	})
	if !strings.Contains(string(res.Body), `"success":true`) {
		t.Fatalf("合法 page_filter 应成功: %s", string(res.Body))
	}
	// /refresh 动作按最新快照重算并返回摘要。
	res = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/refresh", Method: http.MethodPost})
	if !strings.Contains(string(res.Body), `"success":true`) {
		t.Fatalf("/refresh 失败: %s", string(res.Body))
	}
}

func TestErrorsAreReportedGracefully(t *testing.T) {
	host := stateFixtureHost()
	host.listUserErr = errors.New("site:userdata:read 未授权")
	p := newTestPlugin(host)
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Reason: pluginsdk.InitReasonStartup}); err != nil {
		t.Fatalf("用户统计读取失败不应使 Init 失败: %v", err)
	}
	state, err := p.buildState(context.Background())
	if err != nil {
		t.Fatalf("buildState 不应因用户统计失败返回错误: %v", err)
	}
	if state.Error == "" || !strings.Contains(state.Error, "未授权") {
		t.Fatalf("state.Error 应包含读取错误: %q", state.Error)
	}
	// 站点仍应列出，但全部无快照/无法判断。
	if state.Summary.All != 4 || state.Summary.Unknown != 4 || state.Summary.Stale != 4 {
		t.Fatalf("用户统计失败时应全部显示无法判断/陈旧: %+v", state.Summary)
	}
	if !strings.Contains(collectPageJSON(t, state.Page), "页面") && !strings.Contains(collectPageJSON(t, state.Page), "HDU") {
		t.Fatal("用户统计失败时仍应渲染站点列表")
	}

	host2 := stateFixtureHost()
	host2.listSitesErr = errors.New("site:read 未授权")
	p2 := newTestPlugin(host2)
	if _, err := p2.initWithHost(context.Background(), host2, pluginsdk.InitRequest{Reason: pluginsdk.InitReasonStartup}); err != nil {
		t.Fatalf("ListSites 失败不应使 Init 失败: %v", err)
	}
	state, err = p2.buildState(context.Background())
	if err != nil {
		t.Fatalf("buildState: %v", err)
	}
	if state.Error == "" || state.Summary.All != 0 {
		t.Fatalf("ListSites 失败应带 error 且无站点: %+v", state)
	}
	if !strings.Contains(collectPageJSON(t, state.Page), "当前筛选没有站点") {
		t.Fatal("ListSites 失败时页面应显示空状态")
	}
}

func TestHealthAndUnknownAction(t *testing.T) {
	host := stateFixtureHost()
	p := newTestPlugin(host)
	res := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/ping", Method: http.MethodGet})
	if !strings.Contains(string(res.Body), `"pong":true`) {
		t.Fatalf("ping 失败: %s", string(res.Body))
	}
	res = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/nope", Method: http.MethodGet})
	if !strings.Contains(string(res.Body), `"success":false`) || !strings.Contains(string(res.Body), "未知操作") {
		t.Fatalf("未知动作应失败: %s", string(res.Body))
	}
	if _, err := p.UISchema(context.Background()); err != nil {
		t.Fatalf("UISchema: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://plugin.local/nope", nil)
	rec := httptest.NewRecorder()
	p.ServeProxyHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未知代理路径应 404，got=%d", rec.Code)
	}
}

func TestBulkOpenMarkupAndIframeContract(t *testing.T) {
	unretained, all := bulkOpenPayload([]RowView{
		{SiteName: "A", SiteURL: "https://a.example", Retained: boolPtr(true)},
		{SiteName: "B", SiteURL: "https://b.example", Retained: boolPtr(false)},
		{SiteName: "C", SiteURL: "https://c.example", Retained: nil},
		{SiteName: "D", SiteURL: "https://a.example", Retained: boolPtr(false)}, // 去重
		{SiteName: "E", SiteURL: "", Retained: nil},
	})
	if strings.Join(all, ",") != "https://a.example,https://b.example,https://c.example" {
		t.Fatalf("all URLs=%v", all)
	}
	// 上游仅对“未保号行”的 URL 去重；同一 URL 若另有已保号行，仍会出现在未保号列表。
	if strings.Join(unretained, ",") != "https://b.example,https://c.example,https://a.example" {
		t.Fatalf("unretained URLs=%v", unretained)
	}
	iframe := buildBulkOpenButtons([]RowView{
		{SiteName: "A", SiteURL: "https://a.example", Retained: boolPtr(true)},
		{SiteName: "B", SiteURL: "https://b.example", Retained: boolPtr(false)},
	})
	props := iframe["props"].(map[string]any)
	markup := props["srcdoc"].(string)
	if strings.Contains(markup, "{{") || strings.Contains(markup, "}}") {
		t.Fatal("srcdoc 不应残留 Python 双花括号")
	}
	for _, marker := range []string{
		"打开未保号站点(1)", "打开所有站点(2)", "height:64px",
		"function applyTokens(tokens){", "type: 'ptd-open-urls'", "function(){",
		"color-mix(in srgb", "ptd-theme",
	} {
		if !strings.Contains(markup, marker) {
			t.Fatalf("批量打开 iframe 缺少 %q", marker)
		}
	}
	if props["title"] != "批量打开 PT 站点" {
		t.Fatalf("iframe title=%v", props["title"])
	}
	style := props["style"].(map[string]any)
	if style["height"] != "64px" || style["display"] != "block" || style["width"] != "100%" {
		t.Fatalf("iframe 样式异常: %v", style)
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
