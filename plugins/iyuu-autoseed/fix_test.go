package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestMatchPasskey(t *testing.T) {
	pk := map[string]string{
		"hhanclub.net":     "pk1",
		"https://hdsky.me": "pk2",
		"m-team.cc:443":    "pk3",
		"maybe-a-site":     "pk4",
		".hdchina.org":     "pk5",
	}
	cases := []struct {
		domain string
		want   string
	}{
		{"hhanclub.net", "pk1"},
		{"https://hhanclub.net", "pk1"},
		{"a.hhanclub.net", "pk1"},
		{"hdsky.me", "pk2"},
		{"https://hdsky.me/path", "pk2"},
		{"m-team.cc", "pk3"},
		{"sub.m-team.cc", "pk3"},
		{"hdchina.org", "pk5"},
		{"", ""},
		{"hhanclub.net.evil.com", ""},
		{"evil-hhanclub.net", ""},
	}
	for _, c := range cases {
		if got := matchPasskey(c.domain, pk); got != c.want {
			t.Errorf("matchPasskey(%q) = %q, want %q", c.domain, got, c.want)
		}
	}
}

func TestBuildIYUUDownloadURL(t *testing.T) {
	// https 显式为 0 -> http 兜底
	s := iyuuSite{BaseURL: "example.com", DownloadPage: "download.php?id={}", IsHTTPS: []byte("0")}
	got := buildIYUUDownloadURL(s, "123", "pk")
	want := "http://example.com/download.php?id=123&passkey=pk"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
	// true 布尔
	s2 := iyuuSite{BaseURL: "example.com", DownloadPage: "", IsHTTPS: []byte("true")}
	got2 := buildIYUUDownloadURL(s2, "9", "")
	if got2 != "https://example.com/download.php?id=9" {
		t.Errorf("boolean is_https got %q", got2)
	}
	// 带协议前缀时不覆盖
	s3 := iyuuSite{BaseURL: "http://a.com", DownloadPage: "dl/{}", IsHTTPS: []byte("1")}
	if got3 := buildIYUUDownloadURL(s3, "7", ""); got3 != "http://a.com/dl/7" {
		t.Errorf("prefix got %q", got3)
	}
	// 空 base 返回空
	if got4 := buildIYUUDownloadURL(iyuuSite{}, "1", ""); got4 != "" {
		t.Errorf("empty base got %q", got4)
	}
}

func TestIsValidTorrent(t *testing.T) {
	if isValidTorrent([]byte("<html>login page</html>")) {
		t.Error("HTML should be rejected")
	}
	if isValidTorrent([]byte("d8:completei3e10:incompletei0e8:intervali1800e")) {
		t.Error("bencode without info dict should be rejected")
	}
	// 合法最小种子：顶层字典 -> info 字典（length/name/piece length）
	if !isValidTorrent([]byte("d4:infod6:lengthi1e4:name1:a12:piece lengthi16384eee")) {
		t.Error("valid minimal torrent should pass")
	}
	// info 必须是字典
	if isValidTorrent([]byte("d4:infoi1ee")) {
		t.Error("non-dict info should be rejected")
	}
	// 超长字符串长度导致越界的恶意样本不能 panic
	if isValidTorrent([]byte("d4:infod4:name9223372036854775807:eee")) {
		t.Error("overflow length should be rejected")
	}
	// 顶层尾随垃圾数据应拒绝
	if isValidTorrent([]byte("d4:infod6:lengthi1e4:name1:a12:piece lengthi16384eeee")) {
		t.Error("trailing data should be rejected")
	}
}

func TestParseHTTPS(t *testing.T) {
	for raw, want := range map[string]bool{
		"0": false, "1": true, "true": true, "false": false, `"1"`: true, "2": true,
	} {
		s := iyuuSite{IsHTTPS: []byte(raw)}
		got, ok := s.parseHTTPS()
		if !ok {
			t.Errorf("parseHTTPS(%q) should be explicit", raw)
		}
		if got != want {
			t.Errorf("parseHTTPS(%q) = %v want %v", raw, got, want)
		}
	}
	if _, ok := (&iyuuSite{}).parseHTTPS(); ok {
		t.Error("empty should be not explicit")
	}
}

