package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	pluginID      = "MediaCoverGenerator"
	pluginName    = "媒体库视觉封面"
	pluginBinary  = "mediacovergenerator"
	pluginVersion = "1.0.10"
	minCoreVer    = "1.0.19-0"
	pluginAuthor  = "DONG-Web-G"
	authorURL     = "https://github.com/DONG-Web-G/moviepilot-neo-go-plugins"
	pluginDesc    = "为媒体库生成并上传静态/动态封面；移植自 CineCircuit media_cover_generator v1.0.10（上游作者 misthanl），通过宿主媒体库素材与主封面上传桥接工作；按受影响媒体定位媒体库（依赖 media.scraped 扩展字段与 media/exists 库定位）。"
	pluginOrder   = 59
)

const (
	styleSingle        = "single"
	styleMulti         = "multi"
	stylePoster        = "poster"
	styleAnimated      = "animated"
	styleAnimatedDiag  = "animated_diagonal"
	styleAnimatedWedge = "animated_wedge"
	styleDiagonal      = "diagonal"
	styleEcho          = "echo"
	styleWedge         = "wedge"
	styleDuo           = "duo"
	styleStack         = "stack"
	styleEditorial     = "editorial"
	stylePanorama      = "panorama"
	styleCinema        = "cinema"
)

var (
	validStyleBases = []string{
		styleSingle, styleMulti, stylePoster, styleAnimated, styleAnimatedDiag,
		styleAnimatedWedge, styleDiagonal, styleEcho, styleWedge, styleDuo,
		styleStack, styleEditorial, stylePanorama, styleCinema,
	}
	animatedStyleBases = map[string]bool{
		styleAnimated: true, styleAnimatedDiag: true, styleAnimatedWedge: true,
	}
	validTriggerEvents = map[string]bool{
		"": true, "organizer.completed": true, "sync.completed": true, "metadata.scrape.completed": true,
	}
	validFontPresetsZH = map[string]bool{
		"wendao": true, "cuyasong": true, "modern": true, "bold": true, "serif": true,
	}
	validFontPresetsEN = map[string]bool{
		"emblemaone": true, "melete": true, "phosphate": true, "josefinsans": true,
		"lilitaone": true, "monoton": true, "plaster": true, "inter": true,
		"cinema": true, "editorial": true,
	}
	validAnimationResolutions = map[string]bool{
		"320x180": true, "400x225": true, "480x270": true,
		"640x360": true, "1280x720": true, "1920x1080": true,
	}
	validItemTypes = map[string]bool{
		"Movie": true, "Series": true, "BoxSet": true, "MusicAlbum": true,
		"MusicVideo": true, "Video": true, "Playlist": true,
	}
	collectionItemTypes = map[string][]string{
		"movies":      {"Movie"},
		"tvshows":     {"Series"},
		"boxsets":     {"BoxSet"},
		"music":       {"MusicAlbum"},
		"musicvideos": {"MusicVideo"},
		"homevideos":  {"Video"},
		"playlists":   {"Playlist"},
		"mixed":       {"Movie", "Series", "BoxSet"},
	}
	collectionLabels = map[string]string{
		"movies": "MOVIES", "tvshows": "TV SERIES", "boxsets": "COLLECTIONS",
		"music": "MUSIC", "musicvideos": "MUSIC VIDEOS", "homevideos": "VIDEOS",
		"playlists": "PLAYLISTS", "mixed": "MEDIA LIBRARY",
	}
	knownConfigKeys = map[string]bool{
		"enabled": true, "cron": true, "trigger_event": true, "delay": true,
		"max_libraries": true, "dry_run": true, "selected_servers": true,
		"library_targets": true, "include_libraries": true,
		"cover_style_base": true, "cover_style_variant": true, "sort_by": true,
		"use_primary": true, "show_library_title": true, "show_item_count": true,
		"title_config": true, "zh_font_preset": true, "en_font_preset": true,
		"zh_font_size": true, "en_font_size": true, "resolution": true,
		"custom_width": true, "custom_height": true, "source_limit": true,
		"background_color": true, "blur_radius": true, "background_mode": true,
		"text_finish": true, "background_mix": true, "background_light": true,
		"background_grain": true, "animation_direction": true, "jpeg_quality": true,
		"animation_format": true, "animation_colors": true, "animation_duration": true,
		"animation_fps": true, "animation_resolution": true, "clean_images": true,
		"clean_fonts": true, "save_recent_covers": true, "skip_unchanged": true,
		"covers_history_limit_per_library": true, "covers_page_history_limit": true,
		"server_id": true, "library_ids": true, "style": true, "image_sources": true,
		"include_types": true, "title_map": true, "show_count": true,
	}
)

