package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// assertWebhookDataNull 验证成功响应包含 data:null（与 MoviePilot V3.4 schemas.Response 对齐）。
func assertWebhookDataNull(t *testing.T, payload map[string]any) {
	t.Helper()
	value, ok := payload["data"]
	if !ok || value != nil {
		t.Errorf("成功响应应包含 data:null，实际 data=%#v payload=%v", value, payload)
	}
}

func testWebhookToken(instance, mpKey string) string {
	mac := hmac.New(sha256.New, []byte(mpKey))
	mac.Write([]byte("fengchao-webhook:" + instance))
	return hex.EncodeToString(mac.Sum(nil))
}

func webhookConfig(extra map[string]any) map[string]any {
	cfg := cfgWith(map[string]any{
		"api_key": testAPIKey, "webhook_enabled": true,
		"webhook_public_url": "https://mp.example.com:8443/mp/",
		"webhook_mp_api_key": testMPAPIKey,
	})
	for k, v := range extra {
		cfg[k] = v
	}
	return cfg
}

func newWebhookPlugin(t *testing.T, host hostAPI, extra map[string]any) *Plugin {
	t.Helper()
	p := newTestPlugin(t, host, webhookConfig(extra))
	p.cancelTask(jobWebhookSync)
	return p
}

func webhookBody(event string, payload map[string]any) []byte {
	body := map[string]any{"event": event, "recipient": map[string]any{"userId": 12345}}
	for k, v := range payload {
		body[k] = v
	}
	raw, _ := json.Marshal(body)
	return raw
}

func validWebhookRequest(event string, payload map[string]any) webhookRequest {
	return webhookRequest{
		Instance: testInstanceID,
		Token:    testWebhookToken(testInstanceID, testMPAPIKey),
		Body:     webhookBody(event, payload),
	}
}

func TestWebhookTokenURLAndFingerprint(t *testing.T) {
	p := newWebhookPlugin(t, newFakeHost(), nil)
	cfg := p.currentConfig()
	if _, err := normalizedWebhookPublicURL("http://mp.example.com"); err == nil {
		t.Error("HTTP 公网地址应被拒绝")
	}
	for _, bad := range []string{"https://user:pw@mp.example.com", "https://mp.example.com?x=1", "https://mp.example.com#frag", ""} {
		if _, err := normalizedWebhookPublicURL(bad); err == nil {
			t.Errorf("非法公网地址 %q 应被拒绝", bad)
		}
	}
	base, err := normalizedWebhookPublicURL("https://mp.example.com:8443/mp/")
	if err != nil || base != "https://mp.example.com:8443/mp" {
		t.Fatalf("normalized=%q err=%v", base, err)
	}
	token, err := p.webhookToken(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if token != testWebhookToken(testInstanceID, testMPAPIKey) || len(token) != 64 {
		t.Errorf("token=%q", token)
	}
	url, err := p.buildNotificationWebhookURL(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	wantURL := "https://mp.example.com:8443/mp/api/v1/plugin/public/FengchaoSignin/fengchao_webhook?instance=" + testInstanceID + "#token=" + token
	if url != wantURL {
		t.Errorf("webhook URL 异常:\nwant: %s\ngot:  %s", wantURL, url)
	}
	// 公网地址缺少尾 / 或带路径前缀时的归一化。
	cfg2 := cfg
	cfg2.WebhookPublicURL = "https://mp.example.com"
	url2, _ := p.buildNotificationWebhookURL(context.Background(), cfg2)
	if !strings.HasPrefix(url2, "https://mp.example.com/api/v1/plugin/public/FengchaoSignin/fengchao_webhook?instance=") {
		t.Errorf("无路径前缀 URL=%q", url2)
	}

	// token 长度限制 16..512。
	cfgShort := cfg
	cfgShort.WebhookMPAPIKey = "short"
	if _, err := p.webhookToken(cfgShort); err == nil || err.Error() != "请填写有效的 MP APIKEY" {
		t.Errorf("短 APIKEY 应被拒绝: %v", err)
	}
	cfgLong := cfg
	cfgLong.WebhookMPAPIKey = strings.Repeat("x", 513)
	if _, err := p.webhookToken(cfgLong); err == nil {
		t.Error("超长 APIKEY 应被拒绝")
	}

	// 指纹：启用时含 URL，关闭时 url 为空；按 JSON 按键排序后 SHA-256。
	cfg.Enabled = true
	fp, err := p.webhookRegistrationFingerprintValue()
	if err != nil {
		t.Fatal(err)
	}
	expectedJSON := fmt.Sprintf(`{"enabled":true,"events":{"privateMessage":true,"replyNotification":true,"systemNotification":true},"url":%q}`, url)
	if get := sha256Hex(expectedJSON); fp != get {
		t.Errorf("注册指纹与上游算法不一致:\nwant: %s\ngot:  %s\njson: %s", get, fp, expectedJSON)
	}
	// 任意事件开关变化都会改变指纹。
	changedCfg := cfg
	changedCfg.Enabled = true
	p.mu.Lock()
	p.cfg = changedCfg
	p.mu.Unlock()
	changedCfg.WebhookReplyNotify = false
	p.mu.Lock()
	p.cfg = changedCfg
	p.mu.Unlock()
	fp2, _ := p.webhookRegistrationFingerprintValue()
	if fp2 == fp {
		t.Error("事件订阅变化应改变注册指纹")
	}
	// 关闭时 url 为空，且无需公网地址/密钥。
	disabledCfg := cfg
	disabledCfg.WebhookEnabled = false
	p.mu.Lock()
	p.cfg = disabledCfg
	p.mu.Unlock()
	fp3, err := p.webhookRegistrationFingerprintValue()
	if err != nil {
		t.Fatal(err)
	}
	expectedDisabled := `{"enabled":false,"events":{"privateMessage":true,"replyNotification":true,"systemNotification":true},"url":""}`
	if fp3 != sha256Hex(expectedDisabled) {
		t.Errorf("关闭态指纹异常: got=%s want=%s", fp3, sha256Hex(expectedDisabled))
	}

	// 宿主能力返回自定义 public_route_prefix 时使用该前缀（缺省回退 pluginsdk.PublicRoutePathPrefix）。
	baseHost := newFakeHost()
	baseHost.caps.PublicRoutePrefix = "/custom/public/"
	p2 := newTestPlugin(t, baseHost, webhookConfig(nil))
	url3, err := p2.buildNotificationWebhookURL(context.Background(), p2.currentConfig())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(url3, "https://mp.example.com:8443/mp/custom/public/FengchaoSignin/fengchao_webhook?instance=") {
		t.Errorf("应使用宿主返回的 public_route_prefix: %q", url3)
	}
	// caps 未返回前缀时回退默认 /api/v1/plugin/public/。
	emptyPrefixHost := newFakeHost()
	emptyPrefixHost.caps.PublicRoutePrefix = ""
	p3 := newTestPlugin(t, emptyPrefixHost, webhookConfig(nil))
	url4, err := p3.buildNotificationWebhookURL(context.Background(), p3.currentConfig())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(url4, "https://mp.example.com:8443/mp/api/v1/plugin/public/FengchaoSignin/fengchao_webhook?instance=") {
		t.Errorf("缺省前缀回调路径异常: %q", url4)
	}
}

// TestWebhookPublicRouteProbe 验证 #532 能力/授权探测：必须同时具备 plugin.public_routes.v1
// 能力位与管理员授予的 public:route 权限，回调路径使用宿主 public_route_prefix。
func TestWebhookPublicRouteProbe(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name     string
		features []string
		grants   []string
		want     bool
	}{
		{"feature-and-grant", []string{pluginsdk.HostFeaturePublicRoutes}, []string{pluginsdk.PermPublicRoute}, true},
		{"feature-only", []string{pluginsdk.HostFeaturePublicRoutes}, nil, false},
		{"grant-only", nil, []string{pluginsdk.PermPublicRoute}, false},
		{"neither", nil, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := newFakeHost()
			host.caps.Features = tc.features
			host.caps.GrantedPermissions = tc.grants
			p := newWebhookPlugin(t, host, nil)
			if got := p.webhookPublicAvailable(ctx); got != tc.want {
				t.Errorf("webhookPublicAvailable=%v，期望 %v", got, tc.want)
			}
		})
	}
	host := newFakeHost()
	host.caps.Features = []string{pluginsdk.HostFeaturePublicRoutes}
	host.caps.GrantedPermissions = []string{pluginsdk.PermPublicRoute}
	p := newWebhookPlugin(t, host, nil)
	if got := p.webhookCallbackPath(ctx); got != "/api/v1/plugin/public/FengchaoSignin/fengchao_webhook" {
		t.Errorf("callback path=%q", got)
	}
}

