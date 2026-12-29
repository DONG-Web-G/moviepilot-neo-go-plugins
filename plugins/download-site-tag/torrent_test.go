package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestNewTorrentViewParsesSnapshotFields(t *testing.T) {
	row := map[string]any{
		"hash":     "abc123",
		"name":     "Example.S01E01.2160p",
		"size":     float64(123456789),
		"added_on": float64(1700000000),
		"tags":     []any{"站点", "剧名", "", "  "},
		"category": "电视",
		"trackers": []any{
			map[string]any{"url": "https://tracker.example.com/announce?passkey=SECRET", "tier": float64(0)},
			map[string]any{"url": "https://pseudo.example/announce", "tier": float64(-1)},
			map[string]any{"announce": "udp://announce.example:80/announce", "tier": float64(1)},
			"https://plain.example/announce",
			map[string]any{"url": ""},
		},
	}
	tv := newTorrentView(row)
	if tv.Hash != "abc123" || tv.Name != "Example.S01E01.2160p" || tv.Size != 123456789 || tv.AddedOn != 1700000000 {
		t.Errorf("基础字段解析错误: %+v", tv)
	}
	if !reflect.DeepEqual(tv.Tags, []string{"站点", "剧名"}) {
		t.Errorf("tags 应去空保序: %#v", tv.Tags)
	}
	if tv.Category != "电视" {
		t.Errorf("category 解析错误: %q", tv.Category)
	}
	wantTrackers := []string{
		"https://tracker.example.com/announce?passkey=SECRET",
		"udp://announce.example:80/announce",
		"https://plain.example/announce",
	}
	if !reflect.DeepEqual(tv.Trackers, wantTrackers) {
		t.Errorf("trackers 解析错误: got=%#v want=%#v", tv.Trackers, wantTrackers)
	}
	// 旧宿主/缺 trackers 数组时的单 tracker 兼容回退。
	single := newTorrentView(map[string]any{
		"hash":    "h",
		"name":    "n",
		"tags":    "a, b, c", // 字符串形式（兼容 qB 原始标签串）
		"tracker": "https://single.example/announce",
	})
	if !reflect.DeepEqual(single.Tags, []string{"a", "b", "c"}) {
		t.Errorf("字符串 tags 解析错误: %#v", single.Tags)
	}
	if !reflect.DeepEqual(single.Trackers, []string{"https://single.example/announce"}) {
		t.Errorf("单 tracker 解析错误: %#v", single.Trackers)
	}
	// 空/缺字段安全。
	empty := newTorrentView(map[string]any{})
	if empty.Hash != "" || len(empty.Tags) != 0 || len(empty.Trackers) != 0 {
		t.Errorf("空行解析错误: %+v", empty)
	}
}

func TestSortTorrentsByAddedOnIsStableAscending(t *testing.T) {
	torrents := []torrentView{
		{Hash: "b", AddedOn: 20},
		{Hash: "a", AddedOn: 10},
		{Hash: "c", AddedOn: 20},
		{Hash: "d", AddedOn: 5},
	}
	sortTorrentsByAddedOn(torrents)
	got := []string{torrents[0].Hash, torrents[1].Hash, torrents[2].Hash, torrents[3].Hash}
	want := []string{"d", "a", "b", "c"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("排序错误: got=%v want=%v", got, want)
	}
}

func TestParseTorrentTrackersPrefersArrayAndFallsBackToSingle(t *testing.T) {
	// 宿主 v1.0.17：快照/上下文提供 trackers []string（rTorrent/多 tracker 统一投影），优先使用。
	withArray := parseTorrentTrackers(map[string]any{
		"trackers": []string{"https://tracker.a.example/announce", "https://tracker.b.example/announce"},
		"tracker":  "https://legacy.example/announce",
	})
	wantArray := []string{"https://tracker.a.example/announce", "https://tracker.b.example/announce"}
	if !reflect.DeepEqual(withArray, wantArray) {
		t.Fatalf("应优先使用 trackers 数组并忽略单 tracker 回退: got=%#v want=%#v", withArray, wantArray)
	}
	// 数组缺失/为空时回退单 tracker（旧宿主兼容）。
	for _, row := range []map[string]any{
		{"tracker": "https://legacy.example/announce"},
		{"trackers": []string{}, "tracker": "https://legacy.example/announce"},
	} {
		if got := parseTorrentTrackers(row); !reflect.DeepEqual(got, []string{"https://legacy.example/announce"}) {
			t.Errorf("数组缺失/为空时应回退单 tracker: got=%#v", got)
		}
	}
	if got := parseTorrentTrackers(map[string]any{}); len(got) != 0 {
		t.Errorf("无 tracker 字段时应为空: %#v", got)
	}
}