// CoverTitle is the legacy title_map value shape.
type CoverTitle struct {
	Title    string `json:"title"`
	Subtitle string `json:"subtitle,omitempty"`
}

// Config 对应上游 config_schema 的全部可见与隐藏字段（含旧版兼容字段）。
type Config struct {
	Enabled          bool     `json:"enabled"`
	Cron             string   `json:"cron"`
	TriggerEvent     string   `json:"trigger_event"`
	Delay            int      `json:"delay"`
	MaxLibraries     int      `json:"max_libraries"`
	DryRun           bool     `json:"dry_run"`
	SelectedServers  []string `json:"selected_servers"`
	LibraryTargets   []string `json:"library_targets"`
	IncludeLibraries []string `json:"include_libraries"`

	CoverStyleBase    string `json:"cover_style_base"`
	CoverStyleVariant string `json:"cover_style_variant"`
	SortBy            string `json:"sort_by"`
	UsePrimary        bool   `json:"use_primary"`
	ShowLibraryTitle  bool   `json:"show_library_title"`
	ShowItemCount     bool   `json:"show_item_count"`
	TitleConfig       string `json:"title_config"`

	ZHFontPreset       string `json:"zh_font_preset"`
	ENFontPreset       string `json:"en_font_preset"`
	ZHFontSize         int    `json:"zh_font_size"`
	ENFontSize         int    `json:"en_font_size"`
	Resolution         string `json:"resolution"`
	CustomWidth        int    `json:"custom_width"`
	CustomHeight       int    `json:"custom_height"`
	SourceLimit        int    `json:"source_limit"`
	BackgroundColor    string `json:"background_color"`
	BlurRadius         int    `json:"blur_radius"`
	BackgroundMode     string `json:"background_mode"`
	TextFinish         string `json:"text_finish"`
	BackgroundMix      int    `json:"background_mix"`
	BackgroundLight    int    `json:"background_light"`
	BackgroundGrain    int    `json:"background_grain"`
	AnimationDirection string `json:"animation_direction"`
	JPEGQuality        int    `json:"jpeg_quality"`

	AnimationFormat     string `json:"animation_format"`
	AnimationColors     int    `json:"animation_colors"`
	AnimationDuration   int    `json:"animation_duration"`
	AnimationFPS        int    `json:"animation_fps"`
	AnimationResolution string `json:"animation_resolution"`

	CleanImages                  bool `json:"clean_images"`
	CleanFonts                   bool `json:"clean_fonts"`
	SaveRecentCovers             bool `json:"save_recent_covers"`
	SkipUnchanged                bool `json:"skip_unchanged"`
	CoversHistoryLimitPerLibrary int  `json:"covers_history_limit_per_library"`
	CoversPageHistoryLimit       int  `json:"covers_page_history_limit"`

	// 隐藏/旧版兼容字段。
	ServerID     string         `json:"server_id"`
	LibraryIDs   []string       `json:"library_ids"`
	Style        string         `json:"style"`
	ImageSources []string       `json:"image_sources"`
	IncludeTypes []string       `json:"include_types"`
	TitleMap     map[string]any `json:"title_map"`
	ShowCount    bool           `json:"show_count"`

	libraryTargetsPresent bool
	invalidStyleBase      bool
	extra                 map[string]any
}

