package main

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// Test413StripImageFullRetry 对照上游 _deliver：full 带图 413 时，若去图后仍能生成
// 更短的完整 HTML 模板，先用 tier=full 重发去图卡片，仍 413 再回到原 notice 的降级档。
func Test413StripImageFullRetry(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()
	poster := "https://cdn.example.com/poster.jpg"
	in := RenderInput{
		Title: "图文", Text: "说明文字",
		RichMessage: "<p><b>详细内容</b> 保留模板排版</p>", RichFormat: "html",
		Image: poster, Category: "整理入库",
	}

	t.Run("strip image full succeeds", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		cfg := p.config()
		card := buildCard(cfg, in)
		if card.noImage == nil || card.noImage.HTML == "" {
			t.Fatal("富文本带图卡片应生成去图 full 候选")
		}
		calls := 0
		host.fetchFn = func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
			calls++
			if calls == 1 {
				return &pluginsdk.NetFetchResponse{StatusCode: 413, Body: "too large"}, nil
			}
			return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: okBody()}, nil
		}
		out := p.deliverCard(ctx, cfg, card, true)
		if !out.OK || out.Tier != "full" || out.Mode != card.noImage.ModeLabel() || out.Height != card.noImage.HTMLHeight {
			t.Fatalf("去图 full 成功结果异常: %+v", out)
		}
		if host.fetchCount() != 2 {
			t.Fatalf("请求次数 = %d, want 2", host.fetchCount())
		}
		bodies := fetchBodies(t, host)
		firstMsg, _ := bodies[0]["msg"].(string)
		secondMsg, _ := bodies[1]["msg"].(string)
		if !strings.Contains(firstMsg, poster) {
			t.Fatalf("第 1 次应为带主图的完整卡片: %s", firstMsg)
		}
		if strings.Contains(secondMsg, poster) || strings.Contains(secondMsg, `class="p"`) {
			t.Fatalf("第 2 次去图卡片不应含主图: %s", secondMsg)
		}
		if !strings.Contains(secondMsg, "详细内容") || !strings.Contains(secondMsg, "<b>") {
			t.Fatalf("去图卡片应保留完整模板排版: %s", secondMsg)
		}
		u2, err := url.Parse(host.fetches[1].URL)
		if err != nil || u2.Query().Get("msgType") != "html" || u2.Query().Get("htmlHeight") != fmt.Sprint(card.noImage.HTMLHeight) {
			t.Fatalf("去图 full 查询参数异常: %s err=%v", host.fetches[1].URL, err)
		}
		h, st, _ := p.store.Snapshot()
		if len(h) != 1 || h[0].Mode != card.noImage.ModeLabel() || h[0].Height != card.noImage.HTMLHeight || st.Success != 1 || st.Failed != 0 {
			t.Fatalf("去图 full 历史记录异常: %+v %+v", h, st)
		}
	})

	t.Run("strip image still 413 falls back to original mini_html", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		cfg := p.config()
		card := buildCard(cfg, in)
		responses := []*pluginsdk.NetFetchResponse{
			{StatusCode: 413},
			{StatusCode: 200, Body: `{"status":413,"data":false,"msg":"too large"}`},
			{StatusCode: 200, Body: okBody()},
		}
		host.fetchFn = func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
			r := responses[host.fetchCount()-1]
			return r, nil
		}
		out := p.deliverCard(ctx, cfg, card, true)
		if !out.OK || out.Tier != "mini_html" || out.Mode != "极简保图 · 左图右文" {
			t.Fatalf("去图仍 413 后应进入 mini_html: %+v", out)
		}
		if host.fetchCount() != 3 {
			t.Fatalf("请求次数 = %d, want 3", host.fetchCount())
		}
		bodies := fetchBodies(t, host)
		thirdMsg, _ := bodies[2]["msg"].(string)
		if !strings.Contains(thirdMsg, poster) {
			t.Fatalf("mini_html 应恢复原卡片主图: %s", thirdMsg)
		}
	})

	t.Run("plain text image card without plain html skips strip retry", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		cfg := p.config()
		card := buildCard(cfg, RenderInput{Title: "纯文本带图", Text: "说明", Image: poster})
		// 上游 build_notice(with_images=False) 对纯文本无富文本输入不生成 plain.html，因此直接去 mini_html。
		if card.noImage != nil {
			t.Fatalf("无富文本的纯文本带图卡片不应生成 plain.html 候选")
		}
		host.fetchFn = func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
			return &pluginsdk.NetFetchResponse{StatusCode: 413}, nil
		}
		out := p.deliverCard(ctx, cfg, card, true)
		if !out.OK && out.Tier != "compact" {
			t.Fatalf("最终档位异常: %+v", out)
		}
		if host.fetchCount() != 3 { // full → mini_html → compact
			t.Fatalf("请求次数 = %d, want 3", host.fetchCount())
		}
	})
}

