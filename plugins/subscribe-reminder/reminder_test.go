package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func testNow() time.Time {
	return time.Date(2026, 12, 29, 10, 30, 0, 0, time.UTC)
}

const testDate = "2026-12-29"

func TestTVReminderUsesConvertedIdentityAndEpisodeGroup(t *testing.T) {
	f := newFakeHost()
	f.convertFn = func(req pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
		return &pluginsdk.MediaCandidate{TMDBID: 1399}, nil
	}
	f.episodesFn = func(id int, opts pluginsdk.TMDBTVEpisodesOptions) (*pluginsdk.TMDBTVEpisodesResponse, error) {
		season := 2
		episodes := []pluginsdk.TMDBEpisodeItem{
			{SeasonNumber: 2, EpisodeNumber: 4, AirDate: testDate},
			{SeasonNumber: 2, EpisodeNumber: 3, AirDate: testDate + "T00:00:00"},
			{SeasonNumber: 2, EpisodeNumber: 5, AirDate: "2099-01-01"},
		}
		return &pluginsdk.TMDBTVEpisodesResponse{
			TMDBID:       id,
			Season:       &season,
			EpisodeGroup: opts.EpisodeGroup,
			Seasons: []pluginsdk.TMDBSeasonEpisodes{{
				SeasonNumber: 2,
				Name:         "篇二",
				Episodes:     episodes,
			}},
			Episodes: episodes,
		}, nil
	}
	logs := capturePluginLogs(t)
	p := newTestPlugin(f, testNow())
	p.cfg = DefaultConfig()

	sub := &pluginsdk.SubscribeItem{
		Name:         "示例剧",
		Year:         "2026",
		Type:         mediaTypeTV,
		MediaSource:  "douban",
		MediaID:      "34912145",
		Season:       intPtr(2),
		EpisodeGroup: " 5e9f63150020110018a0c7f2 ",
		Backdrop:     "tv-backdrop.jpg",
		Poster:       "tv-poster.jpg",
	}
	item, err := p.tvReminder(context.Background(), f, sub, testDate)
	if err != nil {
		t.Fatalf("tvReminder 返回错误: %v", err)
	}
	if item == nil {
		t.Fatal("应返回当天播出集数")
	}
	if item.Name != "示例剧 (2026)" || item.Season != "S02" || item.Episode != "E03-E04" || item.Image != "tv-backdrop.jpg" {
		t.Fatalf("提醒项不符合上游格式: %#v", item)
	}

	converts := f.convertRequests()
	if len(converts) != 1 {
		t.Fatalf("非 TMDB 身份应转换一次，实际 %d 次", len(converts))
	}
	convert := converts[0]
	if convert.Source != "douban" || convert.MediaID != "34912145" || convert.Type != mediaTypeTV || convert.TargetSource != "tmdb" {
		t.Fatalf("转换请求参数不正确: %#v", convert)
	}
	if convert.Season == nil || *convert.Season != 2 {
		t.Fatalf("电视剧转换必须携带订阅季号（上游 season=2）: %#v", convert)
	}

	epCalls := f.episodeRequests()
	if len(epCalls) != 1 || epCalls[0].ID != 1399 || epCalls[0].Season == nil || *epCalls[0].Season != 2 {
		t.Fatalf("季集请求参数不正确: %#v", epCalls)
	}
	if epCalls[0].EpisodeGroup != "5e9f63150020110018a0c7f2" {
		t.Fatalf("应把 trim 后的 episode_group 传给宿主: %q", epCalls[0].EpisodeGroup)
	}
	if len(f.tmdbMetaRequests()) != 0 {
		t.Fatalf("电视剧提醒不应查询电影元数据")
	}
	for _, entry := range logs.entries() {
		if strings.Contains(entry.Msg, "episode_group") || strings.Contains(entry.Msg, "#534") {
			t.Fatalf("v1.0.17 宿主已支持 episode_group，不应再输出 #534/降级 WARN: %#v", entry)
		}
	}
}

func TestTVReminderTMDBDirectAndSingleEpisodeText(t *testing.T) {
	f := newFakeHost()
	f.convertFn = func(req pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
		return nil, errors.New("TMDB 身份不应调用 ConvertMediaIdentity")
	}
	f.episodesFn = func(_ int, opts pluginsdk.TMDBTVEpisodesOptions) (*pluginsdk.TMDBTVEpisodesResponse, error) {
		season := 0
		return &pluginsdk.TMDBTVEpisodesResponse{
			Season: &season,
			Episodes: []pluginsdk.TMDBEpisodeItem{
				{SeasonNumber: 0, EpisodeNumber: 1, AirDate: testDate + "T00:00:00"},
			},
		}, nil
	}
	p := newTestPlugin(f, testNow())
	p.cfg = DefaultConfig()
	sub := &pluginsdk.SubscribeItem{
		Name: "特别篇", Year: "", Type: mediaTypeTV,
		MediaSource: "tmdb", MediaID: "1399", Season: intPtr(0),
		EpisodeGroup: "   ", Poster: "special.jpg",
	}
	item, err := p.tvReminder(context.Background(), f, sub, testDate)
	if err != nil {
		t.Fatalf("tvReminder 返回错误: %v", err)
	}
	if item == nil || item.Name != "特别篇" || item.Season != "S00" || item.Episode != "E01" || item.Image != "special.jpg" {
		t.Fatalf("单集/S00 提醒项不正确: %#v", item)
	}
	if len(f.convertRequests()) != 0 {
		t.Fatal("TMDB 身份不应调用 ConvertMediaIdentity 转换")
	}
	epCalls := f.episodeRequests()
	if len(epCalls) != 1 || epCalls[0].ID != 1399 || epCalls[0].Season == nil || *epCalls[0].Season != 0 {
		t.Fatalf("S00 季集请求参数不正确: %#v", epCalls)
	}
	if epCalls[0].EpisodeGroup != "" {
		t.Fatalf("未配置 episode_group 时应省略分组参数: %q", epCalls[0].EpisodeGroup)
	}
}

func TestTVReminderSkipsMissingEpisodeNumber(t *testing.T) {
	f := newFakeHost()
	f.episodesFn = func(_ int, _ pluginsdk.TMDBTVEpisodesOptions) (*pluginsdk.TMDBTVEpisodesResponse, error) {
		season := 1
		return &pluginsdk.TMDBTVEpisodesResponse{
			Season: &season,
			Episodes: []pluginsdk.TMDBEpisodeItem{
				{SeasonNumber: 1, EpisodeNumber: 0, AirDate: testDate},
				{SeasonNumber: 1, EpisodeNumber: 2, AirDate: testDate},
			},
		}, nil
	}
	p := newTestPlugin(f, testNow())
	sub := &pluginsdk.SubscribeItem{
		Name: "缺集号", Year: "2026", Type: mediaTypeTV,
		MediaSource: "themoviedb", MediaID: "100", Season: intPtr(1),
	}
	item, err := p.tvReminder(context.Background(), f, sub, testDate)
	if err != nil {
		t.Fatalf("tvReminder 返回错误: %v", err)
	}
	if item == nil || item.Episode != "E02" {
		t.Fatalf("缺少 episode_number 的集应跳过，仅保留 E02: %#v", item)
	}
}

func TestTVReminderDedupesAndSortsEpisodeNumbers(t *testing.T) {
	f := newFakeHost()
	f.episodesFn = func(_ int, _ pluginsdk.TMDBTVEpisodesOptions) (*pluginsdk.TMDBTVEpisodesResponse, error) {
		season := 2
		return &pluginsdk.TMDBTVEpisodesResponse{
			Season: &season,
			Episodes: []pluginsdk.TMDBEpisodeItem{
				{SeasonNumber: 2, EpisodeNumber: 5, AirDate: testDate},
				{SeasonNumber: 2, EpisodeNumber: 3, AirDate: testDate},
				{SeasonNumber: 2, EpisodeNumber: 3, AirDate: testDate + "T00:00:00"},
				{SeasonNumber: 2, EpisodeNumber: 4, AirDate: testDate},
				{SeasonNumber: 2, EpisodeNumber: 9, AirDate: "2099-01-01"},
			},
		}, nil
	}
	p := newTestPlugin(f, testNow())
	sub := &pluginsdk.SubscribeItem{
		Name: "去重排序", Type: mediaTypeTV, MediaSource: "themoviedb", MediaID: "100", Season: intPtr(2),
	}
	item, err := p.tvReminder(context.Background(), f, sub, testDate)
	if err != nil {
		t.Fatalf("tvReminder 返回错误: %v", err)
	}
	if item == nil || item.Season != "S02" || item.Episode != "E03-E05" {
		t.Fatalf("集号应去重排序后合并为 E03-E05: %#v", item)
	}
}