// TestWebhookSyncUnavailableWithoutFeature 验证宿主缺少公开路由能力时（不应出现在 v1.0.17）：
// 不请求论坛、写入可读错误、发送一次失败提醒。
func TestWebhookSyncUnavailableWithoutFeature(t *testing.T) {
	host := newFakeHost()
	host.caps.Features = []string{pluginsdk.HostFeatureSiteUserData} // 缺 plugin.public_routes.v1
	host.caps.GrantedPermissions = []string{pluginsdk.PermPublicRoute}
	p := newWebhookPlugin(t, host, nil)
	if ok := p.syncNotificationWebhook(context.Background(), true); ok {
		t.Fatal("缺少公开路由能力时应失败")
	}
	if len(host.netRequestsCopy()) != 0 {
		t.Error("缺少公开路由能力时不得向论坛注册不可回连的地址")
	}
	p.mu.RLock()
	status := p.webhookStatus
	registered := p.webhookRegistered
	p.mu.RUnlock()
	if status == nil || status["enabled"] != false || status["requestedEnabled"] != true || status["verified"] != false {
		t.Errorf("webhook_status 异常: %#v", status)
	}
	errText, _ := status["error"].(string)
	if !strings.Contains(errText, "plugin.public_routes.v1") || !strings.Contains(errText, "1.0.17") {
		t.Errorf("webhook_status.error 应说明宿主公开路由能力缺失: %q", errText)
	}
	if registered {
		t.Error("未启用时不应标记为已注册")
	}
	msgs := host.messagesCopy()
	if len(msgs) != 1 || msgs[0].Title != "【⚠️ 蜂巢论坛通知连接失败】" {
		t.Fatalf("应发送一次失败提醒: %+v", msgs)
	}
	mustContain(t, msgs[0].Text, "plugin.public_routes.v1")
	mustContain(t, msgs[0].Text, "论坛通知尚未连通")
}

// TestWebhookSyncUnavailableWithoutPermission 验证管理员未授予 public:route 时：
// 明确提示授予、不请求论坛，并按同一原因 6 小时节流失败提醒。
func TestWebhookSyncUnavailableWithoutPermission(t *testing.T) {
	host := newFakeHost()
	host.caps.GrantedPermissions = []string{pluginsdk.PermSiteUserDataRead} // 缺 public:route
	p := newWebhookPlugin(t, host, nil)
	if ok := p.syncNotificationWebhook(context.Background(), true); ok {
		t.Fatal("未授予 public:route 时应失败")
	}
	if len(host.netRequestsCopy()) != 0 {
		t.Error("未授予 public:route 时不得请求论坛注册")
	}
	p.mu.RLock()
	status := p.webhookStatus
	registered := p.webhookRegistered
	p.mu.RUnlock()
	if status == nil || status["enabled"] != false || status["requestedEnabled"] != true || status["verified"] != false {
		t.Errorf("webhook_status 异常: %#v", status)
	}
	errText, _ := status["error"].(string)
	if !strings.Contains(errText, "public:route") || !strings.Contains(errText, "授予") {
		t.Errorf("webhook_status.error 应明确提示授予 public:route: %q", errText)
	}
	if registered {
		t.Error("未授予时不应标记为已注册")
	}
	msgs := host.messagesCopy()
	if len(msgs) != 1 || msgs[0].Title != "【⚠️ 蜂巢论坛通知连接失败】" {
		t.Fatalf("应发送一次失败提醒: %+v", msgs)
	}
	mustContain(t, msgs[0].Text, "public:route")
	mustContain(t, msgs[0].Text, "论坛通知尚未连通")
	// 同一原因 6 小时内不重复提醒。
	if ok := p.syncNotificationWebhook(context.Background(), true); ok {
		t.Fatal("仍应失败")
	}
	if len(host.messagesCopy()) != 1 {
		t.Errorf("6 小时内同原因失败提醒应被节流，实际消息数=%d", len(host.messagesCopy()))
	}
	// 超过 6 小时后再次提醒。
	p.now = func() time.Time { return time.Date(2026, 12, 29, 16, 1, 0, 0, time.UTC) }
	_ = p.syncNotificationWebhook(context.Background(), true)
	if len(host.messagesCopy()) != 2 {
		t.Errorf("超过 6 小时应再次提醒，实际消息数=%d", len(host.messagesCopy()))
	}
}

// TestWebhookSyncCapabilitiesProbeFailure 验证能力探测失败时诚实失败且不请求论坛。
func TestWebhookSyncCapabilitiesProbeFailure(t *testing.T) {
	host := newFakeHost()
	host.capErr = errors.New("capabilities bridge down")
	p := newWebhookPlugin(t, host, nil)
	if ok := p.syncNotificationWebhook(context.Background(), true); ok {
		t.Fatal("能力探测失败时应失败")
	}
	if len(host.netRequestsCopy()) != 0 {
		t.Error("能力探测失败不得请求论坛")
	}
	p.mu.RLock()
	status := p.webhookStatus
	p.mu.RUnlock()
	errText, _ := status["error"].(string)
	if !strings.Contains(errText, "无法读取宿主能力状态") || !strings.Contains(errText, "capabilities bridge down") {
		t.Errorf("webhook_status.error 异常: %q", errText)
	}
	if len(host.messagesCopy()) != 1 || host.messagesCopy()[0].Title != "【⚠️ 蜂巢论坛通知连接失败】" {
		t.Errorf("应发送一次失败提醒: %+v", host.messagesCopy())
	}
}

