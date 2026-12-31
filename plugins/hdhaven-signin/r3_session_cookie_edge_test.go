package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 第三轮复核：3xx Location 安全日志必须同时剥离 userinfo/query/fragment，并对 Cookie 敏感值脱敏。
func TestSafeRedirectLocationStripsUserInfoQueryFragmentAndRedactsCookie(t *testing.T) {
	got := safeRedirectLocationForLog("https://user:pass@www.hdhaven.com/login?token=secret123&passkey=pk#frag", "hdh_session=hdhSuperSecretValue")
	if got != "https://www.hdhaven.com/login" {
		t.Fatalf("跳转地址应仅保留 scheme/host/path，实际 %q", got)
	}
	for _, leak := range []string{"user", "pass", "secret123", "token=", "passkey", "frag"} {
		if strings.Contains(got, leak) {
			t.Fatalf("跳转地址泄漏敏感片段 %q: %q", leak, got)
		}
	}
	// Location 路径里回显了配置 Cookie 值时同样必须脱敏。
	redacted := safeRedirectLocationForLog("https://www.hdhaven.com/login/hdhSuperSecretValue", "hdh_session=hdhSuperSecretValue")
	if strings.Contains(redacted, "hdhSuperSecretValue") {
		t.Fatalf("Location 中的 Cookie 值必须脱敏: %q", redacted)
	}
	if safeRedirectLocationForLog("", "hdh_session=x") != "" {
		t.Fatal("空 Location 应返回空串")
	}
	// 相对路径 Location 仅剥离 query/fragment。
	if rel := safeRedirectLocationForLog("/login?next=%2F&token=abc", "hdh_session=x"); rel != "/login" {
		t.Fatalf("相对 Location 清洗异常: %q", rel)
	}
}

// 上游 _request_once 对任何状态码的响应都先吸收 Set-Cookie；4xx/5xx 与删除语义同样生效。
func TestAbsorbSessionCookiesOn4xx5xxAndDeletionSemantics(t *testing.T) {
	queue := []*pluginsdk.NetFetchResponse{
		{StatusCode: 401, Body: `{"message":"unauthorized"}`, SetCookies: []string{"cf_clearance=rotated-on-401; Path=/; Secure"}},
		{StatusCode: 503, Body: `{"message":"busy"}`, SetCookies: []string{"cf_clearance=; Max-Age=0; Path=/"}},
		{StatusCode: 500, Body: `{}`, SetCookies: []string{"extra=; Expires=Thu, 01 Jan 1970 00:00:00 GMT; Path=/"}},
	}
	p, h := newSeqCookiePlugin(t, "hdh_session=base; cf_clearance=old; extra=keep", queue)
	cfg := p.currentConfig()

	if _, aerr := p.getAccount(context.Background(), cfg); aerr == nil || aerr.Kind != errKindSessionExpired {
		t.Fatalf("401 应归类为会话失效，实际 %+v", aerr)
	}
	if got := h.reqs[0].Headers["Cookie"]; !strings.Contains(got, "cf_clearance=old") || !strings.Contains(got, "extra=keep") {
		t.Fatalf("首个请求应携带配置 Cookie: %q", got)
	}
	// 第二次（503）请求应已带上 401 响应吸收的新 cf_clearance。
	if _, aerr := p.getAccount(context.Background(), cfg); aerr == nil || aerr.Status != 503 {
		t.Fatalf("503 应透传为 5xx 分类错误，实际 %+v", aerr)
	}
	if got := h.reqs[1].Headers["Cookie"]; !strings.Contains(got, "cf_clearance=rotated-on-401") {
		t.Fatalf("401 响应的 Set-Cookie 也应先被吸收: %q", got)
	}
	// 第三次（500）请求：503 响应的 Max-Age=0 删除会话键后，Cookie 头退回配置原值（与上游 _cookie_header 一致）。
	_, _ = p.getAccount(context.Background(), cfg)
	if got := h.reqs[2].Headers["Cookie"]; strings.Contains(got, "rotated-on-401") || !strings.Contains(got, "cf_clearance=old") {
		t.Fatalf("Max-Age=0 删除会话键后应回退配置 Cookie: %q", got)
	}
	// 500 响应的 1970 Expires 删除同样生效；配置侧 extra=keep 不受会话删除影响。
	final := p.cookieHeaderWithSession(cfg)
	if final != "hdh_session=base; cf_clearance=old; extra=keep" {
		t.Fatalf("会话删除不应影响配置 Cookie，最终头异常: %q", final)
	}
}

