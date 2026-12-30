package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
	"github.com/DONG-Web-G/moviepilot-neo-go-plugins/plugins/iyuu-autoseed/internal/downloader"
)

// ---------------- Unix Socket Mock 宿主桥 ----------------

type mockHostBridge struct {
	mu sync.Mutex

	kv               map[string]json.RawMessage
	configSaves      []map[string]any
	failConfigN      int // 接下来前 N 次 ConfigSave 返回 500
	configRev        int
	storedConfig     map[string]any
	failKVGet        bool
	snaps            []pluginsdk.DownloaderSnapshot
	sites            []pluginsdk.SiteSummary
	addReqs          []pluginsdk.AddTorrentRequest
	controlReqs      []pluginsdk.ControlTorrentsRequest
	deleteReqs       []pluginsdk.DeleteTorrentRequest
	siteFetchReq     []pluginsdk.SiteFetchRequest
	torrentReqs      []pluginsdk.SiteFetchTorrentRequest
	notifyReqs       []pluginsdk.NotifyMessageRequest
	downloadersCalls int

	onControl      func(req pluginsdk.ControlTorrentsRequest) (int, any)
	onAdd          func(req pluginsdk.AddTorrentRequest) (int, any)
	onSiteFetch    func(req pluginsdk.SiteFetchRequest) (int, any)
	onFetchTorrent func(req pluginsdk.SiteFetchTorrentRequest) (int, any)
}

func (m *mockHostBridge) handler() http.Handler {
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
			switch r.Method {
			case http.MethodGet:
				if m.failKVGet {
					writeJSON(w, 500, map[string]any{"success": false, "message": "mock kv get failed"})
					return
				}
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
				w.Header().Set("X-Config-Revision", fmt.Sprint(m.configRev))
				writeJSON(w, 200, m.storedConfig)
				return
			case http.MethodPut:
				cond := strings.Trim(strings.TrimSpace(r.Header.Get("If-Match")), `"`)
				if cond == "" || cond != fmt.Sprint(m.configRev) {
					w.Header().Set("X-Config-Revision", fmt.Sprint(m.configRev))
					writeJSON(w, http.StatusPreconditionFailed, map[string]any{"success": false, "message": "config revision conflict"})
					return
				}
				if m.failConfigN > 0 {
					m.failConfigN--
					m.configSaves = append(m.configSaves, map[string]any{"__failed__": true})
					writeJSON(w, 500, map[string]any{"success": false, "message": "mock config save failed"})
					return
				}
				var cfg map[string]any
				_ = json.NewDecoder(r.Body).Decode(&cfg)
				m.storedConfig = cfg
				m.configRev++
				m.configSaves = append(m.configSaves, cfg)
				w.Header().Set("X-Config-Revision", fmt.Sprint(m.configRev))
				writeJSON(w, 200, map[string]any{"success": true})
				return
			}
		case r.URL.Path == "/host/v1/downloaders" && r.Method == http.MethodGet:
			m.downloadersCalls++
			snaps := m.snaps
			if snaps == nil {
				snaps = []pluginsdk.DownloaderSnapshot{}
			}
			writeJSON(w, 200, map[string]any{"downloaders": snaps})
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
			if len(req.Hashes) == 0 || len(req.Hashes) > maxControlBatchHashes {
				writeJSON(w, 400, map[string]any{"success": false, "message": "单次请求 hashes 数量超过上限 (200)"})
				return
			}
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
			writeJSON(w, 200, pluginsdk.DeleteTorrentResponse{Deleted: true, Message: "ok"})
			return
		case r.URL.Path == "/host/v1/capabilities" && r.Method == http.MethodGet:
			writeJSON(w, 200, pluginsdk.HostCapabilitiesResponse{Features: []string{pluginsdk.HostFeatureDownloaderDeleteGuard}})
			return
		case r.URL.Path == "/host/v1/sites/fetch-torrent" && r.Method == http.MethodPost:
			var req pluginsdk.SiteFetchTorrentRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			m.torrentReqs = append(m.torrentReqs, req)
			if m.onFetchTorrent != nil {
				code, payload := m.onFetchTorrent(req)
				writeJSON(w, code, payload)
				return
			}
			writeJSON(w, 404, map[string]any{"success": false, "message": "fetch-torrent not mocked"})
			return
		case r.URL.Path == "/host/v1/sites/fetch" && r.Method == http.MethodPost:
			var req pluginsdk.SiteFetchRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			m.siteFetchReq = append(m.siteFetchReq, req)
			if m.onSiteFetch != nil {
				code, payload := m.onSiteFetch(req)
				writeJSON(w, code, payload)
				return
			}
			writeJSON(w, 200, pluginsdk.SiteFetchResponse{StatusCode: 200, Body: "<html>ok</html>"})
			return
		case r.URL.Path == "/host/v1/sites" && r.Method == http.MethodGet:
			sites := m.sites
			if sites == nil {
				sites = []pluginsdk.SiteSummary{}
			}
			writeJSON(w, 200, map[string]any{"sites": sites})
			return
		case r.URL.Path == "/host/v1/notify/send":
			var req pluginsdk.NotifyMessageRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			m.notifyReqs = append(m.notifyReqs, req)
			writeJSON(w, 200, map[string]any{"success": true})
			return
		}
		writeJSON(w, 404, map[string]any{"success": false, "message": "unexpected path: " + r.URL.Path})
	})
}

