package main

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

type uiNode struct {
	Component string         `json:"component"`
	Props     map[string]any `json:"props"`
	Content   []uiNode       `json:"content"`
}

type uiField struct {
	Model     string
	Component string
	Props     map[string]any
}

func readUIHTML(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("ui/index.html")
	if err != nil {
		t.Fatalf("读取 ui/index.html 失败: %v", err)
	}
	return string(raw)
}

func extractBetween(t *testing.T, text, begin, end string) string {
	t.Helper()
	i := strings.Index(text, begin)
	if i < 0 {
		t.Fatalf("缺少标记 %q", begin)
	}
	start := i + len(begin)
	j := strings.Index(text[start:], end)
	if j < 0 {
		t.Fatalf("缺少标记 %q", end)
	}
	return strings.TrimSpace(text[start : start+j])
}

func collectUIFields(node *uiNode, out *[]uiField) {
	if node == nil {
		return
	}
	if model, ok := node.Props["model"].(string); ok && model != "" {
		*out = append(*out, uiField{Model: model, Component: node.Component, Props: node.Props})
	}
	for i := range node.Content {
		collectUIFields(&node.Content[i], out)
	}
}

func collectAlerts(node *uiNode, out *[]string) {
	if node == nil {
		return
	}
	if node.Component == "VAlert" {
		if text, _ := node.Props["text"].(string); text != "" {
			*out = append(*out, text)
		}
	}
	for i := range node.Content {
		collectAlerts(&node.Content[i], out)
	}
}

func propInt(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	default:
		return 0
	}
}

