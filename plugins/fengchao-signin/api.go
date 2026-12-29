package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	// moviePilotAPIBase 是论坛正式 API 地址（上游内置，旧 pting.club 仅作兼容桥）。
	moviePilotAPIBase = "https://fengchao.chat"
	// forumNotificationCardImage 是论坛通知卡片配图（上游常量）。
	forumNotificationCardImage = "https://cdn.fengchao.chat/site-logo/site-logo-7d1d31b822cddca4.jpg"

	apiConnectTimeoutSeconds = 8
	apiReadTimeoutSeconds    = 20
	// netFetchTimeoutSeconds 是交给宿主 NetFetch 的单次超时（宿主上限 30 秒）。
	netFetchTimeoutSeconds = 20
	// directRequestMaxBytes 是 PUT 直连回退时的响应体上限，防止异常网关拖垮插件进程。
	directRequestMaxBytes = 8 << 20
)

// apiTransportRetryDelays 对应上游 API_TRANSPORT_RETRY_DELAYS_SECONDS。
var apiTransportRetryDelays = []time.Duration{1 * time.Second, 3 * time.Second}

// localStatsRetryDelays 对应上游 LOCAL_STATS_RETRY_DELAYS_SECONDS。
var localStatsRetryDelays = []time.Duration{30 * time.Second, 90 * time.Second, 180 * time.Second}

// apiRetryableStatusCodes 对应上游 API_RETRYABLE_STATUS_CODES。
var apiRetryableStatusCodes = map[int]bool{
	408: true, 425: true, 429: true, 500: true, 502: true, 503: true, 504: true,
	520: true, 521: true, 522: true, 523: true, 524: true,
}

type apiErrorKind string

const (
	apiKindConfig         apiErrorKind = "config"
	apiKindConnectTimeout apiErrorKind = "connect_timeout"
	apiKindReadTimeout    apiErrorKind = "read_timeout"
	apiKindConnect        apiErrorKind = "connect"
	apiKindHost           apiErrorKind = "host"
	apiKindNonJSON        apiErrorKind = "non_json"
	apiKindHTTP           apiErrorKind = "http"
	apiKindFormat         apiErrorKind = "format"
)

// apiError 保留上游 RuntimeError 的用户可见文案，同时记录分类供重试与测试使用。
type apiError struct {
	Kind    apiErrorKind
	Message string
	Status  int
	Cause   error
	// Raw 保存宿主网关原始错误文本，用于识别 NetFetch 方法限制等宿主特有错误。
	Raw string
}

func (e *apiError) Error() string { return e.Message }
func (e *apiError) Unwrap() error { return e.Cause }

// statsNotReadyError 对应上游 _MoviePilotStatsNotReady：宿主站点统计尚未加载，可短暂本地重试。
type statsNotReadyError struct{ message string }

func (e *statsNotReadyError) Error() string { return e.message }

// statsUnavailableError 表示 Neo 宿主尚未提供站点用户统计能力（#531 缺口），不伪造数据。
type statsUnavailableError struct{ message string }

func (e *statsUnavailableError) Error() string { return e.message }

// apiTransportRequest / apiTransportResponse 是宿主 NetFetch 与 PUT 直连回退的统一请求响应。
type apiTransportRequest struct {
	Method   string
	URL      string
	Headers  map[string]string
	Body     []byte
	UseProxy bool
}

type apiTransportResponse struct {
	StatusCode  int
	Headers     map[string]string
	Body        []byte
	ContentType string
}

// apiRequestIsRetryable 对应上游 _api_request_is_retryable：仅重放服务端明确幂等的请求。
func apiRequestIsRetryable(method, path string) bool {
	m := strings.ToUpper(strings.TrimSpace(method))
	if m == http.MethodGet || m == http.MethodPut {
		return true
	}
	return m == http.MethodPost && path == "/api/integrations/moviepilot/v1/check-in"
}