func TestWebhookSyncEnabledSuccessAndDisable(t *testing.T) {
	router := newForumRouter()
	router.on("GET", pathMe, 200, map[string]any{"data": map[string]any{"userId": 12345}})
	router.on("POST", pathNotificationWebhook, 200, map[string]any{"data": map[string]any{"configured": false}})
	router.on("PUT", pathNotificationWebhook, 200, map[string]any{"data": map[string]any{"configured": true}})
	base := newFakeHost()
	base.setNetHandler(router.handler())
	p := newWebhookPlugin(t, base, nil)
	if ok := p.syncNotificationWebhook(context.Background(), true); !ok {
		t.Fatal("启用流程应成功")
	}
	reqs := router.requestsCopy()
	if len(reqs) != 3 {
		t.Fatalf("注册请求数=%d，期望 3（GET /me + POST 测试 + PUT 启用）", len(reqs))
	}
	if reqs[0].Method != "GET" || reqs[1].Method != "POST" || reqs[2].Method != "PUT" {
		t.Errorf("请求顺序异常: %s %s %s", reqs[0].Method, reqs[1].Method, reqs[2].Method)
	}
	for _, req := range reqs {
		if req.Method == "PUT" && (req.FollowRedirects == nil || *req.FollowRedirects) {
			t.Errorf("PUT 请求必须显式 FollowRedirects=false: %+v", req)
		}
	}
	callbackToken := testWebhookToken(testInstanceID, testMPAPIKey)
	callbackURL := "https://mp.example.com:8443/mp/api/v1/plugin/public/FengchaoSignin/fengchao_webhook?instance=" + testInstanceID + "#token=" + callbackToken
	postBody := decodeMap(t, reqs[1].Body)
	if postBody["url"] != callbackURL {
		t.Errorf("候选测试 URL 异常: %v", postBody["url"])
	}
	if len(postBody) != 1 {
		t.Errorf("候选测试请求应只包含 url 字段: %v", postBody)
	}
	putBody := decodeMap(t, reqs[2].Body)
	if putBody["enabled"] != true || putBody["url"] != callbackURL {
		t.Errorf("启用请求异常: %v", putBody)
	}
	events, _ := putBody["events"].(map[string]any)
	if events["systemNotification"] != true || events["replyNotification"] != true || events["privateMessage"] != true {
		t.Errorf("events 异常: %v", putBody["events"])
	}
	p.mu.RLock()
	registered := p.webhookRegistered
	fp := p.webhookRegistrationFingerprint
	vfp := p.webhookVerifiedFingerprint
	uid := p.webhookForumUserID
	status := p.webhookStatus
	p.mu.RUnlock()
	if !registered || fp == "" || fp != vfp || uid != 12345 {
		t.Errorf("注册状态异常: registered=%v fp=%q vfp=%q uid=%d", registered, fp, vfp, uid)
	}
	if status["enabled"] != true || status["verified"] != true || status["tested"] != true || status["configured"] != true ||
		status["testedAt"] != "2026-12-29T10:00:00+00:00" || status["error"] != "" {
		t.Errorf("webhook_status 异常: %#v", status)
	}
	if len(base.messagesCopy()) != 0 {
		t.Errorf("成功注册不应发送失败提醒: %+v", base.messagesCopy())
	}
	if got, ok := base.kvValue(kvWebhookForumUserID); !ok || got != "12345" {
		t.Errorf("webhook_forum_user_id 未落盘: %q ok=%v", got, ok)
	}

	// 关闭流程：即使没有公开回调能力也应通知论坛关闭并清理本地登记。
	p.cfg.WebhookEnabled = false
	p.cancelTask(jobWebhookSync)
	_ = p.syncNotificationWebhook(context.Background(), false)
	reqs = router.requestsCopy()
	last := reqs[len(reqs)-1]
	if last.Method != "PUT" {
		t.Fatalf("关闭应调用 PUT: %s", last.Method)
	}
	closeBody := decodeMap(t, last.Body)
	if closeBody["enabled"] != false || closeBody["url"] != "" {
		t.Errorf("关闭请求体异常: %v", closeBody)
	}
	p.mu.RLock()
	registered = p.webhookRegistered
	status = p.webhookStatus
	p.mu.RUnlock()
	if registered {
		t.Error("关闭后应清理 webhook_registered")
	}
	if status["enabled"] != false || status["verified"] != false || status["error"] != "" {
		t.Errorf("关闭后 webhook_status 异常: %#v", status)
	}
}

// TestWebhookGrantRevocationClearsVerifiedAndRecoversOnInit 覆盖 F2 状态机：
// 已验证成功 → 撤销 public:route 触发 gating 失败（清除 verified 并落盘）→ 恢复授权 →
// 同配置 Init 因 verificationPending 重新同步并恢复 verified；registered 语义保持不变。
func TestWebhookGrantRevocationClearsVerifiedAndRecoversOnInit(t *testing.T) {
	router := newForumRouter()
	router.on("GET", pathMe, 200, map[string]any{"data": map[string]any{"userId": 12345}})
	router.on("POST", pathNotificationWebhook, 200, map[string]any{"data": map[string]any{"configured": false}})
	router.on("PUT", pathNotificationWebhook, 200, map[string]any{"data": map[string]any{"configured": true}})
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newWebhookPlugin(t, host, nil)
	ctx := context.Background()
	if ok := p.syncNotificationWebhook(ctx, true); !ok {
		t.Fatal("初始启用流程应成功")
	}
	p.mu.RLock()
	fp := p.webhookRegistrationFingerprint
	p.mu.RUnlock()
	if fp == "" {
		t.Fatal("初始注册指纹为空")
	}

	// 撤销 public:route：gating 失败，不向论坛发请求，清除 verified 但保留 registered。
	host.setGrantedPermissions([]string{pluginsdk.PermSiteUserDataRead})
	if ok := p.syncNotificationWebhook(ctx, true); ok {
		t.Fatal("撤销 public:route 后同步应失败")
	}
	p.mu.RLock()
	vfp := p.webhookVerifiedFingerprint
	registered := p.webhookRegistered
	rfp := p.webhookRegistrationFingerprint
	status := cloneJSONMap(p.webhookStatus)
	p.mu.RUnlock()
	if vfp != "" {
		t.Errorf("gating 失败后应清除 verified 指纹，实际=%q", vfp)
	}
	if !registered || rfp != fp {
		t.Errorf("gating 失败应保留 registered 语义: registered=%v rfp=%q fp=%q", registered, rfp, fp)
	}
	if _, ok := host.kvValue(kvWebhookVerifiedFingerprint); ok {
		t.Error("gating 失败后 webhook_verified_fingerprint 应从 KV 清除")
	}
	if status["verified"] != false || status["enabled"] != false || !strings.Contains(pyStr(status["error"]), "public:route") {
		t.Errorf("gating 失败状态异常: %#v", status)
	}
	if reqs := router.requestsCopy(); len(reqs) != 3 {
		t.Errorf("gating 失败不应访问论坛，请求数=%d，期望初始 3 次", len(reqs))
	}

	// 恢复授权：同配置 Init 应因 verified 指纹被清除而重新调度同步并恢复。
	host.setGrantedPermissions([]string{pluginsdk.PermSiteUserDataRead, pluginsdk.PermPublicRoute})
	p.webhookSyncDelay = 20 * time.Millisecond
	sameCfg := p.currentConfig().ToMap()
	if _, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{
		PluginID: pluginID, StorageNamespace: pluginID, CoreVersion: "1.0.17", Config: sameCfg,
	}); err != nil {
		t.Fatalf("恢复授权后同配置 Init 失败: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		p.mu.RLock()
		vfp = p.webhookVerifiedFingerprint
		p.mu.RUnlock()
		if vfp == fp {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("恢复授权后未重新验证恢复: verified=%q fp=%q", vfp, fp)
		}
		time.Sleep(10 * time.Millisecond)
	}
	p.mu.RLock()
	registered = p.webhookRegistered
	status = cloneJSONMap(p.webhookStatus)
	p.mu.RUnlock()
	if !registered {
		t.Error("恢复后 webhook_registered 应保持 true")
	}
	if status["enabled"] != true || status["verified"] != true || status["error"] != "" || status["tested"] != true {
		t.Errorf("恢复后 webhook_status 异常: %#v", status)
	}
	if reqs := router.requestsCopy(); len(reqs) != 6 {
		t.Errorf("恢复后应重新完成候选测试+启用，累计请求数=%d，期望 6", len(reqs))
	}
}

