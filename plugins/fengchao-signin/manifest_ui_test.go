package main

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestManifestMatchesBuiltinAndRequirements(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("解析 manifest.yaml 失败: %v", err)
	}
	if m.ID != "FengchaoSignin" || m.StorageNamespace != "FengchaoSignin" {
		t.Errorf("ID/Namespace 异常: %s/%s", m.ID, m.StorageNamespace)
	}
	if m.Name != "蜂巢论坛签到" || m.Version != pluginVersion || m.Binary != "fengchaosignin" {
		t.Errorf("名称/版本/二进制异常: %s/%s/%s", m.Name, m.Version, m.Binary)
	}
	if m.MinCoreVersion != "1.0.19-0" || m.Author != "DONG-Web-G" {
		t.Errorf("min_core_version/author 异常: %s/%s", m.MinCoreVersion, m.Author)
	}
	if m.UI.Mode != pluginsdk.RenderModeHybrid || m.UI.IframeEntry != "ui/index.html" || m.UI.MountProtocol != "iframe" {
		t.Errorf("UI 声明异常: %+v", m.UI)
	}
	if !m.HTTPProxy.Enabled || m.HTTPProxy.MaxBodyMB != 4 || m.HTTPProxy.MaxConcurrency != 4 {
		t.Errorf("http_proxy 声明异常: %+v", m.HTTPProxy)
	}
	if len(m.HTTPProxy.PublicRoutes) != 1 {
		t.Fatalf("public_routes 数量=%d，期望 1", len(m.HTTPProxy.PublicRoutes))
	}
	publicRoute := m.HTTPProxy.PublicRoutes[0]
	if publicRoute.Path != webhookRoutePath || !reflect.DeepEqual(publicRoute.Methods, []string{"POST"}) || publicRoute.MaxBodyBytes != 1048576 {
		t.Errorf("public_route 声明异常: %+v", publicRoute)
	}
	if publicRoute.RateLimit == nil || publicRoute.RateLimit.RequestsPerMinute != 120 || publicRoute.RateLimit.Burst != 60 {
		t.Errorf("public_route.rate_limit 异常: %+v", publicRoute.RateLimit)
	}
	if want := []string{"X-Fengchao-Webhook-Token", "Idempotency-Key"}; !reflect.DeepEqual(publicRoute.AllowedHeaders, want) {
		t.Errorf("public_route.allowed_headers=%v，期望 %v", publicRoute.AllowedHeaders, want)
	}
	if !publicRoute.AllowsMethod("POST") || publicRoute.AllowsMethod("GET") {
		t.Errorf("public_route 方法白名单异常: %+v", publicRoute.Methods)
	}
	if got := m.PublicRouteURLPath(webhookRoutePath); got != "/api/v1/plugin/public/FengchaoSignin/fengchao_webhook" {
		t.Errorf("PublicRouteURLPath=%q", got)
	}
	// 手动动作长超时：宿主默认动作超时 60s；/fengchao_checkin 与 /fengchao_sync 在上游
	// 重试策略下最坏可达 4~6 次论坛请求 x 20s，/fengchao_test 也可能 3 次尝试。
	wantActionRoutes := []pluginsdk.ActionRouteSpec{
		{Prefix: "/fengchao_test", MinRole: "admin", TimeoutSeconds: 120},
		{Prefix: "/fengchao_checkin", MinRole: "admin", TimeoutSeconds: 600},
		{Prefix: "/fengchao_sync", MinRole: "admin", TimeoutSeconds: 600},
	}
	if !reflect.DeepEqual(m.ActionRoutes, wantActionRoutes) {
		t.Errorf("action_routes=%+v，期望 %+v", m.ActionRoutes, wantActionRoutes)
	}
	for _, rt := range m.ActionRoutes {
		if _, err := pluginsdk.ValidateActionRoutePrefix(rt.Prefix); err != nil {
			t.Errorf("action_route 前缀非法: %+v: %v", rt, err)
		}
		if rt.TimeoutSeconds < 1 || rt.TimeoutSeconds > pluginsdk.MaxActionRouteTimeoutSeconds {
			t.Errorf("action_route 超时超出 1..%d: %+v", pluginsdk.MaxActionRouteTimeoutSeconds, rt)
		}
		if rt.MinRole != "admin" {
			t.Errorf("action_route 不应放宽 min_role: %+v", rt)
		}
	}
	wantPerms := []string{"kv:read", "kv:write", "config:read", "config:write", "notify:send", "net:fetch", "site:userdata:read", "public:route", "ui:esm"}
	if !reflect.DeepEqual(m.Permissions, wantPerms) {
		t.Errorf("permissions=%v，期望 %v", m.Permissions, wantPerms)
	}
	if len(m.CronJobs) != 2 {
		t.Fatalf("cron_jobs 数量=%d", len(m.CronJobs))
	}
	if m.CronJobs[0].ID != jobSigninCron || m.CronJobs[0].Expr != defaultCron || m.CronJobs[0].Action != "/"+jobSigninCron {
		t.Errorf("签到 cron 异常: %+v", m.CronJobs[0])
	}
	if m.CronJobs[1].ID != jobInfoCron || m.CronJobs[1].Expr != defaultTimedUpdateCron || m.CronJobs[1].Action != "/"+jobInfoCron {
		t.Errorf("PT 同步 cron 异常: %+v", m.CronJobs[1])
	}
	if len(m.SidebarNav) != 0 || len(m.Events) != 0 || len(m.Hooks) != 0 {
		t.Errorf("上游无侧栏/事件/Hook 声明，不应额外添加: nav=%v events=%v hooks=%v", m.SidebarNav, m.Events, m.Hooks)
	}
	if m.Icon != "icon.png" || m.Order != 24 || m.AuthLevel != 2 {
		t.Errorf("icon/order/auth_level 异常: %s/%d/%d", m.Icon, m.Order, m.AuthLevel)
	}
	builtin := builtinManifest()
	if err := builtin.Validate(); err != nil {
		t.Errorf("内置清单未通过 SDK 校验: %v", err)
	}
	if !reflect.DeepEqual(*m, builtin) {
		t.Errorf("manifest.yaml 与内置清单不一致\nfile: %+v\nbuiltin: %+v", *m, builtin)
	}
	for _, f := range []string{"manifest.yaml", "ui/index.html", "ui/logo.png", "icon.png"} {
		info, err := os.Stat(f)
		if err != nil || info.IsDir() || info.Size() == 0 {
			t.Errorf("缺少交付文件 %s: %v", f, err)
		}
	}
}

