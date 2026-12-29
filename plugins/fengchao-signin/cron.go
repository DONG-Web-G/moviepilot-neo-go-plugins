package main

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 本文件实现上游 APScheduler 3.x 的 CronTrigger.from_crontab 语义（分 时 日 月 周），
// 以及把它转换成宿主可执行的“数字 Vixie 超集表达式”的适配层。
//
// 语义依据（APScheduler 3.11.3，MoviePilot V3.4 依赖）：
//   - 数字星期 0=周一 … 6=周日，7 非法（from_crontab 明确警告 historical mistake）；
//   - 月/周英文名称大小写不敏感；名称与数字不可混用；名称不支持步长；
//   - 所有字段逐项求值、全部命中才触发，DOM 与 DOW 同时受限时是 AND（Vixie 是 OR）；
//   - DOM 支持单独的 last（LastDayOfMonthExpression），可与其它 DOM 子表达式逗号并列；
//   - 校验规则见 expressions.py/fields.py：AllExpression 的 step 必须 >0 且 <= MAX-MIN；
//     RangeExpression 需 first>=MIN、last<=MAX、first<=last、step<=(last 或 MAX)-first；
//     from_crontab 按空白切成 5 段，因此不支持带空格的 "1st mon" 等写法。
//   - 有意收紧（与 3.11.3 源码的边界差异）：其 MonthRangeExpression / WeekdayRangeExpression /
//     LastDayOfMonthExpression 正则未锚定，from_crontab 实际会按前缀接受 mon-5（=mon）、
//     jan/2（=jan）、mon-fri/2（=mon-fri）、last/2（=last）等；本实现按审计/任务约定判为非法并回退默认。
//
// 宿主 v1.0.17 的 pluginhost/cron.go 已补齐英文名称（jan..dec/sun..sat）、严格步长/混用校验、
// pluginsdk.ValidateCronExpr 与非法表达式错误可见性，但仍坚持单一标准 5 段 Vixie 语义
// （0/7=周日、1=周一、DOM/DOW 同时受限时 OR），不提供 APScheduler 兼容模式或结构化 Trigger。
// 因此这里仍生成一个“宿主超集”数字表达式交给宿主触发，再由插件用 APScheduler 匹配器过滤。

// apsFieldSpec 描述单个 Cron 字段的合法范围与可用的英文名称表。
type apsFieldSpec struct {
	name      string
	min       int
	max       int
	allowLast bool
	names     map[string]int
}

var (
	apsMonthNames = map[string]int{
		"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
		"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
	}
	// APScheduler 3.x 的 WEEKDAYS 顺序：mon=0 … sun=6（不是 Vixie 的 0=周日）。
	apsWeekdayNames = map[string]int{
		"mon": 0, "tue": 1, "wed": 2, "thu": 3, "fri": 4, "sat": 5, "sun": 6,
	}

	apsAllRe       = regexp.MustCompile(`^\*(?:/(\d+))?$`)
	apsRangeRe     = regexp.MustCompile(`^(\d+)(?:-(\d+))?(?:/(\d+))?$`)
	apsNameRangeRe = regexp.MustCompile(`(?i)^([a-z]+)(?:-([a-z]+))?$`)
	apsLastRe      = regexp.MustCompile(`(?i)^last$`)
)

type apsCronExprKind int

const (
	apsExprAll apsCronExprKind = iota
	apsExprRange
	apsExprLastDay
)

// apsCronExpr 是 Cron 字段中的一个子表达式。
type apsCronExpr struct {
	kind  apsCronExprKind
	first int
	last  int // -1 表示未指定（RangeExpression 直到字段最大值）
	step  int // 0 表示未指定步长
}

// apsCronField 是一个 Cron 字段的逗号子表达式列表。
type apsCronField struct {
	exprs []apsCronExpr
}

// apsCronSpec 是 APScheduler 兼容的 5 段 Cron 表达式。
type apsCronSpec struct {
	minutes  apsCronField
	hours    apsCronField
	days     apsCronField
	months   apsCronField
	weekdays apsCronField
}

