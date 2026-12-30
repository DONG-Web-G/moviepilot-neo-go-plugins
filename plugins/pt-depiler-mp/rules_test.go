package main

import (
	"strings"
	"testing"
	"time"
)

func mustRule(t *testing.T, filename, body string) *Rule {
	t.Helper()
	rule, err := parseRuleFile(filename, []byte(body))
	if err != nil {
		t.Fatalf("parseRuleFile(%s) failed: %v", filename, err)
	}
	return rule
}

func TestRuleRepositoryLoadsUpstreamRules(t *testing.T) {
	repo := NewRuleRepository("")
	rules := repo.Rules()
	if len(rules) != 258 {
		t.Fatalf("规则数 = %d, want 258", len(rules))
	}
	if errs := repo.LoadErrors(); len(errs) > 0 {
		t.Fatalf("内置规则不应加载失败: %v", errs)
	}
	ruleID, rule, ok := repo.Match("  hdu  ")
	if !ok || rule == nil || ruleID != "HDU" {
		t.Fatalf("按站点名忽略大小写/首尾空白匹配 HDU 失败: id=%q ok=%v", ruleID, ok)
	}
	if _, _, ok := repo.Match("不存在的站点"); ok {
		t.Fatal("不存在的站点不应匹配规则")
	}
	// 1demo 是带说明字段的模板；加载器必须容忍（上游同样接受）。
	if _, demo, ok := repo.Match("1demo"); !ok || demo.IsDead {
		t.Fatalf("1demo 模板应被加载且默认 is_dead=false, ok=%v", ok)
	}
}

func TestHUDRuleRetentionThresholdAndGap(t *testing.T) {
	repo := NewRuleRepository("")
	_, rule, ok := repo.Match("HDU")
	if !ok {
		t.Fatal("HDU rule missing")
	}
	now := fixedNow()

	// Veteran User 是 HDU 的首个 isKept 等级（id=6），当前 Veteran 即已保号。
	retainedUser := &User{
		UserLevel: "Veteran User",
		JoinAt:    "2024-01-01 00:00:00",
		Fields: map[string]any{
			"upload": float64(5_000_000_000_000), "download": float64(800_000_000_000),
			"ratio": 6.0, "bonus": 1000.0, "seeding": 10.0, "leeching": 1.0,
		},
	}
	result := EvaluateSite(retainedUser, "HDU", rule, now)
	if result.Retained == nil || !*result.Retained {
		t.Fatalf("Veteran User 应已保号: retained=%v", result.Retained)
	}
	if result.Current == nil || levelName(*result.Current) != "Veteran User" {
		t.Fatalf("当前等级应识别为 Veteran User")
	}
	if result.Next == nil || levelName(*result.Next) != "Extreme User" {
		t.Fatalf("下一等级应为 Extreme User")
	}
	if result.RetentionType != "" {
		t.Fatalf("非黄星 retention_type 应为空，got=%q", result.RetentionType)
	}

	// Insane User（id=5）低于保号等级；缺下载量时给出保号缺口。
	notRetained := &User{
		UserLevel: "Insane User",
		JoinAt:    "2024-01-01 00:00:00",
		Fields: map[string]any{
			"upload": float64(4_000_000_000_000), "download": float64(600_000_000_000),
			"ratio": 6.0, "bonus": 1000.0,
		},
	}
	result = EvaluateSite(notRetained, "HDU", rule, now)
	if result.Retained == nil || *result.Retained {
		t.Fatalf("Insane User 不应保号: retained=%v", result.Retained)
	}
	kept := minRetentionLevel(rule)
	if kept == nil || levelID(*kept) != 6 {
		t.Fatalf("HDU 首个保号等级应为 id=6 Veteran User")
	}
	req := evaluateRequirement(notRetained, *kept, now)
	if req.Status != "unmet" {
		t.Fatalf("应向保号等级产生 unmet，got=%s gaps=%v unknown=%v", req.Status, req.Gaps, req.Unknown)
	}
	text := gapText(kept, &req)
	if !strings.Contains(text, "下载 139.7G") {
		// 750GB - 600GB = 150GB(十进制) → 139.7G（MoviePilot 二进制紧凑格式）
		t.Fatalf("保号缺口应包含 下载 139.7G，got=%q", text)
	}
	if strings.Contains(text, "数据不足") {
		t.Fatalf("本用例 interval/ratio 均满足，不应出现数据不足，got=%q", text)
	}

	// 缺 join_at：注册时长门槛必须保持 unknown，不得伪造满足/失败。
	noJoin := &User{
		UserLevel: "Insane User",
		Fields: map[string]any{
			"upload": float64(4_000_000_000_000), "download": float64(600_000_000_000),
			"ratio": 6.0,
		},
	}
	req = evaluateRequirement(noJoin, *kept, now)
	if req.Status != "unmet" {
		t.Fatalf("下载不足仍应为 unmet，got=%s", req.Status)
	}
	if !containsString(req.Unknown, "interval") {
		t.Fatalf("缺 join_at 时 interval 应为 unknown，got=%v", req.Unknown)
	}
	text = gapText(kept, &req)
	if !strings.Contains(text, "数据不足：注册时长") {
		t.Fatalf("缺口文本应含 数据不足：注册时长，got=%q", text)
	}
}

