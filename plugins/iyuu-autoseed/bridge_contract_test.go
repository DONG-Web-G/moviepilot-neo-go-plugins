package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/iyuu-autoseed/internal/downloader"
)

func newIYUUShortUDSClient(t *testing.T, prefix string, handler http.Handler) *pluginsdk.HostClient {
	t.Helper()
	var ln net.Listener
	var sockPath string
	for attempt := 0; attempt < 10; attempt++ {
		sockPath = filepath.Join(os.TempDir(), fmt.Sprintf("%s_%d_%d.sock", prefix, os.Getpid(), time.Now().UnixNano()%1000000+int64(attempt)))
		l, err := net.Listen("unix", sockPath)
		if err == nil {
			ln = l
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if ln == nil {
		t.Skip("当前环境不支持 Unix domain socket，跳过宿主桥集成测试")
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
		_ = os.Remove(sockPath)
	})
	return pluginsdk.NewHostClient(sockPath, "test-token")
}

// TestIYUUHybridLookupAndCandidates 验证宿主快照候选 hash 参与目标查重。
func TestIYUUHybridLookupAndCandidates(t *testing.T) {
	v1 := strings.Repeat("a", 40)
	v2full := strings.Repeat("b", 64)
	v2trunc := v2full[:40]
	tm := map[string]any{
		"hash":        v2trunc,
		"infohash_v1": v1,
		"infohash_v2": v2full,
		"name":        "hybrid",
		"progress":    100,
		"raw_state":   "stalledUP",
		"state":       "stalled",
	}
	tr, ok := hostTorrentFromMap(tm)
	if !ok {
		t.Fatal("hostTorrentFromMap 解析失败")
	}
	tgt := &targetDownloader{Name: "qb5", Type: "qbittorrent", Torrents: []downloader.Torrent{tr}}
	r := &v247Runtime{}
	exists, got, complete := r.lookupTargetExisting(tgt, strings.ToUpper(v1))
	if !complete || !exists || got.Hash != v2trunc {
		t.Fatalf("应按 infohash_v1 命中目标并返回主索引 hash %s，实际 exists=%v hash=%s", v2trunc, exists, got.Hash)
	}
	// 64 位纯 v2 hash 截断形式同样应命中
	v3full := strings.Repeat("c", 64)
	tr2 := downloader.Torrent{Hash: "d" + strings.Repeat("e", 39), AltHashes: []string{v3full}}
	if !torrentMatchesHash(tr2, v3full[:40]) {
		t.Fatal("64 位 v2 hash 应展开前 40 位截断候选")
	}
}

// TestIYUUAPINetFetchBridgeAndFallback 覆盖 NetFetch 代发成功、403 未授权回退直连并禁用、缺 no_redirect 能力回退、非 IYUU 域名直连四种场景。
func TestIYUUAPINetFetchBridgeAndFallback(t *testing.T) {
	var directHits int32
	directSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&directHits, 1)
		if r.Header.Get("token") != "tok-123" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":401,"msg":"bad token"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"from":"direct"}}`))
	}))
	defer directSrv.Close()

	var otherHits int32
	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&otherHits, 1)
		_, _ = w.Write([]byte(`{"code":0,"data":{"from":"other"}}`))
	}))
	defer otherSrv.Close()

	oldBase := iyuuBaseURL
	iyuuBaseURL = directSrv.URL
	defer func() { iyuuBaseURL = oldBase }()

	makeMockHost := func(mode string, mu *sync.Mutex, nfCalls *int, lastReq *pluginsdk.NetFetchRequest) *pluginsdk.HostClient {
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Path == "/host/v1/capabilities":
				_ = json.NewEncoder(w).Encode(pluginsdk.HostCapabilitiesResponse{
					Features:           []string{pluginsdk.HostFeatureNetFetch, pluginsdk.HostFeatureNetFetchNoRedirect},
					GrantedPermissions: []string{pluginsdk.PermNetFetch},
				})
			case r.URL.Path == "/host/v1/net/fetch":
				*nfCalls++
				var req pluginsdk.NetFetchRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				*lastReq = req
				if mode == "forbid" {
					w.WriteHeader(http.StatusForbidden)
					_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "message": "permission net:fetch not granted"})
					return
				}
				_ = json.NewEncoder(w).Encode(pluginsdk.NetFetchResponse{
					StatusCode: http.StatusOK,
					Headers:    map[string]string{"Content-Type": "application/json"},
					Body:       `{"code":0,"data":{"from":"netfetch"}}`,
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		})
		return newIYUUShortUDSClient(t, "iyuu-nf", handler)
	}

	var mu sync.Mutex

	// 1. NetFetch 成功代发：走桥、带 token、禁止重定向、UseProxy=true，直连 0 次。
	var nfCalls1 int
	var last1 pluginsdk.NetFetchRequest
	p1 := NewPlugin()
	p1.host = makeMockHost("ok", &mu, &nfCalls1, &last1)
	p1.hostFeatures = map[string]bool{
		strings.ToLower(pluginsdk.HostFeatureNetFetch):           true,
		strings.ToLower(pluginsdk.HostFeatureNetFetchNoRedirect): true,
	}
	cli1 := &http.Client{Timeout: iyuuHTTPTimeout, Transport: &iyuuAPINetFetchTransport{p: p1}}
	var out1 map[string]any
	if err := iyuuReq(context.Background(), cli1, "tok-123", http.MethodPost, "/reseed/index/index", map[string]any{"hashes": []string{"a"}}, &out1); err != nil {
		t.Fatalf("NetFetch 代发请求失败: %v", err)
	}
	if out1["from"] != "netfetch" || atomic.LoadInt32(&directHits) != 0 {
		t.Fatalf("应使用 NetFetch 响应，实际 out=%v directHits=%d", out1, directHits)
	}
	if (last1.Headers["token"] != "tok-123" && last1.Headers["Token"] != "tok-123") || !last1.UseProxy || last1.FollowRedirects == nil || *last1.FollowRedirects {
		t.Fatalf("NetFetch 请求参数不符: %+v", last1)
	}
	if last1.TimeoutSeconds <= 0 || last1.TimeoutSeconds > 30 {
		t.Fatalf("NetFetch TimeoutSeconds 应在 1..30 之间: %d", last1.TimeoutSeconds)
	}

	// 2. 同一 Transport 发往非 IYUU 官方源（如 PT 站点取种链接）必须直连，绝不走 NetFetch 泄漏 token。
	var outOther map[string]any
	reqOther, _ := http.NewRequest(http.MethodGet, otherSrv.URL+"/download.php?id=1", nil)
	respOther, err := cli1.Do(reqOther)
	if err != nil {
		t.Fatalf("非 IYUU 请求直连失败: %v", err)
	}
	_ = respOther.Body.Close()
	_ = outOther
	if atomic.LoadInt32(&otherHits) != 1 || nfCalls1 != 1 {
		t.Fatalf("非 IYUU URL 不应进入 NetFetch: otherHits=%d nfCalls=%d", otherHits, nfCalls1)
	}

	// 3. 桥返回 403（权限未获用户授权）：当次回退直连成功，后续不再尝试 NetFetch。
	var nfCalls2 int
	var last2 pluginsdk.NetFetchRequest
	p2 := NewPlugin()
	p2.host = makeMockHost("forbid", &mu, &nfCalls2, &last2)
	p2.hostFeatures = map[string]bool{
		strings.ToLower(pluginsdk.HostFeatureNetFetch):           true,
		strings.ToLower(pluginsdk.HostFeatureNetFetchNoRedirect): true,
	}
	cli2 := &http.Client{Timeout: iyuuHTTPTimeout, Transport: &iyuuAPINetFetchTransport{p: p2}}
	for i := 0; i < 2; i++ {
		var out map[string]any
		if err := iyuuReq(context.Background(), cli2, "tok-123", http.MethodPost, "/reseed/index/index", map[string]any{}, &out); err != nil {
			t.Fatalf("403 回退直连后请求应成功: %v", err)
		}
		if out["from"] != "direct" {
			t.Fatalf("403 后应回退直连结果，实际 %v", out)
		}
	}
	if nfCalls2 != 1 {
		t.Fatalf("首次 403 后应禁用 NetFetch，桥调用次数应为 1，实际 %d", nfCalls2)
	}
	if got := atomic.LoadInt32(&directHits); got != 2 {
		t.Fatalf("两次请求均应直连，directHits=%d", got)
	}

	// 4. 宿主不支持 no_redirect 能力：直接走直连（防 token 重定向泄漏），桥 NetFetch 调用 0 次。
	var nfCalls3 int
	var last3 pluginsdk.NetFetchRequest
	p3 := NewPlugin()
	p3.host = makeMockHost("ok", &mu, &nfCalls3, &last3)
	p3.hostFeatures = map[string]bool{strings.ToLower(pluginsdk.HostFeatureNetFetch): true}
	cli3 := &http.Client{Timeout: iyuuHTTPTimeout, Transport: &iyuuAPINetFetchTransport{p: p3}}
	var out3 map[string]any
	if err := iyuuReq(context.Background(), cli3, "tok-123", http.MethodGet, "/reseed/sites/index", nil, &out3); err != nil {
		t.Fatalf("缺少 no_redirect 时直连应成功: %v", err)
	}
	if nfCalls3 != 0 {
		t.Fatalf("缺少 no_redirect 能力时不应调用 NetFetch，实际 %d", nfCalls3)
	}
}

