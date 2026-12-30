package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestFormTreeMatchesUpstreamGetForm(t *testing.T) {
	form := buildFormTree([]string{"HDU", "DonorSite"})
	if len(form) != 1 {
		t.Fatalf("form 顶层应只有一个 VForm，got=%d", len(form))
	}
	root, ok := form[0].(map[string]any)
	if !ok {
		t.Fatalf("form[0] 不是组件对象: %T", form[0])
	}
	if root["component"] != "VForm" {
		t.Fatalf("顶层组件应为 VForm，got=%v", root["component"])
	}
	content, _ := root["content"].([]any)
	if len(content) != 5 {
		t.Fatalf("VForm content 应为 3 行 + 2 个 VAlert，got=%d", len(content))
	}
	// 行 1：VCol cols=12 md=4 + VSwitch(onlyonce, 立即重新计算一次, primary)
	row0 := content[0].(map[string]any)
	cols0 := row0["content"].([]any)
	col0 := cols0[0].(map[string]any)
	col0Props := col0["props"].(map[string]any)
	if col0Props["cols"] != 12 || col0Props["md"] != 4 {
		t.Fatalf("onlyonce 栅格应为 cols=12 md=4，got=%v", col0Props)
	}
	sw := col0["content"].([]any)[0].(map[string]any)
	swProps := sw["props"].(map[string]any)
	if sw["component"] != "VSwitch" || swProps["model"] != "onlyonce" || swProps["label"] != "立即重新计算一次" || swProps["color"] != "primary" {
		t.Fatalf("VSwitch 属性异常: %v", swProps)
	}
	// 行 2：VCronField
	row1 := content[1].(map[string]any)
	cronCol := row1["content"].([]any)[0].(map[string]any)
	cron := cronCol["content"].([]any)[0].(map[string]any)
	cronProps := cron["props"].(map[string]any)
	if cron["component"] != "VCronField" || cronProps["model"] != "cron" || cronProps["label"] != "保号数据重算周期" {
		t.Fatalf("VCronField 属性异常: %v", cronProps)
	}
	// 行 3：VSelect 多选 chips clearable，items 来自启用站点
	row2 := content[2].(map[string]any)
	selCol := row2["content"].([]any)[0].(map[string]any)
	sel := selCol["content"].([]any)[0].(map[string]any)
	selProps := sel["props"].(map[string]any)
	if sel["component"] != "VSelect" || selProps["model"] != "donor_sites" || selProps["label"] != "黄星/捐赠者特殊保号站点" ||
		selProps["multiple"] != true || selProps["chips"] != true || selProps["clearable"] != true {
		t.Fatalf("VSelect 属性异常: %v", selProps)
	}
	items, _ := selProps["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("donor items 数量=%d want 2", len(items))
	}
	first := items[0].(map[string]any)
	if first["title"] != "HDU" || first["value"] != "HDU" {
		t.Fatalf("donor item 应 title=value=站点名，got=%v", first)
	}
	// VAlert 文案与 class 必须逐字一致。
	alert1 := content[3].(map[string]any)
	alert2 := content[4].(map[string]any)
	p1 := alert1["props"].(map[string]any)
	p2 := alert2["props"].(map[string]any)
	if alert1["component"] != "VAlert" || p1["type"] != "info" || p1["variant"] != "tonal" || p1["class"] != "mb-4" {
		t.Fatalf("VAlert1 属性异常: %v", p1)
	}
	if p1["text"] != "立即重算和 cron 只读取 MoviePilot 已保存的站点快照并重新计算保号结果，不会连接 PT 站点；cron 留空时不创建定时任务。" {
		t.Fatalf("VAlert1 文案不匹配: %q", p1["text"])
	}
	if alert2["component"] != "VAlert" || p2["type"] != "info" || p2["variant"] != "tonal" || p2["class"] != "mt-4" {
		t.Fatalf("VAlert2 属性异常: %v", p2)
	}
	if p2["text"] != "等级配置来自插件 site_rules 目录。上方可从全部启用站点中选择当前拥有黄星或捐赠者身份的站点；黄星失效后请及时取消。修改规则后请执行一次立即重算或重新加载插件。" {
		t.Fatalf("VAlert2 文案不匹配: %q", p2["text"])
	}
	raw, _ := json.Marshal(form)
	for _, marker := range []string{"onlyonce", "立即重新计算一次", "保号数据重算周期", "donor_sites", "黄星/捐赠者特殊保号站点"} {
		if !strings.Contains(string(raw), marker) {
			t.Fatalf("表单树缺少 %q", marker)
		}
	}
}

func TestDonorSiteNamesOnlyEnabledDedup(t *testing.T) {
	names := donorSiteNames([]pluginsdk.SiteSummary{
		{ID: 1, Name: "HDU", Enabled: true},
		{ID: 2, Name: " hdu ", Enabled: true},
		{ID: 3, Name: "Disabled", Enabled: false},
		{ID: 4, Name: "", Enabled: true},
		{ID: 5, Name: "Other", Enabled: true},
	})
	if strings.Join(names, ",") != "HDU,Other" {
		t.Fatalf("donorSiteNames 未按启用/去重/去空白处理: %v", names)
	}
}
