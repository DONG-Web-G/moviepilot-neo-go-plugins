package main

import (
	"context"
	"sort"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// SiteOption 是 VSelect 的站点选项（title=站点名，value=宿主 site.id）。
type SiteOption struct {
	Title string `json:"title"`
	Value int64  `json:"value"`
}

// SiteRow 是详情页明细表的一行，文本列已在服务端按上游规则格式化。
type SiteRow struct {
	Name               string  `json:"name"`
	Username           string  `json:"username"`
	UserLevel          string  `json:"user_level"`
	Upload             int64   `json:"upload"`
	Download           int64   `json:"download"`
	Ratio              float64 `json:"ratio"`
	Bonus              float64 `json:"bonus"`
	BonusUnknown       bool    `json:"bonus_unknown,omitempty"`
	Seeding            int     `json:"seeding"`
	SeedingSize        int64   `json:"seeding_size"`
	UploadText         string  `json:"upload_text"`
	DownloadText       string  `json:"download_text"`
	RatioText          string  `json:"ratio_text"`
	BonusText          string  `json:"bonus_text"`
	SeedingText        string  `json:"seeding_text"`
	SeedingSizeText    string  `json:"seeding_size_text"`
	SeedingSizeUnknown bool    `json:"seeding_size_unknown,omitempty"`
	UpdatedAt          string  `json:"updated_at,omitempty"`
}

// TotalsView 是 4 张总量卡的展示值。
type TotalsView struct {
	Upload          int64  `json:"upload"`
	Download        int64  `json:"download"`
	Seeding         int    `json:"seeding"`
	SeedingSize     int64  `json:"seeding_size"`
	UploadText      string `json:"upload_text"`
	DownloadText    string `json:"download_text"`
	SeedingText     string `json:"seeding_text"`
	SeedingSizeText string `json:"seeding_size_text"`
}

// PieView 是一个 VApexChart pie 的服务端投影。
type PieView struct {
	Title  string    `json:"title"`
	Labels []string  `json:"labels"`
	Series []float64 `json:"series"`
}

// StateView 是 /state、页面与仪表盘共享的数据视图。
type StateView struct {
	Config        map[string]any `json:"config"`
	SiteOptions   []SiteOption   `json:"site_options"`
	Today         string         `json:"today"`
	DashboardType string         `json:"dashboard_type"`
	HasData       bool           `json:"has_data"`
	Sites         []SiteRow      `json:"sites"`
	Totals        TotalsView     `json:"totals"`
	TodayUpload   PieView        `json:"today_upload"`
	TodayDownload PieView        `json:"today_download"`
}

// orderedSiteNames 按 upload 降序（同名稳定按名称升序）返回站点 key。
func orderedSiteNames(data map[string]SiteData) []string {
	names := make([]string, 0, len(data))
	for name := range data {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		di, dj := data[names[i]], data[names[j]]
		if di.Upload != dj.Upload {
			return di.Upload > dj.Upload
		}
		return names[i] < names[j]
	})
	return names
}

func buildSiteRows(todayData map[string]SiteData) []SiteRow {
	rows := make([]SiteRow, 0, len(todayData))
	for _, name := range orderedSiteNames(todayData) {
		d := todayData[name]
		sizeText := formatCompactSize(d.SeedingSize)
		if d.SeedingSizeUnknown {
			sizeText = "未知"
		}
		bonusText := formatBonus(d.Bonus)
		if d.BonusUnknown {
			bonusText = "未知"
		}
		rows = append(rows, SiteRow{
			Name:               name,
			Username:           formatSiteUsername(d.Username),
			UserLevel:          formatSiteLevel(d.UserLevel),
			Upload:             d.Upload,
			Download:           d.Download,
			Ratio:              d.Ratio,
			Bonus:              d.Bonus,
			BonusUnknown:       d.BonusUnknown,
			Seeding:            d.Seeding,
			SeedingSize:        d.SeedingSize,
			UploadText:         formatCompactSize(d.Upload),
			DownloadText:       formatCompactSize(d.Download),
			RatioText:          formatPageRatio(d.Ratio),
			BonusText:          bonusText,
			SeedingText:        formatSeedingCount(d.Seeding),
			SeedingSizeText:    sizeText,
			SeedingSizeUnknown: d.SeedingSizeUnknown,
			UpdatedAt:          d.UpdatedAt,
		})
	}
	return rows
}