// mergeCookieHeader 对齐上游 _cookie_header：配置 Cookie 按键去重（后者覆盖值、保留首次位置），
// 会话 Cookie 覆盖同键值并把新键追加在末尾；值内 "=" 完整保留。
func TestMergeCookieHeaderParityWithUpstream(t *testing.T) {
	session := map[string]string{"cf_clearance": "new", "fresh": "a=b==", "empty": ""}
	order := []string{"cf_clearance", "fresh", "empty"}
	got := mergeCookieHeader(" hdh_session=base==; cf_clearance=old; dup=1; dup=2 ", session, order)
	want := "hdh_session=base==; cf_clearance=new; dup=2; fresh=a=b==; empty="
	if got != want {
		t.Fatalf("合并结果与上游语义不一致:\n got=%q\nwant=%q", got, want)
	}
	if mergeCookieHeader("", nil, nil) != "" {
		t.Fatal("空配置且无会话 Cookie 时应返回空头")
	}
}

// 配置 Cookie/站点切换后旧会话立即失效；同一站点仅 Cookie 空白变化不影响 scope 判定。
func TestSessionCookieScopeTracksServerAndCookie(t *testing.T) {
	cfg := Config{Server: "https://hdhaven.com", Cookie: "hdh_session=a"}
	base := sessionCookieScopeOf(cfg)
	if got := sessionCookieScopeOf(Config{Server: "https://hdhaven.com/", Cookie: " hdh_session=a "}); got != base {
		t.Fatalf("规范化后等价的站点/Cookie 应得到相同 scope")
	}
	if sessionCookieScopeOf(Config{Server: "https://www.hdhaven.com", Cookie: "hdh_session=a"}) == base {
		t.Fatal("站点变更必须改变 scope")
	}
	if sessionCookieScopeOf(Config{Server: "https://hdhaven.com", Cookie: "hdh_session=b"}) == base {
		t.Fatal("Cookie 变更必须改变 scope")
	}
}

// 会话 Cookie 只保存在进程内存，不应随 KV/状态落盘或出现在面板状态输出中。
func TestSessionCookiesNeverLeakIntoStateOrKV(t *testing.T) {
	queue := []*pluginsdk.NetFetchResponse{
		{StatusCode: 200, Body: `{"nickname":"n","points":1}`, SetCookies: []string{"secret_session=must-not-persist; Path=/"}},
	}
	p, _ := newSeqCookiePlugin(t, "hdh_session=abc", queue)
	if _, aerr := p.getAccount(context.Background(), p.currentConfig()); aerr != nil {
		t.Fatalf("getAccount 失败: %v", aerr)
	}
	rawBytes, err := json.Marshal(p.panelStateJSON(context.Background()))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	raw := string(rawBytes)
	if strings.Contains(raw, "must-not-persist") || strings.Contains(raw, "secret_session") {
		t.Fatalf("面板状态不得回显会话 Cookie: %s", raw)
	}
	// 当前配置 Cookie 头确实带上了新会话键（证明吸收成功，同时内存态不落盘）。
	if got := p.cookieHeaderWithSession(p.currentConfig()); !strings.Contains(got, "secret_session=must-not-persist") {
		t.Fatalf("会话 Cookie 未生效: %q", got)
	}
}
