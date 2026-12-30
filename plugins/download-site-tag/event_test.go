package main

import (
	"context"
	"errors"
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
	// 历史仅提供 media_source/media_id（tmdbid=0），事件路径应从 TMDB 身份补 tmdbID 再查题材。
	host.histories["abc"] = historyItemWithIdentity("站点", "电视剧", "历史剧名", 0, "tmdb", "123")
	host.tmdb[123] = pluginsdk.TMDBMetadataResponse{MediaType: "tv", TMDBID: 123, GenreIDs: []int{16}}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "")),
	}
	p := newTestPlugin(host, eventConfig())
	// payload 仅含 download_hash/downloader/title，其余字段缺失时回退历史。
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
		t.Errorf("类型/题材应按历史 TMDB 身份查询 TMDB 得到动漫: %+v", reqs[1])
	}
	if !reflect.DeepEqual(host.tmdbCalls, []int{123}) {
		t.Errorf("应查询历史媒体身份 tmdb:123 的题材: %v", host.tmdbCalls)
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
		return &pluginsdk.MediaRecognizeResponse{Recognized: true, Title: "某剧", Type: "电视剧", GenreIDs: []int{16}}, nil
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
	// tmdbid 作为辅助身份补题材；TMDB 返回的标题不得覆盖事件显式给出的站点/标题标签。
	host.tmdb[123] = pluginsdk.TMDBMetadataResponse{MediaType: "tv", TMDBID: 123, Title: "TMDB剧名", GenreIDs: []int{16}}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "")),
	}
	cfg := eventConfig()
	cfg.EnabledTag = true
	cfg.EnabledMediaTag = true
	p := newTestPlugin(host, cfg)
	// 显式 media_source=douban 且带辅助 tmdbid：仍可用 tmdbid 查 TMDB 题材（补上游事件上下文缺失的 genre_ids），
	// 但站点/标题必须保持事件/显式来源，不被 TMDB 结果覆盖。
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
		"site_name":     "豆瓣站点",
		"title":         "豆瓣剧名",
		"type":          "电视剧",
		"tmdbid":        float64(123),
		"media_source":  "douban",
		"media_id":      "789",
	})
	reqs := setTagRequests(host)
	if len(reqs) != 2 {
		t.Fatalf("应写标签与分类，got %d: %+v", len(reqs), reqs)
	}
	if reqs[0].Mode != pluginsdk.TorrentTagModeAppend || !reflect.DeepEqual(reqs[0].Tags, []string{"豆瓣站点", "豆瓣剧名"}) {
		t.Errorf("显式来源的站点/标题标签不应被 TMDB 结果覆盖: %+v", reqs[0])
	}
	if reqs[1].Category == nil || *reqs[1].Category != "动漫" {
		t.Fatalf("辅助 tmdbid 应能补题材得到动漫分类: %+v", reqs[1])
	}
	if !reflect.DeepEqual(host.tmdbCalls, []int{123}) {
		t.Errorf("应使用辅助 tmdbid 查询一次 TMDB 题材: %v", host.tmdbCalls)
	}
}

func TestHandleDownloadAddedTransmissionRefreshesTagsBeforeWrite(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("tr", "transmission", torrentRow("abc", "Seed", 100, 1, []string{"A"}, "", "")),
	}
	// 事件开始后的快照仍是 ["A"]；写入前 setTorrentInfo 按 hash 重查时应看到其它插件新增的 "B"。
	host.listDownloadersHook = func(call int, snapshots []pluginsdk.DownloaderSnapshot) ([]pluginsdk.DownloaderSnapshot, error) {
		if call >= 2 && len(snapshots) > 0 && len(snapshots[0].Torrents) > 0 {
			snapshots[0].Torrents[0]["tags"] = []string{"A", "B"}
		}
		return snapshots, nil
	}
	cfg := eventConfig()
	cfg.Downloaders = []string{"tr"}
	cfg.EnabledCategory = false
	cfg.EnabledMediaTag = false
	p := newTestPlugin(host, cfg)
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "tr",
		"download_hash": "abc",
		"site_name":     "站点",
		"title":         "示例剧",
		"type":          "电视剧",
	})
	reqs := setTagRequests(host)
	if len(reqs) != 1 {
		t.Fatalf("TR 事件应整体写回一次标签，got %d: %+v", len(reqs), reqs)
	}
	if reqs[0].Mode != pluginsdk.TorrentTagModeSet {
		t.Fatalf("TR 应使用 mode=set: %+v", reqs[0])
	}
	want := []string{"A", "B", "站点"}
	if !reflect.DeepEqual(reqs[0].Tags, want) {
		t.Fatalf("写入前应按 hash 重查并保留事件期间新增标签 B:\n got=%v\nwant=%v", reqs[0].Tags, want)
	}
	if host.listDownloadersCalls < 2 {
		t.Errorf("应至少重查一次下载器快照，calls=%d", host.listDownloadersCalls)
	}
}

