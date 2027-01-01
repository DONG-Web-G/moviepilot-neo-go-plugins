package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

const (
	pluginID      = "DownloadSiteTag"
	pluginName    = "下载任务分类与标签"
	pluginVersion = "1.1.7"
	pluginBinary  = "downloadsitetag"
	pluginDesc    = "自动给下载任务分类与打站点标签、剧集名称标签；移植自 jxxghp/MoviePilot-Plugins 的 DownloadSiteTag v3.3.1（上游作者 叮叮当），保留全部配置项、历史补全、事件即时打标签与 qB/Transmission/rTorrent 标签分类行为。"
	pluginAuthor  = "DONG-Web-G"
	authorURL     = "https://github.com/DONG-Web-G/moviepilot-neo-go-plugins"
	minCoreVer    = "1.0.19-0"

	upstreamRepo   = "jxxghp/MoviePilot-Plugins"
	upstreamCommit = "bce555afa531fb39dfa8949e0a31bc8619e69a7d"
	upstreamVer    = "3.4.0"
	upstreamAuthor = "叮叮当"

	// logTag 与上游 LOG_TAG 保持一致。
	logTag = "[DownloadSiteTag] "

	// 上游插件配置默认值（get_form 默认数据结构 + init_plugin 回退值）。
	defaultInterval     = "计划任务"
	defaultIntervalCron = "5 4 * * *"
	defaultIntervalTime = 6
	defaultIntervalUnit = "小时"

	defaultCategoryMovie = "电影"
	defaultCategoryTV    = "电视"
	defaultCategoryAnime = "动漫"

	// 上游缓存键与标签清理任务标识。
	mediaTitleCacheKVKey = "MediaTitleCacheV2"

	// 上游 _genre_ids_get_cat 使用 settings.ANIME_GENREIDS，MoviePilot 默认 [16]（TMDB Animation）。
	// 宿主已明确（#538）固定使用 TMDB 默认 [16]、不提供自定义配置，此处沿用该固定值。
	animeGenreID = 16

	// 下载器类型（与宿主 DownloaderSnapshot.Type 约定一致）。
	downloaderTypeQB = "qbittorrent"

	// 宿主 cron 标识（与 manifest.cron_jobs 默认项一致）。
	jobIDDownloadSiteTag = "DownloadSiteTag"
	jobIDDeleteUnusedTag = "DeleteUnusedTags"
	cleanupCronExpr      = "*/5 * * * *"

	// 固定间隔模式（秒/分钟）最小分钟数：与上游 get_service 一致。
	minFixedIntervalMinutes = 5

	// 上游 get_service 名称（任务名固定，日志/宿主 cron 展示用）。
	taskNameDownloadSiteTag = "补全下载历史的标签与分类"
	taskNameDeleteUnusedTag = "删除下载器中未被使用的标签"
)

// trackerMappingsDefault 与上游 _tracker_mappings_default 完全一致（含注释行与顺序）。
var trackerMappingsDefault = strings.Join([]string{
	"chdbits.xyz -> ptchdbits.co",
	"agsvpt.trackers.work -> agsvpt.com",
	"tracker.cinefiles.info -> audiences.me",
	"# 格式说明：tracker域名 -> 映射域名",
	"# 使用 -> 作为分隔符",
	"# 每行一个映射规则，空行和以#开头的行会被忽略",
	"# 站点管理中必须存在对应的域名才能生效",
}, "\n")

// formDefaults 与上游 get_form 返回的数据结构默认值一一对应。
// 注意 tracker_mappings_str 使用 _tracker_mappings_default，interval_time 以字符串形式存储（V3 表单）。
func formDefaults() map[string]any {
	return map[string]any{
		"enabled":                 false,
		"onlyonce":                false,
		"enabled_tag":             true,
		"enabled_media_tag":       false,
		"enabled_media_recognize": false,
		"enabled_category":        false,
		"enabled_del_tags":        false,
		"category_movie":          defaultCategoryMovie,
		"category_tv":             defaultCategoryTV,
		"category_anime":          defaultCategoryAnime,
		"interval":                defaultInterval,
		"interval_cron":           defaultIntervalCron,
		"interval_time":           strconv.Itoa(defaultIntervalTime),
		"interval_unit":           defaultIntervalUnit,
		"tracker_mappings_str":    trackerMappingsDefault,
		"site_prefix":             "",
		"site_tag_aliases":        "",
		"media_prefix":            "",
	}
}

