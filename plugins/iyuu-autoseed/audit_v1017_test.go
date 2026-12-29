package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// v1017WaitFor 轮询等待异步一次性任务开始，避免固定 sleep 造成偶发失败。
func v1017WaitFor(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal(msg)
}

func v1017MockConfigSaves(m *mockHostBridge) []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]map[string]any, 0, len(m.configSaves))
	for _, save := range m.configSaves {
		cp := make(map[string]any, len(save))
		for k, v := range save {
			cp[k] = v
		}
		out = append(out, cp)
	}
	return out
}

func v1017MockDownloaderCalls(m *mockHostBridge) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.downloadersCalls
}

// TestV1017InitOnlyOnceConsumedOnceAcrossHostConvergence 固化宿主 v1.0.17
// SavePluginConfigWithCondition 的行为：插件在 Init 内回写配置（onlyonce/clearcache→false）后，
// 宿主会补发一次收敛 Init（只带 onlyonce=false 的最新配置）。
// 本插件在 Init 内消费一次开关、立即持久化并启动异步运行；收敛 Init 不得再次消费、
// 不得重复 ConfigSave，也不得重复启动运行；后续真实配置变化同样不会重跑一次性任务。
func TestV1017InitOnlyOnceConsumedOnceAcrossHostConvergence(t *testing.T) {
	host, m := newMockHostClient(t)
	p := NewPlugin()
	firstConfig := map[string]any{
		"enabled": true, "token": "tk-oneshot", "clearcache": true, "onlyonce": true, "cron": "23 4 * * *",
	}
	if _, err := p.Init(context.Background(), host, pluginsdk.InitRequest{Config: firstConfig}); err != nil {
		t.Fatalf("first Init failed: %v", err)
	}
	saves := v1017MockConfigSaves(m)
	if len(saves) != 1 {
		t.Fatalf("expected exactly one ConfigSave from one-shot consumption, got %d", len(saves))
	}
	if saves[0]["onlyonce"] != false || saves[0]["clearcache"] != false {
		t.Fatalf("one-shot switches must be reset before persistence: %+v", saves[0])
	}
	if p.cfg.OnlyOnce || p.cfg.ClearCache {
		t.Fatalf("in-memory one-shot switches must be cleared: onlyonce=%v clearcache=%v", p.cfg.OnlyOnce, p.cfg.ClearCache)
	}
	v1017WaitFor(t, 3*time.Second, func() bool { return v1017MockDownloaderCalls(m) >= 1 }, "one-shot run did not start after Init")

	// 宿主收敛第二次 Init：配置为插件回写后的最新配置（onlyonce/clearcache 已为 false）。
	converged := saves[0]
	if _, err := p.Init(context.Background(), host, pluginsdk.InitRequest{Config: converged}); err != nil {
		t.Fatalf("convergence Init failed: %v", err)
	}
	time.Sleep(250 * time.Millisecond)
	if got := v1017MockDownloaderCalls(m); got != 1 {
		t.Fatalf("convergence Init must not start another run, downloaders calls=%d", got)
	}
	if got := len(v1017MockConfigSaves(m)); got != 1 {
		t.Fatalf("convergence Init must not persist config again, saves=%d", got)
	}

	// 真正的配置变化（cron 改变）仍不重复触发一次性运行。
	changed := make(map[string]any, len(converged))
	for k, v := range converged {
		changed[k] = v
	}
	changed["cron"] = "0 3 * * *"
	if _, err := p.Init(context.Background(), host, pluginsdk.InitRequest{Config: changed}); err != nil {
		t.Fatalf("changed-config Init failed: %v", err)
	}
	time.Sleep(250 * time.Millisecond)
	if got := v1017MockDownloaderCalls(m); got != 1 {
		t.Fatalf("config change must not re-run the one-shot task, downloaders calls=%d", got)
	}
	if p.cfg.Cron != "0 3 * * *" {
		t.Fatalf("changed cron not applied: %q", p.cfg.Cron)
	}
}

