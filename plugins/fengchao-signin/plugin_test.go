package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func actionJSON(t *testing.T, resp *pluginsdk.ActionResponse) map[string]any {
	t.Helper()
	return decodeMap(t, string(resp.Body))
}

func TestInitResolvesInstanceIDAndKeyRotationClearsCaches(t *testing.T) {
	host := newFakeHost()
	p := NewPlugin()
	p.loc = time.UTC
	p.now = func() time.Time { return time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC) }
	p.apiBaseOverride = "https://fengchao.test"
	p.manualDelay = time.Hour
	p.webhookSyncDelay = time.Hour
	baseCfg := cfgWith(map[string]any{"instance_id": "", "api_key": "key-a"})
	_, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{PluginID: pluginID, Config: baseCfg})
	if err != nil {
		t.Fatal(err)
	}
	firstID := p.instanceID()
	if safeUUID4(firstID) != firstID {
		t.Fatalf("应生成 v4 实例 UUID: %q", firstID)
	}
	if _, ok := host.kvValue(kvInstanceID); !ok {
		t.Fatal("instance_id 未持久化")
	}
	if got, _ := host.kvValue(kvAPIKeyFingerprint); !strings.Contains(got, sha256Hex("key-a")) {
		t.Errorf("api_key_fingerprint 未保存: %q", got)
	}
	saves := host.configSavesCopy()
	if len(saves) == 0 {
		t.Fatal("实例标识变化应回写配置")
	}
	if saves[len(saves)-1]["instance_id"] != firstID {
		t.Errorf("回写配置的 instance_id=%v，期望 %s", saves[len(saves)-1]["instance_id"], firstID)
	}

	// 同 Key 再次 Init：实例保持不变，且无需回写配置。
	beforeSaves := len(host.configSavesCopy())
	cfg2 := cfgWith(map[string]any{"instance_id": firstID, "api_key": "key-a"})
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{PluginID: pluginID, Config: cfg2}); err != nil {
		t.Fatal(err)
	}
	if p.instanceID() != firstID {
		t.Errorf("同 Key 重启不应更换实例: %q → %q", firstID, p.instanceID())
	}
	if len(host.configSavesCopy()) != beforeSaves {
		t.Error("实例未变化时无需回写配置")
	}

	// 预置旧账号缓存；轮换 Key 后应清理并生成新实例。
	p.mu.Lock()
	p.lastStatus = map[string]any{"ptCircle": true}
	p.lastPushTime = "2026-12-29 03:00:00"
	p.lastPushResult = map[string]any{"siteCount": 1}
	p.lastSyncRequest = "req-old"
	p.mu.Unlock()
	_ = host.KVSet(context.Background(), kvLastStatus, map[string]any{"ptCircle": true})
	_ = host.KVSet(context.Background(), kvLastPushTime, "2026-12-29 03:00:00")
	_ = host.KVSet(context.Background(), kvLastPushResult, map[string]any{"siteCount": 1})
	_ = host.KVSet(context.Background(), kvLastSyncRequest, "req-old")
	cfg3 := cfgWith(map[string]any{"instance_id": firstID, "api_key": "key-b"})
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{PluginID: pluginID, Config: cfg3}); err != nil {
		t.Fatal(err)
	}
	newID := p.instanceID()
	if newID == firstID || safeUUID4(newID) != newID {
		t.Fatalf("Key 轮换后应生成新实例: %q", newID)
	}
	for _, key := range []string{kvLastStatus, kvLastPushTime, kvLastPushResult, kvLastSyncRequest} {
		if v, ok := host.kvValue(key); ok {
			t.Errorf("Key 轮换后缓存 %s 应被清空，仍为 %q", key, v)
		}
	}
	p.mu.RLock()
	if p.lastStatus != nil || p.lastPushTime != "" || p.lastPushResult != nil || p.lastSyncRequest != "" {
		t.Errorf("Key 轮换后内存缓存应清空: %+v", p.cachedStatus())
	}
	p.mu.RUnlock()
	if got, _ := host.kvValue(kvAPIKeyFingerprint); !strings.Contains(got, sha256Hex("key-b")) {
		t.Errorf("api_key_fingerprint 未更新: %q", got)
	}
	saves = host.configSavesCopy()
	if saves[len(saves)-1]["instance_id"] != newID {
		t.Errorf("Key 轮换后配置应回写新实例: %v", saves[len(saves)-1]["instance_id"])
	}
	_ = p.Stop(context.Background())
}

