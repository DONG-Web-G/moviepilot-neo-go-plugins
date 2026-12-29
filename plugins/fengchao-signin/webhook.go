package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	webhookTokenMinKeyLength = 16
	webhookTokenMaxKeyLength = 512
	webhookRateLimitWindow   = 60 * time.Second
	webhookRateLimitCount    = 120
	webhookDeliveryRetention = 7 * 24 * 60 * 60
	webhookFailureThrottle   = 6 * 60 * 60
	webhookMaxDeliveryRows   = 200
)

var reWebhookTokenMask = regexp.MustCompile(`(?i)(token=)[a-f0-9]{64}`)

// normalizedWebhookPublicURL 对应上游 _normalized_webhook_public_url。
func normalizedWebhookPublicURL(publicURL string) (string, error) {
	candidate := strings.TrimRight(strings.TrimSpace(publicURL), "/")
	parsed, err := url.Parse(candidate)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil ||
		parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("MP 公网地址必须是无账号、参数和片段的 HTTPS 地址")
	}
	path := strings.TrimRight(parsed.EscapedPath(), "/")
	return "https://" + parsed.Host + path, nil
}

// webhookToken 对应上游 _webhook_token：由 MP APIKEY 派生实例专用密钥，主 APIKEY 不离开 MoviePilot。
func (p *Plugin) webhookToken(cfg Config) (string, error) {
	key := cfg.WebhookMPAPIKey
	if utf8.RuneCountInString(key) < webhookTokenMinKeyLength || utf8.RuneCountInString(key) > webhookTokenMaxKeyLength {
		return "", errors.New("请填写有效的 MP APIKEY")
	}
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte("fengchao-webhook:" + p.instanceID()))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// webhookCallbackPath 返回论坛回调的插件路由路径；宿主缺口 #532 未补齐时使用上游固定路径。
// 目前只识别 PublicWebhookPath；Manifest public_routes / feature 不会被自动探测。
func (p *Plugin) webhookCallbackPath(ctx context.Context) string {
	host := p.hostClient()
	if host != nil {
		if provider, ok := host.(publicWebhookProvider); ok {
			path, supported, err := provider.PublicWebhookPath(ctx)
			if err == nil && supported && strings.TrimSpace(path) != "" {
				path = strings.TrimSpace(path)
				if !strings.HasPrefix(path, "/") {
					path = "/" + path
				}
				return path
			}
		}
	}
	return webhookRoutePath
}

// webhookPublicAvailable 判断宿主是否已通过 PublicWebhookPath 提供可匿名回连的公开路由（缺口 #532）。
// 注意：Manifest public_routes + 对应 feature 不会被自动识别；若宿主只实现方案 A，需要在宿主
// 同时实现 PublicWebhookPath，或后续修改本探测逻辑并补测试。
func (p *Plugin) webhookPublicAvailable(ctx context.Context) bool {
	host := p.hostClient()
	if host == nil {
		return false
	}
	provider, ok := host.(publicWebhookProvider)
	if !ok {
		return false
	}
	path, supported, err := provider.PublicWebhookPath(ctx)
	return err == nil && supported && strings.TrimSpace(path) != ""
}

// buildNotificationWebhookURL 对应上游 _build_notification_webhook_url。
func (p *Plugin) buildNotificationWebhookURL(ctx context.Context, cfg Config) (string, error) {
	baseURL, err := normalizedWebhookPublicURL(cfg.WebhookPublicURL)
	if err != nil {
		return "", err
	}
	token, err := p.webhookToken(cfg)
	if err != nil {
		return "", err
	}
	query := url.Values{}
	query.Set("instance", p.instanceID())
	fragment := url.Values{}
	fragment.Set("token", token)
	callbackPath := p.webhookCallbackPath(ctx)
	if !strings.HasPrefix(callbackPath, "/") {
		callbackPath = "/" + callbackPath
	}
	return baseURL + callbackPath + "?" + query.Encode() + "#" + fragment.Encode(), nil
}