func defaultConfig() Config {
	return Config{
		Enabled:                      false,
		Cron:                         "",
		TriggerEvent:                 "",
		Delay:                        60,
		MaxLibraries:                 10,
		DryRun:                       false,
		SelectedServers:              []string{},
		LibraryTargets:               []string{},
		IncludeLibraries:             []string{},
		CoverStyleBase:               styleMulti,
		CoverStyleVariant:            "1",
		SortBy:                       "Random",
		UsePrimary:                   true,
		ShowLibraryTitle:             true,
		ShowItemCount:                false,
		TitleConfig:                  "",
		ZHFontPreset:                 "wendao",
		ENFontPreset:                 "emblemaone",
		ZHFontSize:                   170,
		ENFontSize:                   75,
		Resolution:                   "1080p",
		CustomWidth:                  1920,
		CustomHeight:                 1080,
		SourceLimit:                  8,
		BackgroundColor:              "",
		BlurRadius:                   32,
		BackgroundMode:               "blurred",
		TextFinish:                   "shadow",
		BackgroundMix:                80,
		BackgroundLight:              35,
		BackgroundGrain:              3,
		AnimationDirection:           "up",
		JPEGQuality:                  92,
		AnimationFormat:              "gif",
		AnimationColors:              192,
		AnimationDuration:            6,
		AnimationFPS:                 12,
		AnimationResolution:          "400x225",
		CleanImages:                  true,
		CleanFonts:                   false,
		SaveRecentCovers:             true,
		SkipUnchanged:                true,
		CoversHistoryLimitPerLibrary: 10,
		CoversPageHistoryLimit:       50,
		ServerID:                     "",
		LibraryIDs:                   []string{},
		Style:                        "mosaic",
		ImageSources:                 []string{"Backdrop", "Primary"},
		IncludeTypes:                 []string{},
		TitleMap:                     map[string]any{},
		ShowCount:                    true,
		libraryTargetsPresent:        true,
		extra:                        map[string]any{},
	}
}

func configToMap(c Config) map[string]any {
	out := map[string]any{
		"enabled":                          c.Enabled,
		"cron":                             c.Cron,
		"trigger_event":                    c.TriggerEvent,
		"delay":                            c.Delay,
		"max_libraries":                    c.MaxLibraries,
		"dry_run":                          c.DryRun,
		"selected_servers":                 c.SelectedServers,
		"include_libraries":                c.IncludeLibraries,
		"cover_style_base":                 c.CoverStyleBase,
		"cover_style_variant":              c.CoverStyleVariant,
		"sort_by":                          c.SortBy,
		"use_primary":                      c.UsePrimary,
		"show_library_title":               c.ShowLibraryTitle,
		"show_item_count":                  c.ShowItemCount,
		"title_config":                     c.TitleConfig,
		"zh_font_preset":                   c.ZHFontPreset,
		"en_font_preset":                   c.ENFontPreset,
		"zh_font_size":                     c.ZHFontSize,
		"en_font_size":                     c.ENFontSize,
		"resolution":                       c.Resolution,
		"custom_width":                     c.CustomWidth,
		"custom_height":                    c.CustomHeight,
		"source_limit":                     c.SourceLimit,
		"background_color":                 c.BackgroundColor,
		"blur_radius":                      c.BlurRadius,
		"background_mode":                  c.BackgroundMode,
		"text_finish":                      c.TextFinish,
		"background_mix":                   c.BackgroundMix,
		"background_light":                 c.BackgroundLight,
		"background_grain":                 c.BackgroundGrain,
		"animation_direction":              c.AnimationDirection,
		"jpeg_quality":                     c.JPEGQuality,
		"animation_format":                 c.AnimationFormat,
		"animation_colors":                 c.AnimationColors,
		"animation_duration":               c.AnimationDuration,
		"animation_fps":                    c.AnimationFPS,
		"animation_resolution":             c.AnimationResolution,
		"clean_images":                     c.CleanImages,
		"clean_fonts":                      c.CleanFonts,
		"save_recent_covers":               c.SaveRecentCovers,
		"skip_unchanged":                   c.SkipUnchanged,
		"covers_history_limit_per_library": c.CoversHistoryLimitPerLibrary,
		"covers_page_history_limit":        c.CoversPageHistoryLimit,
		"server_id":                        c.ServerID,
		"library_ids":                      c.LibraryIDs,
		"style":                            c.Style,
		"image_sources":                    c.ImageSources,
		"include_types":                    c.IncludeTypes,
		"title_map":                        c.TitleMap,
		"show_count":                       c.ShowCount,
	}
	// library_targets 采用“键存在即新选择器模式”的语义（见 parseConfig 与 SelectedTargets/chooseLibraries）：
	// 旧版 include_libraries/library_ids 配置在保存时必须保持该键缺省，否则下次 Init 会被误切到新的
	// library_targets 选择器模式（LibraryTargets 为空 => 变为更新所选服务器全部媒体库）。
	if c.libraryTargetsPresent {
		out["library_targets"] = c.LibraryTargets
	}
	for k, v := range c.extra {
		if _, exists := out[k]; !exists {
			out[k] = v
		}
	}
	return out
}