func TestCronJobsReflectConfigAndDisabledState(t *testing.T) {
	host := newFakeHost()
	p := newTestPlugin(t, host, cfgWith(map[string]any{"cron": "0 3 * * MON-FRI"}))
	jobs := p.cronJobs()
	if len(jobs) != 2 {
		t.Fatalf("cron 数量=%d", len(jobs))
	}
	// 0 3 * * MON-FRI（APS 0-4=周一至周五）→ 宿主 1..5。
	if jobs[0].ID != jobSigninCron || jobs[0].Expr != "0 3 * * 1,2,3,4,5" {
		t.Errorf("签到 cron 未转换为宿主数字超集表达式: %+v", jobs[0])
	}
	if jobs[1].ID != jobInfoCron || jobs[1].Expr != defaultTimedUpdateCron {
		t.Errorf("PT 同步 cron 异常: %+v", jobs[1])
	}
	for _, job := range jobs {
		if err := pluginsdk.ValidateCronExpr(job.Expr); err != nil {
			t.Errorf("宿主 v1.0.17 ValidateCronExpr 拒绝 %s 表达式 %q: %v", job.ID, job.Expr, err)
		}
	}
	enabled, nav, crons := p.RuntimeStatus(context.Background())
	if !enabled || nav != nil || len(crons) != 2 {
		t.Errorf("RuntimeStatus 异常: enabled=%v nav=%v crons=%v", enabled, nav, crons)
	}

	// 关闭独立同步任务 → 只剩签到 cron。
	resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/config", Body: []byte(`{"timed_update_enabled": false, "cron": "15 9 * * *"}`)})
	body := actionJSON(t, resp)
	if body["success"] != true {
		t.Fatalf("保存配置失败: %v", body)
	}
	jobs = p.cronJobs()
	if len(jobs) != 1 || jobs[0].Expr != "15 9 * * *" {
		t.Errorf("关闭独立同步后 cron 异常: %+v", jobs)
	}

	// 禁用插件 → 非 nil 空切片，显式清空宿主动态 cron。
	resp = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/config", Body: []byte(`{"enabled": false}`)})
	body = actionJSON(t, resp)
	if body["success"] != true {
		t.Fatalf("禁用失败: %v", body)
	}
	jobs = p.cronJobs()
	if jobs == nil || len(jobs) != 0 {
		t.Errorf("禁用后应返回非 nil 空切片, 实际=%#v", jobs)
	}
	enabled, _, crons = p.RuntimeStatus(context.Background())
	if enabled || len(crons) != 0 {
		t.Errorf("禁用后 RuntimeStatus 异常: enabled=%v crons=%v", enabled, crons)
	}
	// 禁用态的 InitResponse 同样应显式清空 cron。
	p2 := NewPlugin()
	p2.loc = time.UTC
	p2.now = time.Now
	p2.apiBaseOverride = "https://fengchao.test"
	respInit, err := p2.initWithHost(context.Background(), newFakeHost(), pluginsdk.InitRequest{PluginID: pluginID, Config: cfgWith(map[string]any{"enabled": false})})
	if err != nil {
		t.Fatal(err)
	}
	if respInit.Enabled || respInit.CronJobs == nil || len(respInit.CronJobs) != 0 {
		t.Errorf("禁用态 InitResponse 异常: %+v", respInit)
	}
	_ = p2.Stop(context.Background())
}

func TestInitSchedulesOneShotTasksAndResetsFlags(t *testing.T) {
	host := newFakeHost()
	p := NewPlugin()
	p.loc = time.UTC
	p.now = func() time.Time { return time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC) }
	p.apiBaseOverride = "https://fengchao.test"
	p.manualDelay = time.Hour
	p.webhookSyncDelay = 2 * time.Hour
	cfg := cfgWith(map[string]any{
		"onlyonce": true, "update_info_now": true, "force_refresh": true,
		"webhook_test_now": true,
	})
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{PluginID: pluginID, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	defer p.Stop(context.Background())
	for _, id := range []string{jobManualRun, jobForceRefresh, jobWebhookSync} {
		if _, ok := p.nextRun(id); !ok {
			t.Errorf("应安排任务 %s", id)
		}
	}
	due, _ := p.nextRun(jobManualRun)
	if !due.Equal(time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)) {
		t.Errorf("即时任务时间=%v", due)
	}
	due, _ = p.nextRun(jobForceRefresh)
	if !due.Equal(time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)) {
		t.Errorf("强制刷新时间=%v", due)
	}
	due, _ = p.nextRun(jobWebhookSync)
	if !due.Equal(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("通知配置同步时间=%v", due)
	}
	cur := p.currentConfig()
	if cur.OnlyOnce || cur.UpdateInfoNow || cur.ForceRefresh || cur.WebhookTestNow {
		t.Errorf("一次性开关应已复位: %+v", cur)
	}
	saves := host.configSavesCopy()
	if len(saves) == 0 {
		t.Fatal("复位一次性开关应回写配置")
	}
	last := saves[len(saves)-1]
	for _, key := range []string{"onlyonce", "update_info_now", "force_refresh", "webhook_test_now"} {
		if last[key] != false {
			t.Errorf("回写配置 %s 应为 false，实际=%v", key, last[key])
		}
	}
}