func TestHDUAliases(t *testing.T) {
	repo := NewRuleRepository("")
	_, rule, _ := repo.Match("HDU")
	for raw, want := range map[string]int{"初窥门径": 2, "炉火纯青": 6, "渐入佳境": 5} {
		level, group := findLevel(raw, sortedLevels(rule.Levels))
		if group != "user" || level == nil || levelID(*level) != want {
			t.Fatalf("别名 %q 应识别为 id=%d，got=%v group=%q", raw, want, level, group)
		}
	}
}

func TestStandardLevelMappingAndInference(t *testing.T) {
	// 9 个普通等级、自定义名称、isKept=第六个；按 NexusPHP 标准等级顺序映射。
	rule := mustRule(t, "demo.json", `{
	  "name":"demo","levels":[
	    {"id":1,"name":"L1"},{"id":2,"name":"L2"},{"id":3,"name":"L3"},{"id":4,"name":"L4"},
	    {"id":5,"name":"L5"},{"id":6,"name":"L6","isKept":true},{"id":7,"name":"L7"},
	    {"id":8,"name":"L8"},{"id":9,"name":"L9"}
	  ]}`)
	user := &User{UserLevel: "Power User", Fields: map[string]any{}}
	result := EvaluateSite(user, "demo", rule, fixedNow())
	if result.Current == nil || levelID(*result.Current) != 2 {
		t.Fatalf("Power User 应映射到第 2 个普通等级，got=%v", result.Current)
	}
	if result.Retained == nil || *result.Retained {
		t.Fatal("L2 < L6，不应已保号")
	}

	// 当前等级名称不显式包含标准名时，若更高等级“明确满足”则向上校正。
	rule2 := mustRule(t, "infer.json", `{
	  "name":"infer","levels":[
	    {"id":1,"name":"L1"},{"id":2,"name":"L2"},{"id":3,"name":"L3"},
	    {"id":4,"name":"L4","interval":"P1D","isKept":true},
	    {"id":5,"name":"L5"},{"id":6,"name":"L6"},{"id":7,"name":"L7"},
	    {"id":8,"name":"L8"},{"id":9,"name":"L9"}
	  ]}`)
	user = &User{UserLevel: "Power User", JoinAt: "2024-01-01 00:00:00", Fields: map[string]any{}}
	result = EvaluateSite(user, "infer", rule2, fixedNow())
	if result.Current == nil || levelID(*result.Current) != 4 {
		t.Fatalf("推断校正应提升到 id=4，got=%v", result.Current)
	}
	if result.Retained == nil || !*result.Retained {
		t.Fatal("校正后达到首个保号等级，应已保号")
	}

	// 名称/别名均不可识别、普通等级不足 9 个时，用满足条件的最高等级推断当前等级。
	rule3 := mustRule(t, "infer2.json", `{
	  "name":"infer2","levels":[
	    {"id":1,"name":"青铜"},
	    {"id":2,"name":"白银","interval":"P1D"},
	    {"id":3,"name":"黄金","interval":"P1D","isKept":true},
	    {"id":4,"name":"钻石","interval":"P2000D"}
	  ]}`)
	user = &User{UserLevel: "Elite User", JoinAt: "2024-01-01 00:00:00", Fields: map[string]any{}}
	result = EvaluateSite(user, "infer2", rule3, fixedNow())
	if result.Current == nil || levelID(*result.Current) != 3 {
		t.Fatalf("inferred 最高满足等级应为 id=3，got=%v", result.Current)
	}
	if result.Retained == nil || !*result.Retained {
		t.Fatal("inferred 到保号等级，应已保号")
	}

	// 完全无法识别时保持 retained=nil 与原因（上游口径）。
	rule4 := mustRule(t, "unknown.json", `{"name":"unknown","levels":[{"id":1,"name":"甲"},{"id":2,"name":"乙"}]}`)
	result = EvaluateSite(&User{UserLevel: "不存在", Fields: map[string]any{}}, "unknown", rule4, fixedNow())
	if result.Retained != nil || result.Reason != "无法识别当前等级" {
		t.Fatalf("无法识别等级应 retained=nil, reason=无法识别当前等级，got=%v %q", result.Retained, result.Reason)
	}
	if result.Current != nil {
		t.Fatalf("无法识别时 current 应为 nil，got=%v", result.Current)
	}
}

