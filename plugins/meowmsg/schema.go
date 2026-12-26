package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func numPtr(v float64) *float64 { return &v }

func option(label, value string) pluginsdk.UIOption {
	return pluginsdk.UIOption{Label: label, Value: value}
}

func categoryOptions() []pluginsdk.UIOption {
	out := make([]pluginsdk.UIOption, 0, len(MessageCategories))
	for _, c := range MessageCategories {
		out = append(out, option(c, c))
	}
	return out
}

// configFieldSpecs 返回全部配置字段（键集合必须与 Config.ToMap() 完全一致，由测试保证）。
func configFieldSpecs() []pluginsdk.UIFormField {
	d := defaultConfig()
	return []pluginsdk.UIFormField{
		// ---- 基础连接 ----
		{Key: "enabled", Label: "启用插件", Type: "boolean", Default: d.Enabled, Help: "开启后处理宿主通知、业务事件、手动发送与每日统计；关闭时插件保持空闲"},
		{Key: "server", Label: "MeoW 服务器地址", Type: "text", Required: true, Default: d.Server, Placeholder: DefaultServer, ColSpan: 2,
			Help: "自建服务可改为自己的地址；推送经宿主 net/fetch 代发（SSRF 校验，可复用宿主全局代理）"},
		{Key: "nickname", Label: "MeoW 昵称", Type: "text", Default: d.Nickname, Placeholder: "MeoW App 中绑定的昵称",
			Help: "不支持包含斜杠或不可见字符；留空时插件保持未就绪"},
		{Key: "icon_url", Label: "通知图标 URL（可选）", Type: "text", Default: d.IconURL, Placeholder: MPIcon, ColSpan: 2,
			Help: "留空使用 MoviePilot 图标；仅支持 http/https 地址"},
		{Key: "default_category", Label: "默认分类", Type: "text", Default: d.DefaultCategory,
			Help: "手动发送与 MCP/工作流未指定分类时使用；最多 10 个字"},
		{Key: "use_proxy", Label: "经宿主全局代理访问", Type: "boolean", Default: d.UseProxy,
			Help: "开启且宿主配置了全局代理时经代理访问 MeoW；宿主未配置代理时仍直连"},
		{Key: "request_timeout", Label: "请求超时（秒）", Type: "number", Default: d.RequestTimeout, Min: numPtr(3), Max: numPtr(30), Step: numPtr(1),
			Help: "range 3–30，宿主 net/fetch 上限 30 秒；超时按「未确认」计入失败"},

		// ---- 通知来源 ----
		{Key: "notice_enabled", Label: "转发宿主通知（notice.message）", Type: "boolean", Default: d.NoticeEnabled,
			Help: "把宿主发往其他渠道的通知同步推送到 MeoW；定向通知默认跳过"},
		{Key: "msgtypes", Label: "接收的通知类型（留空接收全部）", Type: "multiselect", Default: []string{}, Options: categoryOptions(),
			Help: "同时作用于宿主通知与插件直连业务事件；未标明类型的通知按「系统」筛选"},
		{Key: "include_directed", Label: "同时转发定向通知", Type: "boolean", Default: d.IncludeDirected,
			Help: "默认跳过带 userid/username 的定向或仅管理员通知，私聊消息留在原渠道"},
		{Key: "dedup_seconds", Label: "相同通知去重（秒）", Type: "number", Default: d.DedupSeconds, Min: numPtr(0), Max: numPtr(600), Step: numPtr(1),
			Help: "0 表示关闭；窗口内标题、正文、图片与链接完全相同的通知只推送一次"},
		{Key: "event_transfer", Label: "整理完成事件（transfer.complete）", Type: "boolean", Default: d.EventTransfer,
			Help: "生成「整理入库完成 / 整理入库异常」字段表格卡片，分类为「整理入库」"},
		{Key: "event_subscribe", Label: "订阅命中事件（subscribe.matched）", Type: "boolean", Default: d.EventSubscribe,
			Help: "生成「订阅命中」卡片（站点、种子、季集），分类为「订阅」"},
		{Key: "event_download", Label: "添加下载事件（download.added）", Type: "boolean", Default: d.EventDownload,
			Help: "生成「已添加下载任务」卡片（下载器、大小），分类为「资源下载」"},
		{Key: "event_scraped", Label: "媒体刮削事件（media.scraped）", Type: "boolean", Default: d.EventScraped,
			Help: "生成「媒体刮削完成」卡片，分类为「媒体服务器」"},
		{Key: "enrich_metadata", Label: "补查 TMDB 海报与简介", Type: "boolean", Default: d.EnrichMetadata,
			Help: "事件带 TMDB ID 时调用宿主 metadata:read 能力补全海报、评分、类型与简介（10 分钟内存缓存）"},
		{Key: "tmdb_image_mirror", Label: "TMDB 图片镜像（可选）", Type: "text", Default: d.TMDBImageMirror, Placeholder: "https://tmdb.melonhu.cn/img", ColSpan: 2,
			Help: "默认关闭。填写 HTTPS 前缀后，image.tmdb.org 图片地址会替换为该镜像（示例：https://tmdb.melonhu.cn/img）"},

		// ---- 排版与卡片 ----
		{Key: "render_mode", Label: "消息排版模式", Type: "select", Default: d.RenderMode,
			Options: []pluginsdk.UIOption{
				{Label: "智能适配", Value: "auto", Description: "有富文本、HTTPS 图片或按钮时用 HTML 卡片，否则发原生纯文本"},
				{Label: "富文本优先", Value: "rich", Description: "生成 HTML 卡片；普通多行「字段：值」正文会排成表格"},
				{Label: "强制 HTML 卡片", Value: "html", Description: "无图无富文本的普通消息也使用卡片版式"},
				{Label: "始终纯文本", Value: "text", Description: "只发送原生纯文本，不使用 HTML 卡片"},
			},
			Help: "对应 MeoW 2.13.0 的 auto / rich / html / text 四种模式"},
		{Key: "layout_mode", Label: "海报图文布局", Type: "select", Default: d.LayoutMode,
			Options: []pluginsdk.UIOption{
				{Label: "智能双布局（有图即左图右文）", Value: "auto", Description: "未实现图片比例探测，有主图时按竖版海报左图右文排版"},
				{Label: "左图右文", Value: "portrait", Description: "竖版海报在左，正文在右"},
				{Label: "上图下文", Value: "landscape", Description: "横图在上，正文在下"},
			},
			Help: "仅影响 HTML 卡片的主图排版"},
		{Key: "card_width", Label: "卡片宽度校准（vp）", Type: "number", Default: d.CardWidth, Min: numPtr(180), Max: numPtr(500), Step: numPtr(10),
			Help: "用于估算正文字号与自动高度（默认 260）"},
		{Key: "rich_width", Label: "富文本宽度（%）", Type: "number", Default: d.RichWidth, Min: numPtr(70), Max: numPtr(100), Step: numPtr(1),
			Help: "只影响富文本卡片宽度；默认 89%，留出右侧链接图标空间"},
		{Key: "body_font_size", Label: "详情正文字号（px）", Type: "number", Default: d.BodyFontSize, Min: numPtr(9), Max: numPtr(20), Step: numPtr(1),
			Help: "图文卡片在 260vp 校准宽度下的字号，可按 1px 微调"},
		{Key: "html_height", Label: "HTML 固定高度（px）", Type: "number", Default: d.HTMLHeight, Min: numPtr(0), Max: numPtr(2000), Step: numPtr(10),
			Help: "0 表示按主图、正文与按钮自动估算；正数表示固定 htmlHeight（建议配合「智能适配」并保持 0）"},

		// ---- 降级与回退 ----
		{Key: "fallback_channel", Label: "MeoW 未送达时回退到宿主渠道", Type: "select", Default: d.FallbackChannel,
			Options: []pluginsdk.UIOption{
				{Label: "关闭", Value: "", Description: "不回退，只在推送记录中标记失败 / 未确认"},
				{Label: "Telegram", Value: "telegram"},
				{Label: "微信", Value: "wechat"},
				{Label: "App 推送", Value: "apppush"},
				{Label: "Webhook", Value: "webhook"},
			},
			Help: "通过宿主 /host/v1/notify/send 发送纯文本（需要 notify:send 权限）；宿主通知网关本身不支持 MeoW 渠道"},
		{Key: "fallback_on_uncertain", Label: "结果未确认时也回退", Type: "boolean", Default: d.FallbackOnUncertain,
			Help: "关闭时仅在明确失败（4xx/业务失败/宿主拒绝）时回退；开启后超时、5xx 等未确认结果也会回退，可能与稍后到达的 MeoW 推送重复"},

		// ---- 测试与统计 ----
		{Key: "test_on_save", Label: "保存后发送图文测试", Type: "boolean", Default: d.TestOnSave,
			Help: "保存配置时立即推送一条字段表格测试卡片并自动复位本开关；测试推送计入历史与统计"},
		{Key: "daily_report_enabled", Label: "每日统计报告", Type: "boolean", Default: d.DailyReportEnabled,
			Help: "每天 23:55 的定时统计完成后，同时向 MeoW 推送当日推送/成功/失败/累计统计卡片（分类「系统」）"},
		{Key: "stats_keep_days", Label: "每日统计保留天数", Type: "number", Default: d.StatsKeepDays, Min: numPtr(7), Max: numPtr(365), Step: numPtr(1),
			Help: "每日统计快照保留最近 N 天（7–365，默认 60）"},
	}
}