func (c Config) ToMap() map[string]any { return configToMap(c) }

func configBool(raw map[string]any, key string, def bool) bool {
	v, ok := raw[key]
	if !ok || v == nil {
		return def
	}
	switch t := v.(type) {
	case bool:
		return t
	case string:
		b, err := strconv.ParseBool(strings.TrimSpace(t))
		if err == nil {
			return b
		}
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "1", "yes", "on":
			return true
		case "0", "no", "off":
			return false
		}
	case float64:
		return t != 0
	case int:
		return t != 0
	case int64:
		return t != 0
	}
	return def
}

func configInt(raw map[string]any, key string, def int) int {
	v, ok := raw[key]
	if !ok || v == nil {
		return def
	}
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case int64:
		return int(t)
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return int(n)
		}
	case string:
		if n, err := strconv.ParseFloat(strings.TrimSpace(t), 64); err == nil {
			return int(n)
		}
	}
	return def
}

func configString(raw map[string]any, key, def string) string {
	v, ok := raw[key]
	if !ok || v == nil {
		return def
	}
	switch t := v.(type) {
	case string:
		return t
	case float64:
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int:
		return strconv.Itoa(t)
	case bool:
		return strconv.FormatBool(t)
	}
	return def
}

func configStrings(raw map[string]any, key string) ([]string, bool, bool) {
	v, ok := raw[key]
	if !ok || v == nil {
		return []string{}, false, true
	}
	out := make([]string, 0)
	switch t := v.(type) {
	case []any:
		for _, item := range t {
			switch vv := item.(type) {
			case string:
				if s := strings.TrimSpace(vv); s != "" {
					out = append(out, s)
				}
			case nil:
				continue
			default:
				b, err := json.Marshal(vv)
				if err == nil {
					out = append(out, string(b))
				}
			}
		}
	case []string:
		for _, s := range t {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	case string:
		if s := strings.TrimSpace(t); s != "" {
			var arr []any
			if err := json.Unmarshal([]byte(s), &arr); err == nil {
				for _, item := range arr {
					if ss, ok := item.(string); ok && strings.TrimSpace(ss) != "" {
						out = append(out, strings.TrimSpace(ss))
					}
				}
			} else {
				out = append(out, s)
			}
		}
	default:
		return []string{}, true, false
	}
	return out, true, true
}

func dedupeStrings(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// parseConfig 从宿主配置字典解析配置；对越界值按上游语义钳制，对未知/非法枚举回落默认值。
// 返回的 warnings 仅用于日志，不会阻止插件运行。
func parseConfig(raw map[string]any) (Config, []string) {
	cfg := defaultConfig()
	cfg.libraryTargetsPresent = false
	warnings := make([]string, 0)
	if raw == nil {
		return cfg, warnings
	}
	if _, ok := raw["library_targets"]; ok {
		cfg.libraryTargetsPresent = true
	}
	cfg.Enabled = configBool(raw, "enabled", cfg.Enabled)
	cfg.Cron = strings.TrimSpace(configString(raw, "cron", cfg.Cron))
	cfg.TriggerEvent = strings.TrimSpace(configString(raw, "trigger_event", cfg.TriggerEvent))
	if !validTriggerEvents[cfg.TriggerEvent] {
		warnings = append(warnings, "trigger_event 无效，已回退为不启用事件触发")
		cfg.TriggerEvent = ""
	}
	cfg.Delay = clampInt(configInt(raw, "delay", cfg.Delay), 0, 3600)
	cfg.MaxLibraries = clampInt(configInt(raw, "max_libraries", cfg.MaxLibraries), 1, 50)
	cfg.DryRun = configBool(raw, "dry_run", cfg.DryRun)
	if v, _, ok := configStrings(raw, "selected_servers"); ok {
		cfg.SelectedServers = dedupeStrings(v)
	}
	if v, present, ok := configStrings(raw, "library_targets"); ok {
		cfg.LibraryTargets = v
		cfg.libraryTargetsPresent = present
	}
	if v, _, ok := configStrings(raw, "include_libraries"); ok {
		cfg.IncludeLibraries = dedupeStrings(v)
	}

	cfg.CoverStyleBase = strings.TrimSpace(configString(raw, "cover_style_base", cfg.CoverStyleBase))
	if !containsString(validStyleBases, cfg.CoverStyleBase) {
		warnings = append(warnings, "cover_style_base 无效，已回退为 multi")
		// 上游 _configure_style 对未知 base 直接回退内部 mosaic（不套用 variant）；
		// 保留 CoverStyleBase=multi 的存储兼容，同时用标记记录原始 base 非法。
		cfg.invalidStyleBase = true
		cfg.CoverStyleBase = styleMulti
	}
	cfg.CoverStyleVariant = strings.TrimSpace(configString(raw, "cover_style_variant", cfg.CoverStyleVariant))
	if cfg.CoverStyleVariant == "" {
		cfg.CoverStyleVariant = "1"
	}
	if _, ok := map[string]bool{"1": true, "2": true, "3": true, "4": true}[cfg.CoverStyleVariant]; !ok {
		warnings = append(warnings, "cover_style_variant 无效，已回退为 1")
		cfg.CoverStyleVariant = "1"
	}
	cfg.SortBy = strings.TrimSpace(configString(raw, "sort_by", cfg.SortBy))
	if cfg.SortBy != "DateCreated" && cfg.SortBy != "PremiereDate" && cfg.SortBy != "Random" {
		cfg.SortBy = "Random"
	}
	cfg.UsePrimary = configBool(raw, "use_primary", cfg.UsePrimary)
	cfg.ShowLibraryTitle = configBool(raw, "show_library_title", cfg.ShowLibraryTitle)
	cfg.ShowItemCount = configBool(raw, "show_item_count", cfg.ShowItemCount)
	cfg.TitleConfig = configString(raw, "title_config", cfg.TitleConfig)

	cfg.ZHFontPreset = strings.TrimSpace(configString(raw, "zh_font_preset", cfg.ZHFontPreset))
	if !validFontPresetsZH[cfg.ZHFontPreset] {
		warnings = append(warnings, "zh_font_preset 无效，已回退为 wendao")
		cfg.ZHFontPreset = "wendao"
	}
	cfg.ENFontPreset = strings.TrimSpace(configString(raw, "en_font_preset", cfg.ENFontPreset))
	if !validFontPresetsEN[cfg.ENFontPreset] {
		warnings = append(warnings, "en_font_preset 无效，已回退为 emblemaone")
		cfg.ENFontPreset = "emblemaone"
	}
	cfg.ZHFontSize = clampInt(configInt(raw, "zh_font_size", cfg.ZHFontSize), 20, 400)
	cfg.ENFontSize = clampInt(configInt(raw, "en_font_size", cfg.ENFontSize), 12, 240)
	cfg.Resolution = strings.TrimSpace(configString(raw, "resolution", cfg.Resolution))
	if cfg.Resolution != "1080p" && cfg.Resolution != "720p" && cfg.Resolution != "480p" && cfg.Resolution != "custom" {
		cfg.Resolution = "1080p"
	}
	cfg.CustomWidth = clampInt(configInt(raw, "custom_width", cfg.CustomWidth), 320, 7680)
	cfg.CustomHeight = clampInt(configInt(raw, "custom_height", cfg.CustomHeight), 180, 4320)
	cfg.SourceLimit = clampInt(configInt(raw, "source_limit", cfg.SourceLimit), 1, 12)
	cfg.BackgroundColor = strings.TrimSpace(configString(raw, "background_color", cfg.BackgroundColor))
	cfg.BlurRadius = clampInt(configInt(raw, "blur_radius", cfg.BlurRadius), 0, 80)
	cfg.BackgroundMode = strings.TrimSpace(configString(raw, "background_mode", cfg.BackgroundMode))
	if cfg.BackgroundMode != "solid" && cfg.BackgroundMode != "blurred" && cfg.BackgroundMode != "gradient" {
		cfg.BackgroundMode = "blurred"
	}
	cfg.TextFinish = strings.TrimSpace(configString(raw, "text_finish", cfg.TextFinish))
	if cfg.TextFinish != "clean" && cfg.TextFinish != "shadow" && cfg.TextFinish != "silver" {
		cfg.TextFinish = "shadow"
	}
	cfg.BackgroundMix = clampInt(configInt(raw, "background_mix", cfg.BackgroundMix), 0, 100)
	cfg.BackgroundLight = clampInt(configInt(raw, "background_light", cfg.BackgroundLight), 0, 100)
	cfg.BackgroundGrain = clampInt(configInt(raw, "background_grain", cfg.BackgroundGrain), 0, 10)
	cfg.AnimationDirection = strings.TrimSpace(configString(raw, "animation_direction", cfg.AnimationDirection))
	if cfg.AnimationDirection != "up" && cfg.AnimationDirection != "down" && cfg.AnimationDirection != "alternate" {
		cfg.AnimationDirection = "up"
	}
	cfg.JPEGQuality = clampInt(configInt(raw, "jpeg_quality", cfg.JPEGQuality), 75, 96)

	cfg.AnimationFormat = strings.ToLower(strings.TrimSpace(configString(raw, "animation_format", cfg.AnimationFormat)))
	if cfg.AnimationFormat != "webp" && cfg.AnimationFormat != "apng" && cfg.AnimationFormat != "gif" {
		cfg.AnimationFormat = "gif"
	}
	cfg.AnimationColors = configInt(raw, "animation_colors", cfg.AnimationColors)
	if cfg.AnimationColors != 192 && cfg.AnimationColors != 256 {
		cfg.AnimationColors = 192
	}
	cfg.AnimationDuration = clampInt(configInt(raw, "animation_duration", cfg.AnimationDuration), 2, 60)
	cfg.AnimationFPS = clampInt(configInt(raw, "animation_fps", cfg.AnimationFPS), 1, 30)
	cfg.AnimationResolution = strings.TrimSpace(configString(raw, "animation_resolution", cfg.AnimationResolution))
	if !validAnimationResolutions[cfg.AnimationResolution] {
		cfg.AnimationResolution = "400x225"
	}

	cfg.CleanImages = configBool(raw, "clean_images", cfg.CleanImages)
	cfg.CleanFonts = configBool(raw, "clean_fonts", cfg.CleanFonts)
	cfg.SaveRecentCovers = configBool(raw, "save_recent_covers", cfg.SaveRecentCovers)
	cfg.SkipUnchanged = configBool(raw, "skip_unchanged", cfg.SkipUnchanged)
	cfg.CoversHistoryLimitPerLibrary = clampInt(configInt(raw, "covers_history_limit_per_library", cfg.CoversHistoryLimitPerLibrary), 1, 100)
	cfg.CoversPageHistoryLimit = clampInt(configInt(raw, "covers_page_history_limit", cfg.CoversPageHistoryLimit), 10, 500)

	cfg.ServerID = strings.TrimSpace(configString(raw, "server_id", cfg.ServerID))
	if v, _, ok := configStrings(raw, "library_ids"); ok {
		cfg.LibraryIDs = dedupeStrings(v)
	}
	cfg.Style = strings.TrimSpace(configString(raw, "style", cfg.Style))
	if v, _, ok := configStrings(raw, "image_sources"); ok && len(v) > 0 {
		cfg.ImageSources = normalizeImageSources(v)
	}
	if v, _, ok := configStrings(raw, "include_types"); ok {
		cfg.IncludeTypes = filterItemTypes(v)
	}
	if tm, ok := raw["title_map"].(map[string]any); ok {
		cfg.TitleMap = tm
	}
	cfg.ShowCount = configBool(raw, "show_count", cfg.ShowCount)

	cfg.extra = map[string]any{}
	for k, v := range raw {
		if !knownConfigKeys[k] {
			cfg.extra[k] = v
		}
	}
	return cfg, warnings
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func normalizeImageSources(values []string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "backdrop":
			out = append(out, "Backdrop")
		case "primary":
			out = append(out, "Primary")
		case "thumb":
			out = append(out, "Thumb")
		}
	}
	out = dedupeStrings(out)
	if len(out) == 0 {
		return []string{"Backdrop", "Primary"}
	}
	return out
}

func filterItemTypes(values []string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		v = strings.TrimSpace(v)
		if validItemTypes[v] {
			out = append(out, v)
		}
	}
	return dedupeStrings(out)
}

