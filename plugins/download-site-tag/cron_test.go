package main

import (
	"context"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestAPSCronMatchesWeekdayAndCalendarSemantics(t *testing.T) {
	cases := []struct {
		name string
		expr string
		at   time.Time
		want bool
	}{
		{name: "名称星期 mon 命中周一", expr: "5 4 * * mon", at: time.Date(2026, 1, 5, 4, 5, 0, 0, time.UTC), want: true},
		{name: "名称星期 mon 不命中周二", expr: "5 4 * * mon", at: time.Date(2026, 1, 6, 4, 5, 0, 0, time.UTC), want: false},
		{name: "分钟不命中", expr: "5 4 * * mon", at: time.Date(2026, 1, 5, 4, 6, 0, 0, time.UTC), want: false},
		{name: "数字 0 是周一而不是周日", expr: "5 4 * * 0", at: time.Date(2026, 1, 5, 4, 5, 0, 0, time.UTC), want: true},
		{name: "数字 0 不命中周二", expr: "5 4 * * 0", at: time.Date(2026, 1, 6, 4, 5, 0, 0, time.UTC), want: false},
		{name: "数字 1 是周二", expr: "5 4 * * 1", at: time.Date(2026, 1, 6, 4, 5, 0, 0, time.UTC), want: true},
		{name: "数字 1 不命中周一", expr: "5 4 * * 1", at: time.Date(2026, 1, 5, 4, 5, 0, 0, time.UTC), want: false},
		{name: "数字 6 是周日", expr: "5 4 * * 6", at: time.Date(2026, 1, 4, 4, 5, 0, 0, time.UTC), want: true},
		{name: "名称 sun 是周日", expr: "5 4 * * sun", at: time.Date(2026, 1, 4, 4, 5, 0, 0, time.UTC), want: true},
		{name: "名称 sun 不命中周一", expr: "5 4 * * sun", at: time.Date(2026, 1, 5, 4, 5, 0, 0, time.UTC), want: false},
		{name: "DOM+DOW AND 命中（2026-06-01 周一）", expr: "0 0 1 * mon", at: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), want: true},
		{name: "DOM+DOW AND 不命中（2026-07-01 周三，DOM 命中但 DOW 不命中）", expr: "0 0 1 * mon", at: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC), want: false},
		{name: "DOM+DOW AND 不命中（2026-06-02 周二，DOW 不命中）", expr: "0 0 1 * mon", at: time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC), want: false},
		{name: "last 命中 2 月最后一天", expr: "0 0 last * *", at: time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC), want: true},
		{name: "last 不命中 2 月 27 日", expr: "0 0 last * *", at: time.Date(2026, 2, 27, 0, 0, 0, 0, time.UTC), want: false},
		{name: "last 命中 1 月 31 日", expr: "0 0 last * *", at: time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC), want: true},
		{name: "last 命中 4 月 30 日", expr: "0 0 last * *", at: time.Date(2026, 4, 30, 0, 0, 0, 0, time.UTC), want: true},
		{name: "last 不命中 4 月 29 日", expr: "0 0 last * *", at: time.Date(2026, 4, 29, 0, 0, 0, 0, time.UTC), want: false},
		{name: "last 与星期 AND 命中（2026-08-31 周一且为月末）", expr: "0 0 last * mon", at: time.Date(2026, 8, 31, 0, 0, 0, 0, time.UTC), want: true},
		{name: "last 与星期 AND 不命中（2026-06-29 周一但非月末）", expr: "0 0 last * mon", at: time.Date(2026, 6, 29, 0, 0, 0, 0, time.UTC), want: false},
		{name: "闰年 2 月 29 日", expr: "0 0 29 2 *", at: time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC), want: true},
		{name: "非闰年 2 月 28 日不命中 29 日", expr: "0 0 29 2 *", at: time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC), want: false},
		{name: "月份名称范围 jan-mar 命中 1 月", expr: "0 0 * jan-mar *", at: time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC), want: true},
		{name: "月份名称范围 jan-mar 不命中 4 月", expr: "0 0 * jan-mar *", at: time.Date(2026, 4, 15, 0, 0, 0, 0, time.UTC), want: false},
		{name: "星期名称范围 mon-fri 命中周一", expr: "0 0 * * mon-fri", at: time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), want: true},
		{name: "星期名称范围 mon-fri 不命中周六", expr: "0 0 * * mon-fri", at: time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC), want: false},
		{name: "分钟步长命中", expr: "*/15 * * * *", at: time.Date(2026, 1, 5, 4, 15, 0, 0, time.UTC), want: true},
		{name: "分钟步长不命中", expr: "*/15 * * * *", at: time.Date(2026, 1, 5, 4, 16, 0, 0, time.UTC), want: false},
		{name: "日步长 1-5/2 命中 1 日", expr: "0 0 1-5/2 * *", at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), want: true},
		{name: "日步长 1-5/2 不命中 2 日", expr: "0 0 1-5/2 * *", at: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), want: false},
		{name: "日步长 1-5/2 命中 5 日", expr: "0 0 1-5/2 * *", at: time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), want: true},
		{name: "星期 0/2 命中周一", expr: "0 0 * * 0/2", at: time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), want: true},
		{name: "星期 0/2 不命中周二", expr: "0 0 * * 0/2", at: time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC), want: false},
		{name: "星期 0/2 命中周三", expr: "0 0 * * 0/2", at: time.Date(2026, 1, 7, 0, 0, 0, 0, time.UTC), want: true},
		{name: "星期 0/2 命中周日", expr: "0 0 * * 0/2", at: time.Date(2026, 1, 11, 0, 0, 0, 0, time.UTC), want: true},
		{name: "星期 1-5/2 命中周二", expr: "0 0 * * 1-5/2", at: time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC), want: true},
		{name: "星期 1-5/2 不命中周一", expr: "0 0 * * 1-5/2", at: time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), want: false},
		{name: "星期 0-6 命中任意一天", expr: "0 0 * * 0-6", at: time.Date(2026, 1, 8, 0, 0, 0, 0, time.UTC), want: true},
		{name: "月日组合 1 月 1 日", expr: "0 0 1 1 *", at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), want: true},
		{name: "月日组合 1 月 2 日不命中", expr: "0 0 1 1 *", at: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sched, err := parseAPSCronFromCrontab(tc.expr)
			if err != nil {
				t.Fatalf("解析 %q 失败: %v", tc.expr, err)
			}
			if got := sched.Matches(tc.at); got != tc.want {
				t.Errorf("Matches(%s) = %v, want %v（expr=%q）", tc.at.Format(time.RFC3339), got, tc.want, tc.expr)
			}
		})
	}
}

