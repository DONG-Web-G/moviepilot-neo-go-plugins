package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func providerHost(router *forumRouter, sites []pluginsdk.SiteSummary, records []map[string]any) (*fakeHost, *richFakeHost) {
	base := newFakeHost()
	base.setNetHandler(router.handler())
	base.sites = sites
	return base, &richFakeHost{fakeHost: base, siteData: records}
}

func findForumRequest(reqs []pluginsdk.NetFetchRequest, method, path string) *pluginsdk.NetFetchRequest {
	for i := range reqs {
		if reqs[i].Method == method && strings.HasSuffix(reqs[i].URL, path) {
			return &reqs[i]
		}
	}
	return nil
}

func TestSyncPTLifeGapHonestDegradation(t *testing.T) {
	host := newFakeHost()
	p := newTestPlugin(t, host, cfgWith(map[string]any{
		"api_key": testAPIKey, "timed_update_retry_count": 1, "timed_update_retry_interval": 2,
	}))
	ok := p.syncPTLife(context.Background(), syncPTOptions{IsScheduledRun: true})
	if ok {
		t.Fatal("宿主缺少 site.userdata 时 PT 同步应失败")
	}
	if len(host.netRequestsCopy()) != 0 {
		t.Fatal("缺口场景不得伪造请求或上传空快照")
	}
	if p.timedUpdateCurrentRetry != 1 {
		t.Errorf("同步重试计数=%d，期望 1", p.timedUpdateCurrentRetry)
	}
	due, pending := p.nextRun(jobInfoRetry)
	if !pending {
		t.Fatal("定时同步失败应按配置安排重试")
	}
	if want := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC); !due.Equal(want) {
		t.Errorf("重试时间=%v，期望 %v", due, want)
	}
	msgs := host.messagesCopy()
	if len(msgs) != 1 {
		t.Fatalf("通知数量=%d", len(msgs))
	}
	if msgs[0].Title != "【❌ 蜂巢信息定时更新失败】" {
		t.Errorf("标题=%q", msgs[0].Title)
	}
	wantText := "📢 执行结果\n━━━━━━━━━━\n🕐 时间：2026-12-29 10:00:00\n❌ 状态：PT 人生同步失败\n💬 原因：" + statsUnavailableMessage + "\n━━━━━━━━━━\n🔄 重试信息\n• 下次重试：2026-12-29 12:00:00\n• 重试进度：1/1\n━━━━━━━━━━\n"
	if msgs[0].Text != wantText {
		t.Errorf("失败通知正文异常:\nwant: %q\ngot:  %q", wantText, msgs[0].Text)
	}
	mustContain(t, msgs[0].Text, "#531")
}

func TestSyncPTLifeManualFailureNoRetryButNotifies(t *testing.T) {
	host := newFakeHost()
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	if p.syncPTLife(context.Background(), syncPTOptions{}) {
		t.Fatal("应立即失败")
	}
	if _, pending := p.nextRun(jobInfoRetry); pending {
		t.Error("非定时触发的失败不应安排定时重试")
	}
	msgs := host.messagesCopy()
	if len(msgs) != 1 || !strings.Contains(msgs[0].Text, "#531") {
		t.Fatalf("立即同步失败通知异常: %+v", msgs)
	}
	if strings.Contains(msgs[0].Text, "重试信息") {
		t.Error("无重试任务时不应出现重试信息")
	}
}

