package main

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// TestAPSCronFieldValidation 覆盖 APScheduler 3.x 的字段校验规则（errors 来自 expressions.py/fields.py）：
// 命名与数字不可混用、名称不支持步长、AllExpression step 上限、RangeExpression first/last/step 约束、last 仅用于日字段。
func TestAPSCronFieldValidation(t *testing.T) {
	valid := []string{
		"* * * * *",
		"0 8 * * 1",
		"0 8 * * 0-6",
		"0 8 * * 0-6/6",
		"0 8 * * 4/2",
		"0 8 * * 1-5/4",
		"0 8 * * mon-fri",
		"0 8 * * SAT-SUN",
		"0 8 * jan-dec *",
		"15 2 * jan,dec *",
		"0 8 last * *",
		"0 8 last,15 * *",
		"0 8 */2 * *",
		"0 */23 * * *",
		"*/59 * * * *",
		"0 8 * * 0/1",
		"0 8 1-5/4 * *",
		"0 0-0/2 * * *", // last=0 是 falsy：校验按 MAX 跨度，匹配仍只命中 0 分
	}
	for _, expr := range valid {
		if _, err := parseAPSCron(expr); err != nil {
			t.Errorf("合法表达式 %q 被拒绝: %v", expr, err)
		}
	}

	invalid := []string{
		"0 8 * * 7",     // 7 非法（0=周一…6=周日）
		"0 8 * * 8",     // 超过 MAX
		"0 8 * * 0-7",   // last > 6
		"0 8 * * 6-5",   // first > last
		"0 8 * * */7",   // step > 6
		"0 8 * * */0",   // step 必须 > 0
		"*/60 * * * *",  // step > 59
		"*/0 * * * *",   // step 必须 > 0
		"0 */24 * * *",  // step > 23
		"0 8 */31 * *",  // DOM step > 30
		"0 8 * */12 *",  // 月 step > 11
		"0 8 * * 5/2",   // 6-5=1 < 2
		"0 8 * * 1-5/5", // 5-1=4 < 5
		"0 8 25/7 * *",  // 31-25=6 < 7
		"0 8 26/6 * *",  // 31-26=5 < 6
		"0 8 * * mon-5", // 名称与数字混用
		"0 8 * * 1-mon", // 数字与名称混用
		"0 8 * * mon/2", // 名称不支持步长
		"0 8 * * mon-fri/2",
		"0 8 * jan/2 *", // 月名称不支持步长
		"0 8 * jan-5 *",
		"0 8 * dec-jan *", // first > last
		"0 8 * * sun-mon", // 6 > 0
		"0 8 last/2 * *",  // last 不支持步长
		"0 8 0 * *",       // DOM 最小 1
		"0 8 32 * *",      // DOM 最大 31
		"0 8 * 0 *",       // 月最小 1
		"0 8 * 13 *",      // 月最大 12
		"0 8 * * 1st mon", // from_crontab 只切 5 段，带空格的位置表达式不可用
		"0 8 * *",         // 段数不足
		"0 8 * * * *",     // 段数过多
		"0 8 ? * *",       // 无法识别
	}
	for _, expr := range invalid {
		if _, err := parseAPSCron(expr); err == nil {
			t.Errorf("非法表达式 %q 应被拒绝", expr)
		}
	}

	if got := effectiveCron("", defaultCron); got != defaultCron {
		t.Errorf("空 cron 应回退默认，实际=%q", got)
	}
	if got := effectiveCron("bad", defaultCron); got != defaultCron {
		t.Errorf("非法 cron 应回退默认，实际=%q", got)
	}
	if got := effectiveCron("0 8 * * 1", defaultCron); got != "0 8 * * 1" {
		t.Errorf("有效 cron 应原样返回，实际=%q", got)
	}
}

