package main

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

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
		} else if res != nil && strings.TrimSpace(res.Message) != "" {
			msg = strings.TrimSpace(res.Message)
		}
		if isChannelUnconfiguredReason(msg) {
			// 宿主未配置任何通知渠道（或未开启「站点」分类）时，站点类通知本就无法投递；
			// 这属于部署配置缺失而不是插件运行失败，记为 INFO 并给出明确提示，避免每轮刷新刷 WARN。
			pluginsdk.LogInfo(logTag+"未配置可用通知渠道，跳过站点通知（如需接收请到 Neo 设置→通知渠道 添加渠道并勾选「站点」分类）", map[string]any{"title": title, "reason": msg})
			return
		}
		pluginsdk.LogWarn(logTag+"发送站点通知失败", map[string]any{"title": title, "error": msg})
	}
}

// isChannelUnconfiguredReason 判断宿主返回是否为「没有可用通知渠道/未勾选分类」这类配置缺失原因。
func isChannelUnconfiguredReason(msg string) bool {
	m := strings.TrimSpace(msg)
	for _, kw := range []string{
		"通知渠道未匹配或未启用",
		"通知渠道未注册",
		"没有匹配的可发送通知渠道",
	} {
		if strings.Contains(m, kw) {
			return true
		}
	}
	return false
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
	// 上游 `if ratio and float(ratio) < 1`：NaN 比较为 False，不告警。
	if math.IsNaN(ratio) || ratio == 0 || ratio >= 1 {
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
	return p.refreshAllSiteDataOpts(ctx, save, true)
}

// refreshAllSiteDataOpts 执行快照聚合落盘；allowNotify=false 供后台事件同步使用，
// 避免宿主每次站点刷新都额外触发汇总/分享率/未读通知打扰用户。
func (p *Plugin) refreshAllSiteDataOpts(ctx context.Context, save bool, allowNotify bool) error {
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
		kept, changed, allInvalid := reconcileSelection(cfg.StatisticSites, allSites)
		if changed {
			if allInvalid {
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

	// 读取基线：仅 add 模式或 remove_failed=false 时读取 last_update_time。
	// 上游 all + remove_failed=true 会跳过该分支，稍后引用 last_update_time 时
	// 触发 UnboundLocalError；按既定修复“未设置时视为空”：该组合不读取基线，
	// /save 也不会推进 last_update_time。
	lastUpdate := ""
	baseline := map[string]SiteData{}
	if cfg.StatisticType == "add" || !cfg.RemoveFailed {
		var lerr error
		lastUpdate, lerr = p.loadLastUpdateTime(ctx)
		if lerr != nil {
			return lerr
		}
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

	// 初始化 _sites_data：
	// - remove_failed=false 且今日已存数据非空：只保留本次刷新站点的今日旧值；
	// - 今日已存为空（如新一天首轮）：上游进程内存保留上次刷新结果（v3.1/v3.2
	//   “无法获取数据时不丢历史/当日数据”），这里取上一个已存日期中本次刷新站点
	//   的数据作近似，避免首轮缺快照站点直接消失（陈旧 updated_at 随旧数据保留）；
	// - remove_failed=true：从空开始（上游字面实现仍保留内存旧值，但其语义是
	//   “移除失效站点”，Neo 宿主只给最新成功快照，按 README 约定近似为丢弃）。
	// prevSitesData 仅用于未读消息 prev 比较：remove_failed=true 时上游内存仍保留
	// 旧值，取“上一已存日期 + 今日已存”的最新值，避免未读数不变却每次刷新都提醒。
	oldTodayRaw, oldTodayFound, lerr := p.loadDay(ctx, todayDate)
	if lerr != nil {
		return lerr
	}
	_, prevDayRaw, _, lerr := p.loadPrevDay(ctx, todayDate)
	if lerr != nil {
		return lerr
	}
	oldToday := filterSiteData(oldTodayRaw, refreshNames)
	prevDayData := filterSiteData(prevDayRaw, refreshNames)
	prevSitesData := make(map[string]SiteData)
	if cfg.RemoveFailed {
		for name, d := range prevDayData {
			prevSitesData[name] = d
		}
		for name, d := range oldToday {
			prevSitesData[name] = d
		}
	} else if oldTodayFound && len(oldTodayRaw) > 0 {
		for name, d := range oldToday {
			prevSitesData[name] = d
		}
	} else {
		for name, d := range prevDayData {
			prevSitesData[name] = d
		}
	}
	sitesData := map[string]SiteData{}
	if !cfg.RemoveFailed {
		for name, d := range prevSitesData {
			sitesData[name] = d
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
		if !ok || !usableSiteSnapshot(snap) {
			// 缺可用快照（或 #590 从未成功仅失败的占位投影）的站点在
			// remove_failed=false 时保留当日/昨日旧值，在 remove_failed=true 时
			// 从当日数据中消失（上游“移除失效站点”的近似）。
			continue
		}
		data := siteDataFromSnapshot(site, snap, todayDate)
		prev, hasPrev := sitesData[name]
		if !hasPrev {
			prev = prevSitesData[name]
		}
		// 快照用户名未解析出来时保留最近一次非空用户名，避免空串覆盖已知值。
		if strings.TrimSpace(data.Username) == "" && strings.TrimSpace(prev.Username) != "" {
			data.Username = prev.Username
		}
		// 站点改版导致的字段级残缺保护：缺失/疑似归零字段沿用上次有效值并标记未知，避免把残缺快照写成真实 0/空。
		if guarded := preserveStaleFields(&data, prev); len(guarded) > 0 {
			pluginsdk.LogInfo(logTag+"快照字段疑似缺失，已沿用上次有效值", map[string]any{"site": name, "fields": strings.Join(guarded, ",")})
		}
		// 上游顺序：未读消息 → 分享率预警 → 写入 _sites_data。
		if allowNotify {
			p.notifyUnread(ctx, name, prev.MessageUnread, snap.MessageUnread, cfg.SItemMsg)
			p.notifyLowRatio(ctx, name, snap.Ratio)
		}
		sitesData[name] = data
	}

	if cfg.Notify && allowNotify {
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

// preserveStaleFields 对残缺快照做字段级保护，返回被保留的字段名：
//   - 文本字段（等级/注册时间）为空时沿用上次非空值；
//   - 上传量/下载量为单调递增累计值，新值为 0 而历史为正时必然异常，沿用旧值；
//   - 魔力值为 0 而历史为正时可能解析失败（也可能恰好消费完，属可接受取舍），沿用旧值并标记 BonusUnknown。
func preserveStaleFields(data *SiteData, prev SiteData) []string {
	if data == nil {
		return nil
	}
	var kept []string
	if strings.TrimSpace(data.UserLevel) == "" && strings.TrimSpace(prev.UserLevel) != "" {
		data.UserLevel = prev.UserLevel
		kept = append(kept, "user_level")
	}
	if strings.TrimSpace(data.JoinAt) == "" && strings.TrimSpace(prev.JoinAt) != "" {
		data.JoinAt = prev.JoinAt
		kept = append(kept, "join_at")
	}
	if data.Upload <= 0 && prev.Upload > 0 {
		data.Upload = prev.Upload
		kept = append(kept, "upload")
	}
	if data.Download <= 0 && prev.Download > 0 {
		data.Download = prev.Download
		kept = append(kept, "download")
	}
	if data.Bonus <= 0 && prev.Bonus > 0 {
		data.Bonus = prev.Bonus
		data.BonusUnknown = true
		kept = append(kept, "bonus")
	}
	return kept
}

func siteDisplayName(site pluginsdk.SiteSummary) string {
	name := strings.TrimSpace(site.Name)
	if name == "" {
		name = strings.TrimSpace(site.Domain)
	}
	return name
}

// filterSiteData 只保留站点名在 names 中的数据，保持上游“按本次刷新站点名筛选旧数据”。
func filterSiteData(data map[string]SiteData, names map[string]bool) map[string]SiteData {
	out := make(map[string]SiteData)
	if len(data) == 0 || len(names) == 0 {
		return out
	}
	for name, d := range data {
		if names[name] {
			out[name] = d
		}
	}
	return out
}

// loadPrevSiteData 取某站点用于未读 prev 比较的最近已存数据：
//   - remove_failed=false：当日已存数据非空时只用当日（上游 old_sites_data 会替换内存），
//     当日为空时才回退上一已存日期；
//   - remove_failed=true：上游内存保留上次刷新值，因此先取当日、再回退上一已存日期。
func (p *Plugin) loadPrevSiteData(ctx context.Context, todayDate, name string, removeFailed bool) (SiteData, error) {
	oldToday, found, err := p.loadDay(ctx, todayDate)
	if err != nil {
		return SiteData{}, err
	}
	if found {
		if d, ok := oldToday[name]; ok {
			return d, nil
		}
	}
	if !removeFailed && found && len(oldToday) > 0 {
		return SiteData{}, nil
	}
	_, prevDay, _, err := p.loadPrevDay(ctx, todayDate)
	if err != nil {
		return SiteData{}, err
	}
	return prevDay[name], nil
}

// usableSiteSnapshot 判断 ListSiteUserData 条目是否携带可用的历史/成功数值快照。
// 宿主 #590（site.userdata_status.v1）对“从未成功、最近刷新失败”的站点返回最小投影：
// LastRefreshOK=false 且 UpdatedDay/UpdatedAt 均为空、数值全 0。这类占位行不能当作
// 当日 0 值成功数据写入统计。若条目保留了历史成功日期（UpdatedDay/UpdatedAt 非空），
// 其数值就是最后一次成功快照，仍可正常参与统计；旧宿主不返回 LastRefreshOK（nil）时
// 维持原有行为。
func usableSiteSnapshot(snap pluginsdk.SiteUserDataItem) bool {
	if snap.LastRefreshOK != nil && !*snap.LastRefreshOK &&
		strings.TrimSpace(snap.UpdatedDay) == "" && strings.TrimSpace(snap.UpdatedAt) == "" {
		return false
	}
	return true
}

// siteDataFromSnapshot 把宿主用户快照投影为上游 _sites_data 字段。
// updated_at 取宿主快照的 updated_day（无则 updated_at 前 10 位，再退化为今日），
// 用于保留陈旧日期后缀；上游实时抓取时写的是抓取当日。
func siteDataFromSnapshot(site pluginsdk.SiteSummary, snap pluginsdk.SiteUserDataItem, todayDate string) SiteData {
	updatedAt := strings.TrimSpace(snap.UpdatedDay)
	if updatedAt == "" && len(snap.UpdatedAt) >= 10 {
		updatedAt = snap.UpdatedAt[:10]
	}
	if updatedAt == "" {
		updatedAt = todayDate
	}
	url := strings.TrimSpace(site.Domain)
	if url == "" {
		url = strings.TrimSpace(snap.Domain)
	}
	sizeUnknown := false
	if snap.SeedingSizeKnown != nil && !*snap.SeedingSizeKnown {
		sizeUnknown = true
	} else if snap.SeedingSizeKnown == nil && snap.Seeding > 0 && snap.SeedingSize <= 0 {
		// 兼容未提供 SeedingSizeKnown 的旧宿主：有做种数但体积为 0 视为未知而非真实 0。
		sizeUnknown = true
	}
	seedingSize := snap.SeedingSize
	if sizeUnknown {
		seedingSize = 0
	}
	return SiteData{
		Upload:             snap.Upload,
		Username:           snap.Username,
		UserLevel:          snap.UserLevel,
		JoinAt:             snap.JoinAt,
		Download:           snap.Download,
		Ratio:              snap.Ratio,
		Seeding:            snap.Seeding,
		SeedingSize:        seedingSize,
		SeedingSizeUnknown: sizeUnknown,
		Leeching:           snap.Leeching,
		Bonus:              snap.Bonus,
		URL:                url,
		ErrMsg:             "",
		MessageUnread:      snap.MessageUnread,
		UpdatedAt:          updatedAt,
	}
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
	p.cfg = cfg
	saved := cfg.ToMap()
	p.mu.Unlock()
	if host := p.hostClient(); host != nil {
		if err := saveConfigPreserving(ctx, host, saved); err != nil {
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
		if err := saveConfigPreserving(ctx, host, saved); err != nil {
			pluginsdk.LogWarn(logTag+"写回自动禁用配置失败", map[string]any{"error": err.Error()})
		}
	}
	return cfg
}

// cleanupStatisticSitesAtInit 复刻上游 init_plugin 的初始化清理：
// 在 ListSites 成功且非空时按现存站点过滤 statistic_sites、按站点顺序归一，
// 有变化才回写配置；全部失效时按 SiteDeleted 语义清空选择并禁用插件。
// 列表读取失败或为空时保护性跳过，避免误清空用户选择。
// 清理不改动 onlyonce，确保同一次 Init 后续的“立即运行一次”仍能执行。
func (p *Plugin) cleanupStatisticSitesAtInit(ctx context.Context, cfg Config) Config {
	host := p.hostClient()
	if len(cfg.StatisticSites) == 0 || host == nil {
		return cfg
	}
	sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	sites, err := host.ListSites(sctx)
	cancel()
	if err != nil {
		pluginsdk.LogWarn(logTag+"初始化清理统计站点：读取站点列表失败，保留现有选择", map[string]any{"error": err.Error()})
		return cfg
	}
	if len(sites) == 0 {
		// 保护性跳过：ListSites 暂空不能视为站点全部删除。
		return cfg
	}
	kept, changed, allInvalid := reconcileSelection(cfg.StatisticSites, sites)
	if !changed {
		return cfg
	}
	if allInvalid {
		// 全部选中站点已失效：按 SiteDeleted 语义清空选择并禁用；同时复位 onlyonce，
		// 避免禁用后仍以空选择执行刷新（空选择在上游等价“全部站点”，会造成误统计）。
		// 上游 SiteDeleted 本身不清 onlyonce，但其重启后会统计全部站点，Neo 不复刻该边界。
		updated := p.persistSelectionDisabled(ctx)
		pluginsdk.LogWarn(logTag+"初始化时统计站点选择已全部失效，插件已自动禁用", nil)
		return updated
	}
	return p.persistSelection(ctx, kept)
}