// EffectiveImageSources 返回本次渲染使用的图片来源顺序（use_primary 优先海报）。
func (c Config) EffectiveImageSources() []string {
	if c.UsePrimary {
		return []string{"Primary", "Backdrop"}
	}
	if len(c.ImageSources) == 0 {
		return []string{"Backdrop", "Primary"}
	}
	return normalizeImageSources(c.ImageSources)
}

// StyleInfo 返回内部渲染 style 与是否动态封面。
func (c Config) StyleInfo() (internalStyle string, animated bool) {
	if c.invalidStyleBase {
		return "mosaic", false
	}
	base := c.CoverStyleBase
	animated = animatedStyleBases[base]
	switch base {
	case styleSingle:
		return "spotlight", false
	case styleMulti:
		switch c.CoverStyleVariant {
		case "2":
			return "mosaic_focus", false
		case "3":
			return "split", false
		case "4":
			return "triptych", false
		default:
			return "mosaic", false
		}
	case stylePoster, styleAnimated:
		return "filmstrip", animated
	case styleAnimatedDiag, styleDiagonal:
		return "diagonal", animated
	case styleAnimatedWedge, styleWedge:
		return "wedge", animated
	case styleEcho, styleDuo, styleStack, styleEditorial, stylePanorama, styleCinema:
		return base, false
	default:
		return "mosaic", false
	}
}