// TestTVReminderConversionUsesGenericPathWithSeason covers host #536 and #551:
// IMDB, built-in non-TMDB sources and dynamic MediaSources all go through
// ConvertMediaIdentity with the subscription season (no IMDB special case, no
// manual MatchTMDBMetadata fallback).
func TestTVReminderConversionUsesGenericPathWithSeason(t *testing.T) {
	for _, source := range []string{"douban", "bangumi", "anilist", "tvdb", "imdb", "acmevideo"} {
		t.Run(source, func(t *testing.T) {
			f := newFakeHost()
			f.convertFn = func(req pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
				return &pluginsdk.MediaCandidate{TMDBID: 1399, Type: mediaTypeTV}, nil
			}
			f.episodesFn = func(id int, _ pluginsdk.TMDBTVEpisodesOptions) (*pluginsdk.TMDBTVEpisodesResponse, error) {
				season := 2
				return &pluginsdk.TMDBTVEpisodesResponse{
					Season:   &season,
					Episodes: []pluginsdk.TMDBEpisodeItem{{SeasonNumber: 2, EpisodeNumber: 5, AirDate: testDate}},
				}, nil
			}
			p := newTestPlugin(f, testNow())
			sub := &pluginsdk.SubscribeItem{
				Name: "示例剧", Year: "2026", Type: mediaTypeTV,
				MediaSource: source, MediaID: "34912145", Season: intPtr(2),
			}
			item, err := p.tvReminder(context.Background(), f, sub, testDate)
			if err != nil {
				t.Fatalf("tvReminder 返回错误: %v", err)
			}
			if item == nil || item.Episode != "E05" || item.Season != "S02" {
				t.Fatalf("转换后的提醒项不正确: %#v", item)
			}
			converts := f.convertRequests()
			if len(converts) != 1 {
				t.Fatalf("应调用一次 ConvertMediaIdentity，实际 %d 次", len(converts))
			}
			got := converts[0]
			if got.Source != source || got.MediaID != "34912145" || got.TargetSource != "tmdb" || got.Type != mediaTypeTV {
				t.Fatalf("转换请求参数不正确: %#v", got)
			}
			if got.Season == nil || *got.Season != 2 {
				t.Fatalf("转换请求必须携带订阅季号: %#v", got)
			}
			calls := f.episodeRequests()
			if len(calls) != 1 || calls[0].ID != 1399 {
				t.Fatalf("应使用转换得到的 TMDB ID 1399: %#v", calls)
			}
		})
	}
}

func TestTVReminderConversionErrorClassification(t *testing.T) {
	t.Run("unsupported capability warns and skips (including imdb)", func(t *testing.T) {
		f := newFakeHost()
		f.convertFn = func(pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
			return nil, fmt.Errorf("%w: 来源 imdb 没有可用转换", pluginsdk.ErrUnsupportedCapability)
		}
		logs := capturePluginLogs(t)
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{
			Name: "IMDB 剧", Type: mediaTypeTV, MediaSource: "imdb", MediaID: "tt0944947", Season: intPtr(1),
		}
		item, err := p.tvReminder(context.Background(), f, sub, testDate)
		if err != nil || item != nil {
			t.Fatalf("无效身份应 WARN 跳过而不是逐条失败: item=%#v err=%v", item, err)
		}
		if len(f.episodeRequests()) != 0 {
			t.Fatal("无效身份不应查询季集")
		}
		if !logs.has("WARN", "无法转换为有效 TMDB 身份") {
			t.Fatalf("应记录无效身份 WARN: %#v", logs.entries())
		}
		if logs.has("ERROR", "更新查询失败") {
			t.Fatalf("无效身份不应走逐条失败路径: %#v", logs.entries())
		}
		for _, entry := range logs.entries() {
			if strings.Contains(entry.Msg, "#536") || strings.Contains(entry.Msg, "IMDB 身份转换") {
				t.Fatalf("不应再有 IMDB 专属错误/Issue 文案: %#v", entry)
			}
			if _, ok := entry.Fields["host_issue"]; ok {
				t.Fatalf("不应再写 host_issue 字段: %#v", entry)
			}
		}
	})

	t.Run("plain conversion error is a per-subscription failure", func(t *testing.T) {
		f := newFakeHost()
		f.convertFn = func(pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
			return nil, errors.New("metadata gateway unavailable")
		}
		logs := capturePluginLogs(t)
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{
			Name: "转换异常剧", Type: mediaTypeTV, MediaSource: "tvdb", MediaID: "81189", Season: intPtr(1),
		}
		item, err := p.tvReminder(context.Background(), f, sub, testDate)
		if err == nil || item != nil {
			t.Fatalf("非无效身份的转换异常应返回逐条错误: item=%#v err=%v", item, err)
		}
		if !strings.Contains(err.Error(), "电视剧媒体身份转换失败") || !strings.Contains(err.Error(), "tvdb") {
			t.Fatalf("转换错误应包含来源与上下文: %v", err)
		}
		if len(f.episodeRequests()) != 0 {
			t.Fatal("转换异常不应查询季集")
		}
		if logs.has("WARN", "无法转换为有效 TMDB 身份") {
			t.Fatalf("宿主机异常不应被归为无效身份 WARN: %#v", logs.entries())
		}
	})

	t.Run("dynamic source unsupported warns and skips", func(t *testing.T) {
		f := newFakeHost()
		f.convertFn = func(pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
			return nil, fmt.Errorf("%w: 未找到处理动态来源 acmevideo 的转换插件", pluginsdk.ErrUnsupportedCapability)
		}
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{
			Name: "动态来源剧", Type: mediaTypeTV, MediaSource: "acmevideo", MediaID: "123", Season: intPtr(1),
		}
		item, err := p.tvReminder(context.Background(), f, sub, testDate)
		if err != nil || item != nil {
			t.Fatalf("无可转换动态来源应 WARN 跳过: item=%#v err=%v", item, err)
		}
		if len(f.convertRequests()) != 1 || f.convertRequests()[0].Source != "acmevideo" {
			t.Fatalf("动态来源转换请求不正确: %#v", f.convertRequests())
		}
		if len(f.episodeRequests()) != 0 {
			t.Fatal("动态来源无转换结果时不应查询季集")
		}
	})
}

func TestTVReminderFailClosedPaths(t *testing.T) {
	t.Run("no season silently skips", func(t *testing.T) {
		f := newFakeHost()
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{Name: "电影订阅", Type: mediaTypeTV, MediaSource: "themoviedb", MediaID: "100"}
		item, err := p.tvReminder(context.Background(), f, sub, testDate)
		if err != nil || item != nil {
			t.Fatalf("无季号应静默跳过: item=%#v err=%v", item, err)
		}
		if len(f.convertRequests()) != 0 || len(f.episodeRequests()) != 0 {
			t.Fatal("无季号不应调用宿主")
		}
	})
	t.Run("missing identity skips without host calls", func(t *testing.T) {
		f := newFakeHost()
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{Name: "无身份", Type: mediaTypeTV, MediaSource: "", MediaID: "", Season: intPtr(1)}
		item, err := p.tvReminder(context.Background(), f, sub, testDate)
		if err != nil || item != nil {
			t.Fatalf("缺少身份应跳过: item=%#v err=%v", item, err)
		}
		if len(f.convertRequests()) != 0 || len(f.episodeRequests()) != 0 {
			t.Fatal("缺少身份不应调用宿主")
		}
	})
	t.Run("invalid tmdb media id skips with warning", func(t *testing.T) {
		f := newFakeHost()
		logs := capturePluginLogs(t)
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{Name: "坏 TMDB", Type: mediaTypeTV, MediaSource: "themoviedb", MediaID: "abc", Season: intPtr(1)}
		item, err := p.tvReminder(context.Background(), f, sub, testDate)
		if err != nil || item != nil {
			t.Fatalf("非法 TMDB ID 应跳过: item=%#v err=%v", item, err)
		}
		if len(f.convertRequests()) != 0 || len(f.episodeRequests()) != 0 {
			t.Fatal("非法 TMDB ID 不应调用宿主")
		}
		if !logs.has("WARN", "无法转换为有效 TMDB 身份") {
			t.Fatalf("非法 TMDB ID 应按上游 WARN 跳过: %#v", logs.entries())
		}
	})
	t.Run("conversion without tmdb id warns and skips", func(t *testing.T) {
		f := newFakeHost()
		f.convertFn = func(pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
			return &pluginsdk.MediaCandidate{TMDBID: 0}, nil
		}
		logs := capturePluginLogs(t)
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{Name: "无法转换", Type: mediaTypeTV, MediaSource: "tvdb", MediaID: "81189", Season: intPtr(1)}
		item, err := p.tvReminder(context.Background(), f, sub, testDate)
		if err != nil || item != nil {
			t.Fatalf("转换无有效 TMDB ID 应跳过: item=%#v err=%v", item, err)
		}
		if len(f.convertRequests()) != 1 {
			t.Fatalf("应尝试转换一次，实际 %d", len(f.convertRequests()))
		}
		if len(f.episodeRequests()) != 0 {
			t.Fatal("转换失败不应查询季集")
		}
		if !logs.has("WARN", "无法转换为有效 TMDB 身份") {
			t.Fatalf("空候选应按上游记录无效身份 WARN: %#v", logs.entries())
		}
	})
	t.Run("nil candidate warns and skips", func(t *testing.T) {
		f := newFakeHost()
		f.convertFn = func(pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
			return nil, nil
		}
		logs := capturePluginLogs(t)
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{Name: "无候选", Type: mediaTypeTV, MediaSource: "tvdb", MediaID: "81189", Season: intPtr(1)}
		item, err := p.tvReminder(context.Background(), f, sub, testDate)
		if err != nil || item != nil {
			t.Fatalf("空候选应 WARN 跳过: item=%#v err=%v", item, err)
		}
		if !logs.has("WARN", "无法转换为有效 TMDB 身份") {
			t.Fatalf("空候选应记录无效身份 WARN: %#v", logs.entries())
		}
	})
}

