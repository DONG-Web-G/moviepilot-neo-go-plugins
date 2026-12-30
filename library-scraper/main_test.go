package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type fakeHost struct {
	mu      sync.Mutex
	saved   []map[string]any
	saveErr error
	convert func(ctx context.Context, req pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error)

	features   map[string]bool
	bridgeFn   func(ctx context.Context, req pluginsdk.LocalMediaScrapeRequest) (*pluginsdk.LocalMediaScrapeResponse, error)
	bridgeReqs []pluginsdk.LocalMediaScrapeRequest
	history    []pluginsdk.TransferHistoryEntry
	historyErr error
	histCalls  int
}

func (f *fakeHost) ConfigSave(_ context.Context, cfg map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return f.saveErr
	}
	cp := make(map[string]any, len(cfg))
	for k, v := range cfg {
		cp[k] = v
	}
	f.saved = append(f.saved, cp)
	return nil
}

func (f *fakeHost) ConvertMediaIdentity(ctx context.Context, req pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
	if f.convert != nil {
		return f.convert(ctx, req)
	}
	return nil, nil
}

func (f *fakeHost) HasHostFeature(_ context.Context, feature string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.features[strings.ToLower(strings.TrimSpace(feature))]
}

func (f *fakeHost) ScrapeLocalMedia(ctx context.Context, req pluginsdk.LocalMediaScrapeRequest) (*pluginsdk.LocalMediaScrapeResponse, error) {
	f.mu.Lock()
	f.bridgeReqs = append(f.bridgeReqs, req)
	fn := f.bridgeFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return &pluginsdk.LocalMediaScrapeResponse{
		Success: true, Message: "ok", Path: req.Path, Mode: req.Mode,
		WrittenFiles: []string{req.Path},
	}, nil
}

func (f *fakeHost) ListTransferHistory(_ context.Context, req pluginsdk.ListTransferHistoryRequest) (*pluginsdk.TransferHistoryPage, error) {
	f.mu.Lock()
	f.histCalls++
	hist := append([]pluginsdk.TransferHistoryEntry(nil), f.history...)
	err := f.historyErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	page := req.Page
	if page < 1 {
		page = 1
	}
	count := req.Count
	if count <= 0 {
		count = 50
	}
	start := (page - 1) * count
	if start >= len(hist) {
		return &pluginsdk.TransferHistoryPage{Items: []pluginsdk.TransferHistoryEntry{}, Page: page, Count: count, HasMore: false}, nil
	}
	end := start + count
	if end > len(hist) {
		end = len(hist)
	}
	return &pluginsdk.TransferHistoryPage{
		Items: append([]pluginsdk.TransferHistoryEntry(nil), hist[start:end]...),
		Page:  page, Count: count, HasMore: end < len(hist),
	}, nil
}

func (f *fakeHost) saveCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.saved)
}

func (f *fakeHost) lastSaved() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.saved) == 0 {
		return nil
	}
	cp := make(map[string]any, len(f.saved[len(f.saved)-1]))
	for k, v := range f.saved[len(f.saved)-1] {
		cp[k] = v
	}
	return cp
}

func (f *fakeHost) bridgeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.bridgeReqs)
}

func (f *fakeHost) bridgeCall(i int) pluginsdk.LocalMediaScrapeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bridgeReqs[i]
}

func (f *fakeHost) resetBridge() {
	f.mu.Lock()
	f.bridgeReqs = nil
	f.mu.Unlock()
}

func (f *fakeHost) historyCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.histCalls
}

type scrapeCall struct {
	Method string
	Path   string
	APIKey string
	Body   map[string]any
}

type captureServer struct {
	mu    sync.Mutex
	calls []scrapeCall
	srv   *httptest.Server
}

func newCaptureServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, body map[string]any)) *captureServer {
	t.Helper()
	cs := &captureServer{}
	cs.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		cs.mu.Lock()
		cs.calls = append(cs.calls, scrapeCall{Method: r.Method, Path: r.URL.Path, APIKey: r.Header.Get("X-API-KEY"), Body: body})
		cs.mu.Unlock()
		handler(w, r, body)
	}))
	t.Cleanup(cs.srv.Close)
	return cs
}

func (cs *captureServer) callCount() int {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return len(cs.calls)
}

