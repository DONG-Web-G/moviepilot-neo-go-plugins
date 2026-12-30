package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// ==================== 宿主 main 94a9913 / 下一版本（#562/#563/#568/#569/#570）审计回归 ====================

// TestV1018DownloadAddedTitleFallbackCard 验证 #562：title_is_fallback=true 时
// title 只是回退资源名，不重复展示「任务」「种子」两行；旧字段行为不变。
func TestV1018DownloadAddedTitleFallbackCard(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()

	countRow := func(msg, label string) int {
		return strings.Count(msg, "<th>"+label+"</th>")
	}

	t.Run("fallback resource equals torrent title shows once as seed", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
		payload := map[string]any{
			"download_hash": "fb1", "downloader": "qB",
			"title":             "Raw.Resource.S01E01.2160p",
			"title_year":        "干净媒体标题 (2027)",
			"title_is_fallback": true,
			"torrent_title":     "Raw.Resource.S01E01.2160p",
			"media_type":        "电视剧", "season_episode": "S01E01",
			"site_name": "站",
		}
		if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventDownloadAdded, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		body := decodeLastBody(t, host)
		msg, _ := body["msg"].(string)
		if body["title"] != "已添加下载任务" || body["category"] != "资源下载" {
			t.Fatalf("卡片标题/分类异常: %v", body)
		}
		if !strings.Contains(msg, "<th>任务</th><td>干净媒体标题 (2027)</td>") {
			t.Fatalf("title_year 干净标题应作为任务展示: %s", msg)
		}
		if !strings.Contains(msg, "<th>种子</th><td>Raw.Resource.S01E01.2160p</td>") {
			t.Fatalf("回退资源名应作为种子展示: %s", msg)
		}
		if countRow(msg, "任务") != 1 || countRow(msg, "种子") != 1 {
			t.Fatalf("资源名不应重复展示: 任务=%d 种子=%d msg=%s", countRow(msg, "任务"), countRow(msg, "种子"), msg)
		}
		if strings.Contains(msg, "<th>任务</th><td>Raw.Resource.S01E01.2160p</td>") {
			t.Fatalf("回退资源名不得被当作干净媒体标题: %s", msg)
		}
	})

	t.Run("fallback without title_year shows resource only once as seed", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
		payload := map[string]any{
			"download_hash": "fb2", "downloader": "qB",
			"title":             "Raw.Resource.Name.S01E02.1080p",
			"title_is_fallback": true,
			"torrent_title":     "Raw.Resource.Name.S01E02.1080p",
			"media_type":        "电视剧", "season_episode": "S01E02", "site_name": "站",
		}
		if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventDownloadAdded, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		msg, _ := decodeLastBody(t, host)["msg"].(string)
		if countRow(msg, "任务") != 0 {
			t.Fatalf("无干净标题时不应输出任务行: %s", msg)
		}
		if countRow(msg, "种子") != 1 || !strings.Contains(msg, "<th>种子</th><td>Raw.Resource.Name.S01E02.1080p</td>") {
			t.Fatalf("回退资源名应只展示一次为种子: %s", msg)
		}
	})

	t.Run("fallback where title_year equals resource shows once", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
		payload := map[string]any{
			"download_hash": "fb3", "downloader": "qB",
			"title":             "Same.Resource.Name",
			"title_year":        "Same.Resource.Name",
			"title_is_fallback": true,
			"torrent_title":     "Same.Resource.Name",
			"media_type":        "电视剧", "site_name": "站",
		}
		if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventDownloadAdded, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		msg, _ := decodeLastBody(t, host)["msg"].(string)
		if countRow(msg, "任务") != 0 || countRow(msg, "种子") != 1 {
			t.Fatalf("等价资源名应只展示一次: 任务=%d 种子=%d msg=%s", countRow(msg, "任务"), countRow(msg, "种子"), msg)
		}
	})

	t.Run("legacy payload without title_is_fallback keeps old rows", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
		payload := map[string]any{
			"download_hash": "old1", "downloader": "qB",
			"title": "旧媒体", "title_year": "旧媒体 (2026)",
			"torrent_title": "Legacy.Torrent.S01E01", "media_type": "电视剧", "site_name": "站",
		}
		if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventDownloadAdded, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		msg, _ := decodeLastBody(t, host)["msg"].(string)
		if countRow(msg, "任务") != 1 || countRow(msg, "种子") != 1 ||
			!strings.Contains(msg, "<th>任务</th><td>旧媒体 (2026)</td>") ||
			!strings.Contains(msg, "<th>种子</th><td>Legacy.Torrent.S01E01</td>") {
			t.Fatalf("旧宿主 download.added 字段行为回归: %s", msg)
		}
	})

	t.Run("tmdb media identity derives tmdb id for enrichment", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		var gotID int
		host.tmdbFn = func(mediaType string, tmdbID int, language string) (*pluginsdk.TMDBMetadataResponse, error) {
			gotID = tmdbID
			return &pluginsdk.TMDBMetadataResponse{
				MediaType: mediaType, TMDBID: tmdbID, Title: "剧名", PosterPath: "/p.jpg",
			}, nil
		}
		payload := map[string]any{
			"download_hash": "fb4", "downloader": "qB",
			"title": "剧名", "media_type": "电视剧",
			"media_source": "tmdb", "media_id": "561002",
			"torrent_title": "剧名 S01E01",
		}
		if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventDownloadAdded, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		if gotID != 561002 {
			t.Fatalf("tmdb media_source/media_id should derive TMDBID, got %d", gotID)
		}
		body := decodeLastBody(t, host)
		if body["url"] != "https://www.themoviedb.org/tv/561002" {
			t.Fatalf("TMDB 链接应使用推导出的 TMDB ID: %v", body["url"])
		}
	})
}

