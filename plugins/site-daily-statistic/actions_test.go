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
	// 页面分享率按 JS 数字显示：整数 2.0 应显示 "2"（不是 "2.0"）。
	if after.Sites[1].Name != "B" || after.Sites[1].RatioText != "2" {
		t.Fatalf("integer ratio row mismatch: %+v", after.Sites[1])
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

// TestRefreshByDomainAPIReturnsLatestSnapshot：/refresh_by_domain_daily 复刻上游
// refresh_by_domain 的 success/message/data；Neo 只读宿主最新快照，不写每日 KV。
func TestRefreshByDomainAPIReturnsLatestSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Notify = false
	cfg.SItemMsg = false
	p, host := newFixture(t, cfg, now)
	host.sites = []pluginsdk.SiteSummary{
		{ID: 1, Name: "A", Domain: "a.example", Enabled: true},
		{ID: 2, Name: "B", Domain: "b.example", Enabled: true},
	}
	host.setUserData(pluginsdk.SiteUserDataItem{
		SiteID: 1, Name: "A", Domain: "a.example", Username: "alice", UserLevel: "Elite",
		Upload: 3 * gib, Download: gib, Ratio: 2, Seeding: 7, SeedingSize: 50 * gib,
		Bonus: 1234.56, MessageUnread: 0, UpdatedDay: "2026-12-30",
	})
	env := decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{
		Method: http.MethodGet, Action: "/refresh_by_domain_daily",
		Query: map[string]string{"domain": "https://A.example/", "apikey": "host-api-token"},
	}))
	if !env.Success {
		t.Fatalf("/refresh_by_domain_daily failed: %s", env.Message)
	}
	if env.Message != "站点 https://A.example/ 刷新成功" {
		t.Fatalf("message=%q", env.Message)
	}
	var res RefreshByDomainResult
	if err := json.Unmarshal(env.Data, &res); err != nil {
		t.Fatalf("decode data: %v (%s)", err, string(env.Data))
	}
	if res.SiteID != 1 || res.SiteName != "A" || res.SiteDomain != "a.example" ||
		res.Upload != 3*gib || res.Download != gib || res.Username != "alice" ||
		res.UserLevel != "Elite" || res.Seeding != 7 || res.SeedingSize != 50*gib ||
		res.Bonus != 1234.56 || res.Ratio != 2 || res.UpdatedAt != "2026-12-30" {
		t.Fatalf("refresh data mismatch: %+v", res)
	}
	// 上游 refresh_by_domain 只更新内存 _sites_data：不落盘、不改当日数据/基线。
	var day map[string]SiteData
	if host.getKV(dayKey("2026-12-30"), &day) {
		t.Fatalf("API refresh must not persist daily data: %+v", day)
	}
	if got, _ := p.loadLastUpdateTime(context.Background()); got != "" {
		t.Fatalf("API refresh must not touch baseline, got %q", got)
	}
	if titles := host.titles(); len(titles) != 0 {
		t.Fatalf("sitemsg=false + ratio>=1 should not notify, got %v", titles)
	}
}

// TestRefreshByDomainAPINotifications：上游 __refresh_site_data 会触发未读/分享率提醒，
// 顺序为未读 → 分享率；API 路径保持一致（不落盘，重复调用未读 prev 见 README 限制）。
func TestRefreshByDomainAPINotifications(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	// notify=true 也不会发汇总：上游 refresh_by_domain 只调用 __refresh_site_data，不发完成汇总。
	cfg.Notify = true
	cfg.SItemMsg = true
	p, host := newFixture(t, cfg, now)
	host.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, Ratio: 0.5, MessageUnread: 3, UpdatedDay: "2026-12-30"})

	env := decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{
		Method: http.MethodGet, Action: "/refresh_by_domain_daily", Query: map[string]string{"domain": "a.example"},
	}))
	if !env.Success {
		t.Fatalf("/refresh_by_domain_daily failed: %s", env.Message)
	}
	msgs := host.messagesSnapshot()
	if len(msgs) != 2 {
		t.Fatalf("messages=%d, want 2: %v", len(msgs), host.titles())
	}
	if msgs[0].Title != "站点 A 收到 3 条新消息，请登陆查看" ||
		msgs[1].Title != "【站点分享率低预警】" || msgs[1].Text != "站点 A 分享率 0.5，请注意！" {
		t.Fatalf("API notification order/content mismatch: %+v", msgs)
	}
}