func (cs *captureServer) call(i int) scrapeCall {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return cs.calls[i]
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func waitFor(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", desc)
}

func decodeAction(t *testing.T, resp *pluginsdk.ActionResponse) (success bool, message string, data map[string]any) {
	t.Helper()
	var env struct {
		Success bool           `json:"success"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &env); err != nil {
		t.Fatalf("解析动作响应失败: %v body=%s", err, string(resp.Body))
	}
	return env.Success, env.Message, env.Data
}

func intPtr(v int) *int { return &v }

func TestParseConfigNormalization(t *testing.T) {
	cfg, warns, err := parseConfig(defaults(), map[string]any{
		"enabled":       "true",
		"onlyonce":      "yes",
		"cron":          "",
		"mode":          "force_all",
		"api_url":       "http://127.0.0.1:3001/",
		"api_token":     " tok ",
		"scraper_paths": "/media/movies",
	}, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(warns) != 0 {
		t.Fatalf("合法配置不应产生 warning，实际 %v", warns)
	}
	if !cfg.Enabled || !cfg.OnlyOnce {
		t.Fatalf("布尔字符串解析失败: %+v", cfg)
	}
	if cfg.Cron != defaultCron {
		t.Fatalf("空 cron 应回退默认，实际 %q", cfg.Cron)
	}
	if cfg.APIURL != "http://127.0.0.1:3001" {
		t.Fatalf("api_url 末尾斜杠未清理: %q", cfg.APIURL)
	}
	if cfg.APIToken != "tok" {
		t.Fatalf("api_token 未 trim: %q", cfg.APIToken)
	}
	if cfg.Mode != "force_all" {
		t.Fatalf("mode 应保留 force_all，实际 %q", cfg.Mode)
	}

	cfg, warns, err = parseConfig(defaults(), map[string]any{
		"cron":    "bad cron",
		"mode":    "weird",
		"api_url": "ftp://example.com",
	}, false)
	if err != nil {
		t.Fatalf("非严格模式不应报错: %v", err)
	}
	if cfg.Cron != defaultCron || cfg.APIURL != defaultAPIURL || cfg.Mode != "" {
		t.Fatalf("非法值未回退: %+v", cfg)
	}
	if len(warns) != 3 {
		t.Fatalf("期望 3 条 warning，实际 %d: %v", len(warns), warns)
	}

	if _, _, err := parseConfig(defaults(), map[string]any{"cron": "bad cron"}, true); err == nil {
		t.Fatalf("严格模式应拒绝非法 cron")
	}
	if _, _, err := parseConfig(defaults(), map[string]any{"api_url": "ftp://example.com"}, true); err == nil {
		t.Fatalf("严格模式应拒绝非法 api_url")
	}
}

func TestResolveAPITokenAndURL(t *testing.T) {
	t.Setenv("API_TOKEN", "env-token")
	if got := resolveAPIToken(Config{}); got != "env-token" {
		t.Fatalf("env token 回退失败: %q", got)
	}
	if got := resolveAPIToken(Config{APIToken: "cfg-token"}); got != "cfg-token" {
		t.Fatalf("配置 token 应优先: %q", got)
	}
	t.Setenv("API_TOKEN", "")
	if got := resolveAPIToken(Config{}); got != "" {
		t.Fatalf("空 token 应为空: %q", got)
	}
	t.Setenv("MP_PUBLIC_URL", "http://neohost:9999/")
	if got, err := resolveAPIURL(""); err != nil || got != "http://neohost:9999" {
		t.Fatalf("MP_PUBLIC_URL 回退失败: %q %v", got, err)
	}
	t.Setenv("MP_PUBLIC_URL", "")
	if got, err := resolveAPIURL(""); err != nil || got != defaultAPIURL {
		t.Fatalf("默认 API 地址错误: %q %v", got, err)
	}
	if _, err := resolveAPIURL("not-a-url"); err == nil {
		t.Fatalf("非法 api_url 应报错")
	}
}

func TestCronJobsFor(t *testing.T) {
	p := &Plugin{}
	if jobs := p.cronJobsFor(Config{Enabled: false}); jobs == nil || len(jobs) != 0 {
		t.Fatalf("禁用时应返回非 nil 空切片，实际 %#v", jobs)
	}
	jobs := p.cronJobsFor(Config{Enabled: true, Cron: ""})
	if len(jobs) != 1 || jobs[0].Expr != defaultCron || jobs[0].ID != cronJobID || jobs[0].Action != "/run" {
		t.Fatalf("默认 cron 错误: %#v", jobs)
	}
	jobs = p.cronJobsFor(Config{Enabled: true, Cron: "*/15 * * * *"})
	if len(jobs) != 1 || jobs[0].Expr != "*/15 * * * *" {
		t.Fatalf("自定义 cron 未保留: %#v", jobs)
	}
	jobs = p.cronJobsFor(Config{Enabled: true, Cron: "not a cron"})
	if len(jobs) != 1 || jobs[0].Expr != defaultCron {
		t.Fatalf("非法 cron 应回退默认: %#v", jobs)
	}
}

func TestRuntimeStatus(t *testing.T) {
	p := &Plugin{cfg: Config{Enabled: true, Cron: "0 2 * * *"}}
	enabled, nav, jobs := p.RuntimeStatus(context.Background())
	if !enabled || nav != nil || len(jobs) != 1 || jobs[0].Expr != "0 2 * * *" {
		t.Fatalf("RuntimeStatus 错误: enabled=%v nav=%v jobs=%#v", enabled, nav, jobs)
	}
}

func TestParseNFOIdentity(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		xml  string
		src  string
		id   string
	}{
		{"tmdb uniqueid", `<movie><uniqueid type="tmdb">123</uniqueid></movie>`, "tmdb", "123"},
		{"legacy tmdbid", `<movie><tmdbid>456</tmdbid></movie>`, "tmdb", "456"},
		{"imdb uniqueid", `<movie><uniqueid type="imdb">tt0133093</uniqueid></movie>`, "imdb", "tt0133093"},
		{"imdb bare digits", `<movie><uniqueid type="imdb">1234567</uniqueid></movie>`, "imdb", "tt1234567"},
		{"tvdb legacy", `<tvshow><tvdbid>81189</tvdbid></tvshow>`, "tvdb", "81189"},
		{"douban uniqueid", `<movie><uniqueid type="douban">12345</uniqueid></movie>`, "douban", "12345"},
		{"bangumi uniqueid", `<tvshow><uniqueid type="bangumi">987</uniqueid></tvshow>`, "bangumi", "987"},
		{"anilist uniqueid", `<tvshow><uniqueid type="anilist">654</uniqueid></tvshow>`, "anilist", "654"},
		{"priority tmdb over imdb", `<movie><uniqueid type="imdb">tt0133093</uniqueid><uniqueid type="tmdb">42</uniqueid></movie>`, "tmdb", "42"},
		{"invalid tmdb falls back imdb", `<movie><uniqueid type="tmdb">abc</uniqueid><uniqueid type="imdb">tt0133093</uniqueid></movie>`, "imdb", "tt0133093"},
		{"invalid imdb ignored", `<movie><uniqueid type="imdb">oops</uniqueid><tmdbid>7</tmdbid></movie>`, "tmdb", "7"},
		{"unknown only", `<movie><uniqueid type="custom">x</uniqueid></movie>`, "", ""},
	}
	for _, tc := range cases {
		path := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "_")+".nfo")
		writeFile(t, path, tc.xml)
		src, id := parseNFOIdentity(path)
		if src != tc.src || id != tc.id {
			t.Errorf("%s: got (%q,%q), want (%q,%q)", tc.name, src, id, tc.src, tc.id)
		}
	}
	if src, id := parseNFOIdentity(filepath.Join(dir, "missing.nfo")); src != "" || id != "" {
		t.Fatalf("不存在 NFO 应返回空: %q %q", src, id)
	}
}

func TestTVSeasonAndEpisodeParsing(t *testing.T) {
	seasonCases := []struct {
		name string
		want int
		ok   bool
	}{
		{"Season 01", 1, true},
		{"Season.2", 2, true},
		{"S03", 3, true},
		{"第4季", 4, true},
		{"Season 01 1080p", 1, true},
		{"S05 WEB-DL", 5, true},
		{"Specials", 0, true},
		{"Specials 1080p", 0, true},
		{"Show", 0, false},
		{"Show 2020", 0, false},
	}
	for _, tc := range seasonCases {
		got, ok := parseSeasonDirName(tc.name)
		if ok != tc.ok || (ok && got != tc.want) {
			t.Errorf("parseSeasonDirName(%q)=(%d,%v), want (%d,%v)", tc.name, got, ok, tc.want, tc.ok)
		}
	}
	epCases := []struct {
		name   string
		season *int
		ep     int
		ok     bool
	}{
		{"Show.S01E02.1080p.mkv", intPtr(1), 2, true},
		{"Show.S01.E03.mkv", intPtr(1), 3, true},
		{"Show.1x04.mkv", intPtr(1), 4, true},
		{"Show.第1季第5集.mkv", intPtr(1), 5, true},
		{"Show.E06.mkv", nil, 6, true},
		{"Show.EP07.mkv", nil, 7, true},
		{"Show.第8集.mkv", nil, 8, true},
		{"Show.S02.mkv", nil, 0, false},
		{"movie.mkv", nil, 0, false},
	}
	for _, tc := range epCases {
		s, e, ok := parseEpisodeFromFilename(tc.name)
		if ok != tc.ok {
			t.Errorf("parseEpisodeFromFilename(%q) ok=%v, want %v", tc.name, ok, tc.ok)
			continue
		}
		if !ok {
			continue
		}
		if (s == nil) != (tc.season == nil) || (s != nil && *s != *tc.season) || e == nil || *e != tc.ep {
			t.Errorf("parseEpisodeFromFilename(%q)=(%v,%v), want (%v,%d)", tc.name, ptrText(s), ptrText(e), ptrText(tc.season), tc.ep)
		}
	}
}

func ptrText(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

func TestParseSeasonRange(t *testing.T) {
	cases := []struct {
		raw  string
		want []int
	}{
		{"S01", []int{1}},
		{"s02", []int{2}},
		{"S01-S03", []int{1, 2, 3}},
		{"S01-3", []int{1, 2, 3}},
		{"S00-S01", []int{0, 1}},
		{"", nil},
		{"S01-S60", nil},
		{"1-3", nil},
	}
	for _, tc := range cases {
		got := parseSeasonRange(tc.raw)
		if len(got) != len(tc.want) {
			t.Errorf("parseSeasonRange(%q)=%v, want %v", tc.raw, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("parseSeasonRange(%q)=%v, want %v", tc.raw, got, tc.want)
				break
			}
		}
	}
}

func TestScanDiscoversTVSeasonAndEpisodeTargets(t *testing.T) {
	root := t.TempDir()
	movieDir := filepath.Join(root, "电影", "Movie (2020)")
	writeFile(t, filepath.Join(movieDir, "movie.mkv"), "x")
	writeFile(t, filepath.Join(movieDir, "movie.nfo"), `<movie><uniqueid type="tmdb">100</uniqueid></movie>`)

	tvShow := filepath.Join(root, "电视剧", "Show")
	writeFile(t, filepath.Join(tvShow, "Season 01", "Show.S01E01.mkv"), "x")
	writeFile(t, filepath.Join(tvShow, "Season 01", "Show.S01E02.mkv"), "x")
	writeFile(t, filepath.Join(tvShow, "tvshow.nfo"), `<tvshow><uniqueid type="imdb">tt1234567</uniqueid></tvshow>`)

	// 应被忽略的目录/文件：.trickplay、排除目录、非媒体文件。
	writeFile(t, filepath.Join(tvShow, ".trickplay", "thumb.mkv"), "x")
	writeFile(t, filepath.Join(root, "电视剧", "Excluded", "Excluded.S01E01.mkv"), "x")
	writeFile(t, filepath.Join(movieDir, "notes.txt"), "x")

	p := &Plugin{}
	cfg := Config{
		ScraperPaths: strings.Join([]string{movieDir, filepath.Join(root, "电视剧")}, "\n"),
		ExcludePaths: filepath.Join(root, "电视剧", "Excluded"),
	}
	items := p.scanWithConfig(cfg)

	key := func(path, target string) string { return path + "|" + target }
	found := map[string]ScrapeItem{}
	for _, it := range items {
		found[key(it.Path, it.TargetType)] = it
	}
	if len(items) != 5 {
		t.Fatalf("期望 5 个目标（电影目录 + 剧集根 + 季目录 + 2 单集），实际 %d: %#v", len(items), items)
	}
	movie, ok := found[key(movieDir, "dir")]
	if !ok {
		t.Fatalf("缺少电影目录目标: %#v", items)
	}
	if movie.Type != "电影" || movie.MediaSource != "tmdb" || movie.MediaID != "100" {
		t.Fatalf("电影目标错误: %#v", movie)
	}
	show, ok := found[key(tvShow, "dir")]
	if !ok {
		t.Fatalf("缺少剧集根目标: %#v", items)
	}
	if show.Type != "电视剧" || show.MediaSource != "imdb" || show.MediaID != "tt1234567" || show.Season != nil {
		t.Fatalf("剧集根目标错误: %#v", show)
	}
	seasonDir := filepath.Join(tvShow, "Season 01")
	seasonItem, ok := found[key(seasonDir, "dir")]
	if !ok {
		t.Fatalf("缺少季目录目标: %#v", items)
	}
	if seasonItem.Type != "电视剧" || seasonItem.MediaSource != "imdb" || seasonItem.MediaID != "tt1234567" ||
		seasonItem.Season == nil || *seasonItem.Season != 1 {
		t.Fatalf("季目录目标错误（应继承父目录 tvshow.nfo 身份）: %#v", seasonItem)
	}
	ep1 := filepath.Join(seasonDir, "Show.S01E01.mkv")
	e1, ok := found[key(ep1, "file")]
	if !ok {
		t.Fatalf("缺少单集目标 1: %#v", items)
	}
	if e1.Type != "电视剧" || e1.MediaSource != "imdb" || e1.MediaID != "tt1234567" ||
		e1.Season == nil || *e1.Season != 1 || e1.Episode == nil || *e1.Episode != 1 {
		t.Fatalf("单集目标 1 错误: %#v", e1)
	}
	ep2 := filepath.Join(seasonDir, "Show.S01E02.mkv")
	e2, ok := found[key(ep2, "file")]
	if !ok || e2.Episode == nil || *e2.Episode != 2 || e2.Season == nil || *e2.Season != 1 {
		t.Fatalf("单集目标 2 错误: %#v", e2)
	}
	// 目录目标必须排在单集目标之前，便于 missing_only 先落剧集/季级资产。
	lastDirIdx, firstFileIdx := -1, len(items)
	for i, it := range items {
		if it.TargetType == "dir" {
			lastDirIdx = i
		}
		if it.TargetType == "file" && firstFileIdx == len(items) {
			firstFileIdx = i
		}
	}
	if lastDirIdx > firstFileIdx {
		t.Fatalf("目录目标应排在单集目标之前: %#v", items)
	}
}

func TestRunScrapeIdentityMappingAndAuth(t *testing.T) {
	cs := newCaptureServer(t, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"message":"ok"}`))
	})
	host := &fakeHost{convert: func(_ context.Context, req pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
		switch {
		case req.Source == "imdb" && req.MediaID == "tt0133093":
			return &pluginsdk.MediaCandidate{TMDBID: 603, Title: "Matrix"}, nil
		case req.Source == "tvdb":
			return nil, errors.New("tvdb unavailable")
		}
		return nil, nil
	}}
	p := &Plugin{host: host}
	items := []ScrapeItem{
		{Path: "/media/movie", Type: "电影", TargetType: "dir", MediaSource: "tmdb", MediaID: "100"},
		{Path: "/media/matrix", Type: "电影", TargetType: "dir", MediaSource: "imdb", MediaID: "tt0133093"},
		{Path: "/media/douban", Type: "电影", TargetType: "dir", MediaSource: "douban", MediaID: "12345"},
		{Path: "/media/tv", Type: "电视剧", TargetType: "dir", MediaSource: "tvdb", MediaID: "81189"},
	}
	results := p.runScrape(context.Background(), items, cs.srv.URL, "secret-token")
	if len(results) != 4 {
		t.Fatalf("期望 4 条结果，实际 %d", len(results))
	}
	for i, res := range results {
		if !res.OK {
			t.Fatalf("结果 %d 应成功: %+v", i, res)
		}
	}
	if cs.callCount() != 4 {
		t.Fatalf("期望 4 次请求，实际 %d", cs.callCount())
	}
	if got := cs.call(0); got.Path != scrapeAPIEndpoint || got.Method != http.MethodPost || got.APIKey != "secret-token" {
		t.Fatalf("请求基础信息错误: %+v", got)
	}
	if got := cs.call(0).Body; got["path"] != "/media/movie" || got["type_name"] != "movie" || got["tmdbid"] != float64(100) || got["media_source"] != "themoviedb" || got["mode"] != "missing_only" {
		t.Fatalf("TMDB 请求体错误: %#v", got)
	}
	if got := cs.call(1).Body; got["tmdbid"] != float64(603) || got["media_source"] != "themoviedb" {
		t.Fatalf("IMDb 转换请求体错误: %#v", got)
	}
	if got := cs.call(2).Body; got["media_source"] != "douban" || got["media_id"] != "12345" || got["tmdbid"] != nil {
		t.Fatalf("豆瓣请求体错误: %#v", got)
	}
	if got := cs.call(3).Body; got["tmdbid"] != nil || got["media_source"] != nil {
		t.Fatalf("TVDB 转换失败应回退路径识别，实际请求体: %#v", got)
	}
}