func TestSpecialGroupsDonorAndDeadRules(t *testing.T) {
	rule := mustRule(t, "special.json", `{
	  "name":"special","levels":[
	    {"id":1,"name":"User"},
	    {"id":2,"name":"Power User"},
	    {"id":100,"name":"贵宾(VIP)","groupType":"vip"},
	    {"id":200,"name":"养老族(Retiree)","groupType":"manager"}
	  ]}`)
	vip := EvaluateSite(&User{UserLevel: "VIP", Fields: map[string]any{}}, "special", rule, fixedNow())
	if vip.Current == nil || vip.CurrentGroup != "vip" || vip.Retained == nil || !*vip.Retained {
		t.Fatalf("VIP 应恒保号且当前组 vip，got=%+v", vip)
	}
	manager := EvaluateSite(&User{UserLevel: "Retiree", Fields: map[string]any{}}, "special", rule, fixedNow())
	if manager.Retained == nil || !*manager.Retained || manager.CurrentGroup != "manager" {
		t.Fatalf("Retiree 应恒保号且当前组 manager，got=%+v", manager)
	}
	// 只有特殊组关键词（规则没有对应组等级）时仍可按组别判定已保号。
	onlyUser := mustRule(t, "vipkey.json", `{"name":"vipkey","levels":[{"id":1,"name":"User"},{"id":2,"name":"Power User"}]}`)
	ghostVip := EvaluateSite(&User{UserLevel: "Honor VIP", Fields: map[string]any{}}, "vipkey", onlyUser, fixedNow())
	if ghostVip.Current != nil || ghostVip.Retained == nil || !*ghostVip.Retained {
		t.Fatalf("VIP 关键词即使无对应组等级也应保号，got=%+v", ghostVip)
	}

	// 黄星/捐赠者：无规则、dead 规则、普通未保号都覆盖为 true。
	donorNoRule := EvaluateSite(&User{IsDonor: true, Fields: map[string]any{}}, "", nil, fixedNow())
	if donorNoRule.Retained == nil || !*donorNoRule.Retained || donorNoRule.RetentionType != "donor" {
		t.Fatalf("黄星无规则应保号，got=%+v", donorNoRule)
	}
	dead := mustRule(t, "dead.json", `{"name":"dead","is_dead":true,"levels":[{"id":1,"name":"User"}]}`)
	deadResult := EvaluateSite(&User{UserLevel: "User", Fields: map[string]any{}}, "dead", dead, fixedNow())
	if deadResult.Retained != nil || deadResult.Reason != "上游规则已标记站点失效" {
		t.Fatalf("dead 规则应无法判断并给出原因，got=%+v", deadResult)
	}
	deadDonor := EvaluateSite(&User{IsDonor: true, Fields: map[string]any{}}, "dead", dead, fixedNow())
	if deadDonor.Retained == nil || !*deadDonor.Retained || deadDonor.RetentionType != "donor" {
		t.Fatalf("黄星应覆盖 dead 规则，got=%+v", deadDonor)
	}
	noKept := mustRule(t, "nokept.json", `{"name":"nokept","levels":[{"id":1,"name":"User"},{"id":2,"name":"Power User"}]}`)
	nk := EvaluateSite(&User{UserLevel: "Power User", Fields: map[string]any{}}, "nokept", noKept, fixedNow())
	if nk.Retained == nil || *nk.Retained {
		t.Fatalf("无 isKept 的普通站应 retained=false，got=%v", nk.Retained)
	}
}

