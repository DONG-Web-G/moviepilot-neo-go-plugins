package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func fetchBodies(t *testing.T, host *fakeHost) []map[string]any {
	t.Helper()
	host.mu.Lock()
	reqs := append([]pluginsdk.NetFetchRequest(nil), host.fetches...)
	host.mu.Unlock()
	out := make([]map[string]any, 0, len(reqs))
	for _, r := range reqs {
		var body map[string]any
		if err := json.Unmarshal([]byte(r.Body), &body); err != nil {
			t.Fatalf("请求体解析失败: %v body=%s", err, r.Body)
		}
		out = append(out, body)
	}
	return out
}

func transferPayload(episode int, destPath string) map[string]any {
	return map[string]any{
		"title": "士兵荣耀", "year": "2026", "media_type": "tv", "tmdb_id": float64(90001),
		"season": 1, "episode": episode, "success": true,
		"dest_path": destPath, "dest_storage": "local",
	}
}

func scrapedPayload(episode int, targetPath string) map[string]any {
	return map[string]any{
		"title": "士兵荣耀", "year": "2026", "media_type": "tv", "tmdb_id": float64(90001),
		"season": 1, "episode": episode, "target_path": targetPath,
	}
}

func TestDedupAggregateConfigDefaultsAndClamp(t *testing.T) {
	cfg := defaultConfig()
	if !cfg.DedupEnabled || cfg.DedupWindow != 60 || !cfg.AggregateEnabled || cfg.AggregateWindow != 60 || cfg.OrganizeWindow != 120 {
		t.Fatalf("去重/合并默认配置异常: %+v", cfg)
	}
	m := cfg.ToMap()
	for _, k := range []string{"dedup_enabled", "dedup_window", "aggregate_enabled", "aggregate_window", "organize_window"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("ToMap 缺少配置键 %s", k)
		}
	}
	got := mustConfig(t, map[string]any{
		"dedup_enabled": "false", "dedup_window": 1,
		"aggregate_enabled": "0", "aggregate_window": 999, "organize_window": 999,
	})
	if got.DedupEnabled || got.AggregateEnabled {
		t.Fatalf("字符串布尔解析异常: %+v", got)
	}
	if got.DedupWindow != 5 || got.AggregateWindow != 600 || got.OrganizeWindow != 600 {
		t.Fatalf("范围裁剪异常: dedup=%d aggregate=%d organize=%d", got.DedupWindow, got.AggregateWindow, got.OrganizeWindow)
	}
	got2 := mustConfig(t, map[string]any{"dedup_window": 0, "aggregate_window": 0, "organize_window": 0})
	if got2.DedupWindow != 60 || got2.AggregateWindow != 60 || got2.OrganizeWindow != 120 {
		t.Fatalf("零值应回默认值: %+v", got2)
	}
	// 1.0.35/1.0.36 保存的旧默认 aggregate_window=3 应迁移为新的 60 秒默认值，其余显式值保留。
	got3 := mustConfig(t, map[string]any{"aggregate_window": 3})
	if got3.AggregateWindow != 60 {
		t.Fatalf("旧默认 3 秒应迁移为 60 秒，实际 %d", got3.AggregateWindow)
	}
	got4 := mustConfig(t, map[string]any{"aggregate_window": 15})
	if got4.AggregateWindow != 15 {
		t.Fatalf("显式 aggregate_window 应保留，实际 %d", got4.AggregateWindow)
	}
}

