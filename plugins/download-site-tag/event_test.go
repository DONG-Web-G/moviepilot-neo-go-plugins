package main

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func eventConfig() Config {
	cfg := testConfig()
	cfg.Enabled = true
	cfg.EnabledTag = true
	cfg.EnabledMediaTag = true
	cfg.EnabledCategory = true
	return cfg
}

func TestHandleDownloadAddedUsesEventSiteAndMediaContext(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, []string{"旧标签"}, "", "")),
	}
	p := newTestPlugin(host, eventConfig())
	payload := map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
		"site_name":     "站点",
		"title":         "示例剧",
		"type":          "电视剧",
		"genre_ids":     []any{float64(16)},
		"tmdbid":        float64(123),
	}
	p.handleDownloadAdded(context.Background(), payload)
	reqs := setTagRequests(host)
	if len(reqs) != 2 {
		t.Fatalf("应写标签与分类，got %d: %+v", len(reqs), reqs)
	}
	if reqs[0].Mode != pluginsdk.TorrentTagModeAppend || !reflect.DeepEqual(reqs[0].Tags, []string{"站点", "示例剧"}) {
		t.Errorf("事件标签错误: %+v", reqs[0])
	}
	if reqs[1].Mode != "" || reqs[1].Category == nil || *reqs[1].Category != "动漫" {
		t.Errorf("事件分类错误（应使用事件 genre_ids=16）: %+v", reqs[1])
	}
	if len(host.tmdbCalls) != 0 {
		t.Errorf("事件已带 genre_ids 时不应再查询 TMDB: %v", host.tmdbCalls)
	}
}

func TestHandleDownloadAddedFallsBackToHistoryForSiteTypeTMDB(t *testing.T) {
	host := newFakeHost()
	host.histories["abc"] = historyItem("站点", "电视剧", "历史剧名", 123)
	host.tmdb[123] = pluginsdk.TMDBMetadataResponse{MediaType: "tv", TMDBID: 123, GenreIDs: []int{16}}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "")),
	}
	p := newTestPlugin(host, eventConfig())
	// 当前宿主 DTO 只有 download_hash/downloader/title（无 site_name/type/genre_ids）。
	payload := map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
		"title":         "示例剧",
	}
	p.handleDownloadAdded(context.Background(), payload)
	reqs := setTagRequests(host)
	if len(reqs) != 2 {
		t.Fatalf("应写标签与分类，got %d: %+v", len(reqs), reqs)
	}
	if !reflect.DeepEqual(reqs[0].Tags, []string{"站点", "示例剧"}) {
		t.Errorf("站点应回查下载历史，剧名用事件 title: %+v", reqs[0])
	}
	if reqs[1].Category == nil || *reqs[1].Category != "动漫" {
		t.Errorf("类型/题材应按历史 tmdbid 查询 TMDB 得到动漫: %+v", reqs[1])
	}
	if !reflect.DeepEqual(host.tmdbCalls, []int{123}) {
		t.Errorf("应查询历史 tmdbid=123 的题材: %v", host.tmdbCalls)
	}
}

func TestHandleDownloadAddedTrackerFallbackForSite(t *testing.T) {
	host := newFakeHost()
	host.sites = []pluginsdk.SiteSummary{{Name: "Audiences", Domain: "audiences.me", Enabled: true}}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed.S01E01", 100, 1, nil, "", "https://tracker.cinefiles.info/announce")),
	}
	cfg := eventConfig()
	cfg.EnabledMediaTag = false
	cfg.EnabledCategory = false
	p := newTestPlugin(host, cfg)
	payload := map[string]any{
		"downloader":     "qb",
		"download_hash":  "abc",
		"season_episode": "S01E01",
	}
	p.handleDownloadAdded(context.Background(), payload)
	reqs := setTagRequests(host)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"Audiences"}) || reqs[0].Category != nil {
		t.Fatalf("无站点历史/事件字段时应按快照 tracker 映射补站点: %+v", reqs)
	}
}

