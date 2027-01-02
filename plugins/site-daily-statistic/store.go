package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	kvIndexKey      = "daily_index"
	kvLastUpdateKey = "last_update_time"
	dayKeyPrefix    = "daily_"

	// maxStoredDays 是日期索引保留上限（约 10 年）；超过后按日期淘汰最旧日并删除对应 KV。
	// 上游 PluginData 不删除历史，但 Neo 单 key 上限 8MB 且插件页面只读取最新两个日期，
	// 这里做有界清理，避免长期运行后索引无限增长。
	maxStoredDays = 3650
	// maxDayValueBytes 为单日数据序列化保护阈值，低于宿主 KV 单 key 8MB 上限。
	maxDayValueBytes = 7 << 20
)

var dateKeyRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// SiteData 是单个站点一日的累计数据，字段名与上游 _sites_data 一致。
type SiteData struct {
	Upload      int64   `json:"upload"`
	Username    string  `json:"username"`
	UserLevel   string  `json:"user_level"`
	JoinAt      string  `json:"join_at"`
	Download    int64   `json:"download"`
	Ratio       float64 `json:"ratio"`
	Seeding     int     `json:"seeding"`
	SeedingSize int64   `json:"seeding_size"`
	// SeedingSizeUnknown 标记宿主快照明确报告做种体积未知（SeedingSizeKnown=false 等），避免把“暂未获取到体积”当作真实 0。
	SeedingSizeUnknown bool    `json:"seeding_size_unknown,omitempty"`
	Leeching           int     `json:"leeching"`
	Bonus              float64 `json:"bonus"`
	// BonusUnknown 标记宿主快照魔力值疑似解析失败（新值归零而历史为正值），沿用上次有效值并避免展示为真实 0。
	BonusUnknown bool `json:"bonus_unknown,omitempty"`
	URL                string  `json:"url"`
	ErrMsg             string  `json:"err_msg"`
	MessageUnread      int     `json:"message_unread"`
	UpdatedAt          string  `json:"updated_at"`
}

func dayKey(date string) string {
	return dayKeyPrefix + date
}

