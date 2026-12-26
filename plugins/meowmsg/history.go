package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

const (
	kvKeyHistory      = "history"
	kvKeyStats        = "stats"
	kvKeyPendingClear = "history_clear_pending"
	kvKeyDailyStats   = "daily_stats"
	historyLimit      = 30
	clearConfirmTTL   = 60 * time.Second
	timeLayout        = "2006-01-02 15:04:05"
	dateLayout        = "2006-01-02"
)

// kvStore 是 Store 依赖的宿主 KV 能力子集（便于测试注入内存实现）。
type kvStore interface {
	KVGet(ctx context.Context, key string, dst any) (bool, error)
	KVSet(ctx context.Context, key string, value any) error
	KVDelete(ctx context.Context, key string) error
}

// HistoryItem 是一条推送记录（最多保留 historyLimit 条，最新在前）。
type HistoryItem struct {
	Time      string `json:"time"`
	Category  string `json:"category"`
	Title     string `json:"title"`
	Mode      string `json:"mode"`
	Height    int    `json:"height"`
	OK        bool   `json:"ok"`
	Uncertain bool   `json:"uncertain"`
	Detail    string `json:"detail"`
	Tier      string `json:"tier,omitempty"`
}

// StatusLabel 返回记录的展示状态：已受理 / 未确认 / 失败。
func (it HistoryItem) StatusLabel() string {
	if it.OK {
		return "已受理"
	}
	if it.Uncertain {
		return "未确认"
	}
	return "失败"
}

// Stats 是累计与当日推送统计（字段语义与 MeoW 2.13.0 一致）。
type Stats struct {
	Success    int    `json:"success"`
	Failed     int    `json:"failed"`
	DayCount   int    `json:"day_count"`
	DayPartial bool   `json:"day_partial"`
	LastTime   string `json:"last_time"`
}

func emptyStats() Stats { return Stats{LastTime: "-"} }

func (s Stats) isEmpty() bool {
	return s.Success == 0 && s.Failed == 0 && s.DayCount == 0 && s.LastTime == "-"
}

// PendingClear 是等待二次确认的清空请求。
type PendingClear struct {
	TS    int64 `json:"ts"`
	Count int   `json:"count"`
	Total int   `json:"total"`
}

// DailyStat 是每日统计快照。
type DailyStat struct {
	Date         string `json:"date"`
	Total        int    `json:"total"`
	Partial      bool   `json:"partial"`
	Success      int    `json:"success"`
	Failed       int    `json:"failed"`
	TotalSuccess int    `json:"total_success"`
	TotalFailed  int    `json:"total_failed"`
	LastTime     string `json:"last_time"`
}

// Store 负责推送历史、统计、清空确认与每日快照的内存状态与 KV 持久化。
type Store struct {
	mu      sync.Mutex
	kv      kvStore
	now     func() time.Time
	history []HistoryItem
	stats   Stats
	pending *PendingClear
	daily   []DailyStat
}

func (s *Store) setKV(ctx context.Context, key string, value any) error {
	if s.kv == nil {
		return nil
	}
	return s.kv.KVSet(ctx, key, value)
}

func (s *Store) delKV(ctx context.Context, key string) error {
	if s.kv == nil {
		return nil
	}
	return s.kv.KVDelete(ctx, key)
}

func newStore(kv kvStore, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{kv: kv, now: now, stats: emptyStats(), history: []HistoryItem{}, daily: []DailyStat{}}
}

func normalizeStats(st Stats) Stats {
	if st.LastTime == "" {
		st.LastTime = "-"
	}
	if st.Success < 0 {
		st.Success = 0
	}
	if st.Failed < 0 {
		st.Failed = 0
	}
	if st.DayCount < 0 {
		st.DayCount = 0
	}
	return st
}

func normalizeHistory(in []HistoryItem) []HistoryItem {
	out := make([]HistoryItem, 0, historyLimit)
	for _, it := range in {
		if len(out) >= historyLimit {
			break
		}
		out = append(out, it)
	}
	return out
}

