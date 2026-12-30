package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/torrent-transfer/internal/downloader"
)

func newShortUDSClient(t *testing.T, prefix string, handler http.Handler) *pluginsdk.HostClient {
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

// TestTorrentSnapshotCandidateHashes 验证宿主快照 infohash_v1/v2 被纳入候选身份，
// 且 state 优先读 raw_state、progress 按 0-100 归一化。
func TestTorrentSnapshotCandidateHashes(t *testing.T) {
	v1 := strings.Repeat("a", 40)
	v2full := strings.Repeat("b", 64)
	v2trunc := v2full[:40]
	snap := pluginsdk.DownloaderSnapshot{
		Name: "qb5",
		Type: "qbittorrent",
		Torrents: []map[string]any{
			{
				"hash":        v2trunc,
				"infohash_v1": v1,
				"infohash_v2": v2full,
				"name":        "hybrid",
				"state":       "stalled",
				"raw_state":   "checkingUP",
				"progress":    50,
				"completed":   false,
				"save_path":   "D:\\Downloads\\",
			},
		},
	}
	ts := torrentsFromSnapshot(snap)
	if len(ts) != 1 {
		t.Fatalf("expected 1 torrent, got %d", len(ts))
	}
	tr := ts[0]
	if tr.State != "checkingUP" {
		t.Fatalf("raw_state 应优先于归一化 state，实际 %q", tr.State)
	}
	if tr.Progress < 0.499 || tr.Progress > 0.501 {
		t.Fatalf("progress 应归一化为 0.5，实际 %v", tr.Progress)
	}
	cands := torrentHashCandidates(tr)
	cset := map[string]bool{}
	for _, c := range cands {
		cset[c] = true
	}
	for _, want := range []string{v1, v2full, v2trunc} {
		if !cset[want] {
			t.Fatalf("候选 hash 缺少 %s（实际 %v）", want, cands)
		}
	}

	states := buildTargetSnapshots([]pluginsdk.DownloaderSnapshot{snap})
	if _, ok := states["qb5"].states[v1]; !ok {
		t.Fatal("buildTargetSnapshots 未按 infohash_v1 建立索引")
	}
}

// TestRunTransferHybridPrecheckUsesAltHashes 验证跨下载器 Hybrid 预检：
// 源种子主 hash 为 v1、目标 qB5 主 hash 为截断 v2 时，应识别目标已存在而不重复调用 TransferTorrent。
func TestRunTransferHybridPrecheckUsesAltHashes(t *testing.T) {
	host, mock := newTTMockHost(t)
	v1 := strings.Repeat("a", 40)
	v2full := strings.Repeat("b", 64)
	v2trunc := v2full[:40]
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{
			Name: "src-qb", Type: "qbittorrent",
			Torrents: []map[string]any{
				{"hash": v1, "name": "Movie", "state": "stalled", "raw_state": "stalledUP", "progress": 100, "completed": true, "save_path": "/downloads", "tags": []string{"keep"}, "added_on": 1700000100},
			},
		},
		{
			Name: "dst-tr", Type: "transmission",
			Torrents: []map[string]any{
				{"hash": v2trunc, "infohash_v1": v1, "infohash_v2": v2full, "name": "Movie", "state": "seeding", "raw_state": "seeding", "progress": 100, "completed": true, "save_path": "/downloads"},
			},
		},
	}
	p := NewPlugin()
	p.host = host
	p.cfg.Enabled = true
	p.cfg.FromDownloader = "src-qb"
	p.cfg.ToDownloader = "dst-tr"
	p.cfg.FromType = "qbittorrent"
	p.cfg.ToType = "transmission"
	p.cfg.NoLabels = ""
	p.cfg.TransferEmptyLabel = true

	msg, err := p.runTransfer(context.Background())
	if err != nil {
		t.Fatalf("runTransfer 失败: %v", err)
	}
	mock.mu.Lock()
	defer mock.mu.Unlock()
	if len(mock.transferReqs) != 0 {
		t.Fatalf("目标已通过 infohash_v1 存在，不应重复转种，实际发起 %d 次 TransferTorrent", len(mock.transferReqs))
	}
	if !strings.Contains(msg, "已存在跳过 1 个") {
		t.Fatalf("预期按已存在跳过 1 个，消息: %s", msg)
	}
}