func TestUIEmbeddedTreeMatchesUpstreamGetFormStructure(t *testing.T) {
	html := readUIHTML(t)
	treeRaw := extractBetween(t, html, "/* UPSTREAM_FORM_TREE_BEGIN */", "/* UPSTREAM_FORM_TREE_END */")
	defaultsRaw := extractBetween(t, html, "/* UPSTREAM_FORM_DEFAULTS_BEGIN */", "/* UPSTREAM_FORM_DEFAULTS_END */")

	var tree []uiNode
	if err := json.Unmarshal([]byte(treeRaw), &tree); err != nil {
		t.Fatalf("UPSTREAM_FORM_TREE 不是合法 JSON: %v", err)
	}
	if len(tree) != 1 || tree[0].Component != "VForm" {
		t.Fatalf("表单根节点应为单个 VForm，got %+v", tree)
	}
	rows := tree[0].Content

	// 与上游 3.4.0 get_form() 完全一致的 13 行 / 列栅格 / 告警位置。
	type colSpec struct {
		cols int
		md   int
	}
	type rowSpec struct {
		cols  []colSpec
		alert string
	}
	alert1 := "无历史种子识别剧名：对下载历史中查不到的种子(辅种/外部添加)，从种子资源名识别媒体标题并打剧名标签。首次会对未识别的资源名调用TMDB识别并持久缓存结果，之后不再重复识别。"
	alert2 := "定时任务：支持两种定时方式，主要针对辅种刷流等种子补全站点信息。如没有对应的需求建议切换为禁用。"
	alert3 := "以下为tracker映射规则，您可以根据需要修改或添加新的规则。"
	wantRows := []rowSpec{
		{cols: []colSpec{{12, 3}, {12, 3}, {12, 3}, {12, 3}}},
		{cols: []colSpec{{12, 6}, {12, 3}, {12, 3}}},
		{alert: alert1},
		{cols: []colSpec{{12, 6}, {12, 6}}},
		{cols: []colSpec{{12, 0}}},
		{cols: []colSpec{{12, 3}, {12, 3}, {6, 3}, {6, 3}}},
		{alert: alert2},
		{cols: []colSpec{{12, 0}}},
		{cols: []colSpec{{12, 0}}},
		{cols: []colSpec{{12, 0}}},
		{cols: []colSpec{{12, 0}}},
		{alert: alert3},
		{cols: []colSpec{{12, 0}}},
	}
	if len(rows) != len(wantRows) {
		t.Fatalf("VRow 数量错误: got=%d want=%d", len(rows), len(wantRows))
	}
	for i := range rows {
		if rows[i].Component != "VRow" {
			t.Errorf("第 %d 行应为 VRow，got %s", i, rows[i].Component)
			continue
		}
		want := wantRows[i]
		if want.alert != "" {
			if len(rows[i].Content) != 1 || rows[i].Content[0].Component != "VCol" {
				t.Errorf("第 %d 行告警结构错误: %+v", i, rows[i])
				continue
			}
			col := rows[i].Content[0]
			if len(col.Content) != 1 || col.Content[0].Component != "VAlert" {
				t.Errorf("第 %d 行应为单 VAlert: %+v", i, col)
				continue
			}
			if got, _ := col.Content[0].Props["text"].(string); got != want.alert {
				t.Errorf("第 %d 行 VAlert 文案不一致:\n got=%q\nwant=%q", i, got, want.alert)
			}
			if typ, _ := col.Content[0].Props["type"].(string); typ != "info" {
				t.Errorf("第 %d 行 VAlert type 应为 info，got %q", i, typ)
			}
			if variant, _ := col.Content[0].Props["variant"].(string); variant != "tonal" {
				t.Errorf("第 %d 行 VAlert variant 应为 tonal，got %q", i, variant)
			}
			if propInt(col.Props["cols"]) != 12 {
				t.Errorf("第 %d 行告警列应为 cols=12，got %v", i, col.Props["cols"])
			}
			continue
		}
		if len(rows[i].Content) != len(want.cols) {
			t.Errorf("第 %d 行 VCol 数量错误: got=%d want=%d", i, len(rows[i].Content), len(want.cols))
			continue
		}
		for j, col := range rows[i].Content {
			if col.Component != "VCol" {
				t.Errorf("第 %d 行第 %d 列应为 VCol，got %s", i, j, col.Component)
				continue
			}
			gotCols := propInt(col.Props["cols"])
			gotMD := propInt(col.Props["md"])
			if gotCols != want.cols[j].cols || gotMD != want.cols[j].md {
				t.Errorf("第 %d 行第 %d 列 cols/md 错误: got=(%d,%d) want=(%d,%d)", i, j, gotCols, gotMD, want.cols[j].cols, want.cols[j].md)
			}
		}
	}

	var fields []uiField
	collectUIFields(&tree[0], &fields)
	wantOrder := []string{
		"enabled", "enabled_tag", "enabled_media_tag", "enabled_category",
		"onlyonce", "enabled_del_tags", "enabled_media_recognize",
		"site_prefix", "media_prefix",
		"downloaders",
		"interval", "interval_cron", "interval_time", "interval_unit",
		"category_movie", "category_tv", "category_anime",
		"site_tag_aliases",
		"tracker_mappings_str",
	}
	gotOrder := make([]string, 0, len(fields))
	for _, f := range fields {
		gotOrder = append(gotOrder, f.Model)
	}
	if !reflect.DeepEqual(gotOrder, wantOrder) {
		t.Fatalf("字段顺序与上游不一致:\n got=%v\nwant=%v", gotOrder, wantOrder)
	}

	byModel := map[string]uiField{}
	for _, f := range fields {
		byModel[f.Model] = f
	}
	componentWant := map[string]string{
		"enabled": "VSwitch", "enabled_tag": "VCheckboxBtn", "enabled_media_tag": "VCheckboxBtn",
		"enabled_category": "VCheckboxBtn", "onlyonce": "VCheckboxBtn", "enabled_del_tags": "VCheckboxBtn",
		"enabled_media_recognize": "VCheckboxBtn", "site_prefix": "VTextField", "media_prefix": "VTextField",
		"downloaders": "VSelect", "interval": "VSelect", "interval_cron": "VTextField",
		"interval_time": "VTextField", "interval_unit": "VSelect", "category_movie": "VTextField",
		"category_tv": "VTextField", "category_anime": "VTextField", "site_tag_aliases": "VTextarea",
		"tracker_mappings_str": "VTextarea",
	}
	labelWant := map[string]string{
		"enabled": "启用插件", "enabled_tag": "自动站点标签", "enabled_media_tag": "自动剧名标签",
		"enabled_category": "自动设置分类", "onlyonce": "补全下载历史的标签与分类(一次性任务)",
		"enabled_del_tags": "自动删除未使用标签", "enabled_media_recognize": "无历史种子识别剧名",
		"site_prefix": "站点标签前缀", "media_prefix": "剧名标签前缀", "downloaders": "下载器",
		"interval": "定时任务", "interval_cron": "计划任务设置", "interval_time": "固定间隔设置, 间隔每",
		"interval_unit": "单位", "category_movie": "电影分类名称(默认: 电影)",
		"category_tv": "电视分类名称(默认: 电视)", "category_anime": "动漫分类名称(默认: 动漫)",
		"site_tag_aliases":     "站点标签别名",
		"tracker_mappings_str": "Tracker域名映射规则",
	}
	for _, model := range wantOrder {
		f := byModel[model]
		if f.Component != componentWant[model] {
			t.Errorf("%s 组件类型错误: got=%s want=%s", model, f.Component, componentWant[model])
		}
		if got, _ := f.Props["label"].(string); got != labelWant[model] {
			t.Errorf("%s label 错误: got=%q want=%q", model, got, labelWant[model])
		}
	}

	// placeholder / hint / rows / multiple/chips/clearable / items 逐项核对。
	textChecks := map[string]struct{ placeholder, hint string }{
		"site_prefix":    {"留空表示不使用前缀，自动识别历史标签并更新", ""},
		"media_prefix":   {"留空表示不使用前缀，自动识别历史标签并更新", ""},
		"interval_cron":  {"5 4 * * *", ""},
		"interval_time":  {"6", ""},
		"category_movie": {"电影", "请填写下载器里已创建的电影分类名称"},
		"category_tv":    {"电视", "请填写下载器里已创建的电视分类名称"},
		"category_anime": {"动漫", "请填写下载器里已创建的动漫分类名称"},
		"site_tag_aliases": {
			"馒头 -> MT",
			"每行一条：原站点名 -> 标签别名；未匹配时保持原名，前缀在替换后添加。",
		},
		"tracker_mappings_str": {
			"每行一个映射，格式：tracker域名 -> 映射域名\n例如：chdbits.xyz -> ptchdbits.co",
			"支持的分隔符：->, →, :, ：，空格",
		},
	}
	for model, want := range textChecks {
		f := byModel[model]
		if got, _ := f.Props["placeholder"].(string); got != want.placeholder {
			t.Errorf("%s placeholder 错误:\n got=%q\nwant=%q", model, got, want.placeholder)
		}
		if got, _ := f.Props["hint"].(string); got != want.hint {
			t.Errorf("%s hint 错误: got=%q want=%q", model, got, want.hint)
		}
	}
	if rows := propInt(byModel["tracker_mappings_str"].Props["rows"]); rows != 8 {
		t.Errorf("VTextarea tracker_mappings_str rows 应为 8，got %d", rows)
	}
	if rows := propInt(byModel["site_tag_aliases"].Props["rows"]); rows != 3 {
		t.Errorf("VTextarea site_tag_aliases rows 应为 3，got %d", rows)
	}

	dl := byModel["downloaders"].Props
	for _, key := range []string{"multiple", "chips", "clearable"} {
		if v, _ := dl[key].(bool); !v {
			t.Errorf("downloaders VSelect 应 %s=true，got %#v", key, dl[key])
		}
	}
	if items, ok := dl["items"].([]any); !ok || len(items) != 0 {
		t.Errorf("downloaders items 应为运行时空数组（由 /state 动态填充），got %#v", dl["items"])
	}

	type selectItem struct {
		Title string `json:"title"`
		Value string `json:"value"`
	}
	checkItems := func(model string, want []selectItem) {
		raw, _ := json.Marshal(byModel[model].Props["items"])
		var got []selectItem
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("%s items 解析失败: %v", model, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s items 不一致:\n got=%+v\nwant=%+v", model, got, want)
		}
	}
	checkItems("interval", []selectItem{{"禁用", "禁用"}, {"计划任务", "计划任务"}, {"固定间隔", "固定间隔"}})
	checkItems("interval_unit", []selectItem{{"小时", "小时"}, {"分钟", "分钟"}})

	// VAlert 数量与顺序（内嵌树）。
	var alerts []string
	collectAlerts(&tree[0], &alerts)
	if !reflect.DeepEqual(alerts, []string{alert1, alert2, alert3}) {
		t.Errorf("VAlert 顺序/文案错误: %#v", alerts)
	}
	if strings.Contains(treeRaw, "VCard") || strings.Contains(treeRaw, "VTabs") || strings.Contains(treeRaw, "VAppBar") || strings.Contains(treeRaw, "VNavigationDrawer") {
		t.Error("上游无详情页/页头/导航，表单树不应包含 VCard/VTabs/VAppBar/VNavigationDrawer")
	}

	// 默认数据结构与上游 get_form 第二返回值一致。
	var defaults map[string]any
	if err := json.Unmarshal([]byte(defaultsRaw), &defaults); err != nil {
		t.Fatalf("UPSTREAM_FORM_DEFAULTS 不是合法 JSON: %v", err)
	}
	wantDefaults := map[string]any{
		"enabled":                 false,
		"onlyonce":                false,
		"enabled_tag":             true,
		"enabled_media_tag":       false,
		"enabled_media_recognize": false,
		"enabled_category":        false,
		"enabled_del_tags":        false,
		"category_movie":          "电影",
		"category_tv":             "电视",
		"category_anime":          "动漫",
		"interval":                "计划任务",
		"interval_cron":           "5 4 * * *",
		"interval_time":           "6",
		"interval_unit":           "小时",
		"tracker_mappings_str":    trackerMappingsDefault,
		"site_prefix":             "",
		"site_tag_aliases":        "",
		"media_prefix":            "",
	}
	if !reflect.DeepEqual(defaults, wantDefaults) {
		t.Errorf("表单默认值与上游不一致:\n got=%#v\nwant=%#v", defaults, wantDefaults)
	}
	if _, ok := defaults["downloaders"]; ok {
		t.Error("上游默认数据结构中 downloaders 未提供，不应出现在默认值对象")
	}
}

