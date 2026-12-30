package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestInitBuildsDynamicCronFromConfiguredHour(t *testing.T) {
	now := testNow()
	cases := []struct {
		name     string
		config   map[string]any
		enabled  bool
		wantCron bool
		wantExpr string
	}{
		{
			name:     "enabled string hour",
			config:   map[string]any{"enabled": true, "time": "7", "subtype": []any{"movie"}, "msgtype": "Agent"},
			enabled:  true,
			wantCron: true,
			wantExpr: "0 7 * * *",
		},
		{
			name:     "enabled midnight",
			config:   map[string]any{"enabled": true, "time": 0},
			enabled:  true,
			wantCron: true,
			wantExpr: "0 0 * * *",
		},
		{
			name:     "enabled whitespace hour",
			config:   map[string]any{"enabled": true, "time": " 9 "},
			enabled:  true,
			wantCron: true,
			wantExpr: "0 9 * * *",
		},
		{
			name:    "disabled clears cron",
			config:  map[string]any{"enabled": false, "time": "7"},
			enabled: false,
		},
		{
			name:     "invalid hour 24",
			config:   map[string]any{"enabled": true, "time": "24"},
			enabled:  true,
			wantCron: false,
		},
		{
			name:     "boolean hour rejected",
			config:   map[string]any{"enabled": true, "time": true},
			enabled:  true,
			wantCron: false,
		},
		{
			name:     "null hour rejected",
			config:   map[string]any{"enabled": true, "time": nil},
			enabled:  true,
			wantCron: false,
		},
		{
			name:    "defaults",
			config:  nil,
			enabled: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHost()
			p := newTestPlugin(f, now)
			resp, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: tc.config})
			if err != nil {
				t.Fatalf("Init 返回错误: %v", err)
			}
			if resp == nil || !resp.OK || resp.Enabled != tc.enabled {
				t.Fatalf("InitResponse 不正确: %#v", resp)
			}
			if resp.CronJobs == nil {
				t.Fatal("CronJobs 应为非 nil 三态语义切片")
			}
			if tc.wantCron {
				if len(resp.CronJobs) != 1 {
					t.Fatalf("应注册 1 个动态 cron，实际 %#v", resp.CronJobs)
				}
				job := resp.CronJobs[0]
				if job.ID != jobDailyID || job.Name != jobDailyName || job.Expr != tc.wantExpr || job.Action != jobDailyAction {
					t.Fatalf("cron 定义不正确: %#v", job)
				}
			} else if len(resp.CronJobs) != 0 {
				t.Fatalf("不应注册 cron，实际 %#v", resp.CronJobs)
			}
			enabled, nav, crons := p.RuntimeStatus(context.Background())
			if enabled != tc.enabled || len(nav) != 0 || !reflect.DeepEqual(crons, resp.CronJobs) {
				t.Fatalf("RuntimeStatus 未反映最新配置: enabled=%v nav=%v crons=%#v", enabled, nav, crons)
			}
		})
	}

	t.Run("state exposes diagnostics without dropping config keys", func(t *testing.T) {
		f := newFakeHost()
		p := newTestPlugin(f, now)
		_, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{
			"enabled": true, "time": "7", "subtype": []any{"movie"}, "msgtype": "Agent",
		}})
		if err != nil {
			t.Fatalf("Init 返回错误: %v", err)
		}
		state := p.stateMap()
		if state["enabled"] != true || state["time"] != "7" || state["msgtype"] != "Agent" {
			t.Fatalf("state 配置字段不正确: %#v", state)
		}
		if state["hour_valid"] != true || state["cron"] != "0 7 * * *" {
			t.Fatalf("state 时间诊断不正确: %#v", state)
		}
		if state["effective_msgtype"] != "智能体" || state["effective_msgtype_name"] != "Agent" {
			t.Fatalf("state 消息类型诊断不正确: %#v", state)
		}
		if !reflect.DeepEqual(state["effective_subtype"], []string{"movie"}) {
			t.Fatalf("state 有效订阅类型不正确: %#v", state["effective_subtype"])
		}
	})
}

func TestInitOnlyOnceResetsPersistedFlagAndRunsEvenWhenDisabled(t *testing.T) {
	f := newFakeHost()
	f.subs = []pluginsdk.SubscribeItem{{Name: "电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}}
	f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
		return &pluginsdk.DoubanMetadataResponse{ReleaseDate: testDate}, nil
	}
	p := newTestPlugin(f, testNow())
	p.onceDelay = 5 * time.Millisecond
	resp, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": false, "onlyonce": true, "time": 9,
		"subtype": []string{"movie"}, "msgtype": "Plugin",
	}})
	if err != nil {
		t.Fatalf("Init 返回错误: %v", err)
	}
	if resp.Enabled {
		t.Fatal("enabled=false 时 InitResponse.Enabled 应为 false")
	}
	if len(resp.CronJobs) != 0 {
		t.Fatalf("禁用状态不应注册 cron: %#v", resp.CronJobs)
	}
	if p.currentConfig().OnlyOnce {
		t.Fatal("一次性开关应在内存中复位")
	}
	saved := f.savedConfigs()
	if len(saved) != 1 {
		t.Fatalf("应持久化一次复位后的配置，实际 %d 次", len(saved))
	}
	want := map[string]any{
		"enabled": false, "onlyonce": false, "time": 9,
		"subtype": []string{"movie"}, "msgtype": "Subscribe",
		msgTypeMigratedKey: true,
	}
	if !reflect.DeepEqual(saved[0], want) {
		t.Fatalf("持久化配置不符合预期（五键 + 迁移标记）:\n got=%#v\nwant=%#v", saved[0], want)
	}
	waitFor(t, func() bool { return len(f.sentMessages()) == 1 }, 2*time.Second)
	sent := f.sentMessages()
	if sent[0].Title != movieReminderTitle || sent[0].Text != moviePrefix+"电影\n" {
		t.Fatalf("一次性任务应在禁用状态也执行: %#v", sent[0])
	}
	if sent[0].MType != "订阅" {
		t.Fatalf("遗留 Plugin 配置迁移后应按「订阅」发送: %q", sent[0].MType)
	}
}

