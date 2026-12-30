package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func setTagRequests(host *fakeHost) []pluginsdk.SetTorrentTagsRequest {
	host.mu.Lock()
	defer host.mu.Unlock()
	out := make([]pluginsdk.SetTorrentTagsRequest, len(host.setTags))
	copy(out, host.setTags)
	return out
}

func resetSetTags(host *fakeHost) {
	host.mu.Lock()
	host.setTags = nil
	host.setTagsCalls = 0
	host.mu.Unlock()
}

func decodeCache(t *testing.T, host *fakeHost) map[string]any {
	t.Helper()
	host.mu.Lock()
	raw, ok := host.kv[mediaTitleCacheKVKey]
	host.mu.Unlock()
	if !ok {
		t.Fatalf("KV 中不存在 %s", mediaTitleCacheKVKey)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("缓存 JSON 解码失败: %v", err)
	}
	return out
}

func TestHistoryScanWritesSiteTagFromHistory(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.histories["abc"] = historyItem("站点", "电视剧", "示例剧", 123)
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, nil, "", "")),
	}
	cfg := testConfig()
	cfg.EnabledTag = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 1 {
		t.Fatalf("应仅写入一次标签，got %d: %+v", len(reqs), reqs)
	}
	if reqs[0].Mode != pluginsdk.TorrentTagModeAppend || !reflect.DeepEqual(reqs[0].Tags, []string{"站点"}) || reqs[0].Category != nil {
		t.Errorf("站点标签写入语义错误: %+v", reqs[0])
	}
	if len(host.tmdbCalls) != 0 {
		t.Errorf("未开启分类时不应查询 TMDB: %v", host.tmdbCalls)
	}
}

func TestHistoryScanWritesMediaTagAndAutoAnimeCategory(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.histories["abc"] = historyItemWithIdentity("站点", "电视剧", "示例剧", 123, "tmdb", "123")
	host.tmdb[123] = pluginsdk.TMDBMetadataResponse{MediaType: "tv", TMDBID: 123, GenreIDs: []int{18, 16}}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, nil, "", "")),
	}
	cfg := testConfig()
	cfg.EnabledTag = false
	cfg.EnabledMediaTag = true
	cfg.EnabledCategory = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 2 {
		t.Fatalf("应写入标签与分类各一次，got %d: %+v", len(reqs), reqs)
	}
	if reqs[0].Mode != pluginsdk.TorrentTagModeAppend || !reflect.DeepEqual(reqs[0].Tags, []string{"示例剧"}) {
		t.Errorf("剧名标签写入语义错误: %+v", reqs[0])
	}
	if reqs[1].Mode != "" || reqs[1].Category == nil || *reqs[1].Category != "动漫" || len(reqs[1].Tags) != 0 {
		t.Errorf("动漫分类写入语义错误: %+v", reqs[1])
	}
	if !reflect.DeepEqual(host.tmdbCalls, []int{123}) {
		t.Errorf("TMDB 分类查询次数/ID 错误: %v", host.tmdbCalls)
	}
}

func TestHistoryScanCategoryMapping(t *testing.T) {
	cases := []struct {
		name     string
		mtype    string
		tmdbID   int
		source   string
		mediaID  string
		genres   []int
		want     string
		wantTMDB bool
	}{
		{name: "电影", mtype: "电影", tmdbID: 11, source: "tmdb", mediaID: "11", genres: []int{16}, want: "电影", wantTMDB: false},
		{name: "剧集普通题材", mtype: "电视剧", tmdbID: 12, source: "tmdb", mediaID: "12", genres: []int{18}, want: "电视", wantTMDB: true},
		{name: "剧集动画题材", mtype: "电视剧", tmdbID: 13, source: "tmdb", mediaID: "13", genres: []int{16}, want: "动漫", wantTMDB: true},
		{name: "V3 来源值 themoviedb 兼容", mtype: "电视剧", tmdbID: 14, source: "themoviedb", mediaID: "14", genres: []int{16}, want: "动漫", wantTMDB: true},
		{name: "非 TMDB 剧集即使带 tmdbid 也不查 TMDB", mtype: "电视剧", tmdbID: 123, source: "douban", mediaID: "456", genres: nil, want: "电视", wantTMDB: false},
		{name: "无显式身份即使带 tmdbid 也不查 TMDB", mtype: "电视剧", tmdbID: 123, genres: []int{16}, want: "电视", wantTMDB: false},
		{name: "TMDB 身份 media_id 为 0 视为空不查", mtype: "电视剧", tmdbID: 12, source: "tmdb", mediaID: "0", genres: nil, want: "电视", wantTMDB: false},
		{name: "TMDB 身份 media_id 非数字不查 TMDB", mtype: "电视剧", tmdbID: 12, source: "tmdb", mediaID: "not-a-number", genres: nil, want: "电视", wantTMDB: false},
		{name: "未知类型按电视", mtype: "未知", tmdbID: 0, genres: nil, want: "电视", wantTMDB: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := newFakeHost()
			host.sites = siteSummaries("站点")
			host.histories["abc"] = historyItemWithIdentity("站点", tc.mtype, "示例剧", tc.tmdbID, tc.source, tc.mediaID)
			if tc.tmdbID > 0 {
				host.tmdb[tc.tmdbID] = pluginsdk.TMDBMetadataResponse{MediaType: "tv", TMDBID: tc.tmdbID, GenreIDs: tc.genres}
			}
			host.downloaders = []pluginsdk.DownloaderSnapshot{
				snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, nil, "", "")),
			}
			cfg := testConfig()
			cfg.EnabledTag = false
			cfg.EnabledMediaTag = false
			cfg.EnabledCategory = true
			p := newTestPlugin(host, cfg)
			if err := p.runComplementedHistory(context.Background()); err != nil {
				t.Fatalf("runComplementedHistory 失败: %v", err)
			}
			reqs := setTagRequests(host)
			if len(reqs) != 1 || reqs[0].Category == nil || *reqs[0].Category != tc.want {
				t.Fatalf("分类写入错误: want=%q reqs=%+v", tc.want, reqs)
			}
			if gotTMDB := len(host.tmdbCalls) > 0; gotTMDB != tc.wantTMDB {
				t.Errorf("TMDB 调用期望=%v 实际=%v calls=%v", tc.wantTMDB, gotTMDB, host.tmdbCalls)
			}
		})
	}
}

func TestHistoryScanSkipsCategoryWhenTorrentAlreadyHasCategory(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.histories["abc"] = historyItem("站点", "电视剧", "示例剧", 123)
	host.tmdb[123] = pluginsdk.TMDBMetadataResponse{GenreIDs: []int{16}}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, nil, "已有分类", "")),
	}
	cfg := testConfig()
	cfg.EnabledTag = false
	cfg.EnabledMediaTag = false
	cfg.EnabledCategory = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("已有分类的种子不应再写入分类: %+v", reqs)
	}
	if len(host.tmdbCalls) != 0 {
		t.Errorf("已有分类时上游也不会调用 TMDB: %v", host.tmdbCalls)
	}
}

func TestHistoryScanSitePrefixMigratesBareSiteTag(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.histories["abc"] = historyItem("站点", "", "", 0)
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, []string{"站点"}, "", "")),
	}
	cfg := testConfig()
	cfg.SitePrefix = "站-"
	cfg.EnabledTag = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 2 {
		t.Fatalf("应执行 remove + append 两次请求，got %d: %+v", len(reqs), reqs)
	}
	if reqs[0].Mode != pluginsdk.TorrentTagModeRemove || !reflect.DeepEqual(reqs[0].Tags, []string{"站点"}) {
		t.Errorf("应先移除裸站点旧标签: %+v", reqs[0])
	}
	if reqs[1].Mode != pluginsdk.TorrentTagModeAppend || !reflect.DeepEqual(reqs[1].Tags, []string{"站-站点"}) {
		t.Errorf("应写入带前缀站点标签: %+v", reqs[1])
	}
}

func TestHistoryScanExistingPrefixedSiteTagSkipsSiteTag(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.histories["abc"] = historyItem("站点", "", "", 0)
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, []string{"站-站点"}, "", "")),
	}
	cfg := testConfig()
	cfg.SitePrefix = "站-"
	cfg.EnabledTag = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("已有当前前缀站点标签时不应再写入: %+v", reqs)
	}
}

func TestHistoryScanTrackersMappingAndSubdomainResolveSite(t *testing.T) {
	cases := []struct {
		name       string
		tracker    string
		siteName   string
		siteDomain string
		wantTag    string
	}{
		{name: "默认映射", tracker: "https://chdbits.xyz/announce?passkey=secret", siteName: "CHDBits", siteDomain: "ptchdbits.co", wantTag: "CHDBits"},
		{name: "子域归一匹配", tracker: "https://tracker.example.com/announce", siteName: "Example", siteDomain: "example.com", wantTag: "Example"},
		{name: "audiences 映射", tracker: "https://tracker.cinefiles.info/announce", siteName: "Audiences", siteDomain: "audiences.me", wantTag: "Audiences"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := newFakeHost()
			host.sites = []pluginsdk.SiteSummary{{Name: tc.siteName, Domain: tc.siteDomain, Enabled: true}}
			host.downloaders = []pluginsdk.DownloaderSnapshot{
				snapshot("qb", "qbittorrent", torrentRow("abc", "Seed.2024.1080p", 100, 1, nil, "", tc.tracker)),
			}
			cfg := testConfig()
			cfg.EnabledTag = true
			cfg.EnabledMediaTag = false
			cfg.EnabledCategory = false
			p := newTestPlugin(host, cfg)
			if err := p.runComplementedHistory(context.Background()); err != nil {
				t.Fatalf("runComplementedHistory 失败: %v", err)
			}
			reqs := setTagRequests(host)
			if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{tc.wantTag}) {
				t.Fatalf("tracker 站点识别错误: want=%q reqs=%+v", tc.wantTag, reqs)
			}
		})
	}
}

