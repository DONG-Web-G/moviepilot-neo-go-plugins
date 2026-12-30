package main

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestDefaultConfigMatchesUpstreamFormDefaults(t *testing.T) {
	cfg := defaultConfig()
	defs := formDefaults()

	checks := map[string]any{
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
		"interval":                cfg.Interval,
		"interval_cron":           cfg.IntervalCron,
		"interval_time":           cfg.IntervalTimeRaw,
		"interval_unit":           cfg.IntervalUnit,
		"tracker_mappings_str":    cfg.TrackerMappingsStr,
		"site_prefix":             cfg.SitePrefix,
		"media_prefix":            cfg.MediaPrefix,
		"site_tag_aliases":        cfg.SiteTagAliases,
	}
	if len(checks) != len(defs) {
		t.Fatalf("默认键数量不一致: cfg=%d formDefaults=%d", len(checks), len(defs))
	}
	for key, want := range defs {
		got, ok := checks[key]
		if !ok {
			t.Fatalf("配置缺少默认键 %q", key)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("默认值 %s: got %#v want %#v", key, got, want)
		}
	}
	if cfg.IntervalTime != 6 {
		t.Errorf("interval_time 默认解析值应为 6，got %d", cfg.IntervalTime)
	}
	if len(cfg.Downloaders) != 0 {
		t.Errorf("downloaders 默认应为空，got %#v", cfg.Downloaders)
	}
}

func TestApplyConfigMapMatchesUpstreamSemantics(t *testing.T) {
	raw := map[string]any{
		"enabled":                 true,
		"onlyonce":                true,
		"enabled_tag":             false,
		"enabled_media_tag":       true,
		"enabled_media_recognize": true,
		"enabled_category":        true,
		"enabled_del_tags":        true,
		"category_movie":          "电影2",
		"category_tv":             "电视2",
		"category_anime":          "动漫2",
		"downloaders":             []any{"qb", "tr", "qb", "  "},
		"interval":                "固定间隔",
		"interval_cron":           "*/10 * * * *",
		"interval_time":           "8",
		"interval_unit":           "分钟",
		"tracker_mappings_str":    "a.example -> b.example",
		"site_prefix":             "站-",
		"media_prefix":            "剧-",
		"site_tag_aliases":        "馒头 -> MT",
	}
	cfg, trackerPresent := applyConfigMap(defaultConfig(), raw)
	if !trackerPresent {
		t.Fatal("显式携带 tracker_mappings_str 应返回 present=true")
	}
	if !cfg.Enabled || !cfg.OnlyOnce || cfg.EnabledTag || !cfg.EnabledMediaTag || !cfg.EnabledMediaRecognize ||
		!cfg.EnabledCategory || !cfg.EnabledDelTags {
		t.Errorf("布尔配置解析错误: %+v", cfg)
	}
	if cfg.CategoryMovie != "电影2" || cfg.CategoryTV != "电视2" || cfg.CategoryAnime != "动漫2" {
		t.Errorf("分类配置解析错误: %+v", cfg)
	}
	if !reflect.DeepEqual(cfg.Downloaders, []string{"qb", "tr"}) {
		t.Errorf("downloaders 应去空/去重保序: %#v", cfg.Downloaders)
	}
	if cfg.Interval != "固定间隔" || cfg.IntervalCron != "*/10 * * * *" || cfg.IntervalUnit != "分钟" {
		t.Errorf("定时配置解析错误: %+v", cfg)
	}
	if cfg.IntervalTime != 8 || cfg.IntervalTimeRaw != "8" {
		t.Errorf("interval_time 解析错误: %d/%q", cfg.IntervalTime, cfg.IntervalTimeRaw)
	}
	if cfg.SiteTagAliases != "馒头 -> MT" {
		t.Errorf("site_tag_aliases 原样字符串解析错误: %q", cfg.SiteTagAliases)
	}
	if cfg.TrackerMappingsStr != "a.example -> b.example" || cfg.SitePrefix != "站-" || cfg.MediaPrefix != "剧-" {
		t.Errorf("映射/前缀解析错误: %+v", cfg)
	}
}