func TestEpisodesForSeasonHandlesHostResponseShapes(t *testing.T) {
	season2 := 2
	ep := func(season, number int) pluginsdk.TMDBEpisodeItem {
		return pluginsdk.TMDBEpisodeItem{SeasonNumber: season, EpisodeNumber: number}
	}
	t.Run("seasons array match first", func(t *testing.T) {
		resp := &pluginsdk.TMDBTVEpisodesResponse{
			Episodes: []pluginsdk.TMDBEpisodeItem{ep(1, 1), ep(2, 2)},
			Seasons: []pluginsdk.TMDBSeasonEpisodes{
				{SeasonNumber: 1, Episodes: []pluginsdk.TMDBEpisodeItem{ep(1, 1)}},
				{SeasonNumber: 2, Episodes: []pluginsdk.TMDBEpisodeItem{ep(2, 2), ep(2, 3)}},
			},
		}
		got := episodesForSeason(resp, 2)
		if len(got) != 2 || got[0].EpisodeNumber != 2 || got[1].EpisodeNumber != 3 {
			t.Fatalf("应从 Seasons 取指定季: %#v", got)
		}
	})
	t.Run("single season flat response", func(t *testing.T) {
		resp := &pluginsdk.TMDBTVEpisodesResponse{
			Season:   &season2,
			Episodes: []pluginsdk.TMDBEpisodeItem{ep(2, 1), ep(2, 2)},
		}
		if got := episodesForSeason(resp, 2); len(got) != 2 {
			t.Fatalf("单季扁平响应应全部返回: %#v", got)
		}
	})
	t.Run("flat response filters by season number", func(t *testing.T) {
		resp := &pluginsdk.TMDBTVEpisodesResponse{
			Episodes: []pluginsdk.TMDBEpisodeItem{ep(1, 1), ep(2, 2)},
		}
		got := episodesForSeason(resp, 2)
		if len(got) != 1 || got[0].EpisodeNumber != 2 {
			t.Fatalf("应按季号过滤: %#v", got)
		}
	})
	t.Run("missing season numbers tolerated", func(t *testing.T) {
		resp := &pluginsdk.TMDBTVEpisodesResponse{
			Episodes: []pluginsdk.TMDBEpisodeItem{{EpisodeNumber: 1}, {EpisodeNumber: 2}},
		}
		if got := episodesForSeason(resp, 2); len(got) != 2 {
			t.Fatalf("宿主未填季号时应回退整表: %#v", got)
		}
	})
	t.Run("grouped response uses matched group season entry", func(t *testing.T) {
		// Host grouped query with season=2 returns only the group's season 2:
		// Season, EpisodeGroup, Seasons[season_number=2] and flat Episodes.
		resp := &pluginsdk.TMDBTVEpisodesResponse{
			Season:       &season2,
			EpisodeGroup: "5e9f63150020110018a0c7f2",
			Seasons: []pluginsdk.TMDBSeasonEpisodes{{
				SeasonNumber: 2,
				Episodes:     []pluginsdk.TMDBEpisodeItem{ep(2, 4), ep(2, 5)},
			}},
			Episodes: []pluginsdk.TMDBEpisodeItem{ep(2, 4), ep(2, 5)},
		}
		got := episodesForSeason(resp, 2)
		if len(got) != 2 || got[0].EpisodeNumber != 4 || got[1].EpisodeNumber != 5 {
			t.Fatalf("分组响应应返回分组季的准确集号: %#v", got)
		}
	})
	t.Run("grouped season entry wins over mismatched episode season numbers", func(t *testing.T) {
		// Group renumbering may yield episodes whose season_number differs from
		// the requested season; the host filters by the group's season entry, so
		// the matched Seasons entry must be returned as-is.
		resp := &pluginsdk.TMDBTVEpisodesResponse{
			Season:       &season2,
			EpisodeGroup: "5e9f63150020110018a0c7f2",
			Seasons: []pluginsdk.TMDBSeasonEpisodes{{
				SeasonNumber: 2,
				Episodes:     []pluginsdk.TMDBEpisodeItem{ep(1, 2), ep(1, 3)},
			}},
			Episodes: []pluginsdk.TMDBEpisodeItem{ep(1, 2), ep(1, 3)},
		}
		got := episodesForSeason(resp, 2)
		if len(got) != 2 || got[0].EpisodeNumber != 2 || got[1].EpisodeNumber != 3 {
			t.Fatalf("分组响应应按 Seasons 条目返回，不因单集季号不同而丢弃: %#v", got)
		}
	})
}