// TestHostConvergenceSecondInitKeepsPendingManualTask 验证宿主在 Init 期间因插件回写
// onlyonce=false 而补发的第二次 Init（同配置收敛）不会取消第一次 Init 已安排的
// 一次性任务。Fengchao 的 activateConfig 不取消 jobManualRun；本测试固化该行为。
func TestHostConvergenceSecondInitKeepsPendingManualTask(t *testing.T) {
	host := newFakeHost()
	p := NewPlugin()
	p.loc = time.UTC
	p.now = func() time.Time { return time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC) }
	p.apiBaseOverride = "https://fengchao.test"
	p.manualDelay = time.Hour
	p.webhookSyncDelay = time.Hour
	ctx := context.Background()
	if _, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{
		PluginID: pluginID, StorageNamespace: pluginID, CoreVersion: "1.0.17",
		Config: cfgWith(map[string]any{"onlyonce": true}),
	}); err != nil {
		t.Fatal(err)
	}
	defer p.Stop(ctx)
	firstDue, pending := p.nextRun(jobManualRun)
	if !pending {
		t.Fatal("首次 Init 应安排一次性任务")
	}
	saves := host.configSavesCopy()
	if len(saves) == 0 {
		t.Fatal("首次 Init 回写配置失败")
	}
	latest := saves[len(saves)-1]
	if latest["onlyonce"] != false {
		t.Fatalf("回写配置应复位 onlyonce=false，实际=%v", latest["onlyonce"])
	}

	// 宿主收敛：以插件回写后的同配置补发第二次 Init（onlyonce=false）。
	if _, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{
		PluginID: pluginID, StorageNamespace: pluginID, CoreVersion: "1.0.17", Config: latest,
	}); err != nil {
		t.Fatal(err)
	}
	secondDue, pending := p.nextRun(jobManualRun)
	if !pending {
		t.Fatal("宿主收敛第二次 Init 不应取消已安排的一次性任务")
	}
	if !secondDue.Equal(firstDue) {
		t.Errorf("第二次 Init 不应重排一次性任务: first=%v second=%v", firstDue, secondDue)
	}
	if cur := p.currentConfig(); cur.OnlyOnce {
		t.Errorf("收敛后 onlyonce 应保持 false: %+v", cur)
	}
}

func TestStopCancelsPendingTasks(t *testing.T) {
	host := newFakeHost()
	p := NewPlugin()
	p.loc = time.UTC
	p.now = time.Now
	p.apiBaseOverride = "https://fengchao.test"
	p.manualDelay = time.Hour
	p.webhookSyncDelay = time.Hour
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{PluginID: pluginID, Config: cfgWith(map[string]any{"onlyonce": true})}); err != nil {
		t.Fatal(err)
	}
	if _, ok := p.nextRun(jobManualRun); !ok {
		t.Fatal("应安排即时任务")
	}
	if err := p.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if p.currentScheduler() != nil {
		t.Error("Stop 后调度器应置空")
	}
}