// parseAPSCron 按 CronTrigger.from_crontab 的规则解析并校验 5 段表达式。
func parseAPSCron(expr string) (*apsCronSpec, error) {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron 表达式必须为 5 段（分 时 日 月 周），实际 %d 段", len(fields))
	}
	minutes, err := parseAPSField(fields[0], apsFieldSpec{name: "minute", min: 0, max: 59})
	if err != nil {
		return nil, fmt.Errorf("分钟段错误: %w", err)
	}
	hours, err := parseAPSField(fields[1], apsFieldSpec{name: "hour", min: 0, max: 23})
	if err != nil {
		return nil, fmt.Errorf("小时段错误: %w", err)
	}
	days, err := parseAPSField(fields[2], apsFieldSpec{name: "day", min: 1, max: 31, allowLast: true})
	if err != nil {
		return nil, fmt.Errorf("日段错误: %w", err)
	}
	months, err := parseAPSField(fields[3], apsFieldSpec{name: "month", min: 1, max: 12, names: apsMonthNames})
	if err != nil {
		return nil, fmt.Errorf("月段错误: %w", err)
	}
	weekdays, err := parseAPSField(fields[4], apsFieldSpec{name: "day_of_week", min: 0, max: 6, names: apsWeekdayNames})
	if err != nil {
		return nil, fmt.Errorf("周段错误: %w", err)
	}
	return &apsCronSpec{minutes: minutes, hours: hours, days: days, months: months, weekdays: weekdays}, nil
}

// parseAPSField 解析单个字段；子表达式按 APScheduler 的编译器优先级依次尝试。
func parseAPSField(raw string, spec apsFieldSpec) (apsCronField, error) {
	var field apsCronField
	for _, part := range strings.Split(raw, ",") {
		expr, err := parseAPSExpr(strings.TrimSpace(part), spec)
		if err != nil {
			return apsCronField{}, err
		}
		field.exprs = append(field.exprs, expr)
	}
	if len(field.exprs) == 0 {
		return apsCronField{}, fmt.Errorf("字段 %s 为空", spec.name)
	}
	return field, nil
}

func parseAPSExpr(part string, spec apsFieldSpec) (apsCronExpr, error) {
	if part == "" {
		return apsCronExpr{}, fmt.Errorf("字段 %s 存在空子表达式", spec.name)
	}
	// AllExpression: * 或 */step
	if m := apsAllRe.FindStringSubmatch(part); m != nil {
		step := 0
		if m[1] != "" {
			parsed, err := parseCronInt(m[1])
			if err != nil || parsed <= 0 {
				return apsCronExpr{}, fmt.Errorf("字段 %s 的步长 %q 非法（必须大于 0）", spec.name, part)
			}
			if parsed > spec.max-spec.min {
				return apsCronExpr{}, fmt.Errorf("字段 %s 的步长 %q 超过字段跨度 %d", spec.name, part, spec.max-spec.min)
			}
			step = parsed
		}
		return apsCronExpr{kind: apsExprAll, step: step}, nil
	}
	// RangeExpression: first[-last][/step]（纯数字）
	if m := apsRangeRe.FindStringSubmatch(part); m != nil {
		first, err := parseCronInt(m[1])
		if err != nil {
			return apsCronExpr{}, fmt.Errorf("字段 %s 的数值 %q 非法", spec.name, part)
		}
		last := -1
		if m[2] != "" {
			parsed, err := parseCronInt(m[2])
			if err != nil {
				return apsCronExpr{}, fmt.Errorf("字段 %s 的范围 %q 非法", spec.name, part)
			}
			last = parsed
		}
		step := 0
		if m[3] != "" {
			parsed, err := parseCronInt(m[3])
			if err != nil || parsed <= 0 {
				return apsCronExpr{}, fmt.Errorf("字段 %s 的步长 %q 非法（必须大于 0）", spec.name, part)
			}
			step = parsed
		}
		// RangeExpression.__init__: last 与 step 都缺省时 last=first。
		if last < 0 && step == 0 {
			last = first
		}
		if last >= 0 && first > last {
			return apsCronExpr{}, fmt.Errorf("字段 %s 的范围 %q 起始值大于结束值", spec.name, part)
		}
		if first < spec.min {
			return apsCronExpr{}, fmt.Errorf("字段 %s 的值 %q 小于最小值 %d", spec.name, part, spec.min)
		}
		if last >= 0 && last > spec.max {
			return apsCronExpr{}, fmt.Errorf("字段 %s 的值 %q 超过最大值 %d", spec.name, part, spec.max)
		}
		if step > 0 {
			upper := spec.max
			if last > 0 {
				// Python 使用 `(self.last or MAX) - self.first`：显式 last=0
				// 是 falsy，校验跨度按字段最大值计算（匹配仍受 last=0 限制）。
				upper = last
			}
			// validate_range: step <= (last or MAX) - first。
			// 若 first 超过 MAX 且带步长，upper-first 为负，同样会在这里被拒绝。
			if step > upper-first {
				return apsCronExpr{}, fmt.Errorf("字段 %s 的步长 %q 超过范围跨度 %d", spec.name, part, upper-first)
			}
		}
		return apsCronExpr{kind: apsExprRange, first: first, last: last, step: step}, nil
	}
	// MonthRangeExpression / WeekdayRangeExpression：英文名称，不支持步长。
	if spec.names != nil {
		if m := apsNameRangeRe.FindStringSubmatch(part); m != nil {
			first, ok := spec.names[strings.ToLower(m[1])]
			if !ok {
				return apsCronExpr{}, fmt.Errorf("字段 %s 的名称 %q 非法", spec.name, part)
			}
			last := first
			if m[2] != "" {
				parsed, ok := spec.names[strings.ToLower(m[2])]
				if !ok {
					return apsCronExpr{}, fmt.Errorf("字段 %s 的名称 %q 非法", spec.name, part)
				}
				last = parsed
			}
			if first > last {
				return apsCronExpr{}, fmt.Errorf("字段 %s 的范围 %q 起始值大于结束值", spec.name, part)
			}
			return apsCronExpr{kind: apsExprRange, first: first, last: last, step: 0}, nil
		}
	}
	// LastDayOfMonthExpression：仅日字段支持，且必须是单独子表达式。
	if spec.allowLast && apsLastRe.MatchString(part) {
		return apsCronExpr{kind: apsExprLastDay}, nil
	}
	return apsCronExpr{}, fmt.Errorf("字段 %s 无法识别的表达式 %q", spec.name, part)
}