// TestAPSCronFieldMatching 验证 All/Range/Last 的匹配语义（含 step 以字段最小值或 first 为起点）。
func TestAPSCronFieldMatching(t *testing.T) {
	utc := time.UTC
	cases := []struct {
		expr string
		at   time.Time
		want bool
	}{
		// 分钟 */2：0,2,…,58（以 0 为起点）。
		{"*/2 * * * *", time.Date(2026, 12, 29, 10, 0, 0, 0, utc), true},
		{"*/2 * * * *", time.Date(2026, 12, 29, 10, 1, 0, 0, utc), false},
		{"*/2 * * * *", time.Date(2026, 12, 29, 10, 58, 0, 0, utc), true},
		{"*/2 * * * *", time.Date(2026, 12, 29, 10, 59, 0, 0, utc), false},
		// 小时 */2：0,2,…,22。
		{"0 */2 * * *", time.Date(2026, 12, 29, 0, 0, 0, 0, utc), true},
		{"0 */2 * * *", time.Date(2026, 12, 29, 22, 0, 0, 0, utc), true},
		{"0 */2 * * *", time.Date(2026, 12, 29, 23, 0, 0, 0, utc), false},
		// 日 */2：1,3,…,31（以 1 为起点）。
		{"0 8 */2 * *", time.Date(2026, 12, 1, 8, 0, 0, 0, utc), true},
		{"0 8 */2 * *", time.Date(2026, 12, 2, 8, 0, 0, 0, utc), false},
		{"0 8 */2 * *", time.Date(2026, 12, 31, 8, 0, 0, 0, utc), true},
		// 月 */2：1,3,5,7,9,11（以 1 为起点）。
		{"0 8 * */2 *", time.Date(2027, 1, 15, 8, 0, 0, 0, utc), true},
		{"0 8 * */2 *", time.Date(2027, 11, 15, 8, 0, 0, 0, utc), true},
		{"0 8 * */2 *", time.Date(2027, 12, 15, 8, 0, 0, 0, utc), false},
		{"0 8 * */2 *", time.Date(2027, 2, 15, 8, 0, 0, 0, utc), false},
		// 星期 */2：APS 0,2,4,6 = 周一/三/五/日（不是 Vixie 的周二/四/六）。
		{"0 8 * * */2", time.Date(2026, 12, 28, 8, 0, 0, 0, utc), true},  // 周一
		{"0 8 * * */2", time.Date(2026, 12, 29, 8, 0, 0, 0, utc), false}, // 周二
		{"0 8 * * */2", time.Date(2026, 12, 30, 8, 0, 0, 0, utc), true},  // 周三
		{"0 8 * * */2", time.Date(2027, 1, 1, 8, 0, 0, 0, utc), true},    // 周五
		{"0 8 * * */2", time.Date(2027, 1, 2, 8, 0, 0, 0, utc), false},   // 周六
		{"0 8 * * */2", time.Date(2027, 1, 3, 8, 0, 0, 0, utc), true},    // 周日
		// 范围 + 步长：1-5/2 = APS 1,3,5 = 周二/四/六。
		{"0 8 * * 1-5/2", time.Date(2026, 12, 29, 8, 0, 0, 0, utc), true},
		{"0 8 * * 1-5/2", time.Date(2026, 12, 30, 8, 0, 0, 0, utc), false},
		{"0 8 * * 1-5/2", time.Date(2026, 12, 31, 8, 0, 0, 0, utc), true},
		{"0 8 * * 1-5/2", time.Date(2027, 1, 1, 8, 0, 0, 0, utc), false},
		{"0 8 * * 1-5/2", time.Date(2027, 1, 2, 8, 0, 0, 0, utc), true},
		// 单值 + 步长：4/2 = APS 4,6 = 周五/周日。
		{"0 8 * * 4/2", time.Date(2027, 1, 1, 8, 0, 0, 0, utc), true},
		{"0 8 * * 4/2", time.Date(2027, 1, 2, 8, 0, 0, 0, utc), false},
		{"0 8 * * 4/2", time.Date(2027, 1, 3, 8, 0, 0, 0, utc), true},
		// 范围 + 步长：0-6/6 = 周一/周日。
		{"0 8 * * 0-6/6", time.Date(2026, 12, 28, 8, 0, 0, 0, utc), true},
		{"0 8 * * 0-6/6", time.Date(2026, 12, 29, 8, 0, 0, 0, utc), false},
		{"0 8 * * 0-6/6", time.Date(2027, 1, 3, 8, 0, 0, 0, utc), true},
		// 月名称。
		{"0 8 * jan,dec *", time.Date(2027, 1, 15, 8, 0, 0, 0, utc), true},
		{"0 8 * jan,dec *", time.Date(2026, 12, 15, 8, 0, 0, 0, utc), true},
		{"0 8 * jan,dec *", time.Date(2026, 11, 15, 8, 0, 0, 0, utc), false},
		// last 与其它 DOM 子表达式并列。
		{"0 8 last,15 * *", time.Date(2026, 12, 15, 8, 0, 0, 0, utc), true},
		{"0 8 last,15 * *", time.Date(2026, 12, 30, 8, 0, 0, 0, utc), false},
		{"0 8 last,15 * *", time.Date(2026, 12, 31, 8, 0, 0, 0, utc), true},
		// 秒被忽略。
		{"0 8 * * *", time.Date(2026, 12, 29, 8, 0, 59, 0, utc), true},
	}
	for _, tc := range cases {
		spec, err := parseAPSCron(tc.expr)
		if err != nil {
			t.Fatalf("parse %q: %v", tc.expr, err)
		}
		if got := spec.matches(tc.at); got != tc.want {
			t.Errorf("matches(%q, %s)=%v，期望 %v", tc.expr, tc.at.Format("2006-01-02 15:04:05 Mon"), got, tc.want)
		}
	}
}