func Test413BusinessCodeStrictContract(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()

	t.Run("business 413 without data false is format error and never retries", func(t *testing.T) {
		for _, respBody := range []string{`{"status":413,"data":true}`, `{"status":413}`, `{"status":99,"data":false}`} {
			p, host := newReadyPlugin(t, nil, now)
			host.fetchFn = func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
				return &pluginsdk.NetFetchResponse{StatusCode: 200, Body: respBody}, nil
			}
			cfg := p.config()
			card := buildCard(cfg, RenderInput{Title: "T", Text: "正文", Image: "https://cdn.example.com/a.jpg"})
			out := p.deliverCard(ctx, cfg, card, true)
			if out.OK || !out.Uncertain || !strings.Contains(out.Detail, "响应格式异常") || host.fetchCount() != 1 {
				t.Fatalf("body=%s out=%+v fetches=%d", respBody, out, host.fetchCount())
			}
		}
	})

	t.Run("http non-2xx body status 413 does not trigger downgrade", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		host.fetchFn = func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
			return &pluginsdk.NetFetchResponse{StatusCode: 400, Body: `{"status":413,"data":false}`}, nil
		}
		cfg := p.config()
		card := buildCard(cfg, RenderInput{Title: "T", Text: "正文", Image: "https://cdn.example.com/a.jpg"})
		out := p.deliverCard(ctx, cfg, card, true)
		if out.OK || out.Uncertain || out.Tier != "full" || host.fetchCount() != 1 {
			t.Fatalf("out=%+v fetches=%d", out, host.fetchCount())
		}
	})
}

func TestNonFullTitleFitUsesJSONBudget(t *testing.T) {
	card := &Card{Title: strings.Repeat(`"`, 50)}
	payload, _ := card.Payload("compact")
	if jsonUnits(payload.Title) > 72 || !strings.HasSuffix(payload.Title, "…") {
		t.Fatalf("含转义字符标题应按 JSON 预算裁剪: %q units=%d", payload.Title, jsonUnits(payload.Title))
	}
}

func TestNetFetchNoRedirectWhenSupported(t *testing.T) {
	now, _ := fixedClock(t)
	p, host := newReadyPlugin(t, nil, now)
	p.features[pluginsdk.HostFeatureNetFetchNoRedirect] = true
	cfg := p.config()
	card := buildCard(cfg, RenderInput{Title: "T", Text: "正文"})
	out := p.deliverCard(context.Background(), cfg, card, true)
	if !out.OK || host.lastFetch().FollowRedirects == nil || *host.lastFetch().FollowRedirects {
		t.Fatalf("具备 no_redirect 能力时应禁用重定向跟随: %+v", host.lastFetch().FollowRedirects)
	}
}

