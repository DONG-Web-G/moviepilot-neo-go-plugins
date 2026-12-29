package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func tt1017WaitFor(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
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

func tt1017ConfigSaves(m *ttMockHost) []map[string]any {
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

func tt1017ListCalls(m *ttMockHost) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.listCnt
}

// TestV1017InitOnlyOnceConsumedOnceAcrossHostConvergence 固化宿主 v1.0.17
// SavePluginConfigWithCondition 的行为：插件在 Init 内复位并持久化 onlyonce=false 后，
// 宿主会补发一次收敛 Init（onlyonce=false、其余配置一致）。
// 本插件在 Init 内直接启动异步运行而非登记可被二次 Init 取消的定时任务；
// 收敛 Init 与后续真实配置变化都不得重复触发运行或重复持久化。
func TestV1017InitOnlyOnceConsumedOnceAcrossHostConvergence(t *testing.T) {
	host, m := newTTMockHost(t)
	p := NewPlugin()
	firstConfig := map[string]any{
		"enabled": true, "onlyonce": true,
		"from_downloader": "src", "to_downloader": "dst",
		"from_type": "qbittorrent", "to_type": "transmission",
		"cron": "0 2 * * *",
	}
	resp, err := p.Init(context.Background(), host, pluginsdk.InitRequest{Config: firstConfig})
	if err != nil {
		t.Fatalf("first Init failed: %v", err)
	}
	if resp == nil || len(resp.CronJobs) != 2 {
		t.Fatalf("Init must keep dynamic cron jobs: %+v", resp)
	}
	saves := tt1017ConfigSaves(m)
	if len(saves) != 1 {
		t.Fatalf("expected exactly one ConfigSave from one-shot consumption, got %d", len(saves))
	}
	if saves[0]["onlyonce"] != false {
		t.Fatalf("onlyonce must be reset before persistence: %+v", saves[0])
	}
	if p.cfg.OnlyOnce {
		t.Fatal("in-memory onlyonce must be cleared after consumption")
	}
	tt1017WaitFor(t, 3*time.Second, func() bool { return tt1017ListCalls(m) >= 1 }, "one-shot run did not start after Init")

	// 宿主收敛第二次 Init：配置为插件回写后的最新配置。
	converged := saves[0]
	if _, err := p.Init(context.Background(), host, pluginsdk.InitRequest{Config: converged}); err != nil {
		t.Fatalf("convergence Init failed: %v", err)
	}
	time.Sleep(250 * time.Millisecond)
	if got := tt1017ListCalls(m); got != 1 {
		t.Fatalf("convergence Init must not start another run, list calls=%d", got)
	}
	if got := len(tt1017ConfigSaves(m)); got != 1 {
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
	if got := tt1017ListCalls(m); got != 1 {
		t.Fatalf("config change must not re-run the one-shot task, list calls=%d", got)
	}
	if p.cfg.Cron != "0 3 * * *" {
		t.Fatalf("changed cron not applied: %q", p.cfg.Cron)
	}
}

// TestV1017InitOnlyOnceConfigSaveFailureRetries 验证 Init 内一次性开关持久化失败时：
// 返回错误（宿主可回滚/重试）并恢复内存 onlyonce=true，不启动运行；
// 重试 Init 成功后只消费一次并只运行一次。
func TestV1017InitOnlyOnceConfigSaveFailureRetries(t *testing.T) {
	host, m := newTTMockHost(t)
	m.mu.Lock()
	m.failConfigN = 1
	m.mu.Unlock()
	p := NewPlugin()
	cfg := map[string]any{
		"enabled": true, "onlyonce": true,
		"from_downloader": "src", "to_downloader": "dst",
		"from_type": "qbittorrent", "to_type": "transmission",
	}
	if _, err := p.Init(context.Background(), host, pluginsdk.InitRequest{Config: cfg}); err == nil {
		t.Fatal("Init must fail when the one-shot switch cannot be persisted")
	}
	if !p.cfg.OnlyOnce {
		t.Fatal("onlyonce must be restored when ConfigSave fails")
	}
	if got := tt1017ListCalls(m); got != 0 {
		t.Fatalf("one-shot run must not start when switch persistence fails, list calls=%d", got)
	}
	if got := len(tt1017ConfigSaves(m)); got != 0 {
		t.Fatalf("failed ConfigSave must not be recorded as persisted, got %d", got)
	}

	if _, err := p.Init(context.Background(), host, pluginsdk.InitRequest{Config: cfg}); err != nil {
		t.Fatalf("retry Init failed: %v", err)
	}
	saves := tt1017ConfigSaves(m)
	if len(saves) != 1 || saves[0]["onlyonce"] != false {
		t.Fatalf("retry Init must persist onlyonce=false once, saves=%+v", saves)
	}
	tt1017WaitFor(t, 3*time.Second, func() bool { return tt1017ListCalls(m) >= 1 }, "retry one-shot run did not start")
	if p.cfg.OnlyOnce {
		t.Fatal("onlyonce must be cleared after successful consumption")
	}
}

// TestV1017SaveConfigOnlyOnceAndRollback 验证 iframe/代理保存路径：
// onlyonce=true 时复位并持久化 false 后异步运行一次；ConfigSave 失败时回滚配置且不运行。
func TestV1017SaveConfigOnlyOnceAndRollback(t *testing.T) {
	host, m := newTTMockHost(t)
	p := NewPlugin()
	p.host = host
	body := map[string]any{
		"enabled": true, "onlyonce": true,
		"from_downloader": "src", "to_downloader": "dst",
		"from_type": "qbittorrent", "to_type": "transmission",
	}
	if err := p.saveConfig(context.Background(), body); err != nil {
		t.Fatalf("saveConfig failed: %v", err)
	}
	saves := tt1017ConfigSaves(m)
	if len(saves) != 1 || saves[0]["onlyonce"] != false {
		t.Fatalf("saveConfig must persist onlyonce=false once, saves=%+v", saves)
	}
	tt1017WaitFor(t, 3*time.Second, func() bool { return tt1017ListCalls(m) >= 1 }, "saveConfig one-shot run did not start")
	if p.cfg.OnlyOnce {
		t.Fatal("in-memory onlyonce must be cleared after save")
	}
	beforeFail := tt1017ListCalls(m)
	time.Sleep(150 * time.Millisecond)

	m.mu.Lock()
	m.failConfigN = 1
	m.mu.Unlock()
	body["onlyonce"] = true
	body["cron"] = "0 3 * * *"
	if err := p.saveConfig(context.Background(), body); err == nil {
		t.Fatal("saveConfig must fail when ConfigSave fails")
	}
	if p.cfg.Cron != "0 2 * * *" || p.cfg.OnlyOnce {
		t.Fatalf("failed saveConfig must roll back cfg: cron=%q onlyonce=%v", p.cfg.Cron, p.cfg.OnlyOnce)
	}
	time.Sleep(250 * time.Millisecond)
	if got := tt1017ListCalls(m); got != beforeFail {
		t.Fatalf("failed saveConfig must not start a run, list calls %d -> %d", beforeFail, got)
	}
}

// TestV1017ManifestActionRouteAndUIRecheckTimeout 固化 /recheck 的动作与 UI 预算：
// cron 校验每 2 分钟触发且宿主给 10 分钟预算；手动 /recheck 若未声明则被 60s 默认超时截断。
func TestV1017ManifestActionRouteAndUIRecheckTimeout(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("manifest invalid: %v", err)
	}
	found := false
	for _, rt := range m.ActionRoutes {
		norm, perr := pluginsdk.ValidateActionRoutePrefix(rt.Prefix)
		if perr != nil {
			t.Fatalf("action_route prefix invalid: %+v: %v", rt, perr)
		}
		if rt.MinRole != "admin" || rt.TimeoutSeconds < 1 || rt.TimeoutSeconds > pluginsdk.MaxActionRouteTimeoutSeconds {
			t.Fatalf("action_route invalid: %+v", rt)
		}
		if norm == "/recheck" {
			if rt.TimeoutSeconds != 600 {
				t.Fatalf("/recheck timeout=%d, want 600", rt.TimeoutSeconds)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("manifest missing /recheck action_route")
	}

	raw, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("read ui/index.html: %v", err)
	}
	html := string(raw)
	for _, marker := range []string{
		"api('/recheck', 'POST', {}, 600000)",
		"api('/run', 'POST', {}, 600000)",
	} {
		if !strings.Contains(html, marker) {
			t.Fatalf("ui/index.html missing wait budget marker %q", marker)
		}
	}
}