// TestHostCronSupersetExpression 断言生成的宿主表达式是纯数字 Vixie 超集：
// 名称转数字、星期映射为宿主 1=周一…6=周六、0=周日；DOM+DOW 双受限时宿主 DOW 写 *；last 放宽到 28-31。
func TestHostCronSupersetExpression(t *testing.T) {
	cases := []struct {
		expr string
		want string
	}{
		{"0 8 * * 1", "0 8 * * 2"},               // APS 1=周二 → 宿主 2
		{"0 8 * * 1-5", "0 8 * * 2,3,4,5,6"},     // APS 周二至周六 → 宿主 2..6
		{"0 8 * * 0", "0 8 * * 1"},               // APS 0=周一 → 宿主 1
		{"0 8 * * mon-fri", "0 8 * * 1,2,3,4,5"}, // APS mon-fri=0-4 → 宿主 1..5
		{"0 8 * * sat-sun", "0 8 * * 0,6"},       // APS sat/sun=5/6 → 宿主 6/0
		{"0 8 * * 1/2", "0 8 * * 2,4,6"},         // APS 1,3,5（二/四/六）
		{"0 8 1 * 0", "0 8 1 * *"},               // DOM+DOW 双受限：宿主只在 1 日触发，DOW 由插件过滤
		{"0 8 1 * 1", "0 8 1 * *"},
		{"0 8 last * *", "0 8 28,29,30,31 * *"},       // last → 28-31，由插件精确过滤
		{"0 8 last,15 * 0", "0 8 15,28,29,30,31 * *"}, // last 与数字并列
		{"0 8 last * 0", "0 8 28,29,30,31 * *"},
		{"0 8 1-31 * 0", "0 8 * * 1"}, // DOM 覆盖 1..31 视为无限制
		{"0 8 1-31 * *", "0 8 * * *"},
		{"0 8 * * *", "0 8 * * *"},
		{"30 8 * * *", "30 8 * * *"},
		{"*/15 * * * *", "0,15,30,45 * * * *"},
		{"0 8 * 1,12 *", "0 8 * 1,12 *"},
		{"0 8 * jan,dec mon-fri", "0 8 * 1,12 1,2,3,4,5"},
	}
	numericFieldRe := regexp.MustCompile(`^[0-9*,/-]+$`)
	for _, tc := range cases {
		spec, err := parseAPSCron(tc.expr)
		if err != nil {
			t.Fatalf("parse %q: %v", tc.expr, err)
		}
		got := spec.hostExpr()
		if got != tc.want {
			t.Errorf("hostExpr(%q)=%q，期望 %q", tc.expr, got, tc.want)
		}
		if hostCron(tc.expr) != tc.want {
			t.Errorf("hostCron(%q)=%q，期望 %q", tc.expr, hostCron(tc.expr), tc.want)
		}
		fields := strings.Fields(got)
		if len(fields) != 5 {
			t.Fatalf("hostExpr(%q) 不是 5 段: %q", tc.expr, got)
		}
		for i, field := range fields {
			if !numericFieldRe.MatchString(field) {
				t.Errorf("hostExpr(%q) 第 %d 段含非数字字符: %q", tc.expr, i+1, field)
			}
		}
		if _, err := parseHostNumericCron(got); err != nil {
			t.Errorf("宿主数字解析器无法解析 hostExpr(%q)=%q: %v", tc.expr, got, err)
		}
		// 宿主 v1.0.17 对静态/动态 Cron 严格执行 ValidateCronExpr；插件生成的宿主表达式必须通过。
		if err := pluginsdk.ValidateCronExpr(got); err != nil {
			t.Errorf("宿主 ValidateCronExpr 拒绝 hostExpr(%q)=%q: %v", tc.expr, got, err)
		}
	}
}