func TestEventDedupKeyIdentity(t *testing.T) {
	evA := pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: transferPayload(1, "/media/S01E01.mkv")}
	evB := pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: transferPayload(1, "/media/S01E01.mkv")}
	evC := pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: transferPayload(2, "/media/S01E02.mkv")}
	if eventDedupKey(evA) == "" || eventDedupKey(evA) != eventDedupKey(evB) {
		t.Fatalf("相同事件应得到相同去重键")
	}
	if eventDedupKey(evA) == eventDedupKey(evC) {
		t.Fatalf("不同目标文件不应视为同一事件")
	}
	// 同一路径但结果不同（失败后重试成功）应视为不同事件。
	failed := transferPayload(1, "/media/S01E01.mkv")
	failed["success"] = false
	if eventDedupKey(pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: failed}) == eventDedupKey(evA) {
		t.Fatalf("成败不同的整理事件不应互相去重")
	}
	// 无目标路径时退回媒体身份 + 季集。
	noPath := transferPayload(1, "")
	if key := eventDedupKey(pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: noPath}); key == "" {
		t.Fatalf("无目标路径的整理事件应仍可生成去重键")
	}
	// 刮削事件按目标路径去重。
	sa := pluginsdk.PluginEvent{Type: pluginsdk.EventMediaScraped, Payload: scrapedPayload(1, "/media/tv/S01E01.mkv")}
	sb := pluginsdk.PluginEvent{Type: pluginsdk.EventMediaScraped, Payload: scrapedPayload(1, "/media/tv/S01E01.mkv")}
	sc := pluginsdk.PluginEvent{Type: pluginsdk.EventMediaScraped, Payload: scrapedPayload(2, "/media/tv/S01E02.mkv")}
	if eventDedupKey(sa) != eventDedupKey(sb) || eventDedupKey(sa) == eventDedupKey(sc) {
		t.Fatalf("刮削事件去重键异常")
	}
}

func TestDedupSuppressesDuplicateEventsWithinWindow(t *testing.T) {
	now, advance := fixedClock(t)
	ctx := context.Background()
	p, host := newReadyPlugin(t, map[string]any{"dedup_window": 60}, now)
	ev := pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: transferPayload(1, "/media/S01E01.mkv")}
	if err := p.OnEvent(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if err := p.OnEvent(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if host.fetchCount() != 1 {
		t.Fatalf("窗口内重复事件应被抑制，fetch=%d", host.fetchCount())
	}
	advance(30 * time.Second)
	if err := p.OnEvent(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if host.fetchCount() != 1 {
		t.Fatalf("窗口内（30s）重复事件仍应被抑制，fetch=%d", host.fetchCount())
	}
	advance(31 * time.Second)
	if err := p.OnEvent(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if host.fetchCount() != 2 {
		t.Fatalf("窗口过期后应再次推送，fetch=%d", host.fetchCount())
	}
}

func TestDedupDisabledAlwaysSends(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()
	p, host := newReadyPlugin(t, map[string]any{"dedup_enabled": false}, now)
	ev := pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: transferPayload(1, "/media/S01E01.mkv")}
	_ = p.OnEvent(ctx, ev)
	_ = p.OnEvent(ctx, ev)
	if host.fetchCount() != 2 {
		t.Fatalf("关闭去重后每次都应推送，fetch=%d", host.fetchCount())
	}
}

func TestDedupForgetsKeyWhenPushFails(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()
	p, host := newReadyPlugin(t, nil, now)
	fail := true
	host.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		if fail {
			return &pluginsdk.NetFetchResponse{StatusCode: 502, Body: "bad gateway"}, nil
		}
		return &pluginsdk.NetFetchResponse{StatusCode: 200, ContentType: "application/json", Body: `{"status":200,"data":true}`}, nil
	}
	ev := pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: transferPayload(1, "/media/S01E01.mkv")}
	if err := p.OnEvent(ctx, ev); err == nil {
		t.Fatal("首次推送失败应返回错误")
	}
	fail = false
	if err := p.OnEvent(ctx, ev); err != nil {
		t.Fatalf("失败后同一事件重投应再次尝试并成功: %v", err)
	}
	if host.fetchCount() != 2 {
		t.Fatalf("失败后应允许重试，fetch=%d", host.fetchCount())
	}
}

func TestProcessBatchMergesTransferEventsIntoOneCard(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()
	p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
	evs := make([]pluginsdk.PluginEvent, 0, 4)
	for ep := 1; ep <= 4; ep++ {
		evs = append(evs, pluginsdk.PluginEvent{
			Type:    pluginsdk.EventTransferComplete,
			Payload: transferPayload(ep, "/media/tv/士兵荣耀/S01E0"+string(rune('0'+ep))+".mkv"),
		})
	}
	p.processBatch(ctx, evs)
	if host.fetchCount() != 1 {
		t.Fatalf("4 集同一部剧应合并为 1 张卡片，fetch=%d", host.fetchCount())
	}
	body := fetchBodies(t, host)[0]
	if body["title"] != "整理入库完成" || body["category"] != "整理入库" {
		t.Fatalf("合并卡片标题/分类异常: %v", body)
	}
	msg, _ := body["msg"].(string)
	for _, want := range []string{
		"<th>媒体</th><td>士兵荣耀（2026）</td>",
		"<th>季集</th><td>S01E01-E04</td>",
		"<th>状态</th><td>入库成功（4 个文件）</td>",
		"<th>存储</th><td>local</td>",
		"S01E01.mkv", "S01E04.mkv",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("合并卡片缺少 %q\nmsg=%s", want, msg)
		}
	}
	h, _, _ := p.store.Snapshot()
	if len(h) != 1 || h[0].Category != "整理入库" {
		t.Fatalf("合并卡片应只记录 1 条历史: %+v", h)
	}
}

