package main

import (
	"context"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	filterAll        = "all"
	filterRetained   = "retained"
	filterUnretained = "unretained"
	filterUnknown    = "unknown"

	sortRetention = "retention"
	sortJoinAt    = "join_at"
	sortUpload    = "upload"
	sortRatio     = "ratio"

	kvPageFilter = "page_filter"
	kvPageSort   = "page_sort"
)

func validFilter(value string) bool {
	switch value {
	case filterAll, filterRetained, filterUnretained, filterUnknown:
		return true
	}
	return false
}

func validSort(value string) bool {
	switch value {
	case sortRetention, sortJoinAt, sortUpload, sortRatio:
		return true
	}
	return false
}

// StatePayload 是 /state 返回给 iframe 的完整数据：上游 get_form + get_page 组件树、
// 当前配置、仪表盘行数据与摘要。前端只需渲染，不自行计算保号结论。
type StatePayload struct {
	Config      map[string]any `json:"config"`
	Form        []any          `json:"form"`
	Page        []any          `json:"page"`
	Rows        []RowView      `json:"rows"`
	Summary     Summary        `json:"summary"`
	Filter      string         `json:"filter"`
	Sort        string         `json:"sort"`
	Version     string         `json:"version"`
	GeneratedAt string         `json:"generatedAt"`
	RuleCount   int            `json:"ruleCount"`
	RuleErrors  string         `json:"ruleErrors,omitempty"`
	Error       string         `json:"error,omitempty"`
}

func configDisplayMap(cfg Config) map[string]any {
	m := cfg.ToMap()
	// 与上游 get_form() 一致：onlyonce 是一次性动作，不持久化展示为 true。
	m["onlyonce"] = false
	sites := append([]string(nil), cfg.DonorSites...)
	if sites == nil {
		sites = []string{}
	}
	m["donor_sites"] = sites
	return m
}

func (p *Plugin) consumePageState(ctx context.Context) (string, string) {
	host := p.currentHost()
	activeFilter := filterAll
	activeSort := sortRetention
	if host != nil {
		var storedFilter string
		if found, err := host.KVGet(ctx, kvPageFilter, &storedFilter); err == nil {
			if found && strings.TrimSpace(storedFilter) != "" {
				if valid := strings.ToLower(strings.TrimSpace(storedFilter)); validFilter(valid) {
					activeFilter = valid
				}
				_ = host.KVDelete(ctx, kvPageFilter)
			}
		} else {
			pluginsdk.LogWarn("PTDepilerMp 读取页面筛选状态失败", map[string]any{"error": err.Error()})
		}
		var storedSort string
		if found, err := host.KVGet(ctx, kvPageSort, &storedSort); err == nil {
			if found && strings.TrimSpace(storedSort) != "" {
				if valid := strings.ToLower(strings.TrimSpace(storedSort)); validSort(valid) {
					activeSort = valid
				}
				_ = host.KVDelete(ctx, kvPageSort)
			}
		} else {
			pluginsdk.LogWarn("PTDepilerMp 读取页面排序状态失败", map[string]any{"error": err.Error()})
		}
	}
	p.mu.Lock()
	p.filter = activeFilter
	p.sort = activeSort
	p.mu.Unlock()
	return activeFilter, activeSort
}

// buildState 在每次页面/仪表盘取数时读取最新宿主快照并重算（Neo 无 SiteRefreshed 事件，
// 用取数时重算替代“站点刷新后自动重算”；纯本地只读，不访问 PT 站点）。
func (p *Plugin) buildState(ctx context.Context) (*StatePayload, error) {
	now := p.nowTime()
	_, refreshErr := p.refresh(ctx)

	p.mu.RLock()
	rows := append([]SiteRow(nil), p.rows...)
	sites := append([]pluginsdk.SiteSummary(nil), p.sites...)
	cfg := p.cfg
	repo := p.repo
	lastErr := p.lastError
	p.mu.RUnlock()
	if refreshErr != nil {
		lastErr = refreshErr.Error()
	}

	activeFilter, activeSort := p.consumePageState(ctx)
	allViews := rowViews(rows, now)
	summary := summarize(allViews)
	sortedForPage := sortViews(allViews, activeSort)
	filtered := filterViews(sortedForPage, activeFilter)
	// 仪表盘与上游一致：始终按 retention 排序并使用全部站点（本地过滤）。
	dashboardRows := sortViews(allViews, sortRetention)

	payload := &StatePayload{
		Config:      configDisplayMap(cfg),
		Form:        buildFormTree(donorSiteNames(sites)),
		Page:        buildPageTree(filtered, sortedForPage, summary, activeFilter, activeSort),
		Rows:        dashboardRows,
		Summary:     summary,
		Filter:      activeFilter,
		Sort:        activeSort,
		Version:     pluginVer,
		GeneratedAt: formatGeneratedAt(now),
		Error:       lastErr,
	}
	if repo != nil {
		payload.RuleCount = len(repo.Rules())
		if errs := repo.LoadErrors(); len(errs) > 0 {
			payload.RuleErrors = formatErrorList(errs)
		}
	}
	return payload, nil
}

// detailPayload 供 /dashboard 或测试使用的最小数据。
func (p *Plugin) detailPayload() map[string]any {
	now := p.nowTime()
	p.mu.RLock()
	rows := append([]SiteRow(nil), p.rows...)
	p.mu.RUnlock()
	allViews := rowViews(rows, now)
	sorted := sortViews(allViews, sortRetention)
	return map[string]any{
		"rows":        sorted,
		"summary":     summarize(allViews),
		"generatedAt": formatGeneratedAt(now),
	}
}

func (p *Plugin) nowTime() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}