func TestHandleDownloadAddedSkipsWhenDownloaderNotConfiguredOrMissing(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "")),
	}
	p := newTestPlugin(host, eventConfig())
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
		"site_name":     "站点",
		"title":         "示例剧",
		"type":          "电视剧",
	})
	// 未配置在 downloaders 中的下载器不应处理。
	cfg := eventConfig()
	cfg.Downloaders = []string{"other"}
	p.cfg = cfg
	resetSetTags(host)
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
		"site_name":     "站点",
		"title":         "示例剧",
		"type":          "电视剧",
	})
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("未监听的下载器不应打标签: %+v", reqs)
	}
	// 缺少下载器信息。
	p.cfg = eventConfig()
	p.handleDownloadAdded(context.Background(), map[string]any{
		"download_hash": "abc",
		"site_name":     "站点",
	})
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("缺少下载器信息不应打标签: %+v", reqs)
	}
}

func TestHandleDownloadAddedDisabledOrNoHashDoesNothing(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "")),
	}
	p := newTestPlugin(host, eventConfig())
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
		"site_name":     "站点",
		"title":         "示例剧",
		"type":          "电视剧",
	})
	if reqs := setTagRequests(host); len(reqs) == 0 {
		t.Fatal("前置条件：完整事件上下文应写标签")
	}
	resetSetTags(host)

	// 禁用。
	cfg := eventConfig()
	cfg.Enabled = false
	p.cfg = cfg
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
		"site_name":     "站点",
		"title":         "示例剧",
		"type":          "电视剧",
	})
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("禁用时不应处理事件: %+v", reqs)
	}

	// 无 hash。
	p.cfg = eventConfig()
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader": "qb",
		"site_name":  "站点",
		"title":      "示例剧",
		"type":       "电视剧",
	})
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("无 hash 时不应写入: %+v", reqs)
	}
}

func TestHandleDownloadAddedNonQBIgnoresCategory(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("tr", "transmission", torrentRow("abc", "Seed", 100, 1, []string{"旧标签"}, "", "")),
	}
	cfg := eventConfig()
	cfg.Downloaders = []string{"tr"}
	p := newTestPlugin(host, cfg)
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "tr",
		"download_hash": "abc",
		"site_name":     "站点",
		"title":         "示例剧",
		"type":          "电视剧",
		"genre_ids":     []any{float64(16)},
	})
	reqs := setTagRequests(host)
	if len(reqs) != 1 {
		t.Fatalf("TR 事件应只整体设置标签，got %d: %+v", len(reqs), reqs)
	}
	if reqs[0].Mode != pluginsdk.TorrentTagModeSet || reqs[0].Category != nil {
		t.Errorf("TR 不应设置分类: %+v", reqs[0])
	}
	want := []string{"旧标签", "站点", "示例剧"}
	if !reflect.DeepEqual(reqs[0].Tags, want) {
		t.Errorf("TR 标签并集错误: got=%v want=%v", reqs[0].Tags, want)
	}
}

func TestHandleDownloadAddedTMDBGenreFallback(t *testing.T) {
	host := newFakeHost()
	host.tmdb[123] = pluginsdk.TMDBMetadataResponse{MediaType: "tv", TMDBID: 123, GenreIDs: []int{16}}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "")),
	}
	cfg := eventConfig()
	cfg.EnabledTag = false
	cfg.EnabledMediaTag = false
	p := newTestPlugin(host, cfg)
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
		"type":          "电视剧",
		"tmdbid":        float64(123),
	})
	reqs := setTagRequests(host)
	if len(reqs) != 1 || reqs[0].Category == nil || *reqs[0].Category != "动漫" {
		t.Fatalf("事件无 genre_ids 时应按 tmdbid 查 TMDB 得到动漫: %+v", reqs)
	}
	if !reflect.DeepEqual(host.tmdbCalls, []int{123}) {
		t.Errorf("应查询 tmdbid=123: %v", host.tmdbCalls)
	}
}