func TestReleaseDateFromTMDBPrefersStructuredField(t *testing.T) {
	cases := []struct {
		name string
		meta *pluginsdk.TMDBMetadataResponse
		want string
	}{
		{
			name: "structured release date preferred over raw",
			meta: &pluginsdk.TMDBMetadataResponse{
				ReleaseDate: testDate,
				Raw:         map[string]any{"release_date": "2026-12-30"},
			},
			want: testDate,
		},
		{
			name: "empty structured field falls back to raw release_date",
			meta: &pluginsdk.TMDBMetadataResponse{
				Raw: map[string]any{"release_date": testDate},
			},
			want: testDate,
		},
		{
			name: "blank structured field falls back to raw release_date",
			meta: &pluginsdk.TMDBMetadataResponse{
				ReleaseDate: "   ",
				Raw:         map[string]any{"release_date": testDate},
			},
			want: testDate,
		},
		{
			name: "empty first raw key falls back to releaseDate alias",
			meta: &pluginsdk.TMDBMetadataResponse{
				Raw: map[string]any{"release_date": "", "releaseDate": testDate},
			},
			want: testDate,
		},
		{
			name: "ReleaseDate alias",
			meta: &pluginsdk.TMDBMetadataResponse{
				Raw: map[string]any{"release_date": "  ", "ReleaseDate": testDate},
			},
			want: testDate,
		},
		{
			name: "premiere_date alias",
			meta: &pluginsdk.TMDBMetadataResponse{
				Raw: map[string]any{"release_date": nil, "premiere_date": testDate},
			},
			want: testDate,
		},
		{
			name: "non string raw values ignored",
			meta: &pluginsdk.TMDBMetadataResponse{
				Raw: map[string]any{"release_date": 20261229, "releaseDate": testDate},
			},
			want: testDate,
		},
		{
			name: "nil metadata",
			meta: nil,
			want: "",
		},
		{
			name: "no date fields",
			meta: &pluginsdk.TMDBMetadataResponse{TMDBID: 550},
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := releaseDateFromTMDB(tc.meta); got != tc.want {
				t.Fatalf("releaseDateFromTMDB = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMovieReminderReleaseDateSources(t *testing.T) {
	t.Run("douban release date with T suffix", func(t *testing.T) {
		f := newFakeHost()
		f.doubanFn = func(doubanID, mediaType string) (*pluginsdk.DoubanMetadataResponse, error) {
			return &pluginsdk.DoubanMetadataResponse{
				DoubanID: doubanID, MediaType: mediaType, ReleaseDate: testDate + "T00:00:00",
			}, nil
		}
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{
			Name: "示例电影", Year: "2026", Type: mediaTypeMovie,
			MediaSource: "douban", MediaID: "1292052", Poster: "movie-poster.jpg",
		}
		item, err := p.movieReminder(context.Background(), f, sub, testDate)
		if err != nil {
			t.Fatalf("movieReminder 返回错误: %v", err)
		}
		if item == nil || item.Name != "示例电影 (2026)" || item.Image != "movie-poster.jpg" {
			t.Fatalf("豆瓣电影提醒项不正确: %#v", item)
		}
		calls := f.doubanRequests()
		if len(calls) != 1 || calls[0] != "movie" {
			t.Fatalf("豆瓣查询参数不正确: %#v", calls)
		}
		if len(f.tmdbMetaRequests()) != 0 || len(f.convertRequests()) != 0 {
			t.Fatal("豆瓣身份不应再走 TMDB/转换")
		}
	})
	t.Run("douban other date skips", func(t *testing.T) {
		f := newFakeHost()
		f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
			return &pluginsdk.DoubanMetadataResponse{ReleaseDate: "2026-12-30"}, nil
		}
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{Name: "未上映", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}
		item, err := p.movieReminder(context.Background(), f, sub, testDate)
		if err != nil || item != nil {
			t.Fatalf("非当天上映应跳过: item=%#v err=%v", item, err)
		}
	})
	t.Run("douban empty release date silently skips", func(t *testing.T) {
		f := newFakeHost()
		f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
			return &pluginsdk.DoubanMetadataResponse{}, nil
		}
		logs := capturePluginLogs(t)
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{Name: "无日期", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}
		item, err := p.movieReminder(context.Background(), f, sub, testDate)
		if err != nil || item != nil {
			t.Fatalf("缺失日期应静默跳过: item=%#v err=%v", item, err)
		}
		if len(f.tmdbMetaRequests()) != 0 || len(f.convertRequests()) != 0 {
			t.Fatal("不得用 TMDB 数据伪造豆瓣日期")
		}
		if len(logs.entries()) != 0 {
			t.Fatalf("上游对缺少上映日期静默跳过，不应输出 WARN: %#v", logs.entries())
		}
	})
	t.Run("douban error and rate limit are per-subscription failures", func(t *testing.T) {
		cases := []struct {
			name    string
			resp    *pluginsdk.DoubanMetadataResponse
			wantSub string
		}{
			{"api error", &pluginsdk.DoubanMetadataResponse{Error: "豆瓣接口错误"}, "豆瓣接口错误"},
			{"rate limited", &pluginsdk.DoubanMetadataResponse{Error: "too many requests", RateLimited: true}, "豆瓣接口限流"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				f := newFakeHost()
				f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
					return tc.resp, nil
				}
				p := newTestPlugin(f, testNow())
				sub := &pluginsdk.SubscribeItem{Name: "豆瓣错误", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}
				item, err := p.movieReminder(context.Background(), f, sub, testDate)
				if err == nil || item != nil {
					t.Fatalf("豆瓣错误应返回逐条失败: item=%#v err=%v", item, err)
				}
				if !strings.Contains(err.Error(), tc.wantSub) {
					t.Fatalf("错误应包含 %q: %v", tc.wantSub, err)
				}
			})
		}
	})
	t.Run("douban not found 200 error silently skips", func(t *testing.T) {
		cases := []struct {
			name    string
			errText string
		}{
			{"http404", "豆瓣双通道均失败 (rexxar: 豆瓣请求失败: HTTP 404; web: 豆瓣条目不存在 (页面不存在 (豆瓣)))"},
			{"page missing", "豆瓣条目不存在 (页面不存在 (豆瓣))"},
			{"wrapped all sources", "所有元数据来源均未返回结果: map[douban:豆瓣双通道均未找到条目 (rexxar: 豆瓣请求失败: HTTP 404; web: 豆瓣条目不存在 (页面不存在 (豆瓣)))]"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				f := newFakeHost()
				f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
					return &pluginsdk.DoubanMetadataResponse{Error: tc.errText}, nil
				}
				logs := capturePluginLogs(t)
				p := newTestPlugin(f, testNow())
				sub := &pluginsdk.SubscribeItem{Name: "豆瓣无匹配", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}
				item, err := p.movieReminder(context.Background(), f, sub, testDate)
				if err != nil || item != nil {
					t.Fatalf("豆瓣无匹配应静默跳过: item=%#v err=%v", item, err)
				}
				if len(f.tmdbMetaRequests()) != 0 || len(f.convertRequests()) != 0 {
					t.Fatal("豆瓣无匹配不应回退 TMDB 或跨源转换")
				}
				if len(logs.entries()) != 0 {
					t.Fatalf("豆瓣无匹配不应输出 WARN/ERROR: %#v", logs.entries())
				}
			})
		}
	})
	t.Run("douban server error with not-found wording is still failure", func(t *testing.T) {
		f := newFakeHost()
		f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
			return &pluginsdk.DoubanMetadataResponse{Error: "豆瓣接口错误: 未找到条目 HTTP 500"}, nil
		}
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{Name: "豆瓣真实故障", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}
		item, err := p.movieReminder(context.Background(), f, sub, testDate)
		if err == nil || item != nil {
			t.Fatalf("豆瓣真实 500 应逐条失败: item=%#v err=%v", item, err)
		}
		if !strings.Contains(err.Error(), "HTTP 500") {
			t.Fatalf("错误应保留真实故障信息: %v", err)
		}
	})
	t.Run("tmdb structured release_date is used", func(t *testing.T) {
		f := newFakeHost()
		f.tmdbMetaFn = func(_ string, id int) (*pluginsdk.TMDBMetadataResponse, error) {
			return &pluginsdk.TMDBMetadataResponse{TMDBID: id, ReleaseDate: testDate}, nil
		}
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{Name: "TMDB 电影", Type: mediaTypeMovie, MediaSource: "themoviedb", MediaID: "550"}
		item, err := p.movieReminder(context.Background(), f, sub, testDate)
		if err != nil {
			t.Fatalf("movieReminder 返回错误: %v", err)
		}
		if item == nil || item.Name != "TMDB 电影" {
			t.Fatalf("TMDB ReleaseDate 应生效: %#v", item)
		}
		if got := f.tmdbMetaRequests(); !reflect.DeepEqual(got, []int{550}) {
			t.Fatalf("TMDB 元数据请求不正确: %#v", got)
		}
		if len(f.convertRequests()) != 0 {
			t.Fatal("TMDB 身份不应走转换")
		}
	})
	t.Run("tmdb raw release_date fallback", func(t *testing.T) {
		f := newFakeHost()
		f.tmdbMetaFn = func(_ string, id int) (*pluginsdk.TMDBMetadataResponse, error) {
			return &pluginsdk.TMDBMetadataResponse{TMDBID: id, Raw: map[string]any{"release_date": testDate}}, nil
		}
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{Name: "TMDB 原始日期", Type: mediaTypeMovie, MediaSource: "themoviedb", MediaID: "550"}
		item, err := p.movieReminder(context.Background(), f, sub, testDate)
		if err != nil || item == nil {
			t.Fatalf("ReleaseDate 为空时应回退 Raw release_date: item=%#v err=%v", item, err)
		}
	})
	t.Run("tmdb missing release date silently skips", func(t *testing.T) {
		f := newFakeHost()
		f.tmdbMetaFn = func(_ string, id int) (*pluginsdk.TMDBMetadataResponse, error) {
			return &pluginsdk.TMDBMetadataResponse{TMDBID: id}, nil
		}
		logs := capturePluginLogs(t)
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{Name: "无日期 TMDB", Type: mediaTypeMovie, MediaSource: "themoviedb", MediaID: "550"}
		item, err := p.movieReminder(context.Background(), f, sub, testDate)
		if err != nil || item != nil {
			t.Fatalf("缺少 release_date 时应静默跳过: item=%#v err=%v", item, err)
		}
		if got := f.tmdbMetaRequests(); !reflect.DeepEqual(got, []int{550}) {
			t.Fatalf("应查询 TMDB 元数据后跳过: %#v", got)
		}
		if len(logs.entries()) != 0 {
			t.Fatalf("缺日期应静默跳过，不得再输出 #534 降级 WARN: %#v", logs.entries())
		}
	})
	t.Run("tmdb raw alias fallback skips empty first key", func(t *testing.T) {
		f := newFakeHost()
		f.tmdbMetaFn = func(_ string, id int) (*pluginsdk.TMDBMetadataResponse, error) {
			return &pluginsdk.TMDBMetadataResponse{TMDBID: id, Raw: map[string]any{
				"release_date": "", "releaseDate": testDate,
			}}, nil
		}
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{Name: "别名日期电影", Type: mediaTypeMovie, MediaSource: "themoviedb", MediaID: "550"}
		item, err := p.movieReminder(context.Background(), f, sub, testDate)
		if err != nil || item == nil {
			t.Fatalf("release_date 为空时应回退 releaseDate 别名: item=%#v err=%v", item, err)
		}
	})
	t.Run("non tmdb identity converts before reading release_date", func(t *testing.T) {
		f := newFakeHost()
		f.convertFn = func(req pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
			return &pluginsdk.MediaCandidate{TMDBID: 777, Type: mediaTypeMovie}, nil
		}
		f.tmdbMetaFn = func(_ string, id int) (*pluginsdk.TMDBMetadataResponse, error) {
			return &pluginsdk.TMDBMetadataResponse{TMDBID: id, ReleaseDate: testDate + "T00:00:00"}, nil
		}
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{Name: "TVDB 电影", Type: mediaTypeMovie, MediaSource: "tvdb", MediaID: "81189", Backdrop: "bd.jpg"}
		item, err := p.movieReminder(context.Background(), f, sub, testDate)
		if err != nil {
			t.Fatalf("movieReminder 返回错误: %v", err)
		}
		if item == nil || item.Image != "bd.jpg" {
			t.Fatalf("非 TMDB 身份转换后应读取上映日期: %#v", item)
		}
		converts := f.convertRequests()
		if len(converts) != 1 || converts[0].Source != "tvdb" || converts[0].Type != mediaTypeMovie || converts[0].TargetSource != "tmdb" {
			t.Fatalf("电影身份转换请求不正确: %#v", converts)
		}
		if converts[0].Season != nil {
			t.Fatalf("电影转换不应携带季度: %#v", converts[0])
		}
		if got := f.tmdbMetaRequests(); !reflect.DeepEqual(got, []int{777}) {
			t.Fatalf("应查询转换后的 TMDB ID: %#v", got)
		}
	})
	t.Run("imdb movie conversion succeeds through generic path", func(t *testing.T) {
		f := newFakeHost()
		f.convertFn = func(req pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
			return &pluginsdk.MediaCandidate{TMDBID: 603, IMDBID: "tt0133093", Type: mediaTypeMovie}, nil
		}
		f.tmdbMetaFn = func(_ string, id int) (*pluginsdk.TMDBMetadataResponse, error) {
			return &pluginsdk.TMDBMetadataResponse{TMDBID: id, ReleaseDate: testDate}, nil
		}
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{Name: "IMDb 电影", Type: mediaTypeMovie, MediaSource: "imdb", MediaID: "tt0133093", Poster: "imdb.jpg"}
		item, err := p.movieReminder(context.Background(), f, sub, testDate)
		if err != nil || item == nil || item.Image != "imdb.jpg" {
			t.Fatalf("IMDB 电影应通过通用转换成功: item=%#v err=%v", item, err)
		}
		converts := f.convertRequests()
		if len(converts) != 1 || converts[0].Source != "imdb" || converts[0].MediaID != "tt0133093" || converts[0].Type != mediaTypeMovie {
			t.Fatalf("IMDB 转换请求不正确: %#v", converts)
		}
		if got := f.tmdbMetaRequests(); !reflect.DeepEqual(got, []int{603}) {
			t.Fatalf("应查询转换后的 TMDB ID 603: %#v", got)
		}
	})
	t.Run("imdb movie without tmdb candidate silently skips", func(t *testing.T) {
		f := newFakeHost()
		f.convertFn = func(pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
			return &pluginsdk.MediaCandidate{TMDBID: 0}, nil
		}
		logs := capturePluginLogs(t)
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{Name: "IMDb 无匹配", Type: mediaTypeMovie, MediaSource: "imdb", MediaID: "tt9999999"}
		item, err := p.movieReminder(context.Background(), f, sub, testDate)
		if err != nil || item != nil {
			t.Fatalf("无 TMDB 候选应静默跳过: item=%#v err=%v", item, err)
		}
		if len(f.tmdbMetaRequests()) != 0 {
			t.Fatal("无 TMDB 候选不应查询 TMDB 元数据")
		}
		if len(logs.entries()) != 0 {
			t.Fatalf("应静默跳过，不再写 #536 缺口告警: %#v", logs.entries())
		}
	})
	t.Run("imdb movie unsupported capability silently skips", func(t *testing.T) {
		f := newFakeHost()
		f.convertFn = func(pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
			return nil, fmt.Errorf("%w: imdb 转换不可用", pluginsdk.ErrUnsupportedCapability)
		}
		logs := capturePluginLogs(t)
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{Name: "IMDb 不可用", Type: mediaTypeMovie, MediaSource: "imdb", MediaID: "tt0133093"}
		item, err := p.movieReminder(context.Background(), f, sub, testDate)
		if err != nil || item != nil {
			t.Fatalf("宿主不支持/无结果应按无 mediainfo 静默跳过: item=%#v err=%v", item, err)
		}
		for _, entry := range logs.entries() {
			if strings.Contains(entry.Msg, "#536") || strings.Contains(entry.Msg, "IMDB 身份转换") {
				t.Fatalf("不应再有 #536 缺口文案: %#v", entry)
			}
		}
	})
	t.Run("conversion plain error is a per-subscription failure", func(t *testing.T) {
		f := newFakeHost()
		f.convertFn = func(pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
			return nil, errors.New("metadata gateway unavailable")
		}
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{Name: "转换异常电影", Type: mediaTypeMovie, MediaSource: "tvdb", MediaID: "81189"}
		item, err := p.movieReminder(context.Background(), f, sub, testDate)
		if err == nil || item != nil {
			t.Fatalf("转换异常应返回逐条失败: item=%#v err=%v", item, err)
		}
		if !strings.Contains(err.Error(), "电影媒体身份转换失败") || !strings.Contains(err.Error(), "tvdb") {
			t.Fatalf("电影转换错误应包含来源与上下文: %v", err)
		}
		if len(f.tmdbMetaRequests()) != 0 {
			t.Fatal("转换异常不应查询 TMDB 元数据")
		}
	})
	t.Run("invalid tmdb media id is a per-subscription failure", func(t *testing.T) {
		f := newFakeHost()
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{Name: "坏 TMDB 电影", Type: mediaTypeMovie, MediaSource: "themoviedb", MediaID: "abc"}
		item, err := p.movieReminder(context.Background(), f, sub, testDate)
		if err == nil || item != nil {
			t.Fatalf("非法 TMDB 电影 ID 应返回逐条失败: item=%#v err=%v", item, err)
		}
		if !strings.Contains(err.Error(), "TMDB 媒体 ID 不是有效正整数") {
			t.Fatalf("错误文案不正确: %v", err)
		}
		if len(f.tmdbMetaRequests()) != 0 {
			t.Fatal("非法 TMDB ID 不应查询元数据")
		}
	})
	t.Run("missing identity skips without host calls", func(t *testing.T) {
		f := newFakeHost()
		p := newTestPlugin(f, testNow())
		sub := &pluginsdk.SubscribeItem{Name: "无身份电影", Type: mediaTypeMovie, MediaSource: "", MediaID: "", TMDBID: 550}
		item, err := p.movieReminder(context.Background(), f, sub, testDate)
		if err != nil || item != nil {
			t.Fatalf("缺少 media_source/media_id 应跳过（不得回退 tmdbid）: item=%#v err=%v", item, err)
		}
		if len(f.tmdbMetaRequests()) != 0 || len(f.doubanRequests()) != 0 || len(f.convertRequests()) != 0 {
			t.Fatal("缺少身份不应调用元数据接口")
		}
	})
}