func TestProcessBatchMergedCardCapsPathsAndDedupsRepeats(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()
	p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
	evs := make([]pluginsdk.PluginEvent, 0, 7)
	// 5 集正常文件 + 重复的 E01 两次（模拟宿主重复整理）
	for ep := 1; ep <= 5; ep++ {
		evs = append(evs, pluginsdk.PluginEvent{
			Type:    pluginsdk.EventTransferComplete,
			Payload: transferPayload(ep, "/media/tv/士兵荣耀/S01E0"+string(rune('0'+ep))+".mkv"),
		})
	}
	evs = append(evs,
		pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: transferPayload(1, "/media/tv/士兵荣耀/S01E01.mkv")},
		pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: transferPayload(1, "/media/tv/士兵荣耀/S01E01.mkv")},
	)
	p.processBatch(ctx, evs)
	if host.fetchCount() != 1 {
		t.Fatalf("批内重复事件应先去重再合并，fetch=%d", host.fetchCount())
	}
	msg, _ := fetchBodies(t, host)[0]["msg"].(string)
	if !strings.Contains(msg, "入库成功（5 个文件）") {
		t.Errorf("批内重复文件不应重复计数: %s", msg)
	}
	if !strings.Contains(msg, "S01E01-E05") {
		t.Errorf("合并季集范围异常: %s", msg)
	}
	if !strings.Contains(msg, "… 等 5 个文件") {
		t.Errorf("超过 4 条路径应截断并标注总数: %s", msg)
	}
}

func TestProcessBatchSingleEventKeepsLegacyCard(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()
	p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
	p.processBatch(ctx, []pluginsdk.PluginEvent{{
		Type:    pluginsdk.EventTransferComplete,
		Payload: transferPayload(2, "/media/tv/士兵荣耀/S01E02.mkv"),
	}})
	if host.fetchCount() != 1 {
		t.Fatalf("单条事件应正常推送，fetch=%d", host.fetchCount())
	}
	msg, _ := fetchBodies(t, host)[0]["msg"].(string)
	if !strings.Contains(msg, "<th>状态</th><td>入库成功</td>") || strings.Contains(msg, "个文件") {
		t.Errorf("单条事件卡片格式应与旧版一致: %s", msg)
	}
	if !strings.Contains(msg, "<th>季集</th><td>S01E02</td>") {
		t.Errorf("单条事件季集异常: %s", msg)
	}
}