func TestRuleOverrides(t *testing.T) {
	rule := mustRule(t, "override.json", `{
	  "name":"override",
	  "levels":[
	    {"id":1,"name":"User"},
	    {"id":2,"name":"Power User","isKept":true,"interval":"P4W","ratio":1.5,"downloaded":"50GB"}
	  ],
	  "levelRequirementOverrides":[
	    {"joinBefore":"2025-01-01","removeFields":["interval"]}
	  ]}`)
	oldUser := &User{UserLevel: "Power User", JoinAt: "2024-06-01 00:00:00", Fields: map[string]any{}}
	effective := rule.RuleForUser(oldUser.JoinAt)
	if effective == nil || len(effective.Levels) != 2 {
		t.Fatalf("override 后规则等级异常: %+v", effective)
	}
	level2 := effective.Levels[1]
	if _, ok := level2["interval"]; ok {
		t.Fatal("joinBefore 之前应删除 interval")
	}
	if _, ok := level2["ratio"]; !ok {
		t.Fatal("override 不应删除未列出的 ratio")
	}
	newUser := &User{UserLevel: "Power User", JoinAt: "2025-06-01 00:00:00", Fields: map[string]any{}}
	fresh := rule.RuleForUser(newUser.JoinAt)
	if _, ok := fresh.Levels[1]["interval"]; !ok {
		t.Fatal("joinBefore 之后不应删除 interval")
	}
	// EvaluateSite 也必须应用 effective rule（保留给 overlay 规则的完整支持）。
	result := EvaluateSite(oldUser, "override", rule, fixedNow())
	if result.Rule == nil {
		t.Fatal("EvaluateSite 结果应携带 effective rule")
	}
	if _, ok := result.Rule.Levels[1]["interval"]; ok {
		t.Fatal("EvaluateSite 应使用 override 后的规则")
	}
}