// TestDeadCleanRoutesAndActionContract 验证 /dead-clean 在 HandleAction 与 ServeProxyHTTP 中一致可达且返回明确消息。
func TestDeadCleanRoutesAndActionContract(t *testing.T) {
	p := NewPlugin() // 默认 Enabled=false, DeleteMissing=false

	resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/dead-clean", Method: http.MethodPost})
	if resp == nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("HandleAction /dead-clean 状态异常: %+v", resp)
	}
	var body map[string]any
	if err := json.Unmarshal(resp.Body, &body); err != nil {
		t.Fatalf("HandleAction 响应非 JSON: %v", err)
	}
	if body["success"] != true {
		t.Fatalf("HandleAction /dead-clean success 应为 true: %v", body)
	}

	rec := httptest.NewRecorder()
	p.ServeProxyHTTP(rec, httptest.NewRequest(http.MethodPost, "/dead-clean", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("ServeProxyHTTP /dead-clean 应返回 200，实际 %d (%s)", rec.Code, rec.Body.String())
	}
	var pbody map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &pbody); err != nil || pbody["success"] != true {
		t.Fatalf("ServeProxyHTTP /dead-clean envelope 异常: %s", rec.Body.String())
	}
	msg, _ := pbody["message"].(string)
	if !strings.Contains(msg, "未开启") && !strings.Contains(msg, "未启用") {
		t.Fatalf("未开启清理开关时应返回明确说明，实际 %q", msg)
	}

	// 运行锁占用时不报错也不并发执行。
	p.mu.Lock()
	p.cfg.Enabled = true
	p.cfg.DeleteMissing = true
	p.mu.Unlock()
	if !p.runMu.TryLock() {
		t.Fatal("获取 runMu 失败")
	}
	defer p.runMu.Unlock()
	msg2, err := p.runDeadCleanMessage(context.Background())
	if err != nil || !strings.Contains(msg2, "跳过") {
		t.Fatalf("runMu 占用时应返回跳过消息，实际 (%q, %v)", msg2, err)
	}
}

