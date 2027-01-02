package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

const (
	// DefaultServer 是 MeoW 官方推送服务地址（与 MeoW 2.13.0 一致）。
	DefaultServer = "https://api.chuckfang.com"
	// MPIcon 是未配置通知图标时使用的 MoviePilot Neo 图标。
	MPIcon = "https://raw.githubusercontent.com/4Nest/moviepilot-neo-go/main/web/src/assets/logos/neo-logo.png"
	// DefaultCategory 是手动发送与测试通知未指定分类时使用的分类名。
	DefaultCategory = "插件"
	// TMDBImageOrigin 是 TMDB 原始图片域名。
	TMDBImageOrigin = "https://image.tmdb.org"
)

// RenderModes 是可选的排版模式。
var RenderModes = []string{"auto", "rich", "html", "text"}

// LayoutModes 是可选的图片布局模式。
var LayoutModes = []string{"auto", "portrait", "landscape"}

// MessageCategories 是 Neo 通知中心的规范分类（与宿主 v1.0.17 NormalizeNotificationCategory
// 的输出及 isKnownNotificationCategory 集合一致，含 #535 新增的「智能体」）。
var MessageCategories = []string{"资源下载", "整理入库", "订阅", "站点", "115风控", "媒体服务器", "手动处理", "插件", "智能体", "系统"}

// Config 是插件的强类型配置；KV 与宿主配置均以 toMap() 的键集合持久化。
type Config struct {
	Enabled  bool
	Server   string
	Nickname string
	IconURL  string

	NoticeEnabled   bool
	MsgTypes        []string
	IncludeDirected bool

	EventTransfer  bool
	EventSubscribe bool
	EventDownload  bool
	EventScraped   bool

	// 事件去重与同批合并（解决单文件/成对事件导致一次入库或一次订阅推送产生大量重复卡片）
	DedupEnabled     bool
	DedupWindow      int
	AggregateEnabled bool
	AggregateWindow  int
	// OrganizeWindow 是整理入库/媒体刮削事件从首条到达起的最长合并等待（秒，默认 120，可配置 1~600）；
	// 同一部剧陆续入库的多集（如前一批整理完数分钟后其余集才整理）在窗口内合并为一张卡片。
	OrganizeWindow int

	EnrichMetadata bool

	RenderMode     string
	LayoutMode     string
	ImagePriority  string
	CardWidth      int
	RichWidth      int
	BodyFontSize   int
	HTMLHeight     int
	RequestTimeout int

	TestOnSave bool

	// 手机端 AI 可回复相关配置（截图配置项）
	AgentEnabled  bool
	AutoNotify    bool
	ReplyCategory string
	SessionID     string
	APIKey        string
	ManageServer  string
}

func defaultConfig() Config {
	return Config{
		Enabled:          false,
		Server:           DefaultServer,
		Nickname:         "",
		IconURL:          "",
		NoticeEnabled:    true,
		MsgTypes:         []string{},
		IncludeDirected:  false,
		EventTransfer:    true,
		EventSubscribe:   true,
		EventDownload:    true,
		EventScraped:     true,
		DedupEnabled:     true,
		DedupWindow:      60,
		AggregateEnabled: true,
		AggregateWindow:  60,
		OrganizeWindow:   120,
		EnrichMetadata:   true,
		RenderMode:       "auto",
		LayoutMode:       "auto",
		ImagePriority:    "poster",
		CardWidth:        260,
		RichWidth:        89,
		BodyFontSize:     11,
		HTMLHeight:       0,
		RequestTimeout:   10,
		TestOnSave:       false,
		// Agent reply requires a separate management endpoint contract which
		// the current Neo bridge does not expose. Keep it opt-in and harmless.
		AgentEnabled:  false,
		AutoNotify:    true,
		ReplyCategory: "CC通知",
		SessionID:     "meow-agent",
		APIKey:        "",
		ManageServer:  "https://api.chuckfang.com:12500",
	}
}

