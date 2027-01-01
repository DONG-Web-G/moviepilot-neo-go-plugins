package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestMeowDNSFailureRetriesAndRecovers(t *testing.T) {
	now, _ := fixedClock(t)
	orig := meowDNSRetryBackoff
	meowDNSRetryBackoff = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { meowDNSRetryBackoff = orig })

	p, host := newReadyPlugin(t, nil, now)
	calls := 0
	host.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		calls++
		if calls <= 2 {
			return nil, fmt.Errorf("%w: 解析外网目标域名失败: api.chuckfang.com", pluginsdk.ErrPolicyBlocked)
		}
		return &pluginsdk.NetFetchResponse{StatusCode: 200, ContentType: "application/json", Body: `{"status":200,"data":true,"msg":"ok"}`}, nil
	}
	cfg := p.config()
	card := buildCard(cfg, RenderInput{Title: "订阅命中并推送下载", Text: "我们生活在南京 S01E04", Category: "订阅"})
	out := p.deliverCard(context.Background(), cfg, card, false)
	if !out.OK || calls != 3 {
		t.Fatalf("DNS failure should retry and succeed on 3rd try: ok=%v calls=%d detail=%s", out.OK, calls, out.Detail)
	}
}

func TestMeowDNSFailureGivesUpWithAccurateMessage(t *testing.T) {
	now, _ := fixedClock(t)
	orig := meowDNSRetryBackoff
	meowDNSRetryBackoff = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { meowDNSRetryBackoff = orig })

	p, host := newReadyPlugin(t, nil, now)
	calls := 0
	host.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		calls++
		return nil, fmt.Errorf("%w: 解析外网目标域名失败: api.chuckfang.com", pluginsdk.ErrPolicyBlocked)
	}
	cfg := p.config()
	card := buildCard(cfg, RenderInput{Title: "订阅命中并推送下载", Text: "test", Category: "订阅"})
	out := p.deliverCard(context.Background(), cfg, card, false)
	if out.OK || calls != 3 {
		t.Fatalf("persistent DNS failure must stop after initial+2 retries (3 calls): ok=%v calls=%d", out.OK, calls)
	}
	if !strings.Contains(out.Detail, "域名解析失败") || strings.Contains(out.Detail, "内网 IP、本机") {
		t.Fatalf("DNS failure detail must not misreport internal IP block: %s", out.Detail)
	}
}

func TestMeowRealSSRFBlockDoesNotRetry(t *testing.T) {
	now, _ := fixedClock(t)
	p, host := newReadyPlugin(t, nil, now)
	calls := 0
	host.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		calls++
		return nil, fmt.Errorf("%w: SSRF 安全策略拦截：禁止访问本机或内网域名", pluginsdk.ErrPolicyBlocked)
	}
	cfg := p.config()
	card := buildCard(cfg, RenderInput{Title: "t", Text: "x", Category: "订阅"})
	out := p.deliverCard(context.Background(), cfg, card, false)
	if out.OK || out.Uncertain || calls != 1 || !strings.Contains(out.Detail, "禁止访问本机或内网") {
		t.Fatalf("real SSRF must fail once without retry: ok=%v uncertain=%v calls=%d detail=%s", out.OK, out.Uncertain, calls, out.Detail)
	}
}
