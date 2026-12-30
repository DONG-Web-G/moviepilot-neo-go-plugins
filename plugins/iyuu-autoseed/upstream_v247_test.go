package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestV247StrictSiteLimitsAndUpstreamConfigAliases(t *testing.T) {
	rules, err := parseSiteRequestLimitsV247(" 7 0 20 200\n* 5 10 100\n")
	if err != nil || len(rules) != 2 || rules["7"].PerRun != 20 || rules["*"].Interval != 5*time.Second {
		t.Fatalf("valid limits failed: %v %+v", err, rules)
	}
	for _, bad := range []string{
		"7,5,20,200", // 逗号分隔非上游格式
		"7 5 0 100",  // per_round 必须 >=1
		"7 5 10 0",   // daily 必须 >=1
		"7 86401 10 100",
		"7 1 2 3\n7 4 5 6", // 重复站点键
		"7 1 2",
	} {
		if _, err := parseSiteRequestLimitsV247(bad); err == nil {
			t.Fatalf("expected strict parse error for %q", bad)
		}
	}

	p := NewPlugin()
	p.applyConfigMap(map[string]any{
		"downloaders":             []any{"qb1", "tr1"},
		"auto_downloader":         "qb2",
		"sites":                   []any{3, 7},
		"site_request_limits":     "7 1 5 50",
		"dead_seed_clean":         true,
		"dead_seed_protect_hours": 12.5,
		"auto_category":           true,
	})
	if p.cfg.HostDownloaders != "qb1,tr1" || p.cfg.SeparateDown != "qb2" || p.cfg.HostSites != "3,7" ||
		p.cfg.SiteRateLimit != "7 1 5 50" || !p.cfg.DeleteMissing || p.cfg.MissingProtect != "12.5" || !p.cfg.CategoryReuse {
		t.Fatalf("upstream config aliases not applied: %+v", p.cfg)
	}
	cm := p.configMapLocked()
	if cm["downloaders"] == nil || cm["auto_downloader"] != "qb2" || cm["auto_category"] != true {
		t.Fatalf("upstream config keys missing from configMap: %+v", cm)
	}
	// 上游键优先于同时存在的旧键。
	p.applyConfigMap(map[string]any{"host_downloaders": []any{"old"}, "downloaders": []any{"new"}})
	if p.cfg.HostDownloaders != "new" {
		t.Fatalf("expected upstream downloaders key to win, got %q", p.cfg.HostDownloaders)
	}

	// 默认开关与上游表单一致。
	def := NewPlugin().cfg
	if def.Notify || def.AddHostToTag || !def.ReuseSavePath || def.LabelsAfterSeed != "已整理,辅种" {
		t.Fatalf("unexpected defaults: %+v", def)
	}
	// 配置无效限频时 runReseed 在出站前拒绝执行。
	p2 := NewPlugin()
	p2.cfg.Token = "tk"
	p2.cfg.SiteRateLimit = "7 0 0 0"
	if _, err := p2.runReseed(context.Background()); err == nil || !strings.Contains(err.Error(), "单站取种限频配置无效") {
		t.Fatalf("invalid limits must fail closed before fetching, got %v", err)
	}

	// UISchema 声明与 hybrid PanelState 字段同步使用上游键。
	st := p.buildPanelState(context.Background())
	fieldKeys := map[string]bool{}
	for _, f := range st.Fields {
		fieldKeys[f.Key] = true
	}
	for _, want := range []string{"downloaders", "auto_downloader", "sites", "site_request_limits", "dead_seed_clean", "dead_seed_protect_hours", "auto_category"} {
		if !fieldKeys[want] {
			t.Fatalf("PanelState missing upstream field %s", want)
		}
	}
}