func TestApplyConfigMapEmptyValuesFallbackLikeUpstreamOr(t *testing.T) {
	cfg, present := applyConfigMap(defaultConfig(), map[string]any{
		"category_movie":       "",
		"category_tv":          "",
		"category_anime":       "",
		"interval":             "",
		"interval_cron":        "",
		"interval_unit":        "",
		"interval_time":        "not-a-number",
		"tracker_mappings_str": "",
		"site_prefix":          "",
		"media_prefix":         "",
		"downloaders":          nil,
	})
	if !present {
		t.Fatal("tracker_mappings_str 键存在（即使空串）应视为 present")
	}
	if cfg.CategoryMovie != defaultCategoryMovie || cfg.CategoryTV != defaultCategoryTV || cfg.CategoryAnime != defaultCategoryAnime {
		t.Errorf("空分类应回退默认值: %+v", cfg)
	}
	if cfg.Interval != defaultInterval || cfg.IntervalCron != defaultIntervalCron || cfg.IntervalUnit != defaultIntervalUnit {
		t.Errorf("空定时配置应回退默认值: %+v", cfg)
	}
	if cfg.IntervalTime != 6 {
		t.Errorf("非法 interval_time 应回退 6，got %d", cfg.IntervalTime)
	}
	if cfg.IntervalTimeRaw != "not-a-number" {
		t.Errorf("应按上游保留原始字符串，got %q", cfg.IntervalTimeRaw)
	}
	if cfg.TrackerMappingsStr != "" {
		t.Errorf("显式空 tracker_mappings_str 应保留空（默认映射仍在运行时合并），got %q", cfg.TrackerMappingsStr)
	}
	if cfg.SitePrefix != "" || cfg.MediaPrefix != "" {
		t.Errorf("空前缀应保留空: %+v", cfg)
	}
	if len(cfg.Downloaders) != 0 {
		t.Errorf("downloaders=nil 应为空列表，got %#v", cfg.Downloaders)
	}
}

func TestConfigToMapRoundTrip(t *testing.T) {
	cfg := defaultConfig()
	cfg.Enabled = true
	cfg.Downloaders = []string{"qb", "tr"}
	cfg.IntervalTimeRaw = "abc"
	cfg.IntervalTime = 6
	m := configToMap(cfg)
	// 上游 3.4.0 的 18 个 get_form 默认键 + downloaders。
	if len(m) != 19 {
		t.Fatalf("configToMap 键数量异常: %d %#v", len(m), m)
	}
	if m["interval_time"] != "abc" {
		t.Errorf("应保留原始 interval_time 字符串，got %#v", m["interval_time"])
	}
	if got, ok := m["downloaders"].([]string); !ok || !reflect.DeepEqual(got, []string{"qb", "tr"}) {
		t.Errorf("downloaders 类型/值异常: %#v", m["downloaders"])
	}
	// 空 downloaders 回写也必须是非 nil 空数组，便于 iframe 与宿主 JSON 往返。
	m2 := configToMap(defaultConfig())
	if got, ok := m2["downloaders"].([]string); !ok || got == nil || len(got) != 0 {
		t.Errorf("空 downloaders 应为 []string{}，got %#v", m2["downloaders"])
	}

	cfg2, _ := applyConfigMap(defaultConfig(), m)
	if cfg2.Enabled != cfg.Enabled || !reflect.DeepEqual(cfg2.Downloaders, cfg.Downloaders) || cfg2.IntervalTimeRaw != "abc" {
		t.Errorf("roundtrip 失败: %+v", cfg2)
	}
	raw, err := json.Marshal(configToMap(cfg))
	if err != nil {
		t.Fatalf("配置无法 JSON 序列化: %v", err)
	}
	for _, key := range []string{"enabled", "onlyonce", "enabled_tag", "enabled_media_tag", "enabled_media_recognize",
		"enabled_category", "enabled_del_tags", "category_movie", "category_tv", "category_anime", "downloaders",
		"interval", "interval_cron", "interval_time", "interval_unit", "tracker_mappings_str", "site_prefix", "media_prefix", "site_tag_aliases"} {
		if !strings.Contains(string(raw), `"`+key+`"`) {
			t.Errorf("JSON 缺少配置键 %q", key)
		}
	}
}