func TestSendReminderGroupsTVThenMoviesWithUpstreamText(t *testing.T) {
	f := newFakeHost()
	f.subs = []pluginsdk.SubscribeItem{
		{Name: "剧A", Year: "2026", Type: mediaTypeTV, MediaSource: "themoviedb", MediaID: "100", Season: intPtr(2), Backdrop: "tv-a.jpg"},
		{Name: "电影A", Year: "2026", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "11", Poster: "movie-a.jpg"},
		{Name: "剧B", Year: "", Type: mediaTypeTV, MediaSource: "themoviedb", MediaID: "202", Season: intPtr(1), EpisodeGroup: "grp-b", Poster: "tv-b.jpg"},
		{Name: "电影B", Year: "", Type: mediaTypeMovie, MediaSource: "themoviedb", MediaID: "22", Poster: "movie-b.jpg"},
	}
	f.episodesFn = func(id int, opts pluginsdk.TMDBTVEpisodesOptions) (*pluginsdk.TMDBTVEpisodesResponse, error) {
		switch id {
		case 100:
			season := 2
			return &pluginsdk.TMDBTVEpisodesResponse{
				Season: &season,
				Episodes: []pluginsdk.TMDBEpisodeItem{
					{SeasonNumber: 2, EpisodeNumber: 3, AirDate: testDate},
				},
			}, nil
		case 202:
			season := 1
			return &pluginsdk.TMDBTVEpisodesResponse{
				Season:       &season,
				EpisodeGroup: opts.EpisodeGroup,
				Episodes: []pluginsdk.TMDBEpisodeItem{
					{SeasonNumber: 1, EpisodeNumber: 4, AirDate: testDate},
				},
			}, nil
		}
		return &pluginsdk.TMDBTVEpisodesResponse{}, nil
	}
	f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
		return &pluginsdk.DoubanMetadataResponse{ReleaseDate: testDate}, nil
	}
	f.tmdbMetaFn = func(_ string, id int) (*pluginsdk.TMDBMetadataResponse, error) {
		return &pluginsdk.TMDBMetadataResponse{TMDBID: id, ReleaseDate: testDate}, nil
	}

	p := newTestPlugin(f, testNow())
	p.cfg = DefaultConfig()
	p.randIndex = func(n int) int {
		if n <= 1 {
			return 0
		}
		return n - 1
	}
	if err := p.sendReminder(context.Background()); err != nil {
		t.Fatalf("sendReminder 返回错误: %v", err)
	}
	sent := f.sentMessages()
	if len(sent) != 2 {
		t.Fatalf("应发送电视剧与电影各一条，实际 %d 条: %#v", len(sent), sent)
	}
	tvMsg, movieMsg := sent[0], sent[1]
	if tvMsg.Title != tvReminderTitle || movieMsg.Title != movieReminderTitle {
		t.Fatalf("应先电视剧后电影: %#v", sent)
	}
	wantTVText := tvPrefix + "剧A (2026) S02E03\n" + tvPrefix + "剧B S01E04\n"
	wantMovieText := moviePrefix + "电影A (2026)\n" + moviePrefix + "电影B\n"
	if tvMsg.Text != wantTVText {
		t.Fatalf("电视剧通知文本不符合上游格式:\n got=%q\nwant=%q", tvMsg.Text, wantTVText)
	}
	if movieMsg.Text != wantMovieText {
		t.Fatalf("电影通知文本不符合上游格式:\n got=%q\nwant=%q", movieMsg.Text, wantMovieText)
	}
	if tvMsg.MType != "订阅" || movieMsg.MType != "订阅" {
		t.Fatalf("默认 msgtype=Subscribe 应映射为「订阅」: %q %q", tvMsg.MType, movieMsg.MType)
	}
	if tvMsg.Image != "tv-b.jpg" || movieMsg.Image != "movie-b.jpg" {
		t.Fatalf("应随机选择本批非空图片: tv=%q movie=%q", tvMsg.Image, movieMsg.Image)
	}
	gotEpisodes := f.episodeRequests()
	if len(gotEpisodes) != 2 || gotEpisodes[0].ID != 100 || gotEpisodes[1].ID != 202 {
		t.Fatalf("季集请求顺序/参数不正确: %#v", gotEpisodes)
	}
	if gotEpisodes[0].EpisodeGroup != "" || gotEpisodes[1].EpisodeGroup != "grp-b" {
		t.Fatalf("应逐条透传 episode_group: %#v", gotEpisodes)
	}
	if got := f.doubanRequests(); !reflect.DeepEqual(got, []string{"movie"}) {
		t.Fatalf("豆瓣请求不正确: %#v", got)
	}
	if got := f.tmdbMetaRequests(); !reflect.DeepEqual(got, []int{22}) {
		t.Fatalf("TMDB 元数据请求不正确: %#v", got)
	}
}