// TestTransferViaHostDetailedHybridRecheckedFalseTargetHash 验证 Hybrid 目标 hash 在重检补偿失败时仍被保留。
func TestTransferViaHostDetailedHybridRecheckedFalseTargetHash(t *testing.T) {
	host, mock := newTTMockHost(t)
	v1 := strings.Repeat("c", 40)
	v2full := strings.Repeat("d", 64)
	v2trunc := v2full[:40]
	mock.onTransfer = func(m *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 200, pluginsdk.TransferTorrentResponse{
			Success: true, Hash: v2trunc, Rechecked: false,
			Message: "种子已添加至目标下载器 dst，但触发 recheck 失败: rpc busy",
		}
	}
	mock.onControl = func(req pluginsdk.ControlTorrentsRequest) (int, any) {
		return 500, map[string]any{"success": false, "message": "busy"}
	}
	p := NewPlugin()
	cfg := Config{FromDownloader: "src", ToDownloader: "dst", ToType: "qbittorrent"}
	exists, got, warn, err := p.transferViaHostDetailed(context.Background(), strings.ToUpper(v1), host, cfg, nil, downloader.AddOptions{FileName: v1 + ".torrent"})
	if err != nil || exists || got != v2trunc || warn == "" {
		t.Fatalf("Hybrid 部分成功应返回目标主 hash 与告警且不判失败，实际 (%v,%q,%q,%v)", exists, got, warn, err)
	}
}

// TestPersistConfigPatchCASAndMerge 验证 CAS 冲突重试、未知键保留与未修改字段不覆盖并发写入。
func TestPersistConfigPatchCASAndMerge(t *testing.T) {
	mu := sync.Mutex{}
	stored := map[string]any{
		"enabled":      true,
		"cron":         "0 2 * * *",
		"from_host":    "http://legacy-qb:8080",
		"external_key": "origin",
	}
	rev := uint64(1)
	putCount := 0

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/host/v1/config" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("X-Config-Revision", fmt.Sprint(rev))
			w.Header().Set("ETag", fmt.Sprintf(`"%d"`, rev))
			_ = json.NewEncoder(w).Encode(stored)
		case http.MethodPut:
			putCount++
			// 第一次 PUT 模拟并发写入：外部入口把 external_key 改为 external-v2 并推进版本。
			if putCount == 1 {
				stored["external_key"] = "external-v2"
				stored["cron"] = "0 3 * * *"
				rev++
				w.Header().Set("X-Config-Revision", fmt.Sprint(rev))
				w.WriteHeader(http.StatusPreconditionFailed)
				_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "message": "config revision conflict"})
				return
			}
			cond := strings.Trim(r.Header.Get("If-Match"), `"`)
			if cond != fmt.Sprint(rev) {
				w.WriteHeader(http.StatusPreconditionFailed)
				_ = json.NewEncoder(w).Encode(map[string]any{"success": false})
				return
			}
			var body map[string]any
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			for k, v := range body {
				stored[k] = v
			}
			rev++
			w.Header().Set("X-Config-Revision", fmt.Sprint(rev))
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
	host := newShortUDSClient(t, "ttcas", handler)

	p := NewPlugin()
	p.host = host
	p.cfg.Enabled = true
	p.cfg.Cron = "0 2 * * *"
	p.cfg.FromHost = "http://legacy-qb:8080"
	// body 只显式修改 enabled=false；cron 未被本次修改，应保留外部并发修改后的 "0 3 * * *"。
	if err := p.saveConfig(context.Background(), map[string]any{"enabled": false}); err != nil {
		t.Fatalf("saveConfig 失败: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if putCount != 2 {
		t.Fatalf("预期首次 412 冲突后重试共 2 次 PUT，实际 %d", putCount)
	}
	if stored["external_key"] != "external-v2" {
		t.Fatalf("并发写入的未知键被覆盖: %v", stored["external_key"])
	}
	if stored["cron"] != "0 3 * * *" {
		t.Fatalf("未修改字段不应被旧内存快照覆盖，实际 cron=%v", stored["cron"])
	}
	if stored["enabled"] != false {
		t.Fatalf("本次修改的 enabled 未生效: %v", stored["enabled"])
	}
}

