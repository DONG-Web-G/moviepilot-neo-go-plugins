package main

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// TestMessageCategoriesMatchHostV1017 固化宿主 v1.0.17 #535 的 10 个规范分类集合与顺序。
func TestMessageCategoriesMatchHostV1017(t *testing.T) {
	want := []string{"资源下载", "整理入库", "订阅", "站点", "115风控", "媒体服务器", "手动处理", "插件", "智能体", "系统"}
	if !reflect.DeepEqual(MessageCategories, want) {
		t.Fatalf("MessageCategories = %v, want %v", MessageCategories, want)
	}
	if len(MessageCategories) != 10 {
		t.Fatalf("规范分类数量应为 10，实际 %d", len(MessageCategories))
	}
	// 每个规范分类必须被 isKnownCategory 识别，且 UI 选项与之一一对应。
	opts := categoryOptions()
	if len(opts) != len(MessageCategories) {
		t.Fatalf("分类选项数量 = %d, want %d", len(opts), len(MessageCategories))
	}
	for i, cat := range MessageCategories {
		if !isKnownCategory(cat) {
			t.Errorf("规范分类 %q 未被 isKnownCategory 识别", cat)
		}
		if opts[i].Value != cat || opts[i].Label != cat {
			t.Errorf("分类选项 #%d = %+v, want %q", i, opts[i], cat)
		}
	}
	// 声明式 UISchema 与 iframe /state 共用 configFieldSpecs 的 msgtypes 选项，必须包含全部 10 类。
	var msgtypeOptions []pluginsdk.UIOption
	for _, f := range configFieldSpecs() {
		if f.Key == "msgtypes" {
			msgtypeOptions = f.Options
		}
	}
	if len(msgtypeOptions) != len(MessageCategories) {
		t.Fatalf("msgtypes 表单选项数量 = %d, want %d", len(msgtypeOptions), len(MessageCategories))
	}
	for i, cat := range MessageCategories {
		if msgtypeOptions[i].Value != cat || msgtypeOptions[i].Label != cat {
			t.Errorf("msgtypes 表单选项 #%d = %+v, want %q", i, msgtypeOptions[i], cat)
		}
	}
	// 配置解析应把别名归一化为规范分类、去重并按宿主顺序排列。
	cfg := mustConfig(t, map[string]any{"msgtypes": []any{"Agent", "guangya", "智能体", "115风控", "ai_agent", "CustomNote"}})
	if strings.Join(cfg.MsgTypes, ",") != "115风控,智能体" {
		t.Fatalf("msgtypes 规范化结果 = %v, want [115风控 智能体]（自定义/未知值按既有行为丢弃）", cfg.MsgTypes)
	}
}