func TestWebhookSyncCandidateFailureAndSaveFailure(t *testing.T) {
	// 候选地址测试失败（POST 失败）。
	router := newForumRouter()
	router.on("GET", pathMe, 200, map[string]any{"data": map[string]any{"userId": 12345}})
	router.on("POST", pathNotificationWebhook, 502, map[string]any{"message": "callback unreachable"})
	base := newFakeHost()
	base.setNetHandler(router.handler())
	p := newWebhookPlugin(t, base, nil)
	if ok := p.syncNotificationWebhook(context.Background(), true); ok {
		t.Fatal("候选测试失败应返回 false")
	}
	p.mu.RLock()
	status := p.webhookStatus
	registered := p.webhookRegistered
	p.mu.RUnlock()
	if registered {
		t.Error("候选测试失败不应标记已注册")
	}
	if status["tested"] != false || status["error"] != "候选地址端到端测试未通过，论坛未启用该地址" || status["testError"] != "callback unreachable" {
		t.Errorf("候选失败状态异常: %#v", status)
	}
	if len(base.messagesCopy()) != 1 || base.messagesCopy()[0].Title != "【⚠️ 蜂巢论坛通知连接失败】" {
		t.Errorf("候选失败通知异常: %+v", base.messagesCopy())
	}

	// 候选地址通过但 PUT 保存失败。
	router2 := newForumRouter()
	router2.on("GET", pathMe, 200, map[string]any{"data": map[string]any{"userId": 12345}})
	router2.on("POST", pathNotificationWebhook, 200, map[string]any{"data": map[string]any{"configured": false}})
	router2.on("PUT", pathNotificationWebhook, 500, map[string]any{"message": "save failed"})
	base2 := newFakeHost()
	base2.setNetHandler(router2.handler())
	p2 := newWebhookPlugin(t, base2, nil)
	p2.sleepFn = func(time.Duration) {}
	if ok := p2.syncNotificationWebhook(context.Background(), true); ok {
		t.Fatal("保存配置失败应返回 false")
	}
	p2.mu.RLock()
	status2 := p2.webhookStatus
	p2.mu.RUnlock()
	if status2["tested"] != true || status2["error"] != "候选地址已连通，但论坛保存配置失败" || status2["testedAt"] != "2026-12-29T10:00:00+00:00" {
		t.Errorf("保存失败状态异常: %#v", status2)
	}
}

func TestWebhookSyncConfigValidation(t *testing.T) {
	cases := []struct {
		name  string
		extra map[string]any
		want  string
	}{
		{"no-api-key", map[string]any{"api_key": ""}, "请先配置论坛 MP 专用 API Key"},
		{"no-events", map[string]any{"webhook_system_notification": false, "webhook_reply_notification": false, "webhook_private_message": false}, "至少选择一种论坛通知"},
		{"bad-url", map[string]any{"webhook_public_url": "http://mp.example.com"}, "MP 公网地址必须是无账号、参数和片段的 HTTPS 地址"},
		{"bad-mp-key", map[string]any{"webhook_mp_api_key": "short"}, "请填写有效的 MP APIKEY"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := newFakeHost()
			p := newWebhookPlugin(t, host, tc.extra)
			if ok := p.syncNotificationWebhook(context.Background(), true); ok {
				t.Fatalf("%s 应失败", tc.name)
			}
			p.mu.RLock()
			status := p.webhookStatus
			p.mu.RUnlock()
			errText, _ := status["error"].(string)
			if !strings.Contains(errText, tc.want) {
				t.Errorf("error=%q，期望包含 %q", errText, tc.want)
			}
			if len(host.netRequestsCopy()) != 0 {
				t.Error("配置校验失败不应请求论坛")
			}
			msgs := host.messagesCopy()
			if len(msgs) != 1 || msgs[0].Title != "【⚠️ 蜂巢论坛通知连接失败】" {
				t.Errorf("应发送失败提醒: %+v", msgs)
			}
		})
	}
}