func TestHistoryScanSkipsUnknownTorrentWithoutIdentity(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed.2024.1080p", 100, 1, nil, "", "")),
	}
	cfg := testConfig()
	cfg.EnabledTag = true
	cfg.EnabledMediaTag = false
	cfg.EnabledCategory = false
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("无站点/媒体身份且未开启识别时不应写入: %+v", reqs)
	}
}

func TestHistoryScanAuxSeedSharesDisposeHistoryAndDropsSite(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.histories["h1"] = historyItem("站点", "电视剧", "示例剧", 0)
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent",
			torrentRow("h1", "同名种子", 100, 1, nil, "", ""),
			torrentRow("h2", "同名种子", 100, 2, nil, "", ""),
		),
	}
	cfg := testConfig()
	cfg.EnabledTag = true
	cfg.EnabledMediaTag = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 2 {
		t.Fatalf("应分别处理原始种子与辅种，got %d: %+v", len(reqs), reqs)
	}
	// 第一个种子（按 added_on 排序）：站点 + 剧名。
	if !reflect.DeepEqual(reqs[0].Hashes, []string{"h1"}) || !reflect.DeepEqual(reqs[0].Tags, []string{"站点", "示例剧"}) {
		t.Errorf("原始种子标签错误: %+v", reqs[0])
	}
	// 辅种：继承剧名，但站点被清空，不应再打站点标签（上游 dispose_history.torrent_site=None）。
	if !reflect.DeepEqual(reqs[1].Hashes, []string{"h2"}) || !reflect.DeepEqual(reqs[1].Tags, []string{"示例剧"}) {
		t.Errorf("辅种标签错误（应仅保留剧名）: %+v", reqs[1])
	}
}

func TestHistoryScanNoWriteWhenNothingChanges(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.histories["abc"] = historyItem("站点", "电视剧", "示例剧", 123)
	host.tmdb[123] = pluginsdk.TMDBMetadataResponse{GenreIDs: []int{18}}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, []string{"站点", "示例剧"}, "电视", "")),
	}
	cfg := testConfig()
	cfg.EnabledTag = true
	cfg.EnabledMediaTag = true
	cfg.EnabledCategory = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("标签与分类均未变化时不应写回: %+v", reqs)
	}
}

func TestHistoryScanRecognitionCachesTitleAndPythonKey(t *testing.T) {
	host := newFakeHost()
	host.recognizeHook = func(req pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		return &pluginsdk.MediaRecognizeResponse{
			Recognized:    true,
			Title:         "小气鬼",
			EnTitle:       "The Thrifty Angel",
			OriginalTitle: "The Thrifty Angel",
			Type:          "电影",
			TMDBID:        12345,
		}, nil
	}
	host.sites = siteSummaries("站点")
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent",
			torrentRow("nohist", "小气鬼.The.Thrifty.Angel.2026.2160p.WEB-DL", 200, 2, []string{"站点"}, "", ""),
		),
	}
	cfg := testConfig()
	cfg.EnabledTag = true
	cfg.EnabledMediaTag = true
	cfg.EnabledMediaRecognize = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if len(host.recognizeCalls) != 1 {
		t.Fatalf("应调用一次媒体识别，got %d", len(host.recognizeCalls))
	}
	req := host.recognizeCalls[0]
	if req.Title != "小气鬼.The.Thrifty.Angel.2026.2160p.WEB-DL" || req.Year != "2026" || req.MediaType != "" {
		t.Errorf("识别请求应使用完整资源名+解析年份（电影不传类型提示）: %+v", req)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"小气鬼"}) {
		t.Fatalf("识别标题标签写入错误: %+v", reqs)
	}
	cache := decodeCache(t, host)
	key := `["小气鬼", "2026", "未知"]`
	entry, ok := cache[key]
	if !ok {
		t.Fatalf("缓存键应为 Python 兼容格式 %s，实际键=%v", key, mapKeys(cache))
	}
	entryMap, ok := entry.(map[string]any)
	if !ok || entryMap["title"] != "小气鬼" {
		t.Fatalf("缓存条目结构错误: %#v", entry)
	}
	names, _ := entryMap["names"].([]any)
	if len(names) != 2 || names[0] != "小气鬼" || names[1] != "The Thrifty Angel" {
		t.Errorf("缓存 names 应包含 title 与别名: %#v", entryMap["names"])
	}
}

func TestHistoryScanRecognitionNoMatchWritesNegativeCacheAndSkipsRetry(t *testing.T) {
	host := newFakeHost()
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		// 确认无匹配：Recognized=false 且 Degraded=false；即使仍回显本地解析标题也不得打标签。
		return &pluginsdk.MediaRecognizeResponse{Title: "不存在的剧", Type: "电视剧", Year: "2026"}, nil
	}
	host.sites = siteSummaries("站点")
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent",
			torrentRow("nohist", "小气鬼.The.Thrifty.Angel.2026.2160p.WEB-DL", 200, 2, []string{"站点"}, "", ""),
		),
	}
	cfg := testConfig()
	cfg.EnabledMediaTag = true
	cfg.EnabledMediaRecognize = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("确认无匹配不应写标签: %+v", reqs)
	}
	if len(host.recognizeCalls) != 1 {
		t.Fatalf("首次应调用一次识别，calls=%d", len(host.recognizeCalls))
	}
	cache := decodeCache(t, host)
	key := `["小气鬼", "2026", "未知"]`
	entry, ok := cache[key]
	if !ok {
		t.Fatalf("确认无匹配应写入 {} 负缓存，键=%v", mapKeys(cache))
	}
	if m, ok := entry.(map[string]any); !ok || len(m) != 0 {
		t.Fatalf("负缓存条目应为空对象 {}，got=%#v", entry)
	}
	if host.kvSets != 1 {
		t.Fatalf("确认无匹配应写一次负缓存，kvSets=%d", host.kvSets)
	}
	// 第二次运行命中 {} 负缓存，不再调用识别接口（与上游一致）。
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("第二次 runComplementedHistory 失败: %v", err)
	}
	if len(host.recognizeCalls) != 1 {
		t.Errorf("负缓存命中后不应重复识别，calls=%d", len(host.recognizeCalls))
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("负缓存命中不应写标签: %+v", reqs)
	}
}

func TestHistoryScanRecognitionUsesLegacyNonEmptyCacheWithoutAPICall(t *testing.T) {
	host := newFakeHost()
	cacheRaw, err := json.Marshal(map[string]any{
		`["小气鬼", "2026", "未知"]`: map[string]any{"title": "缓存剧名", "names": []any{"缓存剧名"}},
	})
	if err != nil {
		t.Fatalf("构造缓存失败: %v", err)
	}
	host.kv[mediaTitleCacheKVKey] = cacheRaw
	host.sites = siteSummaries("站点")
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent",
			torrentRow("nohist", "小气鬼.The.Thrifty.Angel.2026.2160p.WEB-DL", 200, 2, []string{"站点"}, "", ""),
		),
	}
	cfg := testConfig()
	cfg.EnabledMediaTag = true
	cfg.EnabledMediaRecognize = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if len(host.recognizeCalls) != 0 {
		t.Fatalf("缓存命中时不应调用识别接口，calls=%d", len(host.recognizeCalls))
	}
	reqs := setTagRequests(host)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"缓存剧名"}) {
		t.Fatalf("缓存标题标签写入错误: %+v", reqs)
	}
}

func TestHistoryScanRecognitionLegacyEmptyCacheIsNegativeHit(t *testing.T) {
	host := newFakeHost()
	key := `["小气鬼", "2026", "未知"]`
	cacheRaw, err := json.Marshal(map[string]any{
		key: map[string]any{},
	})
	if err != nil {
		t.Fatalf("构造旧缓存失败: %v", err)
	}
	host.kv[mediaTitleCacheKVKey] = cacheRaw
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		return &pluginsdk.MediaRecognizeResponse{Recognized: true, Title: "小气鬼", TMDBID: 123}, nil
	}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent",
			torrentRow("nohist", "小气鬼.The.Thrifty.Angel.2026.2160p.WEB-DL", 200, 2, nil, "", ""),
		),
	}
	cfg := testConfig()
	cfg.EnabledTag = false
	cfg.EnabledMediaTag = true
	cfg.EnabledMediaRecognize = true
	p := newTestPlugin(host, cfg)
	for i := 0; i < 2; i++ {
		if err := p.runComplementedHistory(context.Background()); err != nil {
			t.Fatalf("runComplementedHistory 失败: %v", err)
		}
	}
	if len(host.recognizeCalls) != 0 {
		t.Fatalf("旧版 {} 应作为负缓存命中，不应重新识别，calls=%d", len(host.recognizeCalls))
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("负缓存命中不应写入剧名标签: %+v", reqs)
	}
	if host.kvSets != 0 {
		t.Fatalf("负缓存命中不应改写缓存，kvSets=%d", host.kvSets)
	}
	cache := decodeCache(t, host)
	entry, ok := cache[key]
	if !ok {
		t.Fatalf("旧版 {} 条目应保留: %v", mapKeys(cache))
	}
	if m, ok := entry.(map[string]any); !ok || len(m) != 0 {
		t.Errorf("旧版 {} 条目不应被改写: %#v", entry)
	}
}