func TestSyncPTLifeNotReadyLocalRetryChain(t *testing.T) {
	router := newForumRouter()
	_, rich := providerHost(router, nil, nil)
	rich.siteData = []map[string]any{}
	p := newTestPlugin(t, rich, cfgWith(map[string]any{
		"api_key": testAPIKey, "timed_update_retry_count": 1, "timed_update_retry_interval": 2,
	}))
	ctx := context.Background()

	// 第 1 次：MP 站点统计尚未加载 → 30s 本地重试，不发送失败通知。
	if p.syncPTLife(ctx, syncPTOptions{IsScheduledRun: true}) {
		t.Fatal("空统计应视为未就绪")
	}
	if len(rich.messagesCopy()) != 0 {
		t.Fatal("未就绪本地重试不应发送失败通知")
	}
	due, pending := p.nextRun(jobLocalStatsRetry)
	if !pending || !due.Equal(time.Date(2026, 12, 29, 10, 0, 30, 0, time.UTC)) {
		t.Errorf("首次本地重试时间=%v pending=%v", due, pending)
	}
	if p.timedUpdateCurrentRetry != 0 {
		t.Error("未就绪重试不应增加同步重试计数")
	}
	if _, pending := p.nextRun(jobInfoRetry); pending {
		t.Error("未就绪重试阶段不应安排同步重试")
	}

	// 第 2/3 次本地重试：90s、180s。
	if p.syncPTLife(ctx, syncPTOptions{IsScheduledRun: true, IsRetry: true, RetryBatchID: "batch-x", LocalRetryAttempt: 1}) {
		t.Fatal("仍应未就绪")
	}
	due, _ = p.nextRun(jobLocalStatsRetry)
	if !due.Equal(time.Date(2026, 12, 29, 10, 1, 30, 0, time.UTC)) {
		t.Errorf("第二次本地重试时间=%v", due)
	}
	if p.syncPTLife(ctx, syncPTOptions{IsScheduledRun: true, IsRetry: true, RetryBatchID: "batch-x", LocalRetryAttempt: 2}) {
		t.Fatal("仍应未就绪")
	}
	due, _ = p.nextRun(jobLocalStatsRetry)
	if !due.Equal(time.Date(2026, 12, 29, 10, 3, 0, 0, time.UTC)) {
		t.Errorf("第三次本地重试时间=%v", due)
	}
	if len(rich.messagesCopy()) != 0 {
		t.Fatal("本地重试阶段不应发送失败通知")
	}

	// 第 4 次（attempt=3 之后仍失败）：本地重试耗尽 → 安排同步重试并通知。
	if p.syncPTLife(ctx, syncPTOptions{IsScheduledRun: true, IsRetry: true, RetryBatchID: "batch-x", LocalRetryAttempt: 3}) {
		t.Fatal("仍应未就绪")
	}
	if p.timedUpdateCurrentRetry != 1 {
		t.Errorf("耗尽本地重试后应计入同步重试: %d", p.timedUpdateCurrentRetry)
	}
	if _, pending := p.nextRun(jobInfoRetry); !pending {
		t.Error("应安排同步重试")
	}
	msgs := rich.messagesCopy()
	if len(msgs) != 1 || msgs[0].Title != "【❌ 蜂巢信息定时更新失败】" {
		t.Fatalf("耗尽本地重试后通知异常: %+v", msgs)
	}
	if len(rich.netRequestsCopy()) != 0 {
		t.Error("统计未就绪阶段不应请求论坛")
	}
}

func TestSyncPTLifeSuccessWithProviderAndFiltering(t *testing.T) {
	router := newForumRouter()
	router.on("PUT", pathSnapshot, 200, map[string]any{"data": map[string]any{"siteCount": 1}})
	router.on("GET", pathStatus, 200, map[string]any{"data": map[string]any{"ptCircle": false, "active": true, "connected": true}})
	sites := []pluginsdk.SiteSummary{
		// Neo SiteSummary 只有 Domain（域名键/主机名），没有上游 indexer.url；见 README 已知差异。
		{ID: 101, Name: "站点A", Domain: "a.example", Enabled: true},
		{ID: 102, Name: "站点B", Domain: "b.example", Enabled: true},
		{ID: 103, Name: "站点C", Domain: "c.example", Enabled: false}, // 停用站点，不应进入快照
	}
	records := []map[string]any{
		{"name": "站点A", "domain": "old.example", "username": "old", "userid": "1", "upload": 1, "updated_at": "2026-12-28T01:00:00Z"},
		{"name": "站点D", "domain": "d.example", "username": "d", "userid": "4", "upload": 4, "updated_at": "2026-12-29T01:00:00Z"},
		{"name": "站点B", "domain": "b.example", "username": "bob", "userid": "2", "upload": 2, "err_msg": "auth failed", "updated_at": "2026-12-29T01:00:00Z"},
		{"name": "站点C", "domain": "c.example", "username": "carol", "userid": "3", "upload": 3, "updated_at": "2026-12-29T01:00:00Z"},
		{"name": "站点A", "domain": "a.example", "username": "alice", "userid": "12345", "user_level": "Power User", "join_at": "2020-01-02", "upload": 1073741824, "download": 536870912, "bonus": 1234.5, "seeding": 10, "seeding_size": 2147483648, "updated_at": "2026-12-29T01:00:00Z"},
	}
	base, rich := providerHost(router, sites, records)
	p := newTestPlugin(t, rich, cfgWith(map[string]any{"api_key": testAPIKey}))
	if !p.syncPTLife(context.Background(), syncPTOptions{IsScheduledRun: true}) {
		t.Fatal("同步应成功")
	}
	reqs := router.requestsCopy()
	snap := findForumRequest(reqs, "PUT", pathSnapshot)
	if snap == nil {
		t.Fatal("缺少快照上传请求")
	}
	body := decodeMap(t, snap.Body)
	if safeNonnegativeInt(body["schemaVersion"]) != 2 || body["instanceId"] != testInstanceID ||
		body["pluginVersion"] != "1.0.1" || body["moviePilotVersion"] != "1.0.16" {
		t.Errorf("快照元数据异常: %v", body)
	}
	if body["collectedAt"] != "2026-12-29T10:00:00+00:00" {
		t.Errorf("collectedAt=%v", body["collectedAt"])
	}
	batchID, _ := body["clientBatchId"].(string)
	if !strings.HasPrefix(batchID, testInstanceID+"-") || len(batchID) != 64 {
		t.Errorf("clientBatchId=%q", batchID)
	}
	siteList := body["sites"].([]any)
	if len(siteList) != 1 {
		t.Fatalf("归一化站点数量=%d，期望 1（只保留启用、受管且最新有效的站点 A）: %v", len(siteList), siteList)
	}
	site := siteList[0].(map[string]any)
	wantStrings := map[string]string{
		// domain 取 Neo SiteSummary.Domain（已知差异：上游取 indexer.url）。
		"name": "站点A", "domain": "a.example", "mpSiteId": "101", "siteUserId": "12345",
		"username": "alice", "userLevel": "Power User", "bonus": "1234.5", "joinAt": "2020-01-02",
	}
	for k, want := range wantStrings {
		if site[k] != want {
			t.Errorf("site.%s=%#v，期望 %q", k, site[k], want)
		}
	}
	if safeNonnegativeInt(site["upload"]) != 1073741824 || safeNonnegativeInt(site["download"]) != 536870912 ||
		safeNonnegativeInt(site["seeding"]) != 10 || safeNonnegativeInt(site["seedingSize"]) != 2147483648 {
		t.Errorf("site 数值字段异常: %v", site)
	}
	// 成功通知 + 状态落盘；status 无圈子 → 不产生圈子通知。
	msgs := base.messagesCopy()
	if len(msgs) != 1 || msgs[0].Title != "【✅ 蜂巢 PT 人生同步成功】" || msgs[0].Text != "已上传 1 个站点的最新快照。" {
		t.Fatalf("成功通知异常: %+v", msgs)
	}
	if got, ok := base.kvValue(kvLastPushTime); !ok || got != `"2026-12-29 10:00:00"` {
		t.Errorf("last_push_time=%q ok=%v", got, ok)
	}
	if p.timedUpdateCurrentRetry != 0 {
		t.Error("成功后同步重试计数应清零")
	}
	if _, pending := p.nextRun(jobInfoRetry); pending {
		t.Error("成功后不应保留同步重试任务")
	}
	if _, pending := p.nextRun(jobLocalStatsRetry); pending {
		t.Error("成功后不应保留本地统计重试任务")
	}
}