// TestRefreshByDomainAPIFailures：缺失参数/站点不存在/无快照/方法错误文案对齐上游。
func TestRefreshByDomainAPIFailures(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Notify = false
	cfg.SItemMsg = false
	p, host := newFixture(t, cfg, now)
	host.sites = []pluginsdk.SiteSummary{
		{ID: 1, Name: "A", Domain: "a.example", Enabled: true},
		{ID: 2, Name: "B", Domain: "b.example", Enabled: true},
	}
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: gib, Ratio: 2, UpdatedDay: "2026-12-30"})

	cases := []struct {
		name   string
		req    *pluginsdk.ActionRequest
		substr string
	}{
		{"missing domain", &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/refresh_by_domain_daily"}, "缺少 domain 参数"},
		{"unknown domain", &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/refresh_by_domain_daily", Query: map[string]string{"domain": "nope.example"}}, "站点 nope.example 不存在"},
		{"site name not accepted", &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/refresh_by_domain_daily", Query: map[string]string{"domain": "B"}}, "站点 B 不存在"},
		{"no snapshot", &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/refresh_by_domain_daily", Query: map[string]string{"domain": "b.example"}}, "站点 b.example 刷新数据失败，未获取到数据"},
		{"post method", &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/refresh_by_domain_daily", Query: map[string]string{"domain": "a.example"}}, "仅支持 GET 请求"},
	}
	for _, tc := range cases {
		env := decodeAction(t, p.HandleAction(context.Background(), tc.req))
		if env.Success || !strings.Contains(env.Message, tc.substr) {
			t.Fatalf("%s: success=%v message=%q, want substring %q", tc.name, env.Success, env.Message, tc.substr)
		}
	}
	// 宿主 ListSites 失败时同样失败返回，不 panic。
	host.sitesErr = errFake
	env := decodeAction(t, p.HandleAction(context.Background(), &pluginsdk.ActionRequest{
		Method: http.MethodGet, Action: "/refresh_by_domain_daily", Query: map[string]string{"domain": "a.example"},
	}))
	if env.Success || !strings.Contains(env.Message, "读取站点列表失败") {
		t.Fatalf("list error handling mismatch: %+v", env)
	}
}

// TestFindSiteByDomainNormalization：domain 归一化（协议/路径/大小写/www/端口）后精确匹配。
func TestFindSiteByDomainNormalization(t *testing.T) {
	sites := []pluginsdk.SiteSummary{
		{ID: 1, Name: "A", Domain: "a.example"},
		{ID: 2, Name: "B", Domain: "www.b.example"},
	}
	cases := []struct {
		in   string
		want int64
	}{
		{"a.example", 1},
		{"https://A.example/login.php?x=1", 1},
		{"b.example", 2},
		{"http://www.b.example:443/", 2},
		{"a.example.", 1},
		{"A", 0},
		{"", 0},
	}
	for _, tc := range cases {
		s, ok := findSiteByDomain(sites, tc.in)
		if tc.want == 0 {
			if ok {
				t.Errorf("findSiteByDomain(%q) matched %+v, want none", tc.in, s)
			}
			continue
		}
		if !ok || s.ID != tc.want {
			t.Errorf("findSiteByDomain(%q)=%+v ok=%v, want id %d", tc.in, s, ok, tc.want)
		}
	}
}

// TestProxyRefreshByDomainRoute：iframe 代理侧同样支持该 GET 路由，失败保持
// success=false/message（对齐上游 schemas.Response 结构）。
func TestProxyRefreshByDomainRoute(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	cfg := testConfig()
	cfg.Notify = false
	cfg.SItemMsg = false
	p, host := newFixture(t, cfg, now)
	host.sites = []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	host.setUserData(pluginsdk.SiteUserDataItem{SiteID: 1, Name: "A", Upload: 2 * gib, Ratio: 2, UpdatedDay: "2026-12-30"})

	rec := httptest.NewRecorder()
	p.ServeProxyHTTP(rec, httptest.NewRequest(http.MethodGet, "/refresh_by_domain_daily?domain=a.example&apikey=ignored", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy status=%d body=%s", rec.Code, rec.Body.String())
	}
	var env proxyEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode proxy response: %v", err)
	}
	if !env.Success || env.Message != "站点 a.example 刷新成功" {
		t.Fatalf("proxy success mismatch: %+v", env)
	}
	rec = httptest.NewRecorder()
	p.ServeProxyHTTP(rec, httptest.NewRequest(http.MethodGet, "/refresh_by_domain_daily?domain=nope.example", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy failure status=%d, want 200 business failure", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode proxy failure: %v", err)
	}
	if env.Success || env.Message != "站点 nope.example 不存在" {
		t.Fatalf("proxy failure mismatch: %+v", env)
	}
}
