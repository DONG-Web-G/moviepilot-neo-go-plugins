package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func okBody() string { return `{"status":200,"data":true,"msg":"ok"}` }

func TestMeowEndpoint(t *testing.T) {
	got, err := meowEndpoint("https://api.chuckfang.com/", " 张三 ")
	if err != nil || got != "https://api.chuckfang.com/%E5%BC%A0%E4%B8%89" {
		t.Fatalf("endpoint = %q, err=%v", got, err)
	}
	got, err = meowEndpoint("https://api.chuckfang.com", "alice")
	if err != nil || got != "https://api.chuckfang.com/alice" {
		t.Fatalf("endpoint = %q, err=%v", got, err)
	}
	bad := [][2]string{
		{"https://api.chuckfang.com", ""},
		{"https://api.chuckfang.com", "a/b"},
		{"https://api.chuckfang.com", `a\b`},
		{"https://api.chuckfang.com", ".."},
		{"https://api.chuckfang.com", "."},
		{"https://api.chuckfang.com", "bad\x01nick"},
		{"ftp://api.chuckfang.com", "alice"},
		{"https://user:pass@api.chuckfang.com", "alice"},
		{"https://api.chuckfang.com?x=1", "alice"},
		{"not a url", "alice"},
	}
	for _, tc := range bad {
		if _, err := meowEndpoint(tc[0], tc[1]); err == nil {
			t.Errorf("meowEndpoint(%q, %q) 应报错", tc[0], tc[1])
		}
	}
}

func TestDeliverAcceptedAndRequestShape(t *testing.T) {
	now, _ := fixedClock(t)
	p, host := newReadyPlugin(t, nil, now)
	cfg := p.config()
	card := buildCard(cfg, RenderInput{Title: "通知标题", Text: "hello", Category: "插件"})
	out := p.deliverCard(context.Background(), cfg, card, true)
	if !out.OK || out.Uncertain || out.Tier != "full" || out.Code != 200 || out.Source != "业务码" || out.Mode != "纯文本" || out.Height != 0 || out.Detail != "OK" {
		t.Fatalf("推送结果异常: %+v", out)
	}
	if host.fetchCount() != 1 {
		t.Fatalf("应只请求一次，得到 %d", host.fetchCount())
	}
	req := host.lastFetch()
	if req.Method != "POST" || req.URL != "https://api.chuckfang.com/tester" || !req.UseProxy || req.TimeoutSeconds != 10 {
		t.Fatalf("请求形状异常: %+v", req)
	}
	if req.Headers["Content-Type"] != "application/json" || req.Headers["Accept"] != "application/json" {
		t.Fatalf("请求头异常: %+v", req.Headers)
	}
	if strings.Contains(req.URL, "msgType") {
		t.Fatalf("纯文本档位不应带 HTML 查询参数: %s", req.URL)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(req.Body), &body); err != nil {
		t.Fatalf("请求体不是合法 JSON: %v", err)
	}
	if body["title"] != "通知标题" || body["msg"] != "hello" || body["imgUrl"] != MPIcon || body["category"] != "插件" {
		t.Fatalf("请求体异常: %v", body)
	}
	if _, has := body["url"]; has {
		t.Fatalf("无链接时不应携带 url: %v", body)
	}
	h, st, _, _ := p.store.Snapshot()
	if len(h) != 1 || !h[0].OK || h[0].Mode != "纯文本" || st.Success != 1 || st.Failed != 0 {
		t.Fatalf("历史记录异常: %+v %+v", h, st)
	}
}

func TestDeliverHTMLCardQueryParams(t *testing.T) {
	now, _ := fixedClock(t)
	p, host := newReadyPlugin(t, nil, now)
	cfg := p.config()
	card := buildCard(cfg, RenderInput{Title: "图文", Text: "说明", Image: "https://cdn.example.com/p.jpg", Link: "https://www.themoviedb.org/movie/1", Category: "整理入库"})
	out := p.deliverCard(context.Background(), cfg, card, true)
	if !out.OK || out.Tier != "full" || out.Mode != "左图右文" || out.Height != card.HTMLHeight || out.Height <= 0 {
		t.Fatalf("推送结果异常: %+v", out)
	}
	req := host.lastFetch()
	u, err := url.Parse(req.URL)
	if err != nil {
		t.Fatal(err)
	}
	if u.Path != "/tester" || u.Query().Get("msgType") != "html" || u.Query().Get("htmlHeight") != fmt.Sprint(card.HTMLHeight) {
		t.Fatalf("查询参数异常: %s", req.URL)
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(req.Body), &body)
	if body["url"] != "https://www.themoviedb.org/movie/1" || body["category"] != "整理入库" {
		t.Fatalf("请求体异常: %v", body)
	}
	if msg, _ := body["msg"].(string); !strings.Contains(msg, "cdn.example.com/p.jpg") || !strings.Contains(msg, "<style>") {
		t.Fatalf("富文本卡片正文异常: %d", len(msg))
	}
}