func TestProcessBatchSplitsGroupsByMediaAndResult(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()
	p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)

	other := func(ep int) map[string]any {
		return map[string]any{
			"title": "另一部剧", "year": "2025", "media_type": "tv", "tmdb_id": float64(90002),
			"season": 2, "episode": ep, "success": true,
			"dest_path": "/media/tv/另一部剧/S02E0" + string(rune('0'+ep)) + ".mkv",
		}
	}
	failed := transferPayload(9, "/media/tv/士兵荣耀/S01E09.mkv")
	failed["success"] = false

	p.processBatch(ctx, []pluginsdk.PluginEvent{
		{Type: pluginsdk.EventTransferComplete, Payload: transferPayload(1, "/media/tv/士兵荣耀/S01E01.mkv")},
		{Type: pluginsdk.EventTransferComplete, Payload: other(1)},
		{Type: pluginsdk.EventTransferComplete, Payload: transferPayload(2, "/media/tv/士兵荣耀/S01E02.mkv")},
		{Type: pluginsdk.EventTransferComplete, Payload: other(2)},
		{Type: pluginsdk.EventTransferComplete, Payload: failed},
	})
	if host.fetchCount() != 3 {
		t.Fatalf("应拆为 3 张卡片（剧A成功合并 / 剧B成功合并 / 剧A失败单条），fetch=%d", host.fetchCount())
	}
	var okMsgs []string
	failMsg := ""
	for _, b := range fetchBodies(t, host) {
		title, _ := b["title"].(string)
		msg, _ := b["msg"].(string)
		switch title {
		case "整理入库完成":
			okMsgs = append(okMsgs, msg)
		case "整理入库异常":
			failMsg = msg
		}
	}
	if len(okMsgs) != 2 {
		t.Fatalf("应产生 2 张成功合并卡片（每部剧各 1 张），实际 %d", len(okMsgs))
	}
	joined := strings.Join(okMsgs, "\n")
	if !strings.Contains(joined, "士兵荣耀（2026）") || !strings.Contains(joined, "另一部剧（2025）") ||
		!strings.Contains(joined, "入库成功（2 个文件）") {
		t.Fatalf("成功合并卡片内容异常: %s", joined)
	}
	if !strings.Contains(failMsg, "整理入库异常") && !strings.Contains(failMsg, "入库失败") {
		t.Fatalf("失败分组卡片异常: %s", failMsg)
	}
}

func TestProcessBatchMergesScrapedEvents(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()
	p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
	evs := make([]pluginsdk.PluginEvent, 0, 4)
	for ep := 1; ep <= 4; ep++ {
		evs = append(evs, pluginsdk.PluginEvent{
			Type:    pluginsdk.EventMediaScraped,
			Payload: scrapedPayload(ep, "/media/tv/士兵荣耀/S01E0"+string(rune('0'+ep))+".mkv"),
		})
	}
	p.processBatch(ctx, evs)
	if host.fetchCount() != 1 {
		t.Fatalf("4 条同媒体刮削事件应合并为 1 张卡片，fetch=%d", host.fetchCount())
	}
	body := fetchBodies(t, host)[0]
	if body["title"] != "媒体刮削完成" || body["category"] != "媒体服务器" {
		t.Fatalf("刮削合并卡片标题/分类异常: %v", body)
	}
	msg, _ := body["msg"].(string)
	if !strings.Contains(msg, "S01E01-E04") || !strings.Contains(msg, "<th>目标路径</th>") {
		t.Errorf("刮削合并卡片内容异常: %s", msg)
	}
}

func TestWorkerAggregatesBurstTransferEventsAsync(t *testing.T) {
	ctx := context.Background()
	host := newFakeHost()
	p := newPlugin()
	p.store = newStore(host, p.now)
	resp, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "server": "https://api.chuckfang.com", "nickname": "tester",
		"enrich_metadata": false, "aggregate_window": 1, "organize_window": 1,
	}})
	if err != nil || resp == nil || !resp.Enabled {
		t.Fatalf("初始化失败: resp=%+v err=%v", resp, err)
	}
	defer func() { _ = p.Stop(context.Background()) }()

	for ep := 1; ep <= 4; ep++ {
		ev := pluginsdk.PluginEvent{
			Type:    pluginsdk.EventTransferComplete,
			Payload: transferPayload(ep, "/media/tv/士兵荣耀/S01E0"+string(rune('0'+ep))+".mkv"),
		}
		if err := p.OnEvent(ctx, ev); err != nil {
			t.Fatalf("OnEvent: %v", err)
		}
	}
	deadline := time.Now().Add(4 * time.Second)
	for host.fetchCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	// 再等一小段确认没有追加的重复卡片
	time.Sleep(300 * time.Millisecond)
	if host.fetchCount() != 1 {
		t.Fatalf("worker 应把 4 条整理事件合并为 1 次推送，fetch=%d", host.fetchCount())
	}
	msg, _ := fetchBodies(t, host)[0]["msg"].(string)
	if !strings.Contains(msg, "S01E01-E04") || !strings.Contains(msg, "入库成功（4 个文件）") {
		t.Errorf("异步合并卡片内容异常: %s", msg)
	}
}