func TestEvaluateRequirementIntervalSizesRatio(t *testing.T) {
	now := fixedNow()
	// interval: P4W，join 20 天前 → 未到期；join 60 天前 → 满足；缺失 → unknown。
	user := &User{UserLevel: "User", JoinAt: "2026-12-10 00:00:00", Fields: map[string]any{}}
	req := evaluateRequirement(user, RuleLevel{"interval": "P4W"}, now)
	if req.Status != "unmet" {
		t.Fatalf("20 天前注册的 P4W 应 unmet，got=%s", req.Status)
	}
	if gap, ok := req.Gaps["interval"].(map[string]any); !ok || gap["seconds"] == nil {
		t.Fatalf("interval gap 应带 seconds，got=%v", req.Gaps)
	}
	user.JoinAt = "2026-10-01 00:00:00"
	req = evaluateRequirement(user, RuleLevel{"interval": "P4W"}, now)
	if req.Status != "met" {
		t.Fatalf("60 天前注册的 P4W 应 met，got=%s gaps=%v unknown=%v", req.Status, req.Gaps, req.Unknown)
	}
	user.JoinAt = ""
	req = evaluateRequirement(user, RuleLevel{"interval": "P4W"}, now)
	if req.Status != "unknown" || !containsString(req.Unknown, "interval") {
		t.Fatalf("缺 join_at 应为 unknown[interval]，got=%s %v", req.Status, req.Unknown)
	}

	// 容量：规则 50GB（十进制），当前 49GB → gap 1GB；seedingSize 缺失 → unknown。
	user = &User{Fields: map[string]any{"download": float64(49_000_000_000)}}
	req = evaluateRequirement(user, RuleLevel{"downloaded": "50GB"}, now)
	if req.Status != "unmet" {
		t.Fatalf("49GB < 50GB 应 unmet，got=%s", req.Status)
	}
	if gap, ok := req.Gaps["downloaded"].(float64); !ok || gap != 1_000_000_000 {
		t.Fatalf("下载 gap 应为 1GB(十进制)，got=%v", req.Gaps["downloaded"])
	}
	user = &User{Fields: map[string]any{"download": float64(60_000_000_000)}}
	req = evaluateRequirement(user, RuleLevel{"downloaded": "50GB", "seedingSize": "2TiB"}, now)
	if req.Status != "unknown" || !containsString(req.Unknown, "seedingSize") {
		t.Fatalf("缺 seeding_size 应为 unknown，got=%s %v", req.Status, req.Unknown)
	}

	// ratio 范围 [1,4]：当前 0.5 → 写 ratio gap 并补算上传缺口。
	user = &User{Fields: map[string]any{
		"upload": float64(20_000_000_000), "download": float64(100_000_000_000), "ratio": 0.5,
	}}
	req = evaluateRequirement(user, RuleLevel{"ratio": []any{1.0, 4.0}, "downloaded": "100GB"}, now)
	if req.Status != "unmet" {
		t.Fatalf("ratio 0.5 应 unmet，got=%s", req.Status)
	}
	if v, _ := valueFloat(req.Gaps["ratio"]); v != 1.0 {
		t.Fatalf("ratio gap 应为 1.0，got=%v", req.Gaps["ratio"])
	}
	if v, _ := valueFloat(req.Gaps["uploaded"]); v != 80_000_000_000 {
		t.Fatalf("上传缺口应为 max(100GB,100GB)*1 - 20GB = 80GB，got=%v", req.Gaps["uploaded"])
	}
	// 高于上限：ratio 5 → gap=4，并补算下载缺口（500GB/4 - 100GB = 25GB）。
	user = &User{Fields: map[string]any{
		"upload": float64(500_000_000_000), "download": float64(100_000_000_000), "ratio": 5.0,
	}}
	req = evaluateRequirement(user, RuleLevel{"ratio": []any{1.0, 4.0}}, now)
	if v, _ := valueFloat(req.Gaps["ratio"]); v != 4.0 {
		t.Fatalf("ratio 超上限 gap 应为 4.0，got=%v", req.Gaps["ratio"])
	}
	if v, _ := valueFloat(req.Gaps["downloaded"]); v != 25_000_000_000 {
		t.Fatalf("下载缺口应为 25GB，got=%v", req.Gaps["downloaded"])
	}
	// 缺直接 ratio 时用 upload/download 补算；download=0、upload>0 → ∞，满足 ratio 门槛。
	user = &User{Fields: map[string]any{"upload": float64(10_000_000_000), "download": float64(0)}}
	req = evaluateRequirement(user, RuleLevel{"ratio": 1.0}, now)
	if req.Status != "met" {
		t.Fatalf("download=0/upload>0 应视为无限分享率并 met，got=%s %v", req.Status, req.Unknown)
	}
}

