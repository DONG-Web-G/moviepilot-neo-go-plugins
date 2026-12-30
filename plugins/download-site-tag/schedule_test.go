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

func onlyOnceInitConfig(onlyOnce bool) map[string]any {
	return map[string]any{
		"enabled":              true,
		"onlyonce":             onlyOnce,
		"enabled_tag":          true,
		"downloaders":          []any{"qb"},
		"interval":             "禁用",
		"tracker_mappings_str": trackerMappingsDefault,
	}
}

func TestInitCancelsPendingOnlyOnceOnConfigChange(t *testing.T) {
	host := onlyOnceTestHost()
	p := NewPlugin()
	p.onlyOnceDelay = 150 * time.Millisecond
	defer func() { _ = p.Stop(context.Background()) }()

	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: onlyOnceInitConfig(true)}); err != nil {
		t.Fatalf("第一次 Init 失败: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	secondCfg := onlyOnceInitConfig(false)
	// 真实配置变化（enabled 改变）不是宿主收敛，必须取消旧的 onlyonce pending。
	secondCfg["enabled"] = false
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: secondCfg}); err != nil {
		t.Fatalf("第二次 Init 失败: %v", err)
	}
	time.Sleep(260 * time.Millisecond)
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("配置变化后的 Init 应取消旧的 onlyonce 待执行任务: %+v", reqs)
	}
}

func TestInitPreservesPendingOnlyOnceOnHostConvergence(t *testing.T) {
	host := onlyOnceTestHost()
	p := NewPlugin()
	p.onlyOnceDelay = 120 * time.Millisecond
	defer func() { _ = p.Stop(context.Background()) }()

	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Config: onlyOnceInitConfig(true), Reason: pluginsdk.InitReasonUserSave,
	}); err != nil {
		t.Fatalf("第一次 Init 失败: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	// 宿主配置 API 保存 onlyonce=true 后，插件回写 onlyonce=false 会触发宿主补发 reason=config_convergence 的 Init；
	// 该次必须保留刚安排的 pending。
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Config: onlyOnceInitConfig(false), Reason: pluginsdk.InitReasonConfigConvergence,
	}); err != nil {
		t.Fatalf("收敛 Init 失败: %v", err)
	}
	p.onceMu.Lock()
	armed := p.onceArmed
	converged := armed != nil && armed.converged
	p.onceMu.Unlock()
	if !converged {
		t.Fatal("相同配置的第二次 Init 应标记为宿主收敛并保留 armed pending")
	}
	waitForCondition(t, 2*time.Second, func() bool {
		return len(setTagRequests(host)) > 0
	}, "宿主收敛 Init 不应取消 onlyonce，任务应在延迟后执行")
	if reqs := setTagRequests(host); len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"站点"}) {
		t.Fatalf("收敛后 onlyonce 应只执行一次站点标签: %+v", reqs)
	}
	time.Sleep(160 * time.Millisecond)
	if got := len(setTagRequests(host)); got != 1 {
		t.Fatalf("收敛后只能执行一次 onlyonce，got=%d", got)
	}
}

func TestInitNonConvergenceReasonAfterConvergenceCancelsOnlyOnce(t *testing.T) {
	host := onlyOnceTestHost()
	p := NewPlugin()
	p.onlyOnceDelay = 150 * time.Millisecond
	defer func() { _ = p.Stop(context.Background()) }()

	firstCfg := onlyOnceInitConfig(true)
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Config: firstCfg, Reason: pluginsdk.InitReasonUserSave,
	}); err != nil {
		t.Fatalf("第一次 Init 失败: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	secondCfg := onlyOnceInitConfig(false)
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Config: secondCfg, Reason: pluginsdk.InitReasonConfigConvergence,
	}); err != nil {
		t.Fatalf("收敛 Init 失败: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	// 之后非 config_convergence 的 Init（如 reload）按最新宿主 reason 语义取消旧 pending。
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Config: secondCfg, Reason: pluginsdk.InitReasonReload,
	}); err != nil {
		t.Fatalf("第三次 Init 失败: %v", err)
	}
	time.Sleep(260 * time.Millisecond)
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("非收敛 reload Init 应取消 onlyonce pending: %+v", reqs)
	}
}

