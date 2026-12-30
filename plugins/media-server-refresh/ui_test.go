package main

import (
	"os"
	"strings"
	"testing"
)

// TestUIStaticContractForUpstreamForm 固化上游 get_form() 的组件树与布局：
// VForm > VRow > VCol(md=6) > VSwitch(enabled, 启用插件)
//
//	> VRow > VCol(cols=12) > VTextField(delay, 延迟时间（秒）, placeholder=0)
func TestUIStaticContractForUpstreamForm(t *testing.T) {
	raw, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("读取 ui/index.html 失败: %v", err)
	}
	html := string(raw)
	required := []string{
		`id="plugin-form"`,
		`class="v-form"`,
		`class="v-col col-12 col-md-6"`,
		`id="f_enabled"`,
		`class="v-switch"`,
		`启用插件`,
		`class="v-col col-12"`,
		`id="f_delay"`,
		`data-model="delay"`,
		`placeholder="0"`,
		`延迟时间（秒）`,
		`id="btn-save"`,
		`id="btn-cancel"`,
		`>保存</button>`,
		`>取消</button>`,
	}
	for _, want := range required {
		if !strings.Contains(html, want) {
			t.Errorf("UI 缺少上游布局标记: %q", want)
		}
	}
	// 字段顺序必须与上游 1.3.3 一致：enabled → mediaservers → delay。
	iEnabled := strings.Index(html, `id="f_enabled"`)
	iServers := strings.Index(html, `id="f_mediaservers"`)
	iDelay := strings.Index(html, `id="f_delay"`)
	if iEnabled < 0 || iServers < 0 || iDelay < 0 || !(iEnabled < iServers && iServers < iDelay) {
		t.Error("字段顺序应与上游一致：enabled 在 mediaservers 之前，mediaservers 在 delay 之前")
	}
	for _, marker := range []string{`data-model="mediaservers"`, `媒体服务器`, `renderServerList`, `selectedServers`, `'/mediaservers'`} {
		if !strings.Contains(html, marker) {
			t.Errorf("mediaservers UI 缺少标记 %q", marker)
		}
	}
	// Vuetify md=6 断点：enabled 开关在 md 及以上占半行，delay 占整行。
	if !strings.Contains(html, "@media (min-width:960px)") || !strings.Contains(html, ".col-md-6") {
		t.Error("缺少 Vuetify md 断点布局")
	}
	if strings.Contains(html, "window.confirm") || strings.Contains(html, "window.alert") || strings.Contains(html, "window.prompt") {
		t.Error("iframe sandbox 下不应使用 confirm/alert/prompt")
	}
	if strings.Contains(html, "localStorage") || strings.Contains(html, "sessionStorage") {
		t.Error("沙箱 iframe 不应使用 localStorage/sessionStorage")
	}
	for _, bad := range []string{`src="http`, `href="http`, `@import`, "<script src="} {
		if strings.Contains(html, bad) {
			t.Errorf("社区插件 iframe 不应引入外链资源: %q", bad)
		}
	}
	if !strings.Contains(html, "mp_bridge_nonce") || !strings.Contains(html, "mp-plugin-bridge") {
		t.Error("缺少 Bridge v2 nonce 握手实现")
	}
	for _, want := range []string{"/state", "/config", `'getTheme'`, `type: 'ready'`, `type: 'resize'`, `type: 'unload'`} {
		if !strings.Contains(html, want) {
			t.Errorf("UI 缺少桥接/接口标记: %q", want)
		}
	}
}