// TestV1017InitOnlyOnceConfigSaveFailureKeepsSwitchForRetry 验证一次性开关持久化失败时：
// 不消费开关、不启动运行，保留 onlyonce=true 供下一次 Init/手动运行重试；
// 宿主重试 Init 时只消费一次并只运行一次。
func TestV1017InitOnlyOnceConfigSaveFailureKeepsSwitchForRetry(t *testing.T) {
	host, m := newMockHostClient(t)
	m.mu.Lock()
	m.failConfigN = 1
	m.mu.Unlock()
	p := NewPlugin()
	cfg := map[string]any{"enabled": true, "token": "tk-retry", "onlyonce": true}
	if _, err := p.Init(context.Background(), host, pluginsdk.InitRequest{Config: cfg}); err != nil {
		t.Fatalf("Init should degrade to a retryable switch when ConfigSave fails, got %v", err)
	}
	if !p.cfg.OnlyOnce {
		t.Fatal("onlyonce must be restored when ConfigSave fails")
	}
	if got := v1017MockDownloaderCalls(m); got != 0 {
		t.Fatalf("one-shot run must not start when switch persistence fails, calls=%d", got)
	}
	if got := v1017MockConfigSaves(m); len(got) != 1 {
		t.Fatalf("expected one failed ConfigSave attempt, got %d", len(got))
	}

	// 宿主/用户重试：仍带 onlyonce=true，消费成功后异步运行。
	if _, err := p.Init(context.Background(), host, pluginsdk.InitRequest{Config: cfg}); err != nil {
		t.Fatalf("retry Init failed: %v", err)
	}
	saves := v1017MockConfigSaves(m)
	if len(saves) != 2 || saves[1]["onlyonce"] != false {
		t.Fatalf("retry Init must persist onlyonce=false, saves=%+v", saves)
	}
	v1017WaitFor(t, 3*time.Second, func() bool { return v1017MockDownloaderCalls(m) >= 1 }, "retry one-shot run did not start")
	if p.cfg.OnlyOnce {
		t.Fatal("onlyonce must be cleared after successful consumption")
	}
}

// TestV1017ManifestActionRoutesAndUIWaitBudgets 固化手动动作与 UI 等待预算：
// 宿主默认动作超时 60s，/run 由内置 10 分钟白名单覆盖；/recheck、/diag、/config、/clear
// 通过 manifest.action_routes 显式声明，且 iframe 客户端等待预算不小于声明/内部预算。
func TestV1017ManifestActionRoutesAndUIWaitBudgets(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("manifest invalid: %v", err)
	}
	want := map[string]int{
		"/recheck": 600,
		"/config":  180,
		"/clear":   120,
		"/diag":    180,
	}
	got := map[string]int{}
	for _, rt := range m.ActionRoutes {
		norm, perr := pluginsdk.ValidateActionRoutePrefix(rt.Prefix)
		if perr != nil {
			t.Fatalf("action_route prefix invalid: %+v: %v", rt, perr)
		}
		if rt.MinRole != "admin" {
			t.Fatalf("action_route must keep admin min_role: %+v", rt)
		}
		if rt.TimeoutSeconds < 1 || rt.TimeoutSeconds > pluginsdk.MaxActionRouteTimeoutSeconds {
			t.Fatalf("action_route timeout out of range: %+v", rt)
		}
		got[norm] = rt.TimeoutSeconds
	}
	for prefix, seconds := range want {
		if got[prefix] != seconds {
			t.Fatalf("action_route %s timeout=%d, want %d (all=%+v)", prefix, got[prefix], seconds, got)
		}
	}

	raw, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("read ui/index.html: %v", err)
	}
	html := string(raw)
	for _, marker := range []string{
		"api('/state', 'GET', undefined, 90000)",
		"api('/recheck', 'POST', {}, 600000)",
		"api('/config', 'POST', collectConfig(), 180000)",
		"api('/clear', 'POST', {}, 120000)",
		"api('/run', 'POST', {}, 600000)",
	} {
		if !strings.Contains(html, marker) {
			t.Fatalf("ui/index.html missing wait budget marker %q", marker)
		}
	}
}
