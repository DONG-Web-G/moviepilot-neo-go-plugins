package main

import (
	"context"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// v1018OneShotConfig 是一次性开关测试共用的配置：启用且配置了 Token/Cron，使 Init 返回两条动态 cron。
func v1018OneShotConfig() map[string]any {
	return map[string]any{
		"enabled": true, "token": "tk-v1018", "cron": "23 4 * * *",
		"onlyonce": true, "clearcache": true,
	}
}

func v1018CloneConfig(src map[string]any) map[string]any {
	cp := make(map[string]any, len(src))
	for k, v := range src {
		cp[k] = v
	}
	return cp
}

// TestV1018InitReasonMatrix 固化 #563（宿主 main 94a9913）：config_convergence 轮只应用最新配置并
// 计算运行态，跳过一次性开关消费（不清缓存、不 ConfigSave、不启动运行）；startup/user_save/reload
// 仍按原语义消费；旧宿主 reason 为空时保留原有消费逻辑。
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
			host, m := newMockHostClient(t)
			ctx := context.Background()
			if err := host.KVSet(ctx, kvCacheKey, map[string]bool{"cached-hash": true}); err != nil {
				t.Fatalf("seed cache KV: %v", err)
			}
			if err := host.KVSet(ctx, kvRateKey, map[string][]int64{"1": []int64{time.Now().Unix()}}); err != nil {
				t.Fatalf("seed rate KV: %v", err)
			}
			p := NewPlugin()
			resp, err := p.Init(ctx, host, pluginsdk.InitRequest{Config: v1018OneShotConfig(), Reason: tc.reason})
			if err != nil {
				t.Fatalf("Init failed: %v", err)
			}
			if resp == nil || !resp.OK || !resp.Enabled || len(resp.CronJobs) != 2 || len(resp.SidebarNav) == 0 {
				t.Fatalf("InitResponse must reflect applied config and dynamic cron jobs: %+v", resp)
			}
			saves := v1017MockConfigSaves(m)
			if tc.consume {
				if len(saves) != 1 {
					t.Fatalf("reason %q must consume one-shot switches with exactly one ConfigSave, got %d", tc.reason, len(saves))
				}
				if saves[0]["onlyonce"] != false || saves[0]["clearcache"] != false {
					t.Fatalf("one-shot switches must be reset before persistence: %+v", saves[0])
				}
				if p.cfg.OnlyOnce || p.cfg.ClearCache {
					t.Fatalf("in-memory switches must be cleared: onlyonce=%v clearcache=%v", p.cfg.OnlyOnce, p.cfg.ClearCache)
				}
				v1017WaitFor(t, 3*time.Second, func() bool { return v1017MockDownloaderCalls(m) >= 1 }, "one-shot run did not start")
				var cache map[string]bool
				if found, gerr := host.KVGet(ctx, kvCacheKey, &cache); gerr != nil || !found || len(cache) != 0 {
					t.Fatalf("cache KV must be cleared after consumption: found=%v err=%v cache=%+v", found, gerr, cache)
				}
				return
			}
			// config_convergence：只应用配置并计算运行态，不消费、不写回、不启动。
			if len(saves) != 0 {
				t.Fatalf("convergence Init must not ConfigSave, saves=%+v", saves)
			}
			if !p.cfg.OnlyOnce || !p.cfg.ClearCache {
				t.Fatalf("convergence Init must apply latest config without consuming: onlyonce=%v clearcache=%v", p.cfg.OnlyOnce, p.cfg.ClearCache)
			}
			time.Sleep(200 * time.Millisecond)
			if got := v1017MockDownloaderCalls(m); got != 0 {
				t.Fatalf("convergence Init must not start a one-shot run, downloader calls=%d", got)
			}
			var cache map[string]bool
			if found, gerr := host.KVGet(ctx, kvCacheKey, &cache); gerr != nil || !found || !cache["cached-hash"] {
				t.Fatalf("convergence Init must not clear cache: found=%v err=%v cache=%+v", found, gerr, cache)
			}
			p.mu.RLock()
			doneLoaded := len(p.doneSet)
			p.mu.RUnlock()
			if doneLoaded != 1 {
				t.Fatalf("convergence Init must keep loaded cache, doneSet=%d", doneLoaded)
			}
		})
	}
}