func TestInitOnlyOncePersistFailureDoesNotRun(t *testing.T) {
	f := newFakeHost()
	f.saveErr = errors.New("config save failed")
	f.subs = []pluginsdk.SubscribeItem{{Name: "电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}}
	f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
		return &pluginsdk.DoubanMetadataResponse{ReleaseDate: testDate}, nil
	}
	p := newTestPlugin(f, testNow())
	p.onceDelay = 15 * time.Millisecond
	resp, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "onlyonce": true, "time": 9, "subtype": []string{"movie"},
	}})
	if err != nil {
		t.Fatalf("Init 不应因一次性开关复位失败而失败: %v", err)
	}
	if resp == nil || !resp.OK || len(resp.CronJobs) != 1 {
		t.Fatalf("InitResponse 应保持可用: %#v", resp)
	}
	if f.saveAttemptCount() != 1 {
		t.Fatalf("应尝试持久化一次，实际 %d", f.saveAttemptCount())
	}
	if len(f.savedConfigs()) != 0 {
		t.Fatal("保存失败时不应记录成功配置")
	}
	if !p.currentConfig().OnlyOnce {
		t.Fatal("复位持久化失败后应保留一次性开关为 true，等待下次 Init 重试")
	}
	time.Sleep(80 * time.Millisecond)
	if len(f.sentMessages()) != 0 || f.listCallCount() != 0 {
		t.Fatalf("复位失败时不应执行一次性任务: sent=%d lists=%d", len(f.sentMessages()), f.listCallCount())
	}
}

func TestSaveConfigResetsOnlyOnceAndUpdatesRuntimeStatus(t *testing.T) {
	f := newFakeHost()
	p := newTestPlugin(f, testNow())
	p.onceDelay = 5 * time.Millisecond
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{}}); err != nil {
		t.Fatalf("Init 返回错误: %v", err)
	}
	err := p.saveConfig(context.Background(), map[string]any{
		"enabled": true, "onlyonce": true, "time": "8",
		"subtype": []any{"tv"}, "msgtype": "Agent",
	})
	if err != nil {
		t.Fatalf("saveConfig 返回错误: %v", err)
	}
	saved := f.savedConfigs()
	if len(saved) != 1 {
		t.Fatalf("应保存一次，实际 %d", len(saved))
	}
	wantSaved := map[string]any{
		"enabled": true, "onlyonce": false, "time": "8",
		"subtype": []string{"tv"}, "msgtype": "Agent",
		msgTypeMigratedKey: true,
	}
	if !reflect.DeepEqual(saved[0], wantSaved) {
		t.Fatalf("保存配置不符合预期:\n got=%#v\nwant=%#v", saved[0], wantSaved)
	}
	enabled, nav, crons := p.RuntimeStatus(context.Background())
	if !enabled || len(nav) != 0 || len(crons) != 1 || crons[0].Expr != "0 8 * * *" {
		t.Fatalf("保存后动态 cron 未更新: enabled=%v crons=%#v", enabled, crons)
	}
	state := p.stateMap()
	if state["onlyonce"] != false || state["enabled"] != true || state["time"] != "8" {
		t.Fatalf("state 未反映保存结果: %#v", state)
	}
	if state["effective_msgtype"] != "智能体" || state["cron"] != "0 8 * * *" {
		t.Fatalf("state 诊断未更新: %#v", state)
	}
	waitFor(t, func() bool { return f.listCallCount() >= 1 }, 2*time.Second)

	// 部分保存保留其他字段，不重复触发一次性任务。
	listsBefore := f.listCallCount()
	if err := p.saveConfig(context.Background(), map[string]any{"msgtype": "Manual"}); err != nil {
		t.Fatalf("部分保存返回错误: %v", err)
	}
	saved = f.savedConfigs()
	if len(saved) != 2 {
		t.Fatalf("应再保存一次，实际 %d", len(saved))
	}
	wantPartial := map[string]any{
		"enabled": true, "onlyonce": false, "time": "8",
		"subtype": []string{"tv"}, "msgtype": "Manual",
		msgTypeMigratedKey: true,
	}
	if !reflect.DeepEqual(saved[1], wantPartial) {
		t.Fatalf("部分保存结果不正确:\n got=%#v\nwant=%#v", saved[1], wantPartial)
	}
	time.Sleep(40 * time.Millisecond)
	if f.listCallCount() != listsBefore {
		t.Fatalf("onlyonce=false 的保存不应触发任务: before=%d after=%d", listsBefore, f.listCallCount())
	}
}

func TestSaveConfigPersistFailureKeepsStateAndDoesNotRun(t *testing.T) {
	f := newFakeHost()
	f.saveErr = errors.New("save failed")
	p := newTestPlugin(f, testNow())
	p.onceDelay = 15 * time.Millisecond
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{}}); err != nil {
		t.Fatalf("Init 返回错误: %v", err)
	}
	err := p.saveConfig(context.Background(), map[string]any{"enabled": true, "onlyonce": true, "time": "8"})
	if err == nil {
		t.Fatal("持久化失败应返回错误")
	}
	if got := p.currentConfig(); got.Enabled || got.OnlyOnce || got.Time != defaultHour {
		t.Fatalf("保存失败不应修改内存配置: %#v", got)
	}
	if len(f.savedConfigs()) != 0 || f.saveAttemptCount() != 1 {
		t.Fatalf("保存失败记录不正确: saved=%d attempts=%d", len(f.savedConfigs()), f.saveAttemptCount())
	}
	time.Sleep(80 * time.Millisecond)
	if f.listCallCount() != 0 || len(f.sentMessages()) != 0 {
		t.Fatalf("保存失败不应触发任务: lists=%d sent=%d", f.listCallCount(), len(f.sentMessages()))
	}
}

