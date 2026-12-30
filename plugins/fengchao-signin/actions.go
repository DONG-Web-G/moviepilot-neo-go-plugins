package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// HandleAction 处理宿主 /api/v1/plugin/{id}/action/* 动作：
// 保留上游 get_api() 的测试、签到、同步、状态与 webhook 端点语义，并补充 UI 所需的 state/config。
func (p *Plugin) HandleAction(ctx context.Context, req *pluginsdk.ActionRequest) *pluginsdk.ActionResponse {
	if req == nil {
		return pluginsdk.Fail("无效请求")
	}
	action := req.Action
	switch action {
	case "/state":
		if req.Method != http.MethodGet {
			return pluginsdk.Fail("/state 仅支持 GET 请求")
		}
		return pluginsdk.OK(p.buildStatePayload())
	case "/config":
		switch req.Method {
		case http.MethodGet:
			return pluginsdk.OK(p.currentConfig().ToMap())
		case http.MethodPost, http.MethodPut:
			var body map[string]any
			if err := req.DecodeJSON(&body); err != nil || body == nil {
				return pluginsdk.Fail("配置格式错误")
			}
			final, err := p.saveConfigFromBody(ctx, body)
			if err != nil {
				return pluginsdk.Fail("保存配置失败: " + err.Error())
			}
			return pluginsdk.OK(final.ToMap(), "配置已保存并生效")
		default:
			return pluginsdk.Fail("/config 仅支持 GET/POST/PUT 请求")
		}
	case "/fengchao_test":
		if req.Method != http.MethodGet {
			return pluginsdk.Fail("/fengchao_test 仅支持 GET 请求")
		}
		data, err := p.apiTest(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(data)
	case "/fengchao_checkin":
		if req.Method != http.MethodPost {
			return pluginsdk.Fail("/fengchao_checkin 仅支持 POST 请求")
		}
		ok, skipped := p.runSigninOutcome(ctx, "手动执行", false)
		data := map[string]any{"history": p.historySnapshot(), "skipped": skipped}
		if skipped {
			return pluginsdk.Fail("已有签到任务正在执行，请稍后再试", data)
		}
		if !ok {
			return pluginsdk.Fail("签到失败", data)
		}
		return pluginsdk.OK(data)
	case "/fengchao_sync":
		if req.Method != http.MethodPost {
			return pluginsdk.Fail("/fengchao_sync 仅支持 POST 请求")
		}
		data, err := p.apiSync(ctx)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		return pluginsdk.OK(data)
	case "/fengchao_status":
		if req.Method != http.MethodGet {
			return pluginsdk.Fail("/fengchao_status 仅支持 GET 请求")
		}
		return pluginsdk.OK(p.statusPayload())
	case "/fengchao_webhook":
		if req.Method != http.MethodPost {
			return pluginsdk.Fail("/fengchao_webhook 仅支持 POST 请求")
		}
		webhookReq := webhookRequest{
			Instance:       req.Query["instance"],
			Token:          firstNonEmpty(req.Query["token"], req.Query["X-Fengchao-Webhook-Token"], req.Query["x-fengchao-webhook-token"]),
			IdempotencyKey: firstNonEmpty(req.Query["idempotency_key"], req.Query["Idempotency-Key"]),
			Body:           req.Body,
		}
		status, payload := p.handleForumWebhook(ctx, webhookReq)
		return pluginsdk.JSON(status, payload)
	case "/" + jobSigninCron:
		if req.Method != http.MethodPost {
			return pluginsdk.Fail("/" + jobSigninCron + " 仅支持 POST 请求")
		}
		// 管理员手动触发：绕过 OnCron 的“当前分钟是否命中 APScheduler 规则”到期检查。
		outcome, err := p.triggerCronManually(ctx, jobSigninCron)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		if !outcome.Scheduled {
			return pluginsdk.Fail("未安排签到任务：" + cronOutcomeReason(outcome))
		}
		return pluginsdk.OK(nil, "已安排签到任务")
	case "/" + jobInfoCron:
		if req.Method != http.MethodPost {
			return pluginsdk.Fail("/" + jobInfoCron + " 仅支持 POST 请求")
		}
		// 管理员手动触发：绕过 OnCron 的“当前分钟是否命中 APScheduler 规则”到期检查。
		outcome, err := p.triggerCronManually(ctx, jobInfoCron)
		if err != nil {
			return pluginsdk.Fail(err.Error())
		}
		if !outcome.Scheduled {
			return pluginsdk.Fail("未安排 PT 人生同步任务：" + cronOutcomeReason(outcome))
		}
		return pluginsdk.OK(nil, "已安排 PT 人生同步任务")
	default:
		return pluginsdk.Fail("未知操作: " + action)
	}
}

func cronOutcomeReason(outcome cronTriggerOutcome) string {
	if strings.TrimSpace(outcome.Reason) != "" {
		return outcome.Reason
	}
	return "未安排"
}

// ServeProxyHTTP 处理宿主 http_proxy 透传的 iframe / 管理调用（路径已剥离 /_proxy 前缀）。
// iframe Bridge fetch 只能访问本插件的 /api/v1/plugin/proxy/{id}/* 命名空间。
func (p *Plugin) ServeProxyHTTP(w http.ResponseWriter, r *http.Request) {
	clean := "/" + strings.TrimLeft(strings.TrimSpace(r.URL.Path), "/")
	switch {
	case clean == "/state" && r.Method == http.MethodGet:
		writeProxyOK(w, p.buildStatePayload(), "ok")
	case clean == "/config" && r.Method == http.MethodGet:
		writeProxyOK(w, p.currentConfig().ToMap(), "ok")
	case clean == "/config" && (r.Method == http.MethodPost || r.Method == http.MethodPut):
		var body map[string]any
		if err := decodeProxyBody(r, &body); err != nil {
			writeProxyErr(w, http.StatusBadRequest, err.Error())
			return
		}
		final, err := p.saveConfigFromBody(r.Context(), body)
		if err != nil {
			writeProxyErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeProxyOK(w, final.ToMap(), "配置已保存并生效")
	case clean == "/fengchao_test" && r.Method == http.MethodGet:
		data, err := p.apiTest(r.Context())
		if err != nil {
			writeProxyJSON(w, http.StatusOK, map[string]any{"success": false, "message": err.Error()})
			return
		}
		writeProxyOK(w, data, "ok")
	case clean == "/fengchao_checkin" && r.Method == http.MethodPost:
		ok, skipped := p.runSigninOutcome(r.Context(), "手动执行", false)
		data := map[string]any{"history": p.historySnapshot(), "skipped": skipped}
		if skipped {
			writeProxyJSON(w, http.StatusOK, map[string]any{"success": false, "message": "已有签到任务正在执行，请稍后再试", "data": data})
			return
		}
		if !ok {
			writeProxyJSON(w, http.StatusOK, map[string]any{"success": false, "message": "签到失败", "data": data})
			return
		}
		writeProxyOK(w, data, "ok")
	case clean == "/fengchao_sync" && r.Method == http.MethodPost:
		data, err := p.apiSync(r.Context())
		if err != nil {
			writeProxyJSON(w, http.StatusOK, map[string]any{"success": false, "message": err.Error()})
			return
		}
		writeProxyOK(w, data, "ok")
	case clean == "/fengchao_status" && r.Method == http.MethodGet:
		writeProxyOK(w, p.statusPayload(), "ok")
	case clean == "/fengchao_webhook":
		if r.Method != http.MethodPost {
			p.writeWebhookResponse(w, http.StatusMethodNotAllowed, map[string]any{"detail": "Method Not Allowed"})
			return
		}
		body, err := readLimitedBody(r, 4<<20)
		if err != nil {
			p.writeWebhookResponse(w, http.StatusRequestEntityTooLarge, map[string]any{"detail": err.Error()})
			return
		}
		webhookReq := webhookRequest{
			Instance:       r.URL.Query().Get("instance"),
			Token:          r.Header.Get("X-Fengchao-Webhook-Token"),
			IdempotencyKey: r.Header.Get("Idempotency-Key"),
			Body:           body,
		}
		status, payload := p.handleForumWebhook(r.Context(), webhookReq)
		p.writeWebhookResponse(w, status, payload)
	default:
		writeProxyErr(w, http.StatusNotFound, "未知路径")
	}
}

// buildStatePayload 返回 iframe 初始渲染所需数据：当前配置、上游 get_form 组件树、上游 get_page 组件树。
func (p *Plugin) buildStatePayload() map[string]any {
	return map[string]any{
		"config":      p.currentConfig().ToMap(),
		"form":        buildFormTree(p.apiBase(), formLogoURL),
		"page":        p.buildPageTree(),
		"version":     pluginVersion,
		"generatedAt": pythonISOFormat(p.nowUTC()),
	}
}

// saveConfigFromBody 合并并保存配置（对应 V3 保存后重新执行 init_plugin 的语义）。
func (p *Plugin) saveConfigFromBody(ctx context.Context, body map[string]any) (Config, error) {
	p.configMu.Lock()
	defer p.configMu.Unlock()
	current := p.currentConfig()
	merged := mergeConfigMap(current.ToMap(), body)
	cfg, warnings := parseConfigMap(merged)
	for _, warning := range warnings {
		pluginsdk.LogWarn("FengchaoSignin 配置项无效，已回退默认值", map[string]any{"warning": warning})
	}
	final, err := p.activateConfig(ctx, cfg, true, true)
	if err != nil {
		return final, err
	}
	pluginsdk.LogInfo("FengchaoSignin 配置已保存", map[string]any{
		"enabled": final.Enabled, "notify": final.Notify, "cron": final.Cron,
		"timed_update_enabled": final.TimedUpdateEnabled, "timed_update_cron": final.TimedUpdateCron,
		"mp_push_enabled": final.MPPushEnabled, "use_proxy": final.UseProxy,
		"retry_count": final.RetryCount, "history_days": final.HistoryDays,
		"configured": final.APIKey != "", "webhook_enabled": final.WebhookEnabled,
		"only_once": final.OnlyOnce, "update_info_now": final.UpdateInfoNow,
		"force_refresh": final.ForceRefresh, "webhook_test_now": final.WebhookTestNow,
	})
	return final, nil
}

// apiTest 对应上游 api_test（GET /fengchao_test）。
func (p *Plugin) apiTest(ctx context.Context) (map[string]any, error) {
	identity, err := p.forumRequest(ctx, "GET", pathMe, nil)
	if err != nil {
		return nil, err
	}
	status := identity
	if statusMap, ok := identity["status"].(map[string]any); ok {
		status = statusMap
	}
	p.notifyStatusTransition(ctx, status)
	return map[string]any{"connected": true, "status": status}, nil
}

// apiSync 对应上游 api_sync（POST /fengchao_sync）：手动同步不发送结果通知。
// “后台要求同步”触发的第二次状态读取失败只告警（见 syncIfRequested，与上游 try 块一致），
// 只有首次状态读取失败才使本次手动同步失败。
func (p *Plugin) apiSync(ctx context.Context) (map[string]any, error) {
	started := time.Now()
	pluginsdk.LogInfo("[蜂巢 PT 人生] 开始 | 触发=手动执行")
	result, err := p.pushStatsWithRetries(ctx, 0, "")
	if err == nil {
		status, statusErr := p.forumRequest(ctx, "GET", pathStatus, nil)
		if statusErr != nil {
			err = statusErr
		} else {
			status = p.syncIfRequested(ctx, status)
			p.notifyStatusTransition(ctx, status)
		}
	}
	if err != nil {
		pluginsdk.LogError(fmt.Sprintf("[蜂巢 PT 人生] 失败 | 触发=手动执行 | 耗时=%s 秒 | 通知=未触发（手动操作） | 原因=%s",
			formatFloatSeconds(time.Since(started).Seconds()), pyStr(err)))
		return nil, err
	}
	pluginsdk.LogInfo(fmt.Sprintf("[蜂巢 PT 人生] 成功 | 触发=手动执行 | 站点=%d | 耗时=%s 秒 | 通知=未触发（手动操作）",
		snapshotSiteCount(result), formatFloatSeconds(time.Since(started).Seconds())))
	return result, nil
}

// statusPayload 对应上游 api_status（GET /fengchao_status）。
func (p *Plugin) statusPayload() map[string]any {
	lastSync := p.lastPushResultSnapshot()
	if lastSync == nil {
		lastSync = map[string]any{}
	}
	status := p.cachedStatus()
	statusCopy := cloneJSONMap(status)
	if statusCopy == nil {
		statusCopy = map[string]any{}
	}
	webhook := p.webhookStatusSnapshot()
	if webhook == nil {
		webhook = map[string]any{}
	}
	return map[string]any{
		"lastSync": lastSync,
		"history":  p.historySnapshot(),
		"status":   statusCopy,
		"webhook":  webhook,
	}
}

func (p *Plugin) webhookStatusSnapshot() map[string]any {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.webhookStatus == nil {
		return nil
	}
	return cloneJSONMap(p.webhookStatus)
}

// historySnapshot 返回签到历史深拷贝（空时返回非 nil 空切片）。
func (p *Plugin) historySnapshot() []any {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]any, 0, len(p.history))
	for _, item := range p.history {
		out = append(out, cloneJSONMap(item))
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// ==================== Proxy / Action JSON 辅助 ====================

func writeProxyJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeProxyOK(w http.ResponseWriter, data any, msg string) {
	writeProxyJSON(w, http.StatusOK, map[string]any{"success": true, "message": msg, "data": data})
}

func writeProxyErr(w http.ResponseWriter, status int, msg string) {
	writeProxyJSON(w, status, map[string]any{"success": false, "message": msg})
}

func decodeProxyBody(r *http.Request, dst any) error {
	if r == nil || r.Body == nil {
		return errors.New("请求体为空")
	}
	defer r.Body.Close()
	raw, err := readLimitedBody(r, 4<<20)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return errors.New("请求体为空")
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		return errors.New("请求体不是合法 JSON")
	}
	if m, ok := dst.(*map[string]any); ok && (m == nil || *m == nil) {
		return errors.New("请求体不能为空")
	}
	return nil
}

func readLimitedBody(r *http.Request, maxBytes int64) ([]byte, error) {
	if r == nil || r.Body == nil {
		return nil, nil
	}
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return nil, errors.New("读取请求体失败")
	}
	if int64(len(raw)) > maxBytes {
		return nil, errors.New("请求体过大")
	}
	return raw, nil
}
