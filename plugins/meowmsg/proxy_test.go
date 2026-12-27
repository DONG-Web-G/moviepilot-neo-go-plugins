package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestMeoWProxyStateAndConfig(t *testing.T) {
	now, _ := fixedClock(t)
	p, _ := newReadyPlugin(t, nil, now)

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/state", nil)
	p.ServeProxyHTTP(rr, req)
	if rr.Code != http.StatusOK || (!strings.Contains(rr.Body.String(), "panel_id") && !strings.Contains(rr.Body.String(), "MeowMsg")) {
		t.Fatalf("state response invalid: code=%d body=%s", rr.Code, rr.Body.String())
	}
	var env map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	data, _ := env["data"].(map[string]any)
	if data == nil {
		t.Fatalf("missing state data: %v", env)
	}
	if _, ok := data["fields"]; !ok {
		t.Fatal("state must include fields")
	}
	fields, _ := data["fields"].([]any)
	if len(fields) != 20 {
		t.Fatalf("state fields len = %d, want 20", len(fields))
	}
	var gotKeys []string
	for _, rawField := range fields {
		field, _ := rawField.(map[string]any)
		if key, _ := field["key"].(string); key != "" {
			gotKeys = append(gotKeys, key)
			if key == "use_proxy" {
				t.Fatal("removed system proxy field must not be exposed")
			}
		}
	}
	wantKeys := []string{"enabled", "include_directed", "test_on_save", "server", "nickname", "msgtypes", "render_mode", "layout_mode", "image_priority", "card_width", "rich_width", "body_font_size", "html_height", "icon_url", "agent_enabled", "auto_notify", "reply_category", "session_id", "api_key", "manage_server"}
	if strings.Join(gotKeys, ",") != strings.Join(wantKeys, ",") {
		t.Fatalf("state field order = %v, want %v", gotKeys, wantKeys)
	}
	// save config through proxy
	body := map[string]any{"enabled": true, "server": "https://api.chuckfang.com", "nickname": "tester", "render_mode": "rich", "image_priority": "image", "agent_enabled": true, "auto_notify": true, "reply_category": "CC通知", "session_id": "meow-agent", "manage_server": "https://api.chuckfang.com:12500"}
	raw, _ := json.Marshal(body)
	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/config", strings.NewReader(string(raw)))
	p.ServeProxyHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("config proxy failed: %d %s", rr.Code, rr.Body.String())
	}
	if p.config().ImagePriority != "image" || !p.config().AgentEnabled || p.config().ReplyCategory != "CC通知" {
		t.Fatalf("config not updated via proxy: %+v", p.config())
	}
	_ = context.Background
}

func TestMeoWUIFrontendMatchesScreenshotLayout(t *testing.T) {
	raw, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	for _, want := range []string{
		"MeoW消息通知（自用）· 配置", "启用插件", "同时转发定向通知", "保存后发送图文测试", "MeoW 服务器地址", "MeoW 昵称",
		"接收的通知类型", "消息排版模式", "海报图文布局", "多图优先展示", "详情正文字号（px）", "卡片宽度校准（vp）",
		"富文本宽度（%）", "HTML 固定高度（px）", "通知图标 URL（可选）", "启用手机可回复", "CC 通知也走可回复",
		"可回复消息分类", "默认 AI 会话 ID", "MeoW Agent API Key", "MeoW 管理服务地址", "if (h > 4096) h = 4096;", "themeApplied",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("MeoW ui/index.html missing %q", want)
		}
	}
	for _, forbidden := range []string{"历史记录", "运行日志", "手动发送", "概览"} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("MeoW ui must follow screenshot config-only layout, unexpected section %q", forbidden)
		}
	}
}