func TestEvaluateRequirementNumbersAlternativeHNR(t *testing.T) {
	now := fixedNow()
	// seedingBonus 在上游按“已满足”跳过（MoviePilot V2 无独立做种积分字段）。
	user := &User{Fields: map[string]any{"upload": float64(1), "download": float64(1), "ratio": 1.0}}
	req := evaluateRequirement(user, RuleLevel{"seedingBonus": 1000000}, now)
	if req.Status != "met" {
		t.Fatalf("仅 seedingBonus 应直接 met，got=%s %v", req.Status, req.Unknown)
	}
	// 说明：V3 实现为 seedingBonus 跳过（不产生 unknown/gap）；如未来需要真实做种积分，需宿主补字段。
	user.Fields["uploads"] = 3.0
	req = evaluateRequirement(user, RuleLevel{"seedingBonus": 1000000, "uploads": 5}, now)
	if req.Status != "unmet" {
		t.Fatalf("uploads 3 < 5 应 unmet，got=%s", req.Status)
	}
	if v, _ := valueFloat(req.Gaps["uploads"]); v != 2 {
		t.Fatalf("uploads gap 应为 2，got=%v", req.Gaps["uploads"])
	}
	// bonus 等普通数值字段。
	user.Fields["bonus"] = 100.0
	req = evaluateRequirement(user, RuleLevel{"bonus": 250.5, "bonusPerHour": 10}, now)
	if req.Status != "unmet" {
		t.Fatalf("bonus 100 < 250.5 应 unmet，got=%s", req.Status)
	}
	if _, ok := req.Gaps["bonusPerHour"]; ok {
		t.Fatalf("缺失 bonusPerHour 应为 unknown 而非 gap，gaps=%v", req.Gaps)
	}
	if !containsString(req.Unknown, "bonusPerHour") {
		t.Fatalf("bonusPerHour 应 unknown，got=%v", req.Unknown)
	}

	// alternative：OR 语义；任一 met 即通过；全 unmet 汇总子 gaps；含未知则 unknown。
	user = &User{Fields: map[string]any{
		"upload": float64(200_000_000_000), "download": float64(200_000_000_000), "ratio": 1.0,
	}}
	req = evaluateRequirement(user, RuleLevel{"alternative": []any{
		map[string]any{"uploaded": "100GB"},
		map[string]any{"ratio": 2.0},
	}}, now)
	if req.Status != "met" {
		t.Fatalf("alternative 应任一满足即 met，got=%s %v", req.Status, req.Unknown)
	}
	user = &User{Fields: map[string]any{
		"upload": float64(50_000_000_000), "download": float64(100_000_000_000), "ratio": 0.5,
	}}
	req = evaluateRequirement(user, RuleLevel{"alternative": []any{
		map[string]any{"uploaded": "100GB"},
		map[string]any{"ratio": 2.0},
	}}, now)
	if req.Status != "unmet" {
		t.Fatalf("alternative 全 unmet 应 unmet，got=%s", req.Status)
	}
	sub, ok := req.Gaps["alternative"].([]map[string]any)
	if !ok || len(sub) != 2 {
		t.Fatalf("alternative gaps 应为两个子 gaps，got=%v", req.Gaps["alternative"])
	}
	// 一个 unknown → 整体 unknown[alternative]（既非 met 也非全 unmet）。
	user = &User{Fields: map[string]any{"upload": float64(50_000_000_000), "download": float64(100_000_000_000), "ratio": 0.5}}
	req = evaluateRequirement(user, RuleLevel{"alternative": []any{
		map[string]any{"uploaded": "100GB"},
		map[string]any{"seedingSize": "1TiB"},
	}}, now)
	if req.Status != "unknown" || !containsString(req.Unknown, "alternative") {
		t.Fatalf("alternative 部分 unknown 应为 unknown[alternative]，got=%s %v", req.Status, req.Unknown)
	}

	// hnrUnsatisfied：当前 > 允许值才 unmet。
	user = &User{Fields: map[string]any{"hnr_unsatisfied": 5.0}}
	req = evaluateRequirement(user, RuleLevel{"hnrUnsatisfied": 2}, now)
	if req.Status != "unmet" {
		t.Fatalf("hnr 5 > 2 应 unmet，got=%s", req.Status)
	}
	if v, _ := valueFloat(req.Gaps["hnrUnsatisfied"]); v != 3 {
		t.Fatalf("hnr gap 应为 3，got=%v", req.Gaps["hnrUnsatisfied"])
	}
	user = &User{Fields: map[string]any{"hnr_unsatisfied": 1.0}}
	req = evaluateRequirement(user, RuleLevel{"hnrUnsatisfied": 2}, now)
	if req.Status != "met" {
		t.Fatalf("hnr 1 <= 2 应 met，got=%s", req.Status)
	}
}