func TestHistoryScanRecognitionExceptionIsNotCached(t *testing.T) {
	host := newFakeHost()
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		return nil, errors.New("recognizer offline")
	}
	host.sites = siteSummaries("站点")
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent",
			torrentRow("nohist", "小气鬼.The.Thrifty.Angel.2026.2160p.WEB-DL", 200, 2, []string{"站点"}, "", ""),
		),
	}
	cfg := testConfig()
	cfg.EnabledMediaTag = true
	cfg.EnabledMediaRecognize = true
	p := newTestPlugin(host, cfg)
	for i := 0; i < 2; i++ {
		if err := p.runComplementedHistory(context.Background()); err != nil {
			t.Fatalf("runComplementedHistory 失败: %v", err)
		}
	}
	if len(host.recognizeCalls) != 2 {
		t.Errorf("异常不应污染缓存，两次扫描应重试识别，calls=%d", len(host.recognizeCalls))
	}
	if host.kvSets != 0 {
		t.Errorf("异常路径不应写缓存，kvSets=%d", host.kvSets)
	}
}

func TestHistoryScanRecognitionDegradedNotCachedAndRetried(t *testing.T) {
	host := newFakeHost()
	// Degraded=true（元数据瞬时异常/不可用）：不写缓存、不打标签，下一轮重试。
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		return &pluginsdk.MediaRecognizeResponse{
			Recognized: false,
			Degraded:   true,
			ErrorCode:  pluginsdk.MediaRecognizeErrTimeout,
			Title:      "不存在的剧",
			EnTitle:    "Missing Show",
			Type:       "电视剧",
			Year:       "2026",
		}, nil
	}
	host.sites = siteSummaries("站点")
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent",
			torrentRow("nohist", "不存在的剧.S01E01.1080p.WEB-DL", 200, 2, []string{"站点"}, "", ""),
		),
	}
	cfg := testConfig()
	cfg.EnabledTag = true
	cfg.EnabledMediaTag = true
	cfg.EnabledMediaRecognize = true
	p := newTestPlugin(host, cfg)

	// 直接调用：降级响应返回空标题，不写任何缓存。
	title, err := p.recognizeMediaTitle(context.Background(), cfg, "不存在的剧.S01E01.1080p.WEB-DL", nil)
	if err != nil {
		t.Fatalf("降级响应不应返回错误（按未识别处理）: %v", err)
	}
	if title != "" {
		t.Fatalf("降级响应不能视为识别成功，got title=%q", title)
	}
	if host.kvSets != 0 {
		t.Fatalf("降级响应不应写正/负缓存，kvSets=%d", host.kvSets)
	}
	host.mu.Lock()
	_, cacheExists := host.kv[mediaTitleCacheKVKey]
	host.mu.Unlock()
	if cacheExists {
		t.Fatalf("降级响应不应在 KV 写入缓存")
	}

	// 历史扫描（降级再发生一次）：不打剧名标签，仍不缓存。
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("降级响应不应打剧名标签: %+v", reqs)
	}
	if host.kvSets != 0 {
		t.Fatalf("降级响应不应写缓存，kvSets=%d", host.kvSets)
	}
	if len(host.recognizeCalls) != 2 {
		t.Errorf("降级不缓存，第二次扫描应重试识别，calls=%d", len(host.recognizeCalls))
	}

	// 元数据恢复：第三轮识别成功并写入正缓存、打剧名标签。
	host.mu.Lock()
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		return &pluginsdk.MediaRecognizeResponse{
			Recognized: true,
			Title:      "恢复剧名",
			Type:       "电视剧",
			TMDBID:     321,
		}, nil
	}
	host.mu.Unlock()
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("恢复后 runComplementedHistory 失败: %v", err)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"恢复剧名"}) {
		t.Fatalf("恢复后应写入识别标题标签: %+v", reqs)
	}
	if len(host.recognizeCalls) != 3 {
		t.Errorf("恢复后应再调用一次识别，calls=%d", len(host.recognizeCalls))
	}
}

func TestHistoryScanRecognitionMetadataWithoutTMDBIDStillCaches(t *testing.T) {
	host := newFakeHost()
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		// Recognized 由宿主显式给出（与是否含 TMDBID 无关）。
		return &pluginsdk.MediaRecognizeResponse{
			Recognized: true,
			Title:      "元数据剧",
			Type:       "电视剧",
			Overview:   "剧情简介",
			Genres:     []string{"Drama"},
		}, nil
	}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent",
			torrentRow("nohist", "元数据剧.2026.S01E01.1080p", 200, 2, nil, "", ""),
		),
	}
	cfg := testConfig()
	cfg.EnabledTag = false
	cfg.EnabledMediaTag = true
	cfg.EnabledMediaRecognize = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"元数据剧"}) {
		t.Fatalf("带元数据的成功响应应写剧名标签: %+v", reqs)
	}
	cache := decodeCache(t, host)
	key := `["元数据剧", "2026", "电视剧"]`
	entry, ok := cache[key]
	if !ok {
		t.Fatalf("带元数据的成功响应应缓存，键=%v", mapKeys(cache))
	}
	if m, ok := entry.(map[string]any); !ok || m["title"] != "元数据剧" {
		t.Fatalf("缓存内容错误: %#v", entry)
	}
	// 第二次扫描命中缓存，不再调用识别。
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("第二次 runComplementedHistory 失败: %v", err)
	}
	if len(host.recognizeCalls) != 1 {
		t.Errorf("成功缓存后不应重复识别，calls=%d", len(host.recognizeCalls))
	}
}

func TestHistoryScanCacheReadFailureSkipsSeedAndDoesNotOverwrite(t *testing.T) {
	host := newFakeHost()
	cacheRaw, err := json.Marshal(map[string]any{
		`["A", "2024", "未知"]`: map[string]any{"title": "A", "names": []any{"A"}},
	})
	if err != nil {
		t.Fatalf("构造缓存失败: %v", err)
	}
	host.kv[mediaTitleCacheKVKey] = cacheRaw
	host.kvGetErr = errors.New("kv read failed")
	host.kvGetErrOnce = true
	host.sites = siteSummaries("站点")
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent",
			torrentRow("nohist", "小气鬼.The.Thrifty.Angel.2026.2160p.WEB-DL", 200, 2, nil, "", ""),
		),
	}
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		return &pluginsdk.MediaRecognizeResponse{Recognized: true, Title: "B", TMDBID: 999}, nil
	}
	cfg := testConfig()
	cfg.EnabledTag = false
	cfg.EnabledMediaTag = true
	cfg.EnabledMediaRecognize = true
	p := newTestPlugin(host, cfg)

	// 首次扫描：KVGet 失败 → 本轮跳过该种子（不识别、不写标签、不写缓存），原有 A 保持不变。
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if len(host.recognizeCalls) != 0 {
		t.Errorf("缓存读取失败时本轮应跳过识别，calls=%d", len(host.recognizeCalls))
	}
	if host.kvSets != 0 {
		t.Errorf("缓存读取失败时不得写回覆盖持久缓存，kvSets=%d", host.kvSets)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Errorf("缓存读取失败时应跳过该种子，不应写标签: %+v", reqs)
	}
	cache := decodeCache(t, host)
	if _, ok := cache[`["A", "2024", "未知"]`]; !ok {
		t.Fatalf("原有缓存 A 被覆盖/丢失: %v", mapKeys(cache))
	}

	// 再次扫描：KVGet 成功加载 A；识别 B 成功后将 A+B 一起写回。
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("第二次 runComplementedHistory 失败: %v", err)
	}
	if len(host.recognizeCalls) != 1 {
		t.Fatalf("缓存读取恢复后应识别一次，calls=%d", len(host.recognizeCalls))
	}
	if host.kvSets != 1 {
		t.Errorf("识别成功应写回一次缓存，kvSets=%d", host.kvSets)
	}
	cache = decodeCache(t, host)
	if _, ok := cache[`["A", "2024", "未知"]`]; !ok {
		t.Errorf("写回缓存时不应丢失原有 A: %v", mapKeys(cache))
	}
	entry, ok := cache[`["小气鬼", "2026", "未知"]`]
	if !ok {
		t.Fatalf("写回缓存应包含新识别 B，键=%v", mapKeys(cache))
	}
	if m, ok := entry.(map[string]any); !ok || m["title"] != "B" {
		t.Errorf("新缓存条目错误: %#v", entry)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"B"}) {
		t.Fatalf("缓存恢复后应识别并写入 B 标签: %+v", reqs)
	}
}

func TestHistoryScanRecognitionCacheWriteFailureSkipsSeedAndRetries(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent",
			torrentRow("nohist", "写失败剧.2026.S01E01.1080p", 200, 2, []string{"站点"}, "", ""),
		),
	}
	host.kvSetErr = errors.New("kv write failed")
	var calls atomic.Int32
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		calls.Add(1)
		return &pluginsdk.MediaRecognizeResponse{Recognized: true, Title: "写失败剧", Type: "电视剧", TMDBID: 555}, nil
	}
	cfg := testConfig()
	cfg.EnabledTag = false
	cfg.EnabledMediaTag = true
	cfg.EnabledMediaRecognize = true
	p := newTestPlugin(host, cfg)
	key := `["写失败剧", "2026", "电视剧"]`

	// 首次：KVSet 失败 → 对齐上游 save_data 异常，本轮跳过该种子、不写标签、内存不保留该条目。
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("首次应调用一次识别，calls=%d", calls.Load())
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("缓存写入失败时不应写剧名标签: %+v", reqs)
	}
	if host.kvSets != 0 {
		t.Fatalf("缓存写入失败不应计为成功写入，kvSets=%d", host.kvSets)
	}
	host.mu.Lock()
	_, persisted := host.kv[mediaTitleCacheKVKey]
	host.mu.Unlock()
	if persisted {
		t.Fatalf("KVSet 失败时不应存在持久化缓存")
	}
	p.cacheMu.Lock()
	_, inMemory := p.titleCache[key]
	p.cacheMu.Unlock()
	if inMemory {
		t.Fatalf("缓存写入失败应回滚内存条目，不能冒充已缓存")
	}

	// 恢复后下一轮重新识别、成功缓存并写入标签。
	host.mu.Lock()
	host.kvSetErr = nil
	host.mu.Unlock()
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("第二次 runComplementedHistory 失败: %v", err)
	}
	if calls.Load() != 2 {
		t.Errorf("缓存写入失败不缓存，下一轮应重试识别，calls=%d", calls.Load())
	}
	reqs := setTagRequests(host)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"写失败剧"}) {
		t.Fatalf("恢复后应写入剧名标签: %+v", reqs)
	}
	cache := decodeCache(t, host)
	entry, ok := cache[key]
	if !ok {
		t.Fatalf("恢复后应写入缓存条目，键=%v", mapKeys(cache))
	}
	if m, ok := entry.(map[string]any); !ok || m["title"] != "写失败剧" {
		t.Fatalf("缓存条目错误: %#v", entry)
	}
}