func TestTrimBoolSet(t *testing.T) {
	m := map[string]bool{}
	for i := 0; i < 100; i++ {
		m[string(rune('a'+i%26))+string(rune('0'+i%10))] = true
	}
	trimBoolSet(m, 10)
	if len(m) > 10 {
		t.Errorf("len=%d want <=10", len(m))
	}
}

func TestTruncateForLog(t *testing.T) {
	if got := truncateForLog("你好世界", 2); got != "你好" {
		t.Errorf("got %q", got)
	}
	if got := truncateForLog("short", 10); got != "short" {
		t.Errorf("got %q", got)
	}
	got := truncateForLog(`Get "https://pt.example/download.php?id=1&passkey=SECRET123": timeout`, 120)
	if strings.Contains(got, "SECRET123") || strings.Contains(got, "pt.example") {
		t.Errorf("URL/passkey leaked in log text: %q", got)
	}
	if !strings.Contains(got, "[url]") {
		t.Errorf("expected redacted URL marker, got %q", got)
	}
	got2 := redactLogSecrets("token=abc123&x=1")
	if strings.Contains(got2, "abc123") {
		t.Errorf("query secret leaked: %q", got2)
	}
}

func TestPathWithin(t *testing.T) {
	if !pathWithin("/media/movies/a", "/media/movies") {
		t.Error("prefix should match")
	}
	if !pathWithin("/media/movies", "/media/movies") {
		t.Error("equal should match")
	}
	if pathWithin("/media/moviesx/a", "/media/movies") {
		t.Error("non-prefix must not match")
	}
	if pathWithin("", "/media") {
		t.Error("empty save path must not match")
	}
	if !pathWithin("/anything", "/") {
		t.Error("root nopath should match all")
	}
}

func TestHTTPSParam(t *testing.T) {
	if got := applyHTTPSParam("https://a.com/download.php?id=1"); got != "https://a.com/download.php?id=1&https=1" {
		t.Errorf("got %q", got)
	}
	if got := applyHTTPSParam("https://a.com/download.php?x=1&id=2"); got != "https://a.com/download.php?x=1&id=2&https=1" {
		t.Errorf("got %q", got)
	}
	if got := applyHTTPSParam("https://hdsky.me/download.php?id=1"); got != "https://hdsky.me/download.php?id=1" {
		t.Errorf("hdsky should not get https=1: got %q", got)
	}
	if got := applyHTTPSParam("https://a.com/download.php?id=1&https=1"); got != "https://a.com/download.php?id=1&https=1" {
		t.Errorf("already https=1 must stay unchanged: got %q", got)
	}
	if got := applyHTTPSParam("https://a.com/download.php?id=1&https=0"); got != "https://a.com/download.php?id=1&https=1" {
		t.Errorf("https=0 should be replaced: got %q", got)
	}
}

func TestBuildIYUUDownloadURLPlaceholders(t *testing.T) {
	// V3 模板占位符：id={id} / {passkey} / {uid}
	s := iyuuSite{BaseURL: "https://a.com", DownloadPage: "download.php?id={id}&passkey={passkey}&uid={uid}"}
	if got := buildIYUUDownloadURL(s, "42", "pk1"); got != "https://a.com/download.php?id=42&passkey=pk1" {
		t.Errorf("placeholder got %q", got)
	}
	// 空 passkey / uid 参数应被清理
	if got := buildIYUUDownloadURL(s, "42", ""); got != "https://a.com/download.php?id=42" {
		t.Errorf("empty params got %q", got)
	}
	// 绝对地址模板
	s2 := iyuuSite{DownloadPage: "https://cdn.example.com/dl?id={id}"}
	if got := buildIYUUDownloadURL(s2, "7", ""); got != "https://cdn.example.com/dl?id=7" {
		t.Errorf("absolute template got %q", got)
	}
	// 模板已含 passkey 时不再重复追加
	s3 := iyuuSite{BaseURL: "https://a.com", DownloadPage: "download.php?id={id}&passkey=existing"}
	if got := buildIYUUDownloadURL(s3, "7", "newpk"); got != "https://a.com/download.php?id=7&passkey=existing" {
		t.Errorf("existing passkey got %q", got)
	}
}

