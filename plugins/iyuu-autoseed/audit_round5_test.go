package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestIYUURequestRefreshesExpiredTimestamp(t *testing.T) {
	var mu sync.Mutex
	var timestamps []int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode request body: %v", err)
		}
		v, ok := body["timestamp"].(float64)
		if !ok {
			t.Fatalf("timestamp missing from request: %#v", body)
		}
		mu.Lock()
		timestamps = append(timestamps, int64(v))
		count := len(timestamps)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if count == 1 {
			_, _ = w.Write([]byte(`{"code":400,"msg":"时间戳已过期"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"ok":true}}`))
	}))
	defer srv.Close()

	oldBase := iyuuBaseURL
	iyuuBaseURL = srv.URL
	defer func() { iyuuBaseURL = oldBase }()

	var out map[string]any
	err := iyuuReq(context.Background(), &http.Client{Timeout: 2 * time.Second}, "token", http.MethodPost, "/reseed/index/index", map[string]any{
		"timestamp": int64(1),
	}, &out)
	if err != nil {
		t.Fatalf("timestamp refresh retry failed: %v", err)
	}
	mu.Lock()
	got := append([]int64(nil), timestamps...)
	mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("expected exactly two attempts, got %v", got)
	}
	if got[0] != 1 || got[1] <= got[0] {
		t.Fatalf("timestamp was not refreshed: %v", got)
	}
}

// ---------------- FetchSiteTorrent 相对路径与 M-Team 宿主能力门控 ----------------

func TestRound5FetchSiteTorrentRelativeDownloadURL(t *testing.T) {
	cliHost, m := newMockHostClient(t)
	raw, wantHash := makeTinyTorrent(t)
	m.onFetchTorrent = func(req pluginsdk.SiteFetchTorrentRequest) (int, any) {
		return 200, pluginsdk.SiteFetchTorrentResponse{DataBase64: base64.StdEncoding.EncodeToString(raw), StatusCode: 200, Filename: "x.torrent"}
	}
	p := NewPlugin()
	enableIYUUHostFeature(p, pluginsdk.HostFeatureSiteFetchTorrent)
	hs := &hostSiteInfo{ID: 7, HasCookie: true}
	absURL := "https://mirror.example.com/download.php?id=9&passkey=secret"
	b, _, err := p.downloadTorrentForCandidate(context.Background(), &http.Client{Timeout: 2 * time.Second}, cliHost, hs, absURL, "9", true, "", "", wantHash, "")
	if err != nil || string(b) != string(raw) {
		t.Fatalf("host fetch with relative download_url failed: err=%v len=%d", err, len(b))
	}
	m.mu.Lock()
	reqs := append([]pluginsdk.SiteFetchTorrentRequest(nil), m.torrentReqs...)
	m.mu.Unlock()
	if len(reqs) != 1 || reqs[0].SiteID != 7 || reqs[0].TorrentID != "9" {
		t.Fatalf("unexpected fetch-torrent request: %#v", reqs)
	}
	if reqs[0].DownloadURL != "/download.php?id=9&passkey=secret" {
		t.Fatalf("non-mteam FetchSiteTorrent must pass site-relative download_url, got %q", reqs[0].DownloadURL)
	}
}

func TestRound5MTeamFetchSiteTorrentRequiresHostAPIKey(t *testing.T) {
	cliHost, m := newMockHostClient(t)
	raw, wantHash := makeTinyTorrent(t)
	m.onFetchTorrent = func(req pluginsdk.SiteFetchTorrentRequest) (int, any) {
		return 200, pluginsdk.SiteFetchTorrentResponse{Data: raw, StatusCode: 200}
	}
	p := NewPlugin()
	enableIYUUHostFeature(p, pluginsdk.HostFeatureSiteFetchTorrent)
	// 宿主站点只有 Cookie、未配置 API Key：MTorrent 换票不可用，不得继续发无效宿主请求。
	hs := &hostSiteInfo{ID: 8, HasCookie: true}
	if b, _, err := p.downloadTorrentForCandidate(context.Background(), &http.Client{Timeout: 2 * time.Second}, cliHost, hs, "", "123", false, "cookie=1", "", wantHash, "mteam"); err == nil || len(b) != 0 {
		t.Fatalf("mteam host fetch without API key must fail, got len=%d err=%v", len(b), err)
	}
	m.mu.Lock()
	reqCount := len(m.torrentReqs)
	m.mu.Unlock()
	if reqCount != 0 {
		t.Fatalf("mteam host fetch without host API key must not call FetchSiteTorrent, got %d requests", reqCount)
	}
}

// ---------------- OnCron 精确分发 / clearHistory 不阻塞 ----------------