// TestIYUUConfigCASPreserveHiddenKeys 验证 IYUU 保存部分配置时保留隐藏旧配置键与未知键，并在 CAS 412 后重试。
func TestIYUUConfigCASPreserveHiddenKeys(t *testing.T) {
	mu := sync.Mutex{}
	stored := map[string]any{
		"enabled":              false,
		"token":                "old-token",
		"cookiecloud_password": "secret-pass",
		"site_passkeys":        "a.com|pk",
		"custom_future_key":    42,
	}
	rev := uint64(3)
	conflicts := 1
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			w.Header().Set("X-Config-Revision", fmt.Sprint(rev))
			_ = json.NewEncoder(w).Encode(stored)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		if conflicts > 0 {
			conflicts--
			rev++
			w.Header().Set("X-Config-Revision", fmt.Sprint(rev))
			w.WriteHeader(http.StatusPreconditionFailed)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "message": "conflict"})
			return
		}
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		for k, v := range body {
			stored[k] = v
		}
		rev++
		w.Header().Set("X-Config-Revision", fmt.Sprint(rev))
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
	})
	host := newIYUUShortUDSClient(t, "iyuucas", handler)
	p := NewPlugin()
	p.host = host
	p.cfg.Token = "old-token"
	p.cfg.CookieCloudPassword = "secret-pass"
	p.cfg.SitePasskeys = "a.com|pk"

	if err := p.saveConfig(context.Background(), map[string]any{"token": "new-token"}); err != nil {
		t.Fatalf("saveConfig 失败: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if stored["token"] != "new-token" || stored["cookiecloud_password"] != "secret-pass" || stored["site_passkeys"] != "a.com|pk" || stored["custom_future_key"] != float64(42) {
		t.Fatalf("CAS 合并后键值不符: %v", stored)
	}
	if conflicts != 0 {
		t.Fatalf("预期发生并恢复了 1 次 412 冲突，剩余冲突计数 %d", conflicts)
	}
}

