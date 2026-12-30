package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

// 本文件逐项复刻上游 get_page()（__init__.py:1003-1155）的 Vuetify 组件树：
// 4 个筛选卡 + 批量打开 iframe + 排序卡 + 8 列表格（1250px 网格）+ 行内完整等级规则。
// 之外没有页头、标题、刷新按钮或额外卡片。

var pageHeaders = []struct {
	Name  string
	Width string
}{
	{"站点", "6fr"},
	{"状态", "6fr"},
	{"当前等级", "10fr"},
	{"保号等级", "10fr"},
	{"上传/下载/分享率", "16fr"},
	{"保号上传/下载/分享率", "16fr"},
	{"总结", "20fr"},
	{"数据时间", "12fr"},
}

func pageWidths() []string {
	out := make([]string, 0, len(pageHeaders))
	for _, header := range pageHeaders {
		out = append(out, header.Width)
	}
	return out
}

func pageGridStyle(widths []string) map[string]any {
	return map[string]any{
		"display":               "grid",
		"grid-template-columns": strings.Join(widths, " "),
		"min-width":             "1250px",
	}
}

func vColSummary(content ...any) map[string]any {
	return treeNode("VCol", map[string]any{
		"sm":    "auto",
		"class": "flex-grow-1 flex-shrink-1 pa-1 pa-sm-3",
		"style": map[string]any{"min-width": "0", "flex-basis": "0"},
	}, content...)
}

func selectedCardStyle() map[string]any {
	return map[string]any{
		"filter":     "brightness(1.18)",
		"box-shadow": "0 8px 20px rgba(0, 0, 0, 0.38)",
		"transition": "filter 0.2s ease, box-shadow 0.2s ease",
	}
}

func buildSummaryCards(summary Summary, activeFilter, activeSort string, allViews []RowView) map[string]any {
	items := []struct {
		Key   string
		Label string
		Count int
		Color string
	}{
		{"all", "全部", summary.All, "primary"},
		{"retained", "已保号", summary.Retained, "success"},
		{"unretained", "未保号", summary.Unretained, "warning"},
		{"unknown", "无法判断", summary.Unknown, "grey"},
	}
	cards := make([]any, 0, len(items)+2)
	for _, item := range items {
		selected := activeFilter == item.Key
		displayText := fmt.Sprintf("%s %d", item.Label, item.Count)
		if selected {
			displayText = "✓ 当前 · " + displayText
		}
		mobileText := fmt.Sprintf("%s%d", item.Label, item.Count)
		if selected {
			mobileText = "✓" + mobileText
		}
		mobileClass := "d-sm-none text-no-wrap "
		desktopClass := "d-none d-sm-inline text-subtitle-1 "
		if selected {
			mobileClass += "font-weight-bold"
			desktopClass += "font-weight-bold"
		} else {
			mobileClass += "font-weight-medium"
			desktopClass += "font-weight-medium"
		}
		cardProps := map[string]any{
			"variant":      "tonal",
			"color":        item.Color,
			"hover":        true,
			"elevation":    0,
			"aria-pressed": selected,
			"class":        "cursor-pointer transition-all",
		}
		if selected {
			cardProps["elevation"] = 8
			cardProps["style"] = selectedCardStyle()
		}
		card := treeNode("VCard", cardProps,
			treeNode("VCardText", map[string]any{"class": "text-center py-2 py-sm-4 px-1"},
				treeText("span", mobileText, map[string]any{
					"class": mobileClass,
					"style": map[string]any{"font-size": "0.625rem"},
				}),
				treeText("span", displayText, map[string]any{"class": desktopClass}),
			),
		)
		// 卡片点击事件沿用上游 get_api 的 page_filter 路由；Neo UI 将其映射到本插件代理。
		card["events"] = map[string]any{
			"click": map[string]any{
				"api":    "plugin/PTDepilerMp/page_filter",
				"method": "get",
				"params": map[string]any{"status": item.Key, "sort": activeSort},
			},
		}
		cards = append(cards, vColSummary(card))
	}
	// 批量打开 iframe：仅在 sm 及以上显示（与上游一致），移动端隐藏。
	cards = append(cards, treeNode("VCol", map[string]any{
		"sm":    "auto",
		"class": "d-none d-sm-flex flex-grow-1 flex-shrink-1 pa-1 pa-sm-3",
		"style": map[string]any{"min-width": "0", "flex-basis": "0"},
	}, buildBulkOpenButtons(allViews)))
	// 排序卡：始终显示。
	cards = append(cards, vColSummary(buildPageSortControl(activeSort, activeFilter)))
	return treeNode("VRow", map[string]any{"class": "flex-nowrap"}, cards...)
}