func TestHandleActionStateConfigAndPublicEndpoints(t *testing.T) {
	router := signinRouter()
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))

	// /state：配置 + 上游 get_form 树 + 上游 get_page 树。
	resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/state"})
	body := actionJSON(t, resp)
	if body["success"] != true {
		t.Fatalf("state 响应异常: %v", body)
	}
	data := body["data"].(map[string]any)
	cfgMap := data["config"].(map[string]any)
	if cfgMap["instance_id"] != testInstanceID || cfgMap["api_key"] != testAPIKey {
		t.Errorf("state.config 异常: %v", cfgMap)
	}
	if formNodes, ok := data["form"].([]any); !ok || len(formNodes) != 1 {
		t.Errorf("state.form 异常: %v", data["form"])
	}
	if pageNodes, ok := data["page"].([]any); !ok || len(pageNodes) != 2 {
		t.Errorf("state.page 异常: %v", data["page"])
	}
	if data["version"] != pluginVersion {
		t.Errorf("version=%v", data["version"])
	}

	// /config GET。
	resp = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/config"})
	body = actionJSON(t, resp)
	if body["success"] != true || body["data"].(map[string]any)["cron"] != defaultCron {
		t.Errorf("/config GET 异常: %v", body)
	}

	// /config POST：非法数值按上游规则截断/回退；一次性开关复位；保存写回宿主。
	resp = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{
		Method: http.MethodPost, Action: "/config",
		Body: []byte(`{"history_days": 0, "retry_count": 99, "cron": "bad cron", "notify": false, "onlyonce": false}`),
	})
	body = actionJSON(t, resp)
	if body["success"] != true {
		t.Fatalf("/config POST 失败: %v", body)
	}
	saved := body["data"].(map[string]any)
	if safeNonnegativeInt(saved["history_days"]) != 1 || safeNonnegativeInt(saved["retry_count"]) != 10 ||
		saved["cron"] != defaultCron || saved["notify"] != false {
		t.Errorf("配置归一化异常: %v", saved)
	}
	if len(host.configSavesCopy()) == 0 {
		t.Error("保存配置应回写宿主 ConfigSave")
	}

	// /fengchao_status。
	resp = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/fengchao_status"})
	body = actionJSON(t, resp)
	if body["success"] != true {
		t.Fatalf("status 响应异常: %v", body)
	}
	statusData := body["data"].(map[string]any)
	for _, key := range []string{"lastSync", "history", "status", "webhook"} {
		if _, ok := statusData[key]; !ok {
			t.Errorf("status 缺少字段 %s", key)
		}
	}

	// /fengchao_test。
	resp = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/fengchao_test"})
	body = actionJSON(t, resp)
	if body["success"] != true || body["data"].(map[string]any)["connected"] != true {
		t.Errorf("fengchao_test 响应异常: %v", body)
	}

	// /fengchao_checkin：返回 history。
	resp = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/fengchao_checkin"})
	body = actionJSON(t, resp)
	if body["success"] != true {
		t.Fatalf("fengchao_checkin 响应异常: %v", body)
	}
	history, _ := body["data"].(map[string]any)["history"].([]any)
	if len(history) != 1 {
		t.Errorf("checkin 返回 history 异常: %v", body["data"])
	}

	// 方法校验与未知路径。
	resp = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/state"})
	body = actionJSON(t, resp)
	if body["success"] != false || !strings.Contains(pyStr(body["message"]), "仅支持 GET") {
		t.Errorf("错误方法响应异常: %v", body)
	}
	resp = p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/nope"})
	body = actionJSON(t, resp)
	if body["success"] != false || !strings.Contains(pyStr(body["message"]), "未知操作") {
		t.Errorf("未知操作响应异常: %v", body)
	}
	resp = p.HandleAction(context.Background(), nil)
	if actionJSON(t, resp)["success"] != false {
		t.Error("nil 请求应失败")
	}
}

func TestConfigSaveRotatesKeyAndClearsCaches(t *testing.T) {
	router := signinRouter()
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	oldID := p.instanceID()
	// 造一份旧账号缓存。
	p.mu.Lock()
	p.lastStatus = map[string]any{"ptCircle": true, "account": map[string]any{"username": "alice"}}
	p.lastPushResult = map[string]any{"siteCount": 2}
	p.mu.Unlock()
	_ = host.KVSet(context.Background(), kvLastStatus, map[string]any{"ptCircle": true})

	resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{
		Method: http.MethodPost, Action: "/config",
		Body: []byte(`{"api_key": "rotated-api-key-0123456789"}`),
	})
	body := actionJSON(t, resp)
	if body["success"] != true {
		t.Fatalf("保存失败: %v", body)
	}
	newID := p.instanceID()
	if newID == oldID || safeUUID4(newID) != newID {
		t.Fatalf("Key 轮换应更换实例: old=%s new=%s", oldID, newID)
	}
	if p.cachedStatus()["account"] != nil || p.lastPushResultSnapshot() != nil {
		t.Error("Key 轮换应清理旧账号缓存")
	}
	if v, ok := host.kvValue(kvLastStatus); ok {
		t.Errorf("旧 last_status 应清空: %q", v)
	}
	if got := p.currentConfig(); got.APIKey != "rotated-api-key-0123456789" || got.InstanceID != newID {
		t.Errorf("配置未更新: %+v", got)
	}
}