func TestHistoryScanRecognitionReusesExistingAliasTag(t *testing.T) {
	host := newFakeHost()
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		return &pluginsdk.MediaRecognizeResponse{
			Recognized: true,
			Title:      "外语标题",
			EnTitle:    "既有剧名",
			TMDBID:     100,
		}, nil
	}
	host.sites = siteSummaries("站点")
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent",
			torrentRow("nohist", "小气鬼.The.Thrifty.Angel.2026.2160p.WEB-DL", 200, 2, []string{"站点", "既有剧名"}, "", ""),
		),
	}
	cfg := testConfig()
	cfg.EnabledMediaTag = true
	cfg.EnabledMediaRecognize = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if len(host.recognizeCalls) != 1 {
		t.Fatalf("应识别一次，calls=%d", len(host.recognizeCalls))
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("已有别名标签时不应新增其它语言标签: %+v", reqs)
	}
	cache := decodeCache(t, host)
	entry := cache[`["小气鬼", "2026", "未知"]`]
	entryMap, _ := entry.(map[string]any)
	if entryMap["title"] != "外语标题" {
		t.Errorf("缓存标题应为识别结果，got %#v", entry)
	}
}

func TestHistoryScanRecognitionAddsNewTitleWhenNoAliasMatched(t *testing.T) {
	host := newFakeHost()
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		return &pluginsdk.MediaRecognizeResponse{Recognized: true, Title: "新剧名", OriginalTitle: "别名", TMDBID: 100}, nil
	}
	host.sites = siteSummaries("站点")
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent",
			torrentRow("nohist", "小气鬼.The.Thrifty.Angel.2026.2160p.WEB-DL", 200, 2, []string{"站点"}, "", ""),
		),
	}
	cfg := testConfig()
	cfg.EnabledMediaTag = true
	cfg.EnabledMediaRecognize = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"新剧名"}) {
		t.Fatalf("无别名命中时应写入识别标题: %+v", reqs)
	}
}

func TestHistoryScanRecognitionPrefixMigratesBareTitleTag(t *testing.T) {
	host := newFakeHost()
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		return &pluginsdk.MediaRecognizeResponse{Recognized: true, Title: "剧名", TMDBID: 100}, nil
	}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent",
			torrentRow("nohist", "剧名.2024.1080p", 200, 2, []string{"剧名"}, "", ""),
		),
	}
	cfg := testConfig()
	cfg.EnabledMediaTag = true
	cfg.EnabledMediaRecognize = true
	cfg.MediaPrefix = "剧-"
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 2 {
		t.Fatalf("应迁移裸剧名标签（remove + append），got %d: %+v", len(reqs), reqs)
	}
	if reqs[0].Mode != pluginsdk.TorrentTagModeRemove || !reflect.DeepEqual(reqs[0].Tags, []string{"剧名"}) {
		t.Errorf("应移除裸剧名旧标签: %+v", reqs[0])
	}
	if reqs[1].Mode != pluginsdk.TorrentTagModeAppend || !reflect.DeepEqual(reqs[1].Tags, []string{"剧-剧名"}) {
		t.Errorf("应写入带前缀剧名标签: %+v", reqs[1])
	}
}

func TestHistoryScanTransmissionSetsFinalTagUnion(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.histories["abc"] = historyItem("站点", "电视剧", "示例剧", 0)
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("tr", "transmission", torrentRow("abc", "种子A", 100, 1, []string{"旧标签", "站点", "示例剧"}, "", "")),
	}
	cfg := testConfig()
	cfg.Downloaders = []string{"tr"}
	cfg.SitePrefix = "站-"
	cfg.MediaPrefix = "剧-"
	cfg.EnabledTag = true
	cfg.EnabledMediaTag = true
	cfg.EnabledCategory = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 1 {
		t.Fatalf("TR 应整体写回一次标签集合，got %d: %+v", len(reqs), reqs)
	}
	if reqs[0].Mode != pluginsdk.TorrentTagModeSet || reqs[0].Category != nil {
		t.Errorf("TR 应使用 mode=set 且不设置分类: %+v", reqs[0])
	}
	want := []string{"旧标签", "站-站点", "剧-示例剧"}
	if !reflect.DeepEqual(reqs[0].Tags, want) {
		t.Errorf("TR 最终标签集合错误:\n got=%v\nwant=%v", reqs[0].Tags, want)
	}
}

func TestHistoryScanQbRemoveAppendCategoryOrderAndRetry(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.histories["abc"] = historyItem("站点", "电视剧", "示例剧", 123)
	host.tmdb[123] = pluginsdk.TMDBMetadataResponse{MediaType: "tv", TMDBID: 123, GenreIDs: []int{18}}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, []string{"站点", "示例剧"}, "", "")),
	}
	var categoryAttempts atomic.Int32
	host.setTagsHook = func(req pluginsdk.SetTorrentTagsRequest, _ int) error {
		if req.Category != nil {
			if categoryAttempts.Add(1) == 1 {
				return errors.New("category missing")
			}
		}
		return nil
	}
	cfg := testConfig()
	cfg.SitePrefix = "站-"
	cfg.MediaPrefix = "剧-"
	cfg.EnabledTag = true
	cfg.EnabledMediaTag = true
	cfg.EnabledCategory = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 4 {
		t.Fatalf("应执行 remove + append + category(失败) + category(重试)，got %d: %+v", len(reqs), reqs)
	}
	if reqs[0].Mode != pluginsdk.TorrentTagModeRemove || !reflect.DeepEqual(reqs[0].Tags, []string{"站点", "示例剧"}) {
		t.Errorf("第 1 步应移除旧裸标签: %+v", reqs[0])
	}
	if reqs[1].Mode != pluginsdk.TorrentTagModeAppend || !reflect.DeepEqual(reqs[1].Tags, []string{"站-站点", "剧-示例剧"}) {
		t.Errorf("第 2 步应追加带前缀新标签: %+v", reqs[1])
	}
	if reqs[2].Mode != "" || reqs[2].Category == nil || *reqs[2].Category != "电视" || len(reqs[2].Tags) != 0 {
		t.Errorf("第 3 步应仅设置分类: %+v", reqs[2])
	}
	if reqs[3].Mode != "" || reqs[3].Category == nil || *reqs[3].Category != "电视" {
		t.Errorf("分类失败后应原样重试: %+v", reqs[3])
	}
	if categoryAttempts.Load() != 2 {
		t.Errorf("分类应尝试两次，got %d", categoryAttempts.Load())
	}
}

func TestHistoryScanQbCategoryOnlyKeepsTagsUntouched(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.histories["abc"] = historyItem("站点", "电影", "示例电影", 0)
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, []string{"已有标签"}, "", "")),
	}
	cfg := testConfig()
	cfg.EnabledTag = false
	cfg.EnabledMediaTag = false
	cfg.EnabledCategory = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 1 {
		t.Fatalf("仅分类变化应只发一次请求，got %d: %+v", len(reqs), reqs)
	}
	if reqs[0].Mode != "" || len(reqs[0].Tags) != 0 || reqs[0].Category == nil || *reqs[0].Category != "电影" {
		t.Errorf("仅分类更新不应携带标签（宿主 mode=\"\" 只改分类，不触碰标签）: %+v", reqs[0])
	}
}

func TestHistoryScanOneTorrentErrorDoesNotStopOthers(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.histories["bad"] = historyItem("站点", "", "", 0)
	host.histories["good"] = historyItem("站点", "", "", 0)
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent",
			torrentRow("bad", "Bad.Seed", 100, 1, nil, "", ""),
			torrentRow("good", "Good.Seed", 200, 2, nil, "", ""),
		),
	}
	host.setTagsHook = func(req pluginsdk.SetTorrentTagsRequest, _ int) error {
		if len(req.Hashes) > 0 && req.Hashes[0] == "bad" {
			return errors.New("boom")
		}
		return nil
	}
	cfg := testConfig()
	cfg.EnabledTag = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 2 {
		t.Fatalf("两个种子都应尝试写入，got %d: %+v", len(reqs), reqs)
	}
	if reqs[1].Hashes[0] != "good" || !reflect.DeepEqual(reqs[1].Tags, []string{"站点"}) {
		t.Errorf("前一个种子异常不应阻断后续种子: %+v", reqs[1])
	}
}

func TestHistoryScanListsSitesErrorAbortsWithoutTagging(t *testing.T) {
	host := newFakeHost()
	host.sitesErr = errors.New("sites unavailable")
	host.histories["abc"] = historyItem("站点", "", "", 0)
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, nil, "", "")),
	}
	cfg := testConfig()
	cfg.EnabledTag = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("站点目录不可用时应跳过本轮，避免误打标签: %+v", reqs)
	}
}