// TestV1018TransferCompleteContextAndTMDB 验证 #568 与 #570：
// transfer.complete 新上下文（media_source/media_id/episode_group）解析、展示与 TMDB 身份推导；
// TMDB 元数据补全消费 Status/NextEpisodeToAir/LastEpisodeToAir，旧宿主空值不新增卡片行。
func TestV1018TransferCompleteContextAndTMDB(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()

	t.Run("non-tmdb identity and episode_group are parsed and shown", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
		payload := map[string]any{
			"transfer_id": 21, "title": "剧名", "year": "2026", "media_type": "电视剧",
			"media_source": "douban", "media_id": "123456", "episode_group": "eg-9",
			"season": 1, "episode": 2, "success": true,
		}
		if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		body := decodeLastBody(t, host)
		msg, _ := body["msg"].(string)
		for _, want := range []string{
			"<th>剧集组</th><td>eg-9</td>",
			"<th>媒体标识</th><td>douban:123456</td>",
			"<th>季集</th><td>S01E02</td>",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("卡片缺少 %q: %s", want, msg)
			}
		}
		if url, _ := body["url"].(string); url != "" {
			t.Fatalf("非 TMDB 身份不应生成 TMDB 链接: %q", url)
		}
	})

	t.Run("tmdb identity derives tmdb id and enriched tv metadata consumes #570 fields", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		var gotID int
		host.tmdbFn = func(mediaType string, tmdbID int, language string) (*pluginsdk.TMDBMetadataResponse, error) {
			gotID = tmdbID
			return &pluginsdk.TMDBMetadataResponse{
				MediaType: mediaType, TMDBID: tmdbID, Title: "剧名", PosterPath: "/p.jpg",
				VoteAverage: 8.0, Genres: []string{"剧情"}, Overview: "简介",
				Status: "Returning Series",
				NextEpisodeToAir: &pluginsdk.TMDBEpisodeItem{
					SeasonNumber: 1, EpisodeNumber: 3, AirDate: "2027-06-08", EpisodeType: "standard",
				},
				LastEpisodeToAir: &pluginsdk.TMDBEpisodeItem{
					SeasonNumber: 1, EpisodeNumber: 2, AirDate: "2027-06-01", EpisodeType: "standard",
				},
			}, nil
		}
		payload := map[string]any{
			"transfer_id": 22, "title": "剧名", "year": "2026", "media_type": "电视剧",
			"media_source": "tmdb", "media_id": "777", "episode_group": "eg-1",
			"season": 1, "episode": 2, "success": true,
		}
		if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		if gotID != 777 {
			t.Fatalf("tmdb media identity should derive TMDBID 777, got %d", gotID)
		}
		body := decodeLastBody(t, host)
		msg, _ := body["msg"].(string)
		if body["url"] != "https://www.themoviedb.org/tv/777" {
			t.Fatalf("TMDB 链接异常: %v", body["url"])
		}
		for _, want := range []string{
			"<th>剧集组</th><td>eg-1</td>",
			"<th>连载状态</th><td>连载中</td>",
			"<th>下集</th><td>S01E03",
			"2027-06-08",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("卡片缺少 %q: %s", want, msg)
			}
		}
		if strings.Contains(msg, "<th>媒体标识</th>") {
			t.Errorf("TMDB 身份不应展示媒体标识行: %s", msg)
		}
		if strings.Contains(msg, "<th>最新集</th>") {
			t.Errorf("存在下集时不应重复展示最新集: %s", msg)
		}
	})

	t.Run("last episode is used as fallback when no next episode", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		host.tmdbFn = func(mediaType string, tmdbID int, language string) (*pluginsdk.TMDBMetadataResponse, error) {
			return &pluginsdk.TMDBMetadataResponse{
				MediaType: mediaType, TMDBID: tmdbID, Title: "完结剧",
				Status: "Ended",
				LastEpisodeToAir: &pluginsdk.TMDBEpisodeItem{
					SeasonNumber: 1, EpisodeNumber: 12, AirDate: "2027-06-01", EpisodeType: "finale",
				},
			}, nil
		}
		payload := map[string]any{
			"transfer_id": 23, "title": "完结剧", "media_type": "电视剧", "tmdb_id": 888,
			"season": 1, "episode": 12, "success": true,
		}
		if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		msg, _ := decodeLastBody(t, host)["msg"].(string)
		for _, want := range []string{"<th>连载状态</th><td>已完结</td>", "<th>最新集</th><td>S01E12", "2027-06-01"} {
			if !strings.Contains(msg, want) {
				t.Errorf("卡片缺少 %q: %s", want, msg)
			}
		}
		if strings.Contains(msg, "<th>下集</th>") {
			t.Errorf("无下一集时不应展示下集行: %s", msg)
		}
	})

	t.Run("movie metadata does not show tv status rows", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		host.tmdbFn = func(mediaType string, tmdbID int, language string) (*pluginsdk.TMDBMetadataResponse, error) {
			return &pluginsdk.TMDBMetadataResponse{
				MediaType: mediaType, TMDBID: tmdbID, Title: "电影", Status: "Released",
				NextEpisodeToAir: &pluginsdk.TMDBEpisodeItem{SeasonNumber: 1, EpisodeNumber: 1},
			}, nil
		}
		payload := map[string]any{
			"transfer_id": 24, "title": "电影", "media_type": "电影", "tmdb_id": 889, "success": true,
		}
		if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		msg, _ := decodeLastBody(t, host)["msg"].(string)
		for _, unwanted := range []string{"连载状态", "下集", "最新集"} {
			if strings.Contains(msg, "<th>"+unwanted+"</th>") {
				t.Errorf("电影卡片不应展示剧集字段 %q: %s", unwanted, msg)
			}
		}
	})

	t.Run("old host empty context and tmdb fields keep old card", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		host.tmdbFn = func(mediaType string, tmdbID int, language string) (*pluginsdk.TMDBMetadataResponse, error) {
			// 旧宿主/旧元数据：无 Status/Next/Last。
			return &pluginsdk.TMDBMetadataResponse{MediaType: mediaType, TMDBID: tmdbID, Title: "旧宿主剧"}, nil
		}
		payload := map[string]any{
			"transfer_id": 25, "title": "旧宿主剧", "media_type": "电视剧", "tmdb_id": 890,
			"season": 1, "episode": 1, "success": true, "dest_path": "/media/tv/old/S01E01.mkv",
		}
		if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		msg, _ := decodeLastBody(t, host)["msg"].(string)
		for _, unwanted := range []string{"剧集组", "媒体标识", "连载状态", "下集", "最新集"} {
			if strings.Contains(msg, "<th>"+unwanted+"</th>") {
				t.Errorf("旧宿主卡片不应新增 %q 行: %s", unwanted, msg)
			}
		}
		for _, want := range []string{"<th>媒体</th><td>旧宿主剧</td>", "<th>季集</th><td>S01E01</td>", "<th>状态</th><td>入库成功</td>"} {
			if !strings.Contains(msg, want) {
				t.Errorf("旧宿主卡片缺少原有字段 %q: %s", want, msg)
			}
		}
	})
}