func buildPageSortControl(activeSort, activeFilter string) map[string]any {
	labels := []struct {
		Key   string
		Label string
	}{
		{"retention", "保号状态"},
		{"join_at", "入站时间"},
		{"upload", "上传量"},
		{"ratio", "分享率"},
	}
	menuItems := make([]any, 0, len(labels))
	activeLabel := "保号状态"
	for _, item := range labels {
		if item.Key == activeSort {
			activeLabel = item.Label
		}
		menuItems = append(menuItems, map[string]any{
			"component": "VListItem",
			"props": map[string]any{
				"title": item.Label, "value": item.Key, "active": item.Key == activeSort,
				"color": "primary", "class": "text-center",
				"style": map[string]any{"text-align": "center"},
			},
			"events": map[string]any{
				"click": map[string]any{
					"api":    "plugin/PTDepilerMp/page_sort",
					"method": "get",
					"params": map[string]any{"sort": item.Key, "status": activeFilter},
				},
			},
		})
	}
	return treeNode("VCard", map[string]any{
		"variant": "tonal", "color": "primary", "hover": true,
		"aria-pressed": true, "class": "cursor-pointer transition-all",
	}, treeNode("VCardText", map[string]any{"class": "text-center py-2 py-sm-4 px-1"},
		treeText("span", activeLabel+" ▾", map[string]any{
			"class": "d-sm-none text-no-wrap font-weight-bold",
			"style": map[string]any{"font-size": "0.625rem"},
		}),
		treeText("span", activeLabel+" ▾", map[string]any{
			"class": "d-none d-sm-inline text-subtitle-1 text-no-wrap font-weight-bold",
		}),
		treeNode("VMenu", map[string]any{"activator": "parent", "location": "bottom end"},
			treeNode("VList", map[string]any{"class": "pa-0"}, menuItems...),
		),
	))
}

func bulkOpenPayload(allViews []RowView) ([]string, []string) {
	allURLs := make([]string, 0)
	unretainedURLs := make([]string, 0)
	seenAll := map[string]struct{}{}
	seenUnretained := map[string]struct{}{}
	for _, view := range allViews {
		if view.SiteURL == "" {
			continue
		}
		if _, ok := seenAll[view.SiteURL]; !ok {
			seenAll[view.SiteURL] = struct{}{}
			allURLs = append(allURLs, view.SiteURL)
		}
		if (view.Retained == nil || !*view.Retained) && view.SiteURL != "" {
			if _, ok := seenUnretained[view.SiteURL]; !ok {
				seenUnretained[view.SiteURL] = struct{}{}
				unretainedURLs = append(unretainedURLs, view.SiteURL)
			}
		}
	}
	return unretainedURLs, allURLs
}

