package main

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestManifestYAMLMatchesBuiltinAndContract(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("LoadManifestFile: %v", err)
	}
	builtin := builtinManifest()
	if !reflect.DeepEqual(*m, builtin) {
		// 只要字段级差异可定位即可；输出 JSON 便于排查。
		t.Fatalf("manifest.yaml 与 builtinManifest 不一致\nYAML  : %+v\nBUILTIN: %+v", *m, builtin)
	}
	if m.ID != "PTDepilerMp" || m.StorageNamespace != "PTDepilerMp" || m.Name != "PT 站点保号状态" {
		t.Fatalf("ID/命名空间/名称异常: %+v", m)
	}
	if m.Version != pluginVer || strings.TrimSpace(m.MinCoreVersion) == "" || m.Binary != "ptdepilermp" {
		t.Fatalf("版本/最低核心/二进制异常: %+v", m)
	}
	if m.Order != 59 || m.AuthLevel != 2 || m.Author != "DONG-Web-G" {
		t.Fatalf("order/auth/author 异常: %+v", m)
	}
	wantPerms := []string{"config:read", "config:write", "kv:read", "kv:write", "site:read", "site:userdata:read", "ui:esm"}
	if !reflect.DeepEqual(m.Permissions, wantPerms) {
		t.Fatalf("权限最小集不一致: got=%v want=%v", m.Permissions, wantPerms)
	}
	for _, forbidden := range []string{"site:fetch", "net:fetch", "notify:send", "site:write"} {
		for _, perm := range m.Permissions {
			if perm == forbidden {
				t.Fatalf("不应声明权限 %s", forbidden)
			}
		}
	}
	if !reflect.DeepEqual(m.Events, []string{pluginsdk.EventSiteUserDataRefreshed}) || len(m.CronJobs) != 0 {
		t.Fatalf("本插件仅声明 site.userdata.refreshed 事件、无静态 cron_jobs: events=%v cron=%v", m.Events, m.CronJobs)
	}
	if len(m.SidebarNav) != 1 {
		t.Fatalf("sidebar_nav 数量=%d", len(m.SidebarNav))
	}
	nav := m.SidebarNav[0]
	if nav.NavKey != "main" || nav.Title != "PT 站点保号状态" || nav.Section != "automation" || nav.Permission != "manage" || nav.Order != 59 {
		t.Fatalf("sidebar_nav 异常: %+v", nav)
	}
	if m.UI.Mode != pluginsdk.RenderModeHybrid || m.UI.IframeEntry != "ui/index.html" || m.UI.MountProtocol != "iframe" {
		t.Fatalf("UI 声明异常: %+v", m.UI)
	}
	if m.UI.DashboardWidget == nil {
		t.Fatal("应声明自定义 iframe 仪表盘组件")
	}
	w := m.UI.DashboardWidget
	if w.Mode != pluginsdk.DashboardWidgetModeESM || w.IframeEntry != "ui/dashboard.html" || w.MountProtocol != "iframe" {
		t.Fatalf("dashboard_widget 自定义 iframe 契约异常: %+v", w)
	}
	if w.Cols != 12 || w.Size != "full" || w.RefreshIntervalSec != 60 || w.DefaultEnabled == nil || !*w.DefaultEnabled {
		t.Fatalf("dashboard_widget 尺寸/刷新/默认显隐异常: %+v", w)
	}
	if w.EnabledConfigKey != "" {
		t.Fatalf("上游没有仪表盘开关，不应声明 enabled_config_key: %q", w.EnabledConfigKey)
	}
	if m.HTTPProxy.Enabled != true || m.HTTPProxy.MaxBodyMB != 4 || m.HTTPProxy.MaxConcurrency != 4 {
		t.Fatalf("http_proxy 声明异常: %+v", m.HTTPProxy)
	}
	if m.Resources.MaxMemoryMB != 128 {
		t.Fatalf("resources 异常: %+v", m.Resources)
	}
	if !strings.Contains(m.Description, "PTDepilerMp") && !strings.Contains(m.Description, "保号") {
		t.Fatalf("description 应说明来源/功能: %q", m.Description)
	}
	// 通过插件 Manifest() 读取时也必须是同一份清单。
	p := NewPlugin()
	if got := p.Manifest(); !reflect.DeepEqual(got, *m) {
		t.Fatalf("Plugin.Manifest() 与 manifest.yaml 不一致")
	}
}

func TestRequiredAssetsExist(t *testing.T) {
	for _, path := range []string{"manifest.yaml", "icon.png", "ui/index.html", "ui/dashboard.html"} {
		info, err := os.Stat(path)
		if err != nil || info.IsDir() || info.Size() == 0 {
			t.Fatalf("缺少必要资产 %s: %v", path, err)
		}
	}
}
