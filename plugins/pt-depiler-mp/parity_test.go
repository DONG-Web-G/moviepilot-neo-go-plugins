package main

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 说明：本文件是第二轮查漏（task-41）新增的差分/边界测试，期望值均按上游
// zyt0339/MoviePilot-Plugins plugins.v2/ptdepilermp v1.38.18 与 MoviePilot V3
// app/foundation/size.py 的 Python 行为核对（见 README「测试」）。

func TestCompactSizeMatchesPythonRoundToEven(t *testing.T) {
	cases := []struct {
		size float64
		want string
	}{
		// 小于 1024 与阈值边界（V2/V3 str_filesize 行为）
		{0, "0.0B"},
		{1, "1.0B"},
		{500, "500.0B"},
		{1023, "1023.0B"},
		{1023.5, "1.0K"},
		{1024, "1.0K"},
		{1025, "1.0K"},
		{1048575, "1024.0K"},
		{1048576, "1.0M"},
		{1073741824, "1.0G"},
		{1099511627776, "1.0T"},
		// Python round 银行家舍入：1152B/1024=1.125 → 1.12K（math.Round 会得到 1.13K）
		{1152, "1.12K"},
		{1664, "1.62K"},
		{2176, "2.12K"},
		{1207959552, "1.12G"},
		{134217728, "128.0M"},
		// 常见规则/快照容量
		{50_000_000_000, "46.57G"},
		{500_000_000_000, "465.66G"},
		{999005269880995.9, "908.59T"},
		{1e15, "909.49T"},
		{9007199254740992, "8192.0T"},
		{1.5, "1.5B"},
		{1.5 * 1024 * 1024 * 1024 * 1024, "1.5T"},
		// V3 format_compact_size 入口：str(float) 科学计数法/负数不进入阈值换算，原样追加 B
		{1e16, "1e+16B"},
		{9.223372036854776e18, "9.223372036854776e+18B"},
		{-1024, "-1024.0B"},
		{1e-5, "1e-05B"},
		{0.0001, "0.0001B"},
	}
	for _, tc := range cases {
		if got := formatCompactSize(tc.size); got != tc.want {
			t.Errorf("formatCompactSize(%v)=%q want %q", tc.size, got, tc.want)
		}
	}
	if got := formatCompactSize(math.NaN()); got != "nanB" {
		t.Errorf("formatCompactSize(NaN)=%q want nanB", got)
	}
	if got := formatCompactSize(math.Inf(1)); got != "infB" {
		t.Errorf("formatCompactSize(+Inf)=%q want infB", got)
	}
	if got := formatCompactSize(math.Inf(-1)); got != "-infB" {
		t.Errorf("formatCompactSize(-Inf)=%q want -infB", got)
	}
}

func TestNumberFormatMatchesPythonDecimalFormat(t *testing.T) {
	cases := []struct {
		value float64
		want  string
	}{
		{0, "0.00"},
		{math.Copysign(0, -1), "-0.00"},
		{0.125, "0.12"},
		{1.125, "1.12"},
		{2.675, "2.67"},
		{1.005, "1.00"},
		{1.195, "1.20"},
		{1234.5, "1,234.50"},
		{-1234.5, "-1,234.50"},
		{1234567.891, "1,234,567.89"},
		{1e15, "1,000,000,000,000,000.00"},
		{0.005, "0.01"},
		{0.015, "0.01"},
		{2.5, "2.50"},
		{999999.995, "999,999.99"},
		{1000000.005, "1,000,000.01"},
		{1e20, "100,000,000,000,000,000,000.00"},
		{math.Inf(1), "inf"},
		{math.Inf(-1), "-inf"},
		{math.NaN(), "nan"},
	}
	for _, tc := range cases {
		if got := formatNumberValue(tc.value); got != tc.want {
			t.Errorf("formatNumberValue(%v)=%q want %q", tc.value, got, tc.want)
		}
	}
}