// Config 是 DownloadSiteTag 的强类型配置，字段与上游 init_plugin 读取的键一致。
type Config struct {
	Enabled               bool
	OnlyOnce              bool
	EnabledTag            bool
	EnabledMediaTag       bool
	EnabledCategory       bool
	EnabledDelTags        bool
	EnabledMediaRecognize bool
	CategoryMovie         string
	CategoryTV            string
	CategoryAnime         string
	Downloaders           []string
	Interval              string
	IntervalCron          string
	IntervalTime          int
	IntervalTimeRaw       string
	IntervalUnit          string
	TrackerMappingsStr    string
	SitePrefix            string
	MediaPrefix           string
	SiteTagAliases        string
}

// defaultConfig 返回与上游“首次安装/未保存配置”等价的默认配置。
func defaultConfig() Config {
	return Config{
		Enabled:               false,
		OnlyOnce:              false,
		EnabledTag:            true,
		EnabledMediaTag:       false,
		EnabledCategory:       false,
		EnabledDelTags:        false,
		EnabledMediaRecognize: false,
		CategoryMovie:         defaultCategoryMovie,
		CategoryTV:            defaultCategoryTV,
		CategoryAnime:         defaultCategoryAnime,
		Downloaders:           []string{},
		Interval:              defaultInterval,
		IntervalCron:          defaultIntervalCron,
		IntervalTime:          defaultIntervalTime,
		IntervalTimeRaw:       strconv.Itoa(defaultIntervalTime),
		IntervalUnit:          defaultIntervalUnit,
		TrackerMappingsStr:    trackerMappingsDefault,
		SitePrefix:            "",
		MediaPrefix:           "",
		SiteTagAliases:        "",
	}
}

// strToNumber 对应上游 str_to_number：非法/缺失回退默认值；Python int() 允许首尾空白。
func strToNumber(raw string, fallback int) int {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil {
		return fallback
	}
	return n
}

// applyConfigMap 将宿主保存的原始配置合并到 base 上。
// 返回是否显式携带了 tracker_mappings_str 键（上游用成员判断触发“首次植入默认映射”）。
// 语义与上游 init_plugin 对齐：
//   - 字符串字段用 `or 默认值` 的：缺失保留 base，显式空串回退默认值；
//   - tracker_mappings_str / site_prefix / media_prefix / downloaders：缺失保留 base，显式值覆盖（空串/空列表允许）；
//   - interval_time：保留原始字符串用于回写表单，运行时按 str_to_number 解析。
//   - 布尔键显式为 null 时按上游 `config.get(key)` 的 None（假）处理；键缺失时保留 base
//     （Init 的“非空配置缺键”语义由 applyInitConfig 处理，部分保存则保留旧值）。
//   - interval / interval_unit / interval_cron 只对空串应用上游 `or 默认值`，不 TrimSpace：
//     上游对 " " 这类空白值视为非默认/非法值（例如 " " 的 interval_cron 会注册失败）。
func applyConfigMap(base Config, raw map[string]any) (Config, bool) {
	cfg := base
	if raw == nil {
		return cfg, false
	}

	if v, ok := raw["enabled"]; ok {
		cfg.Enabled = asBoolValue(v, cfg.Enabled)
	}
	if v, ok := raw["onlyonce"]; ok {
		cfg.OnlyOnce = asBoolValue(v, cfg.OnlyOnce)
	}
	if v, ok := raw["enabled_tag"]; ok {
		cfg.EnabledTag = asBoolValue(v, cfg.EnabledTag)
	}
	if v, ok := raw["enabled_media_tag"]; ok {
		cfg.EnabledMediaTag = asBoolValue(v, cfg.EnabledMediaTag)
	}
	if v, ok := raw["enabled_category"]; ok {
		cfg.EnabledCategory = asBoolValue(v, cfg.EnabledCategory)
	}
	if v, ok := raw["enabled_del_tags"]; ok {
		cfg.EnabledDelTags = asBoolValue(v, cfg.EnabledDelTags)
	}
	if v, ok := raw["enabled_media_recognize"]; ok {
		cfg.EnabledMediaRecognize = asBoolValue(v, cfg.EnabledMediaRecognize)
	}
	if v, ok := raw["category_movie"]; ok {
		cfg.CategoryMovie = emptyStringFallback(asString(v, ""), defaultCategoryMovie)
	}
	if v, ok := raw["category_tv"]; ok {
		cfg.CategoryTV = emptyStringFallback(asString(v, ""), defaultCategoryTV)
	}
	if v, ok := raw["category_anime"]; ok {
		cfg.CategoryAnime = emptyStringFallback(asString(v, ""), defaultCategoryAnime)
	}
	if v, ok := raw["downloaders"]; ok {
		cfg.Downloaders = parseDownloaders(v)
	}
	if v, ok := raw["interval"]; ok {
		cfg.Interval = emptyStringFallback(asString(v, ""), defaultInterval)
	}
	if v, ok := raw["interval_cron"]; ok {
		cfg.IntervalCron = emptyStringFallback(asString(v, ""), defaultIntervalCron)
	}
	if v, ok := raw["interval_unit"]; ok {
		cfg.IntervalUnit = emptyStringFallback(asString(v, ""), defaultIntervalUnit)
	}
	if v, ok := raw["interval_time"]; ok {
		rawStr := asStringAny(v)
		cfg.IntervalTimeRaw = rawStr
		cfg.IntervalTime = strToNumber(rawStr, defaultIntervalTime)
	}
	trackerPresent := false
	if v, ok := raw["tracker_mappings_str"]; ok {
		trackerPresent = true
		cfg.TrackerMappingsStr = asString(v, "")
	}
	if v, ok := raw["site_prefix"]; ok {
		cfg.SitePrefix = asString(v, "")
	}
	if v, ok := raw["media_prefix"]; ok {
		cfg.MediaPrefix = asString(v, "")
	}
	if v, ok := raw["site_tag_aliases"]; ok {
		// 上游 config.get("site_tag_aliases") 为 None/空串时等价空配置；字符串原样保留用于回写表单。
		cfg.SiteTagAliases = asString(v, "")
	}
	return cfg, trackerPresent
}