func TestV247SiteMatchingAndReportSubset(t *testing.T) {
	hostSites := []pluginsdk.SiteSummary{
		{ID: 11, Name: "Alpha", Domain: "alpha.example", URL: "https://alpha.example", Enabled: true},
		{ID: 12, Name: "Beta", Domain: "beta.example", URL: "https://beta.example", Enabled: true},
		{ID: 13, Name: "M-Team", Domain: "m-team.io", URL: "https://m-team.io", Enabled: true},
	}
	// 换域名/后缀：通过 IYUU slug 域名主体唯一匹配。
	meta := iyuuSite{ID: 1001, Site: "beta", Nickname: "Beta 中文名", BaseURL: "https://beta-new.cc"}
	got := matchHostSiteByMeta(meta, hostSites)
	if got == nil || got.ID != 12 {
		t.Fatalf("expected slug/body fallback to match site 12, got %+v", got)
	}
	// 全量 indexers 下 slug body 歧义时不应误配。
	ambiguous := []pluginsdk.SiteSummary{
		{ID: 1, Name: "OtherA", Domain: "pt.example.com", Enabled: true},
		{ID: 2, Name: "OtherB", Domain: "pt.example.net", Enabled: true},
	}
	m := iyuuSite{ID: 9, Site: "pt", BaseURL: "https://other.invalid"}
	if hs := matchHostSiteByMeta(m, ambiguous); hs != nil {
		// 若 exact domain 不命中，body=pt 在 2 个候选上命中 >1，name 与 compact 也不命中 → nil
		t.Fatalf("ambiguous body match must not pick a site, got %+v", hs)
	}

	siteMap := map[int]iyuuSite{
		101: {ID: 101, Site: "alpha", Nickname: "Alpha", BaseURL: "https://alpha.example"},
		102: {ID: 102, Site: "beta", Nickname: "Beta", BaseURL: "https://beta.example"},
		103: {ID: 103, Site: "unrelated", Nickname: "Unrelated", BaseURL: "https://unrelated.example"},
	}
	// 未勾选 sites（空 selected）时包含本机已启用的匹配站点子集，不含未维护的 sid 103。
	sids := computeReportSIDs(siteMap, hostSites, map[int64]bool{11: true, 12: true})
	if len(sids) != 2 || sids[0] != 101 || sids[1] != 102 {
		t.Fatalf("report subset mismatch: %v", sids)
	}
}

func TestV247TemplatePlanNoLegacyHTTPSOrAutoPasskey(t *testing.T) {
	raw, _ := makeTinyTorrent(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/download.php" {
			w.Write(raw)
			return
		}
		w.Write([]byte("<html><a href='/download.php?id=55&passkey=abc'>dl</a><a href='/download.php?id=1&authkey=zzz'>a</a></html>"))
	}))
	defer srv.Close()

	p := NewPlugin()
	p.hostFeatures = map[string]bool{}
	hs := &hostSiteInfo{ID: 7, Name: "S7", Domain: "127.0.0.1", URL: srv.URL, HasCookie: true}
	r := &v247Runtime{p: p, in: v247BatchInput{cli: srv.Client(), passkeys: map[string]string{}}, rssKeys: map[string]string{}, apiBases: map[string]apiBaseEntry{}}
	site := iyuuSite{ID: 3, Site: "s3", BaseURL: strings.TrimPrefix(srv.URL, "http://"), DownloadPage: "download.php?id={id}", IsHTTPS: []byte("0")}
	plan := r.resolveDownloadPlan(context.Background(), hs, site, torrentCandidate{SID: 3}, "55", "", "Movie.Name", "127.0.0.1", "", false)
	if len(plan.urls) != 1 || plan.urls[0] != srv.URL+"/download.php?id=55" {
		t.Fatalf("unexpected template URL (must not append passkey or https=1): %+v", plan)
	}

	// 签名占位符触发详情页候选收集，且带 passkey/authkey 的链接优先排序。
	site.DownloadPage = "download.php?id={id}&authkey={authkey}"
	plan2 := r.resolveDownloadPlan(context.Background(), hs, site, torrentCandidate{SID: 3}, "55", "", "Movie", "127.0.0.1", "", false)
	if len(plan2.urls) != 2 || !strings.Contains(plan2.urls[0], "passkey=abc") {
		t.Fatalf("expected credential-first detail candidates, got %+v", plan2)
	}
	// 详情页模板 details_page 生效。
	site.DetailsPage = "torrents.php?tid={id}"
	if got := r.detailsPageURL(hs, site, "77"); !strings.Contains(got, "torrents.php?tid=77") {
		t.Fatalf("details_page template ignored: %s", got)
	}
}

