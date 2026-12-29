package main

import (
	"strings"
	"testing"
)

func walkNodes(node any, fn func(map[string]any)) {
	switch v := node.(type) {
	case map[string]any:
		fn(v)
		if content, ok := v["content"].([]any); ok {
			for _, child := range content {
				walkNodes(child, fn)
			}
		}
	case []any:
		for _, child := range v {
			walkNodes(child, fn)
		}
	}
}

func collectFormFields(t *testing.T, tree []any) []map[string]any {
	t.Helper()
	fields := []map[string]any{}
	walkNodes(tree, func(node map[string]any) {
		comp, _ := node["component"].(string)
		if comp != "VTextField" && comp != "VSwitch" {
			return
		}
		props, _ := node["props"].(map[string]any)
		if props == nil {
			return
		}
		if _, ok := props["model"]; !ok {
			return
		}
		fields = append(fields, map[string]any{
			"component": comp,
			"model":     props["model"],
			"label":     props["label"],
			"props":     props,
		})
	})
	return fields
}

func collectStrings(node any) []string {
	out := []string{}
	walkNodes(node, func(n map[string]any) {
		if t, ok := n["text"].(string); ok {
			out = append(out, t)
		}
		if props, ok := n["props"].(map[string]any); ok {
			for _, key := range []string{"label", "placeholder", "hint", "text", "title"} {
				if v, ok := props[key].(string); ok {
					out = append(out, v)
				}
			}
		}
	})
	return out
}