func TestHandleDownloadAddedExplicitEmptyGenreIDsWritesTV(t *testing.T) {
	host := newFakeHost()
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
		"genre_ids":     []any{},
	})
	reqs := setTagRequests(host)
	if len(reqs) != 1 || reqs[0].Category == nil || *reqs[0].Category != "电视" {
		t.Fatalf("payload 显式空 genre_ids 应视为已知（空→电视）: %+v", reqs)
	}
	if len(host.tmdbCalls) != 0 || len(host.recognizeCalls) != 0 {
		t.Errorf("显式 genre_ids 时不应再查 TMDB/识别: tmdb=%v recognize=%d", host.tmdbCalls, len(host.recognizeCalls))
	}
}

func TestHandleDownloadAddedSkipsCategoryWhenGenreUnavailableThenHistorySetsAnime(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "")),
	}
	host.tmdbErr = errors.New("tmdb down")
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
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("事件题材查询失败时不应写入分类（避免锁定成电视）: %+v", reqs)
	}
	if host.tmdbAttempts != 1 {
		t.Errorf("应尝试查询一次 TMDB 题材，attempts=%d", host.tmdbAttempts)
	}

	// TMDB 恢复并提供动漫题材；历史扫描应能把空分类补成动漫。
	host.tmdbErr = nil
	host.tmdb[123] = pluginsdk.TMDBMetadataResponse{MediaType: "tv", TMDBID: 123, GenreIDs: []int{16}}
	host.histories["abc"] = historyItemWithIdentity("站点", "电视剧", "示例剧", 123, "tmdb", "123")
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("历史扫描失败: %v", err)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 1 || reqs[0].Category == nil || *reqs[0].Category != "动漫" {
		t.Fatalf("历史扫描应修正分类为动漫: %+v", reqs)
	}
	if !reflect.DeepEqual(host.tmdbCalls, []int{123}) {
		t.Errorf("历史扫描应查询 tmdbid=123: %v", host.tmdbCalls)
	}
}

func TestHandleDownloadAddedRecognizeNoMatchDoesNotLockCategory(t *testing.T) {
	host := newFakeHost()
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		// 确认无匹配（Recognized=false、Degraded=false）：即使回显本地解析标题也不能作为分类依据。
		return &pluginsdk.MediaRecognizeResponse{Title: "某剧", Type: "电视剧", GenreIDs: nil}, nil
	}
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
		"title":         "某剧",
		"type":          "电视剧",
	})
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("识别兜底仅返回本地解析结果时不应写入分类: %+v", reqs)
	}
	if len(host.recognizeCalls) != 1 {
		t.Errorf("无 tmdbid 时应调用一次识别兜底，calls=%d", len(host.recognizeCalls))
	}
	if len(host.tmdbCalls) != 0 {
		t.Errorf("无 tmdbid 时不应查询 TMDB: %v", host.tmdbCalls)
	}
}

func TestHandleDownloadAddedRecognizeDegradedDoesNotLockCategory(t *testing.T) {
	host := newFakeHost()
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		// 元数据瞬时异常（Degraded=true）：即使响应里带了题材也不得据此写分类。
		return &pluginsdk.MediaRecognizeResponse{
			Recognized: false,
			Degraded:   true,
			ErrorCode:  pluginsdk.MediaRecognizeErrUpstreamError,
			Title:      "某剧",
			Type:       "电视剧",
			GenreIDs:   []int{16},
		}, nil
	}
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
		"title":         "某剧",
		"type":          "电视剧",
	})
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("识别降级时不应写入分类: %+v", reqs)
	}
	if len(host.recognizeCalls) != 1 {
		t.Errorf("应调用一次识别兜底，calls=%d", len(host.recognizeCalls))
	}
}

