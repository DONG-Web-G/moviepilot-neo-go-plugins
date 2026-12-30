package main

import (
	"context"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func newReasonTestPlugin(t *testing.T, host *fakeHost) *Plugin {
	t.Helper()
	p := NewPlugin()
	p.loc = time.UTC
	p.now = func() time.Time { return time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC) }
	p.apiBaseOverride = "https://fengchao.test"
	p.manualDelay = time.Hour
	p.webhookSyncDelay = time.Hour
	p.signinJitterMax = 0
	p.infoJitterMax = 0
	t.Cleanup(func() { _ = p.Stop(context.Background()) })
	return p
}

// TestInitReasonConfigConvergenceSkipsIOAndKeepsPendingTask covers #563:
// after the user_save Init resets onlyonce and schedules the manual task, the
// host config_convergence Init must keep that task and must not perform KV
// reads/writes, capability probes or config saves.
func TestInitReasonConfigConvergenceSkipsIOAndKeepsPendingTask(t *testing.T) {
	host := newFakeHost()
	p := newReasonTestPlugin(t, host)
	ctx := context.Background()

	if _, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{
		Reason:      pluginsdk.InitReasonUserSave,
		CoreVersion: "1.0.17",
		Config:      cfgWith(map[string]any{"onlyonce": true}),
	}); err != nil {
		t.Fatalf("user_save Init 失败: %v", err)
	}
	firstDue, pending := p.nextRun(jobManualRun)
	if !pending {
		t.Fatal("user_save Init 应安排一次性签到任务")
	}
	saves := host.configSavesCopy()
	if len(saves) == 0 || saves[len(saves)-1]["onlyonce"] != false {
		t.Fatalf("首次 Init 应回写 onlyonce=false: %#v", saves)
	}
	latest := cloneJSONMap(saves[len(saves)-1])
	kvGets, kvWrites, capsCalls, configSaves := host.hostCallCounts()

	resp, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{
		Reason:      pluginsdk.InitReasonConfigConvergence,
		CoreVersion: "1.0.17",
		Config:      latest,
	})
	if err != nil {
		t.Fatalf("config_convergence Init 失败: %v", err)
	}
	if resp == nil || !resp.OK || resp.CronJobs == nil {
		t.Fatalf("收敛 Init 应返回可用响应与准确 Cron: %#v", resp)
	}
	kvGets2, kvWrites2, capsCalls2, configSaves2 := host.hostCallCounts()
	if kvGets2 != kvGets {
		t.Fatalf("config_convergence Init 不应读取 KV: before=%d after=%d", kvGets, kvGets2)
	}
	if kvWrites2 != kvWrites {
		t.Fatalf("config_convergence Init 不应 saveKV: before=%d after=%d", kvWrites, kvWrites2)
	}
	if capsCalls2 != capsCalls {
		t.Fatalf("config_convergence Init 不应探测宿主能力: before=%d after=%d", capsCalls, capsCalls2)
	}
	if configSaves2 != configSaves {
		t.Fatalf("config_convergence Init 不应 persistConfig: before=%d after=%d", configSaves, configSaves2)
	}
	secondDue, pending := p.nextRun(jobManualRun)
	if !pending {
		t.Fatal("config_convergence Init 不应取消已安排的一次性任务")
	}
	if !secondDue.Equal(firstDue) {
		t.Fatalf("config_convergence Init 不应重排一次性任务: first=%v second=%v", firstDue, secondDue)
	}
	if cur := p.currentConfig(); cur.OnlyOnce {
		t.Fatalf("收敛后内存 onlyonce 应保持 false: %+v", cur)
	}
}