// TestNormalizeCategoryMatchesHostV1017 与宿主 internal/notify/queue.go NormalizeNotificationCategory 对照。
func TestNormalizeCategoryMatchesHostV1017(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		// V3 MessageType 全部 9 项（中英文枚举）
		{"资源下载", "资源下载"},
		{"Download", "资源下载"},
		{"download", "资源下载"},
		{"整理入库", "整理入库"},
		{"Organize", "整理入库"},
		{"organize", "整理入库"},
		{"订阅", "订阅"},
		{"Subscribe", "订阅"},
		{"站点", "站点"},
		{"SiteMessage", "站点"},
		{"sitemessage", "站点"},
		{"媒体服务器", "媒体服务器"},
		{"MediaServer", "媒体服务器"},
		{"手动处理", "手动处理"},
		{"Manual", "手动处理"},
		{"插件", "插件"},
		{"Plugin", "插件"},
		{"plugin", "插件"},
		{"插件消息", "插件"},
		{"智能体", "智能体"},
		{"Agent", "智能体"},
		{"agent", "智能体"},
		{"AIAgent", "智能体"},
		{"ai_agent", "智能体"},
		{"其它", "系统"},
		{"其他", "系统"},
		{"Other", "系统"},
		{"系统", "系统"},
		{"系统通知", "系统"},
		{"系统与插件", "系统"},
		{"工作流", "系统"},
		{"workflow", "系统"},
		{"告警", "系统"},
		{"alert", "系统"},
		// 兼容别名
		{"下载", "资源下载"},
		{"downloadAdded", "资源下载"},
		{"整理", "整理入库"},
		{"入库", "整理入库"},
		{"organizeSuccess", "整理入库"},
		{"transfer", "整理入库"},
		{"strm", "整理入库"},
		{"订阅动态", "订阅"},
		{"subscribeAdded", "订阅"},
		{"subscribeComplete", "订阅"},
		{"站点与签到", "站点"},
		{"站点签到", "站点"},
		{"site", "站点"},
		{"115风控", "115风控"},
		{"115 风控", "115风控"},
		{"115", "115风控"},
		{"CloudGuard", "115风控"},
		{"cloud115", "115风控"},
		{"u115", "115风控"},
		{"cloud139", "115风控"},
		{"u139", "115风控"},
		{"cloudguangya", "115风控"},
		{"guangya", "115风控"},
		{"媒体库通知", "媒体服务器"},
		{"媒体播放", "媒体服务器"},
		{"emby", "媒体服务器"},
		{"jellyfin", "媒体服务器"},
		{"plex", "媒体服务器"},
		// 未知/自定义分类保持原样（宿主同语义；宿主内部「交互」不作别名、「手动」不是「手动处理」别名）
		{"交互", "交互"},
		{"手动", "手动"},
		{"CustomNote", "CustomNote"},
		{" 订阅 ", "订阅"},
	}
	for _, tc := range cases {
		if got := normalizeCategory(tc.raw); got != tc.want {
			t.Errorf("normalizeCategory(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	if got := normalizeCategory(""); got != "" {
		t.Errorf("normalizeCategory(\"\") = %q, want empty", got)
	}
}

// TestCategoryAllowedMatchesHostMatrix 对齐宿主 channelAllowsCategory 的向后兼容回退矩阵。
func TestCategoryAllowedMatchesHostMatrix(t *testing.T) {
	cases := []struct {
		name      string
		msgtypes  []string
		rawCat    string
		wantAllow bool
	}{
		// 留空：全部放行
		{"empty_allows_plugin", nil, "Plugin", true},
		{"empty_allows_custom", nil, "CustomNote", true},
		{"empty_allows_agent", nil, "Agent", true},

		// 推荐基线：仅选「系统」时兼容放行插件/智能体/手动处理/115风控/自定义，但仍拦截普通业务类
		{"sys_allows_plugin", []string{"系统"}, "插件", true},
		{"sys_allows_agent", []string{"系统"}, "Agent", true},
		{"sys_allows_manual", []string{"系统"}, "Manual", true},
		{"sys_allows_115", []string{"系统"}, "guangya", true},
		{"sys_allows_unknown", []string{"系统"}, "CustomNote", true},
		{"sys_allows_other", []string{"系统"}, "Other", true},
		{"sys_allows_interaction_as_custom", []string{"系统"}, "交互", true},
		{"sys_blocks_download", []string{"系统"}, "Download", false},
		{"sys_blocks_organize", []string{"系统"}, "Organize", false},
		{"sys_blocks_subscribe", []string{"系统"}, "Subscribe", false},

		// 仅选「插件」：放行插件与自定义，拦截系统/智能体/手动处理
		{"plugin_allows_plugin", []string{"插件"}, "plugin", true},
		{"plugin_allows_custom", []string{"插件"}, "CustomNote", true},
		{"plugin_allows_interaction", []string{"插件"}, "交互", true},
		{"plugin_blocks_system", []string{"插件"}, "Other", false},
		{"plugin_blocks_agent", []string{"插件"}, "Agent", false},
		{"plugin_blocks_manual", []string{"插件"}, "Manual", false},

		// 仅业务白名单：拒绝插件/智能体/手动处理/系统/自定义
		{"biz_allows_organize", []string{"整理入库"}, "Organize", true},
		{"biz_blocks_plugin", []string{"整理入库"}, "Plugin", false},
		{"biz_blocks_agent", []string{"整理入库"}, "Agent", false},
		{"biz_blocks_manual", []string{"整理入库"}, "Manual", false},
		{"biz_blocks_system", []string{"整理入库"}, "Other", false},
		{"biz_blocks_custom", []string{"整理入库"}, "CustomNote", false},
		{"biz_blocks_interaction", []string{"整理入库"}, "交互", false},

		// 显式勾选智能体/手动处理/115风控：精准放行自身
		{"agent_allows_agent", []string{"智能体"}, "ai_agent", true},
		{"agent_blocks_manual", []string{"智能体"}, "手动处理", false},
		{"agent_blocks_plugin", []string{"智能体"}, "插件", false},
		{"manual_allows_manual", []string{"手动处理"}, "Manual", true},
		{"manual_blocks_agent", []string{"手动处理"}, "Agent", false},
		{"risk_allows_guangya", []string{"115风控"}, "cloudguangya", true},
		{"risk_blocks_plugin", []string{"115风控"}, "plugin", false},

		// 业务 + 系统组合
		{"biz_sys_allows_download", []string{"资源下载", "系统"}, "download", true},
		{"biz_sys_allows_custom", []string{"资源下载", "系统"}, "CustomNote", true},
		{"biz_sys_blocks_subscribe", []string{"资源下载", "系统"}, "Subscribe", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{MsgTypes: tc.msgtypes}
			if got := categoryAllowed(cfg, tc.rawCat); got != tc.wantAllow {
				t.Fatalf("categoryAllowed(%v, %q) = %v, want %v", tc.msgtypes, tc.rawCat, got, tc.wantAllow)
			}
		})
	}
}