const bulkOpenTemplate = `<!doctype html>
<html>
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<style>
  :root{--v-theme-error:239,107,115;--v-theme-surface:24,34,53;--v-theme-on-surface:220,228,240}
  html,body{margin:0;background:rgb(58,46,63);
    background:color-mix(in srgb,rgb(var(--v-theme-error)) 16%,rgb(var(--v-theme-surface)) 84%);
    color:rgb(var(--v-theme-on-surface));
    font-family:Arial,"PingFang SC","Microsoft YaHei",sans-serif}
  .actions{display:flex;flex-direction:column;align-items:center;justify-content:center;gap:5px;
    height:64px;border-radius:12px;overflow:hidden}
  button{min-height:0;padding:0;border:0;cursor:pointer;white-space:nowrap;background:transparent;
    font:inherit;font-size:1rem;font-weight:500;text-decoration:underline}
  .unretained{color:rgb(230,180,85)}
  .all{color:rgb(var(--v-theme-on-surface))}
  button:hover{filter:brightness(1.18)}
  button:disabled{cursor:not-allowed;filter:none;opacity:.45}
  @media(max-width:600px){button{font-size:.75rem}}
</style>
</head>
<body>
<div class="actions">
  <button class="unretained" data-group="unretained">打开未保号站点(__UNRET__)</button>
  <button class="all" data-group="all">打开所有站点(__ALL__)</button>
</div>
<script>
  (function(){
    var groups = __PAYLOAD__;
    function applyTokens(tokens){{
      if(!tokens) return;
      ['--v-theme-error','--v-theme-surface','--v-theme-on-surface'].forEach(function(name){{
        if(tokens[name]) document.documentElement.style.setProperty(name, tokens[name]);
      }});
    }}
    try {{
      var frame = window.frameElement;
      var themeOwner = frame && frame.closest('[class*="v-theme--"]');
      if (parent && parent !== window) {{
        var source = parent.getComputedStyle(themeOwner || parent.document.documentElement);
        ['--v-theme-error','--v-theme-surface','--v-theme-on-surface'].forEach(function(name){{
          var value = source.getPropertyValue(name);
          if (value) document.documentElement.style.setProperty(name, value);
        }});
      }}
    }} catch (error) {{}}
    window.addEventListener('message', function(event){{
      var data = event && event.data;
      if (data && data.type === 'ptd-theme') applyTokens(data.tokens || {{}});
    }});
    document.querySelectorAll('button[data-group]').forEach(function(button){{
      var urls = groups[button.dataset.group] || [];
      button.disabled = urls.length === 0;
      button.addEventListener('click', function(){{
        // Neo 社区 iframe 无 allow-popups：交由父页面尝试打开并在被拦截时展示 URL；
        // 在宿主允许的受信任环境下父页面会直接 window.open。
        try {{
          if (parent && parent !== window) {{
            parent.postMessage({{ type: 'ptd-open-urls', urls: urls }}, '*');
            return;
          }}
        }} catch (error) {{}}
        urls.forEach(function(url){{ window.open(url, '_blank', 'noopener,noreferrer'); }});
      }});
    }});
  }})();
</script>
</body>
</html>`

func buildBulkOpenButtons(allViews []RowView) map[string]any {
	unretainedURLs, allURLs := bulkOpenPayload(allViews)
	payloadSource, _ := json.Marshal(map[string]any{"unretained": unretainedURLs, "all": allURLs})
	payload := strings.ReplaceAll(string(payloadSource), "<", "\\u003c")
	payload = strings.ReplaceAll(payload, ">", "\\u003e")
	payload = strings.ReplaceAll(payload, "&", "\\u0026")
	// 模板以 Go raw string 保存，保留的是单花括号；这里兼容从上游 Python f-string
	// 复制时可能残留的双花括号。
	markup := strings.ReplaceAll(bulkOpenTemplate, "{{", "{")
	markup = strings.ReplaceAll(markup, "}}", "}")
	markup = strings.ReplaceAll(markup, "__PAYLOAD__", payload)
	markup = strings.ReplaceAll(markup, "__UNRET__", fmt.Sprintf("%d", len(unretainedURLs)))
	markup = strings.ReplaceAll(markup, "__ALL__", fmt.Sprintf("%d", len(allURLs)))
	return map[string]any{
		"component": "iframe",
		"props": map[string]any{
			"srcdoc":            markup,
			"title":             "批量打开 PT 站点",
			"allowtransparency": true,
			"style": map[string]any{
				"display": "block", "width": "100%", "height": "64px", "border": "0",
				"border-radius": "12px", "background": "rgb(58, 46, 63)",
			},
		},
	}
}

