package main

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestCronJobsMatchUpstreamServiceModes(t *testing.T) {
	cases := []struct {
		name      string
		mutate    func(*Config)
		wantIDs   []string
		wantExprs []string
	}{
		{
			name:    "禁用时不注册任何任务",
			mutate:  func(c *Config) { c.Enabled = false },
			wantIDs: []string{},
		},
		{
			name: "计划任务（无标签清理）",
			mutate: func(c *Config) {
				c.Interval = "计划任务"
				c.IntervalCron = "*/15 * * * *"
				c.EnabledDelTags = false
			},
			wantIDs:   []string{jobIDDownloadSiteTag},
			wantExprs: []string{"*/15 * * * *"},
		},
		{
			name:      "计划任务（含删除未使用标签，清理任务先注册）",
			mutate:    func(c *Config) { c.Interval = "计划任务"; c.IntervalCron = "5 4 * * *"; c.EnabledDelTags = true },
			wantIDs:   []string{jobIDDeleteUnusedTag, jobIDDownloadSiteTag},
			wantExprs: []string{cleanupCronExpr, "5 4 * * *"},
		},
		{
			name:      "固定间隔不注册主 cron，仅保留清理任务",
			mutate:    func(c *Config) { c.Interval = "固定间隔"; c.EnabledDelTags = true },
			wantIDs:   []string{jobIDDeleteUnusedTag},
			wantExprs: []string{cleanupCronExpr},
		},
		{
			name:    "固定间隔无清理任务",
			mutate:  func(c *Config) { c.Interval = "固定间隔"; c.EnabledDelTags = false },
			wantIDs: []string{},
		},
		{
			name:    "禁用定时但保留清理任务",
			mutate:  func(c *Config) { c.Interval = "禁用"; c.EnabledDelTags = true },
			wantIDs: []string{jobIDDeleteUnusedTag},
		},
		{
			name:    "未知间隔视为不调度主任务",
			mutate:  func(c *Config) { c.Interval = "自定义未知"; c.EnabledDelTags = false },
			wantIDs: []string{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.Enabled = true
			tc.mutate(&cfg)
			p := newTestPlugin(newFakeHost(), cfg)
			jobs := p.cronJobs()
			if jobs == nil {
				t.Fatal("cronJobs 必须返回非 nil 切片（宿主三态语义：空切片=清空动态 cron）")
			}
			gotIDs := make([]string, 0, len(jobs))
			gotExprs := make([]string, 0, len(jobs))
			for _, j := range jobs {
				gotIDs = append(gotIDs, j.ID)
				gotExprs = append(gotExprs, j.Expr)
				if j.Name == "" || j.Action == "" {
					t.Errorf("cron job 缺少 name/action: %+v", j)
				}
			}
			if !reflect.DeepEqual(gotIDs, tc.wantIDs) {
				t.Errorf("cron job 顺序/ID 错误: got=%v want=%v", gotIDs, tc.wantIDs)
			}
			if tc.wantExprs != nil && !reflect.DeepEqual(gotExprs, tc.wantExprs) {
				t.Errorf("cron 表达式错误: got=%v want=%v", gotExprs, tc.wantExprs)
			}
		})
	}
}

func TestIntervalDurationMatchesUpstreamFixedIntervalRules(t *testing.T) {
	cases := []struct {
		name    string
		unit    string
		value   int
		want    time.Duration
		valid   bool
		clamped bool
	}{
		{name: "小时", unit: "小时", value: 2, want: 2 * time.Hour, valid: true},
		{name: "小时为 0 无效", unit: "小时", value: 0, valid: false},
		{name: "小时为负无效", unit: "小时", value: -1, valid: false},
		{name: "分钟正常", unit: "分钟", value: 7, want: 7 * time.Minute, valid: true},
		{name: "分钟不足 5 分钟钳制", unit: "分钟", value: 1, want: minFixedIntervalMinutes * time.Minute, valid: true, clamped: true},
		{name: "分钟为 0 钳制", unit: "分钟", value: 0, want: minFixedIntervalMinutes * time.Minute, valid: true, clamped: true},
		{name: "非小时单位按分钟（上游 else 分支）", unit: "未知单位", value: 3, want: minFixedIntervalMinutes * time.Minute, valid: true, clamped: true},
		{name: "分钟边界 5 不钳制", unit: "分钟", value: 5, want: 5 * time.Minute, valid: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.IntervalUnit = tc.unit
			cfg.IntervalTime = tc.value
			got, valid, clamped := intervalDuration(cfg)
			if got != tc.want || valid != tc.valid || clamped != tc.clamped {
				t.Errorf("intervalDuration(%q,%d) = (%v,%v,%v), want (%v,%v,%v)", tc.unit, tc.value, got, valid, clamped, tc.want, tc.valid, tc.clamped)
			}
		})
	}
}