func TestSyncPTLifeReusesProvidedBatchID(t *testing.T) {
	router := newForumRouter()
	router.on("PUT", pathSnapshot, 200, map[string]any{"data": map[string]any{"siteCount": 1}})
	router.on("GET", pathStatus, 200, map[string]any{"data": map[string]any{"ptCircle": false, "active": true}})
	sites := []pluginsdk.SiteSummary{{ID: 1, Name: "A", Domain: "a.example", Enabled: true}}
	records := []map[string]any{{"name": "A", "username": "u", "userid": "1", "upload": 10, "updated_at": "2026-12-29T01:00:00Z"}}
	_, rich := providerHost(router, sites, records)
	p := newTestPlugin(t, rich, cfgWith(map[string]any{"api_key": testAPIKey}))
	if !p.syncPTLife(context.Background(), syncPTOptions{IsScheduledRun: true, IsRetry: true, RetryBatchID: "fixed-batch-id"}) {
		t.Fatal("同步应成功")
	}
	snap := findForumRequest(router.requestsCopy(), "PUT", pathSnapshot)
	if snap == nil {
		t.Fatal("缺少快照请求")
	}
	body := decodeMap(t, snap.Body)
	if body["clientBatchId"] != "fixed-batch-id" {
		t.Errorf("重试必须复用同一客户端批次号，实际=%v", body["clientBatchId"])
	}
}

func TestSyncPTLifeNoKeyAndPushDisabled(t *testing.T) {
	host := newFakeHost()
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": ""}))
	if p.syncPTLife(context.Background(), syncPTOptions{IsScheduledRun: true}) {
		t.Fatal("无 Key 应失败")
	}
	msgs := host.messagesCopy()
	if len(msgs) != 1 || !strings.Contains(msgs[0].Text, "未配置 MP 专用 API Key") {
		t.Fatalf("无 Key 定时失败通知异常: %+v", msgs)
	}
	if len(host.netRequestsCopy()) != 0 {
		t.Error("无 Key 不应发请求")
	}
	if _, pending := p.nextRun(jobInfoRetry); pending {
		t.Error("无 Key 不属于快照失败重试范围")
	}

	host2 := newFakeHost()
	p2 := newTestPlugin(t, host2, cfgWith(map[string]any{"api_key": testAPIKey, "mp_push_enabled": false}))
	if p2.syncPTLife(context.Background(), syncPTOptions{IsScheduledRun: true}) {
		t.Fatal("关闭 PT 人生同步应直接返回")
	}
	if len(host2.messagesCopy()) != 0 || len(host2.netRequestsCopy()) != 0 {
		t.Error("关闭 PT 人生同步不应通知或请求")
	}
}