func TestMonikaDownloadURL(t *testing.T) {
	s := iyuuSite{BaseURL: "https://monikadesign.uk", RSS: "https://monikadesign.uk/rss/123.abcDEF456?passkey=xx"}
	got, err := monikaDownloadURL(s, "https://monikadesign.uk", "55")
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if got != "https://monikadesign.uk/torrents/download/55.abcDEF456" {
		t.Errorf("got %q", got)
	}
	if _, err := monikaDownloadURL(iyuuSite{BaseURL: "https://monikadesign.uk"}, "https://monikadesign.uk", "55"); err == nil {
		t.Error("missing rss should error")
	}
}

func TestSiteScrapesDetailPage(t *testing.T) {
	cases := []struct {
		site iyuuSite
		want bool
	}{
		{iyuuSite{BaseURL: "https://hdchina.org"}, true},
		{iyuuSite{BaseURL: "https://hdsky.me"}, true},
		{iyuuSite{BaseURL: "https://hdcity.in"}, true},
		{iyuuSite{BaseURL: "https://totheglory.im"}, true},
		{iyuuSite{BaseURL: "https://a.com", DownloadPage: "download.php?hash={id}"}, true},
		{iyuuSite{BaseURL: "https://a.com", DownloadPage: "download.php?authkey=x&id={id}"}, true},
		{iyuuSite{BaseURL: "https://a.com", DownloadPage: "download.php?id={id}"}, false},
	}
	for _, c := range cases {
		if got := siteScrapesDetailPage(c.site); got != c.want {
			t.Errorf("siteScrapesDetailPage(%+v)=%v want %v", c.site, got, c.want)
		}
	}
}

func TestResolveAgainst(t *testing.T) {
	page := "https://a.com/details.php?id=1&hit=1"
	if got := resolveAgainst(page, "download.php?id=1&passkey=x"); got != "https://a.com/download.php?id=1&passkey=x" {
		t.Errorf("relative got %q", got)
	}
	if got := resolveAgainst(page, "/dl/1"); got != "https://a.com/dl/1" {
		t.Errorf("root-relative got %q", got)
	}
	if got := resolveAgainst(page, "https://cdn.a.com/x"); got != "https://cdn.a.com/x" {
		t.Errorf("absolute got %q", got)
	}
}

func TestHostTorrentFromMap(t *testing.T) {
	tr, ok := hostTorrentFromMap(map[string]any{
		"hash":      "ABC123",
		"name":      "Movie 2026",
		"size":      float64(2048),
		"progress":  float64(100),
		"state":     "Seeding",
		"save_path": "/downloads/movies",
		"tags":      []any{"已整理", "辅种"},
	})
	if !ok {
		t.Fatal("should parse valid map")
	}
	if tr.Hash != "abc123" || tr.Progress != 1 || tr.State != "seeding" || len(tr.Tags) != 2 {
		t.Errorf("unexpected torrent: %+v", tr)
	}
	if tr.Size != 2048 || tr.SavePath != "/downloads/movies" {
		t.Errorf("unexpected fields: %+v", tr)
	}
	// 宿主快照 progress 固定为 0-100 百分比：0.5 表示 0.5%，不能按 >1 启发式误判为 50%。
	half, _ := hostTorrentFromMap(map[string]any{"hash": "x", "progress": 0.5})
	if half.Progress != 0.005 {
		t.Errorf("percent progress got %v, want 0.005", half.Progress)
	}
	one, _ := hostTorrentFromMap(map[string]any{"hash": "y", "progress": 1.0})
	if one.Progress != 0.01 {
		t.Errorf("1%% progress got %v, want 0.01", one.Progress)
	}
	if _, ok := hostTorrentFromMap(map[string]any{"name": "no hash"}); ok {
		t.Error("missing hash should be rejected")
	}
}

