package main

import (
	"context"
	"encoding/json"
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

func TestDropStaleRetryPersistsClear(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	p, fh := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=abc"}, now)
	p.mu.Lock()
	p.retry = RetryState{Pending: true, Day: "2026-12-27", Attempts: 1, NextRetryAt: now.Add(-time.Hour).Unix()}
	p.mu.Unlock()

	p.dropStaleRetry(context.Background())

	p.mu.RLock()
	r := p.retry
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

func TestCheckRetrySkipsEmptyCookieAndStaleDay(t *testing.T) {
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

	// 跨天旧任务：自动清理
	p2, _ := newTestPlugin(t, map[string]any{"enabled": true, "cookie": "hdh_session=abc"}, now)
	p2.mu.Lock()
	p2.retry = RetryState{Pending: true, Day: "2026-12-27", Attempts: 1, NextRetryAt: now.Add(-time.Minute).Unix()}
	p2.mu.Unlock()
	msg2, err := p2.checkRetry(context.Background(), true)
	if err != nil || !strings.Contains(msg2, "没有待重试") {
		t.Errorf("跨天旧任务应视为无待重试: msg=%q err=%v", msg2, err)
	}
	p2.mu.RLock()
	pending2 := p2.retry.Pending
	p2.mu.RUnlock()
	if pending2 {
		t.Errorf("跨天旧任务应被清理")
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