// applyInitConfig 复刻上游 init_plugin 读取配置的语义：
//   - 空配置：沿用 get_form 默认值（enabled_tag=true、分类为 电影/电视/动漫 等）；
//   - 非空配置：缺失的布尔键等价于 config.get(key) 的 None（假），尤其 enabled_tag 缺省为关闭；
//     字符串键仍沿用 `or 默认值` / 缺省保留默认。
//
// 与 applyConfigMap 的区别：后者用于部分保存（缺失键保留旧值），前者只用于 Init（整份配置）。
func applyInitConfig(raw map[string]any) (Config, bool) {
	cfg, trackerPresent := applyConfigMap(defaultConfig(), raw)
	if len(raw) == 0 {
		return cfg, trackerPresent
	}
	if _, ok := raw["enabled"]; !ok {
		cfg.Enabled = false
	}
	if _, ok := raw["onlyonce"]; !ok {
		cfg.OnlyOnce = false
	}
	if _, ok := raw["enabled_tag"]; !ok {
		cfg.EnabledTag = false
	}
	if _, ok := raw["enabled_media_tag"]; !ok {
		cfg.EnabledMediaTag = false
	}
	if _, ok := raw["enabled_media_recognize"]; !ok {
		cfg.EnabledMediaRecognize = false
	}
	if _, ok := raw["enabled_category"]; !ok {
		cfg.EnabledCategory = false
	}
	if _, ok := raw["enabled_del_tags"]; !ok {
		cfg.EnabledDelTags = false
	}
	return cfg, trackerPresent
}

// cloneConfigMap 浅拷贝原始配置字典（只替换顶层键，不修改值本身）；用于保留未知键与原始值形态。
func cloneConfigMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// configToMap 返回保存到宿主/回给 iframe 的完整配置数据结构（键名与 V3 表单完全一致）。
func configToMap(cfg Config) map[string]any {
	downloaders := append([]string{}, cfg.Downloaders...)
	if downloaders == nil {
		downloaders = []string{}
	}
	intervalTime := cfg.IntervalTimeRaw
	if intervalTime == "" && cfg.IntervalTime != 0 {
		intervalTime = strconv.Itoa(cfg.IntervalTime)
	}
	return map[string]any{
		"enabled":                 cfg.Enabled,
		"onlyonce":                cfg.OnlyOnce,
		"enabled_tag":             cfg.EnabledTag,
		"enabled_media_tag":       cfg.EnabledMediaTag,
		"enabled_media_recognize": cfg.EnabledMediaRecognize,
		"enabled_category":        cfg.EnabledCategory,
		"enabled_del_tags":        cfg.EnabledDelTags,
		"category_movie":          cfg.CategoryMovie,
		"category_tv":             cfg.CategoryTV,
		"category_anime":          cfg.CategoryAnime,
		"downloaders":             downloaders,
		"interval":                cfg.Interval,
		"interval_cron":           cfg.IntervalCron,
		"interval_time":           intervalTime,
		"interval_unit":           cfg.IntervalUnit,
		"tracker_mappings_str":    cfg.TrackerMappingsStr,
		"site_prefix":             cfg.SitePrefix,
		"media_prefix":            cfg.MediaPrefix,
		"site_tag_aliases":        cfg.SiteTagAliases,
	}
}