func TestHandleActionSyncPermissionFailureAndWebhook(t *testing.T) {
	// /fengchao_sync 在缺少 site:userdata:read 授权时给出明确失败原因，不上传空快照。
	host := newFakeHost()
	host.siteUserDataErr = fmt.Errorf("%w: 未授权", pluginsdk.ErrForbidden)
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodPost, Action: "/fengchao_sync"})
	body := actionJSON(t, resp)
	if body["success"] != false || !strings.Contains(pyStr(body["message"]), "site:userdata:read") {
		t.Errorf("fengchao_sync 权限错误应明确失败: %v", body)
	}

	// /fengchao_webhook 动作路由（管理员鉴权；token 通过 query 传入）。
	webhookHost := newFakeHost()
	wp := newWebhookPlugin(t, webhookHost, nil)
	wp.mu.Lock()
	wp.webhookForumUserID = 12345
	wp.mu.Unlock()
	valid := validWebhookRequest("system.notification.created", systemPayload("evt-act-1", "标题", "正文"))
	req := &pluginsdk.ActionRequest{
		Method: http.MethodPost, Action: "/fengchao_webhook",
		Query: map[string]string{"instance": testInstanceID, "token": testWebhookToken(testInstanceID, testMPAPIKey)},
		Body:  valid.Body,
	}
	resp = wp.HandleAction(context.Background(), req)
	body = actionJSON(t, resp)
	if resp.StatusCode != 200 || body["success"] != true || body["message"] != "通知已提交" {
		t.Errorf("webhook 动作响应异常: status=%d body=%v", resp.StatusCode, body)
	}
	if len(webhookHost.messagesCopy()) != 1 || webhookHost.messagesCopy()[0].Title != "🔔 蜂巢论坛 · 系统通知" {
		t.Errorf("webhook 动作未投递通知: %+v", webhookHost.messagesCopy())
	}
	// 缺少 token 的动作请求按参数校验失败（422）。
	req2 := &pluginsdk.ActionRequest{
		Method: http.MethodPost, Action: "/fengchao_webhook",
		Query: map[string]string{"instance": testInstanceID},
		Body:  valid.Body,
	}
	resp = wp.HandleAction(context.Background(), req2)
	if resp.StatusCode != 422 {
		t.Errorf("缺少 token 应 422，实际=%d body=%s", resp.StatusCode, resp.Body)
	}
	// 非 POST 方法。
	resp = wp.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/fengchao_webhook"})
	if actionJSON(t, resp)["success"] != false {
		t.Error("GET /fengchao_webhook 应失败")
	}
}