func TestSaveConfigCancelsInitArmedOnlyOnce(t *testing.T) {
	host := onlyOnceTestHost()
	p := NewPlugin()
	p.onlyOnceDelay = 150 * time.Millisecond
	defer func() { _ = p.Stop(context.Background()) }()

	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: onlyOnceInitConfig(true)}); err != nil {
		t.Fatalf("Init 失败: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	// iframe/动作保存路径不参与宿主收敛，保存时应取消 Init 路径已 armed 的 pending。
	if err := p.saveConfig(context.Background(), map[string]any{"enabled": false}); err != nil {
		t.Fatalf("saveConfig 失败: %v", err)
	}
	time.Sleep(260 * time.Millisecond)
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("saveConfig 应取消 Init 路径 armed 的 onlyonce: %+v", reqs)
	}
}

func TestStopCancelsInitArmedOnlyOnce(t *testing.T) {
	host := onlyOnceTestHost()
	p := NewPlugin()
	p.onlyOnceDelay = 120 * time.Millisecond

	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: onlyOnceInitConfig(true)}); err != nil {
		t.Fatalf("Init 失败: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	if err := p.Stop(context.Background()); err != nil {
		t.Fatalf("Stop 失败: %v", err)
	}
	time.Sleep(220 * time.Millisecond)
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("Stop 应取消 Init 路径 armed 的 onlyonce: %+v", reqs)
	}
}

func waitForCondition(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(msg)
}

func TestInitRunsUnusedTagCleanupAndResetsCursors(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, []string{"站点"}, "", "")),
	}
	host.tagLists["qb"] = []string{"站点"}
	p := NewPlugin()
	p.delCursors["qb"] = 99 // 旧游标应在 Init 时被清空（对应上游 init_plugin 重置 _del_tags_task_rid）
	defer func() { _ = p.Stop(context.Background()) }()

	cfg := map[string]any{
		"enabled":              true,
		"enabled_tag":          true,
		"enabled_del_tags":     true,
		"downloaders":          []any{"qb"},
		"interval":             "禁用",
		"tracker_mappings_str": trackerMappingsDefault,
	}
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: cfg}); err != nil {
		t.Fatalf("Init 失败: %v", err)
	}
	waitForCondition(t, 2*time.Second, func() bool {
		p.delMu.Lock()
		defer p.delMu.Unlock()
		_, ok := p.delCursors["qb"]
		return ok
	}, "Init 应异步执行一次未使用标签清理任务并保存基线游标")

	host.mu.Lock()
	syncCalls := append([]pluginsdk.SyncDownloaderChangesRequest{}, host.syncCalls...)
	host.mu.Unlock()
	if len(syncCalls) != 1 || syncCalls[0].Downloader != "qb" || syncCalls[0].Cursor != 0 {
		t.Fatalf("Init 初始化清理应以 cursor=0 建立基线: %+v", syncCalls)
	}
	p.delMu.Lock()
	cursor := p.delCursors["qb"]
	p.delMu.Unlock()
	if cursor != 1 {
		t.Fatalf("Init 基线应保存 next_cursor=1（旧游标 99 已清空），got=%d", cursor)
	}
	if len(host.tagListCalls) != 0 || len(host.deleteTags) != 0 {
		t.Fatalf("初始化首次同步只建立基线，不应清理: lists=%v deletes=%+v", host.tagListCalls, host.deleteTags)
	}
}

