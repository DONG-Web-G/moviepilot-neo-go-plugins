package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/torrent-transfer/internal/downloader"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/torrent-transfer/internal/webui"
)

// ---------------- Unix Socket Mock 宿主桥 ----------------

type ttMockHost struct {
	mu sync.Mutex

	kv      map[string]json.RawMessage
	kvPuts  map[string]int
	snaps   []pluginsdk.DownloaderSnapshot
	listCnt int

	addReqs       []pluginsdk.AddTorrentRequest
	controlReqs   []pluginsdk.ControlTorrentsRequest
	deleteReqs    []pluginsdk.DeleteTorrentRequest
	transferReqs  []pluginsdk.TransferTorrentRequest
	configSaves   []map[string]any
	failConfigN   int // 接下来前 N 次 ConfigSave 返回 500
	configRev     int
	storedConfig  map[string]any
	notifyReqs    []pluginsdk.NotifyMessageRequest
	notifyFail    bool
	extraFeatures []string

	onControl  func(req pluginsdk.ControlTorrentsRequest) (int, any)
	onAdd      func(req pluginsdk.AddTorrentRequest) (int, any)
	onDelete   func(req pluginsdk.DeleteTorrentRequest) (int, any)
	onTransfer func(m *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any)
}

func (m *ttMockHost) handler() http.Handler {
	writeJSON := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/host/v1/kv/"):
			key, _ := url.PathUnescape(strings.TrimPrefix(r.URL.Path, "/host/v1/kv/"))
			if m.kv == nil {
				m.kv = map[string]json.RawMessage{}
			}
			if m.kvPuts == nil {
				m.kvPuts = map[string]int{}
			}
			switch r.Method {
			case http.MethodGet:
				raw, ok := m.kv[key]
				if !ok {
					writeJSON(w, 200, map[string]any{"key": key, "found": false})
					return
				}
				writeJSON(w, 200, map[string]any{"key": key, "found": true, "value": raw})
				return
			case http.MethodPut:
				var body struct {
					Value json.RawMessage `json:"value"`
				}
				rawBody, _ := io.ReadAll(r.Body)
				if err := json.Unmarshal(rawBody, &body); err != nil {
					writeJSON(w, 400, map[string]any{"success": false, "message": err.Error()})
					return
				}
				m.kv[key] = body.Value
				m.kvPuts[key]++
				writeJSON(w, 200, map[string]any{"success": true})
				return
			}
		case r.URL.Path == "/host/v1/config":
			if m.configRev <= 0 {
				m.configRev = 1
			}
			if m.storedConfig == nil {
				m.storedConfig = map[string]any{}
			}
			switch r.Method {
			case http.MethodGet:
				w.Header().Set("X-Config-Revision", strconv.Itoa(m.configRev))
				writeJSON(w, 200, m.storedConfig)
				return
			case http.MethodPut:
				cond := strings.Trim(strings.TrimSpace(r.Header.Get("If-Match")), `"`)
				if cond == "" || cond != strconv.Itoa(m.configRev) {
					w.Header().Set("X-Config-Revision", strconv.Itoa(m.configRev))
					writeJSON(w, http.StatusPreconditionFailed, map[string]any{"success": false, "message": "config revision conflict"})
					return
				}
				if m.failConfigN > 0 {
					m.failConfigN--
					writeJSON(w, 500, map[string]any{"success": false, "message": "mock config save failed"})
					return
				}
				var cfg map[string]any
				_ = json.NewDecoder(r.Body).Decode(&cfg)
				m.storedConfig = cfg
				m.configRev++
				m.configSaves = append(m.configSaves, cfg)
				w.Header().Set("X-Config-Revision", strconv.Itoa(m.configRev))
				writeJSON(w, 200, map[string]any{"success": true})
				return
			}
		case r.URL.Path == "/host/v1/downloaders" && r.Method == http.MethodGet:
			m.listCnt++
			snaps := m.snaps
			if snaps == nil {
				snaps = []pluginsdk.DownloaderSnapshot{}
			}
			writeJSON(w, 200, map[string]any{"downloaders": snaps})
			return
		case r.URL.Path == "/host/v1/capabilities" && r.Method == http.MethodGet:
			feats := append([]string{pluginsdk.HostFeatureDownloaderDeleteGuard}, m.extraFeatures...)
			writeJSON(w, 200, pluginsdk.HostCapabilitiesResponse{Features: feats})
			return
		case r.URL.Path == "/host/v1/downloaders/add" && r.Method == http.MethodPost:
			var req pluginsdk.AddTorrentRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			m.addReqs = append(m.addReqs, req)
			if m.onAdd != nil {
				code, payload := m.onAdd(req)
				writeJSON(w, code, payload)
				return
			}
			writeJSON(w, 200, pluginsdk.AddTorrentResponse{Success: true, Downloader: req.Downloader})
			return
		case r.URL.Path == "/host/v1/downloaders/control" && r.Method == http.MethodPost:
			var req pluginsdk.ControlTorrentsRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			m.controlReqs = append(m.controlReqs, req)
			if m.onControl != nil {
				code, payload := m.onControl(req)
				writeJSON(w, code, payload)
				return
			}
			writeJSON(w, 200, pluginsdk.ControlTorrentsResponse{Success: true, Downloader: req.Downloader, Action: req.Action, Affected: len(req.Hashes)})
			return
		case r.URL.Path == "/host/v1/downloaders/delete" && r.Method == http.MethodPost:
			var req pluginsdk.DeleteTorrentRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			m.deleteReqs = append(m.deleteReqs, req)
			if m.onDelete != nil {
				code, payload := m.onDelete(req)
				writeJSON(w, code, payload)
				return
			}
			writeJSON(w, 200, pluginsdk.DeleteTorrentResponse{Deleted: true, Message: "ok"})
			return
		case r.URL.Path == "/host/v1/downloaders/transfer" && r.Method == http.MethodPost:
			var req pluginsdk.TransferTorrentRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			m.transferReqs = append(m.transferReqs, req)
			if m.onTransfer != nil {
				code, payload := m.onTransfer(m, req)
				writeJSON(w, code, payload)
				return
			}
			writeJSON(w, 200, pluginsdk.TransferTorrentResponse{Success: true, Rechecked: req.Recheck, SourceDownloader: req.SourceDownloader, TargetDownloader: req.TargetDownloader, SourceHash: req.Hash, Hash: req.Hash})
			return
		case r.URL.Path == "/host/v1/notify/send":
			var req pluginsdk.NotifyMessageRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			m.notifyReqs = append(m.notifyReqs, req)
			if m.notifyFail {
				writeJSON(w, 200, map[string]any{"success": false, "message": "no channel matched"})
				return
			}
			writeJSON(w, 200, map[string]any{"success": true})
			return
		}
		writeJSON(w, 404, map[string]any{"success": false, "message": "unexpected path: " + r.URL.Path})
	})
}