func TestWorkerKeepsOrganizeBufferWhenNoticeArrives(t *testing.T) {
	ctx := context.Background()
	host := newFakeHost()
	p := newPlugin()
	p.store = newStore(host, p.now)
	// 整理缓冲等待 organize_window；期间到达的宿主通知应立即处理，不提前冲刷整理缓冲。
	if _, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "server": "https://api.chuckfang.com", "nickname": "tester",
		"enrich_metadata": false, "aggregate_window": 1, "organize_window": 1,
	}}); err != nil {
		t.Fatalf("初始化失败: %v", err)
	}
	defer func() { _ = p.Stop(context.Background()) }()

	for ep := 1; ep <= 2; ep++ {
		ev := pluginsdk.PluginEvent{
			Type:    pluginsdk.EventTransferComplete,
			Payload: transferPayload(ep, "/media/tv/士兵荣耀/S01E0"+string(rune('0'+ep))+".mkv"),
		}
		if err := p.OnEvent(ctx, ev); err != nil {
			t.Fatalf("OnEvent: %v", err)
		}
	}
	notice := pluginsdk.PluginEvent{
		Type:    pluginsdk.EventNoticeMessage,
		Payload: map[string]any{"mtype": "插件", "title": "入库完成", "text": "士兵荣耀 4 集"},
	}
	if err := p.OnEvent(ctx, notice); err != nil {
		t.Fatalf("notice OnEvent: %v", err)
	}
	// 通知应立即发出，整理卡片仍在等待窗口合并。
	deadline := time.Now().Add(500 * time.Millisecond)
	for host.fetchCount() < 1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if host.fetchCount() != 1 {
		t.Fatalf("通知应立即发送 1 条，fetch=%d", host.fetchCount())
	}
	if title, _ := fetchBodies(t, host)[0]["title"].(string); title != "入库完成" {
		t.Fatalf("首条应为宿主通知，实际 %q", title)
	}
	deadline = time.Now().Add(4 * time.Second)
	for host.fetchCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if host.fetchCount() != 2 {
		t.Fatalf("整理缓冲到期后应再发 1 张合并卡片，fetch=%d", host.fetchCount())
	}
	if title, _ := fetchBodies(t, host)[1]["title"].(string); title != "整理入库完成" {
		t.Fatalf("第二条应为合并整理卡片，实际 %q", title)
	}
}

func TestWorkerMergesEpisodesAcrossOrganizeWindow(t *testing.T) {
	ctx := context.Background()
	host := newFakeHost()
	p := newPlugin()
	p.store = newStore(host, p.now)
	if _, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "server": "https://api.chuckfang.com", "nickname": "tester",
		"enrich_metadata": false, "aggregate_window": 1, "organize_window": 1,
	}}); err != nil {
		t.Fatalf("初始化失败: %v", err)
	}
	defer func() { _ = p.Stop(context.Background()) }()

	// E01 先到，稍后 E02-E05 才入库：同一窗口内应合并成一张「整理入库完成（5 个文件）」。
	if err := p.OnEvent(ctx, pluginsdk.PluginEvent{
		Type:    pluginsdk.EventTransferComplete,
		Payload: transferPayload(1, "/media/tv/士兵荣耀/S01E01.mkv"),
	}); err != nil {
		t.Fatalf("E01 OnEvent: %v", err)
	}
	time.Sleep(400 * time.Millisecond)
	for ep := 2; ep <= 5; ep++ {
		ev := pluginsdk.PluginEvent{
			Type:    pluginsdk.EventTransferComplete,
			Payload: transferPayload(ep, "/media/tv/士兵荣耀/S01E0"+string(rune('0'+ep))+".mkv"),
		}
		if err := p.OnEvent(ctx, ev); err != nil {
			t.Fatalf("E0%d OnEvent: %v", ep, err)
		}
	}
	deadline := time.Now().Add(4 * time.Second)
	for host.fetchCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	if host.fetchCount() != 1 {
		t.Fatalf("窗口内跨批到达的 E01-E05 应合并为 1 张卡片，fetch=%d", host.fetchCount())
	}
	msg, _ := fetchBodies(t, host)[0]["msg"].(string)
	if !strings.Contains(msg, "S01E01-E05") || !strings.Contains(msg, "入库成功（5 个文件）") {
		t.Errorf("跨批合并卡片内容异常: %s", msg)
	}
}

