package main

import (
	"os"
	"strings"
	"testing"
)

// TestUIBridgeResizeWaitsForReady 固化宿主 Bridge v2 握手门禁下的首屏高度修复：
// 宿主在收到 ready 前会拒绝 resize；插件不得在握手前发送 resize，且 ready 后必须立即
// 清空高度去重节流并补发一次真实高度，避免首屏停在宿主默认 420px（仪表盘 compact 220px）。
func TestUIBridgeResizeWaitsForReady(t *testing.T) {
	for _, file := range []string{"ui/index.html", "ui/dashboard.html"} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("读取 %s 失败: %v", file, err)
		}
		s := string(raw)
		if !strings.Contains(s, "if (!readySent) return;") {
			t.Fatalf("%s: 高度上报函数缺少 readySent 握手闸门", file)
		}
		if !strings.Contains(s, "var readySent = false;") {
			t.Fatalf("%s: 缺少 readySent 状态变量", file)
		}
		if strings.Count(s, "readySent = true;") < 2 {
			t.Fatalf("%s: readySent 应在 v2/window 两条握手路径各置位一次，实际 %d", file, strings.Count(s, "readySent = true;"))
		}
		if !strings.Contains(s, "lastSentHeight = 0;") || !strings.Contains(s, "lastSentAt = 0;") {
			t.Fatalf("%s: ready 后未重置高度去重节流状态", file)
		}
		if !strings.Contains(s, "setTimeout(notifyResize, 0);") {
			t.Fatalf("%s: ready 后未立即补发一次高度上报", file)
		}
	}
}
