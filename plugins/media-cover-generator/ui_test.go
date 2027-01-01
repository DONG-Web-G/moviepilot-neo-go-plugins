package main

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func readUIText(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("ui", name))
	if err != nil {
		t.Fatalf("read ui/%s: %v", name, err)
	}
	return string(raw)
}

func TestUIOfficialBridgeAndEntry(t *testing.T) {
	bridge, err := os.ReadFile(filepath.Join("ui", "bridge.js"))
	if err != nil {
		t.Fatalf("bridge.js missing: %v", err)
	}
	hostBridge, err := os.ReadFile(filepath.Join("..", "..", "..", "moviepilot-neo-go", "internal", "api", "plugin_bridge.js"))
	if err != nil {
		t.Fatalf("read host plugin_bridge.js: %v", err)
	}
	hostNorm := strings.ReplaceAll(string(hostBridge), "\r\n", "\n")
	if string(bridge) != hostNorm {
		t.Errorf("ui/bridge.js 与最新宿主 plugin_bridge.js（LF 归一化）不一致: sha256=%x", sha256.Sum256(bridge))
	}
	bridgeText := string(bridge)
	for _, want := range []string{"mp-plugin-bridge", "mp_bridge_nonce", "MessageChannel", "VERSION_V2", "pickDirectory"} {
		if !strings.Contains(bridgeText, want) {
			t.Errorf("bridge.js missing %q", want)
		}
	}
	html := readUIText(t, "index.html")
	app := readUIText(t, "app.js")
	bi := strings.Index(html, `src="./bridge.js"`)
	ai := strings.Index(html, `src="./app.js"`)
	if bi < 0 || ai < 0 || bi > ai {
		t.Errorf("index.html should load ./bridge.js before ./app.js (bridge=%d app=%d)", bi, ai)
	}
	if !strings.Contains(html, `href="./style.css"`) {
		t.Errorf("index.html missing relative style.css")
	}
	if !strings.Contains(app, "window.mpPluginBridge") {
		t.Errorf("app.js should use official window.mpPluginBridge")
	}
	for _, forbidden := range []string{"localStorage", "sessionStorage", "window.alert", "window.confirm", "window.open"} {
		if strings.Contains(app, forbidden) || strings.Contains(html, forbidden) {
			t.Errorf("UI must not use %s", forbidden)
		}
	}
	for name, text := range map[string]string{"index.html": html, "app.js": app} {
		if strings.Contains(text, "http://") || strings.Contains(text, "https://") {
			t.Errorf("%s contains external URL", name)
		}
		if strings.Contains(text, `<script src="//`) || strings.Contains(text, `<script src="http`) {
			t.Errorf("%s loads external script", name)
		}
	}
}

func TestUIModelCoverageAndAssets(t *testing.T) {
	html := readUIText(t, "index.html")
	app := readUIText(t, "app.js")
	defaultsMatch := regexp.MustCompile(`(?s)var DEFAULTS = \{(.*?)\n  \};`).FindStringSubmatch(app)
	if len(defaultsMatch) != 2 {
		t.Fatalf("DEFAULTS not found in app.js")
	}
	defaultKeys := regexp.MustCompile(`(?m)^    ([a-z_]+):`).FindAllStringSubmatch(defaultsMatch[1], -1)
	models := map[string]bool{}
	for _, m := range regexp.MustCompile(`data-model="([^"]+)"`).FindAllStringSubmatch(html, -1) {
		models[m[1]] = true
	}
	if len(defaultKeys) < 35 {
		t.Fatalf("unexpected DEFAULTS count: %d", len(defaultKeys))
	}
	for _, m := range defaultKeys {
		if !models[m[1]] {
			t.Errorf("config field %q missing data-model in index.html", m[1])
		}
	}
	if len(models) != len(defaultKeys) {
		t.Errorf("data-model count %d != DEFAULTS count %d", len(models), len(defaultKeys))
	}
	// 缩略图引用均存在。
	thumbRefs := map[string]bool{}
	for _, text := range []string{html, app} {
		for _, m := range regexp.MustCompile(`assets/thumbs/([A-Za-z0-9_.-]+)`).FindAllStringSubmatch(text, -1) {
			thumbRefs[m[1]] = true
		}
	}
	if len(thumbRefs) == 0 {
		t.Errorf("no thumbnail references found")
	}
	for name := range thumbRefs {
		if _, err := os.Stat(filepath.Join("ui", "assets", "thumbs", name)); err != nil {
			t.Errorf("referenced thumbnail missing: %s", name)
		}
	}
	// 静态/动态样例与动态样例文件齐全。
	for _, name := range []string{
		"sample-single.jpg", "sample-poster.jpg", "sample-diagonal.jpg", "sample-echo.jpg",
		"sample-wedge.jpg", "sample-duo.jpg", "sample-stack.jpg", "sample-editorial.jpg",
		"sample-panorama.jpg", "sample-cinema.jpg", "variant-grid.jpg", "variant-focus.jpg",
		"variant-split.jpg", "variant-triptych.jpg", "sample-animated.webp", "sample-animated-diagonal.webp",
	} {
		if _, err := os.Stat(filepath.Join("ui", "assets", "samples", name)); err != nil {
			t.Errorf("sample asset missing: %s", name)
		}
	}
}

