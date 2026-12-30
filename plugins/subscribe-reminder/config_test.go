package main

import (
	"reflect"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestDefaultConfigMatchesUpstreamFormDefaults(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.Enabled {
		t.Fatal("enabled 默认应为 false")
	}
	if cfg.OnlyOnce {
		t.Fatal("onlyonce 默认应为 false")
	}
	if got, ok := cfg.Time.(int); !ok || got != 9 {
		t.Fatalf("time 默认应为 int 9，实际 %#v", cfg.Time)
	}
	if !reflect.DeepEqual(cfg.Subtype, []string{"movie", "tv"}) {
		t.Fatalf("subtype 默认应为 [movie tv]，实际 %#v", cfg.Subtype)
	}
	if cfg.MsgType != "Subscribe" {
		t.Fatalf("msgtype 默认应为 Subscribe（订阅），实际 %#v", cfg.MsgType)
	}
	m := cfg.ToMap()
	if len(m) != 5 {
		t.Fatalf("ToMap 应只包含 5 个上游配置键，实际 %v", m)
	}
	for _, key := range []string{"enabled", "onlyonce", "time", "subtype", "msgtype"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("ToMap 缺少键 %s", key)
		}
	}
	if !reflect.DeepEqual(m["subtype"], []string{"movie", "tv"}) {
		t.Fatalf("ToMap subtype 不正确: %#v", m["subtype"])
	}
}

func TestParseConfigMapReproducesPythonTruthinessAndFallbacks(t *testing.T) {
	t.Run("defaults on nil", func(t *testing.T) {
		cfg := parseConfigMap(nil)
		if !reflect.DeepEqual(cfg, DefaultConfig()) {
			t.Fatalf("nil 配置应回退默认: %#v", cfg)
		}
	})
	t.Run("bool string is truthy like Python bool()", func(t *testing.T) {
		cfg := parseConfigMap(map[string]any{
			"enabled":  "false",
			"onlyonce": 0,
			"time":     "7",
			"subtype":  []any{"TV", "movie", "other"},
			"msgtype":  "Agent",
		})
		if !cfg.Enabled {
			t.Fatal(`enabled="false" 在 Python bool() 中为 True，应保持上游语义`)
		}
		if cfg.OnlyOnce {
			t.Fatal("onlyonce=0 应为 False")
		}
		if cfg.Time != "7" {
			t.Fatalf("time 应保留原始值，实际 %#v", cfg.Time)
		}
		if !reflect.DeepEqual(cfg.Subtype, []string{"TV", "movie", "other"}) {
			t.Fatalf("subtype 归一化不正确: %#v", cfg.Subtype)
		}
		if cfg.MsgType != "Agent" {
			t.Fatalf("msgtype 应为 Agent，实际 %#v", cfg.MsgType)
		}
		types := selectedTypes(cfg.Subtype)
		if !reflect.DeepEqual(types, map[string]bool{"movie": true, "tv": true}) {
			t.Fatalf("selectedTypes 应大小写归一且过滤未知值，实际 %v", types)
		}
	})
	t.Run("empty values use or defaults but time null is preserved", func(t *testing.T) {
		cfg := parseConfigMap(map[string]any{
			"enabled":  false,
			"onlyonce": false,
			"time":     nil,
			"subtype":  []any{},
			"msgtype":  "",
		})
		if cfg.Time != nil {
			t.Fatalf("显式 time=null 应保留为 nil，实际 %#v", cfg.Time)
		}
		if !reflect.DeepEqual(cfg.Subtype, []string{"movie", "tv"}) {
			t.Fatalf("空 subtype 应回退默认，实际 %#v", cfg.Subtype)
		}
		if cfg.MsgType != "Subscribe" {
			t.Fatalf("空 msgtype 应回退默认 Subscribe（订阅），实际 %#v", cfg.MsgType)
		}
	})
	t.Run("zero time is preserved and valid", func(t *testing.T) {
		cfg := parseConfigMap(map[string]any{"time": 0})
		if got, ok := cfg.Time.(int); !ok || got != 0 {
			t.Fatalf("time=0 应保留，实际 %#v", cfg.Time)
		}
		if _, ok := parseHourValue(cfg.Time); !ok {
			t.Fatal("hour 0 应为合法时间（午夜）")
		}
	})
	t.Run("subtype string is preserved for comma splitting", func(t *testing.T) {
		cfg := parseConfigMap(map[string]any{"subtype": "movie,tv"})
		if cfg.Subtype != "movie,tv" {
			t.Fatalf("字符串 subtype 应保留原值，实际 %#v", cfg.Subtype)
		}
		if got := selectedTypes(cfg.Subtype); !reflect.DeepEqual(got, map[string]bool{"movie": true, "tv": true}) {
			t.Fatalf("字符串 subtype 应按逗号解析，实际 %v", got)
		}
	})
}