func TestApiSyncSuccessAndStatusReadFailure(t *testing.T) {
	router := newForumRouter()
	router.on("PUT", pathSnapshot, 200, map[string]any{"data": map[string]any{"siteCount": 1, "totalUpload": 10}})
	router.on("GET", pathStatus, 200, map[string]any{"data": map[string]any{"ptCircle": false, "active": true}})
	sites := []pluginsdk.SiteSummary{{ID: 7, Name: "A", Domain: "a.example", Enabled: true}}
	records := []map[string]any{{"name": "A", "username": "u", "userid": "1", "upload": 10, "updated_at": "2026-12-29T01:00:00Z"}}
	base, rich := providerHost(router, sites, records)
	p := newTestPlugin(t, rich, cfgWith(map[string]any{"api_key": testAPIKey}))
	result, err := p.apiSync(context.Background())
	if err != nil {
		t.Fatalf("手动同步应成功: %v", err)
	}
	if safeNonnegativeInt(result["siteCount"]) != 1 {
		t.Errorf("result=%v", result)
	}
	paths := router.paths()
	if len(paths) != 2 || paths[0] != "PUT "+pathSnapshot || paths[1] != "GET "+pathStatus {
		t.Errorf("请求序列=%v", paths)
	}
	if len(base.messagesCopy()) != 0 {
		t.Error("手动同步 api_sync 不应发送结果通知")
	}

	// 上传成功但 status 读取失败：按上游 api_sync 语义本次调用应失败。
	router2 := newForumRouter()
	router2.on("PUT", pathSnapshot, 200, map[string]any{"data": map[string]any{"siteCount": 1}})
	router2.on("GET", pathStatus, 500, map[string]any{"message": "status down"})
	_, rich2 := providerHost(router2, sites, records)
	p2 := newTestPlugin(t, rich2, cfgWith(map[string]any{"api_key": testAPIKey}))
	p2.sleepFn = func(time.Duration) {} // GET /status 的 5xx 会按上游语义重试 3 次，测试跳过退避等待
	_, err = p2.apiSync(context.Background())
	if err == nil || !strings.Contains(err.Error(), "status down") {
		t.Errorf("status 读取失败应使 api_sync 返回错误: %v", err)
	}
}

// TestApiSyncSecondStatusReadFailureStillSucceeds 复现审计 1.2：
// api_sync 首次 GET /status 返回 syncRequest → 上传快照成功 → 再次 GET /status 返回 500。
// 上游 _sync_if_requested 的 try 块吞掉第二次读取失败并返回原 status，api_sync 仍成功且执行
// notifyStatusTransition；只有首次 GET 失败才失败。
func TestApiSyncSecondStatusReadFailureStillSucceeds(t *testing.T) {
	router := newForumRouter()
	router.on("PUT", pathSnapshot, 200, map[string]any{"data": map[string]any{"siteCount": 1}})
	statusCalls := 0
	router.onFunc("GET", pathStatus, func(req pluginsdk.NetFetchRequest) (int, map[string]string, string) {
		statusCalls++
		if statusCalls == 1 {
			return 200, map[string]string{"Content-Type": "application/json"},
				`{"data":{"ptCircle":true,"active":true,"syncRequest":{"requestedAt":"2026-12-29T09:30:00Z"}}}`
		}
		return 500, map[string]string{"Content-Type": "application/json"}, `{"message":"status down"}`
	})
	sites := []pluginsdk.SiteSummary{{ID: 7, Name: "A", Domain: "a.example", Enabled: true}}
	records := []map[string]any{{"name": "A", "username": "u", "userid": "1", "upload": 10, "updated_at": "2026-12-29T01:00:00Z"}}
	base, rich := providerHost(router, sites, records)
	p := newTestPlugin(t, rich, cfgWith(map[string]any{"api_key": testAPIKey}))
	p.sleepFn = func(time.Duration) {} // 第二次 GET 的 5xx 会按上游语义重试 3 次，跳过退避等待

	resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/fengchao_sync"})
	body := actionJSON(t, resp)
	if body["success"] != true {
		t.Fatalf("/fengchao_sync 应成功（第二次 status 读取失败只告警）: %v", body)
	}
	// 首次读取成功 1 次 + 第二次读取按上游重试 3 次（500 初始 + 2 次重试）。
	if statusCalls != 1+len(apiTransportRetryDelays)+1 {
		t.Errorf("GET /status 调用次数=%d，期望 %d", statusCalls, 1+len(apiTransportRetryDelays)+1)
	}
	// 首次同步本身上传 1 次；syncRequest 再上传 1 次，且只上传一次（没有重复上传）。
	putCount := 0
	for _, req := range router.requestsCopy() {
		if req.Method == "PUT" && strings.HasSuffix(req.URL, pathSnapshot) {
			putCount++
		}
	}
	if putCount != 2 {
		t.Errorf("快照上传次数=%d，期望 2（首次同步 1 次 + syncRequest 1 次）", putCount)
	}
	if got, ok := p.fakeKVLastSyncRequest(); !ok || got != "2026-12-29T09:30:00Z" {
		t.Errorf("last_sync_request 未保存: %q ok=%v", got, ok)
	}
	// notifyStatusTransition 仍基于首次 status 执行：previous 无圈子 → 首次圈子认证通过通知。
	msgs := base.messagesCopy()
	if len(msgs) != 1 || msgs[0].Title != "【✅ 蜂巢 PT 圈子认证通过】" {
		t.Fatalf("应基于首次 status 执行 notifyStatusTransition: %+v", msgs)
	}
	if st := p.cachedStatus(); st["ptCircle"] != true {
		t.Errorf("last_status 应缓存首次 status: %#v", st)
	}
}

