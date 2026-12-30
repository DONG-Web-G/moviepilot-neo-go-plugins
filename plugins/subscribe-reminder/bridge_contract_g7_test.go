package main

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestTVReminderEpisodeGroupUnsupportedDoesNotFallback(t *testing.T) {
	f := newFakeHost()
	f.episodesFn = func(int, pluginsdk.TMDBTVEpisodesOptions) (*pluginsdk.TMDBTVEpisodesResponse, error) {
		return nil, pluginsdk.ErrUnsupportedCapability
	}
	p := newTestPlugin(f, testNow())
	sub := &pluginsdk.SubscribeItem{
		Name: "剧集组不支持不回退", Type: mediaTypeTV, MediaSource: "themoviedb", MediaID: "42",
		Season: intPtr(1), EpisodeGroup: "grp-unsupported",
	}
	item, err := p.tvReminder(context.Background(), f, sub, testDate)
	if err == nil || item != nil {
		t.Fatalf("最新宿主策略下能力不支持应原样报错、绝不按标准季切换编号: item=%#v err=%v", item, err)
	}
	calls := f.episodeRequests()
	if len(calls) != 1 || calls[0].EpisodeGroup != "grp-unsupported" {
		t.Fatalf("不应发起去分组重试（应仅 1 次带原分组调用）: %#v", calls)
	}
	if calls[0].Season == nil || *calls[0].Season != 1 {
		t.Fatalf("首次请求不得丢失订阅季号: %#v", calls[0])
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

func TestSendReminderListAllErrorDoesNotFallback(t *testing.T) {
	// 最新宿主策略下，即使 ListAllSubscribes 报 ErrUnsupportedCapability 也直接返回错误，
	// 绝不回退 ListSubscribes（仅 N/R/H 活跃范围）导致漏提醒或调用范围漂移。
	f := newFakeHost()
	f.listErr = pluginsdk.ErrUnsupportedCapability
	f.subs = []pluginsdk.SubscribeItem{
		{
			Name: "暂停剧", Type: mediaTypeTV, State: "S", MediaSource: "themoviedb", MediaID: "77", Season: intPtr(1),
		},
	}
	p := newTestPlugin(f, testNow())
	p.cfg = DefaultConfig()
	if err := p.sendReminder(context.Background()); err == nil {
		t.Fatal("ListAllSubscribes 报错时应直接返回错误，不回退 ListSubscribes")
	}
	if f.listCalls != 1 || len(f.sendCalls) != 0 {
		t.Fatalf("不应有二次列表调用或推送: listCalls=%d send=%d", f.listCalls, len(f.sendCalls))
	}

	f2 := newFakeHost()
	f2.listErr = errors.New("database locked")
	p2 := newTestPlugin(f2, testNow())
	p2.cfg = DefaultConfig()
	if err := p2.sendReminder(context.Background()); err == nil {
		t.Fatal("存储/网络错误应原样返回")
	}
	if f2.listCalls != 1 || len(f2.sendCalls) != 0 {
		t.Fatalf("普通错误只应调用 1 次 ListAllSubscribes: listCalls=%d", f2.listCalls)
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
	if m.Version != pluginVersion || m.MinCoreVersion != "1.0.19-0" {
		t.Fatalf("version/min_core_version 不得改动: %s / %s", m.Version, m.MinCoreVersion)
	}
	wantPerms := []string{"config:read", "config:write", "subscribe:read", "metadata:read", "notify:send", "ui:esm"}
	if !reflect.DeepEqual(m.Permissions, wantPerms) {
		t.Fatalf("权限集合不得变更: %v", m.Permissions)
	}
}
