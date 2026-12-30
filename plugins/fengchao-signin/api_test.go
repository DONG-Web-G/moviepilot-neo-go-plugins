package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestResolveAPIBase(t *testing.T) {
	if got := resolveAPIBase(""); got != "https://fengchao.chat" {
		t.Errorf("default=%q", got)
	}
	if got := resolveAPIBase("https://fengchao.chat/"); got != "https://fengchao.chat" {
		t.Errorf("trailing slash=%q", got)
	}
	if got := resolveAPIBase("http://127.0.0.1:8080"); got != "http://127.0.0.1:8080" {
		t.Errorf("http override=%q", got)
	}
	for _, bad := range []string{
		"https://user:pass@fengchao.chat",
		"https://fengchao.chat/api",
		"https://fengchao.chat?x=1",
		"https://fengchao.chat#frag",
		"ftp://fengchao.chat",
		"https://",
	} {
		if got := resolveAPIBase(bad); got != "https://fengchao.chat" {
			t.Errorf("不可信地址 %q 应回退内置地址，实际=%q", bad, got)
		}
	}
}

// TestResolveAPIBaseDoesNotLogCandidate 验证告警脱敏：含 userinfo/query/fragment 的候选值
// 与明文 HTTP 的 base 值都不会出现在告警文案或字段中（上游同样只记录通用告警）。
func TestResolveAPIBaseDoesNotLogCandidate(t *testing.T) {
	original := resolveAPIBaseWarn
	t.Cleanup(func() { resolveAPIBaseWarn = original })
	var logs []string
	resolveAPIBaseWarn = func(msg string, fields ...map[string]any) {
		raw, _ := json.Marshal(map[string]any{"msg": msg, "fields": fields})
		logs = append(logs, string(raw))
	}
	candidates := []string{
		"https://user:super-secret@fengchao.chat",
		"https://fengchao.chat/?token=super-secret",
		"https://fengchao.chat#frag-super-secret",
		"ftp://user:super-secret@fengchao.chat",
		"http://user:super-secret@127.0.0.1:8080",
		"http://127.0.0.1:8080", // 明文 HTTP：合法但应只告警通用文案
	}
	for _, candidate := range candidates {
		got := resolveAPIBase(candidate)
		if strings.Contains(got, "super-secret") {
			t.Errorf("返回值不应包含凭据: %q", got)
		}
	}
	if len(logs) == 0 {
		t.Fatal("非法/明文 HTTP 地址应产生告警")
	}
	joined := strings.Join(logs, "\n")
	for _, secret := range []string{"super-secret", "user:", "token=", "frag-", "127.0.0.1", "http://"} {
		if strings.Contains(joined, secret) {
			t.Errorf("告警日志不应回显候选地址中的 %q: %s", secret, joined)
		}
	}
}

func TestAPIRetryDelayParsing(t *testing.T) {
	cases := []struct {
		headers map[string]string
		attempt int
		want    time.Duration
	}{
		{map[string]string{"Retry-After": "5"}, 0, 5 * time.Second},
		{map[string]string{"retry-after": "0"}, 0, 1 * time.Second},
		{map[string]string{"Retry-After": "99"}, 0, 10 * time.Second},
		{map[string]string{"Retry-After": "abc"}, 0, 1 * time.Second},
		{nil, 0, 1 * time.Second},
		{nil, 1, 3 * time.Second},
		{nil, 5, 3 * time.Second},
	}
	for _, tc := range cases {
		if got := apiRetryDelaySeconds(tc.headers, tc.attempt); got != tc.want {
			t.Errorf("apiRetryDelaySeconds(%v,%d)=%v，期望 %v", tc.headers, tc.attempt, got, tc.want)
		}
	}
	if !apiRequestIsRetryable("GET", "/x") || !apiRequestIsRetryable("put", "/x") {
		t.Error("GET/PUT 应可重试")
	}
	if !apiRequestIsRetryable("POST", pathCheckIn) {
		t.Error("POST check-in 应可重试")
	}
	if apiRequestIsRetryable("POST", pathNotificationWebhook) {
		t.Error("POST notification-webhook 不应重试")
	}
	if apiRequestIsRetryable("DELETE", "/x") {
		t.Error("DELETE 不应重试")
	}
}

