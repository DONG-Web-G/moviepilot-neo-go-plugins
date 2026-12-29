package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestBuiltinManifestMatchesYAML(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil || m == nil {
		t.Fatalf("load manifest failed: %v", err)
	}
	b := builtinManifest()
	if b.ID != m.ID || b.Version != m.Version || b.Description != m.Description {
		t.Errorf("内置清单与 manifest.yaml 基础字段不一致:\n builtin=%+v\n yaml=%+v", b, m)
	}
	if b.UI.Mode != m.UI.Mode || b.UI.IframeEntry != m.UI.IframeEntry || b.UI.MountProtocol != m.UI.MountProtocol {
		t.Errorf("UI 声明不一致: builtin=%+v yaml=%+v", b.UI, m.UI)
	}
	if b.HTTPProxy.Enabled != m.HTTPProxy.Enabled || b.HTTPProxy.MaxBodyMB != m.HTTPProxy.MaxBodyMB || b.HTTPProxy.MaxConcurrency != m.HTTPProxy.MaxConcurrency {
		t.Errorf("HTTPProxy 声明不一致: builtin=%+v yaml=%+v", b.HTTPProxy, m.HTTPProxy)
	}
	if len(b.SidebarNav) != len(m.SidebarNav) {
		t.Fatalf("侧栏导航数量不一致: builtin=%+v yaml=%+v", b.SidebarNav, m.SidebarNav)
	}
	for i := range b.SidebarNav {
		if b.SidebarNav[i] != m.SidebarNav[i] {
			t.Errorf("侧栏导航项不一致: builtin=%+v yaml=%+v", b.SidebarNav[i], m.SidebarNav[i])
		}
	}
	if len(b.CronJobs) != len(m.CronJobs) {
		t.Fatalf("定时任务数量不一致: builtin=%+v yaml=%+v", b.CronJobs, m.CronJobs)
	}
	for i := range b.CronJobs {
		if b.CronJobs[i] != m.CronJobs[i] {
			t.Errorf("定时任务项不一致: builtin=%+v yaml=%+v", b.CronJobs[i], m.CronJobs[i])
		}
	}
	if len(b.ActionRoutes) != len(m.ActionRoutes) {
		t.Fatalf("动作路由数量不一致: builtin=%+v yaml=%+v", b.ActionRoutes, m.ActionRoutes)
	}
	for i := range b.ActionRoutes {
		if b.ActionRoutes[i] != m.ActionRoutes[i] {
			t.Errorf("动作路由项不一致: builtin=%+v yaml=%+v", b.ActionRoutes[i], m.ActionRoutes[i])
		}
	}
	bset := map[string]bool{}
	for _, p := range b.Permissions {
		bset[p] = true
	}
	for _, p := range m.Permissions {
		if !bset[p] {
			t.Errorf("内置清单缺少权限 %q", p)
		}
	}
	if len(b.Permissions) != len(m.Permissions) {
		t.Errorf("权限数量不一致: builtin=%v yaml=%v", b.Permissions, m.Permissions)
	}
}

func TestDropStaleRetryRetainsCrossMidnightAndClearsExpired(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=abc"}, now)

	// 前一日 23:30 失败、间隔 2 小时的重试在次日 09:00 仍应保留（未超过计划时间 24h）。
	p.mu.Lock()
	p.retry = RetryState{Pending: true, Day: "2026-12-27", Attempts: 1, NextRetryAt: now.Add(-time.Hour).Unix()}
	p.mu.Unlock()
	p.dropStaleRetry(context.Background())
	p.mu.RLock()
	r := p.retry
	p.mu.RUnlock()
	if !r.Pending {
		t.Fatalf("跨午夜的待重试任务不应被清理: %+v", r)
	}

	// 超过计划时间 24 小时视为过期，清理并持久化。
	p.mu.Lock()
	p.retry = RetryState{Pending: true, Day: "2026-12-26", Attempts: 1, NextRetryAt: now.Add(-48 * time.Hour).Unix()}
	p.mu.Unlock()
	p.dropStaleRetry(context.Background())

	p.mu.RLock()
	r = p.retry
	p.mu.RUnlock()
	if r.Pending {
		t.Errorf("过期重试状态应被清理: %+v", r)
	}
	raw, ok := fh.kv[kvRetryKey]
	if !ok {
		t.Fatalf("清理后应持久化重试状态")
	}
	var got RetryState
	if err := json.Unmarshal(raw, &got); err != nil || got.Pending {
		t.Errorf("持久化重试状态未清理: raw=%s err=%v", string(raw), err)
	}
}