// TestSyncPTLifeSkipsDisabledSites 验证 #531 预留路径按 SiteSummary.Enabled 过滤：
// 停用站点即使有用户统计，也不进入受管快照。
func TestSyncPTLifeSkipsDisabledSites(t *testing.T) {
	router := newForumRouter()
	router.on("PUT", pathSnapshot, 200, map[string]any{"data": map[string]any{"siteCount": 1}})
	router.on("GET", pathStatus, 200, map[string]any{"data": map[string]any{"ptCircle": false, "active": true}})
	sites := []pluginsdk.SiteSummary{
		{ID: 1, Name: "启用站", Domain: "enabled.example", Enabled: true},
		{ID: 2, Name: "停用站", Domain: "disabled.example", Enabled: false},
	}
	records := []map[string]any{
		{"name": "启用站", "username": "on", "userid": "1", "upload": 10, "updated_at": "2026-12-29T01:00:00Z"},
		{"name": "停用站", "username": "off", "userid": "2", "upload": 20, "updated_at": "2026-12-29T01:00:00Z"},
	}
	base, rich := providerHost(router, sites, records)
	p := newTestPlugin(t, rich, cfgWith(map[string]any{"api_key": testAPIKey}))
	if !p.syncPTLife(context.Background(), syncPTOptions{IsScheduledRun: true}) {
		t.Fatal("同步应成功")
	}
	snap := findForumRequest(router.requestsCopy(), "PUT", pathSnapshot)
	if snap == nil {
		t.Fatal("缺少快照上传请求")
	}
	body := decodeMap(t, snap.Body)
	siteList := body["sites"].([]any)
	if len(siteList) != 1 {
		t.Fatalf("快照站点数=%d，期望 1（停用站点被过滤）: %v", len(siteList), siteList)
	}
	site := siteList[0].(map[string]any)
	if site["name"] != "启用站" || site["mpSiteId"] != "1" || site["domain"] != "enabled.example" {
		t.Errorf("快照站点异常: %v", site)
	}
	if strings.Contains(snap.Body, "停用站") || strings.Contains(snap.Body, "disabled.example") {
		t.Error("停用站点不应出现在快照请求中")
	}
	_ = base
}

func TestSyncIfRequestedUploadsAndRecordsRequest(t *testing.T) {
	router := newForumRouter()
	router.on("PUT", pathSnapshot, 200, map[string]any{"data": map[string]any{"siteCount": 1}})
	router.onFunc("GET", pathStatus, func(req pluginsdk.NetFetchRequest) (int, map[string]string, string) {
		return 200, map[string]string{"Content-Type": "application/json"}, `{"data":{"ptCircle":true,"active":true,"syncRequest":null}}`
	})
	sites := []pluginsdk.SiteSummary{{ID: 7, Name: "A", Domain: "a.example", Enabled: true}}
	records := []map[string]any{{"name": "A", "username": "u", "userid": "1", "upload": 10, "updated_at": "2026-12-29T01:00:00Z"}}
	_, rich := providerHost(router, sites, records)
	p := newTestPlugin(t, rich, cfgWith(map[string]any{"api_key": testAPIKey}))

	status := map[string]any{"syncRequest": map[string]any{"requestedAt": "2026-12-29T09:30:00Z"}, "ptCircle": true}
	updated := p.syncIfRequested(context.Background(), status)
	if updated["ptCircle"] != true {
		t.Errorf("应返回刷新后的状态: %v", updated)
	}
	paths := router.paths()
	if len(paths) != 2 || paths[0] != "PUT "+pathSnapshot || paths[1] != "GET "+pathStatus {
		t.Errorf("请求序列=%v", paths)
	}
	if got, ok := p.fakeKVLastSyncRequest(); !ok || got != "2026-12-29T09:30:00Z" {
		t.Errorf("last_sync_request 未保存: %q ok=%v", got, ok)
	}
	// 同一个 requestedAt 再次出现时不应重复上传。
	before := len(router.requestsCopy())
	_ = p.syncIfRequested(context.Background(), status)
	if len(router.requestsCopy()) != before {
		t.Error("相同 requestedAt 不应重复同步")
	}
	// 无 syncRequest 时直接返回。
	if got := p.syncIfRequested(context.Background(), map[string]any{"ptCircle": true}); got["ptCircle"] != true {
		t.Error("无 syncRequest 应原样返回")
	}
}