func TestStrToNumberMatchesUpstream(t *testing.T) {
	if got := strToNumber(" 8 ", 6); got != 8 {
		t.Errorf("Python int() 允许空白，期望 8，got %d", got)
	}
	if got := strToNumber("invalid", 6); got != 6 {
		t.Errorf("非法值应回退 6，got %d", got)
	}
	if got := strToNumber("", 6); got != 6 {
		t.Errorf("空值应回退 6，got %d", got)
	}
	if got := strToNumber("6.0", 6); got != 6 {
		t.Errorf("浮点字符串应按 Python int 失败回退，got %d", got)
	}
}

func TestInitPersistsDefaultTrackerMappingsWhenKeyAbsent(t *testing.T) {
	host := newFakeHost()
	p := NewPlugin()
	p.onlyOnceDelay = 5e6 // 5ms（仅用于避免测试等待）
	_, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Config: map[string]any{"enabled": false, "interval": "禁用"},
	})
	if err != nil {
		t.Fatalf("Init 失败: %v", err)
	}
	host.mu.Lock()
	saves := host.configSaves
	host.mu.Unlock()
	if len(saves) == 0 {
		t.Fatal("上游在 config 缺少 tracker_mappings_str 时应写回默认映射并保存配置")
	}
	last := saves[len(saves)-1]
	if last["tracker_mappings_str"] != trackerMappingsDefault {
		t.Errorf("保存的 tracker_mappings_str 应为默认映射文本，got %#v", last["tracker_mappings_str"])
	}
	if last["enabled"] != false {
		t.Errorf("应保留 enabled=false，got %#v", last["enabled"])
	}
	if p.currentConfig().TrackerMappingsStr != trackerMappingsDefault {
		t.Errorf("内存配置也应使用默认映射文本，got %q", p.currentConfig().TrackerMappingsStr)
	}
}

func TestInitDoesNotOverwriteExplicitEmptyTrackerMappings(t *testing.T) {
	host := newFakeHost()
	p := NewPlugin()
	_, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Config: map[string]any{"enabled": false, "interval": "禁用", "tracker_mappings_str": ""},
	})
	if err != nil {
		t.Fatalf("Init 失败: %v", err)
	}
	host.mu.Lock()
	saves := len(host.configSaves)
	host.mu.Unlock()
	if saves != 0 {
		t.Errorf("显式 tracker_mappings_str 键存在时不应触发首次默认写入，saves=%d", saves)
	}
	if p.currentConfig().TrackerMappingsStr != "" {
		t.Errorf("内存应保留用户显式空串，got %q", p.currentConfig().TrackerMappingsStr)
	}
}

func TestInitResetsOnlyOnceAndPersistsFalse(t *testing.T) {
	host := newFakeHost()
	p := NewPlugin()
	p.onlyOnceDelay = 5e6
	_, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Config: map[string]any{
			"enabled":                 false,
			"interval":                "禁用",
			"onlyonce":                true,
			"tracker_mappings_str":    trackerMappingsDefault,
			"enabled_media_recognize": false,
		},
	})
	if err != nil {
		t.Fatalf("Init 失败: %v", err)
	}
	if p.currentConfig().OnlyOnce {
		t.Error("Init 后内存 onlyonce 应复位为 false")
	}
	host.mu.Lock()
	saves := host.configSaves
	host.mu.Unlock()
	if len(saves) == 0 {
		t.Fatal("onlyonce 复位后应写回配置")
	}
	if v, _ := saves[len(saves)-1]["onlyonce"].(bool); v {
		t.Errorf("持久化配置的 onlyonce 应为 false，got %#v", saves[len(saves)-1]["onlyonce"])
	}
}

