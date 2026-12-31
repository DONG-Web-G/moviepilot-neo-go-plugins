package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	chromeUA           = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	chromeSecChUA      = `"Chromium";v="131", "Not(A:Brand";v="24", "Google Chrome";v="131"`
	fetchTimeoutSecond = 20
)

var alreadyCheckedInHints = []string{"今日已签到", "已经签到", "已签到", "今日已签到过", "already checked"}

// signinErrorKind 是栖影 API 失败分类。
type signinErrorKind string

const (
	errKindSessionExpired  signinErrorKind = "session_expired"
	errKindBrowserRequired signinErrorKind = "browser_required"
	errKindSessionVerify   signinErrorKind = "session_verify_required"
	errKindCloudflare      signinErrorKind = "cf_blocked"
	errKindRateLimited     signinErrorKind = "rate_limited"
	errKindNetwork         signinErrorKind = "network_error"
	errKindPermission      signinErrorKind = "permission_denied"
	errKindPolicyBlocked   signinErrorKind = "policy_blocked"
	errKindCheckinFailed   signinErrorKind = "checkin_failed"
	errKindAccountFailed   signinErrorKind = "account_failed"
	errKindBadResponse     signinErrorKind = "bad_response"
	errKindNotConfigured   signinErrorKind = "not_configured"
)

// apiError 是携带分类的栖影接口错误。
type apiError struct {
	Kind   signinErrorKind
	Msg    string
	Status int
}

func (e *apiError) Error() string { return e.Msg }

func newAPIError(kind signinErrorKind, status int, msg string) *apiError {
	return &apiError{Kind: kind, Msg: msg, Status: status}
}

// isRetryable 决定失败后是否进入重试队列：网络抖动、限流、5xx 与 Cloudflare
// 瞬时质询可有限重试；会话失效、环境验证、权限/策略拒绝等需用户干预的错误不盲目重试。
func (e *apiError) isRetryable() bool {
	switch e.Kind {
	case errKindNetwork, errKindRateLimited, errKindCloudflare:
		// 上游插件对包括 cf_blocked 在内的签到异常按 retry_count 有限重试；
		// Cloudflare 质询/出口波动具有瞬时性，且重试队列有次数上限。
		return true
	case errKindBadResponse:
		return e.Status >= 500
	default:
		return false
	}
}

// checkinResult 是一次签到接口调用的结果。
type checkinResult struct {
	Success     bool   `json:"success"`
	Already     bool   `json:"already_checked_in"`
	Status      string `json:"status"`
	Message     string `json:"message"`
	Reward      int    `json:"reward"`
	PointsAfter *int   `json:"points_after,omitempty"`
	Outcome     string `json:"outcome,omitempty"`
	Mode        string `json:"mode"`
}

func modeLabel(mode string) string {
	if mode == "gambler" {
		return "赌狗签到"
	}
	return "普通签到"
}

func htmlBlockedError(status int, action string) *apiError {
	action = strings.TrimSpace(action)
	if action == "" {
		action = "请求"
	}
	return newAPIError(errKindCloudflare, status, action+"返回了网页校验页（可能被 Cloudflare 拦截）：请检查宿主全局代理设置，或开启「使用宿主系统代理」")
}

func isHTMLBody(body string) bool {
	low := strings.ToLower(body)
	return strings.Contains(low, "<!doctype html") || strings.Contains(low, "<html") ||
		strings.Contains(low, "attention required") || strings.Contains(low, "just a moment")
}