func TestHandleDownloadAddedRecognizedWithoutGenreSkipsCategory(t *testing.T) {
	host := newFakeHost()
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		// 识别成功但未返回题材：不能用空题材写“电视”锁死分类。
		return &pluginsdk.MediaRecognizeResponse{Recognized: true, Title: "某剧", Type: "电视剧", GenreIDs: nil}, nil
	}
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
		"title":         "某剧",
		"type":          "电视剧",
	})
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("识别成功但无题材时应跳过分类等待历史补全: %+v", reqs)
	}
	if len(host.recognizeCalls) != 1 {
		t.Errorf("应调用一次识别兜底，calls=%d", len(host.recognizeCalls))
	}
}

func TestHandleDownloadAddedUsesNewHostContextFieldsDirectly(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "")),
	}
	// 冲突的历史数据用于验证 payload 优先级：字段齐全时直接使用事件上下文，不回查/不被覆盖。
	host.histories["abc"] = historyItemWithIdentity("历史站点", "电影", "历史剧名", 999, "tmdb", "999")
	host.tmdb[999] = pluginsdk.TMDBMetadataResponse{MediaType: "tv", TMDBID: 999, Title: "TMDB剧名", GenreIDs: []int{18}}
	p := newTestPlugin(host, eventConfig())
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
		"site_name":     "事件站点",
		"title":         "事件剧名",
		"media_type":    "电视剧",
		"genre_ids":     []any{float64(16)},
		"media_source":  "tmdb",
		"media_id":      "456",
	})
	reqs := setTagRequests(host)
	if len(reqs) != 2 {
		t.Fatalf("应写标签与分类，got %d: %+v", len(reqs), reqs)
	}
	if reqs[0].Mode != pluginsdk.TorrentTagModeAppend || !reflect.DeepEqual(reqs[0].Tags, []string{"事件站点", "事件剧名"}) {
		t.Errorf("应直接使用 payload 的 site_name/title: %+v", reqs[0])
	}
	if reqs[1].Category == nil || *reqs[1].Category != "动漫" {
		t.Errorf("应使用 payload 显式 genre_ids=16 得到动漫: %+v", reqs[1])
	}
	if len(host.tmdbCalls) != 0 || len(host.recognizeCalls) != 0 {
		t.Errorf("字段齐全时不应再 TMDB/识别兜底: tmdb=%v recognize=%d", host.tmdbCalls, len(host.recognizeCalls))
	}
	if host.contextCalls != 0 {
		t.Errorf("字段齐全时不应回查下载上下文，contextCalls=%d", host.contextCalls)
	}
}

func TestHandleDownloadAddedTMDBIdentityMediaIDFillsTMDBID(t *testing.T) {
	for _, source := range []string{"tmdb", "themoviedb"} {
		t.Run(source, func(t *testing.T) {
			host := newFakeHost()
			host.tmdb[777] = pluginsdk.TMDBMetadataResponse{MediaType: "tv", TMDBID: 777, GenreIDs: []int{16}}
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
				"media_type":    "电视剧",
				"media_source":  source,
				"media_id":      "777",
			})
			reqs := setTagRequests(host)
			if len(reqs) != 1 || reqs[0].Category == nil || *reqs[0].Category != "动漫" {
				t.Fatalf("tmdbid 缺失时应用 TMDB 身份的数字 media_id 补 tmdbID 查题材: %+v", reqs)
			}
			if !reflect.DeepEqual(host.tmdbCalls, []int{777}) {
				t.Errorf("应查询 tmdbid=777: %v", host.tmdbCalls)
			}
		})
	}
}

func TestHandleDownloadAddedContextTrackersFallbackForSite(t *testing.T) {
	host := newFakeHost()
	host.sites = []pluginsdk.SiteSummary{{Name: "Audiences", Domain: "audiences.me", Enabled: true}}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "")),
	}
	host.downloadContexts["abc"] = pluginsdk.DownloadContextResponse{
		Trackers: []string{"https://tracker.cinefiles.info/announce"},
	}
	cfg := eventConfig()
	cfg.EnabledMediaTag = false
	cfg.EnabledCategory = false
	p := newTestPlugin(host, cfg)
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
	})
	reqs := setTagRequests(host)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"Audiences"}) {
		t.Fatalf("快照无 trackers 时应尝试 GetDownloadContext 的 Trackers 兜底站点: %+v", reqs)
	}
	if host.contextCalls != 1 {
		t.Errorf("应调用一次 GetDownloadContext，calls=%d", host.contextCalls)
	}
}

