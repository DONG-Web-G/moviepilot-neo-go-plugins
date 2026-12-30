package main

import (
	"math"
	"strconv"
	"strings"
)

var sizeThresholds = []int64{
	1024 - 1,
	1024*1024 - 1,
	1024*1024*1024 - 1,
	1024*1024*1024*1024 - 1,
}

var sizeUnits = []string{"K", "M", "G", "T"}

// formatCompactSize 复刻 MoviePilot V3 StringUtils.str_filesize（等价
// app/foundation/size.py 的 format_compact_size，默认 precision=2）：
// 0→0.0B、1→1.0B、1023→1023.0B、1024→1.0K、1536→1.5K、1024*1024→1.0M。
// 上游先 str(size) 再 float(normalized)：进入数字分支后 <1K 返回
// f"{numeric_size}B"，numeric_size 是 float，因此显示为 N.0B（不是 NB）。
// 负数经 str 后不满足 isdigit()，走字符串分支返回 "<原值>B"（如 -1B）。
// 超过阈值时使用 bisect_left(thresholds, size)-1 的区间语义并四舍五入到 2 位。
func formatCompactSize(size int64) string {
	if size < 0 {
		// 上游负数分支：normalized = str(size)，不含 K/M/G/T 时返回 normalized+"B"。
		return strconv.FormatInt(size, 10) + "B"
	}
	idx := 0
	for idx < len(sizeThresholds) && sizeThresholds[idx] < size {
		idx++
	}
	if idx == 0 {
		return formatPyFloat(float64(size)) + "B"
	}
	unit := idx - 1
	value := float64(size) / float64(sizeThresholds[unit]+1)
	rounded := roundToEven(value, 2)
	return formatPyFloat(rounded) + sizeUnits[unit]
}

// formatPyFloat 复刻 Python str(float)：
// 1.0→"1.0"、1.5→"1.5"、0.0→"0.0"；|v| < 1e-4 或 >= 1e16 时用科学计数法（指数至少两位并带符号，
// 如 1e-05）；NaN/±Inf 为 "nan"/"inf"/"-inf"。
func formatPyFloat(v float64) string {
	if math.IsNaN(v) {
		return "nan"
	}
	if math.IsInf(v, 1) {
		return "inf"
	}
	if math.IsInf(v, -1) {
		return "-inf"
	}
	if v == 0 {
		if math.Signbit(v) {
			return "-0.0"
		}
		return "0.0"
	}
	abs := math.Abs(v)
	if abs >= 1e-4 && abs < 1e16 {
		s := strconv.FormatFloat(v, 'f', -1, 64)
		if !strings.ContainsAny(s, ".eE") {
			s += ".0"
		}
		return s
	}
	return strconv.FormatFloat(v, 'e', -1, 64)
}

// formatGBTotal 返回饼图标题中的 GB 汇总文本。
// 无任何上传/下载站点时上游 sum([])=0（int）→ "0"；有数据时 round(sum,2) 为 float。
func formatGBTotal(sum float64, hasData bool) string {
	if !hasData {
		return "0"
	}
	return formatPyFloat(roundToEven(sum, 2))
}

// gb 复刻 __gb：字节转 GB 并保留 1 位小数。
func gb(size int64) float64 {
	if size == 0 {
		return 0
	}
	return roundToEven(float64(size)/1024/1024/1024, 1)
}

// formatBonus 复刻 f'{float(bonus):,.1f}'。
func formatBonus(bonus float64) string {
	if math.IsNaN(bonus) || math.IsInf(bonus, 0) {
		return "0.0"
	}
	s := strconv.FormatFloat(bonus, 'f', 1, 64)
	return addThousandsSeparators(s)
}

// formatRatio 复刻详情页分享率单元格的展示。上游 get_page 返回数值
// （data.get('ratio') or 0），MoviePilot V3 前端 PageRender.vue 用
// {{ config?.text }} 渲染，等价 JS String(number)：
// - 0 → "0"；
// - 整数不带小数点（2 → "2"，100 → "100"）；
// - 小数取最短十进制（0.85 → "0.85"）；
// - 绝对值在 [1e-6, 1e21) 之外时用 JS 指数形式（1e-7、1e+21）。
// 注意：通知里的分享率使用 Python str(float)，走 formatPyFloat（保留 "2.0"），
// 与页面表格不同。
func formatRatio(ratio float64) string {
	if ratio == 0 {
		return "0"
	}
	if math.IsNaN(ratio) || math.IsInf(ratio, 0) {
		return "0"
	}
	abs := math.Abs(ratio)
	if abs >= 1e-6 && abs < 1e21 {
		return strconv.FormatFloat(ratio, 'f', -1, 64)
	}
	return normalizeJSExponent(strconv.FormatFloat(ratio, 'e', -1, 64))
}

// normalizeJSExponent 将 Go 的指数格式（如 1e-07）调整为 JS String 风格
// （1e-7、1e+21）：指数部分去掉前导零，保留正负号。
func normalizeJSExponent(s string) string {
	i := strings.IndexByte(s, 'e')
	if i < 0 {
		return s
	}
	mant, exp := s[:i], s[i+1:]
	sign := ""
	if len(exp) > 0 && (exp[0] == '+' || exp[0] == '-') {
		sign, exp = exp[:1], exp[1:]
	}
	exp = strings.TrimLeft(exp, "0")
	if exp == "" {
		exp = "0"
	}
	return mant + "e" + sign + exp
}

// formatIntThousands 复刻 f'{"{:,}".format(n)}'。
func formatIntThousands(n int64) string {
	return addThousandsSeparators(strconv.FormatInt(n, 10))
}

func addThousandsSeparators(s string) string {
	sign := ""
	if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		sign = s[:1]
		s = s[1:]
	}
	intPart := s
	frac := ""
	if i := strings.IndexByte(s, '.'); i >= 0 {
		intPart = s[:i]
		frac = s[i:]
	}
	if len(intPart) <= 3 {
		return sign + intPart + frac
	}
	var b strings.Builder
	b.WriteString(sign)
	first := len(intPart) % 3
	if first == 0 {
		first = 3
	}
	b.WriteString(intPart[:first])
	for i := first; i < len(intPart); i += 3 {
		b.WriteByte(',')
		b.WriteString(intPart[i : i+3])
	}
	b.WriteString(frac)
	return b.String()
}

// roundToEven 按 Python round(v, digits) 对 float64 的精确十进制展开做银行家舍入，
// 避免先乘 10^n 引入二次舍入误差（如 2.675 在二进制下略小于 2.675，应舍为 2.67）。
func roundToEven(v float64, digits int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	s := strconv.FormatFloat(v, 'f', digits, 64)
	out, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return v
	}
	return out
}

func formatSiteUsername(v string) string {
	// 上游 `data.get("username") or "未知"`：非空字符串（含空格）均为 truthy。
	if v == "" {
		return "未知"
	}
	return v
}

func formatSiteLevel(v string) string {
	if v == "" {
		return "未知"
	}
	return v
}

func formatSeedingCount(n int) string {
	return strconv.Itoa(n)
}

func formatPageRatio(ratio float64) string {
	return formatRatio(ratio)
}
