package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// startR2UnixBridge 在本机 Unix Socket 上启动一个最小宿主桥服务，返回真实 SDK HostClient。
func startR2UnixBridge(t *testing.T, handler http.Handler) *pluginsdk.HostClient {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "b.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix socket: %v", err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return pluginsdk.NewHostClient(sock, "test-plugin-token")
}

func TestR2NetFetchOuter503VsTarget503ViaRealSDK(t *testing.T) {
	var mode atomic.Value
	var gotBody atomic.Value
	mode.Store("outer503")
	mux := http.NewServeMux()
	mux.HandleFunc("/host/v1/net/fetch", func(w http.ResponseWriter, r *http.Request) {
		var req pluginsdk.NetFetchRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		raw, _ := json.Marshal(req)
		gotBody.Store(string(raw))
		w.Header().Set("Content-Type", "application/json")
		if mode.Load() == "outer503" {
			// 外层 503 故意不带「网关未配置」字样，验证 IsHostStatus(err, 503) 精确分类。
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"success":false,"code":"bridge_unavailable","message":"外网代发服务暂不可用"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(pluginsdk.NetFetchResponse{
			StatusCode:  http.StatusServiceUnavailable,
			ContentType: "application/json",
			Body:        `{"message":"target upstream busy"}`,
		})
	})
	host := startR2UnixBridge(t, mux)

	p, _ := newTestPlugin(t, map[string]any{"cookie": "hdh_session=abc", "server": "https://hdhaven.com"}, time.Now())
	p.mu.Lock()
	p.host = host
	p.features = map[string]bool{} // 最新宿主直连：不依赖能力表预门控
	p.mu.Unlock()
	cfg := p.currentConfig()

	// 1) 外层 HTTP 503：属于宿主 NetFetch 网关未装配/不可用，非重试 policy_blocked，且不提示开启代理。
	_, _, _, aerr := p.netRequestMeta(context.Background(), cfg, http.MethodGet, "/api/auth/me", "")
	if aerr == nil || aerr.Kind != errKindPolicyBlocked {
		t.Fatalf("外层 503 应归类为 policy_blocked，实际: %+v", aerr)
	}
	if aerr.isRetryable() {
		t.Fatal("宿主网关未装配不得进入网络重试队列")
	}
	var sentReq pluginsdk.NetFetchRequest
	if err := json.Unmarshal([]byte(gotBody.Load().(string)), &sentReq); err != nil {
		t.Fatalf("解析发出的 NetFetchRequest: %v", err)
	}
	if sentReq.FollowRedirects == nil || *sentReq.FollowRedirects {
		t.Fatalf("最新宿主必须收到 follow_redirects=false: %s", gotBody.Load().(string))
	}

	// 2) 目标站真实 HTTP 503（外层 HTTP 200 + NetFetchResponse.StatusCode=503）：走站点 HTTP 503 分类，可重试。
	mode.Store("target503")
	status, _, _, nerr := p.netRequestMeta(context.Background(), cfg, http.MethodGet, "/api/auth/me", "")
	if nerr != nil || status != http.StatusServiceUnavailable {
		t.Fatalf("外层 HTTP 200 应透传目标 503 状态码: status=%d err=%v", status, nerr)
	}
	cerr := classifyHTTPError(status, `{"message":"target upstream busy"}`, "查询账户", cfg.Cookie)
	if cerr.Kind == errKindPolicyBlocked || !cerr.isRetryable() || cerr.Status != http.StatusServiceUnavailable {
		t.Fatalf("目标站 503 应与网关未装配区分（目标 5xx 可重试）: %+v", cerr)
	}
}