func TestCheckRetrySkipsEmptyCookieAndExpiredRetry(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)

	// 未配置 Cookie：不应写失败记录，直接清理待重试任务
	p, _ := newTestPlugin(t, map[string]any{"enabled": true}, now)
	p.mu.Lock()
	p.retry = RetryState{Pending: true, Day: "2026-12-28", Attempts: 1, NextRetryAt: now.Add(-time.Minute).Unix()}
	p.mu.Unlock()
	msg, err := p.checkRetry(context.Background(), true)
	if err != nil {
		t.Fatalf("未配置 Cookie 时不应返回错误: %v", err)
	}
	if !strings.Contains(msg, "取消") {
		t.Errorf("应提示取消待重试任务，实际: %q", msg)
	}
	p.mu.RLock()
	r := p.retry
	hn, rn := len(p.history), len(p.runs)
	p.mu.RUnlock()
	if r.Pending || hn != 0 || rn != 0 {
		t.Errorf("未配置 Cookie 时不应产生记录: retry=%+v history=%d runs=%d", r, hn, rn)
	}

	// 超过计划时间 24 小时的旧任务：自动清理
	p2, _ := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=abc"}, now)
	p2.mu.Lock()
	p2.retry = RetryState{Pending: true, Day: "2026-12-26", Attempts: 1, NextRetryAt: now.Add(-48 * time.Hour).Unix()}
	p2.mu.Unlock()
	msg2, err := p2.checkRetry(context.Background(), true)
	if err != nil || !strings.Contains(msg2, "没有待重试") {
		t.Errorf("过期任务应视为无待重试: msg=%q err=%v", msg2, err)
	}
	p2.mu.RLock()
	pending2 := p2.retry.Pending
	p2.mu.RUnlock()
	if pending2 {
		t.Errorf("过期任务应被清理")
	}
}

func TestHTMLChallengeClassifiedAsCloudflare(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=abc"}, now)
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{
			StatusCode: 200, ContentType: "text/html",
			Body: `<!DOCTYPE html><html><head><title>Just a moment...</title></head><body>cloudflare</body></html>`,
		}, nil
	}
	if _, aerr := p.checkin(context.Background(), p.currentConfig(), "normal"); aerr == nil || aerr.Kind != errKindCloudflare || !strings.Contains(aerr.Msg, "网页校验页") {
		t.Errorf("200 HTML 应识别为网页校验页错误: %+v", aerr)
	}
	if _, aerr := p.getAccount(context.Background(), p.currentConfig()); aerr == nil || aerr.Kind != errKindCloudflare || !strings.Contains(aerr.Msg, "网页校验页") {
		t.Errorf("账号接口 200 HTML 应识别为网页校验页错误: %+v", aerr)
	}

	// 正常 JSON 空体仍走原逻辑
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: "null"}, nil
	}
	if _, aerr := p.getAccount(context.Background(), p.currentConfig()); aerr == nil || aerr.Kind != errKindBadResponse {
		t.Errorf("null JSON 应返回明确错误: %+v", aerr)
	}
}

// blockingKVHost 用于验证 flush 与 clearHistory 的持久化串行化。
type blockingKVHost struct {
	*fakeHost
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingKVHost) KVSet(ctx context.Context, key string, value any) error {
	if key == kvHistoryKey {
		b.once.Do(func() { close(b.started) })
		<-b.release
	}
	return b.fakeHost.KVSet(ctx, key, value)
}

func TestClearHistoryNotOverwrittenByInflightFlush(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{"enabled": false}, now)
	bh := &blockingKVHost{
		fakeHost: fh,
		started:  make(chan struct{}),
		release:  make(chan struct{}),
	}
	p.mu.Lock()
	p.host = bh
	p.history = []HistoryItem{{Date: "2026-12-28 08:30:00", Day: "2026-12-28", Status: "普通签到成功", Mode: "normal", Trigger: "manual"}}
	p.mu.Unlock()

	flushDone := make(chan struct{})
	go func() {
		p.flush(context.Background())
		close(flushDone)
	}()
	select {
	case <-bh.started:
	case <-time.After(2 * time.Second):
		t.Fatal("flush 未进入 KVSet")
	}

	clearDone := make(chan struct{})
	go func() {
		_ = p.clearHistory(context.Background())
		close(clearDone)
	}()
	select {
	case <-clearDone:
		t.Fatal("clearHistory 应在进行中的 flush 完成前等待 ioMu")
	case <-time.After(120 * time.Millisecond):
	}

	close(bh.release)
	select {
	case <-flushDone:
	case <-time.After(2 * time.Second):
		t.Fatal("flush 未结束")
	}
	select {
	case <-clearDone:
	case <-time.After(2 * time.Second):
		t.Fatal("clearHistory 未结束")
	}

	fh.mu.Lock()
	raw := append([]byte(nil), fh.kv[kvHistoryKey]...)
	fh.mu.Unlock()
	var hist []HistoryItem
	if err := json.Unmarshal(raw, &hist); err != nil {
		t.Fatalf("解析持久化历史失败: %v (raw=%s)", err, string(raw))
	}
	if len(hist) != 0 {
		t.Errorf("清空结果被在途旧快照覆盖: %+v", hist)
	}
}

