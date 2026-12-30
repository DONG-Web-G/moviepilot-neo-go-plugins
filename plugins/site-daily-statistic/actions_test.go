package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type actionEnvelope struct {
	Success bool            `json:"success"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

type proxyEnvelope struct {
	Success bool            `json:"success"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func decodeAction(t *testing.T, resp *pluginsdk.ActionResponse) actionEnvelope {
	t.Helper()
	var env actionEnvelope
	if err := json.Unmarshal(resp.Body, &env); err != nil {
		t.Fatalf("decode action response: %v (%s)", err, string(resp.Body))
	}
	return env
}

func TestHandleActionStateAndConfig(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Notify = false
	cfg.SItemMsg = false
	p, host := newFixture(t, cfg, now)
	host.sites = []pluginsdk.SiteSummary{
		{ID: 1, Name: "A", Domain: "a.example", Enabled: true},
		{ID: 2, Name: "B", Domain: "b.example", Enabled: true},
		{ID: 3, Name: "C", Domain: "c.example", Enabled: true, Public: true},
	}
	host.setUserData(
		pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Username: "alice", UserLevel: "Elite", Upload: 3 * gib, Download: gib, Ratio: 0.8, Seeding: 2, SeedingSize: 20 * gib, Bonus: 1234.56, UpdatedDay: "2026-12-30"},
		pluginsdk.SiteUserDataItem{SiteID: 2, Name: "B", Upload: gib, Download: 0, Ratio: 2, UpdatedDay: "2026-12-30"},
	)

	env := decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/state"}))
	if !env.Success {
		t.Fatalf("/state failed: %s", env.Message)
	}
	var before StateView
	if err := json.Unmarshal(env.Data, &before); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	if before.HasData || len(before.Sites) != 0 || before.Today != "" {
		t.Fatalf("empty state mismatch: %+v", before)
	}
	if before.TodayUpload.Title != "今日上传（）共 0 GB" || before.TodayDownload.Title != "今日下载（）共 0 GB" {
		t.Fatalf("empty chart title mismatch: %+v", before.TodayUpload)
	}
	if len(before.SiteOptions) != 3 || before.SiteOptions[0].Value != 1 {
		t.Fatalf("site options mismatch: %+v", before.SiteOptions)
	}

	env = decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/refresh"}))
	if !env.Success {
		t.Fatalf("/refresh failed: %s", env.Message)
	}
	env = decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/state"}))
	var after StateView
	if err := json.Unmarshal(env.Data, &after); err != nil {
		t.Fatalf("decode state 2: %v", err)
	}
	if !after.HasData || after.Today != "2026-12-30" || len(after.Sites) != 2 {
		t.Fatalf("state after refresh mismatch: %+v", after)
	}
	if after.Totals.UploadText != "4.0G" || after.Totals.DownloadText != "1.0G" ||
		after.Totals.SeedingText != "2" || after.Totals.SeedingSizeText != "20.0G" {
		t.Fatalf("totals mismatch: %+v", after.Totals)
	}
	if after.Sites[0].Name != "A" || after.Sites[0].BonusText != "1,234.6" || after.Sites[0].RatioText != "0.8" {
		t.Fatalf("rows mismatch: %+v", after.Sites)
	}
	if after.TodayUpload.Title != "今日上传（2026-12-30）共 4.0 GB" || !reflect.DeepEqual(after.TodayUpload.Labels, []string{"A", "B"}) {
		t.Fatalf("pie mismatch: %+v", after.TodayUpload)
	}

	// /config GET
	env = decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/config"}))
	if !env.Success {
		t.Fatalf("/config GET failed: %s", env.Message)
	}
	var cfgMap map[string]any
	_ = json.Unmarshal(env.Data, &cfgMap)
	if cfgMap["cron"] != defaultCron || cfgMap["onlyonce"] != false || cfgMap["dashboard_type"] != "today" {
		t.Fatalf("config map mismatch: %+v", cfgMap)
	}

	// /config POST
	body, _ := json.Marshal(map[string]any{"notify": true, "cron": "0 3 * * *", "dashboard_type": "all"})
	env = decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/config", Body: body}))
	if !env.Success {
		t.Fatalf("/config POST failed: %s", env.Message)
	}
	if cfg := p.currentConfig(); !cfg.Notify || cfg.Cron != "0 3 * * *" || cfg.DashboardType != "all" {
		t.Fatalf("config not updated: %+v", cfg)
	}
	if len(host.savedConfigSnapshot()) != 1 {
		t.Fatalf("ConfigSave calls=%d", len(host.savedConfigSnapshot()))
	}

	// 方法错误
	env = decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/refresh"}))
	if env.Success {
		t.Fatal("/refresh must require POST")
	}
	env = decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/unknown"}))
	if env.Success || !strings.Contains(env.Message, "未知操作") {
		t.Fatalf("unknown action mismatch: %+v", env)
	}
}

func TestHandleActionSaveAdvancesBaseline(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Notify = false
	cfg.SItemMsg = false
	p, host := newFixture(t, cfg, now)
	host.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, Ratio: 2, UpdatedDay: "2026-12-30"})
	if err := p.saveLastUpdateTime(context.Background(), "2026-12-29"); err != nil {
		t.Fatalf("seed baseline: %v", err)
	}
	env := decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/save"}))
	if !env.Success {
		t.Fatalf("/save failed: %s", env.Message)
	}
	if got, _ := p.loadLastUpdateTime(context.Background()); got != "2026-12-30" {
		t.Fatalf("baseline=%q, want 2026-12-30", got)
	}
}