// webhookRegistrationFingerprintValue 对应上游 _webhook_registration_fingerprint：仅当有效回调变化时同步论坛设置。
func (p *Plugin) webhookRegistrationFingerprintValue() (string, error) {
	cfg := p.currentConfig()
	events := map[string]any{
		"systemNotification": cfg.WebhookSystemNotify,
		"replyNotification":  cfg.WebhookReplyNotify,
		"privateMessage":     cfg.WebhookPrivateMessage,
	}
	urlValue := ""
	if cfg.WebhookEnabled {
		callbackURL, err := p.buildNotificationWebhookURL(context.Background(), cfg)
		if err != nil {
			return "", err
		}
		urlValue = callbackURL
	}
	config := map[string]any{
		"enabled": cfg.WebhookEnabled,
		"events":  events,
		"url":     urlValue,
	}
	encoded, err := marshalCompact(config)
	if err != nil {
		return "", err
	}
	return sha256Hex(encoded), nil
}

// saveWebhookStatus 对应上游 _save_webhook_status：合并字段并写入 updatedAt。
func (p *Plugin) saveWebhookStatus(ctx context.Context, values map[string]any) {
	p.mu.Lock()
	current := p.webhookStatus
	if current == nil {
		current = map[string]any{}
	}
	for k, v := range values {
		current[k] = v
	}
	current["updatedAt"] = pythonISOFormat(p.nowUTC())
	p.webhookStatus = current
	snapshot := cloneJSONMap(current)
	p.mu.Unlock()
	p.saveKV(ctx, kvWebhookStatus, snapshot)
}

// cleanWebhookText 对应上游 _clean_webhook_text：去除控制字符、裁剪空白并按字符截断。
func cleanWebhookText(value any, limit int) string {
	text := pyStrOrEmpty(value)
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		if (r >= 0x00 && r <= 0x08) || r == 0x0b || r == 0x0c || (r >= 0x0e && r <= 0x1f) || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return truncateRunes(strings.TrimSpace(b.String()), limit)
}

// safeForumInboxURL 对应上游 _safe_forum_inbox_url：仅允许与论坛同域的 HTTPS 收件箱地址。
func (p *Plugin) safeForumInboxURL(value any, fallbackPath string) string {
	apiBase := p.apiBase()
	fallback := apiBase + fallbackPath
	raw := pyStrOrEmpty(value)
	if strings.TrimSpace(raw) == "" {
		return fallback
	}
	target, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fallback
	}
	forum, err := url.Parse(apiBase)
	if err != nil {
		return fallback
	}
	if target.Scheme != "https" || !strings.EqualFold(target.Host, forum.Host) || target.User != nil {
		return fallback
	}
	path := target.Path
	if path == "" {
		path = "/inbox"
	}
	return (&url.URL{Scheme: target.Scheme, Host: target.Host, Path: path, RawQuery: target.RawQuery}).String()
}

// notifyWebhookConfigurationFailure 对应上游 _notify_webhook_configuration_failure：
// 同一原因 6 小时内只提醒一次，且对派生 token 做脱敏。
func (p *Plugin) notifyWebhookConfigurationFailure(ctx context.Context, reason string) {
	safeReason := cleanWebhookText(reason, 500)
	safeReason = reWebhookTokenMask.ReplaceAllString(safeReason, "${1}[已隐藏]")
	fingerprint := sha256Hex(safeReason)
	p.mu.RLock()
	previous := p.webhookFailureNotice
	p.mu.RUnlock()
	nowUnix := p.timeNow().Unix()
	if previous != nil {
		if pyStrOrEmpty(previous["fingerprint"]) == fingerprint {
			if previousAt, ok := pyFloat(previous["at"]); ok && float64(nowUnix)-previousAt < webhookFailureThrottle {
				return
			}
		}
	}
	displayReason := safeReason
	if displayReason == "" {
		displayReason = "未知错误"
	}
	text := fmt.Sprintf("论坛通知尚未连通：%s\n\n请检查 MoviePilot 公网 HTTPS 地址、反向代理路径和 MoviePilot APIKEY。修正后保存插件配置，会自动重新注册并测试。", displayReason)
	if err := p.postMessage(ctx, "【⚠️ 蜂巢论坛通知连接失败】", text, "", "", false); err != nil {
		pluginsdk.LogWarn("蜂巢论坛通知连接失败提醒发送失败", map[string]any{"error": err.Error()})
	}
	notice := map[string]any{"fingerprint": fingerprint, "at": float64(nowUnix)}
	p.mu.Lock()
	p.webhookFailureNotice = notice
	p.mu.Unlock()
	p.saveKV(ctx, kvWebhookFailureNotice, notice)
}