func TestDecodeAPIJSON(t *testing.T) {
	if got, err := decodeAPIJSON([]byte(`{"data":{"x":1}}`)); err != nil || got == nil {
		t.Errorf("正常对象解码失败: %v %v", got, err)
	}
	if got, err := decodeAPIJSON([]byte(`null`)); err != nil || got != nil {
		t.Errorf("null 解码异常: %v %v", got, err)
	}
	if got, err := decodeAPIJSON([]byte(`[]`)); err != nil || got != nil {
		t.Errorf("空数组应等价空对象: %v %v", got, err)
	}
	if got, err := decodeAPIJSON([]byte("{\"data\":{\"x\":1}} \n\t")); err != nil || got == nil {
		t.Errorf("尾随空白应被接受: %v %v", got, err)
	}
	for _, raw := range []string{
		``, `not json`, `[1]`, `"x"`, `{"a":`,
		`{"a":1}{"b":2}`,  // 第二个 JSON 值（Python json.loads 拒绝）
		`{"a":1} garbage`, // 尾随非空白文本
		`{"a":1}null`,     // 第二个 JSON 值
		`{"a":1}]`,        // 尾随非法符号
	} {
		if _, err := decodeAPIJSON([]byte(raw)); err == nil {
			t.Errorf("非法 JSON %q 应报错", raw)
		}
	}
	if !isZeroOrNilNumber(nil) || !isZeroOrNilNumber(json.Number("0")) || !isZeroOrNilNumber(float64(0)) || !isZeroOrNilNumber(false) {
		t.Error("0/null 判断异常")
	}
	if isZeroOrNilNumber("0") || isZeroOrNilNumber(json.Number("1")) || isZeroOrNilNumber(true) {
		t.Error("非零值被误判为 0")
	}
}

func TestAPIRequestHeadersAndSuccess(t *testing.T) {
	router := newForumRouter()
	router.on("GET", pathMe, 200, map[string]any{"data": map[string]any{"userId": 7}})
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	data, err := p.forumRequest(context.Background(), "GET", pathMe, nil)
	if err != nil {
		t.Fatalf("forumRequest: %v", err)
	}
	if safePositiveInt(data["userId"]) != 7 {
		t.Errorf("data=%v", data)
	}
	reqs := router.requestsCopy()
	if len(reqs) != 1 {
		t.Fatalf("请求数=%d", len(reqs))
	}
	req := reqs[0]
	if req.Method != "GET" || req.URL != "https://fengchao.test"+pathMe {
		t.Errorf("method/url=%s %s", req.Method, req.URL)
	}
	if req.UseProxy {
		t.Error("默认不应使用代理")
	}
	if req.Body != "" {
		t.Errorf("GET 不应带请求体: %q", req.Body)
	}
	if req.FollowRedirects == nil || *req.FollowRedirects {
		t.Errorf("API 请求必须显式 FollowRedirects=false（对齐上游 allow_redirects=False）: %v", req.FollowRedirects)
	}
	wantHeaders := map[string]string{
		"Authorization":               "Bearer " + testAPIKey,
		"Content-Type":                "application/json",
		"Accept":                      "application/json",
		"User-Agent":                  "MoviePilot-FengchaoSignin/" + pluginVersion,
		"X-MoviePilot-Instance-Id":    testInstanceID,
		"X-MoviePilot-Plugin-Version": pluginVersion,
		"X-MoviePilot-Version":        "1.0.17",
	}
	for k, v := range wantHeaders {
		if req.Headers[k] != v {
			t.Errorf("header %s=%q，期望 %q", k, req.Headers[k], v)
		}
	}
	if !strings.HasPrefix(req.Headers["X-MoviePilot-Request-Id"], testInstanceID+"-") || len(req.Headers["X-MoviePilot-Request-Id"]) != len(testInstanceID)+1+32 {
		t.Errorf("X-MoviePilot-Request-Id 异常: %q", req.Headers["X-MoviePilot-Request-Id"])
	}
	// 每次逻辑请求生成新的 Request-Id。
	if _, err := p.forumRequest(context.Background(), "GET", pathMe, nil); err != nil {
		t.Fatal(err)
	}
	again := router.requestsCopy()
	if again[1].Headers["X-MoviePilot-Request-Id"] == req.Headers["X-MoviePilot-Request-Id"] {
		t.Error("不同逻辑请求应使用不同 Request-Id")
	}
}