// TestHostCronExpressionIsSupersetOfAPScheduler 在逐分钟扫描上验证：
// APScheduler 命中的每一分钟，宿主超集表达式必然也会触发（宿主可能多触发，由 OnCron 过滤）。
func TestHostCronExpressionIsSupersetOfAPScheduler(t *testing.T) {
	exprs := []string{
		"0 8 * * 1",
		"0 8 * * 1-5",
		"0 8 * * 0",
		"0 8 1 * 0",
		"0 8 1 * 1",
		"0 8 last * *",
		"0 8 * * sat-sun",
		"0 8 * * 1/2",
		"0 8 last,15 * 0",
		"0 8 * jan,dec mon-fri",
		"0 0 29 2 *",
		"*/15 * * * *",
	}
	start := time.Date(2027, 11, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2028, 4, 1, 0, 0, 0, 0, time.UTC) // 覆盖 2028-02-29
	for _, expr := range exprs {
		spec, err := parseAPSCron(expr)
		if err != nil {
			t.Fatalf("parse %q: %v", expr, err)
		}
		hostExpr := spec.hostExpr()
		hostSched, err := parseHostNumericCron(hostExpr)
		if err != nil {
			t.Fatalf("宿主解析 hostExpr(%q)=%q 失败: %v", expr, hostExpr, err)
		}
		hits := 0
		for ts := start; ts.Before(end); ts = ts.Add(time.Minute) {
			apsHit := spec.matches(ts)
			if apsHit {
				hits++
			}
			if apsHit && !hostSched.matches(ts) {
				t.Fatalf("APScheduler 命中 %s（%s），但宿主表达式 %q 未触发；表达式=%q",
					ts.Format("2006-01-02 15:04:05 Mon"), expr, hostExpr, expr)
			}
		}
		if hits == 0 {
			t.Errorf("表达式 %q 在扫描窗口内没有任何 APScheduler 命中（测试样本无效）", expr)
		}
	}
}

// TestEmptyCronFallsBackToDefaultAndStillRegisters 验证空 cron 不是“不注册”，而是与上游 _safe_cron 一样回退默认。
func TestEmptyCronFallsBackToDefaultAndStillRegisters(t *testing.T) {
	p := newTestPlugin(t, newFakeHost(), cfgWith(map[string]any{
		"cron": "", "timed_update_cron": "   ",
	}))
	if cfg := p.currentConfig(); cfg.Cron != defaultCron || cfg.TimedUpdateCron != defaultTimedUpdateCron {
		t.Fatalf("空 cron 应回退默认: %+v", cfg)
	}
	jobs := p.cronJobs()
	if len(jobs) != 2 {
		t.Fatalf("cron 数量=%d，期望 2（空值回退默认后仍注册）", len(jobs))
	}
	if jobs[0].Expr != hostCron(defaultCron) || jobs[0].Expr != "30 8 * * *" {
		t.Errorf("签到 cron=%q", jobs[0].Expr)
	}
	if jobs[1].Expr != hostCron(defaultTimedUpdateCron) || jobs[1].Expr != "0 3 * * *" {
		t.Errorf("同步 cron=%q", jobs[1].Expr)
	}
}