// isCloudflareChallenge 对齐上游 browser_session.detect_cf_challenge：区分真正的
// Cloudflare 挑战 HTML 与包含 BROWSER_REQUIRED / cloudflare 字样的业务 JSON。
func isCloudflareChallenge(status int, contentType, text string) bool {
	lower := strings.ToLower(text)
	for _, marker := range []string{"just a moment", "attention required", "checking your browser", "cf-challenge-running", "cf-chl", "cf_chl_"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	if strings.Contains(lower, "cf-turnstile") || strings.Contains(lower, "challenges.cloudflare.com") {
		if status == 403 || status == 503 || strings.Contains(firstRunes(lower, 400), "<html") {
			return true
		}
	}
	if (status == 403 || status == 503) && strings.Contains(strings.ToLower(contentType), "text/html") && strings.Contains(firstRunes(text, 200), "<") {
		return true
	}
	return status == 503 && strings.Contains(lower, "cloudflare")
}

func firstRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func looksAlreadyCheckedIn(body string) bool {
	low := strings.ToLower(body)
	for _, hint := range alreadyCheckedInHints {
		if strings.Contains(low, strings.ToLower(hint)) {
			return true
		}
	}
	return false
}

// buildFetchHeaders 构造站点要求的类浏览器请求头（站点会校验 sec-ch-ua / sec-fetch-*，缺失返回 BROWSER_REQUIRED）。
func buildFetchHeaders(server, cookie string) map[string]string {
	base := strings.TrimRight(server, "/")
	origin := base
	if u, err := url.Parse(base); err == nil && u.Scheme != "" && u.Host != "" {
		origin = u.Scheme + "://" + u.Host
	}
	h := map[string]string{
		"User-Agent":         chromeUA,
		"Accept":             "*/*",
		"Accept-Language":    "zh-CN,zh;q=0.9,en;q=0.8",
		"Referer":            base + "/",
		"Origin":             origin,
		"sec-ch-ua":          chromeSecChUA,
		"sec-ch-ua-mobile":   "?0",
		"sec-ch-ua-platform": `"Windows"`,
		"sec-fetch-dest":     "empty",
		"sec-fetch-mode":     "cors",
		"sec-fetch-site":     "same-origin",
		"cache-control":      "no-cache",
		"pragma":             "no-cache",
	}
	if c := strings.TrimSpace(cookie); c != "" {
		h["Cookie"] = c
	}
	return h
}

// netRequest 通过宿主 net/fetch 代发栖影接口请求（可选走宿主全局代理）。
func (p *Plugin) netRequest(ctx context.Context, cfg Config, method, path, body string) (int, string, *apiError) {
	status, _, respBody, aerr := p.netRequestMeta(ctx, cfg, method, path, body)
	return status, respBody, aerr
}

func (p *Plugin) netRequestMeta(ctx context.Context, cfg Config, method, path, body string) (int, string, string, *apiError) {
	status, contentType, respBody, _, aerr := p.netRequestFull(ctx, cfg, method, path, body)
	return status, contentType, respBody, aerr
}

func (p *Plugin) netRequestFull(ctx context.Context, cfg Config, method, path, body string) (int, string, string, string, *apiError) {
	p.mu.RLock()
	host := p.host
	p.mu.RUnlock()
	if host == nil {
		return 0, "", "", "", newAPIError(errKindNetwork, 0, "宿主能力不可用：无法发起网络请求")
	}
	server, err := normalizeServer(cfg.Server)
	if err != nil {
		return 0, "", "", "", newAPIError(errKindNetwork, 0, err.Error())
	}
	headers := buildFetchHeaders(server, p.cookieHeaderWithSession(cfg))
	if body != "" {
		headers["Content-Type"] = "application/json"
	}
	req := pluginsdk.NetFetchRequest{
		Method:         method,
		URL:            server + path,
		Headers:        headers,
		Body:           body,
		UseProxy:       cfg.UseProxy,
		TimeoutSeconds: fetchTimeoutSecond,
	}
	// #614（PR #630）：opt-in 获取清洗后的 Set-Cookie 独立切片（net.fetch.cookies.v1），用于会话 Cookie 自动轮换。
	req.IncludeResponseCookies = true
	// 最新宿主原生支持请求级关闭重定向（net.fetch.no_redirect.v1），固定下发以匹配上游 follow_redirects=False。
	follow := false
	req.FollowRedirects = &follow
	resp, ferr := host.NetFetch(ctx, req)
	if ferr != nil {
		kind := errKindNetwork
		msg := "请求栖影失败: " + redactSensitiveText(ferr.Error(), cfg.Cookie)
		// hostPolicyBlockedError 同时满足 ErrForbidden 与 ErrPolicyBlocked，
		// 必须先判断策略拒绝，否则会被权限分支吞掉并错误提示去授权。
		// 权限/策略拒绝不是网络抖动，不能进入重试队列，也不应提示代理。
		addProxyHint := false
		switch {
		case errors.Is(ferr, pluginsdk.ErrPolicyBlocked):
			kind = errKindPolicyBlocked
			msg = "宿主安全策略拒绝栖影请求，请检查站点地址与 SSRF/代理策略"
		case errors.Is(ferr, pluginsdk.ErrForbidden):
			kind = errKindPermission
			msg = "宿主拒绝 net:fetch，请在插件授权中授予 net:fetch 后重试"
		case errors.Is(ferr, pluginsdk.ErrRateLimited):
			kind = errKindRateLimited
			if wait := pluginsdk.RateLimitRetryAfter(ferr); wait > 0 {
				msg = fmt.Sprintf("宿主站点限流，请 %d 秒后重试", int(math.Ceil(wait.Seconds())))
			} else {
				msg = "宿主站点限流，请稍后重试"
			}
		case errors.Is(ferr, pluginsdk.ErrUnsupportedCapability):
			// 宿主桥返回 NetFetch 能力不支持（404/405/501）：属宿主能力缺失而非网络抖动，不盲目重试也不提示开代理。
			kind = errKindPolicyBlocked
			msg = "当前宿主版本不支持 NetFetch 外网代发能力，请升级宿主版本"
		case strings.Contains(ferr.Error(), "外网代发网关未配置") || pluginsdk.IsHostStatus(ferr, 503):
			// 宿主 /host/v1/net/fetch 仅在 m.caps.NetFetch == nil 时返回外层 HTTP 503「外网代发网关未配置」；
			// 目标站真实 503 以 HTTP 200 + NetFetchResponse.StatusCode=503 返回，不会走此外层错误分支。
			kind = errKindPolicyBlocked
			msg = "宿主外网代发网关未配置（NetFetch 桥不可用），请检查宿主网络能力装配"
		default:
			addProxyHint = !cfg.UseProxy
		}
		if addProxyHint {
			msg += "（宿主直连栖影可能超时或被 Cloudflare 拦截，建议开启「使用宿主系统代理」）"
		}
		return 0, "", "", "", newAPIError(kind, 0, msg)
	}
	if resp == nil {
		return 0, "", "", "", newAPIError(errKindNetwork, 0, "请求栖影失败: 宿主返回空响应")
	}
	// 与上游 _request_once 一致：无论业务状态码成功或失败，均先吸收响应 Set-Cookie 再处理业务。
	p.absorbSessionCookies(cfg, resp.SetCookies)
	contentType := strings.TrimSpace(resp.ContentType)
	if contentType == "" {
		for k, v := range resp.Headers {
			if strings.EqualFold(k, "Content-Type") {
				contentType = strings.TrimSpace(v)
				break
			}
		}
	}
	return resp.StatusCode, contentType, resp.Body, strings.TrimSpace(resp.Location), nil
}

// classifyHTTPError 把非预期 HTTP 响应映射为带中文说明的 apiError。
func classifyHTTPError(status int, body, action, cookie string) *apiError {
	return classifyHTTPErrorForKind(status, "", body, action, cookie, errKindBadResponse)
}

func classifyHTTPErrorForKind(status int, contentType, body, action, cookie string, fallbackKind signinErrorKind, location ...string) *apiError {
	// 上游先判 Cloudflare 挑战再判 401/403/429，避免 401/429 挑战页被误判为会话失效或业务限流。
	if isCloudflareChallenge(status, contentType, body) {
		return newAPIError(errKindCloudflare, status, "栖影返回 Cloudflare 网页校验页（安全验证），请稍后重试或检查宿主全局代理")
	}
	trimmed := strings.TrimSpace(body)
	if status == 401 {
		return newAPIError(errKindSessionExpired, status, "栖影登录会话已失效，请重新登录站点后复制最新 Cookie 到插件配置")
	}
	if status == 429 {
		return newAPIError(errKindRateLimited, status, "栖影请求过于频繁（429 限流），请稍后再试")
	}
	if status == 403 {
		upperBody := strings.ToUpper(body)
		switch {
		case strings.Contains(upperBody, "BROWSER_REQUIRED"):
			return newAPIError(errKindBrowserRequired, status, "栖影接口要求浏览器环境（BROWSER_REQUIRED）：请确认插件已通过宿主访问，或到站点个人中心 OPENAPI 授权页面查看接入方式")
		case strings.Contains(upperBody, "SESSION_VERIFY_REQUIRED"):
			return newAPIError(errKindSessionVerify, status, "栖影要求重新验证当前网络环境（SESSION_VERIFY_REQUIRED）：请在与宿主相同出口下用浏览器打开 https://hdhaven.com/verify-session 完成验证后，重新复制 Cookie 到配置")
		case isHTMLBody(body):
			return newAPIError(errKindCloudflare, status, "请求被 Cloudflare 安全校验拦截：请检查宿主全局代理设置，或在插件配置中开启「使用宿主系统代理」")
		}
	}
	if status >= 500 {
		return newAPIError(errKindBadResponse, status, fmt.Sprintf("栖影服务异常（HTTP %d），请稍后重试", status))
	}
	if status >= 300 && status < 400 {
		// #614 修复后禁跟随 3xx 由独立字段 resp.Location 返回清洗后的目标（已剥离 userinfo）；
		// 展示前再去掉 query/fragment 防止 token/passkey 泄露到日志或通知。
		loc := ""
		if len(location) > 0 {
			loc = safeRedirectLocationForLog(location[0], cookie)
		}
		if loc != "" {
			return newAPIError(fallbackKind, status, fmt.Sprintf(
				"%s遇到重定向（HTTP %d），跳转目标 Location：%s；请检查站点地址是否需补全 https:// 或正确子域名（当前常见为 www / 主站跳转），若为登录跳转请检查 Cookie 是否失效",
				action, status, loc))
		}
		return newAPIError(fallbackKind, status, fmt.Sprintf(
			"%s遇到重定向（HTTP %d），本次响应未携带 Location；请检查站点地址是否需补全 https:// 或正确子域名（当前常见为 www / 主站跳转），或稍后重试",
			action, status))
	}
	kind := fallbackKind
	// 尝试从 JSON 中取 message
	if msg := redactSensitiveText(jsonMessage(body), cookie); msg != "" {
		return newAPIError(kind, status, fmt.Sprintf("%s失败：%s", action, msg))
	}
	if trimmed == "" {
		return newAPIError(kind, status, fmt.Sprintf("%s失败（HTTP %d）", action, status))
	}
	return newAPIError(kind, status, fmt.Sprintf("%s失败（HTTP %d）：%s", action, status, shortBodyText(redactSensitiveText(trimmed, cookie), 120)))
}

var sensitiveAssignmentRE = regexp.MustCompile(`(?i)(authorization|cookie|token|secret|password|api[_-]?key)\s*([:=])\s*[^\s,;&]+`)

// redactSensitiveText 防止站点错误正文中的 Cookie/token 被写入历史、KV、通知或 UI。
func redactSensitiveText(raw, cookie string) string {
	out := raw
	if c := strings.TrimSpace(cookie); c != "" {
		out = strings.ReplaceAll(out, c, "[REDACTED]")
		for _, pair := range strings.Split(c, ";") {
			pair = strings.TrimSpace(pair)
			if i := strings.IndexByte(pair, '='); i > 0 {
				out = strings.ReplaceAll(out, pair[i+1:], "[REDACTED]")
			}
		}
	}
	return sensitiveAssignmentRE.ReplaceAllString(out, `${1}${2}[REDACTED]`)
}

func shortBodyText(s string, maxRunes int) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	rs := []rune(clean)
	if maxRunes > 0 && len(rs) > maxRunes {
		return string(rs[:maxRunes]) + "…"
	}
	return clean
}

