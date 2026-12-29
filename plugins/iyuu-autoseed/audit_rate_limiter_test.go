package main

import (
	"context"
	"testing"
	"time"
)

func TestHostSiteRateLimiterKeepsMinIntervalWhenWindowIsShorter(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.Local)
	clock := now
	l := newSiteHostRateLimiter(map[int64]siteHostRateRule{
		1: {Interval: 1, Count: 2, Seconds: 5},
	}, nil, clock.Unix())
	l.nowFn = func() time.Time { return clock }
	if err := l.wait(context.Background(), 1, nil); err != nil {
		t.Fatalf("first wait failed: %v", err)
	}
	// 2 秒后已滑出 1 秒窗口，但尚未满足 5 秒最小间隔，必须继续等待。
	clock = now.Add(2 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := l.wait(ctx, 1, nil); err == nil {
		t.Fatal("min interval must still apply after the short window has slid")
	}
}

func TestHostSiteRateLimiterSecondsOnlyKeepsBoundedState(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.Local)
	clock := now
	l := newSiteHostRateLimiter(map[int64]siteHostRateRule{
		2: {Seconds: 3},
	}, nil, clock.Unix())
	l.nowFn = func() time.Time { return clock }
	for i := 0; i < 5; i++ {
		if err := l.wait(context.Background(), 2, nil); err != nil {
			t.Fatalf("wait %d failed: %v", i, err)
		}
		clock = clock.Add(4 * time.Second)
	}
	if snap := l.snapshot(); len(snap[2]) != 1 {
		t.Fatalf("seconds-only rule should keep only the newest timestamp, got %+v", snap)
	}
}