// TestOnCronAppliesAPSchedulerFilter 验证宿主按超集表达式触发后，OnCron 会用 APScheduler 语义过滤：
// DOM/DOW 双受限时仅 AND 命中执行；last 仅在月末执行。
func TestOnCronAppliesAPSchedulerFilter(t *testing.T) {
	ctx := context.Background()
	t.Run("dom-and-dow", func(t *testing.T) {
		// 0 8 1 * 0 = 每月 1 日且周一；宿主超集表达式为“每月 1 日触发”。
		p := newTestPlugin(t, newFakeHost(), cfgWith(map[string]any{
			"api_key": testAPIKey, "cron": "0 8 1 * 0", "timed_update_enabled": false,
		}))
		p.cancelTask(jobWebhookSync)
		p.signinJitterMax = 10 * time.Minute
		p.randFloat = func() float64 { return 0.5 }
		p.now = func() time.Time { return time.Date(2027, 2, 1, 8, 0, 0, 0, time.UTC) } // 周一且 1 日
		if err := p.OnCron(ctx, jobSigninCron); err != nil {
			t.Fatal(err)
		}
		due, pending := p.nextRun(jobSigninJitter)
		if !pending {
			t.Fatal("周一的 1 日应安排签到错峰任务")
		}
		if want := time.Date(2027, 2, 1, 8, 5, 0, 0, time.UTC); !due.Equal(want) {
			t.Errorf("错峰时间=%v，期望 %v", due, want)
		}

		// 另一个独立实例：1 日是周二（非周一）→ 宿主超集触发但插件必须跳过。
		p2 := newTestPlugin(t, newFakeHost(), cfgWith(map[string]any{
			"api_key": testAPIKey, "cron": "0 8 1 * 0", "timed_update_enabled": false,
		}))
		p2.cancelTask(jobWebhookSync)
		p2.signinJitterMax = 10 * time.Minute
		p2.randFloat = func() float64 { return 0.5 }
		p2.now = func() time.Time { return time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC) } // 周二且 1 日
		if err := p2.OnCron(ctx, jobSigninCron); err != nil {
			t.Fatal(err)
		}
		if _, pending := p2.nextRun(jobSigninJitter); pending {
			t.Error("1 日但不是周一不应安排签到")
		}

		// 0 8 1 * 1 = 每月 1 日且周二（APS 1=周二）；2026-12-01 是周二 → 命中。
		p3 := newTestPlugin(t, newFakeHost(), cfgWith(map[string]any{
			"api_key": testAPIKey, "cron": "0 8 1 * 1", "timed_update_enabled": false,
		}))
		p3.cancelTask(jobWebhookSync)
		p3.signinJitterMax = 10 * time.Minute
		p3.randFloat = func() float64 { return 0.5 }
		p3.now = func() time.Time { return time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC) }
		if err := p3.OnCron(ctx, jobSigninCron); err != nil {
			t.Fatal(err)
		}
		if _, pending := p3.nextRun(jobSigninJitter); !pending {
			t.Error("周二的 1 日应安排签到（APS 数字 1=周二）")
		}
	})

	t.Run("last-day", func(t *testing.T) {
		p := newTestPlugin(t, newFakeHost(), cfgWith(map[string]any{
			"api_key": testAPIKey, "cron": "0 8 last * *", "timed_update_enabled": false,
		}))
		p.cancelTask(jobWebhookSync)
		p.signinJitterMax = 10 * time.Minute
		p.randFloat = func() float64 { return 0.5 }
		p.now = func() time.Time { return time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC) }
		if err := p.OnCron(ctx, jobSigninCron); err != nil {
			t.Fatal(err)
		}
		if _, pending := p.nextRun(jobSigninJitter); pending {
			t.Error("非月末不应安排签到（宿主超集 28-31 日触发后由插件过滤）")
		}
		p.now = func() time.Time { return time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC) }
		if err := p.OnCron(ctx, jobSigninCron); err != nil {
			t.Fatal(err)
		}
		if _, pending := p.nextRun(jobSigninJitter); !pending {
			t.Error("月末最后一天应安排签到")
		}

		// 非月末的 28 日（宿主超集内）也不应执行；闰年 2 月 29 日才是月末。
		p2 := newTestPlugin(t, newFakeHost(), cfgWith(map[string]any{
			"api_key": testAPIKey, "cron": "0 8 last * *", "timed_update_enabled": false,
		}))
		p2.cancelTask(jobWebhookSync)
		p2.signinJitterMax = 10 * time.Minute
		p2.randFloat = func() float64 { return 0.5 }
		p2.now = func() time.Time { return time.Date(2028, 2, 28, 8, 0, 0, 0, time.UTC) }
		if err := p2.OnCron(ctx, jobSigninCron); err != nil {
			t.Fatal(err)
		}
		if _, pending := p2.nextRun(jobSigninJitter); pending {
			t.Error("闰年 2 月 28 日不是月末")
		}
		p2.now = func() time.Time { return time.Date(2028, 2, 29, 8, 0, 0, 0, time.UTC) }
		if err := p2.OnCron(ctx, jobSigninCron); err != nil {
			t.Fatal(err)
		}
		if _, pending := p2.nextRun(jobSigninJitter); !pending {
			t.Error("闰年 2 月 29 日是月末")
		}
	})
}

