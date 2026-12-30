package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 本文件严格按宿主 moviepilot-neo-go@54b6feb 的真实源码做端到端载荷对拍：
// 1. 构造宿主业务模块实际 Publish 的 domain 原始载荷（字段来源注释标注到宿主文件与行）；
// 2. 用 hostSanitizeForContractTest 复刻 internal/pluginhost/events.go 的 sanitizeEventPayload /
//    sanitizeSubscribeLifecyclePayload 投影规则，生成宿主真实投递的 DTO（pluginsdk 结构体 JSON tag）；
// 3. 再经 encoding/json 序列化/反序列化 PluginEvent 信封（模拟宿主 /_internal/event HTTP 投递）；
// 4. 喂给插件真实的 OnEvent → processEvent → dispatchEvent，断言最终推给 MeoW 的标题/正文/图片/链接/分类。

func TestManifestLoadFileValidates(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("LoadManifestFile(manifest.yaml) 失败: %v", err)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("manifest Validate 失败: %v", err)
	}
	if m.Version != pluginVer {
		t.Fatalf("manifest version %s 与代码 pluginVer %s 不一致", m.Version, pluginVer)
	}
	if !m.HasPermission(pluginsdk.PermNotifyRead) || !m.HasPermission(pluginsdk.PermMetadataRead) || !m.HasPermission(pluginsdk.PermNetFetch) {
		t.Fatalf("manifest 缺少事件/元数据/推送所需权限: %v", m.Permissions)
	}
	if !m.SubscribesEvent(pluginsdk.EventNoticeMessage) {
		t.Fatal("manifest 未订阅 notice.message")
	}
}

// ---- 以下辅助函数按宿主 internal/pluginhost/events.go 同名规则移植（仅测试使用）----

func hAny(vals ...any) any {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}

func hStr(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprintf("%d", int64(x))
		}
		return fmt.Sprintf("%v", x)
	case int:
		return fmt.Sprintf("%d", x)
	case int64:
		return fmt.Sprintf("%d", x)
	default:
		return fmt.Sprintf("%v", v)
	}
}

func hI64(v any) int64 {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int64:
		return x
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		var n int64
		fmt.Sscanf(strings.TrimSpace(x), "%d", &n)
		return n
	}
	return 0
}

func hIPtr(v any) *int {
	if v == nil {
		return nil
	}
	if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
		return nil
	}
	n := int(hI64(v))
	return &n
}

func hIntSlice(v any) []int {
	switch xs := v.(type) {
	case []int:
		return append([]int(nil), xs...)
	case []any:
		out := make([]int, 0, len(xs))
		for _, x := range xs {
			if p := hIPtr(x); p != nil {
				out = append(out, *p)
			}
		}
		return out
	}
	return nil
}

func hBoolDef(v any, def bool) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "1", "yes":
			return true
		case "false", "0", "no":
			return false
		}
	case float64:
		return x != 0
	}
	return def
}

func hByteSize(vals ...any) int64 {
	for _, v := range vals {
		switch x := v.(type) {
		case int64:
			if x > 0 {
				return x
			}
		case int:
			if x > 0 {
				return int64(x)
			}
		case float64:
			if x > 0 {
				return int64(x)
			}
		case string:
			s := strings.TrimSpace(strings.ToUpper(x))
			mult := int64(1)
			switch {
			case strings.HasSuffix(s, "TB"), strings.HasSuffix(s, "T"):
				mult = 1024 * 1024 * 1024 * 1024
				s = strings.TrimSpace(strings.TrimRight(s, "BT"))
			case strings.HasSuffix(s, "GB"), strings.HasSuffix(s, "G"):
				mult = 1024 * 1024 * 1024
				s = strings.TrimSpace(strings.TrimRight(s, "BG"))
			case strings.HasSuffix(s, "MB"), strings.HasSuffix(s, "M"):
				mult = 1024 * 1024
				s = strings.TrimSpace(strings.TrimRight(s, "BM"))
			case strings.HasSuffix(s, "KB"), strings.HasSuffix(s, "K"):
				mult = 1024
				s = strings.TrimSpace(strings.TrimRight(s, "BK"))
			}
			var f float64
			if n, err := fmt.Sscanf(s, "%f", &f); err == nil && n == 1 && f > 0 {
				return int64(f * float64(mult))
			}
		}
	}
	return 0
}

func hMap(v any) map[string]any {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		panic(err)
	}
	return out
}