func TestAPIRequestUseProxyAndMissingKey(t *testing.T) {
	host := newFakeHost()
	router := newForumRouter()
	router.on("GET", pathMe, 200, map[string]any{"data": map[string]any{}})
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey, "use_proxy": true}))
	if _, err := p.forumRequest(context.Background(), "GET", pathMe, nil); err != nil {
		t.Fatal(err)
	}
	if !router.requestsCopy()[0].UseProxy {
		t.Error("use_proxy=true 应透传 UseProxy")
	}

	host2 := newFakeHost()
	p2 := newTestPlugin(t, host2, cfgWith(map[string]any{"api_key": ""}))
	_, err := p2.forumRequest(context.Background(), "GET", pathMe, nil)
	if err == nil || !strings.Contains(err.Error(), "未配置 MP 专用 API Key") {
		t.Fatalf("缺少 API Key 应报错: %v", err)
	}
	if len(host2.netRequestsCopy()) != 0 {
		t.Error("缺少 API Key 不应发出请求")
	}
}

func TestAPIRetriesOnRetryableStatusWithRetryAfterAndSameRequestID(t *testing.T) {
	attempts := 0
	router := newForumRouter()
	router.onFunc("GET", pathMe, func(req pluginsdk.NetFetchRequest) (int, map[string]string, string) {
		attempts++
		if attempts == 1 {
			return 429, map[string]string{"Content-Type": "application/json", "Retry-After": "5"}, `{"message":"slow down"}`
		}
		return 200, map[string]string{"Content-Type": "application/json"}, `{"code":0,"data":{"ok":true}}`
	})
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	var slept []time.Duration
	p.sleepFn = func(d time.Duration) { slept = append(slept, d) }
	data, err := p.forumRequest(context.Background(), "GET", pathMe, nil)
	if err != nil {
		t.Fatalf("应在重试后成功: %v", err)
	}
	if data["ok"] != true {
		t.Errorf("data=%v", data)
	}
	reqs := router.requestsCopy()
	if len(reqs) != 2 {
		t.Fatalf("期望 2 次请求，实际=%d", len(reqs))
	}
	if reqs[0].Headers["X-MoviePilot-Request-Id"] != reqs[1].Headers["X-MoviePilot-Request-Id"] {
		t.Error("重试必须复用同一 X-MoviePilot-Request-Id")
	}
	if len(slept) != 1 || slept[0] != 5*time.Second {
		t.Errorf("应按 Retry-After 等待 5s，实际=%v", slept)
	}
}

func TestAPIRetriesOnNonJSONAndBackoff(t *testing.T) {
	attempts := 0
	router := newForumRouter()
	router.onFunc("GET", pathMe, func(req pluginsdk.NetFetchRequest) (int, map[string]string, string) {
		attempts++
		if attempts == 1 {
			return 200, map[string]string{"Content-Type": "text/html; charset=utf-8", "X-Request-Id": "req-1"}, `<html>gateway</html>`
		}
		return 200, map[string]string{"Content-Type": "application/json"}, `{"data":{"ok":true}}`
	})
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	var slept []time.Duration
	p.sleepFn = func(d time.Duration) { slept = append(slept, d) }
	if _, err := p.forumRequest(context.Background(), "GET", pathMe, nil); err != nil {
		t.Fatalf("非 JSON 后重试应成功: %v", err)
	}
	if len(slept) != 1 || slept[0] != 1*time.Second {
		t.Errorf("首次退避应为 1s，实际=%v", slept)
	}
	if len(router.requestsCopy()) != 2 {
		t.Errorf("请求次数=%d", len(router.requestsCopy()))
	}
}