func (p *Plugin) fakeKVLastSyncRequest() (string, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.lastSyncRequest, p.lastSyncRequest != ""
}

func TestSyncIfRequestedPushFailureKeepsStatus(t *testing.T) {
	host := newFakeHost() // 无站点统计能力 → 快照上传失败
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	status := map[string]any{"syncRequest": map[string]any{"requestedAt": "2026-12-29T09:30:00Z"}, "ptCircle": true}
	updated := p.syncIfRequested(context.Background(), status)
	if updated["ptCircle"] != true {
		t.Error("应返回原状态")
	}
	if len(host.netRequestsCopy()) != 0 {
		t.Error("不应发出任何请求")
	}
	if p.lastSyncRequest != "" {
		t.Error("上传失败不应记录 last_sync_request")
	}
}

func TestApiTestConnectedAndStatus(t *testing.T) {
	router := signinRouter()
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	data, err := p.apiTest(context.Background())
	if err != nil {
		t.Fatalf("api_test: %v", err)
	}
	if data["connected"] != true {
		t.Errorf("connected=%v", data["connected"])
	}
	status, _ := data["status"].(map[string]any)
	if status == nil || status["ptCircle"] != true {
		t.Errorf("status=%v", data["status"])
	}
	// 身份状态写入缓存并触发圈子认证通过通知。
	if len(host.messagesCopy()) != 1 || host.messagesCopy()[0].Title != "【✅ 蜂巢 PT 圈子认证通过】" {
		t.Errorf("api_test 通知异常: %+v", host.messagesCopy())
	}
	if p.cachedStatus()["account"] == nil {
		t.Error("api_test 应缓存账号")
	}
}