func TestHandleDownloadAddedRecognizeGenreFallback(t *testing.T) {
	host := newFakeHost()
	host.recognizeHook = func(req pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		if req.Title != "某剧" || req.MediaType != "电视剧" {
			t.Errorf("题材识别兜底请求错误: %+v", req)
		}
		return &pluginsdk.MediaRecognizeResponse{Title: "某剧", Type: "电视剧", GenreIDs: []int{16}}, nil
	}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "")),
	}
	cfg := eventConfig()
	cfg.EnabledTag = false
	p := newTestPlugin(host, cfg)
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
		"title":         "某剧",
		"type":          "电视剧",
	})
	reqs := setTagRequests(host)
	if len(reqs) != 2 {
		t.Fatalf("应写剧名标签与分类，got %d: %+v", len(reqs), reqs)
	}
	if reqs[1].Category == nil || *reqs[1].Category != "动漫" {
		t.Errorf("无 tmdbid 时应通过识别补 genre_ids 得到动漫: %+v", reqs[1])
	}
	if len(host.recognizeCalls) != 1 {
		t.Errorf("识别兜底应调用一次，got %d", len(host.recognizeCalls))
	}
}

func TestHandleDownloadAddedHonorsExplicitNonTMDBSource(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "")),
	}
	cfg := eventConfig()
	cfg.EnabledTag = false
	cfg.EnabledMediaTag = false
	p := newTestPlugin(host, cfg)
	// 显式 media_source=douban 且带辅助 tmdbid：上游非 TMDB 主身份不查 TMDB，应回退“电视”。
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
		"type":          "电视剧",
		"tmdbid":        float64(123),
		"media_source":  "douban",
	})
	reqs := setTagRequests(host)
	if len(reqs) != 1 || reqs[0].Category == nil || *reqs[0].Category != "电视" {
		t.Fatalf("显式非 TMDB 来源不应查询 TMDB 分类: %+v", reqs)
	}
	if len(host.tmdbCalls) != 0 {
		t.Errorf("显式非 TMDB 来源不应调用 GetTMDBMetadata: %v", host.tmdbCalls)
	}
}

func TestOnEventAsyncDispatchAndTypeFilter(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "")),
	}
	cfg := eventConfig()
	cfg.EnabledMediaTag = false
	cfg.EnabledCategory = false
	p := newTestPlugin(host, cfg)
	defer func() { _ = p.Stop(context.Background()) }()

	// 非 download.added 事件忽略。
	if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{
		Type:    "transfer.complete",
		Payload: map[string]any{"downloader": "qb", "download_hash": "abc", "site_name": "站点"},
	}); err != nil {
		t.Fatalf("非订阅事件不应报错: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("非 download.added 事件不应触发处理: %+v", reqs)
	}

	if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{
		Type: pluginsdk.EventDownloadAdded,
		Payload: map[string]any{
			"downloader":    "qb",
			"download_hash": "abc",
			"site_name":     "站点",
		},
	}); err != nil {
		t.Fatalf("OnEvent 应立即返回 nil: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if reqs := setTagRequests(host); len(reqs) > 0 {
			if !reflect.DeepEqual(reqs[0].Tags, []string{"站点"}) {
				t.Fatalf("异步事件标签错误: %+v", reqs[0])
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("OnEvent 异步处理未在 2 秒内写入标签")
}

func TestOnEventDisabledDoesNotDispatch(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "")),
	}
	cfg := eventConfig()
	cfg.Enabled = false
	p := newTestPlugin(host, cfg)
	if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{
		Type:    pluginsdk.EventDownloadAdded,
		Payload: map[string]any{"downloader": "qb", "download_hash": "abc", "site_name": "站点"},
	}); err != nil {
		t.Fatalf("禁用时 OnEvent 不应报错: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("禁用时不应处理事件: %+v", reqs)
	}
}