func TestFixedIntervalSchedulerLifecycle(t *testing.T) {
	// 小时数无效：不启动定时器（对应上游 APScheduler 拒绝注册）。
	cfg := testConfig()
	cfg.Interval = "固定间隔"
	cfg.IntervalUnit = "小时"
	cfg.IntervalTime = 0
	p := newTestPlugin(newFakeHost(), cfg)
	p.restartFixedIntervalScheduler()
	p.timerMu.Lock()
	if p.timerCancel != nil {
		t.Error("小时数为 0 时不应启动固定间隔定时器")
	}
	p.timerMu.Unlock()

	// 有效配置：启动后可被 stop 停止。
	cfg.IntervalTime = 1
	p.cfg = cfg
	p.restartFixedIntervalScheduler()
	p.timerMu.Lock()
	cancel := p.timerCancel
	p.timerMu.Unlock()
	if cancel == nil {
		t.Fatal("有效固定间隔应启动定时器")
	}
	p.stopFixedIntervalScheduler()
	p.timerMu.Lock()
	if p.timerCancel != nil {
		t.Error("stop 后定时器应被清理")
	}
	p.timerMu.Unlock()
	_ = p.Stop(context.Background())

	// 禁用时不应启动。
	cfg.Enabled = false
	p.cfg = cfg
	p.restartFixedIntervalScheduler()
	p.timerMu.Lock()
	if p.timerCancel != nil {
		t.Error("禁用时不应启动固定间隔定时器")
	}
	p.timerMu.Unlock()
}

func TestOnCronGatingAndDispatch(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.histories["abc"] = historyItem("站点", "", "", 0)
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, nil, "", "")),
	}
	cfg := testConfig()
	cfg.Interval = "计划任务"
	cfg.EnabledTag = true
	p := newTestPlugin(host, cfg)
	// 计划任务默认 5 4 * * *；注入命中 04:05 的本地时间，OnCron 按 APScheduler 语义匹配。
	p.loc = time.UTC
	p.nowFunc = func() time.Time { return time.Date(2026, 1, 5, 4, 5, 30, 0, time.UTC) }

	// 固定间隔模式下残留的 DownloadSiteTag 任务不应执行。
	fixedCfg := cfg
	fixedCfg.Interval = "固定间隔"
	p.cfg = fixedCfg
	if err := p.OnCron(context.Background(), jobIDDownloadSiteTag); err != nil {
		t.Fatalf("固定间隔残留 job 不应报错: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("固定间隔模式下不应由 cron 触发补全: %+v", reqs)
	}

	// 计划任务模式：jobID 与 action 均可触发。
	p.cfg = cfg
	if err := p.OnCron(context.Background(), jobIDDownloadSiteTag); err != nil {
		t.Fatalf("计划任务 job 失败: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"站点"}) {
		t.Fatalf("计划任务应执行补全: %+v", reqs)
	}
	resetSetTags(host)
	if err := p.OnCron(context.Background(), "/run"); err != nil {
		t.Fatalf("/run 失败: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 1 {
		t.Fatalf("/run 应执行补全: %+v", reqs)
	}

	// 未开启 enabled_del_tags 时清理任务为空操作（不报错）。
	resetSetTags(host)
	if err := p.OnCron(context.Background(), jobIDDeleteUnusedTag); err != nil {
		t.Fatalf("未启用清理时 job 不应报错: %v", err)
	}
	// 未知 job 忽略。
	if err := p.OnCron(context.Background(), "DoesNotExist"); err != nil {
		t.Fatalf("未知 job 应忽略: %v", err)
	}
	// 禁用时不执行。
	disabled := cfg
	disabled.Enabled = false
	p.cfg = disabled
	resetSetTags(host)
	if err := p.OnCron(context.Background(), jobIDDownloadSiteTag); err != nil {
		t.Fatalf("禁用时 job 不应报错: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("禁用时不应执行 cron: %+v", reqs)
	}
}

func TestRuntimeStatusReturnsNilSidebarAndNonNilCronSlice(t *testing.T) {
	cfg := testConfig()
	cfg.Enabled = false
	p := newTestPlugin(newFakeHost(), cfg)
	enabled, nav, crons := p.RuntimeStatus(context.Background())
	if enabled || len(nav) != 0 {
		t.Errorf("禁用状态错误: enabled=%v nav=%+v", enabled, nav)
	}
	if crons == nil || len(crons) != 0 {
		t.Errorf("禁用时应返回非 nil 空 cron 切片以清空宿主动态任务，got=%#v", crons)
	}

	cfg.Enabled = true
	cfg.EnabledDelTags = true
	cfg.Interval = "固定间隔"
	p.cfg = cfg
	enabled, nav, crons = p.RuntimeStatus(context.Background())
	if !enabled || len(nav) != 0 || len(crons) != 1 || crons[0].ID != jobIDDeleteUnusedTag {
		t.Errorf("启用状态/动态 cron 错误: enabled=%v nav=%+v crons=%+v", enabled, nav, crons)
	}
}

func TestScheduleOnlyOnceRunExecutesOnce(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.histories["abc"] = historyItem("站点", "", "", 0)
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, nil, "", "")),
	}
	cfg := testConfig()
	cfg.EnabledTag = true
	p := newTestPlugin(host, cfg)
	p.onlyOnceDelay = 10 * time.Millisecond
	defer func() { _ = p.Stop(context.Background()) }()
	p.scheduleOnlyOnceRun()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if reqs := setTagRequests(host); len(reqs) > 0 {
			if !reflect.DeepEqual(reqs[0].Tags, []string{"站点"}) {
				t.Fatalf("onlyonce 标签错误: %+v", reqs[0])
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("onlyonce 任务未在 2 秒内执行")
}

func onlyOnceTestHost() *fakeHost {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.histories["abc"] = historyItem("站点", "", "", 0)
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, nil, "", "")),
	}
	return host
}

