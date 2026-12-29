package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// cronSpec 是宿主能够执行的 5 段 Cron 表达式解析结果（数字形式）。
// 上游使用 APScheduler CronTrigger.from_crontab；宿主只接受数字字段，因此
// normalizeCronExpr 在把配置交给宿主前会把英文月/周缩写转成数字，其余写法保持一致。
type cronSpec struct {
	minutes  map[int]bool
	hours    map[int]bool
	days     map[int]bool
	months   map[int]bool
	weekdays map[int]bool
	domWild  bool
	dowWild  bool
}

var cronMonthNames = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var cronWeekdayNames = map[string]int{
	"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
}

// normalizeCronExpr 将 APScheduler 可接受的月/周英文缩写替换为数字，返回可交给宿主的 5 段表达式。
func normalizeCronExpr(expr string) (string, error) {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return "", fmt.Errorf("cron 表达式必须为 5 段（分 时 日 月 周），实际 %d 段", len(fields))
	}
	months, err := normalizeCronFieldNames(fields[3], cronMonthNames)
	if err != nil {
		return "", err
	}
	weekdays, err := normalizeCronFieldNames(fields[4], cronWeekdayNames)
	if err != nil {
		return "", err
	}
	return strings.Join([]string{fields[0], fields[1], fields[2], months, weekdays}, " "), nil
}

func normalizeCronFieldNames(field string, names map[string]int) (string, error) {
	// 保留步长与范围符号，只替换纯英文 token。
	var out []string
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return "", fmt.Errorf("空子段")
		}
		step := ""
		if idx := strings.IndexByte(part, '/'); idx >= 0 {
			step = part[idx:]
			part = part[:idx]
		}
		replaced, err := replaceCronNameToken(part, names)
		if err != nil {
			return "", err
		}
		out = append(out, replaced+step)
	}
	return strings.Join(out, ","), nil
}

func replaceCronNameToken(token string, names map[string]int) (string, error) {
	low := strings.ToLower(strings.TrimSpace(token))
	if v, ok := names[low]; ok {
		return strconv.Itoa(v), nil
	}
	if idx := strings.IndexByte(low, '-'); idx >= 0 {
		a, errA := replaceCronNameToken(low[:idx], names)
		b, errB := replaceCronNameToken(low[idx+1:], names)
		if errA != nil || errB != nil {
			return "", fmt.Errorf("非法 cron 子段 %q", token)
		}
		return a + "-" + b, nil
	}
	if low == "*" {
		return "*", nil
	}
	for _, r := range low {
		if r < '0' || r > '9' {
			return "", fmt.Errorf("非法 cron 子段 %q", token)
		}
	}
	return low, nil
}

// parseCronExpr 解析规范化后的 5 段数字 Cron 表达式。
func parseCronExpr(expr string) (*cronSpec, error) {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron 表达式必须为 5 段（分 时 日 月 周），实际 %d 段", len(fields))
	}
	minutes, err := parseCronField(fields[0], 0, 59)
	if err != nil {
		return nil, fmt.Errorf("分钟段错误: %w", err)
	}
	hours, err := parseCronField(fields[1], 0, 23)
	if err != nil {
		return nil, fmt.Errorf("小时段错误: %w", err)
	}
	days, err := parseCronField(fields[2], 1, 31)
	if err != nil {
		return nil, fmt.Errorf("日段错误: %w", err)
	}
	months, err := parseCronField(fields[3], 1, 12)
	if err != nil {
		return nil, fmt.Errorf("月段错误: %w", err)
	}
	weekdays, err := parseCronField(fields[4], 0, 7)
	if err != nil {
		return nil, fmt.Errorf("周段错误: %w", err)
	}
	if weekdays[7] {
		weekdays[0] = true
	}
	return &cronSpec{
		minutes: minutes, hours: hours, days: days, months: months, weekdays: weekdays,
		domWild: fields[2] == "*", dowWild: fields[4] == "*",
	}, nil
}

func parseCronField(raw string, minVal, maxVal int) (map[int]bool, error) {
	out := make(map[int]bool)
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("空子段")
		}
		step := 1
		rangePart := part
		if idx := strings.IndexByte(part, '/'); idx >= 0 {
			rangePart = part[:idx]
			st, err := strconv.Atoi(part[idx+1:])
			if err != nil || st <= 0 {
				return nil, fmt.Errorf("非法步长 %q", part)
			}
			step = st
		}
		start, end := minVal, maxVal
		if rangePart != "*" {
			if idx := strings.IndexByte(rangePart, '-'); idx >= 0 {
				a, err1 := strconv.Atoi(rangePart[:idx])
				b, err2 := strconv.Atoi(rangePart[idx+1:])
				if err1 != nil || err2 != nil || a < minVal || b > maxVal || a > b {
					return nil, fmt.Errorf("非法范围 %q", part)
				}
				start, end = a, b
			} else {
				v, err := strconv.Atoi(rangePart)
				if err != nil || v < minVal || v > maxVal {
					return nil, fmt.Errorf("非法数值 %q", part)
				}
				start = v
				if !strings.Contains(part, "/") {
					end = v
				}
			}
		}
		for v := start; v <= end; v += step {
			out[v] = true
		}
	}
	return out, nil
}

// matches 判断某一分钟是否命中该 Cron 表达式（与宿主 pluginhost/cron.go 的 Vixie 语义保持一致：
// 日与周同时非通配时按逻辑或匹配）。
func (s *cronSpec) matches(t time.Time) bool {
	if !s.minutes[t.Minute()] || !s.hours[t.Hour()] || !s.months[int(t.Month())] {
		return false
	}
	domMatch := s.days[t.Day()]
	dowMatch := s.weekdays[int(t.Weekday())]
	switch {
	case s.domWild && s.dowWild:
		return true
	case s.domWild:
		return dowMatch
	case s.dowWild:
		return domMatch
	default:
		return domMatch || dowMatch
	}
}

// next 返回 after 之后（严格大于当前分钟）的下一次触发时间，找不到时返回零值。
func (s *cronSpec) next(after time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.Local
	}
	t := after.In(loc).Truncate(time.Minute).Add(time.Minute)
	limit := t.AddDate(5, 0, 0)
	for t.Before(limit) {
		if s.months[int(t.Month())] && s.matches(t) {
			return t
		}
		t = t.Add(time.Minute)
	}
	return time.Time{}
}