func TestSendReminderMapsConfiguredMessageType(t *testing.T) {
	now := testNow()
	cases := []struct {
		raw  any
		want string
	}{
		{"Plugin", "插件"},
		{"Agent", "智能体"},
		{"Other", "其它"},
		{"订阅", "订阅"},
		{"bogus", "手动处理"},
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			f := newFakeHost()
			f.subs = []pluginsdk.SubscribeItem{
				{Name: "电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"},
			}
			f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
				return &pluginsdk.DoubanMetadataResponse{ReleaseDate: testDate}, nil
			}
			p := newTestPlugin(f, now)
			p.cfg = DefaultConfig()
			p.cfg.MsgType = tc.raw
			if err := p.sendReminder(context.Background()); err != nil {
				t.Fatalf("sendReminder 返回错误: %v", err)
			}
			sent := f.sentMessages()
			if len(sent) != 1 || sent[0].MType != tc.want {
				t.Fatalf("msgtype=%#v 应映射为 %q，实际 %#v", tc.raw, tc.want, sent)
			}
		})
	}
}

func TestSendBatchesLimitsEightItemsAndPicksImageFromBatch(t *testing.T) {
	f := newFakeHost()
	p := newTestPlugin(f, testNow())
	p.randIndex = func(n int) int {
		if n <= 1 {
			return 0
		}
		return n - 1
	}
	items := make([]reminderItem, 0, 9)
	for i := 1; i <= 9; i++ {
		image := ""
		if i == 1 {
			image = "img1"
		} else if i == 2 {
			image = "img2"
		} else if i == 9 {
			image = "img9"
		}
		items = append(items, reminderItem{
			Name:    fmt.Sprintf("剧集%d", i),
			Season:  "S01",
			Episode: fmt.Sprintf("E%02d", i),
			Image:   image,
		})
	}
	if err := p.sendBatches(context.Background(), f, items, tvReminderTitle, tvPrefix, "插件", true); err != nil {
		t.Fatalf("sendBatches 返回错误: %v", err)
	}
	sent := f.sentMessages()
	if len(sent) != 2 {
		t.Fatalf("9 项应分 2 条消息，实际 %d", len(sent))
	}
	if strings.Count(sent[0].Text, "\n") != 8 {
		t.Fatalf("首条消息应包含 8 行，实际 %q", sent[0].Text)
	}
	if sent[0].Image != "img2" {
		t.Fatalf("首条应随机选中本批最后一张图片 img2，实际 %q", sent[0].Image)
	}
	wantLast := tvPrefix + "剧集9 S01E09\n"
	if sent[1].Text != wantLast || sent[1].Image != "img9" {
		t.Fatalf("第二条消息不正确: %#v", sent[1])
	}
	if sent[0].Title != tvReminderTitle || sent[1].Title != tvReminderTitle || sent[0].MType != "插件" {
		t.Fatalf("标题/消息类型不正确: %#v", sent)
	}

	// 无图片时仍正常发送，Image 为空。
	f2 := newFakeHost()
	p2 := newTestPlugin(f2, testNow())
	if err := p2.sendBatches(context.Background(), f2, []reminderItem{{Name: "无图"}}, movieReminderTitle, moviePrefix, "订阅", false); err != nil {
		t.Fatalf("无图片发送失败: %v", err)
	}
	sent2 := f2.sentMessages()
	if len(sent2) != 1 || sent2[0].Image != "" || sent2[0].Text != moviePrefix+"无图\n" || sent2[0].MType != "订阅" {
		t.Fatalf("无图片电影消息不正确: %#v", sent2)
	}
}

func TestSendBatchesUndeliveredHostResponseDoesNotAbort(t *testing.T) {
	f := newFakeHost()
	f.sendResult = &pluginsdk.NotifySendResponse{
		Success: false,
		Message: "没有匹配的可发送通知渠道（目标渠道未启用或未勾选对应消息分类开关）",
	}
	logs := capturePluginLogs(t)
	p := newTestPlugin(f, testNow())
	items := make([]reminderItem, 0, 9)
	for i := 1; i <= 9; i++ {
		items = append(items, reminderItem{
			Name:    fmt.Sprintf("剧集%d", i),
			Season:  "S01",
			Episode: fmt.Sprintf("E%02d", i),
		})
	}
	if err := p.sendBatches(context.Background(), f, items, tvReminderTitle, tvPrefix, "插件", true); err != nil {
		t.Fatalf("宿主返回 Success=false 时不应中断后续批次: %v", err)
	}
	attempts := f.sendAttempts()
	if len(attempts) != 2 {
		t.Fatalf("两个批次都应尝试发送，实际 %d 次", len(attempts))
	}
	if strings.Count(attempts[0].Text, "\n") != 8 || !strings.Contains(attempts[1].Text, "剧集9") {
		t.Fatalf("未送达时的批次文本/继续行为不正确: %#v", attempts)
	}
	if len(f.sentMessages()) != 0 {
		t.Fatalf("Success=false 不应被记为成功发送: %#v", f.sentMessages())
	}
	if !logs.has("WARN", "未送达") {
		t.Fatalf("Success=false 应记录未送达 WARN: %#v", logs.entries())
	}
}

func TestNotificationConstantsMatchUpstreamLiterals(t *testing.T) {
	if tvReminderTitle != "电视剧更新" || movieReminderTitle != "电影更新" {
		t.Fatalf("通知标题与上游不一致: %q %q", tvReminderTitle, movieReminderTitle)
	}
	if tvPrefix != "📺︎" || moviePrefix != "📽︎" {
		t.Fatalf("通知前缀与上游不一致（需保留 U+FE0E 变体选择符）: %q %q", tvPrefix, moviePrefix)
	}
}

