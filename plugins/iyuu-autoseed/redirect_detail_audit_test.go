package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestFetchTorrentDirectFollowsSameSiteRedirect(t *testing.T) {
	var redirectedHit atomic.Int32
	var gotCookie atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/download.php":
			http.Redirect(w, r, "/real.torrent", http.StatusFound)
		case "/real.torrent":
			redirectedHit.Add(1)
			gotCookie.Store(r.Header.Get("Cookie"))
			_, _ = w.Write([]byte("d4:infod4:name4:testee"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	body, status, err := fetchTorrentDirect(context.Background(), srv.Client(), srv.URL+"/download.php", "uid=1; passkey=abc")
	if err != nil {
		t.Fatalf("同站 302 应自动跟随: %v", err)
	}
	if status != http.StatusOK || !strings.HasPrefix(string(body), "d4:info") {
		t.Fatalf("应返回重定向后的种子内容: status=%d body=%q", status, string(body))
	}
	if redirectedHit.Load() != 1 {
		t.Fatalf("重定向目标应请求 1 次，实际 %d", redirectedHit.Load())
	}
	if c, _ := gotCookie.Load().(string); !strings.Contains(c, "passkey=abc") {
		t.Fatalf("同站重定向应保留 Cookie，实际 %q", c)
	}
}

func TestFetchTorrentDirectRejectsCrossSiteRedirect(t *testing.T) {
	var otherHit atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherHit.Add(1)
		_, _ = w.Write([]byte("d4:info-should-not-reach"))
	}))
	defer other.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(other.URL, "127.0.0.1", "localhost", 1)+"/steal", http.StatusFound)
	}))
	defer origin.Close()

	_, status, err := fetchTorrentDirect(context.Background(), origin.Client(), origin.URL+"/download.php", "passkey=abc")
	if err == nil || !strings.Contains(err.Error(), "重定向被拒绝") {
		t.Fatalf("跨站重定向必须被拒绝，err=%v status=%d", err, status)
	}
	if otherHit.Load() != 0 {
		t.Fatalf("跨站目标不得被请求，实际 %d 次", otherHit.Load())
	}
}

func TestFetchTorrentDirectLimitsRedirectHops(t *testing.T) {
	var hits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, srv.URL+"/loop", http.StatusFound)
	}))
	defer srv.Close()

	_, status, err := fetchTorrentDirect(context.Background(), srv.Client(), srv.URL+"/loop", "")
	if err == nil || !strings.Contains(err.Error(), "重定向次数过多") {
		t.Fatalf("循环重定向应报次数过多，err=%v status=%d", err, status)
	}
	if hits.Load() != maxTorrentRedirects+1 {
		t.Fatalf("请求次数应为 %d，实际 %d", maxTorrentRedirects+1, hits.Load())
	}
}

func TestDetailPageUnavailableReason(t *testing.T) {
	errorPage := []byte(`<html><head><title>Audiences :: 错误 - Powered by NexusPHP</title></head><body>...</body></html>`)
	if got := detailPageUnavailableReason(errorPage); !strings.HasPrefix(got, "候选种子详情页错误") {
		t.Fatalf("错误页应识别为候选失效，实际 %q", got)
	}
	notFound := []byte(`<html><head><title>站点</title></head><body><div>种子不存在</div></body></html>`)
	if got := detailPageUnavailableReason(notFound); !strings.Contains(got, "种子不存在") {
		t.Fatalf("正文提示种子不存在应被识别，实际 %q", got)
	}
	normal := []byte(`<html><head><title>种子详情 - Powered by NexusPHP</title></head><body><a href="download.php?id=1">下载</a></body></html>`)
	if got := detailPageUnavailableReason(normal); got != "" {
		t.Fatalf("正常详情页不应判定失效，实际 %q", got)
	}
}

func TestDetailPageCandidatesReturnsDetailUnavailableError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/details.php" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><head><title>Audiences :: 错误 - Powered by NexusPHP</title></head><body>not found</body></html>`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	r := &v247Runtime{p: NewPlugin(), in: v247BatchInput{cli: srv.Client()}}
	site := iyuuSite{ID: 6, Site: "audiences.me", Nickname: "观众", BaseURL: srv.URL,
		DetailsPage: "details.php?id={id}&hit=1", DownloadPage: "download.php?id={}&downhash={downHash}"}
	hs := &hostSiteInfo{URL: srv.URL, Domain: "127.0.0.1"}
	_, err := r.detailPageCandidates(context.Background(), hs, site, "747192", "")
	if err == nil || !isDetailUnavailableError(err) {
		t.Fatalf("错误详情页应返回 detailUnavailableError，实际 %v", err)
	}
	if !strings.Contains(err.Error(), "候选种子详情页错误") {
		t.Fatalf("错误文案应保留可读原因: %v", err)
	}
	if isDetailUnavailableError(context.Canceled) {
		t.Fatalf("普通错误不应被识别为候选失效")
	}
}

func TestDeadCandidateCacheKeyAndTTL(t *testing.T) {
	if got := deadCandidateKey(" ABC ", 6, " 747192 "); got != "abc|6|747192" {
		t.Fatalf("deadCandidateKey = %q", got)
	}
	if got := deadCandidateKey("abc", 6, ""); got != "" {
		t.Fatalf("空 tid 不应缓存，got %q", got)
	}
	if got := deadCandidateKey("abc", 6, "null"); got != "" {
		t.Fatalf("null tid 不应缓存，got %q", got)
	}
	p := NewPlugin()
	key := deadCandidateKey("abc", 6, "747192")
	if p.isDeadCandidate(key, 1000) {
		t.Fatalf("未标记前不应命中失效缓存")
	}
	p.markDeadCandidate(key, 1000, 7*86400)
	if !p.isDeadCandidate(key, 1000+7*86400-1) {
		t.Fatalf("冷却期内应命中失效缓存")
	}
	if p.isDeadCandidate(key, 1000+7*86400+1) {
		t.Fatalf("过期后不应再命中失效缓存")
	}
	p.markDeadCandidate("other|6|1", 1000, 100)
	if p.isDeadCandidate("other|6|1", 1000) != true {
		t.Fatalf("新标记应立即生效")
	}
}