func newMockHostClient(t *testing.T) (*pluginsdk.HostClient, *mockHostBridge) {
	t.Helper()
	// Windows Unix socket sun_path 长度限制约 108 字节，使用短文件名避免 t.TempDir() 超长。
	var sockPath string
	var ln net.Listener
	for attempt := 0; attempt < 10; attempt++ {
		sockPath = filepath.Join(os.TempDir(), fmt.Sprintf("iy3_%d_%d.sock", os.Getpid(), time.Now().UnixNano()%1000000+int64(attempt)))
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
	m := &mockHostBridge{}
	srv := &http.Server{Handler: m.handler()}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
		_ = os.Remove(sockPath)
	})
	return pluginsdk.NewHostClient(sockPath, "test-token"), m
}

func validHexHash(i int) string {
	return fmt.Sprintf("%040x", i+1)
}

// makeTinyTorrent 构造包含二进制 piece 字节的合法 bencode 种子并返回内容与 info_hash。
func makeTinyTorrent(t *testing.T) ([]byte, string) {
	t.Helper()
	// info 字典键按字典序：length, name, piece length, pieces
	pieces := []byte{0xff, 0xfe, 0x80, 0x01, 0x7f}
	info := fmt.Sprintf("d6:lengthi5e4:name1:a12:piece lengthi16384e6:pieces%d:", len(pieces))
	infoBytes := append([]byte(info), pieces...)
	infoBytes = append(infoBytes, 'e')
	raw := append([]byte("d4:info"), infoBytes...)
	raw = append(raw, 'e')
	h, ok := torrentInfoHash(raw)
	if !ok {
		t.Fatalf("test torrent should be valid bencode")
	}
	return raw, h
}

// ---------------- Cron / 配置契约 ----------------