func TestUIHasNoForbiddenPatternsOrExternalResources(t *testing.T) {
	html := readUIHTML(t)
	lower := strings.ToLower(html)
	// iframe sandbox 为 allow-scripts allow-forms（无 allow-modals），且禁外链资源。
	for _, forbidden := range []string{
		"window.confirm", "window.alert", "window.prompt", "localstorage", "sessionstorage",
		"<script src", "<link ", "@import", "url(http", "http://", "https://",
		"v-tabs", "v-app-bar", "v-navigation-drawer", "<header", "<nav", "<h1",
	} {
		if strings.Contains(lower, forbidden) {
			t.Errorf("UI 不应包含禁用模式/外链/额外页头导航: %q", forbidden)
		}
	}
	if strings.Contains(html, "confirm(") || strings.Contains(html, "alert(") || strings.Contains(html, "prompt(") {
		t.Error("UI 不应使用原生 confirm/alert/prompt")
	}
}

func TestUIBridgeNonceNegotiationThemeResizeAndUnload(t *testing.T) {
	html := readUIHTML(t)
	required := []string{
		"mp_bridge_nonce",
		"MessageChannel",
		"MessagePort",
		"pendingTransferPort",
		"bridgeProtocolVersion",
		"isV2Bridge = !!bridgeNonce",
		"window.parent.postMessage(ready, '*', [transfer])",
		"window.parent.postMessage(outbound, '*')",
		"type: 'ready'",
		"type: 'request'",
		"d.type === 'response'",
		"d.type === 'theme'",
		"type: 'resize'",
		"type: 'unload'",
		"pagehide",
		"getTheme",
		"mp-plugin-bridge",
		"--mp-panel-available-height",
		"notifyResize",
		"ResizeObserver",
		"closeBridgePorts",
		"handlePortMessage",
		"e.source !== window.parent",
	}
	for _, marker := range required {
		if !strings.Contains(html, marker) {
			t.Errorf("UI 缺少 Bridge/主题/resize/pagehide 契约标记: %q", marker)
		}
	}
	// v1 兼容分支：无 nonce 时 protocol version=1 且走 window.postMessage。
	if !strings.Contains(html, "bridgeProtocolVersion = isV2Bridge ? 2 : 1") {
		t.Error("缺少 Bridge v2/v1 自动降级版本选择")
	}
}