func TestHostTorrentFromMapPrefersRawState(t *testing.T) {
	tr, ok := hostTorrentFromMap(map[string]any{
		"hash":      "abc",
		"progress":  float64(100),
		"state":     "seeding",
		"raw_state": "checkingUP",
	})
	if !ok {
		t.Fatal("expected torrent")
	}
	if tr.State != "checkingup" {
		t.Fatalf("raw_state must win over normalized state, got %q", tr.State)
	}
}

func TestHostDownloaderAllowed(t *testing.T) {
	cases := []struct {
		filter, name string
		want         bool
	}{
		{"", "qb", true},
		{"qb,tr", "TR", true},
		{"qb,tr", "aria2", false},
		{"qb\ntr", "tr", true},
	}
	for _, c := range cases {
		if got := hostDownloaderAllowed(c.filter, c.name); got != c.want {
			t.Errorf("hostDownloaderAllowed(%q,%q)=%v want %v", c.filter, c.name, got, c.want)
		}
	}
}

func TestIsPausedTorrentState(t *testing.T) {
	for _, s := range []string{"paused", "stopped", "pausedUP", "pausedDL", "stoppedUP", "stoppedDL"} {
		if !isPausedTorrentState(s) {
			t.Errorf("%q should be paused", s)
		}
	}
	for _, s := range []string{"seeding", "stalled", "downloading", "checking"} {
		if isPausedTorrentState(s) {
			t.Errorf("%q should not be paused", s)
		}
	}
}

func TestMatchHostSite(t *testing.T) {
	sites := []pluginsdk.SiteSummary{
		{ID: 1, Name: "M-Team", Domain: "m-team.cc", Enabled: true, HasCookie: true, HasAPIKey: true},
		{ID: 2, Name: "HHanClub", Domain: "hhanclub.net", Enabled: true, HasCookie: true},
		{ID: 3, Name: "Disabled", Domain: "hdsky.me", Enabled: false, HasCookie: true},
		{ID: 4, Name: "Sub", Domain: "sub.hhanclub.net", Enabled: true, HasCookie: false},
	}
	cases := []struct {
		dom  string
		want int64 // 0 = nil
	}{
		{"https://kp.m-team.cc/", 1},
		{"m-team.cc", 1},
		{"https://hhanclub.net", 2},
		{"https://a.hhanclub.net", 2}, // 命中已禁用的 hdsky 不参与；a.hhanclub.net 命中 hhanclub.net
		{"https://hdsky.me", 0},       // 宿主站点已禁用
		{"https://other.com", 0},
		{"", 0},
	}
	for _, c := range cases {
		hs := matchHostSite(c.dom, sites)
		if c.want == 0 {
			if hs != nil {
				t.Errorf("matchHostSite(%q) = %+v, want nil", c.dom, hs)
			}
			continue
		}
		if hs == nil || hs.ID != c.want {
			t.Errorf("matchHostSite(%q) = %+v, want id %d", c.dom, hs, c.want)
		}
	}
	// 更具体的子域优先
	sites2 := []pluginsdk.SiteSummary{
		{ID: 10, Name: "root", Domain: "example.com", Enabled: true, HasCookie: true},
		{ID: 11, Name: "sub", Domain: "sub.example.com", Enabled: true, HasCookie: true},
	}
	if hs := matchHostSite("https://sub.example.com", sites2); hs == nil || hs.ID != 11 {
		t.Errorf("most specific match expected, got %+v", hs)
	}
}

func TestNormalizeSiteDomain(t *testing.T) {
	cases := map[string]string{
		"https://KP.M-Team.cc:443/path?x=1": "kp.m-team.cc",
		".hhanclub.net":                     "hhanclub.net",
		"hhanclub.net.":                     "hhanclub.net",
		"":                                  "",
	}
	for in, want := range cases {
		if got := normalizeSiteDomain(in); got != want {
			t.Errorf("normalizeSiteDomain(%q)=%q want %q", in, got, want)
		}
	}
}