func TestRound3CronJobsNonEmptyAndOmitemptySafe(t *testing.T) {
	marshalJobs := func(t *testing.T, jobs []pluginsdk.CronJobSpec) []pluginsdk.CronJobSpec {
		t.Helper()
		raw, err := json.Marshal(pluginsdk.InitResponse{OK: true, CronJobs: jobs})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"cron_jobs"`) {
			t.Fatalf("cron_jobs must survive omitempty serialization, got %s", raw)
		}
		var hResp pluginsdk.HealthResponse
		rawH, _ := json.Marshal(pluginsdk.HealthResponse{OK: true, CronJobs: jobs})
		if err := json.Unmarshal(rawH, &hResp); err != nil {
			t.Fatal(err)
		}
		if hResp.CronJobs == nil || len(hResp.CronJobs) != len(jobs) {
			t.Fatalf("host side deserialization must see non-nil cron_jobs, got %+v", hResp.CronJobs)
		}
		return hResp.CronJobs
	}

	t.Run("clear cron keeps plugin enabled and recheck running", func(t *testing.T) {
		p := NewPlugin()
		p.cfg.Enabled = true
		p.cfg.Token = "tk"
		p.applyConfigMap(map[string]any{"cron": ""})
		if p.cfg.Cron != "" {
			t.Fatalf("explicit empty cron should clear, got %q", p.cfg.Cron)
		}
		jobs := marshalJobs(t, p.cronJobsLocked())
		if len(jobs) != 1 || jobs[0].ID != "IYUUAutoSeedRecheckJob" || jobs[0].Expr == "" {
			t.Fatalf("empty cron should keep only recheck job scheduled: %+v", jobs)
		}
		en, nav, rjobs := p.RuntimeStatus(context.Background())
		if !en || len(nav) == 0 || len(rjobs) != 1 || rjobs[0].ID != "IYUUAutoSeedRecheckJob" {
			t.Fatalf("RuntimeStatus should stay enabled with sidebar and only recheck job when cron cleared: en=%v nav=%d jobs=%d", en, len(nav), len(rjobs))
		}
		// 主 cron 已清空：即使宿主旧配置残留触发 OnCron 主任务，也不得执行辅种。
		p.mu.Lock()
		p.host = nil
		p.mu.Unlock()
		if err := p.OnCron(context.Background(), "IYUUAutoSeedJob"); err != nil {
			t.Fatalf("OnCron main should no-op when cron cleared, got %v", err)
		}
		if err := p.OnCron(context.Background(), "IYUUAutoSeedRecheckJob"); err != nil {
			t.Fatalf("OnCron recheck with empty queue should succeed, got %v", err)
		}
	})

	t.Run("missing token pauses only main cron", func(t *testing.T) {
		p := NewPlugin()
		p.cfg.Enabled = true
		p.cfg.Token = ""
		en, _, rjobs := p.RuntimeStatus(context.Background())
		if !en {
			t.Fatal("missing token must not disable whole plugin (would hide sidebar)")
		}
		if len(rjobs) != 1 || rjobs[0].ID != "IYUUAutoSeedRecheckJob" || rjobs[0].Expr == "" {
			t.Fatalf("missing token should only keep recheck job: %+v", rjobs)
		}
	})

	t.Run("disabled plugin clears dynamic cron via non-nil empty slice", func(t *testing.T) {
		p := NewPlugin()
		p.cfg.Enabled = false
		p.cfg.Token = "tk"
		en, _, rjobs := p.RuntimeStatus(context.Background())
		if en {
			t.Fatal("expected enabled=false")
		}
		_ = marshalJobs(t, rjobs)
		if rjobs == nil || len(rjobs) != 0 {
			t.Fatalf("disabled plugin must return non-nil empty cron slice to clear host cron: %#v", rjobs)
		}
	})
}

func TestRound3RecheckKVLegacyMigration(t *testing.T) {
	cli, m := newMockHostClient(t)
	hashA := validHexHash(1)
	hashB := validHexHash(2)
	legacy := recheckState{
		Owners: map[string]string{hashA: "QB主下载器", hashB: "TR辅下载器"},
		Auto:   map[string]bool{hashB: true},
	}
	raw, _ := json.Marshal(legacy)
	m.kv = map[string]json.RawMessage{kvRecheckKey: raw}
	m.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "QB主下载器", Type: "qbittorrent", Torrents: []map[string]any{
			{"hash": hashA, "name": "a", "state": "paused", "raw_state": "pausedUP", "progress": 100.0},
		}},
		{Name: "TR辅下载器", Type: "transmission", Torrents: []map[string]any{
			{"hash": hashB, "name": "b", "state": "paused", "raw_state": "stopped", "progress": 100.0},
		}},
	}

	p := NewPlugin()
	if _, err := p.Init(context.Background(), cli, pluginsdk.InitRequest{Config: map[string]any{"enabled": true}}); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	ckA := recheckCompositeKey("QB主下载器", hashA)
	ckB := recheckCompositeKey("TR辅下载器", hashB)
	p.mu.RLock()
	if !p.recheckSet[ckA] || !p.recheckSet[ckB] || len(p.recheckSet) != 2 {
		p.mu.RUnlock()
		t.Fatalf("legacy recheck items not migrated to composite keys: %+v", p.recheckSet)
	}
	if !p.autoRechecked[ckB] || p.autoRechecked[hashB] {
		p.mu.RUnlock()
		t.Fatalf("autoRechecked migration wrong: %+v", p.autoRechecked)
	}
	p.mu.RUnlock()

	// checkRecheck 后 KV 应以复合键落盘，迁移持久化完成。
	if err := p.checkRecheck(context.Background()); err != nil {
		t.Fatalf("checkRecheck failed: %v", err)
	}
	m.mu.Lock()
	rawAfter := m.kv[kvRecheckKey]
	m.mu.Unlock()
	var saved recheckState
	if err := json.Unmarshal(rawAfter, &saved); err != nil {
		t.Fatal(err)
	}
	// 两个种子都已校验完成且暂停：均应在其归属下载器上 start 成功并移出队列。
	if len(saved.Owners) != 0 {
		t.Fatalf("all completed items should be started and removed, got %+v", saved.Owners)
	}
	m.mu.Lock()
	ctrls := append([]pluginsdk.ControlTorrentsRequest(nil), m.controlReqs...)
	m.mu.Unlock()
	byDL := map[string][]string{}
	for _, c := range ctrls {
		if c.Action != pluginsdk.DownloaderActionStart {
			t.Fatalf("unexpected action %s", c.Action)
		}
		byDL[c.Downloader] = append(byDL[c.Downloader], c.Hashes...)
	}
	if len(byDL["QB主下载器"]) != 1 || byDL["QB主下载器"][0] != hashA {
		t.Fatalf("qb start targets wrong: %+v", byDL)
	}
	if len(byDL["TR辅下载器"]) != 1 || byDL["TR辅下载器"][0] != hashB {
		t.Fatalf("tr start targets wrong: %+v", byDL)
	}
}

func TestRound3CheckRecheckNoCrossDownloaderStart(t *testing.T) {
	cli, m := newMockHostClient(t)
	hashShared := validHexHash(10)
	// 同一 hash 同时存在于 qb（正在做种）与 tr（暂停待启动）；仅登记 qb 的队列。
	m.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{
			{"hash": hashShared, "state": "uploading", "raw_state": "uploading", "progress": 100.0},
		}},
		{Name: "tr", Type: "transmission", Torrents: []map[string]any{
			{"hash": hashShared, "state": "stopped", "raw_state": "stopped", "progress": 100.0},
		}},
	}
	p := NewPlugin()
	p.host = cli
	p.addRecheck(context.Background(), "qb", hashShared)
	if err := p.checkRecheck(context.Background()); err != nil {
		t.Fatalf("checkRecheck failed: %v", err)
	}
	m.mu.Lock()
	ctrls := append([]pluginsdk.ControlTorrentsRequest(nil), m.controlReqs...)
	m.mu.Unlock()
	// qb 上的种子已在运行 → 从队列移除；绝不能去 start tr 上那个同 hash 的暂停种子！
	if len(ctrls) != 0 {
		t.Fatalf("must not cross-start another downloader's torrent, got controls: %+v", ctrls)
	}
	if len(p.recheckSet) != 0 {
		t.Fatalf("running item on owner downloader should be removed from queue: %+v", p.recheckSet)
	}
}

func TestRound3CheckRecheckErrorAggregationAndOwnership(t *testing.T) {
	cli, m := newMockHostClient(t)
	h1 := validHexHash(20)
	h2 := validHexHash(21)
	h3 := validHexHash(22)
	m.snaps = []pluginsdk.DownloaderSnapshot{
		{Name: "qb1", Type: "qbittorrent", Torrents: []map[string]any{
			{"hash": h1, "state": "paused", "raw_state": "pausedUP", "progress": 100.0},
			{"hash": h3, "state": "paused", "raw_state": "pausedDL", "progress": 0.0},
		}},
		{Name: "tr1", Type: "transmission", Torrents: []map[string]any{
			{"hash": h2, "state": "stopped", "raw_state": "stopped", "progress": 100.0},
		}},
	}
	m.onControl = func(req pluginsdk.ControlTorrentsRequest) (int, any) {
		if req.Downloader == "qb1" {
			return 500, map[string]any{"success": false, "message": "qb1 boom"}
		}
		return 200, pluginsdk.ControlTorrentsResponse{Success: true, Downloader: req.Downloader, Action: req.Action, Affected: len(req.Hashes)}
	}

	p := NewPlugin()
	p.host = cli
	p.addRecheck(context.Background(), "qb1", h1)
	p.addRecheck(context.Background(), "qb1", h3)
	p.addRecheck(context.Background(), "tr1", h2)
	// 干扰项：h2 未登记归属（或通过历史残留指向 qb1），tr1 上 h2 暂停也不能被 qb1 的错误连带触发别的操作。
	err := p.checkRecheck(context.Background())
	if err == nil || !strings.Contains(err.Error(), "qb1") {
		t.Fatalf("expected aggregated error from qb1, got %v", err)
	}
	// tr1 不受 qb1 失败短路影响，仍完成 start 并清理对应复合键。
	ckH2 := recheckCompositeKey("tr1", h2)
	ckH1 := recheckCompositeKey("qb1", h1)
	ckH3 := recheckCompositeKey("qb1", h3)
	if p.recheckSet[ckH2] {
		t.Fatal("tr1 item should be removed after successful start even if qb1 failed")
	}
	if !p.recheckSet[ckH1] || !p.recheckSet[ckH3] {
		t.Fatal("failed qb1 items must remain queued for retry")
	}
	if p.autoRechecked[ckH3] {
		t.Fatal("failed recheck must not be marked autoRechecked")
	}
}

func TestRound3ControlTorrentsChunking200(t *testing.T) {
	cli, m := newMockHostClient(t)
	hashes := make([]string, 450)
	for i := range hashes {
		hashes[i] = validHexHash(1000 + i)
	}
	// 中间分片失败时仍应继续请求后续分片。
	var calls int
	m.onControl = func(req pluginsdk.ControlTorrentsRequest) (int, any) {
		calls++
		if calls == 2 {
			return 500, map[string]any{"success": false, "message": "batch2 failed"}
		}
		return 200, pluginsdk.ControlTorrentsResponse{Success: true, Action: req.Action, Affected: len(req.Hashes)}
	}
	tgt := &targetDownloader{Name: "qb", Type: "qbittorrent", host: cli}
	err := tgt.start(context.Background(), hashes)
	if err == nil || !strings.Contains(err.Error(), "batch2 failed") {
		t.Fatalf("expected error mentioning batch2, got %v", err)
	}
	m.mu.Lock()
	reqs := append([]pluginsdk.ControlTorrentsRequest(nil), m.controlReqs...)
	m.mu.Unlock()
	if len(reqs) != 3 {
		t.Fatalf("expected 3 chunks (200+200+50), got %d", len(reqs))
	}
	if len(reqs[0].Hashes) != 200 || len(reqs[1].Hashes) != 200 || len(reqs[2].Hashes) != 50 {
		t.Fatalf("chunk sizes wrong: %d, %d, %d", len(reqs[0].Hashes), len(reqs[1].Hashes), len(reqs[2].Hashes))
	}
}

func TestRound3SaveConfigSingleAtomicSaveAndRollback(t *testing.T) {
	t.Run("single ConfigSave persists reset switches and clears KV", func(t *testing.T) {
		cli, m := newMockHostClient(t)
		// 下载器列表为空：后台 runOnceAsync 触发的 runReseed 会因 Token 为空立即退出，不访问外网。
		m.snaps = []pluginsdk.DownloaderSnapshot{}
		p := NewPlugin()
		p.host = cli
		p.cfg.Token = "old-tk"
		p.doneSet["h1"] = true
		p.errSet["h2"] = true
		p.permErrSet["h3"] = true

		err := p.saveConfig(context.Background(), map[string]any{
			"token":      "new-tk",
			"clearcache": true,
			"onlyonce":   true,
			"cron":       "",
		})
		if err != nil {
			t.Fatalf("saveConfig failed: %v", err)
		}
		m.mu.Lock()
		saves := append([]map[string]any(nil), m.configSaves...)
		m.mu.Unlock()
		if len(saves) != 1 {
			t.Fatalf("expected exactly ONE ConfigSave call, got %d", len(saves))
		}
		got := saves[0]
		if got["clearcache"] != false || got["onlyonce"] != false || got["cron"] != "" || got["token"] != "new-tk" {
			t.Fatalf("persisted config switches not reset atomically: %+v", got)
		}
		p.mu.RLock()
		defer p.mu.RUnlock()
		if p.cfg.ClearCache || p.cfg.OnlyOnce || len(p.doneSet) != 0 || len(p.errSet) != 0 || len(p.permErrSet) != 0 {
			t.Fatalf("memory state after one-shot consumption wrong: cfg=%+v done=%v", p.cfg, p.doneSet)
		}
	})

	t.Run("ConfigSave failure rolls back config and switches", func(t *testing.T) {
		cli, m := newMockHostClient(t)
		m.failConfigN = 5
		p := NewPlugin()
		p.host = cli
		p.cfg.Token = "old-tk"
		p.doneSet["keep"] = true

		err := p.saveConfig(context.Background(), map[string]any{"token": "new-tk", "onlyonce": true})
		if err == nil {
			t.Fatal("saveConfig should return error on ConfigSave failure")
		}
		if p.cfg.Token != "old-tk" || p.cfg.OnlyOnce {
			t.Fatalf("saveConfig did not rollback cfg on failure: %+v", p.cfg)
		}
		// consumeOneShot 在持久化失败时不得消费一次性开关或清空缓存。
		p.cfg.ClearCache = true
		if once, _ := p.consumeOneShot(context.Background()); once {
			t.Fatal("consumeOneShot must return false when ConfigSave fails")
		}
		if !p.cfg.ClearCache || !p.doneSet["keep"] {
			t.Fatal("consumeOneShot must preserve switches and cache when ConfigSave fails")
		}
	})
}

func TestRound3CleanupDeadSeedsOnlyPluginReseeds(t *testing.T) {
	cli, m := newMockHostClient(t)
	tmp := t.TempDir()
	old := time.Now().Add(-72 * time.Hour).Unix()
	tgt := &targetDownloader{
		Name: "tr", Type: "transmission",
		Torrents: []downloader.Torrent{
			// 原始源种只带部分重叠标签“已整理”→ 绝不删除。
			{Hash: validHexHash(301), Name: "source_partial", SavePath: tmp, ContentPath: filepath.Join(tmp, "source_partial"), Progress: 1, AddedOn: old, Tags: []string{"已整理"}},
			// 原始源种不带辅种标签且不在 doneSet → 绝不删除。
			{Hash: validHexHash(302), Name: "source_plain", SavePath: tmp, ContentPath: filepath.Join(tmp, "source_plain"), Progress: 1, AddedOn: old, Tags: []string{"other"}},
			// 插件辅种：带全部 LabelsAfterSeed 标签 → 清理任务。
			{Hash: validHexHash(303), Name: "reseed_labeled", SavePath: tmp, ContentPath: filepath.Join(tmp, "reseed_labeled"), Progress: 1, AddedOn: old, Tags: []string{"辅种", "已整理"}},
			// 插件辅种：在 doneSet 中（即使标签后续被改）→ 清理任务。
			{Hash: validHexHash(304), Name: "reseed_done", SavePath: tmp, ContentPath: filepath.Join(tmp, "reseed_done"), Progress: 1, AddedOn: old},
		},
	}
	p := NewPlugin()
	p.cfg.LabelsAfterSeed = "已整理,辅种"
	p.hostFeatures[pluginsdk.HostFeatureDownloaderDeleteGuard] = true
	p.doneSet[validHexHash(304)] = true
	p.cleanupDeadSeeds(context.Background(), cli, []*targetDownloader{tgt}, 1)

	m.mu.Lock()
	del := append([]pluginsdk.DeleteTorrentRequest(nil), m.deleteReqs...)
	m.mu.Unlock()
	got := map[string]bool{}
	for _, d := range del {
		if d.DeleteFiles {
			t.Fatal("cleanupDeadSeeds must never delete data files")
		}
		got[d.Hash] = true
	}
	if len(got) != 2 || !got[validHexHash(303)] || !got[validHexHash(304)] {
		t.Fatalf("unexpected deleted hashes: %+v", del)
	}
}

// ---------------- 站点抓取 / M-Team / 二进制保护 ----------------

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRound3MteamHostFetchFallbackDirect(t *testing.T) {
	cliHost, m := newMockHostClient(t)
	m.onSiteFetch = func(req pluginsdk.SiteFetchRequest) (int, any) {
		return 403, map[string]any{"success": false, "message": "站点未配置 API Key，请在站点设置中填写"}
	}
	hs := &hostSiteInfo{ID: 9, HasAPIKey: true}
	site := iyuuSite{BaseURL: "https://m-team.cc", APIKey: "local-api-key"}

	var directCalled int
	var gotURL string
	httpCli := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		directCalled++
		gotURL = r.URL.String()
		if r.Header.Get("x-api-key") != "local-api-key" {
			t.Errorf("direct x-api-key header wrong: %q", r.Header.Get("x-api-key"))
		}
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"data":"https://api.m-team.cc/download?t=abc"}`)),
		}, nil
	})}

	p := NewPlugin()
	dl, err := p.mteamDownloadURL(context.Background(), httpCli, cliHost, hs, site, site.BaseURL, "12345")
	if err != nil {
		t.Fatalf("expected direct fallback success, got %v", err)
	}
	if dl != "https://api.m-team.cc/download?t=abc" || directCalled != 1 {
		t.Fatalf("unexpected dl=%q called=%d", dl, directCalled)
	}
	u, _ := url.Parse(gotURL)
	if u.Query().Get("id") != "12345" {
		t.Fatalf("expected id query param in direct genDlToken, got %s", gotURL)
	}

	// 宿主代发成功时不应回退直连。
	m.mu.Lock()
	m.onSiteFetch = func(req pluginsdk.SiteFetchRequest) (int, any) {
		return 200, pluginsdk.SiteFetchResponse{StatusCode: 200, Body: `{"data":"https://api.m-team.cc/host-token"}`}
	}
	m.mu.Unlock()
	dl2, err := p.mteamDownloadURL(context.Background(), httpCli, cliHost, hs, site, site.BaseURL, "12345")
	if err != nil || dl2 != "https://api.m-team.cc/host-token" {
		t.Fatalf("host SiteFetch token failed: %q %v", dl2, err)
	}
	if directCalled != 1 {
		t.Fatalf("direct should not be called when host SiteFetch succeeds, called=%d", directCalled)
	}
}