func TestOnlyOnceCanceledByLaterSaveConfig(t *testing.T) {
	host := onlyOnceTestHost()
	p := newTestPlugin(host, testConfig())
	p.onlyOnceDelay = 150 * time.Millisecond
	defer func() { _ = p.Stop(context.Background()) }()

	if err := p.saveConfig(context.Background(), map[string]any{"enabled": true, "onlyonce": true}); err != nil {
		t.Fatalf("第一次保存失败: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	// 3 秒（测试缩短为 150ms）内再次保存并关闭：旧 onlyonce 应被取消（上游第二次 init 的 stop_service）。
	if err := p.saveConfig(context.Background(), map[string]any{"enabled": false, "onlyonce": false}); err != nil {
		t.Fatalf("第二次保存失败: %v", err)
	}
	time.Sleep(260 * time.Millisecond)
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("旧 onlyonce 任务应被后续保存取消，不应执行: %+v", reqs)
	}
}

func TestOnlyOnceOnlyLatestRequestRuns(t *testing.T) {
	host := onlyOnceTestHost()
	p := newTestPlugin(host, testConfig())
	p.onlyOnceDelay = 180 * time.Millisecond
	defer func() { _ = p.Stop(context.Background()) }()

	if err := p.saveConfig(context.Background(), map[string]any{"enabled": true, "onlyonce": true}); err != nil {
		t.Fatalf("第一次保存失败: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	p.onlyOnceDelay = 40 * time.Millisecond
	if err := p.saveConfig(context.Background(), map[string]any{"enabled": true, "onlyonce": true}); err != nil {
		t.Fatalf("第二次保存失败: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(setTagRequests(host)) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := len(setTagRequests(host)); got != 1 {
		t.Fatalf("连续两次 onlyonce 只应执行最新请求一次，got=%d", got)
	}
	// 等到第一次请求原定的 180ms 之后，确认旧任务不会补跑。
	time.Sleep(240 * time.Millisecond)
	if got := len(setTagRequests(host)); got != 1 {
		t.Fatalf("被替换的旧 onlyonce 任务不应补跑，got=%d", got)
	}
}

func TestStopCancelsOnlyOnce(t *testing.T) {
	host := onlyOnceTestHost()
	p := newTestPlugin(host, testConfig())
	p.onlyOnceDelay = 120 * time.Millisecond

	if err := p.saveConfig(context.Background(), map[string]any{"enabled": true, "onlyonce": true}); err != nil {
		t.Fatalf("保存失败: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	if err := p.Stop(context.Background()); err != nil {
		t.Fatalf("Stop 失败: %v", err)
	}
	time.Sleep(220 * time.Millisecond)
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("Stop 应取消待执行的 onlyonce 任务: %+v", reqs)
	}
}

func TestInitCancelsPendingOnlyOnce(t *testing.T) {
	host := onlyOnceTestHost()
	p := NewPlugin()
	p.onlyOnceDelay = 150 * time.Millisecond
	defer func() { _ = p.Stop(context.Background()) }()

	firstCfg := map[string]any{
		"enabled":              true,
		"onlyonce":             true,
		"enabled_tag":          true,
		"downloaders":          []any{"qb"},
		"interval":             "禁用",
		"tracker_mappings_str": trackerMappingsDefault,
	}
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: firstCfg}); err != nil {
		t.Fatalf("第一次 Init 失败: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	secondCfg := map[string]any{
		"enabled":              true,
		"onlyonce":             false,
		"enabled_tag":          true,
		"downloaders":          []any{"qb"},
		"interval":             "禁用",
		"tracker_mappings_str": trackerMappingsDefault,
	}
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: secondCfg}); err != nil {
		t.Fatalf("第二次 Init 失败: %v", err)
	}
	time.Sleep(260 * time.Millisecond)
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("重新 Init 应取消旧的 onlyonce 待执行任务: %+v", reqs)
	}
}