func TestSaveConfigClearsAccountCacheWhenCookieChanges(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=old"}, now)
	p.mu.Lock()
	p.account = AccountInfo{Configured: true, Name: "old-user", Points: 99}
	p.history = []HistoryItem{{Day: "2026-12-28", Status: "普通签到成功"}}
	p.runs = []RunItem{{Action: "signin", Status: "ok", Summary: "旧账号签到"}}
	p.retry = RetryState{Pending: true, Day: "2026-12-28", Attempts: 1, NextRetryAt: now.Add(time.Hour).Unix()}
	p.mu.Unlock()

	// 仅改其他配置：账号缓存、历史、运行记录与重试状态保留
	if err := p.saveConfig(context.Background(), map[string]any{"cron": "15 8 * * *"}); err != nil {
		t.Fatalf("保存非 Cookie 配置失败: %v", err)
	}
	p.mu.RLock()
	acc := p.account
	histLen, runLen, retryPending := len(p.history), len(p.runs), p.retry.Pending
	p.mu.RUnlock()
	if !acc.Configured || acc.Name != "old-user" {
		t.Errorf("Cookie 未变化时不应清空账号缓存: %+v", acc)
	}
	if histLen != 1 || runLen != 1 || !retryPending {
		t.Errorf("Cookie 未变化时不应清空历史/运行/重试: history=%d runs=%d retry=%v", histLen, runLen, retryPending)
	}

	// 改 Cookie：旧账号绑定状态应全部清空并持久化
	if err := p.saveConfig(context.Background(), map[string]any{"cookie": "hdh_session=new"}); err != nil {
		t.Fatalf("保存新 Cookie 失败: %v", err)
	}
	p.mu.RLock()
	acc = p.account
	histLen, runLen, retryPending = len(p.history), len(p.runs), p.retry.Pending
	fp := p.cookieFP
	p.mu.RUnlock()
	if acc.Configured || acc.Name != "" || acc.Points != 0 {
		t.Errorf("Cookie 变化后应清空账号缓存: %+v", acc)
	}
	if histLen != 0 || runLen != 0 || retryPending {
		t.Errorf("Cookie 变化后应清空历史/运行/重试: history=%d runs=%d retry=%v", histLen, runLen, retryPending)
	}
	if fp != cookieFingerprint("hdh_session=new") {
		t.Errorf("Cookie 指纹未更新: %q", fp)
	}
	fh.mu.Lock()
	raw := append([]byte(nil), fh.kv[kvAccountKey]...)
	rawHist := append([]byte(nil), fh.kv[kvHistoryKey]...)
	rawRetry := append([]byte(nil), fh.kv[kvRetryKey]...)
	rawFP := append([]byte(nil), fh.kv[kvCookieFPKey]...)
	fh.mu.Unlock()
	var saved AccountInfo
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("解析持久化账号缓存失败: %v", err)
	}
	if saved.Configured || saved.Name != "" {
		t.Errorf("清空后的账号缓存应持久化: %+v", saved)
	}
	var savedHist []HistoryItem
	if err := json.Unmarshal(rawHist, &savedHist); err != nil || len(savedHist) != 0 {
		t.Errorf("清空后的历史应持久化: raw=%s err=%v", string(rawHist), err)
	}
	var savedRetry RetryState
	if err := json.Unmarshal(rawRetry, &savedRetry); err != nil || savedRetry.Pending {
		t.Errorf("清空后的重试状态应持久化: raw=%s err=%v", string(rawRetry), err)
	}
	var savedFP string
	if err := json.Unmarshal(rawFP, &savedFP); err != nil || savedFP != cookieFingerprint("hdh_session=new") {
		t.Errorf("Cookie 指纹应持久化: raw=%s err=%v", string(rawFP), err)
	}
}

