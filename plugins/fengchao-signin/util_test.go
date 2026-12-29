package main

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func TestFormatReward(t *testing.T) {
	cases := []struct {
		in   any
		want string
	}{
		{nil, "—"},
		{0, "0"},
		{3, "3"},
		{json.Number("3"), "3"},
		{3.0, "3"},
		{3.5, "3.5"},
		{3.14159, "3.142"},
		{"2.50", "2.5"},
		{"abc", "abc"},
		{true, "1"},
		// 以下为与 Python _format_reward 对齐的边界（round(..., 3) 的十进制正确舍入 + :g 6 位有效数字）。
		{1.2345, "1.234"},      // 二进制值略小于 1.2345，不能四舍五入成 1.235
		{1.0005, "1"},          // 二进制值略小于 1.0005，round 后为 1.0
		{12345.678, "12345.7"}, // :g 默认 6 位有效数字
		{123456.7, "123457"},   // 6 位有效数字
		{999999.9999, "1e+06"}, // round 后为 1000000，:g 转指数形式
		{1.999999, "2"},
		{0.0005, "0.001"},
		{0.0001, "0"},
		{0.00001, "0"},
		{math.Copysign(0, -1), "0"},       // -0.0 → "0"
		{math.Copysign(0.0001, -1), "-0"}, // round(-0.0001,3) = -0.0，Python :g 输出 "-0"
		{0.0625, "0.062"},                 // 精确半分 → ties-to-even
		{0.1875, "0.188"},
		{float64(1 << 60), "1152921504606846976"}, // 大整数不转科学计数法
		{json.Number("1e20"), "100000000000000000000"},
		{"1e20", "100000000000000000000"},
		{json.Number("1234567"), "1234567"},
	}
	for _, tc := range cases {
		if got := formatReward(tc.in); got != tc.want {
			t.Errorf("formatReward(%#v)=%q，期望 %q", tc.in, got, tc.want)
		}
	}
}

func TestFormatBytes(t *testing.T) {
	cases := []struct {
		in   any
		want string
	}{
		{0, "0 B"},
		{1024, "1 KiB"},
		{1536, "1.5 KiB"},
		{1073741824, "1 GiB"},
		{-1, "—"},
		{"abc", "—"},
		{float64(1), "—"},
		{json.Number("1"), "1 B"},
		{" 2048 ", "2 KiB"},
		{100, "100 B"},
		{1048576, "1 MiB"},
		{json.Number("1.5"), "—"},
	}
	for _, tc := range cases {
		if got := formatBytes(tc.in); got != tc.want {
			t.Errorf("formatBytes(%#v)=%q，期望 %q", tc.in, got, tc.want)
		}
	}
}