func TestParseSizeUsesUpstreamRegexForStrings(t *testing.T) {
	// rules.py parse_size：数值类型直接 float；字符串只按正则 [\d.]+ + 可选单位。
	valid := map[string]float64{
		"500":        500,
		"500GB":      500_000_000_000,
		" 1.5 GiB ":  1.5 * 1024 * 1024 * 1024,
		"+0.5MB":     500_000,
		"2TiB":       2 * 1024 * 1024 * 1024 * 1024,
		"0":          0,
		" 1.5 TiB ":  1.5 * 1024 * 1024 * 1024 * 1024,
		"100pb":      100 * 1000 * 1000 * 1000 * 1000 * 1000,
		"1024KiB":    1024 * 1024,
		"1000000000": 1_000_000_000,
	}
	for raw, want := range valid {
		got, ok := parseSizeValue(raw)
		if !ok || got != want {
			t.Errorf("parseSizeValue(%q)=%v,%v want %v", raw, got, ok, want)
		}
	}
	invalid := []any{
		"1e3",      // 科学计数法：上游正则不接受
		"NaN",      // 上游正则不接受
		"Inf",      // 上游正则不接受
		"1,234",    // 千分位：上游不接受
		"abc",      // 非法
		"",         // 空
		"1.2.3GB",  // 非法
		"100GBx",   // 非法后缀
		true,       // bool 不按数值处理
		false,      // bool 不按数值处理
		nil,        // 缺值
		[]any{1.0}, // 非数值
	}
	for _, raw := range invalid {
		if got, ok := parseSizeValue(raw); ok {
			t.Errorf("parseSizeValue(%#v)=%v,true want 不解析", raw, got)
		}
	}
	if n, ok := parseSizeValue(float64(1234)); !ok || n != 1234 {
		t.Errorf("数值类型应直接取 float，got=%v,%v", n, ok)
	}
	if got := formatSizeValue("1e3"); got != "数据不足" {
		t.Errorf("formatSizeValue(1e3)=%q want 数据不足", got)
	}
	if got := formatSizeValue("500GB"); got != "465.66G" {
		t.Errorf("formatSizeValue(500GB)=%q want 465.66G", got)
	}
}

func TestDurationSecondsOnlyNumericTypesOrISODurations(t *testing.T) {
	// rules.py _seconds_from_duration：只有数值类型（非 bool）按秒；字符串必须是 ISO 周期。
	for _, raw := range []any{"123", "P20H", "P2D7H33M20S", "abc", true, nil} {
		if got, ok := durationSeconds(raw); ok {
			t.Errorf("durationSeconds(%#v)=%v,true want unknown", raw, got)
		}
	}
	if got, ok := durationSeconds(float64(86400)); !ok || got != 86400 {
		t.Errorf("durationSeconds(86400)=%v,%v", got, ok)
	}
	if got, ok := durationSeconds(int(3600)); !ok || got != 3600 {
		t.Errorf("durationSeconds(3600)=%v,%v", got, ok)
	}
	if got, ok := durationSeconds("P1D"); !ok || got != 86400 {
		t.Errorf("durationSeconds(P1D)=%v,%v", got, ok)
	}
	if got, ok := durationSeconds("P1M"); !ok || got != 31*86400 {
		t.Errorf("durationSeconds(P1M)=%v,%v want 31 天", got, ok)
	}

	now := fixedNow()
	user := &User{Fields: map[string]any{"seeding_time": 90000.0}}
	req := evaluateRequirement(user, RuleLevel{"seedingTime": "123"}, now)
	if req.Status != "unknown" || !containsString(req.Unknown, "seedingTime") || len(req.Gaps) != 0 {
		t.Errorf("字符串 \"123\" 作为 seedingTime 应为 unknown（上游只认数值类型），got=%+v", req)
	}
	for _, requirement := range []RuleLevel{
		{"seedingTime": float64(86400)},
		{"seedingTime": "P1D"},
	} {
		if req := evaluateRequirement(user, requirement, now); req.Status != "met" {
			t.Errorf("%v 应满足 90000s，got=%+v", requirement, req)
		}
	}
	req = evaluateRequirement(user, RuleLevel{"seedingTime": 90001}, now)
	if req.Status != "unmet" {
		t.Errorf("90000 < 90001 应 unmet，got=%+v", req)
	}
	if gap, _ := valueFloat(req.Gaps["seedingTime"]); gap != 1 {
		t.Errorf("seedingTime gap 应为 1，got=%v", req.Gaps["seedingTime"])
	}
}