func TestHistoryScanCleanupUnusedTagsAfterScan(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, []string{"站点", "used"}, "", "")),
	}
	host.tagLists["qb"] = []string{"站点", "used", "unused", "another-unused"}
	cfg := testConfig()
	cfg.EnabledTag = true
	cfg.EnabledDelTags = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if len(host.tagListCalls) != 1 || host.tagListCalls[0] != "qb" {
		t.Fatalf("扫描结束后应查询 qb 标签清册一次，got=%v", host.tagListCalls)
	}
	if len(host.deleteTags) != 1 {
		t.Fatalf("扫描结束后应删除未使用标签一次，got=%d", len(host.deleteTags))
	}
	req := host.deleteTags[0]
	if req.Downloader != "qb" || !reflect.DeepEqual(req.Tags, []string{"unused", "another-unused"}) || !req.UnusedOnly {
		t.Fatalf("删除请求应为 unused 集合且 UnusedOnly=true，got=%+v", req)
	}
}

func TestHistoryScanCleanupRefreshesTorrentsAfterTagging(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.histories["abc"] = historyItem("站点", "", "历史剧名", 0)
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, []string{"used"}, "", "")),
	}
	host.tagLists["qb"] = []string{"历史剧名", "used", "unused"}
	// 模拟真实宿主：写入标签后快照随之更新（供清理前刷新读取）。
	host.setTagsHook = func(req pluginsdk.SetTorrentTagsRequest, _ int) error {
		if len(req.Tags) == 0 {
			return nil
		}
		host.mu.Lock()
		defer host.mu.Unlock()
		row := host.downloaders[0].Torrents[0]
		row["tags"] = appendUnique(asStringSlice(row["tags"]), req.Tags...)
		return nil
	}
	cfg := testConfig()
	cfg.EnabledTag = false
	cfg.EnabledMediaTag = true
	cfg.EnabledDelTags = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"历史剧名"}) {
		t.Fatalf("应写入历史剧名标签，got=%+v", reqs)
	}
	if len(host.deleteTags) != 1 || !reflect.DeepEqual(host.deleteTags[0].Tags, []string{"unused"}) || !host.deleteTags[0].UnusedOnly {
		t.Fatalf("清理前应刷新快照，不能把本轮刚写入的“历史剧名”误判为未使用: deleteTags=%+v", host.deleteTags)
	}
}

func TestHistoryScanCleanupSkipsNonQB(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.histories["abc"] = historyItem("站点", "", "", 0)
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("tr", "transmission", torrentRow("abc", "种子A", 100, 1, []string{"站点"}, "", "")),
	}
	host.tagLists["tr"] = []string{"站点", "unused"}
	cfg := testConfig()
	cfg.Downloaders = []string{"tr"}
	cfg.EnabledTag = true
	cfg.EnabledDelTags = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if len(host.tagListCalls) != 0 || len(host.deleteTags) != 0 {
		t.Fatalf("非 qB 下载器不应查询/删除标签定义: lists=%v deletes=%+v", host.tagListCalls, host.deleteTags)
	}
}

func TestTaskDelUnusedTagsFirstRunEstablishesBaseline(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent",
			torrentRow("h1", "A", 100, 1, []string{"站点"}, "", ""),
		),
	}
	host.tagLists["qb"] = []string{"站点", "unused"}
	host.syncHook = func(req pluginsdk.SyncDownloaderChangesRequest, _ int) (*pluginsdk.SyncDownloaderChangesResponse, error) {
		return &pluginsdk.SyncDownloaderChangesResponse{
			Downloader:    req.Downloader,
			NextCursor:    42,
			FullUpdate:    true,
			RemovedHashes: []string{"stale"}, // 首次分支只建立基线，即使带 removed_hashes 也不清理
		}, nil
	}
	cfg := testConfig()
	cfg.EnabledDelTags = true
	p := newTestPlugin(host, cfg)

	// 首次（无游标）仅以 cursor=0 建立基线（等价上游 rid=0 初始化），不清理。
	p.taskDelUnusedTags(context.Background())
	if len(host.syncCalls) != 1 || host.syncCalls[0].Downloader != "qb" || host.syncCalls[0].Cursor != 0 {
		t.Fatalf("首次应以 cursor=0 同步一次: %+v", host.syncCalls)
	}
	if len(host.tagListCalls) != 0 || len(host.deleteTags) != 0 {
		t.Fatalf("首次只应建立基线，不应查询/删除标签: lists=%v deletes=%+v", host.tagListCalls, host.deleteTags)
	}
	p.delMu.Lock()
	cursor, ok := p.delCursors["qb"]
	p.delMu.Unlock()
	if !ok || cursor != 42 {
		t.Fatalf("应保存 next_cursor=42，got ok=%v cursor=%d", ok, cursor)
	}
}

func TestTaskDelUnusedTagsRemovedHashesTriggersCleanup(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("h1", "A", 100, 1, []string{"站点"}, "", "")),
	}
	host.tagLists["qb"] = []string{"站点", "unused"}
	host.syncHook = func(req pluginsdk.SyncDownloaderChangesRequest, call int) (*pluginsdk.SyncDownloaderChangesResponse, error) {
		if call == 1 {
			return &pluginsdk.SyncDownloaderChangesResponse{Downloader: req.Downloader, NextCursor: 10, FullUpdate: true}, nil
		}
		return &pluginsdk.SyncDownloaderChangesResponse{
			Downloader:    req.Downloader,
			NextCursor:    11,
			FullUpdate:    false,
			RemovedHashes: []string{"h2"},
		}, nil
	}
	cfg := testConfig()
	cfg.EnabledDelTags = true
	p := newTestPlugin(host, cfg)

	p.taskDelUnusedTags(context.Background()) // 基线
	if len(host.deleteTags) != 0 {
		t.Fatalf("建立基线时不应清理: %+v", host.deleteTags)
	}
	p.taskDelUnusedTags(context.Background()) // 使用上次游标 10 → removed_hashes
	if len(host.syncCalls) != 2 || host.syncCalls[0].Cursor != 0 || host.syncCalls[1].Cursor != 10 {
		t.Fatalf("第二次应携带 last_cursor=10: %+v", host.syncCalls)
	}
	if len(host.tagListCalls) != 1 {
		t.Fatalf("发现删除种子后应查询标签清册一次，got=%v", host.tagListCalls)
	}
	if len(host.deleteTags) != 1 || !reflect.DeepEqual(host.deleteTags[0].Tags, []string{"unused"}) || !host.deleteTags[0].UnusedOnly {
		t.Fatalf("发现删除种子后应清理未使用标签（UnusedOnly=true）: %+v", host.deleteTags)
	}
	p.delMu.Lock()
	cursor := p.delCursors["qb"]
	p.delMu.Unlock()
	if cursor != 11 {
		t.Fatalf("应更新 next_cursor=11，got=%d", cursor)
	}
}

func TestTaskDelUnusedTagsFullUpdateResetsAndSkipsCleanup(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("h1", "A", 100, 1, []string{"站点"}, "", "")),
	}
	host.tagLists["qb"] = []string{"站点", "unused"}
	host.syncHook = func(req pluginsdk.SyncDownloaderChangesRequest, call int) (*pluginsdk.SyncDownloaderChangesResponse, error) {
		switch call {
		case 1:
			return &pluginsdk.SyncDownloaderChangesResponse{Downloader: req.Downloader, NextCursor: 5, FullUpdate: true}, nil
		case 2:
			// full_update=true 即使同时带 removed_hashes 也应重置并跳过清理。
			return &pluginsdk.SyncDownloaderChangesResponse{Downloader: req.Downloader, NextCursor: 20, FullUpdate: true, RemovedHashes: []string{"h2"}}, nil
		default:
			return &pluginsdk.SyncDownloaderChangesResponse{Downloader: req.Downloader, NextCursor: 21, FullUpdate: false, RemovedHashes: []string{"h2"}}, nil
		}
	}
	cfg := testConfig()
	cfg.EnabledDelTags = true
	p := newTestPlugin(host, cfg)

	for i := 0; i < 3; i++ {
		p.taskDelUnusedTags(context.Background())
	}
	if len(host.syncCalls) != 3 || host.syncCalls[0].Cursor != 0 || host.syncCalls[1].Cursor != 5 || host.syncCalls[2].Cursor != 20 {
		t.Fatalf("游标传递错误: %+v", host.syncCalls)
	}
	if len(host.tagListCalls) != 1 || len(host.deleteTags) != 1 {
		t.Fatalf("仅第三次（非 full_update 且 removed_hashes 非空）应清理: lists=%d deletes=%d", len(host.tagListCalls), len(host.deleteTags))
	}
	p.delMu.Lock()
	cursor := p.delCursors["qb"]
	p.delMu.Unlock()
	if cursor != 21 {
		t.Fatalf("full_update 后仍应更新 next_cursor=21，got=%d", cursor)
	}
}

func TestTaskDelUnusedTagsSkipsNonQBAndContinuesAfterSyncError(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("tr", "transmission", torrentRow("t1", "T", 100, 1, []string{"站点"}, "", "")),
		snapshot("qb1", "qbittorrent", torrentRow("h1", "A", 100, 1, []string{"站点"}, "", "")),
		snapshot("qb2", "qbittorrent", torrentRow("h2", "B", 100, 2, []string{"站点"}, "", "")),
	}
	host.tagLists["qb1"] = []string{"站点", "unused"}
	host.tagLists["qb2"] = []string{"站点", "unused"}
	host.syncHook = func(req pluginsdk.SyncDownloaderChangesRequest, _ int) (*pluginsdk.SyncDownloaderChangesResponse, error) {
		if req.Downloader == "qb1" {
			return nil, errors.New("sync down")
		}
		return &pluginsdk.SyncDownloaderChangesResponse{Downloader: req.Downloader, NextCursor: 9, FullUpdate: true}, nil
	}
	cfg := testConfig()
	cfg.Downloaders = []string{"tr", "qb1", "qb2"}
	cfg.EnabledDelTags = true
	p := newTestPlugin(host, cfg)

	p.taskDelUnusedTags(context.Background())
	if len(host.syncCalls) != 2 || host.syncCalls[0].Downloader != "qb1" || host.syncCalls[1].Downloader != "qb2" {
		t.Fatalf("只有 qB 下载器应同步，且 qb1 出错后仍应继续 qb2: %+v", host.syncCalls)
	}
	if len(host.deleteTags) != 0 || len(host.tagListCalls) != 0 {
		t.Fatalf("基线同步不应触发清理: lists=%v deletes=%+v", host.tagListCalls, host.deleteTags)
	}
	p.delMu.Lock()
	_, qb1Saved := p.delCursors["qb1"]
	qb2Cursor := p.delCursors["qb2"]
	p.delMu.Unlock()
	if qb1Saved {
		t.Errorf("qb1 同步失败不应保存游标")
	}
	if qb2Cursor != 9 {
		t.Errorf("qb2 应正常保存游标 9，got=%d", qb2Cursor)
	}
}