func TestAPINonJSONFinalErrorMessage(t *testing.T) {
	router := newForumRouter()
	router.onWithHeaders("GET", pathMe, 200, map[string]string{
		"Content-Type": "text/html; charset=utf-8", "X-Request-Id": "req-abc",
	}, `<html>gateway</html>`)
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	p.sleepFn = func(time.Duration) {}
	_, err := p.forumRequest(context.Background(), "GET", pathMe, nil)
	if err == nil {
		t.Fatal("非 JSON 应报错")
	}
	msg := err.Error()
	for _, want := range []string{
		"蜂巢论坛网关返回非 JSON 响应", "HTTP 200", "Content-Type=text/html", "请求标识=req-abc",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("非 JSON 错误缺少 %q: %s", want, msg)
		}
	}
	// 请求标识缺失时显示“无”。
	router2 := newForumRouter()
	router2.onWithHeaders("GET", pathMe, 200, map[string]string{"Content-Type": "text/plain"}, `oops`)
	host2 := newFakeHost()
	host2.setNetHandler(router2.handler())
	p2 := newTestPlugin(t, host2, cfgWith(map[string]any{"api_key": testAPIKey}))
	p2.sleepFn = func(time.Duration) {}
	_, err2 := p2.forumRequest(context.Background(), "GET", pathMe, nil)
	if err2 == nil || !strings.Contains(err2.Error(), "请求标识=无") || !strings.Contains(err2.Error(), "Content-Type=text/plain") {
		t.Errorf("请求标识缺失文案异常: %v", err2)
	}
}

// TestAPINonJSONDiagnosticHeaderPriority 验证 NetFetch 回传的诊断响应头按上游顺序读取：
// X-Request-Id > X-Trace-Id > CF-Ray；均缺失时显示「无」。
func TestAPINonJSONDiagnosticHeaderPriority(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
		want    string
	}{
		{"request-id", map[string]string{"X-Request-Id": "req-1", "X-Trace-Id": "trace-1", "CF-Ray": "ray-1"}, "请求标识=req-1"},
		{"trace-id", map[string]string{"X-Trace-Id": "trace-1", "CF-Ray": "ray-1"}, "请求标识=trace-1"},
		{"cf-ray", map[string]string{"CF-Ray": "ray-1"}, "请求标识=ray-1"},
		{"none", nil, "请求标识=无"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			headers := map[string]string{"Content-Type": "text/html"}
			for k, v := range tc.headers {
				headers[k] = v
			}
			router := newForumRouter()
			router.onWithHeaders("GET", pathMe, 200, headers, `<html>gateway</html>`)
			host := newFakeHost()
			host.setNetHandler(router.handler())
			p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
			p.sleepFn = func(time.Duration) {}
			_, err := p.forumRequest(context.Background(), "GET", pathMe, nil)
			if err == nil {
				t.Fatal("非 JSON 应报错")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("错误缺少 %q: %v", tc.want, err)
			}
		})
	}
}

func TestAPIHTTPBusinessErrors(t *testing.T) {
	router := newForumRouter()
	router.on("GET", pathMe, 401, map[string]any{"message": "接口密钥无效"})
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	p.sleepFn = func(time.Duration) {}
	_, err := p.forumRequest(context.Background(), "GET", pathMe, nil)
	if err == nil || err.Error() != "接口密钥无效" {
		t.Errorf("HTTP 错误应使用服务端 message: %v", err)
	}

	router2 := newForumRouter()
	router2.on("GET", pathMe, 500, map[string]any{"error": "oops"})
	host2 := newFakeHost()
	host2.setNetHandler(router2.handler())
	p2 := newTestPlugin(t, host2, cfgWith(map[string]any{"api_key": testAPIKey}))
	p2.sleepFn = func(time.Duration) {}
	_, err2 := p2.forumRequest(context.Background(), "GET", pathMe, nil)
	if err2 == nil || err2.Error() != "论坛 API 请求失败（HTTP 500）" {
		t.Errorf("无 message 时应使用通用文案: %v", err2)
	}

	router3 := newForumRouter()
	router3.on("GET", pathMe, 200, map[string]any{"code": 123, "message": "业务失败"})
	host3 := newFakeHost()
	host3.setNetHandler(router3.handler())
	p3 := newTestPlugin(t, host3, cfgWith(map[string]any{"api_key": testAPIKey}))
	_, err3 := p3.forumRequest(context.Background(), "GET", pathMe, nil)
	if err3 == nil || err3.Error() != "业务失败" {
		t.Errorf("非 0 code 应报错: %v", err3)
	}

	router4 := newForumRouter()
	router4.on("GET", pathMe, 200, map[string]any{"code": 0, "data": []any{"unexpected"}})
	host4 := newFakeHost()
	host4.setNetHandler(router4.handler())
	p4 := newTestPlugin(t, host4, cfgWith(map[string]any{"api_key": testAPIKey}))
	_, err4 := p4.forumRequest(context.Background(), "GET", pathMe, nil)
	if err4 == nil || !strings.Contains(err4.Error(), "data 字段格式异常") {
		t.Errorf("data 非对象应报错: %v", err4)
	}
}

