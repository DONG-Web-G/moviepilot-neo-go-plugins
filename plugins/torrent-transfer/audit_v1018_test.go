package main

import (
	"context"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func tt1018OneShotConfig() map[string]any {
	return map[string]any{
		"enabled": true, "onlyonce": true,
		"from_downloader": "src", "to_downloader": "dst",
		"from_type": "qbittorrent", "to_type": "transmission",
		"cron": "0 2 * * *",
	}
}

func tt1018CloneConfig(src map[string]any) map[string]any {
	cp := make(map[string]any, len(src))
	for k, v := range src {
		cp[k] = v
	}
	return cp
}

// TestV1018InitReasonMatrix 固化 #563（宿主 main 94a9913）：config_convergence 轮只应用最新配置并
// 计算运行态，跳过 onlyonce 消费/ConfigSave/异步启动；startup/user_save/reload 仍按原语义消费；
// 旧宿主 reason 为空时保留原有消费逻辑。
func TestV1018InitReasonMatrix(t *testing.T) {
	cases := []struct {
		name    string
		reason  string
		consume bool
	}{
		{"config_convergence", pluginsdk.InitReasonConfigConvergence, false},
		{"startup", pluginsdk.InitReasonStartup, true},
		{"user_save", pluginsdk.InitReasonUserSave, true},
		{"reload", pluginsdk.InitReasonReload, true},
		{"old_host_empty_reason", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host, m := newTTMockHost(t)
			p := NewPlugin()
			resp, err := p.Init(context.Background(), host, pluginsdk.InitRequest{Config: tt1018OneShotConfig(), Reason: tc.reason})
			if err != nil {
				t.Fatalf("Init failed: %v", err)
			}
			if resp == nil || !resp.OK || !resp.Enabled || len(resp.CronJobs) != 2 || len(resp.SidebarNav) == 0 {
				t.Fatalf("InitResponse must reflect applied config and dynamic cron jobs: %+v", resp)
			}
			saves := tt1017ConfigSaves(m)
			if tc.consume {
				if len(saves) != 1 {
					t.Fatalf("reason %q must consume onlyonce with exactly one ConfigSave, got %d", tc.reason, len(saves))
				}
				if saves[0]["onlyonce"] != false {
					t.Fatalf("onlyonce must be reset before persistence: %+v", saves[0])
				}
				if p.cfg.OnlyOnce {
					t.Fatal("in-memory onlyonce must be cleared after consumption")
				}
				tt1017WaitFor(t, 3*time.Second, func() bool { return tt1017ListCalls(m) >= 1 }, "one-shot run did not start")
				return
			}
			// config_convergence：只应用配置并计算运行态，不消费、不写回、不启动。
			if len(saves) != 0 {
				t.Fatalf("convergence Init must not ConfigSave, saves=%+v", saves)
			}
			if !p.cfg.OnlyOnce {
				t.Fatal("convergence Init must apply latest config without consuming onlyonce")
			}
			time.Sleep(200 * time.Millisecond)
			if got := tt1017ListCalls(m); got != 0 {
				t.Fatalf("convergence Init must not start a one-shot run, list calls=%d", got)
			}
		})
	}
}