func TestRunScrapeFailureClassification(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		wantOK   bool
		wantText string
	}{
		{"http 200 success false", http.StatusOK, `{"success":false,"message":"宿主刮削失败：未找到"}`, false, "未找到"},
		{"http 401", http.StatusUnauthorized, `{"error":"unauthorized"}`, false, "HTTP 401"},
		{"http 500", http.StatusInternalServerError, `{"error":"internal"}`, false, "HTTP 500"},
		{"http 200 invalid json", http.StatusOK, `not-json`, false, "不是有效 JSON"},
		{"http 200 success true", http.StatusOK, `{"success":true,"message":"刮削完成"}`, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cs := newCaptureServer(t, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			p := &Plugin{}
			results := p.runScrape(context.Background(), []ScrapeItem{{Path: "/media/x", Type: "电影", TargetType: "dir"}}, cs.srv.URL, "tok")
			if len(results) != 1 {
				t.Fatalf("期望 1 条结果，实际 %d", len(results))
			}
			if results[0].OK != tc.wantOK {
				t.Fatalf("OK=%v, want %v (message=%q)", results[0].OK, tc.wantOK, results[0].Message)
			}
			if tc.wantText != "" && !strings.Contains(results[0].Message, tc.wantText) {
				t.Fatalf("message=%q, 期望包含 %q", results[0].Message, tc.wantText)
			}
		})
	}
}

