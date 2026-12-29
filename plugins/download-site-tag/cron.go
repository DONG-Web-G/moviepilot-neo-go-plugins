package main

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 本文件实现 APScheduler 3.11.x `CronTrigger.from_crontab()` 的 5 段表达式子集，
// 用于在宿主只支持“数字 Vixie cron”前提下保持上游计划任务语义：
//   - from_crontab 按空白切 5 段（minute hour day month day_of_week），秒固定为 0；
//   - 数字星期 0=周一 ... 6=周日（与标准 Vixie cron 0=周日 不同，7 非法）；
//   - 月份/星期英文名大小写不敏感，名称/范围不支持步长，名称与数字不可混用（mon-5 非法）；
//   - day_of_week 与 day_of_month 同时受限时为 AND（APScheduler 字段逐项匹配）；
//   - day_of_month 额外支持 `last`（当月最后一天）。
//
// 插件把表达式翻译为宿主可执行的数字 Vixie 超集；真正的精确命中由 OnCron 用本文件的
// Matches 再过滤一次，因此宿主表达式只会“多触发”，不会“漏触发”。
//
// 有意差异：APScheduler 的正则未锚定，会容忍 `janfoo`、`lastly` 之类尾随内容；这里按
// 文档化语法严格校验，避免把明显错误静默当成合法表达式。

var (
	apsWeekdayNames = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}
	apsMonthNames   = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}

	apsAllExprRe     = regexp.MustCompile(`^\*(?:/(\d+))?$`)
	apsRangeExprRe   = regexp.MustCompile(`^(\d+)(?:-(\d+))?(?:/(\d+))?$`)
	apsNameRangeRe   = regexp.MustCompile(`(?i)^([a-z]+)(?:-([a-z]+))?$`)
	apsLastDayExprRe = regexp.MustCompile(`(?i)^last$`)

	numericCronFieldRe = regexp.MustCompile(`^[0-9*,\-/]+$`)
)

// apsCronFieldSpec 描述 from_crontab 的单个字段约束（对齐 APScheduler MIN_VALUES/MAX_VALUES）。
type apsCronFieldSpec struct {
	name       string
	min, max   int
	names      []string // nil 表示不允许名称
	nameBase   int      // 月份名从 1 开始，星期名从 0 开始
	allowLast  bool     // 仅 day_of_month 允许 last
	allowNames bool
}

var (
	apsMinuteField = apsCronFieldSpec{name: "minute", min: 0, max: 59}
	apsHourField   = apsCronFieldSpec{name: "hour", min: 0, max: 23}
	apsDayField    = apsCronFieldSpec{name: "day", min: 1, max: 31, allowLast: true}
	apsMonthField  = apsCronFieldSpec{name: "month", min: 1, max: 12, names: apsMonthNames, nameBase: 1, allowNames: true}
	apsDOWField    = apsCronFieldSpec{name: "day_of_week", min: 0, max: 6, names: apsWeekdayNames, nameBase: 0, allowNames: true}
)

// apsCronSchedule 是解析后的 5 段 APScheduler cron 计划。
type apsCronSchedule struct {
	raw     [5]string
	minutes map[int]bool
	hours   map[int]bool
	dom     map[int]bool
	lastDom bool
	months  map[int]bool
	dow     map[int]bool // APScheduler 星期：0=周一 ... 6=周日
	domFull bool         // 日期集合覆盖 1..31
	dowFull bool         // 星期集合覆盖 0..6
}

// parseAPSCronFromCrontab 按 APScheduler `CronTrigger.from_crontab` 的语法解析 5 段表达式。
func parseAPSCronFromCrontab(expr string) (*apsCronSchedule, error) {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return nil, fmt.Errorf("需要 5 段 Cron 表达式，实际 %d 段（%q）", len(fields), expr)
	}
	minutes, _, err := parseAPSField(fields[0], apsMinuteField)
	if err != nil {
		return nil, fmt.Errorf("分钟段错误: %w", err)
	}
	hours, _, err := parseAPSField(fields[1], apsHourField)
	if err != nil {
		return nil, fmt.Errorf("小时段错误: %w", err)
	}
	dom, lastDom, err := parseAPSField(fields[2], apsDayField)
	if err != nil {
		return nil, fmt.Errorf("日段错误: %w", err)
	}
	months, _, err := parseAPSField(fields[3], apsMonthField)
	if err != nil {
		return nil, fmt.Errorf("月段错误: %w", err)
	}
	dow, _, err := parseAPSField(fields[4], apsDOWField)
	if err != nil {
		return nil, fmt.Errorf("周段错误: %w", err)
	}
	return &apsCronSchedule{
		raw:     [5]string{fields[0], fields[1], fields[2], fields[3], fields[4]},
		minutes: minutes,
		hours:   hours,
		dom:     dom,
		lastDom: lastDom,
		months:  months,
		dow:     dow,
		domFull: coversRange(dom, 1, 31),
		dowFull: coversRange(dow, 0, 6),
	}, nil
}