// Load 从宿主 KV 恢复历史、统计、待确认清空请求与每日快照。缺失的键保持空状态。
func (s *Store) Load(ctx context.Context) error {
	if s.kv == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var firstErr error
	record := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	var h []HistoryItem
	if found, err := s.kv.KVGet(ctx, kvKeyHistory, &h); err != nil {
		record(err)
	} else if found {
		s.history = normalizeHistory(h)
	}
	var st Stats
	if found, err := s.kv.KVGet(ctx, kvKeyStats, &st); err != nil {
		record(err)
	} else if found {
		s.stats = normalizeStats(st)
	}
	var pending PendingClear
	if found, err := s.kv.KVGet(ctx, kvKeyPendingClear, &pending); err != nil {
		record(err)
	} else if found {
		cp := pending
		s.pending = &cp
	}
	var daily []DailyStat
	if found, err := s.kv.KVGet(ctx, kvKeyDailyStats, &daily); err != nil {
		record(err)
	} else if found {
		s.daily = daily
	}
	return firstErr
}

// dayCount 统计指定日期（YYYY-MM-DD）的推送条数；历史被截断时 partial=true 表示计数是下限。
func dayCount(stats Stats, history []HistoryItem, day string) (count int, partial bool) {
	if len(stats.LastTime) >= 10 && stats.LastTime != "-" && stats.LastTime[:10] == day {
		return stats.DayCount, stats.DayPartial
	}
	for _, it := range history {
		if len(it.Time) >= 10 && it.Time[:10] == day {
			count++
		}
	}
	total := stats.Success + stats.Failed
	return count, count == historyLimit && count < total
}

// RecordDelivery 记录一次推送（无论成功、失败或未确认都只计一次），返回持久化错误。
func (s *Store) RecordDelivery(ctx context.Context, card *Card, o pushOutcome) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	nowStr := s.now().Format(timeLayout)
	day := nowStr[:10]
	count, partial := dayCount(s.stats, s.history, day)

	stats := s.stats
	stats.DayCount = count + 1
	stats.DayPartial = partial
	if o.OK {
		stats.Success++
	} else {
		stats.Failed++
	}
	stats.LastTime = nowStr

	item := HistoryItem{
		Time:      nowStr,
		Category:  card.Category,
		Title:     card.titleFor(o.Tier),
		Mode:      o.Mode,
		Height:    o.Height,
		OK:        o.OK,
		Uncertain: o.Uncertain,
		Detail:    o.Detail,
		Tier:      o.Tier,
	}
	history := make([]HistoryItem, 0, historyLimit)
	history = append(history, item)
	history = append(history, s.history...)
	if len(history) > historyLimit {
		history = history[:historyLimit]
	}

	// 先写记录再写统计；任一写入失败仍保留内存最新值，调用方记录告警。
	var firstErr error
	if err := s.setKV(ctx, kvKeyHistory, history); err != nil {
		firstErr = fmt.Errorf("保存推送记录失败: %w", err)
	}
	if err := s.setKV(ctx, kvKeyStats, stats); err != nil && firstErr == nil {
		firstErr = fmt.Errorf("保存推送统计失败: %w", err)
	}
	s.history = history
	s.stats = stats
	// 待确认清空请求在 TTL 内遇到新推送时保留，由确认步骤比对总数后拒绝。
	return firstErr
}

func (s *Store) loadPendingLocked() *PendingClear {
	if s.pending == nil {
		return nil
	}
	age := s.now().Sub(time.Unix(s.pending.TS, 0))
	if age < 0 || age > clearConfirmTTL {
		return nil
	}
	return s.pending
}

// RequestClear 登记清空请求（第一步），等待用户在 TTL 内二次确认。
func (s *Store) RequestClear(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := len(s.history)
	if count == 0 && s.stats.isEmpty() {
		s.pending = nil
		_ = s.delKV(ctx, kvKeyPendingClear)
		return "暂无推送记录和统计，无需清理", nil
	}
	pending := &PendingClear{TS: s.now().Unix(), Count: count, Total: s.stats.Success + s.stats.Failed}
	if err := s.setKV(ctx, kvKeyPendingClear, pending); err != nil {
		return "", fmt.Errorf("保存清空请求失败: %w", err)
	}
	s.pending = pending
	action := fmt.Sprintf("清空 %d 条记录并重置统计", count)
	if count == 0 {
		action = "重置推送统计"
	}
	return fmt.Sprintf("请在 %d 秒内点击「确认清空」%s", int(clearConfirmTTL.Seconds()), action), nil
}