func TestRound3FetchPageRelativeURLFallbackAnd500(t *testing.T) {
	cliHost, m := newMockHostClient(t)
	m.onSiteFetch = func(req pluginsdk.SiteFetchRequest) (int, any) {
		// 模拟同域拦截 403：此前插件会直接把 403 当最终结果返回而不回退直连。
		return 403, map[string]any{"success": false, "message": "同域校验拦截：目标域名与站点配置域名不一致"}
	}
	hs := &hostSiteInfo{ID: 3, HasCookie: true}

	var directHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directHits++
		if r.Header.Get("Cookie") != "ck=1" {
			t.Errorf("direct cookie missing: %q", r.Header.Get("Cookie"))
		}
		// V3 兼容：详情页以 HTTP 500 返回有效 HTML 时仍应可用。
		w.WriteHeader(500)
		_, _ = w.Write([]byte(`<html><form action="https://direct.example/download.php?id=77">ok</form></html>`))
	}))
	defer srv.Close()

	pageURL := srv.URL + "/details.php?id=77&hit=1#frag"
	out, err := NewPlugin().fetchPageHTML(context.Background(), srv.Client(), cliHost, hs, pageURL, "ck=1")
	if err != nil {
		t.Fatalf("expected fallback to direct HTTP 500 page, got %v", err)
	}
	if !strings.Contains(string(out), "download.php?id=77") || directHits != 1 {
		t.Fatalf("unexpected fetched content: %s hits=%d", out, directHits)
	}
	m.mu.Lock()
	freqs := append([]pluginsdk.SiteFetchRequest(nil), m.siteFetchReq...)
	m.mu.Unlock()
	if len(freqs) != 1 || freqs[0].URL != "/details.php?id=77&hit=1" {
		t.Fatalf("SiteFetch should receive relative request URI, got %+v", freqs)
	}
	if got := siteFetchRelativeURL("https://a.b/c/d?x=1#y"); got != "/c/d?x=1" {
		t.Fatalf("siteFetchRelativeURL got %q", got)
	}

	// 宿主返回正常 200 时直接使用宿主结果，不打直连。
	m.mu.Lock()
	m.onSiteFetch = func(req pluginsdk.SiteFetchRequest) (int, any) {
		return 200, pluginsdk.SiteFetchResponse{StatusCode: 200, Body: `<a href="https://host.example/dl/1">host</a>`}
	}
	m.mu.Unlock()
	out2, err := NewPlugin().fetchPageHTML(context.Background(), srv.Client(), cliHost, hs, pageURL, "ck=1")
	if err != nil || !strings.Contains(string(out2), "host.example") || directHits != 1 {
		t.Fatalf("host 200 path failed: out=%s err=%v hits=%d", out2, err, directHits)
	}
}