func statusChipNode(view RowView) map[string]any {
	node := treeNode("VChip", map[string]any{
		"color": view.StatusColor, "variant": "tonal", "size": "small",
	})
	node["text"] = view.StatusText
	return node
}

func siteLinkNodeFixed(view RowView) map[string]any {
	if view.SiteURL == "" {
		return nil
	}
	if view.Retained != nil && *view.Retained {
		return treeText("a", view.SiteName, map[string]any{
			"href": view.SiteURL, "target": "_blank", "rel": "noopener noreferrer",
			"style": map[string]any{
				"color": "inherit", "font": "inherit", "line-height": "inherit",
				"letter-spacing": "inherit", "text-decoration": "underline",
				"text-decoration-color": "currentColor",
			},
		})
	}
	color := "grey"
	if view.Retained != nil && !*view.Retained {
		color = "warning"
	}
	return treeNode("VBtn", map[string]any{
		"href": view.SiteURL, "target": "_blank", "rel": "noopener noreferrer",
		"variant": "text", "density": "compact", "color": color,
		"class": "px-0 text-none justify-start",
		"style": map[string]any{"min-width": "0"},
	}, treeText("u", view.SiteName, map[string]any{"style": map[string]any{"text-decoration-color": "currentColor"}}))
}

func buildPanelTitleGrid(view RowView) map[string]any {
	widths := pageWidths()
	// 8 个展示单元格，顺序与表头/行数据一致。
	displayTexts := []struct {
		text  string
		wrap  bool
		index int
	}{
		{"", false, 0}, // 站点（内容节点）
		{"", false, 1}, // 状态（VExpansionPanelTitle）
		{view.CurrentName, false, 2},
		{view.RetainedName, false, 3},
		{view.CurrentUpload + " / " + view.CurrentDownload + " / " + view.CurrentRatio, false, 4},
		{view.RetainedUpload + " / " + view.RetainedDownload + " / " + view.RetainedRatio, false, 5},
		{view.Summary, true, 6},
		{view.UpdateText, false, 7},
	}
	wrapColumns := map[int]bool{2: true, 3: true, 6: true}
	cells := make([]any, 0, 8)
	for i := 0; i < 8; i++ {
		if i == 1 {
			chip := statusChipNode(view)
			title := treeNode("VExpansionPanelTitle", map[string]any{
				"hide-actions": true,
				"class":        "px-2 py-2 text-sm justify-center rounded-0",
				"style":        map[string]any{"min-height": "auto", "border-radius": "0 !important"},
			}, chip)
			cells = append(cells, title)
			continue
		}
		class := "px-2 py-2 text-sm whitespace-nowrap"
		if wrapColumns[i] {
			class = "px-2 py-2 text-sm"
		}
		cell := treeNode("div", map[string]any{"class": class})
		if wrapColumns[i] {
			cell["props"].(map[string]any)["style"] = map[string]any{
				"white-space": "normal", "overflow-wrap": "anywhere", "word-break": "break-word",
			}
		}
		if i == 0 {
			if link := siteLinkNodeFixed(view); link != nil {
				cell["content"] = []any{link}
			} else {
				cell["text"] = view.SiteName
			}
		} else {
			cell["text"] = displayTexts[i].text
		}
		cells = append(cells, cell)
	}
	return treeNode("div", map[string]any{
		"class": "align-center w-100",
		"style": pageGridStyle(widths),
	}, cells...)
}

func buildCurrentData(view RowView) map[string]any {
	content := []any{treeText("span", "当前：", nil)}
	for i, metric := range view.CurrentMetrics {
		props := map[string]any(nil)
		if metric.Class != "" {
			props = map[string]any{"class": metric.Class}
		}
		content = append(content, treeText("span", metric.Label+" "+metric.Value, props))
		if i < len(view.CurrentMetrics)-1 {
			content = append(content, treeText("span", "；", nil))
		}
	}
	return treeNode("div", map[string]any{
		"class": "ml-n4 ml-sm-0 px-0 px-sm-4 pt-2 pb-1 text-body-2 font-weight-medium",
	}, content...)
}

