package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"testing"
)

// TestPluginIconAssetIsValidPNG 固化上游 plugin_icon=refresh2.png 的本地化图标：
// 宿主 resolvePluginIcon() 会读取 manifest.icon 或目录内 icon.png，缺少图标时插件卡片无图。
func TestPluginIconAssetIsValidPNG(t *testing.T) {
	if pluginIcon != "icon.png" {
		t.Fatalf("pluginIcon=%q，应为 icon.png", pluginIcon)
	}
	raw, err := os.ReadFile(pluginIcon)
	if err != nil {
		t.Fatalf("读取 %s 失败: %v", pluginIcon, err)
	}
	if len(raw) < 24 || !bytes.Equal(raw[:8], []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}) {
		t.Fatalf("%s 不是有效 PNG（size=%d）", pluginIcon, len(raw))
	}
	width := binary.BigEndian.Uint32(raw[16:20])
	height := binary.BigEndian.Uint32(raw[20:24])
	if width == 0 || height == 0 {
		t.Fatalf("%s 尺寸无效: %dx%d", pluginIcon, width, height)
	}
	if width != height {
		t.Fatalf("%s 应为方形图标，实际 %dx%d", pluginIcon, width, height)
	}
}