func TestSpecialSiteKind(t *testing.T) {
	cases := []struct {
		site iyuuSite
		want string
	}{
		{iyuuSite{BaseURL: "https://kp.m-team.cc"}, "mteam"},
		{iyuuSite{BaseURL: "https://monikadesign.uk"}, "monika"},
		{iyuuSite{BaseURL: "https://greatposterwall.com"}, "gpw"},
		{iyuuSite{BaseURL: "https://hdchina.org"}, "detail"},
		{iyuuSite{BaseURL: "https://a.com", DownloadPage: "download.php?hash={id}"}, "detail"},
		{iyuuSite{BaseURL: "https://a.com", DownloadPage: "download.php?id={id}"}, ""},
	}
	for _, c := range cases {
		if got := specialSiteKind(c.site); got != c.want {
			t.Errorf("specialSiteKind(%+v)=%q want %q", c.site, got, c.want)
		}
	}
}

func TestParseIDSetAndSelection(t *testing.T) {
	sel := parseIDSetCSV("3, 4\nabc,-1,0,11")
	if len(sel) != 3 || !sel[3] || !sel[4] || !sel[11] || sel[0] || sel[-1] {
		t.Errorf("unexpected set: %v", sel)
	}
	if !siteSelectionAllows(nil, 99) || !siteSelectionAllows(map[int64]bool{}, 99) {
		t.Error("empty selection should allow all")
	}
	if !siteSelectionAllows(sel, 4) || siteSelectionAllows(sel, 5) {
		t.Error("selection filter mismatch")
	}
}

func TestCSVHelpers(t *testing.T) {
	if got := csvNorm("qb,tr"); got != "qb,tr" {
		t.Errorf("csvNorm got %q", got)
	}
	if got := csvNorm("qb\ntr"); got != "qb,tr" {
		t.Errorf("csvNorm newline got %q", got)
	}
	if got := splitCSVList(""); len(got) != 0 {
		t.Errorf("splitCSVList empty got %v", got)
	}
	if got := splitCSVList("qb, tr"); len(got) != 2 || got[1] != "tr" {
		t.Errorf("splitCSVList got %v", got)
	}
}

func TestParseSiteRateRules(t *testing.T) {
	rules, bad := parseSiteRateRules("3 5 20 200\n* 2 0 0\n5 1 2\n7 abc 1 2\n")
	if len(rules) != 2 {
		t.Fatalf("rules=%v", rules)
	}
	r3, ok := siteRuleFor(rules, 3)
	if !ok || r3.Interval != 5*time.Second || r3.PerRun != 20 || r3.Daily != 200 {
		t.Errorf("rule 3 = %+v ok=%v", r3, ok)
	}
	// 站点无专属规则时退回 * 默认规则
	r9, ok := siteRuleFor(rules, 9)
	if !ok || r9.Interval != 2*time.Second || r9.PerRun != 0 {
		t.Errorf("default rule = %+v ok=%v", r9, ok)
	}
	if !bad["5"] || !bad["7"] {
		t.Errorf("bad rules = %v", bad)
	}
	if _, exists := rules["5"]; exists {
		t.Error("bad site rule should not be stored in rules")
	}
}

func TestFlexStringTorrentID(t *testing.T) {
	var v struct {
		ID flexString `json:"torrent_id"`
	}
	// 大整数不能被 float64 转成科学计数法
	if err := json.Unmarshal([]byte(`{"torrent_id":123456789012345678}`), &v); err != nil {
		t.Fatal(err)
	}
	if string(v.ID) != "123456789012345678" {
		t.Errorf("number id got %q", string(v.ID))
	}
	if err := json.Unmarshal([]byte(`{"torrent_id":" 377467 "}`), &v); err != nil {
		t.Fatal(err)
	}
	if string(v.ID) != "377467" {
		t.Errorf("string id got %q", string(v.ID))
	}
	if err := json.Unmarshal([]byte(`{"torrent_id":null}`), &v); err != nil {
		t.Fatal(err)
	}
	if v.ID != "" {
		t.Errorf("null id got %q", string(v.ID))
	}
}

