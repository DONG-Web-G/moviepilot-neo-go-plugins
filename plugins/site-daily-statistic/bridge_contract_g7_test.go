package main

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func g7BoolPtr(v bool) *bool { return &v }

func TestSendCommandMessageWebPreferredOnNewHost(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	p, host := newFixture(t, testConfig(), now)

	// #616 修复后的新宿主：channel="web" 同步落 Web 消息表并返回 Success=true/Delivered=1。
	host.sendResult = &pluginsdk.NotifySendResponse{Success: true, Delivered: 1, ChatID: "alice", Source: pluginID}
	p.sendCommandMessage(context.Background(), "web", "alice", "alice", "开始刷新站点数据 ...")
	p.sendCommandMessage(context.Background(), "telegram", "10001", "-100200", "站点数据刷新完成！")

	msgs := host.messagesSnapshot()
	if len(msgs) != 2 {
		t.Fatalf("消息数=%d, want 2（新宿主 web 渠道不得额外回退外推）", len(msgs))
	}
	// Web 命令回执必须优先原样发 channel="web" 并保留 UserID/ChatID，不得预先改成 Channel=""。
	if msgs[0].Channel != "web" || msgs[0].UserID != "alice" || msgs[0].ChatID != "alice" || msgs[0].MType != "" || msgs[0].Title != "开始刷新站点数据 ..." {
		t.Fatalf("web 命令回执应直达 Web 消息中心: %+v", msgs[0])
	}
	// Telegram 保留 UserID/ChatID 与空 MType（“插件”分类），由宿主 #617 命令会话授权投回原群。
	if msgs[1].Channel != "telegram" || msgs[1].UserID != "10001" || msgs[1].ChatID != "-100200" || msgs[1].MType != "" {
		t.Fatalf("telegram 命令回执参数不应改变: %+v", msgs[1])
	}
}

func TestSendCommandMessageWebNeverFallsBackOnFailure(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		resp *pluginsdk.NotifySendResponse
		err  error
	}{
		{"旧宿主渠道未注册也不回退", &pluginsdk.NotifySendResponse{Success: false, Message: "通知渠道未注册: web"}, nil},
		{"写库失败", &pluginsdk.NotifySendResponse{Success: false, Message: "disk full: db write timeout"}, nil},
		{"Web存储未配置", &pluginsdk.NotifySendResponse{Success: false, Message: "Web 消息存储未配置"}, nil},
		{"无匹配渠道", &pluginsdk.NotifySendResponse{Success: false, Message: "没有匹配的可发送通知渠道（目标渠道未启用或未勾选对应消息分类开关）"}, nil},
		{"空响应", nil, nil},
		{"超时错误", nil, context.DeadlineExceeded},
		{"503网关不可用", nil, errors.New("调用宿主 POST /host/v1/notify/send 失败: HTTP status 503")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, host := newFixture(t, testConfig(), now)
			host.sendFn = func(req pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error) {
				return tc.resp, tc.err
			}
			p.sendCommandMessage(context.Background(), "web", "alice", "alice", "站点数据刷新完成！")
			msgs := host.messagesSnapshot()
			if len(msgs) != 1 || msgs[0].Channel != "web" || msgs[0].UserID != "alice" || msgs[0].ChatID != "alice" {
				t.Fatalf("web 回执失败严禁回退或外推，必须仅 1 次原始 web 调用: %+v", msgs)
			}
		})
	}

	// 非 web 渠道同样只调用一次并保留原始目标。
	p, host := newFixture(t, testConfig(), now)
	host.sendResult = &pluginsdk.NotifySendResponse{Success: false, Message: "通知渠道未注册: telegram"}
	p.sendCommandMessage(context.Background(), "telegram", "99999999", "99999999", "站点数据刷新完成！")
	msgs := host.messagesSnapshot()
	if len(msgs) != 1 || msgs[0].Channel != "telegram" || msgs[0].ChatID != "99999999" {
		t.Fatalf("非 web 渠道参数不应改变: %+v", msgs)
	}
}

func TestOnEventWebCommandUsesWebChannelForBothReplies(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Notify = false
	cfg.SItemMsg = false
	p, host := newFixture(t, cfg, now)
	host.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, Ratio: 2, UpdatedDay: "2026-12-30"})
	host.sendResult = &pluginsdk.NotifySendResponse{Success: true, Delivered: 1}

	if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{
		Type: pluginsdk.EventPluginAction,
		Payload: map[string]any{
			"action": "site_daily_statistic", "command": "/site_daily_statistic",
			"channel": "web", "userid": "alice", "chat_id": "alice",
		},
	}); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool { return len(host.messagesSnapshot()) >= 2 })
	msgs := host.messagesSnapshot()
	if len(msgs) != 2 || msgs[0].Title != "开始刷新站点数据 ..." || msgs[1].Title != "站点数据刷新完成！" {
		t.Fatalf("命令回执标题/数量异常: %+v", msgs)
	}
	for _, m := range msgs {
		if m.Channel != "web" || m.UserID != "alice" || m.ChatID != "alice" {
			t.Fatalf("新宿主下 web 命令回执应直达 Web 消息中心并保留目标: %+v", m)
		}
	}
}