func TestSaveConfigResetsUnusedTagCursors(t *testing.T) {
	t.Run("未启用清理时也清空游标", func(t *testing.T) {
		host := newFakeHost()
		host.downloaders = []pluginsdk.DownloaderSnapshot{
			snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, []string{"站点"}, "", "")),
		}
		cfg := testConfig()
		cfg.EnabledDelTags = false
		p := newTestPlugin(host, cfg)
		p.delCursors["qb"] = 42
		if err := p.saveConfig(context.Background(), map[string]any{"enabled": true}); err != nil {
			t.Fatalf("saveConfig 失败: %v", err)
		}
		p.delMu.Lock()
		n := len(p.delCursors)
		p.delMu.Unlock()
		if n != 0 {
			t.Fatalf("保存配置等价重新初始化，应清空游标表，got=%d", n)
		}
		if len(host.syncCalls) != 0 {
			t.Fatalf("未启用 enabled_del_tags 时不应触发清理任务: %+v", host.syncCalls)
		}
	})

	t.Run("启用清理时清空游标并重新建立基线", func(t *testing.T) {
		host := newFakeHost()
		host.downloaders = []pluginsdk.DownloaderSnapshot{
			snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, []string{"站点"}, "", "")),
		}
		host.tagLists["qb"] = []string{"站点"}
		cfg := testConfig()
		cfg.EnabledDelTags = true
		p := newTestPlugin(host, cfg)
		defer func() { _ = p.Stop(context.Background()) }()
		p.delCursors["qb"] = 42
		if err := p.saveConfig(context.Background(), map[string]any{"enabled": true}); err != nil {
			t.Fatalf("saveConfig 失败: %v", err)
		}
		waitForCondition(t, 2*time.Second, func() bool {
			host.mu.Lock()
			defer host.mu.Unlock()
			return len(host.syncCalls) >= 1
		}, "保存配置后应异步执行一次未使用标签清理任务")
		host.mu.Lock()
		first := host.syncCalls[0]
		host.mu.Unlock()
		if first.Downloader != "qb" || first.Cursor != 0 {
			t.Fatalf("保存配置后应以 cursor=0 重新建立基线（不用旧游标 42）: %+v", first)
		}
		waitForCondition(t, 2*time.Second, func() bool {
			p.delMu.Lock()
			defer p.delMu.Unlock()
			return p.delCursors["qb"] == 1
		}, "保存配置后的基线应保存 next_cursor=1")
	})
}

func TestOnCronCleanupRunsUnusedTagsTask(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, []string{"站点"}, "", "")),
	}
	host.tagLists["qb"] = []string{"站点", "unused"}
	host.syncHook = func(req pluginsdk.SyncDownloaderChangesRequest, _ int) (*pluginsdk.SyncDownloaderChangesResponse, error) {
		return &pluginsdk.SyncDownloaderChangesResponse{
			Downloader:    req.Downloader,
			NextCursor:    req.Cursor + 1,
			FullUpdate:    false,
			RemovedHashes: []string{"gone"},
		}, nil
	}
	cfg := testConfig()
	cfg.EnabledDelTags = true
	p := newTestPlugin(host, cfg)
	p.delCursors["qb"] = 7 // 已有游标：cron 增量发现删种后触发清理

	if err := p.OnCron(context.Background(), jobIDDeleteUnusedTag); err != nil {
		t.Fatalf("清理 cron 不应报错: %v", err)
	}
	host.mu.Lock()
	syncCalls := append([]pluginsdk.SyncDownloaderChangesRequest{}, host.syncCalls...)
	host.mu.Unlock()
	if len(syncCalls) != 1 || syncCalls[0].Cursor != 7 {
		t.Fatalf("5 分钟清理任务应使用当前游标 7 拉取增量: %+v", syncCalls)
	}
	if len(host.deleteTags) != 1 || !reflect.DeepEqual(host.deleteTags[0].Tags, []string{"unused"}) || !host.deleteTags[0].UnusedOnly {
		t.Fatalf("cron 发现删种后应清理未使用标签: %+v", host.deleteTags)
	}
}