// TestNoticeCategoryV1017 验证 notice.message 的 mtype 归一化：缺省→系统、别名→规范分类、自定义原样。
func TestNoticeCategoryV1017(t *testing.T) {
	cases := map[string]string{
		"":                   "系统",
		"其它":                 "系统",
		"Other":              "系统",
		"Agent":              "智能体",
		"ai_agent":           "智能体",
		"guangya":            "115风控",
		"cloudguangya":       "115风控",
		"SubscribeAdded":     "订阅",
		"Download":           "资源下载",
		"插件消息":               "插件",
		"交互":                 "交互",
		"CustomPluginNotice": "CustomPluginNotice",
	}
	for raw, want := range cases {
		if got := noticeCategory(raw); got != want {
			t.Errorf("noticeCategory(%q) = %q, want %q", raw, got, want)
		}
	}
}

// TestNoticeFilterHostV1017Fallback 经 OnEvent 端到端验证 #535 新增分类、别名与回退过滤。
func TestNoticeFilterHostV1017Fallback(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()

	cases := []struct {
		name         string
		msgtypes     []string
		mtype        string
		wantFetch    int
		wantCategory string
	}{
		{name: "agent_selected", msgtypes: []string{"智能体"}, mtype: "Agent", wantFetch: 1, wantCategory: "智能体"},
		{name: "agent_alias_ai_agent", msgtypes: []string{"智能体"}, mtype: "ai_agent", wantFetch: 1, wantCategory: "智能体"},
		{name: "agent_not_selected", msgtypes: []string{"插件"}, mtype: "Agent", wantFetch: 0},
		{name: "sys_fallback_plugin", msgtypes: []string{"系统"}, mtype: "Plugin", wantFetch: 1, wantCategory: "插件"},
		{name: "sys_fallback_agent", msgtypes: []string{"系统"}, mtype: "Agent", wantFetch: 1, wantCategory: "智能体"},
		{name: "sys_fallback_manual", msgtypes: []string{"系统"}, mtype: "Manual", wantFetch: 1, wantCategory: "手动处理"},
		{name: "sys_fallback_custom", msgtypes: []string{"系统"}, mtype: "CC通知", wantFetch: 1, wantCategory: "CC通知"},
		{name: "sys_blocks_download", msgtypes: []string{"系统"}, mtype: "Download", wantFetch: 0},
		{name: "plugin_fallback_custom", msgtypes: []string{"插件"}, mtype: "CC通知", wantFetch: 1, wantCategory: "CC通知"},
		{name: "plugin_blocks_agent", msgtypes: []string{"插件"}, mtype: "Agent", wantFetch: 0},
		{name: "guangya_alias", msgtypes: []string{"115风控"}, mtype: "guangya", wantFetch: 1, wantCategory: "115风控"},
		{name: "subscribe_alias", msgtypes: []string{"订阅"}, mtype: "SubscribeAdded", wantFetch: 1, wantCategory: "订阅"},
		{name: "biz_only_blocks_custom", msgtypes: []string{"订阅"}, mtype: "CC通知", wantFetch: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, host := newReadyPlugin(t, map[string]any{"msgtypes": tc.msgtypes}, now)
			if err := p.OnEvent(ctx, noticeEvent(map[string]any{"mtype": tc.mtype, "title": "标题", "text": "正文"})); err != nil {
				// worker 未就绪时同步处理；过滤跳过不会返回错误。
				t.Fatalf("OnEvent: %v", err)
			}
			if got := host.fetchCount(); got != tc.wantFetch {
				t.Fatalf("fetchCount = %d, want %d", got, tc.wantFetch)
			}
			if tc.wantFetch == 0 {
				return
			}
			body := decodeLastBody(t, host)
			if body["category"] != tc.wantCategory {
				t.Fatalf("category = %v, want %q", body["category"], tc.wantCategory)
			}
		})
	}
}