func TestWebhookAccessErrors(t *testing.T) {
	p := newWebhookPlugin(t, newFakeHost(), nil)
	p.mu.Lock()
	p.webhookForumUserID = 12345
	p.mu.Unlock()
	ctx := context.Background()
	body := webhookBody("system.notification.created", map[string]any{"notification": map[string]any{"id": "e1"}})
	validToken := testWebhookToken(testInstanceID, testMPAPIKey)

	cases := []struct {
		name       string
		req        webhookRequest
		wantCode   int
		wantDetail string
	}{
		{"short-instance", webhookRequest{Instance: "x", Token: validToken, Body: body}, 422, "Webhook 参数校验失败"},
		{"short-token", webhookRequest{Instance: testInstanceID, Token: "abc", Body: body}, 422, "Webhook 参数校验失败"},
		{"long-idempotency-key", webhookRequest{Instance: testInstanceID, Token: validToken, IdempotencyKey: strings.Repeat("x", 301), Body: body}, 422, "Webhook 参数校验失败"},
		{"long-idempotency-key-runes", webhookRequest{Instance: testInstanceID, Token: validToken, IdempotencyKey: strings.Repeat("密", 301), Body: body}, 422, "Webhook 参数校验失败"},
		{"wrong-instance", webhookRequest{Instance: "22222222-2222-4222-8222-222222222222", Token: validToken, Body: body}, 401, "Webhook 鉴权失败"},
		{"wrong-token", webhookRequest{Instance: testInstanceID, Token: strings.Repeat("a", 64), Body: body}, 401, "Webhook 鉴权失败"},
		// FastAPI 顺序：依赖（503/401）先于 handler 的 Idempotency-Key 长度校验。
		{"long-idempotency-wrong-token", webhookRequest{Instance: testInstanceID, Token: strings.Repeat("a", 64), IdempotencyKey: strings.Repeat("x", 301), Body: body}, 401, "Webhook 鉴权失败"},
		{"long-idempotency-wrong-instance", webhookRequest{Instance: "22222222-2222-4222-8222-222222222222", Token: validToken, IdempotencyKey: strings.Repeat("x", 301), Body: body}, 401, "Webhook 鉴权失败"},
		{"bad-body", webhookRequest{Instance: testInstanceID, Token: validToken, Body: []byte("{")}, 422, "Webhook 请求体校验失败"},
		{"bad-event", webhookRequest{Instance: testInstanceID, Token: validToken, Body: []byte(`{"event":"x","recipient":{"userId":12345}}`)}, 422, "不支持的论坛通知类型"},
		{"missing-event", webhookRequest{Instance: testInstanceID, Token: validToken, Body: []byte(`{"recipient":{"userId":12345}}`)}, 422, "Webhook 请求体校验失败"},
		{"long-event", webhookRequest{Instance: testInstanceID, Token: validToken, Body: []byte(`{"event":"` + strings.Repeat("x", 65) + `","recipient":{"userId":12345}}`)}, 422, "Webhook 请求体校验失败"},
		{"bad-recipient-type", webhookRequest{Instance: testInstanceID, Token: validToken, Body: []byte(`{"event":"system.notification.created","recipient":"x"}`)}, 422, "Webhook 请求体校验失败"},
		{"recipient-mismatch", webhookRequest{Instance: testInstanceID, Token: validToken, Body: []byte(`{"event":"system.notification.created","recipient":{"userId":999}}`)}, 403, "Webhook 接收账号与论坛绑定不一致"},
		{"missing-event-id", webhookRequest{Instance: testInstanceID, Token: validToken, Body: []byte(`{"event":"system.notification.created","recipient":{"userId":12345},"notification":{}}`)}, 422, "论坛通知缺少事件 ID"},
		{"trailing-json-object", webhookRequest{Instance: testInstanceID, Token: validToken, Body: []byte(`{"event":"system.notification.created","recipient":{"userId":12345}}{"event":"extra"}`)}, 422, "Webhook 请求体校验失败"},
		{"trailing-json-garbage", webhookRequest{Instance: testInstanceID, Token: validToken, Body: []byte(`{"event":"system.notification.created","recipient":{"userId":12345}}garbage`)}, 422, "Webhook 请求体校验失败"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, payload := p.handleForumWebhook(ctx, tc.req)
			if code != tc.wantCode {
				t.Errorf("status=%d，期望 %d (body=%v)", code, tc.wantCode, payload)
			}
			if detail, _ := payload["detail"].(string); detail != tc.wantDetail {
				t.Errorf("detail=%q，期望 %q", detail, tc.wantDetail)
			}
		})
	}

	// Idempotency-Key 的 max_length=300 按字符计数：300 个多字节字符允许，301 个拒绝。
	p2 := newWebhookPlugin(t, newFakeHost(), nil)
	p2.mu.Lock()
	p2.webhookForumUserID = 12345
	p2.mu.Unlock()
	req300 := validWebhookRequest("integration.webhook.test", map[string]any{"notification": map[string]any{"id": "idem-300"}})
	req300.IdempotencyKey = strings.Repeat("密", 300)
	code, payload := p2.handleForumWebhook(ctx, req300)
	if code != 200 || payload["message"] != "通知已提交" {
		t.Errorf("300 字符 Idempotency-Key 应通过校验: %d %v", code, payload)
	}
	assertWebhookDataNull(t, payload)
	req301 := validWebhookRequest("integration.webhook.test", map[string]any{"notification": map[string]any{"id": "idem-301"}})
	req301.IdempotencyKey = strings.Repeat("密", 301)
	code, payload = p2.handleForumWebhook(ctx, req301)
	// 参数校验发生在处理器之前，detail 为通用参数校验失败。
	if code != 422 || payload["detail"] != "Webhook 参数校验失败" {
		t.Errorf("301 字符 Idempotency-Key 应 422: %d %v", code, payload)
	}
	// 合法 JSON 之后的空白应被接受（Pydantic 允许尾随空白）。
	reqSpace := validWebhookRequest("integration.webhook.test", map[string]any{"notification": map[string]any{"id": "idem-space"}})
	reqSpace.Body = append(reqSpace.Body, []byte(" \n\t")...)
	if code, payload = p2.handleForumWebhook(ctx, reqSpace); code != 200 || payload["message"] != "通知已提交" {
		t.Errorf("JSON 尾部空白应被接受: %d %v", code, payload)
	}

	// 未启用 → 503；启用但 MP APIKEY 无效 → 503。
	p.mu.Lock()
	p.cfg.WebhookEnabled = false
	p.mu.Unlock()
	code, payload = p.handleForumWebhook(ctx, webhookRequest{Instance: testInstanceID, Token: validToken, Body: body})
	if code != 503 || payload["detail"] != "蜂巢论坛通知未启用" {
		t.Errorf("未启用响应异常: %d %v", code, payload)
	}
	// 未启用 + 超长 Idempotency-Key：依赖的 503 先于 handler 的 422。
	code, payload = p.handleForumWebhook(ctx, webhookRequest{Instance: testInstanceID, Token: validToken, IdempotencyKey: strings.Repeat("x", 301), Body: body})
	if code != 503 || payload["detail"] != "蜂巢论坛通知未启用" {
		t.Errorf("未启用 + 超长 Idempotency-Key 应返回 503，实际: %d %v", code, payload)
	}
	p.mu.Lock()
	p.cfg.WebhookEnabled = true
	p.cfg.WebhookMPAPIKey = "short"
	p.mu.Unlock()
	code, payload = p.handleForumWebhook(ctx, webhookRequest{Instance: testInstanceID, Token: validToken, Body: body})
	if code != 503 || payload["detail"] != "蜂巢论坛通知尚未完成配置" {
		t.Errorf("未完成配置响应异常: %d %v", code, payload)
	}
	if len(p.hostClient().(*fakeHost).messagesCopy()) != 0 {
		t.Error("鉴权失败不应发送通知")
	}
}

func systemPayload(id, title, content string) map[string]any {
	return map[string]any{"notification": map[string]any{
		"id": id, "title": title, "content": content, "createdAt": "2026-12-29T10:00:00Z",
		"inboxUrl": "https://fengchao.chat/inbox/1",
	}}
}

func TestWebhookSystemNotificationRenderingAndIdempotency(t *testing.T) {
	host := newFakeHost()
	p := newWebhookPlugin(t, host, nil)
	p.mu.Lock()
	p.webhookForumUserID = 12345
	p.mu.Unlock()
	ctx := context.Background()
	req := validWebhookRequest("system.notification.created", systemPayload("evt-1", "标题A", "正文A"))
	code, payload := p.handleForumWebhook(ctx, req)
	if code != 200 || payload["success"] != true || payload["message"] != "通知已提交" {
		t.Fatalf("首次投递异常: %d %v", code, payload)
	}
	assertWebhookDataNull(t, payload)
	msgs := host.messagesCopy()
	if len(msgs) != 1 {
		t.Fatalf("消息数=%d", len(msgs))
	}
	m := msgs[0]
	if m.Title != "🔔 蜂巢论坛 · 系统通知" {
		t.Errorf("标题=%q", m.Title)
	}
	wantText := "📌 标题A\n\n正文A\n\n🕒 通知时间：2026-12-29 10:00:00\n👉 点击卡片查看通知详情"
	if m.Text != wantText {
		t.Errorf("正文异常:\nwant: %q\ngot:  %q", wantText, m.Text)
	}
	// inboxUrl 指向 fengchao.chat，与测试 API base（fengchao.test）不同域，应按上游逻辑回退。
	if m.Image != forumNotificationCardImage || m.Link != "https://fengchao.test/notifications" || m.ForcePlain != true || m.MType != "站点" {
		t.Errorf("卡片属性异常: %+v", m)
	}
	// 同一事件重复投递 → 幂等。
	req.IdempotencyKey = "idem-header"
	code, payload = p.handleForumWebhook(ctx, req)
	if code != 200 || payload["message"] != "通知已处理" {
		t.Errorf("重复投递响应异常: %d %v", code, payload)
	}
	assertWebhookDataNull(t, payload)
	if len(host.messagesCopy()) != 1 {
		t.Error("重复事件不应重复投递")
	}
	expectedDeliveryKey := sha256Hex("system.notification.created:12345:evt-1")
	if got, ok := host.kvValue(kvWebhookDeliveries); !ok || !strings.Contains(got, expectedDeliveryKey) {
		t.Errorf("webhook_deliveries 未保存幂等键 %s: %q ok=%v", expectedDeliveryKey, got, ok)
	}
	// 不同事件 ID → 新投递。
	req2 := validWebhookRequest("system.notification.created", systemPayload("evt-2", "标题B", "正文B"))
	code, payload = p.handleForumWebhook(ctx, req2)
	if code != 200 || payload["message"] != "通知已提交" || len(host.messagesCopy()) != 2 {
		t.Errorf("新事件投递异常: %d %v msgs=%d", code, payload, len(host.messagesCopy()))
	}
	// 7 天窗口外的旧投递记录会被清理并保留在最近 200 条。
	p.mu.Lock()
	p.webhookDeliveries = append([]map[string]any{{"key": "old", "at": float64(p.timeNow().Unix() - 8*24*3600)}}, p.webhookDeliveries...)
	p.mu.Unlock()
	req3 := validWebhookRequest("system.notification.created", systemPayload("evt-3", "标题C", "正文C"))
	_, _ = p.handleForumWebhook(ctx, req3)
	deliveriesRaw, _ := host.kvValue(kvWebhookDeliveries)
	if strings.Contains(deliveriesRaw, `"old"`) {
		t.Error("超过 7 天的投递记录应被清理")
	}
	// 关闭系统通知订阅后，该事件返回“未订阅”，但未知事件仍 422。
	p.mu.Lock()
	p.cfg.WebhookSystemNotify = false
	p.mu.Unlock()
	req4 := validWebhookRequest("system.notification.created", systemPayload("evt-4", "标题D", "正文D"))
	code, payload = p.handleForumWebhook(ctx, req4)
	if code != 200 || payload["message"] != "该通知类型未订阅" {
		t.Errorf("未订阅事件响应异常: %d %v", code, payload)
	}
	assertWebhookDataNull(t, payload)
	req5 := validWebhookRequest("unknown.event", map[string]any{})
	code, payload = p.handleForumWebhook(ctx, req5)
	if code != 422 || payload["detail"] != "不支持的论坛通知类型" {
		t.Errorf("未知事件响应异常: %d %v", code, payload)
	}
}