func TestAddPaused(t *testing.T) {
	cases := []struct {
		skip, auto, want bool
	}{
		{false, false, true},
		{false, true, true}, // 未跳过校验时必须暂停等待校验流程
		{true, false, true}, // 跳过校验但未自动开始，保持暂停等待用户确认
		{true, true, false},
	}
	for _, c := range cases {
		cfg := Config{SkipVerify: c.skip, AutoStart: c.auto}
		if got := addPaused(cfg); got != c.want {
			t.Errorf("addPaused(skip=%v,auto=%v)=%v want %v", c.skip, c.auto, got, c.want)
		}
	}
}

func TestTorrentFileName(t *testing.T) {
	got := torrentFileName("a/b:c", "12/34")
	if got != "iyuu_a_b_c_12_34.torrent" {
		t.Errorf("got %q", got)
	}
	if got := torrentFileName("", ""); got != "iyuu_site_unknown.torrent" {
		t.Errorf("fallback got %q", got)
	}
}

func TestExtractLinksIgnoreDataAttrs(t *testing.T) {
	html := []byte(`<a data-href="https://evil/data" href="/download.php?id=1">dl</a><form data-action="/x" action="download.php?id=2"></form>`)
	anchors := extractAnchorLinks(html)
	if len(anchors) != 1 || anchors[0] != "/download.php?id=1" {
		t.Errorf("anchors=%v", anchors)
	}
	actions := extractFormActions(html)
	if len(actions) != 1 || actions[0] != "download.php?id=2" {
		t.Errorf("actions=%v", actions)
	}
}

func TestHostTorrentFromMapFields(t *testing.T) {
	tr, ok := hostTorrentFromMap(map[string]any{
		"hash":         "ABCDEF",
		"name":         "Name",
		"save_path":    "/downloads",
		"content_path": "/downloads/Name",
		"category":     "cat",
		"size":         float64(123),
		"progress":     float64(1),
		"state":        "paused",
		"added_on":     float64(1700000000),
		"tags":         "a, b",
	})
	if !ok || tr.ContentPath != "/downloads/Name" || tr.Category != "cat" || tr.AddedOn != 1700000000 || len(tr.Tags) != 2 {
		t.Errorf("unexpected torrent: %+v", tr)
	}
}

func TestCacheSetsMutuallyExclusive(t *testing.T) {
	p := NewPlugin()
	ctx := context.Background()
	p.recordErr(ctx, "h1")
	p.recordPermErr(ctx, "h1")
	if p.errSet["h1"] || !p.permErrSet["h1"] {
		t.Errorf("perm error should replace temp error: err=%v perm=%v", p.errSet, p.permErrSet)
	}
	p.markDone(ctx, "h1")
	if !p.doneSet["h1"] || p.permErrSet["h1"] || p.errSet["h1"] {
		t.Errorf("done should clear error caches: done=%v err=%v perm=%v", p.doneSet, p.errSet, p.permErrSet)
	}
}

func TestFlexStringInReseedShape(t *testing.T) {
	var data map[string]struct {
		Torrent []struct {
			SID       int        `json:"sid"`
			TorrentID flexString `json:"torrent_id"`
			InfoHash  string     `json:"info_hash"`
		} `json:"torrent"`
	}
	raw := `{"abc":{"torrent":[{"sid":3,"torrent_id":9007199254740993,"info_hash":"H"}]}}`
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		t.Fatal(err)
	}
	if got := string(data["abc"].Torrent[0].TorrentID); got != "9007199254740993" {
		t.Errorf("torrent_id=%q", got)
	}
	if !strings.Contains(raw, "9007199254740993") {
		t.Fatal("bad test data")
	}
}

