package main

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestConfigNormalize(t *testing.T) {
	if got := defaultConfig(); !reflect.DeepEqual(got, mustConfig(t, nil)) {
		t.Fatalf("空配置应与默认配置一致: %+v", got)
	}

	cfg := mustConfig(t, map[string]any{
		"enabled":              "true",
		"server":               "https://api.chuckfang.com///",
		"nickname":             "  bob  ",
		"card_width":           "300",
		"rich_width":           10,
		"body_font_size":       50,
		"html_height":          -5,
		"msgtypes":             []any{"资源下载", "下载", "不存在的类型", "资源下载", "插件"},
		"render_mode":          "RICH",
		"layout_mode":          "Side",
		"request_timeout":      999,
		"include_directed":     1,
		"unknown_future_field": "ignored",
	})
	if !cfg.Enabled || cfg.Server != "https://api.chuckfang.com" || cfg.Nickname != "bob" {
		t.Errorf("基础字段规范化异常: %+v", cfg)
	}
	if cfg.CardWidth != 300 || cfg.RichWidth != 70 || cfg.BodyFontSize != 20 || cfg.HTMLHeight != 0 {
		t.Errorf("数值裁剪异常: %+v", cfg)
	}
	if cfg.RequestTimeout != 30 || !cfg.IncludeDirected {
		t.Errorf("范围裁剪异常: %+v", cfg)
	}
	if strings.Join(cfg.MsgTypes, ",") != "资源下载,插件" {
		t.Errorf("消息类型规范化异常: %v", cfg.MsgTypes)
	}
	if cfg.RenderMode != "rich" || cfg.LayoutMode != "auto" {
		t.Errorf("枚举规范化异常: %+v", cfg)
	}
	if got := mustConfig(t, map[string]any{"msgtypes": "订阅, 站点，下载"}); strings.Join(got.MsgTypes, ",") != "资源下载,订阅,站点" {
		t.Errorf("字符串多选异常: %+v", got)
	}
	if got := mustConfig(t, map[string]any{"card_width": 0, "request_timeout": 0}); got.CardWidth != 260 || got.RequestTimeout != 10 {
		t.Errorf("空数值应回默认值: %+v", got)
	}

	bad := []map[string]any{
		{"nickname": "a/b"},
		{"nickname": `a\b`},
		{"nickname": ".."},
		{"nickname": "bad\x01"},
		{"server": "ftp://api.chuckfang.com"},
		{"server": "https://user:pass@api.chuckfang.com"},
		{"server": "https://api.chuckfang.com?x=1"},
		{"server": "not a url"},
		{"icon_url": "javascript:alert(1)"},
	}
	for _, m := range bad {
		if _, err := configFromMap(m); err == nil {
			t.Errorf("configFromMap(%v) 应返回错误", m)
		}
	}
}