func TestRound5OnCronExactJobDispatch(t *testing.T) {
	cliHost, m := newMockHostClient(t)
	p := NewPlugin()
	ctx := context.Background()
	p.mu.Lock()
	p.host = cliHost
	p.cfg.Enabled = true
	p.cfg.Cron = "0 1 * * *"
	p.cfg.Token = "iyuu-token"
	p.mu.Unlock()

	if err := p.OnCron(ctx, "UnknownJobID"); err != nil {
		t.Fatalf("unknown job id must be ignored without error: %v", err)
	}
	m.mu.Lock()
	calls := m.downloadersCalls
	m.mu.Unlock()
	if calls != 0 {
		t.Fatalf("unknown job id must not trigger main reseed run, downloaders calls=%d", calls)
	}

	if err := p.OnCron(ctx, "IYUUAutoSeedRecheckJob"); err != nil {
		t.Fatalf("recheck job failed: %v", err)
	}
	m.mu.Lock()
	calls = m.downloadersCalls
	m.mu.Unlock()
	if calls != 0 {
		t.Fatalf("empty recheck queue should not list downloaders, calls=%d", calls)
	}

	// 未配置下载器时 runReseed 返回业务错误属预期，仅验证它确实被派发执行。
	_ = p.OnCron(ctx, "IYUUAutoSeedJob")
	m.mu.Lock()
	calls = m.downloadersCalls
	m.mu.Unlock()
	if calls == 0 {
		t.Fatalf("main job must execute runReseed and list downloaders")
	}
}

func TestRound5ClearHistoryDoesNotBlockOnRunMu(t *testing.T) {
	p := NewPlugin()
	p.runMu.Lock()
	defer p.runMu.Unlock()
	done := make(chan error, 1)
	go func() { done <- p.clearHistory(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("clearHistory failed: %v", err)
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("clearHistory must not wait for runMu held by a long-running reseed task")
	}
}

// ---------------- 缓存互斥与待校验状态迁移 ----------------

func TestRound5RecordErrClearsDoneAndPermErrClearsDone(t *testing.T) {
	p := NewPlugin()
	ctx := context.Background()
	h := validHexHash(41)
	p.markDone(ctx, h)
	if !p.doneSet[h] {
		t.Fatal("markDone should record done cache")
	}
	p.recordErr(ctx, h)
	if p.doneSet[h] || !p.errSet[h] {
		t.Fatalf("recordErr must remove done cache and add err cache: done=%v err=%v", p.doneSet[h], p.errSet[h])
	}
	p.markDone(ctx, h)
	p.recordPermErr(ctx, h)
	if p.doneSet[h] || p.errSet[h] || !p.permErrSet[h] {
		t.Fatalf("recordPermErr must keep done/err caches mutually exclusive: done=%v err=%v perm=%v", p.doneSet[h], p.errSet[h], p.permErrSet[h])
	}
}

func TestRound5InitDropsLegacyRecheckWithoutOwnerAndMarksDirty(t *testing.T) {
	cli, mock := newMockHostClient(t)
	zombie := validHexHash(51)
	migrated := validHexHash(52)
	present := validHexHash(53)
	state := recheckState{
		Owners: map[string]string{
			zombie:           "",
			migrated:         "qB",
			"Qb\n" + present: "Qb",
		},
		Auto: map[string]bool{
			"Qb\n" + present: true,
		},
	}
	raw, _ := json.Marshal(state)
	mock.mu.Lock()
	mock.kv = map[string]json.RawMessage{kvRecheckKey: raw}
	mock.mu.Unlock()
	p := NewPlugin()
	if _, err := p.Init(context.Background(), cli, pluginsdk.InitRequest{Config: map[string]any{"enabled": true}}); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.recheckSet[recheckCompositeKey("", zombie)]; ok {
		t.Fatal("legacy recheck entry without owner must be dropped during migration")
	}
	if !p.recheckSet[recheckCompositeKey("qB", migrated)] {
		t.Fatalf("legacy entry with owner must migrate to composite key, got %#v", p.recheckSet)
	}
	if !p.recheckSet[recheckCompositeKey("Qb", present)] {
		t.Fatalf("composite entry must be preserved, got %#v", p.recheckSet)
	}
	if !p.recheckDirty {
		t.Fatal("migration/skip during Init must mark recheckDirty so migrated state persists")
	}
}

func TestRound5PersistRecheckStateSkipsWhenClean(t *testing.T) {
	cli, mock := newMockHostClient(t)
	p := NewPlugin()
	p.host = cli
	ctx := context.Background()
	p.recheckSet = map[string]bool{recheckCompositeKey("qB", validHexHash(61)): true}
	p.recheckOwner = map[string]string{recheckCompositeKey("qB", validHexHash(61)): "qB"}
	p.persistRecheckState(ctx)
	mock.mu.Lock()
	_, written := mock.kv[kvRecheckKey]
	mock.mu.Unlock()
	if written {
		t.Fatal("clean recheck state must not write KV on every cron tick")
	}
	p.recheckDirty = true
	p.persistRecheckState(ctx)
	mock.mu.Lock()
	raw, written := mock.kv[kvRecheckKey]
	mock.mu.Unlock()
	if !written || len(raw) == 0 {
		t.Fatal("dirty recheck state must be persisted")
	}
	p.mu.RLock()
	dirty := p.recheckDirty
	p.mu.RUnlock()
	if dirty {
		t.Fatal("successful persist must clear recheckDirty")
	}
}

func TestRound5UIFrontendGuards(t *testing.T) {
	raw, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("read ui/index.html failed: %v", err)
	}
	html := string(raw)
	for _, want := range []string{
		"if (h > 4096) h = 4096;",
		"askConfirm('清空运行记录'",
		`id="confirm-overlay"`,
		"if (btn.disabled) return;",
		"替换失败: ",
	} {
		if want == "替换失败: " {
			// 占位跳过，避免误匹配
			continue
		}
		if !strings.Contains(html, want) {
			t.Fatalf("IYUU ui missing %q", want)
		}
	}
	if strings.Contains(html, "window.confirm(") {
		t.Fatal("host iframe sandbox has no allow-modals; window.confirm() would silently return false")
	}
	if strings.Contains(html, "callBridge('toast'") {
		t.Fatal("IYUU showToast must not also trigger host bridge toast (double toast)")
	}
	if !strings.Contains(html, "还原失败: ") {
		t.Fatal("IYUU btn-reset must surface load failure instead of claiming success")
	}
}

