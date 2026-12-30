package main

import (
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	// upstream defaults from SubscribeReminder.__init__ / get_form().
	defaultHour = 9
	// defaultMsgTypeName 默认消息类型改为「订阅」(Subscribe)：
	// 宿主通知分类「插件」(Plugin) 默认继承「系统」= 仅管理员（Fail-Closed），
	// 不会广播 notice.message，导致 MeowMsg 等插件转发收不到订阅提醒。
	// 保留 Plugin 选项供管理员显式选择；旧配置遗留的 Plugin/插件 由 Init 一次性迁移。
	defaultMsgTypeName = "Subscribe"

	// msgTypePluginName 是 V3 MessageType 中「插件」分类的名称。
	msgTypePluginName = "Plugin"
	// msgTypeMigratedKey 是记录默认消息类型迁移已完成/已评估的内部标记键。
	// 存在该键后，用户显式选择 Plugin 不再被迁移覆盖。
	msgTypeMigratedKey = "msgtype_migrated_v2"

	mediaTypeMovie = "电影"
	mediaTypeTV    = "电视剧"

	// V3 MessageType 名称与显示值（顺序与 UI 选项一致）。
	msgTypeManualName  = "Manual"
	msgTypeManualValue = "手动处理"
)

// Config mirrors the five upstream config keys:
// enabled / onlyonce / time / subtype / msgtype.
//
// Time, Subtype and MsgType keep the raw JSON value so Python truthiness,
// "or default" fallbacks and str() semantics in the upstream plugin remain
// reproducible. Use the helper methods for the effective values.
type Config struct {
	Enabled  bool
	OnlyOnce bool
	Time     any
	Subtype  any
	MsgType  any
}

// DefaultConfig returns the upstream get_form() defaults.
func DefaultConfig() Config {
	return Config{
		Enabled:  false,
		OnlyOnce: false,
		Time:     defaultHour,
		Subtype:  []string{"movie", "tv"},
		MsgType:  defaultMsgTypeName,
	}
}

func cloneConfigValue(v any) any {
	switch x := v.(type) {
	case []string:
		return append([]string(nil), x...)
	case []any:
		out := make([]any, len(x))
		copy(out, x)
		return out
	default:
		return v
	}
}

// clone returns a deep-enough copy for safe config snapshots.
func (c Config) clone() Config {
	out := c
	out.Time = cloneConfigValue(c.Time)
	out.Subtype = cloneConfigValue(c.Subtype)
	out.MsgType = cloneConfigValue(c.MsgType)
	return out
}

// ToMap renders the exact five upstream config keys for update_config().
func (c Config) ToMap() map[string]any {
	return map[string]any{
		"enabled":  c.Enabled,
		"onlyonce": c.OnlyOnce,
		"time":     cloneConfigValue(c.Time),
		"subtype":  cloneConfigValue(c.Subtype),
		"msgtype":  cloneConfigValue(c.MsgType),
	}
}

// parseConfigMap reproduces init_plugin()'s config.get()/or semantics.
func parseConfigMap(raw map[string]any) Config {
	cfg := DefaultConfig()
	if raw == nil {
		return cfg
	}
	if v, ok := raw["enabled"]; ok {
		cfg.Enabled = pyTruthy(v)
	}
	if v, ok := raw["onlyonce"]; ok {
		cfg.OnlyOnce = pyTruthy(v)
	}
	if v, ok := raw["time"]; ok {
		cfg.Time = cloneConfigValue(v)
	}
	if v, ok := raw["subtype"]; ok {
		if pyTruthy(v) {
			cfg.Subtype = normalizeSubtypeValue(v)
		}
	}
	if v, ok := raw["msgtype"]; ok {
		if pyTruthy(v) {
			cfg.MsgType = cloneConfigValue(v)
		}
	}
	return cfg
}

func normalizeSubtypeValue(v any) any {
	switch x := v.(type) {
	case []string:
		return append([]string(nil), x...)
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			out = append(out, pyStr(item))
		}
		return out
	default:
		return cloneConfigValue(v)
	}
}

// mergeConfigMap overlays a save request on the persisted config. Missing keys
// keep their current values, matching the V3 form round-trip.
func mergeConfigMap(current map[string]any, body map[string]any) map[string]any {
	merged := make(map[string]any, len(current)+len(body))
	for k, v := range current {
		merged[k] = v
	}
	for k, v := range body {
		merged[k] = v
	}
	return merged
}

// cloneRawConfig 浅拷贝原始配置字典（保留未知键与内部标记键）。
func cloneRawConfig(raw map[string]any) map[string]any {
	if raw == nil {
		return nil
	}
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		out[k] = v
	}
	return out
}

