package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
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
	host.histories["abc"] = historyItem("站点", "电视剧", "示例剧", 123)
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
		genres   []int
		want     string
		wantTMDB bool
	}{
		{name: "电影", mtype: "电影", tmdbID: 11, genres: []int{16}, want: "电影", wantTMDB: false},
		{name: "剧集普通题材", mtype: "电视剧", tmdbID: 12, genres: []int{18}, want: "电视", wantTMDB: true},
		{name: "剧集动画题材", mtype: "电视剧", tmdbID: 13, genres: []int{16}, want: "动漫", wantTMDB: true},
		{name: "非 TMDB 剧集不查 TMDB", mtype: "电视剧", tmdbID: 0, genres: nil, want: "电视", wantTMDB: false},
		{name: "未知类型按电视", mtype: "未知", tmdbID: 0, genres: nil, want: "电视", wantTMDB: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := newFakeHost()
			host.sites = siteSummaries("站点")
			host.histories["abc"] = historyItem("站点", tc.mtype, "示例剧", tc.tmdbID)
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

func TestHistoryScanRecognitionEmptyResultNotCachedAndRetried(t *testing.T) {
	host := newFakeHost()
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		return &pluginsdk.MediaRecognizeResponse{}, nil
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
		t.Fatalf("识别为空不应写标签: %+v", reqs)
	}
	if host.kvSets != 0 {
		t.Fatalf("无身份/空结果不应写缓存（宿主缺 recognized 信号前不恢复空结果负缓存），kvSets=%d", host.kvSets)
	}
	host.mu.Lock()
	_, cacheExists := host.kv[mediaTitleCacheKVKey]
	host.mu.Unlock()
	if cacheExists {
		t.Fatalf("识别为空时不应在 KV 写入任何缓存")
	}
	// 第二次运行应重试识别。
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("第二次 runComplementedHistory 失败: %v", err)
	}
	if len(host.recognizeCalls) != 2 {
		t.Errorf("未识别结果不缓存，第二次扫描应重试识别，calls=%d", len(host.recognizeCalls))
	}
}

func TestHistoryScanRecognitionUsesCachedTitleWithoutAPICall(t *testing.T) {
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

func TestHistoryScanRecognitionIgnoresLegacyEmptyCacheEntry(t *testing.T) {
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
		return &pluginsdk.MediaRecognizeResponse{Title: "小气鬼", TMDBID: 123}, nil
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
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if len(host.recognizeCalls) != 1 {
		t.Fatalf("旧版 {} 空缓存条目应被忽略并重新识别，calls=%d", len(host.recognizeCalls))
	}
	reqs := setTagRequests(host)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"小气鬼"}) {
		t.Fatalf("重新识别成功应写入标题标签: %+v", reqs)
	}
	cache := decodeCache(t, host)
	entry, ok := cache[key]
	if !ok {
		t.Fatalf("成功后应写回有效缓存条目: %v", mapKeys(cache))
	}
	if m, ok := entry.(map[string]any); !ok || m["title"] != "小气鬼" {
		t.Errorf("旧空条目应被有效条目替换: %#v", entry)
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

func TestHistoryScanRecognitionParseOnlyResponseIsNotRecognized(t *testing.T) {
	host := newFakeHost()
	// 模拟目标宿主：元数据识别未命中/失败时仍返回本地解析标题（TMDBID=0、无身份/元数据字段）。
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		return &pluginsdk.MediaRecognizeResponse{
			Title:    "不存在的剧",
			EnTitle:  "Missing Show",
			Type:     "电视剧",
			Year:     "2026",
			TMDBID:   0,
			GenreIDs: nil,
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

	// 直接调用：仅本地解析结果必须返回空标题（不返回本地解析标题）。
	title, err := p.recognizeMediaTitle(context.Background(), cfg, "不存在的剧.S01E01.1080p.WEB-DL", nil)
	if err != nil {
		t.Fatalf("仅解析响应不应返回错误（按未识别处理）: %v", err)
	}
	if title != "" {
		t.Fatalf("仅本地解析结果不能视为识别成功，got title=%q", title)
	}
	if host.kvSets != 0 {
		t.Fatalf("仅解析响应不应写正/负缓存，kvSets=%d", host.kvSets)
	}
	host.mu.Lock()
	_, cacheExists := host.kv[mediaTitleCacheKVKey]
	host.mu.Unlock()
	if cacheExists {
		t.Fatalf("仅解析响应不应在 KV 写入缓存")
	}

	// 历史扫描：不打剧名标签（站点标签已存在，不重复写），且下一次扫描仍会重试识别。
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("仅解析响应不应打剧名标签: %+v", reqs)
	}
	if len(host.recognizeCalls) != 2 {
		t.Errorf("仅解析响应不缓存，第二次应重试识别，calls=%d", len(host.recognizeCalls))
	}
}

func TestHistoryScanRecognitionMetadataWithoutTMDBIDStillCaches(t *testing.T) {
	host := newFakeHost()
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		// 无 TMDBID，但带真实元数据（Overview/Genres）→ 视为识别成功。
		return &pluginsdk.MediaRecognizeResponse{
			Title:    "元数据剧",
			Type:     "电视剧",
			Overview: "剧情简介",
			Genres:   []string{"Drama"},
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
		return &pluginsdk.MediaRecognizeResponse{Title: "B", TMDBID: 999}, nil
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

func TestHistoryScanRecognitionReusesExistingAliasTag(t *testing.T) {
	host := newFakeHost()
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		return &pluginsdk.MediaRecognizeResponse{
			Title:   "外语标题",
			EnTitle: "既有剧名",
			TMDBID:  100,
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
		return &pluginsdk.MediaRecognizeResponse{Title: "新剧名", OriginalTitle: "别名", TMDBID: 100}, nil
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
		return &pluginsdk.MediaRecognizeResponse{Title: "剧名", TMDBID: 100}, nil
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

func TestHistoryScanCleanupUnusedTagsAfterScanWhenSupported(t *testing.T) {
	host := newFakeCleanerHost()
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
	host.cleanerMu.Lock()
	deleted := append([][]string{}, host.deleted["qb"]...)
	host.cleanerMu.Unlock()
	if len(deleted) != 1 || !reflect.DeepEqual(deleted[0], []string{"unused", "another-unused"}) {
		t.Fatalf("扫描结束后应清理未使用标签，got=%v", deleted)
	}
}

func TestHistoryScanCleanupRefreshesTorrentsAfterTagging(t *testing.T) {
	host := newFakeCleanerHost()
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
	reqs := setTagRequests(host.fakeHost)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"历史剧名"}) {
		t.Fatalf("应写入历史剧名标签，got=%+v", reqs)
	}
	host.cleanerMu.Lock()
	deleted := append([][]string{}, host.deleted["qb"]...)
	host.cleanerMu.Unlock()
	if len(deleted) != 1 || !reflect.DeepEqual(deleted[0], []string{"unused"}) {
		t.Fatalf("清理前应刷新快照，不能把本轮刚写入的“历史剧名”误判为未使用: deleted=%v", deleted)
	}
}

func TestTaskDelUnusedTagsUsesSnapshotDiffBaseline(t *testing.T) {
	host := newFakeCleanerHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent",
			torrentRow("h1", "A", 100, 1, []string{"站点"}, "", ""),
			torrentRow("h2", "B", 100, 2, []string{"站点"}, "", ""),
		),
	}
	host.tagLists["qb"] = []string{"站点", "unused"}
	cfg := testConfig()
	cfg.EnabledDelTags = true
	p := newTestPlugin(host, cfg)

	// 首次仅建立基线（等价上游 rid=0 初始化），不清理。
	p.taskDelUnusedTags(context.Background())
	host.cleanerMu.Lock()
	listCallsAfterFirst := host.listCalls
	deletedAfterFirst := len(host.deleted["qb"])
	host.cleanerMu.Unlock()
	if listCallsAfterFirst != 0 || deletedAfterFirst != 0 {
		t.Fatalf("首次运行只应建立基线，listCalls=%d deleted=%d", listCallsAfterFirst, deletedAfterFirst)
	}

	// 第二个种子被删除后应触发清理。
	host.mu.Lock()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("h1", "A", 100, 1, []string{"站点"}, "", "")),
	}
	host.mu.Unlock()
	p.taskDelUnusedTags(context.Background())
	host.cleanerMu.Lock()
	deleted := append([][]string{}, host.deleted["qb"]...)
	host.cleanerMu.Unlock()
	if len(deleted) != 1 || !reflect.DeepEqual(deleted[0], []string{"unused"}) {
		t.Fatalf("检测到种子被删除后应清理未使用标签，got=%v", deleted)
	}
}