// hostSanitizeForContractTest 按宿主 events.go 的 sanitizeEventPayload 逐字段映射规则构造 DTO。
func hostSanitizeForContractTest(t *testing.T, evType string, in map[string]any) (map[string]any, string) {
	t.Helper()
	switch evType {
	case pluginsdk.EventTransferComplete:
		// 对应 $H/internal/pluginhost/events.go:487-566
		episodes := hIntSlice(in["episodes"])
		episodePtr := hIPtr(in["episode"])
		if episodePtr == nil && len(episodes) == 1 {
			epVal := episodes[0]
			episodePtr = &epVal
		}
		if len(episodes) == 0 {
			episodes = nil
		}
		tmdbID := int(hI64(hAny(in["tmdb_id"], in["tmdbid"])))
		dto := pluginsdk.TransferCompleteEventData{
			TransferID:   hI64(hAny(in["transfer_id"], in["id"])),
			SubscribeID:  hI64(hAny(in["subscribe_id"], in["sub_id"])),
			DownloadHash: strings.ToLower(strings.TrimSpace(hStr(hAny(in["download_hash"], in["hash"], in["info_hash"])))),
			Mode:         strings.ToLower(strings.TrimSpace(hStr(in["mode"]))),
			SrcPath:      hStr(in["src_path"]),
			DestPath:     hStr(in["dest_path"]),
			DestStorage:  hStr(in["dest_storage"]),
			CloudPath:    hStr(in["cloud_path"]),
			StrmPath:     hStr(in["strm_path"]),
			Title:        hStr(in["title"]),
			Year:         hStr(in["year"]),
			MediaType:    hStr(hAny(in["media_type"], in["type"])),
			TMDBID:       tmdbID,
			MediaSource:  hStr(in["media_source"]),
			MediaID:      hStr(hAny(in["media_id"], in["mediaid"])),
			Season:       hIPtr(in["season"]),
			Episode:      episodePtr,
			Episodes:     episodes,
			EpisodeGroup: hStr(in["episode_group"]),
			Success:      hBoolDef(in["success"], hBoolDef(in["status"], true)),
		}
		return hMap(dto), hStr(dto.TransferID)

	case pluginsdk.EventSubscribeAdded, pluginsdk.EventSubscribeComplete:
		// 对应 $H/internal/pluginhost/events.go:2212-2299 sanitizeSubscribeLifecyclePayload
		src := in
		if nested, ok := in["subscribe_info"].(map[string]any); ok && len(nested) > 0 {
			src = nested
		}
		mediaTypeStr := hStr(hAny(src["type"], src["media_type"], in["type"], in["media_type"]))
		var seasonPtr *int
		if mediaTypeStr != "movie" {
			seasonPtr = hIPtr(src["season"])
			if seasonPtr == nil {
				one := 1
				seasonPtr = &one
			}
		}
		dto := pluginsdk.SubscribeLifecycleEventData{
			SubscribeID:            hI64(hAny(in["subscribe_id"], src["subscribe_id"], src["id"], in["id"])),
			Name:                   strings.TrimSpace(hStr(hAny(src["name"], src["title"], in["name"], in["title"]))),
			Year:                   hStr(hAny(src["year"], in["year"])),
			Type:                   mediaTypeStr,
			TMDBID:                 int(hI64(hAny(src["tmdbid"], src["tmdb_id"], in["tmdbid"], in["tmdb_id"]))),
			MediaSource:            hStr(hAny(src["media_source"], in["media_source"])),
			MediaID:                hStr(hAny(src["media_id"], src["mediaid"], in["media_id"], in["mediaid"])),
			Season:                 seasonPtr,
			EpisodeGroup:           hStr(hAny(src["episode_group"], in["episode_group"])),
			Poster:                 hStr(hAny(src["poster"], in["poster"])),
			State:                  hStr(hAny(src["state"], in["state"])),
			TotalEpisode:           hIPtr(hAny(src["total_episode"], in["total_episode"])),
			LackEpisode:            hIPtr(hAny(src["lack_episode"], in["lack_episode"])),
			ArchiveReason:          hStr(hAny(src["archive_reason"], in["archive_reason"])),
			BestVersionTimeoutDays: hIPtr(hAny(src["best_version_timeout_days"], in["best_version_timeout_days"])),
		}
		return hMap(dto), hStr(dto.SubscribeID)

	case pluginsdk.EventSubscribeMatched:
		// 对应 $H/internal/pluginhost/events.go:577-599
		mediaTypeStr := strings.TrimSpace(hStr(hAny(in["media_type"], in["type"])))
		var matchedSeason *int
		if mediaTypeStr != "movie" {
			matchedSeason = hIPtr(in["season"])
		}
		dto := pluginsdk.SubscribeMatchedEventData{
			SubscribeID:  hI64(hAny(in["subscribe_id"], in["sub_id"], in["id"])),
			Title:        strings.TrimSpace(hStr(hAny(in["title"], in["name"], in["title_year"]))),
			Year:         strings.TrimSpace(hStr(in["year"])),
			MediaType:    mediaTypeStr,
			TMDBID:       int(hI64(hAny(in["tmdb_id"], in["tmdbid"]))),
			Season:       matchedSeason,
			TorrentTitle: strings.TrimSpace(hStr(hAny(in["torrent_title"], in["original_name"]))),
			Site:         strings.TrimSpace(hStr(hAny(in["site"], in["site_name"]))),
		}
		return hMap(dto), hStr(dto.SubscribeID)

	case pluginsdk.EventDownloadAdded:
		// 对应 $H/internal/pluginhost/events.go:601-669
		titleYear := hStr(in["title_year"])
		torrentTitle := hStr(in["torrent_title"])
		if torrentTitle == "" {
			torrentTitle = hStr(in["original_name"])
		}
		titleIsFallback := hBoolDef(in["title_is_fallback"], false)
		title := hStr(in["title"])
		if title == "" {
			title = titleYear
		}
		if title == "" && torrentTitle != "" {
			title = torrentTitle
			titleIsFallback = true
		}
		dto := pluginsdk.DownloadAddedEventData{
			DownloadHash:     hStr(hAny(in["download_hash"], in["hash"])),
			Downloader:       hStr(hAny(in["downloader"], in["downloader_name"])),
			SiteName:         hStr(hAny(in["site_name"], in["site"])),
			Title:            title,
			TitleIsFallback:  titleIsFallback,
			TitleYear:        titleYear,
			MediaType:        hStr(hAny(in["media_type"], in["type"])),
			MediaSource:      hStr(in["media_source"]),
			MediaID:          hStr(hAny(in["media_id"], in["mediaid"])),
			TorrentTitle:     torrentTitle,
			SeasonEpisode:    hStr(in["season_episode"]),
			DownloadEpisodes: hStr(in["download_episodes"]),
			TMDBID:           int(hI64(hAny(in["tmdbid"], in["tmdb_id"]))),
			SavePath:         hStr(in["save_path"]),
			Size:             hByteSize(in["size_bytes"], in["size"]),
			SubscribeID:      hI64(hAny(in["subscribe_id"], in["sub_id"])),
		}
		return hMap(dto), dto.DownloadHash

	case pluginsdk.EventMediaScraped:
		// 对应 $H/internal/pluginhost/events.go:677-738
		episodePtr := hIPtr(in["episode"])
		dto := pluginsdk.MediaScrapedEventData{
			TargetPath:     hStr(hAny(in["target_path"], in["path"])),
			Title:          hStr(in["title"]),
			Year:           hStr(in["year"]),
			MediaType:      hStr(hAny(in["media_type"], in["type"])),
			TMDBID:         int(hI64(hAny(in["tmdb_id"], in["tmdbid"]))),
			MediaSource:    hStr(in["media_source"]),
			MediaID:        hStr(hAny(in["media_id"], in["mediaid"])),
			Season:         hIPtr(in["season"]),
			Episode:        episodePtr,
			GeneratedFiles: nil,
		}
		return hMap(dto), dto.TargetPath

	case pluginsdk.EventNoticeMessage:
		// 对应 $H/internal/pluginhost/events.go:761-797 与 cmd/mp-neo/app.go:9505-9550 buildNoticeMessageEventPayload
		dto := pluginsdk.NoticeMessageEventData{
			Channel:    hStr(in["channel"]),
			MType:      strings.TrimSpace(hStr(in["mtype"])),
			NoticeType: strings.TrimSpace(hStr(in["notice_type"])),
			Title:      hStr(in["title"]),
			Text:       hStr(in["text"]),
			Image:      hStr(in["image"]),
			Link:       hStr(in["link"]),
			UserID:     hStr(in["userid"]),
			Username:   hStr(hAny(in["username"], in["user"])),
		}
		if c, ok := in["content"].(map[string]any); ok {
			content := pluginsdk.NotificationContent{
				Title:    hStr(c["title"]),
				Subtitle: hStr(c["subtitle"]),
				Summary:  hStr(c["summary"]),
				Footer:   hStr(c["footer"]),
			}
			dto.Content = &content
		}
		return hMap(dto), dto.Title
	}
	t.Fatalf("未覆盖事件 %s", evType)
	return nil, ""
}

