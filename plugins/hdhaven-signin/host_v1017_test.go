package main

import (
	"context"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// TestCronValidationMatchesHostVixieV1017 固化宿主 v1.0.17 / SDK ValidateCronExpr 的严格 Vixie 语义：
// 支持 jan..dec / sun..sat 名称、dow 0/7=周日、sat-sun 范围，拒绝超跨度步长与名称/数字混用。
func TestCronValidationMatchesHostVixieV1017(t *testing.T) {
	cases := []struct {
		expr  string
		valid bool
	}{
		// 原插件已支持的合法表达式
		{DefaultCron, true},
		{"*/15 * * * *", true},
		{"0 8-10 * * 1-5", true},
		{"0,30 0 1,15 * 0", true},
		{"5-55/10 0 * * 7", true},
		{"0 0 * * 0", true},
		{"0 8 * * 0-7", true},
		{"*/59 * * * *", true},
		{"0 */23 * * *", true},
		{"0 8 */30 * *", true},
		{"0 8 1 */11 *", true},
		{"0 8 * * */6", true},
		// 宿主 v1.0.17 新增接受的英文名称/范围（旧插件实现会误拒）
		{"0 8 * * mon-fri", true},
		{"0 8 * * MON-FRI", true},
		{"0 8 * * mon,wed,fri", true},
		{"0 8 * * sat-sun", true},
		{"0 8 * * fri-sun", true},
		{"0 8 * * mon-sun", true},
		{"0 8 * * mon/2", true},
		{"0 8 * * sun", true},
		{"0 8 1 jan *", true},
		{"0 8 1 jan-mar *", true},
		{"0 8 1 jan,mar,dec *", true},
		// 宿主拒绝、旧插件实现误接受的表达式
		{"*/60 * * * *", false},
		{"0 */24 * * *", false},
		{"0 8 */31 * *", false},
		{"0 8 1 */12 *", false},
		{"0 8 * * */7", false},
		{"1-5/9 * * * *", false},
		{"0-5/9 * * * *", false},
		{"0 8 * * mon-5", false},
		{"0 8 1 jan-5 *", false},
		{"0 8 * * 7/2", false},
		{"+1 * * * *", false},
		{"0 8 * * ?", false},
		{"30 8 * *", false},
		{"30 8 * * * *", false},
		{"60 8 * * *", false},
		{"30 24 * * *", false},
		{"30 8 0 * *", false},
		{"30 8 * 13 *", false},
		{"30 8 * * 8", false},
		{"*/0 8 * * *", false},
		{"30 8-1 * * *", false},
		{"30,,32 8 * * *", false},
		{"abc 8 * * *", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isValidCronExpr(tc.expr); got != tc.valid {
			t.Errorf("isValidCronExpr(%q) = %v, want %v", tc.expr, got, tc.valid)
		}
		// 与宿主 SDK 单一实现保持等价（插件不得再自行分叉语义）。
		if sdkValid := pluginsdk.ValidateCronExpr(tc.expr) == nil; sdkValid != tc.valid {
			t.Errorf("pluginsdk.ValidateCronExpr(%q) = %v, want %v", tc.expr, sdkValid, tc.valid)
		}
	}
	// 启动/热更新解析路径与保存路径同源：合法名称表达式保留，宿主会拒绝的表达式回退默认并告警。
	if cfg, warns := parseConfigMap(map[string]any{"cron": "0 8 * * mon-fri"}); cfg.Cron != "0 8 * * mon-fri" || len(warns) != 0 {
		t.Errorf("parseConfigMap 应保留宿主可接受的名称表达式: cron=%q warns=%v", cfg.Cron, warns)
	}
	if cfg, warns := parseConfigMap(map[string]any{"cron": "*/60 * * * *"}); cfg.Cron != DefaultCron || len(warns) == 0 {
		t.Errorf("parseConfigMap 应对宿主拒绝的超跨度步长回退默认并告警: cron=%q warns=%v", cfg.Cron, warns)
	}
}

// TestCronSaveRejectsHostIncompatibleExprs 验证保存路径对宿主会拒绝的表达式直接拒绝（不落盘）。
func TestCronSaveRejectsHostIncompatibleExprs(t *testing.T) {
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=abc", "cron": DefaultCron}, now)
	for _, expr := range []string{"*/60 * * * *", "0 8 * * mon-5", "0 8 * * 7/2", "+1 * * * *", "1-5/9 * * * *"} {
		if err := p.saveConfig(context.Background(), map[string]any{"cron": expr}); err == nil {
			t.Errorf("宿主无法解析的 Cron 应被拒绝: %q", expr)
		}
		if got := p.currentConfig().Cron; got != DefaultCron {
			t.Errorf("非法 Cron %q 保存失败后配置不应变更，实际=%q", expr, got)
		}
	}
	if fh.saveCount != 0 {
		t.Errorf("非法 Cron 不应触发宿主 ConfigSave，实际 %d 次", fh.saveCount)
	}
	for _, expr := range []string{"0 8 * * mon-fri", "0 8 1 jan *", "0 8 * * sat-sun", "0 8 * * 7"} {
		if err := p.saveConfig(context.Background(), map[string]any{"cron": expr}); err != nil {
			t.Errorf("宿主可解析的 Cron 不应被误拒: %q err=%v", expr, err)
		}
		if got := p.currentConfig().Cron; got != expr {
			t.Errorf("Cron 未生效: want=%q got=%q", expr, got)
		}
	}
}

// TestActionRoutesDeclareRecheckTimeout 验证 /recheck 显式声明 120s（admin），
// 且内置清单与 manifest.yaml 一致；/run、/refresh 继续沿用宿主内置 10m 兜底。
func TestActionRoutesDeclareRecheckTimeout(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil || m == nil {
		t.Fatalf("manifest.yaml 校验失败: %v", err)
	}
	if len(m.ActionRoutes) != 1 {
		t.Fatalf("action_routes = %+v, want 仅 /recheck 一条", m.ActionRoutes)
	}
	rt := m.ActionRoutes[0]
	if rt.Prefix != "/recheck" {
		t.Fatalf("action_routes[0].prefix = %q, want /recheck", rt.Prefix)
	}
	if rt.TimeoutSeconds != 120 {
		t.Errorf("timeout_seconds = %d, want 120", rt.TimeoutSeconds)
	}
	if rt.TimeoutSeconds <= 60 || rt.TimeoutSeconds > pluginsdk.MaxActionRouteTimeoutSeconds {
		t.Errorf("timeout_seconds=%d 应大于宿主默认 60s 且不超过 %d", rt.TimeoutSeconds, pluginsdk.MaxActionRouteTimeoutSeconds)
	}
	if rt.MinRole != "admin" {
		t.Errorf("min_role = %q, want admin（保持管理员动作语义）", rt.MinRole)
	}
	if _, err := pluginsdk.ValidateActionRoutePrefix(rt.Prefix); err != nil {
		t.Errorf("action_routes.prefix 非法: %v", err)
	}
	builtin := builtinManifest()
	if !reflect.DeepEqual(builtin.ActionRoutes, m.ActionRoutes) {
		t.Fatalf("内置 action_routes 与 manifest.yaml 不一致:\n builtin=%+v\n yaml=%+v", builtin.ActionRoutes, m.ActionRoutes)
	}
	// /run 与 /refresh 在宿主内置 10m 白名单中；显式声明会覆盖内置兜底，不应加入。
	for _, rt := range m.ActionRoutes {
		if rt.Prefix == "/run" || rt.Prefix == "/refresh" || rt.Prefix == "/test" {
			t.Fatalf("%s 已由宿主内置 10m 兜底，不应显式声明: %+v", rt.Prefix, rt)
		}
	}
	// iframe 的 /run 桥接等待需覆盖最坏约 70s 的后台执行时间（120s 留余量）。
	raw, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "api('/run', 'POST', {}, 120000)") {
		t.Errorf("ui/index.html 的 /run 桥接超时应为 120000ms")
	}
}

// TestOnlyOnceConvergenceInitNotBlockedBySignIn 复现 #563/#569：
// 首次 user_save Init 复位 onlyonce 并 ConfigSave 后，一次性签到立即在后台开始并持有 runMu
// （签到 + 账号刷新最坏可超过 30s）。宿主随后的收敛 Init（以及并发 user_save Init）不得获取/等待
// runMu，必须快速返回；重复 Init 不得重复签到，也不得取消已在途的签到。
func TestOnlyOnceConvergenceInitNotBlockedBySignIn(t *testing.T) {
	fh := newFakeHost()
	var (
		startOnce    sync.Once
		releaseOnce  sync.Once
		checkinStart = make(chan struct{})
		releaseCh    = make(chan struct{})
		pathMu       sync.Mutex
		paths        []string
	)
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	defer release()

	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		pathMu.Lock()
		paths = append(paths, req.URL)
		pathMu.Unlock()
		switch {
		case strings.HasSuffix(req.URL, "/api/account/checkin"):
			startOnce.Do(func() { close(checkinStart) })
			<-releaseCh
			return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"success":true,"earned":5,"points":12}`}, nil
		case strings.HasSuffix(req.URL, "/api/auth/me"):
			return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"success":true,"data":{"nickname":"tester","points":12,"checkin_today":true}}`}, nil
		default:
			return &pluginsdk.NetFetchResponse{StatusCode: 404, Body: `{}`}, nil
		}
	}

	p := NewPlugin()
	p.now = func() time.Time { return time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC) }
	firstCfg := map[string]any{
		"enabled": true, "notify": false, "use_proxy": true,
		"cookie": "hdh_session=abc", "server": DefaultServer,
		"onlyonce": true, "cron": "0 9 * * *", "retry_count": 0,
	}
	resp, err := p.initWithHost(context.Background(), fh, pluginsdk.InitRequest{Config: firstCfg, Reason: pluginsdk.InitReasonUserSave})
	if err != nil || resp == nil || !resp.OK {
		t.Fatalf("首次 Init 失败: resp=%+v err=%v", resp, err)
	}
	fh.mu.Lock()
	saved := fh.savedConfig
	saveCount := fh.saveCount
	fh.mu.Unlock()
	if saveCount != 1 || saved == nil {
		t.Fatalf("Init 应通过 ConfigSave 复位 onlyonce，saveCount=%d saved=%v", saveCount, saved)
	}
	if v, ok := saved["onlyonce"]; !ok || v != false {
		t.Fatalf("持久化配置 onlyonce 应复位为 false，实际 %v", saved["onlyonce"])
	}

	// #569：移除收敛闸门后，一次性签到应立即在后台开始并持有 runMu（被 releaseCh 阻塞）。
	select {
	case <-checkinStart:
	case <-time.After(2 * time.Second):
		t.Fatal("user_save 后一次性签到未开始")
	}

	// 模拟宿主收敛 Init：使用插件刚回写的配置（onlyonce=false）。不得等待在途签到持有的 runMu。
	start := time.Now()
	resp2, err2 := p.initWithHost(context.Background(), fh, pluginsdk.InitRequest{
		Config: saved, Reason: pluginsdk.InitReasonConfigConvergence,
	})
	elapsed := time.Since(start)
	if err2 != nil || resp2 == nil || !resp2.OK {
		t.Fatalf("收敛 Init 失败: resp=%+v err=%v", resp2, err2)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("收敛 Init 被一次性签到阻塞，耗时 %v", elapsed)
	}
	// 并发 user_save Init 同样不得等待在途签到持有的 runMu。
	start = time.Now()
	if _, err := p.initWithHost(context.Background(), fh, pluginsdk.InitRequest{
		Config: saved, Reason: pluginsdk.InitReasonUserSave,
	}); err != nil {
		t.Fatalf("并发 user_save Init 失败: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("user_save Init 等待在途签到 runMu，耗时 %v", elapsed)
	}
	// 重复 Init 不得重复安排签到，也不得取消在途签到。
	time.Sleep(150 * time.Millisecond)
	if got := fh.fetchCount(); got != 1 {
		t.Fatalf("重复 Init 不应产生额外签到请求，fetches=%d", got)
	}

	// 放行在途签到：它仍应完成并落库（未被并发 Init 取消）。
	release()
	waitForHistory(t, p, 1, 3*time.Second)

	// 完成后再次 no-op Init 不应重复签到。
	if _, err := p.initWithHost(context.Background(), fh, pluginsdk.InitRequest{
		Config: saved, Reason: pluginsdk.InitReasonConfigConvergence,
	}); err != nil {
		t.Fatalf("收敛 Init 失败: %v", err)
	}
	time.Sleep(120 * time.Millisecond)
	p.mu.RLock()
	historyCount := len(p.history)
	p.mu.RUnlock()
	if historyCount != 1 {
		t.Fatalf("重复 Init 不应再次签到，history=%d", historyCount)
	}
	pathMu.Lock()
	gotPaths := append([]string(nil), paths...)
	pathMu.Unlock()
	if len(gotPaths) != 2 || !strings.HasSuffix(gotPaths[0], "/api/account/checkin") || !strings.HasSuffix(gotPaths[1], "/api/auth/me") {
		t.Fatalf("一次性签到请求序列异常（期望 1 次签到 + 1 次账号刷新）: %v", gotPaths)
	}
}

