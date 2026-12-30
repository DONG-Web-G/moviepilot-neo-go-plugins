package main

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const notificationMType = "站点"

// sendSiteNotification 发送站点类别通知；失败只记录日志，不中断统计刷新。
func (p *Plugin) sendSiteNotification(ctx context.Context, title, text string) {
	host := p.hostClient()
	if host == nil {
		return
	}
	res, err := host.SendMessage(ctx, pluginsdk.NotifyMessageRequest{
		MType: notificationMType,
		Title: title,
		Text:  text,
	})
	if err != nil || res == nil || !res.Success {
		msg := "通知渠道未匹配或未启用"
		if err != nil {
			msg = err.Error()
		}
		pluginsdk.LogWarn(logTag+"发送站点通知失败", map[string]any{"title": title, "error": msg})
	}
}

// notifyUnread 复刻 __notify_unread_msg：仅未读数量发生变化时提醒。
// 宿主快照不提供站内信正文，因此始终使用上游的回退文案（仅标题）。
func (p *Plugin) notifyUnread(ctx context.Context, name string, prevUnread, newUnread int, enabled bool) {
	if !enabled {
		return
	}
	if newUnread <= 0 {
		return
	}
	if prevUnread == newUnread {
		return
	}
	title := fmt.Sprintf("站点 %s 收到 %d 条新消息，请登陆查看", name, newUnread)
	p.sendSiteNotification(ctx, title, "")
}

// notifyLowRatio 复刻分享率 <1 的预警；上游对每次刷新都会发送，ratio 为 0 时跳过。
func (p *Plugin) notifyLowRatio(ctx context.Context, name string, ratio float64) {
	if ratio == 0 || ratio >= 1 {
		return
	}
	title := "【站点分享率低预警】"
	text := fmt.Sprintf("站点 %s 分享率 %s，请注意！", name, formatPyFloat(ratio))
	p.sendSiteNotification(ctx, title, text)
}

type digestEntry struct {
	name     string
	upload   int64
	download int64
	text     string
}

// buildRefreshDigest 复刻 refresh_all_site_data 的完成通知：
// - notify=false 或汇总值为 0 时不发送；
// - add 模式对存在基线数据的站点做差值；all 模式显示累计全量；
// - 只包含 upload>0 或 download>0 的站点；按（增量）上传量倒序；
// - 首行为【汇总】，分隔符与文案与上游逐字符一致。
func buildRefreshDigest(cfg Config, nowDate string, sitesData, baseline map[string]SiteData) (string, string, bool) {
	entries := make([]digestEntry, 0, len(sitesData))
	var incUploads, incDownloads int64
	for _, name := range orderedSiteNames(sitesData) {
		d := sitesData[name]
		upload, download := d.Upload, d.Download
		if cfg.StatisticType == "add" {
			if base, ok := baseline[name]; ok {
				upload -= base.Upload
				download -= base.Download
			}
		}
		if upload <= 0 && download <= 0 {
			continue
		}
		incUploads += upload
		incDownloads += download
		dateSuffix := ""
		if d.UpdatedAt != "" && d.UpdatedAt != nowDate {
			dateSuffix = "（" + d.UpdatedAt + "）"
		}
		text := "【" + name + "】" + dateSuffix + "\n" +
			"上传量：" + formatCompactSize(upload) + "\n" +
			"下载量：" + formatCompactSize(download) + "\n" +
			"————————————"
		entries = append(entries, digestEntry{name: name, upload: upload, download: download, text: text})
	}
	if incUploads == 0 && incDownloads == 0 {
		return "", "", false
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].upload != entries[j].upload {
			return entries[i].upload > entries[j].upload
		}
		if entries[i].download != entries[j].download {
			return entries[i].download > entries[j].download
		}
		return entries[i].name < entries[j].name
	})
	lines := make([]string, 0, len(entries)+1)
	lines = append(lines, "【汇总】\n"+
		"总上传："+formatCompactSize(incUploads)+"\n"+
		"总下载："+formatCompactSize(incDownloads)+"\n"+
		"————————————")
	for _, e := range entries {
		lines = append(lines, e.text)
	}
	return "站点数据统计", strings.Join(lines, "\n"), true
}