func TestWorkerSuppressesHostOrganizeNoticeWhileWaiting(t *testing.T) {
	ctx := context.Background()
	host := newFakeHost()
	p := newPlugin()
	p.store = newStore(host, p.now)
	if _, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "server": "https://api.chuckfang.com", "nickname": "tester",
		"enrich_metadata": false, "aggregate_window": 1, "organize_window": 1,
	}}); err != nil {
		t.Fatalf("初始化失败: %v", err)
	}
	defer func() { _ = p.Stop(context.Background()) }()

	if err := p.OnEvent(ctx, pluginsdk.PluginEvent{
		Type:    pluginsdk.EventTransferComplete,
		Payload: transferPayload(1, "/media/tv/士兵荣耀/S01E01.mkv"),
	}); err != nil {
		t.Fatalf("transfer OnEvent: %v", err)
	}
	// 宿主在整理事件推进后很快补发「🎬 入库完成」批次通知，应被抑制。
	notice := pluginsdk.PluginEvent{
		Type: pluginsdk.EventNoticeMessage,
		Payload: map[string]any{
			"mtype": "整理入库", "title": "🎬 入库完成：士兵荣耀 (2026)",
			"text": "季集：S01E01\n分类：国漫",
		},
	}
	if err := p.OnEvent(ctx, notice); err != nil {
		t.Fatalf("notice OnEvent: %v", err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for host.fetchCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	if host.fetchCount() != 1 {
		t.Fatalf("宿主重复入库通知应被抑制，只应收到 1 张整理卡片，fetch=%d", host.fetchCount())
	}
	if title, _ := fetchBodies(t, host)[0]["title"].(string); title != "整理入库完成" {
		t.Fatalf("唯一卡片应为整理入库完成，实际 %q", title)
	}
}

func TestWorkerOrganizeCardFailureFallsBackToHeldHostNotice(t *testing.T) {
	ctx := context.Background()
	host := newFakeHost()
	host.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		if strings.Contains(req.Body, "整理入库完成") {
			return nil, errors.New("simulated push failure")
		}
		return &pluginsdk.NetFetchResponse{StatusCode: 200, ContentType: "application/json", Body: `{"status":200,"data":true,"msg":"ok"}`}, nil
	}
	p := newPlugin()
	p.store = newStore(host, p.now)
	if _, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "server": "https://api.chuckfang.com", "nickname": "tester",
		"enrich_metadata": false, "aggregate_window": 1, "organize_window": 1,
	}}); err != nil {
		t.Fatalf("初始化失败: %v", err)
	}
	defer func() { _ = p.Stop(context.Background()) }()

	if err := p.OnEvent(ctx, pluginsdk.PluginEvent{
		Type:    pluginsdk.EventTransferComplete,
		Payload: transferPayload(1, "/media/tv/士兵荣耀/S01E01.mkv"),
	}); err != nil {
		t.Fatalf("transfer OnEvent: %v", err)
	}
	notice := pluginsdk.PluginEvent{
		Type: pluginsdk.EventNoticeMessage,
		Payload: map[string]any{
			"mtype": "整理入库", "title": "🎬 入库完成：士兵荣耀 (2026)",
			"text": "季集：S01E01\n分类：国漫",
		},
	}
	if err := p.OnEvent(ctx, notice); err != nil {
		t.Fatalf("notice OnEvent: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if bodies := fetchBodies(t, host); len(bodies) >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	bodies := fetchBodies(t, host)
	if len(bodies) != 2 {
		t.Fatalf("整理卡片失败后应补发宿主入库通知，fetch=%d bodies=%v", len(bodies), bodies)
	}
	if title, _ := bodies[0]["title"].(string); title != "整理入库完成" {
		t.Fatalf("首条应为失败的整理卡片请求，实际 %q", title)
	}
	if title, _ := bodies[1]["title"].(string); title != "🎬 入库完成：士兵荣耀 (2026)" {
		t.Fatalf("整理卡片失败后应补发暂存的宿主入库通知，实际 %q", title)
	}
}

func subscribeMatchedPayload(ep int, season int, torrent, site string) map[string]any {
	return map[string]any{
		"subscribe_id": float64(77), "title": "雪中悍刀行", "year": "2026", "media_type": "tv",
		"tmdb_id": float64(7788), "season": float64(season),
		"torrent_title": torrent, "site": site, "episode": ep,
	}
}

func downloadAddedPayload(season, ep int, torrent, hash string, size int64) map[string]any {
	se := "S0" + string(rune('0'+season)) + "E0" + string(rune('0'+ep))
	return map[string]any{
		"download_hash": hash, "downloader": "qb", "title": "雪中悍刀行",
		"title_year": "雪中悍刀行 (2026)", "torrent_title": torrent,
		"season_episode": se, "download_episodes": "",
		"tmdbid": float64(7788), "save_path": "/downloads/雪中悍刀行", "size": size,
		"subscribe_id": float64(77),
	}
}

func TestProcessBatchMergesSubscriptionAndDownloadPairsIntoOneCard(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()
	p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
	// 真实宿主 DTO：subscribe.matched 无集号字段，download.added 无 media_type/站点。
	// 模拟一次订阅命中 5 集，每集成对到达（共 10 条），应合并成 1 张卡片。
	evs := make([]pluginsdk.PluginEvent, 0, 10)
	for ep := 1; ep <= 5; ep++ {
		torrent := "Warriors Brisk in Snow S01E0" + string(rune('0'+ep)) + " 2160p WEB-DL"
		matched := subscribeMatchedPayload(ep, 1, torrent, "观众")
		delete(matched, "episode") // 宿主真实载荷不含 episode
		evs = append(evs,
			pluginsdk.PluginEvent{Type: pluginsdk.EventSubscribeMatched, Payload: matched},
			pluginsdk.PluginEvent{Type: pluginsdk.EventDownloadAdded, Payload: downloadAddedPayload(1, ep, torrent, "hash-"+string(rune('a'+ep)), int64(2<<30))},
		)
	}
	p.processBatch(ctx, evs)
	if host.fetchCount() != 1 {
		t.Fatalf("5 集订阅命中+下载（10 条事件）应合并为 1 张卡片，fetch=%d", host.fetchCount())
	}
	body := fetchBodies(t, host)[0]
	if body["title"] != "订阅命中并推送下载" || body["category"] != "订阅" {
		t.Fatalf("合并卡片标题/分类异常: %v", body)
	}
	msg, _ := body["msg"].(string)
	for _, want := range []string{
		"<th>订阅</th><td>雪中悍刀行（2026）</td>",
		"<th>季集</th><td>S01E01-E05</td>",
		"<th>状态</th><td>订阅命中 5 个种子，已推送 5 个下载任务</td>",
		"<th>站点</th><td>观众</td>",
		"<th>下载器</th><td>qb</td>",
		"<th>保存路径</th><td>/downloads/雪中悍刀行</td>",
		"… 等 5 个种子",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("合并卡片缺少 %q\nmsg=%s", want, msg)
		}
	}
	h, _, _ := p.store.Snapshot()
	if len(h) != 1 || h[0].Title != "订阅命中并推送下载" {
		t.Fatalf("合并卡片应只记录 1 条历史: %+v", h)
	}
}

