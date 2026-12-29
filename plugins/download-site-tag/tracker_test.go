package main

import (
	"reflect"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestParseTrackerMappingsSeparatorsAndComments(t *testing.T) {
	input := stringsJoin(
		"# 注释",
		"  ",
		"a.example -> b.example",
		"c.example → d.example",
		"e.example: f.example",
		"g.example： h.example",
		"i.example   j.example",
		"-> missing-key",
		"missing-value ->",
		"dup.example -> first.example",
		"dup.example -> second.example",
	)
	got := parseTrackerMappings(input)
	want := []trackerMapping{
		{Key: "a.example", Value: "b.example"},
		{Key: "c.example", Value: "d.example"},
		{Key: "e.example", Value: "f.example"},
		{Key: "g.example", Value: "h.example"},
		{Key: "i.example", Value: "j.example"},
		{Key: "dup.example", Value: "second.example"},
	}
	if !reflect.DeepEqual(got.items, want) {
		t.Fatalf("映射解析结果不符:\n got=%+v\nwant=%+v", got.items, want)
	}
}

func TestParseTrackerMappingsEmpty(t *testing.T) {
	if got := parseTrackerMappings(""); len(got.items) != 0 {
		t.Fatalf("空字符串应返回空映射，got=%+v", got.items)
	}
	if got := parseTrackerMappings(" \n# only comment\n\n"); len(got.items) != 0 {
		t.Fatalf("仅注释/空行应返回空映射，got=%+v", got.items)
	}
}

func TestDefaultTrackerMappingsOrderAndValues(t *testing.T) {
	got := parseTrackerMappings(trackerMappingsDefault)
	want := []trackerMapping{
		{Key: "chdbits.xyz", Value: "ptchdbits.co"},
		{Key: "agsvpt.trackers.work", Value: "agsvpt.com"},
		{Key: "tracker.cinefiles.info", Value: "audiences.me"},
	}
	if !reflect.DeepEqual(got.items, want) {
		t.Fatalf("默认 tracker 映射与上游不一致: got=%+v want=%+v", got.items, want)
	}
	defs := formDefaults()["tracker_mappings_str"].(string)
	if defs != trackerMappingsDefault {
		t.Fatal("form 默认 tracker_mappings_str 应与 _tracker_mappings_default 完全一致")
	}
}

func TestResolveTrackerMappingsMergeSemantics(t *testing.T) {
	user := "chdbits.xyz -> override.example\ntracker.cinefiles.info -> keep-position.example\nnew.example -> new-target.example"
	merged := resolveTrackerMappings(user)
	want := []trackerMapping{
		{Key: "chdbits.xyz", Value: "override.example"},
		{Key: "agsvpt.trackers.work", Value: "agsvpt.com"},
		{Key: "tracker.cinefiles.info", Value: "keep-position.example"},
		{Key: "new.example", Value: "new-target.example"},
	}
	if !reflect.DeepEqual(merged.items, want) {
		t.Fatalf("用户映射合并顺序/覆盖错误:\n got=%+v\nwant=%+v", merged.items, want)
	}
	// 空用户串仍保留默认映射（上游：默认映射始终存在）。
	if got := resolveTrackerMappings(""); len(got.items) != 3 {
		t.Fatalf("空用户映射应保留 3 条默认规则，got=%+v", got.items)
	}
}

func TestTrackerMappingLookupFirstMatchByInsertionOrder(t *testing.T) {
	m := newTrackerMappingSet()
	m.set("a.example", "first.example")
	m.set("a.example.b", "second.example")
	// Python dict 迭代顺序：先插入的 a.example 先匹配。
	if v, ok := m.lookup("https://a.example.b/announce"); !ok || v != "first.example" {
		t.Errorf("应按插入顺序返回首个包含匹配，got=%q ok=%v", v, ok)
	}
	if _, ok := m.lookup("https://unrelated.example/announce"); ok {
		t.Error("不应命中无关 tracker")
	}
}

func TestTrackerHostExtraction(t *testing.T) {
	cases := map[string]string{
		"https://tracker.example.com:8443/announce?passkey=x": "tracker.example.com",
		"udp://tracker.example.com:80/announce":               "tracker.example.com",
		"tracker.example.com:8080/announce":                   "tracker.example.com",
		"//tracker.example.com/announce":                      "tracker.example.com",
		"https://user:pass@tracker.example.com/announce":      "tracker.example.com",
		"": "",
	}
	for raw, want := range cases {
		if got := trackerHost(raw); got != want {
			t.Errorf("trackerHost(%q)=%q want %q", raw, got, want)
		}
	}
}

func TestSiteCatalogExactSubdomainAndLongestMatch(t *testing.T) {
	catalog := buildSiteCatalog([]pluginsdk.SiteSummary{
		{Name: "CHDBits", Domain: "chdbits.xyz", Enabled: true},
		{Name: "AgsvPT", Domain: "agsvpt.com", Enabled: false},
		{Name: "Nested", Domain: "tracker.example.com", Enabled: true},
		{Name: "Root", Domain: "example.com", Enabled: true},
	})
	if name, ok := catalog.lookupSiteByDomain("chdbits.xyz"); !ok || name != "CHDBits" {
		t.Errorf("精确域名匹配失败: %q %v", name, ok)
	}
	if name, ok := catalog.lookupSiteByDomain("tracker.chdbits.xyz"); !ok || name != "CHDBits" {
		t.Errorf("子域后缀匹配失败: %q %v", name, ok)
	}
	// 非标签边界不能匹配（evilchdbits.xyz 不是 chdbits.xyz 的子域）。
	if _, ok := catalog.lookupSiteByDomain("evilchdbits.xyz"); ok {
		t.Error("非子域边界不应匹配")
	}
	// 停用站点同样存在（上游 get_indexers 含全部已配置站点，调用方自行过滤）。
	if name, ok := catalog.lookupSiteByDomain("agsvpt.com"); !ok || name != "AgsvPT" {
		t.Errorf("停用站点应可映射: %q %v", name, ok)
	}
	// 长域名优先。
	if name, ok := catalog.lookupSiteByDomain("tracker.example.com"); !ok || name != "Nested" {
		t.Errorf("应优先匹配更长域名: %q %v", name, ok)
	}
	if name, ok := catalog.lookupSiteByDomain("sub.example.com"); !ok || name != "Root" {
		t.Errorf("应回退匹配父域: %q %v", name, ok)
	}
}

func TestIndexerSetUsesPrefixAndJackettPseudoIndexer(t *testing.T) {
	catalog := buildSiteCatalog(siteSummaries("站点A", "站点B"))
	set := catalog.indexerSet("")
	for _, want := range []string{"站点A", "站点B", "JackettIndexers"} {
		if _, ok := set[want]; !ok {
			t.Errorf("无前缀 indexers 缺少 %q: %#v", want, set)
		}
	}
	prefixed := catalog.indexerSet("SITE-")
	for _, want := range []string{"SITE-站点A", "SITE-站点B", "SITE-JackettIndexers"} {
		if _, ok := prefixed[want]; !ok {
			t.Errorf("带前缀 indexers 缺少 %q: %#v", want, prefixed)
		}
	}
	if _, ok := prefixed["JackettIndexers"]; ok {
		t.Error("带前缀时不应同时存在裸 JackettIndexers")
	}
}

func TestCustomIntersectionSuffixSemantics(t *testing.T) {
	iface := customIntersection([]string{"站点", "春天"}, []string{"刷流-春天", "前缀站点", "无关"})
	if _, ok := iface["站点"]; !ok {
		t.Error("tag.endswith(idx) 应命中“前缀站点”")
	}
	if _, ok := iface["春天"]; !ok {
		t.Error("tag.endswith(idx) 应命中“刷流-春天”")
	}
	if len(iface) != 2 {
		t.Errorf("交集结果异常: %#v", iface)
	}
}

func TestPythonCompatCacheKey(t *testing.T) {
	got := mediaTitleCacheKey("小气鬼", "", "")
	want := `["小气鬼", "", ""]`
	if got != want {
		t.Errorf("缓存键格式应与 Python json.dumps ensure_ascii=False 一致:\n got=%s\nwant=%s", got, want)
	}
	got = mediaTitleCacheKey("Example", "2026", "未知")
	want = `["Example", "2026", "未知"]`
	if got != want {
		t.Errorf("缓存键格式错误: got=%s want=%s", got, want)
	}
	// 引号/反斜杠/换行按 Python JSON 转义。
	if got := pythonJSONString("a\"b\\c\nd"); got != `"a\"b\\c\nd"` {
		t.Errorf("JSON 字符串转义错误: %s", got)
	}
	// 非 ASCII 不转义（ensure_ascii=False）。
	if got := pythonJSONString("中文"); got != `"中文"` {
		t.Errorf("非 ASCII 不应转义: %s", got)
	}
}

func stringsJoin(lines ...string) string {
	out := ""
	for i, line := range lines {
		if i > 0 {
			out += "\n"
		}
		out += line
	}
	return out
}