func TestApplyInitConfigMissingBoolKeysMatchUpstreamInit(t *testing.T) {
	// 上游 init_plugin 对非空 config 使用 config.get(key)：缺失/None 布尔键为假，enabled_tag 缺省为关闭。
	cfg, _ := applyInitConfig(map[string]any{"enabled": true, "interval": "禁用"})
	if cfg.EnabledTag {
		t.Error("非空配置缺 enabled_tag 时上游为 None（假），站点标签应关闭")
	}
	cfg, _ = applyInitConfig(map[string]any{"enabled": true, "enabled_tag": nil, "interval": "禁用"})
	if cfg.EnabledTag {
		t.Error("enabled_tag=null 应按上游 None（假）关闭")
	}
	cfg, _ = applyInitConfig(map[string]any{"enabled": true, "enabled_tag": true, "interval": "禁用"})
	if !cfg.EnabledTag {
		t.Error("显式 enabled_tag=true 应开启站点标签")
	}
	// 空配置沿用 get_form 默认值（enabled_tag=true）。
	cfg, _ = applyInitConfig(nil)
	if !cfg.EnabledTag {
		t.Error("空配置应沿用表单默认 enabled_tag=true")
	}
	cfg, _ = applyInitConfig(map[string]any{})
	if !cfg.EnabledTag {
		t.Error("空 map 配置应沿用表单默认 enabled_tag=true")
	}
	// 其余缺失布尔键也按假处理。
	cfg, _ = applyInitConfig(map[string]any{"enabled": "true"})
	if !cfg.Enabled || cfg.OnlyOnce || cfg.EnabledMediaTag || cfg.EnabledMediaRecognize || cfg.EnabledCategory || cfg.EnabledDelTags {
		t.Errorf("非空配置缺失布尔键解析错误: %+v", cfg)
	}
}

func TestInitPartialConfigMissingEnabledTagDisablesSiteTag(t *testing.T) {
	host := newFakeHost()
	host.sites = siteSummaries("站点")
	host.histories["abc"] = historyItem("站点", "", "", 0)
	host.downloaders = []pluginsdk.DownloaderSnapshot{
		snapshot("qb", "qbittorrent", torrentRow("abc", "种子A", 100, 1, nil, "", "")),
	}
	p := NewPlugin()
	_, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{
		Config: map[string]any{
			"enabled":           true,
			"downloaders":       []any{"qb"},
			"interval":          "禁用",
			"enabled_media_tag": false,
			"enabled_category":  false,
		},
	})
	if err != nil {
		t.Fatalf("Init 失败: %v", err)
	}
	if p.currentConfig().EnabledTag {
		t.Fatal("部分配置缺 enabled_tag 时应按上游关闭站点标签")
	}
	if err := p.runComplementedHistory(context.Background()); err != nil {
		t.Fatalf("runComplementedHistory 失败: %v", err)
	}
	if reqs := setTagRequests(host); len(reqs) != 0 {
		t.Fatalf("站点标签关闭时不应写入站点标签: %+v", reqs)
	}
}