func TestSafeConversionHelpers(t *testing.T) {
	if got := safeBonus(0); got != "0" {
		t.Errorf("safeBonus(0)=%q", got)
	}
	if got := safeBonus(5); got != "5" {
		t.Errorf("safeBonus(5)=%q", got)
	}
	if got := safeBonus(5.0); got != "5.0" {
		t.Errorf("safeBonus(5.0)=%q", got)
	}
	if got := safeBonus(5.1234); got != "5.1234" {
		t.Errorf("safeBonus(5.1234)=%q", got)
	}
	if got := safeBonus(5.12345); got != "0" {
		t.Errorf("safeBonus(5.12345)=%q", got)
	}
	if got := safeBonus(" 12.3456 "); got != "12.3456" {
		t.Errorf("safeBonus=%q", got)
	}
	if got := safeBonus("12.34567"); got != "0" {
		t.Errorf("safeBonus=%q", got)
	}
	if got := safeBonus(true); got != "0" {
		t.Errorf("safeBonus(true)=%q", got)
	}
	if got := safeBonus("12345678901234567890123456789012345"); got != "0" { // 35 位
		t.Errorf("safeBonus(35位)=%q", got)
	}
	if got := safeBonus("1234567890123456789012345678901234"); got != "1234567890123456789012345678901234" { // 34 位
		t.Errorf("safeBonus(34位)=%q", got)
	}
	// 大额小数必须先用 Python str(float) 语义转成定点字符串；若误用 Go 最短 'g'
	// 会在指数 >=6 时变成科学计数法，导致 safeBonus 把合法 bonus 归零。
	a, b := 0.1, 0.2
	largeCases := []struct {
		in   float64
		want string
	}{
		{1000000.5, "1000000.5"},
		{999999.5, "999999.5"},
		{1000000.0, "1000000.0"},
		{1234567.89, "1234567.89"},
		{9999999999999998.0, "9999999999999998.0"},
		{1234567.1234, "1234567.1234"},
		{1234567.12345, "0"}, // Python str 为 1234567.12345，超过 4 位小数
		{1.23456789e15, "1234567890000000.0"},
		{1.23456789e16, "0"},
		{1e16, "0"},
		{1e-5, "0"},
		{0.0001, "0.0001"},
		{a + b, "0"}, // 0.30000000000000004 超过 4 位小数
		{math.Copysign(0, -1), "0"},
		{-1234567.89, "0"},
	}
	for _, tc := range largeCases {
		if got := safeBonus(tc.in); got != tc.want {
			t.Errorf("safeBonus(%v)=%q，期望 %q", tc.in, got, tc.want)
		}
	}

	if got := safeNonnegativeInt(nil); got != 0 {
		t.Errorf("safeNonnegativeInt(nil)=%d", got)
	}
	if got := safeNonnegativeInt(-5); got != 0 {
		t.Errorf("safeNonnegativeInt(-5)=%d", got)
	}
	if got := safeNonnegativeInt("12.9"); got != 12 {
		t.Errorf("safeNonnegativeInt(12.9)=%d", got)
	}
	if got := safeNonnegativeInt("abc"); got != 0 {
		t.Errorf("safeNonnegativeInt(abc)=%d", got)
	}
	if got := safeNonnegativeInt(true); got != 1 {
		t.Errorf("safeNonnegativeInt(true)=%d", got)
	}
	if got := safeNonnegativeInt(json.Number("3.7")); got != 3 {
		t.Errorf("safeNonnegativeInt(3.7)=%d", got)
	}
	if got := safeNonnegativeInt(math.NaN()); got != 0 {
		t.Errorf("safeNonnegativeInt(NaN)=%d", got)
	}
	if got := safeNonnegativeInt(math.Inf(1)); got != 0 {
		t.Errorf("safeNonnegativeInt(Inf)=%d", got)
	}

	if got := safePositiveInt(true); got != 0 {
		t.Errorf("safePositiveInt(true)=%d", got)
	}
	if got := safePositiveInt(5); got != 5 {
		t.Errorf("safePositiveInt(5)=%d", got)
	}
	if got := safePositiveInt(" 5 "); got != 5 {
		t.Errorf("safePositiveInt( 5 )=%d", got)
	}
	if got := safePositiveInt("05"); got != 0 {
		t.Errorf("safePositiveInt(05)=%d", got)
	}
	if got := safePositiveInt("5.0"); got != 0 {
		t.Errorf("safePositiveInt(5.0)=%d", got)
	}
	if got := safePositiveInt(json.Number("5")); got != 5 {
		t.Errorf("safePositiveInt(number 5)=%d", got)
	}
	if got := safePositiveInt(float64(5)); got != 5 {
		t.Errorf("safePositiveInt(float64 5)=%d", got)
	}
	if got := safePositiveInt(0); got != 0 {
		t.Errorf("safePositiveInt(0)=%d", got)
	}
}

func TestSafeConfigIntUsesPythonIntSemantics(t *testing.T) {
	if got := safeConfigInt("3.0", 7, 0, 10); got != 7 {
		t.Errorf("int('3.0') 应回退默认值 7，实际=%d", got)
	}
	if got := safeConfigInt(3.9, 7, 0, 10); got != 3 {
		t.Errorf("int(3.9) 应截断为 3，实际=%d", got)
	}
	if got := safeConfigInt(json.Number("3.0"), 7, 0, 10); got != 3 {
		t.Errorf("json 3.0 应截断为 3，实际=%d", got)
	}
	if got := safeConfigInt(" 8 ", 7, 0, 10); got != 8 {
		t.Errorf("int(' 8 ') 应为 8，实际=%d", got)
	}
	if got := safeConfigInt(nil, 5, 0, 10); got != 5 {
		t.Errorf("nil 应回退 5，实际=%d", got)
	}
	// Python 对超大浮点先得到任意精度 int 再截断到上下限；Go 转换不能溢出方向错误。
	for _, tc := range []struct {
		name string
		in   any
		want int
	}{
		{"huge-positive-float", 1e300, 10},
		{"huge-negative-float", -1e300, 0},
		{"huge-positive-json-number", json.Number("1e300"), 10},
		{"huge-negative-json-number", json.Number("-1e300"), 0},
		{"positive-inf-default", math.Inf(1), 7},
		{"negative-inf-default", math.Inf(-1), 7},
		{"nan-default", math.NaN(), 7},
	} {
		if got := safeConfigInt(tc.in, 7, 0, 10); got != tc.want {
			t.Errorf("%s: safeConfigInt(%v)=%d，期望 %d", tc.name, tc.in, got, tc.want)
		}
	}
}