func TestTruthyAnyFollowsPythonFalsy(t *testing.T) {
	cases := []struct {
		value any
		want  bool
	}{
		{nil, false},
		{false, false},
		{true, true},
		{0.0, false},
		{1.0, true},
		{"", false},
		{"  ", true}, // Python 非空字符串（含纯空白）恒为真
		{"0", true},
		{"false", true},
		{json.Number("0"), false},
		{json.Number("1"), true},
		{[]any{}, false},
		{[]any{1}, true},
		{map[string]any{}, false},
		{map[string]any{"a": 1}, true},
	}
	for _, tc := range cases {
		if got := truthyAny(tc.value); got != tc.want {
			t.Errorf("truthyAny(%#v)=%v want %v", tc.value, got, tc.want)
		}
	}
	// 空数组 isKept 不应被当作“保号等级”（Python 空列表 falsy）。
	rule := mustRule(t, "emptykept.json", `{"name":"emptykept","levels":[
		{"id":1,"name":"User"},{"id":2,"name":"Power User","isKept":[]}]}`)
	if kept := minRetentionLevel(rule); kept != nil {
		t.Fatalf("空数组 isKept 不应视为保号等级，got=%v", kept)
	}
}

func TestOverrideDisplayUsesOriginalRuleAndEvaluationUsesEffective(t *testing.T) {
	dir := t.TempDir()
	body := `{
	  "name": "OverrideSite",
	  "levels": [
	    {"id": 1, "name": "User"},
	    {"id": 2, "name": "Power User", "isKept": true, "interval": "P4W", "ratio": 5, "uploaded": "1TB"},
	    {"id": 3, "name": "Elite User"}
	  ],
	  "levelRequirementOverrides": [
	    {"joinBefore": "2024-07-01", "removeFields": ["isKept"]},
	    {"joinBefore": "2025-01-01", "removeFields": ["interval", "uploaded"]}
	  ]
	}`
	if err := os.WriteFile(filepath.Join(dir, "OverrideSite.json"), []byte(body), 0o644); err != nil {
		t.Fatalf("write overlay rule: %v", err)
	}
	repo := NewRuleRepository(dir)
	host := newFakeHost()
	host.sites = []pluginsdk.SiteSummary{siteSummary(1, "OverrideSite", "override.example", true)}
	host.userData = &pluginsdk.SiteUserDataResponse{
		Ready: true,
		Items: []pluginsdk.SiteUserDataItem{
			userItem(1, "OverrideSite", "Power User", "2024-06-01 00:00:00", 10_000_000_000, 1_000_000_000, 6.0, 0, 0, 0, 0, "2026-12-30", "10:00:00"),
		},
	}
	rows, _, err := collectRows(context.Background(), host, repo, nil, fixedNow())
	if err != nil {
		t.Fatalf("collectRows: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows=%d want 1", len(rows))
	}
	row := rows[0]
	if row.RuleID != "OverrideSite" || row.Rule == nil {
		t.Fatalf("行应携带匹配到的原始规则: %+v", row)
	}
	// 上游 __init__.py:385 rows 里的 rule 是 match() 返回的原始规则（override 之前）。
	if _, ok := row.Rule.Levels[1]["isKept"]; !ok {
		t.Fatal("展示用 row.Rule 应保留原始 isKept（apply override 之前）")
	}
	if _, ok := row.Rule.Levels[1]["uploaded"]; !ok {
		t.Fatal("展示用 row.Rule 应保留原始 uploaded（apply override 之前）")
	}
	// evaluate_site 内部 resolve_rule 的 effective 规则只影响判定。
	if row.Result.Rule == nil {
		t.Fatal("Result.Rule 应为 effective 规则")
	}
	for _, field := range []string{"isKept", "interval", "uploaded"} {
		if _, ok := row.Result.Rule.Levels[1][field]; ok {
			t.Fatalf("effective 规则不应保留 %s（override 已删除）", field)
		}
	}
	// 当前等级不满足 effective 的保号等级（isKept 被删）→ 未保号。
	if row.Result.Retained == nil || *row.Result.Retained {
		t.Fatalf("effective 规则无 isKept 时 retained 应为 false，got=%v", row.Result.Retained)
	}

	view := rowViewFor(row, fixedNow())
	if view.StatusKey != "unretained" {
		t.Fatalf("状态应为未保号，got=%s", view.StatusKey)
	}
	// _retention_level / _level_panel 用原始规则：保号等级与门槛仍按原始规则展示。
	if view.RetainedName != "Power User" {
		t.Fatalf("保号等级应来自原始规则 Power User，got=%q", view.RetainedName)
	}
	if len(view.Levels) != 3 || !view.Levels[1].IsRetention {
		t.Fatalf("原始规则等级展示异常: %+v", view.Levels)
	}
	wantParts := []string{"上传 931.32G", "注册时长 4周", "分享率 5.00"}
	for _, part := range wantParts {
		if !strings.Contains(view.Levels[1].RequirementText, part) {
			t.Fatalf("原始规则门槛应含 %q，got=%q", part, view.Levels[1].RequirementText)
		}
	}
	if strings.Contains(view.Levels[1].RequirementText, "上传 无要求") || strings.Contains(view.Levels[1].RequirementText, "注册时长 无") {
		t.Fatalf("展示不应使用 effective 规则（override 已删除 uploaded/interval）: %q", view.Levels[1].RequirementText)
	}
	// 总结按原始保号等级 evaluate_requirement：1TB 要求未满足。
	if !strings.Contains(view.Summary, "目标：") || !strings.Contains(view.Summary, "上传 922.01G") {
		t.Fatalf("总结应基于原始保号等级缺口，got=%q", view.Summary)
	}
	// 当前数据着色按原始保号等级：上传未满足 → warning。
	classes := map[string]string{}
	for _, metric := range view.CurrentMetrics {
		classes[metric.Label] = metric.Class
	}
	if classes["上传"] != "text-warning" {
		t.Fatalf("上传应按原始保号等级标 warning，got=%q", classes["上传"])
	}
	if classes["注册时长"] != "text-success" || classes["分享率"] != "text-success" {
		t.Fatalf("注册时长/分享率已满足应为 success，got=%v", classes)
	}
}