// apiRetryDelaySeconds 对应上游 _api_retry_delay_seconds：优先采用有界 Retry-After，否则短退避。
func apiRetryDelaySeconds(headers map[string]string, attempt int) time.Duration {
	retryAfter := strings.TrimSpace(headerValue(headers, "retry-after"))
	if retryAfter != "" && isASCIIDigits(retryAfter) {
		parsed, err := strconv.Atoi(retryAfter)
		if err == nil {
			if parsed < 1 {
				parsed = 1
			}
			if parsed > 10 {
				parsed = 10
			}
			return time.Duration(parsed) * time.Second
		}
	}
	index := attempt
	if index < 0 {
		index = 0
	}
	if index >= len(apiTransportRetryDelays) {
		index = len(apiTransportRetryDelays) - 1
	}
	return apiTransportRetryDelays[index]
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func headerValue(headers map[string]string, key string) string {
	if headers == nil {
		return ""
	}
	for k, v := range headers {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

// resolveAPIBaseWarn 是 resolveAPIBase 的告警出口（测试可替换以断言日志脱敏）。
// 默认写入插件结构化日志；告警只输出通用文案，绝不包含未经校验的候选地址（可能含凭据/查询参数）。
var resolveAPIBaseWarn = func(msg string, fields ...map[string]any) {
	pluginsdk.LogWarn(msg, fields...)
}

// resolveAPIBase 对应上游 _resolve_api_base：允许 HTTPS 或显式 HTTP 端点，拒绝可疑地址。
// 与上游一致，非法地址只记录通用告警，不输出 candidate；明文 HTTP 告警也不携带 base 值。
func resolveAPIBase(override string) string {
	candidate := strings.TrimRight(strings.TrimSpace(override), "/")
	if candidate == "" {
		candidate = strings.TrimRight(moviePilotAPIBase, "/")
	}
	parsed, err := url.Parse(candidate)
	trusted := err == nil &&
		(parsed.Scheme == "https" || parsed.Scheme == "http") &&
		parsed.Host != "" &&
		parsed.User == nil &&
		parsed.Fragment == "" &&
		parsed.RawQuery == "" &&
		(parsed.Path == "" || parsed.Path == "/")
	if !trusted {
		resolveAPIBaseWarn("蜂巢 API 地址不是受信任端点，回退到内置地址")
		return strings.TrimRight(moviePilotAPIBase, "/")
	}
	if parsed.Scheme != "https" {
		resolveAPIBaseWarn("蜂巢 API 使用明文 HTTP（IP 直连测试）；正式环境应使用 HTTPS")
	}
	return candidate
}

// apiHeaders 对应上游 __api_headers。
func (p *Plugin) apiHeaders() (map[string]string, error) {
	apiKey := strings.TrimSpace(p.currentConfig().APIKey)
	if apiKey == "" {
		return nil, &apiError{Kind: apiKindConfig, Message: "未配置 MP 专用 API Key，请在论坛“隐秘的角落”生成并粘贴 API Key"}
	}
	instanceID := p.instanceID()
	return map[string]string{
		"Authorization":               "Bearer " + apiKey,
		"Content-Type":                "application/json",
		"Accept":                      "application/json",
		"User-Agent":                  "MoviePilot-FengchaoSignin/" + pluginVersion,
		"X-MoviePilot-Instance-Id":    instanceID,
		"X-MoviePilot-Plugin-Version": pluginVersion,
		"X-MoviePilot-Version":        p.hostVersion,
		"X-MoviePilot-Request-Id":     instanceID + "-" + randomHex(32),
	}, nil
}

// forumRequest 对应上游 __api_request：请求头、幂等重试、Retry-After、非 JSON 与业务错误分类。
func (p *Plugin) forumRequest(ctx context.Context, method, path string, payload any) (map[string]any, error) {
	headers, err := p.apiHeaders()
	if err != nil {
		return nil, err
	}
	baseURL := p.apiBase()
	retryable := apiRequestIsRetryable(method, path)
	maxAttempts := 1
	if retryable {
		maxAttempts = 1 + len(apiTransportRetryDelays)
	}
	var body []byte
	if payload != nil {
		encoded, merr := json.Marshal(payload)
		if merr != nil {
			return nil, &apiError{Kind: apiKindFormat, Message: "编码蜂巢 API 请求体失败", Cause: merr}
		}
		body = encoded
	}

	for attempt := 0; attempt < maxAttempts; attempt++ {
		req := apiTransportRequest{
			Method:   strings.ToUpper(method),
			URL:      baseURL + path,
			Headers:  headers,
			Body:     body,
			UseProxy: p.currentConfig().UseProxy,
		}

		resp, terr := p.doAPITransport(ctx, req)
		if terr != nil {
			if terr.Kind == apiKindConnectTimeout || terr.Kind == apiKindReadTimeout || terr.Kind == apiKindConnect {
				if retryable && attempt+1 < maxAttempts {
					delay := apiRetryDelaySeconds(nil, attempt) + time.Duration(p.randomUnit()*0.5*float64(time.Second))
					pluginsdk.LogWarn("蜂巢 API 传输失败，"+formatFloatSeconds(delay.Seconds())+" 秒后重试（"+strconv.Itoa(attempt+1)+"/"+strconv.Itoa(maxAttempts)+"）："+terr.Message, map[string]any{"error": terr.Message})
					p.sleepCtx(ctx, delay)
					continue
				}
				return nil, terr
			}
			return nil, terr
		}

		if retryable && apiRetryableStatusCodes[resp.StatusCode] && attempt+1 < maxAttempts {
			delay := apiRetryDelaySeconds(resp.Headers, attempt) + time.Duration(p.randomUnit()*0.5*float64(time.Second))
			pluginsdk.LogWarn(fmt.Sprintf("蜂巢 API 返回可重试状态 HTTP %d，%s 秒后重试（%d/%d）", resp.StatusCode, formatFloatSeconds(delay.Seconds()), attempt+1, maxAttempts), map[string]any{"status": resp.StatusCode})
			p.sleepCtx(ctx, delay)
			continue
		}

		result, jerr := decodeAPIJSON(resp.Body)
		if jerr != nil {
			if retryable && attempt+1 < maxAttempts {
				delay := apiRetryDelaySeconds(resp.Headers, attempt) + time.Duration(p.randomUnit()*0.5*float64(time.Second))
				pluginsdk.LogWarn(fmt.Sprintf("蜂巢 API 返回非 JSON 网关响应 HTTP %d，%s 秒后重试（%d/%d）", resp.StatusCode, formatFloatSeconds(delay.Seconds()), attempt+1, maxAttempts), map[string]any{"status": resp.StatusCode})
				p.sleepCtx(ctx, delay)
				continue
			}
			return nil, apiNonJSONError(resp)
		}
		if result == nil {
			result = map[string]any{}
		}
		codeOK := true
		if code, ok := result["code"]; ok {
			codeOK = isZeroOrNilNumber(code)
		}
		if resp.StatusCode >= 400 || !codeOK {
			message := strings.TrimSpace(pyStrOrEmpty(result["message"]))
			if message == "" {
				message = fmt.Sprintf("论坛 API 请求失败（HTTP %d）", resp.StatusCode)
			}
			return nil, &apiError{Kind: apiKindHTTP, Message: message, Status: resp.StatusCode}
		}
		data := result["data"]
		if !pyTruthy(data) {
			return map[string]any{}, nil
		}
		dataMap, ok := data.(map[string]any)
		if !ok {
			return nil, &apiError{Kind: apiKindFormat, Message: "论坛 API 返回 data 字段格式异常"}
		}
		return dataMap, nil
	}
	return nil, &apiError{Kind: apiKindFormat, Message: "蜂巢 API 请求未完成"}
}

// decodeAPIJSON 解码响应 JSON；空响应/非法 JSON 返回错误（对应 requests 的 JSONDecodeError）。
func decodeAPIJSON(raw []byte) (map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("empty response body")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	switch v := value.(type) {
	case nil:
		return nil, nil
	case map[string]any:
		return v, nil
	case []any:
		if len(v) == 0 {
			return nil, nil
		}
		return nil, errors.New("unexpected json array")
	default:
		return nil, errors.New("unexpected json scalar")
	}
}

func isZeroOrNilNumber(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case json.Number:
		f, err := x.Float64()
		return err == nil && f == 0
	case float64:
		return x == 0
	case int:
		return x == 0
	case int64:
		return x == 0
	case bool:
		return !x
	default:
		return false
	}
}

// apiNonJSONError 对应上游网关返回非 JSON 响应时的错误文案。
func apiNonJSONError(resp *apiTransportResponse) *apiError {
	contentType := strings.TrimSpace(resp.ContentType)
	if contentType == "" {
		contentType = strings.TrimSpace(headerValue(resp.Headers, "content-type"))
	}
	if contentType == "" {
		contentType = "未知"
	} else {
		if idx := strings.IndexByte(contentType, ';'); idx >= 0 {
			contentType = contentType[:idx]
		}
		contentType = truncateRunes(strings.TrimSpace(contentType), 64)
	}
	requestID := ""
	for _, key := range []string{"x-request-id", "x-trace-id", "cf-ray"} {
		if v := strings.TrimSpace(headerValue(resp.Headers, key)); v != "" {
			requestID = truncateRunes(v, 80)
			break
		}
	}
	if requestID == "" {
		requestID = "无"
	}
	return &apiError{
		Kind:    apiKindNonJSON,
		Status:  resp.StatusCode,
		Message: fmt.Sprintf("蜂巢论坛网关返回非 JSON 响应（HTTP %d，Content-Type=%s，请求标识=%s）", resp.StatusCode, contentType, requestID),
	}
}

// doAPITransport 优先通过宿主 NetFetch 发请求；当前宿主 NetFetch 仅支持 GET/POST，
// 遇到 PUT 时（上游 PT 人生快照与论坛通知配置必需）回退为插件进程直连固定受信域名。
func (p *Plugin) doAPITransport(ctx context.Context, req apiTransportRequest) (*apiTransportResponse, *apiError) {
	host := p.hostClient()
	if host != nil {
		resp, err := p.doNetFetch(ctx, host, req)
		if err == nil {
			return resp, nil
		}
		if req.Method == http.MethodPut && isNetFetchMethodUnsupportedText(err.Raw+err.Message) {
			pluginsdk.LogWarn("宿主 NetFetch 不支持 PUT，回退为插件直连（宿主缺口：NetFetch 仅支持 GET/POST）", map[string]any{"url": req.URL})
			if req.UseProxy {
				p.proxyFallbackWarnOnce.Do(func() {
					pluginsdk.LogWarn("已开启使用系统代理，但宿主 NetFetch 不支持 PUT；回退直连无法应用系统代理（见 fengchao_host_gaps.md）", nil)
				})
			}
			return p.doDirectRequest(ctx, req)
		}
		return nil, err
	}
	return p.doDirectRequest(ctx, req)
}

func isNetFetchMethodUnsupportedText(msg string) bool {
	return strings.Contains(msg, "仅支持 GET/POST") || strings.Contains(msg, "拒绝 PUT")
}

// doNetFetch 通过宿主 NetFetch 发起受 SSRF 保护与可选系统代理的请求。
func (p *Plugin) doNetFetch(ctx context.Context, host hostAPI, req apiTransportRequest) (*apiTransportResponse, *apiError) {
	started := time.Now()
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(netFetchTimeoutSeconds+10)*time.Second)
	defer cancel()
	netReq := pluginsdk.NetFetchRequest{
		Method:         req.Method,
		URL:            req.URL,
		Headers:        req.Headers,
		Body:           string(req.Body),
		UseProxy:       req.UseProxy,
		TimeoutSeconds: netFetchTimeoutSeconds,
	}
	resp, err := host.NetFetch(callCtx, netReq)
	if err != nil {
		elapsed := time.Since(started).Seconds()
		msg := err.Error()
		switch {
		case isNetFetchMethodUnsupportedText(msg):
			return nil, &apiError{Kind: apiKindHost, Message: "宿主 NetFetch 不支持该方法", Raw: msg}
		case errors.Is(err, pluginsdk.ErrForbidden) || errors.Is(err, pluginsdk.ErrPolicyBlocked):
			return nil, &apiError{Kind: apiKindHost, Message: "蜂巢 API 请求被宿主能力网关拒绝：" + msg, Raw: msg}
		case errors.Is(err, context.DeadlineExceeded) || strings.Contains(strings.ToLower(msg), "timeout") || strings.Contains(msg, "deadline exceeded"):
			return nil, &apiError{
				Kind:    apiKindReadTimeout,
				Message: fmt.Sprintf("等待蜂巢论坛响应超时（实际 %s 秒；插件读取上限 %d 秒，可能被本机代理或网络提前中断）", formatFloatSeconds(elapsed), apiReadTimeoutSeconds),
				Raw:     msg,
			}
		case strings.Contains(msg, "网关未配置"):
			return nil, &apiError{Kind: apiKindHost, Message: "宿主外网代发网关未配置，无法访问蜂巢论坛", Raw: msg}
		default:
			return nil, &apiError{Kind: apiKindConnect, Message: "无法连接蜂巢论坛，请检查 DNS、IPv4 网络和代理设置", Raw: msg}
		}
	}
	if resp == nil {
		return nil, &apiError{Kind: apiKindConnect, Message: "无法连接蜂巢论坛，请检查 DNS、IPv4 网络和代理设置"}
	}
	return &apiTransportResponse{
		StatusCode:  resp.StatusCode,
		Headers:     resp.Headers,
		Body:        []byte(resp.Body),
		ContentType: resp.ContentType,
	}, nil
}

// doDirectRequest 是 PUT 请求在当前宿主上的等价回退实现：
// 独立建连超时 8 秒、响应读取上限 20 秒、不跟随重定向、保留全部响应头。
func (p *Plugin) doDirectRequest(ctx context.Context, req apiTransportRequest) (*apiTransportResponse, *apiError) {
	started := time.Now()
	var bodyReader io.Reader
	if len(req.Body) > 0 {
		bodyReader = bytes.NewReader(req.Body)
	}
	httpReq, err := http.NewRequestWithContext(ctx, req.Method, req.URL, bodyReader)
	if err != nil {
		return nil, &apiError{Kind: apiKindFormat, Message: "构造蜂巢 API 请求失败", Cause: err}
	}
	for k, v := range req.Headers {
		httpReq.Header.Set(k, v)
	}
	client := p.directClient
	if client == nil {
		client = newDirectHTTPClient()
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		elapsed := time.Since(started).Seconds()
		low := strings.ToLower(err.Error())
		isTimeout := errors.Is(err, context.DeadlineExceeded) || strings.Contains(low, "timeout") || strings.Contains(low, "deadline exceeded")
		if isTimeout {
			if strings.Contains(low, "dial") || strings.Contains(low, "connect") {
				return nil, &apiError{
					Kind:    apiKindConnectTimeout,
					Message: fmt.Sprintf("连接蜂巢论坛超时（实际 %s 秒；建连上限 %d 秒）", formatFloatSeconds(elapsed), apiConnectTimeoutSeconds),
				}
			}
			return nil, &apiError{
				Kind:    apiKindReadTimeout,
				Message: fmt.Sprintf("等待蜂巢论坛响应超时（实际 %s 秒；插件读取上限 %d 秒，可能被本机代理或网络提前中断）", formatFloatSeconds(elapsed), apiReadTimeoutSeconds),
			}
		}
		return nil, &apiError{Kind: apiKindConnect, Message: "无法连接蜂巢论坛，请检查 DNS、IPv4 网络和代理设置", Cause: err}
	}
	defer resp.Body.Close()
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, directRequestMaxBytes+1))
	if rerr != nil {
		elapsed := time.Since(started).Seconds()
		if errors.Is(rerr, context.DeadlineExceeded) || strings.Contains(strings.ToLower(rerr.Error()), "timeout") {
			return nil, &apiError{
				Kind:    apiKindReadTimeout,
				Message: fmt.Sprintf("等待蜂巢论坛响应超时（实际 %s 秒；插件读取上限 %d 秒，可能被本机代理或网络提前中断）", formatFloatSeconds(elapsed), apiReadTimeoutSeconds),
			}
		}
		return nil, &apiError{Kind: apiKindConnect, Message: "无法连接蜂巢论坛，请检查 DNS、IPv4 网络和代理设置", Cause: rerr}
	}
	if len(raw) > directRequestMaxBytes {
		return nil, &apiError{Kind: apiKindFormat, Message: "蜂巢论坛响应体过大"}
	}
	headers := make(map[string]string, len(resp.Header))
	for k, vals := range resp.Header {
		if len(vals) > 0 {
			headers[k] = vals[0]
		}
	}
	return &apiTransportResponse{
		StatusCode:  resp.StatusCode,
		Headers:     headers,
		Body:        raw,
		ContentType: resp.Header.Get("Content-Type"),
	}, nil
}

// newDirectHTTPClient 构造 PUT 直连回退客户端：建连 8s、读取 20s、不跟随重定向。
func newDirectHTTPClient() *http.Client {
	dialer := &net.Dialer{Timeout: time.Duration(apiConnectTimeoutSeconds) * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: time.Duration(apiReadTimeoutSeconds) * time.Second,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   time.Duration(apiConnectTimeoutSeconds+apiReadTimeoutSeconds) * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// randomUnit 返回 [0,1) 随机数，对应上游 random.uniform(0, ...) 的抖动。
func (p *Plugin) randomUnit() float64 {
	if p.randFloat != nil {
		return p.randFloat()
	}
	return rand.Float64()
}

// sleepCtx 等待指定时长；插件停止/上下文取消时提前返回，测试可注入 sleep 函数。
func (p *Plugin) sleepCtx(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	if p.sleepFn != nil {
		p.sleepFn(d)
		return
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// ceilSeconds 将秒数向上取整，避免浮点误差导致时长偏小（测试辅助）。
func ceilSeconds(seconds float64) time.Duration {
	return time.Duration(math.Ceil(seconds)) * time.Second
}
