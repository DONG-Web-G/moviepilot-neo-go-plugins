package main

import (
	"context"
	"testing"
	"time"
)

func TestBuildStatsViewAggregates(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))
	hist := []HistoryItem{
		{Date: "2026-12-28 08:30:00", Day: "2026-12-28", Status: "普通签到成功", Reward: 5, Mode: "normal", Trigger: "scheduled"},
		{Date: "2026-12-27 08:30:00", Day: "2026-12-27", Status: "普通签到成功", Reward: 5, Mode: "normal", Trigger: "scheduled"},
		{Date: "2026-12-27 07:00:00", Day: "2026-12-27", Status: "签到失败", Message: "boom", Mode: "normal", Trigger: "retry", FailureCount: 1},
		{Date: "2026-12-26 08:30:00", Day: "2026-12-26", Status: "今日已签到", Already: true, Mode: "normal", Trigger: "manual"},
		{Date: "2026-12-24 08:30:00", Day: "2026-12-24", Status: "赌狗成功", Reward: 20, Mode: "gambler", Trigger: "manual"},
	}

	view := buildStatsView(hist, now)

	if view.SuccessDays != 4 {
		t.Errorf("成功天数=%d, want 4", view.SuccessDays)
	}
	if view.SuccessCount != 3 {
		t.Errorf("实际成功次数=%d, want 3（不含已签到）", view.SuccessCount)
	}
	if view.AlreadyCount != 1 {
		t.Errorf("已签到次数=%d, want 1", view.AlreadyCount)
	}
	if view.FailDays != 0 {
		t.Errorf("纯失败天数=%d, want 0（12-27 重试成功）", view.FailDays)
	}
	if view.FailCount != 1 {
		t.Errorf("失败条数=%d, want 1", view.FailCount)
	}
	if view.RetryCount != 1 {
		t.Errorf("重试次数=%d, want 1", view.RetryCount)
	}
	if view.TotalReward != 30 {
		t.Errorf("累计收益=%d, want 30", view.TotalReward)
	}
	if view.AvgReward != 10 {
		t.Errorf("平均收益=%.1f, want 10", view.AvgReward)
	}
	if view.SuccessRate != 100 {
		t.Errorf("成功率=%d, want 100", view.SuccessRate)
	}
	if view.CurrentStreak != 3 {
		t.Errorf("当前连续=%d, want 3", view.CurrentStreak)
	}
	if view.LongestStreak != 3 {
		t.Errorf("最长连续=%d, want 3", view.LongestStreak)
	}
	if view.FirstDay != "2026-12-24" || view.LastSuccessDay != "2026-12-28" {
		t.Errorf("首末日期异常: first=%q last=%q", view.FirstDay, view.LastSuccessDay)
	}
	if len(view.Summary) != 6 {
		t.Fatalf("摘要卡数量=%d, want 6", len(view.Summary))
	}
	if view.Summary[0].Value != "4 天" || view.Summary[1].Value != "3 天" || view.Summary[3].Value != "100%" {
		t.Errorf("摘要卡数值异常: %+v", view.Summary)
	}

	// 模式统计：普通 2 成功 1 失败 3 天 10 分；赌狗 1 成功 1 天 20 分
	if len(view.Modes) != 2 {
		t.Fatalf("模式行数=%d, want 2", len(view.Modes))
	}
	normal, gambler := view.Modes[0], view.Modes[1]
	if normal.Mode != "normal" || normal.Success != 2 || normal.Fail != 1 || normal.Days != 3 || normal.Reward != 10 {
		t.Errorf("普通模式统计异常: %+v", normal)
	}
	if gambler.Mode != "gambler" || gambler.Success != 1 || gambler.Fail != 0 || gambler.Days != 1 || gambler.Reward != 20 {
		t.Errorf("赌狗模式统计异常: %+v", gambler)
	}

	// 触发方式：定时 2、手动 2、重试 1
	if len(view.Triggers) != 3 {
		t.Fatalf("触发方式行数=%d, want 3: %+v", len(view.Triggers), view.Triggers)
	}
	if view.Triggers[0].Trigger != "scheduled" || view.Triggers[0].Count != 2 ||
		view.Triggers[1].Trigger != "manual" || view.Triggers[1].Count != 2 ||
		view.Triggers[2].Trigger != "retry" || view.Triggers[2].Count != 1 {
		t.Errorf("触发方式统计异常: %+v", view.Triggers)
	}

	// 月度统计
	if len(view.Months) != 1 || view.Months[0].Month != "2026-12" ||
		view.Months[0].SuccessDays != 4 || view.Months[0].Checkins != 3 ||
		view.Months[0].Reward != 30 || view.Months[0].Rate != "100%" {
		t.Errorf("月度统计异常: %+v", view.Months)
	}

	// 日历：30 天，今天成功且有奖励，12-25 漏签，12-23（早于首条记录）未开始
	if len(view.Calendar) != 30 {
		t.Fatalf("日历长度=%d, want 30", len(view.Calendar))
	}
	today := view.Calendar[len(view.Calendar)-1]
	if today.Day != "2026-12-28" || today.State != "success" || today.Reward != 5 || !today.IsToday {
		t.Errorf("今日日历异常: %+v", today)
	}
	byDay := map[string]statsCalendarDay{}
	for _, d := range view.Calendar {
		byDay[d.Day] = d
	}
	if byDay["2026-12-27"].State != "success" || byDay["2026-12-27"].Status != "普通签到成功" {
		t.Errorf("12-27 日历异常: %+v", byDay["2026-12-27"])
	}
	if byDay["2026-12-25"].State != "miss" {
		t.Errorf("12-25 应为漏签: %+v", byDay["2026-12-25"])
	}
	if byDay["2026-12-23"].State != "none" {
		t.Errorf("12-23 应为无数据: %+v", byDay["2026-12-23"])
	}
	if view.CalendarOffset < 0 || view.CalendarOffset > 6 {
		t.Errorf("日历偏移异常: %d", view.CalendarOffset)
	}
	if view.RewardMax != 20 {
		t.Errorf("RewardMax=%d, want 20", view.RewardMax)
	}
}