func configKeys(t *testing.T) []string {
	t.Helper()
	m := defaultConfig().ToMap()
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func TestConfigMapMatchesUIFields(t *testing.T) {
	mapKeys := configKeys(t)
	fieldKeys := make([]string, 0)
	seen := map[string]bool{}
	for _, f := range configFieldSpecs() {
		if seen[f.Key] {
			t.Errorf("重复的配置字段 key: %s", f.Key)
		}
		seen[f.Key] = true
		fieldKeys = append(fieldKeys, f.Key)
	}
	sort.Strings(fieldKeys)
	if !reflect.DeepEqual(mapKeys, fieldKeys) {
		t.Fatalf("Config.ToMap 键集合与 UI 表单字段不一致\n map: %v\n  ui: %v", mapKeys, fieldKeys)
	}
	// 每个配置键必须恰好出现在一个分组中，且分组内没有未知键
	planned := map[string]int{}
	for _, plan := range configSectionPlan {
		for _, k := range plan.Keys {
			planned[k]++
			if !seen[k] {
				t.Errorf("分组 %s 引用了不存在的字段 %s", plan.ID, k)
			}
		}
	}
	for _, k := range fieldKeys {
		if planned[k] != 1 {
			t.Errorf("字段 %s 应恰好出现在一个分组中，实际 %d 次", k, planned[k])
		}
	}
	// 默认值类型必须与 Config 字段类型兼容
	for _, f := range configFieldSpecs() {
		if f.Key == "use_proxy" {
			t.Fatalf("use_proxy must be removed from config schema")
		}
		if f.Key == "msgtypes" {
			if _, ok := f.Default.([]string); !ok {
				t.Errorf("msgtypes 默认值应为 []string")
			}
			continue
		}
		if f.Default == nil {
			t.Errorf("字段 %s 缺少默认值", f.Key)
		}
	}
}

func TestManifestFileAndBuiltin(t *testing.T) {
	m, err := pluginsdk.LoadManifestFile("manifest.yaml")
	if err != nil {
		t.Fatalf("manifest.yaml 校验失败: %v", err)
	}
	if m.ID != manifestID || m.Version != pluginVer || m.Runtime != pluginsdk.RuntimeBinary || m.Binary != "meowmsg" {
		t.Fatalf("manifest 基本信息不符: id=%s ver=%s runtime=%s binary=%s", m.ID, m.Version, m.Runtime, m.Binary)
	}
	if m.StorageNamespace != manifestID || m.UI.Mode != pluginsdk.RenderModeHybrid || m.UI.IframeEntry != "ui/index.html" || m.UI.MountProtocol != "iframe" {
		t.Fatalf("命名空间/UI 模式异常: %s %s entry=%s mount=%s", m.StorageNamespace, m.UI.Mode, m.UI.IframeEntry, m.UI.MountProtocol)
	}
	for _, perm := range m.Permissions {
		if !pluginsdk.IsValidPermission(perm) {
			t.Errorf("非法权限: %s", perm)
		}
	}
	wantPerms := []string{"config:read", "config:write", "kv:read", "kv:write", "notify:read", "metadata:read", "net:fetch", "ui:esm"}
	for _, want := range wantPerms {
		if !m.HasPermission(want) {
			t.Errorf("manifest 缺少权限 %s", want)
		}
	}
	for _, ev := range m.Events {
		if !pluginsdk.IsKnownPluginEvent(ev) {
			t.Errorf("未知事件: %s", ev)
		}
	}
	wantEvents := []string{pluginsdk.EventNoticeMessage, pluginsdk.EventTransferComplete, pluginsdk.EventSubscribeMatched, pluginsdk.EventSubscribeAdded, pluginsdk.EventSubscribeComplete, pluginsdk.EventDownloadAdded, pluginsdk.EventMediaScraped}
	for _, want := range wantEvents {
		found := false
		for _, ev := range m.Events {
			if ev == want {
				found = true
			}
		}
		if !found {
			t.Errorf("manifest 缺少事件 %s", want)
		}
	}
	// 上游 MeoW 2.13.0 没有导出、工作流、MCP 与定时任务入口，清单中不应再声明
	if len(m.Exports) != 0 || len(m.WorkflowActions) != 0 || len(m.MCPTools) != 0 || len(m.CronJobs) != 0 {
		t.Errorf("manifest 不应再声明导出/工作流/MCP/定时任务: exports=%v wf=%v mcp=%v cron=%v", m.Exports, m.WorkflowActions, m.MCPTools, m.CronJobs)
	}
	if m.HasPermission("notify:send") {
		t.Errorf("manifest 不应再申请 notify:send 权限")
	}
	if !m.HTTPProxy.Enabled || m.HTTPProxy.MaxBodyMB != 8 || m.HTTPProxy.MaxConcurrency != 4 {
		t.Fatalf("manifest http_proxy 配置异常: %+v", m.HTTPProxy)
	}

	p := newPlugin()
	pm := p.Manifest()
	if pm.ID != m.ID || pm.Version != m.Version || len(pm.CronJobs) != len(m.CronJobs) || len(pm.Events) != len(m.Events) {
		t.Fatalf("Plugin.Manifest() 应与 manifest.yaml 一致: %+v", pm)
	}
	builtin := builtinManifest()
	if builtin.ID != m.ID || builtin.Version != m.Version || len(builtin.Permissions) != len(m.Permissions) || len(builtin.Events) != len(m.Events) || builtin.Binary != m.Binary || builtin.HTTPProxy.Enabled != m.HTTPProxy.Enabled || builtin.HTTPProxy.MaxBodyMB != m.HTTPProxy.MaxBodyMB || builtin.HTTPProxy.MaxConcurrency != m.HTTPProxy.MaxConcurrency {
		t.Fatalf("内置清单与 manifest.yaml 不一致: %+v", builtin)
	}
	// 内置清单也必须通过同样校验
	raw, _ := json.Marshal(builtin)
	var round pluginsdk.Manifest
	if err := json.Unmarshal(raw, &round); err != nil {
		t.Fatal(err)
	}
}

func TestPluginInitWithNilHostAndStop(t *testing.T) {
	p := newPlugin()
	resp, err := p.Init(context.Background(), nil, pluginsdk.InitRequest{
		PluginID: manifestID, HostFeatures: []string{pluginsdk.HostFeatureNetFetch, pluginsdk.HostFeatureCapabilitiesEndpoint},
	})
	if err != nil || resp == nil || !resp.OK {
		t.Fatalf("Init 失败: resp=%+v err=%v", resp, err)
	}
	if resp.Enabled {
		t.Fatalf("默认配置应处于禁用态")
	}
	if len(resp.CronJobs) != 0 {
		t.Fatalf("Init 不应再返回定时任务: %+v", resp.CronJobs)
	}
	if !p.capsKnown || !p.hasFeature(pluginsdk.HostFeatureNetFetch) {
		t.Fatalf("应使用 InitRequest.HostFeatures 作为能力回退: capsKnown=%v", p.capsKnown)
	}
	// 无宿主客户端时应被明确拦截而不是解引用空指针
	if reason := p.capabilityBlockReason(); !strings.Contains(reason, "宿主未初始化") {
		t.Fatalf("nil 宿主应给出明确拦截原因: %q", reason)
	}
	// 推送入口在无宿主时也应优雅失败
	if out := okJSON(t, p.HandleAction(context.Background(), actionReq("/config", "POST", map[string]any{"enabled": true, "nickname": "x"}))); out["success"] != false || !strings.Contains(out["message"].(string), "宿主未初始化") {
		t.Fatalf("nil 宿主保存配置应失败: %v", out)
	}
	enabled, nav, crons := p.RuntimeStatus(context.Background())
	if enabled || nav != nil || len(crons) != 0 {
		t.Fatalf("RuntimeStatus 异常: %v %v %v", enabled, nav, crons)
	}

	p2 := newPlugin()
	resp2, err := p2.Init(context.Background(), nil, pluginsdk.InitRequest{Config: map[string]any{"enabled": true, "nickname": "neo", "server": "https://api.chuckfang.com"}})
	if err != nil || resp2 == nil || !resp2.OK || !resp2.Enabled {
		t.Fatalf("启用配置 Init 异常: %+v %v", resp2, err)
	}
	if enabled, _, _ := p2.RuntimeStatus(context.Background()); !enabled {
		t.Fatalf("RuntimeStatus 应返回启用态")
	}

	// 已保存配置非法时回退默认配置且仍可启动
	p3 := newPlugin()
	resp3, err := p3.Init(context.Background(), nil, pluginsdk.InitRequest{Config: map[string]any{"enabled": true, "nickname": "a/b"}})
	if err != nil || resp3 == nil || !resp3.OK || resp3.Enabled {
		t.Fatalf("非法配置应回退默认: %+v %v", resp3, err)
	}

	done := make(chan struct{})
	go func() {
		_ = p.Stop(context.Background())
		_ = p2.Stop(context.Background())
		_ = p3.Stop(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("Stop 超时")
	}
}

func schemaActionPaths(s *pluginsdk.UISchema) map[string]bool {
	out := map[string]bool{}
	for _, a := range s.HeaderActions {
		out[a.Action] = true
	}
	for _, tab := range s.Tabs {
		for _, sec := range tab.Sections {
			if sec.DataAction != "" {
				out[sec.DataAction] = true
			}
			if sec.SubmitAction != "" {
				out[sec.SubmitAction] = true
			}
			for _, a := range sec.Actions {
				out[a.Action] = true
			}
		}
	}
	return out
}

func TestUISchemaComplete(t *testing.T) {
	now, _ := fixedClock(t)
	p, _ := newReadyPlugin(t, nil, now)
	card := buildCard(p.config(), RenderInput{Title: "T", Text: "hello", Category: "插件"})
	_ = p.store.RecordDelivery(context.Background(), card, pushOutcome{OK: true, Tier: "full", Mode: "纯文本", Detail: "OK"})

	schema, err := p.UISchema(context.Background())
	if err != nil || schema == nil {
		t.Fatalf("UISchema 失败: %v", err)
	}
	if _, err := json.Marshal(schema); err != nil {
		t.Fatalf("UISchema 无法序列化: %v", err)
	}
	if schema.SchemaVersion != pluginsdk.UISchemaVersion || schema.PluginID != manifestID || schema.RenderMode != pluginsdk.RenderModeJSONSchema {
		t.Fatalf("Schema 元信息异常: %+v", schema)
	}
	if len(schema.KPIs) != 4 {
		t.Fatalf("应有 4 个 KPI，得到 %d", len(schema.KPIs))
	}
	kpiByID := map[string]pluginsdk.KPICard{}
	for _, k := range schema.KPIs {
		kpiByID[k.ID] = k
		if k.Label == "" || k.Value == "" {
			t.Errorf("KPI %s 缺少文案: %+v", k.ID, k)
		}
	}
	if kpiByID["today"].Value != "1" || !strings.Contains(kpiByID["today"].Hint, "累计 1 次") {
		t.Errorf("today KPI 异常: %+v", kpiByID["today"])
	}
	if kpiByID["rate"].Value != "100%" || kpiByID["rate"].Tone != "success" {
		t.Errorf("rate KPI 异常: %+v", kpiByID["rate"])
	}
	if kpiByID["failed"].Value != "0" || kpiByID["last"].Value != "2026-12-26 10:00:00" {
		t.Errorf("failed/last KPI 异常: %+v %+v", kpiByID["failed"], kpiByID["last"])
	}

	tabIDs := make([]string, 0, len(schema.Tabs))
	for _, tab := range schema.Tabs {
		tabIDs = append(tabIDs, tab.ID)
		if len(tab.Sections) == 0 {
			t.Errorf("标签页 %s 没有区块", tab.ID)
		}
	}
	if strings.Join(tabIDs, ",") != "overview,config,history,send,logs" {
		t.Fatalf("标签页异常: %v", tabIDs)
	}

	known := map[string]bool{}
	for _, a := range knownActions {
		known[a] = true
	}
	used := schemaActionPaths(schema)
	for act := range used {
		if !known[act] {
			t.Errorf("UISchema 引用了未实现的动作: %s", act)
		}
	}
	for _, required := range []string{"/config", "/test", "/history", "/history/clear", "/history/clear/confirm", "/history/clear/cancel", "/send"} {
		if !used[required] {
			t.Errorf("UISchema 缺少动作入口: %s", required)
		}
	}

	// 表单字段：配置键全覆盖 + 手动发送字段独立命名（避免与配置键冲突）
	configKeysSeen := map[string]bool{}
	fieldTypes := map[string]int{}
	hasLog := false
	for _, tab := range schema.Tabs {
		for _, sec := range tab.Sections {
			fieldTypes[string(sec.Kind)]++
			if sec.Kind == pluginsdk.SectionKindLogStream && sec.LogScope == "plugin:"+manifestID {
				hasLog = true
			}
			if sec.Kind != pluginsdk.SectionKindForm {
				continue
			}
			for _, f := range sec.Fields {
				if strings.HasPrefix(f.Key, "send_") {
					continue
				}
				if tab.ID != "config" {
					t.Errorf("非配置页出现了配置字段 %s", f.Key)
				}
				if configKeysSeen[f.Key] {
					t.Errorf("配置字段 %s 重复出现", f.Key)
				}
				configKeysSeen[f.Key] = true
				switch f.Type {
				case "text", "textarea", "number", "boolean", "select", "multiselect", "tags", "password", "cron", "regex":
				default:
					t.Errorf("字段 %s 使用了宿主不支持的类型 %q", f.Key, f.Type)
				}
				if f.Type == "select" || f.Type == "multiselect" {
					if len(f.Options) == 0 {
						t.Errorf("字段 %s 缺少选项", f.Key)
					}
					for _, o := range f.Options {
						if o.Label == "" {
							t.Errorf("字段 %s 存在空标签选项", f.Key)
						}
					}
				}
			}
		}
	}
	if len(configKeysSeen) != len(configKeys(t)) {
		var missing []string
		for _, k := range configKeys(t) {
			if !configKeysSeen[k] {
				missing = append(missing, k)
			}
		}
		t.Fatalf("UISchema 配置字段未完整覆盖，缺少: %v", missing)
	}
	if !hasLog {
		t.Errorf("缺少运行日志区块")
	}
	if fieldTypes[string(pluginsdk.SectionKindAlert)] == 0 || fieldTypes[string(pluginsdk.SectionKindDataTable)] < 1 || fieldTypes[string(pluginsdk.SectionKindActionBar)] == 0 {
		t.Errorf("区块类型不完整: %v", fieldTypes)
	}

	// 手动发送表单字段键全部以 send_ 开头，且含 select 选项非空
	sendFieldCount := 0
	for _, tab := range schema.Tabs {
		if tab.ID != "send" {
			continue
		}
		for _, sec := range tab.Sections {
			if sec.Kind != pluginsdk.SectionKindForm {
				continue
			}
			if sec.SubmitAction != "/send" {
				t.Errorf("手动发送表单提交路径应为 /send: %s", sec.SubmitAction)
			}
			for _, f := range sec.Fields {
				sendFieldCount++
				if !strings.HasPrefix(f.Key, "send_") {
					t.Errorf("手动发送字段应以 send_ 前缀: %s", f.Key)
				}
				if f.Type == "select" {
					for _, o := range f.Options {
						if o.Value == "" {
							t.Errorf("select 字段 %s 不应有空字符串选项值（Radix Select 限制）", f.Key)
						}
					}
				}
			}
		}
	}
	if sendFieldCount < 8 {
		t.Errorf("手动发送表单字段过少: %d", sendFieldCount)
	}

	// 未就绪时给出告警；待确认清空时出现提示区块
	p2 := newPlugin()
	s2, _ := p2.UISchema(context.Background())
	if s2.KPIs[0].Value != "0" {
		t.Errorf("未启用时今日推送应为 0: %+v", s2.KPIs[0])
	}
	foundWarn := false
	for _, sec := range s2.Tabs[0].Sections {
		if sec.Kind == pluginsdk.SectionKindAlert && sec.Tone == "warning" && strings.Contains(sec.Description, "未启用") {
			foundWarn = true
		}
	}
	if !foundWarn {
		t.Errorf("未启用时应显示告警区块")
	}

	if _, err := p.store.RequestClear(context.Background()); err != nil {
		t.Fatal(err)
	}
	s3, _ := p.UISchema(context.Background())
	foundPending := false
	for _, tab := range s3.Tabs {
		for _, sec := range tab.Sections {
			if sec.ID == "pending_clear" && strings.Contains(sec.Description, "1 条") {
				foundPending = true
			}
		}
	}
	if !foundPending {
		t.Errorf("登记清空后 UISchema 应显示待确认提示")
	}
}

func TestConfigActions(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()

	t.Run("get and save", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		resp := p.HandleAction(ctx, actionReq("/config", "GET", nil))
		out := okJSON(t, resp)
		if out["success"] != true {
			t.Fatalf("GET /config 失败: %v", out)
		}
		data := out["data"].(map[string]any)
		if data["nickname"] != "tester" || data["render_mode"] != "auto" || len(data) != len(configKeys(t)) {
			t.Fatalf("GET /config 载荷异常: %v", data)
		}

		payload := map[string]any{}
		for k, v := range data {
			payload[k] = v
		}
		payload["nickname"] = "newbie"
		payload["render_mode"] = "rich"
		delete(payload, "card_width")
		out = okJSON(t, p.HandleAction(ctx, actionReq("/config", "POST", payload)))
		if out["success"] != true || !strings.Contains(out["message"].(string), "配置已保存") {
			t.Fatalf("POST /config 失败: %v", out)
		}
		if host.saveCount != 1 {
			t.Fatalf("ConfigSave 调用次数 = %d", host.saveCount)
		}
		if host.savedConfig["nickname"] != "newbie" || host.savedConfig["render_mode"] != "rich" || host.savedConfig["card_width"] != 260 {
			t.Fatalf("持久化配置异常: %v", host.savedConfig)
		}
		if p.config().Nickname != "newbie" || p.config().RenderMode != "rich" || p.config().CardWidth != 260 {
			t.Fatalf("内存配置未更新: %+v", p.config())
		}
		if host.fetchCount() != 0 {
			t.Fatalf("未勾选 test_on_save 不应发送测试")
		}
	})

	t.Run("partial iframe save preserves hidden config", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{
			"notice_enabled": false, "event_transfer": false, "request_timeout": 24, "enrich_metadata": false, "use_proxy": true,
		}, now)
		out := okJSON(t, p.HandleAction(ctx, actionReq("/config", "POST", map[string]any{
			"enabled": true, "server": "https://api.chuckfang.com", "nickname": "tester", "render_mode": "rich",
		})))
		if out["success"] != true {
			t.Fatalf("partial save failed: %v", out)
		}
		cfg := p.config()
		if cfg.NoticeEnabled || cfg.EventTransfer || cfg.RequestTimeout != 24 || cfg.EnrichMetadata {
			t.Fatalf("隐藏字段被静默重置: %+v", cfg)
		}
		if c, ok := host.savedConfig["notice_enabled"].(bool); !ok || c {
			t.Fatalf("notice_enabled 持久化被重置: %v", host.savedConfig["notice_enabled"])
		}
		if _, stale := host.savedConfig["use_proxy"]; stale {
			t.Fatalf("removed use_proxy must not be persisted after partial save")
		}
		var gotTimeout int64
		switch x := host.savedConfig["request_timeout"].(type) {
		case int:
			gotTimeout = int64(x)
		case float64:
			gotTimeout = int64(x)
		}
		if gotTimeout != 24 {
			t.Fatalf("request_timeout 持久化被重置: %v", host.savedConfig["request_timeout"])
		}
	})

	t.Run("invalid save keeps old config", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		out := okJSON(t, p.HandleAction(ctx, actionReq("/config", "POST", map[string]any{"enabled": true, "nickname": "a/b"})))
		if out["success"] != false || !strings.Contains(out["message"].(string), "昵称") {
			t.Fatalf("非法昵称应拒绝保存: %v", out)
		}
		if host.saveCount != 0 || p.config().Nickname != "tester" {
			t.Fatalf("非法配置不应落库或覆盖内存")
		}
		out = okJSON(t, p.HandleAction(ctx, actionReq("/config", "POST", "")))
		if out["success"] != false || !strings.Contains(out["message"].(string), "配置内容为空") {
			t.Fatalf("空请求应失败: %v", out)
		}
		out = okJSON(t, p.HandleAction(ctx, actionReq("/config", "POST", "{")))
		if out["success"] != false || !strings.Contains(out["message"].(string), "配置格式错误") {
			t.Fatalf("非法 JSON 应失败: %v", out)
		}
	})

	t.Run("save with test_on_save sends test card and resets flag", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		out := okJSON(t, p.HandleAction(ctx, actionReq("/config", "POST", map[string]any{
			"enabled": true, "server": "https://api.chuckfang.com", "nickname": "tester", "test_on_save": true,
		})))
		if out["success"] != true || !strings.Contains(out["message"].(string), "测试通知") || !strings.Contains(out["message"].(string), "已受理") {
			t.Fatalf("保存并测试失败: %v", out)
		}
		if host.saveCount != 1 || host.savedConfig["test_on_save"] != false || p.config().TestOnSave {
			t.Fatalf("test_on_save 应自动复位: saved=%v cfg=%+v", host.savedConfig["test_on_save"], p.config())
		}
		if host.fetchCount() != 1 {
			t.Fatalf("应发送 1 条测试通知，得到 %d", host.fetchCount())
		}
		req := host.lastFetch()
		if !strings.Contains(req.URL, "msgType=html") {
			t.Fatalf("测试卡片应为 HTML: %s", req.URL)
		}
		var body map[string]any
		_ = json.Unmarshal([]byte(req.Body), &body)
		if body["title"] != "MoviePilot 图文排版测试" || body["category"] != "插件" {
			t.Fatalf("测试卡片标题/分类异常: %v", body)
		}
		msg, _ := body["msg"].(string)
		if !strings.Contains(msg, "<table>") || !strings.Contains(msg, "<th>状态</th><td>已整理到媒体库</td>") || !strings.Contains(msg, "查看示例文件名") || !strings.Contains(msg, "<details") {
			t.Fatalf("测试卡片应包含字段表格与折叠详情: %s", msg)
		}
		h, st, _ := p.store.Snapshot()
		if len(h) != 1 || !h[0].OK || st.Success != 1 {
			t.Fatalf("测试推送应计入统计: %+v %+v", h, st)
		}
	})

	t.Run("test_on_save without ready config explains", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		out := okJSON(t, p.HandleAction(ctx, actionReq("/config", "POST", map[string]any{"enabled": true, "nickname": "", "test_on_save": true})))
		if out["success"] != true || !strings.Contains(out["message"].(string), "未发送测试通知") || host.fetchCount() != 0 {
			t.Fatalf("未就绪时保存行为异常: %v fetch=%d", out, host.fetchCount())
		}
		if p.config().TestOnSave {
			t.Fatalf("test_on_save 仍应复位")
		}
	})

	t.Run("test_on_save failure returns fail but keeps config", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		host.fetchFn = func(pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
			return &pluginsdk.NetFetchResponse{StatusCode: 404, Body: "no device"}, nil
		}
		out := okJSON(t, p.HandleAction(ctx, actionReq("/config", "POST", map[string]any{"enabled": true, "nickname": "tester", "test_on_save": true})))
		if out["success"] != false || !strings.Contains(out["message"].(string), "配置已保存") || !strings.Contains(out["message"].(string), "昵称及设备注册") {
			t.Fatalf("测试失败响应异常: %v", out)
		}
		if host.saveCount != 1 || p.config().Nickname != "tester" {
			t.Fatalf("配置应先落库: %d %+v", host.saveCount, p.config())
		}
	})

	t.Run("ui form roundtrip posts all fields", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		schema, _ := p.UISchema(ctx)
		formData := okJSON(t, p.HandleAction(ctx, actionReq("/config", "GET", nil)))["data"].(map[string]any)
		payload := map[string]any{}
		for _, tab := range schema.Tabs {
			for _, sec := range tab.Sections {
				if sec.Kind != pluginsdk.SectionKindForm || sec.DataAction != "/config" {
					continue
				}
				for _, f := range sec.Fields {
					if v, ok := formData[f.Key]; ok {
						payload[f.Key] = v
					} else if f.Default != nil {
						payload[f.Key] = f.Default
					}
				}
			}
		}
		if len(payload) != len(configKeys(t)) {
			t.Fatalf("表单构造载荷键数 = %d, want %d", len(payload), len(configKeys(t)))
		}
		out := okJSON(t, p.HandleAction(ctx, actionReq("/config", "POST", payload)))
		if out["success"] != true {
			t.Fatalf("表单回传保存失败: %v", out)
		}
		if host.savedConfig["nickname"] != "tester" || host.savedConfig["enabled"] != true {
			t.Fatalf("表单回传保存内容异常: %v", host.savedConfig)
		}
		if _, stale := host.savedConfig["use_proxy"]; stale {
			t.Fatalf("removed use_proxy must not be persisted")
		}
	})
}

