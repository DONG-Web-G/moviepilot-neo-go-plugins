package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRecordDeliveryStatsAndRollover(t *testing.T) {
	now, advance := fixedClock(t)
	host := newFakeHost()
	store := newStore(host, now)
	ctx := context.Background()
	if err := store.Load(ctx); err != nil {
		t.Fatal(err)
	}
	card := &Card{Title: "整理入库完成", Category: "整理入库"}

	if err := store.RecordDelivery(ctx, card, pushOutcome{OK: true, Tier: "full", Mode: "通知富文本", Height: 240, Detail: "OK"}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordDelivery(ctx, card, pushOutcome{OK: false, Uncertain: true, Tier: "compact", Mode: "摘要纯文本", Height: 0, Detail: "未确认，请求超时"}); err != nil {
		t.Fatal(err)
	}

	count, partial, stats := store.Today()
	if count != 2 || partial {
		t.Fatalf("今日统计异常: count=%d partial=%v", count, partial)
	}
	if stats.Success != 1 || stats.Failed != 1 || stats.LastTime != "2026-12-26 10:00:00" || stats.DayCount != 2 {
		t.Fatalf("累计统计异常: %+v", stats)
	}
	history, _, _, _ := store.Snapshot()
	// 最新在前：history[0] 是失败/未确认，history[1] 是已受理
	if len(history) != 2 || history[0].OK || !history[1].OK || history[1].StatusLabel() != "已受理" || history[0].StatusLabel() != "未确认" {
		t.Fatalf("推送记录异常: %+v", history)
	}
	if history[0].Mode != "摘要纯文本" || history[0].Tier != "compact" || history[0].Title != "整理入库完成" {
		t.Fatalf("记录字段异常: %+v", history[0])
	}

	// 跨天后今日计数从历史重新计算
	advance(24 * time.Hour)
	count, _, _ = store.Today()
	if count != 0 {
		t.Fatalf("跨天后今日计数应为 0，得到 %d", count)
	}
	if err := store.RecordDelivery(ctx, card, pushOutcome{OK: true, Tier: "full", Mode: "通知富文本", Height: 200, Detail: "OK"}); err != nil {
		t.Fatal(err)
	}
	count, partial, stats = store.Today()
	if count != 1 || partial || stats.Success != 2 || stats.Failed != 1 || stats.DayCount != 1 {
		t.Fatalf("跨天记录异常: count=%d partial=%v stats=%+v", count, partial, stats)
	}

	// 重启后从 KV 恢复
	store2 := newStore(host, now)
	if err := store2.Load(ctx); err != nil {
		t.Fatal(err)
	}
	h2, st2, pending2, _ := store2.Snapshot()
	if len(h2) != 3 || st2.Success != 2 || st2.Failed != 1 || pending2 != nil {
		t.Fatalf("KV 恢复异常: len=%d stats=%+v", len(h2), st2)
	}
	if h2[0].Time != "2026-12-27 10:00:00" {
		t.Fatalf("记录顺序应为最新在前: %+v", h2[0])
	}
}

func TestHistoryLimitAndPartialDay(t *testing.T) {
	now, _ := fixedClock(t)
	host := newFakeHost()
	store := newStore(host, now)
	ctx := context.Background()
	card := &Card{Title: "T", Category: "插件"}
	for i := 0; i < 35; i++ {
		if err := store.RecordDelivery(ctx, card, pushOutcome{OK: true, Tier: "full", Mode: "纯文本", Detail: "OK"}); err != nil {
			t.Fatal(err)
		}
	}
	history, stats, _, _ := store.Snapshot()
	if len(history) != historyLimit {
		t.Fatalf("历史应保留 %d 条，得到 %d", historyLimit, len(history))
	}
	if stats.Success != 35 || stats.DayCount != 35 {
		t.Fatalf("今日计数应可超过 30: %+v", stats)
	}

	// 旧版统计只知昨日累计：今日记录已滚满 30 条时显示下限
	store2 := newStore(host, now)
	today := now().Format(dateLayout)
	for i := 0; i < historyLimit; i++ {
		store2.history = append(store2.history, HistoryItem{Time: today + " 09:00:00", OK: true})
	}
	store2.stats = Stats{Success: 45, Failed: 5, DayCount: 45, LastTime: "2026-12-25 23:00:00"}
	count, partial, _ := store2.Today()
	if count != historyLimit || !partial {
		t.Fatalf("下限标记异常: count=%d partial=%v", count, partial)
	}
	if err := store2.RecordDelivery(ctx, card, pushOutcome{OK: true, Tier: "full", Mode: "纯文本"}); err != nil {
		t.Fatal(err)
	}
	count, partial, stats = store2.Today()
	if count != historyLimit+1 || !partial || stats.Success != 46 {
		t.Fatalf("下限日继续推送异常: count=%d partial=%v stats=%+v", count, partial, stats)
	}

	// 历史为空但记录较多且 last_time 为今日：直接沿用 day_count
	store3 := newStore(host, now)
	store3.stats = Stats{Success: 50, DayCount: 50, LastTime: today + " 08:00:00"}
	count, partial, _ = store3.Today()
	if count != 50 || partial {
		t.Fatalf("沿用当日 day_count 异常: count=%d partial=%v", count, partial)
	}
}

func TestClearHistoryTwoStep(t *testing.T) {
	now, advance := fixedClock(t)
	host := newFakeHost()
	store := newStore(host, now)
	ctx := context.Background()
	card := &Card{Title: "T", Category: "插件"}

	// 空状态
	msg, err := store.RequestClear(ctx)
	if err != nil || !strings.Contains(msg, "无需清理") {
		t.Fatalf("空状态登记清空异常: %q %v", msg, err)
	}
	if _, err := store.ConfirmClear(ctx); err == nil || !strings.Contains(err.Error(), "已失效") {
		t.Fatalf("无待确认请求时确认应失败: %v", err)
	}

	for i := 0; i < 2; i++ {
		if err := store.RecordDelivery(ctx, card, pushOutcome{OK: true, Tier: "full", Mode: "纯文本"}); err != nil {
			t.Fatal(err)
		}
	}
	msg, err = store.RequestClear(ctx)
	if err != nil || !strings.Contains(msg, "2 条") || !strings.Contains(msg, "60 秒") {
		t.Fatalf("登记清空异常: %q %v", msg, err)
	}
	if c, secs, active := store.PendingRemaining(); !active || c != 2 || secs <= 0 || secs > 60 {
		t.Fatalf("待确认状态异常: c=%d secs=%d active=%v", c, secs, active)
	}
	// 取消
	if err := store.CancelClear(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, active := store.PendingRemaining(); active {
		t.Fatalf("取消后不应仍有待确认请求")
	}
	// 过期
	if _, err := store.RequestClear(ctx); err != nil {
		t.Fatal(err)
	}
	advance(61 * time.Second)
	if _, _, active := store.PendingRemaining(); active {
		t.Fatalf("超过 60 秒应失效")
	}
	if _, err := store.ConfirmClear(ctx); err == nil || !strings.Contains(err.Error(), "已失效") {
		t.Fatalf("过期确认应失败: %v", err)
	}
	// 期间有新推送 → 拒绝
	if _, err := store.RequestClear(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordDelivery(ctx, card, pushOutcome{OK: true, Tier: "full", Mode: "纯文本"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ConfirmClear(ctx); err == nil || !strings.Contains(err.Error(), "新推送") {
		t.Fatalf("新推送后确认应被拒绝: %v", err)
	}
	if h, st, _, _ := store.Snapshot(); len(h) != 3 || st.Success != 3 {
		t.Fatalf("被拒绝后记录与统计应保留: len=%d stats=%+v", len(h), st)
	}

	// 正常两步清空
	if _, err := store.RequestClear(ctx); err != nil {
		t.Fatal(err)
	}
	msg, err = store.ConfirmClear(ctx)
	if err != nil || !strings.Contains(msg, "3 条") {
		t.Fatalf("确认清空异常: %q %v", msg, err)
	}
	h, st, pending, _ := store.Snapshot()
	if len(h) != 0 || !st.isEmpty() || pending != nil {
		t.Fatalf("清空后状态异常: len=%d stats=%+v pending=%v", len(h), st, pending)
	}
	if _, ok := host.kv[kvKeyPendingClear]; ok {
		t.Fatalf("待确认键应已删除")
	}
}

func TestClearStatsOnly(t *testing.T) {
	now, _ := fixedClock(t)
	host := newFakeHost()
	store := newStore(host, now)
	ctx := context.Background()
	// 列表为空但仍有旧统计
	store.stats = Stats{Success: 4, Failed: 1, LastTime: "2026-12-25 10:00:00"}
	msg, err := store.RequestClear(ctx)
	if err != nil || !strings.Contains(msg, "重置推送统计") {
		t.Fatalf("仅统计时应提示重置统计: %q %v", msg, err)
	}
	msg, err = store.ConfirmClear(ctx)
	if err != nil || !strings.Contains(msg, "已重置推送统计") {
		t.Fatalf("仅统计重置异常: %q %v", msg, err)
	}
	if _, st, _, _ := store.Snapshot(); !st.isEmpty() {
		t.Fatalf("统计未重置: %+v", st)
	}
}

func TestSaveDailySnapshots(t *testing.T) {
	now, advance := fixedClock(t)
	host := newFakeHost()
	store := newStore(host, now)
	ctx := context.Background()
	card := &Card{Title: "T", Category: "插件"}
	_ = store.RecordDelivery(ctx, card, pushOutcome{OK: true, Tier: "full", Mode: "通知富文本"})
	_ = store.RecordDelivery(ctx, card, pushOutcome{OK: true, Tier: "full", Mode: "通知富文本"})
	_ = store.RecordDelivery(ctx, card, pushOutcome{OK: false, Tier: "full", Mode: "纯文本", Uncertain: true})

	snap, err := store.SaveDaily(ctx, 60)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Date != "2026-12-26" || snap.Total != 3 || snap.Success != 2 || snap.Failed != 1 || snap.TotalSuccess != 2 || snap.TotalFailed != 1 || snap.LastTime != "2026-12-26 10:00:00" {
		t.Fatalf("当日快照异常: %+v", snap)
	}
	// 同日重复汇总应覆盖而非追加
	if _, err := store.SaveDaily(ctx, 60); err != nil {
		t.Fatal(err)
	}
	_, _, _, daily := store.Snapshot()
	if len(daily) != 1 {
		t.Fatalf("同日快照应覆盖: %+v", daily)
	}

	advance(24 * time.Hour)
	_ = store.RecordDelivery(ctx, card, pushOutcome{OK: true, Tier: "full", Mode: "纯文本"})
	snap, err = store.SaveDaily(ctx, 60)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Date != "2026-12-27" || snap.Total != 1 || snap.TotalSuccess != 3 || snap.TotalFailed != 1 {
		t.Fatalf("次日快照异常: %+v", snap)
	}
	_, _, _, daily = store.Snapshot()
	if len(daily) != 2 || daily[0].Date != "2026-12-27" || daily[1].Date != "2026-12-26" {
		t.Fatalf("每日快照排序/保留异常: %+v", daily)
	}
	// 保留天数裁剪
	if _, err := store.SaveDaily(ctx, 1); err != nil {
		t.Fatal(err)
	}
	_, _, _, daily = store.Snapshot()
	if len(daily) != 1 || daily[0].Date != "2026-12-27" {
		t.Fatalf("保留天数裁剪异常: %+v", daily)
	}
	// 重启后恢复
	store2 := newStore(host, now)
	if err := store2.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, _, d2 := store2.Snapshot(); len(d2) != 1 || d2[0].Total != 1 {
		t.Fatalf("每日快照恢复异常: %+v", d2)
	}
}

func TestRecordDeliveryPersistErrorStillCounts(t *testing.T) {
	now, _ := fixedClock(t)
	host := newFakeHost()
	store := newStore(host, now)
	ctx := context.Background()
	card := &Card{Title: "T", Category: "插件"}
	host.kvSetErr = errors.New("disk full")
	if err := store.RecordDelivery(ctx, card, pushOutcome{OK: true, Tier: "full", Mode: "纯文本"}); err == nil {
		t.Fatalf("KV 写入失败应返回错误")
	}
	if _, st, _, _ := store.Snapshot(); st.Success != 1 {
		t.Fatalf("写入失败时内存统计仍应更新: %+v", st)
	}
}
