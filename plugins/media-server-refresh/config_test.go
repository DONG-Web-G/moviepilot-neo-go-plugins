package main

import (
	"context"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestParseConfigDefaultsAndAcceptedValues(t *testing.T) {
	cfg, err := parseConfig(nil)
	if err != nil {
		t.Fatalf("nil config: %v", err)
	}
	if cfg.Enabled || cfg.Delay != 0 || cfg.MediaServers == nil || len(cfg.MediaServers) != 0 {
		t.Fatalf("默认配置错误: %+v", cfg)
	}

	cases := []struct {
		name string
		raw  map[string]any
		want Config
	}{
		{name: "bool+number", raw: map[string]any{"enabled": true, "delay": float64(30)}, want: Config{Enabled: true, Delay: 30, MediaServers: []string{}}},
		{name: "string values", raw: map[string]any{"enabled": "true", "delay": "12.5"}, want: Config{Enabled: true, Delay: 12.5, MediaServers: []string{}}},
		{name: "zero strings", raw: map[string]any{"enabled": "0", "delay": ""}, want: Config{Enabled: false, Delay: 0, MediaServers: []string{}}},
		{name: "one string", raw: map[string]any{"enabled": "1", "delay": "0"}, want: Config{Enabled: true, Delay: 0, MediaServers: []string{}}},
		{name: "upper bound", raw: map[string]any{"enabled": true, "delay": float64(maxDelaySeconds)}, want: Config{Enabled: true, Delay: maxDelaySeconds, MediaServers: []string{}}},
		{name: "mediaservers list", raw: map[string]any{"enabled": true, "mediaservers": []any{"Emby-A", "Plex-C", "Emby-A", "  "}}, want: Config{Enabled: true, MediaServers: []string{"Emby-A", "Plex-C"}}},
		{name: "mediaservers comma string", raw: map[string]any{"mediaservers": " Emby-A , Jellyfin-B "}, want: Config{MediaServers: []string{"Emby-A", "Jellyfin-B"}}},
		{name: "mediaservers nil", raw: map[string]any{"mediaservers": nil}, want: Config{MediaServers: []string{}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseConfig(tc.raw)
			if err != nil {
				t.Fatalf("parseConfig(%v): %v", tc.raw, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("parseConfig(%v)=%+v, want %+v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestParseConfigRejectsInvalidValues(t *testing.T) {
	cases := []struct {
		name string
		raw  map[string]any
		want string
	}{
		{name: "enabled invalid", raw: map[string]any{"enabled": "maybe"}, want: "启用插件"},
		{name: "delay text", raw: map[string]any{"delay": "abc"}, want: "延迟时间"},
		{name: "delay negative", raw: map[string]any{"delay": float64(-1)}, want: "不能小于 0"},
		{name: "delay too large", raw: map[string]any{"delay": float64(maxDelaySeconds + 1)}, want: "不能超过"},
		{name: "delay NaN", raw: map[string]any{"delay": math.NaN()}, want: "不能小于 0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseConfig(tc.raw)
			if err == nil {
				t.Fatalf("parseConfig(%v) 应失败", tc.raw)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误信息 %q 未包含 %q", err.Error(), tc.want)
			}
		})
	}
}

func TestConfigToMapRoundTrip(t *testing.T) {
	cfg := Config{Enabled: true, Delay: 60, MediaServers: []string{"Emby-A", "Plex-C"}}
	raw := cfg.ToMap()
	if raw["enabled"] != true || raw["delay"] != float64(60) {
		t.Fatalf("ToMap 结果错误: %+v", raw)
	}
	if got, ok := raw["mediaservers"].([]string); !ok || !reflect.DeepEqual(got, cfg.MediaServers) {
		t.Fatalf("ToMap mediaservers 错误: %#v", raw["mediaservers"])
	}
	back, err := parseConfig(raw)
	if err != nil {
		t.Fatalf("round trip: %v", err)
	}
	if !reflect.DeepEqual(back, cfg) {
		t.Fatalf("round trip=%+v, want %+v", back, cfg)
	}
}

func TestBuiltinManifestMatchesUpstreamPortRequirements(t *testing.T) {
	m := builtinManifest()
	if m.ID != pluginID || m.StorageNamespace != pluginID || m.Binary != pluginBinary {
		t.Fatalf("manifest 标识错误: %+v", m)
	}
	if m.Name != pluginName || m.Version != pluginVersion || m.MinCoreVersion != minCoreVer {
		t.Fatalf("manifest 名称/版本错误: %+v", m)
	}
	if m.APIVersion != 1 || m.Runtime != "binary" || m.Author != pluginAuthor || m.AuthorURL != authorURL {
		t.Fatalf("manifest 基础字段错误: %+v", m)
	}
	if m.Icon != pluginIcon {
		t.Fatalf("manifest 图标应为 %q（上游 plugin_icon=refresh2.png 的本地化副本），实际 %q", pluginIcon, m.Icon)
	}
	if m.UI.Mode != pluginsdk.RenderModeHybrid || m.UI.IframeEntry != "ui/index.html" || m.UI.MountProtocol != "iframe" {
		t.Fatalf("hybrid UI 配置错误: %+v", m.UI)
	}
	if len(m.SidebarNav) != 0 {
		t.Fatalf("上游 get_page() 为空，不应声明 sidebar_nav: %+v", m.SidebarNav)
	}
	if len(m.CronJobs) != 0 {
		t.Fatalf("上游未声明定时任务，不应声明 cron_jobs: %+v", m.CronJobs)
	}
	if !m.HTTPProxy.Enabled || m.HTTPProxy.MaxBodyMB != 4 || m.HTTPProxy.MaxConcurrency != 4 {
		t.Fatalf("http_proxy 配置错误: %+v", m.HTTPProxy)
	}
	if !reflect.DeepEqual(m.Events, []string{pluginsdk.EventTransferComplete}) {
		t.Fatalf("events 应为 transfer.complete: %v", m.Events)
	}
	permSet := map[string]bool{}
	for _, p := range m.Permissions {
		permSet[p] = true
	}
	for _, want := range []string{"config:read", "config:write", "mediaserver:read", "mediaserver:write", "ui:esm"} {
		if !permSet[want] {
			t.Errorf("缺少权限 %q", want)
		}
	}
	for _, unwanted := range []string{"kv:read", "kv:write", "net:fetch", "site:read", "storage:write", "notify:send"} {
		if permSet[unwanted] {
			t.Errorf("不应声明未使用权限 %q", unwanted)
		}
	}
	if m.Resources.MaxMemoryMB != 128 {
		t.Errorf("max_memory_mb 应为 128: %d", m.Resources.MaxMemoryMB)
	}
}

func TestManifestYAMLMatchesBuiltinManifest(t *testing.T) {
	fileManifest, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("读取 manifest.yaml 失败: %v", err)
	}
	builtin := builtinManifest()
	if fileManifest.ID != builtin.ID || fileManifest.Name != builtin.Name || fileManifest.Version != builtin.Version ||
		fileManifest.Binary != builtin.Binary || fileManifest.MinCoreVersion != builtin.MinCoreVersion ||
		fileManifest.StorageNamespace != builtin.StorageNamespace {
		t.Errorf("manifest 基础字段不一致: file=%+v builtin=%+v", fileManifest, builtin)
	}
	if !reflect.DeepEqual(fileManifest.Permissions, builtin.Permissions) {
		t.Errorf("权限列表不一致: file=%v builtin=%v", fileManifest.Permissions, builtin.Permissions)
	}
	if !reflect.DeepEqual(fileManifest.Events, builtin.Events) {
		t.Errorf("事件列表不一致: file=%v builtin=%v", fileManifest.Events, builtin.Events)
	}
	if !reflect.DeepEqual(fileManifest.UI, builtin.UI) {
		t.Errorf("ui 不一致: file=%+v builtin=%+v", fileManifest.UI, builtin.UI)
	}
	if fileManifest.HTTPProxy.Enabled != builtin.HTTPProxy.Enabled || fileManifest.HTTPProxy.MaxBodyMB != builtin.HTTPProxy.MaxBodyMB ||
		fileManifest.HTTPProxy.MaxConcurrency != builtin.HTTPProxy.MaxConcurrency {
		t.Errorf("http_proxy 不一致: file=%+v builtin=%+v", fileManifest.HTTPProxy, builtin.HTTPProxy)
	}
	if fileManifest.Resources.MaxMemoryMB != builtin.Resources.MaxMemoryMB {
		t.Errorf("resources 不一致: file=%+v builtin=%+v", fileManifest.Resources, builtin.Resources)
	}
	if fileManifest.Description != builtin.Description {
		t.Errorf("description 不一致:\nfile=%q\nbuiltin=%q", fileManifest.Description, builtin.Description)
	}
	if fileManifest.Author != pluginAuthor || fileManifest.AuthorURL != authorURL {
		t.Errorf("作者信息错误: %+v", fileManifest)
	}
	if fileManifest.Icon != builtin.Icon {
		t.Errorf("icon 不一致: file=%q builtin=%q", fileManifest.Icon, builtin.Icon)
	}
	if fileManifest.Order != builtin.Order || fileManifest.AuthLevel != builtin.AuthLevel || fileManifest.Label != builtin.Label {
		t.Errorf("排序/权限级别/标签不一致: file=%+v builtin=%+v", fileManifest, builtin)
	}
}

func TestUISchemaMatchesUpstreamForm(t *testing.T) {
	p := NewPlugin()
	schema, err := p.UISchema(nil)
	if err != nil {
		t.Fatalf("UISchema: %v", err)
	}
	if schema.RenderMode != pluginsdk.RenderModeHybrid || schema.PluginID != pluginID {
		t.Fatalf("UISchema 基础字段错误: %+v", schema)
	}
	if len(schema.Tabs) != 1 || len(schema.Tabs[0].Sections) != 1 {
		t.Fatalf("UISchema tab/section 数量错误: %+v", schema.Tabs)
	}
	section := schema.Tabs[0].Sections[0]
	if section.Kind != pluginsdk.SectionKindForm || section.DataAction != "/config" || section.SubmitAction != "/config" || section.SubmitMethod != "POST" {
		t.Fatalf("UISchema 表单动作错误: %+v", section)
	}
	if len(section.Fields) != 3 {
		t.Fatalf("UISchema 字段数量应为 3（enabled/mediaservers/delay）: %+v", section.Fields)
	}
	if section.Fields[0].Key != "enabled" || section.Fields[0].Label != "启用插件" || section.Fields[0].Type != "boolean" || section.Fields[0].Default != false {
		t.Fatalf("enabled 字段错误: %+v", section.Fields[0])
	}
	if section.Fields[1].Key != "mediaservers" || section.Fields[1].Label != "媒体服务器" || section.Fields[1].Type != "multiselect" {
		t.Fatalf("mediaservers 字段错误: %+v", section.Fields[1])
	}
	if !reflect.DeepEqual(section.Fields[1].Default, []string{}) {
		t.Fatalf("mediaservers 默认应为空列表: %#v", section.Fields[1].Default)
	}
	if section.Fields[2].Key != "delay" || section.Fields[2].Label != "延迟时间（秒）" || section.Fields[2].Placeholder != "0" || section.Fields[2].Type != "number" {
		t.Fatalf("delay 字段错误: %+v", section.Fields[2])
	}

	// UISchema 动态填充宿主媒体服务器选项（title/value 均为服务器名）。
	host := newFakeRefreshHost(
		pluginsdk.AnnualMediaServerOverview{Name: "Emby-A", Type: "emby", Enabled: true},
		pluginsdk.AnnualMediaServerOverview{Name: "Plex-C", Type: "plex", Enabled: false},
	)
	hp := newTestPlugin(host, defaultConfig())
	hs, err := hp.UISchema(context.Background())
	if err != nil {
		t.Fatalf("UISchema with host: %v", err)
	}
	opts := hs.Tabs[0].Sections[0].Fields[1].Options
	if len(opts) != 2 || opts[0].Value != "Emby-A" || opts[1].Value != "Plex-C" {
		t.Fatalf("mediaservers Options 应来自宿主配置（含停用项供选择）: %+v", opts)
	}
}