func TestDeliver413DegradesAcrossTiers(t *testing.T) {
	now, _ := fixedClock(t)
	responses := []*pluginsdk.NetFetchResponse{
		{StatusCode: 413, Body: "payload too large"},
		{StatusCode: 200, Body: `{"status":413,"data":false,"msg":"too large"}`},
		{StatusCode: 200, Body: okBody()},
	}
	idx := 0
	p, host := newReadyPlugin(t, nil, now)
	host.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		if idx >= len(responses) {
			return responses[len(responses)-1], nil
		}
		r := responses[idx]
		idx++
		return r, nil
	}
	cfg := p.config()
	card := buildCard(cfg, RenderInput{Title: "图文", Text: "说明", Image: "https://cdn.example.com/p.jpg", Category: "插件"})
	if got := strings.Join(card.DeliveryTiers(), ","); got != "full,mini_html,compact" {
		t.Fatalf("测试前提 tiers 不符: %s", got)
	}
	out := p.deliverCard(context.Background(), cfg, card, true)
	if !out.OK || out.Tier != "compact" || out.Mode != "摘要纯文本" || out.Height != 0 || out.Code != 200 || out.Source != "业务码" {
		t.Fatalf("降级结果异常: %+v", out)
	}
	if host.fetchCount() != 3 {
		t.Fatalf("应经历 3 次请求，得到 %d", host.fetchCount())
	}
	fetches := host.fetches
	// 第 1 次：完整 HTML 卡片
	u1, _ := url.Parse(fetches[0].URL)
	if u1.Query().Get("msgType") != "html" || u1.Query().Get("htmlHeight") != fmt.Sprint(card.HTMLHeight) {
		t.Fatalf("第 1 档参数异常: %s", fetches[0].URL)
	}
	// 第 2 次：极简保图（HTTP 413 后重试）
	u2, _ := url.Parse(fetches[1].URL)
	if u2.Query().Get("msgType") != "html" || u2.Query().Get("htmlHeight") != fmt.Sprint(card.MiniHeight) {
		t.Fatalf("第 2 档参数异常: %s", fetches[1].URL)
	}
	var b2 map[string]any
	_ = json.Unmarshal([]byte(fetches[1].Body), &b2)
	if msg, _ := b2["msg"].(string); !strings.Contains(msg, "cdn.example.com/p.jpg") || strings.Contains(msg, "<table") {
		t.Fatalf("极简保图档位异常: %q", msg)
	}
	// 第 3 次：业务码 413 后重试 → 纯文本摘要
	u3, _ := url.Parse(fetches[2].URL)
	if u3.RawQuery != "" {
		t.Fatalf("摘要档位不应带查询参数: %s", fetches[2].URL)
	}
	var b3 map[string]any
	_ = json.Unmarshal([]byte(fetches[2].Body), &b3)
	if msg, _ := b3["msg"].(string); !strings.HasSuffix(msg, summarySuffix) {
		t.Fatalf("摘要档位内容异常: %q", msg)
	}
	// 每条通知只记录一次，记录最终档位
	h, st, _, _ := p.store.Snapshot()
	if len(h) != 1 || !h[0].OK || h[0].Tier != "compact" || h[0].Mode != "摘要纯文本" || h[0].Height != 0 || h[0].Title != "图文" {
		t.Fatalf("历史记录异常: %+v", h)
	}
	if st.Success != 1 || st.Failed != 0 {
		t.Fatalf("统计异常: %+v", st)
	}
	if out.Message() != "MeoW 已受理（纯文本摘要）" {
		t.Fatalf("提示文案异常: %q", out.Message())
	}
}