// TestSaveConfigPersistFailurePreservesPendingOnce verifies F9: a failed
// ConfigSave must not cancel a pending run that was armed before the save.
func TestSaveConfigPersistFailurePreservesPendingOnce(t *testing.T) {
	f := newFakeHost()
	f.subs = []pluginsdk.SubscribeItem{{Name: "电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}}
	f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
		return &pluginsdk.DoubanMetadataResponse{ReleaseDate: testDate}, nil
	}
	p := newTestPlugin(f, testNow())
	p.onceDelay = 120 * time.Millisecond
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "onlyonce": true, "time": 9,
		"subtype": []string{"movie"}, "msgtype": "Plugin",
	}}); err != nil {
		t.Fatalf("首次 Init 返回错误: %v", err)
	}
	if len(f.savedConfigs()) != 1 {
		t.Fatalf("首次 Init 应成功持久化一次，实际 %d 次", len(f.savedConfigs()))
	}
	f.saveErr = errors.New("save failed")
	err := p.saveConfig(context.Background(), map[string]any{
		"enabled": false, "onlyonce": false, "time": 10,
	})
	if err == nil {
		t.Fatal("持久化失败应返回错误")
	}
	if got := p.currentConfig(); !got.Enabled || got.OnlyOnce || got.Time != 9 {
		t.Fatalf("保存失败不应修改旧配置: %#v", got)
	}
	if len(f.savedConfigs()) != 1 {
		t.Fatalf("保存失败不应写配置，实际 %d 次", len(f.savedConfigs()))
	}
	waitFor(t, func() bool { return len(f.sentMessages()) == 1 }, 2*time.Second)
	if f.listCallCount() != 1 {
		t.Fatalf("保存失败不应取消旧 pending 任务，实际列出订阅 %d 次", f.listCallCount())
	}
}

func TestSaveConfigInvalidHourClearsCron(t *testing.T) {
	f := newFakeHost()
	p := newTestPlugin(f, testNow())
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{}}); err != nil {
		t.Fatalf("Init 返回错误: %v", err)
	}
	if err := p.saveConfig(context.Background(), map[string]any{"enabled": true, "time": "24"}); err != nil {
		t.Fatalf("上游允许保存非法时间并延迟到调度时忽略，saveConfig 不应报错: %v", err)
	}
	enabled, _, crons := p.RuntimeStatus(context.Background())
	if !enabled || len(crons) != 0 {
		t.Fatalf("非法时间不应注册 cron: enabled=%v crons=%#v", enabled, crons)
	}
	state := p.stateMap()
	if state["hour_valid"] != false || state["cron"] != "" {
		t.Fatalf("非法时间诊断不正确: %#v", state)
	}
	if err := p.saveConfig(context.Background(), map[string]any{"time": "0"}); err != nil {
		t.Fatalf("保存午夜时间失败: %v", err)
	}
	_, _, crons = p.RuntimeStatus(context.Background())
	if len(crons) != 1 || crons[0].Expr != "0 0 * * *" {
		t.Fatalf("time=0 应注册午夜 cron: %#v", crons)
	}
}

func TestSaveConfigCancelsPreviousPendingOnceRun(t *testing.T) {
	f := newFakeHost()
	p := newTestPlugin(f, testNow())
	p.onceDelay = 150 * time.Millisecond
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{}}); err != nil {
		t.Fatalf("Init 返回错误: %v", err)
	}
	if err := p.saveConfig(context.Background(), map[string]any{"onlyonce": true, "time": "8"}); err != nil {
		t.Fatalf("首次保存失败: %v", err)
	}
	if err := p.saveConfig(context.Background(), map[string]any{"time": "10"}); err != nil {
		t.Fatalf("二次保存失败: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	if f.listCallCount() != 0 {
		t.Fatalf("后续保存应取消尚未执行的一次性任务（上游 stop_service），实际调用 %d 次", f.listCallCount())
	}
}

func TestInitAndStopCancelPendingOnceRun(t *testing.T) {
	t.Run("init", func(t *testing.T) {
		f := newFakeHost()
		p := newTestPlugin(f, testNow())
		p.onceDelay = 200 * time.Millisecond
		cfg := map[string]any{
			"enabled": true, "onlyonce": true, "time": 9,
			"subtype": []string{"movie"}, "msgtype": "Plugin",
		}
		if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: cfg}); err != nil {
			t.Fatalf("首次 Init 返回错误: %v", err)
		}
		// 真实配置变化（time 9 -> 10）仍按上游 init_plugin() 的 stop_service()
		// 语义取消尚未触发的 date 任务。
		if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{
			"enabled": true, "onlyonce": false, "time": 10,
			"subtype": []string{"movie"}, "msgtype": "Plugin",
		}}); err != nil {
			t.Fatalf("再次 Init 返回错误: %v", err)
		}
		time.Sleep(350 * time.Millisecond)
		if f.listCallCount() != 0 {
			t.Fatalf("再次 Init 应取消旧的 pending onlyonce，实际列出订阅 %d 次", f.listCallCount())
		}
	})

	t.Run("stop", func(t *testing.T) {
		f := newFakeHost()
		p := newTestPlugin(f, testNow())
		p.onceDelay = 200 * time.Millisecond
		if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{
			"enabled": true, "onlyonce": true, "time": 9,
			"subtype": []string{"movie"}, "msgtype": "Plugin",
		}}); err != nil {
			t.Fatalf("Init 返回错误: %v", err)
		}
		if err := p.Stop(context.Background()); err != nil {
			t.Fatalf("Stop 返回错误: %v", err)
		}
		time.Sleep(350 * time.Millisecond)
		if f.listCallCount() != 0 {
			t.Fatalf("Stop 应取消 pending onlyonce，实际列出订阅 %d 次", f.listCallCount())
		}
	})
}