func TestV247FetchCandidateExactFirstAndFallback(t *testing.T) {
	rawA, hashA := makeTinyTorrent(t)
	rawB := bytes.Replace(rawA, []byte("name1:a"), []byte("name1:b"), 1)
	hashB, _ := torrentInfoHash(rawB)
	if hashB == hashA {
		t.Fatal("expected distinct hashes")
	}
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits[r.URL.Path]++
		switch r.URL.Path {
		case "/a.torrent":
			w.Write(rawA)
		case "/b.torrent":
			w.Write(rawB)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := NewPlugin()
	r := &v247Runtime{p: p, in: v247BatchInput{cli: srv.Client(), cfg: Config{}}}
	// URL A 返回 hashA，目标要 hashB：先存回退但继续尝试 URL B 拿到精确匹配。
	res := r.fetchCandidateTorrent(context.Background(), v247URLPlan{urls: []string{srv.URL + "/a.torrent", srv.URL + "/b.torrent"}}, "1", hashB, nil, iyuuSite{}, "", "", siteRateRule{}, false)
	if res.fallback || string(res.content) != string(rawB) {
		t.Fatalf("exact hash candidate should win over earlier fallback: %+v", res)
	}
	// 仅第一个不同 hash 候选可用：返回 fallback 及其真实 hash，交由上层查重后添加。
	res2 := r.fetchCandidateTorrent(context.Background(), v247URLPlan{urls: []string{srv.URL + "/a.torrent"}}, "1", hashB, nil, iyuuSite{}, "", "", siteRateRule{}, false)
	if !res2.fallback || res2.actualV1 != hashA {
		t.Fatalf("expected fallback candidate with actual hash: %+v", res2)
	}
}

func TestV247FailureRetryBackoffAndEscalation(t *testing.T) {
	p := NewPlugin()
	r := &v247Runtime{
		p: p, breaker: p.getBreaker(), siteDown: map[string]string{}, siteOK: map[string]bool{}, siteFailStreak: map[string]int{},
		credentialSites: map[string]bool{}, failureReasons: map[string]string{}, siteFailCounts: map[string]int{},
		healthyProbed: map[string]bool{}, healthyCache: map[string]bool{},
	}
	nh := strings.Repeat("ab", 20)
	// 404 前两次进入退避（最小间隔 6h），第三次判死。
	r.registerSeedFailure(context.Background(), nh, "S", "404", "s.example", nil, false, "", 404, true)
	if p.permErrSet[nh] || p.retryEntries[nh].Tries != 1 || !retryEntryBlocked(p.retryEntries[nh], time.Now()) {
		t.Fatalf("first 404 should defer with try 1: %+v", p.retryEntries[nh])
	}
	// 6 小时后第 2 次允许复验，但仍未到期前被拦截。
	e := p.retryEntries[nh]
	e.Last = float64(time.Now().Add(-7 * time.Hour).Unix())
	p.retryEntries[nh] = e
	if retryEntryBlocked(e, time.Now()) {
		t.Fatal("entry older than 6h must not be blocked")
	}
	r.deferSeed(nh, "404", "S")
	if p.permErrSet[nh] || p.retryEntries[nh].Tries != 2 {
		t.Fatalf("second 404 must still be backoff try 2: %+v", p.retryEntries)
	}
	r.deferSeed(nh, "404", "S")
	if !p.permErrSet[nh] || p.retryEntries[nh].Max != 0 {
		if !p.permErrSet[nh] {
			t.Fatalf("third 404 must mark permanent dead: %+v", p.retryEntries[nh])
		}
	}
	if _, ok := p.retryEntries[nh]; ok {
		t.Fatal("dead entry must be removed from backoff map")
	}

	// 429/5xx/401 只进本轮跳过缓存，不写入跨轮退避计数。
	for _, st := range []int{429, 502, 401} {
		h := fmt.Sprintf("%040x", st)
		r.registerSeedFailure(context.Background(), h, "S", fmt.Sprintf("HTTP %d", st), "s2.example", nil, false, "", st, true)
		if !p.errSet[h] {
			t.Fatalf("status %d should enter round error cache", st)
		}
		if _, ok := p.retryEntries[h]; ok {
			t.Fatalf("status %d must not write retryEntries", st)
		}
	}
	if r.siteDown["s2.example"] != "credential" {
		t.Fatalf("401 should mark site credential-down, got %q", r.siteDown["s2.example"])
	}

	// 跨轮熔断：连续 3 轮整站失败 -> 跳过后续 1 轮；成功清零。
	b := p.getBreaker()
	b.roundSeq = 1
	r.siteDown = map[string]string{"held.example": "server"}
	for i := 0; i < 3; i++ {
		b.roundSeq = i + 1
		r.siteDown["held.example"] = "server"
		r.escalateSiteFailures()
	}
	if !r.siteHeld("held.example") {
		t.Fatal("site should be held after 3 consecutive failed rounds")
	}
	r.clearSiteFailure("held.example")
	if r.siteHeld("held.example") {
		t.Fatal("clearSiteFailure must clear hold window")
	}
}

func TestV247BudgetUsesLocalHostSiteID(t *testing.T) {
	p := NewPlugin()
	r := &v247Runtime{p: p, in: v247BatchInput{cfg: Config{SiteRateLimit: "7 0 2 10"}}}
	r.initRateBudget(context.Background())
	hs := &hostSiteInfo{ID: 7}
	key, rule, ok := r.budgetKeyAndRule(hs, "iyuu.example")
	if !ok || key != "7" {
		t.Fatalf("budget key must be local host site ID 7, got key=%q rule=%+v ok=%v", key, rule, ok)
	}
	if err := r.reserveBudget(key, rule); err != nil {
		t.Fatal(err)
	}
	if err := r.reserveBudget(key, rule); err != nil {
		t.Fatal(err)
	}
	if reason := r.checkBudget(key, rule); !strings.Contains(reason, "本轮") {
		t.Fatalf("per-round budget must be exhausted after 2 reservations, got %q", reason)
	}

	// 最小间隔检查不原地等待，而是返回间隔未到。
	r2 := &v247Runtime{rateTimes: map[string][]int64{}, rateRun: map[string]int{}}
	r2.rateRules = map[string]siteRateRule{"8": {Interval: 60 * time.Second, PerRun: 5, Daily: 10}}
	r2.reserveBudget("8", r2.rateRules["8"])
	if reason := r2.checkBudget("8", r2.rateRules["8"]); !strings.Contains(reason, "间隔") {
		t.Fatalf("expected interval-not-reached skip, got %q", reason)
	}
}

func TestV247EndToEndSkipVerifyAutoStartAddsPausedAndStartsAfterRecheck(t *testing.T) {
	raw, hash := makeTinyTorrent(t)
	var seenHTTPSParam atomic.Bool
	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("https") != "" {
			seenHTTPSParam.Store(true)
		}
		w.Header().Set("Content-Type", "application/x-bittorrent")
		w.Write(raw)
	}))
	defer dlSrv.Close()

	host, mock := newMockHostClient(t)
	srcHash := strings.Repeat("1", 40)
	mock.snaps = []pluginsdk.DownloaderSnapshot{{
		Name: "qb", Type: "qbittorrent",
		Torrents: []map[string]any{{
			"hash": srcHash, "name": "src-movie", "progress": 100.0, "state": "seeding", "raw_state": "uploading",
			"save_path": "/data", "size": 123456, "added_on": 1700000000, "tags": []any{"原种"},
		}},
	}}
	mock.sites = []pluginsdk.SiteSummary{{
		ID: 7, Name: "Site77", Domain: "127.0.0.1", URL: dlSrv.URL, Enabled: true,
	}}
	mock.onAdd = func(req pluginsdk.AddTorrentRequest) (int, any) {
		// 入种后 qB 因 skip_checking 直接处于暂停完成态（pausedUP）。
		mock.snaps[0].Torrents = append(mock.snaps[0].Torrents, map[string]any{
			"hash": hash, "name": "src-movie", "progress": 100.0, "state": "paused", "raw_state": "pausedUP",
			"save_path": "/data", "size": 123456, "added_on": 1700000100, "tags": req.Tags,
		})
		return 200, pluginsdk.AddTorrentResponse{Success: true, Downloader: req.Downloader, Hash: hash}
	}

	var reportMu sync.Mutex
	reportLists := [][]int{}
	iyuuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/reseed/sites/index":
			fmt.Fprintf(w, `{"code":0,"data":{"sites":[{"id":77,"site":"s77","base_url":%q,"download_page":"download.php?id={}&passkey=pk123","is_https":0},{"id":88,"site":"other","base_url":"other.invalid","download_page":"d?id={}"}]}}`, dlSrv.URL)
		case "/reseed/sites/reportExisting":
			var body struct {
				SidList []int `json:"sid_list"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			reportMu.Lock()
			reportLists = append(reportLists, body.SidList)
			reportMu.Unlock()
			w.Write([]byte(`{"code":0,"data":{"sid_sha1":"sha-subset"}}`))
		case "/reseed/index/index":
			var body struct {
				Hash string `json:"hash"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			var hs []string
			_ = json.Unmarshal([]byte(body.Hash), &hs)
			key := srcHash
			if len(hs) > 0 {
				key = hs[0]
			}
			fmt.Fprintf(w, `{"code":0,"data":{"%s":{"torrent":[{"sid":77,"torrent_id":"55","info_hash":%q}]}}}`, key, hash)
		default:
			http.NotFound(w, r)
		}
	}))
	defer iyuuSrv.Close()

	oldBase := iyuuBaseURL
	iyuuBaseURL = iyuuSrv.URL
	defer func() { iyuuBaseURL = oldBase }()

	p := NewPlugin()
	p.host = host
	p.hostFeatures = map[string]bool{} // 关闭 FetchSiteTorrent，强制走内联 passkey 直连验证 URL 参数
	p.cfg = Config{
		Enabled: true, Token: "tk", Notify: false, LabelsAfterSeed: "已整理,辅种", ReuseSavePath: true,
		SkipVerify: true, AutoStart: true, HostDownloaders: "qb",
	}
	msg, err := p.runReseed(context.Background())
	if err != nil {
		t.Fatalf("runReseed failed: %v (%s)", err, msg)
	}
	mock.mu.Lock()
	adds := append([]pluginsdk.AddTorrentRequest(nil), mock.addReqs...)
	ctrls := append([]pluginsdk.ControlTorrentsRequest(nil), mock.controlReqs...)
	mock.mu.Unlock()
	if len(adds) != 1 {
		t.Fatalf("expected one added torrent, got %d (msg=%s)", len(adds), msg)
	}
	if !adds[0].Paused {
		t.Fatal("upstream 2.47 always adds paused even when skipverify+auto_start")
	}
	if !adds[0].SkipChecking || adds[0].AutoTMM == nil || *adds[0].AutoTMM {
		t.Fatalf("expected qB skip_checking and autoTMM=false: %+v", adds[0])
	}
	// 校验/开始后启动目标任务
	started := false
	for _, c := range ctrls {
		if c.Action == pluginsdk.DownloaderActionStart {
			for _, h := range c.Hashes {
				if strings.EqualFold(h, hash) {
					started = true
				}
			}
		}
	}
	if !started {
		t.Fatalf("expected target hash started by checkRecheck, ctrls=%+v msg=%s", ctrls, msg)
	}
	if seenHTTPSParam.Load() {
		t.Fatal("upstream 2.47 no longer appends https=1 query param")
	}
	reportMu.Lock()
	defer reportMu.Unlock()
	if len(reportLists) == 0 || len(reportLists[0]) != 1 || reportLists[0][0] != 77 {
		t.Fatalf("expected subset report sids [77] (not full [77 88]), got %v", reportLists)
	}
	if !p.doneSet[hash] {
		t.Fatal("success hash must be recorded in doneSet")
	}
}

