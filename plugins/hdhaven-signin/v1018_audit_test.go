package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// ==================== 宿主 main 94a9913 / 下一版本（#563/#569）审计回归 ====================

// TestV1018InitNeverWaitsForRunMu 直接占住 runMu（模拟在途长签到/刷新）验证：
// Init(convergence) 与 Init(user_save) 都不获取/等待 runMu，必须立即返回；
// 释放后 Init 仍能正常完成 KV 恢复路径。
func TestV1018InitNeverWaitsForRunMu(t *testing.T) {
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	fh := newFakeHost()
	p := NewPlugin()
	p.now = func() time.Time { return now }
	cfg := map[string]any{
		"enabled": true, "notify": false, "cookie": "hdh_session=abc", "server": DefaultServer,
		"onlyonce": false, "cron": "0 9 * * *", "retry_count": 0,
	}

	p.runMu.Lock()
	for _, reason := range []string{pluginsdk.InitReasonConfigConvergence, pluginsdk.InitReasonUserSave} {
		done := make(chan error, 1)
		start := time.Now()
		go func(reason string) {
			_, err := p.initWithHost(context.Background(), fh, pluginsdk.InitRequest{Config: cfg, Reason: reason})
			done <- err
		}(reason)
		select {
		case err := <-done:
			if err != nil {
				p.runMu.Unlock()
				t.Fatalf("Init(%s) failed while runMu held: %v", reason, err)
			}
			if elapsed := time.Since(start); elapsed > time.Second {
				p.runMu.Unlock()
				t.Fatalf("Init(%s) waited for runMu: elapsed=%v", reason, elapsed)
			}
		case <-time.After(2 * time.Second):
			p.runMu.Unlock()
			t.Fatalf("Init(%s) blocked on in-flight runMu", reason)
		}
	}
	p.runMu.Unlock()

	// 无在途动作时 Init 正常走 KV 恢复路径并返回启用态与 cron。
	resp, err := p.initWithHost(context.Background(), fh, pluginsdk.InitRequest{Config: cfg, Reason: pluginsdk.InitReasonStartup})
	if err != nil || resp == nil || !resp.OK || !resp.Enabled {
		t.Fatalf("startup Init after lock release failed: resp=%+v err=%v", resp, err)
	}
	if len(resp.CronJobs) != 2 || resp.CronJobs[0].ID != jobDailyID || resp.CronJobs[0].Expr != "0 9 * * *" {
		t.Fatalf("unexpected cron jobs: %+v", resp.CronJobs)
	}
}