func TestSendActions(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()

	t.Run("rich html with image and link", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		out := okJSON(t, p.HandleAction(ctx, actionReq("/send", "POST", map[string]any{
			"title": "入库完成", "text": "已入库 2 个文件", "rich_message": "<p><b>入库完成</b></p><table><tr><th>类别</th><td>国漫</td></tr></table><script>x</script>", "rich_message_format": "html",
			"image": "https://image.tmdb.org/t/p/w500/a.jpg", "link": "https://www.themoviedb.org/tv/1", "category": "整理入库",
		})))
		if out["success"] != true || !strings.Contains(out["message"].(string), "MeoW 已受理") {
			t.Fatalf("/send 失败: %v", out)
		}
		data := out["data"].(map[string]any)
		if data["ok"] != true || data["tier"] != "full" || data["mode"] != "左图右文" {
			t.Fatalf("/send 返回数据异常: %v", data)
		}
		req := host.lastFetch()
		if !strings.Contains(req.URL, "msgType=html") || !strings.Contains(req.URL, "htmlHeight=") {
			t.Fatalf("富文本请求应带 HTML 参数: %s", req.URL)
		}
		var body map[string]any
		_ = json.Unmarshal([]byte(req.Body), &body)
		msg, _ := body["msg"].(string)
		if body["title"] != "入库完成" || body["url"] != "https://www.themoviedb.org/tv/1" || body["category"] != "整理入库" || !strings.Contains(msg, "https://image.tmdb.org/t/p/w500/a.jpg") || strings.Contains(msg, "script") || !strings.Contains(msg, "<b>入库完成</b>") {
			t.Fatalf("请求体异常: %v", body)
		}
	})

	t.Run("minimal payload uses defaults", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		out := okJSON(t, p.HandleAction(ctx, actionReq("/send", "POST", map[string]any{"title": "Hi"})))
		if out["success"] != true {
			t.Fatalf("/send 失败: %v", out)
		}
		var body map[string]any
		_ = json.Unmarshal([]byte(host.lastFetch().Body), &body)
		if body["title"] != "Hi" || body["msg"] != "Hi" || body["category"] != DefaultCategory {
			t.Fatalf("请求体异常: %v", body)
		}
	})

	t.Run("validation errors", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		out := okJSON(t, p.HandleAction(ctx, actionReq("/send", "POST", map[string]any{})))
		if out["success"] != false || !strings.Contains(out["message"].(string), "没有可发送的通知内容") {
			t.Fatalf("空内容应失败: %v", out)
		}
		out = okJSON(t, p.HandleAction(ctx, actionReq("/send", "POST", map[string]any{"title": "x", "render_mode": "weird"})))
		if out["success"] != false || !strings.Contains(out["message"].(string), "render_mode") {
			t.Fatalf("非法 render_mode 应失败: %v", out)
		}
		out = okJSON(t, p.HandleAction(ctx, actionReq("/send", "POST", map[string]any{"title": "x", "layout_mode": "top"})))
		if out["success"] != false || !strings.Contains(out["message"].(string), "layout_mode") {
			t.Fatalf("非法 layout_mode 应失败: %v", out)
		}
		out = okJSON(t, p.HandleAction(ctx, actionReq("/send", "POST", "not json")))
		if out["success"] != false || !strings.Contains(out["message"].(string), "请求格式错误") {
			t.Fatalf("非法 JSON 应失败: %v", out)
		}
		out = okJSON(t, p.HandleAction(ctx, actionReq("/send", "POST", "")))
		if out["success"] != false || host.fetchCount() != 0 {
			t.Fatalf("无请求体不应发送: %v", out)
		}
	})

	t.Run("disabled plugin refuses send and test", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{"enabled": false}, now)
		out := okJSON(t, p.HandleAction(ctx, actionReq("/send", "POST", map[string]any{"title": "x", "text": "y"})))
		if out["success"] != false || !strings.Contains(out["message"].(string), "未启用") {
			t.Fatalf("禁用时应拒绝 /send: %v", out)
		}
		out = okJSON(t, p.HandleAction(ctx, actionReq("/test", "POST", nil)))
		if out["success"] != false || !strings.Contains(out["message"].(string), "未启用") || host.fetchCount() != 0 {
			t.Fatalf("禁用时应拒绝 /test: %v", out)
		}
	})

	t.Run("missing nickname blocks test with clear reason", func(t *testing.T) {
		ov := baseOverrides()
		ov["nickname"] = ""
		p, _ := newReadyPlugin(t, ov, now)
		out := okJSON(t, p.HandleAction(ctx, actionReq("/test", "POST", nil)))
		if out["success"] != false || !strings.Contains(out["message"].(string), "未配置 MeoW 昵称") {
			t.Fatalf("缺少昵称提示异常: %v", out)
		}
	})

	t.Run("http image is dropped and render overrides apply", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		out := okJSON(t, p.HandleAction(ctx, actionReq("/send", "POST", map[string]any{"title": "T", "text": "正文", "image": "http://insecure.example.com/a.jpg"})))
		if out["success"] != true {
			t.Fatalf("/send 失败: %v", out)
		}
		if host.lastFetch().URL != "https://api.chuckfang.com/tester" {
			t.Fatalf("HTTP 图片被丢弃后应为纯文本请求: %s", host.lastFetch().URL)
		}
		var body map[string]any
		_ = json.Unmarshal([]byte(host.lastFetch().Body), &body)
		if body["msg"] != "正文" {
			t.Fatalf("纯文本正文异常: %v", body)
		}

		out = okJSON(t, p.HandleAction(ctx, actionReq("/send", "POST", map[string]any{"title": "T", "text": "正文", "render_mode": "html", "layout_mode": "landscape"})))
		if out["success"] != true || !strings.Contains(host.lastFetch().URL, "msgType=html") {
			t.Fatalf("强制 HTML 覆盖未生效: %v %s", out, host.lastFetch().URL)
		}
		out = okJSON(t, p.HandleAction(ctx, actionReq("/send", "POST", map[string]any{"title": "T", "text": "正文", "rich_message": "<p>富</p>", "rich_message_format": "html", "render_mode": "text"})))
		if out["success"] != true || strings.Contains(host.lastFetch().URL, "msgType") {
			t.Fatalf("纯文本覆盖未生效: %v %s", out, host.lastFetch().URL)
		}
	})

	t.Run("ui send form fields", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		out := okJSON(t, p.HandleAction(ctx, actionReq("/send", "POST", map[string]any{
			"send_title": "表单标题", "send_text": "甲：1\n乙：2", "send_rich_message": "", "send_rich_message_format": "markdown",
			"send_image": "", "send_link": "", "send_category": "", "send_render_mode": "rich", "send_layout_mode": "follow",
		})))
		if out["success"] != true {
			t.Fatalf("表单发送失败: %v", out)
		}
		var body map[string]any
		_ = json.Unmarshal([]byte(host.lastFetch().Body), &body)
		msg, _ := body["msg"].(string)
		if body["title"] != "表单标题" || body["category"] != DefaultCategory || !strings.Contains(msg, "<th>甲</th><td>1</td>") || !strings.Contains(msg, "<th>乙</th><td>2</td>") {
			t.Fatalf("表单发送内容异常: title=%v category=%v msg=%s", body["title"], body["category"], msg)
		}
	})

	t.Run("test action", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		out := okJSON(t, p.HandleAction(ctx, actionReq("/test", "POST", nil)))
		if out["success"] != true || !strings.Contains(out["message"].(string), "测试通知：MeoW 已受理") {
			t.Fatalf("/test 失败: %v", out)
		}
		if host.fetchCount() != 1 {
			t.Fatalf("应发送一次测试: %d", host.fetchCount())
		}
		h, st, _ := p.store.Snapshot()
		if len(h) != 1 || !h[0].OK || !strings.Contains(h[0].Title, "MoviePilot 图文排版测试") || st.Success != 1 {
			t.Fatalf("/test 记录异常: %+v %+v", h, st)
		}
	})

	t.Run("unknown action", func(t *testing.T) {
		p, _ := newReadyPlugin(t, nil, now)
		out := okJSON(t, p.HandleAction(ctx, actionReq("/nope", "POST", nil)))
		if out["success"] != false || !strings.Contains(out["message"].(string), "未知操作") {
			t.Fatalf("未知动作响应异常: %v", out)
		}
		if out := p.HandleAction(ctx, nil); out == nil {
			t.Fatalf("nil 请求应返回失败响应")
		}
	})
}