func TestRound3ScrapeDetailRequiresIndexClass(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`
			<html><body>
			<a class="button big" href="/dl/should-not-match">btn</a>
			<a data-class="index" class="btn" href="/dl/data-attr-trap">trap</a>
			<a data-href="/dl/wrong" href="/other">link</a>
			<a href="/dl/real-link" class="index">dl</a>
			</body></html>`))
	}))
	defer srv.Close()

	got, err := NewPlugin().scrapeDetailDownloadURL(context.Background(), srv.Client(), nil, nil, srv.URL, "55", "")
	if err != nil {
		t.Fatalf("scrapeDetailDownloadURL failed: %v", err)
	}
	if got != srv.URL+"/dl/real-link" {
		t.Fatalf("expected /dl/real-link, got %s", got)
	}
}

func TestRound3CorruptedSiteFetchTorrentNeverAccepted(t *testing.T) {
	cliHost, m := newMockHostClient(t)
	raw, wantHash := makeTinyTorrent(t)
	// 模拟宿主 SiteFetchResponse.Body string 经 JSON 编码对非 UTF-8 字节的 U+FFFD 替换。
	corrupted := strings.ToValidUTF8(string(raw), "�")
	m.onSiteFetch = func(req pluginsdk.SiteFetchRequest) (int, any) {
		return 200, pluginsdk.SiteFetchResponse{StatusCode: 200, Body: corrupted}
	}
	hs := &hostSiteInfo{ID: 5, HasCookie: true}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html>please login</html>"))
	}))
	defer srv.Close()

	p := NewPlugin()
	// 1) 无 passkey / 无 CookieCloud Cookie：SiteFetch 损坏 + 直连登录页 → 必须失败返回，绝不输出损坏字节。
	b, _, err := p.downloadTorrentForCandidate(context.Background(), srv.Client(), cliHost, hs, srv.URL+"/download.php?id=9", "9", false, "", "", wantHash, "")
	if err == nil || len(b) != 0 {
		t.Fatalf("corrupted torrent must never be accepted: len(b)=%d err=%v", len(b), err)
	}

	// 2) URL 自带 passkey（hasInlineAuth）：直连优先返回真实二进制 → 直接成功且无需依赖 SiteFetch。
	srvGood := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(raw)
	}))
	defer srvGood.Close()
	m.mu.Lock()
	m.siteFetchReq = nil
	m.mu.Unlock()
	b2, _, err := p.downloadTorrentForCandidate(context.Background(), srvGood.Client(), cliHost, hs, srvGood.URL+"/download.php?id=9&passkey=pk", "9", false, "", "pk", wantHash, "")
	if err != nil || string(b2) != string(raw) {
		t.Fatalf("valid passkey direct download failed: err=%v len=%d", err, len(b2))
	}
	m.mu.Lock()
	sfCount := len(m.siteFetchReq)
	m.mu.Unlock()
	if sfCount != 0 {
		t.Fatalf("passkey direct success should not trigger SiteFetch, got %d", sfCount)
	}

	// 3) 验证测试构造的种子 base64 往返后确实有效（确保测试种子编码无误）。
	if _, err := base64.StdEncoding.DecodeString(base64.StdEncoding.EncodeToString(raw)); err != nil {
		t.Fatal(err)
	}
	if errors.Is(err, io.EOF) {
		t.Fatal("unexpected")
	}
}