// configSectionPlan 把配置字段分配到各分组（顺序即界面顺序）。
var configSectionPlan = []struct {
	ID          string
	Title       string
	Description string
	Keys        []string
}{
	{
		ID: "connection", Title: "基础连接",
		Description: "MeoW 服务地址与绑定昵称；推送由宿主 net/fetch 能力代发",
		Keys:        []string{"enabled", "server", "nickname", "icon_url", "default_category", "use_proxy", "request_timeout"},
	},
	{
		ID: "sources", Title: "通知来源",
		Description: "宿主通知（notice.message）与四类业务直连事件的开关、类型过滤与元数据补全",
		Keys:        []string{"notice_enabled", "msgtypes", "include_directed", "dedup_seconds", "event_transfer", "event_subscribe", "event_download", "event_scraped", "enrich_metadata", "tmdb_image_mirror"},
	},
	{
		ID: "layout", Title: "排版与卡片",
		Description: "排版模式、主图布局、宽度、字号与高度（对应 MeoW 2.13.0 的排版配置项）",
		Keys:        []string{"render_mode", "layout_mode", "card_width", "rich_width", "body_font_size", "html_height"},
	},
	{
		ID: "fallback", Title: "降级与回退",
		Description: "MeoW 分档降级（413 重试）之外的宿主渠道回退策略",
		Keys:        []string{"fallback_channel", "fallback_on_uncertain"},
	},
	{
		ID: "stats", Title: "测试与统计",
		Description: "保存后测试推送、每日 23:55 定时统计报告与每日快照保留",
		Keys:        []string{"test_on_save", "daily_report_enabled", "stats_keep_days"},
	},
}