// TestInitHostConvergenceKeepsPendingOnce covers the Neo host SavePluginConfig
// catch-up: Init(onlyonce=true) resets/persists onlyonce=false and arms the
// 3s run; the host then immediately calls Init once more with exactly the
// persisted config (only onlyonce true->false). That single convergence Init
// must preserve the armed run instead of cancelling it.
func TestInitHostConvergenceKeepsPendingOnce(t *testing.T) {
	f := newFakeHost()
	f.subs = []pluginsdk.SubscribeItem{{Name: "电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}}
	f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
		return &pluginsdk.DoubanMetadataResponse{ReleaseDate: testDate}, nil
	}
	p := newTestPlugin(f, testNow())
	p.onceDelay = 120 * time.Millisecond
	logs := capturePluginLogs(t)

	cfg := map[string]any{
		"enabled": true, "onlyonce": true, "time": 9,
		"subtype": []string{"movie"}, "msgtype": "Plugin",
	}
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: cfg}); err != nil {
		t.Fatalf("首次 Init 返回错误: %v", err)
	}
	saved := f.savedConfigs()
	if len(saved) != 1 {
		t.Fatalf("首次 Init 应持久化一次复位配置，实际 %d 次", len(saved))
	}

	// Host catch-up: only onlyonce true -> false, every other key identical.
	// Round-trip through JSON first: the real host returns the persisted config
	// with JSON-decoded shapes (e.g. numbers as float64, arrays as []any).
	raw, err := json.Marshal(saved[0])
	if err != nil {
		t.Fatalf("编码持久化配置失败: %v", err)
	}
	var persisted map[string]any
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatalf("解码持久化配置失败: %v", err)
	}
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: persisted}); err != nil {
		t.Fatalf("宿主收敛 Init 返回错误: %v", err)
	}
	if len(f.savedConfigs()) != 1 {
		t.Fatalf("收敛 Init 不应再次写配置，实际 %d 次", len(f.savedConfigs()))
	}
	waitFor(t, func() bool { return len(f.sentMessages()) == 1 }, 2*time.Second)
	if f.listCallCount() != 1 {
		t.Fatalf("收敛后待执行任务应只运行一次，实际列出订阅 %d 次", f.listCallCount())
	}
	if got := logs.countContaining("立即运行一次"); got != 1 {
		t.Fatalf("收敛 Init 不应重复记录“立即运行一次”，实际 %d 次: %#v", got, logs.entries())
	}
	if !logs.has("INFO", "检测到宿主配置收敛") {
		t.Fatalf("应收敛日志一次: %#v", logs.entries())
	}
}

// TestInitHostConvergenceThirdNoopCancels verifies the convergence exception is
// one-shot: a third identical no-op Init is a real re-init and cancels the
// still-pending run.
func TestInitHostConvergenceThirdNoopCancels(t *testing.T) {
	f := newFakeHost()
	f.subs = []pluginsdk.SubscribeItem{{Name: "电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}}
	f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
		return &pluginsdk.DoubanMetadataResponse{ReleaseDate: testDate}, nil
	}
	p := newTestPlugin(f, testNow())
	p.onceDelay = 180 * time.Millisecond
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "onlyonce": true, "time": 9,
		"subtype": []string{"movie"}, "msgtype": "Plugin",
	}}); err != nil {
		t.Fatalf("首次 Init 返回错误: %v", err)
	}
	saved := f.savedConfigs()
	if len(saved) != 1 {
		t.Fatalf("首次 Init 应持久化一次复位配置，实际 %d 次", len(saved))
	}
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: saved[0]}); err != nil {
		t.Fatalf("宿主收敛 Init 返回错误: %v", err)
	}
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: saved[0]}); err != nil {
		t.Fatalf("第三次 no-op Init 返回错误: %v", err)
	}
	time.Sleep(320 * time.Millisecond)
	if f.listCallCount() != 0 || len(f.sentMessages()) != 0 {
		t.Fatalf("第三次 no-op Init 应取消待执行任务: lists=%d sent=%d", f.listCallCount(), len(f.sentMessages()))
	}
}

// TestInitHostConvergenceStopCancels verifies Stop still clears an armed run
// even after the host convergence Init preserved it.
func TestInitHostConvergenceStopCancels(t *testing.T) {
	f := newFakeHost()
	f.subs = []pluginsdk.SubscribeItem{{Name: "电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}}
	f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
		return &pluginsdk.DoubanMetadataResponse{ReleaseDate: testDate}, nil
	}
	p := newTestPlugin(f, testNow())
	p.onceDelay = 180 * time.Millisecond
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "onlyonce": true, "time": 9,
		"subtype": []string{"movie"}, "msgtype": "Plugin",
	}}); err != nil {
		t.Fatalf("首次 Init 返回错误: %v", err)
	}
	saved := f.savedConfigs()
	if len(saved) != 1 {
		t.Fatalf("首次 Init 应持久化一次复位配置，实际 %d 次", len(saved))
	}
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: saved[0]}); err != nil {
		t.Fatalf("宿主收敛 Init 返回错误: %v", err)
	}
	if err := p.Stop(context.Background()); err != nil {
		t.Fatalf("Stop 返回错误: %v", err)
	}
	time.Sleep(320 * time.Millisecond)
	if f.listCallCount() != 0 || len(f.sentMessages()) != 0 {
		t.Fatalf("Stop 应取消收敛保留的待执行任务: lists=%d sent=%d", f.listCallCount(), len(f.sentMessages()))
	}
}

// TestInitNewOnlyOnceReplacesPending verifies a new onlyonce=true Init still
// replaces the older pending request and runs only the latest one.
func TestInitNewOnlyOnceReplacesPending(t *testing.T) {
	f := newFakeHost()
	f.subs = []pluginsdk.SubscribeItem{{Name: "电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}}
	f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
		return &pluginsdk.DoubanMetadataResponse{ReleaseDate: testDate}, nil
	}
	p := newTestPlugin(f, testNow())
	p.onceDelay = 140 * time.Millisecond
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "onlyonce": true, "time": 9,
		"subtype": []string{"movie"}, "msgtype": "Plugin",
	}}); err != nil {
		t.Fatalf("首次 Init 返回错误: %v", err)
	}
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "onlyonce": true, "time": 10,
		"subtype": []string{"movie"}, "msgtype": "Plugin",
	}}); err != nil {
		t.Fatalf("第二次 onlyonce Init 返回错误: %v", err)
	}
	waitFor(t, func() bool { return len(f.sentMessages()) == 1 }, 2*time.Second)
	time.Sleep(80 * time.Millisecond)
	if f.listCallCount() != 1 || len(f.sentMessages()) != 1 {
		t.Fatalf("新 onlyonce 请求应取消旧任务且只执行一次: lists=%d sent=%d", f.listCallCount(), len(f.sentMessages()))
	}
	saved := f.savedConfigs()
	if len(saved) != 2 {
		t.Fatalf("两次 Init 应各持久化一次配置，实际 %d 次", len(saved))
	}
	if saved[1]["time"] != 10 {
		t.Fatalf("最后一次持久化应使用新配置 time=10: %#v", saved[1])
	}
}