// deliverHostDomainEvent 模拟宿主 convertDomainEvent → EnqueueEvent → HTTP /_internal/event JSON 投递 → OnEvent。
func deliverHostDomainEvent(t *testing.T, p *Plugin, evType string, domainPayload any, evID string) {
	t.Helper()
	clean, pk := hostSanitizeForContractTest(t, evType, hMap(domainPayload))
	ev := pluginsdk.PluginEvent{
		Seq:        101,
		ID:         evID,
		Type:       evType,
		PrimaryKey: pk,
		Source:     "host",
		Timestamp:  time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC),
		Payload:    clean,
	}
	// 关键：宿主用 callPluginJSON POST JSON 到 /_internal/event，插件 SDK 再 JSON 解码，必须经过 JSON 往返。
	wire, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	var decoded pluginsdk.PluginEvent
	if err := json.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	if err := p.OnEvent(context.Background(), decoded); err != nil {
		t.Fatalf("OnEvent(%s) 返回错误: %v", evType, err)
	}
}

func TestHostPayloadEndToEndContract(t *testing.T) {
	newP := func(t *testing.T, extra map[string]any) (*Plugin, *fakeHost) {
		ov := map[string]any{
			"dedup_enabled":     false,
			"aggregate_enabled": false,
			"enrich_metadata":   false,
			// 留空 msgtypes 表示接收全部，专门验证解析与卡片内容。
			"msgtypes": []string{},
		}
		for k, v := range extra {
			ov[k] = v
		}
		now, _ := fixedClock(t)
		return newReadyPlugin(t, ov, now)
	}
	season, ep, ep2 := 1, 3, 5

	t.Run("transfer.complete 真实 DTO 键 tmdb_id/media_type/episodes/media_source/episode_group", func(t *testing.T) {
		p, host := newP(t, nil)
		// domain 原始载荷参照 buildTransferCompletePayload ($H/internal/chain/transfer.go:2835+)
		deliverHostDomainEvent(t, p, pluginsdk.EventTransferComplete, map[string]any{
			"transfer_id": 9001, "subscribe_id": 77, "title": "测试剧集", "year": "2026",
			"type": "tv", "tmdb_id": 12345, "media_source": "tmdb", "media_id": "12345",
			"season": season, "episodes": []int{ep, 4, ep2}, "episode_group": "grp-9",
			"dest_path": "/media/测试剧集/S01E03.mkv", "dest_storage": "local", "success": true,
		}, "ev-tc-1")
		body := decodeLastBody(t, host)
		if body["title"] != "整理入库完成" || body["category"] != "整理入库" {
			t.Fatalf("标题/分类异常: %v", body)
		}
		msg := hStr(body["msg"])
		if !strings.Contains(msg, "测试剧集（2026）") || !strings.Contains(msg, "S01E03-E05") ||
			!strings.Contains(msg, "grp-9") || !strings.Contains(msg, "/media/测试剧集/S01E03.mkv") {
			t.Fatalf("transfer.complete 正文缺字段: %s", msg)
		}
	})

	t.Run("transfer.complete 非 TMDB 身份 douban 展示 media_id 且不当 TMDB 查询", func(t *testing.T) {
		p, host := newP(t, map[string]any{"enrich_metadata": true})
		tmdbCalled := false
		host.tmdbFn = func(mediaType string, tmdbID int, language string) (*pluginsdk.TMDBMetadataResponse, error) {
			tmdbCalled = true
			return nil, errors.New("should not call")
		}
		deliverHostDomainEvent(t, p, pluginsdk.EventTransferComplete, map[string]any{
			"title": "豆瓣电影", "media_type": "movie", "media_source": "douban", "media_id": "35500000",
			"dest_path": "/media/douban.mkv", "success": true,
		}, "ev-tc-2")
		if tmdbCalled {
			t.Fatal("douban media_id 不应被当作 tmdb_id 查询")
		}
		if msg := hStr(decodeLastBody(t, host)["msg"]); !strings.Contains(msg, "douban:35500000") {
			t.Fatalf("非 TMDB 媒体标识未展示: %s", msg)
		}
	})

	t.Run("download.added title_is_fallback=true 且 tmdbid/size 键与宿主一致", func(t *testing.T) {
		p, host := newP(t, nil)
		// domain 原始载荷参照 adapters.go:5961-6020（title/title_year/tmdbid/size_bytes/type）
		deliverHostDomainEvent(t, p, pluginsdk.EventDownloadAdded, map[string]any{
			"download_hash": "ABCDEF0123456789ABCDEF0123456789ABCDEF01",
			"downloader":    "qb", "site_name": "测试站点", "title": "Clean Title 2026 1080p WEB-DL",
			"title_year": "Clean Title (2026)", "title_is_fallback": true, "type": "movie",
			"tmdbid": 5501, "media_source": "tmdb", "media_id": "5501",
			"torrent_title": "Clean.Title.2026.1080p.WEB-DL", "season_episode": "",
			"size": "2.50 GB", "size_bytes": int64(2684354560), "save_path": "/downloads/movie",
			"subscribe_id": 88,
		}, "ev-dl-1")
		body := decodeLastBody(t, host)
		msg := hStr(body["msg"])
		if body["title"] != "已添加下载任务" || body["category"] != "资源下载" {
			t.Fatalf("download.added 标题分类异常: %v", body)
		}
		// title_is_fallback=true：任务取 title_year，种子行用 raw torrent_title，不重复显示回退 title 为任务名。
		if !strings.Contains(msg, "Clean Title (2026)") || !strings.Contains(msg, "Clean.Title.2026.1080p.WEB-DL") ||
			!strings.Contains(msg, "2.50 GB") || !strings.Contains(msg, "/downloads/movie") {
			t.Fatalf("download.added 正文异常: %s", msg)
		}
	})

	t.Run("download.added 缺失干净片名触发宿主 title_is_fallback 回退", func(t *testing.T) {
		p, host := newP(t, nil)
		deliverHostDomainEvent(t, p, pluginsdk.EventDownloadAdded, map[string]any{
			"download_hash": "deadbeef", "title": "", "title_year": "",
			"torrent_title": "Raw.Torrent.Only.S01E01", "type": "tv",
		}, "ev-dl-2")
		msg := hStr(decodeLastBody(t, host)["msg"])
		if !strings.Contains(msg, "Raw.Torrent.Only.S01E01") || !strings.Contains(msg, "S01E01") {
			t.Fatalf("回退种子标题或季集未展示: %s", msg)
		}
	})

	t.Run("subscribe.matched 使用 title/media_type/tmdb_id/season/torrent_title/site", func(t *testing.T) {
		p, host := newP(t, nil)
		// 宿主 chain/subscribe.go:6435-6446 matchedPayload
		deliverHostDomainEvent(t, p, pluginsdk.EventSubscribeMatched, map[string]any{
			"subscribe_id": 321, "title": "订阅的剧", "year": "2026", "media_type": "tv",
			"tmdb_id": 9988, "season": 2, "torrent_title": "Sub.Show.S02E03.2160p", "site": "站点A",
		}, "ev-sm-1")
		msg := hStr(decodeLastBody(t, host)["msg"])
		if !strings.Contains(msg, "订阅的剧（2026）") || !strings.Contains(msg, "S02") ||
			!strings.Contains(msg, "Sub.Show.S02E03.2160p") || !strings.Contains(msg, "站点A") {
			t.Fatalf("subscribe.matched 正文异常: %s", msg)
		}
	})

	t.Run("subscribe.added 使用 SubscribeLifecycleEventData 的 name/type/tmdbid/state/poster", func(t *testing.T) {
		p, host := newP(t, nil)
		// SubscribeItem 真实 JSON tag 为 name/type/tmdbid/state/poster（不是 title/media_type/tmdb_id）
		deliverHostDomainEvent(t, p, pluginsdk.EventSubscribeAdded, map[string]any{
			"id": 512, "name": "新订阅剧", "year": "2026", "type": "tv", "tmdbid": 7001,
			"season": 1, "state": "N", "poster": "https://image.tmdb.org/t/p/w500/sub_added.jpg",
		}, "ev-sa-1")
		body := decodeLastBody(t, host)
		msg := hStr(body["msg"])
		if body["title"] != "新增订阅" || !strings.Contains(msg, "新订阅剧（2026）") ||
			!strings.Contains(msg, "S01") || !strings.Contains(msg, "新建") || !strings.Contains(msg, "订阅 ID") {
			t.Fatalf("subscribe.added 正文异常: %s", msg)
		}
		// MeoW API 中 imgUrl 是小图标（IconURL/MPIcon），海报图片嵌入富文本 msg HTML 的 <img src>。
		if !strings.Contains(hStr(body["msg"]), "https://image.tmdb.org/t/p/w500/sub_added.jpg") {
			t.Fatalf("subscribe.added poster 未嵌入卡片图片: msg=%s", hStr(body["msg"]))
		}
	})

	t.Run("subscribe.complete 使用 SubscribeLifecycleEventData 且 archive_reason=best_version_timeout (#603)", func(t *testing.T) {
		p, host := newP(t, nil)
		deliverHostDomainEvent(t, p, pluginsdk.EventSubscribeComplete, map[string]any{
			"id": 513, "name": "洗版剧", "year": "2025", "type": "tv", "tmdbid": 7002,
			"season": 2, "state": "R", "archive_reason": "best_version_timeout", "best_version_timeout_days": 15,
		}, "ev-sc-1")
		body := decodeLastBody(t, host)
		msg := hStr(body["msg"])
		if body["title"] != "订阅已完成" || !strings.Contains(msg, "洗版剧") || !strings.Contains(msg, "洗版超时自动归档") {
			t.Fatalf("subscribe.complete 正文异常: %s", msg)
		}
	})

	t.Run("media.scraped 使用 target_path/title/media_type/tmdb_id/season/episode", func(t *testing.T) {
		p, host := newP(t, nil)
		deliverHostDomainEvent(t, p, pluginsdk.EventMediaScraped, map[string]any{
			"target_path": "/media/刮削剧/S02E04.mkv", "title": "刮削剧", "year": "2026",
			"media_type": "tv", "tmdb_id": 6601, "season": 2, "episode": 4,
		}, "ev-ms-1")
		body := decodeLastBody(t, host)
		msg := hStr(body["msg"])
		if body["title"] != "媒体刮削完成" || body["category"] != "媒体服务器" ||
			!strings.Contains(msg, "S02E04") || !strings.Contains(msg, "/media/刮削剧/S02E04.mkv") {
			t.Fatalf("media.scraped 正文异常: %s", msg)
		}
	})

	t.Run("notice.message mtype 为中文/英文别名/插件默认分类及结构化 content", func(t *testing.T) {
		p, host := newP(t, nil)
		// 宿主 buildNoticeMessageEventPayload (app.go:9532-9540)：键为 mtype/userid/username/text/image
		deliverHostDomainEvent(t, p, pluginsdk.EventNoticeMessage, map[string]any{
			"channel": "telegram", "mtype": "订阅", "title": "订阅通知标题", "text": "订阅通知正文",
			"image": "https://image.tmdb.org/t/p/w500/notice.jpg", "link": "https://example.com/item/1",
		}, "ev-nm-1")
		body := decodeLastBody(t, host)
		if body["title"] != "订阅通知标题" || body["category"] != "订阅" ||
			!strings.Contains(hStr(body["msg"]), "订阅通知正文") || body["url"] != "https://example.com/item/1" {
			t.Fatalf("notice.message 正文/链接异常: %v", body)
		}
		if !strings.Contains(hStr(body["msg"]), "https://image.tmdb.org/t/p/w500/notice.jpg") {
			t.Fatalf("notice.message image 未嵌入卡片 HTML: msg=%s", hStr(body["msg"]))
		}
	})
}