// TestInitReasonConfigConvergenceAppliesConfigAndReturnsAccurateCron verifies
// that convergence applies the latest config even when it differs and returns
// the matching CronJobs without writing config or probing the host.
func TestInitReasonConfigConvergenceAppliesConfigAndReturnsAccurateCron(t *testing.T) {
	host := newFakeHost()
	p := newReasonTestPlugin(t, host)
	ctx := context.Background()

	if _, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{
		Reason:      pluginsdk.InitReasonStartup,
		CoreVersion: "1.0.17",
		Config:      cfgWith(nil),
	}); err != nil {
		t.Fatalf("基线 Init 失败: %v", err)
	}
	kvGets, kvWrites, capsCalls, configSaves := host.hostCallCounts()

	resp, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{
		Reason:      pluginsdk.InitReasonConfigConvergence,
		CoreVersion: "1.0.17",
		Config:      cfgWith(map[string]any{"enabled": false, "timed_update_enabled": false}),
	})
	if err != nil {
		t.Fatalf("config_convergence Init 失败: %v", err)
	}
	if resp.Enabled || resp.CronJobs == nil || len(resp.CronJobs) != 0 {
		t.Fatalf("禁用配置应返回 Enabled=false 与非 nil 空 CronJobs: %#v", resp)
	}
	kvGets2, kvWrites2, capsCalls2, configSaves2 := host.hostCallCounts()
	if kvGets2 != kvGets || kvWrites2 != kvWrites || capsCalls2 != capsCalls || configSaves2 != configSaves {
		t.Fatalf("收敛 Init 不应产生 IO/落盘: kvGets %d→%d, kvWrites %d→%d, caps %d→%d, saves %d→%d",
			kvGets, kvGets2, kvWrites, kvWrites2, capsCalls, capsCalls2, configSaves, configSaves2)
	}
	if enabled, nav, crons := p.RuntimeStatus(ctx); enabled || nav != nil || len(crons) != 0 {
		t.Fatalf("收敛后 RuntimeStatus 应反映禁用配置: enabled=%v nav=%v crons=%v", enabled, nav, crons)
	}
	if cur := p.currentConfig(); cur.Enabled || cur.TimedUpdateEnabled {
		t.Fatalf("收敛后内存配置应已应用: %+v", cur)
	}

	// 再次收敛启用到自定义时段：应返回准确 Cron 表达式。
	resp, err = p.initWithHost(ctx, host, pluginsdk.InitRequest{
		Reason:      pluginsdk.InitReasonConfigConvergence,
		CoreVersion: "1.0.17",
		Config:      cfgWith(map[string]any{"enabled": true, "cron": "15 9 * * *", "timed_update_enabled": false}),
	})
	if err != nil {
		t.Fatalf("第二次 config_convergence Init 失败: %v", err)
	}
	if !resp.Enabled || len(resp.CronJobs) != 1 || resp.CronJobs[0].ID != jobSigninCron || resp.CronJobs[0].Expr != "15 9 * * *" {
		t.Fatalf("收敛 Init 应返回准确 Cron: %#v", resp)
	}
}

// TestInitReasonConfigConvergenceDoesNotConsumeOnceFlags verifies convergence
// leaves one-shot flags unconsumed and schedules no one-shot tasks.
func TestInitReasonConfigConvergenceDoesNotConsumeOnceFlags(t *testing.T) {
	host := newFakeHost()
	p := newReasonTestPlugin(t, host)
	ctx := context.Background()
	if _, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{
		Reason:      pluginsdk.InitReasonStartup,
		CoreVersion: "1.0.17",
		Config:      cfgWith(nil),
	}); err != nil {
		t.Fatalf("基线 Init 失败: %v", err)
	}
	_, kvWrites, _, configSaves := host.hostCallCounts()

	resp, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{
		Reason:      pluginsdk.InitReasonConfigConvergence,
		CoreVersion: "1.0.17",
		Config: cfgWith(map[string]any{
			"onlyonce": true, "update_info_now": true,
			"force_refresh": true, "webhook_test_now": true,
		}),
	})
	if err != nil {
		t.Fatalf("config_convergence Init 失败: %v", err)
	}
	if resp == nil || !resp.OK {
		t.Fatalf("收敛 Init 应成功: %#v", resp)
	}
	for _, id := range []string{jobManualRun, jobForceRefresh, jobWebhookSync} {
		if _, pending := p.nextRun(id); pending {
			t.Fatalf("config_convergence Init 不应安排一次性任务 %s", id)
		}
	}
	_, kvWrites2, _, configSaves2 := host.hostCallCounts()
	if kvWrites2 != kvWrites || configSaves2 != configSaves {
		t.Fatalf("收敛 Init 不应消费并落盘一次性开关: kvWrites %d→%d configSaves %d→%d", kvWrites, kvWrites2, configSaves, configSaves2)
	}
	cur := p.currentConfig()
	if !cur.OnlyOnce || !cur.UpdateInfoNow || !cur.ForceRefresh || !cur.WebhookTestNow {
		t.Fatalf("一次性开关应保持未消费（等待后续真实 Init）: %+v", cur)
	}
}

