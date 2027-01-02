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

	b, st, err := r.fetchOneURL(context.Background(), dlURL, true, "1326115", hs, site, "", nil)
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
