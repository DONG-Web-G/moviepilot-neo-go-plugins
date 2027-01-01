package main

import (
	"os"
	"strings"
	"testing"
)

// assertCardIconAssets 校验上游 plugin_icon 卡片图标已随 ui/ 打包且为有效 PNG。
func assertCardIconAssets(t *testing.T) {
	t.Helper()
	for _, name := range []string{"upload.png", "download.png", "seed.png", "database.png"} {
		path := "ui/plugin_icon/" + name
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("缺少卡片图标 %s: %v", path, err)
			continue
		}
		if len(raw) < 8 || string(raw[:8]) != "\x89PNG\r\n\x1a\n" {
			t.Errorf("%s 不是有效 PNG（%d 字节）", path, len(raw))
			continue
		}
		// 至少校验 IHDR 与 IEND：截断的 PNG（如上游 .t 缓存中损坏的 seed.png）仅签名有效。
		if len(raw) < 32 || string(raw[12:16]) != "IHDR" || string(raw[len(raw)-8:len(raw)-4]) != "IEND" {
			t.Errorf("%s 不是完整 PNG（IHDR/IEND 缺失，%d 字节）", path, len(raw))
		}
	}
}

func readUIFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s 失败: %v", path, err)
	}
	return string(raw)
}

func assertNoExternalOrUnsafe(t *testing.T, name, s string) {
	t.Helper()
	for _, bad := range []string{
		"<script src", "<link ", "window.confirm", "window.alert", "localStorage", "sessionStorage",
		"document.cookie", "eval(",
	} {
		if strings.Contains(s, bad) {
			t.Errorf("%s 不应包含 %q", name, bad)
		}
	}
	// 仅允许 SVG 命名空间常量；其余不得出现外链 URL。
	cleaned := strings.ReplaceAll(s, "http://www.w3.org/2000/svg", "")
	if strings.Contains(cleaned, "http://") || strings.Contains(cleaned, "https://") {
		t.Errorf("%s 不应包含外链资源", name)
	}
}

func TestIndexUILayoutAndUpstreamLabels(t *testing.T) {
	s := readUIFile(t, "ui/index.html")
	assertNoExternalOrUnsafe(t, "ui/index.html", s)

	for _, want := range []string{
		// 页签（Neo 容器适配）
		">数据<", ">配置<",
		// 上游 get_form 字段/标签/选项/默认值
		"UPSTREAM_FORM_TREE", "UPSTREAM_FORM_DEFAULTS",
		"启用插件", "发送通知", "立即运行一次", "执行周期", "5位cron表达式，留空自动",
		"队列数量", "统计类型", "全量", "增量", "仪表板组件", "今日数据", "汇总数据", "所有数据",
		"统计站点", "站点未读消息", "移除失效站点", "5 1 * * *",
		// 上游 get_page 指标卡与明细表
		"总上传量", "总下载量", "总做种数", "总做种体积",
		// 上游 VAvatar 内 VImg：./plugin_icon/{upload,download,seed,database}.png
		`<img src="./plugin_icon/upload.png" alt="">`,
		`<img src="./plugin_icon/download.png" alt="">`,
		`<img src="./plugin_icon/seed.png" alt="">`,
		`<img src="./plugin_icon/database.png" alt="">`,
		`id="total-upload">0.0B</span>`,
		`id="total-download">0.0B</span>`,
		`id="total-seeding-size">0.0B</span>`,
		`totals.upload_text || '0.0B'`,
		`totals.download_text || '0.0B'`,
		`totals.seeding_size_text || '0.0B'`,
		"站点", "用户名", "用户等级", "上传量", "下载量", "分享率", "魔力值", "做种数", "做种体积",
		"暂无数据",
		"今日上传", "今日下载",
		// Bridge v2
		"mp_bridge_nonce", "MessagePort", "mp-plugin-bridge", "pagehide",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("ui/index.html 缺少上游布局/文案标记 %q", want)
		}
	}
	if strings.Count(s, "md: 4") < 5 {
		t.Errorf("配置页 md=4 列数量不足: %d", strings.Count(s, "md: 4"))
	}
	if strings.Count(s, "md: 3") < 4 {
		t.Errorf("配置页 md=3 列数量不足: %d", strings.Count(s, "md: 3"))
	}
	if !strings.Contains(s, "class=\"v-table\"") {
		t.Error("缺少 VTable 明细表")
	}
	if !strings.Contains(s, "class=\"v-card v-card--tonal\"") {
		t.Error("缺少 VCard tonal 指标卡")
	}
	if strings.Contains(s, "window.parent.postMessage(ready, '*', [transfer])") == false {
		t.Error("缺少 Bridge v2 MessagePort 移交")
	}
	if strings.Contains(s, `<svg viewBox="0 0 24 24"`) {
		t.Error("指标卡不应再使用内联 SVG 近似，应使用上游 plugin_icon 图片")
	}
	assertCardIconAssets(t)
}

