package main

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

const statsCalendarDays = 30

// statsSummaryCard 是数据统计页顶部的一张指标卡。
type statsSummaryCard struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Sub   string `json:"sub,omitempty"`
}

// statsCalendarDay 是近 N 天签到日历中的一天。
type statsCalendarDay struct {
	Day     string `json:"day"`
	Dom     int    `json:"dom"`
	Weekday int    `json:"weekday"` // 周一=0 ... 周日=6
	State   string `json:"state"`   // success | fail | miss | none
	Reward  int    `json:"reward"`
	Status  string `json:"status,omitempty"`
	IsToday bool   `json:"is_today,omitempty"`
}

// statsModeRow 是按签到模式聚合的统计行。
type statsModeRow struct {
	Mode    string `json:"mode"`
	Label   string `json:"label"`
	Success int    `json:"success"` // 实际成功签到次数（不含「今日已签到」）
	Fail    int    `json:"fail"`
	Days    int    `json:"days"` // 成功签到天数
	Reward  int    `json:"reward"`
}

// statsTriggerRow 是按触发方式聚合的统计行。
type statsTriggerRow struct {
	Trigger string `json:"trigger"`
	Label   string `json:"label"`
	Count   int    `json:"count"`
}

// statsMonthRow 是按月聚合的统计行。
type statsMonthRow struct {
	Month       string `json:"month"`
	SuccessDays int    `json:"success_days"`
	Checkins    int    `json:"checkins"`
	FailDays    int    `json:"fail_days"`
	Reward      int    `json:"reward"`
	Rate        string `json:"rate"`
}

// statsView 是数据统计页的完整数据视图（/state.stats）。
type statsView struct {
	Summary        []statsSummaryCard `json:"summary"`
	SuccessDays    int                `json:"success_days"`
	SuccessCount   int                `json:"success_count"`
	AlreadyCount   int                `json:"already_count"`
	FailDays       int                `json:"fail_days"`
	FailCount      int                `json:"fail_count"`
	RetryCount     int                `json:"retry_count"`
	TotalReward    int                `json:"total_reward"`
	AvgReward      float64            `json:"avg_reward"`
	SuccessRate    int                `json:"success_rate"`
	CurrentStreak  int                `json:"current_streak"`
	LongestStreak  int                `json:"longest_streak"`
	FirstDay       string             `json:"first_day"`
	LastSuccessDay string             `json:"last_success_day"`
	CalendarOffset int                `json:"calendar_offset"`
	Calendar       []statsCalendarDay `json:"calendar"`
	RewardMax      int                `json:"reward_max"`
	Modes          []statsModeRow     `json:"modes"`
	Triggers       []statsTriggerRow  `json:"triggers"`
	Months         []statsMonthRow    `json:"months"`
}

// dayStats 汇总同一天的多条签到记录（可能包含失败后重试成功）。
type dayStats struct {
	day      string
	success  bool
	fail     bool
	reward   int
	status   string
	date     string
	checkins int
	already  int
	failN    int
}

// historySucceeded 判断一条签到记录是否代表当天已签到成功（含「今日已签到」）。
func historySucceeded(h HistoryItem) bool {
	if h.Already {
		return true
	}
	st := strings.TrimSpace(h.Status)
	if st == "" {
		return false
	}
	return strings.Contains(st, "成功") || strings.Contains(st, "完成") || strings.Contains(st, "已签到")
}

// historyFailed 判断一条签到记录是否为失败记录。
func historyFailed(h HistoryItem) bool {
	if historySucceeded(h) {
		return false
	}
	st := strings.TrimSpace(h.Status)
	return strings.Contains(st, "失败") || strings.Contains(st, "异常")
}

// historyDay 取记录的日期（优先 Day，缺失时从 Date 截取）。
func historyDay(h HistoryItem) string {
	day := strings.TrimSpace(h.Day)
	if day == "" {
		d := strings.TrimSpace(h.Date)
		if len(d) >= 10 {
			day = d[:10]
		}
	}
	return day
}

// shiftDay 对 YYYY-MM-DD 做天数偏移；非法日期返回空串。
func shiftDay(day string, delta int) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return ""
	}
	return t.AddDate(0, 0, delta).Format("2006-01-02")
}

func shortDayLabel(day string) string {
	if len(day) >= 10 {
		return day[5:10]
	}
	return day
}