func TestProcessBatchMergesSubscribeMatchedOnly(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()
	p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
	var evs []pluginsdk.PluginEvent
	for ep := 1; ep <= 3; ep++ {
		m := subscribeMatchedPayload(ep, 1, "雪中悍刀行 S01E0"+string(rune('0'+ep)), "观众")
		delete(m, "episode")
		evs = append(evs, pluginsdk.PluginEvent{Type: pluginsdk.EventSubscribeMatched, Payload: m})
	}
	p.processBatch(ctx, evs)
	if host.fetchCount() != 1 {
		t.Fatalf("3 条订阅命中应合并为 1 张卡片，fetch=%d", host.fetchCount())
	}
	body := fetchBodies(t, host)[0]
	if body["title"] != "订阅命中" || body["category"] != "订阅" {
		t.Fatalf("订阅命中合并卡片标题/分类异常: %v", body)
	}
	msg, _ := body["msg"].(string)
	for _, want := range []string{"<th>订阅</th><td>雪中悍刀行（2026）</td>", "<th>状态</th><td>订阅命中 3 个种子</td>", "S01"} {
		if !strings.Contains(msg, want) {
			t.Errorf("订阅命中合并卡片缺少 %q\nmsg=%s", want, msg)
		}
	}
}

func TestProcessBatchMergesDownloadAddedOnly(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()
	p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
	// 无 TMDB、无订阅来源时按「标题+年份」分组：year 从 title_year 拆分，与另一条无 year 的写法一致。
	d1 := downloadAddedPayload(2, 1, "雪花 S02E01", "h1", int64(1<<30))
	d1["tmdbid"] = float64(0)
	d2 := downloadAddedPayload(2, 2, "雪花 S02E02", "h2", int64(1<<30))
	d2["tmdbid"] = float64(0)
	p.processBatch(ctx, []pluginsdk.PluginEvent{
		{Type: pluginsdk.EventDownloadAdded, Payload: d1},
		{Type: pluginsdk.EventDownloadAdded, Payload: d2},
	})
	if host.fetchCount() != 1 {
		t.Fatalf("2 条同媒体下载事件应合并为 1 张卡片，fetch=%d", host.fetchCount())
	}
	body := fetchBodies(t, host)[0]
	if body["title"] != "已添加下载任务" || body["category"] != "资源下载" {
		t.Fatalf("下载合并卡片标题/分类异常: %v", body)
	}
	msg, _ := body["msg"].(string)
	for _, want := range []string{
		"<th>任务</th><td>雪中悍刀行（2026）</td>",
		"<th>季集</th><td>S02E01-E02</td>",
		"<th>状态</th><td>已添加 2 个下载任务</td>",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("下载合并卡片缺少 %q\nmsg=%s", want, msg)
		}
	}
}

