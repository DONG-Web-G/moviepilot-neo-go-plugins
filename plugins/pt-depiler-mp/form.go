package main

// 本文件逐项复刻上游 get_form()（__init__.py:224-303）的 Vuetify 组件树：
// 3 个控件 + 2 个 VAlert，字段顺序、label、props、行列布局与提示文案完全一致；
// 不增加页头/额外字段/说明文字（Neo 的“配置/数据”页签与保存按钮由外层容器提供）。

func treeNode(component string, props map[string]any, content ...any) map[string]any {
	node := map[string]any{"component": component}
	if props != nil {
		node["props"] = props
	}
	if len(content) > 0 {
		node["content"] = content
	}
	return node
}

func treeText(component, text string, props map[string]any) map[string]any {
	node := map[string]any{"component": component, "text": text}
	if props != nil {
		node["props"] = props
	}
	return node
}

// buildFormTree 返回上游 get_form() 的 [form, defaultConfig] 结构中的组件树。
// donorNames 来自当前启用站点（运行期动态，对应上游 SiteOper().list_active()）。
func buildFormTree(donorNames []string) []any {
	items := make([]any, 0, len(donorNames))
	for _, name := range donorNames {
		items = append(items, map[string]any{"title": name, "value": name})
	}
	onlyOnceRow := treeNode("VRow", nil, treeNode("VCol", map[string]any{"cols": 12, "md": 4},
		treeNode("VSwitch", map[string]any{
			"model": "onlyonce", "label": "立即重新计算一次", "color": "primary",
		}),
	))
	cronRow := treeNode("VRow", nil, treeNode("VCol", map[string]any{"cols": 12},
		treeNode("VCronField", map[string]any{
			"model": "cron", "label": "保号数据重算周期",
		}),
	))
	donorRow := treeNode("VRow", nil, treeNode("VCol", map[string]any{"cols": 12},
		treeNode("VSelect", map[string]any{
			"model": "donor_sites", "label": "黄星/捐赠者特殊保号站点",
			"items": items, "multiple": true, "chips": true, "clearable": true,
		}),
	))
	alert1 := treeNode("VAlert", map[string]any{
		"type": "info", "variant": "tonal", "class": "mb-4",
		"text": "立即重算和 cron 只读取 MoviePilot 已保存的站点快照并重新计算保号结果，不会连接 PT 站点；cron 留空时不创建定时任务。",
	})
	alert2 := treeNode("VAlert", map[string]any{
		"type": "info", "variant": "tonal", "class": "mt-4",
		"text": "等级配置来自插件 site_rules 目录。上方可从全部启用站点中选择当前拥有黄星或捐赠者身份的站点；黄星失效后请及时取消。修改规则后请执行一次立即重算或重新加载插件。",
	})
	form := treeNode("VForm", nil, onlyOnceRow, cronRow, donorRow, alert1, alert2)
	return []any{form}
}