func TestAPSCronRejectsInvalidExpressions(t *testing.T) {
	invalid := []string{
		"",
		"   ",
		"5 4 * *",
		"5 4 * * * *",
		"5 4 * * mon-5",
		"5 4 * jan/2 *",
		"5 4 * * mon-fri/2",
		"5 4 * * 7",
		"5 4 0 * *",
		"5 4 32 * *",
		"5 4 * 13 *",
		"5 4 * 0 *",
		"60 4 * * *",
		"5 24 * * *",
		"*/60 * * * *",
		"*/0 * * * *",
		"5 4 * * */7",
		"5 4 * * 0-6/7",
		"5 4 5-3 * *",
		"5 4 * * sun-mon",
		"5 4 * dec-jan *",
		"5 4 * 1/0 *",
		"5 4 * * mon,5-3",
		"5 4 last/2 * *",
	}
	for _, expr := range invalid {
		t.Run(fmt.Sprintf("%q", expr), func(t *testing.T) {
			if _, err := parseAPSCronFromCrontab(expr); err == nil {
				t.Fatalf("非法表达式 %q 应被拒绝", expr)
			}
		})
	}
}

func TestAPSCronAcceptsStepAndRangeBoundaries(t *testing.T) {
	valid := []string{
		"*/59 * * * *",
		"0 0 */30 * *",
		"0 0 * */11 *",
		"0 0 * * */6",
		"0-59/59 * * * *",
		"5/2 * * * *",
		"0 0 1-31/30 * *",
		"0 0 * * 1-5/2",
		"0 0 * * 0-0/6",
		"5 4 * * mon-sun",
		"5 4 * * mon,5",
	}
	for _, expr := range valid {
		t.Run(expr, func(t *testing.T) {
			if _, err := parseAPSCronFromCrontab(expr); err != nil {
				t.Fatalf("合法表达式 %q 应按 APScheduler 语义接受: %v", expr, err)
			}
		})
	}
	invalid := []string{
		"*/60 * * * *",
		"0 0 */31 * *",
		"0 0 * */12 *",
		"0 0 * * */7",
		"0-58/59 * * * *",
		"59/2 * * * *",
		"0 0 1-30/30 * *",
	}
	for _, expr := range invalid {
		t.Run("invalid_"+expr, func(t *testing.T) {
			if _, err := parseAPSCronFromCrontab(expr); err == nil {
				t.Fatalf("非法步长/范围表达式 %q 应被拒绝", expr)
			}
		})
	}
}