// refreshAllSiteData 是上游 refresh_all_site_data 的 Neo 实现：
// 读取宿主最新站点快照并落盘为当日数据，按配置发送完成/未读/分享率通知。
// save=true 表示 23:59 保存任务（推进 last_update_time）。
func (p *Plugin) refreshAllSiteData(ctx context.Context, save bool) error {
	p.refreshMu.Lock()
	defer p.refreshMu.Unlock()

	host := p.hostClient()
	if host == nil {
		return fmt.Errorf("宿主能力未就绪")
	}
	cfg := p.currentConfig()
	now := p.now()
	todayDate := now.Format("2006-01-02")

	allSites, err := host.ListSites(ctx)
	if err != nil {
		return fmt.Errorf("读取站点列表失败: %w", err)
	}

	// 过滤已删除站点：上游在 init_plugin 与 SiteDeleted 事件中清理选择。
	if len(cfg.StatisticSites) > 0 && len(allSites) > 0 {
		valid := make(map[int64]bool, len(allSites))
		for _, s := range allSites {
			valid[s.ID] = true
		}
		kept, changed := filterSiteIDs(cfg.StatisticSites, valid)
		if changed {
			if len(kept) == 0 {
				// 上游 SiteDeleted 事件：所选站点全部被删除时移除选择并禁用插件。
				cfg = p.persistSelectionDisabled(ctx)
				pluginsdk.LogWarn(logTag+"统计站点选择已全部失效，插件已自动禁用", nil)
				return nil
			}
			cfg = p.persistSelection(ctx, kept)
		}
	}

	eligible := make([]pluginsdk.SiteSummary, 0, len(allSites))
	for _, s := range allSites {
		if s.Public || !s.Enabled {
			continue
		}
		eligible = append(eligible, s)
	}
	if len(eligible) == 0 {
		return nil
	}
	refreshSites := eligible
	if len(cfg.StatisticSites) > 0 {
		want := make(map[int64]bool, len(cfg.StatisticSites))
		for _, id := range cfg.StatisticSites {
			want[id] = true
		}
		filtered := make([]pluginsdk.SiteSummary, 0, len(eligible))
		for _, s := range eligible {
			if want[s.ID] {
				filtered = append(filtered, s)
			}
		}
		refreshSites = filtered
	}
	if len(refreshSites) == 0 {
		return nil
	}
	refreshNames := make(map[string]bool, len(refreshSites))
	for _, s := range refreshSites {
		refreshNames[siteDisplayName(s)] = true
	}

	// 读取基线：add 模式或 remove_failed=false 时加载 last_update_time 对应数据。
	lastUpdate, err := p.loadLastUpdateTime(ctx)
	if err != nil {
		return err
	}
	baseline := map[string]SiteData{}
	if cfg.StatisticType == "add" || !cfg.RemoveFailed {
		if lastUpdate != "" {
			base, found, lerr := p.loadDay(ctx, lastUpdate)
			if lerr != nil {
				return lerr
			}
			if found {
				baseline = base
			}
		}
	}

	// 初始化：默认保留今日已获取的数据（仅本次刷新站点），remove_failed=true 时从空开始。
	sitesData := map[string]SiteData{}
	if !cfg.RemoveFailed {
		if oldToday, found, lerr := p.loadDay(ctx, todayDate); lerr != nil {
			return lerr
		} else if found {
			for name, d := range oldToday {
				if refreshNames[name] {
					sitesData[name] = d
				}
			}
		}
	}

	resp, err := host.ListSiteUserData(ctx)
	if err != nil {
		return fmt.Errorf("读取站点用户数据快照失败: %w", err)
	}
	byID := make(map[int64]pluginsdk.SiteUserDataItem)
	if resp != nil {
		for _, item := range resp.Items {
			byID[item.SiteID] = item
		}
	}

	sortedSites := append([]pluginsdk.SiteSummary(nil), refreshSites...)
	sort.Slice(sortedSites, func(i, j int) bool {
		if sortedSites[i].Name != sortedSites[j].Name {
			return sortedSites[i].Name < sortedSites[j].Name
		}
		return sortedSites[i].ID < sortedSites[j].ID
	})

	for _, site := range sortedSites {
		name := siteDisplayName(site)
		snap, ok := byID[site.ID]
		if !ok {
			// 宿主仅返回成功快照：缺快照的站点在 remove_failed=false 时保留当日旧值，
			// 在 remove_failed=true 时从当日数据中消失（上游“移除失效站点”的近似）。
			continue
		}
		updatedAt := strings.TrimSpace(snap.UpdatedDay)
		if updatedAt == "" && len(snap.UpdatedAt) >= 10 {
			updatedAt = snap.UpdatedAt[:10]
		}
		if updatedAt == "" {
			updatedAt = todayDate
		}
		data := SiteData{
			Upload:        snap.Upload,
			Username:      snap.Username,
			UserLevel:     snap.UserLevel,
			JoinAt:        snap.JoinAt,
			Download:      snap.Download,
			Ratio:         snap.Ratio,
			Seeding:       snap.Seeding,
			SeedingSize:   snap.SeedingSize,
			Leeching:      snap.Leeching,
			Bonus:         snap.Bonus,
			URL:           site.Domain,
			ErrMsg:        "",
			MessageUnread: snap.MessageUnread,
			UpdatedAt:     updatedAt,
		}
		prev := sitesData[name]
		// 上游顺序：未读消息 → 分享率预警 → 写入 _sites_data。
		p.notifyUnread(ctx, name, prev.MessageUnread, snap.MessageUnread, cfg.SItemMsg)
		p.notifyLowRatio(ctx, name, snap.Ratio)
		sitesData[name] = data
	}

	if cfg.Notify {
		if title, text, ok := buildRefreshDigest(cfg, todayDate, sitesData, baseline); ok {
			p.sendSiteNotification(ctx, title, text)
		}
	}

	if err := p.saveDay(ctx, todayDate, sitesData); err != nil {
		return err
	}
	hasBaseline := lastUpdate != ""
	if hasBaseline && save {
		if err := p.saveLastUpdateTime(ctx, todayDate); err != nil {
			return err
		}
		pluginsdk.LogInfo(logTag+"保存新的一天的数据", map[string]any{"date": todayDate})
	} else if !hasBaseline && cfg.StatisticType == "add" {
		if err := p.saveLastUpdateTime(ctx, todayDate); err != nil {
			return err
		}
	}
	pluginsdk.LogInfo(logTag+"站点数据刷新完成", map[string]any{
		"sites": len(sitesData), "today": todayDate, "save": save,
		"statistic_type": cfg.StatisticType, "remove_failed": cfg.RemoveFailed,
	})
	return nil
}

