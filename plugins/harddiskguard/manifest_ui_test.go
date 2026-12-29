package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// TestHybridIframeAssetMatchesBridgeContract 防止 manifest 声明了 hybrid iframe，
// 但安装包漏带 ui/index.html，或前端退回到无 nonce / 调用未开放动作的状态。
func TestHybridIframeAssetMatchesBridgeContract(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("manifest invalid: %v", err)
	}
	if m.UI.Mode != pluginsdk.RenderModeHybrid || strings.TrimSpace(m.UI.IframeEntry) == "" {
		t.Fatalf("manifest must declare hybrid iframe ui: %+v", m.UI)
	}
	entry := filepath.FromSlash(m.UI.IframeEntry)
	info, err := os.Stat(entry)
	if err != nil || info.IsDir() {
		t.Fatalf("iframe entry %s missing from package: %v", entry, err)
	}
	raw, err := os.ReadFile(entry)
	if err != nil {
		t.Fatalf("read iframe entry: %v", err)
	}
	html := string(raw)
	required := []string{
		"mp_bridge_nonce", "withBridgeNonce", "数据统计", "目录配置", "添加目录", "选择当前目录",
		"移动记录", "立即检查", "cleanup_empty_parents",
		"/state", "/meta", "/config", "/run", "/clear_history", "/browse_dirs",
		"isV2Bridge", "bridgeProtocolVersion", "MessageChannel", "portHandshakeSent", "handlePortMessage",
		"pickDirectory", "configured_roots",
	}
	for _, marker := range required {
		if !strings.Contains(html, marker) {
			t.Errorf("ui/index.html missing required marker %q", marker)
		}
	}
	forbidden := []string{
		"/restore_config", "/scan", "/cleanup_history", "/force_cleanup",
		"window.confirm(", "window.alert(", "localStorage", "sessionStorage",
		"http://", "https://", "<script src", "<link ",
	}
	for _, marker := range forbidden {
		if strings.Contains(html, marker) {
			t.Errorf("ui/index.html must not contain %q", marker)
		}
	}
	for i, line := range strings.Split(html, "\n") {
		if !strings.Contains(line, "postMessage(") || strings.Contains(line, "withBridgeNonce(") {
			continue
		}
		if strings.Contains(line, "postMessage(outbound") || strings.Contains(line, "postMessage(ready") {
			continue
		}
		{
			t.Errorf("ui/index.html:%d postMessage without bridge nonce: %s", i+1, strings.TrimSpace(line))
		}
	}
	if strings.Contains(html, "version: 1") {
		t.Errorf("ui/index.html must negotiate v1/v2 via bridgeProtocolVersion instead of hard-coding v1")
	}
	// 目录配置默认折叠、数据统计为默认页签。
	if !strings.Contains(html, `id="tab-stats" role="tab" aria-selected="true"`) || !strings.Contains(html, `id="dir-body" hidden`) {
		t.Errorf("default collapse/tab state mismatch")
	}
}