func TestSubscribeDedupAndFallbackGroupIdentity(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()
	t.Run("different episodes with same pack torrent are not deduped", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{"aggregate_enabled": false, "enrich_metadata": false}, now)
		for _, se := range []string{"S01E01", "S01E02", "S01E01"} {
			if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventSubscribeMatched, Payload: map[string]any{
				"subscribe_id": 7, "title": "剧名", "season_episode": se,
				"torrent_title": "Season.Pack.S01.1080p", "site": "站点A",
			}}); err != nil {
				t.Fatal(err)
			}
		}
		if host.fetchCount() != 2 {
			t.Fatalf("同种子包不同集不应被去重，完全重复应抑制，fetch=%d", host.fetchCount())
		}
	})

	t.Run("title_is_fallback download groups with matched by clean title_year", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
		matched := pluginsdk.PluginEvent{Type: pluginsdk.EventSubscribeMatched, Payload: map[string]any{
			"subscribe_id": 77, "title": "雪中悍刀行", "year": "2026", "media_type": "tv", "season": 1,
			"torrent_title": "Raw.S01E01.2160p", "site": "观众",
		}}
		download := pluginsdk.PluginEvent{Type: pluginsdk.EventDownloadAdded, Payload: map[string]any{
			"download_hash": "fb-merge", "title": "Raw.S01E01.2160p", "title_year": "雪中悍刀行 (2026)",
			"title_is_fallback": true, "torrent_title": "Raw.S01E01.2160p",
			"season_episode": "S01E01", "media_type": "电视剧", "save_path": "/dl",
		}}
		cfg := p.config()
		g1 := eventAggregateGroupKey(cfg, matched)
		g2 := eventAggregateGroupKey(cfg, download)
		if g1 == "" || g1 != g2 {
			t.Fatalf("回退资源名下载与干净标题命中应同组: %q vs %q", g1, g2)
		}
		p.processBatch(ctx, []pluginsdk.PluginEvent{matched, download})
		if host.fetchCount() != 1 {
			t.Fatalf("应合并为 1 张卡片，fetch=%d", host.fetchCount())
		}
		body := fetchBodies(t, host)[0]
		msg, _ := body["msg"].(string)
		if body["title"] != "订阅命中并推送下载" || !strings.Contains(msg, "<th>订阅</th><td>雪中悍刀行（2026）</td>") {
			t.Fatalf("合并卡片标题异常: %v\n%s", body, msg)
		}

		// 仅下载合并时，fallback 的「任务」也应取干净 title_year 而非原始资源名。
		p2, host2 := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
		d1 := map[string]any{
			"download_hash": "only-fb-1", "title": "Raw.S01E01.2160p", "title_year": "雪中悍刀行 (2026)",
			"title_is_fallback": true, "season_episode": "S01E01",
		}
		d2 := map[string]any{
			"download_hash": "only-fb-2", "title": "Raw.S01E02.2160p", "title_year": "雪中悍刀行 (2026)",
			"title_is_fallback": true, "season_episode": "S01E02",
		}
		p2.processBatch(ctx, []pluginsdk.PluginEvent{
			{Type: pluginsdk.EventDownloadAdded, Payload: d1},
			{Type: pluginsdk.EventDownloadAdded, Payload: d2},
		})
		msg2, _ := fetchBodies(t, host2)[0]["msg"].(string)
		if !strings.Contains(msg2, "<th>任务</th><td>雪中悍刀行（2026）</td>") || !strings.Contains(msg2, "S01E01-E02") {
			t.Fatalf("仅下载 fallback 合并标题/季集异常: %s", msg2)
		}
	})
}

func TestScrapedMovieAndMatchedOnlyEpisodeMerging(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()
	p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
	p.processBatch(ctx, []pluginsdk.PluginEvent{
		{Type: pluginsdk.EventMediaScraped, Payload: map[string]any{"title": "电影", "media_type": "movie", "season": 0, "target_path": "/m/a.mkv"}},
		{Type: pluginsdk.EventMediaScraped, Payload: map[string]any{"title": "电影", "media_type": "movie", "season": 0, "target_path": "/m/b.mkv"}},
	})
	if host.fetchCount() != 1 {
		t.Fatalf("同媒体电影刮削应合并，fetch=%d", host.fetchCount())
	}
	msg, _ := fetchBodies(t, host)[0]["msg"].(string)
	if strings.Contains(msg, "S00") || strings.Contains(msg, "<th>季集</th>") {
		t.Fatalf("电影刮削合并卡片不应出现 S00/季集: %s", msg)
	}

	// 仅订阅命中且携带集号时也展示合并区间。
	p2, host2 := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
	var evs []pluginsdk.PluginEvent
	for ep := 1; ep <= 3; ep++ {
		m := subscribeMatchedPayload(ep, 1, "Same.Pack.S01", "观众")
		evs = append(evs, pluginsdk.PluginEvent{Type: pluginsdk.EventSubscribeMatched, Payload: m})
	}
	p2.processBatch(ctx, evs)
	msg2, _ := fetchBodies(t, host2)[0]["msg"].(string)
	if !strings.Contains(msg2, "<th>季集</th><td>S01E01-E03</td>") {
		t.Fatalf("仅命中合并应汇总集号区间: %s", msg2)
	}
}