// TestInitReasonUserSaveStillConsumesOneShot verifies explicit non-convergence
// reasons keep the old init_plugin semantics: one-shot flags run and persist
// the reset even when the host sends a reason.
func TestInitReasonUserSaveStillConsumesOneShot(t *testing.T) {
	host := newFakeHost()
	p := newReasonTestPlugin(t, host)
	ctx := context.Background()
	if _, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{
		Reason:      pluginsdk.InitReasonUserSave,
		CoreVersion: "1.0.17",
		Config:      cfgWith(map[string]any{"onlyonce": true}),
	}); err != nil {
		t.Fatalf("user_save Init 失败: %v", err)
	}
	if _, pending := p.nextRun(jobManualRun); !pending {
		t.Fatal("user_save Init 应消费 onlyonce 并安排一次性任务")
	}
	saves := host.configSavesCopy()
	if len(saves) == 0 || saves[len(saves)-1]["onlyonce"] != false {
		t.Fatalf("user_save Init 应回写 onlyonce=false: %#v", saves)
	}
	if cur := p.currentConfig(); cur.OnlyOnce {
		t.Fatalf("user_save Init 后内存 onlyonce 应复位: %+v", cur)
	}
}

// TestInitDoesNotWaitForLongActionLocks covers #569: Init only takes configMu
// (shared with config saves, not long actions). Holding the sign-in / push
// locks must not delay either a config_convergence or a user_save Init.
func TestInitDoesNotWaitForLongActionLocks(t *testing.T) {
	cases := []struct {
		name   string
		reason string
		config map[string]any
	}{
		{name: "config_convergence", reason: pluginsdk.InitReasonConfigConvergence, config: cfgWith(map[string]any{"enabled": true})},
		{name: "user_save", reason: pluginsdk.InitReasonUserSave, config: cfgWith(nil)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := newFakeHost()
			p := newReasonTestPlugin(t, host)
			ctx := context.Background()
			if _, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{
				Reason:      pluginsdk.InitReasonStartup,
				CoreVersion: "1.0.17",
				Config:      cfgWith(nil),
			}); err != nil {
				t.Fatalf("基线 Init 失败: %v", err)
			}

			// 模拟在途签到/推送长动作持有长动作锁。
			p.signinMu.Lock()
			p.pushMu.Lock()
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = p.initWithHost(ctx, host, pluginsdk.InitRequest{
					Reason:      tc.reason,
					CoreVersion: "1.0.17",
					Config:      tc.config,
				})
			}()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				p.signinMu.Unlock()
				p.pushMu.Unlock()
				t.Fatal("Init 不应等待签到/推送长动作锁（signinMu/pushMu）")
			}
			p.signinMu.Unlock()
			p.pushMu.Unlock()
		})
	}
}

// TestInitUnchangedConfigSkipsRedundantWrites covers the #569 "avoid
// unnecessary writes" audit: a second normal Init with identical config and
// unchanged instance/fingerprint must not repeat instance/fingerprint KVSet or
// ConfigSave.
func TestInitUnchangedConfigSkipsRedundantWrites(t *testing.T) {
	cases := []struct {
		name string
		cfg  map[string]any
	}{
		{name: "instance only", cfg: cfgWith(nil)},
		{name: "instance and api key", cfg: cfgWith(map[string]any{"api_key": testAPIKey})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := newFakeHost()
			p := newReasonTestPlugin(t, host)
			ctx := context.Background()
			if _, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{
				Reason:      pluginsdk.InitReasonStartup,
				CoreVersion: "1.0.17",
				Config:      tc.cfg,
			}); err != nil {
				t.Fatalf("首次 Init 失败: %v", err)
			}
			_, kvWrites, _, configSaves := host.hostCallCounts()
			if kvWrites == 0 {
				t.Fatal("首次 Init 应至少落盘实例标识（或指纹）")
			}
			instance := p.instanceID()

			if _, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{
				Reason:      pluginsdk.InitReasonUserSave,
				CoreVersion: "1.0.17",
				Config:      cfgWith(map[string]any{"api_key": tc.cfg["api_key"]}),
			}); err != nil {
				t.Fatalf("第二次 Init 失败: %v", err)
			}
			_, kvWrites2, _, configSaves2 := host.hostCallCounts()
			if kvWrites2 != kvWrites {
				t.Fatalf("配置/实例未变化时不应重复 saveKV: before=%d after=%d", kvWrites, kvWrites2)
			}
			if configSaves2 != configSaves {
				t.Fatalf("配置/实例未变化时不应重复 ConfigSave: before=%d after=%d", configSaves, configSaves2)
			}
			if got := p.instanceID(); got != instance {
				t.Fatalf("实例标识应保持不变: %q → %q", instance, got)
			}
		})
	}
}