func fieldsForKeys(specs []pluginsdk.UIFormField, keys []string) []pluginsdk.UIFormField {
	index := make(map[string]pluginsdk.UIFormField, len(specs))
	for _, f := range specs {
		index[f.Key] = f
	}
	out := make([]pluginsdk.UIFormField, 0, len(keys))
	for _, k := range keys {
		if f, ok := index[k]; ok {
			out = append(out, f)
		}
	}
	return out
}

func historyColumns() []pluginsdk.UITableColumn {
	return []pluginsdk.UITableColumn{
		{Key: "time", Label: "时间", Type: "text", Width: "150px"},
		{Key: "category", Label: "分类", Type: "badge"},
		{Key: "title", Label: "标题", Type: "text"},
		{Key: "mode", Label: "版式", Type: "text"},
		{Key: "height", Label: "高度(px)", Type: "number", Mono: true},
		{Key: "status", Label: "状态", Type: "badge"},
		{Key: "detail", Label: "说明", Type: "text"},
	}
}

func dailyColumns() []pluginsdk.UITableColumn {
	return []pluginsdk.UITableColumn{
		{Key: "date", Label: "日期", Type: "text", Width: "110px"},
		{Key: "total", Label: "当日推送", Type: "number", Mono: true},
		{Key: "success", Label: "当日成功", Type: "number", Mono: true},
		{Key: "failed", Label: "当日失败", Type: "number", Mono: true},
		{Key: "partial", Label: "下限标记", Type: "boolean"},
		{Key: "total_success", Label: "累计成功", Type: "number", Mono: true},
		{Key: "total_failed", Label: "累计失败", Type: "number", Mono: true},
		{Key: "last_time", Label: "最近推送", Type: "text"},
	}
}