func TestFormTreeReplicatesUpstreamStructure(t *testing.T) {
	forumURL := "https://fengchao.chat"
	tree := buildFormTree(forumURL, formLogoURL)
	if len(tree) != 1 {
		t.Fatalf("get_form 应返回一个 VForm，实际=%d", len(tree))
	}
	form := tree[0].(map[string]any)
	if form["component"] != "VForm" {
		t.Fatalf("根组件=%v", form["component"])
	}
	fields := collectFormFields(t, tree)
	wantModels := []string{
		"enabled", "mp_push_enabled", "notify", "onlyonce", "update_info_now",
		"api_key",
		"webhook_enabled", "webhook_system_notification", "webhook_reply_notification",
		"webhook_private_message", "webhook_test_now", "webhook_public_url", "webhook_mp_api_key",
		"cron", "timed_update_cron", "mp_push_interval", "timed_update_enabled",
		"retry_count", "retry_interval", "timed_update_retry_count", "timed_update_retry_interval", "history_days",
		"use_proxy", "force_refresh",
	}
	if len(fields) != len(wantModels) {
		t.Fatalf("表单字段数=%d，期望=%d", len(fields), len(wantModels))
	}
	for i, want := range wantModels {
		if fields[i]["model"] != want {
			t.Errorf("第 %d 个字段 model=%v，期望 %s（字段顺序必须与上游一致）", i, fields[i]["model"], want)
		}
	}
	// 全部配置项（除隐藏的 instance_id）都在表单中。
	defaults := DefaultConfig().ToMap()
	fieldSet := map[string]bool{}
	for _, f := range fields {
		fieldSet[f["model"].(string)] = true
	}
	for key := range defaults {
		if key == "instance_id" {
			continue
		}
		if !fieldSet[key] {
			t.Errorf("配置项 %s 未出现在 get_form 中", key)
		}
	}
	if fieldSet["instance_id"] {
		t.Error("instance_id 是隐藏配置项，不应出现在表单中")
	}

	counts := map[string]int{}
	stringsSeen := map[string]bool{}
	walkNodes(tree, func(node map[string]any) {
		if c, ok := node["component"].(string); ok {
			counts[c]++
		}
	})
	for _, s := range collectStrings(tree) {
		stringsSeen[s] = true
	}
	if counts["VCard"] != 4 {
		t.Errorf("VCard 数量=%d，期望 4（hero + 3 个分区卡片）", counts["VCard"])
	}
	if counts["VExpansionPanels"] != 1 || counts["VExpansionPanel"] != 3 {
		t.Errorf("折叠面板数量异常: panels=%d panel=%d", counts["VExpansionPanels"], counts["VExpansionPanel"])
	}
	if counts["VAlert"] != 0 {
		t.Errorf("配置页不应有 VAlert，实际=%d", counts["VAlert"])
	}
	if counts["VBtn"] != 1 || counts["VImg"] != 1 {
		t.Errorf("hero 按钮/Logo 数量异常: btn=%d img=%d", counts["VBtn"], counts["VImg"])
	}
	if counts["VSwitch"] != 13 || counts["VTextField"] != 11 {
		t.Errorf("字段组件数量异常: switch=%d textfield=%d", counts["VSwitch"], counts["VTextField"])
	}

	// 分区标题、折叠面板标题与说明、提示文案、信息卡文案、占位符必须与上游一致。
	mustHave := []string{
		"基础设置", "API 接入", "论坛通知",
		"定时任务", "签到与 PT 人生数据的定时同步",
		"重试与记录", "失败重试策略与记录留存",
		"行为", "网络代理与一次性刷新",
		"启用蜂巢", "同步 PT 人生", "发送结果通知", "立即签到一次", "立即同步一次",
		"MP 专用 API Key", "粘贴论坛「隐秘的角落」生成的 Key", "用于蜂巢接口鉴权",
		"如何获取 API Key",
		"首次生成：论坛「隐秘的角落」；后续轮换：论坛「PT 人生」。Key 仅用于接口鉴权，不含登录密码，泄露后请及时轮换。",
		"当前论坛服务器仅支持 IPv4 回连。MoviePilot 公网域名必须有可用 A 记录；可以填写 HTTPS 非 443 端口，但纯 IPv6 地址无法接通。",
		"接收论坛通知", "保存后自动在论坛启用或关闭，无需手动填写 Webhook",
		"系统通知", "帖子与评论回复", "包含帖子回复、评论回复和私密回复，不包含私信", "私信",
		"发送测试通知", "保存后测试一次并自动复位",
		"MoviePilot 公网地址", "https://mp.example.com:端口",
		"仅支持可解析到 IPv4 的 HTTPS 地址；支持显式非 443 端口和固定路径前缀",
		"MoviePilot APIKEY", "填写 MoviePilot 主程序 APIKEY",
		"仅保存在本机，用于派生当前实例的 Webhook 密钥，不会发送给论坛",
		"签到时间", "30 8 * * *", "默认每日 08:30",
		"PT 人生同步时间", "0 3 * * *", "默认每日 03:00",
		"PT 人生推送间隔（天）", "PT 人生数据推送间隔：1-7 天，默认每 1 天推送一次。",
		"独立同步任务", "关闭后仅在签到时同步",
		"签到重试次数", "签到重试间隔（小时）", "同步重试次数", "同步重试间隔（小时）", "签到记录保留天数",
		"签到记录会展示在详情页的签到日历与历史列表中；超出保留天数的历史记录会被自动清理。",
		"使用系统代理", "目前仅支持国内出口 IP；代理通常会增加超时和故障点，建议保持关闭",
		"强制刷新论坛信息（一次性）", "保存后立即重新拉取身份、签到与圈子状态，执行后自动复位",
		"专注长期讨论与高质量交流", "蜂巢论坛出品", "· @madrays", "前往论坛",
	}
	for _, want := range mustHave {
		if !stringsSeen[want] {
			t.Errorf("配置页缺少上游文案: %q", want)
		}
	}

	// 字段属性核对。
	fieldByName := map[string]map[string]any{}
	for _, f := range fields {
		fieldByName[f["model"].(string)] = f["props"].(map[string]any)
	}
	apiKey := fieldByName["api_key"]
	if apiKey["type"] != "password" || apiKey["prepend-inner-icon"] != "mdi-key-variant" ||
		apiKey["hint"] != "用于蜂巢接口鉴权" || apiKey["persistent-hint"] != true ||
		apiKey["clearable"] != true || apiKey["autocomplete"] != "off" ||
		apiKey["variant"] != "outlined" || apiKey["density"] != "comfortable" {
		t.Errorf("api_key 字段属性异常: %#v", apiKey)
	}
	mpKey := fieldByName["webhook_mp_api_key"]
	if mpKey["type"] != "password" || mpKey["prepend-inner-icon"] != "mdi-shield-key-outline" ||
		mpKey["autocomplete"] != "off" || mpKey["clearable"] != true {
		t.Errorf("webhook_mp_api_key 字段属性异常: %#v", mpKey)
	}
	publicURL := fieldByName["webhook_public_url"]
	if publicURL["type"] != "url" || publicURL["prepend-inner-icon"] != "mdi-web" || publicURL["clearable"] != true {
		t.Errorf("webhook_public_url 字段属性异常: %#v", publicURL)
	}
	cron := fieldByName["cron"]
	if cron["placeholder"] != "30 8 * * *" || cron["persistent-hint"] != true || cron["variant"] != "outlined" {
		t.Errorf("cron 字段属性异常: %#v", cron)
	}
	pushInterval := fieldByName["mp_push_interval"]
	if pushInterval["type"] != "number" || pushInterval["min"] != 1 || pushInterval["max"] != 7 {
		t.Errorf("mp_push_interval 属性异常: %#v", pushInterval)
	}
	retryCount := fieldByName["retry_count"]
	if retryCount["min"] != 0 || retryCount["max"] != 10 {
		t.Errorf("retry_count 范围异常: %#v", retryCount)
	}
	historyDays := fieldByName["history_days"]
	if historyDays["min"] != 1 || historyDays["max"] != 3650 {
		t.Errorf("history_days 范围异常: %#v", historyDays)
	}
	for _, name := range []string{"enabled", "onlyonce", "update_info_now"} {
		if fieldByName[name]["hide-details"] != true {
			t.Errorf("%s 无 hint 的开关应带 hide-details", name)
		}
	}
	if fieldByName["webhook_enabled"]["persistent-hint"] != true || fieldByName["webhook_enabled"]["color"] != "#14b8a6" {
		t.Errorf("webhook_enabled 属性异常: %#v", fieldByName["webhook_enabled"])
	}

	// 定时/重试面板内字段布局：VRow 内 VCol 的 md 栅格与上游一致。
	mdByModel := map[string]any{}
	var findCols func(nodes []any, parentMD any)
	findCols = func(nodes []any, parentMD any) {
		if nodes == nil {
			return
		}
		for _, raw := range nodes {
			node, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			props, _ := node["props"].(map[string]any)
			if node["component"] == "VCol" {
				if cnt, ok := node["content"].([]any); ok {
					walkNodes(cnt, func(n map[string]any) {
						if p, ok := n["props"].(map[string]any); ok {
							if model, ok := p["model"].(string); ok {
								mdByModel[model] = props["md"]
							}
						}
					})
				}
			}
			if c, ok := node["content"].([]any); ok {
				findCols(c, parentMD)
			}
		}
	}
	findCols(form["content"].([]any), nil)
	mdChecks := map[string]any{
		"enabled": 4, "mp_push_enabled": 4, "notify": 4, "onlyonce": 4, "update_info_now": 4,
		"api_key": nil, "webhook_public_url": 6, "webhook_mp_api_key": 6,
		"webhook_enabled": 4, "webhook_system_notification": 4, "webhook_reply_notification": 4,
		"webhook_private_message": 4, "webhook_test_now": 4,
		"cron": 4, "timed_update_cron": 4, "mp_push_interval": 4,
		"timed_update_enabled": 4,
		"retry_count":          6, "retry_interval": 6,
		"timed_update_retry_count": 4, "timed_update_retry_interval": 4, "history_days": 4,
		"use_proxy": 6, "force_refresh": 6,
	}
	for model, wantMD := range mdChecks {
		if got := mdByModel[model]; got != wantMD {
			t.Errorf("字段 %s 的 VCol md=%v，期望 %v", model, got, wantMD)
		}
	}

	// hero 与按钮链接。
	hero := form["content"].([]any)[0].(map[string]any)
	if hero["component"] != "VCard" {
		t.Errorf("hero 组件类型异常: %v", hero["component"])
	}
	var heroBtn map[string]any
	var heroImg map[string]any
	walkNodes(hero, func(n map[string]any) {
		switch n["component"] {
		case "VBtn":
			heroBtn = n
		case "VImg":
			heroImg = n
		}
	})
	if heroBtn == nil || heroImg == nil {
		t.Fatal("hero 缺少 VBtn 或 VImg")
	}
	btnProps := heroBtn["props"].(map[string]any)
	if btnProps["href"] != forumURL || btnProps["target"] != "_blank" || btnProps["rel"] != "noopener" ||
		btnProps["prepend-icon"] != "mdi-open-in-new" || heroBtn["text"] != "前往论坛" {
		t.Errorf("hero 按钮属性异常: %#v", heroBtn)
	}
	imgProps := heroImg["props"].(map[string]any)
	if imgProps["src"] != formLogoURL || imgProps["width"] != 146 || imgProps["height"] != 40 || imgProps["contain"] != true {
		t.Errorf("hero Logo 属性异常: %#v", imgProps)
	}

	// 信息卡颜色/边框样式抽查（rgba 生成函数）。
	infoCard := func() map[string]any {
		var found map[string]any
		walkNodes(tree, func(n map[string]any) {
			if found != nil {
				return
			}
			props, _ := n["props"].(map[string]any)
			if props == nil {
				return
			}
			style, _ := props["style"].(string)
			if strings.Contains(style, "rgba(14, 165, 233, 0.08)") {
				found = n
			}
		})
		return found
	}()
	if infoCard == nil {
		t.Error("未找到论坛通知信息卡（rgba(14, 165, 233, 0.08)）")
	}
	if got := rgbaHex("#0ea5e9", "0.12"); got != "rgba(14, 165, 233, 0.12)" {
		t.Errorf("rgbaHex=%q", got)
	}
	forumSection := form["content"].([]any)[3].(map[string]any)
	if forumSection["component"] != "VCard" {
		t.Errorf("第 4 个分区应为论坛通知 VCard: %v", forumSection["component"])
	}
}