func TestRuleOverrideTimezoneAlignment(t *testing.T) {
	// 用 +09 进程时区验证：不带时区的一方按另一方时区解释（rules.py:437-441）。
	origLocal := time.Local
	time.Local = time.FixedZone("UTC+9", 9*3600)
	defer func() { time.Local = origLocal }()

	rule := mustRule(t, "tz.json", `{
	  "name":"tz",
	  "levels":[{"id":1,"name":"User","uploaded":"1TB","ratio":2}],
	  "levelRequirementOverrides":[
	    {"joinBefore":"2025-01-01T00:00:00+05:00","removeFields":["uploaded"]},
	    {"joinBefore":"2025-01-01","removeFields":["ratio"]}
	  ]
	}`)
	// join_at 无时区（+09 进程 → 01:00+09 = 前一天 16:00Z）；按 joinBefore 的 +05 解释为 01:00+05
	// 晚于 00:00+05 → 不应应用第一条 override（本地 +09 直接比较会误判为 16:00Z < 19:00Z）。
	kept := rule.RuleForUser("2025-01-01 01:00:00")
	if _, ok := kept.Levels[0]["uploaded"]; !ok {
		t.Fatal("naive join_at 应按 joinBefore 的 +05 时区解释，不应应用 override")
	}
	if _, ok := kept.Levels[0]["ratio"]; !ok {
		t.Fatal("naive join_at 晚于 naive joinBefore（同按 +09 解释）时不应应用 override")
	}
	// 无时区 join_at 23:00+05 早于 00:00+05 → 应用第一条。
	removed := rule.RuleForUser("2024-12-31 23:00:00")
	if _, ok := removed.Levels[0]["uploaded"]; ok {
		t.Fatal("naive join_at 23:00+05 应早于 00:00+05 并应用 override")
	}
	if _, ok := removed.Levels[0]["ratio"]; ok {
		t.Fatal("naive join_at 早于 naive joinBefore 时应应用 override")
	}
	// 带 +08 时区的 join_at：与 +05 的 joinBefore 按绝对时间比较（15:00Z < 19:00Z → 应用）；
	// 与 naive joinBefore 按 join_at 的 +08 解释（15:00Z < 16:00Z → 应用）。
	removed = rule.RuleForUser("2024-12-31T23:00:00+08:00")
	if _, ok := removed.Levels[0]["uploaded"]; ok {
		t.Fatal("aware join_at 应按绝对时间比较并应用 override")
	}
	if _, ok := removed.Levels[0]["ratio"]; ok {
		t.Fatal("naive joinBefore 应按 join_at 的 +08 时区解释并应用 override")
	}
	// join_at 恰好等于 naive joinBefore 按 +08 解释的时刻（2025-01-01T00:00:00+08:00 = 16:00Z）：
	// 相等不应用第二条（若误按 +09 解释会得到 15:00Z 而错误应用）。
	equal := rule.RuleForUser("2025-01-01T00:00:00+08:00")
	if _, ok := equal.Levels[0]["ratio"]; !ok {
		t.Fatal("join_at 等于 naive joinBefore（+08）时不应应用 override")
	}
}