func buildLevelList(view RowView) map[string]any {
	items := make([]any, 0, len(view.Levels))
	if len(view.Levels) == 0 {
		reason := view.RuleReason
		if reason == "" {
			reason = "无可用规则"
		}
		items = append(items, treeNode("VListItem", map[string]any{"title": reason}))
	} else {
		for _, level := range view.Levels {
			props := map[string]any{
				"prepend-icon": level.Icon,
				"title":        level.Name,
				"class":        "px-0 px-sm-4",
			}
			if level.Color != "" {
				props["base-color"] = level.Color
			}
			parts := make([]any, 0, len(level.RequirementList))
			for i, part := range level.RequirementList {
				text := part
				if i < len(level.RequirementList)-1 {
					text += "；"
				}
				parts = append(parts, treeText("span", text, map[string]any{"class": "text-no-wrap me-2"}))
			}
			items = append(items, treeNode("VListItem", props,
				treeNode("div", map[string]any{"class": "d-flex flex-wrap text-body-2 text-medium-emphasis mt-1"}, parts...),
			))
		}
	}
	return treeNode("VList", map[string]any{"class": "ml-n4 ml-sm-0"}, items...)
}

func buildLevelPanel(view RowView) map[string]any {
	titleGrid := buildPanelTitleGrid(view)
	return treeNode("VExpansionPanel", map[string]any{
		"class": "rounded-0 elevation-0",
		"style": map[string]any{"background": "transparent", "border-radius": "0 !important"},
	},
		titleGrid,
		treeNode("VExpansionPanelText", map[string]any{
			"class": "rounded-0",
			"style": map[string]any{"border-radius": "0 !important"},
		}, buildCurrentData(view), buildLevelList(view)),
	)
}

func buildTable(views []RowView) map[string]any {
	widths := pageWidths()
	headerCells := make([]any, 0, len(pageHeaders))
	for i, header := range pageHeaders {
		class := "px-2 py-2 text-sm text-left font-weight-bold whitespace-nowrap"
		if i == 1 {
			class = "px-2 py-2 text-sm text-center font-weight-bold whitespace-nowrap"
		}
		headerCells = append(headerCells, treeText("div", header.Name, map[string]any{"class": class}))
	}
	headerGrid := treeNode("div", map[string]any{
		"class": "align-center w-100",
		"style": pageGridStyle(widths),
	}, headerCells...)
	thead := treeNode("thead", nil,
		treeNode("tr", nil, treeNode("th", map[string]any{"colspan": len(pageHeaders), "class": "pa-0"}, headerGrid)),
	)
	rows := make([]any, 0, len(views))
	if len(views) == 0 {
		rows = append(rows, treeNode("tr", nil,
			treeText("td", "当前筛选没有站点", map[string]any{"colspan": len(pageHeaders), "class": "text-center py-6"}),
		))
	} else {
		for _, view := range views {
			panel := buildLevelPanel(view)
			expansion := treeNode("VExpansionPanels", map[string]any{
				"variant": "accordion", "class": "w-100 rounded-0",
				"style": map[string]any{"border-radius": "0 !important"},
			}, panel)
			row := treeNode("tr", map[string]any{
				"class": "rounded-0", "style": map[string]any{"border-radius": "0 !important"},
			}, treeNode("td", map[string]any{
				"colspan": len(pageHeaders), "class": "pa-0 rounded-0",
				"style": map[string]any{"border-radius": "0 !important"},
			}, expansion))
			rows = append(rows, row)
		}
	}
	tbody := treeNode("tbody", nil, rows...)
	table := treeNode("VTable", map[string]any{
		"hover": true, "fixed-header": true, "density": "compact", "class": "mt-4",
	}, thead, tbody)
	return table
}

// buildPageTree 返回 get_page() 组件树；views 为筛选后的行，allViews 为未筛选的全部行（批量打开使用）。
func buildPageTree(views []RowView, allViews []RowView, summary Summary, activeFilter, activeSort string) []any {
	body := treeNode("div", nil,
		buildSummaryCards(summary, activeFilter, activeSort, allViews),
		buildTable(views),
	)
	return []any{body}
}