func TestRunLibraryScraperRequiresTokenWithoutBridge(t *testing.T) {
	t.Setenv("API_TOKEN", "")
	root := t.TempDir()
	movieDir := filepath.Join(root, "Movie")
	writeFile(t, filepath.Join(movieDir, "movie.mkv"), "x")
	p := &Plugin{cfg: Config{Enabled: true, ScraperPaths: movieDir, APIURL: "http://127.0.0.1:3001"}}
	if _, err := p.runLibraryScraper(context.Background()); err == nil || !strings.Contains(err.Error(), "API Token") {
		t.Fatalf("旧宿主缺少 token 应返回明确错误，实际 %v", err)
	}

	// 无目标时即使没有 token 也应正常返回空结果。
	p2 := &Plugin{cfg: Config{Enabled: true, ScraperPaths: filepath.Join(root, "nonexistent"), APIURL: "http://127.0.0.1:3001"}}
	data, err := p2.runLibraryScraper(context.Background())
	if err != nil {
		t.Fatalf("无目标不应要求 token: %v", err)
	}
	if data["scanned"].(int) != 0 {
		t.Fatalf("scanned 应为 0: %#v", data)
	}
}

func makeTVShow(t *testing.T, root string, show string, tmdbID string, seasons map[string][]string) (showDir string) {
	t.Helper()
	showDir = filepath.Join(root, "电视剧", show)
	writeFile(t, filepath.Join(showDir, "tvshow.nfo"), `<tvshow><uniqueid type="tmdb">`+tmdbID+`</uniqueid></tvshow>`)
	for seasonDir, files := range seasons {
		for _, f := range files {
			writeFile(t, filepath.Join(showDir, seasonDir, f), "x")
		}
	}
	return showDir
}