func TestAPSCronHostTranslation(t *testing.T) {
	cases := []struct {
		expr string
		want string
	}{
		{expr: "5 4 * * *", want: "5 4 * * *"},
		{expr: "*/15 * * * *", want: "*/15 * * * *"},
		{expr: "5 4 * * mon", want: "5 4 * * 1"},
		{expr: "5 4 * * 0", want: "5 4 * * 1"},
		{expr: "5 4 * * 1", want: "5 4 * * 2"},
		{expr: "5 4 * * 6", want: "5 4 * * 0"},
		{expr: "5 4 * * sun", want: "5 4 * * 0"},
		{expr: "5 4 * * mon-fri", want: "5 4 * * 1-5"},
		{expr: "5 4 * * sat-sun", want: "5 4 * * 0,6"},
		{expr: "5 4 * * 0-6", want: "5 4 * * *"},
		{expr: "5 4 * * 1-5/2", want: "5 4 * * 2-6/2"},
		{expr: "0 0 * * 0/2", want: "0 0 * * 0-1,3,5"},
		{expr: "5 4 last * *", want: "5 4 28-31 * *"},
		{expr: "5 4 1,last * *", want: "5 4 1,28-31 * *"},
		{expr: "5 4 1 * mon", want: "5 4 1 * *"},
		{expr: "5 4 * jan mon", want: "5 4 * 1 1"},
		{expr: "5 4 * jan,mar *", want: "5 4 * 1,3 *"},
		{expr: "5 4 */2 * *", want: "5 4 */2 * *"},
		{expr: "5 4 1-31 * mon", want: "5 4 * * 1"},
		{expr: "5 4 * 1-12 *", want: "5 4 * 1-12 *"},
		{expr: "0 0 last * mon", want: "0 0 28-31 * *"},
	}
	for _, tc := range cases {
		t.Run(tc.expr, func(t *testing.T) {
			sched, err := parseAPSCronFromCrontab(tc.expr)
			if err != nil {
				t.Fatalf("解析 %q 失败: %v", tc.expr, err)
			}
			if got := sched.hostVixieExpr(); got != tc.want {
				t.Errorf("hostVixieExpr(%q) = %q, want %q", tc.expr, got, tc.want)
			}
		})
	}
}

func TestAPSCronHostTranslationIsSupersetAndParseable(t *testing.T) {
	exprs := []string{
		"5 4 * * *",
		"*/15 * * * *",
		"5 4 * * mon",
		"5 4 * * 0",
		"5 4 * * 1",
		"5 4 * * 6",
		"5 4 * * mon-fri",
		"5 4 * * 0/2",
		"5 4 * * 1-5/2",
		"5 4 last * *",
		"5 4 1,last * *",
		"5 4 1 * mon",
		"5 4 * jan mon",
		"5 4 * jan,mar *",
		"0 0 29 2 *",
		"0 0 1-5/2 * *",
		"0 0 * * sat-sun",
		"0 0 1 1 *",
		"0 0 1 * 1",
	}
	numericOnly := regexp.MustCompile(`^[0-9*,\-/]+$`)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	leapStart := time.Date(2028, 2, 20, 0, 0, 0, 0, time.UTC)
	leapEnd := time.Date(2028, 3, 2, 0, 0, 0, 0, time.UTC)

	checkRange := func(t *testing.T, expr string, sched *apsCronSchedule, vixie *testVixieSchedule, from, to time.Time) {
		t.Helper()
		for at := from; at.Before(to); at = at.Add(time.Minute) {
			if sched.Matches(at) && !vixie.matches(at) {
				t.Fatalf("宿主表达式漏触发: expr=%q host=%q at=%s", expr, sched.hostVixieExpr(), at.Format(time.RFC3339))
			}
		}
	}

	for _, expr := range exprs {
		t.Run(expr, func(t *testing.T) {
			sched, err := parseAPSCronFromCrontab(expr)
			if err != nil {
				t.Fatalf("解析 %q 失败: %v", expr, err)
			}
			hostExpr := sched.hostVixieExpr()
			fields := strings.Fields(hostExpr)
			if len(fields) != 5 {
				t.Fatalf("宿主表达式应为 5 段: %q", hostExpr)
			}
			for _, field := range fields {
				if !numericOnly.MatchString(field) {
					t.Fatalf("宿主表达式应只含数字语法，字段 %q 来自 %q", field, hostExpr)
				}
			}
			// 宿主 v1.0.17 的严格校验函数必须接受生成的超集表达式。
			if err := pluginsdk.ValidateCronExpr(hostExpr); err != nil {
				t.Fatalf("宿主 pluginsdk.ValidateCronExpr 应接受生成的表达式 %q: %v", hostExpr, err)
			}
			vixie, err := parseTestVixieCron(hostExpr)
			if err != nil {
				t.Fatalf("宿主数字 Vixie 解析器应能解析 %q: %v", hostExpr, err)
			}
			// 宿主表达式是超集：APScheduler 命中处宿主必须命中（宿主可多触发，由 OnCron 过滤）。
			checkRange(t, expr, sched, vixie, start, end)
			checkRange(t, expr, sched, vixie, leapStart, leapEnd)
		})
	}
}