// planMsgTypeMigration 读取遗留配置并规划「插件 → 订阅」一次性迁移：
//   - 内部标记键存在：迁移已评估/已完成，尊重用户当前选择（包括显式 Plugin）；
//   - 原始配置显式给出 msgtype 且解析为 Plugin（名称或显示值「插件」）：需要迁移并写标记；
//   - 原始配置显式给出非 Plugin 的 msgtype：无需迁移，但写标记记录已评估；
//   - 无显式 msgtype（含空配置/空值）：默认已是 Subscribe，不写配置（避免无意义回写）。
//
// 返回 migrate=true 表示应把 cfg.MsgType 改为 Subscribe；writeMarker=true 表示需要把标记写回宿主配置。
func planMsgTypeMigration(raw map[string]any) (migrate bool, writeMarker bool) {
	if pyTruthy(raw[msgTypeMigratedKey]) {
		return false, false
	}
	value, ok := raw["msgtype"]
	if !ok || !pyTruthy(value) {
		return false, false
	}
	if resolveMessageType(value).Name == msgTypePluginName {
		return true, true
	}
	return false, true
}

// buildInitConfigForSave 构造 Init 路径回写配置：保留原始配置的未知键与内部标记键，
// 用规范化后的五键覆盖已知键（onlyonce 已复位），并写入迁移标记。
func buildInitConfigForSave(raw map[string]any, cfg Config) map[string]any {
	out := make(map[string]any, len(raw)+6)
	for k, v := range raw {
		out[k] = v
	}
	for k, v := range cfg.ToMap() {
		out[k] = v
	}
	out[msgTypeMigratedKey] = true
	return out
}

// pyTruthy mirrors Python bool() for JSON values.
func pyTruthy(v any) bool {
	if v == nil {
		return false
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Bool:
		return rv.Bool()
	case reflect.String:
		return rv.Len() > 0
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int() != 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return rv.Uint() != 0
	case reflect.Float32, reflect.Float64:
		return rv.Float() != 0
	case reflect.Slice, reflect.Map, reflect.Array:
		return rv.Len() > 0
	case reflect.Pointer, reflect.Interface:
		if rv.IsNil() {
			return false
		}
		return pyTruthy(rv.Elem().Interface())
	default:
		return true
	}
}

// pyStr mirrors Python str() for the JSON value shapes used by this plugin.
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		return formatPyFloat(x)
	case float32:
		return formatPyFloat(float64(x))
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case []string:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			parts = append(parts, pyStr(item))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			parts = append(parts, pyRepr(item))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	default:
		return fmt.Sprint(v)
	}
}

func pyRepr(v any) string {
	if s, ok := v.(string); ok {
		return "'" + s + "'"
	}
	return pyStr(v)
}