func TestOnCronDispatchAndEnabledGuard(t *testing.T) {
	now := testNow()
	newReadyPlugin := func(t *testing.T, cfg map[string]any) (*Plugin, *fakeHost) {
		t.Helper()
		f := newFakeHost()
		f.subs = []pluginsdk.SubscribeItem{{Name: "电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}}
		f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
			return &pluginsdk.DoubanMetadataResponse{ReleaseDate: testDate}, nil
		}
		p := newTestPlugin(f, now)
		if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: cfg}); err != nil {
			t.Fatalf("Init 返回错误: %v", err)
		}
		return p, f
	}

	p, f := newReadyPlugin(t, map[string]any{"enabled": true, "time": 9, "subtype": []string{"movie"}})
	if err := p.OnCron(context.Background(), jobDailyID); err != nil {
		t.Fatalf("OnCron(job id) 返回错误: %v", err)
	}
	if err := p.OnCron(context.Background(), "/run"); err != nil {
		t.Fatalf("OnCron(/run) 返回错误: %v", err)
	}
	if err := p.OnCron(context.Background(), "UnknownJob"); err != nil {
		t.Fatalf("未知 job 应忽略: %v", err)
	}
	if got := len(f.sentMessages()); got != 2 {
		t.Fatalf("两次已注册 job 应各执行一次，未知 job 忽略，实际发送 %d", got)
	}

	p2, f2 := newReadyPlugin(t, map[string]any{"enabled": false, "time": 9})
	if err := p2.OnCron(context.Background(), jobDailyID); err != nil {
		t.Fatalf("禁用状态 OnCron 返回错误: %v", err)
	}
	if len(f2.sentMessages()) != 0 || f2.listCallCount() != 0 {
		t.Fatal("禁用状态不应执行提醒")
	}

	p3, f3 := newReadyPlugin(t, map[string]any{"enabled": true, "time": "24"})
	if err := p3.OnCron(context.Background(), jobDailyID); err != nil {
		t.Fatalf("非法时间 OnCron 返回错误: %v", err)
	}
	if len(f3.sentMessages()) != 0 {
		t.Fatal("非法时间不应执行提醒")
	}
}