func TestWebhookReplyAndPrivateAndTestRendering(t *testing.T) {
	host := newFakeHost()
	p := newWebhookPlugin(t, host, nil)
	p.mu.Lock()
	p.webhookForumUserID = 12345
	p.mu.Unlock()
	ctx := context.Background()

	// 回答通知：标题/正文/链接（inboxUrl 缺失时回退 API base + /notifications）。
	reply := map[string]any{"notification": map[string]any{
		"id": "r-1", "title": "有人回复了你", "content": "看看这个", "createdAt": "2026-12-29T10:00:00Z",
	}}
	code, payload := p.handleForumWebhook(ctx, validWebhookRequest("reply.notification.created", reply))
	if code != 200 || payload["message"] != "通知已提交" {
		t.Fatalf("回复通知投递失败: %d %v", code, payload)
	}
	m := host.messagesCopy()[0]
	if m.Title != "💬 蜂巢论坛 · 新回复" {
		t.Errorf("回复标题=%q", m.Title)
	}
	wantReply := "📝 有人回复了你\n\n看看这个\n\n🕒 回复时间：2026-12-29 10:00:00\n👉 点击卡片查看完整讨论"
	if m.Text != wantReply {
		t.Errorf("回复正文异常:\nwant: %q\ngot:  %q", wantReply, m.Text)
	}
	if m.Link != "https://fengchao.test/notifications" {
		t.Errorf("回复回退链接=%q", m.Link)
	}

	// 私信：sender 显示名/用户名、预览兜底、/inbox 回退链接。
	private := map[string]any{
		"message": map[string]any{"id": "p-1", "preview": "", "content": "私信内容", "createdAt": "2026-12-29T10:00:00Z"},
		"sender":  map[string]any{"displayName": "Bob", "username": "bob"},
	}
	code, payload = p.handleForumWebhook(ctx, validWebhookRequest("private.message.created", private))
	if code != 200 {
		t.Fatalf("私信通知投递失败: %d %v", code, payload)
	}
	m = host.messagesCopy()[1]
	if m.Title != "✉️ 蜂巢论坛 · 新私信" {
		t.Errorf("私信标题=%q", m.Title)
	}
	wantPrivate := "👤 发件人：Bob（@bob）\n\n💭 私信内容\n\n🕒 发送时间：2026-12-29 10:00:00\n👉 点击卡片打开私信会话"
	if m.Text != wantPrivate {
		t.Errorf("私信正文异常:\nwant: %q\ngot:  %q", wantPrivate, m.Text)
	}
	if m.Link != "https://fengchao.test/inbox" {
		t.Errorf("私信回退链接=%q", m.Link)
	}

	// 测试事件：固定标题、正文与论坛链接。
	testEvent := map[string]any{"notification": map[string]any{"id": "t-1", "createdAt": "2026-12-29T10:00:00Z"}}
	code, payload = p.handleForumWebhook(ctx, validWebhookRequest("integration.webhook.test", testEvent))
	if code != 200 {
		t.Fatalf("测试事件投递失败: %d %v", code, payload)
	}
	m = host.messagesCopy()[2]
	if m.Title != "✅ 蜂巢论坛通知已连通" {
		t.Errorf("测试事件标题=%q", m.Title)
	}
	wantTest := "🔔 论坛通知接入成功\n\n当前 MoviePilot 公网地址与实例密钥均已通过端到端验证。\n\n🕒 验证时间：2026-12-29 10:00:00\n👉 点击卡片可前往蜂巢论坛"
	if m.Text != wantTest {
		t.Errorf("测试事件正文异常:\nwant: %q\ngot:  %q", wantTest, m.Text)
	}
	if m.Link != "https://fengchao.test" {
		t.Errorf("测试事件链接=%q", m.Link)
	}

	// inboxUrl 仅允许与论坛同域的 HTTPS 地址。
	if got := p.safeForumInboxURL("http://fengchao.chat/inbox", "/notifications"); got != "https://fengchao.test/notifications" {
		t.Errorf("http inboxUrl 应回退: %q", got)
	}
	if got := p.safeForumInboxURL("https://evil.example/inbox", "/notifications"); got != "https://fengchao.test/notifications" {
		t.Errorf("跨站 inboxUrl 应回退: %q", got)
	}
	if got := p.safeForumInboxURL("https://fengchao.test/inbox/9?x=1#frag", "/notifications"); got != "https://fengchao.test/inbox/9?x=1" {
		t.Errorf("同域 inboxUrl 处理异常: %q", got)
	}
	if got := p.safeForumInboxURL("", "/notifications"); got != "https://fengchao.test/notifications" {
		t.Errorf("空 inboxUrl 应回退: %q", got)
	}
}

func TestWebhookUnsubscribedEventsAndCleanText(t *testing.T) {
	host := newFakeHost()
	p := newWebhookPlugin(t, host, map[string]any{
		"webhook_system_notification": false, "webhook_reply_notification": false, "webhook_private_message": false,
	})
	p.mu.Lock()
	p.webhookForumUserID = 12345
	p.mu.Unlock()
	ctx := context.Background()
	for _, event := range []string{"system.notification.created", "reply.notification.created", "private.message.created"} {
		code, payload := p.handleForumWebhook(ctx, validWebhookRequest(event, map[string]any{"notification": map[string]any{"id": "x"}, "message": map[string]any{"id": "x"}}))
		if code != 200 || payload["message"] != "该通知类型未订阅" {
			t.Errorf("%s 未订阅响应异常: %d %v", event, code, payload)
		}
		assertWebhookDataNull(t, payload)
	}
	if len(host.messagesCopy()) != 0 {
		t.Error("未订阅事件不应投递")
	}
	// 控制字符清理与截断。
	reply := map[string]any{"notification": map[string]any{
		"id": "r-2", "title": "标\x00题", "content": strings.Repeat("长", 2000), "createdAt": "2026-12-29T10:00:00Z",
	}}
	p.mu.Lock()
	p.cfg.WebhookReplyNotify = true
	p.mu.Unlock()
	_, _ = p.handleForumWebhook(ctx, validWebhookRequest("reply.notification.created", reply))
	m := host.messagesCopy()[0]
	mustContain(t, m.Text, "标")
	if strings.Contains(m.Text, "\x00") {
		t.Error("控制字符未被清理")
	}
	if strings.Count(m.Text, "长") != 1800 {
		t.Errorf("content 应截断为 1800 字符，实际=%d", strings.Count(m.Text, "长"))
	}
}

