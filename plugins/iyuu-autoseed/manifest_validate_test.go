package main

import (
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestManifestLoadAndValidate(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("LoadManifestFile(manifest.yaml) 失败: %v", err)
	}
	if m == nil || m.ID != "IYUUAutoSeed" {
		t.Fatalf("manifest ID 不符: %#v", m)
	}
	if m.Version != pluginVersion || m.MinCoreVersion != "1.0.19-0" {
		t.Fatalf("version/min_core_version 不应被修改: version=%q min_core=%q", m.Version, m.MinCoreVersion)
	}
	if !m.HasPermission(pluginsdk.PermNetFetch) {
		t.Fatal("声明接入 NetFetch 后必须包含 net:fetch 权限")
	}
	if !m.HasPermission(pluginsdk.PermSiteFetch) || !m.HasPermission(pluginsdk.PermDownloaderWrite) {
		t.Fatal("缺少既有 site:fetch / downloader:write 权限")
	}
	deadCleanRoute := false
	for _, r := range m.ActionRoutes {
		if r.Prefix == "/dead-clean" {
			deadCleanRoute = true
			if r.MinRole != "admin" {
				t.Fatalf("/dead-clean min_role 应为 admin，实际 %q", r.MinRole)
			}
			if r.TimeoutSeconds != 600 {
				t.Fatalf("/dead-clean timeout_seconds 应为 600，实际 %d", r.TimeoutSeconds)
			}
		}
	}
	if !deadCleanRoute {
		t.Fatal("action_routes 缺少 /dead-clean 声明")
	}
}