// ConfirmClear 永久删除推送记录并重置统计（第二步）；TTL 过期或期间有新推送则拒绝。
func (s *Store) ConfirmClear(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pending := s.loadPendingLocked()
	if pending == nil {
		s.pending = nil
		_ = s.delKV(ctx, kvKeyPendingClear)
		return "", errors.New("确认已失效，请重新点击「清空记录」")
	}
	if pending.Total != s.stats.Success+s.stats.Failed {
		s.pending = nil
		_ = s.delKV(ctx, kvKeyPendingClear)
		return "", errors.New("期间有新推送，记录和统计已保留，请刷新后重新清空")
	}
	count := len(s.history)
	if err := s.setKV(ctx, kvKeyHistory, []HistoryItem{}); err != nil {
		return "", fmt.Errorf("清空记录失败: %w", err)
	}
	empty := emptyStats()
	if err := s.setKV(ctx, kvKeyStats, empty); err != nil {
		return "", fmt.Errorf("重置统计失败: %w", err)
	}
	if err := s.delKV(ctx, kvKeyPendingClear); err != nil {
		return "", fmt.Errorf("移除确认请求失败: %w", err)
	}
	s.history = []HistoryItem{}
	s.stats = empty
	s.pending = nil
	if count > 0 {
		return fmt.Sprintf("已永久删除 %d 条推送记录并重置统计", count), nil
	}
	return "已重置推送统计", nil
}

// CancelClear 取消尚未确认的清空请求。
func (s *Store) CancelClear(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = nil
	if err := s.delKV(ctx, kvKeyPendingClear); err != nil {
		return fmt.Errorf("取消清空失败: %w", err)
	}
	return nil
}

// Snapshot 返回当前状态副本（历史、统计、待确认清空、每日快照）。
func (s *Store) Snapshot() (history []HistoryItem, stats Stats, pending *PendingClear, daily []DailyStat) {
	s.mu.Lock()
	defer s.mu.Unlock()
	history = append([]HistoryItem(nil), s.history...)
	stats = s.stats
	if p := s.loadPendingLocked(); p != nil {
		cp := *p
		pending = &cp
	}
	daily = append([]DailyStat(nil), s.daily...)
	return
}

// Today 返回当前日期（YYYY-MM-DD）的推送计数与下限标记。
func (s *Store) Today() (count int, partial bool, stats Stats) {
	s.mu.Lock()
	defer s.mu.Unlock()
	day := s.now().Format(dateLayout)
	count, partial = dayCount(s.stats, s.history, day)
	return count, partial, s.stats
}

// PendingRemaining 返回待确认清空请求的剩余有效秒数；无请求返回 0。
func (s *Store) PendingRemaining() (count int, seconds int, active bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.loadPendingLocked()
	if p == nil {
		return 0, 0, false
	}
	remain := int((clearConfirmTTL - s.now().Sub(time.Unix(p.TS, 0))) / time.Second)
	if remain < 0 {
		remain = 0
	}
	return p.Count, remain, true
}

// SaveDaily 汇总当日统计并写入每日快照（同日期覆盖，保留最近 keep 条，最新在前）。
func (s *Store) SaveDaily(ctx context.Context, keep int) (DailyStat, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	nowStr := s.now().Format(timeLayout)
	day := nowStr[:10]
	count, partial := dayCount(s.stats, s.history, day)
	okCount, failCount := 0, 0
	for _, it := range s.history {
		if len(it.Time) >= 10 && it.Time[:10] == day {
			if it.OK {
				okCount++
			} else {
				failCount++
			}
		}
	}
	snap := DailyStat{
		Date:         day,
		Total:        count,
		Partial:      partial,
		Success:      okCount,
		Failed:       failCount,
		TotalSuccess: s.stats.Success,
		TotalFailed:  s.stats.Failed,
		LastTime:     s.stats.LastTime,
	}
	daily := make([]DailyStat, 0, len(s.daily)+1)
	daily = append(daily, snap)
	for _, d := range s.daily {
		if d.Date != snap.Date {
			daily = append(daily, d)
		}
	}
	sort.SliceStable(daily, func(i, j int) bool { return daily[i].Date > daily[j].Date })
	if keep <= 0 {
		keep = 60
	}
	if len(daily) > keep {
		daily = daily[:keep]
	}
	var firstErr error
	if err := s.setKV(ctx, kvKeyDailyStats, daily); err != nil {
		firstErr = fmt.Errorf("保存每日统计失败: %w", err)
	}
	s.daily = daily
	return snap, firstErr
}