// OutputSize 返回本次输出宽高（静态按 resolution/custom；动态按 animation_resolution）。
func (c Config) OutputSize() (width, height int, animated bool) {
	_, animated = c.StyleInfo()
	if animated {
		w, h := parseSizePair(c.AnimationResolution, 400, 225)
		return clampInt(w, 320, 1920), clampInt(h, 180, 1080), true
	}
	switch c.Resolution {
	case "720p":
		return 1280, 720, false
	case "480p":
		return 854, 480, false
	case "custom":
		return clampInt(c.CustomWidth, 320, 7680), clampInt(c.CustomHeight, 180, 4320), false
	default:
		return 1920, 1080, false
	}
}

// EffectiveFormat 返回输出格式名（jpeg/apng/gif/webp）。
func (c Config) EffectiveFormat() string {
	_, animated := c.StyleInfo()
	if !animated {
		return "jpeg"
	}
	if c.AnimationFormat == "webp" || c.AnimationFormat == "apng" || c.AnimationFormat == "gif" {
		return c.AnimationFormat
	}
	return "gif"
}

// FrameCount 对应上游 max(2..60)*max(1..30) 截断到 500。
func (c Config) FrameCount() int {
	n := c.AnimationDuration * c.AnimationFPS
	if n > 500 {
		return 500
	}
	if n < 2 {
		return 2
	}
	return n
}

