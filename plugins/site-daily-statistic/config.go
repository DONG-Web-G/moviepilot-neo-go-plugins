package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	defaultQueueCnt = 5

	minQueueCnt = 0
	maxQueueCnt = 100000
)

// Config 对应上游 get_form() 的 10 个配置项。
type Config struct {
	Enabled        bool    `json:"enabled"`
	OnlyOnce       bool    `json:"onlyonce"`
	Notify         bool    `json:"notify"`
	SItemMsg       bool    `json:"sitemsg"`
	Cron           string  `json:"cron"`
	QueueCnt       int     `json:"queue_cnt"`
	RemoveFailed   bool    `json:"remove_failed"`
	StatisticType  string  `json:"statistic_type"`
	StatisticSites []int64 `json:"statistic_sites"`
	DashboardType  string  `json:"dashboard_type"`
}

func defaultConfig() Config {
	return Config{
		Enabled:        false,
		OnlyOnce:       false,
		Notify:         true,
		SItemMsg:       true,
		Cron:           defaultCron,
		QueueCnt:       defaultQueueCnt,
		RemoveFailed:   false,
		StatisticType:  "all",
		StatisticSites: []int64{},
		DashboardType:  "today",
	}
}

// ToMap 输出与上游配置键完全一致的持久化映射。
func (c Config) ToMap() map[string]any {
	sites := make([]int64, len(c.StatisticSites))
	copy(sites, c.StatisticSites)
	if sites == nil {
		sites = []int64{}
	}
	return map[string]any{
		"enabled":         c.Enabled,
		"onlyonce":        c.OnlyOnce,
		"notify":          c.Notify,
		"sitemsg":         c.SItemMsg,
		"cron":            c.Cron,
		"queue_cnt":       c.QueueCnt,
		"remove_failed":   c.RemoveFailed,
		"statistic_type":  c.StatisticType,
		"statistic_sites": sites,
		"dashboard_type":  c.DashboardType,
	}
}