// TestV1018InitUserSaveThenConvergenceRunsOnce 复刻宿主 main 的两阶段流程：user_save Init 消费
// onlyonce 并启动一次运行 → 宿主以回写后的配置补发 config_convergence Init（不得重复运行/写回）→
// 即使收敛轮携带过期的 onlyonce=true 也不得消费；之后真正的 user_save 才再次消费并运行一次。
func TestV1018InitUserSaveThenConvergenceRunsOnce(t *testing.T) {
	host, m := newTTMockHost(t)
	ctx := context.Background()
	p := NewPlugin()

	if _, err := p.Init(ctx, host, pluginsdk.InitRequest{Config: tt1018OneShotConfig(), Reason: pluginsdk.InitReasonUserSave}); err != nil {
		t.Fatalf("user_save Init failed: %v", err)
	}
	saves := tt1017ConfigSaves(m)
	if len(saves) != 1 {
		t.Fatalf("expected one ConfigSave from user_save consumption, got %d", len(saves))
	}
	tt1017WaitFor(t, 3*time.Second, func() bool { return tt1017ListCalls(m) >= 1 }, "one-shot run did not start")
	time.Sleep(150 * time.Millisecond)
	beforeCalls := tt1017ListCalls(m)

	converged := tt1018CloneConfig(saves[0])
	if _, err := p.Init(ctx, host, pluginsdk.InitRequest{Config: converged, Reason: pluginsdk.InitReasonConfigConvergence}); err != nil {
		t.Fatalf("convergence Init failed: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if got := len(tt1017ConfigSaves(m)); got != 1 {
		t.Fatalf("convergence Init must not persist config again, saves=%d", got)
	}
	if got := tt1017ListCalls(m); got != beforeCalls {
		t.Fatalf("convergence Init must not start another run, list calls %d -> %d", beforeCalls, got)
	}

	// 过期配置（onlyonce=true）在收敛轮抵达：仍不得消费，保持待处理。
	stale := tt1018CloneConfig(converged)
	stale["onlyonce"] = true
	if _, err := p.Init(ctx, host, pluginsdk.InitRequest{Config: stale, Reason: pluginsdk.InitReasonConfigConvergence}); err != nil {
		t.Fatalf("stale convergence Init failed: %v", err)
	}
	if !p.cfg.OnlyOnce {
		t.Fatal("convergence Init must not consume stale onlyonce")
	}
	time.Sleep(200 * time.Millisecond)
	if got := len(tt1017ConfigSaves(m)); got != 1 {
		t.Fatalf("stale convergence Init must not persist config, saves=%d", got)
	}
	if got := tt1017ListCalls(m); got != beforeCalls {
		t.Fatalf("stale convergence Init must not start a run, list calls=%d", got)
	}

	// 真正的 user_save 才消费并运行一次。
	if _, err := p.Init(ctx, host, pluginsdk.InitRequest{Config: stale, Reason: pluginsdk.InitReasonUserSave}); err != nil {
		t.Fatalf("later user_save Init failed: %v", err)
	}
	saves = tt1017ConfigSaves(m)
	if len(saves) != 2 || saves[1]["onlyonce"] != false {
		t.Fatalf("later user_save must persist onlyonce=false, saves=%+v", saves)
	}
	tt1017WaitFor(t, 3*time.Second, func() bool { return tt1017ListCalls(m) > beforeCalls }, "second one-shot run did not start")
}

// TestV1018InitDoesNotWaitForRunMu 固化 #569：Init 不获取 runMu，不等待在途转移/队列校验长任务；
// 一次性运行经 runOnceAsync 在后台排队获取 runMu，Init 仍可快速返回并返回准确的运行态。
func TestV1018InitDoesNotWaitForRunMu(t *testing.T) {
	host, m := newTTMockHost(t)
	p := NewPlugin()
	cfg := tt1018OneShotConfig()

	p.runMu.Lock()
	locked := true
	defer func() {
		if locked {
			p.runMu.Unlock()
		}
	}()

	type initResult struct {
		resp *pluginsdk.InitResponse
		err  error
	}
	done := make(chan initResult, 1)
	go func() {
		resp, err := p.Init(context.Background(), host, pluginsdk.InitRequest{Config: cfg, Reason: pluginsdk.InitReasonUserSave})
		done <- initResult{resp: resp, err: err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("Init failed while runMu held: %v", r.err)
		}
		if r.resp == nil || !r.resp.OK || !r.resp.Enabled || len(r.resp.CronJobs) != 2 {
			t.Fatalf("InitResponse must be accurate while runMu held: %+v", r.resp)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Init must not wait for runMu held by an in-flight long task")
	}
	if got := len(tt1017ConfigSaves(m)); got != 1 {
		t.Fatalf("onlyonce should still be persisted once, saves=%d", got)
	}
	time.Sleep(150 * time.Millisecond)
	if got := tt1017ListCalls(m); got != 0 {
		t.Fatalf("one-shot run must wait for runMu in background instead of running concurrently, list calls=%d", got)
	}
	if p.runMu.TryLock() {
		p.runMu.Unlock()
		t.Fatal("Init must not release runMu it does not own")
	}
	p.runMu.Unlock()
	locked = false

	tt1017WaitFor(t, 3*time.Second, func() bool { return tt1017ListCalls(m) >= 1 }, "one-shot run did not start after runMu released")

	// 在途转移持锁期间到达的收敛 Init 同样必须快速返回且不重复写回。
	p.runMu.Lock()
	locked = true
	done = make(chan initResult, 1)
	go func() {
		resp, err := p.Init(context.Background(), host, pluginsdk.InitRequest{Config: tt1018CloneConfig(cfg), Reason: pluginsdk.InitReasonConfigConvergence})
		done <- initResult{resp: resp, err: err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("convergence Init failed while runMu held: %v", r.err)
		}
		if r.resp == nil || !r.resp.OK || len(r.resp.CronJobs) != 2 {
			t.Fatalf("convergence InitResponse must be accurate: %+v", r.resp)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("convergence Init must not wait for runMu")
	}
	if got := len(tt1017ConfigSaves(m)); got != 1 {
		t.Fatalf("convergence Init must not ConfigSave, saves=%d", got)
	}
	p.runMu.Unlock()
	locked = false
}