func TestNotifyStatusTransitionCompactionAndNotifications(t *testing.T) {
	host := newFakeHost()
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	ctx := context.Background()

	radar := make([]any, 0, 7)
	for i := 0; i < 7; i++ {
		radar = append(radar, map[string]any{"key": "k" + string(rune('0'+i)), "label": "维度" + string(rune('0'+i)), "score": json.Number("5"), "detail": "d"})
	}
	radar[0].(map[string]any)["displayScore"] = json.Number("9")
	badges := make([]any, 0, 65)
	for i := 0; i < 65; i++ {
		badges = append(badges, map[string]any{"id": "b" + string(rune('A'+i%26)), "name": ""})
	}
	badges[0].(map[string]any)["name"] = "首枚"
	recent := make([]any, 0, 32)
	for i := 0; i < 31; i++ {
		recent = append(recent, map[string]any{"date": time.Date(2026, 12, 1+i, 0, 0, 0, 0, time.UTC).Format("2006-01-02"), "reward": i, "isMakeUp": i%2 == 1})
	}
	recent = append(recent, map[string]any{"date": "", "reward": 99})
	account := map[string]any{
		"uid": "12345", "username": "alice", "displayName": "", "avatarPath": "/a.png",
		"vipLevel": json.Number("2"), "level": json.Number("3"), "levelName": "Lv3", "levelIcon": "", "levelColor": "",
		"points": 1, "postCount": 2, "commentCount": 3, "likeReceivedCount": 4, "favoriteCount": 5,
		"followerCount": 6, "boardCount": 7, "receivedTipCount": 8, "acceptedAnswerCount": 9,
		"joinedAt": "2026-01-02T03:04:05Z", "lastLoginAt": 12345, "radar": radar, "badges": badges, "recentCheckIns": recent,
	}
	quals := make([]any, 0, 35)
	quals = append(quals,
		map[string]any{"ruleId": "r1", "state": "GRACE", "name": "下载考核"},
		map[string]any{"ruleId": "r2", "state": "SUSPENDED"},
		map[string]any{"ruleId": "r3", "state": "OK"},
	)
	for i := 0; i < 32; i++ {
		quals = append(quals, map[string]any{"ruleId": "x" + string(rune('0'+i%10)), "state": "OK"})
	}
	status := map[string]any{
		"ptCircle": true, "active": true, "connected": true, "state": "ACTIVE",
		"lastSeenAt": "2026-12-29T09:59:00Z", "lastSnapshotAt": "2026-12-29T09:58:00Z",
		"qualificationRules": []any{
			map[string]any{"ruleId": "r1", "name": "下载考核"},
			map[string]any{"ruleId": "r2"},
		},
		"qualifications": quals,
		"account":        account,
		"checkIn":        map[string]any{"currentStreak": json.Number("5")},
	}
	p.notifyStatusTransition(ctx, status)
	msgs := host.messagesCopy()
	if len(msgs) != 3 {
		t.Fatalf("首次应发送 3 条通知（圈子通过 + 2 条认证状态变化），实际=%d: %+v", len(msgs), msgs)
	}
	if msgs[0].Title != "【✅ 蜂巢 PT 圈子认证通过】" {
		t.Errorf("通知[0]=%+v", msgs[0])
	}
	if msgs[1].Title != "【⚠️ 蜂巢 PT 认证状态变化】" || msgs[1].Text != "下载考核：进入宽限期。请在论坛认证中心查看原因和恢复条件。" {
		t.Errorf("通知[1] 异常: %+v", msgs[1])
	}
	if msgs[2].Title != "【⚠️ 蜂巢 PT 认证状态变化】" || msgs[2].Text != "圈子认证规则：资格已暂停。请在论坛认证中心查看原因和恢复条件。" {
		t.Errorf("通知[2] 异常: %+v", msgs[2])
	}

	st := p.cachedStatus()
	if st["ptCircle"] != true || st["active"] != true || st["connected"] != true || st["state"] != "ACTIVE" {
		t.Errorf("last_status 标记异常: %#v", st)
	}
	if st["cachedAt"] != "2026-12-29T10:00:00+00:00" || st["identityRefreshedAt"] != "2026-12-29T10:00:00+00:00" {
		t.Errorf("时间戳异常: %#v", st)
	}
	qualsStored := st["qualifications"].([]any)
	if len(qualsStored) != 30 {
		t.Errorf("qualifications 应截断为 30，实际=%d", len(qualsStored))
	}
	compact := st["account"].(map[string]any)
	if compact["displayName"] != "alice" || compact["levelIcon"] != "🌱" || compact["levelColor"] != "#64748b" {
		t.Errorf("默认值回填异常: %#v", compact)
	}
	if compact["lastLoginAt"] != nil {
		t.Errorf("非字符串 lastLoginAt 应为 null: %#v", compact["lastLoginAt"])
	}
	if compact["joinedAt"] != "2026-01-02T03:04:05Z" {
		t.Errorf("joinedAt=%v", compact["joinedAt"])
	}
	radarStored := compact["radar"].([]any)
	if len(radarStored) != 6 {
		t.Errorf("radar 应截断为 6，实际=%d", len(radarStored))
	}
	r0 := radarStored[0].(map[string]any)
	if safeNonnegativeInt(r0["score"]) != 5 || safeNonnegativeInt(r0["displayScore"]) != 9 {
		t.Errorf("radar[0]=%#v", r0)
	}
	if safeNonnegativeInt(radarStored[1].(map[string]any)["displayScore"]) != 5 {
		t.Errorf("radar displayScore 缺省应回退 score: %#v", radarStored[1])
	}
	badgesStored := compact["badges"].([]any)
	if len(badgesStored) != 60 {
		t.Errorf("badges 应截断为 60，实际=%d", len(badgesStored))
	}
	b0 := badgesStored[0].(map[string]any)
	if b0["name"] != "首枚" || b0["color"] != "primary" || b0["category"] != "社区成就" || b0["isDisplayed"] != true || b0["hidden"] != false {
		t.Errorf("badge 默认值异常: %#v", b0)
	}
	if badgesStored[1].(map[string]any)["name"] != "勋章" {
		t.Errorf("空 name 应回填 勋章: %#v", badgesStored[1])
	}
	recentStored := compact["recentCheckIns"].([]any)
	if len(recentStored) != 31 {
		t.Errorf("recentCheckIns 应取前 31 条并过滤空日期，实际=%d", len(recentStored))
	}
	if recentStored[0].(map[string]any)["isMakeUp"] != false || recentStored[1].(map[string]any)["isMakeUp"] != true {
		t.Errorf("isMakeUp 映射异常: %#v", recentStored[:2])
	}

	// 第二次：圈子资格暂停；无 account 时沿用旧账号与身份刷新时间；旧 GRACE/SUSPENDED 不重复通知。
	p.now = func() time.Time { return time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC) }
	p.notifyStatusTransition(ctx, map[string]any{
		"ptCircle": false, "active": false, "connected": false,
		"qualifications": []any{map[string]any{"ruleId": "r1", "state": "GRACE"}, map[string]any{"ruleId": "r2", "state": "SUSPENDED"}},
	})
	msgs = host.messagesCopy()
	if len(msgs) != 4 {
		t.Fatalf("第二次应只新增 1 条圈子暂停通知，实际消息数=%d", len(msgs))
	}
	if msgs[3].Title != "【⚠️ 蜂巢 PT 圈子资格暂停】" || msgs[3].Text != "当前同步结果不再满足圈子条件或已进入宽限期，请查看论坛 PT 人生认证中心。" {
		t.Errorf("圈子暂停通知异常: %+v", msgs[3])
	}
	st = p.cachedStatus()
	if st["cachedAt"] != "2026-12-29T11:00:00+00:00" || st["identityRefreshedAt"] != "2026-12-29T10:00:00+00:00" {
		t.Errorf("第二次时间戳异常: cachedAt=%v identityRefreshedAt=%v", st["cachedAt"], st["identityRefreshedAt"])
	}
	if st["account"] == nil || st["checkIn"] == nil {
		t.Error("无 account/checkIn 的新状态应沿用旧缓存")
	}

	// 第三次：GRACE 恢复为 OK（不通知）；第四次重新进入 GRACE（应通知）。
	p.now = func() time.Time { return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC) }
	p.notifyStatusTransition(ctx, map[string]any{"ptCircle": false, "qualifications": []any{map[string]any{"ruleId": "r1", "state": "OK"}}})
	p.notifyStatusTransition(ctx, map[string]any{"ptCircle": false, "qualificationRules": []any{map[string]any{"ruleId": "r1", "name": "下载考核"}}, "qualifications": []any{map[string]any{"ruleId": "r1", "state": "GRACE"}}})
	msgs = host.messagesCopy()
	if len(msgs) != 5 {
		t.Fatalf("恢复不通知、重新进入宽限期应通知一次，实际消息数=%d", len(msgs))
	}
	if msgs[4].Title != "【⚠️ 蜂巢 PT 认证状态变化】" || msgs[4].Text != "下载考核：进入宽限期。请在论坛认证中心查看原因和恢复条件。" {
		t.Errorf("重新进入宽限期通知异常: %+v", msgs[4])
	}
}