// TestV1018AccountSwitchDuringLongSignInDropsOldResult 验证：
// 长签到持有 runMu 期间切换 Cookie，Init 不等待该锁并立即递增账号代际；
// 旧账号在途结果（奖励 99）被丢弃且不落库，新账号签到（奖励 5）正常入库。
func TestV1018AccountSwitchDuringLongSignInDropsOldResult(t *testing.T) {
	const (
		oldCookie = "hdh_session=old"
		newCookie = "hdh_session=new"
	)
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	fh := newFakeHost()
	checkinStart := make(chan struct{})
	releaseCh := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	defer release()

	var checkinCalls atomic.Int32
	var pathsMu sync.Mutex
	var paths []string
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		pathsMu.Lock()
		paths = append(paths, req.URL)
		pathsMu.Unlock()
		switch {
		case strings.HasSuffix(req.URL, "/api/account/checkin"):
			n := checkinCalls.Add(1)
			if n == 1 {
				// 旧账号长签到：阻塞直到测试显式放行，返回旧账号结果（奖励 99）。
				close(checkinStart)
				<-releaseCh
				return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"success":true,"earned":99,"points":123}`}, nil
			}
			return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"success":true,"earned":5,"points":12}`}, nil
		case strings.HasSuffix(req.URL, "/api/auth/me"):
			return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"success":true,"data":{"nickname":"new-user","points":12,"checkin_today":true}}`}, nil
		default:
			return &pluginsdk.NetFetchResponse{StatusCode: 404, Body: `{}`}, nil
		}
	}

	p := NewPlugin()
	p.now = func() time.Time { return now }
	if _, err := p.initWithHost(context.Background(), fh, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "notify": false, "cookie": oldCookie, "server": DefaultServer,
		"onlyonce": false, "cron": "0 9 * * *", "retry_count": 0,
	}, Reason: pluginsdk.InitReasonUserSave}); err != nil {
		t.Fatalf("初始 Init 失败: %v", err)
	}
	p.mu.RLock()
	genBefore := p.accountGen
	cookieBefore := p.cookieFP
	p.mu.RUnlock()

	oldDone := make(chan error, 1)
	go func() {
		_, err := p.runSignIn(context.Background(), "manual")
		oldDone <- err
	}()
	select {
	case <-checkinStart:
	case <-time.After(2 * time.Second):
		t.Fatal("旧账号签到未开始")
	}

	// 长签到持锁期间切换 Cookie：Init 不得等待 runMu，且必须立即校正账号代际/清理旧状态。
	start := time.Now()
	if _, err := p.initWithHost(context.Background(), fh, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "notify": false, "cookie": newCookie, "server": DefaultServer,
		"onlyonce": false, "cron": "0 9 * * *", "retry_count": 0,
	}, Reason: pluginsdk.InitReasonUserSave}); err != nil {
		t.Fatalf("账号切换 Init 失败: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("账号切换 Init 等待在途签到 runMu，耗时 %v", elapsed)
	}
	p.mu.RLock()
	genAfter := p.accountGen
	cookieAfter := p.cookieFP
	p.mu.RUnlock()
	if genAfter <= genBefore {
		t.Fatalf("账号切换应递增代际: before=%d after=%d", genBefore, genAfter)
	}
	if cookieAfter == cookieBefore || cookieAfter != cookieFingerprint(newCookie) {
		t.Fatalf("账号指纹未切换到新 Cookie: before=%q after=%q", cookieBefore, cookieAfter)
	}

	// 放行旧账号签到：结果必须被代际校验丢弃。
	release()
	select {
	case err := <-oldDone:
		if !errors.Is(err, errConfigChanged) {
			t.Fatalf("旧账号签到应返回 errConfigChanged，得到 %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("旧账号签到未在放行后结束")
	}
	p.mu.RLock()
	histLen, runsLen := len(p.history), len(p.runs)
	acc := p.account
	p.mu.RUnlock()
	if histLen != 0 || runsLen != 0 || acc.Configured || acc.Name != "" {
		t.Fatalf("旧账号结果不得写入内存: history=%d runs=%d account=%+v", histLen, runsLen, acc)
	}
	fh.mu.Lock()
	rawHist := append([]byte(nil), fh.kv[kvHistoryKey]...)
	fh.mu.Unlock()
	var kvHist []HistoryItem
	if len(rawHist) > 0 {
		if err := json.Unmarshal(rawHist, &kvHist); err != nil {
			t.Fatalf("解析 KV 历史失败: %v", err)
		}
	}
	if len(kvHist) != 0 {
		t.Fatalf("旧账号结果不得落库: %+v", kvHist)
	}
	if got := checkinCalls.Load(); got != 1 {
		t.Fatalf("旧账号阶段应只有一次签到请求，got=%d", got)
	}
	// 旧账号只发生 checkin 请求（被丢弃），不得发生 auth/me 刷新。
	pathsMu.Lock()
	gotPaths := append([]string(nil), paths...)
	pathsMu.Unlock()
	if len(gotPaths) != 1 || !strings.HasSuffix(gotPaths[0], "/api/account/checkin") {
		t.Fatalf("旧账号不应发生账号刷新请求: %v", gotPaths)
	}

	// 新账号签到正常落库（奖励 5），旧请求未污染新账号状态。
	if _, err := p.runSignIn(context.Background(), "manual"); err != nil {
		t.Fatalf("新账号签到失败: %v", err)
	}
	p.mu.RLock()
	histLen = len(p.history)
	reward := 0
	if histLen > 0 {
		reward = p.history[0].Reward
	}
	acc = p.account
	p.mu.RUnlock()
	if histLen != 1 || reward != 5 || acc.Name != "new-user" {
		t.Fatalf("新账号结果异常: history=%d reward=%d account=%+v", histLen, reward, acc)
	}
	if got := checkinCalls.Load(); got != 2 {
		t.Fatalf("应发生 2 次签到请求（旧+新），got=%d", got)
	}
}

// TestV1018ConvergenceInitSkipsOnlyOnceAndReturnsCron 验证 #563：
// - convergence Init 不消费 onlyonce、不 ConfigSave、不签到，但返回准确 Enabled/CronJobs；
// - user_save 按原语义消费 onlyonce 并只执行一次；
// - 后续收敛/保存（含修改 cron）不重复写回配置、不重复签到，cron 反映最新配置。
func TestV1018ConvergenceInitSkipsOnlyOnceAndReturnsCron(t *testing.T) {
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	ctx := context.Background()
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
	p.now = func() time.Time { return now }
	cfg := map[string]any{
		"enabled": true, "notify": false, "cookie": "hdh_session=abc", "server": DefaultServer,
		"onlyonce": true, "cron": "0 9 * * *", "retry_count": 0,
	}

	// 1) 仅收敛 Init：跳过 onlyonce 消费/ConfigSave/签到，但响应必须准确。
	resp, err := p.initWithHost(ctx, fh, pluginsdk.InitRequest{Config: cfg, Reason: pluginsdk.InitReasonConfigConvergence})
	if err != nil || resp == nil || !resp.OK || !resp.Enabled {
		t.Fatalf("convergence Init failed: resp=%+v err=%v", resp, err)
	}
	fh.mu.Lock()
	saveCount := fh.saveCount
	fh.mu.Unlock()
	if saveCount != 0 {
		t.Fatalf("convergence Init must not ConfigSave, got %d", saveCount)
	}
	if !p.currentConfig().OnlyOnce {
		t.Fatal("convergence Init must not consume onlyonce")
	}
	if len(resp.CronJobs) != 2 || resp.CronJobs[0].ID != jobDailyID || resp.CronJobs[0].Expr != "0 9 * * *" ||
		resp.CronJobs[0].Action != "/run" || resp.CronJobs[1].ID != jobRetryID || resp.CronJobs[1].Expr != retryCronExp {
		t.Fatalf("convergence Init cron mismatch: %+v", resp.CronJobs)
	}
	time.Sleep(200 * time.Millisecond)
	if got := fh.fetchCount(); got != 0 {
		t.Fatalf("convergence Init must not run sign-in, fetches=%d", got)
	}

	// 2) user_save：消费 onlyonce 并只执行一次签到。
	if _, err := p.initWithHost(ctx, fh, pluginsdk.InitRequest{Config: cfg, Reason: pluginsdk.InitReasonUserSave}); err != nil {
		t.Fatalf("user_save Init failed: %v", err)
	}
	fh.mu.Lock()
	saveCount = fh.saveCount
	saved := fh.savedConfig
	fh.mu.Unlock()
	if saveCount != 1 || saved == nil {
		t.Fatalf("user_save Init should ConfigSave once, saveCount=%d", saveCount)
	}
	if v, ok := saved["onlyonce"]; !ok || v != false {
		t.Fatalf("persisted onlyonce must be false, got %v", saved["onlyonce"])
	}
	waitForHistory(t, p, 1, 3*time.Second)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && fh.fetchCount() != 2 {
		time.Sleep(10 * time.Millisecond)
	}
	if got := fh.fetchCount(); got != 2 {
		t.Fatalf("onlyonce should run exactly one checkin+refresh, fetches=%d", got)
	}

	// 3) 收敛 Init 使用最新配置（修改 cron，onlyonce 已复位）：不写回配置、不重复签到，cron 准确。
	reduced := map[string]any{
		"enabled": true, "notify": false, "cookie": "hdh_session=abc", "server": DefaultServer,
		"onlyonce": false, "cron": "30 8 * * *", "retry_count": 0,
	}
	resp3, err := p.initWithHost(ctx, fh, pluginsdk.InitRequest{Config: reduced, Reason: pluginsdk.InitReasonConfigConvergence})
	if err != nil || resp3 == nil || !resp3.OK || !resp3.Enabled {
		t.Fatalf("second convergence Init failed: resp=%+v err=%v", resp3, err)
	}
	if len(resp3.CronJobs) != 2 || resp3.CronJobs[0].Expr != "30 8 * * *" {
		t.Fatalf("convergence Init must return accurate new cron: %+v", resp3.CronJobs)
	}
	time.Sleep(200 * time.Millisecond)
	fh.mu.Lock()
	saveCount = fh.saveCount
	fh.mu.Unlock()
	if saveCount != 1 || fh.fetchCount() != 2 {
		t.Fatalf("convergence Init after user_save must not resave/resign: saves=%d fetches=%d", saveCount, fh.fetchCount())
	}
	p.mu.RLock()
	histLen := len(p.history)
	p.mu.RUnlock()
	if histLen != 1 {
		t.Fatalf("convergence Init must not duplicate sign-in history: %d", histLen)
	}

	// 4) 已复位配置的再次 user_save：不重复保存、不重复签到。
	if _, err := p.initWithHost(ctx, fh, pluginsdk.InitRequest{Config: reduced, Reason: pluginsdk.InitReasonUserSave}); err != nil {
		t.Fatalf("second user_save Init failed: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	fh.mu.Lock()
	saveCount = fh.saveCount
	fh.mu.Unlock()
	if saveCount != 1 || fh.fetchCount() != 2 {
		t.Fatalf("no-op user_save must not resave/resign: saves=%d fetches=%d", saveCount, fh.fetchCount())
	}
}