// TestPersistConfigPatchRejectsNonCASFallback 验证仅走 CAS：缺失 revision 或 PUT 400 时绝不回退无条件 ConfigSave。
func TestPersistConfigPatchRejectsNonCASFallback(t *testing.T) {
	for _, mode := range []string{"missing_revision", "put_400", "get_500"} {
		t.Run(mode, func(t *testing.T) {
			uncondSaves := 0
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet {
					if mode == "get_500" {
						w.WriteHeader(http.StatusInternalServerError)
						_ = json.NewEncoder(w).Encode(map[string]any{"success": false})
						return
					}
					if mode != "missing_revision" {
						w.Header().Set("X-Config-Revision", "7")
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"external_key": "keep"})
					return
				}
				if mode == "put_400" && r.Header.Get("If-Match") != "" {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "message": "bad If-Match"})
					return
				}
				uncondSaves++
				_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
			})
			host := newShortUDSClient(t, "ttcas_"+mode, handler)
			err := persistConfigPatch(context.Background(), host, map[string]any{"enabled": true}, map[string]any{"enabled": true, "cron": "0 1 * * *"})
			if err == nil {
				t.Fatalf("%s: 应返回错误而非静默回退整表保存", mode)
			}
			if uncondSaves != 0 {
				t.Fatalf("%s: 不应发生非 CAS 整表保存，实际 %d 次", mode, uncondSaves)
			}
		})
	}
}

// TestPersistConfigPatchNonConflictErrorSurfaces 验证权限错误不盲目无条件重试覆盖。
func TestPersistConfigPatchNonConflictErrorSurfaces(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			w.Header().Set("X-Config-Revision", "5")
			_ = json.NewEncoder(w).Encode(map[string]any{"enabled": false})
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "message": "permission denied"})
	})
	host := newShortUDSClient(t, "tt403", handler)
	err := persistConfigPatch(context.Background(), host, map[string]any{"enabled": true}, map[string]any{"enabled": true})
	if err == nil || (!errors.Is(err, pluginsdk.ErrForbidden) && !pluginsdk.IsHostStatus(err, http.StatusForbidden)) {
		t.Fatalf("403 错误应直接返回，实际 %v", err)
	}
}

// TestTTPathMappingCrossSeparator 验证反斜杠与尾斜杠路径映射边界。
func TestTTPathMappingCrossSeparator(t *testing.T) {
	mappings, err := compilePathMappings("D:\\BT\\Movies\\\n/downs/", "E:\\Pool\\Movies\n/downloads")
	if err != nil {
		t.Fatalf("compilePathMappings: %v", err)
	}
	if len(mappings) != 2 {
		t.Fatalf("expected 2 mappings, got %d", len(mappings))
	}
	var matched *pathMapping
	for i := range mappings {
		if isUnderPath("d:/x", mappings[i].From) {
			_ = i
		}
		if isUnderPath("D:\\BT\\Movies\\Sub", mappings[i].From) {
			matched = &mappings[i]
			break
		}
	}
	if matched == nil || applyPathMapping("D:\\BT\\Movies\\Sub\\A.mkv", *matched) != "E:/Pool/Movies/Sub/A.mkv" {
		t.Fatalf("跨分隔符路径映射不符: %+v", matched)
	}
}