func newTTMockHost(t *testing.T) (*pluginsdk.HostClient, *ttMockHost) {
	t.Helper()
	// Windows Unix socket sun_path 长度限制约 108 字节，使用短文件名避免 t.TempDir() 超长。
	var sockPath string
	var ln net.Listener
	for attempt := 0; attempt < 10; attempt++ {
		sockPath = filepath.Join(os.TempDir(), fmt.Sprintf("tt3_%d_%d.sock", os.Getpid(), time.Now().UnixNano()%1000000+int64(attempt)))
		l, err := net.Listen("unix", sockPath)
		if err == nil {
			ln = l
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if ln == nil {
		t.Skipf("当前环境不支持 Unix domain socket，跳过宿主桥集成测试")
	}
	m := &ttMockHost{}
	srv := &http.Server{Handler: m.handler()}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
		_ = os.Remove(sockPath)
	})
	return pluginsdk.NewHostClient(sockPath, "test-token"), m
}

func ttHash(n int) string {
	return fmt.Sprintf("%040x", n+0x1000)
}

func ttTargetSnap(name string, torrents ...map[string]any) pluginsdk.DownloaderSnapshot {
	return pluginsdk.DownloaderSnapshot{Name: name, Type: "qbittorrent", Torrents: torrents}
}

func ttSeedState(hash, rawState string, progress float64, completed bool) map[string]any {
	return map[string]any{
		"hash":      hash,
		"name":      "n-" + hash[:6],
		"progress":  progress,
		"state":     "seeding",
		"raw_state": rawState,
		"completed": completed,
		"added_on":  1700000000,
	}
}

func countKV(t *testing.T, m *ttMockHost, key string) []byte {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, ok := m.kv[key]
	if !ok {
		return nil
	}
	return append([]byte(nil), raw...)
}

// ---------------- Cron / RuntimeStatus 契约 ----------------