// syncNotificationWebhook 对应上游 _sync_notification_webhook：先验证候选地址，再原子更新论坛通知设置。
func (p *Plugin) syncNotificationWebhook(ctx context.Context, sendTest bool) bool {
	_ = sendTest // 上游保留该参数但实际候选地址测试在启用流程中始终执行
	cfg := p.currentConfig()
	events := map[string]any{
		"systemNotification": cfg.WebhookSystemNotify,
		"replyNotification":  cfg.WebhookReplyNotify,
		"privateMessage":     cfg.WebhookPrivateMessage,
	}
	if cfg.APIKey == "" {
		p.saveWebhookStatus(ctx, map[string]any{"enabled": false, "configured": false, "error": "请先配置论坛 MP 专用 API Key"})
		pluginsdk.LogWarn("蜂巢论坛通知配置失败：未配置论坛 MP 专用 API Key")
		p.notifyWebhookConfigurationFailure(ctx, "请先配置论坛 MP 专用 API Key")
		return false
	}

	callbackURL := ""
	if cfg.WebhookEnabled {
		if !cfg.WebhookSystemNotify && !cfg.WebhookReplyNotify && !cfg.WebhookPrivateMessage {
			p.saveWebhookStatus(ctx, map[string]any{"enabled": false, "configured": false, "error": "至少选择一种论坛通知"})
			pluginsdk.LogWarn("蜂巢论坛通知配置失败：未选择通知类型")
			p.notifyWebhookConfigurationFailure(ctx, "至少选择一种论坛通知")
			return false
		}
		built, err := p.buildNotificationWebhookURL(ctx, cfg)
		if err != nil {
			p.saveWebhookStatus(ctx, map[string]any{"enabled": false, "configured": false, "error": err.Error()})
			pluginsdk.LogWarn("蜂巢论坛通知配置失败：" + err.Error())
			p.notifyWebhookConfigurationFailure(ctx, err.Error())
			return false
		}
		callbackURL = built
	}

	if !cfg.WebhookEnabled {
		// 关闭论坛通知不需要公开回调路由；仍按上游流程通知论坛关闭并清理本地登记。
		result, err := p.forumRequest(ctx, "PUT", pathNotificationWebhook, map[string]any{
			"enabled": false,
			"url":     "",
			"events":  events,
		})
		if err != nil {
			p.saveWebhookStatus(ctx, map[string]any{"enabled": false, "configured": false, "verified": false, "error": err.Error()})
			pluginsdk.LogWarn("关闭蜂巢论坛通知失败：" + err.Error())
			p.notifyWebhookConfigurationFailure(ctx, err.Error())
			return false
		}
		p.mu.Lock()
		p.webhookRegistered = false
		p.webhookRegistrationFingerprint = ""
		p.webhookVerifiedFingerprint = ""
		p.webhookFailureNotice = nil
		p.mu.Unlock()
		p.saveKV(ctx, kvWebhookRegistered, false)
		p.saveKV(ctx, kvWebhookRegistrationFingerprint, nil)
		p.saveKV(ctx, kvWebhookVerifiedFingerprint, nil)
		p.saveKV(ctx, kvWebhookFailureNotice, nil)
		configured := false
		if result != nil {
			configured = pyTruthy(result["configured"])
		}
		p.saveWebhookStatus(ctx, map[string]any{
			"enabled": false, "configured": configured, "verified": false,
			"tested": false, "testError": "", "events": events, "error": "",
		})
		pluginsdk.LogInfo("蜂巢论坛通知已关闭")
		return true
	}

	// 宿主缺口 #532：没有公开匿名回调路由时，不能把无法回连的地址注册到论坛。
	if !p.webhookPublicAvailable(ctx) {
		gapReason := "宿主缺少社区插件公开 Webhook 回调路由能力（宿主缺口 #532），论坛通知暂不可用"
		p.saveWebhookStatus(ctx, map[string]any{
			"enabled": false, "requestedEnabled": true, "configured": false, "verified": false,
			"tested": false, "testError": "", "events": events, "error": gapReason,
		})
		pluginsdk.LogWarn("蜂巢论坛通知未启用：宿主缺少公开回调路由（#532）", map[string]any{"callback_path": p.webhookCallbackPath(ctx)})
		p.notifyWebhookConfigurationFailure(ctx, gapReason)
		return false
	}

	p.mu.RLock()
	previousRegistered := p.webhookRegistered
	p.mu.RUnlock()
	currentFingerprint, fpErr := p.webhookRegistrationFingerprintValue()
	if fpErr != nil {
		p.saveWebhookStatus(ctx, map[string]any{
			"enabled": previousRegistered, "requestedEnabled": true, "configured": false, "verified": false,
			"tested": false, "testError": fpErr.Error(), "events": events, "error": fpErr.Error(),
		})
		pluginsdk.LogWarn("蜂巢论坛通知配置失败：" + fpErr.Error())
		p.notifyWebhookConfigurationFailure(ctx, fpErr.Error())
		return false
	}

	// 1. 绑定账号校验 + 候选地址一次性投递测试（论坛端不会在这一步保存或启用它）。
	identity, err := p.forumRequest(ctx, "GET", pathMe, nil)
	if err != nil {
		return p.webhookCandidateFailed(ctx, previousRegistered, events, err)
	}
	forumUserID := safePositiveInt(identity["userId"])
	if forumUserID <= 0 {
		if identityStatus, ok := identity["status"].(map[string]any); ok {
			if account, ok := identityStatus["account"].(map[string]any); ok {
				forumUserID = safePositiveInt(account["uid"])
			}
		}
	}
	if forumUserID <= 0 {
		return p.webhookCandidateFailed(ctx, previousRegistered, events, errors.New("论坛没有返回当前绑定账号"))
	}
	p.mu.Lock()
	p.webhookForumUserID = forumUserID
	p.mu.Unlock()
	p.saveKV(ctx, kvWebhookForumUserID, forumUserID)
	if _, err := p.forumRequest(ctx, "POST", pathNotificationWebhook, map[string]any{"url": callbackURL}); err != nil {
		return p.webhookCandidateFailed(ctx, previousRegistered, events, err)
	}

	result, err := p.forumRequest(ctx, "PUT", pathNotificationWebhook, map[string]any{
		"enabled": true,
		"url":     callbackURL,
		"events":  events,
	})
	if err != nil {
		nowISO := pythonISOFormat(p.nowUTC())
		p.saveWebhookStatus(ctx, map[string]any{
			"enabled": previousRegistered, "requestedEnabled": true, "configured": false, "verified": false,
			"tested": true, "testedAt": nowISO, "testError": "", "events": events,
			"error": "候选地址已连通，但论坛保存配置失败",
		})
		pluginsdk.LogWarn("蜂巢论坛通知候选地址已连通，但保存配置失败：" + err.Error())
		p.notifyWebhookConfigurationFailure(ctx, err.Error())
		return false
	}
	nowISO := pythonISOFormat(p.nowUTC())
	p.mu.Lock()
	p.webhookRegistered = true
	p.webhookRegistrationFingerprint = currentFingerprint
	p.webhookVerifiedFingerprint = currentFingerprint
	p.webhookFailureNotice = nil
	p.mu.Unlock()
	p.saveKV(ctx, kvWebhookRegistered, true)
	p.saveKV(ctx, kvWebhookRegistrationFingerprint, currentFingerprint)
	p.saveKV(ctx, kvWebhookVerifiedFingerprint, currentFingerprint)
	p.saveKV(ctx, kvWebhookFailureNotice, nil)
	configured := true
	if result != nil {
		configured = pyTruthy(result["configured"])
	}
	p.saveWebhookStatus(ctx, map[string]any{
		"enabled": true, "requestedEnabled": true, "configured": configured, "verified": true,
		"tested": true, "testedAt": nowISO, "testError": "", "events": events, "error": "",
	})
	pluginsdk.LogInfo("蜂巢论坛通知候选地址测试通过并已启用")
	return true
}