func TestServeProxyHTTPRoutes(t *testing.T) {
	router := signinRouter()
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	mux := http.NewServeMux()
	mux.HandleFunc("/", p.ServeProxyHTTP)

	do := func(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// /state。
	rec := do(http.MethodGet, "/state", "", nil)
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /state status=%d headers=%v", rec.Code, rec.Header())
	}
	stateBody := decodeMap(t, rec.Body.String())
	if stateBody["success"] != true {
		t.Errorf("state body=%v", stateBody)
	}
	// /config GET + POST。
	rec = do(http.MethodGet, "/config", "", nil)
	if rec.Code != 200 || decodeMap(t, rec.Body.String())["success"] != true {
		t.Errorf("GET /config 异常: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(http.MethodPost, "/config", `{"notify": false, "cron": "0 4 * * *"}`, map[string]string{"Content-Type": "application/json"})
	if rec.Code != 200 {
		t.Fatalf("POST /config 失败: %d %s", rec.Code, rec.Body.String())
	}
	cfgBody := decodeMap(t, rec.Body.String())
	data := cfgBody["data"].(map[string]any)
	if data["notify"] != false || data["cron"] != "0 4 * * *" {
		t.Errorf("POST /config 响应异常: %v", data)
	}
	// 非法 body。
	rec = do(http.MethodPost, "/config", `{`, map[string]string{})
	if rec.Code != 400 || decodeMap(t, rec.Body.String())["success"] != false {
		t.Errorf("非法配置 body 应 400: %d %s", rec.Code, rec.Body.String())
	}
	// /fengchao_status /fengchao_test /fengchao_checkin。
	rec = do(http.MethodGet, "/fengchao_status", "", nil)
	if rec.Code != 200 || decodeMap(t, rec.Body.String())["success"] != true {
		t.Errorf("GET /fengchao_status 异常: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(http.MethodGet, "/fengchao_test", "", nil)
	if rec.Code != 200 || decodeMap(t, rec.Body.String())["success"] != true {
		t.Errorf("GET /fengchao_test 异常: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(http.MethodPost, "/fengchao_checkin", "", nil)
	if rec.Code != 200 || decodeMap(t, rec.Body.String())["success"] != true {
		t.Errorf("POST /fengchao_checkin 异常: %d %s", rec.Code, rec.Body.String())
	}
	// 未知路径与错误方法。
	rec = do(http.MethodGet, "/nope", "", nil)
	if rec.Code != 404 {
		t.Errorf("未知路径应 404: %d", rec.Code)
	}
	rec = do(http.MethodPost, "/state", "", nil)
	if rec.Code != 404 {
		t.Errorf("POST /state 应 404: %d", rec.Code)
	}

	// webhook 代理路由：从真实请求头读取 X-Fengchao-Webhook-Token。
	webhookHost := newFakeHost()
	wp := newWebhookPlugin(t, webhookHost, nil)
	wp.mu.Lock()
	wp.webhookForumUserID = 12345
	wp.mu.Unlock()
	wmux := http.NewServeMux()
	wmux.HandleFunc("/", wp.ServeProxyHTTP)
	wr := validWebhookRequest("integration.webhook.test", map[string]any{"notification": map[string]any{"id": "evt-proxy-1", "createdAt": "2026-12-29T10:00:00Z"}})
	req := httptest.NewRequest(http.MethodPost, "/fengchao_webhook?instance="+testInstanceID, strings.NewReader(string(wr.Body)))
	req.Header.Set("X-Fengchao-Webhook-Token", testWebhookToken(testInstanceID, testMPAPIKey))
	req.Header.Set("Idempotency-Key", "idem-1")
	rec2 := httptest.NewRecorder()
	wmux.ServeHTTP(rec2, req)
	if rec2.Code != 200 || !strings.Contains(rec2.Body.String(), `"success":true`) {
		t.Fatalf("webhook 代理响应异常: %d %s", rec2.Code, rec2.Body.String())
	}
	if len(webhookHost.messagesCopy()) != 1 {
		t.Error("webhook 代理未投递通知")
	}
	// 错误 token → 401。
	req = httptest.NewRequest(http.MethodPost, "/fengchao_webhook?instance="+testInstanceID, strings.NewReader(string(wr.Body)))
	req.Header.Set("X-Fengchao-Webhook-Token", strings.Repeat("b", 64))
	rec2 = httptest.NewRecorder()
	wmux.ServeHTTP(rec2, req)
	if rec2.Code != 401 {
		t.Errorf("错误 token 应 401，实际=%d %s", rec2.Code, rec2.Body.String())
	}
	// 非 POST → 405。
	req = httptest.NewRequest(http.MethodGet, "/fengchao_webhook", nil)
	rec2 = httptest.NewRecorder()
	wmux.ServeHTTP(rec2, req)
	if rec2.Code != 405 {
		t.Errorf("GET webhook 应 405，实际=%d", rec2.Code)
	}
}

func TestOnCronJitterScheduling(t *testing.T) {
	router := newForumRouter()
	host := newFakeHost()
	// OnCron 会按 APScheduler 语义检查当前分钟（测试固定 now=10:00），因此配置 10:00 触发。
	p := newTestPlugin(t, host, cfgWith(map[string]any{
		"api_key": testAPIKey, "cron": "0 10 * * *", "timed_update_cron": "0 10 * * *",
	}))
	p.cancelTask(jobWebhookSync)
	p.signinJitterMax = 10 * time.Minute
	p.infoJitterMax = 20 * time.Minute
	p.randFloat = func() float64 { return 0.5 }
	if err := p.OnCron(context.Background(), jobSigninCron); err != nil {
		t.Fatal(err)
	}
	due, ok := p.nextRun(jobSigninJitter)
	if !ok || !due.Equal(time.Date(2026, 12, 29, 10, 5, 0, 0, time.UTC)) {
		t.Errorf("签到随机错峰任务时间=%v ok=%v（应 10:05）", due, ok)
	}
	// 有待执行错峰任务时再次触发应跳过，不重复安排。
	p.randFloat = func() float64 { return 0.9 }
	if err := p.OnCron(context.Background(), jobSigninCron); err != nil {
		t.Fatal(err)
	}
	due2, _ := p.nextRun(jobSigninJitter)
	if !due2.Equal(due) {
		t.Errorf("待执行期间重复触发不应重排: %v → %v", due, due2)
	}
	if err := p.OnCron(context.Background(), jobInfoCron); err != nil {
		t.Fatal(err)
	}
	due, ok = p.nextRun(jobInfoJitter)
	if !ok || !due.Equal(time.Date(2026, 12, 29, 10, 18, 0, 0, time.UTC)) {
		t.Errorf("PT 同步随机错峰任务时间=%v ok=%v（应 10:18）", due, ok)
	}
	// 关闭独立同步任务后，PT 周期任务不再安排。
	p.cancelTask(jobInfoJitter)
	p.mu.Lock()
	p.cfg.TimedUpdateEnabled = false
	p.mu.Unlock()
	if err := p.OnCron(context.Background(), jobInfoCron); err != nil {
		t.Fatal(err)
	}
	if _, ok := p.nextRun(jobInfoJitter); ok {
		t.Error("关闭独立同步任务后不应安排 PT 同步错峰任务")
	}
	// 禁用插件后不安排任何任务。
	p.mu.Lock()
	p.cfg.Enabled = false
	p.mu.Unlock()
	p.cancelTask(jobSigninJitter)
	_ = p.OnCron(context.Background(), jobSigninCron)
	if _, ok := p.nextRun(jobSigninJitter); ok {
		t.Error("禁用插件后不应安排签到任务")
	}
	// 未知任务返回 nil。
	if err := p.OnCron(context.Background(), "unknown"); err != nil {
		t.Errorf("未知 cron 应忽略: %v", err)
	}
	_ = router
}

func TestOnCronZeroJitterActuallyRunsSignin(t *testing.T) {
	router := signinRouter()
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{
		"api_key": testAPIKey, "cron": "0 10 * * *", "mp_push_enabled": false, "timed_update_enabled": false,
	}))
	p.cancelTask(jobWebhookSync)
	p.signinJitterMax = 0
	if err := p.OnCron(context.Background(), "/"+jobSigninCron); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(host.messagesCopy()) >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	historyRaw, ok := host.kvValue(kvHistory)
	if !ok || !strings.Contains(historyRaw, "签到成功") {
		t.Fatalf("随机错峰到期后未执行签到: history=%q ok=%v msgs=%+v", historyRaw, ok, host.messagesCopy())
	}
}

func TestBuildStatePageReflectsStoredHistory(t *testing.T) {
	router := signinRouter()
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	// 执行一次签到后，/state 的 page 应出现签到记录表而不是空状态 VAlert。
	if !p.runSignin(context.Background(), "定时任务", false) {
		t.Fatal("签到失败")
	}
	state := p.buildStatePayload()
	page := state["page"].([]any)
	if len(page) != 2 {
		t.Fatalf("page 组件数=%d", len(page))
	}
	if page[1].(map[string]any)["component"] != "VCard" {
		t.Errorf("有历史后应渲染签到记录 VCard，实际=%v", page[1].(map[string]any)["component"])
	}
	if !hasText(page, "签到记录") || !hasText(page, "最近 1 / 共 1") {
		t.Error("page 未展示签到记录")
	}
	// 状态缓存应包含身份卡（/me 返回的账号）。
	if !hasText(page, "Alice") || !hasText(page, "圈内用户") {
		t.Error("page 未展示身份卡")
	}
}

func TestJSONRoundTripNumbersPreservedForConfig(t *testing.T) {
	// 确认配置值经 HandleAction 返回时为合法 JSON 且数字类型可解析。
	host := newFakeHost()
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Method: http.MethodGet, Action: "/config"})
	raw := string(resp.Body)
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("响应非法 JSON: %v", err)
	}
	data := out["data"].(map[string]any)
	if safeNonnegativeInt(data["history_days"]) != 30 || data["api_key"] != testAPIKey {
		t.Errorf("config 响应异常: %v", data)
	}
}
