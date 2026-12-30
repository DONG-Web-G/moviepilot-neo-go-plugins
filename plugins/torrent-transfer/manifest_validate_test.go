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
	if m == nil || m.ID != "TorrentTransfer" {
		t.Fatalf("manifest ID 不符: %#v", m)
	}
	if m.Version != pluginVersion || m.MinCoreVersion != "1.0.19-0" {
		t.Fatalf("version/min_core_version 不应被修改: version=%q min_core=%q", m.Version, m.MinCoreVersion)
	}
	if !m.HasPermission(pluginsdk.PermStorageRead) {
		t.Fatal("目录选择器需要声明 storage:read 权限")
	}
	if !m.HasPermission(pluginsdk.PermDownloaderRead) || !m.HasPermission(pluginsdk.PermDownloaderWrite) {
		t.Fatal("缺少下载器桥读写权限")
	}
	foundRun := false
	for _, r := range m.ActionRoutes {
		if r.Prefix == "/run" {
			foundRun = true
			if r.TimeoutSeconds <= 0 || r.TimeoutSeconds > pluginsdk.MaxActionRouteTimeoutSeconds {
				t.Fatalf("/run timeout_seconds 非法: %d", r.TimeoutSeconds)
			}
		}
	}
	if !foundRun {
		t.Fatal("action_routes 缺少 /run 声明")
	}
}