func TestHistoryStatsOverviewActions(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()
	p, _ := newReadyPlugin(t, nil, now)
	card := &Card{Title: "整理入库完成", Category: "整理入库"}
	_ = p.store.RecordDelivery(ctx, card, pushOutcome{OK: true, Tier: "full", Mode: "通知富文本", Height: 320, Detail: "OK"})
	_ = p.store.RecordDelivery(ctx, card, pushOutcome{OK: false, Uncertain: true, Tier: "full", Mode: "纯文本", Height: 0, Detail: "未确认，网络异常"})

	ov := okJSON(t, p.HandleAction(ctx, actionReq("/overview", "GET", nil)))["data"].(map[string]any)
	if ov["ready"] != true || ov["today"].(float64) != 2 || ov["today_display"] != "2" || ov["total"].(float64) != 2 || ov["success"].(float64) != 1 || ov["failed"].(float64) != 1 || ov["rate"] != "50.0%" {
		t.Fatalf("overview 异常: %v", ov)
	}
	if ov["card_ratio"] != "50%" || !strings.Contains(ov["strategy"].(string), "智能适配") || len(ov["warnings"].([]any)) != 0 {
		t.Fatalf("overview 版式字段异常: %v", ov)
	}

	hd := okJSON(t, p.HandleAction(ctx, actionReq("/history", "GET", nil)))["data"].(map[string]any)
	rows := hd["history"].([]any)
	if len(rows) != 2 {
		t.Fatalf("history 行数异常: %d", len(rows))
	}
	first := rows[0].(map[string]any)
	second := rows[1].(map[string]any)
	if first["status"] != "未确认" || second["status"] != "已受理" || first["mode"] != "纯文本" || second["height"].(float64) != 320 || second["category"] != "整理入库" {
		t.Fatalf("history 行异常: %v / %v", first, second)
	}
	stats := hd["stats"].(map[string]any)
	if stats["total"].(float64) != 2 || stats["today"].(float64) != 2 || stats["rate"] != "50.0%" || hd["ready"] != true {
		t.Fatalf("history 统计异常: %v", hd["stats"])
	}
	if _, has := hd["pending_clear"]; has {
		t.Fatalf("未登记清空时不应有 pending_clear")
	}

	// 上游没有每日统计/定时任务，相关动作不应存在
	for _, path := range []string{"/stats", "/stats/daily", "/stats/run", "/send_notice", "/mcp/send_notice", "/workflow/send_notice"} {
		if out := okJSON(t, p.HandleAction(ctx, actionReq(path, "POST", nil))); out["success"] != false {
			t.Fatalf("已移除的动作 %s 不应成功: %v", path, out)
		}
	}
	res := okJSON(t, p.HandleAction(ctx, actionReq("/history/clear", "POST", nil)))
	if res["success"] != true || !strings.Contains(res["message"].(string), "2 条") || !strings.Contains(res["message"].(string), "60 秒") {
		t.Fatalf("登记清空失败: %v", res)
	}
	hd = okJSON(t, p.HandleAction(ctx, actionReq("/history", "GET", nil)))["data"].(map[string]any)
	pc, ok := hd["pending_clear"].(map[string]any)
	if !ok || pc["count"].(float64) != 2 || pc["expires_in"].(float64) <= 0 {
		t.Fatalf("pending_clear 异常: %v", hd["pending_clear"])
	}
	res = okJSON(t, p.HandleAction(ctx, actionReq("/history/clear/cancel", "POST", nil)))
	if res["success"] != true {
		t.Fatalf("取消清空失败: %v", res)
	}
	res = okJSON(t, p.HandleAction(ctx, actionReq("/history/clear", "POST", nil)))
	if res["success"] != true {
		t.Fatalf("二次登记失败: %v", res)
	}
	res = okJSON(t, p.HandleAction(ctx, actionReq("/history/clear/confirm", "POST", nil)))
	if res["success"] != true || !strings.Contains(res["message"].(string), "已永久删除 2 条") {
		t.Fatalf("确认清空失败: %v", res)
	}
	hd = okJSON(t, p.HandleAction(ctx, actionReq("/history", "GET", nil)))["data"].(map[string]any)
	if len(hd["history"].([]any)) != 0 || hd["stats"].(map[string]any)["total"].(float64) != 0 {
		t.Fatalf("清空后数据异常: %v", hd)
	}
	if ov = okJSON(t, p.HandleAction(ctx, actionReq("/overview", "GET", nil)))["data"].(map[string]any); ov["today"].(float64) != 0 || ov["rate"] != "—" {
		t.Fatalf("清空后 overview 异常: %v", ov)
	}
	res = okJSON(t, p.HandleAction(ctx, actionReq("/history/clear/confirm", "POST", nil)))
	if res["success"] != false || !strings.Contains(res["message"].(string), "已失效") {
		t.Fatalf("重复确认应失败: %v", res)
	}
	res = okJSON(t, p.HandleAction(ctx, actionReq("/history/clear", "POST", nil)))
	if res["success"] != true || !strings.Contains(res["message"].(string), "无需清理") {
		t.Fatalf("空状态清空提示异常: %v", res)
	}
}

