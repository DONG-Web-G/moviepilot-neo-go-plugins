package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// ---------------- R3：宿主 #632 文件勾选快照字段（downloader.file_selection.v1） ----------------

func TestR3HostTorrentFromMapFileSelectionFields(t *testing.T) {
	base := func(extra map[string]any) map[string]any {
		m := map[string]any{
			"hash": strings.Repeat("a", 40), "name": "pack", "progress": 100.0,
			"state": "seeding", "raw_state": "seeding", "completed": true,
			"total_size": int64(3000), "added_on": int64(1700000000),
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	cases := []struct {
		name      string
		extra     map[string]any
		wantKnown bool
		wantValue bool
	}{
		{name: "has_unwanted_files=true", extra: map[string]any{"has_unwanted_files": true, "selected_size": int64(2000), "all_files_complete": false}, wantKnown: true, wantValue: true},
		{name: "has_unwanted_files=false", extra: map[string]any{"has_unwanted_files": false, "selected_size": int64(3000), "all_files_complete": true}, wantKnown: true, wantValue: false},
		{name: "qB .pad hybrid resolved complete (effective total = selected)", extra: map[string]any{"has_unwanted_files": false, "selected_size": int64(3000), "all_files_complete": true}, wantKnown: true, wantValue: false},
		{name: "selected_size only omitted fail-safe: no inference", extra: map[string]any{"selected_size": int64(2000)}, wantKnown: false, wantValue: false},
		{name: "selected_size zero omitted fail-safe: no inference", extra: map[string]any{"selected_size": int64(0)}, wantKnown: false, wantValue: false},
		{name: "no file selection fields", extra: nil, wantKnown: false, wantValue: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr, ok := hostTorrentFromMap(base(tc.extra))
			if !ok {
				t.Fatal("hostTorrentFromMap failed")
			}
			if tr.HasUnwantedFilesKnown != tc.wantKnown || tr.HasUnwantedFiles != tc.wantValue {
				t.Fatalf("HasUnwantedFiles known=%v value=%v, want known=%v value=%v", tr.HasUnwantedFilesKnown, tr.HasUnwantedFiles, tc.wantKnown, tc.wantValue)
			}
		})
	}
}

// 上游 2.47 auto_seed 对 qB 源按 total_size != completed 排除拆包（部分勾选）种子；
// #632/#633 后宿主快照 completed 为布尔完成态，改用准确的 has_unwanted_files 还原该判定：
// 显式 true 才排除；字段省略（如 qB effectiveTotal 尚未解析的 Fail-Safe 场景）保持未知不排除，
// 避免把含 .pad 的完整 Hybrid 种子误杀；TR 源与普通 qB 源仍照常进入 IYUU 查询（qB-only，与上游一致）。
func TestR3ReseedExcludesPartialSelectionQBitSources(t *testing.T) {
	prepareIYUUIntegrationGlobals(t)

	normalQBit := fmt.Sprintf("%040x", 9101)
	partialFlag := fmt.Sprintf("%040x", 9102)
	partialSize := fmt.Sprintf("%040x", 9103)
	normalTR := fmt.Sprintf("%040x", 9104)

	qbTorrents := []map[string]any{
		{"hash": normalQBit, "name": "normal", "progress": 100.0, "state": "uploading", "save_path": "/downloads", "size": int64(2 << 30), "completed": true, "total_size": int64(2 << 30), "has_unwanted_files": false, "all_files_complete": true},
		{"hash": partialFlag, "name": "partial-flag", "progress": 100.0, "state": "uploading", "save_path": "/downloads", "size": int64(2 << 30), "completed": true, "total_size": int64(3 << 30), "selected_size": int64(2 << 30), "has_unwanted_files": true, "all_files_complete": false},
		{"hash": partialSize, "name": "partial-size", "progress": 100.0, "state": "seeding", "save_path": "/downloads", "size": int64(2 << 30), "completed": true, "total_size": int64(3 << 30), "selected_size": int64(2 << 30)},
	}
	trTorrents := []map[string]any{
		{"hash": normalTR, "name": "tr-normal", "progress": 100.0, "state": "seeding", "save_path": "/downloads", "size": int64(2 << 30), "completed": true, "total_size": int64(3 << 30), "selected_size": int64(2 << 30), "has_unwanted_files": true, "all_files_complete": false},
	}

	var mu sync.Mutex
	var queried []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/reseed/sites/index":
			_, _ = w.Write([]byte(`{"code":0,"data":{"sites":[{"id":1,"site":"pt.example","base_url":"pt.example"}]}}`))
		case "/reseed/sites/reportExisting":
			_, _ = w.Write([]byte(`{"code":0,"data":{"sid_sha1":"sid"}}`))
		case "/reseed/index/index":
			var payload struct {
				Hash string `json:"hash"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			var hashes []string
			_ = json.Unmarshal([]byte(payload.Hash), &hashes)
			mu.Lock()
			queried = append(queried, hashes...)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	oldBase := iyuuBaseURL
	iyuuBaseURL = srv.URL
	defer func() { iyuuBaseURL = oldBase }()

	cliHost, mock := newMockHostClient(t)
	mock.mu.Lock()
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "qb", Type: "qbittorrent", Torrents: qbTorrents},
		{Name: "tr", Type: "transmission", Torrents: trTorrents},
	}
	mock.mu.Unlock()

	p := NewPlugin()
	p.mu.Lock()
	p.host = cliHost
	p.cfg.Enabled = true
	p.cfg.Token = "iyuu-token"
	p.cfg.HostDownloaders = "qb,tr"
	p.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := p.runReseed(ctx); err != nil {
		t.Fatalf("runReseed failed: %v", err)
	}

	mu.Lock()
	got := append([]string(nil), queried...)
	mu.Unlock()
	seen := map[string]bool{}
	for _, h := range got {
		seen[strings.ToLower(h)] = true
	}
	if !seen[normalQBit] {
		t.Fatalf("normal qB source must be queried, got %v", got)
	}
	if !seen[normalTR] {
		t.Fatalf("TR source must still be queried (upstream exclusion is qB-only), got %v", got)
	}
	if seen[partialFlag] {
		t.Fatalf("has_unwanted_files=true partial qB source must be excluded like upstream total_size!=completed, got %v", got)
	}
	if !seen[partialSize] {
		t.Fatalf("qB source with omitted has_unwanted_files (Fail-Safe unknown) must not be excluded, got %v", got)
	}
}

// 宿主安全策略拒绝（ErrPolicyBlocked，如 SSRF/字面私网/非标端口拦截）不是权限/能力问题：
// 插件必须按单次失败节流记录并回退直连，不能永久禁用 NetFetch 或误报“未授权”
// （#615 已由宿主 PR #629 修复，UseProxy 且配置代理时域名目标不再本地 DNS 预解析）。
func TestR3NetFetchPolicyBlockedKeepsBridgeEnabled(t *testing.T) {
	var directHits int32
	directSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&directHits, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"from":"direct"}}`))
	}))
	defer directSrv.Close()

	oldBase := iyuuBaseURL
	iyuuBaseURL = directSrv.URL
	defer func() { iyuuBaseURL = oldBase }()

	var mu sync.Mutex
	var nfCalls int
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/host/v1/capabilities":
			_ = json.NewEncoder(w).Encode(pluginsdk.HostCapabilitiesResponse{
				Features:           []string{pluginsdk.HostFeatureNetFetch, pluginsdk.HostFeatureNetFetchNoRedirect},
				GrantedPermissions: []string{pluginsdk.PermNetFetch},
			})
		case "/host/v1/net/fetch":
			nfCalls++
			// 与宿主 host_bridge writeBridgePolicyDenied 一致：403 + policy 拒绝原因头。
			w.Header().Set(pluginsdk.HeaderHostRejectReason, pluginsdk.HostRejectReasonPolicy)
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "message": "SSRF 安全策略拦截：目标地址解析失败"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	host := newIYUUShortUDSClient(t, "iyuu-nfpol", handler)

	p := NewPlugin()
	p.host = host
	p.hostFeatures = map[string]bool{
		strings.ToLower(pluginsdk.HostFeatureNetFetch):           true,
		strings.ToLower(pluginsdk.HostFeatureNetFetchNoRedirect): true,
	}
	cli := &http.Client{Timeout: iyuuHTTPTimeout, Transport: &iyuuAPINetFetchTransport{p: p}}

	for i := 0; i < 2; i++ {
		var out map[string]any
		if err := iyuuReq(context.Background(), cli, "tok-123", http.MethodPost, "/reseed/index/index", map[string]any{}, &out); err != nil {
			t.Fatalf("round %d: policy-blocked fallback to direct should succeed: %v", i+1, err)
		}
		if out["from"] != "direct" {
			t.Fatalf("round %d: expected direct fallback result, got %v", i+1, out)
		}
	}
	p.mu.RLock()
	disabled := p.iyuuNetFetchDisabled
	p.mu.RUnlock()
	if disabled {
		t.Fatal("policy-blocked 403 must not permanently disable NetFetch bridge")
	}
	mu.Lock()
	calls := nfCalls
	mu.Unlock()
	if calls != 2 {
		t.Fatalf("bridge should be retried after policy-blocked 403, got %d calls", calls)
	}
	if atomic.LoadInt32(&directHits) != 2 {
		t.Fatalf("both requests should fall back to direct once, directHits=%d", atomic.LoadInt32(&directHits))
	}
}