// ToMap 返回完整的持久化配置字典（所有键均存在且类型确定）。
func (c Config) ToMap() map[string]any {
	msgtypes := c.MsgTypes
	if msgtypes == nil {
		msgtypes = []string{}
	}
	return map[string]any{
		"enabled":           c.Enabled,
		"server":            c.Server,
		"nickname":          c.Nickname,
		"icon_url":          c.IconURL,
		"notice_enabled":    c.NoticeEnabled,
		"msgtypes":          msgtypes,
		"include_directed":  c.IncludeDirected,
		"event_transfer":    c.EventTransfer,
		"event_subscribe":   c.EventSubscribe,
		"event_download":    c.EventDownload,
		"event_scraped":     c.EventScraped,
		"dedup_enabled":     c.DedupEnabled,
		"dedup_window":      c.DedupWindow,
		"aggregate_enabled": c.AggregateEnabled,
		"aggregate_window":  c.AggregateWindow,
		"organize_window":   c.OrganizeWindow,
		"enrich_metadata":   c.EnrichMetadata,
		"render_mode":       c.RenderMode,
		"layout_mode":       c.LayoutMode,
		"image_priority":    c.ImagePriority,
		"card_width":        c.CardWidth,
		"rich_width":        c.RichWidth,
		"body_font_size":    c.BodyFontSize,
		"html_height":       c.HTMLHeight,
		"request_timeout":   c.RequestTimeout,
		"test_on_save":      c.TestOnSave,
		"agent_enabled":     c.AgentEnabled,
		"auto_notify":       c.AutoNotify,
		"reply_category":    c.ReplyCategory,
		"session_id":        c.SessionID,
		"api_key":           c.APIKey,
		"manage_server":     c.ManageServer,
	}
}

// configFromMap 将宿主保存的任意 JSON 配置解析并规范化为强类型 Config。
// 缺失键使用默认值；类型不合法或越界的值会被安全纠正，只有安全相关的严重错误才返回 error。
func configFromMap(m map[string]any) (Config, error) {
	cfg := defaultConfig()
	if m == nil {
		return cfg, nil
	}
	cfg.Enabled = pickBool(m, "enabled", cfg.Enabled)
	cfg.Server = pickString(m, "server", cfg.Server)
	cfg.Nickname = pickString(m, "nickname", cfg.Nickname)
	cfg.IconURL = pickString(m, "icon_url", cfg.IconURL)
	cfg.NoticeEnabled = pickBool(m, "notice_enabled", cfg.NoticeEnabled)
	cfg.MsgTypes = pickStringSlice(m, "msgtypes")
	cfg.IncludeDirected = pickBool(m, "include_directed", cfg.IncludeDirected)
	cfg.EventTransfer = pickBool(m, "event_transfer", cfg.EventTransfer)
	cfg.EventSubscribe = pickBool(m, "event_subscribe", cfg.EventSubscribe)
	cfg.EventDownload = pickBool(m, "event_download", cfg.EventDownload)
	cfg.EventScraped = pickBool(m, "event_scraped", cfg.EventScraped)
	cfg.DedupEnabled = pickBool(m, "dedup_enabled", cfg.DedupEnabled)
	cfg.DedupWindow = pickInt(m, "dedup_window", cfg.DedupWindow)
	cfg.AggregateEnabled = pickBool(m, "aggregate_enabled", cfg.AggregateEnabled)
	cfg.AggregateWindow = pickInt(m, "aggregate_window", cfg.AggregateWindow)
	cfg.OrganizeWindow = pickInt(m, "organize_window", cfg.OrganizeWindow)
	cfg.EnrichMetadata = pickBool(m, "enrich_metadata", cfg.EnrichMetadata)
	cfg.RenderMode = strings.ToLower(pickString(m, "render_mode", cfg.RenderMode))
	cfg.LayoutMode = strings.ToLower(pickString(m, "layout_mode", cfg.LayoutMode))
	cfg.ImagePriority = strings.ToLower(pickString(m, "image_priority", cfg.ImagePriority))
	cfg.CardWidth = pickInt(m, "card_width", cfg.CardWidth)
	cfg.RichWidth = pickInt(m, "rich_width", cfg.RichWidth)
	cfg.BodyFontSize = pickInt(m, "body_font_size", cfg.BodyFontSize)
	cfg.HTMLHeight = pickInt(m, "html_height", cfg.HTMLHeight)
	cfg.RequestTimeout = pickInt(m, "request_timeout", cfg.RequestTimeout)
	cfg.TestOnSave = pickBool(m, "test_on_save", cfg.TestOnSave)
	cfg.AgentEnabled = pickBool(m, "agent_enabled", cfg.AgentEnabled)
	cfg.AutoNotify = pickBool(m, "auto_notify", cfg.AutoNotify)
	cfg.ReplyCategory = pickString(m, "reply_category", cfg.ReplyCategory)
	cfg.SessionID = pickString(m, "session_id", cfg.SessionID)
	cfg.APIKey = pickString(m, "api_key", cfg.APIKey)
	cfg.ManageServer = pickString(m, "manage_server", cfg.ManageServer)
	return cfg.normalize()
}