func TestDashboardUILayout(t *testing.T) {
	s := readUIFile(t, "ui/dashboard.html")
	assertNoExternalOrUnsafe(t, "ui/dashboard.html", s)
	for _, want := range []string{
		"mp_bridge_nonce", "MessagePort", "readySent",
		"total-upload", "total-download", "total-seeding", "total-seeding-size",
		"总上传量", "总下载量", "总做种数", "总做种体积",
		`<img src="./plugin_icon/upload.png" alt="">`,
		`<img src="./plugin_icon/download.png" alt="">`,
		`<img src="./plugin_icon/seed.png" alt="">`,
		`<img src="./plugin_icon/database.png" alt="">`,
		`id="total-upload">0.0B</span>`,
		`totals.upload_text || '0.0B'`,
		"今日上传", "今日下载", "暂无数据",
		"dashboard_type", "today", "total", "all",
		"cards-row", "charts-row",
		"d.type === 'refresh'",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("ui/dashboard.html 缺少上游仪表盘标记 %q", want)
		}
	}
	if strings.Contains(s, `<svg viewBox="0 0 24 24"`) {
		t.Error("仪表盘指标卡不应再使用内联 SVG 近似，应使用上游 plugin_icon 图片")
	}
}

func TestUIHasNoDuplicateLegacyResizeBeforeReady(t *testing.T) {
	for _, file := range []string{"ui/index.html", "ui/dashboard.html"} {
		s := readUIFile(t, file)
		// 高度函数必须在握手后（notifyResize 入口闸门）上报；初始化时的 notifyResize 调用只是空操作。
		idx := strings.Index(s, "function notifyResize()")
		if idx < 0 {
			t.Fatalf("%s: 缺少 notifyResize", file)
		}
		if !strings.Contains(s[idx:], "if (!readySent) return;") {
			t.Errorf("%s: notifyResize 入口缺少 readySent 闸门", file)
		}
	}
}

// TestDataPageFullscreenAndEmbeddedScrollbarContract 固化数据页全屏铺满、上半固定、
// 明细表内部滚动与右侧内嵌自动隐藏滚动条（仅滚动时显示）的静态契约。
func TestDataPageFullscreenAndEmbeddedScrollbarContract(t *testing.T) {
	s := readUIFile(t, "ui/index.html")
	for _, want := range []string{
		"body.is-data-view .wrap{",
		"height:var(--mp-panel-available-height,100vh)",
		"body.is-data-view #data-content{",
		".table-card{",
		".table-wrap{",
		"scrollbar-width:none",
		"position:sticky;top:0",
		`id="table-wrap"`,
		`id="sds-scrollbar"`,
		"sdsBindScrollbar",
		"sdsUpdateScrollbar",
		"sdsScheduleScrollbarHide",
		"sdsHideScrollbarNow",
		"is-visible",
		"document.body.classList.toggle('is-data-view', activeTab === 'data')",
		"var dataFull = activeTab === 'data' && avail > 0 && !(window.matchMedia && window.matchMedia('(max-width: 768px)').matches);",
		"@media (max-width: 768px)",
		"var(--status-success,var(--status-ok,#43c97e))",
		"pointerdown",
		"ResizeObserver",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("ui/index.html 缺少数据页全屏/内嵌滚动条标记 %q", want)
		}
	}
	// 自定义滚动条仅滚动/拖拽显示，不得常驻显示。
	if !strings.Contains(s, "sdsScrollTimer = setTimeout(function () {") {
		t.Error("缺少停止滚动后的滚动条隐藏定时器")
	}
	if !strings.Contains(s, ".sds-scrollbar.is-visible{opacity:1}") {
		t.Error("内嵌滚动条缺少 .is-visible 显隐切换规则")
	}
	if !strings.Contains(s, "pointer-events:none;transition:opacity .18s ease;") {
		t.Error("内嵌滚动条默认应为不可见且不可交互")
	}
}