func TestServeProxyHTTPRoutes(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Notify = false
	cfg.SItemMsg = false
	p, host := newFixture(t, cfg, now)
	host.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, Ratio: 2, UpdatedDay: "2026-12-30"})

	call := func(method, path string, body string) (*httptest.ResponseRecorder, proxyEnvelope) {
		var req *http.Request
		if body != "" {
			req = httptest.NewRequest(method, path, strings.NewReader(body))
		} else {
			req = httptest.NewRequest(method, path, nil)
		}
		rec := httptest.NewRecorder()
		p.ServeProxyHTTP(rec, req)
		var env proxyEnvelope
		_ = json.Unmarshal(rec.Body.Bytes(), &env)
		return rec, env
	}

	rec, env := call(http.MethodGet, "/ping", "")
	if rec.Code != http.StatusOK || !env.Success {
		t.Fatalf("ping failed: %d %s", rec.Code, rec.Body.String())
	}
	rec, env = call(http.MethodPost, "/refresh", "")
	if rec.Code != http.StatusOK || !env.Success {
		t.Fatalf("refresh failed: %d %s", rec.Code, rec.Body.String())
	}
	rec, env = call(http.MethodGet, "/state", "")
	if rec.Code != http.StatusOK || !env.Success {
		t.Fatalf("state failed: %d %s", rec.Code, rec.Body.String())
	}
	var state StateView
	_ = json.Unmarshal(env.Data, &state)
	if !state.HasData || len(state.Sites) != 1 {
		t.Fatalf("proxy state mismatch: %+v", state)
	}
	rec, env = call(http.MethodGet, "/config", "")
	if rec.Code != http.StatusOK || !env.Success {
		t.Fatalf("config get failed: %d %s", rec.Code, rec.Body.String())
	}
	rec, env = call(http.MethodPost, "/config", `{"notify":true,"cron":"0 3 * * *"}`)
	if rec.Code != http.StatusOK || !env.Success {
		t.Fatalf("config post failed: %d %s", rec.Code, rec.Body.String())
	}
	if cfg := p.currentConfig(); !cfg.Notify || cfg.Cron != "0 3 * * *" {
		t.Fatalf("proxy config not applied: %+v", cfg)
	}
	rec, env = call(http.MethodPost, "/save", "")
	if rec.Code != http.StatusOK || !env.Success {
		t.Fatalf("save failed: %d %s", rec.Code, rec.Body.String())
	}
	rec, _ = call(http.MethodGet, "/nope", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown path status=%d, want 404", rec.Code)
	}
	rec, _ = call(http.MethodPost, "/config", `{"cron":"bad"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid config status=%d, want 400", rec.Code)
	}
}

func TestUISchemaMatchesUpstreamFields(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	p, host := newFixture(t, testConfig(), now)
	host.sites = threeSites()
	schema, err := p.UISchema(context.Background())
	if err != nil {
		t.Fatalf("UISchema: %v", err)
	}
	if schema.PluginID != pluginID || schema.RenderMode != pluginsdk.RenderModeHybrid {
		t.Fatalf("schema basic mismatch: %+v", schema)
	}
	if len(schema.Tabs) != 2 || schema.Tabs[0].ID != "data" || schema.Tabs[0].Label != "数据" ||
		schema.Tabs[1].ID != "config" || schema.Tabs[1].Label != "配置" {
		t.Fatalf("tabs mismatch: %+v", schema.Tabs)
	}
	dataSec := schema.Tabs[0].Sections[0]
	if dataSec.Kind != pluginsdk.SectionKindDataTable || dataSec.DataAction != "/state" ||
		dataSec.DataPath != "sites" || dataSec.EmptyText != "暂无数据" || len(dataSec.Columns) != 9 {
		t.Fatalf("data section mismatch: %+v", dataSec)
	}
	if dataSec.Columns[0].Label != "站点" || dataSec.Columns[8].Label != "做种体积" {
		t.Fatalf("data columns mismatch: %+v", dataSec.Columns)
	}
	cfgSec := schema.Tabs[1].Sections[0]
	if cfgSec.Kind != pluginsdk.SectionKindForm || cfgSec.DataAction != "/config" || cfgSec.SubmitAction != "/config" {
		t.Fatalf("config section mismatch: %+v", cfgSec)
	}
	if len(cfgSec.Fields) != 10 {
		t.Fatalf("config fields=%d, want 10", len(cfgSec.Fields))
	}
	wantLabels := []string{"启用插件", "发送通知", "立即运行一次", "执行周期", "队列数量", "统计类型", "仪表板组件", "统计站点", "站点未读消息", "移除失效站点"}
	for i, want := range wantLabels {
		if cfgSec.Fields[i].Label != want {
			t.Fatalf("field %d label=%q, want %q", i, cfgSec.Fields[i].Label, want)
		}
	}
	if len(cfgSec.Fields[7].Options) != 4 {
		t.Fatalf("statistic_sites options=%d, want 4", len(cfgSec.Fields[7].Options))
	}
}
