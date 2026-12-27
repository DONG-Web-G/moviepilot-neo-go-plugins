package main

import (
	"context"
	"encoding/base64"
	"net/http"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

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
