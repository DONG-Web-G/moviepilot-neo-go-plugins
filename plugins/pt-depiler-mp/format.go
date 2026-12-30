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
func formatCompactSize(size float64) string {
	if math.IsNaN(size) {
		return "nan"
	}
	if math.IsInf(size, 1) {
		return "inf"
	}
	if math.IsInf(size, -1) {
		return "-inf"
	}
	limits := []float64{1023, 1024*1024 - 1, 1024*1024*1024 - 1, 1024*1024*1024*1024 - 1}
	units := []string{"K", "M", "G", "T"}
	idx := sort.Search(len(limits), func(i int) bool { return limits[i] >= size })
	if idx == 0 {
		return formatPythonFloat(size) + "B"
	}
	index := idx - 1
	value := size / (limits[index] + 1)
	rounded := math.Round(value*100) / 100
	return formatPythonFloat(rounded) + units[index]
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
	v, ok := valueFloat(value)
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
	text := strings.TrimSpace(valueString(value))
	if text == "" {
		return "无"
	}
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
	if user == nil || len(user.Fields) == 0 && strings.TrimSpace(user.UserLevel) == "" && strings.TrimSpace(user.JoinAt) == "" && strings.TrimSpace(user.UpdatedDay) == "" {
		return true
	}
	if now.IsZero() {
		now = time.Now()
	}
	dayText := strings.TrimSpace(user.UpdatedDay)
	if dayText == "" {
		return true
	}
	snapshotDay, ok := parseDateOnly(dayText, now.Location())
	if !ok {
		return true
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	return snapshotDay.AddDate(0, 0, 7).Before(today)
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
		if u.Scheme != "http" && u.Scheme != "https" {
			return ""
		}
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