// parseSiteTagAliases 复刻上游 _parse_site_tag_aliases：
// 每行「原站点名 -> 标签别名」，忽略空行与 # 注释行；仅使用 -> 分隔；
// 原站点名或别名去首尾空白后非空、别名不含逗号与额外 -> 才生效，重复原名后一条覆盖前一条。
func parseSiteTagAliases(raw string) map[string]string {
	aliases := map[string]string{}
	for _, line := range strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' || r == '\r' }) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idx := strings.Index(line, "->")
		if idx < 0 {
			continue
		}
		name := strings.TrimSpace(line[:idx])
		alias := strings.TrimSpace(line[idx+2:])
		if name == "" || alias == "" || strings.Contains(alias, ",") || strings.Contains(alias, "->") {
			continue
		}
		aliases[name] = alias
	}
	return aliases
}

// parseDownloaders 兼容 V3 的多选数组与历史逗号分隔字符串；去空、去重、保序。
func parseDownloaders(v any) []string {
	var out []string
	seen := map[string]struct{}{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if _, dup := seen[s]; dup {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	switch x := v.(type) {
	case nil:
		return []string{}
	case []string:
		for _, item := range x {
			add(item)
		}
	case []any:
		for _, item := range x {
			add(asStringAny(item))
		}
	case string:
		for _, part := range strings.Split(x, ",") {
			add(part)
		}
	default:
		add(asStringAny(x))
	}
	if out == nil {
		return []string{}
	}
	return out
}

func emptyStringFallback(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// asBoolValue 将显式 null 视为 false（上游 config.get(key) 的 None 为假），其余交给 asBool。
func asBoolValue(v any, fallback bool) bool {
	if v == nil {
		return false
	}
	return asBool(v, fallback)
}

// asBool 兼容 bool / 数字 / "true"/"1"/"yes"/"on" 等表单值。
func asBool(v any, fallback bool) bool {
	switch x := v.(type) {
	case nil:
		return fallback
	case bool:
		return x
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "1", "yes", "on":
			return true
		case "false", "0", "no", "off", "":
			return false
		}
		return fallback
	case float64:
		return x != 0
	case float32:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case json.Number:
		if n, err := x.Float64(); err == nil {
			return n != 0
		}
		return fallback
	default:
		return fallback
	}
}

// asString 将常见 JSON 值惰性转为字符串；nil 回退 fallback。
func asString(v any, fallback string) string {
	if v == nil {
		return fallback
	}
	if s, ok := v.(string); ok {
		return s
	}
	return asStringAny(v)
}

// asStringAny 不处理 nil 的转字符串（数字/布尔按 JSON 语义输出）。
func asStringAny(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case json.Number:
		return x.String()
	default:
		return fmt.Sprintf("%v", x)
	}
}

// asInt64 解析 JSON 数值（float64/json.Number/string 均可），失败返回 0。
func asInt64(v any) int64 {
	switch x := v.(type) {
	case nil:
		return 0
	case int:
		return int64(x)
	case int64:
		return x
	case int32:
		return int64(x)
	case float64:
		return int64(x)
	case float32:
		return int64(x)
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		if f, err := x.Float64(); err == nil {
			return int64(f)
		}
		return 0
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		if err != nil {
			return 0
		}
		return n
	default:
		return 0
	}
}

// asStringSlice 解析 []string / []any 字符串列表（用于测试辅助/标签字段兼容）。
func asStringSlice(v any) []string {
	switch x := v.(type) {
	case nil:
		return nil
	case []string:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s := strings.TrimSpace(asStringAny(item)); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		parts := strings.Split(x, ",")
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		if s := strings.TrimSpace(asStringAny(x)); s != "" {
			return []string{s}
		}
		return nil
	}
}