func TestWorkerFailedTransferDoesNotWaitForFastBufferFlush(t *testing.T) {
	ctx := context.Background()
	host := newFakeHost()
	p := newPlugin()
	p.store = newStore(host, p.now)
	if _, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "server": "https://api.chuckfang.com", "nickname": "tester",
		"enrich_metadata": false, "aggregate_window": 60, "organize_window": 300,
	}}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Stop(context.Background()) }()

	if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventDownloadAdded, Payload: map[string]any{
		"download_hash": "pending-slow", "title": "排队中的下载", "save_path": "/dl/pending",
	}}); err != nil {
		t.Fatal(err)
	}
	failed := transferPayload(1, "/media/tv/failed/S01E01.mkv")
	failed["success"] = false
	if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: failed}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for host.fetchCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if host.fetchCount() == 0 {
		t.Fatal("失败整理事件未立即推送")
	}
	if title, _ := fetchBodies(t, host)[0]["title"].(string); title != "整理入库异常" {
		t.Fatalf("失败整理不应先冲刷快速缓冲推送其他卡片，首条=%q", title)
	}
}

func TestProcessBatchCancelReleasesUnsentDedupKeys(t *testing.T) {
	now, _ := fixedClock(t)
	p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ev1 := pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: transferPayload(1, "/media/a/E01.mkv")}
	p2 := transferPayload(1, "/media/b/E01.mkv")
	p2["title"] = "另一部剧"
	p2["tmdb_id"] = float64(12345)
	ev2 := pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: p2}
	key2 := eventDedupKey(ev2)
	host.fetchFn = func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		cancel()
		return &pluginsdk.NetFetchResponse{StatusCode: 502}, nil
	}
	p.processBatch(ctx, []pluginsdk.PluginEvent{ev1, ev2})
	if host.fetchCount() != 1 {
		t.Fatalf("取消后不应继续推送后续分组，fetch=%d", host.fetchCount())
	}
	if !p.seen.claim(key2, now(), time.Minute) {
		t.Fatal("未发送分组的去重键在取消后仍被占用")
	}
}

func TestMetadataPermissionDynamicRecheck(t *testing.T) {
	ctx := context.Background()
	t.Run("missing metadata grant refreshes and immediately works after grant", func(t *testing.T) {
		now, _ := fixedClock(t)
		p, host := newReadyPlugin(t, nil, now)
		p.granted = map[string]bool{pluginsdk.PermNetFetch: true} // 旧快照缺 metadata:read
		host.caps = defaultCaps()                                 // 宿主当前已补授 metadata:read
		calls := 0
		host.tmdbFn = func(string, int, string) (*pluginsdk.TMDBMetadataResponse, error) {
			calls++
			return &pluginsdk.TMDBMetadataResponse{PosterPath: "/poster.jpg"}, nil
		}
		meta := p.fetchTMDB(ctx, "movie", 123)
		if meta == nil || calls != 1 {
			t.Fatalf("补授后应刷新权限并补查成功: meta=%+v calls=%d", meta, calls)
		}
	})

	t.Run("forbidden refreshes and retries once", func(t *testing.T) {
		now, _ := fixedClock(t)
		p, host := newReadyPlugin(t, nil, now)
		calls := 0
		host.tmdbFn = func(string, int, string) (*pluginsdk.TMDBMetadataResponse, error) {
			calls++
			if calls == 1 {
				return nil, fmt.Errorf("%w: metadata:read", pluginsdk.ErrForbidden)
			}
			return &pluginsdk.TMDBMetadataResponse{PosterPath: "/poster2.jpg"}, nil
		}
		meta := p.fetchTMDB(ctx, "tv", 456)
		if meta == nil || meta.PosterPath != "/poster2.jpg" || calls != 2 {
			t.Fatalf("Forbidden 后应复查权限并重试一次: meta=%+v calls=%d", meta, calls)
		}
	})
}

func TestConcurrentInitAndEventsDoNotLeakWorker(t *testing.T) {
	ctx := context.Background()
	host := newFakeHost()
	p := newPlugin()
	if _, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "server": "https://api.chuckfang.com", "nickname": "tester",
	}}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{Config: map[string]any{
				"enabled": true, "server": "https://api.chuckfang.com", "nickname": "tester",
				"aggregate_window": 1, "organize_window": 1,
			}})
			if err != nil {
				t.Errorf("concurrent Init: %v", err)
			}
		}(i)
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 8; j++ {
				_ = p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventNoticeMessage, Payload: map[string]any{
					"title": fmt.Sprintf("并发通知-%d-%d", i, j), "text": "内容",
				}})
			}
		}(i)
	}
	wg.Wait()
	if err := p.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	p.mu.RLock()
	done, queue, stopping := p.workerDone, p.queue, p.workerStopping
	p.mu.RUnlock()
	if done != nil || queue != nil || !stopping {
		t.Fatalf("Stop 后 worker 状态未复位: done=%v queue=%v stopping=%v", done != nil, queue != nil, stopping)
	}
}