func TestSendReminderGuardsAndPerSubscriptionErrors(t *testing.T) {
	t.Run("no subscriptions", func(t *testing.T) {
		f := newFakeHost()
		p := newTestPlugin(f, testNow())
		p.cfg = DefaultConfig()
		if err := p.sendReminder(context.Background()); err != nil {
			t.Fatalf("空订阅不应报错: %v", err)
		}
		if len(f.sentMessages()) != 0 || f.listCallCount() != 1 {
			t.Fatalf("空订阅不应发送: sent=%d lists=%d", len(f.sentMessages()), f.listCallCount())
		}
	})
	t.Run("invalid subtype warns and stops", func(t *testing.T) {
		f := newFakeHost()
		f.subs = []pluginsdk.SubscribeItem{{Name: "电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}}
		p := newTestPlugin(f, testNow())
		p.cfg = DefaultConfig()
		p.cfg.Subtype = []string{"bogus"}
		if err := p.sendReminder(context.Background()); err != nil {
			t.Fatalf("无效订阅类型不应报错: %v", err)
		}
		if len(f.sentMessages()) != 0 || len(f.doubanRequests()) != 0 {
			t.Fatal("无效订阅类型不应查询或发送")
		}
	})
	t.Run("subscription failure does not abort others", func(t *testing.T) {
		f := newFakeHost()
		f.subs = []pluginsdk.SubscribeItem{
			{Name: "坏剧", Type: mediaTypeTV, MediaSource: "themoviedb", MediaID: "999", Season: intPtr(1)},
			{Name: "好电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"},
		}
		f.episodesFn = func(int, pluginsdk.TMDBTVEpisodesOptions) (*pluginsdk.TMDBTVEpisodesResponse, error) {
			return nil, errors.New("tmdb unavailable")
		}
		f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
			return &pluginsdk.DoubanMetadataResponse{ReleaseDate: testDate}, nil
		}
		logs := capturePluginLogs(t)
		p := newTestPlugin(f, testNow())
		p.cfg = DefaultConfig()
		if err := p.sendReminder(context.Background()); err != nil {
			t.Fatalf("单条异常不应中止整体: %v", err)
		}
		sent := f.sentMessages()
		if len(sent) != 1 || sent[0].Title != movieReminderTitle {
			t.Fatalf("应只发送成功查询的电影: %#v", sent)
		}
		if !logs.has("ERROR", "订阅 坏剧 更新查询失败：") {
			t.Fatalf("单条查询失败应按上游记录「订阅 X 更新查询失败」: %#v", logs.entries())
		}
	})
	t.Run("tv conversion error is logged as per-subscription failure", func(t *testing.T) {
		f := newFakeHost()
		f.subs = []pluginsdk.SubscribeItem{
			{Name: "坏剧", Type: mediaTypeTV, MediaSource: "tvdb", MediaID: "81189", Season: intPtr(1)},
			{Name: "好电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"},
		}
		f.convertFn = func(pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
			return nil, errors.New("metadata gateway unavailable")
		}
		f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
			return &pluginsdk.DoubanMetadataResponse{ReleaseDate: testDate}, nil
		}
		logs := capturePluginLogs(t)
		p := newTestPlugin(f, testNow())
		p.cfg = DefaultConfig()
		if err := p.sendReminder(context.Background()); err != nil {
			t.Fatalf("转换异常不应中止整体: %v", err)
		}
		sent := f.sentMessages()
		if len(sent) != 1 || sent[0].Title != movieReminderTitle {
			t.Fatalf("转换异常的订阅应跳过，其余继续: %#v", sent)
		}
		if !logs.has("ERROR", "订阅 坏剧 更新查询失败：电视剧媒体身份转换失败") {
			t.Fatalf("电视剧转换异常应走逐条失败 ERROR: %#v", logs.entries())
		}
		if logs.has("WARN", "无法转换为有效 TMDB 身份") {
			t.Fatalf("宿主机异常不应归为无效身份 WARN: %#v", logs.entries())
		}
	})
	t.Run("tv invalid identity warns and continues", func(t *testing.T) {
		f := newFakeHost()
		f.subs = []pluginsdk.SubscribeItem{
			{Name: "无结果剧", Type: mediaTypeTV, MediaSource: "tvdb", MediaID: "81189", Season: intPtr(1)},
			{Name: "好电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"},
		}
		f.convertFn = func(pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
			return nil, nil
		}
		f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
			return &pluginsdk.DoubanMetadataResponse{ReleaseDate: testDate}, nil
		}
		logs := capturePluginLogs(t)
		p := newTestPlugin(f, testNow())
		p.cfg = DefaultConfig()
		if err := p.sendReminder(context.Background()); err != nil {
			t.Fatalf("无效身份不应中止整体: %v", err)
		}
		sent := f.sentMessages()
		if len(sent) != 1 || sent[0].Title != movieReminderTitle {
			t.Fatalf("无效身份的订阅应 WARN 跳过，其余继续: %#v", sent)
		}
		if !logs.has("WARN", "订阅 无结果剧 无法转换为有效 TMDB 身份，跳过电视剧提醒") {
			t.Fatalf("无效身份应记录 WARN: %#v", logs.entries())
		}
		if logs.has("ERROR", "无结果剧") {
			t.Fatalf("无效身份不应走逐条失败 ERROR: %#v", logs.entries())
		}
	})
	t.Run("movie conversion error is logged as per-subscription failure", func(t *testing.T) {
		f := newFakeHost()
		f.subs = []pluginsdk.SubscribeItem{
			{Name: "坏电影", Type: mediaTypeMovie, MediaSource: "tvdb", MediaID: "81189"},
			{Name: "好剧", Type: mediaTypeTV, MediaSource: "themoviedb", MediaID: "100", Season: intPtr(1)},
		}
		f.convertFn = func(pluginsdk.MediaIdentityConvertRequest) (*pluginsdk.MediaCandidate, error) {
			return nil, errors.New("metadata gateway unavailable")
		}
		f.episodesFn = func(int, pluginsdk.TMDBTVEpisodesOptions) (*pluginsdk.TMDBTVEpisodesResponse, error) {
			season := 1
			return &pluginsdk.TMDBTVEpisodesResponse{
				Season:   &season,
				Episodes: []pluginsdk.TMDBEpisodeItem{{SeasonNumber: 1, EpisodeNumber: 1, AirDate: testDate}},
			}, nil
		}
		logs := capturePluginLogs(t)
		p := newTestPlugin(f, testNow())
		p.cfg = DefaultConfig()
		if err := p.sendReminder(context.Background()); err != nil {
			t.Fatalf("电影转换异常不应中止整体: %v", err)
		}
		sent := f.sentMessages()
		if len(sent) != 1 || sent[0].Title != tvReminderTitle {
			t.Fatalf("电影转换异常应跳过，其余继续: %#v", sent)
		}
		if !logs.has("ERROR", "订阅 坏电影 更新查询失败：电影媒体身份转换失败") {
			t.Fatalf("电影转换异常应走逐条失败 ERROR: %#v", logs.entries())
		}
	})
	t.Run("list error is returned", func(t *testing.T) {
		f := newFakeHost()
		f.listErr = errors.New("bridge down")
		p := newTestPlugin(f, testNow())
		p.cfg = DefaultConfig()
		if err := p.sendReminder(context.Background()); err == nil || !strings.Contains(err.Error(), "获取订阅列表失败") {
			t.Fatalf("订阅列表失败应返回错误: %v", err)
		}
	})
	t.Run("send error is returned", func(t *testing.T) {
		f := newFakeHost()
		f.subs = []pluginsdk.SubscribeItem{{Name: "电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"}}
		f.doubanFn = func(string, string) (*pluginsdk.DoubanMetadataResponse, error) {
			return &pluginsdk.DoubanMetadataResponse{ReleaseDate: testDate}, nil
		}
		f.sendErr = errors.New("notify failed")
		p := newTestPlugin(f, testNow())
		p.cfg = DefaultConfig()
		if err := p.sendReminder(context.Background()); err == nil {
			t.Fatal("通知发送失败应返回错误")
		}
	})
	t.Run("subtype filter prevents unselected queries", func(t *testing.T) {
		f := newFakeHost()
		f.subs = []pluginsdk.SubscribeItem{
			{Name: "电影", Type: mediaTypeMovie, MediaSource: "douban", MediaID: "1"},
			{Name: "剧", Type: mediaTypeTV, MediaSource: "themoviedb", MediaID: "100", Season: intPtr(1)},
		}
		f.episodesFn = func(int, pluginsdk.TMDBTVEpisodesOptions) (*pluginsdk.TMDBTVEpisodesResponse, error) {
			season := 1
			return &pluginsdk.TMDBTVEpisodesResponse{
				Season:   &season,
				Episodes: []pluginsdk.TMDBEpisodeItem{{SeasonNumber: 1, EpisodeNumber: 1, AirDate: testDate}},
			}, nil
		}
		p := newTestPlugin(f, testNow())
		p.cfg = DefaultConfig()
		p.cfg.Subtype = []string{"tv"}
		if err := p.sendReminder(context.Background()); err != nil {
			t.Fatalf("sendReminder 返回错误: %v", err)
		}
		if len(f.doubanRequests()) != 0 {
			t.Fatal("未选择电影类型时不应查询电影")
		}
		sent := f.sentMessages()
		if len(sent) != 1 || sent[0].Title != tvReminderTitle {
			t.Fatalf("应只发送电视剧: %#v", sent)
		}
	})
}

// 宿主 v1.0.19 实测：未配置内置通知渠道但存在运行中的 notice.message 外部转发插件
// （如 MeowMsg）时，事件仍会广播给转发插件，但 notify/send 返回 Success=false +
// 「通知渠道未注册」。默认可广播分类（订阅等）应按事件转发路径记 INFO（注明由转发插件
// 负责送达、不宣称已送达），不再误报「未送达」WARN；其他无渠道文案仍记 WARN。
func TestSendBatchesHostChannelNotFoundForwardableLogsInfo(t *testing.T) {
	t.Run("host channel not registered forwardable logs info", func(t *testing.T) {
		f := newFakeHost()
		f.sendResult = &pluginsdk.NotifySendResponse{Success: false, Message: "通知渠道未注册"}
		logs := capturePluginLogs(t)
		p := newTestPlugin(f, testNow())
		items := make([]reminderItem, 0, 9)
		for i := 1; i <= 9; i++ {
			items = append(items, reminderItem{Name: fmt.Sprintf("剧集%d", i), Season: "S01", Episode: fmt.Sprintf("E%02d", i)})
		}
		if err := p.sendBatches(context.Background(), f, items, tvReminderTitle, tvPrefix, "订阅", true); err != nil {
			t.Fatalf("宿主无内置渠道时不应返回错误: %v", err)
		}
		if len(f.sendAttempts()) != 2 || len(f.sentMessages()) != 0 {
			t.Fatalf("应尝试发送两个批次且不计为成功送达: attempts=%d sent=%d", len(f.sendAttempts()), len(f.sentMessages()))
		}
		if logs.has("WARN", "未送达") {
			t.Fatalf("宿主通知渠道未注册且分类可转发时不应误报未送达 WARN: %#v", logs.entries())
		}
		if !logs.has("INFO", "通知渠道未注册") || !logs.anyMessageContaining("MeowMsg") || !logs.anyMessageContaining("设置 → 通知渠道") {
			t.Fatalf("应记 INFO 并给出转发插件/通知渠道提示: %#v", logs.entries())
		}
		for _, entry := range logs.entries() {
			if strings.Contains(entry.Msg, "已通过 notice.message 事件广播") || strings.Contains(entry.Msg, "可正常送达") {
				t.Fatalf("宿主返回 Success=false 时不得宣称已通过 notice.message 广播送达: %#v", entry)
			}
		}
	})
	t.Run("no matching channel switch still warns", func(t *testing.T) {
		f := newFakeHost()
		f.sendResult = &pluginsdk.NotifySendResponse{Success: false, Message: "没有匹配的可发送通知渠道（目标渠道未启用或未勾选对应消息分类开关）"}
		logs := capturePluginLogs(t)
		p := newTestPlugin(f, testNow())
		items := []reminderItem{{Name: "剧集1", Season: "S01", Episode: "E01"}}
		if err := p.sendBatches(context.Background(), f, items, tvReminderTitle, tvPrefix, "订阅", true); err != nil {
			t.Fatalf("sendBatches 返回错误: %v", err)
		}
		if !logs.has("WARN", "未送达") || !logs.anyMessageContaining("MeowMsg") || !logs.anyMessageContaining("设置 → 通知渠道") {
			t.Fatalf("渠道开关未匹配仍应记录未送达 WARN 并给出提示: %#v", logs.entries())
		}
	})
}