func TestBridgeLocalScrapeUsesHostBridge(t *testing.T) {
	root := t.TempDir()
	movieDir := filepath.Join(root, "电影", "Movie (2020)")
	writeFile(t, filepath.Join(movieDir, "movie.mkv"), "x")
	writeFile(t, filepath.Join(movieDir, "movie.nfo"), `<movie><uniqueid type="tmdb">100</uniqueid></movie>`)
	tvShow := makeTVShow(t, root, "Show", "500", map[string][]string{
		"Season 01": {"Show.S01E01.mkv", "Show.S01E02.mkv"},
	})
	host := &fakeHost{features: map[string]bool{pluginsdk.HostFeatureMediaScrapeLocal: true}}
	p := &Plugin{host: host}
	p.cfg = Config{Enabled: true, ScraperPaths: movieDir + "\n" + tvShow}
	data, err := p.runLibraryScraper(context.Background())
	if err != nil {
		t.Fatalf("桥刮削失败: %v", err)
	}
	if host.bridgeCount() != 5 {
		t.Fatalf("期望 5 次桥请求（电影目录+剧集根+季目录+2 单集），实际 %d: %#v", host.bridgeCount(), host.bridgeReqs)
	}
	if host.historyCallCount() != 0 {
		t.Fatalf("未宣告 transfer.history_context.v1 时不应查询整理历史，实际 %d 次", host.historyCallCount())
	}
	req0 := host.bridgeCall(0)
	if req0.Path != movieDir || req0.TypeName != "movie" || req0.TMDBID != 100 || req0.MediaSource != "themoviedb" || req0.Mode != "missing_only" || req0.Season != nil {
		t.Fatalf("电影目录请求错误: %+v", req0)
	}
	seasonDir := filepath.Join(tvShow, "Season 01")
	var showReq, seasonReq, ep1Req, ep2Req *pluginsdk.LocalMediaScrapeRequest
	for i := 0; i < host.bridgeCount(); i++ {
		r := host.bridgeCall(i)
		switch r.Path {
		case tvShow:
			rr := r
			showReq = &rr
		case seasonDir:
			rr := r
			seasonReq = &rr
		case filepath.Join(seasonDir, "Show.S01E01.mkv"):
			rr := r
			ep1Req = &rr
		case filepath.Join(seasonDir, "Show.S01E02.mkv"):
			rr := r
			ep2Req = &rr
		}
	}
	if showReq == nil || showReq.TypeName != "tv" || showReq.TMDBID != 500 || showReq.Season != nil {
		t.Fatalf("剧集根请求错误: %+v", showReq)
	}
	if seasonReq == nil || seasonReq.Season == nil || *seasonReq.Season != 1 || seasonReq.TMDBID != 500 || seasonReq.Episode != nil {
		t.Fatalf("季目录请求错误: %+v", seasonReq)
	}
	if ep1Req == nil || ep1Req.Season == nil || *ep1Req.Season != 1 || ep1Req.Episode == nil || *ep1Req.Episode != 1 {
		t.Fatalf("单集 1 请求错误: %+v", ep1Req)
	}
	if ep2Req == nil || ep2Req.Episode == nil || *ep2Req.Episode != 2 {
		t.Fatalf("单集 2 请求错误: %+v", ep2Req)
	}
	if data["bridge"] != true || data["ok"].(int) != 5 || data["failed"].(int) != 0 || data["skipped_existing"].(int) != 0 {
		t.Fatalf("桥运行汇总错误: %#v", data)
	}
}

func TestBridgeEpisodeGroupsFromTransferHistory(t *testing.T) {
	root := t.TempDir()
	tvShow := makeTVShow(t, root, "Show", "500", map[string][]string{
		"Season 01": {"Show.S01E01.mkv", "Show.S01E02.mkv"},
		"Season 02": {"Show.S02E01.mkv"},
	})
	host := &fakeHost{
		features: map[string]bool{
			pluginsdk.HostFeatureMediaScrapeLocal:       true,
			pluginsdk.HostFeatureTransferHistoryContext: true,
		},
		history: []pluginsdk.TransferHistoryEntry{
			{ID: 1, Date: "2026-11-01 10:00:00", Status: true, MediaSource: "themoviedb", MediaID: "500", TMDBID: 500, Season: "S01", EpisodeGroup: "G0"},
			{ID: 2, Date: "2026-12-01 10:00:00", Status: true, MediaSource: "tmdb", MediaID: "500", TMDBID: 500, Season: "S01", EpisodeGroup: "G1"},
			{ID: 3, Date: "2026-12-02 10:00:00", Status: true, MediaSource: "tmdb", MediaID: "500", TMDBID: 500, Season: "S02-S03", EpisodeGroup: "G2"},
		},
	}
	p := &Plugin{host: host}
	p.cfg = Config{Enabled: true, ScraperPaths: tvShow}
	data, err := p.runLibraryScraper(context.Background())
	if err != nil {
		t.Fatalf("桥刮削失败: %v", err)
	}
	if host.historyCallCount() == 0 {
		t.Fatalf("应查询整理历史获取季级剧集组")
	}
	if data["ok"].(int) != 6 {
		t.Fatalf("期望 6 项成功，实际: %#v", data)
	}
	wantGroup := map[string]string{
		tvShow:                             "",
		filepath.Join(tvShow, "Season 01"): "G1",
		filepath.Join(tvShow, "Season 02"): "G2",
		filepath.Join(tvShow, "Season 01", "Show.S01E01.mkv"): "G1",
		filepath.Join(tvShow, "Season 01", "Show.S01E02.mkv"): "G1",
		filepath.Join(tvShow, "Season 02", "Show.S02E01.mkv"): "G2",
	}
	seen := map[string]bool{}
	for i := 0; i < host.bridgeCount(); i++ {
		r := host.bridgeCall(i)
		want, ok := wantGroup[r.Path]
		if !ok {
			t.Fatalf("意外的桥请求路径: %+v", r)
		}
		seen[r.Path] = true
		if r.EpisodeGroup != want {
			t.Errorf("路径 %s 的 episode_group=%q，期望 %q", r.Path, r.EpisodeGroup, want)
		}
		if r.Path == filepath.Join(tvShow, "Season 01", "Show.S01E01.mkv") {
			if r.Season == nil || *r.Season != 1 || r.Episode == nil || *r.Episode != 1 {
				t.Errorf("S01E01 季集错误: %+v", r)
			}
		}
	}
	if len(seen) != len(wantGroup) {
		t.Fatalf("桥请求路径不完整: seen=%v", seen)
	}
}