func parseSizePair(s string, defW, defH int) (int, int) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(s)), "x")
	if len(parts) != 2 {
		return defW, defH
	}
	w, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
	h, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err1 != nil || err2 != nil || w <= 0 || h <= 0 {
		return defW, defH
	}
	return w, h
}

// ItemTypes 对应上游 _item_types：优先配置 include_types，否则按媒体库 collection_type。
func (c Config) ItemTypes(library pluginsdk.MediaServerLibrary) []string {
	if len(c.IncludeTypes) > 0 {
		filtered := filterItemTypes(c.IncludeTypes)
		if len(filtered) > 0 {
			return filtered
		}
	}
	collection := strings.ToLower(strings.TrimSpace(library.CollectionType))
	if types, ok := collectionItemTypes[collection]; ok {
		return append([]string(nil), types...)
	}
	return append([]string(nil), collectionItemTypes["mixed"]...)
}

// CollectionLabel 返回上游 COLLECTION_LABELS 对应标签（保留给未来模板/调试）。
func CollectionLabel(collectionType string) string {
	if label, ok := collectionLabels[strings.ToLower(strings.TrimSpace(collectionType))]; ok {
		return label
	}
	return collectionLabels["mixed"]
}

// Titles 对应上游 _titles：title_config 优先于旧 title_map，库 ID 优先于库名，未命中回退库名。
func (c Config) Titles(library pluginsdk.MediaServerLibrary) (title, subtitle string) {
	// 上游 _titles：library.name 原样作为默认标题（不 strip），空值才回退 MEDIA LIBRARY。
	name := library.Name
	if name == "" {
		name = "MEDIA LIBRARY"
	}
	title = name
	mapping := map[string]CoverTitle{}
	for _, line := range strings.Split(c.TitleConfig, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if key == "" || value == "" {
			continue
		}
		zh, en, _ := strings.Cut(value, "|")
		mapping[key] = CoverTitle{Title: strings.TrimSpace(zh), Subtitle: strings.TrimSpace(en)}
	}
	libID := library.ID
	var selected *CoverTitle
	if v, ok := mapping[libID]; ok {
		selected = &v
	} else if v, ok := mapping[name]; ok {
		selected = &v
	}
	if selected == nil {
		var legacy any
		var ok bool
		if c.TitleMap != nil {
			if legacy, ok = c.TitleMap[libID]; !ok {
				legacy, ok = c.TitleMap[name]
			}
		}
		if ok {
			switch t := legacy.(type) {
			case string:
				if s := strings.TrimSpace(t); s != "" {
					selected = &CoverTitle{Title: s}
				}
			case map[string]any:
				ct := CoverTitle{}
				if s, ok := t["title"].(string); ok {
					ct.Title = strings.TrimSpace(s)
				}
				if s, ok := t["subtitle"].(string); ok {
					ct.Subtitle = strings.TrimSpace(s)
				}
				selected = &ct
			}
		}
	}
	if selected == nil {
		return title, ""
	}
	if selected.Title != "" {
		title = selected.Title
	}
	subtitle = selected.Subtitle
	return title, subtitle
}