func historyActionBar() []pluginsdk.UIActionButton {
	return []pluginsdk.UIActionButton{
		{
			ID: "clear-request", Label: "清空记录", Variant: "danger", Action: "/history/clear", Method: "POST",
			ConfirmTitle: "清空推送记录", ConfirmMessage: "将登记清空请求；还需在 60 秒内点击「确认清空」才会永久删除最近 30 条记录并重置成功/失败统计。", RefreshAfter: true,
		},
		{
			ID: "clear-confirm", Label: "确认清空", Variant: "danger", Action: "/history/clear/confirm", Method: "POST",
			ConfirmTitle: "确认永久删除", ConfirmMessage: "将永久删除全部推送记录并重置统计，不可恢复。若登记后又有新推送，本次确认会被拒绝。", RefreshAfter: true,
		},
		{
			ID: "clear-cancel", Label: "取消清空", Variant: "secondary", Action: "/history/clear/cancel", Method: "POST", RefreshAfter: true,
		},
	}
}

func sendFields() []pluginsdk.UIFormField {
	return []pluginsdk.UIFormField{
		{Key: "send_title", Label: "标题", Type: "text", Default: "", Placeholder: "留空默认为 MoviePilot", ColSpan: 2},
		{Key: "send_text", Label: "正文（纯文本）", Type: "textarea", Default: "", ColSpan: 2,
			Placeholder: "多行「字段：值」在「富文本优先」模式下会排成表格", Help: "同时作为锁屏摘要与超限降级时的纯文本回退内容"},
		{Key: "send_rich_message", Label: "富文本内容（可选）", Type: "textarea", Default: "", ColSpan: 2,
			Placeholder: "<p><b>入库完成</b></p><table><tr><th>类别</th><td>电视剧</td></tr></table>", Help: "直接传入已生成的内容，不执行模板渲染；只保留白名单标签与属性"},
		{Key: "send_rich_message_format", Label: "富文本格式", Type: "select", Default: "markdown",
			Options: []pluginsdk.UIOption{{Label: "Markdown", Value: "markdown"}, {Label: "HTML", Value: "html"}}},
		{Key: "send_image", Label: "HTTPS 图片地址（可选）", Type: "text", Default: "", Placeholder: "https://…（仅接受 HTTPS）", ColSpan: 2,
			Help: "主图；TMDB 海报可用 https://image.tmdb.org/t/p/w500/… 并配合「TMDB 图片镜像」"},
		{Key: "send_link", Label: "点击跳转链接（可选）", Type: "text", Default: "", Placeholder: "https://…", ColSpan: 2,
			Help: "仅支持 http/https"},
		{Key: "send_category", Label: "分类（可选）", Type: "text", Default: "", Placeholder: "默认使用「默认分类」配置；最多 10 个字"},
		{Key: "send_render_mode", Label: "排版模式覆盖", Type: "select", Default: "follow",
			Options: []pluginsdk.UIOption{
				{Label: "跟随插件配置", Value: "follow"}, {Label: "智能适配", Value: "auto"}, {Label: "富文本优先", Value: "rich"},
				{Label: "强制 HTML 卡片", Value: "html"}, {Label: "始终纯文本", Value: "text"},
			}},
		{Key: "send_layout_mode", Label: "布局覆盖", Type: "select", Default: "follow",
			Options: []pluginsdk.UIOption{
				{Label: "跟随插件配置", Value: "follow"}, {Label: "智能双布局", Value: "auto"}, {Label: "左图右文", Value: "portrait"}, {Label: "上图下文", Value: "landscape"},
			}},
	}
}