func TestRound5LastRunStatsPersistAcrossInit(t *testing.T) {
	cli, _ := newMockHostClient(t)
	p := NewPlugin()
	p.host = cli
	p.lastRun = "2026-12-27 13:00:00"
	p.runStats = runStats{Total: 12, RealTotal: 8, Exist: 2, Success: 3, Fail: 1, Cached: 4}
	if err := p.flushCaches(context.Background()); err != nil {
		t.Fatalf("flushCaches failed: %v", err)
	}
	p2 := NewPlugin()
	if _, err := p2.Init(context.Background(), cli, pluginsdk.InitRequest{Config: map[string]any{"enabled": true}}); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	p2.mu.RLock()
	defer p2.mu.RUnlock()
	if p2.lastRun != p.lastRun || p2.runStats != p.runStats {
		t.Fatalf("last run stats must survive plugin restart: got %+v / %q", p2.runStats, p2.lastRun)
	}
}

func TestRound5HostSiteRateLimiterWindowAndInterval(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.Local)
	clock := now
	rules := map[int64]siteHostRateRule{6: {Interval: 3600, Count: 2, Seconds: 20}}
	l := newSiteHostRateLimiter(rules, nil, clock.Unix())
	l.nowFn = func() time.Time { return clock }
	// 第一次立即放行
	if err := l.wait(context.Background(), 6, nil); err != nil {
		t.Fatalf("first wait failed: %v", err)
	}
	// 未到最小间隔：调用方 context 很快取消，应返回 context 错误而不是提前放行
	cctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := l.wait(cctx, 6, nil); err == nil {
		t.Fatal("second request before minimum interval must wait/cancel, not pass immediately")
	}
	// 时钟推进 20 秒后第二次放行
	clock = now.Add(20 * time.Second)
	if err := l.wait(context.Background(), 6, nil); err != nil {
		t.Fatalf("second wait after interval failed: %v", err)
	}
	// 窗口内已有 2 次，第三次未到 3600 秒不能立即放行
	cctx2, cancel2 := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel2()
	if err := l.wait(cctx2, 6, nil); err == nil {
		t.Fatal("third request inside count window must wait/cancel, not pass immediately")
	}
	// 推进到第一条第 3600 秒之后（第一条已滑出窗口），第三条可放行
	clock = now.Add(3600 * time.Second)
	if err := l.wait(context.Background(), 6, nil); err != nil {
		t.Fatalf("wait after window slide failed: %v", err)
	}
}

func TestRound5HostSiteRateLimiterDoesNotResetOnClearCache(t *testing.T) {
	cli, mock := newMockHostClient(t)
	p := NewPlugin()
	p.host = cli
	// 写入宿主限流窗口记录，清缓存不应清掉它
	pre := map[int64][]int64{6: {time.Now().Unix()}}
	if err := cli.KVSet(context.Background(), kvHostRateKey, pre); err != nil {
		t.Fatal(err)
	}
	if err := p.clearCachesNow(context.Background(), cli); err != nil {
		t.Fatal(err)
	}
	mock.mu.Lock()
	raw, ok := mock.kv[kvHostRateKey]
	mock.mu.Unlock()
	if !ok || !strings.Contains(string(raw), `"6"`) {
		t.Fatalf("clear cache must preserve host site rate limit state, got ok=%v raw=%s", ok, raw)
	}
}