// buildStatsView 从签到历史聚合出数据统计页所需的全部指标。
func buildStatsView(hist []HistoryItem, now time.Time) statsView {
	loc := now.Location()
	todayDate := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	today := todayDate.Format("2006-01-02")

	aggs := map[string]*dayStats{}
	modes := map[string]*statsModeRow{}
	modeDays := map[string]map[string]bool{}
	triggerCounts := map[string]int{}

	ensureMode := func(mode string) *statsModeRow {
		m := normalizeMode(mode)
		if row, ok := modes[m]; ok {
			return row
		}
		row := &statsModeRow{Mode: m, Label: modeLabel(m)}
		modes[m] = row
		modeDays[m] = map[string]bool{}
		return row
	}
	ensureMode("normal")
	ensureMode("gambler")

	failEntries := 0
	retryEntries := 0

	for _, h := range hist {
		day := historyDay(h)
		if _, err := time.Parse("2006-01-02", day); err != nil {
			continue
		}
		a := aggs[day]
		if a == nil {
			a = &dayStats{day: day}
			aggs[day] = a
		}
		// history 为新记录在前：首次遇到即当天最新状态。
		if a.status == "" {
			a.status = strings.TrimSpace(h.Status)
			a.date = strings.TrimSpace(h.Date)
		}
		a.reward += h.Reward

		succeeded := historySucceeded(h)
		failed := historyFailed(h)
		if succeeded {
			a.success = true
			if h.Already {
				a.already++
			} else {
				a.checkins++
			}
		} else if failed {
			a.fail = true
			a.failN++
			failEntries++
		}

		mode := normalizeMode(h.Mode)
		row := ensureMode(mode)
		row.Reward += h.Reward
		if succeeded {
			if !h.Already {
				row.Success++
			}
			modeDays[mode][day] = true
		} else if failed {
			row.Fail++
		}

		trigger := strings.TrimSpace(h.Trigger)
		if trigger == "" {
			trigger = "unknown"
		}
		triggerCounts[trigger]++
		if trigger == "retry" {
			retryEntries++
		}
	}

	// 按天汇总连续签到、成功率、累计收益
	successDays := 0
	alreadyTotal := 0
	checkinsTotal := 0
	totalReward := 0
	failOnlyDays := 0
	firstDay := ""
	lastSuccessDay := ""
	successSet := map[string]bool{}

	for day, a := range aggs {
		if firstDay == "" || day < firstDay {
			firstDay = day
		}
		alreadyTotal += a.already
		checkinsTotal += a.checkins
		totalReward += a.reward
		if a.success {
			successDays++
			successSet[day] = true
			if day > lastSuccessDay {
				lastSuccessDay = day
			}
		} else if a.fail {
			failOnlyDays++
		}
	}

	rate := 0
	if denom := successDays + failOnlyDays; denom > 0 {
		rate = int(math.Round(float64(successDays) * 100 / float64(denom)))
	}
	avgReward := 0.0
	if checkinsTotal > 0 {
		avgReward = math.Round(float64(totalReward)*10/float64(checkinsTotal)) / 10
	}

	// 当前连续：今天已签到则从今天回溯；今天未签到但昨天已签到则不过早断连。
	currentStreak := 0
	if len(successSet) > 0 {
		cursor := today
		if !successSet[cursor] {
			cursor = shiftDay(cursor, -1)
		}
		for cursor != "" && successSet[cursor] {
			currentStreak++
			cursor = shiftDay(cursor, -1)
		}
	}

	// 最长连续
	longestStreak := 0
	if len(successSet) > 0 {
		days := make([]string, 0, len(successSet))
		for d := range successSet {
			days = append(days, d)
		}
		sort.Strings(days)
		run := 0
		prev := ""
		for _, d := range days {
			if prev != "" && shiftDay(prev, 1) == d {
				run++
			} else {
				run = 1
			}
			if run > longestStreak {
				longestStreak = run
			}
			prev = d
		}
	}

	// 近 30 天日历
	startDate := todayDate.AddDate(0, 0, -(statsCalendarDays - 1))
	calendar := make([]statsCalendarDay, 0, statsCalendarDays)
	rewardMax := 0
	for i := 0; i < statsCalendarDays; i++ {
		d := startDate.AddDate(0, 0, i)
		ds := d.Format("2006-01-02")
		entry := statsCalendarDay{
			Day:     ds,
			Dom:     d.Day(),
			Weekday: (int(d.Weekday()) + 6) % 7,
			State:   "none",
			IsToday: ds == today,
		}
		if a, ok := aggs[ds]; ok {
			entry.Reward = a.reward
			entry.Status = a.status
			if a.success {
				entry.State = "success"
			} else if a.fail {
				entry.State = "fail"
			}
		} else if firstDay != "" && ds >= firstDay && ds < today {
			entry.State = "miss"
		}
		if abs := absInt(entry.Reward); abs > rewardMax {
			rewardMax = abs
		}
		calendar = append(calendar, entry)
	}

	// 模式统计（固定输出普通/赌狗两行）
	modeRows := make([]statsModeRow, 0, 2)
	for _, m := range []string{"normal", "gambler"} {
		row := ensureMode(m)
		row.Days = len(modeDays[m])
		modeRows = append(modeRows, *row)
	}

	// 触发方式（按固定顺序，仅保留出现过的）
	triggerRows := []statsTriggerRow{}
	for _, t := range []string{"scheduled", "manual", "retry", "once"} {
		if n := triggerCounts[t]; n > 0 {
			triggerRows = append(triggerRows, statsTriggerRow{Trigger: t, Label: triggerLabel(t), Count: n})
		}
	}
	extra := make([]string, 0)
	for t := range triggerCounts {
		switch t {
		case "scheduled", "manual", "retry", "once":
		default:
			extra = append(extra, t)
		}
	}
	sort.Strings(extra)
	for _, t := range extra {
		triggerRows = append(triggerRows, statsTriggerRow{Trigger: t, Label: triggerLabel(t), Count: triggerCounts[t]})
	}

	// 月度统计（倒序）
	type monthAcc struct {
		month       string
		successDays int
		checkins    int
		failDays    int
		reward      int
	}
	monthMap := map[string]*monthAcc{}
	for day, a := range aggs {
		m := day[:7]
		acc := monthMap[m]
		if acc == nil {
			acc = &monthAcc{month: m}
			monthMap[m] = acc
		}
		if a.success {
			acc.successDays++
			acc.checkins += a.checkins
		} else if a.fail {
			acc.failDays++
		}
		acc.reward += a.reward
	}
	months := make([]statsMonthRow, 0, len(monthMap))
	for _, acc := range monthMap {
		rateStr := "—"
		if denom := acc.successDays + acc.failDays; denom > 0 {
			r := int(math.Round(float64(acc.successDays) * 100 / float64(denom)))
			rateStr = strconv.Itoa(r) + "%"
		}
		months = append(months, statsMonthRow{
			Month: acc.month, SuccessDays: acc.successDays, Checkins: acc.checkins,
			FailDays: acc.failDays, Reward: acc.reward, Rate: rateStr,
		})
	}
	sort.Slice(months, func(i, j int) bool { return months[i].Month > months[j].Month })

	// 顶部指标卡
	recentSub := "暂无签到记录"
	if lastSuccessDay != "" {
		recentSub = "最近成功 " + shortDayLabel(lastSuccessDay)
	}
	todaySub := "今日尚未签到"
	if successSet[today] {
		todaySub = "今日已签到"
	} else if currentStreak > 0 {
		todaySub = "截至昨日连续"
	}
	rateVal := "—"
	if successDays+failOnlyDays > 0 {
		rateVal = strconv.Itoa(rate) + "%"
	}
	avgSub := "暂无成功记录"
	if checkinsTotal > 0 {
		avgSub = fmt.Sprintf("平均 %.1f / 次", avgReward)
	}
	summary := []statsSummaryCard{
		{Label: "累计签到", Value: strconv.Itoa(successDays) + " 天", Sub: recentSub},
		{Label: "当前连续", Value: strconv.Itoa(currentStreak) + " 天", Sub: todaySub},
		{Label: "最长连续", Value: strconv.Itoa(longestStreak) + " 天", Sub: "历史最佳"},
		{Label: "签到成功率", Value: rateVal, Sub: fmt.Sprintf("成功 %d 天 · 失败 %d 天", successDays, failOnlyDays)},
		{Label: "累计积分收益", Value: strconv.Itoa(totalReward), Sub: avgSub},
		{Label: "失败重试", Value: strconv.Itoa(retryEntries) + " 次", Sub: fmt.Sprintf("失败记录 %d 条", failEntries)},
	}

	return statsView{
		Summary:        summary,
		SuccessDays:    successDays,
		SuccessCount:   checkinsTotal,
		AlreadyCount:   alreadyTotal,
		FailDays:       failOnlyDays,
		FailCount:      failEntries,
		RetryCount:     retryEntries,
		TotalReward:    totalReward,
		AvgReward:      avgReward,
		SuccessRate:    rate,
		CurrentStreak:  currentStreak,
		LongestStreak:  longestStreak,
		FirstDay:       firstDay,
		LastSuccessDay: lastSuccessDay,
		CalendarOffset: (int(startDate.Weekday()) + 6) % 7,
		Calendar:       calendar,
		RewardMax:      rewardMax,
		Modes:          modeRows,
		Triggers:       triggerRows,
		Months:         months,
	}
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