func TestProcessBatchSingleEpisodePairMergesToCombinedCard(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()
	p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
	m := subscribeMatchedPayload(1, 1, "雪中悍刀行 S01E01", "观众")
	delete(m, "episode")
	p.processBatch(ctx, []pluginsdk.PluginEvent{
		{Type: pluginsdk.EventSubscribeMatched, Payload: m},
		{Type: pluginsdk.EventDownloadAdded, Payload: downloadAddedPayload(1, 1, "雪中悍刀行 S01E01", "h1", int64(1<<30))},
	})
	if host.fetchCount() != 1 {
		t.Fatalf("单集订阅命中+下载应合并为 1 张卡片，fetch=%d", host.fetchCount())
	}
	body := fetchBodies(t, host)[0]
	if body["title"] != "订阅命中并推送下载" {
		t.Fatalf("标题异常: %v", body["title"])
	}
	msg, _ := body["msg"].(string)
	if !strings.Contains(msg, "<th>季集</th><td>S01E01</td>") || !strings.Contains(msg, "订阅命中 1 个种子，已推送 1 个下载任务") {
		t.Errorf("单集合并卡片内容异常: %s", msg)
	}
}

func TestWorkerAggregatesSubscribeBurstAsync(t *testing.T) {
	ctx := context.Background()
	host := newFakeHost()
	p := newPlugin()
	p.store = newStore(host, p.now)
	if _, err := p.initWithHost(ctx, host, pluginsdk.InitRequest{Config: map[string]any{
		"enabled": true, "server": "https://api.chuckfang.com", "nickname": "tester",
		"enrich_metadata": false, "aggregate_window": 1,
	}}); err != nil {
		t.Fatalf("初始化失败: %v", err)
	}
	defer func() { _ = p.Stop(context.Background()) }()
	for ep := 1; ep <= 3; ep++ {
		m := subscribeMatchedPayload(ep, 1, "雪中悍刀行 S01E0"+string(rune('0'+ep)), "观众")
		delete(m, "episode")
		if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventSubscribeMatched, Payload: m}); err != nil {
			t.Fatalf("matched OnEvent: %v", err)
		}
		if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventDownloadAdded, Payload: downloadAddedPayload(1, ep, "雪中悍刀行 S01E0"+string(rune('0'+ep)), "h"+string(rune('a'+ep)), int64(1<<30))}); err != nil {
			t.Fatalf("download OnEvent: %v", err)
		}
	}
	deadline := time.Now().Add(4 * time.Second)
	for host.fetchCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	if host.fetchCount() != 1 {
		t.Fatalf("worker 应把 3 集成对订阅/下载事件合并为 1 次推送，fetch=%d", host.fetchCount())
	}
	msg, _ := fetchBodies(t, host)[0]["msg"].(string)
	if !strings.Contains(msg, "S01E01-E03") || !strings.Contains(msg, "已推送 3 个下载任务") {
		t.Errorf("异步合并卡片内容异常: %s", msg)
	}
}