// TestManualSendCategoryNormalized 验证 /send 的标准分类、别名与自定义分类行为。
func TestManualSendCategoryNormalized(t *testing.T) {
	now, _ := fixedClock(t)
	cases := []struct {
		name     string
		category string
		want     string
	}{
		{name: "default_plugin", category: "", want: "插件"},
		{name: "alias_download", category: "下载", want: "资源下载"},
		{name: "alias_agent", category: "Agent", want: "智能体"},
		{name: "alias_cloudguangya", category: "guangya", want: "115风控"},
		{name: "alias_cloudguangya_long", category: "cloudguangya", want: "115风控"},
		{name: "legacy_other_to_system", category: "其它", want: "系统"},
		{name: "custom_kept", category: "CC通知", want: "CC通知"},
		{name: "custom_truncated_to_10_runes", category: "CustomThirdPartyNotice", want: "CustomThir"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, host := newReadyPlugin(t, nil, now)
			body := map[string]any{"title": "标题", "text": "正文"}
			if tc.category != "" {
				body["category"] = tc.category
			}
			out := okJSON(t, p.HandleAction(context.Background(), actionReq("/send", "POST", body)))
			if out["success"] != true {
				t.Fatalf("send failed: %v", out)
			}
			if host.fetchCount() != 1 {
				t.Fatalf("fetchCount = %d, want 1", host.fetchCount())
			}
			payload := decodeLastBody(t, host)
			if payload["category"] != tc.want {
				t.Fatalf("category = %v, want %q", payload["category"], tc.want)
			}
		})
	}
}