func TestHandleDownloadAddedSnapshotTrackersArrayForRTorrent(t *testing.T) {
	host := newFakeHost()
	host.sites = []pluginsdk.SiteSummary{{Name: "Audiences", Domain: "audiences.me", Enabled: true}}
	row := map[string]any{
		"hash":     "abc",
		"name":     "Seed.2024",
		"size":     float64(100),
		"added_on": float64(1),
		"tags":     []string{},
		"trackers": []string{
			"https://tracker.unknown.example/announce",
			"https://tracker.cinefiles.info/announce",
		},
	}
	host.downloaders = []pluginsdk.DownloaderSnapshot{snapshot("rt", "rtorrent", row)}
	cfg := eventConfig()
	cfg.Downloaders = []string{"rt"}
	cfg.EnabledMediaTag = false
	cfg.EnabledCategory = false
	p := newTestPlugin(host, cfg)
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "rt",
		"download_hash": "abc",
	})
	reqs := setTagRequests(host)
	if len(reqs) != 1 || reqs[0].Mode != pluginsdk.TorrentTagModeSet || !reflect.DeepEqual(reqs[0].Tags, []string{"Audiences"}) {
		t.Fatalf("rTorrent 多 tracker 数组应遍历并命中第二个: %+v", reqs)
	}
}

func TestHandleDownloadAddedDependencyErrorsDoNotWriteWrongCategory(t *testing.T) {
	host := newFakeHost()
	host.sitesErr = errors.New("sites down")
	host.contextErr = errors.New("context down")
	host.tmdbErr = errors.New("tmdb down")
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "https://tracker.cinefiles.info/announce")),
	}
	cfg := eventConfig()
	p := newTestPlugin(host, cfg)
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
		"type":          "电视剧",
		"tmdbid":        float64(123),
	})
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("ListSites/GetDownloadContext/GetTMDBMetadata 均失败时不应写入错误标签/分类: %+v", reqs)
	}
	if host.sitesCalls != 1 || host.contextCalls != 1 || host.tmdbAttempts != 1 {
		t.Errorf("三类兜底查询都应被尝试并记录告警: sites=%d context=%d tmdb=%d", host.sitesCalls, host.contextCalls, host.tmdbAttempts)
	}
}

func TestHandleDownloadAddedRecognizeErrorDoesNotWriteCategory(t *testing.T) {
	host := newFakeHost()
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		return nil, errors.New("recognizer offline")
	}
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
		"title":         "某剧",
		"type":          "电视剧",
	})
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("识别失败时不应写入分类: %+v", reqs)
	}
	if len(host.recognizeCalls) != 1 {
		t.Errorf("应尝试一次识别兜底，calls=%d", len(host.recognizeCalls))
	}
}

func TestHandleDownloadAddedBothTMDBAndRecognizeFailSkipsCategory(t *testing.T) {
	host := newFakeHost()
	host.tmdbErr = errors.New("tmdb down")
	host.recognizeHook = func(pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		return nil, errors.New("recognizer offline")
	}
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
		"title":         "某剧",
		"type":          "电视剧",
		"tmdbid":        float64(123),
	})
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("TMDB 与识别兜底均失败且 payload 无 genre_ids 时不应写分类: %+v", reqs)
	}
	if host.tmdbAttempts != 1 {
		t.Errorf("应先尝试 TMDB 题材，attempts=%d", host.tmdbAttempts)
	}
	if len(host.recognizeCalls) != 1 {
		t.Errorf("TMDB 失败后应尝试一次识别兜底，calls=%d", len(host.recognizeCalls))
	}
}