// sanitizeDates 过滤非法/重复日期并升序排列。
func sanitizeDates(dates []string) []string {
	seen := make(map[string]struct{}, len(dates))
	out := make([]string, 0, len(dates))
	for _, d := range dates {
		if !dateKeyRe.MatchString(d) {
			continue
		}
		if _, ok := seen[d]; ok {
			continue
		}
		seen[d] = struct{}{}
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

func (p *Plugin) loadIndex(ctx context.Context) ([]string, error) {
	host := p.hostClient()
	if host == nil {
		return []string{}, nil
	}
	var dates []string
	found, err := host.KVGet(ctx, kvIndexKey, &dates)
	if err != nil {
		return nil, fmt.Errorf("读取每日数据索引失败: %w", err)
	}
	if !found {
		return []string{}, nil
	}
	return sanitizeDates(dates), nil
}

func (p *Plugin) loadDay(ctx context.Context, date string) (map[string]SiteData, bool, error) {
	host := p.hostClient()
	if host == nil || date == "" {
		return map[string]SiteData{}, false, nil
	}
	var data map[string]SiteData
	found, err := host.KVGet(ctx, dayKey(date), &data)
	if err != nil {
		return nil, false, fmt.Errorf("读取 %s 站点数据失败: %w", date, err)
	}
	if !found || data == nil {
		return map[string]SiteData{}, false, nil
	}
	return data, true, nil
}

// loadPrevDay 读取早于 before 的最近一个已存日期及其数据。
// 上游 `_sites_data` 会在进程内存中跨日保留上次刷新结果（v3.1/v3.2 的
// “无法获取数据时不丢历史/当日已获取数据”修复）；Neo 插件进程无常驻内存缓存，
// 用最近一个已存日期近似该“上次刷新数据”，供新一天首轮缺快照站点保留与
// 未读消息 prev 比较使用。
func (p *Plugin) loadPrevDay(ctx context.Context, before string) (string, map[string]SiteData, bool, error) {
	if p.hostClient() == nil || before == "" {
		return "", map[string]SiteData{}, false, nil
	}
	index, err := p.loadIndex(ctx)
	if err != nil {
		return "", nil, false, err
	}
	for i := len(index) - 1; i >= 0; i-- {
		date := index[i]
		if date >= before {
			continue
		}
		data, found, derr := p.loadDay(ctx, date)
		if derr != nil {
			return "", nil, false, derr
		}
		if found {
			return date, data, true, nil
		}
	}
	return "", map[string]SiteData{}, false, nil
}

func (p *Plugin) loadLastUpdateTime(ctx context.Context) (string, error) {
	host := p.hostClient()
	if host == nil {
		return "", nil
	}
	var date string
	found, err := host.KVGet(ctx, kvLastUpdateKey, &date)
	if err != nil {
		return "", fmt.Errorf("读取增量基线日期失败: %w", err)
	}
	if !found || !dateKeyRe.MatchString(date) {
		return "", nil
	}
	return date, nil
}

func (p *Plugin) saveLastUpdateTime(ctx context.Context, date string) error {
	host := p.hostClient()
	if host == nil {
		return nil
	}
	if err := host.KVSet(ctx, kvLastUpdateKey, date); err != nil {
		return fmt.Errorf("保存增量基线日期失败: %w", err)
	}
	return nil
}

// saveDay 保存某日站点数据并维护日期索引；超出 maxStoredDays 时删除最旧日期 key。
func (p *Plugin) saveDay(ctx context.Context, date string, data map[string]SiteData) error {
	host := p.hostClient()
	if host == nil {
		return nil
	}
	if !dateKeyRe.MatchString(date) {
		return fmt.Errorf("非法日期 key: %q", date)
	}
	if data == nil {
		data = map[string]SiteData{}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("序列化 %s 站点数据失败: %w", date, err)
	}
	if len(raw) > maxDayValueBytes {
		return fmt.Errorf("%s 站点数据大小 %d 字节超过单日存储上限 %d 字节", date, len(raw), maxDayValueBytes)
	}
	if err := host.KVSet(ctx, dayKey(date), data); err != nil {
		return fmt.Errorf("保存 %s 站点数据失败: %w", date, err)
	}

	index, err := p.loadIndex(ctx)
	if err != nil {
		return err
	}
	next := make([]string, 0, len(index)+1)
	exists := false
	for _, d := range index {
		if d == date {
			exists = true
		}
		next = append(next, d)
	}
	if !exists {
		next = append(next, date)
	}
	next = sanitizeDates(next)
	var removed []string
	if len(next) > maxStoredDays {
		removed = next[:len(next)-maxStoredDays]
		next = next[len(next)-maxStoredDays:]
	}
	if err := host.KVSet(ctx, kvIndexKey, next); err != nil {
		return fmt.Errorf("保存每日数据索引失败: %w", err)
	}
	for _, d := range removed {
		// 清理失败不影响本次数据落盘，仅记录日志；索引已不再引用旧 key。
		if derr := host.KVDelete(ctx, dayKey(d)); derr != nil {
			pluginsdk.LogWarn(logTag+"清理过期每日数据失败", map[string]any{"date": d, "error": derr.Error()})
		}
	}
	return nil
}

// loadDataset 取最新存在的日期为 today、次新存在的日期为 yesterday。
func (p *Plugin) loadDataset(ctx context.Context) (today string, todayData, yesterdayData map[string]SiteData, err error) {
	index, err := p.loadIndex(ctx)
	if err != nil {
		return "", nil, nil, err
	}
	todayData = map[string]SiteData{}
	yesterdayData = map[string]SiteData{}
	foundCount := 0
	for i := len(index) - 1; i >= 0; i-- {
		day, found, derr := p.loadDay(ctx, index[i])
		if derr != nil {
			return "", nil, nil, derr
		}
		if !found {
			continue
		}
		foundCount++
		if foundCount == 1 {
			today = index[i]
			todayData = day
		} else {
			yesterdayData = day
			break
		}
	}
	return today, todayData, yesterdayData, nil
}