func TestTaskDelUnusedTagsListTagsErrorSkipsDelete(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("h1", "A", 100, 1, []string{"站点"}, "", "")),
	}
	host.tagLists["qb"] = []string{"站点", "unused"}
	host.tagListErr = errors.New("tags list down")
	host.syncHook = func(req pluginsdk.SyncDownloaderChangesRequest, call int) (*pluginsdk.SyncDownloaderChangesResponse, error) {
		if call == 1 {
			return &pluginsdk.SyncDownloaderChangesResponse{Downloader: req.Downloader, NextCursor: 1, FullUpdate: true}, nil
		}
		return &pluginsdk.SyncDownloaderChangesResponse{Downloader: req.Downloader, NextCursor: 2, RemovedHashes: []string{"h2"}}, nil
	}
	cfg := testConfig()
	cfg.EnabledDelTags = true
	p := newTestPlugin(host, cfg)
	p.taskDelUnusedTags(context.Background())
	p.taskDelUnusedTags(context.Background())

	if len(host.tagListCalls) != 1 {
		t.Fatalf("应尝试查询一次标签清册，got=%v", host.tagListCalls)
	}
	if len(host.deleteTags) != 0 {
		t.Fatalf("标签清册失败不应删除: %+v", host.deleteTags)
	}
	p.delMu.Lock()
	cursor := p.delCursors["qb"]
	p.delMu.Unlock()
	if cursor != 2 {
		t.Errorf("清册失败不影响游标推进: got=%d", cursor)
	}
}

func TestTaskDelUnusedTagsDeleteErrorLogsAndContinues(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb1", "qbittorrent", torrentRow("h1", "A", 100, 1, []string{"站点"}, "", "")),
		snapshot("qb2", "qbittorrent", torrentRow("h2", "B", 100, 2, []string{"站点"}, "", "")),
	}
	host.tagLists["qb1"] = []string{"站点", "unused"}
	host.deleteTagsErr = errors.New("delete down")
	host.syncHook = func(req pluginsdk.SyncDownloaderChangesRequest, _ int) (*pluginsdk.SyncDownloaderChangesResponse, error) {
		if req.Downloader == "qb1" && req.Cursor == 5 {
			return &pluginsdk.SyncDownloaderChangesResponse{Downloader: req.Downloader, NextCursor: 6, RemovedHashes: []string{"gone"}}, nil
		}
		return &pluginsdk.SyncDownloaderChangesResponse{Downloader: req.Downloader, NextCursor: 7, FullUpdate: req.Cursor == 0}, nil
	}
	cfg := testConfig()
	cfg.Downloaders = []string{"qb1", "qb2"}
	cfg.EnabledDelTags = true
	p := newTestPlugin(host, cfg)
	p.delCursors["qb1"] = 5

	p.taskDelUnusedTags(context.Background())
	if len(host.syncCalls) != 2 || host.syncCalls[0].Downloader != "qb1" || host.syncCalls[0].Cursor != 5 || host.syncCalls[1].Downloader != "qb2" {
		t.Fatalf("删除失败后仍应继续其它下载器: %+v", host.syncCalls)
	}
	if len(host.deleteTags) != 1 || host.deleteTags[0].Downloader != "qb1" {
		t.Fatalf("应尝试删除 qb1 未使用标签: %+v", host.deleteTags)
	}
	p.delMu.Lock()
	qb1 := p.delCursors["qb1"]
	qb2 := p.delCursors["qb2"]
	p.delMu.Unlock()
	if qb1 != 6 || qb2 != 7 {
		t.Errorf("删除失败不影响游标推进: qb1=%d qb2=%d", qb1, qb2)
	}
}

func TestTaskDelUnusedTagsSkipsWhenNoTagsOrNoTorrents(t *testing.T) {
	newHost := func(torrents ...map[string]any) *fakeHost {
		host := newFakeHost()
		host.downloaders = []pluginsdk.DownloaderSnapshot{snapshot("qb", "qbittorrent", torrents...)}
		host.syncHook = func(req pluginsdk.SyncDownloaderChangesRequest, _ int) (*pluginsdk.SyncDownloaderChangesResponse, error) {
			return &pluginsdk.SyncDownloaderChangesResponse{Downloader: req.Downloader, NextCursor: 2, RemovedHashes: []string{"gone"}}, nil
		}
		return host
	}
	cfg := testConfig()
	cfg.EnabledDelTags = true

	t.Run("无标签", func(t *testing.T) {
		host := newHost(torrentRow("h1", "A", 100, 1, []string{"站点"}, "", ""))
		p := newTestPlugin(host, cfg)
		p.delCursors["qb"] = 1
		p.taskDelUnusedTags(context.Background())
		if len(host.tagListCalls) != 1 || len(host.deleteTags) != 0 {
			t.Fatalf("无标签时应查询一次并跳过删除: lists=%v deletes=%+v", host.tagListCalls, host.deleteTags)
		}
		if host.listDownloadersCalls != 1 {
			t.Errorf("无标签时无需刷新种子快照，ListDownloaders calls=%d", host.listDownloadersCalls)
		}
	})

	t.Run("无种子", func(t *testing.T) {
		host := newHost()
		host.tagLists["qb"] = []string{"站点", "unused"}
		p := newTestPlugin(host, cfg)
		p.delCursors["qb"] = 1
		p.taskDelUnusedTags(context.Background())
		if len(host.tagListCalls) != 1 || len(host.deleteTags) != 0 {
			t.Fatalf("无种子时应跳过删除: lists=%v deletes=%+v", host.tagListCalls, host.deleteTags)
		}
		if host.listDownloadersCalls != 2 {
			t.Errorf("应刷新一次种子快照后跳过，ListDownloaders calls=%d", host.listDownloadersCalls)
		}
	})

	t.Run("刷新后取不到下载器", func(t *testing.T) {
		host := newHost(torrentRow("h1", "A", 100, 1, []string{"站点"}, "", ""))
		host.tagLists["qb"] = []string{"站点", "unused"}
		host.listDownloadersHook = func(call int, snapshots []pluginsdk.DownloaderSnapshot) ([]pluginsdk.DownloaderSnapshot, error) {
			if call >= 2 {
				return nil, nil
			}
			return snapshots, nil
		}
		p := newTestPlugin(host, cfg)
		p.delCursors["qb"] = 1
		p.taskDelUnusedTags(context.Background())
		if len(host.deleteTags) != 0 {
			t.Fatalf("刷新后取不到下载器时应跳过删除: %+v", host.deleteTags)
		}
	})
}

func mapKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestHistoryViewFromRecordNormalizesMediaIdentity(t *testing.T) {
	cases := []struct {
		name        string
		rec         historyRecord
		wantSource  string
		wantMediaID string
	}{
		{name: "宿主 tmdb 来源", rec: historyRecord{MediaSource: "tmdb", MediaID: " 123 "}, wantSource: mediaSourceTMDB, wantMediaID: "123"},
		{name: "V3 themoviedb 来源", rec: historyRecord{MediaSource: "themoviedb", MediaID: "123"}, wantSource: mediaSourceTMDB, wantMediaID: "123"},
		{name: "大小写与空白归一", rec: historyRecord{MediaSource: " TMDB ", MediaID: " 456 "}, wantSource: mediaSourceTMDB, wantMediaID: "456"},
		{name: "非 TMDB 来源保留", rec: historyRecord{MediaSource: "douban", MediaID: "789"}, wantSource: "douban", wantMediaID: "789"},
		{name: "动态扩展来源保留", rec: historyRecord{MediaSource: "my_source.v1", MediaID: "99"}, wantSource: "my_source.v1", wantMediaID: "99"},
		{name: "来源为空时同时清空", rec: historyRecord{MediaID: "123"}, wantSource: "", wantMediaID: ""},
		{name: "media_id 为空时同时清空", rec: historyRecord{MediaSource: "tmdb"}, wantSource: "", wantMediaID: ""},
		{name: "media_id 为 0 时同时清空", rec: historyRecord{MediaSource: "tmdb", MediaID: "0"}, wantSource: "", wantMediaID: ""},
		{name: "非法来源置空", rec: historyRecord{MediaSource: "bad source", MediaID: "123"}, wantSource: "", wantMediaID: ""},
		{name: "仅 tmdbid 不再推断身份", rec: historyRecord{TMDBID: 123}, wantSource: "", wantMediaID: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := tc.rec
			rec.TorrentSite = "站点"
			rec.Type = "电视剧"
			rec.Title = "剧"
			view := historyViewFromRecord(rec)
			if view.MediaSource != tc.wantSource || view.MediaID != tc.wantMediaID {
				t.Errorf("身份归一错误: source=%q id=%q，want source=%q id=%q", view.MediaSource, view.MediaID, tc.wantSource, tc.wantMediaID)
			}
			if view.TorrentSite != "站点" || view.Type != "电视剧" || view.Title != "剧" {
				t.Errorf("基础字段拷贝错误: %+v", view)
			}
		})
	}
}