func TestCollectRowsPicksLatestSnapshotPerSiteAndName(t *testing.T) {
	host := newFakeHost()
	host.sites = []pluginsdk.SiteSummary{
		siteSummary(10, "ByName", "byname.example", true),
		siteSummary(20, "ById", "byid.example", true),
	}
	item := func(siteID int64, name, level, day string) pluginsdk.SiteUserDataItem {
		return pluginsdk.SiteUserDataItem{
			SiteID: siteID, Name: name, UserLevel: level, Ratio: 1.0,
			UpdatedDay: day, UpdatedTime: "10:00:00",
		}
	}
	host.userData = &pluginsdk.SiteUserDataResponse{
		Ready: true,
		Items: []pluginsdk.SiteUserDataItem{
			// 名称兜底：同名多行时按 updated_day/time 取最新（上游 __init__.py:352-370）。
			item(1, "ByName", "User", "2026-12-29"),
			item(2, "ByName", "Elite User", "2026-12-30"),
			// site_id 命中：同一 site_id 多行时同样取最新。
			item(20, "ById", "User", "2026-12-29"),
			item(20, "ById", "Power User", "2026-12-30"),
		},
	}
	rows, _, err := collectRows(context.Background(), host, NewRuleRepository(""), nil, fixedNow())
	if err != nil {
		t.Fatalf("collectRows: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows=%d want 2", len(rows))
	}
	bySite := map[int64]SiteRow{}
	for _, row := range rows {
		bySite[row.SiteID] = row
	}
	if got := bySite[10].User.UserLevel; got != "Elite User" {
		t.Fatalf("名称兜底应取 updated_day 最新的快照，got=%q", got)
	}
	if got := bySite[20].User.UserLevel; got != "Power User" {
		t.Fatalf("site_id 命中应取 updated_day 最新的快照，got=%q", got)
	}
}

func TestGapTextOtherConditionsOrder(t *testing.T) {
	now := fixedNow()
	user := &User{Fields: map[string]any{
		"true_upload":   100.0,
		"true_download": 1000.0,
		"true_ratio":    0.1,
		"upload":        100.0,
		"download":      1000.0,
		"seeding_size":  0.0,
	}}
	requirement := RuleLevel{
		"trueDownloaded": "1GB",
		"trueUploaded":   "1GB",
		"trueRatio":      1.5,
	}
	req := evaluateRequirement(user, requirement, now)
	if req.Status != "unmet" {
		t.Fatalf("应 unmet，got=%+v", req)
	}
	text := gapText(&requirement, &req)
	// 上游 _gap_text 的 other 按 gaps 插入顺序：trueDownloaded、trueUploaded、trueRatio，
	// 再是 unknown。
	if !strings.Contains(text, "其他条件 trueDownloaded、trueUploaded、trueRatio") {
		t.Fatalf("other 条件顺序应与上游一致，got=%q", text)
	}
}

func TestRetainedStaleOverlapInSummaryAndFilters(t *testing.T) {
	views := []RowView{
		{SiteName: "StaleRetained", Retained: boolPtr(true), Stale: true, CurrentUpload: "1", CurrentRatio: "1"},
		{SiteName: "FreshUnretained", Retained: boolPtr(false), Stale: false, CurrentUpload: "2", CurrentRatio: "2"},
	}
	summary := summarize(views)
	if summary.All != 2 || summary.Retained != 1 || summary.Unretained != 1 || summary.Unknown != 1 || summary.Stale != 1 {
		t.Fatalf("摘要口径异常（unknown 含 stale、陈旧行可重复计数）: %+v", summary)
	}
	names := func(items []RowView) string {
		out := make([]string, 0, len(items))
		for _, item := range items {
			out = append(out, item.SiteName)
		}
		return strings.Join(out, ",")
	}
	if got := names(filterViews(views, "retained")); got != "StaleRetained" {
		t.Fatalf("retained 筛选=%q", got)
	}
	if got := names(filterViews(views, "unknown")); got != "StaleRetained" {
		t.Fatalf("unknown 筛选应含陈旧行=%q", got)
	}
	if got := names(filterViews(views, "unretained")); got != "FreshUnretained" {
		t.Fatalf("unretained 筛选=%q", got)
	}
}