// TestHostVixieValidationContract 固化宿主 v1.0.17 的 Cron 契约（#553 解决结果）：
// 宿主仍只支持单一标准 5 段 Vixie（DOM/DOW OR、0/7=周日），补齐大小写不敏感英文名称/范围、
// 严格步长与混用校验，并拒绝 APScheduler 的 last 等扩展；插件继续在插件侧解析 APS 语义。
func TestHostVixieValidationContract(t *testing.T) {
	valid := []string{
		"5 4 * * *",
		"*/15 * * * *",
		"5 4 * * 0",
		"5 4 * * 7",
		"5 4 * * mon",
		"5 4 * * MON-FRI",
		"5 4 * * sat-sun",
		"5 4 * jan mon",
		"5 4 * jan,mar *",
		"5 4 1-5/2 * *",
	}
	for _, expr := range valid {
		if err := pluginsdk.ValidateCronExpr(expr); err != nil {
			t.Errorf("宿主 v1.0.17 应接受合法 Vixie 表达式 %q: %v", expr, err)
		}
	}
	invalid := []string{
		"",
		"not a cron",
		"5 4 last * *",  // APScheduler 扩展，宿主不支持
		"5 4 * * mon-5", // 名称与数字混用
		"*/0 * * * *",   // 步长必须为正
		"*/60 * * * *",  // 步长超过字段跨度
		"5 4 * * 1-5/9", // 步长超过区间跨度
		"5 4 * * 8",     // 星期超出 0..7
	}
	for _, expr := range invalid {
		if err := pluginsdk.ValidateCronExpr(expr); err == nil {
			t.Errorf("宿主 v1.0.17 应拒绝非法 Vixie 表达式 %q", expr)
		}
	}
}

func TestCronJobsInvalidIntervalCronSkipsMainJobAndWarns(t *testing.T) {
	invalid := []string{"not a cron", " ", "5 4 * * mon-5", ""}
	for _, expr := range invalid {
		t.Run(fmt.Sprintf("%q", expr), func(t *testing.T) {
			cfg := testConfig()
			cfg.Interval = "计划任务"
			cfg.IntervalCron = expr
			cfg.EnabledDelTags = true
			p := newTestPlugin(newFakeHost(), cfg)
			jobs := p.cronJobs()
			if len(jobs) != 1 || jobs[0].ID != jobIDDeleteUnusedTag {
				t.Fatalf("非法 interval_cron 不应注册主任务（清理任务仍保留）: %+v", jobs)
			}
			p.cronWarnMu.Lock()
			warned := p.cronWarnedExpr
			p.cronWarnMu.Unlock()
			if warned != expr {
				t.Errorf("非法表达式应记录一次告警（warned=%q），实际 %q", expr, warned)
			}
			// 再次调用（心跳）不应重复注册，也不改变告警去重状态。
			if again := p.cronJobs(); len(again) != 1 {
				t.Fatalf("重复调用不应注册主任务: %+v", again)
			}
			// OnCron 也不得执行非法计划。
			if err := p.OnCron(context.Background(), jobIDDownloadSiteTag); err != nil {
				t.Fatalf("非法计划 OnCron 应安静返回: %v", err)
			}
		})
	}

	// 合法名称表达式：注册翻译后的数字超集，并清除旧告警去重状态。
	cfg := testConfig()
	cfg.Interval = "计划任务"
	cfg.IntervalCron = "5 4 * * mon"
	p := newTestPlugin(newFakeHost(), cfg)
	p.cronWarnedExpr = "旧值"
	jobs := p.cronJobs()
	if len(jobs) != 1 || jobs[0].ID != jobIDDownloadSiteTag || jobs[0].Expr != "5 4 * * 1" {
		t.Fatalf("合法名称表达式应注册翻译后的宿主表达式: %+v", jobs)
	}
	p.cronWarnMu.Lock()
	warned := p.cronWarnedExpr
	p.cronWarnMu.Unlock()
	if warned != "" {
		t.Errorf("合法表达式应清除旧告警状态，got %q", warned)
	}
}