// SelectedTargets 解析 library_targets（上游 _selected_targets 语义）。
func (c Config) SelectedTargets() (map[string]map[string]bool, error) {
	out := map[string]map[string]bool{}
	requested := map[string]bool{}
	for _, s := range c.SelectedServers {
		requested[s] = true
	}
	for _, raw := range c.LibraryTargets {
		// 上游 _selected_targets：json.loads 后必须恰好两个字符串元素；
		// 库 ID 保留原字符串（不 trim），允许空字符串库 ID，server 必须在所选服务器内。
		var pair []any
		if err := json.Unmarshal([]byte(raw), &pair); err != nil || len(pair) != 2 {
			return nil, fmt.Errorf("媒体库选择已失效，请重新选择")
		}
		server, okServer := pair[0].(string)
		library, okLibrary := pair[1].(string)
		if !okServer || !okLibrary || !requested[server] {
			return nil, fmt.Errorf("媒体库选择已失效，请重新选择")
		}
		if out[server] == nil {
			out[server] = map[string]bool{}
		}
		out[server][library] = true
	}
	return out, nil
}

// ValidateForSave 在 ConfigSave 前做最小校验（cron 可被宿主动态任务直接拒绝）。
func (c Config) ValidateForSave() error {
	if c.Enabled && c.Cron != "" {
		if err := pluginsdk.ValidateCronExpr(c.Cron); err != nil {
			return fmt.Errorf("执行周期不是合法的 5 位 cron 表达式: %w", err)
		}
	}
	if !validTriggerEvents[c.TriggerEvent] {
		return fmt.Errorf("触发事件无效")
	}
	if _, err := c.SelectedTargets(); err != nil {
		return err
	}
	return nil
}

// CanonicalTargets 将目标集合转成稳定顺序的字符串数组（用于签名/调试）。
func CanonicalTargets(targets map[string]map[string]bool) []string {
	out := make([]string, 0)
	for server, libs := range targets {
		for lib := range libs {
			out = append(out, server+"\x00"+lib)
		}
	}
	sort.Strings(out)
	return out
}
