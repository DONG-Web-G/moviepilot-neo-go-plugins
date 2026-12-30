package main

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// hostSanitizeSiteUserDataPayload 复刻宿主 internal/pluginhost/events.go 中
// sanitizeSiteUserDataRefreshedPayload 的最终输出步骤：
// 先按白名单规整 scope/site_id/site_ids，再构造 SiteUserDataRefreshedEventData DTO，
// 最后经 toPayloadMap（json.Marshal + json.NewDecoder + UseNumber）转为 map[string]any。
func hostSanitizeSiteUserDataPayload(t *testing.T, scope string, siteID int64, siteIDs []int64) map[string]any {
	t.Helper()
	switch scope {
	case "all", "site", "sites":
	default:
		scope = "all"
	}
	if siteID < 0 {
		siteID = 0
	}
	if scope != "site" {
		siteID = 0
	}
	dto := pluginsdk.SiteUserDataRefreshedEventData{
		Scope: scope, SiteID: siteID, SiteIDs: siteIDs,
		SucceededCount: 1, FailedCount: 0,
		Trigger: "manual", RefreshedAt: "2026-12-30T12:00:00Z",
	}
	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("marshal dto: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("toPayloadMap decode: %v", err)
	}
	return m
}

// deliverUDSPluginEvent 模拟宿主将 sanitize 后的 payload 经 UDS JSON 投递、SDK 无 UseNumber 解码的过程。
func deliverUDSPluginEvent(t *testing.T, evType string, payload map[string]any) pluginsdk.PluginEvent {
	t.Helper()
	raw, err := json.Marshal(pluginsdk.PluginEvent{Type: evType, Payload: payload})
	if err != nil {
		t.Fatalf("marshal wire event: %v", err)
	}
	var out pluginsdk.PluginEvent
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal wire event: %v", err)
	}
	return out
}

