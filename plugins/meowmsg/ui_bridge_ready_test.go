package main

import (
	"os"
	"strings"
	"testing"
)

// TestUIBridgeResizeWaitsForReady 固化宿主 Bridge v2 握手门禁下的首屏高度修复：
// 宿主在收到 ready 前会拒绝 resize；插件不得在握手前发送 resize，且 ready 后必须立即
// 清空高度去重节流并补发一次真实高度，避免首屏停在宿主默认 420px、约 2-3 秒后才展开。
func TestUIBridgeResizeWaitsForReady(t *testing.T) {
	raw, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("读取 ui/index.html 失败: %v", err)
	}
	s := string(raw)
	if !strings.Contains(s, "if (!readySent) return;") {
		t.Fatal("高度上报函数缺少 readySent 握手闸门：握手完成前发送的 resize 会被宿主拒绝")
	}
	if !strings.Contains(s, "var readySent = false;") && !strings.Contains(s, "var readySent = false,") && !strings.Contains(s, "var readySent = false") {
		t.Fatal("缺少 readySent 状态变量")
	}
	if strings.Count(s, "readySent = true;") != 1 {
		t.Fatalf("readySent 应在统一 v2 握手出口置位一次，实际 %d", strings.Count(s, "readySent = true;"))
	}
	if strings.Contains(s, "isV2Bridge") || !strings.Contains(s, "var bridgeProtocolVersion = 2;") {
		t.Fatal("UI 应固定使用 Bridge v2 直连最新宿主，不得保留 v1 降级分支")
	}
	if !strings.Contains(s, "lastSentHeight = 0;") || !strings.Contains(s, "lastSentAt = 0;") {
		t.Fatal("ready 后未重置高度去重节流状态（lastSentHeight/lastSentAt），首屏 resize 会被 2s 节流吞掉")
	}
	if !strings.Contains(s, "setTimeout(notifyResize, 0);") {
		t.Fatalf("ready 后未立即补发一次高度上报（期望 setTimeout(notifyResize, 0)）")
	}
}
