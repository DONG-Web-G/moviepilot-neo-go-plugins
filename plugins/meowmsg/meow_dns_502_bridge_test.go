package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// startMeowNetFetchMockUDS 在本地 Unix Socket 启动宿主 /host/v1/net/fetch 模拟服务，
// 让真实 *pluginsdk.HostClient 产生 SDK 原生错误（hostStatusError / hostPolicyBlockedError）。
func startMeowNetFetchMockUDS(t *testing.T, handler http.Handler) *pluginsdk.HostClient {
	t.Helper()
	dir, err := os.MkdirTemp("", "meow-uds")
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "h.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		os.RemoveAll(dir)
		t.Fatalf("listen unix socket: %v", err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
		_ = os.RemoveAll(dir)
	})
	hc := pluginsdk.NewHostClient(sock, "test-token")
	hc.SetTimeout(5 * time.Second)
	return hc
}

func TestMeowBridgeNetFetchStatusClassification(t *testing.T) {
	now, _ := fixedClock(t)
	orig := meowDNSRetryBackoff
	meowDNSRetryBackoff = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { meowDNSRetryBackoff = orig })

	cases := []struct {
		name          string
		status        int
		rejectHeader  string
		body          string
		recoverAt     int // >0 时第 recoverAt 次请求起返回 200 业务成功
		wantOK        bool
		wantUncertain bool
		wantCalls     int
		wantDetailSub string
		forbidSub     string
	}{
		{
			name: "new host 502 dns recovers on third attempt (#649 fixed)", status: http.StatusBadGateway,
			body:      `{"success":false,"message":"解析外网目标域名失败: api.chuckfang.com"}`,
			recoverAt: 3, wantOK: true, wantUncertain: false, wantCalls: 3, wantDetailSub: "OK",
		},
		{
			name: "new host 502 dns no-record message exhausts bounded retries", status: http.StatusBadGateway,
			body:   `{"success":false,"message":"解析外网目标域名失败: 域名 \"api.chuckfang.com\" 无可用解析记录"}`,
			wantOK: false, wantUncertain: false, wantCalls: 3, wantDetailSub: "域名解析失败", forbidSub: "内网 IP",
		},
		{
			name: "new host 502 non-dns transport error not blindly retried", status: http.StatusBadGateway,
			body:   `{"success":false,"message":"上游连接在响应前超时"}`,
			wantOK: false, wantUncertain: true, wantCalls: 1, wantDetailSub: "HTTP 502",
		},
		{
			name:         "real ssrf 403 policy not matched by 502 branch and no retry",
			status:       http.StatusForbidden,
			rejectHeader: pluginsdk.HostRejectReasonPolicy,
			body:         `{"success":false,"message":"目标地址被 SSRF 安全策略拦截: 禁止访问内网地址"}`,
			wantOK:       false, wantUncertain: false, wantCalls: 1, wantDetailSub: "SSRF 安全策略拦截",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			seen := 0
			hc := startMeowNetFetchMockUDS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seen++
				n := seen
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if tc.recoverAt > 0 && n >= tc.recoverAt {
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{"status_code":200,"content_type":"application/json","body":"{\"status\":200,\"data\":true,\"msg\":\"ok\"}"}`))
					return
				}
				if tc.rejectHeader != "" {
					w.Header().Set(pluginsdk.HeaderHostRejectReason, tc.rejectHeader)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))

			p, _ := newReadyPlugin(t, nil, now)
			p.host = hc
			cfg := p.config()
			cfg.RequestTimeout = 5
			card := buildCard(cfg, RenderInput{Title: "订阅命中并推送下载", Text: "我们生活在南京 S01E04", Category: "订阅"})
			out := p.deliverCard(context.Background(), cfg, card, false)

			mu.Lock()
			gotCalls := seen
			mu.Unlock()
			if out.OK != tc.wantOK || out.Uncertain != tc.wantUncertain || gotCalls != tc.wantCalls {
				t.Fatalf("got OK=%v uncertain=%v calls=%d, want OK=%v uncertain=%v calls=%d; detail=%s",
					out.OK, out.Uncertain, gotCalls, tc.wantOK, tc.wantUncertain, tc.wantCalls, out.Detail)
			}
			if !strings.Contains(out.Detail, tc.wantDetailSub) || (tc.forbidSub != "" && strings.Contains(out.Detail, tc.forbidSub)) {
				t.Fatalf("detail mismatch: %q", out.Detail)
			}
		})
	}
}