// TestPyFloatStrMatchesPythonRepr 对照本地 Python str(float) 的实际输出，覆盖
// 定点/科学计数分界、大额小数、整数补 .0、-0.0、NaN/Inf 与 0.1+0.2。
func TestPyFloatStrMatchesPythonRepr(t *testing.T) {
	a, b := 0.1, 0.2
	cases := []struct {
		in   float64
		want string
	}{
		{0, "0.0"},
		{math.Copysign(0, -1), "-0.0"},
		{5.0, "5.0"},
		{1234.5, "1234.5"},
		{1234567.89, "1234567.89"},
		{1000000.5, "1000000.5"},
		{999999.5, "999999.5"},
		{1000000.0, "1000000.0"},
		{9999999999999998.0, "9999999999999998.0"},
		{1234567.1234, "1234567.1234"},
		{1234567.12345, "1234567.12345"},
		{1.23456789e15, "1234567890000000.0"},
		{1.23456789e16, "1.23456789e+16"},
		{1e16, "1e+16"},
		{1e-5, "1e-05"},
		{1e-4, "0.0001"},
		{a + b, "0.30000000000000004"},
		{-1234567.89, "-1234567.89"},
		{-1e-5, "-1e-05"},
		{-1e16, "-1e+16"},
		{math.NaN(), "nan"},
		{math.Inf(1), "inf"},
		{math.Inf(-1), "-inf"},
	}
	for _, tc := range cases {
		if got := pyFloatStr(tc.in); got != tc.want {
			t.Errorf("pyFloatStr(%v)=%q，期望 %q", tc.in, got, tc.want)
		}
	}
	// pyStr 走同一转换；formatReward 仍保持其独立的 round + :g 语义。
	if got := pyStr(1234567.89); got != "1234567.89" {
		t.Errorf("pyStr(1234567.89)=%q", got)
	}
	if got := formatReward(1234567.89); got != "1.23457e+06" {
		t.Errorf("formatReward(1234567.89)=%q，期望 1.23457e+06", got)
	}
}

func TestSafeUUID4(t *testing.T) {
	valid := "11111111-1111-4111-8111-111111111111"
	if got := safeUUID4(valid); got != valid {
		t.Errorf("safeUUID4=%q", got)
	}
	if got := safeUUID4(strings.ToUpper(valid)); got != valid {
		t.Errorf("safeUUID4 upper=%q", got)
	}
	if got := safeUUID4("{" + valid + "}"); got != valid {
		t.Errorf("safeUUID4 braces=%q", got)
	}
	if got := safeUUID4("urn:uuid:" + valid); got != valid {
		t.Errorf("safeUUID4 urn=%q", got)
	}
	if got := safeUUID4(strings.ReplaceAll(valid, "-", "")); got != valid {
		t.Errorf("safeUUID4 32hex=%q", got)
	}
	if got := safeUUID4("11111111-1111-1111-8111-111111111111"); got != "" {
		t.Errorf("非 v4 UUID 应返回空，实际=%q", got)
	}
	if got := safeUUID4("not-a-uuid"); got != "" {
		t.Errorf("非法 UUID 应返回空，实际=%q", got)
	}
	if got := newUUID4(); len(got) != 36 || safeUUID4(got) != got {
		t.Errorf("newUUID4 非法: %q", got)
	}
}

func TestISOAndWebhookTimeFormatting(t *testing.T) {
	cst := time.FixedZone("CST", 8*3600)
	if got := formatISO("2026-12-29T10:00:00Z", cst); got != "2026-12-29 18:00" {
		t.Errorf("formatISO UTC→CST=%q", got)
	}
	if got := formatISO("2026-12-29T10:00:00", cst); got != "2026-12-29 10:00" {
		t.Errorf("formatISO naive=%q", got)
	}
	if got := formatISO("2026-12-29", cst); got != "2026-12-29 00:00" {
		t.Errorf("formatISO date=%q", got)
	}
	if got := formatISO("not-a-time-value-1234567890", cst); got != "not-a-time-value" {
		t.Errorf("formatISO fallback=%q", got)
	}
	if got := formatISO(nil, cst); got != "—" {
		t.Errorf("formatISO nil=%q", got)
	}
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	if got := formatWebhookTime("2026-12-29T10:00:00Z", cst, now); got != "2026-12-29 18:00:00" {
		t.Errorf("formatWebhookTime UTC→CST=%q", got)
	}
	if got := formatWebhookTime("2026-12-29T10:00:00", cst, now); got != "2026-12-29 10:00:00" {
		t.Errorf("formatWebhookTime naive=%q", got)
	}
	if got := formatWebhookTime("bad", cst, now); got != "bad" {
		t.Errorf("formatWebhookTime fallback=%q", got)
	}
	if got := formatWebhookTime(nil, cst, now); got != "2026-12-29 18:00:00" {
		t.Errorf("formatWebhookTime nil=%q", got)
	}
	if got := formatWebhookTime("2026-12-29T10:00:00+08:00", cst, now); got != "2026-12-29 10:00:00" {
		t.Errorf("formatWebhookTime +08:00=%q", got)
	}
}

