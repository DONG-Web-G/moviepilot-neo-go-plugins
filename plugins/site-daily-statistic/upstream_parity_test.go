package main

import "testing"

// 与 MoviePilot V3 format_compact_size 及 xiangt920 v4.0/v3.4 上游对拍后固化的回归用例。

func TestUpstreamParityFormatCompactSizeV3Vectors(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{1048575, "1024.0K"},
		{1048576, "1.0M"},
		{1073741823, "1024.0M"},
		{1099511627776, "1.0T"},
		{1099511627775, "1024.0G"},
		{1234567890123456789, "1122832.96T"},
		{987654321012345678, "898266.37T"},
		{500000000000000000, "454747.35T"},
	}
	for _, tc := range cases {
		if got := formatCompactSize(tc.in); got != tc.want {
			t.Errorf("formatCompactSize(%d)=%q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestUpstreamParityRoundToEvenAndPythonFloatString(t *testing.T) {
	// Python round(x, n) 基于二进制精确十进制展开（ties-to-even），不能先乘 100 二次舍入。
	if got := roundToEven(2.675, 2); got != 2.67 {
		t.Errorf("roundToEven(2.675,2)=%v, want 2.67", got)
	}
	if got := roundToEven(0.125, 2); got != 0.12 {
		t.Errorf("roundToEven(0.125,2)=%v, want 0.12", got)
	}
	if got := roundToEven(0.375, 2); got != 0.38 {
		t.Errorf("roundToEven(0.375,2)=%v, want 0.38", got)
	}
	for _, tc := range []struct {
		in   float64
		want string
	}{
		{1.0, "1.0"}, {1.5, "1.5"}, {0, "0.0"}, {0.0001, "0.0001"}, {0.00001, "1e-05"}, {1e16, "1e+16"},
	} {
		if got := formatPyFloat(tc.in); got != tc.want {
			t.Errorf("formatPyFloat(%v)=%q, want %q", tc.in, got, tc.want)
		}
	}
	// 分享率预警正文的 ratio 使用 Python str(float)：极小值走指数形式。
	if got := formatPyFloat(1e-5); got != "1e-05" {
		t.Errorf("分享率预警小数格式=%q, want 1e-05", got)
	}
	if got := formatSiteUsername(" "); got != " " {
		t.Errorf("上游 or 语义下空格用户名保留原值，得到 %q", got)
	}
}

func TestUpstreamParityPieFiltersNonPositiveDeltaAndMatchesV4(t *testing.T) {
	// 主基准 plugins.v2 (v4.0) uploads/downloads 显式 > 0 过滤：
	// 负增量与 0 增量均不进饼图，昨日缺该站点时用今日值。
	g := gib
	today := map[string]SiteData{
		"A": {Upload: 5 * g, Download: 1 * g},
		"B": {Upload: 2 * g, Download: 3 * g},
		"C": {Upload: 4 * g, Download: 0},
	}
	yest := map[string]SiteData{
		"A": {Upload: 7 * g, Download: 1 * g}, // A 上传负增量（-2G）→ 不进上传饼图；下载增量 0
		"B": {Upload: 2 * g},                  // B 上传增量 0 → 不进上传饼图，但下载增量 3G 进下载饼图
	}
	pu := buildPie("2026-12-31", today, yest, "upload")
	if len(pu.Labels) != 1 || pu.Labels[0] != "C" || len(pu.Series) != 1 || pu.Series[0] != 4 {
		t.Fatalf("上传饼图应只含 C=4G: labels=%v series=%v", pu.Labels, pu.Series)
	}
	if pu.Title != "今日上传（2026-12-31）共 4.0 GB" {
		t.Fatalf("上传饼图标题不符: %q", pu.Title)
	}
	pd := buildPie("2026-12-31", today, yest, "download")
	// B(3G) 与 A(0G): 只有 B 增量 > 0（A 下载 1-1=0）
	if len(pd.Labels) != 1 || pd.Labels[0] != "B" || pd.Title != "今日下载（2026-12-31）共 3.0 GB" {
		t.Fatalf("下载饼图不符: labels=%v title=%q", pd.Labels, pd.Title)
	}
	// 空数据饼图总量显示 "0"
	pe := buildPie("2026-12-31", map[string]SiteData{}, nil, "upload")
	if pe.Title != "今日上传（2026-12-31）共 0 GB" || len(pe.Labels) != 0 {
		t.Fatalf("空饼图标题不符: %q", pe.Title)
	}
}

func TestUpstreamParityRefreshDigestExactFormatAndBaseline(t *testing.T) {
	cfg := defaultConfig()
	cfg.StatisticType = "add"
	todayDate := "2026-12-31"
	sites := map[string]SiteData{
		"大站": {Upload: 10 * gib, Download: 4 * gib, UpdatedAt: todayDate},
		"小站": {Upload: 2 * gib, Download: 6 * gib, UpdatedAt: "2026-12-30"},
		"纯跌": {Upload: 0, Download: 0, UpdatedAt: todayDate},
	}
	baseline := map[string]SiteData{
		"大站": {Upload: 6 * gib, Download: 1 * gib},
		"小站": {Upload: 2 * gib, Download: 4 * gib},
	}
	title, text, ok := buildRefreshDigest(cfg, todayDate, sites, baseline)
	if !ok || title != "站点数据统计" {
		t.Fatalf("digest ok/title 异常: %v %q", ok, title)
	}
	// 大站差值 上传 4G 下载 3G；小站差值 上传 0 下载 2G（带陈旧日期后缀）。
	wantText := "【汇总】\n" +
		"总上传：4.0G\n" +
		"总下载：5.0G\n" +
		"————————————\n" +
		"【大站】\n" +
		"上传量：4.0G\n" +
		"下载量：3.0G\n" +
		"————————————\n" +
		"【小站】（2026-12-30）\n" +
		"上传量：0.0B\n" +
		"下载量：2.0G\n" +
		"————————————"
	if text != wantText {
		t.Fatalf("通知正文与上游逐字符不符:\n got=%q\nwant=%q", text, wantText)
	}
	// add 模式全量差值为 0 时不推送
	zeroText, _, okZero := buildRefreshDigest(cfg, todayDate, sites, map[string]SiteData{
		"大站": {Upload: 10 * gib, Download: 4 * gib},
		"小站": {Upload: 2 * gib, Download: 6 * gib},
	})
	if okZero || zeroText != "" {
		t.Fatalf("零增量不应推送完成通知")
	}
}