// 宿主在存在 notice.message 外部转发插件时直接返回 Success=true（Delivered=0），
// 插件应保持正常成功日志、不记未送达 WARN。
func TestSendBatchesIssue657FixedHostWarnsWhenNoForwarder(t *testing.T) {
	f := newFakeHost()
	f.coreVersion = "v1.0.20"
	f.sendResult = &pluginsdk.NotifySendResponse{Success: false, Message: "通知渠道未注册"}
	logs := capturePluginLogs(t)
	p := newTestPlugin(f, testNow())
	items := []reminderItem{{Name: "剧集1", Season: "S01", Episode: "E01"}}
	if err := p.sendBatches(context.Background(), f, items, tvReminderTitle, tvPrefix, "订阅", true); err != nil {
		t.Fatalf("sendBatches 返回错误: %v", err)
	}
	if !logs.has("WARN", "未送达") || !logs.anyMessageContaining("MeowMsg") || !logs.anyMessageContaining("设置 → 通知渠道") {
		t.Fatalf("修复后的宿主返回 Success=false 表示确实无转发插件接管，应记未送达 WARN 并提示: %#v", logs.entries())
	}
}

func TestSendBatchesOldHostVersionKeepsInfo(t *testing.T) {
	for _, ver := range []string{"v1.0.19", "v1.0.19-local.651", "1.0.18"} {
		t.Run(ver, func(t *testing.T) {
			f := newFakeHost()
			f.coreVersion = ver
			f.sendResult = &pluginsdk.NotifySendResponse{Success: false, Message: "通知渠道未注册"}
			logs := capturePluginLogs(t)
			p := newTestPlugin(f, testNow())
			items := []reminderItem{{Name: "剧集1", Season: "S01", Episode: "E01"}}
			if err := p.sendBatches(context.Background(), f, items, tvReminderTitle, tvPrefix, "订阅", true); err != nil {
				t.Fatalf("sendBatches 返回错误: %v", err)
			}
			if logs.has("WARN", "未送达") {
				t.Fatalf("旧宿主（%s）无 #657 修复，不应误报未送达 WARN: %#v", ver, logs.entries())
			}
			if !logs.has("INFO", "通知渠道未注册") {
				t.Fatalf("旧宿主应记 INFO 事件转发说明: %#v", logs.entries())
			}
		})
	}
}

func TestHostCoreVersionAtLeast(t *testing.T) {
	cases := []struct {
		v    string
		want bool
	}{
		{"v1.0.20", true}, {"1.0.20", true}, {"v1.0.20-rc1", true}, {"v1.1.0", true}, {"v2.0.0", true},
		{"v1.0.19", false}, {"v1.0.19-local.651", false}, {"v1.0.9", false}, {"", false}, {"unknown", false}, {"v1.0", false},
	}
	for _, tc := range cases {
		if got := hostCoreVersionAtLeast(tc.v, 1, 0, 20); got != tc.want {
			t.Fatalf("hostCoreVersionAtLeast(%q)=%v want %v", tc.v, got, tc.want)
		}
	}
}

func TestSendBatchesHostForwardedSuccessTrueDeliveredZeroLogsInfoOnly(t *testing.T) {
	f := newFakeHost()
	f.sendResult = &pluginsdk.NotifySendResponse{Success: true, Delivered: 0}
	logs := capturePluginLogs(t)
	p := newTestPlugin(f, testNow())
	items := []reminderItem{{Name: "剧集1", Season: "S01", Episode: "E01"}}
	if err := p.sendBatches(context.Background(), f, items, tvReminderTitle, tvPrefix, "订阅", true); err != nil {
		t.Fatalf("sendBatches 返回错误: %v", err)
	}
	if len(f.sendAttempts()) != 1 {
		t.Fatalf("应尝试发送 1 次: %d", len(f.sendAttempts()))
	}
	if logs.has("WARN", "未送达") {
		t.Fatalf("宿主 Success=true（已放行外部转发）不应记录未送达 WARN: %#v", logs.entries())
	}
	if !logs.has("INFO", "推送"+tvReminderTitle) {
		t.Fatalf("应记录正常推送 INFO: %#v", logs.entries())
	}
}

// 默认仅管理员范围的分类（插件/站点等）在未送达时给出 Fail-Closed/管理员目标提示。
func TestSendBatchesHostNoChannelAdminScopeHint(t *testing.T) {
	for _, mtype := range []string{"插件", "站点"} {
		t.Run(mtype, func(t *testing.T) {
			f := newFakeHost()
			f.sendResult = &pluginsdk.NotifySendResponse{Success: false, Message: "没有匹配的可发送通知渠道（目标渠道未启用或未勾选对应消息分类开关）"}
			logs := capturePluginLogs(t)
			p := newTestPlugin(f, testNow())
			items := []reminderItem{{Name: "剧集1", Season: "S01", Episode: "E01"}}
			if err := p.sendBatches(context.Background(), f, items, tvReminderTitle, tvPrefix, mtype, true); err != nil {
				t.Fatalf("sendBatches 返回错误: %v", err)
			}
			if !logs.has("WARN", "未送达") || !logs.anyMessageContaining("仅管理员范围") || !logs.anyMessageContaining("管理员目标") {
				t.Fatalf("管理员范围分类的未送达提示不准确: %#v", logs.entries())
			}
		})
	}
}

func TestSendBatchesNoChannelReasonKeepsWarnForNonSubscribeOrOtherFailures(t *testing.T) {
	cases := []struct {
		name   string
		mtype  string
		reason string
	}{
		{"plugin category not guaranteed to broadcast", "插件", "通知渠道未注册"},
		{"site category defaults to admin", "站点", "通知渠道未注册"},
		{"unrelated failure reason", "订阅", "网关异常"},
		{"empty failure reason", "订阅", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHost()
			f.sendResult = &pluginsdk.NotifySendResponse{Success: false, Message: tc.reason}
			logs := capturePluginLogs(t)
			p := newTestPlugin(f, testNow())
			items := []reminderItem{{Name: "剧集1", Season: "S01", Episode: "E01"}}
			if err := p.sendBatches(context.Background(), f, items, tvReminderTitle, tvPrefix, tc.mtype, true); err != nil {
				t.Fatalf("sendBatches 返回错误: %v", err)
			}
			if !logs.has("WARN", "未送达") {
				t.Fatalf("mtype=%s reason=%q 仍应记录未送达 WARN: %#v", tc.mtype, tc.reason, logs.entries())
			}
		})
	}
}

func TestHostNoChannelReasonAndForwardableMessageType(t *testing.T) {
	for _, r := range []string{"通知渠道未注册", "通知渠道未注册: telegram", "没有匹配的可发送通知渠道（目标渠道未启用）"} {
		if !hostNoChannelReason(r) {
			t.Fatalf("应识别为宿主无可用渠道: %q", r)
		}
	}
	for _, r := range []string{"", "网关异常", "请求超时"} {
		if hostNoChannelReason(r) {
			t.Fatalf("不应识别为宿主无可用渠道: %q", r)
		}
	}
	for _, m := range []string{"订阅", "Subscribe", "资源下载", "Download", "整理入库", "Organize"} {
		if !eventForwardableMessageType(m) {
			t.Fatalf("默认范围 All 的分类应允许事件转发: %q", m)
		}
	}
	for _, m := range []string{"插件", "Plugin", "站点", "媒体服务器", "手动处理", "智能体", "其它", ""} {
		if eventForwardableMessageType(m) {
			t.Fatalf("默认范围 Admin 的分类不应按事件转发处理: %q", m)
		}
	}
}