func noticeEvent(payload map[string]any) pluginsdk.PluginEvent {
	return pluginsdk.PluginEvent{Type: pluginsdk.EventNoticeMessage, Payload: payload}
}

func TestNoticeEventForwarding(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()

	t.Run("forwards host notice with type and image", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		err := p.OnEvent(ctx, noticeEvent(map[string]any{
			"channel": "telegram", "mtype": "整理入库", "title": "入库完成", "text": "已入库 2 个文件",
			"image": "https://cdn.example.com/a.jpg", "link": "https://moviepilot.example/redirect?type=movie&id=1",
		}))
		if err != nil {
			t.Fatal(err)
		}
		if host.fetchCount() != 1 {
			t.Fatalf("应转发一次，得到 %d", host.fetchCount())
		}
		if !strings.Contains(host.lastFetch().URL, "msgType=html") {
			t.Fatalf("带 HTTPS 图片的通知应生成卡片: %s", host.lastFetch().URL)
		}
		var body map[string]any
		_ = json.Unmarshal([]byte(host.lastFetch().Body), &body)
		if body["title"] != "入库完成" || body["category"] != "整理入库" || body["url"] != "https://moviepilot.example/redirect?type=movie&id=1" {
			t.Fatalf("转发请求体异常: %v", body)
		}
		msg, _ := body["msg"].(string)
		if !strings.Contains(msg, "已入库 2 个文件") || !strings.Contains(msg, "https://cdn.example.com/a.jpg") {
			t.Fatalf("转发卡片内容异常: %s", msg)
		}
		h, _, _ := p.store.Snapshot()
		if len(h) != 1 || h[0].Category != "整理入库" || !h[0].OK {
			t.Fatalf("转发记录异常: %+v", h)
		}
	})

	t.Run("forwards content-only structured host notice", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		err := p.OnEvent(ctx, noticeEvent(map[string]any{
			"channel": "telegram", "mtype": "整理入库",
			"content": map[string]any{
				"title":   "结构化入库通知",
				"summary": "已整理 1 个文件",
				"fields":  []any{map[string]any{"label": "文件", "value": "Show.S01E01.mkv"}},
				"links":   []any{map[string]any{"label": "详情", "url": "https://moviepilot.example/detail"}},
			},
		}))
		if err != nil {
			t.Fatal(err)
		}
		if host.fetchCount() != 1 {
			t.Fatalf("纯结构化通知应转发一次，得到 %d", host.fetchCount())
		}
		var body map[string]any
		_ = json.Unmarshal([]byte(host.lastFetch().Body), &body)
		if body["title"] != "结构化入库通知" || body["url"] != "https://moviepilot.example/detail" {
			t.Fatalf("结构化通知请求体异常: %v", body)
		}
		msg, _ := body["msg"].(string)
		if !strings.Contains(msg, "已整理 1 个文件") || !strings.Contains(msg, "文件：Show.S01E01.mkv") {
			t.Fatalf("结构化通知正文异常: %s", msg)
		}
	})

	t.Run("filters directed, disabled, empty and msgtypes", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		// 定向通知默认跳过
		_ = p.OnEvent(ctx, noticeEvent(map[string]any{"mtype": "插件", "title": "定向", "text": "x", "userid": "admin"}))
		_ = p.OnEvent(ctx, noticeEvent(map[string]any{"mtype": "插件", "title": "定向2", "text": "x", "username": "alice"}))
		// 空标题正文跳过
		_ = p.OnEvent(ctx, noticeEvent(map[string]any{"mtype": "插件"}))
		// 未知事件类型跳过
		_ = p.OnEvent(ctx, pluginsdk.PluginEvent{Type: "unknown.event", Payload: map[string]any{"title": "x"}})
		if host.fetchCount() != 0 {
			t.Fatalf("以上通知均不应推送，实际 %d", host.fetchCount())
		}

		// 开启定向转发
		p2, host2 := newReadyPlugin(t, map[string]any{"include_directed": true}, now)
		_ = p2.OnEvent(ctx, noticeEvent(map[string]any{"mtype": "插件", "title": "定向", "text": "x", "userid": "admin"}))
		if host2.fetchCount() != 1 {
			t.Fatalf("开启 include_directed 后应转发: %d", host2.fetchCount())
		}

		// 关闭宿主通知转发
		p3, host3 := newReadyPlugin(t, map[string]any{"notice_enabled": false}, now)
		_ = p3.OnEvent(ctx, noticeEvent(map[string]any{"mtype": "插件", "title": "t", "text": "x"}))
		if host3.fetchCount() != 0 {
			t.Fatalf("notice_enabled=false 不应转发")
		}

		// 类型过滤：未标明类型按「系统」筛选
		p4, host4 := newReadyPlugin(t, map[string]any{"msgtypes": []string{"订阅", "系统"}}, now)
		_ = p4.OnEvent(ctx, noticeEvent(map[string]any{"mtype": "整理入库", "title": "被过滤", "text": "x"}))
		_ = p4.OnEvent(ctx, noticeEvent(map[string]any{"mtype": "SubscribeAdded", "title": "订阅动态", "text": "x"}))
		_ = p4.OnEvent(ctx, noticeEvent(map[string]any{"title": "无类型", "text": "x"}))
		if host4.fetchCount() != 2 {
			t.Fatalf("类型过滤结果异常: %d", host4.fetchCount())
		}
		_ = json.Unmarshal([]byte(host4.fetches[0].Body), &struct{}{})

		// 插件禁用时不处理
		p5, host5 := newReadyPlugin(t, map[string]any{"enabled": false}, now)
		_ = p5.OnEvent(ctx, noticeEvent(map[string]any{"mtype": "插件", "title": "t", "text": "x"}))
		if host5.fetchCount() != 0 {
			t.Fatalf("禁用时不应转发")
		}
	})

	t.Run("empty mtype maps to system category", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{"msgtypes": []string{"系统"}}, now)
		_ = p.OnEvent(ctx, noticeEvent(map[string]any{"title": "无类型", "text": "正文"}))
		if host.fetchCount() != 1 {
			t.Fatalf("空 mtype 应按「系统」处理: %d", host.fetchCount())
		}
		var body map[string]any
		_ = json.Unmarshal([]byte(host.lastFetch().Body), &body)
		if body["category"] != "系统" {
			t.Fatalf("空 mtype 分类应为系统: %v", body["category"])
		}
	})
}

