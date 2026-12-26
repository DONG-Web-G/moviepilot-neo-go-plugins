package main

import (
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
	if !siteNeedsHTTPSParam("a.com") || siteNeedsHTTPSParam("https://hdsky.me") {
		t.Error("siteNeedsHTTPSParam mismatch")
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
	// 0-1 比例值不应被二次缩放
	half, _ := hostTorrentFromMap(map[string]any{"hash": "x", "progress": 0.5})
	if half.Progress != 0.5 {
		t.Errorf("ratio progress got %v", half.Progress)
	}
	if _, ok := hostTorrentFromMap(map[string]any{"name": "no hash"}); ok {
		t.Error("missing hash should be rejected")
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