func TestInitInternalSavePreservesUnknownKeysAndRawValues(t *testing.T) {
	host := newFakeHost()
	p := NewPlugin()
	p.onlyOnceDelay = time.Hour
	defer func() { _ = p.Stop(context.Background()) }()
	raw := map[string]any{
		"enabled":       true,
		"onlyonce":      true,
		"interval":      "禁用",
		"interval_time": float64(6),
		"interval_unit": "小时",
		"interval_cron": "5 4 * * *",
		"foo":           "bar",
		"downloaders":   []any{"qb"},
	}
	// 缺 tracker_mappings_str 触发首次默认写入；onlyonce=true 触发复位；两者共用一次原始字典保存。
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: raw}); err != nil {
		t.Fatalf("Init 失败: %v", err)
	}
	if p.currentConfig().EnabledTag {
		t.Error("非空配置缺 enabled_tag 应为关闭")
	}
	host.mu.Lock()
	saves := append([]map[string]any{}, host.configSaves...)
	host.mu.Unlock()
	if len(saves) != 1 {
		t.Fatalf("应保存一次原始配置，got %d", len(saves))
	}
	last := saves[0]
	if last["foo"] != "bar" {
		t.Errorf("内部保存应保留未知键 foo，got %#v", last["foo"])
	}
	if v, ok := last["interval_time"].(float64); !ok || v != 6 {
		t.Errorf("内部保存应保留原始 interval_time 数字形态，got %#v (%T)", last["interval_time"], last["interval_time"])
	}
	if last["interval"] != "禁用" || last["interval_unit"] != "小时" || last["interval_cron"] != "5 4 * * *" {
		t.Errorf("interval 系列原始值应保留: %#v %#v %#v", last["interval"], last["interval_unit"], last["interval_cron"])
	}
	if v, _ := last["onlyonce"].(bool); v {
		t.Errorf("onlyonce 应复位为 false，got %#v", last["onlyonce"])
	}
	if last["tracker_mappings_str"] != trackerMappingsDefault {
		t.Errorf("缺省 tracker_mappings_str 应写入默认映射，got %#v", last["tracker_mappings_str"])
	}
	if _, exists := last["enabled_tag"]; exists {
		t.Errorf("原始配置缺 enabled_tag，内部保存不应补齐该键: %#v", last["enabled_tag"])
	}
	if _, exists := last["site_prefix"]; exists {
		t.Errorf("内部保存不应补齐原始配置缺失的键（site_prefix）")
	}
}

func TestSaveConfigPreservesUnknownKeysAndRawValues(t *testing.T) {
	host := newFakeHost()
	p := NewPlugin()
	p.onlyOnceDelay = time.Hour
	defer func() { _ = p.Stop(context.Background()) }()
	initCfg := map[string]any{
		"enabled":              true,
		"enabled_tag":          true,
		"interval":             "禁用",
		"interval_time":        float64(6),
		"interval_unit":        "小时",
		"interval_cron":        "5 4 * * *",
		"downloaders":          []any{"qb"},
		"tracker_mappings_str": trackerMappingsDefault,
		"foo":                  "bar",
	}
	if _, err := p.initWithHost(context.Background(), host, pluginsdk.InitRequest{Config: initCfg}); err != nil {
		t.Fatalf("Init 失败: %v", err)
	}
	if err := p.saveConfig(context.Background(), map[string]any{
		"onlyonce":      true,
		"interval_time": float64(8),
		"interval_unit": "分钟",
		"interval_cron": "10 3 * * *",
		"bar":           "baz",
	}); err != nil {
		t.Fatalf("saveConfig 失败: %v", err)
	}
	host.mu.Lock()
	saves := append([]map[string]any{}, host.configSaves...)
	host.mu.Unlock()
	if len(saves) != 1 {
		t.Fatalf("Init 无 dirty 时仅 saveConfig 应保存一次，got %d", len(saves))
	}
	last := saves[0]
	if last["foo"] != "bar" || last["bar"] != "baz" {
		t.Errorf("保存应合并保留旧未知键并写入新未知键: foo=%#v bar=%#v", last["foo"], last["bar"])
	}
	if v, ok := last["interval_time"].(float64); !ok || v != 8 {
		t.Errorf("应保留 body 传入的 interval_time 数字形态，got %#v (%T)", last["interval_time"], last["interval_time"])
	}
	if last["interval_unit"] != "分钟" || last["interval_cron"] != "10 3 * * *" {
		t.Errorf("interval_unit/cron 应使用 body 原始值: %#v %#v", last["interval_unit"], last["interval_cron"])
	}
	if last["tracker_mappings_str"] != trackerMappingsDefault {
		t.Errorf("未出现在 body 的 tracker 配置应保留: %#v", last["tracker_mappings_str"])
	}
	if v, _ := last["onlyonce"].(bool); v {
		t.Errorf("onlyonce 应复位为 false，got %#v", last["onlyonce"])
	}
	cur := p.currentConfig()
	if cur.IntervalTime != 8 || cur.IntervalTimeRaw != "8" || cur.IntervalUnit != "分钟" || cur.IntervalCron != "10 3 * * *" || cur.OnlyOnce {
		t.Errorf("内存配置解析错误: %+v", cur)
	}

	// 表单/GET 配置仍返回 19 键规范化视图（有意差异）：未知键不进入 iframe 表单，但持久化保留。
	resp := p.HandleAction(context.Background(), &pluginsdk.ActionRequest{Action: "/config", Method: http.MethodGet})
	var env struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &env); err != nil {
		t.Fatalf("GET /config 响应解析失败: %v", err)
	}
	if _, exists := env.Data["foo"]; exists {
		t.Errorf("规范化表单视图不应暴露未知键 foo: %#v", env.Data["foo"])
	}
	if len(env.Data) != 19 {
		t.Errorf("表单视图应保持 19 个已知键，got %d", len(env.Data))
	}
}

