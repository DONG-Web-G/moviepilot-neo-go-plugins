package main

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	pluginID      = "SiteDailyStatistic"
	pluginName    = "站点每日数据统计"
	pluginVersion = "1.0.10"
	pluginBinary  = "sitedailystatistic"
	pluginDesc    = "自动统计和展示当天累计站点数据；移植自 xiangt920/MoviePilot-Plugins 的 SiteDailyStatistic v3.4（上游作者 Xiang），基于宿主站点用户快照与插件 KV 历史统计。"
	pluginAuthor  = "DONG-Web-G"
	authorURL     = "https://github.com/DONG-Web-G/moviepilot-neo-go-plugins"
	minCoreVer    = "1.0.19-0"

	upstreamRepo   = "xiangt920/MoviePilot-Plugins"
	upstreamCommit = "9fc46e1de4ac362f85984379e062e6c6d799b24f"
	upstreamVer    = "3.4"
	upstreamAuthor = "Xiang"

	logTag = "[SiteDailyStatistic] "

	defaultCron = "5 1 * * *"
	saveCron    = "59 23 * * *"

	jobRefreshID = "SiteDailyStatistic"
	jobSaveID    = "SiteDailyStatistic00"
)

func builtinManifest() pluginsdk.Manifest {
	m := pluginsdk.Manifest{
		APIVersion:       1,
		Runtime:          "binary",
		ID:               pluginID,
		StorageNamespace: pluginID,
		Name:             pluginName,
		Version:          pluginVersion,
		MinCoreVersion:   minCoreVer,
		Description:      pluginDesc,
		Author:           pluginAuthor,
		AuthorURL:        authorURL,
		Label:            "站点,统计,数据,PT,图表",
		Icon:             "icon.png",
		Order:            58,
		AuthLevel:        2,
		Binary:           pluginBinary,
		Permissions: []string{
			pluginsdk.PermConfigRead,
			pluginsdk.PermConfigWrite,
			pluginsdk.PermKVRead,
			pluginsdk.PermKVWrite,
			pluginsdk.PermSiteRead,
			pluginsdk.PermSiteUserDataRead,
			pluginsdk.PermNotifySend,
			pluginsdk.PermUIESM,
		},
		Resources: pluginsdk.ResourcesSpec{
			MaxMemoryMB: 128,
		},
		HTTPProxy: pluginsdk.HTTPProxySpec{
			Enabled:        true,
			MaxBodyMB:      4,
			MaxConcurrency: 4,
		},
		ActionRoutes: []pluginsdk.ActionRouteSpec{
			{Prefix: "/refresh", MinRole: "admin", TimeoutSeconds: 300},
			{Prefix: "/save", MinRole: "admin", TimeoutSeconds: 300},
			{Prefix: "/refresh_by_domain_daily", MinRole: "admin", TimeoutSeconds: 300},
		},
		// 上游 refresh() 通过 @eventmanager.register(PluginAction) 接收 /site_daily_statistic
		// 命令；Neo 侧以 manifest.commands + plugin.action 精准投递复刻。
		// 另订阅 site.userdata.refreshed（宿主保留事件，复用已授予的 site:userdata:read，
		// 不新增权限）：宿主刷新完站点快照后防抖同步插件每日 KV，避免读取陈旧快照。
		Events: []string{pluginsdk.EventPluginAction, pluginsdk.EventSiteUserDataRefreshed},
		Commands: []pluginsdk.PluginCommandSpec{
			{
				Cmd:      "/site_daily_statistic",
				Action:   siteDailyStatisticAction,
				Desc:     "站点每日数据统计",
				Category: "站点",
				Data:     map[string]any{"action": siteDailyStatisticAction},
			},
		},
		CronJobs: []pluginsdk.CronJobSpec{
			{
				ID:          jobRefreshID,
				Name:        "站点每日数据统计服务",
				Expr:        defaultCron,
				Action:      "/refresh",
				Description: "按配置周期读取宿主站点快照并保存当日统计数据",
			},
			{
				ID:          jobSaveID,
				Name:        "站点每日数据统计服务",
				Expr:        saveCron,
				Action:      "/save",
				Description: "每日 23:59 保存当日站点数据并推进增量基线",
			},
		},
		SidebarNav: []pluginsdk.SidebarNavItem{
			{NavKey: "main", Title: pluginName, Icon: "bar-chart-3", Section: "automation", Permission: "manage", Order: 58},
		},
		UI: pluginsdk.UISpec{
			Mode:          pluginsdk.RenderModeHybrid,
			IframeEntry:   "ui/index.html",
			MountProtocol: "iframe",
			DashboardWidget: &pluginsdk.DashboardWidgetSpec{
				ID:                 "overview",
				Title:              pluginName,
				Description:        "当天累计站点数据与汇总",
				Icon:               "Activity",
				Mode:               pluginsdk.DashboardWidgetModeESM,
				IframeEntry:        "ui/dashboard.html",
				MountProtocol:      "iframe",
				RefreshIntervalSec: 60,
				Size:               "full",
				Cols:               12,
				Order:              58,
			},
		},
	}
	m.Normalize()
	return m
}

// Manifest 优先读取同目录 manifest.yaml（运行态与测试单源真值），缺失时回退内置清单。
func (p *Plugin) Manifest() pluginsdk.Manifest {
	p.manifestOnce.Do(func() {
		if dir := strings.TrimSpace(os.Getenv(pluginsdk.EnvPluginDir)); dir != "" {
			if m, err := pluginsdk.LoadManifestFile(filepath.Join(dir, "manifest.yaml")); err == nil && m != nil {
				p.manifest = *m
				return
			}
		}
		if m, err := pluginsdk.LoadManifestFile("manifest.yaml"); err == nil && m != nil {
			p.manifest = *m
			return
		}
		p.manifest = builtinManifest()
	})
	return p.manifest
}

var (
	_ pluginsdk.Plugin              = (*Plugin)(nil)
	_ pluginsdk.UISchemaPlugin      = (*Plugin)(nil)
	_ pluginsdk.RuntimeStatusPlugin = (*Plugin)(nil)
	_ pluginsdk.CronPlugin          = (*Plugin)(nil)
	_ pluginsdk.HTTPProxyPlugin     = (*Plugin)(nil)
	_ pluginsdk.EventPlugin         = (*Plugin)(nil)
)