func TestTaskDelUnusedTagsDegradesWhenHostLacksTagInventory(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("h1", "A", 100, 1, []string{"站点"}, "", "")),
	}
	cfg := testConfig()
	cfg.EnabledDelTags = true
	p := newTestPlugin(host, cfg)
	// 当前宿主（无 tagDefinitionHost 扩展）下不得伪造成功，也不得发出任何标签写请求。
	p.taskDelUnusedTags(context.Background())
	p.delUnusedTags(context.Background(), host, &downloaderService{Name: "qb", Type: "qbittorrent", Snapshot: host.downloaders[0]})
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("宿主无标签清册能力时不应发出 SetTorrentTags 请求: %+v", reqs)
	}
	if host.kvSets != 0 {
		t.Errorf("降级路径不应写 KV: %d", host.kvSets)
	}
}

func mapKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestHistoryViewFromRecordInfersTMDBIdentity(t *testing.T) {
	withID := historyViewFromRecord(historyRecord{TorrentSite: "站点", Type: "电视剧", Title: "剧", TMDBID: 123})
	if withID.MediaSource != mediaSourceTMDB || withID.MediaID != "123" || withID.TMDBID != 123 {
		t.Errorf("tmdbid>0 应推断 TMDB 身份: %+v", withID)
	}
	withoutID := historyViewFromRecord(historyRecord{TorrentSite: "站点", Type: "电视剧", Title: "剧", TMDBID: 0})
	if withoutID.MediaSource != "" || withoutID.MediaID != "" {
		t.Errorf("tmdbid=0 应保持媒体身份为空: %+v", withoutID)
	}
}

func TestHistoryScanRecognitionWithPrefixReusesPrefixedAlias(t *testing.T) {
	host := newFakeHost()
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		return &pluginsdk.MediaRecognizeResponse{Title: "外语标题", EnTitle: "既有剧名", TMDBID: 100}, nil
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
		t.Fatalf("未来宿主提供 trackers 数组时应遍历全部 tracker 命中第二个: %+v", reqs)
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

// 保证 strings 包在测试文件被使用（缓存键断言）。
var _ = strings.Contains