func buildTotals(todayData map[string]SiteData) TotalsView {
	var upload, download, seedingSize int64
	seeding := 0
	for _, d := range todayData {
		upload += d.Upload
		download += d.Download
		seeding += d.Seeding
		if !d.SeedingSizeUnknown {
			seedingSize += d.SeedingSize
		}
	}
	return TotalsView{
		Upload:          upload,
		Download:        download,
		Seeding:         seeding,
		SeedingSize:     seedingSize,
		UploadText:      formatCompactSize(upload),
		DownloadText:    formatCompactSize(download),
		SeedingText:     formatIntThousands(int64(seeding)),
		SeedingSizeText: formatCompactSize(seedingSize),
	}
}

// incValue 复刻 __sub_dict 对单个数值字段的语义：
// 昨日无该站点 → 直接使用今日值；昨日存在 → 差值，负值归 0。
func incValue(today, yesterday SiteData, hasYesterday bool, pick func(SiteData) int64) int64 {
	if !hasYesterday {
		return pick(today)
	}
	diff := pick(today) - pick(yesterday)
	if diff < 0 {
		return 0
	}
	return diff
}

// buildPie 复刻 __get_total_elements 的今日图表：
// 仅保留增量 >0 的站点；series 为 GB 并保留 1 位；标题包含最新日期与
// round(sum(series), 2) 的 GB 总量；无站点时总量按上游 sum([]) 显示 "0"。
func buildPie(today string, todayData, yesterdayData map[string]SiteData, kind string) PieView {
	labels := make([]string, 0)
	series := make([]float64, 0)
	titlePrefix := "今日上传"
	if kind == "download" {
		titlePrefix = "今日下载"
	}
	pick := func(d SiteData) int64 { return d.Upload }
	if kind == "download" {
		pick = func(d SiteData) int64 { return d.Download }
	}
	for _, name := range orderedSiteNames(todayData) {
		d := todayData[name]
		y, ok := yesterdayData[name]
		inc := incValue(d, y, ok, pick)
		if inc > 0 {
			labels = append(labels, name)
			series = append(series, gb(inc))
		}
	}
	total := 0.0
	for _, v := range series {
		total += v
	}
	return PieView{
		Title:  titlePrefix + "（" + today + "）共 " + formatGBTotal(total, len(series) > 0) + " GB",
		Labels: labels,
		Series: series,
	}
}

func (p *Plugin) buildState(ctx context.Context) (*StateView, error) {
	cfg := p.currentConfig()
	today, todayData, yesterdayData, err := p.loadDataset(ctx)
	if err != nil {
		return nil, err
	}
	options := make([]SiteOption, 0)
	if host := p.hostClient(); host != nil {
		sites, lerr := host.ListSites(ctx)
		if lerr != nil {
			pluginsdk.LogWarn(logTag+"读取站点列表失败，配置页站点选项为空", map[string]any{"error": lerr.Error()})
		} else {
			options = siteOptionsFromSites(sites)
		}
	}
	configMap := cfg.ToMap()
	configMap["onlyonce"] = false
	view := &StateView{
		Config:        configMap,
		SiteOptions:   options,
		Today:         today,
		DashboardType: cfg.DashboardType,
		HasData:       len(todayData) > 0,
		Sites:         buildSiteRows(todayData),
		Totals:        buildTotals(todayData),
		TodayUpload:   buildPie(today, todayData, yesterdayData, "upload"),
		TodayDownload: buildPie(today, todayData, yesterdayData, "download"),
	}
	return view, nil
}

func siteOptionsFromSites(sites []pluginsdk.SiteSummary) []SiteOption {
	out := make([]SiteOption, 0, len(sites))
	for _, s := range sites {
		name := strings.TrimSpace(s.Name)
		if name == "" {
			name = strings.TrimSpace(s.Domain)
		}
		out = append(out, SiteOption{Title: name, Value: s.ID})
	}
	return out
}