// parseAPSField 解析单个字段的逗号列表；语义对齐 APScheduler expressions.py。
// 返回字段命中的值集合，以及 day_of_month 是否出现 `last`。
func parseAPSField(raw string, spec apsCronFieldSpec) (map[int]bool, bool, error) {
	values := map[int]bool{}
	last := false
	for _, part := range strings.Split(raw, ",") {
		if part == "" {
			return nil, false, fmt.Errorf("%s 段存在空子表达式", spec.name)
		}
		// AllExpression: `*` 或 `*/step`。
		if m := apsAllExprRe.FindStringSubmatch(part); m != nil {
			step := 1
			if m[1] != "" {
				n, err := strconv.Atoi(m[1])
				if err != nil {
					return nil, false, fmt.Errorf("%s 段非法步长 %q", spec.name, part)
				}
				if n == 0 {
					return nil, false, fmt.Errorf("%s 段步长必须大于 0: %q", spec.name, part)
				}
				if n > spec.max-spec.min {
					return nil, false, fmt.Errorf("%s 段步长 %d 超过字段范围 %d: %q", spec.name, n, spec.max-spec.min, part)
				}
				step = n
			}
			for v := spec.min; v <= spec.max; v += step {
				values[v] = true
			}
			continue
		}
		// RangeExpression: `first[-last][/step]`（数字）。
		if m := apsRangeExprRe.FindStringSubmatch(part); m != nil {
			first, err := strconv.Atoi(m[1])
			if err != nil {
				return nil, false, fmt.Errorf("%s 段非法数值 %q", spec.name, part)
			}
			var lastVal *int
			if m[2] != "" {
				n, err := strconv.Atoi(m[2])
				if err != nil {
					return nil, false, fmt.Errorf("%s 段非法范围 %q", spec.name, part)
				}
				lastVal = &n
			}
			step := 0
			if m[3] != "" {
				n, err := strconv.Atoi(m[3])
				if err != nil {
					return nil, false, fmt.Errorf("%s 段非法步长 %q", spec.name, part)
				}
				if n == 0 {
					return nil, false, fmt.Errorf("%s 段步长必须大于 0: %q", spec.name, part)
				}
				step = n
			}
			// 单值（无 last、无 step）在 APScheduler 中等价于 last=first；补上后才能校验上界。
			if lastVal == nil && step == 0 {
				v := first
				lastVal = &v
			}
			// 对齐 RangeExpression/AllExpression.validate_range。
			if first < spec.min {
				return nil, false, fmt.Errorf("%s 段起始值 %d 小于最小值 %d: %q", spec.name, first, spec.min, part)
			}
			if lastVal != nil && *lastVal > spec.max {
				return nil, false, fmt.Errorf("%s 段结束值 %d 大于最大值 %d: %q", spec.name, *lastVal, spec.max, part)
			}
			if lastVal != nil && first > *lastVal {
				return nil, false, fmt.Errorf("%s 段范围起点大于终点: %q", spec.name, part)
			}
			if step > spec.max-spec.min {
				return nil, false, fmt.Errorf("%s 段步长 %d 超过字段范围 %d: %q", spec.name, step, spec.max-spec.min, part)
			}
			// Python `(self.last or MAX_VALUES[field]) - self.first`：last 为 0 时按 MAX 处理。
			rangeUpper := spec.max
			if lastVal != nil && *lastVal != 0 {
				rangeUpper = *lastVal
			}
			if step != 0 && step > rangeUpper-first {
				return nil, false, fmt.Errorf("%s 段步长 %d 超过取值范围 %d: %q", spec.name, step, rangeUpper-first, part)
			}
			effectiveLast := first
			if lastVal != nil {
				effectiveLast = *lastVal
			} else if step != 0 {
				effectiveLast = spec.max
			}
			if step == 0 {
				step = 1
			}
			for v := first; v <= effectiveLast; v += step {
				values[v] = true
			}
			continue
		}
		// MonthRangeExpression / WeekdayRangeExpression：名称或名称范围（不支持步长）。
		if spec.allowNames {
			if m := apsNameRangeRe.FindStringSubmatch(part); m != nil {
				firstIdx := indexOfFold(spec.names, m[1])
				if firstIdx < 0 {
					return nil, false, fmt.Errorf("%s 段非法名称 %q", spec.name, m[1])
				}
				lastIdx := firstIdx
				if m[2] != "" {
					lastIdx = indexOfFold(spec.names, m[2])
					if lastIdx < 0 {
						return nil, false, fmt.Errorf("%s 段非法名称 %q", spec.name, m[2])
					}
				}
				firstNum := spec.nameBase + firstIdx
				lastNum := spec.nameBase + lastIdx
				if firstNum > lastNum {
					return nil, false, fmt.Errorf("%s 段名称范围起点大于终点: %q", spec.name, part)
				}
				for v := firstNum; v <= lastNum; v++ {
					values[v] = true
				}
				continue
			}
		}
		// LastDayOfMonthExpression：仅 day_of_month 的单独 `last`。
		if spec.allowLast && apsLastDayExprRe.MatchString(part) {
			last = true
			continue
		}
		return nil, false, fmt.Errorf("%s 段无法识别表达式 %q", spec.name, part)
	}
	return values, last, nil
}

