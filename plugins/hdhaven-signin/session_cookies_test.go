package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

type seqCookieHost struct {
	*casMockHost
	qmu   sync.Mutex
	queue []*pluginsdk.NetFetchResponse
	reqs  []pluginsdk.NetFetchRequest
}

func (m *seqCookieHost) NetFetch(_ context.Context, req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
	m.qmu.Lock()
	defer m.qmu.Unlock()
	m.reqs = append(m.reqs, req)
	if len(m.queue) == 0 {
		return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: "{}"}, nil
	}
	r := m.queue[0]
	m.queue = m.queue[1:]
	return r, nil
}

func newSeqCookiePlugin(t *testing.T, cookie string, queue []*pluginsdk.NetFetchResponse) (*Plugin, *seqCookieHost) {
	t.Helper()
	p, _ := newTestPlugin(t, map[string]any{"enabled": true, "cookie": cookie, "server": "https://hdhaven.com"}, time.Now())
	h := &seqCookieHost{casMockHost: newCASMockHost(map[string]any{}), queue: queue}
	p.mu.Lock()
	p.host = h
	p.mu.Unlock()
	return p, h
}

func TestHDHavenSessionCookiesAbsorbAndMerge(t *testing.T) {
	queue := []*pluginsdk.NetFetchResponse{
		{StatusCode: 200, Body: "{}", SetCookies: []string{
			"cf_clearance=new-cf; Path=/; Secure",
			"extra=hello%20world; Expires=Wed, 21 Oct 2027 07:28:00 GMT; HttpOnly",
			"tmp=session-only; Path=/",
			"invalid_entry",
			"=emptyname",
		}},
		{StatusCode: 200, Body: "{}", SetCookies: []string{"tmp=; Max-Age=0; Path=/"}},
		{StatusCode: 200, Body: "{}", SetCookies: []string{"extra=; Expires=Thu, 01 Jan 1970 00:00:00 GMT; Path=/"}},
	}
	p, h := newSeqCookiePlugin(t, "hdh_session=base; cf_clearance=old", queue)
	cfg := p.currentConfig()

	_, _, _, _, aerr := p.netRequestFull(context.Background(), cfg, "GET", "/api/auth/me", "")
	if aerr != nil {
		t.Fatal(aerr)
	}
	_, _, _, _, _ = p.netRequestFull(context.Background(), cfg, "GET", "/api/auth/me", "")
	_, _, _, _, _ = p.netRequestFull(context.Background(), cfg, "GET", "/api/auth/me", "")
	got := p.cookieHeaderWithSession(cfg)
	// 第 3 次请求已删除 tmp，extra 尚未删除；直接检查第 2 次发出的 Cookie 与最终状态。
	if !strings.Contains(h.reqs[1].Headers["Cookie"], "cf_clearance=new-cf") ||
		!strings.Contains(h.reqs[1].Headers["Cookie"], "extra=hello%20world") ||
		!strings.Contains(h.reqs[1].Headers["Cookie"], "tmp=session-only") {
		t.Fatalf("第 2 次请求应携带吸收后的会话 Cookie: %q", h.reqs[1].Headers["Cookie"])
	}
	if strings.Contains(h.reqs[2].Headers["Cookie"], "tmp=") {
		t.Fatalf("Max-Age=0 删除后会话 Cookie 不应再携带 tmp: %q", h.reqs[2].Headers["Cookie"])
	}
	if strings.Contains(got, "extra=") {
		t.Fatalf("1970 Expires（含逗号属性）删除后会话 Cookie 不应再携带 extra: %q", got)
	}
	if !strings.Contains(got, "hdh_session=base") || strings.Contains(got, "cf_clearance=old") {
		t.Fatalf("基础 Cookie 与会话覆盖关系异常: %q", got)
	}
	for _, r := range h.reqs {
		if !r.IncludeResponseCookies {
			t.Fatal("必须显式 opt-in IncludeResponseCookies 以接收 SetCookies")
		}
	}
}

func TestHDHavenSessionCookieScopeResetAndStaleDrop(t *testing.T) {
	p, _ := newSeqCookiePlugin(t, "hdh_session=old-cfg", nil)
	cfgOld := p.currentConfig()
	p.cookieHeaderWithSession(cfgOld)
	p.absorbSessionCookies(cfgOld, []string{"rotated=should-not-leak; Path=/"})

	cfgNew := cfgOld
	cfgNew.Cookie = "hdh_session=new-cfg"
	gotNew := p.cookieHeaderWithSession(cfgNew)
	if strings.Contains(gotNew, "rotated=") || !strings.Contains(gotNew, "hdh_session=new-cfg") {
		t.Fatalf("切换配置 Cookie 后旧会话 Cookie 必须清空: %q", gotNew)
	}
	// 模拟旧配置在途请求晚到吸收响应：scope 已切到 cfgNew，应直接丢弃。
	p.absorbSessionCookies(cfgOld, []string{"stale=late-response; Path=/"})
	gotAfterStale := p.cookieHeaderWithSession(cfgNew)
	if strings.Contains(gotAfterStale, "stale=") || strings.Contains(gotAfterStale, "rotated=") {
		t.Fatalf("旧配置晚到响应不得污染新会话: %q", gotAfterStale)
	}
}

func TestHDHavenRedirect3xxShowsSafeLocationAndAbsorbsCookies(t *testing.T) {
	queue := []*pluginsdk.NetFetchResponse{
		{
			StatusCode:  302,
			ContentType: "text/html",
			Location:    "https://www.hdhaven.com/login?token=secret123&passkey=pk#frag",
			SetCookies:  []string{"redirect_seen=1; Path=/"},
			Headers:     map[string]string{"Content-Type": "text/html"},
			Body:        "",
		},
	}
	p, h := newSeqCookiePlugin(t, "hdh_session=abc", queue)
	_, aerr := p.getAccount(context.Background(), p.currentConfig())
	if aerr == nil {
		t.Fatal("302 应返回错误")
	}
	if !strings.Contains(aerr.Msg, "Location：https://www.hdhaven.com/login") {
		t.Fatalf("错误提示应包含清洗后的跳转目标: %s", aerr.Msg)
	}
	if strings.Contains(aerr.Msg, "secret123") || strings.Contains(aerr.Msg, "token=") || strings.Contains(aerr.Msg, "passkey=") || strings.Contains(aerr.Msg, "frag") {
		t.Fatalf("Location 中的 query/fragment 敏感参数必须剥离: %s", aerr.Msg)
	}
	if aerr.isRetryable() {
		t.Fatal("3xx 重定向错误不可盲目重试")
	}
	if got := p.cookieHeaderWithSession(p.currentConfig()); !strings.Contains(got, "redirect_seen=1") {
		t.Fatalf("302 响应的 Set-Cookie 也应被会话吸收: %q", got)
	}
	_ = h
}

func TestIsSessionCookieDeletionUpstreamParity(t *testing.T) {
	cases := []struct {
		val, attrs string
		want       bool
	}{
		{"abc", "max-age=0", false},
		{"", "path=/; max-age=0", true},
		{"", "expires=thu, 01 jan 1970 00:00:00 gmt", true},
		{"", "expires=thu, 01 jan 1970 00:00:00 +0000", true},
		{"", "expires=wed, 21 oct 2027 07:28:00 gmt", false},
	}
	for _, tc := range cases {
		if got := isSessionCookieDeletion(tc.val, tc.attrs); got != tc.want {
			t.Fatalf("isSessionCookieDeletion(%q,%q)=%v want %v", tc.val, tc.attrs, got, tc.want)
		}
	}
}
