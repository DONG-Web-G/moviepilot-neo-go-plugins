package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// startR2HostBridge 在 Unix Socket 上模拟宿主桥 HTTP 契约，返回真实 SDK HostClient。
func startR2HostBridge(t *testing.T, mux http.Handler) *pluginsdk.HostClient {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "b.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix socket: %v", err)
	}
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return pluginsdk.NewHostClient(sock, "test-plugin-token")
}

func newR2BaseBridgeMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/host/v1/capabilities", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"core_version": "1.0.19",
			"api_version":  1,
			"features":     []string{pluginsdk.HostFeatureNetFetch, pluginsdk.HostFeatureNetFetchNoRedirect},
		})
	})
	mux.HandleFunc("/host/v1/kv/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"found":false}`))
			return
		}
		_, _ = w.Write([]byte(`{"success":true}`))
	})
	mux.HandleFunc("/host/v1/config", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true}`))
	})
	return mux
}

func TestR2NotifyHTTP200SuccessFalseFailsWebhookAndRetry(t *testing.T) {
	mux := newR2BaseBridgeMux()
	var notifyOK atomic.Bool
	notifyOK.Store(false)
	mux.HandleFunc("/host/v1/notify/send", func(w http.ResponseWriter, _ *http.Request) {
		// 宿主真实契约：SendMessage 渠道未匹配/失败时仍返回外层 HTTP 200 + Success:false。
		w.Header().Set("Content-Type", "application/json")
		if !notifyOK.Load() {
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "message": "未匹配到启用的通知渠道"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "message": "ok"})
	})
	host := startR2HostBridge(t, mux)

	p := newWebhookPlugin(t, host, nil)
	p.mu.Lock()
	p.webhookForumUserID = 12345
	p.mu.Unlock()

	// 1) postMessage 必须将 Success:false 转为 error；sendNotification 不得报「已提交」。
	if err := p.postMessage(context.Background(), "t", "body", "", "", false); err == nil {
		t.Fatal("HTTP 200 + Success:false 必须返回 error，否则日志误报已投递")
	}
	if got := p.sendNotification(context.Background(), "t", "body"); got != "提交失败（详见错误日志）" {
		t.Fatalf("sendNotification 投递失败状态串错误: %s", got)
	}

	// 2) 论坛 webhook 投递失败返回 500 且不记幂等键，渠道恢复后同一事件可重试成功。
	ctx := context.Background()
	req := validWebhookRequest("integration.webhook.test", map[string]any{"notification": map[string]any{"id": "evt-r2-sf-1"}})
	code, payload := p.handleForumWebhook(ctx, req)
	if code != http.StatusInternalServerError || payload["detail"] != "通知投递失败" {
		t.Fatalf("Success:false 时 webhook 应返回 500 让论坛重试，实际: %d %v", code, payload)
	}
	p.webhookLock.Lock()
	deliveryRows := len(p.webhookDeliveries)
	p.webhookLock.Unlock()
	if deliveryRows != 0 {
		t.Fatal("投递失败不应写入 webhook_deliveries 幂等记录")
	}

	notifyOK.Store(true)
	code, payload = p.handleForumWebhook(ctx, req)
	if code != http.StatusOK || payload["message"] != "通知已提交" {
		t.Fatalf("渠道恢复后同一事件重试应成功: %d %v", code, payload)
	}
}

func TestR2DoNetFetchOuter503VsTarget503ViaRealSDK(t *testing.T) {
	mux := newR2BaseBridgeMux()
	var mode atomic.Value
	var calls atomic.Int32
	mode.Store("outer503")
	mux.HandleFunc("/host/v1/net/fetch", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req pluginsdk.NetFetchRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.FollowRedirects == nil || *req.FollowRedirects {
			t.Errorf("必须下发 FollowRedirects=false: %+v", req)
		}
		w.Header().Set("Content-Type", "application/json")
		if mode.Load() == "outer503" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"success":false,"message":"bridge gateway unavailable"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(pluginsdk.NetFetchResponse{
			StatusCode:  http.StatusServiceUnavailable,
			ContentType: "application/json",
			Body:        `{"message":"forum busy"}`,
		})
	})
	host := startR2HostBridge(t, mux)
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	p.sleepFn = func(_ time.Duration) {}

	// 外层 503：归类 apiKindHost，不进入传输重试（仅请求 1 次）。
	_, aerr := p.doNetFetch(context.Background(), host, apiTransportRequest{
		Method: http.MethodGet, URL: "https://fengchao.test/api/integrations/moviepilot/v1/me",
	})
	if aerr == nil || aerr.Kind != apiKindHost || !strings.Contains(aerr.Message, "外网代发网关未配置") {
		t.Fatalf("外层 503 应归类 apiKindHost 网关未配置: %+v", aerr)
	}
	calls.Store(0)
	_, ferr := p.forumRequest(context.Background(), http.MethodGet, pathMe, nil)
	if ferr == nil {
		t.Fatal("外层 503 forumRequest 应失败")
	}
	if calls.Load() != 1 {
		t.Fatalf("apiKindHost 网关未装配不得重试，实际请求次数=%d", calls.Load())
	}

	// 目标站真实 503：外层 HTTP 200，StatusCode=503 透传，不被误判为网关未配置。
	mode.Store("target503")
	resp, nerr := p.doNetFetch(context.Background(), host, apiTransportRequest{
		Method: http.MethodGet, URL: "https://fengchao.test/api/integrations/moviepilot/v1/me",
	})
	if nerr != nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("目标站 503 应通过 NetFetchResponse.StatusCode 返回: resp=%+v err=%v", resp, nerr)
	}
}

func TestR2ManualCheckinSkippedReportsBusyAndKeepsRetry(t *testing.T) {
	host := newFakeHost()
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	p.mu.Lock()
	p.currentRetry = 2
	p.history = []map[string]any{{"status": "历史记录"}}
	p.mu.Unlock()
	p.signinMu.Lock()
	defer p.signinMu.Unlock()

	rr := httptest.NewRecorder()
	p.ServeProxyHTTP(rr, httptest.NewRequest(http.MethodPost, "/fengchao_checkin", strings.NewReader(`{}`)))
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析响应: %v body=%s", err, rr.Body.String())
	}
	if body["success"] != false || !strings.Contains(pyStr(body["message"]), "正在执行") {
		t.Fatalf("锁占用应明确提示已有任务正在执行，而非笼统签到失败: %v", body)
	}
	data, _ := body["data"].(map[string]any)
	if data["skipped"] != true {
		t.Fatalf("应标记 skipped=true: %v", body)
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.currentRetry != 2 || len(p.history) != 1 {
		t.Fatalf("跳过的任务不得清零 currentRetry 或写历史: retry=%d hist=%d", p.currentRetry, len(p.history))
	}
}