func decodeLastBody(t *testing.T, host *fakeHost) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(host.lastFetch().Body), &body); err != nil {
		t.Fatalf("请求体解析失败: %v", err)
	}
	return body
}

func TestBusinessEvents(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()

	metaFn := func(calls *int) func(string, int, string) (*pluginsdk.TMDBMetadataResponse, error) {
		return func(mediaType string, tmdbID int, language string) (*pluginsdk.TMDBMetadataResponse, error) {
			*calls++
			return &pluginsdk.TMDBMetadataResponse{
				MediaType: mediaType, TMDBID: tmdbID, Title: "剧名", PosterPath: "/poster.jpg",
				VoteAverage: 8.53, Genres: []string{"剧情", "动画"}, Overview: "  一段  很长的简介  ",
			}, nil
		}
	}

	t.Run("transfer.complete enriched with tmdb metadata", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		calls := 0
		host.tmdbFn = metaFn(&calls)
		payload := map[string]any{
			"transfer_id": 12, "title": "剧名", "year": "2026", "media_type": "电视剧", "tmdb_id": 12345,
			"season": 1, "episode": 2, "success": true, "dest_path": "/media/tv/剧名/S01E02.mkv", "dest_storage": "local", "strm_path": "/strm/剧名/S01E02.strm",
		}
		if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: payload}); err != nil {
			t.Fatal(err)
		}
		if host.fetchCount() != 1 || calls != 1 {
			t.Fatalf("请求/元数据调用次数异常: fetch=%d tmdb=%d", host.fetchCount(), calls)
		}
		if !strings.Contains(host.lastFetch().URL, "msgType=html") {
			t.Fatalf("应生成 HTML 卡片: %s", host.lastFetch().URL)
		}
		body := decodeLastBody(t, host)
		msg, _ := body["msg"].(string)
		if body["title"] != "整理入库完成" || body["category"] != "整理入库" || body["url"] != "https://www.themoviedb.org/tv/12345" {
			t.Fatalf("请求体异常: title=%v category=%v url=%v", body["title"], body["category"], body["url"])
		}
		for _, want := range []string{
			"https://image.tmdb.org/t/p/w500/poster.jpg",
			"<th>媒体</th><td>剧名（2026）</td>", "<th>季集</th><td>S01E02</td>", "<th>状态</th><td>入库成功</td>",
			"<th>存储</th><td>local</td>", "<th>评分</th><td>8.5/10</td>", "<th>类型</th><td>剧情 / 动画</td>", "<th>简介</th><td>一段 很长的简介</td>",
			"/media/tv/剧名/S01E02.mkv", "/strm/剧名/S01E02.strm",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("卡片缺少 %q\nmsg=%s", want, msg)
			}
		}
		// 第二次同 TMDB ID（不同集，避免被 1.0.35 的重复事件去重抑制）命中缓存
		payload2 := make(map[string]any, len(payload))
		for k, v := range payload {
			payload2[k] = v
		}
		payload2["episode"] = 3
		payload2["dest_path"] = "/media/tv/剧名/S01E03.mkv"
		_ = p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: payload2})
		if calls != 1 || host.fetchCount() != 2 {
			t.Fatalf("TMDB 元数据缓存未生效: calls=%d fetch=%d", calls, host.fetchCount())
		}
		h, _, _ := p.store.Snapshot()
		if len(h) != 2 || h[0].Category != "整理入库" || h[0].Mode != "左图右文" {
			t.Fatalf("事件记录异常: %+v", h[0])
		}
	})

	t.Run("transfer failure title and no enrichment switch", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
		host.tmdbFn = func(string, int, string) (*pluginsdk.TMDBMetadataResponse, error) {
			t.Errorf("关闭 enrich_metadata 后不应调用 TMDB")
			return nil, nil
		}
		_ = p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: map[string]any{
			"title": "电影A", "media_type": "movie", "tmdb_id": 99, "success": false, "src_path": "/src/a.mkv", "dest_path": "/dst/a.mkv",
		}})
		if host.fetchCount() != 1 {
			t.Fatalf("应推送失败通知: %d", host.fetchCount())
		}
		if !strings.Contains(host.lastFetch().URL, "msgType=html") {
			t.Fatalf("无图字段表卡片应为 HTML 卡片: %s", host.lastFetch().URL)
		}
		body := decodeLastBody(t, host)
		if body["title"] != "整理入库异常" || body["url"] != "https://www.themoviedb.org/movie/99" {
			t.Fatalf("失败卡片异常: %v", body)
		}
		msg, _ := body["msg"].(string)
		if !strings.Contains(msg, "<th>状态</th><td>入库失败</td>") || strings.Contains(msg, "评分") {
			t.Fatalf("失败卡片字段异常: %s", msg)
		}
	})

	t.Run("metadata enrichment applies and failure still delivers", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		host.tmdbFn = func(string, int, string) (*pluginsdk.TMDBMetadataResponse, error) {
			return &pluginsdk.TMDBMetadataResponse{PosterPath: "/p.jpg"}, nil
		}
		_ = p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventSubscribeMatched, Payload: map[string]any{
			"subscribe_id": 7, "title": "新番", "year": "2026", "media_type": "tv", "tmdb_id": 555, "season": 1, "torrent_title": "新番 S01 1080p", "site": "测试站",
		}})
		if host.fetchCount() != 1 {
			t.Fatalf("订阅命中应推送")
		}
		body := decodeLastBody(t, host)
		msg, _ := body["msg"].(string)
		if body["title"] != "订阅命中" || body["category"] != "订阅" || !strings.Contains(msg, "https://image.tmdb.org/t/p/w500/p.jpg") {
			t.Fatalf("海报或字段异常: title=%v category=%v msg=%s", body["title"], body["category"], msg)
		}
		for _, want := range []string{"<th>订阅</th><td>新番（2026）</td>", "<th>站点</th><td>测试站</td>", "<th>种子</th><td>新番 S01 1080p</td>", "<th>订阅 ID</th><td>7</td>"} {
			if !strings.Contains(msg, want) {
				t.Errorf("订阅卡片缺少 %q", want)
			}
		}

		host.tmdbFn = func(string, int, string) (*pluginsdk.TMDBMetadataResponse, error) {
			return nil, fmt.Errorf("tmdb down")
		}
		_ = p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventSubscribeMatched, Payload: map[string]any{"title": "无海报", "season": 2}})
		if host.fetchCount() != 2 {
			t.Fatalf("元数据失败时仍应推送: %d", host.fetchCount())
		}
		// 元数据失败：降级为无图字段表卡片（仍是 HTML 卡片，但无主图）
		body = decodeLastBody(t, host)
		msg, _ = body["msg"].(string)
		if strings.Contains(msg, `class="p"`) || !strings.Contains(msg, "<th>订阅</th><td>无海报</td>") || !strings.Contains(msg, "<th>季集</th><td>S02</td>") {
			t.Fatalf("元数据失败降级卡片异常: %s", msg)
		}
	})

	t.Run("download.added and media.scraped", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)
		_ = p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventDownloadAdded, Payload: map[string]any{
			"download_hash": "abc123", "downloader": "qB", "title": "电影B 2026", "save_path": "/downloads/movie", "size": int64(1610612736), "subscribe_id": 3,
		}})
		body := decodeLastBody(t, host)
		msg, _ := body["msg"].(string)
		if body["title"] != "已添加下载任务" || body["category"] != "资源下载" || !strings.Contains(msg, "<th>大小</th><td>1.50 GB</td>") || !strings.Contains(msg, "<th>下载器</th><td>qB</td>") || !strings.Contains(msg, "<th>保存路径</th><td>/downloads/movie</td>") {
			t.Fatalf("下载事件卡片异常: title=%v category=%v msg=%s", body["title"], body["category"], msg)
		}

		_ = p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventMediaScraped, Payload: map[string]any{
			"target_path": "/media/movie/电影B", "title": "电影B", "year": "2026", "media_type": "movie", "tmdb_id": 1001,
		}})
		body = decodeLastBody(t, host)
		msg, _ = body["msg"].(string)
		if body["title"] != "媒体刮削完成" || body["category"] != "媒体服务器" || body["url"] != "https://www.themoviedb.org/movie/1001" || !strings.Contains(msg, "<th>目标路径</th><td>/media/movie/电影B</td>") {
			t.Fatalf("刮削事件卡片异常: %v msg=%s", body, msg)
		}
	})

	t.Run("event switches and msgtypes gate business events", func(t *testing.T) {
		p, host := newReadyPlugin(t, map[string]any{"event_download": false, "msgtypes": []string{"订阅"}}, now)
		_ = p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventDownloadAdded, Payload: map[string]any{"title": "x", "download_hash": "h"}})
		_ = p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: map[string]any{"title": "x", "success": true}})
		_ = p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventMediaScraped, Payload: map[string]any{"title": "x"}})
		if host.fetchCount() != 0 {
			t.Fatalf("被关闭/过滤的事件不应推送: %d", host.fetchCount())
		}
		_ = p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventSubscribeMatched, Payload: map[string]any{"title": "x", "season": 1}})
		if host.fetchCount() != 1 {
			t.Fatalf("订阅事件应推送: %d", host.fetchCount())
		}
	})

	t.Run("empty event payloads are ignored", func(t *testing.T) {
		p, host := newReadyPlugin(t, nil, now)
		for _, typ := range []string{pluginsdk.EventTransferComplete, pluginsdk.EventSubscribeMatched, pluginsdk.EventDownloadAdded, pluginsdk.EventMediaScraped} {
			_ = p.OnEvent(ctx, pluginsdk.PluginEvent{Type: typ, Payload: map[string]any{"conformance": true}})
		}
		if host.fetchCount() != 0 {
			t.Fatalf("空载荷事件不应推送: %d", host.fetchCount())
		}
	})
}