func TestUILabelsAndAPIEndpoints(t *testing.T) {
	html := readUIText(t, "index.html")
	app := readUIText(t, "app.js")
	combined := html + "\n" + app
	for _, want := range []string{
		"配置", "数据统计", "运行设置", "封面样式", "动态封面", "缓存与历史",
		"启用定时生成", "执行周期", "触发事件", "触发后延迟执行（秒）", "预览模式（不上传）",
		"单次处理媒体库上限", "媒体服务器", "更新媒体库", "封面类型", "样式", "多图布局",
		"静态", "动态", "焦点单图", "多图拼贴", "海报长廊", "动态轮播", "动态斜向海报墙", "动态斜切轮播",
		"斜向画廊", "扇形叠影", "斜切大图", "留白双海报", "扇形叠卡", "杂志拼版", "胶片横窗", "极简巨幕",
		"预览当前设置", "保存", "取消/重置", "立即生成", "媒体库视觉封面 · 数据统计",
		"已生成", "已上传", "仅预览", "生成失败", "历史封面", "批量清理", "重新应用封面", "删除历史封面",
		"暂无历史封面。开启“保留最近生成封面”后，新成品会保存在这里。",
		"仅删除本地历史文件和对应记录，不影响媒体服务器当前封面。此操作不可撤销。",
		"将替换该历史封面所属媒体库的当前封面。",
		"不选择时关闭事件触发。整理完成按逐条入库事件聚合；刮削完成按受影响媒体定位媒体库；同步完成在 Neo 中无宿主事件，不会触发。",
	} {
		if !strings.Contains(combined, want) {
			t.Errorf("UI missing expected text: %q", want)
		}
	}
	for _, endpoint := range []string{
		"/config", "/targets?servers=", "/sample?style=",
		"/preview", "/preview_status?id=", "/preview_image?id=", "/generate",
		"/history", "/history_image?id=", "/history_delete", "/history_apply",
	} {
		if !strings.Contains(app, endpoint) {
			t.Errorf("app.js missing endpoint %q", endpoint)
		}
	}
	for _, forbidden := range []string{"fetch('/api", "fetch(\"/api", "bridge.fetch('/api", "bridgeFetch('/api"} {
		if strings.Contains(app, forbidden) {
			t.Errorf("app.js must use proxy-root paths, found %q", forbidden)
		}
	}
	if !strings.Contains(html, `aria-describedby="hint-trigger_event"`) || !strings.Contains(html, `id="hint-trigger_event"`) {
		t.Errorf("index.html should expose the trigger_event hint for Neo event capabilities")
	}
	// 静态样式生成结果可能是内部渲染名，历史页必须能映射为中文标签。
	for _, internal := range []string{"spotlight", "mosaic", "mosaic_focus", "split", "triptych", "filmstrip"} {
		if !regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(internal) + `:`).MatchString(app) {
			t.Errorf("HISTORY_STYLE_LABELS missing internal style mapping for %q", internal)
		}
	}
}