// TestInitReasonConfigConvergencePreservesPendingAndSkipsConfigSave covers #563:
// an explicit config_convergence Init must keep the one-time task armed by the
// user_save Init, must not persist config again, and must not reset the unused
// tag cleanup cursor.
func TestInitReasonConfigConvergencePreservesPendingAndSkipsConfigSave(t *testing.T) {
	host := onlyOnceTestHost()
	p := NewPlugin()
	p.onlyOnceDelay = 120 * time.Millisecond
	defer func() { _ = p.Stop(context.Background()) }()

	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonUserSave,
		Config: onlyOnceInitConfig(true),
	}); err != nil {
		t.Fatalf("user_save Init 失败: %v", err)
	}
	if got := len(host.configSaves); got != 1 {
		t.Fatalf("user_save Init 应持久化一次 onlyonce 复位配置，实际 %d 次", got)
	}
	// 模拟宿主收敛到达时：游标已被旧值占用，收敛 Init 不应重置它。
	p.delMu.Lock()
	p.delCursors["qb"] = 7
	p.delMu.Unlock()
	time.Sleep(20 * time.Millisecond)

	persisted := cloneConfigMap(host.configSaves[0])
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonConfigConvergence,
		Config: persisted,
	}); err != nil {
		t.Fatalf("config_convergence Init 失败: %v", err)
	}
	if got := len(host.configSaves); got != 1 {
		t.Fatalf("config_convergence Init 不应再次写配置，实际 %d 次", got)
	}
	p.onceMu.Lock()
	armed := p.onceArmed
	converged := armed != nil && armed.converged
	p.onceMu.Unlock()
	if !converged {
		t.Fatal("config_convergence Init 应标记 armed pending 已收敛并保留")
	}
	p.delMu.Lock()
	cursor := p.delCursors["qb"]
	p.delMu.Unlock()
	if cursor != 7 {
		t.Fatalf("config_convergence Init 不应重置未使用标签游标，got=%d", cursor)
	}
	waitForCondition(t, 2*time.Second, func() bool {
		return len(setTagRequests(host)) > 0
	}, "config_convergence Init 不应取消 onlyonce，任务应在延迟后执行")
	time.Sleep(160 * time.Millisecond)
	if reqs := setTagRequests(host); len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"站点"}) {
		t.Fatalf("收敛后 onlyonce 应只执行一次站点标签: %+v", reqs)
	}
}

// TestInitReasonReloadCancelsPendingOnlyOnce verifies the non-convergence
// reasons (e.g. reload) keep the original stop_service semantics: a pending
// one-time task is cancelled even when the known config is unchanged.
func TestInitReasonReloadCancelsPendingOnlyOnce(t *testing.T) {
	host := onlyOnceTestHost()
	p := NewPlugin()
	p.onlyOnceDelay = 150 * time.Millisecond
	defer func() { _ = p.Stop(context.Background()) }()

	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonUserSave,
		Config: onlyOnceInitConfig(true),
	}); err != nil {
		t.Fatalf("user_save Init 失败: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonReload,
		Config: onlyOnceInitConfig(false),
	}); err != nil {
		t.Fatalf("reload Init 失败: %v", err)
	}
	time.Sleep(260 * time.Millisecond)
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("reload Init 应取消旧 pending onlyonce，不应执行: %+v", reqs)
	}
}

// TestInitDoesNotWaitForHistoryRunLock covers #569: Init never acquires the
// long-running history lock (runMu). Holding runMu must not delay an Init.
func TestInitDoesNotWaitForHistoryRunLock(t *testing.T) {
	cases := []struct {
		name   string
		reason string
		config map[string]any
	}{
		{name: "config_convergence", reason: pluginsdk.InitReasonConfigConvergence, config: onlyOnceInitConfig(false)},
		{name: "user_save_onlyonce", reason: pluginsdk.InitReasonUserSave, config: onlyOnceInitConfig(true)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := onlyOnceTestHost()
			p := NewPlugin()
			p.onlyOnceDelay = time.Hour
			defer func() { _ = p.Stop(context.Background()) }()

			p.runMu.Lock() // 模拟在途历史补全任务持有 runMu
			done := make(chan struct{})
			go func() {
				_, _ = p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
					Reason: tc.reason,
					Config: tc.config,
				})
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				p.runMu.Unlock()
				t.Fatal("Init 不应等待历史任务持有的 runMu")
			}
			p.runMu.Unlock()
		})
	}
}