func TestApplyConfigPreservesHiddenLegacy(t *testing.T) {
	p := NewPlugin()
	p.applyConfigMap(map[string]any{
		"cookiecloud_uuid":     "uuid-1",
		"cookiecloud_password": "pw-1",
		"site_passkeys":        "example.com|pk",
		"host_downloaders":     []any{"qb", "tr"},
		"separate_downloader":  []any{"tr"},
	})
	if p.cfg.HostDownloaders != "qb,tr" || p.cfg.SeparateDown != "tr" {
		t.Fatalf("csv normalize failed: host=%q sep=%q", p.cfg.HostDownloaders, p.cfg.SeparateDown)
	}
	// 前端保存时只提交可见字段，隐藏的旧版兼容配置必须保留。
	p.applyConfigMap(map[string]any{"enabled": true, "token": "tk"})
	if p.cfg.CookieCloudUUID != "uuid-1" || p.cfg.CookieCloudPassword != "pw-1" || p.cfg.SitePasskeys != "example.com|pk" {
		t.Errorf("hidden legacy config cleared: %+v", p.cfg)
	}
	if !p.cfg.Enabled || p.cfg.Token != "tk" || p.cfg.Cron == "" || p.cfg.LabelsAfterSeed == "" {
		t.Errorf("visible config not applied: %+v", p.cfg)
	}
	// 显式提交空值时才清空。
	p.applyConfigMap(map[string]any{"site_passkeys": "", "cookiecloud_uuid": ""})
	if p.cfg.SitePasskeys != "" || p.cfg.CookieCloudUUID != "" {
		t.Errorf("explicit clear failed: %+v", p.cfg)
	}
}

func TestApplyConfigPartialPreservesOtherFields(t *testing.T) {
	p := NewPlugin()
	p.applyConfigMap(map[string]any{
		"cron":                "5 3 * * *",
		"labelsafterseed":     "A,B",
		"host_downloaders":    []any{"tr"},
		"host_sites":          []any{"1", "3"},
		"separate_downloader": []any{"qb"},
		"nolabels":            "保留标签",
		"nopaths":             "/skip",
		"size":                "10",
		"site_rate_limit":     "1 2 3 4",
		"categoryafterseed":   "辅种",
	})
	// 仅保存 enabled 的局部提交不得清空未提交字段或回退默认值。
	p.applyConfigMap(map[string]any{"enabled": true})
	if p.cfg.Cron != "5 3 * * *" || p.cfg.LabelsAfterSeed != "A,B" || p.cfg.HostDownloaders != "tr" ||
		p.cfg.HostSites != "1,3" || p.cfg.SeparateDown != "qb" || p.cfg.NoLabels != "保留标签" ||
		p.cfg.NoPaths != "/skip" || p.cfg.Size != "10" || p.cfg.SiteRateLimit != "1 2 3 4" ||
		p.cfg.CategoryAfter != "辅种" {
		t.Fatalf("partial config save reset fields: %+v", p.cfg)
	}
	// 显式空数组/空串仍应清空对应字段。
	p.applyConfigMap(map[string]any{"host_downloaders": []any{}, "nolabels": ""})
	if p.cfg.HostDownloaders != "" || p.cfg.NoLabels != "" {
		t.Fatalf("explicit clear failed: %+v", p.cfg)
	}
}

func TestPublicConfigMapHidesLegacySecrets(t *testing.T) {
	p := NewPlugin()
	p.applyConfigMap(map[string]any{
		"token":                "iyuu-token",
		"cookiecloud_url":      "http://cc",
		"cookiecloud_uuid":     "uuid",
		"cookiecloud_password": "secret",
		"site_passkeys":        "a.com|pk",
	})
	p.mu.RLock()
	pub := p.publicConfigMapLocked()
	full := p.configMapLocked()
	p.mu.RUnlock()
	if pub["token"] != "iyuu-token" {
		t.Fatal("visible token should remain in public config")
	}
	for _, k := range []string{"cookiecloud_url", "cookiecloud_uuid", "cookiecloud_password", "site_passkeys"} {
		if _, ok := pub[k]; ok {
			t.Errorf("public config leaked %s", k)
		}
		if _, ok := full[k]; !ok {
			t.Errorf("full config lost %s", k)
		}
	}
}

