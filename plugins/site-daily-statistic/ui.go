package main

import (
	"context"
	"strconv"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func (p *Plugin) UISchema(ctx context.Context) (*pluginsdk.UISchema, error) {
	options := make([]SiteOption, 0)
	if host := p.hostClient(); host != nil {
		sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		sites, err := host.ListSites(sctx)
		cancel()
		if err == nil {
			options = siteOptionsFromSites(sites)
		} else {
			pluginsdk.LogWarn(logTag+"声明式 UI 读取站点选项失败", map[string]any{"error": err.Error()})
		}
	}
	return p.buildUISchema(options), nil
}

// buildUISchema 构造声明式回退界面（manifest 为 hybrid iframe 时宿主优先加载 ui/index.html）。
// 数据页按上游 get_page 的 9 列明细表暴露，配置页覆盖 get_form 的 10 个字段。
func (p *Plugin) buildUISchema(options []SiteOption) *pluginsdk.UISchema {
	return &pluginsdk.UISchema{
		SchemaVersion: pluginsdk.UISchemaVersion,
		PluginID:      pluginID,
		Title:         pluginName,
		Subtitle:      "自动统计和展示当天累计站点数据",
		RenderMode:    pluginsdk.RenderModeHybrid,
		Tabs: []pluginsdk.UITab{
			{
				ID:    "data",
				Label: "数据",
				Sections: []pluginsdk.UISection{
					{
						ID:         "sites",
						Title:      "站点数据",
						Kind:       pluginsdk.SectionKindDataTable,
						DataAction: "/state",
						DataPath:   "sites",
						EmptyText:  "暂无数据",
						Columns:    siteTableColumns(),
					},
				},
			},
			{
				ID:    "config",
				Label: "配置",
				Sections: []pluginsdk.UISection{
					{
						ID:           "settings",
						Kind:         pluginsdk.SectionKindForm,
						DataAction:   "/config",
						SubmitAction: "/config",
						SubmitMethod: "POST",
						Fields:       uiFormFields(options),
					},
				},
			},
		},
	}
}

func siteTableColumns() []pluginsdk.UITableColumn {
	return []pluginsdk.UITableColumn{
		{Key: "name", Label: "站点"},
		{Key: "username", Label: "用户名"},
		{Key: "user_level", Label: "用户等级"},
		{Key: "upload_text", Label: "上传量"},
		{Key: "download_text", Label: "下载量"},
		{Key: "ratio_text", Label: "分享率"},
		{Key: "bonus_text", Label: "魔力值"},
		{Key: "seeding_text", Label: "做种数"},
		{Key: "seeding_size_text", Label: "做种体积"},
	}
}

func uiFormFields(options []SiteOption) []pluginsdk.UIFormField {
	siteOptions := make([]pluginsdk.UIOption, 0, len(options))
	for _, opt := range options {
		siteOptions = append(siteOptions, pluginsdk.UIOption{
			Label: opt.Title,
			Value: strconv.FormatInt(opt.Value, 10),
		})
	}
	return []pluginsdk.UIFormField{
		{Key: "enabled", Label: "启用插件", Type: "boolean", Default: false},
		{Key: "notify", Label: "发送通知", Type: "boolean", Default: true},
		{Key: "onlyonce", Label: "立即运行一次", Type: "boolean", Default: false},
		{Key: "cron", Label: "执行周期", Type: "cron", Placeholder: "5位cron表达式，留空自动", Default: defaultCron},
		{Key: "queue_cnt", Label: "队列数量", Type: "number", Default: defaultQueueCnt},
		{
			Key: "statistic_type", Label: "统计类型", Type: "select", Default: "all",
			Options: []pluginsdk.UIOption{
				{Label: "全量", Value: "all"},
				{Label: "增量", Value: "add"},
			},
		},
		{
			Key: "dashboard_type", Label: "仪表板组件", Type: "select", Default: "today",
			Options: []pluginsdk.UIOption{
				{Label: "今日数据", Value: "today"},
				{Label: "汇总数据", Value: "total"},
				{Label: "所有数据", Value: "all"},
			},
		},
		{
			Key: "statistic_sites", Label: "统计站点", Type: "multiselect", ColSpan: 2,
			Options: siteOptions, Default: []string{},
		},
		{Key: "sitemsg", Label: "站点未读消息", Type: "boolean", Default: true},
		{Key: "remove_failed", Label: "移除失效站点", Type: "boolean", Default: false},
	}
}