func indexOfFold(items []string, target string) int {
	for i, item := range items {
		if strings.EqualFold(item, target) {
			return i
		}
	}
	return -1
}

func coversRange(values map[int]bool, min, max int) bool {
	for v := min; v <= max; v++ {
		if !values[v] {
			return false
		}
	}
	return true
}

// Matches 判断 t 所在的本地分钟是否命中计划。秒被忽略（from_crontab 的 second 固定为 0），
// day_of_month 与 day_of_week 同时生效（AND）。
func (s *apsCronSchedule) Matches(t time.Time) bool {
	if s == nil {
		return false
	}
	if !s.minutes[t.Minute()] || !s.hours[t.Hour()] || !s.months[int(t.Month())] {
		return false
	}
	day := t.Day()
	domMatch := s.dom[day]
	if !domMatch && s.lastDom {
		domMatch = day == lastDayOfMonth(t.Year(), int(t.Month()))
	}
	if !domMatch {
		return false
	}
	// Go: Sunday=0, Monday=1 ... Saturday=6；APScheduler: Monday=0 ... Sunday=6。
	apsWeekday := (int(t.Weekday()) + 6) % 7
	return s.dow[apsWeekday]
}

func lastDayOfMonth(year, month int) int {
	return time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// hostVixieExpr 把 APScheduler 计划转换为宿主的数字 Vixie cron 超集：
//   - 分/时/月与纯数字日字段原样保留（宿主数字语法与 APScheduler 数字语法一致）；
//   - 名称字段转数字（月份 jan..dec → 1..12，星期 mon..sun → 0..6 → 映射到宿主星期）；
//   - 星期数字按历史差异映射：APS 0=周一..6=周日 → 宿主 1=周一..6=周六,0=周日；
//   - 日期含 last 时并入 28-31，由 OnCron 精确判断最后一天；
//   - 日期与星期同时受限时宿主星期用 `*`（避免宿主 DOM/DOW 的 OR 语义），由 OnCron 过滤星期；
//   - 全集用 `*`。
func (s *apsCronSchedule) hostVixieExpr() string {
	if s == nil {
		return ""
	}
	minute := s.raw[0]
	hour := s.raw[1]
	dom := s.raw[2]
	month := s.raw[3]
	if s.domFull {
		dom = "*"
	} else if s.lastDom || !numericCronFieldRe.MatchString(dom) {
		dom = formatCronSet(s.hostDOMValues(), 1, 31)
	}
	if !numericCronFieldRe.MatchString(month) {
		month = formatCronSet(s.months, 1, 12)
	}
	dow := "*"
	if s.domFull && !s.dowFull {
		dow = formatCronSet(s.hostDOWValues(), 0, 6)
	}
	return strings.Join([]string{minute, hour, dom, month, dow}, " ")
}

func (s *apsCronSchedule) hostDOMValues() map[int]bool {
	out := make(map[int]bool, len(s.dom)+4)
	for d := range s.dom {
		out[d] = true
	}
	if s.lastDom {
		for d := 28; d <= 31; d++ {
			out[d] = true
		}
	}
	return out
}

func (s *apsCronSchedule) hostDOWValues() map[int]bool {
	out := make(map[int]bool, len(s.dow))
	for d := range s.dow {
		// APS 0=周一..6=周日；宿主 1=周一..6=周六,0=周日。
		out[(d+1)%7] = true
	}
	return out
}

// formatCronSet 把数字集合压缩成宿主可解析的数字表达式：
// 全集 → `*`；连续段 → `a-b`；等差数列（>=3 项）→ `a-b/step`；其余逐个列出。
func formatCronSet(values map[int]bool, min, max int) string {
	vals := make([]int, 0, len(values))
	for v := range values {
		if v >= min && v <= max {
			vals = append(vals, v)
		}
	}
	sort.Ints(vals)
	if len(vals) == 0 {
		return ""
	}
	if coversRange(values, min, max) {
		return "*"
	}
	parts := make([]string, 0, len(vals))
	for i := 0; i < len(vals); {
		// 优先识别“步长 > 1 且至少 3 项”的等差数列，避免把连续段拆开
		// （例如 [1,28,29,30,31] 应得到 1,28-31 而不是 1,28,29-31）。
		if i+2 < len(vals) {
			step := vals[i+1] - vals[i]
			if step > 1 {
				j := i + 1
				for j+1 < len(vals) && vals[j+1]-vals[j] == step {
					j++
				}
				if j-i+1 >= 3 {
					parts = append(parts, fmt.Sprintf("%d-%d/%d", vals[i], vals[j], step))
					i = j + 1
					continue
				}
			}
		}
		// 连续段合并为 a-b。
		j := i
		for j+1 < len(vals) && vals[j+1]-vals[j] == 1 {
			j++
		}
		if j > i {
			parts = append(parts, fmt.Sprintf("%d-%d", vals[i], vals[j]))
		} else {
			parts = append(parts, strconv.Itoa(vals[i]))
		}
		i = j + 1
	}
	return strings.Join(parts, ",")
}