// normalize 校验并规范化配置值，返回可安全持久化的 Config。
func (c Config) normalize() (Config, error) {
	// ---- 服务器地址 ----
	server, err := normalizeServer(c.Server)
	if err != nil {
		return c, err
	}
	c.Server = server

	// ---- 昵称 ----
	nick := strings.TrimSpace(c.Nickname)
	if nick != "" {
		if nick == "." || nick == ".." || strings.ContainsAny(nick, `/\`) {
			return c, errors.New("MeoW 昵称不合法：不能是 . 或 ..，也不能包含斜杠")
		}
		for _, r := range nick {
			if !unicode.IsPrint(r) {
				return c, errors.New("MeoW 昵称不合法：包含不可见字符")
			}
		}
	}
	c.Nickname = nick

	// ---- 图标 ----
	icon := strings.TrimSpace(c.IconURL)
	if icon != "" {
		if u, ok := safeURL(icon, false); ok {
			icon = u
		} else {
			return c, errors.New("通知图标 URL 不合法：仅支持无空格的 http/https 地址")
		}
	}
	c.IconURL = icon

	// ---- 通知类型 ----
	msgtypes := make([]string, 0, len(c.MsgTypes))
	seen := make(map[string]struct{}, len(c.MsgTypes))
	for _, raw := range c.MsgTypes {
		cat := normalizeCategory(raw)
		if !isKnownCategory(cat) {
			continue
		}
		if _, dup := seen[cat]; dup {
			continue
		}
		seen[cat] = struct{}{}
		msgtypes = append(msgtypes, cat)
	}
	// 按规范分类顺序排列，便于 UI 稳定显示
	ordered := make([]string, 0, len(msgtypes))
	for _, cat := range MessageCategories {
		if _, ok := seen[cat]; ok {
			ordered = append(ordered, cat)
		}
	}
	c.MsgTypes = ordered

	// ---- 排版 ----
	if !isRenderMode(c.RenderMode) {
		c.RenderMode = "auto"
	}
	if !isLayoutMode(c.LayoutMode) {
		c.LayoutMode = "auto"
	}
	if c.ImagePriority != "image" {
		c.ImagePriority = "poster"
	}
	c.ReplyCategory = strings.TrimSpace(c.ReplyCategory)
	if c.ReplyCategory == "" {
		c.ReplyCategory = "CC通知"
	}
	c.SessionID = strings.TrimSpace(c.SessionID)
	if c.SessionID == "" {
		c.SessionID = "meow-agent"
	}
	c.APIKey = strings.TrimSpace(c.APIKey)
	c.ManageServer = strings.TrimRight(strings.TrimSpace(c.ManageServer), "/")
	if c.ManageServer == "" {
		c.ManageServer = "https://api.chuckfang.com:12500"
	}

	// ---- 数值范围 ----
	c.CardWidth = clampInt(c.CardWidth, 180, 500, 260)
	c.RichWidth = clampInt(c.RichWidth, 70, 100, 89)
	c.BodyFontSize = clampInt(c.BodyFontSize, 9, 20, 11)
	c.HTMLHeight = clampInt(c.HTMLHeight, 0, 2000, 0)
	c.RequestTimeout = clampInt(c.RequestTimeout, 3, 30, 10)
	c.DedupWindow = clampInt(c.DedupWindow, 5, 600, 60)
	// 1.0.35/1.0.36 的旧默认值是 3 秒（范围 1–10），升级时迁到新的 60 秒默认值。
	if c.AggregateWindow == 3 {
		c.AggregateWindow = 60
	}
	c.AggregateWindow = clampInt(c.AggregateWindow, 1, 600, 60)
	c.OrganizeWindow = clampInt(c.OrganizeWindow, 1, 600, 120)
	return c, nil
}

// normalizeServer 校验 MeoW 服务器地址并去掉末尾斜杠。
func normalizeServer(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return DefaultServer, nil
	}
	if len(s) > 512 {
		return "", errors.New("MeoW 服务器地址过长")
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return "", errors.New("MeoW 服务器地址不合法：不能包含空白或控制字符")
		}
	}
	if strings.Contains(s, `\`) {
		return "", errors.New("MeoW 服务器地址不合法")
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil {
		return "", errors.New("MeoW 服务器地址不合法：需为 http/https 地址且不能包含账号信息")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("MeoW 服务器地址不合法：仅支持 http/https")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("MeoW 服务器地址不合法：不能包含查询参数或锚点")
	}
	return strings.TrimRight(s, "/"), nil
}

// IsReady 判断配置是否具备向 MeoW 推送的基本条件（启用 + 地址与昵称有效）。
func (c Config) IsReady() bool {
	if !c.Enabled {
		return false
	}
	if _, err := meowEndpoint(c.Server, c.Nickname); err != nil {
		return false
	}
	return true
}

// ---- 规范化辅助 ----

func cleanCategory(raw string) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.TrimSpace(raw) {
		if !unicode.IsPrint(r) {
			continue
		}
		if n >= 10 {
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

func isKnownCategory(cat string) bool {
	for _, c := range MessageCategories {
		if c == cat {
			return true
		}
	}
	return false
}

// normalizeCategory 与 Neo 宿主 v1.0.17 通知中心的 NormalizeNotificationCategory 保持一致
// （internal/notify/queue.go），兼容 V3/英文枚举写法；未知自定义分类原样返回。
func normalizeCategory(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	switch strings.ToLower(s) {
	case "下载", "资源下载", "download", "downloadadded":
		return "资源下载"
	case "整理", "整理入库", "入库", "organize", "organizesuccess", "transfer", "strm":
		return "整理入库"
	case "订阅", "订阅动态", "subscribe", "subscribeadded", "subscribecomplete":
		return "订阅"
	case "站点", "站点与签到", "站点签到", "site", "sitemessage":
		return "站点"
	case "115风控", "115 风控", "115", "cloudguard", "cloud115", "u115", "cloud139", "u139", "cloudguangya", "guangya":
		return "115风控"
	case "媒体服务器", "媒体库", "媒体库通知", "媒体播放", "媒体入库", "mediaserver", "media_server", "emby", "jellyfin", "plex":
		return "媒体服务器"
	case "手动处理", "manual":
		return "手动处理"
	case "插件", "插件消息", "plugin":
		return "插件"
	case "智能体", "agent", "aiagent", "ai_agent":
		return "智能体"
	case "系统", "系统通知", "系统与插件", "system", "其它", "其他", "other", "工作流", "workflow", "告警", "alert":
		return "系统"
	default:
		return s
	}
}

func isRenderMode(v string) bool {
	for _, m := range RenderModes {
		if m == v {
			return true
		}
	}
	return false
}

func isLayoutMode(v string) bool {
	for _, m := range LayoutModes {
		if m == v {
			return true
		}
	}
	return false
}

func clampInt(v, lo, hi, def int) int {
	if v == 0 {
		return def
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func pickBool(m map[string]any, key string, cur bool) bool {
	v, ok := m[key]
	if !ok || v == nil {
		return cur
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "1", "on", "yes":
			return true
		case "false", "0", "off", "no", "":
			return false
		}
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case json.Number:
		if f, err := x.Float64(); err == nil {
			return f != 0
		}
	}
	return cur
}

func pickInt(m map[string]any, key string, cur int) int {
	v, ok := m[key]
	if !ok || v == nil {
		return cur
	}
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return cur
		}
		return int(math.Round(x))
	case float32:
		return int(math.Round(float64(x)))
	case int:
		return x
	case int64:
		return int(x)
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return int(i)
		}
		if f, err := x.Float64(); err == nil {
			return int(math.Round(f))
		}
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return cur
		}
		if i, err := strconv.Atoi(s); err == nil {
			return i
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int(math.Round(f))
		}
	}
	return cur
}

func pickString(m map[string]any, key string, cur string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return cur
	}
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return cur
	}
}

func pickStringSlice(m map[string]any, key string) []string {
	v, ok := m[key]
	if !ok || v == nil {
		return []string{}
	}
	out := []string{}
	switch x := v.(type) {
	case []string:
		out = append(out, x...)
	case []any:
		for _, item := range x {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
	case string:
		for _, part := range strings.FieldsFunc(x, func(r rune) bool { return r == ',' || r == '，' || r == '\n' }) {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

// ---- 展示文案辅助 ----

func renderModeLabel(mode string) string {
	switch mode {
	case "rich":
		return "富文本优先"
	case "html":
		return "强制 HTML 卡片"
	case "text":
		return "始终纯文本"
	default:
		return "智能适配"
	}
}

func layoutModeLabel(mode string) string {
	switch mode {
	case "portrait":
		return "左图右文"
	case "landscape":
		return "上图下文"
	default:
		return "智能双布局"
	}
}

func strategyLabel(cfg Config) string {
	parts := []string{renderModeLabel(cfg.RenderMode)}
	if cfg.RenderMode != "text" {
		parts = append(parts, layoutModeLabel(cfg.LayoutMode))
		if cfg.HTMLHeight > 0 {
			parts = append(parts, fmt.Sprintf("固定高度 %dpx", cfg.HTMLHeight))
		} else {
			parts = append(parts, "自动高度")
		}
		parts = append(parts, fmt.Sprintf("%dpx", cfg.BodyFontSize))
	}
	return strings.Join(parts, " · ")
}
