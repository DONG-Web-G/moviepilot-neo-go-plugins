package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// siteDailyStatisticAction 是上游 get_command() 中 data.action 的动作标识。
const siteDailyStatisticAction = "site_daily_statistic"

// RefreshByDomainResult 是 /refresh_by_domain_daily 的 data 投影。
// 上游返回 site_user_info.to_dict()（含解析器内部与凭据字段）；Neo 只返回脱敏
// 站点快照（字段与每日数据一致）并补充 site_id/site_name/site_domain。
type RefreshByDomainResult struct {
	SiteData
	SiteID     int64  `json:"site_id"`
	SiteName   string `json:"site_name"`
	SiteDomain string `json:"site_domain"`
}

// refreshByDomain 复刻上游 refresh_by_domain：校验站点存在后刷新单个站点并返回
// 数据。Neo 不能主动抓取站点，只能读取宿主该站点最新成功快照；成功后按
// __refresh_site_data 的顺序触发未读消息/分享率提醒（不发汇总通知，不写插件
// 每日 KV——上游也只更新内存 _sites_data）。
// 失败文案与上游一致：站点不存在 / 刷新数据失败，未获取到数据。
func (p *Plugin) refreshByDomain(ctx context.Context, domain string) (*RefreshByDomainResult, string) {
	domain = strings.TrimSpace(domain)
	if domain == "" {
		return nil, "缺少 domain 参数"
	}
	host := p.hostClient()
	if host == nil {
		return nil, "宿主能力未就绪"
	}
	allSites, err := host.ListSites(ctx)
	if err != nil {
		return nil, "读取站点列表失败: " + err.Error()
	}
	site, ok := findSiteByDomain(allSites, domain)
	if !ok {
		return nil, fmt.Sprintf("站点 %s 不存在", domain)
	}
	resp, err := host.ListSiteUserData(ctx)
	if err != nil {
		return nil, "读取站点用户数据快照失败: " + err.Error()
	}
	var snap *pluginsdk.SiteUserDataItem
	if resp != nil {
		for i := range resp.Items {
			if resp.Items[i].SiteID == site.ID {
				snap = &resp.Items[i]
				break
			}
		}
	}
	if snap == nil || !usableSiteSnapshot(*snap) {
		return nil, fmt.Sprintf("站点 %s 刷新数据失败，未获取到数据", domain)
	}
	nowDate := p.now().Format("2006-01-02")
	name := siteDisplayName(site)
	data := siteDataFromSnapshot(site, *snap, nowDate)
	cfg := p.currentConfig()
	prev, perr := p.loadPrevSiteData(ctx, nowDate, name, cfg.RemoveFailed)
	if perr != nil {
		pluginsdk.LogWarn(logTag+"读取未读提醒基线失败", map[string]any{"error": perr.Error()})
	}
	// 上游 __refresh_site_data 的顺序：未读消息 → 分享率预警 → 写入 _sites_data。
	p.notifyUnread(ctx, name, prev.MessageUnread, snap.MessageUnread, cfg.SItemMsg)
	p.notifyLowRatio(ctx, name, snap.Ratio)
	return &RefreshByDomainResult{
		SiteData:   data,
		SiteID:     site.ID,
		SiteName:   name,
		SiteDomain: site.Domain,
	}, ""
}

// normalizeDomainKey 归一化域名/URL：去掉协议、路径、query、端口与 www. 前缀，
// 小写比较；上游 get_indexer(domain) 也要求归一化域名。
func normalizeDomainKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndex(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	if i := strings.LastIndex(s, ":"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSuffix(s, ".")
	s = strings.TrimPrefix(s, "www.")
	return s
}

// findSiteByDomain 按归一化域名精确匹配宿主站点（不按站点 ID/名称匹配，保持上游
// refresh_by_domain(domain, apikey) 的参数语义）。
func findSiteByDomain(sites []pluginsdk.SiteSummary, domain string) (pluginsdk.SiteSummary, bool) {
	want := normalizeDomainKey(domain)
	if want == "" {
		return pluginsdk.SiteSummary{}, false
	}
	for _, s := range sites {
		if normalizeDomainKey(s.Domain) == want {
			return s, true
		}
	}
	return pluginsdk.SiteSummary{}, false
}