func TestHandleDownloadAddedGetDownloadContextFillsTitleTypeTMDB(t *testing.T) {
	host := newFakeHost()
	host.downloadContexts["abc"] = pluginsdk.DownloadContextResponse{Title: "上下文剧名", Type: "电视剧", TMDBID: 123}
	host.tmdb[123] = pluginsdk.TMDBMetadataResponse{MediaType: "tv", TMDBID: 123, GenreIDs: []int{16}}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "")),
	}
	cfg := eventConfig()
	p := newTestPlugin(host, cfg)
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
		"site_name":     "站点",
	})
	reqs := setTagRequests(host)
	if len(reqs) != 2 {
		t.Fatalf("应写标签与分类，got %d: %+v", len(reqs), reqs)
	}
	if reqs[0].Mode != pluginsdk.TorrentTagModeAppend || !reflect.DeepEqual(reqs[0].Tags, []string{"站点", "上下文剧名"}) {
		t.Errorf("应使用下载上下文补齐标题: %+v", reqs[0])
	}
	if reqs[1].Category == nil || *reqs[1].Category != "动漫" {
		t.Errorf("应由上下文 tmdbid 补题材得到动漫: %+v", reqs[1])
	}
	if host.contextCalls != 1 {
		t.Errorf("应调用一次 GetDownloadContext，calls=%d", host.contextCalls)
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

func TestHandleDownloadAddedQBContextTrackersAfterSnapshotFailure(t *testing.T) {
	host := newFakeHost()
	host.sites = []pluginsdk.SiteSummary{{Name: "Audiences", Domain: "audiences.me", Enabled: true}}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "https://unknown.example/announce")),
	}
	host.downloadContexts["abc"] = pluginsdk.DownloadContextResponse{
		Trackers: []string{
			"https://unknown.example/announce",
			"https://tracker.cinefiles.info/announce",
		},
	}
	cfg := eventConfig()
	cfg.EnabledMediaTag = false
	cfg.EnabledCategory = false
	p := newTestPlugin(host, cfg)
	// 其余字段齐全且带身份：初始无需 context；仅当快照单 tracker 解析站点失败时才取 context。
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
		"title":         "Show",
		"type":          "电视剧",
		"tmdbid":        float64(123),
		"media_source":  "tmdb",
		"media_id":      "123",
	})
	if host.contextCalls != 1 {
		t.Fatalf("qB 快照单 tracker 未命中时应调用一次 GetDownloadContext，calls=%d", host.contextCalls)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"Audiences"}) {
		t.Fatalf("事件路径应使用 context 全量 trackers 重试站点解析，got=%+v", reqs)
	}
}

func TestHandleDownloadAddedReusesContextTrackersForQB(t *testing.T) {
	host := newFakeHost()
	host.sites = []pluginsdk.SiteSummary{{Name: "Audiences", Domain: "audiences.me", Enabled: true}}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "https://unknown.example/announce")),
	}
	host.downloadContexts["abc"] = pluginsdk.DownloadContextResponse{
		Trackers: []string{"https://tracker.cinefiles.info/announce"},
	}
	cfg := eventConfig()
	cfg.EnabledMediaTag = false
	cfg.EnabledCategory = false
	p := newTestPlugin(host, cfg)
	// 缺 tmdbid/身份使 needContext 提前取 context；站点兜底必须复用同一结果，不能再调用第二次。
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
		"title":         "Show",
		"type":          "电视剧",
	})
	if host.contextCalls != 1 {
		t.Fatalf("相同事件应复用 context 结果，calls=%d", host.contextCalls)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"Audiences"}) {
		t.Fatalf("应合并已获取 context 的 trackers 并命中站点，got=%+v", reqs)
	}
}

func TestHandleDownloadAddedQBContextFailureDoesNotFakeSite(t *testing.T) {
	host := newFakeHost()
	host.sites = []pluginsdk.SiteSummary{{Name: "Audiences", Domain: "audiences.me", Enabled: true}}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Seed", 100, 1, nil, "", "https://unknown.example/announce")),
	}
	host.contextErr = errors.New("context down")
	cfg := eventConfig()
	cfg.EnabledMediaTag = false
	cfg.EnabledCategory = false
	p := newTestPlugin(host, cfg)
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
		"title":         "Show",
		"type":          "电视剧",
		"tmdbid":        float64(123),
		"media_source":  "tmdb",
		"media_id":      "123",
	})
	if host.contextCalls != 1 {
		t.Fatalf("站点兜底应尝试一次 context，calls=%d", host.contextCalls)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("context 失败时不得伪造站点标签: %+v", reqs)
	}
}