func TestHandleActionCompatibilityEndpoints(t *testing.T) {
	f := newFakeHost()
	p := newTestPlugin(f, testNow())
	p.onceDelay = 5 * time.Millisecond
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{}}); err != nil {
		t.Fatalf("Init 返回错误: %v", err)
	}
	decode := func(t *testing.T, resp *pluginsdk.ActionResponse) map[string]any {
		t.Helper()
		if resp == nil {
			t.Fatal("响应为空")
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("状态码不正确: %d", resp.StatusCode)
		}
		var out map[string]any
		if err := json.Unmarshal(resp.Body, &out); err != nil {
			t.Fatalf("响应不是 JSON: %v (%s)", err, resp.Body)
		}
		return out
	}
	out := decode(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/ping", Method: http.MethodGet}))
	if out["success"] != true {
		t.Fatalf("ping 失败: %#v", out)
	}
	out = decode(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/state", Method: http.MethodGet}))
	if out["success"] != true {
		t.Fatalf("state 失败: %#v", out)
	}
	data := out["data"].(map[string]any)
	if data["msgtype"] != "Subscribe" {
		t.Fatalf("state 默认配置不正确: %#v", data)
	}
	out = decode(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{
		Action: "/config", Method: http.MethodPost,
		Body: []byte(`{"enabled":true,"time":"6","subtype":["tv"],"msgtype":"Manual"}`),
	}))
	if out["success"] != true {
		t.Fatalf("config POST 失败: %#v", out)
	}
	_, _, crons := p.RuntimeStatus(context.Background())
	if len(crons) != 1 || crons[0].Expr != "0 6 * * *" {
		t.Fatalf("config POST 未更新 cron: %#v", crons)
	}
	out = decode(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/config", Method: http.MethodGet}))
	if out["success"] != true {
		t.Fatalf("config GET 失败: %#v", out)
	}
	out = decode(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/state", Method: http.MethodPost}))
	if out["success"] != false {
		t.Fatalf("错误方法应失败: %#v", out)
	}
	out = decode(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/nope", Method: http.MethodGet}))
	if out["success"] != false {
		t.Fatalf("未知动作应失败: %#v", out)
	}
	out = decode(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/run", Method: http.MethodPost}))
	if out["success"] != true {
		t.Fatalf("/run 应执行成功: %#v", out)
	}
}

func TestProxyEndpointsExposeStateAndSaveConfig(t *testing.T) {
	f := newFakeHost()
	p := newTestPlugin(f, testNow())
	p.onceDelay = 5 * time.Millisecond
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{}}); err != nil {
		t.Fatalf("Init 返回错误: %v", err)
	}
	do := func(method, path, body string) (*httptest.ResponseRecorder, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		rec := httptest.NewRecorder()
		p.ServeProxyHTTP(rec, req)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s %s 返回非 JSON: %v (%s)", method, path, err, rec.Body.String())
		}
		return rec, out
	}

	rec, out := do(http.MethodGet, "/state", "")
	if rec.Code != http.StatusOK || out["success"] != true {
		t.Fatalf("GET /state 失败: code=%d body=%v", rec.Code, out)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("Content-Type 不正确: %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control 应为 no-store: %q", cc)
	}
	data := out["data"].(map[string]any)
	if data["enabled"] != false || data["time"] != float64(9) || data["msgtype"] != "Subscribe" {
		t.Fatalf("默认 state 不正确: %#v", data)
	}

	rec, out = do(http.MethodPost, "/config", `{"enabled":true,"onlyonce":true,"time":"7","subtype":["tv"],"msgtype":"Agent"}`)
	if rec.Code != http.StatusOK || out["success"] != true {
		t.Fatalf("POST /config 失败: code=%d body=%v", rec.Code, out)
	}
	saved := f.savedConfigs()
	if len(saved) != 1 || saved[0]["onlyonce"] != false || saved[0]["enabled"] != true || saved[0]["msgtype"] != "Agent" {
		t.Fatalf("代理保存配置不正确: %#v", saved)
	}
	data = out["data"].(map[string]any)
	if data["onlyonce"] != false || data["enabled"] != true || data["cron"] != "0 7 * * *" {
		t.Fatalf("保存响应 state 不正确: %#v", data)
	}
	waitFor(t, func() bool { return f.listCallCount() >= 1 }, 2*time.Second)

	rec, out = do(http.MethodGet, "/config", "")
	cfg := out["data"].(map[string]any)
	if rec.Code != http.StatusOK || len(cfg) != 5 || cfg["msgtype"] != "Agent" {
		t.Fatalf("GET /config 应只返回五键配置: %#v", cfg)
	}

	rec, out = do(http.MethodPost, "/config", `{bad json`)
	if rec.Code != http.StatusBadRequest || out["success"] != false {
		t.Fatalf("非法 JSON 应返回 400: code=%d body=%v", rec.Code, out)
	}
	rec, out = do(http.MethodPost, "/state", "")
	if rec.Code != http.StatusNotFound || out["success"] != false {
		t.Fatalf("POST /state 应返回 404: code=%d body=%v", rec.Code, out)
	}
	rec, out = do(http.MethodGet, "/unknown", "")
	if rec.Code != http.StatusNotFound || out["success"] != false {
		t.Fatalf("未知路径应返回 404: code=%d body=%v", rec.Code, out)
	}
}

func TestManifestMatchesPackagedYAML(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("加载 manifest.yaml 失败: %v", err)
	}
	b := builtinManifest()
	if m.ID != b.ID || m.ID != pluginID {
		t.Fatalf("ID 不一致: yaml=%q builtin=%q", m.ID, b.ID)
	}
	if m.Name != pluginName || m.Version != pluginVersion || m.Binary != pluginBinary {
		t.Fatalf("名称/版本/二进制不一致: %+v", m)
	}
	if m.Runtime != pluginsdk.RuntimeBinary || m.MinCoreVersion != minCoreVersion {
		t.Fatalf("运行时/最低宿主不一致: %+v", m)
	}
	if minCoreVersion != "1.0.19-0" || m.MinCoreVersion != "1.0.19-0" || b.MinCoreVersion != "1.0.19-0" {
		t.Fatalf("应接入 v1.0.17 宿主能力并把 min_core_version 提到 1.0.17: builtin=%q yaml=%q", b.MinCoreVersion, m.MinCoreVersion)
	}
	if m.Order != pluginOrder || m.AuthLevel != pluginAuthLevel {
		t.Fatalf("排序/鉴权级别不一致: order=%d auth=%d", m.Order, m.AuthLevel)
	}
	if m.Icon != "icon.png" || m.Label != pluginLabel || m.Author != pluginAuthor || m.AuthorURL != authorURL {
		t.Fatalf("图标/标签/作者元数据不一致: %+v", m)
	}
	if m.Description != pluginDesc {
		t.Fatalf("描述不一致: %q", m.Description)
	}
	if m.UI.Mode != pluginsdk.RenderModeHybrid || m.UI.IframeEntry != "ui/index.html" || m.UI.MountProtocol != pluginsdk.MountProtocolIframe {
		t.Fatalf("hybrid UI 声明不正确: %+v", m.UI)
	}
	if !m.HTTPProxy.Enabled || m.HTTPProxy.MaxBodyMB != 4 || m.HTTPProxy.MaxConcurrency != 4 {
		t.Fatalf("http_proxy 声明不正确: %+v", m.HTTPProxy)
	}
	if m.Resources.MaxMemoryMB != 128 {
		t.Fatalf("resources 声明不正确: %+v", m.Resources)
	}
	if len(m.SidebarNav) != 0 || len(m.Events) != 0 || len(m.Hooks) != 0 {
		// 本插件只消费宿主身份转换能力；动态 MediaSource 转换由来源插件的
		// media.recognize_convert 钩子提供，因此不声明 hooks/events/sidebar_nav。
		t.Fatalf("不应声明 sidebar_nav/events/hooks: nav=%v events=%v hooks=%v", m.SidebarNav, m.Events, m.Hooks)
	}
	if len(m.CronJobs) != 1 || m.CronJobs[0].ID != jobDailyID || m.CronJobs[0].Expr != "0 9 * * *" || m.CronJobs[0].Action != jobDailyAction || m.CronJobs[0].Name != jobDailyName {
		t.Fatalf("manifest 默认 cron 不正确: %#v", m.CronJobs)
	}
	if !reflect.DeepEqual(m.CronJobs, b.CronJobs) {
		t.Fatalf("builtin 与 yaml cron 不一致: %#v vs %#v", b.CronJobs, m.CronJobs)
	}
	gotPerms := append([]string(nil), m.Permissions...)
	sort.Strings(gotPerms)
	wantPerms := []string{"config:read", "config:write", "metadata:read", "notify:send", "subscribe:read", "ui:esm"}
	if !reflect.DeepEqual(gotPerms, wantPerms) {
		t.Fatalf("权限声明应为最小集合 %v，实际 %v", wantPerms, m.Permissions)
	}
	if !reflect.DeepEqual(m.Permissions, b.Permissions) {
		t.Fatalf("builtin 与 yaml 权限不一致: %v vs %v", b.Permissions, m.Permissions)
	}
	if _, err := os.Stat("ui/index.html"); err != nil {
		t.Fatalf("缺少 ui/index.html: %v", err)
	}
	icon, err := os.ReadFile("icon.png")
	if err != nil {
		t.Fatalf("缺少 icon.png: %v", err)
	}
	if len(icon) < 8 || string(icon[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Fatal("icon.png 不是有效 PNG")
	}
	if p := NewPlugin(); p.Manifest().ID != pluginID || p.Manifest().Version != pluginVersion {
		t.Fatalf("Manifest() 未加载打包 yaml: %+v", p.Manifest())
	}
}

func TestUIMatchesUpstreamFormTreeAndBridgeConstraints(t *testing.T) {
	raw, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("读取 UI 失败: %v", err)
	}
	html := string(raw)
	extract := func(begin, end string) string {
		t.Helper()
		i := strings.Index(html, begin)
		if i < 0 {
			t.Fatalf("UI 缺少标记 %s", begin)
		}
		i += len(begin)
		j := strings.Index(html[i:], end)
		if j < 0 {
			t.Fatalf("UI 缺少结束标记 %s", end)
		}
		return strings.TrimSpace(html[i : i+j])
	}
	asObj := func(v any) map[string]any {
		t.Helper()
		obj, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("应为对象，实际 %T %#v", v, v)
		}
		return obj
	}
	asArr := func(v any) []any {
		t.Helper()
		arr, ok := v.([]any)
		if !ok {
			t.Fatalf("应为数组，实际 %T %#v", v, v)
		}
		return arr
	}

	var tree []any
	if err := json.Unmarshal([]byte(extract("/* UPSTREAM_FORM_TREE_BEGIN */", "/* UPSTREAM_FORM_TREE_END */")), &tree); err != nil {
		t.Fatalf("上游组件树不是合法 JSON: %v", err)
	}
	if len(tree) != 1 {
		t.Fatalf("get_form 应只返回 1 个根组件，实际 %d", len(tree))
	}
	form := asObj(tree[0])
	if form["component"] != "VForm" {
		t.Fatalf("根组件应为 VForm: %#v", form["component"])
	}
	rows := asArr(form["content"])
	if len(rows) != 3 {
		t.Fatalf("上游为 3 行，实际 %d", len(rows))
	}

	// 第一行：两个 md=4 的 VSwitch，第三列留空。
	row1 := asArr(asObj(rows[0])["content"])
	if len(row1) != 2 {
		t.Fatalf("第一行应有 2 列，实际 %d", len(row1))
	}
	wantSwitches := []string{"启用插件", "立即运行一次"}
	wantSwitchModels := []string{"enabled", "onlyonce"}
	for i, colAny := range row1 {
		col := asObj(colAny)
		props := asObj(col["props"])
		if col["component"] != "VCol" || props["cols"] != float64(12) || props["md"] != float64(4) {
			t.Fatalf("第一行第 %d 列比例不正确: %#v", i+1, props)
		}
		children := asArr(col["content"])
		if len(children) != 1 {
			t.Fatalf("第一行第 %d 列应只有 1 个组件", i+1)
		}
		sw := asObj(children[0])
		sp := asObj(sw["props"])
		if sw["component"] != "VSwitch" || sp["label"] != wantSwitches[i] || sp["model"] != wantSwitchModels[i] {
			t.Fatalf("第一行第 %d 个开关不正确: %#v", i+1, sw)
		}
	}

	// 第二行：时间 / 订阅类型 / 消息类型，均 md=4。
	row2 := asArr(asObj(rows[1])["content"])
	if len(row2) != 3 {
		t.Fatalf("第二行应有 3 列，实际 %d", len(row2))
	}
	col2 := make([]map[string]any, 3)
	for i := range row2 {
		col := asObj(row2[i])
		props := asObj(col["props"])
		if col["component"] != "VCol" || props["cols"] != float64(12) || props["md"] != float64(4) {
			t.Fatalf("第二行第 %d 列比例不正确: %#v", i+1, props)
		}
		children := asArr(col["content"])
		if len(children) != 1 {
			t.Fatalf("第二行第 %d 列应只有 1 个组件", i+1)
		}
		col2[i] = asObj(children[0])
	}
	timeField := col2[0]
	if timeField["component"] != "VTextField" {
		t.Fatalf("时间字段应为 VTextField: %#v", timeField["component"])
	}
	tp := asObj(timeField["props"])
	if tp["model"] != "time" || tp["label"] != "时间" || tp["placeholder"] != "默认9点" {
		t.Fatalf("时间字段与上游不一致: %#v", tp)
	}
	subtype := col2[1]
	if subtype["component"] != "VSelect" {
		t.Fatalf("订阅类型应为 VSelect: %#v", subtype["component"])
	}
	sp := asObj(subtype["props"])
	if sp["model"] != "subtype" || sp["label"] != "订阅类型" || sp["multiple"] != true || sp["chips"] != true {
		t.Fatalf("订阅类型字段属性不一致: %#v", sp)
	}
	wantSubtypeItems := []any{
		map[string]any{"title": "电影", "value": "movie"},
		map[string]any{"title": "电视剧", "value": "tv"},
	}
	if !reflect.DeepEqual(sp["items"], wantSubtypeItems) {
		t.Fatalf("订阅类型选项不一致: %#v", sp["items"])
	}
	msgtype := col2[2]
	if msgtype["component"] != "VSelect" {
		t.Fatalf("消息类型应为 VSelect: %#v", msgtype["component"])
	}
	mp := asObj(msgtype["props"])
	if mp["model"] != "msgtype" || mp["label"] != "消息类型" || mp["multiple"] != false || mp["chips"] != true {
		t.Fatalf("消息类型字段属性不一致: %#v", mp)
	}
	wantMsgItems := []any{
		map[string]any{"title": "资源下载", "value": "Download"},
		map[string]any{"title": "整理入库", "value": "Organize"},
		map[string]any{"title": "订阅", "value": "Subscribe"},
		map[string]any{"title": "站点", "value": "SiteMessage"},
		map[string]any{"title": "媒体服务器", "value": "MediaServer"},
		map[string]any{"title": "手动处理", "value": "Manual"},
		map[string]any{"title": "插件", "value": "Plugin"},
		map[string]any{"title": "智能体", "value": "Agent"},
		map[string]any{"title": "其它", "value": "Other"},
	}
	if !reflect.DeepEqual(mp["items"], wantMsgItems) {
		t.Fatalf("消息类型 9 项与 V3 MessageType 不一致: %#v", mp["items"])
	}

	// 第三行：通栏 VAlert。
	row3 := asArr(asObj(rows[2])["content"])
	if len(row3) != 1 {
		t.Fatalf("第三行应有 1 列，实际 %d", len(row3))
	}
	col3 := asObj(row3[0])
	if asObj(col3["props"])["cols"] != float64(12) {
		t.Fatalf("第三行应通栏 cols=12: %#v", col3["props"])
	}
	alert := asObj(asArr(col3["content"])[0])
	ap := asObj(alert["props"])
	if alert["component"] != "VAlert" || ap["type"] != "info" || ap["variant"] != "tonal" ||
		ap["text"] != "默认每天9点推送，消息类型为「订阅」（需在通知渠道开启「订阅」）；旧版默认的「插件」会自动迁移为「订阅」。若坚持「插件」：宿主「插件」分类默认继承「系统」= 仅管理员（Fail-Closed），不会广播给 MeowMsg 等插件转发，需在通知场景开关/渠道中显式设为全部并开启对应渠道。" {
		t.Fatalf("提示 Alert 与上游不一致: %#v", alert)
	}

	var defaults map[string]any
	if err := json.Unmarshal([]byte(extract("/* UPSTREAM_FORM_DEFAULTS_BEGIN */", "/* UPSTREAM_FORM_DEFAULTS_END */")), &defaults); err != nil {
		t.Fatalf("上游默认值不是合法 JSON: %v", err)
	}
	wantDefaults := map[string]any{
		"enabled": false, "onlyonce": false, "subtype": []any{"movie", "tv"},
		"msgtype": "Subscribe", "time": float64(9),
	}
	if !reflect.DeepEqual(defaults, wantDefaults) {
		t.Fatalf("上游默认值不一致:\n got=%#v\nwant=%#v", defaults, wantDefaults)
	}

	for _, marker := range []string{
		"<title>订阅提醒</title>",
		"col-md-4",
		"mp_bridge_nonce",
		"MessagePort",
		"pagehide",
		"type: 'unload'",
		"type: 'resize'",
		"getTheme",
		"mp-plugin-bridge",
		"version: bridgeProtocolVersion",
		"--mp-panel-available-height",
		`id="btn-save"`,
		`id="btn-cancel"`,
	} {
		if !strings.Contains(html, marker) {
			t.Fatalf("UI 缺少必要标记/能力: %s", marker)
		}
	}
	for _, forbidden := range []string{
		"window.confirm", "window.alert", "window.prompt", "localStorage", "sessionStorage",
		"confirm(", "alert(", "prompt(", "http://", "https://", "<script src", "<link ",
		`role="tab"`, `id="tab-`,
	} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("UI 不应包含: %s", forbidden)
		}
	}
}

