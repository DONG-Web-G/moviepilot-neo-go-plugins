package main

import (
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// formatCompactSize 复刻 MoviePilot StringUtils.str_filesize 的紧凑容量格式
// （MoviePilot V3 app/foundation/size.py format_compact_size(precision=2) 的历史行为）：
// 阈值使用 1024^n - 1，单位 K/M/G/T，小于 1024 显示 "N.0B"；常见如 500GB→465.66G。
//
// 与 V3 的入口行为保持一致（app/foundation/size.py:42-84 先对 str(size) 做数字判断）：
//   - Python 对 float 使用科学计数法时（|x| >= 1e16 或 0 < |x| < 1e-4）不进入数值阈值分支，
//     而是把 str(size) 原样追加 "B"（如 1e16 → "1e+16B"）；
//   - 负数因 "-" 使 isdigit() 为 False，同样原样追加 "B"（如 -1024.0 → "-1024.0B"）；
//   - 正常数值用 Python round(x, 2)（银行家舍入）保留 2 位，再按 str(float) 输出。
func formatCompactSize(size float64) string {
	if math.IsNaN(size) {
		// Python str(float('nan')) 不满足 isdigit 且无 KMGTP，结果为 "nanB"。
		return "nanB"
	}
	if math.IsInf(size, 1) {
		return "infB"
	}
	if math.IsInf(size, -1) {
		return "-infB"
	}
	abs := math.Abs(size)
	if size < 0 || math.Signbit(size) || abs >= 1e16 || (size != 0 && abs < 1e-4) {
		return pythonFloatEntryString(size) + "B"
	}
	limits := []float64{1023, 1024*1024 - 1, 1024*1024*1024 - 1, 1024*1024*1024*1024 - 1}
	units := []string{"K", "M", "G", "T"}
	idx := sort.Search(len(limits), func(i int) bool { return limits[i] >= size })
	if idx == 0 {
		return formatPythonFloat(size) + "B"
	}
	index := idx - 1
	value := size / (limits[index] + 1)
	// Python round(value, 2) 是银行家舍入；math.Round 是四舍五入且先乘 100 会二次舍入
	// （例如 1152B：上游 1.12K，math.Round 得到 1.13K）。Go 的 FormatFloat 按正确舍入的
	// ties-to-even 输出 2 位小数，与 Python round 一致。
	rounded := roundDecimal2LikePython(value)
	return formatPythonFloat(rounded) + units[index]
}

// roundDecimal2LikePython 用 Python round(v, 2) 的银行家舍入语义把 v 保留 2 位小数。
func roundDecimal2LikePython(v float64) float64 {
	s := strconv.FormatFloat(v, 'f', 2, 64)
	if rounded, err := strconv.ParseFloat(s, 64); err == nil {
		return rounded
	}
	return math.Round(v*100) / 100
}

// pythonFloatEntryString 复刻 Python str(float) 在 format_compact_size 入口的表示：
// 科学计数法阈值（|x| >= 1e16 或 0 < |x| < 1e-4）之外使用定点表示并保留 ".0"。
func pythonFloatEntryString(size float64) string {
	abs := math.Abs(size)
	if abs >= 1e16 || (size != 0 && abs < 1e-4) {
		// Go 'g' 的最短往返表示与 Python repr 的指数写法一致（如 1e+16、9.223372036854776e+18）。
		return strconv.FormatFloat(size, 'g', -1, 64)
	}
	return formatPythonFloat(size)
}

// formatPythonFloat 近似 Python str(float)：整数值保留 ".0"（如 1.0、50.0）。
func formatPythonFloat(v float64) string {
	if math.IsNaN(v) {
		return "nan"
	}
	if math.IsInf(v, 1) {
		return "inf"
	}
	if math.IsInf(v, -1) {
		return "-inf"
	}
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

// formatSizeValue 对应上游 _size：先用 rules.py parse_size 解析（十进制/二进制单位），
// 再用 MoviePilot 紧凑格式显示；缺失/非法显示“数据不足”。
func formatSizeValue(value any) string {
	if value == nil {
		return "数据不足"
	}
	parsed, ok := parseSizeValue(value)
	if !ok {
		return "数据不足"
	}
	return formatCompactSize(parsed)
}

// formatNumberValue 对应上游 _number：f"{float(value):,.2f}"；缺失/非法显示“数据不足”。
func formatNumberValue(value any) string {
	if value == nil {
		return "数据不足"
	}
	v, ok := pyFloatTarget(value)
	if !ok {
		return "数据不足"
	}
	if math.IsNaN(v) {
		return "nan"
	}
	if math.IsInf(v, 1) {
		return "inf"
	}
	if math.IsInf(v, -1) {
		return "-inf"
	}
	s := strconv.FormatFloat(v, 'f', 2, 64)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	parts := strings.SplitN(s, ".", 2)
	intPart := parts[0]
	var b strings.Builder
	for i, r := range intPart {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	out := b.String()
	if len(parts) == 2 {
		out += "." + parts[1]
	}
	if neg {
		out = "-" + out
	}
	return out
}

// formatDurationRequirement 对应上游 _duration：去掉 P，Y/M/W/D 转中文。
func formatDurationRequirement(value any) string {
	// 上游 _duration：if not value → "无"，str(value).removeprefix("P") 不去除首尾空白。
	if !truthyAny(value) {
		return "无"
	}
	text := valueString(value)
	text = strings.TrimPrefix(text, "P")
	text = strings.ReplaceAll(text, "Y", "年")
	text = strings.ReplaceAll(text, "M", "月")
	text = strings.ReplaceAll(text, "W", "周")
	text = strings.ReplaceAll(text, "D", "天")
	return text
}

// membershipWeeks 对应上游 _membership_weeks：入站至今完整周数。
func membershipWeeks(joinAt string, now time.Time) string {
	if strings.TrimSpace(joinAt) == "" {
		return "数据不足"
	}
	if now.IsZero() {
		now = time.Now()
	}
	// 上游使用 datetime.fromisoformat，不接受斜杠分隔的日期。
	if strings.Contains(joinAt, "/") {
		return "数据不足"
	}
	joined, ok := parseDateTime(joinAt, now.Location())
	if !ok {
		return "数据不足"
	}
	elapsed := now.Sub(joined)
	if elapsed < 0 {
		return "数据不足"
	}
	days := int(elapsed / (24 * time.Hour))
	return strconv.Itoa(days/7) + "周"
}

// snapshotStale 复刻上游 _snapshot_is_stale 的可用部分：无快照、更新时间缺失/非法、
// 或快照日期距今超过 7 个自然日。Neo 的 ListSiteUserData 不暴露 err_msg，无法表达
// “最近一次刷新失败”；该差异见 README。
func snapshotStale(user *User, now time.Time) bool {
	// 上游 _snapshot_is_stale：err_msg 非空立即陈旧，只按 %Y-%m-%d 解析 updated_day，
	// 超过 7 个自然日陈旧（不放宽为斜杠日期）。
	if user == nil || user.ErrMsg != "" {
		return true
	}
	if now.IsZero() {
		now = time.Now()
	}
	snapshotDay, ok := parseStrictSnapshotDay(user.UpdatedDay, now.Location())
	if !ok {
		return true
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	return snapshotDay.AddDate(0, 0, 7).Before(today)
}

func parseStrictSnapshotDay(text string, loc *time.Location) (time.Time, bool) {
	if loc == nil {
		loc = time.Local
	}
	parts := strings.Split(text, "-")
	if len(parts) != 3 || len(parts[0]) != 4 || len(parts[1]) < 1 || len(parts[1]) > 2 || len(parts[2]) < 1 || len(parts[2]) > 2 {
		return time.Time{}, false
	}
	atoi := func(s string) (int, bool) {
		for _, r := range s {
			if r < '0' || r > '9' {
				return 0, false
			}
		}
		n, err := strconv.Atoi(s)
		return n, err == nil
	}
	y, okY := atoi(parts[0])
	m, okM := atoi(parts[1])
	d, okD := atoi(parts[2])
	if !okY || !okM || !okD {
		return time.Time{}, false
	}
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, loc)
	if t.Year() != y || int(t.Month()) != m || t.Day() != d {
		return time.Time{}, false
	}
	return t, true
}

func parseDateOnly(text string, loc *time.Location) (time.Time, bool) {
	if loc == nil {
		loc = time.Local
	}
	for _, layout := range []string{"2006-01-02", "2006/01/02"} {
		if t, err := time.ParseInLocation(layout, strings.TrimSpace(text), loc); err == nil {
			return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc), true
		}
	}
	return time.Time{}, false
}

// safeSiteURL 为 Neo 的 SiteSummary.Domain 生成脱敏站点链接。
// 上游使用 site.url；Neo 只提供 domain，因此以 https://<domain> 回退（协议/端口/路径
// 可能不完全一致，宿主能力缺口见 README）。
func safeSiteURL(domain string) string {
	raw := strings.TrimSpace(domain)
	if raw == "" {
		return ""
	}
	if strings.ContainsAny(raw, " \t\r\n\x00\\") {
		return ""
	}
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u == nil || u.Host == "" || u.User != nil {
			return ""
		}
		if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
			return ""
		}
		u.Scheme = strings.ToLower(u.Scheme)
		u.RawQuery = ""
		u.Fragment = ""
		return u.String()
	}
	if strings.ContainsAny(raw, "@/?#") {
		return ""
	}
	// 兼容已带主机:端口/规范化域名的输入；url.Parse 校验主机非空。
	u, err := url.Parse("https://" + raw)
	if err != nil || u == nil || u.Host == "" {
		return ""
	}
	return u.String()
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func formatGeneratedAt(t time.Time) string {
	if t.IsZero() {
		t = time.Now()
	}
	return t.Format("2006-01-02 15:04:05")
}

func formatErrorList(errs []RuleLoadError) string {
	if len(errs) == 0 {
		return ""
	}
	var parts []string
	for _, e := range errs {
		parts = append(parts, fmt.Sprintf("%s: %s", e.File, e.Err))
	}
	return strings.Join(parts, "; ")
}