func TestAPITransportRetriesAndClassification(t *testing.T) {
	// 连接失败：GET 重试 3 次，退避 1s/3s。
	host := newFakeHost()
	calls := 0
	host.setNetHandler(func(ctx context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		calls++
		return nil, errors.New("dial tcp: connection refused")
	})
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	var slept []time.Duration
	p.sleepFn = func(d time.Duration) { slept = append(slept, d) }
	_, err := p.forumRequest(context.Background(), "GET", pathMe, nil)
	if err == nil || err.Error() != "无法连接蜂巢论坛，请检查 DNS、IPv4 网络和代理设置" {
		t.Errorf("连接错误文案异常: %v", err)
	}
	if calls != 3 {
		t.Errorf("GET 应重试 3 次，实际=%d", calls)
	}
	if len(slept) != 2 || slept[0] != time.Second || slept[1] != 3*time.Second {
		t.Errorf("重试退避异常: %v", slept)
	}

	// 超时分类为读取超时（宿主 NetFetch 单次 20 秒，未拆分建连/读取）。
	host2 := newFakeHost()
	host2.setNetHandler(func(ctx context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return nil, errors.New(`Get "https://x": context deadline exceeded`)
	})
	p2 := newTestPlugin(t, host2, cfgWith(map[string]any{"api_key": testAPIKey}))
	p2.sleepFn = func(time.Duration) {}
	_, err2 := p2.forumRequest(context.Background(), "GET", pathMe, nil)
	if err2 == nil || !strings.Contains(err2.Error(), "等待蜂巢论坛响应超时") || !strings.Contains(err2.Error(), "宿主 NetFetch 单次超时 20 秒") {
		t.Errorf("读取超时文案异常: %v", err2)
	}

	// 非幂等 POST 不重试。
	host3 := newFakeHost()
	calls3 := 0
	host3.setNetHandler(func(ctx context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		calls3++
		return nil, errors.New("dial tcp: connection refused")
	})
	p3 := newTestPlugin(t, host3, cfgWith(map[string]any{"api_key": testAPIKey}))
	_, err3 := p3.forumRequest(context.Background(), "POST", pathNotificationWebhook, map[string]any{"url": "x"})
	if err3 == nil {
		t.Fatal("POST 失败应报错")
	}
	if calls3 != 1 {
		t.Errorf("非幂等 POST 不应重试，实际请求=%d", calls3)
	}

	// 宿主权限拒绝不重试，直接返回宿主网关错误。
	host4 := newFakeHost()
	calls4 := 0
	host4.setNetHandler(func(ctx context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		calls4++
		return nil, fmt.Errorf("%w: 缺少 net:fetch", pluginsdk.ErrForbidden)
	})
	p4 := newTestPlugin(t, host4, cfgWith(map[string]any{"api_key": testAPIKey}))
	_, err4 := p4.forumRequest(context.Background(), "GET", pathMe, nil)
	if err4 == nil || !strings.Contains(err4.Error(), "蜂巢 API 请求被宿主能力网关拒绝") {
		t.Errorf("宿主权限错误文案异常: %v", err4)
	}
	if calls4 != 1 {
		t.Errorf("宿主权限错误不应重试，实际=%d", calls4)
	}
}