func TestDeliver413Exhausted(t *testing.T) {
	now, _ := fixedClock(t)
	p, host := newReadyPlugin(t, nil, now)
	host.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 413, Body: "too large"}, nil
	}
	cfg := p.config()
	card := buildCard(cfg, RenderInput{Title: "T", Text: "说明", Image: "https://cdn.example.com/p.jpg"})
	out := p.deliverCard(context.Background(), cfg, card, true)
	if out.OK || out.Uncertain {
		t.Fatalf("全部档位 413 应为明确失败: %+v", out)
	}
	if out.Tier != "compact" || !strings.Contains(out.Detail, "通知内容过长") || !strings.Contains(out.Detail, "HTTP 413") {
		t.Fatalf("最终失败信息异常: %+v", out)
	}
	if host.fetchCount() != 3 {
		t.Fatalf("应尝试全部 3 档，得到 %d", host.fetchCount())
	}
	_, st, _, _ := p.store.Snapshot()
	if st.Success != 0 || st.Failed != 1 {
		t.Fatalf("统计异常: %+v", st)
	}
}

func TestDeliverNon413Results(t *testing.T) {
	cases := []struct {
		name          string
		fetch         func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error)
		wantOK        bool
		wantUncertain bool
		wantDetail    []string
		wantFetches   int
	}{
		{
			name: "http 429 rate limit is definitive and not retried",
			fetch: func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
				return &pluginsdk.NetFetchResponse{StatusCode: 429, Body: "slow down"}, nil
			},
			wantDetail: []string{"已触发发送频率限制", "HTTP 429"}, wantFetches: 1,
		},
		{
			name: "http 500 is uncertain",
			fetch: func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
				return &pluginsdk.NetFetchResponse{StatusCode: 500, Body: "oops"}, nil
			},
			wantUncertain: true, wantDetail: []string{"未确认", "HTTP 500"}, wantFetches: 1,
		},
		{
			name: "http 408 is uncertain",
			fetch: func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
				return &pluginsdk.NetFetchResponse{StatusCode: 408}, nil
			},
			wantUncertain: true, wantDetail: []string{"未确认", "HTTP 408"}, wantFetches: 1,
		},
		{
			name: "http 404 nickname hint",
			fetch: func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
				return &pluginsdk.NetFetchResponse{StatusCode: 404}, nil
			},
			wantDetail: []string{"请检查昵称及设备注册", "HTTP 404"}, wantFetches: 1,
		},
		{
			name: "http 302 server hint",
			fetch: func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
				return &pluginsdk.NetFetchResponse{StatusCode: 302}, nil
			},
			wantDetail: []string{"请检查服务地址", "HTTP 302"}, wantFetches: 1,
		},
		{
			name: "invalid json response is uncertain",
			fetch: func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
				return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: "oops"}, nil
			},
			wantUncertain: true, wantDetail: []string{"响应格式异常"}, wantFetches: 1,
		},
		{
			name: "non-bool data is uncertain",
			fetch: func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
				return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"status":200,"data":"true"}`}, nil
			},
			wantUncertain: true, wantDetail: []string{"响应格式异常"}, wantFetches: 1,
		},
		{
			name: "business failure with data=false",
			fetch: func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
				return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"status":200,"data":false}`}, nil
			},
			wantDetail: []string{"请检查接收设备", "业务码 200"}, wantFetches: 1,
		},
		{
			name: "business 401 hint",
			fetch: func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
				return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"status":401,"data":false}`}, nil
			},
			wantDetail: []string{"请检查鉴权配置", "业务码 401"}, wantFetches: 1,
		},
		{
			name: "business 502 is uncertain",
			fetch: func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
				return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: `{"status":502,"data":false}`}, nil
			},
			wantUncertain: true, wantDetail: []string{"未确认", "业务码 502"}, wantFetches: 1,
		},
		{
			name: "transport error is uncertain",
			fetch: func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
				return nil, errors.New("context deadline exceeded")
			},
			wantUncertain: true, wantDetail: []string{"未确认，网络异常"}, wantFetches: 1,
		},
		{
			name: "policy blocked is definitive",
			fetch: func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
				return nil, fmt.Errorf("%w: ssrf", pluginsdk.ErrPolicyBlocked)
			},
			wantDetail: []string{"安全策略拒绝访问"}, wantFetches: 1,
		},
		{
			name: "forbidden is definitive",
			fetch: func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
				return nil, fmt.Errorf("%w: metadata:read", pluginsdk.ErrForbidden)
			},
			wantDetail: []string{"metadata:read"}, wantFetches: 1,
		},
		{
			name: "capability unsupported is definitive",
			fetch: func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
				return nil, fmt.Errorf("%w: 404", pluginsdk.ErrUnsupportedCapability)
			},
			wantDetail: []string{"net.fetch.v1"}, wantFetches: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now, _ := fixedClock(t)
			p, host := newReadyPlugin(t, nil, now)
			host.fetchFn = tc.fetch
			cfg := p.config()
			card := buildCard(cfg, RenderInput{Title: "T", Text: "说明", Image: "https://cdn.example.com/p.jpg"})
			out := p.deliverCard(context.Background(), cfg, card, true)
			if out.OK != tc.wantOK || out.Uncertain != tc.wantUncertain {
				t.Fatalf("结果异常: %+v", out)
			}
			for _, part := range tc.wantDetail {
				if !strings.Contains(out.Detail, part) {
					t.Fatalf("Detail=%q 应包含 %q", out.Detail, part)
				}
			}
			if host.fetchCount() != tc.wantFetches {
				t.Fatalf("请求次数 = %d, want %d", host.fetchCount(), tc.wantFetches)
			}
			h, st, _, _ := p.store.Snapshot()
			if len(h) != 1 || h[0].OK != tc.wantOK || h[0].Uncertain != tc.wantUncertain {
				t.Fatalf("历史记录异常: %+v", h)
			}
			if tc.wantOK {
				if st.Success != 1 || st.Failed != 0 {
					t.Fatalf("统计异常: %+v", st)
				}
			} else if st.Success != 0 || st.Failed != 1 {
				t.Fatalf("统计异常: %+v", st)
			}
		})
	}
}

func TestDeliverFallbackToHostChannel(t *testing.T) {
	now, _ := fixedClock(t)

	t.Run("definitive failure falls back with plain text", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{"fallback_channel": "telegram"}, now)
		host.fetchFn = func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
			return &pluginsdk.NetFetchResponse{StatusCode: 404, Body: "no device"}, nil
		}
		cfg := p.config()
		card := buildCard(cfg, RenderInput{Title: "入库完成", Text: "已入库 2 个文件", Link: "https://www.themoviedb.org/movie/1", Category: "整理入库", Image: "https://cdn.example.com/p.jpg"})
		out := p.deliverCard(context.Background(), cfg, card, true)
		if out.OK || out.Uncertain {
			t.Fatalf("应为明确失败: %+v", out)
		}
		if host.notifyCount() != 1 || out.Fallback != "已回退到宿主渠道 telegram" {
			t.Fatalf("回退未触发: count=%d outcome=%+v", host.notifyCount(), out)
		}
		n := host.notifies[0]
		if n.Channel != "telegram" || !n.ForcePlain || n.Source != "MeoW" || n.MType != "整理入库" || n.Title != "[MeoW未送达] 入库完成" || !strings.Contains(n.Text, "已入库 2 个文件") || !strings.Contains(n.Text, "MeoW 推送失败") || n.Link != "https://www.themoviedb.org/movie/1" {
			t.Fatalf("回退请求异常: %+v", n)
		}
		h, _, _, _ := p.store.Snapshot()
		if len(h) != 1 || !strings.Contains(h[0].Detail, "已回退到宿主渠道 telegram") || h[0].OK {
			t.Fatalf("历史应包含回退说明: %+v", h)
		}
		if !strings.Contains(out.Message(), "回退") {
			t.Fatalf("文案应包含回退说明: %q", out.Message())
		}
	})

	t.Run("uncertain result does not fall back by default", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{"fallback_channel": "wechat"}, now)
		host.fetchFn = func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
			return &pluginsdk.NetFetchResponse{StatusCode: 500}, nil
		}
		cfg := p.config()
		card := buildCard(cfg, RenderInput{Title: "T", Text: "说明"})
		out := p.deliverCard(context.Background(), cfg, card, true)
		if !out.Uncertain || out.Fallback != "" || host.notifyCount() != 0 {
			t.Fatalf("未确认默认不应回退: %+v notify=%d", out, host.notifyCount())
		}
	})

	t.Run("uncertain result falls back when enabled", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{"fallback_channel": "apppush", "fallback_on_uncertain": true}, now)
		host.fetchFn = func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
			return nil, errors.New("timeout")
		}
		cfg := p.config()
		card := buildCard(cfg, RenderInput{Title: "T", Text: "说明"})
		out := p.deliverCard(context.Background(), cfg, card, true)
		if !out.Uncertain || host.notifyCount() != 1 || !strings.Contains(out.Fallback, "apppush") {
			t.Fatalf("开启后应回退: %+v notify=%d", out, host.notifyCount())
		}
	})

	t.Run("fallback not sent success", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{"fallback_channel": "webhook"}, now)
		cfg := p.config()
		card := buildCard(cfg, RenderInput{Title: "T", Text: "说明"})
		out := p.deliverCard(context.Background(), cfg, card, true)
		if !out.OK || host.notifyCount() != 0 || out.Fallback != "" {
			t.Fatalf("成功时不应回退: %+v", out)
		}
	})

	t.Run("fallback reports host failure", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{"fallback_channel": "telegram"}, now)
		host.fetchFn = func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
			return &pluginsdk.NetFetchResponse{StatusCode: 403}, nil
		}
		host.notifyFn = func(pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error) {
			return &pluginsdk.NotifySendResponse{Success: false, Message: "chat not found"}, nil
		}
		cfg := p.config()
		card := buildCard(cfg, RenderInput{Title: "T", Text: "说明"})
		out := p.deliverCard(context.Background(), cfg, card, true)
		if !strings.Contains(out.Fallback, "未送达：chat not found") {
			t.Fatalf("回退失败信息异常: %+v", out)
		}
		host.notifyFn = func(pluginsdk.NotifyMessageRequest) (*pluginsdk.NotifySendResponse, error) {
			return nil, fmt.Errorf("%w: notify:send", pluginsdk.ErrForbidden)
		}
		out = p.deliverCard(context.Background(), cfg, card, true)
		if !strings.Contains(out.Fallback, "失败") {
			t.Fatalf("回退错误信息异常: %+v", out)
		}
	})
}

func TestDeliverUnconfiguredAndCapabilityGate(t *testing.T) {
	now, _ := fixedClock(t)

	t.Run("unconfigured does not fetch or record", func(t *testing.T) {
		ov := baseOverrides()
		ov["nickname"] = ""
		p, host := newReadyPlugin(t, ov, now)
		cfg := p.config()
		card := buildCard(cfg, RenderInput{Title: "T", Text: "说明"})
		out := p.deliverCard(context.Background(), cfg, card, true)
		if out.OK || host.fetchCount() != 0 || !strings.Contains(out.Detail, "请检查 MeoW 服务器地址和昵称") {
			t.Fatalf("未配置时行为异常: %+v fetch=%d", out, host.fetchCount())
		}
		if h, st, _, _ := p.store.Snapshot(); len(h) != 0 || !st.isEmpty() {
			t.Fatalf("未配置时不应记录: %+v %+v", h, st)
		}
	})

	t.Run("missing net.fetch feature blocks before network", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{"fallback_channel": "telegram"}, now)
		p.features = map[string]bool{}
		cfg := p.config()
		card := buildCard(cfg, RenderInput{Title: "T", Text: "说明"})
		out := p.deliverCard(context.Background(), cfg, card, true)
		if out.OK || host.fetchCount() != 0 || !strings.Contains(out.Detail, "net.fetch.v1") {
			t.Fatalf("能力门禁异常: %+v fetch=%d", out, host.fetchCount())
		}
		if host.notifyCount() != 1 {
			t.Fatalf("能力不足且配置了回退时应回退: %d", host.notifyCount())
		}
		if _, st, _, _ := p.store.Snapshot(); st.Failed != 1 {
			t.Fatalf("应计入失败: %+v", st)
		}
	})

	t.Run("missing metadata:read grant blocks", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		p.granted = map[string]bool{"config:read": true, "kv:read": true}
		cfg := p.config()
		card := buildCard(cfg, RenderInput{Title: "T", Text: "说明"})
		out := p.deliverCard(context.Background(), cfg, card, true)
		if out.OK || host.fetchCount() != 0 || !strings.Contains(out.Detail, "metadata:read") {
			t.Fatalf("授权门禁异常: %+v", out)
		}
	})

	t.Run("unknown capabilities proceed optimistically", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		p.capsKnown = false
		p.features = nil
		p.granted = nil
		cfg := p.config()
		card := buildCard(cfg, RenderInput{Title: "T", Text: "说明"})
		out := p.deliverCard(context.Background(), cfg, card, true)
		if !out.OK || host.fetchCount() != 1 {
			t.Fatalf("能力未知时应继续尝试: %+v", out)
		}
	})
}