func TestTorrentKeyAndTagHelpers(t *testing.T) {
	if _, ok := torrentKeyOf(torrentView{Size: 0, Name: "n"}); ok {
		t.Error("size=0 应返回无 key")
	}
	if _, ok := torrentKeyOf(torrentView{Size: 1, Name: ""}); ok {
		t.Error("name 为空应返回无 key")
	}
	if key, ok := torrentKeyOf(torrentView{Size: 7, Name: "n"}); !ok || key != (torrentKey{Size: 7, Name: "n"}) {
		t.Errorf("key 计算错误: %+v %v", key, ok)
	}
	if generateSiteTag("", "x") != "" || generateMediaTag("", "x") != "" {
		t.Error("空名称应返回空标签")
	}
	if got := generateSiteTag("站点", ""); got != "站点" {
		t.Errorf("无前缀站点标签错误: %q", got)
	}
	if got := generateSiteTag("站点", "站-"); got != "站-站点" {
		t.Errorf("带前缀站点标签错误: %q", got)
	}
	if got := generateMediaTag("剧", "剧-"); got != "剧-剧" {
		t.Errorf("带前缀剧名标签错误: %q", got)
	}
	if !containsAnyTag(stringSet([]string{"a", "b"}), []string{"x", "b"}) {
		t.Error("交集判断错误")
	}
	if containsAnyTag(stringSet([]string{"a"}), []string{"ab"}) {
		t.Error("标签交集应为精确匹配")
	}
}

func TestGenreIDsGetCatMatchesUpstream(t *testing.T) {
	cfg := defaultConfig()
	cases := []struct {
		name   string
		mtype  string
		genres []int
		want   string
	}{
		{name: "电影不查动漫", mtype: "电影", genres: []int{16}, want: "电影"},
		{name: "movie 别名电影", mtype: "movie", genres: []int{16}, want: "电影"},
		{name: "剧集含动画题材", mtype: "电视剧", genres: []int{18, 16}, want: "动漫"},
		{name: "剧集无动画题材", mtype: "电视剧", genres: []int{18, 80}, want: "电视"},
		{name: "tv 别名剧集", mtype: "tv", genres: []int{16}, want: "动漫"},
		{name: "未知类型按剧集", mtype: "未知", genres: nil, want: "电视"},
		{name: "空类型不设置", mtype: "", genres: []int{16}, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := genreIDsGetCat(cfg, tc.mtype, tc.genres); got != tc.want {
				t.Errorf("genreIDsGetCat(%q,%v)=%q want %q", tc.mtype, tc.genres, got, tc.want)
			}
		})
	}
	// 分类名称来自配置（用户可自定义）。
	custom := cfg
	custom.CategoryAnime = "动画"
	if got := genreIDsGetCat(custom, "电视剧", []int{16}); got != "动画" {
		t.Errorf("应使用自定义动漫分类名，got %q", got)
	}
}

func TestTagsMinusAndAppendUnique(t *testing.T) {
	got := tagsMinus([]string{"b", "a", "b", "c", ""}, stringSet([]string{"a"}))
	if !reflect.DeepEqual(got, []string{"b", "c", ""}) {
		// 空串也按原样保留（上游 set 差集不会专门过滤空串；标签清空由宿主/上游入口处理）。
		t.Errorf("tagsMinus 保序去重错误: %#v", got)
	}
	if got := tagsMinus(nil, stringSet([]string{"a"})); got != nil {
		t.Errorf("空输入应返回 nil: %#v", got)
	}
	if got := appendUnique([]string{"a"}, "b", "a", "", "c"); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Errorf("appendUnique 错误: %#v", got)
	}
	if got := uniqueNonEmpty("", "a", "a", "b"); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("uniqueNonEmpty 错误: %#v", got)
	}
}

func TestFindTorrentByHashSupportsHybridIdentity(t *testing.T) {
	hashV2 := strings.Repeat("a", 64)
	row := map[string]any{
		"hash":        hashV2[:40],
		"infohash_v2": hashV2,
		"name":        "Hybrid.Seed",
		"size":        float64(10),
		"tags":        []string{"站点"},
	}
	snap := pluginsdk.DownloaderSnapshot{Name: "qb", Type: "qbittorrent", Torrents: []map[string]any{row}}
	if tv, ok := findTorrentByHash(snap, hashV2); !ok || tv.Name != "Hybrid.Seed" {
		t.Errorf("64 位 v2 hash 应命中 hybrid 种子: %+v %v", tv, ok)
	}
	if tv, ok := findTorrentByHash(snap, hashV2[:40]); !ok || tv.Name != "Hybrid.Seed" {
		t.Errorf("40 位截断 hash 应命中: %+v %v", tv, ok)
	}
	if _, ok := findTorrentByHash(snap, strings.Repeat("b", 40)); ok {
		t.Error("不存在的 hash 不应命中")
	}
}