// parseCronInt 解析无符号十进制整数；溢出与非法字符都返回错误（对应 Python 的任意精度校验）。
func parseCronInt(text string) (int, error) {
	if text == "" {
		return 0, fmt.Errorf("空数字")
	}
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return 0, fmt.Errorf("非法数字 %q", text)
		}
	}
	value, err := strconv.Atoi(text)
	if err != nil {
		return 0, err
	}
	return value, nil
}

// matches 判断时间 t 所在分钟是否命中该表达式；秒被忽略（Cron 精确到分钟）。
func (s *apsCronSpec) matches(t time.Time) bool {
	if !s.minutes.match(t.Minute(), 0, 59, 0) {
		return false
	}
	if !s.hours.match(t.Hour(), 0, 23, 0) {
		return false
	}
	if !s.months.match(int(t.Month()), 1, 12, 0) {
		return false
	}
	if !s.weekdays.match(apsWeekdayValue(t), 0, 6, 0) {
		return false
	}
	return s.days.match(t.Day(), 1, 31, monthLastDay(t.Year(), int(t.Month())))
}

// matchesDate 只判断日期级字段（月、日、周），供 next 计算做按日跳转。
func (s *apsCronSpec) matchesDate(t time.Time) bool {
	if !s.months.match(int(t.Month()), 1, 12, 0) {
		return false
	}
	if !s.weekdays.match(apsWeekdayValue(t), 0, 6, 0) {
		return false
	}
	return s.days.match(t.Day(), 1, 31, monthLastDay(t.Year(), int(t.Month())))
}

func (f apsCronField) match(value, minVal, maxVal, lastDay int) bool {
	for _, expr := range f.exprs {
		if expr.matches(value, minVal, maxVal, lastDay) {
			return true
		}
	}
	return false
}

func (e apsCronExpr) matches(value, minVal, maxVal, lastDay int) bool {
	switch e.kind {
	case apsExprAll:
		if e.step == 0 {
			return true
		}
		return value >= minVal && value <= maxVal && (value-minVal)%e.step == 0
	case apsExprRange:
		last := e.last
		if last < 0 {
			last = maxVal
		}
		if value < e.first || value > last {
			return false
		}
		if e.step == 0 {
			return true
		}
		return (value-e.first)%e.step == 0
	case apsExprLastDay:
		return lastDay > 0 && value == lastDay
	}
	return false
}

// apsWeekdayValue 把 Go 的周日=0 映射为 APScheduler 3.x 的周一=0 … 周日=6。
func apsWeekdayValue(t time.Time) int {
	return (int(t.Weekday()) + 6) % 7
}