func TestWebhookRateLimit(t *testing.T) {
	host := newFakeHost()
	p := newWebhookPlugin(t, host, nil)
	p.mu.Lock()
	p.webhookForumUserID = 12345
	p.mu.Unlock()
	ctx := context.Background()
	req := validWebhookRequest("integration.webhook.test", map[string]any{"notification": map[string]any{"id": "rate-1"}})
	p.webhookLock.Lock()
	p.webhookRateWindowStart = p.timeNow()
	p.webhookRateCount = webhookRateLimitCount
	p.webhookLock.Unlock()
	code, payload := p.handleForumWebhook(ctx, req)
	if code != 429 || payload["detail"] != "Webhook 请求过于频繁" {
		t.Errorf("超出 120 次/分钟应返回 429，实际 %d %v", code, payload)
	}
	// 窗口过期后恢复。
	p.webhookLock.Lock()
	p.webhookRateWindowStart = p.timeNow().Add(-61 * time.Second)
	p.webhookLock.Unlock()
	code, payload = p.handleForumWebhook(ctx, req)
	if code != 200 || payload["message"] != "通知已提交" {
		t.Errorf("窗口过期后应放行，实际 %d %v", code, payload)
	}
	// 通过连续请求计数验证窗口内每分钟最多 120 次（先重置状态）。
	p.webhookLock.Lock()
	p.webhookRateWindowStart = p.timeNow()
	p.webhookRateCount = 0
	p.webhookLock.Unlock()
	for i := 0; i < 120; i++ {
		reqN := validWebhookRequest("integration.webhook.test", map[string]any{"notification": map[string]any{"id": fmt.Sprintf("rate-%d", i)}})
		if code, payload := p.handleForumWebhook(ctx, reqN); code != 200 {
			t.Fatalf("第 %d 次请求应成功，实际 %d %v", i+1, code, payload)
		}
	}
	reqOver := validWebhookRequest("integration.webhook.test", map[string]any{"notification": map[string]any{"id": "rate-over"}})
	if code, _ := p.handleForumWebhook(ctx, reqOver); code != 429 {
		t.Errorf("第 121 次请求应返回 429，实际 %d", code)
	}
}

// TestWebhookDeliveryFailureReturns500AndCanRetry 验证投递失败状态码为 500（上游未捕获异常），
// 且失败时不写入幂等记录，论坛重试同一事件可以成功投递。
func TestWebhookDeliveryFailureReturns500AndCanRetry(t *testing.T) {
	host := newFakeHost()
	p := newWebhookPlugin(t, host, nil)
	p.mu.Lock()
	p.webhookForumUserID = 12345
	p.mu.Unlock()
	ctx := context.Background()
	host.messageErr = fmt.Errorf("notify chain down")
	req := validWebhookRequest("integration.webhook.test", map[string]any{"notification": map[string]any{"id": "evt-fail-1"}})
	code, payload := p.handleForumWebhook(ctx, req)
	if code != http.StatusInternalServerError {
		t.Errorf("投递失败应返回 500（上游未捕获异常），实际=%d body=%v", code, payload)
	}
	if payload["detail"] != "通知投递失败" {
		t.Errorf("投递失败 detail=%q", payload["detail"])
	}
	if len(host.messagesCopy()) != 0 {
		t.Errorf("投递失败不应记录消息: %+v", host.messagesCopy())
	}
	if _, ok := host.kvValue(kvWebhookDeliveries); ok {
		t.Error("投递失败不应写入 webhook_deliveries（否则论坛重试会被幂等吞掉）")
	}

	// 清除通知链故障后，同一事件重试应成功。
	host.messageErr = nil
	code, payload = p.handleForumWebhook(ctx, req)
	if code != 200 || payload["message"] != "通知已提交" {
		t.Fatalf("故障恢复后同一事件应投递成功: %d %v", code, payload)
	}
	assertWebhookDataNull(t, payload)
	if len(host.messagesCopy()) != 1 {
		t.Errorf("恢复后应投递 1 条消息，实际=%d", len(host.messagesCopy()))
	}
}

// TestWebhookConcurrentDeliveriesSerializeKVWrites 验证 webhook 投递记录在 webhookLock 内落盘：
// 并发投递时（首个 KVSet 人为延迟）每次写入的快照都包含之前已提交的记录，不会旧快照后写。
func TestWebhookConcurrentDeliveriesSerializeKVWrites(t *testing.T) {
	host := newFakeHost()
	p := newWebhookPlugin(t, host, nil)
	p.mu.Lock()
	p.webhookForumUserID = 12345
	p.mu.Unlock()
	const deliveries = 8
	var once sync.Once
	host.setKVSetHook(func(key string) {
		if key == kvWebhookDeliveries {
			// 模拟慢落盘：若锁在 saveKV 之前释放，后续投递会先写入更大的快照，造成旧快照后写。
			once.Do(func() { time.Sleep(80 * time.Millisecond) })
		}
	})
	var wg sync.WaitGroup
	errs := make(chan string, deliveries)
	for i := 0; i < deliveries; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req := validWebhookRequest("integration.webhook.test", map[string]any{
				"notification": map[string]any{"id": fmt.Sprintf("evt-concurrent-%d", i)},
			})
			code, payload := p.handleForumWebhook(context.Background(), req)
			if code != 200 || payload["success"] != true {
				errs <- fmt.Sprintf("event %d: code=%d payload=%v", i, code, payload)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Error(msg)
	}
	writes := host.kvWritesCopy(kvWebhookDeliveries)
	if len(writes) != deliveries {
		t.Fatalf("webhook_deliveries 写入次数=%d，期望 %d", len(writes), deliveries)
	}
	for i, write := range writes {
		var rows []any
		if err := json.Unmarshal([]byte(write.Value), &rows); err != nil {
			t.Fatalf("第 %d 次写入不是合法 JSON: %v", i+1, err)
		}
		if len(rows) != i+1 {
			t.Errorf("第 %d 次写入包含 %d 条投递记录，期望 %d（旧快照后写会丢记录）", i+1, len(rows), i+1)
		}
	}
	final, ok := host.kvValue(kvWebhookDeliveries)
	if !ok {
		t.Fatal("最终 webhook_deliveries 未写入")
	}
	for i := 0; i < deliveries; i++ {
		key := sha256Hex(fmt.Sprintf("integration.webhook.test:12345:evt-concurrent-%d", i))
		if !strings.Contains(final, key) {
			t.Errorf("最终 webhook_deliveries 缺少事件 %d 的幂等键 %s", i, key)
		}
	}
	if len(host.messagesCopy()) != deliveries {
		t.Errorf("并发投递消息数=%d，期望 %d", len(host.messagesCopy()), deliveries)
	}
}