func formatPyFloat(f float64) string {
	if math.IsNaN(f) {
		return "nan"
	}
	if math.IsInf(f, 1) {
		return "inf"
	}
	if math.IsInf(f, -1) {
		return "-inf"
	}
	// JSON integers are decoded as float64 in Go. Render them without a
	// trailing ".0" so config values like 9 behave like Python int 9.
	if f == math.Trunc(f) && math.Abs(f) < 1e16 {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// pyStrOrEmpty mirrors str(value or "").
func pyStrOrEmpty(v any) string {
	if !pyTruthy(v) {
		return ""
	}
	return pyStr(v)
}

// parseHourValue mirrors __parse_hour: bool is rejected, int(str(value).strip())
// must be within 0..23. Python int() 接受 Unicode 十进制数字（如全角数字）与
// 仅位于两个数字之间的单个下划线，不支持小数点或内嵌空白。
func parseHourValue(value any) (int, bool) {
	if value == nil {
		return 0, false
	}
	rv := reflect.ValueOf(value)
	if rv.Kind() == reflect.Bool {
		return 0, false
	}
	h, ok := parsePythonDecimalInt(strings.TrimSpace(pyStr(value)))
	if !ok || h < 0 || h > 23 {
		return 0, false
	}
	return int(h), true
}

func parsePythonDecimalInt(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	sign := ""
	if s[0] == '+' || s[0] == '-' {
		sign = s[:1]
		s = s[1:]
	}
	runes := []rune(s)
	if len(runes) == 0 {
		return 0, false
	}
	var b strings.Builder
	b.Grow(len(s) + 1)
	b.WriteString(sign)
	for i, r := range runes {
		if r == '_' {
			if i == 0 || i == len(runes)-1 || pythonDigitValue(runes[i-1]) < 0 || pythonDigitValue(runes[i+1]) < 0 {
				return 0, false
			}
			continue
		}
		d := pythonDigitValue(r)
		if d < 0 {
			return 0, false
		}
		b.WriteByte(byte('0' + d))
	}
	v, err := strconv.ParseInt(b.String(), 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// pythonDigitValue 按 Unicode Nd 十进制数字块返回 0..9；非十进制数字返回 -1。
func pythonDigitValue(r rune) int {
	if r >= '0' && r <= '9' {
		return int(r - '0')
	}
	for _, rr := range unicode.Digit.R16 {
		if rr.Stride != 1 {
			continue
		}
		if uint32(r) >= uint32(rr.Lo) && uint32(r) <= uint32(rr.Hi) {
			return int((uint32(r) - uint32(rr.Lo)) % 10)
		}
	}
	for _, rr := range unicode.Digit.R32 {
		if rr.Stride != 1 {
			continue
		}
		if uint32(r) >= uint32(rr.Lo) && uint32(r) <= uint32(rr.Hi) {
			return int((uint32(r) - uint32(rr.Lo)) % 10)
		}
	}
	return -1
}

// selectedTypes mirrors __selected_types: casefold, keep movie/tv only.
func selectedTypes(subtype any) map[string]bool {
	out := map[string]bool{}
	add := func(v any) {
		value := strings.ToLower(strings.TrimSpace(pyStr(v)))
		if value == "movie" || value == "tv" {
			out[value] = true
		}
	}
	switch x := subtype.(type) {
	case string:
		for _, part := range strings.Split(x, ",") {
			add(part)
		}
	case []string:
		for _, part := range x {
			add(part)
		}
	case []any:
		for _, part := range x {
			add(part)
		}
	default:
		return out
	}
	return out
}

type messageTypeDef struct {
	Name  string
	Value string
}

// allMessageTypes follows jxxghp/MoviePilot v3 app/schemas/types.py MessageType
// declaration order; the UI option list must use the same order.
var allMessageTypes = []messageTypeDef{
	{Name: "Download", Value: "资源下载"},
	{Name: "Organize", Value: "整理入库"},
	{Name: "Subscribe", Value: "订阅"},
	{Name: "SiteMessage", Value: "站点"},
	{Name: "MediaServer", Value: "媒体服务器"},
	{Name: "Manual", Value: "手动处理"},
	{Name: "Plugin", Value: "插件"},
	{Name: "Agent", Value: "智能体"},
	{Name: "Other", Value: "其它"},
}

// resolveMessageType mirrors __message_type: exact Name, then exact display
// value, then MessageType.Manual fallback.
func resolveMessageType(raw any) messageTypeDef {
	value := strings.TrimSpace(pyStrOrEmpty(raw))
	for _, item := range allMessageTypes {
		if value == item.Name {
			return item
		}
	}
	for _, item := range allMessageTypes {
		if value == item.Value {
			return item
		}
	}
	for _, item := range allMessageTypes {
		if item.Name == msgTypeManualName {
			return item
		}
	}
	return messageTypeDef{Name: msgTypeManualName, Value: msgTypeManualValue}
}

var mediaSourceIdentifierRE = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,63}$`)

// normalizeMediaSource mirrors V3 normalize_media_source: built-in aliases,
// built-in values and plugin dynamic source identifiers are accepted.
func normalizeMediaSource(raw string) string {
	normalized := strings.ToLower(strings.TrimSpace(raw))
	if normalized == "" {
		return ""
	}
	switch normalized {
	case "tmdb":
		return "themoviedb"
	case "audio_db":
		return "theaudiodb"
	case "douban_music":
		return "doubanmusic"
	}
	if !mediaSourceIdentifierRE.MatchString(normalized) {
		return ""
	}
	return normalized
}

// resolveMediaIdentity mirrors V3 resolve_media_identity for the subscribe
// record's media_source/media_id pair. It deliberately never falls back to the
// legacy tmdbid column (upstream 2.0.0 removed that fallback).
func resolveMediaIdentity(mediaSource, mediaID string) (string, string) {
	source := normalizeMediaSource(mediaSource)
	id := strings.TrimSpace(mediaID)
	if source == "" || id == "" || id == "0" {
		return "", ""
	}
	return source, id
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func parsePositiveID(raw string) (int, bool) {
	raw = strings.TrimSpace(raw)
	if !allDigits(raw) {
		return 0, false
	}
	id, err := strconv.Atoi(raw)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func displayName(s *pluginsdk.SubscribeItem) string {
	if s.Year != "" {
		return s.Name + " (" + s.Year + ")"
	}
	return s.Name
}

// dateMatches mirrors __date_matches: str(value or "").split("T", 1)[0].
func dateMatches(value, currentDate string) bool {
	return strings.SplitN(value, "T", 2)[0] == currentDate
}

func imageFor(s *pluginsdk.SubscribeItem) string {
	if s.Backdrop != "" {
		return s.Backdrop
	}
	return s.Poster
}

func currentDateIn(now time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.Local
	}
	return now.In(loc).Format("2006-01-02")
}