// TestAPIPutViaNetFetch 验证 #539：PUT（快照/通知配置）完全经宿主 NetFetch 发送，
// 请求带 body、FollowRedirects=false（对齐上游 allow_redirects=False）、UseProxy 透传，
// 请求头/Request-Id/超时与其它方法一致；不再存在插件直连回退。
func TestAPIPutViaNetFetch(t *testing.T) {
	var got []pluginsdk.NetFetchRequest
	host := newFakeHost()
	host.setNetHandler(func(ctx context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		got = append(got, req)
		return jsonFetchResponse(200, map[string]any{"code": 0, "data": map[string]any{"siteCount": 3}}), nil
	})
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey, "use_proxy": true}))
	data, err := p.forumRequest(context.Background(), "PUT", pathSnapshot, map[string]any{"schemaVersion": 2, "sites": []any{}})
	if err != nil {
		t.Fatalf("PUT 经宿主 NetFetch 应成功: %v", err)
	}
	if safeNonnegativeInt(data["siteCount"]) != 3 {
		t.Errorf("data=%v", data)
	}
	if len(got) != 1 {
		t.Fatalf("NetFetch 调用次数=%d，期望 1", len(got))
	}
	req := got[0]
	if req.Method != "PUT" || req.URL != "https://fengchao.test"+pathSnapshot {
		t.Errorf("PUT 请求异常: %s %s", req.Method, req.URL)
	}
	if req.FollowRedirects == nil || *req.FollowRedirects {
		t.Errorf("PUT 必须显式 FollowRedirects=false（上游 allow_redirects=False）: %v", req.FollowRedirects)
	}
	if !req.UseProxy {
		t.Error("use_proxy=true 必须透传到 PUT 请求（v1.0.17 NetFetch 对 PUT 也生效）")
	}
	if req.TimeoutSeconds != netFetchTimeoutSeconds {
		t.Errorf("TimeoutSeconds=%d，期望 %d", req.TimeoutSeconds, netFetchTimeoutSeconds)
	}
	wantHeaders := map[string]string{
		"Authorization":               "Bearer " + testAPIKey,
		"Content-Type":                "application/json",
		"Accept":                      "application/json",
		"User-Agent":                  "MoviePilot-FengchaoSignin/" + pluginVersion,
		"X-MoviePilot-Instance-Id":    testInstanceID,
		"X-MoviePilot-Plugin-Version": pluginVersion,
		"X-MoviePilot-Version":        "1.0.17",
	}
	for k, v := range wantHeaders {
		if req.Headers[k] != v {
			t.Errorf("header %s=%q，期望 %q", k, req.Headers[k], v)
		}
	}
	if !strings.HasPrefix(req.Headers["X-MoviePilot-Request-Id"], testInstanceID+"-") {
		t.Errorf("PUT 请求缺少 Request-Id: %q", req.Headers["X-MoviePilot-Request-Id"])
	}
	body := decodeMap(t, req.Body)
	if safeNonnegativeInt(body["schemaVersion"]) != 2 {
		t.Errorf("PUT 请求体异常: %v", body)
	}
}

// TestAPIHandles3xxWithoutRedirect 验证 #539 请求级 FollowRedirects=false：
// 宿主 NetFetch 直接返回 3xx；插件按上游 allow_redirects=False 语义把它当作最终响应处理，
// 不会自行跟随重定向（非 JSON 3xx 走非 JSON 错误，并按 PUT 可重试策略重试；JSON 3xx 直接解析）。
func TestAPIHandles3xxWithoutRedirect(t *testing.T) {
	calls := 0
	host := newFakeHost()
	host.setNetHandler(func(ctx context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		calls++
		if req.FollowRedirects == nil || *req.FollowRedirects {
			t.Errorf("请求必须显式 FollowRedirects=false: %v", req.FollowRedirects)
		}
		return &pluginsdk.NetFetchResponse{
			StatusCode:  http.StatusFound,
			ContentType: "text/html",
			Headers:     map[string]string{"Location": "https://elsewhere.example/target"},
			Body:        "<html>moved</html>",
		}, nil
	})
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	p.sleepFn = func(time.Duration) {}
	_, err := p.forumRequest(context.Background(), "PUT", pathSnapshot, map[string]any{"a": 1})
	if err == nil {
		t.Fatal("302 且响应体非 JSON 应返回错误")
	}
	for _, want := range []string{"蜂巢论坛网关返回非 JSON 响应", "HTTP 302", "Content-Type=text/html"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("3xx 非 JSON 错误缺少 %q: %v", want, err)
		}
	}
	// PUT 可重试：302 非 JSON 按上游语义重试 2 次（共 3 次请求），期间不会跟随 Location。
	if calls != 1+len(apiTransportRetryDelays) {
		t.Errorf("PUT 3xx 非 JSON 请求次数=%d，期望 %d", calls, 1+len(apiTransportRetryDelays))
	}

	// 3xx 带合法 JSON 响应时视为最终响应直接处理（不重试、不跟随）。
	jsonCalls := 0
	hostJSON := newFakeHost()
	hostJSON.setNetHandler(func(ctx context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		jsonCalls++
		return jsonFetchResponse(http.StatusFound, map[string]any{"code": 0, "data": map[string]any{"ok": true}}), nil
	})
	pJSON := newTestPlugin(t, hostJSON, cfgWith(map[string]any{"api_key": testAPIKey}))
	data, err := pJSON.forumRequest(context.Background(), "PUT", pathSnapshot, map[string]any{"a": 1})
	if err != nil || data["ok"] != true {
		t.Errorf("3xx JSON 响应应被直接处理: data=%v err=%v", data, err)
	}
	if jsonCalls != 1 {
		t.Errorf("3xx JSON 不应重试/跟随，实际请求次数=%d", jsonCalls)
	}
}