// TestServePublicHTTP 验证 #532 公开回调入口：
// 只接受 /fengchao_webhook + POST；instance 来自 query，token/Idempotency-Key 来自白名单请求头；
// 原始 body 交给 handleForumWebhook，返回与管理员入口完全一致的协议（成功 data:null、401/403/422/429 等）。
// query token 不被公开入口接受（仅动作入口保留管理员排障回退）。
func TestServePublicHTTP(t *testing.T) {
	host := newFakeHost()
	p := newWebhookPlugin(t, host, nil)
	p.mu.Lock()
	p.webhookForumUserID = 12345
	p.mu.Unlock()

	do := func(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		// 模拟宿主公开路由入口覆写的权威头（宿主 UDS 转发时设置）。
		req.Header.Set("X-MP-Public-Route", "true")
		req.Header.Set("X-MP-Client-IP", "203.0.113.9")
		req.Header.Set("X-MP-Plugin-ID", pluginID)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		p.ServePublicHTTP(rec, req)
		return rec
	}

	token := testWebhookToken(testInstanceID, testMPAPIKey)
	publicPath := webhookRoutePath + "?instance=" + testInstanceID
	body := string(webhookBody("system.notification.created", systemPayload("pub-1", "标题", "正文")))
	validHeaders := map[string]string{
		webhookTokenHeader:       token,
		webhookIdempotencyHeader: "idem-public-1",
	}

	// 成功：读取 query/header/body 并投递，成功体含 data:null。
	rec := do(http.MethodPost, publicPath, body, validHeaders)
	if rec.Code != http.StatusOK {
		t.Fatalf("公开回调成功状态=%d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeMap(t, rec.Body.String())
	if payload["success"] != true || payload["message"] != "通知已提交" {
		t.Errorf("公开回调响应异常: %v", payload)
	}
	assertWebhookDataNull(t, payload)
	if len(host.messagesCopy()) != 1 || host.messagesCopy()[0].Title != "🔔 蜂巢论坛 · 系统通知" {
		t.Fatalf("公开回调未投递通知: %+v", host.messagesCopy())
	}

	// 相同事件重复投递 → 幂等（Idempotency-Key 从 header 读取）。
	rec = do(http.MethodPost, publicPath, body, validHeaders)
	payload = decodeMap(t, rec.Body.String())
	if rec.Code != http.StatusOK || payload["message"] != "通知已处理" {
		t.Errorf("幂等重复响应异常: %d %v", rec.Code, payload)
	}
	assertWebhookDataNull(t, payload)
	if len(host.messagesCopy()) != 1 {
		t.Error("重复投递不应重复触发通知")
	}

	// 不接受 query token：缺少白名单 header 时即便 query 带合法 token 也按参数校验失败（422）。
	rec = do(http.MethodPost, publicPath+"&token="+token, body, nil)
	payload = decodeMap(t, rec.Body.String())
	if rec.Code != http.StatusUnprocessableEntity || payload["detail"] != "Webhook 参数校验失败" {
		t.Errorf("query token 不应被公开回调接受: %d %v", rec.Code, payload)
	}
	if len(host.messagesCopy()) != 1 {
		t.Error("鉴权失败不应投递")
	}

	// 错误 token → 401。
	rec = do(http.MethodPost, publicPath, body, map[string]string{webhookTokenHeader: strings.Repeat("a", 64)})
	if rec.Code != http.StatusUnauthorized || decodeMap(t, rec.Body.String())["detail"] != "Webhook 鉴权失败" {
		t.Errorf("错误 token 响应异常: %d %s", rec.Code, rec.Body.String())
	}
	// instance 不匹配 → 401。
	rec = do(http.MethodPost, webhookRoutePath+"?instance=22222222-2222-4222-8222-222222222222", body, validHeaders)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("instance 不匹配应 401: %d %s", rec.Code, rec.Body.String())
	}
	// 请求体不合法 → 422。
	rec = do(http.MethodPost, publicPath, `{"event":`, validHeaders)
	if rec.Code != http.StatusUnprocessableEntity || decodeMap(t, rec.Body.String())["detail"] != "Webhook 请求体校验失败" {
		t.Errorf("非法请求体响应异常: %d %s", rec.Code, rec.Body.String())
	}
	// 账号绑定不一致 → 403。
	mismatchBody := string(webhookBody("system.notification.created", map[string]any{
		"recipient":    map[string]any{"userId": 999},
		"notification": map[string]any{"id": "pub-2"},
	}))
	rec = do(http.MethodPost, publicPath, mismatchBody, validHeaders)
	if rec.Code != http.StatusForbidden || decodeMap(t, rec.Body.String())["detail"] != "Webhook 接收账号与论坛绑定不一致" {
		t.Errorf("账号绑定不一致响应异常: %d %s", rec.Code, rec.Body.String())
	}
	// 未支持的 event → 422。
	rec = do(http.MethodPost, publicPath, string(webhookBody("unknown.event", map[string]any{})), validHeaders)
	if rec.Code != http.StatusUnprocessableEntity || decodeMap(t, rec.Body.String())["detail"] != "不支持的论坛通知类型" {
		t.Errorf("未知事件响应异常: %d %s", rec.Code, rec.Body.String())
	}
	// 通知投递失败 → 500（上游未捕获异常），且不写入幂等记录；协议与管理员入口一致。
	host.messageErr = errors.New("notify chain down")
	failBody := string(webhookBody("integration.webhook.test", map[string]any{"notification": map[string]any{"id": "pub-fail"}}))
	rec = do(http.MethodPost, publicPath, failBody, validHeaders)
	if rec.Code != http.StatusInternalServerError || decodeMap(t, rec.Body.String())["detail"] != "通知投递失败" {
		t.Errorf("投递失败响应异常: %d %s", rec.Code, rec.Body.String())
	}
	host.messageErr = nil
	// 插件内限流 → 429（宿主另有边缘限流，插件保留上游 60s/120 次语义）。
	p.webhookLock.Lock()
	p.webhookRateWindowStart = p.timeNow()
	p.webhookRateCount = webhookRateLimitCount
	p.webhookLock.Unlock()
	rec = do(http.MethodPost, publicPath, body, validHeaders)
	if rec.Code != http.StatusTooManyRequests || decodeMap(t, rec.Body.String())["detail"] != "Webhook 请求过于频繁" {
		t.Errorf("限流响应异常: %d %s", rec.Code, rec.Body.String())
	}
	p.webhookLock.Lock()
	p.webhookRateWindowStart = time.Time{}
	p.webhookRateCount = 0
	p.webhookLock.Unlock()

	// 非 POST → 405 且 Allow: POST（宿主也会在边缘先拒绝，插件侧仍防御）。
	rec = do(http.MethodGet, publicPath, "", nil)
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
		t.Errorf("非 POST 响应异常: %d allow=%q body=%s", rec.Code, rec.Header().Get("Allow"), rec.Body.String())
	}
	// 非声明路径 → 404。
	rec = do(http.MethodPost, "/other", body, validHeaders)
	if rec.Code != http.StatusNotFound {
		t.Errorf("未知公开路径应 404: %d %s", rec.Code, rec.Body.String())
	}
	// 未启用 → 503（与上游/代理入口协议一致）。
	p.mu.Lock()
	p.cfg.WebhookEnabled = false
	p.mu.Unlock()
	rec = do(http.MethodPost, publicPath, body, map[string]string{webhookTokenHeader: token})
	if rec.Code != http.StatusServiceUnavailable || decodeMap(t, rec.Body.String())["detail"] != "蜂巢论坛通知未启用" {
		t.Errorf("未启用响应异常: %d %s", rec.Code, rec.Body.String())
	}
}
