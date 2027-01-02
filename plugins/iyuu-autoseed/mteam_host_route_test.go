package main

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// M-Team genDlToken 返回的 /api/rss/dlv2 一次性链接会 302 到独立 CDN 域名（如 fr1.halomt.com）。
// 若调用宿主 FetchSiteTorrent 时同时传 DownloadURL（dlv2 路径），宿主会跳过 MTorrent 换票分支，
// 按通用站点逻辑把相对路径解析到 Web 域 kp.m-team.cc/api/...，被 nginx 拒绝返回 403。
// 修复后 mteam 只传 TorrentID，且宿主通道优先于直连（直连按安全策略拒绝跨站重定向）。
func TestMTeamFetchOneURLRoutesToHostWithTorrentIDOnly(t *testing.T) {
	cliHost, m := newMockHostClient(t)
	raw, wantHash := makeTinyTorrent(t)
	m.onFetchTorrent = func(req pluginsdk.SiteFetchTorrentRequest) (int, any) {
		return 200, pluginsdk.SiteFetchTorrentResponse{DataBase64: base64.StdEncoding.EncodeToString(raw), StatusCode: 200}
	}
	p := NewPlugin()
	enableIYUUHostFeature(p, pluginsdk.HostFeatureSiteFetchTorrent)
	r := &v247Runtime{p: p, in: v247BatchInput{host: cliHost, cli: &http.Client{Timeout: 2 * time.Second}}}
	hs := &hostSiteInfo{ID: 1, Name: "馒头", URL: "https://kp.m-team.cc/", Domain: "m-team.cc", HasAPIKey: true}
	site := iyuuSite{ID: 3, Site: "m-team", Nickname: "馒头", BaseURL: "api.m-team.cc", DownloadPage: "api/torrent/genDlToken"}
	dlURL := "https://api.m-team.cc/api/rss/dlv2?sign=abc123&t=1798861825&tid=1326115&uid=373785"

	b, st, err := r.fetchOneURL(context.Background(), dlURL, true, "1326115", hs, site, "", true, nil)
	gotHash, _, ok := torrentInfoHashes(b)
	if err != nil || st != 200 || !ok || !strings.EqualFold(gotHash, wantHash) {
		t.Fatalf("mteam fetchOneURL should succeed via host: err=%v status=%d len=%d hash=%s want=%s", err, st, len(b), gotHash, wantHash)
	}
	m.mu.Lock()
	reqs := append([]pluginsdk.SiteFetchTorrentRequest(nil), m.torrentReqs...)
	m.mu.Unlock()
	if len(reqs) != 1 {
		t.Fatalf("expected 1 host FetchSiteTorrent request, got %d", len(reqs))
	}
	if reqs[0].SiteID != 1 || reqs[0].TorrentID != "1326115" {
		t.Fatalf("unexpected FetchSiteTorrent request: %+v", reqs[0])
	}
	if strings.TrimSpace(reqs[0].DownloadURL) != "" {
		t.Fatalf("mteam must pass empty DownloadURL so host uses MTorrent exchange branch, got %q", reqs[0].DownloadURL)
	}
}

func TestHostTorrentDownloadURLArgHostGuard(t *testing.T) {
	hs := &hostSiteInfo{ID: 1, URL: "https://kp.m-team.cc/", Domain: "m-team.cc"}
	// 1) 与站点 Web 主机一致：保持相对路径
	if got := hostTorrentDownloadURLArg("https://kp.m-team.cc/download.php?id=1&passkey=x", hs, "", "", "1"); got != "/download.php?id=1&passkey=x" {
		t.Fatalf("same web host should pass relative path, got %q", got)
	}
	// 2) 同站 API/CDN 子域：保留绝对 URL，避免被宿主相对化到 Web 主域
	apiURL := "https://api.m-team.cc/api/rss/dlv2?sign=a&tid=1&uid=2"
	if got := hostTorrentDownloadURLArg(apiURL, hs, "https://kp.m-team.cc/", "", "1"); got != apiURL {
		t.Fatalf("same-site api subdomain should pass absolute URL, got %q", got)
	}
	// 3) 跨站绝对链接：不传（返回空）
	if got := hostTorrentDownloadURLArg("https://cdn.other.example/file.torrent", hs, "https://kp.m-team.cc/", "", "1"); got != "" {
		t.Fatalf("cross-site url should be omitted, got %q", got)
	}
	// 4) M-Team + 有效 torrent_id：固定不传 download_url
	if got := hostTorrentDownloadURLArg(apiURL, hs, "https://kp.m-team.cc/", "mteam", "1326115"); got != "" {
		t.Fatalf("mteam with valid torrent id must omit download_url, got %q", got)
	}
	// 5) 无 Web 主机信息时保持旧行为
	empty := &hostSiteInfo{ID: 2}
	if got := hostTorrentDownloadURLArg("https://x.example/d.php?id=1", empty, "", "", "1"); got != "/d.php?id=1" {
		t.Fatalf("unknown web host should fallback to relative path, got %q", got)
	}
}

func TestAPIExchangedLinkTriesTorrentIDFirstThenAbsoluteFallback(t *testing.T) {
	cliHost, m := newMockHostClient(t)
	raw, wantHash := makeTinyTorrent(t)
	requests := 0
	m.onFetchTorrent = func(req pluginsdk.SiteFetchTorrentRequest) (int, any) {
		requests++
		if requests == 1 {
			return 502, map[string]any{"success": false, "message": "torrent_id-only path not supported"}
		}
		return 200, pluginsdk.SiteFetchTorrentResponse{DataBase64: base64.StdEncoding.EncodeToString(raw), StatusCode: 200}
	}
	p := NewPlugin()
	enableIYUUHostFeature(p, pluginsdk.HostFeatureSiteFetchTorrent)
	r := &v247Runtime{p: p, in: v247BatchInput{host: cliHost, cli: &http.Client{Timeout: 2 * time.Second}}}
	hs := &hostSiteInfo{ID: 5, Name: "示例", URL: "https://www.example.com/", Domain: "example.com"}
	site := iyuuSite{ID: 99, Site: "example", Nickname: "示例", BaseURL: "example.com", DownloadPage: "/v1/api/torrents/{}/download-link"}
	apiURL := "https://api.example.com/v1/api/download/42.torrent?token=abc"
	b, st, err := r.fetchOneURL(context.Background(), apiURL, true, "42", hs, site, "", true, nil)
	gotHash, _, ok := torrentInfoHashes(b)
	if err != nil || st != 200 || !ok || !strings.EqualFold(gotHash, wantHash) {
		t.Fatalf("absolute fallback should succeed: err=%v status=%d ok=%v", err, st, ok)
	}
	m.mu.Lock()
	reqs := append([]pluginsdk.SiteFetchTorrentRequest(nil), m.torrentReqs...)
	m.mu.Unlock()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 host requests (torrent_id then absolute url), got %d", len(reqs))
	}
	if reqs[0].TorrentID != "42" || strings.TrimSpace(reqs[0].DownloadURL) != "" {
		t.Fatalf("first request must pass only torrent_id, got %+v", reqs[0])
	}
	if reqs[1].TorrentID != "42" || reqs[1].DownloadURL != apiURL {
		t.Fatalf("fallback request must pass absolute api url, got %+v", reqs[1])
	}
}
