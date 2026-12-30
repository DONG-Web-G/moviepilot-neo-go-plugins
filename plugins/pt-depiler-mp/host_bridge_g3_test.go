package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestG3OnEventMultiSiteScopeAndRealHostPayloadTriggerRecalc(t *testing.T) {
	host := newFakeHost()
	host.sites = []pluginsdk.SiteSummary{siteSummary(1, "HDD", "hdd.example", true)}
	host.userData = &pluginsdk.SiteUserDataResponse{Ready: true, Items: []pluginsdk.SiteUserDataItem{
		userItem(1, "HDD", "User", "2024-01-01", 10, 10, 1, 10, 1, 0, 0, "2026-12-30", "08:00:00"),
	}}
	p := newTestPlugin(host)
	if _, err := p.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}

	// 1) 多站批量刷新汇总事件 scope="sites"（宿主 chain/site.go 批量刷新路径）应触发重算。
	host.userData.Items[0].UserLevel = "Power User"
	p.rows[0].User.UserLevel = "SentinelSites"
	if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{
		Type: pluginsdk.EventSiteUserDataRefreshed,
		Payload: map[string]any{
			"scope": "sites", "site_ids": []any{float64(1)}, "succeeded_count": float64(1), "failed_count": float64(0),
		},
	}); err != nil {
		t.Fatal(err)
	}
	if p.rows[0].User.UserLevel != "Power User" {
		t.Fatalf("scope=sites should trigger local snapshot recalc, got %+v", p.rows[0].User)
	}

	// 2) 按宿主 pluginsdk.SiteUserDataRefreshedEventData JSON 序列化再反序列化为 map（模拟 UDS 真实投递）。
	raw, err := json.Marshal(pluginsdk.SiteUserDataRefreshedEventData{
		Scope: "all", SiteIDs: []int64{1}, SucceededCount: 1, FailedCount: 0,
		Trigger: "scheduler", RefreshedAt: "2026-12-30T12:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	host.userData.Items[0].UserLevel = "Elite User"
	if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{Type: pluginsdk.EventSiteUserDataRefreshed, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	if p.rows[0].User.UserLevel != "Elite User" {
		t.Fatalf("real host all-scope event payload should trigger recalc, got %+v", p.rows[0].User)
	}

	// 3) scope="site" 单站刷新仍保持上游口径跳过一次性全站缓存重算。
	p.rows[0].User.UserLevel = "SentinelSingle"
	if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{
		Type: pluginsdk.EventSiteUserDataRefreshed, Payload: map[string]any{"scope": "site", "site_id": float64(1)},
	}); err != nil {
		t.Fatal(err)
	}
	if p.rows[0].User.UserLevel != "SentinelSingle" {
		t.Fatalf("scope=site should NOT trigger full recalc, got %+v", p.rows[0].User)
	}
}

func TestG3PTConfigSaveAndInitOnlyOncePreserveExtraKeys(t *testing.T) {
	host := newFakeHost()
	p := newTestPlugin(host)

	if err := p.saveConfig(context.Background(), map[string]any{
		"cron":        "0 4 * * *",
		"donor_sites": []string{"SiteA"},
		"extra_cfg":   "keep-save",
	}); err != nil {
		t.Fatalf("saveConfig failed: %v", err)
	}
	if len(host.configSaves) == 0 {
		t.Fatal("expected ConfigSave to be called")
	}
	saved := host.configSaves[len(host.configSaves)-1]
	if saved["extra_cfg"] != "keep-save" {
		t.Fatalf("saveConfig dropped unknown key: %+v", saved)
	}
	if saved["onlyonce"] != false {
		t.Fatalf("saveConfig must force onlyonce=false, got %v", saved["onlyonce"])
	}

	// Init 消费 onlyonce=true 时的 ConfigSave 回写也必须保留宿主透传的未知配置键。
	_, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Config: map[string]any{"onlyonce": true, "cron": "0 5 * * *", "extra_init_key": "keep-init"},
	})
	if err != nil {
		t.Fatalf("initWithHost failed: %v", err)
	}
	saved = host.configSaves[len(host.configSaves)-1]
	if saved["onlyonce"] != false || saved["extra_init_key"] != "keep-init" {
		t.Fatalf("init onlyonce writeback lost fields: %+v", saved)
	}
}

func TestG3PTManifestLoad(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("LoadManifestFile failed: %v", err)
	}
	found := false
	for _, ev := range m.Events {
		if ev == pluginsdk.EventSiteUserDataRefreshed {
			found = true
		}
	}
	if !found {
		t.Fatalf("manifest must subscribe %s, events=%v", pluginsdk.EventSiteUserDataRefreshed, m.Events)
	}
}
