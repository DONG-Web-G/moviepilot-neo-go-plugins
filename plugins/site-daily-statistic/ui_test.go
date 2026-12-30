package main

import (
	"os"
	"strings"
	"testing"
)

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
}

func TestDashboardUILayout(t *testing.T) {
	s := readUIFile(t, "ui/dashboard.html")
	assertNoExternalOrUnsafe(t, "ui/dashboard.html", s)
	for _, want := range []string{
		"mp_bridge_nonce", "MessagePort", "readySent",
		"total-upload", "total-download", "total-seeding", "total-seeding-size",
		"总上传量", "总下载量", "总做种数", "总做种体积",
		"今日上传", "今日下载", "暂无数据",
		"dashboard_type", "today", "total", "all",
		"cards-row", "charts-row",
		"d.type === 'refresh'",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("ui/dashboard.html 缺少上游仪表盘标记 %q", want)
		}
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
