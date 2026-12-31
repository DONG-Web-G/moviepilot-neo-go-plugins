package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// mockBridge 模拟宿主 /host/v1/* 能力桥（仅实现本插件实际调用的端点），用于验证真实 HostClient 的线协议。
type mockBridge struct {
	mu        sync.Mutex
	token     string
	kv        map[string]json.RawMessage
	config    map[string]any
	configRev int
	fetches   []pluginsdk.NetFetchRequest
	caps      *pluginsdk.HostCapabilitiesResponse
	fetchResp []*pluginsdk.NetFetchResponse
	fetchHits int
	fetchLag  time.Duration
}

func writeBridgeJSON(w http.ResponseWriter, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(payload)
}

func startMockBridge(t *testing.T, token string) (*mockBridge, string, func()) {
	t.Helper()
	dir, err := os.MkdirTemp("", "meow-bridge-")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	sock := filepath.Join(dir, "host.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		_ = os.RemoveAll(dir)
		t.Skipf("当前平台不支持 Unix Socket 监听: %v", err)
	}
	b := &mockBridge{
		token: token,
		kv:    map[string]json.RawMessage{},
		caps: &pluginsdk.HostCapabilitiesResponse{
			CoreVersion: "v2.0.0-go", APIVersion: 1,
			Features:           []string{pluginsdk.HostFeatureNetFetch, pluginsdk.HostFeatureCapabilitiesEndpoint, pluginsdk.HostFeatureLibraryLite},
			GrantedPermissions: []string{pluginsdk.PermMetadataRead, pluginsdk.PermNetFetch, pluginsdk.PermNotifyRead, pluginsdk.PermKVRead, pluginsdk.PermKVWrite, pluginsdk.PermConfigRead, pluginsdk.PermConfigWrite},
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/host/v1/", func(w http.ResponseWriter, r *http.Request) {
		tok := r.Header.Get(pluginsdk.HeaderPluginToken)
		if tok == "" {
			tok = r.Header.Get(pluginsdk.HeaderMPPluginToken)
		}
		if tok != token {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "message": "bad token"})
			return
		}
		switch {
		case r.URL.Path == "/host/v1/capabilities":
			b.mu.Lock()
			caps := b.caps
			b.mu.Unlock()
			writeBridgeJSON(w, caps)
		case strings.HasPrefix(r.URL.Path, "/host/v1/kv/"):
			key := strings.TrimPrefix(r.URL.Path, "/host/v1/kv/")
			b.mu.Lock()
			defer b.mu.Unlock()
			switch r.Method {
			case http.MethodGet:
				raw, ok := b.kv[key]
				if !ok {
					writeBridgeJSON(w, map[string]any{"found": false, "value": nil})
					return
				}
				writeBridgeJSON(w, map[string]any{"found": true, "value": raw})
			case http.MethodPut:
				var body struct {
					Value json.RawMessage `json:"value"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				b.kv[key] = body.Value
				writeBridgeJSON(w, map[string]any{"success": true})
			case http.MethodDelete:
				delete(b.kv, key)
				writeBridgeJSON(w, map[string]any{"success": true})
			default:
				w.WriteHeader(http.StatusMethodNotAllowed)
			}
		case r.URL.Path == "/host/v1/config" && r.Method == http.MethodGet:
			b.mu.Lock()
			cfg := make(map[string]any, len(b.config))
			for k, v := range b.config {
				cfg[k] = v
			}
			rev := b.configRev
			b.mu.Unlock()
			w.Header().Set("X-Config-Revision", strconv.Itoa(rev))
			w.Header().Set("ETag", fmt.Sprintf(`"cfg-rev-%d"`, rev))
			writeBridgeJSON(w, cfg)
		case r.URL.Path == "/host/v1/config" && r.Method == http.MethodPut:
			var cfg map[string]any
			if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			b.mu.Lock()
			cur := b.configRev
			cond := strings.TrimSpace(r.Header.Get("If-Match"))
			etag := fmt.Sprintf(`"cfg-rev-%d"`, cur)
			if cond != "" && cond != etag && cond != strconv.Itoa(cur) {
				b.mu.Unlock()
				w.Header().Set("X-Config-Revision", strconv.Itoa(cur))
				w.Header().Set("ETag", etag)
				w.WriteHeader(http.StatusPreconditionFailed)
				writeBridgeJSON(w, map[string]any{"success": false, "message": "config revision conflict", "current_revision": strconv.Itoa(cur)})
				return
			}
			b.config = cfg
			b.configRev++
			next := b.configRev
			b.mu.Unlock()
			w.Header().Set("X-Config-Revision", strconv.Itoa(next))
			w.Header().Set("ETag", fmt.Sprintf(`"cfg-rev-%d"`, next))
			writeBridgeJSON(w, map[string]any{"success": true})
		case r.URL.Path == "/host/v1/net/fetch":
			var req pluginsdk.NetFetchRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			b.mu.Lock()
			b.fetches = append(b.fetches, req)
			lag := b.fetchLag
			var resp *pluginsdk.NetFetchResponse
			if b.fetchHits < len(b.fetchResp) {
				resp = b.fetchResp[b.fetchHits]
			}
			b.fetchHits++
			b.mu.Unlock()
			if lag > 0 {
				select {
				case <-time.After(lag):
				case <-r.Context().Done():
					return
				}
			}
			if resp == nil {
				resp = &pluginsdk.NetFetchResponse{StatusCode: 200, ContentType: "application/json", Body: `{"status":200,"data":true,"msg":"ok"}`}
			}
			writeBridgeJSON(w, resp)
		default:
			_, _ = io.Copy(io.Discard, r.Body)
			writeBridgeJSON(w, map[string]any{"success": true})
		}
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	cleanup := func() {
		_ = srv.Close()
		_ = ln.Close()
		_ = os.RemoveAll(dir)
	}
	return b, sock, cleanup
}

func (b *mockBridge) fetchList() []pluginsdk.NetFetchRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]pluginsdk.NetFetchRequest(nil), b.fetches...)
}

func TestRealHostClientBridgeFlow(t *testing.T) {
	const token = "test-plugin-token-123"
	bridge, sock, cleanup := startMockBridge(t, token)
	defer cleanup()

	client := pluginsdk.NewHostClient(sock, token)
	p := newPlugin()
	ctx := context.Background()

	resp, err := p.Init(ctx, client, pluginsdk.InitRequest{
		PluginID: manifestID, StorageNamespace: manifestID, Superuser: "admin", CoreVersion: "v2.0.0-go",
		Config:       map[string]any{"enabled": true, "server": "https://api.chuckfang.com", "nickname": "neo"},
		HostFeatures: []string{pluginsdk.HostFeatureCapabilitiesEndpoint, pluginsdk.HostFeatureNetFetch},
	})
	if err != nil || resp == nil || !resp.OK || !resp.Enabled {
		t.Fatalf("Init 失败: resp=%+v err=%v", resp, err)
	}
	if !p.capsKnown || !p.granted[pluginsdk.PermNetFetch] || p.coreVersion != "v2.0.0-go" {
		t.Fatalf("能力探测结果异常: capsKnown=%v features=%v granted=%v", p.capsKnown, p.features, p.granted)
	}
	if p.capabilityBlockReason() != "" {
		t.Fatalf("具备 net.fetch 与 metadata:read 时不应被拦截: %s", p.capabilityBlockReason())
	}
	if !p.asyncEvents || p.queue == nil {
		t.Fatalf("Init 后应启用异步事件队列")
	}
	defer func() { _ = p.Stop(context.Background()) }()

	// 1) /test 经真实 HostClient → NetFetch 发送
	out := okJSON(t, p.HandleAction(ctx, actionReq("/test", "POST", nil)))
	if out["success"] != true {
		t.Fatalf("/test 失败: %v", out)
	}
	fetches := bridge.fetchList()
	if len(fetches) != 1 {
		t.Fatalf("宿主 net/fetch 收到 %d 次请求, want 1", len(fetches))
	}
	fr := fetches[0]
	if fr.Method != "POST" || !strings.HasPrefix(fr.URL, "https://api.chuckfang.com/neo?") || !strings.Contains(fr.URL, "msgType=html") || fr.UseProxy || fr.TimeoutSeconds != 10 {
		t.Fatalf("net/fetch 请求异常: %+v", fr)
	}
	if fr.Headers["Content-Type"] != "application/json" {
		t.Fatalf("缺少 Content-Type: %+v", fr.Headers)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(fr.Body), &payload); err != nil {
		t.Fatalf("请求体不是合法 JSON: %v", err)
	}
	if payload["title"] != "MoviePilot 图文排版测试" || payload["category"] != "插件" {
		t.Fatalf("测试卡片载荷异常: %v", payload)
	}

	// 2) KV 已通过 HostClient 持久化 history / stats
	bridge.mu.Lock()
	histRaw, hasHist := bridge.kv[kvKeyHistory]
	statsRaw, hasStats := bridge.kv[kvKeyStats]
	bridge.mu.Unlock()
	if !hasHist || !hasStats {
		t.Fatalf("KV 缺少 history/stats: %v", bridge.kv)
	}
	var persisted []HistoryItem
	if err := json.Unmarshal(histRaw, &persisted); err != nil || len(persisted) != 1 || !persisted[0].OK {
		t.Fatalf("KV history 异常: %v %+v", err, persisted)
	}
	var persistedStats Stats
	if err := json.Unmarshal(statsRaw, &persistedStats); err != nil || persistedStats.Success != 1 {
		t.Fatalf("KV stats 异常: %v %+v", err, persistedStats)
	}

	// 3) GET /history 经真实 KVGet 读取
	hd := okJSON(t, p.HandleAction(ctx, actionReq("/history", "GET", nil)))["data"].(map[string]any)
	if len(hd["history"].([]any)) != 1 {
		t.Fatalf("/history 行数异常: %v", hd)
	}

	// 4) 异步事件：OnEvent 必须立即返回（宿主投递硬超时 2s），推送在 worker 中完成
	bridge.mu.Lock()
	bridge.fetchLag = 250 * time.Millisecond
	bridge.mu.Unlock()
	start := time.Now()
	if err := p.OnEvent(ctx, noticeEvent(map[string]any{"mtype": "订阅", "title": "异步通知", "text": "worker 已处理"})); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 150*time.Millisecond {
		t.Fatalf("OnEvent 应立即返回，实际耗时 %s", elapsed)
	}
	deadline := time.Now().Add(3 * time.Second)
	var rows []any
	for {
		hd = okJSON(t, p.HandleAction(ctx, actionReq("/history", "GET", nil)))["data"].(map[string]any)
		rows = hd["history"].([]any)
		if len(rows) >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("异步事件未被 worker 处理（fetches=%d rows=%d）", len(bridge.fetchList()), len(rows))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(rows) != 2 || rows[0].(map[string]any)["title"] != "异步通知" || rows[0].(map[string]any)["category"] != "订阅" {
		t.Fatalf("异步通知记录异常: %v", rows)
	}

	// 5) 保存配置经 ConfigSave 落到宿主
	bridge.mu.Lock()
	bridge.fetchLag = 0
	bridge.mu.Unlock()
	out = okJSON(t, p.HandleAction(ctx, actionReq("/config", "POST", map[string]any{
		"enabled": true, "server": "https://api.chuckfang.com", "nickname": "neo", "render_mode": "rich", "test_on_save": false,
	})))
	if out["success"] != true {
		t.Fatalf("保存配置失败: %v", out)
	}
	bridge.mu.Lock()
	saved := bridge.config
	bridge.mu.Unlock()
	if saved["render_mode"] != "rich" || saved["nickname"] != "neo" || saved["card_width"] != float64(260) {
		t.Fatalf("宿主保存的配置异常: %v", saved)
	}
	if p.config().RenderMode != "rich" {
		t.Fatalf("内存配置未同步: %+v", p.config())
	}

	// 6) 停止后 worker 退出
	_ = p.Stop(context.Background())
}

func TestRealHostClientPersistenceAcrossRestart(t *testing.T) {
	const token = "restart-token"
	bridge, sock, cleanup := startMockBridge(t, token)
	defer cleanup()
	client := pluginsdk.NewHostClient(sock, token)
	ctx := context.Background()
	cfg := map[string]any{"enabled": true, "server": "https://api.chuckfang.com", "nickname": "neo"}

	p1 := newPlugin()
	if _, err := p1.Init(ctx, client, pluginsdk.InitRequest{Config: cfg, HostFeatures: []string{pluginsdk.HostFeatureNetFetch}}); err != nil {
		t.Fatal(err)
	}
	if out := okJSON(t, p1.HandleAction(ctx, actionReq("/test", "POST", nil))); out["success"] != true {
		t.Fatalf("首次测试失败: %v", out)
	}
	if out := okJSON(t, p1.HandleAction(ctx, actionReq("/send", "POST", map[string]any{"title": "手动", "text": "正文"}))); out["success"] != true {
		t.Fatalf("手动发送失败: %v", out)
	}
	_ = p1.Stop(ctx)

	// 重启后的新实例应从宿主 KV 恢复历史与统计
	p2 := newPlugin()
	if _, err := p2.Init(ctx, client, pluginsdk.InitRequest{Config: cfg, HostFeatures: []string{pluginsdk.HostFeatureNetFetch}}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p2.Stop(ctx) }()
	hd := okJSON(t, p2.HandleAction(ctx, actionReq("/history", "GET", nil)))["data"].(map[string]any)
	if len(hd["history"].([]any)) != 2 {
		t.Fatalf("重启后历史未恢复: %v", hd["history"])
	}
	stats := hd["stats"].(map[string]any)
	if stats["success"].(float64) != 2 || stats["failed"].(float64) != 0 || stats["today"].(float64) != 2 {
		t.Fatalf("重启后统计未恢复: %v", stats)
	}
	// 两步清空经真实 KVDelete 生效
	if out := okJSON(t, p2.HandleAction(ctx, actionReq("/history/clear", "POST", nil))); out["success"] != true {
		t.Fatalf("登记清空失败: %v", out)
	}
	if out := okJSON(t, p2.HandleAction(ctx, actionReq("/history/clear/confirm", "POST", nil))); out["success"] != true {
		t.Fatalf("确认清空失败: %v", out)
	}
	bridge.mu.Lock()
	_, pendingExists := bridge.kv[kvKeyPendingClear]
	bridge.mu.Unlock()
	if pendingExists {
		t.Fatalf("清空后宿主 KV 仍残留待确认键")
	}
	hd = okJSON(t, p2.HandleAction(ctx, actionReq("/history", "GET", nil)))["data"].(map[string]any)
	if len(hd["history"].([]any)) != 0 || hd["stats"].(map[string]any)["total"].(float64) != 0 {
		t.Fatalf("清空后状态异常: %v", hd)
	}
}