func TestGetAccountExplicitFailure(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=abc"}, now)
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"success":false,"message":"未登录或会话已失效"}`}, nil
	}
	acc, aerr := p.getAccount(context.Background(), p.currentConfig())
	if aerr == nil || aerr.Kind != errKindAccountFailed || !strings.Contains(aerr.Msg, "未登录") {
		t.Errorf("账号接口 success:false 应返回明确错误: acc=%+v err=%+v", acc, aerr)
	}
	if acc.Configured {
		t.Errorf("失败时不应返回已配置账号: %+v", acc)
	}
}

func TestNestedBusinessFailureEnvelope(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=abc"}, now)
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		if req.Method == "GET" {
			return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"success":true,"data":{"success":false,"message":"账号已冻结"}}`}, nil
		}
		return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"success":true,"data":{"success":false,"message":"签到功能维护中"}}`}, nil
	}
	if _, aerr := p.getAccount(context.Background(), p.currentConfig()); aerr == nil || aerr.Kind != errKindAccountFailed || !strings.Contains(aerr.Msg, "账号已冻结") {
		t.Errorf("嵌套账号失败 envelope 不应被误判为已配置: %+v", aerr)
	}
	if _, aerr := p.checkin(context.Background(), p.currentConfig(), "normal"); aerr == nil || aerr.Kind != errKindCheckinFailed || !strings.Contains(aerr.Msg, "维护中") {
		t.Errorf("嵌套签到失败 envelope 不应被误判为成功: %+v", aerr)
	}
}

func TestCookieMaskPreservesStoredSecret(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, _ := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=secret"}, now)
	if got := p.publicConfigMap()["cookie"]; got != cookieMask {
		t.Fatalf("已有 Cookie 应只返回掩码，实际=%v", got)
	}
	if err := p.saveConfig(context.Background(), map[string]any{"enabled": false, "cookie": cookieMask}); err != nil {
		t.Fatalf("掩码配置保存失败: %v", err)
	}
	if got := p.currentConfig().Cookie; got != "hdh_session=secret" {
		t.Fatalf("未修改 Cookie 时不应被掩码覆盖: %q", got)
	}
}

func TestLongCookieRoundTripPreservesAllPairsAndOnlyMasksDisplay(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{"enabled": true}, now)
	cookie := "hdh_session=" + strings.Repeat("s", 96) +
		";  cf_clearance=" + strings.Repeat("c", 48) +
		"; theme=dark; lang=zh-CN; note=a b"

	if err := p.saveConfig(context.Background(), map[string]any{"cookie": cookie}); err != nil {
		t.Fatalf("保存长 Cookie 失败: %v", err)
	}
	if got := fh.savedConfig["cookie"]; got != cookie {
		t.Fatalf("宿主收到的 Cookie 被修改: len=%d want=%d", len(got.(string)), len(cookie))
	}
	if got := p.currentConfig().Cookie; got != cookie {
		t.Fatalf("内存 Cookie 被修改: len=%d want=%d", len(got), len(cookie))
	}
	if got := p.publicConfigMap()["cookie"]; got != cookieMask {
		t.Fatalf("状态接口不应回显真实 Cookie: %v", got)
	}
	state := p.panelStateJSON(context.Background())
	if state["configured"] != true || state["cookie_mask"] != cookieMask {
		t.Fatalf("状态元数据异常: configured=%v mask=%v", state["configured"], state["cookie_mask"])
	}
	if chars, ok := state["cookie_chars"].(int); !ok || chars != len(cookie) {
		t.Fatalf("状态长度应反映完整 Cookie: got=%v want=%d", state["cookie_chars"], len(cookie))
	}

	// 重新保存其他配置时，表单带回的是掩码；后端必须保留原始长 Cookie。
	if err := p.saveConfig(context.Background(), map[string]any{"enabled": false, "cookie": cookieMask}); err != nil {
		t.Fatalf("保存其他字段失败: %v", err)
	}
	if got := p.currentConfig().Cookie; got != cookie {
		t.Fatalf("掩码覆盖了真实 Cookie: len=%d want=%d", len(got), len(cookie))
	}

	// 只有显式提交空值才会清除 Cookie。
	if err := p.saveConfig(context.Background(), map[string]any{"cookie": ""}); err != nil {
		t.Fatalf("清除 Cookie 失败: %v", err)
	}
	if got := p.currentConfig().Cookie; got != "" {
		t.Fatalf("显式空值应清除 Cookie: len=%d", len(got))
	}
}

func TestNormalizeCookiePreservesInternalContent(t *testing.T) {
	raw := "  hdh_session=abc;  cf_clearance=zzz\t; note=a b  \r\n"
	want := "hdh_session=abc;  cf_clearance=zzz\t; note=a b"
	if got := normalizeCookie(raw); got != want {
		t.Fatalf("Cookie 内部内容被错误清洗: got=%q want=%q", got, want)
	}
	cfg := defaultConfig()
	cfg.Cookie = "hdh_session=abc\x00evil"
	if err := validateConfig(cfg); err == nil {
		t.Fatal("Cookie 中的 NUL 控制字符应被拒绝")
	}
}

func TestCookieRevealRequiresExplicitPostAndDoesNotLeakInState(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	cookie := "hdh_session=secret; cf_clearance=abc"
	p, _ := newTestPlugin(t, map[string]any{"enabled": true, "cookie": cookie}, now)

	if got := p.publicConfigMap()["cookie"]; got != cookieMask {
		t.Fatalf("/config 不应自动回显 Cookie: %v", got)
	}
	state := p.panelStateJSON(context.Background())
	cfgMap, _ := state["config"].(map[string]any)
	if cfgMap["cookie"] != cookieMask {
		t.Fatalf("/state 不应自动回显 Cookie: %v", cfgMap["cookie"])
	}

	// GET 既不能在 action 路径泄露 Cookie，也不能在 proxy 路径泄露。
	getResp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/cookie/reveal", Method: http.MethodGet})
	var getOut struct {
		Success bool `json:"success"`
	}
	// 插件动作约定：失败也返回 HTTP 200 + success=false，不能只按状态码判断。
	if json.Unmarshal(getResp.Body, &getOut) != nil || getOut.Success || strings.Contains(string(getResp.Body), cookie) {
		t.Fatalf("GET action 不应返回 Cookie: %d %s", getResp.StatusCode, getResp.Body)
	}
	rec := httptest.NewRecorder()
	p.ServeProxyHTTP(rec, httptest.NewRequest(http.MethodGet, "/cookie/reveal", nil))
	if rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), cookie) {
		t.Fatalf("GET proxy 不应返回 Cookie: %d %s", rec.Code, rec.Body.String())
	}

	// 只有显式 POST 才返回明文，供用户主动核对保存内容。
	resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/cookie/reveal", Method: http.MethodPost})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST action 失败: %d %s", resp.StatusCode, resp.Body)
	}
	var actionOut struct {
		Success bool `json:"success"`
		Data    struct {
			Cookie      string `json:"cookie"`
			CookieChars int    `json:"cookie_chars"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &actionOut); err != nil || !actionOut.Success || actionOut.Data.Cookie != cookie || actionOut.Data.CookieChars != len(cookie) {
		t.Fatalf("POST action 返回异常: %s err=%v", resp.Body, err)
	}

	rec = httptest.NewRecorder()
	p.ServeProxyHTTP(rec, httptest.NewRequest(http.MethodPost, "/cookie/reveal", strings.NewReader("{}")))
	var proxyOut struct {
		Success bool `json:"success"`
		Data    struct {
			Cookie      string `json:"cookie"`
			CookieChars int    `json:"cookie_chars"`
		} `json:"data"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &proxyOut) != nil || !proxyOut.Success || proxyOut.Data.Cookie != cookie || proxyOut.Data.CookieChars != len(cookie) {
		t.Fatalf("POST proxy 返回异常: %d %s", rec.Code, rec.Body.String())
	}
}

func TestPanelStateShowsLatestRefreshErrorUntilResolved(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=old"}, now)
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 401, Body: `{"message":"unauthorized"}`}, nil
	}
	if _, err := p.refreshAccount(context.Background()); err == nil {
		t.Fatal("401 应返回刷新失败")
	}
	state := p.panelStateJSON(context.Background())
	if got, _ := state["last_refresh_error"].(string); !strings.Contains(got, "会话已失效") {
		t.Fatalf("state 应暴露可读的刷新失败原因: %q", got)
	}
	if got, _ := state["last_refresh_error_at"].(string); got == "" {
		t.Fatal("state 应同时提供刷新失败时间")
	}

	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"nickname":"new-user","points":15}`}, nil
	}
	if _, err := p.refreshAccount(context.Background()); err != nil {
		t.Fatalf("成功的刷新失败: %v", err)
	}
	state = p.panelStateJSON(context.Background())
	if got, _ := state["last_refresh_error"].(string); got != "" {
		t.Fatalf("成功刷新后不应继续显示旧错误: %q", got)
	}
}

