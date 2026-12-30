package main

import (
	"os"
	"strings"
	"testing"
)

// 首屏高度契约：Bridge v2 ready 握手完成前不要上报 resize（宿主会丢弃并保持默认高度），
// ready 成功后重置 lastSentHeight/lastSentAt 并通过 setTimeout(...,0) 立即补发真实高度。
// 插件页与自定义仪表盘 iframe 都必须满足同一顺序（仪表盘初始 compact 高度 220px）。
func TestUIBridgeReadyBeforeResize(t *testing.T) {
	for _, path := range []string{"ui/index.html", "ui/dashboard.html"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		text := string(raw)
		if !strings.Contains(text, "if (!readySent) return;") {
			t.Fatalf("%s: notifyResize 必须在 readySent 前直接 return", path)
		}
		if !strings.Contains(text, "lastSentHeight = 0;") || !strings.Contains(text, "lastSentAt = 0;") {
			t.Fatalf("%s: ready 后必须重置 lastSentHeight/lastSentAt", path)
		}
		if !strings.Contains(text, "setTimeout(notifyResize, 0);") {
			t.Fatalf("%s: ready 后必须 setTimeout(notifyResize, 0) 补发真实高度", path)
		}
		if !strings.Contains(text, "readySent = true;") {
			t.Fatalf("%s: 缺少 readySent=true", path)
		}
		if !strings.Contains(text, "window.parent.postMessage(ready, '*', [pendingTransferPort]);") {
			t.Fatalf("%s: v2 ready 必须通过 MessageChannel 转移 port", path)
		}
		if !strings.Contains(text, "window.parent.postMessage(ready, '*');") {
			t.Fatalf("%s: 必须保留 v1 回退 ready", path)
		}
		if !strings.Contains(text, "mp_bridge_nonce") {
			t.Fatalf("%s: 必须从 URL hash 读取 mp_bridge_nonce", path)
		}
		if !strings.Contains(text, "pagehide") {
			t.Fatalf("%s: 必须处理 pagehide unload", path)
		}
		// ready 的赋值必须早于 setTimeout(notifyResize, 0)，保证首次补发能通过 readySent 门禁。
		readyPos := strings.Index(text, "readySent = true;")
		firstNotifyPos := strings.Index(text, "setTimeout(notifyResize, 0);")
		if readyPos < 0 || firstNotifyPos < 0 || readyPos > firstNotifyPos {
			t.Fatalf("%s: readySent=true 必须先于首次 setTimeout(notifyResize, 0)", path)
		}
	}
}