// webhookCandidateFailed 记录候选地址端到端测试失败状态。
func (p *Plugin) webhookCandidateFailed(ctx context.Context, previousRegistered bool, events map[string]any, err error) bool {
	p.saveWebhookStatus(ctx, map[string]any{
		"enabled": previousRegistered, "requestedEnabled": true, "configured": false, "verified": false,
		"tested": false, "testError": err.Error(), "events": events,
		"error": "候选地址端到端测试未通过，论坛未启用该地址",
	})
	pluginsdk.LogWarn("蜂巢论坛通知候选地址测试失败，论坛未启用该地址：" + err.Error())
	p.notifyWebhookConfigurationFailure(ctx, err.Error())
	return false
}

// webhookRequest 是一次论坛回调请求的校验输入。
type webhookRequest struct {
	Instance       string
	Token          string
	IdempotencyKey string
	Body           []byte
}

// webhookError 返回 FastAPI 风格的 {"detail": ...} 错误响应。
func webhookError(status int, detail string) (int, map[string]any) {
	return status, map[string]any{"detail": detail}
}

func webhookSuccess(message string) (int, map[string]any) {
	// 上游 MoviePilot schemas.Response 默认包含 data 字段（None → null），成功响应保持一致。
	return 200, map[string]any{"success": true, "message": message, "data": nil}
}