func TestDefaultOnceDelayMatchesUpstreamThreeSeconds(t *testing.T) {
	if defaultOnceDelay != 3*time.Second {
		t.Fatalf("上游 onlyonce 延迟应为 3 秒，实际 %s", defaultOnceDelay)
	}
	p := NewPlugin()
	if p.onceDelay != 3*time.Second {
		t.Fatalf("NewPlugin 应使用 3 秒延迟，实际 %s", p.onceDelay)
	}
}

func TestSaveConfigWithoutHostFailsClosed(t *testing.T) {
	p := NewPlugin()
	p.now = fixedNow(testNow())
	p.loc = time.UTC
	p.onceDelay = 5 * time.Millisecond
	err := p.saveConfig(context.Background(), map[string]any{
		"enabled": true, "onlyonce": true, "time": 9,
	})
	if err == nil {
		t.Fatal("无宿主 saveConfig 无法持久化，应返回错误")
	}
	cfg := p.currentConfig()
	if cfg.OnlyOnce || cfg.Enabled || cfg.Time != defaultHour {
		t.Fatalf("无宿主保存失败不应修改当前配置: %#v", cfg)
	}
	if state := p.stateMap(); state["onlyonce"] != false || state["enabled"] != false {
		t.Fatalf("state 应保持原配置: %#v", state)
	}
}