// TestActionRoutesForLongActions 校验 /send、/config 的声明式超时（admin，180s）与内置清单一致，
// 避免宿主默认 60s 提前取消 413 分档/保存后测试。
func TestActionRoutesForLongActions(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil || m == nil {
		t.Fatalf("manifest.yaml 校验失败: %v", err)
	}
	want := map[string]int{"/send": 180, "/config": 180}
	if len(m.ActionRoutes) != len(want) {
		t.Fatalf("action_routes = %+v, want %v", m.ActionRoutes, want)
	}
	for _, rt := range m.ActionRoutes {
		prefix, err := pluginsdk.ValidateActionRoutePrefix(rt.Prefix)
		if err != nil {
			t.Fatalf("action_routes.prefix 非法: %v", err)
		}
		timeout, ok := want[prefix]
		if !ok {
			t.Fatalf("未知 action_routes 前缀: %q", prefix)
		}
		if rt.TimeoutSeconds != timeout {
			t.Errorf("%s timeout_seconds = %d, want %d", prefix, rt.TimeoutSeconds, timeout)
		}
		if rt.TimeoutSeconds <= 60 || rt.TimeoutSeconds > pluginsdk.MaxActionRouteTimeoutSeconds {
			t.Errorf("%s timeout_seconds = %d 超出 (60, %d]", prefix, rt.TimeoutSeconds, pluginsdk.MaxActionRouteTimeoutSeconds)
		}
		if rt.MinRole != "admin" {
			t.Errorf("%s min_role = %q, want admin（保持现有管理员动作语义）", prefix, rt.MinRole)
		}
	}
	// 内置清单与 manifest.yaml 必须声明同一组动作路由。
	builtin := builtinManifest()
	if !reflect.DeepEqual(builtin.ActionRoutes, m.ActionRoutes) {
		t.Fatalf("内置 action_routes 与 manifest.yaml 不一致:\n builtin=%+v\n yaml=%+v", builtin.ActionRoutes, m.ActionRoutes)
	}
	// /test 仍走宿主内置 10m 长动作兜底，不应被显式规则降低预算。
	for _, rt := range m.ActionRoutes {
		if rt.Prefix == "/test" {
			t.Fatalf("/test 不应声明 action_routes，宿主内置 10m 兜底更宽松")
		}
	}
	// iframe 保存配置的桥接等待需覆盖同一超时（毫秒）。
	raw, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "api('/config', 'POST', body, 180000)") {
		t.Errorf("ui/index.html 的 /config 桥接超时应为 180000ms，与 action_routes 对齐")
	}
}