// TestAPIPutDoesNotFallbackToDirect 验证已移除 PUT 直连回退：
// 宿主 NetFetch 返回任何错误（包括旧宿主的方法限制文案）都直接作为传输错误处理与重试，不再尝试插件直连。
func TestAPIPutDoesNotFallbackToDirect(t *testing.T) {
	calls := 0
	host := newFakeHost()
	host.setNetHandler(func(ctx context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		calls++
		return nil, errors.New("宿主返回错误 (502): 仅支持 GET/POST 方法，拒绝 PUT")
	})
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	var slept []time.Duration
	p.sleepFn = func(d time.Duration) { slept = append(slept, d) }
	_, err := p.forumRequest(context.Background(), "PUT", pathSnapshot, map[string]any{"a": 1})
	if err == nil || err.Error() != "无法连接蜂巢论坛，请检查 DNS、IPv4 网络和代理设置" {
		t.Errorf("宿主方法错误应作为传输错误返回: %v", err)
	}
	if calls != 1+len(apiTransportRetryDelays) {
		t.Errorf("PUT 传输错误应按可重试语义调用 NetFetch 3 次，实际=%d", calls)
	}
	if len(slept) != 2 || slept[0] != time.Second || slept[1] != 3*time.Second {
		t.Errorf("PUT 重试退避异常: %v", slept)
	}
}

// TestAPIPutRetryableViaNetFetch 验证 PUT 5xx + Retry-After 仍经 NetFetch 重试且复用 Request-Id。
func TestAPIPutRetryableViaNetFetch(t *testing.T) {
	attempts := 0
	var reqIDs []string
	host := newFakeHost()
	host.setNetHandler(func(ctx context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		attempts++
		reqIDs = append(reqIDs, req.Headers["X-MoviePilot-Request-Id"])
		if attempts == 1 {
			return &pluginsdk.NetFetchResponse{
				StatusCode:  http.StatusServiceUnavailable,
				ContentType: "application/json",
				Headers:     map[string]string{"Retry-After": "2", "X-Request-Id": "req-put-1"},
				Body:        `{"message":"busy"}`,
			}, nil
		}
		return jsonFetchResponse(200, map[string]any{"code": 0, "data": map[string]any{"ok": true}}), nil
	})
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	var slept []time.Duration
	p.sleepFn = func(d time.Duration) { slept = append(slept, d) }
	if _, err := p.forumRequest(context.Background(), "PUT", pathSnapshot, map[string]any{"a": 1}); err != nil {
		t.Fatalf("PUT 重试后应成功: %v", err)
	}
	if attempts != 2 {
		t.Errorf("尝试次数=%d", attempts)
	}
	if len(slept) != 1 || slept[0] != 2*time.Second {
		t.Errorf("按 Retry-After 重试等待异常: %v", slept)
	}
	if len(reqIDs) != 2 || reqIDs[0] == "" || reqIDs[0] != reqIDs[1] {
		t.Errorf("PUT 重试必须复用同一 Request-Id: %v", reqIDs)
	}
}

func TestAPITimeoutSecondsBound(t *testing.T) {
	var gotTimeout int
	router := newForumRouter()
	router.onFunc("GET", pathMe, func(req pluginsdk.NetFetchRequest) (int, map[string]string, string) {
		gotTimeout = req.TimeoutSeconds
		return 200, nil, `{"data":{}}`
	})
	host := newFakeHost()
	host.setNetHandler(router.handler())
	p := newTestPlugin(t, host, cfgWith(map[string]any{"api_key": testAPIKey}))
	if _, err := p.forumRequest(context.Background(), "GET", pathMe, nil); err != nil {
		t.Fatal(err)
	}
	if gotTimeout != netFetchTimeoutSeconds {
		t.Errorf("NetFetch TimeoutSeconds=%d，期望 %d", gotTimeout, netFetchTimeoutSeconds)
	}
}
