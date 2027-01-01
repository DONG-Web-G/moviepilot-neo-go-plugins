package main

import (
	"os"
	"strings"
	"testing"
)

func readUIText(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

func TestIndexHTMLStaticContract(t *testing.T) {
	text := readUIText(t, "ui/index.html")
	// 页签：默认数据页（Neo 容器适配），配置页为第二页签。
	if strings.Contains(text, "\r\n") {
		t.Fatal("ui/index.html 必须是 LF 换行")
	}
	if !strings.Contains(text, `id="tab-data"`) || !strings.Contains(text, `class="fc-tab is-active" id="tab-data"`) {
		t.Fatal("数据页应为默认激活页签")
	}
	if !strings.Contains(text, `id="view-config" class="fc-view" hidden`) {
		t.Fatal("配置视图初始应隐藏（默认数据页）")
	}
	// 必须的 Vuetify 语义组件渲染器（对应上游 get_form / get_page）。
	for _, marker := range []string{
		"case 'VForm'", "case 'VRow'", "case 'VCol'", "case 'VCard'", "case 'VCardText'",
		"case 'VAlert'", "case 'VSwitch'", "case 'VCronField'", "case 'VSelect'",
		"case 'VExpansionPanels'", "case 'VExpansionPanelTitle'", "case 'VExpansionPanelText'",
		"case 'VTable'", "case 'VList'", "case 'VListItem'", "case 'VMenu'", "case 'VBtn'",
		"case 'VChip'", "case 'iframe'",
	} {
		if !strings.Contains(text, marker) {
			t.Fatalf("index.html 缺少渲染器 %q", marker)
		}
	}
	// Bridge v2/v1、nonce、MessagePort、unload、ready→resize 顺序。
	for _, marker := range []string{
		"mp_bridge_nonce", "mp-plugin-bridge", "MessagePort", "version: bridgeProtocolVersion",
		"type: 'unload'", "pagehide", "type: 'ready'", "readySent", "type: 'resize'",
		"if (bridgeNonce) msg.nonce = bridgeNonce",
	} {
		if !strings.Contains(text, marker) {
			t.Fatalf("index.html 缺少 Bridge 契约标记 %q", marker)
		}
	}
	// 外链降级：社区沙箱无 allow-popups；不得使用 alert/confirm，也不得访问父 DOM/localStorage。
	for _, forbidden := range []string{
		"window.alert(", "alert(", "window.confirm(", "confirm(", "localStorage", "sessionStorage",
		"parent.document", "document.cookie",
	} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("index.html 不应出现 %q", forbidden)
		}
	}
	if strings.Contains(text, "<script src=") || strings.Contains(text, "<link rel=\"stylesheet\"") || strings.Contains(text, "fonts.googleapis") {
		t.Fatal("index.html 不应引入外链脚本/样式/字体")
	}
	// 批量打开 iframe 的主题同步与父窗口消息降级。
	for _, marker := range []string{"ptd-theme", "ptd-open-urls", "showURLModal", "url-modal"} {
		if !strings.Contains(text, marker) {
			t.Fatalf("index.html 缺少批量打开降级标记 %q", marker)
		}
	}
	// 关键容器标记；配置表单字段文案由后端 get_form 树提供，单独在 form_test 断言。
	for _, marker := range []string{"数据", "配置"} {
		if !strings.Contains(text, marker) {
			t.Fatalf("index.html 缺少文案 %q", marker)
		}
	}
	// 内联 MDI 图标（check/circle/chevron/close/save）必须存在，不得依赖外链图标字体。
	for _, icon := range []string{"mdi-check-circle-outline", "mdi-circle-outline", "mdi-chevron-down", "mdi-close", "mdi-content-save"} {
		if !strings.Contains(text, `"`+icon+`"`) {
			t.Fatalf("index.html 缺少内联 MDI 图标 %q", icon)
		}
	}
}

func TestDashboardHTMLStaticContract(t *testing.T) {
	text := readUIText(t, "ui/dashboard.html")
	if strings.Contains(text, "\r\n") {
		t.Fatal("ui/dashboard.html 必须是 LF 换行")
	}
	// 8 列 1250px 网格、4 个过滤卡、行内展开、当前数据与等级详情。
	for _, marker := range []string{
		"grid-template-columns: 5fr 6fr 10fr 10fr 16fr 16fr 20fr 12fr",
		"min-inline-size: 1250px",
		"ptd-filter-cards", "全部", "已保号", "未保号", "无法判断",
		"ptd-row-toggle", "ptd-rule-detail", "ptd-current-metric", "ptd-rule-success",
		"ptd-dashboard-error",
		// 站点链接保留上游 target=_blank 原意；沙箱禁止弹窗时降级为可复制 URL 弹层。
		"ptd-url-modal", "ptd-url-modal-input", "openSiteURL", "target = '_blank'",
	} {
		if !strings.Contains(text, marker) {
			t.Fatalf("dashboard.html 缺少布局标记 %q", marker)
		}
	}
	// 无父 DOM 访问（社区沙箱）；主题走 Bridge token；仅用宿主提供的数据。
	for _, forbidden := range []string{"parent.document", "frameElement", "window.alert(", "alert(", "window.confirm(", "localStorage", "sessionStorage"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("dashboard.html 不应出现 %q", forbidden)
		}
	}
	for _, marker := range []string{
		"mp_bridge_nonce", "mp-plugin-bridge", "MessagePort", "type: 'ready'", "type: 'resize'",
		"if (!readySent) return;", "getTheme", "api('dashboard'",
	} {
		if !strings.Contains(text, marker) {
			t.Fatalf("dashboard.html 缺少 Bridge 标记 %q", marker)
		}
	}
	// 上游仪表盘高度 clamp(420,72vh,760) 的容器适配：报道高度钳制 420~760，内部滚动。
	if !strings.Contains(text, "if (h < 420) h = 420;") || !strings.Contains(text, "if (h > 760) h = 760;") {
		t.Fatal("dashboard.html 高度钳制应模拟上游 420~760")
	}
	if !strings.Contains(text, "min 420 / max 760") && !strings.Contains(text, "420~760") {
		// 注释说明可接受；若文案改动不影响功能。
		t.Log("dashboard height clamp comment not found (non-fatal)")
	}
}

// TestMobileDataViewAndThemeTokenContract 固化移动端紧凑自然滚动布局与宿主颜色令牌映射（含 rgb()/color-mix() 解析）。
func TestMobileDataViewAndThemeTokenContract(t *testing.T) {
	text := readUIText(t, "ui/index.html")
	for _, marker := range []string{
		"@media (max-width: 768px)",
		"var dataView = app.classList.contains('is-data-view') && !(window.matchMedia",
		"['--v-theme-background', '--bg-canvas']",
		"['--v-theme-primary', '--accent-primary']",
		"color-mix()/oklch()/命名色等通过隐藏探针解析",
	} {
		if !strings.Contains(text, marker) {
			t.Fatalf("index.html 缺少移动端/主题契约标记 %q", marker)
		}
	}
	dash := readUIText(t, "ui/dashboard.html")
	for _, marker := range []string{"['--v-theme-surface-variant', '--bg-elevated']", "color-mix()/oklch()/命名色等通过隐藏探针解析"} {
		if !strings.Contains(dash, marker) {
			t.Fatalf("dashboard.html 缺少主题契约标记 %q", marker)
		}
	}
}