func TestV247HTTP404BackoffBlocksRepeatWithinSixHours(t *testing.T) {
	var downloadHits atomic.Int32
	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downloadHits.Add(1)
		http.NotFound(w, r)
	}))
	defer dlSrv.Close()

	host, mock := newMockHostClient(t)
	srcHash := strings.Repeat("2", 40)
	nh := strings.Repeat("3", 40)
	mock.snaps = []pluginsdk.DownloaderSnapshot{{
		Name: "qb", Type: "qbittorrent",
		Torrents: []map[string]any{{
			"hash": srcHash, "name": "src-404", "progress": 100.0, "state": "seeding", "raw_state": "uploading",
			"save_path": "/data", "size": 123456, "added_on": 1700000000,
		}},
	}}
	mock.sites = []pluginsdk.SiteSummary{{
		ID: 9, Name: "Site404", Domain: "127.0.0.1", URL: dlSrv.URL, Enabled: true, HasCookie: false,
	}}

	iyuuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/reseed/sites/index":
			fmt.Fprintf(w, `{"code":0,"data":{"sites":[{"id":77,"site":"s77","base_url":%q,"download_page":"download.php?id={}&passkey=pk123","is_https":0}]}}`, dlSrv.URL)
		case "/reseed/sites/reportExisting":
			w.Write([]byte(`{"code":0,"data":{"sid_sha1":"sha-full"}}`))
		case "/reseed/index/index":
			fmt.Fprintf(w, `{"code":0,"data":{%q:{"torrent":[{"sid":77,"torrent_id":"55","info_hash":%q}]}}}`, srcHash, nh)
		default:
			http.NotFound(w, r)
		}
	}))
	defer iyuuSrv.Close()
	oldBase := iyuuBaseURL
	iyuuBaseURL = iyuuSrv.URL
	defer func() { iyuuBaseURL = oldBase }()

	p := NewPlugin()
	p.host = host
	p.hostFeatures = map[string]bool{}
	p.cfg = Config{
		Enabled: true, Token: "tk", Notify: false, LabelsAfterSeed: "已整理,辅种", ReuseSavePath: true,
		HostDownloaders: "qb",
	}
	if _, err := p.runReseed(context.Background()); err != nil {
		t.Fatalf("first run: %v", err)
	}
	if downloadHits.Load() != 1 || p.retryEntries[nh].Tries != 1 || p.permErrSet[nh] {
		t.Fatalf("expected one fetch and backoff try 1, hits=%d retry=%+v", downloadHits.Load(), p.retryEntries[nh])
	}
	// 模拟上一轮遗留临时失败缓存 + 本轮立即重跑：errSet 每轮重置，但 6h 退避窗口内不重复打站点下载 URL。
	p.errSet[nh] = true
	if _, err := p.runReseed(context.Background()); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if downloadHits.Load() != 1 {
		t.Fatalf("backoff window must prevent repeat HTTP download within 6h, hits=%d", downloadHits.Load())
	}
	if p.retryEntries[nh].Tries != 1 {
		t.Fatalf("skip during backoff must not increment tries: %+v", p.retryEntries[nh])
	}
}