// TestPlanMsgTypeMigration covers the one-time legacy → Subscribe migration
// decision table. The internal marker key must prevent repeated overwrites and
// preserve a user's explicit Plugin choice once the marker exists.
func TestPlanMsgTypeMigration(t *testing.T) {
	cases := []struct {
		name        string
		raw         map[string]any
		wantMigrate bool
		wantMarker  bool
	}{
		{name: "legacy Plugin name", raw: map[string]any{"msgtype": "Plugin"}, wantMigrate: true, wantMarker: true},
		{name: "legacy Plugin display value", raw: map[string]any{"msgtype": "插件"}, wantMigrate: true, wantMarker: true},
		{name: "legacy Plugin padded", raw: map[string]any{"msgtype": " Plugin "}, wantMigrate: true, wantMarker: true},
		{name: "marker set respects explicit Plugin", raw: map[string]any{"msgtype": "Plugin", msgTypeMigratedKey: true}, wantMigrate: false, wantMarker: false},
		{name: "marker set respects explicit Chinese Plugin", raw: map[string]any{"msgtype": "插件", msgTypeMigratedKey: true}, wantMigrate: false, wantMarker: false},
		{name: "marker set keeps other type", raw: map[string]any{"msgtype": "Agent", msgTypeMigratedKey: true}, wantMigrate: false, wantMarker: false},
		{name: "non-Plugin explicit type records marker only", raw: map[string]any{"msgtype": "Agent"}, wantMigrate: false, wantMarker: true},
		{name: "Subscribe explicit type records marker only", raw: map[string]any{"msgtype": "Subscribe"}, wantMigrate: false, wantMarker: true},
		{name: "false marker still migrates", raw: map[string]any{"msgtype": "Plugin", msgTypeMigratedKey: false}, wantMigrate: true, wantMarker: true},
		{name: "missing msgtype does not write", raw: map[string]any{"enabled": true}, wantMigrate: false, wantMarker: false},
		{name: "empty msgtype does not write", raw: map[string]any{"msgtype": ""}, wantMigrate: false, wantMarker: false},
		{name: "nil config", raw: nil, wantMigrate: false, wantMarker: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			migrate, marker := planMsgTypeMigration(tc.raw)
			if migrate != tc.wantMigrate || marker != tc.wantMarker {
				t.Fatalf("planMsgTypeMigration(%#v) = (migrate=%v, marker=%v), want (%v, %v)",
					tc.raw, migrate, marker, tc.wantMigrate, tc.wantMarker)
			}
		})
	}
}

// TestBuildInitConfigForSavePreservesUnknownKeysAndWritesMarker verifies the
// Init write path keeps unknown host keys, normalizes the five upstream keys,
// and always records the migration marker.
func TestBuildInitConfigForSavePreservesUnknownKeysAndWritesMarker(t *testing.T) {
	raw := map[string]any{
		"enabled":         true,
		"onlyonce":        true,
		"time":            9,
		"subtype":         []any{"movie"},
		"msgtype":         "Plugin",
		"unknown_extra":   "keep-me",
		"another_unknown": float64(7),
	}
	cfg := parseConfigMap(raw)
	cfg.MsgType = defaultMsgTypeName
	cfg.OnlyOnce = false
	saved := buildInitConfigForSave(raw, cfg)
	if saved["unknown_extra"] != "keep-me" || saved["another_unknown"] != float64(7) {
		t.Fatalf("回写应保留未知键: %#v", saved)
	}
	if saved["msgtype"] != "Subscribe" || saved["onlyonce"] != false {
		t.Fatalf("回写应覆盖 msgtype/onlyonce: %#v", saved)
	}
	if saved[msgTypeMigratedKey] != true {
		t.Fatalf("回写应写入迁移标记: %#v", saved)
	}
	for _, key := range []string{"enabled", "onlyonce", "time", "subtype", "msgtype", msgTypeMigratedKey} {
		if _, ok := saved[key]; !ok {
			t.Fatalf("回写缺少键 %s: %#v", key, saved)
		}
	}
}

func TestParseHourValueMatchesUpstreamValidation(t *testing.T) {
	cases := []struct {
		name  string
		value any
		hour  int
		ok    bool
	}{
		{"int 9", 9, 9, true},
		{"int 0", 0, 0, true},
		{"int 23", 23, 23, true},
		{"json float 9", float64(9), 9, true},
		{"string trimmed", " 9 ", 9, true},
		{"string zero padded", "09", 9, true},
		{"string plus", "+7", 7, true},
		{"out of range 24", "24", 0, false},
		{"negative", "-1", 0, false},
		{"bool true", true, 0, false},
		{"bool false", false, 0, false},
		{"nil", nil, 0, false},
		{"empty string", "", 0, false},
		{"float string", "9.0", 0, false},
		{"non numeric", "nine", 0, false},
		{"fraction", 9.5, 0, false},
		{"list", []any{9}, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hour, ok := parseHourValue(tc.value)
			if ok != tc.ok || (ok && hour != tc.hour) {
				t.Fatalf("parseHourValue(%#v) = (%d,%v), want (%d,%v)", tc.value, hour, ok, tc.hour, tc.ok)
			}
		})
	}
}