// monthLastDay 返回指定年月的最后一天。
func monthLastDay(year, month int) int {
	return time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// next 返回严格晚于 after 所属分钟的下一次 APScheduler 命中时间，找不到时返回零值。
// 遍历按日跳转、日内按小时/分钟跳过，避免逐分钟扫描多年。
func (s *apsCronSpec) next(after time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.Local
	}
	t := after.In(loc).Truncate(time.Minute).Add(time.Minute)
	// 最长间隔是闰日（如 2096→2104，约 8 年），留一年余量。
	limit := t.AddDate(9, 0, 0)
	for t.Before(limit) {
		if !s.matchesDate(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		for hour := t.Hour(); hour < 24; hour++ {
			if !s.hours.match(hour, 0, 23, 0) {
				continue
			}
			startMinute := 0
			if hour == t.Hour() {
				startMinute = t.Minute()
			}
			for minute := startMinute; minute < 60; minute++ {
				if s.minutes.match(minute, 0, 59, 0) {
					candidate := time.Date(t.Year(), t.Month(), t.Day(), hour, minute, 0, 0, loc)
					// 夏令时跳过的本地时间会被 time.Date 归一化到其它时刻；只有真正命中才返回。
					if s.matches(candidate) {
						return candidate
					}
				}
			}
		}
		t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
	}
	return time.Time{}
}

// hostExpr 生成宿主可执行的数字 Vixie 超集表达式。
//
//   - 分/时/月：把 APScheduler 字段求值为具体数字集合，全集写成 *；
//   - 日与周同时受限时（即各自都有实际限制）：宿主周字段写 *，仅按日集合触发，由插件过滤 DOW；
//     否则按受限字段映射；
//   - 星期的数字映射：APScheduler 0=周一..6=周日 → 宿主 1=周一..6=周六、0=周日；
//   - DOM 含 last 时把 28-31 并入（宿主无法表达“最后一天”），由插件精确过滤；
//     若 DOM 集合覆盖 1..31，则视为无限制。
//
// 生成结果只含数字、*、逗号与空格，宿主 v1.0.17 严格校验可直接通过；宿主按 Vixie 语义触发，
// 可能比 APScheduler 多触发（超集），但绝不会漏掉 APScheduler 会触发的时刻。
func (s *apsCronSpec) hostExpr() string {
	minutes := apsFieldValues(s.minutes, 0, 59, 0)
	hours := apsFieldValues(s.hours, 0, 23, 0)
	months := apsFieldValues(s.months, 1, 12, 0)

	daySet := make(map[int]bool)
	for day := 1; day <= 31; day++ {
		if s.days.match(day, 1, 31, 0) {
			daySet[day] = true
		}
	}
	hasLast := false
	for _, expr := range s.days.exprs {
		if expr.kind == apsExprLastDay {
			hasLast = true
			break
		}
	}
	if hasLast {
		// last 无法用宿主表达式表达，放宽到 28-31；插件会再判断是否真的最后一天。
		for day := 28; day <= 31; day++ {
			daySet[day] = true
		}
	}
	dayAll := len(daySet) == 31

	dowAPS := apsFieldValues(s.weekdays, 0, 6, 0)
	dowAll := len(dowAPS) == 7
	hostDOW := make([]int, 0, len(dowAPS))
	for _, value := range dowAPS {
		hostDOW = append(hostDOW, (value+1)%7) // 0(Mon)→1 … 5(Sat)→6, 6(Sun)→0
	}
	sort.Ints(hostDOW)

	domField := "*"
	dowField := "*"
	switch {
	case dayAll && dowAll:
		// 两者都无限制。
	case dayAll:
		dowField = joinCronValues(hostDOW)
	case dowAll:
		domField = joinCronValues(sortedMapKeys(daySet))
	default:
		// DOM 与 DOW 都受限：APScheduler 是 AND。让宿主只在 DOM 候选日触发（超集），
		// 避免宿主 Vixie 的 OR 语义把 DOW 命中日记也触发；DOW 交由插件过滤。
		domField = joinCronValues(sortedMapKeys(daySet))
	}
	return strings.Join([]string{
		formatCronValues(minutes, 0, 59),
		formatCronValues(hours, 0, 23),
		domField,
		formatCronValues(months, 1, 12),
		dowField,
	}, " ")
}

// apsFieldValues 枚举字段在 [minVal, maxVal] 内命中的具体值（忽略 last 语义，由调用方处理）。
func apsFieldValues(field apsCronField, minVal, maxVal, lastDay int) []int {
	out := make([]int, 0, maxVal-minVal+1)
	for value := minVal; value <= maxVal; value++ {
		if field.match(value, minVal, maxVal, lastDay) {
			out = append(out, value)
		}
	}
	return out
}

func sortedMapKeys(values map[int]bool) []int {
	out := make([]int, 0, len(values))
	for value := range values {
		out = append(out, value)
	}
	sort.Ints(out)
	return out
}

// formatCronValues 把完整字段值集合格式化为宿主可解析的字段；覆盖整个合法区间时用 *。
func formatCronValues(values []int, minVal, maxVal int) string {
	if len(values) == maxVal-minVal+1 {
		return "*"
	}
	return joinCronValues(values)
}

// joinCronValues 把值集合格式化为逗号分隔的数字列表；空集合回退 *。
func joinCronValues(values []int) string {
	if len(values) == 0 {
		return "*"
	}
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, strconv.Itoa(value))
	}
	return strings.Join(parts, ",")
}