func TestUIFilesAndNoExternalResources(t *testing.T) {
	for _, name := range []string{"index.html", "app.js", "style.css", "bridge.js"} {
		if _, err := os.Stat(filepath.Join("ui", name)); err != nil {
			t.Errorf("ui/%s missing: %v", name, err)
		}
	}
	html := readUIText(t, "index.html")
	for _, bad := range []string{"<script src=\"http", "<link rel=\"stylesheet\" href=\"http", "@import url(http", "@font-face"} {
		if strings.Contains(html, bad) {
			t.Errorf("index.html contains external/inline font pattern %q", bad)
		}
	}
	css := readUIText(t, "style.css")
	if strings.Contains(css, "@import") || strings.Contains(css, "url(http") {
		t.Errorf("style.css must not import external resources")
	}
}

// TestDataPageStandaloneAndDefaultEntry 固化数据统计作为独立首页：顶部一级页面切换、默认打开数据统计页。
func TestDataPageStandaloneAndDefaultEntry(t *testing.T) {
	html := readUIText(t, "index.html")
	app := readUIText(t, "app.js")
	for _, want := range []string{
		`class="app is-data" id="app"`,
		`id="page-nav"`,
		`class="page-tab is-active" id="tab-page-data"`,
		`id="tab-page-config"`,
		`data-page-tab="data"`,
		`data-page-tab="config"`,
		`id="panel-config" role="tabpanel" aria-labelledby="config-title" hidden`,
		`id="panel-data" role="tabpanel" aria-label="媒体库视觉封面 · 数据统计">`,
		`id="history-refresh-top"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html 缺少数据统计独立首页标记 %q", want)
		}
	}
	for _, want := range []string{"tab: 'data'", "showTab('data', true);", "dom.pageTabs"} {
		if !strings.Contains(app, want) {
			t.Errorf("app.js 缺少数据统计默认页逻辑 %q", want)
		}
	}
	if strings.Contains(html, `id="history-close"`) || strings.Contains(html, `id="data-btn"`) {
		t.Errorf("数据统计独立页不应再保留弹窗式关闭/底部跳转按钮")
	}
}

// TestMobileConfigPageNaturalFlowContract 固化手机配置页（≤760px）自然流、紧凑底部栏与高度上报收敛契约。
func TestMobileConfigPageNaturalFlowContract(t *testing.T) {
	css := readUIText(t, "style.css")
	app := readUIText(t, "app.js")
	for _, want := range []string{
		"html.is-panel-locked body",
		".app.is-config .app-inner {",
		"height: auto;",
		".app.is-config .config-form {",
		"overflow: visible;",
		".app.is-config .config-actions {",
		"position: sticky;",
		".app.is-config .action-feedback { flex: 0 1 auto;",
		".app.is-config .action-buttons .btn { flex: 1 1 0;",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css 缺少手机配置页适配标记 %q", want)
		}
	}
	// 手机配置页底部反馈区不能再以 260px basis 撑高。
	mobileIdx := strings.Index(css, "/* ---------- 手机配置页适配")
	if mobileIdx < 0 {
		t.Fatal("缺少手机配置页 CSS 段落")
	}
	if strings.Contains(css[mobileIdx:], "flex: 1 1 260px") {
		t.Error("手机配置页适配段落内不允许出现 .action-feedback 的 260px flex-basis")
	}
	for _, want := range []string{
		"function isMobileConfigView()",
		"function syncPanelLockClass()",
		"dom.app.classList.toggle('is-config', next === 'config');",
		"bridge.reportHeight(Math.max(360, h));",
		"state.heightSettleTimer",
	} {
		if !strings.Contains(app, want) {
			t.Errorf("app.js 缺少手机配置页高度收敛标记 %q", want)
		}
	}
}