func TestStrictlyRejectsEmptyAccountAndCheckinResponses(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=abc"}, now)
	cfg := p.currentConfig()
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		if strings.HasSuffix(req.URL, "/api/auth/me") {
			return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{}`}, nil
		}
		return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{}`}, nil
	}
	if _, aerr := p.getAccount(context.Background(), cfg); aerr == nil || aerr.Kind != errKindBadResponse {
		t.Fatalf("空账号对象必须失败: %+v", aerr)
	}
	if _, aerr := p.checkin(context.Background(), cfg, "normal"); aerr == nil || aerr.Kind != errKindCheckinFailed {
		t.Fatalf("空签到对象必须失败: %+v", aerr)
	}

	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 502, Body: `{"message":"今日已签到"}`}, nil
	}
	if _, aerr := p.checkin(context.Background(), cfg, "normal"); aerr == nil || aerr.Kind != errKindBadResponse {
		t.Fatalf("5xx 即使包含已签到文案也必须失败: %+v", aerr)
	}
}

func TestSensitiveTextRedactionAndProxyOrigin(t *testing.T) {
	got := redactSensitiveText("Cookie=hdh_session=secret; token=abc123", "hdh_session=secret; foo=bar")
	if strings.Contains(got, "secret") || strings.Contains(got, "abc123") {
		t.Fatalf("敏感文本未脱敏: %q", got)
	}
	h := buildFetchHeaders("https://hdhaven.com/gateway/", "")
	if h["Origin"] != "https://hdhaven.com" || h["Referer"] != "https://hdhaven.com/gateway/" {
		t.Fatalf("反代子路径请求头异常: %+v", h)
	}
}

func TestPanelShowsCrossMidnightRetryAndMaskCanBeExplicitValue(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 5, 0, 0, time.UTC)
	p, _ := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=abc"}, now)
	p.mu.Lock()
	p.retry = RetryState{Pending: true, Day: "2026-12-28", Attempts: 1, NextRetryAt: now.Add(time.Hour).Unix()}
	p.mu.Unlock()
	state := p.panelStateJSON(context.Background())
	retry, _ := state["retry"].(map[string]any)
	if retry["pending"] != true {
		t.Fatalf("跨午夜待重试不应从面板消失: %+v", retry)
	}
	if err := p.saveConfig(context.Background(), map[string]any{"cookie": cookieMask, "cookie_changed": true}); err != nil {
		t.Fatalf("显式保存掩码值失败: %v", err)
	}
	if p.currentConfig().Cookie != cookieMask {
		t.Fatalf("显式 cookie_changed 应允许合法掩码值: %q", p.currentConfig().Cookie)
	}
}

func TestNegativeRewardNotifyWording(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=abc", "notify": true, "mode": "gambler"}, now)
	p.sendResultNotify(context.Background(), p.currentConfig(), true, "gambler", -10, "赌狗完成，积分 -10")
	if fh.notifyCount() != 1 {
		t.Fatalf("应发送 1 条通知，实际 %d", fh.notifyCount())
	}
	req := fh.notifies[0]
	if !strings.Contains(req.Text, "积分变化：-10") || strings.Contains(req.Text, "获得积分：-10") {
		t.Errorf("负收益通知文案异常: %q", req.Text)
	}
	if req.MType != "站点" || req.Title == "" {
		t.Errorf("通知分类/标题异常: %+v", req)
	}
}

func TestCheckinErrorEnvelopeWithoutSuccessField(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=abc"}, now)
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"message":"签到功能维护中"}`}, nil
	}
	if _, aerr := p.checkin(context.Background(), p.currentConfig(), "normal"); aerr == nil || aerr.Kind != errKindCheckinFailed || !strings.Contains(aerr.Msg, "维护中") {
		t.Errorf("缺少 success 的错误响应不应被误判为签到成功: %+v", aerr)
	}
	// 原始 data 结构（无 success 但有结果字段）仍应接受
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"earned":3,"points":8,"outcome":"签到"}`}, nil
	}
	res, aerr := p.checkin(context.Background(), p.currentConfig(), "normal")
	if aerr != nil || !res.Success || res.Reward != 3 {
		t.Errorf("原始结果字段应正常解析: res=%+v err=%+v", res, aerr)
	}
}