// TestHostNoticeCategoryAndFilterContract 验证宿主真实 MType 值与插件 msgtypes/回退矩阵。
func TestHostNoticeCategoryAndFilterContract(t *testing.T) {
	now, _ := fixedClock(t)
	cases := []struct {
		name     string
		mtype    string // 宿主实际写入 payload["mtype"] 的原始字符串
		msgtypes []string
		allowed  bool
	}{
		{"订阅中文命中", "订阅", []string{"订阅"}, true},
		{"订阅英文别名归一", "subscribe", []string{"订阅"}, true},
		{"媒体库通知别名归一媒体服务器", "媒体库通知", []string{"媒体服务器"}, true},
		{"空 mtype 归系统", "", []string{"系统"}, true},
		{"插件默认 MType", "插件", []string{"系统"}, true}, // 宿主 channelAllowsCategory 回退系统
		{"智能体回退系统", "智能体", []string{"系统"}, true},
		{"115风控回退系统", "115风控", []string{"系统"}, true},
		{"手动处理回退系统", "手动处理", []string{"系统"}, true},
		{"插件不回退订阅", "插件", []string{"订阅"}, false},
		{"第三方自定义分类 SAE 回退插件", "SAE自动整理", []string{"插件"}, true},
		{"第三方自定义分类回退系统", "SAE自动整理", []string{"系统"}, true},
		{"第三方自定义分类未勾选插件系统则拦截", "SAE自动整理", []string{"订阅"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ov := map[string]any{
				"enabled": true, "notice_enabled": true, "msgtypes": tc.msgtypes,
				"dedup_enabled": false, "aggregate_enabled": false,
			}
			cfg := mustConfig(t, ov)
			p := newTestPlugin(newFakeHost(), cfg, now)
			// 宿主 notify/send 中插件未传 mtype 时 DomainNotifyAdapter 设为「插件」(capabilities.go:749-753)
			inMType := tc.mtype
			ev, _ := hostSanitizeForContractTest(t, pluginsdk.EventNoticeMessage, map[string]any{
				"mtype": inMType, "title": "分类测试", "text": "正文",
			})
			parsed := parseNotice(ev)
			if got := p.shouldHandleEvent(cfg, pluginsdk.PluginEvent{Type: pluginsdk.EventNoticeMessage, Payload: ev}); got != tc.allowed {
				t.Fatalf("mtype=%q 解析分类=%q categoryAllowed=%v, want %v", tc.mtype, parsed.MType, got, tc.allowed)
			}
		})
	}
}