func TestV247Subset404FallsBackToFullReportOnce(t *testing.T) {
	var reportLists [][]int
	var usedSidSHA1 []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/reseed/sites/reportExisting":
			var body struct {
				SidList []int `json:"sid_list"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			reportLists = append(reportLists, body.SidList)
			if len(body.SidList) == 1 {
				w.Write([]byte(`{"code":0,"data":{"sid_sha1":"sub-sha"}}`))
			} else {
				w.Write([]byte(`{"code":0,"data":{"sid_sha1":"full-sha"}}`))
			}
		case "/reseed/index/index":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			sidSHA := fmt.Sprint(body["sid_sha1"])
			usedSidSHA1 = append(usedSidSHA1, sidSHA)
			if sidSHA == "sub-sha" {
				w.Write([]byte(`{"code":404,"msg":"未查询到可辅种数据"}`))
			} else {
				w.Write([]byte(`{"code":0,"data":{}}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := NewPlugin()
	oldBase := iyuuBaseURL
	iyuuBaseURL = srv.URL
	defer func() { iyuuBaseURL = oldBase }()

	siteMap := map[int]iyuuSite{
		77: {ID: 77, Site: "alpha", BaseURL: "https://alpha.example", DownloadPage: "download.php?id={}"},
		88: {ID: 88, Site: "beta", BaseURL: "https://beta.example", DownloadPage: "download.php?id={}"},
	}
	hostSites := []pluginsdk.SiteSummary{
		{ID: 7, Name: "Alpha", Domain: "alpha.example", Enabled: true},
		{ID: 8, Name: "Beta", Domain: "beta.example", Enabled: true},
	}
	// 仅勾选宿主站点 7（IYUU sid 77）作为辅种目标：initial subset 应为 [77]，全量为 [77 88]。
	br := p.runV247CandidateBatches(context.Background(), v247BatchInput{
		cfg: Config{Token: "tk"}, host: nil, cli: srv.Client(),
		siteMap: siteMap, allSids: []int{77, 88}, hostSites: hostSites,
		selectedSiteIDs: map[int64]bool{7: true},
		queryHashes:     []string{strings.Repeat("4", 40)},
		querySource:     map[string][]reseedSourceRef{},
	})
	if br.FatalErr != nil || br.Aborted || br.APIFailed > 0 {
		t.Fatalf("fallback run should succeed cleanly: %+v", br)
	}
	if len(reportLists) != 2 || len(reportLists[0]) != 1 || len(reportLists[1]) != 2 {
		t.Fatalf("expected subset then full report, got %v", reportLists)
	}
	if len(usedSidSHA1) != 2 || usedSidSHA1[0] != "sub-sha" || usedSidSHA1[1] != "full-sha" {
		t.Fatalf("expected first query sub-sha then full-sha retry, got %v", usedSidSHA1)
	}
}

func TestV247HTTP429StopsFallbackImmediately(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", "45")
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte("rate limited"))
	}))
	defer srv.Close()

	p := NewPlugin()
	r := &v247Runtime{
		p: p, breaker: p.getBreaker(), in: v247BatchInput{cli: srv.Client()},
		siteDown: map[string]string{}, siteOK: map[string]bool{}, siteFailStreak: map[string]int{},
	}
	fr := r.fetchCandidateTorrent(context.Background(), v247URLPlan{urls: []string{srv.URL + "/a", srv.URL + "/b"}}, "1", strings.Repeat("a", 40), nil, iyuuSite{}, "", "", siteRateRule{}, false)
	if !fr.rateLimit || fr.content != nil || hits.Load() != 1 {
		t.Fatalf("HTTP 429 must stop further candidate URL retries, fr=%+v hits=%d", fr, hits.Load())
	}
	r.markRateLimited("example.org", "429 请在 45 秒后重试", 0)
	if r.siteCooldownReady("example.org") {
		t.Fatal("domain should be in cooldown after 429")
	}
}
