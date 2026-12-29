package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestClearPendingActiveRestoresLocalStateWhenHostUnlockFails(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	p.cfg.PauseEnhancedEnabled = true
	p.cfg.AutoTVPendingEpisodes = 1
	p.cfg.TVAirPauseDays = 14

	sub := &SubscribeRecord{ID: 10, Name: "新剧未收录", Type: MediaTypeTV, TMDBID: 0, Season: intPtr(1), TotalEpisode: 1, State: "N"}
	mock.subs[10] = sub
	res := p.handleSubscribeAdded(ctx, p.cfg, sub, nil, nil)
	if !res.Changed || res.State != "P" {
		t.Fatalf("expected pending state, got %+v", res)
	}
	if mock.subs[10].TotalEpisode != 99 || !hasPendingNoteTag(mock.subs[10].UserNote) {
		t.Fatalf("host pending lock missing: total=%d note=%q", mock.subs[10].TotalEpisode, mock.subs[10].UserNote)
	}

	mock.mu.Lock()
	mock.updateErr = errors.New("host update failed")
	mock.mu.Unlock()

	if _, err := p.clearPendingActive(ctx, p.cfg, mock.subs[10], PendingSourceJudge, "剧集完结", 12); err == nil {
		t.Fatal("clearPendingActive must report host unlock failure")
	}
	task, ok := p.store.GetSubscribeTask(ctx, 10)
	if !ok || task.State != "P" || len(normalizePendingSources(task)) == 0 {
		t.Fatalf("local pending state must be restored when host unlock fails, got %+v", task)
	}
	mock.mu.Lock()
	hostState, hostTotal, hostNote := mock.subs[10].State, mock.subs[10].TotalEpisode, mock.subs[10].UserNote
	mock.updateErr = nil
	mock.mu.Unlock()
	if hostTotal != 99 || !hasPendingNoteTag(hostNote) {
		t.Fatalf("host pending lock should remain after failed unlock: state=%s total=%d note=%q", hostState, hostTotal, hostNote)
	}

	// 修复宿主更新后重试应完成释放。
	restored, err := p.clearPendingActive(ctx, p.cfg, mock.subs[10], PendingSourceJudge, "剧集完结", 12)
	if err != nil || !restored {
		t.Fatalf("retry should release pending, restored=%v err=%v", restored, err)
	}
	task, _ = p.store.GetSubscribeTask(ctx, 10)
	if task.State != "R" || len(normalizePendingSources(task)) != 0 {
		t.Fatalf("local pending state should be cleared after retry, got %+v", task)
	}
	if mock.subs[10].TotalEpisode != 12 || hasPendingNoteTag(mock.subs[10].UserNote) {
		t.Fatalf("host protection should be released after retry: total=%d note=%q", mock.subs[10].TotalEpisode, mock.subs[10].UserNote)
	}
}