// TestManualCronActionBypassesScheduleFilter 验证管理员手动动作 /fengchao_signin_cron 与
// /fengchao_info_update_cron 不受“当前分钟必须命中 APScheduler 规则”的限制。
func TestManualCronActionBypassesScheduleFilter(t *testing.T) {
	ctx := context.Background()

	// 2026-12-01 08:00 是周二 1 日；cron 0 8 1 * 0 要求周一 → 定时触发应跳过，但手动动作必须放行。
	p := newTestPlugin(t, newFakeHost(), cfgWith(map[string]any{
		"api_key": testAPIKey, "cron": "0 8 1 * 0",
		"timed_update_enabled": true, "timed_update_cron": "0 8 1 * 0",
	}))
	p.cancelTask(jobWebhookSync)
	p.signinJitterMax = 10 * time.Minute
	p.infoJitterMax = 10 * time.Minute
	p.randFloat = func() float64 { return 0.5 }
	p.now = func() time.Time { return time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC) }
	if err := p.OnCron(ctx, jobSigninCron); err != nil {
		t.Fatal(err)
	}
	if _, pending := p.nextRun(jobSigninJitter); pending {
		t.Fatal("定时触发在非周一不应安排签到")
	}

	resp := p.HandleAction(ctx, &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/" + jobSigninCron})
	body := actionJSON(t, resp)
	if body["success"] != true {
		t.Fatalf("手动签到 cron 动作应成功: %v", body)
	}
	due, pending := p.nextRun(jobSigninJitter)
	if !pending {
		t.Fatal("手动签到 cron 动作应绕过到期检查并安排错峰")
	}
	if want := time.Date(2026, 12, 1, 8, 5, 0, 0, time.UTC); !due.Equal(want) {
		t.Errorf("手动签到错峰时间=%v，期望 %v", due, want)
	}

	// PT 人生同步同理：当前分钟不命中，但手动动作放行。
	resp = p.HandleAction(ctx, &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/" + jobInfoCron})
	body = actionJSON(t, resp)
	if body["success"] != true {
		t.Fatalf("手动同步 cron 动作应成功: %v", body)
	}
	due, pending = p.nextRun(jobInfoJitter)
	if !pending {
		t.Fatal("手动同步 cron 动作应绕过到期检查并安排错峰")
	}
	if want := time.Date(2026, 12, 1, 8, 5, 0, 0, time.UTC); !due.Equal(want) {
		t.Errorf("手动同步错峰时间=%v，期望 %v", due, want)
	}
}

// TestManualCronActionReportsNotScheduled 验证管理动作在未实际安排任务时不再返回
// “已安排…”的误导成功状态（插件禁用 / 独立同步任务关闭 / 已有 pending jitter）。
func TestManualCronActionReportsNotScheduled(t *testing.T) {
	ctx := context.Background()

	// 1) 插件总开关关闭：签到/同步动作均返回未安排原因。
	disabled := newTestPlugin(t, newFakeHost(), cfgWith(map[string]any{"api_key": testAPIKey, "enabled": false}))
	resp := disabled.HandleAction(ctx, &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/" + jobSigninCron})
	body := actionJSON(t, resp)
	if body["success"] != false || !strings.Contains(pyStr(body["message"]), "插件已禁用") {
		t.Errorf("禁用插件的签到 cron 动作应返回未安排原因: %v", body)
	}
	if _, pending := disabled.nextRun(jobSigninJitter); pending {
		t.Error("禁用插件不应安排签到错峰任务")
	}
	resp = disabled.HandleAction(ctx, &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/" + jobInfoCron})
	body = actionJSON(t, resp)
	if body["success"] != false || !strings.Contains(pyStr(body["message"]), "插件已禁用") {
		t.Errorf("禁用插件的同步 cron 动作应返回未安排原因: %v", body)
	}

	// 2) 独立同步任务关闭：同步动作未安排，签到动作正常。
	p := newTestPlugin(t, newFakeHost(), cfgWith(map[string]any{"api_key": testAPIKey, "timed_update_enabled": false}))
	p.signinJitterMax = 10 * time.Minute
	p.randFloat = func() float64 { return 0.5 }
	resp = p.HandleAction(ctx, &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/" + jobInfoCron})
	body = actionJSON(t, resp)
	if body["success"] != false || !strings.Contains(pyStr(body["message"]), "独立同步任务已关闭") {
		t.Errorf("关闭独立同步任务后动作应返回未安排原因: %v", body)
	}
	if _, pending := p.nextRun(jobInfoJitter); pending {
		t.Error("独立同步任务关闭时不应安排 PT 同步错峰")
	}

	// 3) 已有 pending jitter：重复手动触发不安排新任务并返回原因。
	resp = p.HandleAction(ctx, &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/" + jobSigninCron})
	body = actionJSON(t, resp)
	if body["success"] != true {
		t.Fatalf("首次手动签到 cron 应成功: %v", body)
	}
	firstDue, pending := p.nextRun(jobSigninJitter)
	if !pending {
		t.Fatal("首次手动签到应安排错峰任务")
	}
	resp = p.HandleAction(ctx, &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/" + jobSigninCron})
	body = actionJSON(t, resp)
	if body["success"] != false || !strings.Contains(pyStr(body["message"]), "跳过重复触发") {
		t.Errorf("重复手动触发应返回未安排原因: %v", body)
	}
	if secondDue, ok := p.nextRun(jobSigninJitter); !ok || !secondDue.Equal(firstDue) {
		t.Errorf("重复触发不应覆盖已 pending 的错峰任务: first=%v second=%v ok=%v", firstDue, secondDue, ok)
	}
}

// ==================== 宿主数字 Vixie 解析器副本（仅测试用，逻辑与宿主 pluginhost/cron.go 一致） ====================

type hostCronSchedule struct {
	minutes map[int]bool
	hours   map[int]bool
	dom     map[int]bool
	months  map[int]bool
	dow     map[int]bool
	domWild bool
	dowWild bool
}

func parseHostNumericCron(expr string) (*hostCronSchedule, error) {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return nil, fmt.Errorf("无效的 5 段 Cron 表达式: %q", expr)
	}
	minutes, err := parseHostCronField(fields[0], 0, 59)
	if err != nil {
		return nil, fmt.Errorf("分钟段错误: %w", err)
	}
	hours, err := parseHostCronField(fields[1], 0, 23)
	if err != nil {
		return nil, fmt.Errorf("小时段错误: %w", err)
	}
	dom, err := parseHostCronField(fields[2], 1, 31)
	if err != nil {
		return nil, fmt.Errorf("日段错误: %w", err)
	}
	months, err := parseHostCronField(fields[3], 1, 12)
	if err != nil {
		return nil, fmt.Errorf("月段错误: %w", err)
	}
	dow, err := parseHostCronField(fields[4], 0, 7)
	if err != nil {
		return nil, fmt.Errorf("周段错误: %w", err)
	}
	if dow[7] {
		dow[0] = true
	}
	return &hostCronSchedule{
		minutes: minutes, hours: hours, dom: dom, months: months, dow: dow,
		domWild: fields[2] == "*", dowWild: fields[4] == "*",
	}, nil
}

func (s *hostCronSchedule) matches(t time.Time) bool {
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

func parseHostCronField(raw string, minVal, maxVal int) (map[int]bool, error) {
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