func TestBridgeEpisodeGroupViaIMDBIdentityConversion(t *testing.T) {
	root := t.TempDir()
	tvShow := filepath.Join(root, "电视剧", "Show")
	writeFile(t, filepath.Join(tvShow, "tvshow.nfo"), `<tvshow><uniqueid type="imdb">tt1234567</uniqueid></tvshow>`)
	writeFile(t, filepath.Join(tvShow, "Season 01", "Show.S01E01.mkv"), "x")
	host := &fakeHost{
		features: map[string]bool{
			pluginsdk.HostFeatureMediaScrapeLocal:       true,
			pluginsdk.HostFeatureTransferHistoryContext: true,
		},
		convert: func(_ context.Context, req pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
			if req.Source == "imdb" && req.MediaID == "tt1234567" {
				return &pluginsdk.MediaCandidate{TMDBID: 600}, nil
			}
			return nil, nil
		},
		history: []pluginsdk.TransferHistoryEntry{
			{ID: 1, Date: "2026-12-01 10:00:00", Status: true, MediaSource: "tmdb", MediaID: "600", TMDBID: 600, Season: "S01", EpisodeGroup: "G9"},
		},
	}
	p := &Plugin{host: host}
	p.cfg = Config{Enabled: true, ScraperPaths: tvShow}
	if _, err := p.runLibraryScraper(context.Background()); err != nil {
		t.Fatalf("桥刮削失败: %v", err)
	}
	var gotSeasonGroup, gotFileGroup string
	for i := 0; i < host.bridgeCount(); i++ {
		r := host.bridgeCall(i)
		switch r.Path {
		case filepath.Join(tvShow, "Season 01"):
			gotSeasonGroup = r.EpisodeGroup
		case filepath.Join(tvShow, "Season 01", "Show.S01E01.mkv"):
			gotFileGroup = r.EpisodeGroup
		}
		if r.TMDBID != 600 || r.MediaSource != "themoviedb" {
			t.Errorf("IMDb 身份应转换为 TMDB 600，实际: %+v", r)
		}
	}
	if gotSeasonGroup != "G9" || gotFileGroup != "G9" {
		t.Fatalf("IMDb 身份转换后应沿用剧集组: season=%q file=%q", gotSeasonGroup, gotFileGroup)
	}
}

func TestBridgeModeForceAllAndExistingEpisodeSkip(t *testing.T) {
	root := t.TempDir()
	tvShow := makeTVShow(t, root, "Show", "500", map[string][]string{
		"Season 01": {"Show.S01E01.mkv", "Show.S01E02.mkv"},
	})
	seasonDir := filepath.Join(tvShow, "Season 01")
	// 第一集已有 NFO 与缩略图：missing_only 模式应跳过该单集文件目标。
	writeFile(t, filepath.Join(seasonDir, "Show.S01E01.nfo"), `<episodedetails/>`)
	writeFile(t, filepath.Join(seasonDir, "Show.S01E01-thumb.jpg"), "x")

	host := &fakeHost{features: map[string]bool{pluginsdk.HostFeatureMediaScrapeLocal: true}}
	p := &Plugin{host: host}
	p.cfg = Config{Enabled: true, ScraperPaths: tvShow}
	data, err := p.runLibraryScraper(context.Background())
	if err != nil {
		t.Fatalf("桥刮削失败: %v", err)
	}
	if data["skipped_existing"].(int) != 1 {
		t.Fatalf("应跳过 1 个已有 NFO+缩略图的单集，实际: %#v", data)
	}
	if host.bridgeCount() != 3 {
		t.Fatalf("期望 3 次请求（剧集根+季目录+第二集），实际 %d", host.bridgeCount())
	}
	for i := 0; i < host.bridgeCount(); i++ {
		r := host.bridgeCall(i)
		if r.Path == filepath.Join(seasonDir, "Show.S01E01.mkv") {
			t.Fatalf("missing_only 不应请求已完整刮削的单集: %+v", r)
		}
		if r.Mode != "missing_only" {
			t.Fatalf("mode 应为 missing_only: %+v", r)
		}
	}

	// force_all：不跳过任何单集，且所有请求显式 mode=force_all。
	host.resetBridge()
	p.cfg.Mode = "force_all"
	data, err = p.runLibraryScraper(context.Background())
	if err != nil {
		t.Fatalf("force_all 桥刮削失败: %v", err)
	}
	if data["skipped_existing"].(int) != 0 || host.bridgeCount() != 4 {
		t.Fatalf("force_all 不应跳过单集，请求数=%d data=%#v", host.bridgeCount(), data)
	}
	for i := 0; i < host.bridgeCount(); i++ {
		if r := host.bridgeCall(i); r.Mode != "force_all" {
			t.Fatalf("force_all 请求 mode 错误: %+v", r)
		}
	}
}

func TestBridgeFailureClassification(t *testing.T) {
	root := t.TempDir()
	tvShow := makeTVShow(t, root, "Show", "500", map[string][]string{"Season 01": {"Show.S01E01.mkv"}})
	host := &fakeHost{
		features: map[string]bool{pluginsdk.HostFeatureMediaScrapeLocal: true},
		bridgeFn: func(_ context.Context, req pluginsdk.LocalMediaScrapeRequest) (*pluginsdk.LocalMediaScrapeResponse, error) {
			if req.Path == filepath.Join(tvShow, "Season 01") {
				return &pluginsdk.LocalMediaScrapeResponse{Success: false, Message: "路径越界拒绝"}, nil
			}
			return &pluginsdk.LocalMediaScrapeResponse{Success: true, Message: "ok", Mode: req.Mode}, nil
		},
	}
	p := &Plugin{host: host}
	p.cfg = Config{Enabled: true, ScraperPaths: tvShow}
	data, err := p.runLibraryScraper(context.Background())
	if err != nil {
		t.Fatalf("桥刮削失败: %v", err)
	}
	if data["failed"].(int) != 1 || data["ok"].(int) != 2 {
		t.Fatalf("失败分类错误: %#v", data)
	}
	results := data["results"].([]scrapeResult)
	var failed scrapeResult
	for _, r := range results {
		if !r.OK {
			failed = r
		}
	}
	if !strings.Contains(failed.Message, "路径越界拒绝") {
		t.Fatalf("失败原因未保留: %+v", failed)
	}
}