// parseConfigMap 宽松解析宿主保存的配置：非法值回退默认并返回告警文案。
// 保存接口会拒绝告警，Init 则用回退值继续运行，保证插件始终可打开。
func parseConfigMap(m map[string]any) (Config, []string) {
	cfg := defaultConfig()
	if m == nil {
		return cfg, nil
	}
	var warnings []string
	if v, ok := m["enabled"]; ok && v != nil {
		if b, ok2 := anyBool(v); ok2 {
			cfg.Enabled = b
		} else {
			warnings = append(warnings, "enabled 必须为布尔值，已使用默认 false")
		}
	}
	if v, ok := m["onlyonce"]; ok && v != nil {
		if b, ok2 := anyBool(v); ok2 {
			cfg.OnlyOnce = b
		} else {
			warnings = append(warnings, "onlyonce 必须为布尔值，已使用默认 false")
		}
	}
	if v, ok := m["notify"]; ok && v != nil {
		if b, ok2 := anyBool(v); ok2 {
			cfg.Notify = b
		} else {
			warnings = append(warnings, "notify 必须为布尔值，已使用默认 true")
		}
	}
	if v, ok := m["sitemsg"]; ok && v != nil {
		if b, ok2 := anyBool(v); ok2 {
			cfg.SItemMsg = b
		} else {
			warnings = append(warnings, "sitemsg 必须为布尔值，已使用默认 true")
		}
	}
	if v, ok := m["remove_failed"]; ok && v != nil {
		if b, ok2 := anyBool(v); ok2 {
			cfg.RemoveFailed = b
		} else {
			warnings = append(warnings, "remove_failed 必须为布尔值，已使用默认 false")
		}
	}
	if v, ok := m["cron"]; ok && v != nil {
		cfg.Cron = strings.TrimSpace(anyString(v))
		if cfg.Cron != "" && !isValidCronExpr(cfg.Cron) {
			warnings = append(warnings, `执行周期不是合法的 5 段 Vixie Cron 表达式（分 时 日 月 周），已回退默认 "`+defaultCron+`"`)
			cfg.Cron = defaultCron
		}
	}
	if v, ok := m["queue_cnt"]; ok && v != nil {
		if s, isStr := v.(string); isStr && strings.TrimSpace(s) == "" {
			// 上游 `int(self._queue_cnt or 5)`：空值回退默认 5。
			cfg.QueueCnt = defaultQueueCnt
		} else if n, ok2 := anyInt(v); ok2 && n >= minQueueCnt && n <= maxQueueCnt {
			cfg.QueueCnt = n
		} else {
			warnings = append(warnings, fmt.Sprintf("队列数量必须为 %d~%d 的整数，已使用默认 %d", minQueueCnt, maxQueueCnt, defaultQueueCnt))
		}
	}
	if v, ok := m["statistic_type"]; ok && v != nil {
		s := strings.ToLower(strings.TrimSpace(anyString(v)))
		if s == "all" || s == "add" {
			cfg.StatisticType = s
		} else {
			warnings = append(warnings, `统计类型必须为 all 或 add，已使用默认 "all"`)
		}
	}
	if v, ok := m["dashboard_type"]; ok && v != nil {
		s := strings.ToLower(strings.TrimSpace(anyString(v)))
		switch s {
		case "today", "total", "all":
			cfg.DashboardType = s
		default:
			warnings = append(warnings, `仪表板组件必须为 today、total 或 all，已使用默认 "today"`)
		}
	}
	if v, ok := m["statistic_sites"]; ok && v != nil {
		sites, invalid, err := parseSiteIDs(v)
		if err != nil {
			warnings = append(warnings, "统计站点无效，已清空站点选择: "+err.Error())
			cfg.StatisticSites = []int64{}
		} else {
			// 上游过滤语义：逐项忽略非法/不存在项，保留有效站点 ID。
			// Init 记录告警后继续；保存路径会把告警视为校验失败。
			if len(invalid) > 0 {
				warnings = append(warnings, "统计站点包含无效 ID，已忽略: "+strings.Join(invalid, ", "))
			}
			cfg.StatisticSites = sites
		}
	}
	return cfg, warnings
}

// validateConfig 严格校验用于保存/Init 的强类型配置。
func validateConfig(cfg Config) error {
	if cfg.Cron != "" && !isValidCronExpr(cfg.Cron) {
		return errors.New("执行周期需要合法的 5 段 Vixie Cron 表达式（分 时 日 月 周，支持 *、列表、范围、步长及 jan..dec/sun..sat 缩写；留空表示 0–1 点随机执行）")
	}
	if cfg.QueueCnt < minQueueCnt || cfg.QueueCnt > maxQueueCnt {
		return fmt.Errorf("队列数量需在 %d~%d 之间", minQueueCnt, maxQueueCnt)
	}
	if cfg.StatisticType != "all" && cfg.StatisticType != "add" {
		return errors.New("统计类型仅支持 all（全量）或 add（增量）")
	}
	switch cfg.DashboardType {
	case "today", "total", "all":
	default:
		return errors.New("仪表板组件仅支持 today、total 或 all")
	}
	for _, id := range cfg.StatisticSites {
		if id <= 0 {
			return errors.New("统计站点 ID 必须为正整数")
		}
	}
	return nil
}

func isValidCronExpr(expr string) bool {
	return pluginsdk.ValidateCronExpr(expr) == nil
}

