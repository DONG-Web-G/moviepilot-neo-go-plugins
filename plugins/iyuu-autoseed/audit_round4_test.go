package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func enableIYUUHostFeature(p *Plugin, features ...string) {
	p.mu.Lock()
	if p.hostFeatures == nil {
		p.hostFeatures = map[string]bool{}
	}
	for _, f := range features {
		p.hostFeatures[strings.ToLower(strings.TrimSpace(f))] = true
	}
	p.mu.Unlock()
}

func TestRound4IYUUCronTriStateSerialization(t *testing.T) {
	// 禁用时返回非 nil 空切片：v1.0.15 CronJobs 无 omitempty，序列化后必须是 [] 供宿主显式清空旧 cron。
	p := NewPlugin()
	p.cfg.Enabled = false
	raw, err := json.Marshal(pluginsdk.InitResponse{OK: true, CronJobs: p.cronJobsLocked()})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"cron_jobs":[]`) {
		t.Fatalf("disabled plugin must serialize explicit empty cron_jobs: %s", raw)
	}
	var round pluginsdk.HealthResponse
	if err := json.Unmarshal(raw, &round); err != nil {
		t.Fatal(err)
	}
	if round.CronJobs == nil || len(round.CronJobs) != 0 {
		t.Fatalf("host deserialization must see non-nil empty cron_jobs, got %#v", round.CronJobs)
	}
}

func TestRound4IYUUHostFetchSiteTorrentLossless(t *testing.T) {
	cliHost, m := newMockHostClient(t)
	raw, wantHash := makeTinyTorrent(t)
	m.onFetchTorrent = func(req pluginsdk.SiteFetchTorrentRequest) (int, any) {
		return 200, pluginsdk.SiteFetchTorrentResponse{
			DataBase64:  base64.StdEncoding.EncodeToString(raw),
			Filename:    "test.torrent",
			ContentType: "application/x-bittorrent",
			StatusCode:  200,
		}
	}
	p := NewPlugin()
	enableIYUUHostFeature(p, pluginsdk.HostFeatureSiteFetchTorrent)

	directHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directHits++
		w.WriteHeader(500)
	}))
	defer srv.Close()

	hs := &hostSiteInfo{ID: 7, Name: "M-Team", Domain: "m-team.cc", HasAPIKey: true}
	b, status, err := p.downloadTorrentForCandidate(context.Background(), srv.Client(), cliHost, hs, "", "12345", false, "", "", wantHash, "mteam")
	if err != nil || string(b) != string(raw) {
		t.Fatalf("host FetchSiteTorrent should decode lossless torrent: err=%v len=%d status=%d", err, len(b), status)
	}
	if directHits != 0 {
		t.Fatalf("host fetch success should not hit direct downloader, hits=%d", directHits)
	}
	m.mu.Lock()
	reqs := append([]pluginsdk.SiteFetchTorrentRequest(nil), m.torrentReqs...)
	m.mu.Unlock()
	if len(reqs) != 1 || reqs[0].SiteID != 7 || reqs[0].TorrentID != "12345" || reqs[0].DownloadURL != "" {
		t.Fatalf("unexpected fetch-torrent request: %#v", reqs)
	}

	// 宿主返回种子 info_hash 与候选不一致时必须拒绝。
	if b2, _, err2 := p.downloadTorrentForCandidate(context.Background(), srv.Client(), cliHost, hs, "", "12345", false, "", "", strings.Repeat("a", 40), "mteam"); err2 == nil || len(b2) != 0 {
		t.Fatalf("mismatched host torrent hash must be rejected: len=%d err=%v", len(b2), err2)
	}
}

func TestRound4IYYUSiteFetchRawBodyBase64(t *testing.T) {
	cliHost, m := newMockHostClient(t)
	raw, wantHash := makeTinyTorrent(t)
	m.onSiteFetch = func(req pluginsdk.SiteFetchRequest) (int, any) {
		return 200, pluginsdk.SiteFetchResponse{
			StatusCode:   200,
			ContentType:  "application/x-bittorrent",
			BodyBase64:   base64.StdEncoding.EncodeToString(raw),
			BodyEncoding: pluginsdk.SiteFetchBodyEncodingBase64,
		}
	}
	p := NewPlugin() // 未开启 site.fetch_torrent 特性，强制走 SiteFetch 兼容路径
	hs := &hostSiteInfo{ID: 8, HasCookie: true}

	// 直连模拟未登录 HTML，确认最终成功来自宿主 SiteFetch base64 无损解码。
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html>login required</html>"))
	}))
	defer srv.Close()
	b, _, err := p.downloadTorrentForCandidate(context.Background(), srv.Client(), cliHost, hs, "https://pt.example.com/download.php?id=9", "9", false, "", "", wantHash, "")
	if err != nil || string(b) != string(raw) {
		t.Fatalf("SiteFetch base64 body should be decoded losslessly: err=%v len=%d", err, len(b))
	}
	m.mu.Lock()
	reqs := append([]pluginsdk.SiteFetchRequest(nil), m.siteFetchReq...)
	m.mu.Unlock()
	if len(reqs) != 1 || reqs[0].URL != "/download.php?id=9" || reqs[0].Target != pluginsdk.SiteFetchTargetWeb {
		t.Fatalf("unexpected SiteFetch request: %#v", reqs)
	}

	// fetchPageHTML 同样支持 base64 文本响应（v1.0.15 RawBody）。
	m.mu.Lock()
	m.onSiteFetch = func(req pluginsdk.SiteFetchRequest) (int, any) {
		html := []byte("<html><body>detail page ok</body></html>")
		return 200, pluginsdk.SiteFetchResponse{
			StatusCode:   200,
			ContentType:  "text/html; charset=utf-8",
			BodyBase64:   base64.StdEncoding.EncodeToString(html),
			BodyEncoding: pluginsdk.SiteFetchBodyEncodingBase64,
		}
	}
	m.mu.Unlock()
	page, err := NewPlugin().fetchPageHTML(context.Background(), srv.Client(), cliHost, hs, "https://pt.example.com/details.php?id=1#frag", "")
	if err != nil || !strings.Contains(string(page), "detail page ok") {
		t.Fatalf("fetchPageHTML base64 decode failed: %q err=%v", string(page), err)
	}
}

func TestRound4IYYUSiteSummaryCapabilitiesAndMTeamGate(t *testing.T) {
	sites := []pluginsdk.SiteSummary{{
		ID: 3, Name: "M-Team", Domain: "m-team.cc", Enabled: true,
		Schema: "MTorrent", SupportsAPI: true, APIURLHost: "api.m-team.cc",
		HasAPIKey: true, HasCookie: true, RSS: true,
	}}
	hs := matchHostSite("m-team.cc", sites)
	if hs == nil {
		t.Fatal("site should match")
	}
	if !hs.SupportsAPI || hs.APIURLHost != "api.m-team.cc" || hs.Schema != "MTorrent" || !hs.RSS || !hs.HasAPIKey || !hs.HasCookie {
		t.Fatalf("SiteSummary capability fields not mapped: %#v", hs)
	}

	cliHost, m := newMockHostClient(t)
	m.onSiteFetch = func(req pluginsdk.SiteFetchRequest) (int, any) {
		return 200, pluginsdk.SiteFetchResponse{StatusCode: 200, Body: `{"data":"https://api.m-team.cc/host"}`}
	}
	p := NewPlugin()
	enableIYUUHostFeature(p, pluginsdk.HostFeatureSiteFetchAPI)
	// 宿主明确宣告该站点 Schema 不支持 API 通道：跳过宿主 SiteFetch 调用，直接走本地 APIKey 直连。
	unsupported := &hostSiteInfo{ID: 3, HasAPIKey: true, SupportsAPI: false}
	directCalls := 0
	httpCli := &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		directCalls++
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"data":"https://api.m-team.cc/direct"}`)),
		}, nil
	})}
	site := iyuuSite{BaseURL: "https://m-team.cc", APIKey: "local-key"}
	dl, err := p.mteamDownloadURL(context.Background(), httpCli, cliHost, unsupported, site, site.BaseURL, "42")
	if err != nil || dl != "https://api.m-team.cc/direct" || directCalls != 1 {
		t.Fatalf("unsupported API schema should skip host call and use direct: dl=%q err=%v direct=%d", dl, err, directCalls)
	}
	m.mu.Lock()
	sfCount := len(m.siteFetchReq)
	m.mu.Unlock()
	if sfCount != 0 {
		t.Fatalf("host SiteFetch must be skipped when SupportsAPI=false, got %d calls", sfCount)
	}
}