// parseWebhookPayload 校验上游 FengchaoWebhookPayload 的字段合同。
func parseWebhookPayload(raw []byte) (map[string]any, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return nil, false
	}
	// Pydantic 解析整个请求体：拒绝第一个 JSON 值之后的任何多余内容（第二个对象、尾随文本等）。
	// 只允许空白；解码到 EOF 才是合法结束。
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, false
	}
	event, ok := obj["event"].(string)
	if !ok {
		return nil, false
	}
	length := utf8.RuneCountInString(event)
	if length < 1 || length > 64 {
		return nil, false
	}
	for _, key := range []string{"notification", "message", "sender"} {
		v, exists := obj[key]
		if !exists || v == nil {
			continue
		}
		if _, ok := v.(map[string]any); !ok {
			return nil, false
		}
	}
	if v, exists := obj["recipient"]; exists {
		if v == nil {
			return nil, false
		}
		if _, ok := v.(map[string]any); !ok {
			return nil, false
		}
	} else {
		obj["recipient"] = map[string]any{}
	}
	return obj, true
}

// handleForumWebhook 对应上游 receive_forum_webhook（含 FastAPI 依赖校验、限流、幂等与通知投递）。
// 返回 HTTP 状态码与 JSON 响应体。能读取自定义请求头的插件入口是宿主透明代理路径
// /_proxy/fengchao_webhook（ServeProxyHTTP）；动作入口 /action/fengchao_webhook 只能从
// query 回退 token/idempotency，仅用于管理员排障。未来若通过公开路由暴露，宿主必须把原始请求
// （X-Fengchao-Webhook-Token、Idempotency-Key 头、instance 查询参数、原始请求体与方法）转发到
// 能读取请求头的 /_proxy/fengchao_webhook 入口，而不是动作入口。
func (p *Plugin) handleForumWebhook(ctx context.Context, req webhookRequest) (int, map[string]any) {
	// FastAPI 对 Query/Header 的 min_length/max_length 校验先于依赖与处理器执行。
	// Idempotency-Key 的 max_length=300 按字符（Unicode code point）计数。
	if len(req.Instance) != 36 || len(req.Token) != 64 || utf8.RuneCountInString(req.IdempotencyKey) > 300 {
		return webhookError(422, "Webhook 参数校验失败")
	}
	cfg := p.currentConfig()
	if !cfg.WebhookEnabled {
		return webhookError(503, "蜂巢论坛通知未启用")
	}
	expectedToken, err := p.webhookToken(cfg)
	if err != nil {
		return webhookError(503, "蜂巢论坛通知尚未完成配置")
	}
	if subtle.ConstantTimeCompare([]byte(req.Instance), []byte(p.instanceID())) != 1 ||
		subtle.ConstantTimeCompare([]byte(req.Token), []byte(expectedToken)) != 1 {
		return webhookError(401, "Webhook 鉴权失败")
	}
	payload, ok := parseWebhookPayload(req.Body)
	if !ok {
		return webhookError(422, "Webhook 请求体校验失败")
	}

	// 60 秒 120 次限流（与上游一致：固定窗口自首次请求开始计时）。
	now := p.timeNow()
	p.webhookLock.Lock()
	if now.Sub(p.webhookRateWindowStart) >= webhookRateLimitWindow {
		p.webhookRateWindowStart = now
		p.webhookRateCount = 0
	}
	if p.webhookRateCount >= webhookRateLimitCount {
		p.webhookLock.Unlock()
		return webhookError(429, "Webhook 请求过于频繁")
	}
	p.webhookRateCount++
	p.webhookLock.Unlock()

	recipient, _ := payload["recipient"].(map[string]any)
	recipientID := safePositiveInt(recipient["userId"])
	p.mu.RLock()
	expectedUserID := p.webhookForumUserID
	p.mu.RUnlock()
	if expectedUserID <= 0 || recipientID != expectedUserID {
		return webhookError(403, "Webhook 接收账号与论坛绑定不一致")
	}

	event, _ := payload["event"].(string)
	eventID, title, text, link, subscribed, supported := p.renderForumWebhook(ctx, payload, event)
	if !supported {
		return webhookError(422, "不支持的论坛通知类型")
	}
	if !subscribed {
		return webhookSuccess("该通知类型未订阅")
	}
	if eventID == "" {
		return webhookError(422, "论坛通知缺少事件 ID")
	}

	deliveryKey := sha256Hex(fmt.Sprintf("%s:%d:%s", event, recipientID, eventID))
	nowUnix := p.timeNow().Unix()
	p.webhookLock.Lock()
	recent := p.filterRecentDeliveries(p.webhookDeliveries, nowUnix)
	for _, item := range recent {
		if subtle.ConstantTimeCompare([]byte(pyStrOrEmpty(item["key"])), []byte(deliveryKey)) == 1 {
			p.webhookLock.Unlock()
			return webhookSuccess("通知已处理")
		}
	}
	if err := p.postMessage(ctx, title, text, forumNotificationCardImage, link, true); err != nil {
		p.webhookLock.Unlock()
		pluginsdk.LogError("蜂巢论坛通知投递失败", map[string]any{"event": event, "error": err.Error()})
		// 上游 post_message 未捕获异常由 FastAPI 返回 500；这里保持 500，论坛可按失败重试。
		return webhookError(http.StatusInternalServerError, "通知投递失败")
	}
	recent = append(recent, map[string]any{"key": deliveryKey, "at": float64(nowUnix)})
	if len(recent) > webhookMaxDeliveryRows {
		recent = recent[len(recent)-webhookMaxDeliveryRows:]
	}
	p.mu.Lock()
	p.webhookDeliveries = recent
	p.mu.Unlock()
	snapshot := make([]any, 0, len(recent))
	for _, item := range recent {
		snapshot = append(snapshot, cloneJSONMap(item))
	}
	// 上游在 _webhook_lock 内完成 save_data；这里同样持锁落盘，避免并发投递时旧快照后写。
	// saveKV 只读取 hostClient（短暂 p.mu.RLock），不会与 webhookLock 形成锁序反转。
	p.saveKV(ctx, kvWebhookDeliveries, snapshot)
	p.webhookLock.Unlock()

	pluginsdk.LogInfo(fmt.Sprintf("蜂巢论坛通知已提交到 MoviePilot 通知链，事件=%s，幂等键=%s", event, strconvFormatBool(strings.TrimSpace(req.IdempotencyKey) != "")))
	return webhookSuccess("通知已提交")
}