func TestUIStaticContract(t *testing.T) {
	raw, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("读取 ui/index.html 失败: %v", err)
	}
	html := string(raw)

	// 两个页签承载上游两个独立弹窗：数据页排在前面且为默认页签，配置页为第二个页签。
	for _, want := range []string{
		`id="tab-config"`, `id="tab-data"`, `data-tab="config"`, `data-tab="data"`,
		`class="fc-tab is-active" id="tab-data"`, `id="view-config"`, `id="view-data" class="fc-view" hidden`,
		`id="view-config" class="fc-view" hidden`, ">配置</button>", ">数据</button>",
		`var activeTab = 'data';`, `setTab('data', false);`,
		"查看数据", "保存", "配置已保存并生效",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("UI 缺少标记 %q", want)
		}
	}
	dataIdx := strings.Index(html, `id="tab-data"`)
	configIdx := strings.Index(html, `id="tab-config"`)
	if dataIdx < 0 || configIdx < 0 || dataIdx > configIdx {
		t.Errorf("页签顺序应为数据在前、配置在后: dataIdx=%d configIdx=%d", dataIdx, configIdx)
	}
	if strings.Contains(html, `class="fc-tab is-active" id="tab-config"`) {
		t.Error("默认激活页签应为数据页而非配置页")
	}

	// Bridge v2/v1 自动协商、主题 token、resize、pagehide unload。
	for _, want := range []string{
		"mp_bridge_nonce", "MessageChannel", "pendingTransferPort", "portHandshakeSent",
		"isV2Bridge", "bridgeProtocolVersion", "channel: 'mp-plugin-bridge'", "type: 'ready'",
		"type: 'request'", "type: 'resize'", "type: 'unload'", "d.type === 'theme'", "d.type === 'refresh'",
		"getTheme", "applyTheme", "tokens", "--v-theme-", "--mp-panel-available-height",
		"window.parent.postMessage(ready, '*', [pendingTransferPort])", "window.parent.postMessage(outbound, '*')",
		"window.addEventListener('pagehide'", "window.addEventListener('message'",
		"e.source !== window.parent", "hostAvailableHeight", "contentHeight", "notifyResize",
		"ResizeObserver", "scheduleResize", "window.addEventListener('resize'",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("UI 缺少 Bridge/主题/尺寸标记 %q", want)
		}
	}

	// sandbox 禁止的 API 与持久化一律不得出现。
	for _, forbidden := range []string{
		"window.confirm", "window.alert", "localStorage", "sessionStorage",
		"document.cookie", "<script src", "<link ", "@import", "url(http", "javascript:",
	} {
		if strings.Contains(html, forbidden) {
			t.Errorf("UI 不应包含 %q", forbidden)
		}
	}
	if strings.Contains(html, "window.open") && strings.Contains(html, "ev.preventDefault") {
		// 外部论坛链接在 sandbox 中会被拦截，源码里主动尝试打开并降级提示。
		if !strings.Contains(html, "当前宿主沙箱不允许打开新窗口") {
			t.Error("外部链接被 sandbox 拦截时应给出明确提示")
		}
	} else {
		t.Error("缺少面向 sandbox 的外部链接降级处理")
	}

	// 无外链资源：除 SVG 命名空间与 URL 协议判断外不得出现 http(s) 地址。
	remainder := html
	for _, allowed := range []string{
		"'http://www.w3.org/2000/svg'", "indexOf('http://')", "indexOf('https://')",
	} {
		remainder = strings.ReplaceAll(remainder, allowed, "")
	}
	if strings.Contains(remainder, "http://") || strings.Contains(remainder, "https://") {
		t.Error("index.html 存在未允许的外链地址")
	}
	if strings.Contains(html, `<a href="http`) || strings.Contains(html, `src="http`) {
		t.Error("index.html 不应包含外链脚本/样式/图片")
	}

	// 语义渲染器必须覆盖上游组件树中出现的全部组件。
	for _, comp := range []string{
		"case 'VForm'", "case 'VCard'", "case 'VCardText'", "case 'VCardTitle'", "case 'VDivider'",
		"case 'VRow'", "case 'VCol'", "case 'VSpacer'", "case 'VIcon'", "case 'VImg'",
		"case 'VAvatar'", "case 'VChip'", "case 'VBtn'", "case 'VAlert'", "case 'VTextField'",
		"case 'VSwitch'", "case 'VExpansionPanels'", "case 'VTable'", "case 'thead'", "case 'tbody'",
		"case 'tr'", "case 'td'", "case 'th'", "case 'span'",
	} {
		if !strings.Contains(html, comp) {
			t.Errorf("渲染器缺少组件支持 %q", comp)
		}
	}

	// MDI 图标全部内联，覆盖上游 get_form/get_page 用到的图标。
	iconStart := strings.Index(html, "var MDI_ICONS = ")
	if iconStart < 0 {
		t.Fatal("未找到内联 MDI_ICONS")
	}
	iconEnd := strings.Index(html[iconStart:], "};\n")
	if iconEnd < 0 {
		t.Fatal("MDI_ICONS 未闭合")
	}
	iconJSON := html[iconStart+len("var MDI_ICONS = ") : iconStart+iconEnd+1]
	var icons map[string]string
	if err := json.Unmarshal([]byte(iconJSON), &icons); err != nil {
		t.Fatalf("MDI_ICONS 非法 JSON: %v", err)
	}
	requiredIcons := []string{
		"mdi-account", "mdi-account-heart-outline", "mdi-bell-outline", "mdi-calendar-account",
		"mdi-calendar-check-outline", "mdi-calendar-month-outline", "mdi-chart-box-outline",
		"mdi-clock-outline", "mdi-coins", "mdi-crown", "mdi-database-outline", "mdi-download",
		"mdi-file-document-outline", "mdi-hexagon-multiple-outline", "mdi-history", "mdi-identifier",
		"mdi-information-outline", "mdi-ip-network-outline", "mdi-key-variant", "mdi-medal-outline",
		"mdi-message-reply-outline", "mdi-open-in-new", "mdi-radar", "mdi-seed-outline",
		"mdi-shield-key-outline", "mdi-star-outline", "mdi-swap-vertical-bold", "mdi-sync",
		"mdi-thumb-up-outline", "mdi-toggle-switch-outline", "mdi-tune-variant", "mdi-upload", "mdi-web",
		"mdi-content-save", "mdi-database-eye-outline", "mdi-chevron-down", "mdi-close",
	}
	for _, name := range requiredIcons {
		if strings.TrimSpace(icons[name]) == "" {
			t.Errorf("MDI_ICONS 缺少上游图标 %s", name)
		}
	}
	// 上游 mdi-coins 在 @mdi/svg 7.4.47 中不存在，为保证视觉不空白映射到同义“金钱”图标。
	if icons["mdi-coins"] == "" {
		t.Error("mdi-coins 应提供同义图标兜底")
	}

	// 本地 Logo 必须是有效 PNG（避免外链图片依赖）。
	logo, err := os.ReadFile("ui/logo.png")
	if err != nil {
		t.Fatalf("读取 ui/logo.png 失败: %v", err)
	}
	if len(logo) < 8 || string(logo[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Error("ui/logo.png 不是合法 PNG")
	}
	icon, err := os.ReadFile("icon.png")
	if err != nil || len(icon) < 8 || string(icon[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Error("icon.png 不是合法 PNG")
	}
}

func TestFormAndPageUseRequiredUpstreamIcons(t *testing.T) {
	html, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	iconStart := strings.Index(string(html), "var MDI_ICONS = ")
	iconEnd := strings.Index(string(html)[iconStart:], "};\n")
	var icons map[string]string
	if err := json.Unmarshal([]byte(string(html)[iconStart+len("var MDI_ICONS = "):iconStart+iconEnd+1]), &icons); err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	walkNodes(buildFormTree("https://fengchao.chat", formLogoURL), func(node map[string]any) {
		if t, ok := node["text"].(string); ok && strings.HasPrefix(t, "mdi-") {
			used[t] = true
		}
		if props, ok := node["props"].(map[string]any); ok {
			for _, key := range []string{"prepend-icon", "prepend-inner-icon"} {
				if v, ok := props[key].(string); ok && strings.HasPrefix(v, "mdi-") {
					used[v] = true
				}
			}
		}
	})
	used["mdi-content-save"] = true
	used["mdi-database-eye-outline"] = true
	used["mdi-chevron-down"] = true
	used["mdi-close"] = true
	for name := range used {
		if icons[name] == "" {
			t.Errorf("表单/操作栏使用的图标 %s 未内联", name)
		}
	}
}
