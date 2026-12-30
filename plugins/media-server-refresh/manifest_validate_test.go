package main

import (
	"slices"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestManifestValidateAndPermissions(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("LoadManifestFile(manifest.yaml) 校验失败: %v", err)
	}
	if m == nil || m.ID != pluginID {
		t.Fatalf("manifest id 异常: %+v", m)
	}
	if m.Version != pluginVersion {
		t.Fatalf("manifest version 与代码常量不一致: yaml=%s go=%s", m.Version, pluginVersion)
	}
	for _, perm := range []string{
		pluginsdk.PermConfigRead, pluginsdk.PermConfigWrite,
		pluginsdk.PermMediaServerRead, pluginsdk.PermMediaServerWrite, pluginsdk.PermUIESM,
	} {
		if !slices.Contains(m.Permissions, perm) {
			t.Fatalf("manifest 缺少必要权限 %q (permissions=%v)", perm, m.Permissions)
		}
	}
}