func TestUILoadsConfigFromStateAndSavesToConfig(t *testing.T) {
	html := readUIHTML(t)
	if !strings.Contains(html, "api('/state', 'GET')") {
		t.Error("UI 应从 GET /state 加载配置与下载器选项")
	}
	if !strings.Contains(html, "api('/config', 'POST', payload") {
		t.Error("UI 应 POST /config 保存配置")
	}
	if !strings.Contains(html, "readValues()") || !strings.Contains(html, "applyState(res.data") {
		t.Error("UI 应读取表单值提交并在保存后回填服务端返回配置")
	}
	for _, btn := range []string{`id="btn-save"`, `id="btn-cancel"`, ">保存</button>", ">取消</button>"} {
		if !strings.Contains(html, btn) {
			t.Errorf("缺少 V3 配置页外层保存动作: %q", btn)
		}
	}
	// 最小 Vuetify 语义渲染器覆盖上游用到的全部组件类型。
	for _, comp := range []string{"VForm", "VRow", "VCol", "VSwitch", "VCheckboxBtn", "VTextField", "VSelect", "VTextarea", "VAlert"} {
		if !strings.Contains(html, "case '"+comp+"':") && !strings.Contains(html, `"component": "`+comp+`"`) {
			t.Errorf("UI 渲染器/组件树缺少 %s", comp)
		}
	}
	// 多选 chips/clearable 渲染：应渲染 chips、清除按钮与下拉菜单。
	for _, marker := range []string{"buildMultiSelect", "v-chips", "v-menu", "clearBtn", "v-select-multi"} {
		if !strings.Contains(html, marker) {
			t.Errorf("downloaders 多选渲染缺少 %q", marker)
		}
	}
	// 无详情页/页签。
	if strings.Contains(html, "setActiveTab") || strings.Contains(html, "role=\"tab\"") || strings.Contains(html, "get_page") {
		t.Error("上游 get_page() 无详情页，UI 不应造详情页/页签")
	}
}
