package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// 上游 subscription_cleanup.migrate_snapshot_identities：旧快照仅带 tmdbid，需补齐 media_source/media_id。
func TestCleanupSnapshotIdentityMigration(t *testing.T) {
	store := NewTaskStore(NewMemoryKV())
	ctx := context.Background()
	_ = store.UpdateCleanupHistories(ctx, func(m map[string]CleanupSnapshot) bool {
		m["legacy-float"] = CleanupSnapshot{LegacyTMDBID: float64(12345), Time: 100}
		m["legacy-json"] = CleanupSnapshot{LegacyTMDBID: json.Number("67890"), Time: 100}
		m["already-v3"] = CleanupSnapshot{MediaSource: "themoviedb", MediaID: "555", Time: 100}
		m["no-identity"] = CleanupSnapshot{Time: 100}
		return true
	})
	if migrated := migrateCleanupSnapshotIdentitiesInStore(ctx, store); migrated != 2 {
		t.Fatalf("expected 2 migrated snapshots, got %d", migrated)
	}
	hist := store.ReadCleanupHistories(ctx)
	if got := hist["legacy-float"]; got.MediaSource != "themoviedb" || got.MediaID != "12345" || got.LegacyTMDBID != nil {
		t.Fatalf("legacy float snapshot not migrated: %+v", got)
	}
	if got := hist["legacy-json"]; got.MediaSource != "themoviedb" || got.MediaID != "67890" || got.LegacyTMDBID != nil {
		t.Fatalf("legacy json.Number snapshot not migrated: %+v", got)
	}
	if got := hist["already-v3"]; got.MediaSource != "themoviedb" || got.MediaID != "555" {
		t.Fatalf("already migrated snapshot must stay untouched: %+v", got)
	}
	if got := hist["no-identity"]; got.MediaSource != "" || got.MediaID != "" {
		t.Fatalf("snapshot without identity must not be guessed: %+v", got)
	}
	if migrated := migrateCleanupSnapshotIdentitiesInStore(ctx, store); migrated != 0 {
		t.Fatalf("migration must be idempotent, second run migrated %d", migrated)
	}
}

// Neo downloadhistory.subscribe_id 是权威关联字段：命中/不匹配均不得再回退 TMDBID/title；
// subscribe_id 缺失的旧记录保留 TMDBID/title 回退。
func TestRelatedNonPackDownloadHistoriesPrefersSubscribeID(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	sub := &SubscribeRecord{
		ID: 77, Name: "同名剧", Type: MediaTypeTV, TMDBID: 900, Season: intPtr(1),
		TotalEpisode: 12, Date: "2026-11-01 00:00:00",
	}
	mock.downloadHistory = []DownloadHistoryRow{
		{ID: 1, SubscribeID: 77, Type: MediaTypeTV, TMDBID: 900, Seasons: "S01", Title: "同名剧", Date: "2026-11-02 00:00:00", TorrentName: "Show.S01E01.1080p", TorrentSite: "ptsite"},
		{ID: 2, SubscribeID: 88, Type: MediaTypeTV, TMDBID: 900, Seasons: "S01", Title: "同名剧", Date: "2026-11-03 00:00:00", TorrentName: "Show.S01E02.1080p"},
		{ID: 3, Type: MediaTypeTV, TMDBID: 900, Seasons: "S01", Title: "同名剧", Date: "2026-11-04 00:00:00", TorrentName: "Show.S01E03.1080p"},
	}
	rows, err := p.relatedNonPackDownloadHistories(ctx, sub)
	if err != nil {
		t.Fatalf("relatedNonPackDownloadHistories error: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 related rows (id 1 & 3), got %d: %+v", len(rows), rows)
	}
	for _, r := range rows {
		if r.ID == 2 {
			t.Fatal("row with different subscribe_id must not fall back to TMDBID/title matching")
		}
	}
}

func TestFormatSubscribeBlankNameFallback(t *testing.T) {
	if got := formatSubscribe(&SubscribeRecord{ID: 9, Name: "   ", Type: MediaTypeTV, Season: intPtr(2)}); got != "未命名订阅 S2" {
		t.Fatalf("blank TV name fallback mismatch, got %q", got)
	}
	if got := formatSubscribe(&SubscribeRecord{ID: 9, Name: "", Type: MediaTypeMovie}); got != "未命名订阅" {
		t.Fatalf("blank movie name fallback mismatch, got %q", got)
	}
	if got := formatSubscribe(nil); got != "未知订阅" {
		t.Fatalf("nil subscribe fallback mismatch, got %q", got)
	}
}

// 自动登记下载时优先按 downloadhistory.subscribe_id 匹配订阅，并用 torrent_site 补齐删除指纹站点身份。
func TestSyncRecentDownloadsUsesSubscribeIDAndTorrentSite(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	p, mock := newTestPlugin(now)
	ctx := context.Background()
	p.cfg.SkipDeletion = true
	p.cfg.RecognitionGuardMode = "off"
	p.cfg.PendingDownloadEnabled = false
	p.cfg.DownloadMonitorEnabled = false

	sub77 := &SubscribeRecord{ID: 77, Name: "甲剧", Type: MediaTypeTV, TMDBID: 500, Season: intPtr(1), TotalEpisode: 12}
	sub88 := &SubscribeRecord{ID: 88, Name: "乙剧", Type: MediaTypeTV, TMDBID: 500, Season: intPtr(1), TotalEpisode: 12}
	mock.subs[77] = sub77
	mock.subs[88] = sub88
	mock.downloaders["qb"] = []NormalizedTorrent{{Hash: "abc123", Title: "Show.S01E01.1080p", Completed: false}}
	mock.downloadHistory = []DownloadHistoryRow{{
		ID: 11, SubscribeID: 77, DownloadHash: "abc123", Type: MediaTypeTV, TMDBID: 500,
		Title: "甲剧", Seasons: "S01", Episodes: "E01", TorrentName: "Show.S01E01.1080p",
		TorrentDesc: "desc", TorrentSite: "ptsite", Date: "2026-12-20 10:00:00",
	}}

	active := map[int64]*SubscribeRecord{77: sub77, 88: sub88}
	p.syncRecentDownloads(ctx, p.cfg, active)
	task, ok := p.store.ReadTorrents(ctx)["abc123"]
	if !ok {
		t.Fatal("expected torrent task to be registered from download history")
	}
	if task.SubscribeID != 77 {
		t.Fatalf("expected subscribe_id match 77, got %d", task.SubscribeID)
	}
	if task.SiteName != "ptsite" {
		t.Fatalf("expected torrent_site to fill SiteName, got %q", task.SiteName)
	}
}

func TestPayloadTextAliases(t *testing.T) {
	payload := map[string]any{
		"torrent_title": "Show.S01E01",
		"site_name":     "ptsite",
		"page_url":      "https://pt.site/details.php?id=1",
		"empty":         "   ",
		"nil":           nil,
	}
	if got := payloadText(payload, "title", "torrent_title", "original_name"); got != "Show.S01E01" {
		t.Fatalf("title alias mismatch: %q", got)
	}
	if got := payloadText(payload, "site", "site_name", "torrent_site"); got != "ptsite" {
		t.Fatalf("site alias mismatch: %q", got)
	}
	if got := payloadText(payload, "page_url"); got != "https://pt.site/details.php?id=1" {
		t.Fatalf("page_url mismatch: %q", got)
	}
	if got := payloadText(payload, "empty", "nil", "missing"); got != "" {
		t.Fatalf("empty payload values must yield empty string, got %q", got)
	}
}