func TestBuildIYUUDownloadURLLeavesNoPlaceholders(t *testing.T) {
	s := iyuuSite{BaseURL: "https://a.com", DownloadPage: "download.php?id={id}&token={token}"}
	if got := buildIYUUDownloadURL(s, "42", "pk"); got != "" {
		t.Errorf("unknown placeholder should return empty, got %q", got)
	}
	// 已知占位符正常替换
	ok := iyuuSite{BaseURL: "https://a.com", DownloadPage: "download.php?id={id}&passkey={passkey}"}
	if got := buildIYUUDownloadURL(ok, "42", "pk"); got != "https://a.com/download.php?id=42&passkey=pk" {
		t.Errorf("known placeholders got %q", got)
	}
}

func TestGenericDownloadNeedsAuth(t *testing.T) {
	cases := []struct {
		page string
		want bool
	}{
		{"download.php?id={id}&passkey={passkey}", true},
		{"download.php?id={id}&uid={uid}", true},
		{"download.php?id={id}", false},
		{"download.php?id={id}&passkey=fixed", false},
		{"", false},
	}
	for _, c := range cases {
		if got := genericDownloadNeedsAuth(iyuuSite{DownloadPage: c.page}); got != c.want {
			t.Errorf("genericDownloadNeedsAuth(%q)=%v want %v", c.page, got, c.want)
		}
	}
}

func TestTorrentCandidateListFlexible(t *testing.T) {
	var one struct {
		Torrent torrentCandidateList `json:"torrent"`
	}
	if err := json.Unmarshal([]byte(`{"torrent":{"sid":3,"torrent_id":123,"info_hash":"ABC"}}`), &one); err != nil {
		t.Fatal(err)
	}
	if len(one.Torrent) != 1 || one.Torrent[0].SID != 3 || string(one.Torrent[0].TorrentID) != "123" || one.Torrent[0].InfoHash != "ABC" {
		t.Errorf("object form: %+v", one.Torrent)
	}
	if err := json.Unmarshal([]byte(`{"torrent":[{"sid":1,"torrent_id":"9","info_hash":"H1"},{"sid":2,"torrent_id":10,"info_hash":"H2"}]}`), &one); err != nil {
		t.Fatal(err)
	}
	if len(one.Torrent) != 2 || string(one.Torrent[1].TorrentID) != "10" {
		t.Errorf("array form: %+v", one.Torrent)
	}
	if err := json.Unmarshal([]byte(`{"torrent":null}`), &one); err != nil || one.Torrent != nil {
		t.Errorf("null form: %v %+v", err, one.Torrent)
	}
	if err := json.Unmarshal([]byte(`{"torrent":"bad"}`), &one); err == nil {
		t.Error("invalid form should fail")
	}
}

func TestTorrentInfoHash(t *testing.T) {
	valid := []byte("d4:infod6:lengthi1e4:name1:a12:piece lengthi16384eee")
	h, ok := torrentInfoHash(valid)
	if !ok || len(h) != 40 || h != strings.ToLower(h) {
		t.Errorf("valid torrent hash=%q ok=%v", h, ok)
	}
	if _, ok := torrentInfoHash([]byte("<html>")); ok {
		t.Error("html should be rejected")
	}
}

func TestClearHistoryPreservesCaches(t *testing.T) {
	p := NewPlugin()
	ctx := context.Background()
	p.recordErr(ctx, "h1")
	p.markDone(ctx, "h2")
	p.history = []HistoryItem{{Status: "辅种成功", InfoHash: "h2"}}
	p.clearHistory(ctx)
	if len(p.history) != 0 {
		t.Fatalf("history not cleared")
	}
	if !p.errSet["h1"] || !p.doneSet["h2"] {
		t.Fatalf("clearHistory must preserve seed caches: err=%v done=%v", p.errSet, p.doneSet)
	}
}

func TestClearCacheSwitchTriggersRun(t *testing.T) {
	p := NewPlugin()
	p.cfg.ClearCache = true
	p.doneSet["h1"] = true
	if once, err := p.consumeOneShot(context.Background()); !once || err != nil {
		t.Fatal("clearcache should request an immediate run")
	}
	if p.cfg.ClearCache || len(p.doneSet) != 0 {
		t.Fatalf("clearcache not consumed: cfg=%v done=%v", p.cfg.ClearCache, p.doneSet)
	}
}