func TestWhitespaceIntervalValuesNotTrimmedOrDefaulted(t *testing.T) {
	cfg, _ := applyInitConfig(map[string]any{
		"enabled":       true,
		"interval":      " ",
		"interval_unit": " ",
		"interval_cron": " ",
	})
	if cfg.Interval != " " || cfg.IntervalUnit != " " || cfg.IntervalCron != " " {
		t.Errorf("空白 interval 系列应按上游保留，不得 TrimSpace 或回退默认: interval=%q unit=%q cron=%q", cfg.Interval, cfg.IntervalUnit, cfg.IntervalCron)
	}
	// 空串仍按上游 `or 默认值` 回退。
	cfg, _ = applyInitConfig(map[string]any{
		"enabled":       true,
		"interval":      "",
		"interval_unit": "",
		"interval_cron": "",
	})
	if cfg.Interval != defaultInterval || cfg.IntervalUnit != defaultIntervalUnit || cfg.IntervalCron != defaultIntervalCron {
		t.Errorf("显式空串应回退默认值: interval=%q unit=%q cron=%q", cfg.Interval, cfg.IntervalUnit, cfg.IntervalCron)
	}
	// 空白 interval 不等于“计划任务/固定间隔”→ 不注册主 cron，也不启动固定间隔定时器。
	cfg.Interval = " "
	p := newTestPlugin(newFakeHost(), cfg)
	if jobs := p.cronJobs(); len(jobs) != 0 {
		t.Errorf("空白 interval 不应注册主任务: %+v", jobs)
	}
}