func TestInitOnlyOnceSurvivesHostConvergence(t *testing.T) {
	old := onceDelay
	onceDelay = 20 * time.Millisecond
	defer func() { onceDelay = old }()

	root := t.TempDir()
	movieDir := filepath.Join(root, "Movie")
	writeFile(t, filepath.Join(movieDir, "movie.mkv"), "x")
	writeFile(t, filepath.Join(movieDir, "movie.nfo"), `<movie><uniqueid type="tmdb">321</uniqueid></movie>`)

	cs := newCaptureServer(t, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true}`))
	})
	host := &fakeHost{}
	p := &Plugin{}
	cfg := map[string]any{
		"enabled":       true,
		"onlyonce":      true,
		"cron":          "*/5 * * * *",
		"scraper_paths": movieDir,
		"api_url":       cs.srv.URL,
		"api_token":     "tok",
	}
	resp, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: cfg})
	if err != nil {
		t.Fatalf("Init 失败: %v", err)
	}
	if !resp.Enabled || len(resp.CronJobs) != 1 || resp.CronJobs[0].Expr != "*/5 * * * *" {
		t.Fatalf("Init 响应错误: %+v", resp)
	}
	if host.saveCount() != 1 || host.lastSaved()["onlyonce"] != false {
		t.Fatalf("应在 Init 内复位 onlyonce 并持久化 false: %#v", host.saved)
	}

	// 旧宿主补发的第二次收敛 Init（无 reason、同配置、onlyonce=false）。
	saved := host.lastSaved()
	second, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: saved})
	if err != nil {
		t.Fatalf("第二次 Init 失败: %v", err)
	}
	if len(second.CronJobs) != 1 {
		t.Fatalf("第二次 Init CronJobs 错误: %+v", second)
	}
	if host.saveCount() != 1 {
		t.Fatalf("第二次 Init 不应再次回写配置，实际保存 %d 次", host.saveCount())
	}

	waitFor(t, "一次性刮削请求", func() bool { return cs.callCount() >= 1 })
	waitFor(t, "一次性刮削结束", func() bool { return !p.running.Load() })
	if cs.callCount() != 1 {
		t.Fatalf("期望只运行一次，实际 %d 次", cs.callCount())
	}
	if got := cs.call(0).Body; got["path"] != movieDir || got["tmdbid"] != float64(321) || cs.call(0).APIKey != "tok" {
		t.Fatalf("一次性刮削请求错误: %+v", cs.call(0))
	}
}

func TestInitReasonConvergenceIsIdempotent(t *testing.T) {
	old := onceDelay
	onceDelay = 5 * time.Millisecond
	defer func() { onceDelay = old }()

	root := t.TempDir()
	emptyDir := filepath.Join(root, "empty")
	if err := os.MkdirAll(emptyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	host := &fakeHost{}
	p := &Plugin{}
	cfg := map[string]any{
		"enabled": true, "onlyonce": true, "cron": "*/5 * * * *", "scraper_paths": emptyDir,
	}

	// 新宿主明确标记为 config_convergence：不得消费 onlyonce、不得回写配置。
	resp, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonConfigConvergence, Config: cfg,
	})
	if err != nil {
		t.Fatalf("收敛 Init 失败: %v", err)
	}
	if !resp.Enabled || len(resp.CronJobs) != 1 {
		t.Fatalf("收敛 Init 响应错误: %+v", resp)
	}
	if host.saveCount() != 0 {
		t.Fatalf("config_convergence 不应回写配置，实际 %d 次", host.saveCount())
	}
	if !p.currentConfig().OnlyOnce {
		t.Fatalf("config_convergence 不应消费 onlyonce")
	}

	// 真正的 user_save：消费 onlyonce 并持久化 false。
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonUserSave, Config: cfg,
	}); err != nil {
		t.Fatalf("user_save Init 失败: %v", err)
	}
	if host.saveCount() != 1 || host.lastSaved()["onlyonce"] != false {
		t.Fatalf("user_save 应消费 onlyonce 并回写 false: %#v", host.saved)
	}
	if p.currentConfig().OnlyOnce {
		t.Fatalf("user_save 后内存 onlyonce 应复位")
	}

	// 宿主随后补发的收敛 Init（onlyonce 已为 false）：不得再次回写。
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Reason: pluginsdk.InitReasonConfigConvergence, Config: host.lastSaved(),
	}); err != nil {
		t.Fatalf("第二次收敛 Init 失败: %v", err)
	}
	if host.saveCount() != 1 {
		t.Fatalf("收敛 Init 不应再次回写配置，实际 %d 次", host.saveCount())
	}
}

func TestInitOnlyOncePersistFailureKeepsFlag(t *testing.T) {
	old := onceDelay
	onceDelay = 10 * time.Millisecond
	defer func() { onceDelay = old }()

	root := t.TempDir()
	movieDir := filepath.Join(root, "Movie")
	writeFile(t, filepath.Join(movieDir, "movie.mkv"), "x")
	cs := newCaptureServer(t, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
		_, _ = w.Write([]byte(`{"success":true}`))
	})
	host := &fakeHost{saveErr: errors.New("save failed")}
	p := &Plugin{}
	resp, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "onlyonce": true, "cron": "*/5 * * * *",
		"scraper_paths": movieDir, "api_url": cs.srv.URL, "api_token": "tok",
	}})
	if err != nil {
		t.Fatalf("Init 失败: %v", err)
	}
	if !resp.Enabled {
		t.Fatalf("InitResponse.Enabled 应为 true")
	}
	if !p.currentConfig().OnlyOnce {
		t.Fatalf("持久化失败应保留 onlyonce=true 等待重试")
	}
	time.Sleep(80 * time.Millisecond)
	if cs.callCount() != 0 {
		t.Fatalf("持久化失败不应启动一次性任务，实际请求 %d 次", cs.callCount())
	}
}

func TestHandleActionConfigAndOnlyOnce(t *testing.T) {
	old := onceDelay
	onceDelay = 20 * time.Millisecond
	defer func() { onceDelay = old }()

	root := t.TempDir()
	movieDir := filepath.Join(root, "Movie")
	writeFile(t, filepath.Join(movieDir, "movie.mkv"), "x")
	cs := newCaptureServer(t, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true}`))
	})
	host := &fakeHost{}
	p := &Plugin{host: host, cfg: defaults()}

	// 非法 cron 应拒绝保存且不写入宿主配置。
	body, _ := json.Marshal(map[string]any{"enabled": true, "cron": "bad cron", "api_url": cs.srv.URL, "api_token": "tok", "scraper_paths": movieDir})
	ok, msg, _ := decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/config", Method: http.MethodPost, Body: body}))
	if ok || !strings.Contains(msg, "Cron") || host.saveCount() != 0 {
		t.Fatalf("非法 cron 应被拒绝: ok=%v msg=%q saves=%d", ok, msg, host.saveCount())
	}

	// 合法配置 + onlyonce=true：持久化 onlyonce=false 并调度一次运行。
	body, _ = json.Marshal(map[string]any{
		"enabled": true, "onlyonce": true, "cron": "*/5 * * * *", "mode": "",
		"scraper_paths": movieDir, "exclude_paths": "", "err_hosts": "",
		"api_url": cs.srv.URL, "api_token": "tok",
	})
	ok, msg, data := decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/config", Method: http.MethodPost, Body: body}))
	if !ok {
		t.Fatalf("合法配置保存失败: %s", msg)
	}
	if hv, _ := data["onlyonce"].(bool); hv {
		t.Fatalf("保存后返回的 onlyonce 应为 false: %#v", data)
	}
	if host.saveCount() != 1 || host.lastSaved()["onlyonce"] != false {
		t.Fatalf("宿主持久化 onlyonce 应为 false: %#v", host.saved)
	}
	waitFor(t, "onlyonce 运行", func() bool { return cs.callCount() >= 1 })
	waitFor(t, "onlyonce 结束", func() bool { return !p.running.Load() })
	if cs.callCount() != 1 {
		t.Fatalf("期望运行一次，实际 %d 次", cs.callCount())
	}

	// 部分更新应保留既有字段。
	part, _ := json.Marshal(map[string]any{"api_token": "new-token"})
	ok, msg, data = decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/config", Method: http.MethodPost, Body: part}))
	if !ok {
		t.Fatalf("部分更新失败: %s", msg)
	}
	if data["api_token"] != "new-token" || data["cron"] != "*/5 * * * *" || data["scraper_paths"] != movieDir {
		t.Fatalf("部分更新丢失既有字段: %#v", data)
	}
	if host.saveCount() != 2 {
		t.Fatalf("期望 2 次持久化，实际 %d", host.saveCount())
	}

	// GET /config 读取与 /status 状态输出。
	ok, _, data = decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/config", Method: http.MethodGet}))
	if !ok || data["api_token"] != "new-token" {
		t.Fatalf("GET /config 错误: ok=%v data=%#v", ok, data)
	}
	ok, _, data = decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/status", Method: http.MethodGet}))
	if !ok || data["api_token_configured"] != true {
		t.Fatalf("/status 错误: ok=%v data=%#v", ok, data)
	}
	if _, has := data["api_token"]; has {
		t.Fatalf("/status 不应输出 api_token 原值: %#v", data)
	}
}