func TestOnCronFiltersSupersetHostTriggersAndAllowsManualRun(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.histories["abc"] = historyItem("站点", "", "", 0)
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, nil, "", "")),
	}
	cfg := testConfig()
	cfg.Interval = "计划任务"
	cfg.IntervalCron = "0 12 1 * mon" // APS：每月 1 日且为周一；宿主超集：每月 1 日
	cfg.EnabledTag = true
	p := newTestPlugin(host, cfg)
	p.loc = time.UTC
	current := time.Date(2026, 6, 1, 12, 0, 30, 0, time.UTC) // 周一、1 日
	p.nowFunc = func() time.Time { return current }

	// 命中：执行。
	if err := p.OnCron(context.Background(), jobIDDownloadSiteTag); err != nil {
		t.Fatalf("命中计划时应执行: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 1 {
		t.Fatalf("命中时 OnCron 应执行补全，got %d", len(reqs))
	}
	resetSetTags(host)

	// 宿主超集触发但 APScheduler 不命中（2026-07-01 周三、1 日）：应被过滤。
	current = time.Date(2026, 7, 1, 12, 0, 30, 0, time.UTC)
	if err := p.OnCron(context.Background(), jobIDDownloadSiteTag); err != nil {
		t.Fatalf("超集触发不应报错: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("宿主超集触发但 APScheduler 未命中时不应执行: %+v", reqs)
	}

	// OnCron 的 /run 分支同样受计划命中过滤（宿主 cron 动作路径）。
	if err := p.OnCron(context.Background(), "/run"); err != nil {
		t.Fatalf("OnCron /run 不应报错: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("OnCron /run 在未命中时也应被过滤: %+v", reqs)
	}

	// 手动动作 /run 走 HandleAction，不经过 OnCron 过滤：未命中时间也直接执行。
	resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/run", Method: "POST"})
	if resp == nil || resp.StatusCode != 200 {
		t.Fatalf("手动 /run 应成功: %+v", resp)
	}
	if reqs := setTagRequests(host); len(reqs) != 1 {
		t.Fatalf("手动 /run 不应受计划命中过滤: %+v", reqs)
	}
	resetSetTags(host)

	// 固定间隔模式下手动 /run 仍然可用（不依赖计划任务模式）。
	fixed := cfg
	fixed.Interval = "固定间隔"
	p.cfg = fixed
	if resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/run", Method: "POST"}); resp == nil || resp.StatusCode != 200 {
		t.Fatalf("固定间隔模式下手动 /run 应仍可用: %+v", resp)
	}
	if reqs := setTagRequests(host); len(reqs) != 1 {
		t.Fatalf("固定间隔模式下手动 /run 应执行补全: %+v", reqs)
	}
}

func TestOnCronUsesAPSchedulerWeekdayNumbers(t *testing.T) {
	cases := []struct {
		name string
		expr string
		at   time.Time
		want bool
	}{
		{name: "数字 0 命中周一", expr: "5 4 * * 0", at: time.Date(2026, 1, 5, 4, 5, 0, 0, time.UTC), want: true},
		{name: "数字 0 不命中周日", expr: "5 4 * * 0", at: time.Date(2026, 1, 4, 4, 5, 0, 0, time.UTC), want: false},
		{name: "数字 1 命中周二", expr: "5 4 * * 1", at: time.Date(2026, 1, 6, 4, 5, 0, 0, time.UTC), want: true},
		{name: "数字 1 不命中周一", expr: "5 4 * * 1", at: time.Date(2026, 1, 5, 4, 5, 0, 0, time.UTC), want: false},
		{name: "数字 6 命中周日", expr: "5 4 * * 6", at: time.Date(2026, 1, 4, 4, 5, 0, 0, time.UTC), want: true},
		{name: "名称 sun 命中周日", expr: "5 4 * * sun", at: time.Date(2026, 1, 4, 4, 5, 0, 0, time.UTC), want: true},
		{name: "名称 mon 命中周一", expr: "5 4 * * mon", at: time.Date(2026, 1, 5, 4, 5, 0, 0, time.UTC), want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := newFakeHost()
			host.sites = siteSummaries("站点")
			host.histories["abc"] = historyItem("站点", "", "", 0)
			host.downloaders = []pluginsdk.DownloaderSnapshot{
				snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, nil, "", "")),
			}
			cfg := testConfig()
			cfg.Interval = "计划任务"
			cfg.IntervalCron = tc.expr
			cfg.EnabledTag = true
			p := newTestPlugin(host, cfg)
			p.loc = time.UTC
			p.nowFunc = func() time.Time { return tc.at }
			if err := p.OnCron(context.Background(), jobIDDownloadSiteTag); err != nil {
				t.Fatalf("OnCron 失败: %v", err)
			}
			got := len(setTagRequests(host)) > 0
			if got != tc.want {
				t.Errorf("OnCron(%q at %s) 执行=%v, want %v", tc.expr, tc.at.Format(time.RFC3339), got, tc.want)
			}
		})
	}
}

