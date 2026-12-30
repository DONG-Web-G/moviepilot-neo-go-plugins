package main

import (
	"context"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestSubscribePosterImageURLNormalizesRelativeAndHTTPS(t *testing.T) {
	cases := map[string]string{
		"/abc.jpg":                              "https://image.tmdb.org/t/p/w500/abc.jpg",
		"/t/p/w500/def.jpg":                     "https://image.tmdb.org/t/p/w500/def.jpg",
		"/t/p/original/ghi.jpg":                 "https://image.tmdb.org/t/p/original/ghi.jpg",
		"https://image.tmdb.org/t/p/w500/x.jpg": "https://image.tmdb.org/t/p/w500/x.jpg",
		"http://image.tmdb.org/t/p/w500/x.jpg":  "", // 卡片仅允许 HTTPS 图片
		"//evil.example/x.jpg":                  "",
		"":                                      "",
	}
	for in, want := range cases {
		if got := subscribePosterImageURL(in); got != want {
			t.Fatalf("subscribePosterImageURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLifecycleRelativePosterSurvivesWithoutMetadataEnrich(t *testing.T) {
	now, _ := fixedClock(t)
	p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)

	// 复刻宿主 sanitizeSubscribeLifecyclePayload 的 JSON 输出键（name/type/tmdbid/poster 相对路径）
	payload := map[string]any{
		"subscribe_id": 88, "name": "相对海报剧", "year": "2026", "type": "tv", "tmdbid": 0,
		"season": 1, "state": "N", "poster": "/rel_poster.jpg",
	}
	if err := p.OnEvent(context.Background(), pluginsdk.PluginEvent{Type: pluginsdk.EventSubscribeAdded, Payload: payload}); err != nil {
		t.Fatalf("OnEvent 失败: %v", err)
	}
	body := decodeLastBody(t, host)
	if msg := hStr(body["msg"]); !strings.Contains(msg, "https://image.tmdb.org/t/p/w500/rel_poster.jpg") {
		t.Fatalf("相对 poster 未转成 HTTPS 海报嵌入卡片: %s", msg)
	}
}