// TestOnlyOnceRunsWithoutConvergenceGate 验证 #569 移除收敛闸门后：
// 宿主未重发收敛 Init（旧宿主空 reason/启动 Init）时一次性任务立即执行，不会永久挂起；
// 空 reason 仍按旧逻辑消费 onlyonce 并写回 false。
func TestOnlyOnceRunsWithoutConvergenceGate(t *testing.T) {
	fh := newFakeHost()
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		switch {
		case strings.HasSuffix(req.URL, "/api/account/checkin"):
			return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"success":true,"earned":5,"points":12}`}, nil
		case strings.HasSuffix(req.URL, "/api/auth/me"):
			return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"success":true,"data":{"nickname":"tester","points":12,"checkin_today":true}}`}, nil
		default:
			return &pluginsdk.NetFetchResponse{StatusCode: 404, Body: `{}`}, nil
		}
	}
	p := NewPlugin()
	p.now = func() time.Time { return time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC) }
	_, err := p.initWithHost(context.Background(), fh, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "notify": false, "cookie": "hdh_session=abc", "server": DefaultServer,
		"onlyonce": true, "cron": "0 9 * * *", "retry_count": 0,
	}})
	if err != nil {
		t.Fatalf("Init 失败: %v", err)
	}
	waitForHistory(t, p, 1, 2*time.Second)
	if got := fh.fetchCount(); got != 2 {
		t.Fatalf("fetch 次数 = %d, want 2（签到 + 账号刷新）", got)
	}
	fh.mu.Lock()
	saveCount := fh.saveCount
	saved := fh.savedConfig
	fh.mu.Unlock()
	if saveCount != 1 || saved == nil {
		t.Fatalf("旧宿主空 reason 仍应消费 onlyonce 并 ConfigSave: saveCount=%d", saveCount)
	}
	if v, ok := saved["onlyonce"]; !ok || v != false {
		t.Fatalf("持久化 onlyonce 应复位为 false，实际 %v", saved["onlyonce"])
	}
	p.mu.RLock()
	onlyOnce := p.cfg.OnlyOnce
	p.mu.RUnlock()
	if onlyOnce {
		t.Fatal("旧宿主空 reason 消费后内存 onlyonce 应复位为 false")
	}
}

func waitForHistory(t *testing.T, p *Plugin, want int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		p.mu.RLock()
		n := len(p.history)
		p.mu.RUnlock()
		if n >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待 history=%d 超时，实际 %d", want, n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