func TestHistoryScanRecognitionWithPrefixReusesPrefixedAlias(t *testing.T) {
	host := newFakeHost()
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		return &pluginsdk.MediaRecognizeResponse{Recognized: true, Title: "外语标题", EnTitle: "既有剧名", TMDBID: 100}, nil
	}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent",
			torrentRow("nohist", "小气鬼.The.Thrifty.Angel.2026.2160p.WEB-DL", 200, 2, []string{"剧-既有剧名"}, "", ""),
		),
	}
	cfg := testConfig()
	cfg.EnabledMediaTag = true
	cfg.EnabledMediaRecognize = true
	cfg.MediaPrefix = "剧-"
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("带前缀别名标签已存在时不应新增其它标签: %+v", reqs)
	}
}

func TestHistoryScanReadsTrackerArrayWhenHostProvidesIt(t *testing.T) {
	host := newFakeHost()
	host.sites = []pluginsdk.SiteSummary{{Name: "Example", Domain: "example.com", Enabled: true}}
	row := map[string]any{
		"hash":     "abc",
		"name":     "Seed.2024",
		"size":     float64(100),
		"added_on": float64(1),
		"tags":     []string{},
		"trackers": []any{
			map[string]any{"url": "https://tracker.unknown.example/announce", "tier": float64(0)},
			map[string]any{"url": "https://tracker.example.com/announce", "tier": float64(1)},
		},
	}
	host.downloaders = []pluginsdk.DownloaderSnapshot{snapshot("qb", "qbittorrent", row)}
	cfg := testConfig()
	cfg.EnabledTag = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"Example"}) {
		t.Fatalf("宿主提供 trackers 数组时应遍历全部 tracker 命中第二个: %+v", reqs)
	}
}

func TestHistoryScanContextCancelledStops(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.histories["abc"] = historyItem("站点", "", "", 0)
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, nil, "", "")),
	}
	cfg := testConfig()
	cfg.EnabledTag = true
	p := newTestPlugin(host, cfg)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.runComplementedHistory(ctx); err != nil {
		t.Fatalf("取消上下文应安静返回: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("取消后不应写标签: %+v", reqs)
	}
}

func TestSetTorrentInfoUsesHashLookupWhenTorrentNil(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("tr", "transmission", torrentRow("abc", "Seed", 100, 1, []string{"旧标签"}, "", "")),
	}
	cfg := testConfig()
	cfg.Downloaders = []string{"tr"}
	p := newTestPlugin(host, cfg)
	svc := &downloaderService{Name: "tr", Type: "transmission", Snapshot: host.downloaders[0]}
	if err := p.setTorrentInfo(context.Background(), host, svc, "abc", nil, []string{"新标签"}, "", nil, false, nil); err != nil {
		t.Fatalf("setTorrentInfo 失败: %v", err)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 1 || reqs[0].Mode != pluginsdk.TorrentTagModeSet || !reflect.DeepEqual(reqs[0].Tags, []string{"旧标签", "新标签"}) {
		t.Fatalf("torrent=nil 时应按 hash 回查并合并原始标签: %+v", reqs)
	}
}

func TestSetTorrentInfoLogsAndSkipsWhenHashNotFound(t *testing.T) {
	host := newFakeHost()
	cfg := testConfig()
	p := newTestPlugin(host, cfg)
	svc := &downloaderService{Name: "qb", Type: "qbittorrent"}
	if err := p.setTorrentInfo(context.Background(), host, svc, "missing", nil, []string{"站点"}, "", nil, false, nil); err != nil {
		t.Fatalf("查不到种子时上游是记录错误并返回，不应向上抛错: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("查不到种子时不应写标签: %+v", reqs)
	}
}

func TestSetTorrentInfoQbRemoveFailureStillAppendsAndSetsCategory(t *testing.T) {
	host := newFakeHost()
	cfg := testConfig()
	p := newTestPlugin(host, cfg)
	removeErr := errors.New("remove failed")
	host.setTagsHook = func(req pluginsdk.SetTorrentTagsRequest, _ int) error {
		if req.Mode == pluginsdk.TorrentTagModeRemove {
			return removeErr
		}
		return nil
	}
	svc := &downloaderService{Name: "qb", Type: "qbittorrent"}
	err := p.setTorrentInfo(context.Background(), host, svc, "abc", &torrentView{Hash: "abc", Tags: []string{"旧"}}, []string{"新标签"}, "电视", nil, false, []string{"旧标签"})
	if !errors.Is(err, removeErr) {
		t.Fatalf("应返回首个（remove）错误供上层日志，got %v", err)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 3 {
		t.Fatalf("remove 失败后仍应继续 append 与 category，got %d: %+v", len(reqs), reqs)
	}
	if reqs[0].Mode != pluginsdk.TorrentTagModeRemove || !reflect.DeepEqual(reqs[0].Tags, []string{"旧标签"}) {
		t.Errorf("第 1 步应为 remove: %+v", reqs[0])
	}
	if reqs[1].Mode != pluginsdk.TorrentTagModeAppend || !reflect.DeepEqual(reqs[1].Tags, []string{"新标签"}) {
		t.Errorf("第 2 步仍应 append 新标签: %+v", reqs[1])
	}
	if reqs[2].Mode != "" || reqs[2].Category == nil || *reqs[2].Category != "电视" {
		t.Errorf("第 3 步仍应设置分类: %+v", reqs[2])
	}
}

func TestSetTorrentInfoQbAppendFailureStillSetsCategory(t *testing.T) {
	host := newFakeHost()
	cfg := testConfig()
	p := newTestPlugin(host, cfg)
	appendErr := errors.New("append failed")
	host.setTagsHook = func(req pluginsdk.SetTorrentTagsRequest, _ int) error {
		if req.Mode == pluginsdk.TorrentTagModeAppend {
			return appendErr
		}
		return nil
	}
	svc := &downloaderService{Name: "qb", Type: "qbittorrent"}
	err := p.setTorrentInfo(context.Background(), host, svc, "abc", &torrentView{Hash: "abc"}, []string{"新标签"}, "动漫", nil, false, nil)
	if !errors.Is(err, appendErr) {
		t.Fatalf("应返回首个（append）错误供上层日志，got %v", err)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 2 {
		t.Fatalf("append 失败后仍应继续 category，got %d: %+v", len(reqs), reqs)
	}
	if reqs[0].Mode != pluginsdk.TorrentTagModeAppend || !reflect.DeepEqual(reqs[0].Tags, []string{"新标签"}) {
		t.Errorf("第 1 步应为 append: %+v", reqs[0])
	}
	if reqs[1].Mode != "" || reqs[1].Category == nil || *reqs[1].Category != "动漫" {
		t.Errorf("第 2 步仍应设置分类: %+v", reqs[1])
	}
}

func TestHistoryScanQBContextTrackersFallbackOnSingleSnapshotTracker(t *testing.T) {
	host := newFakeHost()
	host.sites = []pluginsdk.SiteSummary{{Name: "Audiences", Domain: "audiences.me", Enabled: true}}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "https://unknown.example/announce")),
	}
	// 有下载历史行但站点为空：宿主 qB 快照只有单 tracker，应经 GetDownloadContext 取全量后重试。
	host.histories["abc"] = historyItem("", "", "", 0)
	host.downloadContexts["abc"] = pluginsdk.DownloadContextResponse{
		Trackers: []string{
			"https://unknown.example/announce",
			"https://tracker.cinefiles.info/announce",
		},
	}
	cfg := testConfig()
	cfg.EnabledTag = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if host.contextCalls != 1 {
		t.Fatalf("有历史且快照 tracker 未命中时应调用一次 GetDownloadContext，calls=%d", host.contextCalls)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"Audiences"}) {
		t.Fatalf("应通过 context 全量 tracker 补站点标签，got=%+v", reqs)
	}
}

func TestHistoryScanQBContextFailureKeepsNoSiteTag(t *testing.T) {
	host := newFakeHost()
	host.sites = []pluginsdk.SiteSummary{{Name: "Audiences", Domain: "audiences.me", Enabled: true}}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "https://unknown.example/announce")),
	}
	host.histories["abc"] = historyItem("", "", "", 0)
	host.contextErr = errors.New("context down")
	cfg := testConfig()
	cfg.EnabledTag = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("context 失败不应中断扫描: %v", err)
	}
	if host.contextCalls != 1 {
		t.Fatalf("有历史且快照 tracker 未命中时应尝试一次 context，calls=%d", host.contextCalls)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("context 失败时不得伪造站点标签: %+v", reqs)
	}
}

func TestHistoryScanQBNoHistoryDoesNotCallContext(t *testing.T) {
	host := newFakeHost()
	host.sites = []pluginsdk.SiteSummary{{Name: "Audiences", Domain: "audiences.me", Enabled: true}}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "https://unknown.example/announce")),
	}
	cfg := testConfig()
	cfg.EnabledTag = true
	p := newTestPlugin(host, cfg)
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if host.contextCalls != 0 {
		t.Fatalf("无下载历史的辅种无法经 context 取全量 tracker，不应发起无谓调用，calls=%d", host.contextCalls)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("无历史且单 tracker 未命中时不得伪造站点标签: %+v", reqs)
	}
}