func TestOnEventWebCommandFailureDoesNotFallback(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Notify = false
	cfg.SItemMsg = false
	p, host := newFixture(t, cfg, now)
	host.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, Ratio: 2, UpdatedDay: "2026-12-30"})
	// 即使第一条回执返回失败，也只调用一次，不外推到 Channel=""。
	host.sendResult = &pluginsdk.NotifySendResponse{Success: false, Message: "通知渠道未注册: web"}

	if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{
		Type: pluginsdk.EventPluginAction,
		Payload: map[string]any{
			"action": "site_daily_statistic", "command": "/site_daily_statistic",
			"channel": "web", "userid": "alice", "chat_id": "alice",
		},
	}); err != nil {
		t.Fatalf("OnEvent: %v", err)
	}
	waitFor(t, 2*time.Second, func() bool { return len(host.messagesSnapshot()) >= 2 })
	time.Sleep(50 * time.Millisecond)
	msgs := host.messagesSnapshot()
	if len(msgs) != 2 {
		t.Fatalf("两条回执各仅调用 1 次 SendMessage（无回退），总消息数应为 2，实际 %d", len(msgs))
	}
	for _, m := range msgs {
		if m.Channel != "web" || m.UserID != "alice" || m.ChatID != "alice" {
			t.Fatalf("所有回执均应直接走原始 channel=web，不得外推: %+v", m)
		}
	}
}

func TestSiteUserDataLastRefreshOKMinimalFailureProjection(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)

	// 1) 从未成功、仅失败的 #590 最小投影：不能伪造成当日 0 值数据。
	cfg := testConfig()
	cfg.Notify = false
	cfg.SItemMsg = false
	cfg.RemoveFailed = true
	p, host := newFixture(t, cfg, now)
	host.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	host.setUserData(pluginsdk.SiteUserDataItem{
		SiteID: 1, Name: "A", Domain: "a.example",
		LastRefreshOK: g7BoolPtr(false), SeedingSizeKnown: g7BoolPtr(false), LastErrorCode: "network",
	})
	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refreshAllSiteData: %v", err)
	}
	var saved map[string]SiteData
	if ok := host.getKV(dayKey("2026-12-30"), &saved); !ok || len(saved) != 0 {
		t.Fatalf("失败占位投影不应写入统计数据: ok=%v data=%v", ok, saved)
	}
	res, errMsg := p.refreshByDomain(context.Background(), "a.example")
	if res != nil || errMsg != "站点 a.example 刷新数据失败，未获取到数据" {
		t.Fatalf("按域名刷新对失败占位投影应返回无数据: res=%#v msg=%q", res, errMsg)
	}

	// 2) 最近刷新失败但保留了历史成功快照数值与日期：仍按历史成功数据统计。
	host.setUserData(pluginsdk.SiteUserDataItem{
		SiteID: 1, Name: "A", Domain: "a.example", Upload: 3 * gib, Ratio: 1.5,
		UpdatedDay: "2026-12-29", LastRefreshOK: g7BoolPtr(false),
	})
	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refreshAllSiteData (历史快照): %v", err)
	}
	if ok := host.getKV(dayKey("2026-12-30"), &saved); !ok || saved["A"].Upload != 3*gib || saved["A"].UpdatedAt != "2026-12-29" {
		t.Fatalf("应保留历史成功快照及其日期: %+v", saved["A"])
	}
	if r2, m2 := p.refreshByDomain(context.Background(), "a.example"); r2 == nil || m2 != "" {
		t.Fatalf("历史成功快照应可用于按域名查询: r=%#v m=%q", r2, m2)
	}

	// 3) 旧宿主（不返回 LastRefreshOK，nil）保持原有行为。
	host.setUserData(pluginsdk.SiteUserDataItem{
		SiteID: 1, Name: "A", Domain: "a.example", Upload: 4 * gib, UpdatedDay: "2026-12-30",
	})
	if err := p.refreshAllSiteData(context.Background(), false); err != nil {
		t.Fatalf("refreshAllSiteData (旧宿主): %v", err)
	}
	if ok := host.getKV(dayKey("2026-12-30"), &saved); !ok || saved["A"].Upload != 4*gib {
		t.Fatalf("LastRefreshOK=nil 时应照常统计: %+v", saved["A"])
	}
}

func TestSDSManifestUnchangedContracts(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("LoadManifestFile: %v", err)
	}
	if m.Version != pluginVersion || m.MinCoreVersion != "1.0.19-0" {
		t.Fatalf("version/min_core_version 不得改动: %s / %s", m.Version, m.MinCoreVersion)
	}
	wantPerms := []string{"config:read", "config:write", "kv:read", "kv:write", "site:read", "site:userdata:read", "notify:send", "ui:esm"}
	if !reflect.DeepEqual(m.Permissions, wantPerms) {
		t.Fatalf("权限集合不应新增 site:userdata:refresh 等高耗权限: %v", m.Permissions)
	}
	if !reflect.DeepEqual(m.Events, []string{pluginsdk.EventPluginAction, pluginsdk.EventSiteUserDataRefreshed}) {
		t.Fatalf("events 应仅为 plugin.action: %v", m.Events)
	}
	if m.UI.IframeEntry != "ui/index.html" || m.UI.DashboardWidget == nil || m.UI.DashboardWidget.IframeEntry != "ui/dashboard.html" {
		t.Fatalf("ui / dashboard_widget 入口异常: %+v", m.UI)
	}
}
