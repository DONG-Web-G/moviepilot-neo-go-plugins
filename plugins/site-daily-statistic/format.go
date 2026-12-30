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

// formatCompactSize 复刻 MoviePilot StringUtils.str_filesize（v3 源实现为
// app/foundation/size.py 的 format_compact_size，默认 precision=2）：
// 0→0B、1023→1023B、1024→1.0K、1536→1.5K、1024*1024→1.0M。
// 小于 1K 时按整数字节显示（与上游证据示例一致），超过阈值时使用
// bisect_left(thresholds, size)-1 的区间语义并四舍五入到 2 位。
func formatCompactSize(size int64) string {
	if size <= 0 {
		if size == 0 {
			return "0B"
		}
		return "0B"
	}
	idx := 0
	for idx < len(sizeThresholds) && sizeThresholds[idx] < size {
		idx++
	}
	if idx == 0 {
		return strconv.FormatInt(size, 10) + "B"
	}
	unit := idx - 1
	value := float64(size) / float64(sizeThresholds[unit]+1)
	rounded := roundToEven(value, 2)
	return formatPyFloat(rounded) + sizeUnits[unit]
}

// formatPyFloat 按 Python round(x, n) 后 f"{x}" 的显示习惯输出浮点数：
// 1.0→"1.0"、1.5→"1.5"、1.25→"1.25"、0.0→"0.0"。
func formatPyFloat(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "0.0"
	}
	if v == 0 {
		v = 0 // 归一化 -0
	}
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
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

// formatRatio 复刻详情页对 ratio 的文本展示：0 显示 "0"，其余尽量保留
// Python float 的显示形态（整数补 ".0"）。
func formatRatio(ratio float64) string {
	if ratio == 0 {
		return "0"
	}
	if math.IsNaN(ratio) || math.IsInf(ratio, 0) {
		return "0"
	}
	if ratio == math.Trunc(ratio) {
		return strconv.FormatFloat(ratio, 'f', 1, 64)
	}
	return strconv.FormatFloat(ratio, 'f', -1, 64)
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

func roundToEven(v float64, digits int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	factor := math.Pow10(digits)
	return math.RoundToEven(v*factor) / factor
}

func formatSiteUsername(v string) string {
	if strings.TrimSpace(v) == "" {
		return "未知"
	}
	return v
}

func formatSiteLevel(v string) string {
	if strings.TrimSpace(v) == "" {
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