func TestRound3CronJobsAndRuntimeStatusContract(t *testing.T) {
	p := NewPlugin()
	p.cfg.Enabled = true
	p.cfg.Cron = "0 2 * * *"

	jobs := p.cronJobsLocked()
	if len(jobs) != 2 {
		t.Fatalf("expected two cron jobs, got %#v", jobs)
	}
	if jobs[0].ID != "TorrentTransferJob" || jobs[0].Expr != "0 2 * * *" || jobs[0].Action != "/run" {
		t.Fatalf("unexpected run job: %#v", jobs[0])
	}
	if jobs[1].ID != "TorrentTransferCheckJob" || jobs[1].Expr != cronExprCheck || jobs[1].Action != "/recheck" {
		t.Fatalf("unexpected check job: %#v", jobs[1])
	}

	// 显式清空 cron：必须保持非空切片，仅把 run job 的 Expr 置空，check job 保持调度。
	p.applyConfigMap(map[string]any{"cron": ""})
	if p.cfg.Cron != "" {
		t.Fatalf("explicit empty cron should be applied, got %q", p.cfg.Cron)
	}
	jobs = p.cronJobsLocked()
	if len(jobs) != 1 || jobs[0].ID != "TorrentTransferCheckJob" || jobs[0].Expr == "" {
		t.Fatalf("empty cron must keep only check job scheduled: %#v", jobs)
	}
	raw, err := json.Marshal(pluginsdk.InitResponse{OK: true, CronJobs: jobs})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"cron_jobs"`) {
		t.Fatalf("cron_jobs must stay present in serialization: %s", raw)
	}
	var round pluginsdk.HealthResponse
	rawH, _ := json.Marshal(pluginsdk.HealthResponse{OK: true, CronJobs: jobs})
	if err := json.Unmarshal(rawH, &round); err != nil || round.CronJobs == nil || len(round.CronJobs) != 1 {
		t.Fatalf("host deserialization must see non-nil cron_jobs: %+v err=%v", round.CronJobs, err)
	}

	// enabled=false 时 RuntimeStatus 返回完整侧栏 + 非 nil 空 cron 切片（v1.0.15 三态语义显式清空动态 cron）。
	p.applyConfigMap(map[string]any{"enabled": false})
	en, nav, crons := p.RuntimeStatus(context.Background())
	if en {
		t.Fatal("disabled plugin must report enabled=false")
	}
	if len(nav) == 0 {
		t.Fatal("RuntimeStatus must keep sidebar nav even when disabled")
	}
	if crons == nil || len(crons) != 0 {
		t.Fatalf("disabled plugin must return non-nil empty cron slice, got %#v", crons)
	}
	rawDisabled, err := json.Marshal(pluginsdk.InitResponse{OK: true, CronJobs: crons})
	if err != nil || !strings.Contains(string(rawDisabled), `"cron_jobs":[]`) {
		t.Fatalf("disabled cron must serialize as explicit empty array: %s err=%v", rawDisabled, err)
	}

	// enabled=true 且 cron 为空：enabled=true，侧栏完整，仅保留 check job。
	p.applyConfigMap(map[string]any{"enabled": true})
	en, nav, crons = p.RuntimeStatus(context.Background())
	if !en || len(nav) == 0 || len(crons) != 1 || crons[0].ID != "TorrentTransferCheckJob" || crons[0].Expr == "" {
		t.Fatalf("unexpected runtime status with empty cron: en=%v nav=%d crons=%#v", en, len(nav), crons)
	}
}

func TestRound3OnCronDispatchesJobID(t *testing.T) {
	host, mock := newTTMockHost(t)
	p := NewPlugin()
	p.host = host
	p.cfg.Enabled = true
	p.cfg.Cron = "0 2 * * *"
	p.cfg.FromDownloader = "src"
	p.cfg.ToDownloader = "dst"
	mock.snaps = []pluginsdk.DownloaderSnapshot{ttTargetSnap("src"), ttTargetSnap("dst")}

	// check job：即使插件禁用也执行队列检查（无待跟踪项时为零次 ListDownloaders 调用，不触发 runTransfer）。
	p.cfg.Enabled = false
	if err := p.OnCron(context.Background(), "TorrentTransferCheckJob"); err != nil {
		t.Fatalf("check cron should succeed without pending items: %v", err)
	}
	if mock.listCnt != 0 {
		t.Fatalf("empty pending queue must not call ListDownloaders, got %d", mock.listCnt)
	}

	// 主任务 job：禁用或 cron 为空时不得执行转移（不访问宿主下载器列表）。
	if err := p.OnCron(context.Background(), "TorrentTransferJob"); err != nil {
		t.Fatal(err)
	}
	p.cfg.Enabled = true
	p.cfg.Cron = ""
	if err := p.OnCron(context.Background(), "TorrentTransferJob"); err != nil {
		t.Fatal(err)
	}
	if mock.listCnt != 0 {
		t.Fatalf("paused run cron must skip transfer, listCnt=%d", mock.listCnt)
	}
}

// ---------------- 队列迁移与生命周期 ----------------

func TestRound3InitMigratesPendingRemovalSchema(t *testing.T) {
	host, mock := newTTMockHost(t)
	h1 := ttHash(1)
	h2 := ttHash(2)
	oldKV := map[string]any{
		h1 + "|SRC|DST": map[string]any{
			"hash": strings.ToUpper(h1), "name": "n1", "source_downloader": "SRC",
			"target_downloader": "DST", "auto_start": true, "created_at": "2026-01-01 00:00:00",
		},
		"|SRC|DST": map[string]any{"hash": "", "name": "bad"},
		"UPPERKEY": map[string]any{
			"hash": h2, "name": "n2", "source_downloader": " src ", "target_downloader": " dst ",
			"delete_source": true, "schema": 2,
		},
	}
	rawKV, _ := json.Marshal(oldKV)
	mock.kv = map[string]json.RawMessage{kvPendingRemovals: rawKV}

	p := NewPlugin()
	resp, err := p.Init(context.Background(), host, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "from_downloader": "src", "to_downloader": "dst",
	}})
	if err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	if resp == nil || len(resp.CronJobs) != 2 {
		t.Fatalf("Init must return non-empty cron jobs, got %#v", resp)
	}

	p.mu.RLock()
	if len(p.pendingRemovals) != 2 {
		p.mu.RUnlock()
		t.Fatalf("expected 2 migrated entries, got %#v", p.pendingRemovals)
	}
	pr1, ok1 := p.pendingRemovals[h1+"|src|dst"]
	pr2, ok2 := p.pendingRemovals[h2+"|src|dst"]
	p.mu.RUnlock()
	if !ok1 || !ok2 {
		t.Fatalf("keys not normalized: %#v", p.pendingRemovals)
	}
	if pr1.Schema != 3 || !pr1.DeleteSource || !pr1.AutoStart || !pr1.GenerationUnknown {
		t.Fatalf("legacy entry must migrate to Schema=3 generation-unknown DeleteSource=true: %#v", pr1)
	}
	if pr2.DeleteSource != true || pr2.AutoStart {
		t.Fatalf("schema2 entry fields lost: %#v", pr2)
	}
	persisted := countKV(t, mock, kvPendingRemovals)
	if !strings.Contains(string(persisted), `"delete_source":true`) || !strings.Contains(string(persisted), `"schema":3`) {
		t.Fatalf("migrated queue must be persisted back to host KV: %s", persisted)
	}
}

func TestRound3PendingQueueAutoStartAndDeleteSource(t *testing.T) {
	host, mock := newTTMockHost(t)
	p := NewPlugin()
	p.host = host
	p.cfg.Enabled = true
	p.cfg.FromDownloader = "src"
	p.cfg.ToDownloader = "dst"

	hAuto := ttHash(10)
	hBoth := ttHash(11)
	hDel := ttHash(12)
	p.addPendingRemoval(context.Background(), pendingRemoval{Hash: hAuto, Name: "auto", SourceDownloader: "src", TargetDownloader: "dst", AutoStart: true, DeleteSource: false})
	p.addPendingRemoval(context.Background(), pendingRemoval{Hash: hBoth, Name: "both", SourceDownloader: "src", TargetDownloader: "dst", SourceAddedOn: 1700000000, AutoStart: true, DeleteSource: true})
	p.addPendingRemoval(context.Background(), pendingRemoval{Hash: hDel, Name: "del", SourceDownloader: "src", TargetDownloader: "dst", SourceAddedOn: 1700000000, AutoStart: false, DeleteSource: true})

	mock.snaps = []pluginsdk.DownloaderSnapshot{
		ttTargetSnap("dst",
			ttSeedState(hAuto, "pausedUP", 100, true),
			ttSeedState(hBoth, "checkingUP", 100, true),
			ttSeedState(hDel, "seeding", 100, true),
		),
	}
	hostTargets := buildTargetSnapshots(mock.snaps)
	removed, removedHashes := p.reconcilePendingRemovals(context.Background(), host, p.cfg, hostTargets, nil, nil)
	if removed != 1 {
		t.Fatalf("expected 1 deleted-source completion, got %d", removed)
	}
	if !removedHashes[hAuto] || !removedHashes[hDel] || removedHashes[hBoth] {
		t.Fatalf("unexpected removedHashes: %#v", removedHashes)
	}
	// 仅 hAuto 被 start；hDel 只删源不 start；hBoth 校验中不动。
	if len(mock.controlReqs) != 1 || mock.controlReqs[0].Downloader != "dst" || mock.controlReqs[0].Action != "start" || len(mock.controlReqs[0].Hashes) != 1 || mock.controlReqs[0].Hashes[0] != hAuto {
		t.Fatalf("unexpected control requests: %#v", mock.controlReqs)
	}
	if len(mock.deleteReqs) != 1 || mock.deleteReqs[0].Downloader != "src" || mock.deleteReqs[0].Hash != hDel || mock.deleteReqs[0].DeleteFiles {
		t.Fatalf("unexpected delete requests: %#v", mock.deleteReqs)
	}
	p.mu.RLock()
	if len(p.pendingRemovals) != 1 {
		p.mu.RUnlock()
		t.Fatalf("only checking entry should remain, got %#v", p.pendingRemovals)
	}
	waiting := p.pendingRemovals[hBoth+"|src|dst"]
	p.mu.RUnlock()
	if waiting.Waits != 1 {
		t.Fatalf("waiting entry should record waits=1, got %#v", waiting)
	}

	// 下一轮 hBoth 完成校验：先 start 再删源。
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		ttTargetSnap("dst",
			ttSeedState(hAuto, "seeding", 100, true),
			ttSeedState(hBoth, "seeding", 100, true),
			ttSeedState(hDel, "seeding", 100, true),
		),
	}
	mock.controlReqs = nil
	mock.deleteReqs = nil
	hostTargets = buildTargetSnapshots(mock.snaps)
	removed, _ = p.reconcilePendingRemovals(context.Background(), host, p.cfg, hostTargets, nil, nil)
	if removed != 1 {
		t.Fatalf("expected hBoth finalized once, got %d", removed)
	}
	if len(mock.controlReqs) != 1 || mock.controlReqs[0].Hashes[0] != hBoth {
		t.Fatalf("hBoth should be started: %#v", mock.controlReqs)
	}
	if len(mock.deleteReqs) != 1 || mock.deleteReqs[0].Hash != hBoth {
		t.Fatalf("hBoth source should be deleted after start: %#v", mock.deleteReqs)
	}
	p.mu.RLock()
	left := len(p.pendingRemovals)
	p.mu.RUnlock()
	if left != 0 {
		t.Fatalf("queue should be empty, got %d", left)
	}
}

func TestRound3PendingQueueMissingAttentionAndTargetError(t *testing.T) {
	host, mock := newTTMockHost(t)
	p := NewPlugin()
	p.host = host
	p.cfg.FromDownloader = "src"
	p.cfg.ToDownloader = "dst"

	hMissing := ttHash(20)
	hTimeout := ttHash(21)
	hErr := ttHash(22)
	hWaitErr := ttHash(23)
	hBadTarget := ttHash(24)
	p.addPendingRemoval(context.Background(), pendingRemoval{Hash: hMissing, Name: "missing", SourceDownloader: "src", TargetDownloader: "dst", AutoStart: true, DeleteSource: true})
	p.addPendingRemoval(context.Background(), pendingRemoval{Hash: hTimeout, Name: "timeout", SourceDownloader: "src", TargetDownloader: "dst", AutoStart: true, DeleteSource: true, Waits: maxPendingWaits - 1})
	p.addPendingRemoval(context.Background(), pendingRemoval{Hash: hErr, Name: "err", SourceDownloader: "src", TargetDownloader: "dst", AutoStart: true, DeleteSource: true})
	p.addPendingRemoval(context.Background(), pendingRemoval{Hash: hWaitErr, Name: "waiterr", SourceDownloader: "src", TargetDownloader: "dst", AutoStart: true, DeleteSource: true})
	p.addPendingRemoval(context.Background(), pendingRemoval{Hash: hBadTarget, Name: "badtarget", SourceDownloader: "src", TargetDownloader: "gone", AutoStart: true, DeleteSource: true})

	mock.snaps = []pluginsdk.DownloaderSnapshot{
		ttTargetSnap("dst",
			ttSeedState(hTimeout, "downloading", 42, false),
			map[string]any{"hash": hErr, "name": "err", "progress": 100.0, "raw_state": "error", "completed": true, "errored": true},
		),
		{Name: "down", Type: "qbittorrent", Error: "connection refused"},
	}
	hostTargets := buildTargetSnapshots(mock.snaps)
	removed, _ := p.reconcilePendingRemovals(context.Background(), host, p.cfg, hostTargets, nil, nil)
	if removed != 0 {
		t.Fatalf("attention/missing entries must never delete source, removed=%d", removed)
	}
	if len(mock.deleteReqs) != 0 || len(mock.controlReqs) != 0 {
		t.Fatalf("no control/delete should happen: control=%#v delete=%#v", mock.controlReqs, mock.deleteReqs)
	}
	p.mu.RLock()
	_, missingStill := p.pendingRemovals[hMissing+"|src|dst"]
	_, timeoutGone := p.pendingRemovals[hTimeout+"|src|dst"]
	_, errGone := p.pendingRemovals[hErr+"|src|dst"]
	_, badGone := p.pendingRemovals[hBadTarget+"|src|dst"]
	p.mu.RUnlock()
	if !missingStill || timeoutGone || errGone || badGone {
		t.Fatalf("unexpected queue membership after attention handling: missingStill=%v timeoutGone=%v errGone=%v badGone=%v", missingStill, timeoutGone, errGone, badGone)
	}

	// 第二次检查仍缺失 -> 移除跟踪且不删源。
	removed, _ = p.reconcilePendingRemovals(context.Background(), host, p.cfg, hostTargets, nil, nil)
	if removed != 0 || len(mock.deleteReqs) != 0 {
		t.Fatalf("missing target must not delete source, removed=%d deletes=%d", removed, len(mock.deleteReqs))
	}
	p.mu.RLock()
	_, missingStill = p.pendingRemovals[hMissing+"|src|dst"]
	p.mu.RUnlock()
	if missingStill {
		t.Fatal("missing target should leave active queue after 2 consecutive misses")
	}

	// 状态变更应可在运行记录中看到对应停止跟踪原因。
	statuses := collectHistoryStatuses(p)
	for _, want := range []string{"目标已缺失停止跟踪", "等待超时停止跟踪", "目标异常停止跟踪", "目标下载器不存在停止跟踪"} {
		found := false
		for _, s := range statuses {
			if s == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("missing history status %q in %v", want, statuses)
		}
	}
}

func collectHistoryStatuses(p *Plugin) []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]string, 0, len(p.history))
	for _, h := range p.history {
		out = append(out, h.Status)
	}
	return out
}

func TestRound3PendingTargetSnapshotErrorKeepsWaiting(t *testing.T) {
	host, mock := newTTMockHost(t)
	p := NewPlugin()
	p.host = host
	h := ttHash(30)
	p.addPendingRemoval(context.Background(), pendingRemoval{Hash: h, Name: "w", SourceDownloader: "src", TargetDownloader: "dst", AutoStart: true, DeleteSource: true})
	mock.snaps = []pluginsdk.DownloaderSnapshot{{Name: "dst", Type: "qbittorrent", Error: "timeout"}}
	hostTargets := buildTargetSnapshots(mock.snaps)
	p.reconcilePendingRemovals(context.Background(), host, p.cfg, hostTargets, nil, nil)
	p.mu.RLock()
	pr, ok := p.pendingRemovals[h+"|src|dst"]
	p.mu.RUnlock()
	if !ok || pr.Waits != 0 || pr.MissingChecks != 0 {
		t.Fatalf("snapshot read error must keep entry untouched: ok=%v %#v", ok, pr)
	}
	if len(mock.deleteReqs) != 0 || len(mock.controlReqs) != 0 {
		t.Fatalf("snapshot read error must not trigger actions")
	}
}

func TestRound3PendingUsesEntryTargetDownloaderNotCurrentConfig(t *testing.T) {
	host, _ := newTTMockHost(t)
	p := NewPlugin()
	p.host = host
	p.cfg.FromDownloader = "src"
	p.cfg.ToDownloader = "newdst"
	h := ttHash(40)
	p.addPendingRemoval(context.Background(), pendingRemoval{Hash: h, Name: "old", SourceDownloader: "src", TargetDownloader: "olddst", SourceAddedOn: 1700000000, AutoStart: true, DeleteSource: true})

	// 当前配置目标 newdst 为空，但条目目标 olddst 已有完整种子；应按条目目标对账，不被当前配置干扰。
	mockSnaps := []pluginsdk.DownloaderSnapshot{
		ttTargetSnap("newdst"),
		ttTargetSnap("olddst", ttSeedState(h, "seeding", 100, true)),
	}
	hostTargets := buildTargetSnapshots(mockSnaps)
	// 故意传入不含该 hash 的当前目标 dstStates，确认宿主模式不会误用 dstStates。
	removed, _ := p.reconcilePendingRemovals(context.Background(), host, p.cfg, hostTargets, map[string]torrentState{}, nil)
	if removed != 1 {
		t.Fatalf("entry should reconcile via its own target downloader, removed=%d", removed)
	}
	if len(hostTargets) != 2 {
		t.Fatalf("expected snapshots for both downloaders")
	}
}

// ---------------- 转移错误回查 / 批量落盘 / 面板 ----------------

func TestRound3TransferViaHostDetailedRecheckedFalseSemantics(t *testing.T) {
	host, mock := newTTMockHost(t)
	p := NewPlugin()
	cfg := Config{FromDownloader: "src", ToDownloader: "dst", ToType: "qbittorrent"}
	h := ttHash(50)
	dstHash := ttHash(150)

	// 1) 驱动不支持显式 recheck：宿主 HTTP 200 + Success:true + Rechecked:false + 提示 Message，按正常降级处理且不补发重检。
	mock.onTransfer = func(m *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 200, pluginsdk.TransferTorrentResponse{
			Success: true, Hash: dstHash, Rechecked: false,
			Message: "种子已添加至目标下载器 dst，但目标驱动不支持显式 recheck",
		}
	}
	exists, gotHash, warn, err := p.transferViaHostDetailed(context.Background(), h, host, cfg, nil, downloader.AddOptions{FileName: h + ".torrent"})
	if err != nil || exists || gotHash != dstHash || warn != "" {
		t.Fatalf("unsupported recheck downgrade should be clean success, got (%v,%q,%q,%v)", exists, gotHash, warn, err)
	}
	mock.mu.Lock()
	ctrlN := len(mock.controlReqs)
	mock.mu.Unlock()
	if ctrlN != 0 {
		t.Fatalf("unsupported recheck must not issue extra recheck control, got %d", ctrlN)
	}

	// 2) 真实 recheck 触发失败：HTTP 200 + Success:true + Rechecked:false，补发一次 ControlTorrents recheck 成功即视为收敛。
	mock.transferReqs = nil
	mock.onTransfer = func(m *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 200, pluginsdk.TransferTorrentResponse{
			Success: true, Hash: dstHash, Rechecked: false,
			Message: "种子已添加至目标下载器 dst，但触发 recheck 失败: boom",
		}
	}
	_, gotHash, warn, err = p.transferViaHostDetailed(context.Background(), h, host, cfg, nil, downloader.AddOptions{FileName: h + ".torrent"})
	if err != nil || warn != "" || gotHash != dstHash {
		t.Fatalf("compensated recheck should succeed cleanly, got (%q,%q,%v)", gotHash, warn, err)
	}
	mock.mu.Lock()
	transferN, ctrlN := len(mock.transferReqs), len(mock.controlReqs)
	lastCtrl := mock.controlReqs[ctrlN-1]
	mock.mu.Unlock()
	if transferN != 1 || ctrlN != 1 || lastCtrl.Action != "recheck" || lastCtrl.Hashes[0] != dstHash {
		t.Fatalf("expected 1 transfer and 1 compensating recheck on %s, got transfers=%d ctrls=%#v", dstHash, transferN, lastCtrl)
	}

	// 3) 补发重检也失败：返回 transferWarning 而非 error，不重复入种，且 targetHash 保留目标回执。
	mock.transferReqs = nil
	mock.onControl = func(req pluginsdk.ControlTorrentsRequest) (int, any) {
		return 500, map[string]any{"success": false, "message": "control timeout"}
	}
	exists, gotHash, warn, err = p.transferViaHostDetailed(context.Background(), h, host, cfg, nil, downloader.AddOptions{FileName: h + ".torrent"})
	if err != nil || exists || warn == "" || gotHash != dstHash {
		t.Fatalf("failed compensation must surface warning with partial success, got (%v,%q,%q,%v)", exists, gotHash, warn, err)
	}
	mock.mu.Lock()
	transferN = len(mock.transferReqs)
	mock.mu.Unlock()
	if transferN != 1 {
		t.Fatalf("must never re-invoke TransferTorrent on Rechecked:false, got %d calls", transferN)
	}
}

func TestRound3TransferViaHostOrClientErrors(t *testing.T) {
	host, mock := newTTMockHost(t)
	p := NewPlugin()
	cfg := Config{FromDownloader: "src", ToDownloader: "dst", ToType: "qbittorrent"}
	h := ttHash(51)

	mock.onTransfer = func(m *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 200, pluginsdk.TransferTorrentResponse{Success: false, Message: "boom"}
	}
	if _, _, err := p.transferViaHostOrClient(context.Background(), h, host, cfg, nil, downloader.AddOptions{FileName: h + ".torrent"}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected transfer failure message, got %v", err)
	}
	if len(mock.transferReqs) != 1 || mock.transferReqs[0].Hash != h || !mock.transferReqs[0].Recheck {
		t.Fatalf("qB target without skipverify should request recheck and explicit hash: %#v", mock.transferReqs)
	}

	mock.onTransfer = func(m *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 200, pluginsdk.TransferTorrentResponse{Success: true, AlreadyExists: true}
	}
	exists, _, err := p.transferViaHostOrClient(context.Background(), h, host, cfg, nil, downloader.AddOptions{FileName: h + ".torrent"})
	if err != nil || !exists {
		t.Fatalf("already exists should return (true,nil), got (%v,%v)", exists, err)
	}

	// Transmission 目标不请求 recheck（由 TR 自身校验），避免宿主对不支持驱动报错。
	mock.transferReqs = nil
	cfgTR := Config{FromDownloader: "src", ToDownloader: "tr", ToType: "transmission"}
	mock.onTransfer = func(m *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 200, pluginsdk.TransferTorrentResponse{Success: true}
	}
	if _, _, err := p.transferViaHostOrClient(context.Background(), h, host, cfgTR, nil, downloader.AddOptions{FileName: h + ".torrent"}); err != nil {
		t.Fatal(err)
	}
	if len(mock.transferReqs) != 1 || mock.transferReqs[0].Recheck {
		t.Fatalf("TR target must not request recheck: %#v", mock.transferReqs)
	}

	if _, _, err := p.transferViaHostOrClient(context.Background(), h, nil, Config{}, nil, downloader.AddOptions{}); err == nil {
		t.Fatal("nil host and nil fallback must fail")
	}
}

func TestRound3RunTransferTracksRecheckedFalsePartialSuccessFailClosed(t *testing.T) {
	host, mock := newTTMockHost(t)
	h := ttHash(52)
	srcTorrent := ttSeedState(h, "seeding", 100, true)
	srcTorrent["save_path"] = "/data"
	srcTorrent["tags"] = []any{"电影"}
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{srcTorrent}},
		{Name: "dst", Type: "qbittorrent"},
	}
	mock.onTransfer = func(m *ttMockHost, req pluginsdk.TransferTorrentRequest) (int, any) {
		return 200, pluginsdk.TransferTorrentResponse{
			Success: true, Hash: h, Rechecked: false,
			Message: "种子已添加至目标下载器 dst，但触发 recheck 失败: rpc timeout",
		}
	}
	mock.onControl = func(req pluginsdk.ControlTorrentsRequest) (int, any) {
		return 500, map[string]any{"success": false, "message": "recheck unavailable"}
	}

	p := NewPlugin()
	p.host = host
	p.cfg = Config{
		Enabled: true, FromDownloader: "src", ToDownloader: "dst", ToType: "qbittorrent",
		AutoStart: true, DeleteSource: true, AddTorrentTags: "转移做种",
	}
	msg, err := p.runTransfer(context.Background())
	if err != nil {
		t.Fatalf("runTransfer failed: %v", err)
	}
	if !strings.Contains(msg, "成功 1 个") || !strings.Contains(msg, "失败 0 个") || !strings.Contains(msg, "待跟踪 1 个") {
		t.Fatalf("partial-success transfer should be tracked and counted as success, got %q", msg)
	}
	p.mu.RLock()
	pr, ok := p.pendingRemovals[h+"|src|dst"]
	mock.mu.Lock()
	transferN := len(mock.transferReqs)
	mock.mu.Unlock()
	p.mu.RUnlock()
	if !ok || !pr.AutoStart || !pr.DeleteSource {
		t.Fatalf("pending entry should be queued with AutoStart/DeleteSource: ok=%v %#v", ok, pr)
	}
	if transferN != 1 {
		t.Fatalf("Rechecked:false must not trigger duplicate TransferTorrent, got %d", transferN)
	}
	// 目标尚未 readyToSeed，队列对账不得自动开始或删除源任务（fail-closed）。
	mock.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "src", Type: "qbittorrent", Torrents: []map[string]any{srcTorrent}},
		{Name: "dst", Type: "qbittorrent", Torrents: []map[string]any{ttSeedState(h, "checkingUP", 30, false)}},
	}
	p.reconcilePendingRemovals(context.Background(), host, p.cfg, buildTargetSnapshots(mock.snaps), nil, nil)
	mock.mu.Lock()
	delN := len(mock.deleteReqs)
	startN := 0
	for _, c := range mock.controlReqs {
		if c.Action == "start" {
			startN++
		}
	}
	mock.mu.Unlock()
	if delN != 0 || startN != 0 {
		t.Fatalf("unverified target must not trigger source delete or auto-start: del=%d start=%d", delN, startN)
	}
	hist := countKV(t, mock, kvHistoryKey)
	if !strings.Contains(string(hist), "已转移（入种成功但重检未完成") {
		t.Fatalf("history should record partial-success warning detail: %s", hist)
	}
}

func TestRound3HistoryAndPendingBatchedFlush(t *testing.T) {
	host, mock := newTTMockHost(t)
	p := NewPlugin()
	p.host = host
	ctx := context.Background()

	// addPendingRemoval/record 仅改内存并标脏，不立即 KVSet。
	p.addPendingRemoval(ctx, pendingRemoval{Hash: ttHash(60), Name: "a", SourceDownloader: "src", TargetDownloader: "dst", AutoStart: true})
	p.addPendingRemoval(ctx, pendingRemoval{Hash: ttHash(61), Name: "b", SourceDownloader: "src", TargetDownloader: "dst", AutoStart: true})
	p.record(ctx, HistoryItem{Time: "t1", Name: "a", Hash: ttHash(60), Status: "转移成功"})
	p.record(ctx, HistoryItem{Time: "t2", Name: "b", Hash: ttHash(61), Status: "转移成功"})
	p.record(ctx, HistoryItem{Time: "t3", Name: "c", Hash: ttHash(62), Status: "失败"})
	mock.mu.Lock()
	putsBefore := mock.kvPuts[kvHistoryKey] + mock.kvPuts[kvPendingRemovals]
	mock.mu.Unlock()
	if putsBefore != 0 {
		t.Fatalf("record/addPendingRemoval must not write KV immediately, got %d puts", putsBefore)
	}

	p.flushPendingRemovals(ctx)
	p.flushHistory(ctx)
	mock.mu.Lock()
	histPuts := mock.kvPuts[kvHistoryKey]
	pendPuts := mock.kvPuts[kvPendingRemovals]
	mock.mu.Unlock()
	if histPuts != 1 || pendPuts != 1 {
		t.Fatalf("expected single batched KV put per store, history=%d pending=%d", histPuts, pendPuts)
	}
	var hist []HistoryItem
	if err := json.Unmarshal(countKV(t, mock, kvHistoryKey), &hist); err != nil {
		t.Fatal(err)
	}
	if len(hist) != 3 || hist[0].Name != "c" || hist[2].Name != "a" {
		t.Fatalf("history order wrong: %#v", hist)
	}

	// 再次 flush 不应重复写 KV（非脏无操作）。
	p.flushHistory(ctx)
	p.flushPendingRemovals(ctx)
	mock.mu.Lock()
	if mock.kvPuts[kvHistoryKey] != 1 || mock.kvPuts[kvPendingRemovals] != 1 {
		mock.mu.Unlock()
		t.Fatalf("clean state must not rewrite KV")
	}
	mock.mu.Unlock()

	p.removePendingRemoval(ctx, ttHash(60)+"|src|dst")
	p.flushPendingRemovals(ctx)
	var pend map[string]pendingRemoval
	if err := json.Unmarshal(countKV(t, mock, kvPendingRemovals), &pend); err != nil {
		t.Fatal(err)
	}
	if len(pend) != 1 {
		t.Fatalf("expected 1 pending after removal flush, got %#v", pend)
	}

	if err := p.clearHistory(ctx); err != nil {
		t.Fatal(err)
	}
	var cleared []HistoryItem
	if err := json.Unmarshal(countKV(t, mock, kvHistoryKey), &cleared); err != nil {
		t.Fatal(err)
	}
	if len(cleared) != 0 {
		t.Fatalf("clearHistory must persist empty array, got %#v", cleared)
	}
}

func TestRound3CheckPendingQueueAndActions(t *testing.T) {
	ctx := context.Background()
	p := NewPlugin()
	msg, err := p.checkPendingQueue(ctx)
	if err != nil || !strings.Contains(msg, "没有待跟踪") {
		t.Fatalf("empty queue message mismatch: msg=%q err=%v", msg, err)
	}
	resp := p.HandleAction(ctx, &pluginsdk.ActionRequest{Action: "/recheck", Method: http.MethodPost})
	if resp == nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("recheck action should succeed, got %#v", resp)
	}

	host, mock := newTTMockHost(t)
	p.host = host
	p.cfg.Enabled = true
	p.cfg.FromDownloader = "src"
	p.cfg.ToDownloader = "dst"
	h := ttHash(70)
	p.addPendingRemoval(ctx, pendingRemoval{Hash: h, Name: "ready", SourceDownloader: "src", TargetDownloader: "dst", SourceAddedOn: 1700000000, DeleteSource: true})
	mock.snaps = []pluginsdk.DownloaderSnapshot{ttTargetSnap("dst", ttSeedState(h, "seeding", 100, true))}
	msg, err = p.checkPendingQueue(ctx)
	if err != nil || !strings.Contains(msg, "校验完成删源 1 个") {
		t.Fatalf("checkPendingQueue should finalize ready entry: msg=%q err=%v", msg, err)
	}
	if len(mock.deleteReqs) != 1 || mock.deleteReqs[0].Hash != h {
		t.Fatalf("source should be deleted via host: %#v", mock.deleteReqs)
	}

	// OnCron 走 /recheck job 分支。
	if err := p.OnCron(ctx, "/recheck"); err != nil {
		t.Fatalf("OnCron /recheck failed: %v", err)
	}

	// 无效配置动作与同一实例校验。
	p.cfg.FromDownloader = "same"
	p.cfg.ToDownloader = "same"
	resp = p.HandleAction(ctx, &pluginsdk.ActionRequest{
		Action: "/config", Method: http.MethodPost,
		Body: []byte(`{"enabled":true}`),
	})
	var env struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(resp.Body, &env); err != nil {
		t.Fatal(err)
	}
	if env.Success || !strings.Contains(env.Message, "不能是同一实例") {
		t.Fatalf("same downloader config must fail: %s", resp.Body)
	}
	resp = p.HandleAction(ctx, &pluginsdk.ActionRequest{Action: "/config", Method: http.MethodPost})
	if err := json.Unmarshal(resp.Body, &env); err != nil || env.Success || env.Message == "" {
		t.Fatalf("empty config body must fail: %s", resp.Body)
	}

	// serveProxy /config 对同一实例返回 400。
	req := httptest.NewRequest(http.MethodPost, "/config", strings.NewReader(`{"enabled":true}`))
	rec := httptest.NewRecorder()
	p.ServeProxyHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("same downloader via proxy should return 400, got %d body=%s", rec.Code, rec.Body.String())
	}
	req2 := httptest.NewRequest(http.MethodPost, "/config", strings.NewReader(`null`))
	rec2 := httptest.NewRecorder()
	p.ServeProxyHTTP(rec2, req2)
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("null config body must return 400, got %d", rec2.Code)
	}
}

func TestRound3PendingInvalidHashDroppedWithoutDelete(t *testing.T) {
	host, mock := newTTMockHost(t)
	p := NewPlugin()
	p.host = host
	// 直接写入非法 hash（模拟损坏 KV / 旧版本异常记录），对账应清理且绝不调用删源。
	p.mu.Lock()
	p.pendingRemovals["not-a-hash|src|dst"] = pendingRemoval{
		Schema: 2, Hash: "not-a-hash", Name: "bad", SourceDownloader: "src", TargetDownloader: "dst",
		AutoStart: true, DeleteSource: true,
	}
	p.mu.Unlock()
	mock.snaps = []pluginsdk.DownloaderSnapshot{ttTargetSnap("dst", ttSeedState(ttHash(90), "seeding", 100, true))}
	p.reconcilePendingRemovals(context.Background(), host, p.cfg, buildTargetSnapshots(mock.snaps), nil, nil)
	p.mu.RLock()
	left := len(p.pendingRemovals)
	p.mu.RUnlock()
	if left != 0 {
		t.Fatalf("invalid hash entry should be dropped, left=%d", left)
	}
	if len(mock.deleteReqs) != 0 || len(mock.controlReqs) != 0 {
		t.Fatalf("invalid hash must not trigger host actions: delete=%#v control=%#v", mock.deleteReqs, mock.controlReqs)
	}
	statuses := collectHistoryStatuses(p)
	if len(statuses) == 0 || statuses[0] != "无效Hash停止跟踪" {
		t.Fatalf("expected invalid hash history entry, got %v", statuses)
	}

	if !isExplicitRecheckUnsupported("种子已添加至目标下载器 qb，但目标驱动不支持显式 recheck") {
		t.Fatal("explicit recheck unsupported message should be recognized")
	}
	if isExplicitRecheckUnsupported("种子已添加至目标下载器 qb，但触发 recheck 失败: timeout") || isExplicitRecheckUnsupported("") {
		t.Fatal("real recheck failure message must not be treated as unsupported downgrade")
	}
}

func TestRound3HelpersDecodeAndPanelState(t *testing.T) {
	if got := webui.AsString(map[string]any{"k": []any{"a", "b"}}, "k", ""); got != "a\nb" {
		t.Fatalf("multiline array must join with newline, got %q", got)
	}
	if got := webui.SplitLines("a\nb\n"); len(got) != 2 {
		t.Fatalf("SplitLines got %v", got)
	}
	if got := webui.SplitCSV("a\nb"); len(got) != 2 {
		t.Fatalf("SplitCSV must accept newline-separated values, got %v", got)
	}
	if got := webui.AsString(map[string]any{"k": float64(3)}, "k", ""); got != "3" {
		t.Fatalf("float formatting should avoid scientific notation, got %q", got)
	}

	// DecodeBody 拒绝空 body / null / 尾部垃圾。
	mkReq := func(body string) *http.Request {
		return httptest.NewRequest(http.MethodPost, "/config", strings.NewReader(body))
	}
	cases := []struct {
		body    string
		wantErr bool
	}{
		{`{"a":1}`, false},
		{`null`, true},
		{`{"a":1} extra`, true},
	}
	for _, c := range cases {
		var dst map[string]any
		err := webui.DecodeBody(mkReq(c.body), &dst)
		if (err != nil) != c.wantErr {
			t.Errorf("DecodeBody(%q) err=%v wantErr=%v", c.body, err, c.wantErr)
		}
	}

	rec := httptest.NewRecorder()
	webui.WriteJSON(rec, http.StatusOK, map[string]any{"ok": true})
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("WriteJSON must set Cache-Control: no-store, got %q", rec.Header().Get("Cache-Control"))
	}

	p := NewPlugin()
	p.addPendingRemoval(context.Background(), pendingRemoval{Hash: ttHash(80), Name: "x", SourceDownloader: "src", TargetDownloader: "dst", AutoStart: true})
	p.record(context.Background(), HistoryItem{Time: "2026-01-01 00:00:00", Name: "x", Hash: ttHash(80), Status: "转移成功"})
	data := p.panelStateData(context.Background())
	for _, k := range []string{"subtitle", "kpis", "history", "history_columns", "can_run", "run_label", "fields", "config"} {
		if _, ok := data[k]; !ok {
			t.Errorf("panelStateData missing key %q", k)
		}
	}
	raw, _ := json.Marshal(data)
	if !strings.Contains(string(raw), "待校验/待删源跟踪") {
		t.Fatalf("panel KPIs should expose pending queue count: %s", raw)
	}
	schema := p.buildPanelState(context.Background()).ToUISchema()
	if schema == nil || len(schema.HeaderActions) == 0 || len(schema.Tabs) < 3 {
		t.Fatalf("declarative UISchema should keep run action, config/history/logs tabs: %#v", schema)
	}
}