func TestParseSizeAndFormatters(t *testing.T) {
	cases := map[string]float64{
		"50GB":   50_000_000_000,
		"2TiB":   2 * 1024 * 1024 * 1024 * 1024,
		"1.5TB":  1_500_000_000_000,
		"100":    100,
		"500GiB": 500 * 1024 * 1024 * 1024,
		"0.5MB":  500_000,
	}
	for raw, want := range cases {
		got, ok := parseSizeValue(raw)
		if !ok || got != want {
			t.Fatalf("parseSizeValue(%q)=%v,%v want %v", raw, got, ok, want)
		}
	}
	if _, ok := parseSizeValue("abc"); ok {
		t.Fatal("非法容量不应解析成功")
	}

	// MoviePilot format_compact_size 历史行为（1024^n-1 阈值）。
	sizeCases := []struct {
		size float64
		want string
	}{
		{0, "0.0B"},
		{500, "500.0B"},
		{1023, "1023.0B"},
		{1024, "1.0K"},
		{1024 * 1024, "1.0M"},
		{1024 * 1024 * 1024, "1.0G"},
		{1024 * 1024 * 1024 * 1024, "1.0T"},
		{50_000_000_000, "46.57G"},
		{500_000_000_000, "465.66G"},
	}
	for _, tc := range sizeCases {
		if got := formatCompactSize(tc.size); got != tc.want {
			t.Fatalf("formatCompactSize(%v)=%q want %q", tc.size, got, tc.want)
		}
	}
	if got := formatSizeValue("500GB"); got != "465.66G" {
		t.Fatalf("formatSizeValue(500GB)=%q want 465.66G", got)
	}
	if got := formatSizeValue(nil); got != "数据不足" {
		t.Fatalf("missing size = %q", got)
	}
	if got := formatNumberValue(1234.5); got != "1,234.50" {
		t.Fatalf("formatNumberValue = %q", got)
	}
	if got := formatNumberValue(nil); got != "数据不足" {
		t.Fatalf("missing number = %q", got)
	}
	if got := formatDurationRequirement("P4W"); got != "4周" {
		t.Fatalf("formatDurationRequirement = %q", got)
	}
	if got := formatDurationRequirement(nil); got != "无" {
		t.Fatalf("missing duration = %q", got)
	}
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
	if got := membershipWeeks("2026-12-01 00:00:00", now); got != "4周" {
		t.Fatalf("membershipWeeks = %q", got)
	}
	if got := membershipWeeks("", now); got != "数据不足" {
		t.Fatalf("missing join membershipWeeks = %q", got)
	}
	if got := safeSiteURL("hdupt.com"); got != "https://hdupt.com" {
		t.Fatalf("safeSiteURL = %q", got)
	}
	if got := safeSiteURL("user:pass@hdupt.com"); got != "" {
		t.Fatalf("凭据 URL 应拒绝，got=%q", got)
	}
	if got := safeSiteURL("javascript:alert(1)"); got != "" {
		t.Fatalf("非 http(s) URL 应拒绝，got=%q", got)
	}
}