func TestForceRefreshInfo(t *testing.T) {
	router := signinRouter()
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	p.forceRefreshInfo(context.Background())
	paths := router.paths()
	if len(paths) != 2 || paths[0] != "GET "+pathMe || paths[1] != "GET "+pathStatus {
		t.Errorf("请求序列=%v", paths)
	}
	msgs := host.messagesCopy()
	// 身份状态（圈子通过） + 资格状态（同圈子） + 刷新成功。
	titles := []string{}
	for _, m := range msgs {
		titles = append(titles, m.Title)
	}
	wantTitles := []string{"【✅ 蜂巢 PT 圈子认证通过】", "【✅ 蜂巢信息已刷新】"}
	if len(titles) != len(wantTitles) {
		t.Fatalf("通知=%v，期望=%v", titles, wantTitles)
	}
	for i := range wantTitles {
		if titles[i] != wantTitles[i] {
			t.Errorf("通知[%d]=%q，期望=%q", i, titles[i], wantTitles[i])
		}
	}
	if !strings.Contains(msgs[1].Text, "已强制重新拉取论坛身份卡、签到摘要与圈子状态。") {
		t.Errorf("刷新成功通知正文异常: %q", msgs[1].Text)
	}
}

func TestForceRefreshInfoFailure(t *testing.T) {
	router := newForumRouter()
	router.on("GET", pathMe, 200, map[string]any{"data": map[string]any{"userId": 1}})
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	p.forceRefreshInfo(context.Background())
	msgs := host.messagesCopy()
	if len(msgs) != 1 || msgs[0].Title != "【⚠️ 蜂巢信息刷新失败】" || msgs[0].Text != "论坛未返回身份卡数据" {
		t.Fatalf("刷新失败通知异常: %+v", msgs)
	}

	host2 := newFakeHost()
	p2 := newTestPlugin(t, host2, cfgWith(map[string]any{"api_key": ""}))
	p2.forceRefreshInfo(context.Background())
	msgs2 := host2.messagesCopy()
	if len(msgs2) != 1 || !strings.Contains(msgs2[0].Text, "未配置 MP 专用 API Key") {
		t.Fatalf("无 Key 刷新失败通知异常: %+v", msgs2)
	}
}