func TestAPIQueryDefaultsMatchUpstream(t *testing.T) {
	host := stateFixtureHost()
	p := newTestPlugin(host)
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Reason: pluginsdk.InitReasonStartup}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	kv := func(key string) string {
		v, _ := host.kvValue(key)
		return v
	}
	// HandleAction /page_filter：缺省/空值 → all + retention（上游 set_page_filter 默认参数）。
	for _, query := range []map[string]string{nil, {"status": "", "sort": ""}} {
		res := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/page_filter", Method: http.MethodGet, Query: query})
		if !strings.Contains(string(res.Body), `"success":true`) {
			t.Fatalf("/page_filter 缺省参数应成功: %s", string(res.Body))
		}
		if got := kv(kvPageFilter); got != filterAll {
			t.Fatalf("/page_filter 缺省 status 应写 all，got=%q", got)
		}
		if got := kv(kvPageSort); got != sortRetention {
			t.Fatalf("/page_filter 缺省 sort 应写 retention，got=%q", got)
		}
	}
	// 非法 status 仍失败；非法 sort 回退 retention。
	res := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/page_filter", Method: http.MethodGet, Query: map[string]string{"status": "bad"}})
	if !strings.Contains(string(res.Body), `"success":false`) || !strings.Contains(string(res.Body), "不支持的筛选状态") {
		t.Fatalf("非法 status 应失败: %s", string(res.Body))
	}
	res = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/page_filter", Method: http.MethodGet, Query: map[string]string{"status": "retained", "sort": "bad"}})
	if !strings.Contains(string(res.Body), `"success":true`) {
		t.Fatalf("非法 sort 应回退 retention: %s", string(res.Body))
	}
	if got := kv(kvPageFilter); got != "retained" || kv(kvPageSort) != sortRetention {
		t.Fatalf("筛选/排序写入异常: %q %q", kv(kvPageFilter), kv(kvPageSort))
	}
	// HandleAction /page_sort：缺省/空值 → retention + all。
	for _, query := range []map[string]string{nil, {"sort": "", "status": ""}} {
		res = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/page_sort", Method: http.MethodGet, Query: query})
		if !strings.Contains(string(res.Body), `"success":true`) {
			t.Fatalf("/page_sort 缺省参数应成功: %s", string(res.Body))
		}
		if got := kv(kvPageSort); got != sortRetention {
			t.Fatalf("/page_sort 缺省 sort 应写 retention，got=%q", got)
		}
		if got := kv(kvPageFilter); got != filterAll {
			t.Fatalf("/page_sort 缺省 status 应写 all，got=%q", got)
		}
	}
	// 非法 sort 失败；非法/缺省 status 回退 all。
	res = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/page_sort", Method: http.MethodGet, Query: map[string]string{"sort": "bad"}})
	if !strings.Contains(string(res.Body), `"success":false`) || !strings.Contains(string(res.Body), "不支持的排序方式") {
		t.Fatalf("非法 sort 应失败: %s", string(res.Body))
	}
	for _, query := range []map[string]string{{"sort": "upload", "status": "bad"}, {"sort": "upload"}} {
		res = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/page_sort", Method: http.MethodGet, Query: query})
		if !strings.Contains(string(res.Body), `"success":true`) {
			t.Fatalf("/page_sort 应成功: %s", string(res.Body))
		}
		if got := kv(kvPageFilter); got != filterAll {
			t.Fatalf("非法/缺省 status 应回退 all，got=%q", got)
		}
		if got := kv(kvPageSort); got != "upload" {
			t.Fatalf("sort 应写入 upload，got=%q", got)
		}
	}

	// Proxy 路径同样支持缺省/空值。
	proxy := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://plugin.local"+target, nil)
		rec := httptest.NewRecorder()
		p.ServeProxyHTTP(rec, req)
		return rec
	}
	for _, target := range []string{"/page_filter", "/page_filter?status=&sort=", "/page_sort", "/page_sort?sort=&status="} {
		rec := proxy(target)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"success":true`) {
			t.Fatalf("proxy %s 缺省参数应成功: code=%d body=%s", target, rec.Code, rec.Body.String())
		}
	}
	if got := kv(kvPageFilter); got != filterAll {
		t.Fatalf("proxy page_sort 缺省 status 应写 all，got=%q", got)
	}
	if got := kv(kvPageSort); got != sortRetention {
		t.Fatalf("proxy page_sort 缺省 sort 应写 retention，got=%q", got)
	}
	if rec := proxy("/page_filter?status=bad"); rec.Code != http.StatusBadRequest {
		t.Fatalf("proxy 非法 status 应 400，got=%d", rec.Code)
	}
	if rec := proxy("/page_sort?sort=bad"); rec.Code != http.StatusBadRequest {
		t.Fatalf("proxy 非法 sort 应 400，got=%d", rec.Code)
	}
}

func TestUISchemaDonorHelpDoesNotClaimPublicFiltered(t *testing.T) {
	p := NewPlugin()
	schema := p.buildUISchema()
	if schema == nil || len(schema.Tabs) == 0 {
		t.Fatal("UISchema 为空")
	}
	var donorHelp, notes string
	for _, tab := range schema.Tabs {
		for _, section := range tab.Sections {
			notes += section.Description + "\n"
			for _, field := range section.Fields {
				if field.Key == "donor_sites" {
					donorHelp = field.Help
				}
			}
		}
	}
	if donorHelp == "" {
		t.Fatal("UISchema 缺少 donor_sites 字段说明")
	}
	// 插件保留公开站点（与上游 list_active 一致）；说明不得声称公开站点被过滤。
	if strings.Contains(donorHelp, "公开站点不会") || strings.Contains(donorHelp, "禁用/公开") {
		t.Fatalf("donor_sites 说明与实际行为不符: %q", donorHelp)
	}
	if !strings.Contains(donorHelp, "含公开站点") || !strings.Contains(donorHelp, "启用站点") {
		t.Fatalf("donor_sites 说明应准确描述选项来源: %q", donorHelp)
	}
	// 两条 VAlert 文案应与 get_form 一致。
	form := buildFormTree(nil)
	formJSON, _ := json.Marshal(form)
	if !strings.Contains(notes, "立即重算和 cron 只读取 MoviePilot 已保存的站点快照并重新计算保号结果，不会连接 PT 站点；cron 留空时不创建定时任务。") {
		t.Fatalf("UISchema 缺少第一条提示文案: %s", notes)
	}
	if !strings.Contains(string(formJSON), "等级配置来自插件 site_rules 目录。上方可从全部启用站点中选择当前拥有黄星或捐赠者身份的站点；黄星失效后请及时取消。修改规则后请执行一次立即重算或重新加载插件。") {
		t.Fatal("get_form 第二条提示文案缺失")
	}
	if !strings.Contains(notes, "等级配置来自插件 site_rules 目录。") {
		t.Fatalf("UISchema 缺少第二条提示文案: %s", notes)
	}
}

func TestEmbeddedRuleCorpusMetrics(t *testing.T) {
	// 锁定与上游逐字节一致的规则语料规模（258 文件 / 624,799 字节 / 2,457 等级 / 44 失效 / 142 含 isKept）。
	entries, err := embeddedRules.ReadDir("site_rules")
	if err != nil {
		t.Fatalf("read embedded site_rules: %v", err)
	}
	files, totalBytes := 0, 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			t.Fatalf("stat %s: %v", entry.Name(), err)
		}
		files++
		totalBytes += int(info.Size())
	}
	if files != 258 || totalBytes != 624799 {
		t.Fatalf("嵌入规则文件数/字节数 = %d/%d want 258/602429", files, totalBytes)
	}
	repo := NewRuleRepository("")
	rules := repo.Rules()
	if len(rules) != 258 {
		t.Fatalf("规则数=%d want 258", len(rules))
	}
	if errs := repo.LoadErrors(); len(errs) != 0 {
		t.Fatalf("内置规则不应加载失败: %v", errs)
	}
	dead, withKept, levels := 0, 0, 0
	for _, rule := range rules {
		if rule.IsDead {
			dead++
		}
		levels += len(rule.Levels)
		for _, level := range rule.Levels {
			if levelIsKept(level) {
				withKept++
				break
			}
		}
	}
	if dead != 44 || withKept != 142 || levels != 2457 {
		t.Fatalf("规则语料统计 dead=%d withKept=%d levels=%d want 44/142/2457", dead, withKept, levels)
	}
}

func TestRuleFileStemTrimmedAndNameCaseInsensitive(t *testing.T) {
	// 上游 rules.py:387 对 path.stem 做 strip()；文件名首尾空白不影响 name 校验。
	rule, err := parseRuleFile(" DemoSite .json", []byte(`{"name":"DemoSite","levels":[{"id":1,"name":"User"}]}`))
	if err != nil {
		t.Fatalf("文件名首尾空白应被 strip: %v", err)
	}
	if rule.Name != "DemoSite" {
		t.Fatalf("rule.Name=%q want DemoSite", rule.Name)
	}
	if _, err := parseRuleFile("hdu.json", []byte(`{"name":"HDU","levels":[{"id":1,"name":"User"}]}`)); err != nil {
		t.Fatalf("规则 name 与文件名应忽略大小写一致: %v", err)
	}
	if _, err := parseRuleFile("HDU.json", []byte(`{"name":"Other","levels":[{"id":1,"name":"User"}]}`)); err == nil {
		t.Fatal("规则 name 与文件名不一致应加载失败")
	}
}

func TestDashboardEndpointDoesNotConsumePageState(t *testing.T) {
	host := stateFixtureHost()
	p := newTestPlugin(host)
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonStartup,
		Config: map[string]any{"donor_sites": []any{"DonorSite"}},
	}); err != nil {
		t.Fatalf("Init: %v", err)
	}
	// 模拟页面点击后待消费的筛选/排序状态。
	host.kv[kvPageFilter] = "unretained"
	host.kv[kvPageSort] = "join_at"

	req := httptest.NewRequest(http.MethodGet, "http://plugin.local/dashboard", nil)
	rec := httptest.NewRecorder()
	p.ServeProxyHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/dashboard 应 200，got=%d body=%s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Success bool             `json:"success"`
		Data    DashboardPayload `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("dashboard JSON: %v body=%s", err, rec.Body.String())
	}
	if !envelope.Success || len(envelope.Data.Rows) != 4 || envelope.Data.Summary.All != 4 {
		t.Fatalf("/dashboard 数据异常: %+v", envelope.Data)
	}
	// 与上游 get_dashboard 一致：行按 retention 排序（已保号在前），且不读取/消费页面筛选状态。
	for i := 0; i < 2; i++ {
		if envelope.Data.Rows[i].StatusKey != "retained" {
			t.Fatalf("第 %d 行应为已保号（retention 排序），got=%s", i, envelope.Data.Rows[i].StatusKey)
		}
	}
	for i := 2; i < len(envelope.Data.Rows); i++ {
		if envelope.Data.Rows[i].StatusKey == "retained" {
			t.Fatalf("第 %d 行不应为已保号（retention 排序），got=%s", i, envelope.Data.Rows[i].StatusKey)
		}
	}
	if v, ok := host.kvValue(kvPageFilter); !ok || v != "unretained" {
		t.Fatalf("/dashboard 不应消费 page_filter，got=%q ok=%v", v, ok)
	}
	if v, ok := host.kvValue(kvPageSort); !ok || v != "join_at" {
		t.Fatalf("/dashboard 不应消费 page_sort，got=%q ok=%v", v, ok)
	}
	// 页面 /state 仍照常消费一次；这也是上游 get_page 的唯一消费点。
	res := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/state", Method: http.MethodGet})
	var stateEnvelope struct {
		Success bool         `json:"success"`
		Data    StatePayload `json:"data"`
	}
	if err := json.Unmarshal(res.Body, &stateEnvelope); err != nil {
		t.Fatalf("state JSON: %v body=%s", err, string(res.Body))
	}
	if !stateEnvelope.Success || stateEnvelope.Data.Filter != "unretained" || stateEnvelope.Data.Sort != "join_at" {
		t.Fatalf("/state 应消费页面筛选/排序: %+v", stateEnvelope.Data)
	}
	if _, ok := host.kvValue(kvPageFilter); ok {
		t.Fatal("/state 读取后应删除 page_filter KV")
	}
	if _, ok := host.kvValue(kvPageSort); ok {
		t.Fatal("/state 读取后应删除 page_sort KV")
	}

	// HandleAction /dashboard 同样可用且返回全部站点。
	host.kv[kvPageFilter] = "retained"
	res = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/dashboard", Method: http.MethodGet})
	if !strings.Contains(string(res.Body), `"success":true`) || !strings.Contains(string(res.Body), `"rows"`) {
		t.Fatalf("HandleAction /dashboard 异常: %s", string(res.Body))
	}
	if v, ok := host.kvValue(kvPageFilter); !ok || v != "retained" {
		t.Fatalf("HandleAction /dashboard 不应消费 page_filter，got=%q ok=%v", v, ok)
	}
}
