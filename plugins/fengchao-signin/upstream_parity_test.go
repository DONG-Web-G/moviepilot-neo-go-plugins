package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 与 madrays v3.1.10 上游纯函数/分支差分对拍后固化的回归用例（mock HostClient，不触外网）。

func TestUpstreamParityAPIRequestRetryableMethodCaseNoTrim(t *testing.T) {
	// 上游 `str(method or "").upper()` 不 strip 空白。
	if apiRequestIsRetryable(" post ", "/api/integrations/moviepilot/v1/check-in") {
		t.Fatal("含首尾空白的 POST 不应判定为幂等可重放")
	}
	if !apiRequestIsRetryable("post", "/api/integrations/moviepilot/v1/check-in") {
		t.Fatal("check-in POST 小写应判定为可重放")
	}
	if !apiRequestIsRetryable("get", "/any") || !apiRequestIsRetryable("PUT", "/any") {
		t.Fatal("GET/PUT 不区分大小写均可重放")
	}
	if apiRequestIsRetryable("POST", "/other") {
		t.Fatal("非 check-in 的 POST 不可重放")
	}
}

func TestUpstreamParityForumRequestMessageKeepsWhitespace(t *testing.T) {
	cases := []struct {
		msg  any
		want string
	}{
		{"  自定义业务错误  ", "  自定义业务错误  "},
		{" ", " "},
		{"", "论坛 API 请求失败（HTTP 400）"},
		{nil, "论坛 API 请求失败（HTTP 400）"},
	}
	for _, tc := range cases {
		host := newFakeHost()
		p := NewPlugin()
		p.host = host
		p.loc = time.UTC
		p.cfg = DefaultConfig()
		p.cfg.APIKey = "k"
		p.instanceIDValue = "12345678-1234-4234-8234-123456789012"
		p.apiBaseOverride = "https://fengchao.test"
		p.sleepFn = func(time.Duration) {}
		p.randFloat = func() float64 { return 0 }
		host.setNetHandler(func(_ context.Context, _ pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
			body, _ := json.Marshal(map[string]any{"code": 1, "message": tc.msg})
			return &pluginsdk.NetFetchResponse{StatusCode: 400, ContentType: "application/json", Body: string(body)}, nil
		})
		_, err := p.forumRequest(context.Background(), "GET", "/api/integrations/moviepilot/v1/me", nil)
		if err == nil || err.Error() != tc.want {
			t.Fatalf("message=%#v 得到错误 %v，期望 %q", tc.msg, err, tc.want)
		}
	}
}

func TestUpstreamParityCacheCheckinEmptySummarySynthesizes(t *testing.T) {
	host := newFakeHost()
	p := NewPlugin()
	p.host = host
	p.loc = time.UTC
	p.now = func() time.Time { return time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC) }
	p.lastStatus = map[string]any{
		"account": map[string]any{"username": "alice", "recentCheckIns": []any{
			map[string]any{"date": "2026-12-31", "reward": float64(1), "isMakeUp": false},
			map[string]any{"date": "2026-12-30", "reward": float64(5), "isMakeUp": false},
		}},
	}
	// 上游 `if not summary:` 对空 dict 也生成兜底摘要。
	p.cacheCheckinResult(context.Background(), map[string]any{
		"date": "2026-12-31", "reward": 20, "currentStreak": 0, "maxStreak": 0, "checkIn": map[string]any{},
	})
	summary, ok := p.lastStatus["checkIn"].(map[string]any)
	if !ok || summary["checkedInToday"] != true {
		t.Fatalf("空 checkIn 未生成兜底摘要: %#v", p.lastStatus["checkIn"])
	}
	if safeNonnegativeInt(summary["todayReward"]) != 20 || summary["todayIsMakeUp"] != false || summary["lastCheckInDate"] != "2026-12-31" {
		t.Fatalf("兜底摘要字段不符: %#v", summary)
	}
	acc := p.lastStatus["account"].(map[string]any)
	rows := asMapSlice(acc["recentCheckIns"])
	if len(rows) != 2 || rows[0]["date"] != "2026-12-31" || safeNonnegativeInt(rows[0]["reward"]) != 20 {
		t.Fatalf("recentCheckIns 去重插入不符: %#v", rows)
	}
}

func TestUpstreamParityWebhookParamLengthCountsRunes(t *testing.T) {
	host := newFakeHost()
	p := NewPlugin()
	p.host = host
	p.cfg = DefaultConfig()
	p.cfg.WebhookEnabled = false // 长度门通过后才进入启用态校验（503）

	// 36 个中文字符（108 字节）+ 64 个 é（128 字节）：FastAPI 按字符数判合法 → 进入 503。
	status, body := p.handleForumWebhook(context.Background(), webhookRequest{
		Instance: strings.Repeat("中", 36),
		Token:    strings.Repeat("é", 64),
		Body:     []byte(`{"event":"integration.webhook.test"}`),
	})
	if status != 503 || body["detail"] != "蜂巢论坛通知未启用" {
		t.Fatalf("多字节 36/64 字符参数应通过长度校验返回 503，实际 %d %#v", status, body)
	}

	// 35 个字符（即使字节数 >= 36）仍按字符数判非法 → 422。
	status2, _ := p.handleForumWebhook(context.Background(), webhookRequest{
		Instance: strings.Repeat("中", 12), // 36 字节但 12 字符
		Token:    strings.Repeat("a", 64),
	})
	if status2 != 422 {
		t.Fatalf("12 字符 instance 应返回 422，实际 %d", status2)
	}
}

func TestUpstreamParityPyStrJSONNumberAndSafeBonus(t *testing.T) {
	dec := func(raw string) any {
		d := json.NewDecoder(bytes.NewBufferString(raw))
		d.UseNumber()
		var v any
		if err := d.Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct{ raw, want string }{
		{"5.50", "5.5"},
		{"1.0000", "1.0"},
		{"1e3", "1000.0"},
		{"1e-5", "1e-05"},
		{"123", "123"},
	} {
		if got := pyStr(dec(tc.raw)); got != tc.want {
			t.Errorf("pyStr(%s)=%q, want %q", tc.raw, got, tc.want)
		}
		if got := safeBonus(dec(tc.raw)); got != tc.want && tc.raw != "1e-5" {
			t.Errorf("safeBonus(%s)=%q, want %q", tc.raw, got, tc.want)
		}
	}
	// 上游 str(1e-5) = "1e-05" 不匹配 Decimal 正则可接受格式 → "0"。
	if got := safeBonus(dec("1e-5")); got != "0" {
		t.Errorf("safeBonus(1e-5)=%q, want 0", got)
	}
}

func TestUpstreamParityFormatISOFalsyOnlyEmpty(t *testing.T) {
	if got := formatISO(" ", time.UTC); got != " " {
		t.Errorf("formatISO(' ') 上游按非空字符串进入截断分支应为空格，实际 %q", got)
	}
	if got := formatISO("", time.UTC); got != "—" {
		t.Errorf("formatISO('') 应为 —，实际 %q", got)
	}
	if got := formatISO(nil, time.UTC); got != "—" {
		t.Errorf("formatISO(nil) 应为 —，实际 %q", got)
	}
}