// TestSaveConfigWithoutHostPreservesPendingOnce verifies the host=nil branch of
// saveConfig: it fails closed without changing the current config or cancelling
// an already-armed Init run.
func TestSaveConfigWithoutHostPreservesPendingOnce(t *testing.T) {
	f := newFakeHost()
	f.subs = []pluginsdk.SubscribeItem{{Name: "电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}}
	f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
		return &pluginsdk.DoubanMetadataResponse{ReleaseDate: testDate}, nil
	}
	p := newTestPlugin(f, testNow())
	p.onceDelay = 120 * time.Millisecond
	if _, err := p.initWithHost(context.Background(), f, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "onlyonce": true, "time": 9,
		"subtype": []string{"movie"}, "msgtype": "Plugin",
	}}); err != nil {
		t.Fatalf("首次 Init 返回错误: %v", err)
	}
	if len(f.savedConfigs()) != 1 {
		t.Fatalf("首次 Init 应成功持久化一次，实际 %d 次", len(f.savedConfigs()))
	}

	p.mu.Lock()
	p.host = nil
	p.mu.Unlock()

	err := p.saveConfig(context.Background(), map[string]any{"enabled": false, "time": 10})
	if err == nil {
		t.Fatal("无宿主 saveConfig 无法持久化，应返回错误")
	}
	if got := p.currentConfig(); !got.Enabled || got.Time != 9 {
		t.Fatalf("无宿主保存失败不应修改旧配置: %#v", got)
	}
	if len(f.savedConfigs()) != 1 {
		t.Fatalf("无宿主保存失败不应写配置，实际 %d 次", len(f.savedConfigs()))
	}

	// Restore the host before the armed run fires so the run can execute and
	// prove the failed save did not cancel it.
	p.mu.Lock()
	p.host = f
	p.mu.Unlock()
	waitFor(t, func() bool { return len(f.sentMessages()) == 1 }, 2*time.Second)
	if f.listCallCount() != 1 {
		t.Fatalf("无宿主保存失败不应取消旧 pending 任务，实际列出订阅 %d 次", f.listCallCount())
	}
}