// TestHostEventEnvelopeAndMetadataRecheck 验证 PluginEvent 信封字段与 metadata:read 动态复查。
func TestHostEventEnvelopeAndMetadataRecheck(t *testing.T) {
	// 宿主 convertDomainEvent 输出字段名与 SDK PluginEvent JSON tag 一致（id/seq/type/primary_key/source/trace_id/timestamp/payload）。
	ts := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	raw := map[string]any{
		"id": "evt-uuid-1", "seq": 42, "type": "notice.message", "primary_key": "标题",
		"source": "core", "trace_id": "trace-1", "timestamp": ts,
		"payload": map[string]any{"mtype": "系统", "title": "标题", "text": "正文"},
	}
	b, _ := json.Marshal(raw)
	var ev pluginsdk.PluginEvent
	if err := json.Unmarshal(b, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.ID != "evt-uuid-1" || ev.Seq != 42 || ev.Type != "notice.message" || ev.PrimaryKey != "标题" || !ev.Timestamp.Equal(ts) {
		t.Fatalf("PluginEvent 信封解析不匹配: %+v", ev)
	}

	// metadata:read 动态复查：初始 granted 快照不含 metadata:read，宿主补授后 refreshCapabilities 拉取 /host/v1/capabilities 成功再调 GetTMDBMetadata。
	now, _ := fixedClock(t)
	p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": true, "dedup_enabled": false, "aggregate_enabled": false}, now)
	p.granted = map[string]bool{pluginsdk.PermNetFetch: true} // 旧快照显式缺失 metadata:read
	host.caps = defaultCaps()
	capsCallsBefore := host.capsCalls
	tmdbCalls := 0
	host.tmdbFn = func(mediaType string, tmdbID int, language string) (*pluginsdk.TMDBMetadataResponse, error) {
		tmdbCalls++
		if mediaType != "tv" || tmdbID != 12345 || language != "zh-CN" {
			return nil, errors.New("bad tmdb args")
		}
		return &pluginsdk.TMDBMetadataResponse{
			MediaType: "tv", VoteAverage: 8.6, Genres: []string{"剧情"}, Overview: "精彩剧情简介",
			PosterPath: "/poster_abc.jpg", Status: "Returning Series",
		}, nil
	}
	deliverHostDomainEvent(t, p, pluginsdk.EventTransferComplete, map[string]any{
		"title": "剧集X", "media_type": "tv", "tmdb_id": 12345, "season": 1, "episode": 2, "success": true,
	}, "ev-meta-1")
	if tmdbCalls != 1 || host.capsCalls <= capsCallsBefore {
		t.Fatalf("metadata 权限动态复查或补查未执行: tmdbCalls=%d capsCallsDelta=%d", tmdbCalls, host.capsCalls-capsCallsBefore)
	}
	msg := hStr(decodeLastBody(t, host)["msg"])
	if !strings.Contains(msg, "8.6/10") || !strings.Contains(msg, "精彩剧情简介") {
		t.Fatalf("补查 TMDB 元数据未写入卡片: %s", msg)
	}
}

// TestHostNetFetch413AndPolicyContract 验证宿主 NetFetch 非 2xx 返回 NetFetchResponse 而非 Go error，
// 413 降级链正常触发；而宿主 SSRF 策略拒绝（HTTP 403 + policy header → ErrPolicyBlocked）不进入降级重试。
func TestHostNetFetch413AndPolicyContract(t *testing.T) {
	now, _ := fixedClock(t)
	t.Run("HTTP 413 返回 NetFetchResponse 触发降级档位", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		p.features[pluginsdk.HostFeatureNetFetchNoRedirect] = true
		host.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
			// 宿主 pluginNetFetchAdapter.NetFetch 对 413 返回 &NetFetchResponse{StatusCode:413, Body:...}, nil（HTTP 200 桥响应）。
			return &pluginsdk.NetFetchResponse{StatusCode: http.StatusRequestEntityTooLarge, Body: `{"status":413,"data":false}`}, nil
		}
		card := buildCard(p.config(), testInput(p.config(), now()))
		out := p.deliverCard(context.Background(), p.config(), card, false)
		if out.OK || host.fetchCount() < 2 || out.Tier != "compact" {
			t.Fatalf("HTTP 413 应触发降级到更小档位，实际 fetches=%d out=%+v", host.fetchCount(), out)
		}
		for _, r := range host.fetches {
			if r.FollowRedirects == nil || *r.FollowRedirects {
				t.Fatal("具备 net.fetch.no_redirect.v1 时 FollowRedirects 应为 false")
			}
		}
	})

	t.Run("业务码 413 status=413 data=false 触发降级而裸 status=413 不触发", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		host.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
			return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"status":413,"data":false}`}, nil
		}
		card := buildCard(p.config(), testInput(p.config(), now()))
		out := p.deliverCard(context.Background(), p.config(), card, false)
		if out.OK || host.fetchCount() < 2 || out.Source != "业务码" {
			t.Fatalf("业务码 413 data:false 应触发降级: fetches=%d out=%+v", host.fetchCount(), out)
		}

		p2, host2 := newReadyPlugin(t, nil, now)
		host2.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
			return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"status":413,"data":true}`}, nil
		}
		out2 := p2.deliverCard(context.Background(), p2.config(), buildCard(p2.config(), testInput(p2.config(), now())), false)
		if out2.OK || host2.fetchCount() != 1 || !out2.Uncertain {
			t.Fatalf("data:true 裸 status=413 不应触发降级: fetches=%d out=%+v", host2.fetchCount(), out2)
		}
	})

	t.Run("SSRF 策略拒绝 ErrPolicyBlocked 不降级不标未确认且提示清晰", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{"server": "http://192.168.1.20:8080"}, now)
		host.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
			// 宿主 writeBridgePolicyDenied → HTTP 403 + X-MP-Host-Reject-Reason: policy → SDK hostPolicyBlockedError（同时 Is ErrForbidden）
			return nil, fmt.Errorf("%w: %w: SSRF 安全策略拦截：禁止访问本机或内网域名", pluginsdk.ErrPolicyBlocked, pluginsdk.ErrForbidden)
		}
		card := buildCard(p.config(), testInput(p.config(), now()))
		out := p.deliverCard(context.Background(), p.config(), card, false)
		if out.OK || out.Uncertain || host.fetchCount() != 1 {
			t.Fatalf("策略拒绝不应进入 413 降级或标未确认: fetches=%d out=%+v", host.fetchCount(), out)
		}
		if !strings.Contains(out.Detail, "内网") || !strings.Contains(out.Detail, "安全策略") {
			t.Fatalf("策略拒绝提示不清晰: %s", out.Detail)
		}
	})
}