func TestFormatHelpers(t *testing.T) {
	if got := formatBytes(0); got != "" {
		t.Errorf("formatBytes(0) = %q", got)
	}
	if got := formatBytes(512); got != "512 B" {
		t.Errorf("formatBytes(512) = %q", got)
	}
	if got := formatBytes(1536); got != "1.50 KB" {
		t.Errorf("formatBytes(1536) = %q", got)
	}
	if got := formatBytes(1610612736); got != "1.50 GB" {
		t.Errorf("formatBytes(1.5GiB) = %q", got)
	}
	s, e := 1, 2
	if got := formatEpisode(&s, &e); got != "S01E02" {
		t.Errorf("formatEpisode = %q", got)
	}
	if got := formatEpisode(&s, nil); got != "S01" {
		t.Errorf("formatEpisode = %q", got)
	}
	if got := formatEpisode(nil, &e); got != "E02" {
		t.Errorf("formatEpisode = %q", got)
	}
	if got := formatEpisode(nil, nil); got != "" {
		t.Errorf("formatEpisode = %q", got)
	}
	if got := joinTitleYear("剧名", "2026"); got != "剧名（2026）" {
		t.Errorf("joinTitleYear = %q", got)
	}
	if got := joinTitleYear("2026", "2026"); got != "2026" {
		t.Errorf("joinTitleYear = %q", got)
	}
	if got := tmdbPoster("/abc.jpg"); got != "https://image.tmdb.org/t/p/w500/abc.jpg" {
		t.Errorf("tmdbPoster = %q", got)
	}
	if got := tmdbPoster("http://x/a.jpg"); got != "" {
		t.Errorf("tmdbPoster 应拒绝 http: %q", got)
	}
	if got := normalizeMediaType("Movie"); got != "movie" {
		t.Errorf("normalizeMediaType = %q", got)
	}
	if got := normalizeMediaType("剧集"); got != "tv" {
		t.Errorf("normalizeMediaType = %q", got)
	}
	if got := normalizeMediaType("anime"); got != "" {
		t.Errorf("normalizeMediaType = %q", got)
	}
	if got := cardRatio(nil); got != "—" {
		t.Errorf("cardRatio(nil) = %q", got)
	}
	if got := rateText(0, 0); got != "—" {
		t.Errorf("rateText(0,0) = %q", got)
	}
	if got := rateText(2, 1); got != "66.7%" {
		t.Errorf("rateText(2,1) = %q", got)
	}
}

