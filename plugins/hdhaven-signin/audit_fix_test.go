package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// dualPolicyError 同时满足 ErrPolicyBlocked 与 ErrForbidden（与 SDK 的
// hostPolicyBlockedError 行为一致），用于验证策略拒绝优先于权限拒绝。
type dualPolicyError struct{}

func (dualPolicyError) Error() string { return "policy blocked" }
func (dualPolicyError) Is(target error) bool {
	return target == pluginsdk.ErrPolicyBlocked || target == pluginsdk.ErrForbidden
}

func TestNetRequestErrorClassification(t *testing.T) {
	cfg := defaultConfig()
	cfg.UseProxy = false
	cfg.Server = DefaultServer

	cases := []struct {
		name        string
		err         error
		wantKind    signinErrorKind
		retryable   bool
		wantContain string
		wantNoProxy bool
	}{
		{
			name:        "policy blocked wins over forbidden",
			err:         dualPolicyError{},
			wantKind:    errKindPolicyBlocked,
			retryable:   false,
			wantContain: "安全策略",
			wantNoProxy: true,
		},
		{
			name:        "permission denied is not retryable",
			err:         fmt.Errorf("host: %w", pluginsdk.ErrForbidden),
			wantKind:    errKindPermission,
			retryable:   false,
			wantContain: "net:fetch",
			wantNoProxy: true,
		},
		{
			name:        "rate limited is retryable",
			err:         fmt.Errorf("host: %w", pluginsdk.ErrRateLimited),
			wantKind:    errKindRateLimited,
			retryable:   true,
			wantContain: "限流",
			wantNoProxy: true,
		},
		{
			name:        "real network failure keeps proxy hint",
			err:         errors.New("dial tcp: i/o timeout"),
			wantKind:    errKindNetwork,
			retryable:   true,
			wantContain: "dial tcp",
			wantNoProxy: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fh := newFakeHost()
			fh.fetchFn = func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
				return nil, tc.err
			}
			p := NewPlugin()
			p.host = fh
			_, _, aerr := p.netRequest(context.Background(), cfg, "GET", "/api/test", "")
			if aerr == nil {
				t.Fatal("expected error")
			}
			if aerr.Kind != tc.wantKind {
				t.Fatalf("kind=%q want %q (msg=%q)", aerr.Kind, tc.wantKind, aerr.Msg)
			}
			if aerr.isRetryable() != tc.retryable {
				t.Fatalf("retryable=%v want %v", aerr.isRetryable(), tc.retryable)
			}
			if !strings.Contains(aerr.Msg, tc.wantContain) {
				t.Fatalf("message %q should contain %q", aerr.Msg, tc.wantContain)
			}
			if tc.wantNoProxy && strings.Contains(aerr.Msg, "系统代理") {
				t.Fatalf("non-network error must not suggest proxy: %q", aerr.Msg)
			}
		})
	}
}

func TestInitFailsClosedOnKVReadError(t *testing.T) {
	p := NewPlugin()
	oldCfg := defaultConfig()
	oldCfg.Cookie = "hdh_session=old"
	oldCfg.Server = DefaultServer
	oldHistory := []HistoryItem{{Date: "2026-12-28", Status: "成功"}}
	p.mu.Lock()
	p.cfg = oldCfg
	p.history = append([]HistoryItem(nil), oldHistory...)
	p.cookieFP = cookieFingerprint(oldCfg.Cookie)
	p.cookieFPKnown = true
	p.serverFP = serverFingerprint(oldCfg.Server)
	p.serverFPKnown = true
	oldHost := newFakeHost()
	p.host = oldHost
	p.mu.Unlock()

	fh := newFakeHost()
	fh.kvGetErr = errors.New("kv unavailable")
	_, err := p.initWithHost(context.Background(), fh, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true,
		"cookie":  "hdh_session=new",
		"server":  DefaultServer,
	}})
	if err == nil {
		t.Fatal("Init must fail when plugin state cannot be read")
	}

	p.mu.RLock()
	gotCfg, gotHost := p.cfg, p.host
	gotHistory := append([]HistoryItem(nil), p.history...)
	gotFP := p.cookieFP
	p.mu.RUnlock()
	if gotCfg.Cookie != oldCfg.Cookie {
		t.Fatalf("config must roll back on failed Init, got cookie %q", gotCfg.Cookie)
	}
	if gotHost != oldHost {
		t.Fatal("host reference must roll back on failed Init")
	}
	if len(gotHistory) != 1 || gotHistory[0].Date != oldHistory[0].Date {
		t.Fatalf("in-memory old account history must be preserved, got %+v", gotHistory)
	}
	if gotFP != cookieFingerprint(oldCfg.Cookie) {
		t.Fatal("cookie fingerprint must not switch accounts on failed Init")
	}
	fh.mu.Lock()
	written := len(fh.kv)
	fh.mu.Unlock()
	if written != 0 {
		t.Fatalf("failed Init must not write KV, wrote %d keys", written)
	}
}

func TestInitOnlyOnceSaveFailureDoesNotRun(t *testing.T) {
	fh := newFakeHost()
	fh.saveErr = errors.New("config save failed")
	p := NewPlugin()
	p.host = fh
	p.cfg = defaultConfig()
	// 即使没有保存成功，也必须把内存开关恢复为持久化中的 true，等待下次 Init 重试。
	p.cfg.OnlyOnce = true

	resp, err := p.initWithHost(context.Background(), fh, pluginsdk.InitRequest{Config: map[string]any{
		"onlyonce": true,
		"cookie":   "hdh_session=abc",
		"server":   DefaultServer,
	}})
	if err != nil || resp == nil || !resp.OK {
		t.Fatalf("Init should still succeed with warning, resp=%+v err=%v", resp, err)
	}
	time.Sleep(120 * time.Millisecond)
	if got := fh.fetchCount(); got != 0 {
		t.Fatalf("onlyonce run must not start when ConfigSave failed, fetches=%d", got)
	}
	p.mu.RLock()
	onlyOnce := p.cfg.OnlyOnce
	p.mu.RUnlock()
	if !onlyOnce {
		t.Fatal("in-memory OnlyOnce must be restored to match persisted state after save failure")
	}
	p.onceMu.Lock()
	pending, gate := p.oncePending, p.onceGate
	p.onceMu.Unlock()
	if pending || gate != nil {
		t.Fatalf("ConfigSave 失败时不得排队一次性任务: pending=%v gate=%v", pending, gate != nil)
	}
}