func TestBuildStatsViewStreakPendingToday(t *testing.T) {
	now := time.Date(2026, 12, 28, 7, 0, 0, 0, time.UTC)
	hist := []HistoryItem{
		{Day: "2026-12-27", Status: "普通签到成功", Mode: "normal", Trigger: "scheduled"},
		{Day: "2026-12-26", Status: "普通签到成功", Mode: "normal", Trigger: "scheduled"},
	}
	view := buildStatsView(hist, now)
	if view.CurrentStreak != 2 {
		t.Errorf("今日未签到但昨日连续，当前连续应保持 2，实际 %d", view.CurrentStreak)
	}
	if view.Summary[1].Sub != "截至昨日连续" {
		t.Errorf("当前连续副标题异常: %q", view.Summary[1].Sub)
	}
	today := view.Calendar[len(view.Calendar)-1]
	if today.Day != "2026-12-28" || today.State != "none" || !today.IsToday {
		t.Errorf("今日未签到日历状态应为 none: %+v", today)
	}
}

func TestBuildStatsViewFailures(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	hist := []HistoryItem{
		{Day: "2026-12-26", Status: "普通签到成功", Mode: "normal", Trigger: "scheduled"},
		{Day: "2026-12-25", Status: "签到失败", Mode: "normal", Trigger: "scheduled"},
		{Day: "2026-12-24", Status: "签到失败", Mode: "normal", Trigger: "scheduled"},
	}
	view := buildStatsView(hist, now)
	if view.CurrentStreak != 0 {
		t.Errorf("昨日失败后当前连续应为 0，实际 %d", view.CurrentStreak)
	}
	if view.SuccessDays != 1 || view.FailDays != 2 {
		t.Errorf("成功/失败天数异常: success=%d fail=%d", view.SuccessDays, view.FailDays)
	}
	if view.SuccessRate != 33 {
		t.Errorf("成功率=%d, want 33", view.SuccessRate)
	}
	if view.Calendar[len(view.Calendar)-4].State != "fail" {
		t.Errorf("12-25 日历状态应为 fail: %+v", view.Calendar[len(view.Calendar)-4])
	}
}

func TestBuildStatsViewNegativeReward(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	hist := []HistoryItem{
		{Day: "2026-12-28", Status: "赌狗完成", Reward: -10, Mode: "gambler", Trigger: "manual"},
	}
	view := buildStatsView(hist, now)
	if view.TotalReward != -10 {
		t.Errorf("累计收益=%d, want -10", view.TotalReward)
	}
	if view.RewardMax != 10 {
		t.Errorf("RewardMax=%d, want 10", view.RewardMax)
	}
	last := view.Calendar[len(view.Calendar)-1]
	if last.State != "success" || last.Reward != -10 {
		t.Errorf("负收益日历异常: %+v", last)
	}
}

func TestBuildStatsViewEmpty(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	view := buildStatsView(nil, now)
	if view.SuccessDays != 0 || view.CurrentStreak != 0 || view.LongestStreak != 0 || view.SuccessRate != 0 {
		t.Errorf("空记录统计应为 0: %+v", view)
	}
	if len(view.Calendar) != 30 {
		t.Errorf("空记录日历长度=%d, want 30", len(view.Calendar))
	}
	for _, d := range view.Calendar {
		if d.State != "none" {
			t.Errorf("空记录日历不应出现 miss/fail: %+v", d)
			break
		}
	}
	if len(view.Summary) != 6 || view.Summary[3].Value != "—" {
		t.Errorf("空记录摘要卡异常: %+v", view.Summary)
	}
	if len(view.Months) != 0 || len(view.Triggers) != 0 {
		t.Errorf("空记录应无月度/触发统计: months=%v triggers=%v", view.Months, view.Triggers)
	}
}

func TestPanelStateIncludesStats(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))
	p, _ := newTestPlugin(t, map[string]any{"enabled": false}, now)
	p.mu.Lock()
	p.history = []HistoryItem{
		{Date: "2026-12-28 08:30:00", Day: "2026-12-28", Status: "普通签到成功", Reward: 5, Mode: "normal", Trigger: "scheduled"},
	}
	p.mu.Unlock()
	state := p.panelStateJSON(context.Background())
	st, ok := state["stats"].(statsView)
	if !ok {
		t.Fatalf("state 缺少 stats 视图: %T", state["stats"])
	}
	if st.SuccessDays != 1 || st.TotalReward != 5 || len(st.Calendar) != 30 {
		t.Errorf("state.stats 聚合异常: %+v", st)
	}
}
