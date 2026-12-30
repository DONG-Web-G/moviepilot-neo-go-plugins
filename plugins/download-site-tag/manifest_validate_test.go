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
		pluginsdk.PermKVRead, pluginsdk.PermKVWrite,
		pluginsdk.PermConfigRead, pluginsdk.PermConfigWrite,
		pluginsdk.PermDownloaderRead, pluginsdk.PermDownloaderWrite,
		pluginsdk.PermSiteRead, pluginsdk.PermMetadataRead,
		pluginsdk.PermMediaRecognize, pluginsdk.PermUIESM,
	} {
		if !slices.Contains(m.Permissions, perm) {
			t.Fatalf("manifest 缺少必要权限 %q (permissions=%v)", perm, m.Permissions)
		}
	}
	// 本插件不调用 SiteFetch（站点识别走 tracker 域名 + ListSites），不应申请高危 site:fetch 权限。
	if slices.Contains(m.Permissions, pluginsdk.PermSiteFetch) {
		t.Fatalf("未使用 SiteFetch 时不应申请 site:fetch 权限")
	}
}