func TestForbiddenBodyContainingHintNotTreatedAsAlready(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=abc"}, now)
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 403, Body: `{"message":"今日已签到接口需浏览器访问（BROWSER_REQUIRED）"}`}, nil
	}
	if _, aerr := p.checkin(context.Background(), p.currentConfig(), "normal"); aerr == nil || aerr.Kind != errKindBrowserRequired {
		t.Errorf("403 优先按访问限制分类，不应误判已签到: %+v", aerr)
	}
}

func TestCronValidationMatchesHostParser(t *testing.T) {
	valid := []string{
		DefaultCron,
		"*/15 * * * *",
		"0 8-10 * * 1-5",
		"0,30 0 1,15 * 0",
		"5-55/10 0 * * 7",
		"0 0 * * 0",
	}
	for _, expr := range valid {
		if !isValidCronExpr(expr) {
			t.Errorf("合法 Cron 被拒绝: %q", expr)
		}
	}
	invalid := []string{
		"",
		"30 8 * *",
		"30 8 * * * *",
		"60 8 * * *",
		"30 24 * * *",
		"30 8 0 * *",
		"30 8 * 13 *",
		"30 8 * * 8",
		"*/0 8 * * *",
		"30 8-1 * * *",
		"30,,32 8 * * *",
		"abc 8 * * *",
		"30 8 * * ?",
	}
	for _, expr := range invalid {
		if isValidCronExpr(expr) {
			t.Errorf("非法 Cron 被接受（宿主 parseCronExpr 无法解析，会被静默跳过）: %q", expr)
		}
	}
}

func TestInvalidCronRejectedAndFallsBack(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=abc", "cron": "30 8 * * *"}, now)

	// 字段数量正确但数值越界：旧版仅数段数会接受，宿主解析失败后调度静默失效。
	if err := p.saveConfig(context.Background(), map[string]any{"cron": "75 25 * * *"}); err == nil {
		t.Fatal("越界 Cron 应被 saveConfig 拒绝")
	}
	if got := p.currentConfig().Cron; got != "30 8 * * *" {
		t.Fatalf("非法保存失败后配置不应变更，实际=%q", got)
	}
	if fh.saveCount != 0 {
		t.Fatalf("非法配置不应触发宿主保存，实际调用 %d 次", fh.saveCount)
	}

	for _, expr := range []string{"*/15 * * * *", "0 8-10 * * 1-5", "0 0 1,15 * 0"} {
		if err := p.saveConfig(context.Background(), map[string]any{"cron": expr}); err != nil {
			t.Fatalf("合法 Cron %q 保存失败: %v", expr, err)
		}
		if got := p.currentConfig().Cron; got != expr {
			t.Fatalf("Cron 未生效: want=%q got=%q", expr, got)
		}
	}

	// 宿主已有配置中的越界值：解析阶段回退默认并给出告警。
	cfg, warns := parseConfigMap(map[string]any{"cron": "75 25 * * *"})
	if cfg.Cron != DefaultCron || len(warns) == 0 {
		t.Fatalf("越界 Cron 应回退默认并告警: cfg=%+v warns=%v", cfg, warns)
	}
}