func TestSubscribeAddedAndDownloadAliases(t *testing.T) {
	p, host := newReadyPlugin(t, map[string]any{
		"event_subscribe": true,
		"event_download":  true,
		"msgtypes":        []string{"订阅", "资源下载"},
	}, nil)
	ctx := context.Background()

	host.fetchFn = func(req pluginsdk.NetFetchRequest) (*pluginsdk.NetFetchResponse, error) {
		return &pluginsdk.NetFetchResponse{StatusCode: 200, ContentType: "application/json", Body: `{"status":200,"data":true,"msg":"ok"}`}, nil
	}

	if err := p.OnEvent(ctx, pluginsdk.PluginEvent{
		Type: "subscribe.added",
		Payload: map[string]any{
			"subscribe_id": float64(42),
			"name":         "西虹市首富",
			"year":         "2018",
			"type":         "电影",
			"tmdbid":       float64(47018),
		},
	}); err != nil {
		t.Fatalf("subscribe.added 应兼容处理: %v", err)
	}
	subBody := decodeLastBody(t, host)
	subMsg, _ := subBody["msg"].(string)
	if subBody["title"] != "订阅命中" || subBody["category"] != "订阅" || !strings.Contains(subMsg, "西虹市首富") || !strings.Contains(subMsg, "订阅 ID</th><td>42") {
		t.Fatalf("订阅通知异常: title=%v category=%v msg=%s", subBody["title"], subBody["category"], subMsg)
	}

	if err := p.OnEvent(ctx, pluginsdk.PluginEvent{
		Type: "subscribe.complete",
		Payload: map[string]any{
			"subscribe_id": float64(43),
			"title":        "羞羞的铁拳",
			"year":         "2017",
			"media_type":   "movie",
			"tmdb_id":      float64(437063),
			"season":       float64(1),
			"site":         "测试站",
		},
	}); err != nil {
		t.Fatalf("subscribe.complete 应兼容处理: %v", err)
	}
	compBody := decodeLastBody(t, host)
	compMsg, _ := compBody["msg"].(string)
	if !strings.Contains(compMsg, "羞羞的铁拳") || !strings.Contains(compMsg, "测试站") {
		t.Fatalf("subscribe.complete 通知异常: %s", compMsg[:minInt(len(compMsg), 300)])
	}

	if err := p.OnEvent(ctx, pluginsdk.PluginEvent{
		Type: pluginsdk.EventDownloadAdded,
		Payload: map[string]any{
			"title_year":    "西虹市首富 (2018)",
			"torrent_title": "Hello Mr Billionaire 2018 2160p WEB-DL",
			"site_name":     "MoeCat",
			"size":          float64(2147483648),
		},
	}); err != nil {
		t.Fatalf("download.added 应兼容宿主字段: %v", err)
	}
	dlBody := decodeLastBody(t, host)
	dlMsg, _ := dlBody["msg"].(string)
	if dlBody["title"] != "已添加下载任务" || !strings.Contains(dlMsg, "西虹市首富") ||
		!strings.Contains(dlMsg, "Hello Mr Billionaire") || !strings.Contains(dlMsg, "MoeCat") {
		t.Fatalf("下载通知未兼容 title_year/torrent_title/site_name: %s", dlMsg[:minInt(len(dlMsg), 300)])
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func TestFormatTransferEpisode(t *testing.T) {
	s0, e0, e2 := 0, 0, 2
	cases := []struct {
		name      string
		mediaType string
		season    *int
		episode   *int
		episodes  []int
		want      string
	}{
		{"movie zero season suppressed", "movie", &s0, &e0, nil, ""},
		{"tv single", "tv", &e2, &e2, []int{2}, "S02E02"},
		{"tv contiguous multi", "tv", &e2, nil, []int{1, 2, 3}, "S02E01-E03"},
		{"tv sparse multi", "tv", &e2, nil, []int{3, 1}, "S02E01、E03"},
		{"tv season only", "tv", &e2, nil, nil, "S02"},
		{"tv explicit specials zero", "tv", &s0, nil, nil, "S00"},
		{"tv episodes without season", "tv", nil, nil, []int{4, 5}, "E04-E05"},
	}
	for _, tc := range cases {
		if got := formatTransferEpisode(tc.mediaType, tc.season, tc.episode, tc.episodes); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

func TestTransferEventMovieAndMultiEpisodeCards(t *testing.T) {
	now, _ := fixedClock(t)
	ctx := context.Background()
	p, host := newReadyPlugin(t, map[string]any{"enrich_metadata": false}, now)

	// 宿主对电影会带 season=0（显式保留的零值），卡片不得显示 S00。
	if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: map[string]any{
		"transfer_id": 1, "title": "电影A", "media_type": "电影", "season": 0, "episode": 0, "success": true,
	}}); err != nil {
		t.Fatalf("电影整理事件处理失败: %v", err)
	}
	body := decodeLastBody(t, host)
	msg, _ := body["msg"].(string)
	if body["title"] != "整理入库完成" || strings.Contains(msg, "S00") || strings.Contains(msg, "E00") {
		t.Fatalf("电影不应展示 S00：%s", msg)
	}
	if strings.Contains(msg, "季集") {
		t.Fatalf("电影卡片不应出现季集字段：%s", msg)
	}

	// 多集包应使用宿主下发的 episodes 数组。
	if err := p.OnEvent(ctx, pluginsdk.PluginEvent{Type: pluginsdk.EventTransferComplete, Payload: map[string]any{
		"transfer_id": 2, "title": "剧集B", "media_type": "电视剧", "season": 1,
		"episodes": []any{float64(1), float64(2)}, "success": true,
	}}); err != nil {
		t.Fatalf("多集整理事件处理失败: %v", err)
	}
	body = decodeLastBody(t, host)
	msg, _ = body["msg"].(string)
	if !strings.Contains(msg, "<th>季集</th><td>S01E01-E02</td>") {
		t.Fatalf("多集包季集展示异常：%s", msg)
	}
}

// 宿主 PUT /api/v1/plugin/{id} 热更新配置会再次调用 Init（不先调用 Stop），
// 旧事件 worker 必须被停止，否则每次更新都会泄漏一个 goroutine 与旧队列。
func TestInitHotReloadStopsPreviousWorker(t *testing.T) {
	ctx := context.Background()
	p := newPlugin()
	cfg := map[string]any{"enabled": true, "server": "https://api.chuckfang.com", "nickname": "tester"}
	if _, err := p.Init(ctx, nil, pluginsdk.InitRequest{Config: cfg}); err != nil {
		t.Fatalf("首次 Init 失败: %v", err)
	}
	p.mu.RLock()
	oldDone, oldStop := p.workerDone, p.stopCh
	p.mu.RUnlock()
	if oldDone == nil || oldStop == nil {
		t.Fatal("Init 应启动事件 worker")
	}

	if _, err := p.Init(ctx, nil, pluginsdk.InitRequest{Config: cfg}); err != nil {
		t.Fatalf("热更新 Init 失败: %v", err)
	}
	select {
	case <-oldDone:
	case <-time.After(2 * time.Second):
		t.Fatal("热更新 Init 未停止旧事件 worker")
	}
	p.mu.RLock()
	newDone, newStop := p.workerDone, p.stopCh
	p.mu.RUnlock()
	if newDone == nil || newStop == nil || newDone == oldDone || newStop == oldStop {
		t.Fatal("热更新后应启动新的 worker 与队列")
	}

	if err := p.Stop(ctx); err != nil {
		t.Fatalf("Stop 失败: %v", err)
	}
	select {
	case <-newDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop 未停止事件 worker")
	}
}