func TestMessageTypeMappingPreservesAllNineUpstreamOptions(t *testing.T) {
	if len(allMessageTypes) != 9 {
		t.Fatalf("V3 MessageType 应有 9 项，实际 %d", len(allMessageTypes))
	}
	expected := []messageTypeDef{
		{"Download", "资源下载"},
		{"Organize", "整理入库"},
		{"Subscribe", "订阅"},
		{"SiteMessage", "站点"},
		{"MediaServer", "媒体服务器"},
		{"Manual", "手动处理"},
		{"Plugin", "插件"},
		{"Agent", "智能体"},
		{"Other", "其它"},
	}
	if !reflect.DeepEqual(allMessageTypes, expected) {
		t.Fatalf("MessageType 顺序/文案与 V3 不一致: %#v", allMessageTypes)
	}
	for _, item := range expected {
		if got := resolveMessageType(item.Name); got != item {
			t.Fatalf("按名称 %s 映射失败: %#v", item.Name, got)
		}
		if got := resolveMessageType(item.Value); got != item {
			t.Fatalf("按显示值 %s 映射失败: %#v", item.Value, got)
		}
	}
	if got := resolveMessageType("unknown"); got.Name != "Manual" || got.Value != "手动处理" {
		t.Fatalf("未知值应回退 Manual/手动处理，实际 %#v", got)
	}
	if got := resolveMessageType(nil); got.Name != "Manual" {
		t.Fatalf("空值应回退 Manual，实际 %#v", got)
	}
	if got := resolveMessageType(" Plugin "); got.Name != "Plugin" {
		t.Fatalf("名称应去除首尾空白，实际 %#v", got)
	}
}

func TestResolveMediaIdentityMatchesV3PairRules(t *testing.T) {
	cases := []struct {
		source string
		id     string
		wantS  string
		wantID string
	}{
		{"tmdb", "550", "themoviedb", "550"},
		{"TheMovieDB", " 550 ", "themoviedb", "550"},
		{"douban", "34912145", "douban", "34912145"},
		{"bangumi", "123", "bangumi", "123"},
		{"imdb", "tt0137523", "imdb", "tt0137523"},
		{"tvdb", "81189", "tvdb", "81189"},
		{"audio_db", "x", "theaudiodb", "x"},
		{"douban_music", "x", "doubanmusic", "x"},
		{"my.plugin-source_1", "x", "my.plugin-source_1", "x"},
		{"", "550", "", ""},
		{"tmdb", "", "", ""},
		{"tmdb", "0", "", ""},
		{"tmdb", " 0 ", "", ""},
		{"bad source!", "x", "", ""},
	}
	for _, tc := range cases {
		s, id := resolveMediaIdentity(tc.source, tc.id)
		if s != tc.wantS || id != tc.wantID {
			t.Fatalf("resolveMediaIdentity(%q,%q) = (%q,%q), want (%q,%q)", tc.source, tc.id, s, id, tc.wantS, tc.wantID)
		}
	}
}

func TestDateMatchesDisplayNameAndImage(t *testing.T) {
	dateCases := []struct {
		value string
		date  string
		want  bool
	}{
		{"2026-12-29T00:00:00", "2026-12-29", true},
		{"2026-12-29", "2026-12-29", true},
		{"2026-12-30", "2026-12-29", false},
		{"2026-12-29 ", "2026-12-29", false},
		{"", "2026-12-29", false},
		{"2026-12-29T23:59:59+08:00", "2026-12-29", true},
	}
	for _, tc := range dateCases {
		if got := dateMatches(tc.value, tc.date); got != tc.want {
			t.Fatalf("dateMatches(%q,%q)=%v, want %v", tc.value, tc.date, got, tc.want)
		}
	}
	sub := &pluginsdk.SubscribeItem{Name: "示例媒体", Year: "2026", Backdrop: "backdrop.jpg", Poster: "poster.jpg"}
	if got := displayName(sub); got != "示例媒体 (2026)" {
		t.Fatalf("displayName 应包含年份: %q", got)
	}
	if got := imageFor(sub); got != "backdrop.jpg" {
		t.Fatalf("image 应优先 backdrop: %q", got)
	}
	sub.Year = ""
	sub.Backdrop = ""
	if got := displayName(sub); got != "示例媒体" {
		t.Fatalf("无年份时 displayName 不应带括号: %q", got)
	}
	if got := imageFor(sub); got != "poster.jpg" {
		t.Fatalf("backdrop 为空时应回退 poster: %q", got)
	}
}