func siteDisplayName(site pluginsdk.SiteSummary) string {
	name := strings.TrimSpace(site.Name)
	if name == "" {
		name = strings.TrimSpace(site.Domain)
	}
	return name
}

// persistSelection 在站点被删除后写回清理后的选择；失败只告警。
func (p *Plugin) persistSelection(ctx context.Context, kept []int64) Config {
	p.configMu.Lock()
	defer p.configMu.Unlock()
	p.mu.Lock()
	cfg := p.cfg
	if len(cfg.StatisticSites) == len(kept) {
		same := true
		for i := range kept {
			if cfg.StatisticSites[i] != kept[i] {
				same = false
				break
			}
		}
		if same {
			p.mu.Unlock()
			return cfg
		}
	}
	cfg.StatisticSites = append([]int64(nil), kept...)
	cfg.OnlyOnce = false
	p.cfg = cfg
	saved := cfg.ToMap()
	p.mu.Unlock()
	if host := p.hostClient(); host != nil {
		if err := host.ConfigSave(ctx, saved); err != nil {
			pluginsdk.LogWarn(logTag+"写回清理后的统计站点失败", map[string]any{"error": err.Error()})
		}
	}
	return cfg
}

// persistSelectionDisabled 复刻上游 SiteDeleted 事件中“所选站点全部删除后禁用插件”的行为。
func (p *Plugin) persistSelectionDisabled(ctx context.Context) Config {
	p.configMu.Lock()
	defer p.configMu.Unlock()
	p.mu.Lock()
	cfg := p.cfg
	cfg.StatisticSites = []int64{}
	cfg.Enabled = false
	cfg.OnlyOnce = false
	p.cfg = cfg
	saved := cfg.ToMap()
	p.mu.Unlock()
	if host := p.hostClient(); host != nil {
		if err := host.ConfigSave(ctx, saved); err != nil {
			pluginsdk.LogWarn(logTag+"写回自动禁用配置失败", map[string]any{"error": err.Error()})
		}
	}
	return cfg
}
