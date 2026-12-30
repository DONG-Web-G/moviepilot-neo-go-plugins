package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestDefaultConfigAndStyleMapping(t *testing.T) {
	cfg := defaultConfig()
	if cfg.Enabled || cfg.DryRun || cfg.Delay != 60 || cfg.MaxLibraries != 10 {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if !cfg.UsePrimary || !cfg.ShowLibraryTitle || cfg.ShowItemCount {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	checks := []struct {
		base, variant string
		style         string
		animated      bool
	}{
		{styleSingle, "1", "spotlight", false},
		{styleMulti, "1", "mosaic", false},
		{styleMulti, "2", "mosaic_focus", false},
		{styleMulti, "3", "split", false},
		{styleMulti, "4", "triptych", false},
		{stylePoster, "1", "filmstrip", false},
		{styleAnimated, "1", "filmstrip", true},
		{styleAnimatedDiag, "1", "diagonal", true},
		{styleAnimatedWedge, "1", "wedge", true},
		{styleDiagonal, "1", "diagonal", false},
		{styleWedge, "1", "wedge", false},
		{styleCinema, "1", "cinema", false},
	}
	for _, tc := range checks {
		cfg.CoverStyleBase = tc.base
		cfg.CoverStyleVariant = tc.variant
		gotStyle, gotAnimated := cfg.StyleInfo()
		if gotStyle != tc.style || gotAnimated != tc.animated {
			t.Errorf("%s/%s => %s/%v, want %s/%v", tc.base, tc.variant, gotStyle, gotAnimated, tc.style, tc.animated)
		}
	}
}

func TestConfigClampAndNormalize(t *testing.T) {
	raw := map[string]any{
		"enabled": "true", "cron": "  5 1 * * *  ", "trigger_event": "organizer.completed",
		"delay": 9999, "max_libraries": 0, "dry_run": 1,
		"cover_style_base": "unknown", "cover_style_variant": "9",
		"zh_font_size": 5, "en_font_size": 999, "resolution": "bad",
		"custom_width": 1, "custom_height": 99999, "source_limit": 0,
		"blur_radius": 1000, "background_mode": "bad", "text_finish": "bad",
		"background_mix": -5, "background_light": 500, "background_grain": 99,
		"animation_direction": "bad", "jpeg_quality": 10, "animation_format": "avif",
		"animation_colors": 64, "animation_duration": 100, "animation_fps": 0,
		"animation_resolution": "1x1", "covers_history_limit_per_library": 999,
		"covers_page_history_limit": 1, "unknown_future_key": "keep-me",
		"selected_servers": []any{"s1", " s1 ", "s2", ""},
		"title_map":        map[string]any{"1": map[string]any{"title": "X"}},
	}
	cfg, warnings := parseConfig(raw)
	if !cfg.Enabled || cfg.Cron != "5 1 * * *" || cfg.TriggerEvent != "organizer.completed" {
		t.Fatalf("enabled/cron/trigger: %+v", cfg)
	}
	if cfg.Delay != 3600 || cfg.MaxLibraries != 1 || !cfg.DryRun {
		t.Errorf("delay/max/dry: %+v", cfg)
	}
	if cfg.CoverStyleBase != styleMulti || cfg.CoverStyleVariant != "1" {
		t.Errorf("style normalize: %+v", cfg)
	}
	if cfg.ZHFontSize != 20 || cfg.ENFontSize != 240 || cfg.Resolution != "1080p" {
		t.Errorf("font/resolution: %+v", cfg)
	}
	if cfg.CustomWidth != 320 || cfg.CustomHeight != 4320 || cfg.SourceLimit != 1 {
		t.Errorf("custom/source: %+v", cfg)
	}
	if cfg.BlurRadius != 80 || cfg.BackgroundMode != "blurred" || cfg.TextFinish != "shadow" ||
		cfg.BackgroundMix != 0 || cfg.BackgroundLight != 100 || cfg.BackgroundGrain != 10 ||
		cfg.AnimationDirection != "up" || cfg.JPEGQuality != 75 {
		t.Errorf("style numeric: %+v", cfg)
	}
	if cfg.AnimationFormat != "gif" || cfg.AnimationColors != 192 || cfg.AnimationDuration != 60 ||
		cfg.AnimationFPS != 1 || cfg.AnimationResolution != "400x225" {
		t.Errorf("animation: %+v", cfg)
	}
	if cfg.CoversHistoryLimitPerLibrary != 100 || cfg.CoversPageHistoryLimit != 10 {
		t.Errorf("history limits: %+v", cfg)
	}
	if !reflect.DeepEqual(cfg.SelectedServers, []string{"s1", "s2"}) {
		t.Errorf("selected servers: %#v", cfg.SelectedServers)
	}
	m := cfg.ToMap()
	if m["unknown_future_key"] != "keep-me" {
		t.Errorf("unknown key not preserved: %#v", m["unknown_future_key"])
	}
	if len(warnings) == 0 {
		t.Errorf("expected warnings for invalid enum values")
	}
}

func TestTitlesMatchUpstreamCases(t *testing.T) {
	lib := pluginsdk.MediaServerLibrary{ID: "1", Name: "外语电影", CollectionType: "movies"}
	cases := []struct {
		raw       map[string]any
		wantTitle string
		wantSub   string
	}{
		{map[string]any{}, "外语电影", ""},
		{map[string]any{"title_config": ""}, "外语电影", ""},
		{map[string]any{"title_config": "外语电影=精选电影"}, "精选电影", ""},
		{map[string]any{"title_config": "外语电影=精选电影|"}, "精选电影", ""},
		{map[string]any{"title_config": "外语电影=精选电影|   "}, "精选电影", ""},
		{map[string]any{"title_config": "外语电影=精选电影|WORLD CINEMA"}, "精选电影", "WORLD CINEMA"},
		{map[string]any{"title_map": map[string]any{"1": map[string]any{"subtitle": ""}}}, "外语电影", ""},
		{map[string]any{"title_map": map[string]any{"1": map[string]any{"subtitle": "CUSTOM"}}}, "外语电影", "CUSTOM"},
		{map[string]any{"title_map": map[string]any{"1": "自定义标题"}}, "自定义标题", ""},
		{map[string]any{"title_map": map[string]any{}, "title_config": "外语电影=外语电影|WY MOVIES"}, "外语电影", "WY MOVIES"},
		{map[string]any{"title_map": map[string]any{"1": map[string]any{"subtitle": "OLD"}}, "title_config": "外语电影=外语电影|WY MOVIES"}, "外语电影", "WY MOVIES"},
		{map[string]any{"title_map": map[string]any{"1": map[string]any{"subtitle": "OLD"}}, "title_config": "外语电影=外语电影|"}, "外语电影", ""},
		{map[string]any{"title_map": map[string]any{"1": map[string]any{"subtitle": "OLD"}}, "title_config": "其他=其他|OTHER"}, "外语电影", "OLD"},
	}
	for i, tc := range cases {
		cfg, _ := parseConfig(tc.raw)
		title, sub := cfg.Titles(lib)
		if title != tc.wantTitle || sub != tc.wantSub {
			t.Errorf("case %d: got (%q,%q), want (%q,%q)", i, title, sub, tc.wantTitle, tc.wantSub)
		}
	}
}

func TestEffectiveSourcesAndItemTypes(t *testing.T) {
	cfg := defaultConfig()
	if got := cfg.EffectiveImageSources(); !reflect.DeepEqual(got, []string{"Primary", "Backdrop"}) {
		t.Errorf("use_primary default: %#v", got)
	}
	cfg.UsePrimary = false
	cfg.ImageSources = []string{"backdrop", "Thumb", "unknown"}
	got := cfg.EffectiveImageSources()
	if !reflect.DeepEqual(got, []string{"Backdrop", "Thumb"}) {
		t.Errorf("explicit sources: %#v", got)
	}
	lib := pluginsdk.MediaServerLibrary{ID: "x", Name: "剧集", CollectionType: "tvshows"}
	if types := cfg.ItemTypes(lib); !reflect.DeepEqual(types, []string{"Series"}) {
		t.Errorf("tv item types: %#v", types)
	}
	cfg.IncludeTypes = []string{"Movie", "Bad", "Series"}
	if types := cfg.ItemTypes(lib); !reflect.DeepEqual(types, []string{"Movie", "Series"}) {
		t.Errorf("include types override: %#v", types)
	}
	cfg.IncludeTypes = nil
	unknown := pluginsdk.MediaServerLibrary{ID: "y", Name: "混合", CollectionType: "something"}
	if types := cfg.ItemTypes(unknown); !reflect.DeepEqual(types, []string{"Movie", "Series", "BoxSet"}) {
		t.Errorf("mixed item types: %#v", types)
	}
}

func TestOutputSizeAndFrames(t *testing.T) {
	cfg := defaultConfig()
	w, h, anim := cfg.OutputSize()
	if w != 1920 || h != 1080 || anim {
		t.Errorf("1080p: %d %d %v", w, h, anim)
	}
	cfg.Resolution = "custom"
	cfg.CustomWidth, cfg.CustomHeight = 3840, 2160
	w, h, _ = cfg.OutputSize()
	if w != 3840 || h != 2160 {
		t.Errorf("custom: %d %d", w, h)
	}
	cfg.CoverStyleBase = styleAnimated
	cfg.AnimationResolution = "640x360"
	w, h, anim = cfg.OutputSize()
	if w != 640 || h != 360 || !anim {
		t.Errorf("animated size: %d %d %v", w, h, anim)
	}
	cfg.AnimationDuration, cfg.AnimationFPS = 60, 30
	if got := cfg.FrameCount(); got != 500 {
		t.Errorf("frame count cap: %d", got)
	}
	cfg.AnimationDuration, cfg.AnimationFPS = 2, 1
	if got := cfg.FrameCount(); got != 2 {
		t.Errorf("frame count floor: %d", got)
	}
}

func TestSelectedTargets(t *testing.T) {
	cfg := defaultConfig()
	cfg.SelectedServers = []string{"s1"}
	cfg.LibraryTargets = []string{`["s1","movies"]`}
	targets, err := cfg.SelectedTargets()
	if err != nil || !targets["s1"]["movies"] {
		t.Fatalf("valid targets: %#v err=%v", targets, err)
	}
	cfg.LibraryTargets = []string{`["s2","movies"]`}
	if _, err := cfg.SelectedTargets(); err == nil || !strings.Contains(err.Error(), "媒体库选择已失效") {
		t.Fatalf("expected invalid target error, got %v", err)
	}
	cfg.LibraryTargets = []string{`not-json`}
	if _, err := cfg.SelectedTargets(); err == nil {
		t.Fatalf("expected malformed target error")
	}
}

func TestValidateForSaveCronAndTargets(t *testing.T) {
	cfg := defaultConfig()
	cfg.Enabled = true
	cfg.Cron = "not a cron"
	if err := cfg.ValidateForSave(); err == nil {
		t.Fatalf("expected invalid cron error")
	}
	cfg.Cron = "5 1 * * *"
	if err := cfg.ValidateForSave(); err != nil {
		t.Fatalf("valid cron rejected: %v", err)
	}
	cfg.Enabled = false
	cfg.Cron = "not a cron"
	if err := cfg.ValidateForSave(); err != nil {
		t.Fatalf("disabled plugin should not reject cron: %v", err)
	}
	cfg.SelectedServers = []string{"s1"}
	cfg.LibraryTargets = []string{`["s2","movies"]`}
	if err := cfg.ValidateForSave(); err == nil {
		t.Fatalf("expected target validation error")
	}
}