func TestUIAvoidsBlockedNativeDialogs(t *testing.T) {
	raw, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("读取 UI 失败: %v", err)
	}
	html := string(raw)
	// 宿主 iframe sandbox 为 allow-scripts allow-forms（无 allow-modals），原生 confirm/alert/prompt 会被拦截。
	for _, banned := range []string{"window.confirm(", "window.alert(", "window.prompt(", "confirm("} {
		if strings.Contains(html, banned) {
			t.Errorf("UI 不应调用可能被 sandbox 拦截的原生对话框 %q", banned)
		}
	}
	for _, want := range []string{
		`id="confirm-overlay"`,
		`id="confirm-ok"`,
		`id="confirm-cancel"`,
		"function askConfirm(",
		"function closeConfirm(",
		"askConfirm('清空签到记录'",
		"查看明文",
		"隐藏明文",
		"COOKIE_MASK",
		"state.cookie_chars",
		"state.last_refresh_error",
		`id="refresh-alert"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("UI 缺少页内确认弹窗要素 %q", want)
		}
	}
}

// 宿主通过 PUT /api/v1/plugin/{id} 热更新配置时会重发 Init（不经过 iframe saveConfig），
// 必须同样按 Cookie 指纹清理旧账号状态。
func TestHotReloadCookieChangeClearsAccountScopedState(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=old"}, now)
	p.mu.Lock()
	p.cookieFP = cookieFingerprint("hdh_session=old")
	p.cookieFPKnown = true
	p.account = AccountInfo{Configured: true, Name: "old-user", Points: 88}
	p.history = []HistoryItem{{Day: "2026-12-28", Status: "普通签到成功"}}
	p.runs = []RunItem{{Action: "signin", Status: "ok", Summary: "旧账号运行记录"}}
	p.retry = RetryState{Pending: true, Day: "2026-12-28", Attempts: 1, NextRetryAt: now.Add(time.Hour).Unix()}
	p.mu.Unlock()
	p.flush(context.Background())

	// 模拟 Init：cfg 已切换到新 Cookie 后调用指纹绑定。
	p.mu.Lock()
	p.cfg.Cookie = "hdh_session=new"
	p.mu.Unlock()
	if !p.bindCookieFingerprint(context.Background(), "hdh_session=new", true) {
		t.Fatal("Cookie 变化应触发账号状态清理")
	}
	p.mu.RLock()
	acc, histLen, runLen, retryPending := p.account, len(p.history), len(p.runs), p.retry.Pending
	fp := p.cookieFP
	p.mu.RUnlock()
	if acc.Configured || acc.Name != "" || histLen != 0 || runLen != 0 || retryPending {
		t.Fatalf("热更新 Cookie 后旧账号状态应全部清理: acc=%+v history=%d runs=%d retry=%v", acc, histLen, runLen, retryPending)
	}
	if fp != cookieFingerprint("hdh_session=new") {
		t.Fatalf("热更新后指纹未更新: %q", fp)
	}
	fh.mu.Lock()
	rawHist := append([]byte(nil), fh.kv[kvHistoryKey]...)
	rawAccount := append([]byte(nil), fh.kv[kvAccountKey]...)
	rawFP := append([]byte(nil), fh.kv[kvCookieFPKey]...)
	fh.mu.Unlock()
	var hist []HistoryItem
	if err := json.Unmarshal(rawHist, &hist); err != nil || len(hist) != 0 {
		t.Fatalf("清理后的历史未持久化: raw=%s err=%v", string(rawHist), err)
	}
	var accSaved AccountInfo
	if err := json.Unmarshal(rawAccount, &accSaved); err != nil || accSaved.Configured {
		t.Fatalf("清理后的账号缓存未持久化: raw=%s err=%v", string(rawAccount), err)
	}
	var savedFP string
	if err := json.Unmarshal(rawFP, &savedFP); err != nil || savedFP != cookieFingerprint("hdh_session=new") {
		t.Fatalf("新指纹未持久化: raw=%s err=%v", string(rawFP), err)
	}

	// 首次升级（尚无指纹）只绑定当前 Cookie，不应误清空既有历史。
	p2, fh2 := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=same"}, now)
	p2.mu.Lock()
	p2.cookieFPKnown = false
	p2.cookieFP = ""
	p2.history = []HistoryItem{{Day: "2026-12-28", Status: "普通签到成功"}}
	p2.mu.Unlock()
	if p2.bindCookieFingerprint(context.Background(), "hdh_session=same", true) {
		t.Fatal("首次升级不应判定 Cookie 变化")
	}
	p2.mu.RLock()
	kept := len(p2.history)
	p2.mu.RUnlock()
	if kept != 1 {
		t.Fatalf("首次升级不应清空历史: %d", kept)
	}
	fh2.mu.Lock()
	_, hasFP := fh2.kv[kvCookieFPKey]
	fh2.mu.Unlock()
	if !hasFP {
		t.Fatal("首次升级应持久化当前 Cookie 指纹")
	}
}

// 旧账号签到请求在途时保存了新 Cookie，旧响应返回后不得覆盖账号缓存或追加历史。
func TestStaleSignInResponseDiscardedAfterCookieChange(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=old", "notify": false}, now)
	started := make(chan struct{})
	release := make(chan struct{})
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		if req.Method == "POST" {
			close(started)
			<-release
			return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"success":true,"data":{"earned":5,"points":15}}`}, nil
		}
		return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"nickname":"new-user","points":15}`}, nil
	}
	errCh := make(chan error, 1)
	go func() {
		_, err := p.runSignIn(context.Background(), "manual")
		errCh <- err
	}()
	<-started
	if err := p.saveConfig(context.Background(), map[string]any{"cookie": "hdh_session=new"}); err != nil {
		t.Fatalf("切换 Cookie 失败: %v", err)
	}
	close(release)
	if err := <-errCh; !errors.Is(err, errConfigChanged) {
		t.Fatalf("旧账号响应应被丢弃，实际 err=%v", err)
	}
	p.mu.RLock()
	acc, histLen, runLen, retryPending := p.account, len(p.history), len(p.runs), p.retry.Pending
	p.mu.RUnlock()
	if acc.Configured || acc.Name != "" || histLen != 0 || runLen != 0 || retryPending {
		t.Fatalf("旧账号响应污染了新配置: acc=%+v history=%d runs=%d retry=%v", acc, histLen, runLen, retryPending)
	}
}

// 旧账号刷新请求在途时切换 Cookie，旧响应同样不得写回。
func TestStaleRefreshResponseDiscardedAfterCookieChange(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=old"}, now)
	started := make(chan struct{})
	release := make(chan struct{})
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		close(started)
		<-release
		return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"nickname":"old-user","points":77}`}, nil
	}
	errCh := make(chan error, 1)
	go func() {
		_, err := p.refreshAccount(context.Background())
		errCh <- err
	}()
	<-started
	if err := p.saveConfig(context.Background(), map[string]any{"cookie": "hdh_session=new"}); err != nil {
		t.Fatalf("切换 Cookie 失败: %v", err)
	}
	close(release)
	if err := <-errCh; !errors.Is(err, errConfigChanged) {
		t.Fatalf("旧账号刷新响应应被丢弃，实际 err=%v", err)
	}
	p.mu.RLock()
	acc, runLen := p.account, len(p.runs)
	p.mu.RUnlock()
	if acc.Configured || acc.Name != "" || runLen != 0 {
		t.Fatalf("旧账号刷新响应污染了新配置: acc=%+v runs=%d", acc, runLen)
	}
}