// TestV1018InitUserSaveThenConvergenceRunsOnce 复刻宿主 main 的两阶段流程：
// user_save Init 消费 onlyonce/clearcache 并启动一次运行 → 宿主以回写后的配置补发
// config_convergence Init（不得重复运行/写回）→ 即使收敛轮携带过期的 onlyonce=true 也不得消费；
// 之后真正的 user_save 才再次消费并运行一次。
func TestV1018InitUserSaveThenConvergenceRunsOnce(t *testing.T) {
	host, m := newMockHostClient(t)
	ctx := context.Background()
	p := NewPlugin()

	if _, err := p.Init(ctx, host, pluginsdk.InitRequest{Config: v1018OneShotConfig(), Reason: pluginsdk.InitReasonUserSave}); err != nil {
		t.Fatalf("user_save Init failed: %v", err)
	}
	saves := v1017MockConfigSaves(m)
	if len(saves) != 1 {
		t.Fatalf("expected one ConfigSave from user_save consumption, got %d", len(saves))
	}
	v1017WaitFor(t, 3*time.Second, func() bool { return v1017MockDownloaderCalls(m) >= 1 }, "one-shot run did not start")
	// 等待运行越过入口 consumeOneShot 并尽快结束，避免与后续收敛轮交错。
	time.Sleep(150 * time.Millisecond)
	beforeCalls := v1017MockDownloaderCalls(m)

	converged := v1018CloneConfig(saves[0])
	if _, err := p.Init(ctx, host, pluginsdk.InitRequest{Config: converged, Reason: pluginsdk.InitReasonConfigConvergence}); err != nil {
		t.Fatalf("convergence Init failed: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if got := len(v1017MockConfigSaves(m)); got != 1 {
		t.Fatalf("convergence Init must not persist config again, saves=%d", got)
	}
	if got := v1017MockDownloaderCalls(m); got != beforeCalls {
		t.Fatalf("convergence Init must not start another run, downloader calls %d -> %d", beforeCalls, got)
	}

	// 过期配置（onlyonce=true）在收敛轮抵达：仍不得消费，保持待处理。
	stale := v1018CloneConfig(converged)
	stale["onlyonce"] = true
	stale["clearcache"] = true
	if _, err := p.Init(ctx, host, pluginsdk.InitRequest{Config: stale, Reason: pluginsdk.InitReasonConfigConvergence}); err != nil {
		t.Fatalf("stale convergence Init failed: %v", err)
	}
	if !p.cfg.OnlyOnce || !p.cfg.ClearCache {
		t.Fatalf("convergence Init must not consume stale switches: onlyonce=%v clearcache=%v", p.cfg.OnlyOnce, p.cfg.ClearCache)
	}
	time.Sleep(200 * time.Millisecond)
	if got := len(v1017MockConfigSaves(m)); got != 1 {
		t.Fatalf("stale convergence Init must not persist config, saves=%d", got)
	}
	if got := v1017MockDownloaderCalls(m); got != beforeCalls {
		t.Fatalf("stale convergence Init must not start a run, downloader calls=%d", got)
	}

	// 真正的 user_save 才消费并运行一次。
	if _, err := p.Init(ctx, host, pluginsdk.InitRequest{Config: stale, Reason: pluginsdk.InitReasonUserSave}); err != nil {
		t.Fatalf("later user_save Init failed: %v", err)
	}
	saves = v1017MockConfigSaves(m)
	if len(saves) != 2 || saves[1]["onlyonce"] != false || saves[1]["clearcache"] != false {
		t.Fatalf("later user_save must persist onlyonce/clearcache=false, saves=%+v", saves)
	}
	v1017WaitFor(t, 3*time.Second, func() bool { return v1017MockDownloaderCalls(m) > beforeCalls }, "second one-shot run did not start")
}

// TestV1018HotInitDoesNotReloadKVOverInFlightState 固化 #569 的“在途长动作基于独立快照运行”：
// 热更新 Init 与在途 runReseed 同进程到达时，不得用启动态 KV 旧快照覆盖内存中已推进但尚未
// flushCaches 的历史/缓存/统计；启动态 KV 每进程只在全部读取成功后加载一次，热更新 Init 也不因
// KV 瞬时读取失败而中断。
func TestV1018HotInitDoesNotReloadKVOverInFlightState(t *testing.T) {
	host, m := newMockHostClient(t)
	ctx := context.Background()
	if err := host.KVSet(ctx, kvHistoryKey, []HistoryItem{{Time: "2026-12-30 01:00:00", Site: "旧", Torrent: "old", Status: "旧记录"}}); err != nil {
		t.Fatalf("seed history KV: %v", err)
	}
	if err := host.KVSet(ctx, kvCacheKey, map[string]bool{"pre-hash": true}); err != nil {
		t.Fatalf("seed cache KV: %v", err)
	}
	baseCfg := map[string]any{"enabled": true, "token": "tk-kv", "cron": "23 4 * * *"}
	p := NewPlugin()
	if _, err := p.Init(ctx, host, pluginsdk.InitRequest{Config: v1018CloneConfig(baseCfg), Reason: pluginsdk.InitReasonStartup}); err != nil {
		t.Fatalf("startup Init failed: %v", err)
	}
	// 模拟在途 runReseed：只更新内存，结束时才 flushCaches。
	p.mu.Lock()
	p.history = append([]HistoryItem{{Time: "2026-12-30 02:00:00", Site: "新", Torrent: "new", Status: "在途记录"}}, p.history...)
	if p.doneSet == nil {
		p.doneSet = map[string]bool{}
	}
	p.doneSet["inflight-hash"] = true
	p.runStats = runStats{Total: 5, Success: 2}
	p.mu.Unlock()

	// KV 瞬时不可用：热更新 Init 不应重载 KV，也不应因此失败。
	m.mu.Lock()
	m.failKVGet = true
	m.mu.Unlock()
	changedCfg := v1018CloneConfig(baseCfg)
	changedCfg["cron"] = "0 3 * * *"
	if _, err := p.Init(ctx, host, pluginsdk.InitRequest{Config: changedCfg, Reason: pluginsdk.InitReasonUserSave}); err != nil {
		t.Fatalf("hot Init must not depend on KV reload: %v", err)
	}
	m.mu.Lock()
	m.failKVGet = false
	m.mu.Unlock()

	p.mu.RLock()
	hist := append([]HistoryItem(nil), p.history...)
	inflightDone := p.doneSet["inflight-hash"]
	preDone := p.doneSet["pre-hash"]
	stats := p.runStats
	cfg := p.cfg
	p.mu.RUnlock()
	if len(hist) != 2 || hist[0].Torrent != "new" || hist[1].Torrent != "old" {
		t.Fatalf("hot Init clobbered in-flight history: %+v", hist)
	}
	if !inflightDone || !preDone {
		t.Fatalf("hot Init clobbered in-flight cache: inflight=%v pre=%v", inflightDone, preDone)
	}
	if stats.Total != 5 || stats.Success != 2 {
		t.Fatalf("hot Init clobbered in-flight stats: %+v", stats)
	}
	if cfg.Cron != "0 3 * * *" {
		t.Fatalf("hot Init must still apply new config: cron=%q", cfg.Cron)
	}
}

// TestV1018InitRetriesStateKVLoadAfterTransientFailure 验证启动态 KV 加载失败时保持 kvLoaded=false，
// 下一次 Init 会重试加载；成功后不再重复重载。
func TestV1018InitRetriesStateKVLoadAfterTransientFailure(t *testing.T) {
	host, m := newMockHostClient(t)
	ctx := context.Background()
	if err := host.KVSet(ctx, kvHistoryKey, []HistoryItem{{Time: "2026-12-30 01:00:00", Site: "旧", Torrent: "old", Status: "旧记录"}}); err != nil {
		t.Fatalf("seed history KV: %v", err)
	}
	if err := host.KVSet(ctx, kvCacheKey, map[string]bool{"pre-hash": true}); err != nil {
		t.Fatalf("seed cache KV: %v", err)
	}
	cfg := map[string]any{"enabled": true, "token": "tk-kv-retry", "cron": "23 4 * * *"}
	m.mu.Lock()
	m.failKVGet = true
	m.mu.Unlock()
	p := NewPlugin()
	if _, err := p.Init(ctx, host, pluginsdk.InitRequest{Config: v1018CloneConfig(cfg), Reason: pluginsdk.InitReasonStartup}); err != nil {
		t.Fatalf("startup Init must degrade on KV read failure, got %v", err)
	}
	p.mu.RLock()
	loaded := p.kvLoaded
	histN := len(p.history)
	done := p.doneSet["pre-hash"]
	p.mu.RUnlock()
	if loaded || histN != 0 || done {
		t.Fatalf("transient KV failure must not mark KV loaded: loaded=%v history=%d cache=%v", loaded, histN, done)
	}

	m.mu.Lock()
	m.failKVGet = false
	m.mu.Unlock()
	if _, err := p.Init(ctx, host, pluginsdk.InitRequest{Config: v1018CloneConfig(cfg), Reason: pluginsdk.InitReasonReload}); err != nil {
		t.Fatalf("retry Init failed: %v", err)
	}
	p.mu.RLock()
	loaded = p.kvLoaded
	histN = len(p.history)
	done = p.doneSet["pre-hash"]
	p.mu.RUnlock()
	if !loaded || histN != 1 || !done {
		t.Fatalf("retry Init must load state KV: loaded=%v history=%d cache=%v", loaded, histN, done)
	}
}

// TestV1018InitDoesNotWaitForRunOrRecheckLocks 固化 #569：Init 不获取 runMu/recheckMu，不等待在途
// 辅种或校验任务；一次性运行在后台排队获取 runMu，Init 仍可快速返回并给出正确的运行态。
func TestV1018InitDoesNotWaitForRunOrRecheckLocks(t *testing.T) {
	t.Run("runMu held", func(t *testing.T) {
		host, m := newMockHostClient(t)
		p := NewPlugin()
		cfg := map[string]any{"enabled": true, "token": "tk-lock", "onlyonce": true, "cron": "23 4 * * *"}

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
		if got := len(v1017MockConfigSaves(m)); got != 1 {
			t.Fatalf("one-shot switches should still be persisted once, saves=%d", got)
		}
		time.Sleep(150 * time.Millisecond)
		if got := v1017MockDownloaderCalls(m); got != 0 {
			t.Fatalf("one-shot run must wait for runMu in background instead of running concurrently, calls=%d", got)
		}
		if p.runMu.TryLock() {
			p.runMu.Unlock()
			t.Fatal("Init must not release runMu it does not own")
		}
		p.runMu.Unlock()
		locked = false
		v1017WaitFor(t, 3*time.Second, func() bool { return v1017MockDownloaderCalls(m) >= 1 }, "one-shot run did not start after runMu released")
	})

	t.Run("recheckMu held", func(t *testing.T) {
		host, m := newMockHostClient(t)
		p := NewPlugin()
		cfg := map[string]any{"enabled": true, "token": "tk-recheck", "cron": "23 4 * * *"}

		p.recheckMu.Lock()
		locked := true
		defer func() {
			if locked {
				p.recheckMu.Unlock()
			}
		}()

		type initResult struct {
			resp *pluginsdk.InitResponse
			err  error
		}
		done := make(chan initResult, 1)
		go func() {
			resp, err := p.Init(context.Background(), host, pluginsdk.InitRequest{Config: cfg, Reason: pluginsdk.InitReasonConfigConvergence})
			done <- initResult{resp: resp, err: err}
		}()
		select {
		case r := <-done:
			if r.err != nil {
				t.Fatalf("Init failed while recheckMu held: %v", r.err)
			}
			if r.resp == nil || !r.resp.OK || len(r.resp.CronJobs) != 2 {
				t.Fatalf("InitResponse must be accurate while recheckMu held: %+v", r.resp)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Init must not wait for recheckMu held by an in-flight recheck task")
		}
		if got := len(v1017MockConfigSaves(m)); got != 0 {
			t.Fatalf("convergence Init must not ConfigSave, saves=%d", got)
		}
		if p.recheckMu.TryLock() {
			p.recheckMu.Unlock()
			t.Fatal("Init must not release recheckMu it does not own")
		}
		p.recheckMu.Unlock()
		locked = false
	})
}