// TestV1018InitConvergenceAudit 记录 #563/#569 对 MeowMsg Init 的审计结论：
// Init 不写配置、不获取长动作锁；stopWorker(≤1.5s) + store.Load(≤5s) + 能力探测(≤2s) 均在 30s 预算内。
// 因此 MeowMsg 无需为 convergence 做行为改动；此测试固定“不写配置 + 快速返回”的基线。
func TestV1018InitConvergenceAudit(t *testing.T) {
	ctx := context.Background()
	host := newFakeHost()
	host.caps = defaultCaps()
	p := newPlugin()

	start := time.Now()
	resp, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{Config: baseOverrides(), Reason: pluginsdk.InitReasonConfigConvergence})
	elapsed := time.Since(start)
	if err != nil || resp == nil || !resp.OK || !resp.Enabled {
		t.Fatalf("convergence Init failed: resp=%+v err=%v", resp, err)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("convergence Init too slow for 30s budget: %v", elapsed)
	}
	if host.saveCount != 0 {
		t.Fatalf("Init must not ConfigSave, got %d saves", host.saveCount)
	}

	// 旧宿主空 reason 同样不写配置、快速返回。
	start = time.Now()
	resp2, err2 := p.initWithHost(ctx, host, pluginsdk.InitRequest{Config: baseOverrides()})
	if err2 != nil || resp2 == nil || !resp2.OK {
		t.Fatalf("legacy Init failed: resp=%+v err=%v", resp2, err2)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("legacy Init too slow: %v", time.Since(start))
	}
	if host.saveCount != 0 {
		t.Fatalf("legacy Init must not ConfigSave, got %d saves", host.saveCount)
	}
	if err := p.Stop(ctx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
}