func TestHistoryScanCleansFallbackTorrentTitle(t *testing.T) {
	cases := []struct {
		name        string
		title       string
		torrentName string
		wantTag     string
	}{
		{name: "完整资源名回退", title: "Show.S01E01.1080p.WEB-DL", torrentName: "Show.S01E01.1080p.WEB-DL", wantTag: "Show"},
		{name: "年份开头片名", title: "1917.2019.1080p", torrentName: "1917.2019.1080p", wantTag: "1917"},
		{name: "中文季标记", title: "Show.第1季.2023.1080p", torrentName: "Show.第1季.2023.1080p", wantTag: "Show"},
		{name: "中文数字季仅剩季标记时回退原值", title: "Show.第二季.S01E01.1080p", torrentName: "Show.第二季.S01E01.1080p", wantTag: "Show.第二季.S01E01.1080p"},
		{name: "解析为空回退原值", title: "1923.S01E01.1080p", torrentName: "1923.S01E01.1080p", wantTag: "1923.S01E01.1080p"},
		{name: "正常媒体标题不变", title: "正常媒体标题", torrentName: "Show.S01E01.1080p", wantTag: "正常媒体标题"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := newFakeHost()
			host.sites = siteSummaries("站点")
			host.downloaders = []pluginsdk.DownloaderSnapshot{
				snapshot("qb", "qbittorrent", torrentRow("abc", tc.torrentName, 100, 1, nil, "", "")),
			}
			item := historyItem("站点", "", tc.title, 0)
			item.TorrentName = tc.torrentName
			host.histories["abc"] = item
			cfg := testConfig()
			cfg.EnabledTag = false
			cfg.EnabledMediaTag = true
			cfg.EnabledMediaRecognize = false
			cfg.EnabledCategory = false
			p := newTestPlugin(host, cfg)
			if err := p.runComplementedHistory(context.Background()); err != nil {
				t.Fatalf("runComplementedHistory 失败: %v", err)
			}
			reqs := setTagRequests(host)
			if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{tc.wantTag}) {
				t.Fatalf("回退标题清洗结果错误: want=%q got=%+v", tc.wantTag, reqs)
			}
		})
	}
}

func unusedTagFixture(n int) (*fakeHost, *Plugin, *downloaderService) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, []string{}, "", "")),
	}
	tags := make([]string, 0, n)
	for i := 0; i < n; i++ {
		tags = append(tags, "unused-tag-"+strconv.Itoa(i))
	}
	host.tagLists["qb"] = tags
	p := newTestPlugin(host, testConfig())
	svc := &downloaderService{Name: "qb", Type: "qbittorrent", Snapshot: host.downloaders[0]}
	return host, p, svc
}

func TestDelUnusedTagsChunksOverHostDeleteLimit(t *testing.T) {
	host, p, svc := unusedTagFixture(501)
	p.delUnusedTags(context.Background(), host, svc)
	if len(host.deleteTags) != 2 {
		t.Fatalf("501 个未使用标签应按 ≤500 拆成两批，got=%d", len(host.deleteTags))
	}
	if !reflect.DeepEqual(host.deleteTags[0].Tags, unusedTagFixtureTags(0, 500)) ||
		!reflect.DeepEqual(host.deleteTags[1].Tags, unusedTagFixtureTags(500, 501)) {
		t.Fatalf("分块标签顺序/边界错误: batch0=%d batch1=%d", len(host.deleteTags[0].Tags), len(host.deleteTags[1].Tags))
	}
	for _, req := range host.deleteTags {
		if req.Downloader != "qb" || !req.UnusedOnly {
			t.Fatalf("分块请求应保持 Downloader 与 UnusedOnly=true: %+v", req)
		}
	}
}

func unusedTagFixtureTags(start, end int) []string {
	out := make([]string, 0, end-start)
	for i := start; i < end; i++ {
		out = append(out, "unused-tag-"+strconv.Itoa(i))
	}
	return out
}

func TestDelUnusedTagsContinuesAfterBatchError(t *testing.T) {
	host, p, svc := unusedTagFixture(501)
	host.deleteTagsHook = func(req pluginsdk.DeleteDownloaderTagsRequest, call int) (*pluginsdk.DeleteDownloaderTagsResponse, error) {
		if call == 1 {
			return nil, errors.New("first batch failed")
		}
		return &pluginsdk.DeleteDownloaderTagsResponse{Success: true, Downloader: req.Downloader, Deleted: append([]string{}, req.Tags...)}, nil
	}
	p.delUnusedTags(context.Background(), host, svc)
	if len(host.deleteTags) != 2 {
		t.Fatalf("首块失败后仍应继续后续块，calls=%d", len(host.deleteTags))
	}
	if len(host.deleteTags[1].Tags) != 1 || host.deleteTags[1].Tags[0] != "unused-tag-500" {
		t.Fatalf("第二块应继续删除剩余 1 个标签，got=%+v", host.deleteTags[1].Tags)
	}
}

func TestDelUnusedTagsRecordsSkippedAndContinues(t *testing.T) {
	host, p, svc := unusedTagFixture(501)
	host.deleteTagsHook = func(req pluginsdk.DeleteDownloaderTagsRequest, call int) (*pluginsdk.DeleteDownloaderTagsResponse, error) {
		if call == 1 {
			last := req.Tags[len(req.Tags)-1]
			return &pluginsdk.DeleteDownloaderTagsResponse{
				Success:    true,
				Downloader: req.Downloader,
				Deleted:    append([]string{}, req.Tags[:len(req.Tags)-1]...),
				Skipped:    []string{last},
			}, nil
		}
		return &pluginsdk.DeleteDownloaderTagsResponse{Success: true, Downloader: req.Downloader, Deleted: append([]string{}, req.Tags...)}, nil
	}
	p.delUnusedTags(context.Background(), host, svc)
	if len(host.deleteTags) != 2 {
		t.Fatalf("首块记录 Skipped 后仍应继续后续块，calls=%d", len(host.deleteTags))
	}
	if len(host.deleteTags[1].Tags) != 1 || host.deleteTags[1].Tags[0] != "unused-tag-500" {
		t.Fatalf("Skipped 不应阻止后续块，got=%+v", host.deleteTags[1].Tags)
	}
}

func titleCacheInitConfig() map[string]any {
	return map[string]any{
		"enabled":              false,
		"interval":             "禁用",
		"enabled_tag":          false,
		"tracker_mappings_str": trackerMappingsDefault,
	}
}

func TestInitKeepsLoadedTitleCacheInMemory(t *testing.T) {
	host := newFakeHost()
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		return &pluginsdk.MediaRecognizeResponse{Recognized: true, Title: "新剧名", TMDBID: 123}, nil
	}
	key := mediaTitleCacheKey("Show", "2026", "未知")
	cacheRaw, err := json.Marshal(map[string]any{
		key: map[string]any{"title": "旧缓存", "names": []any{"旧缓存"}},
	})
	if err != nil {
		t.Fatalf("构造缓存失败: %v", err)
	}
	host.kv[mediaTitleCacheKVKey] = cacheRaw
	p := NewPlugin()
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: titleCacheInitConfig()}); err != nil {
		t.Fatalf("Init 失败: %v", err)
	}
	title, err := p.recognizeMediaTitle(context.Background(), p.currentConfig(), "Show.2026.1080p", nil)
	if err != nil || title != "旧缓存" {
		t.Fatalf("首次应读取 KV 旧缓存，title=%q err=%v", title, err)
	}
	if len(host.recognizeCalls) != 0 {
		t.Fatalf("缓存命中时不应调用识别接口，calls=%d", len(host.recognizeCalls))
	}

	// 状态 KV 每进程首载后内存为准：外部清空 KV 后同一实例重新 Init 不重置内存缓存、不重读 KV。
	host.mu.Lock()
	delete(host.kv, mediaTitleCacheKVKey)
	host.mu.Unlock()
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: titleCacheInitConfig()}); err != nil {
		t.Fatalf("第二次 Init 失败: %v", err)
	}
	title, err = p.recognizeMediaTitle(context.Background(), p.currentConfig(), "Show.2026.1080p", nil)
	if err != nil || title != "旧缓存" {
		t.Fatalf("同进程重 Init 后应沿用内存缓存，title=%q err=%v", title, err)
	}
	if len(host.recognizeCalls) != 0 {
		t.Fatalf("内存缓存命中时不应重新识别，calls=%d", len(host.recognizeCalls))
	}

	// 新进程实例首次识别时从 KV 加载：KV 已清空则重新识别一次。
	p2 := NewPlugin()
	if _, err := p2.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: titleCacheInitConfig()}); err != nil {
		t.Fatalf("新实例 Init 失败: %v", err)
	}
	title, err = p2.recognizeMediaTitle(context.Background(), p2.currentConfig(), "Show.2026.1080p", nil)
	if err != nil || title != "新剧名" {
		t.Fatalf("新进程首载应按当前 KV 识别，title=%q err=%v", title, err)
	}
	if len(host.recognizeCalls) != 1 {
		t.Fatalf("新进程 KV 未命中应识别一次，calls=%d", len(host.recognizeCalls))
	}
}

func TestInitTitleCacheResetPreservesKVReadFailureProtection(t *testing.T) {
	host := newFakeHost()
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		return &pluginsdk.MediaRecognizeResponse{Recognized: true, Title: "新剧名", TMDBID: 123}, nil
	}
	host.kvGetErr = errors.New("kv read failed")
	p := NewPlugin()
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: titleCacheInitConfig()}); err != nil {
		t.Fatalf("Init 失败: %v", err)
	}
	if _, err := p.recognizeMediaTitle(context.Background(), p.currentConfig(), "Show.2026.1080p", nil); err == nil {
		t.Fatal("KV 读取失败时应返回错误并跳过该种子")
	}
	if host.kvSets != 0 {
		t.Fatalf("KV 读取失败时不得写回空缓存，kvSets=%d", host.kvSets)
	}
	host.mu.Lock()
	host.kvGetErr = nil
	host.mu.Unlock()
	title, err := p.recognizeMediaTitle(context.Background(), p.currentConfig(), "Show.2026.1080p", nil)
	if err != nil || title != "新剧名" {
		t.Fatalf("KV 恢复后应重新加载并识别，title=%q err=%v", title, err)
	}
	if host.kvSets != 1 {
		t.Fatalf("恢复后识别成功应写回缓存一次，kvSets=%d", host.kvSets)
	}
}

// 保证 strings 包在测试文件被使用（缓存键断言）。
var _ = strings.Contains