func TestStatusReportsBridgeSupport(t *testing.T) {
	host := &fakeHost{features: map[string]bool{pluginsdk.HostFeatureMediaScrapeLocal: true}}
	p := &Plugin{host: host, cfg: Config{Enabled: true, Cron: "0 2 * * *", ScraperPaths: "/media/tv", APIToken: "secret", Mode: "force_all"}}
	ok, _, data := decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/status", Method: http.MethodGet}))
	if !ok {
		t.Fatalf("/status 失败")
	}
	if data["bridge_supported"] != true || data["mode_effective"] != "force_all" {
		t.Fatalf("/status 桥/模式信息错误: %#v", data)
	}
	if _, has := data["api_token"]; has {
		t.Fatalf("/status 不应输出 api_token: %#v", data)
	}
	if data["api_token_configured"] != true {
		t.Fatalf("旧宿主回退凭据状态错误: %#v", data)
	}
}

func TestOnCronDispatchAndErrors(t *testing.T) {
	root := t.TempDir()
	movieDir := filepath.Join(root, "Movie")
	writeFile(t, filepath.Join(movieDir, "movie.mkv"), "x")

	cs := newCaptureServer(t, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true}`))
	})
	p := &Plugin{cfg: Config{Enabled: true, Cron: "*/5 * * * *", ScraperPaths: movieDir, APIURL: cs.srv.URL, APIToken: "tok"}}
	if err := p.OnCron(context.Background(), "other-job"); err != nil {
		t.Fatalf("未知任务应忽略: %v", err)
	}
	if cs.callCount() != 0 {
		t.Fatalf("未知任务不应触发刮削")
	}
	if err := p.OnCron(context.Background(), cronJobID); err != nil {
		t.Fatalf("OnCron 失败: %v", err)
	}
	if cs.callCount() != 1 {
		t.Fatalf("期望 1 次请求，实际 %d", cs.callCount())
	}

	failSrv := newCaptureServer(t, func(w http.ResponseWriter, _ *http.Request, _ map[string]any) {
		_, _ = w.Write([]byte(`{"success":false,"message":"失败"}`))
	})
	p2 := &Plugin{cfg: Config{Enabled: true, ScraperPaths: movieDir, APIURL: failSrv.srv.URL, APIToken: "tok"}}
	if err := p2.OnCron(context.Background(), cronJobID); err == nil {
		t.Fatalf("全部失败时 OnCron 应返回错误")
	}

	p3 := &Plugin{cfg: Config{Enabled: true, ScraperPaths: movieDir, APIURL: failSrv.srv.URL}}
	t.Setenv("API_TOKEN", "")
	if err := p3.OnCron(context.Background(), cronJobID); err == nil || !strings.Contains(err.Error(), "API Token") {
		t.Fatalf("缺少 token 错误信息不明确: %v", err)
	}
}

func TestUISchemaCoversConfigKeysAndManifest(t *testing.T) {
	p := &Plugin{cfg: defaults()}
	schema, err := p.UISchema(context.Background())
	if err != nil {
		t.Fatalf("UISchema 失败: %v", err)
	}
	fieldKeys := map[string]bool{}
	for _, tab := range schema.Tabs {
		for _, sec := range tab.Sections {
			if sec.ID == "settings" && sec.DataAction != "/config" {
				t.Errorf("配置表单设置区应通过 DataAction=/config 加载当前配置（含已保存的 API Token），实际 %q", sec.DataAction)
			}
			for _, f := range sec.Fields {
				fieldKeys[f.Key] = true
			}
		}
	}
	for k := range p.cfg.toMap() {
		if !fieldKeys[k] {
			t.Errorf("UISchema 缺少配置字段 %q", k)
		}
	}
	for k := range fieldKeys {
		if _, ok := p.cfg.toMap()[k]; !ok {
			t.Errorf("UISchema 字段 %q 不在 Config.toMap() 中", k)
		}
	}

	raw, err := os.ReadFile("manifest.yaml")
	if err != nil {
		t.Fatalf("读取 manifest.yaml 失败: %v", err)
	}
	manifest := string(raw)
	for _, want := range []string{
		"version: " + pluginVersion,
		`min_core_version: "1.0.17"`,
		"id: LibraryScraper",
		"- metadata:read",
		"- storage:write",
		"- transfer:read",
	} {
		if !strings.Contains(manifest, want) {
			t.Errorf("manifest.yaml 缺少 %q", want)
		}
	}
	m := p.Manifest()
	if m.Version != pluginVersion || m.MinCoreVersion != "1.0.17" || m.ID != pluginID {
		t.Fatalf("代码 Manifest 与 manifest.yaml 不一致: %+v", m)
	}
	for _, perm := range []string{"metadata:read", "storage:write", "transfer:read"} {
		if !containsString(m.Permissions, perm) {
			t.Fatalf("代码 Manifest 缺少权限 %s: %v", perm, m.Permissions)
		}
	}
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