func strconvFormatBool(v bool) string {
	if v {
		return "True"
	}
	return "False"
}

// filterRecentDeliveries 对应上游 webhook_deliveries 的 7 天窗口过滤。
func (p *Plugin) filterRecentDeliveries(deliveries []map[string]any, nowUnix int64) []map[string]any {
	out := make([]map[string]any, 0, len(deliveries))
	for _, item := range deliveries {
		if item == nil {
			continue
		}
		at, ok := pyFloat(item["at"])
		if !ok {
			continue
		}
		if float64(nowUnix)-at <= webhookDeliveryRetention {
			out = append(out, item)
		}
	}
	return out
}

// renderForumWebhook 对应上游 _render_forum_webhook；返回事件 ID、标题、正文、跳转链接、是否订阅、事件是否受支持。
func (p *Plugin) renderForumWebhook(ctx context.Context, payload map[string]any, event string) (string, string, string, string, bool, bool) {
	cfg := p.currentConfig()
	recipient, _ := payload["recipient"].(map[string]any)
	recipientID := safePositiveInt(recipient["userId"])
	p.mu.RLock()
	expectedUserID := p.webhookForumUserID
	p.mu.RUnlock()
	if expectedUserID <= 0 || recipientID != expectedUserID {
		// 调用方已做过账号校验；这里保留上游 _render_forum_webhook 内的二次防御。
		return "", "", "", "", false, true
	}
	occurredNow := p.nowLocal()
	apiBase := p.apiBase()
	switch event {
	case "integration.webhook.test":
		notification, _ := payload["notification"].(map[string]any)
		eventID := cleanWebhookText(notification["id"], 128)
		occurredAt := formatWebhookTime(notification["createdAt"], p.loc, occurredNow)
		text := fmt.Sprintf("🔔 论坛通知接入成功\n\n当前 MoviePilot 公网地址与实例密钥均已通过端到端验证。\n\n🕒 验证时间：%s\n👉 点击卡片可前往蜂巢论坛", occurredAt)
		return eventID, "✅ 蜂巢论坛通知已连通", text, apiBase, true, true
	case "system.notification.created":
		if !cfg.WebhookSystemNotify {
			return "", "", "", "", false, true
		}
		notification, _ := payload["notification"].(map[string]any)
		eventID := cleanWebhookText(notification["id"], 128)
		title := cleanWebhookText(firstTruthy(notification["title"], "系统通知"), 120)
		content := cleanWebhookText(firstTruthy(notification["content"], "你收到一条新的论坛通知。"), 1800)
		occurredAt := formatWebhookTime(notification["createdAt"], p.loc, occurredNow)
		inboxURL := p.safeForumInboxURL(notification["inboxUrl"], "/notifications")
		text := fmt.Sprintf("📌 %s\n\n%s\n\n🕒 通知时间：%s\n👉 点击卡片查看通知详情", title, content, occurredAt)
		return eventID, "🔔 蜂巢论坛 · 系统通知", text, inboxURL, true, true
	case "reply.notification.created":
		if !cfg.WebhookReplyNotify {
			return "", "", "", "", false, true
		}
		notification, _ := payload["notification"].(map[string]any)
		eventID := cleanWebhookText(notification["id"], 128)
		titleRaw := firstTruthy(notification["title"], "你收到一条新回复")
		title := cleanWebhookText(titleRaw, 120)
		content := cleanWebhookText(firstTruthy(notification["content"], "论坛讨论有了新回复。"), 1800)
		occurredAt := formatWebhookTime(notification["createdAt"], p.loc, occurredNow)
		inboxURL := p.safeForumInboxURL(notification["inboxUrl"], "/notifications")
		text := fmt.Sprintf("📝 %s\n\n%s\n\n🕒 回复时间：%s\n👉 点击卡片查看完整讨论", title, content, occurredAt)
		return eventID, "💬 蜂巢论坛 · 新回复", text, inboxURL, true, true
	case "private.message.created":
		if !cfg.WebhookPrivateMessage {
			return "", "", "", "", false, true
		}
		message, _ := payload["message"].(map[string]any)
		sender, _ := payload["sender"].(map[string]any)
		eventID := cleanWebhookText(message["id"], 128)
		displayNameRaw := firstTruthy(sender["displayName"], firstTruthy(sender["username"], "论坛用户"))
		displayName := cleanWebhookText(displayNameRaw, 80)
		username := cleanWebhookText(sender["username"], 80)
		preview := cleanWebhookText(firstTruthy(message["preview"], firstTruthy(message["content"], "你收到一条新私信。")), 1200)
		occurredAt := formatWebhookTime(message["createdAt"], p.loc, occurredNow)
		inboxURL := p.safeForumInboxURL(message["inboxUrl"], "/inbox")
		senderLine := "👤 发件人：" + displayName
		if username != "" {
			senderLine += "（@" + username + "）"
		}
		text := fmt.Sprintf("%s\n\n💭 %s\n\n🕒 发送时间：%s\n👉 点击卡片打开私信会话", senderLine, preview, occurredAt)
		return eventID, "✉️ 蜂巢论坛 · 新私信", text, inboxURL, true, true
	default:
		return "", "", "", "", false, false
	}
}

// firstTruthy 对应上游 `a or b` 的取值语义。
func firstTruthy(values ...any) any {
	for _, v := range values {
		if pyTruthy(v) {
			return v
		}
	}
	return nil
}

// webhookProxyResponse 将 handleForumWebhook 的结果写入 HTTP 响应（供宿主代理与测试使用）。
func (p *Plugin) writeWebhookResponse(w http.ResponseWriter, status int, payload map[string]any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