func TestHandleDownloadAddedCleansFallbackTitleForMediaTagAndGenre(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Show.S01E01.1080p.WEB-DL", 100, 1, nil, "", "")),
	}
	host.recognizeHook = func(req pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		return &pluginsdk.MediaRecognizeResponse{Recognized: true, Title: "Show", GenreIDs: []int{16}}, nil
	}
	cfg := eventConfig()
	cfg.EnabledTag = false
	cfg.EnabledMediaTag = true
	cfg.EnabledCategory = true
	p := newTestPlugin(host, cfg)
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
		"site_name":     "站点",
		"title":         "Show.S01E01.1080p.WEB-DL",
		"torrent_title": "Show.S01E01.1080p.WEB-DL",
		"type":          "电视剧",
	})
	if len(host.recognizeCalls) != 1 {
		t.Fatalf("题材兜底应调用一次 RecognizeMedia，calls=%d", len(host.recognizeCalls))
	}
	if got := host.recognizeCalls[0].Title; got != "Show" {
		t.Fatalf("事件回退标题清洗后应传给 RecognizeMedia 题材兜底，got=%q", got)
	}
	reqs := setTagRequests(host)
	if len(reqs) != 2 {
		t.Fatalf("应写入剧名标签并设置动漫分类，got=%+v", reqs)
	}
	if reqs[0].Mode != pluginsdk.TorrentTagModeAppend || !reflect.DeepEqual(reqs[0].Tags, []string{"Show"}) {
		t.Fatalf("事件回退标题应清洗为干净剧名标签，got=%+v", reqs[0])
	}
	if reqs[1].Category == nil || *reqs[1].Category != "动漫" {
		t.Fatalf("应使用清洗后标题的题材结果设置动漫分类，got=%+v", reqs[1])
	}
}

func TestHandleDownloadAddedDoesNotRewriteNormalMediaTitle(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Show.S01E01.1080p.WEB-DL", 100, 1, nil, "", "")),
	}
	cfg := eventConfig()
	cfg.EnabledTag = false
	cfg.EnabledMediaTag = true
	cfg.EnabledCategory = false
	p := newTestPlugin(host, cfg)
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":    "qb",
		"download_hash": "abc",
		"site_name":     "站点",
		"title":         "正常剧名",
		"torrent_title": "Show.S01E01.1080p.WEB-DL",
		"type":          "电视剧",
	})
	reqs := setTagRequests(host)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"正常剧名"}) {
		t.Fatalf("非回退的正常媒体标题不应被改写，got=%+v", reqs)
	}
}

// TestHandleDownloadAddedTitleFallbackUsesTorrentTitleAndYear covers #562:
// title_is_fallback=true marks the event title as a fallback only. The media
// tag and the RecognizeMedia fallback must use the clean name parsed from
// torrent_title (not the fallback title), and title_year supplies the year hint.
func TestHandleDownloadAddedTitleFallbackUsesTorrentTitleAndYear(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "正确剧名.S01E01.2024.1080p.WEB-DL", 100, 1, nil, "", "")),
	}
	host.recognizeHook = func(req pluginsdk.MediaRecognizeRequest) (*pluginsdk.MediaRecognizeResponse, error) {
		if req.Title != "正确剧名" || req.Year != "2024" || req.MediaType != "电视剧" {
			t.Errorf("回退标题应使用 torrent_title 解析片名与 title_year 年份提示: %+v", req)
		}
		return &pluginsdk.MediaRecognizeResponse{Recognized: true, Title: "正确剧名", GenreIDs: []int{16}}, nil
	}
	cfg := eventConfig()
	cfg.EnabledTag = false
	cfg.EnabledMediaTag = true
	cfg.EnabledCategory = true
	p := newTestPlugin(host, cfg)
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":        "qb",
		"download_hash":     "abc",
		"site_name":         "站点",
		"title":             "错误回退名.2024.S01E01.2160p",
		"title_is_fallback": true,
		"title_year":        "正确剧名 (2024)",
		"torrent_title":     "正确剧名.S01E01.2024.1080p.WEB-DL",
		"media_type":        "电视剧",
	})
	reqs := setTagRequests(host)
	if len(reqs) != 2 {
		t.Fatalf("应写入剧名标签并设置动漫分类，got=%+v", reqs)
	}
	if !reflect.DeepEqual(reqs[0].Tags, []string{"正确剧名"}) {
		t.Fatalf("title_is_fallback=true 时应使用 torrent_title 解析的干净剧名，got=%+v", reqs[0])
	}
	if reqs[1].Category == nil || *reqs[1].Category != "动漫" {
		t.Fatalf("识别题材应使用干净剧名并得到动漫分类，got=%+v", reqs[1])
	}
	if len(host.recognizeCalls) != 1 {
		t.Fatalf("应调用一次 RecognizeMedia，calls=%d", len(host.recognizeCalls))
	}
}