func TestDisabledFailureDoesNotPromiseRetry(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{
		"enabled": false, "cookie": "hdh_session=abc", "notify": false,
		"retry_count": 1, "retry_interval_hours": 2,
	}, now)
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 500, Body: `{"message":"服务器开小差了"}`}, nil
	}
	if _, err := p.runSignIn(context.Background(), "manual"); err == nil {
		t.Fatal("首次签到应失败")
	}
	p.mu.RLock()
	retry := p.retry
	hist := append([]HistoryItem(nil), p.history...)
	p.mu.RUnlock()
	if retry.Pending {
		t.Fatalf("禁用态不应安排无法执行的重试: %+v", retry)
	}
	if len(hist) != 1 || strings.Contains(hist[0].Message, "小时后重试") {
		t.Fatalf("禁用态失败文案不应承诺重试: %+v", hist)
	}
}

func TestCrossMidnightRetryRetainedAndExecuted(t *testing.T) {
	base := time.Date(2026, 12, 28, 23, 30, 0, 0, time.FixedZone("CST", 8*3600))
	cur := base
	p, fh := newTestPlugin(t, map[string]any{
		"enabled": true, "cookie": "hdh_session=abc", "notify": false,
		"retry_count": 1, "retry_interval_hours": 2,
	}, base)
	p.now = func() time.Time { return cur }
	failNext := true
	checkinCalls := 0
	fh.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		if req.Method == "GET" {
			return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"nickname":"tester","points":10}`}, nil
		}
		checkinCalls++
		if failNext {
			return &pluginsdk.NetFetchResponse{StatusCode: 500, Body: `{"message":"服务器开小差了"}`}, nil
		}
		return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"success":true,"data":{"earned":5,"points":15}}`}, nil
	}
	if _, err := p.runSignIn(context.Background(), "scheduled"); err == nil {
		t.Fatal("首次签到应失败")
	}
	p.mu.RLock()
	retry := p.retry
	p.mu.RUnlock()
	if !retry.Pending || retry.NextRetryAt != base.Add(2*time.Hour).Unix() {
		t.Fatalf("应安排在次日 01:30 重试: %+v", retry)
	}

	// 跨过午夜但未到重试时间：任务必须保留。
	cur = base.Add(35 * time.Minute) // 次日 00:05
	msg, err := p.checkRetry(context.Background(), true)
	if err != nil || !strings.Contains(msg, "尚未到时间") {
		t.Fatalf("跨午夜未到时间应保留等待: msg=%q err=%v", msg, err)
	}
	p.mu.RLock()
	pending := p.retry.Pending
	p.mu.RUnlock()
	if !pending || checkinCalls != 1 {
		t.Fatalf("跨午夜后不应清理待重试任务: pending=%v calls=%d", pending, checkinCalls)
	}

	// 次日 01:35 到点重试并成功。
	cur = base.Add(2*time.Hour + 5*time.Minute)
	failNext = false
	if _, err := p.checkRetry(context.Background(), false); err != nil {
		t.Fatalf("跨午夜重试应执行并成功: %v", err)
	}
	p.mu.RLock()
	retry = p.retry
	hist := append([]HistoryItem(nil), p.history...)
	p.mu.RUnlock()
	if retry.Pending || checkinCalls != 2 {
		t.Fatalf("重试成功后状态异常: retry=%+v calls=%d", retry, checkinCalls)
	}
	if len(hist) != 2 || hist[0].Day != "2026-12-29" || hist[0].Trigger != "retry" || hist[0].Status != "普通签到成功" {
		t.Fatalf("跨午夜重试历史异常: %+v", hist)
	}
}

func TestSkippedOnceRunWritesFeedbackRecord(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=abc"}, now)
	p.mu.Lock()
	p.history = []HistoryItem{{Day: "2026-12-28", Status: "普通签到成功", Trigger: "manual"}}
	p.mu.Unlock()
	msg, err := p.runSignIn(context.Background(), "once")
	if err != nil || !strings.Contains(msg, "无需重复签到") {
		t.Fatalf("已签到跳过异常: msg=%q err=%v", msg, err)
	}
	if fh.fetchCount() != 0 {
		t.Fatalf("已签到不应请求站点，实际 %d", fh.fetchCount())
	}
	p.mu.RLock()
	runs := append([]RunItem(nil), p.runs...)
	histLen := len(p.history)
	p.mu.RUnlock()
	if len(runs) != 1 || !strings.Contains(runs[0].Summary, "跳过") || runs[0].Status != "ok" {
		t.Fatalf("跳过时应写入可供轮询识别的运行记录: %+v", runs)
	}
	if histLen != 1 {
		t.Fatalf("跳过不应追加签到历史: %d", histLen)
	}
}

func TestUISchemaFormDeclaresConfigDataAction(t *testing.T) {
	p := NewPlugin()
	schema, err := p.UISchema(context.Background())
	if err != nil || schema == nil {
		t.Fatalf("UISchema 失败: %v", err)
	}
	found := false
	for _, tab := range schema.Tabs {
		for _, sec := range tab.Sections {
			if sec.Kind != pluginsdk.SectionKindForm {
				continue
			}
			found = true
			if sec.DataAction != "/config" || sec.SubmitAction != "/config" {
				t.Errorf("配置表单应声明 data_action=/config 以便声明式回退界面回填当前配置: %+v", sec)
			}
		}
	}
	if !found {
		t.Fatal("UISchema 缺少配置表单")
	}
}