func TestR2SiteUserDataRefreshedExactSanitizeAndUDSContract(t *testing.T) {
	host := newFakeHost()
	host.sites = []pluginsdk.SiteSummary{siteSummary(1, "SiteA", "a.example", true), siteSummary(2, "SiteB", "b.example", true)}
	host.userData = &pluginsdk.SiteUserDataResponse{Ready: true, Items: []pluginsdk.SiteUserDataItem{
		userItem(1, "SiteA", "User", "2024-01-01", 100, 100, 1, 10, 1, 0, 0, "2026-12-30", "08:00:00"),
	}}
	p := newTestPlugin(host)
	if _, err := p.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}

	// 1) 多站聚合 scope="sites"：宿主 sanitize 输出省略 site_id，site_ids 经 UseNumber 为 json.Number，
	// 经 UDS 后为 float64；两种形态都必须触发离线快照重算。
	sitesMap := hostSanitizeSiteUserDataPayload(t, "sites", 0, []int64{1, 2})
	if _, exists := sitesMap["site_id"]; exists {
		t.Fatalf("omitempty site_id must be omitted for scope=sites: %#v", sitesMap)
	}
	ids, ok := sitesMap["site_ids"].([]any)
	if !ok || len(ids) != 2 {
		t.Fatalf("unexpected site_ids shape from UseNumber toPayloadMap: %#v", sitesMap["site_ids"])
	}
	if _, ok := ids[0].(json.Number); !ok {
		t.Fatalf("host toPayloadMap with UseNumber must produce json.Number elements, got %T", ids[0])
	}

	for _, tc := range []struct {
		name    string
		payload map[string]any
	}{
		{"host UseNumber map before UDS", sitesMap},
		{"UDS JSON roundtrip float64 map", deliverUDSPluginEvent(t, pluginsdk.EventSiteUserDataRefreshed, sitesMap).Payload},
	} {
		host.userData.Items[0].UserLevel = "Power User"
		p.rows[0].User.UserLevel = "SentinelBeforeSites"
		if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{Type: pluginsdk.EventSiteUserDataRefreshed, Payload: tc.payload}); err != nil {
			t.Fatalf("%s: OnEvent returned error: %v", tc.name, err)
		}
		if p.rows[0].User.UserLevel != "Power User" {
			t.Fatalf("%s: scope=sites must recalc from host snapshot, level=%s", tc.name, p.rows[0].User.UserLevel)
		}
	}

	// 2) 全量刷新 scope="all"（含非法 scope 被宿主 sanitize 归一为 "all" 的形态）也触发重算。
	for _, rawScope := range []string{"all", "unexpected-value"} {
		allMap := hostSanitizeSiteUserDataPayload(t, rawScope, 0, []int64{1})
		if allMap["scope"] != "all" {
			t.Fatalf("sanitizer normalizes non-whitelist scope to all, got %v", allMap["scope"])
		}
		host.userData.Items[0].UserLevel = "Elite User"
		p.rows[0].User.UserLevel = "SentinelBeforeAll"
		if err := p.OnEvent(context.Background(), deliverUDSPluginEvent(t, pluginsdk.EventSiteUserDataRefreshed, allMap)); err != nil {
			t.Fatal(err)
		}
		if p.rows[0].User.UserLevel != "Elite User" {
			t.Fatalf("scope=all must recalc, level=%s", p.rows[0].User.UserLevel)
		}
	}

	// 3) 单站 scope="site"（无论 site_id 有值或因 0 被 omitempty 省略）不触发全量重算。
	for _, siteID := range []int64{1, 0} {
		singleMap := hostSanitizeSiteUserDataPayload(t, "site", siteID, nil)
		p.rows[0].User.UserLevel = "SentinelSingle"
		if err := p.OnEvent(context.Background(), deliverUDSPluginEvent(t, pluginsdk.EventSiteUserDataRefreshed, singleMap)); err != nil {
			t.Fatal(err)
		}
		if p.rows[0].User.UserLevel != "SentinelSingle" {
			t.Fatalf("scope=site (siteID=%d) must NOT trigger full recalc", siteID)
		}
	}

	// 4) 直接面向最新宿主契约：缺 scope 的旧式裸载荷不做兼容推断，不触发重算。
	p.rows[0].User.UserLevel = "SentinelNoScope"
	if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{
		Type: pluginsdk.EventSiteUserDataRefreshed, Payload: map[string]any{"site_id": float64(7)},
	}); err != nil {
		t.Fatal(err)
	}
	if p.rows[0].User.UserLevel != "SentinelNoScope" {
		t.Fatalf("missing scope legacy payload must not trigger recalc, level=%s", p.rows[0].User.UserLevel)
	}

	// 5) 非 site.userdata.refreshed 事件不触发。
	if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{Type: "site.something_else", Payload: map[string]any{"scope": "all"}}); err != nil {
		t.Fatal(err)
	}
	if p.rows[0].User.UserLevel != "SentinelNoScope" {
		t.Fatal("unrelated event type must be ignored")
	}
}

type ptConfigGetHost struct {
	hostAPI
	live map[string]any
}

func (h *ptConfigGetHost) ConfigGet(context.Context) (map[string]any, error) {
	out := make(map[string]any, len(h.live))
	for k, v := range h.live {
		out[k] = v
	}
	return out, nil
}

func TestR2PTSaveConfigMergesLiveHostExtraKeys(t *testing.T) {
	base := newFakeHost()
	wrapped := &ptConfigGetHost{hostAPI: base, live: map[string]any{
		"ext_live_key": "keep-live", "ext_override": "live-val", "cron": "0 1 * * *",
	}}
	p := newTestPlugin(wrapped)
	if err := p.saveConfig(context.Background(), map[string]any{
		"cron": "0 4 * * *", "donor_sites": []string{"SiteA"}, "onlyonce": false, "ext_override": "body-val",
	}); err != nil {
		t.Fatalf("saveConfig: %v", err)
	}
	if len(base.configSaves) != 1 {
		t.Fatalf("expected 1 ConfigSave call, got %d", len(base.configSaves))
	}
	saved := base.configSaves[0]
	if saved["ext_live_key"] != "keep-live" || saved["ext_override"] != "body-val" || saved["cron"] != "0 4 * * *" {
		t.Fatalf("ConfigSave payload must merge live extra keys + explicit body + typed config: %+v", saved)
	}
	if saved["onlyonce"] != false {
		t.Fatalf("onlyonce must be persisted as false: %+v", saved["onlyonce"])
	}
}