// TestIYUUAPINetFetchTargetSite403AndGuards 验证：
//  1. 目标站返回 403 时宿主外层 HTTP 200 + NetFetchResponse.StatusCode=403（err=nil），transport 必须原样返回 403，
//     绝不误判为桥权限拒绝而禁用 NetFetch 或回退直连重打一次。
//  2. 请求体超过桥 1MB 安全阈值（>512KB）时不发桥请求，直接走直连且完整不截断。
func TestIYUUAPINetFetchTargetSite403AndGuards(t *testing.T) {
	oldBase := iyuuBaseURL
	iyuuBaseURL = "https://2025.iyuu.cn"
	defer func() { iyuuBaseURL = oldBase }()

	var nfCalls int
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/host/v1/net/fetch" {
			nfCalls++
			_ = json.NewEncoder(w).Encode(pluginsdk.NetFetchResponse{
				StatusCode: http.StatusForbidden, ContentType: "application/json",
				Body: `{"code":403,"message":"target site auth failed"}`,
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	host := newIYUUShortUDSClient(t, "iyuu-nf403", handler)
	p := NewPlugin()
	p.host = host
	p.hostFeatures = map[string]bool{
		strings.ToLower(pluginsdk.HostFeatureNetFetch):           true,
		strings.ToLower(pluginsdk.HostFeatureNetFetchNoRedirect): true,
	}

	fallbackCalls := 0
	var fallbackBodyLen int
	fallbackRT := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		fallbackCalls++
		b, _ := io.ReadAll(req.Body)
		fallbackBodyLen = len(b)
		return &http.Response{
			StatusCode: http.StatusOK, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(`{"from":"direct"}`)), Request: req,
		}, nil
	})
	tr := &iyuuAPINetFetchTransport{p: p, fallback: fallbackRT}

	req, _ := http.NewRequest(http.MethodPost, iyuuBaseURL+"/reseed/index/index", strings.NewReader(`{"a":1}`))
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("目标站 403 不应产生 transport error: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(b), "target site auth failed") {
		t.Fatalf("应原样返回目标站 403 与响应体，实际 status=%d body=%s", resp.StatusCode, string(b))
	}
	if p.iyuuNetFetchDisabled {
		t.Fatal("目标站 403 绝不能禁用宿主 NetFetch")
	}
	if fallbackCalls != 0 {
		t.Fatalf("目标站 403 不应回退直连重试，fallbackCalls=%d", fallbackCalls)
	}

	// 大请求体直接走直连并完整读取（>512KB）。
	bigBody := strings.Repeat("x", maxNetFetchBridgeBodyBytes+1234)
	bigReq, _ := http.NewRequest(http.MethodPost, iyuuBaseURL+"/reseed/index/index", strings.NewReader(bigBody))
	bigResp, err := tr.RoundTrip(bigReq)
	if err != nil {
		t.Fatalf("大 body 直连回退失败: %v", err)
	}
	_ = bigResp.Body.Close()
	if nfCalls != 1 {
		t.Fatalf("超限 body 不应发送到 NetFetch 桥，nfCalls=%d", nfCalls)
	}
	if fallbackCalls != 1 || fallbackBodyLen != len(bigBody) {
		t.Fatalf("超限 body 直连必须完整不截断，fallbackCalls=%d len=%d want=%d", fallbackCalls, fallbackBodyLen, len(bigBody))
	}
}

// TestIYUUConfigPatchRejectsNonCASFallback 验证 IYUU CAS 保存遇缺失 revision/PUT 400 时直接报错，不回退非 CAS ConfigSave。
func TestIYUUConfigPatchRejectsNonCASFallback(t *testing.T) {
	for _, mode := range []string{"missing_revision", "put_400"} {
		t.Run(mode, func(t *testing.T) {
			uncondPuts := 0
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet {
					if mode != "missing_revision" {
						w.Header().Set("X-Config-Revision", "9")
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"token": "keep"})
					return
				}
				if mode == "put_400" && r.Header.Get("If-Match") != "" {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "message": "bad header"})
					return
				}
				uncondPuts++
				_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
			})
			host := newIYUUShortUDSClient(t, "iyuu-nocas", handler)
			err := persistConfigPatch(context.Background(), host, map[string]any{"enabled": true}, map[string]any{"enabled": true})
			if err == nil || uncondPuts != 0 {
				t.Fatalf("%s: 应报错且不发生非 CAS 保存，err=%v uncondPuts=%d", mode, err, uncondPuts)
			}
		})
	}
}