func TestCleanWebhookTextAndFirstTruthy(t *testing.T) {
	got := cleanWebhookText("  a\x00b\x0bc\x7fd\n e  ", 100)
	if got != "abcd\n e" {
		t.Errorf("cleanWebhookText=%q", got)
	}
	if got := cleanWebhookText("你好世界", 2); got != "你好" {
		t.Errorf("cleanWebhookText truncate=%q", got)
	}
	if got := firstTruthy("", nil, "fallback"); got != "fallback" {
		t.Errorf("firstTruthy=%#v", got)
	}
}

func TestXMLAndRadarSVG(t *testing.T) {
	dims := []map[string]any{
		{"label": "上传", "score": json.Number("10"), "displayScore": json.Number("9")},
		{"label": "下载", "score": json.Number("5")},
		{"label": "分享率", "score": json.Number("7")},
		{"label": "做种", "score": json.Number("3")},
		{"label": "魔力", "score": json.Number("11")},
		{"label": "活跃", "score": json.Number("-2")},
	}
	svg := buildRadarSVG(dims)
	mustContain(t, svg, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 198 198" width="198" height="198">`)
	if n := strings.Count(svg, "<polygon"); n != 5 {
		t.Fatalf("期望 5 个 polygon（4 环 + 1 数值），实际=%d", n)
	}
	if n := strings.Count(svg, "<line "); n != 6 {
		t.Fatalf("期望 6 条轴线，实际=%d", n)
	}
	if n := strings.Count(svg, "<circle "); n != 7 {
		t.Fatalf("期望 7 个圆（6 点 + 中心），实际=%d", n)
	}
	mustContain(t, svg, `points="99.00,43.00`)
	mustContain(t, svg, `fill="#f5f5f5" fill-opacity="0.35"`)
	mustContain(t, svg, `>上传 9</text>`)
	mustContain(t, svg, `>魔力 11</text>`)
	mustContain(t, svg, `>活跃 0</text>`)
	// 标签转义
	escaped := buildRadarSVG([]map[string]any{{"label": `<a&b>"'`, "score": 1}})
	mustContain(t, escaped, `&lt;a&amp;b&gt;&quot;&apos; 1`)
	if got := xmlEscape(`<x>&"'`); got != `&lt;x&gt;&amp;&quot;&apos;` {
		t.Errorf("xmlEscape=%q", got)
	}
	if got := buildRadarSVG(nil); got != "" {
		t.Errorf("空维度应返回空 SVG，实际=%q", got)
	}
}

func TestMonthDaysCalendar(t *testing.T) {
	dec := monthDaysCalendar(2026, 12)
	wantDec := [][]int{
		{0, 0, 1, 2, 3, 4, 5},
		{6, 7, 8, 9, 10, 11, 12},
		{13, 14, 15, 16, 17, 18, 19},
		{20, 21, 22, 23, 24, 25, 26},
		{27, 28, 29, 30, 31, 0, 0},
	}
	if len(dec) != len(wantDec) {
		t.Fatalf("2026-12 周数=%d，期望 %d", len(dec), len(wantDec))
	}
	for i := range dec {
		for j := range dec[i] {
			if dec[i][j] != wantDec[i][j] {
				t.Fatalf("2026-12 week %d=%v，期望 %v", i, dec[i], wantDec[i])
			}
		}
	}
	feb := monthDaysCalendar(2024, 2)
	if len(feb) != 5 || feb[0][4] != 1 || feb[4][4] != 29 {
		t.Fatalf("2024-02 日历异常: %v", feb)
	}
	feb2026 := monthDaysCalendar(2026, 2)
	if len(feb2026) != 4 || feb2026[0][0] != 1 || feb2026[3][6] != 28 {
		t.Fatalf("2026-02 日历异常: %v", feb2026)
	}
}