// ==================== 宿主数字 Vixie cron 解析器（测试副本） ====================
// 与宿主 internal/pluginhost/cron.go 的 parseCronExpr/Matches 语义一致（0/7=周日、DOM/DOW 同时受限为 OR），
// 用于验证插件生成的宿主表达式可被宿主解析且是 APScheduler 计划的超集。插件不导入宿主 internal 包。

type testVixieSchedule struct {
	minutes map[int]bool
	hours   map[int]bool
	dom     map[int]bool
	months  map[int]bool
	dow     map[int]bool
	domWild bool
	dowWild bool
}

func parseTestVixieCron(expr string) (*testVixieSchedule, error) {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return nil, fmt.Errorf("无效的 5 段 Cron 表达式: %q", expr)
	}
	minSet, err := parseTestVixieField(fields[0], 0, 59)
	if err != nil {
		return nil, fmt.Errorf("分钟段错误: %w", err)
	}
	hourSet, err := parseTestVixieField(fields[1], 0, 23)
	if err != nil {
		return nil, fmt.Errorf("小时段错误: %w", err)
	}
	domSet, err := parseTestVixieField(fields[2], 1, 31)
	if err != nil {
		return nil, fmt.Errorf("日段错误: %w", err)
	}
	monSet, err := parseTestVixieField(fields[3], 1, 12)
	if err != nil {
		return nil, fmt.Errorf("月段错误: %w", err)
	}
	dowSet, err := parseTestVixieField(fields[4], 0, 7)
	if err != nil {
		return nil, fmt.Errorf("周段错误: %w", err)
	}
	if dowSet[7] {
		dowSet[0] = true
	}
	return &testVixieSchedule{
		minutes: minSet,
		hours:   hourSet,
		dom:     domSet,
		months:  monSet,
		dow:     dowSet,
		domWild: fields[2] == "*",
		dowWild: fields[4] == "*",
	}, nil
}

func parseTestVixieField(raw string, minVal, maxVal int) (map[int]bool, error) {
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

func (s *testVixieSchedule) matches(t time.Time) bool {
	if !s.minutes[t.Minute()] || !s.hours[t.Hour()] || !s.months[int(t.Month())] {
		return false
	}
	domMatch := s.dom[t.Day()]
	dowMatch := s.dow[int(t.Weekday())]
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

// 保证 fmt/reflect 等导入在测试文件中被使用（错误信息/断言辅助）。
var (
	_ = reflect.DeepEqual
	_ = fmt.Sprintf
)