func TestBuiltinManifestHasNoSidebarAndRequiredCapabilities(t *testing.T) {
	m := builtinManifest()
	if m.ID != "DownloadSiteTag" || m.StorageNamespace != "DownloadSiteTag" || m.Binary != "downloadsitetag" {
		t.Fatalf("manifest 标识错误: %+v", m)
	}
	if m.Name != "下载任务分类与标签" || m.Version != pluginVersion || m.MinCoreVersion != "1.0.19-0" {
		t.Fatalf("manifest 名称/版本错误: %+v", m)
	}
	for _, text := range []string{m.Description, m.CronJobs[0].Description, m.CronJobs[1].Description} {
		if strings.Contains(text, "宿主缺口") || strings.Contains(text, "Issue #533") {
			t.Errorf("宿主 v1.0.17 已解决相关缺口，manifest 文案不应保留旧缺口说明: %q", text)
		}
	}
	if len(m.SidebarNav) != 0 {
		t.Errorf("上游 get_page() 无详情页，不应声明 sidebar_nav: %+v", m.SidebarNav)
	}
	if m.UI.Mode != pluginsdk.RenderModeHybrid || m.UI.IframeEntry != "ui/index.html" || m.UI.MountProtocol != "iframe" {
		t.Errorf("hybrid UI 配置错误: %+v", m.UI)
	}
	if !m.HTTPProxy.Enabled || len(m.Events) != 1 || m.Events[0] != pluginsdk.EventDownloadAdded {
		t.Errorf("proxy/events 配置错误: %+v %+v", m.HTTPProxy, m.Events)
	}
	permSet := map[string]bool{}
	for _, p := range m.Permissions {
		permSet[p] = true
	}
	for _, want := range []string{"kv:read", "kv:write", "config:read", "config:write", "downloader:read", "downloader:write",
		"site:read", "metadata:read", "media:recognize", "ui:esm"} {
		if !permSet[want] {
			t.Errorf("缺少权限 %q", want)
		}
	}
	if permSet["transfer:read"] {
		t.Error("本插件不读取整理历史/安全索引，不应声明 transfer:read")
	}
	if permSet["net:fetch"] || permSet["notify:send"] || permSet["site:fetch"] {
		t.Errorf("不应声明未使用的高权限: %+v", m.Permissions)
	}
}

func TestManifestYAMLMatchesBuiltinManifest(t *testing.T) {
	fileManifest, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("读取 manifest.yaml 失败: %v", err)
	}
	builtin := builtinManifest()
	if fileManifest.ID != builtin.ID || fileManifest.Name != builtin.Name || fileManifest.Version != builtin.Version ||
		fileManifest.Binary != builtin.Binary || fileManifest.MinCoreVersion != builtin.MinCoreVersion {
		t.Errorf("manifest 基础字段不一致: file=%+v builtin=%+v", fileManifest, builtin)
	}
	if !reflect.DeepEqual(fileManifest.Permissions, builtin.Permissions) {
		t.Errorf("权限列表不一致: file=%v builtin=%v", fileManifest.Permissions, builtin.Permissions)
	}
	if !reflect.DeepEqual(fileManifest.Events, builtin.Events) {
		t.Errorf("事件列表不一致: file=%v builtin=%v", fileManifest.Events, builtin.Events)
	}
	if !reflect.DeepEqual(fileManifest.CronJobs, builtin.CronJobs) {
		t.Errorf("cron_jobs 不一致: file=%+v builtin=%+v", fileManifest.CronJobs, builtin.CronJobs)
	}
	if !reflect.DeepEqual(fileManifest.UI, builtin.UI) {
		t.Errorf("ui 不一致: file=%+v builtin=%+v", fileManifest.UI, builtin.UI)
	}
	if fileManifest.HTTPProxy.Enabled != builtin.HTTPProxy.Enabled || fileManifest.HTTPProxy.MaxBodyMB != builtin.HTTPProxy.MaxBodyMB ||
		fileManifest.HTTPProxy.MaxConcurrency != builtin.HTTPProxy.MaxConcurrency {
		t.Errorf("http_proxy 不一致: file=%+v builtin=%+v", fileManifest.HTTPProxy, builtin.HTTPProxy)
	}
	if fileManifest.Description != builtin.Description {
		t.Errorf("description 不一致:\nfile=%q\nbuiltin=%q", fileManifest.Description, builtin.Description)
	}
	if fileManifest.Author != "DONG-Web-G" || fileManifest.AuthorURL != authorURL {
		t.Errorf("作者信息错误: %+v", fileManifest)
	}
	if fileManifest.Label != builtin.Label || fileManifest.Order != builtin.Order || fileManifest.AuthLevel != builtin.AuthLevel {
		t.Errorf("label/order/auth_level 不一致: file=%+v builtin=%+v", fileManifest, builtin)
	}
}