// TestServeProxyAndActionRoundtripOverHostProxyEnvelope 模拟宿主透明代理剥离前缀与 Action 路由回包。
func TestServeProxyAndActionRoundtripOverHostProxyEnvelope(t *testing.T) {
	now, _ := fixedClock(t)
	p, host := newReadyPlugin(t, map[string]any{"dedup_window": 123, "aggregate_window": 45}, now)
	// 模拟 UI 仅提交部分开关字段（collectConfig 仅含 20 个可见字段中的 enabled），后端 merge p.config() 保留 dedup_* 等隐藏键。
	rr := httptest.NewRecorder()
	p.ServeProxyHTTP(rr, httptest.NewRequest(http.MethodPost, "/config", strings.NewReader(`{"enabled":false}`)))
	var env map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &env); err != nil || env["success"] != true {
		t.Fatalf("/config 代理保存失败: %v %s", err, rr.Body.String())
	}
	cfg := p.config()
	if cfg.Enabled || cfg.DedupWindow != 123 || cfg.AggregateWindow != 45 || !cfg.AggregateEnabled {
		t.Fatalf("部分字段保存覆盖了隐藏配置: %+v", cfg)
	}
	if host.savedConfig["dedup_window"] == nil || hI64(host.savedConfig["dedup_window"]) != 123 {
		t.Fatalf("ConfigSave 未包含 dedup_window: %v", host.savedConfig)
	}

	// 校验 state / options / overview / history 代理响应均为 {success:true,data:...}
	for _, path := range []string{"/state", "/overview", "/history", "/options"} {
		rec := httptest.NewRecorder()
		p.ServeProxyHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != 200 || body["success"] != true || body["data"] == nil {
			t.Fatalf("GET %s 回包异常: %d %s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestSaveConfigTestFailedMarkerVsSaveFailure(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()

	// 1) 保存本身失败（昵称非法）：不得带 test_failed 标记
	p, _ := newReadyPlugin(t, nil, now)
	bad := okJSON(t, p.HandleAction(ctx, actionReq("/config", "POST", map[string]any{"nickname": "a/b", "test_on_save": true})))
	if bad["success"] != false {
		t.Fatalf("非法昵称应返回 success=false: %v", bad)
	}
	if bd, ok := bad["data"].(map[string]any); ok && bd["test_failed"] == true {
		t.Fatalf("保存校验失败不应标记 test_failed: %v", bd)
	}

	// 2) 保存成功但测试推送失败：success=false 且 data.test_failed=true，且 test_on_save 已复位
	p2, host := newReadyPlugin(t, nil, now)
	host.fetchFn = func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 404, Body: "no device"}, nil
	}
	out := okJSON(t, p2.HandleAction(ctx, actionReq("/config", "POST", map[string]any{
		"enabled": true, "nickname": "tester", "test_on_save": true,
	})))
	if out["success"] != false {
		t.Fatalf("测试失败应 success=false: %v", out)
	}
	d, ok := out["data"].(map[string]any)
	if !ok || d["test_failed"] != true || d["saved"] != true {
		t.Fatalf("已保存测试失败必须携带 test_failed=true: %v", out["data"])
	}
	if d["test_on_save"] != false || p2.config().TestOnSave {
		t.Fatalf("test_on_save 应已复位: %v", d["test_on_save"])
	}
}