// TestDownloadAddedEventAdaptsNewFields 验证宿主 v1.0.17 #537 / main #561 的 download.added 新字段：
// title_year/media_type/season_episode/site_name/torrent_title/tmdbid 用于卡片与 TMDB 补全；
// genre_ids 三态（缺失/显式空/非空）不被消费，不影响过滤与卡片内容。
func TestDownloadAddedEventAdaptsNewFields(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()

	t.Run("new fields and tmdb enrichment", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		var tmdbCalls int
		host.tmdbFn = func(mediaType string, tmdbID int, language string) (*pluginsdk.TMDBMetadataResponse, error) {
			tmdbCalls++
			if mediaType != "tv" || tmdbID != 561001 {
				return nil, fmt.Errorf("unexpected tmdb request: %s/%d", mediaType, tmdbID)
			}
			return &pluginsdk.TMDBMetadataResponse{
				MediaType: mediaType, TMDBID: tmdbID, Title: "星尘物语", PosterPath: "/poster.jpg",
				VoteAverage: 8.2, Genres: []string{"动画", "动作冒险"}, Overview: "一段简介",
			}, nil
		}
		payload := map[string]any{
			"download_hash": "abc123", "downloader": "qB",
			"title": "星尘物语", "title_year": "星尘物语 (2026)", "media_type": "tv",
			"season_episode": "S01E01-E03", "download_episodes": "E01-E03",
			"site_name": "ExampleIndexer", "torrent_title": "星尘物语 S01E01 1080p",
			"size": int64(1073741824), "save_path": "/downloads/tv",
			"subscribe_id": 7, "tmdbid": 561001, "genre_ids": []int{16, 10759},
		}
		if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventDownloadAdded, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		if host.fetchCount() != 1 || tmdbCalls != 1 {
			t.Fatalf("fetch=%d tmdb=%d, want 1/1", host.fetchCount(), tmdbCalls)
		}
		body := decodeLastBody(t, host)
		if body["title"] != "已添加下载任务" || body["category"] != "资源下载" {
			t.Fatalf("下载事件卡片标题/分类异常: %v", body)
		}
		if body["url"] != "https://www.themoviedb.org/tv/561001" {
			t.Fatalf("下载事件应带 TMDB 链接: %v", body["url"])
		}
		msg, _ := body["msg"].(string)
		for _, want := range []string{
			"<th>任务</th><td>星尘物语 (2026)</td>",
			"<th>季集</th><td>S01E01-E03</td>",
			"<th>媒体类型</th><td>电视剧</td>",
			"<th>种子</th><td>星尘物语 S01E01 1080p</td>",
			"<th>站点</th><td>ExampleIndexer</td>",
			"<th>下载器</th><td>qB</td>",
			"<th>大小</th><td>1.00 GB</td>",
			"<th>保存路径</th><td>/downloads/tv</td>",
			"<th>订阅 ID</th><td>7</td>",
			"<th>评分</th><td>8.2/10</td>",
			"<th>类型</th><td>动画 / 动作冒险</td>",
			"<th>简介</th><td>一段简介</td>",
			"https://image.tmdb.org/t/p/w500/poster.jpg",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("下载事件卡片缺少 %q: %s", want, msg)
			}
		}
	})

	t.Run("genre_ids tri-state is ignored", func(t *testing.T) {
		// 三个变体除 genre_ids 外完全相同：关闭事件去重，确保每条事件都会推送以便逐条比对卡片。
		p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false, "dedup_enabled": false}, now)
		base := map[string]any{
			"download_hash": "h1", "downloader": "qB",
			"title": "星尘物语", "title_year": "星尘物语 (2026)", "media_type": "电视剧",
			"season_episode": "S01E01", "torrent_title": "星尘物语 S01E01", "site_name": "站",
			"size": int64(1024), "save_path": "/downloads/tv",
		}
		variants := []map[string]any{
			{},                                // 缺失 = 题材未知
			{"genre_ids": []any{}},            // 显式空列表 = 已判定无题材
			{"genre_ids": []any{float64(16)}}, // 非空 = 已知题材 ID
			{"genre_ids": []int{16, 10759}},   // 非空（进程内直传）
		}
		var bodies []string
		for i, extra := range variants {
			payload := make(map[string]any, len(base)+1)
			for k, v := range base {
				payload[k] = v
			}
			for k, v := range extra {
				payload[k] = v
			}
			if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventDownloadAdded, Payload: payload}); err != nil {
				t.Fatalf("variant %d OnEvent: %v", i, err)
			}
			body := decodeLastBody(t, host)
			msg, _ := body["msg"].(string)
			bodies = append(bodies, msg)
		}
		if host.fetchCount() != len(variants) {
			t.Fatalf("fetchCount = %d, want %d", host.fetchCount(), len(variants))
		}
		for i, msg := range bodies {
			if msg != bodies[0] {
				t.Errorf("genre_ids 三态不应改变卡片: variant %d 与 variant 0 不同", i)
			}
			if strings.Contains(msg, "<th>类型</th>") {
				t.Errorf("未启用 TMDB 补全时不应凭数字 genre_ids 生成「类型」行: %s", msg)
			}
			if !strings.Contains(msg, "<th>媒体类型</th><td>电视剧</td>") || !strings.Contains(msg, "<th>季集</th><td>S01E01</td>") {
				t.Errorf("新字段未生效: %s", msg)
			}
		}
	})

	t.Run("metadata failure still delivers", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		host.tmdbFn = func(string, int, string) (*pluginsdk.TMDBMetadataResponse, error) {
			return nil, fmt.Errorf("tmdb unavailable")
		}
		payload := map[string]any{
			"download_hash": "h2", "downloader": "qB", "title": "无元数据",
			"media_type": "电影", "tmdbid": 404001, "site_name": "站",
		}
		if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventDownloadAdded, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		if host.fetchCount() != 1 {
			t.Fatalf("元数据失败时仍应推送: %d", host.fetchCount())
		}
		msg, _ := decodeLastBody(t, host)["msg"].(string)
		if !strings.Contains(msg, "<th>任务</th><td>无元数据</td>") || !strings.Contains(msg, "<th>媒体类型</th><td>电影</td>") {
			t.Fatalf("元数据失败降级卡片异常: %s", msg)
		}
	})
}