// TestHandleDownloadAddedTitleFallbackKeepsFallbackWhenTorrentUnparseable
// verifies the conservative fallback: when torrent_title yields no usable title,
// keep the event title instead of dropping the media tag.
func TestHandleDownloadAddedTitleFallbackKeepsFallbackWhenTorrentUnparseable(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "S01E01", 100, 1, nil, "", "")),
	}
	cfg := eventConfig()
	cfg.EnabledTag = false
	cfg.EnabledMediaTag = true
	cfg.EnabledCategory = false
	p := newTestPlugin(host, cfg)
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":        "qb",
		"download_hash":     "abc",
		"site_name":         "站点",
		"title":             "正常剧名",
		"title_is_fallback": true,
		"torrent_title":     "S01E01",
		"media_type":        "电视剧",
	})
	reqs := setTagRequests(host)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"正常剧名"}) {
		t.Fatalf("torrent_title 无可解析片名时应保留事件标题，got=%+v", reqs)
	}
}

// TestHandleDownloadAddedTitleFallbackPrefersMediaIdentityForCategory verifies
// that when title_is_fallback=true the category still comes from the media
// identity (tmdbid), not from the fallback title.
func TestHandleDownloadAddedTitleFallbackPrefersMediaIdentityForCategory(t *testing.T) {
	host := newFakeHost()
	host.tmdb[123] = pluginsdk.TMDBMetadataResponse{MediaType: "tv", TMDBID: 123, GenreIDs: []int{16}}
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "正确剧名.S01E01.1080p.WEB-DL", 100, 1, nil, "", "")),
	}
	cfg := eventConfig()
	cfg.EnabledTag = false
	cfg.EnabledMediaTag = true
	cfg.EnabledCategory = true
	p := newTestPlugin(host, cfg)
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":        "qb",
		"download_hash":     "abc",
		"site_name":         "站点",
		"title":             "错误回退名.S01E01.1080p",
		"title_is_fallback": true,
		"torrent_title":     "正确剧名.S01E01.1080p.WEB-DL",
		"media_type":        "电视剧",
		"tmdbid":            float64(123),
		"media_source":      "tmdb",
		"media_id":          "123",
	})
	reqs := setTagRequests(host)
	if len(reqs) != 2 {
		t.Fatalf("应写入剧名标签与分类，got=%+v", reqs)
	}
	if !reflect.DeepEqual(reqs[0].Tags, []string{"正确剧名"}) {
		t.Fatalf("剧名标签应使用 torrent_title 解析片名，got=%+v", reqs[0])
	}
	if reqs[1].Category == nil || *reqs[1].Category != "动漫" {
		t.Fatalf("分类应使用媒体身份 tmdbid=123 的题材，got=%+v", reqs[1])
	}
	if len(host.recognizeCalls) != 0 {
		t.Fatalf("已有 tmdbid 题材时不应再走 RecognizeMedia: %+v", host.recognizeCalls)
	}
	if !reflect.DeepEqual(host.tmdbCalls, []int{123}) {
		t.Fatalf("应查询 tmdbid=123 的题材: %v", host.tmdbCalls)
	}
}

// TestHandleDownloadAddedTitleFallbackFalseKeepsEventTitle verifies the new
// field with an explicit false value keeps the pre-#562 behavior: a real
// metadata title is never replaced by the torrent name.
func TestHandleDownloadAddedTitleFallbackFalseKeepsEventTitle(t *testing.T) {
	host := newFakeHost()
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "Other.S01E01.1080p.WEB-DL", 100, 1, nil, "", "")),
	}
	cfg := eventConfig()
	cfg.EnabledTag = false
	cfg.EnabledMediaTag = true
	cfg.EnabledCategory = false
	p := newTestPlugin(host, cfg)
	p.handleDownloadAdded(context.Background(), map[string]any{
		"downloader":        "qb",
		"download_hash":     "abc",
		"site_name":         "站点",
		"title":             "正常剧名",
		"title_is_fallback": false,
		"torrent_title":     "Other.S01E01.1080p.WEB-DL",
		"media_type":        "电视剧",
	})
	reqs := setTagRequests(host)
	if len(reqs) != 1 || !reflect.DeepEqual(reqs[0].Tags, []string{"正常剧名"}) {
		t.Fatalf("title_is_fallback=false 时不应改写正常媒体标题，got=%+v", reqs)
	}
}
