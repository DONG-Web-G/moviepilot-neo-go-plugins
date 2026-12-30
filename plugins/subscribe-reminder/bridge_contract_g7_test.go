package main

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestTVReminderEpisodeGroupUnsupportedFallsBackToSeason(t *testing.T) {
	f := newFakeHost()
	f.episodesFn = func(id int, opts pluginsdk.TMDBTVEpisodesOptions) (*pluginsdk.TMDBTVEpisodesResponse, error) {
		if opts.EpisodeGroup != "" {
			return nil, pluginsdk.ErrUnsupportedCapability
		}
		season := 1
		return &pluginsdk.TMDBTVEpisodesResponse{
			TMDBID: id,
			Season: &season,
			Episodes: []pluginsdk.TMDBEpisodeItem{
				{SeasonNumber: 1, EpisodeNumber: 2, AirDate: testDate},
			},
		}, nil
	}
	p := newTestPlugin(f, testNow())
	sub := &pluginsdk.SubscribeItem{
		Name: "剧集组降级", Type: mediaTypeTV, MediaSource: "themoviedb", MediaID: "42",
		Season: intPtr(1), EpisodeGroup: "grp-unsupported",
	}
	item, err := p.tvReminder(context.Background(), f, sub, testDate)
	if err != nil {
		t.Fatalf("tvReminder 应降级成功而非报错: %v", err)
	}
	if item == nil || item.Season != "S01" || item.Episode != "E02" {
		t.Fatalf("降级后提醒项不正确: %#v", item)
	}
	calls := f.episodeRequests()
	if len(calls) != 2 {
		t.Fatalf("应调用 2 次剧集桥（带分组 + 去分组），实际 %d 次: %#v", len(calls), calls)
	}
	if calls[0].EpisodeGroup != "grp-unsupported" || calls[1].EpisodeGroup != "" {
		t.Fatalf("剧集组参数调用顺序错误: %#v", calls)
	}
	for _, c := range calls {
		if c.Season == nil || *c.Season != 1 {
			t.Fatalf("降级时不得丢失订阅季号: %#v", c)
		}
	}
}

func TestTVReminderEpisodeGroupDataNotFoundDoesNotFallback(t *testing.T) {
	client, _ := newStubHostClient(t)
	_, real404 := client.GetTMDBTVEpisodesWithOptions(context.Background(), 404, pluginsdk.TMDBTVEpisodesOptions{
		Season: intPtr(1), EpisodeGroup: "missing-group",
	})
	if !pluginsdk.IsHostStatus(real404, 404) {
		t.Fatalf("测试前置条件：应拿到真实宿主 404 错误，实际 %v", real404)
	}
	f := newFakeHost()
	f.episodesFn = func(int, pluginsdk.TMDBTVEpisodesOptions) (*pluginsdk.TMDBTVEpisodesResponse, error) {
		return nil, real404
	}
	p := newTestPlugin(f, testNow())
	sub := &pluginsdk.SubscribeItem{
		Name: "剧集组不存在", Type: mediaTypeTV, MediaSource: "themoviedb", MediaID: "42",
		Season: intPtr(1), EpisodeGroup: "missing-group",
	}
	item, err := p.tvReminder(context.Background(), f, sub, testDate)
	if err != nil || item != nil {
		t.Fatalf("数据级 404 应静默跳过: item=%#v err=%v", item, err)
	}
	if calls := f.episodeRequests(); len(calls) != 1 {
		t.Fatalf("数据级未找到不应触发去分组重试: %#v", calls)
	}
}

func TestSendReminderListAllUnsupportedFallsBackToActive(t *testing.T) {
	f := newFakeHost()
	f.listErr = pluginsdk.ErrUnsupportedCapability
	f.activeListSubs = []pluginsdk.SubscribeItem{
		{
			Name: "活跃剧", Type: mediaTypeTV, MediaSource: "themoviedb", MediaID: "77", Season: intPtr(1),
		},
	}
	f.episodesFn = func(int, pluginsdk.TMDBTVEpisodesOptions) (*pluginsdk.TMDBTVEpisodesResponse, error) {
		return &pluginsdk.TMDBTVEpisodesResponse{
			Episodes: []pluginsdk.TMDBEpisodeItem{{SeasonNumber: 1, EpisodeNumber: 1, AirDate: testDate}},
		}, nil
	}
	p := newTestPlugin(f, testNow())
	p.cfg = DefaultConfig()
	if err := p.sendReminder(context.Background()); err != nil {
		t.Fatalf("ListAllSubscribes 不支持时应回退 ListSubscribes 完成提醒: %v", err)
	}
	if f.activeListCalls != 1 || f.listCalls != 1 {
		t.Fatalf("订阅列表调用次数不符合预期: all=%d active=%d", f.listCalls, f.activeListCalls)
	}
	if len(f.sendCalls) != 1 {
		t.Fatalf("应推送 1 批提醒: %d", len(f.sendCalls))
	}

	// 普通存储/网络错误不得回退为活跃订阅（避免静默缩小订阅范围）。
	f2 := newFakeHost()
	f2.listErr = errors.New("database locked")
	p2 := newTestPlugin(f2, testNow())
	p2.cfg = DefaultConfig()
	if err := p2.sendReminder(context.Background()); err == nil {
		t.Fatal("非能力缺失错误应原样返回")
	}
	if f2.activeListCalls != 0 {
		t.Fatalf("普通错误不应调用 ListSubscribes 回退，实际调用 %d 次", f2.activeListCalls)
	}
}

func TestManifestRunActionRouteAndFrozenFields(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("LoadManifestFile 校验失败: %v", err)
	}
	b := builtinManifest()
	if !reflect.DeepEqual(m.ActionRoutes, b.ActionRoutes) {
		t.Fatalf("builtin 与 yaml action_routes 不一致: yaml=%#v builtin=%#v", m.ActionRoutes, b.ActionRoutes)
	}
	wantRoutes := []pluginsdk.ActionRouteSpec{{Prefix: "/run", MinRole: "admin", TimeoutSeconds: 300}}
	if !reflect.DeepEqual(m.ActionRoutes, wantRoutes) {
		t.Fatalf("action_routes 不符合预期: %#v", m.ActionRoutes)
	}
	if m.Version != pluginVersion || m.MinCoreVersion != "1.0.17" {
		t.Fatalf("version/min_core_version 不得改动: %s / %s", m.Version, m.MinCoreVersion)
	}
	wantPerms := []string{"config:read", "config:write", "subscribe:read", "metadata:read", "notify:send", "ui:esm"}
	if !reflect.DeepEqual(m.Permissions, wantPerms) {
		t.Fatalf("权限集合不得变更: %v", m.Permissions)
	}
}