// UISchema 返回声明式 JSON UI Schema（V3 / DeclarativeRenderer 渲染）：
// 顶部 KPI 指标（每次加载时由插件实时计算）+ 概览 / 配置 / 推送记录 / 手动发送 / 运行日志 五个标签页。
func (p *Plugin) UISchema(_ context.Context) (*pluginsdk.UISchema, error) {
	cfg := p.config()
	ov := p.overview()

	// ---- KPI ----
	rateTone := "neutral"
	if ov.Total > 0 {
		if ov.Failed > 0 {
			rateTone = "warning"
		} else {
			rateTone = "success"
		}
	}
	failedTone := "neutral"
	if ov.Failed > 0 {
		failedTone = "warning"
	}
	kpis := []pluginsdk.KPICard{
		{ID: "today", Label: "今日推送", Value: ov.TodayDisplay, Hint: fmt.Sprintf("累计 %d 次 · 图文占比 %s", ov.Total, ov.CardRatio), Tone: "info"},
		{ID: "rate", Label: "受理率", Value: ov.Rate, Hint: fmt.Sprintf("成功 %d · 失败/未确认 %d", ov.Success, ov.Failed), Tone: rateTone},
		{ID: "failed", Label: "失败 / 未确认", Value: fmt.Sprintf("%d", ov.Failed), Hint: "未确认含超时与 5xx，不计为已受理", Tone: failedTone},
		{ID: "last", Label: "最近推送", Value: ov.LastTime, Hint: ov.Strategy, Tone: "neutral"},
	}

	headerActions := []pluginsdk.UIActionButton{
		{ID: "test", Label: "发送测试", Variant: "primary", Action: "/test", Method: "POST", RefreshAfter: true, Payload: map[string]any{}},
		{ID: "stats-run", Label: "立即统计", Variant: "secondary", Action: "/stats/run", Method: "POST", RefreshAfter: true, Payload: map[string]any{}},
	}

	// ---- 概览 ----
	statusTone, statusTitle, statusDesc := "success", "已就绪", ""
	if ov.Ready {
		statusDesc = fmt.Sprintf("通知将推送到 MeoW 昵称「%s」（%s）；当前版式：%s。说明：高度为近似估算，主图按固定竖版比例排版，未实现像素级测量与图片比例探测。", cfg.Nickname, cfg.Server, ov.Strategy)
	} else {
		statusTone, statusTitle = "warning", "尚未就绪"
		statusDesc = strings.Join(ov.Warnings, "；")
	}
	overviewTab := pluginsdk.UITab{
		ID: "overview", Label: "概览",
		Sections: []pluginsdk.UISection{
			{ID: "status", Kind: pluginsdk.SectionKindAlert, Tone: statusTone, Title: statusTitle, Description: statusDesc},
			{
				ID: "strategy", Kind: pluginsdk.SectionKindAlert, Tone: "info", Title: "分档降级与统计口径",
				Description: "完整 HTML 卡片 → 极简保图 HTML（保留主图与 90 单元摘要）→ 纯文本摘要 → 短纯文本；仅当 MeoW 明确返回 413（HTTP 或业务码）才切换到下一档，预计超限的档位跳过。超时/5xx/响应异常记为「未确认」；429 与业务失败不重试。每条通知只计数一次。",
			},
			{
				ID: "daily_table", Kind: pluginsdk.SectionKindDataTable, Title: "每日统计",
				Description: "每天 23:55 由定时任务（daily_stats）汇总；也可点击顶部「立即统计」手动更新。每日快照与「每日统计报告」推送相互独立。",
				DataAction:  "/stats/daily", DataPath: "daily", Columns: dailyColumns(), EmptyText: "暂无每日统计，点击「立即统计」或等待 23:55 定时任务",
			},
		},
	}

	// ---- 配置 ----
	specs := configFieldSpecs()
	configSections := make([]pluginsdk.UISection, 0, len(configSectionPlan))
	for _, plan := range configSectionPlan {
		configSections = append(configSections, pluginsdk.UISection{
			ID: "cfg_" + plan.ID, Title: plan.Title, Description: plan.Description,
			Kind: pluginsdk.SectionKindForm, DataAction: "/config", SubmitAction: "/config", SubmitMethod: "POST",
			Fields: fieldsForKeys(specs, plan.Keys),
		})
	}
	configTab := pluginsdk.UITab{ID: "config", Label: "配置", Sections: configSections}

	// ---- 推送记录 ----
	historySections := make([]pluginsdk.UISection, 0, 3)
	if count, secs, active := p.store.PendingRemaining(); active {
		historySections = append(historySections, pluginsdk.UISection{
			ID: "pending_clear", Kind: pluginsdk.SectionKindAlert, Tone: "warning", Title: "待确认的清空请求",
			Description: fmt.Sprintf("已登记清空 %d 条记录并重置统计，请在 %d 秒内点击「确认清空」；期间有新推送将拒绝清空，可点击「取消清空」。", count, secs),
		})
	}
	historySections = append(historySections,
		pluginsdk.UISection{
			ID: "history_table", Kind: pluginsdk.SectionKindDataTable, Title: "最近推送记录",
			Description: "最多保留 30 条，最新在前；「已受理」表示 MeoW 接口确认接收，手机是否显示请以设备为准。清空需两步确认（60 秒内有效）。",
			DataAction:  "/history", DataPath: "history", Columns: historyColumns(), EmptyText: "暂无推送记录",
		},
		pluginsdk.UISection{ID: "history_actions", Kind: pluginsdk.SectionKindActionBar, Actions: historyActionBar()},
	)
	historyTab := pluginsdk.UITab{ID: "history", Label: "推送记录", Sections: historySections}

	// ---- 手动发送 ----
	sendSections := []pluginsdk.UISection{
		{
			ID: "send_form", Title: "手动发送到 MeoW", Kind: pluginsdk.SectionKindForm, SubmitAction: "/send", SubmitMethod: "POST",
			Description: "填写后点击本区块的提交按钮即发送（宿主对表单提交按钮统一显示为「保存配置」，此处不会修改插件配置）。同样能力可通过插件 API POST /send、MCP 工具 send_notice 与工作流动作 send_notice 调用。",
			Fields:      sendFields(),
		},
		{
			ID: "send_help", Kind: pluginsdk.SectionKindAlert, Tone: "info", Title: "接口与工作流",
			Description: "POST /send 与 /mcp/send_notice 接受 JSON：title、text、rich_message、rich_message_format（markdown|html）、image、link、category、render_mode（auto|rich|html|text）、layout_mode（auto|portrait|landscape）。工作流动作 /workflow/send_notice 接收 {action_id, params, context}，并可从 context 的 poster/backdrop/image/still 拾取 HTTPS 海报。",
		},
	}
	sendTab := pluginsdk.UITab{ID: "send", Label: "手动发送", Sections: sendSections}

	// ---- 运行日志 ----
	logTab := pluginsdk.UITab{
		ID: "logs", Label: "运行日志",
		Sections: []pluginsdk.UISection{
			{ID: "log_stream", Kind: pluginsdk.SectionKindLogStream, Title: "MeoW 插件专属日志", LogScope: "plugin:" + manifestID},
		},
	}

	return &pluginsdk.UISchema{
		SchemaVersion: pluginsdk.UISchemaVersion,
		PluginID:      manifestID,
		Title:         pluginTitle,
		Subtitle:      "参考 MeoW 2.13.0 在 Neo SDK 上重新设计：富文本与 HTTPS 图片卡片、413 分档降级、历史统计、类型过滤、测试发送与每日统计",
		RenderMode:    pluginsdk.RenderModeJSONSchema,
		KPIs:          kpis,
		HeaderActions: headerActions,
		Tabs:          []pluginsdk.UITab{overviewTab, configTab, historyTab, sendTab, logTab},
	}, nil
}