// parseSiteIDs 接受 JSON 数字数组、数字字符串数组、[]int64 或单个数字/字符串。
// 返回可解析的正整数 ID（去重）、被忽略的非法项文本，以及数组类型整体非法时的 fatal 错误。
// 逐项非法不会丢弃其它有效 ID，以对齐上游 [site_id for site_id in all_sites if
// site_id in selected] 的过滤语义；保存路径由 warnings 严格拒绝。
func parseSiteIDs(v any) (ids []int64, invalid []string, fatal error) {
	var raw []any
	switch x := v.(type) {
	case []int64:
		out := make([]int64, 0, len(x))
		for _, id := range x {
			if id <= 0 {
				invalid = append(invalid, fmt.Sprintf("%d", id))
				continue
			}
			out = append(out, id)
		}
		return dedupeSiteIDs(out), invalid, nil
	case []any:
		raw = x
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return []int64{}, nil, nil
		}
		raw = []any{s}
	default:
		return nil, nil, errors.New("统计站点必须为站点 ID 数组")
	}
	out := make([]int64, 0, len(raw))
	for _, item := range raw {
		var id int64
		switch n := item.(type) {
		case int:
			id = int64(n)
		case int64:
			id = n
		case float64:
			if n != float64(int64(n)) {
				invalid = append(invalid, fmt.Sprint(item))
				continue
			}
			id = int64(n)
		case json.Number:
			parsed, err := n.Int64()
			if err != nil {
				invalid = append(invalid, fmt.Sprint(item))
				continue
			}
			id = parsed
		case string:
			parsed, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
			if err != nil {
				invalid = append(invalid, n)
				continue
			}
			id = parsed
		default:
			invalid = append(invalid, fmt.Sprint(item))
			continue
		}
		if id <= 0 {
			invalid = append(invalid, fmt.Sprint(item))
			continue
		}
		out = append(out, id)
	}
	return dedupeSiteIDs(out), invalid, nil
}

func dedupeSiteIDs(ids []int64) []int64 {
	if len(ids) == 0 {
		return []int64{}
	}
	seen := make(map[int64]struct{}, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// reconcileSelection 复刻上游 init_plugin / SiteDeleted 对 statistic_sites 的处理：
// 只保留仍存在的站点，并按上游 all_sites 顺序（list_order_by_pri，Neo 为宿主
// ListSites 顺序）重排。changed 表示过滤或重排发生；allInvalid 表示选择非空
// 但全部失效（上游 SiteDeleted 语义下需清空选择并禁用插件）。
func reconcileSelection(selected []int64, allSites []pluginsdk.SiteSummary) (kept []int64, changed, allInvalid bool) {
	if len(selected) == 0 {
		return []int64{}, false, false
	}
	want := make(map[int64]bool, len(selected))
	for _, id := range selected {
		want[id] = true
	}
	kept = make([]int64, 0, len(selected))
	seen := make(map[int64]bool, len(selected))
	for _, s := range allSites {
		if want[s.ID] && !seen[s.ID] {
			seen[s.ID] = true
			kept = append(kept, s.ID)
		}
	}
	changed = len(kept) != len(selected)
	if !changed {
		for i := range kept {
			if kept[i] != selected[i] {
				changed = true
				break
			}
		}
	}
	return kept, changed, len(kept) == 0
}

func anyString(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case json.Number:
		return s.String()
	case float64:
		return strconv.FormatFloat(s, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(s)
	default:
		return fmt.Sprint(v)
	}
}

func anyBool(v any) (bool, bool) {
	switch b := v.(type) {
	case bool:
		return b, true
	case string:
		switch strings.ToLower(strings.TrimSpace(b)) {
		case "1", "true", "yes", "on":
			return true, true
		case "0", "false", "no", "off", "":
			return false, true
		}
	case float64:
		switch b {
		case 0:
			return false, true
		case 1:
			return true, true
		}
	case int:
		switch b {
		case 0:
			return false, true
		case 1:
			return true, true
		}
	case int64:
		switch b {
		case 0:
			return false, true
		case 1:
			return true, true
		}
	}
	return false, false
}

func anyInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		if n != float64(int64(n)) {
			return 0, false
		}
		return int(n), true
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return 0, false
		}
		return int(i), true
	case string:
		s := strings.TrimSpace(n)
		if s == "" {
			return 0, false
		}
		i, err := strconv.Atoi(s)
		if err != nil {
			return 0, false
		}
		return i, true
	}
	return 0, false
}