func jsonMessage(body string) string {
	var obj map[string]any
	if err := json.Unmarshal([]byte(body), &obj); err != nil {
		return ""
	}
	for _, k := range []string{"message", "msg", "error"} {
		if v, ok := obj[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func mapMessage(m map[string]any) string {
	if m == nil {
		return ""
	}
	for _, k := range []string{"message", "msg", "error"} {
		if v := anyToString(m[k]); v != "" {
			return v
		}
	}
	return ""
}

func anyToInt(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n {
			return 0, false
		}
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i), true
		}
	case string:
		s := strings.TrimSpace(n)
		if i, err := strconv.Atoi(s); err == nil {
			return i, true
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			if math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f {
				return 0, false
			}
			return int(f), true
		}
	}
	return 0, false
}

func anyToString(v any) string {
	switch s := v.(type) {
	case string:
		return strings.TrimSpace(s)
	case float64:
		if s == float64(int64(s)) {
			return strconv.FormatInt(int64(s), 10)
		}
		return strconv.FormatFloat(s, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(s)
	case json.Number:
		return s.String()
	case nil:
		return ""
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

func anyToBool(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case string:
		switch strings.ToLower(strings.TrimSpace(b)) {
		case "1", "true", "yes", "on":
			return true
		}
	case float64:
		return b != 0
	}
	return false
}

func safeAvatarURL(raw, server string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return ""
	}
	base, err := normalizeServer(server)
	if err == nil {
		bu, _ := url.Parse(base)
		if bu != nil && strings.EqualFold(u.Host, bu.Host) {
			return u.String()
		}
	}
	return ""
}

// getAccount 查询栖影账号信息（GET /api/auth/me）。
func (p *Plugin) getAccount(ctx context.Context, cfg Config) (AccountInfo, *apiError) {
	status, contentType, body, location, aerr := p.netRequestFull(ctx, cfg, "GET", "/api/auth/me", "")
	if aerr != nil {
		return AccountInfo{}, aerr
	}
	if isCloudflareChallenge(status, contentType, body) || (status == 200 && isHTMLBody(body)) {
		return AccountInfo{}, htmlBlockedError(status, "获取账号信息")
	}
	if status != 200 {
		return AccountInfo{}, classifyHTTPErrorForKind(status, contentType, body, "获取账号信息", cfg.Cookie, errKindAccountFailed, location)
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(body), &root); err != nil {
		return AccountInfo{}, newAPIError(errKindBadResponse, status, "栖影账号接口返回非 JSON 响应")
	}
	if root == nil {
		return AccountInfo{}, newAPIError(errKindBadResponse, status, "栖影账号接口返回空 JSON 响应")
	}
	if sv, ok := root["success"]; ok && !anyToBool(sv) {
		msg := firstNonEmpty(redactSensitiveText(mapMessage(root), cfg.Cookie), "获取账号信息失败")
		return AccountInfo{}, newAPIError(errKindAccountFailed, status, "获取账号信息失败："+msg)
	}
	payload := root
	if inner, ok := root["data"].(map[string]any); ok {
		if sv, exists := inner["success"]; exists && !anyToBool(sv) {
			msg := firstNonEmpty(redactSensitiveText(mapMessage(inner), cfg.Cookie), redactSensitiveText(mapMessage(root), cfg.Cookie), "获取账号信息失败")
			return AccountInfo{}, newAPIError(errKindAccountFailed, status, "获取账号信息失败："+msg)
		}
		payload = inner
	}
	if payload["nickname"] == nil && payload["username"] == nil && payload["email"] == nil &&
		payload["points"] == nil && payload["user_number"] == nil {
		return AccountInfo{}, newAPIError(errKindBadResponse, status, "栖影账号接口返回缺少账号字段")
	}
	acc := AccountInfo{
		Configured: true,
	}
	acc.Name = firstNonEmpty(anyToString(payload["nickname"]), anyToString(payload["username"]), anyToString(payload["email"]))
	acc.Username = anyToString(payload["username"])
	acc.Email = anyToString(payload["email"])
	acc.Avatar = safeAvatarURL(anyToString(payload["avatar_url"]), cfg.Server)
	acc.Points, _ = apiIntValue(payload["points"])
	acc.IsVIP = anyToBool(payload["is_member"])
	acc.Level = "普通用户"
	if lv, ok := payload["level"].(map[string]any); ok {
		if name := firstNonEmpty(anyToString(lv["name"]), anyToString(lv["key"])); name != "" {
			acc.Level = name
		}
	}
	if acc.IsVIP {
		acc.Level = "VIP"
	}
	acc.CheckinToday = anyToBool(payload["checkin_today"])
	acc.LastCheckin = anyToString(payload["last_checkin"])
	acc.UserNumber = anyToString(payload["user_number"])
	if rt, ok := payload["retention"].(map[string]any); ok {
		acc.RetentionState = anyToString(rt["state"])
		acc.RetentionDeadline = anyToString(rt["deadline"])
	}
	acc.UpdatedAt = p.now().Format("2006-01-02 15:04:05")
	return acc, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// checkin 执行签到（普通 or 赌狗）。
func (p *Plugin) checkin(ctx context.Context, cfg Config, mode string) (checkinResult, *apiError) {
	mode = normalizeMode(mode)
	path := "/api/account/checkin"
	if mode == "gambler" {
		path = "/api/account/checkin/gamble"
	}
	label := modeLabel(mode)
	// 上游 client.checkin 以 payload=None 调用 _request("POST", endpoint)：不发送
	// JSON body，也不附带 Content-Type，避免严格网关拒绝空对象体。
	status, contentType, body, location, aerr := p.netRequestFull(ctx, cfg, "POST", path, "")
	if aerr != nil {
		return checkinResult{}, aerr
	}
	if isCloudflareChallenge(status, contentType, body) {
		return checkinResult{}, htmlBlockedError(status, label)
	}

	// 鉴权/风控/限流错误优先于「已签到」文案判断，避免 401/403/429 被误判为已签到。
	if status == 401 || status == 403 || status == 429 {
		return checkinResult{}, classifyHTTPErrorForKind(status, contentType, body, label, cfg.Cookie, errKindCheckinFailed, location)
	}
	// 已签到：409 是明确的幂等响应；部分站点用 400/422 返回业务提示。
	if status == 409 || ((status == 400 || status == 422) && looksAlreadyCheckedIn(body)) {
		return checkinResult{
			Success: true, Already: true, Status: "今日已签到",
			Message: "今日已" + label + "，无需重复签到", Mode: mode,
		}, nil
	}
	if status != 200 && status != 201 {
		return checkinResult{}, classifyHTTPErrorForKind(status, contentType, body, label, cfg.Cookie, errKindCheckinFailed, location)
	}

	if isHTMLBody(body) {
		return checkinResult{}, htmlBlockedError(status, label)
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(body), &root); err != nil {
		// 上游 client.checkin：非 Cloudflare、非 HTML 的非 JSON 2xx 按成功且收益 0 处理。
		return checkinResult{
			Success: true, Status: label + "成功", Message: label + "成功", Mode: mode,
		}, nil
	}
	if root == nil {
		return checkinResult{}, newAPIError(errKindBadResponse, status, label+"返回空 JSON 响应")
	}

	// 兼容业务层直接返回 success:false 但文案是「已签到」
	if successVal, ok := root["success"]; ok && !anyToBool(successVal) {
		msg := firstNonEmpty(redactSensitiveText(jsonMessage(body), cfg.Cookie), label+"失败")
		if looksAlreadyCheckedIn(msg) {
			return checkinResult{
				Success: true, Already: true, Status: "今日已签到",
				Message: "今日已" + label + "，无需重复签到", Mode: mode,
			}, nil
		}
		return checkinResult{}, newAPIError(errKindCheckinFailed, status, msg)
	}
	// 缺少 success 字段且没有任何签到结果字段时，视为业务错误响应，避免误判成功。
	if _, hasSuccess := root["success"]; !hasSuccess {
		if root["data"] == nil && root["earned"] == nil && root["reward"] == nil &&
			root["points_change"] == nil && root["points"] == nil && root["outcome"] == nil {
			msg := firstNonEmpty(redactSensitiveText(jsonMessage(body), cfg.Cookie), label+"返回缺少签到结果字段")
			return checkinResult{}, newAPIError(errKindCheckinFailed, status, label+"失败："+msg)
		}
	}

	inner := root
	if d, ok := root["data"].(map[string]any); ok {
		inner = d
	}
	// Some deployments wrap the business envelope inside data. Handle its
	// explicit failure before interpreting absent result fields as success.
	if successVal, ok := inner["success"]; ok && !anyToBool(successVal) {
		msg := firstNonEmpty(redactSensitiveText(mapMessage(inner), cfg.Cookie), jsonMessage(redactSensitiveText(body, cfg.Cookie)), label+"失败")
		if looksAlreadyCheckedIn(msg) {
			return checkinResult{
				Success: true, Already: true, Status: "今日已签到",
				Message: "今日已" + label + "，无需重复签到", Mode: mode,
			}, nil
		}
		return checkinResult{}, newAPIError(errKindCheckinFailed, status, msg)
	}
	_, rootHasSuccess := root["success"]
	if !rootHasSuccess && inner["earned"] == nil && inner["reward"] == nil && inner["points_change"] == nil &&
		inner["points"] == nil && inner["outcome"] == nil {
		return checkinResult{}, newAPIError(errKindCheckinFailed, status, label+"失败：返回缺少签到结果字段")
	}

	// 上游仅按 earned -> reward -> points_change 取第一个非空原始值，再交给
	// safe_int_value（无效值默认 0），不会绕过无效 earned 改用后面的 reward。
	gain := firstAPIInt(inner, "earned", "reward", "points_change")
	res := checkinResult{
		Success: true,
		Reward:  gain,
		Outcome: anyToString(inner["outcome"]),
		Mode:    mode,
	}
	if pts, ok := apiIntValue(inner["points"]); ok {
		v := pts
		res.PointsAfter = &v
	} else if pts, ok := apiIntValue(inner["points_after"]); ok {
		v := pts
		res.PointsAfter = &v
	}
	if gain < 0 {
		res.Status = label + "完成"
		if res.Outcome != "" {
			res.Message = fmt.Sprintf("%s完成：%s（积分 %d）", label, res.Outcome, gain)
		} else {
			res.Message = fmt.Sprintf("%s完成，积分 %d", label, gain)
		}
	} else {
		res.Status = label + "成功"
		if res.Outcome != "" {
			res.Message = fmt.Sprintf("%s成功：%s（获得 %d 积分）", label, res.Outcome, gain)
		} else {
			res.Message = fmt.Sprintf("%s成功，获得 %d 积分", label, gain)
		}
	}
	return res, nil
}

func firstAPIInt(m map[string]any, keys ...string) int {
	if m == nil {
		return 0
	}
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if n, valid := apiIntValue(v); valid {
				return n
			}
			return 0
		}
	}
	return 0
}

// apiIntValue 对齐上游 safe_int_value：int(float(str(value).strip()))，允许数值
// 字符串和小数截断，但拒绝 NaN/Inf 与溢出（不同于配置整数的严格 anyToInt）。
func apiIntValue(v any) (int, bool) {
	if v == nil {
		return 0, false
	}
	if n, ok := v.(int); ok {
		return n, true
	}
	if n, ok := v.(int64); ok {
		if int64(int(n)) != n {
			return 0, false
		}
		return int(n), true
	}
	var f float64
	switch x := v.(type) {
	case float64:
		f = x
	case float32:
		f = float64(x)
	case json.Number:
		parsed, err := x.Float64()
		if err != nil {
			return 0, false
		}
		f = parsed
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return 0, false
		}
		f = parsed
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f < -9223372036854775808.0 || f >= 9223372036854775808.0 {
		return 0, false
	}
	n := int(f)
	if int64(n) > math.MaxInt32 && strconv.IntSize == 32 {
		return 0, false
	}
	return n, true
}
